// Settings → Your servers (issue #3038, docs/design/web-my-servers.md): the
// other Conch servers a person uses in this browser, each a link to its own
// browser client. Browser only: the desktop app has its server rail.
//
// The page never contacts another server. It cannot (conchd's CSP allows
// requests to its own origin only) and it must not: the list is the person's,
// kept in this origin's storage (servers.ts). So only this server's row shows
// unread messages, from the read state the page already holds; another
// server's alerts come from its own notifications, which the browser gathers.
import { useEffect, useId, useRef, useState, type SyntheticEvent } from 'react';
import { platform } from './platform';
import { addServers, exportServers, maxServers, readServers, serverLink, serverName, serversKey, writeServers, type Added } from './servers';

type Line = { readonly text: string; readonly refused: boolean };

// addedLine says what adding did.
function addedLine(result: Added): Line {
  const parts: string[] = [];
  if (result.added > 0) parts.push(result.added === 1 ? 'Added 1 server.' : `Added ${String(result.added)} servers.`);
  else if (result.refused.length === 0 && !result.full) parts.push('Already in the list.');
  if (result.refused.length > 0) parts.push(`Not a server address: ${result.refused.join(', ')}. Use an address such as chat.example.org.`);
  if (result.full) parts.push(`The list holds at most ${String(maxServers)} servers.`);
  return { text: parts.join(' '), refused: result.added === 0 };
}

export function YourServers({ self, unread }: { readonly self: string; readonly unread: number }) {
  const id = useId();
  const store = platform.credentials;
  const [servers, setServers] = useState<readonly string[]>(() => readServers(store, self));
  const [moving, setMoving] = useState(false);
  const [line, setLine] = useState<Line | null>(null);
  // Why what was typed in a field was refused, shown beside that field.
  const [wrong, setWrong] = useState<{ readonly field: 'add' | 'paste'; readonly text: string } | null>(null);
  const addField = useRef<HTMLInputElement>(null);
  const pasteField = useRef<HTMLTextAreaElement>(null);

  // Another tab of this server changed the list.
  useEffect(
    () =>
      store.onLastingChange(() => {
        setServers(readServers(store, self));
      }, serversKey),
    [store, self],
  );

  function keep(next: readonly string[]) {
    writeServers(store, next);
    setServers(next);
  }

  function add(field: 'add' | 'paste', text: string): boolean {
    const result = addServers(servers, text, self);
    keep(result.servers);
    const said = addedLine(result);
    // A refusal of everything is said beside the field it was typed in.
    const beside = result.added === 0 && result.refused.length > 0;
    setWrong(beside ? { field, text: said.text } : null);
    setLine(beside ? null : said);
    return result.added > 0;
  }

  function onAdd(event: SyntheticEvent<HTMLFormElement>) {
    event.preventDefault();
    const field = addField.current;
    if (field === null || field.value.trim() === '') return;
    if (add('add', field.value)) field.value = '';
  }

  function onPaste(event: SyntheticEvent<HTMLFormElement>) {
    event.preventDefault();
    const field = pasteField.current;
    if (field === null || field.value.trim() === '') return;
    if (add('paste', field.value)) field.value = '';
  }

  function remove(origin: string) {
    keep(servers.filter((kept) => kept !== origin));
    setLine({ text: `Removed ${serverName(origin)}.`, refused: false });
  }

  function forget() {
    keep([]);
    setLine({ text: 'The list is forgotten.', refused: false });
  }

  function copy() {
    void Promise.resolve()
      .then(() => platform.services.copyText(exportServers(self, servers)))
      .then(
        () => {
          setLine({ text: 'Copied. Paste it under Your servers on another server to add these there.', refused: false });
        },
        () => {
          setLine({ text: 'This browser did not allow copying.', refused: true });
        },
      );
  }

  const unreadWords = unread === 0 ? 'nothing unread in channels' : `${String(unread)} unread in channels`;

  return (
    <section aria-labelledby={`${id}-heading`} className="drawer-section your-servers">
      <h3 id={`${id}-heading`}>Your servers</h3>
      <p id={`${id}-about`} className="hint">
        Other Conch servers you use in this browser. This page never contacts them: open one to see its unread messages, and turn on its notifications there to hear from it.
      </p>
      <ul aria-label="Your servers" className="server-list">
        <li aria-current="true">
          <span className="server-name">{serverName(self)}</span>
          <span className="hint">This server · {unreadWords}</span>
        </li>
        {servers.map((origin) => (
          <li key={origin}>
            <a className="server-name" href={serverLink(origin)} {...platform.services.externalLink}>
              {serverName(origin)}
            </a>
            <button
              type="button"
              aria-label={`Remove ${serverName(origin)}`}
              onClick={() => {
                remove(origin);
              }}
            >
              Remove
            </button>
          </li>
        ))}
      </ul>
      <form className="server-add" onSubmit={onAdd}>
        <label htmlFor={`${id}-add`}>Add a server</label>
        <p id={`${id}-privacy`} className="hint">
          The list stays in this browser, for this server only. Add only servers you are happy for this one to know about.
        </p>
        <div className="server-add-row">
          <input id={`${id}-add`} ref={addField} type="text" inputMode="url" autoComplete="off" autoCapitalize="none" spellCheck={false} placeholder="chat.example.org" aria-describedby={wrong?.field === 'add' ? `${id}-wrong ${id}-privacy` : `${id}-privacy`} aria-invalid={wrong?.field === 'add'} onInput={() => { setWrong(null); }} />
          <button type="submit">Add</button>
        </div>
        {wrong?.field === 'add' ? (
          <p id={`${id}-wrong`} role="alert" className="notice">
            {wrong.text}
          </p>
        ) : null}
      </form>
      <button
        type="button"
        aria-expanded={moving}
        aria-controls={`${id}-moving`}
        onClick={() => {
          setMoving((open) => !open);
        }}
      >
        Copy or paste a list
      </button>
      {moving ? (
        <div id={`${id}-moving`} className="server-moving">
          <button type="button" onClick={copy}>
            Copy list
          </button>
          <form className="server-paste" onSubmit={onPaste}>
            <label htmlFor={`${id}-paste`}>Paste a list from another server</label>
            <textarea id={`${id}-paste`} ref={pasteField} rows={4} spellCheck={false} autoCapitalize="none" aria-describedby={wrong?.field === 'paste' ? `${id}-wrong` : undefined} aria-invalid={wrong?.field === 'paste'} onInput={() => { setWrong(null); }} />
            {wrong?.field === 'paste' ? (
              <p id={`${id}-wrong`} role="alert" className="notice">
                {wrong.text}
              </p>
            ) : null}
            <button type="submit">Add these</button>
          </form>
          {servers.length > 0 ? (
            <button type="button" className="danger" onClick={forget}>
              Forget the list
            </button>
          ) : null}
        </div>
      ) : null}
      <p role="status" className={line?.refused === true ? 'notice' : 'hint'}>
        {line?.text ?? ''}
      </p>
    </section>
  );
}
