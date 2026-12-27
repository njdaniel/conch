//! `room_probe`: one process that is in up to seven LiveKit rooms at once, publishes one
//! microphone track in each room it is told to and listens to everybody else's (issue #3392).
//! It sends plain tones, or with `--coded` a coded signal that says who spoke and what (#3400).
//!
//! Input: options on the command line; the LiveKit address in `ROOM_PROBE_URL`; and one
//! command per line on standard input (`support/rooms.rs` has the exact form):
//!
//! - `join ROOM publish=HZ[+HZ...] NAME TOKEN`, `join ROOM coded NAME TOKEN` or
//!   `join ROOM listen NAME TOKEN`
//! - `say ROOM SPEAKER UTTERANCE SLOTS [copy=MS]`, in a room joined with `coded`: one utterance
//!   of `support/marker.rs`, SLOTS x 100 ms long, if asked for with a second copy MS later in the
//!   same track. Between utterances such a track is silent. Those asked for at once follow
//!   each other without a pause; the marker needs one of 400 ms.
//! - `again ROOM SESSION TOKEN coded` or `again ROOM SESSION TOKEN listen`: joins ROOM once more
//!   with a token that its join number SESSION was given, by the SDK as any join (issue #3402).
//!   TOKEN is `first`, the one it joined with, or `refreshed=N`, one that LiveKit sent it later,
//!   counted from 0. Whether it is still allowed to is for LiveKit to say
//! - `ask ROOM SESSION TOKEN validate` or `ask ROOM SESSION TOKEN reconnect`: asks LiveKit
//!   without the SDK whether that token would let its holder in, or to resume the connection
//!   which that join had (`support/ask.rs`). It says `asked`, with LiveKit's answer
//! - `leave ROOM`, `mute ROOM`, `unmute ROOM`
//! - `report`, for the process's statistics and what every joined room sent and received
//! - `quit`, which the end of the input also means
//!
//! ROOM is an index from 0 to 6, and the only thing a room is called in the output. NAME is
//! the room's name, which the probe needs only to keep it out of what it writes. A token
//! comes with its `join`, never as an argument and not in the environment: it lives 15 s, and
//! seven of them cannot wait there for their turn.
//!
//! The probe keeps every token that it is given, and every one that LiveKit sends it while it is
//! connected, to the end, on purpose: `again` and `ask` play somebody who does not go when told
//! to. Each join says `token_refreshed` for each of its own. They are never written: they are
//! called by the join and the number.
//!
//! Output: one JSON object per line on standard output, as `sdk_probe` writes, each with `ev`
//! and `t_ms`; the first and last lines also carry the wall clock. What happened in a room has
//! `room`, its index, and `session`, which counts the joins of that room. It never prints a
//! token or a room name: every string from the SDK goes through `Secrets::redact` first.
//!
//! A coded track is sent at 64 kbit/s, more than the SDK's default (`CODED_BITRATE` says why);
//! `published` has what was asked for as `max_bitrate`, null for the default, and `rtp` what the
//! encoder aims at as `target_bitrate`.
//!
//! With `--coded`, every received track has an analyser of its own (`support/coded.rs`), and:
//!
//! - `saying` and `said`: this client's utterance begins, and has been handed to the SDK, which
//!   sends each frame up to 20 ms later.
//! - `utterance` and `sound`: one was recognised; a track was loud. Both carry the first and the
//!   last frame on both clocks: `first_ms` and `last_ms` as in `t_ms`, `first_unix_us` and
//!   `last_unix_us` from the wall clock. A frame's moment is when this process got it.
//! - `first_packet`, and in `track_over` and `audio` the last one too: from WebRTC's statistics,
//!   read every 50 ms, which is how long WebRTC keeps an answer. `support/coded.rs` says how
//!   exact that is. The SDK gives no access to the packets themselves.
//! - `connection`: the ICE user names of the connection, which are in every STUN request, so
//!   that something on the path can tell whose packets it sees. They are no secret. Said again
//!   after the SDK has reconnected.
//! - `track_announced`: LiveKit says that somebody has a track, whether it is received or not.
//!   Its `sid` is the one in the `published` of the client that sends it.
//!
//! `--signal-cost=SECS` joins nothing: it makes that much of the coded signal and analyses it,
//! and says what each took in CPU time, so that a reader can take it off the cost of a room.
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
//! -only rooms` (or `marker`, `isolation`, `cutoff`, `return` or `race`) starts the server,
//! mints the tokens and reads these lines.

