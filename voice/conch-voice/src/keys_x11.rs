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
//!   Nothing is grabbed (`XGrabKey` would take the key from the application that has focus),
//!   no window is made and nothing is sent to the server after the selection, so no reply
//!   can hold up the watcher while a key is held.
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
//! - **A hold ends on a release, never on a guess** (#2657 review). A key is released when
//!   its raw release comes, when the device holding it is removed or disabled
//!   (`XI_HierarchyChanged`), or when the connection ends. Nothing else ends a hold: the
//!   server's own key state is no evidence, since XWayland clears it when focus moves from
//!   an X11 window to a Wayland one while the key is still physically down, and a query
//!   would then cut a speaker off mid-sentence. A release XWayland drops (that same focus
//!   move, then a release it never sees) leaves talk open until the desktop's transmit
//!   ceiling (`--transmit-ceiling-secs`, 30 s) ends it, with the transmit light on: a late
//!   release, which the person can see, rather than a false one. The server must have
//!   XInput 2.1 or later, from which raw events reach this client even while another client
//!   holds a grab.
//! - **One hold per physical device.** A slave's copy of an event and its master's name the
//!   same source device and fold into one; a hold on a second keyboard is its own, and the
//!   key is released when the last hold ends.
//! - **Only this computer's X server, and not for long.** `DISPLAY` must be `:N`, `:N.S`,
//!   `unix:N` or `unix:N.S` with no leading zero (the forms the desktop's listing accepts),
//!   and only its socket in `/tmp/.X11-unix` is connected to: a host or TCP display is
//!   refused without a connection. The socket is connected without blocking (a full queue
//!   is tried again) and the authority file is opened without blocking and read only if it
//!   is a regular file; then connecting, the XInput query and the selection run on a thread
//!   of their own, and all of it must finish within [`SETUP_DEADLINE`] of the first attempt.
//!   A server that accepts and never answers is given up on, its socket shut so that the
//!   thread ends, and the evdev watcher runs as before.
//!
//! What it cannot know: whether the compositor forwards keys while another application has
//! focus. With COSMIC's setting off (or on a desktop without one), XWayland sees keys only
//! while an X11 window has focus, so the source is open and hears nothing. That is a
//! property of the desktop; the owner has to say it, since nothing here can see it.

use std::io;
use std::os::unix::net::UnixStream;
use std::path::{Path, PathBuf};
use std::time::{Duration, Instant};

use conch_voice_control::{Key, KeyAction, KeyBindings, KeyEvent};
use tokio::sync::mpsc;
use x11rb::connection::{Connection, RequestConnection};
use x11rb::errors::{ConnectError, ConnectionError, ReplyError};
use x11rb::protocol::Event;
use x11rb::protocol::xinput::{self, ConnectionExt as _};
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

/// What a wait on the connection gave.
pub enum Next {
    /// A raw key or button event.
    Raw(RawEvent),
    /// Devices the server removed or disabled (`XI_HierarchyChanged`): no release will ever
    /// come from them.
    Gone(Vec<u16>),
    /// Another event, of nothing this source looks at.
    Other,
}

/// The hierarchy changes after which a device sends nothing more.
fn gone_flags() -> u32 {
    u32::from(
        xinput::HierarchyMask::SLAVE_REMOVED
            | xinput::HierarchyMask::MASTER_REMOVED
            | xinput::HierarchyMask::DEVICE_DISABLED,
    )
}

