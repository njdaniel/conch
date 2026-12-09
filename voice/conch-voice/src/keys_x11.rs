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
//!   (`XI_RawKeyPress`, `XI_RawKeyRelease`, `XI_RawButtonPress`, `XI_RawButtonRelease`),
//!   and the hierarchy (`XI_HierarchyChanged`). The server may send each event twice, from
//!   the physical device and from its master; the two copies are one transition (see the
//!   hold rules below).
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
//!   configured key, or to nothing. Nothing here formats, logs or stores a key code or an
//!   event (with `extra-traits` off, `x11rb`'s events have only a placeholder `Debug`, and
//!   nothing here uses even that). `x11rb`'s own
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
//! - **Holds, per binding** (#2657 review; `Binding`). A slave's copy and its master's fold
//!   into one; a device that sends a press again with no release between missed its
//!   release. Talk: every fresh press, from any device, is passed on (the push-to-talk
//!   machine ignores a press while it transmits, and after the transmit ceiling ended a
//!   stale hold the next press talks again); the release of the device pressed last ends
//!   talk and clears every hold, and other devices' releases are not passed on. So with two
//!   keyboards both holding talk, releasing the one pressed last ends talk. Mute and deafen
//!   toggle on each press: a press is passed on only when nothing holds the binding, or
//!   when the holding device presses again after a missed release; a second device
//!   pressing while another holds never toggles.
//! - **Only this computer's X server, this user's or root's, and not for long.** `DISPLAY`
//!   must be `:N`, `:N.S`, `unix:N` or `unix:N.S` with no leading zero (the forms the
//!   desktop's listing accepts), and only its socket in `/tmp/.X11-unix` is connected to: a
//!   host or TCP display is refused without a connection. Before a byte is sent or read,
//!   the process at the socket must be this user or root (`SO_PEERCRED`): another user could
//!   have bound the name first to collect the cookie or send keys. The socket is connected
//!   without blocking (a full queue is tried again); the authority file (`XAUTHORITY`; none
//!   if it is set and empty; else `~/.Xauthority`) is opened without blocking and read only
//!   if it is a regular file, on the setup's thread with the X connection, the XInput query
//!   and the selection, and all of it must finish within [`SETUP_DEADLINE`] of the first
//!   attempt. A server that accepts and never answers is given up on, its socket shut so
//!   that the thread ends; a thread stuck on the file is left to end by itself, and no other
//!   attempt starts until it has. Either way the evdev watcher runs as before.
//!
//! What it cannot know: whether the compositor forwards keys while another application has
//! focus. With COSMIC's setting off (or on a desktop without one), XWayland sees keys only
//! while an X11 window has focus, so the source is open and hears nothing. That is a
//! property of the desktop; the owner has to say it, since nothing here can see it.

use std::io;
use std::os::unix::net::UnixStream;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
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
/// its source, so both copies of one transition have the same `source` and different
/// `device`s.
#[derive(Clone, Copy, PartialEq, Eq)]
pub struct RawEvent {
    /// What happened.
    pub raw: Raw,
    /// The device that sent this copy.
    pub device: u16,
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
    let (raw, device, source) = match event {
        Event::XinputRawKeyPress(e) if u32::from(e.flags) & repeat == 0 => {
            (Raw::KeyPress(e.detail), e.deviceid, e.sourceid)
        }
        Event::XinputRawKeyRelease(e) => (Raw::KeyRelease(e.detail), e.deviceid, e.sourceid),
        Event::XinputRawButtonPress(e) => (Raw::ButtonPress(e.detail), e.deviceid, e.sourceid),
        Event::XinputRawButtonRelease(e) => (Raw::ButtonRelease(e.detail), e.deviceid, e.sourceid),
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
    Next::Raw(RawEvent {
        raw,
        device,
        source,
    })
}

/// One physical device's hold of a key: the device and the devices whose copy of its press
/// was seen (the slave's own and its master's).
struct Hold {
    source: u16,
    copies: Vec<u16>,
}

/// What is held of one binding.
///
/// The copies of one transition, a slave's and its master's, name the same source from
/// different devices and fold into one. A press that a device already sent, with no release
/// between, is a fresh press whose release was missed (XWayland drops one when focus moves
/// from an X11 window to a Wayland one).
///
/// - **Talk** (`toggle` false): every fresh press, from any source, is passed on (the
///   push-to-talk machine ignores a press while it transmits; after the transmit ceiling
///   ended a stale hold, it starts talk again). The source of the last press is the one
///   whose release ends talk: that release is passed on and clears every hold, so a stale
///   hold elsewhere cannot keep talk open; a release from another source is not passed on.
///   With two keyboards both holding talk, releasing the one pressed last ends talk.
/// - **Mute, deafen** (`toggle` true; each press toggles): every device holding the binding
///   is recorded, but a press is passed on only when no device holds it, or when a device
///   presses again with no release seen (a missed release). A second device pressing while
///   another holds never toggles, nor does the first pressing again while the second still
///   holds.
#[derive(Default)]
struct Binding {
    toggle: bool,
    holds: Vec<Hold>,
    /// The source of the last press passed on.
    last: Option<u16>,
}

impl Binding {
    fn toggle() -> Self {
        Self {
            toggle: true,
            ..Self::default()
        }
    }

