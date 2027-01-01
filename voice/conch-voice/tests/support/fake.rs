//! A fake of LiveKit's SDK, in the place of `conch_voice::livekit`: it records everything
//! the client does to it, in order, and lets a test say what happens to the room.
//!
//! It keeps the two quirks of the real SDK that the client's order of calls is built
//! around (`docs/design/conch-voice.md` §13 row 12): publishing leaves the track enabled
//! whatever its mute state, and muting a track that is muted already does nothing, so a
//! republished track stays enabled until it is disabled.

use std::collections::{BTreeMap, VecDeque};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Condvar, Mutex};
use std::time::Duration;

use conch_voice::livekit::Subscription;
use conch_voice::quality::TrackStats;
use conch_voice::sdk::{
    DisconnectReason, Joined, LeaveFeed, MicFeed, MicTrack, RoomHandle, SdkError, SdkEvent,
    ShareAudioFeed, ShareAudioTrack, Transport,
};
use conch_voice::secrets::Scrubber;
use conch_voice::transmit::TrackLock;
use conch_voice_api::Secret;
use conch_voice_audio::{FRAME_LEN, Frame, GatedFrame, StereoFrame};
use tokio::runtime::RuntimeFlavor;
use tokio::sync::{Notify, mpsc};
use tokio::time::Instant;

/// One thing the client did to the SDK.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Call {
    Connect,
    Publish,
    Mute,
    Unmute,
    Disable,
    /// The microphone's track unpublished by the client.
    Unpublish,
    /// One frame handed to the track's audio source.
    Frame,
    Close,
    /// The share-audio track published (#1586): a second track, never the microphone's.
    SharePublish,
    /// The share-audio track muted, as LiveKit is told.
    ShareMute,
    /// The share-audio track unmuted.
    ShareUnmute,
    /// The share-audio track unpublished by the client.
    ShareUnpublish,
    /// The share-audio track disabled, LiveKit not told.
    ShareDisable,
}

/// How many of the share's left-channel samples the fake keeps: two seconds.
pub const SHARE_SAMPLES_KEPT: usize = 96_000;

/// The share-audio track's side of the fake (#1586).
#[derive(Default)]
struct ShareSide {
    /// What the next publishes fail with; when empty they succeed.
    failures: VecDeque<String>,
    /// While set, the next publish waits here after it has published.
    hold: Option<Arc<Notify>>,
    /// While set, the next frame blocks its thread before the SDK takes it.
    send_hold: Option<Arc<SdkCallHold>>,
    /// Which track is published now, if one is: its number (see `ids`).
    live: Option<u64>,
    /// Each track's id now, by its number. A republish gives the same track a new id, as
    /// the server re-issues it.
    ids: BTreeMap<u64, String>,
    /// Republishes made so far, for their ids.
    republishes: u64,
    /// The share's grant taken back: the participant may no longer publish its sound.
    revoked: bool,
    /// Tracks published, ever.
    published: u64,
    /// LiveKit's muted flag of the track, as the SDK keeps it: a republish of the same track
    /// leaves it as it was.
    muted: bool,
    /// Whether the track sends what it is handed: the SDK enables it on every publish, a
    /// republish included, whatever `muted` says, and `mute` only disables a track that was
    /// not muted already (livekit 0.9.4 `set_muted` returns early).
    enabled: bool,
    /// Frames handed over while the track was muted and still enabled: sent to the room
    /// while the state says muted.
    leaked: u64,
    frames: u64,
    loud_frames: u64,
    frames_while_muted: u64,
    /// Frames the source still holds and the number of times Leave discarded them.
    buffered: u64,
    flushes: u64,
    /// How long a share mute blocks its calling thread.
    mute_takes: Duration,
    /// The newest left-channel samples handed over, oldest first.
    samples: VecDeque<f32>,
}

/// The microphone's publication as the two sides know it (#3391). The mute state and the
/// frames are `Inner`'s: there is one microphone track at a time.
#[derive(Default)]
struct MicSide {
    /// Tracks published, ever: the number of the newest.
    published: u64,
    /// The track among the client's publications, if one is.
    held: Option<u64>,
    /// The track the server has: none once it took the permission away, which it says only
    /// by the permission.
    served: Option<u64>,
    /// Whether the server refuses to have the microphone published.
    refused: bool,
}

/// What a log record of the SDK's would be: written through the `log` facade while the
/// fake connects, as the real SDK writes while it does.
#[derive(Debug, Clone)]
pub struct Record {
    pub level: log::Level,
    pub target: &'static str,
    /// `{token}` is replaced by the join token of the attempt, and `{room}` by the name of
    /// the room that token is for (see [`room_of`]).
    pub text: String,
}

/// The room a join token of the stub `conchd` is for. The real SDK learns the room's name
/// when it joins; the fake is told only the token, and the stub numbers the two alike
/// (`FAKE-join-token-…-2` is for `FAKE-room-name-…-2`).
pub fn room_of(token: &str) -> String {
    token.replace(super::stub::FAKE_JOIN, super::stub::FAKE_ROOM)
}

