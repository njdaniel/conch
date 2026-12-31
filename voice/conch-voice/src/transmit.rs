//! The transmit task: the one owner of the transmit gate and of the microphone source, and
//! the only place a frame is passed from one to the track.
//!
//! This is the property a user relies on (`docs/design/conch-voice.md` §3): microphone
//! audio leaves the machine only while the gate is open, which in push-to-talk mode is while
//! the talk key is held, and in open mode from an onset of sound until quiet. It is kept by
//! construction:
//!
//! - The microphone source and the gate live in this task and nowhere else. Nothing can
//!   read a captured frame except the loop below.
//! - The loop hands a frame onward with [`MicFeed::send`], which takes a [`GatedFrame`].
//!   That type is made only by [`TransmitGate::pass`], so the call cannot be given a frame
//!   the gate did not let through. It is the only call of `send` in the crate.
//! - The gate has its own limit on a transmission, counted in frames (`max_open_ms`), so
//!   the limit holds even if no timer anywhere fires.
//! - No frame reaches the track after it was muted. The session loop mutes the track as
//!   soon as it decides to, without waiting for this task to take its forced shut, and a
//!   frame the gate had already let through could otherwise follow the mute into the track
//!   (issue #631). The frame's hand-over and the mute both take one [`TrackLock`]: a frame
//!   is handed over before the mute, or not at all.
//! - Nothing that ends a transmission has to wait for the session loop, which can be busy
//!   (issue #3750). A release, a mute, a deafen, a change of talk mode or the server's no is
//!   counted when it arrives (`stops.rs`), and this task looks at the counts before each
//!   frame. While a release waits for the loop, the release tail runs from here; while a stop
//!   at once waits, no frame is offered to the gate. The loop's own command follows and finds
//!   the tail begun or over. This only ever ends a transmission sooner: what opens the gate
//!   is the machine's word alone.
//! - In open mode (`docs/design/tui-voice.md` §20.6) the level detector is given each
//!   captured frame before the gate is, and hands nothing onward: it reports the start of
//!   sound or quiet ([`TxEvent::Sound`]) to the push-to-talk machine. The transmit task
//!   begins the release tail as soon as it detects quiet, and finishes a zero-tail opening
//!   there and then.
//!   An opening asked for once the quiet after its onset has come is refused: the sound it
//!   was for is over.
//!   The attack frames meet a shut gate on the first onset and go nowhere. Open-mic
//!   transmissions ramp in on the first forwarded frame and ramp out on the final tail frame
//!   or at the frame limit. With no tail, the frame that completes the hang ramps out if
//!   one is available. Time counts as well as frames: quiet comes once the hang has passed
//!   with no frame at or above the closing level,
//!   so a source that stops delivering, or trickles, does not hold the gate open;
//!   and a release tail, which the gate counts in frames, is cut once it has run for its
//!   length by the clock, in push-to-talk as well (issue #686): a source that stops
//!   delivering cannot keep a released press in its tail.
//! - Every report of the detector's says how many times the detector had been restarted
//!   when it was made. A report made before the last restart the session asked for is
//!   stale, and the session does not pass it on ([`Transmitter::is_current`]): quiet and an
//!   onset on their way when a reason ends cannot open the gate on that ending.
//! - The microphone can be replaced while the task runs (a switch of device inside a
//!   session, `docs/design/tui-voice.md` §20.5): [`TxCommand::CloseMicrophone`] drops the
//!   old one, which closes its stream, and [`TxCommand::SwitchedMicrophone`] hands over the
//!   new one. What the task says of a microphone ([`TxEvent::Microphone`]) carries how many
//!   times the microphone had been changed, so that a word about one that is gone, still on
//!   its way, is not taken for a word about the one in use
//!   ([`Transmitter::is_current_microphone`]). For a switched microphone the task reports
//!   the first frame or the first loss, including a stream that stays open without frames.
//!
//! - With `audio.echo_cancellation` on (issue #186), each captured frame is first run through
//!   the echo canceller ([`crate::echo`]), in place, before the level detector and the gate
//!   see it. This task owns the canceller: what the speakers played reaches it from the mix
//!   task through a queue that never makes either task wait. The canceller only changes the
//!   frame it is given; it hands nothing onward. So the gate is still the last step between
//!   the microphone and the track, and decides what is sent whether the canceller is there
//!   or not. The canceller's output can hold audio it was given a few frames before, so for
//!   [`crate::echo::HISTORY_FRAMES`] frames after the gate opens from shut (a press, or the
//!   open microphone's onset) silence is offered to the gate in place of what it put out:
//!   nothing captured while the gate was shut reaches the track through the canceller's
//!   memory. With it off there is no canceller.
//!
//! The task is told what to do with [`TxCommand`]s and says what happened with
//! [`TxEvent`]s. Commands are taken before the next frame, so a forced shut is never behind
//! audio.
//!
//! What paces the task is the microphone (`pace.rs`): one with a clock of its own, the
//! sound card's, is forwarded from as its ring fills, and a task that was late forwards
//! every frame that built up meanwhile; one without, a tone or a file, is read every 10 ms.
//! Either way a frame reaches the track only by way of the gate. A press first discards what
//! the microphone captured before it and has not handed over (`discard_waiting`), the part
//! of a frame included, so that neither catching up nor the first frame of a transmission
//! sends audio captured while the gate was shut.

use std::future::Future;
use std::pin::pin;
use std::sync::atomic::{AtomicU8, AtomicU64, Ordering};
use std::sync::{Arc, Mutex, PoisonError};
use std::task::Poll;
use std::time::Duration;

use conch_voice_api::VOICE_CONTROL_CAPTURE_STOP_MS;
use conch_voice_audio::{
    AudioError, FRAME_LEN, FRAME_MS, ForceShut, Frame, GateConfig, GateShut, GateStatus, Gated,
    LevelChange, LevelConfig, LevelDetector, MicRead, MicSource, OpenOutcome, Pacing, SILENCE,
    ShutReason as GateShutReason, TransmitGate,
};
use conch_voice_control::{
    DEFAULT_OPEN_HANG_MS, DEFAULT_OPEN_THRESHOLD_DB, GateCommand, ShutReason, TalkMode,
};
use tokio::sync::mpsc;
use tokio::time::Instant;

use crate::echo::EchoCanceller;
use crate::pace::Pace;
use crate::sdk::{LeaveFeed, MicFeed};
use crate::stops::{Stop, Stops};

/// A microphone source that can be moved into the task.
pub type BoxedMic = Box<dyn MicSource + Send>;

/// Something for the transmit task to do.
pub enum TxCommand<F> {
    /// A command for the gate, from the push-to-talk machine.
    Gate(GateCommand),
    /// In place of [`GateCommand::Open`], for a press whose release was already waiting when
    /// the session loop got to it: whatever could be sent now was captured after the release.
    /// The gate stays shut and is said to have shut ([`TxEvent::GateShut`]), as when it
    /// refuses to open.
    OpenedTooLate,
    /// The microphone, opened because a session allowed publishing, or in place of one that
    /// was closed. It is read from now until it is closed or the task ends, and taken to have
    /// audio until it says otherwise.
    Microphone(BoxedMic),
    /// A microphone opened in place of one that was closed, by a switch of device. As
    /// `Microphone`, but its first frame or loss is reported ([`TxEvent::Microphone`]).
    /// The session counts it as a microphone only once it has given a frame.
    SwitchedMicrophone(BoxedMic),
    /// The microphone is dropped, which closes its stream: the session is over, or another
    /// microphone is to be used. Nothing is captured after this until the next `Microphone`.
    CloseMicrophone,
    /// The audio source of a newly published track: gated frames go here from now on.
    Attach(F),
    /// The track is gone: frames go nowhere until the next `Attach`.
    Detach,
}

/// Something the transmit task reports.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum TxEvent {
    /// The gate went from open to shut: a transmission has ended. Also sent when the gate
    /// refused to open, so that whoever asked does not believe it open.
    GateShut {
        /// The gate shut itself because it had forwarded as much audio as one transmission
        /// may hold: its own cap, which needs no timer.
        limit_reached: bool,
    },
    /// The microphone stopped delivering or delivered again. For a switch, the first
    /// frame or loss is reported either way. Only applies to the microphone in use
    /// ([`Transmitter::is_current_microphone`]).
    Microphone {
        /// Whether it has audio to give.
        present: bool,
        /// How many times the microphone had been changed when this was said.
        changes: u64,
    },
    /// A missing microphone has started streaming but has yet to deliver a frame.
    MicrophoneWaitingForFrames {
        /// How many times the microphone had been changed when this was said.
        changes: u64,
    },
    /// The microphone has delivered enough steady frames to reset the retry waits.
    MicrophoneSteady {
        /// How many times the microphone had been changed when this was said.
        changes: u64,
    },
    /// The microphone was dropped after [`TxCommand::CloseMicrophone`]: its stream has
    /// closed, rather than the close merely having been queued.
    MicrophoneClosed {
        /// How many times the microphone had been changed when the close completed.
        changes: u64,
    },
    /// In open mode, the level detector's word, for the push-to-talk machine as
    /// `PttInput::Sound`, if it is current ([`Transmitter::is_current`]).
    Sound {
        /// Sound started (`true`, an onset) or quiet started (`false`).
        sounding: bool,
        /// How many times the detector had been restarted when it said this.
        restarts: u64,
    },
}

/// The handle on a running transmit task.
pub struct Transmitter<F> {
    /// Commands for the task. They are taken in order. The session sends through
    /// [`Transmitter::send`], which keeps count of the commands that restart the level
    /// detector; a command sent here directly is not counted.
    pub commands: mpsc::UnboundedSender<TxCommand<F>>,
    /// What the task reports.
    pub events: mpsc::UnboundedReceiver<TxEvent>,
    /// Frames handed to a track since the task started.
    pub frames_sent: Arc<AtomicU64>,
    /// Closed before the track is muted, and reopened after it is unmuted.
    pub track_lock: TrackLock,
    /// What ends a transmission and waits for the session loop: the task heeds it before each
    /// frame.
    pub stops: Stops,
    /// Commands sent through [`Transmitter::send`] that restart the level detector.
    restarts_sent: u64,
    /// Commands sent through [`Transmitter::send`] that change the microphone.
    mic_changes_sent: u64,
}

impl<F> Transmitter<F> {
    /// Sends `command` to the task, counting it if it restarts the level detector.
    pub fn send(&mut self, command: TxCommand<F>) {
        if restarts_detector(&command) {
            self.restarts_sent += 1;
        }
        if changes_microphone(&command) {
            self.mic_changes_sent += 1;
        }
        // If the task is gone the session is ending; there is nothing to tell.
        let _ = self.commands.send(command);
    }

    /// Whether a report of the level detector's, made after `restarts` restarts, is
    /// current: made after the task took the last command sent that restarts it.
    ///
    /// Commands reach the task in order, and reports come back in order, but a report can
    /// be on its way when a command that restarts the detector is sent: one made before a
    /// reason ended, say. Quiet and an onset both on their way would otherwise be a fresh
    /// onset to the push-to-talk machine, and open the gate on the reason's ending itself
    /// (`docs/design/tui-voice.md` §20.6). A report made before the restart is stale, and
    /// is not passed on.
    #[must_use]
    pub fn is_current(&self, restarts: u64) -> bool {
        restarts == self.restarts_sent
    }

    /// Whether a word about the microphone, made after `changes` changes of it, is about
    /// the microphone in use: made after the task took the last command sent that closes
    /// or replaces it. One made before is about a microphone that is gone. Passed on, a
    /// word that the old one had audio again would clear "no microphone" after a switch
    /// to one that could not be opened, and one that the old one had none would block the
    /// new one until it went away and came back.
    #[must_use]
    pub fn is_current_microphone(&self, changes: u64) -> bool {
        changes == self.mic_changes_sent
    }
}

/// What puts every frame handed to the track before the mute that follows it.
///
/// The session loop mutes the track the moment a forced shut is decided, and this task
/// takes that shut only between two frames: a frame the gate let through just before it
/// would otherwise reach the track after the mute. So the hand-over of a frame (the call of
/// [`MicFeed::send`] and the first poll of what it returns, by the end of which the frame
/// is in the track) is made under this lock, and only while it is open; the session loop
/// closes it before it mutes the track. A frame is then handed over before the mute, or not
/// at all. One that is not was let through by the gate while it was open, and the track it
/// would have reached is muted: it goes nowhere.
///
/// It starts closed, as a track is muted straight after it is published.
#[derive(Clone)]
pub struct TrackLock(Arc<TrackLockInner>);

struct TrackLockInner {
    enqueue: Mutex<()>,
    state: AtomicU8,
    on_close: Mutex<Option<LeaveFeed>>,
}

// A close request and admission to the SDK's enqueue poll contend on one atomic.
// With both bits set, admission is closed and the last enqueue poll is still running.
const OPEN: u8 = 0;
const ENQUEUE_IN_PROGRESS: u8 = 1;
const CLOSE_REQUESTED: u8 = 2;

struct Enqueue<'a>(&'a AtomicU8);

impl Drop for Enqueue<'_> {
    fn drop(&mut self) {
        self.0.fetch_and(!ENQUEUE_IN_PROGRESS, Ordering::SeqCst);
    }
}

impl Default for TrackLock {
    fn default() -> Self {
        Self::new()
    }
}

impl TrackLock {
    pub fn new() -> Self {
        Self(Arc::new(TrackLockInner {
            enqueue: Mutex::new(()),
            state: AtomicU8::new(CLOSE_REQUESTED),
            on_close: Mutex::new(None),
        }))
    }

    /// No new frame is admitted from now on. If one is being handed over, the admission gate
    /// closes without waiting for the SDK's first poll, and its buffered source is flushed.
    /// Call it before muting the track.
    pub fn close(&self) {
        self.close_handoff();
        let flush = self
            .0
            .on_close
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .clone();
        if let Some(flush) = flush {
            flush();
        }
    }

