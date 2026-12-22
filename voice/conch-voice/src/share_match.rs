//! Which application's playback a window share's sound carries: the picked window matched to
//! the applications playing sound, or the application the person chose
//! (`docs/design/linux-share-audio.md` §19, Nick's decision of 2026-12-05 on issue #2557).
//!
//! Input: the owner's [`Target`] (everything but the call, the default; an application chosen
//! by name; a window title to match; or nothing), the owner's own application name, and the streams the
//! eligibility rule already let through (`share_eligibility.rs`: the call's playback and the
//! Conch process tree are gone before anything here sees them), each with its serial and
//! [`StreamFacts`]. Output: the serials to capture and a [`Selection`] for the state (what the
//! sound is now, the application captured, and the applications playing sound that could be
//! chosen). Owns: the one decision of the share's target, kept for the engine's life once a
//! window has matched ([`Selector`]). It opens nothing, logs nothing, and connects to nothing.
//!
//! The match is best effort, as Discord's is: application names are what the audio system
//! says (`application.name`, else the process binary), not a proof of who made the sound.
//! The rules that keep it from carrying the wrong thing:
//!
//! - **Only a unique match captures.** A window title is compared with each playing
//!   application's key ([`app_key`]: the name folded to lower-case letters and digits, and a
//!   few aliases such as "Mozilla Firefox" for Firefox). The whole title and its last segment
//!   after a separator (" — ", " - ", ...) are what can match. One application matching is
//!   captured; more than one is [`SelectionKind::Ambiguous`]; none, with an application's
//!   name still appearing inside the title, is also ambiguous; and none at all is
//!   [`SelectionKind::NoMatch`]. Ambiguous captures nothing, and so does no match but for the
//!   lone application below: never everything.
//! - **A lone application is the window's.** When the title names no application, or the pick
//!   gave no title (the Wayland portal's never does), and exactly one application is playing,
//!   that application is captured, and kept as a match is. None playing waits for the first
//!   to play alone; more than one is [`SelectionKind::NoMatch`], for the person to choose.
//! - **Asked once, the person decides.** Once a state has listed more than one application,
//!   or the title could be more than one's, no application is taken automatically for that
//!   request, and an application with only streams still waiting for their pid
//!   (`APP_PID_GRACE`) holds the lone decision back. What was decided ([`Decision`]: the
//!   kept application, and whether the person was asked) outlives an engine restarted for
//!   the same request after an SDK reconnect ([`Selector::kept`]).
//! - **A match is kept.** Once the window has matched an application, its key is kept for the
//!   life of the engine, so a stream that application opens later is followed, and a second
//!   application that starts playing later cannot make the share ambiguous or take it over.
//! - **Conch is never a candidate.** Besides the eligibility rule, an application whose key is
//!   the owner's own application name's is neither listed nor captured, whatever is asked.
//! - **Everything but the call is the default (#3184, `docs/design/linux-share-audio.md`
//!   §19.13).** [`Target::System`] is the one target that captures every eligible stream,
//!   unidentified ones included, and takes new ones as they appear. The desktop asks for it
//!   unless the person narrowed the share to one application ([`Target::App`]). The window
//!   match and the lone application above remain for a command that names a window or
//!   nothing, which the desktop no longer sends by default.

use std::collections::{BTreeMap, BTreeSet};
use std::fmt;
use std::sync::{Arc, Mutex};

use conch_voice_api::{
    VOICE_CONTROL_MAX_SHARE_AUDIO_APP_BYTES, VOICE_CONTROL_MAX_SHARE_AUDIO_APPS,
};

use crate::share_eligibility::StreamFacts;

/// What the owner asked the share's sound to be. `Debug` never shows a title or a name.
#[derive(Clone, PartialEq, Eq)]
pub enum Target {
    /// Everything but the call (`system_excluding_call`).
    System,
    /// The application whose window this title is: matched, and kept once matched.
    Window(String),
    /// The application of this name, one the helper listed.
    App(String),
    /// The application scope with no window and no application (a pick that gave no title):
    /// the one application playing, if it is the only one, else nothing, and the
    /// applications playing sound are listed.
    Nothing,
}

impl fmt::Debug for Target {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(match self {
            Target::System => "System",
            Target::Window(_) => "Window(..)",
            Target::App(_) => "App(..)",
            Target::Nothing => "Nothing",
        })
    }
}

/// What the share's sound is now.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum SelectionKind {
    /// One application's streams are captured.
    App,
    /// Everything but the call.
    System,
    /// No application matched, or none was named: nothing is captured.
    NoMatch,
    /// More than one application could be the window's: nothing is captured.
    Ambiguous,
}

/// What the state says of the share's sound. `Debug` shows counts, never a name.
#[derive(Clone, PartialEq, Eq)]
pub struct Selection {
    /// What the sound is now.
    pub kind: SelectionKind,
    /// The application captured: `Some` exactly with [`SelectionKind::App`].
    pub app: Option<String>,
    /// The applications playing sound that could be chosen, each once, sorted, at most
    /// [`VOICE_CONTROL_MAX_SHARE_AUDIO_APPS`].
    pub apps: Vec<String>,
}

impl fmt::Debug for Selection {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Selection")
            .field("kind", &self.kind)
            .field("app", &self.app.as_ref().map(|_| ".."))
            .field("apps", &self.apps.len())
            .finish()
    }
}