#[derive(Default)]
struct Inner {
    calls: Vec<Call>,
    /// When the track was last muted: the moment the client acted, whatever the test was
    /// doing when it noticed.
    last_mute_at: Option<Instant>,
    /// The address and join token of every connection attempt.
    connects: Vec<(String, String)>,
    /// The subscription rule every connection attempt was given.
    subscriptions: Vec<Subscription>,
    /// The events of the room that is joined now.
    events: Option<mpsc::UnboundedSender<SdkEvent>>,
    /// Whether the SDK's reconnect owns the engine, whether or not its event was read.
    reconnecting: bool,
    /// What the next connection attempts fail with; when empty they succeed.
    connect_failures: VecDeque<String>,
    /// How many of the next connection attempts never answer.
    connects_hang: u32,
    /// While set, the next connection attempt blocks the thread it is polled on.
    connect_hold: Option<Arc<SdkCallHold>>,
    /// What the next publishes fail with; when empty they succeed.
    publish_failures: VecDeque<String>,
    /// While set, `publish_microphone` waits here after it has published.
    publish_hold: Option<Arc<Notify>>,
    /// Audio sources handed out and not yet dropped.
    feeds: u64,
    /// While set, handing over a frame never returns.
    sends_hang: bool,
    /// While set, the next frame handed over waits here before the SDK takes it.
    send_hold: Option<Arc<SdkCallHold>>,
    admitted_send_hold: Option<Arc<SdkCallHold>>,
    /// What the media engine counts, for every read from now on.
    stats: Vec<TrackStats>,
    /// How many times it was asked.
    stats_read: usize,
    /// While set, the next read of it waits here.
    stats_hold: Option<Arc<Notify>>,
    close_takes: Duration,
    /// While set, `close` waits here, after it has begun, until the test lets it finish.
    close_hold: Option<Arc<Notify>>,
    /// Closes that ran to their end (after `close_takes`, or the hold): the client waited
    /// for them.
    closed: usize,
    /// How long a mute holds the thread it is called on before it takes effect.
    mute_takes: Duration,
    mute_hold: Option<Arc<SdkCallHold>>,
    next_disable: Option<Arc<Notify>>,
    /// Mutes entered, including one still waiting in `mute_takes`.
    mutes_started: u64,
    records: Vec<Record>,
    muted: bool,
    enabled: bool,
    frames: u64,
    /// Frames with a sample that is not zero.
    loud_frames: u64,
    /// Frames handed over while the track was muted or disabled.
    frames_while_muted: u64,
    /// Frames the microphone source still holds and the number of times Leave discarded them.
    mic_buffered: u64,
    mic_flushes: u64,
    next_mic_flush: Option<Arc<Notify>>,
    /// The first sample of each frame handed over, in order: a scripted microphone
    /// can tell which microphone a frame came from.
    first_samples: Vec<f32>,
    /// The middle sample of each frame handed over, in order.
    middle_samples: Vec<f32>,
    tracks: u64,
    mic: MicSide,
    share: ShareSide,
}

/// The longest a held join blocks its thread if the test cannot let it go. Longer than a
/// test's waits for what the client does meanwhile, so that those speak first.
const CONNECT_HELD_AT_MOST: Duration = Duration::from_secs(60);

/// The fake. Cloning it gives another handle on the same one.
#[derive(Clone)]
pub struct FakeSdk {
    inner: Arc<Mutex<Inner>>,
    scrubber: Arc<Scrubber>,
}

