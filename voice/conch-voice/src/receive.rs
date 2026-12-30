//! The mix task: every remote speaker's audio, through a jitter buffer each, added into one
//! frame per tick for the sink (`docs/design/conch-voice.md` §3).
//!
//! Each time a frame is due it takes what has arrived from each speaker into that speaker's
//! jitter buffer, pops one frame from each buffer, adds them, and plays the result. The
//! client's own audio is never among them: LiveKit does not send a participant its own
//! track, and the session loop refuses a track under its own identity besides.
//!
//! What makes a frame due is the sink (`pace.rs`): the PipeWire speakers say how many frames
//! their ring is short of its target fill, so the sound card's clock sets the pace and a late
//! look mixes several frames; a sink with no clock is given one every 10 ms.
//!
//! The sink is whatever the caller opened: the PipeWire speakers, or with `--sink` the
//! [`conch_voice_audio::CountingSink`], which plays nothing and keeps no audio. It is given the mix and
//! nothing else. It can be replaced while the task runs ([`MixCommand::Speakers`], a switch of
//! the speakers inside a session: `docs/design/tui-voice.md` §20.5): the old one is dropped,
//! which closes its stream, and the mix goes to the new one only. The task says whether the
//! speakers it plays to are playing ([`Playing`]), so that the session can tell its owner.
//! With `audio.echo_cancellation` on (issue #186) what the speakers send to the room is handed
//! to the echo canceller as its reference ([`crate::echo`]), so that it can take that audio
//! out of what the microphone captures. The speakers say what that is
//! ([`Speakers::play_heard`], [`Speakers::heard`]): speakers that play what they are given at
//! once say so as they are given it (silence while they are not playing); the PipeWire
//! speakers say what their stream has taken from their ring, and the silence it played when
//! the ring ran short, so a frame they dropped is never in the reference and what they had
//! queued when they are replaced is not either. The reference goes to the canceller through
//! a queue this task never waits on ([`EchoReference`]).
//! Each person's voice is played as loud as the owner said ([`MixCommand::SetVolumes`], issue
//! #3576): the gain is applied to their frame before it is added, so what the speakers play
//! and what the canceller is told they played are the same frames. In a session whose owner
//! says volumes nobody is mixed until it has said them all.
//! What `--json` reports as `stats` is counted and
//! measured by this task, per speaker and for the mix, and what this task keeps per speaker
//! has a bound: a speaker is kept while a track of theirs is mixed, and the last
//! [`DEPARTED_KEPT`] who left are kept until the next report, so that their last interval
//! is still reported. (The sink could also count per speaker, but it would keep a counter
//! for every identity it was ever shown, and nothing reads them.)

use std::collections::{BTreeMap, VecDeque};
use std::time::Duration;

use conch_voice_api::SetVolumesV6;
use conch_voice_audio::{
    AudioError, CountingSink, Frame, Gain, JitterBuffer, Mixer, Pacing, Popped, SILENCE,
    SignalMeter, SpeakerSink, Volumes,
};
use tokio::sync::mpsc;

use crate::echo::EchoReference;
use crate::pace::Pace;

/// The most frames one look mixes for a sink paced by its ring. A sink asks for what its
/// ring is short of, which is a few frames; this keeps a sink that asked for more from
/// holding the task, and the commands behind it, for long.
const MAX_PER_LOOK: usize = 16;

/// A frame counts as audible at or above this RMS: -60 dB of full scale. What a receiver
/// makes up when nothing arrives (comfort noise, the tail of concealment) is below it; a
/// test tone at a quarter of full scale is far above.
pub const AUDIBLE_RMS: f32 = 1e-3;

/// How many speakers who have left are kept for the next report. Reports are asked for
/// only with `--json`; without this bound a client that is never asked would keep an entry
/// for everyone who was ever in the room.
pub const DEPARTED_KEPT: usize = 64;

/// Something for the mix task to do.
pub enum MixCommand {
    /// A remote track was subscribed to: give it a jitter buffer and mix it.
    Add {
        /// The participant, as `p<principal id>`.
        speaker: String,
        /// The principal whose voice it is, for their volume; `None` for audio that is no
        /// person's voice (the sound of a screen share).
        voice: Option<i64>,
        /// The track's id.
        track: String,
        /// The track's audio as it arrives.
        frames: mpsc::Receiver<Frame>,
    },
    /// A track is gone.
    Remove {
        /// The track's id.
        track: String,
    },
    /// The connection is over: every track is gone.
    Clear,
    /// How loud each person is played from now on, in place of what was kept. It holds
    /// whatever tracks and connections come and go.
    Volumes(Volumes),
    /// A `set_volumes` of the owner's: the people it names, the others keeping theirs.
    SetVolumes(SetVolumesV6),
    /// The user deafened or undeafened: while deafened the mix is silence.
    Deafen(bool),
    /// The speakers to play to from now on. The ones played to until now are dropped, which
    /// closes their stream: nothing is played to them after this. Sent through
    /// [`Receiver::replace_speakers`], which counts it.
    Speakers(BoxedSink),
    /// Report what was received since the last report.
    Stats,
}

/// What was measured of one stream of frames since the last report.
#[derive(Debug, Clone, PartialEq)]
pub struct Measured {
    /// Frames, silent ones included.
    pub frames: u64,
    /// Frames at or above [`AUDIBLE_RMS`].
    pub audible_frames: u64,
    /// The RMS level of all of them, where full scale is 1.
    pub rms: f32,
    /// The strongest of the frequencies the sink was told to look for, if one stood out.
    pub dominant_hz: Option<f32>,
}

/// What was received from one speaker.
#[derive(Debug, Clone, PartialEq)]
pub struct SpeakerStats {
    /// The participant, as `p<principal id>`.
    pub speaker: String,
    /// Since the last report.
    pub window: Measured,
    /// Frames since the client started.
    pub frames_total: u64,
    /// Audible frames since the client started.
    pub audible_frames_total: u64,
}

