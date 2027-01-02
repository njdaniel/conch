import { createContext, useContext, useEffect, useId, useLayoutEffect, useRef, useState, type DragEvent, type KeyboardEvent, type ReactNode } from 'react';
import { EmojiPicker } from './EmojiPicker';
import { closedShortcodeAt, completeShortcode, completionAt, emojiNow, exactEmoji, insertAt, loadEmoji, type Emoji, type EmojiIndex } from './emoji/emoji';
import { Glyph } from './Icons';
import { ariaShortcut, matchesShortcut, messageShortcuts, type ShortcutRow } from './KeyboardShortcuts';
import { formatSize, isPreviewType, uploadRefusalLine } from './fileSize';
import { formatText, type FormatKind } from './formatting';
import { completeMention, mentionAt } from './mention';
import { validateImage } from './image';
import { canSpoilerName, storedName } from './spoilerFiles';
import type { Audience } from './schema/message';
import { audienceScope, maxDraftAttachments, type DraftAttachment, type NewDraftAttachment } from './state/attachments';
import type { Target, TargetAction } from './state/drafts';
import type { Person } from './useLiveChannel';

// The text the TUI shows after the first whisper.
export const whisperNotice = 'note: whispers are recorded in the audit log';

// What the composer says while the connection is being made again.
export const pausedText = 'Sending is paused until the server is back. Your draft is kept.';
const pausedId = 'composer-paused';
// What a box says once Send was asked for in the break (issue #3811): the text
// is still in it, and it doesn't go by itself later.
export const heldText = 'Not sent yet.';
export const heldOverText = 'The server is back. Your message is not sent yet: send it again.';

export interface HeldSend {
  // How often Send was asked for and held back with this text; 0 is never.
  readonly count: number;
  readonly hold: () => void;
  // It goes now: a text with files stays in the box until they are uploaded.
  readonly forget: () => void;
}

// useHeldSend remembers that Send was asked for in a break, for as long as the
// text is the one it was asked for. `scope` names what the text is written to.
export function useHeldSend(draft: string, scope: string): HeldSend {
  const [held, setHeld] = useState<{ readonly count: number; readonly draft: string; readonly scope: string } | null>(null);
  const current = held !== null && held.draft === draft && held.scope === scope;
  // Forgotten, not hidden: the same text typed again later was not held.
  useEffect(() => {
    if (held !== null && !current) setHeld(null);
  }, [held, current]);
  const count = current ? held.count : 0;
  return { count, hold: () => { setHeld({ count: count + 1, draft, scope }); }, forget: () => { setHeld(null); } };
}

// PausedLine is the line under a box while sending waits. A held send makes it
// an alert, new each time, so that a screen reader says it after every Enter;
// it stays after the break until the text is sent or changed.
export function PausedLine({ id, paused, text, held }: { readonly id: string; readonly paused: boolean; readonly text: string; readonly held: number }) {
  if (held > 0) return <p key={held} id={id} role="alert" className="hint">{paused ? `${heldText} ${text}` : heldOverText}</p>;
  return paused ? <p id={id} className="hint">{text}</p> : null;
}

export function sendOnEnter(event: KeyboardEvent, paused: boolean, held: HeldSend, submit: () => void) {
  if (event.key !== messageShortcuts.send.shortcut.key || event.shiftKey || event.nativeEvent.isComposing) return;
  event.preventDefault();
  // A key held down asks once, also when the break ends under it.
  if (event.repeat && (paused || held.count > 0)) return;
  submit();
}

export function useComposerFiles(accept: ((files: readonly File[]) => void | Promise<void>) | null, scope = '') {
  const [refused, setRefused] = useState<string | null>(null);
  function add(files: readonly File[]) {
    if (files.length === 0) return;
    setRefused(accept === null ? scope : null);
    return accept?.(files);
  }
  return {
    add,
    error: refused === scope ? 'Wait for the server to connect, then add the file again.' : null,
    drop: {
      onDragOver(event: DragEvent<HTMLElement>) {
        if (event.dataTransfer.types.includes('Files')) event.preventDefault();
      },
      onDrop(event: DragEvent<HTMLElement>) {
        const files = Array.from(event.dataTransfer.files);
        if (files.length === 0) return;
        event.preventDefault();
        void add(files);
      },
    },
  };
}

const channelValue = 'channel';
const whisperValue = 'whisper';
const netValue = (id: number) => `net:${String(id)}`;

