//! Rust copies of the wire types the voice client uses.
//!
//! `pkg/schema` is the truth and these are copies of it (`voice.go`, `message_v2.go` for
//! [`Audience`], `timestamp.go`, `message.go` for [`ErrorBody`], `whoami.go` for
//! [`WhoAmIResponseV1`]; the managed helper's control protocol is in `control.rs`). The test at the end of
//! this file reads every golden fixture for these shapes from `pkg/schema/testdata`,
//! decodes it, encodes it again and compares the JSON; it also fails when a `voice-*`
//! fixture exists that no type here claims.
//!
//! How strict each type is follows the schema, type by type:
//!
//! - Presence, the session response and the error document tolerate fields they do not
//!   know, as the Go client's decoding does (`TestVoicePresenceUnknownFieldsTolerated`):
//!   they are read by a client that may be older than its server.
//! - The transmit report rejects them at every depth, as `DecodeVoiceTransmitReportV1`
//!   does. This client only ever writes a report; the strictness is here so the copy is
//!   faithful.
//! - The presence-state update also rejects unknown fields, as
//!   `DecodeVoicePresenceStateV1` does.
//! - A field the schema always writes must be present. `conchd` never leaves one out, and
//!   reading a missing `can_publish` as false would be guessing.
//! - Nothing is read more leniently than Go's `encoding/json` reads it. A document is a
//!   JSON object and a word such as an audience kind is a JSON string: serde's derived
//!   decoders would also take an array holding a struct's fields in order, or an object
//!   in place of an enum's name, and Go refuses both. So decoding is written out
//!   (`wire_object!`, `wire_words!`) and only encoding is derived.
//!
//! The `validate` methods make the checks the Go `Validate` methods make, in the same
//! order.

use std::fmt;

use serde::{Deserialize, Deserializer, Serialize, Serializer};

use crate::error::Error;

/// Implements `Deserialize` for a struct so that it decodes from a JSON object and from
/// nothing else, least of all from an array of its fields in order.
///
/// Each field is named with its rule: `required` (absent is an error), `optional` (absent
/// is the type's default), `maybe` (an `Option` that is `None` when absent, and whose
/// value, when present, must not be `null`), `recoverable` (a diagnostic that defaults
/// on absence or a decoding error), or `strict_audience` (an optional audience
/// that refuses fields it does not declare). A key that is no field is `ignored` or
/// `refused`, as the caller says. A field given twice is an error. None of the errors
/// repeats anything from the document.
macro_rules! wire_object {
    (
        $type:ident, $expecting:literal, unknown = $unknown:ident,
        { $($field:ident: $rule:ident),+ $(,)? }
    ) => {
        impl<'de> serde::Deserialize<'de> for $type {
            fn deserialize<D: serde::Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
                struct Object;
                impl<'de> serde::de::Visitor<'de> for Object {
                    type Value = $type;

                    fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
                        f.write_str($expecting)
                    }

                    fn visit_map<A: serde::de::MapAccess<'de>>(
                        self,
                        mut map: A,
                    ) -> Result<$type, A::Error> {
                        $(let mut $field = None;)+
                        while let Some(key) = map.next_key::<String>()? {
                            match key.as_str() {
                                $(stringify!($field) => {
                                    if $field.is_some() {
                                        return Err(<A::Error as serde::de::Error>::duplicate_field(
                                            stringify!($field),
                                        ));
                                    }
                                    $field = Some(map.next_value()?);
                                })+
                                _ => $crate::types::wire_object!(@unknown $unknown map A),
                            }
                        }
                        Ok($type {
                            $($field: $crate::types::wire_object!(@$rule $field A),)+
                        })
                    }
                }
                deserializer.deserialize_map(Object)
            }
        }
    };
    (@unknown ignored $map:ident $access:ident) => {{
        $map.next_value::<serde::de::IgnoredAny>()?;
    }};
    (@unknown refused $map:ident $access:ident) => {
        return Err(<$access::Error as serde::de::Error>::custom(
            "a field this shape does not declare",
        ))
    };
    (@required $field:ident $access:ident) => {
        $field.ok_or_else(|| {
            <$access::Error as serde::de::Error>::missing_field(stringify!($field))
        })?
    };
    (@optional $field:ident $access:ident) => {
        $field.unwrap_or_default()
    };
    // The value was decoded as the `Option`'s inner type, so a `null` was refused there.
    (@maybe $field:ident $access:ident) => {
        $field
    };
    (@recoverable $field:ident $access:ident) => {
        match $field {
            Some($crate::types::Recoverable::Valid(value)) => value,
            _ => Default::default(),
        }
    };
    (@strict_audience $field:ident $access:ident) => {
        $crate::types::from_strict_audience($field)
    };
}
pub(crate) use wire_object;

#[derive(Deserialize)]
#[serde(untagged)]
pub(crate) enum Recoverable<T> {
    Valid(T),
    Ignored(serde::de::IgnoredAny),
}

/// Implements `Deserialize` for an enum of words so that it decodes from a JSON string
/// that is exactly one of them, and from nothing else.
macro_rules! wire_words {
    ($type:ident, $problem:literal, { $($word:literal => $variant:ident),+ $(,)? }) => {
        impl<'de> Deserialize<'de> for $type {
            fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
                match String::deserialize(deserializer)?.as_str() {
                    $($word => Ok(Self::$variant),)+
                    _ => Err(serde::de::Error::custom($problem)),
                }
            }
        }
    };
}
pub(crate) use wire_words;

/// The value of `schema` in a v1 voice presence document.
pub const VOICE_PRESENCE_SCHEMA_V1: &str = "conch.voice_presence.v1";

/// The value of `schema` in a v2 voice presence document: v1 without the one-share rule
/// (`schema.VoicePresenceSchemaV2`, design `voice-multi-share.md` §2.2).
pub const VOICE_PRESENCE_SCHEMA_V2: &str = "conch.voice_presence.v2";

/// The value of `schema` in a v3 voice presence document with expanded share qualities.
pub const VOICE_PRESENCE_SCHEMA_V3: &str = "conch.voice_presence.v3";

/// The query parameter that names the presence version a caller reads
/// (`schema.VoicePresenceSchemaParam`). Absent means v1.
pub const VOICE_PRESENCE_SCHEMA_PARAM: &str = "schema";

/// The most principal ids a principals audience may list (`schema.MaxAudiencePrincipals`).
pub const MAX_AUDIENCE_PRINCIPALS: usize = 64;

/// A value that must never be printed: the login token, a join token, a room name.
///
/// `Debug` writes a fixed placeholder, and there is no `Display`, so a secret cannot reach
/// output through formatting. The only way to its text is [`Secret::expose`], which is
/// easy to find in review. It can be decoded from JSON; it can be encoded only in this
/// crate's own tests, so nothing built on this crate can serialise a session by accident.
///
/// A program built on this crate cannot serialise one, nor a grant or a session that
/// holds one:
///
/// ```compile_fail
/// let secret = conch_voice_api::Secret::new("conch_FAKE_not_a_token");
/// let _ = serde_json::to_string(&secret);
/// ```
///
/// ```compile_fail
/// fn encode(grant: &conch_voice_api::VoiceRoomGrant) -> String {
///     serde_json::to_string(grant).unwrap_or_default()
/// }
/// ```
///
/// ```compile_fail
/// fn encode(session: &conch_voice_api::VoiceSessionResponseV1) -> String {
///     serde_json::to_string(session).unwrap_or_default()
/// }
/// ```
///
/// The same code does build for a type that holds no secret, so what stops the three
/// above is the missing `Serialize` and nothing else:
///
/// ```
/// let audience = conch_voice_api::Audience::net(3);
/// let _ = serde_json::to_string(&audience);
/// fn encode(presence: &conch_voice_api::VoicePresenceV1) -> String {
///     serde_json::to_string(presence).unwrap_or_default()
/// }
/// ```
#[derive(Clone, PartialEq, Eq, Deserialize)]
#[cfg_attr(test, derive(Serialize))]
#[serde(transparent)]
pub struct Secret(String);

impl Secret {
    /// Wraps a secret value.
    pub fn new(value: impl Into<String>) -> Self {
        Self(value.into())
    }

    /// The secret itself. Pass it to the one thing that needs it; never format it.
    pub fn expose(&self) -> &str {
        &self.0
    }

    /// Whether there is nothing in it.
    pub fn is_empty(&self) -> bool {
        self.0.is_empty()
    }
}

impl fmt::Debug for Secret {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("<redacted>")
    }
}

/// A wire timestamp: an instant in UTC with millisecond precision (`schema.Timestamp`).
///
/// It encodes as `2026-10-09T12:00:45.000Z`: always UTC, always three fractional digits,
/// always `Z`. Decoding accepts any RFC 3339 timestamp and brings it to that form, as the
/// Go type does, so decoding and encoding again is stable. There is no clock here: this
/// type does not know what time it is.
#[derive(Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub struct Timestamp {
    unix_millis: i64,
}

/// Go's zero time, 0001-01-01T00:00:00Z, in milliseconds since the Unix epoch.
const ZERO_UNIX_MILLIS: i64 = -62_135_596_800_000;
const MILLIS_PER_DAY: i64 = 86_400_000;

impl Timestamp {
    /// Milliseconds since 1970-01-01T00:00:00Z.
    pub fn unix_millis(self) -> i64 {
        self.unix_millis
    }

    /// Whether this is Go's zero time, which the schema reads as "not set".
    pub fn is_zero(self) -> bool {
        self.unix_millis == ZERO_UNIX_MILLIS
    }

    /// Parses an RFC 3339 timestamp: `YYYY-MM-DDTHH:MM:SS`, an optional fraction, then `Z`
    /// or a `+HH:MM` or `-HH:MM` offset. Anything finer than a millisecond is dropped.
    pub fn parse(text: &str) -> Option<Self> {
        let b = text.as_bytes();
        if b.len() < 20 {
            return None;
        }
        let two = |at: usize| -> Option<i64> {
            match (b.get(at)?, b.get(at + 1)?) {
                (h, l) if h.is_ascii_digit() && l.is_ascii_digit() => {
                    Some(i64::from(h - b'0') * 10 + i64::from(l - b'0'))
                }
                _ => None,
            }
        };
        if b[4] != b'-' || b[7] != b'-' || b[10] != b'T' || b[13] != b':' || b[16] != b':' {
            return None;
        }
        let year = two(0)? * 100 + two(2)?;
        let (month, day) = (two(5)?, two(8)?);
        let (hour, minute, second) = (two(11)?, two(14)?, two(17)?);
        if !(1..=12).contains(&month)
            || !(1..=days_in_month(year, month)).contains(&day)
            || hour > 23
            || minute > 59
            || second > 59
        {
            return None;
        }

        let mut at = 19;
        let mut millis = 0;
        if b[at] == b'.' {
            at += 1;
            let digits = b[at..].iter().take_while(|c| c.is_ascii_digit()).count();
            if digits == 0 {
                return None;
            }
            for place in 0..3 {
                let digit = if place < digits {
                    b[at + place] - b'0'
                } else {
                    0
                };
                millis = millis * 10 + i64::from(digit);
            }
            at += digits;
        }

        let offset_minutes = match *b.get(at)? {
            b'Z' if at + 1 == b.len() => 0,
            sign @ (b'+' | b'-') if at + 6 == b.len() && b[at + 3] == b':' => {
                let (hours, minutes) = (two(at + 1)?, two(at + 4)?);
                if hours > 23 || minutes > 59 {
                    return None;
                }
                let offset = hours * 60 + minutes;
                if sign == b'-' { -offset } else { offset }
            }
            _ => return None,
        };

        let seconds =
            days_from_civil(year, month, day) * 86_400 + hour * 3600 + minute * 60 + second
                - offset_minutes * 60;
        let stamp = Self {
            unix_millis: seconds * 1000 + millis,
        };
        // An offset can carry the instant out of the years the wire form can write.
        (0..=9999).contains(&stamp.civil().0).then_some(stamp)
    }

    /// (year, month, day, hour, minute, second, millisecond), in UTC.
    fn civil(self) -> (i64, i64, i64, i64, i64, i64, i64) {
        let days = self.unix_millis.div_euclid(MILLIS_PER_DAY);
        let in_day = self.unix_millis.rem_euclid(MILLIS_PER_DAY);
        let (year, month, day) = civil_from_days(days);
        (
            year,
            month,
            day,
            in_day / 3_600_000,
            in_day / 60_000 % 60,
            in_day / 1000 % 60,
            in_day % 1000,
        )
    }
}

fn is_leap(year: i64) -> bool {
    (year % 4 == 0 && year % 100 != 0) || year % 400 == 0
}

fn days_in_month(year: i64, month: i64) -> i64 {
    match month {
        2 if is_leap(year) => 29,
        2 => 28,
        4 | 6 | 9 | 11 => 30,
        _ => 31,
    }
}

/// Days from 1970-01-01 to the given date in the proleptic Gregorian calendar.
fn days_from_civil(year: i64, month: i64, day: i64) -> i64 {
    // Count years from March, so the leap day is the last day of the year.
    let year = if month <= 2 { year - 1 } else { year };
    let era = year.div_euclid(400);
    let year_of_era = year.rem_euclid(400);
    let month_from_march = (month + 9) % 12;
    let day_of_year = (153 * month_from_march + 2) / 5 + day - 1;
    let day_of_era = year_of_era * 365 + year_of_era / 4 - year_of_era / 100 + day_of_year;
    era * 146_097 + day_of_era - 719_468
}

/// The inverse of [`days_from_civil`].
fn civil_from_days(days: i64) -> (i64, i64, i64) {
    let days = days + 719_468;
    let era = days.div_euclid(146_097);
    let day_of_era = days.rem_euclid(146_097);
    let year_of_era =
        (day_of_era - day_of_era / 1460 + day_of_era / 36_524 - day_of_era / 146_096) / 365;
    let day_of_year = day_of_era - (365 * year_of_era + year_of_era / 4 - year_of_era / 100);
    let month_from_march = (5 * day_of_year + 2) / 153;
    let day = day_of_year - (153 * month_from_march + 2) / 5 + 1;
    let month = if month_from_march < 10 {
        month_from_march + 3
    } else {
        month_from_march - 9
    };
    let year = year_of_era + era * 400 + i64::from(month <= 2);
    (year, month, day)
}