/// Names that the audio system, a window title and a package give the same application, by
/// their folded form ([`fold`]), and the key each stands for.
const ALIASES: &[(&str, &str)] = &[
    ("mozillafirefox", "firefox"),
    ("mozillafirefoxprivatebrowsing", "firefox"),
    ("firefoxbin", "firefox"),
    ("firefoxesr", "firefox"),
    ("orgmozillafirefox", "firefox"),
    ("firefoxdeveloperedition", "firefoxdeveloperedition"),
    ("jellyfinmediaplayer", "jellyfinmediaplayer"),
    ("jellyfindesktop", "jellyfinmediaplayer"),
    (
        "comgithubiwalton3jellyfinmediaplayer",
        "jellyfinmediaplayer",
    ),
    ("orgjellyfinjellyfindesktop", "jellyfinmediaplayer"),
    ("googlechrome", "chrome"),
    ("googlechromestable", "chrome"),
    ("chromiumbrowser", "chromium"),
    ("vlcmediaplayer", "vlc"),
    ("mpvmediaplayer", "mpv"),
    ("comspotifyclient", "spotify"),
];

/// The separators between a window title's parts: the application's name is the last part
/// in most desktop applications' titles ("Big Buck Bunny — Mozilla Firefox").
const SEPARATORS: &[&str] = &[" — ", " – ", " - ", " | ", " · ", " : "];

/// A label folded to lower-case letters and digits, all else dropped.
fn fold(label: &str) -> String {
    label
        .chars()
        .filter(|c| c.is_alphanumeric())
        .flat_map(char::to_lowercase)
        .collect()
}

/// The key an application is known by: its name or binary folded ([`fold`]), through
/// [`ALIASES`]. `None` for a label with no letter or digit.
#[must_use]
pub fn app_key(label: &str) -> Option<String> {
    let folded = fold(label);
    if folded.is_empty() {
        return None;
    }
    Some(
        ALIASES
            .iter()
            .find(|(alias, _)| *alias == folded)
            .map_or(folded, |(_, key)| (*key).to_owned()),
    )
}

/// The label a stream's application is shown by: its `application.name`, else the process
/// binary, trimmed, with control characters and bidirectional overrides dropped, cut to
/// [`VOICE_CONTROL_MAX_SHARE_AUDIO_APP_BYTES`] at a character boundary. `None` when nothing is
/// left, or when the label looks like a path.
#[must_use]
pub fn app_label(stream: &StreamFacts) -> Option<String> {
    let raw = stream
        .application_name
        .as_deref()
        .or(stream.application_binary.as_deref())?;
    if raw.contains(['/', '\\']) {
        return None;
    }
    let mut bytes = 0;
    let cleaned: String = raw
        .chars()
        .filter(|c| {
            !c.is_control() && !matches!(c, '\u{202a}'..='\u{202e}' | '\u{2066}'..='\u{2069}')
        })
        .take_while(|c| {
            bytes += c.len_utf8();
            bytes <= VOICE_CONTROL_MAX_SHARE_AUDIO_APP_BYTES
        })
        .collect();
    let trimmed = cleaned.trim();
    (!trimmed.is_empty() && app_key(trimmed).is_some()).then(|| trimmed.to_owned())
}

/// What a window title says of the applications whose keys are `keys`. `Debug` never shows
/// the application's key.
#[derive(Clone, PartialEq, Eq)]
pub enum WindowMatch {
    /// This one application's key.
    App(String),
    /// None of them.
    NoMatch,
    /// More than one could be the window's.
    Ambiguous,
}

impl fmt::Debug for WindowMatch {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::App(_) => f.write_str("App(..)"),
            Self::NoMatch => f.write_str("NoMatch"),
            Self::Ambiguous => f.write_str("Ambiguous"),
        }
    }
}

/// Matches a window title with the keys of the applications playing sound.
///
/// The whole title and its last part after any of [`SEPARATORS`] are compared with each key.
/// Exactly one key equal is the match; more than one is ambiguous. With none equal, a key
/// that appears as a run of the title's words (an application named inside the title, such
/// as a browser tab about it) makes it ambiguous rather than no match, so the person is asked.
#[must_use]
pub fn match_window<'a>(title: &str, keys: impl IntoIterator<Item = &'a str>) -> WindowMatch {
    let parts = title_parts(title);
    let words: Vec<String> = title
        .split(|c: char| !c.is_alphanumeric())
        .filter(|word| !word.is_empty())
        .map(|word| word.to_lowercase())
        .collect();
    let mut exact = BTreeSet::new();
    let mut inside = false;
    for key in keys {
        if parts.contains(key) {
            exact.insert(key);
        } else if named_inside(&words, key) {
            inside = true;
        }
    }
    let mut found = exact.into_iter();
    match (found.next(), found.next()) {
        (Some(key), None) => WindowMatch::App(key.to_owned()),
        (Some(_), Some(_)) => WindowMatch::Ambiguous,
        (None, _) if inside => WindowMatch::Ambiguous,
        (None, _) => WindowMatch::NoMatch,
    }
}

