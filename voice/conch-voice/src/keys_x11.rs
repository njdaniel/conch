//! The XWayland key source (issue #2657): the talk, mute and deafen keys read as X11 raw
//! input events, for a Wayland desktop whose keyboard's event device this user cannot read.
//!
//! On COSMIC, with its "Allow X11 apps to read keys" setting (`xwayland_eavesdropping`), the
//! compositor forwards key events to XWayland even while no X11 window has focus, and the X
//! server hands them to every client that selected raw events on the root window. That is
//! how other X11 applications get global push-to-talk there, and it needs no permission on
//! any device. `keydev::spawn` chooses this source only when the configured key device cannot
//! be opened and `DISPLAY` names a server with XInput 2 (`keydev::choose`); a readable event
//! device is always preferred.
//!
//! Input: the display to connect to (`DISPLAY`, read once by `main` into
//! [`crate::cli::Environment`]), the bindings, and the waits between attempts to connect.
//! Output: [`Input::Key`] and [`Input::KeyDevice`] to the session loop, exactly as the evdev
//! watcher sends them. Owns: one
//! thread and its connection to the X server.
//!
//! What it keeps:
//!
//! - **Only raw events are selected, on the root window, for every device**
//!   (`XI_RawKeyPress`, `XI_RawKeyRelease`, `XI_RawButtonPress`, `XI_RawButtonRelease`).
//!   The server may send each event twice, from the physical device and from its master;
//!   a press of a key already down, and a release of one already up, are not passed on.
//!   Nothing is grabbed (`XGrabKey` would take the key from the application that has focus),
//!   no window is made and nothing is sent to the server after the selection.
//! - **A key is the same key on either source.** An X keycode is the evdev code plus 8 (the
//!   offset every X server on Linux uses for evdev input), and the side buttons are X buttons
//!   8 and 9, `BTN_SIDE` and `BTN_EXTRA` (XWayland numbers every button past the third from
//!   8 up, in evdev order). So a binding saved as `KEY_RIGHTCTRL` (97) is X keycode 105 here,
//!   and Mouse 4 (275) is X button 8 ([`evdev_of_keycode`], [`evdev_of_button`]).
//! - **As little of what was read is kept as the evdev watcher keeps.** The server sends
//!   every key, as an event device does; each is reduced here at once to a [`KeyEvent`] of a
//!   configured key, or to nothing. Nothing here formats, logs or stores a key code, and the
//!   events `x11rb` parses have no `Debug` (its `extra-traits` feature is off). `x11rb`'s own
//!   read buffer holds the bytes of recent events until it is reused, as the kernel's does
//!   for an event device; that is not this program's to wipe.
//! - **An auto-repeat is not a press** (the `KeyRepeat` flag of a raw key press).
//! - **A lost connection is a lost device.** The session loop is told
//!   [`DeviceState::Lost`] first, so that the gate shuts as for a release; then the source
//!   connects again after a wait that doubles up to a bound, and says it is ready once it
//!   has. The loop is told once, as the evdev watcher tells it.
//!
//! What it cannot know: whether the compositor forwards keys while another application has
//! focus. With COSMIC's setting off (or on a desktop without one), XWayland sees keys only
//! while an X11 window has focus, so the source is open and hears nothing. That is a
//! property of the desktop; the owner has to say it, since nothing here can see it.

use std::ffi::OsStr;
use std::io;

use conch_voice_control::{Key, KeyAction, KeyBindings, KeyEvent};
use tokio::sync::mpsc;
use x11rb::connection::{Connection, RequestConnection};
use x11rb::errors::{ConnectError, ConnectionError, ReplyError};
use x11rb::protocol::Event;
use x11rb::protocol::xinput::{self, ConnectionExt as _};
use x11rb::rust_connection::RustConnection;

use crate::keydev::{DeviceState, KeyTimings, OsError, Problem};
use crate::session::Input;

