//! The XWayland key source (issue #2657): the talk, mute and deafen keys read as X11 raw
//! input events, for a Wayland desktop whose keyboard's event device this user cannot read.
//!
//! On COSMIC, with its "Allow X11 apps to read keys" setting (`xwayland_eavesdropping`), the
//! compositor forwards key events to XWayland even while no X11 window has focus, and the X
//! server hands them to every client that selected raw events on the root window. That is
//! how other X11 applications get global push-to-talk there, and it needs no permission on
//! any device. `keydev::spawn` chooses this source only when the configured key device cannot
//! be opened and `DISPLAY` names a local server with XInput 2.1 (`keydev::choose`); a readable event
//! device is always preferred.
//!
//! Input: the display to connect to (`DISPLAY`, read once by `main` into
//! [`crate::cli::Environment`]), the bindings, and the waits between attempts to connect.
//! Output: [`Input::Key`] and [`Input::KeyDevice`] to the session loop, exactly as the evdev
//! watcher sends them. Owns: one thread and its connection to the X server, and a short-lived
//! thread for each setup.
//!
//! What it keeps:
//!
//! - **Only raw events are selected, on the root window, for every device**
//!   (`XI_RawKeyPress`, `XI_RawKeyRelease`, `XI_RawButtonPress`, `XI_RawButtonRelease`).
//!   The server may send each event twice, from the physical device and from its master;
//!   a press of a key already down, and a release of one already up, are not passed on.
//!   Nothing is grabbed (`XGrabKey` would take the key from the application that has focus)
//!   and no window is made; after the selection the only requests are the checks of a held
//!   key below.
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
//! - **A lost connection is a lost device.** Every key held is released, then the session
//!   loop is told [`DeviceState::Lost`], so that the gate shuts; then the source connects
//!   again after a wait that doubles up to a bound, and says it is ready once it has. The
//!   loop is told once, as the evdev watcher tells it.
//! - **A release that never comes is found** (#2657 review). XWayland can drop a release
//!   without a raw event: focus moving from an X11 window to a Wayland one while a key is
//!   held clears its key state. So while a bound key is held, the server is asked every
//!   [`RECHECK`] whether it still holds it down (`QueryKeymap` for a key, `XIQueryPointer`
//!   on each master pointer for a button), and a key it does not hold is released. And the
//!   server must have XInput 2.1 or later, from which raw events reach this client even
//!   while another client holds a grab.
//! - **One hold per physical device.** A slave's copy of an event and its master's name the
//!   same source device and fold into one; a hold on a second keyboard is its own, and the
//!   key is released when the last hold ends.
//! - **Only this computer's X server, and not for long.** `DISPLAY` must be `:N`, `:N.S`,
//!   `unix:N` or `unix:N.S` (the forms the desktop's listing accepts), and only its socket
//!   in `/tmp/.X11-unix` is connected to: a host or TCP display is refused without a
//!   connection. Connecting, the XInput query and the selection must finish within
//!   [`SETUP_DEADLINE`]; a server that accepts and never answers is given up on, its socket
//!   shut so that nothing is left waiting, and the evdev watcher runs as before.
//!
//! What it cannot know: whether the compositor forwards keys while another application has
//! focus. With COSMIC's setting off (or on a desktop without one), XWayland sees keys only
//! while an X11 window has focus, so the source is open and hears nothing. That is a
//! property of the desktop; the owner has to say it, since nothing here can see it.

use std::ffi::OsStr;
use std::io;
use std::os::fd::AsFd as _;
use std::os::unix::net::UnixStream;
use std::path::PathBuf;
use std::time::Duration;

use conch_voice_control::{Key, KeyAction, KeyBindings, KeyEvent};
use tokio::sync::mpsc;
use x11rb::connection::{Connection, RequestConnection};
use x11rb::errors::{ConnectError, ConnectionError, ReplyError};
use x11rb::protocol::Event;
use x11rb::protocol::xinput::{self, ConnectionExt as _};
use x11rb::protocol::xproto::{self, ConnectionExt as _};
use x11rb::rust_connection::{DefaultStream, RustConnection};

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

