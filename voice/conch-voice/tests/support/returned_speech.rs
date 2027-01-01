//! Issue #3527. Replay the helper's transmit path on a sample clock, with no devices.
//! The far-end signal is already at the local speakers. Only the loudspeaker cases
//! add a local acoustic path to the capture.

use std::ops::Range;

use conch_voice_audio::SAMPLE_RATE;
use conch_voice_control::{AudioConfig, Ptt, PttInput, PttOutput};

use super::*;

const MS: usize = FRAME_MS as usize;
const SECOND: usize = 1_000 / MS;
const BLOCK: usize = 2;
const ACTIVE_POWER: f64 = 1e-4; // -40 dBFS before processing.
const MIN_ENERGY_RATIO: f64 = 1e-10;
const RETURN_GAIN: f32 = 0.251_188_64; // -12 dB.
const ROOM_GAIN: f32 = 0.25;
const ACOUSTIC_DELAY: usize = 15 * SAMPLE_RATE as usize / 1_000;
const REFLECTION_DELAY: usize = 2 * SAMPLE_RATE as usize / 1_000;

fn dot(a: &[f32], b: &[f32]) -> f64 {
    a.iter()
        .zip(b)
        .map(|(&a, &b)| f64::from(a) * f64::from(b))
        .sum()
}

fn db(ratio: f64) -> f64 {
    10.0 * ratio.max(MIN_ENERGY_RATIO).log10()
}

fn sentence(data: &[u8]) -> Vec<Frame> {
    // G.711 mu-law, 12 kHz mono. Interpolate four output samples per stored sample.
    let decoded: Vec<_> = data
        .iter()
        .map(|&byte| {
            let code = !byte;
            let magnitude = (((i32::from(code & 15) << 3) + 132) << ((code >> 4) & 7)) - 132;
            let sign = if code & 128 == 0 { 1 } else { -1 };
            (sign * magnitude) as f32 / 32_768.0
        })
        .collect();
    let mut frames = vec![SILENCE; data.len() * 4 / FRAME_LEN];
    for (n, sample) in frames.as_flattened_mut().iter_mut().enumerate() {
        let i = n / 4;
        let next = decoded.get(i + 1).copied().unwrap_or(0.0);
        *sample = decoded[i] + (next - decoded[i]) * (n % 4) as f32 / 4.0;
    }

    // Match every sentence at -22 dBFS RMS across its active samples.
    let (energy, count) = frames.iter().fold((0.0, 0), |(energy, count), frame| {
        let power = dot(frame, frame);
        if power >= ACTIVE_POWER * FRAME_LEN as f64 {
            (energy + power, count + FRAME_LEN)
        } else {
            (energy, count)
        }
    });
    let gain = (10_f64.powf(-22.0 / 10.0) * count as f64 / energy).sqrt() as f32;
    for sample in frames.as_flattened_mut() {
        *sample *= gain;
    }
    frames
}

fn dialogue(clips: [&[u8]; 2], lead: usize) -> (Vec<Frame>, Vec<Range<usize>>) {
    let clips = clips.map(sentence);
    let mut frames = vec![SILENCE; lead];
    let mut spans = Vec::new();
    // Short pauses within a turn, and a longer one before the next turn.
    for (clip, pause) in [(0, 35), (1, 110), (1, 35), (0, 190)] {
        let start = frames.len();
        frames.extend_from_slice(&clips[clip]);
        spans.push(start..frames.len());
        frames.resize(frames.len() + pause, SILENCE);
    }
    (frames, spans)
}

fn playback(voice: &[Frame], length: usize, delay_ms: usize, gain: f32) -> Vec<Frame> {
    let mut played = vec![SILENCE; length];
    for (dest, source) in played[delay_ms / MS..].iter_mut().zip(voice) {
        *dest = source.map(|sample| gain * sample);
    }
    played
}

fn acoustic_echo(played: &[Frame], speakers: bool) -> Vec<Frame> {
    let mut echo = vec![SILENCE; played.len()];
    if speakers {
        let played = played.as_flattened();
        for (i, sample) in echo.as_flattened_mut().iter_mut().enumerate() {
            let tap = |delay| i.checked_sub(delay).map_or(0.0, |j| played[j]);
            *sample =
                ROOM_GAIN * (tap(ACOUSTIC_DELAY) + 0.4 * tap(ACOUSTIC_DELAY + REFLECTION_DELAY));
        }
    }
    echo
}

