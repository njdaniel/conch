//! The microphone's track against a real LiveKit (issue #3391): what a reconnect and a
//! permission taken away do to it, with the real session loop, the real SDK and somebody who
//! listens. The rules themselves are tested against the fake SDK (`permission.rs`); this is
//! the test of what those rules take from livekit 0.9.4 and from the server:
//!
//! - when the SDK says `Reconnected`, the microphone's track is published, after a resume and
//!   after a full reconnect alike, so a healthy one is never withdrawn;
//! - when the server takes the microphone's permission away, it stops passing the audio on,
//!   and after it is given back a new track is heard.
//!
//! It needs Docker and the pinned `livekit/livekit-server` image (pulled if missing), `curl`,
//! `python3` and the ports 7880 to 7882 on loopback (`support/livekit_server.rs`). So it is
//! ignored: run it with `cargo test -p conch-voice --test live_permission -- --ignored
//! --nocapture`, which also prints what was measured. No microphone, no speakers, no
//! PipeWire (the microphone is a tone that never stops), no conchd.
#![allow(clippy::unwrap_used, clippy::expect_used)]

#[allow(dead_code)]
#[path = "support/livekit_server.rs"]
mod livekit_server;
mod support;

use std::future::Future;
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use conch_voice::Error;
use conch_voice::livekit::{LiveKit, LiveKitRoom, ShareAudioOwner, Subscription};
use conch_voice::output::Output;
use conch_voice::receive::BoxedSink;
use conch_voice::sdk::{Joined, MicTrack, RoomHandle, SdkError, SdkEvent, Transport};
use conch_voice::secrets::Scrubber;
use conch_voice::session::{self, Conchd, Input, Settings, Timings};
use conch_voice::transmit::{self, BoxedMic};
use conch_voice_api::{Destination, Secret, ServerAddress};
use conch_voice_audio::{CountingSink, Frame, ToneSource};
use conch_voice_control::LineCommand::{self, Down, Up};
use conch_voice_control::{
    DEFAULT_OPEN_HANG_MS, DEFAULT_OPEN_THRESHOLD_DB, DEFAULT_RELEASE_TAIL_MS, TalkMode,
};
use serde_json::{Value, json};
use tokio::net::{TcpListener, TcpStream};
use tokio::sync::{mpsc, watch};
use tokio::task::JoinHandle;

use livekit_server::{ROOM, Server, URL, set_sources, token, tracks};
use support::stub::{FAKE_LOGIN, Stub};
use support::{CHANNEL, Written};

const SPEAKER: &str = "p1";
const LISTENER: &str = "p2";
/// How often each kind of reconnect is made.
const ROUNDS: usize = 20;
/// Above this a frame is the tone (its RMS is 0.18), below it silence.
const LOUD: f32 = 0.02;

fn join_token(identity: &str) -> Secret {
    Secret::new(token(
        identity,
        &format!(
            r#"{{"roomJoin": true, "room": "{ROOM}", "canPublish": true, "canSubscribe": true, "canPublishSources": ["microphone"]}}"#
        ),
    ))
}

/// Looks every few milliseconds until `met`, at most `within`.
async fn until(what: &str, within: Duration, mut met: impl FnMut() -> bool) {
    let deadline = Instant::now() + within;
    while !met() {
        assert!(Instant::now() < deadline, "{what}: not within {within:?}");
        tokio::time::sleep(Duration::from_millis(2)).await;
    }
}

// ------------------------------------------------------------------- the speaker

/// What the session asked of the microphone's track.
#[derive(Default)]
struct Asked {
    connects: usize,
    publishes: usize,
    unpublishes: usize,
    /// Each answer of `is_published`. The session asks once for each `Reconnected`.
    published: Vec<bool>,
}

type Log = Arc<Mutex<Asked>>;

/// The real transport, joining as the speaker at `url` whatever the session was told, and
/// noting what the session asks of the microphone's track.
struct Watched {
    inner: LiveKit,
    url: String,
    log: Log,
}

struct WatchedRoom {
    inner: LiveKitRoom,
    log: Log,
}

