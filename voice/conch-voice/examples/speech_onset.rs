//! Compare one utterance's start with its body, as in issue #3403.
//!
//! `speech_onset SENT.raw RECEIVED.raw` reads signed 16-bit little-endian
//! mono PCM at 48 kHz. Start SENT at the beginning of the utterance and
//! include at least one full 20 ms frame after the first 600 ms. RECEIVED
//! must contain the whole utterance and may have padding before or after it.
//! The example matches an active body frame to find one sample offset.

use std::f64::consts::TAU;
use std::io;
use std::ops::RangeInclusive;
use std::path::Path;
use std::process::ExitCode;

const FRAME: usize = 960; // 20 ms
const ONSET: usize = 30; // 600 ms
const FFT: usize = 1024;
const BAND_EDGES: [usize; 17] = [
    2, 4, 6, 8, 11, 15, 21, 28, 38, 51, 68, 91, 121, 162, 216, 288, 384,
];
const USAGE: &str = "Usage: speech_onset SENT.raw RECEIVED.raw\n\
    Use 48 kHz mono signed 16-bit little-endian PCM. SENT starts at the utterance.\n\
    RECEIVED must include the full utterance and may have padding.";

fn main() -> ExitCode {
    let args: Vec<_> = std::env::args_os().skip(1).collect();
    match args.as_slice() {
        [flag] if flag == "--help" || flag == "-h" => println!("{USAGE}"),
        [sent, received] => {
            if let Err(error) = run(Path::new(sent), Path::new(received)) {
                eprintln!("speech_onset: {error}");
                return ExitCode::FAILURE;
            }
        }
        _ => {
            eprintln!("{USAGE}");
            return ExitCode::from(2);
        }
    }
    ExitCode::SUCCESS
}

fn read_pcm(path: &Path) -> io::Result<Vec<i16>> {
    let bytes = std::fs::read(path)
        .map_err(|error| io::Error::new(error.kind(), format!("{}: {error}", path.display())))?;
    let (samples, remainder) = bytes.as_chunks::<2>();
    if !remainder.is_empty() {
        return Err(io::Error::new(
            io::ErrorKind::InvalidData,
            format!("{} ends with a partial PCM sample", path.display()),
        ));
    }
    Ok(samples.iter().copied().map(i16::from_le_bytes).collect())
}

fn run(sent: &Path, received: &Path) -> io::Result<()> {
    let sent = read_pcm(sent)?;
    let received = read_pcm(received)?;
    let (alignment, result) = compare_recordings(&sent, &received)?;
    println!(
        "Alignment: {} samples ({:.2} ms), body correlation {:.3}",
        alignment.start,
        alignment.start as f64 / 48.0,
        alignment.correlation,
    );
    for (label, region) in [("Onset", &result.onset), ("Body", &result.body)] {
        println!(
            "{label}: peak {} sent / {} received ({:+.2} dB), RMS error {:.2} dB, spectral p95 {:.2} dB",
            region.sent_peak,
            region.received_peak,
            region.peak_gain_db(),
            region.error_db,
            region.spectrum_p95_db,
        );
    }
    println!(
        "Largest sustained spectral error: {:.2} dB over 60 ms from {} ms",
        result.sustained_db, result.sustained_start_ms,
    );
    println!("Peak jump: {}", result.peak_jump());
    println!("Spectral jump: {}", result.spectral_jump());
    Ok(())
}

