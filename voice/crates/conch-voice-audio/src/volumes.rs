//! How loud each person's voice is played: the volumes the owner sent, and the gain that
//! follows them without a click (issue #3576).

use std::collections::BTreeMap;
use std::fmt;

use crate::{FRAME_LEN, Frame, SILENCE};

/// Full volume, in percent: as sent.
const FULL_PERCENT: u8 = 100;

/// How loud each person's voice is played, by principal id.
///
/// It belongs to the session, not to a track: it holds for a person who is not there yet,
/// for one who leaves and comes back, and across reconnects.
///
/// Made with [`held`](Self::held) it plays nobody until [`set`](Self::set) was given a list
/// that is complete, so that a person who was turned down is not heard before their volume
/// is known. Made with [`as_sent`](Self::as_sent) it plays everybody as sent until told
/// otherwise.
///
/// What it keeps is bounded by the owner, which names the people whose volume is saved (500
/// at most, by the server's rule) and those who are blocked (1000).
#[derive(Clone, PartialEq, Eq)]
pub struct Volumes {
    /// People turned down, in percent. A person who is not here is played as sent.
    percent: BTreeMap<i64, u8>,
    held: bool,
}

impl Volumes {
    /// Everybody as sent.
    #[must_use]
    pub const fn as_sent() -> Self {
        Self {
            percent: BTreeMap::new(),
            held: false,
        }
    }

    /// Nobody, until a complete list was given.
    #[must_use]
    pub const fn held() -> Self {
        Self {
            percent: BTreeMap::new(),
            held: true,
        }
    }

    /// Whether nobody is played yet.
    #[must_use]
    pub const fn is_held(&self) -> bool {
        self.held
    }

    /// Sets the volume of each person named, in percent of what they send; the others keep
    /// theirs. With `more` the list is not complete: another part follows.
    pub fn set(&mut self, people: impl IntoIterator<Item = (i64, u8)>, more: bool) {
        for (principal, percent) in people {
            if percent >= FULL_PERCENT {
                self.percent.remove(&principal);
            } else {
                self.percent.insert(principal, percent);
            }
        }
        if !more {
            self.held = false;
        }
    }

    /// What `voice`'s audio is multiplied by, 0 to 1. `None` is audio that is no person's
    /// voice (the sound of a screen share), which has no volume here.
    #[must_use]
    pub fn gain(&self, voice: Option<i64>) -> f32 {
        if self.held {
            return 0.0;
        }
        voice
            .and_then(|principal| self.percent.get(&principal))
            .map_or(1.0, |percent| f32::from(*percent) / f32::from(FULL_PERCENT))
    }
}

/// Shows whether it is held and nothing of who is turned down, which is private.
impl fmt::Debug for Volumes {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Volumes")
            .field("held", &self.held)
            .finish_non_exhaustive()
    }
}

/// The gain of one stream of frames.
///
/// A change is spread over one frame (10 ms) sample by sample, so that it makes no click.
#[derive(Debug, Clone, Copy, PartialEq)]
pub struct Gain {
    now: f32,
}

impl Gain {
    /// A stream that starts at `gain`: its first frame is not ramped to it.
    #[must_use]
    pub const fn new(gain: f32) -> Self {
        Self { now: gain }
    }

    /// Multiplies `frame`, moving evenly from the gain of the frame before to `target`,
    /// which the last sample has. At a steady 1 the frame is unchanged, and at a steady 0 it
    /// is silence whatever it held.
    pub fn apply(&mut self, frame: &mut Frame, target: f32) {
        let from = std::mem::replace(&mut self.now, target);
        if from == target {
            if target == 0.0 {
                *frame = SILENCE;
            } else if target != 1.0 {
                for sample in frame.iter_mut() {
                    *sample *= target;
                }
            }
            return;
        }
        let step = (target - from) / FRAME_LEN as f32;
        for (i, sample) in frame.iter_mut().enumerate() {
            *sample *= step.mul_add((i + 1) as f32, from);
        }
    }

