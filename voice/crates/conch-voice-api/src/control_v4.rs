//! Private-call destinations and call quality in conch.voice_control.v4
//! (pkg/schema/voice_control_v4.go). The managed session uses the carried-over v3 commands
//! and events, and `get_call_quality` with its `call_quality` samples (issue #2826), which v5
//! and v6 carry over. Whose sample it is is never shown by `Debug`.

use std::fmt;

use serde::Serialize;

use crate::control::{
    Loose, VOICE_CONTROL_MAX_ID, VoiceControlCredential, VoiceControlErrorCode,
    VoiceControlMessage, VoiceControlRefusal, check_channel, check_server, encode_line, frame,
    id_in_range, refused, typed,
};
use crate::control_v3::{
    VOICE_CONTROL_SCHEMA_V3, VoiceControlCommandV3, VoiceControlStateV3, parse_command_v3,
};
use crate::types::wire_object;
use crate::{Error, to_line};

/// The schema carried by every v4 line except the hello.
pub const VOICE_CONTROL_SCHEMA_V4: &str = "conch.voice_control.v4";
/// The most `loss_basis_points` can say: all of it lost.
pub const VOICE_CONTROL_V4_MAX_LOSS_BASIS_POINTS: u64 = 10_000;
/// The kind of the command that asks for a sample of the call's quality.
const GET_CALL_QUALITY: &str = "get_call_quality";
/// The kind of the event that says one participant's.
const CALL_QUALITY: &str = "call_quality";

/// A voice destination without any credential, room name or join token.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Destination {
    /// The name of a channel.
    Channel(String),
    /// The opaque id of an attempt.
    Call(String),
}

/// The fields of a validated v4 start, with its destination resolved.
#[derive(Debug)]
pub struct StartV4 {
    /// The command's id.
    pub id: i64,
    /// The conchd address.
    pub server: String,
    /// Where the helper reads its login.
    pub credential: VoiceControlCredential,
    /// The principal the login must resolve to.
    pub principal_id: i64,
    /// The destination to join.
    pub destination: Destination,
    /// Whether the microphone starts muted.
    pub muted: bool,
    /// Whether playback starts deafened.
    pub deafened: bool,
}

struct StartFields {
    server: String,
    credential: VoiceControlCredential,
    principal_id: i64,
    channel: Option<String>,
    call: Option<String>,
    muted: bool,
    deafened: bool,
}

wire_object!(StartFields, "a v4 start", unknown = ignored, {
    server: required,
    credential: required,
    principal_id: required,
    channel: maybe,
    call: maybe,
    muted: required,
    deafened: required,
});

/// Validates the canonical, unpadded base64url id of a private call attempt.
#[must_use]
pub fn valid_call_id(id: &str) -> bool {
    let bytes = id.as_bytes();
    bytes.len() == 22
        && bytes[..21]
            .iter()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_'))
        && matches!(bytes[21], b'A' | b'Q' | b'g' | b'w')
}

/// A v4 start or a command whose body v4 carries over from v3.
#[derive(Debug)]
pub enum CommandV4 {
    /// An initial start, or a second start to be refused by the session.
    Start(StartV4),
    /// `get_call_quality`: one [`CallQualityV4`] for each participant sampled, then the ack.
    GetCallQuality {
        /// The command's id.
        id: i64,
    },
    /// A command with the same fields and semantics in v3 and v4.
    Carried(VoiceControlCommandV3),
}

/// Reads one v4 command, following the shared framing and id rules before
/// interpreting the version's destination or the carried command fields.
///
/// # Errors
///
/// Returns the fixed protocol refusal and the command id when available.
pub fn parse_command_v4(line: &[u8]) -> Result<CommandV4, VoiceControlRefusal> {
    let (text, head) = frame(line)?;
    head.check_schema_is(VOICE_CONTROL_SCHEMA_V4)?;
    let id = match head.id {
        Some(Loose::Whole(id)) if id_in_range(id) => id,
        _ => return Err(refused(VoiceControlErrorCode::Invalid, None)),
    };
    let invalid = refused(VoiceControlErrorCode::Invalid, Some(id));
    if head.kind_word() == Some("start") {
        let fields: StartFields = typed(text, Some(id))?;
        let destination = match (fields.channel, fields.call) {
            (Some(channel), None) if check_channel(&channel).is_ok() => {
                Destination::Channel(channel)
            }
            (None, Some(call)) if valid_call_id(&call) => Destination::Call(call),
            _ => return Err(invalid),
        };
        if fields.principal_id <= 0 || check_server(&fields.server).is_err() {
            return Err(invalid);
        }
        return Ok(CommandV4::Start(StartV4 {
            id,
            server: fields.server,
            credential: fields.credential,
            principal_id: fields.principal_id,
            destination,
            muted: fields.muted,
            deafened: fields.deafened,
        }));
    }
    if head.kind_word() == Some(GET_CALL_QUALITY) {
        return Ok(CommandV4::GetCallQuality { id });
    }
    let mut fields: serde_json::Map<String, serde_json::Value> = typed(text, Some(id))?;
    fields.insert("schema".into(), VOICE_CONTROL_SCHEMA_V3.into());
    let carried = serde_json::to_vec(&fields).map_err(|_| invalid)?;
    parse_command_v3(&carried).map(CommandV4::Carried)
}