fn compare_recordings(sent: &[i16], received: &[i16]) -> io::Result<(Alignment, Comparison)> {
    let invalid = |message| io::Error::new(io::ErrorKind::InvalidData, message);
    // Compare full 20 ms frames and leave a partial final frame out.
    let sent = &sent[..sent.len() / FRAME * FRAME];
    let body = sent.get(ONSET * FRAME..).unwrap_or_default();
    let (frame, anchor) = body
        .chunks_exact(FRAME)
        .enumerate()
        .max_by_key(|(_, frame)| peak(frame))
        .ok_or_else(|| invalid("SENT needs at least 620 ms of audio"))?;
    let offset = (ONSET + frame) * FRAME;
    let last = received
        .len()
        .checked_sub(sent.len())
        .ok_or_else(|| invalid("RECEIVED is shorter than the compared part of SENT"))?;
    let matched = align(anchor, received, offset..=offset + last)
        .filter(|matched| matched.correlation >= 0.65)
        .ok_or_else(|| invalid("no matching body frame with correlation of at least 0.65"))?;
    let alignment = Alignment {
        start: matched.start - offset,
        correlation: matched.correlation,
    };
    let result = Meter::default()
        .compare(sent, received, alignment.start)
        .ok_or_else(|| invalid("SENT needs active audio in both the onset and body"))?;
    Ok((alignment, result))
}

#[derive(Debug)]
pub struct Region {
    pub sent_peak: u16,
    pub received_peak: u16,
    /// RMS error divided by sent RMS, in dB.
    pub error_db: f64,
    /// 95th percentile of active 20 ms frames, in dB.
    pub spectrum_p95_db: f64,
}

impl Region {
    pub fn peak_gain_db(&self) -> f64 {
        20.0 * (f64::from(self.received_peak.max(1)) / f64::from(self.sent_peak.max(1))).log10()
    }
}

#[derive(Debug)]
pub struct Comparison {
    pub onset: Region,
    pub body: Region,
    /// Largest spectral error sustained for three consecutive active frames.
    pub sustained_db: f64,
    pub sustained_start_ms: usize,
}

impl Comparison {
    /// A 12,000-to-20,000 jump is the peak cutoff used by the tone control.
    pub fn peak_jump(&self) -> bool {
        let onset = self.onset.peak_gain_db();
        onset >= 20.0 * (20_000_f64 / 12_000.0).log10() && onset >= self.body.peak_gain_db() + 3.0
    }

    /// Require audible-band change above both an absolute floor and body loss.
    pub fn spectral_jump(&self) -> bool {
        self.sustained_db >= 6.0 && self.sustained_db >= self.body.spectrum_p95_db + 3.0
    }
}

type Complex = (f64, f64);

#[derive(Debug)]
pub struct Alignment {
    pub start: usize,
    pub correlation: f64,
}

/// Match a short, active section of the utterance's body, away from the
/// suspect onset. Search at single-sample resolution. Sample every eighth
/// point within the section to keep the cost of a wide search down.
pub fn align(sent: &[i16], received: &[i16], starts: RangeInclusive<usize>) -> Option<Alignment> {
    let reference: Vec<_> = sent.iter().step_by(8).map(|&x| f64::from(x)).collect();
    let power = reference.iter().map(|x| x * x).sum::<f64>();
    if power == 0.0 {
        return None;
    }
    let last = received.len().checked_sub(sent.len())?;
    let mut best: Option<Alignment> = None;
    for start in *starts.start()..=(*starts.end()).min(last) {
        let (dot, other) = reference
            .iter()
            .zip(received[start..start + sent.len()].iter().step_by(8))
            .fold((0.0, 0.0), |(dot, power), (&a, &b)| {
                let b = f64::from(b);
                (dot + a * b, power + b * b)
            });
        if other == 0.0 {
            continue;
        }
        let correlation = dot / (power * other).sqrt();
        if best
            .as_ref()
            .is_none_or(|best| best.correlation < correlation)
        {
            best = Some(Alignment { start, correlation });
        }
    }
    best
}

pub struct Meter {
    window: [f64; FRAME],
    roots: [Complex; FFT / 2],
    reverse: [usize; FFT],
}

impl Default for Meter {
    fn default() -> Self {
        Self {
            window: std::array::from_fn(|i| 0.5 - 0.5 * (TAU * i as f64 / FRAME as f64).cos()),
            roots: std::array::from_fn(|i| {
                let (sin, cos) = (-TAU * i as f64 / FFT as f64).sin_cos();
                (cos, sin)
            }),
            reverse: std::array::from_fn(|i| i.reverse_bits() >> (usize::BITS - FFT.ilog2())),
        }
    }
}

