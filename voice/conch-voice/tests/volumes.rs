//! How loud each person is played in a managed session (`conch.voice_control.v6`, issue
//! #3576): nobody before the owner has said the volumes, and a person who was turned down
//! never, however often the connection or their track comes back.
//!
//! Each person here sends a level of their own, so a sample of the mix says who is in it.

#![allow(clippy::unwrap_used, clippy::expect_used)]

mod support;

use std::time::Duration;

use conch_voice::sdk::{DisconnectReason, SdkEvent};
use conch_voice_audio::{FRAME_LEN, Frame};
use serde_json::{Value, json};
use tokio::sync::mpsc;

use support::managed::ManagedRig;

const V5: &str = "conch.voice_control.v5";
const V6: &str = "conch.voice_control.v6";

/// Alice's level (p3), Carol's (p4), and Alice's share's.
const ALICE: f32 = 0.5;
const CAROL: f32 = 0.25;
const SHARE: f32 = 0.125;

/// Sends this level as somebody's audio, a frame every 10 ms, until the track ends.
fn talk(frames: mpsc::Sender<Frame>, level: f32) {
    tokio::spawn(async move {
        let mut tick = tokio::time::interval(Duration::from_millis(10));
        loop {
            tick.tick().await;
            if frames.send([level; FRAME_LEN]).await.is_err() {
                return;
            }
        }
    });
}

fn command(schema: &str, kind: &str, id: i64, fields: Value) -> Value {
    let mut command = ManagedRig::command(kind, id, fields);
    command["schema"] = json!(schema);
    command
}

fn set_volumes(id: i64, volumes: &[(i64, i64)], more: bool) -> Value {
    let volumes: Vec<Value> = volumes
        .iter()
        .map(|(principal, percent)| json!({"principal_id": principal, "volume_percent": percent}))
        .collect();
    command(
        V6,
        "set_volumes",
        id,
        json!({"volumes": volumes, "more": more}),
    )
}

fn send_start(rig: &mut ManagedRig, schema: &str) {
    let mut start = rig.start_command();
    start["schema"] = json!(schema);
    rig.send(&start);
}

fn events(rig: &ManagedRig) -> Vec<Value> {
    rig.lines()
        .iter()
        .map(|line| serde_json::from_str(line).unwrap())
        .collect()
}

/// Waits for the connected state after the `nth` connecting, counting from 1.
async fn connected(rig: &ManagedRig, times: usize) {
    rig.until("connected", |rig| {
        let mut before = String::new();
        let mut seen = 0;
        for event in events(rig).iter().filter(|event| event["kind"] == "state") {
            let phase = event["phase"].as_str().unwrap();
            if phase == "connected" && before != "connected" {
                seen += 1;
            }
            before = phase.to_owned();
        }
        seen >= times
    })
    .await;
}

async fn ack(rig: &ManagedRig, id: i64) -> Value {
    let found = |rig: &ManagedRig| {
        events(rig)
            .into_iter()
            .find(|event| event["kind"] == "ack" && event["id"] == id)
    };
    rig.until(&format!("the ack of {id}"), |rig| found(rig).is_some())
        .await;
    found(rig).unwrap()
}

async fn until_played(rig: &ManagedRig, what: &str, level: f32) {
    let from = rig.played().len();
    rig.until(what, |rig| rig.played()[from..].contains(&level))
        .await;
}

fn loudest(played: &[f32]) -> f32 {
    played.iter().copied().fold(0.0, f32::max)
}

/// The order that keeps a muted person from ever being heard at the start: connected, with
/// people talking, the helper plays nothing until the list of volumes is complete, and from
/// then on everybody but them.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn nobody_is_played_until_the_owner_has_said_every_volume() {
    let mut rig = ManagedRig::start().await;
    send_start(&mut rig, V6);
    connected(&rig, 1).await;
    talk(rig.sdk.speaker("p3").1, ALICE);
    talk(rig.sdk.speaker("p4").1, CAROL);
    let long_enough = |rig: &ManagedRig, from: usize| rig.played().len() >= from + 30;
    rig.until("30 frames", |rig| long_enough(rig, 0)).await;
    assert_eq!(loudest(&rig.played()), 0.0, "before any volume");

    rig.send(&set_volumes(2, &[(3, 0)], true));
    assert_eq!(ack(&rig, 2).await["ok"], true);
    let from = rig.played().len();
    rig.until("30 frames more", |rig| long_enough(rig, from))
        .await;
    assert_eq!(loudest(&rig.played()), 0.0, "with more to come");

    rig.send(&set_volumes(3, &[], false));
    assert_eq!(ack(&rig, 3).await["ok"], true);
    until_played(&rig, "carol alone", CAROL).await;
    assert_eq!(loudest(&rig.played()), CAROL, "alice was heard");

    // Unmuted, and turned down: at once, and the other as before.
    rig.send(&set_volumes(4, &[(3, 100)], false));
    until_played(&rig, "both", ALICE + CAROL).await;
    rig.send(&set_volumes(5, &[(3, 50)], false));
    until_played(&rig, "alice at half", ALICE / 2.0 + CAROL).await;
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
}

