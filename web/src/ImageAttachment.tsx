import { useCallback, useEffect, useId, useRef, useState, type KeyboardEvent } from 'react';
import { fetchFileBytes, getFileMeta } from './api';
import { platform } from './platform';
import { formatSize } from './fileSize';
import { maxImageEncodedBytes, validateImage, type ImageInfo } from './image';
import { Spoiler } from './Spoiler';
import { isSpoilerName, rememberFileName, shownName } from './spoilerFiles';

interface AttachmentView {
  // The stored name, as the server has it. A spoiler's shown name drops the
  // prefix; Download saves this one unchanged.
  readonly filename: string;
  readonly mediaType: string;
  readonly preview: { readonly url: string; readonly image: ImageInfo } | null;
  readonly note: string | null;
  readonly retryPreview?: boolean;
  // The file's size once its metadata is read. A file with a size and no note
  // is not a previewable image: it shows as a file chip (name, size, Download).
  readonly size: number | null;
  // A spoiler whose bytes have not been asked for: only its metadata is read
  // until the viewer presses Reveal.
  readonly hidden: boolean;
}

// A declared type that is plainly not an image is not fetched to be sniffed.
// An unknown or generic type still is, so an image sent by another client
// keeps its preview.
function maybeImage(mediaType: string): boolean {
  return mediaType === '' || mediaType === 'application/octet-stream' || mediaType.startsWith('image/');
}

function ignoreUnauthorized() {}

const lostFocus = () => document.activeElement === null || document.activeElement === document.body;

const attachmentUnavailable = 'Attachment unavailable. Try downloading it again.';
const downloadUnavailable = 'Download unavailable. Try again.';

function loadingView(fileId: number): AttachmentView {
  return { filename: `File ${String(fileId)}`, mediaType: '', preview: null, note: 'Loading attachment…', size: null, hidden: false };
}

// Whether the bytes are worth fetching to be shown as an image.
function previewable(view: AttachmentView): boolean {
  return view.size !== null && view.size <= maxImageEncodedBytes && maybeImage(view.mediaType);
}

function Picture({ preview, alt, onError, enlarged = false }: {
  readonly preview: NonNullable<AttachmentView['preview']>;
  readonly alt: string;
  readonly onError: () => void;
  readonly enlarged?: boolean;
}) {
  const { width, height } = preview.image;
  return (
    <span className={enlarged ? 'attachment-frame attachment-enlarged' : 'attachment-frame'}>
      {/* The empty frame scales to both CSS limits before the image has loaded. */}
      <svg aria-hidden="true" width={width} height={height} viewBox={`0 0 ${String(width)} ${String(height)}`} />
      <img src={preview.url} width={width} height={height} alt={alt} onError={onError} />
    </span>
  );
}

