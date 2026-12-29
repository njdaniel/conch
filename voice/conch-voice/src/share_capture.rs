//! The captures of a screen share's sound and their mix (`docs/design/linux-share-audio.md`
//! §5.1, §5.3, §11): one capture per eligible application output stream, by its
//! `object.serial`, mixed every 10 ms into one 48 kHz stereo frame for the share's track.
//!
//! Input: the audio system's graph ([`Graph`]: the application streams it lists, and a
//! capture of one of them by its serial), the Conch process tree ([`ReadTree`]), and the
//! application name and the [`Target`] of the owner's command (one application, matched to the
//! picked window or chosen, or everything but the call: `share_match.rs`). Output: one
//! [`StereoFrame`] every 10 ms on a bounded channel, for the track's audio source, and a
//! [`Report`] whenever what is being captured changes, with bounded stream decisions, the
//! [`Selection`] (what the sound is, and the applications playing), or a failure reason.
//! Owns: an [`Engine`]'s thread, every capture it opened, and their closing.
//!
//! What it keeps:
//!
//! - **One application stream per capture, and nothing else.** The only thing a capture is
//!   asked for is a [`CaptureSpec`]: a serial, 48 kHz, two channels and a ring. There is no
//!   field for a sink, a monitor or a fallback, so no spec this module builds can name one.
//!   On Linux the graph is `dmn-audio`'s application-stream capture and nothing else
//!   (`share_capture_linux.rs`).
//! - **The rule is evaluated on every change of the registry** (`share_eligibility.rs`), and
//!   every [`REEVALUATE_EVERY`] besides: a stream that appears is captured if the target
//!   takes it (`share_match.rs`: only the matched or chosen application's streams, unless
//!   everything but the call was asked for), one that goes is closed, and the count follows.
//!   The full look also closes failed captures. It opens them again if their applications
//!   are still playing and selected.
//!   The call's playback and Conch's own are left out before the target is looked at. The tree is read again with it, from `/proc`; when it
//!   cannot be, every capture is closed.
//! - **Fail closed, whole.** A tree that cannot be read is [`Report::NoProcessTree`]; an audio
//!   system that is gone, a capture that cannot be opened, or more eligible streams than
//!   [`MAX_CAPTURES`] is [`Report::NoPipewire`]. Each closes every capture: the share is never
//!   some applications silently. The mix goes on, silent, and the engine tries again every
//!   [`RETRY_EVERY`] while it runs; when the audio system is back it is reached afresh,
//!   since a connection that saw it go may never hear from it again.
//! - **Sound comes back whole (issue #3603).** After a failure a try opens nothing while a
//!   stream it began with still waits for its application pid: that is at most
//!   [`APP_PID_GRACE`] and a look. Then it opens all it wants at once, between two mixes,
//!   and the count is said before the next frame. A stream that comes while the try waits
//!   is not waited for, so streams that keep coming never keep the share silent; one still
//!   without its pid then is taken later, as any new stream is.
//! - **Never in the microphone's way.** The engine is a thread of its own. It hands each mix
//!   to a bounded queue ([`FRAME_QUEUE`]) and drops a frame, counted, when the queue is full;
//!   a capture whose ring has more than [`BACKLOG_FRAMES`] waiting, beyond the frames a late
//!   wake still has to mix, has the oldest dropped, counted. A wake late by less than a ring
//!   ([`CATCH_UP_FRAMES`]) mixes every frame the rings kept, so a busy computer delays the
//!   share's sound and does not cut it (issue #3314). Mixing uses fixed arrays and
//!   [`StereoMixer`] without allocating or taking locks. Reporting can inspect the audio
//!   system's error when a capture fails. Logs carry counts and reasons without names,
//!   serials or pids. The PipeWire callbacks are `dmn-audio`'s.
//! - **Closing is bounded and complete.** Captures are closed as a group, each on a short
//!   thread of its own, within [`STOP_BUDGET`] (inside `VoiceControlCaptureStopMS`), not one
//!   after another. A capture whose close is late is still closed by its thread, counted
//!   ([`ShareCounters::late_stops`]), and never left open: [`ShareCounters::open`] goes back
//!   to zero only when every capture has closed. An engine that is dropped stops.

use std::collections::{BTreeMap, BTreeSet};
use std::fmt;
use std::str::FromStr;
use std::sync::atomic::{AtomicBool, AtomicU64, AtomicUsize, Ordering};
use std::sync::{Arc, mpsc as std_mpsc};
use std::time::{Duration, Instant};

pub use conch_voice_api::VoiceControlShareAudioStreamV3 as StreamDecision;
use conch_voice_api::{
    VOICE_CONTROL_MAX_SHARE_AUDIO_LABEL_BYTES, VOICE_CONTROL_MAX_SHARE_AUDIO_SOURCES,
    VOICE_CONTROL_MAX_SHARE_AUDIO_STREAMS, VoiceControlShareAudioStreamReason as StreamReason,
};
use conch_voice_audio::{
    FRAME_LEN, FRAME_MS, SAMPLE_RATE, STEREO_SILENCE, StereoFrame, StereoMixer,
};
use tokio::sync::mpsc;

use crate::share_eligibility::{
    Deferral, Exclusion, NoTree, ProcessTree, Rule, StreamFacts, Verdict, judge,
};
pub use crate::share_match::{Decision, KeptDecision, Selection, SelectionKind, Selector, Target};

/// PipeWire's graph (Linux only).
#[cfg(target_os = "linux")]
#[path = "share_capture_linux.rs"]
pub mod linux;

/// The channels of a share's sound and of every capture of it.
pub const SHARE_CHANNELS: u32 = 2;
/// How much audio one capture's ring holds: the engine takes a frame every 10 ms.
pub const CAPTURE_RING_MS: u32 = 200;
/// The most streams captured at once: the most the state can count. Beyond it nothing is
/// captured (`no_pipewire`), rather than some applications and not others. At this bound
/// the rings hold 1024 × 200 ms of stereo audio, about 75 MiB, which is the deliberate cost
/// of never leaving an application out unannounced.
pub const MAX_CAPTURES: usize = VOICE_CONTROL_MAX_SHARE_AUDIO_SOURCES as usize;
/// How often the registry is looked at for a change.
pub const LOOK_EVERY: Duration = Duration::from_millis(50);
/// How often a failure (no audio system, no tree, a capture that would not open) is tried
/// again while the share's sound is still wanted.
pub const RETRY_EVERY: Duration = Duration::from_secs(1);
/// How often the rule is evaluated again whether or not the registry says it changed: the
/// process tree and a deferred stream's owning client can change without a new generation.
pub const REEVALUATE_EVERY: Duration = Duration::from_secs(1);
/// How long a stream whose `application.process.id` is not known yet waits before it is
/// captured. PipeWire lists a stream before its properties are all in, and that advisory pid
/// is how a stream played through `pipewire-pulse` (whose client pid is the proxy's) is known
/// to be Conch's own; a stream that still has none after this is captured. Well inside the
/// first count's limit (`share_audio::FIRST_COUNT_LIMIT`, 1 s).
pub const APP_PID_GRACE: Duration = Duration::from_millis(150);
/// The longest the count is held back while streams wait for their application pid: then it
/// is said anyway, so that streams that keep coming without one never hold it for good.
pub const MAX_COUNT_HOLD: Duration = Duration::from_millis(300);
const _: () = assert!(MAX_COUNT_HOLD.as_millis() == 2 * APP_PID_GRACE.as_millis());
/// How long closing every capture is given, together: within the protocol's 500 ms.
pub const STOP_BUDGET: Duration = Duration::from_millis(400);
/// Frames a capture may have waiting, beyond those a late wake still has to mix, before the
/// oldest are dropped.
pub const BACKLOG_FRAMES: usize = 4;
/// The most frames one wake of the engine makes up for after it was late: as many as a
/// capture's ring holds, so that a wake late by less than the ring loses nothing the rings
/// kept (issue #3314). Later than that, the rings themselves have lost audio.
pub const CATCH_UP_FRAMES: usize = (CAPTURE_RING_MS / FRAME_MS) as usize;
/// Mixed frames that may wait for the track's audio source: a whole catch-up and the backlog,
/// so that the frames one late wake makes up for are handed on and not dropped at the queue.
pub const FRAME_QUEUE: usize = CATCH_UP_FRAMES + BACKLOG_FRAMES;
/// The stack of a thread that closes one capture.
const STOPPER_STACK: usize = 256 * 1024;

/// What one capture is asked to be: an application output stream, by its `object.serial`,
/// at 48 kHz in two channels. It has no field for a sink, a sink's monitor or a fallback,
/// so none can be asked for.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct CaptureSpec {
    /// The application stream's `object.serial`.
    pub serial: u64,
    /// Always [`SAMPLE_RATE`].
    pub rate: u32,
    /// Always [`SHARE_CHANNELS`].
    pub channels: u32,
    /// Always [`CAPTURE_RING_MS`].
    pub ring_ms: u32,
}

impl CaptureSpec {
    /// The one way a spec is made: the stream's serial, and the share's format.
    #[must_use]
    pub const fn of_stream(serial: u64) -> Self {
        Self {
            serial,
            rate: SAMPLE_RATE,
            channels: SHARE_CHANNELS,
            ring_ms: CAPTURE_RING_MS,
        }
    }
}

/// The application streams the audio system lists now.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct Registry {
    /// Changes whenever the registry does.
    pub generation: u64,
    /// Every application output stream.
    pub streams: Vec<StreamFacts>,
}

/// What a look at the graph found.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Look {
    /// Nothing changed since the generation given.
    Unchanged,
    /// The registry now.
    Changed(Registry),
    /// The audio system is gone.
    Lost,
}

/// A capture that could not be opened. Why is not kept: it may name a stream.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct OpenFailed;

/// The audio system's graph, as the engine uses it. On Linux, PipeWire through `dmn-audio`
/// (`share_capture_linux.rs`); in the tests and behind `--test-share-source`, a synthetic one.
pub trait Graph: Send {
    /// The registry, if it changed since `since` (always, for `None`).
    fn look(&mut self, since: Option<u64>) -> Look;

    /// Opens a capture of one application stream.
    ///
    /// # Errors
    ///
    /// [`OpenFailed`] if the audio system would not open it.
    fn open_capture(&mut self, spec: CaptureSpec) -> Result<Box<dyn Capture>, OpenFailed>;
}

/// How a capture is doing.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Health {
    /// Connecting, or the format is not settled yet.
    Waiting,
    /// Delivering 48 kHz stereo.
    Streaming,
    /// It reports delivery at another rate or channel count.
    WrongFormat,
    /// The audio system rejected the negotiated format.
    FormatNotSupported,
    /// The stream it captured is gone, or the capture failed.
    Ended,
}

impl Health {
    fn reason(self) -> StreamReason {
        match self {
            Self::Streaming | Self::Waiting => StreamReason::Captured,
            Self::WrongFormat => StreamReason::WrongFormat,
            Self::FormatNotSupported => StreamReason::FormatNotSupported,
            Self::Ended => StreamReason::StreamEnded,
        }
    }
}

/// What one take from a capture gave.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub struct Taken {
    /// Whether a whole frame was written.
    pub frame: bool,
    /// Frames dropped first because too many were waiting.
    pub dropped: u64,
}