export interface ComposerAttachmentContextValue {
  readonly attachments: readonly DraftAttachment[];
  readonly add: (files: readonly NewDraftAttachment[]) => void;
  readonly remove: (clientId: number) => void;
  readonly spoiler: (clientId: number, spoiler: boolean) => void;
  readonly cancel: (clientId: number) => void;
  readonly retry: (clientId: number) => void;
  // The draft's images are about to change (issue #1066): said before any
  // image is checked, so a send already on its way can no longer take this
  // draft for its own.
  readonly editing: () => void;
}

const noAttachments: ComposerAttachmentContextValue = {
  attachments: [],
  add: () => undefined,
  remove: () => undefined,
  spoiler: () => undefined,
  cancel: () => undefined,
  retry: () => undefined,
  editing: () => undefined,
};
const ComposerAttachmentContext = createContext<ComposerAttachmentContextValue>(noAttachments);

// App owns the bytes and upload lifecycle. The context keeps Conversation's
// existing public props unchanged while Composer remains its child.
export function ComposerAttachmentProvider({ value, children }: { readonly value: ComposerAttachmentContextValue; readonly children: ReactNode }) {
  return <ComposerAttachmentContext.Provider value={value}>{children}</ComposerAttachmentContext.Provider>;
}

function DraftPreview({ attachment, busy, waiting, onSpoiler, onRemove, onCancel, onRetry }: {
  readonly attachment: DraftAttachment;
  readonly busy: boolean;
  readonly waiting: boolean;
  readonly onSpoiler: (spoiler: boolean) => void;
  readonly onRemove: () => void;
  readonly onCancel: () => void;
  readonly onRetry: () => void;
}) {
  const [url, setUrl] = useState<string | null>(null);
  const [broken, setBroken] = useState(false);
  const image = isPreviewType(attachment.mediaType);
  const reasonId = useId();
  // The stored name is fixed once the upload has begun: the mark is disabled
  // with a reason rather than re-uploading the file.
  // A send in progress has frozen every file in it, queued ones too.
  const tooLong = !attachment.spoiler && !canSpoilerName(attachment.filename);
  const reason = busy || attachment.sealed === true || attachment.status === 'uploading' || attachment.status === 'ready'
    ? 'Already uploading or uploaded; remove it and add it again to change this.'
    : tooLong
      ? 'This file name is too long to mark as a spoiler.'
      : null;
  const locked = reason !== null;
  useEffect(() => {
    if (!image) return;
    const made = URL.createObjectURL(attachment.bytes);
    setUrl(made);
    return () => {
      URL.revokeObjectURL(made);
    };
  }, [attachment.bytes, image]);

  const error = attachment.retryAt !== undefined && !waiting
    ? uploadRefusalLine(attachment.filename, 'rate_limited', '', 0)
    : attachment.error ?? 'Upload failed. Try again.';
  return (
    <li className="draft-attachment">
      {!image ? <span className="draft-image-fallback" aria-hidden="true">File</span> : url !== null && !broken ? <img src={url} alt="" onError={() => { setBroken(true); }} /> : <span className="draft-image-fallback" aria-hidden="true">Image</span>}
      <span className="draft-attachment-name">{attachment.filename}</span>
      {image ? null : <span className="hint draft-attachment-size">{formatSize(attachment.size)}</span>}
      {attachment.status === 'uploading' ? (
        <>
          <progress aria-label={`Uploading ${attachment.filename}`} />
          <span className="hint">Uploading…</span>
          <button type="button" onClick={onCancel} aria-label={`Cancel upload of ${attachment.filename}`}>Cancel</button>
        </>
      ) : null}
      {attachment.status === 'failed' || attachment.status === 'cancelled' ? (
        <>
          {attachment.status === 'failed' ? <span role="alert" className="draft-attachment-error">{error}</span> : <span className="hint">Upload cancelled.</span>}
          {waiting ? null : <button type="button" onClick={onRetry} aria-label={`Retry upload of ${attachment.filename}`}>Retry</button>}
        </>
      ) : null}
      <button
        type="button"
        className="draft-spoiler"
        aria-pressed={attachment.spoiler}
        aria-label={`Mark ${attachment.filename} as spoiler`}
        disabled={locked}
        {...(locked ? { 'aria-describedby': reasonId } : {})}
        onClick={() => { onSpoiler(!attachment.spoiler); }}
      >
        Mark as spoiler
      </button>
      {locked ? <span id={reasonId} className="hint">{reason}</span> : null}
      <button type="button" onClick={onRemove} disabled={busy} aria-label={`Remove ${attachment.filename}`}>Remove</button>
    </li>
  );
}

