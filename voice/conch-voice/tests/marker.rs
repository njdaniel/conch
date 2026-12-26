//! The coded test signal of the media probes and its analyser (issue #3393): what goes in is
//! generated, damaged in a known way and must come out by name. Pure arithmetic with fixed
//! seeds: no microphone, PipeWire, network or LiveKit.

#![allow(clippy::unwrap_used, clippy::expect_used)]

#[path = "../examples/support/marker.rs"]
mod marker;

use std::f64::consts::TAU;

use conch_voice_audio::{FRAME_LEN, SAMPLE_RATE};
use marker::{Analyser, MAX_SLOTS, Marker, SLOT_FRAMES, SPEAKERS, UTTERANCES, Utterance};

const SLOT_LEN: usize = SLOT_FRAMES * FRAME_LEN;
/// The length of most utterances here: 2 s.
const SLOTS: usize = 20;
const PEAK: i16 = 12_000;
const MS: usize = SAMPLE_RATE as usize / 1000;

// ------------------------------------------------------------------ helpers

/// A small generator of random numbers, so that every run sees the same audio.
struct Random(u64);

impl Random {
    fn next(&mut self) -> u64 {
        self.0 ^= self.0 << 13;
        self.0 ^= self.0 >> 7;
        self.0 ^= self.0 << 17;
        self.0
    }

    fn below(&mut self, end: usize) -> usize {
        (self.next() >> 16) as usize % end
    }

    /// From 0 to 1.
    fn unit(&mut self) -> f64 {
        (self.next() >> 11) as f64 / (1u64 << 53) as f64
    }

    /// Normally distributed, with a standard deviation of 1.
    fn normal(&mut self) -> f64 {
        (-2.0 * (1.0 - self.unit()).ln()).sqrt() * (TAU * self.unit()).cos()
    }
}

fn samples(speaker: usize, utterance: usize, slots: usize) -> Vec<i16> {
    let marker = Marker::new(speaker, utterance, slots, PEAK).unwrap();
    marker.flatten().collect()
}

/// Adds up signals that start at a sample and have a gain, with silence around them.
fn mix(parts: &[(usize, &[i16], f64)]) -> Vec<i16> {
    let end = parts.iter().map(|(from, part, _)| from + part.len()).max();
    let mut sum = vec![0.0; end.unwrap() + 100 * MS];
    for (from, part, gain) in parts {
        for (sum, &sample) in sum[*from..].iter_mut().zip(*part) {
            *sum += f64::from(sample) * gain;
        }
    }
    sum.iter().map(|&s| s as i16).collect()
}

fn analyse(audio: &[i16]) -> Vec<Utterance> {
    let mut analyser = Analyser::new();
    let mut heard = Vec::new();
    for part in audio.chunks(FRAME_LEN) {
        let mut frame = [0; FRAME_LEN];
        frame[..part.len()].copy_from_slice(part);
        heard.append(&mut analyser.push(&frame));
    }
    heard.append(&mut analyser.finish());
    heard
}

/// Analyses audio in which exactly one utterance must be found.
fn analyse_one(audio: &[i16], id: (usize, usize), case: &str) -> Utterance {
    let mut heard = analyse(audio);
    assert_eq!(heard.len(), 1, "{case}: {heard:?}");
    let heard = heard.remove(0);
    assert_eq!((heard.speaker, heard.utterance), id, "{case}: {heard:?}");
    heard
}

/// Slots 0 to the last one, once each and without a hole.
fn assert_whole(heard: &Utterance, slots: usize, case: &str) {
    assert_eq!(heard.first_slot, 0, "{case}: {heard:?}");
    assert_eq!(heard.last_slot, slots - 1, "{case}: {heard:?}");
    assert_eq!(heard.missing, [], "{case}: {heard:?}");
    assert_eq!(heard.twice, [], "{case}: {heard:?}");
    assert_eq!(heard.duplicate_ms, None, "{case}: {heard:?}");
}

/// The first and last audio are in the frames that hold these samples, or in the next ones.
fn assert_edges(heard: &Utterance, first: usize, last: usize, case: &str) {
    for (name, frame, sample) in [
        ("first", heard.first_frame, first),
        ("last", heard.last_frame, last),
    ] {
        let apart = frame.abs_diff((sample / FRAME_LEN) as u64);
        assert!(
            apart <= 1,
            "{case}: {name} audio is {apart} frames off: {heard:?}"
        );
    }
}

/// The level of one frequency in some audio, with a Hann window.
fn level(audio: &[i16], hz: f64) -> f64 {
    let (mut re, mut im) = (0.0, 0.0);
    for (i, &sample) in audio.iter().enumerate() {
        let hann = 1.0 - (TAU * (i as f64 + 0.5) / audio.len() as f64).cos();
        let (sin, cos) = (TAU * hz * i as f64 / f64::from(SAMPLE_RATE)).sin_cos();
        re += f64::from(sample) * hann * cos;
        im += f64::from(sample) * hann * sin;
    }
    2.0 * re.hypot(im) / audio.len() as f64
}

/// A different speaker and utterance for each case of a table.
fn nth_id(case: usize) -> (usize, usize) {
    (case % SPEAKERS, case * 37 % UTTERANCES)
}

/// The case that [`nth_id`] made this name of, of the first 1,024.
fn nth_case(heard: &Utterance) -> usize {
    (0..UTTERANCES)
        .find(|&case| nth_id(case) == (heard.speaker, heard.utterance))
        .unwrap()
}

