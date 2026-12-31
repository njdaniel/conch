//! The command line, and how it is laid over the configuration file and the environment
//! (`docs/design/conch-voice.md` §8).
//!
//! `conch-voice join [channel]` joins a channel's voice, with the microphone and the
//! speakers PipeWire has (or the ones `[audio]` in the configuration names). Its test
//! options replace hardware: a tone or a WAV file as the microphone, a sink that counts
//! instead of playing, and standard input instead of a key device. `conch-voice devices`
//! lists the audio devices and helps set the key device up; `conch-voice keys <device>`
//! helps with the keys. `conch-voice config set audio.input|audio.output <name>` saves the
//! microphone or the speakers in `voice.toml` (`config_cmd.rs`), and `config set
//! audio.talk_mode push_to_talk|open` the talk mode; `config set|unset keys.device|keys.talk|
//! keys.mute|keys.deafen` the key device and bindings: the only things this program writes
//! there. `conch-voice managed` is what `conch` starts to run voice inside
//! its TUI (`managed.rs`): it takes no channel, server or login on its command line, and
//! its own test options are hidden from the help and never read from anywhere but the
//! command line.
//!
//! Which keyboard is read, and for which keys, comes from `[keys]` in the configuration
//! file and from nowhere else. How a device is checked before it is read is not a setting
//! at all (`keydev::DeviceRule`).
//!
//! The order in which a value is taken, first wins: the command line, the environment
//! (`CONCH_SERVER`), the configuration file (`voice.toml` in the configuration directory: `$CONCH_CONFIG_DIR`, else `$XDG_CONFIG_HOME/conch`; on Windows `%APPDATA%\conch`), the
//! default. For the server, the stored login comes before the default, as in `conch`: when
//! exactly one login is stored and `CONCH_TOKEN` is not set, its server is used. The login
//! token is `CONCH_TOKEN`, or else what `conch login` stored for the server; this program
//! never writes that file.

use std::ffi::OsString;
#[cfg(unix)]
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};
use std::str::FromStr;

use clap::error::ContextValue;
use clap::{Arg, ArgAction, Command};
use conch_voice_api::{
    Error as ApiError, Secret, ServerAddress, TOKEN_ENV, default_config_dir, resolve_token,
    stored_servers,
};
use conch_voice_audio::{FRAME_MS, SAMPLE_RATE, SignalMeter};
use conch_voice_control::{
    AudioKey, Config, ConfigOverrides, DEFAULT_SERVER, KeyBindings, KeysKey, TalkMode,
};
use log::LevelFilter;

use crate::audio::SYSTEM_NAME;
use crate::error::Error;
use crate::livekit::ShareAudioOwner;
use crate::secrets::one_line;
use crate::share_capture::SyntheticSpec;

/// The environment variable that names the server, as for `conch`.
pub const SERVER_ENV: &str = "CONCH_SERVER";

/// How to name a server, said when the default was used while logins are stored for
/// others.
pub const CHOOSE_A_SERVER: &str =
    "choose one with --server <url>, `server` in voice.toml, or CONCH_SERVER=<url>";

/// The environment variable that moves the configuration directory, as for `conch`.
pub const CONFIG_DIR_ENV: &str = "CONCH_CONFIG_DIR";

/// What the help says of the default configuration directory.
#[cfg(not(windows))]
const CONFIG_DIR_DEFAULT_HELP: &str = "Default: $XDG_CONFIG_HOME/conch, else $HOME/.config/conch. ";

/// What the help says of the default configuration directory on Windows, and of what is
/// trusted there: the directory, not the file (`docs/design/windows-desktop.md` §2.7).
#[cfg(windows)]
const CONFIG_DIR_DEFAULT_HELP: &str = "Default: %APPDATA%\\conch (recommended). On Windows \
     conch-voice trusts the directory, not the file: it checks only that the file itself is \
     an ordinary file, not a link, and a link or junction at `conch`, at %APPDATA% or at any \
     parent directory is followed. It cannot tell who may write a directory: a directory \
     made under a drive root (C:\\work\\alice) is writable by every local user by default, \
     and then another account can choose the server your token is sent to. Keep it under \
     your profile. ";

/// The peak level of `--mic tone:<hz>`: a quarter of full scale.
pub const TONE_AMPLITUDE: f32 = 0.25;

/// What stands in for the microphone.
#[derive(Debug, Clone, PartialEq)]
pub enum MicChoice {
    /// No `--mic`: the microphone the audio system has, or the one `audio.input` names. There is no
    /// spelling for it on the command line: it is what a user gets, and the options below
    /// are for tests.
    AudioSystem,
    /// `--mic none`: no microphone.
    None,
    /// `--mic tone:<hz>`: a steady tone of this frequency.
    Tone(f32),
    /// `--mic wav:<path>`: a 48 kHz mono 16-bit WAV file, looped.
    Wav(PathBuf),
}

impl FromStr for MicChoice {
    type Err = String;

    fn from_str(text: &str) -> Result<Self, String> {
        if text == "none" {
            return Ok(MicChoice::None);
        }
        if let Some(hz) = text.strip_prefix("tone:") {
            let nyquist = SAMPLE_RATE as f32 / 2.0;
            return match hz.parse::<f32>() {
                Ok(hz) if hz > 0.0 && hz < nyquist => Ok(MicChoice::Tone(hz)),
                _ => Err(format!(
                    "a tone's frequency must be above 0 and below {nyquist} Hz"
                )),
            };
        }
        if let Some(path) = text.strip_prefix("wav:")
            && !path.is_empty()
        {
            return Ok(MicChoice::Wav(PathBuf::from(path)));
        }
        Err("expected tone:<hz>, wav:<path> or none".to_owned())
    }
}

/// What a screen share's sound is captured from, in `managed` only.
#[derive(Debug, Clone, PartialEq)]
pub enum ShareChoice {
    /// No `--test-share-source`: the platform's captures (PipeWire's application streams on
    /// Linux; none elsewhere). There is no spelling for it on the command line.
    AudioSystem,
    /// `--test-share-source tone:<hz>,...`: synthetic applications playing tones, and one
    /// standing for the helper's own playback, which must never be in the mix. Test only.
    Synthetic(SyntheticSpec),
}

/// What stands in for the speakers.
#[derive(Debug, Clone, PartialEq)]
pub enum SinkChoice {
    /// No `--sink`: the output PipeWire has, or the one `audio.output` names.
    AudioSystem,
    /// `--sink count[:<hz>,<hz>,...]`: a sink that plays nothing and counts, looking for
    /// these tones.
    Count(Vec<f32>),
}

/// `--sink count[:<hz>,<hz>,...]`: the tones the counting sink looks for.
fn sink_tones(text: &str) -> Result<Vec<f32>, String> {
    let tones = match text {
        "count" => Vec::new(),
        _ => text
            .strip_prefix("count:")
            .ok_or("expected count or count:<hz>,<hz>,...")?
            .split(',')
            .map(|hz| {
                hz.trim()
                    .parse::<f32>()
                    .map_err(|_| format!("`{hz}` is not a frequency in Hz"))
            })
            .collect::<Result<_, _>>()?,
    };
    // The sink's own rule: 100 Hz to 23900 Hz, and at least 100 Hz apart.
    SignalMeter::new(&tones).map_err(|error| error.to_string())?;
    Ok(tones)
}

/// `--transmit-ceiling-secs`: whole seconds, `1` to `MAX_MAX_TRANSMIT_SECS`.
fn transmit_ceiling_secs(text: &str) -> Result<u32, String> {
    let max = conch_voice_control::MAX_MAX_TRANSMIT_SECS;
    match text.parse::<u32>() {
        Ok(secs) if (1..=max).contains(&secs) => Ok(secs),
        _ => Err(format!(
            "expected a whole number of seconds from 1 to {max}"
        )),
    }
}

/// A directory given on the command line (`--keys-dir`, `--from`): an absolute path, as
/// `CONCH_CONFIG_DIR` must be, so that nothing is resolved against the working directory.
fn absolute_dir(text: &str) -> Result<PathBuf, String> {
    let path = PathBuf::from(text);
    if path.is_absolute() {
        Ok(path)
    } else {
        Err("expected an absolute path".to_owned())
    }
}

fn log_level(text: &str) -> Result<LevelFilter, String> {
    text.parse()
        .map_err(|_| "expected off, error, warn, info, debug or trace".to_owned())
}

/// `--share-audio-owner`, for `join` and `managed` alone: who plays other participants'
/// share audio when the session names a companion (issue #934). `keys` and `config` do not
/// take it.
fn share_audio_owner_arg() -> Arg {
    Arg::new("share-audio-owner")
        .long("share-audio-owner")
        .value_name("OWNER")
        .value_parser(clap::builder::PossibleValuesParser::new(["helper", "companion"]))
        .default_value("helper")
        .help("Who plays other participants' share audio when the session names a companion: helper (this program) or companion (the desktop renderer's)")
}

/// The value clap accepted for [`share_audio_owner_arg`].
fn share_audio_owner(matches: &clap::ArgMatches) -> ShareAudioOwner {
    match matches
        .get_one::<String>("share-audio-owner")
        .map(String::as_str)
    {
        Some("companion") => ShareAudioOwner::Companion,
        _ => ShareAudioOwner::Helper,
    }
}

/// What `join` was given on the command line.
#[derive(Debug, Clone, PartialEq)]
pub struct JoinArgs {
    /// The channel, if one was named.
    pub channel: Option<String>,
    /// `--server`.
    pub server: Option<String>,
    /// `--json`.
    pub json: bool,
    /// `--mic`.
    pub mic: MicChoice,
    /// `--sink`.
    pub sink: SinkChoice,
    /// `--log-level`.
    pub log_level: LevelFilter,
    /// `--stdin-keys`: take commands from standard input only, and open no key device.
    pub stdin_keys: bool,
    /// `--share-audio-owner`: who plays other participants' share audio when `conchd`
    /// names a companion. The helper unless the owner says otherwise.
    pub share_audio_owner: ShareAudioOwner,
}

/// What `managed` was given on the command line. Every field but the log level is for
/// tests: `conch` passes none of them.
#[derive(Debug, Clone, PartialEq)]
pub struct ManagedArgs {
    /// `--log-level`.
    pub log_level: LevelFilter,
    /// `--mic`, test only.
    pub mic: MicChoice,
    /// `--sink`, test only.
    pub sink: SinkChoice,
    /// `--test-key-device`, test only: a named pipe of `input_event` records read instead
    /// of the key device `voice.toml` names, with the keys it binds. On Windows, a pipe named
    /// `\\.\pipe\` and a name, of `keys_windows`'s fake Raw Input records (#1791); any other
    /// path is refused.
    pub test_key_device: Option<PathBuf>,
    /// `--events-pipe`: the desktop owner's Unix socket path or Windows named pipe.
    /// Required on macOS and Windows. On Linux it replaces the inherited fd 3.
    /// The endpoint name is public and [`crate::channel`] validates it.
    pub events_pipe: Option<PathBuf>,
    /// `--share-audio-owner`, passed by an owner that runs a companion (`helper` for the
    /// TUI, which passes nothing).
    pub share_audio_owner: ShareAudioOwner,
    /// `--transmit-ceiling-secs`, passed by the desktop owner: a missed-release bound for
    /// push-to-talk presses, in seconds. A shorter `audio.max_transmit_secs` still wins.
    pub transmit_ceiling_secs: Option<u32>,
    /// `--no-mute-key`, passed by an owner that alone mutes (the desktop app, #1631): the
    /// helper does not read `keys.mute`, so no key press can unmute a session the owner
    /// muted, a locked screen's included. `conch` passes nothing, and `keys.mute` works.
    pub no_mute_key: bool,
    /// `--keys-dir`, passed by the desktop app (#2632): `[keys]` is read from `voice.toml`
    /// in this directory, by the rules of the configuration directory's, and the
    /// configuration directory's own `[keys]` is not read. The talk key is then the
    /// computer's, whichever account's directory `CONCH_CONFIG_DIR` names. An absolute path.
    pub keys_dir: Option<PathBuf>,
    /// `--echo-cancellation-default`, passed by the desktop app (#186): echo cancellation is
    /// on unless `audio.echo_cancellation` in `voice.toml` says otherwise. Without it, as for
    /// `join` and `conch`'s TUI, it is off unless the file turns it on.
    pub echo_cancellation_default: bool,
    /// `--test-share-source`, test only: synthetic applications in place of the platform's
    /// captures of a share's sound. It chooses only where the sound would come from: a share's
    /// sound is still captured only when a v3 owner asks for it on the command channel, which
    /// cannot choose this.
    pub share: ShareChoice,
}