/// What an X event is to this source.
fn next_of(event: &Event) -> Next {
    let repeat = u32::from(xinput::KeyEventFlags::KEY_REPEAT);
    let (raw, source) = match event {
        Event::XinputRawKeyPress(e) if u32::from(e.flags) & repeat == 0 => {
            (Raw::KeyPress(e.detail), e.sourceid)
        }
        Event::XinputRawKeyRelease(e) => (Raw::KeyRelease(e.detail), e.sourceid),
        Event::XinputRawButtonPress(e) => (Raw::ButtonPress(e.detail), e.sourceid),
        Event::XinputRawButtonRelease(e) => (Raw::ButtonRelease(e.detail), e.sourceid),
        Event::XinputHierarchy(e) => {
            let gone: Vec<u16> = e
                .infos
                .iter()
                .filter(|info| u32::from(info.flags) & gone_flags() != 0)
                .map(|info| info.deviceid)
                .collect();
            return if gone.is_empty() {
                Next::Other
            } else {
                Next::Gone(gone)
            };
        }
        _ => return Next::Other,
    };
    Next::Raw(RawEvent { raw, source })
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

    /// Ends every hold by `source`, a device that is gone; the keys whose last hold that was.
    fn forget_source(&mut self, source: u16) -> Vec<Key> {
        [Key::Talk, Key::Mute, Key::Deafen]
            .into_iter()
            .filter(|&key| {
                let holders = self.of(key);
                let was_down = !holders.is_empty();
                holders.retain(|&holder| holder != source);
                was_down && holders.is_empty()
            })
            .collect()
    }

    /// Ends every hold; the keys that were down.
    fn forget_all(&mut self) -> Vec<Key> {
        [Key::Talk, Key::Mute, Key::Deafen]
            .into_iter()
            .filter(|&key| {
                let holders = self.of(key);
                let was_down = !holders.is_empty();
                holders.clear();
                was_down
            })
            .collect()
    }
}

/// Where raw events come from: a connection to the X server, or a fake in tests.
pub trait RawSource {
    /// Waits for the next event.
    ///
    /// # Errors
    ///
    /// The [`Problem`] that the connection's end is.
    fn next(&mut self) -> Result<Next, Problem>;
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

/// A connection to an X server with the raw events selected. After the selection nothing is
/// sent to the server: the source only waits for events, so no reply can hold it up.
pub struct XSource {
    connection: RustConnection,
}

impl RawSource for XSource {
    fn next(&mut self) -> Result<Next, Problem> {
        self.connection
            .wait_for_event()
            .map(|event| next_of(&event))
            .map_err(|error| connection_problem(&error))
    }
}

/// Where the X server's local sockets are.
const SOCKET_DIR: &str = "/tmp/.X11-unix";

/// How long connecting, the XInput query and the selection may take together before the
/// server is taken for one that cannot be reached (#2657 review): a server that accepts and
/// never answers, or whose socket's queue is full, must not hold the start of a session.
pub const SETUP_DEADLINE: Duration = Duration::from_secs(2);

/// How often a connection refused for a full queue is tried again, within the deadline.
const CONNECT_RETRY: Duration = Duration::from_millis(10);

/// A local X display, by number and screen: what `:N`, `:N.S`, `unix:N` and `unix:N.S`
/// name, the forms the desktop's listing accepts (`desktop/main/voice/keydevices.ts`).
#[derive(Clone, Copy, PartialEq, Eq)]
pub struct LocalDisplay {
    number: u16,
    screen: u16,
}

/// Up to four decimal digits with no leading zero (but `0` itself), as the desktop's listing
/// takes them: `X02` and `X2` are different sockets, so `:02` is refused, not read as `:2`.
fn small_number(text: &str) -> Option<u16> {
    let digits = !text.is_empty() && text.len() <= 4 && text.bytes().all(|b| b.is_ascii_digit());
    let canonical = text == "0" || !text.starts_with('0');
    (digits && canonical).then(|| text.parse().ok()).flatten()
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

/// The cookie for `display` in the authority file at `path`, read so that nothing can block:
/// the file is opened without waiting (a FIFO there would otherwise hold the open until
/// something writes to it) and read only if it is a regular file. `None` (connect without
/// authorization, as x11rb does when there is no entry) for a missing, unreadable or
/// malformed file, or one without an entry for this display.
fn authority(path: &Path, display: LocalDisplay, host: &[u8]) -> Option<(Vec<u8>, Vec<u8>)> {
    use rustix::fs::{Mode, OFlags};
    let fd = rustix::fs::open(
        path,
        OFlags::RDONLY | OFlags::NONBLOCK | OFlags::CLOEXEC | OFlags::NOCTTY,
        Mode::empty(),
    )
    .ok()?;
    let file = std::fs::File::from(fd);
    let meta = file.metadata().ok()?;
    if !meta.is_file() || meta.len() > MAX_AUTHORITY_BYTES {
        return None;
    }
    let mut bytes = Vec::new();
    io::Read::read_to_end(&mut io::Read::take(file, MAX_AUTHORITY_BYTES), &mut bytes).ok()?;
    cookie(&bytes, display.number, host)
}

/// The largest authority file read: a real one is a few hundred bytes.
const MAX_AUTHORITY_BYTES: u64 = 1 << 20;

/// `FamilyLocal` and `FamilyWild` in an authority file.
const FAMILY_LOCAL: u16 = 256;
const FAMILY_WILD: u16 = 65535;
const MIT_MAGIC_COOKIE: &[u8] = b"MIT-MAGIC-COOKIE-1";

/// Reads an authority file's fields in turn.
struct Fields<'a>(&'a [u8]);

impl<'a> Fields<'a> {
    fn bytes(&mut self, count: usize) -> Option<&'a [u8]> {
        let head = self.0.get(..count)?;
        self.0 = self.0.get(count..)?;
        Some(head)
    }