// ------------------------------------------------------------------ the generator

#[test]
fn the_generator_has_enough_names_and_refuses_others() {
    const { assert!(SPEAKERS >= 32 && UTTERANCES >= 1000) };
    for (speaker, utterance, slots, good) in [
        (0, 0, 1, true),
        (SPEAKERS - 1, UTTERANCES - 1, MAX_SLOTS, true),
        (SPEAKERS, 0, 1, false),
        (0, UTTERANCES, 1, false),
        (0, 0, 0, false),
        (0, 0, MAX_SLOTS + 1, false),
    ] {
        let frames = Marker::new(speaker, utterance, slots, PEAK).map(Iterator::count);
        assert_eq!(frames, good.then_some(slots * SLOT_FRAMES));
    }
}

#[test]
fn the_generator_keeps_to_the_peak_level_and_the_speech_band() {
    for (case, peak) in [300, 3_000, PEAK, i16::MAX].into_iter().enumerate() {
        for speaker in [0, 13, SPEAKERS - 1] {
            let marker = Marker::new(speaker, case * 300, SLOTS, peak).unwrap();
            let audio: Vec<i16> = marker.flatten().collect();
            let highest = audio.iter().map(|s| s.unsigned_abs()).max().unwrap();
            let peak = f64::from(peak);
            assert!(f64::from(highest) <= peak);
            assert!(f64::from(highest) >= 0.9 * peak, "{highest} of {peak}");
            for slot in audio.chunks(SLOT_LEN) {
                for hz in [50.0, 100.0, 200.0, 3_500.0, 4_000.0, 6_000.0, 12_000.0] {
                    let level = level(slot, hz);
                    assert!(
                        level < 0.005 * peak + 1.0,
                        "{level} at {hz} Hz, peak {peak}"
                    );
                }
            }
        }
    }
}

/// The strongest sound far above the tones in any 10 ms, over the peak level. A click is wide:
/// it reaches there.
fn click(audio: &[i16]) -> f64 {
    let mut worst: f64 = 0.0;
    for from in (0..audio.len() - FRAME_LEN).step_by(FRAME_LEN / 2) {
        for hz in [7_000.0, 11_000.0, 17_000.0] {
            worst = worst.max(level(&audio[from..from + FRAME_LEN], hz));
        }
    }
    worst / f64::from(PEAK)
}

#[test]
fn nothing_clicks() {
    for case in 0..8 {
        let (speaker, utterance) = nth_id(case * 13);
        let marker = samples(speaker, utterance, 8);
        for edge in (0..=marker.len()).step_by(SLOT_LEN) {
            for at in [edge.saturating_sub(1), edge.min(marker.len() - 1)] {
                assert!(marker[at].abs() <= 2, "{} at sample {at}", marker[at]);
            }
        }
        let audio = mix(&[(1000, &marker, 1.0)]);
        assert!(click(&audio) < 0.0001, "{}", click(&audio));

        // The same audio with a hard edge does click, so the check can see one.
        let audio = mix(&[(1000, &marker[SLOT_LEN / 2..], 1.0)]);
        assert!(click(&audio) > 0.001, "{}", click(&audio));
    }
}

// ------------------------------------------------------------------ whole utterances

#[test]
fn clean_audio_decodes_completely_at_any_offset() {
    // Offsets all over a frame, in steps that share no factor with it.
    for case in 0..69 {
        let id = nth_id(case);
        let from = case * 7 + if case % 2 == 0 { 0 } else { 20 * FRAME_LEN };
        let marker = samples(id.0, id.1, SLOTS);
        let heard = analyse_one(&mix(&[(from, &marker, 1.0)]), id, &format!("offset {from}"));
        assert_whole(&heard, SLOTS, &format!("offset {from}"));
        assert_edges(
            &heard,
            from,
            from + marker.len() - 1,
            &format!("offset {from}"),
        );
    }
}

#[test]
fn the_longest_and_the_quietest_utterances_decode() {
    for (id, slots, gain) in [
        ((0, 0), MAX_SLOTS, 1.0),
        ((SPEAKERS - 1, UTTERANCES - 1), MAX_SLOTS, 1.0),
        ((23, 1000), SLOTS, 0.01),
        ((24, 1000), SLOTS, 2.5),
    ] {
        let marker = samples(id.0, id.1, slots);
        let heard = analyse_one(&mix(&[(5_000, &marker, gain)]), id, &format!("{id:?}"));
        assert_whole(&heard, slots, &format!("{id:?}"));
        assert_edges(&heard, 5_000, 5_000 + marker.len() - 1, &format!("{id:?}"));
    }
}

#[test]
fn nothing_is_made_of_the_end_of_one_utterance_and_the_start_of_the_next() {
    // Runs from a pass over all 32,768 names. In each, a sequence never sent fits the end of one
    // utterance and the start of the next, or the sequence of one, continued, fits the next.
    for (first, count) in [(460, 2), (681, 2), (1_362, 5), (3_225, 8), (3_274, 8)] {
        let ids: Vec<_> = (first..first + count)
            .map(|i| {
                (
                    i % SPEAKERS,
                    (i / SPEAKERS * 37 + i % SPEAKERS) % UTTERANCES,
                )
            })
            .collect();
        let mut audio = Vec::new();
        for (case, id) in ids.iter().enumerate() {
            audio.resize(audio.len() + 100 * MS + case * 97, 0);
            audio.extend(samples(id.0, id.1, 15));
        }
        let heard = analyse(&audio);
        let names: Vec<_> = heard.iter().map(|h| (h.speaker, h.utterance)).collect();
        assert_eq!(names, ids);
        for heard in &heard {
            assert_whole(heard, 15, "in a row");
        }
    }
}

