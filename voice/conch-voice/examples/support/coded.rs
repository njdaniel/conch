//! The coded signal of `marker.rs` in a room: how an utterance is spoken, and what is kept of
//! a received track. Issue #3400.
//!
//! Input: a [`Say`] to speak; for the ear every frame of one received track with the moment it
//! came, and for [`Packets`] what WebRTC's statistics say of that track from time to time.
//! Output: the frames of the utterance; findings, each with its first and last frame on both
//! clocks; and the first and last packet. It owns the bookkeeping of one track and nothing
//! else: no LiveKit, no clock, no I/O. The limits in `marker.rs` say how to read its reports.
//!
//! Two findings, and neither stands for the other:
//!
//! - `utterance`: the analyser recognised one. It is written 2.3 s after it ended, or when the
//!   track ends. Fewer than 7 slots are never recognised.
//! - `sound`: the track was loud, from the first loud frame to the last one before 200 ms
//!   without any. It says nothing of who spoke, but it misses nothing above [`LOUD`].

use std::collections::VecDeque;

use conch_voice_audio::FRAME_LEN;
use serde_json::{Value, json};

use super::marker::{Analyser as MarkerAnalyser, Marker, Utterance};
use super::rooms::Say;
use super::signal::{Analyser, Finding, Moment};

/// The largest sample of an utterance.
const PEAK: i16 = 12_000;
/// A frame is loud when its largest sample is at least this: 35 dB below [`PEAK`].
pub const LOUD: u16 = 200;
/// Frames without a loud one that end a sound: 200 ms. Inside an utterance there is never a
/// quiet frame, unless audio is missing.
const QUIET_FRAMES: u64 = 20;
/// Frames whose moment is remembered: 30 s. The analyser looks back 16.8 s from the last slot
/// and reports 2.3 s after it.
const KEEP_FRAMES: usize = 3000;

/// The frames of one [`Say`], with its second copy if it has one.
pub struct Speech {
    first: Marker,
    /// The copy, and how many frames it still waits.
    second: Option<(usize, Marker)>,
}

impl Speech {
    /// `None` if the code has no such utterance, which `parse` has made sure of.
    pub fn new(say: Say) -> Option<Self> {
        // Two copies together must not exceed the peak either.
        let peak = if say.copy_frames.is_some() {
            PEAK / 2
        } else {
            PEAK
        };
        let marker = || Marker::new(say.speaker, say.utterance, say.slots, peak);
        let second = match say.copy_frames {
            Some(wait) => Some((wait, marker()?)),
            None => None,
        };
        Some(Self {
            first: marker()?,
            second,
        })
    }
}

impl Iterator for Speech {
    type Item = [i16; FRAME_LEN];

    fn next(&mut self) -> Option<Self::Item> {
        let first = self.first.next();
        let second = match &mut self.second {
            None => None,
            Some((0, marker)) => marker.next(),
            Some((wait, _)) => {
                *wait -= 1;
                // The wait may be longer than the utterance.
                Some([0; FRAME_LEN])
            }
        };
        match (first, second) {
            (Some(a), Some(b)) => Some(std::array::from_fn(|i| a[i].saturating_add(b[i]))),
            (one, other) => one.or(other),
        }
    }
}

/// Fields for one moment on both clocks: `NAME_ms` and `NAME_unix_us`, null when not known.
pub fn on_both_clocks(fields: &mut Value, name: &str, at: Option<Moment>) {
    fields[format!("{name}_ms")] = json!(at.map(|at| (at.t_ms * 1000.0).round() / 1000.0));
    fields[format!("{name}_unix_us")] = json!(at.map(|at| at.unix_us));
}

/// A stretch of a track with loud frames.
#[derive(Clone, Copy)]
struct Sound {
    from: Moment,
    /// The last loud frame so far, and its number.
    to: Moment,
    last_frame: u64,
    peak: u16,
}

/// Listens to one received track.
#[derive(Default)]
pub struct CodedEar {
    marker: MarkerAnalyser,
    /// When the last frames came. The next one has the number `frames`.
    moments: VecDeque<Moment>,
    frames: u64,
    /// Frames that were not 10 ms of mono, and that nothing here can read.
    odd_frames: u64,
    sound: Option<Sound>,
    first_loud: Option<Moment>,
    last_loud: Option<Moment>,
    loud_frames: u64,
    /// The largest sample of any frame that was not loud: how close silence came.
    max_quiet: u16,
    utterances: u64,
}

