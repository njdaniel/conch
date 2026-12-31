//! `get_call_quality` in a managed session (issue #2826), against the fake SDK: the sample and
//! its ack, one question at a time, and nothing held up by an engine that does not answer.
//!
//! The clock is paused, and only a test moves it.

#![allow(clippy::unwrap_used, clippy::expect_used)]

mod support;

use std::time::Duration;

use conch_voice::quality::{READ_LIMIT, Stream, TrackStats};
use livekit::webrtc::stats::RtcStats;
use serde_json::{Value, json};
use tokio::time::Instant;

use support::managed::ManagedRig;

const V6: &str = "conch.voice_control.v6";

/// A track's counters, `at` seconds in: read as livekit reads the engine's JSON.
fn counted(identity: &str, at: i64, received: u64, lost: i64) -> TrackStats {
    let stats: Vec<RtcStats> = serde_json::from_value(json!([
        {"type": "inbound-rtp", "id": "IT01A7", "timestamp": at * 1_000_000, "kind": "audio",
         "ssrc": 7, "transportId": "T01", "packetsReceived": received, "packetsLost": lost,
         "jitter": 0.0032},
        {"type": "transport", "id": "T01", "selectedCandidatePairId": "CP1"},
        {"type": "candidate-pair", "id": "CP1", "currentRoundTripTime": 0.0218,
         "responsesReceived": 1},
    ]))
    .unwrap();
    TrackStats {
        identity: identity.to_owned(),
        track: format!("TR_{identity}"),
        stream: Stream::received(&stats).unwrap(),
    }
}

/// A connected session of an owner of `schema`.
struct Rig {
    managed: ManagedRig,
    schema: &'static str,
    id: i64,
}

impl Rig {
    async fn connected(schema: &'static str) -> Self {
        let mut managed = ManagedRig::start().await;
        let mut start = managed.start_command();
        start["schema"] = json!(schema);
        managed.send(&start);
        let rig = Self {
            managed,
            schema,
            id: 1,
        };
        rig.wait("the connected state", |events| {
            events.iter().any(|event| event["phase"] == "connected")
        })
        .await;
        rig
    }

    fn events(&self) -> Vec<Value> {
        self.managed
            .lines()
            .iter()
            .map(|line| serde_json::from_str(line).unwrap())
            .collect()
    }

    /// Yields while the pipes do their work, so that the clock does not move by itself.
    async fn wait(&self, what: &str, done: impl Fn(&[Value]) -> bool) {
        let limit = std::time::Instant::now() + Duration::from_secs(20);
        while !done(&self.events()) {
            assert!(
                std::time::Instant::now() < limit,
                "waiting for {what}\n{:?}",
                self.events()
            );
            tokio::task::yield_now().await;
        }
    }

    /// Sends a command and says its id.
    fn send(&mut self, kind: &str, fields: Value) -> i64 {
        self.id += 1;
        let mut command = ManagedRig::command(kind, self.id, fields);
        command["schema"] = json!(self.schema);
        self.managed.send(&command);
        self.id
    }

    async fn ack(&self, id: i64) -> Value {
        let found = |events: &[Value]| {
            events
                .iter()
                .find(|event| event["kind"] == "ack" && event["id"] == id)
                .cloned()
        };
        self.wait(&format!("the ack of {id}"), |events| {
            found(events).is_some()
        })
        .await;
        found(&self.events()).unwrap()
    }

    /// The kind of every event from the ack of `after` on, with an ack's id.
    fn since(&self, after: i64) -> Vec<String> {
        self.events()
            .iter()
            .map(|event| match event["id"].as_i64() {
                Some(id) => format!("ack {id}"),
                None => event["kind"].as_str().unwrap().to_owned(),
            })
            .skip_while(|event| *event != format!("ack {after}"))
            .skip(1)
            .collect()
    }

    fn samples(&self) -> Vec<Value> {
        let mut events = self.events();
        events.retain(|event| event["kind"] == "call_quality");
        events
    }

    async fn leave(mut self) {
        let leave = self.send("leave", json!({}));
        assert_eq!(self.ack(leave).await["ok"], true);
        assert_eq!(self.managed.exit_code().await, 0);
    }
}

/// One event for each person, then the ack; and the engine is asked for nothing in between.
#[tokio::test(start_paused = true)]
async fn each_person_is_sampled_once_a_question_and_only_when_asked() {
    for schema in ["conch.voice_control.v4", "conch.voice_control.v5", V6] {
        let mut rig = Rig::connected(schema).await;
        tokio::time::advance(Duration::from_secs(30)).await;
        assert_eq!(rig.managed.sdk.stats_read(), 0, "nobody asked");

        // Nobody else is there.
        let empty = rig.send("get_call_quality", json!({}));
        assert_eq!(rig.ack(empty).await["ok"], true);
        assert!(rig.samples().is_empty());

        let sdk = rig.managed.sdk.clone();
        sdk.count_as(vec![counted("p9", 1, 1_000, 0), counted("p4", 1, 500, 5)]);
        let first = rig.send("get_call_quality", json!({}));
        assert_eq!(rig.ack(first).await["ok"], true);
        assert_eq!(
            rig.since(empty),
            ["call_quality", "call_quality", &format!("ack {first}")]
        );
        sdk.count_as(vec![counted("p9", 3, 1_097, 3), counted("p4", 3, 600, 5)]);
        let second = rig.send("get_call_quality", json!({}));
        assert_eq!(rig.ack(second).await["ok"], true);

        let samples: Vec<Value> = rig
            .samples()
            .into_iter()
            .map(|mut sample| {
                sample.as_object_mut().unwrap().remove("seq");
                sample
            })
            .collect();
        let sample = |principal: i64, loss: Option<i64>| {
            let mut sample = json!({"schema": schema, "kind": "call_quality",
                "principal_id": principal, "jitter_us": 3200, "rtt_us": 21800});
            if let Some(loss) = loss {
                sample["loss_basis_points"] = json!(loss);
            }
            sample
        };
        assert_eq!(
            samples,
            [
                sample(4, None),
                sample(9, None),
                sample(4, Some(0)),
                sample(9, Some(300))
            ]
        );
        assert_eq!(sdk.stats_read(), 3);
        rig.leave().await;
    }
}