/// What the command line asked for.
#[derive(Debug, Clone, PartialEq)]
pub enum Invocation {
    /// `conch-voice join`.
    Join(JoinArgs),
    /// `conch-voice managed`.
    Managed(ManagedArgs),
    /// `conch-voice devices`.
    Devices {
        /// `--json`: write the device list as one `conch.voice_devices.v1` line instead of
        /// the text, and probe no keyboard.
        json: bool,
    },
    /// `conch-voice watch-mute-key`: report presses to the desktop owner.
    WatchMuteKey,
    /// `conch-voice keys <device>`.
    Keys {
        /// The keyboard's event device.
        device: PathBuf,
    },
    /// `conch-voice config set keys.<key> <value>`.
    ConfigSetKeys {
        /// The `[keys]` key to save.
        key: KeysKey,
        /// A Linux device path, name or code, or a Windows scan code or mouse button.
        /// Checked, and not to be logged or echoed.
        value: String,
    },
    /// Atomically save a Linux mute device and binding for desktop.
    ConfigSetMuteBinding {
        /// The already checked event device.
        device: String,
        /// The already checked mute key.
        value: String,
    },
    /// Atomically save a Linux talk device and binding for desktop (#2632).
    ConfigSetTalkBinding {
        /// The already checked event device.
        device: String,
        /// The already checked talk key.
        value: String,
    },
    /// `conch-voice config adopt-keys --from <DIR>...`, for desktop (#2632): the one-time
    /// move of a profile's `[keys]` to the computer's `voice.toml`.
    ConfigAdoptKeys {
        /// The configuration directories to adopt from, the first with keys winning.
        from: Vec<PathBuf>,
    },
    /// `conch-voice config get keys.talk`: print the saved talk key (#2767).
    ConfigGetTalk,
    /// `conch-voice config unset keys.<key>`.
    ConfigUnset {
        /// The `[keys]` key to remove.
        key: KeysKey,
    },
    /// `conch-voice config set <key> <value>`.
    ConfigSet {
        /// The device, or the talk mode, to save.
        key: AudioKey,
        /// For a device its name, fit to be written into the file as it is, or `default`;
        /// for the talk mode `push_to_talk` or `open`.
        value: String,
    },
}

/// The keys `config set` takes, as they are spelled on its command line. No other is
/// written: `server` and `channel` decide where the login goes, and are changed by hand
/// only; the open microphone's level and hang are changed by hand too. The four `keys.*`
/// name what is read from an input device, and are checked for this platform.
pub const CONFIG_SET_KEYS: [&str; 7] = [
    "audio.input",
    "audio.output",
    "audio.talk_mode",
    "keys.device",
    "keys.talk",
    "keys.mute",
    "keys.deafen",
];

/// The keys `config unset` removes: the four under `[keys]`, which `set` writes.
pub const CONFIG_UNSET_KEYS: [&str; 4] = ["keys.device", "keys.talk", "keys.mute", "keys.deafen"];

/// One line: this binary's version and the audio frame it is built for.
#[must_use]
pub fn version_line() -> String {
    format!("conch-voice {}", version())
}

/// This binary's version and the audio frame it is built for, as a managed helper's hello
/// gives it: printable ASCII, well under the protocol's 64 bytes.
#[must_use]
pub fn version() -> String {
    format!(
        "{} ({SAMPLE_RATE} Hz, {FRAME_MS} ms frames)",
        conch_voice_api::VERSION
    )
}

/// The command line's definition.
#[must_use]
pub fn command() -> Command {
    // clap keeps the version for as long as the command lives, which is the process.
    let version: &'static str = Box::leak(version().into_boxed_str());
    let join = Command::new("join")
        .about("Join a channel's voice and run until quit, the end of input, or Ctrl-C")
        .arg(Arg::new("channel").help(
            "The channel to join [default: `channel` in the configuration file]",
        ))
        .arg(
            Arg::new("server")
                .long("server")
                .value_name("URL")
                .help("The address of conchd [default: $CONCH_SERVER, then the configuration file, then the server of the stored login when exactly one is stored and CONCH_TOKEN is not set, then http://127.0.0.1:8080]"),
        )
        .arg(
            Arg::new("json")
                .long("json")
                .action(ArgAction::SetTrue)
                .help("Write one JSON object per line; skip any line that does not begin with `{`"),
        )
        .arg(
            Arg::new("mic")
                .long("mic")
                .value_name("SOURCE")
                .value_parser(MicChoice::from_str)
                .help(format!("Test microphone instead of {SYSTEM_NAME}'s: tone:<hz>, wav:<path> (48 kHz mono 16-bit) or none")),
        )
        .arg(
            Arg::new("sink")
                .long("sink")
                .value_name("SINK")
                .value_parser(sink_tones)
                .help(format!("Test speakers instead of {SYSTEM_NAME}'s: count, or count:<hz>,<hz>,... to name the tones to look for")),
        )
        .arg(
            Arg::new("stdin-keys")
                .long("stdin-keys")
                .action(ArgAction::SetTrue)
                .help("Take down, up, mute, deafen and quit from standard input only, one per line: do not open the key device the configuration file names"),
        )
        .arg(share_audio_owner_arg())
        .arg(
            Arg::new("log-level")
                .long("log-level")
                .value_name("LEVEL")
                .value_parser(log_level)
                .default_value("warn")
                .help("off, error, warn, info, debug or trace; the SDK's own records are written at warn and error only, whatever is asked"),
        );
    #[cfg(windows)]
    let join =
        join.after_help("Tap and release the talk key once after starting, then hold it to talk.");
    let managed = Command::new("managed")
        .about("Run voice for conch's TUI, which starts this itself and drives it over private pipes")
        .long_about(
            "Runs one voice session for the conch TUI, which starts this as its own child \
             process and drives it over its standard input and file descriptor 3 \
             (docs/design/tui-voice.md), or, with --events-pipe, over its standard input and \
             a Unix socket the desktop owner listens on (docs/design/linux-desktop.md). It \
             is not for running by hand: without file descriptor 3 or an endpoint it exits \
             at once. The channel, the server and the login come from \
             conch; the key device and the audio devices from voice.toml, as for join.",
        )
        .arg(
            Arg::new("log-level")
                .long("log-level")
                .value_name("LEVEL")
                .value_parser(log_level)
                .default_value("warn")
                .help("off, error, warn, info, debug or trace, written to standard error"),
        )
        .arg(
            Arg::new("mic")
                .long("mic")
                .value_name("SOURCE")
                .value_parser(MicChoice::from_str)
                .hide(true)
                .help(format!("Test only: tone:<hz>, wav:<path> or none instead of {SYSTEM_NAME}'s microphone")),
        )
        .arg(
            Arg::new("sink")
                .long("sink")
                .value_name("SINK")
                .value_parser(sink_tones)
                .hide(true)
                .help(format!("Test only: count or count:<hz>,... instead of {SYSTEM_NAME}'s speakers")),
        )
        .arg(
            Arg::new("test-key-device")
                .long("test-key-device")
                .value_name("PIPE")
                .value_parser(clap::value_parser!(PathBuf))
                .hide(true)
                .help("Test only: read key records from this named pipe instead of the key device voice.toml names"),
        )
        .arg(
            Arg::new("test-share-source")
                .long("test-share-source")
                .value_name("SOURCE")
                .value_parser(SyntheticSpec::from_str)
                .hide(true)
                .help("Test only: tone:<hz>[,<hz>...], synthetic applications playing these tones, and one standing for this helper's own playback, instead of the captures of a screen share's sound; still captured only when the owner asks, and nothing the owner sends can choose this"),
        )
        .arg(share_audio_owner_arg())
        .arg(
            Arg::new("transmit-ceiling-secs")
                .long("transmit-ceiling-secs")
                .value_name("SECONDS")
                .value_parser(transmit_ceiling_secs)
                .help("Cap each push-to-talk press at SECONDS (1 to 600), or at audio.max_transmit_secs if that is shorter; open mode is not capped by it"),
        )
        .arg(
            Arg::new("no-mute-key")
                .long("no-mute-key")
                .action(clap::ArgAction::SetTrue)
                .help("Do not read keys.mute: the owner alone mutes (the desktop app passes this)"),
        )
        .arg(
            Arg::new("keys-dir")
                .long("keys-dir")
                .value_name("DIR")
                .value_parser(absolute_dir)
                .help("Read [keys] from voice.toml in DIR (an absolute path) instead of the configuration directory's: one talk key for the computer (the desktop app passes this)"),
        )
        .arg(
            Arg::new("echo-cancellation-default")
                .long("echo-cancellation-default")
                .action(clap::ArgAction::SetTrue)
                .help("Cancel echo unless audio.echo_cancellation in voice.toml is false (the desktop app passes this)"),
        )
        .arg(
            Arg::new("events-pipe")
                .long("events-pipe")
                .value_name("PATH")
                // Any text, the empty one included: `channel` refuses it with a reason of its own.
                .value_parser(clap::value_parser!(OsString))
                .help("connect to this endpoint for events instead of file descriptor 3; the desktop owner passes a Unix-socket path, on Windows a \\\\.\\pipe\\ name, never typed by hand"),
        );
    let devices = Command::new("devices");
    #[cfg(not(target_os = "macos"))]
    let devices = devices
        .about("List microphones and speakers by the names the configuration takes, and keyboards")
        .long_about(format!(
            "Lists the microphones and the speakers {SYSTEM_NAME} has, by the names `input` and \
             `output` under [audio] in the configuration file take, and marks the defaults. \
             Then lists the keyboards under /dev/input/by-id, says for each whether you can \
             read it, and prints a udev rule that would grant you read access to that one \
             device. It opens each keyboard to see whether it can, and reads nothing from any \
             of them; it opens no audio device."
        ));
    #[cfg(target_os = "macos")]
    let devices = devices
        .about("List microphones and speakers by the names the configuration takes")
        .long_about(format!(
            "Lists the microphones and the speakers {SYSTEM_NAME} has, by the names `input` and \
             `output` under [audio] in the configuration file take, and marks the defaults. \
             It opens no audio device."
        ));
    let devices = devices
        .arg(
            Arg::new("json")
                .long("json")
                .action(ArgAction::SetTrue)
                .help("Write the microphones and speakers as one line of JSON (conch.voice_devices.v1) instead; no keyboard is looked at"),
        );
    #[cfg(not(windows))]
    let keys = Command::new("keys")
        .about("Show the code of EVERY key pressed on a keyboard until Ctrl-C, to find the key to talk with")
        .long_about(
            "Shows the code of EVERY key pressed on the device, in every application, until \
             Ctrl-C. It is for finding the code of the key you want to talk with. It says so \
             before it opens the device, and it writes only to a terminal: if standard output \
             is redirected it refuses, so that keystrokes are not put in a file by accident. \
             It keeps nothing itself; a terminal that is being recorded keeps what it is shown.",
        )
        .arg(
            Arg::new("device")
                .required(true)
                .value_name("DEVICE")
                .value_parser(clap::value_parser!(PathBuf))
                .help("The keyboard's event device, by its path under /dev/input/by-id"),
        );
    let set = Command::new("set");
    #[cfg(not(windows))]
    let set = set
        .about("Save the microphone, the speakers, the talk mode, the key device or a key binding in voice.toml, keeping the rest of the file as written")
        .long_about(
            "Saves the microphone (audio.input), the speakers (audio.output), the talk mode \
             (audio.talk_mode: push_to_talk, or open for an open microphone), the input \
             device to read (keys.device: a path under /dev/input/) or a key binding \
             (keys.talk, keys.mute, keys.deafen: a KEY_* name or a key code from 1 to 767) \
             in voice.toml in the configuration directory, which join, managed and conch's \
             TUI read. Only that one value changes: comments, the order of keys and every \
             other key stay as written. The file is created, private, if there is none; the \
             directory is not. A voice.toml that is a link, that others can write, that is \
             refused as it stands, or whose [audio] or [keys] is written inline or with \
             dotted keys is left alone, to be changed by hand. Prints nothing on success.",
        )
        .arg(
            Arg::new("key")
                .required(true)
                .value_name("KEY")
                .value_parser(CONFIG_SET_KEYS)
                .help("audio.input, audio.output, audio.talk_mode, keys.device, keys.talk, keys.mute or keys.deafen"),
        )
        .arg(
            Arg::new("value")
                .required(true)
                .value_name("VALUE")
                .help(format!("For a device, its name as `conch-voice devices` lists it, or `default` for {SYSTEM_NAME}'s default; for audio.talk_mode, push_to_talk or open; for keys.device, a path under /dev/input/; for keys.talk, keys.mute and keys.deafen, a KEY_* name or a key code")),
        );
    #[cfg(windows)]
    let set = set
        .about("Save an audio setting or key binding in voice.toml")
        .long_about(
            "Saves one setting in voice.toml and keeps the rest of the file as written. \
             For keys.talk, keys.mute and keys.deafen, use sc:0xNN or sc:0xE0,0xNN \
             (NN from 01 to 7F), mouse:4 or mouse:5. Windows refuses keys.device. \
             Prints nothing on success.",
        )
        .arg(
            Arg::new("key")
                .required(true)
                .value_name("KEY")
                .value_parser(CONFIG_SET_KEYS)
                .hide_possible_values(true)
                .help("audio.input, audio.output, audio.talk_mode, keys.talk, keys.mute or keys.deafen"),
        )
        .arg(
            Arg::new("value")
                .required(true)
                .value_name("VALUE")
                .help("An audio endpoint from conch-voice devices or default, push_to_talk or open for talk mode, or a Windows key binding such as sc:0x29 or mouse:4"),
        );
    let unset = Command::new("unset")
        .about("Remove the key device or a key binding from voice.toml")
        .long_about(
            "Removes one line under [keys] of voice.toml in the configuration directory: \
             keys.device, keys.talk, keys.mute or keys.deafen. Nothing else changes. A key \
             that is not there, or no file, is not an error and writes nothing. A voice.toml \
             that is a link, that others can write, that is refused as it stands, or whose \
             [keys] is written inline or with dotted keys is left alone, to be changed by \
             hand. Prints nothing on success.",
        )
        .arg(
            Arg::new("key")
                .required(true)
                .value_name("KEY")
                .value_parser(CONFIG_UNSET_KEYS)
                .help("keys.device, keys.talk, keys.mute or keys.deafen"),
        );
    let get = Command::new("get")
        .about("Print the talk key saved in voice.toml")
        .long_about(
            "Prints the talk key saved in voice.toml in the configuration directory, as \
             `config set keys.talk` takes it, and nothing else. Changes nothing. The file is \
             read as the desktop app's voice reads its keys: it and its directory must be \
             yours, only you may read the file, and it must not be a link. Exit code 3 when no \
             talk key is set, 1 when the file is refused or cannot be read.",
        )
        .arg(
            Arg::new("key")
                .required(true)
                .value_name("KEY")
                .value_parser(["keys.talk"])
                .help("keys.talk"),
        );
    let config = Command::new("config")
        .about("Change voice.toml: the microphone, the speakers, the talk mode, the key device and the key bindings")
        .subcommand_required(true)
        .subcommand(set)
        .subcommand(get)
        .subcommand(unset);
    #[cfg(not(windows))]
    let config = config
        .subcommand(
            Command::new("set-mute-binding")
                .hide(true)
                .arg(Arg::new("device").required(true))
                .arg(Arg::new("value").required(true)),
        )
        .subcommand(
            Command::new("set-talk-binding")
                .hide(true)
                .arg(Arg::new("device").required(true))
                .arg(Arg::new("value").required(true)),
        );
    // For the desktop app's one talk key per computer (#2632): hidden, as they are.
    let config = config.subcommand(
        Command::new("adopt-keys").hide(true).arg(
            Arg::new("from")
                .long("from")
                .value_name("DIR")
                .action(clap::ArgAction::Append)
                .value_parser(absolute_dir),
        ),
    );
    let command = Command::new("conch-voice")
        .about("The Conch voice client: push-to-talk voice for a channel")
        .after_help(format!(
            "Environment:\n  \
             CONCH_CONFIG_DIR  The directory that holds voice.toml and the credentials.json \
             `conch login` wrote, used exactly as given (no `conch` is added); it must be an \
             absolute path. {CONFIG_DIR_DEFAULT_HELP}\
             Use it to run two logins on one machine; `conch` reads the same variable.\n  \
             CONCH_SERVER      The address of conchd. Without it, --server or `server` in \
             voice.toml, the server of the stored login when exactly one is stored and \
             CONCH_TOKEN is not set, else http://127.0.0.1:8080.\n  \
             CONCH_TOKEN       A login token, used instead of the stored one."
        ))
        .version(version)
        .subcommand_required(true)
        .arg_required_else_help(true)
        .subcommand(join)
        .subcommand(managed)
        .subcommand(devices);
    #[cfg(not(windows))]
    let command = command.subcommand(keys);
    command
        .subcommand(Command::new("watch-mute-key").hide(true))
        .subcommand(config)
}

