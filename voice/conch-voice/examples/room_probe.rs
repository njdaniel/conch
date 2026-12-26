//! `room_probe`: one process that is in up to seven LiveKit rooms at once, publishes one
//! microphone track in each room it is told to and listens to everybody else's (issue #3392).
//!
//! Input: options on the command line; the LiveKit address in `ROOM_PROBE_URL`; and one
//! command per line on standard input (`support/rooms.rs` has the exact form):
//!
//! - `join ROOM publish=HZ[+HZ...] NAME TOKEN` or `join ROOM listen NAME TOKEN`
//! - `leave ROOM`, `mute ROOM`, `unmute ROOM`
//! - `report`, for the process's statistics and what every joined room sent and received
//! - `quit`, which the end of the input also means
//!
//! ROOM is an index from 0 to 6, and the only thing a room is called in the output. NAME is
//! the room's name, which the probe needs only to keep it out of what it writes. A token
//! comes with its `join`, never as an argument and not in the environment: it lives 15 s, and
//! seven of them cannot wait there for their turn.
//!
//! Output: one JSON object per line on standard output, as `sdk_probe` writes, each with `ev`
//! and `t_ms`; the first and last lines also carry the wall clock. What happened in a room has
//! `room`, its index, and `session`, which counts the joins of that room. It never prints a
//! token or a room name: every string from the SDK goes through `Secrets::redact` first.
//!
//! Each room is a task of its own, with its own connection, audio source and track. A join
//! that fails, a room that is lost and a task that panics end that room (`room_over` says
//! why) and nothing else. The process owns one WebRTC engine, which the SDK shares between
//! rooms (`LkRuntime::instance`).
//!
//! The SDK is asked for what it gives by default, as `conch-voice` does: a single peer
//! connection per room (`RoomOptions::default` in livekit 0.9.4, src/room/mod.rs:475), unless
//! `--dual` asks for two. What it really used is its own answer
//! (`Room::is_single_peer_connection_active`, src/room/mod.rs:971: true when the server took
//! the `/rtc/v1` signalling path). `report` adds a second fact: the number of WebRTC
//! statistics records of each connection, and there is no subscriber connection to have any
//! in single mode (src/rtc_engine/rtc_session.rs:618 and 921).
//!
//! It needs a LiveKit server, so it is an example and not a test. `go run ./e2e/sdkprobe
//! -only rooms` starts the server, mints the tokens and reads these lines.

use std::borrow::Cow;
use std::collections::HashMap;
use std::io::BufRead;
use std::process::ExitCode;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use conch_voice_audio::{FRAME_LEN, SAMPLE_RATE};
use futures_util::StreamExt;
use livekit::options::TrackPublishOptions;
use livekit::prelude::*;
use livekit::webrtc::audio_frame::AudioFrame;
use livekit::webrtc::audio_source::native::NativeAudioSource;
use livekit::webrtc::audio_source::{AudioSourceOptions, RtcAudioSource};
use livekit::webrtc::audio_stream::native::NativeAudioStream;
use livekit::webrtc::stats::RtcStats;
use serde_json::{Value, json};
use tokio::sync::mpsc;
use tokio::task::{AbortHandle, Id, JoinSet};
use tokio::time::MissedTickBehavior;

use support::report::{SECRETS, emit, emit_at, lock, now_ms, stats, unix_us};
use support::rooms::{Command, Join, MAX_ROOMS, Slots, parse, tones};
use support::signal::{Analyser, analyser, signal};

// The paths of the modules declared here are support/*.rs, beside this file. Files directly in
// examples/ would each be an example of their own.
mod support {
    pub mod report;
    pub mod rooms;
    pub mod signal;
}

/// What an audio source buffers before it makes its feeder wait.
const QUEUE_MS: u32 = 100;
/// How long a room gets for `Room::close` before the probe reports that it did not return.
const CLOSE_WAIT: Duration = Duration::from_secs(20);
/// How long a closed room gets to report its own `Disconnected`.
const LAST_EVENT_WAIT: Duration = Duration::from_millis(500);
/// How long a room gets for one reading of WebRTC's statistics.
const STATS_WAIT: Duration = Duration::from_secs(5);
/// No frame from a subscribed track for this long is reported as a stall.
const STALL: Duration = Duration::from_millis(200);