impl CodedEar {
    fn when(&self, frame: u64) -> Option<Moment> {
        // The analyser may place an end up to a frame past the last one it was given.
        let back = self
            .frames
            .checked_sub(frame.min(self.frames.checked_sub(1)?) + 1)?;
        let at = self.moments.len().checked_sub(back as usize + 1)?;
        self.moments.get(at).copied()
    }

    fn heard(&mut self, found: &Utterance) -> Finding {
        self.utterances += 1;
        let mut fields = json!({
            "code": found.speaker,
            "utterance": found.utterance,
            "first_slot": found.first_slot,
            "last_slot": found.last_slot,
            "missing": found.missing,
            "twice": found.twice,
            "duplicate_ms": found.duplicate_ms,
        });
        on_both_clocks(&mut fields, "first", self.when(found.first_frame));
        on_both_clocks(&mut fields, "last", self.when(found.last_frame));
        ("utterance", fields)
    }

    /// Ends the sound that is on, if there is one.
    fn end_sound(&mut self) -> Option<Finding> {
        let sound = self.sound.take()?;
        let mut fields = json!({"peak": sound.peak});
        on_both_clocks(&mut fields, "first", Some(sound.from));
        on_both_clocks(&mut fields, "last", Some(sound.to));
        Some(("sound", fields))
    }

    fn level(&mut self, at: Moment, frame: &[i16]) -> Option<Finding> {
        let peak = frame.iter().map(|s| s.unsigned_abs()).max().unwrap_or(0);
        if peak < LOUD {
            self.max_quiet = self.max_quiet.max(peak);
            let over = |sound: &Sound| self.frames >= sound.last_frame + QUIET_FRAMES;
            return if self.sound.as_ref().is_some_and(over) {
                self.end_sound()
            } else {
                None
            };
        }
        self.loud_frames += 1;
        self.first_loud.get_or_insert(at);
        self.last_loud = Some(at);
        let sound = self.sound.get_or_insert(Sound {
            from: at,
            to: at,
            last_frame: 0,
            peak: 0,
        });
        sound.to = at;
        sound.last_frame = self.frames;
        sound.peak = sound.peak.max(peak);
        None
    }
}

impl Analyser for CodedEar {
    fn push(&mut self, at: Moment, frame: &[i16]) -> Vec<Finding> {
        let Ok(whole) = <&[i16; FRAME_LEN]>::try_from(frame) else {
            self.odd_frames += 1;
            return Vec::new();
        };
        let mut findings = Vec::from_iter(self.level(at, frame));
        self.moments.push_back(at);
        if self.moments.len() > KEEP_FRAMES {
            self.moments.pop_front();
        }
        self.frames += 1;
        for found in self.marker.push(whole) {
            findings.push(self.heard(&found));
        }
        findings
    }

    fn finish(&mut self) -> Vec<Finding> {
        let mut findings = Vec::from_iter(self.end_sound());
        for found in std::mem::take(&mut self.marker).finish() {
            findings.push(self.heard(&found));
        }
        findings
    }

    fn totals(&self) -> Value {
        let mut fields = json!({
            "utterances": self.utterances,
            "loud_frames": self.loud_frames,
            "loud_from": LOUD,
            "max_quiet": self.max_quiet,
            "odd_frames": self.odd_frames,
        });
        on_both_clocks(&mut fields, "first_loud", self.first_loud);
        on_both_clocks(&mut fields, "last_loud", self.last_loud);
        fields
    }
}

/// What one reading of WebRTC's statistics says of a received track.
#[derive(Clone, Copy)]
pub struct Reading {
    pub ssrc: u32,
    pub packets: u64,
    /// When the last packet came, in milliseconds of the wall clock: WebRTC's own word.
    pub last_unix_ms: f64,
}

/// The first and the last RTP packet of one received track, from repeated readings.
///
/// The last packet of each reading is exact. The very first one is known exactly only when it
/// was alone in the first reading that had any; otherwise it is not later than what is kept
/// here. Packets between the last reading and the end of the track are not seen.
#[derive(Default)]
pub struct Packets {
    ssrc: Option<u32>,
    count: u64,
    first: Option<Moment>,
    /// How many packets there were when `first` was read.
    first_of: u64,
    last: Option<Moment>,
}

