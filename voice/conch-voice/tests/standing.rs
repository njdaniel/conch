//! Which of a person's devices is theirs in voice (issue #3894): every order of
//! `docs/design/voice-control-plane.md` §4, "Moving voice to another device", in which this
//! client is one of the two. `conchd` is the stub, which keeps the current join as
//! `internal/server/voice_join.go` does, or knows none; LiveKit is the fake, so what it does
//! with two connections of one person (the one that came last stays, and the other is told
//! `DUPLICATE_IDENTITY`) is what the test says it did.
//!
//! P is the press of Join on the other device, N its connection, R the old device's
//! reconnect, and A `conchd`'s answer to it. "Sends nothing" is always checked with the key
//! held down, or a microphone that is open, in front of a tone that never stops.

#![allow(clippy::unwrap_used, clippy::expect_used)]

mod support;

use std::sync::Arc;
use std::time::{Duration, Instant};

use conch_voice::Error;
use conch_voice::sdk::{DisconnectReason, SdkEvent};
use conch_voice::session::Timings;
use conch_voice::standing::{Answer, StandingTimes, answer_of};
use conch_voice_api::{Error as ApiError, JoinStanding, Refusal};
use conch_voice_audio::FRAME_MS;
use conch_voice_control::LineCommand::{Deafen, Down, Mute, Quit, Up};
use conch_voice_control::{DEFAULT_OPEN_HANG_MS, TalkMode};
use serde_json::{Value, json};
use tokio::sync::Notify;

use support::fake::Call;
use support::managed::{ManagedRig, ManagedSetup};
use support::script::Switch;
use support::stub::{Reply, Stub};
use support::{Ended, Rig, Setup, quick, several_frames};

/// The join of the other device. Obviously not one a client made.
const ELSEWHERE: &str = "FAKE-join-of-the-other-device";
/// The browser's words (`movedAway` in `web/src/voice/disconnect.ts`), as an error is
/// written here.
const MOVED_AWAY: &str = "you joined voice on another device";

/// How long an open microphone must hear nothing before sound opens it again, in frames.
const HANG: u64 = (DEFAULT_OPEN_HANG_MS / FRAME_MS) as u64;

/// A client whose waits for `conchd`'s word are `wait` and `again` milliseconds.
fn waiting(wait: u64, again: u64) -> Setup {
    Setup {
        timings: Timings {
            standing: StandingTimes {
                wait: Duration::from_millis(wait),
                again: Duration::from_millis(again),
            },
            ..quick()
        },
        ..Setup::default()
    }
}

/// A client in voice, in front of a `conchd` that knows joins: this one is the current one.
async fn in_voice(setup: Setup) -> Rig {
    let conchd = Stub::start().await;
    conchd.knows_joins();
    let rig = Rig::start_with(conchd, setup, |_| {}).await;
    rig.ready().await;
    rig
}

/// Waits until `conchd` has been asked this many times whether the join is current.
async fn asked(rig: &Rig, times: usize) {
    rig.until("the question", |rig| rig.conchd.questions().len() >= times)
        .await;
}

/// Checks that the client has stopped for good, saying that the person is in voice on
/// another device, and has closed its room and asked for no session after `sessions`.
fn stopped_for_good(result: Result<(), Error>, ended: &Ended, sessions: usize) {
    let error = result.unwrap_err();
    assert!(
        matches!(error, Error::Stopped { exit_code: 1, .. }),
        "{error:?}"
    );
    assert_eq!(error.to_string(), MOVED_AWAY);
    assert_eq!(ended.conchd.session_requests(), sessions);
    let states: Vec<Value> = ended.out.events();
    let last = states
        .iter()
        .rfind(|event| event["event"] == "connection")
        .unwrap();
    assert_eq!(last["state"], "stopped");
    assert_eq!(last["reason"], MOVED_AWAY);
}

// ------------------------------------------------------------------ naming the press

