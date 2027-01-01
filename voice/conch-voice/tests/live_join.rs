//! One person, two devices and a real LiveKit (issue #3894): a device that was offline while
//! its person joined voice on another must not take voice back when its SDK reconnects in
//! full. Two whole clients with the real SDK, as the same person, and somebody who listens.
//! `conchd` is the stub that keeps the current join as the real one does. The rules, and the
//! orders that need no LiveKit, are in `standing.rs`; this is the test of what those rules
//! take from livekit 0.9.4 and from the server:
//!
//! - the SDK shows the new connection (the participant's new id) no later than it says
//!   `Reconnected`, so the question is asked in time;
//! - LiveKit puts the other connection out with `DUPLICATE_IDENTITY`, and the client it did
//!   that to gets back in.
//!
//! It needs Docker and the pinned `livekit/livekit-server` image (pulled if missing), `curl`,
//! `python3` and the ports 7880 to 7882 on loopback (`support/livekit_server.rs`). So it is
//! ignored: run it with `cargo test -p conch-voice --test live_join -- --ignored
//! --nocapture`, which also prints what was measured. No microphone, no speakers, no
//! PipeWire (each microphone is a tone that never stops), no conchd.
#![allow(clippy::unwrap_used, clippy::expect_used)]

#[allow(dead_code)]
#[path = "support/livekit_server.rs"]
mod livekit_server;
mod support;

use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use conch_voice::Error;
use conch_voice::livekit::{LiveKit, LiveKitRoom, ShareAudioOwner, Subscription};
use conch_voice::output::Output;
use conch_voice::receive::BoxedSink;
use conch_voice::sdk::{Joined, SdkError, SdkEvent, Transport};
use conch_voice::secrets::Scrubber;
use conch_voice::session::{self, Conchd, Input, Settings, Timings};
use conch_voice::transmit::{self, BoxedMic};
use conch_voice_api::{Destination, Secret, ServerAddress};
use conch_voice_audio::{CountingSink, Frame, SAMPLE_RATE, ToneSource};
use conch_voice_control::LineCommand::{self, Down, Up};
use conch_voice_control::{
    DEFAULT_OPEN_HANG_MS, DEFAULT_OPEN_THRESHOLD_DB, DEFAULT_RELEASE_TAIL_MS, TalkMode,
};
use serde_json::{Value, json};
use tokio::net::{TcpListener, TcpStream};
use tokio::sync::{mpsc, watch};
use tokio::task::JoinHandle;

use livekit_server::{ROOM, Server, URL, token};
use support::stub::{FAKE_LOGIN, Stub};
use support::{CHANNEL, Written};

const PERSON: &str = "p1";
const LISTENER: &str = "p2";
/// What the person is told on the device they moved away from.
const MOVED_AWAY: &str = "you joined voice on another device";
/// The tones of the two devices, which the listener tells apart. Both are whole waves in a
/// 10 ms frame.
const OLD: f32 = 400.0;
const NEW: f32 = 1000.0;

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

/// The real transport, joining as the person at `url` whatever the session was told.
struct Through {
    inner: LiveKit,
    url: String,
}

impl Transport for Through {
    type Room = LiveKitRoom;

    async fn connect(
        &self,
        _url: &str,
        _token: &Secret,
        subscription: &Subscription,
    ) -> Result<Joined<LiveKitRoom>, SdkError> {
        let token = join_token(PERSON);
        self.inner.connect(&self.url, &token, subscription).await
    }
}

/// A `conch-voice join` of the person's, whose microphone is a tone that never stops.
struct Device {
    out: Written,
    inputs: mpsc::UnboundedSender<Input>,
    session: JoinHandle<Result<(), Error>>,
}

