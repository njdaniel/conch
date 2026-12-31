//! `conch-voice config set` and `config unset`: save the microphone, the speakers, the talk
//! mode, or the key device and bindings in `voice.toml`, keeping the rest of the file as it
//! was written (`docs/design/conch-voice.md` §8). For the desktop app's one talk key per
//! computer (issue #2632), `config set-talk-binding` saves the key device and the talk key in
//! one replacement, as `config set-mute-binding` does the mute key, and `config adopt-keys`
//! writes the `[keys]` an earlier release kept in a profile's own `voice.toml` into the
//! computer's, once. `config get keys.talk` reads the talk key back (issue #2767).
//!
//! Input: the key, `audio.input`, `audio.output`, `audio.talk_mode`, `keys.device`,
//! `keys.talk`, `keys.mute` or `keys.deafen`; a device name, a talk mode, an event device
//! path or a key the command line has already checked (for `unset`, only the key, one of
//! the four `keys.*`); and the configuration directory, by the rule `join` uses. Output:
//! `voice.toml` with that one value changed or removed, or an error and the file as it was.
//! Nothing on standard output (`config get` alone writes there, the binding), and no key,
//! device path or file text in any error.
//! Owns: `voice.toml`, for as long as the save takes, and the temporary file beside it.
//! It writes nothing else: never `credentials.json`, and never the directory, which it
//! does not create.
//!
//! The file's `server` decides where the login token is sent, so the save asks of the file
//! what `cli::read_config` asks, and more:
//!
//! - A symbolic link, anything that is not a regular file, and (on Unix) a file that group
//!   or others can write are refused. Each is looked at before it is opened, so a FIFO
//!   cannot make the command wait, and the file opened is checked to be the one looked at:
//!   on Unix by device and inode, on Windows by opening it with
//!   `FILE_FLAG_OPEN_REPARSE_POINT` and refusing the opened handle if it is a reparse
//!   point. **On Windows the protection is the directory's, not the file's:** there are no
//!   mode bits and an ACL cannot be read from safe Rust, so an ordinary file in the
//!   configuration directory is trusted (`docs/design/windows-desktop.md` §2.7).
//! - The text is edited by `set_audio_value`, `set_keys_value` or `unset_keys_value`, which refuse a file the parser refuses and
//!   checks its own result: the same configuration but for the one field, and the same
//!   bytes but for the one value.
//! - The new text goes to a new file in the same directory, created exclusively, written
//!   and synced, with the old file's mode (0600 for a new file or a key save) on Unix; a rename puts it in
//!   `voice.toml`'s place, and the directory is synced where it can be. A reader sees the
//!   old file or the new one, never half of either. On Windows a rename that the system
//!   refuses (the file is read-only, or another handle is open on it without share-delete)
//!   is `Error::ConfigWrite`, naming the file, with the original as it was.
//! - Just before the rename, `voice.toml` is read again. If anything changed it (its text,
//!   and its mode and identity on Unix or its size and attributes on Windows), the new
//!   file is removed and the save refused: what the other writer wrote is kept.
//!
//! What remains: a change made between that last read and the rename is lost. Closing that
//! window would need a lock every writer takes, a person's editor included.

use std::fs::{self, File, OpenOptions};
use std::io::{self, Read, Write};
#[cfg(unix)]
use std::os::unix::fs::{MetadataExt, OpenOptionsExt, PermissionsExt};
#[cfg(windows)]
use std::os::windows::fs::MetadataExt;
use std::path::{Path, PathBuf};
use std::time::{SystemTime, UNIX_EPOCH};

use conch_voice_api::default_config_dir;
use conch_voice_control::{
    AudioKey, Config, KeyCode, KeysConfig, KeysKey, WindowsBinding, set_audio_value,
    set_keys_value, unset_keys_value,
};

use crate::cli::Environment;
use crate::error::Error;

/// The configuration file's name in the configuration directory.
pub const FILE_NAME: &str = "voice.toml";

/// The mode of a `voice.toml` this command creates: the person's own, as `conch login`
/// makes `credentials.json`. Unix only: on Windows the file takes the directory's ACL.
#[cfg(unix)]
pub const NEW_FILE_MODE: u32 = 0o600;

/// Bound config reads even if the file grows after opening.
const MAX_CONFIG_BYTES: u64 = 1024 * 1024;

/// `FILE_ATTRIBUTE_READONLY`: `winnt.h`, 0x1. Hand-defined, as in `conch-voice-api`.
#[cfg(windows)]
const FILE_ATTRIBUTE_READONLY: u32 = 0x1;

/// How many names are tried for the temporary file before giving up.
const TEMPORARY_NAMES: u32 = 16;

/// Sets `key` to `value` in `voice.toml` in the configuration directory `environment`
/// names, and changes nothing else. `value` must be one the command line accepts (a
/// device name fit for the file, or `default`; for the talk mode, `push_to_talk` or
/// `open`): `set_audio_value` refuses any other.
///
/// # Errors
///
/// [`Error::NoConfigDir`] when there is no configuration directory; what
/// [`default_config_dir`] says of `CONCH_CONFIG_DIR`; and what [`save`] says.
pub fn set(environment: &Environment, key: AudioKey, value: &str) -> Result<(), Error> {
    let dir = config_dir(environment)?;
    save(&dir, key, value, &mut || {})
}

/// Sets `key` under `[keys]` to `value`, as [`set`] does for `[audio]`.
///
/// # Errors
///
/// As [`set`].
pub fn set_keys(environment: &Environment, key: KeysKey, value: &str) -> Result<(), Error> {
    let dir = config_dir(environment)?;
    // On Windows a device path and an evdev key are refused, not written: they would look
    // as if they bound a key and never would (docs/design/windows-desktop.md section 4.5).
    if cfg!(windows) {
        key.require_windows(value, "voice.toml")?;
    }
    save_keys(&dir, key, value, &mut || {})
}

/// Removes `key` from `[keys]`; a key that is not there, or no file, is a success that
/// writes nothing.
///
/// # Errors
///
/// As [`set`].
pub fn unset_keys(environment: &Environment, key: KeysKey) -> Result<(), Error> {
    let dir = config_dir(environment)?;
    unset_keys_in(&dir, key, &mut || {})
}

/// Saves the Linux mute binding and its device in one replacement of voice.toml.
pub(crate) fn set_mute_binding(
    environment: &Environment,
    device: &str,
    value: &str,
) -> Result<(), Error> {
    save_with(
        &config_dir(environment)?,
        SaveMode::Private,
        &|old, name| {
            let keys = Config::parse(old, name)?.keys;
            // A mute save must not retarget an existing push-to-talk binding.
            if keys.talk.is_some() && keys.device.as_deref().is_some_and(|path| path != device) {
                return Err(conch_voice_control::Error::InvalidConfigValue {
                    file: name.to_owned(),
                    key: KeysKey::Device.dotted().to_owned(),
                    message: "choose the same input device as the existing push-to-talk binding"
                        .to_owned(),
                }
                .into());
            }
            let with_device = set_keys_value(old, name, KeysKey::Device, device)?;
            Ok(set_keys_value(&with_device, name, KeysKey::Mute, value)?)
        },
        &mut || {},
    )
}

/// Saves the Linux talk binding and its device in one replacement of `voice.toml` (issue
/// #2632), so that a helper starting meanwhile reads the binding from before the save or
/// the one after it, and never the new device with the old key. The talk key decides the
/// device: a mute or deafen key already bound stays as written and is read on the new one.
pub(crate) fn set_talk_binding(
    environment: &Environment,
    device: &str,
    value: &str,
) -> Result<(), Error> {
    let refused = |_| Error::TalkBindingNotSaved;
    save_with(
        &config_dir(environment).map_err(refused)?,
        SaveMode::Private,
        &|old, name| {
            let with_device = set_keys_value(old, name, KeysKey::Device, device)?;
            Ok(set_keys_value(&with_device, name, KeysKey::Talk, value)?)
        },
        &mut || {},
    )
    .map_err(refused)
}

/// `config adopt-keys`: the one-time move to one `[keys]` per computer (issue #2632). The
/// configuration directory is the computer's; `from` are the directories an earlier release
/// kept `[keys]` in, one for each profile, in the profiles' order.
///
/// A `voice.toml` already in the directory with anything in it keeps its contents, and nothing
/// in `from` is read: the keys were adopted, or set, before. If group or others can read the
/// file on Unix, adoption rewrites it with mode 0600. With no existing contents, the `[keys]`
/// of the first of `from` with a complete Talk binding are written to a new, private `voice.toml`.
/// Missing, incomplete and refused profile files are skipped. If no source qualifies,
/// nothing is written.
///
/// # Errors
///
/// [`Error::KeysNotAdopted`], in fixed words: a refused file's error could repeat a key.
pub(crate) fn adopt_keys(environment: &Environment, from: &[PathBuf]) -> Result<(), Error> {
    let dir = config_dir(environment).map_err(|_| Error::KeysNotAdopted)?;
    adopt_keys_in(&dir, from).map_err(|_| Error::KeysNotAdopted)
}

/// [`adopt_keys`] in `dir`, with the errors as they are.
fn adopt_keys_in(dir: &Path, from: &[PathBuf]) -> Result<(), Error> {
    save_with(
        dir,
        SaveMode::Adopt,
        &|old, _| {
            if !old.is_empty() {
                return Ok(old.to_owned());
            }
            for source in from {
                let Ok(Config { keys, .. }) = read_private_config(source) else {
                    continue;
                };
                // As `config set` on Windows: a key in Linux's form is not written.
                if keys.talk.is_none()
                    || if cfg!(windows) {
                        conch_voice_control::require_windows_keys(&keys, FILE_NAME).is_err()
                    } else {
                        keys.device.as_deref().is_none_or(str::is_empty)
                    }
                {
                    continue;
                }
                return adopted_keys_text(keys);
            }
            Ok(String::new())
        },
        &mut || {},
    )
}

fn adopted_keys_text(keys: KeysConfig) -> Result<String, Error> {
    use std::fmt::Write as _;

    let mut text = String::from("[keys]\n");
    for (key, value) in [
        ("device", keys.device),
        ("talk", keys.talk.map(canonical)),
        ("mute", keys.mute.map(canonical)),
        ("deafen", keys.deafen.map(canonical)),
    ] {
        if let Some(value) = value {
            // JSON strings use the TOML basic-string escapes. TOML also requires escaping DEL.
            // This preserves paths that the reader accepts but the interactive setter refuses.
            let quoted = serde_json::to_string(&value)
                .map_err(|_| Error::KeysNotAdopted)?
                .replace('\u{7f}', "\\u007F");
            writeln!(text, "{key} = {quoted}").map_err(|_| Error::KeysNotAdopted)?;
        }
    }
    Ok(text)
}