    fn number(&mut self) -> Option<u16> {
        self.bytes(2).map(|b| u16::from_be_bytes([b[0], b[1]]))
    }

    fn counted(&mut self) -> Option<&'a [u8]> {
        let length = self.number()?;
        self.bytes(usize::from(length))
    }
}

/// The `MIT-MAGIC-COOKIE-1` entry for display `number` on this host in the bytes of an
/// authority file (Xau's format: a big-endian family, then address, number, name and data,
/// each a big-endian length and its bytes), matched as libXau and x11rb match it.
fn cookie(bytes: &[u8], number: u16, host: &[u8]) -> Option<(Vec<u8>, Vec<u8>)> {
    let number = number.to_string();
    let mut fields = Fields(bytes);
    loop {
        let family = fields.number()?;
        let address = fields.counted()?;
        let entry_number = fields.counted()?;
        let name = fields.counted()?;
        let data = fields.counted()?;
        let here = family == FAMILY_WILD || (family == FAMILY_LOCAL && address == host);
        let this_display = entry_number.is_empty() || entry_number == number.as_bytes();
        if here && this_display && name == MIT_MAGIC_COOKIE {
            return Some((name.to_vec(), data.to_vec()));
        }
    }
}

use crate::keydev::X11Target;

/// Connects to the X server of a local display, through its Unix socket only.
pub struct XConnector {
    display: LocalDisplay,
    authority: Option<PathBuf>,
    socket_dir: PathBuf,
    deadline: Duration,
}