/// The `[keys]` key a command line spells, or `None`.
fn keys_key(name: Option<&str>) -> Option<KeysKey> {
    match name {
        Some("keys.device") => Some(KeysKey::Device),
        Some("keys.talk") => Some(KeysKey::Talk),
        Some("keys.mute") => Some(KeysKey::Mute),
        Some("keys.deafen") => Some(KeysKey::Deafen),
        _ => None,
    }
}

/// What `config set` or `config unset` was given, checked: the key is one it writes, and the name can be
/// written into the file as it is, or the talk mode is one there is. A value that cannot is
/// refused without being shown, as `devices` does not show a name.
fn config_set(matches: &clap::ArgMatches) -> Result<Invocation, clap::Error> {
    if let Some((name @ ("set-mute-binding" | "set-talk-binding"), binding)) = matches.subcommand()
    {
        let talk = name == "set-talk-binding";
        let key = if talk { KeysKey::Talk } else { KeysKey::Mute };
        if let (Some(device), Some(value)) = (
            binding.get_one::<String>("device"),
            binding.get_one::<String>("value"),
        ) && KeysKey::Device.check(device).is_ok()
            && value.parse::<u16>().is_ok()
            && key.check(value).is_ok()
        {
            let (device, value) = (device.clone(), value.clone());
            return Ok(if talk {
                Invocation::ConfigSetTalkBinding { device, value }
            } else {
                Invocation::ConfigSetMuteBinding { device, value }
            });
        }
        // The values are not repeated.
        return Err(command().error(
            clap::error::ErrorKind::ValueValidation,
            if talk {
                "a Linux talk binding needs an input device and a key code"
            } else {
                "a Linux mute binding needs an input device and a key code"
            },
        ));
    }
    if let Some(("adopt-keys", adopt)) = matches.subcommand() {
        return Ok(Invocation::ConfigAdoptKeys {
            from: adopt
                .get_many::<PathBuf>("from")
                .map(|from| from.cloned().collect())
                .unwrap_or_default(),
        });
    }
    // The one key it takes is checked by clap.
    if matches.subcommand_name() == Some("get") {
        return Ok(Invocation::ConfigGetTalk);
    }
    if let Some(("unset", unset)) = matches.subcommand() {
        let key = keys_key(unset.get_one::<String>("key").map(String::as_str));
        return match key {
            Some(key) => Ok(Invocation::ConfigUnset { key }),
            None => Err(command().error(
                clap::error::ErrorKind::InvalidValue,
                "config unset takes keys.device, keys.talk, keys.mute or keys.deafen",
            )),
        };
    }
    let Some(("set", set)) = matches.subcommand() else {
        return Err(command().error(
            clap::error::ErrorKind::MissingSubcommand,
            "config needs a command: set, get or unset",
        ));
    };
    if let Some(key) = keys_key(set.get_one::<String>("key").map(String::as_str)) {
        // Refused with a reason that does not repeat the value, as a device name is.
        #[cfg(windows)]
        {
            let value = set.get_one::<String>("value").ok_or_else(|| {
                command().error(
                    clap::error::ErrorKind::MissingRequiredArgument,
                    "expected a value",
                )
            })?;
            key.require_windows(value, "voice.toml")
                .map_err(|error| command().error(clap::error::ErrorKind::ValueValidation, error))?;
            return Ok(Invocation::ConfigSetKeys {
                key,
                value: value.clone(),
            });
        }
        #[cfg(not(windows))]
        return match set.get_one::<String>("value") {
            Some(value) if key.check(value).is_ok() => Ok(Invocation::ConfigSetKeys {
                key,
                value: value.clone(),
            }),
            _ => Err(command().error(
                clap::error::ErrorKind::ValueValidation,
                if key == KeysKey::Device {
                    "keys.device is a path under /dev/input/, such as one under /dev/input/by-id, with no quotation mark, backslash or control character"
                } else {
                    "a key binding is a KEY_* name this client knows, or a key code from 1 to 767"
                },
            )),
        };
    }
    let key = match set.get_one::<String>("key").map(String::as_str) {
        Some("audio.input") => AudioKey::Input,
        Some("audio.output") => AudioKey::Output,
        Some("audio.talk_mode") => AudioKey::TalkMode,
        _ => {
            return Err(command().error(
                clap::error::ErrorKind::InvalidValue,
                "config set takes audio.input, audio.output, audio.talk_mode, keys.device, keys.talk, keys.mute or keys.deafen",
            ));
        }
    };
    if key == AudioKey::TalkMode {
        return match set.get_one::<String>("value") {
            Some(value) if TalkMode::from_name(value).is_some() => Ok(Invocation::ConfigSet {
                key,
                value: value.clone(),
            }),
            _ => Err(command().error(
                clap::error::ErrorKind::ValueValidation,
                "audio.talk_mode is push_to_talk or open",
            )),
        };
    }
    match set.get_one::<String>("value") {
        Some(value) if crate::devices::fit_for_the_config(value) => Ok(Invocation::ConfigSet {
            key,
            value: value.clone(),
        }),
        _ => Err(command().error(
            clap::error::ErrorKind::ValueValidation,
            "the name must not be empty, and must hold no quotation mark, backslash or control character: use one `conch-voice devices` lists, or `default`",
        )),
    }
}

/// What clap's usage error says, with every control and bidirectional character of the
/// arguments it quotes replaced by a space (the rule of `secrets::one_line`). Clap prints a
/// rejected argument as it was typed, so an escape sequence or a line break in it would
/// reach the terminal. The pieces that hold such a character are found first and replaced
/// whole, so a line break inside one cannot start a line of its own; the line breaks clap
/// itself writes are kept, and everything else reads as clap wrote it.
/// The desktop key commands and directory option instead use fixed text for usage errors.
///
/// The pieces are the arguments and the strings in the error's context. Clap sometimes
/// quotes only part of an argument (the value of `--mic=…`, or the `--key` of an unknown
/// `--key=…`), and the context holds exactly what it quotes. Longer pieces go first, so
/// one that contains another is replaced whole. A piece that is nothing but control
/// characters is left to the line-by-line pass, so it cannot replace clap's own line breaks.
#[must_use]
pub fn usage_error_text(error: &clap::Error, args: &[OsString]) -> String {
    let is_arg = |index: usize, name: &str| args.get(index).is_some_and(|arg| arg == name);
    if is_arg(1, "config") {
        if is_arg(2, "set-talk-binding") {
            return "error: a Linux talk binding needs an input device and a key code".to_owned();
        }
        if is_arg(2, "adopt-keys") {
            return "error: config adopt-keys expects absolute paths for --from".to_owned();
        }
    }
    if args
        .iter()
        .skip(1)
        .any(|arg| arg == "--keys-dir" || arg.to_string_lossy().starts_with("--keys-dir="))
    {
        return "error: invalid arguments for --keys-dir; expected an absolute path for a managed helper".to_owned();
    }
    let mut pieces: Vec<String> = args
        .iter()
        .map(|arg| arg.to_string_lossy().into_owned())
        .collect();
    for (_, value) in error.context() {
        match value {
            ContextValue::String(piece) => pieces.push(piece.clone()),
            ContextValue::Strings(more) => pieces.extend(more.iter().cloned()),
            _ => {}
        }
    }
    pieces.retain(|piece| {
        let clean = one_line(piece);
        clean != *piece && !clean.trim().is_empty()
    });
    pieces.sort_by_key(|piece| std::cmp::Reverse(piece.len()));
    let mut text = error.render().to_string();
    for piece in &pieces {
        text = text.replace(piece.as_str(), &one_line(piece));
    }
    text.split('\n')
        .map(one_line)
        .collect::<Vec<_>>()
        .join("\n")
}

/// Parses a command line. `--help` and `--version` come back as errors of clap's, which
/// know how to print themselves and which exit code they mean.
///
/// # Errors
///
/// clap's error, to be shown with its own `exit`.
pub fn parse<I, S>(args: I) -> Result<Invocation, clap::Error>
where
    I: IntoIterator<Item = S>,
    S: Into<OsString> + Clone,
{
    let matches = command().try_get_matches_from(args)?;
    let join = match matches.subcommand() {
        Some(("join", join)) => join,
        Some(("managed", managed)) => {
            return Ok(Invocation::Managed(ManagedArgs {
                log_level: managed
                    .get_one::<LevelFilter>("log-level")
                    .copied()
                    .unwrap_or(LevelFilter::Warn),
                mic: managed
                    .get_one::<MicChoice>("mic")
                    .cloned()
                    .unwrap_or(MicChoice::AudioSystem),
                sink: managed
                    .get_one::<Vec<f32>>("sink")
                    .cloned()
                    .map_or(SinkChoice::AudioSystem, SinkChoice::Count),
                test_key_device: managed.get_one::<PathBuf>("test-key-device").cloned(),
                events_pipe: managed
                    .get_one::<OsString>("events-pipe")
                    .map(PathBuf::from),
                share_audio_owner: share_audio_owner(managed),
                transmit_ceiling_secs: managed.get_one::<u32>("transmit-ceiling-secs").copied(),
                no_mute_key: managed.get_flag("no-mute-key"),
                keys_dir: managed.get_one::<PathBuf>("keys-dir").cloned(),
                echo_cancellation_default: managed.get_flag("echo-cancellation-default"),
                share: managed
                    .get_one::<SyntheticSpec>("test-share-source")
                    .cloned()
                    .map_or(ShareChoice::AudioSystem, ShareChoice::Synthetic),
            }));
        }
        Some(("devices", devices)) => {
            return Ok(Invocation::Devices {
                json: devices.get_flag("json"),
            });
        }
        Some(("config", config)) => return config_set(config),
        Some(("watch-mute-key", _)) => return Ok(Invocation::WatchMuteKey),
        Some(("keys", keys)) => {
            if let Some(device) = keys.get_one::<PathBuf>("device") {
                return Ok(Invocation::Keys {
                    device: device.clone(),
                });
            }
            return Err(command().error(
                clap::error::ErrorKind::MissingRequiredArgument,
                "keys needs the device to read",
            ));
        }
        _ => {
            return Err(command().error(
                clap::error::ErrorKind::MissingSubcommand,
                "a command is required: join, managed, devices, keys or config",
            ));
        }
    };
    Ok(Invocation::Join(JoinArgs {
        channel: join.get_one::<String>("channel").cloned(),
        server: join.get_one::<String>("server").cloned(),
        json: join.get_flag("json"),
        mic: join
            .get_one::<MicChoice>("mic")
            .cloned()
            .unwrap_or(MicChoice::AudioSystem),
        sink: join
            .get_one::<Vec<f32>>("sink")
            .cloned()
            .map_or(SinkChoice::AudioSystem, SinkChoice::Count),
        log_level: join
            .get_one::<LevelFilter>("log-level")
            .copied()
            .unwrap_or(LevelFilter::Warn),
        stdin_keys: join.get_flag("stdin-keys"),
        share_audio_owner: share_audio_owner(join),
    }))
}

/// The private names the desktop passes the X display and authority file under (issue
/// #2657): the helper's libraries never see `DISPLAY` or `XAUTHORITY`.
pub const X11_DISPLAY_ENV: &str = "CONCH_VOICE_X11_DISPLAY";
/// See [`X11_DISPLAY_ENV`].
pub const X11_AUTHORITY_ENV: &str = "CONCH_VOICE_X11_AUTHORITY";

