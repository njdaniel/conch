//! Commands to a probe that holds several rooms, which room is in what state, and the tokens
//! that every join was given.
//!
//! Input: one line of text per command ([`parse`]), what happened to a room ([`Slots`]), and
//! tokens ([`Wallet`]). Output: a [`Command`], or why the line is not one; whether a command
//! fits the room's state; and a token that was kept. It owns the state of each room's slot and
//! the tokens, and nothing else: no LiveKit, no clock, no I/O.
//!
//! A line may hold a join token and a room's name. Neither is in any error here, and the
//! `Debug` form of a [`Token`] or a [`RoomName`] does not show it.

use std::collections::HashMap;
use std::fmt;

use super::marker::{MAX_SLOTS, SPEAKERS, UTTERANCES};

/// Rooms are named by an index below this, on standard input and in every line of output.
pub const MAX_ROOMS: usize = 7;

/// A join token. Only [`Token::expose`] shows it.
#[derive(Clone, PartialEq, Eq)]
pub struct Token(String);

impl Token {
    pub fn expose(&self) -> &str {
        &self.0
    }
}

impl fmt::Debug for Token {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("Token([redacted])")
    }
}

/// A room's name, which the probe needs only to keep it out of its output.
#[derive(Clone, PartialEq, Eq)]
pub struct RoomName(String);

impl RoomName {
    pub fn expose(&self) -> &str {
        &self.0
    }
}

impl fmt::Debug for RoomName {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("RoomName([redacted])")
    }
}

/// What a track that is published carries.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Content {
    /// Steady tones, in hertz.
    Tones(Vec<u32>),
    /// Silence, and each [`Say`] when it is asked for.
    Coded,
}

/// One utterance of the coded signal.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Say {
    /// The speaker's number in the code, below [`SPEAKERS`].
    pub speaker: usize,
    /// Below [`UTTERANCES`].
    pub utterance: usize,
    /// The length in slots of 100 ms, from 1 to [`MAX_SLOTS`].
    pub slots: usize,
    /// A second copy in the same track, this many frames of 10 ms later.
    pub copy_frames: Option<usize>,
}

/// What to do in a room that is joined.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Join {
    /// `None` publishes nothing and only listens.
    pub publish: Option<Content>,
    pub token: Token,
    pub name: RoomName,
}

/// One of the tokens that a join was given.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Which {
    /// The one it joined with.
    First,
    /// One that LiveKit sent it while it was connected, counted from 0.
    Refreshed(usize),
}

impl fmt::Display for Which {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::First => f.write_str("first"),
            Self::Refreshed(n) => write!(f, "refreshed={n}"),
        }
    }
}

/// A token that an earlier join of a room was given.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Kept {
    pub room: usize,
    /// Which join of the room, counted from 1 as in the output.
    pub session: u32,
    pub which: Which,
}

/// What to ask LiveKit about a token, without the SDK.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Question {
    /// Whether it would let the holder in. LiveKit only answers.
    Validate,
    /// To resume the connection the token's join had, as the same participant.
    Reconnect,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Command {
    /// `join ROOM publish=HZ[+HZ...] NAME TOKEN`, `join ROOM coded NAME TOKEN` or
    /// `join ROOM listen NAME TOKEN`
    Join { room: usize, join: Join },
    /// `again ROOM SESSION first|refreshed=N coded|listen`: joins the room once more with a
    /// token that its join number SESSION was given, whether or not that is still allowed
    Again {
        kept: Kept,
        publish: Option<Content>,
    },
    /// `ask ROOM SESSION first|refreshed=N validate|reconnect`
    Ask { kept: Kept, question: Question },
    /// `leave ROOM`
    Leave { room: usize },
    /// `mute ROOM`
    Mute { room: usize },
    /// `unmute ROOM`
    Unmute { room: usize },
    /// `say ROOM SPEAKER UTTERANCE SLOTS [copy=MS]`, in a room joined with `coded`
    Say { room: usize, say: Say },
    /// `report`: the process's statistics, and every joined room's
    Report,
    /// `quit`
    Quit,
}