impl Meter {
    fn bands(&self, frame: &[i16]) -> [f64; BAND_EDGES.len() - 1] {
        let mut spectrum = [(0.0, 0.0); FFT];
        for (i, (&sample, &weight)) in frame.iter().zip(&self.window).enumerate() {
            spectrum[self.reverse[i]].0 = f64::from(sample) * weight;
        }
        for stage in 1..=FFT.ilog2() {
            let width = 1 << stage;
            let half = width / 2;
            for block in spectrum.chunks_exact_mut(width) {
                let (even, odd) = block.split_at_mut(half);
                for (i, (a, b)) in even.iter_mut().zip(odd).enumerate() {
                    let (w, z) = self.roots[i * FFT / width];
                    let (real, imag) = (b.0 * w - b.1 * z, b.0 * z + b.1 * w);
                    *b = (a.0 - real, a.1 - imag);
                    *a = (a.0 + real, a.1 + imag);
                }
            }
        }
        std::array::from_fn(|i| {
            spectrum[BAND_EDGES[i]..BAND_EDGES[i + 1]]
                .iter()
                .map(|&(real, imag)| real * real + imag * imag)
                .sum()
        })
    }

    fn distance(&self, sent: &[i16], received: &[i16]) -> f64 {
        let sent = self.bands(sent);
        let received = self.bands(received);
        let total = sent.iter().sum::<f64>();
        // A floor 40 dB below total frame power keeps near-empty bands from
        // dominating. Weight by either signal so added noise is counted too.
        let floor = (total * 1e-4).max(1.0);
        let mut square = 0.0;
        let mut weight_sum = 0.0;
        for (sent, received) in sent.into_iter().zip(received) {
            let weight = sent.max(received);
            let db = 10.0 * (received.max(floor) / sent.max(floor)).log10();
            square += weight * db * db;
            weight_sum += weight;
        }
        (square / weight_sum.max(1.0)).sqrt()
    }

    /// `start` is the aligned position of the first sent sample in the
    /// received stream. Keep the full onset and at least one body frame.
    pub fn compare(&self, sent: &[i16], received: &[i16], start: usize) -> Option<Comparison> {
        if sent.len() < (ONSET + 1) * FRAME || !sent.len().is_multiple_of(FRAME) {
            return None;
        }
        let received = received.get(start..)?.get(..sent.len())?;
        let active = (peak(sent) / 32).max(32);
        let spectral: Vec<_> = sent
            .chunks_exact(FRAME)
            .zip(received.chunks_exact(FRAME))
            .map(|(sent, received)| (peak(sent) >= active).then(|| self.distance(sent, received)))
            .collect();
        let (frame, sustained_db) = spectral[..ONSET]
            .windows(3)
            .enumerate()
            .map(|(frame, frames)| {
                let minimum = frames
                    .iter()
                    .map(|value| value.unwrap_or(0.0))
                    .fold(f64::INFINITY, f64::min);
                (frame, minimum)
            })
            .max_by(|a, b| a.1.total_cmp(&b.1))?;
        let split = ONSET * FRAME;
        Some(Comparison {
            onset: region(&sent[..split], &received[..split], &spectral[..ONSET])?,
            body: region(&sent[split..], &received[split..], &spectral[ONSET..])?,
            sustained_db,
            sustained_start_ms: frame * 20,
        })
    }
}

fn peak(samples: &[i16]) -> u16 {
    samples
        .iter()
        .map(|sample| sample.unsigned_abs())
        .max()
        .unwrap_or(0)
}

fn region(sent: &[i16], received: &[i16], spectral: &[Option<f64>]) -> Option<Region> {
    let (power, error) = sent
        .iter()
        .zip(received)
        .fold((0.0, 0.0), |(power, error), (&a, &b)| {
            let a = f64::from(a);
            (power + a * a, error + (a - f64::from(b)).powi(2))
        });
    let mut spectral: Vec<_> = spectral.iter().flatten().copied().collect();
    spectral.sort_by(f64::total_cmp);
    let rank = (spectral.len() * 95).div_ceil(100).checked_sub(1)?;
    Some(Region {
        sent_peak: peak(sent),
        received_peak: peak(received),
        error_db: 10.0 * (error / power).max(1e-12).log10(),
        spectrum_p95_db: spectral[rank],
    })
}