/// One open capture of one application stream.
pub trait Capture: Send {
    /// How it is doing.
    fn health(&self) -> Health;
    /// Writes the next whole frame into `frame` if the capture is streaming in the share's
    /// format and a frame is waiting, after dropping (and counting) the oldest of those beyond
    /// `keep` whole frames: [`BACKLOG_FRAMES`] and the frames this wake of the engine still
    /// has to mix after this one.
    fn take(&mut self, frame: &mut StereoFrame, keep: usize) -> Taken;
    /// Closes it. May wait for the audio system; called on a thread of its own.
    fn stop(self: Box<Self>);
}

/// Opens the graph: `true` after the audio system was lost, when a connection that saw it go
/// must not be used again. `None` when it cannot be reached.
pub type OpenGraph = Arc<dyn Fn(bool) -> Option<Box<dyn Graph>> + Send + Sync>;

/// Reads the Conch process tree now.
pub type ReadTree = Arc<dyn Fn() -> Result<ProcessTree, NoTree> + Send + Sync>;

/// Where a share's sound can be captured from.
#[derive(Clone)]
pub struct Captures {
    /// The audio system's graph.
    pub graph: OpenGraph,
    /// The Conch process tree.
    pub tree: ReadTree,
    /// This process's pid, whose playback is never captured.
    pub own_pid: Option<u32>,
}

/// How this helper can capture a share's sound, fixed when it starts.
#[derive(Clone)]
pub enum ShareSource {
    /// Not on this platform: a request is `unavailable` with `unsupported`.
    Unsupported,
    /// From this graph.
    Captures(Captures),
}

impl fmt::Debug for ShareSource {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            ShareSource::Unsupported => f.write_str("Unsupported"),
            ShareSource::Captures(_) => f.write_str("Captures(..)"),
        }
    }
}

/// What the engine says of what it captures.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Report {
    /// This many captures are waiting or streaming in the share's format.
    Sources(usize),
    /// The audio system cannot be reached, or a capture could not be opened: nothing is
    /// captured, and the mix is silence.
    NoPipewire,
    /// What to leave out cannot be worked out: nothing is captured, and the mix is silence.
    NoProcessTree,
    /// The engine has ended and every capture was told to close. A close that outlasts
    /// [`STOP_BUDGET`] ends after this report ([`ShareCounters::open`] says when).
    Closed,
}

/// A report, with the engine it came from.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Reported {
    /// The engine's number.
    pub generation: u64,
    /// What it said.
    pub report: Report,
    /// The local view of the streams, while the capture route is running.
    pub streams: Option<Arc<[StreamDecision]>>,
    /// What the sound is and the applications playing, while the capture route is running.
    pub selection: Option<Arc<Selection>>,
}

fn display_label(label: Option<&str>) -> String {
    let label = label.unwrap_or_default();
    if label.contains(['/', '\\']) {
        return String::new();
    }
    let mut bytes = 0;
    label
        .trim()
        .chars()
        .filter(|c| {
            !c.is_control() && !matches!(c, '\u{202a}'..='\u{202e}' | '\u{2066}'..='\u{2069}')
        })
        .take_while(|c| {
            bytes += c.len_utf8() + usize::from(*c == '"');
            bytes <= VOICE_CONTROL_MAX_SHARE_AUDIO_LABEL_BYTES
        })
        .collect()
}

struct Candidate {
    application: String,
    media: String,
    verdict: Verdict,
}

impl Candidate {
    fn reason(&self, capture_reasons: &[(u64, StreamReason)]) -> StreamReason {
        match self.verdict {
            Verdict::Excluded(Exclusion::OwnPlayback | Exclusion::CallClient) => {
                StreamReason::CallPlayback
            }
            Verdict::Excluded(Exclusion::ClientInTree) => StreamReason::ConchClient,
            Verdict::Excluded(Exclusion::ApplicationInTree) => StreamReason::ConchApplication,
            Verdict::Excluded(Exclusion::ApplicationName) => StreamReason::ConchName,
            Verdict::Deferred(Deferral::NoClientPid) => StreamReason::UnknownOwner,
            Verdict::Deferred(Deferral::NoSerial) => StreamReason::MissingTarget,
            Verdict::Eligible(serial) => capture_reasons
                .binary_search_by_key(&serial, |&(serial, _)| serial)
                .map_or(StreamReason::AwaitingApplication, |index| {
                    capture_reasons[index].1
                }),
        }
    }
}

/// What the captures have done, for the log and the tests. Counts only.
#[derive(Debug, Default)]
pub struct ShareCounters {
    /// Captures open now.
    pub open: AtomicUsize,
    /// Captures opened, ever.
    pub opened: AtomicU64,
    /// Frames mixed.
    pub mixed: AtomicU64,
    /// Frames dropped: from a ring that had too many waiting, or for a full queue.
    pub dropped: AtomicU64,
    /// Captures whose close took longer than [`STOP_BUDGET`].
    pub late_stops: AtomicU64,
}

enum Command {
    Rename(String),
    Retarget(Target, KeptDecision),
}

/// The state after a failure, until a try has opened everything it wants.
struct Recovering {
    /// Why nothing is captured.
    problem: Report,
    /// While a try waits: the streams that had no application pid when it began, all of
    /// which it waits for. `None` between tries.
    awaited: Option<BTreeSet<u64>>,
}

/// When the engine next mixes, looks at the registry and evaluates it in full.
struct Schedule {
    next_tick: Instant,
    next_look: Instant,
    next_full: Instant,
    /// The next look evaluates the rule even if the registry has not changed.
    force: bool,
}

impl Schedule {
    fn new(now: Instant) -> Self {
        Self {
            next_tick: now,
            next_look: now,
            next_full: now + REEVALUATE_EVERY,
            force: true,
        }
    }
}

/// The captures of one share's sound and their mix, on a thread of its own.
pub struct Engine {
    commands: std_mpsc::Sender<Command>,
    stop: Arc<AtomicBool>,
    generation: u64,
}

impl Engine {
    /// A test engine that never sends a capture-closed report.
    #[cfg(test)]
    pub(crate) fn unresponsive() -> Self {
        Self {
            commands: std_mpsc::channel().0,
            stop: Arc::default(),
            generation: 0,
        }
    }

    /// Starts capturing: the rule is evaluated at once, and then on every change.
    ///
    /// # Errors
    ///
    /// What the operating system said if the thread could not be started; nothing was
    /// opened then.
    pub fn spawn(
        captures: &Captures,
        application_name: String,
        selector: Selector,
        generation: u64,
        frames: mpsc::Sender<StereoFrame>,
        reports: mpsc::UnboundedSender<Reported>,
        counters: Arc<ShareCounters>,
    ) -> std::io::Result<Self> {
        let (commands, received) = std_mpsc::channel();
        let stop = Arc::new(AtomicBool::new(false));
        let worker = Worker::new(
            captures,
            application_name,
            selector,
            generation,
            frames,
            reports,
            counters,
        );
        let stopping = Arc::clone(&stop);
        std::thread::Builder::new()
            .name("conch-voice-share".to_owned())
            .spawn(move || worker.run(&received, &stopping))?;
        Ok(Self {
            commands,
            stop,
            generation,
        })
    }

    /// The engine's number, which its reports carry.
    #[must_use]
    pub fn generation(&self) -> u64 {
        self.generation
    }

    /// Leaves out this application name from now on: the rule is evaluated again.
    pub fn rename(&self, application_name: String) {
        let _ = self.commands.send(Command::Rename(application_name));
    }

    /// Captures for this target from now on, matched afresh (a new request, with its own
    /// `kept` decision): the rule is evaluated again.
    pub fn retarget(&self, target: Target, kept: KeptDecision) {
        let _ = self.commands.send(Command::Retarget(target, kept));
    }

    /// Closes every capture and ends; [`Report::Closed`] says when it has.
    pub fn stop(&self) {
        self.stop.store(true, Ordering::SeqCst);
    }
}

impl Drop for Engine {
    fn drop(&mut self) {
        self.stop();
    }
}

impl fmt::Debug for Engine {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Engine")
            .field("generation", &self.generation)
            .finish_non_exhaustive()
    }
}

/// Closes `captures` together, each on a thread of its own, and waits at most `budget` for
/// all of them. Says how many were late; their threads close them all the same.
pub fn stop_group(
    captures: Vec<Box<dyn Capture>>,
    budget: Duration,
    counters: &Arc<ShareCounters>,
) -> usize {
    let count = captures.len();
    if count == 0 {
        return 0;
    }
    let (done, finished) = std_mpsc::channel();
    for capture in captures {
        let closing = Closing {
            capture: Some(capture),
            counters: Arc::clone(counters),
            done: done.clone(),
        };
        // If no thread can be had, the closure is dropped here, and `Closing` closes the
        // capture where it stands.
        let _ = std::thread::Builder::new()
            .name("conch-voice-share-stop".to_owned())
            .stack_size(STOPPER_STACK)
            .spawn(move || drop(closing));
    }
    drop(done);
    let deadline = Instant::now() + budget;
    let mut closed = 0;
    while closed < count {
        let left = deadline.saturating_duration_since(Instant::now());
        match finished.recv_timeout(left) {
            Ok(()) => closed += 1,
            Err(_) => break,
        }
    }
    let late = count - closed;
    if late > 0 {
        counters
            .late_stops
            .fetch_add(late as u64, Ordering::Relaxed);
        log::warn!(
            "share audio: {late} of {count} captures took longer than {} ms to close; they are closing",
            budget.as_millis()
        );
    }
    late
}

/// One capture being closed: closed when this is dropped, on whatever thread drops it.
struct Closing {
    capture: Option<Box<dyn Capture>>,
    counters: Arc<ShareCounters>,
    done: std_mpsc::Sender<()>,
}

impl Drop for Closing {
    fn drop(&mut self) {
        if let Some(capture) = self.capture.take() {
            capture.stop();
            self.counters.open.fetch_sub(1, Ordering::SeqCst);
        }
        let _ = self.done.send(());
    }
}

struct Worker {
    open_graph: OpenGraph,
    tree: ReadTree,
    own_pid: Option<u32>,
    name: String,
    /// Which eligible streams the share carries (`share_match.rs`).
    selector: Selector,
    /// What the selector last said, while the route runs.
    selection: Option<Arc<Selection>>,
    graph: Option<Box<dyn Graph>>,
    /// The audio system was lost: the next graph is reached afresh.
    lost: bool,
    /// The registry's generation last evaluated.
    seen: Option<u64>,
    captures: BTreeMap<u64, Box<dyn Capture>>,
    /// A reusable snapshot in capture serial order, shared by the count and the list.
    capture_reasons: Vec<(u64, StreamReason)>,
    candidates: Vec<Candidate>,
    /// Eligible streams whose application pid is not known yet, with when each was first
    /// seen so: captured once [`APP_PID_GRACE`] has passed without one (`reconcile`).
    pending: BTreeMap<u64, Instant>,
    /// Since when the count has been held back for `pending`, while it is.
    held_since: Option<Instant>,
    /// Eligible streams with no application pid yet, captured or not, with when each was
    /// first seen so: for the lone application's decision (`Selector::select_settling`).
    unpidded: BTreeMap<u64, Instant>,
    /// Set from a failure until everything wanted is open again: nothing is captured.
    recovering: Option<Recovering>,
    /// The time, as the schedule and the waits see it: [`Instant::now`] but in tests.
    clock: Box<dyn Fn() -> Instant + Send>,
    /// The report last sent.
    sent: Option<Reported>,
    generation: u64,
    frames: mpsc::Sender<StereoFrame>,
    reports: mpsc::UnboundedSender<Reported>,
    counters: Arc<ShareCounters>,
    mixer: StereoMixer,
    scratch: StereoFrame,
    out: StereoFrame,
}

