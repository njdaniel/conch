// What the translation client draws over the page (design §5.2, §6.3, §6.4):
//
//   - the disclosure, before the first translation with a provider: where the
//     text goes, who runs it, what it keeps, and that the result is
//     machine-made. Accepting is stored on the server, so it covers every
//     device until the provider changes;
//   - Translate to…, a full-height list of the provider's languages with a
//     search field, so the message menu gains at most two items;
//   - the timing of an explicit request's outcome, said once in its row's
//     own polite status line (Conversation.tsx). Auto translations are never
//     announced.
import { useEffect, useId, useRef, useState, useSyncExternalStore, type KeyboardEvent, type RefObject } from 'react';
import type { MessageKey, TranslationClient } from './client';
import { languageName, targets } from './languages';
import { busyButton } from '../busyButton';

export function TranslationSheets({ client }: { readonly client: TranslationClient }) {
  const snapshot = useSyncExternalStore(client.subscribe, client.getSnapshot, client.getSnapshot);
  const { sheet, settings, announcement } = snapshot;
  // The line stays long enough to be read, then goes, so the same outcome
  // twice is said twice.
  useEffect(() => {
    if (announcement === null) return;
    const handle = window.setTimeout(() => { client.announced(); }, 4000);
    return () => { window.clearTimeout(handle); };
  }, [announcement, client]);
  return (
    <>
      {sheet === null || settings === null ? null : sheet.kind === 'disclosure' ? (
        <Disclosure client={client} returnTo={sheet.key} />
      ) : (
        <LanguageSheet
          returnTo={sheet.key}
          options={targets(settings)}
          onChoose={(code) => {
            const entry = snapshot.entries.get(sheet.key);
            client.closeSheet();
            client.translate(sheet.place, sheet.messageId, entry?.revision ?? sheet.revision, code, false);
          }}
          onClose={() => { client.closeSheet(); }}
        />
      )}
    </>
  );
}

// moreButtonOf is a message's More actions button, where focus goes back to
// when the control that opened a sheet is gone (the row was drawn again).
function moreButtonOf(key: MessageKey | undefined): HTMLElement | null {
  const [kind, , id] = key?.split(':') ?? [];
  if (key === undefined || id === undefined) return null;
  // A direct conversation's rows carry the whole key: their numbers repeat.
  if (kind === 'dm') return document.querySelector<HTMLElement>(`li[data-message="${CSS.escape(key)}"] button.more-actions`);
  return document.querySelector<HTMLElement>(`li[data-message-id="${CSS.escape(id)}"] button.more-actions`);
}

// usable is whether focus can go back to el: still in the page and enabled.
function usable(el: HTMLElement | null): el is HTMLElement {
  return el !== null && el.isConnected && !el.matches(':disabled') && el.closest('[inert]') === null;
}

// anchorFor is where focus goes when the control that opened a sheet went,
// or is disabled, by the time it closes: the message's More actions button;
// in Settings, the section's first enabled control (Review and accept goes
// once accepted, Save is busy saving); for the conversation's banner, which
// goes too, the conversation's composer.
function anchorFor(returnTo: MessageKey | undefined, scope: HTMLElement | null, conversation: HTMLElement | null): HTMLElement | null {
  const more = moreButtonOf(returnTo);
  if (usable(more)) return more;
  if (scope?.isConnected === true) {
    const first = Array.from(scope.querySelectorAll<HTMLElement>('select, input, button, textarea')).find(usable);
    if (first !== undefined) return first;
  }
  const box = conversation?.isConnected === true ? conversation : document;
  const composer = box.querySelector<HTMLElement>('form.composer textarea, form.composer [contenteditable="true"]');
  return usable(composer) ? composer : null;
}

// useSheetFocus moves focus into a sheet on open and back on close: to the
// control that had it when the sheet opened (the message's More actions
// button: a menu item hands focus back to it before the menu goes), or, if
// that control is gone or disabled, to a stable anchor near it (anchorFor).
// Everything outside the sheet is inert while it is open: it is modal.
function useSheetFocus<T extends HTMLElement>(layer: RefObject<HTMLElement | null>, returnTo?: MessageKey): RefObject<T | null> {
  const first = useRef<T>(null);
  useEffect(() => {
    const before = document.activeElement instanceof HTMLElement && document.activeElement !== document.body ? document.activeElement : null;
    const scope = before?.closest<HTMLElement>('.translation-settings') ?? null;
    const conversation = before?.closest<HTMLElement>('.conversation') ?? null;
    const made: HTMLElement[] = [];
    for (let at = layer.current; at !== null && at !== document.body; at = at.parentElement) {
      const parent: HTMLElement | null = at.parentElement;
      if (parent === null) break;
      for (const sibling of Array.from(parent.children)) {
        if (sibling === at || !(sibling instanceof HTMLElement) || sibling.inert) continue;
        sibling.inert = true;
        made.push(sibling);
      }
    }
    first.current?.focus();
    return () => {
      for (const element of made) element.inert = false;
      const to = usable(before) ? before : anchorFor(returnTo, scope, conversation);
      to?.focus();
    };
  }, [layer, returnTo]);
  return first;
}