/// Writes a v4 event whose fields are carried over from v3.
///
/// # Errors
///
/// The v3 writer's validation or framing error.
pub fn carried_event_v4(event: &impl VoiceControlMessage) -> Result<String, Error> {
    let line = to_line(event)?;
    Ok(line.replacen(
        "\"schema\":\"conch.voice_control.v3\"",
        "\"schema\":\"conch.voice_control.v4\"",
        1,
    ))
}

/// One participant's part of a call, as a `call_quality` says it. A metric nothing is known
/// of is left out.
#[derive(Clone, Copy, PartialEq, Eq)]
pub struct CallQualityV4 {
    /// The person: the id the owner's roster has for them.
    pub principal_id: i64,
    /// Packets lost since the sample before, of those expected, in hundredths of a percent.
    pub loss_basis_points: Option<u64>,
    /// How unevenly their packets arrive, in microseconds.
    pub jitter_us: Option<u64>,
    /// The round trip to the media server, in microseconds.
    pub rtt_us: Option<u64>,
}

/// Shows that it is a sample, and nothing of whose or how good.
impl fmt::Debug for CallQualityV4 {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("CallQualityV4(..)")
    }
}

#[derive(Serialize)]
struct CallQualityLine<'a> {
    schema: &'a str,
    kind: &'a str,
    seq: i64,
    principal_id: i64,
    #[serde(skip_serializing_if = "Option::is_none")]
    loss_basis_points: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    jitter_us: Option<u64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    rtt_us: Option<u64>,
}

/// Writes a `call_quality` event under `schema`: v4's name, or that of a version that carries
/// it over.
pub(crate) fn call_quality_line(
    schema: &str,
    seq: i64,
    quality: &CallQualityV4,
) -> Result<String, Error> {
    let invalid = |problem: &str| Error::Invalid {
        what: "voice control message",
        problem: problem.into(),
    };
    let safe = |n: Option<u64>| n.is_none_or(|n| n <= VOICE_CONTROL_MAX_ID.unsigned_abs());
    if !id_in_range(seq) || quality.principal_id <= 0 {
        return Err(invalid("a call_quality needs a seq and a principal_id"));
    }
    if quality
        .loss_basis_points
        .is_some_and(|loss| loss > VOICE_CONTROL_V4_MAX_LOSS_BASIS_POINTS)
    {
        return Err(invalid("loss_basis_points is over 10000"));
    }
    if !safe(quality.jitter_us) || !safe(quality.rtt_us) {
        return Err(invalid("a call_quality metric is no safe integer"));
    }
    encode_line(&CallQualityLine {
        schema,
        kind: CALL_QUALITY,
        seq,
        principal_id: quality.principal_id,
        loss_basis_points: quality.loss_basis_points,
        jitter_us: quality.jitter_us,
        rtt_us: quality.rtt_us,
    })
}

/// Writes a v4 `call_quality` event.
///
/// # Errors
///
/// A value outside what the schema allows.
pub fn call_quality_line_v4(seq: i64, quality: &CallQualityV4) -> Result<String, Error> {
    call_quality_line(VOICE_CONTROL_SCHEMA_V4, seq, quality)
}

#[derive(Serialize)]
struct Processing {
    echo_cancellation: bool,
    noise_suppression: bool,
}

#[derive(Serialize)]
struct StateV4 {
    #[serde(flatten)]
    state: VoiceControlStateV3,
    processing: Processing,
}

