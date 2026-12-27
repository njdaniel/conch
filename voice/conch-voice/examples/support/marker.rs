//! A coded test signal (the "marker") and its analyser: which words of which speaker arrived
//! in received audio, how late, whether the start was cut off and whether anything arrived
//! twice (issue #3393, for the media feasibility milestone of #3386).
//!
//! Input: for the generator a speaker, an utterance number, a length and a peak level; for
//! the analyser received audio, one 10 ms frame at a time ([`FRAME_LEN`] samples, 48 kHz,
//! mono, 16 bit). Output: frames of the same format, and one [`Utterance`] for each utterance
//! that was recognised. It owns the code below and nothing else: no LiveKit, no clock and no
//! input or output. All positions are counted in frames given to the analyser.
//!
//! # The code
//!
//! An utterance is a row of slots of 100 ms ([`SLOT_FRAMES`] frames), numbered from 0, at most
//! [`MAX_SLOTS`] (12.8 s). A slot holds two tones of equal level:
//!
//! - the speaker's identifying tone, 300 + 20 x speaker Hz (300 to 920 Hz), the same in every
//!   slot;
//! - the slot's code tone, one of 24: 1050 + 85 m + 0.65 m² Hz (1050 to 3349 Hz). The spacing
//!   grows, so that two copies of the signal cannot cancel each other on every tone at once.
//!
//! Both tones start with a phase of their own in every slot, and a slot rises from zero and
//! falls to zero over 5 ms (raised cosine), so nothing clicks. The two tones together never
//! exceed the peak level asked for.
//!
//! The code tone of a slot comes from two pseudo-random books of [`UTTERANCES`] sequences.
//! Speakers 0 to 23 use the first book and 24 to 31 the second, and a speaker's sequence is
//! the book's one with every tone moved up by the speaker number, modulo 24. Any four slots in
//! a row have four different tones. So the sequence alone carries the speaker, the utterance
//! and the slot. The identifying tone confirms it: two equal copies of a signal can cancel a
//! steady tone completely, so it cannot be the only carrier of the speaker.
//!
//! It tells apart [`SPEAKERS`] speakers with [`UTTERANCES`] utterance numbers each.
//!
//! # How many slots are needed
//!
//! A slot is no use alone. Every slot heard is worth log2(21 / tones sounding at that moment)
//! bits, one missing in between costs [`HOLE_BITS`], and a sequence is accepted at
//! [`ACCEPT_BITS`] if no rival that explains the same tones comes within [`MARGIN_BITS`].
//!
//! - One speaker: **7 slots in a row (0.7 s), from anywhere in the utterance**. In about three
//!   places in a thousand another sequence fits seven slots as well, and one slot more decides.
//! - With slots lost in between: up to one more for each of them. Somewhere, four in a row must
//!   be there.
//! - Two code tones at once (a second speaker, or a copy more than about 50 ms late): usually 9
//!   or 10, for one utterance in forty more than 12.
//! - The identifying tone cancelled in all of them: 11.
//!
//! An utterance that never gets there is not reported: unknown is better than a wrong name.
//! Once it is accepted, the slots before and after are found from the known name: from one on
//! where they belong, and from three on if the audio was held up or skipped in between.
//!
//! # Limits
//!
//! What is reported:
//!
//! - **Give each received track an analyser of its own, not a mix.** Damage that hits several
//!   speakers at once, after mixing, has given a wrong name about once in 5,000 utterances.
//! - **A wrong name is rare but possible under heavy damage, on a single track too.** Before
//!   calling something a leak, compare the name, the slot numbers and the time with what was
//!   sent. A name that nobody sent at that time is a reading error.
//! - **Fewer than 7 slots are never reported.** For "nothing was heard", also look at the level
//!   of the track outside `first_frame..last_frame`.
//! - Leave at least 400 ms between one speaker's utterances. After a shorter pause, `first_frame`
//!   of one whose start was cut off can be too early and hide the cut.
//! - A slot counts as received if at least half of it was heard: a hole of 50 ms or less does
//!   not show in `missing`.
//! - Slots lost before the first or after the last one received are not in `missing`. How many
//!   there should have been, only the sender knows.
//! - One or two slots before or after a place where audio was held up or skipped by more than
//!   half a slot are lost in the same way. So is anything moved by more than 350 ms, up to 7 slots.
//! - After a gap of five slots or more a single slot is dropped, after ten also two.
//! - A report comes about 2.3 s after the last slot, or at [`Analyser::finish`]. It looks back
//!   16.8 s from the last slot, less than the longest utterance with a copy more than 4 s late.
//! - Two reports with the same name mean that nothing of it was heard for two seconds in
//!   between. A name sent again sooner is taken for a late copy, so a sender must count up.
//!
//! Two copies:
//!
//! - **From 20 ms apart they are found.** From 12 to 20 ms some are, and below that they are
//!   one copy.
//! - Equally loud and 1 to 18 ms apart they cancel some code tones: those slots are missing, and
//!   about one utterance in 100 is not reported.
//! - A copy up to 12 dB weaker is found. From about 8 dB on, the first or last frame can be
//!   that of the louder one.
//! - **`duplicate_ms` is the one for a verdict.** `twice` alone does not prove a duplicate: audio
//!   that was held up and repeated in the meantime sets it too.
//! - Steps of 10 ms in the received audio (a jitter buffer makes them) near the middle of an
//!   utterance can make `duplicate_ms` too small. Through LiveKit that was so in 5 of 60 in each
//!   of two runs, by up to 17 and 23 ms.
//! - A copy of a part is found from 8 slots on, though not always if it is one of the last slots
//!   and comes 200 ms late or more. The slot next to it can by chance be in `twice`.
//! - A copy of a shorter part is not reported. If it is one of the last slots, the last frame is
//!   that of the first copy, and one or two slots at the end can be lost.
//! - A single slot is in `twice` if it was heard for 150 ms or more, or in the place of one of
//!   the three slots after it.
//!
//! Several speakers at once:
//!
//! - They can be 6 dB apart. A tone more than about 14 dB below the strongest one is not seen,
//!   nor is one below a level of 20, which is a marker with a peak of about 40.
//! - Two that send the same code tone at once, equally loud and out of phase, both lose that
//!   slot (about one in 500).
//! - Where another speaker's slot has the same tone, the last frame is up to 6 too late, and the
//!   first can be a few too early.
//! - With three or more, `twice` can miss a slot or have one too many, and in about one report
//!   in 200 (three speakers) to 30 (five) the last slot is too high.
//! - More than five code tones at once are not decoded.
//! - Two *different* utterances of one speaker that overlap are not separated.

use std::collections::VecDeque;
use std::f32::consts::PI as PI32;
use std::f64::consts::{PI, TAU};
use std::sync::OnceLock;

use conch_voice_audio::{FRAME_LEN, SAMPLE_RATE};

/// How many speakers the code tells apart; they are numbered from 0.
pub const SPEAKERS: usize = 32;
/// How many utterances of one speaker the code tells apart; they are numbered from 0.
pub const UTTERANCES: usize = 1024;
/// The longest utterance, in slots.
pub const MAX_SLOTS: usize = 128;
/// Frames of 10 ms in a slot.
pub const SLOT_FRAMES: usize = 10;

/// Code tones. The number is also the modulus of the shift between speakers.
const TONES: usize = 24;
/// Consecutive slots whose code tones all differ, and the slots a search looks up at once.
const DISTINCT: usize = 4;
/// Samples in a slot, at [`SAMPLE_RATE`].
const SLOT_LEN: usize = SLOT_FRAMES * FRAME_LEN;
/// Samples over which a slot rises and falls (5 ms).
const RAMP_LEN: usize = FRAME_LEN / 2;

