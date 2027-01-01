//! `conch-voice managed` (`docs/design/tui-voice.md` §13), run in-process between a fake
//! SDK and a stub `conchd`, driven by the owner's side of the shared transcripts in
//! `pkg/schema/testdata/voice-control/`, with what the helper writes checked against the
//! rules of §5 as the Go reader checks the transcripts themselves; and the bounds of §3 as
//! numbers: owner loss with the key device being read, while transmitting, shuts the gate
//! within 100 ms, closes capture within 500 ms and ends within 3 s. The same for
//! `conch.voice_control.v2` (§20): each transcript in `testdata/voice-control-v2/` against
//! the real helper with test devices, the device switch and the open microphone, and the
//! bounds in open mode while the microphone hears sound.
//!
//! No test here needs a microphone, PipeWire, a keyboard or LiveKit: the microphone is a
//! tone, the speakers count, the keyboard is a named pipe, and LiveKit is the fake.
//!
//! **On Windows** (#1766) the same tests run against a real named pipe: the rig holds the
//! owner's end of `--events-pipe` as a tokio `NamedPipeServer`, and the helper reaches it
//! through `channel::attach`, so what is checked is what crosses the pipe. The keyboard
//! (#1791) is a named pipe too, the rig's end of it a one-way `NamedPipeServer`, read by the
//! helper's key source through the hidden `--test-key-device` (`keys_windows`'s
//! `PipeSource`, gated as Linux's option is) in place of Raw Input: the key-driven tests and
//! every transcript, `ptt` `ready` and `lost` included, run there with the bytes Linux
//! expects.

#![allow(clippy::unwrap_used, clippy::expect_used)]

mod support;

use std::collections::VecDeque;
use std::io::{PipeWriter, Write};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use conch_voice::cli::Environment;
use conch_voice::livekit::ShareAudioOwner;
use conch_voice::managed::{self, Devices, Host, KeySource, Version, Watchdog};
use conch_voice::sdk::DisconnectReason;
use conch_voice::secrets::Scrubber;
use conch_voice::session::Input;
use conch_voice::share_capture::ShareSource;
use conch_voice_api::{
    Secret, VOICE_CONTROL_EVENT_QUEUE_LINES, VOICE_CONTROL_LEAVE_EXIT_MS,
    VOICE_CONTROL_OWNER_LOSS_EXIT_MS, VoiceControlBlock, VoiceControlCommand,
    VoiceControlCommandKind, VoiceControlErrorCode, VoiceControlEvent, VoiceControlEventV2,
    VoiceControlHelloV1, VoiceControlPhase, VoiceControlReason, VoiceControlStateV1,
    VoiceControlStateV2, parse_command, parse_command_v2, parse_event, parse_event_v2,
    parse_event_v3,
};
use conch_voice_audio::{CountingSink, Frame, MicRead, MicSource};
use conch_voice_control::{DEFAULT_OPEN_HANG_MS, Key, KeyAction, KeyEvent};
use serde_json::{Value, json};
use tokio::sync::{Notify, mpsc};
use tokio::task::JoinHandle;
use tokio::time::advance;

use support::fake::{Call, FakeSdk};
use support::managed::{KEYS_TOML, Login, ManagedRig, ManagedSetup, World, level_of};
use support::stub::{FAKE_LOGIN, OWN_PRINCIPAL, Reply, Stub, whoami};

/// `pkg/schema/testdata/voice-control`, read in place.
fn fixtures() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("../../pkg/schema/testdata/voice-control")
}

fn fixture(name: &str) -> Value {
    let path = fixtures().join(name);
    let text = std::fs::read_to_string(&path).unwrap_or_else(|e| panic!("{}: {e}", path.display()));
    serde_json::from_str(&text).unwrap()
}

/// One step of what happened, in the order the owner saw it.
#[derive(Debug, Clone)]
enum Logged {
    Owner(String),
    Close,
    Signal,
    Helper(VoiceControlEvent),
}

/// A command the owner wrote and has not seen answered, with the refusal it must get when
/// that is already known.
struct Pending {
    id: i64,
    command: Result<VoiceControlCommand, ()>,
    refusal: Option<VoiceControlErrorCode>,
}

/// The rules of §5, checked against what really happened: the port of the Go reader's
/// `checkVoiceControlTranscript`. Seq may skip (events dropped for a slow owner) but never
/// repeats or goes back.
fn check_rules(log: &[Logged], exit: i32) {
    let mut seq = 0;
    let mut last_id = 0;
    let mut hello: Option<VoiceControlHelloV1> = None;
    let (mut started, mut ended) = (false, false);
    let mut final_phase = None;
    let mut state: Option<VoiceControlStateV1> = None;
    let mut previous_was_state = false;
    let mut pending: VecDeque<Pending> = VecDeque::new();
    let mut want_protocol_error = None;
    let mut want_failed_after = false;
    let shown = || format!("{log:#?}");
    for (i, step) in log.iter().enumerate() {
        match step {
            Logged::Close | Logged::Signal => {}
            Logged::Owner(line) => {
                assert!(
                    hello
                        .as_ref()
                        .is_some_and(|h| h.offers("conch.voice_control.v1")),
                    "step {i}: the owner wrote before a hello offering v1\n{}",
                    shown()
                );
                let parsed = parse_command(line.as_bytes());
                let id = match &parsed {
                    Ok(command) => Some(command.id()),
                    Err(refusal) => refusal.id,
                };
                let is_start = matches!(parsed, Ok(VoiceControlCommand::Start(_)));
                if !started && !is_start {
                    want_protocol_error = Some(match &parsed {
                        Err(refusal) if refusal.code.is_fatal() => refusal.code,
                        _ => VoiceControlErrorCode::NotStarted,
                    });
                    continue;
                }
                let Some(id) = id else {
                    want_protocol_error = parsed.err().map(|refusal| refusal.code);
                    continue;
                };
                if id <= last_id {
                    want_protocol_error = Some(VoiceControlErrorCode::IdNotIncreasing);
                    continue;
                }
                last_id = id;
                let stopping = state
                    .as_ref()
                    .is_some_and(|s| s.phase == VoiceControlPhase::Stopping);
                let refusal = match &parsed {
                    Err(refusal) => Some(refusal.code),
                    Ok(VoiceControlCommand::Start(_)) if started => {
                        Some(VoiceControlErrorCode::AlreadyStarted)
                    }
                    Ok(VoiceControlCommand::Start(_)) => {
                        started = true;
                        None
                    }
                    Ok(VoiceControlCommand::SetMute(_) | VoiceControlCommand::SetDeafen(_))
                        if stopping =>
                    {
                        Some(VoiceControlErrorCode::Stopping)
                    }
                    Ok(_) => None,
                };
                pending.push_back(Pending {
                    id,
                    command: parsed.map_err(|_| ()),
                    refusal,
                });
            }
            Logged::Helper(event) => {
                assert!(
                    !ended,
                    "step {i}: written after the final state\n{}",
                    shown()
                );
                assert!(
                    event.seq() > seq,
                    "step {i}: seq {} after {seq}",
                    event.seq()
                );
                seq = event.seq();
                if hello.is_none() {
                    assert!(
                        matches!(event, VoiceControlEvent::Hello(_)),
                        "step {i}: the first event is not a hello"
                    );
                }
                if want_failed_after {
                    let failed = matches!(event, VoiceControlEvent::State(s)
                        if s.phase == VoiceControlPhase::Failed
                            && s.reason == Some(VoiceControlReason::ProtocolError));
                    assert!(
                        failed,
                        "step {i}: a protocol_error not followed by failed with reason \
                         protocol_error\n{}",
                        shown()
                    );
                }
                let was_state = previous_was_state;
                previous_was_state = matches!(event, VoiceControlEvent::State(_));
                match event {
                    VoiceControlEvent::Hello(h) => {
                        assert!(hello.is_none(), "step {i}: a second hello");
                        hello = Some(h.clone());
                    }
                    VoiceControlEvent::ProtocolError(e) => {
                        assert_eq!(
                            want_protocol_error,
                            Some(e.code),
                            "step {i}: protocol_error\n{}",
                            shown()
                        );
                        want_protocol_error = None;
                        want_failed_after = true;
                    }
                    VoiceControlEvent::State(s) => {
                        assert_eq!(
                            want_protocol_error, None,
                            "step {i}: a state where a protocol_error was due"
                        );
                        assert!(
                            started || want_failed_after,
                            "step {i}: a state before a start was accepted"
                        );
                        want_failed_after = false;
                        if s.phase.is_final() {
                            ended = true;
                            final_phase = Some(s.phase);
                        }
                        state = Some(s.clone());
                    }
                    VoiceControlEvent::Ack(a) => {
                        let next = pending.pop_front().unwrap_or_else(|| {
                            panic!("step {i}: an ack for {} that nothing asked for", a.id)
                        });
                        assert_eq!(next.id, a.id, "step {i}: acks out of order\n{}", shown());
                        if let Some(refusal) = next.refusal {
                            assert!(!a.ok && a.error == Some(refusal), "step {i}: {a:?}");
                            continue;
                        }
                        assert!(a.ok, "step {i}: {a:?} refused for no reason\n{}", shown());
                        let latest = state
                            .as_ref()
                            .unwrap_or_else(|| panic!("step {i}: acknowledged before any state"));
                        match next.command {
                            Ok(VoiceControlCommand::SetMute(c)) => {
                                assert_eq!(latest.muted, c.muted, "step {i}: set_mute");
                            }
                            Ok(VoiceControlCommand::SetDeafen(c)) => {
                                assert_eq!(latest.deafened, c.deafened, "step {i}: set_deafen");
                            }
                            Ok(VoiceControlCommand::Leave(_)) => assert!(
                                latest.phase == VoiceControlPhase::Stopping
                                    || latest.phase.is_final(),
                                "step {i}: leave acknowledged in {:?}",
                                latest.phase
                            ),
                            Ok(VoiceControlCommand::GetState(_)) => assert!(
                                was_state,
                                "step {i}: get_state acknowledged without a state before it"
                            ),
                            _ => {}
                        }
                    }
                    VoiceControlEvent::Unknown { .. } => {}
                }
            }
        }
    }
    let want = i32::from(final_phase == Some(VoiceControlPhase::Failed));
    assert_eq!(exit, want, "exit after a final phase of {final_phase:?}");
    if started {
        assert!(ended, "a started helper exited without a final state");
    }
    assert!(
        pending.is_empty(),
        "commands never answered: {:?}",
        pending.len()
    );
}

/// Whether the helper's event is the one a transcript's step shows, by kind, phase and
/// reason, and for a state also by what a person sees of their own state.
fn matches(event: &VoiceControlEvent, want: &Value) -> bool {
    let words = |value: &Value| value.as_str().map(str::to_owned);
    match event {
        VoiceControlEvent::Hello(_) => want["kind"] == "hello",
        VoiceControlEvent::Ack(a) => {
            want["kind"] == "ack"
                && want["id"] == a.id
                && want["ok"] == a.ok
                && words(&want["error"]) == a.error.map(|e| e.as_str().to_owned())
        }
        VoiceControlEvent::ProtocolError(e) => {
            want["kind"] == "protocol_error" && want["code"] == e.code.as_str()
        }
        VoiceControlEvent::State(s) => {
            want["kind"] == "state"
                && want["phase"] == s.phase.as_str()
                && words(&want["reason"]) == s.reason.map(|r| r.as_str().to_owned())
                && want["transmitting"] == s.transmitting
                && want["muted"] == s.muted
                && want["deafened"] == s.deafened
        }
        VoiceControlEvent::Unknown { .. } => false,
    }
}

/// The state of a helper that is not connected and has no reason to give, as while the SDK
/// reconnects.
fn is_plainly_reconnecting(event: &VoiceControlEvent) -> bool {
    matches!(event, VoiceControlEvent::State(state)
        if state.phase == VoiceControlPhase::Reconnecting
            && state.reason.is_none()
            && !state.transmitting)
}

/// The phase and reason of a state, which is what a repeated state is told apart by.
fn phase_of(event: &VoiceControlEvent) -> Option<(VoiceControlPhase, Option<VoiceControlReason>)> {
    match event {
        VoiceControlEvent::State(s) => Some((s.phase, s.reason)),
        _ => None,
    }
}

/// Plays a transcript's owner side against `rig` and waits for each of its helper steps in
/// what the helper writes, doing to the fake world what the transcript's states say
/// happened there (a press, a rotation, a duplicate). Between two steps the helper may
/// write states that repeat the phase and reason of the last one matched, with other
/// fields changed (capture, `retry_in_ms`): states are written on every change, and a
/// transcript shows the ones that matter. Returns the log and the exit code.
async fn drive(rig: &mut ManagedRig, name: &str) -> (Vec<Logged>, i32) {
    let doc = fixture(name);
    let steps = doc["steps"].as_array().unwrap().clone();
    let mut log = Vec::new();
    let mut cursor = 0;
    let mut last_state = None;
    let mut done = std::collections::BTreeSet::new();
    for step in &steps {
        if step["from"] == "owner" {
            if step["close"] == "stdin" {
                rig.close();
                log.push(Logged::Close);
            } else if step["signal"].is_string() {
                rig.signal();
                log.push(Logged::Signal);
            } else {
                let mut message = step["message"].clone();
                if message["kind"] == "start" {
                    message["server"] = json!(rig.conchd.url());
                    // F13: Windows owners pass the login in the environment.
                    #[cfg(windows)]
                    {
                        message["credential"] = json!("env");
                    }
                }
                let line = message.to_string();
                rig.line(line.as_bytes());
                log.push(Logged::Owner(line));
            }
            continue;
        }
        if let Some(code) = step["exit"].as_i64() {
            let exit = rig.exit_code().await;
            let events = rig.read();
            for event in &events[cursor..] {
                assert!(
                    phase_of(event).is_some() && phase_of(event) == last_state,
                    "{name}: written after the last step: {event:?}"
                );
                log.push(Logged::Helper(event.clone()));
            }
            assert_eq!(i64::from(exit), code, "{name}: exit\n{}", rig.events.text());
            return (log, exit);
        }
        let want = &step["message"];
        // What the transcript's state says happened in the world.
        if want["kind"] == "state" {
            let action = if want["transmitting"] == true {
                Some("press")
            } else if want["phase"] == "reconnecting" && want["reason"] == "room_deleted" {
                Some("rotate")
            } else if want["reason"] == "duplicate_identity" {
                Some("duplicate")
            } else {
                None
            };
            if let Some(action) = action
                && done.insert(action)
            {
                match action {
                    "press" => rig.press_talk(),
                    "rotate" => rig.sdk.disconnect(DisconnectReason::RoomDeleted),
                    _ => rig.sdk.disconnect(DisconnectReason::DuplicateIdentity),
                }
            }
        }
        let deadline = Instant::now() + Duration::from_secs(10);
        let found = loop {
            let events = rig.read();
            let mut found = None;
            for (k, event) in events.iter().enumerate().skip(cursor) {
                if matches(event, want) {
                    found = Some((k, events.clone()));
                    break;
                }
                // Put out by another connection of the account's, the helper asks conchd
                // whose the place is before it stops (issue #3894), and says meanwhile that
                // it is not connected. The transcript is from before that question.
                let asking =
                    want["reason"] == "duplicate_identity" && is_plainly_reconnecting(event);
                assert!(
                    asking || phase_of(event).is_some() && phase_of(event) == last_state,
                    "{name}: wanted {want}, the helper wrote {event:?}\n{}",
                    rig.events.text()
                );
            }
            if let Some(found) = found {
                break found;
            }
            assert!(
                Instant::now() < deadline,
                "{name}: timed out waiting for {want}\n{}",
                rig.events.text()
            );
            tokio::time::sleep(Duration::from_millis(2)).await;
        };
        let (at, events) = found;
        for event in &events[cursor..=at] {
            log.push(Logged::Helper(event.clone()));
        }
        if let Some(phase) = phase_of(&events[at]) {
            last_state = Some(phase);
        }
        cursor = at + 1;
    }
    panic!("{name} has no exit step");
}

/// The transcripts run here, with what each needs of the world before it starts.
const DRIVEN: [&str; 8] = [
    "transcript-join-mute-leave.json",
    "transcript-owner-lost.json",
    "transcript-signal.json",
    "transcript-version-mismatch.json",
    "transcript-bad-first-command.json",
    "transcript-refused-commands.json",
    "transcript-identity-mismatch.json",
    "transcript-rotation-then-duplicate.json",
];

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn each_transcript_played_by_its_owner_gets_the_helper_side_it_shows() {
    for name in DRIVEN {
        let conchd = Stub::start().await;
        if name == "transcript-identity-mismatch.json" {
            conchd.next_whoami(whoami(8));
        }
        let mut rig = ManagedRig::start_with(conchd, ManagedSetup::default(), |sdk| {
            if name == "transcript-refused-commands.json" {
                // So that the set_mute the owner sends after leave meets a helper that is
                // still leaving, as in the transcript.
                sdk.close_takes(Duration::from_millis(300));
            }
        })
        .await;
        let (log, exit) = drive(&mut rig, name).await;
        check_rules(&log, exit);
        if name == "transcript-identity-mismatch.json"
            || name == "transcript-bad-first-command.json"
            || name == "transcript-version-mismatch.json"
        {
            // Nothing was opened and no session asked for.
            assert_eq!(rig.mic_opened(), 0, "{name}");
            assert_eq!(rig.conchd.session_requests(), 0, "{name}");
            assert!(rig.sdk.calls().is_empty(), "{name}");
        }
    }
}

#[test]
fn every_transcript_is_driven_here_or_tested_on_its_own() {
    // The gap and its resync is tested on its own below: a gap needs a slow owner.
    let mut covered: Vec<&str> = DRIVEN.to_vec();
    covered.push("transcript-gap-resync.json");
    for entry in std::fs::read_dir(fixtures()).unwrap() {
        let name = entry.unwrap().file_name().into_string().unwrap();
        if name.starts_with("transcript-") {
            assert!(covered.contains(&name.as_str()), "{name} is not run");
        }
    }
}

