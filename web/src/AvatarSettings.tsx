import { useId, useLayoutEffect, useRef, useState } from 'react';
import * as api from './api';
import { busyButton } from './busyButton';
import { dismissOnEscape, focusWasLost } from './pageModal';
import { Glyph } from './Icons';
import { maxImageHeaderBytes, validateImage } from './image';
import { AVATAR_MEDIA_TYPE, MAX_AVATAR_SOURCE_AXIS, MAX_AVATAR_SOURCE_PIXELS, MAX_AVATAR_UPLOAD_BYTES } from './schema/principal';
import { rejectAvatar, useAvatar } from './useAvatar';

const cropPixels = 512;
const tooLarge = 'Choose a picture no larger than 2 MiB.';
const invalid = 'This picture could not be read. Choose a PNG or JPEG.';
const refusals: ReadonlyMap<string, string> = new Map([
  ['file_too_large', tooLarge],
  ['avatar_invalid', invalid],
  ['avatar_busy', 'The server is busy processing pictures. Try again shortly.'],
  ['rate_limited', 'You changed or tried to change your picture too often. Try again later.'],
]);

interface Crop {
  readonly x: number;
  readonly y: number;
  readonly zoom: number;
}

const center: Crop = { x: 50, y: 50, zoom: 1 };

const exif = [0x45, 0x78, 0x69, 0x66, 0, 0];

// validateImage compares decoded dimensions against the unrotated JPEG header.
// Some browsers apply EXIF even with imageOrientation: 'none'. Remove EXIF
// from the bounded header of the validation copy so that check stays exact.
// Reject a JPEG if that prefix does not contain the whole header before its scan.
// The original file is still decoded with its orientation for the crop.
async function unorientedForValidation(file: File): Promise<Blob | null> {
  const header = new Uint8Array(await file.slice(0, maxImageHeaderBytes).arrayBuffer());
  if (header[0] !== 0xff || header[1] !== 0xd8) return file;
  const view = new DataView(header.buffer);
  const parts: Blob[] = [];
  let kept = 0;
  let at = 2;
  while (header[at] === 0xff) {
    const start = at;
    while (header[at] === 0xff) at++;
    const marker = header[at++];
    // The image scan starts here. Only look at the header segments.
    if (marker === 0xda || marker === 0xd9) {
      return kept === 0 ? file : new Blob([...parts, file.slice(kept)], { type: file.type });
    }
    if (marker === undefined || marker === 0) break;
    if (marker === 1 || (marker >= 0xd0 && marker <= 0xd7)) continue;
    if (at + 2 > header.length) break;
    const length = view.getUint16(at);
    const end = at + length;
    if (length < 2 || end > header.length) break;
    if (marker === 0xe1 && length >= 2 + exif.length && exif.every((byte, i) => header[at + 2 + i] === byte)) {
      parts.push(file.slice(kept, start));
      kept = end;
    }
    at = end;
  }
  return null;
}

// Draw the oriented square the person sees. The very same canvas supplies
// the PNG, so the file contains neither the unselected pixels nor metadata.
function drawCrop(canvas: HTMLCanvasElement, bitmap: ImageBitmap, crop: Crop): boolean {
  const context = canvas.getContext('2d');
  if (context === null) return false;
  const side = Math.min(bitmap.width, bitmap.height) / crop.zoom;
  const left = (bitmap.width - side) * crop.x / 100;
  const top = (bitmap.height - side) * crop.y / 100;
  context.clearRect(0, 0, cropPixels, cropPixels);
  context.drawImage(bitmap, left, top, side, side, 0, 0, cropPixels, cropPixels);
  return true;
}

function encodeCrop(canvas: HTMLCanvasElement): Promise<Blob | null> {
  return new Promise((resolve) => { canvas.toBlob(resolve, AVATAR_MEDIA_TYPE); });
}