impl Device {
    /// Presses Join, for a connection to LiveKit at `url`.
    fn join(conchd: &Stub, url: String, tone: f32) -> Self {
        let (login, wait) = (Secret::new(FAKE_LOGIN), Duration::from_secs(5));
        let server = ServerAddress::parse(&conchd.url()).unwrap();
        let api = Conchd::new(&server, &login, wait, wait).unwrap();
        let scrubber = Scrubber::new();
        let transport = Through {
            inner: LiveKit::new(Arc::clone(&scrubber)),
            url,
        };
        let settings = Settings {
            destination: Destination::Channel(CHANNEL.to_owned()),
            open_mic: Box::new(move |_| {
                Ok(Some(Box::new(ToneSource::new(tone, 0.25)?) as BoxedMic))
            }),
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
        Self {
            out,
            inputs,
            session,
        }
    }

    fn say(&self, command: LineCommand) {
        // A device that has stopped takes no more keys.
        let _ = self.inputs.send(Input::Line(command));
    }

    /// The connection states shown so far.
    fn states(&self) -> Vec<String> {
        let mut shown = self.out.events();
        shown.retain(|event| event["event"] == "connection");
        shown
            .iter()
            .map(|event| event["state"].as_str().unwrap().to_owned())
            .collect()
    }

    /// Waits until a press would transmit.
    async fn ready(&self) {
        until("ready to talk", Duration::from_secs(30), || {
            let mut own: Vec<Value> = self.out.events();
            own.retain(|event| event["event"] == "self");
            own.pop().is_some_and(|own| own["blocked"] == json!([]))
        })
        .await;
    }

    async fn is_heard(&self, ear: &Ear, tone: f32) {
        self.ready().await;
        self.say(Up);
        let pressed = Instant::now();
        self.say(Down);
        let deadline = pressed + Duration::from_secs(10);
        while ear.heard(tone, pressed) <= 20 {
            assert!(
                Instant::now() < deadline,
                "{tone} Hz is not heard after a press: {:#?}",
                self.out
                    .events()
                    .iter()
                    .filter(|event| event["event"] != "stats")
                    .map(Value::to_string)
                    .collect::<Vec<_>>()
            );
            tokio::time::sleep(Duration::from_millis(2)).await;
        }
    }

    /// Presses the key again and again until the device has stopped, and checks that it
    /// stopped because the person is elsewhere.
    async fn stops_however_it_is_pressed(self) {
        let deadline = Instant::now() + Duration::from_secs(25);
        while !self.session.is_finished() {
            assert!(
                Instant::now() < deadline,
                "still there: {:?}",
                self.states()
            );
            self.say(Up);
            self.say(Down);
            tokio::time::sleep(Duration::from_millis(10)).await;
        }
        let error = self.session.await.unwrap().unwrap_err();
        assert_eq!(error.to_string(), MOVED_AWAY);
    }
}

/// Somebody else in the room: when each frame of each tone reached them.
#[derive(Clone, Default)]
struct Ear(Arc<Mutex<Vec<(f32, Instant)>>>);

impl Ear {
    async fn join() -> Self {
        let ear = Self::default();
        let (ready, mut is_ready) = watch::channel(false);
        let heard = ear.clone();
        tokio::spawn(async move {
            let (_room, mut events) = LiveKit::new(Scrubber::new())
                .connect(URL, &join_token(LISTENER), &Subscription::new(None))
                .await
                .unwrap();
            ready.send_replace(true);
            while let Some(event) = events.recv().await {
                if let SdkEvent::TrackSubscribed { frames, .. } = event {
                    heard.follow(frames);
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
                for tone in [OLD, NEW] {
                    if level(&frame, tone) > 0.05 {
                        heard.lock().unwrap().push((tone, Instant::now()));
                    }
                }
            }
        });
    }

    /// How many frames of `tone` have arrived since then.
    fn heard(&self, tone: f32, since: Instant) -> usize {
        let heard = self.0.lock().unwrap();
        heard
            .iter()
            .filter(|(of, at)| *of == tone && *at >= since)
            .count()
    }
}

/// The amplitude of one tone in a frame.
fn level(frame: &Frame, tone: f32) -> f32 {
    let (mut real, mut imaginary) = (0.0_f32, 0.0_f32);
    for (at, sample) in frame.iter().enumerate() {
        let angle = std::f32::consts::TAU * tone * at as f32 / SAMPLE_RATE as f32;
        real += sample * angle.cos();
        imaginary += sample * angle.sin();
    }
    2.0 * real.hypot(imaginary) / frame.len() as f32
}

/// What a [`Wire`] does with a new connection.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Way {
    Open,
    /// Taken and then kept waiting: the client's network is slow, or not there yet.
    Held,
    Refused,
}

/// Stands between a device and LiveKit's signalling, so that a test can cut it and hold a
/// new connection back. The media goes past it.
struct Wire {
    url: String,
    cuts: watch::Sender<u64>,
    way: watch::Sender<Way>,
}

impl Wire {
    async fn lay() -> Self {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let url = format!("ws://{}", listener.local_addr().unwrap());
        let (cuts, cut) = watch::channel(0);
        let (way, is) = watch::channel(Way::Open);
        tokio::spawn(async move {
            loop {
                let (mut near, _) = listener.accept().await.unwrap();
                if *is.borrow() == Way::Refused {
                    continue;
                }
                let (mut cut, mut is) = (cut.clone(), is.clone());
                let now = *cut.borrow_and_update();
                tokio::spawn(async move {
                    if is.wait_for(|way| *way == Way::Open).await.is_err() {
                        return;
                    }
                    let Ok(mut far) = TcpStream::connect("127.0.0.1:7880").await else {
                        return;
                    };
                    tokio::select! {
                        _ = tokio::io::copy_bidirectional(&mut near, &mut far) => {}
                        _ = cut.wait_for(|cuts| *cuts != now) => {}
                    }
                });
            }
        });
        Self { url, cuts, way }
    }

