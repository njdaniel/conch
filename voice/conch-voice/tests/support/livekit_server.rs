//! A real LiveKit for the tests that are ignored because they need one: the pinned image in
//! Docker, on loopback, and its room API.
//!
//! It needs Docker, `curl` for the room API, `python3` to sign the tokens (the standard
//! library only) and the ports 7880 to 7882 on loopback, so one test at a time has it.

use std::process::Command;
use std::sync::{Mutex, MutexGuard, PoisonError};
use std::time::Duration;

/// The image `e2e/internal/lkit` pins, by digest.
const IMAGE: &str = "livekit/livekit-server:v1.14.1@sha256:d5156d09b1053fd51a11d4cb568031185813044ea6a93a19363705fa270b1b3c";
const CONTAINER: &str = "conch-voice-live-test";
const KEY: &str = "devkey";
const SECRET: &str = "conch-voice-live-test-fake-secret-0001";
pub const URL: &str = "ws://127.0.0.1:7880";
const API: &str = "http://127.0.0.1:7880/twirp/livekit.RoomService";
pub const ROOM: &str = "live-test";

/// The ports are the machine's, and `cargo test` runs a file's tests side by side.
static ONE_AT_A_TIME: Mutex<()> = Mutex::new(());

/// The LiveKit container, stopped (and so removed) when the test ends however it ends.
pub struct Server {
    _alone: MutexGuard<'static, ()>,
}

impl Server {
    pub fn start() -> Self {
        let alone = ONE_AT_A_TIME.lock().unwrap_or_else(PoisonError::into_inner);
        let _ = Command::new("docker")
            .args(["rm", "-f", CONTAINER])
            .output();
        let keys = format!("{KEY}: {SECRET}");
        let started = Command::new("docker")
            .args([
                "run",
                "-d",
                "--rm",
                "--name",
                CONTAINER,
                "--network",
                "host",
                IMAGE,
            ])
            .args([
                "--dev",
                "--bind",
                "127.0.0.1",
                "--node-ip",
                "127.0.0.1",
                "--keys",
                &keys,
            ])
            .output()
            .expect("docker runs");
        assert!(
            started.status.success(),
            "the LiveKit container did not start: {}",
            String::from_utf8_lossy(&started.stderr)
        );
        let server = Server { _alone: alone };
        server.until_up();
        server
    }

    /// Kills LiveKit without a goodbye and starts it again, with nothing it knew.
    pub fn restart(&self) {
        let restarted = Command::new("docker")
            .args(["restart", "--signal", "KILL", CONTAINER])
            .output()
            .expect("docker runs");
        assert!(
            restarted.status.success(),
            "the LiveKit container did not restart: {}",
            String::from_utf8_lossy(&restarted.stderr)
        );
        self.until_up();
    }

    fn until_up(&self) {
        let deadline = std::time::Instant::now() + Duration::from_secs(30);
        loop {
            let up = Command::new("curl")
                .args([
                    "-s",
                    "-o",
                    "/dev/null",
                    "-w",
                    "%{http_code}",
                    "http://127.0.0.1:7880/",
                ])
                .output()
                .is_ok_and(|out| out.stdout == b"200");
            if up {
                return;
            }
            assert!(
                std::time::Instant::now() < deadline,
                "LiveKit did not come up"
            );
            std::thread::sleep(Duration::from_millis(200));
        }
    }
}

impl Drop for Server {
    fn drop(&mut self) {
        let _ = Command::new("docker").args(["stop", CONTAINER]).output();
    }
}

/// A LiveKit token with these video grants, HS256 with the test's key.
pub fn token(identity: &str, grants: &str) -> String {
    const SIGN: &str = r#"
import base64, hashlib, hmac, json, sys, time
def b64(b): return base64.urlsafe_b64encode(b).rstrip(b"=").decode()
key, secret, identity, grants = sys.argv[1:5]
now = int(time.time())
head = b64(json.dumps({"alg": "HS256", "typ": "JWT"}).encode())
body = b64(json.dumps({"iss": key, "sub": identity, "nbf": now - 10, "exp": now + 600, "video": json.loads(grants)}).encode())
sig = hmac.new(secret.encode(), f"{head}.{body}".encode(), hashlib.sha256).digest()
print(f"{head}.{body}.{b64(sig)}")
"#;
    let out = Command::new("python3")
        .args(["-I", "-c", SIGN, KEY, SECRET, identity, grants])
        .output()
        .expect("python3 runs");
    assert!(
        out.status.success(),
        "{}",
        String::from_utf8_lossy(&out.stderr)
    );
    String::from_utf8(out.stdout).unwrap().trim().to_owned()
}

/// One call of LiveKit's room API, with an admin token for the room.
pub fn api(method: &str, body: &str) -> serde_json::Value {
    let admin = token(
        "admin",
        &format!(r#"{{"roomAdmin": true, "roomList": true, "room": "{ROOM}"}}"#),
    );
    let out = Command::new("curl")
        .args(["-s", "-X", "POST", "-H", "Content-Type: application/json"])
        .args(["-H", &format!("Authorization: Bearer {admin}")])
        .args(["--data", body, &format!("{API}/{method}")])
        .output()
        .expect("curl runs");
    serde_json::from_slice(&out.stdout).unwrap_or_default()
}

/// The source and the id of every track the server holds for the participant.
pub fn tracks(identity: &str) -> Vec<(String, String)> {
    let listed = api("ListParticipants", &format!(r#"{{"room": "{ROOM}"}}"#));
    let text = |value: &serde_json::Value| value.as_str().unwrap_or_default().to_owned();
    listed["participants"]
        .as_array()
        .into_iter()
        .flatten()
        .filter(|p| p["identity"] == identity)
        .flat_map(|p| p["tracks"].as_array().cloned().unwrap_or_default())
        .map(|t| (text(&t["source"]), text(&t["sid"])))
        .collect()
}

/// Sets the participant's publish sources, as conchd does when a grant changes.
pub fn set_sources(identity: &str, sources: &str) {
    let answer = api(
        "UpdateParticipant",
        &format!(
            r#"{{"room": "{ROOM}", "identity": "{identity}", "permission": {{"can_subscribe": true, "can_publish": true, "can_publish_data": true, "can_publish_sources": [{sources}]}}}}"#
        ),
    );
    assert_eq!(answer["identity"], identity, "UpdateParticipant: {answer}");
}
