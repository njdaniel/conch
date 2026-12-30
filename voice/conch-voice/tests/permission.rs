//! The permission to publish the microphone, taken away and given back by the server while
//! the client stays connected (issue #3391). The SDK is a fake that closes the track at the
//! server, as the real one's server does, and says only that the permission changed; the
//! microphone is a tone that never stops, so a frame that does not arrive was stopped by
//! the client.

#![allow(clippy::unwrap_used, clippy::expect_used)]

mod support;

use conch_voice::sdk::{DisconnectReason, SdkEvent};
use conch_voice_control::LineCommand::{Down, Quit, Up};
use conch_voice_control::TalkMode;
use serde_json::json;

use support::fake::Call;
use support::managed::{ManagedRig, ManagedSetup};
use support::script::Switch;
use support::stub::Stub;
use support::{Rig, Setup, several_frames};

/// Checks what the user was shown and what was done to the SDK, from start to end: no state
/// says "transmitting" beside a reason, and no frame was handed over but between an unmute
/// and the mute, the publish or the unpublish that follows it.
fn assert_honest(rig: &Rig) {
    for own in rig.events_named("self") {
        assert!(
            own["transmitting"] == false || own["blocked"] == json!([]),
            "transmitting while blocked: {own}"
        );
    }
    let mut unmuted = false;
    let calls = rig.sdk.calls();
    for (at, call) in calls.iter().enumerate() {
        match call {
            Call::Unmute => unmuted = true,
            Call::Mute | Call::Publish | Call::Unpublish | Call::Close => unmuted = false,
            Call::Frame => assert!(unmuted, "a frame at call {at} outside a press: {calls:?}"),
            _ => {}
        }
    }
    assert_eq!(rig.sdk.frames_while_muted(), 0);
}

/// Waits until the user's own state says only that this session may not transmit.
async fn listening_only(rig: &Rig) {
    rig.until("listening only", |rig| {
        let own = rig.own();
        own["blocked"] == json!(["no_publish_grant"]) && own["transmitting"] == false
    })
    .await;
}

/// Waits until the client has no microphone track left among its publications.
async fn unpublished(rig: &Rig) {
    rig.until("the old track unpublished", |rig| !rig.sdk.mic_held())
        .await;
}

/// A rig in the middle of a transmission.
async fn talking() -> Rig {
    let rig = Rig::start().await;
    rig.ready().await;
    rig.line(Down);
    rig.frames_beyond(3).await;
    rig
}

/// Lets go of the key and presses it again: that transmits, on a track the server has.
async fn a_fresh_press_transmits(rig: &Rig) {
    let sent = rig.sdk.frames();
    rig.line(Up);
    rig.line(Down);
    rig.frames_beyond(sent + 3).await;
    rig.talking().await;
    assert!(rig.sdk.mic_is_live(), "sent on a track the server closed");
    assert!(!rig.sdk.is_muted() && rig.sdk.is_enabled());
    rig.line(Up);
    rig.not_talking().await;
}

/// The permission is lost during a transmission, with the share's or without: the gate shuts
/// and the state says why in the same step, and no frame follows. The connection stays.
#[tokio::test]
async fn losing_the_permission_during_a_transmission_shuts_the_gate_and_nothing_follows() {
    for share_audio in [true, false] {
        let rig = talking().await;
        rig.sdk.permit(false, share_audio);
        listening_only(&rig).await;
        assert!(rig.sdk.is_muted() && !rig.sdk.is_enabled());
        // The status says not transmitting before the gate's word (#293): count after it.
        rig.reported(2).await;
        assert_eq!(rig.conchd.reported(), ["started", "stopped"]);
        let sent = rig.sdk.frames();
        several_frames().await;
        assert_eq!(rig.sdk.frames(), sent, "the key is still held");
        assert_eq!(
            rig.sdk.mic_buffered(),
            0,
            "what the source held is discarded"
        );

        // The server closed the track, and the SDK would keep it: the client lets go of it.
        unpublished(&rig).await;
        rig.until("the audio source let go of", |rig| {
            rig.sdk.feeds_held() == 0
        })
        .await;

        // A press is refused and says why, and the client is connected all along.
        rig.line(Up);
        rig.line(Down);
        rig.until("the press to be refused", |rig| {
            !rig.events_named("press_ignored").is_empty()
        })
        .await;
        assert_eq!(
            rig.events_named("press_ignored")[0]["reason"],
            "no_publish_grant"
        );
        several_frames().await;
        assert_eq!(rig.sdk.frames(), sent);
        assert_eq!(rig.connection_states().last().unwrap(), "connected");
        assert_eq!(rig.sdk.count(Call::Connect), 1);
        assert_honest(&rig);
    }
}