    /// The device goes offline. Its SDK's attempt to resume is turned away, so it starts
    /// over, and that connection is held until [`Wire::open`].
    async fn goes_offline(&self) {
        self.way.send_replace(Way::Refused);
        self.cuts.send_modify(|cuts| *cuts += 1);
        tokio::time::sleep(Duration::from_millis(150)).await;
        self.hold();
    }

    fn hold(&self) {
        self.way.send_replace(Way::Held);
    }

    fn open(&self) {
        self.way.send_replace(Way::Open);
    }
}

/// The old device and the person's `conchd`, with the old one in voice and heard.
async fn in_voice(ear: &Ear) -> (Stub, Wire, Device) {
    let conchd = Stub::start().await;
    conchd.knows_joins();
    let wire = Wire::lay().await;
    let old = Device::join(&conchd, wire.url.clone(), OLD);
    old.is_heard(ear, OLD).await;
    (conchd, wire, old)
}

/// P N R A: the old device's reconnect reaches LiveKit `after` the new one joined, and puts
/// it out. The old one sends nothing and stops; the new one is back by itself.
async fn the_old_device_comes_back_last(ear: &Ear, after: Duration) {
    let (conchd, wire, old) = in_voice(ear).await;
    wire.goes_offline().await;
    let new = Device::join(&conchd, URL.to_owned(), NEW);
    new.is_heard(ear, NEW).await;
    tokio::time::sleep(after).await;

    let released = Instant::now();
    wire.open();
    old.stops_however_it_is_pressed().await;
    let stopped = released.elapsed();
    until("the new device back", Duration::from_secs(20), || {
        new.states().iter().filter(|s| *s == "connected").count() == 2
    })
    .await;
    let back = released.elapsed();
    new.is_heard(ear, NEW).await;
    tokio::time::sleep(Duration::from_millis(500)).await;
    let leaked = ear.heard(OLD, released);
    println!(
        "old last, {after:?} after: stopped after {stopped:?}, the new one back after {back:?}, {leaked} frames of the old one's heard; joins {:?}",
        conchd
            .joins()
            .iter()
            .map(|(_, rejoin)| *rejoin)
            .collect::<Vec<_>>()
    );
    assert_eq!(leaked, 0);
    let joins = conchd.joins();
    assert_eq!(
        joins.len(),
        3,
        "the new device's rejoin, and none of the old one"
    );
    assert_eq!((&joins[2].0, joins[2].1), (&joins[1].0, true));
    new.say(LineCommand::Quit);
    new.session.await.unwrap().unwrap();
}

/// P R A N: the person has pressed Join on the new device, and the old one's reconnect
/// reaches LiveKit first, `before` the new one's connection. The old one sends nothing and
/// stops, and the new one joins an empty place.
async fn the_old_device_comes_back_first(ear: &Ear, before: Duration) {
    let (conchd, wire, old) = in_voice(ear).await;
    wire.goes_offline().await;
    let slow = Wire::lay().await;
    slow.hold();
    let new = Device::join(&conchd, slow.url.clone(), NEW);
    until("the press", Duration::from_secs(5), || {
        conchd.session_requests() == 2
    })
    .await;

    let released = Instant::now();
    wire.open();
    let opens = async {
        tokio::time::sleep(before).await;
        slow.open();
    };
    let stops = async {
        old.stops_however_it_is_pressed().await;
        released.elapsed()
    };
    let (stopped, ()) = tokio::join!(stops, opens);
    new.is_heard(ear, NEW).await;
    tokio::time::sleep(Duration::from_millis(500)).await;
    let leaked = ear.heard(OLD, released);
    println!(
        "old first, {before:?} before: stopped after {stopped:?}, {leaked} frames of the old one's heard"
    );
    assert_eq!(leaked, 0);
    new.say(LineCommand::Quit);
    new.session.await.unwrap().unwrap();
}

/// R A P N: the old device is back and talks, as it may: nobody has joined elsewhere. Then
/// the person moves, and it stops.
async fn an_ordinary_move(ear: &Ear, after: Duration) {
    let (conchd, wire, old) = in_voice(ear).await;
    wire.goes_offline().await;
    wire.open();
    until("the old device back", Duration::from_secs(20), || {
        old.states().iter().filter(|s| *s == "connected").count() == 2
    })
    .await;
    assert_eq!(conchd.questions().len(), 1);
    old.is_heard(ear, OLD).await;
    tokio::time::sleep(after).await;

    let new = Device::join(&conchd, URL.to_owned(), NEW);
    old.stops_however_it_is_pressed().await;
    let stopped = Instant::now();
    new.is_heard(ear, NEW).await;
    tokio::time::sleep(Duration::from_millis(500)).await;
    assert_eq!(ear.heard(OLD, stopped + Duration::from_millis(300)), 0);
    assert_eq!(
        new.states().iter().filter(|s| *s == "connected").count(),
        1,
        "nobody put the new device out"
    );
    println!("an ordinary move {after:?} after the reconnect");
    new.say(LineCommand::Quit);
    new.session.await.unwrap().unwrap();
}

const DELAYS: [Duration; 2] = [Duration::from_millis(500), Duration::from_secs(3)];

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
#[ignore = "needs Docker and the pinned livekit-server image, curl and python3, and the ports 7880 to 7882 on loopback"]
async fn an_old_device_that_comes_back_last_gives_voice_up_again() {
    let _server = Server::start();
    let ear = Ear::join().await;
    for delay in DELAYS {
        the_old_device_comes_back_last(&ear, delay).await;
    }
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
#[ignore = "needs Docker and the pinned livekit-server image, curl and python3, and the ports 7880 to 7882 on loopback"]
async fn an_old_device_that_comes_back_first_stops_before_the_new_one_is_there() {
    let _server = Server::start();
    let ear = Ear::join().await;
    for delay in DELAYS {
        the_old_device_comes_back_first(&ear, delay).await;
    }
}

#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
#[ignore = "needs Docker and the pinned livekit-server image, curl and python3, and the ports 7880 to 7882 on loopback"]
async fn a_device_that_is_back_keeps_voice_until_the_person_moves() {
    let _server = Server::start();
    let ear = Ear::join().await;
    for delay in DELAYS {
        an_ordinary_move(&ear, delay).await;
    }
}
