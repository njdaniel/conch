//! Microphones for the open microphone's tests: one that plays a script of tone and silence
//! and can stop delivering, and one whose sound the test switches on and off. Both are read
//! once every 10 ms, as a tone or a WAV file is, and number every frame in its middle
//! sample, so that a test can say which frames reached the track (`FakeSdk::middle_samples`).

use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use conch_voice::transmit::{BoxedMic, TxClock};
use conch_voice_audio::{FRAME_LEN, FRAME_MS, Frame, MicRead, MicSource};
use tokio::time::Instant;

use super::stub::Stub;
use super::{MakeMic, Rig, Setup};

/// The level of every sample of a loud frame but its tag: -12 dBFS, far above the
/// default level of -40.
const LOUD: f32 = 0.25;
/// Frame `n`'s middle sample is `n` · 10⁻⁹, which leaves
/// a quiet frame far below any level the configuration accepts (-80 dBFS).
const STEP: f64 = 1e-9;

/// The number of the frame whose middle sample is `sample`.
#[must_use]
pub fn frame_number(sample: f32) -> u64 {
    (f64::from(sample) / STEP).round() as u64
}

/// Frame `n`: a tone (here a constant level, which is all a level detector looks at) or
/// silence, told apart from every other by its middle sample. Both 5 ms fades have
/// unity gain at the midpoint, so the tag survives even on a transmission's edge.
fn numbered(n: u64, loud: bool) -> Frame {
    let mut frame = [if loud { LOUD } else { 0.0 }; FRAME_LEN];
    frame[FRAME_LEN / 2] = (n as f64 * STEP) as f32;
    frame
}

/// What a script does once it has played.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum After {
    /// Silence, for ever.
    Quiet,
    /// No more frames at all: a source that stopped delivering.
    Stop,
    /// One quiet frame each time this long has passed, and nothing between: a source that
    /// trickles.
    Trickle(Duration),
}

/// What a script has played so far, shared with the test.
#[derive(Debug, Default)]
pub struct Played {
    /// Frames delivered.
    pub frames: AtomicU64,
    /// When the last frame was delivered.
    pub last_at: Mutex<Option<Instant>>,
    /// When the last loud frame was delivered.
    pub last_loud_at: Mutex<Option<Instant>>,
    /// While set, the microphone is open and has no frame yet: the script has not begun.
    waits: AtomicBool,
}

impl Played {
    /// The script waits for [`Played::begin`], and delivers no frame before it: for a test
    /// that has something to do first, once the client has joined.
    pub fn wait(&self) {
        self.waits.store(true, Ordering::SeqCst);
    }

    /// The script plays, from its first frame.
    pub fn begin(&self) {
        self.waits.store(false, Ordering::SeqCst);
    }

    /// A clock for the transmit task (`Timings::transmit_clock`) that counts this script's
    /// frames, 10 ms each, and nothing else: by it the hang, measured since the last sound,
    /// passes at the same frame as the hang the detector counts in frames. On the real
    /// clock, a loaded machine that reads the script late makes the hang pass, by the clock,
    /// a few frames before the frames say so (issue #957); which frames are sent is then
    /// decided by the machine's load and not by the script. Not for a script that stops or
    /// trickles: what those test is the clock itself, tokio's, which such a test pauses.
    pub fn clock(self: &Arc<Self>) -> TxClock {
        let played = Arc::clone(self);
        TxClock::from_fn(move || {
            Duration::from_millis(played.frames.load(Ordering::SeqCst) * u64::from(FRAME_MS))
        })
    }
}

/// A microphone that plays `(frames, loud)` parts in order, then does as `after` says.
pub struct Script {
    parts: Vec<(u64, bool)>,
    after: After,
    played: Arc<Played>,
}

impl Script {
    /// A script, and what it has played, as a microphone for `Setup::microphone`. The
    /// script plays from its start each time the session opens a microphone.
    pub fn make(parts: &[(u64, bool)], after: After) -> (MakeMic, Arc<Played>) {
        let played = Arc::new(Played::default());
        let (parts, shared) = (parts.to_vec(), Arc::clone(&played));
        let make: MakeMic = Arc::new(move || {
            Box::new(Script {
                parts: parts.clone(),
                after,
                played: Arc::clone(&shared),
            }) as BoxedMic
        });
        (make, played)
    }

    /// Whether frame `n` is loud, or `None` past the script's end.
    fn loud(&self, n: u64) -> Option<bool> {
        let mut start = 0;
        for &(frames, loud) in &self.parts {
            if n < start + frames {
                return Some(loud);
            }
            start += frames;
        }
        None
    }
}