/// One report: every speaker heard from, and the mix that was played.
#[derive(Debug, Clone, PartialEq)]
pub struct MixStats {
    /// One entry per speaker, in name order.
    pub speakers: Vec<SpeakerStats>,
    /// The mix handed to the sink.
    pub mix: Measured,
}

/// The task's word on the speakers it plays to: whether they are playing. Said when that
/// changes, and whenever the speakers are replaced.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Playing {
    /// Whether what is played is heard: the speakers are there and their stream is up.
    pub playing: bool,
    /// How many times the speakers had been replaced when this was said.
    pub replaced: u64,
}

/// The handle on a running mix task.
pub struct Receiver {
    /// Commands for the task. Speakers are replaced through [`Receiver::replace_speakers`],
    /// which counts the replacement; one sent here directly is not counted.
    pub commands: mpsc::UnboundedSender<MixCommand>,
    /// The answer to each [`MixCommand::Stats`].
    pub stats: mpsc::UnboundedReceiver<MixStats>,
    /// Whether the speakers are playing, when it changes.
    pub playing: mpsc::UnboundedReceiver<Playing>,
    /// Replacements of the speakers sent through [`Receiver::replace_speakers`].
    replaced: u64,
}

impl Receiver {
    /// Plays to `speakers` from now on, and drops the speakers played to until now.
    pub fn replace_speakers(&mut self, speakers: BoxedSink) {
        self.replaced += 1;
        // If the task is gone the session is ending; there is nothing to play.
        let _ = self.commands.send(MixCommand::Speakers(speakers));
    }

    /// Whether `said` is about the speakers played to now: made after the task took the last
    /// replacement sent. One made before it is about speakers that are gone, and can be on
    /// its way when they are replaced.
    #[must_use]
    pub fn is_current(&self, said: Playing) -> bool {
        said.replaced == self.replaced
    }
}

/// What the mix task plays to: a sink that can say whether it is heard.
pub trait Speakers: SpeakerSink {
    /// Whether what is played is heard now: the speakers are there and their stream is up.
    /// A sink that plays nowhere real (the counting sink) is always playing.
    fn playing(&self) -> bool {
        true
    }

    /// Plays `frame`, as [`SpeakerSink::play`] does, and hands `heard` what has reached the
    /// room since: the echo canceller's reference (issue #186). Called in place of `play`
    /// only while echo cancellation is on. The default is for speakers that play what they
    /// are given at once: the frame, while they are playing, and silence, which is what they
    /// play, while they are not. Speakers with a queue of their own hand on nothing here and
    /// say it in [`Self::heard`] once it has been played.
    fn play_heard(&mut self, frame: &Frame, heard: &mut dyn FnMut(&Frame)) {
        self.play(frame);
        heard(if self.playing() { frame } else { &SILENCE });
    }

    /// Hands `heard`, in order, what has reached the room since it was last asked, of frames
    /// given to [`Self::play_heard`] before. Asked once each time the task looks, and once
    /// more before the speakers are replaced. The default: nothing, `play_heard` said it all.
    fn heard(&mut self, _heard: &mut dyn FnMut(&Frame)) {}
}

impl Speakers for CountingSink {}

/// The wait before trying to open speakers again. It starts at one second and doubles
/// after each failed retry, up to ten seconds.
pub(crate) fn speaker_retry_wait(failed_retries: u32) -> Duration {
    Duration::from_secs((1 << failed_retries.min(4)).min(10))
}

/// What the mix is played to while there is no stream for the chosen speakers: nothing.
/// A frame is still mixed every 10 ms and dropped, so that each speaker's jitter buffer
/// is drained as it would be by speakers that are there.
#[derive(Debug, Default, Clone, Copy)]
pub struct NoSpeakers;

impl SpeakerSink for NoSpeakers {
    fn play(&mut self, _frame: &Frame) {}
}

impl Speakers for NoSpeakers {
    fn playing(&self) -> bool {
        false
    }
}

/// A meter over one reporting interval, with the count the meter itself does not keep.
struct Window {
    meter: SignalMeter,
    audible: u64,
}

impl Window {
    fn push(&mut self, frame: &Frame) -> bool {
        self.meter.push(frame);
        let audible = is_audible(frame);
        if audible {
            self.audible += 1;
        }
        audible
    }

    /// What was measured, leaving the window empty for the next interval.
    fn take(&mut self, blank: &SignalMeter) -> Measured {
        let measured = Measured {
            frames: self.meter.frames(),
            audible_frames: self.audible,
            rms: self.meter.rms(),
            dominant_hz: self.meter.dominant(),
        };
        self.meter = blank.clone();
        self.audible = 0;
        measured
    }
}

/// Takes a `set_volumes` into what is kept.
pub(crate) fn apply_volumes(volumes: &mut Volumes, set: &SetVolumesV6) {
    let people = set
        .volumes
        .iter()
        .map(|volume| (volume.principal_id, volume.volume_percent));
    volumes.set(people, set.more);
}

fn is_audible(frame: &Frame) -> bool {
    let energy: f32 = frame.iter().map(|sample| sample * sample).sum();
    (energy / frame.len() as f32).sqrt() >= AUDIBLE_RMS
}

/// One subscribed track.
struct Slot {
    speaker: String,
    voice: Option<i64>,
    gain: Gain,
    frames: mpsc::Receiver<Frame>,
    jitter: JitterBuffer,
}

/// What one speaker has sent, over every track of theirs.
struct Heard {
    window: Window,
    frames_total: u64,
    audible_total: u64,
}