/// A raw event and where it came from: `device` sent it, on behalf of the physical device
/// `source`. A slave's own copy has `device == source`; its master's copy names the slave as
/// its source, so both copies of one transition have the same `source`.
#[derive(Clone, Copy, PartialEq, Eq)]
pub struct RawEvent {
    /// What happened.
    pub raw: Raw,
    /// The physical (slave) device it happened on.
    pub source: u16,
}

/// The raw event an X event is, if it is one this source selected.
fn raw_of(event: &Event) -> Option<RawEvent> {
    let repeat = u32::from(xinput::KeyEventFlags::KEY_REPEAT);
    let (raw, source) = match event {
        Event::XinputRawKeyPress(e) if u32::from(e.flags) & repeat == 0 => {
            (Raw::KeyPress(e.detail), e.sourceid)
        }
        Event::XinputRawKeyRelease(e) => (Raw::KeyRelease(e.detail), e.sourceid),
        Event::XinputRawButtonPress(e) => (Raw::ButtonPress(e.detail), e.sourceid),
        Event::XinputRawButtonRelease(e) => (Raw::ButtonRelease(e.detail), e.sourceid),
        _ => return None,
    };
    Some(RawEvent { raw, source })
}

/// A bound key or button as the X server knows it, to ask whether it is still down.
#[derive(Clone, Copy, PartialEq, Eq)]
pub enum Physical {
    /// A key, by X keycode.
    Key(u32),
    /// A button, by X button number.
    Button(u32),
}

/// The X key or button a binding's evdev code is, or `None` for one X cannot name.
#[must_use]
pub fn physical_of(code: u16) -> Option<Physical> {
    button_of_evdev(code)
        .map(Physical::Button)
        .or_else(|| keycode_of_evdev(code).map(Physical::Key))
}

/// Which physical devices hold each bound key down (#2657 review). The two copies of one
/// transition, a slave's and its master's, name the same source and fold into one; a hold on
/// a second keyboard is its own, and the key is released only when the last of them lets
/// go.
#[derive(Default)]
struct Held {
    talk: Vec<u16>,
    mute: Vec<u16>,
    deafen: Vec<u16>,
}

impl Held {
    fn of(&mut self, key: Key) -> &mut Vec<u16> {
        match key {
            Key::Talk => &mut self.talk,
            Key::Mute => &mut self.mute,
            Key::Deafen => &mut self.deafen,
        }
    }

    /// Whether `event`, from `source`, is a change the session must see: the first hold of a
    /// key, or the end of its last one.
    fn changes(&mut self, event: KeyEvent, source: u16) -> bool {
        let holders = self.of(event.key);
        let was_up = holders.is_empty();
        match event.action {
            KeyAction::Press => {
                if !holders.contains(&source) {
                    holders.push(source);
                }
            }
            KeyAction::Release => holders.retain(|&holder| holder != source),
        }
        was_up != holders.is_empty()
    }

    /// The keys held down now.
    fn down(&self) -> Vec<Key> {
        [
            (Key::Talk, &self.talk),
            (Key::Mute, &self.mute),
            (Key::Deafen, &self.deafen),
        ]
        .into_iter()
        .filter(|(_, holders)| !holders.is_empty())
        .map(|(key, _)| key)
        .collect()
    }

    /// Forgets every hold of `key`.
    fn forget(&mut self, key: Key) {
        self.of(key).clear();
    }
}

/// What a wait for the next event gave.
pub enum Next {
    /// A raw key or button event.
    Raw(RawEvent),
    /// Another event, of nothing this source looks at.
    Other,
    /// Nothing came within the wait.
    Quiet,
}

/// Where raw events come from: a connection to the X server, or a fake in tests.
pub trait RawSource {
    /// Waits for the next event, for at most `wait` (`None`: for as long as it takes).
    ///
    /// # Errors
    ///
    /// The [`Problem`] that the connection's end is.
    fn next(&mut self, wait: Option<Duration>) -> Result<Next, Problem>;