/// A binding as `config set` takes it, whatever spelling the file it was read from used:
/// the decimal code of an evdev key (`KEY_RIGHTCTRL` is `97`), or a Windows binding in its
/// grammar.
fn canonical(code: KeyCode) -> String {
    match code.windows_binding() {
        Some(WindowsBinding::Scan(scan)) if scan & 0xFF00 == 0xE000 => {
            format!("sc:0xE0,0x{:02X}", scan & 0x00FF)
        }
        Some(WindowsBinding::Scan(scan)) => format!("sc:0x{scan:02X}"),
        Some(WindowsBinding::Mouse(button)) => format!("mouse:{button}"),
        None => code.code().to_string(),
    }
}

/// `config get keys.talk` (issue #2767): the talk key in the configuration directory's
/// `voice.toml`, in the spelling `config set keys.talk` takes. For the desktop app, which
/// names the key and parses no binding itself.
///
/// The file is read as `managed --keys-dir` reads it for a session, with the same checks on
/// it and its directory, so a binding given here is the one a session would have. It is
/// opened for reading once: nothing is written or locked, and a save meanwhile goes ahead.
///
/// # Errors
///
/// [`Error::TalkBindingNotSet`] when there is no directory, no file or no talk key;
/// [`Error::TalkBindingRefused`], in fixed words, when a session would refuse the file.
pub(crate) fn talk_binding(environment: &Environment) -> Result<String, Error> {
    let dir = config_dir(environment).map_err(|error| match error {
        Error::NoConfigDir => Error::TalkBindingNotSet,
        _ => Error::TalkBindingRefused,
    })?;
    let keys = read_private_config(&dir)
        .map_err(|_| Error::TalkBindingRefused)?
        .keys;
    // As a session on Windows: a key in Linux's form is refused.
    if cfg!(windows) && conch_voice_control::require_windows_keys(&keys, FILE_NAME).is_err() {
        return Err(Error::TalkBindingRefused);
    }
    keys.talk.map(canonical).ok_or(Error::TalkBindingNotSet)
}

fn config_dir(environment: &Environment) -> Result<PathBuf, Error> {
    default_config_dir(
        environment.conch_config_dir.as_deref(),
        environment.xdg_config_home.as_deref(),
        environment.home.as_deref(),
        environment.appdata.as_deref(),
    )?
    .ok_or(Error::NoConfigDir)
}

/// Read the desktop's bindings or a legacy profile from a checked file handle.
/// A missing directory or file is equivalent to an empty configuration.
pub(crate) fn read_private_config(dir: &Path) -> Result<Config, Error> {
    // A trailing slash or `/.` must not make the OS follow a linked directory.
    let dir: PathBuf = dir.components().collect();
    let file = match open_private_config(&dir) {
        Ok(file) => file,
        Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(Config::default()),
        Err(_) => return Err(Error::PrivateConfig),
    };
    let text = read_bounded(file).map_err(|_| Error::PrivateConfig)?;
    Config::parse(&text, FILE_NAME).map_err(|_| Error::PrivateConfig)
}

#[cfg(unix)]
fn open_private_config(dir: &Path) -> io::Result<File> {
    use rustix::fs::{Mode, OFlags, open, openat};

    let directory = File::from(open(
        dir,
        OFlags::RDONLY | OFlags::DIRECTORY | OFlags::NOFOLLOW | OFlags::CLOEXEC,
        Mode::empty(),
    )?);
    let uid = rustix::process::geteuid().as_raw();
    let meta = directory.metadata()?;
    if meta.uid() != uid || meta.mode() & 0o022 != 0 {
        return Err(io::ErrorKind::PermissionDenied.into());
    }
    let file = File::from(openat(
        &directory,
        FILE_NAME,
        OFlags::RDONLY | OFlags::NOFOLLOW | OFlags::NONBLOCK | OFlags::CLOEXEC,
        Mode::empty(),
    )?);
    let meta = file.metadata()?;
    if !meta.is_file() || meta.uid() != uid || meta.mode() & 0o077 != 0 {
        return Err(io::ErrorKind::PermissionDenied.into());
    }
    Ok(file)
}

#[cfg(windows)]
fn open_private_config(dir: &Path) -> io::Result<File> {
    const FILE_ATTRIBUTE_REPARSE_POINT: u32 = 0x400;
    let meta = fs::symlink_metadata(dir)?;
    if !meta.is_dir() || meta.file_attributes() & FILE_ATTRIBUTE_REPARSE_POINT != 0 {
        return Err(io::ErrorKind::PermissionDenied.into());
    }
    match conch_voice_api::open_unfollowed(&dir.join(FILE_NAME))? {
        conch_voice_api::Unfollowed::File(file, _) => Ok(file),
        _ => Err(io::ErrorKind::PermissionDenied.into()),
    }
}

fn read_bounded(file: File) -> io::Result<String> {
    let mut text = String::new();
    let mut input = file.take(MAX_CONFIG_BYTES + 1);
    input.read_to_string(&mut text)?;
    if input.limit() == 0 {
        return Err(io::ErrorKind::InvalidData.into());
    }
    Ok(text)
}

/// Sets `key` to `value` in `voice.toml` in `dir`, as [`set`] does. `before_rename` is
/// called after the new file is written and before `voice.toml` is read again: tests
/// change the file there, as another writer would.
///
/// # Errors
///
/// - [`Error::NoConfigDir`] if `dir` is not a directory.
/// - [`Error::ConfigLink`], [`Error::ConfigNotRegular`] or [`Error::ConfigWritable`] for a
///   `voice.toml` that is a link, is not a regular file, or that others can write.
/// - [`Error::ConfigToFix`] for one the parser refuses; [`Error::Config`] for one whose
///   `[audio]` is in a form that is not edited.
/// - [`Error::ConfigChanged`] if something else changed it during the save.
/// - [`Error::ConfigRead`] and [`Error::ConfigWrite`] for what the operating system refused.
///
/// In every case `voice.toml` is as it was, and no temporary file is left.
pub(crate) fn save(
    dir: &Path,
    key: AudioKey,
    value: &str,
    before_rename: &mut dyn FnMut(),
) -> Result<(), Error> {
    save_with(
        dir,
        SaveMode::Preserve,
        &|old, name| set_audio_value(old, name, key, value).map_err(Error::from),
        before_rename,
    )
}

/// [`save`] for a `[keys]` value.
pub(crate) fn save_keys(
    dir: &Path,
    key: KeysKey,
    value: &str,
    before_rename: &mut dyn FnMut(),
) -> Result<(), Error> {
    save_with(
        dir,
        SaveMode::Preserve,
        &|old, name| set_keys_value(old, name, key, value).map_err(Error::from),
        before_rename,
    )
}