/// Evidence needed for a sequence whose identifying tone is heard, in bits. There are 2^22
/// speakers, utterances and slots to choose from.
const ACCEPT_BITS: f32 = 30.0;
/// The same without the identifying tone.
const ACCEPT_BITS_UNCONFIRMED: f32 = 44.0;
/// How far a rival sequence that explains the same tones must stay behind.
const MARGIN_BITS: f32 = 4.0;
/// What a slot that should be there and is not takes away, once the name is known.
const GAP_BITS: f32 = 1.0;
/// The same while the name is still looked for. Sequences that fit by chance have many holes: at
/// one bit, the wrong names seen had 3 to 6 of them in 11 to 14 slots, and 30.1 to 31.3 bits.
const HOLE_BITS: f32 = 2.5;

// ------------------------------------------------------------------ the code

fn speaker_hz(speaker: usize) -> f64 {
    300.0 + 20.0 * speaker as f64
}

fn code_hz(tone: usize) -> f64 {
    let tone = tone as f64;
    1050.0 + 85.0 * tone + 0.65 * tone * tone
}

/// One step of the splitmix64 generator: the code must be the same in every build.
fn next_random(state: &mut u64) -> u64 {
    *state = state.wrapping_add(0x9e37_79b9_7f4a_7c15);
    let mut z = *state;
    z = (z ^ (z >> 30)).wrapping_mul(0xbf58_476d_1ce4_e5b9);
    z = (z ^ (z >> 27)).wrapping_mul(0x94d0_49bb_1331_11eb);
    z ^ (z >> 31)
}

/// The two books of sequences, and where each run of [`DISTINCT`] tones occurs in them.
struct Code {
    /// The tone of (book, utterance, slot), before the shift by speaker.
    tones: Vec<u8>,
    /// Where the places of a run start in `places`, by [`Code::key`]; one more than the keys.
    starts: Vec<u32>,
    /// Index into `tones` of the first slot of the run.
    places: Vec<u32>,
}

impl Code {
    fn get() -> &'static Self {
        static CODE: OnceLock<Code> = OnceLock::new();
        CODE.get_or_init(Self::build)
    }

    fn build() -> Self {
        let books = SPEAKERS.div_ceil(TONES);
        let mut tones: Vec<u8> = Vec::with_capacity(books * UTTERANCES * MAX_SLOTS);
        for sequence in 0..books * UTTERANCES {
            let mut random = sequence as u64;
            for slot in 0..MAX_SLOTS {
                let recent = &tones[tones.len() - slot.min(DISTINCT - 1)..];
                let mut free = (0..TONES as u8).filter(|tone| !recent.contains(tone));
                let pick = next_random(&mut random) % (TONES - recent.len()) as u64;
                // There is always such a tone: `pick` is less than the number of free ones.
                let tone = free.nth(pick as usize).unwrap_or(0);
                tones.push(tone);
            }
        }

        // A counting sort of all runs by key.
        let runs = || {
            (0..tones.len())
                .filter(|at| at % MAX_SLOTS <= MAX_SLOTS - DISTINCT)
                .map(|at| {
                    (
                        at,
                        Self::key(std::array::from_fn(|i| usize::from(tones[at + i]))),
                    )
                })
        };
        let mut starts = vec![0u32; TONES.pow(DISTINCT as u32 - 1) + 1];
        for (_, key) in runs() {
            starts[key + 1] += 1;
        }
        for key in 1..starts.len() {
            starts[key] += starts[key - 1];
        }
        let mut next = starts.clone();
        let mut places = vec![0u32; next[next.len() - 1] as usize];
        for (at, key) in runs() {
            places[next[key] as usize] = at as u32;
            next[key] += 1;
        }
        Self {
            tones,
            starts,
            places,
        }
    }

    /// A run by the steps between its tones, which are the same for every speaker of a book.
    fn key(run: [usize; DISTINCT]) -> usize {
        run.windows(2).fold(0, |key, pair| {
            key * TONES + (pair[1] + TONES - pair[0]) % TONES
        })
    }

    fn tone(&self, id: Id, slot: usize) -> usize {
        let sequence = (id.speaker / TONES) * UTTERANCES + id.utterance;
        (usize::from(self.tones[sequence * MAX_SLOTS + slot]) + id.speaker) % TONES
    }

    /// Everyone who sends these four tones in a row, with the slot of the first.
    fn find(&self, run: [usize; DISTINCT]) -> impl Iterator<Item = (Id, usize)> + '_ {
        let key = Self::key(run);
        let range = self.starts[key] as usize..self.starts[key + 1] as usize;
        self.places[range].iter().filter_map(move |&at| {
            let at = at as usize;
            let sequence = at / MAX_SLOTS;
            let shift = (run[0] + TONES - usize::from(self.tones[at])) % TONES;
            let id = Id {
                speaker: sequence / UTTERANCES * TONES + shift,
                utterance: sequence % UTTERANCES,
            };
            (id.speaker < SPEAKERS).then_some((id, at % MAX_SLOTS))
        })
    }
}

/// Whose utterance, and which.
#[derive(Clone, Copy, PartialEq, Eq, Debug)]
struct Id {
    speaker: usize,
    utterance: usize,
}

// ------------------------------------------------------------------ the generator

/// The frames of one utterance: an iterator of [`SLOT_FRAMES`] frames a slot.
pub struct Marker {
    id: Id,
    slots: usize,
    /// Level of each of the two tones.
    level: f64,
    next_frame: usize,
}

impl Marker {
    /// An utterance of `slots` slots whose samples stay within `peak`. `None` if the speaker
    /// or the utterance number is out of range, or the length is 0 or over [`MAX_SLOTS`].
    pub fn new(speaker: usize, utterance: usize, slots: usize, peak: i16) -> Option<Self> {
        let known = speaker < SPEAKERS && utterance < UTTERANCES;
        (known && (1..=MAX_SLOTS).contains(&slots)).then(|| Self {
            id: Id { speaker, utterance },
            slots,
            level: f64::from(peak).abs() / 2.0,
            next_frame: 0,
        })
    }
}

impl Iterator for Marker {
    type Item = [i16; FRAME_LEN];

    fn next(&mut self) -> Option<Self::Item> {
        let slot = self.next_frame / SLOT_FRAMES;
        if slot >= self.slots {
            return None;
        }
        let from = self.next_frame % SLOT_FRAMES * FRAME_LEN;
        self.next_frame += 1;

        let mut random =
            !((self.id.speaker * UTTERANCES + self.id.utterance) * MAX_SLOTS + slot) as u64;
        let mut phase = || (next_random(&mut random) >> 11) as f64 / (1u64 << 53) as f64 * TAU;
        let step = TAU / f64::from(SAMPLE_RATE);
        let code_tone = Code::get().tone(self.id, slot);
        let speaker = (speaker_hz(self.id.speaker) * step, phase());
        let code = (code_hz(code_tone) * step, phase());
        Some(std::array::from_fn(|i| {
            let at = from + i;
            let edge = at.min(SLOT_LEN - 1 - at);
            let envelope = if edge < RAMP_LEN {
                0.5 - 0.5 * (PI * edge as f64 / RAMP_LEN as f64).cos()
            } else {
                1.0
            };
            let tone = |(w, phase): (f64, f64)| (w * at as f64 + phase).sin();
            (self.level * envelope * (tone(speaker) + tone(code))) as i16
        }))
    }
}

// ------------------------------------------------------------------ the filters

/// The analyser works at 8 kHz: every sixth sample, after a low-pass filter.
const DECIMATION: usize = 6;
const LOW_RATE: f64 = SAMPLE_RATE as f64 / DECIMATION as f64;
const LOW_PASS_LEN: usize = 120;
/// Where low-rate sample 0 lies among the samples received: the middle of the filter.
const LOW_ORIGIN: f64 = DECIMATION as f64 - 1.0 - (LOW_PASS_LEN as f64 - 1.0) / 2.0;