/// The fake secrets of `sensitive.json`: none may be on the event pipe.
fn fake_secrets() -> Vec<String> {
    fixture("sensitive.json")["fake_secrets"]
        .as_array()
        .unwrap()
        .iter()
        .map(|secret| secret.as_str().unwrap().to_owned())
        .collect()
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn no_secret_reaches_the_event_pipe() {
    let secrets = fake_secrets();
    // The rig's login is the first, and the stub's join tokens and room names begin with
    // the second and the third.
    assert!(secrets.iter().any(|s| s == support::stub::FAKE_LOGIN));
    assert!(secrets.iter().any(|s| s == support::stub::FAKE_JOIN));
    assert!(secrets.iter().any(|s| s == support::stub::FAKE_ROOM));

    let mut rig = ManagedRig::start().await;
    // A start with a field it does not declare, named token: ignored, and never repeated.
    let mut start = rig.start_command();
    start["token"] = json!(secrets[0]);
    rig.send(&start);
    rig.ready().await;
    // A refused command that holds one of them is not repeated either.
    rig.send(&ManagedRig::command(
        "set_mute",
        2,
        json!({"muted": secrets[3]}),
    ));
    assert_eq!(rig.ack(2).await.error, Some(VoiceControlErrorCode::Invalid));
    rig.send(&ManagedRig::command("leave", 3, json!({})));
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
    assert_eq!(rig.sdk.tokens().len(), 1, "it joined, with a join token");
    let written = rig.events.text();
    for secret in &secrets {
        assert!(
            !written.contains(secret.as_str()),
            "{secret} on the event pipe:\n{written}"
        );
    }
    for fragment in ["FAKE", "do-not-print", "eyJ"] {
        assert!(!written.contains(fragment), "{fragment}:\n{written}");
    }
}

/// How long after `since` the condition first held, waiting at most `limit`.
async fn within(limit: Duration, since: Instant, met: impl Fn() -> bool) -> Duration {
    while !met() {
        assert!(since.elapsed() < limit, "not within {limit:?}");
        tokio::time::sleep(Duration::from_millis(1)).await;
    }
    since.elapsed()
}

/// Brings a rig to a transmission in progress: joined, the talk key held on the key device,
/// audio reaching the track.
async fn talking(rig: &mut ManagedRig) {
    rig.send_start();
    rig.ready().await;
    rig.press_talk();
    rig.transmitting().await;
    let before = rig.sdk.frames();
    rig.until("audio reaching the track", |rig| {
        rig.sdk.frames() > before + 3
    })
    .await;
}

/// After `since`: no frame reaches the track once the gate's bound has passed.
async fn gate_shut_within_its_bound(rig: &ManagedRig, since: Instant) {
    let bound = Duration::from_millis(conch_voice_api::VOICE_CONTROL_GATE_SHUT_MS);
    tokio::time::sleep_until((since + bound).into()).await;
    let at_bound = rig.sdk.frames();
    tokio::time::sleep(Duration::from_millis(200)).await;
    assert_eq!(
        rig.sdk.frames(),
        at_bound,
        "frames reached the track after the gate's bound"
    );
    assert_eq!(rig.sdk.frames_while_muted(), 0);
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn the_owner_going_while_the_talk_key_is_held_stops_everything_within_the_bounds() {
    let mut rig = ManagedRig::start().await;
    talking(&mut rig).await;

    // The key device is still being read, and the key is still held on it.
    let gone = Instant::now();
    rig.close();
    let capture = Duration::from_millis(conch_voice_api::VOICE_CONTROL_CAPTURE_STOP_MS);
    let mic = within(capture, gone, || rig.mic_closed() >= 1).await;
    let speakers = within(capture, gone, || rig.sink_closed() >= 1).await;
    gate_shut_within_its_bound(&rig, gone).await;
    let code = rig.exit_code().await;
    let exited = gone.elapsed();
    assert_eq!(code, 0);
    assert!(
        exited < Duration::from_millis(conch_voice_api::VOICE_CONTROL_OWNER_LOSS_EXIT_MS),
        "ended {exited:?} after the owner went"
    );
    eprintln!("owner lost: microphone closed {mic:?}, speakers {speakers:?}, ended {exited:?}");

    // What the owner was told, had it been there: stopping and stopped, for owner_lost,
    // with the gate shut in both; and conchd was told the press is over.
    let states: Vec<_> = rig
        .read()
        .into_iter()
        .filter_map(|event| match event {
            VoiceControlEvent::State(state) => Some(state),
            _ => None,
        })
        .collect();
    let last_two: Vec<_> = states.iter().rev().take(2).rev().collect();
    assert_eq!(last_two[0].phase, VoiceControlPhase::Stopping);
    assert_eq!(last_two[0].reason, Some(VoiceControlReason::OwnerLost));
    assert!(!last_two[0].transmitting);
    assert_eq!(last_two[1].phase, VoiceControlPhase::Stopped);
    assert_eq!(last_two[1].reason, Some(VoiceControlReason::OwnerLost));
    assert_eq!(last_two[1].capture.as_str(), "off");
    assert_eq!(rig.conchd.reported(), ["started", "stopped"]);
    assert!(
        rig.sdk
            .control_calls()
            .contains(&support::fake::Call::Close)
    );
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn leave_while_the_talk_key_is_held_has_no_release_tail_and_ends_within_its_bound() {
    let mut rig = ManagedRig::start().await;
    talking(&mut rig).await;
    rig.sdk.mute_takes(Duration::from_millis(25));
    let room = rig.sdk.hold_close();

    let asked = Instant::now();
    rig.send(&ManagedRig::command("leave", 2, json!({})));
    let capture = Duration::from_millis(conch_voice_api::VOICE_CONTROL_CAPTURE_STOP_MS);
    within(capture, asked, || rig.mic_closed() >= 1).await;
    within(capture, asked, || rig.sink_closed() >= 1).await;
    within(capture, asked, || rig.sdk.is_muted()).await;
    assert!(rig.sdk.last_mute_at().unwrap().into_std() <= asked + capture);
    gate_shut_within_its_bound(&rig, asked).await;
    assert_eq!(rig.sdk.closed(), 0);
    room.notify_one();
    // Standard input stays open: the helper leaves by itself.
    assert!(rig.is_open());
    let code = rig.exit_code().await;
    assert_eq!(code, 0);
    assert!(asked.elapsed() < Duration::from_millis(conch_voice_api::VOICE_CONTROL_LEAVE_EXIT_MS));
    let ack = rig.ack(2).await;
    assert!(ack.ok);
    let last = rig.state().unwrap();
    assert_eq!(last.phase, VoiceControlPhase::Stopped);
    assert_eq!(last.reason, Some(VoiceControlReason::Left));
    assert_eq!(rig.conchd.reported(), ["started", "stopped"]);
}

/// A held SDK frame can park the runtime's timer driver. Poll from the test thread
/// until the condition holds, without depending on a Tokio timer to release the frame.
fn wait_while_holding_frame(what: &str, met: impl Fn() -> bool) {
    let started = Instant::now();
    while !met() {
        assert!(
            started.elapsed() < Duration::from_secs(10),
            "waiting for {what}"
        );
        std::thread::sleep(Duration::from_millis(1));
    }
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn fatal_while_talking_drops_the_frame_already_at_the_sdk_boundary() {
    let mut rig = ManagedRig::start().await;
    talking(&mut rig).await;
    let held = rig.sdk.hold_next_send();
    wait_while_holding_frame("a frame at the SDK boundary", || held.reached());
    let sent = rig.sdk.frames();

    rig.line(b"down");
    wait_while_holding_frame("the fatal protocol error", || {
        rig.read().iter().any(|event| {
            matches!(event, VoiceControlEvent::ProtocolError(error)
                if error.code == VoiceControlErrorCode::Malformed)
        })
    });
    held.release();

    assert_eq!(rig.exit_code().await, 1);
    assert_eq!(
        rig.sdk.frames(),
        sent,
        "the held frame followed the fatal error"
    );
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn slow_leave_close_gives_the_poller_no_unreported_transmission() {
    let mut rig = ManagedRig::start().await;
    talking(&mut rig).await;
    assert!(!rig.sdk.is_muted());
    let room = rig.sdk.hold_close();

    rig.send(&ManagedRig::command("leave", 2, json!({})));
    rig.until("the stop report and a room still closing", |rig| {
        rig.conchd.reported() == ["started", "stopped"] && rig.sdk.count(Call::Close) == 1
    })
    .await;
    // Two consecutive LiveKit looks at an unmuted mic after stopped would make
    // conchd write voice_transmit_unreported while the participant is still present.
    let mut unaccounted = 0;
    for _ in 0..2 {
        tokio::time::sleep(Duration::from_millis(500)).await;
        assert_eq!(rig.sdk.closed(), 0);
        assert!(!rig.has_ended());
        unaccounted += usize::from(!rig.sdk.is_muted());
    }
    room.notify_one();

    assert_eq!(rig.exit_code().await, 0);
    assert_eq!(rig.sdk.closed(), 1);
    assert_eq!(unaccounted, 0, "the poller saw an unreported mic");
}

/// Issue #1685: the owner writes `leave` and closes standard input in the same tick (the
/// supervisor's first step, `docs/design/tui-voice.md` §8.5). The end of input is not
/// owner loss here: the room step is not cut at the owner-loss step of 1 s, so the LiveKit
/// Leave is sent even when leaving the room takes longer. The process still ends within
/// the owner-loss bound.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn leave_then_the_end_of_input_in_the_same_tick_lets_the_room_close_finish() {
    let mut rig = ManagedRig::start().await;
    rig.send_start();
    rig.ready().await;
    rig.sdk.close_takes(Duration::from_millis(1500));

    let asked = Instant::now();
    rig.send(&ManagedRig::command("leave", 2, json!({})));
    rig.close();
    let code = rig.exit_code().await;
    let exited = asked.elapsed();
    assert_eq!(code, 0);
    assert_eq!(rig.sdk.closed(), 1, "the room close was cancelled");
    assert!(
        exited >= Duration::from_millis(1500),
        "ended {exited:?} after leave, before the room was left"
    );
    assert!(
        exited < Duration::from_millis(conch_voice_api::VOICE_CONTROL_OWNER_LOSS_EXIT_MS),
        "ended {exited:?} after leave"
    );
    assert!(rig.ack(2).await.ok);
    let last = rig.state().unwrap();
    assert_eq!(last.phase, VoiceControlPhase::Stopped);
    assert_eq!(last.reason, Some(VoiceControlReason::Left));
}

/// Issue #2449: a full reconnect may already be closing the old SDK session. Leave must not
/// race that close and exit before either close has told LiveKit; it waits for the settled
/// room, then for that room's close.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn leave_during_sdk_reconnect_waits_for_the_settled_room_and_its_close() {
    let mut rig = ManagedRig::start().await;
    rig.send_start();
    rig.ready().await;
    assert!(rig.sdk.emit(conch_voice::sdk::SdkEvent::Reconnecting));

    rig.send(&ManagedRig::command("leave", 2, json!({})));
    rig.close();
    assert!(rig.ack(2).await.ok);
    tokio::time::sleep(Duration::from_millis(50)).await;
    assert!(
        !rig.has_ended(),
        "Leave finished while the SDK was reconnecting"
    );
    assert_eq!(rig.sdk.count(Call::Close), 0, "the reconnect was raced");
    assert_eq!(
        rig.sdk.closed(),
        0,
        "Leave was sent before the reconnect settled"
    );

    assert!(rig.sdk.emit(conch_voice::sdk::SdkEvent::Reconnected));
    assert_eq!(rig.exit_code().await, 0);
    assert_eq!(rig.sdk.count(Call::Close), 1);
    assert_eq!(
        rig.sdk.closed(),
        1,
        "the settled room close was not awaited"
    );
    let last = rig.state().unwrap();
    assert_eq!(last.phase, VoiceControlPhase::Stopped);
    assert_eq!(last.reason, Some(VoiceControlReason::Left));
}

/// The SDK can already own the engine before the session reads `Reconnecting`: the live room
/// state, not only the event history, must hold Leave until the reconnect has settled.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn leave_checks_the_live_room_state_when_the_reconnect_event_was_not_seen() {
    let mut rig = ManagedRig::start().await;
    rig.send_start();
    rig.ready().await;
    rig.sdk.restart_without_event();

    rig.send(&ManagedRig::command("leave", 2, json!({})));
    rig.close();
    assert!(rig.ack(2).await.ok);
    tokio::time::sleep(Duration::from_millis(50)).await;
    assert!(
        !rig.has_ended(),
        "Leave raced a reconnect known only through the live room state"
    );
    assert_eq!(rig.sdk.count(Call::Close), 0);

    assert!(rig.sdk.emit(conch_voice::sdk::SdkEvent::Reconnected));
    assert_eq!(rig.exit_code().await, 0);
    assert_eq!(rig.sdk.count(Call::Close), 1);
    assert_eq!(rig.sdk.closed(), 1, "the settled close did not send Leave");
}

/// Leave closes capture and disables the microphone before the reconnect wait. The SDK's
/// republish enables it again even though it is muted; the wait disables it again at once,
/// and neither side of that republish hands another frame to the track.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn leave_never_transmits_while_waiting_even_across_a_republish() {
    let mut rig = ManagedRig::start().await;
    talking(&mut rig).await;
    rig.sdk.restart_without_event();

    let disabled = rig.sdk.watch_next_disable();
    let flushed = rig.sdk.watch_next_mic_flush();
    rig.send(&ManagedRig::command("leave", 2, json!({})));
    assert!(rig.ack(2).await.ok);
    tokio::time::timeout(Duration::from_secs(1), disabled.notified())
        .await
        .expect("Leave did not disable the microphone");
    tokio::time::timeout(Duration::from_secs(1), flushed.notified())
        .await
        .expect("Leave did not flush the microphone");
    assert!(rig.sdk.is_muted());
    let sent = rig.sdk.frames();
    let leaked = rig.sdk.frames_while_muted();

    let mute = rig.sdk.hold_next_mute();
    let disabled = rig.sdk.watch_next_disable();
    rig.sdk.republish();
    assert!(rig.sdk.is_enabled());
    mute.entered().await;
    assert!(
        !rig.has_ended(),
        "the reconnect wait ended at the republish"
    );
    assert_eq!(
        rig.sdk.frames(),
        sent,
        "a frame reached the track after Leave"
    );
    assert_eq!(rig.sdk.frames_while_muted(), leaked);

    assert!(rig.sdk.emit(conch_voice::sdk::SdkEvent::Reconnected));
    assert_eq!(rig.exit_code().await, 0);
    assert!(rig.sdk.is_enabled());
    mute.release();
    tokio::time::timeout(Duration::from_secs(1), disabled.notified())
        .await
        .expect("the bounded task did not disable the republished microphone");
    assert!(rig.sdk.is_muted());
    assert!(!rig.sdk.is_enabled());
    assert_eq!(rig.sdk.frames(), sent);
    assert_eq!(rig.sdk.frames_while_muted(), leaked);
}

/// Settling at 1.2 s and a close that needs another 1.2 s must not get 2.4 s: the close is
/// cut at their shared 2 s deadline, strictly before the 2.5 s stdin-EOF watchdog exit.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn leave_settle_and_close_share_one_deadline_inside_the_owner_loss_watchdog() {
    let mut rig = ManagedRig::start().await;
    rig.send_start();
    rig.ready().await;
    rig.sdk.close_takes(Duration::from_millis(1200));
    assert!(rig.sdk.emit(conch_voice::sdk::SdkEvent::Reconnecting));

    let asked = Instant::now();
    rig.send(&ManagedRig::command("leave", 2, json!({})));
    rig.close();
    assert!(rig.ack(2).await.ok);
    tokio::time::sleep(Duration::from_millis(1200)).await;
    assert!(rig.sdk.emit(conch_voice::sdk::SdkEvent::Reconnected));
    assert_eq!(rig.exit_code().await, 0);
    let exited = asked.elapsed();
    assert!(
        exited >= conch_voice::managed::ROOM_LIMIT,
        "ended early: {exited:?}"
    );
    assert!(
        exited < Duration::from_millis(VOICE_CONTROL_OWNER_LOSS_EXIT_MS),
        "the owner-loss watchdog window was exceeded: {exited:?}"
    );
    assert_eq!(rig.sdk.count(Call::Close), 1);
    assert_eq!(rig.sdk.closed(), 0, "close received a second full budget");
}

/// A reconnect that never settles does not hold Leave open: after the bounded settle wait,
/// the room close still runs to its end before the helper reports stopped.
/// At the shared deadline the fake still owns the engine, so its close returns before sending
/// Leave; the bound and the attempted close are what this case checks.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn leave_during_a_reconnect_that_never_settles_is_bounded_and_closes() {
    let mut rig = ManagedRig::start().await;
    rig.send_start();
    rig.ready().await;
    assert!(rig.sdk.emit(conch_voice::sdk::SdkEvent::Reconnecting));

    let asked = Instant::now();
    rig.send(&ManagedRig::command("leave", 2, json!({})));
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
    let exited = asked.elapsed();
    assert!(
        exited >= conch_voice::managed::ROOM_LIMIT,
        "ended early: {exited:?}"
    );
    assert!(
        exited < Duration::from_millis(VOICE_CONTROL_LEAVE_EXIT_MS),
        "ended late: {exited:?}"
    );
    assert_eq!(rig.sdk.count(Call::Close), 1);
    assert_eq!(
        rig.sdk.closed(),
        0,
        "a reconnecting SDK returned before sending Leave"
    );
}

/// The end of input with no `leave` is owner loss: the room step is cut at 1 s, the
/// abandoned leave is logged, and the process ends within the owner-loss bound.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn the_end_of_input_without_leave_cuts_the_room_step_at_one_second_and_says_so() {
    let log = helper_log();
    let mut rig = ManagedRig::start().await;
    rig.send_start();
    rig.ready().await;
    rig.sdk.close_takes(Duration::from_millis(2500));
    let before = log
        .text()
        .matches("the room leave was abandoned after 1000 ms")
        .count();

    let gone = Instant::now();
    rig.close();
    let code = rig.exit_code().await;
    let exited = gone.elapsed();
    assert_eq!(code, 0);
    assert_eq!(rig.sdk.closed(), 0, "the room close was waited for");
    assert!(
        exited >= conch_voice::managed::OWNER_LOST_STEP,
        "ended {exited:?}, before the room step's second"
    );
    assert!(
        exited < Duration::from_millis(conch_voice_api::VOICE_CONTROL_OWNER_LOSS_EXIT_MS),
        "ended {exited:?} after the owner went"
    );
    let after = log
        .text()
        .matches("the room leave was abandoned after 1000 ms")
        .count();
    assert!(after > before, "the abandoned leave was not logged");
}

/// Issue #1690: a signal first, then the owner's `leave` and the end of input. The owner
/// asked to leave, so the room step keeps its full limit whatever came first; the process
/// is still bounded by the owner-loss watchdog.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_signal_then_leave_and_the_end_of_input_lets_the_room_close_finish() {
    let mut rig = ManagedRig::start().await;
    rig.send_start();
    rig.ready().await;
    rig.sdk.close_takes(Duration::from_millis(1500));

    let asked = Instant::now();
    rig.signal();
    rig.send(&ManagedRig::command("leave", 2, json!({})));
    rig.close();
    let code = rig.exit_code().await;
    let exited = asked.elapsed();
    assert_eq!(code, 0);
    assert_eq!(rig.sdk.closed(), 1, "the room close was cancelled");
    assert!(
        exited >= Duration::from_millis(1500),
        "ended {exited:?} after the signal, before the room was left"
    );
    assert!(
        exited < Duration::from_millis(conch_voice_api::VOICE_CONTROL_OWNER_LOSS_EXIT_MS),
        "ended {exited:?} after the signal"
    );
}

/// A signal alone is today's behaviour: reason `signal`, the room step given `ROOM_LIMIT`.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_signal_alone_gives_the_room_step_its_full_limit() {
    let mut rig = ManagedRig::start().await;
    rig.send_start();
    rig.ready().await;
    rig.sdk.close_takes(Duration::from_millis(1500));
    rig.signal();
    assert_eq!(rig.exit_code().await, 0);
    assert_eq!(rig.sdk.closed(), 1, "the room close was cancelled");
    let last = rig.state().unwrap();
    assert_eq!(last.reason, Some(VoiceControlReason::Signal));
}

/// A signal and then the end of input, with no `leave`, is owner loss: the room step is
/// cut at 1 s, as before.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_signal_then_the_end_of_input_without_leave_cuts_the_room_step_at_one_second() {
    let mut rig = ManagedRig::start().await;
    rig.send_start();
    rig.ready().await;
    rig.sdk.close_takes(Duration::from_millis(1500));
    let gone = Instant::now();
    rig.signal();
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
    assert!(
        gone.elapsed() < Duration::from_millis(1400),
        "{:?}",
        gone.elapsed()
    );
    assert_eq!(rig.sdk.closed(), 0);
}