/// Why a line is not a command. No variant holds any part of the line.
#[derive(Clone, Copy, Debug, PartialEq, Eq, thiserror::Error)]
pub enum CommandError {
    #[error("not a command: expected join, again, ask, leave, mute, unmute, say, report or quit")]
    Unknown,
    #[error("the first argument must be a room's index, from 0 to 6")]
    Room,
    #[error("join needs publish=HZ[+HZ...], coded or listen after the room's index")]
    Publish,
    #[error("join needs the room's name and a token")]
    Token,
    #[error("expected the number of an earlier join of the room, then first or refreshed=N")]
    Kept,
    #[error("again needs coded or listen at the end")]
    Again,
    #[error("ask needs validate or reconnect at the end")]
    Question,
    #[error("say needs a speaker, an utterance and a length that the code has")]
    Say,
    #[error("copy= needs a number of milliseconds above zero, a multiple of 10")]
    Copy,
    #[error("too many arguments")]
    Extra,
}

/// Reads one line of standard input.
pub fn parse(line: &str) -> Result<Command, CommandError> {
    let mut words = line.split_whitespace();
    let verb = words.next().ok_or(CommandError::Unknown)?;
    let mut room = || {
        words
            .next()
            .and_then(|word| word.parse::<usize>().ok())
            .filter(|room| *room < MAX_ROOMS)
            .ok_or(CommandError::Room)
    };
    let command = match verb {
        "join" => {
            let room = room()?;
            let publish = match words.next() {
                Some("listen") => None,
                Some("coded") => Some(Content::Coded),
                Some(word) => Some(Content::Tones(tones(
                    word.strip_prefix("publish=").ok_or(CommandError::Publish)?,
                )?)),
                None => return Err(CommandError::Publish),
            };
            let name = words.next().ok_or(CommandError::Token)?;
            let token = words.next().ok_or(CommandError::Token)?;
            Command::Join {
                room,
                join: Join {
                    publish,
                    token: Token(token.to_owned()),
                    name: RoomName(name.to_owned()),
                },
            }
        }
        "again" => {
            let room = room()?;
            let kept = kept(room, words.next(), words.next())?;
            let publish = match words.next() {
                Some("listen") => None,
                Some("coded") => Some(Content::Coded),
                _ => return Err(CommandError::Again),
            };
            Command::Again { kept, publish }
        }
        "ask" => {
            let room = room()?;
            let kept = kept(room, words.next(), words.next())?;
            let question = match words.next() {
                Some("validate") => Question::Validate,
                Some("reconnect") => Question::Reconnect,
                _ => return Err(CommandError::Question),
            };
            Command::Ask { kept, question }
        }
        "leave" => Command::Leave { room: room()? },
        "mute" => Command::Mute { room: room()? },
        "unmute" => Command::Unmute { room: room()? },
        "say" => {
            let room = room()?;
            let mut below = |end: usize| {
                let number = words.next().and_then(|word| word.parse().ok());
                number.filter(|n| *n < end).ok_or(CommandError::Say)
            };
            let speaker = below(SPEAKERS)?;
            let utterance = below(UTTERANCES)?;
            let slots = below(MAX_SLOTS + 1)?;
            if slots == 0 {
                return Err(CommandError::Say);
            }
            let copy_frames = match words.next() {
                None => None,
                Some(word) => {
                    let ms = word.strip_prefix("copy=").and_then(|ms| ms.parse().ok());
                    let ms = ms.filter(|ms: &usize| *ms > 0 && ms.is_multiple_of(10));
                    Some(ms.ok_or(CommandError::Copy)? / 10)
                }
            };
            let say = Say {
                speaker,
                utterance,
                slots,
                copy_frames,
            };
            Command::Say { room, say }
        }
        "report" => Command::Report,
        "quit" => Command::Quit,
        _ => return Err(CommandError::Unknown),
    };
    match words.next() {
        None => Ok(command),
        Some(_) => Err(CommandError::Extra),
    }
}

/// Reads `SESSION first|refreshed=N`.
fn kept(room: usize, session: Option<&str>, which: Option<&str>) -> Result<Kept, CommandError> {
    let session = session.and_then(|word| word.parse().ok());
    let which = match which {
        Some("first") => Some(Which::First),
        Some(word) => word
            .strip_prefix("refreshed=")
            .and_then(|n| n.parse().ok())
            .map(Which::Refreshed),
        None => None,
    };
    Ok(Kept {
        room,
        session: session.ok_or(CommandError::Kept)?,
        which: which.ok_or(CommandError::Kept)?,
    })
}