    /// Whether the server holds `physical` down now.
    ///
    /// # Errors
    ///
    /// The [`Problem`] that the connection's end is.
    fn is_down(&mut self, physical: Physical) -> Result<bool, Problem>;
}

/// Makes a [`RawSource`]: connects, or says why it could not.
pub trait Connector {
    /// What it makes.
    type Source: RawSource;

    /// Connects and selects the raw events.
    ///
    /// # Errors
    ///
    /// The [`Problem`] that stands for why: an X server that cannot be reached in time, or
    /// one without XInput 2.1.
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

/// Whether bit `index` is set in a bit mask stored little-endian in `words`.
fn bit(words: impl IntoIterator<Item = u32>, index: u32) -> bool {
    let word = usize::try_from(index / 32).unwrap_or(usize::MAX);
    words
        .into_iter()
        .nth(word)
        .is_some_and(|value| value & (1 << (index % 32)) != 0)
}

/// A connection to an X server with the raw events selected.
pub struct XSource {
    connection: RustConnection,
    root: xproto::Window,
    /// The master pointers, whose buttons are asked about.
    pointers: Vec<u16>,
}

impl RawSource for XSource {
    fn next(&mut self, wait: Option<Duration>) -> Result<Next, Problem> {
        let failed = |error: ConnectionError| connection_problem(&error);
        loop {
            // What x11rb has read already first: a poll of the socket cannot see it.
            if let Some(event) = self.connection.poll_for_event().map_err(failed)? {
                return Ok(raw_of(&event).map_or(Next::Other, Next::Raw));
            }
            let Some(wait) = wait else {
                let event = self.connection.wait_for_event().map_err(failed)?;
                return Ok(raw_of(&event).map_or(Next::Other, Next::Raw));
            };
            let timeout = rustix::event::Timespec::try_from(wait)
                .map_err(|_| problem_of(io::ErrorKind::InvalidInput))?;
            let stream = self.connection.stream().as_fd();
            let mut fds = [rustix::event::PollFd::new(
                &stream,
                rustix::event::PollFlags::IN,
            )];
            let ready = rustix::event::poll(&mut fds, Some(&timeout))
                .map_err(|error| Problem::ReadFailed(OsError::from(&io::Error::from(error))))?;
            if ready == 0 {
                return Ok(Next::Quiet);
            }
        }
    }

    fn is_down(&mut self, physical: Physical) -> Result<bool, Problem> {
        match physical {
            Physical::Key(keycode) => {
                let keymap = self
                    .connection
                    .query_keymap()
                    .map_err(|error| connection_problem(&error))?
                    .reply()
                    .map_err(|error| reply_problem(&error))?;
                let words = keymap
                    .keys
                    .chunks_exact(4)
                    .map(|bytes| u32::from_le_bytes([bytes[0], bytes[1], bytes[2], bytes[3]]));
                Ok(bit(words, keycode))
            }
            Physical::Button(button) => {
                for &master in &self.pointers {
                    let pointer = self
                        .connection
                        .xinput_xi_query_pointer(self.root, master)
                        .map_err(|error| connection_problem(&error))?
                        .reply()
                        .map_err(|error| reply_problem(&error))?;
                    if bit(pointer.buttons, button) {
                        return Ok(true);
                    }
                }
                Ok(false)
            }
        }
    }
}

/// Where the X server's local sockets are.
const SOCKET_DIR: &str = "/tmp/.X11-unix";

/// How long connecting, the XInput query and the selection may take together before the
/// server is taken for one that cannot be reached (#2657 review): a server that accepts and
/// never answers must not hold the start of a session.
pub const SETUP_DEADLINE: Duration = Duration::from_secs(2);

/// A local X display, by number and screen: what `:N`, `:N.S`, `unix:N` and `unix:N.S`
/// name, the forms the desktop's listing accepts (`desktop/main/voice/keydevices.ts`).
#[derive(Clone, Copy, PartialEq, Eq)]
pub struct LocalDisplay {
    number: u16,
    screen: u16,
}

/// Up to four decimal digits, as the desktop's listing takes them.
fn small_number(text: &str) -> Option<u16> {
    (!text.is_empty() && text.len() <= 4 && text.bytes().all(|b| b.is_ascii_digit()))
        .then(|| text.parse().ok())
        .flatten()
}

/// The local display `display` names, or `None` for any other form: a host (`host:N`,
/// `localhost:N`, which are TCP), a protocol (`tcp/…`), a path, or anything malformed. Only
/// a Unix socket of this computer is ever connected to.
#[must_use]
pub fn local_display(display: &str) -> Option<LocalDisplay> {
    let rest = display
        .strip_prefix("unix:")
        .or_else(|| display.strip_prefix(':'))?;
    let (number, screen) = match rest.split_once('.') {
        Some((number, screen)) => (small_number(number)?, small_number(screen)?),
        None => (small_number(rest)?, 0),
    };
    Some(LocalDisplay { number, screen })
}

/// Connects to the X server of a local display, through its Unix socket only.
pub struct XConnector {
    display: LocalDisplay,
    socket_dir: PathBuf,
    deadline: Duration,
}

impl XConnector {
    /// The connector for `display` (`DISPLAY`), or `None` if it does not name a local
    /// display ([`local_display`]).
    #[must_use]
    pub fn new(display: &OsStr) -> Option<Self> {
        Some(Self {
            display: local_display(display.to_str()?)?,
            socket_dir: PathBuf::from(SOCKET_DIR),
            deadline: SETUP_DEADLINE,
        })
    }