impl MicSource for Script {
    fn read(&mut self, frame: &mut Frame) -> MicRead {
        if self.played.waits.load(Ordering::SeqCst) {
            return MicRead::NotYet;
        }
        let n = self.played.frames.load(Ordering::SeqCst);
        let loud = match (self.loud(n), self.after) {
            (Some(loud), _) => loud,
            (None, After::Quiet) => false,
            (None, After::Stop) => return MicRead::NotYet,
            (None, After::Trickle(every)) => {
                let last = *self.played.last_at.lock().unwrap();
                if last.is_some_and(|last| last.elapsed() < every) {
                    return MicRead::NotYet;
                }
                false
            }
        };
        *frame = numbered(n, loud);
        self.played.frames.store(n + 1, Ordering::SeqCst);
        let now = Instant::now();
        *self.played.last_at.lock().unwrap() = Some(now);
        if loud {
            *self.played.last_loud_at.lock().unwrap() = Some(now);
        }
        MicRead::Ready
    }
}

/// A microphone that never stops, loud while the test says so.
pub struct Switch(Arc<Switched>);

/// The test's side of a [`Switch`].
#[derive(Debug, Default)]
pub struct Switched {
    loud: AtomicBool,
    frames: AtomicU64,
    stalled: AtomicBool,
}

impl Switched {
    /// From the next read the microphone delivers no frame (a stalled device), or again does.
    pub fn stall(&self, stalled: bool) {
        self.stalled.store(stalled, Ordering::SeqCst);
    }

    /// Loud from the next frame, or quiet.
    pub fn set(&self, loud: bool) {
        self.loud.store(loud, Ordering::SeqCst);
    }

    /// Frames read so far.
    pub fn frames(&self) -> u64 {
        self.frames.load(Ordering::SeqCst)
    }

    /// A clock for the transmit task (`Timings::transmit_clock`) that counts the frames
    /// this microphone has delivered, 10 ms each, as [`Played::clock`] does for a script:
    /// the hang measured by the clock then passes at the frame the detector counts it in,
    /// however late a loaded machine runs the task (issue #1098). Not for a test of a
    /// stalled device: what that tests is the real clock.
    pub fn clock(self: &Arc<Self>) -> TxClock {
        let switched = Arc::clone(self);
        TxClock::from_fn(move || Duration::from_millis(switched.frames() * u64::from(FRAME_MS)))
    }

    /// Waits until `count` more frames have been read: time as the level detector counts
    /// it, however late the task that reads them is.
    pub async fn frames_pass(&self, count: u64) {
        let until = self.frames() + count;
        super::until("frames read", String::new, || self.frames() >= until).await;
    }
}

impl Switch {
    /// A switch, quiet to begin with, and its handle, as a microphone for
    /// `Setup::microphone`.
    pub fn make() -> (MakeMic, Arc<Switched>) {
        let switched = Arc::new(Switched::default());
        let shared = Arc::clone(&switched);
        let make: MakeMic = Arc::new(move || Box::new(Switch(Arc::clone(&shared))) as BoxedMic);
        (make, switched)
    }
}

impl MicSource for Switch {
    fn read(&mut self, frame: &mut Frame) -> MicRead {
        if self.0.stalled.load(Ordering::SeqCst) {
            return MicRead::NotYet;
        }
        let n = self.0.frames.load(Ordering::SeqCst);
        *frame = numbered(n, self.0.loud.load(Ordering::SeqCst));
        self.0.frames.store(n + 1, Ordering::SeqCst);
        MicRead::Ready
    }
}

/// Joins as usual, and then plays the script with tokio's clock paused: time then passes
/// only when every task of the client has done what it had to do, so what is asserted of
/// frames and times is the client's doing and never a slow computer's (#3740). Joining
/// itself needs the real clock, as the join runs on a thread of its own, and an answer of
/// the stub's comes over a real socket: hence no limit on a report until the clock is real
/// again ([`script_over`]).
pub async fn play(setup: Setup, played: &Played) -> Rig {
    played.wait();
    let setup = Setup {
        report_timeout: Duration::from_secs(3600),
        ..setup
    };
    let rig = Rig::start_with(Stub::start().await, setup, |_| {}).await;
    rig.ready().await;
    tokio::time::pause();
    played.begin();
    rig
}

/// Waits until the script has played `frames` and nothing is being sent any more, and lets
/// time be real again.
pub async fn script_over(rig: &Rig, played: &Played, frames: u64) {
    rig.until("the end of the script", |rig| {
        played.frames.load(Ordering::SeqCst) >= frames && rig.own()["transmitting"] == false
    })
    .await;
    tokio::time::resume();
}

/// The numbers of the scripted frames the track was handed, in order.
pub fn sent(rig: &Rig) -> Vec<u64> {
    rig.sdk
        .middle_samples()
        .into_iter()
        .map(frame_number)
        .collect()
}

/// The openings the frames handed over make up, as the numbers of the first and the last
/// frame of each: a frame that is missing within one would make two of it.
pub fn openings(rig: &Rig) -> Vec<(u64, u64)> {
    sent(rig)
        .chunk_by(|one, next| one + 1 == *next)
        .map(|opening| (opening[0], opening[opening.len() - 1]))
        .collect()
}
