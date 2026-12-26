//! What the probes in this directory share: the clock and the lines they write, the values
//! they must never write, and what the process costs.
//!
//! Input: values to keep out of the output ([`Secrets::add`]), and events. Output: one JSON
//! object per line on standard output, each with `ev` and `t_ms`, a monotonic time in
//! milliseconds since the process started; and [`stats`], read from `/proc/self`. It owns the
//! process's start time and the list of secrets.

use std::io::Write;
use std::sync::{Mutex, MutexGuard, OnceLock, PoisonError};
use std::time::{Instant, SystemTime, UNIX_EPOCH};

use serde_json::{Value, json};

// ------------------------------------------------------------------ output

static START: OnceLock<Instant> = OnceLock::new();

/// Milliseconds since the process started, from the monotonic clock.
pub fn now_ms() -> f64 {
    let micros = START.get_or_init(Instant::now).elapsed().as_micros();
    micros as f64 / 1000.0
}

pub fn unix_us() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_micros() as u64)
        .unwrap_or(0)
}

/// Writes one event that happened at `t_ms`. A reader that has gone away ends the probe.
pub fn emit_at(t_ms: f64, ev: &str, mut fields: Value) {
    if let Value::Object(map) = &mut fields {
        map.insert("t_ms".into(), json!((t_ms * 1000.0).round() / 1000.0));
        map.insert("ev".into(), json!(ev));
    }
    let mut out = std::io::stdout().lock();
    if writeln!(out, "{fields}")
        .and_then(|()| out.flush())
        .is_err()
    {
        std::process::exit(3);
    }
}

pub fn emit(ev: &str, fields: Value) {
    emit_at(now_ms(), ev, fields);
}

pub fn lock<T>(m: &Mutex<T>) -> MutexGuard<'_, T> {
    m.lock().unwrap_or_else(PoisonError::into_inner)
}

// ----------------------------------------------------------------- secrets

/// The values that must never be printed, each with the name it is replaced by.
pub struct Secrets {
    known: Mutex<Vec<(String, String)>>,
}

pub static SECRETS: Secrets = Secrets {
    known: Mutex::new(Vec::new()),
};

impl Secrets {
    pub fn add(&self, name: &str, value: &str) {
        if value.is_empty() {
            return;
        }
        let mut known = lock(&self.known);
        if !known.iter().any(|(_, v)| v == value) {
            known.push((name.to_owned(), value.to_owned()));
            // Longest first, so a whole token is replaced before one of its segments.
            known.sort_by_key(|(_, v)| std::cmp::Reverse(v.len()));
        }
    }

    pub fn snapshot(&self) -> Vec<(String, String)> {
        lock(&self.known).clone()
    }

    /// `text` with every known secret, and anything shaped like a JWT, replaced.
    pub fn redact(&self, text: &str) -> String {
        let mut out = text.to_owned();
        for (name, value) in self.snapshot() {
            out = out.replace(&value, &format!("[{name}]"));
        }
        let mut cleaned = String::with_capacity(out.len());
        let mut from = 0;
        for (start, end) in jwt_spans(&out) {
            cleaned.push_str(&out[from..start]);
            cleaned.push_str("[jwt]");
            from = end;
        }
        cleaned.push_str(&out[from..]);
        cleaned
    }
}

/// Byte ranges of `text` that look like a JWT: three runs of base64url characters joined by
/// dots, the first two starting with `eyJ` (a JSON object, base64-encoded).
pub fn jwt_spans(text: &str) -> Vec<(usize, usize)> {
    let bytes = text.as_bytes();
    let run = |from: usize| -> usize {
        let mut i = from;
        while i < bytes.len()
            && (bytes[i].is_ascii_alphanumeric() || matches!(bytes[i], b'-' | b'_'))
        {
            i += 1;
        }
        i
    };
    let mut spans = Vec::new();
    let mut i = 0;
    while let Some(found) = text[i..].find("eyJ") {
        let start = i + found;
        let first = run(start);
        i = first.max(start + 3);
        if bytes.get(first) != Some(&b'.') || !text[first + 1..].starts_with("eyJ") {
            continue;
        }
        let second = run(first + 1);
        if bytes.get(second) != Some(&b'.') {
            continue;
        }
        let third = run(second + 1);
        if third > second + 1 {
            spans.push((start, third));
            i = third;
        }
    }
    spans
}

// ------------------------------------------------------------------- stats

/// CPU time in clock ticks (user, system) from `/proc/self/stat`, and resident memory and
/// thread count from `/proc/self/status`. The reader turns ticks into seconds.
pub fn stats() -> Value {
    let stat = std::fs::read_to_string("/proc/self/stat").unwrap_or_default();
    // The fields after the command name, which is in brackets and may contain spaces.
    let fields: Vec<&str> = stat
        .rsplit(')')
        .next()
        .unwrap_or("")
        .split_whitespace()
        .collect();
    let ticks = |i: usize| fields.get(i).and_then(|v| v.parse::<u64>().ok());
    let status = std::fs::read_to_string("/proc/self/status").unwrap_or_default();
    let field = |name: &str| {
        status
            .lines()
            .find_map(|line| line.strip_prefix(name))
            .and_then(|rest| rest.trim_start_matches(':').split_whitespace().next())
            .and_then(|v| v.parse::<u64>().ok())
    };
    json!({
        "utime_ticks": ticks(11),
        "stime_ticks": ticks(12),
        "rss_kb": field("VmRSS"),
        "rss_peak_kb": field("VmHWM"),
        "threads": field("Threads"),
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn secrets_and_anything_like_a_token_are_replaced() {
        let secrets = Secrets {
            known: Mutex::new(Vec::new()),
        };
        secrets.add("room_name", "fake-room");
        secrets.add("room_name", "");
        secrets.add("join_token", "fake-room-token");
        for (text, want) in [
            ("nothing here", "nothing here"),
            ("no room fake-room!", "no room [room_name]!"),
            // The longer one first, or a part of it would be left.
            ("bad fake-room-token", "bad [join_token]"),
            (
                "one eyJmYWtl.eyJmYWtl.fake-signature more",
                "one [jwt] more",
            ),
            ("eyJmYWtl.not-a-token", "eyJmYWtl.not-a-token"),
        ] {
            assert_eq!(secrets.redact(text), want);
        }
    }
}