/// [`save`] for the removal of a `[keys]` value.
pub(crate) fn unset_keys_in(
    dir: &Path,
    key: KeysKey,
    before_rename: &mut dyn FnMut(),
) -> Result<(), Error> {
    save_with(
        dir,
        SaveMode::Preserve,
        &|old, name| unset_keys_value(old, name, key).map_err(Error::from),
        before_rename,
    )
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum SaveMode {
    Preserve,
    Private,
    Adopt,
}

/// The save every command shares: `edit` turns the file's text (and the name to call it in
/// errors) into the new text.
fn save_with(
    dir: &Path,
    save_mode: SaveMode,
    edit: &dyn Fn(&str, &str) -> Result<String, Error>,
    before_rename: &mut dyn FnMut(),
) -> Result<(), Error> {
    let private = save_mode != SaveMode::Preserve;
    let meta = if private {
        fs::symlink_metadata(dir)
    } else {
        fs::metadata(dir)
    };
    match meta {
        Ok(meta) if meta.is_dir() => {}
        Ok(_) => return Err(Error::NoConfigDir),
        Err(error) if error.kind() == io::ErrorKind::NotFound => return Err(Error::NoConfigDir),
        Err(source) => {
            return Err(Error::ConfigRead {
                path: dir.to_owned(),
                source,
            });
        }
    }
    let path = dir.join(FILE_NAME);
    let before = Snapshot::take(&path, private)?;
    let old = before.as_ref().map_or("", |before| before.text.as_str());
    // Named as `read_config` names it, so an error reads the same from either.
    let name = format!("{path:?}");
    Config::parse(old, &name).map_err(Error::ConfigToFix)?;
    let new = edit(old, &name)?;
    let unchanged = new == old;
    #[cfg(unix)]
    let unchanged = unchanged
        && !(save_mode == SaveMode::Adopt
            && !old.is_empty()
            && before
                .as_ref()
                .is_some_and(|before| before.mode & 0o044 != 0));
    // Nothing to change: the file is not touched, and a missing one is not created.
    if unchanged {
        return Ok(());
    }

    let write = |source| Error::ConfigWrite {
        path: path.clone(),
        source,
    };
    // Never more open than the file it replaces: its mode without group or other write,
    // which the snapshot has already refused, taken off again all the same.
    #[cfg(unix)]
    let mode = if private {
        NEW_FILE_MODE
    } else {
        before
            .as_ref()
            .map_or(NEW_FILE_MODE, |before| before.mode & !0o022)
    };
    // A read-only file is refused here, before anything is written: whether a rename may
    // replace one is the system's rule, and the answer is the same everywhere.
    #[cfg(windows)]
    if before
        .as_ref()
        .is_some_and(|before| before.attributes & FILE_ATTRIBUTE_READONLY != 0)
    {
        return Err(write(io::Error::new(
            io::ErrorKind::PermissionDenied,
            "the file is read-only",
        )));
    }
    let mut temporary = Temporary::create(dir).map_err(write)?;
    temporary.file.write_all(new.as_bytes()).map_err(write)?;
    #[cfg(unix)]
    temporary
        .file
        .set_permissions(fs::Permissions::from_mode(mode))
        .map_err(write)?;
    temporary.file.sync_all().map_err(write)?;

    before_rename();
    if Snapshot::take(&path, private)? != before {
        return Err(Error::ConfigChanged { path });
    }
    fs::rename(&temporary.path, &path).map_err(write)?;
    temporary.renamed = true;
    // The rename is in the directory: synced, it is on the disk. The file is saved either
    // way, so a directory that cannot be synced is not reported as a failed save.
    let _ = File::open(dir).and_then(|dir| dir.sync_all());
    Ok(())
}

/// `voice.toml` as it was found: its text, and what would show that it was replaced or
/// changed.
#[derive(Debug, PartialEq, Eq)]
struct Snapshot {
    text: String,
    #[cfg(unix)]
    mode: u32,
    #[cfg(unix)]
    device: u64,
    #[cfg(unix)]
    inode: u64,
    /// Windows: the size and attributes, which with the text show a change. Metadata alone
    /// is not enough: a same-length edit through a handle still open need not change the
    /// modification time until that handle closes.
    #[cfg(windows)]
    size: u64,
    #[cfg(windows)]
    attributes: u32,
}

impl Snapshot {
    /// Reads the file at `path`, or `None` if there is none. Refuses what `save` documents,
    /// looking before it opens.
    fn take(path: &Path, _private: bool) -> Result<Option<Self>, Error> {
        let read = |source| Error::ConfigRead {
            path: path.to_owned(),
            source,
        };
        let meta = match fs::symlink_metadata(path) {
            Ok(meta) => meta,
            Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(None),
            Err(source) => return Err(read(source)),
        };
        if meta.file_type().is_symlink() {
            return Err(Error::ConfigLink {
                path: path.to_owned(),
            });
        }
        if !meta.is_file() {
            return Err(Error::ConfigNotRegular {
                path: path.to_owned(),
            });
        }
        #[cfg(unix)]
        {
            use rustix::fs::{Mode, OFlags, open};

            let mode = meta.mode() & 0o777;
            if mode & 0o022 != 0 {
                return Err(Error::ConfigWritable {
                    path: path.to_owned(),
                    mode,
                });
            }
            // Opened without waiting: a FIFO put in the file's place since it was looked at
            // would otherwise block the open until something writes to it. The check below
            // then refuses it as a change.
            let file = File::from(
                open(
                    path,
                    OFlags::RDONLY | OFlags::NONBLOCK | OFlags::NOFOLLOW | OFlags::CLOEXEC,
                    Mode::empty(),
                )
                .map_err(|error| read(error.into()))?,
            );
            // What was opened must be what was looked at: a link or another file put in its
            // place between the two is a change.
            let opened = file.metadata().map_err(read)?;
            if (opened.dev(), opened.ino()) != (meta.dev(), meta.ino()) {
                return Err(Error::ConfigChanged {
                    path: path.to_owned(),
                });
            }
            if _private && opened.uid() != rustix::process::geteuid().as_raw() {
                return Err(Error::PrivateConfig);
            }
            let text = read_bounded(file).map_err(read)?;
            Ok(Some(Self {
                text,
                mode,
                device: meta.dev(),
                inode: meta.ino(),
            }))
        }
        #[cfg(windows)]
        {
            // Opened as itself, never through a link, and the opened handle is what is
            // checked: a link or another kind of thing put in the file's place since it was
            // looked at is a change. Named pipes cannot be planted in a user directory, so
            // there is no FIFO to wait on and no `O_NONBLOCK` to port.
            // The size and attributes are the opened handle's own, not the look's.
            let (file, opened) = match conch_voice_api::open_unfollowed(path).map_err(read)? {
                conch_voice_api::Unfollowed::File(file, opened) => (file, opened),
                // A link put in the file's place since it was looked at: refused as the
                // look refuses one.
                conch_voice_api::Unfollowed::Link => {
                    return Err(Error::ConfigLink {
                        path: path.to_owned(),
                    });
                }
                conch_voice_api::Unfollowed::NotRegular => {
                    return Err(Error::ConfigNotRegular {
                        path: path.to_owned(),
                    });
                }
            };
            let text = read_bounded(file).map_err(read)?;
            Ok(Some(Self {
                text,
                size: opened.file_size(),
                attributes: opened.file_attributes(),
            }))
        }
    }
}

/// The new file, beside `voice.toml` until it is renamed to it, and removed if it is not.
struct Temporary {
    path: PathBuf,
    file: File,
    renamed: bool,
}

impl Temporary {
    /// Creates a file no one else has made, in `dir`. On Unix it is readable and writable
    /// by its owner only until its mode is set. On Windows there is no mode: the file
    /// inherits the directory's ACL, which is the protection that is trusted there.
    fn create(dir: &Path) -> io::Result<Self> {
        let process = std::process::id();
        let nanos = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .map_or(0, |since| since.subsec_nanos());
        for attempt in 0..TEMPORARY_NAMES {
            let path = dir.join(format!(".{FILE_NAME}.{process}-{nanos}-{attempt}.tmp"));
            // O_CREAT | O_EXCL (CREATE_NEW on Windows): never a file or a link that is already
            // there.
            let mut options = OpenOptions::new();
            options.write(true).create_new(true);
            #[cfg(unix)]
            options.mode(NEW_FILE_MODE);
            match options.open(&path) {
                Ok(file) => {
                    return Ok(Self {
                        path,
                        file,
                        renamed: false,
                    });
                }
                Err(error) if error.kind() == io::ErrorKind::AlreadyExists => {}
                Err(error) => return Err(error),
            }
        }
        Err(io::Error::new(
            io::ErrorKind::AlreadyExists,
            "no free name for a temporary file",
        ))
    }
}

impl Drop for Temporary {
    fn drop(&mut self) {
        if !self.renamed {
            // Nothing more can be done about a file that cannot be removed; the error that
            // brought us here is the one to report.
            let _ = fs::remove_file(&self.path);
        }
    }
}

#[cfg(all(test, unix))]
mod tests {
    use std::ffi::OsString;
    use std::fs::Permissions;
    use std::sync::mpsc;
    use std::time::Duration;

    use conch_voice_control::TalkMode;

    use super::*;
    use crate::cli::read_config;

    const FAKE_LOGIN: &str = "conch_FAKE_login_token_do_not_print";
    const CREDENTIALS: &str =
        "{\"http://127.0.0.1:8080\":{\"token\":\"conch_FAKE_login_token_do_not_print\"}}";
    const KEPT: &str = "# mine\nserver = \"http://127.0.0.1:8080\" # here\n\n[keys]\ntalk = \"KEY_F13\"\n\n[audio]\n# the headset\ninput = \"alsa_input.old\" # by hand\nrelease_tail_ms = 150\n";

    fn write(path: &Path, text: &str, mode: u32) {
        fs::write(path, text).unwrap();
        fs::set_permissions(path, Permissions::from_mode(mode)).unwrap();
    }

    fn mode(path: &Path) -> u32 {
        fs::symlink_metadata(path).unwrap().mode() & 0o777
    }

    /// The names in `dir`, sorted: a temporary file left behind would be among them.
    fn names(dir: &Path) -> Vec<OsString> {
        let mut names: Vec<_> = fs::read_dir(dir)
            .unwrap()
            .map(|entry| entry.unwrap().file_name())
            .collect();
        names.sort();
        names
    }

    fn environment(dir: &Path) -> Environment {
        Environment {
            conch_config_dir: Some(dir.as_os_str().to_owned()),
            ..Environment::default()
        }
    }

    fn save_now(dir: &Path, key: AudioKey, value: &str) -> Result<(), Error> {
        save(dir, key, value, &mut || {})
    }

    #[test]
    fn mute_binding_save_preserves_the_existing_talk_device_and_key() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join(FILE_NAME);
        let environment = Environment {
            conch_config_dir: Some(dir.path().as_os_str().to_owned()),
            ..Environment::default()
        };
        let device = "/dev/input/by-id/old-event-kbd";
        let original = format!("[keys]\ndevice = \"{device}\" # keep\ntalk = 97\n");
        write(&path, &original, 0o600);
        for (try_device, key) in [("/dev/input/by-id/new-event-kbd", "30"), (device, "97")] {
            assert!(set_mute_binding(&environment, try_device, key).is_err());
            assert_eq!(fs::read_to_string(&path).unwrap(), original);
        }
        set_mute_binding(&environment, device, "30").unwrap();
        let config = crate::cli::read_config(&path).unwrap();
        assert_eq!(config.keys.device.as_deref(), Some(device));
        assert!(config.keys.talk.is_some());
        assert!(config.keys.mute.is_some());
        assert!(fs::read_to_string(path).unwrap().contains(" # keep"));
    }

    #[test]
    fn invalid_mute_binding_does_not_save_the_device() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join(FILE_NAME);
        let environment = Environment {
            conch_config_dir: Some(dir.path().as_os_str().to_owned()),
            ..Environment::default()
        };
        let original = "[keys]\ndeafen = 30\n";
        write(&path, original, 0o600);
        assert!(set_mute_binding(&environment, "/dev/input/by-id/new-event-kbd", "30").is_err());
        assert_eq!(fs::read_to_string(path).unwrap(), original);
    }

    /// #2632: the talk key and its device are one replacement of the file, so nothing that
    /// reads it meanwhile sees the new device with the old key, and a refused key leaves
    /// the device as it was.
    #[test]
    fn talk_binding_save_writes_the_device_and_the_key_together_or_neither() {
        const NEW: &str = "/dev/input/by-id/usb-FAKE_Keyboard-event-kbd";
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join(FILE_NAME);
        let environment = Environment {
            conch_config_dir: Some(dir.path().as_os_str().to_owned()),
            ..Environment::default()
        };
        // No file: created private, with the table alone.
        set_talk_binding(&environment, NEW, "97").unwrap();
        assert_eq!(mode(&path), NEW_FILE_MODE);
        assert_eq!(names(dir.path()), [FILE_NAME]);
        let keys = read_config(&path).unwrap().keys;
        assert_eq!(keys.device.as_deref(), Some(NEW));
        assert_eq!(keys.talk.map(KeyCode::code), Some(97));
        assert_eq!((keys.mute, keys.deafen), (None, None));

        // A file with keys: the device and the talk key change, the rest stays as written.
        let original = "[keys]\ndevice = \"/dev/input/by-id/old-event-kbd\" # keep\ntalk = \"KEY_F13\"\nmute = 30\n";
        write(&path, original, 0o600);
        // The mute key's own code, and a file in a form that is not edited: refused whole.
        assert!(set_talk_binding(&environment, NEW, "30").is_err());
        assert_eq!(fs::read_to_string(&path).unwrap(), original);
        let inline = "keys = { device = \"/dev/input/by-id/old-event-kbd\", talk = \"KEY_F13\" }\n";
        write(&path, inline, 0o600);
        assert!(set_talk_binding(&environment, NEW, "97").is_err());
        assert_eq!(fs::read_to_string(&path).unwrap(), inline);

        write(&path, original, 0o644);
        set_talk_binding(&environment, NEW, "97").unwrap();
        assert_eq!(mode(&path), NEW_FILE_MODE);
        let keys = read_config(&path).unwrap().keys;
        assert_eq!(keys.device.as_deref(), Some(NEW));
        assert_eq!(keys.talk.map(KeyCode::code), Some(97));
        assert_eq!(keys.mute.map(KeyCode::code), Some(30));
        assert!(fs::read_to_string(&path).unwrap().contains(" # keep"));
        assert_eq!(names(dir.path()), [FILE_NAME]);
    }

    /// The profiles of the adoption tests: directories `a`, `b`, ... under one root, each
    /// with the `voice.toml` given (`None` for no file).
    fn profiles(root: &Path, files: &[Option<&str>]) -> Vec<PathBuf> {
        files
            .iter()
            .zip('a'..)
            .map(|(text, name)| {
                let dir = root.join(name.to_string());
                fs::create_dir(&dir).unwrap();
                fs::set_permissions(&dir, Permissions::from_mode(0o700)).unwrap();
                if let Some(text) = text {
                    write(&dir.join(FILE_NAME), text, 0o600);
                }
                dir
            })
            .collect()
    }

    fn computer(dir: &Path) -> Environment {
        Environment {
            conch_config_dir: Some(dir.as_os_str().to_owned()),
            ..Environment::default()
        }
    }

    /// #2632: the first profile with keys gives the computer its own, read as this program
    /// reads them (a name, an inline table, a device path with a space in it) and written
    /// as `config set` writes them; nothing else of that profile's file comes with them.
    #[test]
    fn adopt_keys_writes_the_first_profiles_keys_as_the_computers() {
        let root = tempfile::tempdir().unwrap();
        let dir = tempfile::tempdir().unwrap();
        let from = profiles(
            root.path(),
            &[
                None,
                Some("server = \"http://127.0.0.1:9\"\n\n[audio]\ninput = \"x\"\n"),
                Some(
                    "server = \"http://127.0.0.1:9\"\nkeys = { device = \"/dev/input/by-id/FAKE Keyboard-event-kbd\", talk = \"KEY_RIGHTCTRL\", mute = 276 }\n\n[audio]\ninput = \"x\"\n",
                ),
                Some(KEYS_FILE),
            ],
        );
        adopt_keys(&computer(dir.path()), &from).unwrap();
        let path = dir.path().join(FILE_NAME);
        assert_eq!(
            fs::read_to_string(&path).unwrap(),
            "[keys]\ndevice = \"/dev/input/by-id/FAKE Keyboard-event-kbd\"\ntalk = \"97\"\nmute = \"276\"\n"
        );
        assert_eq!(
            read_config(&path).unwrap().keys,
            read_config(&from[2].join(FILE_NAME)).unwrap().keys
        );
        assert_eq!(mode(&path), NEW_FILE_MODE);
        assert_eq!(names(dir.path()), [FILE_NAME]);
        // The profiles are as they were.
        assert_eq!(names(&from[0]), [] as [&str; 0]);
        assert_eq!(
            fs::read_to_string(from[3].join(FILE_NAME)).unwrap(),
            KEYS_FILE
        );
    }

    /// Once the computer has a `voice.toml`, adopted or saved by the setup, nothing is
    /// adopted again and no profile is read: not another profile's keys, and not an error
    /// for a profile whose file is refused.
    #[test]
    fn adopt_keys_leaves_a_computer_that_has_a_voice_toml_as_it_is() {
        let root = tempfile::tempdir().unwrap();
        let from = profiles(root.path(), &[Some("this is [not toml"), Some(KEYS_FILE)]);
        for existing in ["[keys]\ntalk = \"58\"\n", "[keys]\n", "# nothing yet\n"] {
            let dir = tempfile::tempdir().unwrap();
            let path = dir.path().join(FILE_NAME);
            write(&path, existing, 0o600);
            adopt_keys(&computer(dir.path()), &from).unwrap();
            assert_eq!(fs::read_to_string(&path).unwrap(), existing);
            assert_eq!(names(dir.path()), [FILE_NAME]);
        }
    }

    #[test]
    fn adopt_keys_makes_existing_group_or_other_readable_keys_private() {
        let root = tempfile::tempdir().unwrap();
        let from = profiles(root.path(), &[Some(KEYS_FILE)]);
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join(FILE_NAME);
        for readable in [0o640, 0o644] {
            write(&path, KEPT, readable);
            adopt_keys(&computer(dir.path()), &from).unwrap();
            assert_eq!(fs::read_to_string(&path).unwrap(), KEPT);
            assert_eq!(mode(&path), NEW_FILE_MODE);
            assert_eq!(names(dir.path()), [FILE_NAME]);
        }

        write(&path, KEPT, 0o664);
        assert!(matches!(
            adopt_keys(&computer(dir.path()), &from),
            Err(Error::KeysNotAdopted)
        ));
        assert_eq!(fs::read_to_string(&path).unwrap(), KEPT);
        assert_eq!(mode(&path), 0o664);
    }

    /// With no keys in any profile, and with no profile at all, nothing is written: there
    /// is no file to say "none", so a later run looks again.
    #[test]
    fn adopt_keys_writes_nothing_when_no_profile_has_keys() {
        let root = tempfile::tempdir().unwrap();
        let dir = tempfile::tempdir().unwrap();
        let from = profiles(
            root.path(),
            &[None, Some(""), Some("[audio]\ninput = \"x\"\n")],
        );
        adopt_keys(&computer(dir.path()), &from).unwrap();
        adopt_keys(&computer(dir.path()), &[]).unwrap();
        // A directory that is not there has no `voice.toml` either.
        adopt_keys(&computer(dir.path()), &[root.path().join("gone")]).unwrap();
        assert_eq!(names(dir.path()), [] as [&str; 0]);
    }

    #[test]
    fn adopt_keys_skips_incomplete_and_refused_profiles() {
        let root = tempfile::tempdir().unwrap();
        let from = profiles(
            root.path(),
            &[
                Some("[keys]\ndevice = \"/dev/input/event1\"\n"),
                Some("[keys]\ndevice = \"/dev/input/event2\"\nmute = 30\n"),
                Some("[keys]\ntalk = 97\n"),
                Some("[keys]\ntalk = \"KEY_FAKE_SECRET\"\n"),
                Some(KEYS_FILE),
            ],
        );
        // Each candidate is checked independently against the later complete binding.
        for candidate in &from[..4] {
            let dir = tempfile::tempdir().unwrap();
            adopt_keys(&computer(dir.path()), &[candidate.clone(), from[4].clone()]).unwrap();
            assert_eq!(
                read_config(&dir.path().join(FILE_NAME)).unwrap().keys,
                read_config(&from[4].join(FILE_NAME)).unwrap().keys
            );
        }
        let dir = tempfile::tempdir().unwrap();
        adopt_keys(&computer(dir.path()), &from[..4]).unwrap();
        assert!(!dir.path().join(FILE_NAME).exists());
    }

    #[test]
    fn adoption_preserves_helper_readable_paths_and_replaces_an_empty_file_privately() {
        let root = tempfile::tempdir().unwrap();
        let dir = tempfile::tempdir().unwrap();
        let legacy = r#"[keys]
device = '/dev/input/by-id/FAKE\x" Keyboard'
talk = 97
"#;
        let from = profiles(root.path(), &[Some(legacy), Some(KEYS_FILE)]);
        let path = dir.path().join(FILE_NAME);
        write(&path, "", 0o644);
        adopt_keys(&computer(dir.path()), &from).unwrap();
        assert_eq!(mode(&path), NEW_FILE_MODE);
        assert_eq!(
            read_config(&path).unwrap().keys,
            Config::parse(legacy, FILE_NAME).unwrap().keys
        );
    }

    /// #2767: every spelling the file may have comes back as `config set keys.talk` takes it.
    #[test]
    fn talk_binding_gives_the_code_whatever_its_spelling_and_leaves_the_file_alone() {
        for (written, printed) in [
            ("\"KEY_RIGHTCTRL\"", "97"),
            ("\"97\"", "97"),
            ("97", "97"),
            ("275", "275"),
            ("767", "767"),
        ] {
            let dir = tempfile::tempdir().unwrap();
            // Whatever the umask: a directory others can write is refused.
            fs::set_permissions(dir.path(), Permissions::from_mode(0o700)).unwrap();
            let path = dir.path().join(FILE_NAME);
            let text = format!(
                "[keys]\ndevice = \"/dev/input/by-id/FAKE-event-kbd\"\ntalk = {written}\nmute = 30\n"
            );
            write(&path, &text, 0o600);
            let environment = environment(dir.path());
            assert_eq!(talk_binding(&environment).unwrap(), printed, "{written}");
            assert_eq!(fs::read_to_string(&path).unwrap(), text);
            assert_eq!(names(dir.path()), [FILE_NAME]);
            // What it prints is what `config set` takes.
            set_keys(&environment, KeysKey::Talk, printed).unwrap();
            assert_eq!(talk_binding(&environment).unwrap(), printed);
        }
    }

    #[test]
    fn talk_binding_tells_no_key_from_a_file_a_session_would_refuse() {
        use std::os::unix::fs::symlink;

        type Make = fn(&Path);
        let not_set: [(&str, Make); 4] = [
            ("no file", |_| {}),
            ("an empty file", |path| write(path, "", 0o600)),
            ("another key only", |path| {
                write(path, "[keys]\nmute = 30\n", 0o600);
            }),
            ("no directory", |path| {
                fs::remove_dir(path.parent().unwrap()).unwrap();
            }),
        ];
        let refused: [(&str, Make); 11] = [
            ("not TOML", |path| write(path, "[keys\ntalk = 97\n", 0o600)),
            ("an unknown key name", |path| {
                write(path, "[keys]\ntalk = \"KEY_FAKE\"\n", 0o600);
            }),
            ("a code past the last", |path| {
                write(path, "[keys]\ntalk = 768\n", 0o600);
            }),
            ("Windows's form", |path| {
                write(path, "[keys]\ntalk = \"mouse:5\"\n", 0o600);
            }),
            ("one key bound twice", |path| {
                write(path, "[keys]\ntalk = 97\nmute = 97\n", 0o600);
            }),
            ("readable by the group", |path| {
                write(path, "[keys]\ntalk = 97\n", 0o640);
            }),
            ("writable by others", |path| {
                write(path, "[keys]\ntalk = 97\n", 0o602);
            }),
            ("a link", |path| {
                let real = path.with_file_name("real.toml");
                write(&real, "[keys]\ntalk = 97\n", 0o600);
                symlink(real, path).unwrap();
            }),
            ("a directory", |path| fs::create_dir(path).unwrap()),
            ("too large", |path| {
                let padding = "#".repeat(usize::try_from(MAX_CONFIG_BYTES).unwrap());
                write(path, &format!("[keys]\ntalk = 97\n{padding}"), 0o600);
            }),
            ("in a directory others can write", |path| {
                write(path, "[keys]\ntalk = 97\n", 0o600);
                fs::set_permissions(path.parent().unwrap(), Permissions::from_mode(0o777)).unwrap();
            }),
        ];
        let read = |make: Make| {
            let root = tempfile::tempdir().unwrap();
            let dir = root.path().join("keys");
            fs::create_dir(&dir).unwrap();
            fs::set_permissions(&dir, Permissions::from_mode(0o700)).unwrap();
            make(&dir.join(FILE_NAME));
            talk_binding(&environment(&dir)).unwrap_err()
        };
        for (what, make) in not_set {
            let error = read(make);
            assert!(
                matches!(error, Error::TalkBindingNotSet),
                "{what}: {error:?}"
            );
            assert_eq!(error.exit_code(), crate::error::EXIT_NOT_SET, "{what}");
        }
        for (what, make) in refused {
            let error = read(make);
            assert!(
                matches!(error, Error::TalkBindingRefused),
                "{what}: {error:?}"
            );
            assert_eq!(error.exit_code(), 1, "{what}");
        }
        assert!(matches!(
            talk_binding(&Environment::default()),
            Err(Error::TalkBindingNotSet)
        ));
        assert!(matches!(
            talk_binding(&environment(Path::new("relative"))),
            Err(Error::TalkBindingRefused)
        ));
    }

    /// The owner check needs a file of another user, which only root can make: `/` holds one
    /// in every container and on every machine, and is not this user's directory.
    #[test]
    fn talk_binding_refuses_a_directory_of_another_user() {
        if rustix::process::geteuid().is_root() {
            return;
        }
        assert!(matches!(
            talk_binding(&environment(Path::new("/"))),
            Err(Error::TalkBindingRefused)
        ));
    }

    #[test]
    fn private_reads_refuse_public_files_links_and_oversized_files() {
        use std::os::unix::fs::symlink;

        let root = tempfile::tempdir().unwrap();
        let from = profiles(
            root.path(),
            &[Some(KEYS_FILE), Some(KEYS_FILE), Some(KEYS_FILE)],
        );
        fs::set_permissions(from[0].join(FILE_NAME), Permissions::from_mode(0o644)).unwrap();
        let linked = root.path().join("linked-profile");
        symlink(&from[2], &linked).unwrap();
        let file_link = root.path().join("linked-file");
        fs::create_dir(&file_link).unwrap();
        fs::set_permissions(&file_link, Permissions::from_mode(0o700)).unwrap();
        symlink(from[2].join(FILE_NAME), file_link.join(FILE_NAME)).unwrap();
        let large = from[1].join(FILE_NAME);
        OpenOptions::new()
            .write(true)
            .open(large)
            .unwrap()
            .set_len(MAX_CONFIG_BYTES + 1)
            .unwrap();

        let computer_dir = tempfile::tempdir().unwrap();
        let refused = [
            from[0].clone(),
            from[1].clone(),
            linked.join("."),
            linked,
            file_link,
        ];
        for dir in &refused {
            assert!(matches!(
                read_private_config(dir),
                Err(Error::PrivateConfig)
            ));
        }
        adopt_keys(&computer(computer_dir.path()), &refused).unwrap();
        assert!(!computer_dir.path().join(FILE_NAME).exists());

        // The computer's own directory missing: nothing to write to.
        assert!(matches!(
            adopt_keys(&computer(&root.path().join("gone")), &from),
            Err(Error::KeysNotAdopted)
        ));
    }

    #[test]
    fn canonical_gives_a_code_or_the_windows_grammar() {
        let code = |s: &str| s.parse::<KeyCode>().unwrap();
        assert_eq!(canonical(code("KEY_RIGHTCTRL")), "97");
        assert_eq!(canonical(code("275")), "275");
        for (written, canon) in [
            ("sc:0x29", "sc:0x29"),
            ("sc:0xe0,0x1d", "sc:0xE0,0x1D"),
            ("mouse:4", "mouse:4"),
        ] {
            assert_eq!(
                canonical(conch_voice_control::parse_windows_binding(written).unwrap()),
                canon
            );
        }
    }

    #[test]
    fn the_mode_is_kept_and_only_the_value_changes() {
        for kept in [0o600, 0o644, 0o640, 0o400] {
            let dir = tempfile::tempdir().unwrap();
            let path = dir.path().join(FILE_NAME);
            write(&path, KEPT, kept);
            save_now(dir.path(), AudioKey::Input, "alsa_input.new").unwrap();
            assert_eq!(
                fs::read_to_string(&path).unwrap(),
                KEPT.replace("alsa_input.old", "alsa_input.new"),
                "{kept:o}"
            );
            assert_eq!(mode(&path), kept, "{kept:o}");
            assert_eq!(names(dir.path()), [FILE_NAME], "{kept:o}");
        }
    }

    #[test]
    fn a_missing_file_is_created_0600_with_only_the_table_and_the_key() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join(FILE_NAME);
        save_now(dir.path(), AudioKey::Output, "default").unwrap();
        assert_eq!(
            fs::read_to_string(&path).unwrap(),
            "[audio]\noutput = \"default\"\n"
        );
        assert_eq!(mode(&path), NEW_FILE_MODE);
        assert!(fs::symlink_metadata(&path).unwrap().is_file());
    }

    #[test]
    fn what_was_saved_is_what_join_and_managed_read() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join(FILE_NAME);
        write(&path, KEPT, 0o600);
        save_now(dir.path(), AudioKey::Input, "alsa_input.new").unwrap();
        save_now(dir.path(), AudioKey::Output, "alsa_output.new").unwrap();
        let config = crate::cli::read_config(&path).unwrap();
        assert_eq!(config.audio.input.as_deref(), Some("alsa_input.new"));
        assert_eq!(config.audio.output.as_deref(), Some("alsa_output.new"));
        assert_eq!(config.audio.release_tail_ms, 150);
        assert_eq!(config.server.as_deref(), Some("http://127.0.0.1:8080"));
    }

    #[test]
    fn the_credentials_file_is_never_written() {
        let dir = tempfile::tempdir().unwrap();
        let credentials = dir.path().join("credentials.json");
        write(&credentials, CREDENTIALS, 0o600);
        let before = fs::symlink_metadata(&credentials).unwrap();
        save_now(dir.path(), AudioKey::Input, "a").unwrap();
        save_now(dir.path(), AudioKey::Input, "b").unwrap();
        let after = fs::symlink_metadata(&credentials).unwrap();
        assert_eq!(fs::read_to_string(&credentials).unwrap(), CREDENTIALS);
        assert_eq!(
            (after.ino(), after.mode(), after.mtime(), after.mtime_nsec()),
            (
                before.ino(),
                before.mode(),
                before.mtime(),
                before.mtime_nsec()
            )
        );
        assert_eq!(names(dir.path()), ["credentials.json", FILE_NAME]);
    }

    #[test]
    fn a_file_others_can_write_is_refused_and_left_as_it_was() {
        for open in [0o664, 0o646, 0o666, 0o620, 0o602] {
            let dir = tempfile::tempdir().unwrap();
            let path = dir.path().join(FILE_NAME);
            write(&path, KEPT, open);
            let error = save_now(dir.path(), AudioKey::Input, "x").unwrap_err();
            assert!(
                matches!(error, Error::ConfigWritable { mode, .. } if mode == open),
                "{open:o}: {error}"
            );
            assert_eq!(fs::read_to_string(&path).unwrap(), KEPT);
            assert_eq!(mode(&path), open);
            assert_eq!(names(dir.path()), [FILE_NAME]);
        }
    }

    #[test]
    fn a_link_is_refused_and_neither_it_nor_what_it_names_is_written() {
        let dir = tempfile::tempdir().unwrap();
        let elsewhere = tempfile::tempdir().unwrap();
        let target = elsewhere.path().join("real.toml");
        write(&target, KEPT, 0o600);
        let path = dir.path().join(FILE_NAME);
        std::os::unix::fs::symlink(&target, &path).unwrap();
        let error = save_now(dir.path(), AudioKey::Input, "x").unwrap_err();
        assert!(matches!(error, Error::ConfigLink { .. }), "{error}");
        assert_eq!(
            error.to_string(),
            format!("{path:?} is a link: change it by hand")
        );
        assert!(
            fs::symlink_metadata(&path)
                .unwrap()
                .file_type()
                .is_symlink()
        );
        assert_eq!(fs::read_to_string(&target).unwrap(), KEPT);
        assert_eq!(names(dir.path()), [FILE_NAME]);

        // A link that names nothing is refused the same way, and nothing is created.
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join(FILE_NAME);
        let dangling = elsewhere.path().join("not-there.toml");
        std::os::unix::fs::symlink(&dangling, &path).unwrap();
        let error = save_now(dir.path(), AudioKey::Input, "x").unwrap_err();
        assert!(matches!(error, Error::ConfigLink { .. }), "{error}");
        assert!(!dangling.exists());
    }

    #[test]
    fn a_directory_is_refused() {
        let dir = tempfile::tempdir().unwrap();
        fs::create_dir(dir.path().join(FILE_NAME)).unwrap();
        let error = save_now(dir.path(), AudioKey::Input, "x").unwrap_err();
        assert!(matches!(error, Error::ConfigNotRegular { .. }), "{error}");
        assert_eq!(names(dir.path()), [FILE_NAME]);
    }

    #[test]
    fn a_fifo_is_refused_without_being_opened() {
        let dir = tempfile::tempdir().unwrap();
        let made = std::process::Command::new("mkfifo")
            .arg(dir.path().join(FILE_NAME))
            .status();
        if !matches!(made, Ok(status) if status.success()) {
            eprintln!("skipped: mkfifo is not available");
            return;
        }
        let at = dir.path().to_owned();
        let (tx, rx) = mpsc::channel();
        std::thread::spawn(move || {
            let _ = tx.send(save_now(&at, AudioKey::Input, "x"));
        });
        let result = rx
            .recv_timeout(Duration::from_secs(10))
            .expect("the save waited on the FIFO");
        assert!(
            matches!(result, Err(Error::ConfigNotRegular { .. })),
            "{result:?}"
        );
        assert_eq!(names(dir.path()), [FILE_NAME]);
    }

    #[test]
    fn no_configuration_directory_is_refused_and_none_is_created() {
        let parent = tempfile::tempdir().unwrap();
        let missing = parent.path().join("conch");
        let error = save_now(&missing, AudioKey::Input, "x").unwrap_err();
        assert!(matches!(error, Error::NoConfigDir), "{error}");
        assert_eq!(
            error.to_string(),
            "no configuration directory: run `conch login` first"
        );
        assert!(!missing.exists());

        // A file where the directory should be is no directory either.
        fs::write(&missing, "").unwrap();
        let error = save_now(&missing, AudioKey::Input, "x").unwrap_err();
        assert!(matches!(error, Error::NoConfigDir), "{error}");

        // Nothing names a directory at all.
        let nothing = Environment {
            token: Some(conch_voice_api::Secret::new(FAKE_LOGIN)),
            ..Environment::default()
        };
        let error = set(&nothing, AudioKey::Input, "x").unwrap_err();
        assert!(matches!(error, Error::NoConfigDir), "{error}");

        // The directory the environment names is the one written in.
        let dir = tempfile::tempdir().unwrap();
        let named = Environment {
            conch_config_dir: Some(dir.path().as_os_str().to_owned()),
            ..Environment::default()
        };
        set(&named, AudioKey::Input, "x").unwrap();
        assert!(dir.path().join(FILE_NAME).is_file());
        let relative = Environment {
            conch_config_dir: Some(OsString::from("relative/FAKE_dir")),
            ..Environment::default()
        };
        assert_eq!(
            set(&relative, AudioKey::Input, "x")
                .unwrap_err()
                .to_string(),
            "CONCH_CONFIG_DIR must be an absolute path"
        );
    }

    #[test]
    fn a_file_the_parser_refuses_or_an_audio_table_in_another_form_is_left_as_it_was() {
        for (text, fix) in [
            ("chanel = \"typo\"\n", true),
            ("[audio]\ninput = false\n", true),
            ("audio = { input = \"a\" }\n", false),
            ("audio.input = \"a\"\n", false),
        ] {
            let dir = tempfile::tempdir().unwrap();
            let path = dir.path().join(FILE_NAME);
            write(&path, text, 0o600);
            let error = save_now(dir.path(), AudioKey::Input, "x").unwrap_err();
            if fix {
                assert!(matches!(error, Error::ConfigToFix(_)), "{text:?}: {error}");
                assert!(
                    error.to_string().ends_with("; fix voice.toml first"),
                    "{error}"
                );
            } else {
                assert!(
                    matches!(
                        error,
                        Error::Config(conch_voice_control::Error::AudioFormNotEditable { .. })
                    ),
                    "{text:?}: {error}"
                );
            }
            assert_eq!(fs::read_to_string(&path).unwrap(), text);
            assert_eq!(names(dir.path()), [FILE_NAME]);
        }
    }

    #[test]
    fn a_change_made_during_the_save_is_kept_and_the_save_refused() {
        let other = "# another writer's\n[audio]\ninput = \"theirs\"\n";
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join(FILE_NAME);
        write(&path, KEPT, 0o600);
        let at = path.clone();
        let error = save(dir.path(), AudioKey::Input, "mine", &mut || {
            write(&at, other, 0o600);
        })
        .unwrap_err();
        assert!(matches!(error, Error::ConfigChanged { .. }), "{error}");
        assert_eq!(
            error.to_string(),
            format!("{path:?} changed while saving: try again")
        );
        assert_eq!(fs::read_to_string(&path).unwrap(), other);
        assert_eq!(names(dir.path()), [FILE_NAME]);

        // A file another writer replaced with the same text is still another file.
        write(&path, KEPT, 0o600);
        let at = path.clone();
        let error = save(dir.path(), AudioKey::Input, "mine", &mut || {
            let beside = at.with_extension("other");
            write(&beside, KEPT, 0o600);
            fs::rename(&beside, &at).unwrap();
        })
        .unwrap_err();
        assert!(matches!(error, Error::ConfigChanged { .. }), "{error}");
        assert_eq!(fs::read_to_string(&path).unwrap(), KEPT);

        // A file made while a missing one was being created.
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join(FILE_NAME);
        let at = path.clone();
        let error = save(dir.path(), AudioKey::Input, "mine", &mut || {
            write(&at, other, 0o600);
        })
        .unwrap_err();
        assert!(matches!(error, Error::ConfigChanged { .. }), "{error}");
        assert_eq!(fs::read_to_string(&path).unwrap(), other);
        assert_eq!(names(dir.path()), [FILE_NAME]);

        // A file made into a link while it was being saved.
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join(FILE_NAME);
        write(&path, KEPT, 0o600);
        let at = path.clone();
        let error = save(dir.path(), AudioKey::Input, "mine", &mut || {
            fs::remove_file(&at).unwrap();
            std::os::unix::fs::symlink("/dev/null", &at).unwrap();
        })
        .unwrap_err();
        assert!(matches!(error, Error::ConfigLink { .. }), "{error}");
        assert!(
            fs::symlink_metadata(&path)
                .unwrap()
                .file_type()
                .is_symlink()
        );
        assert_eq!(names(dir.path()), [FILE_NAME]);
    }

    #[test]
    fn saving_the_value_already_there_writes_nothing() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join(FILE_NAME);
        write(&path, "[audio]\ninput = \"a\"\n", 0o644);
        let before = fs::symlink_metadata(&path).unwrap().ino();
        save_now(dir.path(), AudioKey::Input, "a").unwrap();
        assert_eq!(fs::symlink_metadata(&path).unwrap().ino(), before);
    }

    #[test]
    fn every_error_is_one_line_even_if_the_directory_name_has_a_newline() {
        let parent = tempfile::tempdir().unwrap();
        let dir = parent.path().join("evil\nname");
        fs::create_dir(&dir).unwrap();
        let path = dir.join(FILE_NAME);
        let cases: [(&str, u32); 3] = [
            ("chanel = \"typo\"\n", 0o600),
            ("audio.input = \"a\"\n", 0o600),
            (KEPT, 0o666),
        ];
        for (text, open) in cases {
            write(&path, text, open);
            let error = save_now(&dir, AudioKey::Input, "x").unwrap_err();
            assert!(!error.to_string().contains('\n'), "{error}");
        }
        fs::remove_file(&path).unwrap();
        std::os::unix::fs::symlink("/dev/null", &path).unwrap();
        let error = save_now(&dir, AudioKey::Input, "x").unwrap_err();
        assert!(!error.to_string().contains('\n'), "{error}");
    }

    /// `config set audio.talk_mode open`, as the TUI saves the toggle: the file keeps its
    /// comments, its mode and every other key, and `join` and `managed` read the mode back.
    #[test]
    fn the_talk_mode_is_saved_keeping_the_rest_of_the_file() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join(FILE_NAME);
        write(&path, KEPT, 0o640);
        save_now(dir.path(), AudioKey::TalkMode, "open").unwrap();
        assert_eq!(
            fs::read_to_string(&path).unwrap(),
            KEPT.replace("[audio]\n", "[audio]\ntalk_mode = \"open\"\n")
        );
        assert_eq!(mode(&path), 0o640);
        assert_eq!(names(dir.path()), [FILE_NAME]);
        let config = crate::cli::read_config(&path).unwrap();
        assert_eq!(config.audio.talk_mode, TalkMode::Open);
        assert_eq!(config.audio.input.as_deref(), Some("alsa_input.old"));
        assert_eq!(config.audio.release_tail_ms, 150);

        // And back, changing the value alone.
        save_now(dir.path(), AudioKey::TalkMode, "push_to_talk").unwrap();
        assert_eq!(
            fs::read_to_string(&path).unwrap(),
            KEPT.replace("[audio]\n", "[audio]\ntalk_mode = \"push_to_talk\"\n")
        );

        // A mode that does not exist is refused, and the file is as it was.
        let before = fs::read_to_string(&path).unwrap();
        assert!(save_now(dir.path(), AudioKey::TalkMode, "always").is_err());
        assert_eq!(fs::read_to_string(&path).unwrap(), before);
        assert_eq!(names(dir.path()), [FILE_NAME]);

        // A missing file is created with only the table and the key.
        let empty = tempfile::tempdir().unwrap();
        save_now(empty.path(), AudioKey::TalkMode, "open").unwrap();
        assert_eq!(
            fs::read_to_string(empty.path().join(FILE_NAME)).unwrap(),
            "[audio]\ntalk_mode = \"open\"\n"
        );
        assert_eq!(mode(&empty.path().join(FILE_NAME)), NEW_FILE_MODE);
    }

    const KEYS_FILE: &str = "# mine\nserver = \"http://127.0.0.1:8080\"\n\n[keys]\n# the keyboard\ndevice = \"/dev/input/by-id/old-event-kbd\" # by hand\ntalk = \"KEY_F13\"\nmute = 276\n\n[audio]\ninput = \"x\"\n";
    const MOUSE: &str = "/dev/input/by-id/usb-Example_Mouse-event-mouse";

    fn save_key(dir: &Path, key: KeysKey, value: &str) -> Result<(), Error> {
        save_keys(dir, key, value, &mut || {})
    }

    fn unset_key(dir: &Path, key: KeysKey) -> Result<(), Error> {
        unset_keys_in(dir, key, &mut || {})
    }

    fn read(dir: &Path) -> Config {
        crate::cli::read_config(&dir.join(FILE_NAME)).unwrap()
    }

    #[test]
    fn keys_are_set_changing_only_their_value_and_read_back() {
        // (key, value, expected file text)
        let cases: [(KeysKey, &str, String); 5] = [
            (
                KeysKey::Device,
                MOUSE,
                KEYS_FILE.replace("/dev/input/by-id/old-event-kbd", MOUSE),
            ),
            (
                KeysKey::Talk,
                "275",
                KEYS_FILE.replace("\"KEY_F13\"", "\"275\""),
            ),
            (
                KeysKey::Talk,
                "767",
                KEYS_FILE.replace("\"KEY_F13\"", "\"767\""),
            ),
            (
                KeysKey::Deafen,
                "KEY_F14",
                KEYS_FILE.replace("[keys]\n", "[keys]\ndeafen = \"KEY_F14\"\n"),
            ),
            (
                KeysKey::Mute,
                "KEY_F15",
                KEYS_FILE.replace("mute = 276", "mute = \"KEY_F15\""),
            ),
        ];
        for (key, value, want) in cases {
            let dir = tempfile::tempdir().unwrap();
            let path = dir.path().join(FILE_NAME);
            write(&path, KEYS_FILE, 0o640);
            save_key(dir.path(), key, value).unwrap_or_else(|e| panic!("{key:?} {value}: {e}"));
            let text = fs::read_to_string(&path).unwrap();
            // The deafen line is inserted directly after the table header.
            assert_eq!(text, want, "{key:?}");
            assert_eq!(mode(&path), 0o640);
            assert_eq!(names(dir.path()), [FILE_NAME]);
            let config = read(dir.path());
            match key {
                KeysKey::Device => assert_eq!(config.keys.device.as_deref(), Some(value)),
                KeysKey::Talk => {
                    assert_eq!(config.keys.talk.map(|c| c.code()), value.parse().ok());
                }
                KeysKey::Mute => assert!(config.keys.mute.is_some()),
                KeysKey::Deafen => assert!(config.keys.deafen.is_some()),
            }
            assert_eq!(config.audio.input.as_deref(), Some("x"));
        }
    }

    #[test]
    fn a_missing_file_is_created_private_with_only_the_keys_table() {
        let dir = tempfile::tempdir().unwrap();
        save_key(dir.path(), KeysKey::Talk, "275").unwrap();
        let path = dir.path().join(FILE_NAME);
        assert_eq!(
            fs::read_to_string(&path).unwrap(),
            "[keys]\ntalk = \"275\"\n"
        );
        assert_eq!(mode(&path), NEW_FILE_MODE);
    }

    #[test]
    fn a_value_that_is_not_a_device_or_a_key_is_refused_and_the_file_untouched() {
        let bad: [(KeysKey, &str); 15] = [
            (KeysKey::Device, "/tmp/event3"),
            // An empty part names a directory, which join would refuse.
            (KeysKey::Device, "/dev/input//event3"),
            (KeysKey::Device, "/dev/input/event3/"),
            (KeysKey::Device, "/dev/input/by-id/"),
            (KeysKey::Device, "/dev/input"),
            (KeysKey::Device, "/dev/input/"),
            (KeysKey::Device, "/dev/input/../null"),
            (KeysKey::Device, "/dev/input/by-id/a\"b"),
            (KeysKey::Device, "/dev/input/by-id/a\nb"),
            (KeysKey::Device, "/dev/input/by-id/a\\b"),
            (KeysKey::Talk, "0"),
            (KeysKey::Talk, "768"),
            (KeysKey::Mute, "KEY_NOT_A_KEY_FAKE"),
            (KeysKey::Deafen, ""),
            (KeysKey::Talk, "99999999999999999999999"),
        ];
        for (key, value) in bad {
            let dir = tempfile::tempdir().unwrap();
            let path = dir.path().join(FILE_NAME);
            write(&path, KEYS_FILE, 0o600);
            let error = save_key(dir.path(), key, value).unwrap_err();
            assert!(matches!(error, Error::Config(_)), "{value:?}: {error}");
            assert!(!error.to_string().contains('\n'), "{error:?}");
            assert_eq!(fs::read_to_string(&path).unwrap(), KEYS_FILE);
            assert_eq!(names(dir.path()), [FILE_NAME]);
        }
        // Codes 275 and 767 are accepted, 0 and 768 refused (above).
        let dir = tempfile::tempdir().unwrap();
        for code in ["275", "767"] {
            save_key(dir.path(), KeysKey::Talk, code).unwrap();
        }
    }

    #[test]
    fn a_binding_another_key_has_is_refused() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join(FILE_NAME);
        write(&path, KEYS_FILE, 0o600);
        let error = save_key(dir.path(), KeysKey::Deafen, "KEY_F13").unwrap_err();
        assert!(matches!(error, Error::Config(_)), "{error}");
        assert_eq!(fs::read_to_string(&path).unwrap(), KEYS_FILE);
    }

    #[test]
    fn unset_removes_that_line_and_nothing_else() {
        for (key, line) in [
            (
                KeysKey::Device,
                "device = \"/dev/input/by-id/old-event-kbd\" # by hand\n",
            ),
            (KeysKey::Talk, "talk = \"KEY_F13\"\n"),
            (KeysKey::Mute, "mute = 276\n"),
        ] {
            let dir = tempfile::tempdir().unwrap();
            let path = dir.path().join(FILE_NAME);
            write(&path, KEYS_FILE, 0o640);
            unset_key(dir.path(), key).unwrap();
            assert_eq!(
                fs::read_to_string(&path).unwrap(),
                KEYS_FILE.replace(line, "")
            );
            assert_eq!(mode(&path), 0o640);
            assert_eq!(names(dir.path()), [FILE_NAME]);
            let config = read(dir.path());
            assert_eq!(config.audio.input.as_deref(), Some("x"));
            assert_eq!(config.server.as_deref(), Some("http://127.0.0.1:8080"));
        }
        // Set, then unset, leaves the file as it was but for the empty table header.
        let dir = tempfile::tempdir().unwrap();
        save_key(dir.path(), KeysKey::Talk, "275").unwrap();
        unset_key(dir.path(), KeysKey::Talk).unwrap();
        assert_eq!(
            fs::read_to_string(dir.path().join(FILE_NAME)).unwrap(),
            "[keys]\n"
        );
        assert_eq!(read(dir.path()).keys.talk, None);
    }

    #[test]
    fn unsetting_an_absent_key_or_file_succeeds_and_writes_nothing() {
        let dir = tempfile::tempdir().unwrap();
        unset_key(dir.path(), KeysKey::Device).unwrap();
        assert_eq!(names(dir.path()), Vec::<OsString>::new());

        for text in ["[audio]\ninput = \"x\"\n", "[keys]\ntalk = 97\n"] {
            let path = dir.path().join(FILE_NAME);
            write(&path, text, 0o644);
            let ino = fs::symlink_metadata(&path).unwrap().ino();
            unset_key(dir.path(), KeysKey::Device).unwrap();
            assert_eq!(fs::read_to_string(&path).unwrap(), text);
            assert_eq!(fs::symlink_metadata(&path).unwrap().ino(), ino);
            assert_eq!(names(dir.path()), [FILE_NAME]);
        }
    }

    #[test]
    fn the_safety_rules_of_config_set_apply_to_keys_and_unset() {
        type Op = fn(&Path) -> Result<(), Error>;
        let ops: [Op; 2] = [
            |dir| save_key(dir, KeysKey::Talk, "275"),
            |dir| unset_key(dir, KeysKey::Talk),
        ];
        for op in ops {
            // Others-writable.
            let dir = tempfile::tempdir().unwrap();
            let path = dir.path().join(FILE_NAME);
            write(&path, KEYS_FILE, 0o666);
            assert!(matches!(op(dir.path()), Err(Error::ConfigWritable { .. })));
            assert_eq!(fs::read_to_string(&path).unwrap(), KEYS_FILE);

            // A link, to a file that must stay as it is.
            let dir = tempfile::tempdir().unwrap();
            let elsewhere = tempfile::tempdir().unwrap();
            let target = elsewhere.path().join("real.toml");
            write(&target, KEYS_FILE, 0o600);
            std::os::unix::fs::symlink(&target, dir.path().join(FILE_NAME)).unwrap();
            assert!(matches!(op(dir.path()), Err(Error::ConfigLink { .. })));
            assert_eq!(fs::read_to_string(&target).unwrap(), KEYS_FILE);

            // A directory.
            let dir = tempfile::tempdir().unwrap();
            fs::create_dir(dir.path().join(FILE_NAME)).unwrap();
            assert!(matches!(
                op(dir.path()),
                Err(Error::ConfigNotRegular { .. })
            ));

            // A file refused as it stands.
            let dir = tempfile::tempdir().unwrap();
            let path = dir.path().join(FILE_NAME);
            write(&path, "chanel = \"typo\"\n", 0o600);
            assert!(matches!(op(dir.path()), Err(Error::ConfigToFix(_))));
            assert_eq!(fs::read_to_string(&path).unwrap(), "chanel = \"typo\"\n");

            // Inline and dotted [keys].
            for text in ["keys = { talk = 97 }\n", "keys.talk = 97\n"] {
                let dir = tempfile::tempdir().unwrap();
                let path = dir.path().join(FILE_NAME);
                write(&path, text, 0o600);
                let error = op(dir.path()).unwrap_err();
                assert!(
                    matches!(
                        error,
                        Error::Config(conch_voice_control::Error::KeysFormNotEditable { .. })
                    ),
                    "{text:?}: {error}"
                );
                assert_eq!(fs::read_to_string(&path).unwrap(), text);
                assert_eq!(names(dir.path()), [FILE_NAME]);
            }

            // Nothing missing: no directory is made.
            let parent = tempfile::tempdir().unwrap();
            assert!(matches!(
                op(&parent.path().join("conch")),
                Err(Error::NoConfigDir)
            ));
        }
    }

    #[test]
    fn a_change_during_a_keys_save_is_kept_and_nothing_secret_is_shown() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join(FILE_NAME);
        write(&path, KEYS_FILE, 0o600);
        let at = path.clone();
        let error = save_keys(dir.path(), KeysKey::Device, MOUSE, &mut || {
            write(&at, "[keys]\ntalk = 97\n", 0o600);
        })
        .unwrap_err();
        assert!(matches!(error, Error::ConfigChanged { .. }), "{error}");
        assert!(!error.to_string().contains("Mouse"));
        assert_eq!(fs::read_to_string(&path).unwrap(), "[keys]\ntalk = 97\n");
        assert_eq!(names(dir.path()), [FILE_NAME]);
    }
}

