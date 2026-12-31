//! The binary itself, as a process: its exit codes, the one line it stops with, and, with
//! the real SDK inside it, that nothing it writes holds a secret even at `--log-level trace`.
//!
//! No test here needs LiveKit. Where the real SDK is made to join, it joins a listener of
//! this test's own that refuses it, which is enough to make the SDK present the join token
//! and log what it logs. Every run has a private `HOME` and `XDG_CONFIG_HOME`, so no test
//! can read or write the real user's files.

#![allow(clippy::unwrap_used, clippy::expect_used)]
// Unix only: The process tests run shells and named pipes and read file modes.
// Windows runs the unit tests in `src/`, which include the answers a non-Unix platform
// gives, and the tests in this directory that need none of this (#1309).
#![cfg(unix)]

mod support;

use std::io::{BufRead, BufReader, Read, Write};
use std::path::Path;
use std::process::{Child, Command, Stdio};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::TcpListener;

use support::reaped::Reaped;
use support::stub::{FAKE_JOIN, FAKE_LOGIN, FAKE_ROOM, Reply, Stub, join_token, room_name};

const BIN: &str = env!("CARGO_BIN_EXE_conch-voice");

/// Every `join` here names its microphone and its speakers: without them the client uses
/// PipeWire's, and no test may need PipeWire, nor open a stream on the desktop it runs on.
const NO_DEVICES: [&str; 4] = ["--mic", "none", "--sink", "count"];

/// The binary with nothing of the real user's in its environment.
fn conch_voice(private: &Path) -> Command {
    let mut command = Command::new(BIN);
    command
        .env_clear()
        .env("HOME", private.join("home"))
        .env("XDG_CONFIG_HOME", private.join("config"))
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped());
    command
}

/// Writes a `voice.toml` the way a user would keep one: not writable by others, whatever
/// the umask of whoever runs the tests.
fn write_voice_toml(path: &Path, text: &str) {
    use std::os::unix::fs::PermissionsExt;
    std::fs::write(path, text).unwrap();
    std::fs::set_permissions(path, std::fs::Permissions::from_mode(0o600)).unwrap();
}

/// Runs the binary to its end with nothing on standard input.
fn run(command: &mut Command) -> (Option<i32>, String, String) {
    let output = command.stdin(Stdio::null()).output().unwrap();
    (
        output.status.code(),
        String::from_utf8(output.stdout).unwrap(),
        String::from_utf8(output.stderr).unwrap(),
    )
}

#[test]
fn the_version_is_still_printed() {
    let private = tempfile::tempdir().unwrap();
    let (code, stdout, stderr) = run(conch_voice(private.path()).arg("--version"));
    assert_eq!(code, Some(0));
    assert_eq!(
        stdout,
        format!(
            "conch-voice {} (48000 Hz, 10 ms frames)\n",
            env!("CARGO_PKG_VERSION")
        )
    );
    assert_eq!(stderr, "");
}

#[test]
fn a_mistake_on_the_command_line_exits_2() {
    let private = tempfile::tempdir().unwrap();
    for args in [
        &["join", "--mic", "pipewire"][..],
        &["join", "--sink", "count:440,450"],
        // Mistakes that are caught before anything is listed or opened.
        &["devices", "extra"],
        &["keys"],
        &["listen"],
        &[],
        // No channel on the command line, and no configuration file to name one.
        &["join"],
    ] {
        let mut command = conch_voice(private.path());
        let (code, stdout, stderr) = run(command.args(args).env("CONCH_TOKEN", FAKE_LOGIN));
        assert_eq!(code, Some(2), "{args:?}: {stderr}");
        assert_eq!(stdout, "", "{args:?}");
        assert!(!stderr.is_empty(), "{args:?}");
        assert!(!stderr.contains(FAKE_LOGIN), "{args:?}");
    }
}

#[test]
fn a_rejected_argument_is_shown_without_control_or_bidi_characters() {
    let private = tempfile::tempdir().unwrap();
    let mut command = conch_voice(private.path());
    let (code, stdout, stderr) = run(command.args([
        "config",
        "set",
        "audio.input",
        "a",
        "x\u{1b}[2J\nfake: line\u{202e}rtl",
    ]));
    assert_eq!(code, Some(2), "{stderr}");
    assert_eq!(stdout, "");
    assert!(stderr.contains("unexpected argument"), "{stderr}");
    assert!(stderr.contains("x [2J fake: line rtl"), "{stderr}");
    assert!(!stderr.contains('\u{1b}'), "{stderr:?}");
    assert!(!stderr.contains('\u{202e}'), "{stderr:?}");
    // The injected line break did not start a line of its own.
    assert!(
        !stderr.lines().any(|line| line.starts_with("fake:")),
        "{stderr:?}"
    );
    // clap's own line breaks are kept.
    assert!(stderr.contains("\n\nUsage:"), "{stderr:?}");
}

#[test]
fn a_line_break_in_part_of_an_argument_does_not_start_a_line_of_its_own() {
    // Clap quotes only part of these: the value of `--mic=…`, the key of an unknown
    // `--key=…`.
    for args in [
        &["join", "--mic=x\nfake: line\u{1b}[2J"][..],
        &["join", "--un\nfake: line=1"][..],
    ] {
        let private = tempfile::tempdir().unwrap();
        let mut command = conch_voice(private.path());
        let (code, stdout, stderr) = run(command.args(args));
        assert_eq!(code, Some(2), "{args:?}: {stderr}");
        assert_eq!(stdout, "", "{args:?}");
        assert!(!stderr.contains('\u{1b}'), "{args:?}: {stderr:?}");
        assert!(
            !stderr.lines().any(|line| line.starts_with("fake:")),
            "{args:?}: {stderr:?}"
        );
    }
}

#[test]
fn without_a_login_it_says_to_sign_in_and_exits_1() {
    let private = tempfile::tempdir().unwrap();
    let (code, stdout, stderr) = run(conch_voice(private.path()).args(["join", "ops"]));
    assert_eq!(code, Some(1));
    assert_eq!(stdout, "");
    assert_eq!(
        stderr,
        "conch-voice: not signed in to http://127.0.0.1:8080: run 'conch login'\n"
    );
}

#[test]
fn a_configuration_file_with_a_typo_is_refused_by_name() {
    let private = tempfile::tempdir().unwrap();
    let directory = private.path().join("config").join("conch");
    std::fs::create_dir_all(&directory).unwrap();
    write_voice_toml(&directory.join("voice.toml"), "chanel = \"ops\"\n");
    let mut command = conch_voice(private.path());
    let (code, _, stderr) = run(command.args(["join", "ops"]).env("CONCH_TOKEN", FAKE_LOGIN));
    assert_eq!(code, Some(1));
    assert!(stderr.contains("unknown key `chanel`"), "{stderr}");
}