// trapTab keeps Tab within the sheet: it is modal. Focus on something that
// is not in the Tab order (the heading it opens on) goes to the first
// control, or with Shift to the last, never out of the sheet.
function trapTab(event: KeyboardEvent<HTMLElement>) {
  if (event.key !== 'Tab') return;
  const focusable = Array.from(event.currentTarget.querySelectorAll<HTMLElement>('button:not([disabled]), input:not([disabled]), [tabindex="0"]'));
  const first = focusable[0];
  const last = focusable[focusable.length - 1];
  if (first === undefined || last === undefined) {
    event.preventDefault();
    return;
  }
  const at = document.activeElement instanceof HTMLElement ? focusable.indexOf(document.activeElement) : -1;
  if (event.shiftKey && at <= 0) {
    event.preventDefault();
    last.focus();
  } else if (!event.shiftKey && (at === -1 || at === focusable.length - 1)) {
    event.preventDefault();
    first.focus();
  }
}

export function localityLine(locality: 'self_hosted' | 'hosted'): string {
  return locality === 'self_hosted' ? "run by this server's operator" : 'a hosted service the operator chose';
}

function Disclosure({ client, returnTo }: { readonly client: TranslationClient; readonly returnTo?: MessageKey }) {
  const id = useId();
  const layer = useRef<HTMLDivElement>(null);
  const heading = useSheetFocus<HTMLHeadingElement>(layer, returnTo);
  const { settings, sheet } = client.getSnapshot();
  const then = sheet?.kind === 'disclosure' ? sheet.then : null;
  const [busy, setBusy] = useState(false);
  const [line, setLine] = useState('');
  if (settings === null) return null;
  const close = () => { if (!busy) client.closeSheet(); };
  return (
    <div className="translation-layer" ref={layer}>
      <div className="backdrop" />
      <div
        role="dialog"
        aria-modal="true"
        aria-labelledby={`${id}-heading`}
        aria-describedby={`${id}-where`}
        className="translation-sheet translation-disclosure"
        onKeyDown={(event) => {
          if (event.key === 'Escape') {
            event.preventDefault();
            event.stopPropagation();
            close();
            return;
          }
          trapTab(event);
        }}
      >
        <h2 id={`${id}-heading`} ref={heading} tabIndex={-1}>Before you translate</h2>
        <p id={`${id}-where`}>
          Messages you translate are sent to <strong className="translation-endpoint">{settings.endpoint}</strong> ({localityLine(settings.locality)}).
          The translation is machine-made and may be wrong.
        </p>
        {settings.provider_retention === undefined || settings.provider_retention === '' ? (
          <p className="hint">The operator has not said what the translation service keeps.</p>
        ) : (
          <p className="hint">
            What the service keeps, in the operator&apos;s words: “{settings.provider_retention}”. Conch cannot enforce this.
          </p>
        )}
        <p className="hint">You accept once for every device. If the operator changes the service, you are asked again.</p>
        <p role="alert" className="notice">{line}</p>
        <div className="actions">
          <button
            type="button"
            className="primary"
            {...busyButton(busy)}
            onClick={() => {
              if (busy) return;
              setBusy(true);
              setLine('');
              void client.acceptDisclosure().then((outcome) => {
                setBusy(false);
                if (outcome === 'changed') setLine('The translation service changed. Read the new details above, then accept again.');
                else if (outcome === 'failed') setLine("Couldn't save. Try again.");
              });
            }}
          >
            {busy ? 'Saving…' : then === null ? 'Accept' : 'Accept and translate'}
          </button>
          <button type="button" onClick={close} disabled={busy}>Cancel</button>
        </div>
      </div>
    </div>
  );
}

export function LanguageSheet({ options, onChoose, onClose, returnTo }: {
  readonly options: readonly string[];
  readonly onChoose: (code: string) => void;
  readonly onClose: () => void;
  readonly returnTo?: MessageKey;
}) {
  const id = useId();
  const layer = useRef<HTMLDivElement>(null);
  const search = useSheetFocus<HTMLInputElement>(layer, returnTo);
  const [query, setQuery] = useState('');
  const wanted = query.trim().toLowerCase();
  const shown = options.filter((code) => wanted === '' || languageName(code).toLowerCase().includes(wanted) || code.toLowerCase().startsWith(wanted));
  return (
    <div className="translation-layer" ref={layer}>
      <div className="backdrop" />
      <div
        role="dialog"
        aria-modal="true"
        aria-labelledby={`${id}-heading`}
        className="translation-sheet translation-languages"
        onKeyDown={(event) => {
          if (event.key === 'Escape') {
            event.preventDefault();
            event.stopPropagation();
            onClose();
            return;
          }
          trapTab(event);
        }}
      >
        <h2 id={`${id}-heading`}>Translate to…</h2>
        <label htmlFor={`${id}-search`}>Find a language</label>
        <input id={`${id}-search`} ref={search} type="search" value={query} autoComplete="off" onChange={(event) => { setQuery(event.target.value); }} />
        <ul className="translation-language-list" aria-label="Languages">
          {shown.map((code) => (
            <li key={code}>
              <button type="button" onClick={() => { onChoose(code); }}>
                {languageName(code)}
              </button>
            </li>
          ))}
        </ul>
        {shown.length === 0 ? <p className="hint">No language matches.</p> : null}
        <div className="actions">
          <button type="button" onClick={onClose}>Cancel</button>
        </div>
      </div>
    </div>
  );
}
