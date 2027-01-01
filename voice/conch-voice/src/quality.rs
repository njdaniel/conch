//! How good the call is, for the owner's diagnostics (`get_call_quality`, issue #2826):
//! packets lost, jitter and round trip of the microphone this client sends and of each
//! person it receives.
//!
//! Input: the owner's question, the room to ask ([`RoomHandle::call_stats`]) and what the
//! media engine counts, one [`TrackStats`] a track. Output: one [`CallQualityV4`] for each
//! person, from the counters now and those of the question before. Owns: those earlier
//! counters, and the one read of the engine's that is under way.
//!
//! What it keeps:
//!
//! - **It costs nothing until it is asked, and never holds the session.** The read runs on a
//!   task of its own; the session loop only waits for it beside everything else it waits for.
//!   Past [`READ_LIMIT`] the question is answered with an empty sample. No second read
//!   begins while an earlier one has not come back, however late it is.
//! - **The numbers are the browser's** (`web/src/voice/stats.ts`, `callQuality`): loss is over
//!   the interval between two questions, on one RTP stream, and there is none in the first
//!   sample, after a counter went back, on a clock that stood still, or with no packet
//!   expected. Jitter and the round trip are what the engine says now: the round trip from
//!   the sender's reports if it has one, else that of the connection to the media server.
//! - **Nobody is named but to the owner.** `Debug` shows neither a person nor a number, and
//!   nothing here is logged but that a read was late. The engine's statistics hold network
//!   addresses; none of them is read here.
//!
//! One thing cannot be told apart: livekit 0.9.4 reads a number the engine left out as 0.
//! For the round trip, a 0 counts only if the engine also says that it measured one. Jitter
//! and the packet counts are always there for a stream that has had a packet.

use std::collections::BTreeMap;
use std::fmt;
use std::future::Future;
use std::time::Duration;

use conch_voice_api::{
    CallQualityV4, VOICE_CONTROL_MAX_ID, VOICE_CONTROL_V4_MAX_LOSS_BASIS_POINTS,
};
use livekit::webrtc::stats::RtcStats;
use tokio::task::JoinHandle;
use tokio::time::Instant;

use crate::session::principal_of;

#[cfg(doc)]
use crate::sdk::RoomHandle;

/// The longest a question waits for the media engine. Answers to later commands wait behind
/// it, so it is far below the owner's limit for an ack.
pub const READ_LIMIT: Duration = Duration::from_millis(500);

/// The longest interval loss is counted over, in microseconds: the owner asks every two
/// seconds while its diagnostics are open, and counters older than this are from when they
/// were open before.
const LONGEST_INTERVAL_US: i64 = 5_000_000;

/// One RTP stream as the media engine counts it.
#[derive(Clone, PartialEq)]
pub struct Stream {
    /// The engine's id of the stream and its SSRC: a stream with another of either is a
    /// different one, and its counters have nothing to do with these.
    id: (String, u32),
    /// When it was counted, in microseconds.
    at: i64,
    /// Packets that arrived, and packets that did not; `None` when the other end, which
    /// counts what this client sends, has not said yet.
    packets: Option<(i64, i64)>,
    /// Seconds.
    jitter: Option<f64>,
    /// Seconds.
    round_trip: Option<f64>,
}

impl Stream {
    /// The audio stream that is received, in the statistics of a remote track.
    #[must_use]
    pub fn received(stats: &[RtcStats]) -> Option<Self> {
        let inbound = stats.iter().find_map(|stat| match stat {
            RtcStats::InboundRtp(stat) if stat.stream.kind == "audio" => Some(stat),
            _ => None,
        })?;
        let from_reports = stats.iter().find_map(|stat| match stat {
            RtcStats::RemoteOutboundRtp(stat) if stat.rtc.id == inbound.inbound.remote_id => {
                let remote = &stat.remote_outbound;
                measured(remote.round_trip_time, remote.round_trip_time_measurements)
            }
            _ => None,
        });
        Some(Self {
            id: (inbound.rtc.id.clone(), inbound.stream.ssrc),
            at: inbound.rtc.timestamp,
            packets: i64::try_from(inbound.received.packets_received)
                .ok()
                .map(|received| (received, inbound.received.packets_lost)),
            jitter: Some(inbound.received.jitter),
            round_trip: from_reports.or_else(|| to_server(stats, &inbound.stream.transport_id)),
        })
    }

