//! `conch-voice`: the Conch voice client (ADR-006). This library is the whole of the
//! binary but its `main`, so that all of it can be tested.
//!
//! Input: the command line; the configuration file `voice.toml` in the configuration directory (`$CONCH_CONFIG_DIR`, else
//! `$XDG_CONFIG_HOME/conch`);
//! `CONCH_SERVER` and `CONCH_TOKEN`, or the login `conch login` stored; `conchd`'s answers
//! (voice sessions, the presence socket); the audio and events of the channel's LiveKit
//! room; the microphone PipeWire has, or the one `audio.input` names, captured only while a
//! session that may publish is joined ([`audio`]); the configured keyboard's event device, for the talk, mute and deafen keys and
//! nothing else ([`keydev`]), or on Linux, when that device cannot be opened, the same keys
//! as XWayland's raw input events on `DISPLAY` (`keys_x11`); and standard input, one command per line, `down`, `up`,
//! `mute`, `deafen`, `quit`, where the end of input counts as `up`, and then as `quit`
//! unless a key device is watched. With `talk_mode = "open"` the microphone's own sound
//! opens the transmit gate instead of the talk key, and `down`, `up` and the talk key do
//! nothing.
//!
//! Output: on standard output, plain lines or, with `--json`, one JSON object per line
//! ([`output`] documents the fields; a reader must skip any line that does not begin with
//! `{`, because libwebrtc prints one of its own on a machine with an NVIDIA GPU). On
//! standard error, log records and the one line that says why the client stopped. To
//! `conchd`, a transmit report for each press and release, or in open mode for each
//! opening and its end. To LiveKit, a microphone track
//! that carries audio only while the transmit gate is open. To the output PipeWire has, or
//! the one `audio.output` names, the mix of what the channel's speakers say ([`audio`]). No join token, room name or
//! login token is in anything this program writes, and nothing it does waits for what it
//! writes to be read. For `config set`, `voice.toml` with one `[audio]` device, the
//! talk mode, the key device or a binding changed or removed and nothing else ([`config_cmd`]): the one file this program writes.
//!
//! `conch-voice managed` is the same client run for the TUI or desktop app ([`managed`]): its
//! input is also its owner's commands on standard input, and the end of that input; its
//! output is one JSON event per line on Linux's inherited file descriptor 3 or the
//! endpoint named by `--events-pipe` (required on macOS and Windows). Its channel, server
//! and login come from its owner's start.
//!
//! The desktop's input-only `watch-mute-key` command reads the configured mute binding
//! and sends its presses to main while the owner's stdin pipe is open.
//!
//! A desktop owner speaking `conch.voice_control.v3` can also ask for the sound of its
//! screen share (#1586, `docs/design/linux-share-audio.md`; [`share_audio`]): the input is
//! then also, on Linux, the other applications' playback streams PipeWire lists, each
//! captured by its serial and never a sink's monitor, with this process's own playback and
//! the Conch process tree (read from `/proc`) left out ([`share_eligibility`],
//! [`share_capture`]); the output is also a second LiveKit track of this participant, source
//! `ScreenshareAudio`, carrying their stereo mix, with a mute of its own; and it owns those
//! captures, the mix and that track from the owner's command until a stop, the end of the
//! connection or the end of the session. None of it touches the microphone, its mute or the
//! transmit gate. Elsewhere than Linux the request is answered `unsupported`.
//!
//! Owns: the connection to the channel or private call room during a session; the
//! process's logger ([`logger`]); and the tasks that hold the transmit gate ([`transmit`]),
//! the mix ([`receive`]), the report queue ([`reports`]) and the presence socket
//! ([`presence`]); with `audio.echo_cancellation` on, the SDK's echo canceller, which the
//! transmit task owns and runs each captured frame through before the gate, given what the
//! speakers played through a queue the mix task never waits on, and which opens no device
//! and sends nothing ([`echo`]); the connection to PipeWire and the microphone and speaker streams
//! opened through it ([`audio`]), the microphone's from the moment a session first allows
//! publishing until the session ends, the speakers' for the whole session. A switch of
//! either to another device inside the session closes the old stream and opens one for the
//! new device, and never falls back to a third. It keeps no file, and writes one only for
//! `config set`: `voice.toml`. It keeps no token to use again: a join token goes to
//! the SDK for the one join it was issued for, and the only copies held here are the
//! scrubber's ([`secrets`]), which are compared with text about to be written and nothing
//! else.
//!
//! Audio is PipeWire's on Linux and WASAPI's on Windows: the default microphone and output, or
//! the ones `[audio]` in the configuration names. `join`'s test options replace them with a tone or a WAV file and a
//! sink that counts, and nothing else does: a test that does not name them is a test that
//! needs PipeWire.
//!
//! - [`audio`]: the microphone and speakers, over `dmn-audio`'s PipeWire streams, or on
//!   Windows over WASAPI through the `wasapi` crate.
//! - [`session`]: the loop that decides everything, written against the traits in [`sdk`].
//! - [`standing`]: whether this is still the device its person is in voice on, by `conchd`'s
//!   word.
//! - [`managed`]: `conch-voice managed`, the helper the TUI and desktop app start and drive.
//! - [`echo_measurement`]: echo levels from a known sweep and synthetic or captured frames.
//! - [`share_audio`], [`share_capture`] and [`share_eligibility`]: the sound of a v3 owner's
//!   screen share: its state and track, its captures and mix, and what is left out of them.
//! - [`quality`]: packets lost, jitter and round trip of each person, for a managed owner's
//!   diagnostics.
//! - [`livekit`]: those traits over LiveKit's SDK, kept thin.
//! - [`signalling`]: the SDK's signalling socket, kept open until Leave has arrived.
//! - [`secrets`] and [`logger`]: what keeps tokens and room names out of the output.
//! - [`lines`]: the queue every line passes on its way to standard output or standard
//!   error, so that a reader who stops reading stops nothing.
//! - [`cli`]: the command line and the layers of configuration. [`config_cmd`]: `config
//!   set`, which saves a device in `voice.toml`.
//! - [`keydev`]: the key device's watcher. [`keys`] and [`devices`]: the two commands that
//!   help set it up. [`status`]: the status redrawn in place on a terminal.
//!
//! Design: `docs/design/conch-voice.md` §3, §5 to §8.

