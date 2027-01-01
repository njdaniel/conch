//! The session loop: what `conch-voice join` does from start to exit.
//!
//! One loop owns every decision. It asks `conchd` for a session before each connection
//! attempt, joins the room, publishes and mutes the microphone track, feeds the
//! push-to-talk machine everything that happens, carries out what the machine says, and
//! follows the connection policy on every refusal and disconnect
//! (`docs/design/conch-voice.md` §3, §5 and §6). It is written against the traits in
//! `sdk.rs`, so all of it is tested with a fake SDK.
//!
//! What it keeps, in the order the code keeps it:
//!
//! - **Every connection attempt begins with a session from `conchd`.** There is no other
//!   source of a join token, and the token is used once, for the join it was issued for.
//! - **Publish, then mute; and "connected" begins after the mute.** The SDK enables a track
//!   whenever it publishes it, whatever its mute state (§13 row 12). So the track is muted
//!   with the statement after the publish, and the push-to-talk machine is told the
//!   connection exists only once that is done: a press that lands between the two is
//!   answered "not connected" and opens nothing.
//! - **A republish is muted and disabled before anything else.** After its own full
//!   reconnect the SDK publishes the track again. The event is handled before any other,
//!   and the SDK reports that it reconnected only after it.
//!   Should a republish ever come outside a reconnect, a press in progress is ended.
//! - **The permission to publish the microphone can go while the connection stays**
//!   ([`SdkEvent::PermissionChanged`], issue #3391). The gate is forced shut and the track
//!   muted at once, as for any reason ([`PttInput::PublishGrant`]), and the audio source is
//!   let go of. The server has closed the track and the SDK does not say so, so that
//!   publication is never sent on again: it is unpublished, and if the permission comes back
//!   the microphone is published anew and muted. Only then does the reason end, and like
//!   every reason it opens nothing by ending. If the publish fails the session listens only,
//!   until the permission changes again, a reconnect, or the next session.
//! - **A connection that no press made waits for `conchd`'s word** (issue #3894,
//!   `standing.rs`). After the SDK's full reconnect ([`SdkEvent::Restarted`]), and after a
//!   session that was asked for again, the client goes on being not connected, with the gate
//!   shut, until `conchd` has said that this is still the person's device in voice, or has not
//!   answered in 3 s. If they have joined on another device since, the client stops. Put out
//!   by LiveKit for another connection of the same person, it asks first, and comes back only
//!   on a yes.
//! - **`Reconnecting` is not connected.** The gate is forced shut from that moment until
//!   `Reconnected`. If that has not come within the grace period (20 s) the loop closes the
//!   connection itself and goes back to `conchd`.
//! - **A press opens at once and reports `started` in parallel; a release mutes before it
//!   reports `stopped`** (issue #970; §6, "Client side"). A press unmutes the track and
//!   opens the gate in the same step that queues `started`, and never waits for `conchd`:
//!   speech is not held back by a round trip. The poller may see the unmuted track before
//!   the report and record one `voice_transmit_unreported` row, which it closes
//!   `reason=reported` when the report arrives; that is accepted.
//!   - The answer to `started` is still watched, for at most [`REPORT_WAIT`]: a 409
//!     `voice_no_session` or a 401 drops the connection, which ends the press and mutes the
//!     track, and the policy decides what follows. Audio never depends on `conchd` being
//!     reachable.
//!   - A release mutes when the gate says it has shut, release tail included, and only then
//!     does the machine produce `stopped`.
//!   - A forced shut mutes at once, without waiting for the gate; a frame the gate let
//!     through just before it is handed over before the mute or not at all
//!     (`transmit::TrackLock`).
//!
//!   So the track is unmuted for the whole of a transmission's audio and for nothing else.
//! - **What ends a transmission does not wait for this loop** (issue #3750). A step can take
//!   long, and a release, a mute, a deafen, a change of talk mode, a leave, the permission
//!   taken back or the connection lost would wait behind it. The transmit task therefore
//!   learns of each as it arrives (`stops.rs`) and stops the frames itself: after the release
//!   tail, or at once where there is none. This loop still carries each out, in the order it
//!   was sent, and only then is the track muted, the status changed and `stopped` reported, so
//!   the order above holds. While the loop is busy the track can be unmuted with nothing sent
//!   on it. What opens the gate does wait for this loop, and a press that was released before
//!   the loop got to it sends nothing.
//! - **A sound device is opened on this loop**, which waits for it. With PipeWire a switch
//!   took 0.2 ms, and up to 12 ms with its server gone or just back. On Windows each open
//!   waits up to 250 ms for the device's first answer (`audio_windows.rs`). A device is closed
//!   on the task that reads or plays it, never here.
//! - **No other wait for a report.** Reports are queued, in the order the machine produced
//!   them, for the task in `reports.rs`; nothing but a press's wait for its `started` is
//!   held up by one.
//! - **The machine fails closed, and so does the exit.** The machine gets a tick at its
//!   deadline. Leaving, for whatever reason, shuts the gate first, waits a bounded time for
//!   the gate to say so, and sends a final `stopped` if a press was open either way. A
//!   connection attempt that is under way is given a short time to finish, so that the
//!   room it joins is left and its track is not abandoned unmuted.
//! - **Nothing here waits for whoever reads the output.** A status line is handed to a
//!   queue with a writer thread of its own (`lines.rs`) and this loop goes on: a reader
//!   that stops reading loses lines, and the release of the key, `quit` and the exit are
//!   acted on as ever. Only the very end waits for the last lines, up to a limit.
//! - **The SDK is waited for only so long.** A join or a publish that never answers leaves
//!   the client not connected, which is safe, and would leave it so for ever: each has a
//!   limit, past which the attempt has failed and the policy decides what follows.
//! - **An error's text is scrubbed where it is put into a status line.** `conchd`'s words,
//!   or a proxy's, are shown as the `detail` of a refused session or a failed report.
//! - **A switch of device falls back to nothing** (`docs/design/tui-voice.md` §20.5,
//!   [`Input::SwitchDevices`]). A microphone switched during a transmission ends it at once,
//!   by the path every reason takes (the machine is told there is no microphone, the gate is
//!   forced shut and the track muted at once), so no frame of either microphone follows the
//!   switch, and a fresh press, or in open mode quiet and a fresh onset, is needed after it.
//!   The old stream is closed before the new one is handed over, and the new one counts as
//!   a microphone only once it has given a frame, so that one that is not there is
//!   unavailable from the switch on. Speakers are replaced in the mix and the gate is not
//!   touched. A device that cannot be opened, or is not there, is unavailable until it is:
//!   nothing else is opened, captured or played in its place. Only exactly `default` is
//!   PipeWire's default; a name `dmn-audio` would read as another (white space around it,
//!   or nothing but white space, which it takes for the default) opens nothing at all
//!   (`switched_name`). Neither an opener's error nor a name is logged.
//! - **A change of talk mode shuts the gate at once** (§20.6): the machine is told the mode
//!   ([`PttInput::TalkMode`]), cuts what was being sent with no release tail, and the track
//!   is muted at once (`mute_track`), as for a reason.
//!
//! The same loop runs a managed helper (`managed.rs`, [`serve`]). It is then given an
//! [`Owner`] to tell, and its owner's commands as inputs: once each step of the loop has
//! been applied in full the owner is sent a snapshot if anything it shows changed; a
//! command's ack follows the snapshot its effect changed; and leaving, the owner going and
//! a signal all shut the gate at once, with no release tail, before anything is said. In
//! `conch.voice_control.v2` the owner's `set_devices` is the switch above and its
//! `set_talk_mode` the change of mode, and a snapshot says `playback` and `talk_mode` too.
//! In `conch.voice_control.v3` the owner's `set_share_audio` and `set_share_audio_mute` are
//! the share's sound (`share_audio.rs`): a second track of this participant, published,
//! muted and unpublished beside the microphone's and never in its place, whose captures run
//! on a thread of their own. Nothing of it touches the machine, the gate or the microphone's
//! track, and no step of the loop waits for it: a command whose outcome is not known yet has
//! its ack held ([`Owner::hold`]) and the loop goes on. Leaving, the owner going and a signal
//! close its captures first; the end of a connection closes them too.

use std::collections::BTreeMap;
use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::Duration;

use conch_voice_api::Destination;
use conch_voice_api::{
    CallQualityV4, Client, Error as ApiError, Secret, ServerAddress, SetVolumesV6,
    VoiceControlErrorCode, VoiceControlPhase, VoiceControlPlayback, VoiceControlReason,
    VoiceSessionRequestV1, VoiceTransmitState,
};
use conch_voice_audio::{LevelConfig, MicState, MicWatch};
use conch_voice_control::{
    ConnectionPolicy, GateCommand, KeyEvent, LineCommand, NextStep, Outcome, Ptt, PttInput,
    PttOutput, ShutReason, TalkMode, TransmitReport,
};
use tokio::sync::{Notify, mpsc, oneshot};
use tokio::time::{Instant, MissedTickBehavior};

use crate::echo::EchoCanceller;
use crate::error::Error;
use crate::keydev::DeviceState;
use crate::livekit::{ShareAudioOwner, Subscription};
use crate::managed::{
    Capture, Control, Ending, Handoff, KeyView, OWNER_LOST_STEP, Owner, PROTOCOL_ERROR,
    REPORT_LIMIT, ROOM_LIMIT, Snapshot,
};
use crate::output::{Connection, Event, Output, Stats, speaker_label};
use crate::presence::{self, Presence, PresenceTimings};
use crate::quality::{Asked, CallQuality};
use crate::receive::{self, BoxedSink, MixCommand, MixStats, Playing};
use crate::reports::{Answer, MakeClient, ReportEvent, ReportTimings, Reports};
use crate::sdk::{DisconnectReason, MicFeed, MicTrack, RoomHandle, SdkError, SdkEvent, Transport};
use crate::secrets::Scrubber;
use crate::share_audio::{Answer as ShareAnswer, Link, STOP_LIMIT, ShareAudio};
use crate::share_capture::ShareSource;
use crate::standing::{self, Answer as Word, Standing, StandingTimes, Verdict};
use crate::stops::{self, Stop, Watched};
use crate::transmit::{self, BoxedMic, Transmitter, TxCommand, TxEvent};

/// Opens the microphone source with this name, a PipeWire `node.name`, or PipeWire's default
/// for `None`. Called first when a session's grant first allows publishing, and then once
/// for each switch to another microphone: a client that may only listen never opens a
/// microphone. `Ok(None)` means there is none to open.
pub type OpenMic = Box<dyn FnMut(Option<&str>) -> Result<Option<BoxedMic>, Error> + Send>;

/// Opens the speakers with this name, or PipeWire's default for `None`. Called first when
/// the session starts, so that the client hears the channel from the moment it is joined,
/// and then on a switch to other speakers. On Linux, a failed switch is retried.
pub type OpenSink = Box<dyn FnMut(Option<&str>) -> Result<BoxedSink, Error> + Send>;

/// How a device is named for PipeWire's default, in the configuration and in a switch.
const DEFAULT_DEVICE: &str = "default";

/// What a managed helper says of a microphone that could not be opened. No name, and none
/// of the opener's words, which may hold one.
const MICROPHONE_NOT_OPENED: &str = "the microphone named could not be opened";

/// What is logged of speakers a switch named that could not be opened, or that cannot be
/// opened by their name. No name, and none of the opener's words.
pub const SPEAKERS_NOT_OPENED: &str =
    "the chosen speakers could not be opened: playback is unavailable";

/// A name from the configuration (`audio.input`, `audio.output`) as the openers take it:
/// `None` for PipeWire's default, which no name, or exactly `default`, asks for; any other
/// name as it is written, as before switches existed.
pub(crate) fn configured_name(name: Option<&str>) -> Option<String> {
    name.filter(|name| *name != DEFAULT_DEVICE)
        .map(str::to_owned)
}

/// A name from a switch (an owner's `set_devices`) as the openers take it: `Some(None)` for
/// exactly `default`, `Some(Some(name))` for any other name that is opened as it is written,
/// and `None` for a name that cannot be: `dmn-audio` takes the white space off around a name
/// and reads an empty one as the default, so a name with white space around it, or nothing
/// but white space, would open another device than the one named, the default among them.
/// Nothing is opened for one (`docs/design/tui-voice.md` §20.5: no fallback).
pub(crate) fn switched_name(name: &str) -> Option<Option<String>> {
    if name == DEFAULT_DEVICE {
        Some(None)
    } else if name.is_empty() || name.trim() != name {
        None
    } else {
        Some(Some(name.to_owned()))
    }
}

/// A microphone or speakers, as the session targets them.
#[derive(Clone, PartialEq, Eq)]
enum Device {
    /// PipeWire's default.
    Default,
    /// The device of this `node.name`, as it is written.
    Named(String),
    /// A name from a switch that cannot be opened as it is written ([`switched_name`]):
    /// nothing is opened, and the side is unavailable. Kept, so that the same name again
    /// changes nothing.
    Unusable(String),
}

impl Device {
    /// A device the configuration names. The configuration refuses a name that is empty or
    /// has white space around it (`Config::validate`), so one reaching here was built by
    /// hand; it is unusable, as a switched one is, and never the default in its place.
    fn configured(name: Option<&str>) -> Self {
        match configured_name(name) {
            None => Device::Default,
            Some(name) if switched_name(&name).is_none() => Device::Unusable(name),
            Some(name) => Device::Named(name),
        }
    }

    /// A device a switch names.
    fn switched(name: &str) -> Self {
        match switched_name(name) {
            Some(None) => Device::Default,
            Some(Some(name)) => Device::Named(name),
            None => Device::Unusable(name.to_owned()),
        }
    }

    /// The name the openers are given: `Some(None)` for the default, and `None` when
    /// nothing is to be opened.
    fn opened_as(&self) -> Option<Option<&str>> {
        match self {
            Device::Default => Some(None),
            Device::Named(name) => Some(Some(name)),
            Device::Unusable(_) => None,
        }
    }
}

/// The microphone and the speakers to use from now on (`docs/design/tui-voice.md` §20.5),
/// as a managed owner's `set_devices` asks. A side that is `None` is left alone; a name is
/// a PipeWire `node.name`, or `default` for PipeWire's default.
///
/// `Debug` shows which sides are there and no name: the helper names no device in what it
/// writes.
#[derive(Clone, PartialEq, Eq)]
pub struct DeviceSwitch {
    /// The microphone.
    pub input: Option<String>,
    /// The speakers.
    pub output: Option<String>,
}

impl std::fmt::Debug for DeviceSwitch {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        let side = |name: &Option<String>| name.as_ref().map(|_| "..");
        f.debug_struct("DeviceSwitch")
            .field("input", &side(&self.input))
            .field("output", &side(&self.output))
            .finish()
    }
}

/// Where the speakers are, as a managed owner is told it in `playback`
/// (`docs/design/tui-voice.md` §20.4).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Playback {
    /// Their stream is open with a device, and playing.
    On,
    /// The speakers named are not there, went away, or could not be opened. Nothing else
    /// plays in their place; they play once they are there.
    Unavailable,
    /// No stream is open: the session has closed the speakers.
    Off,
}

/// Something from outside the loop: a line on standard input, its end, a signal, or what
/// the key device's watcher (`keydev.rs`) saw.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Input {
    /// One of the five commands.
    Line(LineCommand),
    /// The talk, mute or deafen key went down or came up on the key device.
    Key(KeyEvent),
    /// The key device is being read, or is not, and why. A device that is not there ends
    /// whatever was held on it.
    KeyDevice(DeviceState),
    /// A line that is not a command.
    UnknownLine,
    /// Standard input ended. It counts as `up` and then `quit`: a wrapper that dies after
    /// `down` must not leave the gate open.
    Eof,
    /// SIGINT or SIGTERM. It counts as `quit`; for a managed helper, as `leave`.
    Signal,
    /// A command of a managed helper's owner, read and checked (`managed.rs`).
    Control(Control),
    /// A managed helper's owner is gone: its control pipe ended, or it is no longer the
    /// helper's parent (`managed.rs`).
    OwnerLost,
    /// Use this microphone and these speakers from now on, as a managed owner's
    /// `set_devices` does (which reaches the loop as a [`Control`]). Nothing on standard
    /// input or the key device sends it.
    SwitchDevices(DeviceSwitch),
}

/// Every wait and limit of the loop. The defaults are the design's; tests shorten them.
#[derive(Debug, Clone)]
pub struct Timings {
    /// How long the SDK's own reconnect is allowed before the loop closes the connection
    /// and goes back to `conchd` (the design note's decision 3).
    pub reconnect_grace: Duration,
    /// How long joining a room may take once `conchd` has issued the session. An SDK that
    /// never answers would otherwise leave the client not connected for ever; past this
    /// the attempt has failed, and the policy decides what follows.
    pub connect_limit: Duration,
    /// How long publishing the microphone track may take once the room is joined. Past
    /// this the room is left, as for a publish that failed, and the attempt has failed.
    pub publish_limit: Duration,
    /// How long leaving a room may take. Closing during a reconnect was measured at 5 s.
    pub close_limit: Duration,
    /// How long a connection attempt that is in progress when the client leaves is given to
    /// finish, so that the room it joins is left and not abandoned.
    pub attempt_limit: Duration,
    /// How long, beyond the release tail, the gate is given to say it has shut when the
    /// client is leaving.
    pub gate_shut_grace: Duration,
    /// How long a press's `started` report is watched for a refusal (409 or 401) that drops
    /// the connection. The press does not wait: it opens at once. [`REPORT_WAIT`] outside
    /// tests.
    pub report_wait: Duration,
    /// How long the last reports are given to be delivered when the client is leaving.
    pub report_flush: Duration,
    /// How long the last lines of output are given to be written when the client is
    /// leaving. A reader that is reading gets them; one that is not does not hold the
    /// exit up for longer than this.
    pub output_flush: Duration,
    /// How often `stats` is written while connected.
    pub stats_every: Duration,
    /// Every wait the connection policy asks for is divided by this. 1 outside tests.
    pub wait_divisor: u32,
    /// The report queue's retries.
    pub reports: ReportTimings,
    /// The presence socket's retries.
    pub presence: PresenceTimings,
    /// How long `conchd` is waited for when it must say whether this is still the person's
    /// device in voice, and how soon it is asked again (`standing.rs`).
    pub standing: StandingTimes,
    /// A random number for the policy's jitter.
    pub jitter: fn() -> u32,
    /// What the transmit task measures capture gaps, the open microphone's hang, and the
    /// cut of a release tail by. Tokio's clock outside tests ([`transmit::TxClock`]).
    pub transmit_clock: transmit::TxClock,
    /// How long a microphone that has gone away, or could not be opened, is waited for
    /// before its stream is opened again (issue #3355). Each further try waits twice as
    /// long as the one before, up to [`Timings::mic_retry_longest`].
    pub mic_retry_first: Duration,
    /// The longest wait between two tries at opening a microphone that is not there.
    pub mic_retry_longest: Duration,
}

impl Default for Timings {
    fn default() -> Self {
        Self {
            reconnect_grace: Duration::from_secs(20),
            connect_limit: Duration::from_secs(30),
            publish_limit: Duration::from_secs(30),
            close_limit: Duration::from_secs(10),
            attempt_limit: Duration::from_secs(2),
            gate_shut_grace: Duration::from_millis(500),
            report_wait: REPORT_WAIT,
            report_flush: Duration::from_secs(3),
            output_flush: Duration::from_secs(1),
            stats_every: Duration::from_secs(1),
            wait_divisor: 1,
            reports: ReportTimings::default(),
            presence: PresenceTimings::default(),
            standing: StandingTimes::default(),
            jitter: random,
            transmit_clock: transmit::TxClock::real(),
            mic_retry_first: MIC_RETRY_FIRST,
            mic_retry_longest: MIC_RETRY_LONGEST,
        }
    }
}

/// The first wait before a microphone that is not there is opened again. Longer than a
/// stream takes to start streaming (about 100 ms), so a stream that is only slow to start
/// is not closed before it does.
pub const MIC_RETRY_FIRST: Duration = Duration::from_secs(1);
/// The longest wait between two tries: a microphone that comes back is used within this,
/// and one that never does costs a stream opened this often, never a loop.
pub const MIC_RETRY_LONGEST: Duration = Duration::from_secs(10);

/// The shortest wait between two tries, whatever the timings say.
const MIC_RETRY_FLOOR: Duration = Duration::from_millis(100);

/// When a microphone that is not there is next opened again, and how many tries there
/// have been since it last delivered steady frames (issue #3355).
///
/// A stream can be left by the audio system in a state it never leaves: open, and never
/// delivering (seen in CI as `capture: unavailable` about 100 ms after joining, for the
/// rest of the call). Nothing but a new stream brings it back, so one that has had nothing
/// to give for a while is closed and opened again, as a switch to the same name would, with
/// a wait that doubles from [`Timings::mic_retry_first`] to [`Timings::mic_retry_longest`].
/// The tries stop when the microphone starts streaming again or the session ends. Steady
/// frames and a change of microphone reset the waits.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
struct MicRetry {
    /// When the next try is due; `None` while none is.
    at: Option<Instant>,
    /// Tries made since the microphone last delivered steady frames or was changed.
    tries: u32,
}