    /// The audio stream that is sent, in the statistics of this client's microphone. What
    /// arrived of it is what the media server reports.
    #[must_use]
    pub fn sent(stats: &[RtcStats]) -> Option<Self> {
        let outbound = stats.iter().find_map(|stat| match stat {
            RtcStats::OutboundRtp(stat) if stat.stream.kind == "audio" => Some(stat),
            _ => None,
        })?;
        let report = stats.iter().find_map(|stat| match stat {
            RtcStats::RemoteInboundRtp(stat) if stat.rtc.id == outbound.outbound.remote_id => {
                Some(stat)
            }
            _ => None,
        });
        let from_reports = report.and_then(|report| {
            let remote = &report.remote_inbound;
            measured(remote.round_trip_time, remote.round_trip_time_measurements)
        });
        Some(Self {
            id: (outbound.rtc.id.clone(), outbound.stream.ssrc),
            at: outbound.rtc.timestamp,
            packets: report.and_then(|report| {
                let lost = report.received.packets_lost;
                let sent = i64::try_from(outbound.sent.packets_sent).ok()?;
                Some((sent.saturating_sub(lost), lost))
            }),
            jitter: report.map(|report| report.received.jitter),
            round_trip: from_reports.or_else(|| to_server(stats, &outbound.stream.transport_id)),
        })
    }

    /// The part of the packets expected since `before` that was lost, in hundredths of a
    /// percent, rounded down: the owner rounds what it shows.
    fn loss(&self, before: &Self) -> Option<u64> {
        let elapsed = self.at.checked_sub(before.at)?;
        if self.id != before.id || !(1..=LONGEST_INTERVAL_US).contains(&elapsed) {
            return None;
        }
        let ((arrived, lost), (arrived_then, lost_then)) = (self.packets?, before.packets?);
        let since = |now: i64, then: i64| u64::try_from(now.checked_sub(then)?).ok();
        let (arrived, lost) = (since(arrived, arrived_then)?, since(lost, lost_then)?);
        let expected = arrived.checked_add(lost)?;
        lost.checked_mul(VOICE_CONTROL_V4_MAX_LOSS_BASIS_POINTS)?
            .checked_div(expected)
    }
}

/// Shows that there is a stream, and nothing of it.
impl fmt::Debug for Stream {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("Stream(..)")
    }
}

/// A round trip in seconds, if the engine has measured one.
fn measured(round_trip: f64, times: u64) -> Option<f64> {
    (round_trip > 0.0 || times > 0).then_some(round_trip)
}

/// The round trip of the connection in use on the transport `id`.
fn to_server(stats: &[RtcStats], id: &str) -> Option<f64> {
    let pair = stats.iter().find_map(|stat| match stat {
        RtcStats::Transport(stat) if stat.rtc.id == id => {
            Some(&stat.transport.selected_candidate_pair_id)
        }
        _ => None,
    })?;
    stats.iter().find_map(|stat| match stat {
        RtcStats::CandidatePair(stat) if stat.rtc.id == *pair => measured(
            stat.candidate_pair.current_round_trip_time,
            stat.candidate_pair.responses_received,
        ),
        _ => None,
    })
}

/// Seconds as whole microseconds, if that is a number the owner can be told.
fn micros(seconds: f64) -> Option<u64> {
    let micros = (seconds * 1e6).round();
    // 2^53 - 1 is exact as an f64, so the comparison is too.
    (micros.is_finite() && (0.0..=VOICE_CONTROL_MAX_ID as f64).contains(&micros))
        .then_some(micros as u64)
}