// CLAUDE.md: no unwrap/expect outside tests and main.
#![cfg_attr(test, allow(clippy::unwrap_used, clippy::expect_used))]

pub mod audio;
pub mod channel;
pub mod cli;
pub mod config_cmd;
pub mod devices;
pub mod echo;
pub mod echo_measurement;
pub mod error;
pub mod input;
pub mod keydev;
pub mod keys;
#[cfg(any(windows, test))]
pub(crate) mod keys_windows;
#[cfg(target_os = "linux")]
pub mod keys_x11;
pub mod lines;
pub mod livekit;
pub mod logger;
pub mod managed;
pub mod output;
pub mod pace;
pub mod presence;
pub mod quality;
pub mod receive;
pub mod reports;
pub mod sdk;
pub mod secrets;
pub mod session;
pub mod share_audio;
pub mod share_capture;
pub mod share_eligibility;
pub mod share_match;
pub mod signalling;
pub mod standing;
pub mod status;
pub mod stops;
pub mod transmit;

use std::io::{IsTerminal, Read, Write};
use std::path::Path;
use std::sync::Arc;
use std::time::Duration;

use conch_voice_audio::{CountingSink, ToneSource, WavSource};
use tokio::sync::mpsc;

use crate::audio::AudioSystem;
use crate::cli::{
    Environment, JoinArgs, ManagedArgs, MicChoice, Resolved, ShareChoice, SinkChoice,
    TONE_AMPLITUDE,
};
pub use crate::error::Error;
use crate::input::AtEnd;
use crate::keydev::{DeviceRule, KeyTimings};
pub use crate::lines::LAST_WORDS_LIMIT;
use crate::livekit::LiveKit;
use crate::logger::RECORD_CHARS;
use crate::output::Output;
use crate::receive::BoxedSink;
use crate::secrets::Scrubber;
use crate::session::{
    Conchd, OpenMic, OpenSink, REPORT_TIMEOUT, REQUEST_TIMEOUT, Settings, Timings,
};
use crate::transmit::BoxedMic;

/// What opens the microphone `--mic` chose, by the name it is given (`audio.input` first,
/// then whatever a switch names; `None` for the audio system's default). Nothing is opened until this
/// is called, which is first when a session first allows publishing: a client that may only
/// listen never captures. `audio` is the connection, if the choice needs one. The test
/// choices, a tone, a WAV file or none, take no name and open the same each time.
pub(crate) fn mic_opener(choice: MicChoice, audio: Option<AudioSystem>) -> OpenMic {
    Box::new(move |name| {
        Ok(match &choice {
            MicChoice::AudioSystem => match &audio {
                Some(audio) => Some(Box::new(audio.microphone(name)?) as BoxedMic),
                None => None,
            },
            MicChoice::None => None,
            MicChoice::Tone(hz) => {
                Some(Box::new(ToneSource::new(*hz, TONE_AMPLITUDE)?) as BoxedMic)
            }
            MicChoice::Wav(path) => Some(Box::new(WavSource::open(path)?) as BoxedMic),
        })
    })
}