#[test]
fn a_busy_channel_is_sorted_out() {
    // Two people who talk over each other all the time, at different levels.
    let mut random = Random(0x4_3393);
    let mut sent = Vec::new();
    for (speaker, gain) in [(4, 1.0), (21, 0.6)] {
        let mut from = random.below(1_000 * MS);
        for _ in 0..25 {
            let (utterance, slots) = (random.below(UTTERANCES), 12 + random.below(14));
            sent.push((
                from,
                samples(speaker, utterance, slots),
                gain,
                (speaker, utterance),
            ));
            from += slots * SLOT_LEN + random.below(600 * MS);
        }
    }
    let parts: Vec<(usize, &[i16], f64)> =
        sent.iter().map(|(f, p, g, _)| (*f, &p[..], *g)).collect();
    let heard = analyse(&mix(&parts));
    assert_eq!(heard.len(), sent.len());
    for (from, part, _, id) in &sent {
        let heard = heard.iter().find(|h| (h.speaker, h.utterance) == *id);
        let heard = heard.expect("not reported");
        let case = format!("{id:?}");
        assert_eq!(
            heard.last_slot,
            part.len() / SLOT_LEN - 1,
            "{case}: {heard:?}"
        );
        assert!(
            heard.first_slot + heard.missing.len() <= 1,
            "{case}: {heard:?}"
        );
        assert_eq!(heard.twice, [], "{case}: {heard:?}");
        assert_eq!(heard.duplicate_ms, None, "{case}: {heard:?}");
        assert_edges(
            heard,
            from + heard.first_slot * SLOT_LEN,
            from + part.len() - 1,
            &case,
        );
    }
}

#[test]
fn utterances_in_a_row_are_reported_one_by_one_and_while_audio_still_comes() {
    // Without a pause, with a short one, and the same speaker and number again after a long one.
    let ids = [(5, 7), (5, 8), (9, 8), (5, 7)];
    let mut parts = Vec::new();
    let mut from = 3_000;
    for (id, pause) in ids.iter().zip([0, 100, 3_000, 0]) {
        parts.push((from, samples(id.0, id.1, SLOTS)));
        from += SLOTS * SLOT_LEN + pause * MS;
    }
    let parts: Vec<(usize, &[i16], f64)> = parts.iter().map(|(f, p)| (*f, &p[..], 1.0)).collect();
    let mut audio = mix(&parts);
    audio.resize(audio.len() + 2_500 * MS, 0);

    let mut analyser = Analyser::default();
    let mut heard = Vec::new();
    for frame in audio.as_chunks::<FRAME_LEN>().0 {
        heard.append(&mut analyser.push(frame));
    }
    let names: Vec<_> = heard.iter().map(|h| (h.speaker, h.utterance)).collect();
    assert_eq!(names, ids);
    for (heard, (from, part, _)) in heard.iter().zip(&parts) {
        assert_whole(heard, SLOTS, "in a row");
        assert_edges(heard, *from, from + part.len() - 1, "in a row");
    }
    assert_eq!(analyser.finish(), []);
}

// ------------------------------------------------------------------ damage

#[test]
fn a_name_that_keeps_coming_does_not_fill_the_memory() {
    // The same second again and again, so the utterance is never over. A track is kept while its
    // last slot can be in the history: 18.8 s, and 12.8 s for the slots before it.
    let id = (3, 9);
    let marker = samples(id.0, id.1, 10);
    let mut analyser = Analyser::new();
    let mut kept = Vec::new();
    for _ in 0..70 {
        for frame in marker.as_chunks::<FRAME_LEN>().0 {
            assert_eq!(analyser.push(frame), []);
        }
        kept.push(analyser.tracks_kept());
    }
    assert!(kept[20] >= 20, "{kept:?}");
    assert!(kept.iter().all(|&kept| kept <= 32), "{kept:?}");
    let heard = analyser.finish();
    assert_eq!(heard.len(), 1);
    assert_eq!((heard[0].speaker, heard[0].utterance), id);
    assert!(heard[0].last_frame.abs_diff(6_999) <= 1, "{heard:?}");
}

#[test]
fn a_cut_off_start_or_end_is_named() {
    // Milliseconds of 2 s that are lost at the start and at the end, and the slots left.
    for (case, (start, end, first, last)) in [
        (100, 0, 1, 19),
        (130, 0, 1, 19),
        (170, 0, 2, 19),
        (635, 0, 6, 19),
        (1_300, 0, 13, 19),
        (0, 100, 0, 18),
        (0, 1_270, 0, 6),
        (430, 380, 4, 15),
    ]
    .into_iter()
    .enumerate()
    {
        let id = nth_id(case * 5 + 1);
        let marker = samples(id.0, id.1, SLOTS);
        let kept = start * MS..marker.len() - end * MS;
        let from = 9_000 + kept.start;
        let last_sample = 9_000 + kept.end - 1;
        let case = format!("cut {start} and {end} ms");
        let heard = analyse_one(&mix(&[(from, &marker[kept], 1.0)]), id, &case);
        assert_eq!((heard.first_slot, heard.last_slot), (first, last), "{case}");
        assert_eq!((&heard.missing[..], &heard.twice[..]), (&[][..], &[][..]));
        assert_edges(&heard, from, last_sample, &case);
    }
}