/// What the media engine counts for one track in the room.
#[derive(Clone)]
pub struct TrackStats {
    /// The identity whose track it is, this client's own for its microphone.
    pub identity: String,
    /// The track's id.
    pub track: String,
    /// Its stream.
    pub stream: Stream,
}

/// Shows that it is a track's, and nothing of whose.
impl fmt::Debug for TrackStats {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("TrackStats(..)")
    }
}

/// What becomes of a question.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Asked {
    /// Its sample is being taken: [`CallQuality::sample`] gives it.
    Reading,
    /// There is nothing to read, or an earlier read has still not come back: an empty sample.
    Nothing,
}

/// The call's quality from one question to the next.
#[derive(Default)]
pub struct CallQuality {
    /// The stream of each track, by the track's id, as the question before found it.
    before: BTreeMap<String, Stream>,
    /// The read under way. It stays here past its limit, until it has come back.
    reading: Option<JoinHandle<Vec<TrackStats>>>,
    /// When the question that waits for it is given up.
    until: Option<Instant>,
    /// Whether a late read was logged, which is done once.
    said_late: bool,
}

impl CallQuality {
    /// Begins to answer a question with what `read` gives, if there is a room to ask. The
    /// caller asks for one sample at a time.
    pub fn ask<F>(&mut self, read: Option<impl FnOnce() -> F>) -> Asked
    where
        F: Future<Output = Vec<TrackStats>> + Send + 'static,
    {
        // One that came back after its limit answers nobody: it is of another moment.
        self.reading.take_if(|reading| reading.is_finished());
        let (None, Some(read)) = (&self.reading, read) else {
            return Asked::Nothing;
        };
        self.reading = Some(tokio::spawn(read()));
        self.until = Some(Instant::now() + READ_LIMIT);
        Asked::Reading
    }

    /// The sample that was asked for, once it is taken or its time is up; never, if none
    /// was. Dropping this future loses nothing.
    pub async fn sample(&mut self) -> Vec<CallQualityV4> {
        let (Some(until), Some(reading)) = (self.until, self.reading.as_mut()) else {
            return std::future::pending().await;
        };
        let read = tokio::time::timeout_at(until, reading).await;
        self.until = None;
        match read {
            Ok(stats) => {
                self.reading = None;
                self.take(stats.unwrap_or_default())
            }
            Err(_) => {
                if !std::mem::replace(&mut self.said_late, true) {
                    log::warn!(
                        "the media engine's statistics took longer than {} ms",
                        READ_LIMIT.as_millis()
                    );
                }
                Vec::new()
            }
        }
    }

    /// Gives up the question that waits, as the session is ending.
    pub fn give_up(&mut self) {
        self.until = None;
    }

    /// Each person's sample from what the engine counts now, which is kept for the next. A
    /// track that is gone is forgotten. Somebody with two tracks, as one replaces the other,
    /// is sampled once.
    fn take(&mut self, stats: Vec<TrackStats>) -> Vec<CallQualityV4> {
        let before = std::mem::take(&mut self.before);
        let mut people = BTreeMap::new();
        for TrackStats {
            identity,
            track,
            stream,
        } in stats
        {
            let Some(principal_id) = principal_of(&identity) else {
                continue;
            };
            people.insert(
                principal_id,
                CallQualityV4 {
                    principal_id,
                    loss_basis_points: before.get(&track).and_then(|then| stream.loss(then)),
                    jitter_us: stream.jitter.and_then(micros),
                    rtt_us: stream.round_trip.and_then(micros),
                },
            );
            self.before.insert(track, stream);
        }
        people.into_values().collect()
    }
}

#[cfg(test)]
mod tests {
    use std::future::{Ready, pending, ready};

    use serde_json::{Value, json};

    use super::*;

    /// The engine's statistics, read as livekit reads them: from the engine's own JSON.
    fn read(stats: &Value) -> Vec<RtcStats> {
        serde_json::from_value(stats.clone()).unwrap()
    }