/// What X adds to an evdev key code to make a keycode.
const KEYCODE_OFFSET: u32 = 8;
/// The largest X keycode (a keycode is one byte).
const KEYCODE_MAX: u32 = 255;
/// `BTN_LEFT`, `BTN_RIGHT` and `BTN_MIDDLE` in `linux/input-event-codes.h`.
const BTN_LEFT: u16 = 0x110;
const BTN_RIGHT: u16 = 0x111;
const BTN_MIDDLE: u16 = 0x112;
/// `BTN_SIDE`: Mouse 4, X button 8. The buttons after it follow in order.
const BTN_SIDE: u16 = 0x113;
/// The first X button past the wheel's four (4 to 7): `BTN_SIDE`.
const FIRST_SIDE_BUTTON: u32 = 8;
/// The last evdev button code XWayland gives an X button for (`BTN_TASK`, X button 12):
/// the mouse's own range, `BTN_MOUSE` to `BTN_TASK`.
const BTN_TASK: u16 = 0x117;

/// The evdev code of an X keycode, or `None` for a number no keycode is.
#[must_use]
pub fn evdev_of_keycode(keycode: u32) -> Option<u16> {
    if keycode <= KEYCODE_OFFSET || keycode > KEYCODE_MAX {
        return None;
    }
    u16::try_from(keycode - KEYCODE_OFFSET).ok()
}

/// The X keycode of an evdev key code, or `None` for a code X cannot express (above 247).
#[must_use]
pub fn keycode_of_evdev(code: u16) -> Option<u32> {
    let keycode = u32::from(code) + KEYCODE_OFFSET;
    (code != 0 && keycode <= KEYCODE_MAX).then_some(keycode)
}

/// The evdev code of an X button: 1 to 3 are the left, middle and right buttons, 4 to 7 the
/// wheel (no evdev key, so `None`), and 8 on are `BTN_SIDE` on.
#[must_use]
pub fn evdev_of_button(button: u32) -> Option<u16> {
    match button {
        1 => Some(BTN_LEFT),
        2 => Some(BTN_MIDDLE),
        3 => Some(BTN_RIGHT),
        _ if button >= FIRST_SIDE_BUTTON => {
            let code = u16::try_from(button - FIRST_SIDE_BUTTON)
                .ok()
                .and_then(|past| BTN_SIDE.checked_add(past))?;
            (code <= BTN_TASK).then_some(code)
        }
        _ => None,
    }
}

/// The X button of an evdev button code, or `None` for one that is not a mouse button.
#[must_use]
pub fn button_of_evdev(code: u16) -> Option<u32> {
    match code {
        BTN_LEFT => Some(1),
        BTN_MIDDLE => Some(2),
        BTN_RIGHT => Some(3),
        BTN_SIDE..=BTN_TASK => Some(FIRST_SIDE_BUTTON + u32::from(code - BTN_SIDE)),
        _ => None,
    }
}

/// One raw event, as far as this source looks at it: which kind, and the keycode or button.
/// It has no `Debug`, so that it cannot be printed.
#[derive(Clone, Copy, PartialEq, Eq)]
pub enum Raw {
    /// A key went down, by X keycode. Not an auto-repeat.
    KeyPress(u32),
    /// A key came up, by X keycode.
    KeyRelease(u32),
    /// A button went down, by X button number.
    ButtonPress(u32),
    /// A button came up, by X button number.
    ButtonRelease(u32),
}

/// Which binding an evdev code is, if any. The code goes no further than this comparison.
fn bound(bindings: &KeyBindings, code: u16) -> Option<Key> {
    let is = |binding: Option<conch_voice_control::KeyCode>| {
        binding.is_some_and(|key| key.code() == code)
    };
    if is(bindings.talk()) {
        Some(Key::Talk)
    } else if is(bindings.mute()) {
        Some(Key::Mute)
    } else if is(bindings.deafen()) {
        Some(Key::Deafen)
    } else {
        None
    }
}