    /// The stream had nothing to play this tick: the next frame starts at `target`.
    pub fn skip(&mut self, target: f32) {
        self.now = target;
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::Mixer;

    const LOUD: Frame = [0.5; FRAME_LEN];

    #[test]
    fn a_person_is_played_at_their_volume_and_the_others_as_sent() {
        let mut volumes = Volumes::as_sent();
        assert_eq!(volumes.gain(Some(7)), 1.0);
        volumes.set([(7, 0), (8, 35), (9, 100)], false);
        for (voice, want) in [
            (Some(7), 0.0),
            (Some(8), 0.35),
            (Some(9), 1.0),
            (Some(10), 1.0),
            (None, 1.0),
        ] {
            assert_eq!(volumes.gain(voice), want, "{voice:?}");
        }
        // Only the person named changes.
        volumes.set([(7, 100)], false);
        assert_eq!(volumes.gain(Some(7)), 1.0);
        assert_eq!(volumes.gain(Some(8)), 0.35);
    }

    #[test]
    fn held_volumes_play_nobody_until_the_list_is_complete() {
        let mut volumes = Volumes::held();
        for voice in [Some(7), Some(8), None] {
            assert_eq!(volumes.gain(voice), 0.0, "{voice:?}");
        }
        volumes.set([(7, 0)], true);
        assert!(volumes.is_held());
        assert_eq!(volumes.gain(Some(8)), 0.0);
        volumes.set([], false);
        assert!(!volumes.is_held());
        assert_eq!(volumes.gain(Some(7)), 0.0);
        assert_eq!(volumes.gain(Some(8)), 1.0);
        assert_eq!(volumes.gain(None), 1.0);
        // A later list in parts holds nobody back: they are played already.
        volumes.set([(9, 10)], true);
        assert_eq!(volumes.gain(Some(8)), 1.0);
    }

    #[test]
    fn a_steady_gain_of_zero_is_silence_and_of_one_changes_nothing() {
        let mut frame = [f32::INFINITY; FRAME_LEN];
        Gain::new(0.0).apply(&mut frame, 0.0);
        assert_eq!(frame, SILENCE);
        let mut frame = LOUD;
        Gain::new(1.0).apply(&mut frame, 1.0);
        assert_eq!(frame, LOUD);
        Gain::new(0.5).apply(&mut frame, 0.5);
        assert_eq!(frame, [0.25; FRAME_LEN]);
    }

    /// Every change of volume, in both directions, over a steady tone: no sample is further
    /// from the one before than the ramp's own small step, across the frame's edges too.
    #[test]
    fn a_change_of_volume_is_a_ramp_without_a_step() {
        let step = 0.5 / FRAME_LEN as f32 + 1e-6;
        for (from, to) in [(1.0, 0.0), (0.0, 1.0), (0.35, 0.0), (0.2, 0.9)] {
            let mut gain = Gain::new(from);
            let mut played = Vec::new();
            for target in [from, to, to] {
                let mut frame = LOUD;
                gain.apply(&mut frame, target);
                played.extend(frame);
            }
            assert_eq!(played[0], 0.5 * from);
            for (i, pair) in played.windows(2).enumerate() {
                let moved = (pair[1] - pair[0]).abs();
                assert!(moved <= step, "{from} to {to}, sample {i}: {moved}");
            }
            assert!((played[2 * FRAME_LEN - 1] - 0.5 * to).abs() < 1e-6);
            assert_eq!(played[2 * FRAME_LEN..], [0.5 * to; FRAME_LEN]);
        }
    }

    #[test]
    fn a_stream_that_had_nothing_to_play_starts_at_the_volume_it_has_now() {
        let mut gain = Gain::new(1.0);
        gain.skip(0.0);
        let mut frame = LOUD;
        gain.apply(&mut frame, 0.0);
        assert_eq!(frame, SILENCE);
    }

    /// The mix of a silenced person and another is the other's, sample for sample.
    #[test]
    fn silencing_one_person_leaves_the_others_unchanged() {
        let mut volumes = Volumes::as_sent();
        volumes.set([(7, 0)], false);
        let mut mixer = Mixer::new();
        for (voice, level) in [(7, 0.5), (8, 0.25)] {
            let mut frame = [level; FRAME_LEN];
            let target = volumes.gain(Some(voice));
            Gain::new(target).apply(&mut frame, target);
            mixer.add(&frame);
        }
        let mut mix = SILENCE;
        mixer.finish(&mut mix);
        assert_eq!(mix, [0.25; FRAME_LEN]);
    }

    #[test]
    fn debug_shows_nobody() {
        let mut volumes = Volumes::held();
        volumes.set([(48_151, 23)], true);
        let shown = format!("{volumes:?}");
        assert!(!shown.contains("48151") && !shown.contains("23"), "{shown}");
    }
}
