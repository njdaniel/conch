//! The XWayland key source against a real X server (issue #2657): the key device cannot be
//! opened, so the watcher reads the bound keys from the server's raw input events, and the
//! test injects Right Ctrl and Mouse 4 through the XTEST extension, with no window of its
//! own and nothing focused.
//!
//! **It needs an X server with XInput 2 and XTEST, named by `CONCH_TEST_X11_DISPLAY`**
//! (`:99`, say, for `Xvfb :99`). CI's rust job starts its own Xvfb and sets it. Without the
//! variable each test says so on standard error and passes, so that `cargo test` on a
//! machine with no X server, or one whose real display should not be touched, still passes;
//! **in CI (`CI=true`) a missing or empty variable fails instead**, so that the coverage
//! cannot vanish unseen. Never point it at the display a person is using: the presses are
//! injected there.
//!
//! The tests that use the server take [`SERVER`] first, one at a time: every client of a
//! display sees every raw event on it, so two tests injecting at once would hear each
//! other's keys.
//!
//! No test here opens or lists anything under `/dev/input`: the configured device is a
//! made-up name that is not there.

#![cfg(target_os = "linux")]
#![allow(clippy::unwrap_used, clippy::expect_used)]

mod support;

use std::path::PathBuf;
use std::time::Duration;

use conch_voice::keydev::{self, DeviceRule, DeviceState, KeyTimings, X11Target};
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

/// One test at a time on the test server.
static SERVER: tokio::sync::Mutex<()> = tokio::sync::Mutex::const_new(());

fn display() -> Option<String> {
    let display = std::env::var(DISPLAY_ENV).ok().filter(|d| !d.is_empty());
    if display.is_none() {
        assert!(
            std::env::var("CI").as_deref() != Ok("true"),
            "{DISPLAY_ENV} is not set in CI: the XWayland key source would go untested"
        );
        eprintln!("{DISPLAY_ENV} is not set: no X server to test the XWayland key source on");
    }
    display
}

/// The same display in the `unix:N` form, which the desktop's listing also accepts: the
/// helper must reach the same socket through it.
fn unix_form(display: &str) -> String {
    format!("unix{}", display.strip_prefix("unix").unwrap_or(display))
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

/// The X11 target for `display`, with no authority file (Xvfb needs none).
fn target(display: &str) -> X11Target {
    X11Target {
        display: display.into(),
        authority: None,
    }
}

/// Waits half a second with the key held and asserts nothing came: a hold ends only on its
/// release.
async fn held_quietly(received: &mut mpsc::UnboundedReceiver<Input>) {
    let quiet = tokio::time::timeout(Duration::from_millis(500), received.recv()).await;
    assert!(quiet.is_err(), "a held key was given up while still down");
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
        Some(target(display)),
        inputs,
    )
    .unwrap();
    received
}

#[tokio::test]
async fn right_ctrl_and_mouse_4_held_elsewhere_reach_the_session_as_talk_and_mute() {
    let Some(display) = display() else { return };
    let _server = SERVER.lock().await;
    // The helper is given the `unix:N` form; the injector uses the variable as it is.
    let mut received = watch(&unix_form(&display));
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
    // Held for a while: nothing but its release may end it.
    // for released while it is down.
    held_quietly(&mut received).await;
    injector.key(RIGHT_CTRL, false);
    let release = KeyEvent {
        key: Key::Talk,
        action: KeyAction::Release,
    };
    assert_eq!(key(&mut received).await, release);

    // Mouse 4 is the mute binding, `275` in the configuration, held a while too.
    injector.button(MOUSE_4, true);
    assert_eq!(
        key(&mut received).await,
        KeyEvent {
            key: Key::Mute,
            action: KeyAction::Press
        }
    );
    held_quietly(&mut received).await;
    injector.button(MOUSE_4, false);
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
    // A display nobody listens on, and remote displays: the source is not offered, and the
    // device's watcher reports that it cannot open the device, as it does with no display at
    // all. Needs no X server, so it always runs.
    //
    // #2657 review: a TCP display is refused without a connection. A listener stands where
    // `localhost:N` would lead (port 6000 + N), and it must never be connected to.
    let listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
    listener.set_nonblocking(true).unwrap();
    let port = listener.local_addr().unwrap().port();
    let tcp_displays = match port.checked_sub(6000) {
        Some(number) => vec![format!("localhost:{number}"), format!("127.0.0.1:{number}")],
        None => Vec::new(),
    };
    for display in [":4093".to_owned()].into_iter().chain(tcp_displays) {
        let (inputs, mut received) = mpsc::unbounded_channel();
        keydev::spawn(
            PathBuf::from(NO_SUCH_KEYBOARD),
            bindings(),
            DeviceRule::EventDevice,
            quick(),
            Some(target(&display)),
            inputs,
        )
        .unwrap();
        match next(&mut received).await {
            Input::KeyDevice(DeviceState::Missing(problem)) => {
                assert_eq!(problem.code(), "cannot_open", "{display}");
            }
            Input::KeyDevice(state) => panic!("{display}: the device is missing, not {state:?}"),
            _ => panic!("{display}: a device state first"),
        }
    }
    assert!(listener.accept().is_err(), "a TCP display was connected to");
}