/// The press or release of a configured key that a raw event is, or nothing.
#[must_use]
pub fn key_event(bindings: &KeyBindings, raw: Raw) -> Option<KeyEvent> {
    let (code, action) = match raw {
        Raw::KeyPress(keycode) => (evdev_of_keycode(keycode)?, KeyAction::Press),
        Raw::KeyRelease(keycode) => (evdev_of_keycode(keycode)?, KeyAction::Release),
        Raw::ButtonPress(button) => (evdev_of_button(button)?, KeyAction::Press),
        Raw::ButtonRelease(button) => (evdev_of_button(button)?, KeyAction::Release),
    };
    Some(KeyEvent {
        key: bound(bindings, code)?,
        action,
    })
}

/// The raw event an X event is, if it is one this source selected. The events are selected
/// for every device ([`XConnector`]), so the server may send one press twice: from the
/// physical (slave) device that made it, and again from its master. Both are taken here,
/// and the watcher passes on a press only for a key that is up and a release only for one
/// that is down ([`Held`]), so that one press is one press whichever copies arrive.
fn raw_of(event: &Event) -> Option<Raw> {
    let repeat = u32::from(xinput::KeyEventFlags::KEY_REPEAT);
    match event {
        Event::XinputRawKeyPress(e) if u32::from(e.flags) & repeat == 0 => {
            Some(Raw::KeyPress(e.detail))
        }
        Event::XinputRawKeyRelease(e) => Some(Raw::KeyRelease(e.detail)),
        Event::XinputRawButtonPress(e) => Some(Raw::ButtonPress(e.detail)),
        Event::XinputRawButtonRelease(e) => Some(Raw::ButtonRelease(e.detail)),
        _ => None,
    }
}

/// Which of the bound keys are down, so that a second copy of a press or a release is not
/// passed on.
#[derive(Default)]
struct Held {
    talk: bool,
    mute: bool,
    deafen: bool,
}

impl Held {
    /// Whether `event` changes what is held; it is passed on only if it does.
    fn changes(&mut self, event: KeyEvent) -> bool {
        let down = match event.key {
            Key::Talk => &mut self.talk,
            Key::Mute => &mut self.mute,
            Key::Deafen => &mut self.deafen,
        };
        let pressed = event.action == KeyAction::Press;
        let changed = *down != pressed;
        *down = pressed;
        changed
    }
}

/// Where raw events come from: a connection to the X server, or a fake in tests.
pub trait RawSource {
    /// Waits for the next event and gives what it is, or `None` for one that is not a raw
    /// key or button event.
    ///
    /// # Errors
    ///
    /// The [`Problem`] that the connection's end is.
    fn next(&mut self) -> Result<Option<Raw>, Problem>;
}

/// Makes a [`RawSource`]: connects, or says why it could not.
pub trait Connector {
    /// What it makes.
    type Source: RawSource;

    /// Connects and selects the raw events.
    ///
    /// # Errors
    ///
    /// The [`Problem`] that stands for why: an X server that cannot be reached, or one
    /// without XInput 2.
    fn connect(&mut self) -> Result<Self::Source, Problem>;
}

/// A problem with no error from the system behind it.
fn problem_of(kind: io::ErrorKind) -> Problem {
    Problem::CannotOpen(OsError::from(&io::Error::from(kind)))
}

fn connect_problem(error: &ConnectError) -> Problem {
    match error {
        ConnectError::IoError(error) => Problem::CannotOpen(OsError::from(error)),
        _ => problem_of(io::ErrorKind::ConnectionRefused),
    }
}

fn connection_problem(error: &ConnectionError) -> Problem {
    match error {
        ConnectionError::IoError(error) => Problem::ReadFailed(OsError::from(error)),
        ConnectionError::UnsupportedExtension => problem_of(io::ErrorKind::Unsupported),
        _ => Problem::Ended,
    }
}

fn reply_problem(error: &ReplyError) -> Problem {
    match error {
        ReplyError::ConnectionError(error) => connection_problem(error),
        ReplyError::X11Error(_) => problem_of(io::ErrorKind::Unsupported),
    }
}

