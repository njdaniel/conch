//! Commands to a probe that holds several rooms, and which room is in what state.
//!
//! Input: one line of text per command ([`parse`]), and what happened to a room ([`Slots`]).
//! Output: a [`Command`], or why the line is not one; and whether a command fits the room's
//! state. It owns the state of each room's slot and nothing else: no LiveKit, no clock, no I/O.
//!
//! A line may hold a join token and a room's name. Neither is in any error here, and the
//! `Debug` form of a [`Token`] or a [`RoomName`] does not show it.

use std::fmt;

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

/// What to do in a room that is joined.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Join {
    /// The tones to publish, in hertz; `None` publishes nothing and only listens.
    pub publish: Option<Vec<u32>>,
    pub token: Token,
    pub name: RoomName,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Command {
    /// `join ROOM publish=HZ[+HZ...] NAME TOKEN` or `join ROOM listen NAME TOKEN`
    Join { room: usize, join: Join },
    /// `leave ROOM`
    Leave { room: usize },
    /// `mute ROOM`
    Mute { room: usize },
    /// `unmute ROOM`
    Unmute { room: usize },
    /// `report`: the process's statistics, and every joined room's
    Report,
    /// `quit`
    Quit,
}

/// Why a line is not a command. No variant holds any part of the line.
#[derive(Clone, Copy, Debug, PartialEq, Eq, thiserror::Error)]
pub enum CommandError {
    #[error("not a command: expected join, leave, mute, unmute, report or quit")]
    Unknown,
    #[error("the first argument must be a room's index, from 0 to 6")]
    Room,
    #[error("join needs publish=HZ[+HZ...] or listen after the room's index")]
    Publish,
    #[error("join needs the room's name and a token")]
    Token,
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
                Some(word) => Some(tones(
                    word.strip_prefix("publish=").ok_or(CommandError::Publish)?,
                )?),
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
        "leave" => Command::Leave { room: room()? },
        "mute" => Command::Mute { room: room()? },
        "unmute" => Command::Unmute { room: room()? },
        "report" => Command::Report,
        "quit" => Command::Quit,
        _ => return Err(CommandError::Unknown),
    };
    match words.next() {
        None => Ok(command),
        Some(_) => Err(CommandError::Extra),
    }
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

    /// Whether the room can be muted or unmuted now.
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

#[cfg(test)]
mod tests {
    use super::*;

    fn join(room: usize, publish: Option<Vec<u32>>) -> Command {
        Command::Join {
            room,
            join: Join {
                publish,
                token: Token("fake-token".into()),
                name: RoomName("fake-room".into()),
            },
        }
    }

    #[test]
    fn commands_are_read_or_refused() {
        let cases: [(&str, Result<Command, CommandError>); 24] = [
            (
                "join 0 publish=440 fake-room fake-token",
                Ok(join(0, Some(vec![440]))),
            ),
            (
                "  join 6 publish=440+1000  fake-room fake-token ",
                Ok(join(6, Some(vec![440, 1000]))),
            ),
            ("join 3 listen fake-room fake-token", Ok(join(3, None))),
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
        ];
        for (line, want) in cases {
            assert_eq!(parse(line), want, "{line:?}");
        }
    }

    #[test]
    fn debug_shows_neither_token_nor_room_name() {
        let shown = format!("{:?}", join(0, Some(vec![440])));
        assert!(!shown.contains("fake"), "{shown}");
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