/// The path the desktop app takes (#2657's failed real-machine run): `managed`, started as
/// the app starts it (`--keys-dir` with the computer's keys, `--no-mute-key`), with a key
/// device it cannot open and `DISPLAY` in its environment. The helper must choose XWayland
/// on its own, say `ptt: ready`, transmit while Right Ctrl is held and stop at its release.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn managed_with_an_unopenable_device_and_a_display_talks_through_xwayland() {
    let Some(display) = display() else { return };
    let _server = SERVER.lock().await;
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
    // Still transmitting while held.
    tokio::time::sleep(Duration::from_millis(500)).await;
    assert!(
        rig.state().unwrap().transmitting,
        "the hold was given up while held"
    );
    injector.key(RIGHT_CTRL, false);
    rig.until("not transmitting after the release", |rig| {
        rig.state().is_some_and(|state| !state.transmitting)
    })
    .await;
    rig.close();
    assert_eq!(rig.exit_code().await, 0);
}

/// An X server of the test's own, started with `-auth`, so that it refuses a client without
/// the cookie; killed when dropped.
struct CookieServer {
    child: std::process::Child,
    number: String,
}

impl CookieServer {
    /// Starts `Xvfb` on a display it picks (`-displayfd 1`: it writes the number to its
    /// standard output once it accepts connections), with `authority` as its cookies.
    fn start(authority: &std::path::Path) -> Self {
        let mut child = std::process::Command::new("Xvfb")
            .args(["-displayfd", "1", "-nolisten", "tcp", "-auth"])
            .arg(authority)
            .stdin(std::process::Stdio::null())
            .stdout(std::process::Stdio::piped())
            .stderr(std::process::Stdio::null())
            .spawn()
            .expect("Xvfb runs where CONCH_TEST_X11_DISPLAY is set");
        let stdout = child.stdout.take().unwrap();
        let (said, number) = std::sync::mpsc::channel();
        std::thread::spawn(move || {
            let mut line = String::new();
            let _ = std::io::BufRead::read_line(&mut std::io::BufReader::new(stdout), &mut line);
            let _ = said.send(line.trim().to_owned());
        });
        let number = number.recv_timeout(Duration::from_secs(20));
        let mut server = Self {
            child,
            number: String::new(),
        };
        server.number = number.expect("Xvfb said its display number");
        assert!(
            !server.number.is_empty() && server.number.bytes().all(|b| b.is_ascii_digit()),
            "Xvfb's display number"
        );
        server
    }
}

impl Drop for CookieServer {
    /// Stops it with SIGTERM, so that it removes its socket, and waits; SIGKILL only if it
    /// has not ended within five seconds.
    fn drop(&mut self) {
        let pid = rustix::process::Pid::from_child(&self.child);
        let _ = rustix::process::kill_process(pid, rustix::process::Signal::TERM);
        let until = std::time::Instant::now() + Duration::from_secs(5);
        while std::time::Instant::now() < until {
            if let Ok(Some(_)) = self.child.try_wait() {
                return;
            }
            std::thread::sleep(Duration::from_millis(20));
        }
        let _ = self.child.kill();
        let _ = self.child.wait();
    }
}

/// An authority file of one wildcard `MIT-MAGIC-COOKIE-1` entry (any host, any display).
fn authority_file(path: &std::path::Path, cookie: &[u8]) {
    let mut bytes = 65535u16.to_be_bytes().to_vec();
    for field in [&b""[..], b"", b"MIT-MAGIC-COOKIE-1", cookie] {
        bytes.extend(u16::try_from(field.len()).unwrap().to_be_bytes());
        bytes.extend(field);
    }
    std::fs::write(path, bytes).unwrap();
}

/// #2657 review: against a server that requires a cookie, the helper connects with the one
/// in its authority file; with none, the wrong one or a missing file the server itself
/// refuses the setup (not a timeout, not a server gone); and the right one still works
/// after those refusals.
#[tokio::test]
async fn a_server_that_requires_a_cookie_is_reached_with_the_authority_files() {
    use conch_voice::keys_x11::{SetupError, XConnector};
    if display().is_none() {
        return;
    }
    let dir = tempfile::tempdir().unwrap();
    let right = dir.path().join("right");
    let wrong = dir.path().join("wrong");
    authority_file(&right, b"fake-cookie-0123");
    authority_file(&wrong, b"fake-cookie-9999");
    let server = CookieServer::start(&right);
    let open = |authority: Option<PathBuf>| {
        let target = X11Target {
            display: format!(":{}", server.number).into(),
            authority,
        };
        XConnector::new(&target).unwrap().open()
    };
    assert!(
        open(Some(right.clone())).is_ok(),
        "the right cookie is let in"
    );
    for (what, authority) in [
        ("no cookie", None),
        ("the wrong cookie", Some(wrong)),
        ("a missing file", Some(dir.path().join("missing"))),
    ] {
        assert!(
            matches!(open(authority), Err(SetupError::Rejected)),
            "{what} is refused by the server"
        );
    }
    assert!(
        open(Some(right)).is_ok(),
        "the right cookie is still let in"
    );
}