    /// Whether a copy from `device` of a press on `source` is passed on.
    fn press(&mut self, device: u16, source: u16) -> bool {
        let index = self.holds.iter().position(|hold| hold.source == source);
        let fresh = match index {
            // The same device again, with no release between: the release was missed. A
            // toggle another device still holds is not toggled by it.
            Some(index) if self.holds[index].copies.contains(&device) => {
                self.holds[index].copies = vec![device];
                if self.toggle && self.holds.len() > 1 {
                    return false;
                }
                true
            }
            // Another copy of a press already passed on.
            Some(index) => {
                self.holds[index].copies.push(device);
                return false;
            }
            // A toggle held elsewhere: recorded, so that it keeps the binding held, but not
            // passed on.
            None if self.toggle && !self.holds.is_empty() => {
                self.holds.push(Hold {
                    source,
                    copies: vec![device],
                });
                return false;
            }
            None => {
                self.holds.push(Hold {
                    source,
                    copies: vec![device],
                });
                true
            }
        };
        self.last = Some(source);
        fresh
    }

    /// Whether a copy of a release on `source` is passed on. Talk: only the first, from the
    /// source of the last press, and it ends every hold. A toggle: its holds end one by one,
    /// and the release that ends the last is passed on (the machine ignores it).
    fn release(&mut self, source: u16) -> bool {
        if self.toggle {
            let was_down = !self.holds.is_empty();
            self.holds.retain(|hold| hold.source != source);
            if self.holds.is_empty() {
                self.last = None;
            }
            return was_down && self.holds.is_empty();
        }
        if self.last == Some(source) {
            self.clear()
        } else {
            self.holds.retain(|hold| hold.source != source);
            false
        }
    }

    /// Ends every hold; whether anything was held.
    fn clear(&mut self) -> bool {
        let was_down = !self.holds.is_empty();
        self.holds.clear();
        self.last = None;
        was_down
    }
}

/// What is held of each binding (#2657 review); see [`Binding`] for the rules.
struct Held {
    talk: Binding,
    mute: Binding,
    deafen: Binding,
}

impl Default for Held {
    fn default() -> Self {
        Self {
            talk: Binding::default(),
            mute: Binding::toggle(),
            deafen: Binding::toggle(),
        }
    }
}

impl Held {
    fn of(&mut self, key: Key) -> &mut Binding {
        match key {
            Key::Talk => &mut self.talk,
            Key::Mute => &mut self.mute,
            Key::Deafen => &mut self.deafen,
        }
    }

    /// Whether `event`, a copy from `device` of a transition on `source`, is passed on.
    fn changes(&mut self, event: KeyEvent, device: u16, source: u16) -> bool {
        let binding = self.of(event.key);
        match event.action {
            KeyAction::Press => binding.press(device, source),
            KeyAction::Release => binding.release(source),
        }
    }

    /// `source` is gone: a release, as far as its holds go. The keys whose release that is.
    fn forget_source(&mut self, source: u16) -> Vec<Key> {
        [Key::Talk, Key::Mute, Key::Deafen]
            .into_iter()
            .filter(|&key| self.of(key).release(source))
            .collect()
    }

    /// Ends every hold; the keys that were down.
    fn forget_all(&mut self) -> Vec<Key> {
        [Key::Talk, Key::Mute, Key::Deafen]
            .into_iter()
            .filter(|&key| self.of(key).clear())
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

/// Why a connection to the X server was not made, in words for the one line about the key
/// source (`keydev::choose`). It holds no path, uid or display.
pub enum SetupError {
    /// What stands for it as a device problem.
    Problem(Problem),
    /// The process at the socket is neither this user nor root, so nothing was sent to it
    /// and nothing it says is read (#2657 review).
    ForeignPeer,
    /// A setup started earlier has not finished, so no other is started.
    Busy,
    /// The server refused the connection's setup: no cookie, or the wrong one.
    Rejected,
}

impl std::fmt::Display for SetupError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            SetupError::Problem(problem) => write!(f, "{problem}"),
            SetupError::ForeignPeer => {
                f.write_str("the X socket is not owned by this user or root")
            }
            SetupError::Busy => f.write_str("an earlier attempt to connect has not finished"),
            SetupError::Rejected => f.write_str("the X server refused the connection"),
        }
    }
}

impl SetupError {
    /// The device problem it is, for the watcher, which counts it as not connecting.
    fn problem(self) -> Problem {
        match self {
            SetupError::Problem(problem) => problem,
            SetupError::ForeignPeer => problem_of(io::ErrorKind::PermissionDenied),
            SetupError::Busy => problem_of(io::ErrorKind::WouldBlock),
            SetupError::Rejected => problem_of(io::ErrorKind::ConnectionRefused),
        }
    }
}

impl From<Problem> for SetupError {
    fn from(problem: Problem) -> Self {
        SetupError::Problem(problem)
    }
}