/// How many frames are due at `now` when the next one was due at `next_tick`, one every
/// `frame`: none before it, then one more each `frame` since, at most [`CATCH_UP_FRAMES`].
fn due_frames(next_tick: Instant, now: Instant, frame: Duration) -> usize {
    if next_tick > now || frame.is_zero() {
        return 0;
    }
    let behind = now.duration_since(next_tick).as_nanos() / frame.as_nanos();
    usize::try_from(behind)
        .map_or(CATCH_UP_FRAMES, |behind| behind.saturating_add(1))
        .min(CATCH_UP_FRAMES)
}

impl Worker {
    /// A worker that has looked at nothing yet and captures nothing.
    fn new(
        captures: &Captures,
        application_name: String,
        selector: Selector,
        generation: u64,
        frames: mpsc::Sender<StereoFrame>,
        reports: mpsc::UnboundedSender<Reported>,
        counters: Arc<ShareCounters>,
    ) -> Self {
        Self {
            open_graph: Arc::clone(&captures.graph),
            tree: Arc::clone(&captures.tree),
            own_pid: captures.own_pid,
            selector,
            unpidded: BTreeMap::new(),
            name: application_name,
            selection: None,
            graph: None,
            lost: false,
            seen: None,
            captures: BTreeMap::new(),
            capture_reasons: Vec::new(),
            candidates: Vec::new(),
            pending: BTreeMap::new(),
            held_since: None,
            recovering: None,
            clock: Box::new(Instant::now),
            sent: None,
            generation,
            frames,
            reports,
            counters,
            mixer: StereoMixer::new(),
            scratch: STEREO_SILENCE,
            out: STEREO_SILENCE,
        }
    }

    fn run(mut self, commands: &std_mpsc::Receiver<Command>, stop: &AtomicBool) {
        let mut at = Schedule::new((self.clock)());
        while !stop.load(Ordering::SeqCst) {
            while let Ok(command) = commands.try_recv() {
                self.obey(command, &mut at);
            }
            let wake = self.turn(&mut at, stop);
            std::thread::sleep(wake.saturating_duration_since((self.clock)()));
        }
        self.close_all();
        log::info!(
            "share audio: stopped after {} frames, {} dropped",
            self.counters.mixed.load(Ordering::Relaxed),
            self.counters.dropped.load(Ordering::Relaxed)
        );
        let _ = self.reports.send(Reported {
            generation: self.generation,
            report: Report::Closed,
            streams: None,
            selection: None,
        });
    }

    /// Takes the owner's command: the rule is evaluated again at once.
    fn obey(&mut self, command: Command, at: &mut Schedule) {
        match command {
            Command::Rename(name) => {
                self.selector.rename(&name);
                self.name = name;
            }
            Command::Retarget(target, kept) => {
                self.selector = Selector::kept(target, &self.name, kept);
            }
        }
        // What is wanted may be other streams now: a try that waits begins again.
        if let Some(recovering) = &mut self.recovering {
            recovering.awaited = None;
        }
        at.force = true;
        at.next_look = (self.clock)();
    }

    /// One turn of the engine: whatever is due is done, and it says when to wake next.
    fn turn(&mut self, at: &mut Schedule, stop: &AtomicBool) -> Instant {
        let frame = Duration::from_millis(u64::from(FRAME_MS));
        if (self.clock)() >= at.next_full {
            let ended = self
                .captures
                .extract_if(.., |_, capture| capture.health() == Health::Ended)
                .map(|(_, capture)| capture)
                .collect();
            stop_group(ended, STOP_BUDGET, &self.counters);
            at.force = true;
            at.next_full = (self.clock)() + REEVALUATE_EVERY;
        }
        if (self.clock)() >= at.next_look {
            self.look(at.force, stop);
            // A stream waiting for its application pid is looked at again on the next
            // look, whether or not the registry changes.
            let now = (self.clock)();
            at.force = self.recovering.is_some()
                || !self.pending.is_empty()
                || self
                    .unpidded
                    .values()
                    .any(|since| now.duration_since(*since) < APP_PID_GRACE);
            // Between tries the next look is the retry. A try that waits looks as often
            // as usual, to open as soon as its wait is over.
            let between_tries = self
                .recovering
                .as_ref()
                .is_some_and(|recovering| recovering.awaited.is_none());
            at.next_look = now
                + if between_tries {
                    RETRY_EVERY
                } else {
                    LOOK_EVERY
                };
            self.report();
        }
        at.next_tick = self.mix_due(at.next_tick, (self.clock)(), frame);
        self.report();
        at.next_tick.min(at.next_look)
    }

    /// Looks at the registry, and when it changed (or `force`), evaluates the rule again.
    fn look(&mut self, force: bool, stop: &AtomicBool) {
        if self.graph.is_none() {
            match (self.open_graph)(self.lost) {
                Some(graph) => {
                    self.graph = Some(graph);
                    self.seen = None;
                    self.lost = false;
                }
                None => {
                    self.fail(Report::NoPipewire, "the audio system cannot be reached");
                    return;
                }
            }
        }
        let since = if force { None } else { self.seen };
        let looked = match self.graph.as_mut() {
            Some(graph) => graph.look(since),
            None => return,
        };
        match looked {
            Look::Unchanged => {}
            Look::Lost => {
                self.graph = None;
                self.lost = true;
                self.fail(Report::NoPipewire, "the audio system was lost");
            }
            Look::Changed(registry) => {
                self.seen = Some(registry.generation);
                self.reconcile(&registry.streams, stop);
            }
        }
    }

    /// Opens a capture of every eligible stream not yet captured and closes every other.
    fn reconcile(&mut self, streams: &[StreamFacts], stop: &AtomicBool) {
        let (tree, own_pid) = match (self.tree)()
            .and_then(|tree| Ok((tree, self.own_pid.ok_or(NoTree::OwnPidUnknown)?)))
        {
            Ok(facts) => facts,
            Err(no) => {
                self.fail(Report::NoProcessTree, no.reason());
                return;
            }
        };
        let rule = Rule {
            own_pid,
            tree: &tree,
            application_name: &self.name,
        };
        let mut eligible = Vec::new();
        self.candidates.clear();
        for stream in streams {
            let verdict = judge(stream, rule);
            if let Verdict::Eligible(serial) = verdict {
                eligible.push((serial, stream));
            }
            if self.candidates.len() < VOICE_CONTROL_MAX_SHARE_AUDIO_STREAMS {
                self.candidates.push(Candidate {
                    application: display_label(stream.application_name.as_deref()),
                    media: display_label(stream.media_name.as_deref()),
                    verdict,
                });
            }
        }
        // The eligible streams still in their wait for an application pid: no lone
        // application is taken on their account until it is over.
        let now = (self.clock)();
        let unpidded = std::mem::take(&mut self.unpidded);
        for (serial, stream) in &eligible {
            if stream.application_process_id.is_none() {
                self.unpidded
                    .insert(*serial, unpidded.get(serial).copied().unwrap_or(now));
            }
        }
        let waiting: BTreeSet<u64> = self
            .unpidded
            .iter()
            .filter(|(_, since)| now.duration_since(**since) < APP_PID_GRACE)
            .map(|(serial, _)| *serial)
            .collect();
        // Only what the target takes, of what the rule let through: never more.
        let (wanted, selection) = self.selector.select_settling(eligible, &waiting);
        if self.selection.as_deref() != Some(&selection) {
            self.selection = Some(Arc::new(selection));
        }
        if wanted.len() > MAX_CAPTURES {
            log::warn!(
                "share audio: {} streams may be captured, more than {MAX_CAPTURES}",
                wanted.len()
            );
            self.fail(Report::NoPipewire, "too many streams to capture them all");
            return;
        }
        let gone: Vec<u64> = self
            .captures
            .keys()
            .filter(|serial| !wanted.contains(serial))
            .copied()
            .collect();
        let closing: Vec<Box<dyn Capture>> = gone
            .iter()
            .filter_map(|serial| self.captures.remove(serial))
            .collect();
        stop_group(closing, STOP_BUDGET, &self.counters);
        // A stream with no application pid yet may still turn out to be Conch's own when it
        // comes: it waits, from when it was first seen so, for at most `APP_PID_GRACE`.
        let now = (self.clock)();
        let waited = std::mem::take(&mut self.pending);
        let mut opening = Vec::with_capacity(wanted.len());
        for serial in wanted {
            if self.captures.contains_key(&serial) {
                continue;
            }
            let pid_known = streams.iter().any(|stream| {
                stream.serial == Some(serial) && stream.application_process_id.is_some()
            });
            let since = waited.get(&serial).copied().unwrap_or(now);
            if pid_known || now.duration_since(since) >= APP_PID_GRACE {
                opening.push((serial, since));
            } else {
                self.pending.insert(serial, since);
            }
        }
        if let Some(recovering) = &mut self.recovering {
            let awaited = recovering
                .awaited
                .get_or_insert_with(|| self.pending.keys().copied().collect());
            if awaited
                .iter()
                .any(|serial| self.pending.contains_key(serial))
            {
                // Nothing is opened yet. Those that are ready keep the time their wait
                // began, so that they are not made to wait again.
                self.pending.extend(opening);
                self.candidates.clear();
                self.selection = None;
                return;
            }
        }
        for (serial, _) in opening {
            if stop.load(Ordering::SeqCst) {
                return;
            }
            let Some(graph) = self.graph.as_mut() else {
                return;
            };
            match graph.open_capture(CaptureSpec::of_stream(serial)) {
                Ok(capture) => {
                    self.counters.open.fetch_add(1, Ordering::SeqCst);
                    self.counters.opened.fetch_add(1, Ordering::Relaxed);
                    self.captures.insert(serial, capture);
                }
                Err(OpenFailed) => {
                    self.fail(Report::NoPipewire, "a capture could not be opened");
                    return;
                }
            }
        }
        if self.recovering.take().is_some() {
            log::info!("share audio: capturing again");
        }
    }

    /// Nothing can be captured: every capture is closed, and the mix is silence.
    fn fail(&mut self, problem: Report, why: &str) {
        if self.recovering.as_ref().map(|r| r.problem) != Some(problem) {
            log::warn!("share audio: nothing is captured: {why}");
        }
        self.recovering = Some(Recovering {
            problem,
            awaited: None,
        });
        self.pending.clear();
        self.candidates.clear();
        self.selection = None;
        self.close_all();
    }

    fn close_all(&mut self) {
        let all: Vec<Box<dyn Capture>> = std::mem::take(&mut self.captures).into_values().collect();
        stop_group(all, STOP_BUDGET, &self.counters);
    }