    /// A remote track's statistics as libwebrtc writes them, cut to a few of the fields, with
    /// `change` made to its stream.
    fn remote(at: i64, received: u64, lost: i64, change: impl FnOnce(&mut Value)) -> Vec<RtcStats> {
        let mut inbound = json!({
            "type": "inbound-rtp", "id": "IT01A7", "timestamp": at, "kind": "audio",
            "ssrc": 7, "transportId": "T01", "packetsReceived": received, "packetsLost": lost,
            "jitter": 0.0035,
        });
        change(&mut inbound);
        read(&json!([
            {"type": "codec", "id": "CIT01", "timestamp": at, "mimeType": "audio/opus"},
            {"type": "inbound-rtp", "id": "IT01V8", "timestamp": at, "kind": "video", "ssrc": 8},
            inbound,
            {"type": "remote-outbound-rtp", "id": "ROA7", "timestamp": at, "kind": "audio",
             "ssrc": 7, "roundTripTime": 0.031, "roundTripTimeMeasurements": 2},
            {"type": "transport", "id": "T01", "timestamp": at, "selectedCandidatePairId": "CP1"},
            {"type": "candidate-pair", "id": "CP0", "timestamp": at,
             "currentRoundTripTime": 0.9, "responsesReceived": 4},
            {"type": "candidate-pair", "id": "CP1", "timestamp": at,
             "currentRoundTripTime": 0.021, "responsesReceived": 4},
        ]))
    }

    /// What the browser's test has: 3 lost of 100 expected in two seconds.
    const THEN: (i64, u64, i64) = (1_000_000, 1_000, 20);
    const NOW: (i64, u64, i64) = (3_000_000, 1_097, 23);

    fn then() -> Stream {
        Stream::received(&remote(THEN.0, THEN.1, THEN.2, |_| {})).unwrap()
    }

    fn track(identity: &str, track: &str, stream: Stream) -> TrackStats {
        TrackStats {
            identity: identity.to_owned(),
            track: track.to_owned(),
            stream,
        }
    }

    #[test]
    fn a_person_is_sampled_over_the_interval_between_two_questions() {
        let mut quality = CallQuality::default();
        let first = quality.take(vec![track("p7", "TR_a", then())]);
        let metrics = |sample: &[CallQualityV4]| {
            sample
                .iter()
                .map(|q| (q.principal_id, q.loss_basis_points, q.jitter_us, q.rtt_us))
                .collect::<Vec<_>>()
        };
        assert_eq!(
            metrics(&first),
            [(7, None, Some(3_500), Some(21_000))],
            "no interval yet"
        );
        let now = Stream::received(&remote(NOW.0, NOW.1, NOW.2, |_| {})).unwrap();
        let second = quality.take(vec![
            track("p7", "TR_a", now.clone()),
            // Neither is a person with a voice in the roster.
            track("p7.screen", "TR_b", now.clone()),
            track("somebody", "TR_c", now),
        ]);
        assert_eq!(
            metrics(&second),
            [(7, Some(300), Some(3_500), Some(21_000))]
        );
    }