/// Connects to the X server of a local display, through its Unix socket only.
pub struct XConnector {
    display: LocalDisplay,
    authority: Option<PathBuf>,
    socket_dir: PathBuf,
    deadline: Duration,
    /// Whether a setup thread is still running: at most one is, however often the watcher
    /// tries again, even if one is stuck reading a stalled authority file.
    busy: Arc<AtomicBool>,
    /// Run on the setup thread before anything else: a test's way to stall it.
    #[cfg(test)]
    stall: Option<Arc<dyn Fn() + Send + Sync>>,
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
            busy: Arc::new(AtomicBool::new(false)),
            #[cfg(test)]
            stall: None,
        })
    }

    /// The same, with its sockets in `socket_dir` and its own deadline: for tests.
    #[must_use]
    pub fn with_socket_dir(mut self, socket_dir: PathBuf, deadline: Duration) -> Self {
        self.socket_dir = socket_dir;
        self.deadline = deadline;
        self
    }

    /// Connects, selects the raw events, or says why not in words (`keydev::choose` logs
    /// them). Everything, the authority file's read included, finishes within the deadline
    /// or is given up on; a result that comes after it is dropped.
    ///
    /// # Errors
    ///
    /// The [`SetupError`] that says why.
    pub fn open(&mut self) -> Result<XSource, SetupError> {
        let until = Instant::now() + self.deadline;
        if self.busy.load(Ordering::SeqCst) {
            return Err(SetupError::Busy);
        }
        let path = self.socket_dir.join(format!("X{}", self.display.number));
        let display = self.display;
        let authority_path = self.authority.clone();
        // Where the setup's socket goes once connected, so that a caller that gave up can
        // shut it; and whether it gave up, so that a socket connected later is shut at once.
        let cut: Arc<Mutex<Cut>> = Arc::default();
        let worker_cut = Arc::clone(&cut);
        let (done, outcome) = std::sync::mpsc::channel();
        self.busy.store(true, Ordering::SeqCst);
        let busy = Busy(Arc::clone(&self.busy));
        #[cfg(test)]
        let stall = self.stall.clone();
        let spawned = std::thread::Builder::new()
            .name("conch-voice-keys-x11-setup".to_owned())
            .spawn(move || {
                let _busy = busy;
                #[cfg(test)]
                if let Some(stall) = stall {
                    stall();
                }
                // Sent to nobody once the caller has given up: the result is dropped.
                let _ = done.send(attempt(&path, until, display, authority_path, &worker_cut));
            });
        if let Err(error) = spawned {
            self.busy.store(false, Ordering::SeqCst);
            return Err(Problem::CannotOpen(OsError::from(&error)).into());
        }
        let left = until.saturating_duration_since(Instant::now());
        match outcome.recv_timeout(left) {
            // A result already queued can come back after the deadline: it is too late too.
            Ok(result) if Instant::now() <= until => result,
            _ => {
                // Ends a setup waiting on the server; one stuck before it has a socket ends
                // when that step does, and until then no other starts.
                if let Ok(mut cut) = cut.lock() {
                    cut.given_up = true;
                    if let Some(stream) = cut.stream.take() {
                        let _ = stream.shutdown(std::net::Shutdown::Both);
                    }
                }
                Err(problem_of(io::ErrorKind::TimedOut).into())
            }
        }
    }
}

/// The setup's socket, for the caller to shut if it gives up.
#[derive(Default)]
struct Cut {
    stream: Option<UnixStream>,
    given_up: bool,
}

/// One attempt, on the setup's thread, all of it under the caller's deadline: the socket's
/// name looked up and connected, the peer checked, the authority file read, the X setup.
fn attempt(
    path: &Path,
    until: Instant,
    display: LocalDisplay,
    authority_path: Option<PathBuf>,
    cut: &Mutex<Cut>,
) -> Result<XSource, SetupError> {
    let opened = |error: io::Error| Problem::CannotOpen(OsError::from(&error));
    let stream = connect_socket(path, until)?;
    // Before a byte is sent (the cookie is in the first) or read: the server must be this
    // user's or root's, not whoever else bound the socket's name first.
    let peer = rustix::net::sockopt::socket_peercred(&stream)
        .map_err(|error| Problem::CannotOpen(OsError::from(&io::Error::from(error))))?;
    if !peer_allowed(peer.uid.as_raw(), rustix::process::getuid().as_raw()) {
        return Err(SetupError::ForeignPeer);
    }
    {
        let mut cut = cut.lock().map_err(|_| problem_of(io::ErrorKind::Other))?;
        if cut.given_up {
            return Err(problem_of(io::ErrorKind::TimedOut).into());
        }
        cut.stream = Some(stream.try_clone().map_err(opened)?);
    }
    // The authority file is read here, under the deadline: a regular file on a stalled
    // mount can block its read.
    let auth = authority_path.as_deref().and_then(|path| {
        let host = rustix::system::uname().nodename().to_bytes().to_vec();
        authority(path, display, &host)
    });
    set_up(stream, display, auth)
}

/// Clears the connector's `busy` flag when the setup thread ends, however it ends.
struct Busy(Arc<AtomicBool>);

impl Drop for Busy {
    fn drop(&mut self) {
        self.0.store(false, Ordering::SeqCst);
    }
}