/// Low-rate samples between two looks at the code tones: a hop of 5 ms.
const HOP: usize = 40;
/// Low-rate samples in one look: 20 ms.
const WINDOW: usize = 160;
/// Hops in a slot.
const SLOT: i64 = 20;
/// Milliseconds in a hop.
const HOP_MS: f32 = 5.0;

/// A tone below this level (of 32767) is silence.
const FLOOR: f32 = 20.0;
/// A tone sounds if it has this share of the strongest one within [`REACH`] hops...
const SHARE: f32 = 0.2;
const REACH: i64 = 20;
/// ...and this many times the level of the median tone, so noise has no tones.
const PROMINENCE: f32 = 3.0;

/// The filters' coefficients.
struct Filters {
    low_pass: Vec<f32>,
    /// Cosine and sine of each code tone, windowed and scaled to give the tone's level.
    tones: Vec<[(f32, f32); WINDOW]>,
}

impl Filters {
    fn get() -> &'static Self {
        static FILTERS: OnceLock<Filters> = OnceLock::new();
        FILTERS.get_or_init(Self::build)
    }

    fn build() -> Self {
        // A windowed sinc, 6 dB down at 4 kHz. What it folds back is above 4650 Hz.
        let middle = (LOW_PASS_LEN as f64 - 1.0) / 2.0;
        let low_pass: Vec<f64> = (0..LOW_PASS_LEN)
            .map(|i| {
                let x = PI * (i as f64 - middle) / DECIMATION as f64;
                let hamming = 0.54 + 0.46 * (PI * (i as f64 - middle) / (middle + 1.0)).cos();
                x.sin() / x * hamming
            })
            .collect();
        let gain: f64 = low_pass.iter().sum();
        let tones = (0..TONES)
            .map(|tone| {
                let step = TAU * code_hz(tone) / LOW_RATE;
                std::array::from_fn(|i| {
                    let hann = 1.0 - (TAU * (i as f64 + 0.5) / WINDOW as f64).cos();
                    let (sin, cos) = (step * i as f64).sin_cos();
                    let scale = 2.0 * hann / WINDOW as f64;
                    ((cos * scale) as f32, (sin * scale) as f32)
                })
            })
            .collect();
        Self {
            low_pass: low_pass.iter().map(|c| (c / gain) as f32).collect(),
            tones,
        }
    }
}

/// The last part of an endless row of values, by position from the start. A position that is
/// not there any more, or not yet, reads as zero.
struct History<T> {
    first: i64,
    values: VecDeque<T>,
}

impl<T: Copy + Default> History<T> {
    fn new() -> Self {
        Self {
            first: 0,
            values: VecDeque::new(),
        }
    }

    /// The position the next value gets.
    fn end(&self) -> i64 {
        self.first + self.values.len() as i64
    }

    fn push(&mut self, value: T, keep: i64) {
        self.values.push_back(value);
        while self.values.len() as i64 > keep {
            self.values.pop_front();
            self.first += 1;
        }
    }

    fn at(&self, position: i64) -> T {
        usize::try_from(position - self.first)
            .ok()
            .and_then(|i| self.values.get(i).copied())
            .unwrap_or_default()
    }
}

// ------------------------------------------------------------------ the analyser

/// One utterance as it arrived.
#[derive(Clone, PartialEq, Debug)]
pub struct Utterance {
    pub speaker: usize,
    pub utterance: usize,
    /// The first and last slot received.
    pub first_slot: usize,
    pub last_slot: usize,
    /// Slots between the first and the last that did not arrive.
    pub missing: Vec<usize>,
    /// Slots that arrived twice.
    pub twice: Vec<usize>,
    /// How much later a second copy of the utterance arrived, in milliseconds, if one did. It may
    /// be a copy of a part: `twice` says which slots.
    pub duplicate_ms: Option<f32>,
    /// The frames given to [`Analyser::push`], counted from 0, that hold the first and the
    /// last of the marker's audio.
    pub first_frame: u64,
    pub last_frame: u64,
}

/// An utterance that is still being received.
struct Group {
    id: Id,
    /// Its tracks: where its slot 0 lies, in hops, even if that was not heard. There is more
    /// than one if it arrives twice, or if its audio was held up in the middle.
    tracks: Vec<i64>,
    /// The end of the last slot heard, in hops, not counting one after a longer gap: that may be
    /// another speaker's tone. Up to here, and one slot on, the tones of the sequence are taken
    /// for its own.
    heard_until: i64,
    /// It was reported and stays only to explain the tones it sent.
    over: bool,
}

/// How many hops of analysis are kept: the longest utterance, a copy of it and the wait.
const KEEP: i64 = MAX_SLOTS as i64 * SLOT + 1200;
/// Hops after the last slot heard at which an utterance is over. By then the same speaker's next
/// one is known, and its tones are not taken for more of this one.
const OVER: i64 = 400;
/// Hops after which it is forgotten.
const FORGOTTEN: i64 = 500;
/// Hops by which a search can correct where a slot starts.
const ALIGN: i64 = 12;
/// Hops of its slot in which a tone must sound for the slot to count as heard.
const HEARD: u32 = 10;
/// Hops of its slots in which the tones of a new sequence must sound on average. Without this,
/// a sequence put together from halves of slots can be a wrong name. It is rare, about once in
/// 30,000 utterances under heavy damage, but it happens on a single speaker's track too.
const FIT: f32 = 16.0;
/// A slot that starts this close to a known track's, in hops, holds that track's tone.
const EXPLAINED: i64 = 14;
/// Hops for which such a slot at least sounds in the other one.
const OVERLAP: u32 = 5;
/// Hops that are as good as all of them: a place is not better for one hop more.
const FULL: u32 = 18;
/// Hops of sound that make a slot heard twice.
const TWICE: u32 = 30;
/// Two tracks of one utterance less than this apart are one, unless the first has gone quiet.
const SAME_TRACK: i64 = 20;
/// How far from the first copy a second one is looked for, in hops.
const COPY_REACH: i64 = 70;
/// What it costs, in bits, to look for the next slot up to [`SLIP`] hops from its place, and
/// up to [`COPY_REACH`] hops from it: about log2 of the places tried, with some to spare.
const SLIP_BITS: f32 = 5.0;
const SHIFT_BITS: f32 = 8.0;
/// Half a slot, in hops: a slot starts at least this long after the one before it.
const SLIP: usize = 10;
/// Evidence needed for a copy of a part of the utterance, in bits: 2^8 places to look for it,
/// and as much to spare.
const COPY_BITS: f32 = 16.0;
/// Slots that lie this close to the same track, in hops, are of one run.
const SLIGHT: i64 = 3;
/// How many slots in a row show a copy of a part of the utterance.
const PART: usize = 7;
/// The least share of its usual level that a speaker's identifying tone has in a slot.
const OWN: f32 = 0.35;
/// From half level to half level, a slot is this long, in milliseconds.
const SLOT_MS: f32 = 95.0;
/// Two copies closer than this are reported as one.
const MIN_COPY_MS: f32 = 13.0;
/// More code tones than this at one moment are not searched.
const MAX_TONES: u32 = 5;

/// Finds markers in received audio. One analyser takes one stream of audio, in which several
/// speakers may overlap.
pub struct Analyser {
    code: &'static Code,
    filters: &'static Filters,
    /// The last received samples, for the low-pass filter.
    input: Vec<f32>,
    /// Low-rate samples.
    low: History<f32>,
    /// Level of each code tone, by hop.
    levels: History<[f32; TONES]>,
    /// The strongest of them, by hop.
    peaks: History<f32>,
    /// The tones that sound, one bit each, by hop.
    sounding: History<u32>,
    /// The tones that sound for at least [`HEARD`] of the [`SLOT`] hops from here, by hop.
    slots: History<u32>,
    groups: Vec<Group>,
}