#[derive(Debug, thiserror::Error)]
enum ProbeError {
    #[error(
        "{0}\nusage: ROOM_PROBE_URL=ws://... room_probe [--listen-for=HZ[+HZ...]] [--dual] [--max-secs=N]"
    )]
    Usage(String),
    #[error("cannot start the runtime: {0}")]
    Runtime(#[from] std::io::Error),
}

struct Config {
    url: String,
    /// The tones every received track is searched for.
    listen_for: Vec<u32>,
    /// Ask for two peer connections in each room, not for the SDK's default.
    dual: bool,
    max_secs: u64,
}

fn config() -> Result<Config, ProbeError> {
    let usage = |why: &str| ProbeError::Usage(why.to_owned());
    let mut cfg = Config {
        url: std::env::var("ROOM_PROBE_URL").map_err(|_| usage("ROOM_PROBE_URL is not set"))?,
        listen_for: Vec::new(),
        dual: false,
        max_secs: 600,
    };
    for arg in std::env::args().skip(1) {
        let (name, value) = arg.split_once('=').unwrap_or((arg.as_str(), ""));
        match name {
            "--listen-for" => {
                cfg.listen_for =
                    tones(value).map_err(|_| usage("--listen-for needs frequencies"))?;
            }
            "--dual" => cfg.dual = true,
            "--max-secs" => {
                cfg.max_secs = value
                    .parse()
                    .map_err(|_| usage("--max-secs needs a number"))?;
            }
            // Not the argument itself: it could be a token that somebody put there.
            _ => return Err(usage("unknown option")),
        }
    }
    Ok(cfg)
}

// ------------------------------------------------------------------- rooms

/// One join of one room: what its events are marked with.
#[derive(Clone, Copy)]
struct Here {
    room: usize,
    session: u32,
}

impl Here {
    fn emit(self, ev: &str, fields: Value) {
        self.emit_at(now_ms(), ev, fields);
    }

    fn emit_at(self, t_ms: f64, ev: &str, mut fields: Value) {
        if let Value::Object(map) = &mut fields {
            map.insert("room".into(), json!(self.room));
            map.insert("session".into(), json!(self.session));
        }
        emit_at(t_ms, ev, fields);
    }
}

/// What the process asks of a room it is in.
enum Order {
    Leave,
    Mute(bool),
    Report,
}

struct Published {
    track: LocalAudioTrack,
    publication: LocalTrackPublication,
    voice: Arc<Voice>,
    /// The task that feeds the track: it ends with this.
    _feeder: JoinSet<()>,
}

/// The way from the signal to the track. Frames go to the audio source only while `open`,
/// as in a client with a transmit gate.
struct Voice {
    source: NativeAudioSource,
    open: AtomicBool,
    fed: AtomicU64,
}

/// Hands the source a frame every 10 ms.
async fn feed(here: Here, voice: Arc<Voice>, tones: Vec<u32>) {
    let mut signal = signal(&tones);
    let mut tick = tokio::time::interval(Duration::from_millis(10));
    tick.set_missed_tick_behavior(MissedTickBehavior::Skip);
    let mut samples = vec![0i16; FRAME_LEN];
    let mut failed = false;
    loop {
        tick.tick().await;
        if !voice.open.load(Ordering::Relaxed) {
            continue;
        }
        signal.fill(&mut samples);
        let frame = AudioFrame {
            data: Cow::Borrowed(samples.as_slice()),
            sample_rate: SAMPLE_RATE,
            num_channels: 1,
            samples_per_channel: FRAME_LEN as u32,
        };
        match voice.source.capture_frame(&frame).await {
            Ok(()) => {
                voice.fed.fetch_add(1, Ordering::Relaxed);
            }
            Err(err) if !failed => {
                failed = true;
                here.emit(
                    "capture_error",
                    json!({"error": SECRETS.redact(&format!("{err:?}"))}),
                );
            }
            Err(_) => {}
        }
    }
}

