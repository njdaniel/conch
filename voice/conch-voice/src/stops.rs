//! What ends a transmission, known to the transmit task before the session loop has got to it
//! (issue #3750).
//!
//! The session loop owns every decision, and takes what happens one thing at a time. While
//! one step takes long (a sound device that is slow to open), a release, a mute or the
//! server's no waits behind it, and the gate would go on passing frames meanwhile. So what
//! ends a transmission is counted here the moment it arrives, and the transmit task looks at
//! the count before each frame.
//!
//! The push-to-talk machine stays the one owner of the truth. This only knows that something
//! which ends a transmission is *waiting* for it:
//!
//! - [`Watched`] is a channel's receiver with a small task beside it. The task takes in each
//!   item as it is sent, and if the item is a [`Stop`] raises [`Stops`] for it. The loop
//!   takes the items from here, in the order they were sent and as soon as they were.
//! - The loop is given a [`Waiting`] with such an item and drops it once it has carried the
//!   item out: by then the gate was told, and for a stop at once the track is locked and
//!   muted. The count is therefore above zero exactly while a stop is on its way.
//! - Nothing here opens the gate, and nothing here is remembered. A press that follows a
//!   release in the queue is carried out after it, when the release no longer waits.
//!
//! Input: an unbounded channel, and which of its items are stops ([`of_input`], [`of_sdk`]).
//! Output: the same items, and what waits. Owns: the channel's receiving end and the counts.
//! Neither which key nor anything else of an item is kept in the counts or logged.

use std::collections::VecDeque;
use std::future::poll_fn;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex, MutexGuard, PoisonError};
use std::task::Poll;

use conch_voice_control::{Key, KeyAction, KeyEvent, LineCommand, TalkMode};
use tokio::sync::{Notify, mpsc};
use tokio::task::AbortHandle;

use crate::keydev::DeviceState;
use crate::managed::Control;
use crate::sdk::SdkEvent;
use crate::session::Input;

/// How something ends a transmission.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Stop {
    /// A release: what is being sent ends after the release tail.
    Release,
    /// A reason, or a change of talk mode: nothing more is sent, with no tail.
    AtOnce,
}

/// The stops that wait for the session loop. Cloning shares the counts.
#[derive(Debug, Clone, Default)]
pub struct Stops(Arc<Counts>);

#[derive(Debug, Default)]
struct Counts {
    releases: AtomicUsize,
    at_once: AtomicUsize,
}

impl Stops {
    fn count(&self, stop: Stop) -> &AtomicUsize {
        match stop {
            Stop::Release => &self.0.releases,
            Stop::AtOnce => &self.0.at_once,
        }
    }

    /// `stop` waits until what this returns is dropped.
    #[must_use = "the stop no longer waits once this is dropped"]
    pub fn raise(&self, stop: Stop) -> Waiting {
        self.count(stop).fetch_add(1, Ordering::SeqCst);
        Waiting {
            stops: self.clone(),
            stop,
        }
    }

    /// Whether a stop of this kind waits.
    #[must_use]
    pub fn waits(&self, stop: Stop) -> bool {
        self.count(stop).load(Ordering::SeqCst) > 0
    }
}

/// A stop that the session loop has not carried out yet.
#[derive(Debug)]
pub struct Waiting {
    stops: Stops,
    stop: Stop,
}

impl Drop for Waiting {
    fn drop(&mut self) {
        self.stops.count(self.stop).fetch_sub(1, Ordering::SeqCst);
    }
}

/// Which inputs are stops, for [`Watched::new`]. `mode` is the talk mode the session starts
/// in; a later one is followed as it is asked for.
///
/// A stop that ends nothing does no harm, since it holds frames back only while it waits: so a
/// mute key counts whichever way it turns, for the gate is shut already when it unmutes. What
/// the machine ignores while the gate may be open does not count: the talk key in open mode,
/// and the talk mode already in force.
///
/// Leaving has no release tail, whichever way it is asked for (`quit`, the end of input, a
/// signal, a managed owner's `leave` or its loss): the session loop closes the track to
/// frames as soon as it comes to it.
pub fn of_input(mut mode: TalkMode) -> impl FnMut(&Input) -> Option<Stop> + Send + 'static {
    move |input| match input {
        Input::Line(LineCommand::Up)
        | Input::Key(KeyEvent {
            key: Key::Talk,
            action: KeyAction::Release,
        }) => (mode == TalkMode::PushToTalk).then_some(Stop::Release),
        Input::KeyDevice(DeviceState::Lost(_)) => {
            (mode == TalkMode::PushToTalk).then_some(Stop::AtOnce)
        }
        Input::Line(LineCommand::Mute | LineCommand::Deafen | LineCommand::Quit)
        | Input::Key(KeyEvent {
            key: Key::Mute | Key::Deafen,
            action: KeyAction::Press,
        })
        | Input::Control(
            Control::SetMute { muted: true, .. }
            | Control::SetDeafen { deafened: true, .. }
            | Control::Leave { .. }
            | Control::Fatal { .. },
        )
        | Input::Eof
        | Input::Signal
        | Input::OwnerLost => Some(Stop::AtOnce),
        Input::Control(Control::SetTalkMode { talk_mode, .. }) => {
            let changes = *talk_mode != mode;
            mode = *talk_mode;
            changes.then_some(Stop::AtOnce)
        }
        Input::Line(LineCommand::Down)
        | Input::Key(_)
        | Input::KeyDevice(DeviceState::Ready | DeviceState::Missing(_))
        | Input::UnknownLine
        | Input::Control(_)
        | Input::SwitchDevices(_) => None,
    }
}