impl Default for Analyser {
    fn default() -> Self {
        Self::new()
    }
}

impl Analyser {
    pub fn new() -> Self {
        Self {
            code: Code::get(),
            filters: Filters::get(),
            input: vec![0.0; LOW_PASS_LEN - DECIMATION],
            low: History::new(),
            levels: History::new(),
            peaks: History::new(),
            sounding: History::new(),
            slots: History::new(),
            groups: Vec::new(),
        }
    }

    /// Takes the next 10 ms and returns the utterances that ended about 2.3 s ago.
    pub fn push(&mut self, frame: &[i16; FRAME_LEN]) -> Vec<Utterance> {
        self.input.extend(frame.iter().map(|&s| f32::from(s)));
        let taken = self.input.len() - (LOW_PASS_LEN - DECIMATION);
        for at in (0..taken).step_by(DECIMATION) {
            let window = &self.input[at..at + LOW_PASS_LEN];
            let sample = dot(window, &self.filters.low_pass);
            self.low.push(sample, (KEEP + SLOT) * HOP as i64);
        }
        self.input.drain(..taken);

        let mut over = Vec::new();
        while self.low.end() >= self.levels.end() * HOP as i64 + (HOP + WINDOW) as i64 / 2 {
            self.hop();
            over.append(&mut self.close());
        }
        over
    }

    /// Ends the audio and returns the utterances not reported yet.
    pub fn finish(mut self) -> Vec<Utterance> {
        let mut over = Vec::new();
        // Enough silence for every slot received to be looked at and every group to close.
        for _ in 0..(OVER + 4 * SLOT) / 2 {
            over.append(&mut self.push(&[0; FRAME_LEN]));
        }
        over
    }

    /// How many tracks are kept, all groups together: the only thing here that could grow.
    #[cfg(test)]
    pub fn tracks_kept(&self) -> usize {
        self.groups.iter().map(|group| group.tracks.len()).sum()
    }

    /// Looks at the next 5 ms. Everything after the levels runs behind, for what it needs to
    /// know of the audio that follows.
    fn hop(&mut self) {
        // The window is centred on the hop.
        let from = self.levels.end() * HOP as i64 + (HOP as i64 - WINDOW as i64) / 2;
        let window: [f32; WINDOW] = std::array::from_fn(|i| self.low.at(from + i as i64));
        let levels: [f32; TONES] = std::array::from_fn(|tone| {
            let (mut re, mut im) = (0.0, 0.0);
            for (sample, (cos, sin)) in window.iter().zip(&self.filters.tones[tone]) {
                re += sample * cos;
                im += sample * sin;
            }
            re.hypot(im)
        });
        self.levels.push(levels, KEEP);
        self.peaks
            .push(levels.iter().copied().fold(0.0, f32::max), KEEP);

        // Which tones sound, once the levels around the hop are known.
        let hop = self.sounding.end();
        if hop + REACH >= self.levels.end() {
            return;
        }
        let strongest = (hop - REACH..=hop + REACH)
            .map(|h| self.peaks.at(h))
            .fold(0.0, f32::max);
        let levels = self.levels.at(hop);
        let mut sorted = levels;
        sorted.sort_unstable_by(f32::total_cmp);
        let least = (SHARE * strongest)
            .max(PROMINENCE * sorted[TONES / 2])
            .max(FLOOR);
        let mask = (0..TONES).filter(|&tone| levels[tone] >= least);
        self.sounding
            .push(mask.fold(0, |m, tone| m | 1 << tone), KEEP);

        // Which tones fill a slot, once the slot's hops are known.
        let start = self.slots.end();
        if start + SLOT > self.sounding.end() {
            return;
        }
        let mask = (0..TONES).filter(|&tone| self.count(tone, start, start + SLOT) >= HEARD);
        self.slots.push(mask.fold(0, |m, tone| m | 1 << tone), KEEP);

        self.search(start - ALIGN - 1);
    }

    /// In how many of the hops a tone sounds.
    fn count(&self, tone: usize, from: i64, to: i64) -> u32 {
        (from..to)
            .map(|hop| self.sounding.at(hop) >> tone & 1)
            .sum()
    }

    /// Whether a tone fills the slot that starts here.
    fn fills(&self, tone: usize, start: i64) -> bool {
        self.slots.at(start) >> tone & 1 == 1
    }

    /// What it says that one given tone fills the slot that starts here, in bits.
    fn worth(&self, start: i64) -> f32 {
        ((TONES - DISTINCT + 1) as f32 / self.slots.at(start).count_ones().max(1) as f32).log2()
    }

    /// The tones that fill the slot that starts here and belong to no known track.
    fn unexplained(&self, start: i64) -> u32 {
        let explained = |mask, group| mask | self.explained(group, start);
        self.slots.at(start) & !self.groups.iter().fold(0, explained)
    }

    /// The tones that a group's tracks put into the slot that starts here.
    fn explained(&self, group: &Group, start: i64) -> u32 {
        let mut mask = 0;
        if start > group.heard_until + SLOT {
            return mask;
        }
        for &track in &group.tracks {
            // The two slots of the track that this one overlaps.
            let slot = (start - track).div_euclid(SLOT);
            for slot in [slot, slot + 1] {
                let apart = start - (track + slot * SLOT);
                if let Some(slot) = slot_number(slot)
                    && apart.abs() <= EXPLAINED
                {
                    mask |= 1 << self.code.tone(group.id, slot);
                }
            }
        }
        mask
    }

    /// Looks for sequences whose newest slot starts at this hop.
    fn search(&mut self, start: i64) {
        // What is known already goes on.
        for group in &mut self.groups {
            for &track in &group.tracks {
                let since = start - track;
                if since.rem_euclid(SLOT) == 0
                    && let Some(slot) = slot_number(since.div_euclid(SLOT))
                    && self.slots.at(start) >> self.code.tone(group.id, slot) & 1 == 1
                    && start <= group.heard_until + 2 * SLOT
                {
                    group.heard_until = start + SLOT;
                }
            }
        }

        let masks: [u32; DISTINCT] =
            std::array::from_fn(|i| self.unexplained(start - (DISTINCT - 1 - i) as i64 * SLOT));
        if masks
            .iter()
            .any(|mask| !(1..=MAX_TONES).contains(&mask.count_ones()))
        {
            return;
        }
        // The tones that are free to speak for a new sequence, from this slot back.
        let free: Vec<u32> = (0..MAX_SLOTS as i64)
            .map(|back| self.unexplained(start - back * SLOT))
            .collect();
        let mut found: Vec<Candidate> = Vec::new();
        for a in bits(masks[0]) {
            for b in bits(masks[1]) {
                for c in bits(masks[2]) {
                    for d in bits(masks[3]) {
                        let run = [a, b, c, d];
                        found.extend(self.code.find(run).map(|(id, first)| {
                            let slot = first + DISTINCT - 1;
                            let (bits, slots) = self.evidence(id, slot, start, &free);
                            Candidate {
                                id,
                                slot,
                                run,
                                bits,
                                slots,
                            }
                        }));
                    }
                }
            }
        }
        for candidate in &found {
            if candidate.bits < ACCEPT_BITS {
                continue;
            }
            let rival = found.iter().any(|other| {
                (other.id, other.slot) != (candidate.id, candidate.slot)
                    && other.bits > candidate.bits - MARGIN_BITS
                    && other.run.iter().zip(candidate.run).any(|(&o, c)| o == c)
            });
            if rival {
                continue;
            }
            if candidate.bits < ACCEPT_BITS_UNCONFIRMED && !self.confirmed(candidate, start) {
                continue;
            }
            self.accept(candidate, start);
        }
    }