impl MicRetry {
    /// How long the try after `tries` tries waits: doubling, never longer than `longest`,
    /// and never shorter than [`MIC_RETRY_FLOOR`], whatever the timings say, so that the
    /// tries can never become a loop.
    fn wait(first: Duration, longest: Duration, tries: u32) -> Duration {
        first
            .checked_mul(1_u32 << tries.min(16))
            .map_or(longest, |wait| wait.min(longest))
            .max(MIC_RETRY_FLOOR)
    }

    /// Makes a try due, unless one already is.
    fn due_after(&mut self, now: Instant, timings: &Timings) {
        if self.at.is_none() {
            let wait = Self::wait(
                timings.mic_retry_first,
                timings.mic_retry_longest,
                self.tries,
            );
            self.at = Some(now + wait);
        }
    }

    /// Whether the try with this number has a log line: each of the first four, and then
    /// each power of two, so that one long absence leaves lines for the microphone's return
    /// ([`MicLines`]).
    fn is_logged(tries: u32) -> bool {
        tries <= 4 || tries.is_power_of_two()
    }

    /// No try is due, and the next one that is waits the shortest wait.
    fn reset(&mut self) {
        *self = Self::default();
    }
}

/// The log line of a try at a microphone that is not there: its number, and what became of
/// the stream before it (issue #3419). It tells a stream that was never started from one
/// that runs and is given nothing, which the owner's `capture` cannot. Fixed words and
/// numbers, no device's name: the desktop app matches it whole before keeping it
/// (`desktop/main/voice/supervisor.ts`, `MICROPHONE_LINE`).
fn retry_line(tries: u32, before: Before) -> String {
    let before = match before {
        Before::NotOpened => "could not be opened".to_owned(),
        Before::Unknown => "gave nothing".to_owned(),
        Before::Stream(MicState { stream, samples }) => {
            format!("is {stream}, {samples} samples in")
        }
    };
    format!("microphone: opening it again (try {tries}): the stream before {before}")
}

/// The log line of a microphone that is there again after `tries` tries.
fn back_line(tries: u32) -> String {
    format!("microphone: back (tries: {tries})")
}

/// The most lines about tries at the microphone that one run logs, the last one included.
/// The desktop app keeps the last 32 lines of the helper's standard error to explain a
/// failure (`supervisor.ts`, `STDERR_LINES`): a microphone that keeps dropping and coming
/// back must leave most of them for the others.
const MIC_LINES: u32 = 10;

/// Logged in place of the first line over the bound.
const MIC_LINES_LAST: &str = "microphone: no more lines about it are logged in this run";

/// Counts the lines about tries at the microphone, and ends them at [`MIC_LINES`].
#[derive(Debug, Default)]
struct MicLines(u32);

impl MicLines {
    /// What to log for `line`: itself, the last line, or nothing any more.
    fn next<'a>(&mut self, line: &'a str) -> Option<&'a str> {
        self.0 = self.0.saturating_add(1);
        match self.0 {
            n if n < MIC_LINES => Some(line),
            MIC_LINES => Some(MIC_LINES_LAST),
            _ => None,
        }
    }
}

/// What became of the microphone stream a try replaces.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Before {
    /// There was none: opening it failed.
    NotOpened,
    /// It was open, and its backend cannot say more.
    Unknown,
    /// It was open, and in this state.
    Stream(MicState),
}

/// A random number, from the seed the standard library draws for each hash map. Good
/// enough to spread reconnecting clients apart, which is all it is used for.
fn random() -> u32 {
    use std::hash::{BuildHasher, Hasher};
    let hasher = std::collections::hash_map::RandomState::new().build_hasher();
    (hasher.finish() >> 32) as u32
}

/// What `join` was asked to do, after the command line and the configuration.
pub struct Settings {
    /// The destination to join.
    pub destination: Destination,
    /// How the microphone is opened.
    pub open_mic: OpenMic,
    /// How the speakers are opened.
    pub open_sink: OpenSink,
    /// `audio.input`: the microphone to open, a `node.name`; `None` or `default` for
    /// PipeWire's default.
    pub input: Option<String>,
    /// `audio.output`: the speakers to open, as `input` is named.
    pub output: Option<String>,
    /// The tones the mix is measured for in the reports.
    pub sink_tones: Vec<f32>,
    /// `audio.release_tail_ms`.
    pub release_tail_ms: u32,
    /// `audio.max_transmit_secs`.
    pub max_transmit: Duration,
    /// The limit of one push-to-talk press: `max_transmit`, or less where the managed
    /// owner passed `--transmit-ceiling-secs`. Open mode uses `max_transmit` alone.
    pub push_to_talk_max: Duration,
    /// `audio.echo_cancellation` as it is in force (issue #186): whether captured frames go
    /// through the echo canceller, with the speakers' mix as its reference, before the gate.
    /// Off, no canceller is made.
    pub echo_cancellation: bool,
    /// What opens the gate: `audio.talk_mode` for `join`. A managed helper speaking
    /// `conch.voice_control.v1` is given push-to-talk whatever the file says; one speaking
    /// v2, the file's mode, or the one its owner set while it was starting.
    pub talk_mode: TalkMode,
    /// `audio.open_threshold_db` and `audio.open_hang_ms`, for the level detector.
    pub level: LevelConfig,
    /// The key device being watched, as it is named when its state is shown. `None` when
    /// presses come from standard input only.
    pub key_device: Option<String>,
    /// Added, in brackets, to what is shown when a session request cannot connect or times out:
    /// the stored logins, when the server is the default and they are for others
    /// (`cli::Resolved::unreachable_note`).
    pub unreachable_note: Option<String>,
    /// Who plays other participants' share audio when the session names a companion
    /// (`--share-audio-owner`; the helper for the TUI).
    pub share_audio_owner: ShareAudioOwner,
    /// Where the owner's screen share's sound is captured from, when a v3 owner asks for it:
    /// [`ShareSource::Unsupported`] for `join` and for v1 and v2 owners.
    pub share_audio: ShareSource,
    /// Waits and limits.
    pub timings: Timings,
}

/// The most remote tracks that are mixed at once. A room of people each has one; the bound
/// is what stops a room that announces thousands from costing a buffer and a task each.
pub const MAX_TRACKS: usize = 64;
/// The most tracks of one speaker that are mixed at once: the one they talk on, and one
/// more for the moment in which a track is replaced. Without it one participant who
/// publishes many tracks would use up [`MAX_TRACKS`] and nobody else would be heard.
pub const MAX_TRACKS_PER_SPEAKER: usize = 2;

/// What `join` says once when it starts in open mode: on speakers the open microphone can
/// send the others' voices back to them (#566). Echo cancellation (`audio.echo_cancellation`,
/// #186) is off by default and how well it works has not been measured, so the advice is
/// headphones either way.
pub const OPEN_MIC_WARNING: &str =
    "open microphone: what the microphone hears is sent when it is loud enough; use headphones";

/// How long a session request or the opening of the presence socket may take.
pub const REQUEST_TIMEOUT: Duration = Duration::from_secs(10);
/// How long one attempt at a transmit report may take. Reports queue behind one another,
/// so this is short: `conchd` is normally a few milliseconds away.
pub const REPORT_TIMEOUT: Duration = Duration::from_secs(1);
/// The longest a press waits for `conchd`'s answer to its `started` report before the track
/// opens anyway: the browser client's bound too (`reportWait` in its `connection.ts`).
pub const REPORT_WAIT: Duration = Duration::from_secs(1);

/// The ways this client reaches `conchd`.
pub struct Conchd {
    /// For session requests and the presence socket.
    pub client: Client,
    /// For the report queue, which makes itself a new client whenever it gives up on a
    /// report.
    pub report_client: MakeClient,
}

impl Conchd {
    /// Clients of `server`, signed in with `token`.
    ///
    /// # Errors
    ///
    /// As [`Client::new`]: an address or a token that cannot be used.
    pub fn new(
        server: &ServerAddress,
        token: &Secret,
        request_timeout: Duration,
        report_timeout: Duration,
    ) -> Result<Self, ApiError> {
        let client = Client::new(server, token, request_timeout)?;
        // Made once here so that a token or address the report queue could not use is an
        // error now, not at the first press.
        Client::new(server, token, report_timeout)?;
        let (server, token) = (server.clone(), token.clone());
        Ok(Self {
            client,
            report_client: Box::new(move || Client::new(&server, &token, report_timeout)),
        })
    }
}

/// What the connection policy is told when `conchd` refuses a session or cannot be asked,
/// with the name `--json` gives it. `None` for an error no policy row covers and no retry
/// can change: the client ends with the error itself.
#[must_use]
pub fn session_outcome(error: &ApiError) -> Option<(Outcome, &'static str)> {
    Some(match error {
        ApiError::Unauthenticated(_) => (Outcome::NotSignedIn, "not_signed_in"),
        ApiError::VoiceRequiresAuth(_) => (Outcome::VoiceRequiresAuth, "voice_requires_auth"),
        ApiError::Forbidden(_) => (Outcome::NotAPerson, "not_a_person"),
        ApiError::ChannelNotFound(_) => (Outcome::NotAMember, "not_a_member"),
        ApiError::NotConfigured(_) => (Outcome::VoiceNotConfigured, "voice_not_configured"),
        ApiError::Unavailable(_) => (Outcome::VoiceUnavailable, "voice_unavailable"),
        // The person is in voice on another device: what LiveKit's own word for it leads to.
        ApiError::SessionReplaced(_) => (Outcome::DuplicateIdentity, "duplicate_identity"),
        ApiError::Timeout
        | ApiError::BodyTimeout
        | ApiError::Connect { .. }
        | ApiError::Transport { .. } => (Outcome::ServerUnreachable, "server_unreachable"),
        // Not an answer of conchd's, or conchd in trouble: a proxy in the way, a restart.
        // It may pass, so it is waited out like a server that cannot be reached.
        ApiError::UnexpectedResponse { .. }
        | ApiError::Undecodable { .. }
        | ApiError::Invalid { .. } => (Outcome::ServerUnreachable, "server_unreachable"),
        ApiError::Refused(refusal) if refusal.status >= 500 => {
            (Outcome::ServerUnreachable, "server_unreachable")
        }
        _ => return None,
    })
}

/// What the connection policy is told when the SDK reports a disconnect, with the name
/// `--json` gives it (the second table of the design note's §5).
#[must_use]
pub fn disconnect_outcome(reason: DisconnectReason) -> (Outcome, &'static str) {
    match reason {
        DisconnectReason::RoomDeleted => (Outcome::RoomDeleted, "room_deleted"),
        DisconnectReason::ParticipantRemoved => {
            (Outcome::ParticipantRemoved, "participant_removed")
        }
        DisconnectReason::DuplicateIdentity => (Outcome::DuplicateIdentity, "duplicate_identity"),
        DisconnectReason::ServerShutdown => (Outcome::ServerShutdown, "server_shutdown"),
        DisconnectReason::Lost => (Outcome::ConnectionLost, "connection_lost"),
    }
}

type Track<T> = <<T as Transport>::Room as RoomHandle>::Track;
type Feed<T> = <<T as Transport>::Room as RoomHandle>::Feed;
/// The microphone's new track, published and muted, with its source; `None` when there was
/// only an old one to unpublish; or why there is none.
type Mended<T> = Result<Option<(Track<T>, Feed<T>)>, SdkError>;
type Boxed<O> = Pin<Box<dyn Future<Output = O> + Send>>;

/// A room that was joined, with its track published and muted if it has one.
struct Established<T: Transport> {
    room: T::Room,
    events: mpsc::UnboundedReceiver<SdkEvent>,
    mic: Option<(Track<T>, Feed<T>)>,
    can_publish: bool,
    identity: String,
    /// Whether `conchd` named a companion in this connection's session.
    companion: bool,
}

/// Why there is no room.
enum Failure {
    Session(ApiError),
    NoChannelGrant,
    Sdk(SdkError),
}

/// How long each step of a connection attempt that is the SDK's may take.
#[derive(Clone, Copy)]
struct AttemptLimits {
    connect: Duration,
    publish: Duration,
    close: Duration,
}

/// What an attempt fails with when the SDK did not answer within a limit. The text is this
/// program's own.
fn took_too_long(what: &str, limit: Duration) -> Failure {
    Failure::Sdk(SdkError::scrubbed(format!(
        "{what} took longer than {} s",
        limit.as_secs_f32()
    )))
}

/// How much longer than the sum of its own limits the SDK's part of an attempt is waited
/// for from outside, before the thread it runs on is taken to be stuck.
const STUCK_AFTER: Duration = Duration::from_secs(1);

/// One connection attempt, from the session request to a muted track.
///
/// The SDK's part of it runs on a thread of its own, not on the thread of whoever polls
/// this. The SDK's join runs native code, and on a machine with an NVIDIA GPU that code
/// prints a line to standard output where it stands (`docs/design/conch-voice.md` §5). With
/// a standard output nobody reads, that print does not return. Polled from the session
/// loop it would stop the loop there, and with it the release of the key, `quit` and every
/// signal: seen with the real binary and a full pipe. On its own thread it stops only
/// itself: the attempt is given up on from here after its limits, the loop goes on, and the
/// thread is let go whenever the print returns.
async fn establish<T: Transport>(
    client: Client,
    transport: Arc<T>,
    destination: Destination,
    request: VoiceSessionRequestV1,
    scrubber: Arc<Scrubber>,
    share_audio_owner: ShareAudioOwner,
    limits: AttemptLimits,
) -> Result<Established<T>, Failure> {
    // Request a fresh, destination-scoped grant immediately before each connection.
    let (url, token, room, identity, can_publish, subscription, companion) = match destination {
        Destination::Channel(channel) => {
            let session = client
                .session_for(&channel, &request)
                .await
                .map_err(Failure::Session)?;
            let grant = session.channel_grant().ok_or(Failure::NoChannelGrant)?;
            let subscription = Subscription::for_session(&session, share_audio_owner);
            let companion = session.companion_identity().is_some();
            (
                session.livekit_url.clone(),
                grant.token.clone(),
                grant.room.clone(),
                session.identity.clone(),
                grant.can_publish,
                subscription,
                companion,
            )
        }
        Destination::Call(call) => {
            let session = client.call_session(&call).await.map_err(Failure::Session)?;
            (
                session.livekit_url,
                session.token,
                session.room,
                session.identity,
                true,
                Subscription::private_call(),
                false,
            )
        }
    };
    // The SDK can log after a room has closed, so the scrubber keeps both values.
    scrubber.connection(&token, &room);
    let joining = join_room(
        transport,
        url,
        token,
        As {
            can_publish,
            identity,
            companion,
        },
        subscription,
        limits,
    );
    let runtime = tokio::runtime::Handle::current();
    let (claim, claimed) = tokio::sync::oneshot::channel();
    let on_its_own_thread = move || {
        runtime.block_on(async move {
            // If nobody is waiting for the room any more (the attempt was given up on, or
            // the client is leaving), it is left here: nothing else would ever close it.
            if let Err(Ok(unclaimed)) = claim.send(joining.await) {
                let _ = tokio::time::timeout(limits.close, unclaimed.room.close()).await;
            }
        });
    };
    // A thread of the attempt's own, and not one of the runtime's: one that gets stuck is
    // then nobody else's loss, and nothing waits for it when the process ends.
    std::thread::Builder::new()
        .name("conch-voice-join".to_owned())
        .spawn(on_its_own_thread)
        .map_err(|_| {
            Failure::Sdk(SdkError::scrubbed(
                "no thread could be started for the join",
            ))
        })?;
    let stuck_after = limits.connect + limits.publish + limits.close + STUCK_AFTER;
    match tokio::time::timeout(stuck_after, claimed).await {
        Ok(Ok(joined)) => joined,
        Ok(Err(_)) => Err(Failure::Sdk(SdkError::scrubbed(
            "the join ended without an answer",
        ))),
        Err(_) => Err(took_too_long("joining the voice room", stuck_after)),
    }
}

/// Who a connection joins as: what its grant allows, its identity, and whether its session
/// named a companion.
struct As {
    can_publish: bool,
    identity: String,
    companion: bool,
}

/// The SDK's part of a connection attempt: the join, and for a grant that allows it the
/// publish and, straight after it, the mute. Each step has a limit. A client whose join
/// never answers has failed closed (it is not connected, so the gate is shut), but it must
/// not wait for ever: past the limit the attempt has failed, and the policy tries again.
async fn join_room<T: Transport>(
    transport: Arc<T>,
    livekit_url: String,
    token: Secret,
    who: As,
    subscription: Subscription,
    limits: AttemptLimits,
) -> Result<Established<T>, Failure> {
    let As {
        can_publish,
        identity,
        companion,
    } = who;
    let joining = transport.connect(&livekit_url, &token, &subscription);
    let (room, events) = match tokio::time::timeout(limits.connect, joining).await {
        Ok(joined) => joined.map_err(Failure::Sdk)?,
        Err(_) => return Err(took_too_long("joining the voice room", limits.connect)),
    };
    if !can_publish {
        return Ok(Established {
            room,
            events,
            mic: None,
            can_publish,
            identity,
            companion,
        });
    }
    let published = tokio::time::timeout(limits.publish, room.publish_microphone()).await;
    let failure = match published {
        Ok(Ok((track, feed))) => {
            // Straight after the publish, which left the track enabled.
            // Straight after the publish, which left the track enabled. The SDK call is
            // synchronous, so even it is bounded rather than allowed to strand Leave.
            let muted = tokio::task::spawn_blocking(move || {
                track.mute();
                track
            });
            if let Ok(Ok(track)) = tokio::time::timeout(limits.publish, muted).await {
                return Ok(Established {
                    room,
                    events,
                    mic: Some((track, feed)),
                    can_publish,
                    identity,
                    companion,
                });
            }
            took_too_long("muting the published microphone", limits.publish)
        }
        Ok(Err(error)) => Failure::Sdk(error),
        Err(_) => took_too_long("publishing the microphone", limits.publish),
    };
    // The room was joined and has no track this client holds and could mute. It is left
    // before anything else: the next attempt joins as the same identity, and nothing else
    // would ever close this one.
    let _ = tokio::time::timeout(limits.close, room.close()).await;
    Err(failure)
}

/// What the share's sound is told of the connection: `connected` as the owner is told it,
/// whether this connection's session named a companion, and its room.
fn share_link<T: Transport>(live: Option<&Live<T>>, connected: bool) -> Link<'_, T::Room> {
    Link {
        connected: connected && live.is_some(),
        companion: live.is_some_and(|live| live.companion),
        room: live.map(|live| &live.room),
    }
}

/// A connection in use.
struct Live<T: Transport> {
    room: T::Room,
    events: Watched<SdkEvent>,
    /// `None` when the grant does not allow publishing, and while the track is unpublished
    /// or published again ([`Session::mend_microphone`]).
    track: Option<Track<T>>,
    /// Whether this participant may publish the microphone: the session's grant, and then
    /// what each change of the permission said.
    mic_allowed: bool,
    /// Whether `track` is a publication nothing may be sent on any more, since the
    /// permission for it was taken back or it is gone: it is only still to be unpublished.
    withdrawn: bool,
    /// This client's own identity in the room.
    identity: String,
    /// Whether `conchd` named a companion in this connection's session.
    companion: bool,
    /// Subscribed tracks, by id, with the speaker each belongs to.
    tracks: BTreeMap<String, String>,
    /// When the SDK said `Reconnecting`, until it says `Reconnected`.
    reconnecting_since: Option<Instant>,
    /// Whether the user has been told of this connection: it is held back while `conchd` is
    /// asked about one that no press made.
    shown: bool,
    /// Whether the SDK said `Reconnected` and what that puts right is still to be done.
    renewed: bool,
    /// Whether a track beyond the bounds was ignored on this connection, which is said
    /// once.
    ignored_a_track: bool,
}

/// Why a connection ended or was not made, for the policy and for the status.
#[derive(Clone)]
struct Ended {
    outcome: Outcome,
    reason: &'static str,
    detail: Option<String>,
}

/// Where the loop is with the connection.
enum Phase<T: Transport> {
    /// Ask `conchd` for a session at this time, or at once.
    Ask(Option<Instant>),
    /// A connection attempt is in progress.
    Establishing(Boxed<Result<Established<T>, Failure>>),
    /// Nothing is in progress: the client is connected (`Session::live` holds the
    /// connection), or the loop is about to decide what follows, or to end.
    Settled,
    /// A connection that ended is being left; then the policy decides.
    Closing(Boxed<()>, Ended),
    /// LiveKit put the connection out for another one of the same person's, and it has been
    /// left: `conchd` is asked whose the place is.
    Displaced(Boxed<Word>),
}

/// What became of the phase.
enum Progress<T: Transport> {
    Ask,
    Established(Result<Established<T>, Failure>),
    Closed(Ended),
    Judged(Word),
}

/// Waits for the current phase to need attention. Dropping this future loses nothing: the
/// work it waits on stays in the phase.
async fn progress<T: Transport>(phase: &mut Phase<T>) -> Progress<T> {
    match phase {
        Phase::Ask(None) => Progress::Ask,
        Phase::Ask(Some(at)) => {
            tokio::time::sleep_until(*at).await;
            Progress::Ask
        }
        Phase::Establishing(attempt) => Progress::Established(attempt.as_mut().await),
        Phase::Settled => std::future::pending().await,
        Phase::Closing(closing, ended) => {
            closing.as_mut().await;
            Progress::Closed(ended.clone())
        }
        Phase::Displaced(asked) => Progress::Judged(asked.as_mut().await),
    }
}