/// An engine that does not answer holds up nothing but the answers' order: a mute is carried
/// out at once, and after the limit the question is answered with an empty sample. A question
/// after it does not ask again while the read is still under way.
#[tokio::test(start_paused = true)]
async fn an_engine_that_hangs_holds_up_no_command() {
    let mut rig = Rig::connected(V6).await;
    let sdk = rig.managed.sdk.clone();
    sdk.count_as(vec![counted("p9", 1, 1_000, 0)]);
    let engine = sdk.hold_next_stats();
    let asked = Instant::now();
    let quality = rig.send("get_call_quality", json!({}));
    let mute = rig.send("set_mute", json!({"muted": true}));
    rig.wait("the muted state", |events| {
        events.iter().any(|event| event["muted"] == true)
    })
    .await;
    assert_eq!(asked.elapsed(), Duration::ZERO);
    assert!(
        !rig.events().iter().any(|event| event["id"] == mute),
        "acks keep their order"
    );

    tokio::time::advance(READ_LIMIT).await;
    assert_eq!(rig.ack(mute).await["ok"], true);
    assert_eq!(rig.ack(quality).await["ok"], true);
    assert_eq!(rig.since(quality), [format!("ack {mute}")]);

    let again = rig.send("get_call_quality", json!({}));
    assert_eq!(rig.ack(again).await["ok"], true);
    assert_eq!(sdk.stats_read(), 1, "the engine was asked again");
    assert!(rig.samples().is_empty(), "the late read answers nobody");
    engine.notify_one();
    for _ in 0..100 {
        tokio::task::yield_now().await;
    }
    assert!(rig.samples().is_empty(), "the late read answers nobody");
    let back = rig.send("get_call_quality", json!({}));
    assert_eq!(rig.ack(back).await["ok"], true);
    assert_eq!(rig.samples().len(), 1);
    rig.leave().await;
}

/// The transcript `transcript-overlapping-call-quality-polls.json` of `pkg/schema`.
#[tokio::test(start_paused = true)]
async fn a_question_that_overlaps_another_is_refused_in_its_turn() {
    let mut rig = Rig::connected(V6).await;
    let sdk = rig.managed.sdk.clone();
    let engine = sdk.hold_next_stats();
    let first = rig.send("get_call_quality", json!({}));
    let second = rig.send("get_call_quality", json!({}));
    // Read after both: once its state is there, both have been taken.
    let mute = rig.send("set_mute", json!({"muted": true}));
    rig.wait("the muted state", |events| {
        events.iter().any(|event| event["muted"] == true)
    })
    .await;
    sdk.count_as(vec![counted("p9", 1, 1_000, 0)]);
    engine.notify_one();
    assert_eq!(rig.ack(second).await["error"], "invalid");
    assert_eq!(rig.ack(mute).await["ok"], true);
    assert_eq!(rig.ack(first).await["ok"], true);
    assert_eq!(
        rig.since(first),
        [format!("ack {second}"), format!("ack {mute}")]
    );
    assert_eq!(rig.samples().len(), 1, "one sample, for the first");
    assert_eq!(sdk.stats_read(), 1);
    rig.leave().await;
}

/// Leaving during a read waits for nothing of it, and answers everything first.
#[tokio::test(start_paused = true)]
async fn leaving_does_not_wait_for_the_engine() {
    let mut rig = Rig::connected(V6).await;
    let _engine = rig.managed.sdk.hold_next_stats();
    let quality = rig.send("get_call_quality", json!({}));
    let leave = rig.send("leave", json!({}));
    let asked = Instant::now();
    assert_eq!(rig.ack(quality).await["ok"], true);
    assert_eq!(rig.ack(leave).await["ok"], true);
    assert!(asked.elapsed() < READ_LIMIT, "{:?}", asked.elapsed());
    assert_eq!(rig.managed.exit_code().await, 0);
    assert!(rig.samples().is_empty());
}

/// While the helper is still starting there is no call to ask about, and an owner of v3 has
/// no such command.
#[tokio::test(start_paused = true)]
async fn there_is_no_sample_before_a_call_or_before_v4() {
    let mut managed = ManagedRig::start().await;
    let mut start = managed.start_command();
    start["schema"] = json!(V6);
    managed.send(&start);
    let mut rig = Rig {
        managed,
        schema: V6,
        id: 1,
    };
    let quality = rig.send("get_call_quality", json!({}));
    assert_eq!(rig.ack(quality).await["ok"], true);
    assert!(rig.samples().is_empty());
    rig.leave().await;

    let mut rig = Rig::connected("conch.voice_control.v3").await;
    let quality = rig.send("get_call_quality", json!({}));
    assert_eq!(rig.ack(quality).await["error"], "unknown_kind");
    assert_eq!(rig.managed.sdk.stats_read(), 0);
    rig.leave().await;
}