impl FakeSdk {
    /// A fake whose errors are scrubbed with `scrubber`, as the real layer's are.
    pub fn new(scrubber: Arc<Scrubber>) -> Self {
        Self {
            inner: Arc::default(),
            scrubber,
        }
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, Inner> {
        self.inner.lock().unwrap()
    }

    // ------------------------------------------------------------ what a test arranges

    /// The media engine counts this from now on.
    pub fn count_as(&self, stats: Vec<TrackStats>) {
        self.lock().stats = stats;
    }

    /// Makes the next read of the engine's counters wait until the returned handle is
    /// notified.
    pub fn hold_next_stats(&self) -> Arc<Notify> {
        let hold = Arc::new(Notify::new());
        self.lock().stats_hold = Some(Arc::clone(&hold));
        hold
    }

    /// How many times the engine's counters were asked for.
    pub fn stats_read(&self) -> usize {
        self.lock().stats_read
    }

    /// The next connection attempt fails with this text, in which `{token}` stands for the
    /// join token it was given and `{room}` for that token's room: an SDK error on a path
    /// nobody measured.
    pub fn fail_next_connect(&self, text: &str) {
        self.lock().connect_failures.push_back(text.to_owned());
    }

    /// The next connection attempt never answers: an SDK that has hung in its join.
    pub fn hang_next_connect(&self) {
        self.lock().connects_hang += 1;
    }

    /// The next connection attempt blocks the thread it is polled on until the returned hold
    /// is released, and then fails: native code in the SDK's join that writes to a standard
    /// output nobody reads. It does not yield to the runtime; whatever else that thread was
    /// to do waits.
    ///
    /// A test asks the hold whether it [lasts](HeldSdkCall::lasts) once the client has done
    /// what it was to do meanwhile. That tells a client that waited for the thread from a slow
    /// computer, which a time limit cannot (#3733).
    pub fn hold_next_connect(&self) -> HeldSdkCall {
        let hold = Arc::new(SdkCallHold::default());
        self.lock().connect_hold = Some(Arc::clone(&hold));
        HeldSdkCall(hold)
    }

    /// The next publish fails with this text, after the room was joined.
    pub fn fail_next_publish(&self, text: &str) {
        self.lock().publish_failures.push_back(text.to_owned());
    }

    /// Audio sources the client still holds: handed out by a publish and not dropped.
    pub fn feeds_held(&self) -> u64 {
        self.lock().feeds
    }

    /// Makes `publish_microphone` stop after it has published and before it returns, until
    /// the returned handle is notified: the moment between the publish and the mute.
    pub fn hold_publish(&self) -> Arc<Notify> {
        let hold = Arc::new(Notify::new());
        self.lock().publish_hold = Some(Arc::clone(&hold));
        hold
    }

    /// From now on handing a frame to the track never returns: an SDK that has hung.
    pub fn hang_sends(&self) {
        self.lock().sends_hang = true;
    }

    /// Makes the next frame handed to the track stop, after the gate and before the SDK
    /// takes it, until the returned hold is released. It holds the thread it is on, as a
    /// thread the system has taken away under load would: the task making the call waits,
    /// and cannot be cancelled while it does, and what runs elsewhere does not. The other
    /// tasks queued on that thread are handed to another (see `SdkCallHold::wait`), as the
    /// system would run them once the thread is back: a hold the test releases only after
    /// they have run would otherwise never end. Dropping the hold releases it, so that a
    /// test that fails while a frame is held does not leave a thread of its runtime parked.
    pub fn hold_next_send(&self) -> HeldSdkCall {
        let hold = Arc::new(SdkCallHold::default());
        self.lock().send_hold = Some(Arc::clone(&hold));
        HeldSdkCall(hold)
    }

    /// Holds the next microphone frame inside the first SDK poll, after admission.
    pub fn hold_next_admitted_send(&self) -> HeldSdkCall {
        let hold = Arc::new(SdkCallHold::default());
        self.lock().admitted_send_hold = Some(Arc::clone(&hold));
        HeldSdkCall(hold)
    }

    /// Holds the next share-audio frame before the SDK takes it.
    pub fn hold_next_share_send(&self) -> HeldSdkCall {
        let hold = Arc::new(SdkCallHold::default());
        self.lock().share.send_hold = Some(Arc::clone(&hold));
        HeldSdkCall(hold)
    }

    /// Whether the held share-audio frame reached the SDK boundary.
    pub fn share_send_waiting(&self) -> bool {
        self.lock()
            .share
            .send_hold
            .as_ref()
            .is_some_and(|hold| hold.waiting())
    }

    /// Leaving a room takes this long.
    pub fn close_takes(&self, time: Duration) {
        self.lock().close_takes = time;
    }

    /// Makes the next `close` stop after it has begun (`Call::Close` is recorded) until the
    /// returned handle is notified: a room still being left, for as long as the test says.
    pub fn hold_close(&self) -> Arc<Notify> {
        let hold = Arc::new(Notify::new());
        self.lock().close_hold = Some(Arc::clone(&hold));
        hold
    }

    /// How many closes ran to their end: a close dropped half way is not counted.
    pub fn closed(&self) -> usize {
        self.lock().closed
    }

    /// From now on a mute holds the thread it is called on for this long before it takes
    /// effect, as a slow call into the SDK would: whatever the client does after it waits,
    /// and whatever runs elsewhere does not.
    pub fn mute_takes(&self, time: Duration) {
        self.lock().mute_takes = time;
    }

    /// Holds the next microphone mute until the test releases it.
    pub fn hold_next_mute(&self) -> HeldSdkCall {
        let hold = Arc::new(SdkCallHold::default());
        self.lock().mute_hold = Some(Arc::clone(&hold));
        HeldSdkCall(hold)
    }

    pub fn watch_next_disable(&self) -> Arc<Notify> {
        let done = Arc::new(Notify::new());
        self.lock().next_disable = Some(Arc::clone(&done));
        done
    }

    /// From now on a share mute holds its calling thread for this long.
    pub fn share_mute_takes(&self, time: Duration) {
        self.lock().share.mute_takes = time;
    }

    /// The fake writes these through the `log` facade at every connection attempt.
    pub fn log_on_connect(&self, records: Vec<Record>) {
        self.lock().records = records;
    }

    /// Reports an event of the joined room. False if no room is joined.
    pub fn emit(&self, event: SdkEvent) -> bool {
        let mut inner = self.lock();
        match &event {
            SdkEvent::Reconnecting => inner.reconnecting = true,
            SdkEvent::Reconnected | SdkEvent::Disconnected(_) => inner.reconnecting = false,
            _ => {}
        }
        match inner.events.as_ref() {
            Some(events) => events.send(event).is_ok(),
            None => false,
        }
    }

    /// Starts an SDK restart whose event the session has not seen: the live room state already
    /// says reconnecting, and a close now would return before its Leave was sent.
    pub fn restart_without_event(&self) {
        self.lock().reconnecting = true;
    }

    /// The SDK's own full reconnect: it publishes the track again, which enables it
    /// whatever its mute state, and says so.
    pub fn republish(&self) {
        self.lock().enabled = true;
        assert!(self.emit(SdkEvent::Republished), "no room is joined");
    }

    /// The SDK's own full reconnect, whole, in the order it is told in: LiveKit takes the
    /// connection made anew, and the track is published again and enabled.
    pub fn reconnect_in_full(&self) {
        assert!(self.emit(SdkEvent::Reconnecting), "no room is joined");
        assert!(self.emit(SdkEvent::Restarted), "no room is joined");
        self.republish();
        assert!(self.emit(SdkEvent::Reconnected), "no room is joined");
    }

    /// The server changes what this participant may publish, and closes the microphone's
    /// track if that is no longer allowed, as the real one does: the client keeps its
    /// publication and is told the permission only (#3391). One event for each call.
    pub fn permit(&self, microphone: bool, share_audio: bool) {
        {
            let mut inner = self.lock();
            inner.mic.refused = !microphone;
            inner.share.revoked = !share_audio;
            if !microphone {
                inner.mic.served = None;
            }
        }
        assert!(
            self.emit(SdkEvent::PermissionChanged {
                microphone,
                share_audio,
            }),
            "no room is joined"
        );
    }

    /// The SDK's own full reconnect fails to publish the microphone's track again: it is no
    /// longer among the participant's publications, and nothing is reported.
    pub fn lose_microphone_in_republish(&self) {
        let mut inner = self.lock();
        inner.mic.held = None;
        inner.mic.served = None;
    }

    /// Whether the client has a microphone track that the server has too.
    pub fn mic_is_live(&self) -> bool {
        let inner = self.lock();
        inner.mic.held.is_some() && inner.mic.held == inner.mic.served
    }

    /// Whether the client has a microphone track, alive at the server or not.
    pub fn mic_held(&self) -> bool {
        self.lock().mic.held.is_some()
    }

    /// The room is over, for this reason.
    pub fn disconnect(&self, reason: DisconnectReason) {
        assert!(
            self.emit(SdkEvent::Disconnected(reason)),
            "no room is joined"
        );
    }

    /// A remote speaker's track is subscribed to. Frames sent on what is returned arrive
    /// as that speaker's audio.
    pub fn speaker(&self, identity: &str) -> (String, mpsc::Sender<Frame>) {
        self.audio_of(identity, true)
    }

    /// A remote participant's track is subscribed to: their microphone, or with `voice`
    /// false the sound of their screen share.
    pub fn audio_of(&self, identity: &str, voice: bool) -> (String, mpsc::Sender<Frame>) {
        let track = {
            let mut inner = self.lock();
            inner.tracks += 1;
            format!("TR_fake{}", inner.tracks)
        };
        let (frames, received) = mpsc::channel(64);
        let subscribed = SdkEvent::TrackSubscribed {
            speaker: identity.to_owned(),
            voice,
            track: track.clone(),
            frames: received,
        };
        assert!(self.emit(subscribed), "no room is joined");
        (track, frames)
    }

    // ------------------------------------------------------------- what a test observes

    /// Everything the client did, in order.
    pub fn calls(&self) -> Vec<Call> {
        self.lock().calls.clone()
    }

    /// Everything the client did other than hand over frames, in order.
    pub fn control_calls(&self) -> Vec<Call> {
        let mut calls = self.calls();
        calls.retain(|call| *call != Call::Frame);
        calls
    }

    /// How many times the client did this.
    pub fn count(&self, call: Call) -> usize {
        self.lock().calls.iter().filter(|c| **c == call).count()
    }

    /// Frames handed to the track's audio source so far.
    pub fn frames(&self) -> u64 {
        self.lock().frames
    }

    /// Frames still buffered in the microphone source.
    pub fn mic_buffered(&self) -> u64 {
        self.lock().mic_buffered
    }

    /// Times Leave flushed the microphone source.
    pub fn mic_flushes(&self) -> u64 {
        self.lock().mic_flushes
    }

    pub fn watch_next_mic_flush(&self) -> Arc<Notify> {
        let done = Arc::new(Notify::new());
        self.lock().next_mic_flush = Some(Arc::clone(&done));
        done
    }

    /// Of those, the ones that were not silence.
    pub fn loud_frames(&self) -> u64 {
        self.lock().loud_frames
    }

    /// Of those, the ones handed over while the track was muted or disabled.
    pub fn frames_while_muted(&self) -> u64 {
        self.lock().frames_while_muted
    }

    /// The first sample of every frame handed over, in order.
    pub fn first_samples(&self) -> Vec<f32> {
        self.lock().first_samples.clone()
    }

    /// The middle sample of every frame handed over, in order.
    pub fn middle_samples(&self) -> Vec<f32> {
        self.lock().middle_samples.clone()
    }

    /// The join token of every connection attempt, in order.
    pub fn tokens(&self) -> Vec<String> {
        self.lock()
            .connects
            .iter()
            .map(|(_, token)| token.clone())
            .collect()
    }

    /// The address of every connection attempt, in order.
    pub fn addresses(&self) -> Vec<String> {
        self.lock()
            .connects
            .iter()
            .map(|(url, _)| url.clone())
            .collect()
    }

    /// The subscription rule every connection attempt was given, in order.
    pub fn subscriptions(&self) -> Vec<Subscription> {
        self.lock().subscriptions.clone()
    }

    /// When the track was last muted, by tokio's clock, which a test can pause.
    pub fn last_mute_at(&self) -> Option<Instant> {
        self.lock().last_mute_at
    }

    /// Mutes entered, including one still holding its thread.
    pub fn mutes_started(&self) -> u64 {
        self.lock().mutes_started
    }

    /// Whether the track is muted, as LiveKit was told.
    pub fn is_muted(&self) -> bool {
        self.lock().muted
    }

    /// Whether the track would send what it is handed.
    pub fn is_enabled(&self) -> bool {
        self.lock().enabled
    }

    // ------------------------------------------------- the share-audio track (#1586)

    /// The next share-audio publish fails with this text: no share grant yet.
    pub fn fail_next_share_publish(&self, text: &str) {
        self.lock().share.failures.push_back(text.to_owned());
    }

    /// Makes the next share-audio publish stop after it has published and before it
    /// returns, until the returned handle is notified.
    pub fn hold_share_publish(&self) -> Arc<Notify> {
        let hold = Arc::new(Notify::new());
        self.lock().share.hold = Some(Arc::clone(&hold));
        hold
    }

    /// The id of the share-audio track published now, if one is.
    pub fn share_track(&self) -> Option<String> {
        let inner = self.lock();
        inner
            .share
            .live
            .and_then(|n| inner.share.ids.get(&n).cloned())
    }

    /// Share-audio tracks published, ever.
    pub fn share_published(&self) -> u64 {
        self.lock().share.published
    }

    /// Whether the share-audio track is muted, as LiveKit was told.
    pub fn share_muted(&self) -> bool {
        self.lock().share.muted
    }

    /// Whether the share-audio track sends what it is handed.
    pub fn share_enabled(&self) -> bool {
        self.lock().share.enabled
    }

    /// Frames handed to the share-audio track while it was muted and still enabled: what a
    /// muted share would have sent to the room.
    pub fn share_leaked_frames(&self) -> u64 {
        self.lock().share.leaked
    }

    /// Stereo frames handed to the share-audio track's source so far.
    pub fn share_frames(&self) -> u64 {
        self.lock().share.frames
    }

    /// Stereo frames still buffered in the share-audio source.
    pub fn share_buffered(&self) -> u64 {
        self.lock().share.buffered
    }

    /// Times Leave flushed the share-audio source.
    pub fn share_flushes(&self) -> u64 {
        self.lock().share.flushes
    }

    /// Of those, the ones that were not silence.
    pub fn share_loud_frames(&self) -> u64 {
        self.lock().share.loud_frames
    }

    /// Of those, the ones handed over while the share-audio track was muted.
    pub fn share_frames_while_muted(&self) -> u64 {
        self.lock().share.frames_while_muted
    }

    /// The newest left-channel samples of the share's mix, oldest first, at most
    /// [`SHARE_SAMPLES_KEPT`].
    pub fn share_samples(&self) -> Vec<f32> {
        self.lock().share.samples.iter().copied().collect()
    }

    /// Forgets the share's samples kept so far.
    pub fn clear_share_samples(&self) {
        self.lock().share.samples.clear();
    }

    /// The server takes the share's grant back, as the real one does: the participant's
    /// permission no longer allows the share's sound, and that is all the SDK reports (livekit
    /// 0.9.4 says nothing of a local track the server closed). The client's publication stays
    /// until the client unpublishes it. `false` when no room is joined.
    pub fn revoke_share_grant(&self) -> bool {
        self.lock().share.revoked = true;
        self.emit(share_permission(false))
    }

    /// The share's grant taken back and given again at once: two permission changes, the
    /// first saying no and the second yes, read by the helper after both happened (so the
    /// permission it holds then allows the share again). `false` when no room is joined.
    pub fn revoke_and_regrant_share(&self) -> bool {
        self.lock().share.revoked = false;
        self.emit(share_permission(false)) && self.emit(share_permission(true))
    }

    /// The SDK's own full reconnect republishes the share-audio track too, as the real one
    /// does: it unpublishes it (which it reports to nobody here: the real SDK's
    /// `LocalTrackUnpublished` is not passed on) and publishes the same track again under a
    /// new id. The track keeps its muted flag and is enabled all the same (`publish_track`
    /// ends in `track.enable()`), then the SDK says so as the share's.
    pub fn republish_share(&self) {
        {
            let mut inner = self.lock();
            if let Some(n) = inner.share.live {
                inner.share.republishes += 1;
                let id = format!("TR_share{n}r{}", inner.share.republishes);
                inner.share.ids.insert(n, id);
            }
            inner.share.enabled = true;
        }
        assert!(self.emit(SdkEvent::ShareRepublished), "no room is joined");
    }

    /// A full reconnect whose republish of the share's track failed: the track is no longer
    /// among the participant's publications, and nothing is reported.
    pub fn lose_share_in_republish(&self) {
        self.lock().share.live = None;
    }
}

/// A change of the share's permission alone.
fn share_permission(share_audio: bool) -> SdkEvent {
    SdkEvent::PermissionChanged {
        microphone: true,
        share_audio,
    }
}

impl Transport for FakeSdk {
    type Room = FakeRoom;