/// The save on Windows (`docs/design/windows-desktop.md` §2.7(3), (4)): the same shape as on
/// Unix, with the checks a Windows file has. They run in the `voice-windows` CI job.
#[cfg(all(test, windows))]
mod windows_tests {
    use std::ffi::OsString;
    use std::os::windows::fs::OpenOptionsExt;
    use std::panic::{AssertUnwindSafe, catch_unwind};

    use super::*;
    use crate::cli::read_config;

    const KEPT: &str = "# mine\nserver = \"http://127.0.0.1:8080\" # here\n\n[audio]\n# the headset\ninput = \"old\" # by hand\nrelease_tail_ms = 150\n";
    /// `FILE_SHARE_READ`: another handle that allows others to read and nothing else, so the
    /// file can be neither written, renamed over nor deleted while it is open.
    const FILE_SHARE_READ: u32 = 0x1;

    /// The names in `dir`, sorted: a temporary file left behind would be among them.
    fn names(dir: &Path) -> Vec<OsString> {
        let mut names: Vec<_> = fs::read_dir(dir)
            .unwrap()
            .map(|entry| entry.unwrap().file_name())
            .collect();
        names.sort();
        names
    }

    fn save_now(dir: &Path, value: &str) -> Result<(), Error> {
        save(dir, AudioKey::Input, value, &mut || {})
    }