use std::borrow::Cow;
use std::collections::HashMap;
use std::io::BufRead;
use std::process::ExitCode;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use conch_voice_audio::{FRAME_LEN, SAMPLE_RATE};
use futures_util::StreamExt;
use livekit::options::{AudioEncoding, TrackPublishOptions};
use livekit::prelude::*;
use livekit::webrtc::audio_frame::AudioFrame;
use livekit::webrtc::audio_source::native::NativeAudioSource;
use livekit::webrtc::audio_source::{AudioSourceOptions, RtcAudioSource};
use livekit::webrtc::audio_stream::native::NativeAudioStream;
use livekit::webrtc::stats::RtcStats;
use serde_json::{Value, json};
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::TcpStream;
use tokio::sync::mpsc;
use tokio::task::{AbortHandle, Id, JoinSet};
use tokio::time::MissedTickBehavior;

use support::ask::{Answer, answer, host, request};
use support::coded::{CodedEar, Packets, Reading, Speech, on_both_clocks};
use support::report::{SECRETS, emit, emit_at, lock, now_ms, stats, unix_us};
use support::rooms::{
    Command, Content, Join, Kept, MAX_ROOMS, Question, Refusal, Say, Slots, Wallet, parse, tones,
};
use support::signal::{Analyser, Moment, analyser, signal};

// The paths of the modules declared here are support/*.rs, beside this file. Files directly in
// examples/ would each be an example of their own.
mod support {
    pub mod ask;
    pub mod coded;
    pub mod marker;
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
/// How long LiveKit gets for an answer to `ask`. It lets go of an attempt to join after about
/// this long itself.
const ASK_WAIT: Duration = Duration::from_secs(5);
/// No frame from a subscribed track for this long is reported as a stall.
const STALL: Duration = Duration::from_millis(200);
/// The bit rate of a coded track. Tones keep the SDK's default, which is 48 kbit/s at most
/// (`audio::MUSIC`). At that rate Opus can take the two tones of the marker for speech when they
/// begin after a pause, and then distorts them up to full scale, mostly for 0.2 to 0.6 s: a
/// whole utterance can arrive and not be recognised. libopus 1.4 by itself, set as WebRTC does
/// for speech (mono, DTX, FEC, 20 ms), did that to 35 of 960 utterances of 1 s at 48 kbit/s
/// (2 not recognised), to 81 of 960 at 24 kbit/s (7), and to none of 960 at 64 kbit/s. Through
/// LiveKit, with the speakers it hits most, it was 40 of 180 by default and none of 180 at 64.
const CODED_BITRATE: u64 = 64_000;
/// How often a track's packets are counted, with `--coded`. WebRTC gives the same answer again
/// for 50 ms, so more often says nothing new.
const PACKETS_EVERY: Duration = Duration::from_millis(50);

#[derive(Debug, thiserror::Error)]
enum ProbeError {
    #[error(
        "{0}\nusage: ROOM_PROBE_URL=ws://... room_probe [--listen-for=HZ[+HZ...] | --coded] [--dual] [--max-secs=N]\n       room_probe --signal-cost=SECS"
    )]
    Usage(String),
    #[error("cannot start the runtime: {0}")]
    Runtime(#[from] std::io::Error),
}

struct Config {
    url: String,
    /// The tones every received track is searched for.
    listen_for: Vec<u32>,
    /// Search every received track for the coded signal, not for tones, and count its packets.
    coded: bool,
    /// Ask for two peer connections in each room, not for the SDK's default.
    dual: bool,
    max_secs: u64,
    /// Only measure what the coded signal costs, on this many seconds of audio.
    signal_cost: Option<u64>,
}