#[derive(Clone)]
struct WatchedTrack {
    inner: <LiveKitRoom as RoomHandle>::Track,
    log: Log,
}

impl Transport for Watched {
    type Room = WatchedRoom;

    async fn connect(
        &self,
        _url: &str,
        _token: &Secret,
        subscription: &Subscription,
    ) -> Result<Joined<WatchedRoom>, SdkError> {
        let (inner, events) = self
            .inner
            .connect(&self.url, &join_token(SPEAKER), subscription)
            .await?;
        self.log.lock().unwrap().connects += 1;
        let log = Arc::clone(&self.log);
        Ok((WatchedRoom { inner, log }, events))
    }
}

impl RoomHandle for WatchedRoom {
    type Track = WatchedTrack;
    type Feed = <LiveKitRoom as RoomHandle>::Feed;
    type ShareTrack = <LiveKitRoom as RoomHandle>::ShareTrack;
    type ShareFeed = <LiveKitRoom as RoomHandle>::ShareFeed;

    fn publish_microphone(
        &self,
    ) -> impl Future<Output = Result<(Self::Track, Self::Feed), SdkError>> + Send + 'static {
        let publish = self.inner.publish_microphone();
        let log = Arc::clone(&self.log);
        async move {
            let (inner, feed) = publish.await?;
            log.lock().unwrap().publishes += 1;
            Ok((WatchedTrack { inner, log }, feed))
        }
    }

    fn publish_share_audio(
        &self,
    ) -> impl Future<Output = Result<(Self::ShareTrack, Self::ShareFeed), SdkError>> + Send + 'static
    {
        self.inner.publish_share_audio()
    }

    fn is_connected(&self) -> bool {
        self.inner.is_connected()
    }

    fn participant_sid(&self) -> Option<String> {
        self.inner.participant_sid()
    }

    async fn close(self) {
        self.inner.close().await;
    }
}

impl MicTrack for WatchedTrack {
    fn mute(&self) {
        self.inner.mute();
    }

    fn unmute(&self) {
        self.inner.unmute();
    }

    fn disable(&self) {
        self.inner.disable();
    }

    fn is_published(&self) -> bool {
        let published = self.inner.is_published();
        self.log.lock().unwrap().published.push(published);
        published
    }

    fn unpublish(self) -> impl Future<Output = ()> + Send + 'static {
        self.log.lock().unwrap().unpublishes += 1;
        self.inner.unpublish()
    }
}

/// A `conch-voice join` in the room, whose microphone is a tone that never stops.
struct Speaker {
    log: Log,
    out: Written,
    inputs: mpsc::UnboundedSender<Input>,
    _conchd: Stub,
    session: JoinHandle<Result<(), Error>>,
}

impl Speaker {
    /// Joins at `url` and waits until a press would transmit.
    async fn join(url: String) -> Self {
        let conchd = Stub::start().await;
        let (login, wait) = (Secret::new(FAKE_LOGIN), Duration::from_secs(5));
        let server = ServerAddress::parse(&conchd.url()).unwrap();
        let api = Conchd::new(&server, &login, wait, wait).unwrap();
        let scrubber = Scrubber::new();
        let log = Log::default();
        let transport = Watched {
            inner: LiveKit::new(Arc::clone(&scrubber)),
            url,
            log: Arc::clone(&log),
        };
        let settings = Settings {
            destination: Destination::Channel(CHANNEL.to_owned()),
            open_mic: Box::new(|_| Ok(Some(Box::new(ToneSource::new(440.0, 0.25)?) as BoxedMic))),
            open_sink: Box::new(|_| Ok(Box::new(CountingSink::new(&[440.0])?) as BoxedSink)),
            input: None,
            output: None,
            sink_tones: vec![440.0],
            release_tail_ms: DEFAULT_RELEASE_TAIL_MS,
            max_transmit: Duration::from_secs(120),
            push_to_talk_max: Duration::from_secs(120),
            echo_cancellation: false,
            talk_mode: TalkMode::PushToTalk,
            level: transmit::level_config(DEFAULT_OPEN_THRESHOLD_DB, DEFAULT_OPEN_HANG_MS),
            key_device: None,
            unreachable_note: None,
            share_audio_owner: ShareAudioOwner::Helper,
            share_audio: conch_voice::share_capture::ShareSource::Unsupported,
            timings: Timings::default(),
        };
        let out = Written::default();
        let (inputs, received) = mpsc::unbounded_channel();
        let session = tokio::spawn(session::join(
            settings,
            api,
            transport,
            scrubber,
            received,
            Output::new(true, Box::new(out.clone())),
        ));
        let speaker = Self {
            log,
            out,
            inputs,
            _conchd: conchd,
            session,
        };
        speaker.blocked_by(&json!([])).await;
        speaker
    }