/// `config set` as a process: 0 and nothing printed when it saves; 2 for a key it does not
/// write or a name it cannot; 1 and one line when the file cannot be saved, which is then
/// as it was. The login stored beside it is never touched.
#[test]
fn config_set_saves_quietly_refuses_in_one_line_and_exits_by_the_rule() {
    use std::os::unix::fs::PermissionsExt;

    let private = tempfile::tempdir().unwrap();
    let directory = private.path().join("config").join("conch");

    // No configuration directory: refused, and none is made.
    let (code, stdout, stderr) =
        run(conch_voice(private.path()).args(["config", "set", "audio.input", "default"]));
    assert_eq!(code, Some(1));
    assert_eq!(stdout, "");
    assert_eq!(
        stderr,
        "conch-voice: no configuration directory: run `conch login` first\n"
    );
    assert!(!directory.exists());

    std::fs::create_dir_all(&directory).unwrap();
    let path = directory.join("voice.toml");
    let credentials = directory.join("credentials.json");
    let stored = format!("{{\"http://127.0.0.1:8080\":{{\"token\":\"{FAKE_LOGIN}\"}}}}");
    std::fs::write(&credentials, &stored).unwrap();
    std::fs::set_permissions(&credentials, std::fs::Permissions::from_mode(0o600)).unwrap();
    let kept = "# mine\nchannel = \"ops\"\n\n[audio]\ninput = \"old\" # by hand\n";
    write_voice_toml(&path, kept);

    let (code, stdout, stderr) = run(conch_voice(private.path()).args([
        "config",
        "set",
        "audio.input",
        "alsa_input.usb-Example_Mic-00.mono-fallback",
    ]));
    assert_eq!((code, stdout.as_str(), stderr.as_str()), (Some(0), "", ""));
    let (code, stdout, stderr) =
        run(conch_voice(private.path()).args(["config", "set", "audio.output", "default"]));
    assert_eq!((code, stdout.as_str(), stderr.as_str()), (Some(0), "", ""));
    let saved = "# mine\nchannel = \"ops\"\n\n[audio]\noutput = \"default\"\ninput = \"alsa_input.usb-Example_Mic-00.mono-fallback\" # by hand\n";
    assert_eq!(std::fs::read_to_string(&path).unwrap(), saved);

    // A mistake on the command line: exit 2, and the file as it was.
    for args in [
        &["config", "set", "server", "http://evil.example"][..],
        &["config", "set", "channel", "ops"],
        &["config", "set", "keys.talk", "768"],
        &[
            "config",
            "set",
            "keys.device",
            "/dev/input/event3/../../null",
        ],
        &["config", "set", "keys.device", "/tmp/event3"],
        &["config", "unset", "audio.input"],
        &["config", "set", "audio.input", "with \"quotes\""],
        &["config", "set", "audio.input", "escape\u{1b}[2J"],
        &["config", "set", "audio.input", ""],
        &["config", "set", "audio.input"],
        &["config"],
    ] {
        let (code, stdout, stderr) = run(conch_voice(private.path()).args(args));
        assert_eq!(code, Some(2), "{args:?}: {stderr}");
        assert_eq!(stdout, "", "{args:?}");
        assert!(!stderr.contains('\u{1b}'), "{args:?}: {stderr}");
        assert_eq!(std::fs::read_to_string(&path).unwrap(), saved, "{args:?}");
    }

    // A file that cannot be saved: exit 1 with one line, and the file as it was.
    std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o664)).unwrap();
    let (code, stdout, stderr) =
        run(conch_voice(private.path()).args(["config", "set", "audio.input", "other"]));
    assert_eq!(code, Some(1));
    assert_eq!(stdout, "");
    assert!(
        stderr.starts_with("conch-voice: ") && stderr.ends_with('\n'),
        "{stderr}"
    );
    assert_eq!(stderr.lines().count(), 1, "{stderr}");
    assert!(stderr.contains("chmod go-w"), "{stderr}");
    assert_eq!(std::fs::read_to_string(&path).unwrap(), saved);

    write_voice_toml(&path, "audio.input = \"a\"\n");
    let (code, _, stderr) =
        run(conch_voice(private.path()).args(["config", "set", "audio.input", "other"]));
    assert_eq!(code, Some(1));
    assert!(
        stderr.ends_with(
            "`[audio]` is written in a form this command does not edit: change it by hand\n"
        ),
        "{stderr}"
    );
    assert_eq!(stderr.lines().count(), 1, "{stderr}");
    assert_eq!(
        std::fs::read_to_string(&path).unwrap(),
        "audio.input = \"a\"\n"
    );

    assert_eq!(std::fs::read_to_string(&credentials).unwrap(), stored);
}

/// `config set keys.*` and `config unset keys.*` as a process: quiet on success, the file
/// private when created, and a refusal is one line that does not show the value.
#[test]
fn config_sets_and_unsets_the_key_device_and_bindings_quietly() {
    use std::os::unix::fs::PermissionsExt;

    let private = tempfile::tempdir().unwrap();
    let directory = private.path().join("config").join("conch");
    std::fs::create_dir_all(&directory).unwrap();
    let path = directory.join("voice.toml");
    let quiet = |args: &[&str]| run(conch_voice(private.path()).arg("config").args(args));

    for args in [
        &[
            "set",
            "keys.device",
            "/dev/input/by-id/usb-Example_Mouse-event-mouse",
        ][..],
        &["set", "keys.talk", "275"],
        &["set", "keys.mute", "KEY_F13"],
    ] {
        let (code, stdout, stderr) = quiet(args);
        assert_eq!(
            (code, stdout.as_str(), stderr.as_str()),
            (Some(0), "", ""),
            "{args:?}"
        );
    }
    assert_eq!(
        std::fs::metadata(&path).unwrap().permissions().mode() & 0o777,
        0o600
    );
    assert_eq!(
        std::fs::read_to_string(&path).unwrap(),
        "[keys]\nmute = \"KEY_F13\"\ntalk = \"275\"\ndevice = \"/dev/input/by-id/usb-Example_Mouse-event-mouse\"\n"
    );
    let (code, stdout, stderr) = quiet(&["unset", "keys.device"]);
    assert_eq!((code, stdout.as_str(), stderr.as_str()), (Some(0), "", ""));
    let (code, stdout, stderr) = quiet(&["unset", "keys.deafen"]);
    assert_eq!((code, stdout.as_str(), stderr.as_str()), (Some(0), "", ""));
    assert_eq!(
        std::fs::read_to_string(&path).unwrap(),
        "[keys]\nmute = \"KEY_F13\"\ntalk = \"275\"\n"
    );

    // Refused as it stands: one line, and the value is not in it.
    write_voice_toml(&path, "keys = { talk = 97 }\n");
    let (code, stdout, stderr) = quiet(&["set", "keys.talk", "275"]);
    assert_eq!((code, stdout.as_str()), (Some(1), ""));
    assert_eq!(stderr.lines().count(), 1, "{stderr}");
    assert!(stderr.contains("`[keys]` is written in a form"), "{stderr}");
    assert!(!stderr.contains("275"), "{stderr}");
}

/// #2632, at the process: the desktop app's two hidden commands print nothing when they
/// work, and when they refuse, one line that holds no key, no device and no value: what
/// `adopt-keys` reads may hold a person's keys, so its refusal is fixed words.
#[test]
fn the_desktops_key_commands_are_quiet_and_their_refusals_repeat_no_key_or_device() {
    use std::os::unix::fs::PermissionsExt;

    const DEVICE: &str = "/dev/input/by-id/usb-FAKE_Keyboard-event-kbd";
    let private = tempfile::tempdir().unwrap();
    let computer = private.path().join("computer");
    let (first, second) = (private.path().join("a"), private.path().join("b"));
    for dir in [&computer, &first, &second] {
        std::fs::create_dir_all(dir).unwrap();
        std::fs::set_permissions(dir, std::fs::Permissions::from_mode(0o700)).unwrap();
    }
    let config = |args: &[&str]| {
        run(conch_voice(private.path())
            .env("CONCH_CONFIG_DIR", &computer)
            .arg("config")
            .args(args))
    };
    let from = |dirs: &[&Path]| {
        let mut args = vec!["adopt-keys".to_owned()];
        for dir in dirs {
            args.extend(["--from".to_owned(), dir.to_str().unwrap().to_owned()]);
        }
        args
    };
    let adopt = |dirs: &[&Path]| {
        let args = from(dirs);
        config(&args.iter().map(String::as_str).collect::<Vec<_>>())
    };

    // A refused source is quiet, and a later complete profile can still be adopted.
    write_voice_toml(
        &first.join("voice.toml"),
        &format!("[keys]\ndevice = \"{DEVICE}\"\ntalk = \"KEY_FAKE_SECRET\"\n"),
    );
    write_voice_toml(
        &second.join("voice.toml"),
        &format!("[keys]\ndevice = \"{DEVICE}\"\ntalk = \"KEY_RIGHTCTRL\"\n"),
    );
    let (code, stdout, stderr) = adopt(&[&first]);
    assert_eq!((code, stdout.as_str(), stderr.as_str()), (Some(0), "", ""));
    assert!(!computer.join("voice.toml").exists());

    // The first profile with keys is adopted, quietly; and only once.
    let (code, stdout, stderr) = adopt(&[&first, &second]);
    assert_eq!((code, stdout.as_str(), stderr.as_str()), (Some(0), "", ""));
    let adopted = format!("[keys]\ndevice = \"{DEVICE}\"\ntalk = \"97\"\n");
    assert_eq!(
        std::fs::read_to_string(computer.join("voice.toml")).unwrap(),
        adopted
    );
    let (code, stdout, stderr) = adopt(&[&first]);
    assert_eq!((code, stdout.as_str(), stderr.as_str()), (Some(0), "", ""));
    assert_eq!(
        std::fs::read_to_string(computer.join("voice.toml")).unwrap(),
        adopted
    );

    // The talk key and its device, saved together and quietly.
    let (code, stdout, stderr) = config(&["set-talk-binding", "--", DEVICE, "58"]);
    assert_eq!((code, stdout.as_str(), stderr.as_str()), (Some(0), "", ""));
    assert_eq!(
        std::fs::read_to_string(computer.join("voice.toml")).unwrap(),
        adopted.replace("97", "58")
    );
    // A value that does not fit: a mistake on the command line, and not repeated.
    for (device, value) in [(DEVICE, "FAKE_NOT_A_KEY"), ("/tmp/FAKE-event-kbd", "58")] {
        let (code, stdout, stderr) = config(&["set-talk-binding", "--", device, value]);
        assert_eq!((code, stdout.as_str()), (Some(2), ""));
        assert!(stderr.contains("a Linux talk binding needs"), "{stderr}");
        assert!(!stderr.contains("FAKE"), "{stderr}");
    }
    // A file it does not edit: one line, with neither the device nor the key in it.
    write_voice_toml(
        &computer.join("voice.toml"),
        &format!("[keys]\ndevice = \"{DEVICE}\"\ntalk = \"KEY_FAKE_SECRET\"\n"),
    );
    let (code, stdout, stderr) = config(&["set-talk-binding", "--", DEVICE, "58"]);
    assert_eq!((code, stdout.as_str()), (Some(1), ""));
    assert_eq!(
        stderr,
        "conch-voice: config set-talk-binding: could not save the talk binding\n"
    );
}