export function ImageAttachment({
  fileId,
  channel,
  viewer,
  onUnauthorized = ignoreUnauthorized,
  onFilename,
}: {
  readonly fileId: number;
  readonly channel: string;
  readonly viewer: number;
  readonly onUnauthorized?: () => void;
  // Told the file's name once its metadata is read, so a message whose text is
  // only that name can show it once (F26).
  readonly onFilename?: (filename: string) => void;
}) {
  const id = useId();
  const nameSink = useRef(onFilename);
  nameSink.current = onFilename;
  const generation = useRef(0);
  const objectURL = useRef<string | null>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const downloadButton = useRef<HTMLButtonElement>(null);
  const retryButton = useRef<HTMLButtonElement>(null);
  const retried = useRef(false);
  const dialog = useRef<HTMLDivElement>(null);
  const closeButton = useRef<HTMLButtonElement>(null);
  const unauthorized = useRef(onUnauthorized);
  unauthorized.current = onUnauthorized;
  const revealing = useRef(0);
  const [view, setView] = useState<AttachmentView>(() => loadingView(fileId));
  const [open, setOpen] = useState(false);
  const [downloading, setDownloading] = useState(false);
  const [downloadError, setDownloadError] = useState<'attachment' | 'viewer' | null>(null);

  const clearPreview = useCallback(() => {
    const url = objectURL.current;
    objectURL.current = null;
    if (url !== null) URL.revokeObjectURL(url);
  }, []);

  // load fetches the bytes and shows the image, or the file chip when they are
  // not a valid image. An ordinary file does it at once; a spoiler, on Reveal.
  const load = useCallback(async (own: number, base: AttachmentView) => {
    const mine = ++revealing.current;
    const stale = () => generation.current !== own || revealing.current !== mine;
    const { filename, mediaType, size } = base;
    const show = (next: Partial<AttachmentView>) => { setView({ filename, mediaType, size, preview: null, note: null, hidden: false, ...next }); };
    show({ note: 'Loading attachment…' });
    try {
      const bytes = await fetchFileBytes(fileId);
      if (stale()) return;
      if (!bytes.ok) {
        if (bytes.failure === 'unauthorized') unauthorized.current();
        show({ note: attachmentUnavailable, retryPreview: bytes.failure === 'network' });
        return;
      }
      const validated = await validateImage(bytes.value);
      if (stale()) return;
      if (!validated.ok) {
        show({});
        return;
      }
      let url: string;
      try {
        url = URL.createObjectURL(bytes.value);
      } catch {
        show({ note: 'Image preview is not available in this browser.' });
        return;
      }
      if (stale()) {
        URL.revokeObjectURL(url);
        return;
      }
      objectURL.current = url;
      show({ preview: { url, image: validated.value } });
    } catch {
      if (!stale()) show({ note: attachmentUnavailable });
    }
  }, [fileId]);

  useEffect(() => {
    const own = ++generation.current;
    revealing.current++;
    const stale = () => generation.current !== own;
    clearPreview();
    setOpen(false);
    setDownloading(false);
    setDownloadError(null);
    setView(loadingView(fileId));

    void (async () => {
      const metadata = await getFileMeta(fileId);
      if (stale()) return;
      if (!metadata.ok) {
        if (metadata.failure === 'unauthorized') unauthorized.current();
        setView({ ...loadingView(fileId), note: attachmentUnavailable });
        return;
      }
      const filename = metadata.value.filename;
      rememberFileName(fileId, filename);
      nameSink.current?.(filename);
      const size = metadata.value.size;
      const mediaType = metadata.value.media_type;
      const base: AttachmentView = { filename, mediaType, preview: null, note: null, size, hidden: false };
      if (size > maxImageEncodedBytes || !maybeImage(mediaType)) {
        // A spoiler that is only a file chip has nothing to fetch or decode;
        // it is hidden all the same, so the card reads alike.
        setView({ ...base, hidden: isSpoilerName(filename) });
        return;
      }
      // Only the metadata is read for a spoiler until the viewer reveals it.
      if (isSpoilerName(filename)) {
        setView({ ...base, hidden: true });
        return;
      }
      await load(own, base);
    })().catch(() => {
      if (!stale()) setView((current) => ({ ...current, preview: null, note: attachmentUnavailable }));
    });

    return () => {
      if (generation.current === own) generation.current++;
      revealing.current++;
      clearPreview();
    };
  }, [fileId, channel, viewer, clearPreview, load]);

  // The button that asked goes away: focus waits on Download and then goes to
  // the picture, unless the reader has moved it meanwhile.
  function retryPreview() {
    if (lostFocus() || document.activeElement === retryButton.current) downloadButton.current?.focus();
    retried.current = true;
    void load(generation.current, view);
  }

  useEffect(() => {
    if (view.preview === null || !retried.current) return;
    retried.current = false;
    if (lostFocus()) trigger.current?.focus();
  }, [view.preview]);

  function reveal() {
    setDownloadError(null);
    // A file that is not a previewable image has nothing to fetch: Reveal
    // shows its chip.
    if (!previewable(view)) setView({ ...view, hidden: false });
    else void load(generation.current, view);
  }

  function hide() {
    revealing.current++;
    clearPreview();
    setOpen(false);
    setView((current) => ({ ...current, preview: null, note: null, hidden: true, retryPreview: false }));
  }

  useEffect(() => {
    if (!open) return;
    closeButton.current?.focus();
    return () => {
      (trigger.current ?? downloadButton.current)?.focus();
    };
  }, [open]);

  function breakPreview() {
    clearPreview();
    setOpen(false);
    setView((current) => ({ ...current, preview: null, note: 'The image preview could not be displayed.' }));
  }

  async function download(where: 'attachment' | 'viewer') {
    if (downloading) return;
    const own = generation.current;
    const attempt = revealing.current;
    const retryAfterDownload = () => {
      if (view.retryPreview === true && revealing.current === attempt) retryPreview();
    };
    setDownloading(true);
    setDownloadError(null);
    // The desktop saves through main's native dialog; the bytes never come
    // back to the page and it names no path.
    const save = platform.services.saveFile;
    if (save !== undefined) {
      const saved = await save(fileId);
      if (generation.current !== own) return;
      setDownloading(false);
      if (saved === 'unauthorized') onUnauthorized();
      if (saved === 'failed' || saved === 'unauthorized') setDownloadError(where);
      if (saved === 'saved') retryAfterDownload();
      return;
    }
    const result = await fetchFileBytes(fileId);
    if (generation.current !== own) return;
    setDownloading(false);
    if (!result.ok) {
      if (result.failure === 'unauthorized') onUnauthorized();
      if (result.failure === 'unauthorized' || result.failure === 'unavailable') {
        revealing.current++;
        clearPreview();
        if (result.failure === 'unauthorized' || where === 'attachment') setOpen(false);
        setView((current) => ({ ...current, preview: null, note: attachmentUnavailable, size: null, retryPreview: false }));
      }
      setDownloadError(where);
      return;
    }
    let url: string | undefined;
    try {
      url = URL.createObjectURL(result.value);
      const anchor = document.createElement('a');
      anchor.href = url;
      anchor.download = view.filename;
      document.body.append(anchor);
      anchor.click();
      anchor.remove();
    } catch {
      setDownloadError(where);
      return;
    } finally {
      if (url !== undefined) URL.revokeObjectURL(url);
    }
    retryAfterDownload();
  }

  function onDialogKey(event: KeyboardEvent<HTMLDivElement>) {
    if (event.key === 'Escape') {
      event.preventDefault();
      setOpen(false);
      return;
    }
    if (event.key !== 'Tab') return;
    const controls = dialog.current?.querySelectorAll<HTMLButtonElement>('button:not(:disabled)');
    if (controls === undefined || controls.length === 0) return;
    const first = controls[0];
    const last = controls[controls.length - 1];
    const edge = event.shiftKey ? first : last;
    if (document.activeElement === edge || document.activeElement === event.currentTarget) {
      event.preventDefault();
      (event.shiftKey ? last : first)?.focus();
    }
  }

  const spoiler = isSpoilerName(view.filename);
  const shown = shownName(view.filename);
  const chipSize = view.preview === null && view.note === null ? view.size : null;
  const chip = chipSize !== null;
  const preview = view.preview === null && !open ? null : (
    <>
      {view.preview === null ? null : (
        <button ref={trigger} type="button" className="attachment-thumbnail" aria-label={`Enlarge ${shown}`} onClick={() => {
          setDownloadError(null);
          setOpen(true);
        }}>
          <Picture preview={view.preview} alt="" onError={breakPreview} />
        </button>
      )}
      {open ? (
        <div className="attachment-dialog-layer">
          {/* Keep focus inside until a click that began and ended on the backdrop. */}
          <div className="attachment-dialog-backdrop" onPointerDown={(event) => { event.preventDefault(); }} onClick={() => { setOpen(false); }} />
          <div
            ref={dialog}
            className="attachment-dialog"
            role="dialog"
            aria-modal="true"
            aria-labelledby={`${id}-title`}
            tabIndex={-1}
            onKeyDown={onDialogKey}
          >
            <h2 id={`${id}-title`}>{shown}</h2>
            {view.preview === null ? null : <Picture preview={view.preview} alt={shown} onError={breakPreview} enlarged />}
            <div className="actions">
              <button type="button" aria-disabled={downloading} onClick={() => { void download('viewer'); }}>
                {downloading ? 'Downloading…' : 'Download'}
              </button>
              <button ref={closeButton} type="button" onClick={() => { setOpen(false); }}>
                Close
              </button>
            </div>
            <span className="attachment-download-error" role="alert">
              {view.preview === null ? attachmentUnavailable : downloadError === 'viewer' ? downloadUnavailable : null}
            </span>
          </div>
        </div>
      ) : null}
    </>
  );
  const hiddenSpoiler = spoiler && view.hidden;
  const body = (
    <>
      {preview}
      {spoiler ? <span className="attachment-filename">{shown}</span> : <figcaption className="attachment-filename">{shown}</figcaption>}
      {chipSize === null ? null : <span className="attachment-size">{formatSize(chipSize)}</span>}
      {view.note === null || open ? null : <span className="attachment-note">{view.note}</span>}
      {view.retryPreview === true ? (
        <button ref={retryButton} type="button" aria-label={`Retry ${shown}`} onClick={() => { setDownloadError(null); retryPreview(); }}>Retry</button>
      ) : null}
    </>
  );
  // The Spoiler stays at one place in the tree through Reveal and Hide, so the
  // toggle keeps its focus. Hidden, only metadata has been read: no image, no
  // blob URL, no bytes.
  return (
    <figure className={hiddenSpoiler ? 'attachment attachment-spoiler' : view.preview !== null ? 'attachment attachment-image' : chip ? 'attachment attachment-file' : 'attachment attachment-fallback'}>
      {hiddenSpoiler ? <figcaption className="attachment-filename">{`Spoiler: ${shown}, ${view.mediaType}, ${view.size === null ? '' : formatSize(view.size)}`}</figcaption> : null}
      {spoiler ? <Spoiler block revealed={!view.hidden} onToggle={view.hidden ? reveal : hide} showText="Reveal" hideText="Hide" label={shown}>{body}</Spoiler> : body}
      {spoiler || view.preview === null ? (
        <button ref={downloadButton} type="button" className="attachment-download" disabled={downloading} onClick={() => { void download('attachment'); }}>
          {downloading ? 'Downloading…' : 'Download'}
        </button>
      ) : null}
      {open || downloadError !== 'attachment' ? null : <span className="attachment-download-error" role="alert">{downloadUnavailable}</span>}
    </figure>
  );
}