fn config() -> Result<Config, ProbeError> {
    let usage = |why: &str| ProbeError::Usage(why.to_owned());
    let mut cfg = Config {
        url: std::env::var("ROOM_PROBE_URL").unwrap_or_default(),
        listen_for: Vec::new(),
        coded: false,
        dual: false,
        max_secs: 600,
        signal_cost: None,
    };
    for arg in std::env::args().skip(1) {
        let (name, value) = arg.split_once('=').unwrap_or((arg.as_str(), ""));
        match name {
            "--listen-for" => {
                cfg.listen_for =
                    tones(value).map_err(|_| usage("--listen-for needs frequencies"))?;
            }
            "--coded" => cfg.coded = true,
            "--dual" => cfg.dual = true,
            "--max-secs" => {
                cfg.max_secs = value
                    .parse()
                    .map_err(|_| usage("--max-secs needs a number"))?;
            }
            "--signal-cost" => {
                let secs = value.parse();
                cfg.signal_cost = Some(secs.map_err(|_| usage("--signal-cost needs a number"))?);
            }
            // Not the argument itself: it could be a token that somebody put there.
            _ => return Err(usage("unknown option")),
        }
    }
    if cfg.url.is_empty() && cfg.signal_cost.is_none() {
        return Err(usage("ROOM_PROBE_URL is not set"));
    }
    Ok(cfg)
}

/// Now, on both clocks.
fn moment() -> Moment {
    Moment {
        t_ms: now_ms(),
        unix_us: unix_us(),
    }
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
    Say(Say),
    Report,
}