struct Task {
    commands: mpsc::UnboundedReceiver<MixCommand>,
    stats: mpsc::UnboundedSender<MixStats>,
    playing_tx: mpsc::UnboundedSender<Playing>,
    /// By track id.
    slots: BTreeMap<String, Slot>,
    /// By speaker: everyone with a track in `slots`, and those in `departed`.
    heard: BTreeMap<String, Heard>,
    /// Speakers in `heard` whose last track is gone, in the order they left. Never more
    /// than [`DEPARTED_KEPT`]: the one who left longest ago is forgotten for the next.
    departed: VecDeque<String>,
    mixer: Mixer,
    volumes: Volumes,
    sink: BoxedSink,
    /// What makes a frame due: the sink's pace.
    pace: Pace,
    /// Whether the sink was playing when last looked at.
    playing: bool,
    /// How many times the sink has been replaced.
    replaced: u64,
    mix_window: Window,
    /// A meter that has measured nothing, copied for each new window.
    blank: SignalMeter,
    /// The echo canceller's reference, with `audio.echo_cancellation` on: given what the
    /// speakers say reached the room. Never waited on.
    echo: Option<EchoReference>,
}

/// Speakers that can be moved into the task.
pub type BoxedSink = Box<dyn Speakers + Send>;

/// Starts the mix task, playing to `sink`. What the reports measure is measured by the task
/// itself, looking for `tones`.
///
/// # Errors
///
/// [`AudioError::InvalidSetting`] if the meter refuses the tones (see
/// [`SignalMeter::new`]).
pub fn spawn(tones: &[f32], sink: BoxedSink) -> Result<Receiver, AudioError> {
    spawn_with_echo(tones, sink, None)
}

/// As [`spawn`], handing what the speakers say reached the room to `echo` as well, the echo
/// canceller's reference (`audio.echo_cancellation`, issue #186).
///
/// # Errors
///
/// As [`spawn`].
pub fn spawn_with_echo(
    tones: &[f32],
    sink: BoxedSink,
    echo: Option<EchoReference>,
) -> Result<Receiver, AudioError> {
    let blank = SignalMeter::new(tones)?;
    let (commands, command_rx) = mpsc::unbounded_channel();
    let (stats_tx, stats) = mpsc::unbounded_channel();
    let (playing_tx, playing) = mpsc::unbounded_channel();
    let task = Task {
        commands: command_rx,
        stats: stats_tx,
        playing_tx,
        slots: BTreeMap::new(),
        heard: BTreeMap::new(),
        departed: VecDeque::new(),
        mixer: Mixer::new(),
        volumes: Volumes::as_sent(),
        pace: Pace::new(sink.pacing()),
        playing: sink.playing(),
        replaced: 0,
        sink,
        mix_window: Window {
            meter: blank.clone(),
            audible: 0,
        },
        blank,
        echo,
    };
    tokio::spawn(task.run());
    Ok(Receiver {
        commands,
        stats,
        playing,
        replaced: 0,
    })
}

impl Task {
    async fn run(mut self) {
        // What wakes this loop is the sink's pace (`pace.rs`). A sink on the sound card's
        // clock is looked at often and asked how many frames its ring is short of its
        // target fill; a late look mixes that many and drops none. A sink with no clock
        // (the counting sink) is given one frame every 10 ms.
        loop {
            tokio::select! {
                biased;
                command = self.commands.recv() => match command {
                    Some(command) => self.obey(command),
                    None => return,
                },
                () = self.pace.wait() => self.tick(),
            }
        }
    }

    /// One wake-up: a frame for a sink paced by a timer, and for one paced by its ring as
    /// many as it says it wants. And whether the sink is playing, if that changed.
    fn tick(&mut self) {
        let frames = match self.pace.pacing() {
            Pacing::Timer => 1,
            Pacing::Ring => self.sink.frames_wanted().min(MAX_PER_LOOK),
        };
        for _ in 0..frames {
            self.mix();
        }
        self.heard();
        let playing = self.sink.playing();
        if playing != self.playing {
            self.playing = playing;
            self.say_playing();
        }
    }

    fn say_playing(&self) {
        // If nobody is listening the session is over.
        let _ = self.playing_tx.send(Playing {
            playing: self.playing,
            replaced: self.replaced,
        });
    }

    fn obey(&mut self, command: MixCommand) {
        match command {
            MixCommand::Add {
                speaker,
                voice,
                track,
                frames,
            } => {
                // A speaker who had left is back, and is no longer one to forget.
                self.departed.retain(|name| *name != speaker);
                let slot = Slot {
                    speaker,
                    voice,
                    gain: Gain::new(self.volumes.gain(voice)),
                    frames,
                    jitter: JitterBuffer::new(),
                };
                if let Some(replaced) = self.slots.insert(track, slot) {
                    self.left(replaced.speaker);
                }
            }
            MixCommand::Remove { track } => {
                if let Some(slot) = self.slots.remove(&track) {
                    self.left(slot.speaker);
                }
            }
            MixCommand::Clear => {
                for (_, slot) in std::mem::take(&mut self.slots) {
                    self.left(slot.speaker);
                }
            }
            MixCommand::Volumes(volumes) => self.volumes = volumes,
            MixCommand::SetVolumes(set) => apply_volumes(&mut self.volumes, &set),
            MixCommand::Deafen(deafened) => self.mixer.set_deafened(deafened),
            MixCommand::Speakers(sink) => {
                // What the old speakers played since the last look is the canceller's too;
                // what they had queued and not played never reaches the room, nor it.
                self.heard();
                // The old speakers are dropped here, which closes their stream; the mix goes
                // to the new ones only, at their pace.
                self.pace = Pace::new(sink.pacing());
                self.sink = sink;
                self.replaced += 1;
                self.playing = self.sink.playing();
                self.say_playing();
            }
            MixCommand::Stats => self.report(),
        }
    }