impl Packets {
    /// Takes a reading made at a moment. Returns whether it is the first with a packet.
    pub fn read(&mut self, at: Moment, reading: Reading) -> bool {
        if reading.packets == 0 {
            return false;
        }
        let ago_ms = at.unix_us as f64 / 1000.0 - reading.last_unix_ms;
        let last = Moment {
            t_ms: at.t_ms - ago_ms,
            unix_us: (reading.last_unix_ms * 1000.0) as u64,
        };
        self.ssrc = Some(reading.ssrc);
        self.count = reading.packets;
        self.last = Some(last);
        let is_first = self.first.is_none();
        if is_first {
            self.first = Some(last);
            self.first_of = reading.packets;
        }
        is_first
    }

    pub fn fields(&self) -> Value {
        let mut fields = json!({
            "ssrc": self.ssrc,
            "packets": self.count,
            "packets_at_first": self.first_of,
        });
        on_both_clocks(&mut fields, "first_packet", self.first);
        on_both_clocks(&mut fields, "last_packet", self.last);
        fields
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn say(speaker: usize, utterance: usize, slots: usize, copy_frames: Option<usize>) -> Say {
        Say {
            speaker,
            utterance,
            slots,
            copy_frames,
        }
    }

    /// The moment of a frame, on a track whose first one came 5 s after the process started.
    fn at(frame: u64) -> Moment {
        Moment {
            t_ms: 5000.0 + frame as f64 * 10.0,
            unix_us: 1_000_000 + frame * 10_000,
        }
    }

    struct Track {
        ear: CodedEar,
        next: u64,
        found: Vec<Finding>,
    }

    impl Track {
        fn new() -> Self {
            Self {
                ear: CodedEar::default(),
                next: 0,
                found: Vec::new(),
            }
        }

        fn silence(&mut self, frames: usize) {
            self.play(std::iter::repeat_n([0; FRAME_LEN], frames));
        }

        fn play(&mut self, frames: impl Iterator<Item = [i16; FRAME_LEN]>) {
            for frame in frames {
                self.found.extend(self.ear.push(at(self.next), &frame));
                self.next += 1;
            }
        }

        fn named(&self, name: &str) -> Vec<&Value> {
            let named = self.found.iter().filter(|(ev, _)| *ev == name);
            named.map(|(_, fields)| fields).collect()
        }
    }

    fn close(got: &Value, want: f64, by: f64) -> bool {
        got.as_f64().is_some_and(|got| (got - want).abs() <= by)
    }

    #[test]
    fn each_utterance_of_a_track_is_reported_with_its_ends_on_both_clocks() {
        let mut track = Track::new();
        track.silence(100);
        track.play(Speech::new(say(3, 17, 12, None)).into_iter().flatten());
        track.silence(50);
        track.play(Speech::new(say(9, 18, 10, None)).into_iter().flatten());
        track.silence(20);
        assert_eq!(track.named("utterance").len(), 0, "too early to say");
        track.found.extend(track.ear.finish());

        let heard = track.named("utterance");
        let names: Vec<_> = heard
            .iter()
            .map(|u| (&u["code"], &u["utterance"]))
            .collect();
        assert_eq!(names, [(&json!(3), &json!(17)), (&json!(9), &json!(18))]);
        assert_eq!(heard[0]["first_slot"], 0);
        assert_eq!(heard[0]["last_slot"], 11);
        assert_eq!(heard[0]["missing"], json!([]));
        assert_eq!(heard[0]["duplicate_ms"], json!(null));
        // The first is in frames 100 to 219, the second in 270 to 369.
        for (utterance, first, last) in [(heard[0], 100, 219), (heard[1], 270, 369)] {
            for (name, frame) in [("first", first), ("last", last)] {
                let ms = &utterance[format!("{name}_ms")];
                assert!(close(ms, at(frame).t_ms, 10.0), "{name} {ms}");
                let us = &utterance[format!("{name}_unix_us")];
                assert!(close(us, at(frame).unix_us as f64, 10_000.0), "{name} {us}");
            }
        }
        assert_eq!(track.ear.totals()["utterances"], 2);
    }

    #[test]
    fn sound_that_is_too_short_to_be_recognised_is_still_reported() {
        let mut track = Track::new();
        track.silence(30);
        track.play(Speech::new(say(1, 1, 2, None)).into_iter().flatten());
        track.silence(300);
        // A single loud frame, and one that is just not loud.
        track.play(std::iter::once([LOUD as i16; FRAME_LEN]));
        track.silence(30);
        track.play(std::iter::once([-(LOUD as i16) + 1; FRAME_LEN]));
        track.found.extend(track.ear.finish());

        assert_eq!(track.named("utterance").len(), 0);
        let sounds = track.named("sound");
        assert_eq!(sounds.len(), 2);
        assert_eq!(sounds[0]["first_ms"], json!(at(30).t_ms));
        assert_eq!(sounds[0]["last_ms"], json!(at(49).t_ms));
        assert_eq!(sounds[1]["first_ms"], json!(at(350).t_ms));
        assert_eq!(sounds[1]["last_ms"], json!(at(350).t_ms));
        let totals = track.ear.totals();
        assert_eq!(totals["loud_frames"], 21);
        assert_eq!(totals["max_quiet"], LOUD - 1);
        assert_eq!(totals["first_loud_ms"], json!(at(30).t_ms));
        assert_eq!(totals["last_loud_unix_us"], json!(at(350).unix_us));
    }

    #[test]
    fn a_track_that_was_silent_has_no_loud_frame() {
        let mut track = Track::new();
        track.silence(500);
        assert!(track.ear.finish().is_empty());
        let totals = track.ear.totals();
        assert_eq!(totals["first_loud_ms"], json!(null));
        assert_eq!(totals["last_loud_ms"], json!(null));
        // What cannot be read is counted, not taken for silence.
        track.ear.push(at(0), &[0; 7]);
        assert_eq!(track.ear.totals()["odd_frames"], 1);
    }

    #[test]
    fn a_copy_put_in_on_purpose_is_measured() {
        for copy in [5, 12] {
            let mut track = Track::new();
            track.silence(20);
            track.play(Speech::new(say(4, 5, 15, Some(copy))).into_iter().flatten());
            assert_eq!(track.next as usize, 20 + 150 + copy);
            track.found.extend(track.ear.finish());
            let heard = track.named("utterance");
            assert_eq!(heard.len(), 1);
            let ms = &heard[0]["duplicate_ms"];
            assert!(close(ms, copy as f64 * 10.0, 3.0), "{copy}: {ms}");
        }
    }

    #[test]
    fn a_copy_can_wait_longer_than_the_utterance() {
        let frames: Vec<_> = Speech::new(say(4, 5, 1, Some(15)))
            .into_iter()
            .flatten()
            .collect();
        assert_eq!(frames.len(), 25);
        assert!(frames[10..15].iter().all(|frame| *frame == [0; FRAME_LEN]));
        assert_eq!(frames[15..], frames[..10]);
    }

    #[test]
    fn a_long_track_keeps_a_bounded_history_and_still_knows_when() {
        let mut track = Track::new();
        track.silence(KEEP_FRAMES + 500);
        assert_eq!(track.ear.moments.len(), KEEP_FRAMES);
        assert_eq!(track.ear.marker.tracks_kept(), 0);
        let newest = track.next - 1;
        assert_eq!(track.ear.when(newest), Some(at(newest)));
        assert_eq!(track.ear.when(newest + 3), Some(at(newest)));
        assert_eq!(track.ear.when(500), Some(at(500)));
        assert_eq!(track.ear.when(499), None);
        assert_eq!(CodedEar::default().when(0), None);
    }

    #[test]
    fn the_first_and_last_packet_come_from_the_readings() {
        let mut packets = Packets::default();
        let reading = |packets, last_unix_ms| Reading {
            ssrc: 7,
            packets,
            last_unix_ms,
        };
        let nothing = packets.fields();
        assert_eq!(nothing["first_packet_ms"], json!(null));
        assert_eq!(nothing["packets"], 0);
        // at(0) is 5000 ms and 1000 ms on the wall clock.
        assert!(!packets.read(at(0), reading(0, 0.0)));
        assert!(packets.read(at(5), reading(3, 1042.5)));
        assert!(!packets.read(at(10), reading(5, 1090.0)));
        assert!(!packets.read(at(15), reading(5, 1090.0)));
        let fields = packets.fields();
        assert_eq!(fields["ssrc"], 7);
        assert_eq!(fields["packets"], 5);
        assert_eq!(fields["packets_at_first"], 3);
        assert_eq!(fields["first_packet_ms"], json!(5042.5));
        assert_eq!(fields["first_packet_unix_us"], 1_042_500);
        assert_eq!(fields["last_packet_ms"], json!(5090.0));
    }
}