/// A connection to an X server with the raw events selected.
pub struct XSource {
    connection: RustConnection,
}

impl RawSource for XSource {
    fn next(&mut self) -> Result<Option<Raw>, Problem> {
        let event = self
            .connection
            .wait_for_event()
            .map_err(|error| connection_problem(&error))?;
        Ok(raw_of(&event))
    }
}

/// Connects to the X server `display` names (`DISPLAY`'s form, `:1`).
pub struct XConnector {
    display: String,
}

impl XConnector {
    /// The connector for `display`, or `None` if it is empty or not text.
    #[must_use]
    pub fn new(display: &OsStr) -> Option<Self> {
        let display = display.to_str()?;
        (!display.is_empty()).then(|| Self {
            display: display.to_owned(),
        })
    }
}

impl Connector for XConnector {
    type Source = XSource;

    fn connect(&mut self) -> Result<XSource, Problem> {
        let (connection, screen) =
            x11rb::connect(Some(&self.display)).map_err(|error| connect_problem(&error))?;
        if connection
            .extension_information(xinput::X11_EXTENSION_NAME)
            .map_err(|error| connection_problem(&error))?
            .is_none()
        {
            return Err(problem_of(io::ErrorKind::Unsupported));
        }
        // Raw events are XInput 2.0's; asked for 2.2 so that the server treats this client
        // as one that receives raw events even while another client holds a grab (2.1).
        let version = connection
            .xinput_xi_query_version(2, 2)
            .map_err(|error| connection_problem(&error))?
            .reply()
            .map_err(|error| reply_problem(&error))?;
        if version.major_version < 2 {
            return Err(problem_of(io::ErrorKind::Unsupported));
        }
        let root = connection
            .setup()
            .roots
            .get(screen)
            .ok_or_else(|| problem_of(io::ErrorKind::NotFound))?
            .root;
        // Every device, as `xinput test-xi2 --root` selects: that selection is what was seen
        // to receive Right Ctrl through XWayland on COSMIC with another application focused
        // (#2657). Copies from a slave and its master are folded into one by `Held`.
        let mask = xinput::EventMask {
            deviceid: u16::from(xinput::Device::ALL),
            mask: vec![
                xinput::XIEventMask::RAW_KEY_PRESS
                    | xinput::XIEventMask::RAW_KEY_RELEASE
                    | xinput::XIEventMask::RAW_BUTTON_PRESS
                    | xinput::XIEventMask::RAW_BUTTON_RELEASE,
            ],
        };
        connection
            .xinput_xi_select_events(root, &[mask])
            .map_err(|error| connection_problem(&error))?
            .check()
            .map_err(|error| reply_problem(&error))?;
        Ok(XSource { connection })
    }
}

/// The session loop has gone away, so there is nobody to read keys for.
struct LoopGone;

/// The XWayland watcher: what it reads from and what the session loop was last told.
struct Watcher<C: Connector> {
    connector: C,
    bindings: KeyBindings,
    timings: KeyTimings,
    inputs: mpsc::UnboundedSender<Input>,
    /// Whether the loop was last told the source is ready.
    ready: bool,
}

impl<C: Connector> Watcher<C> {
    fn tell(&mut self, state: DeviceState) -> Result<(), LoopGone> {
        if state.is_ready() == self.ready {
            return Ok(());
        }
        self.ready = state.is_ready();
        self.inputs
            .send(Input::KeyDevice(state))
            .map_err(|_| LoopGone)
    }

    /// Reads `source` until its connection ends, and says so.
    fn read(&mut self, mut source: C::Source) -> Result<(), LoopGone> {
        self.tell(DeviceState::Ready)?;
        // A new connection starts with every key up: the loss before it was a release.
        let mut held = Held::default();
        loop {
            match source.next() {
                Ok(Some(raw)) => {
                    if let Some(event) = key_event(&self.bindings, raw)
                        && held.changes(event)
                    {
                        self.inputs.send(Input::Key(event)).map_err(|_| LoopGone)?;
                    }
                }
                Ok(None) => {}
                // The machine first, so that the gate shuts as for a release.
                Err(problem) => return self.tell(DeviceState::Lost(problem)),
            }
        }
    }