    /// The same, with its sockets in `socket_dir` and its own deadline: for tests.
    #[must_use]
    pub fn with_socket_dir(mut self, socket_dir: PathBuf, deadline: Duration) -> Self {
        self.socket_dir = socket_dir;
        self.deadline = deadline;
        self
    }
}

/// Whether the server's XInput is 2.1 or later: from 2.1 a client receives raw events even
/// while another client holds a grab, so a grab cannot hide a release.
#[must_use]
pub fn xinput_ok(major: u16, minor: u16) -> bool {
    major > 2 || (major == 2 && minor >= 1)
}

/// The whole setup on an open socket: the X connection, XInput 2.1, the master pointer and
/// the selection.
fn set_up(stream: UnixStream, display: LocalDisplay) -> Result<XSource, Problem> {
    let opened = |error: io::Error| Problem::CannotOpen(OsError::from(&error));
    let (stream, (family, address)) = DefaultStream::from_unix_stream(stream).map_err(opened)?;
    // As x11rb's own connect: the user's authority file if it has an entry, else none.
    let (auth_name, auth_data) =
        x11rb::reexports::x11rb_protocol::xauth::get_auth(family, &address, display.number)
            .ok()
            .flatten()
            .unwrap_or_default();
    let screen = usize::from(display.screen);
    let connection =
        RustConnection::connect_to_stream_with_auth_info(stream, screen, auth_name, auth_data)
            .map_err(|error| connect_problem(&error))?;
    if connection
        .extension_information(xinput::X11_EXTENSION_NAME)
        .map_err(|error| connection_problem(&error))?
        .is_none()
    {
        return Err(problem_of(io::ErrorKind::Unsupported));
    }
    let version = connection
        .xinput_xi_query_version(2, 2)
        .map_err(|error| connection_problem(&error))?
        .reply()
        .map_err(|error| reply_problem(&error))?;
    if !xinput_ok(version.major_version, version.minor_version) {
        return Err(problem_of(io::ErrorKind::Unsupported));
    }
    let root = connection
        .setup()
        .roots
        .get(screen)
        .ok_or_else(|| problem_of(io::ErrorKind::NotFound))?
        .root;
    // Every master pointer: a button held is down on the master its mouse is attached to.
    let pointers: Vec<u16> = connection
        .xinput_xi_query_device(u16::from(xinput::Device::ALL_MASTER))
        .map_err(|error| connection_problem(&error))?
        .reply()
        .map_err(|error| reply_problem(&error))?
        .infos
        .iter()
        .filter(|info| info.type_ == xinput::DeviceType::MASTER_POINTER)
        .map(|info| info.deviceid)
        .collect();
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
    Ok(XSource {
        connection,
        root,
        pointers,
    })
}

impl Connector for XConnector {
    type Source = XSource;