/// Where a managed helper captures a screen share's sound from, as `--test-share-source`
/// chose: the synthetic applications, or the platform's captures, on the connection the
/// microphone and the speakers use if there is one. Only Linux has captures; elsewhere a
/// request is answered `unsupported`. Nothing is opened or captured here.
pub(crate) fn share_source(
    choice: &ShareChoice,
    audio: Option<&AudioSystem>,
) -> share_capture::ShareSource {
    match choice {
        ShareChoice::Synthetic(spec) => share_capture::synthetic_source(spec),
        ShareChoice::AudioSystem => platform_share_source(audio),
    }
}

#[cfg(target_os = "linux")]
fn platform_share_source(audio: Option<&AudioSystem>) -> share_capture::ShareSource {
    match audio {
        Some(audio) => audio.share_source(),
        None => share_capture::linux::pipewire_source(None),
    }
}

#[cfg(not(target_os = "linux"))]
fn platform_share_source(_audio: Option<&AudioSystem>) -> share_capture::ShareSource {
    share_capture::ShareSource::Unsupported
}

/// What opens the speakers `--sink` chose, by the name it is given (`audio.output` when the
/// session starts, then whatever a switch names; `None` for the audio system's default). The
/// counting sink takes no name.
pub(crate) fn sink_opener(choice: SinkChoice, audio: Option<AudioSystem>) -> OpenSink {
    Box::new(move |name| {
        Ok(match (&choice, &audio) {
            (SinkChoice::Count(tones), _) => Box::new(CountingSink::new(tones)?) as BoxedSink,
            (SinkChoice::AudioSystem, Some(audio)) => Box::new(audio.speakers(name)?),
            // Not reached: `join` connects whenever either choice is the audio system.
            (SinkChoice::AudioSystem, None) => Box::new(CountingSink::new(&[])?),
        })
    })
}

/// Resolves the configuration and the login, and makes the clients of `conchd`. The login
/// token is registered with the scrubber here, before anything is done with it: the SDK
/// never sees it, but `conchd`'s answers, or those of a proxy in front of it, are shown in
/// the status, and what answers a request can repeat what the request carried.
fn sign_in(
    args: &JoinArgs,
    environment: &Environment,
    scrubber: &Scrubber,
) -> Result<(Resolved, Conchd), Error> {
    let resolved = cli::resolve(args, environment)?;
    scrubber.always(&resolved.token);
    let conchd = Conchd::new(
        &resolved.server,
        &resolved.token,
        REQUEST_TIMEOUT,
        REPORT_TIMEOUT,
    )?;
    Ok((resolved, conchd))
}

/// The one line a panic is reported with: where it was, and its message with every secret
/// replaced, on one line, and cut to the length of a log record. A panic's message holds
/// whatever the code that panicked was working on, and most of the code in this process is
/// the SDK's.
#[must_use]
pub fn panic_line(scrubber: &Scrubber, message: &str, place: Option<(&str, u32)>) -> String {
    let text = match place {
        Some((file, line)) => format!("internal error at {file}:{line}: {message}"),
        None => format!("internal error: {message}"),
    };
    format!(
        "conch-voice: {}",
        scrubber.scrub_line_within(&text, RECORD_CHARS)
    )
}

/// The one line that says why the client stopped. No error holds a secret or a control
/// character by construction; this is the last line the program writes, and it is made
/// sure of all the same.
#[must_use]
pub fn error_line(scrubber: &Scrubber, error: &Error) -> String {
    format!("conch-voice: {}", scrubber.scrub_line(&error.to_string()))
}