#[test]
fn exactly_the_broken_slot_is_reported() {
    for broken in [1, 5, 10, 18] {
        let id = nth_id(broken * 3);
        let marker = samples(id.0, id.1, SLOTS);
        let slot = broken * SLOT_LEN..(broken + 1) * SLOT_LEN;
        let before = (broken - 1) * SLOT_LEN..broken * SLOT_LEN;

        let mut silenced = marker.clone();
        silenced[slot.clone()].fill(0);
        let mut replaced = marker.clone();
        replaced.copy_within(before, slot.start);
        // The slot comes a second time and everything after it 100 ms later.
        let mut held_up = marker.clone();
        held_up.splice(slot.end..slot.end, marker[slot].iter().copied());

        let mut cases = vec![
            ("whole", marker, vec![], vec![]),
            ("silenced", silenced, vec![broken], vec![]),
            ("replaced", replaced, vec![broken], vec![broken - 1]),
        ];
        // A repeat moves what follows, which needs three slots to be found in its new place.
        if (3..SLOTS - 3).contains(&broken) {
            cases.push(("held up", held_up, vec![], vec![broken]));
        }
        for (name, audio, missing, twice) in cases {
            let case = format!("slot {broken} {name}");
            let heard = analyse_one(&mix(&[(7_777, &audio, 1.0)]), id, &case);
            assert_eq!((heard.first_slot, heard.last_slot), (0, 19), "{case}");
            assert_eq!((heard.missing, heard.twice), (missing, twice), "{case}");
            assert_eq!(heard.duplicate_ms, None, "{case}");
        }
    }
}

#[test]
fn seven_slots_are_enough_and_six_are_unknown() {
    for case in 0..24 {
        let id = nth_id(case);
        let first = case * 5;
        let marker = samples(id.0, id.1, first + 7);
        for slots in [6, 7] {
            let part = &marker[first * SLOT_LEN..(first + slots) * SLOT_LEN];
            let heard = analyse(&mix(&[(4_000 + case * 31, part, 1.0)]));
            let slots_heard: Vec<_> = heard
                .iter()
                .map(|h| ((h.speaker, h.utterance), h.first_slot, h.last_slot))
                .collect();
            let expected = (slots == 7).then_some((id, first, first + 6));
            assert_eq!(
                slots_heard,
                Vec::from_iter(expected),
                "{slots} from {first}"
            );
        }
    }
}

#[test]
fn slots_that_fit_two_sequences_are_unknown() {
    // The first seven slots of these fit a second name too; the eighth decides.
    for id in [(31, 879), (28, 879), (25, 879), (21, 450)] {
        let marker = samples(id.0, id.1, 8);
        assert_eq!(analyse(&mix(&[(4_800, &marker[..7 * SLOT_LEN], 1.0)])), []);
        let heard = analyse_one(&mix(&[(4_800, &marker, 1.0)]), id, "eight slots");
        assert_whole(&heard, 8, &format!("{id:?}"));
    }
}

/// Audio held up (silence put in) or skipped at a sample.
fn shifted(marker: &[i16], at: usize, ms: i64) -> Vec<i16> {
    let by = ms.unsigned_abs() as usize * MS;
    let mut audio = marker.to_vec();
    if ms > 0 {
        audio.splice(at..at, vec![0; by]);
    } else {
        audio.drain(at..at + by);
    }
    audio
}

#[test]
fn audio_held_up_or_skipped_in_the_middle_is_followed() {
    // What a jitter buffer does. With twelve slots on both sides.
    for (row, ms) in [-60, -50, -40, 30, 40, 44, 50, 54, 60, 100, 250]
        .into_iter()
        .enumerate()
    {
        for case in 0..4 {
            let id = nth_id(row * 8 + case);
            let audio = shifted(&samples(id.0, id.1, 24), 12 * SLOT_LEN, ms);
            let from = 20_000 + case * 71;
            let case = format!("{ms} ms, {id:?}");
            let heard = analyse_one(&mix(&[(from, &audio, 1.0)]), id, &case);
            // Of slot 12, more than half is gone if 60 ms are skipped.
            if ms == -60 {
                assert_eq!((heard.first_slot, heard.last_slot), (0, 23), "{case}");
                assert_eq!((&heard.missing[..], &heard.twice[..]), (&[12][..], &[][..]));
            } else {
                assert_whole(&heard, 24, &case);
            }
            assert_edges(&heard, from, from + audio.len() - 1, &case);
        }
    }
}

#[test]
fn three_slots_before_or_after_a_shift_are_found_and_one_is_not() {
    for (row, ms) in [100, 200, 300].into_iter().enumerate() {
        for (case, slots) in [1, 3, 5].into_iter().enumerate() {
            let id = nth_id(row * 3 + case + 40);
            let marker = samples(id.0, id.1, SLOTS);
            // Another speaker talks on.
            let other = samples((id.0 + 7) % SPEAKERS, id.1 + 9, 40);
            for (after, at) in [(true, SLOTS - slots), (false, slots)] {
                let audio = shifted(&marker, at * SLOT_LEN, ms);
                for others in [0.0, 0.7] {
                    // Alone it can be taken for the next one, if the other speaker has its tone.
                    if slots == 1 && others > 0.0 {
                        continue;
                    }
                    let heard = analyse(&mix(&[(30_000, &audio, 1.0), (5_000, &other, others)]));
                    let heard = heard.iter().find(|h| (h.speaker, h.utterance) == id);
                    let heard = heard.expect("not reported");
                    let case = format!("{slots} slots, after {after}, {ms} ms, others {others}");
                    // The limit: one slot could be anything, and nothing says that it is lost.
                    let (first, last) = match (slots, after) {
                        (1, true) => (0, SLOTS - 2),
                        (1, false) => (1, SLOTS - 1),
                        _ => (0, SLOTS - 1),
                    };
                    let found = (heard.first_slot, heard.last_slot);
                    assert_eq!(found, (first, last), "{case}: {heard:?}");
                    assert_eq!(heard.missing, [], "{case}: {heard:?}");
                    if slots > 1 {
                        assert_edges(heard, 30_000, 30_000 + audio.len() - 1, &case);
                    }
                }
            }
        }
    }
}