/// Which of the SDK's events are stops: the permission to publish the microphone is taken
/// back, or the connection is interrupted or over.
#[must_use]
pub fn of_sdk(event: &SdkEvent) -> Option<Stop> {
    match event {
        SdkEvent::PermissionChanged {
            microphone: false, ..
        }
        | SdkEvent::Reconnecting
        | SdkEvent::Restarted
        | SdkEvent::Disconnected(_) => Some(Stop::AtOnce),
        SdkEvent::PermissionChanged { .. }
        | SdkEvent::Reconnected
        | SdkEvent::Republished
        | SdkEvent::ShareRepublished
        | SdkEvent::TrackSubscribed { .. }
        | SdkEvent::TrackUnsubscribed { .. } => None,
    }
}

/// Says which stop an item is, if it is one. Asked once for each item, in order.
type Judge<T> = Box<dyn FnMut(&T) -> Option<Stop> + Send>;

/// The receiving end of a channel whose stops are raised as they arrive.
pub struct Watched<T> {
    shared: Arc<Shared<T>>,
    watcher: AbortHandle,
}

struct Shared<T> {
    queue: Mutex<Queue<T>>,
    arrived: Notify,
}

struct Queue<T> {
    from: mpsc::UnboundedReceiver<T>,
    ended: bool,
    taken: VecDeque<(T, Option<Waiting>)>,
    judge: Judge<T>,
    stops: Stops,
}

impl<T> Queue<T> {
    fn take(&mut self, item: T) {
        let waiting = (self.judge)(&item).map(|stop| self.stops.raise(stop));
        self.taken.push_back((item, waiting));
    }

    /// Takes in whatever has been sent and gives the first of it.
    fn next(&mut self) -> Option<(T, Option<Waiting>)> {
        while !self.ended {
            match self.from.try_recv() {
                Ok(item) => self.take(item),
                Err(mpsc::error::TryRecvError::Empty) => break,
                Err(mpsc::error::TryRecvError::Disconnected) => self.ended = true,
            }
        }
        self.taken.pop_front()
    }
}

impl<T> Shared<T> {
    fn queue(&self) -> MutexGuard<'_, Queue<T>> {
        self.queue.lock().unwrap_or_else(PoisonError::into_inner)
    }
}

impl<T: Send + 'static> Watched<T> {
    /// Watches `from` for what `judge` calls a stop, on a task of its own, and raises each in
    /// `stops`. To be called inside the runtime.
    pub fn new(
        from: mpsc::UnboundedReceiver<T>,
        stops: Stops,
        judge: impl FnMut(&T) -> Option<Stop> + Send + 'static,
    ) -> Self {
        let shared = Arc::new(Shared {
            queue: Mutex::new(Queue {
                from,
                ended: false,
                taken: VecDeque::new(),
                judge: Box::new(judge),
                stops,
            }),
            arrived: Notify::new(),
        });
        let watched = Arc::clone(&shared);
        let watcher = tokio::spawn(async move {
            loop {
                // Only this task leaves its waker with the channel; whoever receives looks
                // at the channel too, and so never has less than was sent.
                let more = poll_fn(|cx| {
                    let mut queue = watched.queue();
                    match queue.from.poll_recv(cx) {
                        Poll::Ready(Some(item)) => {
                            queue.take(item);
                            Poll::Ready(true)
                        }
                        Poll::Ready(None) => {
                            queue.ended = true;
                            Poll::Ready(false)
                        }
                        Poll::Pending => Poll::Pending,
                    }
                })
                .await;
                watched.arrived.notify_one();
                if !more {
                    return;
                }
            }
        })
        .abort_handle();
        Self { shared, watcher }
    }

    /// The next item, with the stop it is until that is dropped; `None` once every sender is
    /// gone and everything sent has been given. Nothing is lost if this is dropped before it
    /// is ready.
    pub async fn recv(&mut self) -> Option<(T, Option<Waiting>)> {
        loop {
            {
                let mut queue = self.shared.queue();
                if let Some(next) = queue.next() {
                    return Some(next);
                }
                if queue.ended {
                    return None;
                }
            }
            self.shared.arrived.notified().await;
        }
    }

    /// The next item if one has been sent, without waiting.
    pub fn try_recv(&mut self) -> Option<(T, Option<Waiting>)> {
        self.shared.queue().next()
    }
}

