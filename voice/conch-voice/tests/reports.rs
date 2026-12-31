//! Transmit reports: each press and release told to `conchd`, one at a time and in order
//! (`docs/design/conch-voice.md` §6, "Client side"). A press opens its track at once and
//! reports `started` in parallel (issue #970); a release mutes before `stopped` is sent.
//! Audio never depends on the answer.

#![allow(clippy::unwrap_used, clippy::expect_used)]

mod support;

use std::sync::{Arc, Mutex};
use std::time::Duration;

use conch_voice::Error;
use conch_voice::session::{REPORT_WAIT, Timings};
use conch_voice_control::LineCommand::{Down, Up};
use tokio::sync::Notify;

use support::fake::Call;
use support::stub::{Reply, Stub};
use support::{Rig, Setup, quick, several_frames};

#[tokio::test]
async fn a_press_and_release_30_ms_apart_report_started_then_stopped_every_time() {
    const PRESSES: usize = 100;
    let rig = Rig::start().await;
    rig.ready().await;

    for press in 1..=PRESSES {
        rig.line(Down);
        tokio::time::sleep(Duration::from_millis(30)).await;
        rig.line(Up);
        // The next press waits for this one's `stopped` to have arrived, so that every
        // one of the hundred is a whole press of its own.
        rig.reported(press * 2).await;
    }

    let reported = rig.conchd.reported();
    assert_eq!(
        reported.len(),
        PRESSES * 2,
        "one pair per press, none twice"
    );
    for (press, pair) in reported.chunks(2).enumerate() {
        assert_eq!(pair, ["started", "stopped"], "press {press}");
    }
    assert!(rig.events_named("report").is_empty(), "none needed a retry");
    assert!(rig.sdk.frames() >= PRESSES as u64, "and each was heard");

    let request = rig
        .conchd
        .requests()
        .into_iter()
        .find(|request| request.target.ends_with("/voice/transmit"))
        .unwrap();
    assert_eq!(request.method, "POST");
    assert_eq!(request.target, "/v1/channels/ops/voice/transmit");
    assert_eq!(request.body, r#"{"state":"started"}"#);
}

#[tokio::test]
async fn presses_faster_than_the_release_tail_are_still_reported_in_pairs_and_in_order() {
    // The key goes down again while the gate is still in its release tail: the machine
    // waits for the gate to shut, so the reports of two presses cannot run together.
    let setup = Setup {
        release_tail_ms: 60,
        ..Setup::default()
    };
    let rig = Rig::start_with(Stub::start().await, setup, |_| {}).await;
    rig.ready().await;
    for _ in 0..10 {
        rig.line(Down);
        tokio::time::sleep(Duration::from_millis(20)).await;
        rig.line(Up);
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    rig.not_talking().await;
    rig.until("the last stopped", |rig| {
        rig.conchd.reported().last().map(String::as_str) == Some("stopped")
    })
    .await;
    several_frames().await;

    let reported = rig.conchd.reported();
    assert!(
        reported.len() >= 2 && reported.len() % 2 == 0,
        "{reported:?}"
    );
    for pair in reported.chunks(2) {
        assert_eq!(pair, ["started", "stopped"], "{reported:?}");
    }
}

#[tokio::test]
async fn a_conchd_that_never_answers_delays_audio_by_nothing_and_never_stops_it() {
    // No stopwatch decides this test. Both limits are far longer than the harness waits
    // for anything (`PATIENCE`), so the report cannot be answered, timed out or given up
    // on while the press is in progress, however slow the machine. Audio that waited for
    // the report (the old behaviour waited the whole `WAIT`) would then never arrive and
    // the wait for frames would fail; audio that does not wait arrives with the report
    // still unanswered, which is the property and is asserted as an ordering.
    const WAIT: Duration = Duration::from_secs(600);
    const TIMEOUT: Duration = Duration::from_secs(600);
    let conchd = Stub::start().await;
    conchd.next_transmit(Reply::Stall);
    let setup = Setup {
        report_timeout: TIMEOUT,
        timings: Timings {
            report_wait: WAIT,
            ..quick()
        },
        ..Setup::default()
    };
    let rig = Rig::start_with(conchd, setup, |_| {}).await;
    rig.ready().await;

    rig.line(Down);
    rig.frames_beyond(4).await;
    // Frames are flowing and the first report has been sent but is still unanswered.
    rig.reported(1).await;
    assert_eq!(
        rig.conchd.reported(),
        ["started"],
        "still the first attempt"
    );
    assert!(
        rig.events_named("report").is_empty(),
        "the report was retried or settled while the press was open; the setup no longer keeps it unanswered"
    );
    rig.line(Up);
    rig.not_talking().await;
    let sent = rig.sdk.frames();

    // The release shut the gate while the first report was still unanswered, and the
    // `stopped` is queued behind it.
    assert_eq!(rig.conchd.reported(), ["started"]);
    assert!(rig.events_named("report").is_empty());
    several_frames().await;
    assert_eq!(
        rig.sdk.frames(),
        sent,
        "and the release shut the gate all the same"
    );
}

#[tokio::test]
async fn a_report_that_is_never_answered_is_tried_three_times_and_given_up_on() {
    // The report is tried three times in all, given up on, and shown as such; the
    // `stopped` that was queued behind it goes out afterwards. Only the sequence is
    // asserted. The one-second timeout also bounds the single `stopped` attempt, which
    // the stub answers at once, so a slow machine cannot trip it.
    let conchd = Stub::start().await;
    for _ in 0..3 {
        conchd.next_transmit(Reply::Stall);
    }
    let setup = Setup {
        report_timeout: Duration::from_secs(1),
        timings: Timings { ..quick() },
        ..Setup::default()
    };
    let rig = Rig::start_with(conchd, setup, |_| {}).await;
    rig.ready().await;

    // The release may arrive before or after the give-up; the queued case is covered by
    // the other tests, and the sequence below holds either way.
    rig.line(Down);
    rig.frames_beyond(4).await;
    rig.line(Up);
    rig.not_talking().await;

    rig.reported(4).await;
    assert_eq!(
        rig.conchd.reported(),
        ["started", "started", "started", "stopped"]
    );
    let problems: Vec<String> = rig
        .events_named("report")
        .iter()
        .map(|event| {
            assert_eq!(event["state"], "started");
            event["problem"].as_str().unwrap().to_owned()
        })
        .collect();
    assert_eq!(problems, ["retrying", "retrying", "gave_up"]);
    let first = &rig.events_named("report")[0];
    assert_eq!(first["attempt"], 1);
    assert_eq!(first["of"], 3);
}

#[tokio::test]
async fn a_409_and_a_429_are_not_retried_and_the_status_shows_them() {
    // The 429 is the `started`'s, which the press then goes ahead without; the 409 the
    // `stopped`'s. A 409 to a `started` drops the connection instead, below.
    let conchd = Stub::start().await;
    conchd.next_transmit(Reply::error(429, "voice_report_rate_limited"));
    conchd.next_transmit(Reply::error(409, "voice_no_session"));
    let rig = Rig::start_with(conchd, Setup::default(), |_| {}).await;
    rig.ready().await;

    rig.line(Down);
    rig.frames_beyond(2).await;
    rig.line(Up);
    rig.until("both refusals to be shown", |rig| {
        rig.events_named("report").len() == 2
    })
    .await;
    several_frames().await;

    assert_eq!(
        rig.conchd.reported(),
        ["started", "stopped"],
        "each was sent once and not again"
    );
    let shown = rig.events_named("report");
    assert_eq!(shown[0]["state"], "started");
    assert_eq!(shown[0]["problem"], "rate_limited");
    assert_eq!(shown[1]["state"], "stopped");
    assert_eq!(shown[1]["problem"], "no_session");
    assert_eq!(
        rig.connection_states(),
        ["connecting", "connected"],
        "a 409 to a `stopped` leaves the connection be"
    );

    // The queue carries on: the next press is reported as usual.
    rig.line(Down);
    rig.line(Up);
    rig.reported(4).await;
    assert_eq!(
        rig.conchd.reported(),
        ["started", "stopped", "started", "stopped"]
    );
}

#[tokio::test]
async fn any_other_failure_is_retried_briefly_in_place_and_keeps_the_order() {
    let conchd = Stub::start().await;
    conchd.next_transmit(Reply::error(500, "internal"));
    let rig = Rig::start_with(conchd, Setup::default(), |_| {}).await;
    rig.ready().await;
    rig.line(Down);
    rig.line(Up);
    rig.reported(3).await;
    assert_eq!(
        rig.conchd.reported(),
        ["started", "started", "stopped"],
        "the retry goes before the report queued behind it"
    );
    let shown = rig.events_named("report");
    assert_eq!(shown.len(), 1);
    assert_eq!(shown[0]["problem"], "retrying");
}

#[tokio::test]
async fn after_giving_up_on_a_report_the_next_one_goes_out_on_a_new_connection() {
    let conchd = Stub::start().await;
    let rig = Rig::start_with(conchd, Setup::default(), |_| {}).await;
    rig.ready().await;

    // One whole press first, to see that reports share one kept-alive connection: without
    // that, "a new connection" below would prove nothing.
    rig.line(Down);
    rig.line(Up);
    rig.reported(2).await;
    let reports = rig.conchd.reports();
    let kept = reports[0].0;
    assert_eq!(reports[1].0, kept, "reports reuse their connection");

    // Now `conchd` answers 500 to all three attempts of the next `started`. A 500 leaves
    // the connection usable, and the three attempts do use it.
    for _ in 0..3 {
        rig.conchd.next_transmit(Reply::error(500, "internal"));
    }
    rig.line(Down);
    rig.until("the report to be given up on", |rig| {
        rig.events_named("report")
            .iter()
            .any(|event| event["problem"] == "gave_up")
    })
    .await;
    let reports = rig.conchd.reports();
    assert_eq!(
        reports[2..5],
        [
            (kept, "started".to_owned()),
            (kept, "started".to_owned()),
            (kept, "started".to_owned())
        ]
    );

    // Giving up dropped that connection: the client closed it...
    rig.until("the old connection to be closed", |rig| {
        rig.conchd.closed().contains(&kept)
    })
    .await;
    // ...and what follows cannot be behind anything left on it.
    rig.line(Up);
    rig.reported(6).await;
    let (new, state) = rig.conchd.reports()[5].clone();
    assert_eq!(state, "stopped");
    assert_ne!(new, kept, "a new connection for what follows");
    assert!(new > kept);
}

#[tokio::test]
async fn a_report_given_up_on_while_unanswered_leaves_no_connection_that_could_deliver_it_late() {
    let conchd = Stub::start().await;
    for _ in 0..3 {
        conchd.next_transmit(Reply::Stall);
    }
    let setup = Setup {
        report_timeout: Duration::from_millis(40),
        ..Setup::default()
    };
    let rig = Rig::start_with(conchd, setup, |_| {}).await;
    rig.ready().await;

    rig.line(Down);
    rig.line(Up);
    rig.reported(4).await;
    let reports = rig.conchd.reports();
    assert_eq!(
        rig.conchd.reported(),
        ["started", "started", "started", "stopped"]
    );
    let stalled: Vec<u64> = reports[..3].iter().map(|(conn, _)| *conn).collect();
    let after = reports[3].0;
    assert!(
        !stalled.contains(&after),
        "the next report is on a connection none of the attempts used"
    );
    // Every connection an unanswered attempt was written to has been closed by the client.
    rig.until("the stalled connections to be closed", |rig| {
        let closed = rig.conchd.closed();
        stalled.iter().all(|conn| closed.contains(conn))
    })
    .await;
}

/// What `conchd` says when it refuses a report is shown as the `detail` of the status line,
/// and is scrubbed first, like its words about a session.
#[tokio::test]
async fn what_conchd_says_about_a_failed_report_is_scrubbed_before_it_is_shown() {
    use support::stub::{FAKE_LOGIN, room_name};
    const FAKE_JWT: &str = "eyJGQUtFIjoiaGVhZGVyIn0.eyJGQUtFIjoiY2xhaW1zIn0.RkFLRS1zaWduYXR1cmU";

    let conchd = Stub::start().await;
    let message = format!(
        "no session in {} for Bearer {FAKE_LOGIN} or {FAKE_JWT}",
        room_name(1)
    );
    let refusal = serde_json::json!({"code": "voice_no_session", "message": message});
    conchd.next_transmit(Reply::Json(409, refusal.to_string()));
    let rig = Rig::start_with(conchd, Setup::default(), |_| {}).await;
    rig.ready().await;
    rig.line(Down);
    rig.until("the refusal to be shown", |rig| {
        !rig.events_named("report").is_empty()
    })
    .await;
    rig.line(Up);

    let shown = &rig.events_named("report")[0];
    assert_eq!(shown["problem"], "no_session");
    let detail = shown["detail"].as_str().unwrap();
    assert!(
        detail.contains("no session in [redacted] for <redacted> or [redacted]"),
        "{}",
        detail.replace("FAKE", "F4KE")
    );
    let written = rig.out.text();
    for secret in [room_name(1), FAKE_LOGIN.to_owned(), FAKE_JWT.to_owned()] {
        assert!(!written.contains(&secret), "a secret was written");
    }
}

/// What was true of the track at the moment `conchd` received each report.
#[derive(Debug, Clone, PartialEq, Eq)]
struct Heard {
    state: String,
    unmutes: usize,
    muted: bool,
}

/// Has the stub note, for each report it receives, what the fake SDK had been told by then.
fn note_what_conchd_heard(rig: &Rig) -> Arc<Mutex<Vec<Heard>>> {
    let heard = Arc::new(Mutex::new(Vec::new()));
    let (sdk, notes) = (rig.sdk.clone(), Arc::clone(&heard));
    rig.conchd.on_report(move |state| {
        notes.lock().unwrap().push(Heard {
            state: state.to_owned(),
            unmutes: sdk.count(Call::Unmute),
            muted: sdk.is_muted(),
        });
    });
    heard
}

#[tokio::test]
async fn a_press_unmutes_and_sends_audio_while_its_started_report_is_unanswered() {
    let conchd = Stub::start().await;
    let answer = Arc::new(Notify::new());
    conchd.next_transmit(Reply::Held(
        Arc::clone(&answer),
        Box::new(Reply::Empty(204)),
    ));
    let rig = Rig::start_with(conchd, Setup::default(), |_| {}).await;
    rig.ready().await;

    let pressed = tokio::time::Instant::now();
    rig.line(Down);
    // `conchd` is holding its answer, and the track is open and carrying audio all the same.
    rig.frames_beyond(2).await;
    assert!(
        pressed.elapsed() < Duration::from_millis(500),
        "audio waited for the answer: {:?}",
        pressed.elapsed()
    );
    assert_eq!(
        rig.sdk.count(Call::Unmute),
        1,
        "{:?}",
        rig.sdk.control_calls()
    );
    assert!(!rig.sdk.is_muted());
    rig.reported(1).await;
    assert_eq!(rig.conchd.reported(), ["started"], "still unanswered");

    answer.notify_one();
    rig.line(Up);
    rig.reported(2).await;

    // The track is unmuted before anything is handed to it, and a release mutes before
    // `stopped` is sent.
    assert_eq!(
        rig.sdk.control_calls(),
        [
            Call::Connect,
            Call::Publish,
            Call::Mute,
            Call::Unmute,
            Call::Mute
        ]
    );
    assert_eq!(rig.sdk.frames_while_muted(), 0);
}

#[tokio::test]
async fn a_press_whose_answer_does_not_come_unmutes_at_once() {
    const WAIT: Duration = Duration::from_secs(1);
    let conchd = Stub::start().await;
    conchd.next_transmit(Reply::Stall);
    let setup = Setup {
        // The one attempt outlasts the test: the report stays unanswered throughout.
        report_timeout: Duration::from_secs(30),
        timings: Timings {
            report_wait: WAIT,
            ..quick()
        },
        ..Setup::default()
    };
    let rig = Rig::start_with(conchd, setup, |_| {}).await;
    rig.ready().await;

    let pressed = tokio::time::Instant::now();
    rig.line(Down);
    rig.reported(1).await;
    rig.until("the unmute", |rig| rig.sdk.count(Call::Unmute) == 1)
        .await;
    let unmuted_after = pressed.elapsed();
    rig.frames_beyond(2).await;

    assert!(
        unmuted_after < WAIT / 2,
        "unmuted after {unmuted_after:?}, not at once"
    );
    assert_eq!(rig.conchd.reported(), ["started"], "still unanswered");
    assert!(rig.events_named("report").is_empty(), "and not yet failed");

    rig.line(Up);
    rig.not_talking().await;
    rig.until("the mute", |rig| rig.sdk.is_muted()).await;
    let sent = rig.sdk.frames();
    several_frames().await;
    assert_eq!(rig.sdk.frames(), sent, "the release shut the gate as ever");
}

#[test]
fn a_refusal_of_started_is_watched_for_at_most_a_second() {
    assert_eq!(REPORT_WAIT, Duration::from_secs(1));
    assert_eq!(Timings::default().report_wait, REPORT_WAIT);
}

// On threads of its own, so that the report queue can run while the session loop is in a
// mute: a `stopped` queued before the mute would then reach `conchd` while the track was
// still unmuted.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_release_mutes_the_track_before_conchd_hears_stopped() {
    const PRESSES: usize = 10;
    let rig = Rig::start().await;
    rig.ready().await;
    rig.sdk.mute_takes(Duration::from_millis(30));
    let heard = note_what_conchd_heard(&rig);

    for press in 1..=PRESSES {
        rig.line(Down);
        rig.frames_beyond(rig.sdk.frames()).await;
        rig.line(Up);
        rig.reported(press * 2).await;
    }

    let heard = heard.lock().unwrap().clone();
    assert_eq!(heard.len(), PRESSES * 2);
    for (press, pair) in heard.chunks(2).enumerate() {
        // `started` is sent in parallel with the unmute: either order may be heard.
        assert_eq!(pair[0].state, "started", "press {press}");
        assert_eq!(
            pair[1],
            Heard {
                state: "stopped".to_owned(),
                unmutes: press + 1,
                muted: true
            },
            "press {press}: conchd heard `stopped` after the mute"
        );
    }
    assert_eq!(rig.sdk.frames_while_muted(), 0);
}

#[tokio::test]
async fn a_press_released_before_its_answer_is_muted_and_reports_stopped_behind_started() {
    let conchd = Stub::start().await;
    let answer = Arc::new(Notify::new());
    conchd.next_transmit(Reply::Held(
        Arc::clone(&answer),
        Box::new(Reply::Empty(204)),
    ));
    let rig = Rig::start_with(conchd, Setup::default(), |_| {}).await;
    rig.ready().await;

    rig.line(Down);
    rig.reported(1).await;
    rig.frames_beyond(2).await;
    rig.line(Up);
    rig.not_talking().await;
    // The press is over: `stopped` is queued behind the `started` that is still out.
    answer.notify_one();
    rig.reported(2).await;
    several_frames().await;
    assert_eq!(rig.conchd.reported(), ["started", "stopped"]);
    assert_eq!(rig.sdk.count(Call::Unmute), 1);
    assert!(rig.sdk.is_muted());
    assert_eq!(rig.sdk.frames_while_muted(), 0);

    // The next press is a press like any other.
    rig.line(Down);
    rig.frames_beyond(2).await;
    rig.line(Up);
    rig.reported(4).await;
    assert_eq!(
        rig.conchd.reported(),
        ["started", "stopped", "started", "stopped"]
    );
    assert_eq!(rig.sdk.count(Call::Unmute), 2);
    assert_eq!(rig.sdk.frames_while_muted(), 0);
}

#[tokio::test]
async fn a_press_shut_by_a_reason_before_its_answer_is_muted_and_stays_shut() {
    use conch_voice_control::LineCommand::Mute;

    let conchd = Stub::start().await;
    let answer = Arc::new(Notify::new());
    conchd.next_transmit(Reply::Held(
        Arc::clone(&answer),
        Box::new(Reply::Empty(204)),
    ));
    let rig = Rig::start_with(conchd, Setup::default(), |_| {}).await;
    rig.ready().await;

    rig.line(Down);
    rig.reported(1).await;
    rig.line(Mute);
    rig.until("muted", |rig| rig.own()["muted"] == true).await;
    answer.notify_one();
    rig.reported(2).await;
    several_frames().await;
    assert_eq!(rig.conchd.reported(), ["started", "stopped"]);
    assert_eq!(rig.sdk.count(Call::Unmute), 1);
    assert!(rig.sdk.is_muted());
    let sent = rig.sdk.frames();
    assert_eq!(rig.sdk.frames_while_muted(), 0);

    // The key is still down, and unmuting opens nothing: a shut gate reopens only on a
    // new press.
    rig.line(Mute);
    rig.ready().await;
    several_frames().await;
    assert_eq!(rig.sdk.count(Call::Unmute), 1);
    assert_eq!(rig.sdk.frames(), sent);
}

#[tokio::test]
async fn a_started_answered_409_drops_the_connection_and_mutes_the_track() {
    let conchd = Stub::start().await;
    conchd.next_transmit(Reply::error(409, "voice_no_session"));
    let rig = Rig::start_with(conchd, Setup::default(), |_| {}).await;
    rig.ready().await;

    rig.line(Down);
    rig.connected(2).await;
    let waiting = rig
        .events_named("connection")
        .into_iter()
        .find(|event| event["state"] == "waiting")
        .unwrap();
    assert_eq!(waiting["reason"], "no_session");
    assert_eq!(waiting["retry_in_ms"], 0, "conchd is asked again at once");
    assert_eq!(rig.conchd.session_requests(), 2);
    // The press opened at once; the refusal dropped the connection and the track was
    // muted, never to carry a frame after.
    assert_eq!(rig.sdk.count(Call::Unmute), 1);
    assert!(rig.sdk.is_muted());
    assert_eq!(rig.sdk.frames_while_muted(), 0);
    assert_eq!(rig.sdk.count(Call::Close), 1, "the first room was left");

    // On the new connection a press is heard as usual.
    rig.line(Up);
    rig.ready().await;
    rig.line(Down);
    rig.frames_beyond(2).await;
    rig.line(Up);
    rig.until("the second press reported", |rig| {
        let reported = rig.conchd.reported();
        reported.len() >= 4 && reported.ends_with(&["started".to_owned(), "stopped".to_owned()])
    })
    .await;
    assert_eq!(rig.sdk.count(Call::Unmute), 2);
    assert_eq!(rig.sdk.frames_while_muted(), 0);
}

#[tokio::test]
async fn a_started_answered_401_stops_the_client_and_mutes_the_track() {
    let conchd = Stub::start().await;
    conchd.next_transmit(Reply::error(401, "unauthorized"));
    let rig = Rig::start_with(conchd, Setup::default(), |_| {}).await;
    rig.ready().await;

    rig.line(Down);
    let (result, ended) = rig.ended().await;
    let error = result.unwrap_err();
    assert!(matches!(error, Error::Stopped { .. }), "{error:?}");
    assert_eq!(error.to_string(), "not signed in: run `conch login` first");
    assert!(ended.sdk.is_muted(), "{:?}", ended.sdk.control_calls());
    assert_eq!(ended.sdk.frames_while_muted(), 0);
    assert_eq!(ended.sdk.count(Call::Close), 1, "the room was left");
}

// ------------------------------------------------------------------ the open microphone

use conch_voice::session::OPEN_MIC_WARNING;
use conch_voice_audio::FRAME_MS;
use conch_voice_control::{DEFAULT_OPEN_HANG_MS, TalkMode};
use support::script::{After, Script, play, script_over};

/// Each opening of the open microphone is one transmission: `started` before its track is
/// unmuted, `stopped` once it has been muted again, and the next one only after. The two
/// utterances of 1 s and 0.5 s give exactly two pairs, in order, and `self` says so.
#[tokio::test]
async fn in_open_mode_each_opening_is_reported_started_then_stopped_once() {
    let (mic, played) = Script::make(
        &[(100, false), (100, true), (100, false), (50, true)],
        After::Quiet,
    );
    // The hang is timed by the script's frames, not the wall clock: on a loaded machine the
    // clock would otherwise end an opening a few frames before the script does (issue #1098).
    let setup = Setup {
        talk_mode: TalkMode::Open,
        microphone: Some(mic),
        timings: Timings {
            transmit_clock: played.clock(),
            ..quick()
        },
        ..Setup::default()
    };
    // Played on the paused clock: the whole script, and some quiet after it.
    let rig = play(setup, &played).await;
    let hang = u64::from(DEFAULT_OPEN_HANG_MS / FRAME_MS);
    script_over(&rig, &played, 350 + hang + 20).await;
    rig.reported(4).await;
    several_frames().await;
    assert_eq!(
        rig.conchd.reported(),
        ["started", "stopped", "started", "stopped"],
        "two pairs, nothing more"
    );
    assert!(rig.events_named("report").is_empty(), "none needed a retry");

    // What `self` said: talking twice, each time ended, never beside a reason.
    let mut talking = Vec::new();
    for own in rig.events_named("self") {
        let now = own["transmitting"] == true;
        if now {
            assert_eq!(own["blocked"], serde_json::json!([]));
        }
        if talking.last() != Some(&now) {
            talking.push(now);
        }
    }
    assert_eq!(talking, [false, true, false, true, false]);
    // `--json` is as ever: no line that is not an object (`events` would refuse one), and
    // the warning is not among them.
    assert!(!rig.out.text().contains(OPEN_MIC_WARNING));
}

/// In plain mode `join` says once, first, that the open microphone sends what it hears, and
/// words the user's own state for it.
#[tokio::test]
async fn in_open_mode_plain_output_warns_once_and_says_open_microphone_and_talking() {
    let quiet = u64::from(DEFAULT_OPEN_HANG_MS / FRAME_MS) + 20;
    let (mic, _) = Script::make(&[(quiet, false), (40, true)], After::Quiet);
    let setup = Setup {
        json: false,
        talk_mode: TalkMode::Open,
        microphone: Some(mic),
        ..Setup::default()
    };
    let rig = Rig::start_with(Stub::start().await, setup, |_| {}).await;
    let line = |rig: &Rig, want: &str| rig.out.text().lines().any(|line| line == want);
    support::until(
        "talking and then not",
        || rig.out.text(),
        || {
            let text = rig.out.text();
            let talking = text.find("you: TALKING");
            talking.is_some_and(|at| text[at..].contains("you: open microphone"))
        },
    )
    .await;
    let text = rig.out.text();
    assert_eq!(text.lines().next(), Some(OPEN_MIC_WARNING), "{text}");
    assert_eq!(text.matches(OPEN_MIC_WARNING).count(), 1, "{text}");
    assert!(line(&rig, "you: open microphone"), "{text}");
    assert!(!text.contains("ready to talk"), "{text}");
}