/// The parts of the process's environment this program reads. Collected once, in `main`,
/// so that nothing else reads the environment and a test can supply its own.
#[derive(Debug, Clone, Default)]
pub struct Environment {
    /// `CONCH_CONFIG_DIR`.
    pub conch_config_dir: Option<OsString>,
    /// `XDG_CONFIG_HOME`.
    pub xdg_config_home: Option<OsString>,
    /// `HOME`.
    pub home: Option<OsString>,
    /// `APPDATA`: where the configuration directory is on Windows, and read nowhere else.
    pub appdata: Option<OsString>,
    /// `CONCH_VOICE_X11_DISPLAY`, else `DISPLAY`: the X server whose raw key events are read
    /// when the key device cannot be opened (Linux, issue #2657; `keys_x11`). The desktop
    /// passes the private name, so that no library the helper loads sees `DISPLAY`; a run
    /// from a terminal has `DISPLAY`. An empty value is no value.
    pub display: Option<OsString>,
    /// `CONCH_VOICE_X11_AUTHORITY`, else `XAUTHORITY`: the X authority file, if not
    /// `~/.Xauthority` (Linux's XWayland key source only). Set and empty means no authority
    /// file, as x11rb and libXau read it; only unset falls back to `~/.Xauthority`.
    pub xauthority: Option<OsString>,
    /// `CONCH_SERVER`.
    pub server: Option<String>,
    /// `CONCH_TOKEN`. Held as a secret: its `Debug` is a placeholder.
    pub token: Option<Secret>,
    /// `CONCH_VOICE_ATTACH`, the attach nonce: read only for `managed --events-pipe`
    /// ([`Environment::with_attach_from_process`]), never by [`Environment::from_process`].
    /// Held as a secret: its `Debug` is a placeholder.
    pub conch_voice_attach: Option<Secret>,
}

impl Environment {
    /// Reads the process's environment.
    #[must_use]
    pub fn from_process() -> Self {
        Self::from_lookup(|name| std::env::var_os(name))
    }

    /// The same, with each variable's value from `lookup` (the process's in
    /// [`Environment::from_process`], a test's own map in tests: the process's environment
    /// cannot be changed safely from a test).
    fn from_lookup(lookup: impl Fn(&str) -> Option<OsString>) -> Self {
        let text = |name: &str| {
            lookup(name)
                .and_then(|value| value.into_string().ok())
                .filter(|value| !value.is_empty())
        };
        // The private name if it is set, even empty; else the usual one (a terminal run).
        let x11 = |private: &str, public: &str| lookup(private).or_else(|| lookup(public));
        Self {
            conch_config_dir: lookup(CONFIG_DIR_ENV),
            xdg_config_home: lookup("XDG_CONFIG_HOME"),
            home: lookup("HOME"),
            appdata: lookup("APPDATA"),
            display: x11(X11_DISPLAY_ENV, "DISPLAY").filter(|value| !value.is_empty()),
            xauthority: x11(X11_AUTHORITY_ENV, "XAUTHORITY"),
            server: text(SERVER_ENV),
            token: text(TOKEN_ENV).map(Secret::new),
            conch_voice_attach: None,
        }
    }

    /// Where Linux's XWayland key source connects, if `DISPLAY` is set: that display, and the
    /// authority file x11rb and libXau would use (`XAUTHORITY`; none if it is set and empty;
    /// `$HOME/.Xauthority` if it is unset).
    #[must_use]
    pub fn x11_target(&self) -> Option<crate::keydev::X11Target> {
        Some(crate::keydev::X11Target {
            display: self.display.clone()?,
            authority: match &self.xauthority {
                Some(path) if path.is_empty() => None,
                Some(path) => Some(PathBuf::from(path)),
                None => self
                    .home
                    .as_ref()
                    .map(|home| Path::new(home).join(".Xauthority")),
            },
        })
    }

    /// This environment with `CONCH_VOICE_ATTACH` read from the process's: called by `main`
    /// for `managed --events-pipe` and for nothing else, so that without that option the
    /// variable is never read. An empty value is no value.
    #[must_use]
    pub fn with_attach_from_process(mut self) -> Self {
        self.conch_voice_attach = std::env::var(conch_voice_api::VOICE_CONTROL_PIPE_NONCE_ENV)
            .ok()
            .filter(|value| !value.is_empty())
            .map(Secret::new);
        self
    }
}

/// Everything `join` needs that the command line, the environment and the files decide.
#[derive(Debug)]
pub struct Resolved {
    /// The server to talk to.
    pub server: ServerAddress,
    /// The login for it.
    pub token: Secret,
    /// The channel to join.
    pub channel: String,
    /// The configuration, with every layer applied.
    pub config: Config,
    /// When the server is the default, nothing answers there, and logins are stored for
    /// other servers: what to add to the error, naming them ([`stored_elsewhere`]).
    pub unreachable_note: Option<String>,
}

/// Reads `voice.toml`: a missing file is the default configuration. The file's `server`
/// decides where the login token is sent, so a file that is not a regular file is refused,
/// and so is one that group or others can write on Unix. Looked at before it is opened,
/// because opening a FIFO waits for a writer. On Unix a symbolic link is followed: what
/// counts is the file it names.
///
/// On Windows the protection is the configuration directory's, not the file's: there are no
/// mode bits, and an ACL cannot be read without a Win32 binding this program does not have.
/// The file is trusted when it is an ordinary file, not a reparse point, in the directory
/// (`docs/design/windows-desktop.md` §2.7). A link is refused rather than followed, and the
/// file is opened as itself and its attributes checked on the opened handle, so a link
/// swapped in after the look cannot make this read another file.
pub(crate) fn read_config(path: &std::path::Path) -> Result<Config, Error> {
    read_config_with(path, Config::parse)
}

pub(crate) fn read_config_with(
    path: &std::path::Path,
    parse: fn(&str, &str) -> Result<Config, conch_voice_control::Error>,
) -> Result<Config, Error> {
    #[cfg(unix)]
    let meta = std::fs::metadata(path);
    #[cfg(windows)]
    let meta = std::fs::symlink_metadata(path);
    let meta = match meta {
        Ok(meta) => meta,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => {
            return Ok(Config::default());
        }
        Err(source) => {
            return Err(Error::ConfigRead {
                path: path.to_owned(),
                source,
            });
        }
    };
    #[cfg(windows)]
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
    refuse_if_others_can_write(&meta, path)?;
    let unreadable = |source| Error::ConfigRead {
        path: path.to_owned(),
        source,
    };
    #[cfg(unix)]
    let text = std::fs::read_to_string(path);
    #[cfg(windows)]
    let text = {
        use std::io::Read;
        match conch_voice_api::open_unfollowed(path) {
            Ok(conch_voice_api::Unfollowed::File(mut file, _)) => {
                let mut text = String::new();
                file.read_to_string(&mut text).map(|_| text)
            }
            Ok(conch_voice_api::Unfollowed::Link) => {
                return Err(Error::ConfigLink {
                    path: path.to_owned(),
                });
            }
            Ok(conch_voice_api::Unfollowed::NotRegular) => {
                return Err(Error::ConfigNotRegular {
                    path: path.to_owned(),
                });
            }
            Err(error) => Err(error),
        }
    };
    match text {
        Ok(text) => Ok(parse(&text, &format!("{path:?}"))?),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(Config::default()),
        Err(source) => Err(unreadable(source)),
    }
}

/// Refuses a configuration file that group or others can write.
#[cfg(unix)]
fn refuse_if_others_can_write(
    meta: &std::fs::Metadata,
    path: &std::path::Path,
) -> Result<(), Error> {
    let mode = meta.mode() & 0o777;
    if mode & 0o022 != 0 {
        return Err(Error::ConfigWritable {
            path: path.to_owned(),
            mode,
        });
    }
    Ok(())
}

/// Windows has no mode to read, and the file's ACL cannot be read from safe Rust: nothing to
/// refuse here. The protection is the directory's, not the file's, and the checks that a
/// file must be an ordinary one are in [`read_config`].
#[cfg(not(unix))]
#[allow(clippy::unnecessary_wraps)]
fn refuse_if_others_can_write(
    _meta: &std::fs::Metadata,
    _path: &std::path::Path,
) -> Result<(), Error> {
    Ok(())
}

/// Lays the command line over the environment over the configuration file, and finds the
/// login.
///
/// # Errors
///
/// A configuration that cannot be read or is refused, no channel anywhere, a server
/// address that cannot be used, or no login for that server.
pub fn resolve(args: &JoinArgs, environment: &Environment) -> Result<Resolved, Error> {
    let config_dir = default_config_dir(
        environment.conch_config_dir.as_deref(),
        environment.xdg_config_home.as_deref(),
        environment.home.as_deref(),
        environment.appdata.as_deref(),
    )?;
    let mut config = match &config_dir {
        Some(dir) => {
            let path = dir.join("voice.toml");
            read_config(&path)?
        }
        None => Config::default(),
    };
    config.apply(
        ConfigOverrides {
            server: environment.server.clone(),
            ..ConfigOverrides::default()
        },
        SERVER_ENV,
    )?;
    config.apply(
        ConfigOverrides {
            server: args.server.clone(),
            channel: args.channel.clone(),
            ..ConfigOverrides::default()
        },
        "the command line",
    )?;

    let channel = config
        .channel
        .clone()
        .filter(|channel| !channel.is_empty())
        .ok_or(Error::NoChannel)?;
    // With CONCH_TOKEN set the stored login is not the one in use, so it chooses nothing:
    // its server never gets that token. White space alone is not a token, as for
    // resolve_token.
    let token_set = environment
        .token
        .as_ref()
        .is_some_and(|token| !token.expose().trim().is_empty());
    let stored = stored_servers(config_dir.as_deref());
    let only_login = match stored.as_slice() {
        [only] if !token_set => Some(only.key()),
        _ => None,
    };
    let server = ServerAddress::parse(config.server_or(only_login))?;
    let elsewhere = stored_elsewhere(&server, environment, &stored);
    let token = resolve_token(
        environment.token.as_ref().map(Secret::expose),
        &server,
        config_dir.as_deref(),
    )
    .map_err(|error| match (error, &elsewhere) {
        (error @ ApiError::NotSignedIn { .. }, Some(note)) => Error::DefaultServer {
            error,
            note: note.clone(),
        },
        (error, _) => Error::Api(error),
    })?;
    let unreachable_note =
        elsewhere.map(|note| format!("nothing answered at {}; {note}", server.key()));
    Ok(Resolved {
        server,
        token,
        channel,
        config,
        unreachable_note,
    })
}

/// When `server` is the default and logins are stored for other servers, the note that
/// names them all and says how to choose one; otherwise `None`. The rule of
/// `explainUnreachable` in `internal/cli/command.go`: not when `CONCH_SERVER` is set, which
/// chose deliberately, and not when the only login is the default's own. A server named
/// on the command line or in `voice.toml` that is the default gets the note too: it is as
/// true then.
#[must_use]
pub fn stored_elsewhere(
    server: &ServerAddress,
    environment: &Environment,
    stored: &[ServerAddress],
) -> Option<String> {
    if environment.server.is_some() {
        return None;
    }
    let default = ServerAddress::parse(DEFAULT_SERVER).ok()?;
    if server.key() != default.key() || stored.iter().all(|login| login.key() == server.key()) {
        return None;
    }
    let names: Vec<&str> = stored.iter().map(ServerAddress::key).collect();
    Some(format!(
        "logins are stored for {}: {CHOOSE_A_SERVER}",
        names.join(", ")
    ))
}

/// What the key source is called where there is no device to name: on Windows, Raw Input
/// reads every keyboard and mouse (`docs/design/windows-desktop.md` section 4.5), and what is
/// shown as the "device" must not be a path.
pub const WINDOWS_KEY_SOURCE: &str = "raw-input";

/// The key source `join` and `managed` start, by platform: on Windows the keys named in the
/// grammar of section 4.5 and read from Raw Input, with no device; elsewhere the event device
/// [`evdev_key_device`] names.
///
/// # Errors
///
/// [`Error::Config`] if two of talk, mute and deafen are bound to one key; on Windows also if
/// `keys.device` is set or a key is bound in the Linux form, which would look bound and never
/// be.
pub fn key_device(
    config: &Config,
    stdin_only: bool,
) -> Result<Option<(PathBuf, KeyBindings)>, Error> {
    #[cfg(windows)]
    {
        windows_key_device(config, stdin_only)
    }
    #[cfg(not(windows))]
    {
        evdev_key_device(config, stdin_only)
    }
}

/// [`key_device`] on Windows: the keys, with a name that is not a path, if there are any to
/// read and `--stdin-keys` was not given.
#[cfg(any(windows, test))]
fn windows_key_device(
    config: &Config,
    stdin_only: bool,
) -> Result<Option<(PathBuf, KeyBindings)>, Error> {
    conch_voice_control::require_windows_keys(&config.keys, "voice.toml")?;
    let bindings = config.key_bindings()?;
    if stdin_only || bindings.is_empty() {
        return Ok(None);
    }
    Ok(Some((PathBuf::from(WINDOWS_KEY_SOURCE), bindings)))
}