struct Published {
    track: LocalAudioTrack,
    publication: LocalTrackPublication,
    voice: Arc<Voice>,
    /// What to say on a coded track; `None` for tones.
    say: Option<mpsc::UnboundedSender<Say>>,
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

impl Voice {
    /// Hands the source one frame, unless the gate is closed.
    async fn capture(&self, here: Here, samples: &[i16], failed: &mut bool) {
        if !self.open.load(Ordering::Relaxed) {
            return;
        }
        let frame = AudioFrame {
            data: Cow::Borrowed(samples),
            sample_rate: SAMPLE_RATE,
            num_channels: 1,
            samples_per_channel: FRAME_LEN as u32,
        };
        match self.source.capture_frame(&frame).await {
            Ok(()) => {
                self.fed.fetch_add(1, Ordering::Relaxed);
            }
            Err(err) if !*failed => {
                *failed = true;
                here.emit(
                    "capture_error",
                    json!({"error": SECRETS.redact(&format!("{err:?}"))}),
                );
            }
            Err(_) => {}
        }
    }
}

/// Speaks what it is asked to, one utterance after another. In between the source makes
/// silence by itself.
async fn speak(here: Here, voice: Arc<Voice>, mut asked: mpsc::UnboundedReceiver<Say>) {
    let mut failed = false;
    while let Some(say) = asked.recv().await {
        let Some(speech) = Speech::new(say) else {
            here.emit("refused", json!({"why": "the code has no such utterance"}));
            continue;
        };
        let mut fields = json!({
            "code": say.speaker,
            "utterance": say.utterance,
            "slots": say.slots,
            "copy_ms": say.copy_frames.map(|frames| frames * 10),
        });
        // A late tick is made up for at once, so that no frame is left out.
        let mut tick = tokio::time::interval(Duration::from_millis(10));
        let fed = voice.fed.load(Ordering::Relaxed);
        let (mut first, mut last, mut longest_wait, mut frames) = (None, None, 0.0f64, 0u64);
        for samples in speech {
            tick.tick().await;
            let now = moment();
            if first.is_none() {
                first = Some(now);
                on_both_clocks(&mut fields, "first", first);
                here.emit_at(now.t_ms, "saying", fields.clone());
            }
            if let Some(before) = last.replace(now) {
                longest_wait = longest_wait.max(now.t_ms - before.t_ms);
            }
            frames += 1;
            voice.capture(here, &samples, &mut failed).await;
        }
        on_both_clocks(&mut fields, "last", last);
        // Two that show whether the sender itself is why something is missing.
        fields["longest_wait_ms"] = json!((longest_wait * 1000.0).round() / 1000.0);
        fields["frames_not_sent"] = json!(frames - (voice.fed.load(Ordering::Relaxed) - fed));
        here.emit("said", fields);
    }
}

/// Hands the source a frame of tones every 10 ms.
async fn feed(here: Here, voice: Arc<Voice>, tones: Vec<u32>) {
    let mut signal = signal(&tones);
    let mut tick = tokio::time::interval(Duration::from_millis(10));
    tick.set_missed_tick_behavior(MissedTickBehavior::Skip);
    let mut samples = vec![0i16; FRAME_LEN];
    let mut failed = false;
    loop {
        tick.tick().await;
        // Nothing is made while the gate is closed: the tones go on where they were.
        if !voice.open.load(Ordering::Relaxed) {
            continue;
        }
        signal.fill(&mut samples);
        voice.capture(here, &samples, &mut failed).await;
    }
}

async fn publish(here: Here, room: &Room, content: Content) -> Result<Published, String> {
    let source = NativeAudioSource::new(AudioSourceOptions::default(), SAMPLE_RATE, 1, QUEUE_MS);
    let voice = Arc::new(Voice {
        source: source.clone(),
        open: AtomicBool::new(true),
        fed: AtomicU64::new(0),
    });
    let mut feeder = JoinSet::new();
    let max_bitrate = matches!(content, Content::Coded).then_some(CODED_BITRATE);
    let say = match content {
        Content::Tones(tones) => {
            feeder.spawn(feed(here, voice.clone(), tones));
            None
        }
        Content::Coded => {
            let (say, asked) = mpsc::unbounded_channel();
            feeder.spawn(speak(here, voice.clone(), asked));
            Some(say)
        }
    };
    let track = LocalAudioTrack::create_audio_track("mic", RtcAudioSource::Native(source));
    let began = now_ms();
    here.emit_at(began, "publish_call", json!({}));
    let options = TrackPublishOptions {
        source: TrackSource::Microphone,
        audio_encoding: max_bitrate.map(|max_bitrate| AudioEncoding { max_bitrate }),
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
        json!({
            "publish_ms": returned - began,
            "muted": publication.is_muted(),
            "sid": publication.sid().to_string(),
            "max_bitrate": max_bitrate,
        }),
    );
    Ok(Published {
        track,
        publication,
        voice,
        say,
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
    /// Only with `--coded`.
    packets: Option<Packets>,
}

impl Ear {
    fn totals(&self, speaker: &str) -> Value {
        json!({
            "speaker": speaker,
            "frames": self.frames,
            "stalls": self.stalls,
            "signal": self.analyser.totals(),
            "packets": self.packets.as_ref().map(Packets::fields),
        })
    }
}

impl Heard {
    /// Ends the listening, and writes what the track yielded in its whole life.
    fn finish(&self) {
        let mut ear = lock(&self.ear);
        if !ear.over {
            ear.over = true;
            for (ev, fields) in ear.analyser.finish() {
                self.found(now_ms(), ev, fields);
            }
            self.here.emit("track_over", ear.totals(&self.speaker));
        }
    }

    fn found(&self, t_ms: f64, ev: &str, mut fields: Value) {
        fields["speaker"] = json!(self.speaker);
        fields["sid"] = json!(self.track.sid().to_string());
        self.here.emit_at(t_ms, ev, fields);
    }
}

/// Counts the packets of one remote track for as long as it is listened to.
async fn count_packets(heard: Arc<Heard>) {
    let mut tick = tokio::time::interval(PACKETS_EVERY);
    tick.set_missed_tick_behavior(MissedTickBehavior::Delay);
    loop {
        tick.tick().await;
        // A track that gives no statistics has no packets to tell of: they stay null.
        let Ok(stats) = heard.track.get_stats().await else {
            continue;
        };
        let at = moment();
        let mut ear = lock(&heard.ear);
        if ear.over {
            return;
        }
        for stat in stats {
            let RtcStats::InboundRtp(rtp) = stat else {
                continue;
            };
            let reading = Reading {
                ssrc: rtp.stream.ssrc,
                packets: rtp.received.packets_received,
                last_unix_ms: rtp.inbound.last_packet_received_timestamp,
            };
            if let Some(packets) = &mut ear.packets
                && packets.read(at, reading)
            {
                heard.found(at.t_ms, "first_packet", packets.fields());
            }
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
        let at = moment();
        let t = at.t_ms;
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
        for (ev, fields) in ear.analyser.push(at, &frame.data) {
            heard.found(t, ev, fields);
        }
        last_frame = t;
    }
}

/// One room while it is joined: everybody who is heard there.
struct Listening {
    here: Here,
    cfg: Arc<Config>,
    wallet: Arc<Mutex<Wallet>>,
    /// Each track with its tasks. They have to be ended with the track: in a single peer
    /// connection the speaker's next track comes over the same receiver, and the old stream
    /// would yield its audio a second time.
    heard: Vec<(Arc<Heard>, Vec<AbortHandle>)>,
    /// The tasks; they end with this.
    tasks: JoinSet<()>,
}

impl Listening {
    /// Stops listening to the tracks that are not to be kept.
    fn keep(&mut self, kept: impl Fn(&Heard) -> bool) {
        self.heard.retain(|(heard, tasks)| {
            let keep = kept(heard);
            if !keep {
                tasks.iter().for_each(AbortHandle::abort);
                heard.finish();
            }
            keep
        });
    }

    fn announced(&self, who: &RemoteParticipant, track: &RemoteTrackPublication) {
        self.here.emit(
            "track_announced",
            json!({"who": who.identity().to_string(), "sid": track.sid().to_string()}),
        );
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
                let number = lock(&self.wallet).refreshed(here.room, here.session, &token);
                here.emit("token_refreshed", json!({"number": number}));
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
            // Who was there before this client came, and who came later.
            RoomEvent::Connected {
                participants_with_tracks,
            } => {
                for (participant, tracks) in &participants_with_tracks {
                    for track in tracks {
                        self.announced(participant, track);
                    }
                }
            }
            RoomEvent::TrackPublished {
                publication,
                participant,
            } => self.announced(&participant, &publication),
            RoomEvent::TrackSubscribed {
                track, participant, ..
            } => {
                let speaker = participant.identity().to_string();
                let sid = track.sid().to_string();
                here.emit("track_subscribed", json!({"who": speaker, "sid": sid}));
                if let RemoteTrack::Audio(track) = track {
                    let coded = self.cfg.coded;
                    let analyser: Box<dyn Analyser> = if coded {
                        Box::new(CodedEar::default())
                    } else {
                        analyser(&self.cfg.listen_for)
                    };
                    let heard = Arc::new(Heard {
                        here,
                        speaker,
                        track,
                        ear: Mutex::new(Ear {
                            over: false,
                            frames: 0,
                            stalls: 0,
                            analyser,
                            packets: coded.then(Packets::default),
                        }),
                    });
                    let mut tasks = vec![self.tasks.spawn(hear(heard.clone()))];
                    if coded {
                        tasks.push(self.tasks.spawn(count_packets(heard.clone())));
                    }
                    self.heard.push((heard, tasks));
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
                            line["ssrc"] = json!(rtp.stream.ssrc);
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
                let (mut packets, mut bytes, mut target) = (0, 0, 0.0f64);
                for stat in stats.publisher_stats.iter().chain(&stats.subscriber_stats) {
                    if let RtcStats::OutboundRtp(out) = stat {
                        packets += out.sent.packets_sent;
                        bytes += out.sent.bytes_sent;
                        // One track, so one outgoing stream.
                        target = target.max(out.outbound.target_bitrate);
                    }
                }
                all["sent"] = json!({"packets": packets, "bytes": bytes, "target_bitrate": target});
                all["publisher_records"] = json!(stats.publisher_stats.len());
                all["subscriber_records"] = json!(stats.subscriber_stats.len());
            }
            Err(err) => all["error"] = json!(SECRETS.redact(&err.to_string())),
        }
        all
    }
}

/// Says by what names the room's connection can be recognised on the network.
async fn name_connection(here: Here, room: &Room) {
    let mut names = Vec::new();
    if let Ok(Ok(stats)) = tokio::time::timeout(STATS_WAIT, room.get_stats()).await {
        for stat in stats.publisher_stats.iter().chain(&stats.subscriber_stats) {
            if let RtcStats::Transport(transport) = stat {
                names.push(transport.transport.ice_local_username_fragment.clone());
            }
        }
    }
    here.emit("connection", json!({"ice_names": names}));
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
    wallet: Arc<Mutex<Wallet>>,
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
    let participant = room.local_participant().sid().to_string();
    lock(&wallet).connected(here.room, here.session, participant);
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
        cfg: cfg.clone(),
        wallet,
        heard: Vec::new(),
        tasks: JoinSet::new(),
    };
    let mut published: Option<Published> = None;
    let ended = {
        // Beside the events and not before them, so that somebody already talking is heard
        // while this client's own track is still on its way.
        let publishing = async {
            if cfg.coded {
                name_connection(here, &room).await;
            }
            match join.publish {
                Some(content) => publish(here, &room, content).await.map(Some),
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
                        let resumed = matches!(event, RoomEvent::Reconnected);
                        if let Some(reason) = listening.on_event(event) {
                            break format!("lost: {reason}");
                        }
                        // It may have other names now.
                        if resumed && cfg.coded {
                            name_connection(here, &room).await;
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
                    Some(Order::Say(say)) => {
                        let asked = published.as_ref().and_then(|p| p.say.as_ref());
                        if asked.is_none_or(|asked| asked.send(say).is_err()) {
                            here.emit("refused", json!({"why": "no coded track is published in the room"}));
                        }
                    }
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

/// Asks LiveKit something about a kept token, and says what it answered. A connection that was
/// resumed this way is let go at once.
async fn ask(cfg: Arc<Config>, wallet: Arc<Mutex<Wallet>>, kept: Kept, question: Question) {
    let here = Here {
        room: kept.room,
        session: kept.session,
    };
    let began = now_ms();
    let mut fields = json!({
        "token": kept.which.to_string(),
        "question": match question {
            Question::Validate => "validate",
            Question::Reconnect => "reconnect",
        },
        "began_unix_us": unix_us(),
    });
    let done = async {
        let (token, participant) = lock(&wallet).token(kept).map_err(|why| why.to_string())?;
        let host = host(&cfg.url).ok_or("LiveKit's address is not a plain ws:// one")?;
        let request = request(host, &token, question, participant.as_deref())
            .ok_or("there is no participant to reconnect as")?;
        exchange(host, &request)
            .await
            .map_err(|err| format!("no answer: {err}"))
    };
    let done = tokio::time::timeout(ASK_WAIT, done).await;
    match done.unwrap_or_else(|_| Err("no answer in time".to_owned())) {
        Ok(Answer { status, says }) => {
            fields["status"] = json!(status);
            fields["says"] = json!(SECRETS.redact(&says));
        }
        Err(why) => fields["error"] = json!(SECRETS.redact(&why)),
    }
    fields["took_ms"] = json!(((now_ms() - began) * 1000.0).round() / 1000.0);
    here.emit("asked", fields);
}

/// Sends one request and reads until the answer is whole.
async fn exchange(host: &str, request: &str) -> std::io::Result<Answer> {
    let mut stream = TcpStream::connect(host).await?;
    stream.write_all(request.as_bytes()).await?;
    let mut read = Vec::new();
    loop {
        let over = stream.read_buf(&mut read).await? == 0;
        match answer(&read, over) {
            Some((answer, false)) => return Ok(answer),
            None if over => return Err(std::io::ErrorKind::UnexpectedEof.into()),
            _ => {}
        }
    }
}

// ----------------------------------------------------------------- process

/// Every room of this process, and the tasks that hold them.
struct Rooms {
    cfg: Arc<Config>,
    slots: Slots,
    wallet: Arc<Mutex<Wallet>>,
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
            Command::Again { kept, publish } => (kept.room, "again", self.again(kept, publish)),
            Command::Ask { kept, question } => {
                // Its end is of no interest: what LiveKit answered is said by the task.
                tokio::spawn(ask(self.cfg.clone(), self.wallet.clone(), kept, question));
                return;
            }
            Command::Leave { room } => {
                let left = self.slots.leave(room);
                if left.is_ok() {
                    self.order(room, Order::Leave);
                }
                (room, "leave", left)
            }
            Command::Mute { room } => (room, "mute", self.mute(room, true)),
            Command::Unmute { room } => (room, "unmute", self.mute(room, false)),
            Command::Say { room, say } => {
                let done = self.slots.check_joined(room);
                if done.is_ok() {
                    self.order(room, Order::Say(say));
                }
                (room, "say", done)
            }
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

    fn again(&mut self, kept: Kept, publish: Option<Content>) -> Result<(), Refusal> {
        let join = lock(&self.wallet).again(kept, publish)?;
        self.join(kept.room, join)
    }

    fn join(&mut self, room: usize, join: Join) -> Result<(), Refusal> {
        // Before anything else: even a join that is refused must not show them.
        SECRETS.add("room_name", join.name.expose());
        add_token("join_token", join.token.expose());
        let session = self.slots.join(room)?;
        lock(&self.wallet).joined(room, session, &join);
        let here = Here { room, session };
        let (orders, inbox) = mpsc::unbounded_channel();
        self.orders[room] = Some(orders);
        let task = self.tasks.spawn(hold(
            here,
            self.cfg.clone(),
            self.wallet.clone(),
            join,
            inbox,
            self.joined.clone(),
        ));
        self.by_task.insert(task.id(), here);
        Ok(())
    }

    fn mute(&mut self, room: usize, mute: bool) -> Result<(), Refusal> {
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
        wallet: Arc::default(),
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

/// Makes and analyses that much of the coded signal as fast as it can, in this thread, and
/// says what each took. The audio is that of a busy track: 2 s of speech, half a second not.
fn signal_cost(secs: u64) {
    let second = 100;
    let utterance = |number: u64| {
        let say = Say {
            speaker: 7,
            utterance: number as usize % 1024,
            slots: 20,
            copy_frames: None,
        };
        let pause = std::iter::repeat_n([0i16; FRAME_LEN], second / 2);
        Speech::new(say).into_iter().flatten().chain(pause)
    };
    let cpu = || {
        let stats = stats();
        stats["utime_ticks"].as_u64().unwrap_or(0) + stats["stime_ticks"].as_u64().unwrap_or(0)
    };
    // A minute of it at a time, not the whole in memory.
    let (mut make, mut hear, mut hear_silence, mut found) = (0, 0, 0, 0);
    let (mut ear, mut idle_ear) = (CodedEar::default(), CodedEar::default());
    let minutes = secs.div_ceil(60);
    for minute in 0..minutes {
        let began = cpu();
        let audio: Vec<_> = (0..24).flat_map(|n| utterance(minute * 24 + n)).collect();
        let made = cpu();
        for frame in &audio {
            found += ear.push(moment(), frame).len();
        }
        let heard = cpu();
        for _ in &audio {
            found += idle_ear.push(moment(), &[0; FRAME_LEN]).len();
        }
        make += made - began;
        hear += heard - made;
        hear_silence += cpu() - heard;
    }
    emit(
        "signal_cost",
        json!({
            "audio_s": minutes * 60,
            "make_ticks": make,
            "hear_ticks": hear,
            "hear_silence_ticks": hear_silence,
            // Two for each utterance but those still open, or the ear did not do its work.
            "findings": found,
        }),
    );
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
    if let Some(secs) = cfg.signal_cost {
        signal_cost(secs);
        emit("exit", json!({"unix_us": unix_us()}));
        return ExitCode::SUCCESS;
    }
    runtime.block_on(run(cfg));
    emit("stats", stats());
    emit("exit", json!({"unix_us": unix_us()}));
    // Not a return: the runtime's shutdown would wait for the SDK's own threads.
    std::process::exit(0);
}