/// The next event of the live connection; never, if there is none. `None` means the SDK
/// stopped reporting without saying that the connection ended.
///
/// What comes with an event is the stop it is to the transmit task, until it is dropped
/// (`stops.rs`): once the event has been carried out.
async fn sdk_event<T: Transport>(
    live: &mut Option<Live<T>>,
) -> Option<(SdkEvent, Option<stops::Waiting>)> {
    match live {
        Some(live) => live.events.recv().await,
        None => std::future::pending().await,
    }
}

/// The microphone's track being unpublished, published again, or both, on a task of its own
/// ([`Session::mend_microphone`]). Dropped, that task takes back what it publishes.
struct Mending<T: Transport> {
    done: oneshot::Receiver<Mended<T>>,
    /// Whether the permission was taken back or the connection interrupted since it began:
    /// what it publishes may be closed already, and is not used.
    overtaken: bool,
}

/// What became of the microphone's track. Never, if nothing is being done to it.
async fn mended<T: Transport>(mending: &mut Option<Mending<T>>) -> Mended<T> {
    match mending {
        Some(mending) => (&mut mending.done)
            .await
            .unwrap_or_else(|_| Err(SdkError::scrubbed("the publish ended without an answer"))),
        None => std::future::pending().await,
    }
}

/// A press whose `started` report is out: its answer is watched until `until`, for a
/// refusal that drops the connection. The track is already open.
struct Opening {
    /// The answer, once the report is queued.
    answer: Option<oneshot::Receiver<Answer>>,
    until: Instant,
}

/// What became of the report a press waits for: `None` if the wait ran out first, or the
/// report queue went away without an answer. Never, if no press waits.
async fn answered(opening: &mut Option<Opening>) -> Option<Answer> {
    let Some(opening) = opening else {
        return std::future::pending().await;
    };
    let answer = async {
        match opening.answer.as_mut() {
            Some(answer) => answer.await.ok(),
            None => std::future::pending().await,
        }
    };
    tokio::select! {
        answer = answer => answer,
        () = tokio::time::sleep_until(opening.until) => None,
    }
}

/// Waits for one step of leaving the room for at most `limit`. A step that is not done by
/// then is dropped, and that is logged: the server may keep the participant until its own
/// timeout. Nothing in the line names the room or any token.
async fn abandon_if_late<F: Future>(limit: Duration, step: F) {
    if tokio::time::timeout(limit, step).await.is_err() {
        log::warn!(
            "the room leave was abandoned after {} ms; the server may keep this participant \
             until it times out",
            limit.as_millis()
        );
    }
}

/// Gives an SDK reconnect a bounded chance to settle before Leave closes the room. A full
/// reconnect can already hold the engine task and be closing its old session: closing here
/// then returns without waiting for that close, and process exit can cancel its LiveKit Leave
/// (#2449). Once `Reconnected` arrives the engine task is back and `close` waits for the send.
async fn reconnect_settled<T: Transport>(live: &mut Live<T>, deadline: Instant) {
    loop {
        let event = if live.reconnecting_since.is_none() && live.room.is_connected() {
            // Even a settled SDK can have a republish waiting in its event queue.
            live.events.try_recv()
        } else {
            tokio::time::timeout_at(deadline, live.events.recv())
                .await
                .ok()
                .flatten()
        };
        match event.map(|(event, _)| event) {
            Some(SdkEvent::Reconnected) => {
                live.reconnecting_since = None;
            }
            Some(SdkEvent::Republished) => {
                // Leave has already shut the gate and capture. A republish enables the SDK
                // track again even when it was muted, so silence it again before waiting longer.
                // The detached feeds and per-frame gates are that silence: a synchronous SDK
                // mute here could otherwise overrun Leave's one deadline.
                if let Some(track) = live.track.clone() {
                    silence_microphone(track, deadline);
                }
            }
            Some(SdkEvent::Disconnected(_)) | None => return,
            Some(_) => {}
        }
    }
}

async fn sleep_until(at: Option<Instant>) {
    match at {
        Some(at) => tokio::time::sleep_until(at).await,
        None => std::future::pending().await,
    }
}

/// When to try opening the chosen speakers again.
struct SpeakerRetry {
    at: Instant,
    failed_retries: u32,
}

struct Session<T: Transport> {
    destination: Destination,
    echo_enabled: bool,
    timings: Timings,
    release_tail: Duration,
    open_mic: OpenMic,
    open_sink: OpenSink,
    /// The microphone in use, or to open when a session first allows publishing.
    input: Device,
    /// The speakers in use.
    output: Device,
    speaker_retry: Option<SpeakerRetry>,
    client: Client,
    transport: Arc<T>,
    scrubber: Arc<Scrubber>,
    share_audio_owner: ShareAudioOwner,
    out: Output,
    test_stats: Option<Output>,
    key_device: Option<String>,
    unreachable_note: Option<String>,
    inputs: Watched<Input>,
    inputs_open: bool,
    /// The origin of the times the machine and the policy are given.
    start: Instant,
    ptt: Ptt,
    policy: ConnectionPolicy,
    transmitter: Transmitter<Feed<T>>,
    receiver: receive::Receiver,
    reports: Reports,
    /// The press of Join this run is, and the question whether it is still the person's
    /// current one. `None` in a private call, which names none.
    standing: Option<Standing>,
    /// A press whose `started` is not yet answered. The press itself does not wait for it.
    opening: Option<Opening>,
    rosters: mpsc::UnboundedReceiver<Presence>,
    phase: Phase<T>,
    live: Option<Live<T>>,
    /// The microphone's track of `live` on its way out or back, after the permission changed.
    mending: Option<Mending<T>>,
    shown: Option<Connection>,
    frames_sent_shown: u64,
    /// Set when the loop is to end, with what `join` then returns.
    exit: Option<Result<(), Error>>,
    /// A managed helper's owner, told the state and answered (`managed.rs`). `None` for
    /// `join`, and nothing below it is used then.
    owner: Option<Owner>,
    /// Why a managed helper is ending, once it is: the reason its last states give.
    ending: Option<Ending>,
    /// Whether the owner was lost before shutdown, even if the session was already failing.
    owner_lost: bool,
    /// Whether the owner has sent `leave`: the room step of an explicit leave keeps its
    /// full limit even if a signal or owner loss was seen first (#1690, #2097).
    leave_asked: bool,
    /// The one deadline for every wait after stopping begins, capture and gate included.
    leave_deadline: Option<Instant>,
    /// What the key device's watcher last said, for the owner's `ptt`.
    key_state: Option<DeviceState>,
    /// Whether a talk key is bound on the key device, for the owner's `ptt`.
    talk_key: bool,
    /// The microphone, for the owner's `capture`.
    mic: Mic,
    /// When a microphone that is not there is next opened again.
    mic_retry: MicRetry,
    /// How to ask what the microphone stream opened last is doing, if it can say.
    mic_watch: Option<MicWatch>,
    /// How many lines about the tries were logged.
    mic_lines: MicLines,
    /// The speakers, for the owner's `playback`.
    playback: Playback,
    /// The owner's screen share's sound (v3): its track, its captures and its state.
    share: ShareAudio<T::Room>,
    /// The call's quality, when a managed owner asks for it.
    quality: CallQuality,
}

/// Where the microphone is, as a managed helper's owner is told it.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Mic {
    /// Not opened: no session has allowed publishing yet.
    NotOpened,
    /// Its stream is open.
    Open,
    /// It could not be opened, or there is none to open.
    Unavailable,
    /// Its stream was closed, as the session ended.
    Closed,
}

/// Runs `conch-voice join` until `quit`, the end of input, a signal, or a stop.
///
/// # Errors
///
/// [`Error::Stopped`] when the connection policy says to stop, with its message and exit
/// code; another [`Error`] for a setting that was refused or an answer of `conchd` that no
/// retry can change.
pub async fn join<T: Transport>(
    settings: Settings,
    conchd: Conchd,
    transport: T,
    scrubber: Arc<Scrubber>,
    inputs: mpsc::UnboundedReceiver<Input>,
    out: Output,
) -> Result<(), Error> {
    let mut out = out;
    // Said once, first: with speakers, what the others say is sent back to them. With
    // `--json` no object carries it, and it goes to the log instead.
    if settings.talk_mode == TalkMode::Open && !out.note(OPEN_MIC_WARNING) {
        log::warn!("{OPEN_MIC_WARNING}");
    }
    let mut session = Session::new(settings, conchd, transport, scrubber, inputs, out)?;
    session.run().await;
    session.leave().await
}

/// Runs a managed helper's session (`managed.rs`) from the moment its identity, its
/// configuration, its audio and its key device have been set up, until it has left: for
/// leave, the owner going, a signal, or a stop. The owner is told every state and answered
/// every command, and its last state is the final one. Only the synthetic tone-counting
/// sink used by live tests emits stats on standard output.
///
/// # Errors
///
/// As [`join`]: what the owner was told in a failed state. An error before the loop began
/// (the speakers could not be opened) is told as a failed state too.
pub async fn serve<T: Transport>(
    settings: Settings,
    conchd: Conchd,
    transport: T,
    scrubber: Arc<Scrubber>,
    inputs: mpsc::UnboundedReceiver<Input>,
    handoff: Handoff,
) -> Result<(), Error> {
    // Standard output carries native noise, which the owner discards, and stats from a test
    // sink requested with count:<tones>. Standard error is the owner's to read, and it
    // keeps the tail of it: so the connection's changes are written there, with the
    // error's text (scrubbed), and nothing of who is in the room or the user's own state.
    let out = Output::queued(false, Box::new(std::io::stderr())).diagnostics_only();
    let test_stats = !settings.sink_tones.is_empty();
    let mut session = match Session::new(settings, conchd, transport, scrubber, inputs, out) {
        Ok(session) => session,
        Err(error) => {
            handoff.fail(&error).await;
            return Err(error);
        }
    };
    session.test_stats = test_stats.then(|| Output::queued(true, Box::new(std::io::stdout())));
    let Handoff {
        owner,
        muted,
        deafened,
        key_state,
        talk_key,
        switch,
        share_muted,
        volumes,
    } = handoff;
    // How loud each person is played, before the first connection attempt: the mix task takes
    // its commands in order, so no track can be mixed before it has them.
    let _ = session.receiver.commands.send(MixCommand::Volumes(volumes));
    session.owner = Some(owner);
    session.key_state = key_state;
    session.talk_key = talk_key;
    // The share's mute asked for while starting: kept, and applied when a track is published.
    session.share.set_mute(share_muted);
    // The machine as the start, and keys pressed while starting, left it.
    if muted {
        session.tell(PttInput::Line(LineCommand::Mute));
    }
    if deafened {
        session.tell(PttInput::Line(LineCommand::Deafen));
    }
    match key_state {
        Some(DeviceState::Ready) => session.tell(PttInput::KeyDevice(true)),
        Some(DeviceState::Lost(_)) => {
            session.tell(PttInput::KeyDevice(true));
            session.tell(PttInput::KeyDevice(false));
        }
        Some(DeviceState::Missing(_)) | None => {}
    }
    // The devices the owner named while starting, as a switch: the microphone is not open
    // yet, so its name is kept for when it is; speakers other than those opened are opened
    // in their place.
    session.switch_devices(switch);
    // The first attempt now, so that the first state the owner is told is the connecting
    // one, with the key device already tried.
    session.on_progress(Progress::Ask);
    session.settle(false);
    session.run().await;
    session.leave_managed().await
}

/// The principal an identity names: `p` and the id as `conchd` writes it. Anything else (a
/// companion's `p7.screen`) is no person whose volume could be set.
pub(crate) fn principal_of(identity: &str) -> Option<i64> {
    let digits = identity.strip_prefix('p')?;
    if digits.starts_with('0') || !digits.bytes().all(|b| b.is_ascii_digit()) {
        return None;
    }
    digits.parse().ok()
}

/// Mutes and disables without holding the session loop or waiting past Leave's capture bound.
fn silence_microphone<T: MicTrack>(track: T, leave_deadline: Instant) {
    let deadline = leave_deadline.min(Instant::now() + STOP_LIMIT);
    let silenced = tokio::task::spawn_blocking(move || {
        track.mute();
        track.disable();
    });
    tokio::spawn(async move {
        match tokio::time::timeout_at(deadline, silenced).await {
            Ok(Ok(())) => {}
            Ok(Err(_)) => log::warn!("the microphone track's mute or disable was interrupted"),
            Err(_) => log::warn!(
                "the microphone track's mute or disable took longer than {} ms",
                STOP_LIMIT.as_millis()
            ),
        }
    });
}

impl<T: Transport> Session<T> {
    /// Starts the tasks a session needs and gives the machine its first words. The
    /// speakers are opened here.
    fn new(
        settings: Settings,
        conchd: Conchd,
        transport: T,
        scrubber: Arc<Scrubber>,
        inputs: mpsc::UnboundedReceiver<Input>,
        out: Output,
    ) -> Result<Self, Error> {
        let Settings {
            destination,
            open_mic,
            mut open_sink,
            input,
            output,
            sink_tones,
            release_tail_ms,
            max_transmit,
            push_to_talk_max,
            echo_cancellation,
            talk_mode,
            level,
            key_device,
            unreachable_note,
            share_audio_owner,
            share_audio,
            timings,
        } = settings;
        // With `audio.echo_cancellation` on, one canceller for the session, owned by the
        // transmit task, which runs each captured frame through it before the gate; the mix
        // task hands it what the speakers played through its reference, never waiting on it.
        // Off, there is none.
        let (echo, reference) = EchoCanceller::if_enabled(echo_cancellation).unzip();
        let transmitter = transmit::spawn_with_press_cap(
            transmit::gate_config(release_tail_ms, max_transmit),
            Some(transmit::press_cap_ms(max_transmit, push_to_talk_max)),
            level,
            timings.transmit_clock.clone(),
            echo,
        )?;
        let inputs = Watched::new(
            inputs,
            transmitter.stops.clone(),
            stops::of_input(talk_mode),
        );
        let output = Device::configured(output.as_deref());
        let speakers = match output.opened_as() {
            Some(name) => open_sink(name)?,
            None => Box::new(receive::NoSpeakers),
        };
        let playback = if speakers.playing() {
            Playback::On
        } else {
            Playback::Unavailable
        };
        let receiver = receive::spawn_with_echo(&sink_tones, speakers, reference)?;
        let (reports, rosters) = match &destination {
            Destination::Channel(channel) => (
                Reports::spawn(
                    conchd.report_client,
                    channel.clone(),
                    timings.reports.clone(),
                ),
                presence::spawn(conchd.client.clone(), channel.clone(), timings.presence),
            ),
            Destination::Call(_) => (Reports::disabled(), mpsc::unbounded_channel().1),
        };
        let standing = match &destination {
            Destination::Channel(channel) => Some(Standing::new(
                conchd.client.clone(),
                channel.clone(),
                timings.standing,
                &scrubber,
            )),
            Destination::Call(_) => None,
        };
        let (ptt, first) = Ptt::with_limits(max_transmit, push_to_talk_max, talk_mode);
        let mut out = out;
        out.set_talk_mode(talk_mode);
        let mut session = Session {
            destination,
            echo_enabled: echo_cancellation,
            release_tail: Duration::from_millis(u64::from(release_tail_ms)),
            timings,
            open_mic,
            open_sink,
            input: Device::configured(input.as_deref()),
            output,
            speaker_retry: None,
            client: conchd.client,
            transport: Arc::new(transport),
            scrubber,
            share_audio_owner,
            out,
            test_stats: None,
            key_device,
            unreachable_note,
            inputs,
            inputs_open: true,
            start: Instant::now(),
            ptt,
            policy: ConnectionPolicy::new(),
            transmitter,
            receiver,
            reports,
            standing,
            opening: None,
            rosters,
            phase: Phase::Ask(None),
            live: None,
            mending: None,
            shown: None,
            frames_sent_shown: 0,
            exit: None,
            owner: None,
            ending: None,
            owner_lost: false,
            leave_asked: false,
            leave_deadline: None,
            key_state: None,
            talk_key: true,
            mic: Mic::NotOpened,
            mic_retry: MicRetry::default(),
            mic_watch: None,
            mic_lines: MicLines::default(),
            playback,
            share: ShareAudio::new(share_audio),
            quality: CallQuality::default(),
        };
        // The machine's first words: the gate is told why it is shut, and the first status.
        session.obey(first);
        Ok(session)
    }

    fn now(&self) -> Duration {
        self.start.elapsed()
    }

    async fn run(&mut self) {
        let mut stats = tokio::time::interval_at(
            Instant::now() + self.timings.stats_every,
            self.timings.stats_every,
        );
        stats.set_missed_tick_behavior(MissedTickBehavior::Skip);
        while self.exit.is_none() {
            let tick_at = self.ptt.deadline().map(|at| self.start + at);
            let grace_ends = self
                .live
                .as_ref()
                .and_then(|live| live.reconnecting_since)
                .map(|since| since + self.timings.reconnect_grace);
            let mic_retry_at = self.mic_retry_at();
            let speaker_retry_at = self
                .speaker_retry
                .as_ref()
                .filter(|_| !self.stopping())
                .map(|retry| retry.at);
            tokio::select! {
                // What the SDK says about the connection comes first, so a republished
                // track is muted before anything else is done; then what the gate says.
                biased;
                // What ends a transmission stops waiting only once it has been carried out.
                event = sdk_event(&mut self.live) => {
                    let (event, _stop) = event.unzip();
                    self.on_sdk(event);
                }
                // After every permission change that is waiting: one that says no is never
                // overtaken by the publish it is about.
                published = mended(&mut self.mending) => self.on_mended(published),
                Some(event) = self.transmitter.events.recv() => self.on_transmit(event),
                // Whether this is still the person's device in voice.
                event = standing::next(&mut self.standing) => self.on_standing(event),
                progress = progress(&mut self.phase) => self.on_progress(progress),
                input = self.inputs.recv(), if self.inputs_open => {
                    let (input, _stop) = input.unzip();
                    self.on_input(input);
                }
                // After the inputs: a release that is already waiting ends the press before
                // its track would open.
                answer = answered(&mut self.opening) => self.on_answer(answer),
                // The share's sound: its publish, its engine's word, or a wait that ran out.
                // Nothing of it holds up anything above.
                wake = self.share.wake() => {
                    let connected = self.is_connected();
                    let link = share_link::<T>(self.live.as_ref(), connected);
                    self.share.on_wake(wake, &link);
                }
                // What the owner's diagnostics asked for, read on a task of its own.
                sample = self.quality.sample() => self.sampled(sample),
                // The machine's own deadline: a press that has reached the transmit limit.
                () = sleep_until(tick_at) => self.tell(PttInput::Tick),
                () = sleep_until(mic_retry_at) => self.retry_microphone(),
                () = sleep_until(grace_ends) => self.disconnected(Ended {
                    outcome: Outcome::ConnectionLost,
                    reason: "reconnect_timed_out",
                    detail: None,
                }),
                Some(presence) = self.rosters.recv() => match presence {
                    Presence::Roster(roster) => self.out.show(&Event::Presence(&roster)),
                    Presence::VoiceRemoved => self.voice_removed(),
                },
                Some(report) = self.reports.events.recv() => self.on_report(&report),
                Some(received) = self.receiver.stats.recv() => self.on_stats(received),
                Some(said) = self.receiver.playing.recv() => self.on_playing(said),
                () = sleep_until(speaker_retry_at) => self.retry_speakers(),
                // Ask the mixer for each interval when JSON output or the managed
                // tone-counting test sink needs stats. Show them only while connected.
                _ = stats.tick(), if self.out.is_json() || self.test_stats.is_some() => {
                    let _ = self.receiver.commands.send(MixCommand::Stats);
                }
            }
            // The step has been applied in full: a managed owner is told what changed, and
            // then answered what waited for it.
            self.settle(false);
            self.release_held();
        }
    }

    /// Whether the session is in phase `connected`, as the owner would be told.
    fn is_connected(&self) -> bool {
        self.ending.is_none() && self.managed_phase().0 == VoiceControlPhase::Connected
    }

    /// Answers the owner's `get_call_quality` with the sample it waits for.
    fn sampled(&mut self, sample: Vec<CallQualityV4>) {
        let now = self.snapshot();
        if let Some(owner) = self.owner.as_mut() {
            owner.sampled(sample, &now);
        }
    }

    /// Answers the commands whose acks waited for the share's sound to settle, now that the
    /// state that says how it settled has been written.
    fn release_held(&mut self) {
        let resolved = self.share.take_resolved();
        if resolved == 0 {
            return;
        }
        let now = self.snapshot();
        if let Some(owner) = self.owner.as_mut() {
            owner.release(resolved, &now);
        }
    }

    /// Gives the push-to-talk machine one input and carries out what it says.
    fn tell(&mut self, input: PttInput) {
        let outputs = self.ptt.handle(self.now(), input);
        self.obey(outputs);
    }