async fn publish(here: Here, room: &Room, tones: Vec<u32>) -> Result<Published, String> {
    let source = NativeAudioSource::new(AudioSourceOptions::default(), SAMPLE_RATE, 1, QUEUE_MS);
    let voice = Arc::new(Voice {
        source: source.clone(),
        open: AtomicBool::new(true),
        fed: AtomicU64::new(0),
    });
    let mut feeder = JoinSet::new();
    feeder.spawn(feed(here, voice.clone(), tones));
    let track = LocalAudioTrack::create_audio_track("mic", RtcAudioSource::Native(source));
    let began = now_ms();
    here.emit_at(began, "publish_call", json!({}));
    let options = TrackPublishOptions {
        source: TrackSource::Microphone,
        ..Default::default()
    };
    let publication = room
        .local_participant()
        .publish_track(LocalTrack::Audio(track.clone()), options)
        .await
        .map_err(|err| SECRETS.redact(&err.to_string()))?;
    let returned = now_ms();
    here.emit_at(
        returned,
        "published",
        json!({"publish_ms": returned - began, "muted": publication.is_muted()}),
    );
    Ok(Published {
        track,
        publication,
        voice,
        _feeder: feeder,
    })
}

/// One track that is received.
struct Heard {
    here: Here,
    speaker: String,
    track: RemoteAudioTrack,
    ear: Mutex<Ear>,
}

/// What was heard of a track so far. Every event about the track is written while this is
/// locked, so that none can follow `track_over`.
struct Ear {
    over: bool,
    frames: u64,
    stalls: u64,
    analyser: Box<dyn Analyser>,
}

impl Ear {
    fn totals(&self, speaker: &str) -> Value {
        json!({
            "speaker": speaker,
            "frames": self.frames,
            "stalls": self.stalls,
            "signal": self.analyser.totals(),
        })
    }
}

impl Heard {
    /// Ends the listening, and writes what the track yielded in its whole life.
    fn finish(&self) {
        let mut ear = lock(&self.ear);
        if !ear.over {
            ear.over = true;
            self.here.emit("track_over", ear.totals(&self.speaker));
        }
    }
}

/// Reads one remote audio track for as long as it yields frames.
///
/// WebRTC goes on yielding frames when no packets arrive, so a stall here means that the
/// process itself was held up. Audio that is missing shows in what the analyser finds.
async fn hear(heard: Arc<Heard>) {
    let here = heard.here;
    let mut stream = NativeAudioStream::new(heard.track.rtc_track(), SAMPLE_RATE as i32, 1);
    let speaker = heard.speaker.as_str();
    let (mut first, mut stalled, mut last_frame) = (true, false, now_ms());
    loop {
        let next = tokio::time::timeout(STALL, stream.next()).await;
        let mut ear = lock(&heard.ear);
        if ear.over {
            return;
        }
        let frame = match next {
            Ok(Some(frame)) => frame,
            Ok(None) => {
                here.emit("stream_end", json!({"speaker": speaker}));
                return;
            }
            Err(_) => {
                if !stalled {
                    stalled = true;
                    ear.stalls += 1;
                    here.emit_at(last_frame, "stall", json!({"speaker": speaker}));
                }
                continue;
            }
        };
        let t = now_ms();
        if first {
            first = false;
            here.emit_at(
                t,
                "first_frame",
                json!({"speaker": speaker, "samples": frame.samples_per_channel, "rate": frame.sample_rate}),
            );
        }
        if stalled {
            stalled = false;
            here.emit_at(
                t,
                "frames_resume",
                json!({"speaker": speaker, "gap_ms": t - last_frame}),
            );
        }
        ear.frames += 1;
        for (ev, mut fields) in ear.analyser.push(&frame.data) {
            if let Value::Object(map) = &mut fields {
                map.insert("speaker".into(), json!(speaker));
            }
            here.emit_at(t, ev, fields);
        }
        last_frame = t;
    }
}

/// One room while it is joined: everybody who is heard there.
struct Listening {
    here: Here,
    listen_for: Vec<u32>,
    /// Each track with its task. The task has to be ended with the track: in a single peer
    /// connection the speaker's next track comes over the same receiver, and the old stream
    /// would yield its audio a second time.
    heard: Vec<(Arc<Heard>, AbortHandle)>,
    /// The tasks; they end with this.
    tasks: JoinSet<()>,
}

