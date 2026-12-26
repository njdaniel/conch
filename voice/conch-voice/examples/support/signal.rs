//! What a probe says in a room, and how it recognises what it hears: the interface, and the
//! plain tones. The coded signal is in `coded.rs`.
//!
//! Input: 10 ms frames of 48 kHz mono 16-bit audio. Output: a [`Signal`] fills the frames
//! that are published in one room; an [`Analyser`] is given every frame of one received track
//! and says what it found. Both own only their own state: no LiveKit, no clock, no I/O.
//!
//! The plain tones: A published track carries one or more steady tones; the analyser
//! looks for each frequency it was told to in windows of 50 ms (a Goertzel filter behind a
//! Hann window). Frequencies must be 100 Hz or more apart. It says which tones arrive and
//! when each starts and stops, to within a window. It cannot say how old the audio is, nor
//! whether it arrives twice.
//!
//! Its weakness: a received track can show tones that were not sent, 150 Hz beside one that
//! was. That passed [`HEARD_AMP`] in four of the first ten repetitions of the measurement. In
//! three it was 2800 Hz, which nobody sent anywhere, always in a track of 850 and 2650 Hz:
//! probably the voice codec, not proven. In one it was 1900 Hz in a track of 2050 Hz, in two
//! windows of a gap of 450 ms: probably audio that WebRTC made up to fill the gap, not proven.
//! `sdkprobe` reports the tone nobody sends as an artefact, and calls a repetition with any
//! other void.

use std::collections::BTreeMap;
use std::f64::consts::TAU;

use conch_voice_audio::{FRAME_LEN, SAMPLE_RATE};
use serde_json::{Value, json};

/// Peak of each tone that is published.
const TONE_AMP: f64 = 5000.0;
/// A tone is heard in a window when its peak there is above this: 14 dB below what was sent.
const HEARD_AMP: f64 = 1000.0;
/// Frames in a window of the analyser: 50 ms.
const WINDOW_FRAMES: usize = 5;
const WINDOW_LEN: usize = WINDOW_FRAMES * FRAME_LEN;

/// What is published in one room.
pub trait Signal: Send {
    /// Writes the next frame.
    fn fill(&mut self, frame: &mut [i16]);
}

/// One moment: `t_ms` as in every event, and the wall clock in microseconds.
#[derive(Clone, Copy, Debug, PartialEq)]
pub struct Moment {
    pub t_ms: f64,
    pub unix_us: u64,
}