    fn obey(&mut self, outputs: Vec<PttOutput>) {
        for output in outputs {
            match output {
                PttOutput::Gate(GateCommand::Open) => {
                    // At once, without waiting for `conchd`: the `started` that the machine
                    // produces with this is queued next, in parallel (issue #970). The track
                    // is unmuted before the gate opens, so that no frame meets a muted track.
                    self.with_track(MicTrack::unmute);
                    self.transmitter.track_lock.reopen();
                    // A press that was released before this loop got to it is a transmission
                    // like any other, but with nothing in it (issue #3750).
                    let released = self.transmitter.stops.waits(Stop::Release);
                    self.transmitter.send(if released {
                        TxCommand::OpenedTooLate
                    } else {
                        TxCommand::Gate(GateCommand::Open)
                    });
                    if matches!(self.destination, Destination::Channel(_)) {
                        self.opening = Some(Opening {
                            answer: None,
                            until: Instant::now() + self.timings.report_wait,
                        });
                    }
                }
                PttOutput::Gate(command) => {
                    // What shuts the gate at once, with no release tail: a reason, and a
                    // change of talk mode.
                    let at_once = matches!(
                        command,
                        GateCommand::ForceShut(_) | GateCommand::TalkMode(_)
                    );
                    self.transmitter.send(TxCommand::Gate(command));
                    if at_once && !self.stopping() {
                        // Nothing is left to send.
                        self.mute_track();
                    }
                }
                PttOutput::Report(TransmitReport::Started) => match self.opening.as_mut() {
                    Some(opening) => {
                        let (answered, answer) = oneshot::channel();
                        self.reports
                            .push_answered(VoiceTransmitState::Started, answered);
                        opening.answer = Some(answer);
                    }
                    None => self.reports.push(VoiceTransmitState::Started),
                },
                PttOutput::Report(TransmitReport::Stopped) => {
                    self.reports.push(VoiceTransmitState::Stopped);
                }
                PttOutput::PressIgnored(reason) => self.out.show(&Event::PressIgnored(reason)),
                PttOutput::Status(status) => {
                    self.out.show(&Event::Own(status));
                    let _ = self
                        .receiver
                        .commands
                        .send(MixCommand::Deafen(status.deafened()));
                }
                PttOutput::Quit => {
                    self.exit.get_or_insert(Ok(()));
                }
            }
        }
    }

    /// `conchd` answered the `started` that is watched, or the watch is over.
    fn on_answer(&mut self, answer: Option<Answer>) {
        let refused = match answer {
            Some(Answer::NoSession) => Ended {
                // As for a room that was deleted: `conchd` decides what follows.
                outcome: Outcome::RoomDeleted,
                reason: "no_session",
                detail: None,
            },
            Some(Answer::Unauthorized) => Ended {
                outcome: Outcome::NotSignedIn,
                reason: "not_signed_in",
                detail: None,
            },
            Some(Answer::Delivered | Answer::Settled) | None => {
                self.opening = None;
                return;
            }
        };
        // `conchd` would not take this transmission as reported. The connection is dropped,
        // which mutes the track and ends the press.
        self.opening = None;
        self.disconnected(refused);
    }

    fn with_track(&self, act: impl FnOnce(&Track<T>)) {
        if let Some(track) = self.live.as_ref().and_then(|live| live.track.as_ref()) {
            act(track);
        }
    }

    /// Mutes the track once no frame can follow the mute into it: a frame the transmit
    /// task is handing over is let finish, and none is handed over after (`TrackLock`).
    fn mute_track(&self) {
        self.transmitter.track_lock.close();
        self.with_track(MicTrack::mute);
    }

    fn show(&mut self, connection: Connection) {
        if self.shown.as_ref() != Some(&connection) {
            let event = Event::Connection(&connection);
            // The two that end the output are not dropped for a reader that fell behind.
            if matches!(connection, Connection::Stopped { .. } | Connection::Closed) {
                self.out.show_last(&event);
            } else {
                self.out.show(&event);
            }
            self.shown = Some(connection);
        }
    }

    fn on_progress(&mut self, progress: Progress<T>) {
        match progress {
            Progress::Ask => {
                self.show(Connection::Connecting);
                let request = self.standing.as_mut().map(Standing::request);
                self.phase = Phase::Establishing(Box::pin(establish(
                    self.client.clone(),
                    Arc::clone(&self.transport),
                    self.destination.clone(),
                    request.unwrap_or_default(),
                    Arc::clone(&self.scrubber),
                    self.share_audio_owner,
                    AttemptLimits {
                        connect: self.timings.connect_limit,
                        publish: self.timings.publish_limit,
                        close: self.timings.close_limit,
                    },
                )));
            }
            Progress::Established(Ok(established)) => {
                self.admitted();
                self.connected(established);
            }
            Progress::Established(Err(failure)) => {
                if !matches!(failure, Failure::Session(_)) {
                    self.admitted();
                }
                // The attempt is over; whatever comes next replaces this.
                self.phase = Phase::Settled;
                match failure {
                    Failure::Session(error)
                        if matches!(self.destination, Destination::Call(_))
                            && !matches!(error.status(), None | Some(500..=599)) =>
                    {
                        let reason = if error.status() == Some(401) {
                            VoiceControlReason::NotSignedIn
                        } else {
                            VoiceControlReason::VoiceNotAllowed
                        };
                        self.ending = Some(Ending::failed(reason));
                        self.exit =
                            Some(Err(Error::Managed("the private call session was refused")));
                    }
                    Failure::Session(error) => match session_outcome(&error) {
                        Some((outcome, reason)) => {
                            // A managed owner is told an invite that withheld voice for what
                            // it is; `join` names it as it always has.
                            if self.owner.is_some() && error.code() == Some("voice_not_allowed") {
                                self.ending.get_or_insert(Ending::failed(
                                    VoiceControlReason::VoiceNotAllowed,
                                ));
                            }
                            self.decide(Ended {
                                outcome,
                                reason,
                                detail: if matches!(self.destination, Destination::Call(_)) {
                                    None
                                } else {
                                    Some(self.session_failure_text(&error))
                                },
                            });
                        }
                        None => {
                            self.ending
                                .get_or_insert(Ending::failed(VoiceControlReason::InternalError));
                            self.exit =
                                Some(Err(if matches!(self.destination, Destination::Call(_)) {
                                    Error::Managed("the private call session failed")
                                } else {
                                    Error::Api(error)
                                }));
                        }
                    },
                    Failure::NoChannelGrant => {
                        self.ending
                            .get_or_insert(Ending::failed(VoiceControlReason::InternalError));
                        self.exit = Some(Err(Error::NoChannelGrant));
                    }
                    Failure::Sdk(error) => self.decide(Ended {
                        outcome: Outcome::ConnectFailed,
                        reason: "connect_failed",
                        // Scrubbed where it was made; once more here, since this text
                        // is written to a managed helper's standard error.
                        detail: Some(self.shown_text(&error)),
                    }),
                }
            }
            Progress::Closed(ended) => {
                self.phase = Phase::Settled;
                match &self.standing {
                    Some(standing) if ended.outcome == Outcome::Displaced => {
                        self.phase = Phase::Displaced(Box::pin(standing.asked()));
                    }
                    _ => self.decide(ended),
                }
            }
            // Only a plain yes brings the client back. Any other answer, and none, is another
            // device's place, or may be: two clients that each came back without one would put
            // each other out in turn, with an older `conchd` for example.
            Progress::Judged(word) => {
                self.phase = Phase::Settled;
                self.decide(Ended {
                    outcome: match word {
                        Word::Current => Outcome::Displaced,
                        Word::Replaced | Word::Unknown | Word::None => Outcome::DuplicateIdentity,
                    },
                    reason: "duplicate_identity",
                    detail: None,
                });
            }
        }
    }

    /// `conchd` gave this run's join a session.
    fn admitted(&mut self) {
        if let Some(standing) = self.standing.as_mut() {
            standing.admitted();
        }
    }

    /// Something came of the question whether this is still the person's device in voice.
    fn on_standing(&mut self, event: standing::Event) {
        let verdict = self.standing.as_mut().and_then(|held| held.on(event));
        match verdict {
            Some(Verdict::GoOn) => self.back(),
            // The connection is left like any other that is over, and the policy stops.
            Some(Verdict::Stop) => self.disconnected(Ended {
                outcome: Outcome::DuplicateIdentity,
                reason: "duplicate_identity",
                detail: None,
            }),
            None => {}
        }
    }

    /// Whether this connection waits for `conchd`'s word and is not one to the user yet.
    fn held(&self) -> bool {
        self.standing.as_ref().is_some_and(Standing::holds)
    }

    /// The connection is there, and nothing holds it back any more: the user is connected,
    /// for the first time on this connection or again. It opens nothing by itself: the
    /// machine wants a fresh press, or in open mode a fresh onset, and every reason of the
    /// user's own or a moderator's stays. Nothing happens while the SDK reconnects, or while
    /// the connection is held: this is called again when either is over.
    fn back(&mut self) {
        if self.held() {
            return;
        }
        let Some(live) = self.live.as_mut() else {
            return;
        };
        if live.reconnecting_since.is_some() {
            return;
        }
        let first = !std::mem::replace(&mut live.shown, true);
        let renewed = std::mem::take(&mut live.renewed);
        // A republish that failed leaves no track to send on, and is reported nowhere else.
        // While the SDK reconnects once more it proves nothing.
        let gone = renewed
            && live.room.is_connected()
            && live
                .track
                .as_ref()
                .is_some_and(|track| !track.is_published());
        if gone {
            self.withdraw_microphone();
        }
        self.show(Connection::Connected);
        // Only now, with the track muted: until this the machine answers a press with "not
        // connected". A republished track was muted and disabled before this: the SDK
        // reports the republish first, and events are handled in order.
        self.tell(PttInput::Connected(true));
        if first {
            // A share's sound refused while not connected is not kept: it is off now, and the
            // owner asks again.
            self.share.connected();
        }
        if renewed {
            let connected = self.is_connected();
            let link = share_link::<T>(self.live.as_ref(), connected);
            self.share.reconnected(&link);
            // What the reconnect put off, or a publish that failed before it.
            self.mend_microphone();
        }
    }

    /// A room was joined and its track, if it has one, is published and muted.
    fn connected(&mut self, established: Established<T>) {
        let Established {
            room,
            events,
            mic,
            can_publish,
            identity,
            companion,
        } = established;
        self.tell(PttInput::PublishGrant(can_publish));
        let track = mic.map(|(track, feed)| {
            self.attach(feed);
            track
        });
        self.policy.connected(self.now());
        self.live = Some(Live {
            room,
            events: Watched::new(events, self.transmitter.stops.clone(), stops::of_sdk),
            track,
            mic_allowed: can_publish,
            withdrawn: false,
            identity,
            companion,
            tracks: BTreeMap::new(),
            reconnecting_since: None,
            shown: false,
            renewed: false,
            ignored_a_track: false,
        });
        self.phase = Phase::Settled;
        // A rejoin is made without a press, like the SDK's own reconnect.
        if let Some(standing) = self.standing.as_mut()
            && standing.rejoined()
        {
            standing.ask();
        }
        self.back();
    }

    /// Hands the transmit task the audio source of a track that was published and muted.
    fn attach(&mut self, feed: Feed<T>) {
        // The first time a session allows publishing, and never again: a microphone
        // opened once stays open across reconnections, and is replaced only by a switch.
        if self.mic == Mic::NotOpened {
            self.open_microphone();
        }
        self.transmitter.track_lock.on_close(feed.leave_handle());
        self.transmitter.send(TxCommand::Attach(feed));
    }

    /// The server changed whether this participant may publish the microphone, or changed
    /// something else and says so again.
    fn microphone_permission(&mut self, allowed: bool) {
        let Some(live) = self.live.as_mut() else {
            return;
        };
        live.mic_allowed = allowed;
        if !allowed {
            self.withdraw_microphone();
        }
        self.mend_microphone();
    }

    /// Nothing may be sent on the microphone's track any more, though the connection stays:
    /// the gate is forced shut and the track muted at once, and its audio source let go of.
    fn withdraw_microphone(&mut self) {
        self.tell(PttInput::PublishGrant(false));
        self.transmitter.send(TxCommand::Detach);
        if let Some(live) = self.live.as_mut() {
            live.withdrawn = true;
        }
        if let Some(mending) = self.mending.as_mut() {
            mending.overtaken = true;
        }
    }

    /// Brings the microphone's track in line with the permission: a withdrawn one is
    /// unpublished, since the SDK keeps a local track the server closed (and would publish it
    /// again after a full reconnect), and where publishing is allowed and there is no track,
    /// one is published and muted. One such piece of work at a time, and none while the SDK
    /// reconnects, when it republishes tracks itself: called again when either is over.
    fn mend_microphone(&mut self) {
        if self.mending.is_some() || self.stopping() {
            return;
        }
        let Some(live) = self.live.as_mut() else {
            return;
        };
        if live.reconnecting_since.is_some() || !live.room.is_connected() {
            return;
        }
        let old = if live.withdrawn {
            live.track.take()
        } else {
            None
        };
        let publishing =
            (live.mic_allowed && live.track.is_none()).then(|| live.room.publish_microphone());
        if old.is_none() && publishing.is_none() {
            return;
        }
        let limit = self.timings.publish_limit;
        let (answer, done) = oneshot::channel();
        tokio::spawn(async move {
            let work = async {
                if let Some(old) = old {
                    old.unpublish().await;
                }
                let Some(publishing) = publishing else {
                    return Ok(None);
                };
                let (track, feed) = publishing.await?;
                // Straight after the publish, which left the track enabled.
                track.mute();
                Ok(Some((track, feed)))
            };
            let result = tokio::time::timeout(limit, work).await.unwrap_or_else(|_| {
                Err(SdkError::scrubbed(format!(
                    "publishing the microphone took longer than {} s",
                    limit.as_secs_f32()
                )))
            });
            // Nobody waits any more, since the connection is over or being left.
            if let Err(Ok(Some((track, _feed)))) = answer.send(result) {
                let _ = tokio::time::timeout(limit, track.unpublish()).await;
            }
        });
        self.mending = Some(Mending {
            done,
            overtaken: false,
        });
    }

    /// The microphone's track was unpublished or published again, or could not be.
    fn on_mended(&mut self, result: Mended<T>) {
        let overtaken = self.mending.take().is_some_and(|mending| mending.overtaken);
        let Some(live) = self.live.as_mut() else {
            return;
        };
        match result {
            Ok(Some((track, feed))) => {
                live.track = Some(track);
                live.withdrawn = overtaken;
                if !overtaken {
                    // Muted, and its source in place: only now may a press open the gate.
                    self.attach(feed);
                    self.tell(PttInput::PublishGrant(true));
                    return;
                }
            }
            Ok(None) => {}
            Err(error) => {
                log::warn!(
                    "listening only: the microphone could not be published again: {}",
                    self.shown_text(&error)
                );
                if !overtaken {
                    // Not tried over and over: the next change or reconnect tries again.
                    return;
                }
            }
        }
        self.mend_microphone();
    }

    /// Opens the microphone `input` names and hands it to the transmit task. One that cannot
    /// be opened, or that there is none of, leaves the session with no microphone: nothing
    /// else is opened in its place.
    fn open_microphone(&mut self) {
        self.open_microphone_as(true);
    }

    /// As [`Session::open_microphone`]. When `present` is false the microphone opened is
    /// not yet taken to be there: the machine is told so by the transmit task's word on
    /// its first frame, or on its having none (a switch, §20.5).
    fn open_microphone_as(&mut self, present: bool) {
        self.open_microphone_with(present, false);
    }

    /// As [`Session::open_microphone_as`]; `retrying` when this is a try at a microphone
    /// that was not there ([`MicRetry`]), whose failure to open was shown the first time.
    fn open_microphone_with(&mut self, present: bool, retrying: bool) {
        let Some(name) = self.input.opened_as() else {
            // A name nothing is opened for: no microphone, and none other in its place.
            self.mic = Mic::Unavailable;
            return;
        };
        let opened = (self.open_mic)(name);
        self.mic_watch = match &opened {
            Ok(Some(mic)) => mic.watch(),
            Ok(None) | Err(_) => None,
        };
        match opened {
            Ok(Some(mic)) if present => {
                self.transmitter.send(TxCommand::Microphone(mic));
                self.mic = Mic::Open;
                self.tell(PttInput::Microphone(true));
            }
            Ok(Some(mic)) => {
                self.transmitter.send(TxCommand::SwitchedMicrophone(mic));
                self.mic = Mic::Open;
            }
            Ok(None) => self.mic = Mic::Unavailable,
            Err(error) => {
                self.mic = Mic::Unavailable;
                // A stream that could not be made now may be made later: it is tried again.
                self.mic_retry.due_after(Instant::now(), &self.timings);
                if retrying {
                    return;
                }
                // A managed helper names no device in anything it writes (§20.7), and an
                // opener's error may hold the name: it is told in words of this program's
                // own. `join` shows its own person why their microphone did not open.
                let detail = if self.owner.is_some() {
                    MICROPHONE_NOT_OPENED.to_owned()
                } else {
                    self.shown_text(&error)
                };
                self.out.show(&Event::Microphone { detail });
            }
        }
    }

    /// An error's text as it is shown in the status: with the login token, the join tokens
    /// and room names of recent connections and anything shaped like a signed token
    /// replaced, and on one line. The text of an error of `conchd`'s is partly `conchd`'s
    /// own words, or those of whatever answered in its place; the API crate keeps its own
    /// secrets out of them and bounds their length, and cannot know these values.
    fn shown_text(&self, error: &dyn std::fmt::Display) -> String {
        self.scrubber.scrub_line(&error.to_string())
    }

    /// What is shown for a session request that failed: the error, with the note on stored
    /// logins when the connection failed or the request timed out without an answer.
    fn session_failure_text(&self, error: &ApiError) -> String {
        match (error, &self.unreachable_note) {
            (ApiError::Connect { .. } | ApiError::Timeout, Some(note)) => {
                self.shown_text(&format!("{error} ({note})"))
            }
            _ => self.shown_text(error),
        }
    }

    /// Asks the connection policy what follows, and does it.
    fn decide(&mut self, ended: Ended) {
        let step = self
            .policy
            .next(self.now(), ended.outcome, (self.timings.jitter)());
        match step {
            NextStep::Stop { message, exit_code } => {
                self.show(Connection::Stopped { reason: message });
                // For a managed owner: the reason, in the protocol's words.
                let reason = VoiceControlReason::from_word(ended.reason)
                    .filter(|reason| reason.is_failure())
                    .unwrap_or(VoiceControlReason::InternalError);
                self.ending.get_or_insert(Ending::failed(reason));
                self.exit = Some(Err(Error::Stopped { message, exit_code }));
            }
            NextStep::AskNow => {
                self.show(Connection::Waiting {
                    reason: ended.reason,
                    detail: ended.detail,
                    retry_in: Duration::ZERO,
                });
                self.phase = Phase::Ask(None);
            }
            NextStep::RetryAfter(wait) => {
                let wait = wait / self.timings.wait_divisor.max(1);
                self.show(Connection::Waiting {
                    reason: ended.reason,
                    detail: ended.detail,
                    retry_in: wait,
                });
                self.phase = Phase::Ask(Some(Instant::now() + wait));
            }
        }
    }

