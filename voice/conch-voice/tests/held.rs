//! What ends a transmission ends it however busy the session loop is (issue #3750). The loop
//! is held on purpose here ([`support::held::Held`]), as a sound device that is slow to open
//! would hold it, and the frames the track was handed are counted exactly: the microphone
//! numbers them and tokio's clock is paused, so that time passes only when every other task
//! of the client has done what it had to do.

#![allow(clippy::unwrap_used, clippy::expect_used)]

mod support;

use std::sync::Arc;
use std::sync::atomic::Ordering;
use std::time::Duration;

use conch_voice::keydev::{DeviceState, Problem};
use conch_voice::managed::Control;
use conch_voice::sdk::{DisconnectReason, SdkEvent};
use conch_voice::session::{Input, Timings};
use conch_voice::transmit::TxClock;
use conch_voice_audio::FRAME_MS;
use conch_voice_control::LineCommand::{self, Deafen, Down, Mute, Quit, Up};
use conch_voice_control::{DEFAULT_OPEN_HANG_MS, Key, KeyAction, KeyEvent, TalkMode};

use support::fake::Call;
use support::script::{After, Played, Script, openings, play};
use support::{Rig, Setup};

/// The release tail, in frames.
const TAIL: u64 = 2;
/// How long the loop is held after the act: half a second.
const BUSY: u64 = 50;
/// In open mode: the quiet before an opening ends, in frames.
const HANG: u64 = (DEFAULT_OPEN_HANG_MS / FRAME_MS) as u64;
/// In open mode: the loud frames before the gate opens.
const ATTACK: u64 = 4;

/// A client whose microphone is always loud, joined, with the clock paused.
async fn speaking() -> (Rig, Arc<Played>) {
    let (mic, played) = Script::make(&[(100_000, true)], After::Quiet);
    let setup = Setup {
        microphone: Some(mic),
        release_tail_ms: (TAIL * u64::from(FRAME_MS)) as u32,
        key_device: Some("the-test-keyboard".to_owned()),
        timings: Timings {
            transmit_clock: played.clock(),
            ..support::quick()
        },
        ..Setup::default()
    };
    let rig = play(setup, &played).await;
    rig.input(Input::KeyDevice(DeviceState::Ready));
    (rig, played)
}

/// A client in open mode whose microphone plays this script, joined, with the clock paused.
/// The transmit task goes by `clock`, or if there is none by tokio's.
async fn listening(
    parts: &[(u64, bool)],
    after: After,
    clock: impl FnOnce(&Arc<Played>) -> TxClock,
) -> (Rig, Arc<Played>) {
    let (mic, played) = Script::make(parts, after);
    let setup = Setup {
        talk_mode: TalkMode::Open,
        microphone: Some(mic),
        release_tail_ms: (TAIL * u64::from(FRAME_MS)) as u32,
        timings: Timings {
            transmit_clock: clock(&played),
            ..support::quick()
        },
        ..Setup::default()
    };
    let rig = play(setup, &played).await;
    (rig, played)
}

/// Waits until the microphone has given `more` frames, and is well between two of them: what
/// the test does next is done before the next frame is read. Says how many it has given,
/// which is the next one's number.
async fn after_frames(played: &Played, more: u64) -> u64 {
    let read = || played.frames.load(Ordering::SeqCst);
    let until = read() + more;
    while read() < until {
        tokio::time::sleep(Duration::from_millis(1)).await;
    }
    tokio::time::sleep(Duration::from_millis(3)).await;
    assert_eq!(read(), until, "a frame every {FRAME_MS} ms");
    until
}

/// A press whose first frame is the next one read, ten frames ago. Gives that frame's
/// number and the next one's.
async fn pressed(rig: &Rig, played: &Played) -> (u64, u64) {
    let first = after_frames(played, 5).await;
    rig.line(Down);
    let next = after_frames(played, 10).await;
    assert_eq!(openings(rig), [(first, next - 1)], "the press sends");
    (first, next)
}

/// Nothing was sent on a muted track, and the track was muted before `stopped` was reported.
fn assert_in_order(rig: &Rig) {
    assert_eq!(rig.sdk.frames_while_muted(), 0);
    assert!(rig.sdk.is_muted());
}

fn key(key: Key, action: KeyAction) -> Input {
    Input::Key(KeyEvent { key, action })
}