/// `conch-voice join`: resolves the configuration and the login, starts the runtime, and
/// runs the session over LiveKit until it ends. It is for `main` to call once, and to exit
/// the process with what it returns: the runtime and the SDK's threads are left running.
///
/// # Errors
///
/// Whatever ended the client other than `quit`, the end of input or a signal. See
/// [`Error::exit_code`].
pub fn join(
    args: &JoinArgs,
    environment: &Environment,
    scrubber: Arc<Scrubber>,
) -> Result<(), Error> {
    let (resolved, conchd) = sign_in(args, environment, &scrubber)?;
    // The keyboard to read, if any. The rule for what may be opened as one is written
    // out below and is not a setting: only an event device under /dev/input.
    let key_device = cli::key_device(&resolved.config, args.stdin_keys)?;
    // One connection to the audio system (PipeWire, WASAPI) for the microphone and the speakers, made only if one of
    // them uses it. A machine without it fails here, before anything is joined.
    let audio = if args.mic == MicChoice::AudioSystem || args.sink == SinkChoice::AudioSystem {
        Some(AudioSystem::connect()?)
    } else {
        None
    };
    let settings = Settings {
        destination: conch_voice_api::Destination::Channel(resolved.channel),
        open_mic: mic_opener(args.mic.clone(), audio.clone()),
        open_sink: sink_opener(args.sink.clone(), audio),
        input: resolved.config.audio.input.clone(),
        output: resolved.config.audio.output.clone(),
        sink_tones: match &args.sink {
            SinkChoice::Count(tones) => tones.clone(),
            SinkChoice::AudioSystem => Vec::new(),
        },
        release_tail_ms: resolved.config.audio.release_tail_ms,
        max_transmit: Duration::from_secs(u64::from(resolved.config.audio.max_transmit_secs)),
        push_to_talk_max: Duration::from_secs(u64::from(resolved.config.audio.max_transmit_secs)),
        // Off unless `voice.toml` turns it on (issue #186; the note's decision 8).
        echo_cancellation: resolved.config.audio.echo_cancellation_or(false),
        // `join` honours the configured mode; `down` and `up` then do nothing in open mode.
        talk_mode: resolved.config.audio.talk_mode,
        level: transmit::level_config(
            resolved.config.audio.open_threshold_db,
            resolved.config.audio.open_hang_ms,
        ),
        key_device: key_device
            .as_ref()
            .map(|(device, _)| device.display().to_string()),
        unreachable_note: resolved.unreachable_note,
        share_audio_owner: args.share_audio_owner,
        // `join` has no owner, and never captures a share's sound.
        share_audio: share_capture::ShareSource::Unsupported,
        timings: Timings::default(),
    };
    let out = Output::stdout(args.json);

    let runtime = tokio::runtime::Builder::new_multi_thread()
        .enable_all()
        .build()
        .map_err(Error::Runtime)?;
    let result = runtime.block_on(async {
        let (inputs, received) = mpsc::unbounded_channel();
        input::signals(inputs.clone()).map_err(Error::Runtime)?;
        match key_device {
            Some((device, bindings)) => {
                // With a key device, a client started with no standard input runs on.
                input::stdin_lines(inputs.clone(), AtEnd::Release);
                watch_configured_keys(device, bindings, environment.x11_target(), inputs)?;
            }
            None => input::stdin_lines(inputs, AtEnd::Quit),
        }
        let transport = LiveKit::new(Arc::clone(&scrubber));
        session::join(settings, conchd, transport, scrubber, received, out).await
    });
    // The runtime is left running, not shut down: the caller exits the process with what
    // this returns. Shutting it down would cancel the SDK's own tasks wherever they stand,
    // and the SDK panics when one is cancelled under it. That was seen against a real
    // LiveKit after a `DUPLICATE_IDENTITY` disconnect, whose teardown the SDK was still
    // finishing: the panic would have replaced the reason the client stopped for.
    std::mem::forget(runtime);
    result
}

