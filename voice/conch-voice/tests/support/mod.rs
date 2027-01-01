//! What the tests of `conch-voice join` stand on: a fake SDK ([`fake`]), a stub `conchd`
//! ([`stub`]), and a [`Rig`] that runs the real session loop between them, with a tone for
//! a microphone that never stops, and collects what it writes. The tests of
//! `conch-voice managed` stand on the same, run by [`managed::ManagedRig`].
//!
//! No test here needs a microphone, PipeWire, a keyboard or LiveKit, and none sleeps for
//! longer than the thing it waits for: every wait the loop makes is shortened through
//! [`Timings`], and a test waits for a condition, not for a time.

// Each test binary uses its own part of this module.
#![allow(dead_code)]

pub mod fake;
pub mod held;
pub mod keyboard;
pub mod managed;
pub mod reaped;
pub mod script;
pub mod stub;

use std::io::Write;
use std::sync::atomic::{AtomicBool, AtomicU32, Ordering};
use std::sync::{Arc, Condvar, Mutex};
use std::time::Duration;

use conch_voice::Error;
use conch_voice::livekit::ShareAudioOwner;
use conch_voice::output::Output;
use conch_voice::presence::PresenceTimings;
use conch_voice::receive::BoxedSink;
use conch_voice::reports::ReportTimings;
use conch_voice::secrets::Scrubber;
use conch_voice::session::{self, Conchd, DeviceSwitch, Input, Settings, Timings};
use conch_voice::transmit::{self, BoxedMic};
use conch_voice_api::{Secret, ServerAddress};
use conch_voice_audio::{CountingSink, MicSource, ToneSource};
use conch_voice_control::{DEFAULT_OPEN_HANG_MS, DEFAULT_OPEN_THRESHOLD_DB, LineCommand, TalkMode};
use serde_json::Value;
use tokio::sync::mpsc;
use tokio::task::JoinHandle;

use self::fake::FakeSdk;
use self::held::Held;
use self::stub::{FAKE_LOGIN, Stub};

/// The channel every test joins.
pub const CHANNEL: &str = "ops";

/// How long a test waits for something that should happen at once before it fails.
const PATIENCE: Duration = Duration::from_secs(10);

/// What a session wrote, shared with the test.
#[derive(Clone, Default)]
pub struct Written(Arc<Mutex<Vec<u8>>>);

impl Write for Written {
    fn write(&mut self, bytes: &[u8]) -> std::io::Result<usize> {
        self.0.lock().unwrap().extend_from_slice(bytes);
        Ok(bytes.len())
    }

    fn flush(&mut self) -> std::io::Result<()> {
        Ok(())
    }
}

/// Whoever reads the client's standard output, who can stop reading: while stopped, a write
/// does not return, as a write to a full pipe or to a terminal under Ctrl-S does not. What
/// was read goes where the test reads it back.
#[derive(Clone, Default)]
pub struct Reader {
    read: Written,
    stopped: Arc<(Mutex<bool>, Condvar)>,
    /// True while a write is waiting for the reader.
    waiting: Arc<AtomicBool>,
}

impl Reader {
    /// Stops reading, or reads again.
    pub fn stop(&self, stopped: bool) {
        *self.stopped.0.lock().unwrap() = stopped;
        self.stopped.1.notify_all();
    }

    /// Whether a write is stuck waiting to be read.
    pub fn is_waited_for(&self) -> bool {
        self.waiting.load(Ordering::SeqCst)
    }
}

impl Write for Reader {
    fn write(&mut self, bytes: &[u8]) -> std::io::Result<usize> {
        let mut stopped = self.stopped.0.lock().unwrap();
        while *stopped {
            self.waiting.store(true, Ordering::SeqCst);
            stopped = self.stopped.1.wait(stopped).unwrap();
        }
        self.waiting.store(false, Ordering::SeqCst);
        self.read.write(bytes)
    }

    fn flush(&mut self) -> std::io::Result<()> {
        Ok(())
    }
}