/// Everything that ends a transmission, done while the session loop is held: after a release
/// the release tail is sent and not a frame more, and after everything else nothing. When the
/// loop runs again the one transmission is reported `stopped`, and nothing more is sent.
#[tokio::test]
async fn what_ends_a_transmission_ends_it_while_the_session_loop_is_held() {
    enum Act {
        Input(Input),
        Sdk(SdkEvent),
    }
    use Act::{Input as Does, Sdk};
    let acts = [
        ("up", TAIL, Does(Input::Line(Up))),
        (
            "the talk key's release",
            TAIL,
            Does(key(Key::Talk, KeyAction::Release)),
        ),
        (
            "the key device lost",
            0,
            Does(Input::KeyDevice(DeviceState::Lost(Problem::Ended))),
        ),
        ("mute", 0, Does(Input::Line(Mute))),
        ("the mute key", 0, Does(key(Key::Mute, KeyAction::Press))),
        ("deafen", 0, Does(Input::Line(Deafen))),
        (
            "the deafen key",
            0,
            Does(key(Key::Deafen, KeyAction::Press)),
        ),
        (
            "set_mute",
            0,
            Does(Input::Control(Control::SetMute { id: 1, muted: true })),
        ),
        (
            "set_deafen",
            0,
            Does(Input::Control(Control::SetDeafen {
                id: 1,
                deafened: true,
            })),
        ),
        (
            "set_talk_mode",
            0,
            Does(Input::Control(Control::SetTalkMode {
                id: 1,
                talk_mode: TalkMode::Open,
            })),
        ),
        (
            "the permission to talk taken back",
            0,
            Sdk(SdkEvent::PermissionChanged {
                microphone: false,
                share_audio: true,
            }),
        ),
        ("an interrupted connection", 0, Sdk(SdkEvent::Reconnecting)),
        (
            "the end of the connection",
            0,
            Sdk(SdkEvent::Disconnected(DisconnectReason::Lost)),
        ),
    ];
    // What each of them left to be sent while the loop was held, where that is wrong.
    let mut wrong = Vec::new();
    for (what, tail, act) in acts {
        let (rig, played) = speaking().await;
        let (first, next) = pressed(&rig, &played).await;

        rig.session_loop.hold();
        match act {
            Does(input) => rig.input(input),
            Sdk(event) => assert!(rig.sdk.emit(event)),
        }
        after_frames(&played, BUSY).await;
        assert_eq!(rig.sdk.count(Call::Mute), 1, "{what}: the loop has not run");
        let expected = [(first, next + tail - 1)];
        if openings(&rig) != expected {
            wrong.push((what, tail, openings(&rig)));
            tokio::time::resume();
            continue;
        }

        rig.session_loop.let_go();
        after_frames(&played, BUSY).await;
        assert_eq!(openings(&rig), expected, "{what}, after the loop ran again");
        tokio::time::resume();
        rig.reported(2).await;
        assert_eq!(rig.conchd.reported(), ["started", "stopped"], "{what}");
        assert_in_order(&rig);
    }
    assert!(wrong.is_empty(), "with the loop held: {wrong:#?}");
}

/// Leaving, by each of its ways, while the session loop is held: nothing more is sent, not
/// even the release tail, as when the loop is free. The client then leaves as ever.
#[tokio::test]
async fn nothing_is_sent_after_a_leave_while_the_session_loop_is_held() {
    let acts = [
        ("leave", Input::Control(Control::Leave { id: 1 })),
        ("the owner lost", Input::OwnerLost),
        ("quit", Input::Line(Quit)),
        ("the end of input", Input::Eof),
        ("a signal", Input::Signal),
    ];
    let mut wrong = Vec::new();
    for (what, act) in acts {
        let (rig, played) = speaking().await;
        let (first, next) = pressed(&rig, &played).await;

        rig.session_loop.hold();
        rig.input(act);
        after_frames(&played, BUSY).await;
        if openings(&rig) != [(first, next - 1)] {
            wrong.push((what, openings(&rig)));
            tokio::time::resume();
            continue;
        }

        rig.session_loop.let_go();
        tokio::time::resume();
        let (result, ended) = rig.ended().await;
        result.unwrap();
        assert_eq!(ended.conchd.reported(), ["started", "stopped"], "{what}");
        assert_eq!(ended.sdk.frames(), next - first, "{what}: nothing after");
        assert_eq!(ended.sdk.frames_while_muted(), 0);
    }
    assert!(wrong.is_empty(), "with the loop held: {wrong:#?}");
}

