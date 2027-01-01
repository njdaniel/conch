// The DM composer: text and files, with the rules of the channel composer that
// apply (a message of only whitespace is refused, Enter sends and Shift+Enter
// breaks the line) and none that do not (no mentions, whispers, threads or
// typed payloads: a DM carries text and files alone). A draft is kept per
// conversation by the provider, so switching away and back keeps it.
import { useId, useRef, useSyncExternalStore, type KeyboardEvent } from 'react';
import { Glyph } from '../Icons';
import { formatSize } from '../fileSize';
import type { DMFileV1 } from '../schema/generated';
import { isDmOperationServed } from './api';
import { attachedFiles, dmFileLimit, type DmDraft } from './drafts';

export function DmComposer({ name, draft, onDraft, onSend }: {
  readonly name: string;
  readonly draft: DmDraft;
  readonly onDraft?: (text: string) => void;
  // Once the transcript queues the send, it owns the text and attachments.
  readonly onSend: (body: string, files: readonly DMFileV1[]) => boolean;
}) {
  const messageId = useId();
  const state = useSyncExternalStore(draft.subscribe, draft.get);
  const picker = useRef<HTMLInputElement>(null);
  const attached = attachedFiles(state);
  const canSend = attached !== null && (state.text.trim() !== '' || attached.length > 0);
  const full = state.files.length >= dmFileLimit;

  function send() {
    // Read the owner here in case another view has already changed the draft.
    const current = draft.get();
    const files = attachedFiles(current);
    if (files === null) return;
    const body = current.text.trim() === '' ? files.map((f) => f.filename).join(', ') : current.text;
    if (!onSend(body, files)) return;
    draft.sent();
    onDraft?.('');
  }

  function keyDown(event: KeyboardEvent<HTMLTextAreaElement>) {
    if (event.key !== 'Enter' || event.shiftKey || event.nativeEvent.isComposing) return;
    event.preventDefault();
    send();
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
            const name = 'uploaded' in item ? item.uploaded.filename : item.chosen.name;
            const size = 'uploaded' in item ? item.uploaded.size : item.chosen.size;
            return (
              <li key={item.key} className="draft-attachment">
                <div className="dm-draft-file-info">
                  <span className="draft-attachment-name" title={name}>{name}</span>
                  <span className="hint draft-attachment-size">{formatSize(size)}</span>
                </div>
                {item.status === 'uploading' ? (
                  <span role="status" aria-label={`Uploading ${name}`} className="hint">Uploading…</span>
                ) : null}
                {item.status === 'failed' ? (
                  <span role="alert" className="draft-attachment-error">{name}: Upload failed. Try again.</span>
                ) : null}
                {item.status === 'refused' ? (
                  <span role="alert" className="draft-attachment-error">Check {name}. The server refused an attachment.</span>
                ) : null}
                {item.status === 'cancelled' ? <span className="hint">Upload cancelled.</span> : null}
                <div className="dm-draft-file-actions">
                  {item.status === 'uploading' ? (
                    <button type="button" aria-label={`Cancel upload of ${name}`} onClick={() => { draft.cancel(item.key); }}>Cancel</button>
                  ) : (
                    <>
                      {item.status === 'failed' || item.status === 'cancelled' ? (
                        <button type="button" aria-label={`Retry upload of ${name}`} onClick={() => { draft.retry(item.key); }}>Retry</button>
                      ) : null}
                      <button type="button" aria-label={`Remove ${name}`} onClick={() => { draft.remove(item.key); }}>Remove</button>
                    </>
                  )}
                </div>
              </li>
            );
          })}
        </ul>
      )}
      <label htmlFor={messageId} className="composer-label">{`Message to ${name}`}</label>
      <div className="composer-box">
        <textarea
          id={messageId}
          rows={2}
          placeholder="Write a message…"
          value={state.text}
          onChange={(event) => {
            draft.setText(event.target.value);
            onDraft?.(event.target.value);
          }}
          onKeyDown={keyDown}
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
                draft.add(files);
              }}
            />
            <button type="button" className="attach-image" disabled={full} onClick={() => { picker.current?.click(); }}>
              <Glyph name="image" />
              <span className="label">Attach</span>
            </button>
          </>
        ) : null}
        <button type="submit" className="primary send" disabled={!canSend}>
          <Glyph name="send" />
          <span className="label">Send</span>
        </button>
      </div>
      {full ? <p role="status" className="hint">A direct message can have up to {dmFileLimit} files.</p> : null}
    </form>
  );
}