/// Issue #631: under load, the thread handing a frame to the track can be taken away after
/// the gate let the frame through and before the SDK took it, while the session loop
/// leaves and mutes the track. That frame reaches the track before the mute or not at all.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_frame_on_its_way_into_the_track_at_leave_never_follows_the_mute() {
    let mut rig = ManagedRig::start().await;
    talking(&mut rig).await;
    let hold = rig.sdk.hold_next_send();
    // From here until the frame is let go the test waits on its own thread, and not on the
    // runtime: one of the runtime's two threads is held by the frame, and the other may be
    // held by the mute that waits for it.
    wait_while_holding_frame("a frame at the SDK boundary", || hold.reached());
    let at_leave = rig.sdk.frames();
    rig.send(&ManagedRig::command("leave", 2, json!({})));
    std::thread::sleep(Duration::from_millis(50));
    let exited = tokio::time::timeout(Duration::from_millis(1800), rig.exit_code()).await;
    hold.release();

    assert_eq!(
        exited.expect("Leave waited for the SDK handoff it had already cut off"),
        0
    );
    assert_eq!(rig.sdk.frames(), at_leave, "the held frame followed Leave");
    assert_eq!(rig.sdk.frames_while_muted(), 0);
    assert!(rig.sdk.is_muted());
    rig.until("the final stopped state", |rig| {
        rig.state()
            .is_some_and(|last| last.phase == VoiceControlPhase::Stopped)
    })
    .await;
    let last = rig.state().unwrap();
    assert_eq!(
        (last.phase, last.reason),
        (VoiceControlPhase::Stopped, Some(VoiceControlReason::Left))
    );
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn leave_flushes_a_frame_admitted_before_the_cutoff() {
    let mut rig = ManagedRig::start().await;
    talking(&mut rig).await;
    let frame = rig.sdk.hold_next_admitted_send();
    frame.entered().await;
    let sent = rig.sdk.frames();
    let flushed = rig.sdk.watch_next_mic_flush();

    rig.send(&ManagedRig::command("leave", 2, json!({})));
    assert!(rig.ack(2).await.ok);
    // Leave can finish while the SDK is still in its first poll. Let that poll enqueue
    // only afterwards, so a flush that runs before it would leave a frame behind.
    assert_eq!(rig.exit_code().await, 0);
    frame.release();
    frame.completed().await;
    tokio::time::timeout(Duration::from_secs(1), flushed.notified())
        .await
        .expect("Leave did not flush the admitted frame");
    assert_eq!(rig.sdk.frames(), sent + 1);
    assert_eq!(rig.sdk.mic_buffered(), 0);
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_signal_while_the_talk_key_is_held_leaves_as_leave_does() {
    let mut rig = ManagedRig::start().await;
    talking(&mut rig).await;
    let signalled = Instant::now();
    rig.signal();
    gate_shut_within_its_bound(&rig, signalled).await;
    assert_eq!(rig.exit_code().await, 0);
    let last = rig.state().unwrap();
    assert_eq!(
        (last.phase, last.reason),
        (VoiceControlPhase::Stopped, Some(VoiceControlReason::Signal))
    );
    assert!(rig.mic_closed() >= 1);
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn setting_mute_or_deafen_twice_changes_nothing_the_second_time() {
    let mut rig = ManagedRig::start().await;
    rig.send_start();
    rig.ready().await;
    let states = |rig: &ManagedRig| {
        rig.read()
            .iter()
            .filter(|event| matches!(event, VoiceControlEvent::State(_)))
            .count()
    };
    rig.send(&ManagedRig::command("set_mute", 2, json!({"muted": true})));
    assert!(rig.ack(2).await.ok);
    assert!(rig.state().unwrap().muted);
    let after_one = states(&rig);
    rig.send(&ManagedRig::command("set_mute", 3, json!({"muted": true})));
    assert!(rig.ack(3).await.ok);
    assert_eq!(states(&rig), after_one, "a second set_mute wrote a state");
    // Unmuted already? Then not deafened changes nothing either.
    rig.send(&ManagedRig::command(
        "set_deafen",
        4,
        json!({"deafened": false}),
    ));
    assert!(rig.ack(4).await.ok);
    assert_eq!(states(&rig), after_one);
    // Deafened and undeafened: the mute stays as it was (UX-11).
    rig.send(&ManagedRig::command(
        "set_deafen",
        5,
        json!({"deafened": true}),
    ));
    rig.ack(5).await;
    rig.send(&ManagedRig::command(
        "set_deafen",
        6,
        json!({"deafened": false}),
    ));
    rig.ack(6).await;
    let state = rig.state().unwrap();
    assert!(state.muted && !state.deafened);
    // The mute key toggles the same machine; a set_mute that agrees with it then changes
    // nothing, and one that does not, does.
    rig.strike_mute();
    rig.until("unmuted by the key", |rig| !rig.state().unwrap().muted)
        .await;
    let after_key = states(&rig);
    rig.send(&ManagedRig::command("set_mute", 7, json!({"muted": false})));
    assert!(rig.ack(7).await.ok);
    assert_eq!(states(&rig), after_key);

    // Nothing a command did opened the gate.
    assert_eq!(rig.sdk.frames(), 0);
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn malformed_and_oversized_lines_after_the_start_fail_the_session_and_close_capture() {
    let long = std::fs::read(fixtures().join("lines/command-too-long.txt")).unwrap();
    // The longest line there is: the fixture's get_state, with an id after the start's,
    // still exactly at the limit.
    let at_limit =
        String::from_utf8(std::fs::read(fixtures().join("lines/command-at-limit.txt")).unwrap())
            .unwrap()
            .replacen("\"id\":1,", "\"id\":2,", 1)
            .into_bytes();
    assert_eq!(
        at_limit.len(),
        conch_voice_api::VOICE_CONTROL_MAX_LINE_BYTES
    );
    for (line, code) in [
        (b"{\"schema\":".to_vec(), VoiceControlErrorCode::Malformed),
        (b"down".to_vec(), VoiceControlErrorCode::Malformed),
        (long.clone(), VoiceControlErrorCode::TooLong),
        (vec![b'x'; 64 * 1024], VoiceControlErrorCode::TooLong),
        (
            br#"{"schema":"conch.voice_control.v2","kind":"leave","id":9}"#.to_vec(),
            VoiceControlErrorCode::UnknownSchema,
        ),
        (
            br#"{"schema":"conch.voice_control.v1","kind":"leave"}"#.to_vec(),
            VoiceControlErrorCode::Invalid,
        ),
        (
            br#"{"schema":"conch.voice_control.v1","kind":"get_state","id":1}"#.to_vec(),
            VoiceControlErrorCode::IdNotIncreasing,
        ),
    ] {
        let mut rig = ManagedRig::start().await;
        rig.send_start();
        rig.ready().await;
        // The longest line there is is read.
        rig.line(&at_limit);
        let at_limit_id = parse_command(&at_limit).unwrap().id();
        assert!(rig.ack(at_limit_id).await.ok);
        let sent = Instant::now();
        rig.line(&line);
        assert_eq!(rig.exit_code().await, 1, "{code}");
        let events = rig.read();
        // The protocol_error, and then the failed state and nothing else.
        let at = events
            .iter()
            .position(|event| matches!(event, VoiceControlEvent::ProtocolError(_)))
            .unwrap_or_else(|| panic!("{code}: no protocol_error in {events:?}"));
        assert!(matches!(&events[at], VoiceControlEvent::ProtocolError(e) if e.code == code));
        assert_eq!(at + 2, events.len(), "{code}: {events:?}");
        let last = rig.state().unwrap();
        assert_eq!(
            (last.phase, last.reason),
            (
                VoiceControlPhase::Failed,
                Some(VoiceControlReason::ProtocolError)
            )
        );
        // The helper ends having asked for both to close, and they close a moment later,
        // within the bound that leaving has.
        let capture = Duration::from_millis(conch_voice_api::VOICE_CONTROL_CAPTURE_STOP_MS);
        within(capture, sent, || rig.mic_closed() >= 1).await;
        within(capture, sent, || rig.sink_closed() >= 1).await;
        assert_eq!(rig.mic_closed(), 1, "{code}: capture was not closed");
        assert_eq!(rig.sink_closed(), 1, "{code}: playback was not stopped");
    }
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_version_mismatch_or_a_bad_first_command_exits_having_captured_nothing() {
    // The owner reads the hello, speaks no version of it, and closes standard input.
    let mut rig = ManagedRig::start().await;
    rig.until("the hello", |rig| !rig.read().is_empty()).await;
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
    assert_eq!(rig.lines().len(), 1, "nothing after the hello");

    for first in [
        json!({"schema": "conch.voice_control.v1", "kind": "get_state", "id": 1}),
        json!({"schema": "conch.voice_control.v1", "kind": "press", "id": 1}),
        json!({"schema": "conch.voice_control.v1", "kind": "start", "id": 1}),
        json!("start"),
    ] {
        let mut rig = ManagedRig::start().await;
        rig.send(&first);
        assert_eq!(rig.exit_code().await, 1, "{first}");
        assert_eq!(rig.mic_opened(), 0);
        assert!(
            rig.conchd.requests().is_empty(),
            "{first}: conchd was asked"
        );
        let events = rig.read();
        assert_eq!(events.len(), 3, "hello, protocol_error, failed: {events:?}");
    }
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_last_line_with_no_line_feed_is_not_acted_on() {
    // A whole start, but for its line feed, and then the end of the pipe: the helper,
    // never started, exits 0 having written nothing but its hello and asked nothing.
    let mut rig = ManagedRig::start().await;
    rig.write_partial(rig.start_command().to_string().as_bytes());
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
    assert_eq!(rig.lines().len(), 1, "only the hello");
    assert!(rig.conchd.requests().is_empty());
    assert_eq!(rig.mic_opened(), 0);
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn commands_while_starting_are_answered_and_the_mute_carries_into_the_session() {
    let conchd = Stub::start().await;
    let held = Arc::new(Notify::new());
    conchd.next_whoami(Reply::Held(Arc::clone(&held), Box::new(whoami(7))));
    let mut rig = ManagedRig::start_with(conchd, ManagedSetup::default(), |_| {}).await;
    rig.send_start();
    assert!(rig.ack(1).await.ok);
    rig.until("whoami asked", |rig| rig.conchd.whoami_requests() == 1)
        .await;
    rig.send(&ManagedRig::command("set_mute", 2, json!({"muted": true})));
    assert!(rig.ack(2).await.ok);
    let starting = rig.state().unwrap();
    assert_eq!(starting.phase, VoiceControlPhase::Starting);
    assert!(starting.muted);
    rig.send(&ManagedRig::command("get_state", 3, json!({})));
    assert!(rig.ack(3).await.ok);
    // Nothing is opened while starting.
    assert_eq!(rig.mic_opened(), 0);
    assert_eq!(rig.conchd.session_requests(), 0);

    held.notify_one();
    rig.joined().await;
    let state = rig.state().unwrap();
    assert!(state.muted, "{state:?}");
    rig.send(&ManagedRig::command("leave", 4, json!({})));
    assert_eq!(rig.exit_code().await, 0);
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn leave_or_the_owner_going_while_starting_stops_before_anything_is_opened() {
    for leave in [true, false] {
        let conchd = Stub::start().await;
        let held = Arc::new(Notify::new());
        conchd.next_whoami(Reply::Held(Arc::clone(&held), Box::new(whoami(7))));
        let mut rig = ManagedRig::start_with(conchd, ManagedSetup::default(), |_| {}).await;
        rig.send_start();
        rig.until("whoami asked", |rig| rig.conchd.whoami_requests() == 1)
            .await;
        let reason = if leave {
            rig.send(&ManagedRig::command("leave", 2, json!({})));
            VoiceControlReason::Left
        } else {
            rig.close();
            VoiceControlReason::OwnerLost
        };
        assert_eq!(rig.exit_code().await, 0);
        let states: Vec<_> = rig
            .read()
            .into_iter()
            .filter_map(|event| match event {
                VoiceControlEvent::State(s) => Some((s.phase, s.reason)),
                _ => None,
            })
            .collect();
        assert_eq!(
            states,
            [
                (VoiceControlPhase::Starting, None),
                (VoiceControlPhase::Stopping, Some(reason)),
                (VoiceControlPhase::Stopped, Some(reason)),
            ]
        );
        assert_eq!(rig.mic_opened(), 0);
        assert_eq!(rig.conchd.session_requests(), 0);
        assert!(rig.sdk.calls().is_empty());
        held.notify_one();
    }
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn no_start_in_time_fails_with_start_timeout() {
    let setup = ManagedSetup {
        start_timeout: Duration::from_millis(100),
        ..ManagedSetup::default()
    };
    let mut rig = ManagedRig::start_with(Stub::start().await, setup, |_| {}).await;
    assert_eq!(rig.exit_code().await, 1);
    let last = rig.state().unwrap();
    assert_eq!(
        (last.phase, last.reason),
        (
            VoiceControlPhase::Failed,
            Some(VoiceControlReason::StartTimeout)
        )
    );
    assert!(rig.conchd.requests().is_empty());
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn the_login_comes_from_where_the_start_says_and_nowhere_else() {
    // (how the login is kept, credential named, the reason it fails with, if it does)
    let cases = [
        (Login::Stored, "stored", None),
        (Login::Env, "env", None),
        (
            Login::Both,
            "stored",
            Some(VoiceControlReason::BadEnvironment),
        ),
        (Login::Both, "env", None),
        // CONCH_TOKEN is set: not the login the owner meant.
        (
            Login::Env,
            "stored",
            Some(VoiceControlReason::BadEnvironment),
        ),
        (Login::Stored, "env", Some(VoiceControlReason::NotSignedIn)),
        (
            Login::Nowhere,
            "stored",
            Some(VoiceControlReason::NotSignedIn),
        ),
    ];
    for (login, credential, fails) in cases {
        // F13 refuses every Windows stored start, even if CONCH_TOKEN is also set.
        #[cfg(windows)]
        let fails = if credential == "stored" {
            Some(VoiceControlReason::NotSignedIn)
        } else {
            fails
        };
        let setup = ManagedSetup {
            login,
            ..ManagedSetup::default()
        };
        let mut rig = ManagedRig::start_with(Stub::start().await, setup, |_| {}).await;
        let mut start = rig.start_command();
        start["credential"] = json!(credential);
        rig.send(&start);
        match fails {
            None => {
                rig.ready().await;
                rig.close();
                assert_eq!(rig.exit_code().await, 0, "{login:?} {credential}");
            }
            Some(reason) => {
                assert_eq!(rig.exit_code().await, 1, "{login:?} {credential}");
                let last = rig.state().unwrap();
                assert_eq!(
                    (last.phase, last.reason),
                    (VoiceControlPhase::Failed, Some(reason)),
                    "{login:?} {credential}"
                );
                assert_eq!(rig.conchd.session_requests(), 0);
                assert_eq!(rig.mic_opened(), 0);
            }
        }
    }
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn whoami_decides_before_anything_is_opened() {
    let cases = [
        (whoami(8), VoiceControlReason::IdentityMismatch),
        (
            Reply::Json(
                200,
                json!({"id": 7, "kind": "agent", "name": "bot", "role": "member"}).to_string(),
            ),
            VoiceControlReason::NotAPerson,
        ),
        (
            Reply::Json(
                200,
                json!({"id": 7, "kind": "human", "name": "x", "role": "member", "voice_allowed": false})
                    .to_string(),
            ),
            VoiceControlReason::VoiceNotAllowed,
        ),
        (Reply::error(401, "unauthorized"), VoiceControlReason::NotSignedIn),
        (Reply::Empty(502), VoiceControlReason::ServerUnreachable),
    ];
    for (reply, reason) in cases {
        let conchd = Stub::start().await;
        conchd.next_whoami(reply);
        let mut rig = ManagedRig::start_with(conchd, ManagedSetup::default(), |_| {}).await;
        rig.send_start();
        assert_eq!(rig.exit_code().await, 1, "{reason}");
        let last = rig.state().unwrap();
        assert_eq!(
            (last.phase, last.reason),
            (VoiceControlPhase::Failed, Some(reason))
        );
        assert_eq!(rig.conchd.session_requests(), 0, "{reason}");
        assert_eq!(rig.mic_opened(), 0, "{reason}");
        assert_eq!(rig.sink_closed(), 0, "{reason}: the speakers were opened");
    }
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn without_a_key_device_hold_to_talk_is_not_configured_and_the_rest_works() {
    let setup = ManagedSetup {
        voice_toml: None,
        keyboard: false,
        ..ManagedSetup::default()
    };
    let mut rig = ManagedRig::start_with(Stub::start().await, setup, |_| {}).await;
    rig.send_start();
    rig.until("connected", |rig| {
        rig.state()
            .is_some_and(|s| s.phase == VoiceControlPhase::Connected)
    })
    .await;
    let state = rig.state().unwrap();
    assert_eq!(state.ptt.as_str(), "not_configured");
    assert_eq!(state.capture.as_str(), "on");
    rig.send(&ManagedRig::command(
        "set_deafen",
        2,
        json!({"deafened": true}),
    ));
    assert!(rig.ack(2).await.ok);
    assert!(rig.state().unwrap().deafened);
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_slow_owner_loses_events_sees_the_gap_and_resynchronises() {
    let mut rig = ManagedRig::start().await;
    rig.send_start();
    rig.ready().await;
    let base = rig.read().last().unwrap().seq();
    let strikes = rig.overflow_events().await;
    rig.reader.stop(false);

    // The owner first drains the transport's buffers, the event in the helper writer's
    // hands and a full queue. Only then does it ask, as `conch` asks once it has read an
    // event after the gap. (Asked sooner, the answer waits behind the full queue and still
    // comes: the test after this one.)
    rig.until("the events held for the owner", |rig| {
        rig.read().iter().filter(|event| event.seq() > base).count()
            > VOICE_CONTROL_EVENT_QUEUE_LINES
    })
    .await;

    // Then it asks for the state, whose seq shows the gap, until the answer comes after
    // every strike: then it is the whole state, unmuted after an even number.
    let mut id = 2;
    let resynced = loop {
        rig.send(&ManagedRig::command("get_state", id, json!({})));
        let ack = rig.ack(id).await;
        assert!(ack.ok);
        let events = rig.read();
        let at = events
            .iter()
            .position(|event| matches!(event, VoiceControlEvent::Ack(a) if a.id == id))
            .unwrap();
        let state = match &events[at - 1] {
            VoiceControlEvent::State(state) => state.clone(),
            other => panic!("get_state answered without a state just before: {other:?}"),
        };
        if state.seq > base + strikes {
            break state;
        }
        id += 1;
        tokio::time::sleep(Duration::from_millis(20)).await;
    };
    assert!(!resynced.muted);
    let seqs: Vec<i64> = rig.read().iter().map(VoiceControlEvent::seq).collect();
    assert!(
        seqs.windows(2).all(|pair| pair[1] > pair[0]),
        "seq repeats or goes back"
    );
    assert!(
        seqs.windows(2).any(|pair| pair[1] > pair[0] + 1),
        "no gap: nothing was dropped"
    );
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
}

/// Commands read while the owner is not reading and the queue is full are still answered,
/// each exactly once and in order, once the owner reads again: an ack, and the state that
/// answers `get_state`, are never dropped (§5, rules 8 and 10; #571).
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn commands_sent_to_an_owner_that_is_not_reading_are_answered_once_it_reads() {
    let mut rig = ManagedRig::start().await;
    rig.send_start();
    rig.ready().await;
    let track_muted = rig.sdk.count(Call::Mute);
    let strikes = rig.overflow_events().await + 1;
    // Odd, so that the final strike mutes and the SDK proves it was processed.
    rig.strike_mute();
    rig.until("every strike taken", |rig| {
        rig.sdk.count(Call::Mute) >= track_muted + (strikes as usize).div_ceil(2)
    })
    .await;

    // Still not reading, the owner asks for the state, unmutes, and mutes again. The last
    // mutes the track: by then the session loop has answered the two before it, with the
    // queue as full as the strikes left it.
    rig.send(&ManagedRig::command("get_state", 2, json!({})));
    rig.send(&ManagedRig::command("set_mute", 3, json!({"muted": false})));
    rig.send(&ManagedRig::command("set_mute", 4, json!({"muted": true})));
    rig.until("the last command taken", |rig| {
        rig.sdk.count(Call::Mute) > track_muted + (strikes as usize).div_ceil(2)
    })
    .await;
    rig.reader.stop(false);

    rig.ack(4).await;
    let events = rig.read();
    let acks: Vec<(i64, bool)> = events
        .iter()
        .filter_map(|event| match event {
            VoiceControlEvent::Ack(ack) if ack.id > 1 => Some((ack.id, ack.ok)),
            _ => None,
        })
        .collect();
    assert_eq!(
        acks,
        [(2, true), (3, true), (4, true)],
        "each answered once"
    );
    // get_state is answered by a state and then its ack, whatever the queue held: the
    // state as every strike left it, muted after an odd number.
    let at = events
        .iter()
        .position(|event| matches!(event, VoiceControlEvent::Ack(a) if a.id == 2))
        .unwrap();
    let VoiceControlEvent::State(answer) = &events[at - 1] else {
        panic!("get_state answered without a state just before: {events:?}");
    };
    assert_eq!(answer.seq + 1, events[at].seq(), "the state, then the ack");
    assert!(answer.muted, "{answer:?}");
    // Seq only rises, and what was dropped still shows as a gap, before the answers.
    let seqs: Vec<i64> = events.iter().map(VoiceControlEvent::seq).collect();
    assert!(
        seqs.windows(2).all(|pair| pair[1] > pair[0]),
        "seq repeats or goes back: {seqs:?}"
    );
    assert!(
        seqs[..at].windows(2).any(|pair| pair[1] > pair[0] + 1),
        "no gap before the answers: nothing was dropped"
    );
    // And the session goes on: the state after the last command is muted.
    rig.send(&ManagedRig::command("get_state", 5, json!({})));
    assert!(rig.ack(5).await.ok);
    assert!(rig.state().unwrap().muted);
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
}

/// The lines that follow the start in one write are read with it; each is answered, in
/// order, however the start and they are taken from the reader.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_start_and_the_commands_written_with_it_are_all_answered_in_order() {
    for _ in 0..20 {
        let mut rig = ManagedRig::start().await;
        let mut written = rig.start_command().to_string();
        for command in [
            ManagedRig::command("set_mute", 2, json!({"muted": true})),
            ManagedRig::command("get_state", 3, json!({})),
            ManagedRig::command("set_deafen", 4, json!({"deafened": true})),
        ] {
            written.push('\n');
            written.push_str(&command.to_string());
        }
        written.push('\n');
        rig.write_partial(written.as_bytes());
        rig.ack(4).await;
        let acks: Vec<(i64, bool)> = rig
            .read()
            .into_iter()
            .filter_map(|event| match event {
                VoiceControlEvent::Ack(ack) => Some((ack.id, ack.ok)),
                _ => None,
            })
            .collect();
        assert_eq!(acks, [(1, true), (2, true), (3, true), (4, true)]);
        rig.joined().await;
        let state = rig.state().unwrap();
        assert!(state.muted && state.deafened, "{state:?}");
        rig.close();
        assert_eq!(rig.exit_code().await, 0);
    }
}

/// A leave, or a line that cannot be acted on, written with the start is not lost: the
/// helper ends as it asks, with a final state, and a command after the leave is answered.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_leave_or_a_bad_line_written_with_the_start_ends_the_helper_as_it_asks() {
    for _ in 0..10 {
        let mut rig = ManagedRig::start().await;
        let written = format!(
            "{}\n{}\n{}\n",
            rig.start_command(),
            ManagedRig::command("leave", 2, json!({})),
            ManagedRig::command("set_mute", 3, json!({"muted": true})),
        );
        rig.write_partial(written.as_bytes());
        assert_eq!(rig.exit_code().await, 0);
        assert!(rig.ack(2).await.ok);
        assert_eq!(
            rig.ack(3).await.error,
            Some(VoiceControlErrorCode::Stopping)
        );
        let last = rig.state().unwrap();
        assert_eq!(
            (last.phase, last.reason),
            (VoiceControlPhase::Stopped, Some(VoiceControlReason::Left))
        );
        assert_eq!(rig.mic_opened(), 0);

        let mut rig = ManagedRig::start().await;
        let written = format!("{}\nleave\n", rig.start_command());
        rig.write_partial(written.as_bytes());
        assert_eq!(rig.exit_code().await, 1);
        let events = rig.read();
        let at = events
            .iter()
            .position(|event| matches!(event, VoiceControlEvent::ProtocolError(_)))
            .unwrap_or_else(|| panic!("no protocol_error: {events:?}"));
        assert_eq!(at + 2, events.len(), "{events:?}");
        let last = rig.state().unwrap();
        assert_eq!(
            (last.phase, last.reason),
            (
                VoiceControlPhase::Failed,
                Some(VoiceControlReason::ProtocolError)
            ),
            "{events:?}"
        );
    }
}

/// An invite that withheld voice: a managed owner is told voice_not_allowed, and `join`'s
/// output is what it was before managed mode existed.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_withheld_voice_is_named_to_the_owner_and_join_says_what_it_always_said() {
    let conchd = Stub::start().await;
    conchd.next_session(Reply::error(403, "voice_not_allowed"));
    let mut rig = ManagedRig::start_with(conchd, ManagedSetup::default(), |_| {}).await;
    rig.send_start();
    assert_eq!(rig.exit_code().await, 1);
    let last = rig.state().unwrap();
    assert_eq!(
        (last.phase, last.reason),
        (
            VoiceControlPhase::Failed,
            Some(VoiceControlReason::VoiceNotAllowed)
        )
    );

    let conchd = Stub::start().await;
    conchd.next_session(Reply::error(403, "voice_not_allowed"));
    let rig = support::Rig::start_with(conchd, support::Setup::default(), |_| {}).await;
    let (result, ended) = rig.ended().await;
    assert_eq!(
        result.unwrap_err().to_string(),
        "voice is for people: this login is not a person's"
    );
    let written = ended.out.text();
    let stopped = written
        .lines()
        .map(|line| serde_json::from_str::<Value>(line).unwrap())
        .find(|event| event["event"] == "connection" && event["state"] == "stopped")
        .unwrap_or_else(|| panic!("no stop in {written}"));
    assert_eq!(
        stopped,
        json!({
            "event": "connection",
            "state": "stopped",
            "reason": "voice is for people: this login is not a person's",
        })
    );
    assert!(!written.contains("voice_not_allowed"), "{written}");
}

/// Issue #1457: conchd closes a kicked member's presence socket 1008 `voice_removed`
/// (#1409), and the helper stops by its policy. A v2 owner is told why, in the protocol's
/// own word, and never internal_error; a v1 owner, whose vocabulary is the one v1 was
/// published with, is told internal_error as before, and never reads the new word. Either
/// way the helper exits 1 and asks conchd for no second session.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn removed_from_voice_is_named_to_a_v2_owner_and_a_v1_owner_is_told_what_it_always_was() {
    for v2 in [true, false] {
        let mut rig = ManagedRig::start().await;
        if v2 {
            rig.send_start_v2();
            rig.ready_v2().await;
        } else {
            rig.send_start();
            rig.ready().await;
        }
        rig.until("the presence socket", |rig| {
            rig.conchd.presence_sockets() == 1
        })
        .await;
        rig.conchd.close_presence(1008, "voice_removed");
        assert_eq!(rig.exit_code().await, 1, "v2: {v2}");
        assert_eq!(
            rig.conchd.session_requests(),
            1,
            "it does not go back for a session: conchd would grant one"
        );

        // Every state after connected, as (phase, reason): stopping at most, then failed.
        let after: Vec<(VoiceControlPhase, Option<VoiceControlReason>)> = if v2 {
            // Read by v2's reader, whose Validate is Go's.
            let states = rig.states_v2();
            states
                .iter()
                .skip_while(|state| state.phase != VoiceControlPhase::Connected)
                .filter(|state| state.phase != VoiceControlPhase::Connected)
                .map(|state| (state.phase, state.reason))
                .collect()
        } else {
            // Read by v1's reader, which refuses a state with voice_removed.
            rig.read()
                .iter()
                .filter_map(phase_of)
                .skip_while(|(phase, _)| *phase != VoiceControlPhase::Connected)
                .filter(|(phase, _)| *phase != VoiceControlPhase::Connected)
                .collect()
        };
        let want = if v2 {
            VoiceControlReason::VoiceRemoved
        } else {
            VoiceControlReason::InternalError
        };
        assert_eq!(
            after.last(),
            Some(&(VoiceControlPhase::Failed, Some(want))),
            "v2: {v2}: {after:?}"
        );
        for (phase, reason) in &after {
            assert!(
                matches!(
                    phase,
                    VoiceControlPhase::Stopping | VoiceControlPhase::Failed
                ),
                "v2: {v2}: {after:?}"
            );
            assert_eq!(*reason, Some(want), "v2: {v2}: {after:?}");
        }
        let lines = rig.lines();
        assert_eq!(
            lines.iter().any(|line| line.contains("voice_removed")),
            v2,
            "{lines:?}"
        );
        if v2 {
            // The last state is the golden one, but for what this session's own were.
            let last: Value = serde_json::from_str(lines.last().unwrap()).unwrap();
            let golden = fixture_v2("event-state-failed-voice-removed.json");
            for field in [
                "schema", "kind", "phase", "reason", "capture", "playback", "blocked",
            ] {
                assert_eq!(last[field], golden[field], "{field}");
            }
        }
    }
}

// ------------------------------------------------------------------ the open microphone

/// What the helper logs, from the moment the first test that reads it asks. The log is the
/// process's, so it holds the records of whatever tests run at the same time: a test that
/// reads it looks only for a line that no other test can cause.
fn helper_log() -> &'static Captured {
    use conch_voice::logger::Logger;
    use conch_voice::secrets::Scrubber;
    use log::LevelFilter;
    use std::sync::OnceLock;

    static LOG: OnceLock<Captured> = OnceLock::new();
    LOG.get_or_init(|| {
        let captured = Captured::default();
        let logger = Logger::new(
            LevelFilter::Warn,
            Box::new(captured.clone()),
            Scrubber::new(),
        );
        log::set_logger(Box::leak(Box::new(logger))).unwrap();
        log::set_max_level(LevelFilter::Warn);
        captured
    })
}

/// Log records, as they were written.
#[derive(Clone, Default)]
struct Captured(Arc<std::sync::Mutex<Vec<u8>>>);

impl Captured {
    fn text(&self) -> String {
        String::from_utf8_lossy(&self.0.lock().unwrap()).into_owned()
    }
}

impl std::io::Write for Captured {
    fn write(&mut self, bytes: &[u8]) -> std::io::Result<usize> {
        self.0.lock().unwrap().extend_from_slice(bytes);
        Ok(bytes.len())
    }

    fn flush(&mut self) -> std::io::Result<()> {
        Ok(())
    }
}

/// A managed helper speaks only `conch.voice_control.v1`, whose state cannot say "open
/// microphone": with `talk_mode = "open"` in `voice.toml` it runs push-to-talk, and says
/// so in one log line (`docs/design/tui-voice.md` §20.6). The talk key transmits, as it
/// would not in open mode.
#[tokio::test]
async fn a_v1_helper_with_open_mode_configured_runs_push_to_talk_and_logs_one_line() {
    use conch_voice::managed::V1_PUSH_TO_TALK;

    let log = helper_log();
    let setup = ManagedSetup {
        voice_toml: Some(format!(
            "{}talk_mode = \"open\"\n",
            support::managed::KEYS_TOML
        )),
        ..ManagedSetup::default()
    };
    let mut rig = ManagedRig::start_with(Stub::start().await, setup, |_| {}).await;
    rig.send_start();
    rig.ready().await;
    tokio::time::sleep(Duration::from_millis(100)).await;
    assert_eq!(rig.sdk.frames(), 0, "nothing transmits by itself");

    // The talk key, which open mode would ignore, transmits.
    rig.press_talk();
    rig.transmitting().await;
    let before = rig.sdk.frames();
    rig.until("audio reaching the track", |rig| {
        rig.sdk.frames() > before + 3
    })
    .await;
    rig.release_talk();
    rig.until("the press over", |rig| {
        rig.state().is_some_and(|state| !state.transmitting)
    })
    .await;
    assert_eq!(rig.sdk.frames_while_muted(), 0);

    let written = log.text();
    assert_eq!(
        written.matches(V1_PUSH_TO_TALK).count(),
        1,
        "one line, once:\n{written}"
    );
}

// ------------------------------------------------------------- conch.voice_control.v2

/// `pkg/schema/testdata/voice-control-v2`, read in place.
fn fixtures_v2() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("../../pkg/schema/testdata/voice-control-v2")
}

fn fixture_v2(name: &str) -> Value {
    let path = fixtures_v2().join(name);
    let text = std::fs::read_to_string(&path).unwrap_or_else(|e| panic!("{}: {e}", path.display()));
    serde_json::from_str(&text).unwrap()
}

/// A golden of `pkg/schema/testdata/voice-control-v6`, read in place.
fn fixture_v6(name: &str) -> Value {
    let path = Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../../pkg/schema/testdata/voice-control-v6")
        .join(name);
    let text = std::fs::read_to_string(&path).unwrap_or_else(|e| panic!("{}: {e}", path.display()));
    serde_json::from_str(&text).unwrap()
}

/// `open_hang_ms` in the v2 tests' `voice.toml`, the least there is, in frames: a hang of
/// quiet is waited for as frames read, so a test does not wait longer than it must.
const HANG_FRAMES: u64 = 10;

/// What the v2 tests' `voice.toml` adds to the keys of [`KEYS_TOML`]: the shortest hang.
const QUICK_HANG: &str = "open_hang_ms = 100\n";

/// A rig with microphones and speakers opened by name ([`World`]), loud from the start,
/// with `extra` added to the `[audio]` of the usual `voice.toml`.
async fn world_rig(extra: &str, arrange: impl FnOnce(&World)) -> (ManagedRig, World) {
    let world = World::default();
    arrange(&world);
    let setup = ManagedSetup {
        voice_toml: Some(format!("{KEYS_TOML}{QUICK_HANG}{extra}")),
        world: Some(world.clone()),
        ..ManagedSetup::default()
    };
    let rig = ManagedRig::start_with(Stub::start().await, setup, |_| {}).await;
    (rig, world)
}

/// Every line the helper wrote, read by the reader of the owner's version (the hello by
/// v1's), as the JSON it is. A line that reader refuses fails the test: Go's readers, and
/// their `Validate`, are the specification of the owner's reading.
fn helper_values(rig: &ManagedRig, version: Option<Version>) -> Vec<Value> {
    rig.lines()
        .iter()
        .enumerate()
        .map(|(at, line)| {
            let read = match (at, version) {
                (0, _) | (_, None | Some(Version::V1)) => parse_event(line.as_bytes()).map(|_| ()),
                (_, Some(Version::V2)) => parse_event_v2(line.as_bytes()).map(|_| ()),
                (_, Some(Version::V3)) => parse_event_v3(line.as_bytes()).map(|_| ()),
                (_, Some(Version::V4 | Version::V5 | Version::V6)) => {
                    panic!("unexpected transcript of v4 or later")
                }
            };
            read.unwrap_or_else(|refusal| panic!("the owner refuses {line}: {refusal}"));
            serde_json::from_str(line).unwrap()
        })
        .collect()
}

/// One step of what happened in a v2 session, in the order the owner saw it.
#[derive(Debug, Clone)]
enum Step {
    Owner(String),
    Close,
    Signal,
    Helper(Value),
}

/// What a transcript's helper step needs done to the world first: what its state shows
/// happened there.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Act {
    /// The talk key released, if held, and pressed: a fresh press.
    Press,
    Release,
    /// Quiet for longer than the hang, then sound: an onset.
    Onset,
    Quiet,
    /// This device is there now.
    Plug(&'static str),
    /// The keyboard is unplugged, and plugged in again.
    KeyboardGone,
    KeyboardBack,
}

async fn act(rig: &mut ManagedRig, world: Option<&World>, act: Act) {
    let world = || world.expect("the transcript needs a world");
    match act {
        Act::Press => {
            rig.ready_v2().await;
            rig.release_talk();
            rig.press_talk();
        }
        Act::Release => rig.release_talk(),
        Act::Onset => {
            world().loud(false);
            world().frames_pass(HANG_FRAMES + 10).await;
            world().loud(true);
        }
        Act::Quiet => world().loud(false),
        Act::Plug(name) => world().plug(name),
        Act::KeyboardGone => rig.unplug_keyboard(),
        Act::KeyboardBack => rig.plug_keyboard(),
    }
}

/// The block reasons of a state, but `no_microphone`, which a microphone switch may pass
/// through (below).
fn blocks_but_the_microphone(state: &Value) -> Vec<Value> {
    state["blocked"]
        .as_array()
        .unwrap()
        .iter()
        .filter(|block| *block != "no_microphone")
        .cloned()
        .collect()
}

/// Whether the helper's event is the one a transcript's step shows: by kind, phase and
/// reason, and for a state by every field the step has, with one allowance: the design
/// leaves it to the helper whether capture passes through `unavailable` (with
/// `no_microphone`) while a switch moves it to another microphone (§20.5), and this helper
/// does until the new one has given a frame. While a switch the owner asked for is moving
/// it (`moving`), a step that shows `capture: on` therefore also matches `unavailable`; one
/// that shows `unavailable` matches only that, and outside a switch capture is exact.
fn matches_v2(event: &Value, want: &Value, moving: bool) -> bool {
    if event["kind"] != want["kind"] {
        return false;
    }
    let same = |field: &str| event.get(field) == want.get(field);
    match want["kind"].as_str().unwrap() {
        "hello" => true,
        "ack" => same("id") && same("ok") && same("error"),
        "protocol_error" => same("code"),
        "state" => {
            let shown = ["playback", "talk_mode"]
                .into_iter()
                .all(|field| want.get(field).is_none() || same(field));
            let capture = same("capture")
                || (moving && want["capture"] == "on" && event["capture"] == "unavailable");
            shown
                && capture
                && [
                    "phase",
                    "reason",
                    "transmitting",
                    "muted",
                    "deafened",
                    "ptt",
                    "ptt_problem",
                ]
                .into_iter()
                .all(same)
                && blocks_but_the_microphone(event) == blocks_but_the_microphone(want)
        }
        other => panic!("a step of kind {other}"),
    }
}

/// What tells two states apart for the driver: a state the helper writes between two steps
/// must repeat these of the last one matched (it may differ in capture, while a switch moves
/// it, in `retry_in_ms` and the like), so that a transmission a transcript does not show,
/// or a change of phase or mode, fails the run.
fn state_key(event: &Value) -> Option<[Value; 4]> {
    (event["kind"] == "state").then(|| {
        [
            event["phase"].clone(),
            event.get("reason").cloned().unwrap_or(Value::Null),
            event["transmitting"].clone(),
            event.get("talk_mode").cloned().unwrap_or(Value::Null),
        ]
    })
}

/// Plays a v2 transcript's owner side against `rig`, doing to the world before each helper
/// step what `acts` says for that step's seq, and waits for each helper step in what the
/// helper writes, read by the owner's reader. Returns the log and the exit code.
async fn drive_v2(
    rig: &mut ManagedRig,
    world: Option<&World>,
    name: &str,
    acts: &[(i64, Act)],
) -> (Vec<Step>, i32) {
    let doc = fixture_v2(name);
    let steps = doc["steps"].as_array().unwrap().clone();
    let mut log = Vec::new();
    let mut version = None;
    let mut cursor = 0;
    let mut last_state = None;
    // From a switch of microphone until a state shows it capturing.
    let mut moving = false;
    for step in &steps {
        if step["from"] == "owner" {
            if step["close"] == "stdin" {
                rig.close();
                log.push(Step::Close);
            } else if step["signal"].is_string() {
                rig.signal();
                log.push(Step::Signal);
            } else {
                let mut message = step["message"].clone();
                if message["kind"] == "start" {
                    message["server"] = json!(rig.conchd.url());
                    // F13: Windows owners pass the login in the environment.
                    #[cfg(windows)]
                    {
                        message["credential"] = json!("env");
                    }
                    if version.is_none() {
                        version = Some(match message["schema"].as_str() {
                            Some("conch.voice_control.v2") => Version::V2,
                            _ => Version::V1,
                        });
                    }
                }
                if message["kind"] == "set_devices" && message.get("input").is_some() {
                    moving = true;
                }
                let line = message.to_string();
                rig.line(line.as_bytes());
                log.push(Step::Owner(line));
            }
            continue;
        }
        if let Some(code) = step["exit"].as_i64() {
            let exit = rig.exit_code().await;
            let events = helper_values(rig, version);
            for event in &events[cursor..] {
                assert!(
                    state_key(event).is_some() && state_key(event) == last_state,
                    "{name}: written after the last step: {event}"
                );
                log.push(Step::Helper(event.clone()));
            }
            assert_eq!(i64::from(exit), code, "{name}: exit\n{}", rig.events.text());
            return (log, exit);
        }
        let want = &step["message"];
        if let Some(seq) = want["seq"].as_i64() {
            for (at, what) in acts {
                if *at == seq {
                    act(rig, world, *what).await;
                }
            }
        }
        let deadline = Instant::now() + Duration::from_secs(20);
        let found = loop {
            let events = helper_values(rig, version);
            let mut found = None;
            for (k, event) in events.iter().enumerate().skip(cursor) {
                if matches_v2(event, want, moving) {
                    found = Some((k, events.clone()));
                    break;
                }
                assert!(
                    state_key(event).is_some() && state_key(event) == last_state,
                    "{name}: wanted {want}, the helper wrote {event}\n{}",
                    rig.events.text()
                );
            }
            if let Some(found) = found {
                break found;
            }
            assert!(
                Instant::now() < deadline,
                "{name}: timed out waiting for {want}\n{}",
                rig.events.text()
            );
            tokio::time::sleep(Duration::from_millis(2)).await;
        };
        let (at, events) = found;
        for event in &events[cursor..=at] {
            log.push(Step::Helper(event.clone()));
        }
        if let Some(key) = state_key(&events[at]) {
            last_state = Some(key);
        }
        if events[at]["capture"] == "on" {
            moving = false;
        }
        cursor = at + 1;
    }
    panic!("{name} has no exit step");
}

/// One of the owner's lines, as the helper reads it: with the reader of the version the
/// session speaks, or for the first line, the one the line names.
struct Read {
    kind: Option<VoiceControlCommandKind>,
    id: Option<i64>,
    refusal: Option<VoiceControlErrorCode>,
}

fn read_owner_line(line: &str, version: Option<Version>) -> Read {
    let v1 = |line: &str| match parse_command(line.as_bytes()) {
        Ok(command) => Read {
            kind: Some(command.kind()),
            id: Some(command.id()),
            refusal: None,
        },
        Err(refusal) => Read {
            kind: None,
            id: refusal.id,
            refusal: Some(refusal.code),
        },
    };
    let v2 = |line: &str| match parse_command_v2(line.as_bytes()) {
        Ok(command) => Read {
            kind: Some(command.kind()),
            id: Some(command.id()),
            refusal: None,
        },
        Err(refusal) => Read {
            kind: None,
            id: refusal.id,
            refusal: Some(refusal.code),
        },
    };
    match version {
        Some(Version::V1) => v1(line),
        Some(Version::V2) => v2(line),
        // The v3 transcripts have their own driver (`tests/share_audio.rs`): no v2
        // transcript starts a v3 session.
        Some(Version::V3 | Version::V4 | Version::V5 | Version::V6) => {
            panic!("a v2 transcript started a newer session: {line}")
        }
        None => match v2(line) {
            Read {
                refusal: Some(VoiceControlErrorCode::UnknownSchema),
                ..
            } => v1(line),
            read => read,
        },
    }
}

/// A command with a usable id that has not been answered, the answer it must get when that
/// is already known, its line, and whether the latest state transmitted when it was read.
struct PendingV2 {
    id: i64,
    kind: Option<VoiceControlCommandKind>,
    refusal: Option<VoiceControlErrorCode>,
    line: Value,
    was_transmitting: bool,
}

/// The rules of §5 and v2's own, checked against what really happened: the port of the Go
/// reader's `checkVoiceControlV2Transcript`. The hello offers both versions; the start fixes
/// the version; seq may skip (events dropped for a slow owner) but never repeats or goes
/// back; a state a command changed comes before its ack, a microphone switch or a mode
/// switch during a transmission ends it before the ack, and the mode set is the one the
/// state says.
fn check_rules_v2(log: &[Step], exit: i32) {
    use VoiceControlCommandKind as Kind;
    let mut seq = 0;
    let mut last_id = 0;
    let mut version: Option<Version> = None;
    let mut hello = false;
    let (mut started, mut ended) = (false, false);
    let mut final_phase: Option<String> = None;
    let mut state: Option<Value> = None;
    let mut previous_was_state = false;
    let mut pending: VecDeque<PendingV2> = VecDeque::new();
    let mut want_protocol_error = None;
    let mut want_failed_after = false;
    let shown = || format!("{log:#?}");
    for (i, step) in log.iter().enumerate() {
        match step {
            Step::Close | Step::Signal => {}
            Step::Owner(line) => {
                assert!(hello, "step {i}: the owner wrote before the hello");
                let read = read_owner_line(line, version);
                let value: Value = serde_json::from_str(line).unwrap_or(Value::Null);
                let is_start = read.kind == Some(Kind::Start);
                if !started && !is_start {
                    want_protocol_error = Some(match read.refusal {
                        Some(code) if code.is_fatal() => code,
                        _ => VoiceControlErrorCode::NotStarted,
                    });
                    continue;
                }
                let Some(id) = read.id else {
                    want_protocol_error = read.refusal;
                    continue;
                };
                if id <= last_id {
                    want_protocol_error = Some(VoiceControlErrorCode::IdNotIncreasing);
                    continue;
                }
                last_id = id;
                let stopping = state.as_ref().is_some_and(|s| s["phase"] == "stopping");
                let refusal = match (read.refusal, read.kind) {
                    (Some(code), _) => Some(code),
                    (None, Some(Kind::Start)) if started => {
                        Some(VoiceControlErrorCode::AlreadyStarted)
                    }
                    (None, Some(Kind::Start)) => {
                        started = true;
                        version = Some(if value["schema"] == "conch.voice_control.v2" {
                            Version::V2
                        } else {
                            Version::V1
                        });
                        None
                    }
                    (
                        None,
                        Some(
                            Kind::SetMute | Kind::SetDeafen | Kind::SetDevices | Kind::SetTalkMode,
                        ),
                    ) if stopping => Some(VoiceControlErrorCode::Stopping),
                    _ => None,
                };
                pending.push_back(PendingV2 {
                    id,
                    kind: read.kind,
                    refusal,
                    line: value,
                    was_transmitting: state.as_ref().is_some_and(|s| s["transmitting"] == true),
                });
            }
            Step::Helper(event) => {
                assert!(
                    !ended,
                    "step {i}: written after the final state\n{}",
                    shown()
                );
                let this = event["seq"].as_i64().unwrap();
                assert!(this > seq, "step {i}: seq {this} after {seq}");
                seq = this;
                if !hello {
                    assert_eq!(event["kind"], "hello", "step {i}: the first event");
                    let offers: Vec<&str> = event["versions"]
                        .as_array()
                        .unwrap()
                        .iter()
                        .map(|v| v.as_str().unwrap())
                        .collect();
                    // The production hello offers all six versions. The v2 transcripts' hello line
                    // is matched by kind alone, and a v2 owner picks v2 from it all the same.
                    assert_eq!(
                        offers,
                        [
                            "conch.voice_control.v1",
                            "conch.voice_control.v2",
                            "conch.voice_control.v3",
                            "conch.voice_control.v4",
                            "conch.voice_control.v5",
                            "conch.voice_control.v6"
                        ],
                        "step {i}: the hello offers every version"
                    );
                    hello = true;
                    previous_was_state = false;
                    continue;
                }
                if want_failed_after {
                    assert!(
                        event["kind"] == "state"
                            && event["phase"] == "failed"
                            && event["reason"] == "protocol_error",
                        "step {i}: a protocol_error not followed by failed with reason \
                         protocol_error\n{}",
                        shown()
                    );
                }
                let was_state = previous_was_state;
                previous_was_state = event["kind"] == "state";
                match event["kind"].as_str().unwrap() {
                    "hello" => panic!("step {i}: a second hello"),
                    "protocol_error" => {
                        assert_eq!(
                            want_protocol_error.map(VoiceControlErrorCode::as_str),
                            event["code"].as_str(),
                            "step {i}: protocol_error\n{}",
                            shown()
                        );
                        want_protocol_error = None;
                        want_failed_after = true;
                    }
                    "state" => {
                        assert_eq!(
                            want_protocol_error, None,
                            "step {i}: a state where a protocol_error was due"
                        );
                        assert!(
                            started || want_failed_after,
                            "step {i}: a state before a start was accepted"
                        );
                        want_failed_after = false;
                        if event["phase"] == "stopped" || event["phase"] == "failed" {
                            ended = true;
                            final_phase = event["phase"].as_str().map(str::to_owned);
                        }
                        state = Some(event.clone());
                    }
                    "ack" => {
                        let next = pending.pop_front().unwrap_or_else(|| {
                            panic!(
                                "step {i}: an ack for {} that nothing asked for",
                                event["id"]
                            )
                        });
                        assert_eq!(
                            event["id"],
                            next.id,
                            "step {i}: acks out of order\n{}",
                            shown()
                        );
                        if let Some(refusal) = next.refusal {
                            assert!(
                                event["ok"] == false && event["error"] == refusal.as_str(),
                                "step {i}: {event}"
                            );
                            continue;
                        }
                        assert!(
                            event["ok"] == true,
                            "step {i}: {event} refused for no reason\n{}",
                            shown()
                        );
                        let latest = state
                            .as_ref()
                            .unwrap_or_else(|| panic!("step {i}: acknowledged before any state"));
                        let line = &next.line;
                        match next.kind {
                            Some(Kind::SetMute) => {
                                assert_eq!(latest["muted"], line["muted"], "step {i}: set_mute");
                            }
                            Some(Kind::SetDeafen) => {
                                assert_eq!(
                                    latest["deafened"], line["deafened"],
                                    "step {i}: set_deafen"
                                );
                            }
                            Some(Kind::Leave) => assert!(
                                ["stopping", "stopped", "failed"]
                                    .contains(&latest["phase"].as_str().unwrap()),
                                "step {i}: leave acknowledged in {}",
                                latest["phase"]
                            ),
                            Some(Kind::GetState) => assert!(
                                was_state,
                                "step {i}: get_state acknowledged without a state before it"
                            ),
                            Some(Kind::SetDevices) => assert!(
                                line.get("input").is_none()
                                    || !next.was_transmitting
                                    || latest["transmitting"] == false,
                                "step {i}: the microphone was switched during a transmission \
                                 and the latest state still transmits"
                            ),
                            Some(Kind::SetTalkMode) => {
                                assert_eq!(
                                    latest["talk_mode"], line["talk_mode"],
                                    "step {i}: set_talk_mode"
                                );
                                assert!(
                                    !next.was_transmitting || latest["transmitting"] == false,
                                    "step {i}: the talk mode was switched during a \
                                     transmission and the latest state still transmits"
                                );
                            }
                            _ => {}
                        }
                    }
                    _ => {}
                }
            }
        }
    }
    let want = i32::from(final_phase.as_deref() == Some("failed"));
    assert_eq!(exit, want, "exit after a final phase of {final_phase:?}");
    if started {
        assert!(ended, "a started helper exited without a final state");
    }
    assert!(
        pending.is_empty(),
        "commands never answered: {}",
        pending.len()
    );
}

/// The v2 transcripts, with the `voice.toml` each runs with beyond the keys of
/// [`KEYS_TOML`] (`None` for no key device, and the line given instead), the devices that
/// are not there when it starts, and what is done to the world before each of the helper's
/// steps, by the step's seq.
struct Transcript {
    name: &'static str,
    toml: Option<&'static str>,
    no_keys: Option<&'static str>,
    unplugged: &'static [&'static str],
    acts: &'static [(i64, Act)],
}

const USB_MIC: &str = "alsa_input.usb-Generic_USB_Audio-00.mono-fallback";
const USB_SPEAKERS: &str = "alsa_output.usb-Generic_USB_Audio-00.analog-stereo";

const TRANSCRIPTS_V2: [Transcript; 10] = [
    Transcript {
        name: "transcript-negotiation-v2-owner.json",
        toml: Some(""),
        no_keys: None,
        unplugged: &[],
        acts: &[],
    },
    // A v1 owner. (With open mode in voice.toml a v1 session is push-to-talk all the same,
    // and says so in its log: the test of that counts the line in this process's log, and
    // so is the only one here that makes it.)
    Transcript {
        name: "transcript-negotiation-v1-owner.json",
        toml: Some(""),
        no_keys: None,
        unplugged: &[],
        acts: &[],
    },
    Transcript {
        name: "transcript-version-fixed.json",
        toml: Some(""),
        no_keys: None,
        unplugged: &[],
        acts: &[],
    },
    Transcript {
        name: "transcript-refused-commands.json",
        toml: Some(""),
        no_keys: None,
        unplugged: &[],
        acts: &[],
    },
    Transcript {
        name: "transcript-microphone-switch-while-transmitting.json",
        toml: Some(""),
        no_keys: None,
        unplugged: &[],
        acts: &[(6, Act::Press), (10, Act::Press), (11, Act::Release)],
    },
    Transcript {
        name: "transcript-device-missing-after-switch.json",
        toml: Some(""),
        no_keys: None,
        unplugged: &[USB_MIC, USB_SPEAKERS],
        acts: &[(8, Act::Plug(USB_MIC)), (11, Act::Plug(USB_SPEAKERS))],
    },
    // No key device, and open mode from voice.toml; one opening may last a second.
    Transcript {
        name: "transcript-open-mode.json",
        toml: None,
        no_keys: Some(
            "[audio]\nrelease_tail_ms = 20\ntalk_mode = \"open\"\nopen_hang_ms = 100\nmax_transmit_secs = 1\n",
        ),
        unplugged: &[],
        acts: &[
            (6, Act::Onset),
            (7, Act::Quiet),
            (8, Act::Onset),
            (13, Act::Onset),
            (15, Act::Quiet),
            (16, Act::Onset),
        ],
    },
    Transcript {
        name: "transcript-mode-switch-while-transmitting.json",
        toml: Some(""),
        no_keys: None,
        unplugged: &[],
        acts: &[
            (6, Act::Press),
            (9, Act::Onset),
            (10, Act::KeyboardGone),
            (11, Act::Quiet),
            (14, Act::KeyboardBack),
            (15, Act::Press),
        ],
    },
    // No key device and push-to-talk (issue #2632): ptt is not_configured throughout and
    // nothing transmits.
    Transcript {
        name: "transcript-push-to-talk-no-key.json",
        toml: None,
        no_keys: Some("[audio]\nrelease_tail_ms = 20\n"),
        unplugged: &[],
        acts: &[],
    },
    Transcript {
        name: "transcript-open-mode-entered-loud.json",
        toml: Some(""),
        no_keys: None,
        unplugged: &[],
        acts: &[(10, Act::Onset), (15, Act::Onset), (16, Act::Quiet)],
    },
];

/// Every v2 transcript, its owner side played against the real helper with test devices,
/// gets the helper side it shows, and what the helper wrote keeps §5's rules and v2's.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn each_v2_transcript_played_by_its_owner_gets_the_helper_side_it_shows() {
    for transcript in &TRANSCRIPTS_V2 {
        let name = transcript.name;
        let world = World::default();
        for device in transcript.unplugged {
            world.unplug(device);
        }
        let setup = ManagedSetup {
            voice_toml: Some(match (transcript.toml, transcript.no_keys) {
                (Some(extra), _) => format!("{KEYS_TOML}{QUICK_HANG}{extra}"),
                (None, Some(alone)) => alone.to_owned(),
                (None, None) => unreachable!("{name}"),
            }),
            keyboard: transcript.no_keys.is_none(),
            world: Some(world.clone()),
            ..ManagedSetup::default()
        };
        let mut rig = ManagedRig::start_with(Stub::start().await, setup, |sdk| {
            if name == "transcript-refused-commands.json" {
                // So that the commands sent after leave meet a helper still leaving.
                sdk.close_takes(Duration::from_millis(300));
            }
        })
        .await;
        let (log, exit) = drive_v2(&mut rig, Some(&world), name, transcript.acts).await;
        check_rules_v2(&log, exit);
        assert_eq!(rig.sdk.frames_while_muted(), 0, "{name}");
        // Nothing but what was named was opened.
        for opened in world.mic_names().into_iter().chain(world.sink_names()) {
            assert!(
                opened.is_none()
                    || [USB_MIC, USB_SPEAKERS, "speech_out"].contains(&opened.as_deref().unwrap()),
                "{name}: {opened:?} was opened"
            );
        }
        eprintln!("{name}: {} steps", log.len());
    }
}

#[test]
fn every_v2_transcript_is_driven_here() {
    let driven: Vec<&str> = TRANSCRIPTS_V2.iter().map(|t| t.name).collect();
    for entry in std::fs::read_dir(fixtures_v2()).unwrap() {
        let name = entry.unwrap().file_name().into_string().unwrap();
        if name.starts_with("transcript-") {
            assert!(driven.contains(&name.as_str()), "{name} is not run");
        }
    }
}

/// Windows: a rig that is dropped leaves no thread of its owner's pipe behind: the reader of
/// the owner's end and the watcher of the helper's end each hold the other's pipe handle
/// until the owner lets go (#1789).
#[cfg(windows)]
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_dropped_rig_leaves_no_thread_of_its_pipe_behind() {
    let mut rig = ManagedRig::start().await;
    rig.send_start();
    rig.ready().await;
    rig.send(&ManagedRig::command("leave", 2, json!({})));
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
    let threads = rig.owner_threads();
    assert_eq!(threads.load(std::sync::atomic::Ordering::SeqCst), 2);
    drop(rig);
    let until = Instant::now() + Duration::from_secs(10);
    while threads.load(std::sync::atomic::Ordering::SeqCst) != 0 {
        assert!(
            Instant::now() < until,
            "a thread of the pipe outlived its rig"
        );
        tokio::time::sleep(Duration::from_millis(5)).await;
    }
}

/// The v1 hello offers all supported versions. The start fixes the version
/// of every following event, so v1 and v2 sessions have no share fields.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn the_start_chooses_the_version_of_every_event_after_the_hello() {
    for v2 in [false, true] {
        let mut rig = ManagedRig::start().await;
        rig.until("the hello", |rig| !rig.lines().is_empty()).await;
        let hello: Value = serde_json::from_str(&rig.lines()[0]).unwrap();
        let mut golden = fixture_v6("event-hello-v1-to-v6.json");
        golden["helper_version"] = hello["helper_version"].clone();
        assert_eq!(hello, golden, "the frozen shape, offering every version");
        if v2 {
            rig.send_start_v2();
        } else {
            rig.send_start();
        }
        rig.until("connected", |rig| {
            rig.lines()
                .iter()
                .any(|line| line.contains("\"connected\""))
        })
        .await;
        rig.send(&if v2 {
            ManagedRig::command_v2("leave", 2, json!({}))
        } else {
            ManagedRig::command("leave", 2, json!({}))
        });
        assert_eq!(rig.exit_code().await, 0);
        let schema = if v2 {
            "conch.voice_control.v2"
        } else {
            "conch.voice_control.v1"
        };
        let lines = rig.lines();
        for line in &lines[1..] {
            let event: Value = serde_json::from_str(line).unwrap();
            assert_eq!(event["schema"], schema, "{line}");
            assert_eq!(
                event.get("talk_mode").is_some(),
                v2 && event["kind"] == "state",
                "{line}"
            );
            assert!(!line.contains("share_audio"), "{line}");
        }
        if v2 {
            // Read by v2's reader, whose Validate is Go's.
            rig.read_v2();
        } else {
            rig.read();
        }
    }
}

/// A v1 session is today's: a line of v2 in it is unknown_schema, which ends it, and a v2
/// command written in v1 is a kind v1 does not know, refused and nothing more.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn in_a_v1_session_a_v2_command_is_unknown_and_a_v2_line_ends_it() {
    let mut rig = ManagedRig::start().await;
    rig.send_start();
    rig.ready().await;
    for (id, kind, fields) in [
        (2, "set_devices", json!({"input": "speech_out"})),
        (3, "set_talk_mode", json!({"talk_mode": "open"})),
    ] {
        rig.send(&ManagedRig::command(kind, id, fields));
        assert_eq!(
            rig.ack(id).await.error,
            Some(VoiceControlErrorCode::UnknownKind),
            "{kind}"
        );
    }
    assert_eq!(rig.mic_opened(), 1, "no microphone was switched to");
    rig.send(&ManagedRig::command_v2(
        "set_devices",
        4,
        json!({"input": "speech_out"}),
    ));
    assert_eq!(rig.exit_code().await, 1);
    let events = rig.read();
    let at = events
        .iter()
        .position(|event| matches!(event, VoiceControlEvent::ProtocolError(_)))
        .unwrap();
    assert!(
        matches!(&events[at], VoiceControlEvent::ProtocolError(e) if e.code == VoiceControlErrorCode::UnknownSchema)
    );
    assert_eq!(at + 2, events.len(), "{events:?}");
    let last = rig.state().unwrap();
    assert_eq!(
        (last.phase, last.reason),
        (
            VoiceControlPhase::Failed,
            Some(VoiceControlReason::ProtocolError)
        )
    );
}

/// The first samples of the frames that reached the track, from `from` on: which
/// microphone each came from ([`level_of`]).
fn sent_levels(rig: &ManagedRig, from: u64) -> Vec<f32> {
    rig.sdk
        .first_samples()
        .split_off(usize::try_from(from).unwrap())
}

/// #186's review: what the managed helper's session runs with is the file's
/// `audio.echo_cancellation` where it is written, and else the owner's default: on with
/// `--echo-cancellation-default` (the desktop app) and the key left out, off with it and the
/// key `false`, and the same without the flag. Seen in what reaches the track: the
/// microphone here gives frames of one constant level ([`level_of`]), and the echo
/// canceller's high-pass filter takes that constant out, so with it on every frame sent is
/// near silence (the first ones hidden outright), and with it off every frame is the level.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn the_echo_cancellation_a_managed_session_runs_with_is_the_files_else_the_owners_default() {
    // (what `voice.toml` adds to `[audio]`, `--echo-cancellation-default`, whether it is on)
    let cases = [
        ("", true, true),
        ("echo_cancellation = false\n", true, false),
        ("", false, false),
        ("echo_cancellation = true\n", false, true),
    ];
    for (extra, default, on) in cases {
        let world = World::default();
        let setup = ManagedSetup {
            voice_toml: Some(format!("{KEYS_TOML}{QUICK_HANG}{extra}")),
            world: Some(world.clone()),
            echo_cancellation_default: default,
            ..ManagedSetup::default()
        };
        let mut rig = ManagedRig::start_with(Stub::start().await, setup, |_| {}).await;
        rig.send_start_v2();
        rig.ready_v2().await;
        // Long enough for the filter to settle on the constant before the press.
        world.frames_pass(30).await;
        rig.press_talk();
        rig.transmitting_v2(true).await;
        rig.until("frames reaching the track", |rig| rig.sdk.frames() >= 10)
            .await;
        let sent = sent_levels(&rig, 0);
        let level = level_of(None);
        let case = format!("{extra:?}, default {default}: {sent:?}");
        if on {
            assert!(sent.iter().all(|first| first.abs() < 0.01), "on: {case}");
        } else {
            assert!(sent.iter().all(|first| *first == level), "off: {case}");
        }
        rig.release_talk();
    }
}

/// `set_devices` during a transmission: it ends with one `stopped`; no frame of either
/// microphone reaches the track after the switch began; the state before the ack has
/// stopped transmitting; the next states show the new microphone's capture; and only a
/// fresh press sends again, from the new microphone.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_microphone_switch_during_a_transmission_ends_it_and_a_fresh_press_is_needed() {
    let (mut rig, world) = world_rig("", |_| {}).await;
    rig.send_start_v2();
    rig.ready_v2().await;
    rig.press_talk();
    rig.transmitting_v2(true).await;
    let before = rig.sdk.frames();
    rig.until("audio reaching the track", |rig| {
        rig.sdk.frames() > before + 3
    })
    .await;

    rig.send(&ManagedRig::command_v2(
        "set_devices",
        2,
        json!({"input": "speech_out"}),
    ));
    let ack = rig.ack_v2(2).await;
    assert!(ack.ok);
    // The state before the ack says the transmission is over.
    let states = rig.states_v2();
    let before_ack = states.iter().rfind(|state| state.seq < ack.seq).unwrap();
    assert!(!before_ack.transmitting, "{before_ack:?}");
    let at_ack = rig.sdk.frames();
    // The new microphone is opened and captures; the key is still held.
    rig.until_v2("the new microphone capturing", |state| {
        state.capture.as_str() == "on" && state.blocked.is_empty()
    })
    .await;
    world.frames_pass(20).await;
    // The fake microphone's frames and the stub's HTTP reports advance independently.
    rig.until("started and stopped reported", |rig| {
        rig.conchd.reported().len() >= 2
    })
    .await;
    assert_eq!(rig.sdk.frames(), at_ack, "nothing after the switch");
    assert!(
        sent_levels(&rig, 0)
            .iter()
            .all(|level| *level == level_of(None)),
        "nothing of the new microphone was sent"
    );
    assert_eq!(rig.conchd.reported(), ["started", "stopped"], "one stopped");
    assert!(rig.sdk.is_muted());
    assert_eq!(rig.sdk.frames_while_muted(), 0);
    assert_eq!(world.mic_names(), [None, Some("speech_out".to_owned())]);
    assert_eq!(rig.mic_closed(), 1, "the old stream is closed");

    // A fresh press sends again, from the new microphone only.
    rig.release_talk();
    rig.press_talk();
    rig.transmitting_v2(true).await;
    rig.until("audio from the new microphone", |rig| {
        rig.sdk.frames() > at_ack + 3
    })
    .await;
    assert!(
        sent_levels(&rig, at_ack)
            .iter()
            .all(|level| *level == level_of(Some("speech_out")))
    );
    rig.release_talk();
    rig.transmitting_v2(false).await;
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
    assert_eq!(rig.sdk.frames_while_muted(), 0);
}