/// A press that waits behind the held loop, and whose release waits behind it too, sends
/// nothing: all there is to send by then was captured after the release. The next press is
/// heard as ever.
#[tokio::test]
async fn a_press_released_before_the_session_loop_got_to_it_sends_nothing() {
    let (rig, played) = speaking().await;
    after_frames(&played, 5).await;

    rig.session_loop.hold();
    rig.line(Down);
    after_frames(&played, 5).await;
    rig.line(Up);
    after_frames(&played, BUSY).await;
    rig.session_loop.let_go();
    after_frames(&played, BUSY).await;
    assert_eq!(openings(&rig), Vec::<(u64, u64)>::new());

    let first = after_frames(&played, 1).await;
    rig.line(Down);
    let next = after_frames(&played, 10).await;
    rig.line(Up);
    after_frames(&played, BUSY).await;
    assert_eq!(openings(&rig), [(first, next + TAIL - 1)]);
    tokio::time::resume();
    rig.reported(4).await;
    assert_eq!(
        rig.conchd.reported(),
        ["started", "stopped", "started", "stopped"]
    );
    assert_in_order(&rig);
}

/// A new press behind the release, both while the loop is held: the release is not lost, and
/// the press opens a transmission of its own once the loop gets to it.
#[tokio::test]
async fn a_press_after_the_release_opens_once_the_session_loop_gets_to_it() {
    let (rig, played) = speaking().await;
    let (first, next) = pressed(&rig, &played).await;

    rig.session_loop.hold();
    rig.line(Up);
    after_frames(&played, 5).await;
    rig.line(Down);
    let again = after_frames(&played, BUSY).await;
    assert_eq!(openings(&rig), [(first, next + TAIL - 1)]);

    rig.session_loop.let_go();
    let released = after_frames(&played, 10).await;
    rig.line(Up);
    after_frames(&played, BUSY).await;
    assert_eq!(
        openings(&rig),
        [(first, next + TAIL - 1), (again, released + TAIL - 1)]
    );
    tokio::time::resume();
    rig.reported(4).await;
    assert_eq!(
        rig.conchd.reported(),
        ["started", "stopped", "started", "stopped"]
    );
    assert_in_order(&rig);
}

/// Muted and unmuted while the loop is held, with the key down all the time: the mute is not
/// lost with the unmute behind it, and only a fresh press sends again.
#[tokio::test]
async fn a_mute_taken_back_while_the_session_loop_is_held_still_ends_the_transmission() {
    let (rig, played) = speaking().await;
    let (first, next) = pressed(&rig, &played).await;

    rig.session_loop.hold();
    rig.line(Mute);
    after_frames(&played, 5).await;
    rig.line(Mute);
    after_frames(&played, BUSY).await;
    rig.session_loop.let_go();
    after_frames(&played, BUSY).await;
    assert_eq!(openings(&rig), [(first, next - 1)]);

    rig.line(Up);
    let again = after_frames(&played, 5).await;
    rig.line(Down);
    let released = after_frames(&played, 10).await;
    rig.line(Up);
    after_frames(&played, BUSY).await;
    assert_eq!(
        openings(&rig),
        [(first, next - 1), (again, released + TAIL - 1)]
    );
    tokio::time::resume();
    rig.reported(4).await;
    assert_in_order(&rig);
}

/// What the machine ignores holds no frame back, however long it waits: the talk mode already
/// in force, unmuting what is not muted, another key's release, a key device that was never
/// there, and the permission to talk said again.
#[tokio::test]
async fn what_ends_nothing_holds_no_frame_back_while_the_session_loop_is_held() {
    let (rig, played) = speaking().await;
    let (first, _) = pressed(&rig, &played).await;

    rig.session_loop.hold();
    for input in [
        Input::Control(Control::SetTalkMode {
            id: 1,
            talk_mode: TalkMode::PushToTalk,
        }),
        Input::Control(Control::SetMute {
            id: 2,
            muted: false,
        }),
        Input::Control(Control::SetDeafen {
            id: 3,
            deafened: false,
        }),
        Input::Control(Control::GetState { id: 4 }),
        key(Key::Mute, KeyAction::Release),
        Input::KeyDevice(DeviceState::Missing(Problem::Ended)),
        Input::Line(LineCommand::Down),
        Input::UnknownLine,
    ] {
        rig.input(input);
    }
    assert!(rig.sdk.emit(SdkEvent::PermissionChanged {
        microphone: true,
        share_audio: false,
    }));
    let next = after_frames(&played, BUSY).await;
    assert_eq!(openings(&rig), [(first, next - 1)]);
}