    async fn connect(
        &self,
        url: &str,
        token: &Secret,
        subscription: &Subscription,
    ) -> Result<Joined<FakeRoom>, SdkError> {
        let (failure, records, hangs, hold) = {
            let mut inner = self.lock();
            inner.calls.push(Call::Connect);
            inner.subscriptions.push(subscription.clone());
            inner
                .connects
                .push((url.to_owned(), token.expose().to_owned()));
            let hangs = inner.connects_hang > 0;
            inner.connects_hang = inner.connects_hang.saturating_sub(1);
            (
                inner.connect_failures.pop_front(),
                inner.records.clone(),
                hangs,
                inner.connect_hold.take(),
            )
        };
        if let Some(hold) = hold {
            // On purpose not an await: the thread itself is held, as by a blocking write.
            hold.wait_at_most(CONNECT_HELD_AT_MOST);
            return Err(SdkError::scrubbed("the join was blocked, and then failed"));
        }
        if hangs {
            std::future::pending::<()>().await;
        }
        let fill = |text: &str| {
            text.replace("{token}", token.expose())
                .replace("{room}", &room_of(token.expose()))
        };
        for record in records {
            let text = fill(&record.text);
            log::log!(target: record.target, record.level, "{text}");
        }
        if let Some(text) = failure {
            // As the real layer does: the SDK's text, scrubbed before it becomes an error.
            let text = fill(&text);
            return Err(SdkError::scrubbed(self.scrubber.scrub(&text).into_owned()));
        }
        let (events, received) = mpsc::unbounded_channel();
        let mut inner = self.lock();
        inner.events = Some(events);
        inner.reconnecting = false;
        inner.mic = MicSide {
            published: inner.mic.published,
            ..MicSide::default()
        };
        drop(inner);
        let room = FakeRoom {
            inner: Arc::clone(&self.inner),
        };
        Ok((room, received))
    }
}

/// A room the fake has "joined".
pub struct FakeRoom {
    inner: Arc<Mutex<Inner>>,
}

impl RoomHandle for FakeRoom {
    type Track = FakeTrack;
    type Feed = FakeFeed;
    type ShareTrack = FakeShareTrack;
    type ShareFeed = FakeShareFeed;