    fn close_handoff(&self) {
        self.0.state.fetch_or(CLOSE_REQUESTED, Ordering::SeqCst);
    }

    /// Shuts the gate for the end of the session, when there will be no subsequent
    /// press. The SDK flush may wait on an in-flight capture, so it runs off-thread.
    pub(crate) fn close_for_leave(&self) {
        self.close_handoff();
        let flush = self
            .0
            .on_close
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .take();
        if let Some(flush) = flush {
            let limit = Duration::from_millis(VOICE_CONTROL_CAPTURE_STOP_MS);
            let deadline = Instant::now() + limit;
            let lock = self.clone();
            let flushed = tokio::task::spawn_blocking(move || {
                // Admission is already shut. Wait for the last enqueue poll off-thread so
                // the flush cannot overtake it, even if the SDK is slow to take the frame.
                drop(
                    lock.0
                        .enqueue
                        .lock()
                        .unwrap_or_else(PoisonError::into_inner),
                );
                flush();
            });
            tokio::spawn(async move {
                match tokio::time::timeout_at(deadline, flushed).await {
                    Ok(Ok(())) => {}
                    Ok(Err(_)) => log::warn!("the audio source's Leave flush was interrupted"),
                    Err(_) => log::warn!(
                        "the audio source's Leave flush took longer than {} ms",
                        limit.as_millis()
                    ),
                }
            });
        }
    }

    /// Registers the source buffer to flush whenever this gate closes.
    pub fn on_close(&self, flush: LeaveFeed) {
        *self
            .0
            .on_close
            .lock()
            .unwrap_or_else(PoisonError::into_inner) = Some(flush);
    }

    /// Frames may be handed over again. Call it after unmuting the track, and before the
    /// gate is told to open. The session loop calls it when carrying out an open command.
    /// It is also public for tests that drive a transmitter with no session.
    pub fn reopen(&self) {
        let _enqueue = self
            .0
            .enqueue
            .lock()
            .unwrap_or_else(PoisonError::into_inner);
        self.0.state.store(OPEN, Ordering::SeqCst);
    }

    /// The closed flag a feed checks again after a stalled SDK call.
    /// Whether Leave or a mute has closed the handoff gate.
    /// Closure is complete once admission is shut and no SDK enqueue poll is running.
    #[must_use]
    pub fn is_closed(&self) -> bool {
        self.0.state.load(Ordering::SeqCst) == CLOSE_REQUESTED
    }

    /// Hands a frame over, if the lock is open: `send` is called, and what it returns polled
    /// once, under the lock, and the rest of it is waited for after. Says whether the frame
    /// was handed over.
    pub async fn hand_over<S: Future<Output = ()>>(&self, send: impl FnOnce() -> S) -> bool {
        if self.0.state.load(Ordering::SeqCst) & CLOSE_REQUESTED != 0 {
            return false;
        }
        let mut send = Some(send);
        let mut sending = pin!(None::<S>);
        let first = std::future::poll_fn(|cx| {
            let _enqueue = self
                .0
                .enqueue
                .lock()
                .unwrap_or_else(PoisonError::into_inner);
            if self
                .0
                .state
                .compare_exchange(
                    OPEN,
                    ENQUEUE_IN_PROGRESS,
                    Ordering::SeqCst,
                    Ordering::SeqCst,
                )
                .is_err()
            {
                return Poll::Ready(None);
            }
            let _in_progress = Enqueue(&self.0.state);
            if let Some(send) = send.take() {
                sending.set(Some(send()));
            }
            // The guard is held for this poll and dropped before anything waits.
            Poll::Ready(sending.as_mut().as_pin_mut().map(|future| future.poll(cx)))
        })
        .await;
        match (first, sending.as_pin_mut()) {
            (Some(Poll::Pending), Some(rest)) => {
                rest.await;
                true
            }
            (first, _) => first.is_some(),
        }
    }
}

/// What the transmit task reads the time from for gaps in capture, the open-mode hang,
/// and the cut of a release tail that no frames come to end. Each reading is the time
/// since some fixed moment, and never goes back.
///
/// Outside tests it is tokio's clock ([`TxClock::real`], the default). A test whose
/// microphone is scripted frame by frame can give the task a clock that counts that
/// microphone's frames instead, 10 ms each ([`TxClock::from_fn`]): then the clock and the
/// frames agree, however late a loaded machine runs the task, and where a transmission ends
/// is decided by the script alone. Nothing about the gate depends on which clock it is: a
/// frame still reaches the track only through [`TransmitGate::pass`].
#[derive(Clone)]
pub struct TxClock(Arc<dyn Fn() -> Duration + Send + Sync>);

impl TxClock {
    /// Tokio's clock, counted from now.
    #[must_use]
    pub fn real() -> Self {
        let origin = Instant::now();
        Self(Arc::new(move || origin.elapsed()))
    }

    /// A clock that reads `now`, which must never go back.
    #[must_use]
    pub fn from_fn(now: impl Fn() -> Duration + Send + Sync + 'static) -> Self {
        Self(Arc::new(now))
    }

    /// The time now, by this clock.
    fn now(&self) -> Duration {
        (self.0)()
    }
}

impl Default for TxClock {
    fn default() -> Self {
        Self::real()
    }
}

impl std::fmt::Debug for TxClock {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("TxClock")
    }
}

/// The gate's settings for a release tail and a transmit limit. The limit becomes the
/// gate's own cap in frames (`max_open_ms`), which needs no timer to hold.
#[must_use]
pub fn gate_config(release_tail_ms: u32, max_transmit: Duration) -> GateConfig {
    let max_open_ms = u32::try_from(max_transmit.as_millis()).unwrap_or(u32::MAX);
    GateConfig {
        release_tail_ms,
        max_open_ms: Some(max_open_ms),
    }
}

/// The gate's cap for one push-to-talk press, in the same unit as [`gate_config`]'s: the
/// shorter of the press limit and the transmit limit (a press limit is never above it).
#[must_use]
pub fn press_cap_ms(max_transmit: Duration, push_to_talk_max: Duration) -> u32 {
    let shorter = max_transmit.min(push_to_talk_max);
    u32::try_from(shorter.as_millis()).unwrap_or(u32::MAX)
}

/// The gate's name for one of the push-to-talk machine's reasons.
fn force(reason: ShutReason) -> ForceShut {
    match reason {
        ShutReason::NotConnected => ForceShut::NotConnected,
        ShutReason::NoPublishGrant => ForceShut::NoPublishGrant,
        ShutReason::NoMicrophone => ForceShut::NoMicrophone,
        ShutReason::Deafened => ForceShut::Deafened,
        ShutReason::Muted => ForceShut::Muted,
        ShutReason::KeyDeviceLost => ForceShut::KeyDeviceLost,
        ShutReason::MaxTransmit => ForceShut::MaxPressLength,
    }
}

/// The level detector's settings: `open_threshold_db` and `open_hang_ms`.
#[must_use]
pub fn level_config(open_threshold_db: i32, open_hang_ms: u32) -> LevelConfig {
    LevelConfig {
        threshold_db: open_threshold_db,
        hang_ms: open_hang_ms,
    }
}

/// Starts the transmit task with a shut gate, no microphone and no track, in push-to-talk
/// mode, with the configuration's default level and hang for open mode.
///
/// # Errors
///
/// [`AudioError::InvalidSetting`] if the gate refuses `config`.
pub fn spawn<F: MicFeed>(config: GateConfig) -> Result<Transmitter<F>, AudioError> {
    spawn_with_level(
        config,
        level_config(DEFAULT_OPEN_THRESHOLD_DB, DEFAULT_OPEN_HANG_MS),
        TxClock::real(),
    )
}

/// As [`spawn`], with this level and hang for open mode, and what is measured by the clock
/// read from `clock`. The task starts in push-to-talk mode, and runs the level detector only
/// once the push-to-talk machine has said open mode ([`GateCommand::TalkMode`]).
///
/// # Errors
///
/// [`AudioError::InvalidSetting`] if the gate refuses `config` or the detector `level`.
pub fn spawn_with_level<F: MicFeed>(
    config: GateConfig,
    level: LevelConfig,
    clock: TxClock,
) -> Result<Transmitter<F>, AudioError> {
    spawn_with_press_cap(config, config.max_open_ms, level, clock, None)
}

/// As [`spawn_with_level`], with a cap for a push-to-talk press of its own (`press_max_ms`,
/// see [`press_cap_ms`]) while `config.max_open_ms` caps each opening in open mode. Both are
/// the gate's own counts of frames, so neither depends on any timer (issue #1453). The task
/// starts in push-to-talk mode, so the press cap is in force first. With `echo`, each
/// captured frame goes through the echo canceller before the detector and the gate see it,
/// and what it puts out just after each opening is hidden (see the module doc); with `None`
/// (`audio.echo_cancellation` off) frames are not touched.
///
/// # Errors
///
/// [`AudioError::InvalidSetting`] if the gate refuses `config` or `press_max_ms`, or the
/// detector `level`.
pub fn spawn_with_press_cap<F: MicFeed>(
    config: GateConfig,
    press_max_ms: Option<u32>,
    level: LevelConfig,
    clock: TxClock,
    echo: Option<EchoCanceller>,
) -> Result<Transmitter<F>, AudioError> {
    let mut gate = TransmitGate::new(config)?;
    gate.set_max_open_ms(press_max_ms)?;
    let tail = Duration::from_millis(u64::from(config.release_tail_ms));
    let listen = Listen::new(level, tail, clock)?;
    let (commands, command_rx) = mpsc::unbounded_channel();
    let (event_tx, events) = mpsc::unbounded_channel();
    let frames_sent = Arc::new(AtomicU64::new(0));
    let track_lock = TrackLock::new();
    let stops = Stops::default();
    let task = Task {
        gate,
        open_max_ms: config.max_open_ms,
        press_max_ms,
        mic: None,
        mic_present: Some(false),
        mic_gap: None,
        mic_steady: None,
        pace: Pace::new(Pacing::Timer),
        feed: None,
        commands: command_rx,
        events: event_tx,
        frames_sent: Arc::clone(&frames_sent),
        track_lock: track_lock.clone(),
        stops: stops.clone(),
        listen,
        mic_changes: 0,
        echo,
    };
    tokio::spawn(task.run());
    Ok(Transmitter {
        commands,
        events,
        frames_sent,
        track_lock,
        stops,
        restarts_sent: 0,
        mic_changes_sent: 0,
    })
}

struct Task<F> {
    gate: TransmitGate,
    /// The gate's cap on one opening in open mode, and on one press in push-to-talk mode. Both
    /// were accepted by the gate when the task was made.
    open_max_ms: Option<u32>,
    press_max_ms: Option<u32>,
    mic: Option<BoxedMic>,
    /// The last presence reported, or `None` while waiting for the first frame or loss.
    mic_present: Option<bool>,
    /// The last `NotYet` read and the gap accumulated across consecutive empty reads.
    mic_gap: Option<(Duration, Duration)>,
    /// The last frame's time and the count of steady frames through it.
    mic_steady: Option<(Duration, u32)>,
    /// What wakes the task to read the microphone: the microphone's ring, or a timer for
    /// one that has no clock.
    pace: Pace,
    feed: Option<F>,
    commands: mpsc::UnboundedReceiver<TxCommand<F>>,
    events: mpsc::UnboundedSender<TxEvent>,
    frames_sent: Arc<AtomicU64>,
    track_lock: TrackLock,
    /// What ends a transmission and has not reached this task as a command yet.
    stops: Stops,
    /// The talk mode, and in open mode the level detector.
    listen: Listen,
    /// How many commands that change the microphone have been taken ([`changes_microphone`]).
    mic_changes: u64,
    /// The echo canceller, with `audio.echo_cancellation` on, owned by this task: it changes
    /// each captured frame in place before the detector and the gate see it, and hands
    /// nothing onward.
    echo: Option<EchoCanceller>,
}

/// The open microphone's part of the task: which talk mode is in force, and the level
/// detector that runs in open mode only. It sees captured frames and keeps none of them.
struct Listen {
    mode: TalkMode,
    detector: LevelDetector,
    /// How many times the detector has been put back in its sounding state
    /// ([`restarts_detector`]). Every report carries it, so that one made before the latest
    /// restart is known for stale ([`Transmitter::is_current`]).
    restarts: u64,
    /// What the times below and the capture gap are read from.
    clock: TxClock,
    /// Where a stretch with no frame is measured from: the last frame the detector was
    /// given, or the moment it was last put back in its sounding state, whichever is later.
    since: Duration,
    /// Where the time with no sound is measured from: the last frame reaching the active threshold,
    /// or the moment the detector was last put back in its sounding state.
    sound_at: Duration,
    /// The release tail, as time: it ends by the clock as well as by frames,
    /// since a source that delivers slowly, or not at all, would otherwise make it last.
    tail: Duration,
    /// When the gate was last told to shut after its tail.
    tail_from: Option<Duration>,
    /// Frames offered to the open gate in the current open-mic transmission.
    open_frames: u32,
}

impl Listen {
    fn new(level: LevelConfig, tail: Duration, clock: TxClock) -> Result<Self, AudioError> {
        let now = clock.now();
        Ok(Self {
            mode: TalkMode::PushToTalk,
            detector: LevelDetector::new(level)?,
            restarts: 0,
            clock,
            since: now,
            sound_at: now,
            tail,
            tail_from: None,
            open_frames: 0,
        })
    }

    /// The time since `then`, a reading of this clock.
    fn elapsed_since(&self, then: Duration) -> Duration {
        self.clock.now().saturating_sub(then)
    }

    fn is_open(&self) -> bool {
        self.mode == TalkMode::Open
    }

