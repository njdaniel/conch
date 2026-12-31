//! How loud each person's voice is played, in `conch.voice_control.v6`
//! (`pkg/schema/voice_control_v6.go`, issue #3576).
//!
//! v6 is v5 with one more command, `set_volumes`. Every other line is v5's under v6's name,
//! read and written by the v5 rules. Who is turned down, and how far, is never shown by
//! `Debug`.

use std::collections::BTreeSet;
use std::fmt;

use crate::Error;
use crate::control::{
    Loose, VoiceControlErrorCode, VoiceControlMessage, VoiceControlRefusal, frame, id_in_range,
    refused, typed,
};
use crate::control_v3::VoiceControlStateV3;
use crate::control_v4::{CallQualityV4, call_quality_line};
use crate::control_v5::{
    CommandV5, ShareAudioSelectionV5, VOICE_CONTROL_SCHEMA_V5, carried_event_v5, parse_command_v5,
    state_line_v5,
};
use crate::types::wire_object;

/// The schema carried by every v6 line except the hello.
pub const VOICE_CONTROL_SCHEMA_V6: &str = "conch.voice_control.v6";
/// The most people one `set_volumes` names.
pub const VOICE_CONTROL_MAX_VOLUMES_PER_LINE: usize = 64;
/// Full volume, in percent: as sent (`schema.MaxVoiceVolumePercent`).
const MAX_VOICE_VOLUME_PERCENT: u8 = 100;
/// The kind v6 adds.
const SET_VOLUMES: &str = "set_volumes";

/// How loud one person's voice is played.
#[derive(Clone, Copy, PartialEq, Eq)]
pub struct VolumeV6 {
    /// The person, 1 to [`crate::VOICE_CONTROL_MAX_ID`]. They need not be in the room.
    pub principal_id: i64,
    /// 0 (silence) to 100 (as sent).
    pub volume_percent: u8,
}

wire_object!(VolumeV6, "a voice control volume", unknown = ignored, {
    principal_id: required,
    volume_percent: required,
});

impl fmt::Debug for VolumeV6 {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("VolumeV6(..)")
    }
}

/// A validated `set_volumes`.
#[derive(Clone, PartialEq, Eq)]
pub struct SetVolumesV6 {
    /// The command's id.
    pub id: i64,
    /// Each person named, once.
    pub volumes: Vec<VolumeV6>,
    /// Whether the next `set_volumes` belongs with this one.
    pub more: bool,
}

impl fmt::Debug for SetVolumesV6 {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("SetVolumesV6")
            .field("id", &self.id)
            .field("more", &self.more)
            .finish_non_exhaustive()
    }
}

/// The fields of a `set_volumes` beyond the head.
struct Body {
    volumes: Vec<VolumeV6>,
    more: bool,
}

wire_object!(Body, "a voice control set_volumes", unknown = ignored, {
    volumes: required,
    more: required,
});

/// A v6 command.
#[derive(Debug)]
pub enum CommandV6 {
    /// A `set_volumes`.
    SetVolumes(SetVolumesV6),
    /// Any other command, whose fields and rules are v5's.
    Carried(CommandV5),
}