/// One press of Join has one name, on every request of the run; only the first is the
/// press itself.
#[tokio::test]
async fn a_join_has_one_name_and_every_request_after_the_first_session_is_a_rejoin() {
    let rig = in_voice(Setup::default()).await;
    for (times, reason) in [
        (2, DisconnectReason::RoomDeleted),
        (3, DisconnectReason::Lost),
        (4, DisconnectReason::ServerShutdown),
    ] {
        rig.sdk.disconnect(reason);
        rig.connected(times).await;
    }
    let joins = rig.conchd.joins();
    let name = joins[0].0.clone();
    assert_eq!(name.len(), 32);
    assert!(name.bytes().all(|b| b.is_ascii_hexdigit()), "{name}");
    assert_eq!(
        joins,
        [
            (name.clone(), false),
            (name.clone(), true),
            (name.clone(), true),
            (name.clone(), true)
        ]
    );
    assert_eq!(
        rig.conchd.questions(),
        [name.clone(), name.clone(), name],
        "once for each connection no press made"
    );
}

/// "The person presses Join on the old device again": a run is a press, and the next run is
/// another one.
#[tokio::test]
async fn another_run_is_another_join_and_takes_voice_back() {
    let conchd = Stub::start().await;
    conchd.knows_joins();
    let first = Rig::start_with(conchd, Setup::default(), |_| {}).await;
    first.ready().await;
    let old = first.conchd.joins()[0].0.clone();
    first.line(Quit);
    let (result, ended) = first.ended().await;
    result.unwrap();

    ended.conchd.joined_elsewhere(Some(ELSEWHERE));
    let again = Rig::start_with(ended.conchd, Setup::default(), |_| {}).await;
    again.ready().await;
    let joins = again.conchd.joins();
    assert_ne!(joins[1].0, old);
    assert!(!joins[1].1, "a press, which conchd never refuses");
    // And it is the current one now.
    again.sdk.reconnect_in_full();
    again.connected(2).await;
}

/// A press that `conchd` has not answered with a session is asked again as the press: as a
/// rejoin it would be refused in favour of the device the person is leaving.
#[tokio::test]
async fn a_press_without_a_session_is_asked_again_as_the_same_press() {
    let conchd = Stub::start().await;
    conchd.knows_joins();
    conchd.joined_elsewhere(Some(ELSEWHERE));
    conchd.next_session(Reply::error(503, "voice_unavailable"));
    conchd.next_session(Reply::Empty(502));
    let rig = Rig::start_with(conchd, Setup::default(), |_| {}).await;
    rig.ready().await;
    let joins = rig.conchd.joins();
    assert_eq!(
        joins.iter().map(|(_, rejoin)| *rejoin).collect::<Vec<_>>(),
        [false, false, false]
    );
    assert!(joins.iter().all(|(name, _)| *name == joins[0].0));
    assert!(rig.conchd.questions().is_empty(), "a press asks nothing");
}

/// P R N A, seen from the new device: its join fails 40 to 100 ms after the old device's
/// reconnect. It had its session, so it asks as a rejoin, and it is still the current one.
#[tokio::test]
async fn a_new_device_whose_join_failed_comes_in_as_a_rejoin() {
    let conchd = Stub::start().await;
    conchd.knows_joins();
    let rig = Rig::start_with(conchd, Setup::default(), |sdk| {
        sdk.fail_next_connect("the SDK's own words");
    })
    .await;
    rig.ready().await;
    let joins = rig.conchd.joins();
    assert_eq!((joins[0].1, joins[1].1), (false, true));
    assert_eq!(rig.conchd.questions().len(), 1);
}

// ------------------------------------------------------- this is the device left behind