    fn connect(&mut self) -> Result<XSource, Problem> {
        let opened = |error: io::Error| Problem::CannotOpen(OsError::from(&error));
        let path = self.socket_dir.join(format!("X{}", self.display.number));
        let stream = UnixStream::connect(path).map_err(opened)?;
        // A second handle on the same socket: shutting it down ends a setup that waits on a
        // server that never answers, so that no thread is left behind.
        let cut = stream.try_clone().map_err(opened)?;
        let display = self.display;
        let (done, outcome) = std::sync::mpsc::channel();
        std::thread::Builder::new()
            .name("conch-voice-keys-x11-setup".to_owned())
            .spawn(move || {
                let _ = done.send(set_up(stream, display));
            })
            .map_err(opened)?;
        match outcome.recv_timeout(self.deadline) {
            Ok(result) => result,
            Err(_) => {
                let _ = cut.shutdown(std::net::Shutdown::Both);
                Err(problem_of(io::ErrorKind::TimedOut))
            }
        }
    }
}

/// How often, while a bound key is held, the server is asked whether it still is. XWayland
/// can drop a release without a raw event (focus moving from an X11 window to a Wayland one
/// clears its key state), and a release that never comes would hold the gate open.
pub const RECHECK: Duration = Duration::from_millis(100);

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
    held: Held,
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

    fn send(&self, key: Key, action: KeyAction) -> Result<(), LoopGone> {
        self.inputs
            .send(Input::Key(KeyEvent { key, action }))
            .map_err(|_| LoopGone)
    }

    /// Releases every key held, and forgets them.
    fn release_all(&mut self) -> Result<(), LoopGone> {
        for key in self.held.down() {
            self.held.forget(key);
            self.send(key, KeyAction::Release)?;
        }
        Ok(())
    }

    /// The bound code of `key`.
    fn code_of(&self, key: Key) -> Option<u16> {
        match key {
            Key::Talk => self.bindings.talk(),
            Key::Mute => self.bindings.mute(),
            Key::Deafen => self.bindings.deafen(),
        }
        .map(conch_voice_control::KeyCode::code)
    }

    /// Asks the server about every key held, and releases each it no longer holds down.
    fn reconcile(&mut self, source: &mut C::Source) -> Result<Result<(), Problem>, LoopGone> {
        for key in self.held.down() {
            let Some(physical) = self.code_of(key).and_then(physical_of) else {
                continue;
            };
            match source.is_down(physical) {
                Ok(true) => {}
                Ok(false) => {
                    self.held.forget(key);
                    self.send(key, KeyAction::Release)?;
                }
                Err(problem) => return Ok(Err(problem)),
            }
        }
        Ok(Ok(()))
    }