/// Writes to standard output as well as to what the test reads back: for a test that is
/// itself run as a process, to see what really reaches a terminal.
struct AlsoStdout(Written);

impl Write for AlsoStdout {
    fn write(&mut self, bytes: &[u8]) -> std::io::Result<usize> {
        std::io::stdout().write_all(bytes)?;
        self.0.write(bytes)
    }

    fn flush(&mut self) -> std::io::Result<()> {
        std::io::stdout().flush()
    }
}

impl Written {
    /// Everything written so far.
    pub fn text(&self) -> String {
        String::from_utf8(self.0.lock().unwrap().clone()).unwrap()
    }

    /// Every line written so far, as the JSON object it is.
    pub fn events(&self) -> Vec<Value> {
        self.text()
            .lines()
            .map(|line| {
                assert!(line.starts_with('{'), "not an object: {line}");
                serde_json::from_str(line).unwrap()
            })
            .collect()
    }
}

/// Waits until `met` is true, looking every few milliseconds.
///
/// # Panics
///
/// If it is still false after [`PATIENCE`], with `what` and whatever `context` says.
pub async fn until(what: &str, context: impl Fn() -> String, met: impl Fn() -> bool) {
    let deadline = tokio::time::Instant::now() + PATIENCE;
    while !met() {
        assert!(
            tokio::time::Instant::now() < deadline,
            "timed out waiting for {what}\n{}",
            context()
        );
        tokio::time::sleep(Duration::from_millis(2)).await;
    }
}

/// An address nothing answers at, held for as long as the returned socket lives.
///
/// A port that was bound and then let go can be handed to the next `bind` of any test running
/// beside this one, and a client sent there would meet another test's stub. A socket that is
/// bound and never made to listen keeps the port to itself. Linux refuses the connect, and
/// macOS and Windows may let it time out.
pub fn refused_address() -> (String, tokio::net::TcpSocket) {
    let socket = tokio::net::TcpSocket::new_v4().unwrap();
    socket.bind("127.0.0.1:0".parse().unwrap()).unwrap();
    let url = format!("http://{}", socket.local_addr().unwrap());
    (url, socket)
}

/// Waits long enough for several frames to have been sent if anything were sending them:
/// the pause after which "no frame was sent" means something.
pub async fn several_frames() {
    tokio::time::sleep(Duration::from_millis(60)).await;
}

/// Every wait of the session loop, shortened to milliseconds. The reconnect grace is left
/// as the design has it; the test of it shortens that one itself.
pub fn quick() -> Timings {
    Timings {
        reconnect_grace: Duration::from_secs(20),
        // Longer than any test holds a join or a publish; the tests of these two limits
        // shorten them themselves.
        connect_limit: Duration::from_secs(5),
        publish_limit: Duration::from_secs(5),
        close_limit: Duration::from_secs(2),
        attempt_limit: Duration::from_millis(300),
        gate_shut_grace: Duration::from_millis(150),
        // The design's: a report the stub answers at once never meets it, and a test that
        // wants to see it run out shortens it itself.
        report_wait: conch_voice::session::REPORT_WAIT,
        report_flush: Duration::from_secs(2),
        output_flush: Duration::from_millis(200),
        stats_every: Duration::from_millis(50),
        // A wait of one second becomes five milliseconds.
        wait_divisor: 200,
        reports: ReportTimings {
            waits: vec![Duration::from_millis(10), Duration::from_millis(10)],
        },
        presence: PresenceTimings {
            first_wait: Duration::from_millis(20),
            longest_wait: Duration::from_millis(40),
        },
        // The design's: a test of the wait shortens it itself.
        standing: conch_voice::standing::StandingTimes::default(),
        jitter: || u32::MAX,
        // The real clock. A test whose microphone is a script gives the transmit task one
        // that counts the script's frames instead ([`script::Played::clock`]).
        transmit_clock: transmit::TxClock::real(),
        // The design's: a test of the retry shortens it itself.
        mic_retry_first: conch_voice::session::MIC_RETRY_FIRST,
        mic_retry_longest: conch_voice::session::MIC_RETRY_LONGEST,
    }
}