fn room_noise(length: usize) -> Vec<Frame> {
    let mut frames = vec![SILENCE; length];
    let mut seed = 0x3527_u32;
    for sample in frames.as_flattened_mut() {
        seed = seed.wrapping_mul(1_664_525).wrapping_add(1_013_904_223);
        *sample = 0.001 * ((seed >> 16) as f32 / 32_768.0 - 1.0);
    }
    frames
}

struct Replay {
    processed: Vec<Frame>,
    sent: Vec<Frame>,
    shut_at: Vec<usize>,
}

async fn replay(
    local: &[Frame],
    played: &[Frame],
    echo: &[Frame],
    noise: &[Frame],
    enabled: bool,
) -> Replay {
    let config = AudioConfig::default();
    let limit = Duration::from_secs(u64::from(config.max_transmit_secs));
    let gate = gate_config(config.release_tail_ms, limit);
    let (events, mut said) = mpsc::unbounded_channel();
    let (_, commands) = mpsc::unbounded_channel();
    let (ring, record, hand) = (Ring::default(), Record::default(), Hand::default());
    let (canceller, reference) = EchoCanceller::if_enabled(enabled).unzip();
    let mut task = Task {
        gate: TransmitGate::new(gate).unwrap(),
        open_max_ms: gate.max_open_ms,
        press_max_ms: gate.max_open_ms,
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
            level_config(config.open_threshold_db, config.open_hang_ms),
            Duration::from_millis(u64::from(config.release_tail_ms)),
            hand.clock(),
        )
        .unwrap(),
        mic_changes: 0,
        echo: canceller,
    };
    let apply = |task: &mut Task<Record>, outputs| {
        for output in outputs {
            if let PttOutput::Gate(command) = output {
                task.obey(TxCommand::Gate(command));
            }
        }
    };
    let (mut ptt, initial) = Ptt::with_talk_mode(limit, TalkMode::Open);
    apply(&mut task, initial);
    for input in [
        PttInput::Microphone(true),
        PttInput::PublishGrant(true),
        PttInput::Connected(true),
    ] {
        apply(&mut task, ptt.handle(hand.now(), input));
    }

    // A second instance measures APM output before history hiding and the gate.
    let mut ungated = EchoCanceller::if_enabled(enabled);
    let mut result = Replay {
        processed: Vec::with_capacity(local.len()),
        sent: Vec::with_capacity(local.len()),
        shut_at: Vec::new(),
    };
    let mut captured = SILENCE;
    for n in 0..local.len() {
        let mut capture = std::array::from_fn(|i| local[n][i] + echo[n][i] + noise[n][i]);
        assert!(capture.iter().all(|s| s.abs() < 1.0), "clipped fixture");
        ring.push_frame(capture);
        if let Some(reference) = &reference {
            reference.played(&played[n]);
        }
        assert!(task.frame(&mut captured).await);

        if let Some((canceller, reference)) = &mut ungated {
            reference.played(&played[n]);
            canceller.capture(&mut capture);
        }
        result.processed.push(capture);
        result
            .sent
            .push(record.0.lock().unwrap().pop().unwrap_or(SILENCE));
        while let Ok(event) = said.try_recv() {
            let input = match event {
                TxEvent::Sound { sounding, restarts } if restarts == task.listen.restarts => {
                    PttInput::Sound(sounding)
                }
                TxEvent::GateShut { limit_reached } => {
                    assert!(!limit_reached);
                    result.shut_at.push(n);
                    PttInput::GateShut
                }
                _ => continue,
            };
            apply(&mut task, ptt.handle(hand.now(), input));
        }
        hand.advance(Duration::from_millis(u64::from(FRAME_MS)));
    }
    assert!(reference.is_none_or(|reference| reference.dropped() == 0));
    result
}

fn processing_delay(local: &[Frame], processed: &[Frame], start: usize) -> usize {
    let begin = start * FRAME_LEN;
    let end = begin + 30 * FRAME_LEN;
    let source = &local.as_flattened()[begin..end];
    let processed = processed.as_flattened();
    let fit = |lag| {
        let output = &processed[begin + lag..end + lag];
        source
            .iter()
            .zip(output)
            .step_by(8)
            .map(|(&x, &y)| f64::from(x) * f64::from(y))
            .sum::<f64>()
    };
    let max_lag = crate::echo::HISTORY_FRAMES * FRAME_LEN;
    let lag = (0..=max_lag)
        .map(|lag| (lag, fit(lag)))
        .max_by(|a, b| a.1.total_cmp(&b.1))
        .unwrap()
        .0;
    assert!(lag > 0 && lag < max_lag);
    lag
}

