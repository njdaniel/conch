//! The client of `conchd` that `conch-voice` uses, and nothing else: no audio and no LiveKit.
//!
//! Input: a server address, the login `conch login` stored (or the value of `CONCH_TOKEN`),
//! and a channel or private call attempt; and the lines of a managed helper's control protocol.
//! Output: who the login is, voice sessions, presence snapshots and the presence stream,
//! and the answers to transmit reports, as Rust copies of the wire types in `pkg/schema`;
//! or one [`Error`] that says which refusal or failure it was. The managed helper's
//! commands, read, and its events, written (`conch.voice_control.v1` through `v6`).
//! `pkg/schema` is the single source of truth; the types here are checked against its
//! golden fixtures.
//! Owns: nothing that outlives a call, other than the connections a [`Client`] keeps open
//! and the socket a [`PresenceStream`] reads. It never writes the credentials file, never
//! reads the environment, never retries and never logs.
//!
//! Secrets never reach output. The login token, every join token and every room name are
//! held in a [`Secret`], whose `Debug` is a placeholder and which has no `Display`; no
//! [`Error`] carries one, a request header, or the body of a session. That holds against a
//! peer that sends the request back, too: a document that fails to decode is described by
//! a position and never by its contents, and the client's own token is taken out of every
//! string an error or an end-of-stream reason keeps from an answer. A public type added
//! to this crate gets a line in `tests/secrets.rs`.
//!
//! The token goes only to the server the user named: in the `Authorization` header, never
//! after a redirect, never through a proxy from the environment, never over plain HTTP to
//! an `https` address, and never to a host other than the one its login is stored under.
//!
//! - [`ServerAddress`]: the address, and the key a login is stored under, as Go makes it.
//! - [`resolve_token`], [`default_config_dir`]: the stored login; [`stored_servers`]: the
//!   servers one is stored for.
//! - [`Client`]: [`Client::whoami`], [`Client::session_for`], [`Client::join_standing`],
//!   [`Client::transmit`], [`Client::presence`], [`Client::presence_stream`].
//! - [`parse_command`], [`parse_event`], [`to_line`]: the managed helper's control
//!   protocol (`docs/design/tui-voice.md`); [`parse_command_v2`], [`parse_event_v2`]: its
//!   version 2 (§20), which the hello offers beside v1; [`parse_command_v3`],
//!   [`parse_event_v3`]: its version 3, v2 and the sound of a screen share
//!   (`docs/design/linux-share-audio.md` §7), offered beside both by
//!   [`VoiceControlHelloV1::v1_v2_and_v3`].
//! - [`VoiceControlPipeAttachedV1`], [`validate_nonce`], [`parse_attached`]: the attach line
//!   a helper writes first when its events channel is an endpoint it connects to rather than
//!   fd 3 (`conch.voice_control_pipe.v1`; `docs/design/windows-desktop.md` §3.4,
//!   `docs/design/linux-desktop.md` §5.2). A spawn-to-pipe binding, not authentication; its
//!   nonce is the one secret-shaped value on a control channel, and its `Debug` redacts it.
//! - [`VoiceDevicesV1`]: the device list `conch-voice devices --json` writes.
//! - [`PresenceStream`]: snapshots in order, then a [`StreamEnd`].
//!
//! Design: `docs/design/conch-voice.md` §2, §5 to §8; the server it talks to is
//! `docs/design/voice-control-plane.md` §4, §6 and §8.

// CLAUDE.md: no unwrap/expect outside tests and main.
#![cfg_attr(test, allow(clippy::unwrap_used, clippy::expect_used))]

mod client;
mod control;
mod control_pipe;
mod control_v2;
mod control_v3;
mod control_v4;
mod control_v5;
mod control_v6;
mod error;
mod login;
mod mute_key_event;
mod presence;
mod private_call;
mod server;
mod types;
mod voice_devices;

