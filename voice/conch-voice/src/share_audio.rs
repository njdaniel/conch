//! The sound of the owner's screen share, as a managed session carries it
//! (`conch.voice_control.v3`, `docs/design/linux-share-audio.md` §5.3, §7, §10, §11).
//!
//! Input: the owner's `set_share_audio` and `set_share_audio_mute`, read on the command
//! channel and nowhere else ([`ShareRequest`]); what the session knows of its connection
//! ([`Link`]: connected or not, whether `conchd` named a companion, the room); what the SDK
//! says of the share's track (published, refused, republished, unpublished by the server);
//! and what the capture engine reports (`share_capture.rs`). Output: the four share fields
//! of every v3 state ([`ShareView`] and the mute), the share's track published, muted,
//! unmuted and unpublished, and the engine started and stopped. Owns: the track, the feeder
//! that hands the mix to it, and the engine, from a command until a stop, a refusal, the
//! end of the connection or the end of the session.
//!
//! What it keeps:
//!
//! - **Nothing is captured or published but on the owner's command, in phase `connected`,
//!   with a companion.** Outside `connected` a request is refused into the state
//!   (`not_connected`) and not kept; without a companion it is `unsupported`; the
//!   `application` scope is `unsupported_scope` unless a v5 command gave it a target (the
//!   picked window to match, or an application chosen: `share_match.rs`); a helper that
//!   cannot capture on its
//!   platform says `unsupported`. Only then is the track published, and only once it is are
//!   the captures opened: a refused publish leaves nothing open.
//! - **The state is confirmed, never hoped for.** While the track is being published, the
//!   captures opened or closed, the state the owner sees is the one before, and the
//!   command's ack waits ([`Answer::Held`]); the session answers later commands as they
//!   come and holds their acks behind it, so acks keep the order commands were read in.
//!   Every wait is bounded: the publish by [`PUBLISH_LIMIT`], the first count by
//!   [`FIRST_COUNT_LIMIT`] and closing by [`STOP_LIMIT`], together well inside the owner's
//!   5 s for an ack. Nothing here waits in the session loop: the microphone's mute and the
//!   owner going are acted on meanwhile.
//! - **The share's mute is its own.** `set_share_audio_mute` mutes the published track and
//!   does nothing else; the microphone's mute, deafen and the gate are never touched here,
//!   and none of them touches this.
//! - **Every end closes the captures before it is said.** A stop, a refusal that replaces a
//!   request, the server taking the track back, the end of the connection, a leave and the
//!   owner going each stop the engine; the state says `off` (or why not) only once it has
//!   closed every capture, or [`STOP_LIMIT`] has passed. A reconnect of the SDK closes the
//!   captures too and says `not_connected`; the request is kept only while the same room is,
//!   and the captures are opened again when it is back. A new connection needs a new
//!   command.

use std::fmt;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::Duration;

use conch_voice_api::{
    VOICE_CONTROL_CAPTURE_STOP_MS, VOICE_CONTROL_MAX_SHARE_AUDIO_SOURCES, VoiceControlShareAudio,
    VoiceControlShareAudioProblem, VoiceShareAudioScope,
};
use conch_voice_audio::StereoFrame;
use tokio::sync::{mpsc, oneshot, watch};
use tokio::task::JoinHandle;
use tokio::time::Instant;

use crate::sdk::{RoomHandle, SdkError, ShareAudioFeed, ShareAudioTrack};
use crate::share_capture::{
    BACKLOG_FRAMES, Engine, FRAME_QUEUE, KeptDecision, Report, Reported, Selection, Selector,
    ShareCounters, ShareSource, StreamDecision, Target,
};

/// How long publishing the share's track may take. Past it the publish counts as refused.
pub const PUBLISH_LIMIT: Duration = Duration::from_secs(2);
/// How long the engine is given to say what it captures, once the track is published.
pub const FIRST_COUNT_LIMIT: Duration = Duration::from_secs(1);
/// How long closing every capture may take: `VoiceControlCaptureStopMS`.
pub const STOP_LIMIT: Duration = Duration::from_millis(VOICE_CONTROL_CAPTURE_STOP_MS);
/// How long an unpublish is given.
const UNPUBLISH_LIMIT: Duration = Duration::from_secs(2);

// The owner waits 5 s for an ack; the longest a command is held is a close, a publish and a
// first count.
const _: () = assert!(
    STOP_LIMIT.as_millis() + PUBLISH_LIMIT.as_millis() + FIRST_COUNT_LIMIT.as_millis()
        < conch_voice_api::VOICE_CONTROL_ACK_TIMEOUT_MS as u128
);

/// A `set_share_audio` as the session takes it. `Debug` never shows the application name.
#[derive(Clone, PartialEq, Eq)]
pub struct ShareRequest {
    /// Capture and publish, or stop.
    pub capturing: bool,
    /// Which sound; `Some` exactly when capturing.
    pub scope: Option<VoiceShareAudioScope>,
    /// The owner's own application name, left out of the capture; `Some` exactly when
    /// capturing.
    pub application_name: Option<String>,
    /// What the sound is to be, from a v5 command (`share_match.rs`): `None` from v3 and v4,
    /// whose application scope this helper cannot carry, and whose other scope is
    /// everything but the call.
    pub target: Option<Target>,
}

impl fmt::Debug for ShareRequest {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("ShareRequest")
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

/// The share fields of a state, but the mute.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct ShareView {
    /// `share_audio`.
    pub share_audio: VoiceControlShareAudio,
    /// `share_audio_problem`.
    pub problem: Option<VoiceControlShareAudioProblem>,
    /// `share_audio_sources`.
    pub sources: i64,
}

impl ShareView {
    /// Not asked for, or stopped.
    pub const OFF: Self = Self {
        share_audio: VoiceControlShareAudio::Off,
        problem: None,
        sources: 0,
    };

    /// Published, and capturing this many streams; `no_sources` with none.
    #[must_use]
    pub fn on(sources: usize) -> Self {
        let sources = i64::try_from(sources)
            .unwrap_or(VOICE_CONTROL_MAX_SHARE_AUDIO_SOURCES)
            .min(VOICE_CONTROL_MAX_SHARE_AUDIO_SOURCES);
        Self {
            share_audio: VoiceControlShareAudio::On,
            problem: (sources == 0).then_some(VoiceControlShareAudioProblem::NoSources),
            sources,
        }
    }

    /// Asked for and not achievable now, for this reason. Nothing is captured.
    #[must_use]
    pub fn unavailable(problem: VoiceControlShareAudioProblem) -> Self {
        Self {
            share_audio: VoiceControlShareAudio::Unavailable,
            problem: Some(problem),
            sources: 0,
        }
    }
}

/// What the session knows of its connection when the share needs it.
pub struct Link<'a, R> {
    /// Phase `connected`: joined, not reconnecting, and not on the way out.
    pub connected: bool,
    /// Whether `conchd` named a companion in this connection's session.
    pub companion: bool,
    /// The joined room, while there is one.
    pub room: Option<&'a R>,
}

/// When a command's ack may be written.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Answer {
    /// Now: the state already says what came of it.
    Now,
    /// Once the share has settled ([`ShareAudio::take_resolved`]).
    Held,
}

/// What a closing of the captures leads to.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum After {
    /// `off`.
    Off,
    /// `unavailable`, for this.
    Refused(VoiceControlShareAudioProblem),
    /// The SDK is reconnecting: `not_connected`, the track and the request kept.
    Interrupted,
    /// A new request came while closing: publish again.
    Start,
}

/// What publishing the share's track gives.
pub type Published<R> =
    Result<(<R as RoomHandle>::ShareTrack, <R as RoomHandle>::ShareFeed), SdkError>;

/// Where the share is.
enum Status<R: RoomHandle> {
    /// Not asked for, or stopped.
    Off,
    /// Asked for and refused, or failed: nothing is captured or published.
    Refused(VoiceControlShareAudioProblem),
    /// The track is being published.
    Publishing {
        published: oneshot::Receiver<Published<R>>,
        until: Instant,
    },
    /// The track is published and the engine started; its first count is awaited.
    Starting { until: Instant },
    /// The engine says this.
    Running(Report),
    /// The SDK is reconnecting: the captures are closed, the track and the request kept.
    Interrupted,
    /// The engine is closing every capture.
    Closing { until: Instant, then: After },
}

impl<R: RoomHandle> Status<R> {
    fn in_flight(&self) -> bool {
        matches!(
            self,
            Status::Publishing { .. } | Status::Starting { .. } | Status::Closing { .. }
        )
    }

    /// What the owner is shown once this is where the share has settled.
    fn view(&self) -> Option<ShareView> {
        Some(match self {
            Status::Off => ShareView::OFF,
            Status::Refused(problem) => ShareView::unavailable(*problem),
            Status::Running(Report::Sources(sources)) => ShareView::on(*sources),
            Status::Running(Report::NoPipewire) => {
                ShareView::unavailable(VoiceControlShareAudioProblem::NoPipewire)
            }
            Status::Running(Report::NoProcessTree) => {
                ShareView::unavailable(VoiceControlShareAudioProblem::NoProcessTree)
            }
            Status::Interrupted => {
                ShareView::unavailable(VoiceControlShareAudioProblem::NotConnected)
            }
            Status::Running(Report::Closed)
            | Status::Publishing { .. }
            | Status::Starting { .. }
            | Status::Closing { .. } => return None,
        })
    }
}

/// What woke the share.
pub enum Wake<R: RoomHandle> {
    /// The publish answered.
    Published(Published<R>),
    /// The engine said something.
    Report(Reported),
    /// A wait ran out.
    Deadline,
}