    fn say(&self, command: LineCommand) {
        self.inputs.send(Input::Line(command)).unwrap();
    }

    /// The latest state the user was shown.
    fn own(&self) -> Value {
        let mut own = self.out.events();
        own.retain(|event| event["event"] == "self");
        own.pop().unwrap_or(Value::Null)
    }

    async fn blocked_by(&self, reasons: &Value) {
        until(
            &format!("blocked by {reasons}"),
            Duration::from_secs(30),
            || self.own()["blocked"] == *reasons,
        )
        .await;
    }

    /// Presses the key, and gives the time until the listener hears it.
    async fn press_and_be_heard(&self, ear: &Ear) -> Duration {
        let pressed = Instant::now();
        self.say(Down);
        until("heard after a press", Duration::from_secs(10), || {
            ear.loud(pressed, Instant::now()).len() > 20
        })
        .await;
        assert_eq!(self.own()["transmitting"], true);
        ear.loud(pressed, Instant::now())[0] - pressed
    }

    /// The id of the one microphone track the server has of the speaker, which it lists a
    /// little after the publish.
    ///
    /// # Panics
    ///
    /// If there is none within ten seconds, or more than one track.
    async fn sole_track(&self) -> String {
        let mut held = Vec::new();
        until("a track at the server", Duration::from_secs(10), || {
            held = tracks(SPEAKER);
            !held.is_empty()
        })
        .await;
        assert_eq!(held.len(), 1, "tracks at the server: {held:?}");
        let (source, sid) = held.remove(0);
        assert_eq!(source, "MICROPHONE");
        sid
    }

    async fn leave(self) {
        self.say(LineCommand::Quit);
        self.session.await.unwrap().unwrap();
    }
}

// ------------------------------------------------------------------ the listener

/// Somebody else in the room: when each frame of the tone reached them.
#[derive(Clone, Default)]
struct Ear(Arc<Mutex<Vec<Instant>>>);

impl Ear {
    /// Joins, and joins again whenever the connection is lost.
    async fn join() -> Self {
        let ear = Self::default();
        let (ready, mut is_ready) = watch::channel(false);
        let heard = ear.clone();
        tokio::spawn(async move {
            loop {
                let joined = LiveKit::new(Scrubber::new())
                    .connect(URL, &join_token(LISTENER), &Subscription::new(None))
                    .await;
                let Ok((_room, mut events)) = joined else {
                    tokio::time::sleep(Duration::from_millis(200)).await;
                    continue;
                };
                ready.send_replace(true);
                while let Some(event) = events.recv().await {
                    match event {
                        SdkEvent::TrackSubscribed { frames, .. } => heard.follow(frames),
                        SdkEvent::Disconnected(_) => break,
                        _ => {}
                    }
                }
            }
        });
        is_ready.wait_for(|ready| *ready).await.unwrap();
        ear
    }

    fn follow(&self, mut frames: mpsc::Receiver<Frame>) {
        let heard = Arc::clone(&self.0);
        tokio::spawn(async move {
            while let Some(frame) = frames.recv().await {
                let power = frame.iter().map(|s| s * s).sum::<f32>() / frame.len() as f32;
                if power.sqrt() > LOUD {
                    heard.lock().unwrap().push(Instant::now());
                }
            }
        });
    }