impl fmt::Display for Timestamp {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        let (year, month, day, hour, minute, second, millis) = self.civil();
        write!(
            f,
            "{year:04}-{month:02}-{day:02}T{hour:02}:{minute:02}:{second:02}.{millis:03}Z"
        )
    }
}

impl fmt::Debug for Timestamp {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "Timestamp({self})")
    }
}

impl Serialize for Timestamp {
    fn serialize<S: Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        serializer.collect_str(self)
    }
}

impl<'de> Deserialize<'de> for Timestamp {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        let text = String::deserialize(deserializer)?;
        Self::parse(&text).ok_or_else(|| serde::de::Error::custom("invalid RFC 3339 timestamp"))
    }
}

/// Which of the two scoped audiences an [`Audience`] is (`schema.AudienceKind`). A kind
/// outside these two fails the whole document, as it does in Go: an audience a reader does
/// not understand must never widen what it shows (ADR-005).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum AudienceKind {
    /// The members and monitors of one net.
    Net,
    /// An explicit list of principals.
    Principals,
}

wire_words!(AudienceKind, "an audience kind that is not net or principals", {
    "net" => Net,
    "principals" => Principals,
});

/// The audience a room, a grant or a report is for (`schema.Audience`). Where one of these
/// is optional, absent means the whole channel.
///
/// The fields are the wire's, flat: exactly one of `net_id` and `principal_ids` is set,
/// chosen by `kind`. [`Audience::validate`] checks that.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct Audience {
    /// Which shape this is.
    pub kind: AudienceKind,
    /// The net, for kind `net`; otherwise 0 and not written.
    #[serde(skip_serializing_if = "is_zero")]
    pub net_id: i64,
    /// The principals, for kind `principals`; otherwise empty and not written.
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub principal_ids: Vec<i64>,
}

wire_object!(Audience, "an audience object", unknown = ignored, {
    kind: required,
    net_id: optional,
    principal_ids: optional,
});

// serde's skip_serializing_if hands the field by reference.
#[allow(clippy::trivially_copy_pass_by_ref)]
fn is_zero(n: &i64) -> bool {
    *n == 0
}

impl Audience {
    /// The audience of one net.
    pub fn net(net_id: i64) -> Self {
        Self {
            kind: AudienceKind::Net,
            net_id,
            principal_ids: Vec::new(),
        }
    }

    /// An explicit list of principals.
    pub fn principals(principal_ids: Vec<i64>) -> Self {
        Self {
            kind: AudienceKind::Principals,
            net_id: 0,
            principal_ids,
        }
    }

    /// Checks what `schema.Audience.Validate` checks.
    pub fn validate(&self) -> Result<(), Error> {
        self.check().map_err(invalid("audience"))
    }

    fn check(&self) -> Result<(), String> {
        match self.kind {
            AudienceKind::Net => {
                if self.net_id <= 0 {
                    return Err(format!(
                        "audience net_id must be positive, got {}",
                        self.net_id
                    ));
                }
                if !self.principal_ids.is_empty() {
                    return Err("audience of kind net must not list principal_ids".into());
                }
            }
            AudienceKind::Principals => {
                if self.net_id != 0 {
                    return Err("audience of kind principals must not carry net_id".into());
                }
                let ids = &self.principal_ids;
                if ids.is_empty() {
                    return Err(
                        "audience of kind principals must list at least one principal_id".into(),
                    );
                }
                if ids.len() > MAX_AUDIENCE_PRINCIPALS {
                    return Err(format!(
                        "audience lists {} principal_ids, more than the maximum {MAX_AUDIENCE_PRINCIPALS}",
                        ids.len()
                    ));
                }
                let mut seen = std::collections::BTreeSet::new();
                for &id in ids {
                    if id <= 0 {
                        return Err(format!("audience principal_id must be positive, got {id}"));
                    }
                    if !seen.insert(id) {
                        return Err(format!("audience lists principal_id {id} more than once"));
                    }
                }
            }
        }
        Ok(())
    }
}

/// Names an audience for the one-room-per-audience rule (`audienceKey` in Go): the whole
/// channel, one net, or one set of principals whatever their order.
#[derive(PartialEq, Eq, PartialOrd, Ord)]
enum AudienceKey {
    Channel,
    Net(i64),
    Principals(Vec<i64>),
}

fn audience_key(audience: Option<&Audience>) -> AudienceKey {
    match audience {
        None => AudienceKey::Channel,
        Some(a) if a.kind == AudienceKind::Net => AudienceKey::Net(a.net_id),
        Some(a) => {
            let mut ids = a.principal_ids.clone();
            ids.sort_unstable();
            AudienceKey::Principals(ids)
        }
    }
}

pub(crate) fn invalid(what: &'static str) -> impl Fn(String) -> Error {
    move |problem| Error::Invalid { what, problem }
}

/// One room a voice session may join (`schema.VoiceRoomGrant`).
///
/// `room` and `token` are opaque and secret: this type's `Debug` shows neither.
#[derive(Debug, Clone, PartialEq, Eq)]
#[cfg_attr(test, derive(Serialize))]
pub struct VoiceRoomGrant {
    /// The LiveKit room name `conchd` created.
    pub room: Secret,
    /// The signed LiveKit access token for this one room.
    pub token: Secret,
    /// Whether the token lets the caller publish a microphone track.
    pub can_publish: bool,
    /// When the token stops starting connections. Short on purpose: it means "connect
    /// now", not a deadline to schedule against.
    pub expires_at: Timestamp,
    /// The audience the room carries; `None` is the whole channel.
    #[cfg_attr(test, serde(skip_serializing_if = "Option::is_none"))]
    pub audience: Option<Audience>,
}

wire_object!(VoiceRoomGrant, "a voice room grant object", unknown = ignored, {
    room: required,
    token: required,
    can_publish: required,
    expires_at: required,
    audience: optional,
});

impl VoiceRoomGrant {
    fn check(&self) -> Result<(), String> {
        if self.room.is_empty() {
            return Err("voice room grant room is required".into());
        }
        if self.token.is_empty() {
            return Err("voice room grant token is required".into());
        }
        if self.expires_at.is_zero() {
            return Err("voice room grant expires_at is required".into());
        }
        match &self.audience {
            Some(audience) => audience.check(),
            None => Ok(()),
        }
    }
}

/// The name of one press of Join (`schema.VoiceSessionRequestV1.JoinID`, issue #3879): 16
/// to 64 ASCII letters, digits, `-` and `_`.
///
/// `conchd` keeps the last one it gave a session to, and so knows which of a person's
/// devices is theirs in voice. It is no credential and admits nobody, but it is nobody's
/// business either: `Debug` writes a placeholder, there is no `Display`, and no error of this
/// crate repeats it.
#[derive(Clone, PartialEq, Eq, Serialize)]
#[serde(transparent)]
pub struct JoinId(String);

/// The shortest and the longest name of a join, in characters.
const JOIN_ID_CHARS: std::ops::RangeInclusive<usize> = 16..=64;

impl JoinId {
    /// The name made of 128 random bits, in hexadecimal. The bits are the caller's: this
    /// crate has no source of them.
    pub fn from_random(bits: u128) -> Self {
        Self(format!("{bits:032x}"))
    }

    /// The name itself, for the scrubber that keeps it out of the output. Never format it.
    pub fn expose(&self) -> &str {
        &self.0
    }
}

impl fmt::Debug for JoinId {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("<join>")
    }
}

impl<'de> Deserialize<'de> for JoinId {
    fn deserialize<D: Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        let name = String::deserialize(deserializer)?;
        let usable = JOIN_ID_CHARS.contains(&name.len())
            && name
                .bytes()
                .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_');
        if usable {
            Ok(Self(name))
        } else {
            Err(serde::de::Error::custom(
                "a join_id that is not 16 to 64 letters, digits, '-' and '_'",
            ))
        }
    }
}

/// The optional body of `POST /v1/channels/{channel}/voice/session`
/// (`schema.VoiceSessionRequestV1`, issue #3879): which join the session is for. The default,
/// which names none, is sent as no body at all.
#[derive(Debug, Clone, PartialEq, Eq, Default, Serialize)]
pub struct VoiceSessionRequestV1 {
    /// The press of Join.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub join_id: Option<JoinId>,
    /// That no press made the request: `conchd` refuses it
    /// ([`Error::SessionReplaced`](crate::Error::SessionReplaced)) while another join is the
    /// person's current one. It needs a `join_id`.
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub rejoin: bool,
}

wire_object!(VoiceSessionRequestV1, "a voice session request object", unknown = refused, {
    join_id: maybe,
    rejoin: optional,
});

impl VoiceSessionRequestV1 {
    /// Checks what `schema.VoiceSessionRequestV1.Validate` checks beyond the join's name,
    /// which is valid by its type: a rejoin names its join.
    pub fn validate(&self) -> Result<(), Error> {
        if self.rejoin && self.join_id.is_none() {
            return Err(invalid("voice session request")(
                "rejoin needs a join_id".into(),
            ));
        }
        Ok(())
    }
}

/// The body of `POST /v1/channels/{channel}/voice/session`: everything needed to connect
/// (`schema.VoiceSessionResponseV1`).
#[derive(Debug, Clone, PartialEq, Eq)]
#[cfg_attr(test, derive(Serialize))]
pub struct VoiceSessionResponseV1 {
    /// The `ws://` or `wss://` address of LiveKit, exactly as the operator configured it.
    pub livekit_url: String,
    /// The caller's LiveKit participant identity, the same in every room.
    pub identity: String,
    /// One grant per room the caller may join; never empty.
    pub rooms: Vec<VoiceRoomGrant>,
    /// The identity `conchd` would issue the caller's companion under, present when the
    /// server names one (issue #897). Absent, as from an older server, and empty both mean
    /// no companion; read it with [`VoiceSessionResponseV1::companion_identity`].
    #[cfg_attr(test, serde(skip_serializing_if = "String::is_empty"))]
    companion_identity: String,
}

wire_object!(VoiceSessionResponseV1, "a voice session object", unknown = ignored, {
    livekit_url: required,
    identity: required,
    rooms: required,
    companion_identity: optional,
});

impl VoiceSessionResponseV1 {
    /// Checks what `schema.VoiceSessionResponseV1.Validate` checks: an address and an
    /// identity, at least one grant, every grant with a room, a token and an expiry, and
    /// no two grants for the same audience.
    pub fn validate(&self) -> Result<(), Error> {
        self.check().map_err(invalid("voice session"))
    }

    fn check(&self) -> Result<(), String> {
        if self.livekit_url.is_empty() {
            return Err("voice session livekit_url is required".into());
        }
        if self.identity.is_empty() {
            return Err("voice session identity is required".into());
        }
        if self.rooms.is_empty() {
            return Err("voice session rooms must list at least one grant".into());
        }
        if self.companion_identity == self.identity {
            return Err("voice session companion_identity must differ from identity".into());
        }
        let mut seen = std::collections::BTreeSet::new();
        for grant in &self.rooms {
            grant.check()?;
            if !seen.insert(audience_key(grant.audience.as_ref())) {
                return Err("voice session lists more than one grant for the same audience".into());
            }
        }
        Ok(())
    }

    /// The identity of the caller's companion, if the server named one. An empty value is
    /// the same as none. A valid session never names the caller's own identity.
    pub fn companion_identity(&self) -> Option<&str> {
        Some(self.companion_identity.as_str()).filter(|identity| !identity.is_empty())
    }

    /// The grant for the channel-wide room: the one with no audience. A valid session has
    /// at most one.
    pub fn channel_grant(&self) -> Option<&VoiceRoomGrant> {
        self.rooms.iter().find(|grant| grant.audience.is_none())
    }
}

/// One principal connected to a voice room (`schema.VoiceParticipant`).
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct VoiceParticipant {
    /// The connected principal.
    pub principal_id: i64,
    /// Whether the participant may transmit in this room.
    pub can_publish: bool,
    /// Whether the participant was talking on `conchd`'s last pass.
    pub transmitting: bool,
    /// When the participant connected.
    pub joined_at: Timestamp,
    /// Whether the participant holds the room's screen share (issue #443). Absent, as from
    /// a server that has no screen share, is false.
    #[serde(skip_serializing_if = "is_false")]
    pub sharing: bool,
    /// Whether the share carries sound. Never true without `sharing`.
    #[serde(skip_serializing_if = "is_false")]
    pub sharing_audio: bool,
    /// Whether the participant holds a camera claim (ADR-015). Absent, as from a server
    /// that has no camera, is false. This client never holds one (the Rust helper gets
    /// no video); it reads the field as presence shows it.
    #[serde(skip_serializing_if = "is_false")]
    pub camera: bool,
}

wire_object!(VoiceParticipant, "a voice participant object", unknown = ignored, {
    principal_id: required,
    can_publish: required,
    transmitting: required,
    joined_at: required,
    sharing: optional,
    sharing_audio: optional,
    camera: optional,
});

fn is_false(b: &bool) -> bool {
    !*b
}

impl VoiceParticipant {
    fn check(&self) -> Result<(), String> {
        if self.principal_id <= 0 {
            return Err(format!(
                "voice participant principal_id must be positive, got {}",
                self.principal_id
            ));
        }
        if self.transmitting && !self.can_publish {
            return Err(format!(
                "voice participant {} cannot be transmitting without can_publish",
                self.principal_id
            ));
        }
        if self.sharing && !self.can_publish {
            return Err(format!(
                "voice participant {} cannot be sharing without can_publish",
                self.principal_id
            ));
        }
        if self.sharing_audio && !self.sharing {
            return Err(format!(
                "voice participant {} cannot have sharing_audio without sharing",
                self.principal_id
            ));
        }
        if self.camera && !self.can_publish {
            return Err(format!(
                "voice participant {} cannot have a camera without can_publish",
                self.principal_id
            ));
        }
        if self.joined_at.is_zero() {
            return Err("voice participant joined_at is required".into());
        }
        Ok(())
    }
}