/// How a rig differs from the usual one.
pub struct Setup {
    pub json: bool,
    pub timings: Timings,
    pub release_tail_ms: u32,
    pub max_transmit: Duration,
    /// The push-to-talk limit (`--transmit-ceiling-secs`); `max_transmit` when `None`.
    pub push_to_talk_max: Option<Duration>,
    /// How long one attempt at a transmit report may take.
    pub report_timeout: Duration,
    pub sink_tones: Vec<f32>,
    /// The server to talk to, if not the stub.
    pub server: Option<String>,
    /// Write to the process's standard output as well.
    pub also_stdout: bool,
    /// The key device the session is told it has, for the status. The test starts the
    /// watcher itself, on [`Rig::inputs`].
    pub key_device: Option<String>,
    /// What the session adds when no connection to `conchd` could be made.
    pub unreachable_note: Option<String>,
    /// `--share-audio-owner`.
    pub share_audio_owner: ShareAudioOwner,
    /// Write as the real client does, through the queue and its writer thread, to a
    /// [`Reader`] that the test can stop. Otherwise each line is written where it is
    /// shown, which keeps a test's view of the output exact.
    pub queued: bool,
    /// `audio.talk_mode`, `audio.open_threshold_db` and `audio.open_hang_ms`.
    pub talk_mode: TalkMode,
    pub open_threshold_db: i32,
    pub open_hang_ms: u32,
    /// Makes the microphone instead of the tone that never stops: a scripted one, for the
    /// open microphone ([`script`]).
    pub microphone: Option<MakeMic>,
    /// Opens the microphone by the name the session asks for, instead of `microphone`: for
    /// the tests of a switch of device.
    pub open_mic: Option<OpenNamedMic>,
    /// Opens the speakers by the name the session asks for, instead of a counting sink.
    pub open_sink: Option<OpenNamedSink>,
    /// `audio.echo_cancellation` (#186): the session makes the SDK's echo canceller.
    pub echo_cancellation: bool,
}

/// Makes a microphone, each time the session opens one.
pub type MakeMic = Arc<dyn Fn() -> BoxedMic + Send + Sync>;
/// Opens the microphone named, or the default one for `None`.
pub type OpenNamedMic = Arc<dyn Fn(Option<&str>) -> Result<Option<BoxedMic>, Error> + Send + Sync>;
/// Opens the speakers named, or the default ones for `None`.
pub type OpenNamedSink = Arc<dyn Fn(Option<&str>) -> Result<BoxedSink, Error> + Send + Sync>;

impl Default for Setup {
    fn default() -> Self {
        Self {
            json: true,
            timings: quick(),
            release_tail_ms: 20,
            max_transmit: Duration::from_secs(120),
            push_to_talk_max: None,
            // As long as every other request is given (`Rig::start_scrubbing`). An attempt
            // that runs out is tried again, and the stub, which had the first and answered it
            // late, records the state twice: on a loaded machine a stub's answer can take
            // longer than 200 ms, and with that bound a test that counts reports failed one
            // run in twenty (issue #957). A test of a report that runs out sets its own.
            report_timeout: Duration::from_secs(2),
            sink_tones: vec![440.0, 880.0],
            server: None,
            also_stdout: false,
            key_device: None,
            unreachable_note: None,
            share_audio_owner: ShareAudioOwner::Helper,
            queued: false,
            talk_mode: TalkMode::PushToTalk,
            open_threshold_db: DEFAULT_OPEN_THRESHOLD_DB,
            open_hang_ms: DEFAULT_OPEN_HANG_MS,
            microphone: None,
            open_mic: None,
            open_sink: None,
            echo_cancellation: false,
        }
    }
}

