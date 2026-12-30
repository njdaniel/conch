//! The share's sound against a real LiveKit (issue #1586): the real SDK's events, as this
//! crate's pump passes them on, and the helper's own teardown when the server takes the
//! share's grant back. Everything else about the share is tested against the fake SDK; this
//! is the one test of what livekit 0.9.4 really reports, which the fake is built to match.
//!
//! It needs Docker and the pinned `livekit/livekit-server` image (the `Image` of
//! `e2e/internal/lkit/kit.go`, pulled if missing), `curl` for LiveKit's room API and
//! `python3` to sign its tokens (the standard library only), and the ports 7880 to 7882 on
//! loopback. So it is ignored: run it with `cargo test -p conch-voice --test live_share --
//! --ignored`. No microphone, no PipeWire (the share's sound is the synthetic test source),
//! no conchd.
#![cfg(target_os = "linux")]
#![allow(clippy::unwrap_used, clippy::expect_used)]

use std::time::Duration;

use conch_voice::livekit::{LiveKit, LiveKitRoom, Subscription};
use conch_voice::sdk::{RoomHandle, SdkEvent, Transport};
use conch_voice::secrets::Scrubber;
use conch_voice::share_audio::{Link, ShareAudio, ShareRequest, ShareView};
use conch_voice::share_capture::{SyntheticSpec, synthetic_source};
use conch_voice_api::{Secret, VoiceShareAudioScope};
use tokio::sync::mpsc;
use tokio::time::Instant;

#[allow(dead_code)]
#[path = "support/livekit_server.rs"]
mod livekit_server;
use livekit_server::{ROOM, Server, URL, set_sources, token, tracks};

const IDENTITY: &str = "p1";

/// Whether the server holds the share's track.
fn server_has_the_share() -> bool {
    tracks(IDENTITY)
        .iter()
        .any(|(source, _)| source == "SCREEN_SHARE_AUDIO")
}

/// Runs the share until `done`, at most ten seconds.
async fn settle(
    share: &mut ShareAudio<LiveKitRoom>,
    link: &Link<'_, LiveKitRoom>,
    what: &str,
    done: impl Fn(&ShareAudio<LiveKitRoom>) -> bool,
) {
    let deadline = Instant::now() + Duration::from_secs(10);
    while !done(share) {
        match tokio::time::timeout_at(deadline, share.wake()).await {
            Ok(wake) => share.on_wake(wake, link),
            Err(_) => panic!("{what}: not within ten seconds"),
        }
    }
}

/// The next permission change the pump passes on, at most ten seconds away.
async fn next_permission(events: &mut mpsc::UnboundedReceiver<SdkEvent>) -> bool {
    let deadline = Instant::now() + Duration::from_secs(10);
    loop {
        match tokio::time::timeout_at(deadline, events.recv()).await {
            Ok(Some(SdkEvent::PermissionChanged { share_audio, .. })) => return share_audio,
            Ok(Some(_)) => {}
            Ok(None) | Err(_) => panic!("no permission change was passed on"),
        }
    }
}

/// Published on its owner's command; the server takes the share's grant back, which the real
/// SDK reports only as a permission change (the server drops the track, the client keeps its
/// publication); the pump passes it on saying not allowed, and the helper unpublishes the
/// track itself and says off. Given again, the pump says allowed.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
#[ignore = "needs Docker and the pinned livekit-server image, curl and python3, and the ports 7880 to 7882 on loopback"]
async fn the_real_sdk_reports_a_grant_taken_back_and_the_helper_takes_its_track_back() {
    let _server = Server::start();
    let participant = token(
        IDENTITY,
        &format!(
            r#"{{"roomJoin": true, "room": "{ROOM}", "canPublish": true, "canSubscribe": true, "canPublishSources": ["microphone", "screen_share_audio"]}}"#
        ),
    );
    let (room, mut events) = LiveKit::new(Scrubber::new())
        .connect(URL, &Secret::new(participant), &Subscription::new(None))
        .await
        .expect("joined the room");
    let spec: SyntheticSpec = "tone:440".parse().unwrap();
    let mut share: ShareAudio<LiveKitRoom> = ShareAudio::new(synthetic_source(&spec));
    let link = Link {
        connected: true,
        companion: true,
        room: Some(&room),
    };
    share.request(
        ShareRequest {
            capturing: true,
            scope: Some(VoiceShareAudioScope::SystemExcludingCall),
            application_name: Some("Conch".to_owned()),
            target: None,
        },
        &link,
    );
    settle(&mut share, &link, "on", |share| {
        share.view() == ShareView::on(1)
    })
    .await;
    let deadline = std::time::Instant::now() + Duration::from_secs(10);
    while !server_has_the_share() {
        assert!(
            std::time::Instant::now() < deadline,
            "the server never held the share's track"
        );
        std::thread::sleep(Duration::from_millis(100));
    }

    // conchd takes the share's grant back: the microphone only.
    set_sources(IDENTITY, r#""MICROPHONE""#);
    let allowed = next_permission(&mut events).await;
    assert!(!allowed, "the pump said the share is still allowed");
    share.permission_changed(allowed);
    settle(&mut share, &link, "off", |share| {
        share.view() == ShareView::OFF
    })
    .await;
    assert_eq!(
        share
            .counters()
            .open
            .load(std::sync::atomic::Ordering::SeqCst),
        0
    );
    let deadline = std::time::Instant::now() + Duration::from_secs(10);
    while server_has_the_share() {
        assert!(
            std::time::Instant::now() < deadline,
            "the server still holds the share's track"
        );
        std::thread::sleep(Duration::from_millis(100));
    }

    // Given again: the pump says so.
    set_sources(IDENTITY, r#""MICROPHONE", "SCREEN_SHARE_AUDIO""#);
    assert!(
        next_permission(&mut events).await,
        "the pump said not allowed after the re-grant"
    );

    share.leave();
    share.until_closed(Duration::from_secs(1)).await;
    room.close().await;
}