#[cfg(test)]
mod tests {
    #![allow(clippy::unwrap_used)]

    use super::*;

    fn tone() -> Vec<i16> {
        (0..50 * FRAME)
            .map(|n| (10_000.0 * (TAU * (n % 96) as f64 / 96.0).sin()) as i16)
            .collect()
    }

    #[test]
    fn accounts_for_sample_delay_and_incomplete_audio() {
        let sent = tone();
        let delay = 312;
        let mut received = vec![0; delay];
        received.extend(&sent);
        let meter = Meter::default();
        let result = meter.compare(&sent, &received, delay).unwrap();
        assert_eq!(result.onset.received_peak, 10_000);
        assert_eq!(result.onset.error_db, -120.0);
        assert!(!result.peak_jump());
        assert!(!result.spectral_jump());
        assert!(meter.compare(&sent, &received, delay + 1).is_none());
        assert!(meter.compare(&sent[..FRAME], &received, 0).is_none());
        assert!(
            meter
                .compare(&sent[..sent.len() - 1], &received, 0)
                .is_none()
        );
        assert!(meter.compare(&vec![0; sent.len()], &received, 0).is_none());

        let anchor = &sent[..FRAME];
        let matched = align(anchor, &received, 300..=350).unwrap();
        assert_eq!(matched.start, delay);
        assert_eq!(matched.correlation, 1.0);
        assert!(align(&[0; FRAME], &received, 300..=350).is_none());
        assert!(align(anchor, &[], 0..=350).is_none());
    }

    #[test]
    fn aligns_recordings_from_the_body_when_the_onset_is_missing() {
        let mut sent = tone();
        for (n, sample) in sent[ONSET * FRAME..].iter_mut().enumerate() {
            *sample = (n.wrapping_mul(n) % 19_999) as i16 - 9_999;
        }
        sent.push(123); // A final partial frame is outside the comparison.
        let delay = 312;
        let mut received = vec![0; delay];
        received.extend(&sent[..sent.len() - 1]);
        received[delay..delay + 10 * FRAME].fill(0);
        received.extend([0; 480]);

        let (alignment, result) = compare_recordings(&sent, &received).unwrap();
        assert_eq!(alignment.start, delay);
        assert_eq!(result.body.error_db, -120.0);
        assert!(!result.peak_jump());
        assert!(result.spectral_jump());
        assert!(compare_recordings(&sent, &[0; 50 * FRAME]).is_err());
    }

    #[test]
    fn finds_injected_clipping_and_sound_loss() {
        let sent = tone();
        let meter = Meter::default();
        let mut received = sent.clone();
        for sample in &mut received[..10 * FRAME] {
            *sample = sample.saturating_mul(4);
        }
        let result = meter.compare(&sent, &received, 0).unwrap();
        assert_eq!(result.onset.received_peak, 32_768);
        assert!(result.peak_jump());
        assert!(result.spectral_jump());
        assert!(result.sustained_start_ms < 200);
        received[..10 * FRAME].fill(0);
        let result = meter.compare(&sent, &received, 0).unwrap();
        assert!(!result.peak_jump());
        assert!(result.spectral_jump());
        assert!(result.onset.error_db > result.body.error_db + 100.0);
    }

    #[test]
    fn rejects_change_common_to_body_and_short_glitch_in_spectral_check() {
        let sent = tone();
        let meter = Meter::default();
        let shifted: Vec<_> = sent.iter().map(|sample| sample * 3).collect();
        let result = meter.compare(&sent, &shifted, 0).unwrap();
        assert!(!result.peak_jump());
        assert!(!result.spectral_jump());

        let mut received = sent.clone();
        received[..2 * FRAME].fill(0);
        assert!(!meter.compare(&sent, &received, 0).unwrap().spectral_jump());
    }
}
