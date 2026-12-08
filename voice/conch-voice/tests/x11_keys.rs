//! The XWayland key source against a real X server (issue #2657): the key device cannot be
//! opened, so the watcher reads the bound keys from the server's raw input events, and the
//! test injects Right Ctrl and Mouse 4 through the XTEST extension, with no window of its
//! own and nothing focused.
//!
//! **It needs an X server with XInput 2 and XTEST, named by `CONCH_TEST_X11_DISPLAY`**
//! (`:99`, say, for `Xvfb :99`). CI's rust job starts Xvfb and sets it. Without the variable
//! each test says so on standard error and passes, so that `cargo test` on a machine with
//! no X server, or one whose real display should not be touched, still passes. Never point
//! it at the display a person is using: the presses are injected there.
//!
//! No test here opens or lists anything under `/dev/input`: the configured device is a
//! made-up name that is not there.

#![cfg(target_os = "linux")]
#![allow(clippy::unwrap_used, clippy::expect_used)]

mod support;

use std::ffi::OsString;
use std::path::PathBuf;
use std::time::Duration;

use conch_voice::keydev::{self, DeviceRule, DeviceState, KeyTimings};
use conch_voice::session::Input;
use conch_voice_control::{Key, KeyAction, KeyBindings, KeyEvent};
use tokio::sync::mpsc;
use x11rb::connection::Connection;
use x11rb::protocol::xproto;
use x11rb::protocol::xtest::ConnectionExt as _;
use x11rb::rust_connection::RustConnection;

use support::managed::{ManagedRig, ManagedSetup};
use support::stub::Stub;

/// The variable that names the test X server.
const DISPLAY_ENV: &str = "CONCH_TEST_X11_DISPLAY";

/// A keyboard that is not there, so the source cannot be the device.
const NO_SUCH_KEYBOARD: &str = "/dev/input/by-id/conch-voice-test-no-such-keyboard-event-kbd";

/// Right Ctrl and Left Ctrl as X keycodes (evdev 97 and 29, plus 8).
const RIGHT_CTRL: u8 = 105;
const LEFT_CTRL: u8 = 37;
/// Mouse 4: X button 8, evdev `BTN_SIDE` (275).
const MOUSE_4: u8 = 8;

fn display() -> Option<String> {
    let display = std::env::var(DISPLAY_ENV).ok().filter(|d| !d.is_empty());
    if display.is_none() {
        eprintln!("{DISPLAY_ENV} is not set: no X server to test the XWayland key source on");
    }
    display
}

/// Talk on Right Ctrl, mute on Mouse 4, as the desktop saves them.
fn bindings() -> KeyBindings {
    KeyBindings::new(
        Some("KEY_RIGHTCTRL".parse().unwrap()),
        Some("275".parse().unwrap()),
        None,
    )
    .unwrap()
}

fn quick() -> KeyTimings {
    KeyTimings {
        first_wait: Duration::from_millis(20),
        longest_wait: Duration::from_millis(200),
    }
}

async fn next(received: &mut mpsc::UnboundedReceiver<Input>) -> Input {
    tokio::time::timeout(Duration::from_secs(10), received.recv())
        .await
        .expect("an input within 10 s")
        .expect("the watcher is running")
}

async fn key(received: &mut mpsc::UnboundedReceiver<Input>) -> KeyEvent {
    match next(received).await {
        Input::Key(event) => event,
        Input::KeyDevice(state) => panic!("a key event, not a device state: {state:?}"),
        _ => panic!("a key event"),
    }
}

/// The test's own connection, which injects input through XTEST.
struct Injector {
    connection: RustConnection,
    root: xproto::Window,
}

impl Injector {
    fn connect(display: &str) -> Self {
        let (connection, screen) = x11rb::connect(Some(display)).unwrap();
        let root = connection.setup().roots[screen].root;
        Self { connection, root }
    }

    fn fake(&self, kind: u8, detail: u8) {
        self.connection
            .xtest_fake_input(kind, detail, x11rb::CURRENT_TIME, self.root, 0, 0, 0)
            .unwrap()
            .check()
            .unwrap();
    }

    fn key(&self, keycode: u8, down: bool) {
        let kind = if down {
            xproto::KEY_PRESS_EVENT
        } else {
            xproto::KEY_RELEASE_EVENT
        };
        self.fake(kind, keycode);
    }

    fn button(&self, button: u8, down: bool) {
        let kind = if down {
            xproto::BUTTON_PRESS_EVENT
        } else {
            xproto::BUTTON_RELEASE_EVENT
        };
        self.fake(kind, button);
    }
}