/// Reads one v6 command, with the framing and id rules of every version, and then v5's
/// rules for the body of a command it carries over.
///
/// # Errors
///
/// The fixed protocol refusal, and the command's id when it had a usable one.
pub fn parse_command_v6(line: &[u8]) -> Result<CommandV6, VoiceControlRefusal> {
    let (text, head) = frame(line)?;
    head.check_schema_is(VOICE_CONTROL_SCHEMA_V6)?;
    let id = match head.id {
        Some(Loose::Whole(id)) if id_in_range(id) => id,
        _ => return Err(refused(VoiceControlErrorCode::Invalid, None)),
    };
    let invalid = refused(VoiceControlErrorCode::Invalid, Some(id));
    if head.kind_word() != Some(SET_VOLUMES) {
        let mut fields: serde_json::Map<String, serde_json::Value> = typed(text, Some(id))?;
        fields.insert("schema".into(), VOICE_CONTROL_SCHEMA_V5.into());
        let carried = serde_json::to_vec(&fields).map_err(|_| invalid)?;
        return parse_command_v5(&carried).map(CommandV6::Carried);
    }
    let Body { volumes, more } = typed(text, Some(id))?;
    let mut named = BTreeSet::new();
    let sound = volumes.len() <= VOICE_CONTROL_MAX_VOLUMES_PER_LINE
        && volumes.iter().all(|volume| {
            id_in_range(volume.principal_id)
                && volume.volume_percent <= MAX_VOICE_VOLUME_PERCENT
                && named.insert(volume.principal_id)
        });
    if !sound {
        return Err(invalid);
    }
    Ok(CommandV6::SetVolumes(SetVolumesV6 { id, volumes, more }))
}

/// A line v5's writer wrote, under v6's name.
fn in_v6(line: &str) -> String {
    line.replacen(
        &format!("\"schema\":\"{VOICE_CONTROL_SCHEMA_V5}\""),
        &format!("\"schema\":\"{VOICE_CONTROL_SCHEMA_V6}\""),
        1,
    )
}

/// Writes a v6 event whose fields are carried over from v3 (an ack, a protocol error).
///
/// # Errors
///
/// The v5 writer's validation or framing error.
pub fn carried_event_v6(event: &impl VoiceControlMessage) -> Result<String, Error> {
    carried_event_v5(event).map(|line| in_v6(&line))
}

/// Writes a v6 `call_quality` event: v4's under v6's name.
///
/// # Errors
///
/// The v4 writer's error.
pub fn call_quality_line_v6(seq: i64, quality: &CallQualityV4) -> Result<String, Error> {
    call_quality_line(VOICE_CONTROL_SCHEMA_V6, seq, quality)
}

