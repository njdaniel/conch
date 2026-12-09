// The DM composer: text and files, with the rules of the channel composer that
// apply (a message of only whitespace is refused, Enter sends and Shift+Enter
// breaks the line) and none that do not (no mentions, whispers, threads or
// typed payloads: a DM carries text and files alone). A draft is kept per
// conversation by the provider, so switching away and back keeps it.
import { useEffect, useId, useRef, useState, type KeyboardEvent } from 'react';
import { Glyph } from '../Icons';
import { formatSize } from '../fileSize';
import type { DMFileV1 } from '../schema/generated';
import { isDmOperationServed, type DmApi } from './api';

export function DmComposer({ api, conversation, name, draft, onDraft, onSend }: {
  readonly api: DmApi;
  readonly conversation: number;
  readonly name: string;
  readonly draft: string;
  readonly onDraft: (text: string) => void;
  // Once the transcript queues the send, it owns the text and attachments.
  readonly onSend: (body: string, fileIds: readonly number[]) => boolean;
}) {
  const messageId = useId();
  const [attached, setAttached] = useState<readonly DMFileV1[]>([]);
  const [uploading, setUploading] = useState(false);
  const [problem, setProblem] = useState('');
  const picker = useRef<HTMLInputElement>(null);
  const abort = useRef<AbortController | null>(null);

  // Another conversation starts with no files, and an upload still going for
  // the last one is abandoned.
  useEffect(() => {
    setAttached([]);
    setProblem('');
    setUploading(false);
    return () => {
      abort.current?.abort();
      abort.current = null;
    };
  }, [conversation]);

  const canSend = !uploading && (draft.trim() !== '' || attached.length > 0);

  function send() {
    if (!canSend) return;
    const body = draft.trim() === '' ? attached.map((f) => f.filename).join(', ') : draft;
    if (!onSend(body, attached.map((f) => f.id))) return;
    onDraft('');
    setAttached([]);
  }

  function keyDown(event: KeyboardEvent<HTMLTextAreaElement>) {
    if (event.key !== 'Enter' || event.shiftKey || event.nativeEvent.isComposing) return;
    event.preventDefault();
    send();
  }

  async function attach(file: File) {
    abort.current?.abort();
    const controller = new AbortController();
    abort.current = controller;
    setUploading(true);
    setProblem('');
    const result = await api.uploadFile(conversation, file.name, file.type === '' ? 'application/octet-stream' : file.type, file, controller.signal);
    if (controller.signal.aborted) return;
    setUploading(false);
    if (result.ok) setAttached((held) => [...held, result.value]);
    else setProblem(`Could not attach ${file.name}.`);
  }

  return (
    <form
      className="composer dm-composer"
      onSubmit={(event) => {
        event.preventDefault();
        send();
      }}
    >
      {attached.length === 0 ? null : (
        <ul aria-label="Attached files">
          {attached.map((f) => (
            <li key={f.id}>
              {f.filename} <span className="hint">{formatSize(f.size)}</span>{' '}
              <button type="button" aria-label={`Remove ${f.filename}`} onClick={() => { setAttached((held) => held.filter((x) => x.id !== f.id)); }}>
                Remove
              </button>
            </li>
          ))}
        </ul>
      )}
      <label htmlFor={messageId} className="composer-label">{`Message to ${name}`}</label>
      <div className="composer-box">
        <textarea
          id={messageId}
          rows={2}
          placeholder="Write a message…"
          value={draft}
          onChange={(event) => { onDraft(event.target.value); }}
          onKeyDown={keyDown}
        />
        {isDmOperationServed('uploadDmFile') ? (
          <>
            <input
              ref={picker}
              type="file"
              className="image-file-input"
              aria-label="Attach a file"
              tabIndex={-1}
              onChange={(event) => {
                const input = event.currentTarget;
                const file = input.files?.[0];
                input.value = '';
                if (file !== undefined) void attach(file);
              }}
            />
            <button type="button" className="attach-image" onClick={() => { picker.current?.click(); }}>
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
      {uploading ? <p role="status" className="hint">Uploading…</p> : null}
      {problem === '' ? null : <p role="alert" className="hint">{problem}</p>}
    </form>
  );
}
