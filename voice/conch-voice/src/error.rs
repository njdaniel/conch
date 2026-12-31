//! The crate's one error type. `main` turns it into one line on standard error and an exit
//! code.
//!
//! Nothing in an [`Error`] is a secret: the library crates' errors carry none, and text that
//! came from the SDK was scrubbed where it was received (`livekit.rs`).

use std::path::PathBuf;

use conch_voice_control::EXIT_STOPPED;

use crate::keydev::Problem;

/// The exit code of a `config get` with nothing to print: nothing is set.
pub const EXIT_NOT_SET: u8 = 3;

/// Everything that ends `conch-voice` other than `quit`.
#[derive(Debug, thiserror::Error)]
#[non_exhaustive]
pub enum Error {
    /// An option on the command line that cannot be used as given.
    #[error("{0}")]
    Usage(String),

    /// No channel was named on the command line or in the configuration file.
    #[error("no channel: name one on the command line, or set `channel` in the configuration file")]
    NoChannel,

    /// The configuration file exists and could not be read.
    #[error("{path:?}: cannot read the configuration: {source}")]
    ConfigRead {
        /// The file.
        path: PathBuf,
        /// What the operating system said.
        #[source]
        source: std::io::Error,
    },

    /// The configuration file is not a regular file (a FIFO, a device, a directory). It is
    /// refused before it is opened, so that a FIFO cannot make the program wait.
    #[error("{path:?}: the configuration must be a regular file")]
    ConfigNotRegular {
        /// The file.
        path: PathBuf,
    },