/// Issue #3355: a microphone stream that opens and never delivers (seen in CI as
/// `capture: unavailable` with `no_microphone` about 100 ms after joining, for the rest of
/// the call) is closed and opened again, with the same name, until one delivers: the state
/// returns to `capture: on`, a press sends from it, and the call stays connected throughout.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_microphone_stream_that_never_delivers_is_opened_again_until_one_does() {
    let (mut rig, world) = world_rig("", |world| world.stall_next_opens(2)).await;
    rig.send_start_v2();
    rig.until_v2("the stalled microphone", |state| {
        state.phase.as_str() == "connected"
            && state.capture.as_str() == "unavailable"
            && state.blocks(conch_voice_api::VoiceControlBlock::NoMicrophone)
    })
    .await;
    // Back without leaving: the first try (after 1 s) is stalled too, the second (2 s
    // later) delivers.
    rig.ready_v2().await;
    assert_eq!(
        world.mic_names(),
        [None, None, None],
        "the same name each time"
    );
    assert_eq!(rig.mic_closed(), 2, "each stalled stream is closed");
    let states = rig.states_v2();
    let connected = states
        .iter()
        .position(|state| state.phase.as_str() == "connected")
        .unwrap();
    assert!(
        states[connected..]
            .iter()
            .all(|state| state.phase.as_str() == "connected"),
        "the call stays connected"
    );

    // Frames flow from the stream that delivers, through the gate.
    let before = rig.sdk.frames();
    rig.press_talk();
    rig.transmitting_v2(true).await;
    rig.until("audio from the reopened microphone", |rig| {
        rig.sdk.frames() > before + 3
    })
    .await;
    rig.release_talk();
    rig.transmitting_v2(false).await;
    assert_eq!(rig.sdk.frames_while_muted(), 0);
    // There now: no further try.
    tokio::time::sleep(Duration::from_millis(1500)).await;
    assert_eq!(
        world.mic_names().len(),
        3,
        "nothing is opened while it delivers"
    );
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
}