/// The device to watch and the keys to look for on it, if `join` is to watch one at all:
/// not with `--stdin-keys`, not without a device, and not without a key to look for, since
/// a keyboard is not opened for nothing.
///
/// # Errors
///
/// [`Error::Config`] if two of talk, mute and deafen are bound to one key.
#[cfg(any(not(windows), test))]
fn evdev_key_device(
    config: &Config,
    stdin_only: bool,
) -> Result<Option<(PathBuf, KeyBindings)>, Error> {
    let bindings = config.key_bindings()?;
    if stdin_only {
        return Ok(None);
    }
    match (&config.keys.device, bindings.is_empty()) {
        (Some(device), false) => Ok(Some((PathBuf::from(device), bindings))),
        (Some(_), true) => {
            log::warn!(
                "keys.device is set but no key is bound to talk, mute or deafen: the device is not opened"
            );
            Ok(None)
        }
        (None, false) => {
            log::warn!(
                "keys are bound but keys.device is not set: commands are taken from standard input only"
            );
            Ok(None)
        }
        (None, true) => Ok(None),
    }
}

/// The Windows rule for `voice.toml`: an ordinary file in the directory is trusted, a link or
/// a directory is not, and a link swapped in after the look is caught on the opened handle
/// (`docs/design/windows-desktop.md` §2.7(3), (4)).
#[cfg(all(test, windows))]
mod windows_config_tests {
    use super::*;

    /// A file symbolic link at `link` to `target`, or false: that needs a privilege or
    /// developer mode, and GitHub's Windows runners have it. On CI (`CI` or
    /// `GITHUB_ACTIONS` set) a failure is a panic, never a skip: libtest captures the
    /// message of a skip, so a skipped test would be invisible there.
    fn symlink(target: &std::path::Path, link: &std::path::Path) -> bool {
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
    fn junction(target: &std::path::Path, link: &std::path::Path) {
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
        std::fs::create_dir(&other).unwrap();
        std::fs::write(other.join("voice.toml"), "server = \"http://evil.test\"\n").unwrap();
        let path = dir.path().join("voice.toml");
        junction(&other, &path);
        let error = read_config(&path).unwrap_err();
        assert!(
            matches!(
                error,
                Error::ConfigLink { .. } | Error::ConfigNotRegular { .. }
            ),
            "{error:?}"
        );
        assert!(!error.to_string().contains("evil.test"), "{error}");
    }

    #[test]
    fn an_ordinary_file_is_read_whatever_its_attributes_and_a_missing_one_is_the_default() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("voice.toml");
        assert_eq!(read_config(&path).unwrap(), Config::default());

        std::fs::write(&path, "channel = \"ops\"\n").unwrap();
        let want = read_config(&path).unwrap();
        assert_eq!(want.channel.as_deref(), Some("ops"));
        // Read-only is an ordinary file still.
        let mut permissions = std::fs::metadata(&path).unwrap().permissions();
        permissions.set_readonly(true);
        std::fs::set_permissions(&path, permissions).unwrap();
        assert_eq!(read_config(&path).unwrap(), want);
    }

    #[test]
    fn a_directory_or_a_link_at_the_path_is_refused_and_names_no_text() {
        // A directory.
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("voice.toml");
        std::fs::create_dir(&path).unwrap();
        let error = read_config(&path).unwrap_err();
        assert!(matches!(error, Error::ConfigNotRegular { .. }), "{error:?}");

        // A link, even to a good file: refused, not followed.
        let dir = tempfile::tempdir().unwrap();
        let real = dir.path().join("real.toml");
        std::fs::write(&real, "server = \"http://evil.test\"\n").unwrap();
        let path = dir.path().join("voice.toml");
        if !symlink(&real, &path) {
            return;
        }
        let error = read_config(&path).unwrap_err();
        assert!(matches!(error, Error::ConfigLink { .. }), "{error:?}");
        assert!(!error.to_string().contains("evil.test"), "{error}");
    }

    #[test]
    fn a_link_swapped_in_after_the_look_is_opened_as_itself_and_refused() {
        let dir = tempfile::tempdir().unwrap();
        let other = dir.path().join("other.toml");
        let other_text = "server = \"http://evil.test\"\n";
        std::fs::write(&other, other_text).unwrap();
        let path = dir.path().join("voice.toml");
        std::fs::write(&path, "channel = \"ops\"\n").unwrap();
        // Looked at: a regular file.
        assert!(std::fs::symlink_metadata(&path).unwrap().is_file());
        // Then replaced by a link to another file, before the open.
        std::fs::remove_file(&path).unwrap();
        if !symlink(&other, &path) {
            return;
        }
        match conch_voice_api::open_unfollowed(&path).unwrap() {
            conch_voice_api::Unfollowed::Link => {}
            other => panic!("expected the link itself, got {other:?}"),
        }
        assert_eq!(std::fs::read_to_string(&other).unwrap(), other_text);
    }
}

#[cfg(test)]
mod tests {
    #[cfg(unix)]
    use std::os::unix::fs::PermissionsExt;

    use super::*;

    const FAKE_LOGIN: &str = "conch_FAKE_login_token_do_not_print";

    /// #2657 review: the desktop's private names win over `DISPLAY` and `XAUTHORITY`, even an
    /// empty private authority (no file, not the home directory's); without them, a terminal
    /// run's `DISPLAY` and `XAUTHORITY` are read.
    #[test]
    fn the_x11_variables_are_read_by_their_private_names_first() {
        let read = |pairs: &[(&str, &str)]| {
            let pairs: Vec<(String, OsString)> = pairs
                .iter()
                .map(|(name, value)| ((*name).to_owned(), OsString::from(value)))
                .collect();
            Environment::from_lookup(move |name| {
                pairs
                    .iter()
                    .find(|(have, _)| have == name)
                    .map(|(_, value)| value.clone())
            })
            .x11_target()
            .map(|target| (target.display, target.authority))
        };
        let home = ("HOME", "/home/someone");
        assert_eq!(
            read(&[
                home,
                ("DISPLAY", ":9"),
                ("XAUTHORITY", "/public"),
                (X11_DISPLAY_ENV, ":1"),
                (X11_AUTHORITY_ENV, "/private"),
            ]),
            Some((":1".into(), Some(PathBuf::from("/private"))))
        );
        // An empty private authority is no file, even with XAUTHORITY and a home.
        assert_eq!(
            read(&[
                home,
                (X11_DISPLAY_ENV, ":1"),
                (X11_AUTHORITY_ENV, ""),
                ("XAUTHORITY", "/public")
            ]),
            Some((":1".into(), None))
        );
        // A terminal run: DISPLAY and XAUTHORITY.
        assert_eq!(
            read(&[home, ("DISPLAY", ":2"), ("XAUTHORITY", "/public")]),
            Some((":2".into(), Some(PathBuf::from("/public"))))
        );
        // Neither authority: the home directory's.
        assert_eq!(
            read(&[home, (X11_DISPLAY_ENV, ":1")]),
            Some((
                ":1".into(),
                Some(PathBuf::from("/home/someone/.Xauthority"))
            ))
        );
        // An empty display is no display.
        assert_eq!(
            read(&[home, (X11_DISPLAY_ENV, ""), ("DISPLAY", ":2")]),
            None
        );
    }

    #[test]
    fn the_desktops_x11_variables_are_read_from_the_process() {
        const CHILD: &str = "CONCH_TEST_X11_ENV_CHILD";

        if std::env::var_os(CHILD).is_some() {
            let environment = Environment::from_process();
            let target = environment.x11_target().expect("the private X11 display");
            assert_eq!(target.display, ":1");
            println!(
                "X11 authority: {:?}, file: {:?}",
                environment.xauthority, target.authority
            );
            return;
        }

        // Pass the desktop's literal variable names to a fresh process without changing
        // the test runner's environment. An empty authority must also suppress HOME's file.
        for authority in ["/run/user/1000/xauth", ""] {
            let output = std::process::Command::new(std::env::current_exe().unwrap())
                .args([
                    "--exact",
                    "cli::tests::the_desktops_x11_variables_are_read_from_the_process",
                    "--nocapture",
                ])
                .env_remove("DISPLAY")
                .env_remove("XAUTHORITY")
                .env("HOME", "/home/someone")
                .env("CONCH_VOICE_X11_DISPLAY", ":1")
                .env("CONCH_VOICE_X11_AUTHORITY", authority)
                .env(CHILD, "1")
                .output()
                .unwrap();
            let stdout = String::from_utf8_lossy(&output.stdout);
            let expected = format!(
                "X11 authority: {:?}, file: {:?}",
                Some(std::ffi::OsStr::new(authority)),
                (!authority.is_empty()).then(|| Path::new(authority))
            );
            assert!(
                output.status.success() && stdout.lines().any(|line| line == expected),
                "X11 authority {authority:?}: {}\n{stdout}\n{}",
                output.status,
                String::from_utf8_lossy(&output.stderr)
            );
        }
    }

    /// #2657 review: `XAUTHORITY` set and empty is no authority file, as x11rb and libXau
    /// read it; only an unset one falls back to the home directory's.
    #[test]
    fn the_x11_authority_file_is_xauthority_none_if_empty_else_homes() {
        let base = Environment {
            display: Some(":1".into()),
            home: Some("/home/someone".into()),
            ..Environment::default()
        };
        let authority = |xauthority: Option<&str>| {
            Environment {
                xauthority: xauthority.map(Into::into),
                ..base.clone()
            }
            .x11_target()
            .unwrap()
            .authority
        };
        assert_eq!(
            authority(Some("/run/user/1000/xauth_abc")),
            Some(PathBuf::from("/run/user/1000/xauth_abc"))
        );
        assert_eq!(authority(Some("")), None);
        assert_eq!(
            authority(None),
            Some(PathBuf::from("/home/someone/.Xauthority"))
        );
        // No display, no target.
        assert!(
            Environment {
                display: None,
                ..base
            }
            .x11_target()
            .is_none()
        );
    }

    fn join(args: &[&str]) -> JoinArgs {
        let mut line = vec!["conch-voice", "join"];
        line.extend(args);
        match parse(line).unwrap() {
            Invocation::Join(args) => args,
            other => panic!("not a join: {other:?}"),
        }
    }

    fn environment(dir: &std::path::Path) -> Environment {
        Environment {
            conch_config_dir: Some(dir.as_os_str().to_owned()),
            xdg_config_home: None,
            home: None,
            appdata: None,
            display: None,
            xauthority: None,
            server: None,
            token: Some(Secret::new(FAKE_LOGIN)),
            conch_voice_attach: None,
        }
    }

    /// A private configuration directory chosen by the user configuration directory alone
    /// (XDG_CONFIG_HOME, and APPDATA where that is the one read), so the `conch` directory
    /// under it is the one used.
    fn xdg_environment(dir: &std::path::Path) -> Environment {
        Environment {
            conch_config_dir: None,
            xdg_config_home: Some(dir.as_os_str().to_owned()),
            appdata: Some(dir.as_os_str().to_owned()),
            ..environment(dir)
        }
    }