/// Something an analyser wants written down at once: an event's name and its fields.
pub type Finding = (&'static str, Value);

/// What listens to one received track.
pub trait Analyser: Send {
    /// Takes the next frame and when it came, and returns what is worth an event of its own.
    fn push(&mut self, at: Moment, frame: &[i16]) -> Vec<Finding>;
    /// Ends the track, and returns what was not said yet.
    fn finish(&mut self) -> Vec<Finding> {
        Vec::new()
    }
    /// Everything counted since the track began. A reader subtracts two of these.
    fn totals(&self) -> Value;
}

/// The signal for a track that was asked to carry these tones.
pub fn signal(tones: &[u32]) -> Box<dyn Signal> {
    Box::new(Tones::new(tones))
}

/// The analyser for one received track, which listens for these tones.
pub fn analyser(listen_for: &[u32]) -> Box<dyn Analyser> {
    Box::new(ToneEar::new(listen_for))
}

/// Steady tones, added up. Each is a point going round a circle, one multiplication a sample,
/// so that what the probe costs is not mostly the making of its own signal.
struct Tones(Vec<Oscillator>);

struct Oscillator {
    turn: (f64, f64),
    at: (f64, f64),
}

impl Tones {
    fn new(tones: &[u32]) -> Self {
        let oscillator = |hz: &u32| {
            let (sin, cos) = (TAU * f64::from(*hz) / f64::from(SAMPLE_RATE)).sin_cos();
            Oscillator {
                turn: (cos, sin),
                at: (1.0, 0.0),
            }
        };
        Self(tones.iter().map(oscillator).collect())
    }
}

impl Signal for Tones {
    fn fill(&mut self, frame: &mut [i16]) {
        for sample in frame {
            let mut sum = 0.0;
            for tone in &mut self.0 {
                let ((cos, sin), (x, y)) = (tone.turn, tone.at);
                sum += y;
                tone.at = (x * cos - y * sin, x * sin + y * cos);
            }
            *sample = (sum * TONE_AMP) as i16;
        }
        // Rounding lets the point drift off the circle, very slowly: put it back.
        for tone in &mut self.0 {
            let radius = tone.at.0.hypot(tone.at.1);
            tone.at = (tone.at.0 / radius, tone.at.1 / radius);
        }
    }
}

/// Listens for a fixed set of tones.
struct ToneEar {
    ears: Vec<Ear>,
    hann: Vec<f64>,
    window: Vec<i16>,
    windows: u64,
}

struct Ear {
    hz: u32,
    /// Twice the cosine of the tone's step between two samples.
    coefficient: f64,
    heard_windows: u64,
    hearing: bool,
    /// The largest peak of the tone in any window, and in one in which it was not heard.
    max: f64,
    max_unheard: f64,
}

impl ToneEar {
    fn new(listen_for: &[u32]) -> Self {
        let ear = |hz: &u32| Ear {
            hz: *hz,
            coefficient: 2.0 * (TAU * f64::from(*hz) / f64::from(SAMPLE_RATE)).cos(),
            heard_windows: 0,
            hearing: false,
            max: 0.0,
            max_unheard: 0.0,
        };
        Self {
            ears: listen_for.iter().map(ear).collect(),
            hann: (0..WINDOW_LEN)
                .map(|n| 0.5 - 0.5 * (TAU * n as f64 / WINDOW_LEN as f64).cos())
                .collect(),
            window: Vec::with_capacity(WINDOW_LEN),
            windows: 0,
        }
    }

    fn analyse(&mut self) -> Vec<Finding> {
        self.windows += 1;
        let shaped: Vec<f64> = self
            .window
            .iter()
            .zip(&self.hann)
            .map(|(sample, weight)| f64::from(*sample) * weight)
            .collect();
        let mut findings = Vec::new();
        for ear in &mut self.ears {
            let peak = tone_peak(&shaped, ear.coefficient);
            let heard = peak > HEARD_AMP;
            ear.max = ear.max.max(peak);
            if heard {
                ear.heard_windows += 1;
            } else {
                ear.max_unheard = ear.max_unheard.max(peak);
            }
            if heard != ear.hearing {
                ear.hearing = heard;
                let ev = if heard { "tone_heard" } else { "tone_lost" };
                findings.push((ev, json!({"hz": ear.hz, "peak": peak.round()})));
            }
        }
        findings
    }
}

/// The peak of one tone in a window that the Hann weights were applied to (Goertzel).
fn tone_peak(shaped: &[f64], coefficient: f64) -> f64 {
    let (mut last, mut before) = (0.0, 0.0);
    for sample in shaped {
        let next = sample + coefficient * last - before;
        before = last;
        last = next;
    }
    let power = last * last + before * before - coefficient * last * before;
    // The mean of the Hann weights is a half, and a tone's energy is in two halves.
    4.0 * power.max(0.0).sqrt() / shaped.len() as f64
}

impl Analyser for ToneEar {
    fn push(&mut self, _: Moment, frame: &[i16]) -> Vec<Finding> {
        let mut findings = Vec::new();
        for sample in frame {
            self.window.push(*sample);
            if self.window.len() == WINDOW_LEN {
                findings.extend(self.analyse());
                self.window.clear();
            }
        }
        findings
    }

    fn totals(&self) -> Value {
        let heard: BTreeMap<String, u64> = self
            .ears
            .iter()
            .map(|ear| (ear.hz.to_string(), ear.heard_windows))
            .collect();
        let largest = |of: fn(&Ear) -> f64| -> BTreeMap<String, f64> {
            self.ears
                .iter()
                .map(|ear| (ear.hz.to_string(), of(ear).round()))
                .collect()
        };
        json!({
            "windows": self.windows,
            "window_ms": WINDOW_LEN as f64 * 1000.0 / f64::from(SAMPLE_RATE),
            "heard": heard,
            "max_peak": largest(|ear| ear.max),
            "max_unheard_peak": largest(|ear| ear.max_unheard),
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Feeds the ear `frames` frames of these tones, and returns the findings by name and tone.
    fn listen(ear: &mut dyn Analyser, tones: &[u32], frames: usize) -> Vec<(&'static str, Value)> {
        let mut source = signal(tones);
        let mut found = Vec::new();
        for _ in 0..frames {
            let mut frame = [0i16; FRAME_LEN];
            source.fill(&mut frame);
            let at = Moment {
                t_ms: 0.0,
                unix_us: 0,
            };
            for (ev, fields) in ear.push(at, &frame) {
                found.push((ev, fields["hz"].clone()));
            }
        }
        found
    }

    #[test]
    fn a_tone_is_heard_and_its_neighbours_are_not() {
        let all: Vec<u32> = (0..17).map(|n| 400 + 150 * n).collect();
        for sent in [vec![400], vec![2800], vec![1000, 1150], vec![]] {
            let mut ear = analyser(&all);
            let found = listen(ear.as_mut(), &sent, 100);
            let want: Vec<_> = sent.iter().map(|hz| ("tone_heard", json!(hz))).collect();
            assert_eq!(found, want, "{sent:?}");
            let totals = ear.totals();
            assert_eq!(totals["windows"], 20);
            for hz in &all {
                let want = if sent.contains(hz) { 20 } else { 0 };
                assert_eq!(totals["heard"][hz.to_string()], want, "{hz} of {sent:?}");
            }
        }
    }

    #[test]
    fn a_gap_of_one_window_is_found() {
        let mut ear = analyser(&[440]);
        let (heard, lost) = ("tone_heard", "tone_lost");
        for (tones, frames, want) in [
            (vec![440], 10, heard),
            (vec![], 5, lost),
            (vec![440], 10, heard),
        ] {
            assert_eq!(listen(ear.as_mut(), &tones, frames), [(want, json!(440))]);
        }
        assert_eq!(ear.totals()["heard"]["440"], 4);
    }

    #[test]
    fn tones_keep_their_level() {
        let mut source = signal(&[440]);
        let mut frame = [0i16; FRAME_LEN];
        for _ in 0..60_000 {
            source.fill(&mut frame);
        }
        let peak = frame.iter().map(|s| s.unsigned_abs()).max();
        assert!(peak.is_some_and(|p| (4950..=5000).contains(&p)), "{peak:?}");
    }
}
