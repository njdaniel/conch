//! The share's sound matched to a window or chosen by the person, in
//! `conch.voice_control.v5` (`pkg/schema/voice_control_v5.go`, issue #2557).
//!
//! v5 is v4 with two more optional fields on `set_share_audio` (`window`, the picked
//! window's title, and `app`, an application the helper listed) and three more on the state
//! while the share's sound is on (`share_audio_selection`, `share_audio_app` and
//! `share_audio_apps`). Every other line is v4's under v5's name, read by the v4 rules.
//! Window titles and application names are never shown by `Debug`.

use std::fmt;

use serde::Serialize;

use crate::control::{
    Loose, VoiceControlErrorCode, VoiceControlMessage, VoiceControlRefusal, encode_line, frame,
    id_in_range, refused, typed,
};
use crate::control_v3::{
    VOICE_CONTROL_SCHEMA_V3, VoiceControlCommandV3, VoiceControlShareAudio, VoiceControlStateV3,
    VoiceShareAudioScope,
};
use crate::control_v4::{
    CallQualityV4, CommandV4, StartV4, VOICE_CONTROL_SCHEMA_V4, call_quality_line, parse_command_v4,
};
use crate::{Error, to_line};

/// The schema carried by every v5 line except the hello.
pub const VOICE_CONTROL_SCHEMA_V5: &str = "conch.voice_control.v5";
/// The longest window title a `set_share_audio` may carry, in bytes.
pub const VOICE_CONTROL_MAX_SHARE_AUDIO_WINDOW_BYTES: usize = 512;
/// The longest application name in a `set_share_audio` or a state, in bytes.
pub const VOICE_CONTROL_MAX_SHARE_AUDIO_APP_BYTES: usize = 64;
/// The most applications a state lists.
pub const VOICE_CONTROL_MAX_SHARE_AUDIO_APPS: usize = 16;

/// Go's `validVoiceControlShareAudioLabel`: 1 to `limit` bytes, no control character, no
/// bidirectional override or isolate, and no white space at either end.
#[must_use]
pub fn valid_share_audio_label(label: &str, limit: usize) -> bool {
    !label.is_empty()
        && label.len() <= limit
        && label.trim() == label
        && !label.chars().any(|c| {
            c.is_control() || matches!(c, '\u{202a}'..='\u{202e}' | '\u{2066}'..='\u{2069}')
        })
}

/// What a v5 `set_share_audio` with the application scope names, if anything.
#[derive(Clone, PartialEq, Eq)]
pub enum ShareAudioTarget {
    /// The picked window's title, to match.
    Window(String),
    /// An application the helper listed, chosen by the person.
    App(String),
}

impl fmt::Debug for ShareAudioTarget {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(match self {
            ShareAudioTarget::Window(_) => "Window(..)",
            ShareAudioTarget::App(_) => "App(..)",
        })
    }
}

/// A validated v5 `set_share_audio`.
#[derive(Clone, PartialEq, Eq)]
pub struct SetShareAudioV5 {
    /// The command's id.
    pub id: i64,
    /// Capture and publish, or stop.
    pub capturing: bool,
    /// Which sound: `Some` exactly when capturing.
    pub scope: Option<VoiceShareAudioScope>,
    /// The owner's own application name: `Some` exactly when capturing.
    pub application_name: Option<String>,
    /// The window or the application, with the application scope only.
    pub target: Option<ShareAudioTarget>,
}

impl fmt::Debug for SetShareAudioV5 {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("SetShareAudioV5")
            .field("id", &self.id)
            .field("capturing", &self.capturing)
            .field("scope", &self.scope)
            .field(
                "application_name",
                &self.application_name.as_ref().map(|_| ".."),
            )
            .field("target", &self.target)
            .finish()
    }
}