    /// Others could change the configuration file, and its `server` decides where the login
    /// token is sent.
    #[error(
        "{path:?}: the configuration is writable by other users (mode {mode:04o}); run 'chmod go-w {path:?}'"
    )]
    ConfigWritable {
        /// The file.
        path: PathBuf,
        /// Its permission bits.
        mode: u32,
    },

    /// The configuration file, or a value laid over it, was refused.
    #[error(transparent)]
    Config(#[from] conch_voice_control::Error),

    /// `config set` found no configuration directory to save `voice.toml` in. It never
    /// creates one: `conch login` does, private.
    #[error("no configuration directory: run `conch login` first")]
    NoConfigDir,

    /// `config set` found a symbolic link where `voice.toml` is. Saving through it would
    /// write wherever it points, and saving over it would replace the link.
    #[error("{path:?} is a link: change it by hand")]
    ConfigLink {
        /// The link.
        path: PathBuf,
    },

    /// `config set` was asked to change a file that is not a configuration this program
    /// reads. The file is left as it is.
    #[error("{0}; fix voice.toml first")]
    ConfigToFix(#[source] conch_voice_control::Error),

    /// `config set` could not write the new `voice.toml`. The old one is as it was.
    #[error("{path:?}: cannot save the configuration: {source}")]
    ConfigWrite {
        /// The file.
        path: PathBuf,
        /// What the operating system said.
        #[source]
        source: std::io::Error,
    },

    /// Something else changed `voice.toml` while `config set` was saving it. What the other
    /// writer wrote is kept.
    #[error("{path:?} changed while saving: try again")]
    ConfigChanged {
        /// The file.
        path: PathBuf,
    },

    /// The computer's `voice.toml` could not be read or written during adoption.
    #[error(
        "config adopt-keys: no keys were adopted: a voice.toml was refused or could not be written"
    )]
    KeysNotAdopted,

    /// A Talk binding save failed. Its underlying error may contain paths or key values.
    #[error("config set-talk-binding: could not save the talk binding")]
    TalkBindingNotSaved,

    /// `config get`: `voice.toml` has no talk key, or there is no `voice.toml`. The exit code
    /// is [`EXIT_NOT_SET`].
    #[error("config get: keys.talk is not set")]
    TalkBindingNotSet,

    /// `config get`: a session would refuse the `voice.toml`. Its underlying error may contain
    /// paths or key values.
    #[error("config get: voice.toml was refused or could not be read")]
    TalkBindingRefused,

    /// Desktop voice configuration was refused. The underlying error stays private.
    #[error("voice configuration was refused")]
    PrivateConfig,

    /// The login, the server address, or an answer of `conchd` that no retry can change.
    #[error(transparent)]
    Api(#[from] conch_voice_api::Error),

    /// No login for the default server, which nothing named, while logins are stored for
    /// other servers: the person most likely meant one of those, and "not signed in" alone
    /// would not tell them so.
    #[error("{error} ({note})")]
    DefaultServer {
        /// What the login said: not signed in to the default.
        error: conch_voice_api::Error,
        /// The stored servers and how to choose one ([`crate::cli::stored_elsewhere`]).
        note: String,
    },

    /// A test microphone or the counting sink was refused.
    #[error(transparent)]
    Audio(#[from] conch_voice_audio::AudioError),

    /// The platform's audio system (PipeWire on Linux, WASAPI on Windows,
    /// `docs/design/windows-desktop.md` §2) could not be reached, or refused a stream. The
    /// detail is `dmn-audio`'s own words on Linux; on Windows it is this program's own words,
    /// or the name of a Windows setting that is blocking the microphone. It holds nothing from
    /// the server or the login, nor anything the system said about a device.
    #[error("cannot {doing}: {detail}")]
    AudioSystem {
        /// What was being done.
        doing: &'static str,
        /// Why not.
        detail: String,
    },

    /// `conchd` issued a session with no grant for the channel's own room. V4 joins that
    /// room and no other.
    #[error("conchd issued a voice session with no grant for the channel's own room")]
    NoChannelGrant,

    /// The connection policy said to stop (`docs/design/conch-voice.md` §5). The message is
    /// the policy's own, and holds nothing from the server.
    #[error("{message}")]
    Stopped {
        /// The reason, for the user.
        message: &'static str,
        /// The process's exit code, which is not 0.
        exit_code: u8,
    },

    /// The async runtime or the signal handlers could not be set up.
    #[error("cannot start: {0}")]
    Runtime(#[source] std::io::Error),

    /// `keys` was run with standard output going somewhere other than a terminal.
    #[error(
        "keys shows every key pressed and writes only to a terminal: standard output is not one"
    )]
    NotATerminal,

    /// `keys` could not open or read the device it was given. The problem says why in
    /// words that hold nothing that was read.
    #[error("key device {device}: {problem}")]
    KeyDevice {
        /// The device, as it was named on the command line, made fit for one line.
        device: String,
        /// Why not.
        problem: Problem,
    },

    /// `devices` or `keys` could not write to standard output.
    #[error("cannot write to standard output: {0}")]
    Output(#[source] std::io::Error),

    /// Linux could not open the inherited event pipe on fd 3, or macOS was started
    /// without `--events-pipe` (`docs/design/macos-desktop.md` §3.2).
    #[error("managed: file descriptor 3 {0}; conch-voice managed is started by conch, not by hand")]
    EventPipe(&'static str),

    /// `managed --events-pipe` could not attach to its owner's endpoint: the path or the
    /// nonce is not acceptable, the socket or its directory is not as it must be, or the
    /// connection or the attach line failed (`docs/design/linux-desktop.md` §5.2). The
    /// reason is one of this program's own words and holds nothing that was read, the nonce
    /// least of all. Nothing else was done.
    #[error("managed: events endpoint: {0}; conch-voice managed is started by conch, not by hand")]
    Attach(&'static str),

    /// A facility that has no implementation on this platform yet was asked for: the Unix
    /// control channel, the inherited event pipe, the key devices. The name is this program's own and holds nothing that was read. Windows has
    /// its own equivalents, which are separate issues (`docs/design/windows-desktop.md`).
    ///
    /// `what` is this program's own words and stays static; `path` is the file it was asked
    /// to read, when there is one, and the message then says how to go on without it.
    #[error("{what} is not supported on this platform{}", unsupported_note(.path))]
    Unsupported {
        /// The facility.
        what: &'static str,
        /// The configuration file that cannot be read here, if that is the facility.
        path: Option<PathBuf>,
    },

    /// `managed` failed for a reason it told its owner, as a failed state, and that no
    /// other error here describes. The sentence is this program's own.
    #[error("managed: {0}")]
    Managed(&'static str),
}

/// What follows an unsupported facility's name: nothing, or for a file the remedy.
fn unsupported_note(path: &Option<PathBuf>) -> String {
    match path {
        Some(path) => format!(
            ": {path:?} is not read on this platform yet; remove it, or name the server with \
             CONCH_SERVER or --server"
        ),
        None => String::new(),
    }
}

impl Error {
    /// The exit code `main` ends with: 2 for a mistake on the command line, a `managed`
    /// with no event pipe or a facility the platform lacks, [`EXIT_NOT_SET`] when `config get`
    /// has nothing to print, the policy's code for a stop, and 1 otherwise.
    #[must_use]
    pub fn exit_code(&self) -> u8 {
        match self {
            Error::Usage(_)
            | Error::NoChannel
            | Error::NotATerminal
            | Error::EventPipe(_)
            | Error::Attach(_)
            | Error::Unsupported { .. } => 2,
            Error::TalkBindingNotSet => EXIT_NOT_SET,
            Error::Stopped { exit_code, .. } => *exit_code,
            _ => EXIT_STOPPED,
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn unsupported_names_the_facility_and_exits_as_a_usage_mistake_does() {
        for (facility, line) in [
            (
                "the events endpoint",
                "the events endpoint is not supported on this platform",
            ),
            (
                "the key devices",
                "the key devices is not supported on this platform",
            ),
        ] {
            let error = Error::Unsupported {
                what: facility,
                path: None,
            };
            assert_eq!(error.to_string(), line);
            assert_eq!(error.exit_code(), 2);
        }
    }

    #[test]
    fn an_audio_system_refusal_says_what_was_being_done_and_why_and_is_not_a_usage_mistake() {
        let error = Error::AudioSystem {
            doing: "open the microphone",
            detail: "Windows is not letting programs use the microphone".to_owned(),
        };
        assert_eq!(
            error.to_string(),
            "cannot open the microphone: Windows is not letting programs use the microphone"
        );
        assert_eq!(error.exit_code(), EXIT_STOPPED);
    }
}