#[test]
fn a_shift_of_half_a_slot_near_the_end_is_followed() {
    // The slots are still half in their old places, so this is harder than a longer shift.
    for case in 0..12 {
        let id = (case, case * 31);
        let marker = samples(id.0, id.1, 30);
        for (at, ms) in [(27, 60), (4, 50)] {
            let audio = shifted(&marker, at * SLOT_LEN, ms);
            let case = format!("{ms} ms before slot {at}, {id:?}");
            let heard = analyse_one(&mix(&[(5_000, &audio, 1.0)]), id, &case);
            assert_whole(&heard, 30, &case);
        }
    }
}

#[test]
fn another_name_that_fits_with_many_holes_is_not_taken() {
    // Reduced from sweeps with heavy damage. Each of these was reported under a second name, with
    // three to six slots missing in eleven to fourteen: held up twice, and once with a late copy.
    let twice = shifted(&shifted(&samples(8, 761, 12), 640 * MS, 100), 980 * MS, 10);
    let once = shifted(&samples(9, 263, 10), 680 * MS, 87);
    for (id, audio) in [
        ((8, 761), mix(&[(4_800, &twice, 1.0)])),
        (
            (9, 263),
            mix(&[(26_954, &once, 1.0), (26_954 + 11_231, &once, 0.6)]),
        ),
    ] {
        let heard = analyse(&audio);
        let wrong = heard.iter().find(|h| (h.speaker, h.utterance) != id);
        assert_eq!(wrong, None, "{id:?}");
    }
}

#[test]
fn halves_of_slots_make_no_other_name() {
    // Reduced from the same sweeps: skipped, repeated and lost pieces leave halves of slots, and
    // seven of them in a row fit another utterance of this speaker.
    let id = (5, 196);
    let mut audio = shifted(&samples(id.0, id.1, 15), 100 * MS, -120);
    let again = audio[527 * MS..600 * MS].to_vec();
    audio.splice(600 * MS..600 * MS, again);
    audio[800 * MS..820 * MS].fill(0);
    audio[900 * MS..920 * MS].fill(0);
    let mut audio = shifted(&audio, 1_000 * MS, -100);
    audio[1_000 * MS..1_020 * MS].fill(0);
    audio[1_100 * MS..1_120 * MS].fill(0);
    let audio = shifted(&audio, 1_220 * MS, -80);
    let heard = analyse(&mix(&[(4_800, &audio, 1.0)]));
    let wrong = heard.iter().find(|h| (h.speaker, h.utterance) != id);
    assert_eq!(wrong, None);
}

#[test]
fn slots_after_a_long_gap_count_from_three_on() {
    // The end of an utterance, after a gap of so many slots that were lost.
    for (gap, slots, found) in [(4, 1, true), (8, 1, false), (8, 2, true), (10, 3, true)] {
        let mut marker = samples(3, 9, SLOTS + gap + slots);
        marker[SLOTS * SLOT_LEN..(SLOTS + gap) * SLOT_LEN].fill(0);
        let case = format!("{slots} slots after {gap} lost");
        let heard = analyse_one(&mix(&[(4_800, &marker, 1.0)]), (3, 9), &case);
        let last = if found { SLOTS + gap + slots } else { SLOTS } - 1;
        assert_eq!(heard.last_slot, last, "{case}: {heard:?}");
        assert_eq!(heard.missing.len(), if found { gap } else { 0 }, "{case}");
    }
}

#[test]
fn without_the_identifying_tone_eleven_slots_are_needed() {
    // Two copies can cancel it. What is left could be a sequence of any speaker's.
    for case in 0..12 {
        let id = nth_id(case);
        let marker = without_identifying_tone(id, 11);
        let eight = &marker[..8 * SLOT_LEN];
        assert_eq!(analyse(&mix(&[(4_000, eight, 1.0)])), [], "{id:?}");
        let heard = analyse_one(&mix(&[(4_000, &marker, 1.0)]), id, "eleven slots");
        assert_eq!((heard.first_slot, heard.last_slot), (0, 10), "{id:?}");
    }
}

