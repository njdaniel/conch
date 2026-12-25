//! The Linux graph of a screen share's sound: PipeWire through `dmn-audio`, compiled only
//! under `cfg(target_os = "linux")` (`docs/design/linux-share-audio.md` §5.1).
//!
//! Input: `dmn-audio`'s node table (`NodeTable::streams_with_metadata`: each application
//! output stream's `object.serial`, its owning client's `pipewire.sec.pid`, and its advisory
//! `application.process.id`, `application.name`, process binary (only where it has no name)
//! and `media.name`, as `dmn-audio` reads them; nothing here
//! reads a property of a node itself). Output: a [`Graph`] the share's engine uses, whose
//! captures are `dmn-audio`'s `StreamCapture` of one stream by its serial at 48 kHz in two
//! channels, and nothing else: no other capture type of `dmn-audio` is named in this file.
//! Owns: the captures it opens, until the engine closes them, and a connection to PipeWire
//! of its own only when the one the helper started with was lost.
//!
//! The connection is the helper's own, the one its microphone and speakers use
//! ([`crate::audio::AudioSystem`]): a share opens no connection per application. When PipeWire
//! goes away that connection is not used again (one that saw its server go may never hear
//! from another), and the engine reaches PipeWire afresh while the share's sound is wanted.

use std::sync::{Arc, Mutex, PoisonError};
use std::time::Duration;

use conch_voice_audio::{STEREO_FRAME_LEN, StereoFrame};
use dmn_audio::{
    CaptureState, NodeTable, PipeWireContext, StreamCapture, StreamError, StreamReader,
    StreamStatus,
};

use crate::share_capture::{
    Capture, CaptureSpec, Captures, Graph, Health, Look, OpenFailed, OpenGraph, ReadTree, Registry,
    ShareSource, Taken,
};
use crate::share_eligibility::{Proc, StreamFacts, read_tree};

/// The share's sound from PipeWire: the graph on `context` (the helper's own connection, or
/// `None` to connect when first asked), the process tree from `/proc`, and this process's pid.
#[must_use]
pub fn pipewire_source(context: Option<Arc<PipeWireContext>>) -> ShareSource {
    let current = Arc::new(Mutex::new(context));
    let graph: OpenGraph = Arc::new(move |after_loss| {
        let mut current = current.lock().unwrap_or_else(PoisonError::into_inner);
        if after_loss {
            *current = None;
        }
        let context = match current.as_ref() {
            Some(context) => Arc::clone(context),
            None => {
                let context = Arc::new(PipeWireContext::connect().ok()?);
                *current = Some(Arc::clone(&context));
                context
            }
        };
        Some(Box::new(PipeWireGraph { context }) as Box<dyn Graph>)
    });
    let tree: ReadTree = Arc::new(|| {
        read_tree(
            &mut Proc::system(),
            Some(std::process::id()),
            crate::managed::parent_id(),
        )
    });
    ShareSource::Captures(Captures {
        graph,
        tree,
        own_pid: Some(std::process::id()),
    })
}

/// PipeWire's graph, on one connection.
struct PipeWireGraph {
    context: Arc<PipeWireContext>,
}

/// Convert one pinned `dmn-audio` node-table snapshot into the engine's registry. Keeping this
/// boundary pure lets the follow tests drive real `NodeTable` updates without PipeWire.
fn registry(table: &NodeTable) -> Registry {
    let streams = table
        .streams_with_metadata()
        .map(|(stream, metadata)| StreamFacts {
            serial: metadata.serial,
            sec_pid: metadata.sec_pid,
            application_process_id: metadata.application_process_id,
            // The pinned table gives the binary only as the label of a stream with no
            // application name (`AppStream::application`, "unknown" when it has
            // neither): kept apart from the name, and only then.
            application_binary: (metadata.application_name.is_none()
                && !matches!(stream.application.as_str(), "" | "unknown"))
            .then(|| stream.application.clone()),
            application_name: metadata.application_name,
            media_name: Some(stream.media_name.clone()),
        })
        .collect();
    Registry {
        generation: table.generation,
        streams,
    }
}

impl Graph for PipeWireGraph {
    fn look(&mut self, since: Option<u64>) -> Look {
        let table = self.context.nodes();
        if table.disconnected.is_some() {
            return Look::Lost;
        }
        if since == Some(table.generation) {
            return Look::Unchanged;
        }
        Look::Changed(registry(&table))
    }