    /// Mixes the frames due at `now`, one every `frame` from `next_tick` (at most
    /// [`CATCH_UP_FRAMES`]), and says when the next one is due.
    fn mix_due(&mut self, mut next_tick: Instant, now: Instant, frame: Duration) -> Instant {
        let due = due_frames(next_tick, now, frame);
        for made in 0..due {
            // The frames still to be mixed in this wake are waiting in the rings: they
            // are kept for it, not dropped as a backlog by the first take (issue #3314).
            self.mix_one(BACKLOG_FRAMES + (due - 1 - made));
            next_tick += frame;
        }
        if next_tick <= now {
            // Too far behind: the rest is not made up for.
            next_tick = now + frame;
        }
        next_tick
    }

    /// One tick: a frame of each capture that has one, mixed, and handed on. Each capture
    /// keeps at most `keep` frames waiting before its frame is taken (`Capture::take`).
    fn mix_one(&mut self, keep: usize) {
        for capture in self.captures.values_mut() {
            let taken = capture.take(&mut self.scratch, keep);
            if taken.dropped > 0 {
                self.counters
                    .dropped
                    .fetch_add(taken.dropped, Ordering::Relaxed);
            }
            if taken.frame {
                self.mixer.add(&self.scratch);
            }
        }
        self.mixer.finish(&mut self.out);
        self.counters.mixed.fetch_add(1, Ordering::Relaxed);
        if let Err(mpsc::error::TrySendError::Full(_)) = self.frames.try_send(self.out) {
            self.counters.dropped.fetch_add(1, Ordering::Relaxed);
        }
    }

    /// Says what is being captured, if that changed.
    fn report(&mut self) {
        // While a stream waits for its application pid the count is not final: it is said
        // once that wait is over, within `APP_PID_GRACE` and a look, and at the latest after
        // `MAX_COUNT_HOLD` however many keep coming. A failure clears the wait (`fail`), so
        // it is never held back. Nor is the count that ends one: its sound starts with the
        // next frame.
        let now = (self.clock)();
        let after_failure = self
            .sent
            .as_ref()
            .is_some_and(|sent| !matches!(sent.report, Report::Sources(_)));
        if self.pending.is_empty() || after_failure {
            self.held_since = None;
        } else if now.duration_since(*self.held_since.get_or_insert(now)) < MAX_COUNT_HOLD {
            return;
        }
        self.capture_reasons.clear();
        self.capture_reasons.extend(
            self.captures
                .iter()
                .map(|(&serial, capture)| (serial, capture.health().reason())),
        );
        let problem = self.recovering.as_ref().map(|r| r.problem);
        let report = problem.unwrap_or_else(|| {
            Report::Sources(
                self.capture_reasons
                    .iter()
                    .filter(|(_, reason)| *reason == StreamReason::Captured)
                    .count(),
            )
        });
        let decisions = self.candidates.iter().map(|s| {
            (
                s.application.as_str(),
                s.media.as_str(),
                s.reason(&self.capture_reasons),
            )
        });
        let selection = matches!(report, Report::Sources(_))
            .then(|| self.selection.clone())
            .flatten();
        if let Some(sent) = &self.sent
            && sent.report == report
            && sent.selection == selection
            && decisions
                .clone()
                .eq(sent.streams.iter().flat_map(|streams| {
                    streams
                        .iter()
                        .map(|s| (s.application.as_str(), s.media.as_str(), s.reason))
                }))
        {
            return;
        }
        let streams = matches!(report, Report::Sources(_)).then(|| {
            decisions
                .map(|(application, media, reason)| StreamDecision {
                    application: application.to_owned(),
                    media: media.to_owned(),
                    reason,
                })
                .collect()
        });
        let reported = Reported {
            generation: self.generation,
            report,
            streams,
            selection,
        };
        self.sent = Some(reported.clone());
        let _ = self.reports.send(reported);
    }
}

/// The amplitude of each tone of `--test-share-source`.
pub const SYNTHETIC_AMPLITUDE: f32 = 0.25;
/// The tone of the synthetic stream that stands for this helper's own playback: never in the
/// mix, which is what a test of the published track can listen for.
pub const SYNTHETIC_OWN_TONE_HZ: f32 = 1_250.0;

/// `--test-share-source tone:<hz>[,<hz>...]`: one synthetic application stream per tone, as
/// if other applications were playing them, and one more of [`SYNTHETIC_OWN_TONE_HZ`] owned
/// by this helper, which the rule must leave out. Test only: nothing on the control channel
/// can choose it.
#[derive(Debug, Clone, PartialEq)]
pub struct SyntheticSpec {
    tones: Vec<f32>,
}

impl SyntheticSpec {
    /// The tones of the other applications' streams.
    #[must_use]
    pub fn tones(&self) -> &[f32] {
        &self.tones
    }
}

impl FromStr for SyntheticSpec {
    type Err = String;

    fn from_str(text: &str) -> Result<Self, String> {
        let nyquist = SAMPLE_RATE as f32 / 2.0;
        let usage = || {
            format!("expected tone:<hz>[,<hz>...], each above 0 and below {nyquist} Hz, at most 16")
        };
        let list = text.strip_prefix("tone:").ok_or_else(usage)?;
        let tones = list
            .split(',')
            .map(|hz| match hz.trim().parse::<f32>() {
                Ok(hz) if hz > 0.0 && hz < nyquist => Ok(hz),
                _ => Err(usage()),
            })
            .collect::<Result<Vec<f32>, String>>()?;
        if tones.is_empty() || tones.len() > 16 {
            return Err(usage());
        }
        Ok(Self { tones })
    }
}

/// The pid the synthetic streams' fake parent has: not a real process's.
const SYNTHETIC_PARENT: u32 = u32::MAX - 1;

/// The source behind `--test-share-source`: a synthetic graph, a fake process tree of this
/// helper under a fake parent, and this process's own pid. The rule, the engine, the mix and
/// the track are the real ones.
#[must_use]
pub fn synthetic_source(spec: &SyntheticSpec) -> ShareSource {
    let own = std::process::id();
    let tones = spec.tones.clone();
    let graph: OpenGraph =
        Arc::new(move |_| Some(Box::new(SyntheticGraph::new(own, &tones)) as Box<dyn Graph>));
    let tree: ReadTree = Arc::new(move || {
        ProcessTree::build(Some(own), SYNTHETIC_PARENT, &[(own, SYNTHETIC_PARENT)])
    });
    ShareSource::Captures(Captures {
        graph,
        tree,
        own_pid: Some(own),
    })
}

/// A graph whose streams are tones: the other applications', and this helper's own.
pub struct SyntheticGraph {
    streams: Vec<(StreamFacts, f32)>,
}

impl SyntheticGraph {
    /// The streams of `tones`, each from a process that is not Conch's, and this helper's
    /// own at [`SYNTHETIC_OWN_TONE_HZ`].
    #[must_use]
    pub fn new(own_pid: u32, tones: &[f32]) -> Self {
        let mut streams = vec![(
            StreamFacts {
                application_binary: None,
                serial: Some(1),
                sec_pid: Some(own_pid),
                application_process_id: Some(own_pid),
                application_name: Some("conch-voice".to_owned()),
                media_name: None,
            },
            SYNTHETIC_OWN_TONE_HZ,
        )];
        for (at, hz) in tones.iter().enumerate() {
            let at = u32::try_from(at).unwrap_or(0);
            let pid = SYNTHETIC_PARENT - 1 - at;
            streams.push((
                StreamFacts {
                    application_binary: None,
                    serial: Some(u64::from(at) + 2),
                    sec_pid: Some(pid),
                    application_process_id: Some(pid),
                    application_name: Some(format!("synthetic-{at}")),
                    media_name: None,
                },
                *hz,
            ));
        }
        Self { streams }
    }
}

impl Graph for SyntheticGraph {
    fn look(&mut self, since: Option<u64>) -> Look {
        if since == Some(1) {
            return Look::Unchanged;
        }
        Look::Changed(Registry {
            generation: 1,
            streams: self
                .streams
                .iter()
                .map(|(facts, _)| facts.clone())
                .collect(),
        })
    }

    fn open_capture(&mut self, spec: CaptureSpec) -> Result<Box<dyn Capture>, OpenFailed> {
        let hz = self
            .streams
            .iter()
            .find(|(facts, _)| facts.serial == Some(spec.serial))
            .map(|(_, hz)| *hz)
            .ok_or(OpenFailed)?;
        Ok(Box::new(ToneCapture::new(hz, SYNTHETIC_AMPLITUDE)))
    }
}

/// A capture that is a steady stereo tone, a frame whenever it is asked.
#[derive(Debug, Clone)]
pub struct ToneCapture {
    step: f64,
    phase: f64,
    amplitude: f32,
}

impl ToneCapture {
    /// A tone of `hz` at `amplitude`, the same on both channels.
    #[must_use]
    pub fn new(hz: f32, amplitude: f32) -> Self {
        Self {
            step: std::f64::consts::TAU * f64::from(hz) / f64::from(SAMPLE_RATE),
            phase: 0.0,
            amplitude,
        }
    }
}

impl Capture for ToneCapture {
    fn health(&self) -> Health {
        Health::Streaming
    }

    fn take(&mut self, frame: &mut StereoFrame, _keep: usize) -> Taken {
        for pair in frame.chunks_exact_mut(2) {
            let sample = self.amplitude * self.phase.sin() as f32;
            pair[0] = sample;
            pair[1] = sample;
            self.phase = (self.phase + self.step) % std::f64::consts::TAU;
        }
        Taken {
            frame: true,
            dropped: 0,
        }
    }

    fn stop(self: Box<Self>) {}
}

// A stereo frame is two of the microphone's frames: the SDK is given it whole.
const _: () = assert!(conch_voice_audio::STEREO_FRAME_LEN == 2 * FRAME_LEN);

#[cfg(test)]
mod tests {
    use std::sync::Mutex;

    use super::*;
    use crate::share_eligibility::{ProcessRow, ProcessTree, eligible};

    const OWN: u32 = 4100;
    const PARENT: u32 = 4000;
    /// A second Conch desktop on this computer, in the same call, and its helper (#1999).
    const OTHER_DESKTOP: u32 = 6000;
    const OTHER_HELPER: u32 = 6100;

    fn tree() -> Result<ProcessTree, NoTree> {
        let row = |pid, ppid, name: &str| ProcessRow {
            pid,
            ppid,
            name: name.as_bytes().to_vec(),
        };
        ProcessTree::of_rows(
            Some(OWN),
            PARENT,
            &[
                row(PARENT, 800, "conch-desktop"),
                row(OWN, PARENT, "conch-voice"),
                row(4001, PARENT, "conch-desktop"),
                row(OTHER_DESKTOP, 800, "conch-desktop"),
                row(OTHER_HELPER, OTHER_DESKTOP, "conch-voice"),
            ],
        )
    }

    /// Every spec this module builds is one stream by its serial, in the share's format.
    /// The type itself has nothing else to set: no sink, monitor or fallback.
    #[test]
    fn every_capture_spec_targets_one_stream_by_serial_at_48_khz_stereo() {
        for serial in [0, 1, 2, 77, u64::from(u32::MAX), u64::MAX] {
            let spec = CaptureSpec::of_stream(serial);
            assert_eq!(
                spec,
                CaptureSpec {
                    serial,
                    rate: 48_000,
                    channels: 2,
                    ring_ms: CAPTURE_RING_MS,
                }
            );
        }
        // A spec is these four numbers and nothing more.
        assert_eq!(std::mem::size_of::<CaptureSpec>(), 8 + 3 * 4 + 4);
    }