/// A running `conch-voice join`, between a fake SDK and a stub `conchd`.
pub struct Rig {
    pub sdk: FakeSdk,
    pub conchd: Stub,
    pub scrubber: Arc<Scrubber>,
    pub out: Written,
    /// Who reads the output, when it is queued ([`Setup::queued`]).
    pub reader: Reader,
    inputs: mpsc::UnboundedSender<Input>,
    /// How many times the microphone source was opened.
    mic_opened: Arc<AtomicU32>,
    /// How many microphone sources have been dropped, which is what closes a real one.
    mic_closed: Arc<AtomicU32>,
    /// The name the microphone was opened with, each time.
    mic_names: Names,
    /// The name the speakers were opened with, each time.
    sink_names: Names,
    /// Keeps the session loop from running while a test says so.
    pub session_loop: Held,
    session: JoinHandle<Result<(), Error>>,
}

/// The names devices were opened with, in order: `None` for the default.
type Names = Arc<Mutex<Vec<Option<String>>>>;

impl Rig {
    /// Starts a session with the usual setup.
    pub async fn start() -> Self {
        Self::start_with(Stub::start().await, Setup::default(), |_| {}).await
    }

    /// Starts a session against `conchd`, after `arrange` has prepared the fake SDK.
    pub async fn start_with(conchd: Stub, setup: Setup, arrange: impl FnOnce(&FakeSdk)) -> Self {
        Self::start_scrubbing(Scrubber::new(), conchd, setup, arrange).await
    }

    /// As [`Rig::start_with`], with a scrubber the test already shares with a logger.
    pub async fn start_scrubbing(
        scrubber: Arc<Scrubber>,
        conchd: Stub,
        setup: Setup,
        arrange: impl FnOnce(&FakeSdk),
    ) -> Self {
        let sdk = FakeSdk::new(Arc::clone(&scrubber));
        arrange(&sdk);
        let server = setup.server.clone().unwrap_or_else(|| conchd.url());
        let server = ServerAddress::parse(&server).unwrap();
        let token = Secret::new(FAKE_LOGIN);
        scrubber.always(&token);
        let api = Conchd::new(
            &server,
            &token,
            Duration::from_secs(2),
            setup.report_timeout,
        )
        .unwrap();

        let mic_opened = Arc::new(AtomicU32::new(0));
        let opened = Arc::clone(&mic_opened);
        let mic_closed = Arc::new(AtomicU32::new(0));
        let closed = Arc::clone(&mic_closed);
        let microphone = setup.microphone.clone();
        let named_mic = setup.open_mic.clone();
        let mic_names = Names::default();
        let sink_names = Names::default();
        let settings = Settings {
            destination: conch_voice_api::Destination::Channel(CHANNEL.to_owned()),
            // A tone that is never silent and never stops: whatever does not reach the
            // fake's audio source was stopped by the gate, not by there being nothing to send.
            open_mic: Box::new({
                let names = Arc::clone(&mic_names);
                move |name| {
                    opened.fetch_add(1, Ordering::SeqCst);
                    names.lock().unwrap().push(name.map(str::to_owned));
                    let mic: Option<BoxedMic> = match (&named_mic, &microphone) {
                        (Some(open), _) => open(name)?,
                        (None, Some(make)) => Some(make()),
                        (None, None) => Some(Box::new(ToneSource::new(440.0, 0.25)?)),
                    };
                    Ok(mic.map(|mic| {
                        Box::new(Closing(Forward(mic), Arc::clone(&closed))) as BoxedMic
                    }))
                }
            }),
            open_sink: {
                let tones = setup.sink_tones.clone();
                let (names, named) = (Arc::clone(&sink_names), setup.open_sink.clone());
                Box::new(move |name| {
                    names.lock().unwrap().push(name.map(str::to_owned));
                    match &named {
                        Some(open) => open(name),
                        None => Ok(Box::new(CountingSink::new(&tones)?) as BoxedSink),
                    }
                })
            },
            // The defaults: PipeWire's, as when `voice.toml` names none.
            input: None,
            output: None,
            sink_tones: setup.sink_tones,
            release_tail_ms: setup.release_tail_ms,
            max_transmit: setup.max_transmit,
            push_to_talk_max: setup.push_to_talk_max.unwrap_or(setup.max_transmit),
            echo_cancellation: setup.echo_cancellation,
            talk_mode: setup.talk_mode,
            level: transmit::level_config(setup.open_threshold_db, setup.open_hang_ms),
            key_device: setup.key_device,
            unreachable_note: setup.unreachable_note,
            share_audio_owner: setup.share_audio_owner,
            // `join` never captures a share's sound.
            share_audio: conch_voice::share_capture::ShareSource::Unsupported,
            timings: setup.timings,
        };
        let out = Written::default();
        let writer: Box<dyn Write + Send> = if setup.also_stdout {
            Box::new(AlsoStdout(out.clone()))
        } else {
            Box::new(out.clone())
        };
        let reader = Reader {
            read: out.clone(),
            ..Reader::default()
        };
        let output = if setup.queued {
            Output::queued(setup.json, Box::new(reader.clone()))
        } else {
            Output::new(setup.json, writer)
        };
        let (inputs, received) = mpsc::unbounded_channel();
        let session_loop = Held::default();
        let session = tokio::spawn(session_loop.clone().over(session::join(
            settings,
            api,
            sdk.clone(),
            Arc::clone(&scrubber),
            received,
            output,
        )));
        Self {
            sdk,
            conchd,
            scrubber,
            out,
            reader,
            inputs,
            mic_opened,
            mic_closed,
            mic_names,
            sink_names,
            session_loop,
            session,
        }
    }