/// A watcher started the way `join` and `managed` start it: the event-device rule, a device
/// that cannot be opened, and a display.
fn watch(display: &str) -> mpsc::UnboundedReceiver<Input> {
    let (inputs, received) = mpsc::unbounded_channel();
    keydev::spawn(
        PathBuf::from(NO_SUCH_KEYBOARD),
        bindings(),
        DeviceRule::EventDevice,
        quick(),
        Some(OsString::from(display)),
        inputs,
    )
    .unwrap();
    received
}

#[tokio::test]
async fn right_ctrl_and_mouse_4_held_elsewhere_reach_the_session_as_talk_and_mute() {
    let Some(display) = display() else { return };
    let mut received = watch(&display);
    // The source is ready only once the raw events are selected, so nothing injected after
    // this is missed.
    assert!(
        matches!(
            next(&mut received).await,
            Input::KeyDevice(DeviceState::Ready)
        ),
        "the XWayland source says it is ready first"
    );
    let injector = Injector::connect(&display);

    // A key that is not bound comes to nothing; Right Ctrl is talk, down and then up.
    injector.key(LEFT_CTRL, true);
    injector.key(LEFT_CTRL, false);
    injector.key(RIGHT_CTRL, true);
    let press = KeyEvent {
        key: Key::Talk,
        action: KeyAction::Press,
    };
    assert_eq!(key(&mut received).await, press);
    injector.key(RIGHT_CTRL, false);
    let release = KeyEvent {
        key: Key::Talk,
        action: KeyAction::Release,
    };
    assert_eq!(key(&mut received).await, release);

    // Mouse 4 is the mute binding, `275` in the configuration.
    injector.button(MOUSE_4, true);
    injector.button(MOUSE_4, false);
    assert_eq!(
        key(&mut received).await,
        KeyEvent {
            key: Key::Mute,
            action: KeyAction::Press
        }
    );
    assert_eq!(
        key(&mut received).await,
        KeyEvent {
            key: Key::Mute,
            action: KeyAction::Release
        }
    );

    // And nothing else came: Left Ctrl was never passed on.
    assert!(received.try_recv().is_err());
}

#[tokio::test]
async fn with_no_x_server_the_device_watcher_says_why_as_before() {
    // A display nobody listens on: the source is not offered, and the device's watcher
    // reports that it cannot open the device, as it does with no display at all. Needs no
    // X server, so it always runs.
    let (inputs, mut received) = mpsc::unbounded_channel();
    keydev::spawn(
        PathBuf::from(NO_SUCH_KEYBOARD),
        bindings(),
        DeviceRule::EventDevice,
        quick(),
        Some(OsString::from(":4093")),
        inputs,
    )
    .unwrap();
    match next(&mut received).await {
        Input::KeyDevice(DeviceState::Missing(problem)) => {
            assert_eq!(problem.code(), "cannot_open");
        }
        Input::KeyDevice(state) => panic!("the device is missing, not {state:?}"),
        _ => panic!("a device state first"),
    }
}

/// The path the desktop app takes (#2657's failed real-machine run): `managed`, started as
/// the app starts it (`--keys-dir` with the computer's keys, `--no-mute-key`), with a key
/// device it cannot open and `DISPLAY` in its environment. The helper must choose XWayland
/// on its own, say `ptt: ready`, transmit while Right Ctrl is held and stop at its release.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn managed_with_an_unopenable_device_and_a_display_talks_through_xwayland() {
    let Some(display) = display() else { return };
    let setup = ManagedSetup {
        voice_toml: None,
        keyboard: false,
        no_mute_key: true,
        keys_dir: Some(Some(format!(
            "[keys]\ndevice = \"{NO_SUCH_KEYBOARD}\"\ntalk = \"KEY_RIGHTCTRL\"\n"
        ))),
        display: Some(display.clone()),
        ..ManagedSetup::default()
    };
    let mut rig = ManagedRig::start_with(Stub::start().await, setup, |_| {}).await;
    rig.send_start();
    rig.until(
        "connected, with push-to-talk ready through XWayland",
        |rig| {
            rig.state().is_some_and(|state| {
                state.phase.as_str() == "connected"
                    && state.ptt.as_str() == "ready"
                    && state.capture.as_str() == "on"
                    && state.blocked.is_empty()
            })
        },
    )
    .await;
    assert!(!rig.state().unwrap().transmitting);

    let injector = Injector::connect(&display);
    injector.key(RIGHT_CTRL, true);
    rig.transmitting().await;
    injector.key(RIGHT_CTRL, false);
    rig.until("not transmitting after the release", |rig| {
        rig.state().is_some_and(|state| !state.transmitting)
    })
    .await;
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
}