export const formattingControls: readonly (ShortcutRow & { readonly kind: FormatKind; readonly visible: ReactNode })[] = [
  { kind: 'bold', label: 'Bold', visible: <strong>B</strong>, shortcut: { primary: true, key: 'B' } },
  { kind: 'italic', label: 'Italic', visible: <em>I</em>, shortcut: { primary: true, key: 'I' } },
  { kind: 'strike', label: 'Strikethrough', visible: <s>S</s>, shortcut: { primary: true, shift: true, key: 'X' } },
  { kind: 'code', label: 'Inline code', visible: <code>{'</>'}</code>, shortcut: { primary: true, key: 'E' } },
  { kind: 'codeBlock', label: 'Code block', visible: 'Code' },
  { kind: 'quote', label: 'Quote', visible: '>' },
  { kind: 'spoiler', label: 'Spoiler', visible: 'Spoiler' },
];

// The formatting toggle and toolbar beside a text box: the channel composer
// always shows the one button (Aa) that opens the toolbar above the bar; the
// thread's reply box shows the whole toolbar where there is room (the CSS
// decides by the width of the nearest `composer` container). Shared by both.
export function FormatBar({ editable, onFormat, onClosed, label = 'Formatting' }: {
  readonly editable: boolean;
  readonly onFormat: (kind: FormatKind) => void;
  // The toolbar was closed with Escape from inside it: put focus back in the box.
  readonly onClosed: () => void;
  readonly label?: string;
}) {
  const buttons = useRef<(HTMLButtonElement | null)[]>([]);
  const [focus, setFocus] = useState(0);
  const [open, setOpen] = useState(false);
  const toolbarId = useId();
  return (
    <>
      <button type="button" className="format-toggle" aria-label={label} aria-expanded={open} aria-controls={toolbarId} disabled={!editable} onClick={() => { setOpen(!open); }} onKeyDown={(event) => { if (event.key === 'Escape' && open) { event.preventDefault(); setOpen(false); } }}>
        <span aria-hidden="true">Aa</span>
      </button>
      <div id={toolbarId} className={open ? 'composer-formatting open' : 'composer-formatting'} role="toolbar" aria-label={label} onKeyDown={(event) => { if (event.key === 'Escape' && open) { event.preventDefault(); setOpen(false); onClosed(); } }}>
        {formattingControls.map((control, index) => (
          <button
            key={control.kind}
            ref={(node) => { buttons.current[index] = node; }}
            type="button"
            aria-label={control.label}
            aria-keyshortcuts={control.shortcut === undefined ? undefined : ariaShortcut(control.shortcut)}
            tabIndex={index === focus ? 0 : -1}
            disabled={!editable}
            onFocus={() => { setFocus(index); }}
            onMouseDown={(event) => { event.preventDefault(); }}
            onClick={() => { setOpen(false); onFormat(control.kind); }}
            onKeyDown={(event) => {
              const last = formattingControls.length - 1;
              const next = event.key === 'ArrowRight' ? (index + 1) % formattingControls.length : event.key === 'ArrowLeft' ? (index + last) % formattingControls.length : event.key === 'Home' ? 0 : event.key === 'End' ? last : null;
              if (next === null) return;
              event.preventDefault();
              setFocus(next);
              buttons.current[next]?.focus();
            }}
          >
            <span aria-hidden="true">{control.visible}</span>
          </button>
        ))}
      </div>
    </>
  );
}

// audienceOf is who a target's message goes to: undefined is the whole channel,
// and a whisper with nobody chosen yet is a whisper to nobody, never the
// channel. The send and the typing signal (issue #1829) both read it, so the
// signal goes to the message's audience.
export function audienceOf(target: Target): Audience | undefined {
  if (target.whisper !== null) return { kind: 'principals', principal_ids: [...target.whisper] };
  if (target.net !== null) return { kind: 'net', net_id: target.net };
  return undefined;
}