    #[test]
    fn the_synthetic_source_is_parsed_from_tones_and_refuses_anything_else() {
        let spec: SyntheticSpec = "tone:440,660".parse().unwrap();
        assert_eq!(spec.tones(), [440.0, 660.0]);
        let one: SyntheticSpec = "tone:300".parse().unwrap();
        assert_eq!(one.tones(), [300.0]);
        for bad in [
            "",
            "tone:",
            "tone:0",
            "tone:-5",
            "tone:24000",
            "tone:abc",
            "440",
            "wav:/x",
            "monitor",
            "tone:1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17",
        ] {
            assert!(bad.parse::<SyntheticSpec>().is_err(), "{bad:?}");
        }
    }

    /// A graph a test changes: its streams, whether it is there, and which serials refuse.
    #[derive(Clone, Default)]
    struct Scripted(Arc<Mutex<ScriptedState>>);

    #[derive(Default)]
    struct ScriptedState {
        generation: u64,
        streams: Vec<StreamFacts>,
        lost: bool,
        refuse: Vec<u64>,
        opened: Vec<CaptureSpec>,
        graphs: u32,
        capture_health: Option<Health>,
    }

    impl Scripted {
        fn set(&self, streams: Vec<StreamFacts>) {
            let mut state = self.0.lock().unwrap();
            state.generation += 1;
            state.streams = streams;
        }
    }

    impl Graph for Scripted {
        fn look(&mut self, since: Option<u64>) -> Look {
            let state = self.0.lock().unwrap();
            if state.lost {
                return Look::Lost;
            }
            if since == Some(state.generation) {
                return Look::Unchanged;
            }
            Look::Changed(Registry {
                generation: state.generation,
                streams: state.streams.clone(),
            })
        }

        fn open_capture(&mut self, spec: CaptureSpec) -> Result<Box<dyn Capture>, OpenFailed> {
            let mut state = self.0.lock().unwrap();
            state.opened.push(spec);
            if state.refuse.contains(&spec.serial) {
                return Err(OpenFailed);
            }
            if let Some(health) = state.capture_health {
                return Ok(Box::new(SilentCapture(health)));
            }
            Ok(Box::new(ToneCapture::new(300.0 + spec.serial as f32, 0.1)))
        }
    }

    struct SilentCapture(Health);

    impl Capture for SilentCapture {
        fn health(&self) -> Health {
            self.0
        }

        fn take(&mut self, _frame: &mut StereoFrame, _keep: usize) -> Taken {
            Taken::default()
        }

        fn stop(self: Box<Self>) {}
    }

    fn other(serial: u64) -> StreamFacts {
        StreamFacts {
            application_binary: None,
            serial: Some(serial),
            sec_pid: Some(9000 + serial as u32),
            application_process_id: None,
            application_name: Some(format!("app-{serial}")),
            media_name: None,
        }
    }

    struct Running {
        engine: Engine,
        graph: Scripted,
        frames: mpsc::Receiver<StereoFrame>,
        reports: mpsc::UnboundedReceiver<Reported>,
        counters: Arc<ShareCounters>,
        tree_ok: Arc<AtomicBool>,
    }

    fn running(streams: Vec<StreamFacts>) -> Running {
        let graph = Scripted::default();
        graph.set(streams);
        running_with_graph(graph)
    }

    fn running_with_graph(graph: Scripted) -> Running {
        running_for(graph, Target::System)
    }

    fn running_for(graph: Scripted, target: Target) -> Running {
        let tree_ok = Arc::new(AtomicBool::new(true));
        let opened = graph.clone();
        let readable = Arc::clone(&tree_ok);
        let captures = Captures {
            graph: Arc::new(move |_| {
                let mut state = opened.0.lock().unwrap();
                if state.lost {
                    return None;
                }
                state.graphs += 1;
                Some(Box::new(opened.clone()) as Box<dyn Graph>)
            }),
            tree: Arc::new(move || {
                if readable.load(Ordering::SeqCst) {
                    tree()
                } else {
                    Err(NoTree::Unreadable)
                }
            }),
            own_pid: Some(OWN),
        };
        let (frames_tx, frames) = mpsc::channel(FRAME_QUEUE);
        let (reports_tx, reports) = mpsc::unbounded_channel();
        let counters = Arc::new(ShareCounters::default());
        let engine = Engine::spawn(
            &captures,
            "Conch".to_owned(),
            Selector::new(target, "Conch"),
            7,
            frames_tx,
            reports_tx,
            Arc::clone(&counters),
        )
        .unwrap();
        Running {
            engine,
            graph,
            frames,
            reports,
            counters,
            tree_ok,
        }
    }

    fn next_reported(reports: &mut mpsc::UnboundedReceiver<Reported>) -> Reported {
        let deadline = Instant::now() + Duration::from_secs(10);
        loop {
            match reports.try_recv() {
                Ok(reported) => {
                    assert_eq!(reported.generation, 7);
                    return reported;
                }
                Err(_) => {
                    assert!(Instant::now() < deadline, "no report");
                    std::thread::sleep(Duration::from_millis(2));
                }
            }
        }
    }

    fn next_report(reports: &mut mpsc::UnboundedReceiver<Reported>) -> Report {
        next_reported(reports).report
    }

    fn until_report(reports: &mut mpsc::UnboundedReceiver<Reported>, want: Report) {
        loop {
            if next_report(reports) == want {
                return;
            }
        }
    }

    /// What is mixed from now on is silence.
    fn assert_mixes_only_silence(frames: &mut mpsc::Receiver<StereoFrame>) {
        // What was mixed before may still be waiting.
        while frames.try_recv().is_ok() {}
        let deadline = Instant::now() + Duration::from_secs(10);
        let mut silent = 0;
        while silent < 5 {
            assert!(Instant::now() < deadline, "no frame was mixed");
            if let Ok(frame) = frames.try_recv() {
                assert_eq!(frame, STEREO_SILENCE);
                silent += 1;
            } else {
                std::thread::sleep(Duration::from_millis(2));
            }
        }
    }

    #[cfg(target_os = "linux")]
    #[test]
    fn a_rejected_format_has_its_own_reason_and_is_not_counted() {
        use dmn_audio::{CaptureState, StreamError};

        let cases = [
            (
                StreamError::Format("need F32LE".into()),
                StreamReason::FormatNotSupported,
            ),
            (
                StreamError::RateMismatch {
                    requested: SAMPLE_RATE,
                    negotiated: 44_100,
                },
                StreamReason::FormatNotSupported,
            ),
            (
                StreamError::ChannelMismatch {
                    requested: SHARE_CHANNELS,
                    negotiated: 1,
                },
                StreamReason::FormatNotSupported,
            ),
            (
                StreamError::Stream("stream broke".into()),
                StreamReason::StreamEnded,
            ),
        ];
        for (error, reason) in cases {
            let graph = Scripted::default();
            graph.set(vec![StreamFacts {
                application_process_id: Some(9002),
                ..other(2)
            }]);
            graph.0.lock().unwrap().capture_health = Some(linux::health(
                CaptureState::Error,
                None,
                (SAMPLE_RATE, SHARE_CHANNELS),
                || Err(error),
            ));
            let mut run = running_with_graph(graph);
            let reported = next_reported(&mut run.reports);
            assert_eq!(reported.report, Report::Sources(0), "{reason:?}");
            let streams = reported.streams.unwrap();
            assert_eq!(streams.len(), 1);
            assert_eq!(streams[0].reason, reason);
            run.engine.stop();
            until_report(&mut run.reports, Report::Closed);
        }
    }

    #[test]
    fn a_failed_share_capture_is_reopened_only_if_its_application_is_still_playing() {
        let app = |serial| StreamFacts {
            application_process_id: Some(9000 + serial as u32),
            ..other(serial)
        };
        let graph = Scripted::default();
        graph.set(vec![app(2), app(3)]);
        graph.0.lock().unwrap().capture_health = Some(Health::Ended);
        let mut run = running_with_graph(graph.clone());
        let initial = next_reported(&mut run.reports);
        assert_eq!(initial.report, Report::Sources(0));
        assert_eq!(initial.streams.unwrap().len(), 2);

        graph.0.lock().unwrap().capture_health = None;
        graph.set(vec![app(2)]);
        let after_exit = next_reported(&mut run.reports);
        assert_eq!(after_exit.report, Report::Sources(0));
        assert_eq!(
            after_exit.streams.unwrap()[0].reason,
            StreamReason::StreamEnded
        );

        // The next full look retries the remaining capture without another registry change.
        until_report(&mut run.reports, Report::Sources(1));
        let state = graph.0.lock().unwrap();
        assert_eq!(state.graphs, 1);
        assert_eq!(state.opened, [2, 3, 2].map(CaptureSpec::of_stream));
        assert_eq!(run.counters.open.load(Ordering::SeqCst), 1);
    }

    #[test]
    fn streams_are_captured_as_they_come_and_go_and_never_the_helpers_own() {
        let own = StreamFacts {
            application_binary: None,
            serial: Some(1),
            sec_pid: Some(OWN),
            application_process_id: Some(OWN),
            application_name: Some("conch-voice".into()),
            media_name: None,
        };
        let mut run = running(vec![own.clone(), other(2), other(3)]);
        until_report(&mut run.reports, Report::Sources(2));
        assert_eq!(run.counters.open.load(Ordering::SeqCst), 2);

        // One quits, one starts, and the owner's application starts playing: still two.
        let mut conch = other(5);
        conch.application_name = Some("Conch".into());
        run.graph.set(vec![own.clone(), other(3), other(4), conch]);
        let deadline = Instant::now() + Duration::from_secs(10);
        while !run
            .graph
            .0
            .lock()
            .unwrap()
            .opened
            .iter()
            .any(|spec| spec.serial == 4)
        {
            assert!(Instant::now() < deadline, "the new stream was not captured");
            std::thread::sleep(Duration::from_millis(2));
        }
        // Nothing is playing.
        run.graph.set(vec![own]);
        until_report(&mut run.reports, Report::Sources(0));
        wait_for_captures_to_close(&run.counters);

        let opened: Vec<u64> = run
            .graph
            .0
            .lock()
            .unwrap()
            .opened
            .iter()
            .map(|spec| spec.serial)
            .collect();
        assert_eq!(opened, [2, 3, 4], "the own stream and the owner's never");
        for spec in &run.graph.0.lock().unwrap().opened {
            assert_eq!(*spec, CaptureSpec::of_stream(spec.serial));
        }
        run.engine.stop();
        until_report(&mut run.reports, Report::Closed);
    }

    /// A stream of the application `name`, run by process `pid`: an ordinary other
    /// application's, as PipeWire lists it.
    fn app(serial: u64, name: &str, pid: u32) -> StreamFacts {
        StreamFacts {
            serial: Some(serial),
            sec_pid: Some(pid),
            application_process_id: Some(pid),
            application_name: Some(name.to_owned()),
            application_binary: None,
            media_name: None,
        }
    }

    fn opened(run: &Running) -> Vec<u64> {
        run.graph
            .0
            .lock()
            .unwrap()
            .opened
            .iter()
            .map(|spec| spec.serial)
            .collect()
    }

