//! Whether this device is still the one its person is in voice on (issue #3894,
//! `docs/design/voice-control-plane.md` §4, "Moving voice to another device").
//!
//! LiveKit keeps the connection that came last, and the SDK's own full reconnect counts as
//! one. So a device that was offline while its person joined on another puts that one out
//! when it comes back, and `conchd` alone knows which of the two was chosen last. The rules
//! are the browser's (`question`, `standing` and `settled` in
//! `web/src/voice/connection.ts`):
//!
//! - Each press of Join has a random name, which the session requests carry. This program is
//!   started by one and ended with it, so a run has one name. Until `conchd` has given it a
//!   session the press itself is asked again; every later request is a *rejoin*, which
//!   `conchd` refuses once the person has joined elsewhere.
//! - A connection that no press made (the SDK's full reconnect, or one after a rejoin) holds
//!   the microphone until `conchd` has answered whether the join is still the current one, at
//!   most [`StandingTimes::wait`]. Without an answer the microphone goes on, and `conchd` is
//!   asked again every [`StandingTimes::again`]: a late no still ends the session.
//! - Put out by LiveKit for another connection of the person's, this one comes back only on
//!   a plain yes.
//!
//! Only the person's own connection is asked about. A private call names no join, and the
//! desktop's screen companion, which this program never makes, doesn't either.
//!
//! Input: the client, the channel and `conchd`'s answers. Output: what the session loop is
//! to do ([`Verdict`]). Owns: the join's name, and the question under way. The name is in no
//! log line, no status and no message to a managed owner: it is given to the scrubber before
//! it is first sent.

use std::fmt;
use std::future::Future;
use std::pin::Pin;
use std::time::Duration;

use conch_voice_api::{
    Client, Error as ApiError, JoinId, JoinStanding, Secret, VoiceSessionRequestV1,
};
use tokio::time::Instant;

use crate::secrets::Scrubber;

/// How long `conchd` is waited for, and how soon it is asked again.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct StandingTimes {
    /// How long one question waits for its answer, and how long the microphone is held for
    /// one.
    pub wait: Duration,
    /// How long after a question that was not answered it is asked again.
    pub again: Duration,
}

impl Default for StandingTimes {
    /// The browser's (`standingWait` and `standingAgain` in its `connection.ts`).
    fn default() -> Self {
        Self {
            wait: Duration::from_secs(3),
            again: Duration::from_secs(2),
        }
    }
}

/// What one question came to.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Answer {
    /// The join is the person's current one.
    Current,
    /// The person has joined on another device since.
    Replaced,
    /// `conchd` can't tell, or is older than the question.
    Unknown,
    /// There was no answer: none in time, too many questions, or `conchd` in trouble.
    None,
}

/// What an answer, or a failure to get one, says of the join. A refusal that is about
/// something else (the login, the membership) is not taken for a no: what follows from it
/// reaches the session by its own ways, as it always did.
#[must_use]
pub fn answer_of(asked: &Result<JoinStanding, ApiError>) -> Answer {
    match asked {
        Ok(JoinStanding::Current) => Answer::Current,
        Ok(JoinStanding::Replaced) => Answer::Replaced,
        Ok(JoinStanding::Unknown) => Answer::Unknown,
        Err(error) => match error.status() {
            None | Some(429 | 500..) => Answer::None,
            Some(_) => Answer::Unknown,
        },
    }
}

/// What the session loop is to do now.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Verdict {
    /// The microphone is held no longer: it goes on as the person had it.
    GoOn,
    /// The person is in voice on another device: this one stops.
    Stop,
}

type Asking = Pin<Box<dyn Future<Output = Answer> + Send>>;

/// The question whether the join is still the current one.
enum Question {
    /// Nothing is asked.
    Silent,
    /// `conchd` is asked now.
    Asked(Asking),
    /// It gave no answer, and is asked again at this time.
    Due(Instant),
}

/// What [`Standing::next`] waited for.
pub enum Event {
    /// The question under way came to this.
    Answered(Answer),
    /// It is time to ask again.
    Due,
    /// The microphone has been held long enough.
    Waited,
}

/// The join of this run, and what `conchd` is being asked about it.
pub struct Standing {
    client: Client,
    channel: String,
    join: JoinId,
    times: StandingTimes,
    /// Whether `conchd` has given the join a session.
    admitted: bool,
    /// Whether the latest session request was a rejoin.
    rejoined: bool,
    question: Question,
    /// Until when the microphone is held, while it is.
    held: Option<Instant>,
}