/// In open mode the transmit task hears the quiet itself, so the release tail follows it at
/// once: the hang and the tail, and not a frame more. The talk key ends nothing there.
#[tokio::test]
async fn in_open_mode_quiet_ends_an_opening_while_the_session_loop_is_held() {
    const LOUD: u64 = HANG + 20;
    const QUIET: u64 = LOUD + 60;
    let parts = [(LOUD, false), (QUIET - LOUD, true)];
    let (rig, played) = listening(&parts, After::Quiet, Played::clock).await;
    after_frames(&played, LOUD + 10).await;
    rig.session_loop.hold();
    rig.line(Up);
    after_frames(&played, QUIET - LOUD + HANG + BUSY).await;
    let expected = [(LOUD + ATTACK, QUIET - 1 + HANG + TAIL)];
    assert_eq!(openings(&rig), expected);

    rig.session_loop.let_go();
    after_frames(&played, BUSY).await;
    assert_eq!(openings(&rig), expected);
    tokio::time::resume();
    rig.reported(2).await;
    assert_eq!(rig.conchd.reported(), ["started", "stopped"]);
    assert_in_order(&rig);
}

/// In open mode a mute ends an opening at once too, though the microphone stays loud and the
/// session loop is held.
#[tokio::test]
async fn in_open_mode_nothing_is_sent_after_a_mute_while_the_session_loop_is_held() {
    const LOUD: u64 = HANG + 20;
    let parts = [(LOUD, false), (100_000, true)];
    let (rig, played) = listening(&parts, After::Quiet, Played::clock).await;
    let next = after_frames(&played, LOUD + 20).await;
    let expected = [(LOUD + ATTACK, next - 1)];
    assert_eq!(openings(&rig), expected, "the onset sends");

    rig.session_loop.hold();
    rig.line(Mute);
    after_frames(&played, 100).await;
    assert_eq!(rig.sdk.count(Call::Mute), 1, "the loop has not run");
    assert_eq!(openings(&rig), expected);

    rig.session_loop.let_go();
    after_frames(&played, BUSY).await;
    assert_eq!(openings(&rig), expected, "after the loop ran again");
    tokio::time::resume();
    rig.reported(2).await;
    assert_eq!(rig.conchd.reported(), ["started", "stopped"]);
    assert_in_order(&rig);
}

/// In open mode a microphone that stops delivering ends the opening by the clock, the tail
/// included, while the session loop is held: when it delivers again, nothing is sent.
#[tokio::test]
async fn in_open_mode_a_stalled_microphone_ends_an_opening_while_the_session_loop_is_held() {
    const LOUD: u64 = HANG + 20;
    const STALL: u64 = LOUD + 30;
    let parts = [(LOUD, false), (STALL - LOUD, true)];
    // Well after the hang, the tail and the slack the tail has for a late frame.
    let again = Duration::from_secs(2);
    let (rig, played) = listening(&parts, After::Trickle(again), |_| TxClock::real()).await;
    after_frames(&played, LOUD + 20).await;

    rig.session_loop.hold();
    tokio::time::sleep(again * 3).await;
    let given = played.frames.load(Ordering::SeqCst);
    assert!(given > STALL, "it delivers again: {given}");
    let expected = [(LOUD + ATTACK, STALL - 1)];
    assert_eq!(openings(&rig), expected);

    rig.session_loop.let_go();
    tokio::time::sleep(again * 2).await;
    assert_eq!(openings(&rig), expected, "after the loop ran again");
    tokio::time::resume();
    rig.reported(2).await;
    assert_eq!(rig.conchd.reported(), ["started", "stopped"]);
    assert_in_order(&rig);
}

/// In open mode an onset and its quiet that both wait behind the held loop send nothing, as
/// for a press released before the loop got to it. The next onset is heard as ever.
#[tokio::test]
async fn in_open_mode_sound_that_is_over_before_the_session_loop_got_to_it_sends_nothing() {
    const LOUD: u64 = HANG + 20;
    const QUIET: u64 = LOUD + 30;
    const NEXT: u64 = QUIET + HANG + 2 * BUSY;
    const END: u64 = NEXT + 30;
    let parts = [
        (LOUD, false),
        (QUIET - LOUD, true),
        (NEXT - QUIET, false),
        (END - NEXT, true),
    ];
    let (rig, played) = listening(&parts, After::Quiet, Played::clock).await;
    after_frames(&played, LOUD - 5).await;

    rig.session_loop.hold();
    let now = after_frames(&played, QUIET + HANG + BUSY - (LOUD - 5)).await;
    assert_eq!(rig.sdk.frames(), 0, "the loop has not opened the gate");
    rig.session_loop.let_go();
    after_frames(&played, NEXT - now).await;
    assert_eq!(openings(&rig), [], "nothing of what was over");

    after_frames(&played, END - NEXT + HANG + BUSY).await;
    assert_eq!(openings(&rig), [(NEXT + ATTACK, END - 1 + HANG + TAIL)]);
    tokio::time::resume();
    rig.reported(4).await;
    let twice = ["started", "stopped", "started", "stopped"];
    assert_eq!(rig.conchd.reported(), twice);
    assert_in_order(&rig);
}