    fn on_sdk(&mut self, event: Option<SdkEvent>) {
        match event {
            Some(SdkEvent::Republished) => {
                // Before anything else: the SDK has just enabled the track again, muted or
                // not. Muting tells LiveKit about the new publication; disabling is what
                // stops a track that was muted already.
                self.mute_track();
                self.with_track(MicTrack::disable);
                // The SDK republishes inside its own reconnect, when the gate is already
                // forced shut. Should it ever do so at another time, a press in progress
                // would go on against a track that sends nothing while the status says
                // "talking". The press is ended instead, as for a lost connection: it is
                // reported as stopped and the key must be pressed again.
                let reconnecting = self
                    .live
                    .as_ref()
                    .is_some_and(|live| live.reconnecting_since.is_some());
                if !reconnecting && self.ptt.transmission_under_way() {
                    self.tell(PttInput::Connected(false));
                    self.tell(PttInput::Connected(true));
                }
            }
            Some(SdkEvent::Reconnecting) => {
                let began = match self.live.as_mut() {
                    Some(live) if live.reconnecting_since.is_none() => {
                        live.reconnecting_since = Some(Instant::now());
                        true
                    }
                    _ => false,
                };
                if began {
                    self.show(Connection::Reconnecting);
                    // Not connected from this moment: the gate is forced shut.
                    self.tell(PttInput::Connected(false));
                    // And the share's captures close; its track and request are kept for
                    // this room.
                    self.share.reconnecting();
                    // A track published into the interruption may not have survived it.
                    if let Some(mending) = self.mending.as_mut() {
                        mending.overtaken = true;
                    }
                }
            }
            // LiveKit has taken a connection the SDK made anew, and may have put another
            // device of the person's out for it.
            Some(SdkEvent::Restarted) => {
                // The gate is shut since `Reconnecting`. Should the SDK ever say this at
                // another time, it is shut now.
                self.tell(PttInput::Connected(false));
                if let Some(standing) = self.standing.as_mut() {
                    standing.ask();
                }
            }
            Some(SdkEvent::Reconnected) => {
                if let Some(live) = self.live.as_mut() {
                    live.reconnecting_since = None;
                    live.renewed = true;
                    self.back();
                }
            }
            // The share's track, never the microphone's: its own mute is applied again.
            Some(SdkEvent::ShareRepublished) => self.share.republished(),
            // This participant's permission changed: if the microphone's was taken back the
            // gate is forced shut, and if the share's grant was, its track is unpublished here
            // and its captures close. Each is judged by its own word and leaves the other
            // alone: a share or a camera that comes or goes does not end a transmission.
            Some(SdkEvent::PermissionChanged {
                microphone,
                share_audio,
            }) => {
                self.microphone_permission(microphone);
                self.share.permission_changed(share_audio);
            }
            Some(SdkEvent::TrackSubscribed {
                speaker,
                voice,
                track,
                frames,
            }) => {
                let Some(live) = self.live.as_mut() else {
                    return;
                };
                if speaker == live.identity {
                    // This client's own audio is never in its own mix.
                    return;
                }
                // From the identity as it came: a label is for showing.
                let voice = voice.then(|| principal_of(&speaker)).flatten();
                let speaker = speaker_label(&speaker);
                let of_speaker = live.tracks.values().filter(|s| **s == speaker).count();
                if live.tracks.len() >= MAX_TRACKS || of_speaker >= MAX_TRACKS_PER_SPEAKER {
                    // `frames` is dropped here, which ends the task that was reading the
                    // track.
                    if !live.ignored_a_track {
                        live.ignored_a_track = true;
                        log::warn!(
                            "ignoring further audio tracks: at most {MAX_TRACKS} are mixed, \
                             and {MAX_TRACKS_PER_SPEAKER} of one speaker"
                        );
                    }
                    return;
                }
                live.tracks.insert(track.clone(), speaker.clone());
                self.out.show(&Event::Track {
                    speaker: &speaker,
                    subscribed: true,
                });
                let _ = self.receiver.commands.send(MixCommand::Add {
                    speaker,
                    voice,
                    track,
                    frames,
                });
            }
            Some(SdkEvent::TrackUnsubscribed { track }) => {
                let speaker = self
                    .live
                    .as_mut()
                    .and_then(|live| live.tracks.remove(&track));
                if let Some(speaker) = speaker {
                    self.out.show(&Event::Track {
                        speaker: &speaker,
                        subscribed: false,
                    });
                    let _ = self.receiver.commands.send(MixCommand::Remove { track });
                }
            }
            Some(SdkEvent::Disconnected(reason)) => {
                if matches!(self.destination, Destination::Call(_)) {
                    match reason {
                        DisconnectReason::RoomDeleted => {
                            self.ending = Some(Ending::stopped(VoiceControlReason::Left));
                            self.exit = Some(Ok(()));
                            return;
                        }
                        DisconnectReason::ParticipantRemoved => {
                            self.ending = Some(Ending::failed(VoiceControlReason::VoiceRemoved));
                            self.exit = Some(Err(Error::Managed("removed from the private call")));
                            return;
                        }
                        _ => {}
                    }
                }
                let (mut outcome, reason) = disconnect_outcome(reason);
                // Another connection of the person's came after this one: a device they moved
                // to, or one they left behind whose SDK reconnected. `conchd` knows which
                // (`Phase::Displaced`).
                if outcome == Outcome::DuplicateIdentity && self.standing.is_some() {
                    outcome = Outcome::Displaced;
                }
                self.disconnected(Ended {
                    outcome,
                    reason,
                    detail: None,
                });
            }
            None => self.disconnected(Ended {
                outcome: Outcome::ConnectionLost,
                reason: "connection_lost",
                detail: None,
            }),
        }
    }

    /// The connection is over, by the SDK's word or by this loop's own decision. It is left
    /// (which is quick unless the SDK was still reconnecting), and then the policy decides.
    fn disconnected(&mut self, ended: Ended) {
        if self.live.is_none() {
            return;
        }
        // While the track is still at hand: the gate is forced shut and the track muted.
        self.tell(PttInput::Connected(false));
        // The share's captures close, and nothing of its request is kept for the next
        // connection.
        self.share.disconnected();
        self.mending = None;
        if let Some(standing) = self.standing.as_mut() {
            standing.end();
        }
        let Some(live) = self.live.take() else {
            return;
        };
        for speaker in live.tracks.values() {
            self.out.show(&Event::Track {
                speaker,
                subscribed: false,
            });
        }
        self.transmitter.send(TxCommand::Detach);
        let _ = self.receiver.commands.send(MixCommand::Clear);
        let limit = self.timings.close_limit;
        self.phase = Phase::Closing(
            Box::pin(async move {
                let _ = tokio::time::timeout(limit, live.room.close()).await;
            }),
            ended,
        );
    }

    /// `conchd`'s presence socket said a moderator removed this person from voice only
    /// (issue #1409). The room, if one is joined, is left; either way the policy stops the
    /// client with the reason, and nothing asks for the session `conchd` would grant.
    ///
    /// Not joined, the phase is left as it is: the outcome is a stop, so the loop ends on
    /// it, and the shutdown drains what the phase holds, a room still closing after the
    /// SDK's own disconnect for the kick, or an attempt under way, as it does for `quit`.
    /// Replacing the phase here would drop that close half way (#1458 review).
    fn voice_removed(&mut self) {
        let ended = Ended {
            outcome: Outcome::VoiceRemoved,
            reason: "voice_removed",
            detail: None,
        };
        if self.live.is_some() {
            self.disconnected(ended);
        } else {
            debug_assert!(
                ended.outcome.stops(),
                "a non-stop would need the phase reset"
            );
            self.decide(ended);
        }
    }

    fn on_transmit(&mut self, event: TxEvent) {
        match event {
            TxEvent::GateShut { limit_reached } => {
                // A release mutes: the gate has shut, release tail included.
                // Leave's detached feed is its mute; a synchronous SDK call cannot delay it.
                if !self.stopping() {
                    self.mute_track();
                }
                if limit_reached && let Some(deadline) = self.ptt.deadline() {
                    // The gate has forwarded as much audio as one press may transmit. Its
                    // clock is the audio itself, and it runs a few milliseconds ahead of
                    // the timer behind the machine's deadline. The machine is told in its
                    // own terms, a tick at that deadline, so that it holds the reason (and
                    // shows it) exactly as when its own timer is the first to notice.
                    let outputs = self.ptt.handle(deadline.max(self.now()), PttInput::Tick);
                    self.obey(outputs);
                }
                self.tell(PttInput::GateShut);
            }
            // About the microphone in use, if it is: one about a microphone a switch closed,
            // still on its way, is about nothing the gate can send from.
            TxEvent::Microphone { present, changes } => {
                if self.transmitter.is_current_microphone(changes) {
                    // A microphone that is there needs no other try; one that has nothing to
                    // give is opened again if it still has nothing by then (issue #3355).
                    if present {
                        if self.mic_retry.tries > 0 {
                            self.log_microphone(&back_line(self.mic_retry.tries));
                        }
                        self.mic_retry.at = None;
                    } else if self.mic == Mic::Open && !self.stopping() {
                        self.mic_retry.due_after(Instant::now(), &self.timings);
                    }
                    self.tell(PttInput::Microphone(present));
                }
            }
            TxEvent::MicrophoneWaitingForFrames { changes } => {
                if self.transmitter.is_current_microphone(changes) {
                    self.mic_retry.at = None;
                }
            }
            TxEvent::MicrophoneSteady { changes } => {
                if self.transmitter.is_current_microphone(changes) {
                    self.mic_retry.reset();
                }
            }
            TxEvent::MicrophoneClosed { .. } => {}
            // Open mode: the level detector's word, for the machine to decide on, if it was
            // made after the detector's last restart. One made before it (quiet, or an onset,
            // on its way when a reason ended) is stale: passed on, quiet and an onset would
            // open the gate on the reason's ending itself.
            TxEvent::Sound { sounding, restarts } => {
                if self.transmitter.is_current(restarts) {
                    self.tell(PttInput::Sound(sounding));
                }
            }
        }
    }

    fn on_input(&mut self, input: Option<Input>) {
        if matches!(input, Some(Input::Line(_) | Input::UnknownLine)) {
            // On a terminal the line was echoed under the status, which is drawn anew.
            self.out.typed_line();
        }
        match input {
            Some(Input::Line(LineCommand::Quit)) => {
                self.exit.get_or_insert(Ok(()));
            }
            Some(Input::Line(command)) => self.tell(PttInput::Line(command)),
            Some(Input::UnknownLine) => self.out.show(&Event::UnknownCommand),
            // The key device is one more source of presses for the same machine.
            Some(Input::Key(event)) => self.tell(PttInput::Key(event)),
            Some(Input::KeyDevice(state)) => {
                // The machine first: a device that went away is a release, and the gate
                // does not wait for a line to be written.
                self.tell(PttInput::KeyDevice(state.is_ready()));
                self.key_state = Some(state);
                let device = self.key_device.as_deref().unwrap_or_default();
                self.out.show(&Event::KeyDevice { device, state });
            }
            Some(Input::Signal) if self.owner.is_some() => {
                self.begin_stopping(VoiceControlReason::Signal);
            }
            Some(Input::Signal) => {
                self.exit.get_or_insert(Ok(()));
            }
            Some(Input::Control(control)) => self.on_control(control),
            Some(Input::SwitchDevices(switch)) => self.switch_devices(switch),
            Some(Input::OwnerLost) => self.begin_stopping(VoiceControlReason::OwnerLost),
            // A managed helper's inputs end only with its owner.
            Some(Input::Eof) | None if self.owner.is_some() => {
                self.inputs_open = false;
                self.begin_stopping(VoiceControlReason::OwnerLost);
            }
            Some(Input::Eof) | None => {
                self.inputs_open = false;
                self.exit.get_or_insert(Ok(()));
            }
        }
    }

    /// A command of the managed owner's. Each with an id is answered once, after the state
    /// its effect changed.
    fn on_control(&mut self, control: Control) {
        match control {
            Control::SetMute { id, muted } => self.set_state(id, ShutReason::Muted, muted),
            Control::SetDeafen { id, deafened } => {
                self.set_state(id, ShutReason::Deafened, deafened);
            }
            Control::GetState { id } => {
                if self.owner.as_ref().is_some_and(Owner::holding) {
                    // Behind a held ack: the state and the ack are written in their turn.
                    let now = self.snapshot();
                    if let Some(owner) = self.owner.as_mut() {
                        owner.answer_state(&now, id);
                    }
                } else {
                    self.settle(true);
                    self.ack(id, None);
                }
            }
            Control::SetShareAudio { id, request } => {
                if self.stopping() {
                    self.ack(id, Some(VoiceControlErrorCode::Stopping));
                    return;
                }
                let connected = self.is_connected();
                let link = share_link::<T>(self.live.as_ref(), connected);
                let answer = self.share.request(request, &link);
                self.settle(false);
                // What waited before this command is answered before it.
                self.release_held();
                match answer {
                    ShareAnswer::Now => self.ack(id, None),
                    ShareAnswer::Held => {
                        if let Some(owner) = self.owner.as_mut() {
                            owner.hold(id);
                        }
                    }
                }
            }
            // The share's own mute, and nothing else: the microphone, the machine and the
            // captures are left as they are.
            Control::SetShareAudioMute { id, muted } => {
                if self.stopping() {
                    self.ack(id, Some(VoiceControlErrorCode::Stopping));
                    return;
                }
                self.share.set_mute(muted);
                self.settle(false);
                self.ack(id, None);
            }
            Control::Leave { id } => {
                self.leave_asked = true;
                self.begin_stopping(VoiceControlReason::Left);
                self.settle(false);
                self.ack(id, None);
            }
            Control::SetDevices { id, switch } => {
                if self.stopping() {
                    self.ack(id, Some(VoiceControlErrorCode::Stopping));
                    return;
                }
                self.switch_devices(switch);
                self.settle(false);
                self.ack(id, None);
            }
            Control::SetTalkMode { id, talk_mode } => {
                if self.stopping() {
                    self.ack(id, Some(VoiceControlErrorCode::Stopping));
                    return;
                }
                // The machine's own input: the same mode again changes nothing; another one
                // cuts what was being sent at once and mutes the track (`obey`), and only a
                // fresh press, or a fresh onset, sends after it.
                self.tell(PttInput::TalkMode(talk_mode));
                self.settle(false);
                self.ack(id, None);
            }
            // How loud people are played, connected or not. No state says it.
            Control::SetVolumes(set) => {
                if self.stopping() {
                    self.ack(set.id, Some(VoiceControlErrorCode::Stopping));
                    return;
                }
                let id = set.id;
                let _ = self.receiver.commands.send(MixCommand::SetVolumes(set));
                self.ack(id, None);
            }
            Control::GetCallQuality { id } => {
                if self.stopping() {
                    self.ack(id, Some(VoiceControlErrorCode::Stopping));
                    return;
                }
                if self.owner.as_ref().is_some_and(Owner::sampling) {
                    self.ack(id, Some(VoiceControlErrorCode::Invalid));
                    return;
                }
                let read = self.live.as_ref().map(|live| || live.room.call_stats());
                match self.quality.ask(read) {
                    Asked::Reading => {
                        if let Some(owner) = self.owner.as_mut() {
                            owner.hold_quality(id);
                        }
                    }
                    Asked::Nothing => self.ack(id, None),
                }
            }
            Control::Refused { id, code } => self.ack(id, Some(code)),
            Control::Fatal { code } => {
                let now = self.snapshot();
                // The owner sent what cannot be acted on: the session fails for it,
                // whatever it was doing, and the next state the owner is told is the failed
                // one (`settle` writes nothing more).
                self.ending = Some(Ending::failed(VoiceControlReason::ProtocolError));
                self.shut_now();
                if let Some(owner) = self.owner.as_mut() {
                    owner.protocol_error(code, &now);
                }
                self.exit = Some(Err(Error::Managed(PROTOCOL_ERROR)));
            }
        }
    }

    /// `set_mute` or `set_deafen`: the machine's own toggle, given only when its state
    /// differs from the one wanted, so that a second command changes nothing. Inside the
    /// loop, so that a key pressed at the same moment is applied in order with it.
    fn set_state(&mut self, id: i64, reason: ShutReason, wanted: bool) {
        if self.stopping() {
            self.ack(id, Some(VoiceControlErrorCode::Stopping));
            return;
        }
        if self.ptt.status().blocked.contains(reason) != wanted {
            let toggle = if reason == ShutReason::Muted {
                LineCommand::Mute
            } else {
                LineCommand::Deafen
            };
            self.tell(PttInput::Line(toggle));
        }
        self.settle(false);
        self.ack(id, None);
    }

    /// Uses this microphone and these speakers from now on (`docs/design/tui-voice.md`
    /// §20.5). A side left out, or naming the device in use, is left alone. Nothing here
    /// falls back to another device: one that cannot be opened, or is not there, is
    /// unavailable until it is there. Once the session is on its way out, nothing is opened.
    fn switch_devices(&mut self, switch: DeviceSwitch) {
        if self.stopping() || self.exit.is_some() {
            return;
        }
        if let Some(input) = switch.input {
            self.switch_microphone(Device::switched(&input));
        }
        if let Some(output) = switch.output {
            self.switch_speakers(Device::switched(&output));
        }
    }

    /// Closes the microphone and opens `name` in its place; before the microphone is first
    /// opened, only keeps the name for when it is.
    fn switch_microphone(&mut self, name: Device) {
        if name == self.input {
            return;
        }
        self.input = name;
        // Another microphone: whatever was tried for the last one is not owed to this one.
        self.mic_retry.reset();
        match self.mic {
            // Listen-only, or not yet connected: what is opened when publishing is first
            // allowed is the new name. Or closed as the session ends: nothing is opened.
            Mic::NotOpened | Mic::Closed => return,
            Mic::Open | Mic::Unavailable => {}
        }
        // What was being sent ends here, with no release tail, by the path every reason
        // takes: the machine forces the gate shut and the track is muted at once
        // (`mute_track`), so no frame of either microphone reaches the track after this.
        // Its `stopped` follows the gate's word, after the mute. Once the new microphone is
        // there the reason ends, and a held key must be pressed again, or in open mode the
        // detector, started sounding, must hear quiet and a fresh onset: the switch itself
        // opens nothing.
        self.tell(PttInput::Microphone(false));
        // The transmit task takes its commands in order: the old stream is closed before
        // the new one is handed to it. The new one is no microphone to the machine until
        // the task has had a frame of it (`TxEvent::Microphone`): one that is not there is
        // unavailable from now, in the state written before the switch is answered, and one
        // that is there is a moment later.
        self.transmitter.send(TxCommand::CloseMicrophone);
        self.mic = Mic::Unavailable;
        self.open_microphone_as(false);
    }

    /// When the next try at a microphone that is not there is due: never once the session
    /// is ending, nor for a microphone that is not open or was closed.
    fn mic_retry_at(&self) -> Option<Instant> {
        if self.stopping() || !matches!(self.mic, Mic::Open | Mic::Unavailable) {
            return None;
        }
        self.mic_retry.at
    }

    /// A try at a microphone that has had nothing to give (issue #3355): its stream is
    /// closed and the same name opened again, by the path a switch takes, so the gate is
    /// shut and the new stream is no microphone to the machine until the transmit task has
    /// read a frame. If it opens, that task also reports losses and stalls. An open failure
    /// schedules another try here. The user's mute and the name chosen are not touched.
    fn retry_microphone(&mut self) {
        self.mic_retry.at = None;
        if self.stopping() || !matches!(self.mic, Mic::Open | Mic::Unavailable) {
            return;
        }
        self.mic_retry.tries = self.mic_retry.tries.saturating_add(1);
        if MicRetry::is_logged(self.mic_retry.tries) {
            let before = match (&self.mic_watch, self.mic) {
                (Some(watch), _) => Before::Stream(watch()),
                (None, Mic::Open) => Before::Unknown,
                (None, _) => Before::NotOpened,
            };
            self.log_microphone(&retry_line(self.mic_retry.tries, before));
        }
        self.tell(PttInput::Microphone(false));
        if self.mic == Mic::Open {
            self.transmitter.send(TxCommand::CloseMicrophone);
        }
        self.mic = Mic::Unavailable;
        self.open_microphone_with(false, true);
        if self.mic == Mic::Unavailable {
            self.mic_retry.due_after(Instant::now(), &self.timings);
        }
    }

    /// Logs a line about the tries at the microphone. A managed helper's owner sees only
    /// `capture`, and keeps these lines for whoever looks into a microphone that stays away
    /// (issue #3419), so there they are warnings, which are always written; at a terminal
    /// the status already says "no microphone". A run logs at most [`MIC_LINES`] of them.
    fn log_microphone(&mut self, line: &str) {
        let Some(line) = self.mic_lines.next(line) else {
            return;
        };
        let level = if self.owner.is_some() {
            log::Level::Warn
        } else {
            log::Level::Info
        };
        // No name: names are never logged (tui-voice.md §20.7).
        log::log!(level, "{line}");
    }

    /// Opens the speakers `name` names and plays the mix to them from now on; the old ones
    /// are closed. The gate is not touched.
    fn switch_speakers(&mut self, name: Device) {
        if name == self.output {
            return;
        }
        self.output = name;
        self.speaker_retry = None;
        let opened = self.open_chosen_speakers(0);
        let speakers = opened.unwrap_or_else(|| {
            // The opener's error is not repeated: it may hold the name, and no name is
            // logged (§20.7).
            log::warn!("{SPEAKERS_NOT_OPENED}");
            Box::new(receive::NoSpeakers)
        });
        self.replace_speakers(speakers);
    }

    /// Opens only the chosen device. If PipeWire cannot open it, try again after a wait.
    fn open_chosen_speakers(&mut self, failed_retries: u32) -> Option<BoxedSink> {
        let name = self.output.opened_as()?;
        let opened = (self.open_sink)(name).ok();
        if cfg!(target_os = "linux") && opened.is_none() {
            self.speaker_retry = Some(SpeakerRetry {
                at: Instant::now() + receive::speaker_retry_wait(failed_retries),
                failed_retries,
            });
        }
        opened
    }

    fn retry_speakers(&mut self) {
        if let Some(retry) = self.speaker_retry.take()
            && let Some(speakers) =
                self.open_chosen_speakers(retry.failed_retries.saturating_add(1))
        {
            self.replace_speakers(speakers);
        }
    }

    fn replace_speakers(&mut self, speakers: BoxedSink) {
        let playback = if speakers.playing() {
            Playback::On
        } else {
            Playback::Unavailable
        };
        self.receiver.replace_speakers(speakers);
        self.set_playback(playback);
    }

    /// The mix task's word on whether the speakers are playing, if it is about those in use.
    fn on_playing(&mut self, said: Playing) {
        if self.receiver.is_current(said) {
            self.set_playback(if said.playing {
                Playback::On
            } else {
                Playback::Unavailable
            });
        }
    }

    fn set_playback(&mut self, now: Playback) {
        let was = std::mem::replace(&mut self.playback, now);
        match (was, now) {
            (Playback::On, Playback::Unavailable) => {
                log::info!("the speakers are not playing: nothing is heard until they are back");
            }
            (Playback::Unavailable, Playback::On) => log::info!("the speakers are playing"),
            _ => {}
        }
    }

    /// Whether a managed helper is on its way out: leaving, failing, or closing a
    /// connection that ended for a reason the policy stops on.
    fn stopping(&self) -> bool {
        self.ending.is_some()
            || self.exit.is_some()
            || self.leave_deadline.is_some()
            || matches!(&self.phase, Phase::Closing(_, ended) if ended.outcome.stops())
    }