/// One voice room as presence shows it: its audience and who is in it
/// (`schema.VoicePresenceRoom`). It has no room name and no token.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct VoicePresenceRoom {
    /// The audience the room carries; `None` is the whole channel.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub audience: Option<Audience>,
    /// Every principal connected to the room, ordered by id.
    pub participants: Vec<VoiceParticipant>,
}

wire_object!(VoicePresenceRoom, "a voice presence room object", unknown = ignored, {
    audience: optional,
    participants: required,
});

impl VoicePresenceRoom {
    fn check(&self) -> Result<(), String> {
        if let Some(audience) = &self.audience {
            audience.check()?;
        }
        let mut seen = std::collections::BTreeSet::new();
        let mut sharer = None;
        for participant in &self.participants {
            participant.check()?;
            if !seen.insert(participant.principal_id) {
                return Err(format!(
                    "voice room lists principal {} more than once",
                    participant.principal_id
                ));
            }
            if participant.sharing {
                if let Some(first) = sharer {
                    return Err(format!(
                        "voice room lists principals {first} and {} as sharing; a room has one share at a time",
                        participant.principal_id
                    ));
                }
                sharer = Some(participant.principal_id);
            }
        }
        Ok(())
    }
}

/// The whole voice state of one channel (`schema.VoicePresenceV1`): the body of
/// `GET /v1/channels/{channel}/voice` and every frame of the presence socket. A snapshot
/// is the whole state, not a change to it.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct VoicePresenceV1 {
    /// Always [`VOICE_PRESENCE_SCHEMA_V1`].
    pub schema: String,
    /// The channel the snapshot describes.
    pub channel_id: i64,
    /// Whether this `conchd` has LiveKit configured at all.
    pub configured: bool,
    /// Whether the server knows who is in the channel's voice: LiveKit answers and the
    /// channel's room has been read since. Never true when `configured` is false.
    pub available: bool,
    /// The rooms the caller may see. Empty unless `available`.
    pub rooms: Vec<VoicePresenceRoom>,
}

wire_object!(VoicePresenceV1, "a voice presence object", unknown = ignored, {
    schema: required,
    channel_id: required,
    configured: required,
    available: required,
    rooms: required,
});

impl VoicePresenceV1 {
    /// Checks what `schema.VoicePresenceV1.Validate` checks: the schema name, a positive
    /// channel, `available` only when `configured`, no rooms unless `available`, every
    /// room well-formed, and no two rooms for the same audience.
    pub fn validate(&self) -> Result<(), Error> {
        self.check().map_err(invalid("voice presence"))
    }

    fn check(&self) -> Result<(), String> {
        if self.schema != VOICE_PRESENCE_SCHEMA_V1 {
            // The name it carries instead is the server's text and is not repeated.
            return Err(format!(
                "voice presence schema must be \"{VOICE_PRESENCE_SCHEMA_V1}\""
            ));
        }
        if self.channel_id <= 0 {
            return Err(format!(
                "voice presence channel_id must be positive, got {}",
                self.channel_id
            ));
        }
        if !self.configured && self.available {
            return Err("voice presence cannot be available when not configured".into());
        }
        if !self.available && !self.rooms.is_empty() {
            return Err("voice presence must list no rooms when not available".into());
        }
        let mut seen = std::collections::BTreeSet::new();
        for room in &self.rooms {
            room.check()?;
            if !seen.insert(audience_key(room.audience.as_ref())) {
                return Err("voice presence lists more than one room for the same audience".into());
            }
        }
        Ok(())
    }

    /// The channel-wide room: the one with no audience. A valid snapshot has at most one.
    pub fn channel_room(&self) -> Option<&VoicePresenceRoom> {
        self.rooms.iter().find(|room| room.audience.is_none())
    }
}

/// The resolution a sharer declared for their stream (`schema.VoiceShareResolution`). A
/// word outside these three fails decoding, so it fails the whole document: a new one is
/// a new version of presence.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
pub enum VoiceShareResolution {
    /// The stream's top layer is 1280 by 720.
    #[serde(rename = "720p")]
    P720,
    /// The stream's top layer is 1920 by 1080.
    #[serde(rename = "1080p")]
    P1080,
    /// The stream's top layer is the capture's own size.
    #[serde(rename = "source")]
    Source,
}

wire_words!(VoiceShareResolution, "a share resolution that is not 720p, 1080p or source", {
    "720p" => P720,
    "1080p" => P1080,
    "source" => Source,
});

/// What a sharer declared for their stream: a label, not enforcement
/// (`schema.VoiceShareQuality`).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
pub struct VoiceShareQuality {
    /// The declared resolution of the stream's top layer.
    pub resolution: VoiceShareResolution,
    /// The declared frame rate in frames per second: 15, 30 or 60.
    pub frame_rate: i64,
}

wire_object!(VoiceShareQuality, "a voice share quality object", unknown = ignored, {
    resolution: required,
    frame_rate: required,
});

impl VoiceShareQuality {
    fn check(&self) -> Result<(), String> {
        match self.frame_rate {
            15 | 30 | 60 => Ok(()),
            other => Err(format!(
                "voice share frame_rate {other} is not one of 15, 30, 60"
            )),
        }
    }
}

/// One principal connected to a voice room as v2 presence shows it
/// (`schema.VoiceParticipantV2`): the fields of [`VoiceParticipant`], and for a sharer when
/// the share started and what quality was declared. A participant who is not sharing
/// and has neither silence control set encodes to the same bytes as a v1 one.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct VoiceParticipantV2 {
    /// The connected principal.
    pub principal_id: i64,
    /// Whether the participant may transmit in this room.
    pub can_publish: bool,
    /// Whether the participant was talking on `conchd`'s last pass.
    pub transmitting: bool,
    /// When the participant connected.
    pub joined_at: Timestamp,
    /// Whether the participant holds a screen share. Any number in a v2 room may.
    #[serde(skip_serializing_if = "is_false")]
    pub sharing: bool,
    /// Whether the share carries sound. Never true without `sharing`.
    #[serde(skip_serializing_if = "is_false")]
    pub sharing_audio: bool,
    /// When `conchd` granted the share: present exactly when `sharing`. It orders the
    /// streams and tells one stream of a person's from the next.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub share_started_at: Option<Timestamp>,
    /// What the sharer declared for the stream; only with `sharing`, and only if they
    /// declared one.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub share_quality: Option<VoiceShareQuality>,
    /// Whether the participant holds a camera claim (ADR-015).
    #[serde(skip_serializing_if = "is_false")]
    pub camera: bool,
    /// Whether the participant reported muting their microphone.
    #[serde(skip_serializing_if = "is_false")]
    pub muted: bool,
    /// Whether the participant reported deafening their connection.
    #[serde(skip_serializing_if = "is_false")]
    pub deafened: bool,
}

wire_object!(VoiceParticipantV2, "a voice participant object", unknown = ignored, {
    principal_id: required,
    can_publish: required,
    transmitting: required,
    joined_at: required,
    sharing: optional,
    sharing_audio: optional,
    share_started_at: optional,
    share_quality: optional,
    camera: optional,
    muted: optional,
    deafened: optional,
});

impl VoiceParticipantV2 {
    /// What `schema.VoiceParticipantV2.Validate` checks: v1's rules for the shared
    /// fields, then that a sharer says when the share started (a time that is not zero),
    /// that neither new field appears without `sharing`, and that a quality is one of
    /// the picker's.
    fn check(&self) -> Result<(), String> {
        VoiceParticipant {
            principal_id: self.principal_id,
            can_publish: self.can_publish,
            transmitting: self.transmitting,
            joined_at: self.joined_at,
            sharing: self.sharing,
            sharing_audio: self.sharing_audio,
            camera: self.camera,
        }
        .check()?;
        let id = self.principal_id;
        match self.share_started_at {
            Some(_) if !self.sharing => {
                return Err(format!(
                    "voice participant {id} cannot have share_started_at without sharing"
                ));
            }
            None if self.sharing => {
                return Err(format!(
                    "voice participant {id} is sharing without share_started_at"
                ));
            }
            Some(at) if at.is_zero() => {
                return Err(format!("voice participant {id} share_started_at is zero"));
            }
            _ => {}
        }
        if let Some(quality) = &self.share_quality {
            if !self.sharing {
                return Err(format!(
                    "voice participant {id} cannot have share_quality without sharing"
                ));
            }
            quality.check()?;
        }
        Ok(())
    }
}

/// One voice room as v2 presence shows it (`schema.VoicePresenceRoomV2`): the shape of
/// [`VoicePresenceRoom`] with v2 participants and no one-share rule. It has no room name
/// and no token.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct VoicePresenceRoomV2 {
    /// The audience the room carries; `None` is the whole channel.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub audience: Option<Audience>,
    /// Every principal connected to the room, ordered by id.
    pub participants: Vec<VoiceParticipantV2>,
}

wire_object!(VoicePresenceRoomV2, "a voice presence room object", unknown = ignored, {
    audience: optional,
    participants: required,
});

fn check_multishare_room(
    audience: Option<&Audience>,
    participants: impl Iterator<Item = (i64, Result<(), String>)>,
) -> Result<(), String> {
    if let Some(audience) = audience {
        audience.check()?;
    }
    let mut seen = std::collections::BTreeSet::new();
    for (principal_id, result) in participants {
        result?;
        if !seen.insert(principal_id) {
            return Err(format!(
                "voice room lists principal {principal_id} more than once"
            ));
        }
    }
    Ok(())
}

impl VoicePresenceRoomV2 {
    /// What `schema.VoicePresenceRoomV2.Validate` checks: the audience, every participant,
    /// and no principal twice. It does not count sharers: how many is the server's cap,
    /// not the schema's.
    fn check(&self) -> Result<(), String> {
        check_multishare_room(
            self.audience.as_ref(),
            self.participants
                .iter()
                .map(|p| (p.principal_id, p.check())),
        )
    }

    /// The sharers, in the order streams are shown: earliest `share_started_at` first,
    /// then by principal id.
    pub fn sharers(&self) -> Vec<&VoiceParticipantV2> {
        let mut sharers: Vec<_> = self.participants.iter().filter(|p| p.sharing).collect();
        sharers.sort_by_key(|p| (p.share_started_at, p.principal_id));
        sharers
    }
}

/// The whole voice state of one channel in v2 (`schema.VoicePresenceV2`): the body of
/// `GET /v1/channels/{channel}/voice?schema=conch.voice_presence.v2` and every frame of the
/// presence socket asked for the same way. `share_ended` and `camera_ended` are the
/// reader's own; this client never shares and reads past them.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct VoicePresenceV2 {
    /// Always [`VOICE_PRESENCE_SCHEMA_V2`].
    pub schema: String,
    /// The channel the snapshot describes.
    pub channel_id: i64,
    /// Whether this `conchd` has LiveKit configured at all.
    pub configured: bool,
    /// Whether the server knows who is in the channel's voice: LiveKit answers and the
    /// channel's room has been read since. Never true when `configured` is false.
    pub available: bool,
    /// The rooms the caller may see. Empty unless `available`.
    pub rooms: Vec<VoicePresenceRoomV2>,
}

wire_object!(VoicePresenceV2, "a voice presence object", unknown = ignored, {
    schema: required,
    channel_id: required,
    configured: required,
    available: required,
    rooms: required,
});

fn check_multishare_presence<'a>(
    schema: &str,
    expected_schema: &str,
    channel_id: i64,
    configured: bool,
    available: bool,
    rooms: impl ExactSizeIterator<Item = (Option<&'a Audience>, Result<(), String>)>,
) -> Result<(), String> {
    if schema != expected_schema {
        return Err(format!(
            "voice presence schema must be \"{expected_schema}\""
        ));
    }
    if channel_id <= 0 {
        return Err(format!(
            "voice presence channel_id must be positive, got {channel_id}"
        ));
    }
    if !configured && available {
        return Err("voice presence cannot be available when not configured".into());
    }
    if !available && rooms.len() != 0 {
        return Err("voice presence must list no rooms when not available".into());
    }
    let mut seen = std::collections::BTreeSet::new();
    for (audience, result) in rooms {
        result?;
        if !seen.insert(audience_key(audience)) {
            return Err("voice presence lists more than one room for the same audience".into());
        }
    }
    Ok(())
}

impl VoicePresenceV2 {
    /// Checks what `schema.VoicePresenceV2.Validate` checks: v1's document rules with
    /// the v2 schema name and v2 rooms.
    pub fn validate(&self) -> Result<(), Error> {
        check_multishare_presence(
            &self.schema,
            VOICE_PRESENCE_SCHEMA_V2,
            self.channel_id,
            self.configured,
            self.available,
            self.rooms
                .iter()
                .map(|room| (room.audience.as_ref(), room.check())),
        )
        .map_err(invalid("voice presence"))
    }

    /// The channel-wide room: the one with no audience. A valid snapshot has at most one.
    pub fn channel_room(&self) -> Option<&VoicePresenceRoomV2> {
        self.rooms.iter().find(|room| room.audience.is_none())
    }
}

/// The share resolutions available in v3 presence (`schema.VoiceShareResolutionV3`).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
pub enum VoiceShareResolutionV3 {
    #[serde(rename = "480p")]
    P480,
    #[serde(rename = "720p")]
    P720,
    #[serde(rename = "1080p")]
    P1080,
    #[serde(rename = "1440p")]
    P1440,
    #[serde(rename = "source")]
    Source,
}