impl Listening {
    /// Stops listening to the tracks that are not to be kept.
    fn keep(&mut self, kept: impl Fn(&Heard) -> bool) {
        self.heard.retain(|(heard, task)| {
            let keep = kept(heard);
            if !keep {
                task.abort();
                heard.finish();
            }
            keep
        });
    }

    /// Reports one event. Returns the reason when it was the end of the connection.
    fn on_event(&mut self, event: RoomEvent) -> Option<&'static str> {
        let here = self.here;
        match event {
            RoomEvent::Disconnected { reason } => {
                here.emit("disconnected", json!({"reason": reason.as_str_name()}));
                return Some(reason.as_str_name());
            }
            RoomEvent::Reconnecting => here.emit("reconnecting", json!({})),
            RoomEvent::Reconnected => here.emit("reconnected", json!({})),
            RoomEvent::ConnectionStateChanged(state) => {
                here.emit("connection_state", json!({"state": format!("{state:?}")}));
            }
            RoomEvent::TokenRefreshed { token } => {
                add_token("refreshed_token", &token);
                here.emit("token_refreshed", json!({}));
            }
            RoomEvent::ParticipantConnected(p) => {
                here.emit(
                    "participant_connected",
                    json!({"who": p.identity().to_string()}),
                );
            }
            RoomEvent::ParticipantDisconnected(p) => {
                here.emit(
                    "participant_disconnected",
                    json!({"who": p.identity().to_string()}),
                );
            }
            RoomEvent::TrackSubscribed {
                track, participant, ..
            } => {
                let speaker = participant.identity().to_string();
                here.emit("track_subscribed", json!({"who": speaker}));
                if let RemoteTrack::Audio(track) = track {
                    let heard = Arc::new(Heard {
                        here,
                        speaker,
                        track,
                        ear: Mutex::new(Ear {
                            over: false,
                            frames: 0,
                            stalls: 0,
                            analyser: analyser(&self.listen_for),
                        }),
                    });
                    let task = self.tasks.spawn(hear(heard.clone()));
                    self.heard.push((heard, task));
                }
            }
            RoomEvent::TrackUnsubscribed {
                track, participant, ..
            } => {
                self.keep(|heard| heard.track.sid() != track.sid());
                here.emit(
                    "track_unsubscribed",
                    json!({"who": participant.identity().to_string()}),
                );
            }
            RoomEvent::TrackSubscriptionFailed {
                participant, error, ..
            } => {
                here.emit(
                    "track_subscription_failed",
                    json!({
                        "who": participant.identity().to_string(),
                        "error": SECRETS.redact(&format!("{error:?}")),
                    }),
                );
            }
            RoomEvent::TrackMuted { participant, .. } => {
                here.emit(
                    "track_muted",
                    json!({"who": participant.identity().to_string()}),
                );
            }
            RoomEvent::TrackUnmuted { participant, .. } => {
                here.emit(
                    "track_unmuted",
                    json!({"who": participant.identity().to_string()}),
                );
            }
            RoomEvent::LocalTrackRepublished { .. } => {
                here.emit("local_track_republished", json!({}));
            }
            // Nothing here measures the others, and their fields may hold a room's name.
            _ => {}
        }
        None
    }

    /// What every track here has yielded so far, and how many frames this client has handed
    /// to its own.
    fn audio(&self, published: Option<&Published>) -> Value {
        let tracks: Vec<Value> = self
            .heard
            .iter()
            .map(|(h, _)| lock(&h.ear).totals(&h.speaker))
            .collect();
        json!({"tracks": tracks, "fed": published.map(|p| p.voice.fed.load(Ordering::Relaxed))})
    }

    /// WebRTC's own count of what each received track got and what this client sent.
    async fn rtp(&self, room: &Room) -> Value {
        let mut tracks = Vec::new();
        for (h, _) in &self.heard {
            let mut line = json!({"speaker": h.speaker});
            match h.track.get_stats().await {
                Ok(stats) => {
                    // One receiver, so one incoming stream.
                    for stat in stats {
                        if let RtcStats::InboundRtp(rtp) = stat {
                            line["packets"] = json!(rtp.received.packets_received);
                            line["bytes"] = json!(rtp.inbound.bytes_received);
                            line["lost"] = json!(rtp.received.packets_lost);
                            line["samples"] = json!(rtp.inbound.total_samples_received);
                            line["concealed_samples"] = json!(rtp.inbound.concealed_samples);
                        }
                    }
                }
                Err(err) => line["error"] = json!(SECRETS.redact(&err.to_string())),
            }
            tracks.push(line);
        }
        let mut all = json!({
            "tracks": tracks,
            "peer_connections": peer_connections(room),
        });
        match room.get_stats().await {
            Ok(stats) => {
                let (mut packets, mut bytes) = (0, 0);
                for stat in stats.publisher_stats.iter().chain(&stats.subscriber_stats) {
                    if let RtcStats::OutboundRtp(out) = stat {
                        packets += out.sent.packets_sent;
                        bytes += out.sent.bytes_sent;
                    }
                }
                all["sent"] = json!({"packets": packets, "bytes": bytes});
                all["publisher_records"] = json!(stats.publisher_stats.len());
                all["subscriber_records"] = json!(stats.subscriber_stats.len());
            }
            Err(err) => all["error"] = json!(SECRETS.redact(&err.to_string())),
        }
        all
    }
}