/// A managed helper's owner is told the same: not transmitting, and `no_publish_grant`.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_managed_owner_is_told_that_the_permission_is_gone() {
    let mut rig =
        ManagedRig::start_with(Stub::start().await, ManagedSetup::default(), |_| {}).await;
    rig.send_start();
    rig.ready().await;
    rig.press_talk();
    rig.transmitting().await;
    rig.sdk.permit(false, true);
    rig.until("listening only", |rig| {
        rig.state().is_some_and(|state| {
            let state = serde_json::to_value(&state).unwrap();
            state["blocked"] == json!(["no_publish_grant"])
                && state["transmitting"] == false
                && state["phase"] == "connected"
        })
    })
    .await;
    assert!(rig.sdk.is_muted());
}

/// A share or a camera that comes or goes changes the permission too, and leaves whoever is
/// speaking alone: nothing is done to the microphone's track and no state is written.
#[tokio::test]
async fn a_change_of_the_share_or_the_camera_does_not_interrupt_a_transmission() {
    let rig = talking().await;
    let (calls, states) = (rig.sdk.control_calls(), rig.events_named("self").len());
    // The share given, the camera given or taken (the same two answers again), the share
    // taken.
    for share_audio in [true, true, true, false, false] {
        rig.sdk.permit(true, share_audio);
        rig.frames_beyond(rig.sdk.frames() + 3).await;
    }
    assert_eq!(rig.sdk.control_calls(), calls);
    assert_eq!(rig.events_named("self").len(), states);
    assert_eq!(rig.own()["transmitting"], true);
    assert_eq!(rig.conchd.reported(), ["started"]);
    assert_honest(&rig);
}

/// The permission is lost and comes back with the key held throughout: nothing is sent until
/// a fresh press, which goes out on a new track. The same when both changes are waiting
/// before the client has read either: the gate still shuts.
#[tokio::test]
async fn with_the_key_held_a_permission_that_returns_needs_a_fresh_press() {
    for at_once in [false, true] {
        let rig = talking().await;
        rig.sdk.permit(false, false);
        if !at_once {
            listening_only(&rig).await;
        }
        rig.sdk.permit(true, false);
        rig.until("the gate to have shut", |rig| rig.stopped() == 1)
            .await;
        rig.ready().await;
        let sent = rig.sdk.frames();
        several_frames().await;
        assert_eq!(rig.sdk.frames(), sent, "at once {at_once}: the key is held");
        assert!(rig.sdk.is_muted() && !rig.sdk.is_enabled());
        assert!(rig.sdk.mic_is_live());
        assert_eq!(rig.mic_opened(), 1, "the microphone stayed open");

        a_fresh_press_transmits(&rig).await;
        rig.reported(4).await;
        assert_eq!(
            rig.conchd.reported(),
            ["started", "stopped", "started", "stopped"]
        );
        assert_eq!(rig.sdk.count(Call::Publish), 2);
        assert_eq!(rig.sdk.count(Call::Unpublish), 1);
        assert_honest(&rig);
    }
}