impl XConnector {
    /// The connector for `target`, or `None` if its display is not a local one
    /// ([`local_display`]).
    #[must_use]
    pub fn new(target: &X11Target) -> Option<Self> {
        Some(Self {
            display: local_display(target.display.to_str()?)?,
            authority: target.authority.clone(),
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

/// Connects to the socket at `path` without ever blocking: a socket whose queue is full is
/// tried again until `until`. The stream it gives is blocking again.
fn connect_socket(path: &Path, until: Instant) -> Result<UnixStream, Problem> {
    let failed =
        |error: rustix::io::Errno| Problem::CannotOpen(OsError::from(&io::Error::from(error)));
    let address = rustix::net::SocketAddrUnix::new(path).map_err(failed)?;
    loop {
        let socket = rustix::net::socket_with(
            rustix::net::AddressFamily::UNIX,
            rustix::net::SocketType::STREAM,
            rustix::net::SocketFlags::NONBLOCK | rustix::net::SocketFlags::CLOEXEC,
            None,
        )
        .map_err(failed)?;
        match rustix::net::connect(&socket, &address) {
            Ok(()) => {
                let stream = UnixStream::from(socket);
                stream
                    .set_nonblocking(false)
                    .map_err(|error| Problem::CannotOpen(OsError::from(&error)))?;
                return Ok(stream);
            }
            // A Unix socket whose listener's queue is full says "try again" at once.
            Err(rustix::io::Errno::AGAIN) if Instant::now() + CONNECT_RETRY < until => {
                std::thread::sleep(CONNECT_RETRY);
            }
            Err(rustix::io::Errno::AGAIN) => return Err(problem_of(io::ErrorKind::TimedOut)),
            Err(error) => return Err(failed(error)),
        }
    }
}

/// The whole setup on an open socket: the X connection, XInput 2.1 and the selection.
fn set_up(
    stream: UnixStream,
    display: LocalDisplay,
    auth: Option<(Vec<u8>, Vec<u8>)>,
) -> Result<XSource, Problem> {
    let opened = |error: io::Error| Problem::CannotOpen(OsError::from(&error));
    let (stream, _) = DefaultStream::from_unix_stream(stream).map_err(opened)?;
    let (auth_name, auth_data) = auth.unwrap_or_default();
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
    // Every device, as `xinput test-xi2 --root` selects: that selection is what was seen
    // to receive Right Ctrl through XWayland on COSMIC with another application focused
    // (#2657). Copies from a slave and its master are folded into one by `Held`. And the
    // hierarchy, so that a device removed while it holds a key releases it.
    let mask = xinput::EventMask {
        deviceid: u16::from(xinput::Device::ALL),
        mask: vec![
            xinput::XIEventMask::RAW_KEY_PRESS
                | xinput::XIEventMask::RAW_KEY_RELEASE
                | xinput::XIEventMask::RAW_BUTTON_PRESS
                | xinput::XIEventMask::RAW_BUTTON_RELEASE
                | xinput::XIEventMask::HIERARCHY,
        ],
    };
    connection
        .xinput_xi_select_events(root, &[mask])
        .map_err(|error| connection_problem(&error))?
        .check()
        .map_err(|error| reply_problem(&error))?;
    Ok(XSource { connection })
}

/// Setup threads still running: for the test that a given-up setup does not linger.
#[cfg(test)]
static SETUPS_RUNNING: std::sync::atomic::AtomicUsize = std::sync::atomic::AtomicUsize::new(0);

/// Counts a setup thread while it runs (tests only).
struct SetupRunning;

impl SetupRunning {
    fn start() -> Self {
        #[cfg(test)]
        SETUPS_RUNNING.fetch_add(1, std::sync::atomic::Ordering::SeqCst);
        Self
    }
}

impl Drop for SetupRunning {
    fn drop(&mut self) {
        #[cfg(test)]
        SETUPS_RUNNING.fetch_sub(1, std::sync::atomic::Ordering::SeqCst);
    }
}

impl Connector for XConnector {
    type Source = XSource;

    fn connect(&mut self) -> Result<XSource, Problem> {
        let until = Instant::now() + self.deadline;
        let opened = |error: io::Error| Problem::CannotOpen(OsError::from(&error));
        // Nothing before the setup's thread can block: the authority file is read without
        // waiting and the socket connected without waiting.
        let auth = self.authority.as_deref().and_then(|path| {
            let host = rustix::system::uname().nodename().to_bytes().to_vec();
            authority(path, self.display, &host)
        });
        let path = self.socket_dir.join(format!("X{}", self.display.number));
        let stream = connect_socket(&path, until)?;
        // A second handle on the same socket: shutting it down ends a setup that waits on a
        // server that never answers, so that no thread is left behind.
        let cut = stream.try_clone().map_err(opened)?;
        let display = self.display;
        let (done, outcome) = std::sync::mpsc::channel();
        std::thread::Builder::new()
            .name("conch-voice-keys-x11-setup".to_owned())
            .spawn(move || {
                let running = SetupRunning::start();
                let result = set_up(stream, display, auth);
                drop(running);
                let _ = done.send(result);
            })
            .map_err(opened)?;
        let left = until.saturating_duration_since(Instant::now());
        match outcome.recv_timeout(left) {
            Ok(result) => result,
            Err(_) => {
                let _ = cut.shutdown(std::net::Shutdown::Both);
                Err(problem_of(io::ErrorKind::TimedOut))
            }
        }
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

    fn release(&self, keys: Vec<Key>) -> Result<(), LoopGone> {
        for key in keys {
            self.inputs
                .send(Input::Key(KeyEvent {
                    key,
                    action: KeyAction::Release,
                }))
                .map_err(|_| LoopGone)?;
        }
        Ok(())
    }

    /// Reads `source` until its connection ends, and says so.
    fn read(&mut self, mut source: C::Source) -> Result<(), LoopGone> {
        self.tell(DeviceState::Ready)?;
        let problem = loop {
            match source.next() {
                Ok(Next::Raw(event)) => {
                    if let Some(key) = key_event(&self.bindings, event.raw)
                        && self.held.changes(key, event.source)
                    {
                        self.inputs.send(Input::Key(key)).map_err(|_| LoopGone)?;
                    }
                }
                Ok(Next::Gone(devices)) => {
                    for device in devices {
                        let released = self.held.forget_source(device);
                        self.release(released)?;
                    }
                }
                Ok(Next::Other) => {}
                Err(problem) => break problem,
            }
        };
        // Whatever was held is released before the loop hears of the loss, and nothing held
        // carries over to the next connection.
        let released = self.held.forget_all();
        self.release(released)?;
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
        /// Devices the server removed or disabled.
        Gone(Vec<u16>),
        /// An event of nothing the source looks at.
        Other,
    }

    /// A connection that gives these steps, then ends.
    struct Fake(VecDeque<Step>);

    impl Fake {
        fn new(steps: impl IntoIterator<Item = Step>) -> Self {
            Self(steps.into_iter().collect())
        }
    }

    impl RawSource for Fake {
        fn next(&mut self) -> Result<Next, Problem> {
            match self.0.pop_front() {
                Some(Step::Raw(raw, source)) => Ok(Next::Raw(RawEvent { raw, source })),
                Some(Step::Gone(devices)) => Ok(Next::Gone(devices)),
                Some(Step::Other) => Ok(Next::Other),
                None => Err(Problem::Ended),
            }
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

    /// #2657 review: a hold is never ended by a guess. Other input, however much, does not
    /// release a held key; only its release, its device's removal or the connection's end
    /// does (a release XWayland never sends is the desktop's transmit ceiling's to end).
    #[test]
    fn a_hold_ends_only_on_a_release_or_a_loss() {
        let first = Fake::new(
            [Step::Raw(Raw::KeyPress(105), 3)]
                .into_iter()
                .chain((0..1000).map(|_| Step::Other))
                .chain([
                    // Another key and another button, pressed and released, on the same and
                    // another device.
                    Step::Raw(Raw::KeyPress(30), 3),
                    Step::Raw(Raw::KeyRelease(30), 3),
                    Step::Raw(Raw::ButtonPress(1), 7),
                    Step::Raw(Raw::ButtonRelease(1), 7),
                    // A device that holds nothing goes.
                    Step::Gone(vec![7]),
                    // Mute pressed: talk is still held here.
                    Step::Raw(Raw::ButtonPress(8), 7),
                ]),
        );
        assert_eq!(
            watch(first, None, 6),
            [
                "ready",
                "talk Press",
                "mute Press",
                // Only at the connection's end.
                "talk Release",
                "mute Release",
                "lost"
            ]
        );
    }

    /// #2657 review: a device the server removes or disables while it holds a key releases
    /// it, since no release will come from it; a hold by another device stays.
    #[test]
    fn a_device_gone_while_holding_releases_its_holds() {
        let first = Fake::new([
            Step::Raw(Raw::KeyPress(105), 3),
            Step::Raw(Raw::ButtonPress(8), 7),
            Step::Gone(vec![3, 12]),
            // Talk was released; mute is still held, so this is a marker after it.
            Step::Raw(Raw::KeyPress(105), 4),
        ]);
        assert_eq!(
            watch(first, None, 7),
            [
                "ready",
                "talk Press",
                "mute Press",
                "talk Release",
                "talk Press",
                "talk Release",
                "mute Release",
            ]
        );
    }

    /// #2657 review: two keyboards holding talk keep it held until the last lets go. The
    /// mute press between the two releases shows when talk ended.
    #[test]
    fn two_physical_holds_last_until_the_last_release() {
        let first = Fake::new([
            Step::Raw(Raw::KeyPress(105), 3),
            Step::Raw(Raw::KeyPress(105), 9),
            Step::Raw(Raw::KeyRelease(105), 3),
            Step::Raw(Raw::KeyRelease(105), 3),
            Step::Raw(Raw::ButtonPress(8), 7),
            Step::Raw(Raw::KeyRelease(105), 9),
        ]);
        assert_eq!(
            watch(first, None, 6),
            [
                "ready",
                "talk Press",
                "mute Press",
                "talk Release",
                "mute Release",
                "lost"
            ]
        );
    }

    /// The same table as the desktop listing's (`desktop/tests/unit/voice-keydevices.test.ts`,
    /// "XWayland key reading"), so that the two agree on what a local display is.
    #[test]
    fn only_a_local_display_is_taken() {
        for (text, number, screen) in [
            (":0", 0, 0),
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
            // #2657 review: X02 is not X2, so a leading zero is refused on both sides.
            ":02",
            "unix:0002.0",
            ":00",
            ":1.01",
        ] {
            assert!(local_display(text).is_none(), "{text}");
            let target = X11Target {
                display: text.into(),
                authority: None,
            };
            assert!(XConnector::new(&target).is_none(), "{text}");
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

    /// One authority entry in Xau's format.
    fn entry(family: u16, address: &[u8], number: &[u8], name: &[u8], data: &[u8]) -> Vec<u8> {
        let mut bytes = family.to_be_bytes().to_vec();
        for field in [address, number, name, data] {
            bytes.extend(u16::try_from(field.len()).unwrap().to_be_bytes());
            bytes.extend(field);
        }
        bytes
    }

    #[test]
    fn the_cookie_is_this_hosts_entry_for_this_display() {
        let cookie_name = b"MIT-MAGIC-COOKIE-1";
        let file = [
            entry(
                FAMILY_LOCAL,
                b"elsewhere",
                b"1",
                cookie_name,
                b"not-this-host",
            ),
            entry(
                FAMILY_LOCAL,
                b"here",
                b"2",
                cookie_name,
                b"not-this-display",
            ),
            entry(
                FAMILY_LOCAL,
                b"here",
                b"1",
                b"XDM-AUTHORIZATION-1",
                b"not-this-kind",
            ),
            entry(FAMILY_LOCAL, b"here", b"1", cookie_name, b"fake-cookie-1"),
        ]
        .concat();
        assert_eq!(
            cookie(&file, 1, b"here"),
            Some((cookie_name.to_vec(), b"fake-cookie-1".to_vec()))
        );
        assert_eq!(cookie(&file, 3, b"here"), None);
        // A wildcard entry with no number is for every host and display.
        let wild = entry(FAMILY_WILD, b"", b"", cookie_name, b"fake-cookie-2");
        assert_eq!(
            cookie(&wild, 7, b"here").map(|(_, data)| data),
            Some(b"fake-cookie-2".to_vec())
        );
        // A file cut short is no entry, not a panic.
        assert_eq!(cookie(&file[..file.len() - 3], 1, b"here"), None);
        assert_eq!(cookie(&[], 1, b"here"), None);
    }

    /// #2657 review: an authority file that is a FIFO with no writer is not waited on.
    #[test]
    fn a_fifo_for_an_authority_file_is_no_authority_at_once() {
        let dir = tempfile::tempdir().unwrap();
        let fifo = dir.path().join("Xauthority");
        rustix::fs::mknodat(
            rustix::fs::CWD,
            &fifo,
            rustix::fs::FileType::Fifo,
            rustix::fs::Mode::RUSR | rustix::fs::Mode::WUSR,
            0,
        )
        .unwrap();
        let (done, outcome) = std::sync::mpsc::channel();
        std::thread::spawn(move || {
            let display = LocalDisplay {
                number: 1,
                screen: 0,
            };
            let _ = done.send(authority(&fifo, display, b"here").is_none());
        });
        assert_eq!(outcome.recv_timeout(Duration::from_secs(5)), Ok(true));
        // And a missing file is none too.
        let display = LocalDisplay {
            number: 1,
            screen: 0,
        };
        assert!(authority(&dir.path().join("missing"), display, b"here").is_none());
    }

    /// A connector for display `:number` in `dir`, with `deadline`.
    fn connector_in(dir: &Path, number: u16, deadline: Duration) -> XConnector {
        let target = X11Target {
            display: format!(":{number}").into(),
            authority: Some(dir.join("no-such-authority")),
        };
        XConnector::new(&target)
            .unwrap()
            .with_socket_dir(dir.to_owned(), deadline)
    }

    /// #2657 review: a server that accepts the connection and never answers does not hold
    /// the setup past its deadline, and the setup's thread ends, not left waiting.
    #[test]
    fn a_silent_server_is_given_up_on_at_the_deadline() {
        let dir = tempfile::tempdir().unwrap();
        let _listener = std::os::unix::net::UnixListener::bind(dir.path().join("X7")).unwrap();
        let mut connector = connector_in(dir.path(), 7, Duration::from_millis(200));
        let started = Instant::now();
        let outcome = connector.connect();
        assert!(started.elapsed() < Duration::from_secs(2));
        match outcome {
            Err(Problem::CannotOpen(error)) => assert_eq!(error.kind(), io::ErrorKind::TimedOut),
            _ => panic!("a silent server is a server that cannot be reached"),
        }
        // The setup's thread ends once its socket is shut.
        let until = Instant::now() + Duration::from_secs(5);
        while SETUPS_RUNNING.load(std::sync::atomic::Ordering::SeqCst) != 0 {
            assert!(Instant::now() < until, "the setup thread was left running");
            std::thread::sleep(Duration::from_millis(5));
        }
        // And nothing there at all is a refusal at once.
        let mut absent = connector_in(dir.path(), 8, Duration::from_secs(5));
        assert!(matches!(absent.connect(), Err(Problem::CannotOpen(_))));
    }

    /// #2657 review: a socket whose queue is full does not block the connect; the deadline
    /// counts from the first attempt.
    #[test]
    fn a_full_socket_queue_is_given_up_on_at_the_deadline() {
        use rustix::net::{AddressFamily, SocketAddrUnix, SocketFlags, SocketType};
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("X9");
        let listener = rustix::net::socket(AddressFamily::UNIX, SocketType::STREAM, None).unwrap();
        let address = SocketAddrUnix::new(&path).unwrap();
        rustix::net::bind(&listener, &address).unwrap();
        // A queue of nothing (Linux still lets one wait), never accepted from.
        rustix::net::listen(&listener, 0).unwrap();
        let mut queued = Vec::new();
        loop {
            let socket = rustix::net::socket_with(
                AddressFamily::UNIX,
                SocketType::STREAM,
                SocketFlags::NONBLOCK,
                None,
            )
            .unwrap();
            if rustix::net::connect(&socket, &address).is_err() {
                break;
            }
            queued.push(socket);
            assert!(queued.len() < 64, "the queue never filled");
        }
        let mut connector = connector_in(dir.path(), 9, Duration::from_millis(200));
        let (done, outcome) = std::sync::mpsc::channel();
        std::thread::spawn(move || {
            let _ = done.send(matches!(
                connector.connect(),
                Err(Problem::CannotOpen(error)) if error.kind() == io::ErrorKind::TimedOut
            ));
        });
        assert_eq!(outcome.recv_timeout(Duration::from_secs(5)), Ok(true));
    }
}