    /// The detector starts sounding again, with no quiet counted: a fresh onset, after
    /// quiet observed from now, is what opens the gate next. Counted in either mode, as
    /// the session counts the commands that do it.
    fn start_sounding(&mut self) {
        self.detector.start_sounding();
        self.restarts += 1;
        let now = self.clock.now();
        self.since = now;
        self.sound_at = now;
    }

    /// A report of the detector's: sound started (`true`) or quiet started.
    fn report(&self, change: LevelChange) -> TxEvent {
        TxEvent::Sound {
            sounding: change == LevelChange::SoundStarted,
            restarts: self.restarts,
        }
    }

    /// Whether it is quiet by the detector's last word, in open mode.
    fn is_quiet(&self) -> bool {
        self.is_open() && !self.detector.is_sounding()
    }

    /// A captured frame, before the gate: what the detector says of it, in open mode.
    fn frame(&mut self, frame: &Frame) -> Option<TxEvent> {
        if !self.is_open() {
            return None;
        }
        let now = self.clock.now();
        let gap = now.saturating_sub(self.since);
        self.since = now;
        let change = self.detector.frame_after(frame, gap);
        if self.detector.last_frame_loud() {
            self.sound_at = now;
        }
        // Quiet frames that trickle in can each be too late to count, and still too early
        // for the stretch with none to reach the hang: the time since the last sound ends it.
        let change = change.or_else(|| self.detector.silent_for(self.elapsed_since(self.sound_at)));
        change.map(|change| self.report(change))
    }

    /// The task looked and there was no frame: what the detector says of the time, in open
    /// mode.
    fn no_frame(&mut self) -> Option<TxEvent> {
        if !self.is_open() {
            return None;
        }
        let (no_frame, no_sound) = (
            self.elapsed_since(self.since),
            self.elapsed_since(self.sound_at),
        );
        let change = self
            .detector
            .no_frame_for(no_frame)
            .or_else(|| self.detector.silent_for(no_sound));
        change.map(|change| self.report(change))
    }

    /// The gate was told to shut after its tail.
    fn tail_began(&mut self) {
        self.tail_from.get_or_insert_with(|| self.clock.now());
    }

    /// Quiet ends the opening immediately when the configured tail holds no whole frame.
    fn quiet_without_tail(&self, event: TxEvent, status: GateStatus) -> bool {
        is_quiet(event)
            && status == GateStatus::Open
            && self.tail < Duration::from_millis(u64::from(FRAME_MS))
    }

    /// Whether the release tail has run for as long as it lasts, by the clock, plus
    /// [`TAIL_SLACK`]: a microphone that delivers on time but a quantum at a time has sent
    /// the whole tail by then, so only one that has stopped delivering is cut.
    fn tail_over(&self) -> bool {
        self.tail_from
            .is_some_and(|from| self.elapsed_since(from) >= self.tail + TAIL_SLACK)
    }
}

/// Whether this is the level detector's word that quiet has started.
fn is_quiet(event: TxEvent) -> bool {
    matches!(
        event,
        TxEvent::Sound {
            sounding: false,
            ..
        }
    )
}

/// How long past its length the release tail may run, by the clock, before a microphone
/// that delivers nothing is taken to have stalled and the gate is cut. PipeWire hands the
/// microphone over a quantum at a time (21 ms by default, 43 ms for a graph of 2048
/// samples), so a tail's last frames can arrive that long after the tail's length has
/// passed; cutting at the length itself would drop them on an ordinary release (#686's
/// review). The cut only ever ends a transmission sooner than the frame count would.
const TAIL_SLACK: Duration = Duration::from_millis(50);

/// Private PipeWire tests got their first frame after 13 to 19 ms. The WASAPI
/// opener waits up to 250 ms for its worker's first answer. Give a streaming device
/// 5 s of empty reads to allow for slower devices and delayed callbacks.
const MIC_NO_FRAME_LIMIT: Duration = Duration::from_secs(5);

/// Cap what one empty read adds so a process pause cannot look like a capture stall.
const MIC_NO_FRAME_STEP: Duration = Duration::from_millis(100);

/// Three seconds of captured audio keeps short bursts from resetting the retry waits.
const MIC_STEADY_FRAMES: u32 = 3_000 / FRAME_MS;

/// Allow for normal gaps between audio callbacks while counting steady frames.
const MIC_STEADY_GAP: Duration = Duration::from_millis(100);

/// A 5 ms linear ramp within a 10 ms frame. It reaches zero at the transmission's edge.
const FADE_SAMPLES: usize = FRAME_LEN / 2;

fn fade<'a>(samples: impl Iterator<Item = &'a mut f32>) {
    for (index, sample) in samples.take(FADE_SAMPLES).enumerate() {
        let gain = index as f32 / (FADE_SAMPLES - 1) as f32;
        *sample *= gain;
    }
}

/// Whether the transmit task puts the level detector back in its sounding state on this
/// command: when a reason ends (but the transmit limit, which in open mode ends with quiet),
/// when the talk mode changes, and when a new microphone is opened. The task and
/// [`Transmitter::send`] both ask this one function, so their counts cannot drift apart.
fn restarts_detector<F>(command: &TxCommand<F>) -> bool {
    match command {
        TxCommand::Gate(GateCommand::Clear(reason)) => *reason != ShutReason::MaxTransmit,
        TxCommand::Gate(GateCommand::TalkMode(_))
        | TxCommand::Microphone(_)
        | TxCommand::SwitchedMicrophone(_) => true,
        TxCommand::Gate(_)
        | TxCommand::OpenedTooLate
        | TxCommand::CloseMicrophone
        | TxCommand::Attach(_)
        | TxCommand::Detach => false,
    }
}

/// Whether this command closes or replaces the microphone. The task and
/// [`Transmitter::send`] both ask this one function, so their counts cannot drift apart.
fn changes_microphone<F>(command: &TxCommand<F>) -> bool {
    matches!(
        command,
        TxCommand::Microphone(_) | TxCommand::SwitchedMicrophone(_) | TxCommand::CloseMicrophone
    )
}

impl<F: MicFeed> Task<F> {
    async fn run(mut self) {
        // What wakes this loop is the microphone's pace (`pace.rs`): a source with a clock of
        // its own, the sound card's, is looked at often and a frame is forwarded whenever
        // its ring holds one, however many have built up; one without (a tone, a file) is
        // read once every 10 ms.
        let mut captured = SILENCE;
        loop {
            tokio::select! {
                // Commands first: a shut that is waiting is acted on before another frame.
                biased;
                command = self.commands.recv() => match command {
                    Some(command) => self.obey(command),
                    // Whoever held the commands is gone, and with it every reason to send.
                    None => return,
                },
                () = self.pace.wait() => {
                    let found = self.frame(&mut captured).await;
                    self.pace.found(found);
                }
            }
        }
    }

    /// Throws away what the microphone has captured and not yet handed over, while the gate
    /// is shut: whole frames a stalled task let build up, and the part of a frame that is
    /// always waiting. A press must not send what was captured before it, and the gate
    /// judges a frame when it is passed, not when it was captured. Nothing here reaches the
    /// track; the samples go nowhere.
    fn discard_waiting(&mut self) {
        if !matches!(self.gate.status(), GateStatus::Shut(_)) {
            return;
        }
        if let Some(mic) = self.mic.as_mut() {
            mic.forget_waiting();
        }
    }

    fn obey(&mut self, command: TxCommand<F>) {
        // Asked before the command is taken apart: the same question the session's count
        // asks of what it sends.
        let restart = restarts_detector(&command);
        if changes_microphone(&command) {
            self.mic_changes += 1;
            self.mic_gap = None;
            self.mic_steady = None;
        }
        match command {
            TxCommand::OpenedTooLate => self.refuse_open(),
            // The same for the open microphone: the onset this opening is for is over, and
            // its quiet is on its way to the session loop.
            TxCommand::Gate(GateCommand::Open) if self.listen.is_quiet() => self.refuse_open(),
            TxCommand::Gate(GateCommand::Open) => {
                let was_shut = matches!(self.gate.status(), GateStatus::Shut(_));
                self.discard_waiting();
                match self.gate.open() {
                    OpenOutcome::Opened => {
                        log::debug!("audio timing gate {} open", crate::logger::audio_debug_ms());
                        // What the canceller puts out next can still hold audio captured
                        // while the gate was shut: it is hidden ([`EchoCanceller::gate_opened`]).
                        // An opening during the release tail follows audio that was sent.
                        if let (true, Some(echo)) = (was_shut, self.echo.as_mut()) {
                            echo.gate_opened();
                        }
                        self.listen.open_frames = 0;
                        self.listen.tail_from = None;
                    }
                    OpenOutcome::AlreadyOpen => self.listen.tail_from = None,
                    OpenOutcome::Refused(_) => self.refuse_open(),
                }
            }
            TxCommand::Gate(GateCommand::Shut) => self.release(),
            TxCommand::Gate(GateCommand::ForceShut(reason)) => {
                if let Some(shut) = self.gate.force_shut(force(reason)) {
                    self.shut(shut);
                }
            }
            // Once a reason ends, quiet and a fresh onset are needed, observed from now:
            // unmuting during speech does not send the rest of it (the restart below).
            TxCommand::Gate(GateCommand::Clear(reason)) => self.gate.clear_force(force(reason)),
            TxCommand::Gate(GateCommand::TalkMode(mode)) => {
                // The person changed what transmission means: what was being sent ends now,
                // with no release tail, as for a reason.
                if let Some(shut) = self.gate.cut() {
                    self.shut(shut);
                }
                self.listen.mode = mode;
                let cap = if mode == TalkMode::Open {
                    self.open_max_ms
                } else {
                    self.press_max_ms
                };
                // Accepted at spawn; were it ever refused the cap stays as it was.
                let _kept = self.gate.set_max_open_ms(cap);
            }
            // A microphone just opened is heard from quiet (the restart below): however loud
            // it begins, it is no onset.
            TxCommand::Microphone(mic) => {
                self.pace = Pace::new(mic.pacing());
                self.mic = Some(mic);
                self.mic_present = Some(true);
            }
            TxCommand::SwitchedMicrophone(mic) => {
                self.pace = Pace::new(mic.pacing());
                self.mic = Some(mic);
                self.mic_present = None;
            }
            TxCommand::CloseMicrophone => {
                self.pace = Pace::new(Pacing::Timer);
                self.mic = None;
                self.mic_present = Some(false);
                self.report(TxEvent::MicrophoneClosed {
                    changes: self.mic_changes,
                });
            }
            TxCommand::Attach(feed) => self.feed = Some(feed),
            TxCommand::Detach => self.feed = None,
        }
        if restart {
            self.listen.start_sounding();
        }
    }

    /// The machine believes the gate open and it is not. Saying that it shut ends the
    /// machine's transmission, so the two agree again.
    fn refuse_open(&self) {
        self.report(TxEvent::GateShut {
            limit_reached: false,
        });
    }

    /// The gate shuts after its release tail, counted from now. Nothing changes if the tail
    /// is running already or the gate is shut.
    fn release(&mut self) {
        let was_open = self.gate.status() == GateStatus::Open;
        if let Some(shut) = self.gate.shut() {
            self.shut(shut);
        } else if was_open {
            self.listen.tail_began();
        }
    }

    /// Reads one captured frame, offers it to the gate, and sends it if the gate lets it
    /// through. Says whether there was a frame, so that a ring that may hold more is read
    /// again at once.
    async fn frame(&mut self, captured: &mut conch_voice_audio::Frame) -> bool {
        // A release that the session loop has not come to yet.
        if self.stops.waits(Stop::Release) {
            self.release();
        }
        let Some(mic) = self.mic.as_mut() else {
            return false;
        };
        let present = match mic.read(captured) {
            MicRead::NotYet => {
                if self.mic_gap.is_none() && self.mic_present == Some(false) {
                    // Streaming after a loss starts a fresh first-frame window.
                    self.mic_present = None;
                    self.report(TxEvent::MicrophoneWaitingForFrames {
                        changes: self.mic_changes,
                    });
                }
                let now = self.listen.clock.now();
                let (last_read, gap) = self.mic_gap.get_or_insert((now, Duration::ZERO));
                *gap += now.saturating_sub(*last_read).min(MIC_NO_FRAME_STEP);
                *last_read = now;
                if *gap < MIC_NO_FRAME_LIMIT {
                    self.no_frame();
                    return false;
                }
                false
            }
            MicRead::Ready => {
                self.mic_gap = None;
                true
            }
            MicRead::NoMicrophone => {
                self.mic_gap = None;
                self.mic_steady = None;
                false
            }
        };
        if self.mic_present != Some(present) {
            self.mic_present = Some(present);
            self.report(TxEvent::Microphone {
                present,
                changes: self.mic_changes,
            });
        }
        if !present {
            self.no_frame();
            return false;
        }
        self.note_mic_frame();
        // With echo cancellation on, what the speakers played is taken out of the frame
        // first, in place, so that neither the detector nor the gate judges the echo. The
        // frame still goes onward only through the gate below.
        if let Some(echo) = self.echo.as_mut() {
            echo.capture(captured);
        }
        // Open mode: the detector judges the frame before the gate does, and hands it
        // nowhere. Its word goes to the machine; the frame itself goes to the gate below,
        // which is shut for an onset frame.
        let status = self.gate.status();
        let frame_at = log::log_enabled!(log::Level::Debug).then(crate::logger::audio_debug_ms);
        let sound = self.listen.frame(captured);
        let quiet_without_tail =
            sound.is_some_and(|said| self.listen.quiet_without_tail(said, status));
        if let Some(said) = sound.filter(|_| !quiet_without_tail) {
            self.report(said);
        }
        // Just after an opening, the canceller's output can hold audio from before it:
        // silence goes to the gate in its place. The detector has judged the frame itself.
        if let Some(echo) = self.echo.as_mut() {
            echo.hide_history(captured);
        }
        if self.listen.is_open() && !matches!(status, GateStatus::Shut(_)) {
            self.fade_open_mic(captured, status, quiet_without_tail);
        }
        // A mute, or another stop with no tail, that the session loop has not come to yet:
        // the frame goes nowhere, and the gate is shut by the loop's command.
        let gated = if self.stops.waits(Stop::AtOnce) {
            Gated::Dropped
        } else {
            self.gate.pass(captured)
        };
        let passed = gated.frame();
        let mut sent_at = 0;
        if let (Some(frame), Some(feed)) = (passed, self.feed.as_mut()) {
            // The only call of `MicFeed::send` in this crate, handed over under the lock a
            // mute takes.
            if feed.send(frame, &self.track_lock).await {
                self.frames_sent.fetch_add(1, Ordering::Relaxed);
                if frame_at.is_some() {
                    sent_at = crate::logger::audio_debug_ms();
                }
            }
        }
        if let Some(at) = frame_at {
            log::debug!("audio timing frame {at} {} {sent_at}", passed.is_some());
        }
        // With zero tail, finish on the frame that completed the hang. Report quiet
        // after handing off that frame and before reporting the shut.
        let mut shut = gated.shut();
        if let Some(said) = sound.filter(|_| quiet_without_tail) {
            shut = shut.or_else(|| self.gate.shut());
            self.report(said);
        }
        if let Some(shut) = shut {
            self.shut(shut);
        } else if sound.is_some_and(is_quiet) {
            // Quiet is the open microphone's release: the tail runs from here, and the
            // machine, told above, says the same when the session loop comes to it.
            self.release();
        }
        true
    }

