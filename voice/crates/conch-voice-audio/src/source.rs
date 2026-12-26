//! Where captured audio comes from: the microphone trait, and a tone for tests.

use std::sync::Arc;

use crate::{AudioError, Frame, SAMPLE_RATE};

/// What a [`MicSource`] had for one read.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum MicRead {
    /// The frame was filled with the next 10 ms of captured audio.
    Ready,
    /// There is not a whole frame yet. The frame was left as it was; ask again later.
    NotYet,
    /// There is no microphone at present. The frame was left as it was.
    NoMicrophone,
}

/// What sets the pace at which a [`MicSource`] is read or a
/// [`SpeakerSink`](crate::SpeakerSink) is written.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Pacing {
    /// The source or sink has no clock of its own (a tone, a file, a counter): a timer of one
    /// frame paces it, and it is read or written once a tick.
    Timer,
    /// The source or sink has a clock of its own, the sound card's, and a ring that shows
    /// where it is: the ring paces it. It is looked at often and acted on by what it
    /// holds, so a late look catches up with several frames instead of dropping any.
    Ring,
}

/// What the stream behind a [`MicSource`] is doing, for a log line: fixed words and a count,
/// never a device's name.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct MicState {
    /// The stream's state, in lower-case words of the backend's own fixed set.
    pub stream: &'static str,
    /// How many samples the audio system has delivered to it since it was opened.
    pub samples: u64,
}

/// Asks for a [`MicState`], from any thread, for as long as it is kept: the microphone itself
/// may be in another task by then, or closed.
pub type MicWatch = Arc<dyn Fn() -> MicState + Send + Sync>;

/// A microphone: something that yields captured audio one frame at a time.
///
/// What it yields is captured audio and nothing more. It is not for sending until it has
/// been through [`TransmitGate::pass`](crate::TransmitGate::pass).
pub trait MicSource {
    /// Fills `frame` with the next 10 ms of captured audio, if there is a whole frame.
    /// Never blocks.
    fn read(&mut self, frame: &mut Frame) -> MicRead;

    /// What paces reads. A source that is always ready (a tone) has no clock, so the default
    /// is [`Pacing::Timer`]; one that answers [`MicRead::NotYet`] until the sound card has
    /// delivered a frame says [`Pacing::Ring`].
    fn pacing(&self) -> Pacing {
        Pacing::Timer
    }

    /// Throws away everything captured and not yet read, the part of a frame included. A
    /// press calls it before the gate opens, so that the first frame sent holds nothing
    /// captured before the press. A source that holds nothing between reads (a tone, a
    /// file) has nothing to forget, which is the default.
    fn forget_waiting(&mut self) {}

    /// How to ask later what the stream is doing, for a source that has one. It reads no
    /// audio and does not keep the stream open.
    fn watch(&self) -> Option<MicWatch> {
        None
    }
}

/// A microphone for tests: a steady sine tone, always [`MicRead::Ready`].
///
/// The tone is continuous from one frame to the next, at the frequency and peak level asked
/// for, so a listener can recognise whose "microphone" it hears by its frequency.
#[derive(Debug, Clone)]
pub struct ToneSource {
    /// Cycles per sample.
    step: f64,
    /// Where in the cycle the next sample is, in [0, 1).
    phase: f64,
    amplitude: f64,
}

impl ToneSource {
    /// A tone of `hz` at a peak level of `amplitude`.
    ///
    /// # Errors
    ///
    /// [`AudioError::InvalidSetting`] unless `hz` is above zero and below half the sample
    /// rate, and `amplitude` is above zero and at most 1.
    pub fn new(hz: f32, amplitude: f32) -> Result<Self, AudioError> {
        let nyquist = SAMPLE_RATE as f32 / 2.0;
        if !(hz > 0.0 && hz < nyquist) {
            return Err(AudioError::InvalidSetting {
                what: "the tone's frequency",
                must_be: "above 0 Hz and below 24000 Hz",
                got: f64::from(hz),
            });
        }
        if !(amplitude > 0.0 && amplitude <= 1.0) {
            return Err(AudioError::InvalidSetting {
                what: "the tone's amplitude",
                must_be: "above 0 and at most 1",
                got: f64::from(amplitude),
            });
        }
        Ok(Self {
            step: f64::from(hz) / f64::from(SAMPLE_RATE),
            phase: 0.0,
            amplitude: f64::from(amplitude),
        })
    }
}

impl MicSource for ToneSource {
    fn read(&mut self, frame: &mut Frame) -> MicRead {
        for sample in frame.iter_mut() {
            *sample = (self.amplitude * (std::f64::consts::TAU * self.phase).sin()) as f32;
            self.phase += self.step;
            if self.phase >= 1.0 {
                self.phase -= 1.0;
            }
        }
        MicRead::Ready
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::SILENCE;

    #[test]
    fn a_tone_has_the_frequency_and_level_asked_for_and_no_seam_between_frames() {
        let mut tone = ToneSource::new(440.0, 0.5).unwrap();
        let mut frame = SILENCE;
        let mut n = 0_u32;
        // Ten seconds, compared sample by sample with the sine it should be.
        for _ in 0..1000 {
            assert_eq!(tone.read(&mut frame), MicRead::Ready);
            for sample in frame {
                let t = f64::from(n) / f64::from(SAMPLE_RATE);
                let want = 0.5 * (std::f64::consts::TAU * 440.0 * t).sin();
                assert!(
                    (f64::from(sample) - want).abs() < 1e-6,
                    "sample {n}: {sample} is not {want}"
                );
                n += 1;
            }
        }
    }

    #[test]
    fn a_tone_is_never_all_zeros() {
        let mut tone = ToneSource::new(1000.0, 0.25).unwrap();
        let mut frame = SILENCE;
        for _ in 0..100 {
            tone.read(&mut frame);
            let peak = frame.iter().fold(0.0_f32, |peak, s| peak.max(s.abs()));
            assert!((peak - 0.25).abs() < 1e-3, "peak {peak}");
        }
    }

    #[test]
    fn a_tone_that_cannot_be_played_is_refused() {
        struct Case {
            hz: f32,
            amplitude: f32,
            what: &'static str,
        }
        let cases = [
            Case {
                hz: 0.0,
                amplitude: 0.5,
                what: "frequency",
            },
            Case {
                hz: -440.0,
                amplitude: 0.5,
                what: "frequency",
            },
            Case {
                hz: 24_000.0,
                amplitude: 0.5,
                what: "frequency",
            },
            Case {
                hz: f32::NAN,
                amplitude: 0.5,
                what: "frequency",
            },
            Case {
                hz: f32::INFINITY,
                amplitude: 0.5,
                what: "frequency",
            },
            Case {
                hz: 440.0,
                amplitude: 0.0,
                what: "amplitude",
            },
            Case {
                hz: 440.0,
                amplitude: 1.5,
                what: "amplitude",
            },
            Case {
                hz: 440.0,
                amplitude: f32::NAN,
                what: "amplitude",
            },
        ];
        for case in cases {
            let err = ToneSource::new(case.hz, case.amplitude).unwrap_err();
            assert!(
                err.to_string().contains(case.what),
                "{} Hz at {}: {err}",
                case.hz,
                case.amplitude
            );
        }
    }
}