/// How many peer connections the SDK says this room has.
fn peer_connections(room: &Room) -> &'static str {
    if room.is_single_peer_connection_active() {
        "single"
    } else {
        "dual"
    }
}

/// Keeps a token, and the two parts of it that are its own, out of the output.
fn add_token(name: &str, token: &str) {
    SECRETS.add(name, token);
    // A shorter part is not a real token's, and might be a word that events need.
    for part in token.split('.').skip(1).filter(|part| part.len() >= 16) {
        SECRETS.add(name, part);
    }
}

/// Joins one room and stays until it is told to leave or the connection is lost. Returns how
/// it ended.
async fn hold(
    here: Here,
    cfg: Arc<Config>,
    join: Join,
    mut orders: mpsc::UnboundedReceiver<Order>,
    joined: mpsc::UnboundedSender<Here>,
) -> String {
    let mut options = RoomOptions::default();
    options.auto_subscribe = true;
    if cfg.dual {
        options.single_peer_connection = false;
    }
    let began = now_ms();
    here.emit_at(began, "connect_call", json!({}));
    let connected = tokio::select! {
        connected = Room::connect(&cfg.url, join.token.expose(), options) => connected,
        // Nothing but `Leave` is sent to a room that is not joined yet.
        _ = orders.recv() => {
            here.emit("connect_given_up", json!({"connect_ms": now_ms() - began}));
            return "left while connecting".to_owned();
        }
    };
    let (room, mut events) = match connected {
        Ok(connected) => connected,
        Err(err) => {
            here.emit(
                "connect_failed",
                json!({"connect_ms": now_ms() - began, "error": SECRETS.redact(&err.to_string())}),
            );
            return "could not connect".to_owned();
        }
    };
    here.emit(
        "connected",
        json!({
            "connect_ms": now_ms() - began,
            "who": room.local_participant().identity().to_string(),
            "peer_connections": peer_connections(&room),
        }),
    );

    let mut listening = Listening {
        here,
        listen_for: cfg.listen_for.clone(),
        heard: Vec::new(),
        tasks: JoinSet::new(),
    };
    let mut published: Option<Published> = None;
    let ended = {
        // Beside the events and not before them, so that somebody already talking is heard
        // while this client's own track is still on its way.
        let publishing = async {
            match join.publish {
                Some(tones) => publish(here, &room, tones).await.map(Some),
                None => Ok(None),
            }
        };
        tokio::pin!(publishing);
        let mut waiting = true;
        loop {
            tokio::select! {
                done = &mut publishing, if waiting => {
                    waiting = false;
                    match done {
                        Ok(track) => {
                            published = track;
                            let _ = joined.send(here);
                        }
                        Err(error) => {
                            here.emit("publish_failed", json!({"error": error}));
                            break "could not publish".to_owned();
                        }
                    }
                }
                event = events.recv() => match event {
                    Some(event) => {
                        if let Some(reason) = listening.on_event(event) {
                            break format!("lost: {reason}");
                        }
                    }
                    None => break "lost: the events ended".to_owned(),
                },
                order = orders.recv() => match order {
                    Some(Order::Leave) | None => break "left".to_owned(),
                    Some(Order::Mute(mute)) => match &published {
                        Some(p) => set_mute(here, p, mute),
                        None => here.emit("refused", json!({"why": "nothing is published in the room"})),
                    },
                    Some(Order::Report) => {
                        here.emit("audio", listening.audio(published.as_ref()));
                        match tokio::time::timeout(STATS_WAIT, listening.rtp(&room)).await {
                            Ok(rtp) => here.emit("rtp", rtp),
                            Err(_) => here.emit("rtp", json!({"error": "no statistics in time"})),
                        }
                    }
                },
            }
        }
    };

    // No more frames in either direction; then the connection.
    drop(published);
    listening.keep(|_| false);
    listening.tasks.shutdown().await;
    let closing = now_ms();
    let outcome = match tokio::time::timeout(CLOSE_WAIT, room.close()).await {
        Ok(Ok(())) => "closed".to_owned(),
        Ok(Err(err)) => SECRETS.redact(&err.to_string()),
        Err(_) => "close timed out".to_owned(),
    };
    let close_ms = now_ms() - closing;
    // The SDK's own event for a room that was just closed can come a moment after.
    if !ended.starts_with("lost") {
        let last = async {
            while let Some(event) = events.recv().await {
                if matches!(event, RoomEvent::Disconnected { .. }) {
                    return listening.on_event(event);
                }
            }
            None
        };
        let _ = tokio::time::timeout(LAST_EVENT_WAIT, last).await;
    }
    here.emit("closed", json!({"close_ms": close_ms, "outcome": outcome}));
    ended
}