/// The keys a title can match by: the whole title's, and its last segment's after each of
/// [`SEPARATORS`].
fn title_parts(title: &str) -> BTreeSet<String> {
    let mut parts: BTreeSet<String> = BTreeSet::new();
    parts.extend(app_key(title));
    for separator in SEPARATORS {
        if let Some((_, last)) = title.rsplit_once(separator) {
            parts.extend(app_key(last));
        }
    }
    parts
}

/// Whether `title` names, by its whole or its last segment, a known application ([`ALIASES`])
/// other than `key`: such a window is that application's, playing or not, and the lone
/// application playing is not taken for it.
fn names_another_known_app(title: &str, key: &str) -> bool {
    title_parts(title)
        .iter()
        .any(|part| part != key && ALIASES.iter().any(|(_, known)| known == part))
}

/// Whether `key` is the fold of a run of consecutive `words`.
fn named_inside(words: &[String], key: &str) -> bool {
    (0..words.len()).any(|start| {
        let mut run = String::new();
        words[start..].iter().any(|word| {
            run.push_str(word);
            run == key
                || ALIASES
                    .iter()
                    .any(|(alias, to)| *to == key && run == *alias)
        })
    })
}

/// What a selector decided for one owner request, kept across the engines that request runs
/// on (#2557 review B1): an engine restarted after an SDK reconnect goes on with the same
/// application, and never decides afresh what the person was already shown. `Debug` never
/// shows the application.
#[derive(Clone, Default, PartialEq, Eq)]
pub struct Decision {
    /// The key a window matched, the lone application taken, or the application chosen,
    /// with the label it was last shown by.
    locked: Option<(String, String)>,
    /// The person was asked (a state listed more than one application, or the title could
    /// be more than one's): no application is taken for them from then on.
    asked: bool,
}

impl fmt::Debug for Decision {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Decision")
            .field("locked", &self.locked.is_some())
            .field("asked", &self.asked)
            .finish()
    }
}

/// A [`Decision`] shared between the owner's share and the engines of one request: the
/// share makes a new one for each new request, and every engine of it reads it at its start
/// and writes it as it decides.
pub type KeptDecision = Arc<Mutex<Decision>>;

/// The share's target over the life of one request: what was asked, and the application a
/// window matched (or the lone one taken), kept once it has.
pub struct Selector {
    target: Target,
    /// The key a window matched, the lone application taken, or the key of the application
    /// chosen, with the label it was last shown by.
    locked: Option<(String, String)>,
    /// The person was asked: no lone application is taken any more.
    asked: bool,
    /// The key of the owner's own application name: never listed or captured.
    own: Option<String>,
    /// Where the decision is kept for the request's next engine, if anywhere.
    kept: Option<KeptDecision>,
}

impl fmt::Debug for Selector {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Selector")
            .field("target", &self.target)
            .field("locked", &self.locked.is_some())
            .field("asked", &self.asked)
            .finish()
    }
}

impl Selector {
    /// A selector for `target`, leaving out the application named `own_name` (the owner's).
    #[must_use]
    pub fn new(target: Target, own_name: &str) -> Self {
        let locked = match &target {
            Target::App(name) => app_key(name).map(|key| (key, name.clone())),
            Target::System | Target::Window(_) | Target::Nothing => None,
        };
        Self {
            target,
            locked,
            asked: false,
            own: app_key(own_name),
            kept: None,
        }
    }

    /// A selector for `target` that goes on from what `kept` holds (an engine of the same
    /// request before this one), and keeps what it decides there.
    #[must_use]
    pub fn kept(target: Target, own_name: &str, kept: KeptDecision) -> Self {
        let mut selector = Self::new(target, own_name);
        let held = kept
            .lock()
            .map_or_else(|e| e.into_inner().clone(), |d| d.clone());
        if selector.locked.is_none() {
            selector.locked = held.locked;
        }
        selector.asked = held.asked;
        selector.kept = Some(kept);
        selector
    }

    /// The owner's application name changed: it is left out from now on.
    pub fn rename(&mut self, own_name: &str) {
        self.own = app_key(own_name);
    }

    /// Which of the `eligible` streams to capture, and what the state says of it.
    pub fn select<'a>(
        &mut self,
        eligible: impl IntoIterator<Item = (u64, &'a StreamFacts)>,
    ) -> (BTreeSet<u64>, Selection) {
        self.select_settling(eligible, &BTreeSet::new())
    }

    /// [`Selector::select`], with the serials of the streams still waiting for their
    /// application pid (`APP_PID_GRACE`): such a stream may yet turn out to be Conch's own,
    /// so while an application has only those, no lone application is taken.
    pub fn select_settling<'a>(
        &mut self,
        eligible: impl IntoIterator<Item = (u64, &'a StreamFacts)>,
        waiting: &BTreeSet<u64>,
    ) -> (BTreeSet<u64>, Selection) {
        let (serials, selection) = self.decide(eligible, waiting);
        // Shown more than one application, or a title that could be more than one's, the
        // person was asked: nothing is taken for them later (#2557 review B2).
        if self.locked.is_none()
            && (selection.kind == SelectionKind::Ambiguous
                || (selection.kind == SelectionKind::NoMatch && selection.apps.len() >= 2))
        {
            self.asked = true;
        }
        if let Some(kept) = &self.kept {
            let now = Decision {
                locked: self.locked.clone(),
                asked: self.asked,
            };
            let mut held = kept
                .lock()
                .unwrap_or_else(std::sync::PoisonError::into_inner);
            if *held != now {
                *held = now;
            }
        }
        (serials, selection)
    }