    fn note_mic_frame(&mut self) {
        let now = self.listen.clock.now();
        let (last, frames) = self.mic_steady.get_or_insert((now, 0));
        if now.saturating_sub(*last) >= MIC_STEADY_GAP {
            *frames = 0;
        }
        *last = now;
        if *frames < MIC_STEADY_FRAMES {
            *frames += 1;
            if *frames == MIC_STEADY_FRAMES {
                self.report(TxEvent::MicrophoneSteady {
                    changes: self.mic_changes,
                });
            }
        }
    }

    /// Apply gain at the transmission edges. The frame still has to pass the gate
    /// and the track lock before it can be handed over.
    fn fade_open_mic(&mut self, frame: &mut Frame, status: GateStatus, quiet_without_tail: bool) {
        if self.listen.open_frames == 0 {
            fade(frame.iter_mut());
        }
        self.listen.open_frames = self.listen.open_frames.saturating_add(1);
        let final_tail_frame = matches!(
            status,
            GateStatus::Closing {
                remaining_ms: FRAME_MS
            }
        );
        if quiet_without_tail
            || final_tail_frame
            || self
                .open_max_ms
                .is_some_and(|ms| self.listen.open_frames == ms / FRAME_MS)
        {
            fade(frame.iter_mut().rev());
        }
    }

    /// The task looked and the microphone had no frame. In open mode that time counts as
    /// quiet, so a source that stops delivering does not hold the open-mic gate open.
    /// The level detector is off in push-to-talk. And a release tail, in
    /// either mode (issue #686), which the gate counts in frames, would last for as long as frames take to come,
    /// for ever with none coming: once it has run for its length by the clock, it is cut. A
    /// source that delivers on time has sent the whole tail by then; one that is a few
    /// milliseconds late can lose the tail's last frame.
    fn no_frame(&mut self) {
        if let Some(said) = self.listen.no_frame() {
            // The source ran out of frames before the hang ended. The tail begins now, or
            // with none the gate shuts.
            self.report(said);
            if is_quiet(said) {
                self.release();
            }
        }
        if matches!(self.gate.status(), GateStatus::Closing { .. })
            && self.listen.tail_over()
            && let Some(shut) = self.gate.cut()
        {
            self.shut(shut);
        }
    }

    /// Reports that the gate has shut.
    fn shut(&self, shut: GateShut) {
        log::debug!(
            "audio timing gate {} closed",
            crate::logger::audio_debug_ms()
        );
        let limit = GateShutReason::Forced(ForceShut::MaxPressLength);
        self.report(TxEvent::GateShut {
            limit_reached: shut.reason == limit,
        });
    }

    fn report(&self, event: TxEvent) {
        // If nobody is listening the session is over, and the gate is about to be dropped.
        let _ = self.events.send(event);
    }
}

#[cfg(test)]
#[path = "."]
mod tests {
    #[path = "../tests/support/returned_speech.rs"]
    mod returned_speech;

    use std::collections::VecDeque;
    use std::sync::Mutex;

    use conch_voice_audio::GatedFrame;

    use super::*;

    /// A stand-in for a capture ring: frames pushed by the test, read by the task. `part`
    /// stands for the samples short of a frame that a real ring is always holding.
    #[derive(Clone, Default)]
    struct Ring {
        frames: Arc<Mutex<VecDeque<Frame>>>,
        part: Arc<AtomicU64>,
    }

    impl Ring {
        /// Frame number `n` is `n` in every sample, so that a frame is told by its first.
        fn push(&self, n: usize) {
            self.frames.lock().unwrap().push_back([n as f32; FRAME_LEN]);
        }

        /// A frame of the test's own.
        fn push_frame(&self, frame: Frame) {
            self.frames.lock().unwrap().push_back(frame);
        }

        fn waiting(&self) -> usize {
            self.frames.lock().unwrap().len()
        }

        /// Samples short of a frame that are waiting.
        fn part(&self) -> u64 {
            self.part.load(Ordering::Relaxed)
        }
    }

    /// A microphone with a clock of its own: it has a frame when the ring does.
    struct RingMic(Ring);

    impl MicSource for RingMic {
        fn read(&mut self, frame: &mut Frame) -> MicRead {
            match self.0.frames.lock().unwrap().pop_front() {
                Some(next) => {
                    *frame = next;
                    MicRead::Ready
                }
                None => MicRead::NotYet,
            }
        }

        fn pacing(&self) -> Pacing {
            Pacing::Ring
        }

        fn forget_waiting(&mut self) {
            self.0.frames.lock().unwrap().clear();
            self.0.part.store(0, Ordering::Relaxed);
        }
    }

    /// A microphone with no clock that says how often it was read.
    struct CountedTone(Arc<AtomicU64>);

    impl MicSource for CountedTone {
        fn read(&mut self, frame: &mut Frame) -> MicRead {
            *frame = [0.25; FRAME_LEN];
            self.0.fetch_add(1, Ordering::Relaxed);
            MicRead::Ready
        }
    }

    /// A track that records each frame it is given.
    #[derive(Clone, Default)]
    struct Record(Arc<Mutex<Vec<Frame>>>);

    impl Record {
        fn heard(&self) -> Vec<f32> {
            self.0
                .lock()
                .unwrap()
                .iter()
                .map(|frame| frame[0])
                .collect()
        }
    }

    impl MicFeed for Record {
        async fn send(&mut self, frame: GatedFrame<'_>, leaving: &TrackLock) -> bool {
            leaving
                .hand_over(|| async { self.0.lock().unwrap().push(*frame.samples()) })
                .await
        }
    }

    /// A clock the test moves by hand, a millisecond at a time if it likes: what the task
    /// measures by the clock then happens at the moment the test says, however slowly the
    /// machine runs the test.
    #[derive(Clone, Default)]
    struct Hand(Arc<AtomicU64>);

    impl Hand {
        fn clock(&self) -> TxClock {
            let ms = Arc::clone(&self.0);
            TxClock::from_fn(move || Duration::from_millis(ms.load(Ordering::SeqCst)))
        }

        fn advance(&self, by: Duration) {
            let by = u64::try_from(by.as_millis()).unwrap();
            self.0.fetch_add(by, Ordering::SeqCst);
        }

        fn now(&self) -> Duration {
            Duration::from_millis(self.0.load(Ordering::SeqCst))
        }
    }

    /// A lock as the session loop leaves it while the track is unmuted.
    fn open_lock() -> TrackLock {
        let lock = TrackLock::new();
        lock.reopen();
        lock
    }

    /// A task's open-microphone part as it starts: in push-to-talk mode, with the default
    /// level and hang.
    fn push_to_talk() -> Listen {
        Listen::new(level_config(-40, 400), Duration::ZERO, TxClock::real()).unwrap()
    }

    /// The tail is over by the clock only once its length and TAIL_SLACK have passed (#686's
    /// review): a microphone that hands over a quantum at a time sends its last tail frames
    /// up to a quantum after the length, and they must not be cut. On a clock moved by hand,
    /// a millisecond at a time, so a slow machine cannot make it fail.
    #[test]
    fn the_tail_is_over_only_after_its_length_and_the_slack() {
        let tail = Duration::from_millis(20);
        let hand = Hand::default();
        let mut listen = Listen::new(level_config(-40, 400), tail, hand.clock()).unwrap();
        assert!(!listen.tail_over(), "no tail has begun");
        hand.advance(Duration::from_millis(7));
        listen.tail_began();
        let began = hand.now();
        loop {
            let over = listen.tail_over();
            let elapsed = hand.now() - began;
            // At least a quantum of a 2048-sample graph (43 ms) past the length, whatever
            // TAIL_SLACK is set to.
            if elapsed < tail + Duration::from_millis(43) {
                assert!(
                    !over,
                    "over after {elapsed:?}, within a quantum of the length"
                );
            }
            if over {
                assert_eq!(elapsed, tail + TAIL_SLACK, "over as soon as the slack is");
                break;
            }
            assert!(elapsed < Duration::from_secs(5), "never over");
            hand.advance(Duration::from_millis(1));
        }
    }

    fn open(commands: &mpsc::UnboundedSender<TxCommand<Record>>) {
        assert!(commands.send(TxCommand::Gate(GateCommand::Open)).is_ok());
    }

    async fn until(what: &str, within: Duration, mut met: impl FnMut() -> bool) {
        let end = tokio::time::Instant::now() + within;
        while !met() {
            assert!(tokio::time::Instant::now() < end, "timed out: {what}");
            tokio::time::sleep(Duration::from_millis(1)).await;
        }
    }

    /// The point of pacing from the ring: a late look catches up with every frame the ring
    /// holds. A task that took one frame a 10 ms tick would need half a second for these.
    #[tokio::test]
    async fn a_ring_that_filled_while_the_task_was_late_is_forwarded_whole_and_in_order() {
        let config = gate_config(0, Duration::from_secs(60));
        let transmitter = spawn::<Record>(config).unwrap();
        let (ring, record) = (Ring::default(), Record::default());
        for command in [
            TxCommand::Microphone(Box::new(RingMic(ring.clone())) as BoxedMic),
            TxCommand::Attach(record.clone()),
        ] {
            assert!(transmitter.commands.send(command).is_ok());
        }
        transmitter.track_lock.reopen();
        open(&transmitter.commands);
        // Let the task take the commands: audio already waiting at a press is discarded.
        tokio::time::sleep(Duration::from_millis(20)).await;
        for n in 1..=50 {
            ring.push(n);
        }
        until("fifty frames", Duration::from_millis(400), || {
            record.heard().len() == 50
        })
        .await;
        let want: Vec<f32> = (1..=50).map(|n| n as f32).collect();
        assert_eq!(record.heard(), want, "none dropped, none out of order");
        assert_eq!(ring.waiting(), 0);
        assert_eq!(transmitter.frames_sent.load(Ordering::Relaxed), 50);

        // And a frame that arrives alone is forwarded without waiting for a tick of 10 ms
        // to be due: within a few looks.
        ring.push(51);
        until("one more frame", Duration::from_millis(400), || {
            record.heard().len() == 51
        })
        .await;
    }

    /// A source with no clock is read once every 10 ms, as it always was: it always has a
    /// frame, and is not read again until the next tick. The bound is the ticks there can
    /// have been in the time the reads took, by the clock as it is read, so a slow machine,
    /// which only makes for fewer reads, cannot make it fail (issue #957).
    #[tokio::test]
    async fn a_microphone_with_no_clock_is_read_once_a_tick() {
        let begun = Instant::now();
        let transmitter = spawn::<Record>(gate_config(0, Duration::from_secs(60))).unwrap();
        let reads = Arc::new(AtomicU64::new(0));
        let mic = Box::new(CountedTone(Arc::clone(&reads))) as BoxedMic;
        assert!(
            transmitter
                .commands
                .send(TxCommand::Microphone(mic))
                .is_ok()
        );
        until("ten reads", Duration::from_secs(10), || {
            reads.load(Ordering::Relaxed) >= 10
        })
        .await;
        // Read before the clock, so that no read can come between the two.
        let n = reads.load(Ordering::Relaxed);
        let elapsed = begun.elapsed();
        // The first tick is at once, and the others 10 ms apart at the soonest.
        let ticks = u64::try_from(elapsed.as_millis() / 10).unwrap() + 1;
        assert!(n <= ticks, "{n} reads in {elapsed:?}");
    }

    /// The gate judges a frame when it is passed, so what a stalled task found waiting when
    /// a press arrived was captured before the press and is not sent.
    #[tokio::test]
    async fn audio_captured_before_a_press_is_not_sent_after_it() {
        let (events, _) = mpsc::unbounded_channel();
        let (_, commands) = mpsc::unbounded_channel();
        let (ring, record) = (Ring::default(), Record::default());
        let mut task = Task {
            gate: TransmitGate::new(gate_config(0, Duration::from_secs(60))).unwrap(),
            open_max_ms: None,
            press_max_ms: None,
            mic: Some(Box::new(RingMic(ring.clone()))),
            mic_present: Some(true),
            mic_gap: None,
            mic_steady: None,
            pace: Pace::new(Pacing::Ring),
            feed: Some(record.clone()),
            commands,
            events,
            frames_sent: Arc::new(AtomicU64::new(0)),
            track_lock: open_lock(),
            stops: Stops::default(),
            listen: push_to_talk(),
            mic_changes: 0,
            echo: None,
        };
        for n in 1..=5 {
            ring.push(n);
        }
        // And 120 samples short of a frame, which reading frame by frame would leave to
        // become the start of the first frame sent.
        ring.part.store(120, Ordering::Relaxed);
        task.obey(TxCommand::Gate(GateCommand::Open));
        assert_eq!(ring.waiting(), 0, "what was waiting is gone");
        assert_eq!(ring.part(), 0, "down to the last sample");
        let mut captured = SILENCE;
        assert!(!task.frame(&mut captured).await);
        // What is captured after the press goes through.
        ring.push(6);
        assert!(task.frame(&mut captured).await);
        assert_eq!(record.heard(), [6.0]);
    }