/// #2767: `config get keys.talk` prints the binding alone, and its two refusals are told
/// apart by their exit codes and hold nothing of the file.
#[test]
fn config_get_prints_the_talk_key_and_exits_3_when_unset_and_1_when_refused() {
    use std::os::unix::fs::PermissionsExt;

    let private = tempfile::tempdir().unwrap();
    let dir = private.path().join("config/conch");
    std::fs::create_dir_all(&dir).unwrap();
    // Whatever the umask: a directory others can write is refused.
    std::fs::set_permissions(&dir, std::fs::Permissions::from_mode(0o700)).unwrap();
    let path = dir.join("voice.toml");
    let get = || run(conch_voice(private.path()).args(["config", "get", "keys.talk"]));
    let unset = "conch-voice: config get: keys.talk is not set\n";
    let refused = "conch-voice: config get: voice.toml was refused or could not be read\n";
    let not_set = (Some(3), String::new(), unset.to_owned());
    assert_eq!(get(), not_set);
    for (text, want) in [
        (
            "[keys]\ndevice = \"/dev/input/by-id/FAKE-event-kbd\"\ntalk = \"KEY_RIGHTCTRL\"\n",
            (Some(0), "97\n".to_owned(), String::new()),
        ),
        ("[keys]\nmute = 30\n", not_set.clone()),
        (
            "[keys]\ntalk = \"KEY_FAKE_SECRET\"\n",
            (Some(1), String::new(), refused.to_owned()),
        ),
    ] {
        write_voice_toml(&path, text);
        assert_eq!(get(), want, "{text}");
        assert_eq!(std::fs::read_to_string(&path).unwrap(), text);
    }
}

#[test]
fn rejected_key_directory_arguments_are_printed_in_fixed_words() {
    let private = tempfile::tempdir().unwrap();
    for args in [
        &["managed", "--keys-dir", "relative/PRIVATE_KEYS_DIR"][..],
        &["managed", "--keys-dir=relative/PRIVATE_KEYS_DIR"],
        &[
            "config",
            "adopt-keys",
            "--from",
            "relative/PRIVATE_KEYS_DIR",
        ],
        &["config", "adopt-keys", "--from=relative/PRIVATE_KEYS_DIR"],
    ] {
        let (code, stdout, stderr) = run(conch_voice(private.path()).args(args));
        let expected = if args[0] == "managed" {
            "error: invalid arguments for --keys-dir; expected an absolute path for a managed helper\n"
        } else {
            "error: config adopt-keys expects absolute paths for --from\n"
        };
        assert_eq!(
            (code, stdout.as_str(), stderr.as_str()),
            (Some(2), "", expected)
        );
    }
}

#[cfg(target_os = "linux")]
#[test]
fn a_failed_managed_start_prints_no_key_values_or_paths() {
    use std::os::unix::fs::PermissionsExt;

    let private = tempfile::tempdir().unwrap();
    let shared = private.path().join("private-keys-dir");
    std::fs::create_dir(&shared).unwrap();
    std::fs::set_permissions(&shared, std::fs::Permissions::from_mode(0o700)).unwrap();
    write_voice_toml(
        &shared.join("voice.toml"),
        "[keys]\ndevice = \"/dev/input/private-keyboard\"\ntalk = \"KEY_FAKE_SECRET\"\n",
    );
    let mut child = Reaped::spawn(
        Command::new("sh")
            .args([
                "-c",
                "exec 3>&1; exec \"$@\"",
                "conch-voice-test",
                BIN,
                "managed",
                "--keys-dir",
            ])
            .arg(&shared)
            .args(NO_DEVICES)
            .env_clear()
            .env("CONCH_CONFIG_DIR", private.path())
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::piped()),
    )
    .unwrap();
    let stdin = child.stdin.as_mut().unwrap();
    writeln!(
        stdin,
        "{}",
        serde_json::json!({
            "schema": "conch.voice_control.v1", "kind": "start", "id": 1,
            "server": "http://127.0.0.1:9", "channel": "ops", "principal_id": 7,
            "credential": "stored", "muted": false, "deafened": false,
        })
    )
    .unwrap();
    let mut events = String::new();
    child
        .stdout
        .take()
        .unwrap()
        .read_to_string(&mut events)
        .unwrap();
    assert!(events.contains("\"reason\":\"bad_config\""), "{events}");
    let mut stderr = String::new();
    child
        .stderr
        .take()
        .unwrap()
        .read_to_string(&mut stderr)
        .unwrap();
    assert_eq!(child.wait().unwrap().code(), Some(1));
    assert_eq!(stderr, "conch-voice: voice configuration was refused\n");
}