    /// The report whose selection is of `kind`, skipping the ones before it.
    fn until_selection(
        reports: &mut mpsc::UnboundedReceiver<Reported>,
        kind: SelectionKind,
    ) -> Reported {
        loop {
            let reported = next_reported(reports);
            if reported.selection.as_ref().map(|s| s.kind) == Some(kind) {
                return reported;
            }
        }
    }

    /// The call's playback (this helper's own), dressed as Firefox: what a browser call tab
    /// in the same room would never be, but the rule must not care what it is called.
    fn call_as_firefox() -> StreamFacts {
        app(1, "Firefox", OWN)
    }

    /// #2557 review item 3: a stream still waiting for its application pid may turn out to
    /// be Conch's own, so the lone application is not taken on its account until the wait
    /// (`APP_PID_GRACE`) is over; then, with no pid come, it is.
    #[test]
    fn the_lone_application_waits_for_a_stream_still_without_its_pid() {
        let graph = Scripted::default();
        graph.set(vec![StreamFacts {
            application_process_id: None,
            ..app(2, "Chromium", 5300)
        }]);
        let mut run = running_for(graph, Target::Nothing);
        let began = Instant::now();
        let first = loop {
            let reported = next_reported(&mut run.reports);
            if let Some(selection) = reported.selection {
                break selection;
            }
        };
        assert_eq!(
            first.kind,
            SelectionKind::NoMatch,
            "decided at once, within the wait"
        );
        let taken = until_selection(&mut run.reports, SelectionKind::App);
        assert!(began.elapsed() >= APP_PID_GRACE);
        assert_eq!(
            taken.selection.and_then(|s| s.app.clone()).as_deref(),
            Some("Chromium")
        );
    }

    #[test]
    fn a_window_share_captures_only_the_matched_application_and_follows_it() {
        let graph = Scripted::default();
        graph.set(vec![
            call_as_firefox(),
            app(2, "Firefox", 5000),
            app(3, "Jellyfin Media Player", 5100),
            app(4, "Conch", 5200),
        ]);
        let mut run = running_for(
            graph,
            Target::Window("Big Buck Bunny — Mozilla Firefox".into()),
        );
        let mut reported = until_selection(&mut run.reports, SelectionKind::App);
        // The count can come in a later report than the selection while the capture opens.
        while reported.report != Report::Sources(1) {
            reported = next_reported(&mut run.reports);
        }
        let selection = reported.selection.unwrap();
        assert_eq!(selection.app.as_deref(), Some("Firefox"));
        assert_eq!(selection.apps, ["Firefox", "Jellyfin Media Player"]);
        // A new stream of Firefox's (a second tab) is followed; another application is not.
        run.graph.set(vec![
            call_as_firefox(),
            app(2, "Firefox", 5000),
            app(3, "Jellyfin Media Player", 5100),
            app(5, "Firefox", 5001),
            app(6, "mpv", 5300),
        ]);
        until_report(&mut run.reports, Report::Sources(2));
        assert_eq!(opened(&run), [2, 5], "the call, Conch and the others never");
        run.engine.stop();
        until_report(&mut run.reports, Report::Closed);
    }

    /// #1999: two Conch clients on one computer, in the same call, one sharing. The other
    /// client's helper plays the call; it is never listed, never the lone application and
    /// never captured, whatever it calls itself. A relay re-playing the sink (and so the
    /// call) is an ordinary application to the rule: a window share leaves it out because it
    /// is not the window's application.
    #[test]
    fn another_conch_clients_playback_is_never_listed_taken_or_captured() {
        let other_call = StreamFacts {
            application_process_id: None,
            ..app(2, "conch-voice", OTHER_HELPER)
        };
        let graph = Scripted::default();
        graph.set(vec![call_as_firefox(), other_call.clone()]);
        let mut run = running_for(graph, Target::Nothing);
        let reported = until_selection(&mut run.reports, SelectionKind::NoMatch);
        assert_eq!(reported.report, Report::Sources(0));
        assert!(reported.selection.unwrap().apps.is_empty());
        std::thread::sleep(APP_PID_GRACE * 3);
        assert!(opened(&run).is_empty(), "the other client's call was taken");
        // Something else starts playing: it is the lone application, and only it is taken.
        run.graph.set(vec![
            call_as_firefox(),
            other_call.clone(),
            app(3, "mpv", 5300),
        ]);
        let reported = until_selection(&mut run.reports, SelectionKind::App);
        assert_eq!(reported.selection.unwrap().app.as_deref(), Some("mpv"));
        if reported.report != Report::Sources(1) {
            until_report(&mut run.reports, Report::Sources(1));
        }
        assert_eq!(opened(&run), [3]);
        run.engine.stop();
        until_report(&mut run.reports, Report::Closed);

        // A window share of Firefox, with the other client and a relay playing.
        let graph = Scripted::default();
        graph.set(vec![
            call_as_firefox(),
            other_call.clone(),
            app(4, "pw-loopback", 7200),
            app(5, "Firefox", 7000),
        ]);
        let mut run = running_for(graph, Target::Window("Video — Mozilla Firefox".into()));
        let mut reported = until_selection(&mut run.reports, SelectionKind::App);
        while reported.report != Report::Sources(1) {
            reported = next_reported(&mut run.reports);
        }
        assert_eq!(reported.selection.unwrap().apps, ["Firefox", "pw-loopback"]);
        assert_eq!(opened(&run), [5]);
        // And the whole computer, chosen: every Conch client is still left out.
        run.engine.retarget(Target::System, KeptDecision::default());
        until_report(&mut run.reports, Report::Sources(2));
        assert!(!was_opened(&run, 1) && !was_opened(&run, 2));
        run.engine.stop();
        until_report(&mut run.reports, Report::Closed);
    }

    #[test]
    fn a_window_with_no_match_captures_nothing_and_lists_what_plays() {
        let graph = Scripted::default();
        graph.set(vec![
            call_as_firefox(),
            app(2, "Firefox", 5000),
            app(3, "mpv", 5100),
        ]);
        let mut run = running_for(graph, Target::Window("Notes".into()));
        let reported = until_selection(&mut run.reports, SelectionKind::NoMatch);
        assert_eq!(reported.report, Report::Sources(0));
        assert_eq!(reported.selection.unwrap().apps, ["Firefox", "mpv"]);
        // The person chooses mpv from the list: only it is captured from then on.
        run.engine
            .retarget(Target::App("mpv".into()), KeptDecision::default());
        let reported = until_selection(&mut run.reports, SelectionKind::App);
        assert_eq!(reported.selection.unwrap().app.as_deref(), Some("mpv"));
        if reported.report != Report::Sources(1) {
            until_report(&mut run.reports, Report::Sources(1));
        }
        assert_eq!(opened(&run), [3]);
        // And then everything but the call, explicitly.
        run.engine.retarget(Target::System, KeptDecision::default());
        until_report(&mut run.reports, Report::Sources(2));
        assert_eq!(opened(&run), [3, 2]);
        run.engine.stop();
        until_report(&mut run.reports, Report::Closed);
    }

    #[test]
    fn an_ambiguous_window_captures_nothing() {
        let graph = Scripted::default();
        graph.set(vec![app(2, "mpv", 5000), app(3, "Firefox", 5100)]);
        let mut run = running_for(graph, Target::Window("mpv tips".into()));
        let reported = until_selection(&mut run.reports, SelectionKind::Ambiguous);
        assert_eq!(reported.report, Report::Sources(0));
        assert!(opened(&run).is_empty());
        run.engine.stop();
        until_report(&mut run.reports, Report::Closed);
    }

    fn was_opened(run: &Running, serial: u64) -> bool {
        run.graph
            .0
            .lock()
            .unwrap()
            .opened
            .iter()
            .any(|spec| spec.serial == serial)
    }

    /// A stream whose application pid is not known yet is not captured at once: it waits
    /// `APP_PID_GRACE`. One whose pid comes in that time and is Conch's own is never captured;
    /// one that never gets a pid is captured once the wait is over. The count is said only
    /// once nothing waits.
    #[test]
    fn a_stream_with_no_application_pid_waits_and_one_that_turns_out_ours_is_never_captured() {
        let began = Instant::now();
        let mut late = other(6);
        let mut run = running(vec![late.clone()]);
        // The pid arrives, and it is the renderer's: Conch's own playback through the proxy.
        late.application_process_id = Some(4001);
        run.graph.set(vec![late]);
        if began.elapsed() < APP_PID_GRACE {
            std::thread::sleep(APP_PID_GRACE * 4);
            assert!(!was_opened(&run, 6), "Conch's own stream was captured");
            until_report(&mut run.reports, Report::Sources(0));
        } else {
            eprintln!("too slow to test the grace: the pid came after it");
        }

        // A stream that never gets one is captured, after the wait.
        let shown = Instant::now();
        run.graph.set(vec![other(7)]);
        until_report(&mut run.reports, Report::Sources(1));
        assert!(was_opened(&run, 7));
        assert!(
            shown.elapsed() >= APP_PID_GRACE,
            "captured before its wait was over"
        );
        // One whose pid is known from the start is not held back.
        let mut known = other(8);
        known.application_process_id = Some(9008);
        run.graph.set(vec![other(7), known]);
        until_report(&mut run.reports, Report::Sources(2));
        run.engine.stop();
        until_report(&mut run.reports, Report::Closed);
    }

    /// Streams that keep coming without an application pid never hold the count back for
    /// good: it is said within `MAX_COUNT_HOLD` of the first wait, while they still come.
    #[test]
    fn a_churn_of_streams_without_a_pid_holds_the_count_back_only_so_long() {
        let mut known = other(8);
        known.application_process_id = Some(9008);
        let mut run = running(vec![known.clone(), other(100)]);
        let churning = Arc::new(AtomicBool::new(true));
        let churn = {
            let graph = run.graph.clone();
            let churning = Arc::clone(&churning);
            let known = known.clone();
            std::thread::spawn(move || {
                let mut serial = 101;
                while churning.load(Ordering::SeqCst) {
                    // A new stream with no pid every 40 ms, each gone before its wait ends.
                    graph.set(vec![known.clone(), other(serial)]);
                    serial += 1;
                    std::thread::sleep(Duration::from_millis(40));
                }
            })
        };
        let began = Instant::now();
        until_report(&mut run.reports, Report::Sources(1));
        let took = began.elapsed();
        churning.store(false, Ordering::SeqCst);
        churn.join().unwrap();
        assert!(
            took < MAX_COUNT_HOLD + Duration::from_secs(1),
            "the count was held back {took:?}"
        );
        run.engine.stop();
        until_report(&mut run.reports, Report::Closed);
    }