    /// One line on "standard input".
    pub fn line(&self, command: LineCommand) {
        self.input(Input::Line(command));
    }

    pub fn input(&self, input: Input) {
        self.inputs.send(input).unwrap();
    }

    /// Where the session takes its inputs from: for a key device's watcher to write to.
    pub fn inputs(&self) -> mpsc::UnboundedSender<Input> {
        self.inputs.clone()
    }

    /// How many times the microphone source was opened.
    pub fn mic_opened(&self) -> u32 {
        self.mic_opened.load(Ordering::SeqCst)
    }

    /// How many microphone sources have been dropped: a real one closes its stream then.
    pub fn mic_closed(&self) -> u32 {
        self.mic_closed.load(Ordering::SeqCst)
    }

    /// The names the microphone was opened with so far, in order: `None` for the default.
    pub fn mic_names(&self) -> Vec<Option<String>> {
        self.mic_names.lock().unwrap().clone()
    }

    /// The names the speakers were opened with so far, in order.
    pub fn sink_names(&self) -> Vec<Option<String>> {
        self.sink_names.lock().unwrap().clone()
    }

    /// Asks the session to use this microphone and these speakers from now on: `None`
    /// leaves a side alone.
    pub fn switch(&self, input: Option<&str>, output: Option<&str>) {
        self.input(Input::SwitchDevices(DeviceSwitch {
            input: input.map(str::to_owned),
            output: output.map(str::to_owned),
        }));
    }

    pub fn events(&self) -> Vec<Value> {
        self.out.events()
    }

    /// The objects written so far whose `event` is `name`.
    pub fn events_named(&self, name: &str) -> Vec<Value> {
        let mut events = self.events();
        events.retain(|event| event["event"] == name);
        events
    }

    /// The latest `self` object: the user's own state.
    pub fn own(&self) -> Value {
        self.events_named("self").pop().unwrap_or(Value::Null)
    }

    /// The `state` of every `connection` object so far, in order.
    pub fn connection_states(&self) -> Vec<String> {
        self.events_named("connection")
            .iter()
            .map(|event| event["state"].as_str().unwrap().to_owned())
            .collect()
    }

    /// Waits for something to be true of what was written and done.
    pub async fn until(&self, what: &str, met: impl Fn(&Rig) -> bool) {
        until(
            what,
            || {
                format!(
                    "written:\n{}\nsdk: {:?}\nreports: {:?}",
                    self.out.text(),
                    self.sdk.control_calls(),
                    self.conchd.reported()
                )
            },
            || met(self),
        )
        .await;
    }