    /// When a frame of the tone arrived, between the two.
    fn loud(&self, from: Instant, to: Instant) -> Vec<Instant> {
        let mut heard = self.0.lock().unwrap().clone();
        heard.retain(|at| (from..=to).contains(at));
        heard
    }

    /// Checks that nothing is heard from now on, for long enough that it means something.
    async fn hears_nothing(&self, why: &str) {
        let from = Instant::now();
        tokio::time::sleep(Duration::from_millis(500)).await;
        let heard = self.loud(from, Instant::now()).len();
        assert_eq!(heard, 0, "{why}: {heard} frames were heard");
    }
}

// ------------------------------------------------- the way to the signalling server

/// Stands between the speaker and LiveKit's signalling, so that a test can cut it. The media
/// goes past it.
struct Wire {
    url: String,
    /// Which connections live, by number: all from this one on.
    since: watch::Sender<u64>,
    /// Whether new ones are turned away.
    refuse: watch::Sender<bool>,
}

impl Wire {
    async fn lay() -> Self {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let url = format!("ws://{}", listener.local_addr().unwrap());
        let (since, cut) = watch::channel(0);
        let (refuse, refused) = watch::channel(false);
        tokio::spawn(async move {
            loop {
                let (mut near, _) = listener.accept().await.unwrap();
                if *refused.borrow() {
                    continue;
                }
                let mut cut = cut.clone();
                let now = *cut.borrow_and_update();
                tokio::spawn(async move {
                    let Ok(mut far) = TcpStream::connect("127.0.0.1:7880").await else {
                        return;
                    };
                    tokio::select! {
                        _ = tokio::io::copy_bidirectional(&mut near, &mut far) => {}
                        _ = cut.wait_for(|since| *since != now) => {}
                    }
                });
            }
        });
        Self { url, since, refuse }
    }

    /// Cuts the connection, and nothing else: the SDK resumes.
    fn cut(&self) {
        self.since.send_modify(|since| *since += 1);
    }