// Fit local speech and the known acoustic copy jointly. Otherwise leaked echo
// could count as retained local speech, especially when the return is the same voice.
#[derive(Clone, Copy, Default)]
struct Fit {
    local: f64,
    echo: f64,
    cross: f64,
    output: f64,
    output_local: f64,
    output_echo: f64,
}

impl Fit {
    fn new(local: &[f32], echo: &[f32], output: &[f32]) -> Self {
        Self {
            local: dot(local, local),
            echo: dot(echo, echo),
            cross: dot(local, echo),
            output: dot(output, output),
            output_local: dot(output, local),
            output_echo: dot(output, echo),
        }
    }

    fn add(&mut self, other: Self) {
        self.local += other.local;
        self.echo += other.echo;
        self.cross += other.cross;
        self.output += other.output;
        self.output_local += other.output_local;
        self.output_echo += other.output_echo;
    }

    fn gain(own: f64, other: f64, cross: f64, output_own: f64, output_other: f64) -> f64 {
        let shared = if other > 0.0 { cross / other } else { 0.0 };
        let separate = own - shared * cross;
        if separate > own * 0.01 {
            (output_own - shared * output_other) / separate
        } else {
            0.0
        }
    }

    fn matched_speech_energy(self) -> f64 {
        self.local
            * Self::gain(
                self.local,
                self.echo,
                self.cross,
                self.output_local,
                self.output_echo,
            )
            .powi(2)
    }

    fn speech_energy(self) -> f64 {
        // Energy left after removing the fitted echo. On headphones this is
        // total output power. It still includes noise and any unmatched echo.
        let gain = self.echo_gain();
        (self.output - 2.0 * gain * self.output_echo + gain * gain * self.echo).max(0.0)
    }

    fn echo_gain(self) -> f64 {
        Self::gain(
            self.echo,
            self.local,
            self.cross,
            self.output_echo,
            self.output_local,
        )
    }
}

struct Scores {
    processed: Vec<Fit>,
    sent: Vec<Fit>,
}

fn score(local: &[Frame], echo: &[Frame], replay: &Replay, lag: usize) -> Scores {
    let fit = |output: &[Frame]| {
        let samples = output.as_flattened();
        local
            .chunks_exact(BLOCK)
            .zip(echo.chunks_exact(BLOCK))
            .enumerate()
            .take_while(|(n, _)| (n + 1) * BLOCK * FRAME_LEN + lag <= samples.len())
            .map(|(n, (local, echo))| {
                let start = n * BLOCK * FRAME_LEN + lag;
                let fit = Fit::new(
                    local.as_flattened(),
                    echo.as_flattened(),
                    &samples[start..start + BLOCK * FRAME_LEN],
                );
                assert!(
                    !speech_active(&fit) || fit.cross.powi(2) <= 0.99 * fit.local * fit.echo,
                    "the fixture must allow the two inputs to be distinguished"
                );
                fit
            })
            .collect()
    };
    Scores {
        processed: fit(&replay.processed),
        sent: fit(&replay.sent),
    }
}

fn speech_active(fit: &Fit) -> bool {
    fit.local >= ACTIVE_POWER * (BLOCK * FRAME_LEN) as f64
}

fn retention_by(fits: &[Fit], energy: fn(Fit) -> f64) -> f64 {
    let (kept, input) = fits
        .iter()
        .filter(|fit| speech_active(fit))
        .fold((0.0, 0.0), |(kept, input), fit| {
            (kept + energy(*fit), input + fit.local)
        });
    db(kept / input)
}

fn retention(fits: &[Fit]) -> f64 {
    retention_by(fits, Fit::speech_energy)
}

// Check whole seconds, allowing for sentence pauses. A settling time needs two
// qualifying windows and continued success in every later eligible window.
fn settle(windows: impl Iterator<Item = (usize, bool)>) -> String {
    let mut trailing = 0;
    let mut start = 0;
    for (n, passed) in windows {
        if passed {
            if trailing == 0 {
                start = n;
            }
            trailing += 1;
        } else {
            trailing = 0;
        }
    }
    if trailing >= 2 {
        format!("{start} s")
    } else {
        "unsettled".into()
    }
}

fn speech_settling(case: &[Fit], baseline: &[Fit], first: usize) -> String {
    settle(
        case[first..]
            .chunks(SECOND / BLOCK)
            .zip(baseline[first..].chunks(SECOND / BLOCK))
            .enumerate()
            .filter(|(_, (window, _))| window.iter().filter(|fit| speech_active(fit)).count() >= 10)
            .map(|(n, (window, base))| (n, retention(window) >= retention(base) - 1.0)),
    )
}