/// A v5 command.
#[derive(Debug)]
pub enum CommandV5 {
    /// A start, as v4 reads it.
    Start(StartV4),
    /// A `set_share_audio`.
    SetShareAudio(SetShareAudioV5),
    /// `get_call_quality`, as v4 reads it.
    GetCallQuality {
        /// The command's id.
        id: i64,
    },
    /// Any other command, whose fields and rules are v3's (as v4 carries them).
    Carried(VoiceControlCommandV3),
}

/// An optional string by the rule of Go's `optWord`: absent is `None`; present, it must be
/// a string and not empty.
fn opt_word(
    fields: &serde_json::Map<String, serde_json::Value>,
    key: &str,
    invalid: VoiceControlRefusal,
) -> Result<Option<String>, VoiceControlRefusal> {
    match fields.get(key) {
        None => Ok(None),
        Some(serde_json::Value::String(s)) if !s.is_empty() => Ok(Some(s.clone())),
        Some(_) => Err(invalid),
    }
}

/// Reads one v5 command, with the framing and id rules of every version, and then v4's
/// rules for the command's body.
///
/// # Errors
///
/// The fixed protocol refusal, and the command's id when it had a usable one.
pub fn parse_command_v5(line: &[u8]) -> Result<CommandV5, VoiceControlRefusal> {
    let (text, head) = frame(line)?;
    head.check_schema_is(VOICE_CONTROL_SCHEMA_V5)?;
    let id = match head.id {
        Some(Loose::Whole(id)) if id_in_range(id) => id,
        _ => return Err(refused(VoiceControlErrorCode::Invalid, None)),
    };
    let invalid = refused(VoiceControlErrorCode::Invalid, Some(id));
    let mut fields: serde_json::Map<String, serde_json::Value> = typed(text, Some(id))?;
    fields.insert("schema".into(), VOICE_CONTROL_SCHEMA_V4.into());
    let carried = serde_json::to_vec(&fields).map_err(|_| invalid)?;
    let command = match parse_command_v4(&carried)? {
        CommandV4::Start(start) => CommandV5::Start(start),
        CommandV4::GetCallQuality { id } => CommandV5::GetCallQuality { id },
        CommandV4::Carried(VoiceControlCommandV3::SetShareAudio(c)) => {
            // Read only once the kind is known to be set_share_audio, as Go's reader does:
            // any other command, or an unknown kind, never looks at them.
            let window = opt_word(&fields, "window", invalid)?;
            let app = opt_word(&fields, "app", invalid)?;
            let target = match (window, app) {
                (None, None) => None,
                (Some(_), Some(_)) => return Err(invalid),
                (Some(window), None) => {
                    valid_share_audio_label(&window, VOICE_CONTROL_MAX_SHARE_AUDIO_WINDOW_BYTES)
                        .then_some(ShareAudioTarget::Window(window))
                        .ok_or(invalid)
                        .map(Some)?
                }
                (None, Some(app)) => {
                    valid_share_audio_label(&app, VOICE_CONTROL_MAX_SHARE_AUDIO_APP_BYTES)
                        .then_some(ShareAudioTarget::App(app))
                        .ok_or(invalid)
                        .map(Some)?
                }
            };
            if target.is_some() && c.scope != Some(VoiceShareAudioScope::Application) {
                return Err(invalid);
            }
            CommandV5::SetShareAudio(SetShareAudioV5 {
                id: c.id,
                capturing: c.capturing,
                scope: c.scope,
                application_name: c.application_name,
                target,
            })
        }
        CommandV4::Carried(command) => CommandV5::Carried(command),
    };
    Ok(command)
}

/// Writes a v5 event whose fields are carried over from v3 (an ack, a protocol error).
///
/// # Errors
///
/// The v3 writer's validation or framing error.
pub fn carried_event_v5(event: &impl VoiceControlMessage) -> Result<String, Error> {
    let line = to_line(event)?;
    Ok(line.replacen(
        &format!("\"schema\":\"{VOICE_CONTROL_SCHEMA_V3}\""),
        &format!("\"schema\":\"{VOICE_CONTROL_SCHEMA_V5}\""),
        1,
    ))
}