impl<T> Drop for Watched<T> {
    fn drop(&mut self) {
        self.watcher.abort();
        // Whoever sends learns that nobody listens, as with the plain receiver. What was sent
        // is dropped here and not when the watcher's task ends, so that no stop stays counted
        // that nobody will carry out.
        let mut queue = self.shared.queue();
        queue.from.close();
        while queue.from.try_recv().is_ok() {}
        queue.taken.clear();
    }
}

#[cfg(test)]
mod tests {
    use conch_voice_api::VoiceControlErrorCode;

    use super::*;
    use crate::keydev::Problem;
    use crate::sdk::DisconnectReason;
    use crate::session::DeviceSwitch;

    const PTT: TalkMode = TalkMode::PushToTalk;

    fn key(key: Key, action: KeyAction) -> Input {
        Input::Key(KeyEvent { key, action })
    }

    fn numbers() -> (mpsc::UnboundedSender<u32>, Watched<u32>, Stops) {
        let (send, from) = mpsc::unbounded_channel();
        let stops = Stops::default();
        // An odd number is a release.
        let judge = |n: &u32| (n % 2 == 1).then_some(Stop::Release);
        (send, Watched::new(from, stops.clone(), judge), stops)
    }

    #[tokio::test]
    async fn a_stop_waits_from_its_arrival_until_it_has_been_carried_out() {
        let (send, mut watched, stops) = numbers();
        send.send(2).unwrap();
        send.send(3).unwrap();
        send.send(5).unwrap();
        // Nobody receives; the watcher alone has its turn.
        while !stops.waits(Stop::Release) {
            tokio::task::yield_now().await;
        }
        assert!(!stops.waits(Stop::AtOnce));

        assert!(matches!(watched.recv().await, Some((2, None))));
        let (n, first) = watched.recv().await.unwrap();
        assert_eq!(n, 3);
        assert!(stops.waits(Stop::Release), "being carried out");
        let (n, second) = watched.recv().await.unwrap();
        assert_eq!(n, 5);
        drop(first);
        assert!(stops.waits(Stop::Release), "the second still waits");
        drop(second);
        assert!(!stops.waits(Stop::Release));
    }

    #[tokio::test]
    async fn what_was_sent_is_received_at_once_in_order_and_then_the_end() {
        let (send, mut watched, stops) = numbers();
        for n in 0..5 {
            send.send(n).unwrap();
        }
        // Before the watcher has had a turn.
        for n in 0..5 {
            assert_eq!(watched.try_recv().map(|(n, _)| n), Some(n));
        }
        assert!(watched.try_recv().is_none());
        assert!(!stops.waits(Stop::Release));

        // A receive that is given up loses nothing.
        let given_up = tokio::time::timeout(std::time::Duration::from_millis(1), watched.recv());
        assert!(given_up.await.is_err());
        send.send(6).unwrap();
        drop(send);
        assert_eq!(watched.recv().await.map(|(n, _)| n), Some(6));
        assert!(watched.recv().await.is_none());
        assert!(watched.recv().await.is_none());
    }

    #[tokio::test]
    async fn once_nobody_receives_the_senders_are_told_and_nothing_waits() {
        let (send, watched, stops) = numbers();
        send.send(1).unwrap();
        while !stops.waits(Stop::Release) {
            tokio::task::yield_now().await;
        }
        // One that the watcher has not taken in yet.
        send.send(3).unwrap();
        drop(watched);
        assert!(send.is_closed());
        assert!(!stops.waits(Stop::Release), "with the receiver, at once");
        for _ in 0..10 {
            tokio::task::yield_now().await;
        }
        assert!(!stops.waits(Stop::Release), "nor once the watcher has run");
    }