    /// How well the slots up to this one fit a sequence: the evidence in bits, and how many
    /// slots back it reaches. A tone that a known track explains says nothing, or a sequence that
    /// fits the end of the last utterance by chance would beat the one that has just started.
    fn evidence(&self, id: Id, slot: usize, start: i64, free: &[u32]) -> (f32, usize) {
        let (mut sum, mut best) = (0.0, (0.0, 0));
        for (back, free) in free.iter().enumerate().take(slot + 1) {
            let start = start - back as i64 * SLOT;
            let tone = self.code.tone(id, slot - back);
            if self.fills(tone, start) {
                if free >> tone & 1 == 1 {
                    sum += self.worth(start);
                }
                if sum > best.0 {
                    best = (sum, back + 1);
                }
            } else {
                sum -= HOLE_BITS;
                if sum < best.0 - 8.0 {
                    break;
                }
            }
        }
        best
    }

    /// Whether the speaker's identifying tone is there as well.
    fn confirmed(&self, candidate: &Candidate, start: i64) -> bool {
        let mut shares: Vec<f32> = (0..candidate.slots)
            .map(|back| {
                let start = start - back as i64 * SLOT;
                let tone = self.code.tone(candidate.id, candidate.slot - back);
                let code = self.levels.at(start + SLOT / 2)[tone].max(FLOOR);
                self.speaker_level(candidate.id.speaker, start) / code
            })
            .collect();
        percentile(&mut shares, 0.5) >= 0.3
    }

    /// The level of a speaker's identifying tone in the slot that starts here.
    fn speaker_level(&self, speaker: usize, start: i64) -> f32 {
        let len = SLOT as usize * HOP;
        let step = (TAU * speaker_hz(speaker) / LOW_RATE) as f32;
        let (mut re, mut im) = (0.0, 0.0);
        for i in 0..len {
            let hann = 1.0 - (2.0 * PI32 * (i as f32 + 0.5) / len as f32).cos();
            let sample = self.low.at(start * HOP as i64 + i as i64) * hann;
            let (sin, cos) = (step * i as f32).sin_cos();
            re += sample * cos;
            im += sample * sin;
        }
        2.0 * re.hypot(im) / len as f32
    }

    /// Adds the track a candidate stands for, unless it is known.
    fn accept(&mut self, candidate: &Candidate, start: i64) {
        // The search strikes as soon as half a slot fits. Take the best fit nearby.
        let fit = |shift: i64| -> u32 {
            (0..candidate.slots)
                .map(|back| {
                    let from = start + shift - back as i64 * SLOT;
                    let tone = self.code.tone(candidate.id, candidate.slot - back);
                    self.count(tone, from, from + SLOT)
                })
                .sum()
        };
        let mut best = (0, 0);
        for shift in -ALIGN..=ALIGN {
            let fit = fit(shift);
            if fit > best.0 {
                best = (fit, shift);
            }
        }
        let slots = (0..candidate.slots).filter(|&back| {
            let from = start + best.1 - back as i64 * SLOT;
            self.fills(self.code.tone(candidate.id, candidate.slot - back), from)
        });
        if (best.0 as f32) < FIT * slots.count() as f32 {
            return;
        }
        let newest = start + best.1;
        let origin = newest - candidate.slot as i64 * SLOT;

        let heard_until = newest + SLOT;
        let known = self
            .groups
            .iter()
            .position(|g| g.id == candidate.id && !g.over);
        let Some(known) = known else {
            self.groups.push(Group {
                id: candidate.id,
                tracks: vec![origin],
                heard_until,
                over: false,
            });
            return;
        };
        let covered = self.groups[known].tracks.iter().any(|&track| {
            let apart = (track - origin).abs();
            let recent = (0..5).filter(|&back| {
                let since = start - track - back * SLOT;
                let slot = since.div_euclid(SLOT);
                slot_number(slot).is_some_and(|number| {
                    let tone = self.code.tone(candidate.id, number);
                    self.fills(tone, track + slot * SLOT)
                })
            });
            apart <= 2 || (apart < SAME_TRACK && recent.count() >= 2)
        });
        let group = &mut self.groups[known];
        group.heard_until = group.heard_until.max(heard_until);
        if !covered {
            group.tracks.push(origin);
        }
    }

    /// Reports the utterances that are over.
    fn close(&mut self) -> Vec<Utterance> {
        let now = self.slots.end() - ALIGN - 1;
        self.groups
            .retain(|group| now <= group.heard_until + FORGOTTEN);
        // While one name keeps coming its group stays, but a track whose last slot has left the
        // history is no use. A group is never left without tracks: it is forgotten long before.
        let oldest = now - KEEP - MAX_SLOTS as i64 * SLOT;
        for group in &mut self.groups {
            group.tracks.retain(|&track| track >= oldest);
        }
        let mut reports = Vec::new();
        for at in 0..self.groups.len() {
            let group = &self.groups[at];
            if !group.over && now > group.heard_until + OVER {
                reports.extend(self.report(group));
                self.groups[at].over = true;
            }
        }
        reports
    }

    // -------------------------------------------------------------- the report

    /// Goes over the whole utterance once more, now that its name is known.
    fn report(&self, group: &Group) -> Option<Utterance> {
        let id = group.id;
        let mut heard = self.follow(group);
        if heard.is_empty() {
            return None;
        }
        let copy_ms = self.find_copies(group, &mut heard);
        let usual = self.confirm(id, &mut heard);

        // Runs of slots that lie where the first of them says.
        let mut runs: Vec<(i64, Vec<usize>)> = Vec::new();
        for slot in &heard {
            let origin = slot.start - slot.number as i64 * SLOT;
            match runs.last_mut() {
                Some((known, run)) if (*known - origin).abs() <= SLIGHT => run.push(slot.number),
                _ => runs.push((origin, vec![slot.number])),
            }
        }
        let first = runs.iter().filter_map(|(origin, run)| {
            let origin = origin + self.aligned(id, *origin, run.iter());
            Some(self.starts(id, *run.first()?, origin))
        });
        let last = runs.iter().filter_map(|(origin, run)| {
            let origin = origin + self.aligned(id, *origin, run.iter().rev());
            Some(self.ends(id, *run.last()?, origin))
        });
        let first = first.fold(f64::INFINITY, f64::min);
        let mut last = last.fold(0.0, f64::max);
        for slot in &heard {
            if let Some(late) = slot.copy {
                let origin = slot.start + late - slot.number as i64 * SLOT;
                last = self.ends(id, slot.number, origin).max(last);
            }
        }

        let mut received = [false; MAX_SLOTS];
        let mut twice = [false; MAX_SLOTS];
        for slot in &heard {
            received[slot.number] = true;
            twice[slot.number] = slot.copy.is_some();
        }
        // Where audio was held up, slots may have been heard before and after it.
        let mut windows: Vec<(i64, Vec<usize>)> = Vec::new();
        for (origin, run) in &runs {
            for slot in self.replays(id, *origin, run) {
                twice[slot] = true;
            }
            windows.push((*origin, self.widened(id, *origin, run, usual)));
        }
        // Anything else that was recognised by itself has a track of its own.
        let origins = heard.iter().flat_map(|slot| {
            let origin = slot.start - slot.number as i64 * SLOT;
            [origin, origin + slot.copy.unwrap_or(0)]
        });
        let origins: Vec<i64> = origins.collect();
        for &track in &group.tracks {
            if origins.iter().all(|o| (track - o).abs() >= SAME_TRACK) {
                let slots = self.confirmed_slots(id, track);
                slots.iter().for_each(|&slot| received[slot] = true);
                windows.push((track, slots));
            }
        }
        let first_slot = received.iter().position(|&r| r)?;
        let last_slot = received.iter().rposition(|&r| r)?;
        let numbers = |wanted: &dyn Fn(usize) -> bool| -> Vec<usize> {
            (first_slot..=last_slot).filter(|&s| wanted(s)).collect()
        };
        let frame = |low: f64| {
            let sample = low * DECIMATION as f64 + LOW_ORIGIN;
            (sample.max(0.0) / FRAME_LEN as f64) as u64
        };
        Some(Utterance {
            speaker: id.speaker,
            utterance: id.utterance,
            first_slot,
            last_slot,
            missing: numbers(&|slot| !received[slot]),
            twice: numbers(&|slot| twice[slot] || self.sounds_twice(id, slot, &windows)),
            duplicate_ms: copy_ms,
            first_frame: frame(first),
            last_frame: frame(last),
        })
    }