/// Writes a v5 `call_quality` event: v4's under v5's name.
///
/// # Errors
///
/// The v4 writer's error.
pub fn call_quality_line_v5(seq: i64, quality: &CallQualityV4) -> Result<String, Error> {
    call_quality_line(VOICE_CONTROL_SCHEMA_V5, seq, quality)
}

/// What the share's sound is now, as a v5 state says it.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum VoiceControlShareAudioSelectionV5 {
    /// One application's playback.
    App,
    /// Everything but the call.
    System,
    /// No application matched: nothing is captured.
    NoMatch,
    /// More than one application could be the window's: nothing is captured.
    Ambiguous,
}

/// The v5 fields of a state while the share's sound is on. `Debug` shows no name.
#[derive(Clone, PartialEq, Eq)]
pub struct ShareAudioSelectionV5 {
    /// `share_audio_selection`.
    pub selection: VoiceControlShareAudioSelectionV5,
    /// `share_audio_app`: `Some` exactly with [`VoiceControlShareAudioSelectionV5::App`].
    pub app: Option<String>,
    /// `share_audio_apps`.
    pub apps: Vec<String>,
}

impl fmt::Debug for ShareAudioSelectionV5 {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("ShareAudioSelectionV5")
            .field("selection", &self.selection)
            .field("app", &self.app.as_ref().map(|_| ".."))
            .field("apps", &self.apps.len())
            .finish()
    }
}

impl ShareAudioSelectionV5 {
    /// Go's `VoiceControlStateV5.Validate` for these fields, given the rest of the state.
    fn check(&self, sources: i64) -> Result<(), Error> {
        let fault = |problem: &str| {
            Err(Error::Invalid {
                what: "a voice control v5 state",
                problem: problem.to_owned(),
            })
        };
        if (self.selection == VoiceControlShareAudioSelectionV5::App) != self.app.is_some() {
            return fault("share_audio_app goes with the app selection only");
        }
        if let Some(app) = &self.app
            && !valid_share_audio_label(app, VOICE_CONTROL_MAX_SHARE_AUDIO_APP_BYTES)
        {
            return fault("share_audio_app is not a label");
        }
        if matches!(
            self.selection,
            VoiceControlShareAudioSelectionV5::NoMatch
                | VoiceControlShareAudioSelectionV5::Ambiguous
        ) && sources != 0
        {
            return fault("no_match and ambiguous capture nothing");
        }
        if self.apps.len() > VOICE_CONTROL_MAX_SHARE_AUDIO_APPS {
            return fault("share_audio_apps is too long");
        }
        for (at, app) in self.apps.iter().enumerate() {
            if !valid_share_audio_label(app, VOICE_CONTROL_MAX_SHARE_AUDIO_APP_BYTES)
                || self.apps[..at].contains(app)
            {
                return fault("share_audio_apps holds a bad or repeated label");
            }
        }
        Ok(())
    }
}

#[derive(Serialize)]
struct Processing {
    echo_cancellation: bool,
    noise_suppression: bool,
}

#[derive(Serialize)]
struct StateV5<'a> {
    #[serde(flatten)]
    state: VoiceControlStateV3,
    processing: Processing,
    #[serde(skip_serializing_if = "Option::is_none")]
    participant_sid: Option<&'a str>,
    #[serde(skip_serializing_if = "Option::is_none")]
    share_audio_selection: Option<VoiceControlShareAudioSelectionV5>,
    #[serde(skip_serializing_if = "Option::is_none")]
    share_audio_app: Option<&'a str>,
    #[serde(skip_serializing_if = "Option::is_none")]
    share_audio_apps: Option<&'a [String]>,
}