    /// A track of `speaker`'s is gone. If it was their last, what was heard from them is
    /// kept for the next report, unless [`DEPARTED_KEPT`] others left after them first.
    fn left(&mut self, speaker: String) {
        let still_here = self.slots.values().any(|slot| slot.speaker == speaker);
        if still_here || !self.heard.contains_key(&speaker) || self.departed.contains(&speaker) {
            return;
        }
        self.departed.push_back(speaker);
        while self.departed.len() > DEPARTED_KEPT {
            if let Some(forgotten) = self.departed.pop_front() {
                self.heard.remove(&forgotten);
            }
        }
    }

    /// One tick: what arrived goes into the jitter buffers, and one frame from each comes
    /// out, is added, and is played.
    fn mix(&mut self) {
        let mut frame = SILENCE;
        for slot in self.slots.values_mut() {
            while let Ok(arrived) = slot.frames.try_recv() {
                let heard = self
                    .heard
                    .entry(slot.speaker.clone())
                    .or_insert_with(|| Heard {
                        window: Window {
                            meter: self.blank.clone(),
                            audible: 0,
                        },
                        frames_total: 0,
                        audible_total: 0,
                    });
                heard.frames_total += 1;
                if heard.window.push(&arrived) {
                    heard.audible_total += 1;
                }
                slot.jitter.push(&arrived);
            }
            // Before the mix, so that the speakers and the canceller's reference below are
            // given the same thing: the person as loud as they are played.
            let target = self.volumes.gain(slot.voice);
            if slot.jitter.pop(&mut frame) == Popped::Audio {
                slot.gain.apply(&mut frame, target);
                self.mixer.add(&frame);
            } else {
                slot.gain.skip(target);
            }
        }
        self.mixer.finish(&mut frame);
        match &self.echo {
            // What reaches the room is what the microphone can pick up again: the speakers
            // say what that is, now or once they have played it ([`Speakers::play_heard`]).
            Some(echo) => self
                .sink
                .play_heard(&frame, &mut |heard| echo.played(heard)),
            None => self.sink.play(&frame),
        }
        self.mix_window.push(&frame);
    }

    /// With echo cancellation on, what the speakers have played since they were last asked
    /// goes to the canceller ([`Speakers::heard`]).
    fn heard(&mut self) {
        if let Some(echo) = &self.echo {
            self.sink.heard(&mut |heard| echo.played(heard));
        }
    }

    fn report(&mut self) {
        let speakers = self
            .heard
            .iter_mut()
            .map(|(speaker, heard)| SpeakerStats {
                speaker: speaker.clone(),
                window: heard.window.take(&self.blank),
                frames_total: heard.frames_total,
                audible_frames_total: heard.audible_total,
            })
            .collect();
        let mix = self.mix_window.take(&self.blank);
        // A speaker who has left is reported once more, with what arrived last, and then
        // no longer.
        for speaker in self.departed.drain(..) {
            self.heard.remove(&speaker);
        }
        let _ = self.stats.send(MixStats { speakers, mix });
    }
}

#[cfg(test)]
mod tests {
    use std::sync::Arc;
    use std::sync::atomic::{AtomicBool, AtomicU64, AtomicUsize, Ordering};
    use std::time::Duration;

    use conch_voice_audio::CountingSink;

    use super::*;

    /// A sink on a clock of its own: it plays what the test says it wants, and says how
    /// many frames it was given.
    struct WantingSink {
        wanted: Arc<AtomicUsize>,
        played: Arc<AtomicU64>,
    }

    impl SpeakerSink for WantingSink {
        fn play(&mut self, _frame: &Frame) {
            self.played.fetch_add(1, Ordering::Relaxed);
        }

        fn pacing(&self) -> Pacing {
            Pacing::Ring
        }

        fn frames_wanted(&mut self) -> usize {
            self.wanted.swap(0, Ordering::Relaxed)
        }
    }

    impl Speakers for WantingSink {}

    /// A sink with no clock, which says only how many frames it was given.
    struct TimedSink(Arc<AtomicU64>);

    impl SpeakerSink for TimedSink {
        fn play(&mut self, _frame: &Frame) {
            self.0.fetch_add(1, Ordering::Relaxed);
        }
    }

    impl Speakers for TimedSink {}

    #[tokio::test]
    async fn a_sink_on_the_cards_clock_is_given_what_it_wants_when_it_wants_it_and_no_more() {
        let (wanted, played) = (Arc::new(AtomicUsize::new(0)), Arc::new(AtomicU64::new(0)));
        let sink = WantingSink {
            wanted: Arc::clone(&wanted),
            played: Arc::clone(&played),
        };
        let _receiver = spawn(&[440.0], Box::new(sink)).unwrap();
        // Nothing is wanted: nothing is mixed, however long the task looks.
        tokio::time::sleep(Duration::from_millis(60)).await;
        assert_eq!(played.load(Ordering::Relaxed), 0);

        // A late look is owed five frames: all five, at once, well inside the 50 ms a
        // timer of 10 ms would need.
        wanted.store(5, Ordering::Relaxed);
        tokio::time::sleep(Duration::from_millis(30)).await;
        assert_eq!(played.load(Ordering::Relaxed), 5);

        // And a sink that asks for far more gets a bounded burst from the one look that
        // hears it ask (this sink asks once: `frames_wanted` takes what it wanted).
        wanted.store(1_000, Ordering::Relaxed);
        tokio::time::sleep(Duration::from_millis(60)).await;
        assert_eq!(played.load(Ordering::Relaxed), 5 + MAX_PER_LOOK as u64);
    }