    /// Issue #186: with echo cancellation on, the gate still decides what is sent. Loud
    /// audio captured, and audio played to the canceller as its reference, while the gate is
    /// shut, in push-to-talk and in open mode (where it is an onset the detector reports),
    /// reaches nothing; once the gate opens, the processed frames go through it; once it
    /// shuts, nothing follows.
    #[tokio::test]
    async fn with_echo_cancellation_on_the_gate_still_decides_what_is_sent() {
        let (events, mut said) = mpsc::unbounded_channel();
        let (_, commands) = mpsc::unbounded_channel();
        let (ring, record) = (Ring::default(), Record::default());
        let (echo, reference) = EchoCanceller::if_enabled(true).expect("the switch is on");
        let hand = Hand::default();
        let mut task = Task {
            gate: TransmitGate::new(gate_config(0, Duration::from_secs(60))).unwrap(),
            open_max_ms: None,
            press_max_ms: None,
            mic: Some(Box::new(RingMic(ring.clone()))),
            mic_present: Some(true),
            mic_gap: None,
            mic_steady: None,
            pace: Pace::new(Pacing::Ring),
            feed: Some(record.clone()),
            commands,
            events,
            frames_sent: Arc::new(AtomicU64::new(0)),
            track_lock: open_lock(),
            stops: Stops::default(),
            listen: Listen::new(level_config(-40, 400), Duration::ZERO, hand.clock()).unwrap(),
            mic_changes: 0,
            echo: Some(echo),
        };
        // A loud tone, a different one played than spoken, so that the canceller is busy
        // and what is captured is not all echo.
        let tone = |n: usize, hz: f32| -> Frame {
            let mut frame = SILENCE;
            for (i, sample) in frame.iter_mut().enumerate() {
                let t = (n * FRAME_LEN + i) as f32 / 48_000.0;
                *sample = 0.5 * (std::f32::consts::TAU * hz * t).sin();
            }
            frame
        };
        let mut n = 0;
        // Ten milliseconds a frame: the far end's tone played, and the near end's captured,
        // or silence captured when the near end is `quiet`.
        let mut step = async |task: &mut Task<Record>, frames: usize, quiet: bool| {
            let mut captured = SILENCE;
            for _ in 0..frames {
                reference.played(&tone(n, 300.0));
                ring.push_frame(if quiet { SILENCE } else { tone(n, 700.0) });
                assert!(task.frame(&mut captured).await, "a frame was read");
                hand.advance(Duration::from_millis(10));
                n += 1;
            }
        };

        step(&mut task, 200, false).await;
        assert!(record.heard().is_empty(), "push-to-talk: sent while shut");
        // Open mode: quiet past the hang, then the near end's voice, an onset.
        task.obey(TxCommand::Gate(GateCommand::TalkMode(TalkMode::Open)));
        step(&mut task, 60, true).await;
        step(&mut task, 200, false).await;
        assert!(record.heard().is_empty(), "open mode: sent while shut");
        // In open mode the detector heard the onset and said so; nobody opened the gate.
        let mut onset = false;
        while let Ok(event) = said.try_recv() {
            onset |= matches!(event, TxEvent::Sound { sounding: true, .. });
        }
        assert!(onset, "the detector heard the processed frames");

        task.obey(TxCommand::Gate(GateCommand::TalkMode(TalkMode::PushToTalk)));
        task.obey(TxCommand::Gate(GateCommand::Open));
        step(&mut task, 50, false).await;
        let heard = record.heard();
        assert_eq!(heard.len(), 50, "every frame while open");
        // The first frames after the opening are hidden: the canceller's output could
        // still hold what was captured while the gate was shut.
        assert!(
            heard[..crate::echo::HISTORY_FRAMES]
                .iter()
                .all(|first| *first == 0.0),
            "{heard:?}"
        );
        task.obey(TxCommand::Gate(GateCommand::Shut));
        step(&mut task, 100, false).await;
        assert_eq!(record.heard().len(), 50, "nothing after the shut");
    }

    /// What reached the track, frame by frame, as the RMS level of each.
    #[derive(Clone, Default)]
    struct Levels(Arc<Mutex<Vec<f32>>>);

    impl Levels {
        fn sent(&self) -> Vec<f32> {
            self.0.lock().unwrap().clone()
        }
    }

    impl MicFeed for Levels {
        async fn send(&mut self, frame: GatedFrame<'_>, leaving: &TrackLock) -> bool {
            let samples = frame.samples();
            let energy: f32 = samples.iter().map(|s| s * s).sum();
            leaving
                .hand_over(|| async {
                    self.0
                        .lock()
                        .unwrap()
                        .push((energy / samples.len() as f32).sqrt());
                })
                .await
        }
    }

    /// Issue #186's review: the echo canceller keeps a little of what it was given (its
    /// filters' memory), so what was captured while the gate was shut could come out of it
    /// just after the gate opens. Someone speaks until the moment the gate opens and is
    /// silent after: no frame that reaches the track holds anything of that speech (each is
    /// below -80 dB of full scale, what a silent microphone gives), whether a press opened
    /// the gate or, in open mode, the onset of that speech did. The speech ends at moments
    /// across a few frames, so that its last syllable is cut at different points.
    #[tokio::test]
    async fn with_echo_cancellation_on_nothing_captured_before_an_opening_is_sent() {
        for (open_mode, spoken) in [(false, 30), (false, 33), (true, 30), (true, 35)] {
            let (events, _said) = mpsc::unbounded_channel();
            let (_, commands) = mpsc::unbounded_channel();
            let (ring, levels) = (Ring::default(), Levels::default());
            let (echo, reference) = EchoCanceller::if_enabled(true).expect("the switch is on");
            let hand = Hand::default();
            let mut task = Task {
                gate: TransmitGate::new(gate_config(0, Duration::from_secs(60))).unwrap(),
                open_max_ms: None,
                press_max_ms: None,
                mic: Some(Box::new(RingMic(ring.clone()))),
                mic_present: Some(true),
                mic_gap: None,
                mic_steady: None,
                pace: Pace::new(Pacing::Ring),
                feed: Some(levels.clone()),
                commands,
                events,
                frames_sent: Arc::new(AtomicU64::new(0)),
                track_lock: open_lock(),
                stops: Stops::default(),
                listen: Listen::new(level_config(-40, 400), Duration::ZERO, hand.clock()).unwrap(),
                mic_changes: 0,
                echo: Some(echo),
            };
            if open_mode {
                task.obey(TxCommand::Gate(GateCommand::TalkMode(TalkMode::Open)));
            }
            // A voice, roughly: two tones a syllable at a time, loud.
            let voice = |n: usize| -> Frame {
                let mut frame = SILENCE;
                for (i, sample) in frame.iter_mut().enumerate() {
                    let t = (n * FRAME_LEN + i) as f32 / 48_000.0;
                    let syllable = (std::f32::consts::TAU * 5.0 * t).sin().abs();
                    *sample = syllable
                        * (0.4 * (std::f32::consts::TAU * 220.0 * t).sin()
                            + 0.2 * (std::f32::consts::TAU * 1_330.0 * t).sin());
                }
                frame
            };
            let mut captured = SILENCE;
            for n in 0..spoken {
                reference.played(&SILENCE);
                ring.push_frame(voice(n));
                assert!(task.frame(&mut captured).await);
                hand.advance(Duration::from_millis(10));
            }
            assert!(levels.sent().is_empty(), "nothing while shut");
            // The press, or what the machine does on the onset: the gate opens.
            task.obey(TxCommand::Gate(GateCommand::Open));
            for _ in 0..30 {
                reference.played(&SILENCE);
                ring.push_frame(SILENCE);
                assert!(task.frame(&mut captured).await);
                hand.advance(Duration::from_millis(10));
            }
            let sent = levels.sent();
            assert_eq!(
                sent.len(),
                30,
                "open mode {open_mode}: every frame while open"
            );
            for (n, level) in sent.iter().enumerate() {
                assert!(
                    *level < 1e-4,
                    "open mode {open_mode}, {spoken} spoken: frame {n} after the opening \
                     holds {level}: {sent:?}"
                );
            }
        }
    }

    /// #1453: a push-to-talk press is capped by the gate's own count of frames, at the press
    /// limit and not the longer transmit limit, and open mode takes the transmit limit back.
    /// No timer acts here: 30 frames are waiting at once, and exactly ten go through.
    #[tokio::test]
    async fn a_press_is_capped_by_the_gate_at_the_press_limit_whatever_the_timing() {
        let (events, _) = mpsc::unbounded_channel();
        let (_, commands) = mpsc::unbounded_channel();
        let (ring, record) = (Ring::default(), Record::default());
        let (press, open) = (Duration::from_millis(100), Duration::from_millis(300));
        let mut gate = TransmitGate::new(gate_config(0, open)).unwrap();
        gate.set_max_open_ms(Some(press_cap_ms(open, press)))
            .unwrap();
        let mut task = Task {
            gate,
            open_max_ms: Some(300),
            press_max_ms: Some(100),
            mic: Some(Box::new(RingMic(ring.clone()))),
            mic_present: Some(true),
            mic_gap: None,
            mic_steady: None,
            pace: Pace::new(Pacing::Ring),
            feed: Some(record.clone()),
            commands,
            events,
            frames_sent: Arc::new(AtomicU64::new(0)),
            track_lock: open_lock(),
            stops: Stops::default(),
            listen: push_to_talk(),
            mic_changes: 0,
            echo: None,
        };
        // Opens the gate, offers `n` frames that are all waiting at once, and says how many
        // went through: the gate's own limit, since no timer acts here.
        async fn sent(task: &mut Task<Record>, ring: &Ring, record: &Record, n: usize) -> usize {
            let before = record.heard().len();
            task.obey(TxCommand::Gate(GateCommand::Open));
            for k in 1..=n {
                ring.push(k);
            }
            let mut captured = SILENCE;
            for _ in 0..n {
                task.frame(&mut captured).await;
            }
            record.heard().len() - before
        }

        assert_eq!(
            sent(&mut task, &ring, &record, 40).await,
            10,
            "a press: 100 ms"
        );
        task.obey(TxCommand::Gate(GateCommand::TalkMode(TalkMode::Open)));
        assert_eq!(
            sent(&mut task, &ring, &record, 60).await,
            30,
            "open mode: 300 ms"
        );
        task.obey(TxCommand::Gate(GateCommand::TalkMode(TalkMode::PushToTalk)));
        assert_eq!(
            sent(&mut task, &ring, &record, 40).await,
            10,
            "a press again"
        );

        // A switch during a transmission ends it: nothing passes until a fresh open, which
        // then has the new mode's limit.
        task.obey(TxCommand::Gate(GateCommand::Open));
        ring.push(1);
        let mut captured = SILENCE;
        task.frame(&mut captured).await;
        for mode in [TalkMode::Open, TalkMode::PushToTalk] {
            task.obey(TxCommand::Gate(GateCommand::Open));
            let before = record.heard().len();
            task.obey(TxCommand::Gate(GateCommand::TalkMode(mode)));
            for k in 1..=5 {
                ring.push(k);
            }
            for _ in 0..5 {
                task.frame(&mut captured).await;
            }
            assert_eq!(record.heard().len(), before, "{mode:?}: shut by the switch");
            let want = if mode == TalkMode::Open { 30 } else { 10 };
            assert_eq!(sent(&mut task, &ring, &record, 60).await, want, "{mode:?}");
        }
    }

    /// The bound between a lost key device and the gate shutting, the half this test can
    /// show: every frame counted passed the gate while it was open, and once the shut is
    /// obeyed none passes, however many wait in the ring. (The other half, that `run`
    /// takes a command before it reads another frame, is its `biased` select; the keydev
    /// integration tests exercise it.)
    #[tokio::test]
    async fn a_forced_shut_lets_through_no_frame_that_comes_after_it() {
        let (events, mut said) = mpsc::unbounded_channel();
        let (_, commands) = mpsc::unbounded_channel();
        let (ring, record) = (Ring::default(), Record::default());
        let counted = Arc::new(AtomicU64::new(0));
        let mut task = Task {
            gate: TransmitGate::new(gate_config(0, Duration::from_secs(60))).unwrap(),
            open_max_ms: None,
            press_max_ms: None,
            mic: Some(Box::new(RingMic(ring.clone()))),
            mic_present: Some(true),
            mic_gap: None,
            mic_steady: None,
            pace: Pace::new(Pacing::Ring),
            feed: Some(record.clone()),
            commands,
            events,
            frames_sent: Arc::clone(&counted),
            track_lock: open_lock(),
            stops: Stops::default(),
            listen: push_to_talk(),
            mic_changes: 0,
            echo: None,
        };
        task.obey(TxCommand::Gate(GateCommand::Open));
        for n in 1..=4 {
            ring.push(n);
        }
        let mut captured = SILENCE;
        for _ in 0..4 {
            assert!(task.frame(&mut captured).await);
        }
        for n in 5..=9 {
            ring.push(n);
        }
        task.obey(TxCommand::Gate(GateCommand::ForceShut(
            ShutReason::KeyDeviceLost,
        )));
        assert!(matches!(
            said.try_recv(),
            Ok(TxEvent::GateShut {
                limit_reached: false
            })
        ));
        while task.frame(&mut captured).await {}
        assert_eq!(record.heard(), [1.0, 2.0, 3.0, 4.0]);
        assert_eq!(counted.load(Ordering::Relaxed), 4);
    }