fn set_mute(here: Here, published: &Published, mute: bool) {
    let t = now_ms();
    published.voice.open.store(!mute, Ordering::Relaxed);
    let ev = if mute {
        published.publication.mute();
        "mute_call"
    } else {
        published.publication.unmute();
        "unmute_call"
    };
    here.emit_at(
        t,
        ev,
        json!({
            "returned_after_ms": now_ms() - t,
            "muted": published.publication.is_muted(),
            "rtc_enabled": published.track.is_enabled(),
        }),
    );
}

// ----------------------------------------------------------------- process

/// Every room of this process, and the tasks that hold them.
struct Rooms {
    cfg: Arc<Config>,
    slots: Slots,
    orders: [Option<mpsc::UnboundedSender<Order>>; MAX_ROOMS],
    tasks: JoinSet<String>,
    /// Which join each task is: a task that panicked can say nothing but its id.
    by_task: HashMap<Id, Here>,
    joined: mpsc::UnboundedSender<Here>,
}

impl Rooms {
    fn on_command(&mut self, command: Command) {
        let (room, name, done) = match command {
            Command::Join { room, join } => (room, "join", self.join(room, join)),
            Command::Leave { room } => {
                let left = self.slots.leave(room);
                if left.is_ok() {
                    self.order(room, Order::Leave);
                }
                (room, "leave", left)
            }
            Command::Mute { room } => (room, "mute", self.mute(room, true)),
            Command::Unmute { room } => (room, "unmute", self.mute(room, false)),
            Command::Report => {
                emit("stats", stats());
                for room in self.slots.busy() {
                    if self.slots.check_joined(room).is_ok() {
                        self.order(room, Order::Report);
                    }
                }
                return;
            }
            Command::Quit => return,
        };
        if let Err(why) = done {
            emit(
                "refused",
                json!({"room": room, "command": name, "why": why.to_string()}),
            );
        }
    }

    fn join(&mut self, room: usize, join: Join) -> Result<(), support::rooms::Refusal> {
        // Before anything else: even a join that is refused must not show them.
        SECRETS.add("room_name", join.name.expose());
        add_token("join_token", join.token.expose());
        let session = self.slots.join(room)?;
        let here = Here { room, session };
        let (orders, inbox) = mpsc::unbounded_channel();
        self.orders[room] = Some(orders);
        let task = self.tasks.spawn(hold(
            here,
            self.cfg.clone(),
            join,
            inbox,
            self.joined.clone(),
        ));
        self.by_task.insert(task.id(), here);
        Ok(())
    }

    fn mute(&mut self, room: usize, mute: bool) -> Result<(), support::rooms::Refusal> {
        self.slots.check_joined(room)?;
        self.order(room, Order::Mute(mute));
        Ok(())
    }