/// P N R A, and P with an N that never comes: this client was offline while the person
/// joined elsewhere, and its SDK reconnects in full. LiveKit takes the connection; `conchd`
/// says no. Nothing of the microphone is sent between, in either talk mode.
#[tokio::test]
async fn a_device_left_behind_sends_nothing_after_its_reconnect_and_stops() {
    for open in [false, true] {
        let (mic, loud) = Switch::make();
        let conchd = Stub::start().await;
        conchd.knows_joins();
        let setup = Setup {
            talk_mode: if open {
                TalkMode::Open
            } else {
                TalkMode::PushToTalk
            },
            microphone: Some(mic),
            ..Setup::default()
        };
        let rig = Rig::start_with(conchd, setup, |_| {}).await;
        rig.ready().await;
        // Silence and then sound, which opens an open microphone, and the key pressed anew.
        let speak = || async {
            rig.line(Up);
            loud.set(false);
            loud.frames_pass(HANG + 20).await;
            loud.set(true);
            rig.line(Down);
        };
        speak().await;
        rig.frames_beyond(2).await;

        rig.conchd.joined_elsewhere(Some(ELSEWHERE));
        let answer = Arc::new(Notify::new());
        rig.conchd.next_standing(Reply::Held(
            Arc::clone(&answer),
            Box::new(Reply::error(409, "voice_session_replaced")),
        ));
        let stops = rig.stopped();
        rig.sdk.emit(SdkEvent::Reconnecting);
        rig.stopped_beyond(stops).await;
        let sent = rig.sdk.frames();
        rig.sdk.emit(SdkEvent::Restarted);
        rig.sdk.republish();
        rig.sdk.emit(SdkEvent::Reconnected);
        asked(&rig, 1).await;
        // All that would open the gate on any other connection.
        speak().await;
        several_frames().await;
        assert_eq!(rig.sdk.frames(), sent, "sent before conchd's word");
        assert_eq!(
            rig.connection_states(),
            ["connecting", "connected", "reconnecting"],
            "not connected until then"
        );
        assert!(!rig.sdk.is_enabled(), "the republished track");

        answer.notify_one();
        let (result, ended) = rig.ended().await;
        stopped_for_good(result, &ended, 1);
        assert_eq!(ended.sdk.frames(), sent);
        assert_eq!(ended.sdk.closed(), 1, "the room is left");
    }
}

/// R A P N, an ordinary move: LiveKit puts this client out, and `conchd` says that the other
/// device is the one. The question comes before the stop, and no session is asked for.
#[tokio::test]
async fn a_device_put_out_by_the_one_the_person_moved_to_stops() {
    let rig = in_voice(Setup::default()).await;
    rig.line(Down);
    rig.frames_beyond(2).await;
    rig.conchd.joined_elsewhere(Some(ELSEWHERE));
    rig.sdk.disconnect(DisconnectReason::DuplicateIdentity);
    let (result, ended) = rig.ended().await;
    stopped_for_good(result, &ended, 1);
    assert_eq!(ended.conchd.questions().len(), 1);
    assert_eq!(ended.sdk.count(Call::Connect), 1);
}

/// The room is renewed, or the connection is lost for good, while the person is on another
/// device: the rejoin is refused. It is the press that decides, not the order.
#[tokio::test]
async fn a_device_left_behind_gets_no_session_again() {
    for reason in [DisconnectReason::RoomDeleted, DisconnectReason::Lost] {
        let rig = in_voice(Setup::default()).await;
        rig.conchd.joined_elsewhere(Some(ELSEWHERE));
        rig.sdk.disconnect(reason);
        let (result, ended) = rig.ended().await;
        stopped_for_good(result, &ended, 2);
        assert!(ended.conchd.joins()[1].1, "a rejoin");
        assert_eq!(ended.sdk.count(Call::Connect), 1);
    }
}

/// The person presses Join elsewhere between a rejoin's session and its connection: the
/// rejoin is held like a reconnect, and stops.
#[tokio::test]
async fn a_rejoin_overtaken_by_a_press_elsewhere_sends_nothing_and_stops() {
    let rig = in_voice(Setup::default()).await;
    let publish = rig.sdk.hold_publish();
    rig.sdk.disconnect(DisconnectReason::RoomDeleted);
    rig.until("the second publish", |rig| {
        rig.sdk.count(Call::Publish) == 2
    })
    .await;
    rig.conchd.joined_elsewhere(Some(ELSEWHERE));
    let sent = rig.sdk.frames();
    rig.line(Down);
    publish.notify_one();
    let (result, ended) = rig.ended().await;
    stopped_for_good(result, &ended, 2);
    assert_eq!(ended.sdk.frames(), sent);
    let connected = ended
        .out
        .events()
        .iter()
        .filter(|event| event["state"] == "connected")
        .count();
    assert_eq!(connected, 1, "the second connection never counted as one");
}