/// In open mode a block that clears needs quiet and a fresh onset, as every reason does.
#[tokio::test]
async fn in_open_mode_a_permission_that_returns_needs_quiet_and_a_fresh_onset() {
    let (microphone, loud) = Switch::make();
    let setup = Setup {
        talk_mode: TalkMode::Open,
        microphone: Some(microphone),
        ..Setup::default()
    };
    let rig = Rig::start_with(Stub::start().await, setup, |_| {}).await;
    rig.ready().await;
    // A whole hang (800 ms, eighty frames) and more.
    let longer_than_the_hang = || loud.frames_pass(100);
    longer_than_the_hang().await;
    loud.set(true);
    rig.talking().await;
    rig.frames_beyond(3).await;

    rig.sdk.permit(false, true);
    listening_only(&rig).await;
    rig.stopped_beyond(0).await;
    let sent = rig.sdk.frames();
    rig.sdk.permit(true, true);
    rig.ready().await;
    longer_than_the_hang().await;
    assert_eq!(rig.sdk.frames(), sent, "allowed again during the sound");

    loud.set(false);
    longer_than_the_hang().await;
    loud.set(true);
    rig.frames_beyond(sent + 3).await;
    assert!(rig.sdk.mic_is_live());
    assert_honest(&rig);
}

/// Joined listen-only and then allowed: the block stands until a track is published and
/// muted, and the microphone is opened then and not before.
#[tokio::test]
async fn joined_listen_only_and_then_allowed_nothing_opens_before_a_track_is_published() {
    let conchd = Stub::start().await;
    conchd.can_publish(false);
    let rig = Rig::start_with(conchd, Setup::default(), |_| {}).await;
    rig.connected(1).await;
    // A change that gives only a share leaves the microphone as it was.
    rig.sdk.permit(false, true);
    several_frames().await;
    assert_eq!(rig.sdk.control_calls(), [Call::Connect]);

    let published = rig.sdk.hold_publish();
    rig.sdk.permit(true, true);
    rig.until("the publish", |rig| rig.sdk.count(Call::Publish) == 1)
        .await;
    rig.line(Down);
    rig.until("the press to be refused", |rig| {
        !rig.events_named("press_ignored").is_empty()
    })
    .await;
    assert_eq!(
        rig.events_named("press_ignored")[0]["reason"],
        "no_publish_grant"
    );
    assert_eq!(rig.mic_opened(), 0);
    published.notify_one();
    rig.ready().await;
    several_frames().await;
    assert_eq!(rig.sdk.frames(), 0, "the refused press does not open it");
    assert_eq!(
        rig.sdk.control_calls(),
        [Call::Connect, Call::Publish, Call::Mute]
    );
    assert_eq!(rig.mic_opened(), 1);

    a_fresh_press_transmits(&rig).await;
    assert_honest(&rig);
}

/// The microphone cannot be published when the permission comes back: the block stays, with
/// no trying over and over, until the permission changes again or a reconnect.
#[tokio::test]
async fn a_publish_that_fails_leaves_the_session_listening_only() {
    for by_reconnect in [false, true] {
        let conchd = Stub::start().await;
        conchd.can_publish(false);
        let rig = Rig::start_with(conchd, Setup::default(), |_| {}).await;
        rig.connected(1).await;
        rig.sdk.fail_next_publish("FAKE: refused");
        rig.sdk.permit(true, true);
        rig.until("the publish", |rig| rig.sdk.count(Call::Publish) == 1)
            .await;
        rig.line(Down);
        several_frames().await;
        assert_eq!(
            rig.own()["blocked"],
            json!(["no_publish_grant", "no_microphone"])
        );
        assert_eq!(rig.sdk.count(Call::Publish), 1, "not tried over and over");
        assert_eq!(rig.sdk.frames(), 0);

        if by_reconnect {
            assert!(rig.sdk.emit(SdkEvent::Reconnecting));
            assert!(rig.sdk.emit(SdkEvent::Reconnected));
        } else {
            rig.sdk.permit(true, false);
        }
        rig.ready().await;
        a_fresh_press_transmits(&rig).await;
        assert_honest(&rig);
    }
}