    fn open_capture(&mut self, spec: CaptureSpec) -> Result<Box<dyn Capture>, OpenFailed> {
        let CaptureSpec {
            serial,
            rate,
            channels,
            ring_ms,
        } = spec;
        let mut capture =
            StreamCapture::new(Arc::clone(&self.context), serial, rate, channels, ring_ms)
                .map_err(|_| OpenFailed)?;
        let status = capture.status();
        let reader = capture.start().map_err(|_| OpenFailed)?;
        Ok(Box::new(PipeWireCapture {
            capture,
            reader,
            status,
            want: (rate, channels),
        }))
    }
}

/// One capture of one application stream.
struct PipeWireCapture {
    capture: StreamCapture,
    reader: StreamReader,
    status: Arc<StreamStatus>,
    /// The rate and channels asked for: a stream that settles at others is not mixed.
    want: (u32, u32),
}

/// How a capture is doing, from what `dmn-audio` reports of it.
pub(super) fn health(
    state: CaptureState,
    delivered: Option<(u32, u32)>,
    want: (u32, u32),
    check_error: impl FnOnce() -> Result<(), StreamError>,
) -> Health {
    match state {
        CaptureState::Streaming => match delivered {
            Some(format) if format == want => Health::Streaming,
            Some(_) => Health::WrongFormat,
            None => Health::Waiting,
        },
        CaptureState::Idle | CaptureState::Connecting => Health::Waiting,
        CaptureState::Disconnected => Health::Ended,
        CaptureState::Error => match check_error() {
            Err(
                StreamError::RateMismatch { .. }
                | StreamError::ChannelMismatch { .. }
                | StreamError::Format(_),
            ) => Health::FormatNotSupported,
            // The format can recover between the state read and the check.
            Ok(()) => Health::Streaming,
            Err(StreamError::NotStreaming { .. }) => Health::Waiting,
            Err(_) => Health::Ended,
        },
    }
}

/// What one take does with a capture's ring: nothing unless it is streaming in the share's
/// format (what waits then is thrown away), the oldest frames beyond `keep` (the engine's
/// backlog and the frames its wake still has to mix: `Capture::take`) dropped and counted,
/// and then one whole frame, oldest first.
fn take_from(
    ring: &mut StreamReader,
    usable: bool,
    keep: usize,
    frame: &mut StereoFrame,
    scratch: &mut StereoFrame,
) -> Taken {
    let mut taken = Taken::default();
    if !usable {
        while ring.queued() > 0 && ring.pop(scratch) > 0 {}
        return taken;
    }
    while ring.queued() > keep.saturating_mul(STEREO_FRAME_LEN) {
        if ring.pop(scratch) == 0 {
            break;
        }
        taken.dropped += 1;
    }
    if ring.queued() >= STEREO_FRAME_LEN && ring.pop(frame) == STEREO_FRAME_LEN {
        taken.frame = true;
    }
    taken
}

impl Capture for PipeWireCapture {
    fn health(&self) -> Health {
        health(
            self.status.state(),
            self.status.delivered_format(),
            self.want,
            // A zero timeout reads the typed failure without waiting for negotiations.
            || self.capture.wait_streaming(Duration::ZERO),
        )
    }

    fn take(&mut self, frame: &mut StereoFrame, keep: usize) -> Taken {
        let usable = self.status.state() == CaptureState::Streaming
            && self.status.delivered_format() == Some(self.want);
        let mut scratch = [0.0; STEREO_FRAME_LEN];
        take_from(&mut self.reader, usable, keep, frame, &mut scratch)
    }

    fn stop(self: Box<Self>) {
        let mut this = *self;
        // The reason is not logged: it may name the stream.
        let _ = this.capture.stop();
    }
}

#[cfg(test)]
mod tests {
    use std::sync::atomic::Ordering;

    use dmn_audio::RegistryEvent;

    use super::*;
    use crate::share_capture::{
        Engine, FRAME_QUEUE, Report, Reported, SelectionKind, Selector, ShareCounters, Target,
        ToneCapture,
    };
    use crate::share_eligibility::ProcessTree;

    const OWN: u32 = 4100;
    const PARENT: u32 = 4000;

    /// A fake PipeWire node table behind the same `Graph` boundary as the real adapter.
    #[derive(Clone, Default)]
    struct FakeTable {
        table: Arc<Mutex<NodeTable>>,
        opened: Arc<Mutex<Vec<CaptureSpec>>>,
    }

    impl FakeTable {
        fn sync(&self) {
            self.apply(RegistryEvent::Synced);
        }

        fn apply(&self, event: RegistryEvent) {
            self.table.lock().unwrap().apply(event);
        }