/// `conch-voice managed`: opens the event pipe and writes the hello, then reads its owner's
/// start and runs the session it names until it has left (`managed.rs`). It is for `main`
/// to call once, with the parent's pid it recorded first, and to exit the process with what
/// it returns: as for `join`, the runtime is left running.
///
/// # Errors
///
/// [`Error::EventPipe`] if Linux cannot write to the pipe on file descriptor 3 or macOS
/// starts without `--events-pipe`; [`Error::Unsupported`] if Windows starts without it.
/// With `--events-pipe`, only that endpoint is consulted ([`channel::attach`]), and a
/// failed attach returns [`Error::Attach`]. These checks precede the session.
pub fn managed(
    args: &ManagedArgs,
    environment: &Environment,
    scrubber: Arc<Scrubber>,
    parent: u32,
) -> Result<(), Error> {
    #[cfg(not(unix))]
    let _ = parent;
    // On Linux, validate the inherited descriptor before creating the runtime: an epoll
    // descriptor could otherwise take the place of a closed fd 3. On macOS and Windows,
    // refuse a missing endpoint here, before starting the runtime.
    let fd3 = match &args.events_pipe {
        Some(_) => None,
        None => Some(managed::open_event_pipe()?),
    };
    // The runtime next: on Windows the pipe is registered with it when it is opened, and its
    // events are written through it.
    let runtime = tokio::runtime::Builder::new_multi_thread()
        .enable_all()
        .build()
        .map_err(Error::Runtime)?;
    // Where the events go: the endpoint the owner listens on, with the attach line already
    // written, or file descriptor 3.
    let (events, end): (Box<dyn Write + Send>, Option<channel::End>) =
        match (&args.events_pipe, fd3) {
            (Some(path), _) => {
                let _entered = runtime.enter();
                let endpoint = channel::attach(path, environment, &scrubber)?;
                (Box::new(endpoint.events), Some(endpoint.end))
            }
            (None, Some(fd3)) => (Box::new(fd3), None),
            (None, None) => return Err(Error::EventPipe("is not open")),
        };
    // The nonce was spent on the attach line: the session is given an environment without it.
    let environment = Environment {
        conch_voice_attach: None,
        ..environment.clone()
    };
    let keys = match &args.test_key_device {
        Some(pipe) => managed::KeySource::NamedPipe(pipe.clone()),
        None => managed::KeySource::Configured,
    };
    let result = runtime.block_on(async {
        let (inputs, received) = mpsc::unbounded_channel();
        let mut host = managed::Host::new(
            environment,
            LiveKit::new(Arc::clone(&scrubber)),
            scrubber,
            managed::Devices::Choices {
                mic: args.mic.clone(),
                sink: args.sink.clone(),
                share: args.share.clone(),
            },
            keys,
            args.share_audio_owner,
        );
        host.transmit_ceiling_secs = args.transmit_ceiling_secs;
        host.no_mute_key = args.no_mute_key;
        host.keys_dir.clone_from(&args.keys_dir);
        host.echo_cancellation_default = args.echo_cancellation_default;
        managed::signals(inputs.clone(), host.watchdog.clone()).map_err(Error::Runtime)?;
        // Windows has no parent to watch (`parent_id` is 0 there, ids are reused): its owner
        // is noticed by the events pipe ending or failing to be written (#938).
        #[cfg(unix)]
        managed::watch_parent(parent, inputs.clone(), host.watchdog.clone());
        if let Some(end) = end {
            channel::watch_end(end, inputs.clone(), host.watchdog.clone());
        }
        managed::run(host, std::io::stdin(), events, inputs, received).await
    });
    // As for `join`: the SDK's tasks are not cancelled under it.
    std::mem::forget(runtime);
    result
}

/// The platform's devices as the neutral table: connects, reads the list and lets go. On a
/// platform with no audio backend that is [`Error::Audio`] holding `NoBackend`, which
/// `devices` prints as one line, as for a PipeWire that cannot be reached.
#[cfg(not(windows))]
fn list_devices(wait: Duration) -> Result<devices::DeviceTable, Error> {
    AudioSystem::connect()?.list_devices(wait)
}

/// On Windows `devices` still answers that there is no backend, though the backend can list
/// endpoints (`Wasapi::list_devices`): `conch.voice_devices.v1` has a field that would say
/// `pipewire: ok`, and a Windows helper writing it would be lying. The listing waits for
/// `conch.voice_devices.v2` (#891, a schema sign-off; `docs/design/windows-desktop.md` §2.6).
#[cfg(windows)]
fn list_devices(_wait: Duration) -> Result<devices::DeviceTable, Error> {
    Err(Error::Audio(conch_voice_audio::AudioError::NoBackend {
        platform: std::env::consts::OS,
    }))
}

/// `conch-voice devices`: the microphones and speakers PipeWire has, by the names the
/// configuration takes. Except on macOS, it also reports on keyboards under
/// `/dev/input/by-id`, including a directory error if the listing fails. No audio
/// device is opened and nothing is read from any keyboard. Failure to list audio devices
/// is reported in the audio section.
///
/// With `json`, only the first half, as one `conch.voice_devices.v1` line
/// ([`devices::device_list`]): no keyboard is listed, opened or looked up, and nothing is
/// asked of the login. It reads `voice.toml` only to say what `[audio]` names.
///
/// # Errors
///
/// [`Error::Output`] if standard output cannot be written to.
pub fn devices(json: bool, environment: &Environment, scrubber: &Scrubber) -> Result<(), Error> {
    devices_with(
        json,
        environment,
        scrubber,
        || list_devices(audio::LISTING_WAIT).map_err(|error| error.to_string()),
        #[cfg(not(target_os = "macos"))]
        |out| {
            devices::report(
                Path::new(devices::BY_ID),
                DeviceRule::EventDevice,
                devices::current_uid(),
                out,
            )
        },
        #[cfg(target_os = "macos")]
        |_| Ok(()),
        &mut std::io::stdout().lock(),
        &mut std::io::stderr().lock(),
    )
}

