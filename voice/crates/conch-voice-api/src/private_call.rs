//! The grant from POST /v1/calls/{call}/session (pkg/schema/private_call.go).

use crate::Error;
use crate::types::{Secret, Timestamp, invalid, wire_object};

/// The selected endpoint's grant to join one private call room.
#[derive(Debug)]
pub struct PrivateCallSession {
    schema: String,
    call_id: String,
    revision: i64,
    /// The LiveKit address for this room.
    pub livekit_url: String,
    /// The caller's participant identity.
    pub identity: String,
    /// This call attempt's room.
    pub room: Secret,
    /// The room-scoped, microphone-only join token.
    pub token: Secret,
    expires_at: Timestamp,
}

wire_object!(PrivateCallSession, "a private call session", unknown = ignored, {
    schema: required,
    call_id: required,
    revision: required,
    livekit_url: required,
    identity: required,
    room: required,
    token: required,
    expires_at: required,
});

impl PrivateCallSession {
    pub(crate) fn validate(&self, call: &str) -> Result<(), Error> {
        if self.schema != "conch.private_call_session.v1"
            || self.call_id != call
            || self.revision < 2
            || self.livekit_url.is_empty()
            || self.identity.is_empty()
            || self.room.is_empty()
            || self.token.is_empty()
            || self.expires_at.is_zero()
        {
            return Err(invalid("private call session")("invalid call grant".into()));
        }
        Ok(())
    }
}