/// Writes a v5 state: the v4 state, the local participant ID while connected, and the
/// selection while the share's sound is on. With
/// the sound on and no selection known yet, the state says `no_match` with nothing listed:
/// nothing is captured until the engine has decided.
///
/// # Errors
///
/// A validation or encoding error if the state cannot be written.
pub fn state_line_v5(
    mut state: VoiceControlStateV3,
    echo_enabled: bool,
    selection: Option<&ShareAudioSelectionV5>,
    participant_sid: Option<&str>,
) -> Result<String, Error> {
    state.share_audio_streams.clear();
    state.validate()?;
    if participant_sid
        .is_some_and(|sid| sid.is_empty() || state.phase != crate::VoiceControlPhase::Connected)
    {
        return Err(Error::Invalid {
            what: "a voice control v5 state",
            problem: "participant_sid must be nonempty and present only while connected".to_owned(),
        });
    }
    state.schema = VOICE_CONTROL_SCHEMA_V5.to_owned();
    let pending = ShareAudioSelectionV5 {
        selection: VoiceControlShareAudioSelectionV5::NoMatch,
        app: None,
        apps: Vec::new(),
    };
    let on = state.share_audio == VoiceControlShareAudio::On;
    let selection = match (on, selection) {
        (false, _) => None,
        (true, Some(selection)) => Some(selection),
        (true, None) if state.share_audio_sources == 0 => Some(&pending),
        // Capturing with nothing to say what: never written.
        (true, None) => {
            return Err(Error::Invalid {
                what: "a voice control v5 state",
                problem: "capturing with no selection".to_owned(),
            });
        }
    };
    if let Some(selection) = selection {
        selection.check(state.share_audio_sources)?;
    }
    let (share_audio_selection, share_audio_app, share_audio_apps) = (
        selection.map(|s| s.selection),
        selection.and_then(|s| s.app.as_deref()),
        selection.map(|s| s.apps.as_slice()),
    );
    encode_line(&StateV5 {
        state,
        processing: Processing {
            echo_cancellation: echo_enabled,
            noise_suppression: echo_enabled,
        },
        participant_sid,
        share_audio_selection,
        share_audio_app,
        share_audio_apps,
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    fn line(text: &str) -> Vec<u8> {
        text.as_bytes().to_vec()
    }

    #[test]
    fn set_share_audio_reads_a_window_or_an_app_with_the_application_scope_only() {
        let base =
            r#""schema":"conch.voice_control.v5","kind":"set_share_audio","id":8,"capturing":true"#;
        let app = r#""scope":"application","application_name":"Conch""#;
        let read = |rest: &str| parse_command_v5(&line(&format!("{{{base},{rest}}}")));
        match read(&format!(r#"{app},"window":"Video — Mozilla Firefox""#)) {
            Ok(CommandV5::SetShareAudio(c)) => {
                assert_eq!(
                    c.target,
                    Some(ShareAudioTarget::Window("Video — Mozilla Firefox".into()))
                );
            }
            other => panic!("{other:?}"),
        }
        match read(&format!(r#"{app},"app":"Firefox""#)) {
            Ok(CommandV5::SetShareAudio(c)) => {
                assert_eq!(c.target, Some(ShareAudioTarget::App("Firefox".into())));
            }
            other => panic!("{other:?}"),
        }
        match read(app) {
            Ok(CommandV5::SetShareAudio(c)) => assert_eq!(c.target, None),
            other => panic!("{other:?}"),
        }
        for bad in [
            r#""scope":"system_excluding_call","application_name":"Conch","window":"Firefox""#
                .to_owned(),
            r#""scope":"system_excluding_call","application_name":"Conch","app":"Firefox""#
                .to_owned(),
            format!(r#"{app},"window":"Firefox","app":"Firefox""#),
            format!(r#"{app},"window":"""#),
            format!(r#"{app},"window":null"#),
            format!(r#"{app},"window":7"#),
            format!(r#"{app},"app":"Fire{}fox""#, '\u{202e}'),
            format!(r#"{app},"app":" Firefox""#),
            format!(r#"{app},"app":"{}""#, "a".repeat(65)),
            format!(r#"{app},"window":"{}""#, "w".repeat(513)),
        ] {
            let refusal = read(&bad).unwrap_err();
            assert_eq!(refusal.code, VoiceControlErrorCode::Invalid, "{bad}");
            assert_eq!(refusal.id, Some(8), "{bad}");
        }
        let stop = parse_command_v5(&line(
            r#"{"schema":"conch.voice_control.v5","kind":"set_share_audio","id":9,"capturing":false,"window":"x"}"#,
        ));
        assert_eq!(stop.unwrap_err().code, VoiceControlErrorCode::Invalid);
    }

    #[test]
    fn other_versions_are_unknown_schema() {
        for schema in ["conch.voice_control.v4", "conch.voice_control.v3"] {
            let refusal = parse_command_v5(&line(&format!(
                r#"{{"schema":"{schema}","kind":"get_state","id":1}}"#
            )))
            .unwrap_err();
            assert_eq!(refusal.code, VoiceControlErrorCode::UnknownSchema);
        }
        assert!(matches!(
            parse_command_v5(&line(
                r#"{"schema":"conch.voice_control.v5","kind":"get_state","id":1}"#
            )),
            Ok(CommandV5::Carried(VoiceControlCommandV3::GetState(_)))
        ));
    }

    #[test]
    fn debug_shows_no_title_or_name() {
        let c = SetShareAudioV5 {
            id: 1,
            capturing: true,
            scope: Some(VoiceShareAudioScope::Application),
            application_name: Some("Secret".into()),
            target: Some(ShareAudioTarget::Window("Secret".into())),
        };
        let s = ShareAudioSelectionV5 {
            selection: VoiceControlShareAudioSelectionV5::App,
            app: Some("Secret".into()),
            apps: vec!["Secret".into()],
        };
        let shown = format!("{c:?} {s:?}");
        assert!(!shown.contains("Secret"), "{shown}");
    }

    /// `pkg/schema/testdata/voice-control-v5`, read in place.
    fn fixtures() -> std::path::PathBuf {
        std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
            .join("../../../pkg/schema/testdata/voice-control-v5")
    }

    fn fixture_text(name: &str) -> String {
        let path = fixtures().join(name);
        std::fs::read_to_string(&path).unwrap_or_else(|e| panic!("read {}: {e}", path.display()))
    }

    /// Go's indented encoding made into the compact line Go's writer writes: the white
    /// space outside strings taken out.
    fn compact(text: &str) -> String {
        let mut out = String::with_capacity(text.len());
        let (mut in_string, mut escaped) = (false, false);
        for c in text.chars() {
            if in_string {
                out.push(c);
                match (escaped, c) {
                    (true, _) => escaped = false,
                    (false, '\\') => escaped = true,
                    (false, '"') => in_string = false,
                    _ => {}
                }
            } else if c == '"' {
                in_string = true;
                out.push(c);
            } else if !c.is_whitespace() {
                out.push(c);
            }
        }
        out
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
        code: Option<String>,
        id: Option<i64>,
    }

    /// Every command case of the Go conformance document, read by this reader: accepted, or
    /// refused with the same code and id.
    #[test]
    fn the_go_command_cases_hold() {
        let cases: Cases = serde_json::from_str(&fixture_text("cases.json")).unwrap();
        let mut tried = 0;
        for case in cases.cases.iter().filter(|c| c.direction == "command") {
            tried += 1;
            let read = parse_command_v5(case.line.as_bytes());
            match case.want.result.as_str() {
                "accept" => assert!(read.is_ok(), "{}: {read:?}", case.name),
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
        }
        assert!(tried > 10);
    }

    /// Every command golden is read, and every state golden is written byte for byte from
    /// its v3 fields and its selection.
    #[test]
    fn the_goldens_are_read_and_written_as_go_does() {
        for name in [
            "command-set-share-audio-window.json",
            "command-set-share-audio-app.json",
            "command-set-share-audio-application.json",
            "command-set-share-audio-system.json",
            "command-set-share-audio-stop.json",
        ] {
            let line = compact(&fixture_text(name));
            assert!(
                matches!(
                    parse_command_v5(line.as_bytes()),
                    Ok(CommandV5::SetShareAudio(_))
                ),
                "{name}"
            );
        }
        let start = compact(&fixture_text("command-start-channel.json"));
        assert!(matches!(
            parse_command_v5(start.as_bytes()),
            Ok(CommandV5::Start(_))
        ));
        for name in [
            "event-state-share-audio-off.json",
            "event-state-share-audio-app.json",
            "event-state-share-audio-app-silent.json",
            "event-state-share-audio-system.json",
            "event-state-share-audio-no-match.json",
            "event-state-share-audio-ambiguous.json",
            "event-state-share-audio-nothing-playing.json",
            "event-state-share-audio-unavailable.json",
        ] {
            let golden = compact(&fixture_text(name));
            let value: serde_json::Value = serde_json::from_str(&golden).unwrap();
            let v3 = golden.replacen(VOICE_CONTROL_SCHEMA_V5, VOICE_CONTROL_SCHEMA_V3, 1);
            let state: VoiceControlStateV3 = serde_json::from_str(&v3).unwrap();
            let selection = value
                .get("share_audio_selection")
                .map(|word| ShareAudioSelectionV5 {
                    selection: match word.as_str().unwrap() {
                        "app" => VoiceControlShareAudioSelectionV5::App,
                        "system" => VoiceControlShareAudioSelectionV5::System,
                        "no_match" => VoiceControlShareAudioSelectionV5::NoMatch,
                        "ambiguous" => VoiceControlShareAudioSelectionV5::Ambiguous,
                        other => panic!("{name}: {other}"),
                    },
                    app: value
                        .get("share_audio_app")
                        .map(|app| app.as_str().unwrap().to_owned()),
                    apps: value["share_audio_apps"]
                        .as_array()
                        .unwrap()
                        .iter()
                        .map(|app| app.as_str().unwrap().to_owned())
                        .collect(),
                });
            let written = state_line_v5(state, true, selection.as_ref(), None).unwrap();
            assert_eq!(written.trim_end(), golden, "{name}");
        }
    }

    #[test]
    fn a_state_that_captures_with_no_selection_is_never_written() {
        let golden = compact(&fixture_text("event-state-share-audio-system.json"));
        let v3 = golden.replacen(VOICE_CONTROL_SCHEMA_V5, VOICE_CONTROL_SCHEMA_V3, 1);
        let state: VoiceControlStateV3 = serde_json::from_str(&v3).unwrap();
        assert!(state_line_v5(state.clone(), true, None, None).is_err());
        let wrong = ShareAudioSelectionV5 {
            selection: VoiceControlShareAudioSelectionV5::NoMatch,
            app: None,
            apps: Vec::new(),
        };
        assert!(state_line_v5(state, true, Some(&wrong), None).is_err());
    }

    #[test]
    fn the_connected_state_carries_its_participant_sid() {
        let golden = compact(&fixture_text("event-state-share-audio-off.json"));
        let v3 = golden.replacen(VOICE_CONTROL_SCHEMA_V5, VOICE_CONTROL_SCHEMA_V3, 1);
        let state: VoiceControlStateV3 = serde_json::from_str(&v3).unwrap();
        let written = state_line_v5(state, true, None, Some("PA_mic")).unwrap();
        let value: serde_json::Value = serde_json::from_str(&written).unwrap();
        assert_eq!(value["participant_sid"], "PA_mic");
    }
}