    /// While the gate is open, the same waiting audio is simply sent: nothing is discarded
    /// from a transmission that is under way.
    #[tokio::test]
    async fn a_transmission_under_way_loses_nothing_to_a_second_press() {
        let (events, _) = mpsc::unbounded_channel();
        let (_, commands) = mpsc::unbounded_channel();
        let (ring, record) = (Ring::default(), Record::default());
        let mut task = Task {
            gate: TransmitGate::new(gate_config(0, Duration::from_secs(60))).unwrap(),
            open_max_ms: None,
            press_max_ms: None,
            mic: Some(Box::new(RingMic(ring.clone()))),
            mic_present: Some(true),
            mic_gap: None,
            mic_steady: None,
            pace: Pace::new(Pacing::Ring),
            feed: Some(record.clone()),
            commands,
            events,
            frames_sent: Arc::new(AtomicU64::new(0)),
            track_lock: open_lock(),
            stops: Stops::default(),
            listen: push_to_talk(),
            mic_changes: 0,
            echo: None,
        };
        task.obey(TxCommand::Gate(GateCommand::Open));
        for n in 1..=3 {
            ring.push(n);
        }
        ring.part.store(120, Ordering::Relaxed);
        task.obey(TxCommand::Gate(GateCommand::Open));
        assert_eq!((ring.waiting(), ring.part()), (3, 120));
        let mut captured = SILENCE;
        while task.frame(&mut captured).await {}
        assert_eq!(record.heard(), [1.0, 2.0, 3.0]);
    }

    /// Issue #631. A frame the gate has let through can be held up on its way into the track,
    /// on a thread the system took away, while the session loop mutes: the mute does not wait
    /// for it, and no new frame is handed over once the mute has begun.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_mute_does_not_wait_for_a_frame_being_handed_over_and_blocks_any_other() {
        let lock = open_lock();
        let order = Arc::new(Mutex::new(Vec::new()));
        let (reached, at_sdk) = std::sync::mpsc::channel();
        let (let_go, held) = std::sync::mpsc::channel::<()>();

        // The frame's hand-over holds its thread until it is let go, as a thread the system
        // has descheduled would.
        let handing = tokio::spawn({
            let (lock, order) = (lock.clone(), Arc::clone(&order));
            async move {
                let send = || async move {
                    reached.send(()).unwrap();
                    held.recv().unwrap();
                    order.lock().unwrap().push("frame");
                };
                lock.hand_over(send).await
            }
        });
        at_sdk.recv().unwrap();
        let muting = std::thread::spawn({
            let (lock, order) = (lock.clone(), Arc::clone(&order));
            move || {
                lock.close();
                order.lock().unwrap().push("mute");
            }
        });
        std::thread::sleep(Duration::from_millis(50));
        assert_eq!(
            *order.lock().unwrap(),
            ["mute"],
            "the mute waited for the SDK handoff"
        );
        muting.join().unwrap();
        let_go.send(()).unwrap();
        assert!(handing.await.unwrap(), "the frame was handed over");
        assert_eq!(*order.lock().unwrap(), ["mute", "frame"]);