    fn decide<'a>(
        &mut self,
        eligible: impl IntoIterator<Item = (u64, &'a StreamFacts)>,
        waiting: &BTreeSet<u64>,
    ) -> (BTreeSet<u64>, Selection) {
        // Each application playing, by key: its label (the first seen) and its serials.
        let mut playing: BTreeMap<String, (String, Vec<u64>)> = BTreeMap::new();
        // The applications with a stream that is not waiting for its pid.
        let mut settled: BTreeSet<String> = BTreeSet::new();
        let mut every = BTreeSet::new();
        for (serial, stream) in eligible {
            let identity = app_label(stream).and_then(|label| Some((app_key(&label)?, label)));
            if let Some((key, _)) = &identity
                && self.own.as_ref() == Some(key)
            {
                continue;
            }
            every.insert(serial);
            if let Some((key, label)) = identity {
                if !waiting.contains(&serial) {
                    settled.insert(key.clone());
                }
                playing
                    .entry(key)
                    .or_insert_with(|| (label, Vec::new()))
                    .1
                    .push(serial);
            }
        }
        let mut apps: Vec<String> = playing.values().map(|(label, _)| label.clone()).collect();
        apps.sort();
        apps.dedup();
        apps.truncate(VOICE_CONTROL_MAX_SHARE_AUDIO_APPS);
        if let (Target::Window(title), None) = (&self.target, &self.locked) {
            match match_window(title, playing.keys().map(String::as_str)) {
                WindowMatch::App(key) => {
                    let label = playing.get(&key).map(|(label, _)| label.clone());
                    self.locked = Some((key.clone(), label.unwrap_or(key)));
                }
                WindowMatch::Ambiguous => return nothing(SelectionKind::Ambiguous, apps),
                // No match: the lone application below, if there is one.
                WindowMatch::NoMatch => {}
            }
        }
        if matches!(self.target, Target::Window(_) | Target::Nothing) && self.locked.is_none() {
            // Asked once, the person decides; and an application whose streams all still
            // wait for their pid is not yet known not to be Conch's: nothing is taken then.
            if self.asked || playing.keys().any(|key| !settled.contains(key)) {
                return nothing(SelectionKind::NoMatch, apps);
            }
            // The window named no application (or the pick gave no title): the one
            // application playing is the share's, and is kept as a match is (#2557, Nick
            // 2026-12-06). With none, or more than one, nothing is captured and the person
            // chooses; the first application to play alone later is taken then.
            // A title that names another known application (one not playing yet) is that
            // application's window: the lone one is not taken for it.
            let mut only = playing.iter();
            match (only.next(), only.next(), &self.target) {
                (Some((key, _)), None, Target::Window(title))
                    if names_another_known_app(title, key) =>
                {
                    return nothing(SelectionKind::NoMatch, apps);
                }
                (Some((key, (label, _))), None, _) => {
                    self.locked = Some((key.clone(), label.clone()));
                }
                _ => return nothing(SelectionKind::NoMatch, apps),
            }
        }
        match (&self.target, &self.locked) {
            (Target::System, _) => (
                every,
                Selection {
                    kind: SelectionKind::System,
                    app: None,
                    apps,
                },
            ),
            (Target::Window(_) | Target::App(_) | Target::Nothing, Some((key, shown)))
                if self.own.as_ref() != Some(key) =>
            {
                let (label, serials) = match playing.get(key) {
                    Some((label, serials)) => (label.clone(), serials.iter().copied().collect()),
                    // Not playing now: nothing is captured, and the application is still
                    // the one the share carries when it plays again.
                    None => (shown.clone(), BTreeSet::new()),
                };
                if let Some((_, shown)) = &mut self.locked {
                    shown.clone_from(&label);
                }
                (
                    serials,
                    Selection {
                        kind: SelectionKind::App,
                        app: Some(label),
                        apps,
                    },
                )
            }
            _ => nothing(SelectionKind::NoMatch, apps),
        }
    }
}

fn nothing(kind: SelectionKind, apps: Vec<String>) -> (BTreeSet<u64>, Selection) {
    (
        BTreeSet::new(),
        Selection {
            kind,
            app: None,
            apps,
        },
    )
}

#[cfg(test)]
mod tests {
    use super::*;

    fn named(name: &str, pid: u32) -> StreamFacts {
        StreamFacts {
            serial: None,
            sec_pid: Some(pid),
            application_process_id: Some(pid),
            application_name: Some(name.to_owned()),
            application_binary: None,
            media_name: Some("Playback".to_owned()),
        }
    }

    fn binary(binary: &str, pid: u32) -> StreamFacts {
        StreamFacts {
            application_name: None,
            application_binary: Some(binary.to_owned()),
            ..named("", pid)
        }
    }

    fn keys(labels: &[&str]) -> Vec<String> {
        labels.iter().filter_map(|label| app_key(label)).collect()
    }

    fn matched(title: &str, labels: &[&str]) -> WindowMatch {
        let keys = keys(labels);
        match_window(title, keys.iter().map(String::as_str))
    }