// ------------------------------------------------------------- this is the newer device

/// P N R A, seen from the newer device: the old one's reconnect put it out. It asks, hears
/// that it is the current one, and comes back; the key has to be pressed again.
#[tokio::test]
async fn the_device_the_person_moved_to_comes_back_when_an_old_one_puts_it_out() {
    let rig = in_voice(Setup::default()).await;
    rig.line(Down);
    rig.frames_beyond(2).await;
    rig.sdk.disconnect(DisconnectReason::DuplicateIdentity);
    rig.connected(2).await;
    let sent = rig.sdk.frames();
    several_frames().await;
    assert_eq!(
        rig.sdk.frames(),
        sent,
        "a key held since before opens nothing"
    );
    rig.line(Up);
    rig.line(Down);
    rig.frames_beyond(sent).await;
    assert!(rig.conchd.joins()[1].1, "a rejoin");
    // One question for the place, and one for the connection made after it.
    assert_eq!(rig.conchd.questions().len(), 2);
}

/// Only a plain yes brings a displaced client back. Two that came back without one would put
/// each other out in turn.
#[tokio::test]
async fn a_device_put_out_stops_on_any_answer_but_yes() {
    let html = Reply::Json(404, "no such page".to_owned());
    let cases: [(&str, Option<Reply>); 7] = [
        ("conchd has restarted", None),
        ("older: 405", Some(Reply::Empty(405))),
        ("older: 404", Some(html)),
        ("in trouble", Some(Reply::Empty(502))),
        (
            "too many questions",
            Some(Reply::error(429, "rate_limited")),
        ),
        ("no answer", Some(Reply::Stall)),
        ("another success", Some(Reply::Json(200, "{}".to_owned()))),
    ];
    for (name, reply) in cases {
        let rig = in_voice(waiting(100, 50)).await;
        match reply {
            None => rig.conchd.restarts(),
            Some(reply) => rig.conchd.next_standing(reply),
        }
        rig.sdk.disconnect(DisconnectReason::DuplicateIdentity);
        let (result, ended) = rig.ended().await;
        println!("{name}");
        stopped_for_good(result, &ended, 1);
        assert_eq!(ended.conchd.questions().len(), 1, "{name}: asked once");
    }
}

// ------------------------------------------------------- answers that stop nobody

/// After a connection made anew: `conchd` says yes, can't tell (it has restarted; an older
/// client joined last and named no join), or is older than the question. The microphone goes
/// on, a round trip later, and is asked about once.
#[tokio::test]
async fn a_yes_and_a_dont_know_let_the_microphone_go_on() {
    type Arrange = fn(&Stub);
    let cases: [(&str, Arrange); 4] = [
        ("current", |_| {}),
        ("conchd has restarted", Stub::restarts),
        ("an older client joined last", |conchd| {
            conchd.joined_elsewhere(None);
        }),
        ("a refusal about something else", |conchd| {
            conchd.next_standing(Reply::error(403, "forbidden"));
        }),
    ];
    for (name, arrange) in cases {
        let rig = in_voice(Setup::default()).await;
        arrange(&rig.conchd);
        rig.sdk.reconnect_in_full();
        rig.connected(2).await;
        let sent = rig.sdk.frames();
        rig.line(Down);
        rig.frames_beyond(sent).await;
        assert_eq!(rig.conchd.questions().len(), 1, "{name}");
        assert_eq!(rig.conchd.session_requests(), 1, "{name}");
    }
}