        // Once closed, a frame is not handed over at all: its send is never polled.
        let late = || async { order.lock().unwrap().push("late frame") };
        assert!(!lock.hand_over(late).await);
        assert_eq!(*order.lock().unwrap(), ["mute", "frame"]);
        // Until the track is unmuted again.
        lock.reopen();
        let next = || async { order.lock().unwrap().push("next press") };
        assert!(lock.hand_over(next).await);
        assert_eq!(*order.lock().unwrap(), ["mute", "frame", "next press"]);
    }

    /// The task drops a frame the gate let through once the lock is closed, and counts it
    /// as nothing sent.
    #[tokio::test]
    async fn a_frame_let_through_after_the_mute_goes_nowhere() {
        let (events, _) = mpsc::unbounded_channel();
        let (_, commands) = mpsc::unbounded_channel();
        let (ring, record) = (Ring::default(), Record::default());
        let counted = Arc::new(AtomicU64::new(0));
        let track_lock = open_lock();
        let mut task = Task {
            gate: TransmitGate::new(gate_config(0, Duration::from_secs(60))).unwrap(),
            open_max_ms: None,
            press_max_ms: None,
            mic: Some(Box::new(RingMic(ring.clone()))),
            mic_present: Some(true),
            mic_gap: None,
            mic_steady: None,
            pace: Pace::new(Pacing::Ring),
            feed: Some(record.clone()),
            commands,
            events,
            frames_sent: Arc::clone(&counted),
            track_lock: track_lock.clone(),
            stops: Stops::default(),
            listen: push_to_talk(),
            mic_changes: 0,
            echo: None,
        };
        task.obey(TxCommand::Gate(GateCommand::Open));
        ring.push(1);
        ring.push(2);
        let mut captured = SILENCE;
        assert!(task.frame(&mut captured).await);
        // The session loop mutes before the task has taken the forced shut.
        track_lock.close();
        assert!(task.frame(&mut captured).await);
        assert_eq!(record.heard(), [1.0]);
        assert_eq!(counted.load(Ordering::Relaxed), 1);
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn ceiling_close_finishes_a_stalled_flush_before_a_queued_reopen() {
        let lock = open_lock();
        let buffer = Arc::new(Mutex::new(vec![1]));
        let (flushing, at_flush) = tokio::sync::oneshot::channel();
        let (repress, repressed) = tokio::sync::oneshot::channel();
        let (finish_flush, wait_for_finish) = std::sync::mpsc::channel();
        let flush = Mutex::new(Some((flushing, wait_for_finish)));
        let limit = Duration::from_secs(5);
        lock.on_close({
            let buffer = Arc::clone(&buffer);
            Arc::new(move || {
                let (flushing, wait_for_finish) = flush.lock().unwrap().take().unwrap();
                flushing.send(std::thread::current().id()).unwrap();
                wait_for_finish.recv_timeout(limit).unwrap();
                buffer.lock().unwrap().clear();
            })
        });

        let session = tokio::spawn({
            let (lock, buffer) = (lock.clone(), Arc::clone(&buffer));
            async move {
                let close_thread = std::thread::current().id();
                lock.close();
                assert!(buffer.lock().unwrap().is_empty());
                repressed.await.unwrap();
                lock.reopen();
                assert!(
                    lock.hand_over(|| async { buffer.lock().unwrap().push(2) })
                        .await
                );
                close_thread
            }
        });
        let flush_thread = tokio::time::timeout(limit, at_flush)
            .await
            .unwrap()
            .unwrap();
        assert!(lock.is_closed());
        repress.send(()).unwrap();
        assert!(
            !lock
                .hand_over(|| async { panic!("admitted during the ceiling flush") })
                .await
        );
        finish_flush.send(()).unwrap();
        assert_eq!(session.await.unwrap(), flush_thread);
        assert_eq!(*buffer.lock().unwrap(), [2]);
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn close_does_not_wait_for_a_source_flush_holding_the_sdk_mutex() {
        let lock = open_lock();
        let at_flush = Arc::new(tokio::sync::Notify::new());
        let began = Arc::clone(&at_flush);
        let (release, released) = std::sync::mpsc::channel();
        let released = Mutex::new(released);
        lock.on_close(Arc::new(move || {
            began.notify_one();
            let _ = released.lock().unwrap().recv();
        }));

        let gate = lock.clone();
        let mut closing = tokio::spawn(async move { gate.close_for_leave() });
        tokio::time::timeout(Duration::from_secs(2), at_flush.notified())
            .await
            .expect("the SDK flush never started");
        assert!(lock.is_closed());
        let returned = tokio::time::timeout(Duration::from_millis(100), &mut closing).await;
        release.send(()).unwrap();
        returned.expect("close waited for the SDK flush").unwrap();
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 3)]
    async fn leave_closes_admission_before_the_last_enqueue_and_flushes_after_it() {
        let lock = open_lock();
        let (entered, at_sdk) = tokio::sync::oneshot::channel();
        let (enqueue, allowed) = std::sync::mpsc::channel();
        let buffer = Arc::new(Mutex::new(Vec::new()));
        let sending = tokio::spawn({
            let (lock, buffer) = (lock.clone(), Arc::clone(&buffer));
            async move {
                lock.hand_over(|| async move {
                    entered.send(()).unwrap();
                    if allowed.recv().is_ok() {
                        buffer.lock().unwrap().push("frame");
                    }
                })
                .await
            }
        });
        let flushed = Arc::new(tokio::sync::Notify::new());
        lock.on_close({
            let (buffer, flushed) = (Arc::clone(&buffer), Arc::clone(&flushed));
            Arc::new(move || {
                buffer.lock().unwrap().push("flush");
                flushed.notify_one();
            })
        });
        let limit = Duration::from_secs(2);
        tokio::time::timeout(limit, at_sdk).await.unwrap().unwrap();
        tokio::time::timeout(
            limit,
            tokio::spawn({
                let lock = lock.clone();
                async move { lock.close_for_leave() }
            }),
        )
        .await
        .expect("Leave waited for the SDK enqueue")
        .unwrap();
        assert!(!lock.is_closed(), "the first poll still owns the enqueue");
        assert!(
            !lock
                .hand_over(|| async { panic!("admitted after Leave") })
                .await
        );
        enqueue.send(()).unwrap();
        assert!(sending.await.unwrap());
        assert!(lock.is_closed());
        tokio::time::timeout(limit, flushed.notified())
            .await
            .unwrap();
        assert_eq!(*buffer.lock().unwrap(), ["frame", "flush"]);
    }

    /// The open microphone (`docs/design/tui-voice.md` §20.6), on the task alone.
    mod open_mode {
        use super::*;

        /// A frame far below any level, told by its first sample, which is `n` · 10⁻⁹.
        fn push_quiet(ring: &Ring, n: usize) {
            let mut frame = SILENCE;
            frame[0] = n as f32 * 1e-9;
            ring.frames.lock().unwrap().push_back(frame);
        }

        /// A complete 40 ms attack.
        fn push_onset(ring: &Ring, n: usize) {
            for _ in 0..4 {
                ring.push(n);
            }
        }

        /// A task on a ring, with a track to hear what it is handed, `tail_ms` of release
        /// tail and `hang_ms` of hang at the default level, in push-to-talk mode as it
        /// starts; and what it reports.
        fn task(
            tail_ms: u32,
            hang_ms: u32,
        ) -> (Task<Record>, Ring, Record, mpsc::UnboundedReceiver<TxEvent>) {
            task_on(tail_ms, hang_ms, Hand::default().clock())
        }

        /// As [`task`], with what it measures by the clock read from `clock`.
        fn task_on(
            tail_ms: u32,
            hang_ms: u32,
            clock: TxClock,
        ) -> (Task<Record>, Ring, Record, mpsc::UnboundedReceiver<TxEvent>) {
            let (events, said) = mpsc::unbounded_channel();
            let (_, commands) = mpsc::unbounded_channel();
            let (ring, record) = (Ring::default(), Record::default());
            let task = Task {
                gate: TransmitGate::new(gate_config(tail_ms, Duration::from_secs(60))).unwrap(),
                open_max_ms: None,
                press_max_ms: None,
                mic: Some(Box::new(RingMic(ring.clone()))),
                mic_present: Some(true),
                mic_gap: None,
                mic_steady: None,
                pace: Pace::new(Pacing::Ring),
                feed: Some(record.clone()),
                commands,
                events,
                frames_sent: Arc::new(AtomicU64::new(0)),
                track_lock: open_lock(),
                stops: Stops::default(),
                listen: Listen::new(
                    level_config(DEFAULT_OPEN_THRESHOLD_DB, hang_ms),
                    Duration::from_millis(u64::from(tail_ms)),
                    clock,
                )
                .unwrap(),
                mic_changes: 0,
                echo: None,
            };
            (task, ring, record, said)
        }

        /// Everything the task has reported so far, the detector's reports with their count
        /// of restarts left out (the tests of it look at it themselves).
        fn reported(said: &mut mpsc::UnboundedReceiver<TxEvent>) -> Vec<TxEvent> {
            std::iter::from_fn(|| said.try_recv().ok())
                .map(|event| match event {
                    TxEvent::Sound { sounding, .. } => sound(sounding),
                    other => other,
                })
                .collect()
        }

        /// A report of the detector's, as [`reported`] gives it.
        fn sound(sounding: bool) -> TxEvent {
            TxEvent::Sound {
                sounding,
                restarts: 0,
            }
        }

        /// Reads every frame waiting in the ring.
        async fn read_all(task: &mut Task<Record>) {
            let mut captured = SILENCE;
            while task.frame(&mut captured).await {}
        }

        /// A task in open mode whose detector has heard its first quiet: the next sustained sound
        /// is an onset.
        async fn listening(
            tail_ms: u32,
        ) -> (Task<Record>, Ring, Record, mpsc::UnboundedReceiver<TxEvent>) {
            listening_on(tail_ms, Hand::default().clock()).await
        }

        /// As [`listening`], with what the task measures by the clock read from `clock`.
        async fn listening_on(
            tail_ms: u32,
            clock: TxClock,
        ) -> (Task<Record>, Ring, Record, mpsc::UnboundedReceiver<TxEvent>) {
            let (mut task, ring, record, mut said) = task_on(tail_ms, 100, clock);
            task.obey(TxCommand::Gate(GateCommand::TalkMode(TalkMode::Open)));
            for n in 0..10 {
                push_quiet(&ring, n);
            }
            read_all(&mut task).await;
            assert_eq!(reported(&mut said), [sound(false)]);
            (task, ring, record, said)
        }

        #[tokio::test]
        async fn the_detector_judges_each_frame_before_the_gate_and_the_onset_frame_is_not_sent() {
            let (mut task, ring, record, mut said) = listening(0).await;
            // The onset: reported, and the frame itself meets the shut gate.
            push_onset(&ring, 7);
            read_all(&mut task).await;
            assert_eq!(reported(&mut said), [sound(true)]);
            assert_eq!(
                record.heard(),
                Vec::<f32>::new(),
                "the onset frame is not sent"
            );

            // The machine's open, as the session passes it on: what is captured after it
            // goes through, and the quiet frames of the hang with it.
            task.obey(TxCommand::Gate(GateCommand::Open));
            ring.push(8);
            for n in 1..=10 {
                push_quiet(&ring, n);
            }
            read_all(&mut task).await;
            assert_eq!(
                reported(&mut said),
                [
                    sound(false),
                    TxEvent::GateShut {
                        limit_reached: false
                    }
                ]
            );
            let heard = record.heard();
            assert_eq!(heard.len(), 11);
            assert_eq!(heard[0], 0.0);

            // The machine's shut confirms the release. A zero tail sends no further frame.
            task.obey(TxCommand::Gate(GateCommand::Shut));
            push_quiet(&ring, 11);
            read_all(&mut task).await;
            assert_eq!(reported(&mut said), []);
            push_onset(&ring, 9);
            read_all(&mut task).await;
            assert_eq!(reported(&mut said), [sound(true)]);
            assert_eq!(record.heard().len(), 11, "nothing while the gate is shut");
        }

        #[tokio::test]
        async fn a_frame_ready_after_a_stall_starts_a_fresh_attack() {
            let ms = Duration::from_millis;
            for (gap, completes_attack) in [(49, true), (50, false), (60, false)] {
                let hand = Hand::default();
                let (mut task, ring, record, mut said) = listening_on(0, hand.clock()).await;
                let mut captured = SILENCE;
                for _ in 0..3 {
                    hand.advance(ms(10));
                    ring.push(1);
                    assert!(task.frame(&mut captured).await);
                }
                assert_eq!(reported(&mut said), []);
                // No empty poll between the third loud frame and the resumed frame.
                hand.advance(ms(gap));
                ring.push(1);
                assert!(task.frame(&mut captured).await);
                if !completes_attack {
                    assert_eq!(reported(&mut said), [], "onset after a {gap} ms gap");
                    for _ in 0..3 {
                        hand.advance(ms(10));
                        ring.push(1);
                        assert!(task.frame(&mut captured).await);
                    }
                }
                assert_eq!(reported(&mut said), [sound(true)]);
                assert!(record.heard().is_empty());
            }
        }

        #[tokio::test]
        async fn open_mic_fades_the_first_and_last_frames_of_a_tail_or_frame_capped_opening() {
            for cap_ms in [None, Some(30)] {
                let (mut task, ring, record, mut said) = listening(20).await;
                task.open_max_ms = cap_ms;
                task.gate.set_max_open_ms(cap_ms).unwrap();
                push_onset(&ring, 1);
                read_all(&mut task).await;
                assert_eq!(reported(&mut said), [sound(true)]);
                task.obey(TxCommand::Gate(GateCommand::Open));
                ring.push(1);
                read_all(&mut task).await;
                if cap_ms.is_none() {
                    task.obey(TxCommand::Gate(GateCommand::Shut));
                }
                ring.push(1);
                ring.push(1);
                read_all(&mut task).await;
                assert_eq!(
                    reported(&mut said),
                    [TxEvent::GateShut {
                        limit_reached: cap_ms.is_some(),
                    }]
                );

                let heard = record.0.lock().unwrap();
                let [first, middle, last] = heard.as_slice() else {
                    panic!("expected three frames, heard {}", heard.len());
                };
                assert_eq!(first[0], 0.0);
                assert!(first[..FADE_SAMPLES].windows(2).all(|p| p[0] < p[1]));
                assert!(first[FADE_SAMPLES..].iter().all(|&s| s == 1.0));
                assert!(middle.iter().all(|&s| s == 1.0));
                assert!(last[..FADE_SAMPLES].iter().all(|&s| s == 1.0));
                assert!(last[FADE_SAMPLES..].windows(2).all(|p| p[0] > p[1]));
                assert_eq!(last[FRAME_LEN - 1], 0.0);
            }
        }

        #[tokio::test]
        async fn zero_tail_release_at_995_ms_sends_no_frame_at_1015_ms() {
            use conch_voice_control::{Ptt, PttInput, PttOutput};

            let ms = Duration::from_millis;
            for quiet_frame in [false, true] {
                let hand = Hand::default();
                let (mut task, ring, record, mut said) = listening_on(0, hand.clock()).await;
                task.open_max_ms = Some(1000);
                task.gate.set_max_open_ms(Some(1000)).unwrap();
                let (mut ptt, _) = Ptt::with_talk_mode(ms(1000), TalkMode::Open);
                for input in [
                    PttInput::Microphone(true),
                    PttInput::PublishGrant(true),
                    PttInput::Connected(true),
                    PttInput::Sound(false),
                ] {
                    ptt.handle(hand.now(), input);
                }
                push_onset(&ring, 1);
                read_all(&mut task).await;
                assert_eq!(reported(&mut said), [sound(true)]);
                assert!(
                    ptt.handle(hand.now(), PttInput::Sound(true))
                        .contains(&PttOutput::Gate(GateCommand::Open))
                );
                task.obey(TxCommand::Gate(GateCommand::Open));
                assert_eq!(ptt.deadline(), Some(ms(1000)));

                // The frame cap still has room when the hang ends at 995 ms, with
                // either a quiet frame to fade or an empty poll.
                hand.advance(ms(895));
                ring.push(1);
                read_all(&mut task).await;
                hand.advance(ms(100));
                let quiet = 0.001;
                if quiet_frame {
                    ring.frames.lock().unwrap().push_back([quiet; FRAME_LEN]);
                }
                read_all(&mut task).await;
                assert_eq!(
                    said.try_recv().unwrap(),
                    TxEvent::Sound {
                        sounding: false,
                        restarts: task.listen.restarts,
                    }
                );
                assert!(
                    ptt.handle(hand.now(), PttInput::Sound(false))
                        .contains(&PttOutput::Gate(GateCommand::Shut))
                );
                task.obey(TxCommand::Gate(GateCommand::Shut));
                assert_eq!(
                    reported(&mut said),
                    [TxEvent::GateShut {
                        limit_reached: false
                    }]
                );

                hand.advance(ms(20));
                ring.push(2);
                read_all(&mut task).await;
                let heard = record.0.lock().unwrap();
                assert_eq!(heard.len(), 1 + usize::from(quiet_frame));
                if quiet_frame {
                    let last = &heard[1];
                    assert!(last[..FADE_SAMPLES].iter().all(|&s| s == quiet));
                    assert!(last[FADE_SAMPLES..].windows(2).all(|p| p[0] > p[1]));
                    assert_eq!(last[FRAME_LEN - 1], 0.0);
                }
                assert_eq!(reported(&mut said), []);
            }
        }

        #[tokio::test]
        async fn a_zero_tail_shut_or_mute_cuts_the_open_mic_immediately() {
            for shut in [GateCommand::Shut, GateCommand::ForceShut(ShutReason::Muted)] {
                let (mut task, ring, record, mut said) = listening(0).await;
                push_onset(&ring, 1);
                read_all(&mut task).await;
                assert_eq!(reported(&mut said), [sound(true)]);
                task.obey(TxCommand::Gate(GateCommand::Open));
                ring.push(1);
                read_all(&mut task).await;
                task.obey(TxCommand::Gate(shut));
                for n in 1..=10 {
                    push_quiet(&ring, n);
                }
                push_onset(&ring, 1);
                read_all(&mut task).await;

                assert_eq!(record.heard().len(), 1);
                assert_eq!(
                    reported(&mut said),
                    [
                        TxEvent::GateShut {
                            limit_reached: false
                        },
                        sound(false),
                        sound(true)
                    ]
                );
            }
        }

        #[tokio::test]
        async fn push_to_talk_with_zero_tail_sends_nothing_after_release() {
            let (mut task, ring, record, mut said) = task(0, 100);
            task.obey(TxCommand::Gate(GateCommand::Open));
            ring.push(1);
            read_all(&mut task).await;
            task.obey(TxCommand::Gate(GateCommand::Shut));
            push_onset(&ring, 2);
            read_all(&mut task).await;

            assert_eq!(record.heard(), [1.0]);
            assert_eq!(
                reported(&mut said),
                [TxEvent::GateShut {
                    limit_reached: false
                }]
            );
        }

        #[tokio::test]
        async fn in_push_to_talk_mode_the_detector_does_not_run() {
            let (mut task, ring, _, mut said) = task(0, 100);
            for n in 0..20 {
                push_quiet(&ring, n);
            }
            ring.push(1);
            read_all(&mut task).await;
            std::thread::sleep(Duration::from_millis(120));
            read_all(&mut task).await;
            assert_eq!(reported(&mut said), []);

            // And it stops when the mode goes back to push-to-talk.
            let (mut task, ring, _, mut said) = listening(0).await;
            task.obey(TxCommand::Gate(GateCommand::TalkMode(TalkMode::PushToTalk)));
            ring.push(1);
            read_all(&mut task).await;
            assert_eq!(reported(&mut said), []);
        }

        /// The coordinator's decision on #654: a change of mode shuts the gate as a reason
        /// does, with no release tail, and no frame follows it, from an open gate or from one
        /// in its tail.
        #[tokio::test]
        async fn a_change_of_mode_cuts_the_gate_at_once_and_no_frame_follows_it() {
            for in_tail in [false, true] {
                let (mut task, ring, record, mut said) = task(100, 400);
                task.obey(TxCommand::Gate(GateCommand::Open));
                for n in 1..=3 {
                    ring.push(n);
                }
                read_all(&mut task).await;
                if in_tail {
                    task.obey(TxCommand::Gate(GateCommand::Shut));
                    assert_eq!(reported(&mut said), []);
                }
                task.obey(TxCommand::Gate(GateCommand::TalkMode(TalkMode::Open)));
                assert_eq!(
                    reported(&mut said),
                    [TxEvent::GateShut {
                        limit_reached: false
                    }],
                    "in the tail: {in_tail}"
                );
                for n in 4..=40 {
                    ring.push(n);
                }
                read_all(&mut task).await;
                assert_eq!(record.heard(), [1.0, 2.0, 3.0], "in the tail: {in_tail}");
                // Nothing is left standing: the next open opens.
                task.obey(TxCommand::Gate(GateCommand::Open));
                ring.push(41);
                read_all(&mut task).await;
                assert_eq!(record.heard().last(), Some(&0.0), "in the tail: {in_tail}");
            }
        }

        /// Once a reason ends, quiet observed from that moment is needed before an onset; the
        /// transmit limit, which ends with quiet in open mode, is the exception. A new
        /// microphone is heard from quiet too.
        #[tokio::test]
        async fn a_reason_ending_or_a_new_microphone_starts_the_detector_sounding_but_the_limit_does_not()
         {
            for reason in [
                ShutReason::Muted,
                ShutReason::Deafened,
                ShutReason::NotConnected,
                ShutReason::NoPublishGrant,
                ShutReason::NoMicrophone,
            ] {
                let (mut task, ring, _, mut said) = listening(0).await;
                task.obey(TxCommand::Gate(GateCommand::ForceShut(reason)));
                task.obey(TxCommand::Gate(GateCommand::Clear(reason)));
                // Loud straight after: no onset, however long it lasts.
                for n in 1..=30 {
                    ring.push(n);
                }
                read_all(&mut task).await;
                assert_eq!(reported(&mut said), [], "{reason:?}");
                // Quiet for the hang, then sound: the onset.
                for n in 0..10 {
                    push_quiet(&ring, n);
                }
                push_onset(&ring, 1);
                read_all(&mut task).await;
                assert_eq!(
                    reported(&mut said),
                    [sound(false), sound(true)],
                    "{reason:?}"
                );
            }

            let (mut task, ring, _, mut said) = listening(0).await;
            task.obey(TxCommand::Gate(GateCommand::ForceShut(
                ShutReason::MaxTransmit,
            )));
            task.obey(TxCommand::Gate(GateCommand::Clear(ShutReason::MaxTransmit)));
            push_onset(&ring, 1);
            read_all(&mut task).await;
            assert_eq!(reported(&mut said), [sound(true)], "the limit");

            let (mut task, ring, _, mut said) = listening(0).await;
            let another = Ring::default();
            task.obey(TxCommand::Microphone(Box::new(RingMic(another.clone()))));
            push_onset(&another, 1);
            ring.push(1);
            read_all(&mut task).await;
            assert_eq!(reported(&mut said), [], "a new microphone, loud at once");
        }

        /// A source that stops delivering counts as quiet, and the release tail, which the
        /// gate counts in frames, is cut once no frame has come for as long as it had left.
        /// On a clock moved by hand: each thing happens at the millisecond it should, and
        /// not one before, however slowly the machine runs the test (issue #957).
        #[tokio::test]
        async fn a_microphone_that_stops_delivering_counts_as_quiet_and_its_tail_is_cut() {
            let ms = Duration::from_millis;
            let hand = Hand::default();
            let (mut task, ring, record, mut said) = listening_on(50, hand.clock()).await;
            push_onset(&ring, 1);
            read_all(&mut task).await;
            assert_eq!(reported(&mut said), [sound(true)]);
            task.obey(TxCommand::Gate(GateCommand::Open));
            ring.push(2);
            read_all(&mut task).await;
            assert_eq!(record.heard(), [0.0]);

            // No frame comes. Short of the hang (100 ms) nothing is said; at it, quiet.
            hand.advance(ms(40));
            read_all(&mut task).await;
            hand.advance(ms(59));
            read_all(&mut task).await;
            assert_eq!(reported(&mut said), [], "quiet before the hang");
            hand.advance(ms(1));
            read_all(&mut task).await;
            assert_eq!(reported(&mut said), [sound(false)]);

            // The machine shuts the gate. Its tail of 50 ms, which the gate counts in frames,
            // would never run out with none coming: it is cut once it has run for 50 ms and
            // TAIL_SLACK by the clock, and not before.
            task.obey(TxCommand::Gate(GateCommand::Shut));
            assert_eq!(reported(&mut said), []);
            for _ in 0..3 {
                hand.advance(ms(10));
                read_all(&mut task).await;
            }
            hand.advance(ms(50) + TAIL_SLACK - ms(31));
            read_all(&mut task).await;
            assert_eq!(reported(&mut said), [], "the tail was cut short");
            hand.advance(ms(1));
            read_all(&mut task).await;
            assert_eq!(
                reported(&mut said),
                [TxEvent::GateShut {
                    limit_reached: false
                }]
            );
            assert!(matches!(
                task.gate.status(),
                GateStatus::Shut(GateShutReason::Cut)
            ));
            assert_eq!(record.heard(), [0.0]);
        }

        /// A source that trickles quiet frames more slowly than one every 10 ms: counted in
        /// frames (10 ms each, plus the stretch since the last), quiet comes only once
        /// 10 ms × frames + period reaches the hang, which for a period of half the hang
        /// takes hang²/40 (4 s at the default hang, 100 s at the longest). Here every 50 ms
        /// with a hang of 100: counted alone, quiet after five frames, 250 ms. Quiet comes
        /// once the hang has passed since the last sound, at the second, and the tail is cut
        /// once it has run for its length, with at most two trickled frames sent in it
        /// (counted alone, its 50 ms would be five). On a clock moved by hand, 10 ms a look
        /// as the task's pace would look, so the machine's speed changes nothing (#957).
        #[tokio::test]
        async fn a_trickle_of_quiet_frames_goes_quiet_within_the_hang_and_its_tail_is_cut() {
            let (look, trickle) = (Duration::from_millis(10), Duration::from_millis(50));
            let hand = Hand::default();
            let (mut task, ring, record, mut said) = listening_on(50, hand.clock()).await;
            push_onset(&ring, 1);
            read_all(&mut task).await;
            assert_eq!(reported(&mut said), [sound(true)]);
            task.obey(TxCommand::Gate(GateCommand::Open));
            ring.push(2);
            read_all(&mut task).await;
            assert_eq!(record.heard(), [0.0]);
            let last_sound = hand.now();

            // One quiet frame every 50 ms, looked for every 10 ms.
            let mut trickled = 0;
            let mut last_push = hand.now();
            let mut trickle_on = || {
                hand.advance(look);
                if hand.now() - last_push >= trickle {
                    push_quiet(&ring, trickled);
                    trickled += 1;
                    last_push = hand.now();
                }
            };
            let quiet = loop {
                trickle_on();
                read_all(&mut task).await;
                let now = reported(&mut said);
                if !now.is_empty() {
                    break now;
                }
                assert!(
                    hand.now() < Duration::from_secs(1),
                    "no quiet after a second"
                );
            };
            assert_eq!(quiet, [sound(false)]);
            assert_eq!(
                hand.now() - last_sound,
                Duration::from_millis(100),
                "quiet at the hang"
            );

            // The machine shuts the gate; the tail of 50 ms ends by the clock, whatever the
            // trickle.
            task.obey(TxCommand::Gate(GateCommand::Shut));
            let (heard_at_shut, shut_at) = (record.heard().len(), hand.now());
            let shut = loop {
                trickle_on();
                read_all(&mut task).await;
                let now = reported(&mut said);
                if !now.is_empty() {
                    break now;
                }
                assert!(hand.now() < Duration::from_secs(1), "the tail never ended");
            };
            assert_eq!(
                shut,
                [TxEvent::GateShut {
                    limit_reached: false
                }]
            );
            assert_eq!(hand.now() - shut_at, Duration::from_millis(50) + TAIL_SLACK);
            assert!(
                record.heard().len() <= heard_at_shut + 2,
                "{} frames in the tail",
                record.heard().len() - heard_at_shut
            );
        }

        /// Issue #654's security review, S1. Quiet and an onset that the detector reported
        /// before a reason ended, still on their way to the session when it ends, must not
        /// open the gate on that ending: the session passes on only reports made after the
        /// detector's restart. The task, the push-to-talk machine and the session's own check
        /// ([`Transmitter::send`], [`Transmitter::is_current`]) together, the session's
        /// order of work played by hand.
        #[tokio::test]
        async fn quiet_and_an_onset_on_their_way_when_a_reason_ends_do_not_open_the_gate() {
            use conch_voice_control::{LineCommand, Ptt, PttInput, PttOutput};

            /// What the session does with the machine's outputs: gate commands to the task,
            /// through the count. Says whether the machine told the gate to open.
            fn carry_out(transmitter: &mut Transmitter<Record>, outputs: Vec<PttOutput>) -> bool {
                let mut opened = false;
                for output in outputs {
                    if let PttOutput::Gate(command) = output {
                        opened |= command == GateCommand::Open;
                        transmitter.send(TxCommand::Gate(command));
                    }
                }
                opened
            }

            /// The next report of the detector's, waited for.
            async fn next_sound(transmitter: &mut Transmitter<Record>) -> (bool, u64) {
                loop {
                    let event =
                        tokio::time::timeout(Duration::from_secs(5), transmitter.events.recv())
                            .await
                            .expect("a report in time")
                            .unwrap();
                    if let TxEvent::Sound { sounding, restarts } = event {
                        return (sounding, restarts);
                    }
                }
            }

            /// Pushes the hang's worth of quiet frames, and then `loud` frames.
            fn push(ring: &Ring, quiet: usize, loud: usize) {
                for n in 0..quiet {
                    push_quiet(ring, n);
                }
                for n in 1..=loud {
                    ring.push(n);
                }
            }

            let level = level_config(-40, 100);
            let config = gate_config(0, Duration::from_secs(60));
            // Time stands still for the detector: only frames count, so a test thread the
            // machine holds up cannot make quiet come between two pushes (issue #957).
            let still = TxClock::from_fn(|| Duration::ZERO);
            let mut transmitter = spawn_with_level::<Record>(config, level, still).unwrap();
            transmitter.track_lock.reopen();
            let (ring, record) = (Ring::default(), Record::default());
            let now = || Duration::ZERO;
            let (mut ptt, first) = Ptt::with_talk_mode(Duration::from_secs(60), TalkMode::Open);
            assert!(!carry_out(&mut transmitter, first));
            transmitter.send(TxCommand::Microphone(Box::new(RingMic(ring.clone()))));
            transmitter.send(TxCommand::Attach(record.clone()));
            for input in [
                PttInput::Microphone(true),
                PttInput::PublishGrant(true),
                PttInput::Connected(true),
            ] {
                assert!(!carry_out(&mut transmitter, ptt.handle(now(), input)));
            }

            // The detector's first quiet, current, passed on.
            push(&ring, 10, 0);
            let (sounding, restarts) = next_sound(&mut transmitter).await;
            assert!(!sounding && transmitter.is_current(restarts));
            assert!(!carry_out(
                &mut transmitter,
                ptt.handle(now(), PttInput::Sound(false))
            ));

            // Muted. The microphone sounds, goes quiet and sounds again while it is: the
            // first onset is passed on (and opens nothing, muted); the quiet and the second
            // onset are still on their way when the user unmutes.
            let mute = PttInput::Line(LineCommand::Mute);
            assert!(!carry_out(&mut transmitter, ptt.handle(now(), mute)));
            push(&ring, 0, 4);
            let (sounding, restarts) = next_sound(&mut transmitter).await;
            assert!(sounding && transmitter.is_current(restarts));
            assert!(!carry_out(
                &mut transmitter,
                ptt.handle(now(), PttInput::Sound(true))
            ));
            push(&ring, 10, 4);
            let on_their_way = [
                next_sound(&mut transmitter).await,
                next_sound(&mut transmitter).await,
            ];
            assert_eq!(on_their_way.map(|(sounding, _)| sounding), [false, true]);

            // Unmuted: the clear goes to the task, which restarts the detector, before the
            // session reads the two reports.
            assert!(!carry_out(&mut transmitter, ptt.handle(now(), mute)));
            tokio::time::sleep(Duration::from_millis(20)).await;
            // What the session does with each: passed on only if current.
            let mut opened = false;
            for (sounding, restarts) in on_their_way {
                if transmitter.is_current(restarts) {
                    opened |= carry_out(
                        &mut transmitter,
                        ptt.handle(now(), PttInput::Sound(sounding)),
                    );
                }
            }
            assert!(
                !opened,
                "the reports on their way opened the gate on the unmute"
            );
            assert!(!ptt.status().transmitting);

            // Sound goes on from before the clear: nothing. Then quiet observed after the
            // restart, and an onset: that opens the gate.
            push(&ring, 0, 5);
            push(&ring, 10, 4);
            let mut opened = false;
            for _ in 0..2 {
                let (sounding, restarts) = next_sound(&mut transmitter).await;
                assert!(transmitter.is_current(restarts));
                opened |= carry_out(
                    &mut transmitter,
                    ptt.handle(now(), PttInput::Sound(sounding)),
                );
            }
            assert!(opened, "a fresh quiet and onset open the gate");
            assert!(record.heard().is_empty(), "nothing was sent before");
        }
    }

    /// A microphone that is not there: a named one that is absent.
    struct Absent;

    impl MicSource for Absent {
        fn read(&mut self, _frame: &mut Frame) -> MicRead {
            MicRead::NoMicrophone
        }
    }

    struct CloseFlag(Arc<AtomicU64>);

    impl MicSource for CloseFlag {
        fn read(&mut self, _frame: &mut Frame) -> MicRead {
            MicRead::NotYet
        }
    }

    impl Drop for CloseFlag {
        fn drop(&mut self) {
            self.0.store(1, Ordering::SeqCst);
        }
    }

    #[tokio::test]
    async fn microphone_closed_is_reported_only_after_the_source_was_dropped() {
        let dropped = Arc::new(AtomicU64::new(0));
        let mut transmitter = spawn::<Record>(gate_config(0, Duration::from_secs(60))).unwrap();
        transmitter.send(TxCommand::Microphone(Box::new(CloseFlag(Arc::clone(
            &dropped,
        )))));
        transmitter.send(TxCommand::CloseMicrophone);
        let said = tokio::time::timeout(Duration::from_secs(10), transmitter.events.recv())
            .await
            .unwrap()
            .unwrap();
        assert!(matches!(said, TxEvent::MicrophoneClosed { .. }));
        assert_eq!(dropped.load(Ordering::SeqCst), 1);
    }

    /// Issue #655. What the task says of a microphone can be on its way when the session
    /// closes it for a switch: it is then about a microphone that is gone, and is not
    /// current, whether the switch opened another or found none to open.
    #[tokio::test]
    async fn a_word_about_a_microphone_that_was_closed_is_not_current() {
        let mut transmitter = spawn::<Record>(gate_config(0, Duration::from_secs(60))).unwrap();
        transmitter.send(TxCommand::Microphone(Box::new(Absent)));
        let said = tokio::time::timeout(Duration::from_secs(10), transmitter.events.recv())
            .await
            .unwrap()
            .unwrap();
        let TxEvent::Microphone { present, changes } = said else {
            panic!("not about the microphone: {said:?}");
        };
        assert!(!present);
        assert!(transmitter.is_current_microphone(changes));

        transmitter.send(TxCommand::CloseMicrophone);
        assert!(
            !transmitter.is_current_microphone(changes),
            "about a microphone that was closed, with none in its place"
        );
        assert!(matches!(
            transmitter.events.recv().await,
            Some(TxEvent::MicrophoneClosed { .. })
        ));
        let reads = Arc::new(AtomicU64::new(0));
        transmitter.send(TxCommand::Microphone(Box::new(CountedTone(Arc::clone(
            &reads,
        )))));
        assert!(!transmitter.is_current_microphone(changes));
        // The new one is read, and is there: nothing more is said of it.
        while reads.load(Ordering::Relaxed) < 3 {
            tokio::time::sleep(Duration::from_millis(5)).await;
        }
        assert!(transmitter.events.try_recv().is_err());
    }

    /// Issue #656. A microphone a switch hands over is not taken to be there: its first read
    /// is said either way, a frame or none, once, about that microphone, so that a session
    /// that switched knows whether the new one is there before it counts it as one.
    #[tokio::test]
    async fn the_first_read_of_a_switched_microphone_is_said_whatever_it_gives() {
        let mut transmitter = spawn::<Record>(gate_config(0, Duration::from_secs(60))).unwrap();
        let next = async |transmitter: &mut Transmitter<Record>| loop {
            let said = tokio::time::timeout(Duration::from_secs(10), transmitter.events.recv())
                .await
                .unwrap()
                .unwrap();
            if let TxEvent::Microphone { present, changes } = said {
                return (present, changes);
            }
        };
        let reads = Arc::new(AtomicU64::new(0));
        transmitter.send(TxCommand::SwitchedMicrophone(Box::new(CountedTone(
            Arc::clone(&reads),
        ))));
        let (present, changes) = next(&mut transmitter).await;
        assert!(present, "a microphone that gives frames is there");
        assert!(transmitter.is_current_microphone(changes));
        while reads.load(Ordering::Relaxed) < 3 {
            tokio::time::sleep(Duration::from_millis(5)).await;
        }
        assert!(transmitter.events.try_recv().is_err(), "said once");

        transmitter.send(TxCommand::CloseMicrophone);
        assert!(matches!(
            transmitter.events.recv().await,
            Some(TxEvent::MicrophoneClosed { .. })
        ));
        transmitter.send(TxCommand::SwitchedMicrophone(Box::new(Absent)));
        let (present, changes) = next(&mut transmitter).await;
        assert!(!present, "one that gives none is not");
        assert!(transmitter.is_current_microphone(changes));
    }
}