    #[test]
    fn firefox_window_titles_match_firefox() {
        let playing = ["Firefox", "Jellyfin Media Player", "mpv"];
        for title in [
            "Big Buck Bunny — Mozilla Firefox",
            "Big Buck Bunny - Mozilla Firefox",
            "YouTube – Mozilla Firefox",
            "Private tab — Mozilla Firefox Private Browsing",
            "Mozilla Firefox",
            "Firefox",
        ] {
            assert_eq!(
                matched(title, &playing),
                WindowMatch::App("firefox".into()),
                "{title}"
            );
        }
        // PipeWire names Firefox's streams by its binary when it has no application name.
        assert_eq!(
            matched("Episode 3 — Mozilla Firefox", &["firefox-bin", "mpv"]),
            WindowMatch::App("firefox".into())
        );
    }

    #[test]
    fn jellyfin_media_player_matches_its_window_and_its_aliases() {
        for (title, playing) in [
            ("Jellyfin Media Player", "Jellyfin Media Player"),
            ("Jellyfin Media Player", "jellyfinmediaplayer"),
            ("Jellyfin Desktop", "Jellyfin Media Player"),
            (
                "Jellyfin Media Player",
                "com.github.iwalton3.jellyfin-media-player",
            ),
        ] {
            assert_eq!(
                matched(title, &[playing, "Firefox"]),
                WindowMatch::App("jellyfinmediaplayer".into()),
                "{title} with {playing}"
            );
        }
    }

    #[test]
    fn a_title_naming_no_playing_application_is_no_match() {
        for title in [
            "Notes",
            "",
            "   ",
            "Terminal — bash",
            "Document - LibreOffice",
        ] {
            assert_eq!(
                matched(title, &["Firefox", "mpv"]),
                WindowMatch::NoMatch,
                "{title}"
            );
        }
        assert_eq!(
            matched("Big Buck Bunny — Mozilla Firefox", &[]),
            WindowMatch::NoMatch
        );
        // A window of an application that plays nothing never takes another's sound.
        assert_eq!(
            matched("Inbox — Thunderbird", &["Firefox"]),
            WindowMatch::NoMatch
        );
    }

    #[test]
    fn an_application_named_only_inside_a_title_is_ambiguous_never_captured() {
        // A notes window about mpv while mpv plays: the person is asked.
        assert_eq!(
            matched("mpv tips", &["mpv", "Firefox"]),
            WindowMatch::Ambiguous
        );
        // But the exact suffix decides when there is one.
        assert_eq!(
            matched("Spotify review — Mozilla Firefox", &["Spotify", "Firefox"]),
            WindowMatch::App("firefox".into())
        );
    }

    #[test]
    fn two_applications_both_matching_are_ambiguous() {
        // The whole title is one application's name and its last part another's.
        assert_eq!(
            matched("mpv - Firefox", &["mpv - Firefox", "Firefox"]),
            WindowMatch::Ambiguous
        );
    }

    #[test]
    fn labels_are_bounded_printable_and_never_paths() {
        assert_eq!(app_label(&named("Firefox", 10)).as_deref(), Some("Firefox"));
        assert_eq!(
            app_label(&named(" Fire\u{202e}fox\u{7} ", 10)).as_deref(),
            Some("Firefox")
        );
        assert_eq!(app_label(&binary("mpv", 10)).as_deref(), Some("mpv"));
        assert_eq!(app_label(&named("/usr/bin/mpv", 10)), None);
        assert_eq!(app_label(&named("---", 10)), None);
        assert_eq!(app_label(&named("", 10)), None);
        let long = "é".repeat(VOICE_CONTROL_MAX_SHARE_AUDIO_APP_BYTES);
        let label = app_label(&named(&long, 10)).unwrap();
        assert!(label.len() <= VOICE_CONTROL_MAX_SHARE_AUDIO_APP_BYTES);
        assert_eq!(label.len(), VOICE_CONTROL_MAX_SHARE_AUDIO_APP_BYTES);
        // The name wins over the binary.
        let both = StreamFacts {
            application_binary: Some("firefox-bin".into()),
            ..named("Firefox", 10)
        };
        assert_eq!(app_label(&both).as_deref(), Some("Firefox"));
    }

    fn streams() -> Vec<(u64, StreamFacts)> {
        vec![
            (1, named("Firefox", 100)),
            (2, named("Firefox", 100)),
            (3, named("Jellyfin Media Player", 200)),
            (4, named("mpv", 300)),
            (
                5,
                StreamFacts {
                    application_name: None,
                    ..named("", 400)
                },
            ),
        ]
    }

    fn select(selector: &mut Selector, streams: &[(u64, StreamFacts)]) -> (Vec<u64>, Selection) {
        let (serials, selection) = selector.select(streams.iter().map(|(s, f)| (*s, f)));
        (serials.into_iter().collect(), selection)
    }

    #[test]
    fn a_matched_window_captures_only_that_applications_streams() {
        let mut selector = Selector::new(
            Target::Window("Big Buck Bunny — Mozilla Firefox".into()),
            "Conch",
        );
        let (serials, selection) = select(&mut selector, &streams());
        assert_eq!(serials, [1, 2]);
        assert_eq!(selection.kind, SelectionKind::App);
        assert_eq!(selection.app.as_deref(), Some("Firefox"));
        assert_eq!(selection.apps, ["Firefox", "Jellyfin Media Player", "mpv"]);
    }