    fn run(mut self, first: C::Source) -> Result<(), LoopGone> {
        self.read(first)?;
        let mut wait = self.timings.first_wait;
        while !self.inputs.is_closed() {
            std::thread::sleep(wait);
            match self.connector.connect() {
                Ok(source) => {
                    wait = self.timings.first_wait;
                    self.read(source)?;
                }
                Err(_) => wait = wait.saturating_mul(2).min(self.timings.longest_wait),
            }
        }
        Ok(())
    }
}

/// Reads the bound keys from `first`, already connected, on this thread, for as long as
/// the session loop takes its inputs; a lost connection is made again with `connector`.
/// `keydev::spawn` calls it on the watcher's thread once it has chosen this source.
pub fn run<C: Connector>(
    connector: C,
    first: C::Source,
    bindings: KeyBindings,
    timings: KeyTimings,
    inputs: mpsc::UnboundedSender<Input>,
) {
    let watcher = Watcher {
        connector,
        bindings,
        timings,
        inputs,
        ready: false,
    };
    // It ends when the session loop does; silently.
    let _ = watcher.run(first);
}

#[cfg(test)]
mod tests {
    use std::collections::VecDeque;
    use std::time::Duration;

    use super::*;

    fn bindings() -> KeyBindings {
        KeyBindings::new(
            Some("KEY_RIGHTCTRL".parse().unwrap()),
            Some("275".parse().unwrap()),
            Some("KEY_F15".parse().unwrap()),
        )
        .unwrap()
    }

    #[test]
    fn keycodes_are_evdev_codes_plus_eight_both_ways() {
        // Right Ctrl: evdev 97, X 105, by the name the configuration takes.
        assert_eq!(evdev_of_keycode(105), Some(97));
        assert_eq!(keycode_of_evdev(97), Some(105));
        assert_eq!(
            crate::keys::name_of(evdev_of_keycode(105).unwrap()),
            Some("KEY_RIGHTCTRL")
        );
        let right_ctrl: conch_voice_control::KeyCode = "KEY_RIGHTCTRL".parse().unwrap();
        assert_eq!(keycode_of_evdev(right_ctrl.code()), Some(105));
        // Every named key goes there and back.
        for code in 1..=247u16 {
            let keycode = keycode_of_evdev(code).unwrap();
            assert_eq!(evdev_of_keycode(keycode), Some(code));
        }
        // And what is not a keycode, or not an evdev code X can name, is nothing.
        for keycode in [0, 1, 8, 256, u32::MAX] {
            assert_eq!(evdev_of_keycode(keycode), None, "{keycode}");
        }
        assert_eq!(keycode_of_evdev(0), None);
        assert_eq!(keycode_of_evdev(248), None);
        assert_eq!(keycode_of_evdev(275), None, "a button is not a keycode");
    }

    #[test]
    fn buttons_map_to_the_mouse_codes_both_ways() {
        // Mouse 4 and Mouse 5, as the desktop saves them (275, 276).
        assert_eq!(evdev_of_button(8), Some(275));
        assert_eq!(evdev_of_button(9), Some(276));
        assert_eq!(button_of_evdev(275), Some(8));
        assert_eq!(button_of_evdev(276), Some(9));
        assert_eq!(evdev_of_button(1), Some(BTN_LEFT));
        assert_eq!(evdev_of_button(2), Some(BTN_MIDDLE));
        assert_eq!(evdev_of_button(3), Some(BTN_RIGHT));
        for button in [1, 2, 3, 8, 9, 10, 11, 12] {
            let code = evdev_of_button(button).unwrap();
            assert_eq!(button_of_evdev(code), Some(button), "{button}");
        }
        // The wheel, and what is past the mouse's range, are nothing.
        for button in [0, 4, 5, 6, 7, 13, u32::MAX] {
            assert_eq!(evdev_of_button(button), None, "{button}");
        }
        assert_eq!(button_of_evdev(97), None);
    }