    /// Follows the utterance from slot to slot, also where the audio was held up or skipped in
    /// between: the path with the most evidence, if a shift costs as much as finding it by
    /// chance. The slots heard on it, in order.
    fn follow(&self, group: &Group) -> Vec<Heard> {
        /// The best path that ends with one slot in one place.
        #[derive(Clone, Copy)]
        struct Step {
            bits: f32,
            heard: bool,
            /// Slot number and place of the step before, unless the path starts here.
            before: Option<(usize, usize)>,
        }
        let Some(&least) = group.tracks.iter().min() else {
            return Vec::new();
        };
        let most = group.tracks.iter().fold(least, |most, &t| most.max(t));
        let base = least - COPY_REACH;
        let places = (most + COPY_REACH - base) as usize + 1;
        let slots = ((self.slots.end() - base) / SLOT) as usize;

        let usual = self.usual_level(group);
        // Measured where needed, once for all starts that are this close.
        const NEAR: i64 = 5;
        let mut own: Vec<Option<bool>> = vec![None; (slots + 2) * SLOT as usize + places];
        let mut has_own_tone = |start: i64| {
            let near = (start - base + SLOT) / NEAR;
            *own[near as usize].get_or_insert_with(|| {
                let start = base - SLOT + near * NEAR + NEAR / 2;
                self.speaker_level(group.id.speaker, start) >= OWN * usual
            })
        };

        let mut rows: Vec<Vec<Step>> = Vec::new();
        // For each slot and place, the best place of that slot that is not later.
        let mut tops: Vec<Vec<usize>> = Vec::new();
        let mut best = (0.0, 0, 0);
        for number in 0..MAX_SLOTS.min(slots) {
            let tone = self.code.tone(group.id, number);
            let origin = |place: usize| base + place as i64;
            let start = |place: usize| origin(place) + number as i64 * SLOT;
            let mut count = self.count(tone, start(0) - 1, start(0) + SLOT - 1);
            let mut row: Vec<Step> = Vec::with_capacity(places);
            for place in 0..places {
                let at = start(place);
                count += self.count(tone, at + SLOT - 1, at + SLOT);
                count -= self.count(tone, at - 1, at);

                let mut step = (0.0, None);
                let mut consider = |back: usize, place: usize, cost: f32| {
                    if let Some(number) = number.checked_sub(back) {
                        let bits = rows[number][place].bits - cost;
                        if bits > step.0 {
                            step = (bits, Some((number, place)));
                        }
                    }
                };
                consider(1, place, 0.0);
                for near in place.saturating_sub(SLIP)..places.min(place + SLIP + 1) {
                    consider(1, near, SLIP_BITS);
                }
                // Any shift, but this slot has to start at least half a slot after the other.
                for back in 1..=(number.min(COPY_REACH as usize / SLOT as usize + 2)) {
                    let latest = place + back * SLOT as usize - SLIP;
                    let top = tops[number - back][latest.min(places - 1)];
                    consider(back, top, SHIFT_BITS + (back - 1) as f32 * GAP_BITS);
                }

                let heard = count >= HEARD && self.heard(group.id, number, origin(place));
                // Without the identifying tone it is another speaker's. Two copies can cancel that
                // tone in a slot, but then it is there half a slot earlier and later.
                let half = SLOT / 2;
                let own = heard
                    && (has_own_tone(at) || has_own_tone(at - half) && has_own_tone(at + half));
                let evidence = if heard && !own {
                    0.0
                } else if heard {
                    self.worth(at) * count.min(FULL) as f32 / FULL as f32
                } else {
                    -GAP_BITS
                };
                let bits = step.0 + evidence;
                if heard && bits > best.0 {
                    best = (bits, number, place);
                }
                let before = step.1;
                row.push(Step {
                    bits,
                    heard,
                    before,
                });
            }
            let mut top = 0;
            tops.push(Vec::from_iter((0..places).map(|place| {
                if row[place].bits > row[top].bits {
                    top = place;
                }
                top
            })));
            rows.push(row);
        }

        let mut path = Vec::new();
        let mut next = (best.0 > 0.0).then_some((best.1, best.2));
        while let Some((number, place)) = next {
            let step = rows[number][place];
            if step.heard {
                path.push(Heard {
                    number,
                    start: base + place as i64 + number as i64 * SLOT,
                    copy: None,
                });
            }
            next = step.before;
        }
        path.reverse();
        path
    }