/// Reads `HZ[+HZ...]`: at least one frequency, each above zero.
pub fn tones(text: &str) -> Result<Vec<u32>, CommandError> {
    text.split('+')
        .map(|hz| hz.parse().ok().filter(|hz| *hz > 0))
        .collect::<Option<Vec<u32>>>()
        .ok_or(CommandError::Publish)
}

/// Where a room's slot is between a `join` and the end of what it started.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum Phase {
    #[default]
    Out,
    Joining,
    Joined,
    Leaving,
}

/// Why a command does not fit the state of its room.
#[derive(Clone, Copy, Debug, PartialEq, Eq, thiserror::Error)]
pub enum Refusal {
    #[error("the room is already joined, or on its way in")]
    NotOut,
    #[error("the room is still being left")]
    Leaving,
    #[error("the room is not joined")]
    NotJoined,
    #[error("that join of the room was given no such token")]
    NoToken,
}

#[derive(Clone, Copy, Debug, Default)]
struct Slot {
    phase: Phase,
    /// Counts the joins of this room. Whatever a join starts carries its number, so that
    /// something late from an earlier one is not taken for the current one's.
    session: u32,
}

/// The state of every room, by index. Nothing done to one slot changes another. An index is
/// one that [`parse`] accepted: below [`MAX_ROOMS`].
#[derive(Debug, Default)]
pub struct Slots([Slot; MAX_ROOMS]);

impl Slots {
    /// Starts a join, and returns its session number.
    pub fn join(&mut self, room: usize) -> Result<u32, Refusal> {
        let slot = &mut self.0[room];
        match slot.phase {
            Phase::Out => {
                slot.phase = Phase::Joining;
                slot.session += 1;
                Ok(slot.session)
            }
            Phase::Leaving => Err(Refusal::Leaving),
            Phase::Joining | Phase::Joined => Err(Refusal::NotOut),
        }
    }

    /// The room is connected and, if it was asked to, publishing. Returns whether that makes
    /// it joined: not when it is being left already, nor when an earlier session says so.
    pub fn joined(&mut self, room: usize, session: u32) -> bool {
        let slot = &mut self.0[room];
        let current = slot.session == session && slot.phase == Phase::Joining;
        if current {
            slot.phase = Phase::Joined;
        }
        current
    }

    /// Starts to leave. A join that has not finished may be given up.
    pub fn leave(&mut self, room: usize) -> Result<(), Refusal> {
        let slot = &mut self.0[room];
        match slot.phase {
            Phase::Joining | Phase::Joined => {
                slot.phase = Phase::Leaving;
                Ok(())
            }
            Phase::Leaving => Err(Refusal::Leaving),
            Phase::Out => Err(Refusal::NotJoined),
        }
    }

    /// Whether the room can be muted, unmuted or spoken in now.
    pub fn check_joined(&self, room: usize) -> Result<(), Refusal> {
        match self.0[room].phase {
            Phase::Joined => Ok(()),
            Phase::Leaving => Err(Refusal::Leaving),
            Phase::Out | Phase::Joining => Err(Refusal::NotJoined),
        }
    }

    /// Everything that join started has ended, whatever the reason. Returns whether that was
    /// the room's current session.
    pub fn over(&mut self, room: usize, session: u32) -> bool {
        let slot = &mut self.0[room];
        let current = slot.session == session && slot.phase != Phase::Out;
        if current {
            slot.phase = Phase::Out;
        }
        current
    }

    /// The rooms that are not out.
    pub fn busy(&self) -> Vec<usize> {
        (0..MAX_ROOMS)
            .filter(|room| self.0[*room].phase != Phase::Out)
            .collect()
    }
}

/// What one join of a room was given.
struct Held {
    name: RoomName,
    first: Token,
    refreshed: Vec<Token>,
    /// What LiveKit called the participant, once it was connected.
    participant: Option<String>,
}