    #[test]
    fn a_new_stream_of_the_matched_application_is_followed() {
        let mut selector = Selector::new(Target::Window("Video — Mozilla Firefox".into()), "Conch");
        let mut now = streams();
        assert_eq!(select(&mut selector, &now).0, [1, 2]);
        now.push((9, named("Firefox", 101)));
        now.retain(|(serial, _)| *serial != 1);
        assert_eq!(select(&mut selector, &now).0, [2, 9]);
        // Another process naming itself by an alias is the same application.
        now.push((10, named("Mozilla Firefox", 500)));
        assert_eq!(select(&mut selector, &now).0, [2, 9, 10]);
        // And when it plays nothing, nothing is captured, and it is still the one.
        let (serials, selection) = select(&mut selector, &[(4, named("mpv", 300))]);
        assert!(serials.is_empty());
        assert_eq!(selection.kind, SelectionKind::App);
        assert_eq!(selection.app.as_deref(), Some("Firefox"));
        assert_eq!(
            select(&mut selector, &[(11, named("Firefox", 102))]).0,
            [11]
        );
    }

    #[test]
    fn a_window_that_matches_later_is_captured_from_then_on() {
        let mut selector = Selector::new(Target::Window("Video — Mozilla Firefox".into()), "Conch");
        let (serials, selection) = select(&mut selector, &[(4, named("mpv", 300))]);
        assert!(serials.is_empty());
        assert_eq!(selection.kind, SelectionKind::NoMatch);
        assert_eq!(selection.apps, ["mpv"]);
        assert_eq!(select(&mut selector, &streams()).0, [1, 2]);
    }

    #[test]
    fn the_lone_application_playing_is_taken_when_the_window_names_none() {
        // The Wayland pick gives no title (Nothing), or a title that names no application.
        for target in [Target::Nothing, Target::Window("Notes".into())] {
            let mut selector = Selector::new(target.clone(), "Conch");
            let (serials, selection) = select(&mut selector, &[(4, named("mpv", 300))]);
            assert_eq!(serials, [4], "{target:?}");
            assert_eq!(selection.kind, SelectionKind::App, "{target:?}");
            assert_eq!(selection.app.as_deref(), Some("mpv"));
        }
    }

    #[test]
    fn a_second_application_later_neither_takes_over_nor_widens_the_lone_one() {
        let mut selector = Selector::new(Target::Nothing, "Conch");
        assert_eq!(select(&mut selector, &[(4, named("mpv", 300))]).0, [4]);
        let (serials, selection) = select(&mut selector, &streams());
        assert_eq!(serials, [4]);
        assert_eq!(selection.kind, SelectionKind::App);
        assert_eq!(selection.app.as_deref(), Some("mpv"));
        // It stops: nothing, and still mpv; another alone is not taken.
        let (serials, selection) = select(&mut selector, &[(1, named("Firefox", 100))]);
        assert!(serials.is_empty());
        assert_eq!(selection.app.as_deref(), Some("mpv"));
    }

    #[test]
    fn with_none_playing_the_first_to_play_alone_is_taken_and_two_at_once_ask_for_good() {
        let mut selector = Selector::new(Target::Nothing, "Conch");
        let (serials, selection) = select(&mut selector, &[]);
        assert!(serials.is_empty());
        assert_eq!(selection.kind, SelectionKind::NoMatch);
        assert!(selection.apps.is_empty());
        assert_eq!(
            select(&mut selector, &[(3, named("Jellyfin Media Player", 200))]).0,
            [3]
        );
        let mut selector = Selector::new(Target::Nothing, "Conch");
        let (serials, selection) = select(&mut selector, &streams());
        assert!(serials.is_empty());
        assert_eq!(selection.kind, SelectionKind::NoMatch);
        // The person was shown two: one left alone later is not taken for them (#2557
        // review B2).
        let (serials, selection) = select(&mut selector, &[(4, named("mpv", 300))]);
        assert!(serials.is_empty());
        assert_eq!(selection.kind, SelectionKind::NoMatch);
        // An ambiguous title asks too.
        let mut selector = Selector::new(Target::Window("mpv tips".into()), "Conch");
        select(&mut selector, &[(4, named("mpv", 300))]);
        let (serials, _) = select(&mut selector, &[(3, named("Jellyfin Media Player", 200))]);
        assert!(serials.is_empty());
    }

    #[test]
    fn an_application_still_waiting_for_its_pid_holds_the_lone_decision_back() {
        let mut selector = Selector::new(Target::Nothing, "Conch");
        let young = StreamFacts {
            application_process_id: None,
            ..named("Chromium", 900)
        };
        let waiting = BTreeSet::from([8]);
        let streams = [(4, named("mpv", 300)), (8, young.clone())];
        let (serials, selection) =
            selector.select_settling(streams.iter().map(|(s, f)| (*s, f)), &waiting);
        assert!(serials.is_empty());
        assert_eq!(selection.kind, SelectionKind::NoMatch);
        // Alone and waiting: not taken either.
        let mut selector = Selector::new(Target::Nothing, "Conch");
        let alone = [(8, young)];
        let (serials, _) = selector.select_settling(alone.iter().map(|(s, f)| (*s, f)), &waiting);
        assert!(serials.is_empty());
        // Its wait over (or it turned out to be Conch's and left), the lone one is taken.
        assert_eq!(
            selector
                .select_settling(alone.iter().map(|(s, f)| (*s, f)), &BTreeSet::new())
                .0,
            BTreeSet::from([8])
        );
    }