    /// Looks for a second copy of the slots, and marks those that have one. Returns how much
    /// later it comes, in milliseconds.
    fn find_copies(&self, group: &Group, heard: &mut Vec<Heard>) -> Option<f32> {
        let origins = heard
            .iter()
            .map(|slot| slot.start - slot.number as i64 * SLOT);
        let origins = origins.chain(group.tracks.iter().copied());
        let (least, most) = origins.fold((i64::MAX, i64::MIN), |(least, most), origin| {
            (least.min(origin), most.max(origin))
        });
        let reach = most - least + COPY_REACH;

        // Two slots in three must agree on a copy of the whole. Then lost slots do not matter,
        // nor do other speakers, nor audio that was only held up in the middle. The slots may have
        // been followed from one copy into the other, so they are also laid on one track.
        let on_track = |&track: &i64| {
            let start = |slot: &Heard| track + slot.number as i64 * SLOT;
            Vec::from_iter(heard.iter().map(|slot| Heard {
                start: start(slot),
                ..*slot
            }))
        };
        let ways = std::iter::once(heard.clone()).chain(group.tracks.iter().map(on_track));
        let doubled = ways.filter_map(|mut slots| {
            let (shift, ms) = self.copy(group.id, &slots, reach, 0.35);
            let ms = ms?;
            let late = (ms / HOP_MS).round() as i64;
            for (slot, heard) in slots.iter_mut().zip(heard.iter()) {
                let first = [shift, 0, -late].map(|by| slot.start + by);
                let both = |start: &i64| self.both_copies(group.id, slot.number, *start, late);
                *slot = match first.into_iter().find(both) {
                    Some(start) => Heard {
                        start,
                        copy: Some(late),
                        ..*heard
                    },
                    None => *heard,
                };
            }
            Some((slots, ms))
        });
        let count = |slots: &[Heard]| slots.iter().filter(|slot| slot.copy.is_some()).count();
        let whole = doubled
            .max_by_key(|(slots, _)| count(slots))
            .filter(|(slots, _)| 2 * count(slots) >= slots.len());
        let mut copies = Vec::new();
        if let Some((slots, ms)) = whole {
            copies.push(ms);
            *heard = slots;
            // One slot starts after the other, as in `follow`. One without a copy may have been
            // found in the later of the two.
            let mut before = i64::MIN;
            heard.retain(|slot| {
                let after = slot.start >= before.saturating_add(SLOT - SLIP as i64);
                if after && slot.copy.is_some() {
                    before = slot.start;
                }
                after || slot.copy.is_none()
            });
        } else {
            // A copy of a part: six in a row out of seven agree.
            let mut marked: Vec<Option<(i64, i64)>> = vec![None; heard.len()];
            for (at, part) in heard.windows(PART).enumerate() {
                if let (shift, Some(ms)) = self.copy(group.id, part, reach, 0.2) {
                    let late = (ms / HOP_MS).round() as i64;
                    // With several speakers, six tones may be found somewhere by chance.
                    let again = part.iter().filter(|slot| {
                        self.both_copies(group.id, slot.number, slot.start + shift, late)
                    });
                    let bits: f32 = again
                        .map(|slot| self.worth(slot.start + shift + late))
                        .sum();
                    if bits >= COPY_BITS {
                        copies.push(ms);
                        marked[at..at + PART].fill(Some((shift, late)));
                    }
                }
            }
            for (slot, mark) in heard.iter_mut().zip(marked) {
                if let Some((shift, late)) = mark
                    && self.both_copies(group.id, slot.number, slot.start + shift, late)
                {
                    slot.start += shift;
                    slot.copy = Some(late);
                }
            }
        }
        if copies.is_empty() {
            return None;
        }

        // Copies that cancel each other can hide a slot; the parts of it that only one of them
        // sends are still there. This goes on from a slot with a copy to the next ones. If there
        // is a copy of the whole, a slot without one was found in a wrong place.
        let whole = 3 * count(heard) >= 2 * heard.len();
        let mut slots: [Option<Heard>; MAX_SLOTS] = [None; MAX_SLOTS];
        for slot in heard.iter() {
            slots[slot.number] = Some(*slot);
        }
        let mut next = |from: usize, to: usize| {
            let open = slots[to].is_none_or(|slot| whole && slot.copy.is_none());
            if let Some(slot) = slots[from]
                && let Some(late) = slot.copy
                && open
            {
                let start = slot.start + (to as i64 - from as i64) * SLOT;
                if self.both_copies(group.id, to, start, late) {
                    let copy = slot.copy;
                    slots[to] = Some(Heard {
                        number: to,
                        start,
                        copy,
                    });
                }
            }
        };
        (1..MAX_SLOTS).for_each(|to| next(to - 1, to));
        (1..MAX_SLOTS).rev().for_each(|from| next(from, from - 1));
        *heard = slots.into_iter().flatten().collect();
        for slot in heard.iter_mut() {
            let both = |late: &i64| self.both_copies(group.id, slot.number, slot.start, *late);
            slot.copy = slot.copy.filter(both);
        }
        Some(percentile(&mut copies, 0.5))
    }

    /// Removes slots without the speaker's identifying tone: another speaker used the code tone.
    /// Two copies can cancel the identifying tone, so where there are two, only the ends are
    /// checked, and there the tone says nothing if it is that of a copy of other slots. Returns
    /// the identifying tone's usual level.
    fn confirm(&self, id: Id, heard: &mut Vec<Heard>) -> f32 {
        let level = |slot: &Heard| {
            let level = self.speaker_level(id.speaker, slot.start);
            slot.copy.map_or(level, |late| {
                level.max(self.speaker_level(id.speaker, slot.start + late))
            })
        };
        let levels: Vec<f32> = heard.iter().map(level).collect();
        let usual = percentile(&mut levels.clone(), 0.5);
        let copies: Vec<i64> = heard
            .iter()
            .filter_map(|slot| Some(slot.start + slot.copy?))
            .collect();
        let in_a_copy = |slot: &Heard| copies.iter().any(|c| (slot.start - c).abs() < SLOT - 3);
        let good: Vec<bool> = heard
            .iter()
            .zip(levels)
            .map(|(slot, level)| match slot.copy {
                // The usual level is that of both copies, and here one may be alone.
                Some(_) => level >= OWN / 2.0 * usual,
                None => level >= OWN * usual && !in_a_copy(slot),
            })
            .collect();
        let first = good.iter().position(|&g| g).unwrap_or(0);
        let last = good.iter().rposition(|&g| g).unwrap_or(0);
        let mut at = 0..heard.len();
        heard.retain(|_| {
            at.next()
                .is_some_and(|at| good[at] || (!copies.is_empty() && (first..=last).contains(&at)))
        });
        usual
    }

    /// The usual level of the speaker's identifying tone, from what the search has found.
    fn usual_level(&self, group: &Group) -> f32 {
        let of_track = |&track: &i64| {
            let slots = self.confirmed_slots(group.id, track);
            let level = |slot| self.speaker_level(group.id.speaker, track + slot as i64 * SLOT);
            percentile(&mut slots.into_iter().map(level).collect::<Vec<_>>(), 0.5)
        };
        group.tracks.iter().map(of_track).fold(0.0, f32::max)
    }