/// Every token that this process was given for a room, by the room and the number of the
/// join. Nothing is ever taken out: to use one again after the room is over is the point.
#[derive(Default)]
pub struct Wallet(HashMap<(usize, u32), Held>);

impl Wallet {
    /// Keeps the token that a join was made with.
    pub fn joined(&mut self, room: usize, session: u32, join: &Join) {
        let held = Held {
            name: join.name.clone(),
            first: join.token.clone(),
            refreshed: Vec::new(),
            participant: None,
        };
        self.0.insert((room, session), held);
    }

    /// Keeps a token that LiveKit sent to a join, and returns its number.
    pub fn refreshed(&mut self, room: usize, session: u32, token: &str) -> Option<usize> {
        let held = self.0.get_mut(&(room, session))?;
        held.refreshed.push(Token(token.to_owned()));
        Some(held.refreshed.len() - 1)
    }

    /// Keeps what LiveKit calls the participant of a join.
    pub fn connected(&mut self, room: usize, session: u32, participant: String) {
        if let Some(held) = self.0.get_mut(&(room, session)) {
            held.participant = Some(participant);
        }
    }

    fn held(&self, kept: Kept) -> Result<(&Held, &Token), Refusal> {
        let held = self.0.get(&(kept.room, kept.session));
        let held = held.ok_or(Refusal::NoToken)?;
        let token = match kept.which {
            Which::First => Some(&held.first),
            Which::Refreshed(n) => held.refreshed.get(n),
        };
        Ok((held, token.ok_or(Refusal::NoToken)?))
    }

    /// The join that uses a kept token once more.
    pub fn again(&self, kept: Kept, publish: Option<Content>) -> Result<Join, Refusal> {
        let (held, token) = self.held(kept)?;
        Ok(Join {
            publish,
            token: token.clone(),
            name: held.name.clone(),
        })
    }

