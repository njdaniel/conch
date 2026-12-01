//! Private-call destinations in conch.voice_control.v4 (pkg/schema/voice_control_v4.go).
//! The managed session uses the carried-over v3 commands and events.

use serde::Serialize;

use crate::control::{
    Loose, VoiceControlCredential, VoiceControlErrorCode, VoiceControlMessage, VoiceControlRefusal,
    check_channel, check_server, encode_line, frame, id_in_range, refused, typed,
};
use crate::control_v3::{
    VOICE_CONTROL_SCHEMA_V3, VoiceControlCommandV3, VoiceControlStateV3, parse_command_v3,
};
use crate::types::wire_object;
use crate::{Error, to_line};

/// The schema carried by every v4 line except the hello.
pub const VOICE_CONTROL_SCHEMA_V4: &str = "conch.voice_control.v4";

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