    /// Cuts the connection and turns the attempts to resume away, so that the SDK starts
    /// over: a full reconnect, with a server that never went anywhere.
    async fn cut_and_refuse_to_resume(&self) {
        self.refuse.send_replace(true);
        self.cut();
        tokio::time::sleep(Duration::from_millis(150)).await;
        self.refuse.send_replace(false);
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Cut {
    /// The signalling connection only.
    Resume,
    /// A new connection and new publications, to the same server.
    Full,
    /// The same, because the server was killed and started again.
    ServerRestart,
}

/// `ROUNDS` reconnects of one kind, each with the key held: the microphone's track is
/// published whenever the session is told that it is connected again, the press ended with
/// the old connection, and a fresh one is heard on the one track there is.
async fn reconnects(kind: Cut) {
    let server = Server::start();
    let wire = Wire::lay().await;
    let ear = Ear::join().await;
    let speaker = Speaker::join(wire.url.clone()).await;
    let (mut took, mut heard) = (Vec::new(), Vec::new());
    let mut sid = speaker.sole_track().await;
    for round in 1..=ROUNDS {
        speaker.press_and_be_heard(&ear).await;
        let cut = Instant::now();
        match kind {
            Cut::Resume => wire.cut(),
            Cut::Full => wire.cut_and_refuse_to_resume().await,
            Cut::ServerRestart => server.restart(),
        }
        until("Reconnected", Duration::from_secs(25), || {
            speaker.log.lock().unwrap().published.len() >= round
        })
        .await;
        took.push(cut.elapsed().as_millis());
        speaker.blocked_by(&json!([])).await;
        tokio::time::sleep(Duration::from_millis(200)).await;
        ear.hears_nothing("the key was held across the reconnect")
            .await;
        assert_eq!(speaker.own()["transmitting"], false);
        let now = speaker.sole_track().await;
        assert_eq!(
            now == sid,
            kind == Cut::Resume,
            "round {round} was not the reconnect it was meant to be"
        );
        sid = now;
        speaker.say(Up);
        heard.push(speaker.press_and_be_heard(&ear).await.as_millis());
        assert_eq!(speaker.sole_track().await, sid);
        speaker.say(Up);
        tokio::time::sleep(Duration::from_millis(500)).await;
    }
    {
        let log = speaker.log.lock().unwrap();
        println!(
            "{kind:?}: {ROUNDS} rounds; is_published: {} true, {} false; joins {}, publishes {}, unpublishes {}; reconnected after ms {took:?}; a press heard after ms {heard:?}",
            log.published.iter().filter(|published| **published).count(),
            log.published
                .iter()
                .filter(|published| !**published)
                .count(),
            log.connects,
            log.publishes,
            log.unpublishes,
        );
        assert_eq!(log.published, [true; ROUNDS]);
        assert_eq!(
            (log.connects, log.publishes, log.unpublishes),
            (1, 1, 0),
            "a healthy track was withdrawn"
        );
    }
    speaker.leave().await;
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
#[ignore = "needs Docker and the pinned livekit-server image, curl and python3, and the ports 7880 to 7882 on loopback"]
async fn the_microphone_is_published_whenever_a_resume_is_over() {
    reconnects(Cut::Resume).await;
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
#[ignore = "needs Docker and the pinned livekit-server image, curl and python3, and the ports 7880 to 7882 on loopback"]
async fn the_microphone_is_published_whenever_a_full_reconnect_is_over() {
    reconnects(Cut::Full).await;
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
#[ignore = "needs Docker and the pinned livekit-server image, curl and python3, and the ports 7880 to 7882 on loopback"]
async fn the_microphone_is_published_whenever_a_restart_of_the_server_is_over() {
    reconnects(Cut::ServerRestart).await;
}

/// The server takes the microphone away from somebody who is speaking, and gives it back.
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
#[ignore = "needs Docker and the pinned livekit-server image, curl and python3, and the ports 7880 to 7882 on loopback"]
async fn a_permission_taken_away_ends_the_speech_and_given_back_waits_for_a_press() {
    let _server = Server::start();
    let ear = Ear::join().await;
    let speaker = Speaker::join(URL.to_owned()).await;
    for round in 1..=5 {
        let before = speaker.sole_track().await;
        speaker.press_and_be_heard(&ear).await;
        let asked = Instant::now();
        // No source but the camera: an empty list would mean every source.
        set_sources(SPEAKER, r#""CAMERA""#);
        let answered = Instant::now();
        speaker.blocked_by(&json!(["no_publish_grant"])).await;
        let shown = Instant::now();
        assert_eq!(speaker.own()["transmitting"], false);
        tokio::time::sleep(Duration::from_millis(500)).await;
        let last = *ear.loud(asked, Instant::now()).last().unwrap();
        println!(
            "round {round}: after the server's answer, the state after {:?}, the last frame {}",
            shown.saturating_duration_since(answered),
            match last.checked_duration_since(answered) {
                Some(after) => format!("{after:?} after it"),
                None => format!("{:?} before it", answered - last),
            }
        );
        assert!(
            last < answered + Duration::from_millis(400),
            "still heard {:?} after the permission was gone",
            last - answered
        );
        ear.hears_nothing("the permission is gone").await;
        until("the old track gone", Duration::from_secs(5), || {
            tracks(SPEAKER).is_empty()
        })
        .await;

        // The key is still held.
        set_sources(SPEAKER, r#""MICROPHONE""#);
        speaker.blocked_by(&json!([])).await;
        ear.hears_nothing("given back, without a fresh press").await;
        assert_eq!(speaker.own()["transmitting"], false);
        assert_ne!(
            speaker.sole_track().await,
            before,
            "the track the server closed"
        );
        speaker.say(Up);
        let heard = speaker.press_and_be_heard(&ear).await;
        println!("round {round}: given back, a fresh press heard after {heard:?}");
        speaker.sole_track().await;
        speaker.say(Up);
        tokio::time::sleep(Duration::from_millis(500)).await;
        ear.hears_nothing("the key is up").await;
        let log = speaker.log.lock().unwrap();
        assert_eq!(
            (log.connects, log.publishes, log.unpublishes),
            (1, 1 + round, round)
        );
    }
    speaker.leave().await;
}