fn echo_settling(case: &[Fit], first: usize, playback_gain: f32) -> (String, f64) {
    let active_echo =
        ACTIVE_POWER * f64::from(ROOM_GAIN * playback_gain).powi(2) * (BLOCK * FRAME_LEN) as f64;
    let windows: Vec<_> = case[first..]
        .chunks(SECOND / BLOCK)
        .enumerate()
        .filter_map(|(n, window)| {
            let active = window.iter().filter(|fit| fit.echo >= active_echo);
            if active.clone().count() < 10 {
                return None;
            }
            let mut combined = Fit::default();
            for &fit in active {
                combined.add(fit);
            }
            Some((n, -db(combined.echo_gain().powi(2))))
        })
        .collect();
    let last = windows.last().unwrap().1;
    (
        settle(windows.into_iter().map(|(n, erle)| (n, erle >= 10.0))),
        last,
    )
}

fn longest_loss(fits: &[Fit], reference: impl Iterator<Item = f64>) -> usize {
    let mut run = 0;
    let mut longest = 0;
    for (fit, reference) in fits.iter().zip(reference) {
        if speech_active(fit)
            && reference >= ACTIVE_POWER * (BLOCK * FRAME_LEN) as f64
            && db(fit.speech_energy() / reference) <= -12.0
        {
            run += BLOCK * MS;
            longest = longest.max(run);
        } else {
            run = 0;
        }
    }
    longest
}

fn first_playback(played: &[Frame]) -> usize {
    played
        .iter()
        .position(|frame| dot(frame, frame) > 0.0)
        .unwrap()
}

fn sent_silence(replay: &Replay, sentences: &[Range<usize>], lag: usize) {
    let sent = replay.sent.as_flattened();
    for (i, span) in sentences.iter().enumerate() {
        let start = span.start * FRAME_LEN + lag;
        let end = span.end * FRAME_LEN + lag;
        let mut mute_ranges = Vec::new();
        let mut mute_start = None;
        for (n, present) in sent[start..end]
            .chunks_exact(FRAME_LEN)
            .map(|frame| frame.iter().any(|&sample| sample != 0.0))
            .chain([true])
            .enumerate()
        {
            if !present {
                mute_start.get_or_insert(n);
            } else if let Some(first) = mute_start.take()
                && n - first >= 8
            {
                mute_ranges.push(first * MS..n * MS);
            }
        }
        println!("Sentence {} exact silence ≥80 ms: {mute_ranges:?}", i + 1);
    }
}

fn report(
    name: &str,
    case: &Scores,
    baseline: &Scores,
    shut: &[usize],
    sentences: &[Range<usize>],
    settles: (&str, &str),
) {
    let sent = retention(&case.sent);
    let lost = (1.0 - 10_f64.powf(sent / 10.0)) * 100.0;
    let extra = sent - retention(&baseline.sent);
    let longest = longest_loss(&case.sent, case.sent.iter().map(|fit| fit.local));
    let extra_longest = longest_loss(
        &case.sent,
        baseline.sent.iter().map(|fit| fit.speech_energy()),
    );
    let closures = shut
        .iter()
        .filter(|&&frame| sentences.iter().any(|span| span.contains(&frame)))
        .count();
    let (speech, echo) = settles;
    println!(
        "| {name} | {:+.2} dB | {sent:+.2} dB ({lost:.1}%) | {extra:+.2} dB | \
         {longest} ms | {extra_longest} ms | {closures}/{} | {speech} | {echo} |",
        retention(&case.processed),
        sentences.len(),
    );
}