/// Writes a v6 state: the v5 state ([`state_line_v5`]) under v6's name.
///
/// # Errors
///
/// The v5 writer's validation or encoding error.
pub fn state_line_v6(
    state: VoiceControlStateV3,
    echo_enabled: bool,
    selection: Option<&ShareAudioSelectionV5>,
    participant_sid: Option<&str>,
) -> Result<String, Error> {
    state_line_v5(state, echo_enabled, selection, participant_sid).map(|line| in_v6(&line))
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::control_v3::{VOICE_CONTROL_SCHEMA_V3, VoiceControlAckV3};

    /// `pkg/schema/testdata`, read in place.
    fn fixture_text(name: &str) -> String {
        let path = std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
            .join("../../../pkg/schema/testdata")
            .join(name);
        std::fs::read_to_string(&path).unwrap_or_else(|e| panic!("read {}: {e}", path.display()))
    }

    /// Go's indented encoding as the one line Go's writer writes. For fixtures with no white
    /// space inside a string.
    fn compact(text: &str) -> String {
        text.split_whitespace().collect()
    }

    #[derive(serde::Deserialize)]
    struct Cases {
        cases: Vec<Case>,
    }

    #[derive(serde::Deserialize)]
    struct Case {
        name: String,
        direction: String,
        line: String,
        want: Want,
    }

    #[derive(serde::Deserialize)]
    struct Want {
        result: String,
        kind: Option<String>,
        code: Option<String>,
        id: Option<i64>,
    }

    /// Runs the command cases of one Go conformance document through this reader, and says
    /// how many there were.
    fn hold(document: &str, rename_from: &str) -> usize {
        let cases: Cases = serde_json::from_str(&fixture_text(document)).unwrap();
        let mut tried = 0;
        for case in cases.cases.iter().filter(|c| c.direction == "command") {
            if rename_from != VOICE_CONTROL_SCHEMA_V6
                && case.want.code.as_deref() == Some("unknown_schema")
            {
                continue;
            }
            tried += 1;
            let line = case.line.replace(rename_from, VOICE_CONTROL_SCHEMA_V6);
            let read = parse_command_v6(line.as_bytes());
            match case.want.result.as_str() {
                "accept" => assert_eq!(
                    matches!(read, Ok(CommandV6::SetVolumes(_))),
                    case.want.kind.as_deref() == Some(SET_VOLUMES),
                    "{}: {read:?}",
                    case.name
                ),
                "refuse" => {
                    let refusal = read.unwrap_err();
                    assert_eq!(
                        Some(refusal.code.as_str()),
                        case.want.code.as_deref(),
                        "{}",
                        case.name
                    );
                    assert_eq!(refusal.id, case.want.id, "{}", case.name);
                }
                other => panic!("{}: {other}", case.name),
            }
            if case.want.result == "accept" {
                assert!(parse_command_v6(line.as_bytes()).is_ok(), "{}", case.name);
            }
        }
        tried
    }

    /// Every command case of Go's conformance documents, read by this reader: accepted, or
    /// refused with the same code and id. v5's are read under v6's name.
    #[test]
    fn the_go_command_cases_hold() {
        assert!(hold("voice-control-v6/cases.json", VOICE_CONTROL_SCHEMA_V6) > 40);
        assert!(hold("voice-control-v5/cases.json", VOICE_CONTROL_SCHEMA_V5) > 10);
    }

    #[test]
    fn the_goldens_are_read_as_go_does() {
        let read = |name: &str| {
            parse_command_v6(compact(&fixture_text(&format!("voice-control-v6/{name}"))).as_bytes())
        };
        for (name, want, more) in [
            (
                "command-set-volumes.json",
                vec![(7, 0), (12, 35), (9_007_199_254_740_991, 100)],
                false,
            ),
            ("command-set-volumes-more.json", vec![(7, 0)], true),
            ("command-set-volumes-none.json", vec![], false),
        ] {
            let Ok(CommandV6::SetVolumes(c)) = read(name) else {
                panic!("{name}");
            };
            let volumes: Vec<(i64, u8)> = c
                .volumes
                .iter()
                .map(|v| (v.principal_id, v.volume_percent))
                .collect();
            assert_eq!((c.id, volumes, c.more), (2, want, more), "{name}");
        }
        assert!(matches!(
            read("command-start-channel.json"),
            Ok(CommandV6::Carried(CommandV5::Start(_)))
        ));
    }

    /// What this writes is v5's line with the schema renamed and nothing else.
    #[test]
    fn events_are_v5s_under_v6s_name() {
        let ack = VoiceControlAckV3::new(3, 2, None);
        assert_eq!(
            carried_event_v6(&ack).unwrap(),
            carried_event_v5(&ack)
                .unwrap()
                .replace(VOICE_CONTROL_SCHEMA_V5, VOICE_CONTROL_SCHEMA_V6)
        );
        let golden = compact(&fixture_text(
            "voice-control-v5/event-state-share-audio-off.json",
        ));
        let v3 = golden.replacen(VOICE_CONTROL_SCHEMA_V5, VOICE_CONTROL_SCHEMA_V3, 1);
        let state: VoiceControlStateV3 = serde_json::from_str(&v3).unwrap();
        assert_eq!(
            state_line_v6(state, true, None, None).unwrap().trim_end(),
            golden.replacen(VOICE_CONTROL_SCHEMA_V5, VOICE_CONTROL_SCHEMA_V6, 1)
        );
    }

    #[test]
    fn debug_shows_nobody() {
        let line = br#"{"schema":"conch.voice_control.v6","kind":"set_volumes","id":2,"volumes":[{"principal_id":48151,"volume_percent":23}],"more":false}"#;
        let command = parse_command_v6(line).unwrap();
        let CommandV6::SetVolumes(c) = &command else {
            panic!("not a set_volumes");
        };
        let shown = format!("{command:?} {:?}", c.volumes);
        assert!(!shown.contains("48151") && !shown.contains("23"), "{shown}");
    }
}