export function AvatarSettings({ id, avatar, onChanged, onUnauthorized }: {
  readonly id: number;
  readonly avatar?: string;
  readonly onChanged: (sha256: string | null) => void;
  readonly onUnauthorized: () => void;
}) {
  const fileId = useId();
  const formatsId = useId();
  const confirmId = useId();
  const avatarUrl = useAvatar(id, avatar);
  const fileInput = useRef<HTMLInputElement>(null);
  const canvas = useRef<HTMLCanvasElement>(null);
  const removeButton = useRef<HTMLButtonElement>(null);
  const saveButton = useRef<HTMLButtonElement>(null);
  const restoreStatusFocus = useRef(false);
  const removalPrompt = useRef<HTMLDivElement>(null);
  const status = useRef<HTMLParagraphElement>(null);
  const restoreRemovalFocus = useRef(false);
  const pick = useRef(0);
  const request = useRef<AbortController | null>(null);
  const changed = useRef(onChanged);
  changed.current = onChanged;
  const [bitmap, setBitmap] = useState<ImageBitmap | null>(null);
  const [crop, setCrop] = useState(center);
  const [checking, setChecking] = useState(false);
  const [canSave, setCanSave] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const [line, setLine] = useState<{ readonly text: string; readonly refused: boolean } | null>(null);

  useLayoutEffect(() => () => {
    pick.current++;
    request.current?.abort();
  }, []);
  useLayoutEffect(() => () => { bitmap?.close(); }, [bitmap]);
  useLayoutEffect(() => {
    if (bitmap === null || canvas.current === null) return;
    try {
      setCanSave(drawCrop(canvas.current, bitmap, crop));
    } catch {
      setCanSave(false);
    }
  }, [bitmap, crop]);
  useLayoutEffect(() => {
    if (confirming && !avatar) {
      // Check where focus is while the prompt is still mounted.
      cancelRemoval();
    } else if (!confirming && restoreRemovalFocus.current) {
      restoreRemovalFocus.current = false;
      if (focusWasLost()) (removeButton.current ?? fileInput.current)?.focus();
    }
  }, [avatar, confirming]);
  useLayoutEffect(() => {
    if (!restoreStatusFocus.current) return;
    restoreStatusFocus.current = false;
    if (focusWasLost()) status.current?.focus();
  });

  function cancelRemoval() {
    restoreRemovalFocus.current = focusWasLost(removalPrompt.current);
    setConfirming(false);
  }

  function refuse(text: string) {
    setLine({ text, refused: true });
  }

  async function choose(file: File) {
    const mine = ++pick.current;
    setBitmap(null);
    setCanSave(false);
    setLine(null);
    setChecking(true);
    try {
      if (file.size > MAX_AVATAR_UPLOAD_BYTES) {
        refuse(tooLarge);
        return;
      }
      const source = await unorientedForValidation(file);
      if (mine !== pick.current) return;
      if (source === null) {
        refuse(invalid);
        return;
      }
      const image = await validateImage(source);
      if (mine !== pick.current) return;
      if (!image.ok) {
        refuse(image.failure === 'too-large' ? tooLarge : invalid);
        return;
      }
      const { width, height } = image.value;
      if (width > MAX_AVATAR_SOURCE_AXIS || height > MAX_AVATAR_SOURCE_AXIS || width * height > MAX_AVATAR_SOURCE_PIXELS) {
        refuse('Choose a picture no larger than 4,096 pixels on either side and 12 million pixels total.');
        return;
      }
      const oriented = await createImageBitmap(file, { imageOrientation: 'from-image' });
      if (mine !== pick.current) {
        oriented.close();
        return;
      }
      setCrop(center);
      setBitmap(oriented);
    } catch {
      if (mine === pick.current) refuse(invalid);
    } finally {
      if (mine === pick.current) setChecking(false);
    }
  }

  async function write(remove: boolean) {
    const preview = canvas.current;
    if (request.current !== null || (!remove && (!canSave || preview === null))) return;
    const controller = new AbortController();
    const { signal } = controller;
    const stopped = () => signal.aborted;
    request.current = controller;
    if (remove) restoreStatusFocus.current = focusWasLost(removalPrompt.current);
    setConfirming(false);
    setBusy(true);
    setLine(null);
    try {
      const bytes = remove || preview === null ? null : await encodeCrop(preview);
      if (stopped()) return;
      if (!remove && bytes === null) {
        refuse('Could not prepare this picture. Choose it again.');
        return;
      }
      const result = bytes === null ? await api.deleteAvatar(id, signal) : await api.putAvatar(id, bytes, signal);
      if (stopped()) return;
      if (result.ok) {
        if (!remove) restoreStatusFocus.current = document.activeElement === saveButton.current;
        changed.current(result.value?.sha256 ?? null);
        setBitmap(null);
        setLine({ text: remove ? 'Profile picture removed.' : 'Profile picture saved.', refused: false });
      } else if (result.outcome === 'unauthorized') {
        onUnauthorized();
      } else if (result.outcome === 'network') {
        refuse('Cannot reach the server. Try again.');
      } else if (result.outcome === 'refused') {
        refuse((result.code === undefined ? undefined : refusals.get(result.code)) ?? result.reason);
      }
    } catch {
      if (!stopped()) refuse('Could not change the picture. Try again.');
    } finally {
      if (!stopped()) {
        request.current = null;
        setBusy(false);
      }
    }
  }

  return (
    <section className="avatar-settings" aria-label="Profile picture">
      <h3>Profile picture</h3>
      <div className="avatar-picker">
        <span className="avatar" role="img" aria-label={avatar ? 'Current profile picture' : 'No profile picture'}>
          {avatarUrl !== null && avatar
            ? <img src={avatarUrl} alt="" onError={() => { rejectAvatar(id, avatar, avatarUrl); }} />
            : <Glyph name="image" />}
        </span>
        <input ref={fileInput} id={fileId} className="vh" type="file" accept="image/png,image/jpeg" aria-describedby={formatsId} disabled={busy || confirming} onChange={(event) => {
          const file = event.currentTarget.files?.[0];
          event.currentTarget.value = '';
          if (file !== undefined) void choose(file);
        }} />
        <label className="avatar-picker-label" htmlFor={fileId}>Choose picture...</label>
      </div>
      <p id={formatsId} className="hint">PNG or JPEG</p>
      {bitmap === null ? null : (
        <fieldset className="avatar-crop" disabled={confirming}>
          <legend>Crop picture</legend>
          <canvas ref={canvas} width={cropPixels} height={cropPixels} role="img" aria-label="Picture crop preview" />
          <label>Zoom<input type="range" disabled={busy} min={1} max={4} step={0.01} value={crop.zoom} onChange={(event) => { setCrop({ ...crop, zoom: event.currentTarget.valueAsNumber }); }} /></label>
          <label>Horizontal position<input type="range" disabled={busy} min={0} max={100} value={crop.x} onChange={(event) => { setCrop({ ...crop, x: event.currentTarget.valueAsNumber }); }} /></label>
          <label>Vertical position<input type="range" disabled={busy} min={0} max={100} value={crop.y} onChange={(event) => { setCrop({ ...crop, y: event.currentTarget.valueAsNumber }); }} /></label>
          {!canSave ? <p className="notice">Picture preview is unavailable in this browser.</p> : null}
          <button ref={saveButton} type="button" disabled={!canSave} {...busyButton(busy)} onClick={() => { void write(false); }}>Save picture</button>
        </fieldset>
      )}
      {confirming ? (
        <div ref={removalPrompt} role="group" aria-labelledby={confirmId} className="avatar-remove" onKeyDown={(event) => { dismissOnEscape(event, cancelRemoval); }}>
          <p id={confirmId}>Remove your profile picture?</p>
          <button type="button" onClick={() => { void write(true); }}>Yes, remove picture</button>
          <button type="button" autoFocus onClick={cancelRemoval}>Cancel</button>
        </div>
      ) : avatar ? (
        <button ref={removeButton} type="button" disabled={busy || checking} onClick={() => { setConfirming(true); }}>Remove picture</button>
      ) : null}
      <p ref={status} role="status" tabIndex={-1} className={line?.refused === true ? 'notice' : 'hint'}>{checking ? 'Checking picture…' : busy ? 'Updating picture…' : line?.text ?? ''}</p>
    </section>
  );
}