    /// One frame per tick, from the first tick at once. Counted against the clock, not
    /// against a window of 200 ms: a loaded machine that runs the task late delivers fewer
    /// frames in a window (issue #1098), but never more than one per tick since the task
    /// began, and never fewer than it takes to reach the count asked for, which is waited
    /// for rather than slept for.
    #[tokio::test]
    async fn a_sink_with_no_clock_is_given_a_frame_every_tick() {
        const WANTED: u64 = 10;
        let played = Arc::new(AtomicU64::new(0));
        let began = tokio::time::Instant::now();
        let _receiver = spawn(&[440.0], Box::new(TimedSink(Arc::clone(&played)))).unwrap();
        while played.load(Ordering::Relaxed) < WANTED {
            assert!(
                began.elapsed() < Duration::from_secs(30),
                "{} frames in 30 s",
                played.load(Ordering::Relaxed)
            );
            tokio::time::sleep(Duration::from_millis(1)).await;
        }
        // Read before the clock is, so the clock can only be later: a frame is never early.
        let n = played.load(Ordering::Relaxed);
        let ticks = 1 + began.elapsed().as_millis() / u128::from(conch_voice_audio::FRAME_MS);
        assert!(
            u128::from(n) <= ticks,
            "{n} frames in {:?}: more than one a tick",
            began.elapsed()
        );
    }

    fn counting(tones: &[f32]) -> BoxedSink {
        Box::new(CountingSink::new(tones).unwrap())
    }

    /// One frame that is not silence.
    fn loud() -> Frame {
        [0.25; conch_voice_audio::FRAME_LEN]
    }