/// An utterance with only its code tones: the identifying tone is measured in every slot and
/// taken out, with the shape of the slot.
fn without_identifying_tone((speaker, utterance): (usize, usize), slots: usize) -> Vec<i16> {
    let step = TAU * (300.0 + 20.0 * speaker as f64) / f64::from(SAMPLE_RATE);
    let shape = |i: usize| {
        let edge = i.min(SLOT_LEN - 1 - i).min(5 * MS) as f64 / (5 * MS) as f64;
        0.5 - 0.5 * (TAU / 2.0 * edge).cos()
    };
    let whole: f64 = (0..SLOT_LEN).map(shape).sum();
    let mut audio = samples(speaker, utterance, slots);
    for slot in audio.chunks_mut(SLOT_LEN) {
        let (mut re, mut im) = (0.0, 0.0);
        for (i, &sample) in slot.iter().enumerate() {
            let (sin, cos) = (step * i as f64).sin_cos();
            re += f64::from(sample) * cos;
            im += f64::from(sample) * sin;
        }
        for (i, sample) in slot.iter_mut().enumerate() {
            let (sin, cos) = (step * i as f64).sin_cos();
            let tone = 2.0 * shape(i) * (re * cos + im * sin) / whole;
            *sample = (f64::from(*sample) - tone) as i16;
        }
    }
    audio
}

/// A run of utterances in which some packets of 20 ms are lost.
fn lossy(repeat: bool) {
    const COUNT: usize = 150;
    let mut random = Random(0x3393);
    let mut audio = Vec::new();
    let mut starts = Vec::new();
    for case in 0..COUNT {
        audio.resize(audio.len() + 400 * MS + random.below(FRAME_LEN), 0);
        starts.push(audio.len());
        let (speaker, utterance) = nth_id(case);
        audio.extend(samples(speaker, utterance, SLOTS));
    }
    let packet = 20 * MS;
    let packets = audio.len() / packet;
    let mut lost = 0;
    for at in (1..packets).map(|p| p * packet) {
        if random.below(100) < 3 {
            lost += 1;
            if repeat {
                audio.copy_within(at - packet..at, at);
            } else {
                audio[at..at + packet].fill(0);
            }
        }
    }
    assert!(lost * 100 > packets * 2, "{lost} of {packets} packets lost");

    let heard = analyse(&audio);
    let names: Vec<_> = heard.iter().map(|h| (h.speaker, h.utterance)).collect();
    let sent: Vec<_> = (0..COUNT).map(nth_id).collect();
    let wrong: Vec<_> = names.iter().filter(|name| !sent.contains(name)).collect();
    assert!(wrong.is_empty(), "never sent: {wrong:?}");
    let found = sent.iter().filter(|id| names.contains(id)).count();
    assert!(found * 100 >= COUNT * 95, "{found} of {COUNT} identified");
    assert_eq!(names.len(), found, "reported more than once: {names:?}");
    // No loss of single packets looks like a second copy.
    assert!(heard.iter().all(|h| h.duplicate_ms.is_none()));
    let slots: usize = heard
        .iter()
        .map(|h| h.last_slot + 1 - h.first_slot - h.missing.len())
        .sum();
    assert!(slots * 100 >= COUNT * SLOTS * 95, "{slots} slots");
    for heard in &heard {
        assert!(heard.last_slot < SLOTS, "{heard:?}");
        // One repeated packet makes 120 ms of a slot, and only from 150 ms is it heard twice.
        assert_eq!(heard.twice, [], "{heard:?}");
        // Less than half of the slot before or after may be heard as well, or lost of this one.
        let start = starts[nth_case(heard)];
        for (frame, sample) in [
            (heard.first_frame, start + heard.first_slot * SLOT_LEN),
            (
                heard.last_frame,
                start + (heard.last_slot + 1) * SLOT_LEN - 1,
            ),
        ] {
            let apart = frame.abs_diff((sample / FRAME_LEN) as u64);
            assert!(apart <= 5, "{apart} frames off: {heard:?}");
        }
    }
}

#[test]
fn utterances_survive_packets_replaced_by_silence() {
    lossy(false);
}

#[test]
fn utterances_survive_packets_replaced_by_the_one_before() {
    lossy(true);
}

// ------------------------------------------------------------------ more than one signal

#[test]
fn two_speakers_at_once_are_both_decoded() {
    let mut random = Random(0x2_3393);
    let mut hidden = 0;
    for decibels in [0, 3, 6] {
        let gain = 10f64.powf(-f64::from(decibels) / 20.0);
        for case in 0..16 {
            // Neighbours in every other case: their identifying tones are 20 Hz apart.
            let other = case + if case % 2 == 0 { 1 } else { 11 };
            let ids = [nth_id(case * 2), nth_id(other * 2 + 400)];
            let (a, b) = (
                samples(ids[0].0, ids[0].1, SLOTS),
                samples(ids[1].0, ids[1].1, SLOTS),
            );
            let late = random.below(1_000 * MS);
            let case = format!("{ids:?}, {decibels} dB, {late} samples apart");
            let heard = analyse(&mix(&[(480, &a, 1.0), (480 + late, &b, gain)]));
            assert_eq!(heard.len(), 2, "{case}: {heard:?}");
            for id in ids {
                let heard = heard.iter().find(|h| (h.speaker, h.utterance) == id);
                let heard = heard.expect(&case);
                assert!(heard.last_slot < SLOTS, "{case}: {heard:?}");
                let slots = heard.last_slot + 1 - heard.first_slot - heard.missing.len();
                assert!(slots * 100 >= SLOTS * 95, "{case}: {heard:?}");
                assert_eq!(heard.twice, [], "{case}: {heard:?}");
                assert_eq!(heard.duplicate_ms, None, "{case}: {heard:?}");
                let from = 480 + if id == ids[1] { late } else { 0 };
                let first = from + heard.first_slot * SLOT_LEN;
                let last = from + (heard.last_slot + 1) * SLOT_LEN - 1;
                let off = heard.first_frame.abs_diff((first / FRAME_LEN) as u64);
                let off = off.max(heard.last_frame.abs_diff((last / FRAME_LEN) as u64));
                // The other speaker's slot can have the same tone and hide where this one ends.
                assert!(off <= 6, "{case}: {off} frames off: {heard:?}");
                hidden += usize::from(off > 1);
            }
        }
    }
    assert!(hidden <= 5, "{hidden} of 96 with an edge that is hidden");
}