#[tokio::test]
#[ignore = "speech measurement replays the APM and gate for a full matrix; run with --ignored --nocapture"]
async fn measure_own_speech_with_a_delayed_return() {
    let (local, sentences) = dialogue(
        [
            include_bytes!("../fixtures/returned-speech/near-a.mulaw"),
            include_bytes!("../fixtures/returned-speech/near-b.mulaw"),
        ],
        120,
    );
    let (remote, _) = dialogue(
        [
            include_bytes!("../fixtures/returned-speech/far-a.mulaw"),
            include_bytes!("../fixtures/returned-speech/far-b.mulaw"),
        ],
        135,
    );
    let silence = vec![SILENCE; local.len()];
    let noise = room_noise(local.len());
    let clean = replay(&local, &silence, &silence, &noise, true).await;
    let lag = processing_delay(&local, &clean.processed, sentences[0].start);
    let baseline = score(&local, &silence, &clean, lag);
    assert!(
        retention(&baseline.sent) > -6.0,
        "the baseline must send speech"
    );
    assert!(
        clean
            .shut_at
            .iter()
            .any(|&n| !sentences.iter().any(|s| s.contains(&n))),
        "the gate must close between turns"
    );
    println!("APM delay: {lag} samples");
    println!(
        "| Playback | Before gate vs input | Sent vs input (% lost) | Sent vs no return | \
         Longest ≥12 dB loss | Longest ≥12 dB vs no return | Mid-sentence shuts | \
         Speech recovery | Echo settling |"
    );
    println!("|---|---:|---:|---:|---:|---:|---:|---:|---:|");
    report(
        "No return",
        &baseline,
        &baseline,
        &clean.shut_at,
        &sentences,
        ("—", "—"),
    );

    let mut worst = None;
    let mut worst_retention = f64::INFINITY;
    for speakers in [false, true] {
        let device = if speakers { "Speakers" } else { "Headphones" };
        for (delay, paired) in [(150, false), (300, false), (600, false), (0, true)] {
            for gain in [1.0, RETURN_GAIN] {
                let level = if gain == 1.0 { "0 dB" } else { "−12 dB" };
                let name = if paired {
                    format!("{device}, second talker, {level}")
                } else {
                    format!("{device}, {delay} ms, {level}")
                };
                let played = playback(
                    if paired { &remote } else { &local },
                    local.len(),
                    delay,
                    gain,
                );
                let heard = acoustic_echo(&played, speakers);
                let trial = replay(&local, &played, &heard, &noise, true).await;
                let scored = score(&local, &heard, &trial, lag);
                let first = first_playback(&played) / BLOCK;
                let speech = speech_settling(&scored.processed, &baseline.processed, first);
                let echo = if speakers {
                    echo_settling(&scored.processed, first, gain).0
                } else {
                    "—".into()
                };
                report(
                    &name,
                    &scored,
                    &baseline,
                    &trial.shut_at,
                    &sentences,
                    (&speech, &echo),
                );
                let kept = retention(&scored.processed);
                if !paired && kept < worst_retention {
                    worst_retention = kept;
                    worst = Some((device, delay, gain, speakers, trial, scored));
                }
            }
        }
    }

    let (device, delay, gain, speakers, worst, worst_scores) = worst.unwrap();
    let played = playback(&local, local.len(), delay, gain);
    let heard = acoustic_echo(&played, speakers);
    let off = replay(&local, &played, &heard, &noise, false).await;
    let off_scored = score(&local, &heard, &off, 0);
    assert!(retention(&off_scored.processed).abs() < 0.1);
    let level = if gain == 1.0 { "0 dB" } else { "−12 dB" };
    report(
        &format!("{device}, {delay} ms, {level}, APM off"),
        &off_scored,
        &baseline,
        &off.shut_at,
        &sentences,
        ("—", "—"),
    );
    println!("Worst return: {device}, {delay} ms, {level}");
    let matched = |fits: &[Fit]| retention_by(fits, Fit::matched_speech_energy);
    println!(
        "Worst return vs no return, matched speech only: {:+.2} dB before gate, {:+.2} dB sent",
        matched(&worst_scores.processed) - matched(&baseline.processed),
        matched(&worst_scores.sent) - matched(&baseline.sent),
    );
    println!("Actual gate closes at frame {:?}", worst.shut_at);
    println!("Worst return, processing on:");
    sent_silence(&worst, &sentences, lag);
    println!("No return, processing on:");
    sent_silence(&clean, &sentences, lag);
    println!("Worst return, processing off:");
    sent_silence(&off, &sentences, 0);

    let played = playback(&remote, local.len(), 0, 1.0);
    let heard = acoustic_echo(&played, true);
    let echo_only = replay(&silence, &played, &heard, &noise, true).await;
    let echo_off = replay(&silence, &played, &heard, &noise, false).await;
    let first = first_playback(&played);
    let start = first * FRAME_LEN;
    let end = (played.len() - crate::echo::HISTORY_FRAMES) * FRAME_LEN;
    let input = &echo_off.processed.as_flattened()[start..end];
    let output = &echo_only.processed.as_flattened()[start + lag..end + lag];
    let reduction = db(dot(input, input) / dot(output, output));
    let echo_scores = score(&silence, &heard, &echo_only, lag);
    let (settled, last) = echo_settling(&echo_scores.processed, first / BLOCK, 1.0);
    println!(
        "Far-end-only acoustic control: {settled}, last window {last:.2} dB coherent echo reduction, \
         {reduction:.2} dB total capture energy reduction with processing on"
    );
    assert!(
        last >= 10.0,
        "the acoustic control must have echo to cancel"
    );
}