    #[test]
    fn only_a_configured_key_leaves() {
        let b = bindings();
        let talk = |action| {
            Some(KeyEvent {
                key: Key::Talk,
                action,
            })
        };
        assert_eq!(key_event(&b, Raw::KeyPress(105)), talk(KeyAction::Press));
        assert_eq!(
            key_event(&b, Raw::KeyRelease(105)),
            talk(KeyAction::Release)
        );
        assert_eq!(
            key_event(&b, Raw::ButtonPress(8)),
            Some(KeyEvent {
                key: Key::Mute,
                action: KeyAction::Press
            })
        );
        // F15 is evdev 185, X 193.
        assert_eq!(
            key_event(&b, Raw::KeyRelease(193)),
            Some(KeyEvent {
                key: Key::Deafen,
                action: KeyAction::Release
            })
        );
        // A letter, Left Ctrl (37), Mouse 5 and the wheel are nothing.
        for raw in [
            Raw::KeyPress(38),
            Raw::KeyPress(37),
            Raw::ButtonPress(9),
            Raw::ButtonPress(4),
            Raw::KeyPress(0),
        ] {
            assert_eq!(key_event(&b, raw), None);
        }
        // A keycode is not a button: X button 105 is past the mouse's range.
        assert_eq!(key_event(&b, Raw::ButtonPress(105)), None);
    }

    /// A connection that gives these events, then ends.
    struct Fake(VecDeque<Raw>);

    impl RawSource for Fake {
        fn next(&mut self) -> Result<Option<Raw>, Problem> {
            self.0.pop_front().map(Some).ok_or(Problem::Ended)
        }
    }

    /// Connects these times in turn; past them, refuses.
    struct Connections(VecDeque<Result<Fake, Problem>>);

    impl Connector for Connections {
        type Source = Fake;

        fn connect(&mut self) -> Result<Fake, Problem> {
            self.0
                .pop_front()
                .unwrap_or(Err(problem_of(io::ErrorKind::ConnectionRefused)))
        }
    }

    fn quick() -> KeyTimings {
        KeyTimings {
            first_wait: Duration::from_millis(1),
            longest_wait: Duration::from_millis(4),
        }
    }

    #[test]
    fn a_lost_connection_is_a_lost_device_said_once_and_then_ready_again() {
        let (inputs, mut received) = mpsc::unbounded_channel();
        // Each press and release twice, as a slave and its master both send it.
        let first = Fake(VecDeque::from([
            Raw::KeyPress(105),
            Raw::KeyPress(105),
            Raw::KeyPress(30),
            Raw::KeyRelease(105),
            Raw::KeyRelease(105),
        ]));
        let again = Fake(VecDeque::from([Raw::KeyPress(105)]));
        let connector = Connections(VecDeque::from([
            Err(problem_of(io::ErrorKind::ConnectionRefused)),
            Ok(again),
        ]));
        std::thread::spawn(move || run(connector, first, bindings(), quick(), inputs));
        let mut seen = Vec::new();
        while seen.len() < 6 {
            seen.push(received.blocking_recv().unwrap());
        }
        drop(received);
        let words: Vec<String> = seen
            .iter()
            .map(|input| match input {
                Input::KeyDevice(DeviceState::Ready) => "ready".to_owned(),
                Input::KeyDevice(DeviceState::Lost(Problem::Ended)) => "lost".to_owned(),
                Input::Key(KeyEvent { key, action }) => format!("{key} {action:?}"),
                _ => "other".to_owned(),
            })
            .collect();
        assert_eq!(
            words,
            [
                "ready",
                "talk Press",
                "talk Release",
                "lost",
                "ready",
                "talk Press"
            ]
        );
    }
}