/// A `conchd` from before the joins reads no body and knows no question: everything is as it
/// was, and put out by LiveKit the client stops.
#[tokio::test]
async fn nothing_changes_with_a_conchd_that_knows_no_join() {
    let rig = Rig::start().await;
    rig.ready().await;
    rig.sdk.reconnect_in_full();
    rig.connected(2).await;
    rig.sdk.disconnect(DisconnectReason::RoomDeleted);
    rig.connected(3).await;
    let sent = rig.sdk.frames();
    rig.line(Down);
    rig.frames_beyond(sent).await;
    rig.line(Up);
    rig.sdk.disconnect(DisconnectReason::DuplicateIdentity);
    let (result, ended) = rig.ended().await;
    stopped_for_good(result, &ended, 2);
}

/// The microphone goes on as the person had it, and no answer opens anything: a mute, a
/// deafen and a moderator's mute stay, and a key held all along must be pressed again.
#[tokio::test]
async fn the_microphone_goes_on_as_the_person_had_it() {
    type Arrange = fn(&Rig);
    let cases: [(&str, Arrange, Value); 4] = [
        ("the key is held", |_| {}, json!([])),
        ("muted", |rig| rig.line(Mute), json!(["muted"])),
        ("deafened", |rig| rig.line(Deafen), json!(["deafened"])),
        (
            "muted by a moderator",
            |rig| rig.sdk.permit(false, true),
            json!(["no_publish_grant"]),
        ),
    ];
    for (name, arrange, blocked) in cases {
        let rig = in_voice(Setup::default()).await;
        rig.line(Down);
        rig.frames_beyond(2).await;
        arrange(&rig);
        rig.sdk.reconnect_in_full();
        rig.connected(2).await;
        rig.until(name, |rig| rig.own()["blocked"] == blocked).await;
        let sent = rig.sdk.frames();
        several_frames().await;
        assert_eq!(rig.sdk.frames(), sent, "{name}");
        assert_eq!(rig.own()["transmitting"], false, "{name}");
        rig.line(Up);
        rig.line(Down);
        several_frames().await;
        assert_eq!(rig.sdk.frames() > sent, blocked == json!([]), "{name}");
    }
}

/// No answer: the microphone is held for the wait, then goes on, and `conchd` is asked until
/// it answers. A late no stops the client.
#[tokio::test]
async fn without_an_answer_the_microphone_waits_then_goes_on_and_a_late_no_stops_it() {
    let rig = in_voice(waiting(150, 60)).await;
    rig.conchd.joined_elsewhere(Some(ELSEWHERE));
    let held = Arc::new(Notify::new());
    rig.conchd.next_standing(Reply::Stall);
    rig.conchd.next_standing(Reply::Empty(503));
    rig.conchd
        .next_standing(Reply::Held(Arc::clone(&held), Box::new(Reply::Empty(502))));
    let began = Instant::now();
    rig.sdk.reconnect_in_full();
    rig.connected(2).await;
    assert!(began.elapsed() >= Duration::from_millis(150));
    let sent = rig.sdk.frames();
    rig.line(Down);
    rig.frames_beyond(sent).await;
    asked(&rig, 3).await;
    held.notify_one();
    let (result, ended) = rig.ended().await;
    stopped_for_good(result, &ended, 1);
    assert_eq!(ended.conchd.questions().len(), 4);
    assert_eq!(ended.conchd.reported(), ["started", "stopped"]);
}

/// The design's own waits, which are the browser's.
#[test]
fn the_waits_are_the_browsers() {
    let times = Timings::default().standing;
    assert_eq!(times.wait, Duration::from_secs(3));
    assert_eq!(times.again, Duration::from_secs(2));
}

/// A resume keeps the old connection, and puts nobody out: nothing is asked and nothing
/// waits.
#[tokio::test]
async fn a_resume_asks_nothing() {
    let rig = in_voice(Setup::default()).await;
    rig.sdk.emit(SdkEvent::Reconnecting);
    rig.sdk.emit(SdkEvent::Reconnected);
    rig.connected(2).await;
    assert!(rig.conchd.questions().is_empty());
}

