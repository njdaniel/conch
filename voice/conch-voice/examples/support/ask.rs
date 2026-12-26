//! What a probe says to LiveKit's signalling without the SDK, and what it makes of the answer.
//! Issue #3402.
//!
//! Input: LiveKit's address, a token and a [`Question`]; then the bytes that came back.
//! Output: one HTTP request ([`request`]), and what the answer says ([`answer`]). It owns the
//! form of these messages and nothing else: no connection, no clock, no I/O.
//!
//! The SDK gives up when LiveKit tells it that the room was deleted. Somebody who doesn't want
//! to be cut off can go on, and ask to resume the old connection. That is what this is for. It
//! only speaks plain HTTP to an address of the form `ws://HOST:PORT`: the driver's own LiveKit.

use super::rooms::{Question, Token};

/// Where to connect: the `HOST:PORT` of a `ws://` address, `None` for any other.
pub fn host(url: &str) -> Option<&str> {
    let host = url.strip_prefix("ws://")?.trim_end_matches('/');
    (host.contains(':') && !host.contains(['/', '?', '@', '#'])).then_some(host)
}

/// The request. To reconnect it needs what LiveKit called the participant; `None` if that is
/// missing, or is not a name that LiveKit makes.
pub fn request(
    host: &str,
    token: &Token,
    question: Question,
    participant: Option<&str>,
) -> Option<String> {
    let (path, upgrade) = match question {
        Question::Validate => ("/rtc/validate?protocol=16".to_owned(), "close\r\n"),
        Question::Reconnect => {
            let word = |c: char| c.is_ascii_alphanumeric() || c == '_';
            let sid = participant.filter(|sid| !sid.is_empty() && sid.chars().all(word))?;
            (
                format!("/rtc?protocol=16&auto_subscribe=1&reconnect=1&sid={sid}"),
                // Any 16 bytes in base64 will do for the key: the answer to it isn't checked.
                "Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\n\
                 Sec-WebSocket-Key: AAAAAAAAAAAAAAAAAAAAAA==\r\n",
            )
        }
    };
    let token = token.expose();
    Some(format!(
        "GET {path} HTTP/1.1\r\nHost: {host}\r\nAuthorization: Bearer {token}\r\nConnection: {upgrade}\r\n"
    ))
}

/// What LiveKit answered.
#[derive(Debug, PartialEq, Eq)]
pub struct Answer {
    pub status: u16,
    /// The text of an answer that is not 101; else what the first message on the new
    /// connection is, "" if none was read.
    pub says: String,
}

/// What the bytes read so far say; `None` if they don't reach the end of the header. `over` is
/// whether nothing more will come. The second value is whether more is worth waiting for.
pub fn answer(read: &[u8], over: bool) -> Option<(Answer, bool)> {
    let end = read.windows(4).position(|four| four == b"\r\n\r\n")?;
    let (head, rest) = (&read[..end], &read[end + 4..]);
    let head = String::from_utf8_lossy(head);
    let status = head.split(' ').nth(1)?.parse().ok()?;
    if status != 101 {
        // LiveKit may keep the connection open after a refusal, so the end is where it said.
        let length = head.lines().find_map(|line| {
            let (name, value) = line.split_once(':')?;
            let length = value.trim().parse::<usize>().ok()?;
            name.eq_ignore_ascii_case("content-length")
                .then_some(length)
        });
        let whole = over || length.is_some_and(|length| rest.len() >= length);
        let says = String::from_utf8_lossy(rest).trim().to_owned();
        return Some((Answer { status, says }, !whole));
    }
    let says = first_message(rest).unwrap_or_default().to_owned();
    let more = says.is_empty() && !over;
    Some((Answer { status, says }, more))
}

/// What the first message of a WebSocket is, once enough of it is there. LiveKit's messages
/// are a `SignalResponse`, of which one field is set: its number says which
/// (livekit-protocol 0.8.0, `signal_response::Message`).
fn first_message(data: &[u8]) -> Option<&'static str> {
    let (kind, short) = (data.first()? & 0x0f, data.get(1)? & 0x7f);
    let payload = match short {
        126 => 4,
        127 => 10,
        _ => 2,
    };
    match kind {
        8 => return Some("closed"),
        2 if short > 0 => {}
        _ => return Some("something else"),
    }
    // A field's number is above its three lowest bits, seven bits to a byte.
    let (low, high) = (u32::from(*data.get(payload)?), data.get(payload + 1));
    let tag = if low < 0x80 {
        low
    } else {
        (low & 0x7f) | (u32::from(*high?) << 7)
    };
    Some(match tag >> 3 {
        1 => "join",
        8 => "leave",
        19 => "reconnect",
        _ => "something else",
    })
}

#[cfg(test)]
mod tests {
    use super::super::rooms::{Command, parse};
    use super::*;