/// The share's sound of one managed session.
pub struct ShareAudio<R: RoomHandle> {
    source: ShareSource,
    status: Status<R>,
    /// The mute the owner asked for: kept whatever else happens, until it asks again.
    muted: bool,
    /// A revoke of the share's grant was seen while the track was being published: the
    /// publish's answer is not kept, whatever the permission says by then.
    revoked_while_publishing: bool,
    /// The same mute, for the feeder: while it is set no frame of the mix is handed to the
    /// track's source at all. This is the helper's own guarantee, apart from LiveKit's mute,
    /// which a full reconnect's republish does not keep (it enables the same track again).
    mute_flag: Arc<AtomicBool>,
    /// Closed by Leave, checked at every frame's send boundary.
    leave_flag: Arc<AtomicBool>,
    /// The atomic Leave gate and the lock under which the SDK handoff begins.
    leave_lock: crate::transmit::TrackLock,
    /// Closed by Leave, watched before every frame and while its send is in flight.
    leaving: watch::Sender<bool>,
    /// The application name of the request in force, while one is.
    wanted: Option<String>,
    /// The target of the request in force (`share_match.rs`).
    target: Target,
    /// What the engines of the request in force decided (the application kept, whether the
    /// person was asked): an engine started again after a reconnect goes on from it, and
    /// only a new request (another target, or a start after a stop) begins afresh.
    decided: KeptDecision,
    /// What the engine last said the sound is, while it runs.
    selection: Option<Arc<Selection>>,
    track: Option<R::ShareTrack>,
    /// The way into the feeder: dropped with the track.
    frames: Option<mpsc::Sender<StereoFrame>>,
    feeder: Option<JoinHandle<()>>,
    engine: Option<Engine>,
    generation: u64,
    reports: mpsc::UnboundedReceiver<Reported>,
    reporting: mpsc::UnboundedSender<Reported>,
    counters: Arc<ShareCounters>,
    /// What the owner was last shown as settled.
    shown: ShareView,
    streams: Option<Arc<[StreamDecision]>>,
    /// Commands whose acks wait for the share to settle.
    held: usize,
    /// Of those, the ones whose wait is over.
    resolved: usize,
}

impl<R: RoomHandle> ShareAudio<R> {
    /// A running test share whose capture shutdown waits for the session's timeout.
    #[cfg(test)]
    pub(crate) fn with_unresponsive_capture() -> Self {
        let mut share = Self::new(ShareSource::Unsupported);
        share.engine = Some(Engine::unresponsive());
        share.set(Status::Running(Report::Sources(1)));
        share
    }

    /// Nothing asked for, not muted.
    #[must_use]
    pub fn new(source: ShareSource) -> Self {
        let (reporting, reports) = mpsc::unbounded_channel();
        let (leaving, _) = watch::channel(false);
        let leave_lock = crate::transmit::TrackLock::new();
        leave_lock.reopen();
        Self {
            source,
            status: Status::Off,
            muted: false,
            revoked_while_publishing: false,
            mute_flag: Arc::default(),
            leave_flag: Arc::default(),
            leave_lock,
            leaving,
            wanted: None,
            target: Target::System,
            decided: KeptDecision::default(),
            selection: None,
            track: None,
            frames: None,
            feeder: None,
            engine: None,
            generation: 0,
            reports,
            reporting,
            counters: Arc::default(),
            shown: ShareView::OFF,
            streams: None,
            held: 0,
            resolved: 0,
        }
    }

    /// What the owner is shown: the state the share last settled in.
    #[must_use]
    pub fn view(&self) -> ShareView {
        self.shown
    }

    /// The current engine's stream decisions, while the share sound is running.
    pub(crate) fn streams(&self) -> Option<Arc<[StreamDecision]>> {
        self.streams.clone()
    }

    /// What the current engine says the sound is, while the share sound is running.
    pub(crate) fn selection(&self) -> Option<Arc<Selection>> {
        self.selection.clone()
    }

    /// The share's mute, as the owner asked for it.
    #[must_use]
    pub fn muted(&self) -> bool {
        self.muted
    }

    /// The captures' counters.
    #[must_use]
    pub fn counters(&self) -> Arc<ShareCounters> {
        Arc::clone(&self.counters)
    }

    /// Whether the captures are being closed.
    #[must_use]
    pub fn closing(&self) -> bool {
        matches!(self.status, Status::Closing { .. })
    }

    /// How many held commands may now be answered; they are answered in the order they were
    /// held. Zero until the share has settled.
    pub fn take_resolved(&mut self) -> usize {
        std::mem::take(&mut self.resolved)
    }

    fn set(&mut self, status: Status<R>) {
        if !matches!(status, Status::Running(Report::Sources(_))) {
            self.streams = None;
        }
        let was = std::mem::replace(&mut self.status, status);
        if let Status::Publishing { mut published, .. } = was {
            abandon::<R>(&mut published);
        }
        if let Some(view) = self.status.view() {
            self.shown = view;
            self.resolved += std::mem::take(&mut self.held);
        }
        // The selection goes with the view it describes: kept while the view still says on
        // (the captures closing, a v5 state still written of them), cleared once it does not.
        if self.shown.share_audio != VoiceControlShareAudio::On {
            self.selection = None;
        }
    }

    fn answer(&mut self) -> Answer {
        if self.status.in_flight() {
            self.held += 1;
            Answer::Held
        } else {
            Answer::Now
        }
    }

    /// `set_share_audio`, in a session that is running (not starting, not stopping).
    pub fn request(&mut self, request: ShareRequest, link: &Link<'_, R>) -> Answer {
        use VoiceControlShareAudioProblem as Problem;
        let Some(name) = request.application_name.filter(|_| request.capturing) else {
            self.wanted = None;
            self.stop(After::Off, true);
            return self.answer();
        };
        // The application scope needs a v5 target; the other scope is everything but the
        // call, whatever a v5 command named with it.
        let target = match (request.scope, request.target) {
            (Some(VoiceShareAudioScope::SystemExcludingCall), _) => Some(Target::System),
            (Some(VoiceShareAudioScope::Application), Some(target)) if target != Target::System => {
                Some(target)
            }
            _ => None,
        };
        if !link.connected {
            let kept = matches!(
                self.status,
                Status::Interrupted
                    | Status::Closing {
                        then: After::Interrupted,
                        ..
                    }
            );
            if kept {
                // The same room is still joined: the request stands for when it is back,
                // with the target it names now; one this helper cannot carry ends it.
                match target {
                    Some(target) => {
                        if self.target != target {
                            self.decided = KeptDecision::default();
                        }
                        self.wanted = Some(name);
                        self.target = target;
                    }
                    None => {
                        self.wanted = None;
                        self.stop(After::Refused(Problem::UnsupportedScope), true);
                    }
                }
            } else {
                // Not kept: the owner asks again once it sees `connected`.
                self.wanted = None;
                self.stop(After::Refused(Problem::NotConnected), true);
            }
            return self.answer();
        }
        let refusal = if !link.companion {
            Some(Problem::Unsupported)
        } else if target.is_none() {
            Some(Problem::UnsupportedScope)
        } else if matches!(self.source, ShareSource::Unsupported) {
            Some(Problem::Unsupported)
        } else {
            None
        };
        if let Some(problem) = refusal {
            self.wanted = None;
            self.stop(After::Refused(problem), true);
            return self.answer();
        }
        let target = target.unwrap_or(Target::System);
        let renamed = self.wanted.as_deref() != Some(name.as_str());
        let retargeted = self.target != target;
        // A new request decides afresh; the same one, asked again, goes on as it was.
        if retargeted || self.wanted.is_none() {
            self.decided = KeptDecision::default();
        }
        self.wanted = Some(name.clone());
        self.target = target.clone();
        match &mut self.status {
            Status::Publishing { .. } | Status::Starting { .. } | Status::Running(_) => {
                if let Some(engine) = &self.engine {
                    if renamed {
                        engine.rename(name);
                    }
                    if retargeted {
                        engine.retarget(target, Arc::clone(&self.decided));
                    }
                }
            }
            // Closing for a reconnect keeps its track: the captures open again on it once
            // they are closed (`closed`), with the name now asked for. Publishing a second
            // track over the kept one would leave one nobody unpublishes.
            Status::Closing { then, .. } => {
                if !(*then == After::Interrupted && self.track.is_some()) {
                    *then = After::Start;
                }
            }
            Status::Off | Status::Refused(_) | Status::Interrupted => self.publish(link),
        }
        self.answer()
    }

    /// `set_share_audio_mute`: the published track's mute, and nothing else.
    pub fn set_mute(&mut self, muted: bool) {
        self.muted = muted;
        self.mute_flag.store(muted, Ordering::SeqCst);
        if let Some(track) = &self.track {
            if muted {
                track.mute();
            } else {
                track.unmute();
            }
        }
    }

    /// Publishes the track, on a task of its own: the session goes on meanwhile.
    fn publish(&mut self, link: &Link<'_, R>) {
        let Some(room) = link.room.filter(|_| link.connected) else {
            self.wanted = None;
            self.set(Status::Refused(VoiceControlShareAudioProblem::NotConnected));
            return;
        };
        self.revoked_while_publishing = false;
        let publishing = room.publish_share_audio();
        let (answer, published) = oneshot::channel();
        tokio::spawn(async move {
            let result = publishing.await;
            // Nobody waits any more (a stop, the publish taking too long, the session
            // ending): what was published is taken back at once.
            if let Err(Ok((track, _feed))) = answer.send(result) {
                track.mute();
                unpublish_within(track).await;
            }
        });
        self.set(Status::Publishing {
            published,
            until: Instant::now() + PUBLISH_LIMIT,
        });
    }

    /// Closes everything and goes to `then` once every capture is closed. With `unpublish`
    /// the track is unpublished; without, it is dropped with the room it belongs to.
    fn stop(&mut self, then: After, unpublish: bool) {
        // A publish still under way is let go of: its task takes back what it publishes.
        if let Some(track) = self.track.take() {
            // Silent at once, before anything else.
            tokio::spawn(stop_track(track, unpublish));
        }
        self.frames = None;
        if let Some(feeder) = self.feeder.take() {
            feeder.abort();
        }
        self.close_engine(then);
    }

    fn close_engine(&mut self, then: After) {
        match &self.engine {
            Some(engine) => {
                engine.stop();
                self.set(Status::Closing {
                    until: Instant::now() + STOP_LIMIT,
                    then,
                });
            }
            None => self.after(then),
        }
    }

    fn after(&mut self, then: After) {
        match then {
            After::Off => self.set(Status::Off),
            After::Refused(problem) => self.set(Status::Refused(problem)),
            After::Interrupted => self.set(Status::Interrupted),
            // Published again by `on_wake`, which has the room.
            After::Start => self.set(Status::Off),
        }
    }

    /// Starts the engine on the published track.
    fn start_engine(&mut self) {
        let (ShareSource::Captures(captures), Some(name), Some(frames)) =
            (&self.source, self.wanted.clone(), self.frames.clone())
        else {
            self.set(Status::Refused(VoiceControlShareAudioProblem::NoPipewire));
            return;
        };
        self.generation += 1;
        match Engine::spawn(
            captures,
            name.clone(),
            Selector::kept(self.target.clone(), &name, Arc::clone(&self.decided)),
            self.generation,
            frames,
            self.reporting.clone(),
            Arc::clone(&self.counters),
        ) {
            Ok(engine) => {
                self.engine = Some(engine);
                self.set(Status::Starting {
                    until: Instant::now() + FIRST_COUNT_LIMIT,
                });
            }
            Err(_) => {
                log::warn!("share audio: no thread could be started for the captures");
                self.wanted = None;
                self.stop(
                    After::Refused(VoiceControlShareAudioProblem::NoPipewire),
                    true,
                );
            }
        }
    }