    #[test]
    fn a_kept_decision_outlives_the_selector_and_says_nothing_of_the_application() {
        let kept = KeptDecision::default();
        let mut first = Selector::kept(Target::Nothing, "Conch", Arc::clone(&kept));
        assert_eq!(
            select(&mut first, &[(4, named("Secret Player", 300))]).0,
            [4]
        );
        drop(first);
        // A new engine of the same request: still that application, though another plays alone.
        let mut again = Selector::kept(Target::Nothing, "Conch", Arc::clone(&kept));
        let (serials, selection) = select(&mut again, &[(1, named("Firefox", 100))]);
        assert!(serials.is_empty());
        assert_eq!(selection.app.as_deref(), Some("Secret Player"));
        let shown = format!("{:?} {again:?}", kept.lock().unwrap());
        assert!(
            !shown.contains("Secret") && !shown.contains("secret"),
            "{shown}"
        );
        // Asked is kept too.
        let asked = KeptDecision::default();
        let mut first = Selector::kept(Target::Nothing, "Conch", Arc::clone(&asked));
        select(&mut first, &streams());
        let mut again = Selector::kept(Target::Nothing, "Conch", asked);
        assert!(select(&mut again, &[(4, named("mpv", 300))]).0.is_empty());
    }

    /// Which titles keep the lone application from being taken (#2557 review P4): a title
    /// that names another known application, as its whole or its last part, holds it back;
    /// any other title, an unknown application's included, lets the lone one be taken. And
    /// Conch's own name, however it is written, is never taken.
    #[test]
    fn which_titles_hold_the_lone_application_back() {
        for (title, held) in [
            ("general — Discord", false),
            ("Inbox - Mozilla Thunderbird", false),
            ("Zoom Meeting", false),
            ("report.odt — LibreOffice Writer", false),
            ("Video — Mozilla Firefox", true),
            ("Firefox", true),
            ("YouTube - Chromium", true),
            ("Now playing | Spotify", true),
            ("Spotify lyrics – Notes", false),
            ("notes about mpv.txt - gedit", true),
        ] {
            let mut selector = Selector::new(Target::Window(title.into()), "Conch");
            let (serials, selection) = select(&mut selector, &[(4, named("mpv", 300))]);
            assert_eq!(serials.is_empty(), held, "{title}");
            assert_ne!(selection.kind, SelectionKind::System, "{title}");
        }
        for name in ["Conch", "conch", "CONCH", "Conch ", "Con ch", "C-o-n-c-h"] {
            let mut selector = Selector::new(Target::Nothing, "Conch");
            let (serials, selection) = select(&mut selector, &[(9, named(name, 600))]);
            assert!(serials.is_empty(), "{name}");
            assert_eq!(selection.kind, SelectionKind::NoMatch, "{name}");
        }
    }

    #[test]
    fn the_lone_rule_never_takes_conch_or_an_unnamed_stream_and_keeps_ambiguous() {
        // Conch's own stream is no candidate: alone it is nothing, beside one other it leaves
        // that one alone.
        let conch = (20, named("Conch", 600));
        let mut selector = Selector::new(Target::Nothing, "Conch");
        let (serials, selection) = select(&mut selector, std::slice::from_ref(&conch));
        assert!(serials.is_empty());
        assert_eq!(selection.kind, SelectionKind::NoMatch);
        assert_eq!(
            select(&mut selector, &[conch.clone(), (4, named("mpv", 300))]).0,
            [4]
        );
        // A stream with no name is never an application's.
        let unnamed = StreamFacts {
            application_name: None,
            ..named("", 700)
        };
        let mut selector = Selector::new(Target::Nothing, "Conch");
        assert!(select(&mut selector, &[(30, unnamed)]).0.is_empty());
        // A title naming the one playing application among its words stays ambiguous.
        let mut selector = Selector::new(Target::Window("mpv tips".into()), "Conch");
        let (serials, selection) = select(&mut selector, &[(4, named("mpv", 300))]);
        assert!(serials.is_empty());
        assert_eq!(selection.kind, SelectionKind::Ambiguous);
        // A title naming another known application is that one's window, playing or not.
        let mut selector = Selector::new(Target::Window("Video — Mozilla Firefox".into()), "Conch");
        let (serials, selection) = select(&mut selector, &[(4, named("mpv", 300))]);
        assert!(serials.is_empty());
        assert_eq!(selection.kind, SelectionKind::NoMatch);
    }

    #[test]
    fn no_match_and_ambiguous_capture_nothing_and_list_the_applications() {
        for (title, kind) in [
            ("Notes", SelectionKind::NoMatch),
            ("mpv tips", SelectionKind::Ambiguous),
        ] {
            let mut selector = Selector::new(Target::Window(title.into()), "Conch");
            let (serials, selection) = select(&mut selector, &streams());
            assert!(serials.is_empty(), "{title}");
            assert_eq!(selection.kind, kind, "{title}");
            assert_eq!(selection.app, None);
            assert_eq!(selection.apps, ["Firefox", "Jellyfin Media Player", "mpv"]);
        }
        let mut selector = Selector::new(Target::Nothing, "Conch");
        let (serials, selection) = select(&mut selector, &streams());
        assert!(serials.is_empty());
        assert_eq!(selection.kind, SelectionKind::NoMatch);
    }