/// Issue #3419: the sequence CI recorded. A microphone that delivered drops, and the talk mode
/// is changed to open 77 ms later, before the first try is due. The change neither calls the
/// tries off nor puts them back: they come at their time until a stream delivers, in open mode.
/// Each try is logged, with what became of the stream before it, and so is the recovery: the
/// CI failure could not be explained for want of exactly that. The log is shared with the
/// other tests, so the lines looked for are this one's alone: only here does a stream drop
/// by [`World::drop_open_streams`], and only here does a microphone come back after three
/// tries (no other test may take that many).
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_change_of_talk_mode_after_the_microphone_drops_does_not_hold_up_the_tries() {
    let log = helper_log();
    let (mut rig, world) = world_rig("", |_| {}).await;
    rig.send_start_v2();
    rig.ready_v2().await;
    // The first two tries are to stall too, so that others follow the one after the change.
    world.stall_next_opens(2);
    world.drop_open_streams();
    rig.until_v2("the microphone dropped", |state| {
        state.capture.as_str() == "unavailable"
            && state.blocks(conch_voice_api::VoiceControlBlock::NoMicrophone)
    })
    .await;
    let dropped = Instant::now();
    tokio::time::sleep(Duration::from_millis(77)).await;
    assert_eq!(rig.mic_opened(), 1, "no try is due yet");
    rig.send(&ManagedRig::command_v2(
        "set_talk_mode",
        2,
        json!({"talk_mode": "open"}),
    ));
    assert!(rig.ack_v2(2).await.ok);
    rig.until("the second try", |rig| rig.mic_opened() >= 3)
        .await;
    rig.ready_v2().await;
    // 1 s, 2 s and 4 s, and no more than a slow machine adds.
    assert!(dropped.elapsed() >= Duration::from_millis(6900));
    assert_eq!(world.mic_names(), [None, None, None, None]);
    assert_eq!(rig.mic_closed(), 3, "each dead stream is closed");
    assert_eq!(rig.state_v2().unwrap().talk_mode.as_str(), "open");
    let log = log.text();
    for line in [
        "microphone: opening it again (try 1): the stream before is dropped, 480 samples in",
        "microphone: opening it again (try 3): the stream before is stalled, 0 samples in",
        "microphone: back (tries: 3)",
    ] {
        assert!(log.contains(line), "{line:?} in:\n{log}");
    }

    onset(&world).await;
    rig.transmitting_v2(true).await;
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
    assert_eq!(rig.sdk.frames_while_muted(), 0);
}