    /// How far a few slots really lie from where a track has them, if that is not far.
    fn aligned<'a>(&self, id: Id, origin: i64, slots: impl Iterator<Item = &'a usize>) -> i64 {
        let slots = slots.take(PART).map(|&number| Heard {
            number,
            start: origin + number as i64 * SLOT,
            copy: None,
        });
        let slots: Vec<Heard> = slots.collect();
        let (shift, _) = self.copy(id, &slots, ALIGN, 0.35);
        if shift.abs() < SLIP as i64 { shift } else { 0 }
    }

    /// A run of slots and those before and after it that fill the same places nearly completely.
    fn widened(&self, id: Id, origin: i64, run: &[usize], usual: f32) -> Vec<usize> {
        let sounds = |&slot: &usize| {
            let start = origin + slot as i64 * SLOT;
            self.count(self.code.tone(id, slot), start, start + SLOT) >= FULL - 3
                && self.speaker_level(id.speaker, start) >= OWN * usual
        };
        let (Some(&first), Some(&last)) = (run.first(), run.last()) else {
            return Vec::new();
        };
        let before = (0..first).rev().take_while(sounds);
        let after = (last + 1..MAX_SLOTS).take_while(sounds);
        run.iter().copied().chain(before).chain(after).collect()
    }

    /// Whether a slot of a track was heard. Where the same speaker's previous or next utterance is
    /// heard there is nothing of this one: a tone that fits is another speaker's.
    fn heard(&self, id: Id, slot: usize, origin: i64) -> bool {
        let start = origin + slot as i64 * SLOT;
        let other = |group: &Group| {
            group.id.speaker == id.speaker
                && group.id != id
                && bits(self.explained(group, start))
                    .any(|tone| self.count(tone, start, start + SLOT) >= OVERLAP)
        };
        self.fills(self.code.tone(id, slot), start) && !self.groups.iter().any(other)
    }

    /// The slots heard on a track, from the first to the last that belong to it. A lone hit far
    /// from the others is chance: another speaker used the tone.
    fn stretch(&self, origin: i64, heard: impl Fn(usize) -> bool) -> Vec<usize> {
        let heard: Vec<bool> = (0..MAX_SLOTS).map(heard).collect();
        let (mut sum, mut from) = (0.0, 0);
        let mut best = (0.0, 0..0);
        for (slot, &heard) in heard.iter().enumerate() {
            if sum <= 0.0 {
                (sum, from) = (0.0, slot);
            }
            if heard {
                sum += self.worth(origin + slot as i64 * SLOT);
                if sum > best.0 {
                    best = (sum, from..slot + 1);
                }
            } else {
                sum -= GAP_BITS;
            }
        }
        best.1.filter(|&slot| heard[slot]).collect()
    }

    /// The slots heard on a track with the speaker's identifying tone, so that another
    /// speaker's use of the same code tone does not count.
    fn confirmed_slots(&self, id: Id, origin: i64) -> Vec<usize> {
        let on = |slot| self.heard(id, slot, origin);
        let speaker: Vec<f32> = (0..MAX_SLOTS)
            .map(|slot| {
                if on(slot) {
                    self.speaker_level(id.speaker, origin + slot as i64 * SLOT)
                } else {
                    0.0
                }
            })
            .collect();
        let slots = self.stretch(origin, on);
        let mut usual: Vec<f32> = slots.iter().map(|&slot| speaker[slot]).collect();
        let usual = percentile(&mut usual, 0.5);
        self.stretch(origin, |slot| on(slot) && speaker[slot] >= OWN * usual)
    }

    /// Lays slots on top of each other and measures how long their tones sound, as far as most of
    /// them agree. Returns how much later than given the first copy starts, in hops, and how much
    /// later than that a second one comes, in milliseconds, if there is one.
    fn copy(&self, id: Id, slots: &[Heard], reach: i64, share: f32) -> (i64, Option<f32>) {
        let profile: Vec<f32> = (-reach..reach + SLOT)
            .map(|hop| {
                let level = |slot: &Heard| {
                    self.levels.at(slot.start + hop)[self.code.tone(id, slot.number)]
                };
                let mut levels: Vec<f32> = slots.iter().map(level).collect();
                percentile(&mut levels, share)
            })
            .collect();
        let (start, end) = edges(&profile);
        let late = (end - start) * HOP_MS - SLOT_MS;
        // A level belongs to the middle of its hop and a slot reaches half level half a hop after
        // it starts, so `start` is where the first slot starts.
        let copy = (late >= MIN_COPY_MS).then_some(late);
        (start.round() as i64 - reach, copy)
    }

    /// Whether the slot that starts here was heard from each of two copies, in the part of it
    /// where the other one does not send the same tone and so cannot cancel it.
    fn both_copies(&self, id: Id, slot: usize, start: i64, late: i64) -> bool {
        let alone = late.min(SLOT);
        let tone = self.code.tone(id, slot);
        let end = start + late + SLOT;
        let heard = |from| 2 * self.count(tone, from, from + alone) >= alone as u32;
        heard(start) && heard(end - alone)
    }

    /// Whether a slot was heard for much longer than it lasts, on one track or on several.
    fn sounds_twice(&self, id: Id, slot: usize, windows: &[(i64, Vec<usize>)]) -> bool {
        let mut hops: Vec<i64> = windows
            .iter()
            .filter(|(_, slots)| slots.contains(&slot))
            .flat_map(|(origin, _)| {
                let start = origin + slot as i64 * SLOT;
                start..start + SLOT
            })
            .collect();
        hops.sort_unstable();
        hops.dedup();
        let tone = self.code.tone(id, slot);
        let sounding = hops.iter().map(|&hop| self.count(tone, hop, hop + 1));
        sounding.sum::<u32>() >= TWICE
    }

    /// The slots that were heard again in the place of one that is missing.
    fn replays(&self, id: Id, origin: i64, slots: &[usize]) -> Vec<usize> {
        let (Some(&first), Some(&last)) = (slots.first(), slots.last()) else {
            return Vec::new();
        };
        let missing = (first..=last).filter(|slot| !slots.contains(slot));
        missing
            .flat_map(|place| {
                let start = origin + place as i64 * SLOT;
                let recent = slots
                    .iter()
                    .copied()
                    .filter(move |slot| (1..DISTINCT).any(|back| slot + back == place));
                recent.filter(move |&slot| self.fills(self.code.tone(id, slot), start))
            })
            .collect()
    }

    /// Where the audio of a track starts whose first slot is given, in low-rate samples.
    fn starts(&self, id: Id, slot: usize, origin: i64) -> f64 {
        let start = origin + slot as i64 * SLOT;
        // Less than half of the slot before may have been heard as well.
        if let Some(before) = slot.checked_sub(1) {
            let tone = self.code.tone(id, before);
            let ends_here = self.count(tone, start - 4, start - 1) == 3
                && self.count(tone, start + 2, start + 4) == 0;
            if ends_here {
                return self.edges_of(tone, start - ALIGN, start + 2).0;
            }
        }
        self.edges_of(self.code.tone(id, slot), start - 3, start + SLOT)
            .0
    }

    /// Where the audio of a track ends whose last slot is given, in low-rate samples.
    fn ends(&self, id: Id, slot: usize, origin: i64) -> f64 {
        let end = origin + (slot as i64 + 1) * SLOT;
        if slot + 1 < MAX_SLOTS {
            let tone = self.code.tone(id, slot + 1);
            let starts_here =
                self.count(tone, end + 1, end + 4) == 3 && self.count(tone, end - 4, end - 2) == 0;
            if starts_here {
                return self.edges_of(tone, end - 2, end + ALIGN).1;
            }
        }
        self.edges_of(self.code.tone(id, slot), end - SLOT, end + 3)
            .1
    }

    /// Where a tone starts and ends within some hops, in low-rate samples.
    fn edges_of(&self, tone: usize, from: i64, to: i64) -> (f64, f64) {
        let levels: Vec<f32> = (from..to).map(|hop| self.levels.at(hop)[tone]).collect();
        let (start, end) = edges(&levels);
        let low = |hop: f32| (from as f64 + f64::from(hop) + 0.5) * HOP as f64;
        (low(start), low(end))
    }
}

/// A slot of an utterance that was heard, and in which hop it starts.
#[derive(Clone, Copy)]
struct Heard {
    number: usize,
    start: i64,
    /// How many hops later it was heard again.
    copy: Option<i64>,
}

/// A sequence that may be there: its slot number at the hop searched and the last four tones.
struct Candidate {
    id: Id,
    slot: usize,
    run: [usize; DISTINCT],
    bits: f32,
    /// How many slots back the evidence reaches.
    slots: usize,
}

/// A slot number, if an utterance can have it.
fn slot_number(slot: i64) -> Option<usize> {
    usize::try_from(slot).ok().filter(|&slot| slot < MAX_SLOTS)
}

fn bits(mask: u32) -> impl Iterator<Item = usize> {
    (0..TONES).filter(move |tone| mask >> tone & 1 == 1)
}

fn dot(a: &[f32], b: &[f32]) -> f32 {
    a.iter().zip(b).map(|(a, b)| a * b).sum()
}

/// The value that this share of the values stay below; 0 if there are none.
fn percentile(values: &mut [f32], share: f32) -> f32 {
    values.sort_unstable_by(f32::total_cmp);
    let at = (values.len() as f32 * share) as usize;
    values.get(at).copied().unwrap_or_default()
}

/// Where a level rises to half of what it is just after, and where it last falls to half of
/// what it was just before, as positions between the values.
fn edges(levels: &[f32]) -> (f32, f32) {
    let least = 0.25 * levels.iter().copied().fold(0.0, f32::max);
    let rise = |level: &dyn Fn(usize) -> f32| -> f32 {
        let from = (0..levels.len()).find(|&i| level(i) >= least).unwrap_or(0);
        let plateau = (from..levels.len().min(from + 3)).map(level);
        let half = plateau.fold(0.0, f32::max) / 2.0;
        let mut at = (from..levels.len())
            .find(|&i| level(i) >= half)
            .unwrap_or(from);
        // A weak copy may reach the least level only after a while. Its edge is before that.
        while at > 0 && level(at - 1) >= half {
            at -= 1;
        }
        if at == 0 {
            return 0.0;
        }
        let (below, above) = (level(at - 1), level(at));
        at as f32 - (above - half) / (above - below).max(f32::MIN_POSITIVE)
    };
    let last = levels.len().saturating_sub(1);
    let start = rise(&|i| levels[i]);
    let end = last as f32 - rise(&|i| levels[last - i]);
    (start, end)
}