/// Volumes written with the start, before there is a room or anybody in it, hold when the
/// person arrives, leaves and comes back, and when the helper connects again; the sound of
/// their screen share is not their voice.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_volume_said_while_starting_holds_across_returns_and_reconnects() {
    let mut rig = ManagedRig::start().await;
    send_start(&mut rig, V6);
    rig.send(&set_volumes(2, &[(3, 0), (99, 10)], false));
    assert_eq!(ack(&rig, 2).await["ok"], true);
    connected(&rig, 1).await;

    let (track, frames) = rig.sdk.speaker("p3");
    talk(frames, ALICE);
    talk(rig.sdk.speaker("p4").1, CAROL);
    until_played(&rig, "carol", CAROL).await;
    assert!(rig.sdk.emit(SdkEvent::TrackUnsubscribed { track }));
    talk(rig.sdk.speaker("p3").1, ALICE);
    let from = rig.played().len();
    rig.until("alice's second track to be mixed", |rig| {
        rig.played().len() >= from + 30
    })
    .await;
    assert_eq!(loudest(&rig.played()), CAROL, "alice was heard");

    rig.sdk.disconnect(DisconnectReason::Lost);
    connected(&rig, 2).await;
    talk(rig.sdk.speaker("p3").1, ALICE);
    talk(rig.sdk.speaker("p4").1, CAROL);
    until_played(&rig, "carol after the reconnect", CAROL).await;
    let from = rig.played().len();
    rig.until("30 frames more", |rig| rig.played().len() >= from + 30)
        .await;
    assert_eq!(loudest(&rig.played()), CAROL, "alice was heard");

    talk(rig.sdk.audio_of("p3", false).1, SHARE);
    until_played(&rig, "alice's share", CAROL + SHARE).await;
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
}

/// An owner of v5 has no volumes to say: it hears everybody from the start, and a
/// `set_volumes` in its version is a kind it does not have.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_v5_owner_hears_everybody_and_has_no_set_volumes() {
    let mut rig = ManagedRig::start().await;
    send_start(&mut rig, V5);
    connected(&rig, 1).await;
    talk(rig.sdk.speaker("p3").1, ALICE);
    until_played(&rig, "alice", ALICE).await;
    rig.send(&command(
        V5,
        "set_volumes",
        2,
        json!({"volumes": [{"principal_id": 3, "volume_percent": 0}], "more": false}),
    ));
    assert_eq!(ack(&rig, 2).await["error"], "unknown_kind");
    until_played(&rig, "alice still", ALICE).await;
    assert!(
        events(&rig)[1..].iter().all(|event| event["schema"] == V5),
        "a line of another version"
    );
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
}

/// A refused `set_volumes` changes nothing and ends nothing, and every line of the session is
/// v6's. Nothing the helper writes names a person or a volume.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_refused_set_volumes_changes_nothing_and_no_event_names_anybody() {
    let mut rig = ManagedRig::start().await;
    send_start(&mut rig, V6);
    rig.send(&set_volumes(2, &[(3, 0), (48151, 23)], false));
    connected(&rig, 1).await;
    rig.send(&set_volumes(3, &[(3, 101)], false));
    assert_eq!(ack(&rig, 3).await["error"], "invalid");
    rig.send(&set_volumes(4, &[(3, 100), (3, 0)], false));
    assert_eq!(ack(&rig, 4).await["error"], "invalid");
    talk(rig.sdk.speaker("p3").1, ALICE);
    talk(rig.sdk.speaker("p4").1, CAROL);
    until_played(&rig, "carol", CAROL).await;
    assert_eq!(loudest(&rig.played()), CAROL);
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
    assert!(events(&rig)[1..].iter().all(|event| event["schema"] == V6));
    let written = rig.events.text();
    assert!(!written.contains("48151"), "{written}");
}