// The composer: who the message goes to, the box to write in, and Send. The
// audience is the server's to allow; this offers what the viewer can see.
// When an inline thread is open, the label distinguishes the two boxes.
export function Composer({
  channel,
  threadOpen = false,
  target,
  nets,
  monitored,
  people,
  viewer,
  draft,
  enabled,
  paused,
  onDraft,
  onTarget,
  onSend,
  onEditLast,
  atBottom,
}: {
  readonly channel: string;
  readonly threadOpen?: boolean;
  readonly target: Target;
  readonly nets: ReadonlyMap<number, string>;
  readonly monitored: ReadonlySet<number>;
  readonly people: ReadonlyMap<number, Person>;
  readonly viewer: number;
  readonly draft: string;
  // Whether the box may be written in; the composer is off otherwise.
  readonly enabled: boolean;
  // Whether the connection was open and is being made again: writing goes on,
  // sending waits, and the composer says so (UX-05, UX-07, issue #3811). Not
  // at the first load.
  readonly paused: boolean;
  readonly onDraft: (text: string) => void;
  readonly onTarget: (action: TargetAction) => void;
  readonly onSend: (body: string, audience: Audience | undefined, attachments?: readonly DraftAttachment[]) => void;
  // True when an editor opened; otherwise leave the key to the textarea.
  readonly onEditLast?: (composer: HTMLTextAreaElement) => boolean;
  // Called when a send starts, so the log follows the new message.
  readonly atBottom: () => void;
}) {
  const select = useRef<HTMLSelectElement>(null);
  const picker = useRef<HTMLInputElement>(null);
  const textarea = useRef<HTMLTextAreaElement>(null);
  const emojiButton = useRef<HTMLButtonElement>(null);
  const [emojiOpen, setEmojiOpen] = useState(false);
  const [caret, setCaret] = useState(0);
  const [suggestion, setSuggestion] = useState(0);
  const [dismissed, setDismissed] = useState<string | null>(null);
  const [emojiIndex, setEmojiIndex] = useState<EmojiIndex | null>(null);
  // Where the caret goes once a chosen emoji is in the draft.
  const caretAfter = useRef<number | null>(null);
  const selectionAfter = useRef<{ readonly start: number; readonly end: number } | null>(null);
  // The last `:name:` swap, until anything else changes the draft: what Backspace
  // right after it puts back.
  // Whether an input method is composing: nothing is swapped while it is.
  const composing = useRef(false);
  const swapped = useRef<{ readonly text: string; readonly caret: number; readonly original: string; readonly originalCaret: number } | null>(null);
  // Counted on each insertion, so the caret and focus are put back even when
  // the text did not change (an emoji replaced by itself).
  const [insertions, setInsertions] = useState(0);
  const fileDraft = useContext(ComposerAttachmentContext);
  const attachments = fileDraft.attachments;
  const [retryClock, setRetryClock] = useState(0);
  // The page's own clock: a computer clock that is set back must not stretch the wait.
  const now = Math.max(performance.now(), retryClock);
  const nextRetry = attachments.reduce((next, { retryAt }) =>
    retryAt !== undefined && retryAt > now ? Math.min(next, retryAt) : next, Infinity);
  useEffect(() => {
    if (nextRetry === Infinity) return;
    const timer = window.setTimeout(() => { setRetryClock(nextRetry); }, Math.max(0, nextRetry - performance.now()));
    return () => { window.clearTimeout(timer); };
  }, [nextRetry]);
  const [inputError, setInputError] = useState<string | null>(null);
  const [sending, setSending] = useState(false);
  const validationGeneration = useRef(0);
  const whispering = target.whisper !== null;
  const chosen = target.whisper ?? [];

  // Nets the viewer may transmit to. The one chosen stays on the list even if
  // it is not (yet) known, so a send never quietly widens to the channel.
  const choices = [...nets].filter(([id]) => !monitored.has(id) || id === target.net);
  if (target.net !== null && !nets.has(target.net)) choices.push([target.net, `#${String(target.net)}`]);

  const others = [...people].filter(([id]) => id !== viewer).sort((a, b) => a[1].name.localeCompare(b[1].name));
  const names = chosen.map((id) => people.get(id)?.name ?? `#${String(id)}`);
  const netName = target.net === null ? '' : (nets.get(target.net) ?? `#${String(target.net)}`);

  const label = whispering
    ? names.length > 0
      ? `Whisper to ${names.join(', ')}`
      : 'Whisper to…'
    : target.net !== null
      ? `Message net ${netName}`
      : `Message #${channel}`;

  const value = whispering ? whisperValue : target.net !== null ? netValue(target.net) : channelValue;

  const audience = () => audienceOf(target);

  const scope = `${channel}/${audienceScope(audience())}`;
  const scopeNow = useRef(scope);
  scopeNow.current = scope;
  useEffect(() => {
    setInputError(null);
    setSending(false);
  }, [scope]);
  useEffect(() => {
    if (attachments.length === 0 || attachments.some((a) => a.status === 'failed' || a.status === 'cancelled')) setSending(false);
  }, [attachments]);
  useEffect(() => () => {
    validationGeneration.current++;
  }, []);

  // The files are part of what is held: a file added or taken away is a change.
  const held = useHeldSend(draft, `${scope}/${attachments.map((a) => String(a.clientId)).join(',')}`);

  const uploading = attachments.some((a) => a.status === 'uploading');
  const busy = sending || uploading;
  // The draft may be edited: the box is not read-only. An emoji is an edit, so
  // neither the picker nor the suggestions work (or stay open) when it is.
  const editable = enabled && !busy;
  useEffect(() => {
    if (!editable) setEmojiOpen(false);
  }, [editable]);

  // `:short` at the caret opens the suggestions. The catalog is fetched only
  // once something has been typed that could use it.
  const completion = editable && !emojiOpen ? completionAt(draft, caret) : null;
  const completionKey = completion === null ? null : `${String(completion.start)}:${completion.query}`;
  useEffect(() => {
    if (completionKey === null || emojiIndex !== null) return;
    let live = true;
    loadEmoji().then((index) => { if (live) setEmojiIndex(index); }, () => undefined);
    return () => { live = false; };
  }, [completionKey, emojiIndex]);
  const suggestions: readonly Emoji[] = completion !== null && emojiIndex !== null ? completeShortcode(emojiIndex, completion.query) : [];
  const suggesting = completion !== null && suggestions.length > 0 && dismissed !== completionKey;
  const activeSuggestion = Math.min(suggestion, Math.max(0, suggestions.length - 1));
  const optionId = (i: number) => `composer-emoji-option-${String(i)}`;
  // `@pre` at the caret offers this channel's members (not the viewer to
  // themselves). One popup at a time: a `:short` wins.
  const naming = editable && !emojiOpen && completion === null ? mentionAt(draft, caret) : null;
  const namingKey = naming === null ? null : `@${String(naming.start)}:${naming.query}`;
  const candidates = naming === null ? [] : completeMention(others.map(([, person]) => person.name), naming.query);
  const mentioning = naming !== null && candidates.length > 0 && dismissed !== namingKey;
  const activeCandidate = Math.min(suggestion, Math.max(0, candidates.length - 1));
  const mentionId = (i: number) => `composer-mention-option-${String(i)}`;
  const popup = mentioning ? 'composer-mention-list' : suggesting ? 'composer-emoji-list' : undefined;
  const activeOption = mentioning ? mentionId(activeCandidate) : suggesting ? optionId(activeSuggestion) : undefined;
  // The Backspace undo holds only while the draft is what the swap left: any
  // other change (the picker, a completion, a mention, a send, a draft set from
  // outside) drops it.
  useEffect(() => {
    if (swapped.current !== null && swapped.current.text !== draft) swapped.current = null;
  }, [draft]);
  useLayoutEffect(() => {
    const box = textarea.current;
    const range = selectionAfter.current;
    if (range !== null && box !== null) {
      selectionAfter.current = null;
      box.focus();
      box.setSelectionRange(range.start, range.end);
      setCaret(range.end);
      return;
    }
    const at = caretAfter.current;
    if (at === null || box === null) return;
    caretAfter.current = null;
    box.focus();
    box.setSelectionRange(at, at);
    setCaret(at);
  }, [insertions]);

  function applyFormatting(kind: FormatKind): void {
    if (!editable) return;
    const box = textarea.current;
    const done = formatText(draft, box?.selectionStart ?? draft.length, box?.selectionEnd ?? draft.length, kind);
    swapped.current = null;
    selectionAfter.current = { start: done.start, end: done.end };
    setSuggestion(0);
    onDraft(done.text);
    setInsertions((n) => n + 1);
  }

  // Put an emoji where the selection is (or in place of the typed `:short`).
  function insertEmoji(key: string, from: number, to: number): void {
    if (!editable) return;
    swapped.current = null;
    const done = insertAt(draft, from, to, key);
    caretAfter.current = done.caret;
    setSuggestion(0);
    onDraft(done.text);
    setInsertions((n) => n + 1);
  }
  function insertMention(name: string, from: number, to: number): void {
    if (!editable) return;
    swapped.current = null;
    const done = insertAt(draft, from, to, `@${name} `);
    caretAfter.current = done.caret;
    setSuggestion(0);
    onDraft(done.text);
    setInsertions((n) => n + 1);
  }
  function pickEmoji(emoji: Emoji): void {
    const box = textarea.current;
    setEmojiOpen(false);
    insertEmoji(emoji.key, box?.selectionStart ?? draft.length, box?.selectionEnd ?? draft.length);
  }
  function closePicker(): void {
    setEmojiOpen(false);
    emojiButton.current?.focus();
  }

  const complete = enabled && !busy && (draft.trim() !== '' || attachments.length > 0) && (!whispering || chosen.length > 0);
  const canSend = complete && !paused && nextRetry === Infinity;

  function submit() {
    if (complete && paused) held.hold();
    if (!canSend) return;
    held.forget();
    atBottom();
    const body = draft.trim() === '' && attachments.length > 0 ? attachments.map(storedName).join(', ') : draft;
    if (attachments.length > 0) setSending(true);
    onSend(body, audience(), attachments);
  }

  function key(event: KeyboardEvent) {
    const composingNow = event.nativeEvent.isComposing || composing.current;
    if (editable && !composingNow) {
      const formatting = formattingControls.find(({ shortcut }) => shortcut !== undefined && matchesShortcut(event, shortcut));
      if (formatting !== undefined) {
        event.preventDefault();
        applyFormatting(formatting.kind);
        return;
      }
    }
    // Enter sends, Shift+Enter adds a line; Enter while composing (an input
    // method choosing a character) is not a send.
    sendOnEnter(event, paused, held, submit);
  }

  function choose(next: string) {
    if (next === channelValue) onTarget({ type: 'channel', channel });
    else if (next === whisperValue) onTarget({ type: 'whisper', channel });
    else {
      const id = Number(next.slice('net:'.length));
      if (Number.isInteger(id)) onTarget({ type: 'net', channel, net: id });
    }
  }

  async function addFiles(incoming: readonly File[]): Promise<void> {
    if (busy) return;
    fileDraft.editing();
    const generation = ++validationGeneration.current;
    const frozenScope = scope;
    const slots = Math.max(0, maxDraftAttachments - attachments.length);
    const accepted = incoming.slice(0, slots);
    const countError = incoming.length > slots ? `Only ${String(maxDraftAttachments)} files can be attached to one message.` : null;
    if (accepted.length === 0) {
      setInputError(countError);
      return;
    }
    const checked = await Promise.all(accepted.map(async (file) => ({ file, result: await validateImage(file) })));
    if (generation !== validationGeneration.current || scopeNow.current !== frozenScope) return;
    // A PNG or JPEG that passes the sniff is an image, with a preview. Any
    // other file, and an image that fails the sniff, goes as a plain file.
    const valid: NewDraftAttachment[] = checked.map(({ file, result }) => {
      if (result.ok) {
        return {
          filename: file.name === '' ? `image.${result.value.format === 'png' ? 'png' : 'jpg'}` : file.name,
          mediaType: result.value.format === 'png' ? 'image/png' : 'image/jpeg',
          bytes: file,
        };
      }
      return {
        filename: file.name === '' ? 'file' : file.name,
        mediaType: isPreviewType(file.type) || file.type === '' ? 'application/octet-stream' : file.type,
        bytes: file,
      };
    });
    const errors: string[] = countError === null ? [] : [countError];
    if (valid.length > 0) fileDraft.add(valid);
    setInputError(errors.length === 0 ? null : errors.join(' '));
  }

  const files = useComposerFiles(enabled ? addFiles : null, scope);
  const fileError = files.error ?? inputError;

  function paste(event: React.ClipboardEvent<HTMLTextAreaElement>): void {
    const incoming = Array.from(event.clipboardData.files);
    if (incoming.length === 0) return;
    event.preventDefault();
    void files.add(incoming);
  }

  return (
    <form
      className={value === channelValue ? 'composer' : 'composer narrowed'}
      aria-label="Message composer"
     
      data-shortcut-region="field"
      {...files.drop}
      onSubmit={(event) => {
        event.preventDefault();
        submit();
      }}
    >
      {whispering ? (
        <fieldset
          className="whisper-picker"
          disabled={busy}
          onKeyDown={(event) => {
            if (event.key !== 'Escape') return;
            event.preventDefault();
            event.stopPropagation();
            onTarget({ type: 'closePicker', channel });
            select.current?.focus();
          }}
        >
          <legend>Whisper to</legend>
          {others.length === 0 ? <p className="hint">Nobody else in this channel to whisper to</p> : null}
          {others.map(([id, person]) => (
            <label key={id} className="whisper-person">
              <input
                type="checkbox"
                checked={chosen.includes(id)}
                onChange={() => {
                  onTarget({ type: 'toggle', channel, principal: id });
                }}
              />{' '}
              {person.name}
              {person.kind === 'agent' ? ' [agent]' : ''}
            </label>
          ))}
        </fieldset>
      ) : null}
      {attachments.length > 0 ? (
        <ul className="draft-attachments" aria-label="Files to send" aria-busy={uploading}>
          {attachments.map((attachment) => (
            <DraftPreview
              key={attachment.clientId}
              attachment={attachment}
              busy={busy}
              waiting={(attachment.retryAt ?? 0) > now}
              onSpoiler={(spoiler) => { fileDraft.spoiler(attachment.clientId, spoiler); }}
              onRemove={() => { fileDraft.remove(attachment.clientId); }}
              onCancel={() => { fileDraft.cancel(attachment.clientId); }}
              onRetry={() => { fileDraft.retry(attachment.clientId); }}
            />
          ))}
        </ul>
      ) : null}
      {fileError === null ? null : <p role="alert" className="notice">{fileError}</p>}
      {emojiOpen && editable ? <EmojiPicker onPick={pickEmoji} onClose={closePicker} /> : null}
      {suggesting ? (
        <ul id="composer-emoji-list" className="emoji-suggestions" role="listbox" aria-label="Emoji suggestions">
          {suggestions.map((e, i) => (
            <li
              key={e.key}
              id={optionId(i)}
              role="option"
              aria-selected={i === activeSuggestion}
              onMouseDown={(event) => { event.preventDefault(); }}
              onClick={() => { insertEmoji(e.key, completion.start, caret); }}
            >
              <span aria-hidden="true">{e.key}</span> :{e.shortcode}:
            </li>
          ))}
        </ul>
      ) : null}
      {mentioning ? (
        <ul id="composer-mention-list" className="emoji-suggestions" role="listbox" aria-label="Mention suggestions">
          {candidates.map((name, i) => (
            <li
              key={name}
              id={mentionId(i)}
              role="option"
              aria-selected={i === activeCandidate}
              onMouseDown={(event) => { event.preventDefault(); }}
              onClick={() => { insertMention(name, naming.start, caret); }}
            >
              @{name}
            </li>
          ))}
        </ul>
      ) : null}
      <div className={paused ? 'composer-box paused' : 'composer-box'}>
      <input
        ref={picker}
        type="file"
        multiple
        className="image-file-input"
        aria-label="Choose files"
        tabIndex={-1}
        onChange={(event) => {
          const input = event.currentTarget;
          const incoming = Array.from(input.files ?? []);
          void Promise.resolve(files.add(incoming)).finally(() => {
            input.value = '';
          });
        }}
      />
      <button type="button" className="attach-image" aria-label="Attach" disabled={!enabled || busy} onClick={() => { picker.current?.click(); }}>
        <Glyph name="image" />
        <span className="label">Attach</span>
      </button>
      <span className="audience-chip">
        <label htmlFor="composer-to">To:</label>
        <select
          id="composer-to"
          ref={select}
          value={value}
          disabled={!enabled || busy}
          aria-describedby={paused ? pausedId : undefined}
          onChange={(event) => {
            choose(event.target.value);
          }}
        >
          <option value={channelValue}>#{channel}</option>
          {choices.map(([id, name]) => (
            <option key={id} value={netValue(id)}>
              net {name}
            </option>
          ))}
          <option value={whisperValue}>Whisper to…</option>
        </select>
      </span>
      <label htmlFor="composer-text" className="composer-label">
        {threadOpen ? `${label} (outside the thread)` : label}
      </label>
      <textarea
        id="composer-text"
        data-shortcut-focus=""
        ref={textarea}
        rows={1}
        placeholder={threadOpen ? `${label} (outside the thread)` : label}
        value={draft}
        disabled={!enabled}
        readOnly={busy}
        aria-describedby={paused ? pausedId : undefined}
        aria-autocomplete="list"
        aria-controls={popup}
        aria-activedescendant={activeOption}
        onChange={(event) => {
          const value = event.target.value;
          const at = event.target.selectionStart;
          swapped.current = null;
          setSuggestion(0);
          // Typing the closing colon of a known `:name:` swaps it for the emoji.
          // Only typing: a paste, a drop or a composition is left as it came.
          const native = event.nativeEvent as Partial<InputEvent>;
          const closed = editable && native.inputType === 'insertText' && native.data === ':' && native.isComposing !== true && !composing.current ? closedShortcodeAt(value, at) : null;
          const index = closed === null ? null : emojiNow();
          const found = closed === null || index === null ? null : exactEmoji(index, closed.name);
          if (closed !== null && found !== null) {
            const done = insertAt(value, closed.start, at, found.key);
            swapped.current = { text: done.text, caret: done.caret, original: value, originalCaret: at };
            caretAfter.current = done.caret;
            onDraft(done.text);
            setInsertions((n) => n + 1);
            return;
          }
          setCaret(at);
          onDraft(value);
        }}
        onCompositionStart={() => { composing.current = true; }}
        onCompositionEnd={() => { composing.current = false; }}
        onSelect={(event) => { setCaret(event.currentTarget.selectionStart); }}
        onPaste={paste}
        onKeyDown={(event) => {
          // One Backspace right after a swap gives back the `:name:` as typed.
          const back = swapped.current;
          if (back !== null && editable && event.key === 'Backspace' && !event.shiftKey && !event.ctrlKey && !event.altKey && !event.metaKey && !event.nativeEvent.isComposing) {
            const box = event.currentTarget;
            if (draft === back.text && box.selectionStart === back.caret && box.selectionEnd === back.caret) {
              event.preventDefault();
              swapped.current = null;
              caretAfter.current = back.originalCaret;
              onDraft(back.original);
              setInsertions((n) => n + 1);
              return;
            }
          }
          if (mentioning && !event.nativeEvent.isComposing) {
            const n = candidates.length;
            if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
              event.preventDefault();
              setSuggestion((activeCandidate + (event.key === 'ArrowDown' ? 1 : n - 1)) % n);
              return;
            }
            if ((event.key === 'Enter' || event.key === 'Tab') && !event.shiftKey && !event.ctrlKey && !event.altKey && !event.metaKey) {
              event.preventDefault();
              const name = candidates[activeCandidate];
              if (name !== undefined) insertMention(name, naming.start, caret);
              return;
            }
            if (event.key === 'Escape') {
              event.preventDefault();
              setDismissed(namingKey);
              return;
            }
          }
          if (suggesting && !event.nativeEvent.isComposing) {
            const n = suggestions.length;
            if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
              event.preventDefault();
              setSuggestion((activeSuggestion + (event.key === 'ArrowDown' ? 1 : n - 1)) % n);
              return;
            }
            if ((event.key === 'Enter' || event.key === 'Tab') && !event.shiftKey && !event.ctrlKey && !event.altKey && !event.metaKey) {
              event.preventDefault();
              const chosen = suggestions[activeSuggestion];
              if (chosen !== undefined) insertEmoji(chosen.key, completion.start, caret);
              return;
            }
            if (event.key === 'Escape') {
              event.preventDefault();
              setDismissed(completionKey);
              return;
            }
          }
          if (matchesShortcut(event, messageShortcuts.editLast.shortcut) && editable && draft === '' && !mentioning && !suggesting && !composing.current && !event.nativeEvent.isComposing && onEditLast?.(event.currentTarget)) {
            event.preventDefault();
            return;
          }
          if (event.key === 'Escape' && whispering) {
            event.preventDefault();
            onTarget({ type: 'closePicker', channel });
            select.current?.focus();
            return;
          }
          key(event);
        }}
      />
      {/* After the box in tab order, so it costs the log nothing; at every width it
          is closed until this button opens it. */}
      <div className="composer-actions">
        <FormatBar editable={editable} onFormat={applyFormatting} onClosed={() => { textarea.current?.focus(); }} />
        <button
          ref={emojiButton}
          type="button"
          className="attach-image emoji-trigger"
          aria-label="Add emoji"
          aria-haspopup="dialog"
          aria-expanded={emojiOpen && editable}
          disabled={!enabled || busy}
          onClick={() => { setEmojiOpen(!emojiOpen); }}
        >
          <Glyph name="smile" />
          <span className="label">Add emoji</span>
        </button>
        <button type="submit" className="primary send" disabled={!canSend} aria-keyshortcuts={ariaShortcut(messageShortcuts.send.shortcut)}>
          <Glyph name="send" />
          <span className="label">Send</span>
        </button>
      </div>
      </div>
      <PausedLine id={pausedId} paused={paused} text={pausedText} held={held.count} />
      {target.refusal === null ? null : <p role="alert" className="notice">{target.refusal}</p>}
      {target.note === null ? null : <p role="status" className="hint">{target.note}</p>}
    </form>
  );
}