/// The answer comes while the SDK still reconnects, or the connection is lost again while
/// `conchd` is asked: the client is connected only once both are over.
#[tokio::test]
async fn the_answer_and_the_reconnect_are_both_waited_for() {
    // The answer first.
    let rig = in_voice(Setup::default()).await;
    rig.sdk.emit(SdkEvent::Reconnecting);
    rig.sdk.emit(SdkEvent::Restarted);
    asked(&rig, 1).await;
    several_frames().await;
    assert_eq!(rig.connection_states().last().unwrap(), "reconnecting");
    rig.sdk.republish();
    rig.sdk.emit(SdkEvent::Reconnected);
    rig.connected(2).await;

    // Interrupted again while it is asked.
    let held = Arc::new(Notify::new());
    rig.conchd
        .next_standing(Reply::Held(Arc::clone(&held), Box::new(Reply::Empty(204))));
    rig.sdk.reconnect_in_full();
    asked(&rig, 2).await;
    rig.sdk.emit(SdkEvent::Reconnecting);
    held.notify_one();
    several_frames().await;
    assert_eq!(rig.connection_states().last().unwrap(), "reconnecting");
    let sent = rig.sdk.frames();
    rig.line(Down);
    several_frames().await;
    assert_eq!(rig.sdk.frames(), sent);
    rig.line(Up);
    rig.sdk.emit(SdkEvent::Reconnected);
    rig.connected(3).await;

    // LiveKit took two connections, one after the other: the second is asked about too.
    rig.sdk.emit(SdkEvent::Reconnecting);
    rig.sdk.emit(SdkEvent::Restarted);
    asked(&rig, 3).await;
    rig.conchd.joined_elsewhere(Some(ELSEWHERE));
    rig.sdk.emit(SdkEvent::Restarted);
    rig.sdk.republish();
    rig.sdk.emit(SdkEvent::Reconnected);
    let (result, ended) = rig.ended().await;
    stopped_for_good(result, &ended, 1);
}

/// The SDK starts over again while `conchd` is asked about the connection before, and the
/// person presses Join elsewhere in between: the yes to the first question is no answer to
/// the second.
#[tokio::test]
async fn an_answer_about_an_earlier_connection_is_none_about_the_next() {
    let rig = in_voice(Setup::default()).await;
    let held = Arc::new(Notify::new());
    rig.conchd
        .next_standing(Reply::Held(Arc::clone(&held), Box::new(Reply::Empty(204))));
    rig.sdk.reconnect_in_full();
    asked(&rig, 1).await;
    rig.conchd.joined_elsewhere(Some(ELSEWHERE));
    rig.sdk.reconnect_in_full();
    held.notify_one();
    let (result, ended) = rig.ended().await;
    stopped_for_good(result, &ended, 1);
    assert_eq!(ended.conchd.questions().len(), 2);
    let connected = ended.out.events();
    let connected = connected
        .iter()
        .filter(|event| event["state"] == "connected");
    assert_eq!(connected.count(), 1, "never connected again");
}

/// Leaving waits for no answer, whichever question is open.
#[tokio::test]
async fn leaving_waits_for_no_answer() {
    for displaced in [false, true] {
        let rig = in_voice(Setup::default()).await;
        rig.conchd.next_standing(Reply::Stall);
        if displaced {
            rig.sdk.disconnect(DisconnectReason::DuplicateIdentity);
        } else {
            rig.sdk.reconnect_in_full();
        }
        asked(&rig, 1).await;
        let asked_to = Instant::now();
        rig.line(Quit);
        let (result, _) = rig.ended().await;
        result.unwrap();
        // Less than the 3 s one question is given.
        assert!(asked_to.elapsed() < Duration::from_secs(2));
    }
}

// --------------------------------------------------------------- the answers, one by one