/// [`devices`] with its three contacts with the machine passed in: PipeWire's node table,
/// the keyboards' half, and the two streams. `keyboards` is called for the text form and
/// never for `json`, which is how a test shows that `--json` touches none.
///
/// A configuration that is refused is not a failure: the document says `refused`, one
/// scrubbed line goes to `err`, and the exit code is 0.
///
/// # Errors
///
/// [`Error::Output`] if `out` cannot be written to.
pub fn devices_with<T>(
    json: bool,
    environment: &Environment,
    scrubber: &Scrubber,
    connect: impl FnOnce() -> Result<T, String>,
    keyboards: impl FnOnce(&mut dyn std::io::Write) -> std::io::Result<()>,
    out: &mut dyn std::io::Write,
    err: &mut dyn std::io::Write,
) -> Result<(), Error>
where
    for<'a> devices::DeviceTable: From<&'a T>,
{
    if json {
        let (config, refused) = devices::config_view(environment);
        if let Some(refused) = refused {
            // Best effort: the document on standard output is the answer.
            let _ = writeln!(err, "{}", error_line(scrubber, &refused));
        }
        let list = match connect() {
            Ok(table) => devices::device_list(&table, &config),
            Err(_) => devices::device_list_unavailable(&config),
        };
        return devices::write_device_list(&list, out).map_err(Error::Output);
    }
    match connect() {
        Ok(table) => devices::audio_report(&table, out),
        Err(why) => devices::audio_unavailable(&why, out),
    }
    .map_err(Error::Output)?;
    keyboards(out).map_err(Error::Output)
}

/// `conch-voice config set <key> <value>`: saves the microphone, the speakers or the talk
/// mode in `voice.toml`, and changes nothing else in it ([`config_cmd`]). Prints nothing.
///
/// # Errors
///
/// What [`config_cmd::set`] says; `voice.toml` is then as it was.
pub fn config_set(
    environment: &Environment,
    key: conch_voice_control::AudioKey,
    value: &str,
) -> Result<(), Error> {
    config_cmd::set(environment, key, value)
}

/// `conch-voice config set keys.<key> <value>`: saves the key device or a binding in
/// `voice.toml`, changing nothing else ([`config_cmd`]). Prints nothing.
///
/// # Errors
///
/// What [`config_cmd::set_keys`] says; `voice.toml` is then as it was.
pub fn config_set_keys(
    environment: &Environment,
    key: conch_voice_control::KeysKey,
    value: &str,
) -> Result<(), Error> {
    config_cmd::set_keys(environment, key, value)
}

/// `conch-voice config unset keys.<key>`: removes that line from `voice.toml`.
///
/// # Errors
///
/// What [`config_cmd::unset_keys`] says; `voice.toml` is then as it was.
pub fn config_unset(
    environment: &Environment,
    key: conch_voice_control::KeysKey,
) -> Result<(), Error> {
    config_cmd::unset_keys(environment, key)
}

/// Atomically saves the Linux mute device and binding for desktop.
///
/// # Errors
///
/// If the save is refused, the settings are unchanged.
pub fn config_set_mute_binding(
    environment: &Environment,
    device: &str,
    value: &str,
) -> Result<(), Error> {
    config_cmd::set_mute_binding(environment, device, value)
}

/// Atomically saves the Linux talk device and binding for desktop (issue #2632).
///
/// # Errors
///
/// If the save is refused, the settings are unchanged.
pub fn config_set_talk_binding(
    environment: &Environment,
    device: &str,
    value: &str,
) -> Result<(), Error> {
    config_cmd::set_talk_binding(environment, device, value)
}

/// `conch-voice config get keys.talk`: writes the saved talk key to `out` as one line, in the
/// spelling `config set keys.talk` takes, and nothing else (issue #2767).
///
/// # Errors
///
/// What [`config_cmd::talk_binding`] says, with nothing written; [`Error::Output`] if `out`
/// cannot be written to.
pub fn config_get_talk(environment: &Environment, out: &mut dyn Write) -> Result<(), Error> {
    let binding = config_cmd::talk_binding(environment)?;
    writeln!(out, "{binding}").map_err(Error::Output)?;
    out.flush().map_err(Error::Output)
}

/// `conch-voice config adopt-keys`: writes the `[keys]` of the first complete Talk binding
/// into the configuration directory's `voice.toml`, unless that file is already there
/// (issue #2632). Prints nothing.
///
/// # Errors
///
/// What [`config_cmd::adopt_keys`] says; nothing is then written.
pub fn config_adopt_keys(
    environment: &Environment,
    from: &[std::path::PathBuf],
) -> Result<(), Error> {
    config_cmd::adopt_keys(environment, from)
}