/// Writes a v4 state with the echo module's two processing flags.
///
/// # Errors
///
/// Returns a validation or encoding error if the state cannot be written.
pub fn state_line_v4(mut state: VoiceControlStateV3, echo_enabled: bool) -> Result<String, Error> {
    state.share_audio_streams.clear();
    state.validate()?;
    state.schema = VOICE_CONTROL_SCHEMA_V4.to_owned();
    encode_line(&StateV4 {
        state,
        processing: Processing {
            echo_cancellation: echo_enabled,
            noise_suppression: echo_enabled,
        },
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::control_v5::{CommandV5, call_quality_line_v5, parse_command_v5};
    use crate::control_v6::{CommandV6, call_quality_line_v6, parse_command_v6};

    /// `pkg/schema/testdata`, read in place.
    fn fixture(name: &str) -> String {
        let path = std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
            .join("../../../pkg/schema/testdata")
            .join(name);
        std::fs::read_to_string(&path).unwrap_or_else(|e| panic!("read {}: {e}", path.display()))
    }

    /// Go's indented encoding as the one line Go's writer writes.
    fn compact(text: &str) -> String {
        text.split_whitespace().collect()
    }

    #[derive(serde::Deserialize)]
    struct Golden {
        seq: i64,
        principal_id: i64,
        loss_basis_points: Option<u64>,
        jitter_us: Option<u64>,
        rtt_us: Option<u64>,
    }

    /// The Go goldens are written byte for byte, in v4 and in the versions that carry it over.
    #[test]
    fn a_sample_is_written_as_go_writes_it() {
        for name in [
            "event-call-quality.json",
            "event-call-quality-partial.json",
            "event-call-quality-no-metrics.json",
        ] {
            let golden = compact(&fixture(&format!("voice-control-v4/{name}")));
            let read: Golden = serde_json::from_str(&golden).unwrap();
            let quality = CallQualityV4 {
                principal_id: read.principal_id,
                loss_basis_points: read.loss_basis_points,
                jitter_us: read.jitter_us,
                rtt_us: read.rtt_us,
            };
            for (line, schema) in [
                (call_quality_line_v4(read.seq, &quality), "v4"),
                (call_quality_line_v5(read.seq, &quality), "v5"),
                (call_quality_line_v6(read.seq, &quality), "v6"),
            ] {
                let want = golden.replace("voice_control.v4", &format!("voice_control.{schema}"));
                assert_eq!(line.unwrap().trim_end(), want, "{name} in {schema}");
            }
        }
    }

    /// What Go's reader refuses of a sample is never written.
    #[test]
    fn a_sample_the_schema_refuses_is_not_written() {
        let good = CallQualityV4 {
            principal_id: 9,
            loss_basis_points: Some(10_000),
            jitter_us: Some(0),
            rtt_us: Some(0),
        };
        assert!(call_quality_line_v4(12, &good).is_ok());
        let over = VOICE_CONTROL_MAX_ID.unsigned_abs() + 1;
        for (what, bad) in [
            (
                "nobody",
                CallQualityV4 {
                    principal_id: 0,
                    ..good
                },
            ),
            (
                "loss",
                CallQualityV4 {
                    loss_basis_points: Some(10_001),
                    ..good
                },
            ),
            (
                "jitter",
                CallQualityV4 {
                    jitter_us: Some(over),
                    ..good
                },
            ),
            (
                "round trip",
                CallQualityV4 {
                    rtt_us: Some(over),
                    ..good
                },
            ),
        ] {
            assert!(call_quality_line_v4(12, &bad).is_err(), "{what}");
        }
        assert!(call_quality_line_v4(0, &good).is_err(), "no seq");
    }

    #[test]
    fn the_command_is_read_in_every_version_that_has_it() {
        let v4 = compact(&fixture("voice-control-v4/command-get-call-quality.json"));
        let Ok(CommandV4::GetCallQuality { id }) = parse_command_v4(v4.as_bytes()) else {
            panic!("v4");
        };
        let v5 = v4.replace("voice_control.v4", "voice_control.v5");
        assert!(matches!(
            parse_command_v5(v5.as_bytes()),
            Ok(CommandV5::GetCallQuality { id: read }) if read == id
        ));
        let v6 = v4.replace("voice_control.v4", "voice_control.v6");
        assert!(matches!(
            parse_command_v6(v6.as_bytes()),
            Ok(CommandV6::Carried(CommandV5::GetCallQuality { id: read })) if read == id
        ));
        // It has no place before v4.
        let v3 = v4.replace("voice_control.v4", "voice_control.v3");
        assert_eq!(
            parse_command_v3(v3.as_bytes()).unwrap_err().code,
            VoiceControlErrorCode::UnknownKind
        );
    }

    #[test]
    fn debug_shows_nobody() {
        let shown = format!(
            "{:?}",
            CallQualityV4 {
                principal_id: 48_151,
                loss_basis_points: Some(162),
                jitter_us: Some(342),
                rtt_us: None,
            }
        );
        assert_eq!(shown, "CallQualityV4(..)");
    }
}