    fn token() -> Token {
        match parse("join 0 listen fake-room fake-token") {
            Ok(Command::Join { join, .. }) => join.token,
            other => panic!("{other:?}"),
        }
    }

    #[test]
    fn only_a_plain_address_is_asked() {
        for (url, want) in [
            ("ws://127.0.0.1:7880", Some("127.0.0.1:7880")),
            ("ws://127.0.0.1:7880/", Some("127.0.0.1:7880")),
            ("wss://127.0.0.1:7880", None),
            ("ws://127.0.0.1", None),
            ("ws://a@b:1", None),
            ("ws://127.0.0.1:7880/rtc", None),
            ("", None),
        ] {
            assert_eq!(host(url), want, "{url}");
        }
    }

    #[test]
    fn requests_carry_the_token_in_a_header_only() {
        let ask = |question, sid| request("h:1", &token(), question, sid);
        let validate = ask(Question::Validate, None).unwrap_or_default();
        assert!(validate.starts_with("GET /rtc/validate?protocol=16 HTTP/1.1\r\nHost: h:1\r\n"));
        assert!(!validate.contains("Upgrade"));
        let again = ask(Question::Reconnect, Some("PA_x1")).unwrap_or_default();
        let line = again.lines().next().unwrap_or_default();
        assert!(line.contains("&reconnect=1&sid=PA_x1 "), "{line}");
        assert!(again.contains("\r\nUpgrade: websocket\r\n"));
        for text in [&validate, &again] {
            assert_eq!(text.matches("fake-token").count(), 1);
            assert!(text.contains("\r\nAuthorization: Bearer fake-token\r\n"));
            assert!(text.ends_with("\r\n\r\n"));
        }
        for sid in [None, Some(""), Some("PA_x&admin=1"), Some("PA_x\r\n")] {
            assert_eq!(ask(Question::Reconnect, sid), None, "{sid:?}");
        }
    }

    /// What it is, the bytes, whether nothing more comes; and the status, the words and whether
    /// more is worth waiting for.
    type Case = (
        &'static str,
        Vec<u8>,
        bool,
        Option<(u16, &'static str, bool)>,
    );

    #[test]
    fn answers_are_read_as_far_as_they_go() {
        let gone = b"HTTP/1.1 404 Not Found\r\nA: b\r\n\r\nrequested room does not exist\n";
        let up = |frame: &[u8]| {
            let mut all = b"HTTP/1.1 101 Switching Protocols\r\nA: b\r\n\r\n".to_vec();
            all.extend_from_slice(frame);
            all
        };
        let long = [&[0x82, 126, 1, 0, 0x0a][..], &[0; 255]].concat();
        let cases: [Case; 16] = [
            ("nothing", vec![], true, None),
            ("half a header", b"HTTP/1.1 404 Not".to_vec(), true, None),
            ("no status", b"hello\r\n\r\n".to_vec(), true, None),
            (
                "a refusal",
                gone.to_vec(),
                true,
                Some((404, "requested room does not exist", false)),
            ),
            (
                "one that may go on",
                gone[..36].to_vec(),
                false,
                Some((404, "requ", true)),
            ),
            (
                "one that says how long it is",
                b"HTTP/1.1 404 Not Found\r\ncontent-length: 5\r\n\r\ngone\n".to_vec(),
                false,
                Some((404, "gone", false)),
            ),
            (
                "one that is not that long yet",
                b"HTTP/1.1 404 Not Found\r\nContent-Length: 6\r\n\r\ngone\n".to_vec(),
                false,
                Some((404, "gone", true)),
            ),
            ("no message yet", up(&[]), false, Some((101, "", true))),
            ("none ever", up(&[]), true, Some((101, "", false))),
            ("half a frame", up(&[0x82]), false, Some((101, "", true))),
            (
                "join",
                up(&[0x82, 2, 0x0a, 0]),
                false,
                Some((101, "join", false)),
            ),
            ("a long join", up(&long), false, Some((101, "join", false))),
            (
                "leave",
                up(&[0x82, 2, 0x42, 0]),
                false,
                Some((101, "leave", false)),
            ),
            (
                "reconnect",
                up(&[0x82, 3, 0x9a, 1, 0]),
                false,
                Some((101, "reconnect", false)),
            ),
            (
                "another message",
                up(&[0x82, 3, 0x82, 1, 0]),
                false,
                Some((101, "something else", false)),
            ),
            (
                "the end",
                up(&[0x88, 0]),
                false,
                Some((101, "closed", false)),
            ),
        ];
        for (what, read, over, want) in cases {
            let got = answer(&read, over);
            let got = got
                .as_ref()
                .map(|(a, more)| (a.status, a.says.as_str(), *more));
            assert_eq!(got, want, "{what}");
        }
    }
}