    /// Each row is what the later question finds changed, and the loss it then says.
    #[test]
    fn loss_needs_two_counts_of_one_stream() {
        type Row = (&'static str, (i64, u64, i64), fn(&mut Value), Option<u64>);
        let rows: [Row; 13] = [
            ("as counted", NOW, |_| {}, Some(300)),
            ("nothing lost", (NOW.0, 1_100, 20), |_| {}, Some(0)),
            ("everything lost", (NOW.0, 1_000, 120), |_| {}, Some(10_000)),
            // 1 of 3: 33.33 percent, rounded down.
            ("rounded down", (NOW.0, 1_002, 21), |_| {}, Some(3_333)),
            ("nothing expected", (NOW.0, 1_000, 20), |_| {}, None),
            ("received went back", (NOW.0, 5, 23), |_| {}, None),
            ("lost went back", (NOW.0, 1_097, 19), |_| {}, None),
            ("a clock standing still", (THEN.0, 1_097, 23), |_| {}, None),
            ("a clock going back", (THEN.0 - 1, 1_097, 23), |_| {}, None),
            ("asked too long ago", (7_000_000, 1_097, 23), |_| {}, None),
            ("another ssrc", NOW, |s| s["ssrc"] = json!(9), None),
            ("another stream", NOW, |s| s["id"] = json!("IT01A9"), None),
            (
                "no counters",
                NOW,
                |s| {
                    let fields = s.as_object_mut().unwrap();
                    fields.remove("packetsReceived");
                    fields.remove("packetsLost");
                },
                None,
            ),
        ];
        for (what, (at, received, lost), change, want) in rows {
            let now = Stream::received(&remote(at, received, lost, change)).unwrap();
            assert_eq!(now.loss(&then()), want, "{what}");
        }
    }

    #[test]
    fn the_round_trip_is_the_reports_if_they_have_one_else_the_connections() {
        type Change = fn(&mut Value);
        let rows: [(&str, Change, Option<f64>); 4] = [
            ("the connection's", |_| {}, Some(0.021)),
            (
                "the reports'",
                |s| s["remoteId"] = json!("ROA7"),
                Some(0.031),
            ),
            // The report is there and has measured nothing.
            (
                "no such report",
                |s| s["remoteId"] = json!("ROA8"),
                Some(0.021),
            ),
            ("no transport", |s| s["transportId"] = json!("T02"), None),
        ];
        for (what, change, want) in rows {
            let stream = Stream::received(&remote(1, 1, 0, change)).unwrap();
            assert_eq!(stream.round_trip, want, "{what}");
        }
        // A 0 is a round trip when it was measured, and a missing one is none.
        let pair = |pair: Value| {
            let mut stats = json!([
                {"type": "inbound-rtp", "id": "I", "kind": "audio", "transportId": "T"},
                {"type": "transport", "id": "T", "selectedCandidatePairId": "CP"},
                {"type": "candidate-pair", "id": "CP"},
            ]);
            for (key, value) in pair.as_object().unwrap() {
                stats[2][key] = value.clone();
            }
            Stream::received(&read(&stats)).unwrap().round_trip
        };
        assert_eq!(
            pair(json!({"currentRoundTripTime": 0.0, "responsesReceived": 1})),
            Some(0.0)
        );
        assert_eq!(pair(json!({})), None);
    }

    #[test]
    fn a_track_with_no_audio_stream_has_no_sample() {
        assert!(Stream::received(&[]).is_none());
        assert!(Stream::sent(&[]).is_none());
        let video = json!([
            {"type": "inbound-rtp", "id": "I", "kind": "video"},
            {"type": "outbound-rtp", "id": "O", "kind": "video"},
        ]);
        assert!(Stream::received(&read(&video)).is_none());
        assert!(Stream::sent(&read(&video)).is_none());
    }

    /// This client's microphone: what arrived is the media server's count.
    #[test]
    fn the_microphone_is_sampled_by_what_the_server_reports() {
        let sent = |at: i64, sent: u64, report: Option<i64>| {
            let mut stats = json!([
                {"type": "outbound-rtp", "id": "OT01A5", "timestamp": at, "kind": "audio",
                 "ssrc": 5, "transportId": "T01", "remoteId": "RIA5", "packetsSent": sent},
            ]);
            if let Some(lost) = report {
                stats.as_array_mut().unwrap().push(json!(
                    {"type": "remote-inbound-rtp", "id": "RIA5", "timestamp": at, "kind": "audio",
                     "ssrc": 5, "packetsLost": lost, "jitter": 0.002, "roundTripTime": 0.018,
                     "roundTripTimeMeasurements": 1}
                ));
            }
            Stream::sent(&read(&stats)).unwrap()
        };
        let silent = sent(1_000_000, 500, None);
        assert_eq!(
            (silent.packets, silent.jitter, silent.round_trip),
            (None, None, None)
        );
        let (then, now) = (
            sent(1_000_000, 500, Some(10)),
            sent(3_000_000, 600, Some(15)),
        );
        assert_eq!(now.loss(&then), Some(500), "5 lost of 100 sent");
        assert_eq!((now.jitter, now.round_trip), (Some(0.002), Some(0.018)));
        assert_eq!(now.loss(&silent), None, "nothing was reported before");
        // Muted: nothing was sent.
        assert_eq!(sent(3_000_000, 500, Some(10)).loss(&then), None);
    }

    /// Somebody who left and came back has a new track; an engine that gives it the old
    /// stream's id and counters still says no loss for it at first.
    #[test]
    fn a_track_that_ended_is_forgotten() {
        let mut quality = CallQuality::default();
        let now = Stream::received(&remote(NOW.0, NOW.1, NOW.2, |_| {})).unwrap();
        quality.take(vec![
            track("p7", "TR_a", then()),
            track("p8", "TR_b", then()),
        ]);
        let left = quality.take(vec![track("p8", "TR_b", now.clone())]);
        assert_eq!(left.len(), 1, "{left:?}");
        assert_eq!(left[0].principal_id, 8);
        assert_eq!(quality.before.len(), 1);
        let back = quality.take(vec![track("p7", "TR_a", now)]);
        assert_eq!(back[0].loss_basis_points, None);
    }

    #[test]
    fn a_number_that_is_none_is_left_out() {
        for (seconds, want) in [
            (0.0, Some(0)),
            (0.0218, Some(21_800)),
            (-0.001, None),
            (f64::NAN, None),
            (f64::INFINITY, None),
            (1e10, None),
        ] {
            assert_eq!(micros(seconds), want, "{seconds}");
        }
    }

    /// A read past its limit answers with nothing, and holds up every later question's read
    /// until it has come back; what it then brings is of another moment, and is not used.
    #[tokio::test(start_paused = true)]
    async fn one_read_at_a_time_and_none_past_its_limit() {
        let mut quality = CallQuality::default();
        let nobody: Option<fn() -> Ready<Vec<TrackStats>>> = None;
        assert_eq!(quality.ask(nobody), Asked::Nothing);

        let (late, came_back) = tokio::sync::oneshot::channel::<()>();
        let read = async move {
            let _ = came_back.await;
            vec![track("p7", "TR_a", then())]
        };
        assert_eq!(quality.ask(Some(|| read)), Asked::Reading);
        let asked = Instant::now();
        assert_eq!(quality.sample().await, []);
        assert_eq!(asked.elapsed(), READ_LIMIT);
        let again = || Some(|| ready(vec![track("p7", "TR_a", then())]));
        assert_eq!(quality.ask(again()), Asked::Nothing, "still under way");

        late.send(()).unwrap();
        tokio::task::yield_now().await;
        assert_eq!(quality.ask(again()), Asked::Reading);
        assert_eq!(quality.sample().await.len(), 1);
        // With nothing asked there is nothing to wait for.
        let idle = tokio::time::timeout(Duration::from_secs(60), quality.sample()).await;
        assert!(idle.is_err());
    }

    /// A read that ended without an answer is an empty sample, and the next is taken.
    #[tokio::test(start_paused = true)]
    async fn a_read_that_fails_or_is_given_up_leaves_the_next_free() {
        let read = tokio::spawn(pending());
        read.abort();
        let mut quality = CallQuality {
            reading: Some(read),
            until: Some(Instant::now() + READ_LIMIT),
            ..CallQuality::default()
        };
        assert_eq!(quality.sample().await, []);
        let some = || Some(|| ready(vec![track("p7", "TR_a", then())]));
        assert_eq!(quality.ask(some()), Asked::Reading);
        quality.give_up();
        let idle = tokio::time::timeout(Duration::from_secs(60), quality.sample()).await;
        assert!(idle.is_err(), "given up");
        assert_eq!(quality.ask(some()), Asked::Reading);
    }

    #[test]
    fn debug_shows_nobody() {
        let shown = format!("{:?}", track("p48151", "TR_a", then()));
        assert_eq!(shown, "TrackStats(..)");
        assert_eq!(format!("{:?}", then()), "Stream(..)");
    }
}