    fn is_connected(&self) -> bool {
        !self.inner.lock().unwrap().reconnecting
    }

    fn publish_share_audio(
        &self,
    ) -> impl std::future::Future<Output = Result<(FakeShareTrack, FakeShareFeed), SdkError>>
    + Send
    + 'static {
        let inner = Arc::clone(&self.inner);
        async move {
            let (hold, id) = {
                let mut inner = inner.lock().unwrap();
                inner.calls.push(Call::SharePublish);
                if let Some(text) = inner.share.failures.pop_front() {
                    return Err(SdkError::scrubbed(text));
                }
                inner.share.published += 1;
                let n = inner.share.published;
                inner.share.ids.insert(n, format!("TR_share{n}"));
                inner.share.live = Some(n);
                // A new track: not muted, and enabled.
                inner.share.muted = false;
                inner.share.enabled = true;
                (inner.share.hold.take(), n)
            };
            if let Some(hold) = hold {
                hold.notified().await;
            }
            let track = FakeShareTrack {
                inner: Arc::clone(&inner),
                n: id,
            };
            Ok((track, FakeShareFeed { inner }))
        }
    }

    fn publish_microphone(
        &self,
    ) -> impl std::future::Future<Output = Result<(FakeTrack, FakeFeed), SdkError>> + Send + 'static
    {
        let inner = Arc::clone(&self.inner);
        async move {
            let (hold, n) = {
                let mut inner = inner.lock().unwrap();
                inner.calls.push(Call::Publish);
                if let Some(text) = inner.publish_failures.pop_front() {
                    return Err(SdkError::scrubbed(text));
                }
                if inner.mic.refused {
                    return Err(SdkError::scrubbed("FAKE: not allowed"));
                }
                // The client never has two microphone tracks.
                assert_eq!(inner.mic.held, None, "a second microphone track");
                inner.mic.published += 1;
                inner.mic.held = Some(inner.mic.published);
                inner.mic.served = inner.mic.held;
                // Published: enabled and not muted, whatever came before.
                inner.muted = false;
                inner.enabled = true;
                (inner.publish_hold.take(), inner.mic.published)
            };
            if let Some(hold) = hold {
                hold.notified().await;
            }
            let track = FakeTrack {
                inner: Arc::clone(&inner),
                n,
            };
            inner.lock().unwrap().feeds += 1;
            Ok((track, FakeFeed { inner }))
        }
    }