    #[test]
    fn which_inputs_are_stops() {
        use Stop::{AtOnce, Release};
        let mode = |talk_mode| Input::Control(Control::SetTalkMode { id: 1, talk_mode });
        // The input, and the stop it is in push-to-talk and in open mode.
        let cases = [
            (Input::Line(LineCommand::Down), None, None),
            (Input::Line(LineCommand::Up), Some(Release), None),
            (Input::Line(LineCommand::Mute), Some(AtOnce), Some(AtOnce)),
            (Input::Line(LineCommand::Deafen), Some(AtOnce), Some(AtOnce)),
            (Input::Line(LineCommand::Quit), Some(AtOnce), Some(AtOnce)),
            (key(Key::Talk, KeyAction::Press), None, None),
            (key(Key::Talk, KeyAction::Release), Some(Release), None),
            (key(Key::Mute, KeyAction::Press), Some(AtOnce), Some(AtOnce)),
            (key(Key::Mute, KeyAction::Release), None, None),
            (
                key(Key::Deafen, KeyAction::Press),
                Some(AtOnce),
                Some(AtOnce),
            ),
            (key(Key::Deafen, KeyAction::Release), None, None),
            (Input::KeyDevice(DeviceState::Ready), None, None),
            (
                Input::KeyDevice(DeviceState::Missing(Problem::Ended)),
                None,
                None,
            ),
            (
                Input::KeyDevice(DeviceState::Lost(Problem::Ended)),
                Some(AtOnce),
                None,
            ),
            (Input::UnknownLine, None, None),
            (Input::Eof, Some(AtOnce), Some(AtOnce)),
            (Input::Signal, Some(AtOnce), Some(AtOnce)),
            (Input::OwnerLost, Some(AtOnce), Some(AtOnce)),
            (
                Input::SwitchDevices(DeviceSwitch {
                    input: None,
                    output: None,
                }),
                None,
                None,
            ),
            (
                Input::Control(Control::SetMute { id: 1, muted: true }),
                Some(AtOnce),
                Some(AtOnce),
            ),
            (
                Input::Control(Control::SetMute {
                    id: 1,
                    muted: false,
                }),
                None,
                None,
            ),
            (
                Input::Control(Control::SetDeafen {
                    id: 1,
                    deafened: true,
                }),
                Some(AtOnce),
                Some(AtOnce),
            ),
            (
                Input::Control(Control::SetDeafen {
                    id: 1,
                    deafened: false,
                }),
                None,
                None,
            ),
            (Input::Control(Control::GetState { id: 1 }), None, None),
            (
                Input::Control(Control::SetShareAudioMute { id: 1, muted: true }),
                None,
                None,
            ),
            (
                Input::Control(Control::Leave { id: 1 }),
                Some(AtOnce),
                Some(AtOnce),
            ),
            (
                Input::Control(Control::Fatal {
                    code: VoiceControlErrorCode::Invalid,
                }),
                Some(AtOnce),
                Some(AtOnce),
            ),
            (mode(PTT), None, Some(AtOnce)),
            (mode(TalkMode::Open), Some(AtOnce), None),
        ];
        for (input, in_ptt, in_open) in cases {
            assert_eq!(of_input(PTT)(&input), in_ptt, "{input:?}");
            assert_eq!(of_input(TalkMode::Open)(&input), in_open, "{input:?}");
        }
    }

    #[test]
    fn the_talk_mode_is_followed_as_it_is_asked_for() {
        let mut judge = of_input(PTT);
        let mode = |talk_mode| Input::Control(Control::SetTalkMode { id: 1, talk_mode });
        let up = Input::Line(LineCommand::Up);
        assert_eq!(judge(&up), Some(Stop::Release));
        assert_eq!(judge(&mode(TalkMode::Open)), Some(Stop::AtOnce));
        assert_eq!(judge(&mode(TalkMode::Open)), None);
        assert_eq!(judge(&up), None);
        assert_eq!(judge(&mode(PTT)), Some(Stop::AtOnce));
        assert_eq!(judge(&up), Some(Stop::Release));
    }

    #[test]
    fn which_events_of_the_sdk_are_stops() {
        let permission = |microphone, share_audio| SdkEvent::PermissionChanged {
            microphone,
            share_audio,
        };
        for (event, stop) in [
            (permission(false, true), Some(Stop::AtOnce)),
            (permission(true, false), None),
            (SdkEvent::Reconnecting, Some(Stop::AtOnce)),
            (
                SdkEvent::Disconnected(DisconnectReason::ParticipantRemoved),
                Some(Stop::AtOnce),
            ),
            (SdkEvent::Reconnected, None),
            (SdkEvent::Republished, None),
            (SdkEvent::ShareRepublished, None),
        ] {
            assert_eq!(of_sdk(&event), stop, "{event:?}");
        }
    }
}