/// The permission goes while the track is being published again: what was published is dead
/// at the server, and is taken back and never sent on, also when the permission has returned
/// by then.
#[tokio::test]
async fn a_permission_lost_during_the_publish_never_ends_the_block_on_a_dead_track() {
    for returned in [false, true] {
        let rig = talking().await;
        rig.sdk.permit(false, true);
        listening_only(&rig).await;
        unpublished(&rig).await;
        let sent = rig.sdk.frames();

        let published = rig.sdk.hold_publish();
        rig.sdk.permit(true, true);
        rig.until("the second publish", |rig| {
            rig.sdk.count(Call::Publish) == 2
        })
        .await;
        rig.sdk.permit(false, true);
        if returned {
            rig.sdk.permit(true, true);
        }
        published.notify_one();
        rig.until("the dead track unpublished", |rig| {
            rig.sdk.count(Call::Unpublish) == 2
        })
        .await;
        if returned {
            rig.ready().await;
            assert_eq!(rig.sdk.count(Call::Publish), 3);
            several_frames().await;
            assert_eq!(rig.sdk.frames(), sent);
            a_fresh_press_transmits(&rig).await;
        } else {
            several_frames().await;
            listening_only(&rig).await;
            assert_eq!(rig.sdk.count(Call::Publish), 2);
            assert_eq!(rig.sdk.frames(), sent);
        }
        assert_honest(&rig);
    }
}

/// The permission goes between the publish of the join and the moment the client is
/// connected: it is read before any press is.
#[tokio::test]
async fn a_permission_lost_before_the_client_is_connected_is_not_missed() {
    let mut published = None;
    let rig = Rig::start_with(Stub::start().await, Setup::default(), |sdk| {
        published = Some(sdk.hold_publish());
    })
    .await;
    rig.until("the publish", |rig| rig.sdk.count(Call::Publish) == 1)
        .await;
    rig.sdk.permit(false, true);
    published.unwrap().notify_one();
    rig.connected(1).await;
    rig.line(Down);
    listening_only(&rig).await;
    unpublished(&rig).await;
    several_frames().await;
    assert_eq!(rig.sdk.frames(), 0);
    assert_eq!(rig.sdk.count(Call::Unmute), 0);
    assert!(
        rig.events_named("self")
            .iter()
            .all(|own| own["transmitting"] == false)
    );
    assert_honest(&rig);
}

/// The permission goes while the SDK reconnects, and the SDK publishes the old track again
/// all the same: that is muted and disabled, nothing else is done to a track until the SDK
/// is connected, and then the dead one is unpublished. If the permission is back by then the
/// microphone is published anew. The key is held throughout.
#[tokio::test]
async fn a_permission_that_changes_during_a_reconnect_is_settled_after_it() {
    for returned in [false, true] {
        let rig = talking().await;
        assert!(rig.sdk.emit(SdkEvent::Reconnecting));
        rig.reported(2).await;
        let sent = rig.sdk.frames();
        let before = rig.sdk.control_calls().len();
        rig.sdk.permit(false, true);
        rig.sdk.republish();
        if returned {
            rig.sdk.permit(true, true);
        }
        rig.until("the republished track disabled", |rig| {
            rig.sdk.count(Call::Disable) == 1
        })
        .await;
        several_frames().await;
        assert!(
            rig.sdk.control_calls()[before..]
                .iter()
                .all(|call| matches!(call, Call::Mute | Call::Disable)),
            "{:?}",
            rig.sdk.control_calls()
        );
        assert_eq!(
            rig.own()["blocked"],
            json!(["not_connected", "no_publish_grant"])
        );

        assert!(rig.sdk.emit(SdkEvent::Reconnected));
        rig.connected(2).await;
        if returned {
            rig.ready().await;
            several_frames().await;
            assert_eq!(rig.sdk.frames(), sent, "the key is still held");
            a_fresh_press_transmits(&rig).await;
        } else {
            listening_only(&rig).await;
            unpublished(&rig).await;
            several_frames().await;
            assert_eq!(rig.sdk.frames(), sent);
        }
        assert_honest(&rig);
    }
}