    fn call_stats(&self) -> impl std::future::Future<Output = Vec<TrackStats>> + Send + 'static {
        let hold = {
            let mut inner = self.inner.lock().unwrap();
            inner.stats_read += 1;
            inner.stats_hold.take()
        };
        let inner = Arc::clone(&self.inner);
        async move {
            if let Some(hold) = hold {
                hold.notified().await;
            }
            inner.lock().unwrap().stats.clone()
        }
    }

    async fn close(self) {
        let (takes, hold) = {
            let mut inner = self.inner.lock().unwrap();
            inner.calls.push(Call::Close);
            // livekit 0.9.4 returns here when its reconnect owns the engine: no Leave has
            // been sent, and the SDK's own close is still the one that might send it.
            if inner.reconnecting {
                return;
            }
            inner.events = None;
            (inner.close_takes, inner.close_hold.take())
        };
        if !takes.is_zero() {
            tokio::time::sleep(takes).await;
        }
        if let Some(hold) = hold {
            hold.notified().await;
        }
        self.inner.lock().unwrap().closed += 1;
    }
}

/// A test's hold on the next frame handed to the track: see [`FakeSdk::hold_next_send`].
pub struct HeldSdkCall(Arc<SdkCallHold>);

impl HeldSdkCall {
    /// Whether a frame is held, or was.
    pub fn reached(&self) -> bool {
        self.0.state.lock().unwrap().0
    }

    /// Whether the call is held at this moment: it has begun, and nothing has let it go.
    pub fn lasts(&self) -> bool {
        *self.0.state.lock().unwrap() == (true, false)
    }

    /// Waits for the held SDK call to start.
    pub async fn entered(&self) {
        tokio::time::timeout(Duration::from_secs(2), self.0.entered.notified())
            .await
            .expect("the held SDK call did not start");
    }

    /// Waits until the held frame has finished its enqueue.
    pub async fn completed(&self) {
        tokio::time::timeout(Duration::from_secs(2), self.0.completed.notified())
            .await
            .expect("the held SDK enqueue did not finish");
    }

    /// Lets the frame go on into the track.
    pub fn release(&self) {
        self.0.release();
    }

    /// Whether the held share frame finished its attempt to enqueue.
    pub fn finished(&self) -> bool {
        self.0.finished.load(Ordering::SeqCst)
    }
}