    /// Leave, the owner gone, or a signal: the gate shuts at once, with no release tail,
    /// and the loop ends. A connection that is closing because of something the policy
    /// stops on keeps that reason: the session is failing already.
    fn begin_stopping(&mut self, reason: VoiceControlReason) {
        self.leave_deadline
            .get_or_insert_with(|| Instant::now() + ROOM_LIMIT);
        self.owner_lost |= reason == VoiceControlReason::OwnerLost;
        if self.ending.is_none() {
            match &self.phase {
                Phase::Closing(_, ended) if ended.outcome.stops() => {
                    let ended = ended.clone();
                    self.decide(ended);
                }
                _ => self.ending = Some(Ending::stopped(reason)),
            }
        }
        self.shut_now();
        self.exit.get_or_insert(Ok(()));
    }

    /// Nothing more is sent from this moment: the machine is told the connection is gone,
    /// which forces the gate shut with no release tail, and the track is muted.
    fn shut_now(&mut self) {
        let deadline = *self
            .leave_deadline
            .get_or_insert_with(|| Instant::now() + ROOM_LIMIT);
        // Stop every capture route before a track call or any later wait: the closed track
        // lock and detached feed keep an SDK re-enable or republish from supplying frames.
        // Admission closes here. An SDK enqueue already in its first poll completes
        // before the lock finishes closing and its source is flushed off-thread.
        self.transmitter.track_lock.close_for_leave();
        self.transmitter.send(TxCommand::Detach);
        self.transmitter.send(TxCommand::CloseMicrophone);
        // The share's track is silenced and its captures begin to close at once; leaving
        // waits for them before it says the share's sound is off.
        self.share.leave();
        // A microphone track being published again is let go of: its task takes it back.
        self.mending = None;
        // Do not make a synchronous SDK mute or disable here: the send gates are already
        // closed, and such a call could consume more than the deadline taken above.
        if let Some(track) = self.live.as_ref().and_then(|live| live.track.clone()) {
            silence_microphone(track, deadline);
        }
        self.tell(PttInput::Connected(false));
        // Muting an already-muted track does not disable it; Leave must cover that state too.
        // The closed track lock and detached feed are the cutoff. A synchronous SDK mute
        // or disable here could overrun the one Leave deadline.
    }

    fn ack(&mut self, id: i64, refusal: Option<VoiceControlErrorCode>) {
        if let Some(owner) = self.owner.as_mut() {
            owner.ack(id, refusal);
        }
    }

    /// Tells a managed owner the state if it changed since the owner was last told, or
    /// whatever it is if `force`.
    fn settle(&mut self, force: bool) {
        // After a protocol_error, the failed state is the next thing written (§5, rule 5).
        let failing = self
            .ending
            .is_some_and(|ending| ending.reason == VoiceControlReason::ProtocolError);
        if self.owner.is_none() || failing {
            return;
        }
        let snapshot = self.snapshot();
        if let Some(owner) = self.owner.as_mut() {
            owner.state(&snapshot, force);
        }
    }

    /// The state a managed owner is shown, as the loop has it now.
    fn snapshot(&self) -> Snapshot {
        let (phase, reason, retry_in) = self.managed_phase();
        self.snapshot_in(phase, reason, retry_in)
    }

    fn snapshot_in(
        &self,
        phase: VoiceControlPhase,
        reason: Option<VoiceControlReason>,
        retry_in: Option<Duration>,
    ) -> Snapshot {
        let status = self.ptt.status();
        let capture = match self.mic {
            Mic::Open if status.blocked.contains(ShutReason::NoMicrophone) => Capture::Unavailable,
            Mic::Open => Capture::On,
            Mic::Unavailable => Capture::Unavailable,
            Mic::NotOpened | Mic::Closed => Capture::Off,
        };
        let key = match (&self.key_device, self.key_state) {
            (None, _) => KeyView::NotConfigured,
            (Some(_), None) => KeyView::Unknown,
            (Some(_), Some(state)) => KeyView::State {
                state,
                talk: self.talk_key,
            },
        };
        let playback = match self.playback {
            Playback::On => VoiceControlPlayback::On,
            Playback::Unavailable => VoiceControlPlayback::Unavailable,
            Playback::Off => VoiceControlPlayback::Off,
        };
        Snapshot::new(phase, reason, retry_in, capture, status, key)
            .with_playback_and_mode(playback, self.ptt.talk_mode())
            .with_participant_sid(
                self.live
                    .as_ref()
                    .and_then(|live| live.room.participant_sid()),
            )
            .with_share(self.share.view(), self.share.muted())
            .with_share_streams(self.share.streams())
            .with_share_selection(self.share.selection())
            .with_processing(self.echo_enabled)
    }

    /// The phase a managed owner is shown, with its reason and how long until `conchd` is
    /// asked again, from what the loop is doing.
    fn managed_phase(
        &self,
    ) -> (
        VoiceControlPhase,
        Option<VoiceControlReason>,
        Option<Duration>,
    ) {
        if let Some(ending) = self.ending {
            return (VoiceControlPhase::Stopping, Some(ending.reason), None);
        }
        if let Phase::Closing(_, ended) = &self.phase {
            // The connection has ended and is being left; what follows is the policy's.
            let reason = VoiceControlReason::from_word(ended.reason);
            if ended.outcome.stops() {
                let reason = reason
                    .filter(|reason| reason.is_failure())
                    .unwrap_or(VoiceControlReason::InternalError);
                return (VoiceControlPhase::Stopping, Some(reason), None);
            }
            let reason = reason.filter(|reason| reason.is_retry());
            return (VoiceControlPhase::Reconnecting, reason, None);
        }
        // `conchd` is asked: the client may be back in a moment. No reason is given, as the
        // protocol has none for it and knows this state from the SDK's own reconnects.
        if matches!(self.phase, Phase::Displaced(_)) {
            return (VoiceControlPhase::Reconnecting, None, None);
        }
        match &self.shown {
            None => (VoiceControlPhase::Starting, None, None),
            Some(Connection::Connecting) => (VoiceControlPhase::Connecting, None, None),
            Some(Connection::Connected) => (VoiceControlPhase::Connected, None, None),
            Some(Connection::Reconnecting) => (VoiceControlPhase::Reconnecting, None, None),
            Some(Connection::Waiting {
                reason, retry_in, ..
            }) => match VoiceControlReason::from_word(reason).filter(|r| r.is_retry()) {
                Some(reason) => (
                    VoiceControlPhase::Reconnecting,
                    Some(reason),
                    Some(*retry_in),
                ),
                None => (VoiceControlPhase::Reconnecting, None, None),
            },
            // Not reached: an ending is set before either is shown.
            Some(Connection::Stopped { .. } | Connection::Closed) => (
                VoiceControlPhase::Stopping,
                Some(VoiceControlReason::InternalError),
                None,
            ),
        }
    }

    fn on_report(&mut self, report: &ReportEvent) {
        let detail = self.shown_text(&report.error);
        self.out.show(&Event::Report {
            state: report.state,
            problem: report.problem,
            detail,
        });
    }

    fn on_stats(&mut self, received: MixStats) {
        let total = self.transmitter.frames_sent.load(Ordering::Relaxed);
        let stats = Stats {
            frames_sent: total.saturating_sub(self.frames_sent_shown),
            frames_sent_total: total,
            reports_delivered: self.reports.delivered.load(Ordering::Relaxed),
            reports_dropped: self.reports.dropped.load(Ordering::Relaxed),
            received,
        };
        self.frames_sent_shown = total;
        if self.live.is_some() {
            self.out.show(&Event::Stats(&stats));
            if let Some(out) = &mut self.test_stats {
                out.show(&Event::Stats(&stats));
            }
        }
    }

    /// Leaves: the gate is shut, a press that was open gets its `stopped`, the reports are
    /// delivered and the room is left. Every wait here has a limit, so the client exits
    /// even if the gate never says it shut, `conchd` never answers, or the SDK never
    /// closes.
    async fn leave(mut self) -> Result<(), Error> {
        let result = self.exit.take().unwrap_or(Ok(()));
        let leave_deadline = *self
            .leave_deadline
            .get_or_insert_with(|| Instant::now() + ROOM_LIMIT);

        self.shut_now();
        // As for `quit`, whatever the reason for leaving: the machine tells the gate to
        // shut, and produces `stopped` when the gate says it has.
        self.tell(PttInput::Line(LineCommand::Quit));
        let limit =
            leave_deadline.min(Instant::now() + self.release_tail + self.timings.gate_shut_grace);
        while self.ptt.transmission_under_way() {
            match tokio::time::timeout_at(limit, self.transmitter.events.recv()).await {
                Ok(Some(event)) => self.on_transmit(event),
                Ok(None) | Err(_) => {
                    // The gate never said it shut. The transmission is over all the same,
                    // and `conchd` is told so.
                    log::warn!("the transmit gate did not report that it shut");
                    self.reports.push(VoiceTransmitState::Stopped);
                    break;
                }
            }
        }
        // Whatever state the gate is in, nothing more is sent.
        let shut = TxCommand::Gate(GateCommand::ForceShut(
            conch_voice_control::ShutReason::NotConnected,
        ));
        self.transmitter.send(shut);
        self.transmitter.send(TxCommand::Detach);
        // Leaving closes the microphone's stream: nothing is captured when not joined.
        self.transmitter.send(TxCommand::CloseMicrophone);
        let mic_said = leave_deadline.min(Instant::now() + STOP_LIMIT);
        loop {
            match tokio::time::timeout_at(mic_said, self.transmitter.events.recv()).await {
                Ok(Some(TxEvent::MicrophoneClosed { changes }))
                    if self.transmitter.is_current_microphone(changes) =>
                {
                    break;
                }
                Ok(Some(event)) => self.on_transmit(event),
                Ok(None) | Err(_) => {
                    log::warn!("the microphone did not report that its capture closed");
                    break;
                }
            }
        }

        let live = self.live.take();
        let attempt_limit = self.timings.attempt_limit;
        let phase = std::mem::replace(&mut self.phase, Phase::Settled);
        let left = async {
            if let Some(mut live) = live {
                reconnect_settled(&mut live, leave_deadline).await;
                abandon_if_late(
                    leave_deadline.saturating_duration_since(Instant::now()),
                    live.room.close(),
                )
                .await;
            }
            match phase {
                Phase::Closing(closing, _) => {
                    abandon_if_late(
                        leave_deadline.saturating_duration_since(Instant::now()),
                        closing,
                    )
                    .await;
                }
                // An attempt that is dropped where it stands can leave a participant in the
                // room that nobody closes, and between its publish and its mute that
                // participant has an unmuted track: `conchd` would record a transmission
                // nobody reported. So the attempt is given a short time to finish (its
                // track is then muted), and the room it joined is left like any other.
                Phase::Establishing(attempt) => {
                    let left =
                        attempt_limit.min(leave_deadline.saturating_duration_since(Instant::now()));
                    if let Ok(Ok(joined)) = tokio::time::timeout(left, attempt).await {
                        abandon_if_late(
                            leave_deadline.saturating_duration_since(Instant::now()),
                            joined.room.close(),
                        )
                        .await;
                    }
                }
                Phase::Ask(_) | Phase::Settled | Phase::Displaced(_) => {}
            }
        };
        let (delivered, ()) = tokio::join!(self.reports.flush(self.timings.report_flush), left);
        if !delivered {
            log::warn!("the last transmit reports were not delivered before leaving");
        }
        if result.is_ok() {
            self.show(Connection::Closed);
        }
        // The last lines are given a moment to be written, so that a reader who is reading
        // has them before the process exits. One who is not reading does not hold the exit
        // up: past the limit the lines are left where they are.
        if !self.out.flush(self.timings.output_flush).await {
            log::debug!("the last lines of output were not read before leaving");
        }
        result
    }

    /// A managed helper leaves (`docs/design/tui-voice.md` §8.2, §8.3): the gate is shut and
    /// the microphone and the speakers closed at once, with no release tail; a press that
    /// was open gets its `stopped`, given at most [`REPORT_LIMIT`]; the room is left, given
    /// at most [`ROOM_LIMIT`]. Once the owner is gone, a pending join and its subsequent
    /// room close each get at most [`OWNER_LOST_STEP`]. An explicit `leave` keeps the full
    /// limits. The owner's commands are answered meanwhile, and its last state is final.
    async fn leave_managed(mut self) -> Result<(), Error> {
        let leave_deadline = self
            .leave_deadline
            .unwrap_or_else(|| Instant::now() + ROOM_LIMIT);
        // Nobody waits for a sample any more: what it held is answered without it.
        self.quality.give_up();
        self.sampled(Vec::new());
        let mut result = self.exit.take().unwrap_or(Ok(()));
        let mut ending = self.ending.unwrap_or(match result {
            Ok(()) => Ending::stopped(VoiceControlReason::Left),
            Err(_) => Ending::failed(VoiceControlReason::InternalError),
        });

        let leave_began = leave_deadline - ROOM_LIMIT;
        let owner_cutoff = leave_began + OWNER_LOST_STEP;
        let owner_limited =
            (self.owner_lost && !self.leave_asked && ending.reason != VoiceControlReason::Left)
                .then_some(owner_cutoff);
        let waiting_limit =
            owner_limited.map_or(leave_deadline, |cutoff| cutoff.min(leave_deadline));

        // Nothing more is sent, captured or played. The gate was shut when stopping began;
        // this makes sure of it whatever else happened, and closes what is open.
        let shut = TxCommand::Gate(GateCommand::ForceShut(ShutReason::NotConnected));
        self.transmitter.send(shut);
        self.transmitter.send(TxCommand::Detach);
        self.transmitter.send(TxCommand::CloseMicrophone);
        // A queued close is not a closed capture. Wait for the transmit task to drop the
        // microphone before any room step, with the same Leave deadline as every later wait.
        let mic_said = waiting_limit.min(Instant::now() + STOP_LIMIT);
        let mut mic_closed = false;
        loop {
            match tokio::time::timeout_at(mic_said, self.transmitter.events.recv()).await {
                Ok(Some(TxEvent::MicrophoneClosed { changes }))
                    if self.transmitter.is_current_microphone(changes) =>
                {
                    mic_closed = true;
                    break;
                }
                Ok(Some(event)) => self.on_transmit(event),
                Ok(None) | Err(_) => {
                    log::warn!("the microphone did not report that its capture closed");
                    break;
                }
            }
        }
        self.mic = if mic_closed {
            Mic::Closed
        } else {
            Mic::Unavailable
        };
        // The mix task ends when its commands do, and the speakers close with it.
        let (none, _) = mpsc::unbounded_channel();
        drop(std::mem::replace(&mut self.receiver.commands, none));
        self.set_playback(Playback::Off);
        // The share's sound: its track silenced (when stopping began), its captures closed
        // within the protocol's bound, and only then is it said to be off and the commands
        // that waited for it answered (§10: owner loss closes the captures with the rest).
        // After the microphone and the speakers, whose own bound this does not touch. A
        // session that never had a share's sound writes nothing more here: v1 and v2
        // sessions end as they always did.
        let shown = self.share.view();
        self.share.leave();
        self.share
            .until_closed(STOP_LIMIT.min(waiting_limit.saturating_duration_since(Instant::now())))
            .await;
        if self.share.view() != shown {
            self.settle(false);
        }
        self.release_held();

        // A press that was open is over: the machine produces its `stopped` once the gate
        // says it has shut, which after a forced shut it says at once.
        self.tell(PttInput::Line(LineCommand::Quit));
        let gate_said = waiting_limit.min(Instant::now() + self.timings.gate_shut_grace);
        while self.ptt.transmission_under_way() {
            match tokio::time::timeout_at(gate_said, self.transmitter.events.recv()).await {
                Ok(Some(event)) => self.on_transmit(event),
                Ok(None) | Err(_) => {
                    log::warn!("the transmit gate did not report that it shut");
                    self.reports.push(VoiceTransmitState::Stopped);
                    break;
                }
            }
        }

        let attempt_limit = self.timings.attempt_limit.min(ROOM_LIMIT);
        let live = self.live.take();
        let phase = std::mem::replace(&mut self.phase, Phase::Settled);
        crate::managed::set_room_leave_under_way(true);
        let room_left = AtomicBool::new(false);
        let joined_during_shutdown = Notify::new();
        // Settle and close share this 2 s deadline. After Leave and stdin EOF, the 3 s
        // watchdog starts ordinary exit after its 500 ms grace, at 2.5 s: 2 s is strictly
        // inside that window, so the watchdog cannot interrupt a close in progress. Without
        // an explicit Leave, the separate owner-loss cutoff still ends this work after 1 s.
        // The deadline was taken by `begin_stopping`: the 500 ms capture and 500 ms gate
        // limits consume it too, leaving settle and close only what remains. Adding the
        // 250 ms final-state limit gives 2.25 s < 2.5 s; owner loss gives 1.25 s < 2.5 s.
        // Only a computer that gives the writer thread no turn takes longer (#3713): up to
        // FINAL_STATE_LONGEST more, and the watchdog still ends that at its bound.
        let room_deadline = leave_deadline;
        let left = async {
            if let Some(mut live) = live {
                reconnect_settled(&mut live, room_deadline).await;
                abandon_if_late(
                    room_deadline.saturating_duration_since(Instant::now()),
                    live.room.close(),
                )
                .await;
            }
            match phase {
                Phase::Closing(closing, _) => {
                    abandon_if_late(
                        room_deadline.saturating_duration_since(Instant::now()),
                        closing,
                    )
                    .await;
                }
                // As for `join`: an attempt under way is given a moment to finish, so that
                // the room it joins is left and its track is not abandoned unmuted.
                Phase::Establishing(attempt) => {
                    let left =
                        attempt_limit.min(room_deadline.saturating_duration_since(Instant::now()));
                    if let Ok(Ok(joined)) = tokio::time::timeout(left, attempt).await {
                        joined_during_shutdown.notify_one();
                        abandon_if_late(
                            room_deadline.saturating_duration_since(Instant::now()),
                            joined.room.close(),
                        )
                        .await;
                    }
                }
                Phase::Ask(_) | Phase::Settled | Phase::Displaced(_) => {}
            }
            room_left.store(true, Ordering::SeqCst);
            crate::managed::set_room_leave_under_way(false);
        };
        // What a get_state is answered with meanwhile: on the way out, the gate shut and
        // nothing captured.
        let stopping = self.snapshot_in(VoiceControlPhase::Stopping, Some(ending.reason), None);
        let mut owner = self.owner.take();
        let mut said = None;
        if ending.reason == VoiceControlReason::ProtocolError
            && let Some(owner) = owner.take()
        {
            // A protocol_error is followed by the failed state and nothing else: it is
            // written now, with the gate shut and nothing captured, and what is left to do
            // is done without a word to the owner. It is waited for once the room is left:
            // waiting here would take the time from the room.
            let last = self.snapshot_in(VoiceControlPhase::Failed, Some(ending.reason), None);
            said = Some(owner.say_last(&last));
        }
        // The events pipe can close before the control reader delivers an explicit leave.
        // Keep the owner-loss cutoff separate so that leave can clear it without restarting
        // the room close. The process still has its owner-loss watchdog.
        let mut leave_asked = self.leave_asked || ending.reason == VoiceControlReason::Left;
        let mut cutoff = (self.owner_lost && !leave_asked).then_some(owner_cutoff);
        {
            let report_limit =
                REPORT_LIMIT.min(room_deadline.saturating_duration_since(Instant::now()));
            let work = async { tokio::join!(self.reports.flush(report_limit), left) };
            tokio::pin!(work);
            loop {
                tokio::select! {
                    biased;
                    (delivered, ()) = &mut work => {
                        if !delivered {
                            log::warn!("the last transmit reports were not delivered before leaving");
                        }
                        break;
                    }
                    () = joined_during_shutdown.notified() => {
                        // The room close gets its own budget once the join has finished.
                        // It is whatever remains of the cutoff measured from Leave, never a
                        // fresh owner-loss interval begun by the late join.
                        cutoff = cutoff.map(|at| at.min(owner_cutoff));
                    }
                    () = sleep_until(cutoff) => {
                        if room_left.load(Ordering::SeqCst) {
                            log::warn!("the owner is gone: leaving without waiting any longer");
                        } else {
                            log::warn!(
                                "the room leave was abandoned after {} ms because the owner is gone; \
                                 the server may keep this participant until it times out",
                                OWNER_LOST_STEP.as_millis()
                            );
                        }
                        break;
                    }
                    input = self.inputs.recv(), if self.inputs_open => match input.map(|(input, _)| input) {
                        Some(Input::Control(control)) => {
                            if matches!(control, Control::Leave { .. }) {
                                leave_asked = true;
                                cutoff = None;
                            }
                            answer_while_stopping(
                            owner.as_mut(),
                            control,
                            &stopping,
                            &mut ending,
                            &mut result,
                            );
                        }
                        ended @ (Some(Input::OwnerLost | Input::Eof) | None) => {
                            if ended.is_none() {
                                self.inputs_open = false;
                            }
                            // After explicit leave, closing the pipes is part of stopping.
                            // Cutting the room step could drop the LiveKit Leave (#1685).
                            if !leave_asked {
                                let sooner = owner_cutoff;
                                cutoff = Some(cutoff.map_or(sooner, |at| at.min(sooner)));
                            }
                        }
                        Some(_) => {}
                    },
                }
            }
        }
        crate::managed::set_room_leave_under_way(false);
        // Commands already read are answered before the last state, which nothing follows.
        while let Some((input, _)) = self.inputs.try_recv() {
            if let Input::Control(control) = input {
                answer_while_stopping(owner.as_mut(), control, &stopping, &mut ending, &mut result);
            }
        }
        let last = if ending.failed {
            VoiceControlPhase::Failed
        } else {
            VoiceControlPhase::Stopped
        };
        let mut last = self.snapshot_in(last, Some(ending.reason), None);
        // A final snapshot has no "unverified" capture value: off is the closed send gate,
        // not proof that a timed-out device acknowledged its close.
        last.capture = Capture::Off;
        if let Some(owner) = owner {
            said = Some(owner.say_last(&last));
        }
        if let Some(said) = said {
            said.written().await;
        }
        if ending.failed && result.is_ok() {
            result = Err(Error::Managed(PROTOCOL_ERROR));
        }
        result
    }
}