/// Issue #3355: the tries at a microphone that never delivers wait longer each time (1 s,
/// then 2 s), so a stream is never opened in a loop, and they stop when the helper leaves.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn the_tries_at_a_microphone_back_off_and_stop_on_leave() {
    let (mut rig, world) = world_rig("", |world| world.stall_next_opens(u32::MAX)).await;
    rig.send_start_v2();
    rig.until("the first try", |rig| rig.mic_opened() >= 2)
        .await;
    // The next try waits 2 s: none in the next second.
    tokio::time::sleep(Duration::from_secs(1)).await;
    assert_eq!(
        rig.mic_opened(),
        2,
        "the second wait is longer than the first"
    );
    let state = rig.state_v2().unwrap();
    assert_eq!(state.phase.as_str(), "connected");
    assert_eq!(state.capture.as_str(), "unavailable");

    let opened = rig.mic_opened();
    rig.send(&ManagedRig::command_v2("leave", 2, json!({})));
    assert_eq!(rig.exit_code().await, 0);
    assert_eq!(rig.mic_opened(), opened, "nothing is tried while leaving");
    tokio::time::sleep(Duration::from_millis(2500)).await;
    assert_eq!(rig.mic_opened(), opened, "nothing is tried after leaving");
    assert!(world.mic_names().iter().all(Option::is_none));
}

struct Stream {
    name: Option<String>,
    read: MicRead,
    reads: usize,
}

struct FrameSource {
    streams: Arc<Mutex<Vec<Stream>>>,
    index: usize,
    loud: Arc<AtomicBool>,
}

impl MicSource for FrameSource {
    fn read(&mut self, frame: &mut Frame) -> MicRead {
        let mut streams = self.streams.lock().unwrap();
        let stream = &mut streams[self.index];
        stream.reads += 1;
        if stream.read == MicRead::Ready {
            frame.fill(if self.loud.load(Ordering::Relaxed) {
                0.25
            } else {
                0.0
            });
        }
        stream.read
    }
}

/// Runs the managed helper on paused Tokio time. The fake can deliver silence, sound,
/// or no frame. Each open can start with its own read result.
struct CaptureRig {
    out: support::Written,
    commands: PipeWriter,
    inputs: mpsc::UnboundedSender<Input>,
    task: JoinHandle<Result<(), conch_voice::Error>>,
    sdk: FakeSdk,
    streams: Arc<Mutex<Vec<Stream>>>,
    loud: Arc<AtomicBool>,
    _config: tempfile::TempDir,
    conchd: Stub,
}

impl CaptureRig {
    async fn start(reads_on_open: impl IntoIterator<Item = MicRead>) -> Self {
        let conchd = Stub::start().await;
        let config = tempfile::tempdir().unwrap();
        let scrubber = Scrubber::new();
        let sdk = FakeSdk::new(Arc::clone(&scrubber));
        let streams = Arc::new(Mutex::new(Vec::<Stream>::new()));
        let opened = Arc::clone(&streams);
        let loud = Arc::new(AtomicBool::new(false));
        let capture_loud = Arc::clone(&loud);
        let mut reads_on_open: VecDeque<_> = reads_on_open.into_iter().collect();
        let mut host = Host::new(
            Environment {
                conch_config_dir: Some(config.path().as_os_str().to_owned()),
                token: Some(Secret::new(FAKE_LOGIN)),
                ..Environment::default()
            },
            sdk.clone(),
            scrubber,
            Devices::Given {
                open_mic: Box::new(move |name| {
                    let mut streams = opened.lock().unwrap();
                    let index = streams.len();
                    streams.push(Stream {
                        name: name.map(str::to_owned),
                        read: reads_on_open.pop_front().unwrap_or(MicRead::Ready),
                        reads: 0,
                    });
                    Ok(Some(Box::new(FrameSource {
                        streams: Arc::clone(&opened),
                        index,
                        loud: Arc::clone(&capture_loud),
                    })))
                }),
                open_sink: Box::new(|_| Ok(Box::new(CountingSink::new(&[])?))),
                sink_tones: Vec::new(),
                share: ShareSource::Unsupported,
            },
            KeySource::Configured,
            ShareAudioOwner::Helper,
        );
        host.timings = support::quick();
        host.watchdog = Watchdog::off();
        let out = support::Written::default();
        let (stdin, commands) = std::io::pipe().unwrap();
        let (inputs, received) = mpsc::unbounded_channel();
        let task = tokio::spawn(managed::run(
            host,
            stdin,
            Box::new(out.clone()),
            inputs.clone(),
            received,
        ));
        let mut rig = Self {
            out,
            commands,
            inputs,
            task,
            sdk,
            streams,
            loud,
            _config: config,
            conchd,
        };
        rig.send(
            "start",
            1,
            json!({
                "server": rig.conchd.url(),
                "channel": support::managed::CHANNEL,
                "principal_id": OWN_PRINCIPAL,
                "credential": "env",
                "muted": false,
                "deafened": false,
            }),
        );
        rig.state("connected", |state| {
            state.phase == VoiceControlPhase::Connected
        })
        .await;
        rig.wait_for_stream(0).await;
        rig
    }

    fn send(&mut self, kind: &str, id: i64, fields: Value) {
        writeln!(
            self.commands,
            "{}",
            ManagedRig::command_v2(kind, id, fields)
        )
        .unwrap();
    }

    fn events(&self) -> Vec<VoiceControlEventV2> {
        let out = self.out.text();
        out.rsplit_once('\n')
            .map(|(complete, _)| {
                complete
                    .lines()
                    .skip(1)
                    .map(|line| parse_event_v2(line.as_bytes()).unwrap())
                    .collect()
            })
            .unwrap_or_default()
    }

    /// Yield while the pipe and stub do their work so Tokio does not advance time on its own.
    /// The real deadline only guards against a test hanging if an event never arrives.
    async fn wait(&self, what: &str, done: impl Fn() -> bool) {
        let limit = Instant::now() + Duration::from_secs(10);
        while !done() {
            assert!(
                Instant::now() < limit,
                "waiting for {what}\n{}",
                self.out.text()
            );
            tokio::task::yield_now().await;
        }
    }

    fn latest(&self) -> Option<VoiceControlStateV2> {
        self.events()
            .into_iter()
            .rev()
            .find_map(|event| match event {
                VoiceControlEventV2::State(state) => Some(state),
                _ => None,
            })
    }

    async fn state(&self, what: &str, matches: impl Fn(VoiceControlStateV2) -> bool) {
        self.wait(what, || self.latest().is_some_and(&matches))
            .await;
    }

    async fn ack(&self, id: i64) {
        self.wait("command acknowledgement", || {
            self.events().into_iter().any(|event| {
                matches!(event,
                VoiceControlEventV2::Ack(ack) if ack.id == id && ack.ok)
            })
        })
        .await;
    }

    fn talk(&self, action: KeyAction) {
        self.inputs
            .send(Input::Key(KeyEvent {
                key: Key::Talk,
                action,
            }))
            .unwrap();
    }

    fn reads(&self) -> usize {
        self.streams
            .lock()
            .unwrap()
            .iter()
            .map(|stream| stream.reads)
            .sum()
    }