impl Drop for HeldSdkCall {
    fn drop(&mut self) {
        self.0.release();
    }
}

/// A frame stopped on its way into the track.
#[derive(Default)]
struct SdkCallHold {
    /// Whether the frame has reached the hold, and whether it has been released.
    state: Mutex<(bool, bool)>,
    entered: Notify,
    completed: Notify,
    changed: Condvar,
    finished: AtomicBool,
}

impl SdkCallHold {
    fn release(&self) {
        // Not `unwrap`: this runs from a drop, maybe while a failed test unwinds.
        if let Ok(mut state) = self.state.lock() {
            state.1 = true;
        }
        self.changed.notify_all();
    }

    /// Blocks the calling thread until the test releases the hold.
    ///
    /// On a multi-threaded runtime the block is made through `block_in_place`: the worker's
    /// queue moves to another thread first. Without that, a task the held thread had just
    /// woken (a timer that fired while it parked, a spawn) sits in its LIFO slot, which no
    /// other worker may steal, until the hold is released; a test that releases the hold
    /// only after that task has run then waits for ever (#3193: the microphone's transmit
    /// task, woken by its pace timer, stranded behind a held share frame). The held call
    /// itself still does not return, and still cannot be cancelled, until it is released.
    fn wait(&self) {
        let multi_thread = tokio::runtime::Handle::try_current()
            .is_ok_and(|runtime| runtime.runtime_flavor() == RuntimeFlavor::MultiThread);
        if multi_thread {
            tokio::task::block_in_place(|| self.block());
        } else {
            self.block();
        }
    }

    fn block(&self) {
        let mut state = self.state.lock().unwrap();
        state.0 = true;
        self.entered.notify_one();
        while !state.1 {
            state = self.changed.wait(state).unwrap();
        }
    }

    /// As [`SdkCallHold::block`], but lets go by itself after `limit`. A held thread that is
    /// the test's own can run neither the test nor its time limits, so without this a client
    /// that puts the call there would hang the test and not fail it.
    fn wait_at_most(&self, limit: Duration) {
        let mut state = self.state.lock().unwrap();
        state.0 = true;
        self.entered.notify_one();
        let (mut state, _) = self
            .changed
            .wait_timeout_while(state, limit, |state| !state.1)
            .unwrap();
        state.1 = true;
    }

    fn waiting(&self) -> bool {
        self.state.lock().unwrap().0
    }
}

/// The fake's published track.
#[derive(Clone)]
pub struct FakeTrack {
    inner: Arc<Mutex<Inner>>,
    /// Which published track it is.
    n: u64,
}

impl MicTrack for FakeTrack {
    fn mute(&self) {
        let (takes, hold) = {
            let mut inner = self.inner.lock().unwrap();
            inner.mutes_started += 1;
            (inner.mute_takes, inner.mute_hold.take())
        };
        if let Some(hold) = hold {
            hold.wait();
        }
        if !takes.is_zero() {
            // On purpose not an await: the call holds its thread, as the SDK's would.
            std::thread::sleep(takes);
        }
        let mut inner = self.inner.lock().unwrap();
        inner.calls.push(Call::Mute);
        inner.last_mute_at = Some(Instant::now());
        // As the SDK: muting a muted track changes nothing, an enabled one included.
        if !inner.muted {
            inner.muted = true;
            inner.enabled = false;
        }
    }

    fn unmute(&self) {
        let mut inner = self.inner.lock().unwrap();
        inner.calls.push(Call::Unmute);
        if inner.muted {
            inner.muted = false;
            inner.enabled = true;
        }
    }

    fn disable(&self) {
        let mut inner = self.inner.lock().unwrap();
        inner.calls.push(Call::Disable);
        inner.enabled = false;
        if let Some(done) = inner.next_disable.take() {
            done.notify_one();
        }
    }

    fn is_published(&self) -> bool {
        self.inner.lock().unwrap().mic.held == Some(self.n)
    }

    async fn unpublish(self) {
        let mut inner = self.inner.lock().unwrap();
        inner.calls.push(Call::Unpublish);
        if inner.mic.held == Some(self.n) {
            inner.mic.held = None;
        }
        if inner.mic.served == Some(self.n) {
            inner.mic.served = None;
        }
    }
}

/// The fake's share-audio track.
pub struct FakeShareTrack {
    inner: Arc<Mutex<Inner>>,
    /// This track's number: its id is the one `ids` holds for it now.
    n: u64,
}

impl ShareAudioTrack for FakeShareTrack {
    fn id(&self) -> String {
        let inner = self.inner.lock().unwrap();
        inner.share.ids.get(&self.n).cloned().unwrap_or_default()
    }

    fn is_allowed(&self) -> bool {
        !self.inner.lock().unwrap().share.revoked
    }

    fn is_published(&self) -> bool {
        self.inner.lock().unwrap().share.live == Some(self.n)
    }

    fn mute(&self) {
        let takes = self.inner.lock().unwrap().share.mute_takes;
        if !takes.is_zero() {
            std::thread::sleep(takes);
        }
        let mut inner = self.inner.lock().unwrap();
        inner.calls.push(Call::ShareMute);
        // As the SDK: muting a muted track changes nothing, an enabled one included.
        if !inner.share.muted {
            inner.share.muted = true;
            inner.share.enabled = false;
        }
    }

    fn disable(&self) {
        let mut inner = self.inner.lock().unwrap();
        inner.calls.push(Call::ShareDisable);
        inner.share.enabled = false;
    }