    /// A room whose task has just ended does not take the order; `room_over` follows.
    fn order(&self, room: usize, order: Order) {
        if let Some(orders) = &self.orders[room] {
            let _ = orders.send(order);
        }
    }

    fn on_end(&mut self, ended: Result<(Id, String), tokio::task::JoinError>) {
        let (id, how) = match ended {
            Ok(ended) => ended,
            // Its message has been written by the panic hook.
            Err(err) => (err.id(), "the room's task panicked".to_owned()),
        };
        if let Some(here) = self.by_task.remove(&id) {
            if self.slots.over(here.room, here.session) {
                self.orders[here.room] = None;
            }
            here.emit(
                "room_over",
                json!({"how": how, "rooms_left": self.slots.busy().len()}),
            );
        }
    }

    /// Leaves every room at once and waits until all of them are over.
    async fn leave_all(&mut self) {
        for room in self.slots.busy() {
            if self.slots.leave(room).is_ok() {
                self.order(room, Order::Leave);
            }
        }
        let all_over = async {
            while let Some(ended) = self.tasks.join_next_with_id().await {
                self.on_end(ended);
            }
        };
        if tokio::time::timeout(CLOSE_WAIT + STATS_WAIT, all_over)
            .await
            .is_err()
        {
            emit("not_all_left", json!({"rooms": self.slots.busy()}));
        }
    }
}

/// Reads commands from standard input on a thread of its own. The end of input is `quit`, so
/// a probe never outlives the program that started it.
fn commands() -> mpsc::UnboundedReceiver<Command> {
    let (tx, rx) = mpsc::unbounded_channel();
    std::thread::spawn(move || {
        for line in std::io::stdin().lock().lines() {
            let Ok(line) = line else { break };
            match parse(&line) {
                Ok(command) => {
                    if tx.send(command).is_err() {
                        return;
                    }
                }
                // The reason only: the line may hold a token.
                Err(why) => emit("bad_command", json!({"why": why.to_string()})),
            }
        }
        let _ = tx.send(Command::Quit);
    });
    rx
}

async fn run(cfg: Config) {
    let deadline = tokio::time::sleep(Duration::from_secs(cfg.max_secs));
    tokio::pin!(deadline);
    let (joined, mut news) = mpsc::unbounded_channel();
    let mut rooms = Rooms {
        cfg: Arc::new(cfg),
        slots: Slots::default(),
        orders: Default::default(),
        tasks: JoinSet::new(),
        by_task: HashMap::new(),
        joined,
    };
    let mut commands = commands();
    loop {
        tokio::select! {
            command = commands.recv() => match command {
                Some(Command::Quit) | None => break,
                Some(command) => rooms.on_command(command),
            },
            Some(here) = news.recv() => {
                let Here { room, session } = here;
                // Not if it was told to leave meanwhile, or is over already.
                if rooms.slots.joined(room, session) {
                    here.emit("room_joined", json!({}));
                }
            }
            Some(ended) = rooms.tasks.join_next_with_id() => rooms.on_end(ended),
            () = &mut deadline => {
                emit("deadline", json!({}));
                break;
            }
        }
    }
    rooms.leave_all().await;
}

fn main() -> ExitCode {
    // A panic in one room's task ends that room only. Its message may quote the SDK, so it
    // is written as an event like any other.
    std::panic::set_hook(Box::new(|info| {
        emit(
            "panic",
            json!({"message": SECRETS.redact(&info.to_string())}),
        );
    }));
    emit("start", json!({"unix_us": unix_us()}));
    let started = config().and_then(|cfg| {
        let runtime = tokio::runtime::Builder::new_multi_thread()
            .enable_all()
            .build()?;
        Ok((cfg, runtime))
    });
    let (cfg, runtime) = match started {
        Ok(started) => started,
        Err(err) => {
            eprintln!("room_probe: {err}");
            return ExitCode::from(2);
        }
    };
    emit("stats_at_start", stats());
    runtime.block_on(run(cfg));
    emit("stats", stats());
    emit("exit", json!({"unix_us": unix_us()}));
    // Not a return: the runtime's shutdown would wait for the SDK's own threads.
    std::process::exit(0);
}