        fn add(&self, id: u32, serial: u64, application: &str, media: &str) {
            let client = id + 1_000;
            let pid = id + 9_000;
            self.apply(RegistryEvent::Added {
                id: client,
                props: vec![
                    ("dmn.registry.client".into(), "true".into()),
                    ("pipewire.sec.pid".into(), pid.to_string()),
                ],
            });
            self.apply(RegistryEvent::Added {
                id,
                props: vec![
                    ("media.class".into(), "Stream/Output/Audio".into()),
                    ("object.serial".into(), serial.to_string()),
                    ("client.id".into(), client.to_string()),
                    ("application.process.id".into(), pid.to_string()),
                    ("application.name".into(), application.into()),
                    ("media.name".into(), media.into()),
                ],
            });
        }

        fn remove(&self, id: u32) {
            self.apply(RegistryEvent::Removed(id));
            self.apply(RegistryEvent::Removed(id + 1_000));
        }

        fn opened(&self) -> Vec<u64> {
            self.opened
                .lock()
                .unwrap()
                .iter()
                .map(|spec| spec.serial)
                .collect()
        }
    }

    impl Graph for FakeTable {
        fn look(&mut self, since: Option<u64>) -> Look {
            let table = self.table.lock().unwrap();
            if table.disconnected.is_some() {
                return Look::Lost;
            }
            if since == Some(table.generation) {
                return Look::Unchanged;
            }
            Look::Changed(registry(&table))
        }

        fn open_capture(&mut self, spec: CaptureSpec) -> Result<Box<dyn Capture>, OpenFailed> {
            self.opened.lock().unwrap().push(spec);
            Ok(Box::new(ToneCapture::new(440.0, 0.1)))
        }
    }

    struct Running {
        engine: Engine,
        reports: mpsc::UnboundedReceiver<Reported>,
        counters: Arc<ShareCounters>,
    }

    use tokio::sync::mpsc;

    fn running(table: FakeTable) -> Running {
        running_for(table, Target::App("Player".into()))
    }

    fn running_for(table: FakeTable, target: Target) -> Running {
        let graph = table.clone();
        let captures = Captures {
            graph: Arc::new(move |_| Some(Box::new(graph.clone()) as Box<dyn Graph>)),
            tree: Arc::new(|| ProcessTree::build(Some(OWN), PARENT, &[(OWN, PARENT)])),
            own_pid: Some(OWN),
        };
        let (frames, _received) = mpsc::channel(FRAME_QUEUE);
        let (reporting, reports) = mpsc::unbounded_channel();
        let counters = Arc::new(ShareCounters::default());
        let engine = Engine::spawn(
            &captures,
            "Conch".into(),
            Selector::new(target, "Conch"),
            1,
            frames,
            reporting,
            Arc::clone(&counters),
        )
        .unwrap();
        Running {
            engine,
            reports,
            counters,
        }
    }

    /// Wait for a report matching `done`, failing rather than leaving a worker behind.
    fn until_report(
        running: &mut Running,
        what: &str,
        done: impl Fn(&Reported) -> bool,
    ) -> Reported {
        let deadline = std::time::Instant::now() + Duration::from_secs(2);
        loop {
            if let Ok(reported) = running.reports.try_recv() {
                if done(&reported) {
                    return reported;
                }
            } else {
                assert!(std::time::Instant::now() < deadline, "never {what}");
                std::thread::sleep(Duration::from_millis(2));
            }
        }
    }

    /// #3179 over a real fake `dmn-audio::NodeTable`: a chosen app with no stream waits in
    /// `on`/`no_sources` (`Report::Sources(0)`), never falls back, follows every later stream,
    /// and replaces ended captures. WebRTC and Discord never open a capture.
    #[test]
    fn a_chosen_app_waits_follows_late_and_replacement_streams_and_excludes_calls() {
        let table = FakeTable::default();
        table.sync();
        let mut running = running(table.clone());
        let waiting = until_report(&mut running, "the chosen app's waiting state", |reported| {
            reported.report == Report::Sources(0)
        });
        let selection = waiting.selection.unwrap();
        assert_eq!(selection.kind, SelectionKind::App);
        assert_eq!(selection.app.as_deref(), Some("Player"));

        table.add(1, 90, "Discord", "WEBRTC VoiceEngine");
        table.add(2, 91, "Chromium", "playStream");
        table.add(3, 92, "Other", "Playback");
        until_report(&mut running, "the unrelated app's report", |reported| {
            reported
                .streams
                .as_ref()
                .is_some_and(|streams| streams.len() == 3)
        });
        assert!(table.opened().is_empty(), "no fallback and no call audio");

        table.add(10, 100, "Player", "First");
        until_report(&mut running, "the late stream", |reported| {
            reported.report == Report::Sources(1)
        });
        assert_eq!(table.opened(), [100]);

        table.add(11, 101, "Player", "Second");
        until_report(&mut running, "the second simultaneous stream", |reported| {
            reported.report == Report::Sources(2)
        });
        assert_eq!(table.opened(), [100, 101]);

        table.remove(10);
        table.remove(11);
        table.add(12, 102, "Player", "Replacement");
        until_report(&mut running, "the replacement stream", |reported| {
            reported.report == Report::Sources(1)
        });
        assert_eq!(table.opened(), [100, 101, 102]);
        assert_eq!(running.counters.open.load(Ordering::SeqCst), 1);

        running.engine.stop();
        until_report(&mut running, "closed", |reported| {
            reported.report == Report::Closed
        });
        assert_eq!(running.counters.open.load(Ordering::SeqCst), 0);
    }