    fn unmute(&self) {
        let mut inner = self.inner.lock().unwrap();
        inner.calls.push(Call::ShareUnmute);
        if inner.share.muted {
            inner.share.muted = false;
            inner.share.enabled = true;
        }
    }

    fn unpublish(self) -> impl std::future::Future<Output = ()> + Send + 'static {
        let inner = Arc::clone(&self.inner);
        async move {
            let mut inner = inner.lock().unwrap();
            inner.calls.push(Call::ShareUnpublish);
            if inner.share.live == Some(self.n) {
                inner.share.live = None;
            }
        }
    }
}

/// The fake share-audio track's source: it counts what it is handed and keeps the newest
/// left-channel samples.
pub struct FakeShareFeed {
    inner: Arc<Mutex<Inner>>,
}

impl ShareAudioFeed for FakeShareFeed {
    async fn send(&mut self, frame: &StereoFrame, leaving: &TrackLock) {
        let hold = self.inner.lock().unwrap().share.send_hold.clone();
        if leaving.is_closed() {
            return;
        }
        if let Some(hold) = &hold {
            // On purpose not an await: aborting the feeder cannot interrupt this call.
            hold.wait();
        }
        leaving
            .hand_over(|| async {
                let mut inner = self.inner.lock().unwrap();
                let share = &mut inner.share;
                share.frames += 1;
                share.buffered += 1;
                if frame.iter().any(|sample| *sample != 0.0) {
                    share.loud_frames += 1;
                }
                if share.muted {
                    share.frames_while_muted += 1;
                    if share.enabled {
                        share.leaked += 1;
                    }
                }
                for pair in frame.chunks_exact(2) {
                    if share.samples.len() == SHARE_SAMPLES_KEPT {
                        share.samples.pop_front();
                    }
                    share.samples.push_back(pair[0]);
                }
            })
            .await;
        if let Some(hold) = hold {
            hold.finished.store(true, Ordering::SeqCst);
        }
    }

    fn leave_handle(&self) -> LeaveFeed {
        let inner = Arc::clone(&self.inner);
        Arc::new(move || {
            let mut inner = inner.lock().unwrap();
            inner.share.buffered = 0;
            inner.share.flushes += 1;
        })
    }
}

/// The fake's audio source: it counts what it is handed and keeps none of it.
pub struct FakeFeed {
    inner: Arc<Mutex<Inner>>,
}

impl Drop for FakeFeed {
    fn drop(&mut self) {
        // Not `unwrap`: a test that failed elsewhere must not panic again here.
        if let Ok(mut inner) = self.inner.lock() {
            inner.feeds = inner.feeds.saturating_sub(1);
        }
    }
}

impl MicFeed for FakeFeed {
    async fn send(&mut self, frame: GatedFrame<'_>, leaving: &TrackLock) -> bool {
        let hold = self.inner.lock().unwrap().send_hold.take();
        if leaving.is_closed() {
            return false;
        }
        if let Some(hold) = hold {
            // On purpose not an await: the thread itself is held.
            hold.wait();
        }
        leaving
            .hand_over(|| async {
                let hold = self.inner.lock().unwrap().admitted_send_hold.take();
                if let Some(hold) = &hold {
                    hold.wait();
                }
                let hang = {
                    let mut inner = self.inner.lock().unwrap();
                    if !inner.sends_hang {
                        inner.calls.push(Call::Frame);
                        inner.frames += 1;
                        inner.mic_buffered += 1;
                        inner.first_samples.push(frame.samples()[0]);
                        inner.middle_samples.push(frame.samples()[FRAME_LEN / 2]);
                        if frame.samples().iter().any(|sample| *sample != 0.0) {
                            inner.loud_frames += 1;
                        }
                        if inner.muted || !inner.enabled {
                            inner.frames_while_muted += 1;
                        }
                    }
                    inner.sends_hang
                };
                if let Some(hold) = hold {
                    hold.completed.notify_one();
                }
                if hang {
                    std::future::pending::<()>().await;
                }
            })
            .await
    }

    fn leave_handle(&self) -> LeaveFeed {
        let inner = Arc::clone(&self.inner);
        Arc::new(move || {
            let mut inner = inner.lock().unwrap();
            inner.mic_buffered = 0;
            inner.mic_flushes += 1;
            if let Some(done) = inner.next_mic_flush.take() {
                done.notify_one();
            }
        })
    }
}

/// A held call strands no task behind it on its thread (#3193). A task spawned from a worker
/// goes to that worker's LIFO slot, which no other worker steals: blocking the worker with
/// the task still there would leave it unrun until the hold is released, so a test that
/// waits for it before releasing would wait for ever. This is that test, made certain.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_held_call_leaves_the_tasks_queued_behind_it_free_to_run() {
    let hold = HeldSdkCall(Arc::new(SdkCallHold::default()));
    let ran = Arc::new(Notify::new());
    let holder = tokio::spawn({
        let hold = Arc::clone(&hold.0);
        let ran = Arc::clone(&ran);
        async move {
            // Spawned from this worker, the task goes to its LIFO slot.
            drop(tokio::spawn(async move { ran.notify_one() }));
            hold.wait();
        }
    });
    hold.entered().await;
    tokio::time::timeout(Duration::from_secs(5), ran.notified())
        .await
        .expect("the task queued behind the held call never ran");
    assert!(!holder.is_finished(), "the held call has not returned");
    hold.release();
    holder.await.unwrap();
}