    #[test]
    fn the_mix_is_the_sources_summed_and_silence_with_none() {
        let mut run = running(vec![other(2)]);
        until_report(&mut run.reports, Report::Sources(1));
        // Frames made before the capture opened are silence; after, the tone.
        let deadline = Instant::now() + Duration::from_secs(10);
        let mut heard = false;
        while !heard {
            assert!(Instant::now() < deadline, "the tone never reached the mix");
            if let Ok(frame) = run.frames.try_recv() {
                heard = frame.iter().any(|sample| *sample != 0.0);
                assert!(frame.iter().all(|sample| (-1.0..=1.0).contains(sample)));
                // Both channels carry the same tone.
                for pair in frame.chunks_exact(2) {
                    assert_eq!(pair[0], pair[1]);
                }
            } else {
                std::thread::sleep(Duration::from_millis(2));
            }
        }
        run.graph.set(Vec::new());
        until_report(&mut run.reports, Report::Sources(0));
        // Drain what was mixed before, then everything is silence.
        std::thread::sleep(Duration::from_millis(50));
        while run.frames.try_recv().is_ok() {}
        let deadline = Instant::now() + Duration::from_secs(10);
        let mut silent = 0;
        while silent < 5 {
            assert!(Instant::now() < deadline);
            if let Ok(frame) = run.frames.try_recv() {
                assert_eq!(frame, STEREO_SILENCE);
                silent += 1;
            } else {
                std::thread::sleep(Duration::from_millis(2));
            }
        }
    }

    /// A slow reader of the mix loses frames, counted; the engine does not wait for it.
    #[test]
    fn a_full_queue_drops_frames_and_counts_them() {
        let mut run = running(vec![other(2)]);
        until_report(&mut run.reports, Report::Sources(1));
        let deadline = Instant::now() + Duration::from_secs(10);
        while run.counters.dropped.load(Ordering::Relaxed) == 0 {
            assert!(Instant::now() < deadline, "nothing was dropped");
            std::thread::sleep(Duration::from_millis(5));
        }
        // The mix kept going all the while.
        let mixed = run.counters.mixed.load(Ordering::Relaxed);
        assert!(mixed > FRAME_QUEUE as u64);
        drop(run.frames);
        run.engine.stop();
        until_report(&mut run.reports, Report::Closed);
    }

    #[test]
    fn the_frames_due_are_counted_from_the_tick_that_was_due() {
        let frame = Duration::from_millis(u64::from(FRAME_MS));
        let at = Instant::now();
        assert_eq!(due_frames(at + frame, at, frame), 0);
        assert_eq!(due_frames(at, at, frame), 1);
        assert_eq!(due_frames(at, at + frame / 2, frame), 1);
        assert_eq!(due_frames(at, at + frame * 12, frame), 13);
        assert_eq!(due_frames(at, at + frame * 1_000, frame), CATCH_UP_FRAMES);
        assert_eq!(due_frames(at, at + frame, Duration::ZERO), 0);
    }

    /// A capture fed as PipeWire feeds one, on a clock the test moves: a frame lands in its
    /// ring every 10 ms whether or not the engine is there to take it, the ring holds
    /// [`CAPTURE_RING_MS`] and loses its oldest beyond that, and a take drops what waits
    /// beyond `keep` first, as the Linux capture's does. Every frame carries its number, 1 to
    /// 1000 and round again.
    struct Realtime {
        /// Milliseconds since the capture opened.
        clock: Arc<AtomicU64>,
        /// The number of the oldest frame neither taken nor dropped.
        next: u64,
    }

    impl Capture for Realtime {
        fn health(&self) -> Health {
            Health::Streaming
        }

        fn take(&mut self, frame: &mut StereoFrame, keep: usize) -> Taken {
            let landed = self.clock.load(Ordering::SeqCst) / u64::from(FRAME_MS);
            let ring = u64::from(CAPTURE_RING_MS / FRAME_MS);
            self.next = self.next.max(landed.saturating_sub(ring));
            let mut taken = Taken::default();
            while landed - self.next > keep as u64 {
                self.next += 1;
                taken.dropped += 1;
            }
            if landed > self.next {
                frame.fill(((self.next % 1_000) + 1) as f32 / 1_000.0);
                self.next += 1;
                taken.frame = true;
            }
            taken
        }

        fn stop(self: Box<Self>) {}
    }

    /// Issue #3314: a wake of the engine that comes late by less than a ring mixes every
    /// frame the ring kept, in order, and drops none. Before, the first take after it kept
    /// [`BACKLOG_FRAMES`] and dropped the rest, and the wake made up for five frames at most:
    /// on a busy computer the share's sound skipped, many times a second.
    ///
    /// The engine's wakes are driven on a clock the test moves, not the wall clock, so a slow
    /// runner cannot make a wake later than the ring (issue #3349: on macOS CI a sleeping
    /// engine thread woke more than 200 ms late, and the ring itself lost frames).
    #[test]
    fn a_late_wake_mixes_every_frame_the_rings_kept() {
        let captures = Captures {
            graph: Arc::new(|_| None),
            tree: Arc::new(tree),
            own_pid: Some(OWN),
        };
        let frame = Duration::from_millis(u64::from(FRAME_MS));
        // Wakes a little late, out of step with the capture, and then late by up to just
        // under a ring at once: a busy computer, or a slow read of the graph.
        for stall_ms in [20, 50, 80, 120, 150, CAPTURE_RING_MS - 2 * FRAME_MS] {
            let (frames_tx, mut frames) = mpsc::channel(FRAME_QUEUE);
            let (reports_tx, _reports) = mpsc::unbounded_channel();
            let counters = Arc::new(ShareCounters::default());
            let mut worker = Worker::new(
                &captures,
                "Conch".to_owned(),
                Selector::new(Target::System, "Conch"),
                7,
                frames_tx,
                reports_tx,
                Arc::clone(&counters),
            );
            let clock = Arc::new(AtomicU64::new(0));
            worker.captures.insert(
                2,
                Box::new(Realtime {
                    clock: Arc::clone(&clock),
                    next: 0,
                }),
            );
            // The capture opened 3 ms after the engine's first tick.
            let start = Instant::now();
            let opened = 3;
            let mut next_tick = start;
            let mut numbers = Vec::new();
            let mut wake = |at_ms: u64, next_tick: &mut Instant, numbers: &mut Vec<u64>| {
                clock.store(at_ms.saturating_sub(opened), Ordering::SeqCst);
                *next_tick =
                    worker.mix_due(*next_tick, start + Duration::from_millis(at_ms), frame);
                // A reader that keeps up: everything mixed is taken before the next wake.
                while let Ok(mixed) = frames.try_recv() {
                    // Silence is mixed before the capture's first frame lands.
                    if mixed[0] != 0.0 {
                        assert!(mixed.iter().all(|sample| *sample == mixed[0]));
                        numbers.push((f64::from(mixed[0]) * 1_000.0).round() as u64);
                    }
                }
            };
            let mut at = 0;
            for _ in 0..20 {
                wake(at, &mut next_tick, &mut numbers);
                at += 10 + 1;
            }
            at += u64::from(stall_ms);
            for _ in 0..40 {
                wake(at, &mut next_tick, &mut numbers);
                at += 10;
            }

            let landed = (at - 10 - opened) / u64::from(FRAME_MS);
            assert_eq!(numbers.first(), Some(&1), "stall {stall_ms} ms");
            for pair in numbers.windows(2) {
                assert_eq!(
                    pair[1],
                    pair[0] % 1_000 + 1,
                    "stall {stall_ms} ms: the mix skipped: {numbers:?}"
                );
            }
            // Every frame that landed was mixed, but for the backlog still waiting.
            let last = numbers.last().copied().unwrap_or(0);
            assert!(
                landed - last <= BACKLOG_FRAMES as u64,
                "stall {stall_ms} ms: {landed} landed, {last} mixed"
            );
            assert_eq!(
                counters.dropped.load(Ordering::Relaxed),
                0,
                "stall {stall_ms} ms"
            );
        }
    }

    #[test]
    fn without_a_tree_every_capture_is_closed_until_there_is_one() {
        let mut run = running(vec![other(2), other(3)]);
        until_report(&mut run.reports, Report::Sources(2));
        run.tree_ok.store(false, Ordering::SeqCst);
        // The next registry change reads the tree again.
        run.graph.set(vec![other(2), other(3)]);
        until_report(&mut run.reports, Report::NoProcessTree);
        wait_for_captures_to_close(&run.counters);
        run.tree_ok.store(true, Ordering::SeqCst);
        until_report(&mut run.reports, Report::Sources(2));
        run.engine.stop();
        until_report(&mut run.reports, Report::Closed);
        wait_for_captures_to_close(&run.counters);
    }

    #[test]
    fn a_capture_that_will_not_open_closes_all_and_the_lost_system_is_reached_afresh() {
        let mut run = running(vec![other(2), other(3)]);
        until_report(&mut run.reports, Report::Sources(2));

        // One more stream, whose capture is refused: nothing at all, not some.
        run.graph.0.lock().unwrap().refuse.push(4);
        run.graph.set(vec![other(2), other(3), other(4)]);
        until_report(&mut run.reports, Report::NoPipewire);
        wait_for_captures_to_close(&run.counters);
        assert_mixes_only_silence(&mut run.frames);
        run.graph.0.lock().unwrap().refuse.clear();
        until_report(&mut run.reports, Report::Sources(3));

        // The audio system goes, and comes back.
        run.graph.0.lock().unwrap().lost = true;
        until_report(&mut run.reports, Report::NoPipewire);
        wait_for_captures_to_close(&run.counters);
        assert_mixes_only_silence(&mut run.frames);
        run.graph.0.lock().unwrap().lost = false;
        until_report(&mut run.reports, Report::Sources(3));
        assert!(run.graph.0.lock().unwrap().graphs >= 2, "reached afresh");
        run.engine.stop();
        until_report(&mut run.reports, Report::Closed);
    }

    /// What a driven engine said and mixed, in order.
    #[derive(Debug, Clone, Copy, PartialEq)]
    enum Out {
        Said(Report),
        Sound,
        Silence,
    }

    /// An engine with no thread, on a clock that moves to when it asks to be woken.
    struct Driven {
        worker: Worker,
        schedule: Schedule,
        graph: Scripted,
        now: Arc<Mutex<Instant>>,
        start: Instant,
        frames: mpsc::Receiver<StereoFrame>,
        reports: mpsc::UnboundedReceiver<Reported>,
        /// With the milliseconds since the start. A report of a turn comes before its
        /// frames, as the engine sends it.
        log: Vec<(u128, Out)>,
    }

    impl Driven {
        fn new(target: Target, streams: Vec<StreamFacts>, refuse: &[u64]) -> Self {
            let graph = Scripted::default();
            graph.set(streams);
            graph.0.lock().unwrap().refuse = refuse.to_vec();
            let opened = graph.clone();
            let captures = Captures {
                graph: Arc::new(move |_| Some(Box::new(opened.clone()) as Box<dyn Graph>)),
                tree: Arc::new(tree),
                own_pid: Some(OWN),
            };
            let (frames_tx, frames) = mpsc::channel(FRAME_QUEUE);
            let (reports_tx, reports) = mpsc::unbounded_channel();
            let mut worker = Worker::new(
                &captures,
                "Conch".to_owned(),
                Selector::new(target, "Conch"),
                7,
                frames_tx,
                reports_tx,
                Arc::default(),
            );
            let start = Instant::now();
            let now = Arc::new(Mutex::new(start));
            let read = Arc::clone(&now);
            worker.clock = Box::new(move || *read.lock().unwrap());
            Self {
                worker,
                schedule: Schedule::new(start),
                graph,
                now,
                start,
                frames,
                reports,
                log: Vec::new(),
            }
        }

        fn at(&self) -> u128 {
            self.now
                .lock()
                .unwrap()
                .duration_since(self.start)
                .as_millis()
        }