    /// Waits for what the share waits on: a publish, the engine's word, or a deadline.
    /// Never, when it waits on nothing. Dropping this loses nothing.
    pub async fn wake(&mut self) -> Wake<R> {
        let until = match &self.status {
            Status::Publishing { until, .. }
            | Status::Starting { until }
            | Status::Closing { until, .. } => Some(*until),
            _ => None,
        };
        let deadline = async {
            match until {
                Some(until) => tokio::time::sleep_until(until).await,
                None => std::future::pending().await,
            }
        };
        let status = &mut self.status;
        let reports = &mut self.reports;
        let published = async {
            match status {
                Status::Publishing { published, .. } => published.await,
                _ => std::future::pending().await,
            }
        };
        tokio::select! {
            biased;
            Some(reported) = reports.recv() => Wake::Report(reported),
            published = published => match published {
                Ok(result) => Wake::Published(result),
                // The task ended without an answer: it was refused.
                Err(_) => Wake::Published(Err(SdkError::scrubbed("the publish ended without an answer"))),
            },
            () = deadline => Wake::Deadline,
        }
    }

    /// Carries out what woke the share.
    pub fn on_wake(&mut self, wake: Wake<R>, link: &Link<'_, R>) {
        use VoiceControlShareAudioProblem as Problem;
        match wake {
            Wake::Published(Ok((track, feed))) => {
                if !matches!(self.status, Status::Publishing { .. }) || self.wanted.is_none() {
                    track.mute();
                    tokio::spawn(unpublish_within(track));
                    return;
                }
                // The grant was taken back while the publish was under way: an event said so
                // meanwhile. The permission the SDK holds now is not asked: the server took
                // the track, so it had granted the share, but the SDK applies that grant
                // apart from this answer and may still hold the permission before it (issue
                // #3404). A revoke not read yet comes as an event and ends the sound then.
                if std::mem::take(&mut self.revoked_while_publishing) {
                    log::info!(
                        "share audio: the share's grant was taken back during the publish; its track is unpublished"
                    );
                    track.mute();
                    tokio::spawn(unpublish_within(track));
                    self.wanted = None;
                    self.set(Status::Refused(Problem::PublishRefused));
                    return;
                }
                // Never two: a track still held is taken back before this one is kept.
                if let Some(old) = self.track.take() {
                    old.mute();
                    tokio::spawn(unpublish_within(old));
                }
                // Straight after the publish, which left it unmuted: the mute asked for.
                if self.muted {
                    track.mute();
                }
                self.leave_lock.on_close(feed.leave_handle());
                let (frames, feeding) = mpsc::channel(FRAME_QUEUE);
                self.feeder = Some(tokio::spawn(feed_mix(
                    feed,
                    feeding,
                    Arc::clone(&self.mute_flag),
                    Arc::clone(&self.leave_flag),
                    self.leave_lock.clone(),
                    self.leaving.subscribe(),
                )));
                self.frames = Some(frames);
                self.track = Some(track);
                self.start_engine();
            }
            Wake::Published(Err(_)) => {
                // The SDK's words are not repeated: the reason is enough.
                log::warn!("share audio: the media server refused the share's track");
                self.wanted = None;
                self.set(Status::Refused(Problem::PublishRefused));
            }
            Wake::Report(Reported {
                generation,
                report,
                streams,
                selection,
            }) => {
                if self.engine.as_ref().map(Engine::generation) != Some(generation) {
                    return;
                }
                match report {
                    Report::Closed => {
                        self.engine = None;
                        if let Status::Closing { then, .. } = self.status {
                            self.closed(then, link);
                        }
                    }
                    report => {
                        if matches!(self.status, Status::Starting { .. } | Status::Running(_)) {
                            self.streams = streams;
                            self.set(Status::Running(report));
                            // After `set`, which clears it for anything but a count.
                            if matches!(report, Report::Sources(_)) {
                                self.selection = selection;
                            }
                        }
                    }
                }
            }
            Wake::Deadline => match &self.status {
                Status::Publishing { .. } => {
                    log::warn!(
                        "share audio: publishing the share's track took longer than {} ms",
                        PUBLISH_LIMIT.as_millis()
                    );
                    self.wanted = None;
                    self.set(Status::Refused(Problem::PublishRefused));
                }
                Status::Starting { .. } => self.set(Status::Running(Report::NoPipewire)),
                Status::Closing { then, .. } => {
                    let then = *then;
                    log::warn!(
                        "share audio: the captures took longer than {} ms to close; they are closing",
                        STOP_LIMIT.as_millis()
                    );
                    // The engine closes them all the same; its word no longer counts.
                    self.engine = None;
                    self.closed(then, link);
                }
                _ => {}
            },
        }
    }

    /// Every capture is closed: what was to follow.
    fn closed(&mut self, then: After, link: &Link<'_, R>) {
        match then {
            After::Interrupted if link.connected && self.track.is_some() => self.resume(link),
            After::Start if self.wanted.is_some() => self.publish(link),
            then => self.after(then),
        }
    }

    /// The session is connected (again, or for the first time): a `not_connected` refusal
    /// is over.
    pub fn connected(&mut self) {
        if matches!(
            self.status,
            Status::Refused(VoiceControlShareAudioProblem::NotConnected)
        ) {
            self.set(Status::Off);
        }
    }

    /// The SDK is reconnecting: the captures close and the request is kept for this room.
    pub fn reconnecting(&mut self) {
        match &mut self.status {
            Status::Publishing { .. } => {
                self.wanted = None;
                self.set(Status::Refused(VoiceControlShareAudioProblem::NotConnected));
            }
            // The track and its feeder are kept: the same room may come back.
            Status::Starting { .. } | Status::Running(_) => {
                self.close_engine(After::Interrupted);
            }
            Status::Closing { then, .. } => {
                if *then == After::Start {
                    self.wanted = None;
                    *then = After::Refused(VoiceControlShareAudioProblem::NotConnected);
                }
            }
            Status::Off | Status::Refused(_) | Status::Interrupted => {}
        }
    }

    /// The SDK restored the connection: a request kept through it captures again.
    pub fn reconnected(&mut self, link: &Link<'_, R>) {
        if matches!(self.status, Status::Interrupted) {
            self.resume(link);
        }
    }

    /// After an interruption, the captures open again only on a track that is still
    /// published and still allowed: a grant taken back during the reconnect, or a republish
    /// that failed, ends the share's sound instead.
    fn resume(&mut self, link: &Link<'_, R>) {
        let held = self
            .track
            .as_ref()
            .map(|track| (track.is_allowed(), track.is_published()));
        match held {
            Some((true, true)) if self.wanted.is_some() && link.connected => {
                self.start_engine();
            }
            Some((false, _)) => {
                log::info!(
                    "share audio: the share's grant was taken back during the reconnect; the captures stay closed"
                );
                self.wanted = None;
                self.stop(After::Off, true);
            }
            Some((true, false)) => {
                log::warn!(
                    "share audio: the share's track was not published again after the reconnect; the captures stay closed"
                );
                self.wanted = None;
                self.stop(After::Off, true);
            }
            _ => {
                self.wanted = None;
                self.stop(After::Off, true);
            }
        }
    }

    /// The SDK published the share's track again, and enabled it whatever its mute was
    /// (the same track, whose muted flag survives, so LiveKit's mute alone is a no-op on
    /// it). The mute asked for is applied again and the track disabled, as the microphone's
    /// is (§13 row 12); the feeder hands it nothing meanwhile either way.
    pub fn republished(&mut self) {
        if self.muted
            && let Some(track) = &self.track
        {
            track.mute();
            track.disable();
        }
    }

    /// This participant's permission changed; `allowed` is what that change itself said. If
    /// the share's grant was taken back (the share ended, or conchd withdrew it), by this
    /// change or by the permission the SDK holds now, the track is unpublished here, since
    /// the SDK does not drop a local track the server closed, and the captures close: the
    /// share's sound is off and its request is over. Either one saying no is enough, so a
    /// revoke followed at once by a re-grant still ends it. A publish still under way is
    /// marked, and its answer is not kept.
    pub fn permission_changed(&mut self, allowed: bool) {
        if matches!(self.status, Status::Publishing { .. }) {
            self.revoked_while_publishing |= !allowed;
            return;
        }
        let Some(track) = &self.track else { return };
        if allowed && track.is_allowed() {
            return;
        }
        log::info!(
            "share audio: the share's grant was taken back; its track is unpublished and the captures close"
        );
        self.wanted = None;
        self.stop(After::Off, true);
    }

    /// The connection is over: nothing is kept for the next one.
    pub fn disconnected(&mut self) {
        self.wanted = None;
        self.stop(After::Off, false);
    }

    /// The session is leaving, or its owner is gone: everything closes.
    pub fn leave(&mut self) {
        self.leave_lock.close_for_leave();
        self.leave_flag.store(true, Ordering::SeqCst);
        self.leaving.send_replace(true);
        self.wanted = None;
        // Sources stop before any track operation: a republished or re-enabled track then
        // has no frames even if its mute, disable or unpublish is slow.
        self.frames = None;
        if let Some(feeder) = self.feeder.take() {
            feeder.abort();
        }
        if let Some(engine) = &self.engine {
            engine.stop();
        }
        // The per-frame gate, not a synchronous SDK mute, is Leave's send cutoff.
        self.track = None;
        self.close_engine(After::Off);
    }

    /// Waits, at most `limit`, until the captures are closed, as leaving does. A link with
    /// no room: nothing is started from here.
    pub async fn until_closed(&mut self, limit: Duration) {
        let none = Link {
            connected: false,
            companion: false,
            room: None,
        };
        let deadline = Instant::now() + limit;
        while self.status.in_flight() {
            match tokio::time::timeout_at(deadline, self.wake()).await {
                Ok(wake) => self.on_wake(wake, &none),
                Err(_) => {
                    if let Status::Closing { then, .. } = self.status {
                        self.engine = None;
                        self.after(then);
                    } else {
                        self.set(Status::Off);
                    }
                }
            }
        }
    }
}

/// A publish nobody will take any more: closed, so that one still under way finds nobody and
/// takes its track back itself (`publish`), and one already answered is taken back here.
fn abandon<R: RoomHandle>(published: &mut oneshot::Receiver<Published<R>>) {
    published.close();
    if let Ok(Ok((track, _feed))) = published.try_recv() {
        // Its feed is dropped here; Leave does not make a synchronous mute call.
        tokio::spawn(unpublish_within(track));
    }
}