#[test]
fn halves_of_three_speakers_slots_make_no_fourth() {
    // From a long run: without a look at how well its tones fill the slots, a sequence never
    // sent (21, 525) is found in these.
    let sent = [
        (5, 1016, 9, 162_864, 4_913, 0.97),
        (5, 781, 12, 232_916, 8_912, 0.56),
        (20, 116, 8, 169_215, 2_413, 0.6),
        (20, 538, 15, 235_027, 5_160, 0.76),
        (30, 190, 8, 181_712, 3_382, 0.5),
    ];
    let markers = sent.map(|(speaker, utterance, slots, ..)| samples(speaker, utterance, slots));
    let parts: Vec<(usize, &[i16], f64)> = sent
        .iter()
        .zip(&markers)
        .map(|(&(.., from, cut, gain), marker)| (from + cut, &marker[cut..], gain))
        .collect();
    for heard in analyse(&mix(&parts)) {
        let known = |s: &(usize, usize, usize, usize, usize, f64)| {
            (s.0, s.1) == (heard.speaker, heard.utterance)
        };
        assert!(sent.iter().any(known), "never sent: {heard:?}");
    }
}

#[test]
fn a_second_copy_is_reported_with_its_offset() {
    let mut case = 0;
    let offsets = [
        20, 21, 25, 30, 38, 50, 65, 80, 95, 100, 110, 150, 200, 215, 250, 300,
    ];
    for offset in offsets {
        // At a quarter of the level a copy is only just seen; its frames may be a slot off.
        for (first, second) in [(1.0, 1.0), (1.0, 0.5), (0.5, 1.0), (1.0, 0.25), (0.25, 1.0)] {
            let faint = f64::min(first, second) < 0.5;
            if faint && offset < 200 {
                continue;
            }
            case += 1;
            let id = nth_id(case);
            let marker = samples(id.0, id.1, SLOTS);
            let from = 2_000 + case * 101;
            let late = from + offset * MS;
            let name = format!("{offset} ms, {first} and {second}");
            let heard = analyse_one(
                &mix(&[(from, &marker, first), (late, &marker, second)]),
                id,
                &name,
            );
            let measured = heard.duplicate_ms.expect(&name);
            let apart = (measured - offset as f32).abs();
            assert!(apart <= 10.0, "{name}: {heard:?}");
            assert_eq!((heard.first_slot, heard.last_slot), (0, 19), "{name}");
            assert_eq!(heard.twice.len(), SLOTS, "{name}: {heard:?}");
            if !faint {
                assert_edges(&heard, from, late + marker.len() - 1, &name);
            }
        }
    }
}

#[test]
fn a_second_copy_and_another_speaker_do_not_make_it_longer() {
    // The other speaker talks on after the end, and by chance uses the tones that would follow.
    let mut random = Random(0x5_3393);
    for offset in [40, 100, 200] {
        for case in 0..8 {
            let id = nth_id(case);
            let marker = samples(id.0, id.1, SLOTS);
            let other = samples((id.0 + 7) % SPEAKERS, random.below(UTTERANCES), 45);
            let from = 1_000 * MS + random.below(1_000 * MS);
            let late = from + offset * MS;
            let heard = analyse(&mix(&[
                (random.below(100 * MS), &other, 0.8),
                (from, &marker, 1.0),
                (late, &marker, 1.0),
            ]));
            assert_eq!(heard.len(), 2, "{heard:?}");
            let heard = heard.iter().find(|h| (h.speaker, h.utterance) == id);
            let heard = heard.expect("not reported");
            let case = format!("{id:?}, {offset} ms");
            assert_eq!((heard.first_slot, heard.last_slot), (0, 19), "{case}");
            let measured = heard.duplicate_ms.expect(&case);
            assert!(
                (measured - offset as f32).abs() <= 10.0,
                "{case}: {heard:?}"
            );
            // One tone in 24 is the other speaker's by chance and can hide the end.
            let end = ((late + marker.len() - 1) / FRAME_LEN) as u64;
            assert!(heard.last_frame.abs_diff(end) <= 6, "{case}: {heard:?}");
        }
    }
}

#[test]
fn rare_cases_of_two_copies_keep_their_ends() {
    // From sweeps over thousands of names. In the first the slots are followed from one copy into
    // the other, in the next two a quiet copy stands alone at the end or the start, and in the
    // others a slot after the last one seems to be there twice.
    let quiet: &[i16] = &[];
    let others = [
        samples(24, 359, 50),
        samples(14, 766, 50),
        samples(31, 85, 50),
    ];
    for (id, from, offset, gains, other) in [
        ((4, 673), 2_404, 75, (1.0, 1.0), (0, quiet)),
        ((0, 700), 2_000, 100, (1.0, 0.5), (0, quiet)),
        ((27, 675), 4_727, 100, (0.5, 1.0), (0, quiet)),
        ((17, 949), 57_293, 100, (1.0, 1.0), (2_167, &others[0][..])),
        ((7, 739), 91_940, 100, (1.0, 1.0), (2_986, &others[1][..])),
        ((24, 24), 50_099, 200, (1.0, 1.0), (4_021, &others[2][..])),
    ] {
        let marker = samples(id.0, id.1, SLOTS);
        let heard = analyse(&mix(&[
            (other.0, other.1, 0.8),
            (from, &marker, gains.0),
            (from + offset * MS, &marker, gains.1),
        ]));
        let heard = heard.iter().find(|h| (h.speaker, h.utterance) == id);
        let heard = heard.expect("not reported");
        let found = (heard.first_slot, heard.last_slot);
        assert_eq!(found, (0, SLOTS - 1), "{heard:?}");
        assert_eq!(heard.twice.len(), SLOTS, "{heard:?}");
        let measured = heard.duplicate_ms.expect("no copy");
        assert!((measured - offset as f32).abs() <= 10.0, "{heard:?}");
    }
}