pub use client::{Client, JoinStanding};
pub use control::{
    VOICE_CONTROL_ACK_TIMEOUT_MS, VOICE_CONTROL_CAPTURE_STOP_MS, VOICE_CONTROL_EVENT_FD,
    VOICE_CONTROL_EVENT_QUEUE_LINES, VOICE_CONTROL_GATE_SHUT_MS, VOICE_CONTROL_HELLO_TIMEOUT_MS,
    VOICE_CONTROL_LEAVE_EXIT_MS, VOICE_CONTROL_MAX_CHANNEL_BYTES,
    VOICE_CONTROL_MAX_HELPER_VERSION_BYTES, VOICE_CONTROL_MAX_ID, VOICE_CONTROL_MAX_IN_FLIGHT,
    VOICE_CONTROL_MAX_LINE_BYTES, VOICE_CONTROL_MAX_RETRY_IN_MS, VOICE_CONTROL_MAX_SERVER_BYTES,
    VOICE_CONTROL_MAX_VERSIONS, VOICE_CONTROL_OWNER_LOSS_EXIT_MS, VOICE_CONTROL_OWNER_POLL_MS,
    VOICE_CONTROL_SCHEMA_V1, VOICE_CONTROL_START_TIMEOUT_MS, VOICE_CONTROL_STOP_KILL_AFTER_MS,
    VOICE_CONTROL_STOP_TERM_AFTER_MS, VOICE_CONTROL_SUBCOMMAND, VoiceControlAckV1,
    VoiceControlBlock, VoiceControlCapture, VoiceControlCommand, VoiceControlCommandKind,
    VoiceControlCredential, VoiceControlErrorCode, VoiceControlEvent, VoiceControlEventKind,
    VoiceControlGetStateV1, VoiceControlHelloV1, VoiceControlLeaveV1, VoiceControlMessage,
    VoiceControlPhase, VoiceControlProtocolErrorV1, VoiceControlPtt, VoiceControlPttProblem,
    VoiceControlReason, VoiceControlRefusal, VoiceControlSetDeafenV1, VoiceControlSetMuteV1,
    VoiceControlStartV1, VoiceControlStateV1, parse_command, parse_event, to_line,
};
pub use control_pipe::{
    VOICE_CONTROL_PIPE_FLAG, VOICE_CONTROL_PIPE_NONCE_BYTES, VOICE_CONTROL_PIPE_NONCE_CHARS,
    VOICE_CONTROL_PIPE_NONCE_ENV, VOICE_CONTROL_PIPE_SCHEMA_V1, VoiceControlPipeAttachedV1,
    VoiceControlPipeKind, parse_attached, validate_nonce,
};
pub use control_v2::{
    VOICE_CONTROL_DEVICE_DEFAULT, VOICE_CONTROL_SCHEMA_V2, VoiceControlAckV2,
    VoiceControlCommandV2, VoiceControlEventV2, VoiceControlGetStateV2, VoiceControlLeaveV2,
    VoiceControlPlayback, VoiceControlProtocolErrorV2, VoiceControlSetDeafenV2,
    VoiceControlSetDevicesV2, VoiceControlSetMuteV2, VoiceControlSetTalkModeV2,
    VoiceControlStartV2, VoiceControlStateV2, VoiceControlTalkMode, parse_command_v2,
    parse_event_v2,
};
pub use control_v3::{
    VOICE_CONTROL_MAX_APPLICATION_NAME_BYTES, VOICE_CONTROL_MAX_SHARE_AUDIO_LABEL_BYTES,
    VOICE_CONTROL_MAX_SHARE_AUDIO_SOURCES, VOICE_CONTROL_MAX_SHARE_AUDIO_STREAMS,
    VOICE_CONTROL_SCHEMA_V3, VoiceControlAckV3, VoiceControlCommandKindV3, VoiceControlCommandV3,
    VoiceControlEventV3, VoiceControlGetStateV3, VoiceControlLeaveV3, VoiceControlProtocolErrorV3,
    VoiceControlSetDeafenV3, VoiceControlSetDevicesV3, VoiceControlSetMuteV3,
    VoiceControlSetShareAudioMuteV3, VoiceControlSetShareAudioV3, VoiceControlSetTalkModeV3,
    VoiceControlShareAudio, VoiceControlShareAudioProblem, VoiceControlShareAudioStreamReason,
    VoiceControlShareAudioStreamV3, VoiceControlStartV3, VoiceControlStateV3, VoiceShareAudioScope,
    parse_command_v3, parse_event_v3,
};
pub use control_v4::{
    CallQualityV4, CommandV4, Destination, StartV4, VOICE_CONTROL_SCHEMA_V4,
    VOICE_CONTROL_V4_MAX_LOSS_BASIS_POINTS, call_quality_line_v4, carried_event_v4,
    parse_command_v4, state_line_v4, valid_call_id,
};
pub use control_v5::{
    CommandV5, SetShareAudioV5, ShareAudioSelectionV5, ShareAudioTarget,
    VOICE_CONTROL_MAX_SHARE_AUDIO_APP_BYTES, VOICE_CONTROL_MAX_SHARE_AUDIO_APPS,
    VOICE_CONTROL_MAX_SHARE_AUDIO_WINDOW_BYTES, VOICE_CONTROL_SCHEMA_V5,
    VoiceControlShareAudioSelectionV5, call_quality_line_v5, carried_event_v5, parse_command_v5,
    state_line_v5, valid_share_audio_label,
};
pub use control_v6::{
    CommandV6, SetVolumesV6, VOICE_CONTROL_MAX_VOLUMES_PER_LINE, VOICE_CONTROL_SCHEMA_V6, VolumeV6,
    call_quality_line_v6, carried_event_v6, parse_command_v6, state_line_v6,
};
pub use error::{Error, Refusal, code};
pub use login::{TOKEN_ENV, credentials_path, default_config_dir, resolve_token, stored_servers};
#[cfg(windows)]
pub use login::{Unfollowed, open_unfollowed};
pub use mute_key_event::MuteKeyEventV1;
pub use presence::{CLOSE_VOICE_REMOVED, PresenceEvent, PresenceStream, StreamEnd};
pub use private_call::PrivateCallSession;
pub use server::ServerAddress;
pub use types::{
    Audience, AudienceKind, ErrorBody, JoinId, MAX_AUDIENCE_PRINCIPALS, Secret, Timestamp,
    VOICE_PRESENCE_SCHEMA_PARAM, VOICE_PRESENCE_SCHEMA_V1, VOICE_PRESENCE_SCHEMA_V2,
    VOICE_PRESENCE_SCHEMA_V3, VoiceParticipant, VoiceParticipantV2, VoiceParticipantV3,
    VoicePresenceRoom, VoicePresenceRoomV2, VoicePresenceRoomV3, VoicePresenceStateV1,
    VoicePresenceV1, VoicePresenceV2, VoicePresenceV3, VoiceRoomGrant, VoiceSessionRequestV1,
    VoiceSessionResponseV1, VoiceShareQuality, VoiceShareQualityV3, VoiceShareResolution,
    VoiceShareResolutionV3, VoiceTransmitReportV1, VoiceTransmitState, WhoAmIResponseV1,
};
pub use voice_devices::{
    VOICE_DEVICES_MAX_DESCRIPTION_CHARS, VOICE_DEVICES_MAX_LISTED, VOICE_DEVICES_MAX_NAME_BYTES,
    VOICE_DEVICES_SCHEMA_V1, VoiceDevice, VoiceDevicesConfig, VoiceDevicesPipeWire, VoiceDevicesV1,
    is_writable_device_name,
};

/// The crate's version, as built.
pub const VERSION: &str = env!("CARGO_PKG_VERSION");

#[cfg(test)]
mod tests {
    #[test]
    fn version_is_the_workspace_version() {
        assert_eq!(super::VERSION, env!("CARGO_PKG_VERSION"));
        assert!(!super::VERSION.is_empty());
    }
}