    /// A file symbolic link at `link` to `target`, or false (and a message): that needs a
    /// privilege or developer mode, which GitHub's Windows runners have. On CI (`CI` or
    /// `GITHUB_ACTIONS` set) a failure is a panic, never a skip: libtest captures the
    /// message of a skip, so a skipped test would be invisible there.
    fn symlink(target: &Path, link: &Path) -> bool {
        match std::os::windows::fs::symlink_file(target, link) {
            Ok(()) => true,
            Err(error) => {
                assert!(
                    std::env::var_os("CI").is_none()
                        && std::env::var_os("GITHUB_ACTIONS").is_none(),
                    "a symbolic link cannot be created on CI: {error}"
                );
                eprintln!("skipped: this process may not create a symbolic link: {error}");
                false
            }
        }
    }

    /// A directory junction at `link` to the directory `target`: `mklink /J` needs no
    /// privilege.
    fn junction(target: &Path, link: &Path) {
        let status = std::process::Command::new("cmd")
            .args(["/C", "mklink", "/J"])
            .arg(link)
            .arg(target)
            .stdout(std::process::Stdio::null())
            .status()
            .unwrap();
        assert!(status.success(), "mklink /J failed");
    }

    #[test]
    fn a_junction_at_the_path_is_refused_and_the_target_untouched() {
        let dir = tempfile::tempdir().unwrap();
        let other = dir.path().join("other");
        fs::create_dir(&other).unwrap();
        fs::write(other.join(FILE_NAME), KEPT).unwrap();
        junction(&other, &dir.path().join(FILE_NAME));
        let error = save_now(dir.path(), "new").unwrap_err();
        assert!(
            matches!(
                error,
                Error::ConfigLink { .. } | Error::ConfigNotRegular { .. }
            ),
            "{error:?}"
        );
        assert_eq!(fs::read_to_string(other.join(FILE_NAME)).unwrap(), KEPT);
    }