/// Shows neither the join nor the channel.
impl fmt::Debug for Standing {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Standing")
            .field("admitted", &self.admitted)
            .field("held", &self.held.is_some())
            .finish_non_exhaustive()
    }
}

/// 128 bits for a name: two hashes of nothing, each under a key of its own. The standard
/// library draws its keys from the operating system's random numbers once for each thread,
/// and counts up from there. The name is no credential; it has to differ from every other
/// join's of the same person.
fn random_bits() -> u128 {
    use std::hash::{BuildHasher, Hasher, RandomState};
    let half = || u128::from(RandomState::new().build_hasher().finish());
    (half() << 64) | half()
}

impl Standing {
    /// A new press of Join in `channel`, which `conchd` has not been asked about. Its name is
    /// given to `scrubber` first.
    #[must_use]
    pub fn new(client: Client, channel: String, times: StandingTimes, scrubber: &Scrubber) -> Self {
        let join = JoinId::from_random(random_bits());
        scrubber.always(&Secret::new(join.expose()));
        Self {
            client,
            channel,
            join,
            times,
            admitted: false,
            rejoined: false,
            question: Question::Silent,
            held: None,
        }
    }

    /// What the next session request says of the join.
    pub fn request(&mut self) -> VoiceSessionRequestV1 {
        self.rejoined = self.admitted;
        VoiceSessionRequestV1 {
            join_id: Some(self.join.clone()),
            rejoin: self.rejoined,
        }
    }

    /// `conchd` gave the join a session: from now on every request is a rejoin.
    pub fn admitted(&mut self) {
        self.admitted = true;
    }

    /// Whether no press made the latest session request.
    #[must_use]
    pub fn rejoined(&self) -> bool {
        self.rejoined
    }

    /// LiveKit has taken a connection that no press made: the microphone is held, and
    /// `conchd` is asked, anew if it was being asked about an earlier one. Only now: whoever
    /// presses Join on another device after the answer connects later still, and LiveKit puts
    /// this connection out.
    pub fn ask(&mut self) {
        self.held = Some(Instant::now() + self.times.wait);
        self.question = Question::Asked(Box::pin(self.asked()));
    }

    /// The connection is over, and nothing is asked about it any more.
    pub fn end(&mut self) {
        self.held = None;
        self.question = Question::Silent;
    }

    /// Whether the microphone is held.
    #[must_use]
    pub fn holds(&self) -> bool {
        self.held.is_some()
    }

    /// One question, given up after [`StandingTimes::wait`]. It holds nothing of this.
    pub fn asked(&self) -> impl Future<Output = Answer> + Send + use<> {
        let (client, channel, join) =
            (self.client.clone(), self.channel.clone(), self.join.clone());
        let wait = self.times.wait;
        async move {
            tokio::time::timeout(wait, client.join_standing(&channel, &join))
                .await
                .map_or(Answer::None, |asked| answer_of(&asked))
        }
    }

    /// The next thing that happens to the question; never, if nothing is asked. Dropping
    /// this future loses nothing.
    pub async fn next(&mut self) -> Event {
        let held = self.held;
        let question = async {
            match &mut self.question {
                Question::Silent => std::future::pending().await,
                Question::Asked(asking) => Event::Answered(asking.as_mut().await),
                Question::Due(at) => {
                    tokio::time::sleep_until(*at).await;
                    Event::Due
                }
            }
        };
        let waited = async {
            match held {
                Some(until) => tokio::time::sleep_until(until).await,
                None => std::future::pending().await,
            }
        };
        tokio::select! {
            // An answer that is there is not overtaken by the end of the wait for it.
            biased;
            event = question => event,
            () = waited => Event::Waited,
        }
    }

    /// Takes in what [`Standing::next`] gave, and says what the session loop is to do, if it
    /// is to do anything.
    pub fn on(&mut self, event: Event) -> Option<Verdict> {
        match event {
            Event::Answered(Answer::Replaced) => {
                self.end();
                return Some(Verdict::Stop);
            }
            Event::Answered(Answer::Current | Answer::Unknown) => self.question = Question::Silent,
            Event::Answered(Answer::None) => {
                self.question = Question::Due(Instant::now() + self.times.again);
                return None;
            }
            Event::Due => {
                self.question = Question::Asked(Box::pin(self.asked()));
                return None;
            }
            Event::Waited => {}
        }
        self.held.take().map(|_| Verdict::GoOn)
    }
}

/// The next event of `standing`; never, if the session names no join.
pub(crate) async fn next(standing: &mut Option<Standing>) -> Event {
    match standing {
        Some(standing) => standing.next().await,
        None => std::future::pending().await,
    }
}