    fn read_as(&self, read: MicRead) {
        self.streams.lock().unwrap().last_mut().unwrap().read = read;
    }

    fn names(&self) -> Vec<Option<String>> {
        self.streams
            .lock()
            .unwrap()
            .iter()
            .map(|stream| stream.name.clone())
            .collect()
    }

    async fn poll_after(&self, elapsed: Duration) {
        let reads = self.reads();
        advance(elapsed).await;
        self.wait("another microphone read", || self.reads() > reads)
            .await;
    }

    async fn poll_for(&self, mut elapsed: Duration) {
        while !elapsed.is_zero() {
            let step = elapsed.min(READ_TICK);
            self.poll_after(step).await;
            elapsed -= step;
        }
    }

    async fn wait_for_stream(&self, index: usize) {
        self.wait("the first read of the expected stream", || {
            self.streams
                .lock()
                .unwrap()
                .get(index)
                .is_some_and(|stream| stream.reads > 0)
        })
        .await;
    }

    async fn capture_on(&self) {
        self.state("capture back on", |state| state.capture.as_str() == "on")
            .await;
    }

    async fn unavailable(&self) {
        self.state("capture unavailable while connected", |state| {
            state.phase == VoiceControlPhase::Connected
                && state.capture.as_str() == "unavailable"
                && state.blocks(VoiceControlBlock::NoMicrophone)
                && !state.transmitting
        })
        .await;
    }

    async fn leave(&mut self, id: i64) {
        self.send("leave", id, json!({}));
        self.wait("helper to leave", || self.task.is_finished())
            .await;
        (&mut self.task).await.unwrap().unwrap();
    }
}

const NO_FRAME_LIMIT: Duration = Duration::from_secs(5);
const READ_TICK: Duration = Duration::from_millis(20);

#[tokio::test(start_paused = true)]
async fn a_slow_microphone_keeps_its_first_frame_window_past_a_pending_retry() {
    let mut rig = CaptureRig::start([MicRead::NoMicrophone]).await;
    rig.unavailable().await;
    rig.poll_for(Duration::from_millis(900)).await;
    rig.read_as(MicRead::NotYet);
    rig.poll_after(READ_TICK).await;

    rig.poll_for(NO_FRAME_LIMIT - READ_TICK).await;
    assert_eq!(rig.names(), [None], "the first stream gets its full window");
    rig.unavailable().await;
    rig.read_as(MicRead::Ready);
    rig.poll_after(READ_TICK).await;
    rig.capture_on().await;
    assert_eq!(
        rig.names(),
        [None],
        "the first frame came from the same stream"
    );
    assert!(rig.sdk.is_muted());
    assert_eq!(rig.sdk.frames(), 0);
    rig.leave(2).await;
}

#[tokio::test(start_paused = true)]
async fn brief_microphone_recoveries_keep_the_retry_backoff() {
    let mut rig = CaptureRig::start([MicRead::Ready]).await;
    for wait in [1, 2] {
        let opens = rig.names().len();
        rig.poll_for(READ_TICK * 3).await;
        rig.read_as(MicRead::NotYet);
        rig.poll_after(READ_TICK).await;
        rig.poll_for(NO_FRAME_LIMIT).await;
        rig.unavailable().await;

        rig.poll_for(Duration::from_millis(wait * 1000 - 100)).await;
        assert_eq!(rig.names().len(), opens, "the retry waits {wait} seconds");
        rig.poll_after(Duration::from_millis(100) + READ_TICK).await;
        rig.capture_on().await;
        assert_eq!(rig.names().len(), opens + 1, "only one retry was due");
        assert!(rig.sdk.is_muted());
    }
    assert_eq!(rig.sdk.frames(), 0);
    rig.leave(2).await;
}

#[tokio::test(start_paused = true)]
async fn steady_microphone_capture_is_never_reopened() {
    let mut rig = CaptureRig::start([MicRead::Ready]).await;
    rig.poll_for(Duration::from_secs(15)).await;
    rig.capture_on().await;
    assert_eq!(rig.names(), [None]);
    assert!(rig.events().iter().all(|event| !matches!(event,
        VoiceControlEventV2::State(state) if state.capture.as_str() == "unavailable"
    )));
    rig.leave(2).await;
}

#[tokio::test(start_paused = true)]
async fn not_yet_on_every_read_makes_the_first_microphone_unavailable() {
    let mut rig = CaptureRig::start([MicRead::NotYet]).await;
    rig.poll_for(NO_FRAME_LIMIT).await;
    rig.unavailable().await;
    assert_eq!(rig.names(), [None], "the first retry wait still applies");
    rig.leave(2).await;
    advance(Duration::from_secs(15)).await;
    assert_eq!(rig.names(), [None], "no retry after Leave");
}

#[tokio::test(start_paused = true)]
async fn not_yet_after_frames_stops_a_transmission_and_reopens_the_microphone() {
    let mut rig = CaptureRig::start([MicRead::Ready]).await;
    rig.talk(KeyAction::Press);
    rig.wait("the held key unmutes the track", || !rig.sdk.is_muted())
        .await;
    rig.poll_after(READ_TICK).await;
    assert!(rig.sdk.frames() > 0);
    rig.read_as(MicRead::NotYet);
    rig.poll_after(READ_TICK).await;
    rig.poll_for(NO_FRAME_LIMIT).await;
    rig.unavailable().await;
    assert!(
        rig.sdk.is_muted(),
        "the stalled stream ended the transmission"
    );
    rig.wait("conchd receives the stop report", || {
        rig.conchd.reported().iter().any(|state| state == "stopped")
    })
    .await;
    rig.poll_after(Duration::from_secs(1)).await;
    rig.capture_on().await;
    assert_eq!(rig.names(), [None, None]);
    let frames = rig.sdk.frames();
    rig.poll_after(READ_TICK).await;
    assert_eq!(
        rig.sdk.frames(),
        frames,
        "the held key sends nothing on recovery"
    );
    assert!(rig.sdk.is_muted());
    rig.talk(KeyAction::Release);
    rig.talk(KeyAction::Press);
    rig.wait("a new press unmutes the track", || !rig.sdk.is_muted())
        .await;
    rig.poll_after(READ_TICK).await;
    assert!(rig.sdk.frames() > frames);
    rig.leave(2).await;
}

#[tokio::test(start_paused = true)]
async fn a_process_pause_during_empty_reads_preserves_a_held_press() {
    let mut rig = CaptureRig::start([MicRead::Ready]).await;
    rig.talk(KeyAction::Press);
    rig.wait("the held key unmutes the track", || !rig.sdk.is_muted())
        .await;
    rig.poll_after(READ_TICK).await;
    let frames = rig.sdk.frames();
    assert!(frames > 0);

    rig.read_as(MicRead::NotYet);
    rig.poll_after(READ_TICK).await;
    let reads = rig.reads();
    rig.poll_after(Duration::from_secs(6)).await;
    assert_eq!(rig.reads(), reads + 1, "one empty read after the pause");

    rig.read_as(MicRead::Ready);
    rig.poll_after(READ_TICK).await;
    assert!(rig.events().iter().all(|event| !matches!(event,
        VoiceControlEventV2::State(state) if state.capture.as_str() == "unavailable"
    )));
    assert!(!rig.sdk.is_muted());
    assert!(rig.sdk.frames() > frames, "the held press kept sending");
    assert_eq!(rig.names(), [None]);
    rig.leave(2).await;
}

#[tokio::test(start_paused = true)]
async fn a_reopened_open_mic_waits_for_quiet_and_a_new_onset() {
    let mut rig = CaptureRig::start([MicRead::Ready, MicRead::Ready]).await;
    rig.send("set_talk_mode", 2, json!({"talk_mode": "open"}));
    rig.ack(2).await;
    let quiet = Duration::from_millis(u64::from(DEFAULT_OPEN_HANG_MS)) + READ_TICK;
    let sound = READ_TICK * 10;
    rig.poll_for(quiet).await;
    rig.loud.store(true, Ordering::Relaxed);
    rig.poll_for(sound).await;
    assert!(rig.sdk.frames() > 0, "open mode sent before the loss");

    rig.read_as(MicRead::NotYet);
    rig.poll_after(READ_TICK).await;
    rig.poll_for(NO_FRAME_LIMIT).await;
    rig.unavailable().await;
    let frames = rig.sdk.frames();
    rig.poll_after(Duration::from_secs(1) + READ_TICK).await;
    rig.capture_on().await;
    assert_eq!(rig.names(), [None, None]);
    let state = rig.latest().unwrap();
    assert_eq!(state.talk_mode.as_str(), "open");
    assert!(!state.muted && !state.deafened);
    rig.poll_for(sound).await;
    assert_eq!(rig.sdk.frames(), frames, "sound on reopen sent nothing");
    assert!(!rig.latest().unwrap().transmitting);

    rig.loud.store(false, Ordering::Relaxed);
    rig.poll_for(quiet).await;
    assert_eq!(rig.sdk.frames(), frames, "quiet sent nothing");
    rig.loud.store(true, Ordering::Relaxed);
    rig.poll_for(sound).await;
    assert!(rig.sdk.frames() > frames, "a new onset sent audio");
    rig.leave(3).await;
}

#[tokio::test(start_paused = true)]
async fn frames_of_silence_keep_capture_on_until_delivery_stops() {
    let mut rig = CaptureRig::start([MicRead::Ready]).await;
    for _ in 0..4 {
        rig.poll_after(Duration::from_secs(2)).await;
        assert_eq!(rig.latest().unwrap().capture.as_str(), "on");
        assert_eq!(rig.names(), [None]);
    }
    // Positive control: missing reads from the same stream do make capture unavailable.
    rig.read_as(MicRead::NotYet);
    rig.poll_after(READ_TICK).await;
    rig.poll_for(NO_FRAME_LIMIT).await;
    rig.unavailable().await;
    assert_eq!(
        rig.events()
            .iter()
            .filter(|event| matches!(event,
        VoiceControlEventV2::State(state) if state.capture.as_str() == "unavailable"))
            .count(),
        1
    );
    rig.leave(2).await;
}

#[tokio::test(start_paused = true)]
async fn a_late_first_frame_counts_and_starts_a_fresh_window() {
    let mut rig = CaptureRig::start([MicRead::NotYet]).await;
    rig.poll_for(NO_FRAME_LIMIT - READ_TICK * 2).await;
    rig.read_as(MicRead::Ready);
    rig.poll_after(READ_TICK).await;
    rig.read_as(MicRead::NotYet);
    rig.poll_after(READ_TICK * 3).await;
    assert_eq!(rig.latest().unwrap().capture.as_str(), "on");
    assert_eq!(rig.names(), [None]);
    // The gap that followed the first frame now expires.
    rig.poll_for(NO_FRAME_LIMIT).await;
    rig.unavailable().await;
    // Frames return before the retry is due, so the same stream stays open.
    rig.read_as(MicRead::Ready);
    rig.poll_after(READ_TICK).await;
    rig.capture_on().await;
    rig.poll_after(Duration::from_secs(1)).await;
    assert_eq!(rig.names(), [None]);
    rig.leave(2).await;
}

#[tokio::test(start_paused = true)]
async fn stalled_switched_and_reopened_streams_get_a_full_window_and_recovery_resets_backoff() {
    let mut rig = CaptureRig::start([MicRead::Ready, MicRead::NotYet, MicRead::NotYet]).await;
    for (id, kind, fields) in [
        (2, "set_mute", json!({"muted": true})),
        (3, "set_deafen", json!({"deafened": true})),
        (4, "set_talk_mode", json!({"talk_mode": "open"})),
        (5, "set_devices", json!({"input": USB_MIC})),
    ] {
        rig.send(kind, id, fields);
        rig.ack(id).await;
    }
    let names = |opens| {
        std::iter::once(None)
            .chain(std::iter::repeat_n(Some(USB_MIC.to_owned()), opens))
            .collect::<Vec<_>>()
    };
    rig.unavailable().await;
    rig.wait_for_stream(1).await;
    rig.poll_for(NO_FRAME_LIMIT).await;
    rig.poll_after(Duration::from_secs(1) + READ_TICK).await;
    rig.wait_for_stream(2).await;
    rig.poll_for(Duration::from_secs(3)).await;
    assert_eq!(
        rig.names(),
        names(2),
        "the reopened stream gets more than the next backoff wait"
    );
    rig.poll_for(Duration::from_secs(2)).await;
    rig.poll_after(Duration::from_secs(1)).await;
    assert_eq!(rig.names(), names(2), "the second retry waits two seconds");
    rig.poll_after(Duration::from_secs(1) + READ_TICK).await;
    rig.capture_on().await;
    assert_eq!(rig.names(), names(3));
    let state = rig.latest().unwrap();
    assert!(state.muted && state.deafened && !state.transmitting);
    assert_eq!(state.talk_mode.as_str(), "open");
    assert_eq!(rig.sdk.frames(), 0);

    // Each 20 ms tick delivers one 10 ms frame. Give the stream three seconds of audio.
    rig.poll_for(Duration::from_secs(6)).await;
    rig.read_as(MicRead::NotYet);
    rig.poll_after(READ_TICK).await;
    rig.poll_for(NO_FRAME_LIMIT).await;
    rig.unavailable().await;
    rig.poll_after(Duration::from_secs(1) + READ_TICK).await;
    rig.capture_on().await;
    assert_eq!(rig.names(), names(4));
    assert_eq!(rig.sdk.frames_while_muted(), 0);
    rig.leave(6).await;
}

/// A device that is not there after `set_devices` is acknowledged `ok`: the state before
/// the ack says `capture: unavailable` with `no_microphone`, or `playback: unavailable`,
/// nothing is captured or played from another device meanwhile, and a press sends nothing.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn an_absent_device_after_set_devices_is_unavailable_and_none_other_is_used() {
    let (mut rig, world) = world_rig("", |world| {
        world.unplug(USB_MIC);
        world.unplug(USB_SPEAKERS);
    })
    .await;
    rig.send_start_v2();
    rig.ready_v2().await;

    rig.send(&ManagedRig::command_v2(
        "set_devices",
        2,
        json!({"input": USB_MIC, "output": USB_SPEAKERS}),
    ));
    let ack = rig.ack_v2(2).await;
    assert!(ack.ok);
    let states = rig.states_v2();
    let before_ack = states.iter().rfind(|state| state.seq < ack.seq).unwrap();
    assert_eq!(before_ack.capture.as_str(), "unavailable");
    assert!(before_ack.blocks(conch_voice_api::VoiceControlBlock::NoMicrophone));
    assert_eq!(before_ack.playback.as_str(), "unavailable");

    // A press does nothing: there is no microphone, and no other is used. (No microphone
    // gives frames now, so the wait is a time.)
    rig.press_talk();
    tokio::time::sleep(Duration::from_millis(200)).await;
    rig.release_talk();
    tokio::time::sleep(Duration::from_millis(100)).await;
    let state = rig.state_v2().unwrap();
    assert_eq!(
        (state.capture.as_str(), state.playback.as_str()),
        ("unavailable", "unavailable")
    );
    assert_eq!(rig.sdk.frames(), 0);
    assert!(rig.conchd.reported().is_empty());
    assert_eq!(world.mic_names(), [None, Some(USB_MIC.to_owned())]);
    assert_eq!(world.sink_names(), [None, Some(USB_SPEAKERS.to_owned())]);

    // They appear: capture and playback resume, on them.
    world.plug(USB_MIC);
    world.plug(USB_SPEAKERS);
    rig.until_v2("capture and playback back", |state| {
        state.capture.as_str() == "on" && state.playback.as_str() == "on"
    })
    .await;
    assert_eq!(world.mic_names().len(), 2, "nothing else was opened");
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
}

/// Waits for `quiet` frames of silence, longer than the hang, and then makes the
/// microphones loud: an onset.
async fn onset(world: &World) {
    world.loud(false);
    world.frames_pass(HANG_FRAMES + 10).await;
    world.loud(true);
}

/// `set_talk_mode open`, then sound: a `transmitting` state with `talk_mode: open`. Mute
/// sends nothing, and after the unmute nothing is sent until a fresh onset.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn set_talk_mode_open_then_sound_transmits_and_muting_sends_nothing() {
    let (mut rig, world) = world_rig("", |_| {}).await;
    rig.send_start_v2();
    rig.ready_v2().await;
    assert_eq!(rig.state_v2().unwrap().talk_mode.as_str(), "push_to_talk");

    rig.send(&ManagedRig::command_v2(
        "set_talk_mode",
        2,
        json!({"talk_mode": "open"}),
    ));
    assert!(rig.ack_v2(2).await.ok);
    assert_eq!(rig.state_v2().unwrap().talk_mode.as_str(), "open");
    // Loud since before the command: no onset, nothing sent.
    world.frames_pass(HANG_FRAMES * 3).await;
    assert_eq!(rig.sdk.frames(), 0, "the command opened nothing");

    onset(&world).await;
    rig.until_v2("transmitting in open mode", |state| {
        state.transmitting && state.talk_mode.as_str() == "open"
    })
    .await;
    rig.until("audio reaching the track", |rig| rig.sdk.frames() > 3)
        .await;

    rig.send(&ManagedRig::command_v2(
        "set_mute",
        3,
        json!({"muted": true}),
    ));
    assert!(rig.ack_v2(3).await.ok);
    assert!(!rig.state_v2().unwrap().transmitting);
    let at_mute = rig.sdk.frames();
    world.frames_pass(20).await;
    assert_eq!(rig.sdk.frames(), at_mute, "muting sends nothing");
    rig.send(&ManagedRig::command_v2(
        "set_mute",
        4,
        json!({"muted": false}),
    ));
    assert!(rig.ack_v2(4).await.ok);
    // Still loud: the rest of the utterance is not sent.
    world.frames_pass(HANG_FRAMES * 3).await;
    assert_eq!(
        rig.sdk.frames(),
        at_mute,
        "unmuting during sound sends nothing"
    );
    onset(&world).await;
    rig.transmitting_v2(true).await;
    rig.until("audio again", |rig| rig.sdk.frames() > at_mute + 3)
        .await;
    assert_eq!(rig.sdk.frames_while_muted(), 0);
    assert_eq!(
        rig.conchd.reported(),
        ["started", "stopped", "started"],
        "an opening each"
    );
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
}

/// Issue #654 left the session's mute on a mode change without a session-level test: a
/// change of talk mode in the middle of a transmission, either way, sends no frame after
/// it, and the state before the ack already says `transmitting: false`.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_mode_change_mid_transmission_sends_nothing_after_it_and_says_so_at_once() {
    let (mut rig, world) = world_rig("", |_| {}).await;
    rig.send_start_v2();
    rig.ready_v2().await;
    let mut id = 1;
    for (from_press, to) in [(true, "open"), (false, "push_to_talk")] {
        if from_press {
            rig.press_talk();
        } else {
            onset(&world).await;
        }
        rig.transmitting_v2(true).await;
        let before = rig.sdk.frames();
        rig.until("audio reaching the track", |rig| {
            rig.sdk.frames() > before + 3
        })
        .await;
        id += 1;
        rig.send(&ManagedRig::command_v2(
            "set_talk_mode",
            id,
            json!({"talk_mode": to}),
        ));
        let ack = rig.ack_v2(id).await;
        assert!(ack.ok);
        let states = rig.states_v2();
        let before_ack = states.iter().rfind(|state| state.seq < ack.seq).unwrap();
        assert!(!before_ack.transmitting, "{to}: {before_ack:?}");
        assert_eq!(before_ack.talk_mode.as_str(), to);
        let at_ack = rig.sdk.frames();
        // Loud, and in push-to-talk the key still held: nothing.
        world.frames_pass(HANG_FRAMES * 3).await;
        assert_eq!(
            rig.sdk.frames(),
            at_ack,
            "{to}: a frame after the mode change"
        );
        assert!(rig.sdk.is_muted(), "{to}");
        rig.release_talk();
    }
    assert_eq!(rig.sdk.frames_while_muted(), 0);
    rig.until("both stopped reported", |rig| {
        rig.conchd.reported().len() == 4
    })
    .await;
    assert_eq!(
        rig.conchd.reported(),
        ["started", "stopped", "started", "stopped"]
    );
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
}