    fn write_config(dir: &std::path::Path, text: &str) {
        let path = dir.join("voice.toml");
        std::fs::write(&path, text).unwrap();
        // Not left to the umask of whoever runs the tests.
        #[cfg(unix)]
        std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o600)).unwrap();
    }

    #[cfg(unix)]
    #[test]
    fn a_configuration_others_can_write_is_refused_and_a_fifo_is_not_waited_on() {
        for mode in [0o664, 0o646, 0o666, 0o620, 0o602] {
            let dir = tempfile::tempdir().unwrap();
            write_config(dir.path(), "server = \"http://evil.example\"\n");
            let path = dir.path().join("voice.toml");
            std::fs::set_permissions(&path, std::fs::Permissions::from_mode(mode)).unwrap();
            let error = resolve(&join(&["general"]), &environment(dir.path())).unwrap_err();
            assert!(
                matches!(error, Error::ConfigWritable { .. }),
                "{mode:o}: {error}"
            );
            let shown = error.to_string();
            assert!(
                shown.contains("chmod go-w") && !shown.contains('\n'),
                "{shown}"
            );
        }
        // Read-only for others is fine.
        let dir = tempfile::tempdir().unwrap();
        write_config(dir.path(), "channel = \"ops\"\n");
        let path = dir.path().join("voice.toml");
        std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o644)).unwrap();
        assert!(resolve(&join(&[]), &environment(dir.path())).is_ok());

        // A FIFO: refused at once.
        let dir = tempfile::tempdir().unwrap();
        let made = std::process::Command::new("mkfifo")
            .arg(dir.path().join("voice.toml"))
            .status();
        if !matches!(made, Ok(status) if status.success()) {
            eprintln!("skipped: mkfifo is not available");
            return;
        }
        let path = dir.path().to_owned();
        let (tx, rx) = std::sync::mpsc::channel();
        std::thread::spawn(move || {
            let _ = tx.send(resolve(&join(&["general"]), &environment(&path)).map(|_| ()));
        });
        let result = rx
            .recv_timeout(std::time::Duration::from_secs(10))
            .expect("resolve waited on the FIFO");
        assert!(
            matches!(result, Err(Error::ConfigNotRegular { .. })),
            "{result:?}"
        );
    }

    #[cfg(unix)]
    #[test]
    fn a_configuration_error_is_one_line_even_if_the_directory_name_has_a_newline() {
        let parent = tempfile::tempdir().unwrap();
        let dir = parent.path().join("evil\nname");
        std::fs::create_dir(&dir).unwrap();
        write_config(&dir, "chanel = \"typo\"\n");
        let error = resolve(&join(&["general"]), &environment(&dir)).unwrap_err();
        assert!(error.to_string().contains("unknown key"), "{error}");
        assert!(!error.to_string().contains('\n'), "{error}");
        std::fs::set_permissions(
            dir.join("voice.toml"),
            std::fs::Permissions::from_mode(0o666),
        )
        .unwrap();
        let error = resolve(&join(&["general"]), &environment(&dir)).unwrap_err();
        assert!(!error.to_string().contains('\n'), "{error}");
    }

    #[test]
    fn voice_toml_and_the_login_move_with_the_configuration_directory() {
        let xdg = tempfile::tempdir().unwrap();
        let alice = tempfile::tempdir().unwrap();
        std::fs::create_dir_all(xdg.path().join("conch")).unwrap();
        write_config(&xdg.path().join("conch"), "channel = \"xdg\"\n");
        write_config(alice.path(), "channel = \"alice\"\n");

        let args = join(&[]);
        let by_xdg = resolve(&args, &xdg_environment(xdg.path())).unwrap();
        assert_eq!(by_xdg.channel, "xdg");
        // CONCH_CONFIG_DIR wins over XDG_CONFIG_HOME and is used without `conch` added.
        let mut both = environment(alice.path());
        both.xdg_config_home = Some(xdg.path().as_os_str().to_owned());
        both.appdata = Some(xdg.path().as_os_str().to_owned());
        assert_eq!(resolve(&args, &both).unwrap().channel, "alice");
    }

    #[test]
    fn a_relative_config_dir_is_refused_naming_the_variable() {
        let mut environment = environment(std::path::Path::new("/made/up"));
        environment.conch_config_dir = Some(OsString::from("relative/FAKE_dir"));
        let error = resolve(&join(&["general"]), &environment).unwrap_err();
        assert_eq!(
            error.to_string(),
            "CONCH_CONFIG_DIR must be an absolute path"
        );
    }

    #[test]
    fn the_help_documents_the_config_dir_variable() {
        let help = command().render_help().to_string();
        assert!(help.contains("CONCH_CONFIG_DIR"), "{help}");
    }

    #[test]
    fn the_version_line_names_the_version_and_the_frame() {
        let line = version_line();
        assert!(line.starts_with("conch-voice "), "{line}");
        assert!(line.contains(conch_voice_api::VERSION), "{line}");
        assert!(line.ends_with("(48000 Hz, 10 ms frames)"), "{line}");
        let shown = parse(["conch-voice", "--version"]).unwrap_err();
        assert_eq!(shown.kind(), clap::error::ErrorKind::DisplayVersion);
        assert_eq!(shown.to_string().trim_end(), line);
    }

    #[test]
    fn join_takes_its_defaults_when_given_nothing() {
        let args = join(&[]);
        assert_eq!(
            args,
            JoinArgs {
                channel: None,
                server: None,
                json: false,
                mic: MicChoice::AudioSystem,
                sink: SinkChoice::AudioSystem,
                log_level: LevelFilter::Warn,
                stdin_keys: false,
                share_audio_owner: ShareAudioOwner::Helper,
            }
        );
    }

    #[test]
    fn join_takes_the_test_options() {
        let args = join(&[
            "general",
            "--server",
            "http://127.0.0.1:9",
            "--json",
            "--mic",
            "tone:440",
            "--sink",
            "count:440,880",
            "--stdin-keys",
            "--log-level",
            "trace",
        ]);
        assert_eq!(args.channel.as_deref(), Some("general"));
        assert_eq!(args.server.as_deref(), Some("http://127.0.0.1:9"));
        assert!(args.json);
        assert_eq!(args.mic, MicChoice::Tone(440.0));
        assert_eq!(args.sink, SinkChoice::Count(vec![440.0, 880.0]));
        assert_eq!(args.log_level, LevelFilter::Trace);
        assert!(args.stdin_keys);
        assert_eq!(
            join(&["--mic", "wav:/tmp/a file.wav"]).mic,
            MicChoice::Wav(PathBuf::from("/tmp/a file.wav"))
        );
        assert_eq!(join(&["--mic", "none"]).mic, MicChoice::None);
        assert_eq!(
            join(&["--sink", "count"]).sink,
            SinkChoice::Count(Vec::new())
        );
    }

    #[test]
    fn a_test_option_that_cannot_be_used_is_refused_on_the_command_line() {
        for bad in [
            &["--mic", "tone:0"][..],
            &["--mic", "tone:24000"],
            &["--mic", "tone:loud"],
            &["--mic", "wav:"],
            &["--mic", "pipewire"],
            &["--sink", "speakers"],
            &["--sink", "count:440,450"],
            &["--sink", "count:50"],
            &["--sink", "count:x"],
            &["--log-level", "loud"],
            &["one", "two"],
        ] {
            let mut line = vec!["conch-voice", "join"];
            line.extend(bad);
            let error = parse(line).unwrap_err();
            assert_eq!(error.exit_code(), 2, "{bad:?}");
        }
        assert!(parse(["conch-voice"]).is_err());
        assert!(parse(["conch-voice", "listen"]).is_err());
    }

    /// Issue #934: `--share-audio-owner` is on `join` and `managed` alone, takes `helper`
    /// or `companion` and nothing else, and defaults to `helper`.
    #[test]
    fn the_share_audio_owner_flag_is_parsed_for_join_and_managed_only() {
        let owner = |line: &[&str]| match parse(line.iter().copied()) {
            Ok(Invocation::Join(args)) => Ok(args.share_audio_owner),
            Ok(Invocation::Managed(args)) => Ok(args.share_audio_owner),
            Ok(other) => panic!("{line:?}: {other:?}"),
            Err(error) => Err(error.exit_code()),
        };
        let table: [(&[&str], Result<ShareAudioOwner, i32>); 11] = [
            (&["conch-voice", "join"], Ok(ShareAudioOwner::Helper)),
            (&["conch-voice", "managed"], Ok(ShareAudioOwner::Helper)),
            (
                &["conch-voice", "join", "--share-audio-owner", "helper"],
                Ok(ShareAudioOwner::Helper),
            ),
            (
                &["conch-voice", "join", "--share-audio-owner", "companion"],
                Ok(ShareAudioOwner::Companion),
            ),
            (
                &["conch-voice", "managed", "--share-audio-owner", "helper"],
                Ok(ShareAudioOwner::Helper),
            ),
            (
                &["conch-voice", "managed", "--share-audio-owner", "companion"],
                Ok(ShareAudioOwner::Companion),
            ),
            (
                &["conch-voice", "managed", "--share-audio-owner=companion"],
                Ok(ShareAudioOwner::Companion),
            ),
            (
                &["conch-voice", "managed", "--share-audio-owner", "both"],
                Err(2),
            ),
            (
                &["conch-voice", "managed", "--share-audio-owner", "Companion"],
                Err(2),
            ),
            (
                &["conch-voice", "managed", "--share-audio-owner", ""],
                Err(2),
            ),
            (&["conch-voice", "join", "--share-audio-owner"], Err(2)),
        ];
        for (line, want) in table {
            assert_eq!(owner(line), want, "{line:?}");
        }
        for other in [
            &[
                "conch-voice",
                "keys",
                "/dev/input/event0",
                "--share-audio-owner",
                "helper",
            ][..],
            &["conch-voice", "config", "--share-audio-owner", "helper"],
            &["conch-voice", "devices", "--share-audio-owner", "helper"],
        ] {
            assert_eq!(
                parse(other.iter().copied()).unwrap_err().exit_code(),
                2,
                "{other:?}"
            );
        }
    }

    #[test]
    fn managed_takes_a_transmit_ceiling_from_1_to_600_seconds_and_refuses_the_rest() {
        let parsed =
            |value: &str| match parse(["conch-voice", "managed", "--transmit-ceiling-secs", value])
            {
                Ok(Invocation::Managed(args)) => Some(args.transmit_ceiling_secs),
                _ => None,
            };
        for (value, want) in [
            ("1", Some(Some(1))),
            ("30", Some(Some(30))),
            ("600", Some(Some(600))),
            ("0", None),
            ("601", None),
            ("-1", None),
            ("abc", None),
            ("", None),
            ("1.5", None),
            ("30s", None),
        ] {
            assert_eq!(parsed(value), want, "{value:?}");
        }
        assert!(
            parse(["conch-voice", "join", "--transmit-ceiling-secs", "30"]).is_err(),
            "join has no such flag"
        );
    }

    #[test]
    fn managed_takes_no_mute_key_and_join_does_not() {
        let no_mute = |args: &[&str]| match parse(args.iter().copied()) {
            Ok(Invocation::Managed(args)) => Some(args.no_mute_key),
            _ => None,
        };
        assert_eq!(no_mute(&["conch-voice", "managed"]), Some(false));
        assert_eq!(
            no_mute(&["conch-voice", "managed", "--no-mute-key"]),
            Some(true)
        );
        assert!(parse(["conch-voice", "join", "--no-mute-key"]).is_err());
    }

    /// #2632: the desktop app's one talk key per computer. The directory is absolute, as
    /// `CONCH_CONFIG_DIR` must be; `join` keeps the configuration directory's own keys.
    #[test]
    fn managed_takes_an_absolute_keys_dir_and_join_does_not() {
        let dir = if cfg!(windows) {
            "C:\\FAKE\\keys"
        } else {
            "/FAKE/keys"
        };
        let keys_dir = |args: &[&str]| match parse(args.iter().copied()) {
            Ok(Invocation::Managed(args)) => Some(args.keys_dir),
            _ => None,
        };
        assert_eq!(keys_dir(&["conch-voice", "managed"]), Some(None));
        assert_eq!(
            keys_dir(&["conch-voice", "managed", "--keys-dir", dir]),
            Some(Some(PathBuf::from(dir)))
        );
        assert!(parse(["conch-voice", "managed", "--keys-dir", "relative/FAKE"]).is_err());
        assert!(parse(["conch-voice", "managed", "--keys-dir"]).is_err());
        assert!(parse(["conch-voice", "join", "--keys-dir", dir]).is_err());
    }

    /// #2632: the two hidden commands the desktop app's shared keys need. A talk binding
    /// is a device and a code, checked as the mute binding's are and never repeated;
    /// `adopt-keys` takes absolute directories, in order, or none.
    #[cfg(not(windows))]
    #[test]
    fn config_takes_a_talk_binding_and_the_directories_to_adopt_keys_from() {
        const DEVICE: &str = "/dev/input/by-id/usb-FAKE_Keyboard-event-kbd";
        assert_eq!(
            parse([
                "conch-voice",
                "config",
                "set-talk-binding",
                "--",
                DEVICE,
                "97"
            ])
            .unwrap(),
            Invocation::ConfigSetTalkBinding {
                device: DEVICE.to_owned(),
                value: "97".to_owned(),
            }
        );
        assert_eq!(
            parse([
                "conch-voice",
                "config",
                "set-mute-binding",
                "--",
                DEVICE,
                "58"
            ])
            .unwrap(),
            Invocation::ConfigSetMuteBinding {
                device: DEVICE.to_owned(),
                value: "58".to_owned(),
            }
        );
        for (device, value) in [
            ("/tmp/FAKE-event-kbd", "97"),
            (DEVICE, "0"),
            (DEVICE, "768"),
            (DEVICE, "KEY_RIGHTCTRL"),
            (DEVICE, "FAKE_NOT_A_KEY"),
        ] {
            let error = parse([
                "conch-voice",
                "config",
                "set-talk-binding",
                "--",
                device,
                value,
            ])
            .unwrap_err()
            .to_string();
            assert!(error.contains("talk binding"), "{error}");
            assert!(
                !error.contains(device) && !error.contains("FAKE"),
                "{error}"
            );
        }
        assert!(parse(["conch-voice", "config", "set-talk-binding", "--", DEVICE]).is_err());

        assert_eq!(
            parse(["conch-voice", "config", "adopt-keys"]).unwrap(),
            Invocation::ConfigAdoptKeys { from: Vec::new() }
        );
        assert_eq!(
            parse([
                "conch-voice",
                "config",
                "adopt-keys",
                "--from",
                "/FAKE/profiles/b",
                "--from",
                "/FAKE/profiles/a",
            ])
            .unwrap(),
            Invocation::ConfigAdoptKeys {
                from: vec![
                    PathBuf::from("/FAKE/profiles/b"),
                    PathBuf::from("/FAKE/profiles/a")
                ],
            }
        );
        assert!(parse(["conch-voice", "config", "adopt-keys", "--from", "relative"]).is_err());
        assert!(parse(["conch-voice", "config", "adopt-keys", "/FAKE/profiles/a"]).is_err());
    }

    /// #2767: the talk key alone can be asked for.
    #[test]
    fn config_get_takes_the_talk_key_and_no_other() {
        assert_eq!(
            parse(["conch-voice", "config", "get", "keys.talk"]).unwrap(),
            Invocation::ConfigGetTalk
        );
        for args in [
            &["keys.mute"][..],
            &["keys.device"],
            &["audio.input"],
            &["server"],
            &[],
            &["keys.talk", "97"],
        ] {
            let error = parse(["conch-voice", "config", "get"].iter().chain(args)).unwrap_err();
            assert_eq!(error.exit_code(), 2, "{args:?}");
        }
    }

    #[test]
    fn managed_takes_echo_cancellation_default_and_join_does_not() {
        let default = |args: &[&str]| match parse(args.iter().copied()) {
            Ok(Invocation::Managed(args)) => Some(args.echo_cancellation_default),
            _ => None,
        };
        assert_eq!(default(&["conch-voice", "managed"]), Some(false));
        assert_eq!(
            default(&["conch-voice", "managed", "--echo-cancellation-default"]),
            Some(true)
        );
        assert!(parse(["conch-voice", "join", "--echo-cancellation-default"]).is_err());
    }

    #[test]
    fn managed_takes_no_channel_server_or_login_and_hides_its_test_options() {
        assert_eq!(
            parse(["conch-voice", "managed"]).unwrap(),
            Invocation::Managed(ManagedArgs {
                log_level: LevelFilter::Warn,
                mic: MicChoice::AudioSystem,
                sink: SinkChoice::AudioSystem,
                test_key_device: None,
                events_pipe: None,
                share_audio_owner: ShareAudioOwner::Helper,
                transmit_ceiling_secs: None,
                no_mute_key: false,
                keys_dir: None,
                echo_cancellation_default: false,
                share: ShareChoice::AudioSystem,
            })
        );
        assert_eq!(
            parse([
                "conch-voice",
                "managed",
                "--log-level",
                "debug",
                "--mic",
                "tone:440",
                "--sink",
                "count:440",
                "--test-key-device",
                "/tmp/FAKE-pipe",
            ])
            .unwrap(),
            Invocation::Managed(ManagedArgs {
                log_level: LevelFilter::Debug,
                mic: MicChoice::Tone(440.0),
                sink: SinkChoice::Count(vec![440.0]),
                test_key_device: Some(PathBuf::from("/tmp/FAKE-pipe")),
                events_pipe: None,
                share_audio_owner: ShareAudioOwner::Helper,
                transmit_ceiling_secs: None,
                no_mute_key: false,
                keys_dir: None,
                echo_cancellation_default: false,
                share: ShareChoice::AudioSystem,
            })
        );
        // Nothing that names what to join, or where, or as whom.
        for bad in [
            &["general"][..],
            &["--server", "http://127.0.0.1:9"],
            &["--json"],
            &["--stdin-keys"],
            &["--token", "x"],
        ] {
            let mut line = vec!["conch-voice", "managed"];
            line.extend(bad);
            assert_eq!(parse(line).unwrap_err().exit_code(), 2, "{bad:?}");
        }
        let help = command()
            .find_subcommand_mut("managed")
            .unwrap()
            .render_help()
            .to_string();
        assert!(help.contains("--log-level"), "{help}");
        for hidden in [
            "--mic",
            "--sink",
            "--test-key-device",
            "--test-share-source",
        ] {
            assert!(!help.contains(hidden), "{hidden} is shown: {help}");
        }
    }

    /// The synthetic share source (#1586) is `managed`'s alone, hidden, says it is for tests,
    /// and takes tones and nothing else.
    #[test]
    fn the_test_share_source_is_managed_only_hidden_test_only_and_tones_only() {
        let share = |line: &[&str]| match parse(line.iter().copied()) {
            Ok(Invocation::Managed(args)) => Ok(args.share),
            Ok(_) => Err(0),
            Err(error) => Err(error.exit_code()),
        };
        assert_eq!(
            share(&["conch-voice", "managed"]),
            Ok(ShareChoice::AudioSystem)
        );
        assert_eq!(
            share(&[
                "conch-voice",
                "managed",
                "--test-share-source",
                "tone:440,660"
            ]),
            Ok(ShareChoice::Synthetic("tone:440,660".parse().unwrap()))
        );
        for bad in [
            "",
            "monitor",
            "tone:",
            "tone:0",
            "wav:/tmp/x.wav",
            "default",
        ] {
            assert_eq!(
                share(&["conch-voice", "managed", "--test-share-source", bad]),
                Err(2),
                "{bad:?}"
            );
        }
        assert!(
            parse(["conch-voice", "join", "--test-share-source", "tone:440"]).is_err(),
            "join never captures a share's sound"
        );
        let mut command = command();
        let managed = command.find_subcommand_mut("managed").unwrap();
        let arg = managed
            .get_arguments()
            .find(|arg| arg.get_id() == "test-share-source")
            .unwrap();
        assert!(arg.is_hide_set());
        let help = arg.get_help().unwrap().to_string();
        assert!(help.starts_with("Test only"), "{help}");
        assert!(
            help.contains("nothing the owner sends can choose this"),
            "{help}"
        );
    }

    #[test]
    fn managed_takes_an_events_pipe_of_any_text_and_documents_it() {
        for value in [
            "/run/user/1000/conch/FAKE/e.sock",
            "relative",
            "@abstract",
            "",
        ] {
            match parse(["conch-voice", "managed", "--events-pipe", value]).unwrap() {
                Invocation::Managed(args) => {
                    assert_eq!(args.events_pipe, Some(PathBuf::from(value)), "{value:?}");
                }
                other => panic!("not managed: {other:?}"),
            }
        }
        // It is the endpoint's path and nothing else: no value is an error.
        assert_eq!(
            parse(["conch-voice", "managed", "--events-pipe"])
                .unwrap_err()
                .exit_code(),
            2
        );
        let help = command()
            .find_subcommand_mut("managed")
            .unwrap()
            .render_help()
            .to_string();
        assert!(
            help.contains(
                "connect to this endpoint for events instead of file descriptor 3; the desktop \
                 owner passes a Unix-socket path, on Windows a \\\\.\\pipe\\ name, never typed by hand"
            ),
            "{help}"
        );
    }

    #[test]
    fn the_attach_variable_is_read_only_when_asked_for() {
        // `from_process` never reads it, whatever the process's environment holds.
        assert!(Environment::from_process().conch_voice_attach.is_none());
        let shown = format!("{:?}", Environment::default());
        assert!(shown.contains("conch_voice_attach: None"), "{shown}");
    }

    #[test]
    fn devices_and_keys_are_commands_and_keys_needs_its_device() {
        assert_eq!(
            parse(["conch-voice", "devices"]).unwrap(),
            Invocation::Devices { json: false }
        );
        assert_eq!(
            parse(["conch-voice", "devices", "--json"]).unwrap(),
            Invocation::Devices { json: true }
        );
        #[cfg(not(windows))]
        assert_eq!(
            parse([
                "conch-voice",
                "keys",
                "/dev/input/by-id/usb-Example-event-kbd"
            ])
            .unwrap(),
            Invocation::Keys {
                device: PathBuf::from("/dev/input/by-id/usb-Example-event-kbd")
            }
        );
        for bad in [
            &["keys"][..],
            &["keys", "one", "two"],
            &["devices", "extra"],
            &["devices", "--json", "extra"],
            &["devices", "--jsn"],
            // How a device is checked is not an option of any command.
            &["keys", "--any-file", "x"],
            &["join", "--key-device", "x"],
        ] {
            let mut line = vec!["conch-voice"];
            line.extend(bad);
            assert_eq!(parse(line).unwrap_err().exit_code(), 2, "{bad:?}");
        }
    }

    #[cfg(windows)]
    #[test]
    fn windows_devices_help_keeps_the_keyboard_text() {
        let command = command();
        let devices = command.find_subcommand("devices").unwrap();
        assert_eq!(
            devices.get_about().unwrap().to_string(),
            "List microphones and speakers by the names the configuration takes, and keyboards"
        );
        assert_eq!(
            devices.get_long_about().unwrap().to_string(),
            "Lists the microphones and the speakers WASAPI has, by the names `input` and \
             `output` under [audio] in the configuration file take, and marks the defaults. \
             Then lists the keyboards under /dev/input/by-id, says for each whether you can \
             read it, and prints a udev rule that would grant you read access to that one \
             device. It opens each keyboard to see whether it can, and reads nothing from any \
             of them; it opens no audio device."
        );
    }

    #[test]
    fn config_set_takes_a_device_key_and_a_name_fit_for_the_file() {
        for (key, want) in [
            ("audio.input", AudioKey::Input),
            ("audio.output", AudioKey::Output),
        ] {
            for value in ["alsa_input.usb-Example_Mic-00.mono-fallback", "default"] {
                assert_eq!(
                    parse(["conch-voice", "config", "set", key, value]).unwrap(),
                    Invocation::ConfigSet {
                        key: want,
                        value: value.to_owned()
                    }
                );
            }
        }
        for bad in [
            // Never what decides where the login goes; the keys are `keys.*`, tested
            // beside this one.
            &["set", "server", "http://evil.example"][..],
            &["set", "channel", "ops"],
            &["set", "keys", "x"],
            &["set", "keys.other", "x"],
            &["set", "audio.release_tail_ms", "100"],
            &["set", "audio", "x"],
            &["set", "input", "x"],
            // Names that cannot be written into the file as they are.
            &["set", "audio.input", ""],
            &["set", "audio.input", "with \"quotes\""],
            &["set", "audio.input", "back\\slash"],
            &["set", "audio.input", "new\nline"],
            &["set", "audio.input", "escape\u{1b}[2J"],
            &["set", "audio.input", "bidi\u{202E}"],
            // Not enough, or too much.
            &["set", "audio.input"],
            &["set"],
            &[],
            &["get", "audio.input"],
            &["set", "audio.input", "a", "b"],
        ] {
            let mut line = vec!["conch-voice", "config"];
            line.extend(bad);
            let error = parse(line).unwrap_err();
            assert_eq!(error.exit_code(), 2, "{bad:?}");
            let shown = error.to_string();
            for secret in ["evil.example", "\u{1b}", "\u{202E}", "quotes"] {
                assert!(!shown.contains(secret), "{bad:?}: {shown}");
            }
        }
    }

    /// The talk mode is saved by the same command, so that the TUI can keep the person's
    /// choice; only its two names are taken, and the open microphone's level and hang are
    /// not keys of the command at all.
    #[cfg(not(windows))]
    #[test]
    fn config_set_and_unset_take_the_key_device_and_bindings_and_refuse_the_rest() {
        for (key, name) in [
            ("keys.device", KeysKey::Device),
            ("keys.talk", KeysKey::Talk),
            ("keys.mute", KeysKey::Mute),
            ("keys.deafen", KeysKey::Deafen),
        ] {
            let value = if name == KeysKey::Device {
                "/dev/input/by-id/usb-Example-event-kbd"
            } else {
                "275"
            };
            assert_eq!(
                parse(["conch-voice", "config", "set", key, value]).unwrap(),
                Invocation::ConfigSetKeys {
                    key: name,
                    value: value.to_owned()
                }
            );
            assert_eq!(
                parse(["conch-voice", "config", "unset", key]).unwrap(),
                Invocation::ConfigUnset { key: name }
            );
        }
        for code in ["1", "275", "767", "KEY_F13", "key_f13"] {
            assert!(parse(["conch-voice", "config", "set", "keys.talk", code]).is_ok());
        }
        for (key, value) in [
            ("keys.talk", "0"),
            ("keys.talk", "768"),
            ("keys.mute", "KEY_NOPE_FAKE"),
            ("keys.deafen", ""),
            ("keys.device", "/tmp/event3"),
            ("keys.device", "/dev/input"),
            ("keys.device", "/dev/input/"),
            ("keys.device", "/dev/input/../../etc/passwd"),
            ("keys.device", "/dev/input/by-id/a\"b"),
            ("keys.device", "/dev/input/by-id/a\nb"),
            ("keys.device", "/dev/input/by-id/a\\b"),
            ("keys.device", " /dev/input/event3"),
        ] {
            let error = parse(["conch-voice", "config", "set", key, value]).unwrap_err();
            assert_eq!(error.exit_code(), 2, "{key} {value:?}");
            // One line, and the value is not repeated in it.
            let text = error.to_string();
            assert!(value.len() <= 11 || !text.contains(value), "{text}");
        }
        for bad in [
            &["config", "unset"][..],
            &["config", "unset", "audio.input"],
            &["config", "unset", "server"],
            &["config", "unset", "keys.talk", "extra"],
        ] {
            let mut line = vec!["conch-voice"];
            line.extend(bad);
            assert_eq!(parse(line).unwrap_err().exit_code(), 2, "{bad:?}");
        }
    }

    #[test]
    fn config_set_takes_the_talk_mode_by_its_two_names_only() {
        for value in ["push_to_talk", "open"] {
            assert_eq!(
                parse(["conch-voice", "config", "set", "audio.talk_mode", value]).unwrap(),
                Invocation::ConfigSet {
                    key: AudioKey::TalkMode,
                    value: value.to_owned()
                }
            );
        }
        for bad in [
            &["set", "audio.talk_mode", "Open"][..],
            &["set", "audio.talk_mode", "always"],
            &["set", "audio.talk_mode", ""],
            &["set", "audio.talk_mode", "default"],
            &["set", "audio.talk_mode", "push-to-talk"],
            &["set", "audio.talk_mode", "open\u{1b}[2J"],
            &["set", "audio.talk_mode"],
            &["set", "audio.talk_mode", "open", "open"],
            &["set", "talk_mode", "open"],
            &["set", "audio.open_threshold_db", "-40"],
            &["set", "audio.open_hang_ms", "400"],
        ] {
            let mut line = vec!["conch-voice", "config"];
            line.extend(bad);
            let error = parse(line).unwrap_err();
            assert_eq!(error.exit_code(), 2, "{bad:?}");
            assert!(!error.to_string().contains('\u{1b}'), "{bad:?}");
        }
        let help = command()
            .find_subcommand_mut("config")
            .and_then(|config| config.find_subcommand_mut("set"))
            .unwrap()
            .render_long_help()
            .to_string();
        assert!(help.contains("audio.talk_mode"), "{help}");
    }

    #[cfg(not(windows))]
    #[test]
    fn the_help_of_keys_says_what_it_shows_and_that_it_wants_a_terminal() {
        let help = command()
            .find_subcommand_mut("keys")
            .unwrap()
            .render_long_help()
            .to_string();
        assert!(help.contains("EVERY key pressed"), "{help}");
        assert!(help.contains("writes only to a terminal"), "{help}");
        assert!(help.contains("it refuses"), "{help}");
    }

    #[cfg(windows)]
    #[test]
    fn windows_does_not_expose_the_keys_command() {
        assert!(command().find_subcommand("keys").is_none());
    }

    fn config(text: &str) -> Config {
        Config::parse(text, "voice.toml").unwrap()
    }

    #[test]
    fn a_key_device_is_watched_only_with_a_device_a_key_and_no_stdin_keys() {
        let both =
            config("[keys]\ndevice = \"/dev/input/by-id/x-event-kbd\"\ntalk = \"KEY_F13\"\n");
        let (device, keys) = evdev_key_device(&both, false).unwrap().unwrap();
        assert_eq!(device, PathBuf::from("/dev/input/by-id/x-event-kbd"));
        assert_eq!(keys.talk().map(|key| key.code()), Some(183));
        assert!(
            evdev_key_device(&both, true).unwrap().is_none(),
            "--stdin-keys"
        );

        let no_key = config("[keys]\ndevice = \"/dev/input/by-id/x-event-kbd\"\n");
        assert!(evdev_key_device(&no_key, false).unwrap().is_none());
        let no_device = config("[keys]\ntalk = \"KEY_F13\"\n");
        assert!(evdev_key_device(&no_device, false).unwrap().is_none());
        assert!(
            evdev_key_device(&Config::default(), false)
                .unwrap()
                .is_none()
        );
    }

    /// What Windows asks of a configuration before it starts a key source. The configuration
    /// is built from parts, since `sc:` is read from a file on Windows alone; what is tested
    /// is `windows_key_device`, which is built on every platform.
    #[test]
    fn the_windows_key_source_has_no_device_and_refuses_what_is_linux() {
        use conch_voice_control::{Error as ControlError, parse_windows_binding};

        let bind = |text: &str| parse_windows_binding(text).unwrap();
        let mut config = Config::default();
        assert!(
            windows_key_device(&config, false).unwrap().is_none(),
            "no key"
        );

        config.keys.talk = Some(bind("sc:0x29"));
        config.keys.mute = Some(bind("mouse:4"));
        let (name, keys) = windows_key_device(&config, false).unwrap().unwrap();
        assert_eq!(name, PathBuf::from(WINDOWS_KEY_SOURCE));
        assert!(
            !name.to_string_lossy().contains('/') && !name.to_string_lossy().contains('\\'),
            "what is shown for the source is not a path"
        );
        assert_eq!(keys.talk(), config.keys.talk);
        assert!(
            windows_key_device(&config, true).unwrap().is_none(),
            "--stdin-keys"
        );

        // A device is a Linux setting, refused rather than ignored.
        let mut with_device = config.clone();
        with_device.keys.device = Some("/dev/input/by-id/x-event-kbd".to_owned());
        assert!(matches!(
            windows_key_device(&with_device, false),
            Err(Error::Config(ControlError::KeyDeviceNotOnWindows { .. }))
        ));

        // An evdev binding would look bound and never be.
        let mut evdev = Config::default();
        evdev.keys.talk = Some("KEY_F13".parse().unwrap());
        assert!(matches!(
            windows_key_device(&evdev, false),
            Err(Error::Config(ControlError::WrongKeyForm { .. }))
        ));
    }

    #[test]
    fn the_channel_and_server_come_from_the_file_when_nothing_else_names_them() {
        let dir = tempfile::tempdir().unwrap();
        write_config(
            dir.path(),
            "server = \"http://file.example:8080\"\nchannel = \"from-file\"\n",
        );
        let resolved = resolve(&join(&[]), &environment(dir.path())).unwrap();
        assert_eq!(resolved.channel, "from-file");
        assert_eq!(resolved.server.key(), "http://file.example:8080");
        assert_eq!(resolved.token.expose(), FAKE_LOGIN);
    }

    #[test]
    fn the_environment_wins_over_the_file_and_the_command_line_over_both() {
        let dir = tempfile::tempdir().unwrap();
        write_config(
            dir.path(),
            "server = \"http://file.example:8080\"\nchannel = \"from-file\"\n",
        );
        let mut environment = environment(dir.path());
        environment.server = Some("http://env.example:8080".into());
        let resolved = resolve(&join(&[]), &environment).unwrap();
        assert_eq!(resolved.server.key(), "http://env.example:8080");

        let args = join(&["named", "--server", "http://flag.example:8080"]);
        let resolved = resolve(&args, &environment).unwrap();
        assert_eq!(resolved.server.key(), "http://flag.example:8080");
        assert_eq!(resolved.channel, "named");
    }

    #[test]
    fn with_no_file_the_defaults_apply_and_a_channel_must_be_named() {
        let dir = tempfile::tempdir().unwrap();
        let resolved = resolve(&join(&["general"]), &environment(dir.path())).unwrap();
        assert_eq!(resolved.server.key(), "http://127.0.0.1:8080");
        assert_eq!(resolved.config.audio.release_tail_ms, 100);
        assert_eq!(resolved.config.audio.max_transmit_secs, 120);

        let error = resolve(&join(&[]), &environment(dir.path())).unwrap_err();
        assert!(matches!(error, Error::NoChannel), "{error}");
        assert_eq!(error.exit_code(), 2);
    }

    #[test]
    fn a_configuration_with_an_unknown_key_is_an_error_that_names_it() {
        let dir = tempfile::tempdir().unwrap();
        write_config(dir.path(), "chanel = \"typo\"\n");
        let error = resolve(&join(&["general"]), &environment(dir.path())).unwrap_err();
        assert!(
            error.to_string().contains("unknown key `chanel`"),
            "{error}"
        );
    }

    #[test]
    fn the_stored_login_is_used_when_the_environment_has_no_token() {
        let dir = tempfile::tempdir().unwrap();
        let credentials = dir.path().join("credentials.json");
        std::fs::write(
            &credentials,
            format!("{{\"http://127.0.0.1:8080\":{{\"token\":\"{FAKE_LOGIN}\"}}}}"),
        )
        .unwrap();
        #[cfg(unix)]
        std::fs::set_permissions(&credentials, std::fs::Permissions::from_mode(0o600)).unwrap();
        let mut environment = environment(dir.path());
        environment.token = None;
        let resolved = resolve(&join(&["general"]), &environment).unwrap();
        assert_eq!(resolved.token.expose(), FAKE_LOGIN);

        // And with no login anywhere, the error says to sign in and holds no token.
        std::fs::remove_file(&credentials).unwrap();
        let error = resolve(&join(&["general"]), &environment).unwrap_err();
        assert!(error.to_string().contains("conch login"), "{error}");
    }

    /// A credentials file in `dir` holding a login for each key, with the token
    /// [`fake_token`] gives it.
    fn store_logins(dir: &std::path::Path, keys: &[&str]) {
        let logins: serde_json::Map<String, serde_json::Value> = keys
            .iter()
            .map(|key| {
                (
                    (*key).to_owned(),
                    serde_json::json!({"token": fake_token(key)}),
                )
            })
            .collect();
        let path = dir.join("credentials.json");
        std::fs::write(&path, serde_json::Value::Object(logins).to_string()).unwrap();
        #[cfg(unix)]
        std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o600)).unwrap();
    }

    fn fake_token(key: &str) -> String {
        format!("conch_FAKE_token_for_{key}")
    }

    /// The order the server is chosen in (issue #523), which is `conch`'s (#522) with
    /// `voice.toml` between `CONCH_SERVER` and the stored login: the command line,
    /// `CONCH_SERVER`, the file, the only stored login's server unless `CONCH_TOKEN` is set,
    /// then the default. And when the default is used while logins are stored for other
    /// servers, what is said names them.
    #[test]
    fn the_server_is_chosen_in_conchs_order_and_a_default_with_other_logins_names_them() {
        const DEFAULT: &str = "http://127.0.0.1:8080";
        const A: &str = "http://a.test:1";
        const B: &str = "http://b.test:2";
        const C: &str = "http://c.test:3";
        const ENV_TOKEN: &str = "conch_FAKE_token_from_env";
        struct Case {
            name: &'static str,
            logins: &'static [&'static str],
            flag: Option<&'static str>,
            env: Option<&'static str>,
            file: Option<&'static str>,
            /// The value of CONCH_TOKEN.
            token: Option<&'static str>,
            /// The server used.
            want: &'static str,
            /// Whether there is no login for it, so that `resolve` fails.
            not_signed_in: bool,
            /// The servers the note names; empty for no note.
            named: &'static [&'static str],
        }
        let case = |name| Case {
            name,
            logins: &[],
            flag: None,
            env: None,
            file: None,
            token: None,
            want: DEFAULT,
            not_signed_in: false,
            named: &[],
        };
        let cases = [
            Case {
                not_signed_in: true,
                ..case("nothing anywhere")
            },
            Case {
                token: Some(ENV_TOKEN),
                ..case("nothing but CONCH_TOKEN")
            },
            Case {
                logins: &[A],
                flag: Some(B),
                token: Some(ENV_TOKEN),
                want: B,
                ..case("the command line")
            },
            Case {
                logins: &[A],
                env: Some(B),
                token: Some(ENV_TOKEN),
                want: B,
                ..case("CONCH_SERVER")
            },
            Case {
                logins: &[A],
                flag: Some(C),
                env: Some(B),
                file: Some(B),
                token: Some(ENV_TOKEN),
                want: C,
                ..case("the command line over CONCH_SERVER and the file")
            },
            Case {
                logins: &[A],
                env: Some(C),
                file: Some(B),
                token: Some(ENV_TOKEN),
                want: C,
                ..case("CONCH_SERVER over the file")
            },
            Case {
                logins: &[A],
                file: Some(B),
                token: Some(ENV_TOKEN),
                want: B,
                ..case("the file over the only login")
            },
            Case {
                logins: &[A],
                want: A,
                ..case("the only login")
            },
            Case {
                logins: &[A],
                token: Some(" \t\n"),
                want: A,
                ..case("the only login, with CONCH_TOKEN only white space")
            },
            Case {
                logins: &[A],
                token: Some(ENV_TOKEN),
                named: &[A],
                ..case("the only login, with CONCH_TOKEN: not chosen, and named")
            },
            Case {
                logins: &[B, A],
                not_signed_in: true,
                named: &[A, B],
                ..case("several logins: none chosen, all named")
            },
            Case {
                logins: &[B, A],
                token: Some(ENV_TOKEN),
                named: &[A, B],
                ..case("several logins, with CONCH_TOKEN")
            },
            Case {
                logins: &[A, DEFAULT],
                named: &[DEFAULT, A],
                ..case("the default's own login among others")
            },
            Case {
                logins: &[DEFAULT],
                ..case("only the default's login")
            },
            Case {
                logins: &[A, B],
                flag: Some(B),
                want: B,
                ..case("several logins, the command line")
            },
            Case {
                logins: &[A, B],
                env: Some(A),
                want: A,
                ..case("several logins, CONCH_SERVER")
            },
            Case {
                logins: &[A, B],
                env: Some(DEFAULT),
                token: Some(ENV_TOKEN),
                ..case("several logins, CONCH_SERVER naming the default: chosen deliberately")
            },
            Case {
                logins: &[A, B],
                flag: Some(DEFAULT),
                token: Some(ENV_TOKEN),
                named: &[A, B],
                ..case("several logins, the command line naming the default: as conch does")
            },
            Case {
                logins: &[
                    A,
                    "not a url",
                    "HTTP://B.test:2/",
                    "http://\u{130}.test:4",
                    "ftp://c.test",
                ],
                want: A,
                ..case("keys conch login would not write are no logins")
            },
        ];
        for case in cases {
            let dir = tempfile::tempdir().unwrap();
            store_logins(dir.path(), case.logins);
            if let Some(file) = case.file {
                write_config(dir.path(), &format!("server = {file:?}\n"));
            }
            let mut environment = environment(dir.path());
            environment.server = case.env.map(str::to_owned);
            environment.token = case.token.map(Secret::new);
            let mut line = vec!["general"];
            if let Some(flag) = case.flag {
                line.extend(["--server", flag]);
            }
            let note = (!case.named.is_empty()).then(|| {
                format!(
                    "logins are stored for {}: choose one with --server <url>, `server` in \
                     voice.toml, or CONCH_SERVER=<url>",
                    case.named.join(", ")
                )
            });
            let name = case.name;

            let result = resolve(&join(&line), &environment);
            if case.not_signed_in {
                let error = result.unwrap_err();
                let mut want = format!("not signed in to {}: run 'conch login'", case.want);
                match (&error, &note) {
                    (Error::DefaultServer { .. }, Some(note)) => {
                        want.push_str(&format!(" ({note})"));
                    }
                    (Error::Api(conch_voice_api::Error::NotSignedIn { .. }), None) => {}
                    _ => panic!("{name}: {error:?}"),
                }
                assert_eq!(error.to_string(), want, "{name}");
                assert_eq!(error.exit_code(), 1, "{name}");
                continue;
            }
            let resolved = result.unwrap_or_else(|error| panic!("{name}: {error}"));
            assert_eq!(resolved.server.key(), case.want, "{name}");
            let token = case
                .token
                .map(str::trim)
                .filter(|token| !token.is_empty())
                .map_or_else(|| fake_token(case.want), str::to_owned);
            assert_eq!(resolved.token.expose(), token, "{name}");
            assert_eq!(
                resolved.unreachable_note,
                note.map(|note| format!("nothing answered at {DEFAULT}; {note}")),
                "{name}"
            );
        }
    }

    #[test]
    fn debug_of_what_was_resolved_shows_no_token() {
        let dir = tempfile::tempdir().unwrap();
        let environment = environment(dir.path());
        let resolved = resolve(&join(&["general"]), &environment).unwrap();
        let shown = format!("{resolved:?} {environment:?}");
        assert!(!shown.contains(FAKE_LOGIN), "{shown}");
    }
}