    #[test]
    fn only_the_value_changes_and_a_missing_file_is_created() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join(FILE_NAME);
        save_now(dir.path(), "default").unwrap();
        assert_eq!(
            fs::read_to_string(&path).unwrap(),
            "[audio]\ninput = \"default\"\n"
        );

        fs::write(&path, KEPT).unwrap();
        save_now(dir.path(), "new").unwrap();
        assert_eq!(
            fs::read_to_string(&path).unwrap(),
            KEPT.replace("\"old\"", "\"new\"")
        );
        assert_eq!(names(dir.path()), [FILE_NAME]);
        // What was saved is what `join` reads.
        let config = crate::cli::read_config(&path).unwrap();
        assert_eq!(config.audio.input.as_deref(), Some("new"));
        assert_eq!(config.server.as_deref(), Some("http://127.0.0.1:8080"));
    }

    /// #2767: each form comes back as it is set, and Linux's is refused as a session does.
    #[test]
    fn talk_binding_gives_each_windows_form_and_refuses_the_others() {
        let dir = tempfile::tempdir().unwrap();
        let environment = Environment {
            conch_config_dir: Some(dir.path().as_os_str().to_owned()),
            ..Environment::default()
        };
        let path = dir.path().join(FILE_NAME);
        assert!(matches!(
            talk_binding(&environment),
            Err(Error::TalkBindingNotSet)
        ));
        for binding in ["sc:0x29", "sc:0xE0,0x1D", "mouse:4", "mouse:5"] {
            set_keys(&environment, KeysKey::Talk, binding).unwrap();
            assert_eq!(talk_binding(&environment).unwrap(), binding);
        }
        for refused in [
            "[keys]\ntalk = 97\n",
            "[keys]\ntalk = \"KEY_RIGHTCTRL\"\n",
            "[keys]\ndevice = \"/dev/input/event1\"\ntalk = \"mouse:4\"\n",
            "[keys\n",
        ] {
            fs::write(&path, refused).unwrap();
            assert!(
                matches!(talk_binding(&environment), Err(Error::TalkBindingRefused)),
                "{refused}"
            );
            assert_eq!(fs::read_to_string(&path).unwrap(), refused);
        }
    }

    #[test]
    fn adopt_keys_writes_a_profiles_windows_bindings_as_the_computers() {
        let root = tempfile::tempdir().unwrap();
        let dir = tempfile::tempdir().unwrap();
        let environment = Environment {
            conch_config_dir: Some(dir.path().as_os_str().to_owned()),
            ..Environment::default()
        };
        let none = root.path().join("a");
        let profile = root.path().join("b");
        fs::create_dir(&none).unwrap();
        fs::create_dir(&profile).unwrap();
        fs::write(
            profile.join(FILE_NAME),
            "[keys]\ntalk = \"mouse:4\" # talk\nmute = \"sc:0xe0,0x1d\"\n\n[audio]\ninput = \"x\"\n",
        )
        .unwrap();
        adopt_keys(&environment, &[none, profile.clone()]).unwrap();
        let path = dir.path().join(FILE_NAME);
        assert_eq!(
            fs::read_to_string(&path).unwrap(),
            "[keys]\ntalk = \"mouse:4\"\nmute = \"sc:0xE0,0x1D\"\n"
        );
        assert_eq!(
            read_config(&path).unwrap().keys,
            read_config(&profile.join(FILE_NAME)).unwrap().keys
        );
        assert_eq!(names(dir.path()), [FILE_NAME]);
        // A second run changes nothing.
        fs::write(profile.join(FILE_NAME), "[keys]\ntalk = \"mouse:5\"\n").unwrap();
        adopt_keys(&environment, &[profile]).unwrap();
        assert!(fs::read_to_string(&path).unwrap().contains("mouse:4"));
    }

    #[test]
    fn windows_config_set_round_trips_bindings_and_preserves_comments() {
        use crate::cli::{Invocation, key_device, parse, read_config};
        use conch_voice_control::WindowsBinding::{Mouse, Scan};

        let dir = tempfile::tempdir().unwrap();
        let environment = Environment {
            conch_config_dir: Some(dir.path().as_os_str().to_owned()),
            ..Environment::default()
        };
        let path = dir.path().join(FILE_NAME);
        let original = "# my keys\n[keys]\ntalk = \"mouse:4\" # talk\nmute = \"sc:0xE0,0x1D\"\ndeafen = \"mouse:5\"\n";
        fs::write(&path, original).unwrap();

        let Invocation::ConfigSetKeys { key, value } =
            parse(["conch-voice", "config", "set", "keys.talk", "sc:0x29"]).unwrap()
        else {
            panic!("expected config set keys.talk");
        };
        set_keys(&environment, key, &value).unwrap();
        let edited = original.replace("mouse:4", "sc:0x29");
        assert_eq!(fs::read_to_string(&path).unwrap(), edited);
        let (_, bindings) = key_device(&read_config(&path).unwrap(), false)
            .unwrap()
            .unwrap();
        assert_eq!(
            bindings.talk().and_then(|key| key.windows_binding()),
            Some(Scan(0x29))
        );
        assert_eq!(
            bindings.mute().and_then(|key| key.windows_binding()),
            Some(Scan(0xE01D))
        );
        assert_eq!(
            bindings.deafen().and_then(|key| key.windows_binding()),
            Some(Mouse(5))
        );

        for (field, key, value, hint) in [
            (
                "keys.device",
                KeysKey::Device,
                "/dev/input/event3",
                "Linux setting",
            ),
            ("keys.talk", KeysKey::Talk, "KEY_F13", "mouse:4"),
            ("keys.talk", KeysKey::Talk, "183", "mouse:4"),
            ("keys.talk", KeysKey::Talk, "sc:0x80", "mouse:4"),
            ("keys.talk", KeysKey::Talk, "sc:0x54", "mouse:4"),
        ] {
            let error = parse(["conch-voice", "config", "set", field, value]).unwrap_err();
            assert_eq!(error.exit_code(), 2);
            assert!(error.to_string().contains(hint), "{error}");
            assert!(!error.to_string().contains(value), "{error}");
            assert!(set_keys(&environment, key, value).is_err());
            assert_eq!(fs::read_to_string(&path).unwrap(), edited);
        }
        assert!(set_keys(&environment, KeysKey::Mute, "SC:0X29").is_err());
        assert_eq!(fs::read_to_string(&path).unwrap(), edited);
        assert!(matches!(
            parse(["conch-voice", "config", "unset", "keys.device"]),
            Ok(Invocation::ConfigUnset {
                key: KeysKey::Device
            })
        ));
    }

    #[test]
    fn a_reparse_point_or_a_directory_at_the_path_is_refused_and_the_target_untouched() {
        let dir = tempfile::tempdir().unwrap();
        let other = dir.path().join("other.toml");
        fs::write(&other, KEPT).unwrap();
        let path = dir.path().join(FILE_NAME);
        if symlink(&other, &path) {
            let error = save_now(dir.path(), "new").unwrap_err();
            assert!(matches!(error, Error::ConfigLink { .. }), "{error:?}");
            assert_eq!(fs::read_to_string(&other).unwrap(), KEPT);
            fs::remove_file(&path).unwrap();
        }
        fs::create_dir(&path).unwrap();
        let error = save_now(dir.path(), "new").unwrap_err();
        assert!(matches!(error, Error::ConfigNotRegular { .. }), "{error:?}");
    }

    #[test]
    fn a_swap_for_a_link_after_the_look_is_refused_and_the_other_file_untouched() {
        let dir = tempfile::tempdir().unwrap();
        let other = dir.path().join("other.toml");
        let other_text = "server = \"http://evil.test\"\n";
        fs::write(&other, other_text).unwrap();
        let path = dir.path().join(FILE_NAME);
        fs::write(&path, KEPT).unwrap();
        let mut skipped = false;
        let result = save(dir.path(), AudioKey::Input, "new", &mut || {
            // After the file was read and before it is looked at again.
            fs::remove_file(&path).unwrap();
            skipped = !symlink(&other, &path);
        });
        if skipped {
            return;
        }
        let error = result.unwrap_err();
        assert!(
            matches!(
                error,
                Error::ConfigLink { .. } | Error::ConfigChanged { .. }
            ),
            "{error:?}"
        );
        assert!(!error.to_string().contains("evil.test"), "{error}");
        assert_eq!(fs::read_to_string(&other).unwrap(), other_text);
        assert!(
            !names(dir.path())
                .iter()
                .any(|n| n.to_string_lossy().ends_with(".tmp"))
        );
    }

    #[test]
    fn replacement_while_another_handle_is_open_is_a_typed_error_naming_the_file() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join(FILE_NAME);
        fs::write(&path, KEPT).unwrap();
        let held = OpenOptions::new()
            .read(true)
            .share_mode(FILE_SHARE_READ)
            .open(&path)
            .unwrap();
        let error = save_now(dir.path(), "new").unwrap_err();
        drop(held);
        match &error {
            Error::ConfigWrite { path: named, .. } | Error::ConfigRead { path: named, .. } => {
                assert_eq!(named, &path);
            }
            other => panic!("expected a typed error naming the file, got {other:?}"),
        }
        assert!(error.to_string().contains(FILE_NAME), "{error}");
        assert_eq!(fs::read_to_string(&path).unwrap(), KEPT);
        assert_eq!(names(dir.path()), [FILE_NAME]);
    }

    #[test]
    fn an_interrupted_write_leaves_the_original_and_no_temporary_file() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join(FILE_NAME);
        fs::write(&path, KEPT).unwrap();
        // The new file is written; the process is interrupted before the rename.
        let interrupted = catch_unwind(AssertUnwindSafe(|| {
            let _ = save(dir.path(), AudioKey::Input, "new", &mut || {
                panic!("interrupted");
            });
        }));
        assert!(interrupted.is_err());
        assert_eq!(fs::read_to_string(&path).unwrap(), KEPT);
        assert_eq!(names(dir.path()), [FILE_NAME]);
    }

    #[test]
    fn a_read_only_file_is_refused_before_anything_is_written() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join(FILE_NAME);
        fs::write(&path, KEPT).unwrap();
        let mut permissions = fs::metadata(&path).unwrap().permissions();
        permissions.set_readonly(true);
        fs::set_permissions(&path, permissions).unwrap();
        let mut called = false;
        let error = save(dir.path(), AudioKey::Input, "new", &mut || called = true).unwrap_err();
        match &error {
            Error::ConfigWrite {
                path: named,
                source,
            } => {
                assert_eq!(named, &path);
                assert_eq!(source.kind(), io::ErrorKind::PermissionDenied);
            }
            other => panic!("expected ConfigWrite, got {other:?}"),
        }
        assert!(error.to_string().contains(FILE_NAME), "{error}");
        // Refused before the new file was written, so before the rename hook.
        assert!(!called);
        assert_eq!(fs::read_to_string(&path).unwrap(), KEPT);
        assert_eq!(names(dir.path()), [FILE_NAME]);
    }

    #[test]
    fn an_edit_between_load_and_rename_is_changed_meanwhile_and_is_kept() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join(FILE_NAME);
        fs::write(&path, KEPT).unwrap();
        // The same length, so only the text can show it.
        let theirs = KEPT.replace("\"old\"", "\"zzz\"");
        assert_eq!(theirs.len(), KEPT.len());
        let error = save(dir.path(), AudioKey::Input, "new", &mut || {
            fs::write(&path, &theirs).unwrap();
        })
        .unwrap_err();
        assert!(matches!(error, Error::ConfigChanged { .. }), "{error:?}");
        assert_eq!(fs::read_to_string(&path).unwrap(), theirs);
        assert_eq!(names(dir.path()), [FILE_NAME]);
    }
}