wire_words!(VoiceShareResolutionV3, "a share resolution that is not 480p, 720p, 1080p, 1440p or source", {
    "480p" => P480,
    "720p" => P720,
    "1080p" => P1080,
    "1440p" => P1440,
    "source" => Source,
});

/// The declared share resolution and frame rate (`schema.VoiceShareQualityV3`).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
pub struct VoiceShareQualityV3 {
    pub resolution: VoiceShareResolutionV3,
    pub frame_rate: i64,
}

wire_object!(VoiceShareQualityV3, "a voice share quality object", unknown = ignored, {
    resolution: required,
    frame_rate: required,
});

/// A connected participant with a v3 share quality label (`schema.VoiceParticipantV3`).
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct VoiceParticipantV3 {
    pub principal_id: i64,
    pub can_publish: bool,
    pub transmitting: bool,
    pub joined_at: Timestamp,
    #[serde(skip_serializing_if = "is_false")]
    pub sharing: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub sharing_audio: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub share_started_at: Option<Timestamp>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub share_quality: Option<VoiceShareQualityV3>,
    #[serde(skip_serializing_if = "is_false")]
    pub camera: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub muted: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub deafened: bool,
    /// Whether a moderator muted the participant's microphone for everyone (issue #3606).
    /// It wins over `transmitting`, which `conchd` never sets beside it.
    #[serde(skip_serializing_if = "is_false")]
    pub server_muted: bool,
}

wire_object!(VoiceParticipantV3, "a voice participant object", unknown = ignored, {
    principal_id: required,
    can_publish: required,
    transmitting: required,
    joined_at: required,
    sharing: optional,
    sharing_audio: optional,
    share_started_at: optional,
    share_quality: optional,
    camera: optional,
    muted: optional,
    deafened: optional,
    server_muted: optional,
});

impl VoiceParticipantV3 {
    fn check(&self) -> Result<(), String> {
        let legacy = self.legacy();
        if let Some(quality) = &legacy.share_quality {
            quality.check()?;
        }
        legacy.check()
    }

    fn legacy(&self) -> VoiceParticipantV2 {
        VoiceParticipantV2 {
            principal_id: self.principal_id,
            can_publish: self.can_publish,
            transmitting: self.transmitting,
            joined_at: self.joined_at,
            sharing: self.sharing,
            sharing_audio: self.sharing_audio,
            share_started_at: self.share_started_at,
            share_quality: self.share_quality.map(|quality| VoiceShareQuality {
                resolution: match quality.resolution {
                    VoiceShareResolutionV3::P720 => VoiceShareResolution::P720,
                    VoiceShareResolutionV3::P1080 => VoiceShareResolution::P1080,
                    VoiceShareResolutionV3::P480
                    | VoiceShareResolutionV3::P1440
                    | VoiceShareResolutionV3::Source => VoiceShareResolution::Source,
                },
                frame_rate: quality.frame_rate,
            }),
            camera: self.camera,
            muted: self.muted,
            deafened: self.deafened,
        }
    }
}

/// A room's audience and participants in v3 presence (`schema.VoicePresenceRoomV3`).
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct VoicePresenceRoomV3 {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub audience: Option<Audience>,
    pub participants: Vec<VoiceParticipantV3>,
}

wire_object!(VoicePresenceRoomV3, "a voice presence room object", unknown = ignored, {
    audience: optional,
    participants: required,
});

impl VoicePresenceRoomV3 {
    fn check(&self) -> Result<(), String> {
        check_multishare_room(
            self.audience.as_ref(),
            self.participants
                .iter()
                .map(|p| (p.principal_id, p.check())),
        )
    }
}

/// The channel's voice snapshot with v3 share qualities (`schema.VoicePresenceV3`).
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct VoicePresenceV3 {
    pub schema: String,
    pub channel_id: i64,
    pub configured: bool,
    pub available: bool,
    pub rooms: Vec<VoicePresenceRoomV3>,
}

wire_object!(VoicePresenceV3, "a voice presence object", unknown = ignored, {
    schema: required,
    channel_id: required,
    configured: required,
    available: required,
    rooms: required,
});

impl VoicePresenceV3 {
    /// Checks the v3 schema name and the snapshot rules it shares with v2.
    pub fn validate(&self) -> Result<(), Error> {
        check_multishare_presence(
            &self.schema,
            VOICE_PRESENCE_SCHEMA_V3,
            self.channel_id,
            self.configured,
            self.available,
            self.rooms
                .iter()
                .map(|room| (room.audience.as_ref(), room.check())),
        )
        .map_err(invalid("voice presence"))
    }
}

/// The body of `PUT /v1/channels/{channel}/voice/presence-state`
/// (`schema.VoicePresenceStateV1`). Each update replaces both controls.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct VoicePresenceStateV1 {
    /// The LiveKit participant SID of the caller's own connection.
    pub participant_sid: String,
    /// The revision of this update, starting at one for a new connection.
    pub revision: i64,
    /// Whether the caller muted their microphone. Omitted when false.
    #[serde(skip_serializing_if = "is_false")]
    pub muted: bool,
    /// Whether the caller deafened their connection. Omitted when false.
    #[serde(skip_serializing_if = "is_false")]
    pub deafened: bool,
}

wire_object!(VoicePresenceStateV1, "a voice presence state object", unknown = refused, {
    participant_sid: required,
    revision: required,
    muted: optional,
    deafened: optional,
});

impl VoicePresenceStateV1 {
    /// Checks the participant SID and revision as `schema.VoicePresenceStateV1.Validate` does.
    pub fn validate(&self) -> Result<(), Error> {
        let invalid = invalid("voice presence state");
        if self.participant_sid.trim().is_empty() {
            return Err(invalid("participant_sid is required".into()));
        }
        if !(1..=(1_i64 << 53) - 1).contains(&self.revision) {
            return Err(invalid("revision must be a positive safe integer".into()));
        }
        Ok(())
    }
}

/// What a transmit report says: that the caller's transmission began or ended
/// (`schema.VoiceTransmitState`).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum VoiceTransmitState {
    /// The push-to-talk gate opened.
    Started,
    /// The gate shut.
    Stopped,
}

wire_words!(VoiceTransmitState, "a transmit state that is not started or stopped", {
    "started" => Started,
    "stopped" => Stopped,
});

/// The body of `POST /v1/channels/{channel}/voice/transmit`
/// (`schema.VoiceTransmitReportV1`). It carries no time, no sequence number, and no
/// principal, room or token: `conchd` knows all of those itself.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct VoiceTransmitReportV1 {
    /// Started or stopped.
    pub state: VoiceTransmitState,
    /// The audience transmitted to; `None` is the whole channel.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub audience: Option<Audience>,
}

wire_object!(VoiceTransmitReportV1, "a voice transmit report object", unknown = refused, {
    state: required,
    audience: strict_audience,
});

impl VoiceTransmitReportV1 {
    /// Checks what `schema.VoiceTransmitReportV1.Validate` checks beyond the state, which
    /// the type already limits to the two values: a well-formed audience, if there is one.
    pub fn validate(&self) -> Result<(), Error> {
        match &self.audience {
            Some(audience) => audience.check().map_err(invalid("voice transmit report")),
            None => Ok(()),
        }
    }
}

/// [`Audience`] as a transmit report must decode it: a field it does not declare is an
/// error, where everywhere else it is ignored.
pub(crate) struct StrictAudience {
    kind: AudienceKind,
    net_id: i64,
    principal_ids: Vec<i64>,
}

wire_object!(StrictAudience, "an audience object", unknown = refused, {
    kind: required,
    net_id: optional,
    principal_ids: optional,
});

/// What a report's `audience` key held, absent or null or an object, as the audience.
pub(crate) fn from_strict_audience(found: Option<Option<StrictAudience>>) -> Option<Audience> {
    found.flatten().map(|a| Audience {
        kind: a.kind,
        net_id: a.net_id,
        principal_ids: a.principal_ids,
    })
}

/// The error document every REST endpoint answers a refusal with (`schema.Error`).
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct ErrorBody {
    /// A short machine-readable code, such as `voice_unavailable`.
    pub code: String,
    /// A sentence for a person. Server-supplied text: escape it before printing.
    pub message: String,
}

wire_object!(ErrorBody, "an error document object", unknown = ignored, {
    code: required,
    message: required,
});

/// The body of `GET /v1/whoami`: the principal the login resolves to
/// (`schema.WhoAmIResponseV1`). A managed `conch-voice` asks it before anything else, so
/// that it joins as the account its owner named or not at all
/// (`docs/design/tui-voice.md` §9).
///
/// Like the other answers this client reads, it tolerates fields it does not know, and
/// the four the schema always writes must be there. `kind` and `role` are kept as the words
/// `conchd` sent: a later kind of principal must not make the answer unreadable, and the
/// one question asked of it ([`WhoAmIResponseV1::is_agent`]) needs no other word.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct WhoAmIResponseV1 {
    /// The principal's id.
    pub id: i64,
    /// `human` or `agent`.
    pub kind: String,
    /// The principal's name. Not shown by this client.
    pub name: String,
    /// `operator` or `member`.
    pub role: String,
    /// The version of the `conchd` that answered; absent from an older one.
    #[serde(skip_serializing_if = "String::is_empty")]
    pub server_version: String,
    /// Whether the caller may make invites; absent when false.
    #[serde(skip_serializing_if = "is_false")]
    pub may_invite: bool,
    /// Whether the caller may use voice. `None` from a server that predates the field,
    /// which is told apart from one that says false.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub voice_allowed: Option<bool>,
    /// How many more personal invites the caller may make; present only for a member who
    /// may invite.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub invites_remaining: Option<i64>,
}

wire_object!(WhoAmIResponseV1, "a whoami object", unknown = ignored, {
    id: required,
    kind: required,
    name: required,
    role: required,
    server_version: optional,
    may_invite: optional,
    voice_allowed: optional,
    invites_remaining: optional,
});

impl WhoAmIResponseV1 {
    /// Whether the login is an agent's: agents have no voice.
    pub fn is_agent(&self) -> bool {
        self.kind == "agent"
    }

    /// Whether the server says the caller may not use voice. A server that predates the
    /// field says nothing, and is not taken to refuse.
    pub fn voice_withheld(&self) -> bool {
        self.voice_allowed == Some(false)
    }
}

#[cfg(test)]
mod tests {
    use std::collections::BTreeSet;
    use std::path::{Path, PathBuf};

    use serde::de::DeserializeOwned;
    use serde_json::{Value, json};

    use super::*;

    /// `pkg/schema/testdata`, read in place: the fixtures are never copied into this crate.
    fn fixtures() -> PathBuf {
        Path::new(env!("CARGO_MANIFEST_DIR")).join("../../../pkg/schema/testdata")
    }

    fn fixture(name: &str) -> Value {
        let path = fixtures().join(name);
        let text = std::fs::read_to_string(&path)
            .unwrap_or_else(|e| panic!("read {}: {e}", path.display()));
        serde_json::from_str(&text).unwrap_or_else(|e| panic!("parse {name}: {e}"))
    }

    /// Decodes a fixture into `T`, checks it with `validate`, encodes it again, and
    /// requires the JSON to equal the fixture.
    /// `schema.VoiceShareV1`, the answer to claiming a screen share (issue #443).
    /// `conch-voice` does not share a screen, so the client has no such type; this copy
    /// is here so that the fixture is still read and written by a Rust type, as every
    /// `voice-*` fixture is.
    #[derive(Debug, Serialize)]
    struct VoiceShareV1 {
        principal_id: i64,
        started_at: Timestamp,
        audio: bool,
    }

    wire_object!(VoiceShareV1, "a voice share object", unknown = ignored, {
        principal_id: required,
        started_at: required,
        audio: required,
    });

    /// `schema.VoiceCameraV1`, the answer to claiming a camera (ADR-015). The Rust
    /// helper gets no video, so the client has no such type; this copy is here so that
    /// the fixture is still read and written by a Rust type, as the share's is.
    #[derive(Debug, Serialize)]
    struct VoiceCameraV1 {
        principal_id: i64,
        started_at: Timestamp,
    }

    wire_object!(VoiceCameraV1, "a voice camera object", unknown = ignored, {
        principal_id: required,
        started_at: required,
    });

    fn round_trip<T>(name: &str, validate: impl Fn(&T) -> Result<(), Error>)
    where
        T: DeserializeOwned + Serialize,
    {
        let want = fixture(name);
        let typed: T = serde_json::from_value(want.clone())
            .unwrap_or_else(|e| panic!("{name} does not decode: {e}"));
        validate(&typed).unwrap_or_else(|e| panic!("{name} does not validate: {e}"));
        let got = serde_json::to_value(&typed).unwrap();
        assert_eq!(got, want, "{name} did not survive decoding and encoding");
    }

    fn round_trip_bytes<T>(name: &str, validate: impl Fn(&T) -> Result<(), Error>)
    where
        T: DeserializeOwned + Serialize,
    {
        let want = std::fs::read_to_string(fixtures().join(name))
            .unwrap_or_else(|e| panic!("read {name}: {e}"));
        let typed: T =
            serde_json::from_str(&want).unwrap_or_else(|e| panic!("{name} does not decode: {e}"));
        validate(&typed).unwrap_or_else(|e| panic!("{name} does not validate: {e}"));
        let mut got = serde_json::to_string_pretty(&typed).unwrap();
        got.push('\n');
        assert_eq!(got, want, "{name} did not survive decoding and encoding");
    }