    /// #3184 over the fake `NodeTable`: with no application chosen the share carries every
    /// eligible application (an empty start is on and silent), a late application and a
    /// replaced stream join, and neither a call client nor Conch's own stream ever does,
    /// including a call that starts mid-share.
    #[test]
    fn the_default_share_takes_all_eligible_apps_late_ones_too_and_never_the_call_or_conch() {
        let table = FakeTable::default();
        table.sync();
        let mut running = running_for(table.clone(), Target::System);
        let waiting = until_report(&mut running, "the empty default share", |reported| {
            reported.report == Report::Sources(0)
        });
        let selection = waiting.selection.unwrap();
        assert_eq!(selection.kind, SelectionKind::System);
        assert_eq!(selection.app, None);

        // Calls and Conch's own playback are there from the start of the share.
        table.add(1, 90, "Discord", "WEBRTC VoiceEngine");
        table.add(2, 91, "Chromium", "playStream");
        table.add(3, 92, "Conch", "Playback");
        table.add(10, 100, "Player", "First");
        until_report(&mut running, "the first application", |reported| {
            reported.report == Report::Sources(1)
        });
        assert_eq!(table.opened(), [100]);

        // Another application, started later, and a second stream of the first.
        table.add(11, 101, "Other", "Playback");
        until_report(&mut running, "the late application", |reported| {
            reported.report == Report::Sources(2)
        });
        table.add(12, 102, "Player", "Second");
        until_report(&mut running, "the second stream", |reported| {
            reported.report == Report::Sources(3)
        });
        assert_eq!(table.opened(), [100, 101, 102]);

        // A call client starting mid-share and a replaced stream.
        table.add(4, 93, "Discord", "Voice");
        table.add(5, 94, "Other", "WEBRTC VoiceEngine");
        table.remove(10);
        table.add(13, 103, "Player", "Replacement");
        // The count is three before the removal and the replacement are seen too (a report
        // also follows the calls' arrival), so the wait is for the replacement's capture.
        let seen = table.clone();
        until_report(&mut running, "the replacement stream", |reported| {
            reported.report == Report::Sources(3) && seen.opened().contains(&103)
        });
        assert_eq!(table.opened(), [100, 101, 102, 103], "no call, no Conch");
        assert_eq!(running.counters.open.load(Ordering::SeqCst), 3);

        running.engine.stop();
        until_report(&mut running, "closed", |reported| {
            reported.report == Report::Closed
        });
        assert_eq!(running.counters.open.load(Ordering::SeqCst), 0);
    }

    #[test]
    fn capture_health_reflects_state_and_delivered_format() {
        let want = (48_000, 2);
        let cases = [
            (
                CaptureState::Streaming,
                Some((48_000, 2)),
                Health::Streaming,
            ),
            (
                CaptureState::Streaming,
                Some((44_100, 2)),
                Health::WrongFormat,
            ),
            (
                CaptureState::Streaming,
                Some((48_000, 1)),
                Health::WrongFormat,
            ),
            (CaptureState::Streaming, None, Health::Waiting),
            (CaptureState::Connecting, Some((48_000, 2)), Health::Waiting),
            (CaptureState::Idle, None, Health::Waiting),
            (CaptureState::Disconnected, Some((48_000, 2)), Health::Ended),
            (CaptureState::Error, None, Health::Ended),
        ];
        for (state, delivered, wanted) in cases {
            assert_eq!(
                health(state, delivered, want, || Err(StreamError::Stream(
                    "stream broke".into()
                ))),
                wanted,
                "{state:?} {delivered:?}"
            );
        }
    }
}
