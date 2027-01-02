// The DM composer: text and files, with the rules of the channel composer that
// apply (a message of only whitespace is refused, Enter sends and Shift+Enter
// breaks the line) and none that do not (no mentions, whispers, threads or
// typed payloads: a DM carries text and files alone). A draft is kept per
// conversation by the provider, so switching away and back keeps it.
import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState, type Ref } from 'react';
import { PausedLine, pausedText, sendOnEnter, useHeldSend } from '../Composer';
import { Glyph } from '../Icons';
import { formatSize } from '../fileSize';
import { lostFilesLine } from '../lostFiles';
import { isDmOperationServed } from './api';
import { attachedFiles, dmFileLimit, unnamedFile, type DmAttachment, type DmDraft } from './drafts';
import { fileNotAttachable } from './model';

export function DmComposer({ name, draft, inputRef, paused = false, onFiles = draft.add, onDraft, onSend }: {
  readonly name: string;
  readonly draft: DmDraft;
  readonly inputRef?: Ref<HTMLTextAreaElement>;
  readonly paused?: boolean;
  readonly onFiles?: (files: readonly File[]) => void;
  readonly onDraft?: (text: string) => void;
  // Once the transcript queues the send, it owns the text and attachments.
  readonly onSend: (text: string, files: readonly DmAttachment[]) => boolean;
}) {
  const messageId = useId();
  const pausedId = useId();
  const [state, setState] = useState(draft.get);
  // The first input must update the box and Send even before passive effects run.
  useLayoutEffect(() => {
    const sync = () => { setState(draft.get()); };
    const unsubscribe = draft.subscribe(sync);
    sync();
    return unsubscribe;
  }, [draft]);
  useEffect(() => { draft.resolveFiles(); }, [draft]);
  const picker = useRef<HTMLInputElement>(null);
  const losingFocus = useRef<{ readonly button: HTMLButtonElement; readonly form: HTMLFormElement; readonly row: Element } | null>(null);
  const watchCancel = useCallback((button: HTMLButtonElement | null) => {
    if (button === null) return;
    return () => {
      const row = button.closest('li');
      if (document.activeElement === button && button.form !== null && row !== null) {
        losingFocus.current = { button, form: button.form, row };
      }
    };
  }, []);
  useLayoutEffect(() => {
    const lost = losingFocus.current;
    losingFocus.current = null;
    if (lost === null || lost.button.isConnected || document.activeElement !== document.body || lost.form.closest('[inert]') !== null) return;
    if (lost.row.isConnected && !lost.row.hasAttribute('data-upload-ready')) return;
    (lost.row.querySelector<HTMLButtonElement>('[data-dm-remove-file]') ?? lost.form.querySelector('textarea'))?.focus({ preventScroll: true });
  });
  const attached = attachedFiles(state);
  const complete = attached !== null && (state.text.trim() !== '' || attached.length > 0);
  const held = useHeldSend(state.text, state.files.map((file) => String(file.key)).join(','));
  const firstUnnamedRefusal = state.files.find((item) => item.status === 'refused' && item.uploaded.filename === undefined);
  const full = state.files.length >= dmFileLimit;
  const countError = `Only ${String(dmFileLimit)} files can be attached to one message.`;

  function send() {
    // Read the owner here in case another view has already changed the draft.
    const current = draft.get();
    const files = attachedFiles(current);
    if (files === null || (current.text.trim() === '' && files.length === 0)) return;
    if (paused) {
      held.hold();
      return;
    }
    if (!onSend(current.text, files)) return;
    held.forget();
    draft.sent();
    onDraft?.('');
  }

  function remove(key: number, button: HTMLButtonElement) {
    const form = button.form;
    const buttons = Array.from(form?.querySelectorAll<HTMLButtonElement>('[data-dm-remove-file]') ?? []);
    const index = buttons.indexOf(button);
    (buttons[index + 1] ?? buttons[index - 1] ?? form?.querySelector('textarea'))?.focus();
    draft.remove(key);
  }

  return (
    <form
      className="composer dm-composer"
      onSubmit={(event) => {
        event.preventDefault();
        send();
      }}
    >
      {state.files.length === 0 ? null : (
        <ul className="draft-attachments dm-draft-attachments" aria-label="Attached files">
          {state.files.map((item) => {
            const name = 'uploaded' in item ? item.uploaded.filename ?? unnamedFile : item.chosen.name;
            const size = 'uploaded' in item ? item.uploaded.size : item.chosen.size;
            return (
              <li key={item.key} className="draft-attachment" data-upload-ready={item.status === 'ready' || undefined}>
                <div className="dm-draft-file-info">
                  <span className="draft-attachment-name" title={name}>{name}</span>
                  {size === undefined ? null : <span className="hint draft-attachment-size">{formatSize(size)}</span>}
                </div>
                {item.status === 'uploading' ? (
                  <span role="status" aria-label={`Uploading ${name}`} className="hint">Uploading…</span>
                ) : null}
                {item.status === 'failed' ? (
                  <span role="alert" className="draft-attachment-error">{item.error}</span>
                ) : null}
                {item.status === 'refused' && (item.uploaded.filename !== undefined || item === firstUnnamedRefusal) ? (
                  <span role="alert" className="draft-attachment-error">
                    {item.lost === true ? lostFilesLine([item.uploaded.filename === unnamedFile ? undefined : item.uploaded.filename], 'choose')
                      : item.uploaded.filename === undefined ? fileNotAttachable : `Check ${item.uploaded.filename}. ${fileNotAttachable}`}
                  </span>
                ) : null}
                {item.status === 'cancelled' ? <span className="hint">Upload cancelled.</span> : null}
                <div className="dm-draft-file-actions">
                  {item.status === 'uploading' ? (
                    <button ref={watchCancel} type="button" aria-label={`Cancel upload of ${name}`} onClick={() => { draft.cancel(item.key); }}>Cancel</button>
                  ) : (
                    <>
                      {item.status === 'pending' || item.status === 'cancelled' || (item.status === 'failed' && item.retryable) ? (
                        <button type="button" aria-label={`Retry upload of ${name}`} onClick={() => { draft.retry(item.key); }}>Retry</button>
                      ) : null}
                      <button type="button" data-dm-remove-file aria-label={`Remove ${name}`} onClick={(event) => { remove(item.key, event.currentTarget); }}>Remove</button>
                    </>
                  )}
                </div>
              </li>
            );
          })}
        </ul>
      )}
      <label htmlFor={messageId} className="composer-label">{`Message to ${name}`}</label>
      <div className={paused ? 'composer-box paused' : 'composer-box'}>
        <textarea
          ref={inputRef}
          id={messageId}
          rows={2}
          placeholder="Write a message…"
          value={state.text}
          aria-describedby={paused || held.count > 0 ? pausedId : undefined}
          onChange={(event) => {
            draft.setText(event.target.value);
            onDraft?.(event.target.value);
          }}
          onKeyDown={(event) => { sendOnEnter(event, paused, held, send); }}
        />
        {isDmOperationServed('uploadDmFile') ? (
          <>
            <input
              ref={picker}
              type="file"
              multiple
              disabled={full}
              className="image-file-input"
              aria-label="Attach a file"
              tabIndex={-1}
              onChange={(event) => {
                const input = event.currentTarget;
                const files = Array.from(input.files ?? []);
                input.value = '';
                onFiles(files);
              }}
            />
            <button type="button" className="attach-image" disabled={full} onClick={() => { picker.current?.click(); }}>
              <Glyph name="image" />
              <span className="label">Attach</span>
            </button>
          </>
        ) : null}
        <button type="submit" className="primary send" disabled={!complete || paused}>
          <Glyph name="send" />
          <span className="label">Send</span>
        </button>
      </div>
      <PausedLine id={pausedId} paused={paused} text={pausedText} held={held.count} />
      {state.skipped.length > 0 ? (
        <p role="alert" className="hint draft-attachment-error">{countError} Could not add {state.skipped.join(', ')}.</p>
      ) : full ? <p role="status" className="hint">{countError}</p> : null}
    </form>
  );
}