    #[test]
    fn a_chosen_application_is_captured_by_its_name_or_an_alias() {
        for name in [
            "Jellyfin Media Player",
            "jellyfinmediaplayer",
            "JELLYFIN MEDIA PLAYER",
        ] {
            let mut selector = Selector::new(Target::App(name.into()), "Conch");
            let (serials, selection) = select(&mut selector, &streams());
            assert_eq!(serials, [3], "{name}");
            assert_eq!(selection.app.as_deref(), Some("Jellyfin Media Player"));
        }
        let mut selector = Selector::new(Target::App("Spotify".into()), "Conch");
        let (serials, selection) = select(&mut selector, &streams());
        assert!(serials.is_empty());
        assert_eq!(selection.kind, SelectionKind::App);
        assert_eq!(selection.app.as_deref(), Some("Spotify"));
    }

    #[test]
    fn everything_but_the_call_only_for_the_system_target() {
        let mut selector = Selector::new(Target::System, "Conch");
        let (serials, selection) = select(&mut selector, &streams());
        assert_eq!(serials, [1, 2, 3, 4, 5]);
        assert_eq!(selection.kind, SelectionKind::System);
        for target in [
            Target::Window("Notes".into()),
            Target::Nothing,
            Target::App("Notes".into()),
        ] {
            let mut selector = Selector::new(target.clone(), "Conch");
            assert!(select(&mut selector, &streams()).0.is_empty(), "{target:?}");
        }
    }

    /// #3184: the default share is the whole set of eligible applications, taken as they
    /// come; once narrowed to one application, no other joins, whenever it starts.
    #[test]
    fn the_default_takes_every_app_as_it_starts_and_a_narrowed_share_takes_one() {
        let mut system = Selector::new(Target::System, "Conch");
        let mut narrowed = Selector::new(Target::App("Firefox".into()), "Conch");
        let mut now: Vec<(u64, StreamFacts)> = vec![(1, named("Firefox", 100))];
        assert_eq!(select(&mut system, &now).0, [1]);
        assert_eq!(select(&mut narrowed, &now).0, [1]);
        // A late application, and a replaced stream of the first.
        now.push((2, named("mpv", 200)));
        now.push((3, named("Firefox", 100)));
        now.remove(0);
        let (serials, selection) = select(&mut system, &now);
        assert_eq!(serials, [2, 3]);
        assert_eq!(selection.kind, SelectionKind::System);
        let (serials, selection) = select(&mut narrowed, &now);
        assert_eq!(serials, [3]);
        assert_eq!(selection.app.as_deref(), Some("Firefox"));
        assert_eq!(selection.apps, ["Firefox", "mpv"]);
    }

    #[test]
    fn conch_is_never_listed_matched_or_chosen() {
        let mut now = streams();
        now.push((20, named("Conch", 600)));
        for target in [
            Target::Window("Conch".into()),
            Target::Window("general — Conch".into()),
            Target::App("Conch".into()),
            Target::App("conch".into()),
        ] {
            let mut selector = Selector::new(target.clone(), "Conch");
            let (serials, selection) = select(&mut selector, &now);
            assert!(serials.is_empty(), "{target:?}");
            assert_ne!(selection.kind, SelectionKind::App, "{target:?}");
            assert!(!selection.apps.iter().any(|app| app == "Conch"));
        }
        let mut selector = Selector::new(Target::System, "Conch");
        assert!(!select(&mut selector, &now).0.contains(&20));
        // A rename of the owner's application is left out from then on.
        let mut selector = Selector::new(Target::System, "Conch");
        selector.rename("Firefox");
        assert_eq!(select(&mut selector, &now).0, [3, 4, 5, 20]);
    }

    #[test]
    fn the_list_is_bounded() {
        let many: Vec<(u64, StreamFacts)> = (0..40u64)
            .map(|i| {
                (
                    i,
                    named(&format!("app {i:02}"), 1000 + u32::try_from(i).unwrap()),
                )
            })
            .collect();
        let mut selector = Selector::new(Target::Nothing, "Conch");
        let (_, selection) = select(&mut selector, &many);
        assert_eq!(selection.apps.len(), VOICE_CONTROL_MAX_SHARE_AUDIO_APPS);
    }

    #[test]
    fn debug_shows_no_title_or_name() {
        let target = Target::Window("Secret Bank — Mozilla Firefox".into());
        let shown = format!("{target:?} {:?}", Target::App("Secret App".into()));
        assert!(!shown.contains("Secret"), "{shown}");
        let mut selector = Selector::new(target, "Conch");
        let (_, selection) = select(&mut selector, &[(1, named("Secret App", 5))]);
        let shown = format!("{selection:?} {selector:?}");
        assert!(!shown.contains("Secret"), "{shown}");
        let matched = match_window("Plans — Secret App", ["secretapp"]);
        assert_eq!(matched, WindowMatch::App("secretapp".into()));
        let shown = format!("{matched:?}");
        assert!(!shown.contains("secret"), "{shown}");
    }
}