/// The connection is interrupted while the track is being published again: what comes of
/// that publish is not relied on, and the microphone is published once more afterwards.
#[tokio::test]
async fn a_reconnect_during_the_publish_publishes_again_after_it() {
    let rig = talking().await;
    rig.sdk.permit(false, true);
    listening_only(&rig).await;
    unpublished(&rig).await;
    let published = rig.sdk.hold_publish();
    rig.sdk.permit(true, true);
    rig.until("the second publish", |rig| {
        rig.sdk.count(Call::Publish) == 2
    })
    .await;
    assert!(rig.sdk.emit(SdkEvent::Reconnecting));
    rig.until("reconnecting", |rig| {
        rig.connection_states().last().unwrap() == "reconnecting"
    })
    .await;
    published.notify_one();
    several_frames().await;
    assert_eq!(rig.sdk.count(Call::Publish), 2);
    assert!(rig.sdk.is_muted());
    assert!(rig.sdk.emit(SdkEvent::Reconnected));
    rig.ready().await;
    assert_eq!(rig.sdk.count(Call::Publish), 3);
    a_fresh_press_transmits(&rig).await;
    assert_honest(&rig);
}

/// A full reconnect whose republish failed leaves the client with no microphone track, and
/// says nothing: it is published again before a press can open the gate.
#[tokio::test]
async fn a_republish_that_failed_is_made_good_before_a_press_can_transmit() {
    let rig = talking().await;
    assert!(rig.sdk.emit(SdkEvent::Reconnecting));
    rig.reported(2).await;
    rig.sdk.lose_microphone_in_republish();
    let published = rig.sdk.hold_publish();
    assert!(rig.sdk.emit(SdkEvent::Reconnected));
    rig.connected(2).await;
    rig.line(Up);
    rig.line(Down);
    several_frames().await;
    listening_only(&rig).await;
    published.notify_one();
    rig.ready().await;
    a_fresh_press_transmits(&rig).await;
    assert_honest(&rig);
}

/// What was taken away belongs to the connection it was taken away on: the next session's
/// grant decides anew.
#[tokio::test]
async fn the_next_session_starts_from_its_own_grant() {
    let rig = talking().await;
    rig.sdk.permit(false, true);
    listening_only(&rig).await;
    rig.sdk.disconnect(DisconnectReason::RoomDeleted);
    rig.connected(2).await;
    rig.ready().await;
    a_fresh_press_transmits(&rig).await;
    assert_honest(&rig);
}

/// Leaving while the track is being published again does not wait for it, and what it
/// publishes is taken back.
#[tokio::test]
async fn leaving_during_the_publish_takes_back_what_it_publishes() {
    let rig = talking().await;
    rig.sdk.permit(false, true);
    listening_only(&rig).await;
    unpublished(&rig).await;
    let published = rig.sdk.hold_publish();
    rig.sdk.permit(true, true);
    rig.until("the second publish", |rig| {
        rig.sdk.count(Call::Publish) == 2
    })
    .await;
    let sent = rig.sdk.frames();
    rig.line(Quit);
    let (result, ended) = rig.ended().await;
    assert!(result.is_ok());
    published.notify_one();
    support::until(
        "the track taken back",
        || format!("{:?}", ended.sdk.control_calls()),
        || !ended.sdk.mic_held(),
    )
    .await;
    assert_eq!(ended.sdk.frames(), sent);
}