/// A command that arrives while a managed helper is leaving: answered, and carried out only
/// where that changes nothing. A line that cannot be acted on still fails the session.
fn answer_while_stopping(
    owner: Option<&mut Owner>,
    control: Control,
    stopping: &Snapshot,
    ending: &mut Ending,
    result: &mut Result<(), Error>,
) {
    let Some(owner) = owner else {
        return;
    };
    match control {
        Control::SetMute { id, .. }
        | Control::SetDeafen { id, .. }
        | Control::SetDevices { id, .. }
        | Control::SetTalkMode { id, .. }
        | Control::SetShareAudio { id, .. }
        | Control::SetShareAudioMute { id, .. }
        | Control::SetVolumes(SetVolumesV6 { id, .. })
        | Control::GetCallQuality { id } => {
            owner.ack(id, Some(VoiceControlErrorCode::Stopping));
        }
        Control::GetState { id } => {
            let mut now = stopping.clone();
            now.reason = Some(ending.reason);
            owner.answer_state(&now, id);
        }
        // A second leave: what it asks for is under way.
        Control::Leave { id } => owner.ack(id, None),
        Control::Refused { id, code } => owner.ack(id, Some(code)),
        Control::Fatal { code } => {
            owner.protocol_error(code, stopping);
            *ending = Ending::failed(VoiceControlReason::ProtocolError);
            *result = Err(Error::Managed(PROTOCOL_ERROR));
        }
    }
}

#[cfg(test)]
mod tests {
    use std::sync::Mutex;
    use std::sync::atomic::AtomicBool;

    use conch_voice_audio::{CountingSink, Frame, GatedFrame, SpeakerSink};

    use super::*;
    use crate::receive::Speakers;
    use crate::sdk::{Joined, MicFeed};

    /// A LiveKit that is never reached: the tests here drive the loop's steps by hand.
    struct Nowhere;

    impl Transport for Nowhere {
        type Room = NoRoom;

        async fn connect(
            &self,
            _url: &str,
            _token: &Secret,
            _subscription: &Subscription,
        ) -> Result<Joined<NoRoom>, SdkError> {
            std::future::pending().await
        }
    }

    struct NoRoom {
        close_delay: Duration,
        closed: oneshot::Sender<()>,
    }

    impl RoomHandle for NoRoom {
        type Track = NoTrack;
        type Feed = NoFeed;
        type ShareTrack = NoTrack;
        type ShareFeed = NoFeed;

        fn publish_microphone(
            &self,
        ) -> impl Future<Output = Result<(NoTrack, NoFeed), SdkError>> + Send + 'static {
            std::future::pending()
        }