    /// A kept token, and what LiveKit called the participant that had it.
    pub fn token(&self, kept: Kept) -> Result<(Token, Option<String>), Refusal> {
        let (held, token) = self.held(kept)?;
        Ok((token.clone(), held.participant.clone()))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn join(room: usize, publish: Option<Content>) -> Command {
        Command::Join {
            room,
            join: Join {
                publish,
                token: Token("fake-token".into()),
                name: RoomName("fake-room".into()),
            },
        }
    }

    fn say(
        room: usize,
        speaker: usize,
        utterance: usize,
        slots: usize,
        copy_frames: Option<usize>,
    ) -> Command {
        let say = Say {
            speaker,
            utterance,
            slots,
            copy_frames,
        };
        Command::Say { room, say }
    }

    #[test]
    fn commands_are_read_or_refused() {
        let kept = |room, session, which| Kept {
            room,
            session,
            which,
        };
        let cases = [
            (
                "join 0 publish=440 fake-room fake-token",
                Ok(join(0, Some(Content::Tones(vec![440])))),
            ),
            (
                "  join 6 publish=440+1000  fake-room fake-token ",
                Ok(join(6, Some(Content::Tones(vec![440, 1000])))),
            ),
            ("join 3 listen fake-room fake-token", Ok(join(3, None))),
            (
                "join 3 coded fake-room fake-token",
                Ok(join(3, Some(Content::Coded))),
            ),
            ("say 1 31 1023 128", Ok(say(1, 31, 1023, 128, None))),
            ("say 0 0 0 1 copy=50", Ok(say(0, 0, 0, 1, Some(5)))),
            (
                "again 2 5 first listen",
                Ok(Command::Again {
                    kept: kept(2, 5, Which::First),
                    publish: None,
                }),
            ),
            (
                "again 0 1 refreshed=3 coded",
                Ok(Command::Again {
                    kept: kept(0, 1, Which::Refreshed(3)),
                    publish: Some(Content::Coded),
                }),
            ),
            (
                "ask 6 1 first validate",
                Ok(Command::Ask {
                    kept: kept(6, 1, Which::First),
                    question: Question::Validate,
                }),
            ),
            (
                "ask 6 12 refreshed=0 reconnect",
                Ok(Command::Ask {
                    kept: kept(6, 12, Which::Refreshed(0)),
                    question: Question::Reconnect,
                }),
            ),
            ("leave 2", Ok(Command::Leave { room: 2 })),
            ("mute 1", Ok(Command::Mute { room: 1 })),
            ("unmute 5", Ok(Command::Unmute { room: 5 })),
            ("report", Ok(Command::Report)),
            ("quit", Ok(Command::Quit)),
            ("", Err(CommandError::Unknown)),
            ("dance 1", Err(CommandError::Unknown)),
            (
                "Join 0 listen fake-room fake-token",
                Err(CommandError::Unknown),
            ),
            ("join", Err(CommandError::Room)),
            (
                "join 7 listen fake-room fake-token",
                Err(CommandError::Room),
            ),
            (
                "join -1 listen fake-room fake-token",
                Err(CommandError::Room),
            ),
            ("leave", Err(CommandError::Room)),
            ("mute all", Err(CommandError::Room)),
            ("join 0", Err(CommandError::Publish)),
            ("join 0 fake-room fake-token", Err(CommandError::Publish)),
            (
                "join 0 publish= fake-room fake-token",
                Err(CommandError::Publish),
            ),
            (
                "join 0 publish=440+0 fake-room fake-token",
                Err(CommandError::Publish),
            ),
            ("join 0 listen", Err(CommandError::Token)),
            ("join 0 listen fake-token", Err(CommandError::Token)),
            (
                "join 0 listen fake-room fake-token more",
                Err(CommandError::Extra),
            ),
            ("quit 1", Err(CommandError::Extra)),
            ("again 7 1 first listen", Err(CommandError::Room)),
            ("again 0", Err(CommandError::Kept)),
            ("again 0 -1 first listen", Err(CommandError::Kept)),
            ("again 0 1", Err(CommandError::Kept)),
            ("again 0 1 fake-token listen", Err(CommandError::Kept)),
            ("again 0 1 refreshed=x listen", Err(CommandError::Kept)),
            ("again 0 1 first", Err(CommandError::Again)),
            ("again 0 1 first publish=440", Err(CommandError::Again)),
            ("again 0 1 first coded more", Err(CommandError::Extra)),
            ("ask 0 1 second validate", Err(CommandError::Kept)),
            ("ask 0 1 first", Err(CommandError::Question)),
            ("ask 0 1 first join", Err(CommandError::Question)),
            ("ask 0 1 first validate more", Err(CommandError::Extra)),
            ("say", Err(CommandError::Room)),
            ("say 7 0 0 1", Err(CommandError::Room)),
            ("say 0 32 0 1", Err(CommandError::Say)),
            ("say 0 0 1024 1", Err(CommandError::Say)),
            ("say 0 0 0 0", Err(CommandError::Say)),
            ("say 0 0 0 129", Err(CommandError::Say)),
            ("say 0 0 0", Err(CommandError::Say)),
            ("say 0 0 0 1 copy=0", Err(CommandError::Copy)),
            ("say 0 0 0 1 copy=55", Err(CommandError::Copy)),
            ("say 0 0 0 1 copy=50 more", Err(CommandError::Extra)),
        ];
        for (line, want) in cases {
            assert_eq!(parse(line), want, "{line:?}");
        }
    }

    #[test]
    fn debug_shows_neither_token_nor_room_name() {
        let shown = format!("{:?}", join(0, Some(Content::Tones(vec![440]))));
        assert!(!shown.contains("fake"), "{shown}");
    }

    /// Every token that a join was given can be had again, and no other: not that of another
    /// join of the same room, nor of another room.
    #[test]
    fn tokens_are_kept_by_the_join_that_was_given_them() {
        let given = |token: &str| Join {
            publish: Some(Content::Coded),
            token: Token(token.into()),
            name: RoomName(format!("room-of-{token}")),
        };
        let mut wallet = Wallet::default();
        wallet.joined(0, 1, &given("a"));
        wallet.joined(0, 2, &given("b"));
        wallet.joined(3, 1, &given("c"));
        assert_eq!(wallet.refreshed(0, 1, "a0"), Some(0));
        assert_eq!(wallet.refreshed(3, 1, "c0"), Some(0));
        assert_eq!(wallet.refreshed(0, 1, "a1"), Some(1));
        assert_eq!(wallet.refreshed(5, 1, "nobody's"), None);
        wallet.connected(0, 1, "PA_a".into());
        wallet.connected(5, 1, "PA_nobody".into());

        let (first, second) = (Which::First, Which::Refreshed(1));
        for (room, session, which, want) in [
            (0, 1, first, Some(("a", "room-of-a", Some("PA_a")))),
            (
                0,
                1,
                Which::Refreshed(0),
                Some(("a0", "room-of-a", Some("PA_a"))),
            ),
            (0, 1, second, Some(("a1", "room-of-a", Some("PA_a")))),
            (0, 2, first, Some(("b", "room-of-b", None))),
            (3, 1, Which::Refreshed(0), Some(("c0", "room-of-c", None))),
            (0, 1, Which::Refreshed(2), None),
            (0, 2, Which::Refreshed(0), None),
            (0, 3, first, None),
            (5, 1, first, None),
        ] {
            let kept = Kept {
                room,
                session,
                which,
            };
            let had = wallet.again(kept, None);
            let asked = wallet.token(kept);
            let Some((token, name, participant)) = want else {
                assert_eq!(had, Err(Refusal::NoToken), "{kept:?}");
                assert_eq!(asked, Err(Refusal::NoToken), "{kept:?}");
                continue;
            };
            let join = Join {
                publish: None,
                token: Token(token.into()),
                name: RoomName(name.into()),
            };
            assert!(had == Ok(join), "{kept:?}");
            let want = (Token(token.into()), participant.map(str::to_owned));
            assert!(asked == Ok(want), "{kept:?}");
        }
    }

    #[test]
    fn a_room_is_joined_left_and_joined_again() {
        let mut slots = Slots::default();
        assert_eq!(slots.join(2), Ok(1));
        assert_eq!(slots.check_joined(2), Err(Refusal::NotJoined));
        assert_eq!(slots.join(2), Err(Refusal::NotOut));
        assert!(slots.joined(2, 1));
        assert!(!slots.joined(2, 1), "it is joined only once");
        assert_eq!(slots.check_joined(2), Ok(()));
        assert_eq!(slots.join(2), Err(Refusal::NotOut));
        assert_eq!(slots.leave(2), Ok(()));
        assert_eq!(slots.leave(2), Err(Refusal::Leaving));
        assert_eq!(slots.join(2), Err(Refusal::Leaving));
        assert_eq!(slots.check_joined(2), Err(Refusal::Leaving));
        assert!(slots.over(2, 1));
        assert_eq!(slots.leave(2), Err(Refusal::NotJoined));
        assert_eq!(slots.join(2), Ok(2));
    }

    #[test]
    fn a_failed_join_frees_its_room_and_no_other() {
        let mut slots = Slots::default();
        for room in 0..MAX_ROOMS {
            assert_eq!(slots.join(room), Ok(1));
            assert!(slots.joined(room, 1));
        }
        assert_eq!(slots.leave(4), Ok(()));
        assert!(slots.over(4, 1));
        assert_eq!(slots.join(4), Ok(2));
        // The join fails: it is over without ever having been joined.
        assert!(slots.over(4, 2));
        assert_eq!(slots.busy(), [0, 1, 2, 3, 5, 6]);
        for room in slots.busy() {
            assert_eq!(slots.check_joined(room), Ok(()), "room {room}");
        }
    }

    #[test]
    fn news_of_an_earlier_session_changes_nothing() {
        let mut slots = Slots::default();
        assert_eq!(slots.join(0), Ok(1));
        assert!(slots.over(0, 1));
        assert!(!slots.over(0, 1), "it can be over only once");
        assert_eq!(slots.join(0), Ok(2));
        assert!(!slots.joined(0, 1));
        assert_eq!(slots.check_joined(0), Err(Refusal::NotJoined));
        assert!(!slots.over(0, 1));
        assert_eq!(slots.busy(), [0]);
        // Leaving wins over a join that finishes meanwhile.
        assert_eq!(slots.leave(0), Ok(()));
        assert!(!slots.joined(0, 2));
        assert_eq!(slots.check_joined(0), Err(Refusal::Leaving));
    }
}