        fn turn(&mut self) {
            let wake = self
                .worker
                .turn(&mut self.schedule, &AtomicBool::new(false));
            let at = self.at();
            while let Ok(reported) = self.reports.try_recv() {
                self.log.push((at, Out::Said(reported.report)));
            }
            while let Ok(frame) = self.frames.try_recv() {
                let out = if frame == STEREO_SILENCE {
                    Out::Silence
                } else {
                    Out::Sound
                };
                self.log.push((at, out));
            }
            let mut now = self.now.lock().unwrap();
            *now = wake.max(*now + Duration::from_millis(1));
        }

        fn run_for(&mut self, time: Duration) {
            let until = self.at() + time.as_millis();
            while self.at() < until {
                self.turn();
            }
        }

        /// Runs until the failure has been said, and gives where the log then ends.
        fn until_failed(&mut self) -> usize {
            while !self
                .log
                .iter()
                .any(|(_, out)| *out == Out::Said(Report::NoPipewire))
            {
                assert!(self.at() < 10_000, "no failure: {:?}", self.log);
                self.turn();
            }
            self.log.len()
        }

        fn tries(&self, serial: u64) -> usize {
            let state = self.graph.0.lock().unwrap();
            state.opened.iter().filter(|s| s.serial == serial).count()
        }

        /// Sound is back within a retry, a wait and a look of `began`; `count` is said no
        /// later than the first of it, and nothing else is said.
        fn assert_sound_returns(&self, from: usize, began: u128, count: usize) {
            let log = &self.log[from..];
            let sound = log
                .iter()
                .position(|(_, out)| *out == Out::Sound)
                .unwrap_or_else(|| panic!("no sound came back: {log:?}"));
            let said: Vec<Out> = log[..sound]
                .iter()
                .map(|&(_, out)| out)
                .filter(|out| matches!(out, Out::Said(_)))
                .collect();
            assert_eq!(said, [Out::Said(Report::Sources(count))], "{log:?}");
            let bound = (RETRY_EVERY + APP_PID_GRACE + LOOK_EVERY).as_millis();
            let took = log[sound].0 - began;
            assert!(took <= bound, "sound took {took} ms, more than {bound}");
        }
    }

    /// One stream with its pid and one without, which is refused.
    fn known_and_refused() -> Driven {
        Driven::new(Target::System, vec![app(2, "mpv", 5000), other(4)], &[4])
    }

    /// Issue #3603: a try after a failure opened the streams that had a pid while others
    /// still waited, and they were heard until one of those was refused.
    #[test]
    fn a_try_that_fails_lets_no_sound_through_and_says_nothing_new() {
        let mut run = known_and_refused();
        let failed = run.until_failed();
        run.run_for(RETRY_EVERY * 5);
        assert!(run.tries(4) >= 4, "tried {} times", run.tries(4));
        for &(at, out) in &run.log[failed..] {
            assert_eq!(out, Out::Silence, "at {at} ms");
        }
    }

    #[test]
    fn when_a_refusal_ends_the_count_is_said_before_any_sound() {
        let mut run = known_and_refused();
        let failed = run.until_failed();
        run.run_for(RETRY_EVERY * 2);
        run.graph.0.lock().unwrap().refuse.clear();
        let cleared = run.at();
        run.run_for(RETRY_EVERY * 2);
        run.assert_sound_returns(failed, cleared, 2);
    }

    #[test]
    fn with_no_failure_a_stream_that_waits_does_not_silence_the_others() {
        let playing = vec![app(2, "mpv", 5000), app(3, "vlc", 5100)];
        let mut run = Driven::new(Target::System, playing.clone(), &[]);
        run.run_for(RETRY_EVERY);
        run.graph.set([playing, vec![other(4)]].concat());
        let added = run.log.len();
        run.run_for(APP_PID_GRACE * 3);
        assert_eq!(run.tries(4), 1);
        let after: Vec<Out> = run.log[added..].iter().map(|&(_, out)| out).collect();
        assert!(!after.contains(&Out::Silence), "{after:?}");
        assert!(after.contains(&Out::Said(Report::Sources(3))), "{after:?}");
    }

    #[test]
    fn streams_that_keep_coming_without_a_pid_do_not_keep_a_recovery_silent() {
        let mut run = known_and_refused();
        let failed = run.until_failed();
        run.graph.0.lock().unwrap().refuse.clear();
        let cleared = run.at();
        // A new stream with no pid every 40 ms, each gone before its own wait ends.
        for serial in 100..160 {
            run.graph
                .set(vec![app(2, "mpv", 5000), other(4), other(serial)]);
            run.run_for(Duration::from_millis(40));
        }
        run.assert_sound_returns(failed, cleared, 2);
    }

    /// A change of target in a try's wait brings other streams: all are waited for, and
    /// no stream is made to wait again for being ready before another.
    #[test]
    fn a_change_of_target_while_a_try_waits_begins_the_wait_again() {
        let pidless = StreamFacts {
            application_process_id: None,
            ..app(2, "mpv", 5000)
        };
        let streams = vec![pidless, app(3, "vlc", 5100), other(4)];
        let mut run = Driven::new(Target::App("mpv".into()), streams, &[2]);
        let failed = run.until_failed();
        run.graph.0.lock().unwrap().refuse = vec![4];
        // Into the retry's wait.
        run.run_for(RETRY_EVERY + LOOK_EVERY);
        assert_eq!(run.tries(2), 1, "the try is still waiting");
        run.worker.obey(
            Command::Retarget(Target::System, KeptDecision::default()),
            &mut run.schedule,
        );
        run.run_for(RETRY_EVERY * 2);
        assert!(run.tries(4) >= 1, "the new target was never tried");
        for &(at, out) in &run.log[failed..] {
            assert_eq!(out, Out::Silence, "at {at} ms");
        }
        run.graph.0.lock().unwrap().refuse.clear();
        let cleared = run.at();
        run.run_for(RETRY_EVERY * 2);
        run.assert_sound_returns(failed, cleared, 3);
    }

    #[test]
    fn a_new_application_name_is_left_out_at_once() {
        let mut run = running(vec![other(2), other(3)]);
        until_report(&mut run.reports, Report::Sources(2));
        run.engine.rename("app-3".to_owned());
        until_report(&mut run.reports, Report::Sources(1));
        drop(run.engine);
        until_report(&mut run.reports, Report::Closed);
        wait_for_captures_to_close(&run.counters);
    }

    const CLOSE_WATCHDOG: Duration = Duration::from_secs(5);

    /// A capture whose close the test can control.
    struct StopWith<F>(F);

    impl<F: FnOnce() + Send> Capture for StopWith<F> {
        fn health(&self) -> Health {
            Health::Streaming
        }
        fn take(&mut self, _frame: &mut StereoFrame, _keep: usize) -> Taken {
            Taken::default()
        }
        fn stop(self: Box<Self>) {
            (self.0)();
        }
    }

    fn start_stop_group(
        captures: Vec<Box<dyn Capture>>,
        budget: Duration,
        counters: &Arc<ShareCounters>,
    ) -> std_mpsc::Receiver<usize> {
        counters.open.store(captures.len(), Ordering::SeqCst);
        let counters = Arc::clone(counters);
        let (result, returned) = std_mpsc::channel();
        std::thread::spawn(move || {
            let _ = result.send(stop_group(captures, budget, &counters));
        });
        returned
    }

    fn wait_for_captures_to_close(counters: &ShareCounters) {
        // Closing::drop updates `open` after stop() returns, so wait for it (#1942). A
        // report does not mean that it has: a close that outlasts STOP_BUDGET ends after
        // it, and a retry that fails opens and closes captures again (#3602).
        let deadline = Instant::now() + CLOSE_WATCHDOG;
        while counters.open.load(Ordering::SeqCst) != 0 {
            assert!(Instant::now() < deadline, "every capture should close");
            std::thread::sleep(Duration::from_millis(5));
        }
    }

    /// Every close starts while the others are still running.
    #[test]
    fn captures_are_closed_as_a_group() {
        let (started, starts) = std_mpsc::channel();
        let count = 64;
        let (releases, captures): (Vec<_>, Vec<Box<dyn Capture>>) = (0..count)
            .map(|_| {
                let started = started.clone();
                let (release, wait) = std_mpsc::channel::<()>();
                let capture = StopWith(move || {
                    let _ = started.send(());
                    let _ = wait.recv();
                });
                (release, Box::new(capture) as Box<dyn Capture>)
            })
            .unzip();
        drop(started);

        // Keep every close blocked until all have started. The watchdog only breaks deadlocks.
        let counters = Arc::new(ShareCounters::default());
        let returned = start_stop_group(captures, Duration::ZERO, &counters);
        for _ in 0..count {
            starts
                .recv_timeout(CLOSE_WATCHDOG)
                .expect("every close should start while the others are blocked");
        }
        let late = returned
            .recv_timeout(CLOSE_WATCHDOG)
            .expect("the group should return with every close still blocked");
        drop(releases);
        assert_eq!(late, count);
        wait_for_captures_to_close(&counters);
    }

    /// A blocked close leaves the others free to finish and is the only one counted late.
    #[test]
    fn a_late_close_is_counted_and_still_happens() {
        let counters = Arc::new(ShareCounters::default());
        let (release, wait) = std_mpsc::channel();
        let captures: Vec<Box<dyn Capture>> = vec![
            Box::new(StopWith(move || {
                let _ = wait.recv();
            })),
            Box::new(StopWith(|| {})),
        ];
        let late = start_stop_group(captures, STOP_BUDGET, &counters)
            .recv_timeout(CLOSE_WATCHDOG)
            .expect("the budget should expire with one close still blocked");
        assert_eq!(late, 1);
        assert_eq!(counters.late_stops.load(Ordering::Relaxed), 1);
        assert_eq!(counters.open.load(Ordering::SeqCst), 1);

        release.send(()).unwrap();
        wait_for_captures_to_close(&counters);
    }

    #[test]
    fn the_synthetic_graph_offers_the_tones_and_the_helpers_own_which_is_left_out() {
        let spec: SyntheticSpec = "tone:440,660".parse().unwrap();
        let ShareSource::Captures(captures) = synthetic_source(&spec) else {
            panic!("synthetic is a capture source");
        };
        let mut graph = (captures.graph)(false).unwrap();
        let Look::Changed(registry) = graph.look(None) else {
            panic!("the first look gives the registry");
        };
        assert_eq!(registry.streams.len(), 3);
        assert_eq!(graph.look(Some(registry.generation)), Look::Unchanged);
        let tree = (captures.tree)().unwrap();
        let wanted = eligible(&registry.streams, Ok(&tree), captures.own_pid, "Conch").unwrap();
        assert_eq!(wanted, [2, 3], "the helper's own tone is never captured");
        assert!(graph.open_capture(CaptureSpec::of_stream(99)).is_err());
        let mut capture = graph.open_capture(CaptureSpec::of_stream(2)).unwrap();
        let mut frame = STEREO_SILENCE;
        assert!(capture.take(&mut frame, BACKLOG_FRAMES).frame);
        assert!(frame.iter().any(|sample| *sample != 0.0));
        assert!(
            frame
                .iter()
                .all(|sample| sample.abs() <= SYNTHETIC_AMPLITUDE)
        );
    }
}