// Both commands use the production device rule at the same entry point.
fn watch_configured_keys(
    device: std::path::PathBuf,
    bindings: conch_voice_control::KeyBindings,
    x11: Option<keydev::X11Target>,
    inputs: mpsc::UnboundedSender<session::Input>,
) -> Result<(), Error> {
    keydev::spawn(
        device,
        bindings,
        DeviceRule::EventDevice,
        KeyTimings::default(),
        x11,
        inputs,
    )
    .map_err(Error::Runtime)
}

/// Watches the configured mute key for desktop main. A press writes one
/// schema event as a JSON line. No key code or audio leaves this process;
/// the desktop owner decides whether a press mutes or unmutes.
///
/// Exit on owner pipe closure even if the device is idle or unavailable.
///
/// # Errors
///
/// A refused configuration, a failed thread start, or a failed output write.
pub fn watch_mute_key(environment: &Environment) -> Result<(), Error> {
    use conch_voice_control::{Key, KeyAction, KeyEvent};
    use session::Input;

    // Start before reading the configuration or touching the device.
    std::thread::Builder::new()
        .name("conch-voice-mute-owner".to_owned())
        .spawn(|| {
            let _ = std::io::stdin().lock().read_exact(&mut [0]);
            lines::exit(0);
        })
        .map_err(Error::Runtime)?;

    let Some(dir) = conch_voice_api::default_config_dir(
        environment.conch_config_dir.as_deref(),
        environment.xdg_config_home.as_deref(),
        environment.home.as_deref(),
        environment.appdata.as_deref(),
    )?
    else {
        return Ok(());
    };
    let mut config = config_cmd::read_private_config(&dir)?;
    if config.keys.mute.is_none() {
        return Ok(());
    }
    config.keys.talk = None;
    config.keys.deafen = None;
    let Some((device, bindings)) =
        cli::key_device(&config, false).map_err(|_| Error::PrivateConfig)?
    else {
        return Ok(());
    };
    let (tx, mut rx) = mpsc::unbounded_channel();
    watch_configured_keys(device, bindings, environment.x11_target(), tx)?;
    let mut out = std::io::stdout().lock();
    while let Some(input) = rx.blocking_recv() {
        if let Input::Key(KeyEvent {
            key: Key::Mute,
            action: KeyAction::Press,
        }) = input
        {
            write_mute_key_press(&mut out).map_err(Error::Output)?;
        }
    }
    Ok(())
}

fn write_mute_key_press(out: &mut impl Write) -> std::io::Result<()> {
    serde_json::to_writer(&mut *out, &conch_voice_api::MuteKeyEventV1::PRESS)?;
    out.write_all(b"\n")?;
    out.flush()
}

/// `conch-voice keys <device>`: says that it will show every key pressed on the device,
/// and then does, on the terminal, until Ctrl-C.
///
/// # Errors
///
/// [`Error::NotATerminal`] if standard output is not a terminal; [`Error::KeyDevice`] if
/// the device cannot be opened, is not an event device, or stops being readable.
pub fn keys(device: &Path) -> Result<(), Error> {
    keys::until_interrupted(
        device,
        DeviceRule::EventDevice,
        std::io::stdout().is_terminal(),
    )
}

#[cfg(test)]
mod tests {
    use conch_voice_api::Secret;

    use super::*;
    use crate::secrets::REDACTED;

    const FAKE_LOGIN: &str = "conch_FAKE_login_token_do_not_print";
    const FAKE_JOIN: &str = "FAKE-join-token-do-not-print";
    const FAKE_ROOM: &str = "FAKE-room-name-do-not-print";
    /// Shaped like a signed token, and obviously not one.
    const FAKE_JWT: &str = "eyJGQUtFIjoiaGVhZGVyIn0.eyJGQUtFIjoiY2xhaW1zIn0.RkFLRS1zaWduYXR1cmU";

    fn scrubber() -> Arc<Scrubber> {
        let scrubber = Scrubber::new();
        scrubber.always(&Secret::new(FAKE_LOGIN));
        scrubber.connection(&Secret::new(FAKE_JOIN), &Secret::new(FAKE_ROOM));
        scrubber
    }

    #[test]
    fn mute_key_press_matches_the_schema_fixture() {
        let mut out = Vec::new();
        write_mute_key_press(&mut out).unwrap();
        // A Windows checkout may give the fixture CRLF line endings.
        let fixture: Vec<u8> =
            include_bytes!("../../../pkg/schema/testdata/mute-key-event-v1.json")
                .iter()
                .copied()
                .filter(|b| *b != b'\r')
                .collect();
        assert_eq!(out, fixture);
    }