#[test]
fn what_each_answer_says_of_the_join() {
    let refused = |status| {
        Err(ApiError::Refused(Refusal {
            status,
            code: "some_code".to_owned(),
            message: "the server's words".to_owned(),
        }))
    };
    let table = [
        (Ok(JoinStanding::Current), Answer::Current),
        (Ok(JoinStanding::Replaced), Answer::Replaced),
        (Ok(JoinStanding::Unknown), Answer::Unknown),
        (refused(400), Answer::Unknown),
        // A 409 with another code is no word that the person is elsewhere.
        (refused(409), Answer::Unknown),
        (refused(429), Answer::None),
        (refused(500), Answer::None),
        (
            Err(ApiError::UnexpectedResponse { status: 503 }),
            Answer::None,
        ),
        (
            Err(ApiError::UnexpectedResponse { status: 200 }),
            Answer::Unknown,
        ),
        (Err(ApiError::Timeout), Answer::None),
        (
            Err(ApiError::Connect {
                detail: "refused".to_owned(),
            }),
            Answer::None,
        ),
    ];
    for (asked, want) in table {
        assert_eq!(answer_of(&asked), want, "{asked:?}");
    }
}

// --------------------------------------------------------------- the name is kept inside

/// The join's name reaches `conchd` and nothing else: not the output, not an error that
/// quotes the request, and not the owner of a managed helper, whose states stay what an
/// older owner knows.
#[tokio::test]
async fn the_joins_name_is_in_nothing_that_is_written() {
    // `join --json`, against a conchd, or a proxy, that quotes what it was asked.
    let rig = in_voice(Setup::default()).await;
    let name = rig.conchd.joins()[0].0.clone();
    let quoting = |status| {
        Reply::Json(
            status,
            json!({"code": "odd", "message": format!("you sent {name}")}).to_string(),
        )
    };
    rig.conchd.next_standing(quoting(500));
    rig.conchd.next_session(quoting(500));
    rig.sdk.reconnect_in_full();
    asked(&rig, 1).await;
    rig.sdk.disconnect(DisconnectReason::Lost);
    rig.connected(2).await;
    assert!(rig.out.text().contains("you sent [redacted]"));
    assert_eq!(
        rig.scrubber.scrub(&format!("GET …?join={name}")),
        "GET …?join=[redacted]"
    );
    rig.conchd.joined_elsewhere(Some(ELSEWHERE));
    rig.sdk.reconnect_in_full();
    let (result, ended) = rig.ended().await;
    let error = result.unwrap_err();
    let shown = format!("{error} {error:?} {}", ended.out.text());
    for secret in [name.as_str(), ELSEWHERE] {
        assert!(!shown.contains(secret), "{shown}");
    }
}

/// The same for a managed helper: its owner is told `reconnecting` while `conchd` is asked,
/// and then that the same account joined elsewhere, in words the protocol always had.
#[tokio::test]
async fn a_managed_owner_is_told_in_the_protocols_old_words() {
    let conchd = Stub::start().await;
    conchd.knows_joins();
    let mut rig = ManagedRig::start_with(conchd, ManagedSetup::default(), |_| {}).await;
    rig.send_start();
    rig.ready().await;
    let name = rig.conchd.joins()[0].0.clone();

    // Put out by an old device, and back.
    let held = Arc::new(Notify::new());
    rig.conchd
        .next_standing(Reply::Held(Arc::clone(&held), Box::new(Reply::Empty(204))));
    rig.sdk.disconnect(DisconnectReason::DuplicateIdentity);
    rig.until_phase("reconnecting").await;
    let state = serde_json::to_value(rig.state().unwrap()).unwrap();
    assert!(state.get("reason").is_none(), "{state}");
    held.notify_one();
    rig.ready().await;

    // Moved away from.
    rig.conchd.joined_elsewhere(Some(ELSEWHERE));
    rig.sdk.reconnect_in_full();
    assert_eq!(rig.exit_code().await, 1);
    let last = serde_json::to_value(rig.state().unwrap()).unwrap();
    assert_eq!(
        (&last["phase"], &last["reason"]),
        (&json!("failed"), &json!("duplicate_identity"))
    );
    let written = rig.events.text();
    for secret in [name.as_str(), ELSEWHERE, "join_id"] {
        assert!(!written.contains(secret), "{written}");
    }
}