    /// Waits until the client has said `connected` this many times in all.
    pub async fn connected(&self, times: usize) {
        self.until("connected", |rig| {
            rig.connection_states()
                .iter()
                .filter(|state| *state == "connected")
                .count()
                >= times
        })
        .await;
    }

    /// Waits until a press would transmit: connected, allowed, with a microphone.
    pub async fn ready(&self) {
        self.until("ready to talk", |rig| {
            let own = rig.own();
            own["blocked"] == serde_json::json!([]) && own["transmitting"] == false
        })
        .await;
    }

    /// Waits until the user's own state says a transmission is in progress.
    pub async fn talking(&self) {
        self.until("talking", |rig| rig.own()["transmitting"] == true)
            .await;
    }

    /// Waits until the user's own state says no transmission is in progress.
    pub async fn not_talking(&self) {
        self.until("not talking", |rig| rig.own()["transmitting"] == false)
            .await;
    }

    /// Waits until `conchd` has received this many transmit reports.
    pub async fn reported(&self, count: usize) {
        self.until("transmit reports", |rig| {
            rig.conchd.reported().len() >= count
        })
        .await;
    }

    /// How many `stopped` transmit reports the fake conchd has been sent.
    pub fn stopped(&self) -> usize {
        self.conchd
            .reported()
            .iter()
            .filter(|state| *state == "stopped")
            .count()
    }

    /// Waits until there are more than `before` `stopped` reports: the gate has said
    /// it shut. Since a forced shut is shown as not transmitting before the gate's
    /// word (#293), a test that counts frames after one waits for this first.
    pub async fn stopped_beyond(&self, before: usize) {
        self.until("a stopped report", |rig| rig.stopped() > before)
            .await;
    }

    /// Waits until the fake's audio source has been handed more than `before` frames.
    pub async fn frames_beyond(&self, before: u64) {
        self.until("frames at the audio source", |rig| {
            rig.sdk.frames() > before
        })
        .await;
    }

    /// Waits for the session to end, and gives what `join` returned.
    pub async fn ended(self) -> (Result<(), Error>, Ended) {
        let result = tokio::time::timeout(PATIENCE, self.session)
            .await
            .unwrap_or_else(|_| panic!("the session did not end\n{}", self.out.text()))
            .unwrap();
        let ended = Ended {
            sdk: self.sdk,
            conchd: self.conchd,
            out: self.out,
            reader: self.reader,
            mic_closed: self.mic_closed,
        };
        (result, ended)
    }
}

/// A microphone that counts when it is dropped.
struct Closing<M>(M, Arc<AtomicU32>);

impl<M: MicSource> MicSource for Closing<M> {
    fn read(&mut self, frame: &mut conch_voice_audio::Frame) -> conch_voice_audio::MicRead {
        self.0.read(frame)
    }
}

/// A boxed microphone, as a microphone: what it is asked, it passes on.
struct Forward(BoxedMic);

impl MicSource for Forward {
    fn read(&mut self, frame: &mut conch_voice_audio::Frame) -> conch_voice_audio::MicRead {
        self.0.read(frame)
    }

    fn pacing(&self) -> conch_voice_audio::Pacing {
        self.0.pacing()
    }

    fn forget_waiting(&mut self) {
        self.0.forget_waiting();
    }
}

impl<M> Drop for Closing<M> {
    fn drop(&mut self) {
        self.1.fetch_add(1, Ordering::SeqCst);
    }
}

/// What is left of a rig whose session has ended.
pub struct Ended {
    pub sdk: FakeSdk,
    pub conchd: Stub,
    pub out: Written,
    pub reader: Reader,
    mic_closed: Arc<AtomicU32>,
}

impl Ended {
    /// How many microphone sources were dropped by the time the session ended or since.
    pub fn mic_closed(&self) -> u32 {
        self.mic_closed.load(Ordering::SeqCst)
    }
}