/// Whether a process of user `peer` may be the X server for a client of user `me`: the same
/// user (XWayland, Xvfb, a rootless Xorg), or root (a root Xorg). Any other user could have
/// bound the socket's name to collect the cookie or send keys.
#[must_use]
pub fn peer_allowed(peer: u32, me: u32) -> bool {
    peer == me || peer == 0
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
) -> Result<XSource, SetupError> {
    let opened = |error: io::Error| Problem::CannotOpen(OsError::from(&error));
    let (stream, _) = DefaultStream::from_unix_stream(stream).map_err(opened)?;
    let (auth_name, auth_data) = auth.unwrap_or_default();
    let screen = usize::from(display.screen);
    let connection =
        RustConnection::connect_to_stream_with_auth_info(stream, screen, auth_name, auth_data)
            .map_err(|error| match error {
                ConnectError::SetupAuthenticate(_) | ConnectError::SetupFailed(_) => {
                    SetupError::Rejected
                }
                other => connect_problem(&other).into(),
            })?;
    if connection
        .extension_information(xinput::X11_EXTENSION_NAME)
        .map_err(|error| connection_problem(&error))?
        .is_none()
    {
        return Err(problem_of(io::ErrorKind::Unsupported).into());
    }
    let version = connection
        .xinput_xi_query_version(2, 2)
        .map_err(|error| connection_problem(&error))?
        .reply()
        .map_err(|error| reply_problem(&error))?;
    if !xinput_ok(version.major_version, version.minor_version) {
        return Err(problem_of(io::ErrorKind::Unsupported).into());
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

impl Connector for XConnector {
    type Source = XSource;

    fn connect(&mut self) -> Result<XSource, Problem> {
        self.open().map_err(SetupError::problem)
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
                        && self.held.changes(key, event.device, event.source)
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
    use std::sync::mpsc as sync_mpsc;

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
        /// A raw event from a physical device's own copy (`device == source`).
        Raw(Raw, u16),
        /// A raw event's copy sent by `device` on behalf of `source` (a master's copy).
        Copy(Raw, u16, u16),
        /// Devices the server removed or disabled.
        Gone(Vec<u16>),
        /// An event of nothing the source looks at.
        Other,
        /// Signals that all scripted events have been processed. The connection stays
        /// open, with nothing more on it, until the test drops the sender for `open`.
        Hang {
            reached: sync_mpsc::Sender<()>,
            open: sync_mpsc::Receiver<()>,
        },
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
            let raw = |raw, device, source| {
                Ok(Next::Raw(RawEvent {
                    raw,
                    device,
                    source,
                }))
            };
            match self.0.pop_front() {
                Some(Step::Raw(event, source)) => raw(event, source, source),
                Some(Step::Copy(event, device, source)) => raw(event, device, source),
                Some(Step::Gone(devices)) => Ok(Next::Gone(devices)),
                Some(Step::Other) => Ok(Next::Other),
                Some(Step::Hang { reached, open }) => {
                    let _ = reached.send(());
                    let _ = open.recv();
                    Err(Problem::Ended)
                }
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
    fn inputs(first: Fake, again: Option<Fake>, count: usize) -> Vec<Input> {
        let (inputs, mut received) = mpsc::unbounded_channel();
        let connector = Connections(
            [Err(problem_of(io::ErrorKind::ConnectionRefused))]
                .into_iter()
                .chain(again.map(Ok))
                .collect(),
        );
        std::thread::spawn(move || run(connector, first, bindings(), quick(), inputs));
        (0..count)
            .map(|_| received.blocking_recv().unwrap())
            .collect()
    }

    fn watch(first: Fake, again: Option<Fake>, count: usize) -> Vec<String> {
        inputs(first, again, count).iter().map(word).collect()
    }

    /// The master keyboard's device id in these tests; slaves are 3 and up.
    const MASTER: u16 = 2;

    #[test]
    fn a_lost_connection_is_a_lost_device_said_once_and_then_ready_again() {
        // Each press and release twice, as a slave (3) and its master both send it, naming
        // the slave as their source.
        let first = Fake::new([
            Step::Raw(Raw::KeyPress(105), 3),
            Step::Copy(Raw::KeyPress(105), MASTER, 3),
            Step::Raw(Raw::KeyPress(30), 3),
            Step::Raw(Raw::KeyRelease(105), 3),
            Step::Copy(Raw::KeyRelease(105), MASTER, 3),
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
                    Step::Raw(Raw::ButtonPress(8), 8),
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

    /// #2657 review: of two devices holding talk, the one removed ends only its own hold;
    /// talk stays held by the other until its release.
    #[test]
    fn of_two_holders_one_removed_keeps_the_key_held() {
        let first = Fake::new([
            Step::Raw(Raw::KeyPress(105), 3),
            Step::Raw(Raw::KeyPress(105), 9),
            Step::Gone(vec![3]),
            // Marker: talk is still held here.
            Step::Raw(Raw::ButtonPress(8), 7),
            Step::Raw(Raw::KeyRelease(105), 9),
        ]);
        assert_eq!(
            watch(first, None, 6),
            [
                "ready",
                "talk Press",
                // The second keyboard's press is passed on: it is a press of its own.
                "talk Press",
                "mute Press",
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
            Step::Copy(Raw::KeyPress(105), MASTER, 3),
            Step::Raw(Raw::KeyPress(105), 9),
            Step::Copy(Raw::KeyPress(105), MASTER, 9),
            Step::Raw(Raw::KeyRelease(105), 3),
            Step::Copy(Raw::KeyRelease(105), MASTER, 3),
            Step::Raw(Raw::ButtonPress(8), 7),
            Step::Raw(Raw::KeyRelease(105), 9),
            Step::Copy(Raw::KeyRelease(105), MASTER, 9),
        ]);
        assert_eq!(
            watch(first, None, 7),
            [
                "ready",
                "talk Press",
                "talk Press",
                "mute Press",
                "talk Release",
                "mute Release",
                "lost"
            ]
        );
    }

    /// #2657 review: a press the same device already sent, with no release between, is a
    /// new press whose release was missed. It is passed on, and its master's copy is still
    /// folded into it.
    #[test]
    fn a_press_after_a_missed_release_is_a_new_press() {
        let first = Fake::new([
            Step::Raw(Raw::KeyPress(105), 3),
            Step::Copy(Raw::KeyPress(105), MASTER, 3),
            // The release never came; the key is pressed again.
            Step::Raw(Raw::KeyPress(105), 3),
            Step::Copy(Raw::KeyPress(105), MASTER, 3),
            Step::Raw(Raw::KeyRelease(105), 3),
            Step::Copy(Raw::KeyRelease(105), MASTER, 3),
        ]);
        assert_eq!(
            watch(first, None, 5),
            ["ready", "talk Press", "talk Press", "talk Release", "lost"]
        );
    }

    /// The push-to-talk machine, ready to talk, with a one-second ceiling.
    fn ready_ptt() -> conch_voice_control::Ptt {
        use conch_voice_control::{Ptt, PttInput};
        let (mut ptt, _) = Ptt::new(Duration::from_secs(1));
        for input in [
            PttInput::KeyDevice(true),
            PttInput::Microphone(true),
            PttInput::PublishGrant(true),
            PttInput::Connected(true),
        ] {
            ptt.handle(Duration::ZERO, input);
        }
        ptt
    }

    /// Delivers `input` at `now`, and tells the machine the gate shut whenever it shuts it,
    /// as the gate would.
    fn deliver(
        ptt: &mut conch_voice_control::Ptt,
        now: Duration,
        input: conch_voice_control::PttInput,
    ) {
        use conch_voice_control::{GateCommand, PttInput, PttOutput};
        let shuts = ptt.handle(now, input).into_iter().any(|output| {
            matches!(
                output,
                PttOutput::Gate(GateCommand::Shut | GateCommand::ForceShut(_))
            )
        });
        if shuts {
            ptt.handle(now, PttInput::GateShut);
        }
    }

    /// The key events a watcher on `steps` passes on, up to its end (the connection's loss
    /// releases whatever is still held, so those releases are cut off: `keep` events only).
    fn keys_of(steps: impl IntoIterator<Item = Step>, keep: usize) -> Vec<KeyEvent> {
        inputs(Fake::new(steps), None, keep + 1)
            .into_iter()
            .filter_map(|input| match input {
                Input::Key(key) => Some(key),
                _ => None,
            })
            .collect()
    }

    /// The machine after `keys` in turn, at `at(i)` for the i-th, with a tick before each.
    fn ptt_after(keys: &[KeyEvent], at: impl Fn(usize) -> Duration) -> conch_voice_control::Ptt {
        use conch_voice_control::PttInput;
        let mut ptt = ready_ptt();
        for (i, key) in keys.iter().enumerate() {
            deliver(&mut ptt, at(i), PttInput::Tick);
            deliver(&mut ptt, at(i), PttInput::Key(*key));
        }
        ptt
    }

    /// The key events a watcher passes on for `steps` while the connection is still open: the
    /// fake signals when it reaches `Hang` and stays connected while the test drains the inputs,
    /// so that nothing the loss of the connection releases can be taken for one of them.
    fn connected_keys(steps: impl IntoIterator<Item = Step>) -> Vec<KeyEvent> {
        let (keep_open, open) = sync_mpsc::channel();
        let (reached, hang_reached) = sync_mpsc::channel();
        let first = Fake::new(steps.into_iter().chain([Step::Hang { reached, open }]));
        let (inputs, mut received) = mpsc::unbounded_channel();
        let connector = Connections(VecDeque::new());
        std::thread::spawn(move || run(connector, first, bindings(), quick(), inputs));
        hang_reached
            .recv_timeout(Duration::from_secs(10))
            .expect("the watcher reached Hang");

        let mut keys = Vec::new();
        while let Ok(input) = received.try_recv() {
            match input {
                Input::Key(key) => keys.push(key),
                Input::KeyDevice(DeviceState::Ready) => {}
                _ => panic!("only keys and ready while connected"),
            }
        }
        drop(received);
        drop(keep_open);
        keys
    }

    fn actions(keys: &[KeyEvent]) -> Vec<KeyAction> {
        keys.iter().map(|key| key.action).collect()
    }

    /// #2657 review: a stale hold on device A (its release dropped) is ended by the transmit
    /// ceiling; the next press, from A or from B, transmits again; and that press's release,
    /// passed on while the connection is still open, stops transmitting, whatever is still
    /// recorded of A.
    #[test]
    fn after_the_ceiling_the_next_press_talks_and_its_release_stops() {
        use conch_voice_control::PttInput;
        for again in [3, 9] {
            let keys = connected_keys([
                Step::Raw(Raw::KeyPress(105), 3),
                Step::Copy(Raw::KeyPress(105), MASTER, 3),
                // A's release was dropped. Later, a press, and its release.
                Step::Raw(Raw::KeyPress(105), again),
                Step::Copy(Raw::KeyPress(105), MASTER, again),
                Step::Raw(Raw::KeyRelease(105), again),
                Step::Copy(Raw::KeyRelease(105), MASTER, again),
            ]);
            assert_eq!(
                actions(&keys),
                [KeyAction::Press, KeyAction::Press, KeyAction::Release],
                "from device {again}, while connected"
            );
            let mut ptt = ready_ptt();
            deliver(&mut ptt, Duration::ZERO, PttInput::Key(keys[0]));
            assert!(ptt.status().transmitting);
            let later = Duration::from_secs(2);
            deliver(&mut ptt, later, PttInput::Tick);
            assert!(
                !ptt.status().transmitting,
                "the ceiling ends the stale hold"
            );
            deliver(&mut ptt, later, PttInput::Key(keys[1]));
            assert!(
                ptt.status().transmitting,
                "the next press talks, from device {again}"
            );
            deliver(&mut ptt, later, PttInput::Key(keys[2]));
            assert!(
                !ptt.status().transmitting,
                "its release stops, from device {again}"
            );
        }
    }

    /// #2657 review: two keyboards genuinely holding talk: releasing the one pressed first
    /// keeps talking; releasing the one pressed last stops. The other order stops at the
    /// first release (pressed last), the accepted cost of never being held open by a stale
    /// hold.
    #[test]
    fn two_genuine_holders_talk_until_the_last_pressed_lets_go() {
        let press = |source| Step::Raw(Raw::KeyPress(105), source);
        let release = |source| Step::Raw(Raw::KeyRelease(105), source);
        let first_released_first = keys_of([press(3), press(9), release(3), release(9)], 3);
        let ptt = ptt_after(&first_released_first[..2], |_| Duration::ZERO);
        assert!(ptt.status().transmitting);
        assert_eq!(
            first_released_first.len(),
            3,
            "A's release is not passed on"
        );
        let ptt = ptt_after(&first_released_first, |_| Duration::ZERO);
        assert!(!ptt.status().transmitting, "B's release stops");

        let last_released_first = keys_of([press(3), press(9), release(9), release(3)], 3);
        assert_eq!(
            last_released_first
                .iter()
                .map(|key| key.action)
                .collect::<Vec<_>>(),
            [KeyAction::Press, KeyAction::Press, KeyAction::Release]
        );
        let ptt = ptt_after(&last_released_first, |_| Duration::ZERO);
        assert!(
            !ptt.status().transmitting,
            "the last pressed one's release stops"
        );
    }

    /// #2657 review: a toggle held on device A, then on B too, is toggled once: not by B's
    /// press, nor by A's press again after A let go while B still holds. A device pressing
    /// again after its own release was missed does toggle again. For mute (Mouse 4) and
    /// deafen (F15), while the connection is open.
    #[test]
    fn a_toggle_held_elsewhere_is_not_toggled_back() {
        use conch_voice_control::ShutReason;
        // Mute: X button 8 (275). Deafen: F15, evdev 185, X keycode 193.
        let mute = (
            Raw::ButtonPress(8),
            Raw::ButtonRelease(8),
            Key::Mute,
            ShutReason::Muted,
        );
        let deafen = (
            Raw::KeyPress(193),
            Raw::KeyRelease(193),
            Key::Deafen,
            ShutReason::Deafened,
        );
        for (press, release, key, reason) in [mute, deafen] {
            let held = connected_keys([
                Step::Raw(press, 7),
                Step::Copy(press, MASTER, 7),
                // B presses and holds.
                Step::Raw(press, 8),
                Step::Copy(press, MASTER, 8),
                // A lets go, and presses again while B is still down.
                Step::Raw(release, 7),
                Step::Copy(release, MASTER, 7),
                Step::Raw(press, 7),
                Step::Copy(press, MASTER, 7),
            ]);
            assert_eq!(actions(&held), [KeyAction::Press], "{key}");
            assert!(held.iter().all(|event| event.key == key));
            let ptt = ptt_after(&held, |_| Duration::ZERO);
            assert!(ptt.status().blocked.contains(reason), "{key}: toggled once");

            // A's release missed; A presses again: a second toggle.
            let missed = connected_keys([
                Step::Raw(press, 7),
                Step::Copy(press, MASTER, 7),
                Step::Raw(press, 7),
                Step::Copy(press, MASTER, 7),
            ]);
            assert_eq!(
                actions(&missed),
                [KeyAction::Press, KeyAction::Press],
                "{key}"
            );
            let ptt = ptt_after(&missed, |_| Duration::ZERO);
            assert!(
                !ptt.status().blocked.contains(reason),
                "{key}: toggled twice"
            );

            // Both let go, in either order: the binding is free, and the next press toggles.
            let freed = connected_keys([
                Step::Raw(press, 7),
                Step::Raw(press, 8),
                Step::Raw(release, 7),
                Step::Raw(release, 8),
                Step::Raw(press, 8),
            ]);
            assert_eq!(
                actions(&freed),
                [KeyAction::Press, KeyAction::Release, KeyAction::Press],
                "{key}"
            );

            // A holds; B's release is missed and B presses again while A still holds: no
            // second toggle.
            let both = connected_keys([
                Step::Raw(press, 7),
                Step::Copy(press, MASTER, 7),
                Step::Raw(press, 8),
                Step::Copy(press, MASTER, 8),
                Step::Raw(press, 8),
                Step::Copy(press, MASTER, 8),
            ]);
            assert_eq!(actions(&both), [KeyAction::Press], "{key}");
            let ptt = ptt_after(&both, |_| Duration::ZERO);
            assert!(
                ptt.status().blocked.contains(reason),
                "{key}: toggled once while A holds"
            );
        }
    }

    /// #2657 review: talk pressed again by the same device after a missed release talks.
    #[test]
    fn a_same_device_re_press_after_the_ceiling_talks() {
        let keys = keys_of(
            [
                Step::Raw(Raw::KeyPress(105), 3),
                Step::Raw(Raw::KeyPress(105), 3),
            ],
            2,
        );
        assert_eq!(keys.len(), 2);
        let ptt = ptt_after(&keys, |i| {
            Duration::from_secs(2) * u32::try_from(i).unwrap()
        });
        assert!(ptt.status().transmitting);
    }

    /// An X event of a raw kind, from `device` on behalf of `source`.
    fn raw_key(press: bool, detail: u32, device: u16, source: u16, repeat: bool) -> Event {
        let event = xinput::RawKeyPressEvent {
            response_type: 35,
            extension: 0,
            sequence: 0,
            length: 0,
            event_type: if press { 13 } else { 14 },
            deviceid: device,
            time: 0,
            detail,
            sourceid: source,
            flags: if repeat {
                xinput::KeyEventFlags::KEY_REPEAT
            } else {
                xinput::KeyEventFlags::default()
            },
            valuator_mask: Vec::new(),
            axisvalues: Vec::new(),
            axisvalues_raw: Vec::new(),
        };
        if press {
            Event::XinputRawKeyPress(event)
        } else {
            Event::XinputRawKeyRelease(event)
        }
    }

    /// A hierarchy event with one entry per `(device, flags)`.
    fn hierarchy(entries: &[(u16, xinput::HierarchyMask)]) -> Event {
        Event::XinputHierarchy(xinput::HierarchyEvent {
            response_type: 35,
            extension: 0,
            sequence: 0,
            length: 0,
            event_type: 11,
            deviceid: 0,
            time: 0,
            flags: entries
                .iter()
                .fold(xinput::HierarchyMask::default(), |all, (_, flags)| {
                    all | *flags
                }),
            infos: entries
                .iter()
                .map(|&(deviceid, flags)| xinput::HierarchyInfo {
                    deviceid,
                    attachment: 0,
                    type_: xinput::DeviceType::SLAVE_KEYBOARD,
                    enabled: false,
                    flags,
                })
                .collect(),
        })
    }

    fn gone(event: &Event) -> Option<Vec<u16>> {
        match next_of(event) {
            Next::Gone(devices) => Some(devices),
            Next::Raw(_) | Next::Other => None,
        }
    }

    /// #2657 review: decoding, through `next_of`: the device and source of each copy, no
    /// auto-repeat, and only the hierarchy changes after which a device sends nothing more.
    #[test]
    fn x_events_decode_to_raw_copies_and_devices_gone() {
        let raw = |event: &Event| match next_of(event) {
            Next::Raw(raw) => Some((raw.raw, raw.device, raw.source)),
            Next::Gone(_) | Next::Other => None,
        };
        assert!(
            raw(&raw_key(true, 105, MASTER, 3, false)) == Some((Raw::KeyPress(105), MASTER, 3))
        );
        assert!(raw(&raw_key(false, 105, 3, 3, false)) == Some((Raw::KeyRelease(105), 3, 3)));
        assert!(
            raw(&raw_key(true, 105, 3, 3, true)).is_none(),
            "an auto-repeat is nothing"
        );

        use xinput::HierarchyMask as M;
        assert_eq!(gone(&hierarchy(&[(3, M::SLAVE_REMOVED)])), Some(vec![3]));
        assert_eq!(gone(&hierarchy(&[(3, M::DEVICE_DISABLED)])), Some(vec![3]));
        assert_eq!(gone(&hierarchy(&[(4, M::MASTER_REMOVED)])), Some(vec![4]));
        // A slave detached from its master (floating) still sends raw events: not gone.
        assert_eq!(gone(&hierarchy(&[(3, M::SLAVE_DETACHED)])), None);
        assert_eq!(
            gone(&hierarchy(&[(3, M::SLAVE_ADDED | M::DEVICE_ENABLED)])),
            None
        );
        // Per device: only the entries gone, in order.
        assert_eq!(
            gone(&hierarchy(&[
                (3, M::SLAVE_DETACHED),
                (9, M::DEVICE_DISABLED),
                (5, M::SLAVE_ATTACHED),
                (11, M::SLAVE_REMOVED | M::DEVICE_DISABLED),
            ])),
            Some(vec![9, 11])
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
        while connector.busy.load(Ordering::SeqCst) {
            assert!(Instant::now() < until, "the setup thread was left running");
            std::thread::sleep(Duration::from_millis(5));
        }
        // And nothing there at all is a refusal at once.
        let mut absent = connector_in(dir.path(), 8, Duration::from_secs(5));
        assert!(matches!(absent.connect(), Err(Problem::CannotOpen(_))));
    }

    /// #2657 review: the authority file is read on the setup's thread, under the deadline.
    /// A setup stuck there (a stalled mount) is given up on at the deadline, and no second
    /// one starts while it is stuck; once it ends, the next attempt runs.
    #[test]
    fn a_stuck_setup_is_given_up_on_and_no_second_starts_while_it_is() {
        let dir = tempfile::tempdir().unwrap();
        let _listener = std::os::unix::net::UnixListener::bind(dir.path().join("X6")).unwrap();
        let (unstall, stalled) = std::sync::mpsc::channel::<()>();
        let stalled = std::sync::Mutex::new(stalled);
        let mut connector = connector_in(dir.path(), 6, Duration::from_millis(100));
        connector.stall = Some(Arc::new(move || {
            let _ = stalled.lock().unwrap().recv();
        }));
        let started = Instant::now();
        assert!(matches!(
            connector.open(),
            Err(SetupError::Problem(Problem::CannotOpen(error))) if error.kind() == io::ErrorKind::TimedOut
        ));
        assert!(started.elapsed() < Duration::from_secs(2));
        // Still stuck: no second thread.
        assert!(matches!(connector.open(), Err(SetupError::Busy)));
        unstall.send(()).unwrap();
        let until = Instant::now() + Duration::from_secs(5);
        while connector.busy.load(Ordering::SeqCst) {
            assert!(Instant::now() < until, "the setup thread did not end");
            std::thread::sleep(Duration::from_millis(5));
        }
        // Free again: this attempt runs (and is stalled, then given up on, in turn).
        assert!(matches!(
            connector.open(),
            Err(SetupError::Problem(Problem::CannotOpen(error))) if error.kind() == io::ErrorKind::TimedOut
        ));
        unstall.send(()).unwrap();
    }

    /// #2657 review: only this user or root may be the X server: anyone else could have
    /// bound the socket's name to collect the cookie or send keys.
    #[test]
    fn only_this_user_or_root_may_be_the_server() {
        assert!(peer_allowed(1000, 1000));
        assert!(peer_allowed(0, 1000));
        assert!(peer_allowed(0, 0));
        assert!(!peer_allowed(1001, 1000));
        assert!(!peer_allowed(65534, 1000));
        assert!(
            !peer_allowed(1000, 0),
            "root's client trusts only root's server"
        );
        assert_eq!(
            SetupError::ForeignPeer.to_string(),
            "the X socket is not owned by this user or root"
        );
    }

    /// #2657 review: the cookie from the authority file is what the server is sent, in the
    /// connection's first request, to a server of this user (the listener here), which the
    /// peer check lets through.
    #[test]
    fn the_cookie_from_the_authority_file_is_sent_in_the_setup_request() {
        let dir = tempfile::tempdir().unwrap();
        let listener = std::os::unix::net::UnixListener::bind(dir.path().join("X5")).unwrap();
        let host = rustix::system::uname().nodename().to_bytes().to_vec();
        let file = dir.path().join("Xauthority");
        let fake_cookie = b"fake-cookie-0123";
        std::fs::write(
            &file,
            [
                entry(
                    FAMILY_LOCAL,
                    &host,
                    b"4",
                    b"MIT-MAGIC-COOKIE-1",
                    b"other-display-ck",
                ),
                entry(
                    FAMILY_LOCAL,
                    &host,
                    b"5",
                    b"MIT-MAGIC-COOKIE-1",
                    fake_cookie,
                ),
            ]
            .concat(),
        )
        .unwrap();
        let target = X11Target {
            display: ":5".into(),
            authority: Some(file),
        };
        let mut connector = XConnector::new(&target)
            .unwrap()
            .with_socket_dir(dir.path().to_owned(), Duration::from_secs(5));
        let (said, heard) = std::sync::mpsc::channel();
        std::thread::spawn(move || {
            // Bounded: a client that never comes fails the test, not hangs it.
            listener.set_nonblocking(true).unwrap();
            let until = Instant::now() + Duration::from_secs(5);
            let mut accepted = loop {
                match listener.accept() {
                    Ok((accepted, _)) => break accepted,
                    Err(_) if Instant::now() < until => {
                        std::thread::sleep(Duration::from_millis(5))
                    }
                    Err(error) => panic!("no client came: {error}"),
                }
            };
            accepted.set_nonblocking(false).unwrap();
            accepted
                .set_read_timeout(Some(Duration::from_secs(5)))
                .unwrap();
            // The setup request: byte order, pad, version (4), name and data lengths, pad.
            let mut head = [0u8; 12];
            io::Read::read_exact(&mut accepted, &mut head).unwrap();
            let native = |a: u8, b: u8| {
                if head[0] == b'l' {
                    u16::from_le_bytes([a, b])
                } else {
                    u16::from_be_bytes([a, b])
                }
            };
            let name_len = usize::from(native(head[6], head[7]));
            let data_len = usize::from(native(head[8], head[9]));
            let padded = |n: usize| n.div_ceil(4) * 4;
            let mut rest = vec![0u8; padded(name_len) + padded(data_len)];
            io::Read::read_exact(&mut accepted, &mut rest).unwrap();
            let name = rest[..name_len].to_vec();
            let data = rest[padded(name_len)..padded(name_len) + data_len].to_vec();
            let _ = said.send((name, data));
            // Dropping the connection ends the client's setup.
        });
        assert!(connector.open().is_err(), "the fake server answers nothing");
        let (name, data) = heard
            .recv_timeout(Duration::from_secs(10))
            .expect("the server read a setup request");
        assert_eq!(name, b"MIT-MAGIC-COOKIE-1");
        assert_eq!(data, fake_cookie);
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