#[test]
fn a_copy_of_a_part_is_found_from_eight_slots_on() {
    for (row, offset) in [30, 60, 90, 120, 200].into_iter().enumerate() {
        for (case, (first, slots)) in [(10, 25), (20, 8), (32, 8), (20, 5)]
            .into_iter()
            .enumerate()
        {
            let id = nth_id(row * 4 + case);
            let marker = samples(id.0, id.1, 40);
            let part = &marker[first * SLOT_LEN..(first + slots) * SLOT_LEN];
            let late = 20_000 + first * SLOT_LEN + offset * MS;
            let case = format!("{slots} slots from {first}, {offset} ms");
            let audio = mix(&[(20_000, &marker, 1.0), (late, part, 1.0)]);
            let heard = analyse_one(&audio, id, &case);
            assert_eq!((heard.first_slot, heard.last_slot), (0, 39), "{case}");
            if slots < 7 {
                // The limit: too few to tell from chance.
                assert_eq!(heard.duplicate_ms, None, "{case}: {heard:?}");
                continue;
            }
            let measured = heard.duplicate_ms.expect(&case);
            assert!(
                (measured - offset as f32).abs() <= 10.0,
                "{case}: {heard:?}"
            );
            // The slot before or after the part may by chance look like one of it.
            let twice = (first..first + slots).filter(|slot| heard.twice.contains(slot));
            assert_eq!(twice.count(), slots, "{case}: {heard:?}");
            assert!(heard.twice.len() <= slots + 1, "{case}: {heard:?}");
        }
    }
}

#[test]
fn a_copy_that_comes_much_later_does_not_hide_the_start_or_the_end() {
    for (slots, offset) in [(60, 400), (20, 1_000), (60, 1_000), (60, 4_000)] {
        let marker = samples(3, 77, slots);
        let late = 20_000 + offset * MS;
        let case = format!("{slots} slots, {offset} ms");
        let audio = mix(&[(20_000, &marker, 1.0), (late, &marker, 1.0)]);
        let heard = analyse_one(&audio, (3, 77), &case);
        let found = (heard.first_slot, heard.last_slot);
        assert_eq!(found, (0, slots - 1), "{case}: {heard:?}");
        let measured = heard.duplicate_ms.expect(&case);
        assert!(
            (measured - offset as f32).abs() <= 10.0,
            "{case}: {heard:?}"
        );
        assert_edges(&heard, 20_000, late + marker.len() - 1, &case);
    }
}

#[test]
fn copies_too_close_to_tell_apart_are_one_utterance() {
    for (case, offset) in [0, 1, 3, 5, 8, 10, 14, 18].into_iter().enumerate() {
        let id = nth_id(case + 3);
        let marker = samples(id.0, id.1, SLOTS);
        let late = 5_000 + offset * MS;
        let name = format!("{offset} ms");
        let heard = analyse_one(
            &mix(&[(5_000, &marker, 1.0), (late, &marker, 1.0)]),
            id,
            &name,
        );
        // From 12 ms it may be found or not. If it is, the offset is right.
        if offset <= 10 {
            assert_eq!(heard.duplicate_ms, None, "{name}");
        } else if let Some(measured) = heard.duplicate_ms {
            assert!((measured - offset as f32).abs() <= 10.0, "{name}");
        }
    }
}

#[test]
fn silence_noise_and_steady_tones_are_no_utterance() {
    let silence = vec![0; 5_000 * MS];
    assert_eq!(analyse(&silence), []);

    // White noise. The quiet one is just above the level at which tones are looked for.
    let mut random = Random(0x3_3393);
    for (decibels, seconds) in [(-42, 40), (-30, 40), (-15, 10)] {
        let level = 32_768.0 * 10f64.powf(f64::from(decibels) / 20.0);
        let noise: Vec<i16> = (0..seconds * 1_000 * MS)
            .map(|_| (random.normal() * level) as i16)
            .collect();
        assert_eq!(analyse(&noise), [], "{decibels} dBFS");
    }

    // Every tone of the code is within 25 Hz of one of these, and each speaker's is one.
    let speakers = (0..32).map(|i| 300.0 + 20.0 * f64::from(i));
    let others = (0..48).map(|i| 1_000.0 + 50.0 * f64::from(i));
    for hz in speakers.chain(others) {
        let tone: Vec<i16> = (0..1_500 * MS)
            .map(|i| (12_000.0 * (TAU * hz * i as f64 / f64::from(SAMPLE_RATE)).sin()) as i16)
            .collect();
        assert_eq!(analyse(&tone), [], "{hz} Hz");
    }
}