    /// A fixture's file name and the check of the type that claims it.
    type Claim = (&'static str, fn(&str));

    /// Every fixture this crate claims, with the type that claims it.
    fn claimed() -> Vec<Claim> {
        fn session(name: &str) {
            round_trip::<VoiceSessionResponseV1>(name, VoiceSessionResponseV1::validate);
        }
        fn session_request(name: &str) {
            round_trip::<VoiceSessionRequestV1>(name, VoiceSessionRequestV1::validate);
        }
        fn presence(name: &str) {
            round_trip::<VoicePresenceV1>(name, VoicePresenceV1::validate);
        }
        // share_ended (issue #487) is only in the document of the person whose
        // screen share ended. `conch-voice` does not share a screen, so it reads
        // past the field as it reads past any it does not know; everything else
        // must survive.
        fn presence_of_a_sharer(name: &str) {
            presence_but_for(name, "share_ended");
        }
        // camera_ended (ADR-015) likewise: only in the document of the person
        // whose camera ended, and this client never holds a camera.
        fn presence_of_a_camera_holder(name: &str) {
            presence_but_for(name, "camera_ended");
        }
        fn presence_but_for(name: &str, field: &str) {
            let mut want = fixture(name);
            let typed: VoicePresenceV1 = serde_json::from_value(want.clone())
                .unwrap_or_else(|e| panic!("{name} does not decode: {e}"));
            typed
                .validate()
                .unwrap_or_else(|e| panic!("{name} does not validate: {e}"));
            let ended = want.as_object_mut().and_then(|o| o.remove(field));
            assert!(ended.is_some(), "{name} has no {field}");
            assert_eq!(
                serde_json::to_value(&typed).unwrap(),
                want,
                "{name} lost more than {field}"
            );
        }
        fn presence_v2(name: &str) {
            round_trip::<VoicePresenceV2>(name, VoicePresenceV2::validate);
        }
        fn presence_v2_bytes(name: &str) {
            round_trip_bytes::<VoicePresenceV2>(name, VoicePresenceV2::validate);
        }
        fn presence_v3(name: &str) {
            round_trip_bytes::<VoicePresenceV3>(name, VoicePresenceV3::validate);
        }
        fn presence_state(name: &str) {
            round_trip_bytes::<VoicePresenceStateV1>(name, VoicePresenceStateV1::validate);
        }
        // share_ended likewise, in a v2 document (issue #1511).
        fn presence_v2_of_a_sharer(name: &str) {
            let mut want = fixture(name);
            let typed: VoicePresenceV2 = serde_json::from_value(want.clone())
                .unwrap_or_else(|e| panic!("{name} does not decode: {e}"));
            typed
                .validate()
                .unwrap_or_else(|e| panic!("{name} does not validate: {e}"));
            let ended = want.as_object_mut().and_then(|o| o.remove("share_ended"));
            assert!(ended.is_some(), "{name} has no share_ended");
            assert_eq!(
                serde_json::to_value(&typed).unwrap(),
                want,
                "{name} lost more than share_ended"
            );
        }
        fn report(name: &str) {
            round_trip::<VoiceTransmitReportV1>(name, VoiceTransmitReportV1::validate);
        }
        fn error(name: &str) {
            round_trip::<ErrorBody>(name, |_| Ok(()));
        }
        fn whoami(name: &str) {
            round_trip::<WhoAmIResponseV1>(name, |_| Ok(()));
        }
        fn share(name: &str) {
            round_trip::<VoiceShareV1>(name, |s| {
                assert!(s.principal_id > 0 && !s.started_at.is_zero(), "{name}");
                Ok(())
            });
        }
        fn camera(name: &str) {
            round_trip::<VoiceCameraV1>(name, |c| {
                assert!(c.principal_id > 0 && !c.started_at.is_zero(), "{name}");
                Ok(())
            });
        }
        vec![
            // Which join a session is for (issue #3879).
            ("voice-session-request-v1.json", session_request),
            ("voice-session-request-v1-rejoin.json", session_request),
            ("voice-session-request-v1-empty.json", session_request),
            ("voice-session-response-v1.json", session),
            ("voice-session-response-v1-net.json", session),
            ("voice-session-response-v1-companion.json", session),
            ("voice-presence-v1.json", presence),
            ("voice-presence-v1-not-configured.json", presence),
            ("voice-presence-v1-unavailable.json", presence),
            ("voice-presence-v1-sharing.json", presence),
            // The v1 document a server with two sharers builds (issue #1483, design
            // §2.3): one sharer, v1's fields and no more. This client reads it whole.
            ("voice-presence-v1-degraded.json", presence),
            ("voice-presence-v1-share-ended.json", presence_of_a_sharer),
            // Several sharers (issue #1483): the helper reads v2 (issue #1511).
            ("voice-presence-v2.json", presence_v2),
            ("voice-presence-v2-silence.json", presence_v2_bytes),
            // Expanded quality (issue #1661): the helper still negotiates v2 presence.
            ("voice-presence-v3.json", presence_v3),
            ("voice-presence-v3-silence.json", presence_v3),
            // A moderator's voice mute (issue #3606).
            ("voice-presence-v3-server-muted.json", presence_v3),
            ("voice-presence-v3-server-muted-camera.json", presence_v3),
            ("voice-presence-v3-server-muted-share.json", presence_v3),
            ("voice-presence-state-v1.json", presence_state),
            ("voice-presence-state-v1-clear.json", presence_state),
            (
                "voice-presence-v2-share-ended.json",
                presence_v2_of_a_sharer,
            ),
            ("voice-share-v1.json", share),
            // The camera (ADR-015, issue #1238).
            ("voice-presence-v1-camera.json", presence),
            (
                "voice-presence-v1-camera-ended.json",
                presence_of_a_camera_holder,
            ),
            ("voice-camera-v1.json", camera),
            ("voice-transmit-report-v1-started.json", report),
            ("voice-transmit-report-v1-stopped.json", report),
            ("voice-transmit-report-v1-net.json", report),
            ("error.json", error),
            // What a managed conch-voice asks before it joins (issue #540).
            ("whoami-response-v1.json", whoami),
            ("whoami-response-v1-inviter.json", whoami),
            ("whoami-response-v1-allowance-used.json", whoami),
            ("whoami-response-v1-may-invite.json", whoami),
            ("whoami-response-v1-no-voice.json", whoami),
        ]
    }

    #[test]
    fn whoami_says_who_is_signed_in_and_whether_they_may_use_voice() {
        let operator: WhoAmIResponseV1 =
            serde_json::from_value(fixture("whoami-response-v1.json")).unwrap();
        assert_eq!(operator.id, 1);
        assert!(!operator.is_agent());
        // A server that predates voice_allowed does not refuse voice by saying nothing.
        assert_eq!(operator.voice_allowed, None);
        assert!(!operator.voice_withheld());

        let withheld: WhoAmIResponseV1 =
            serde_json::from_value(fixture("whoami-response-v1-no-voice.json")).unwrap();
        assert!(withheld.voice_withheld());

        let agent: WhoAmIResponseV1 = serde_json::from_value(
            json!({"id": 2, "kind": "agent", "name": "bot", "role": "member", "later": [1]}),
        )
        .unwrap();
        assert!(agent.is_agent());
        // A kind this client has not heard of is read, and is not an agent.
        let later: WhoAmIResponseV1 = serde_json::from_value(
            json!({"id": 3, "kind": "service", "name": "x", "role": "member"}),
        )
        .unwrap();
        assert!(!later.is_agent());

        for missing in ["id", "kind", "name", "role"] {
            let mut doc = fixture("whoami-response-v1.json");
            doc.as_object_mut().unwrap().remove(missing);
            assert!(
                serde_json::from_value::<WhoAmIResponseV1>(doc).is_err(),
                "whoami without {missing}"
            );
        }
        assert!(
            serde_json::from_value::<WhoAmIResponseV1>(json!([1, "human", "x", "member"])).is_err()
        );
    }

    #[test]
    fn every_claimed_fixture_round_trips_to_equal_json() {
        for (name, check) in claimed() {
            check(name);
        }
    }

    #[test]
    fn presence_state_requires_a_sid_and_safe_revision_and_only_accepts_declared_fields() {
        for body in [
            json!({"revision": 1}),
            json!({"participant_sid": "PA_mic"}),
            json!(["PA_mic", 1]),
            json!({"participant_sid": "PA_mic", "revision": 1, "principal_id": 3}),
            json!({"participant_sid": "PA_mic", "revision": 1, "muted": null}),
            json!({"participant_sid": "PA_mic", "revision": 1, "deafened": null}),
        ] {
            assert!(serde_json::from_value::<VoicePresenceStateV1>(body).is_err());
        }

        let mut state: VoicePresenceStateV1 = serde_json::from_value(json!({
            "participant_sid": "PA_mic",
            "revision": (1_i64 << 53) - 1,
            "muted": false,
            "deafened": false,
        }))
        .unwrap();
        state.validate().unwrap();
        assert_eq!(
            serde_json::to_value(&state).unwrap(),
            json!({"participant_sid": "PA_mic", "revision": (1_i64 << 53) - 1}),
        );
        for revision in [-1, 0, 1_i64 << 53] {
            state.revision = revision;
            assert!(state.validate().is_err());
        }
        state.revision = 1;
        state.participant_sid = " \t".into();
        assert!(state.validate().is_err());
    }

    /// Voice fixtures of documents `conch-voice` never reads, each with the reason, so
    /// that a new one is still a decision: claim it with a type, or say here why not.
    const NOT_READ: &[(&str, &str)] = &[
        // Several shares at once (issue #1483). The presence v2 documents are read by
        // `VoicePresenceV2` and claimed above. The share claim's body and the v2 answer
        // that echoes its quality are the sharer's, and `conch-voice` never shares a
        // screen.
        (
            "voice-share-request-v1.json",
            "the share claim's body is the sharer's; conch-voice never shares a screen",
        ),
        (
            "voice-share-request-v1-empty.json",
            "the share claim's body is the sharer's; conch-voice never shares a screen",
        ),
        (
            "voice-share-request-v1-named.json",
            "the share claim's body is the sharer's; conch-voice never shares a screen",
        ),
        (
            "voice-share-v2.json",
            "the share claim's answer is the sharer's; conch-voice never shares a screen",
        ),
        (
            "voice-share-request-v2.json",
            "the share claim's body is the sharer's; conch-voice never shares a screen",
        ),
        (
            "voice-share-request-v2-named.json",
            "the share claim's body is the sharer's; conch-voice never shares a screen",
        ),
        (
            "voice-share-v3.json",
            "the share claim's answer is the sharer's; conch-voice never shares a screen",
        ),
        // Voice occupancy (issue #596): how many are in each channel's voice, who
        // (issue #1103) and who is sharing (issue #2555), for a channel list. The voice client joins one channel it is
        // told and shows no list.
        ("voice-occupancy-v1.json", "occupancy is for a channel list"),
        (
            "voice-occupancy-v1-people.json",
            "occupancy is for a channel list",
        ),
        (
            "voice-occupancy-v1-sharing.json",
            "occupancy is for a channel list",
        ),
        (
            "voice-occupancy-v1-unavailable.json",
            "occupancy is for a channel list",
        ),
        (
            "voice-occupancy-v1-not-configured.json",
            "occupancy is for a channel list",
        ),
        // Companion and viewer participants (issue #933). The companion's request and
        // answer are Electron's renderer's, never the voice client's: it connects with
        // the session it asked for itself.
        (
            "voice-companion-request-v1.json",
            "the companion route is the desktop renderer's",
        ),
        (
            "voice-companion-request-v1-publish-only.json",
            "the companion route is the desktop renderer's",
        ),
        (
            "voice-companion-request-v1-viewer.json",
            "the companion route is the desktop renderer's",
        ),
        (
            "voice-companion-response-v1.json",
            "the companion route is the desktop renderer's",
        ),
        (
            "voice-companion-response-v1-viewer.json",
            "the companion route is the desktop renderer's",
        ),
        // The companion's share audio (issue #898): the share holder's consent to the
        // sound, asked by the desktop renderer, never by the voice client.
        (
            "voice-companion-audio-request-v1.json",
            "the companion audio route is the desktop renderer's",
        ),
        (
            "voice-companion-audio-request-v1-system.json",
            "the companion audio route is the desktop renderer's",
        ),
        (
            "voice-companion-audio-v1.json",
            "the companion audio route is the desktop renderer's",
        ),
        (
            "voice-companion-audio-request-v1-person.json",
            "the companion audio route is the desktop renderer's",
        ),
        (
            "voice-companion-audio-v1-person.json",
            "the companion audio route is the desktop renderer's",
        ),
        // The channel's id in the grant and the consent answer (issue #1883): the same
        // two answers, read by the desktop, never by the voice client.
        (
            "voice-companion-response-v1-channel-id.json",
            "the companion route is the desktop renderer's",
        ),
        (
            "voice-companion-audio-v1-channel-id.json",
            "the companion audio route is the desktop renderer's",
        ),
        (
            "voice-companion-audio-v1-person-channel-id.json",
            "the companion audio route is the desktop renderer's",
        ),
        // Personal voice preferences (issue #2630): how loud each other participant
        // plays for the person, zero being a mute. The document is read and written
        // by whoever shows the Mute control (the browser, the desktop renderer, the
        // CLI); the voice client reads no preference from conchd.
        (
            "voice-preferences-v1.json",
            "voice preferences are read by the renderer and the CLI, never by the voice client",
        ),
        (
            "voice-preferences-v1-default.json",
            "voice preferences are read by the renderer and the CLI, never by the voice client",
        ),
    ];

    #[test]
    fn a_join_is_named_by_the_schemas_rules_and_never_shown() {
        let join = JoinId::from_random(0x0123_4567_89ab_cdef_0123_4567_89ab_cdef);
        assert_eq!(join.expose(), "0123456789abcdef0123456789abcdef");
        // The bits at the front are not lost.
        assert_eq!(JoinId::from_random(1).expose().len(), 32);
        let request = VoiceSessionRequestV1 {
            join_id: Some(join),
            rejoin: true,
        };
        let shown = format!("{request:?} {request:#?}");
        assert!(!shown.contains("0123456789abcdef"), "{shown}");

        for (name, usable) in [
            ("a".repeat(15), false),
            ("a".repeat(16), true),
            ("a".repeat(64), true),
            ("a".repeat(65), false),
            ("AZaz09-_AZaz09-_".to_owned(), true),
            ("fixture join 0001".to_owned(), false),
            ("fixture.join.0001".to_owned(), false),
            ("f\u{ef}xture-join-0001".to_owned(), false),
        ] {
            let read = serde_json::from_value::<JoinId>(json!(name));
            assert_eq!(read.is_ok(), usable, "{name}");
            if let Err(error) = read {
                assert!(!error.to_string().contains(&name), "{error}");
            }
        }
        for body in [
            json!({"rejoin": true}),
            json!({"rejoin": true, "join_id": null}),
        ] {
            let read = serde_json::from_value::<VoiceSessionRequestV1>(body.clone());
            assert!(!read.is_ok_and(|r| r.validate().is_ok()), "{body}");
        }
    }

    #[test]
    fn every_voice_fixture_in_pkg_schema_is_claimed_by_a_type() {
        let claimed: BTreeSet<String> = claimed().iter().map(|(n, _)| (*n).to_owned()).collect();
        let mut on_disk = BTreeSet::new();
        for entry in std::fs::read_dir(fixtures()).unwrap() {
            let name = entry.unwrap().file_name().into_string().unwrap();
            if name.starts_with("voice-") && name.ends_with(".json") {
                on_disk.insert(name);
            }
        }
        assert!(
            on_disk.len() >= 8,
            "expected the voice fixtures in {}, found {on_disk:?}",
            fixtures().display()
        );
        let unclaimed: Vec<_> = on_disk
            .difference(&claimed)
            .filter(|name| !NOT_READ.iter().any(|(n, _)| n == name))
            .collect();
        assert!(
            unclaimed.is_empty(),
            "pkg/schema/testdata has voice fixtures no Rust type claims: {unclaimed:?}. \
             Add the type (or the fixture to an existing one) in src/types.rs."
        );
    }

    #[test]
    fn the_fixtures_keep_the_details_the_schema_promises() {
        // can_publish: false is written out, never left for a reader to assume.
        let net: VoiceSessionResponseV1 =
            serde_json::from_value(fixture("voice-session-response-v1-net.json")).unwrap();
        let encoded = serde_json::to_value(&net).unwrap();
        assert_eq!(encoded["rooms"][1]["can_publish"], json!(false));
        assert_eq!(
            encoded["rooms"][1]["audience"],
            json!({"kind": "net", "net_id": 3})
        );
        // An absent audience stays absent: not null, not an empty object.
        assert!(encoded["rooms"][0].get("audience").is_none());
        assert!(net.rooms[0].audience.is_none());
        // The channel grant is the one with no audience.
        assert_eq!(
            net.channel_grant().unwrap().room.expose(),
            "conch-k3m7q2x9v4t1b8n6w5z0r2c4e6"
        );
        // Timestamps come back as the same string.
        assert_eq!(
            encoded["rooms"][0]["expires_at"],
            json!("2026-10-09T12:00:45.000Z")
        );

        // Empty lists are arrays, never null.
        let idle: VoicePresenceV1 =
            serde_json::from_value(fixture("voice-presence-v1-unavailable.json")).unwrap();
        assert_eq!(serde_json::to_value(&idle).unwrap()["rooms"], json!([]));
        let stopped: VoiceTransmitReportV1 =
            serde_json::from_value(fixture("voice-transmit-report-v1-stopped.json")).unwrap();
        assert_eq!(
            serde_json::to_string(&stopped).unwrap(),
            r#"{"state":"stopped"}"#
        );
    }

    #[test]
    fn a_secret_shows_a_placeholder_and_nothing_else() {
        let secret = Secret::new("conch_FAKE_do_not_print");
        assert_eq!(format!("{secret:?}"), "<redacted>");
        assert_eq!(format!("{secret:#?}"), "<redacted>");
        assert_eq!(secret.expose(), "conch_FAKE_do_not_print");
        assert!(!secret.is_empty() && Secret::new("").is_empty());
    }

    #[test]
    fn timestamps_decode_to_the_canonical_form() {
        // (input, the form it is written back in)
        let table = [
            ("2026-10-09T12:00:45.000Z", "2026-10-09T12:00:45.000Z"),
            ("2026-10-09T11:58:02.250Z", "2026-10-09T11:58:02.250Z"),
            ("2026-10-09T12:00:45Z", "2026-10-09T12:00:45.000Z"),
            ("2026-10-09T12:00:45.5Z", "2026-10-09T12:00:45.500Z"),
            ("2026-10-09T12:00:45.123456789Z", "2026-10-09T12:00:45.123Z"),
            ("2026-10-09T12:00:45.9999Z", "2026-10-09T12:00:45.999Z"),
            ("2026-10-09T14:00:45+02:00", "2026-10-09T12:00:45.000Z"),
            ("2026-10-09T06:30:45.25-05:30", "2026-10-09T12:00:45.250Z"),
            ("2026-12-31T23:59:59.999-00:01", "2027-01-01T00:00:59.999Z"),
            ("2024-02-29T00:00:00Z", "2024-02-29T00:00:00.000Z"),
            ("2000-02-29T23:59:59Z", "2000-02-29T23:59:59.000Z"),
            ("1970-01-01T00:00:00Z", "1970-01-01T00:00:00.000Z"),
            ("1969-12-31T23:59:59.999Z", "1969-12-31T23:59:59.999Z"),
            ("0001-01-01T00:00:00Z", "0001-01-01T00:00:00.000Z"),
            ("9999-12-31T23:59:59.999Z", "9999-12-31T23:59:59.999Z"),
        ];
        for (input, want) in table {
            let stamp = Timestamp::parse(input).unwrap_or_else(|| panic!("{input} rejected"));
            assert_eq!(stamp.to_string(), want, "{input}");
            // The canonical form is a fixed point.
            assert_eq!(Timestamp::parse(want).unwrap(), stamp, "{input}");
            assert_eq!(serde_json::to_value(stamp).unwrap(), json!(want));
        }
    }

    #[test]
    fn timestamps_know_their_instant() {
        let table = [
            ("1970-01-01T00:00:00Z", 0),
            ("1970-01-01T00:00:00.001Z", 1),
            ("1969-12-31T23:59:59.999Z", -1),
            ("2026-10-09T12:00:45.000Z", 1_791_547_245_000),
            ("2000-03-01T00:00:00Z", 951_868_800_000),
            ("0001-01-01T00:00:00Z", ZERO_UNIX_MILLIS),
        ];
        for (input, want) in table {
            assert_eq!(
                Timestamp::parse(input).unwrap().unix_millis(),
                want,
                "{input}"
            );
        }
        assert!(Timestamp::parse("0001-01-01T00:00:00Z").unwrap().is_zero());
        assert!(
            !Timestamp::parse("2026-10-09T12:00:45.000Z")
                .unwrap()
                .is_zero()
        );
        let earlier = Timestamp::parse("2026-10-09T11:58:02.250Z").unwrap();
        let later = Timestamp::parse("2026-10-09T12:00:31.000Z").unwrap();
        assert!(earlier < later);
    }

    #[test]
    fn malformed_timestamps_are_rejected() {
        for input in [
            "",
            "2026-10-09",
            "2026-10-09T12:00:45",
            "2026-10-09 12:00:45Z",
            "2026-10-09t12:00:45Z",
            "2026-10-09T12:00:45z",
            "2026-10-09T12:00:45.Z",
            "2026-10-09T12:00:45,000Z",
            "2026-13-09T12:00:45Z",
            "2026-00-09T12:00:45Z",
            "2026-02-29T12:00:45Z",
            "2026-04-31T12:00:45Z",
            "2026-10-09T24:00:45Z",
            "2026-10-09T12:60:45Z",
            "2026-10-09T12:00:60Z",
            "2026-10-09T12:00:45+0200",
            "2026-10-09T12:00:45+24:00",
            "2026-10-09T12:00:45+02:60",
            "2026-10-09T12:00:45ZZ",
            "2026-10-09T12:00:45Z ",
            " 2026-10-09T12:00:45Z",
            "２026-10-09T12:00:45Z",
            "0000-01-01T00:00:00+00:01",
            "9999-12-31T23:59:59-00:01",
        ] {
            assert!(Timestamp::parse(input).is_none(), "{input:?} accepted");
        }
        assert!(serde_json::from_value::<Timestamp>(json!(1_791_547_245)).is_err());
        assert!(serde_json::from_value::<Timestamp>(json!(null)).is_err());
    }

    #[test]
    fn days_and_dates_agree_over_four_centuries() {
        // Every day of a whole 400-year cycle, plus the years around the epoch and year 1.
        let mut previous = days_from_civil(1599, 12, 31);
        for year in 1600..=2000 {
            for month in 1..=12 {
                for day in 1..=days_in_month(year, month) {
                    let days = days_from_civil(year, month, day);
                    assert_eq!(days, previous + 1, "{year}-{month}-{day}");
                    assert_eq!(civil_from_days(days), (year, month, day));
                    previous = days;
                }
            }
        }
        assert_eq!(days_from_civil(1970, 1, 1), 0);
        assert_eq!(civil_from_days(-719_162), (1, 1, 1));
    }

    fn grant(audience: Option<Audience>) -> VoiceRoomGrant {
        VoiceRoomGrant {
            room: Secret::new("conch-FAKE-room"),
            token: Secret::new("FAKE-join-token"),
            can_publish: true,
            expires_at: Timestamp::parse("2026-10-09T12:00:45.000Z").unwrap(),
            audience,
        }
    }

    fn session(rooms: Vec<VoiceRoomGrant>) -> VoiceSessionResponseV1 {
        VoiceSessionResponseV1 {
            livekit_url: "wss://voice.example".into(),
            identity: "p7".into(),
            rooms,
            companion_identity: String::new(),
        }
    }

    fn problem(result: Result<(), Error>) -> String {
        match result {
            Err(Error::Invalid { problem, .. }) => problem,
            other => panic!("expected Error::Invalid, got {other:?}"),
        }
    }

    /// Issue #934: the session answer's `companion_identity` is optional, an empty one is
    /// none, and one equal to the caller's own identity is an invalid session.
    #[test]
    fn a_sessions_companion_identity_is_optional_and_never_the_callers_own() {
        let base = fixture("voice-session-response-v1-companion.json");
        let table = [
            ("named", Some("p7.screen"), Some("p7.screen"), None),
            ("absent", None, None, None),
            ("empty is absent", Some(""), None, None),
            (
                "equal to the callers own identity",
                Some("p7"),
                Some("p7"),
                Some("companion_identity must differ"),
            ),
        ];
        for (name, field, want, refused) in table {
            let mut doc = base.clone();
            match field {
                Some(value) => doc["companion_identity"] = value.into(),
                None => {
                    doc.as_object_mut().unwrap().remove("companion_identity");
                }
            }
            let session: VoiceSessionResponseV1 = serde_json::from_value(doc).unwrap();
            assert_eq!(session.companion_identity(), want, "{name}");
            match refused {
                None => session.validate().unwrap_or_else(|e| panic!("{name}: {e}")),
                Some(text) => assert!(problem(session.validate()).contains(text), "{name}"),
            }
        }
    }

    #[test]
    fn a_session_is_validated_as_the_schema_validates_it() {
        let zero = Timestamp::parse("0001-01-01T00:00:00Z").unwrap();
        let table: Vec<(&str, VoiceSessionResponseV1, Option<&str>)> = vec![
            ("one channel grant", session(vec![grant(None)]), None),
            (
                "a channel grant and a net grant",
                session(vec![grant(None), grant(Some(Audience::net(3)))]),
                None,
            ),
            (
                "two nets",
                session(vec![
                    grant(Some(Audience::net(3))),
                    grant(Some(Audience::net(4))),
                ]),
                None,
            ),
            (
                "no address",
                VoiceSessionResponseV1 {
                    livekit_url: String::new(),
                    ..session(vec![grant(None)])
                },
                Some("livekit_url is required"),
            ),
            (
                "no identity",
                VoiceSessionResponseV1 {
                    identity: String::new(),
                    ..session(vec![grant(None)])
                },
                Some("identity is required"),
            ),
            ("no grants", session(vec![]), Some("at least one grant")),
            (
                "a grant with no room",
                session(vec![VoiceRoomGrant {
                    room: Secret::new(""),
                    ..grant(None)
                }]),
                Some("room is required"),
            ),
            (
                "a grant with no token",
                session(vec![VoiceRoomGrant {
                    token: Secret::new(""),
                    ..grant(None)
                }]),
                Some("token is required"),
            ),
            (
                "a grant with no expiry",
                session(vec![VoiceRoomGrant {
                    expires_at: zero,
                    ..grant(None)
                }]),
                Some("expires_at is required"),
            ),
            (
                "a grant with a malformed audience",
                session(vec![grant(Some(Audience::net(0)))]),
                Some("net_id must be positive"),
            ),
            (
                "two channel grants",
                session(vec![grant(None), grant(None)]),
                Some("more than one grant for the same audience"),
            ),
            (
                "two grants for one net",
                session(vec![
                    grant(Some(Audience::net(3))),
                    grant(Some(Audience::net(3))),
                ]),
                Some("more than one grant for the same audience"),
            ),
            (
                "two grants for one set of principals in another order",
                session(vec![
                    grant(Some(Audience::principals(vec![3, 7]))),
                    grant(Some(Audience::principals(vec![7, 3]))),
                ]),
                Some("more than one grant for the same audience"),
            ),
        ];
        for (name, value, want) in table {
            match want {
                None => value.validate().unwrap_or_else(|e| panic!("{name}: {e}")),
                Some(want) => {
                    let got = problem(value.validate());
                    assert!(got.contains(want), "{name}: {got}");
                }
            }
        }
    }

    #[test]
    fn an_audience_is_validated_as_the_schema_validates_it() {
        let table: Vec<(&str, Audience, Option<&str>)> = vec![
            ("a net", Audience::net(3), None),
            ("principals", Audience::principals(vec![3, 4, 7]), None),
            (
                "net zero",
                Audience::net(0),
                Some("net_id must be positive"),
            ),
            (
                "a negative net",
                Audience::net(-1),
                Some("net_id must be positive"),
            ),
            (
                "a net with principals",
                Audience {
                    principal_ids: vec![3],
                    ..Audience::net(3)
                },
                Some("must not list principal_ids"),
            ),
            (
                "principals with a net",
                Audience {
                    net_id: 3,
                    ..Audience::principals(vec![3])
                },
                Some("must not carry net_id"),
            ),
            (
                "no principals",
                Audience::principals(vec![]),
                Some("at least one principal_id"),
            ),
            (
                "too many principals",
                Audience::principals((1..=65).collect()),
                Some("more than the maximum 64"),
            ),
            (
                "exactly the most principals",
                Audience::principals((1..=64).collect()),
                None,
            ),
            (
                "a principal that is not positive",
                Audience::principals(vec![3, 0]),
                Some("principal_id must be positive"),
            ),
            (
                "a principal twice",
                Audience::principals(vec![3, 4, 3]),
                Some("principal_id 3 more than once"),
            ),
        ];
        for (name, value, want) in table {
            match want {
                None => value.validate().unwrap_or_else(|e| panic!("{name}: {e}")),
                Some(want) => {
                    let got = problem(value.validate());
                    assert!(got.contains(want), "{name}: {got}");
                }
            }
        }
        // A kind outside the two fails at decoding, so it fails the whole document.
        assert!(
            serde_json::from_value::<Audience>(json!({"kind": "role", "role": "admin"})).is_err()
        );
        assert!(serde_json::from_value::<Audience>(json!({"kind": "Net", "net_id": 3})).is_err());
    }

    fn participant(principal_id: i64) -> VoiceParticipant {
        VoiceParticipant {
            principal_id,
            can_publish: true,
            transmitting: false,
            joined_at: Timestamp::parse("2026-10-09T12:00:31.000Z").unwrap(),
            sharing: false,
            sharing_audio: false,
            camera: false,
        }
    }

    fn presence(rooms: Vec<VoicePresenceRoom>) -> VoicePresenceV1 {
        VoicePresenceV1 {
            schema: VOICE_PRESENCE_SCHEMA_V1.into(),
            channel_id: 7,
            configured: true,
            available: true,
            rooms,
        }
    }

    fn room(audience: Option<Audience>, participants: Vec<VoiceParticipant>) -> VoicePresenceRoom {
        VoicePresenceRoom {
            audience,
            participants,
        }
    }

    fn participant_v2(principal_id: i64) -> VoiceParticipantV2 {
        VoiceParticipantV2 {
            principal_id,
            can_publish: true,
            transmitting: false,
            joined_at: Timestamp::parse("2026-11-07T12:00:31.000Z").unwrap(),
            sharing: false,
            sharing_audio: false,
            share_started_at: None,
            share_quality: None,
            camera: false,
            muted: false,
            deafened: false,
        }
    }

    fn sharer_v2(principal_id: i64, started: &str) -> VoiceParticipantV2 {
        VoiceParticipantV2 {
            sharing: true,
            share_started_at: Some(Timestamp::parse(started).unwrap()),
            ..participant_v2(principal_id)
        }
    }

    fn presence_v2(rooms: Vec<VoicePresenceRoomV2>) -> VoicePresenceV2 {
        VoicePresenceV2 {
            schema: VOICE_PRESENCE_SCHEMA_V2.into(),
            channel_id: 7,
            configured: true,
            available: true,
            rooms,
        }
    }

    fn room_v2(
        audience: Option<Audience>,
        participants: Vec<VoiceParticipantV2>,
    ) -> VoicePresenceRoomV2 {
        VoicePresenceRoomV2 {
            audience,
            participants,
        }
    }

    #[test]
    fn presence_v2_is_validated_as_the_schema_validates_it() {
        let q = |resolution, frame_rate| {
            Some(VoiceShareQuality {
                resolution,
                frame_rate,
            })
        };
        let zero = Timestamp::parse("0001-01-01T00:00:00Z").unwrap();
        let table: Vec<(&str, VoicePresenceV2, Option<&str>)> = vec![
            ("nobody", presence_v2(vec![room_v2(None, vec![])]), None),
            (
                "two sharers, and three, are not counted",
                presence_v2(vec![room_v2(
                    None,
                    vec![
                        sharer_v2(3, "2026-11-07T12:00:04.125Z"),
                        sharer_v2(5, "2026-11-07T12:01:00.000Z"),
                        sharer_v2(7, "2026-11-07T12:02:10.500Z"),
                    ],
                )]),
                None,
            ),
            (
                "a net room beside the channel room",
                presence_v2(vec![
                    room_v2(None, vec![participant_v2(3)]),
                    room_v2(Some(Audience::net(3)), vec![participant_v2(3)]),
                ]),
                None,
            ),
            (
                "a quality with a share",
                presence_v2(vec![room_v2(
                    None,
                    vec![VoiceParticipantV2 {
                        share_quality: q(VoiceShareResolution::Source, 15),
                        ..sharer_v2(3, "2026-11-07T12:00:04.125Z")
                    }],
                )]),
                None,
            ),
            (
                "the v1 schema name",
                VoicePresenceV2 {
                    schema: VOICE_PRESENCE_SCHEMA_V1.into(),
                    ..presence_v2(vec![])
                },
                Some("schema must be"),
            ),
            (
                "an audience that is not valid",
                presence_v2(vec![room_v2(
                    Some(Audience {
                        kind: AudienceKind::Net,
                        net_id: 0,
                        principal_ids: vec![],
                    }),
                    vec![],
                )]),
                Some("net_id"),
            ),
            (
                "a participant with no id",
                presence_v2(vec![room_v2(None, vec![participant_v2(0)])]),
                Some("principal_id must be positive"),
            ),
            (
                "a participant listed twice",
                presence_v2(vec![room_v2(
                    None,
                    vec![participant_v2(3), participant_v2(3)],
                )]),
                Some("principal 3 more than once"),
            ),
            (
                "the same principal sharing twice",
                presence_v2(vec![room_v2(
                    None,
                    vec![
                        sharer_v2(3, "2026-11-07T12:00:04.125Z"),
                        sharer_v2(3, "2026-11-07T12:01:00.000Z"),
                    ],
                )]),
                Some("principal 3 more than once"),
            ),
            (
                "a sharer who cannot publish",
                presence_v2(vec![room_v2(
                    None,
                    vec![VoiceParticipantV2 {
                        can_publish: false,
                        ..sharer_v2(3, "2026-11-07T12:00:04.125Z")
                    }],
                )]),
                Some("cannot be sharing without can_publish"),
            ),
            (
                "sharing without a start",
                presence_v2(vec![room_v2(
                    None,
                    vec![VoiceParticipantV2 {
                        sharing: true,
                        ..participant_v2(3)
                    }],
                )]),
                Some("sharing without share_started_at"),
            ),
            (
                "a start without sharing",
                presence_v2(vec![room_v2(
                    None,
                    vec![VoiceParticipantV2 {
                        share_started_at: Some(Timestamp::parse("2026-11-07T12:00:04Z").unwrap()),
                        ..participant_v2(3)
                    }],
                )]),
                Some("share_started_at without sharing"),
            ),
            (
                "a zero start",
                presence_v2(vec![room_v2(
                    None,
                    vec![VoiceParticipantV2 {
                        share_started_at: Some(zero),
                        ..sharer_v2(3, "2026-11-07T12:00:04Z")
                    }],
                )]),
                Some("share_started_at is zero"),
            ),
            (
                "a quality without sharing",
                presence_v2(vec![room_v2(
                    None,
                    vec![VoiceParticipantV2 {
                        share_quality: q(VoiceShareResolution::P720, 30),
                        ..participant_v2(3)
                    }],
                )]),
                Some("share_quality without sharing"),
            ),
            (
                "a frame rate outside the picker's",
                presence_v2(vec![room_v2(
                    None,
                    vec![VoiceParticipantV2 {
                        share_quality: q(VoiceShareResolution::P720, 24),
                        ..sharer_v2(3, "2026-11-07T12:00:04Z")
                    }],
                )]),
                Some("frame_rate 24"),
            ),
            (
                "sharing_audio without sharing",
                presence_v2(vec![room_v2(
                    None,
                    vec![VoiceParticipantV2 {
                        sharing_audio: true,
                        ..participant_v2(3)
                    }],
                )]),
                Some("sharing_audio without sharing"),
            ),
        ];
        for (name, document, problem) in table {
            let result = document.validate();
            match problem {
                None => assert!(result.is_ok(), "{name}: {result:?}"),
                Some(want) => {
                    let got = result.expect_err(name).to_string();
                    assert!(got.contains(want), "{name}: {got}");
                }
            }
        }
    }

    #[test]
    fn v1_still_refuses_two_sharers_and_v2_reads_the_same_room() {
        let v1_sharer = |id| VoiceParticipant {
            sharing: true,
            ..participant(id)
        };
        let v1 = presence(vec![room(None, vec![v1_sharer(3), v1_sharer(7)])]);
        let got = v1.validate().unwrap_err().to_string();
        assert!(got.contains("a room has one share at a time"), "{got}");
        // A v1 document cannot decode as v2 by changing the name: the sharers need starts.
        let mut doc = serde_json::to_value(&v1).unwrap();
        doc["schema"] = json!(VOICE_PRESENCE_SCHEMA_V2);
        let as_v2: VoicePresenceV2 = serde_json::from_value(doc).unwrap();
        assert!(as_v2.validate().is_err());
    }

    #[test]
    fn the_share_fields_of_a_v2_fixture_are_read() {
        let doc: VoicePresenceV2 =
            serde_json::from_value(fixture("voice-presence-v2.json")).unwrap();
        let room = doc.channel_room().unwrap();
        let sharers = room.sharers();
        assert_eq!(
            sharers.iter().map(|p| p.principal_id).collect::<Vec<_>>(),
            [3, 7]
        );
        assert_eq!(
            sharers[0].share_started_at,
            Timestamp::parse("2026-11-07T12:00:04.125Z")
        );
        assert_eq!(
            sharers[0].share_quality,
            Some(VoiceShareQuality {
                resolution: VoiceShareResolution::P1080,
                frame_rate: 60
            })
        );
        assert!(sharers[0].sharing_audio && sharers[0].camera);
        // The second sharer declared nothing.
        assert_eq!(sharers[1].share_quality, None);
        assert!(sharers[1].share_started_at.is_some());

        let ended: VoicePresenceV2 =
            serde_json::from_value(fixture("voice-presence-v2-share-ended.json")).unwrap();
        let quality = ended.channel_room().unwrap().sharers()[0].share_quality;
        assert_eq!(
            quality,
            Some(VoiceShareQuality {
                resolution: VoiceShareResolution::P720,
                frame_rate: 30
            })
        );
    }

    #[test]
    fn sharers_are_ordered_by_start_then_id() {
        let room = room_v2(
            None,
            vec![
                sharer_v2(3, "2026-11-07T12:05:00.000Z"),
                participant_v2(4),
                sharer_v2(5, "2026-11-07T12:00:00.000Z"),
                sharer_v2(2, "2026-11-07T12:05:00.000Z"),
            ],
        );
        let order: Vec<i64> = room.sharers().iter().map(|p| p.principal_id).collect();
        assert_eq!(order, [5, 2, 3]);
    }

    #[test]
    fn a_resolution_the_schema_does_not_name_fails_the_document() {
        for bad in ["4k", "1080P", ""] {
            let doc = json!({"resolution": bad, "frame_rate": 30});
            assert!(
                serde_json::from_value::<VoiceShareQuality>(doc).is_err(),
                "{bad}"
            );
        }
        let missing = json!({"resolution": "720p"});
        assert!(serde_json::from_value::<VoiceShareQuality>(missing).is_err());
    }

    #[test]
    fn a_v2_participant_who_is_not_sharing_encodes_as_a_v1_one() {
        let v1 = serde_json::to_value(participant(3)).unwrap();
        let v2 = serde_json::to_value(VoiceParticipantV2 {
            joined_at: participant(3).joined_at,
            ..participant_v2(3)
        })
        .unwrap();
        assert_eq!(v1, v2);
    }

    #[test]
    fn presence_is_validated_as_the_schema_validates_it() {
        let zero = Timestamp::parse("0001-01-01T00:00:00Z").unwrap();
        let table: Vec<(&str, VoicePresenceV1, Option<&str>)> = vec![
            ("nobody connected", presence(vec![room(None, vec![])]), None),
            ("no rooms at all", presence(vec![]), None),
            (
                "two people, one talking",
                presence(vec![room(
                    None,
                    vec![
                        VoiceParticipant {
                            transmitting: true,
                            ..participant(3)
                        },
                        participant(7),
                    ],
                )]),
                None,
            ),
            (
                "a channel room and a net room",
                presence(vec![
                    room(None, vec![participant(3)]),
                    room(Some(Audience::net(3)), vec![participant(3)]),
                ]),
                None,
            ),
            (
                "not configured",
                VoicePresenceV1 {
                    configured: false,
                    available: false,
                    ..presence(vec![])
                },
                None,
            ),
            (
                "another schema name",
                VoicePresenceV1 {
                    schema: "conch.voice_presence.v2".into(),
                    ..presence(vec![])
                },
                Some("schema must be"),
            ),
            (
                "no schema name",
                VoicePresenceV1 {
                    schema: String::new(),
                    ..presence(vec![])
                },
                Some("schema must be"),
            ),
            (
                "channel zero",
                VoicePresenceV1 {
                    channel_id: 0,
                    ..presence(vec![])
                },
                Some("channel_id must be positive"),
            ),
            (
                "available but not configured",
                VoicePresenceV1 {
                    configured: false,
                    ..presence(vec![])
                },
                Some("cannot be available when not configured"),
            ),
            (
                "rooms while unavailable",
                VoicePresenceV1 {
                    available: false,
                    ..presence(vec![room(None, vec![])])
                },
                Some("no rooms when not available"),
            ),
            (
                "a participant with no id",
                presence(vec![room(None, vec![participant(0)])]),
                Some("principal_id must be positive"),
            ),
            (
                "transmitting without being able to publish",
                presence(vec![room(
                    None,
                    vec![VoiceParticipant {
                        can_publish: false,
                        transmitting: true,
                        ..participant(3)
                    }],
                )]),
                Some("cannot be transmitting without can_publish"),
            ),
            (
                "a participant with no join time",
                presence(vec![room(
                    None,
                    vec![VoiceParticipant {
                        joined_at: zero,
                        ..participant(3)
                    }],
                )]),
                Some("joined_at is required"),
            ),
            (
                "a principal twice in one room",
                presence(vec![room(None, vec![participant(3), participant(3)])]),
                Some("principal 3 more than once"),
            ),
            (
                "one participant sharing with sound",
                presence(vec![room(
                    None,
                    vec![
                        VoiceParticipant {
                            sharing: true,
                            sharing_audio: true,
                            ..participant(3)
                        },
                        participant(7),
                    ],
                )]),
                None,
            ),
            (
                "sharing without being able to publish",
                presence(vec![room(
                    None,
                    vec![VoiceParticipant {
                        can_publish: false,
                        sharing: true,
                        ..participant(3)
                    }],
                )]),
                Some("cannot be sharing without can_publish"),
            ),
            (
                "sound of a share without the share",
                presence(vec![room(
                    None,
                    vec![VoiceParticipant {
                        sharing_audio: true,
                        ..participant(3)
                    }],
                )]),
                Some("cannot have sharing_audio without sharing"),
            ),
            (
                "two participants sharing in one room",
                presence(vec![room(
                    None,
                    vec![
                        VoiceParticipant {
                            sharing: true,
                            ..participant(3)
                        },
                        VoiceParticipant {
                            sharing: true,
                            ..participant(7)
                        },
                    ],
                )]),
                Some("principals 3 and 7 as sharing"),
            ),
            // The camera (ADR-015): it needs can_publish, and a room may hold
            // any number; the cap is the server's, not the schema's.
            (
                "two participants with cameras, one sharing",
                presence(vec![room(
                    None,
                    vec![
                        VoiceParticipant {
                            sharing: true,
                            camera: true,
                            ..participant(3)
                        },
                        VoiceParticipant {
                            camera: true,
                            ..participant(7)
                        },
                    ],
                )]),
                None,
            ),
            (
                "a camera without being able to publish",
                presence(vec![room(
                    None,
                    vec![VoiceParticipant {
                        can_publish: false,
                        camera: true,
                        ..participant(3)
                    }],
                )]),
                Some("cannot have a camera without can_publish"),
            ),
            (
                "two channel rooms",
                presence(vec![room(None, vec![]), room(None, vec![])]),
                Some("more than one room for the same audience"),
            ),
            (
                "a room with a malformed audience",
                presence(vec![room(Some(Audience::principals(vec![])), vec![])]),
                Some("at least one principal_id"),
            ),
        ];
        for (name, value, want) in table {
            match want {
                None => value.validate().unwrap_or_else(|e| panic!("{name}: {e}")),
                Some(want) => {
                    let got = problem(value.validate());
                    assert!(got.contains(want), "{name}: {got}");
                }
            }
        }
    }

    #[test]
    fn presence_and_sessions_tolerate_fields_they_do_not_know() {
        let mut doc = fixture("voice-presence-v1.json");
        doc["later_field"] = json!({"anything": [1, 2, 3]});
        doc["rooms"][0]["later_field"] = json!(true);
        doc["rooms"][0]["participants"][0]["later_field"] = json!("x");
        let decoded: VoicePresenceV1 = serde_json::from_value(doc).unwrap();
        decoded.validate().unwrap();
        assert_eq!(
            serde_json::to_value(&decoded).unwrap(),
            fixture("voice-presence-v1.json")
        );

        // A published v3 participant gained server_muted (issue #3606) and may gain more.
        let mut doc = fixture("voice-presence-v3.json");
        doc["rooms"][0]["participants"][0]["later_field"] = json!(true);
        let decoded: VoicePresenceV3 = serde_json::from_value(doc).unwrap();
        decoded.validate().unwrap();
        assert_eq!(
            serde_json::to_value(&decoded).unwrap(),
            fixture("voice-presence-v3.json")
        );

        let mut doc = fixture("voice-session-response-v1-net.json");
        doc["later_field"] = json!(1);
        doc["rooms"][1]["later_field"] = json!(1);
        doc["rooms"][1]["audience"]["later_field"] = json!(1);
        let decoded: VoiceSessionResponseV1 = serde_json::from_value(doc).unwrap();
        decoded.validate().unwrap();

        let decoded: ErrorBody =
            serde_json::from_value(json!({"code": "c", "message": "m", "request_id": "r"}))
                .unwrap();
        assert_eq!(decoded.code, "c");
    }

    #[test]
    fn a_field_the_schema_always_writes_must_be_there() {
        for missing in ["schema", "channel_id", "configured", "available", "rooms"] {
            let mut doc = fixture("voice-presence-v1.json");
            doc.as_object_mut().unwrap().remove(missing);
            assert!(
                serde_json::from_value::<VoicePresenceV1>(doc).is_err(),
                "presence without {missing}"
            );
        }
        for missing in ["principal_id", "can_publish", "transmitting", "joined_at"] {
            let mut doc = fixture("voice-presence-v1.json");
            doc["rooms"][0]["participants"][0]
                .as_object_mut()
                .unwrap()
                .remove(missing);
            assert!(
                serde_json::from_value::<VoicePresenceV1>(doc).is_err(),
                "participant without {missing}"
            );
        }
        for missing in ["room", "token", "can_publish", "expires_at"] {
            let mut doc = fixture("voice-session-response-v1.json");
            doc["rooms"][0].as_object_mut().unwrap().remove(missing);
            assert!(
                serde_json::from_value::<VoiceSessionResponseV1>(doc).is_err(),
                "grant without {missing}"
            );
        }
        let mut doc = fixture("voice-presence-v1.json");
        doc["rooms"] = Value::Null;
        assert!(
            serde_json::from_value::<VoicePresenceV1>(doc).is_err(),
            "rooms: null"
        );
    }

    #[test]
    fn a_transmit_report_rejects_fields_it_does_not_declare_at_any_depth() {
        for body in [
            json!({"state": "started", "at": "2026-10-09T12:00:45.000Z"}),
            json!({"state": "started", "seq": 4}),
            json!({"state": "started", "principal_id": 7}),
            json!({"state": "started", "room": "conch-FAKE-room"}),
            json!({"state": "started", "token": "FAKE-join-token"}),
            json!({"state": "started", "audience": {"kind": "net", "net_id": 3, "room": "x"}}),
            json!({"state": "Started"}),
            json!({"state": "paused"}),
            json!({}),
        ] {
            assert!(
                serde_json::from_value::<VoiceTransmitReportV1>(body.clone()).is_err(),
                "{body} accepted"
            );
        }
        // null for audience is the same as leaving it out.
        let report: VoiceTransmitReportV1 =
            serde_json::from_value(json!({"state": "stopped", "audience": null})).unwrap();
        assert_eq!(
            report,
            VoiceTransmitReportV1 {
                state: VoiceTransmitState::Stopped,
                audience: None
            }
        );

        let report = VoiceTransmitReportV1 {
            state: VoiceTransmitState::Started,
            audience: Some(Audience::net(0)),
        };
        assert!(problem(report.validate()).contains("net_id must be positive"));
    }

    #[test]
    fn a_document_is_a_json_object_and_never_an_array_of_its_fields() {
        // Each of these is what serde's derived decoder would accept: the fields, in
        // order, with no names. Go's decoder refuses every one.
        fn refused<T: DeserializeOwned + fmt::Debug>(what: &str, body: Value) {
            let result = serde_json::from_value::<T>(body.clone());
            assert!(result.is_err(), "{what} decoded from {body}: {result:?}");
            let result = serde_json::from_str::<T>(&body.to_string());
            assert!(
                result.is_err(),
                "{what} decoded from text {body}: {result:?}"
            );
        }
        let stamp = "2026-10-09T12:00:45.000Z";
        refused::<VoicePresenceV1>(
            "presence",
            json!(["conch.voice_presence.v1", 7, true, true, []]),
        );
        refused::<VoiceSessionResponseV1>(
            "a session",
            json!(["wss://voice.example", "p7", [["r", "t", true, stamp]]]),
        );
        refused::<VoiceSessionResponseV1>(
            "a session, with its grant an object",
            json!(["wss://voice.example", "p7",
                   [{"room": "r", "token": "t", "can_publish": true, "expires_at": stamp}]]),
        );
        refused::<VoiceSessionResponseV1>(
            "a session whose grant is an array",
            json!({"livekit_url": "wss://voice.example", "identity": "p7",
                   "rooms": [["conch-FAKE-room", "FAKE-join-token", true, stamp]]}),
        );
        refused::<VoiceRoomGrant>("a grant", json!(["r", "t", true, stamp]));
        refused::<VoiceRoomGrant>(
            "a grant with an audience",
            json!(["r", "t", true, stamp, null]),
        );
        refused::<VoicePresenceV1>(
            "presence whose room is an array",
            json!({"schema": "conch.voice_presence.v1", "channel_id": 7, "configured": true,
                   "available": true, "rooms": [[null, []]]}),
        );
        refused::<VoicePresenceRoom>("a room", json!([null, []]));
        refused::<VoicePresenceV1>(
            "presence whose participant is an array",
            json!({"schema": "conch.voice_presence.v1", "channel_id": 7, "configured": true,
                   "available": true, "rooms": [{"participants": [[3, true, false, stamp]]}]}),
        );
        refused::<VoiceParticipant>("a participant", json!([3, true, false, stamp]));
        refused::<Audience>("an audience", json!(["net", 3, []]));
        refused::<Audience>("an audience", json!(["net", 3]));
        refused::<VoiceRoomGrant>(
            "a grant whose audience is an array",
            json!({"room": "r", "token": "t", "can_publish": true, "expires_at": stamp,
                   "audience": ["net", 3]}),
        );
        refused::<VoiceTransmitReportV1>("a report", json!(["started"]));
        refused::<VoiceTransmitReportV1>("a report", json!(["started", null]));
        refused::<VoiceTransmitReportV1>(
            "a report whose audience is an array",
            json!({"state": "started", "audience": ["net", 3]}),
        );
        refused::<ErrorBody>("an error document", json!(["forbidden", "no"]));
        // Nor from anything else that is not an object.
        for body in [json!(null), json!("x"), json!(7), json!(true), json!([])] {
            refused::<VoicePresenceV1>("presence", body.clone());
            refused::<VoiceSessionResponseV1>("a session", body.clone());
            refused::<ErrorBody>("an error document", body);
        }
    }

    #[test]
    fn a_word_is_a_json_string_and_nothing_else() {
        // serde's derived decoder for an enum also takes {"net": null}; Go's takes a string.
        for body in [
            json!({"net": null}),
            json!({"net": []}),
            json!(["net"]),
            json!(0),
            json!(null),
            json!("Net"),
            json!("NET"),
            json!(" net"),
            json!(""),
        ] {
            assert!(
                serde_json::from_value::<AudienceKind>(body.clone()).is_err(),
                "{body}"
            );
        }
        for body in [
            json!({"started": null}),
            json!(["started"]),
            json!(1),
            json!("Started"),
        ] {
            assert!(
                serde_json::from_value::<VoiceTransmitState>(body.clone()).is_err(),
                "{body}"
            );
        }
        assert_eq!(
            serde_json::from_value::<AudienceKind>(json!("net")).unwrap(),
            AudienceKind::Net
        );
        assert_eq!(
            serde_json::from_value::<AudienceKind>(json!("principals")).unwrap(),
            AudienceKind::Principals
        );
        assert_eq!(
            serde_json::from_value::<VoiceTransmitState>(json!("stopped")).unwrap(),
            VoiceTransmitState::Stopped
        );
        assert!(
            serde_json::from_value::<Audience>(json!({"kind": {"net": null}, "net_id": 3}))
                .is_err()
        );
        // A secret is a string, not a one-element array of one.
        assert!(serde_json::from_value::<Secret>(json!(["FAKE-join-token"])).is_err());
    }

    #[test]
    fn a_field_given_twice_is_refused() {
        // Through text: a serde_json::Value cannot hold the same key twice.
        let twice = r#"{"code": "forbidden", "message": "a", "code": "voice_unavailable"}"#;
        assert!(serde_json::from_str::<ErrorBody>(twice).is_err());
        let twice = r#"{"state": "started", "state": "stopped"}"#;
        assert!(serde_json::from_str::<VoiceTransmitReportV1>(twice).is_err());
    }

    #[test]
    fn presence_carries_no_token_and_no_room_name() {
        fn keys(value: &Value, into: &mut BTreeSet<String>) {
            match value {
                Value::Object(map) => {
                    for (key, inner) in map {
                        into.insert(key.clone());
                        keys(inner, into);
                    }
                }
                Value::Array(items) => items.iter().for_each(|item| keys(item, into)),
                _ => {}
            }
        }
        let full = presence(vec![
            room(None, vec![participant(3)]),
            room(Some(Audience::net(3)), vec![participant(3)]),
            room(Some(Audience::principals(vec![3, 7])), vec![participant(7)]),
        ]);
        let mut seen = BTreeSet::new();
        keys(&serde_json::to_value(&full).unwrap(), &mut seen);
        for forbidden in ["token", "room", "room_name"] {
            assert!(
                !seen.contains(forbidden),
                "presence encodes a {forbidden} field"
            );
        }
    }
}