/// Unpublishes the track, and says so when that took longer than [`UNPUBLISH_LIMIT`]: the
/// track was muted before, so a slow unpublish sends nothing meanwhile.
async fn unpublish_within<T: ShareAudioTrack>(track: T) {
    if tokio::time::timeout(UNPUBLISH_LIMIT, track.unpublish())
        .await
        .is_err()
    {
        log::warn!(
            "share audio: unpublishing the share's track took longer than {} ms",
            UNPUBLISH_LIMIT.as_millis()
        );
    }
}

/// Mutes and disables on a bounded blocking task, then unpublishes if asked. The session
/// loop never waits for a synchronous SDK call while a share-stop and Leave arrive together.
async fn stop_track<T: ShareAudioTrack>(track: T, unpublish: bool) {
    let silenced = tokio::task::spawn_blocking(move || {
        track.mute();
        track.disable();
        track
    });
    match tokio::time::timeout(UNPUBLISH_LIMIT, silenced).await {
        Ok(Ok(track)) => {
            if unpublish {
                unpublish_within(track).await;
            }
        }
        Ok(Err(_)) => log::warn!("share audio: the track's mute or disable was interrupted"),
        Err(_) => log::warn!(
            "share audio: the track's mute or disable took longer than {} ms",
            UNPUBLISH_LIMIT.as_millis()
        ),
    }
}

/// One in how many frames is let go while the share's sound lags more than
/// [`BACKLOG_FRAMES`] behind, when none of them is silent (see [`Lag`]).
const DRAIN_EVERY: u32 = 4;

/// How far the share's sound lags behind the moment it was mixed, as the feeder can know it,
/// and the drain that brings it back (issue #3314).
///
/// The track's audio source plays one 10 ms frame every 10 ms while it holds one, and
/// silence while it holds none (`webrtc-sys`'s `AudioTrackSource`). So when the engine is
/// late the source plays silence, and the frames made up afterwards play that much later:
/// nothing plays faster than real time, and that lag would stay for the rest of the share,
/// each stall adding to it until the queue is full and frames are dropped there anyway.
/// The lag is the frames the source still holds (modelled from what was handed to it and
/// when: it plays them back to back from the first, and nothing while it is empty) and the
/// frames waiting in the queue. Past [`BACKLOG_FRAMES`] it is drained:
///
/// - a silent frame is let go at once, which nobody can hear;
/// - otherwise one frame in [`DRAIN_EVERY`] is let go, each a 10 ms splice on its own, kept
///   apart by whole frames. Cutting the excess in one piece would cut a word or a note out
///   whole; letting every other frame go would garble the sound for that time. One in four
///   plays it a third fast: after a 120 ms stall, 8 frames are let go and the lag is back
///   within the backlog about 190 ms after the frames made up for arrive
///   (`the_lag_a_late_engine_leaves_drains_back_to_the_backlog`).
///
/// Within the backlog nothing is let go: those frames are the cushion that carries the sound
/// over the next short stall without silence.
#[derive(Debug, Default)]
struct Lag {
    /// When the source will have played every frame handed to it.
    played_until: Option<Instant>,
    /// Frames kept since the last one let go, while draining.
    kept: u32,
}

impl Lag {
    /// Whether `frame`, taken from the queue at `now` with `queued` more behind it, is to be
    /// handed to the source.
    fn keep(&mut self, now: Instant, queued: usize, frame: &StereoFrame) -> bool {
        let frame_time = Duration::from_millis(u64::from(conch_voice_audio::FRAME_MS));
        let held = self.played_until.map_or(0, |until| {
            let ahead = until.saturating_duration_since(now).as_nanos();
            usize::try_from(ahead.div_ceil(frame_time.as_nanos())).unwrap_or(usize::MAX)
        });
        if held.saturating_add(queued) <= BACKLOG_FRAMES {
            self.kept = 0;
            return true;
        }
        if frame.iter().all(|sample| *sample == 0.0) {
            return false;
        }
        self.kept += 1;
        if self.kept >= DRAIN_EVERY {
            self.kept = 0;
            return false;
        }
        true
    }

    /// `now`, one frame was handed to the source.
    fn handed(&mut self, now: Instant) {
        let frame_time = Duration::from_millis(u64::from(conch_voice_audio::FRAME_MS));
        let start = self.played_until.map_or(now, |until| until.max(now));
        self.played_until = Some(start + frame_time);
    }
}