    /// Reads `source` until its connection ends, and says so.
    fn read(&mut self, mut source: C::Source) -> Result<(), LoopGone> {
        self.tell(DeviceState::Ready)?;
        let problem = loop {
            // While a key is held, the wait is bounded, so that a lost release is found.
            let wait = (!self.held.down().is_empty()).then_some(RECHECK);
            match source.next(wait) {
                Ok(Next::Raw(event)) => {
                    if let Some(key) = key_event(&self.bindings, event.raw)
                        && self.held.changes(key, event.source)
                    {
                        self.send(key.key, key.action)?;
                    }
                }
                Ok(Next::Other) => {}
                Ok(Next::Quiet) => {
                    if let Err(problem) = self.reconcile(&mut source)? {
                        break problem;
                    }
                }
                Err(problem) => break problem,
            }
        };
        // Whatever was held is released before the loop hears of the loss, and nothing held
        // carries over to the next connection.
        self.release_all()?;
        self.tell(DeviceState::Lost(problem))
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
        held: Held::default(),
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

    /// One step of a fake connection.
    enum Step {
        /// A raw event from a physical device.
        Raw(Raw, u16),
        /// A wait that ends with nothing.
        Quiet,
    }

    /// A connection that gives these steps, then ends; and says whether a key is down from
    /// `down`, which a test sets.
    struct Fake {
        steps: VecDeque<Step>,
        /// The server's answers, in turn, to whether a key is down; past them, down.
        down: VecDeque<bool>,
    }

    impl Fake {
        fn new(steps: impl IntoIterator<Item = Step>) -> Self {
            Self {
                steps: steps.into_iter().collect(),
                down: VecDeque::new(),
            }
        }
    }

    impl RawSource for Fake {
        fn next(&mut self, wait: Option<Duration>) -> Result<Next, Problem> {
            match self.steps.pop_front() {
                Some(Step::Raw(raw, source)) => Ok(Next::Raw(RawEvent { raw, source })),
                // A quiet wait is only possible when the watcher bounds its wait.
                Some(Step::Quiet) => {
                    assert!(wait.is_some(), "an unbounded wait cannot end quietly");
                    Ok(Next::Quiet)
                }
                None => Err(Problem::Ended),
            }
        }

        fn is_down(&mut self, _: Physical) -> Result<bool, Problem> {
            Ok(self.down.pop_front().unwrap_or(true))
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

    fn word(input: &Input) -> String {
        match input {
            Input::KeyDevice(DeviceState::Ready) => "ready".to_owned(),
            Input::KeyDevice(DeviceState::Lost(_)) => "lost".to_owned(),
            Input::Key(KeyEvent { key, action }) => format!("{key} {action:?}"),
            _ => "other".to_owned(),
        }
    }

    /// The first `count` inputs of a watcher on `first`, then `again` after one refusal.
    fn watch(first: Fake, again: Option<Fake>, count: usize) -> Vec<String> {
        let (inputs, mut received) = mpsc::unbounded_channel();
        let connector = Connections(
            [Err(problem_of(io::ErrorKind::ConnectionRefused))]
                .into_iter()
                .chain(again.map(Ok))
                .collect(),
        );
        std::thread::spawn(move || run(connector, first, bindings(), quick(), inputs));
        let mut seen = Vec::new();
        while seen.len() < count {
            seen.push(word(&received.blocking_recv().unwrap()));
        }
        seen
    }

    #[test]
    fn a_lost_connection_is_a_lost_device_said_once_and_then_ready_again() {
        // Each press and release twice, as a slave (3) and its master both send it, naming
        // the slave as their source.
        let first = Fake::new([
            Step::Raw(Raw::KeyPress(105), 3),
            Step::Raw(Raw::KeyPress(105), 3),
            Step::Raw(Raw::KeyPress(30), 3),
            Step::Raw(Raw::KeyRelease(105), 3),
            Step::Raw(Raw::KeyRelease(105), 3),
        ]);
        let again = Fake::new([Step::Raw(Raw::KeyPress(105), 3)]);
        assert_eq!(
            watch(first, Some(again), 7),
            [
                "ready",
                "talk Press",
                "talk Release",
                "lost",
                "ready",
                "talk Press",
                // The second connection ends while talk is held.
                "talk Release",
            ]
        );
    }

    /// #2657 review: a connection cut while talk is held releases it before the loss is
    /// said, and the next connection starts with nothing held.
    #[test]
    fn a_connection_cut_while_held_releases_first() {
        let first = Fake::new([Step::Raw(Raw::KeyPress(105), 3)]);
        let again = Fake::new([Step::Raw(Raw::KeyRelease(105), 3)]);
        assert_eq!(
            watch(first, Some(again), 5),
            ["ready", "talk Press", "talk Release", "lost", "ready"]
        );
    }

    /// #2657 review: a release XWayland never sends (focus moved to a Wayland window while
    /// held) is found by asking the server, and the key is released. The press that follows
    /// is passed on: it would be folded into the old hold had the release not been found.
    #[test]
    fn a_missed_release_is_found_by_asking_the_server() {
        let mut first = Fake::new([
            Step::Raw(Raw::KeyPress(105), 3),
            Step::Quiet,
            Step::Quiet,
            Step::Raw(Raw::KeyPress(105), 3),
        ]);
        // Still down at the first check, up at the second.
        first.down = VecDeque::from([true, false]);
        assert_eq!(
            watch(first, None, 6),
            [
                "ready",
                "talk Press",
                "talk Release",
                "talk Press",
                "talk Release",
                "lost"
            ]
        );
    }

    /// #2657 review: two keyboards holding talk keep it held until the last lets go.
    #[test]
    fn two_physical_holds_last_until_the_last_release() {
        let first = Fake::new([
            Step::Raw(Raw::KeyPress(105), 3),
            Step::Raw(Raw::KeyPress(105), 9),
            Step::Raw(Raw::KeyRelease(105), 3),
            Step::Raw(Raw::KeyRelease(105), 3),
            Step::Raw(Raw::KeyRelease(105), 9),
        ]);
        assert_eq!(
            watch(first, None, 4),
            ["ready", "talk Press", "talk Release", "lost"]
        );
    }

    /// The same table as the desktop listing's (`desktop/tests/unit/voice-keydevices.test.ts`,
    /// "XWayland key reading"), so that the two agree on what a local display is.
    #[test]
    fn only_a_local_display_is_taken() {
        for (text, number, screen) in [
            (":1", 1, 0),
            (":1.2", 1, 2),
            ("unix:1", 1, 0),
            ("unix:12.0", 12, 0),
            (":9999", 9999, 0),
        ] {
            assert!(
                local_display(text) == Some(LocalDisplay { number, screen }),
                "{text}"
            );
        }
        for text in [
            "",
            ":",
            "host:1",
            "localhost:1",
            "127.0.0.1:1",
            "tcp/host:1",
            "unix/:1",
            "/tmp/.X11-unix/X1",
            "unix:/tmp/.X11-unix/X1",
            ":1.",
            ":1.x",
            ":-1",
            ":12345",
            ": 1",
            "unix:",
            "localhost:10.0",
            "/private/tmp/org.xquartz:0",
            ":1; rm",
            ":x",
        ] {
            assert!(local_display(text).is_none(), "{text}");
            assert!(XConnector::new(OsStr::new(text)).is_none(), "{text}");
        }
    }

    #[test]
    fn xinput_must_be_2_1_or_later() {
        assert!(!xinput_ok(1, 5));
        assert!(!xinput_ok(2, 0));
        assert!(xinput_ok(2, 1));
        assert!(xinput_ok(2, 4));
        assert!(xinput_ok(3, 0));
    }

    #[test]
    fn a_bit_mask_is_read_word_by_word() {
        assert!(bit([0b10], 1));
        assert!(!bit([0b10], 0));
        assert!(bit([0, 1 << 9], 41));
        assert!(!bit([0], 41), "past the end is up");
    }

    /// #2657 review: a server that accepts the connection and never answers does not hold
    /// the setup past its deadline, and the setup's thread is ended, not left waiting.
    #[test]
    fn a_silent_server_is_given_up_on_at_the_deadline() {
        let dir = tempfile::tempdir().unwrap();
        let listener = std::os::unix::net::UnixListener::bind(dir.path().join("X7")).unwrap();
        let mut connector = XConnector::new(OsStr::new(":7"))
            .unwrap()
            .with_socket_dir(dir.path().to_owned(), Duration::from_millis(200));
        let started = std::time::Instant::now();
        let outcome = connector.connect();
        assert!(started.elapsed() < Duration::from_secs(2));
        match outcome {
            Err(Problem::CannotOpen(error)) => {
                assert_eq!(error.kind(), io::ErrorKind::TimedOut);
            }
            _ => panic!("a silent server is a server that cannot be reached"),
        }
        // The server side sees the connection cut.
        let (mut accepted, _) = listener.accept().unwrap();
        accepted
            .set_read_timeout(Some(Duration::from_secs(5)))
            .unwrap();
        let mut rest = Vec::new();
        std::io::Read::read_to_end(&mut accepted, &mut rest).unwrap();
        // And nothing there at all is a refusal at once.
        let mut absent = XConnector::new(OsStr::new(":8"))
            .unwrap()
            .with_socket_dir(dir.path().to_owned(), Duration::from_secs(5));
        assert!(matches!(absent.connect(), Err(Problem::CannotOpen(_))));
    }
}