        fn publish_share_audio(
            &self,
        ) -> impl Future<Output = Result<(NoTrack, NoFeed), SdkError>> + Send + 'static {
            std::future::ready(Ok((NoTrack::default(), NoFeed)))
        }

        fn is_connected(&self) -> bool {
            true
        }

        async fn close(self) {
            tokio::time::sleep(self.close_delay).await;
            let _ = self.closed.send(());
        }
    }

    impl crate::sdk::ShareAudioTrack for NoTrack {
        fn id(&self) -> String {
            String::new()
        }
        fn is_allowed(&self) -> bool {
            true
        }
        fn is_published(&self) -> bool {
            true
        }
        fn mute(&self) {}
        fn disable(&self) {}
        fn unmute(&self) {}
        fn unpublish(self) -> impl Future<Output = ()> + Send + 'static {
            std::future::ready(())
        }
    }

    impl crate::sdk::ShareAudioFeed for NoFeed {
        async fn send(
            &mut self,
            _frame: &conch_voice_audio::StereoFrame,
            _leaving: &crate::transmit::TrackLock,
        ) {
        }
    }

    #[derive(Clone, Default)]
    struct NoTrack {
        set_muted: Option<Arc<dyn Fn(bool) + Send + Sync>>,
    }

    impl MicTrack for NoTrack {
        fn mute(&self) {
            if let Some(set_muted) = &self.set_muted {
                set_muted(true);
            }
        }
        fn unmute(&self) {
            if let Some(set_muted) = &self.set_muted {
                set_muted(false);
            }
        }
        fn disable(&self) {}
        fn is_published(&self) -> bool {
            true
        }
        fn unpublish(self) -> impl Future<Output = ()> + Send + 'static {
            std::future::ready(())
        }
    }

    struct NoFeed;

    impl MicFeed for NoFeed {
        async fn send(
            &mut self,
            _frame: GatedFrame<'_>,
            _leaving: &crate::transmit::TrackLock,
        ) -> bool {
            false
        }
    }

    /// Speakers whose playing the test decides.
    struct Plugged(Arc<AtomicBool>);

    impl SpeakerSink for Plugged {
        fn play(&mut self, _frame: &Frame) {}
    }

    impl Speakers for Plugged {
        fn playing(&self) -> bool {
            self.0.load(Ordering::SeqCst)
        }
    }

    /// `inputs` as a session takes them, in place of the ones it was made with.
    fn watched(
        session: &Session<Nowhere>,
        inputs: mpsc::UnboundedReceiver<Input>,
    ) -> Watched<Input> {
        let stops = session.transmitter.stops.clone();
        Watched::new(inputs, stops, stops::of_input(session.ptt.talk_mode()))
    }

    /// A session as `join` makes it, with speakers opened by `open_sink`, not yet running.
    fn session(open_sink: OpenSink) -> Session<Nowhere> {
        session_for(Destination::Channel("ops".to_owned()), open_sink)
    }

    fn session_for(destination: Destination, open_sink: OpenSink) -> Session<Nowhere> {
        let server = ServerAddress::parse("http://127.0.0.1:9").unwrap();
        let conchd = Conchd::new(
            &server,
            &Secret::new("FAKE-login-token-do-not-print"),
            Duration::from_secs(1),
            Duration::from_secs(1),
        )
        .unwrap();
        let settings = Settings {
            destination,
            open_mic: Box::new(|_| Ok(None)),
            open_sink,
            input: None,
            output: Some("default".to_owned()),
            sink_tones: Vec::new(),
            release_tail_ms: 0,
            max_transmit: Duration::from_secs(120),
            push_to_talk_max: Duration::from_secs(120),
            echo_cancellation: false,
            talk_mode: TalkMode::PushToTalk,
            level: transmit::level_config(-40, 400),
            key_device: None,
            unreachable_note: None,
            share_audio_owner: ShareAudioOwner::Helper,
            share_audio: ShareSource::Unsupported,
            timings: Timings::default(),
        };
        let (_inputs, received) = mpsc::unbounded_channel();
        let out = Output::new(false, Box::new(std::io::sink()));
        Session::new(settings, conchd, Nowhere, Scrubber::new(), received, out).unwrap()
    }

    fn room_that_closes_after(millis: u64) -> (Established<Nowhere>, oneshot::Receiver<()>) {
        let (closed, room_closed) = oneshot::channel();
        let joined = Established {
            room: NoRoom {
                close_delay: Duration::from_millis(millis),
                closed,
            },
            events: mpsc::unbounded_channel().1,
            mic: None,
            can_publish: false,
            identity: String::new(),
            companion: false,
        };
        (joined, room_closed)
    }

    #[tokio::test]
    async fn ceiling_cut_finishes_mute_before_handling_a_queued_repress() {
        let limit = Duration::from_secs(5);
        for timer_first in [false, true] {
            let session_thread = std::thread::current().id();
            let mut session = session(Box::new(|_| Ok(Box::new(CountingSink::new(&[])?))));
            session.reports = Reports::disabled();
            let (inputs, received) = mpsc::unbounded_channel();
            session.inputs = watched(&session, received);
            let (muting, at_mute) = std::sync::mpsc::channel();
            let (queued, wait_for_press) = std::sync::mpsc::channel();
            let wait_for_press = Mutex::new(Some(wait_for_press));
            let muted = Arc::new(AtomicBool::new(true));
            let track = NoTrack {
                set_muted: Some(Arc::new({
                    let muted = Arc::clone(&muted);
                    move |mute| {
                        assert_eq!(std::thread::current().id(), session_thread);
                        if mute && let Some(wait_for_press) = wait_for_press.lock().unwrap().take()
                        {
                            muting.send(()).unwrap();
                            wait_for_press.recv_timeout(limit).unwrap();
                        }
                        muted.store(mute, Ordering::SeqCst);
                    }
                })),
            };
            let (mut joined, _room_closed) = room_that_closes_after(0);
            joined.can_publish = true;
            joined.mic = Some((track, NoFeed));
            session.connected(joined);
            session.tell(PttInput::Microphone(true));
            session.tell(PttInput::Line(LineCommand::Down));
            assert!(!muted.load(Ordering::SeqCst));

            let gate = session.transmitter.track_lock.clone();
            let buffer = Arc::new(Mutex::new(vec![1]));
            gate.on_close({
                let buffer = Arc::clone(&buffer);
                Arc::new(move || {
                    assert_eq!(std::thread::current().id(), session_thread);
                    buffer.lock().unwrap().clear();
                })
            });
            let owner = std::thread::spawn(move || {
                at_mute.recv_timeout(limit).unwrap();
                for command in [LineCommand::Up, LineCommand::Down] {
                    inputs.send(Input::Line(command)).unwrap();
                }
                queued.send(()).unwrap();
            });

            // Either clock can end the same press. In the timer case, deliver the re-press
            // before the transmit task's acknowledgment of the forced cut.
            let cut = TxEvent::GateShut {
                limit_reached: true,
            };
            let deadline = session.ptt.deadline().unwrap();
            if timer_first {
                session.start = Instant::now() - deadline;
                session.tell(PttInput::Tick);
            } else {
                session.on_transmit(cut);
                session.start = Instant::now() - deadline;
            }
            owner.join().unwrap();
            assert!(gate.is_closed());
            assert!(muted.load(Ordering::SeqCst));
            assert!(buffer.lock().unwrap().is_empty());

            for _ in 0..2 {
                let (input, _stop) = session.inputs.try_recv().unwrap();
                session.on_input(Some(input));
            }
            if timer_first {
                assert!(gate.is_closed());
                assert!(muted.load(Ordering::SeqCst));
                session.on_transmit(cut);
            }

            assert!(
                gate.hand_over(|| async {
                    assert!(!muted.load(Ordering::SeqCst));
                    buffer.lock().unwrap().push(2);
                })
                .await
            );
            assert_eq!(*buffer.lock().unwrap(), [2]);
        }
    }

    fn slow_share() -> ShareSource {
        use crate::share_capture::Captures;
        use crate::share_eligibility::ProcessTree;

        ShareSource::Captures(Captures {
            graph: Arc::new(|_| Some(Box::new(SlowGraph))),
            tree: Arc::new(|| ProcessTree::build(Some(4100), 4000, &[(4100, 4000)])),
            own_pid: Some(4100),
        })
    }

    struct SlowGraph;

    impl crate::share_capture::Graph for SlowGraph {
        fn look(&mut self, since: Option<u64>) -> crate::share_capture::Look {
            use crate::share_capture::{Look, Registry};
            use crate::share_eligibility::StreamFacts;

            if since == Some(1) {
                return Look::Unchanged;
            }
            Look::Changed(Registry {
                generation: 1,
                streams: vec![StreamFacts {
                    application_binary: None,
                    serial: Some(100),
                    sec_pid: Some(7000),
                    application_process_id: Some(7000),
                    application_name: Some("player".to_owned()),
                    media_name: None,
                }],
            })
        }

        fn open_capture(
            &mut self,
            _spec: crate::share_capture::CaptureSpec,
        ) -> Result<Box<dyn crate::share_capture::Capture>, crate::share_capture::OpenFailed>
        {
            Ok(Box::new(SlowCapture(
                crate::share_capture::ToneCapture::new(200.0, 0.1),
            )))
        }
    }

    struct SlowCapture(crate::share_capture::ToneCapture);

    impl crate::share_capture::Capture for SlowCapture {
        fn health(&self) -> crate::share_capture::Health {
            self.0.health()
        }

        fn take(
            &mut self,
            frame: &mut conch_voice_audio::StereoFrame,
            keep: usize,
        ) -> crate::share_capture::Taken {
            self.0.take(frame, keep)
        }

        fn stop(self: Box<Self>) {
            std::thread::sleep(crate::share_capture::STOP_BUDGET);
        }
    }

    #[tokio::test(start_paused = true)]
    async fn leave_capture_gate_settle_and_close_share_one_deadline_from_leave() {
        // Microphone, share and gate acknowledgments each wait out 500 ms. With the early
        // reconnect, skipping any one wait lets close finish at 1900 ms. With the late
        // reconnect, skipping settle also lets close finish at 1900 ms. In both cases the
        // full sequence runs past the original 2 s Leave deadline.
        for (reconnect_ms, close_ms) in [(1200, 700), (1700, 400)] {
            // A call has no presence or transmit-report tasks making network requests.
            let mut session = session_for(
                Destination::Call("test-call".to_owned()),
                Box::new(|_| Ok(Box::new(CountingSink::new(&[])?))),
            );
            session.share = ShareAudio::with_unresponsive_capture();
            session.timings.gate_shut_grace = Duration::from_millis(500);
            let (mut joined, room_closed) = room_that_closes_after(close_ms);
            let (sdk_events, events) = mpsc::unbounded_channel();
            joined.events = events;
            joined.companion = true;
            session.connected(joined);

            session.tell(PttInput::PublishGrant(true));
            session.tell(PttInput::Microphone(true));
            session.tell(PttInput::Line(LineCommand::Down));
            assert!(session.ptt.transmission_under_way());
            let (_gate_events, gate_events) = mpsc::unbounded_channel();
            session.transmitter.events = gate_events;
            session.live.as_mut().unwrap().reconnecting_since = Some(Instant::now());

            let asked = Instant::now();
            session.on_input(Some(Input::Control(Control::Leave { id: 2 })));
            let reconnect_at = asked + Duration::from_millis(reconnect_ms);
            let settle = tokio::spawn(async move {
                tokio::time::sleep_until(reconnect_at).await;
                let _ = sdk_events.send(SdkEvent::Reconnected);
            });
            session.leave_managed().await.unwrap();
            let exited = asked.elapsed();
            assert!(exited >= ROOM_LIMIT, "ended early: {exited:?}");
            assert!(
                exited < Duration::from_millis(2500),
                "the stdin-EOF watchdog would have fired: {exited:?}"
            );
            assert!(
                room_closed.await.is_err(),
                "capture, gate and settle waits were not deducted from the close budget \
                 (reconnect at {reconnect_ms} ms, close takes {close_ms} ms)"
            );
            settle.await.unwrap();
        }
    }

    #[tokio::test]
    async fn leave_report_flush_uses_only_the_remaining_deadline() {
        let mut session = session(Box::new(|_| Ok(Box::new(CountingSink::new(&[])?))));
        session.reports = Reports::spawn(
            Box::new(|| Err(conch_voice_api::Error::InvalidToken)),
            "ops".to_owned(),
            ReportTimings {
                waits: vec![Duration::from_secs(10)],
            },
        );
        session.reports.push(VoiceTransmitState::Stopped);
        let retry = tokio::time::timeout(REPORT_LIMIT, session.reports.events.recv())
            .await
            .expect("the report task never tried to stop")
            .unwrap();
        assert!(matches!(
            retry.problem,
            crate::reports::ReportProblem::Retrying { .. }
        ));

        session.on_input(Some(Input::Control(Control::Leave { id: 2 })));
        // Model the time already spent on capture and gate shutdown. The stopped report
        // is still waiting for its next attempt when the remaining Leave budget expires.
        let deadline = Instant::now() + Duration::from_millis(200);
        session.leave_deadline = Some(deadline);
        session.leave_managed().await.unwrap();
        let exited = Instant::now();
        assert!(
            exited >= deadline,
            "Leave returned before the report budget expired"
        );
        assert!(
            exited < deadline + Duration::from_millis(400),
            "the report flush extended Leave by {:?}",
            exited - deadline
        );
    }

    #[tokio::test]
    async fn leave_after_the_events_pipe_ends_lets_the_room_close_finish() {
        let mut session = session(Box::new(|_| Ok(Box::new(CountingSink::new(&[])?))));
        let (joined, room_closed) = room_that_closes_after(1500);
        session.connected(joined);
        let (inputs, received) = mpsc::unbounded_channel();
        session.inputs = watched(&session, received);
        // Closing the events pipe can be noticed before the control reader
        // handles Leave and EOF, even when the owner wrote Leave first.
        session.on_input(Some(Input::OwnerLost));
        inputs
            .send(Input::Control(Control::Leave { id: 2 }))
            .unwrap();
        inputs.send(Input::OwnerLost).unwrap();
        drop(inputs);

        session.leave_managed().await.unwrap();
        room_closed.await.expect("the room close was cancelled");
    }

    /// After a line that cannot be acted on, waiting for the owner to be told takes nothing
    /// from the time the room is given to be left, and the owner is told all the same
    /// (#3713): the writer thread gets its turn only after the room was left.
    #[tokio::test]
    async fn a_protocol_error_that_cannot_be_written_yet_takes_no_time_from_the_room() {
        use crate::lines::tests::Stallable;
        use conch_voice_api::VoiceControlErrorCode;

        let mut session = session(Box::new(|_| Ok(Box::new(CountingSink::new(&[])?))));
        let (joined, room_closed) = room_that_closes_after(500);
        session.connected(joined);
        // The owner is still there: its end of the control pipe is open.
        let (_inputs, received) = mpsc::unbounded_channel();
        session.inputs = watched(&session, received);
        let writer = Stallable::default();
        let (owner, held) = Owner::with_a_held_writer(Box::new(writer.clone()));
        session.owner = Some(owner);
        session.on_input(Some(Input::Control(Control::Fatal {
            code: VoiceControlErrorCode::Malformed,
        })));
        let turn = async {
            room_closed.await.expect("the room close was cancelled");
            assert_eq!(writer.text(), "");
            drop(held);
        };
        let (left, ()) = tokio::join!(session.leave_managed(), turn);
        assert!(matches!(left, Err(Error::Managed(PROTOCOL_ERROR))));
        let text = writer.text();
        let events: Vec<&str> = text.lines().collect();
        assert_eq!(events.len(), 2, "{text}");
        assert!(events[0].contains(r#""kind":"protocol_error""#), "{text}");
        assert!(events[1].contains(r#""phase":"failed""#), "{text}");
    }

    #[tokio::test]
    async fn stale_microphone_close_ack_does_not_verify_capture_closed() {
        let mut session = session(Box::new(|_| Ok(Box::new(CountingSink::new(&[])?))));
        let (joined, room_closed) = room_that_closes_after(0);
        session.connected(joined);
        let (said, events) = mpsc::unbounded_channel();
        session.transmitter.events = events;
        session.on_input(Some(Input::Control(Control::Leave { id: 2 })));
        said.send(TxEvent::MicrophoneClosed { changes: 0 }).unwrap();

        let asked = Instant::now();
        session.leave_managed().await.unwrap();
        assert!(
            asked.elapsed() >= STOP_LIMIT,
            "a stale device-switch acknowledgment verified closure: {:?}",
            asked.elapsed()
        );
        room_closed.await.expect("the room close was cancelled");
    }

    #[tokio::test]
    async fn owner_loss_capture_share_and_gate_waits_share_the_cutoff_from_leave() {
        use crate::share_audio::ShareRequest;
        use conch_voice_api::VoiceShareAudioScope;

        let mut session = session(Box::new(|_| Ok(Box::new(CountingSink::new(&[])?))));
        session.share = ShareAudio::new(slow_share());
        session.timings.gate_shut_grace = Duration::from_millis(500);
        let (mut joined, room_closed) = room_that_closes_after(1200);
        let (_sdk_events, events) = mpsc::unbounded_channel();
        joined.events = events;
        joined.companion = true;
        session.connected(joined);
        let request = ShareRequest {
            capturing: true,
            scope: Some(VoiceShareAudioScope::SystemExcludingCall),
            application_name: Some("Conch".to_owned()),
            target: None,
        };
        let link = share_link::<Nowhere>(session.live.as_ref(), true);
        assert_eq!(session.share.request(request, &link), ShareAnswer::Held);
        while session.share.view().sources != 1 {
            let wake = session.share.wake().await;
            let link = share_link::<Nowhere>(session.live.as_ref(), true);
            session.share.on_wake(wake, &link);
        }
        session.tell(PttInput::PublishGrant(true));
        session.tell(PttInput::Microphone(true));
        session.tell(PttInput::Line(LineCommand::Down));
        assert!(session.ptt.transmission_under_way());
        let (_gate_events, gate_events) = mpsc::unbounded_channel();
        session.transmitter.events = gate_events;
        session.live.as_mut().unwrap().reconnecting_since = Some(Instant::now());

        let asked = Instant::now();
        session.on_input(Some(Input::OwnerLost));
        session.leave_managed().await.unwrap();
        assert!(
            asked.elapsed() < OWNER_LOST_STEP + Duration::from_millis(250),
            "capture and gate waits ran past the owner-loss cutoff: {:?}",
            asked.elapsed()
        );
        assert!(room_closed.await.is_err());
    }

    #[tokio::test]
    async fn owner_loss_late_join_and_close_share_the_cutoff_from_leave() {
        let mut session = session(Box::new(|_| Ok(Box::new(CountingSink::new(&[])?))));
        let (joined, room_closed) = room_that_closes_after(500);
        session.phase = Phase::Establishing(Box::pin(async {
            tokio::time::sleep(Duration::from_millis(800)).await;
            Ok(joined)
        }));
        let (_inputs, received) = mpsc::unbounded_channel();
        session.inputs = watched(&session, received);
        let asked = Instant::now();
        session.on_input(Some(Input::OwnerLost));

        session.leave_managed().await.unwrap();
        assert!(asked.elapsed() < OWNER_LOST_STEP + Duration::from_millis(250));
        assert!(
            room_closed.await.is_err(),
            "the late join restarted the owner-loss cutoff"
        );
    }

    #[tokio::test]
    async fn stdin_owner_loss_shortens_room_close_after_an_unauthorized_report() {
        let mut session = session(Box::new(|_| Ok(Box::new(CountingSink::new(&[])?))));
        let (joined, room_closed) = room_that_closes_after(1500);
        session.connected(joined);
        session.on_answer(Some(Answer::Unauthorized));
        let (_inputs, received) = mpsc::unbounded_channel();
        session.inputs = watched(&session, received);
        // The control reader sends one OwnerLost at EOF. The events pipe stays open.
        session.on_input(Some(Input::OwnerLost));
        assert_eq!(
            session.ending.unwrap().reason,
            VoiceControlReason::NotSignedIn
        );

        assert!(matches!(
            session.leave_managed().await,
            Err(Error::Stopped { .. })
        ));
        assert!(
            room_closed.await.is_err(),
            "the room close used the longer budget"
        );
    }

    #[tokio::test]
    async fn set_mute_commands_apply_in_order() {
        let mut session = session(Box::new(|_| Ok(Box::new(CountingSink::new(&[])?))));
        session.on_control(Control::SetMute { id: 2, muted: true });
        assert!(session.ptt.status().muted());
        session.on_control(Control::SetMute {
            id: 3,
            muted: false,
        });
        assert!(!session.ptt.status().muted());
        session.on_control(Control::SetMute { id: 4, muted: true });
        assert!(session.ptt.status().muted());
    }

    #[tokio::test]
    async fn a_timeout_before_headers_gets_the_stored_logins_note_when_available() {
        let mut session = session(Box::new(|_| Ok(Box::new(CountingSink::new(&[])?))));
        assert_eq!(
            session.session_failure_text(&ApiError::Timeout),
            "conchd did not answer within the timeout"
        );
        session.unreachable_note = Some("logins are stored for http://a.test:1".to_owned());
        assert_eq!(
            session.session_failure_text(&ApiError::Timeout),
            "conchd did not answer within the timeout (logins are stored for http://a.test:1)"
        );
        assert_eq!(
            session.session_failure_text(&ApiError::BodyTimeout),
            "conchd did not answer within the timeout"
        );
    }

    fn switch_speakers(session: &mut Session<Nowhere>, name: &str) {
        session.on_input(Some(Input::SwitchDevices(DeviceSwitch {
            input: None,
            output: Some(name.to_owned()),
        })));
    }

    /// Takes the mix task's words until the session shows `wanted`.
    async fn until_playback(session: &mut Session<Nowhere>, wanted: Playback) {
        while session.playback != wanted {
            let said =
                tokio::time::timeout(Duration::from_secs(10), session.receiver.playing.recv())
                    .await
                    .expect("a word on the speakers")
                    .expect("the mix task is running");
            session.on_playing(said);
        }
    }

    /// Issue #655: the session says whether the speakers are playing (`playback`, #656).
    /// Speakers that are not there are unavailable until they appear; speakers that cannot
    /// be opened are unavailable, and nothing else is opened in their place; the same name
    /// again changes nothing; `default` is PipeWire's default.
    #[tokio::test]
    async fn the_speakers_are_on_or_unavailable_and_nothing_else_is_opened_in_their_place() {
        let names = Arc::new(Mutex::new(Vec::new()));
        let absent = Arc::new(AtomicBool::new(false));
        let open_sink: OpenSink = Box::new({
            let (names, absent) = (Arc::clone(&names), Arc::clone(&absent));
            move |name: Option<&str>| {
                names.lock().unwrap().push(name.map(str::to_owned));
                match name {
                    None => Ok(Box::new(CountingSink::new(&[])?) as BoxedSink),
                    Some("headset") => Ok(Box::new(Plugged(Arc::clone(&absent))) as BoxedSink),
                    Some(_) => Err(Error::AudioSystem {
                        doing: "open the speakers",
                        detail: "FAKE: the stream could not be made".to_owned(),
                    }),
                }
            }
        });
        let mut session = session(open_sink);
        assert_eq!(session.playback, Playback::On);
        assert_eq!(*names.lock().unwrap(), [None], "`default` is the default");

        // Named, and not there: unavailable at once, and until they appear.
        switch_speakers(&mut session, "headset");
        assert_eq!(session.playback, Playback::Unavailable);
        absent.store(true, Ordering::SeqCst);
        until_playback(&mut session, Playback::On).await;
        // Unplugged again.
        absent.store(false, Ordering::SeqCst);
        until_playback(&mut session, Playback::Unavailable).await;

        // Speakers that cannot be opened: unavailable, and no others are opened.
        switch_speakers(&mut session, "broken");
        assert_eq!(session.playback, Playback::Unavailable);
        tokio::time::sleep(Duration::from_millis(50)).await;
        while let Ok(said) = session.receiver.playing.try_recv() {
            session.on_playing(said);
        }
        assert_eq!(session.playback, Playback::Unavailable);
        // The same name again changes nothing.
        switch_speakers(&mut session, "broken");
        let opened = |names: &Mutex<Vec<Option<String>>>| names.lock().unwrap().clone();
        let want = [None, Some("headset".to_owned()), Some("broken".to_owned())];
        assert_eq!(opened(&names), want);

        // Back to the default.
        switch_speakers(&mut session, "default");
        assert_eq!(session.playback, Playback::On);
        assert_eq!(opened(&names).last(), Some(&None));
    }

    #[cfg(target_os = "linux")]
    #[tokio::test(start_paused = true)]
    async fn switched_speakers_that_fail_to_open_are_retried_and_play() {
        struct HeardSink(mpsc::UnboundedSender<&'static str>, &'static str);

        impl SpeakerSink for HeardSink {
            fn play(&mut self, frame: &Frame) {
                if frame.iter().any(|sample| *sample > 0.1) {
                    self.0.send(self.1).unwrap();
                }
            }
        }

        impl Speakers for HeardSink {}

        let (opened, mut openings) = mpsc::unbounded_channel();
        let (heard, mut audio) = mpsc::unbounded_channel();
        let mut tries = 0;
        let open_sink: OpenSink = Box::new(move |name| {
            opened
                .send((name.map(str::to_owned), Instant::now()))
                .unwrap();
            match name {
                None => Ok(Box::new(HeardSink(heard.clone(), "default"))),
                Some("headset") => {
                    tries += 1;
                    if tries <= 2 {
                        Err(Error::AudioSystem {
                            doing: "open the speakers",
                            detail: "the sound system is down".to_owned(),
                        })
                    } else {
                        Ok(Box::new(HeardSink(heard.clone(), "headset")))
                    }
                }
                Some(other) => panic!("opened unexpected speakers: {other}"),
            }
        });
        let mut session = session_for(Destination::Call("test".to_owned()), open_sink);
        session.phase = Phase::Settled;
        let (inputs, received) = mpsc::unbounded_channel();
        session.inputs = watched(&session, received);
        let (frames, received) = mpsc::channel(16);
        session
            .receiver
            .commands
            .send(MixCommand::Add {
                speaker: "p3".to_owned(),
                voice: None,
                track: "TR_a".to_owned(),
                frames: received,
            })
            .unwrap();

        switch_speakers(&mut session, "headset");
        assert_eq!(session.playback, Playback::Unavailable);
        assert_eq!(openings.try_recv().unwrap().0, None);
        let (name, mut last) = openings.try_recv().unwrap();
        assert_eq!(name.as_deref(), Some("headset"));

        tokio::join!(session.run(), async {
            let frame = [0.5; conch_voice_audio::FRAME_LEN];
            for _ in 0..10 {
                frames.send(frame).await.unwrap();
            }
            tokio::time::sleep(Duration::from_millis(200)).await;
            assert!(audio.try_recv().is_err(), "played during the outage");

            for wait in [Duration::from_secs(1), Duration::from_secs(2)] {
                let deadline = last + wait + Duration::from_millis(10);
                let (name, at) = tokio::time::timeout_at(deadline, openings.recv())
                    .await
                    .expect("the selected speakers should be retried")
                    .unwrap();
                assert_eq!(name.as_deref(), Some("headset"));
                assert!(at - last >= wait);
                last = at;
            }
            for _ in 0..10 {
                frames.send(frame).await.unwrap();
            }
            assert_eq!(
                tokio::time::timeout(Duration::from_millis(200), audio.recv())
                    .await
                    .unwrap(),
                Some("headset")
            );
            inputs.send(Input::Line(LineCommand::Quit)).unwrap();
        });
        assert_eq!(session.playback, Playback::On);
    }

    #[cfg(target_os = "linux")]
    #[tokio::test(start_paused = true)]
    async fn switched_speaker_retries_end_on_another_selection_or_leave() {
        let (opened, mut openings) = mpsc::unbounded_channel();
        let mut session = session_for(
            Destination::Call("test".to_owned()),
            Box::new(move |name| {
                opened.send(name.map(str::to_owned)).unwrap();
                if name == Some("broken") {
                    return Err(Error::AudioSystem {
                        doing: "open the speakers",
                        detail: "the sound system is down".to_owned(),
                    });
                }
                Ok(Box::new(Plugged(Arc::new(AtomicBool::new(name.is_none())))))
            }),
        );
        session.phase = Phase::Settled;
        let (inputs, received) = mpsc::unbounded_channel();
        session.inputs = watched(&session, received);

        switch_speakers(&mut session, "broken");
        switch_speakers(&mut session, "absent");
        assert_eq!(openings.try_recv().unwrap(), None);
        assert_eq!(openings.try_recv().unwrap().as_deref(), Some("broken"));
        assert_eq!(openings.try_recv().unwrap().as_deref(), Some("absent"));

        let beyond_retry = Duration::from_secs(3);
        tokio::join!(session.run(), async {
            tokio::time::sleep(beyond_retry).await;
            assert!(
                openings.try_recv().is_err(),
                "retried after changing speakers"
            );

            inputs
                .send(Input::SwitchDevices(DeviceSwitch {
                    input: None,
                    output: Some("broken".to_owned()),
                }))
                .unwrap();
            let name = tokio::time::timeout(Duration::from_millis(100), openings.recv())
                .await
                .unwrap()
                .unwrap();
            assert_eq!(name.as_deref(), Some("broken"));
            inputs
                .send(Input::Control(Control::Leave { id: 1 }))
                .unwrap();
        });
        tokio::time::sleep(beyond_retry).await;
        assert!(openings.try_recv().is_err(), "retried after leaving");
    }

    /// Issue #3355: the wait before each try at a microphone that is not there doubles
    /// from the first and stops growing at the longest, however many tries there have been;
    /// a try already due is not moved, and a reset makes the next wait the first again.
    #[test]
    fn the_tries_at_a_microphone_wait_longer_each_time_up_to_a_bound() {
        let first = MIC_RETRY_FIRST;
        let longest = MIC_RETRY_LONGEST;
        let waits: Vec<Duration> = (0..6)
            .map(|tries| MicRetry::wait(first, longest, tries))
            .collect();
        let secs = |s| Duration::from_secs(s);
        assert_eq!(
            waits,
            [secs(1), secs(2), secs(4), secs(8), secs(10), secs(10)]
        );
        for tries in [16, 17, 31, 32, u32::MAX] {
            assert_eq!(MicRetry::wait(first, longest, tries), longest, "{tries}");
        }
        assert!(waits.iter().all(|wait| *wait >= first));
        assert_eq!(
            MicRetry::wait(Duration::ZERO, Duration::ZERO, 0),
            MIC_RETRY_FLOOR
        );

        let timings = Timings::default();
        let now = Instant::now();
        let mut retry = MicRetry::default();
        retry.due_after(now, &timings);
        assert_eq!(retry.at, Some(now + first));
        retry.due_after(now + secs(5), &timings);
        assert_eq!(
            retry.at,
            Some(now + first),
            "a try already due is not moved"
        );
        retry.at = None;
        retry.tries = 3;
        retry.due_after(now, &timings);
        assert_eq!(retry.at, Some(now + secs(8)));
        retry.reset();
        assert_eq!(retry, MicRetry::default());
    }

    /// Issue #3419: what a try's log line says, as the desktop app's
    /// `desktop/tests/unit/voice-supervisor.test.ts` expects it, and that the lines of a
    /// microphone that stays away get rarer.
    #[test]
    fn a_try_at_the_microphone_is_logged_with_its_number_and_the_state_of_the_stream_before() {
        let paused = MicState {
            stream: "connecting",
            samples: 0,
        };
        assert_eq!(
            retry_line(1, Before::Stream(paused)),
            "microphone: opening it again (try 1): the stream before is connecting, 0 samples in"
        );
        assert_eq!(
            retry_line(2, Before::NotOpened),
            "microphone: opening it again (try 2): the stream before could not be opened"
        );
        assert_eq!(
            retry_line(3, Before::Unknown),
            "microphone: opening it again (try 3): the stream before gave nothing"
        );
        assert_eq!(back_line(3), "microphone: back (tries: 3)");

        // A day away is some 8 640 tries at the longest wait.
        let logged: Vec<u32> = (1..=8_640).filter(|n| MicRetry::is_logged(*n)).collect();
        assert_eq!(logged[..7], [1, 2, 3, 4, 8, 16, 32]);
        assert_eq!(logged.len(), 15);
    }

    /// A microphone that drops and comes back all through a call has a bounded number of
    /// lines, the last of which says so, and leaves most of the 32 the desktop app keeps.
    #[test]
    fn a_flapping_microphone_ends_its_log_lines_and_says_so() {
        let mut lines = MicLines::default();
        let logged: Vec<String> = (0..500)
            .flat_map(|_| [retry_line(1, Before::Unknown), back_line(1)])
            .filter_map(|line| lines.next(&line).map(str::to_owned))
            .collect();
        assert_eq!(logged.len(), 10);
        assert!(logged[..9].iter().all(|line| line != MIC_LINES_LAST));
        assert_eq!(
            logged[9],
            "microphone: no more lines about it are logged in this run"
        );
    }

    /// Only the exact `default` is the default. A name from a switch that `dmn-audio` would
    /// read as another (white space around it, or nothing else) opens nothing; one from the
    /// configuration is passed on as written, as it was before switches existed.
    #[test]
    fn only_default_is_the_default_and_a_padded_switched_name_opens_nothing() {
        for (name, switched) in [
            ("default", Some(None)),
            ("speech_out", Some(Some("speech_out"))),
            (
                "alsa_input.usb-Mic_x-00.mono",
                Some(Some("alsa_input.usb-Mic_x-00.mono")),
            ),
            ("Default", Some(Some("Default"))),
            ("", None),
            (" ", None),
            ("   ", None),
            (" default", None),
            ("default ", None),
            ("  default  ", None),
            (" speech_out", None),
            ("speech_out ", None),
        ] {
            assert_eq!(
                switched_name(name),
                switched.map(|named: Option<&str>| named.map(str::to_owned)),
                "{name:?}"
            );
        }
        assert_eq!(configured_name(None), None);
        assert_eq!(configured_name(Some("default")), None);
        assert_eq!(configured_name(Some(" mic ")), Some(" mic ".to_owned()));
        assert_eq!(configured_name(Some("mic")), Some("mic".to_owned()));
        assert!(Device::switched(" ").opened_as().is_none());
        assert_eq!(Device::switched("default").opened_as(), Some(None));
        for name in ["", " ", " mic", "mic "] {
            assert!(
                Device::configured(Some(name)).opened_as().is_none(),
                "{name:?}"
            );
        }
        assert_eq!(Device::configured(Some("default")).opened_as(), Some(None));
        assert_eq!(Device::configured(None).opened_as(), Some(None));
        assert_eq!(
            Device::configured(Some("mic")).opened_as(),
            Some(Some("mic"))
        );
        assert!(Device::switched(" ") != Device::switched("  "));
        assert!(Device::switched(" ") == Device::switched(" "));
    }

    #[test]
    fn a_switch_shows_which_sides_it_has_and_never_a_name() {
        let switch = DeviceSwitch {
            input: Some("alsa_input.FAKE-usb-mic".to_owned()),
            output: None,
        };
        let shown = format!("{:?}", Input::SwitchDevices(switch));
        assert_eq!(
            shown,
            "SwitchDevices(DeviceSwitch { input: Some(\"..\"), output: None })"
        );
    }

    /// What a test's [`Output`] wrote, shared with the test.
    #[derive(Clone, Default)]
    struct Written(Arc<Mutex<Vec<u8>>>);

    impl std::io::Write for Written {
        fn write(&mut self, bytes: &[u8]) -> std::io::Result<usize> {
            self.0.lock().unwrap().extend_from_slice(bytes);
            Ok(bytes.len())
        }

        fn flush(&mut self) -> std::io::Result<()> {
            Ok(())
        }
    }

    #[tokio::test]
    async fn the_managed_tone_counting_sink_receives_periodic_json_stats() {
        let mut session = session(Box::new(|_| Ok(Box::new(CountingSink::new(&[440.0])?))));
        let diagnostics = Written::default();
        session.out = Output::new(false, Box::new(diagnostics.clone())).diagnostics_only();
        let stats = Written::default();
        session.test_stats = Some(Output::new(true, Box::new(stats.clone())));
        session.timings.stats_every = Duration::from_millis(10);
        let (_stdin, inputs) = mpsc::unbounded_channel();
        session.inputs = watched(&session, inputs);
        let (mut joined, _closed) = room_that_closes_after(0);
        let (_sdk, events) = mpsc::unbounded_channel();
        joined.events = events;
        session.connected(joined);

        let line = tokio::select! {
            () = session.run() => panic!("the session ended before producing stats"),
            line = tokio::time::timeout(Duration::from_secs(2), async {
                loop {
                    if let Some(line) = stats.0.lock().unwrap().split(|&byte| byte == b'\n').next().filter(|line| !line.is_empty()) {
                        break line.to_vec();
                    }
                    tokio::time::sleep(Duration::from_millis(10)).await;
                }
            }) => line.expect("the tone-counting sink did not receive stats"),
        };
        let event: serde_json::Value = serde_json::from_slice(&line).unwrap();
        assert_eq!(event["event"], "stats");
        assert!(event["mix"]["frames"].is_number());
        assert!(!String::from_utf8_lossy(&diagnostics.0.lock().unwrap()).contains("stats"));
    }

    /// A managed session writes why the connection failed to the stream it was given, with
    /// the error's text scrubbed, and nothing else of its own state.
    #[tokio::test]
    async fn a_managed_session_writes_the_connection_failure_scrubbed_to_its_stream() {
        let open_sink: OpenSink = Box::new(|_| Ok(Box::new(CountingSink::new(&[])?) as BoxedSink));
        let mut session = session(open_sink);
        let written = Written::default();
        session.out = Output::new(false, Box::new(written.clone())).diagnostics_only();
        session
            .scrubber
            .always(&Secret::new("FAKE-login-token-do-not-print"));
        let jwt = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJwNyJ9.c2lnbmF0dXJlLWJ5dGVz";
        session.on_progress(Progress::Established(Err(Failure::Sdk(
            SdkError::scrubbed(format!(
                "could not connect: token FAKE-login-token-do-not-print and {jwt}\nsecond line"
            )),
        ))));
        let text = String::from_utf8(written.0.lock().unwrap().clone()).unwrap();
        assert!(
            text.starts_with(
                "not connected: connect failed (could not connect: token [redacted] and [redacted] second line);"
            ),
            "{text}"
        );
        assert_eq!(text.matches('\n').count(), 1, "one line: {text}");
        assert!(
            !text.contains("FAKE-login-token") && !text.contains("eyJ"),
            "{text}"
        );
    }
}