    /// Waits until the mix task has taken every frame that was sent on these.
    async fn taken<'a>(senders: impl IntoIterator<Item = &'a mpsc::Sender<Frame>> + Clone) {
        let deadline = tokio::time::Instant::now() + Duration::from_secs(10);
        while senders
            .clone()
            .into_iter()
            .any(|frames| frames.capacity() < frames.max_capacity())
        {
            assert!(
                tokio::time::Instant::now() < deadline,
                "frames were not taken"
            );
            tokio::time::sleep(Duration::from_millis(2)).await;
        }
    }

    async fn report(receiver: &mut Receiver) -> MixStats {
        assert!(receiver.commands.send(MixCommand::Stats).is_ok());
        tokio::time::timeout(Duration::from_secs(10), receiver.stats.recv())
            .await
            .expect("a report")
            .expect("the mix task is running")
    }

    /// Without `--json` nobody ever asks for a report. Speakers come and go all the same,
    /// and what is kept of those who went has a bound.
    #[tokio::test]
    async fn speakers_who_came_and_went_are_forgotten_though_no_report_is_ever_asked_for() {
        let mut receiver = spawn(&[440.0], counting(&[440.0])).unwrap();
        let rounds = 8;
        let each = 50;
        for round in 0..rounds {
            let mut tracks = Vec::new();
            for n in 0..each {
                let (frames, received) = mpsc::channel(4);
                frames.try_send(loud()).unwrap();
                let track = format!("TR_{round}_{n}");
                let add = MixCommand::Add {
                    speaker: format!("p{}", round * each + n),
                    voice: None,
                    track: track.clone(),
                    frames: received,
                };
                assert!(receiver.commands.send(add).is_ok());
                tracks.push((track, frames));
            }
            // Every one of them is heard from, so every one has an entry to forget.
            taken(tracks.iter().map(|(_, frames)| frames)).await;
            if round % 2 == 0 {
                for (track, _) in &tracks {
                    let remove = MixCommand::Remove {
                        track: track.clone(),
                    };
                    assert!(receiver.commands.send(remove).is_ok());
                }
            } else {
                // As when the connection ends.
                assert!(receiver.commands.send(MixCommand::Clear).is_ok());
            }
        }

        // Four hundred speakers were heard from. The one report asked for now shows what
        // was kept: the last sixty-four to leave, and nobody else.
        let stats = report(&mut receiver).await;
        assert_eq!(stats.speakers.len(), DEPARTED_KEPT);
        for speaker in &stats.speakers {
            let id: usize = speaker.speaker[1..].parse().unwrap();
            assert!(
                id >= rounds * each - DEPARTED_KEPT,
                "{} was kept",
                speaker.speaker
            );
            assert_eq!(speaker.frames_total, 1);
            assert_eq!(speaker.audible_frames_total, 1);
        }
        // And once reported, they are gone too.
        assert_eq!(report(&mut receiver).await.speakers, []);
    }

    #[tokio::test]
    async fn a_speaker_who_left_is_reported_once_more_and_one_who_came_back_is_kept() {
        let mut receiver = spawn(&[440.0], counting(&[440.0])).unwrap();
        let mut held = Vec::new();
        for (speaker, track) in [("p3", "TR_a"), ("p4", "TR_b"), ("p4", "TR_c")] {
            let (frames, received) = mpsc::channel(4);
            frames.try_send(loud()).unwrap();
            let add = MixCommand::Add {
                speaker: speaker.to_owned(),
                voice: None,
                track: track.to_owned(),
                frames: received,
            };
            assert!(receiver.commands.send(add).is_ok());
            held.push(frames);
        }
        taken(&held).await;
        // p3 leaves; p4 loses one of two tracks and is still there.
        for track in ["TR_a", "TR_b"] {
            let remove = MixCommand::Remove {
                track: track.to_owned(),
            };
            assert!(receiver.commands.send(remove).is_ok());
        }
        let names = |stats: &MixStats| -> Vec<String> {
            stats.speakers.iter().map(|s| s.speaker.clone()).collect()
        };
        let first = report(&mut receiver).await;
        assert_eq!(names(&first), ["p3", "p4"], "the one who left, once more");
        assert_eq!(first.speakers[1].frames_total, 2);
        let second = report(&mut receiver).await;
        assert_eq!(names(&second), ["p4"]);

        // p4 leaves and comes back before the next report: kept, with what was counted.
        let remove = MixCommand::Remove {
            track: "TR_c".to_owned(),
        };
        assert!(receiver.commands.send(remove).is_ok());
        let (frames, received) = mpsc::channel(4);
        frames.try_send(loud()).unwrap();
        let add = MixCommand::Add {
            speaker: "p4".to_owned(),
            voice: None,
            track: "TR_d".to_owned(),
            frames: received,
        };
        assert!(receiver.commands.send(add).is_ok());
        taken([&frames]).await;
        let third = report(&mut receiver).await;
        let fourth = report(&mut receiver).await;
        assert_eq!(names(&third), ["p4"]);
        assert_eq!(names(&fourth), ["p4"], "back, so not forgotten");
        assert_eq!(fourth.speakers[0].frames_total, 3);
        drop(held);
    }

    /// Speakers for the tests of a switch, as the test sees them: how many audible frames
    /// were played to them, whether they say they are playing, and whether they were dropped.
    #[derive(Clone, Default)]
    struct Played {
        audible: Arc<AtomicU64>,
        playing: Arc<AtomicBool>,
        dropped: Arc<AtomicU64>,
    }

    impl Played {
        fn playing() -> Self {
            let heard = Self::default();
            heard.playing.store(true, Ordering::SeqCst);
            heard
        }

        fn sink(&self) -> BoxedSink {
            Box::new(PlayedSink(self.clone()))
        }

        fn audible(&self) -> u64 {
            self.audible.load(Ordering::SeqCst)
        }

        fn dropped(&self) -> u64 {
            self.dropped.load(Ordering::SeqCst)
        }
    }

    struct PlayedSink(Played);

    impl SpeakerSink for PlayedSink {
        fn play(&mut self, frame: &Frame) {
            if is_audible(frame) {
                self.0.audible.fetch_add(1, Ordering::SeqCst);
            }
        }
    }

    impl Speakers for PlayedSink {
        fn playing(&self) -> bool {
            self.0.playing.load(Ordering::SeqCst)
        }
    }

    impl Drop for PlayedSink {
        fn drop(&mut self) {
            self.0.dropped.fetch_add(1, Ordering::SeqCst);
        }
    }

    async fn until(what: &str, met: impl Fn() -> bool) {
        let deadline = tokio::time::Instant::now() + Duration::from_secs(10);
        while !met() {
            assert!(tokio::time::Instant::now() < deadline, "timed out: {what}");
            tokio::time::sleep(Duration::from_millis(2)).await;
        }
    }

    async fn next_word(receiver: &mut Receiver) -> Playing {
        tokio::time::timeout(Duration::from_secs(10), receiver.playing.recv())
            .await
            .expect("a word on the speakers")
            .expect("the mix task is running")
    }

    fn add(receiver: &Receiver, capacity: usize) -> mpsc::Sender<Frame> {
        let (frames, received) = mpsc::channel(capacity);
        let add = MixCommand::Add {
            speaker: "p3".to_owned(),
            voice: None,
            track: "TR_a".to_owned(),
            frames: received,
        };
        assert!(receiver.commands.send(add).is_ok());
        frames
    }

    /// Issue #655: replaced speakers are dropped, which closes a real stream, and what is
    /// heard after the switch is played to the new speakers only.
    #[tokio::test]
    async fn replaced_speakers_are_dropped_and_the_mix_goes_to_the_new_ones_only() {
        let (old, new) = (Played::playing(), Played::playing());
        let mut receiver = spawn(&[440.0], old.sink()).unwrap();
        let frames = add(&receiver, 64);
        for _ in 0..10 {
            frames.send(loud()).await.unwrap();
        }
        until("the old speakers to play the speaker", || old.audible() > 0).await;

        receiver.replace_speakers(new.sink());
        until("the old speakers to be dropped", || old.dropped() == 1).await;
        let heard_before = old.audible();
        for _ in 0..10 {
            frames.send(loud()).await.unwrap();
        }
        until("the new speakers to play the speaker", || new.audible() > 0).await;
        assert_eq!(
            old.audible(),
            heard_before,
            "nothing more reached the old ones"
        );
        assert_eq!(new.dropped(), 0);
    }

    /// The task says when the speakers stop or start playing, and whenever they are
    /// replaced; a word made before a replacement is about speakers that are gone.
    #[tokio::test]
    async fn the_task_says_whether_the_speakers_play_and_a_word_about_replaced_ones_is_stale() {
        let first = Played::playing();
        let mut receiver = spawn(&[440.0], first.sink()).unwrap();
        // Unplugged.
        first.playing.store(false, Ordering::SeqCst);
        let said = next_word(&mut receiver).await;
        let not_playing = |replaced| Playing {
            playing: false,
            replaced,
        };
        assert_eq!(said, not_playing(0));
        assert!(receiver.is_current(said));

        // Replaced by speakers that are not there: never by any others.
        let absent = Played::default();
        receiver.replace_speakers(absent.sink());
        assert!(!receiver.is_current(said), "about speakers that are gone");
        let said = next_word(&mut receiver).await;
        assert_eq!(said, not_playing(1));
        assert!(receiver.is_current(said));
        // They appear: they play.
        absent.playing.store(true, Ordering::SeqCst);
        let playing = Playing {
            playing: true,
            replaced: 1,
        };
        assert_eq!(next_word(&mut receiver).await, playing);
    }

    /// Speakers that could not be opened are none: never playing, and each speaker's audio
    /// is still taken, so that nothing piles up for them.
    #[tokio::test]
    async fn with_no_speakers_nothing_plays_and_what_arrives_is_still_taken() {
        let old = Played::playing();
        let mut receiver = spawn(&[440.0], old.sink()).unwrap();
        receiver.replace_speakers(Box::new(NoSpeakers));
        let said = next_word(&mut receiver).await;
        assert!(!said.playing && receiver.is_current(said));
        until("the old speakers to be dropped", || old.dropped() == 1).await;
        let frames = add(&receiver, 4);
        for _ in 0..20 {
            frames.send(loud()).await.unwrap();
        }
        taken([&frames]).await;
        assert_eq!(old.audible(), 0);
    }

    /// What the echo canceller was given, so far.
    struct Reference(mpsc::Receiver<Frame>, Vec<Frame>);

    impl Reference {
        fn spawn(sink: BoxedSink) -> (Receiver, Self) {
            let (reference, received) = EchoReference::for_test(1_024);
            let receiver = spawn_with_echo(&[440.0], sink, Some(reference)).unwrap();
            (receiver, Self(received, Vec::new()))
        }

        fn given(&mut self) -> &[Frame] {
            while let Ok(frame) = self.0.try_recv() {
                self.1.push(frame);
            }
            &self.1
        }

        async fn until(&mut self, what: &str, count: usize) {
            let deadline = tokio::time::Instant::now() + Duration::from_secs(10);
            while self.given().len() < count {
                assert!(tokio::time::Instant::now() < deadline, "timed out: {what}");
                tokio::time::sleep(Duration::from_millis(2)).await;
            }
        }
    }

    /// Speakers with a queue of their own, like the PipeWire ones: what they are given is
    /// queued while they are playing and dropped while they are not, and is heard only once
    /// the test lets them play it (`take`).
    #[derive(Clone, Default)]
    struct Queue {
        queued: Arc<std::sync::Mutex<VecDeque<Frame>>>,
        playing: Arc<AtomicBool>,
        wanted: Arc<AtomicUsize>,
        take: Arc<AtomicUsize>,
        given: Arc<AtomicUsize>,
    }

    impl Queue {
        fn playing() -> Self {
            let queue = Self::default();
            queue.playing.store(true, Ordering::SeqCst);
            queue
        }

        fn sink(&self) -> BoxedSink {
            Box::new(QueueSink(self.clone()))
        }

        fn queued(&self) -> usize {
            self.queued.lock().unwrap().len()
        }

        fn given(&self) -> usize {
            self.given.load(Ordering::SeqCst)
        }
    }

    struct QueueSink(Queue);

    impl SpeakerSink for QueueSink {
        fn play(&mut self, _frame: &Frame) {
            unreachable!("with echo cancellation on the task calls play_heard");
        }

        fn pacing(&self) -> Pacing {
            Pacing::Ring
        }

        fn frames_wanted(&mut self) -> usize {
            self.0.wanted.swap(0, Ordering::SeqCst)
        }
    }

    impl Speakers for QueueSink {
        fn playing(&self) -> bool {
            self.0.playing.load(Ordering::SeqCst)
        }

        fn play_heard(&mut self, frame: &Frame, _heard: &mut dyn FnMut(&Frame)) {
            self.0.given.fetch_add(1, Ordering::SeqCst);
            if self.playing() {
                self.0.queued.lock().unwrap().push_back(*frame);
            }
        }

        fn heard(&mut self, heard: &mut dyn FnMut(&Frame)) {
            for _ in 0..self.0.take.swap(0, Ordering::SeqCst) {
                let Some(frame) = self.0.queued.lock().unwrap().pop_front() else {
                    break;
                };
                heard(&frame);
            }
        }
    }

    /// Issue #186's review: with echo cancellation on, the canceller is given what the
    /// speakers played and when, across a switch of speakers and an unplugging: what the old
    /// ones had queued and not played when they were replaced is never given; what the new
    /// ones play is, once they play it; and what speakers not playing were given and dropped
    /// is not.
    #[tokio::test]
    async fn with_echo_cancellation_on_the_reference_is_what_the_speakers_played_across_a_switch() {
        let (old, new) = (Queue::playing(), Queue::playing());
        let (mut receiver, mut reference) = Reference::spawn(old.sink());
        let frames = add(&receiver, 64);
        for _ in 0..20 {
            frames.send(loud()).await.unwrap();
        }
        old.wanted.store(10, Ordering::SeqCst);
        until("the old speakers to queue ten", || old.queued() == 10).await;
        tokio::time::sleep(Duration::from_millis(20)).await;
        assert!(reference.given().is_empty(), "queued is not played");
        old.take.store(3, Ordering::SeqCst);
        reference.until("three played", 3).await;

        receiver.replace_speakers(new.sink());
        until("the old speakers to be dropped", || {
            Arc::strong_count(&old.queued) == 1
        })
        .await;
        assert_eq!(old.queued(), 7, "seven never played");
        new.wanted.store(5, Ordering::SeqCst);
        until("the new speakers to queue five", || new.queued() == 5).await;
        tokio::time::sleep(Duration::from_millis(20)).await;
        assert_eq!(reference.given().len(), 3, "nothing of the old queue");
        new.take.store(5, Ordering::SeqCst);
        reference.until("the new speakers' five", 8).await;

        // Unplugged: what they are given is dropped, and never reaches the canceller.
        new.playing.store(false, Ordering::SeqCst);
        new.wanted.store(4, Ordering::SeqCst);
        until("four more given", || new.given() == 9).await;
        new.take.store(4, Ordering::SeqCst);
        tokio::time::sleep(Duration::from_millis(30)).await;
        assert_eq!(reference.given().len(), 8);
        assert!(
            reference.given().iter().any(is_audible),
            "the speaker's audio is in it"
        );
    }

    /// Speakers that play what they are given at once say so as it is given: the frame while
    /// they are playing, and silence, which is what they play, while they are not, by their
    /// word at that moment and not at the task's last look.
    #[tokio::test]
    async fn with_echo_cancellation_on_speakers_not_playing_give_the_canceller_silence() {
        let speakers = Played::default();
        let (receiver, mut reference) = Reference::spawn(speakers.sink());
        let frames = add(&receiver, 256);
        for _ in 0..30 {
            frames.send(loud()).await.unwrap();
        }
        until("the mix to be audible", || speakers.audible() > 5).await;
        assert!(
            !reference.given().iter().any(is_audible),
            "not playing: silence"
        );
        speakers.playing.store(true, Ordering::SeqCst);
        let from = reference.given().len();
        for _ in 0..30 {
            frames.send(loud()).await.unwrap();
        }
        let deadline = tokio::time::Instant::now() + Duration::from_secs(10);
        while !reference.given()[from..].iter().any(is_audible) {
            assert!(tokio::time::Instant::now() < deadline, "no audible frame");
            tokio::time::sleep(Duration::from_millis(2)).await;
        }
    }

    /// Speakers that keep every frame they were given and say it was heard at once.
    #[derive(Clone, Default)]
    struct Keeping(Arc<std::sync::Mutex<Vec<Frame>>>);

    impl SpeakerSink for Keeping {
        fn play(&mut self, frame: &Frame) {
            self.0.lock().unwrap().push(*frame);
        }
    }

    impl Speakers for Keeping {}

    fn set_volumes(volumes: &[(i64, u8)], more: bool) -> MixCommand {
        MixCommand::SetVolumes(SetVolumesV6 {
            id: 2,
            volumes: volumes
                .iter()
                .map(|(principal_id, volume_percent)| conch_voice_api::VolumeV6 {
                    principal_id: *principal_id,
                    volume_percent: *volume_percent,
                })
                .collect(),
            more,
        })
    }

    /// Issue #3576: a person turned down in the middle of a word. What the canceller is
    /// given is, frame for frame, what the speakers played, the ramp included; the other
    /// person is played as sent throughout, and there is no step between two samples.
    #[tokio::test]
    async fn a_change_of_volume_is_heard_as_a_ramp_and_the_canceller_is_given_what_was_played() {
        let speakers = Keeping::default();
        let (receiver, mut reference) = Reference::spawn(Box::new(speakers.clone()));
        let mut held = Vec::new();
        for (principal, level) in [(7_i64, 0.5_f32), (8, 0.25)] {
            let (frames, received) = mpsc::channel(256);
            for _ in 0..200 {
                frames
                    .try_send([level; conch_voice_audio::FRAME_LEN])
                    .unwrap();
            }
            let add = MixCommand::Add {
                speaker: format!("p{principal}"),
                voice: Some(principal),
                track: format!("TR_{principal}"),
                frames: received,
            };
            assert!(receiver.commands.send(add).is_ok());
            // Steady speech: one frame for each played, so that no buffer runs dry.
            held.push((frames, level));
        }
        let feeding = {
            let held = held.clone();
            tokio::spawn(async move {
                loop {
                    for (frames, level) in &held {
                        let _ = frames.try_send([*level; conch_voice_audio::FRAME_LEN]);
                    }
                    tokio::time::sleep(Duration::from_millis(3)).await;
                }
            })
        };
        let last = || {
            let played = speakers.0.lock().unwrap();
            played
                .last()
                .map_or(0.0, |frame| frame[conch_voice_audio::FRAME_LEN - 1])
        };
        until("both to be heard", || last() == 0.75).await;
        let from = speakers.0.lock().unwrap().len();
        assert!(
            receiver
                .commands
                .send(set_volumes(&[(7, 0)], false))
                .is_ok()
        );
        until("only the other to be heard", || last() == 0.25).await;
        assert!(
            receiver
                .commands
                .send(set_volumes(&[(7, 50)], false))
                .is_ok()
        );
        until("half as loud", || last() == 0.5).await;
        feeding.abort();
        drop(receiver);

        let played = speakers.0.lock().unwrap().clone();
        let step = 0.5 / conch_voice_audio::FRAME_LEN as f32 + 1e-6;
        let samples: Vec<f32> = played[from - 1..].iter().flatten().copied().collect();
        for (at, pair) in samples.windows(2).enumerate() {
            let moved = (pair[1] - pair[0]).abs();
            assert!(moved <= step, "sample {at} is {moved} from the next");
        }
        assert!(samples.iter().all(|sample| *sample >= 0.25 - 1e-6));
        let given = reference.given();
        assert_eq!(given.len(), played.len());
        assert!(given == played, "the reference is not what was played");
    }

    /// The volumes belong to the task: a person who leaves and comes back, on another
    /// connection too, starts silent, and a share's sound of theirs is not their voice.
    #[tokio::test]
    async fn a_silenced_person_who_comes_back_starts_silent_and_a_share_is_left_alone() {
        let speakers = Played::playing();
        let receiver = spawn(&[440.0], speakers.sink()).unwrap();
        // Before anybody is there.
        assert!(
            receiver
                .commands
                .send(set_volumes(&[(7, 0)], false))
                .is_ok()
        );
        for track in ["TR_a", "TR_b"] {
            let (frames, received) = mpsc::channel(64);
            let add = MixCommand::Add {
                speaker: "p7".to_owned(),
                voice: Some(7),
                track: track.to_owned(),
                frames: received,
            };
            assert!(receiver.commands.send(add).is_ok());
            for _ in 0..20 {
                frames.send(loud()).await.unwrap();
            }
            taken([&frames]).await;
            tokio::time::sleep(Duration::from_millis(60)).await;
            assert!(receiver.commands.send(MixCommand::Clear).is_ok());
        }
        assert_eq!(speakers.audible(), 0);
        let frames = add(&receiver, 64);
        for _ in 0..20 {
            frames.send(loud()).await.unwrap();
        }
        until("the share to be heard", || speakers.audible() > 0).await;
    }
}
