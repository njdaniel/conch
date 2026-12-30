// An unwatched stream's tile (voice-multi-share.md §7.1, §7.6; issue #2556):
// the sharer's name with LIVE, a small live preview of
// the shared screen, and Watch stream, which opens the stream on the stage.
//
// The preview is the stream's picture alone, at its preview layer (320×180
// at 5 fps), never its sound: the tile has no audio element, and the client
// subscribes no share sound for it. It runs only while the panel's plan gives
// it one (previews.ts previewed: at most maxPreviews, none under a data saver,
// none for a publisher without a preview layer), and only while the tile can
// be seen: on screen and in a page that is not hidden. On a phone it is a
// still, taken every stillEveryMs. When it stops, its last frame is kept on a
// canvas, so the tile does not go black; without a preview, the tile is the
// still card: LIVE, the sharer and Watch stream.
import { useEffect, useRef, useState } from 'react';
import { Glyph } from '../Icons';
import type { VoiceClient } from './connection';
import { AgentVoiceMark } from '../Identity';
import type { PrincipalKind } from '../schema/principal';
import { LiveBadge, LivePublisher } from './LiveBadge';
import { stillEveryMs, stillForMs, usePreviewShown } from './previews';

// What a stream tile needs of the client.
export type PreviewClient = Pick<VoiceClient, 'previewStream' | 'attachPreview'>;

// useStillBurst is true for stillForMs out of every stillEveryMs while on: a
// phone's preview subscribes only then.
function useStillBurst(on: boolean): boolean {
  const [burst, setBurst] = useState(true);
  useEffect(() => {
    if (!on) return;
    let timer = 0;
    const start = () => {
      setBurst(true);
      timer = window.setTimeout(stop, stillForMs);
    };
    const stop = () => {
      setBurst(false);
      timer = window.setTimeout(start, stillEveryMs - stillForMs);
    };
    start();
    return () => { window.clearTimeout(timer); };
  }, [on]);
  return on && burst;
}

export function StreamPreview({ client, principal, name, kind, quality, audio = false, preview, still = false, picture = false, disabled = false, compact = false, onWatch }: {
  readonly client: PreviewClient;
  // Whose stream it is, as the panel names them.
  readonly principal: number;
  readonly name: string;
  // What conchd's record says they are, which marks an agent (#3245).
  readonly kind?: PrincipalKind | null;
  // What the sharer declared ("1080p · 30 fps"), or null: shown before
  // watching, where nothing is received yet. Once watched, the readout says
  // what arrives (issue #3127).
  readonly quality: string | null;
  // Whether the tile advertises sound available after Watch stream.
  readonly audio?: boolean;
  // Whether this tile may preview now (the panel's plan), and whether as a
  // still refreshed slowly (a phone) rather than moving.
  readonly preview: boolean;
  readonly still?: boolean;
  // Whether the preview's picture has arrived (VoiceState.previewPictures).
  readonly picture?: boolean;
  // Whether the panel can open the stream (on desktop the click can connect
  // the screen companion).
  readonly disabled?: boolean;
  readonly compact?: boolean;
  readonly onWatch: () => void;
}) {
  const tile = useRef<HTMLElement>(null);
  const video = useRef<HTMLVideoElement>(null);
  const canvas = useRef<HTMLCanvasElement>(null);
  const shown = usePreviewShown(tile);
  const burst = useStillBurst(preview && shown && still);
  const flowing = preview && shown && (!still || burst);
  // Whether the canvas holds a frame kept from an earlier run.
  const [kept, setKept] = useState(false);

  useEffect(() => {
    if (!flowing) return;
    if (!client.previewStream(principal, true)) return;
    const el = video.current;
    client.attachPreview(principal, el);
    return () => {
      keepFrame(el, canvas.current, () => { setKept(true); });
      client.attachPreview(principal, null);
      client.previewStream(principal, false);
    };
  }, [client, principal, flowing]);

  const frame = preview ? (
    <div className="share-frame preview-frame">
      <canvas ref={canvas} className={kept ? undefined : 'empty'} aria-hidden="true" />
      <video ref={video} aria-label={`Preview of ${name}'s screen`} playsInline autoPlay muted />
      {picture || kept ? null : <p className="hint">Starting preview</p>}
    </div>
  ) : null;

  return (
    <section ref={tile} aria-label={`${name}'s stream`} className={`share-view stream-tile${preview ? ' previewing' : ''}`}>
      {compact ? <><LiveBadge /><AgentVoiceMark kind={kind} /></> : (
        <p className="share-title">
          <Glyph name="screen" />
          <span className="share-words"><LivePublisher name={name} />{quality === null ? null : <> · {quality}</>}{audio ? ' · with sound' : ''}</span>
          <AgentVoiceMark kind={kind} />
        </p>
      )}
      {frame}
      <div className="share-controls">
        <button type="button" className="primary watch-stream" disabled={disabled} onClick={onWatch}>Watch stream</button>
      </div>
    </section>
  );
}

// keepFrame copies the picture showing now onto the canvas, so that a
// preview that stops (off screen, the page hidden, a phone between stills)
// keeps its last frame. A picture not yet decoded leaves the canvas as it was.
function keepFrame(video: HTMLVideoElement | null, canvas: HTMLCanvasElement | null, kept: () => void): void {
  if (video === null || canvas === null || video.videoWidth === 0 || video.videoHeight === 0) return;
  const ctx = canvas.getContext('2d');
  if (ctx === null) return;
  canvas.width = video.videoWidth;
  canvas.height = video.videoHeight;
  ctx.drawImage(video, 0, 0);
  kept();
}