/// Hands each mixed frame to the track's audio source, until the engine and the share let go
/// of the queue. While the share is muted nothing is handed over: the frame is taken from the
/// queue, so that the engine is never held up, and let go. A lag that a late engine left
/// behind is drained back to the backlog ([`Lag`]).
async fn feed_mix<F: ShareAudioFeed>(
    mut feed: F,
    mut frames: mpsc::Receiver<StereoFrame>,
    muted: Arc<AtomicBool>,
    leave_flag: Arc<AtomicBool>,
    leave_lock: crate::transmit::TrackLock,
    mut leaving: watch::Receiver<bool>,
) {
    let mut lag = Lag::default();
    while let Some(frame) = frames.recv().await {
        if leave_flag.load(Ordering::SeqCst) || *leaving.borrow() {
            break;
        }
        let now = Instant::now();
        if !muted.load(Ordering::SeqCst) && lag.keep(now, frames.len(), &frame) {
            lag.handed(now);
            // Leave wins a race with a send already in flight: the pending future is
            // dropped here rather than being allowed to hand its frame over later.
            tokio::select! {
                biased;
                changed = leaving.changed() => {
                    if changed.is_err() || *leaving.borrow_and_update() {
                        break;
                    }
                }
                () = feed.send(&frame, &leave_lock) => {}
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use std::sync::Mutex;
    use std::sync::atomic::{AtomicBool, Ordering};

    use conch_voice_api::VoiceShareAudioScope;

    use super::*;
    use crate::sdk::{MicFeed, MicTrack};
    use crate::share_capture::{
        Capture, CaptureSpec, Captures, Graph, Look, OpenFailed, Registry, ToneCapture,
    };
    use crate::share_eligibility::{NoTree, ProcessTree, StreamFacts};

    /// What the fake room was asked to do with the share's track.
    #[derive(Default)]
    struct Book {
        published: u32,
        refuse: u32,
        hang: bool,
        muted: bool,
        mutes: u32,
        unmutes: u32,
        unpublished: u32,
        disables: u32,
        frames: u64,
        /// The share's grant taken back: the permission the SDK holds no longer allows it.
        revoked: bool,
        /// The track no longer among the participant's publications (a failed republish).
        gone: bool,
    }

    #[derive(Clone, Default)]
    struct Room(Arc<Mutex<Book>>);

    struct Track(Arc<Mutex<Book>>);
    struct Feed(Arc<Mutex<Book>>);

    impl ShareAudioTrack for Track {
        fn id(&self) -> String {
            "TR_share".to_owned()
        }
        fn is_allowed(&self) -> bool {
            !self.0.lock().unwrap().revoked
        }
        fn is_published(&self) -> bool {
            !self.0.lock().unwrap().gone
        }
        fn mute(&self) {
            let mut book = self.0.lock().unwrap();
            book.muted = true;
            book.mutes += 1;
        }
        fn unmute(&self) {
            let mut book = self.0.lock().unwrap();
            book.muted = false;
            book.unmutes += 1;
        }
        fn disable(&self) {
            self.0.lock().unwrap().disables += 1;
        }
        fn unpublish(self) -> impl Future<Output = ()> + Send + 'static {
            self.0.lock().unwrap().unpublished += 1;
            async {}
        }
    }

    impl ShareAudioFeed for Feed {
        async fn send(&mut self, _frame: &StereoFrame, leaving: &crate::transmit::TrackLock) {
            leaving
                .hand_over(|| async { self.0.lock().unwrap().frames += 1 })
                .await;
        }
    }

    /// The track's audio source as `webrtc-sys` has it, fed on the paused clock: each frame
    /// handed over is recorded when it was.
    #[derive(Clone, Default)]
    struct Source(Arc<Mutex<Vec<Instant>>>);

    impl ShareAudioFeed for Source {
        async fn send(&mut self, _frame: &StereoFrame, leaving: &crate::transmit::TrackLock) {
            leaving
                .hand_over(|| async { self.0.lock().unwrap().push(Instant::now()) })
                .await;
        }
    }

    impl Source {
        /// The frames the source still holds at `now`: it plays the frames it was handed
        /// back to back, one every 10 ms from the first, and silence while it holds none.
        fn held(&self, now: Instant) -> u128 {
            let tick = Duration::from_millis(10);
            let mut played_until: Option<Instant> = None;
            for at in self.0.lock().unwrap().iter() {
                let start = played_until.map_or(*at, |until| until.max(*at));
                played_until = Some(start + tick);
            }
            played_until.map_or(0, |until| {
                until
                    .saturating_duration_since(now)
                    .as_nanos()
                    .div_ceil(tick.as_nanos())
            })
        }

        fn handed(&self) -> usize {
            self.0.lock().unwrap().len()
        }
    }

    /// Issue #3314: after the engine was late by 120 ms, the source played silence for it and
    /// the 12 frames made up afterwards came at once. That lag drains back to the backlog,
    /// one frame in four let go, and stays there; nothing is let go while there is no lag.
    #[tokio::test(start_paused = true)]
    async fn the_lag_a_late_engine_leaves_drains_back_to_the_backlog() {
        let source = Source::default();
        let (frames, feeding) = mpsc::channel(FRAME_QUEUE);
        let lock = crate::transmit::TrackLock::new();
        lock.reopen();
        let (_leave, leaving) = watch::channel(false);
        let feeder = tokio::spawn(feed_mix(
            source.clone(),
            feeding,
            Arc::new(AtomicBool::new(false)),
            Arc::new(AtomicBool::new(false)),
            lock,
            leaving,
        ));
        let tone = [0.25_f32; conch_voice_audio::STEREO_FRAME_LEN];
        let tick = Duration::from_millis(10);
        for _ in 0..50 {
            frames.send(tone).await.unwrap();
            tokio::time::sleep(tick).await;
            assert!(source.held(Instant::now()) <= 1);
        }
        assert_eq!(source.handed(), 50, "nothing is let go without a lag");

        tokio::time::sleep(Duration::from_millis(120)).await;
        for _ in 0..12 {
            frames.send(tone).await.unwrap();
        }
        let mut recovered = None;
        for at in 0..100 {
            frames.send(tone).await.unwrap();
            tokio::time::sleep(tick).await;
            let lag = source.held(Instant::now()) + frames.max_capacity() as u128
                - frames.capacity() as u128;
            if at == 0 {
                assert!(lag > BACKLOG_FRAMES as u128, "the stall left no lag: {lag}");
            }
            match recovered {
                None if lag <= BACKLOG_FRAMES as u128 => recovered = Some(at),
                None => {}
                Some(_) => assert!(lag <= BACKLOG_FRAMES as u128, "the lag came back: {lag}"),
            }
        }
        let recovered = recovered.expect("the lag never drained back to the backlog");
        // 8 frames beyond the backlog, one let go in every 4: 19 frames, 190 ms, on this
        // clock; the bound leaves room for a frame's rounding either way.
        assert!(recovered <= 25, "the lag took {recovered} frames to drain");
        let let_go = 50 + 12 + 100 - source.handed();
        assert!((7..=10).contains(&let_go), "{let_go} frames were let go");
        drop(frames);
        feeder.await.unwrap();
    }

    /// A silent frame is let go at once while the sound lags; within the backlog none is,
    /// and a sounding frame is let go one in [`DRAIN_EVERY`].
    #[test]
    fn a_lag_lets_silence_go_first_and_then_one_frame_in_four() {
        let tone = [0.25_f32; conch_voice_audio::STEREO_FRAME_LEN];
        let silence = conch_voice_audio::STEREO_SILENCE;
        let now = Instant::now();
        let mut lag = Lag::default();
        assert!(
            lag.keep(now, BACKLOG_FRAMES, &silence),
            "within the backlog"
        );
        assert!(!lag.keep(now, BACKLOG_FRAMES + 1, &silence));
        let kept: Vec<bool> = (0..8)
            .map(|_| lag.keep(now, BACKLOG_FRAMES + 1, &tone))
            .collect();
        assert_eq!(kept, [true, true, true, false, true, true, true, false]);
        // What the source holds counts as lag too.
        let mut lag = Lag::default();
        for _ in 0..BACKLOG_FRAMES + 1 {
            lag.handed(now);
        }
        assert!(!lag.keep(now, 0, &silence));
        assert!(lag.keep(now + Duration::from_millis(10), 0, &silence));
    }

    #[derive(Clone)]
    struct NoMic;
    impl MicTrack for NoMic {
        fn mute(&self) {}
        fn unmute(&self) {}
        fn disable(&self) {}
        fn is_published(&self) -> bool {
            true
        }
        fn unpublish(self) -> impl Future<Output = ()> + Send + 'static {
            std::future::ready(())
        }
    }
    impl MicFeed for NoMic {
        async fn send(
            &mut self,
            _frame: conch_voice_audio::GatedFrame<'_>,
            _leaving: &crate::transmit::TrackLock,
        ) -> bool {
            false
        }
    }

    impl RoomHandle for Room {
        type Track = NoMic;
        type Feed = NoMic;
        type ShareTrack = Track;
        type ShareFeed = Feed;

        fn publish_microphone(
            &self,
        ) -> impl Future<Output = Result<(NoMic, NoMic), SdkError>> + Send + 'static {
            std::future::ready(Ok((NoMic, NoMic)))
        }

        fn publish_share_audio(
            &self,
        ) -> impl Future<Output = Result<(Track, Feed), SdkError>> + Send + 'static {
            let book = Arc::clone(&self.0);
            async move {
                let hang = {
                    let mut b = book.lock().unwrap();
                    if b.refuse > 0 {
                        b.refuse -= 1;
                        return Err(SdkError::scrubbed("FAKE: not allowed"));
                    }
                    b.published += 1;
                    b.muted = false;
                    b.hang
                };
                if hang {
                    tokio::time::sleep(Duration::from_secs(60)).await;
                }
                Ok((Track(Arc::clone(&book)), Feed(book)))
            }
        }

        fn is_connected(&self) -> bool {
            true
        }

        async fn close(self) {}
    }

    /// A graph of streams the test sets, whose captures count themselves.
    #[derive(Clone, Default)]
    struct World(Arc<Mutex<(u64, Vec<StreamFacts>)>>, Arc<AtomicBool>);

    impl World {
        fn play(&self, serials: &[u64]) {
            let mut state = self.0.lock().unwrap();
            state.0 += 1;
            state.1 = serials
                .iter()
                .map(|serial| StreamFacts {
                    application_binary: None,
                    serial: Some(*serial),
                    sec_pid: Some(9000),
                    application_process_id: None,
                    application_name: None,
                    media_name: None,
                })
                .collect();
        }
    }

    impl Graph for World {
        fn look(&mut self, since: Option<u64>) -> Look {
            let state = self.0.lock().unwrap();
            if since == Some(state.0) {
                return Look::Unchanged;
            }
            Look::Changed(Registry {
                generation: state.0,
                streams: state.1.clone(),
            })
        }
        fn open_capture(&mut self, _spec: CaptureSpec) -> Result<Box<dyn Capture>, OpenFailed> {
            Ok(Box::new(ToneCapture::new(440.0, 0.1)))
        }
    }

    fn source(world: &World) -> ShareSource {
        let graph = world.clone();
        let tree_gone = Arc::clone(&world.1);
        ShareSource::Captures(Captures {
            graph: Arc::new(move |_| Some(Box::new(graph.clone()) as Box<dyn Graph>)),
            tree: Arc::new(move || {
                if tree_gone.load(Ordering::SeqCst) {
                    Err(NoTree::Unreadable)
                } else {
                    ProcessTree::build(Some(4100), 4000, &[(4100, 4000)])
                }
            }),
            own_pid: Some(4100),
        })
    }

    fn start(name: &str) -> ShareRequest {
        ShareRequest {
            capturing: true,
            scope: Some(VoiceShareAudioScope::SystemExcludingCall),
            application_name: Some(name.to_owned()),
            target: None,
        }
    }

    fn stop() -> ShareRequest {
        ShareRequest {
            capturing: false,
            scope: None,
            application_name: None,
            target: None,
        }
    }

    fn link(room: &Room) -> Link<'_, Room> {
        Link {
            connected: true,
            companion: true,
            room: Some(room),
        }
    }

    /// Runs the share until it has settled, and says how many held commands were resolved.
    async fn settle(share: &mut ShareAudio<Room>, room: &Room) -> usize {
        settle_on(share, &link(room)).await
    }

    async fn settle_on(share: &mut ShareAudio<Room>, link: &Link<'_, Room>) -> usize {
        let mut resolved = 0;
        while share.status.in_flight() {
            let wake = tokio::time::timeout(Duration::from_secs(10), share.wake())
                .await
                .expect("the share settles");
            share.on_wake(wake, link);
            resolved += share.take_resolved();
        }
        resolved + share.take_resolved()
    }

    /// Takes the engine's reports until the view is `want`.
    async fn until_view(share: &mut ShareAudio<Room>, room: &Room, want: ShareView) {
        let deadline = Instant::now() + Duration::from_secs(10);
        while share.view() != want {
            let wake = tokio::time::timeout_at(deadline, share.wake())
                .await
                .unwrap_or_else(|_| panic!("never {want:?}; {:?}", share.view()));
            share.on_wake(wake, &link(room));
        }
    }

    #[tokio::test]
    async fn outside_connected_without_a_companion_or_for_one_application_it_is_refused_into_the_state()
     {
        use VoiceControlShareAudioProblem as Problem;
        let world = World::default();
        let room = Room::default();
        let mut share: ShareAudio<Room> = ShareAudio::new(source(&world));

        let connecting = Link {
            connected: false,
            companion: true,
            room: None,
        };
        assert_eq!(share.request(start("Conch"), &connecting), Answer::Now);
        assert_eq!(share.view(), ShareView::unavailable(Problem::NotConnected));
        // Not kept: connecting clears it, and nothing is asked of the room.
        share.connected();
        assert_eq!(share.view(), ShareView::OFF);

        let alone = Link {
            connected: true,
            companion: false,
            room: Some(&room),
        };
        assert_eq!(share.request(start("Conch"), &alone), Answer::Now);
        assert_eq!(share.view(), ShareView::unavailable(Problem::Unsupported));

        let mut one = start("Conch");
        one.scope = Some(VoiceShareAudioScope::Application);
        assert_eq!(share.request(one, &link(&room)), Answer::Now);
        assert_eq!(
            share.view(),
            ShareView::unavailable(Problem::UnsupportedScope)
        );

        // A helper that cannot capture on its platform.
        let mut elsewhere: ShareAudio<Room> = ShareAudio::new(ShareSource::Unsupported);
        assert_eq!(elsewhere.request(start("Conch"), &link(&room)), Answer::Now);
        assert_eq!(
            elsewhere.view(),
            ShareView::unavailable(Problem::Unsupported)
        );

        // A stop brings each back to off.
        assert_eq!(share.request(stop(), &link(&room)), Answer::Now);
        assert_eq!(share.view(), ShareView::OFF);
        assert_eq!(room.0.lock().unwrap().published, 0, "nothing was published");
    }

    #[tokio::test]
    async fn a_request_publishes_then_captures_and_its_ack_waits_for_the_count() {
        let world = World::default();
        world.play(&[2, 3]);
        let room = Room::default();
        let mut share: ShareAudio<Room> = ShareAudio::new(source(&world));
        assert_eq!(share.request(start("Conch"), &link(&room)), Answer::Held);
        // Meanwhile the state is what it was.
        assert_eq!(share.view(), ShareView::OFF);
        // Looked at as soon as the request is answered: the count is already there.
        let mut answered = 0;
        while answered == 0 {
            let wake = tokio::time::timeout(Duration::from_secs(10), share.wake())
                .await
                .expect("the request is answered");
            share.on_wake(wake, &link(&room));
            answered = share.take_resolved();
        }
        assert_eq!(answered, 1);
        assert_eq!(share.view(), ShareView::on(2), "answered before the count");
        assert_eq!(room.0.lock().unwrap().published, 1);
        assert_eq!(share.counters().open.load(Ordering::SeqCst), 2);

        // The same request again changes nothing and is answered at once.
        assert_eq!(share.request(start("Conch"), &link(&room)), Answer::Now);
        assert_eq!(room.0.lock().unwrap().published, 1);

        // Nothing playing: on, silent, no_sources.
        world.play(&[]);
        until_view(&mut share, &room, ShareView::on(0)).await;
        assert_eq!(
            share.view().problem,
            Some(VoiceControlShareAudioProblem::NoSources)
        );

        // The mix reaches the track.
        let deadline = Instant::now() + Duration::from_secs(10);
        while room.0.lock().unwrap().frames == 0 {
            assert!(Instant::now() < deadline);
            tokio::time::sleep(Duration::from_millis(5)).await;
        }

        // Stop: closed within the bound, then off, then the ack.
        let began = Instant::now();
        assert_eq!(share.request(stop(), &link(&room)), Answer::Held);
        assert_ne!(
            share.view(),
            ShareView::OFF,
            "not off before the captures close"
        );
        assert_eq!(settle(&mut share, &room).await, 1);
        assert!(began.elapsed() <= STOP_LIMIT, "{:?}", began.elapsed());
        assert_eq!(share.view(), ShareView::OFF);
        assert_eq!(share.counters().open.load(Ordering::SeqCst), 0);
        // The stop mutes the track and then unpublishes it, apart from the session loop.
        until_muted(&room).await;
        until_unpublished(&room, 1).await;
    }

    #[tokio::test]
    async fn the_share_mute_mutes_the_track_and_is_kept_across_a_publish() {
        let world = World::default();
        world.play(&[2]);
        let room = Room::default();
        let mut share: ShareAudio<Room> = ShareAudio::new(source(&world));
        // Muted before anything is published: kept, and applied straight after the publish.
        share.set_mute(true);
        assert!(share.muted());
        share.request(start("Conch"), &link(&room));
        settle(&mut share, &room).await;
        assert!(room.0.lock().unwrap().muted);
        let open = share.counters().open.load(Ordering::SeqCst);
        assert_eq!(open, 1);
        share.set_mute(false);
        assert!(!room.0.lock().unwrap().muted);
        // The captures are as they were.
        assert_eq!(share.counters().open.load(Ordering::SeqCst), open);
        assert_eq!(share.view(), ShareView::on(1));
        // A republish unmutes the track; the mute asked for is applied again.
        share.set_mute(true);
        room.0.lock().unwrap().muted = false;
        share.republished();
        assert!(room.0.lock().unwrap().muted);
        share.leave();
        share.until_closed(STOP_LIMIT).await;
        assert_eq!(share.counters().open.load(Ordering::SeqCst), 0);
        assert!(share.muted(), "the mute is a desired state");
    }

    #[tokio::test]
    async fn a_refused_publish_opens_nothing_and_a_later_one_succeeds() {
        let world = World::default();
        world.play(&[2]);
        let room = Room::default();
        room.0.lock().unwrap().refuse = 1;
        let mut share: ShareAudio<Room> = ShareAudio::new(source(&world));
        assert_eq!(share.request(start("Conch"), &link(&room)), Answer::Held);
        assert_eq!(settle(&mut share, &room).await, 1);
        assert_eq!(
            share.view(),
            ShareView::unavailable(VoiceControlShareAudioProblem::PublishRefused)
        );
        assert_eq!(share.counters().opened.load(Ordering::SeqCst), 0);
        // Granted now.
        assert_eq!(share.request(start("Conch"), &link(&room)), Answer::Held);
        settle(&mut share, &room).await;
        assert_eq!(share.view(), ShareView::on(1));
        share.leave();
        share.until_closed(STOP_LIMIT).await;
    }

    // No engine runs for a publish that hangs, so the clock can be paused.
    #[tokio::test(start_paused = true)]
    async fn a_publish_that_never_answers_is_refused_within_its_bound() {
        let world = World::default();
        let room = Room::default();
        room.0.lock().unwrap().hang = true;
        let mut share: ShareAudio<Room> = ShareAudio::new(source(&world));
        let began = Instant::now();
        assert_eq!(share.request(start("Conch"), &link(&room)), Answer::Held);
        assert_eq!(settle(&mut share, &room).await, 1);
        let took = began.elapsed();
        assert!(took >= PUBLISH_LIMIT, "{took:?}");
        assert!(
            took < Duration::from_millis(conch_voice_api::VOICE_CONTROL_ACK_TIMEOUT_MS),
            "{took:?}"
        );
        assert_eq!(
            share.view(),
            ShareView::unavailable(VoiceControlShareAudioProblem::PublishRefused)
        );
        assert_eq!(share.counters().opened.load(Ordering::SeqCst), 0);
    }

    #[tokio::test]
    async fn a_stop_or_a_leave_during_the_publish_lets_it_go_and_takes_it_back() {
        let world = World::default();
        world.play(&[2]);
        let room = Room::default();
        let mut share: ShareAudio<Room> = ShareAudio::new(source(&world));
        share.request(start("Conch"), &link(&room));
        // Stopped before the publish answered: off at once, and what the publish gives is
        // unpublished by its task.
        assert_eq!(share.request(stop(), &link(&room)), Answer::Now);
        assert_eq!(share.take_resolved(), 1, "the held start is answered first");
        assert_eq!(share.view(), ShareView::OFF);
        let deadline = Instant::now() + Duration::from_secs(10);
        while room.0.lock().unwrap().unpublished == 0 {
            assert!(
                Instant::now() < deadline,
                "the late publish was not taken back"
            );
            tokio::time::sleep(Duration::from_millis(5)).await;
        }
        assert_eq!(share.counters().opened.load(Ordering::SeqCst), 0);

        share.request(start("Conch"), &link(&room));
        share.leave();
        assert_eq!(share.take_resolved(), 1);
        assert_eq!(share.view(), ShareView::OFF);
        assert_eq!(share.counters().opened.load(Ordering::SeqCst), 0);
    }

    /// Waits, at most ten seconds, until the track has been muted: a stop or a revoke does it
    /// on a blocking thread, which may not have run when the share has settled.
    async fn until_muted(room: &Room) {
        let deadline = Instant::now() + Duration::from_secs(10);
        while !room.0.lock().unwrap().muted {
            assert!(Instant::now() < deadline, "the track was never muted");
            tokio::time::sleep(Duration::from_millis(2)).await;
        }
    }

    /// Waits, at most ten seconds, until the room has been asked to unpublish `n` tracks:
    /// the unpublish runs on a task of its own.
    async fn until_unpublished(room: &Room, n: u32) {
        let deadline = Instant::now() + Duration::from_secs(10);
        while room.0.lock().unwrap().unpublished < n {
            assert!(Instant::now() < deadline, "not unpublished");
            tokio::time::sleep(Duration::from_millis(2)).await;
        }
        assert_eq!(room.0.lock().unwrap().unpublished, n);
    }

    /// The server taking the share's grant back is seen only as a permission change (the
    /// SDK reports no unpublish of a local track the server closed): the helper unpublishes
    /// the track itself, closes the captures and says off. A change that still allows the
    /// share changes nothing.
    #[tokio::test]
    async fn the_grant_taken_back_unpublishes_the_track_closes_the_captures_and_says_off() {
        let world = World::default();
        world.play(&[2, 3]);
        let room = Room::default();
        let mut share: ShareAudio<Room> = ShareAudio::new(source(&world));
        share.request(start("Conch"), &link(&room));
        settle(&mut share, &room).await;
        share.permission_changed(true);
        assert_eq!(share.view(), ShareView::on(2));
        assert_eq!(room.0.lock().unwrap().unpublished, 0);

        room.0.lock().unwrap().revoked = true;
        share.permission_changed(false);
        settle(&mut share, &room).await;
        assert_eq!(share.view(), ShareView::OFF);
        assert_eq!(share.counters().open.load(Ordering::SeqCst), 0);
        until_muted(&room).await;
        // Unpublished by the helper itself.
        until_unpublished(&room, 1).await;
    }

    /// A grant taken back while the publish is under way is caught when the publish answers:
    /// the track is taken back at once and nothing is captured.
    #[tokio::test]
    async fn a_grant_taken_back_during_the_publish_takes_the_track_back_and_captures_nothing() {
        let world = World::default();
        world.play(&[2]);
        let room = Room::default();
        let mut share: ShareAudio<Room> = ShareAudio::new(source(&world));
        share.request(start("Conch"), &link(&room));
        // The permission event came while publishing: nothing is held yet to check.
        room.0.lock().unwrap().revoked = true;
        share.permission_changed(false);
        settle(&mut share, &room).await;
        assert_eq!(
            share.view(),
            ShareView::unavailable(VoiceControlShareAudioProblem::PublishRefused)
        );
        assert_eq!(share.counters().opened.load(Ordering::SeqCst), 0);
        until_unpublished(&room, 1).await;
    }

    /// Issue #3404: conchd grants the share just before the owner's command, and the SDK
    /// applies that grant apart from the server's answer to the publish, so the answer can
    /// come while the permission it holds is still the one before. The server took the
    /// track, so the sound starts on this command; the grant's own change, when it comes,
    /// changes nothing, and a real revoke after it still ends the sound.
    #[tokio::test]
    async fn a_publish_answered_before_the_grant_is_applied_here_is_kept() {
        let world = World::default();
        world.play(&[2]);
        let room = Room::default();
        let mut share: ShareAudio<Room> = ShareAudio::new(source(&world));
        // What the SDK holds is still the permission from before the grant.
        room.0.lock().unwrap().revoked = true;
        share.request(start("Conch"), &link(&room));
        settle(&mut share, &room).await;
        assert_eq!(share.view(), ShareView::on(1));

        // The grant is applied, and its change is passed on.
        room.0.lock().unwrap().revoked = false;
        share.permission_changed(true);
        settle(&mut share, &room).await;
        assert_eq!(share.view(), ShareView::on(1));
        {
            let book = room.0.lock().unwrap();
            assert_eq!((book.published, book.unpublished), (1, 0));
        }

        room.0.lock().unwrap().revoked = true;
        share.permission_changed(false);
        settle(&mut share, &room).await;
        assert_eq!(share.view(), ShareView::OFF);
        until_unpublished(&room, 1).await;
    }

    /// A revoke whose change is read only after the publish's answer ends the sound then.
    #[tokio::test]
    async fn a_revoke_read_just_after_the_publish_answered_ends_the_sound() {
        let world = World::default();
        world.play(&[2]);
        let room = Room::default();
        let mut share: ShareAudio<Room> = ShareAudio::new(source(&world));
        share.request(start("Conch"), &link(&room));
        room.0.lock().unwrap().revoked = true;
        let wake = share.wake().await;
        assert!(matches!(wake, Wake::Published(Ok(_))));
        share.on_wake(wake, &link(&room));
        share.permission_changed(false);
        settle(&mut share, &room).await;
        assert_eq!(share.view(), ShareView::OFF);
        assert_eq!(share.counters().open.load(Ordering::SeqCst), 0);
        until_unpublished(&room, 1).await;
    }

    /// A revoke that a re-grant follows at once is still seen: the change that said no ends
    /// the share's sound, although the permission held by the time it is read allows it
    /// again. During the publish it is remembered, and the publish's answer is not kept.
    #[tokio::test]
    async fn a_revoke_followed_at_once_by_a_regrant_still_ends_the_sound() {
        let world = World::default();
        world.play(&[2]);
        let room = Room::default();
        let mut share: ShareAudio<Room> = ShareAudio::new(source(&world));
        share.request(start("Conch"), &link(&room));
        settle(&mut share, &room).await;
        // Read after both: the SDK allows it again by now.
        share.permission_changed(false);
        share.permission_changed(true);
        settle(&mut share, &room).await;
        assert_eq!(share.view(), ShareView::OFF);
        assert_eq!(share.counters().open.load(Ordering::SeqCst), 0);
        until_unpublished(&room, 1).await;

        // The same during a publish.
        share.request(start("Conch"), &link(&room));
        share.permission_changed(false);
        share.permission_changed(true);
        settle(&mut share, &room).await;
        assert_eq!(
            share.view(),
            ShareView::unavailable(VoiceControlShareAudioProblem::PublishRefused)
        );
        until_unpublished(&room, 2).await;
        // A later publish is not held to it.
        share.request(start("Conch"), &link(&room));
        settle(&mut share, &room).await;
        assert_eq!(share.view(), ShareView::on(1));
    }

    /// A publish that answered before anybody took its answer (here a stop, before the
    /// session woke for it) is taken back too: its track is never left published.
    #[tokio::test]
    async fn a_publish_answered_but_not_taken_is_unpublished_when_it_is_let_go() {
        let world = World::default();
        world.play(&[2]);
        let room = Room::default();
        let mut share: ShareAudio<Room> = ShareAudio::new(source(&world));
        share.request(start("Conch"), &link(&room));
        // The publish task runs and answers; the session does not wake for it.
        let deadline = Instant::now() + Duration::from_secs(10);
        while room.0.lock().unwrap().published == 0 {
            assert!(Instant::now() < deadline, "the publish never ran");
            tokio::task::yield_now().await;
        }
        tokio::time::sleep(Duration::from_millis(20)).await;
        assert_eq!(room.0.lock().unwrap().unpublished, 0);
        share.request(stop(), &link(&room));
        let deadline = Instant::now() + Duration::from_secs(10);
        while room.0.lock().unwrap().unpublished == 0 {
            assert!(
                Instant::now() < deadline,
                "the answered publish was left published"
            );
            tokio::time::sleep(Duration::from_millis(5)).await;
        }
        assert_eq!(share.view(), ShareView::OFF);
        assert_eq!(share.counters().opened.load(Ordering::SeqCst), 0);
    }

    /// A request read while the captures close for a reconnect, once connected again, keeps
    /// the one track: the captures open again on it, and no second track is published.
    #[tokio::test]
    async fn a_request_while_closing_for_a_reconnect_keeps_the_one_track() {
        let world = World::default();
        world.play(&[2]);
        let room = Room::default();
        let mut share: ShareAudio<Room> = ShareAudio::new(source(&world));
        share.request(start("Conch"), &link(&room));
        settle(&mut share, &room).await;
        share.reconnecting();
        assert!(
            share.closing(),
            "the captures are closing for the reconnect"
        );
        // Connected again before they closed, and the owner asks again.
        share.request(start("Conch"), &link(&room));
        settle(&mut share, &room).await;
        assert_eq!(share.view(), ShareView::on(1));
        let book = room.0.lock().unwrap();
        assert_eq!(book.published, 1, "one track, never a second");
        assert_eq!(book.unpublished, 0);
    }

    /// After a reconnect, the captures open again only on a track still allowed and still
    /// published: a grant taken back meanwhile, or a republish that failed, ends the sound.
    #[tokio::test]
    async fn a_reconnect_reopens_nothing_on_a_track_taken_back_or_not_republished() {
        for (revoked, gone) in [(true, false), (false, true)] {
            let world = World::default();
            world.play(&[2]);
            let room = Room::default();
            let mut share: ShareAudio<Room> = ShareAudio::new(source(&world));
            share.request(start("Conch"), &link(&room));
            settle(&mut share, &room).await;
            share.reconnecting();
            let reconnecting = Link {
                connected: false,
                companion: true,
                room: Some(&room),
            };
            settle_on(&mut share, &reconnecting).await;
            {
                let mut book = room.0.lock().unwrap();
                book.revoked = revoked;
                book.gone = gone;
            }
            share.reconnected(&link(&room));
            settle(&mut share, &room).await;
            assert_eq!(
                share.view(),
                ShareView::OFF,
                "revoked {revoked}, gone {gone}"
            );
            assert_eq!(share.counters().open.load(Ordering::SeqCst), 0);
            until_unpublished(&room, 1).await;
        }
    }

    #[tokio::test]
    async fn a_reconnect_closes_the_captures_and_the_same_room_opens_them_again() {
        let world = World::default();
        world.play(&[2]);
        let room = Room::default();
        let mut share: ShareAudio<Room> = ShareAudio::new(source(&world));
        share.request(start("Conch"), &link(&room));
        settle(&mut share, &room).await;
        share.reconnecting();
        let reconnecting = Link {
            connected: false,
            companion: true,
            room: Some(&room),
        };
        settle_on(&mut share, &reconnecting).await;
        assert_eq!(
            share.view(),
            ShareView::unavailable(VoiceControlShareAudioProblem::NotConnected)
        );
        assert_eq!(share.counters().open.load(Ordering::SeqCst), 0);
        share.reconnected(&link(&room));
        settle(&mut share, &room).await;
        assert_eq!(share.view(), ShareView::on(1));
        assert_eq!(room.0.lock().unwrap().published, 1, "the same track");

        // A disconnect: nothing kept for the next connection.
        share.disconnected();
        settle(&mut share, &room).await;
        assert_eq!(share.view(), ShareView::OFF);
        share.connected();
        assert_eq!(share.view(), ShareView::OFF);
        assert_eq!(share.counters().open.load(Ordering::SeqCst), 0);
    }

    #[tokio::test]
    async fn an_unreadable_tree_captures_nothing_and_says_so() {
        let world = World::default();
        world.play(&[2]);
        world.1.store(true, Ordering::SeqCst);
        let room = Room::default();
        let mut share: ShareAudio<Room> = ShareAudio::new(source(&world));
        share.request(start("Conch"), &link(&room));
        settle(&mut share, &room).await;
        assert_eq!(
            share.view(),
            ShareView::unavailable(VoiceControlShareAudioProblem::NoProcessTree)
        );
        assert_eq!(share.counters().opened.load(Ordering::SeqCst), 0);
        share.leave();
        share.until_closed(STOP_LIMIT).await;
    }

    #[test]
    fn a_request_never_shows_its_application_name() {
        let shown = format!("{:?}", start("Secret App"));
        assert!(!shown.contains("Secret"), "{shown}");
        assert!(shown.contains(".."));
    }

    #[test]
    fn the_view_holds_together_by_the_v3_rules() {
        assert_eq!(ShareView::on(3).problem, None);
        assert_eq!(
            ShareView::on(0).problem,
            Some(VoiceControlShareAudioProblem::NoSources)
        );
        assert_eq!(ShareView::on(5000).sources, 1024);
        assert_eq!(
            ShareView::unavailable(VoiceControlShareAudioProblem::NoPipewire).sources,
            0
        );
    }

    /// A stream of the application `name`, run by process `pid`.
    fn named(serial: u64, name: &str, pid: u32) -> StreamFacts {
        StreamFacts {
            serial: Some(serial),
            sec_pid: Some(pid),
            application_process_id: Some(pid),
            application_name: Some(name.to_owned()),
            application_binary: None,
            media_name: None,
        }
    }

    /// The share running everything but the call, and then the SDK reconnecting: the request
    /// is kept for the same room.
    async fn reconnecting_after_system(world: &World, room: &Room) -> ShareAudio<Room> {
        let mut share: ShareAudio<Room> = ShareAudio::new(source(world));
        assert_eq!(share.request(start("Conch"), &link(room)), Answer::Held);
        settle(&mut share, room).await;
        until_view(&mut share, room, ShareView::on(2)).await;
        share.reconnecting();
        let down = Link {
            connected: false,
            companion: true,
            room: Some(room),
        };
        settle_on(&mut share, &down).await;
        assert_eq!(
            share.view(),
            ShareView::unavailable(VoiceControlShareAudioProblem::NotConnected)
        );
        share
    }

    /// A narrower command while the SDK reconnects (#2557 review B1): the request kept for
    /// the room is the new one, target and all, and the capture resumes with it, not with the
    /// whole computer asked for before.
    #[tokio::test]
    async fn a_narrower_command_during_a_reconnect_resumes_with_its_own_target() {
        use crate::share_capture::{SelectionKind, Target};
        let world = World::default();
        {
            let mut state = world.0.lock().unwrap();
            state.0 += 1;
            state.1 = vec![named(2, "Firefox", 9000), named(3, "mpv", 9001)];
        }
        let room = Room::default();
        let mut share = reconnecting_after_system(&world, &room).await;
        let down = Link {
            connected: false,
            companion: true,
            room: Some(&room),
        };
        let narrow = ShareRequest {
            capturing: true,
            scope: Some(VoiceShareAudioScope::Application),
            application_name: Some("Conch".to_owned()),
            target: Some(Target::App("mpv".to_owned())),
        };
        share.request(narrow, &down);
        share.reconnected(&link(&room));
        settle(&mut share, &room).await;
        until_view(&mut share, &room, ShareView::on(1)).await;
        assert_eq!(
            share.selection().map(|s| s.kind),
            Some(SelectionKind::App),
            "the last command asked for one application"
        );
        assert_eq!(share.counters().open.load(Ordering::SeqCst), 1);
    }

    /// The application scope with no target (a v3 or v4 command) while the SDK reconnects
    /// (#2557 review B1): refused as `unsupported_scope`, not kept, and nothing resumes.
    #[tokio::test]
    async fn an_application_scope_with_no_target_during_a_reconnect_is_refused() {
        let world = World::default();
        world.play(&[2, 3]);
        let room = Room::default();
        let mut share = reconnecting_after_system(&world, &room).await;
        let down = Link {
            connected: false,
            companion: true,
            room: Some(&room),
        };
        let mut one = start("Conch");
        one.scope = Some(VoiceShareAudioScope::Application);
        share.request(one, &down);
        share.reconnected(&link(&room));
        settle(&mut share, &room).await;
        assert_eq!(
            share.view(),
            ShareView::unavailable(VoiceControlShareAudioProblem::UnsupportedScope)
        );
        assert_eq!(share.counters().open.load(Ordering::SeqCst), 0);
    }

    /// While the captures close the view still says on, and so the selection stays with it
    /// (#2557 review): a v5 state of that moment can still be written.
    #[tokio::test]
    async fn the_selection_stays_while_the_view_says_on() {
        let world = World::default();
        world.play(&[2, 3]);
        let room = Room::default();
        let mut share: ShareAudio<Room> = ShareAudio::new(source(&world));
        assert_eq!(share.request(start("Conch"), &link(&room)), Answer::Held);
        settle(&mut share, &room).await;
        until_view(&mut share, &room, ShareView::on(2)).await;
        assert!(share.selection().is_some());
        assert_eq!(share.request(stop(), &link(&room)), Answer::Held);
        assert!(share.closing());
        assert_eq!(share.view(), ShareView::on(2));
        assert!(
            share.selection().is_some(),
            "on with sources needs its selection"
        );
        settle(&mut share, &room).await;
        until_view(&mut share, &room, ShareView::OFF).await;
        assert!(share.selection().is_none(), "off says no selection");
    }

    /// Sets the applications playing.
    fn playing(world: &World, streams: Vec<StreamFacts>) {
        let mut state = world.0.lock().unwrap();
        state.0 += 1;
        state.1 = streams;
    }

    /// Wakes the share until `done`, for at most 10 s.
    async fn until(
        share: &mut ShareAudio<Room>,
        room: &Room,
        what: &str,
        done: impl Fn(&ShareAudio<Room>) -> bool,
    ) {
        let deadline = Instant::now() + Duration::from_secs(10);
        while !done(share) {
            let wake = tokio::time::timeout_at(deadline, share.wake())
                .await
                .unwrap_or_else(|_| panic!("never {what}: {:?}", share.view()));
            share.on_wake(wake, &link(room));
        }
    }

    /// A few more looks of the engine, answered.
    async fn a_while(share: &mut ShareAudio<Room>, room: &Room) {
        let deadline = Instant::now() + Duration::from_millis(400);
        while Instant::now() < deadline {
            if let Ok(wake) = tokio::time::timeout(Duration::from_millis(50), share.wake()).await {
                share.on_wake(wake, &link(room));
            }
        }
    }

    fn untitled() -> ShareRequest {
        ShareRequest {
            capturing: true,
            scope: Some(VoiceShareAudioScope::Application),
            application_name: Some("Conch".to_owned()),
            target: Some(crate::share_capture::Target::Nothing),
        }
    }

    fn kept_app(share: &ShareAudio<Room>) -> Option<String> {
        share
            .selection()
            .filter(|s| s.kind == crate::share_capture::SelectionKind::App)
            .and_then(|s| s.app.clone())
    }

    /// The SDK reconnects, and the captures open again.
    async fn reconnect(share: &mut ShareAudio<Room>, room: &Room) {
        share.reconnecting();
        let down = Link {
            connected: false,
            companion: true,
            room: Some(room),
        };
        settle_on(share, &down).await;
        share.reconnected(&link(room));
        settle(share, room).await;
        until(share, room, "on again", |s| {
            s.view().share_audio == VoiceControlShareAudio::On && s.selection().is_some()
        })
        .await;
        a_while(share, room).await;
    }

    /// #2557 review B1 (P1): the lone application taken is the request's, through a
    /// reconnect: another that plays alone meanwhile is not taken when the engine starts
    /// again.
    #[tokio::test]
    async fn the_lone_application_taken_outlives_a_reconnect() {
        let world = World::default();
        playing(&world, vec![named(3, "mpv", 9001)]);
        let room = Room::default();
        let mut share: ShareAudio<Room> = ShareAudio::new(source(&world));
        assert_eq!(share.request(untitled(), &link(&room)), Answer::Held);
        settle(&mut share, &room).await;
        until(&mut share, &room, "mpv taken", |s| {
            s.view() == ShareView::on(1)
        })
        .await;
        playing(&world, vec![named(2, "Firefox", 9000)]);
        until(&mut share, &room, "mpv quiet", |s| {
            s.view() == ShareView::on(0)
        })
        .await;
        a_while(&mut share, &room).await;
        assert_eq!(share.counters().open.load(Ordering::SeqCst), 0);
        reconnect(&mut share, &room).await;
        assert_eq!(kept_app(&share).as_deref(), Some("mpv"));
        assert_eq!(share.view(), ShareView::on(0));
        assert_eq!(share.counters().open.load(Ordering::SeqCst), 0);
        // A new request decides afresh.
        share.request(stop(), &link(&room));
        settle(&mut share, &room).await;
        until(&mut share, &room, "off", |s| s.view() == ShareView::OFF).await;
        share.request(untitled(), &link(&room));
        settle(&mut share, &room).await;
        until(&mut share, &room, "Firefox taken", |s| {
            s.view() == ShareView::on(1)
        })
        .await;
        assert_eq!(kept_app(&share).as_deref(), Some("Firefox"));
    }

    /// #2557 review B1 (P5): a title match is kept through a reconnect too.
    #[tokio::test]
    async fn a_title_match_outlives_a_reconnect() {
        let world = World::default();
        playing(&world, vec![named(7, "VLC", 9007), named(3, "mpv", 9001)]);
        let room = Room::default();
        let mut share: ShareAudio<Room> = ShareAudio::new(source(&world));
        let titled = ShareRequest {
            target: Some(crate::share_capture::Target::Window(
                "general — VLC".to_owned(),
            )),
            ..untitled()
        };
        assert_eq!(share.request(titled, &link(&room)), Answer::Held);
        settle(&mut share, &room).await;
        until(&mut share, &room, "matched", |s| {
            s.view() == ShareView::on(1)
        })
        .await;
        assert_eq!(kept_app(&share).as_deref(), Some("VLC"));
        playing(&world, vec![named(3, "mpv", 9001)]);
        until(&mut share, &room, "quiet", |s| s.view() == ShareView::on(0)).await;
        reconnect(&mut share, &room).await;
        assert_eq!(kept_app(&share).as_deref(), Some("VLC"));
        assert_eq!(share.counters().open.load(Ordering::SeqCst), 0);
    }

    /// #2557 review B2 (P2): two applications at the start ask the person; one stopping
    /// later takes nothing without their act, through a reconnect as well.
    #[tokio::test]
    async fn an_asked_share_takes_nothing_later_by_itself() {
        use crate::share_capture::SelectionKind;
        let world = World::default();
        playing(
            &world,
            vec![named(2, "Firefox", 9000), named(3, "mpv", 9001)],
        );
        let room = Room::default();
        let mut share: ShareAudio<Room> = ShareAudio::new(source(&world));
        assert_eq!(share.request(untitled(), &link(&room)), Answer::Held);
        settle(&mut share, &room).await;
        until(&mut share, &room, "asked", |s| {
            s.selection()
                .is_some_and(|sel| sel.kind == SelectionKind::NoMatch)
        })
        .await;
        playing(&world, vec![named(2, "Firefox", 9000)]);
        until(&mut share, &room, "one listed", |s| {
            s.selection().is_some_and(|sel| sel.apps.len() == 1)
        })
        .await;
        a_while(&mut share, &room).await;
        assert_eq!(share.view(), ShareView::on(0));
        assert_eq!(
            share.selection().map(|s| s.kind),
            Some(SelectionKind::NoMatch)
        );
        assert_eq!(share.counters().open.load(Ordering::SeqCst), 0);
        reconnect(&mut share, &room).await;
        assert_eq!(share.view(), ShareView::on(0));
        assert_eq!(share.counters().open.load(Ordering::SeqCst), 0);
    }

    /// #2557 review P3: with nothing playing at the start, the first application to play
    /// alone is taken (the strip warns it may be), and kept: one that plays after it is not.
    #[tokio::test]
    async fn with_nothing_at_the_start_the_first_alone_is_taken_and_kept() {
        let world = World::default();
        playing(&world, vec![]);
        let room = Room::default();
        let mut share: ShareAudio<Room> = ShareAudio::new(source(&world));
        assert_eq!(share.request(untitled(), &link(&room)), Answer::Held);
        settle(&mut share, &room).await;
        until(&mut share, &room, "none yet", |s| s.selection().is_some()).await;
        playing(&world, vec![named(5, "Signal", 9005)]);
        until(&mut share, &room, "first", |s| s.view() == ShareView::on(1)).await;
        assert_eq!(kept_app(&share).as_deref(), Some("Signal"));
        playing(&world, vec![named(6, "Jellyfin Media Player", 9006)]);
        until(&mut share, &room, "later", |s| {
            s.selection()
                .is_some_and(|sel| sel.apps.first().is_some_and(|a| a.starts_with("Jelly")))
        })
        .await;
        assert_eq!(kept_app(&share).as_deref(), Some("Signal"));
        assert_eq!(share.view(), ShareView::on(0));
    }

    /// #3179: an explicitly chosen application with no stream is `on` with `no_sources` and
    /// keeps its selection. Another application is never a fallback; the chosen one is
    /// captured when it starts playing.
    #[tokio::test]
    async fn a_chosen_application_with_no_stream_waits_without_falling_back() {
        let world = World::default();
        playing(&world, vec![named(2, "Firefox", 9000)]);
        let room = Room::default();
        let mut share: ShareAudio<Room> = ShareAudio::new(source(&world));
        let chosen = ShareRequest {
            target: Some(crate::share_capture::Target::App("mpv".into())),
            ..untitled()
        };
        assert_eq!(share.request(chosen, &link(&room)), Answer::Held);
        settle(&mut share, &room).await;
        until(&mut share, &room, "waiting for mpv", |s| {
            s.view() == ShareView::on(0) && s.selection().is_some()
        })
        .await;
        assert_eq!(
            share.view().problem,
            Some(VoiceControlShareAudioProblem::NoSources)
        );
        assert_eq!(kept_app(&share).as_deref(), Some("mpv"));
        a_while(&mut share, &room).await;
        assert_eq!(share.counters().open.load(Ordering::SeqCst), 0);

        playing(
            &world,
            vec![named(2, "Firefox", 9000), named(3, "mpv", 9001)],
        );
        until(&mut share, &room, "mpv playing", |s| {
            s.view() == ShareView::on(1)
        })
        .await;
        assert_eq!(kept_app(&share).as_deref(), Some("mpv"));
        assert_eq!(share.counters().open.load(Ordering::SeqCst), 1);
        share.leave();
        share.until_closed(STOP_LIMIT).await;
    }
}