/// In open mode, while the microphone hears sound and the gate is open: the owner going,
/// leave, and a signal each shut the gate within `VoiceControlGateShutMS`, close capture
/// and playback within `VoiceControlCaptureStopMS`, and end the helper within its bound.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn in_open_mode_while_sound_plays_the_owner_going_leave_and_a_signal_stop_within_the_bounds()
{
    for how in ["owner lost", "leave", "signal"] {
        let (mut rig, world) = world_rig("talk_mode = \"open\"\n", |_| {}).await;
        rig.send_start_v2();
        rig.ready_v2().await;
        assert_eq!(rig.state_v2().unwrap().talk_mode.as_str(), "open");
        onset(&world).await;
        rig.transmitting_v2(true).await;
        rig.until("audio reaching the track", |rig| rig.sdk.frames() > 3)
            .await;

        let since = Instant::now();
        let (reason, bound) = match how {
            "owner lost" => {
                rig.close();
                (
                    VoiceControlReason::OwnerLost,
                    VOICE_CONTROL_OWNER_LOSS_EXIT_MS,
                )
            }
            "leave" => {
                rig.send(&ManagedRig::command_v2("leave", 2, json!({})));
                (VoiceControlReason::Left, VOICE_CONTROL_LEAVE_EXIT_MS)
            }
            _ => {
                rig.signal();
                (VoiceControlReason::Signal, VOICE_CONTROL_LEAVE_EXIT_MS)
            }
        };
        let capture = Duration::from_millis(conch_voice_api::VOICE_CONTROL_CAPTURE_STOP_MS);
        within(capture, since, || rig.mic_closed() >= 1).await;
        within(capture, since, || rig.sink_closed() >= 1).await;
        gate_shut_within_its_bound(&rig, since).await;
        assert_eq!(rig.exit_code().await, 0, "{how}");
        let took = since.elapsed();
        assert!(
            took < Duration::from_millis(bound),
            "{how}: ended {took:?} after"
        );
        eprintln!("open mode, {how}: ended {took:?} after");
        let last = rig.state_v2().unwrap();
        assert_eq!(
            (last.phase, last.reason, last.playback.as_str()),
            (VoiceControlPhase::Stopped, Some(reason), "off"),
            "{how}"
        );
        assert_eq!(rig.conchd.reported(), ["started", "stopped"], "{how}");
    }
}

/// `set_devices` and `set_talk_mode` sent while the helper is still starting are kept and
/// used once the session runs: the ack has no state before it, the starting state still says
/// push-to-talk, the microphone opened is the one named, and the speakers opened are only
/// the ones named, never those `voice.toml` names.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn devices_and_the_mode_set_while_starting_are_used_once_the_session_runs() {
    let world = World::default();
    let setup = ManagedSetup {
        voice_toml: Some(format!(
            "{KEYS_TOML}{QUICK_HANG}input = \"configured_mic\"\noutput = \"configured_speakers\"\n"
        )),
        world: Some(world.clone()),
        ..ManagedSetup::default()
    };
    let conchd = Stub::start().await;
    let held = Arc::new(Notify::new());
    conchd.next_whoami(Reply::Held(Arc::clone(&held), Box::new(whoami(7))));
    let mut rig = ManagedRig::start_with(conchd, setup, |_| {}).await;
    rig.send_start_v2();
    assert!(rig.ack_v2(1).await.ok);
    rig.until("whoami asked", |rig| rig.conchd.whoami_requests() == 1)
        .await;
    let states_before = rig.states_v2().len();
    rig.send(&ManagedRig::command_v2(
        "set_devices",
        2,
        json!({"input": "speech_out", "output": "headset"}),
    ));
    rig.send(&ManagedRig::command_v2(
        "set_talk_mode",
        3,
        json!({"talk_mode": "open"}),
    ));
    assert!(rig.ack_v2(2).await.ok);
    assert!(rig.ack_v2(3).await.ok);
    assert_eq!(
        rig.states_v2().len(),
        states_before,
        "no state before the acks"
    );
    assert_eq!(rig.state_v2().unwrap().talk_mode.as_str(), "push_to_talk");
    assert!(world.sink_names().is_empty() && world.mic_names().is_empty());

    held.notify_one();
    rig.until_v2("connected in open mode", |state| {
        state.phase.as_str() == "connected" && state.talk_mode.as_str() == "open"
    })
    .await;
    rig.ready_v2().await;
    assert_eq!(world.mic_names(), [Some("speech_out".to_owned())]);
    assert_eq!(world.sink_names(), [Some("headset".to_owned())]);
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
}

/// Speakers named after the start-up has opened the ones `voice.toml` names, but before the
/// session runs, are switched to as the session starts: the configured ones are closed, and
/// the speakers playing are the ones named.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn speakers_named_after_the_start_up_opened_others_are_switched_to_when_the_session_runs() {
    let world = World::default();
    let setup = ManagedSetup {
        voice_toml: Some(format!("{KEYS_TOML}output = \"configured_speakers\"\n")),
        world: Some(world.clone()),
        // The start-up waits for the key device, after it has opened the speakers.
        keyboard_unplugged: true,
        ..ManagedSetup::default()
    };
    let mut rig = ManagedRig::start_with(Stub::start().await, setup, |_| {}).await;
    rig.send_start_v2();
    rig.until("the configured speakers opened", |_| {
        world.sink_names() == [Some("configured_speakers".to_owned())]
    })
    .await;
    rig.send(&ManagedRig::command_v2(
        "set_devices",
        2,
        json!({"output": "headset"}),
    ));
    assert!(rig.ack_v2(2).await.ok);
    rig.plug_keyboard();
    rig.ready_v2().await;
    assert_eq!(
        world.sink_names(),
        [
            Some("configured_speakers".to_owned()),
            Some("headset".to_owned())
        ]
    );
    assert_eq!(rig.sink_closed(), 1, "the configured speakers were closed");
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
}

/// No secret of v2's `sensitive.json` reaches the event pipe of a v2 session: not a token
/// in a field the start does not declare, not one used as a device name, and not one in a
/// refused command.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn no_secret_reaches_the_event_pipe_in_v2() {
    let secrets: Vec<String> = fixture_v2("sensitive.json")["fake_secrets"]
        .as_array()
        .unwrap()
        .iter()
        .map(|secret| secret.as_str().unwrap().to_owned())
        .collect();
    assert!(secrets.iter().any(|s| s == support::stub::FAKE_LOGIN));
    assert!(secrets.iter().any(|s| s == support::stub::FAKE_JOIN));
    assert!(secrets.iter().any(|s| s == support::stub::FAKE_ROOM));

    let (mut rig, _world) = world_rig("", |_| {}).await;
    let mut start = rig.start_command_v2();
    start["token"] = json!(secrets[0]);
    rig.send(&start);
    rig.ready_v2().await;
    // A device name is the owner's own text and never repeated: here, one that is a secret.
    rig.send(&ManagedRig::command_v2(
        "set_devices",
        2,
        json!({"input": secrets[1], "output": secrets[2]}),
    ));
    assert!(rig.ack_v2(2).await.ok);
    rig.send(&ManagedRig::command_v2(
        "set_talk_mode",
        3,
        json!({"talk_mode": secrets[3]}),
    ));
    assert_eq!(
        rig.ack_v2(3).await.error,
        Some(VoiceControlErrorCode::Invalid)
    );
    rig.send(&ManagedRig::command_v2("leave", 4, json!({})));
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
    let written = rig.events.text();
    for secret in &secrets {
        assert!(!written.contains(secret.as_str()), "{secret}:\n{written}");
    }
    for fragment in ["FAKE", "do-not-print", "eyJ"] {
        assert!(!written.contains(fragment), "{fragment}:\n{written}");
    }
}

/// Issue #656's security review: a device name the v2 reader accepts that PipeWire's library
/// would read as another (white space around it, or nothing but white space, which it takes
/// for the default) opens nothing. The side is unavailable, no other device is used in its
/// place, and the opener is never called with it. Only the exact `default` is the default.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_padded_device_name_opens_nothing_and_only_default_is_the_default() {
    let (mut rig, world) = world_rig("", |_| {}).await;
    rig.send_start_v2();
    rig.ready_v2().await;
    assert_eq!(
        (world.mic_names(), world.sink_names()),
        (vec![None], vec![None])
    );
    let mut id = 1;
    for (input, output) in [
        (" ", "  default "),
        ("  default ", " "),
        ("   ", "default "),
    ] {
        id += 1;
        rig.send(&ManagedRig::command_v2(
            "set_devices",
            id,
            json!({"input": input, "output": output}),
        ));
        let ack = rig.ack_v2(id).await;
        assert!(ack.ok, "{input:?} {output:?}");
        let states = rig.states_v2();
        let before_ack = states.iter().rfind(|state| state.seq < ack.seq).unwrap();
        assert_eq!(
            (
                before_ack.capture.as_str(),
                before_ack.playback.as_str(),
                before_ack.blocked.clone()
            ),
            (
                "unavailable",
                "unavailable",
                vec![conch_voice_api::VoiceControlBlock::NoMicrophone]
            ),
            "{input:?} {output:?}"
        );
        // The same names again change nothing.
        let states = rig.states_v2().len();
        id += 1;
        rig.send(&ManagedRig::command_v2(
            "set_devices",
            id,
            json!({"input": input, "output": output}),
        ));
        assert!(rig.ack_v2(id).await.ok);
        assert_eq!(rig.states_v2().len(), states, "{input:?} {output:?}");
        // A press sends nothing: there is no microphone.
        rig.press_talk();
        tokio::time::sleep(Duration::from_millis(150)).await;
        rig.release_talk();
        assert_eq!(rig.sdk.frames(), 0, "{input:?} {output:?}");
        assert_eq!(
            rig.state_v2().unwrap().capture.as_str(),
            "unavailable",
            "{input:?}"
        );

        // Exactly `default` is the default: opened, and capturing and playing again.
        id += 1;
        rig.send(&ManagedRig::command_v2(
            "set_devices",
            id,
            json!({"input": "default", "output": "default"}),
        ));
        assert!(rig.ack_v2(id).await.ok);
        rig.until_v2("the default devices back", |state| {
            state.capture.as_str() == "on" && state.playback.as_str() == "on"
        })
        .await;
    }
    // Nothing but the default was ever opened, once at the start and once after each case.
    assert_eq!(world.mic_names(), vec![None; 4]);
    assert_eq!(world.sink_names(), vec![None; 4]);
    assert!(rig.conchd.reported().is_empty());
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
    assert_eq!(rig.sdk.frames(), 0);
}

/// Issue #656's security review: a device that cannot be opened is said in this program's
/// own words; the opener's error, which may name the device, is not logged (§20.7).
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_device_that_cannot_be_opened_is_logged_without_its_name() {
    let log = helper_log();
    let (mut rig, _world) = world_rig("", |world| {
        world.break_device("broken_mic_FAKE_name");
        world.break_device("broken_speakers_FAKE_name");
    })
    .await;
    rig.send_start_v2();
    rig.ready_v2().await;
    rig.send(&ManagedRig::command_v2(
        "set_devices",
        2,
        json!({"input": "broken_mic_FAKE_name", "output": "broken_speakers_FAKE_name"}),
    ));
    let ack = rig.ack_v2(2).await;
    assert!(ack.ok);
    let state = rig.state_v2().unwrap();
    assert_eq!(
        (state.capture.as_str(), state.playback.as_str()),
        ("unavailable", "unavailable")
    );
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
    let written = log.text();
    assert!(
        written.contains(conch_voice::session::SPEAKERS_NOT_OPENED),
        "{written}"
    );
    assert!(!written.contains("_FAKE_name"), "{written}");
    assert!(!rig.events.text().contains("_FAKE_name"));
}

/// #1631: without `--no-mute-key` the mute key mutes, as the TUI relies on; with it, the
/// key changes nothing, so a session the owner muted (the desktop's lock) stays muted. The
/// deafen key struck after the mute key is the barrier: keys come off one pipe in order, so
/// once it has been taken, the mute key before it has been taken too.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn the_mute_key_mutes_unless_the_owner_started_the_helper_with_no_mute_key() {
    // As the TUI starts it: the key toggles the mute.
    let mut rig = ManagedRig::start().await;
    rig.send_start();
    rig.ready().await;
    rig.strike_mute();
    rig.until("muted by the key", |rig| rig.state().unwrap().muted)
        .await;
    rig.close();
    assert_eq!(rig.exit_code().await, 0);

    // As the desktop starts it: muted by the owner, then the key is struck.
    let setup = ManagedSetup {
        no_mute_key: true,
        ..ManagedSetup::default()
    };
    let mut rig = ManagedRig::start_with(Stub::start().await, setup, |_| {}).await;
    rig.send_start();
    rig.ready().await;
    rig.send(&ManagedRig::command("set_mute", 2, json!({"muted": true})));
    assert!(rig.ack(2).await.ok);
    assert!(rig.state().unwrap().muted);
    rig.strike_mute();
    rig.strike_deafen();
    rig.until("the deafen key taken", |rig| rig.state().unwrap().deafened)
        .await;
    assert!(
        rig.state().unwrap().muted,
        "the mute key unmuted the session"
    );
    assert_eq!(
        rig.sdk.count(Call::Unmute),
        0,
        "the mute key unmuted the track"
    );
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
}

/// #2632: with `--keys-dir` the keys are the computer's. They are read from the `voice.toml`
/// of that directory and the configuration directory's own `[keys]` is not read: a
/// directory that binds the other's mute key to deafen makes that key deafen; one with no
/// `voice.toml` binds no key at all, so push-to-talk says it is not set up; and one whose
/// `voice.toml` is refused fails the start as a refused configuration does, in place of
/// running on the configuration directory's keys.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn with_a_keys_dir_the_keys_are_its_own_and_the_configuration_directorys_are_not_read() {
    let swapped = KEYS_TOML
        .replace("mute", "MUTE")
        .replace("deafen", "mute")
        .replace("MUTE", "deafen");
    let setup = ManagedSetup {
        voice_toml: Some("[keys]\ndevice = true\ntalk = \"KEY_FAKE_LEGACY\"\n".to_owned()),
        keys_dir: Some(Some(swapped)),
        ..ManagedSetup::default()
    };
    let mut rig = ManagedRig::start_with(Stub::start().await, setup, |_| {}).await;
    rig.send_start();
    rig.ready().await;
    // The configuration directory's mute key.
    rig.strike_mute();
    rig.until("deafened by the key", |rig| rig.state().unwrap().deafened)
        .await;
    assert!(
        !rig.state().unwrap().muted,
        "the configuration directory's own keys were read"
    );
    rig.close();
    assert_eq!(rig.exit_code().await, 0);

    let setup = ManagedSetup {
        keys_dir: Some(None),
        ..ManagedSetup::default()
    };
    let mut rig = ManagedRig::start_with(Stub::start().await, setup, |_| {}).await;
    rig.send_start();
    rig.until("connected with no key bound", |rig| {
        rig.state().is_some_and(|state| {
            state.phase.as_str() == "connected" && state.ptt.as_str() == "not_configured"
        })
    })
    .await;
    rig.close();
    assert_eq!(rig.exit_code().await, 0);

    let setup = ManagedSetup {
        keys_dir: Some(Some("[keys]\ntalk = \"KEY_FAKE_NO_SUCH_KEY\"\n".to_owned())),
        ..ManagedSetup::default()
    };
    let mut rig = ManagedRig::start_with(Stub::start().await, setup, |_| {}).await;
    rig.send_start();
    rig.until_phase("failed").await;
    assert_eq!(
        rig.state().unwrap().reason,
        Some(VoiceControlReason::BadConfig)
    );
    // The owner is told the reason and nothing of what the file says.
    assert!(!rig.events.text().contains("KEY_FAKE_NO_SUCH_KEY"));
    assert_eq!(rig.exit_code().await, 1);
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn private_calls_use_the_call_route_and_close_on_leave_ending_or_revocation() {
    for disconnect in [
        None,
        Some(DisconnectReason::RoomDeleted),
        Some(DisconnectReason::ParticipantRemoved),
    ] {
        let mut rig = ManagedRig::start().await;
        let schema = "conch.voice_control.v4";
        let call = "k3Jx9dQ0mT7vB2nYw5LcRg";
        let mut start = rig.start_command();
        start.as_object_mut().unwrap().remove("channel");
        start["schema"] = json!(schema);
        start["call"] = json!(call);
        rig.conchd.next_session(Reply::Json(200, json!({
            "schema": "conch.private_call_session.v1", "call_id": call, "revision": 2,
            "livekit_url": "ws://127.0.0.1:7880", "identity": "p7",
            "room": "private-room", "token": "fake-private-grant", "expires_at": "2035-01-01T00:00:00Z"
        }).to_string()));
        rig.send(&start);
        rig.until("connected in the private call", |rig| {
            rig.lines().iter().any(|line| {
                serde_json::from_str::<Value>(line)
                    .is_ok_and(|event| event["schema"] == schema && event["phase"] == "connected")
            })
        })
        .await;
        assert_eq!(rig.sdk.tokens(), ["fake-private-grant"]);
        assert!(
            rig.lines().iter().any(
                |line| serde_json::from_str::<Value>(line).is_ok_and(|event| {
                    event["phase"] == "connected"
                        && event["processing"]
                            == json!({"echo_cancellation": false, "noise_suppression": false})
                })
            )
        );
        if let Some(reason) = disconnect {
            rig.sdk.disconnect(reason);
        } else {
            rig.send(&json!({"schema": schema, "kind": "leave", "id": 2}));
        }
        assert_eq!(
            rig.exit_code().await,
            i32::from(disconnect == Some(DisconnectReason::ParticipantRemoved))
        );
        assert_eq!(rig.sdk.closed(), 1);
        assert_eq!(
            rig.conchd
                .requests()
                .iter()
                .map(|request| request.target.as_str())
                .collect::<Vec<_>>(),
            ["/v1/whoami", "/v1/calls/k3Jx9dQ0mT7vB2nYw5LcRg/session"]
        );
        assert!(
            !rig.lines()
                .iter()
                .any(|line| line.contains("fake-private-grant"))
        );
    }
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_refused_private_call_opens_no_livekit_room() {
    let mut rig = ManagedRig::start().await;
    let mut start = rig.start_command();
    start.as_object_mut().unwrap().remove("channel");
    start["schema"] = json!("conch.voice_control.v4");
    start["call"] = json!("k3Jx9dQ0mT7vB2nYw5LcRg");
    rig.conchd
        .next_session(Reply::error(409, "call_state_changed"));
    rig.send(&start);
    assert_eq!(rig.exit_code().await, 1);
    assert!(rig.sdk.tokens().is_empty());
    assert_eq!(rig.mic_opened(), 0);
    assert_eq!(
        rig.conchd
            .requests()
            .last()
            .map(|request| request.target.as_str()),
        Some("/v1/calls/k3Jx9dQ0mT7vB2nYw5LcRg/session")
    );
}