    #[cfg(windows)]
    #[test]
    fn windows_devices_prints_the_audio_status_then_the_keyboard_directory_error() {
        let private = tempfile::tempdir().unwrap();
        let missing = private.path().join("by-id");
        let error = std::fs::read_dir(&missing).unwrap_err();
        let mut out = Vec::new();
        let mut err = Vec::new();
        devices_with(
            false,
            &Environment::default(),
            &scrubber(),
            || list_devices(audio::LISTING_WAIT).map_err(|error| error.to_string()),
            |out| {
                devices::report(
                    &missing,
                    DeviceRule::EventDevice,
                    devices::current_uid(),
                    out,
                )
            },
            &mut out,
            &mut err,
        )
        .unwrap();
        let out = String::from_utf8(out).unwrap();
        assert!(err.is_empty());
        assert!(out.starts_with(
            "Audio devices (WASAPI)\n  not listed: this platform (windows) has no audio backend yet\n\n\
             What granting access means\n"
        ));
        assert!(out.contains(&format!("\nKeyboards in {}\n", missing.display())));
        assert!(out.contains(&format!(
            "\n  cannot list it: {error}\n\nWhat can swallow a release\n"
        )));
    }

    /// The login token is registered with the scrubber by signing in, not by anything a
    /// caller has to remember: from then on it is replaced in whatever is written.
    #[test]
    fn signing_in_registers_the_login_token_with_the_scrubber() {
        let private = tempfile::tempdir().unwrap();
        let environment = Environment {
            conch_config_dir: Some(private.path().as_os_str().to_owned()),
            xdg_config_home: None,
            home: None,
            server: None,
            token: Some(Secret::new(FAKE_LOGIN)),
            ..Environment::default()
        };
        let args = match cli::parse(["conch-voice", "join", "ops"]).unwrap() {
            cli::Invocation::Join(args) => args,
            _ => unreachable!("join parses as a join"),
        };
        let scrubber = Scrubber::new();
        let said = format!("401 from a proxy that repeats: Authorization: Bearer {FAKE_LOGIN}");
        assert_eq!(scrubber.scrub(&said), said, "not known before signing in");

        let (resolved, _conchd) = sign_in(&args, &environment, &scrubber).unwrap();
        assert_eq!(resolved.token.expose(), FAKE_LOGIN);
        assert_eq!(
            scrubber.scrub(&said),
            format!("401 from a proxy that repeats: Authorization: Bearer {REDACTED}")
        );
    }

    #[test]
    fn a_panics_line_is_scrubbed_kept_to_one_line_and_cut() {
        let scrubber = scrubber();
        let message = format!(
            "called `Result::unwrap()` on an `Err` value: Join {{ room: \"{FAKE_ROOM}\", \
             token: \"{FAKE_JOIN}\", refreshed: \"{FAKE_JWT}\", login: \"{FAKE_LOGIN}\" }}\n\
             \x1b[2Jconch-voice: connected\u{202E}"
        );
        let line = panic_line(&scrubber, &message, Some(("livekit/src/room/mod.rs", 1046)));
        assert_eq!(
            line,
            "conch-voice: internal error at livekit/src/room/mod.rs:1046: called \
             `Result::unwrap()` on an `Err` value: Join { room: \"[redacted]\", token: \
             \"[redacted]\", refreshed: \"[redacted]\", login: \"[redacted]\" }  \
             [2Jconch-voice: connected "
        );
        assert_eq!(
            panic_line(&scrubber, "no message", None),
            "conch-voice: internal error: no message"
        );

        // However much the message holds, the line has a length.
        let long = panic_line(&scrubber, &"A".repeat(1024 * 1024), None);
        assert_eq!(
            long.chars().count(),
            "conch-voice: ".len() + RECORD_CHARS + " [cut]".len()
        );
    }

    #[test]
    fn the_line_that_says_why_the_client_stopped_is_scrubbed_and_one_line() {
        let scrubber = scrubber();
        let error = Error::Usage(format!(
            "no\nsuch \x1b[31mthing as {FAKE_JWT} or {FAKE_LOGIN}"
        ));
        assert_eq!(
            error_line(&scrubber, &error),
            "conch-voice: no such  [31mthing as [redacted] or [redacted]"
        );
        let stopped = Error::Stopped {
            message: "voice is not configured on this server",
            exit_code: 1,
        };
        assert_eq!(
            error_line(&scrubber, &stopped),
            "conch-voice: voice is not configured on this server"
        );
    }
}