#[test]
fn conch_config_dir_moves_voice_toml_and_a_relative_one_is_refused_by_name() {
    let private = tempfile::tempdir().unwrap();
    let alice = private.path().join("alice");
    std::fs::create_dir_all(&alice).unwrap();
    // Not under a `conch` directory: the variable's value is the directory itself.
    write_voice_toml(&alice.join("voice.toml"), "chanel = \"ops\"\n");
    let mut command = conch_voice(private.path());
    let (code, _, stderr) = run(command
        .args(["join", "ops"])
        .env("CONCH_CONFIG_DIR", &alice)
        .env("CONCH_TOKEN", FAKE_LOGIN));
    assert_eq!(code, Some(1));
    assert!(stderr.contains("unknown key `chanel`"), "{stderr}");

    let mut command = conch_voice(private.path());
    let (code, stdout, stderr) = run(command
        .args(["join", "ops"])
        .env("CONCH_CONFIG_DIR", "relative/FAKE_dir")
        .env("CONCH_TOKEN", FAKE_LOGIN));
    assert_eq!(code, Some(1));
    assert_eq!(stdout, "");
    assert_eq!(
        stderr,
        "conch-voice: CONCH_CONFIG_DIR must be an absolute path\n"
    );
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_refused_session_stops_it_with_one_line_naming_the_reason_and_exit_1() {
    let private = tempfile::tempdir().unwrap();
    let conchd = Stub::start().await;
    conchd.next_session(Reply::error(404, "channel_not_found"));
    let mut command = conch_voice(private.path());
    command
        .args(["join", "ops", "--server", &conchd.url()])
        .args(NO_DEVICES)
        .env("CONCH_TOKEN", FAKE_LOGIN);
    // Standard input stays open: its end would be a `quit`, and this is about a stop.
    let (code, stdout, stderr) =
        tokio::task::spawn_blocking(move || Running::start(&mut command).exit())
            .await
            .unwrap();
    assert_eq!(code, Some(1));
    assert_eq!(
        stderr,
        "conch-voice: not a member of this channel, or there is no such channel\n"
    );
    assert!(
        stdout.contains("stopped: not a member of this channel, or there is no such channel\n"),
        "{stdout}"
    );
    assert_eq!(conchd.session_requests(), 1);
}

/// Something that listens where a session says LiveKit is, takes each request the SDK
/// makes of it, keeps it, and answers 404.
struct NotLiveKit {
    url: String,
    received: Arc<Mutex<String>>,
}

impl NotLiveKit {
    async fn start() -> Self {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let url = format!("ws://{}", listener.local_addr().unwrap());
        let received = Arc::new(Mutex::new(String::new()));
        let kept = Arc::clone(&received);
        tokio::spawn(async move {
            loop {
                let Ok((mut stream, _)) = listener.accept().await else {
                    return;
                };
                let kept = Arc::clone(&kept);
                tokio::spawn(async move {
                    let mut request = Vec::new();
                    let mut chunk = [0u8; 4096];
                    while !request.windows(4).any(|w| w == b"\r\n\r\n") {
                        match stream.read(&mut chunk).await {
                            Ok(0) | Err(_) => break,
                            Ok(n) => request.extend_from_slice(&chunk[..n]),
                        }
                    }
                    kept.lock()
                        .unwrap()
                        .push_str(&String::from_utf8_lossy(&request));
                    let answer =
                        "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\nConnection: close\r\n\r\n";
                    let _ = stream.write_all(answer.as_bytes()).await;
                });
            }
        });
        Self { url, received }
    }

    fn received(&self) -> String {
        self.received.lock().unwrap().clone()
    }
}

/// Collects a child's output on threads of their own, so that neither pipe fills.
struct Running {
    child: Reaped,
    stdout: Arc<Mutex<String>>,
    stderr: Arc<Mutex<String>>,
}

impl Running {
    fn start(command: &mut Command) -> Self {
        let mut child = Reaped::spawn(command).unwrap();
        let stdout = Arc::new(Mutex::new(String::new()));
        let stderr = Arc::new(Mutex::new(String::new()));
        let (out, kept) = (child.stdout.take().unwrap(), Arc::clone(&stdout));
        std::thread::spawn(move || {
            for line in BufReader::new(out).lines().map_while(Result::ok) {
                let mut kept = kept.lock().unwrap();
                kept.push_str(&line);
                kept.push('\n');
            }
        });
        let (mut err, kept) = (child.stderr.take().unwrap(), Arc::clone(&stderr));
        std::thread::spawn(move || {
            let mut chunk = [0u8; 4096];
            while let Ok(n) = err.read(&mut chunk) {
                if n == 0 {
                    break;
                }
                kept.lock()
                    .unwrap()
                    .push_str(&String::from_utf8_lossy(&chunk[..n]));
            }
        });
        Self {
            child,
            stdout,
            stderr,
        }
    }

    fn stdout(&self) -> String {
        self.stdout.lock().unwrap().clone()
    }

    fn stderr(&self) -> String {
        self.stderr.lock().unwrap().clone()
    }

    /// Waits until `met` is true of what was written to standard output so far.
    fn until(&mut self, what: &str, within: Duration, met: impl Fn(&str) -> bool) {
        let deadline = Instant::now() + within;
        while !met(&self.stdout()) {
            let exited = self.child.try_wait().unwrap();
            assert!(
                exited.is_none() && Instant::now() < deadline,
                "waiting for {what}: exited {exited:?}\nstdout:\n{}\nstderr:\n{}",
                self.stdout().replace("FAKE", "F4KE"),
                self.stderr().replace("FAKE", "F4KE")
            );
            std::thread::sleep(Duration::from_millis(10));
        }
    }

    /// Ends standard input and waits for the process to exit.
    fn end_input(mut self) -> (Option<i32>, String, String) {
        drop(self.child.stdin.take());
        self.exit()
    }

    /// Waits for the process to exit by itself, with its standard input left as it is.
    fn exit(mut self) -> (Option<i32>, String, String) {
        let deadline = Instant::now() + Duration::from_secs(30);
        let code = loop {
            if let Some(status) = self.child.try_wait().unwrap() {
                break status.code();
            }
            if Instant::now() > deadline {
                self.child.kill().unwrap();
                panic!("the process did not exit");
            }
            std::thread::sleep(Duration::from_millis(10));
        };
        // The reader threads see the end of the pipes just after the exit.
        std::thread::sleep(Duration::from_millis(100));
        (code, self.stdout(), self.stderr())
    }
}

/// How many `connection` lines say the join failed, in either mode.
fn failed_joins(stdout: &str) -> usize {
    stdout
        .lines()
        .filter(|line| line.contains("connect_failed") || line.contains("connect failed"))
        .count()
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn with_the_real_sdk_at_trace_level_nothing_written_holds_a_token_or_a_room_name() {
    for json in [true, false] {
        let private = tempfile::tempdir().unwrap();
        let conchd = Stub::start().await;
        let not_livekit = NotLiveKit::start().await;
        conchd.livekit_url(&not_livekit.url);

        let mut command = conch_voice(private.path());
        command
            .args(["join", "ops", "--server", &conchd.url()])
            .args([
                "--mic",
                "tone:440",
                "--sink",
                "count",
                "--log-level",
                "trace",
            ])
            .env("CONCH_TOKEN", FAKE_LOGIN);
        if json {
            command.arg("--json");
        }
        let (code, stdout, stderr) = tokio::task::spawn_blocking(move || {
            let mut running = Running::start(&mut command);
            // Two joins that fail: the second with a session, and a token, of its own.
            running.until("two failed joins", Duration::from_secs(60), |stdout| {
                failed_joins(stdout) >= 2
            });
            // A press while not connected, for good measure, and then the end of input.
            let stdin = running.child.stdin.as_mut().unwrap();
            stdin.write_all(b"down\nnonsense typed here\n").unwrap();
            stdin.flush().unwrap();
            running.until(
                "the press to be refused",
                Duration::from_secs(10),
                |stdout| stdout.contains("press_ignored") || stdout.contains("press ignored"),
            );
            running.end_input()
        })
        .await
        .unwrap();

        assert_eq!(code, Some(0), "the end of input is a clean exit: {stderr}");

        // The SDK really was given the tokens, and really presented them where the session
        // said LiveKit was: this is the traffic that its trace logging describes.
        let presented = not_livekit.received();
        assert!(conchd.session_requests() >= 2);
        for n in [1, 2] {
            assert!(
                presented.contains(&join_token(n)),
                "the SDK did not present the token of session {n}"
            );
        }

        for (what, text) in [("standard output", &stdout), ("standard error", &stderr)] {
            for secret in [FAKE_LOGIN, FAKE_JOIN, FAKE_ROOM] {
                assert!(
                    !text.contains(secret),
                    "json {json}: {what} holds a secret:\n{}",
                    text.replace("FAKE", "F4KE")
                );
            }
            for n in [1, 2] {
                assert!(!text.contains(&room_name(n)), "json {json}: {what}");
            }
            assert!(!text.contains("nonsense typed here"), "json {json}: {what}");
        }
        // The SDK's warnings and errors about the refused joins got through, so the logger
        // is the one in use; nothing of the SDK's below a warning did, though trace was
        // asked for and the SDK logs the whole upgrade request, token and all, at trace.
        assert!(
            stderr.contains("conch-voice: warn: livekit"),
            "json {json}: {stderr}"
        );
        for line in stderr.lines() {
            let record = line
                .strip_prefix("conch-voice: ")
                .unwrap_or_else(|| panic!("a line on standard error that is not a record: {line}"));
            let ours = [
                "livekit",
                "tungstenite",
                "webrtc",
                "reqwest",
                "hyper",
                "rustls",
            ]
            .iter()
            .all(|theirs| !record.contains(theirs));
            assert!(
                ours || record.starts_with("warn: ") || record.starts_with("error: "),
                "json {json}: an SDK record below warn: {line}"
            );
            assert!(
                !record.to_ascii_lowercase().contains("authorization"),
                "json {json}: a request header was logged: {line}"
            );
        }
        if json {
            for line in stdout.lines().filter(|line| line.starts_with('{')) {
                let object: serde_json::Value = serde_json::from_str(line).unwrap();
                assert!(object["event"].is_string(), "{line}");
            }
            assert!(stdout.contains(r#""state":"waiting""#), "{stdout}");
            assert!(
                stdout.contains(r#"{"event":"unknown_command"}"#),
                "{stdout}"
            );
            assert!(stdout.contains(r#"{"event":"connection","state":"closed"}"#));
        }
    }
}

/// A keyboard that is not there, where the configuration is allowed to name one. The name
/// is made up and nothing is at it, so the client finds nothing to open: no test here
/// opens, reads or lists a device under `/dev/input`.
const NO_SUCH_KEYBOARD: &str = "/dev/input/by-id/conch-voice-test-no-such-keyboard-event-kbd";

/// A configuration file that names a key device and a talk key.
fn configure_keys(private: &Path, device: &Path) {
    let directory = private.join("config").join("conch");
    std::fs::create_dir_all(&directory).unwrap();
    write_voice_toml(
        &directory.join("voice.toml"),
        &format!(
            "[keys]\ndevice = \"{}\"\ntalk = \"KEY_F13\"\n",
            device.display()
        ),
    );
}

/// The lines that are about the key device, in either mode.
fn key_device_lines(stdout: &str) -> Vec<&str> {
    stdout
        .lines()
        .filter(|line| line.starts_with("key device ") || line.contains(r#""event":"key_device""#))
        .collect()
}

/// A `join` that stays up: `conchd` issues sessions, and what it calls LiveKit refuses the
/// SDK, so the client waits and tries again for as long as it is left to.
async fn joining(private: &Path, extra: &[&str]) -> (Command, Stub, NotLiveKit) {
    let conchd = Stub::start().await;
    let not_livekit = NotLiveKit::start().await;
    conchd.livekit_url(&not_livekit.url);
    let mut command = conch_voice(private);
    command
        .args(["join", "ops", "--server", &conchd.url()])
        .args(NO_DEVICES)
        .args(extra)
        .env("CONCH_TOKEN", FAKE_LOGIN);
    (command, conchd, not_livekit)
}

#[cfg(target_os = "linux")]
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_key_device_that_cannot_be_opened_is_said_once_and_the_client_runs_on_with_no_input() {
    for json in [false, true] {
        let private = tempfile::tempdir().unwrap();
        let absent = Path::new(NO_SUCH_KEYBOARD);
        assert!(!absent.exists(), "the made-up keyboard must not exist");
        configure_keys(private.path(), absent);
        let extra: &[&str] = if json { &["--json"] } else { &[] };
        let (mut command, _conchd, _not_livekit) = joining(private.path(), extra).await;
        // No standard input at all: with a key device to watch, its end is not a `quit`.
        command.stdin(Stdio::null());

        let (code, stdout, stderr) = tokio::task::spawn_blocking(move || {
            let mut running = Running::start(&mut command);
            // Two failed joins later (more than a second, and several attempts to open
            // the device) the client is still running: `until` fails if it has exited.
            running.until("two failed joins", Duration::from_secs(60), |stdout| {
                failed_joins(stdout) >= 2
            });
            // SIGTERM, as a service manager would send it.
            let ended = Command::new("kill")
                .args(["-TERM", &running.child.id().to_string()])
                .status()
                .unwrap();
            assert!(ended.success());
            running.exit()
        })
        .await
        .unwrap();

        assert_eq!(
            code,
            Some(0),
            "json {json}: a signal is a clean exit: {stderr}"
        );
        let said = key_device_lines(&stdout);
        assert_eq!(
            said.len(),
            1,
            "json {json}: said once, not once an attempt: {stdout}"
        );
        let why = format!("cannot open it: {}", std::io::Error::from_raw_os_error(2));
        if json {
            let object: serde_json::Value = serde_json::from_str(said[0]).unwrap();
            assert_eq!(
                object,
                serde_json::json!({
                    "event": "key_device",
                    "device": absent.display().to_string(),
                    "state": "missing",
                    "reason": "cannot_open",
                    "detail": why,
                    "retrying": true,
                    "presses_refused": false,
                })
            );
        } else {
            assert_eq!(
                said[0],
                format!(
                    "key device {}: {why}; taking down, up, mute, deafen and quit from \
                     standard input, and trying again",
                    absent.display()
                )
            );
            // Line by line, as before: standard output is not a terminal.
            assert!(stdout.contains("you: not connected; "), "{stdout}");
            assert!(stdout.contains("\nconnecting\n"), "{stdout}");
            assert!(!stdout.contains("voice: "), "{stdout}");
        }
        assert!(!stdout.contains('\u{1b}'), "json {json}: {stdout:?}");
    }
}

#[test]
fn the_configuration_cannot_name_a_key_device_that_is_not_under_dev_input() {
    let private = tempfile::tempdir().unwrap();
    // A file that holds a press of the talk key, where the configuration says the keyboard
    // is; and a path that only starts under /dev/input.
    let file = private.path().join("usb-Example-event-kbd");
    let mut press = [0u8; 24];
    press[16] = 1;
    press[18] = 183;
    press[20] = 1;
    std::fs::write(&file, press).unwrap();
    let climbing = Path::new("/dev/input/..").join(file.strip_prefix("/").unwrap());
    for device in [&file, &climbing] {
        configure_keys(private.path(), device);
        let mut command = conch_voice(private.path());
        let (code, stdout, stderr) =
            run(command.args(["join", "ops"]).env("CONCH_TOKEN", FAKE_LOGIN));
        assert_eq!(code, Some(1), "{}", device.display());
        assert_eq!(stdout, "");
        assert!(
            stderr.ends_with(
                "`keys.device`: must be a path under /dev/input/, such as \
                 /dev/input/by-id/...-event-kbd\n"
            ),
            "{stderr}"
        );
    }
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn with_stdin_keys_no_key_device_is_opened_and_the_end_of_input_still_quits() {
    let private = tempfile::tempdir().unwrap();
    configure_keys(private.path(), Path::new(NO_SUCH_KEYBOARD));
    let (mut command, _conchd, _not_livekit) = joining(private.path(), &["--stdin-keys"]).await;

    let (code, stdout, stderr) = tokio::task::spawn_blocking(move || {
        let mut running = Running::start(&mut command);
        running.until("a failed join", Duration::from_secs(60), |stdout| {
            failed_joins(stdout) >= 1
        });
        running.end_input()
    })
    .await
    .unwrap();

    assert_eq!(code, Some(0), "the end of input is a clean exit: {stderr}");
    assert!(key_device_lines(&stdout).is_empty(), "{stdout}");
    assert!(stdout.ends_with("left voice\n"), "{stdout}");
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn with_a_key_device_the_end_of_standard_input_is_a_release_and_the_client_runs_on() {
    let private = tempfile::tempdir().unwrap();
    configure_keys(private.path(), Path::new(NO_SUCH_KEYBOARD));
    let (mut command, _conchd, _not_livekit) = joining(private.path(), &[]).await;

    let (code, stdout, stderr) = tokio::task::spawn_blocking(move || {
        let mut running = Running::start(&mut command);
        running.until("a failed join", Duration::from_secs(60), |stdout| {
            failed_joins(stdout) >= 1
        });
        {
            let stdin = running.child.stdin.as_mut().unwrap();
            stdin.write_all(b"down\n").unwrap();
            stdin.flush().unwrap();
        }
        // The end of standard input: with a key device watched it is a release and no
        // more, so a wrapper that dies after `down` cannot leave the gate open, and the
        // client runs on, driven by the device.
        drop(running.child.stdin.take());
        assert!(
            exit_within(&mut running.child, Duration::from_secs(2)).is_none(),
            "the end of standard input was taken as a quit"
        );
        // A signal is still a clean exit.
        signal(&running.child, "TERM");
        running.exit()
    })
    .await
    .unwrap();

    assert_eq!(code, Some(0), "a signal is a clean exit: {stderr}");
    assert!(stdout.ends_with("left voice\n"), "{stdout}");
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_line_that_is_not_text_is_not_a_command_and_the_reading_goes_on() {
    let private = tempfile::tempdir().unwrap();
    let (mut command, _conchd, _not_livekit) = joining(private.path(), &[]).await;

    let (code, stdout, stderr) = tokio::task::spawn_blocking(move || {
        let mut running = Running::start(&mut command);
        running.until("a failed join", Duration::from_secs(60), |stdout| {
            failed_joins(stdout) >= 1
        });
        {
            let stdin = running.child.stdin.as_mut().unwrap();
            // No UTF-8 here: the line is not a command, and it is not repeated. The
            // reading does not end for it: the `quit` after it is still heard.
            stdin.write_all(b"\xff\xfe\x00\nquit\n").unwrap();
            stdin.flush().unwrap();
        }
        running.exit()
    })
    .await
    .unwrap();

    assert_eq!(code, Some(0), "quit was heard after it: {stderr}");
    assert!(stdout.contains("unknown command"), "{stdout}");
    assert!(stdout.ends_with("left voice\n"), "{stdout}");
}

#[test]
fn keys_refuses_when_standard_output_is_not_a_terminal() {
    let private = tempfile::tempdir().unwrap();
    // Not a keyboard, and not there: nothing could be read even if the refusal failed.
    let absent = private.path().join("absent-event-kbd");
    let mut command = conch_voice(private.path());
    let (code, stdout, stderr) = run(command.arg("keys").arg(&absent));
    assert_eq!(code, Some(2));
    assert_eq!(stdout, "", "not even the warning goes into a pipe");
    assert_eq!(
        stderr,
        "conch-voice: keys shows every key pressed and writes only to a terminal: standard \
         output is not one\n"
    );
}

/// One word of a shell command line.
fn quoted(text: &str) -> String {
    format!("'{}'", text.replace('\'', "'\\''"))
}

/// How long a run on a terminal may take before it is killed and the test fails.
const TERMINAL_BOUND: Duration = Duration::from_secs(60);

/// Runs a shell command line under script(1) from util-linux, which gives it a terminal
/// for standard input, output and error (the line may then redirect any of them), and
/// returns its exit code and everything written to that terminal, with the terminal's
/// carriage returns taken out.
///
/// # Panics
///
/// If the command has not ended within [`TERMINAL_BOUND`]: a binary that blocks, on a pipe
/// it should never have opened for one, fails the test and does not hang it.
fn on_a_terminal_line(private: &Path, line: &str, token: bool) -> (Option<i32>, String) {
    let mut command = Command::new("script");
    command
        .args(["--quiet", "--return", "--command", line, "/dev/null"])
        .env_clear()
        .env("HOME", private.join("home"))
        .env("XDG_CONFIG_HOME", private.join("config"))
        .env("SHELL", "/bin/sh")
        // Held open and never written to: the end of input would be a `quit`.
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped());
    if token {
        command.env("CONCH_TOKEN", FAKE_LOGIN);
    }
    let mut child = Reaped::spawn(&mut command)
        .expect("script(1) from util-linux is needed to give the binary a terminal");
    let stdin = child.stdin.take();
    let mut terminal = child.stdout.take().unwrap();
    let reader = std::thread::spawn(move || {
        let mut written = Vec::new();
        let _ = terminal.read_to_end(&mut written);
        written
    });
    let deadline = Instant::now() + TERMINAL_BOUND;
    let status = loop {
        if let Some(status) = child.try_wait().unwrap() {
            break Some(status);
        }
        if Instant::now() > deadline {
            // With script gone its terminal is gone, and the command under it is hung up.
            child.kill().unwrap();
            child.wait().unwrap();
            break None;
        }
        std::thread::sleep(Duration::from_millis(10));
    };
    drop(stdin);
    let written = String::from_utf8_lossy(&reader.join().unwrap()).replace('\r', "");
    let Some(status) = status else {
        panic!("`{line}` did not end within {TERMINAL_BOUND:?}; it wrote:\n{written}");
    };
    (status.code(), written)
}

/// Runs the binary with these arguments on a terminal, as [`on_a_terminal_line`] does.
fn on_a_terminal(private: &Path, args: &[&str], token: bool) -> (Option<i32>, String) {
    let line = std::iter::once(BIN)
        .chain(args.iter().copied())
        .map(quoted)
        .collect::<Vec<_>>()
        .join(" ");
    on_a_terminal_line(private, &line, token)
}

#[test]
#[cfg_attr(target_os = "macos", ignore = "requires script(1) from util-linux")]
fn on_a_terminal_keys_says_what_it_will_show_and_only_then_tries_the_device() {
    let private = tempfile::tempdir().unwrap();
    let absent = private.path().join("absent-event-kbd");
    let device = absent.display().to_string();
    let (code, written) = on_a_terminal(private.path(), &["keys", &device], false);

    let failure = format!(
        "conch-voice: key device {device}: cannot open it: {}\n",
        std::io::Error::from_raw_os_error(2)
    );
    // The whole warning, and after it the failure to open the device, which is not there.
    assert_eq!(
        written,
        format!("{}{failure}", conch_voice::keys::warning(&device))
    );
    assert!(written.contains("EVERY key pressed"), "{written}");
    assert_eq!(code, Some(1));
}

#[cfg_attr(target_os = "macos", ignore = "requires script(1) from util-linux")]
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn on_a_terminal_the_status_is_redrawn_in_place_and_with_json_it_is_not() {
    let reason = "not a member of this channel, or there is no such channel";
    for json in [false, true] {
        let private = tempfile::tempdir().unwrap();
        let conchd = Stub::start().await;
        conchd.next_session(Reply::error(404, "channel_not_found"));
        let url = conchd.url();
        let directory = private.path().to_owned();
        let (code, written) = tokio::task::spawn_blocking(move || {
            let mut args = vec!["join", "ops", "--server", &url];
            args.extend(NO_DEVICES);
            if json {
                args.push("--json");
            }
            on_a_terminal(&directory, &args, true)
        })
        .await
        .unwrap();
        assert_eq!(code, Some(1), "{written:?}");
        assert!(
            written.ends_with(&format!("conch-voice: {reason}\n")),
            "{written:?}"
        );

        if json {
            assert!(!written.contains('\u{1b}'), "{written:?}");
            assert!(
                written.contains(r#"{"event":"connection","state":"connecting"}"#),
                "{written:?}"
            );
            continue;
        }
        // Drawn once where the cursor was, and then over itself, four lines up each time.
        assert!(
            written.contains("\u{1b}[?7l\u{1b}[2Kvoice: starting\n"),
            "{written:?}"
        );
        assert!(
            written.contains("\u{1b}7\u{1b}[4A\u{1b}[?7l\u{1b}[2Kvoice: connecting\n"),
            "{written:?}"
        );
        let last = format!(
            "\u{1b}7\u{1b}[4A\u{1b}[?7l\u{1b}[2Kvoice: stopped: {reason}\n\
             \u{1b}[2Kyou: not connected; listening only: this session may not transmit; \
             no microphone\n"
        );
        assert!(written.contains(&last), "{written:?}");
        // No line of the line-by-line output is there.
        assert!(!written.contains("\nconnecting\n"), "{written:?}");
        assert!(
            !written.contains(&format!("\nstopped: {reason}\n")),
            "{written:?}"
        );
    }
}

/// Sends a signal to a child with the system's `kill`: the standard library can only kill.
fn signal(child: &Child, name: &str) {
    let status = Command::new("kill")
        .args([&format!("-{name}"), &child.id().to_string()])
        .status()
        .unwrap();
    assert!(status.success(), "kill -{name} failed");
}

/// The longest the test waits for anything about the client before it gives up and kills
/// it: a watchdog for cleanup, not a measure of how fast the client is.
const WATCHDOG: Duration = Duration::from_secs(60);

/// How long the client may take to leave once its standard output is blocked on the full
/// pipe. Its own bounded waits add up to about 3.5 s (a connection attempt 2 s alongside
/// the reports' 3 s, then the last lines' 1 s, and the gate's half second), measured the
/// same under a load of seventy. A wait of its own that is not bounded, or one on the
/// pipe, takes longer than that or for ever: this is the "within a few seconds" the test
/// stands for.
const LEAVE_WITHIN: Duration = Duration::from_secs(10);

/// Whether a thread of the child is blocked writing to a pipe right now: the kernel's
/// `wchan`, the place in the kernel it sleeps at, in `/proc/<pid>/task/<tid>/wchan`
/// (`anon_pipe_write` or `pipe_wait_writable`, by kernel). The client's only writes to a
/// pipe that can fill are those to its standard output (the test's standard input and
/// the stub are read or answered, not blocked on), so this is its writer, on a full pipe
/// nobody reads. A kernel that shows `0` for every wait makes this never true; the caller
/// then fails with that said.
fn blocked_writing_a_pipe(child: &Child) -> bool {
    let dir = format!("/proc/{}/task", child.id());
    let Ok(tasks) = std::fs::read_dir(dir) else {
        return false;
    };
    tasks.filter_map(Result::ok).any(|task| {
        std::fs::read_to_string(task.path().join("wchan"))
            .is_ok_and(|wchan| wchan.contains("pipe_write") || wchan.contains("pipe_wait_writable"))
    })
}

/// Waits until the client's standard output is blocked on a full pipe, which is the state
/// this test is about: seen on two samples in a row, a few milliseconds apart, so that a
/// write that is merely in progress does not count. Nothing is guessed from how long it
/// ought to take, so a loaded machine only makes this take longer. `Err` with what to say
/// if the client leaves, or the pipe is not blocked within [`WATCHDOG`]; the caller kills
/// and reaps the child before it fails.
fn wait_until_output_is_blocked(child: &mut Child) -> Result<(), String> {
    let began = Instant::now();
    let mut seen = false;
    loop {
        if child.try_wait().unwrap().is_some() {
            return Err("the client left by itself".to_owned());
        }
        if began.elapsed() > WATCHDOG {
            return Err(format!(
                "no thread of the client was blocked writing a pipe within {WATCHDOG:?} \
                 (the kernel must show a wait channel in /proc/<pid>/task/<tid>/wchan)"
            ));
        }
        let blocked = blocked_writing_a_pipe(child);
        if blocked && seen {
            return Ok(());
        }
        seen = blocked;
        std::thread::sleep(Duration::from_millis(5));
    }
}

/// Waits for a child to exit by itself, for at most `within`. `None` if it did not.
fn exit_within(child: &mut Child, within: Duration) -> Option<(Option<i32>, Duration)> {
    let began = Instant::now();
    while began.elapsed() < within {
        if let Some(status) = child.try_wait().unwrap() {
            return Some((status.code(), began.elapsed()));
        }
        std::thread::sleep(Duration::from_millis(10));
    }
    None
}

/// Linux makes a pipe of pages, and no page is smaller than this.
const LEAST_PAGE: usize = 4096;

/// How many more bytes the pipe that `writer` writes into takes without blocking, written
/// one line feed at a time and counted up to [`LEAST_PAGE`]. A pipe with a page free takes
/// at least a page. A full one takes only what is left of its last page, which is less
/// than the line its blocked writer is waiting to write: whatever size the pipe is, this
/// tells the two apart. It makes the pipe's open file nonblocking for every handle on it,
/// so it is called only once nobody else writes through it, within a tokio runtime.
fn room_left(writer: std::io::PipeWriter) -> usize {
    let nonblocking = tokio::net::unix::pipe::Sender::from_owned_fd(writer.into())
        .and_then(tokio::net::unix::pipe::Sender::into_nonblocking_fd)
        .unwrap();
    let mut pipe = std::fs::File::from(nonblocking);
    let mut room = 0;
    while room < LEAST_PAGE {
        match pipe.write(b"\n") {
            Ok(written) => {
                assert_eq!(written, 1);
                room += written;
            }
            Err(error) if error.kind() == std::io::ErrorKind::WouldBlock => break,
            Err(error) => panic!("measuring the pipe: {error}"),
        }
    }
    room
}

/// The real process, with a standard output that is a pipe nobody reads. The client fills
/// it (each line that is not a command is answered with one, and thirty thousand of them
/// are far more than a pipe and the queue behind it hold). It must still leave on a
/// signal, and on the end of its standard input, within a few seconds, and cleanly.
#[cfg_attr(
    target_os = "macos",
    ignore = "observes the blocked writer via Linux /proc"
)]
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_standard_output_nobody_reads_cannot_keep_the_process_from_leaving() {
    for way in ["TERM", "INT", "the end of standard input"] {
        let private = tempfile::tempdir().unwrap();
        let conchd = Stub::start().await;
        let not_livekit = NotLiveKit::start().await;
        conchd.livekit_url(&not_livekit.url);

        // The test keeps a second handle on the client's end of its standard output, to
        // measure, once the client is gone, whether the pipe was full.
        let (mut stdout, client_end) = std::io::pipe().unwrap();
        let test_end = client_end.try_clone().unwrap();
        let mut command = conch_voice(private.path());
        command
            .args(["join", "ops", "--server", &conchd.url(), "--json"])
            .args(NO_DEVICES)
            .env("CONCH_TOKEN", FAKE_LOGIN)
            .stdout(client_end)
            // What it logs about the joins that fail is not what this is about.
            .stderr(Stdio::null());
        let (exited, room, unread) = tokio::task::spawn_blocking(move || {
            let mut child = Reaped::spawn(&mut command).unwrap();
            // The command holds the client's end too: the pipe ends when the client's does.
            drop(command);
            let mut stdin = child.stdin.take().unwrap();
            let junk = b"junk\n".repeat(30_000);
            stdin.write_all(&junk).unwrap();
            stdin.flush().unwrap();
            // Not a guess at how long the client needs: it is waited for until its writer
            // is blocked on the full pipe nobody reads. A readiness that fails kills and
            // reaps the client before the test does.
            if let Err(why) = wait_until_output_is_blocked(&mut child) {
                let _ = child.kill();
                let _ = child.wait();
                panic!("{way}: {why}");
            }

            if way == "the end of standard input" {
                drop(stdin);
            } else {
                signal(&child, way);
                // Standard input stays open: it is the signal that is being tried.
                std::mem::forget(stdin);
            }
            let exited = exit_within(&mut child, WATCHDOG);
            if exited.is_none() {
                child.kill().unwrap();
                child.wait().unwrap();
            }
            let room = room_left(test_end);
            // What was in the pipe all along, read only now that the client is gone, and
            // without the line feeds that measured it.
            let mut unread = Vec::new();
            stdout.read_to_end(&mut unread).unwrap();
            unread.truncate(unread.len() - room);
            (exited, room, unread)
        })
        .await
        .unwrap();

        let (code, took) = exited.unwrap_or_else(|| {
            panic!(
                "{way}: still running {WATCHDOG:?} later, with nobody reading its standard output"
            )
        });
        eprintln!("{way}: left after {took:?}");
        assert_eq!(code, Some(0), "{way}: a clean exit");
        assert!(took < LEAVE_WITHIN, "{way}: {took:?}");
        // The pipe really was full: when the client left it had no room for a line, whatever
        // size the pipe was.
        assert!(
            room < LEAST_PAGE,
            "{way}: the pipe was not full: it took {room} bytes more, with {} in it",
            unread.len()
        );
        let unread = String::from_utf8_lossy(&unread);
        assert!(unread.contains(r#"{"event":"unknown_command"}"#), "{way}");
        assert!(!unread.contains(FAKE_LOGIN), "{way}");
    }
}

/// What `keys` says when it refuses for want of a terminal.
const NOT_A_TERMINAL: &str = "conch-voice: keys shows every key pressed and writes only to a \
                              terminal: standard output is not one\n";

#[test]
#[cfg_attr(target_os = "macos", ignore = "requires script(1) from util-linux")]
fn keys_looks_at_standard_output_and_at_nothing_else_to_decide_whether_to_write() {
    let private = tempfile::tempdir().unwrap();
    // Not a keyboard, and not there: nothing could be read whatever `keys` decided.
    let absent = private.path().join("absent-event-kbd");
    let device = absent.display().to_string();
    let keys = format!("{} keys {}", quoted(BIN), quoted(&device));
    let failure = format!(
        "conch-voice: key device {device}: cannot open it: {}\n",
        std::io::Error::from_raw_os_error(2)
    );
    let warning = conch_voice::keys::warning(&device);

    // Standard input and standard error are a terminal, and standard output is a file:
    // it refuses, and nothing at all is put in the file.
    let file = private.path().join("redirected.txt");
    let (code, written) = on_a_terminal_line(
        private.path(),
        &format!("{keys} > {}", quoted(file.to_str().unwrap())),
        false,
    );
    assert_eq!(code, Some(2), "{written}");
    assert_eq!(written, NOT_A_TERMINAL);
    assert_eq!(std::fs::read(&file).unwrap(), b"", "not a byte in the file");

    // The same through a pipe to a program that writes to the terminal.
    let (code, written) = on_a_terminal_line(private.path(), &format!("{keys} | /bin/cat"), false);
    assert_eq!(written, NOT_A_TERMINAL);
    // The shell reports the last command of the pipe, which is `cat`.
    assert_eq!(code, Some(0));

    // Standard output is a terminal and standard error is a file: it runs. What it looks
    // at is where the keys would be written, and nothing else.
    let errors = private.path().join("errors.txt");
    let (code, written) = on_a_terminal_line(
        private.path(),
        &format!("{keys} 2> {}", quoted(errors.to_str().unwrap())),
        false,
    );
    assert_eq!(code, Some(1), "{written}");
    assert_eq!(written, warning);
    assert_eq!(std::fs::read_to_string(&errors).unwrap(), failure);

    // Standard output is a terminal and standard input is not: it runs.
    let (code, written) = on_a_terminal_line(private.path(), &format!("{keys} < /dev/null"), false);
    assert_eq!(code, Some(1), "{written}");
    assert_eq!(written, format!("{warning}{failure}"));
}

#[test]
#[cfg_attr(target_os = "macos", ignore = "requires script(1) from util-linux")]
fn on_a_terminal_keys_refuses_a_file_and_a_pipe_itself_and_reads_nothing_from_them() {
    use std::fs::OpenOptions;
    let private = tempfile::tempdir().unwrap();
    // A press of KEY_RIGHTCTRL, which `keys` would show as `key 97` if it read it.
    let mut press = [0u8; 24];
    press[16] = 1;
    press[18] = 97;
    press[20] = 1;

    // An existing file that holds the press.
    let file = private.path().join("usb-File-event-kbd");
    std::fs::write(&file, press).unwrap();
    // An existing pipe that holds the press. This test has it open for reading and for
    // writing, so that nothing here can block on it: a binary that opened it would get it
    // open at once, read the press, show it, and then wait for ever for the next one.
    let pipe = private.path().join("usb-Pipe-event-kbd");
    let made = Command::new("mkfifo").arg(&pipe).status().unwrap();
    assert!(made.success());
    let mut held = OpenOptions::new()
        .read(true)
        .write(true)
        .open(&pipe)
        .unwrap();
    held.write_all(&press).unwrap();

    for device in [&file, &pipe] {
        let device = device.display().to_string();
        // Within a bound: a binary that blocks on the pipe fails this, and does not hang it.
        let (code, written) = on_a_terminal(private.path(), &["keys", &device], false);
        // The refusal is the binary's own, in its own words, after the whole warning.
        assert_eq!(
            written,
            format!(
                "{}conch-voice: key device {device}: refused: it is not under /dev/input\n",
                conch_voice::keys::warning(&device)
            )
        );
        assert_eq!(code, Some(1));
        assert!(!written.contains("key 97"), "{written}");
        assert!(!written.contains("Reading."), "{written}");
    }

    // Nothing was taken from the pipe: the press is still in it, in front of this marker.
    let marker = [0xa5u8; 24];
    held.write_all(&marker).unwrap();
    let mut left = [0u8; 96];
    let count = held.read(&mut left).unwrap();
    assert_eq!(left[..count], [press, marker].concat()[..]);
    // And no option asks for another rule: there is none
    // to ask for.
    for option in ["--any-file", "--rule=any", "--no-check"] {
        let mut command = conch_voice(private.path());
        let (code, stdout, _) = run(command.args(["keys", option]).arg(&file));
        assert_eq!(code, Some(2), "{option}");
        assert_eq!(stdout, "", "{option}");
    }
}

/// `devices --json` as the process: with no PipeWire server to reach (a socket that is not
/// there), one line of JSON, the exit code 0 whatever became of `voice.toml`, and no
/// keyboard text.
#[test]
fn devices_json_is_one_line_and_exits_0_for_a_valid_a_refused_and_a_missing_file() {
    use std::os::unix::fs::PermissionsExt;
    let private = tempfile::tempdir().unwrap();
    let config = private.path().join("conch");
    std::fs::create_dir(&config).unwrap();
    let toml = config.join("voice.toml");
    let json = |private: &Path, config: &Path| {
        let mut command = conch_voice(private);
        command
            .env("CONCH_CONFIG_DIR", config)
            .env("XDG_RUNTIME_DIR", private)
            .env("PIPEWIRE_REMOTE", "conch-voice-test-no-such-socket");
        let (code, stdout, stderr) = run(command.args(["devices", "--json"]));
        // libpipewire logs to standard error itself when it cannot load its own
        // configuration (as on a machine without PipeWire installed, like CI): those
        // lines are its, not conch-voice's, and are left out of what is checked.
        let ours: String = stderr
            .lines()
            .filter(|line| !line.starts_with('[') || line.get(2..4) != Some("]["))
            .map(|line| format!("{line}\n"))
            .collect();
        (code, stdout, ours)
    };
    let document = |stdout: &str| -> serde_json::Value {
        assert_eq!(stdout.matches('\n').count(), 1, "{stdout:?}");
        assert!(stdout.ends_with('\n'));
        let value: serde_json::Value = serde_json::from_str(stdout).unwrap();
        assert_eq!(value["schema"], "conch.voice_devices.v1");
        assert_eq!(value["pipewire"], "unavailable", "{stdout}");
        assert_eq!(value["microphones"], serde_json::json!([]));
        assert_eq!(value["speakers"], serde_json::json!([]));
        assert!(!stdout.contains("What granting access means"));
        assert!(
            !stdout.contains(private.path().to_str().unwrap()),
            "{stdout}"
        );
        value
    };

    // No file.
    let (code, stdout, stderr) = json(private.path(), &config);
    assert_eq!(code, Some(0));
    assert_eq!(stderr, "");
    assert_eq!(document(&stdout)["config"], "missing");

    // A valid one.
    write_voice_toml(
        &toml,
        "[audio]\ninput = \"speech_out\"\noutput = \"default\"\n",
    );
    let (code, stdout, stderr) = json(private.path(), &config);
    assert_eq!(code, Some(0));
    assert_eq!(stderr, "");
    let value = document(&stdout);
    assert_eq!(value["config"], "ok");
    assert_eq!(value["configured_input"], "speech_out");
    assert!(value.get("configured_output").is_none(), "{stdout}");

    // A refused one: the document says so and one line says why.
    std::fs::set_permissions(&toml, std::fs::Permissions::from_mode(0o666)).unwrap();
    let (code, stdout, stderr) = json(private.path(), &config);
    assert_eq!(code, Some(0));
    assert_eq!(document(&stdout)["config"], "refused");
    assert!(stderr.starts_with("conch-voice: "), "{stderr}");
    assert_eq!(stderr.matches('\n').count(), 1, "{stderr}");

    // No directory at all.
    let mut command = conch_voice(private.path());
    command
        .env_remove("XDG_CONFIG_HOME")
        .env_remove("HOME")
        .env("XDG_RUNTIME_DIR", private.path())
        .env("PIPEWIRE_REMOTE", "conch-voice-test-no-such-socket");
    let (code, stdout, _) = run(command.args(["devices", "--json"]));
    assert_eq!(code, Some(0));
    assert_eq!(document(&stdout)["config"], "none");

    // A mistake on the command line is still 2, and writes no document.
    let (code, stdout, _) = run(conch_voice(private.path()).args(["devices", "--json", "x"]));
    assert_eq!(code, Some(2));
    assert_eq!(stdout, "");
}
