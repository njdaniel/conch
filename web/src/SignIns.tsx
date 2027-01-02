import { useEffect, useEffectEvent, useId, useLayoutEffect, useRef, useState, type ReactNode } from 'react';
import { lostAnswer, writeRefusalLine } from './admin/permissions';
import * as api from './api';
import { passwordChangeWait, useCredentialReplacing } from './useCredentialReplacing';
import type { OwnCredentialV1 } from './schema/credential';
import { dateTimeOf, useTimeZone } from './time';

// "Your sign-ins" (issue #496): every browser or app signed in as this person,
// each with "End this sign-in". One made through a sign-in link an operator
// sent is labelled "sign-in link <id>" by the server, which is how the person
// learns a link was used for their account. Ending this browser's own is
// signing out, with the sign-out's own question (onEndThis); ending another
// asks here first.

type SignInRow = { readonly credential: OwnCredentialV1; readonly label: string; readonly start: string };

type Loaded =
  | { readonly kind: 'loading' }
  // mark: the credential this page held when the list was asked for, which
  // the row marked current is; ending it acts only while it still is.
  | { readonly kind: 'ready'; readonly list: readonly OwnCredentialV1[]; readonly rows: readonly SignInRow[]; readonly mark: api.CredentialMark | null }
  | { readonly kind: 'failed'; readonly line: string };

// endLine is what the page knows after asking to end another sign-in.
function endLine(result: { readonly failure: api.ApiFailure; readonly code?: string }): string {
  if (lostAnswer(result)) return writeRefusalLine(result, '', 'the sign-in was ended');
  if (result.code === 'last_operator') return 'That is the last sign-in of the only operator who can sign in, so it cannot end.';
  return 'The server refused. The sign-in was not ended.';
}

// signInLabel is the name a sign-in is shown by, and whether the page made it
// up: a label that is empty or only an account name says nothing, so the
// device or kind stands in for it.
function signInLabel(signIn: OwnCredentialV1, accountNames: ReadonlySet<string>, currentLabel: string): { readonly label: string; readonly generated: boolean } {
  const label = shownAs(signIn.label);
  if (label && !accountNames.has(label)) return { label: signIn.label, generated: false };
  const device = signIn.device_name?.trim();
  if (signIn.kept === true) return { label: device ? `Kept on ${device}` : 'Kept sign-in', generated: true };
  if (device) return { label: `On ${device}`, generated: true };
  // The server does not say what kind of sign-in this is (a browser, the
  // desktop app, a script's credential): that needs a kind on the credential,
  // issue #2757. Until then it is "Other sign-in".
  return { label: signIn.current === true ? currentLabel : 'Other sign-in', generated: true };
}

// shownAs is a label as the page draws it: a run of spaces, tabs or line
// breaks is one space, and none leads or trails. Two labels are alike when
// these are (issue #2706).
const shownAs = (label: string) => label.replace(/\s+/g, ' ').trim();

// signInRows names each sign-in so that two rows never read alike (issue
// #2706). Server labels are named first: each as it is, unless another
// server label reads the same with the same start minute and place, when
// they are numbered. Then the labels the page made up, which never read as
// any server label, given or numbered: "Other sign-in (2)" skips any number
// a server label has. Made-up labels alike in minute and place are numbered
// too. Labels are compared as the page draws them (shownAs).
function signInRows(list: readonly OwnCredentialV1[], accountNames: ReadonlySet<string>, currentLabel: string): SignInRow[] {
  type Named = { readonly credential: OwnCredentialV1; readonly start: string; readonly label: string; readonly generated: boolean };
  const named: Named[] = list.map((credential) => ({ credential, start: dateTimeOf(credential.created_at), ...signInLabel(credential, accountNames, currentLabel) }));
  const keyOf = (label: string, row: Named) => JSON.stringify([shownAs(label), row.start, row.credential.current === true]);
  const final = new Map<Named, string>();
  // Every label a row shows, by label, minute and place.
  const shown = new Set<string>();
  // Every label a server row has or shows, by label alone.
  const server = new Set(named.filter((row) => !row.generated).map((row) => shownAs(row.label)));
  for (const generated of [false, true]) {
    const rows = named.filter((row) => row.generated === generated);
    const counts = new Map<string, number>();
    for (const row of rows) counts.set(keyOf(row.label, row), (counts.get(keyOf(row.label, row)) ?? 0) + 1);
    const numbered = (row: Named) => (counts.get(keyOf(row.label, row)) ?? 0) > 1 || (generated && server.has(shownAs(row.label)));
    for (const row of rows) {
      if (numbered(row)) continue;
      final.set(row, row.label);
      shown.add(keyOf(row.label, row));
    }
    const next = new Map<string, number>();
    for (const row of rows) {
      if (!numbered(row)) continue;
      const base = keyOf(row.label, row);
      let n = next.get(base) ?? 1;
      let label = `${row.label} (${String(n)})`;
      while (server.has(shownAs(label)) || shown.has(keyOf(label, row))) {
        n += 1;
        label = `${row.label} (${String(n)})`;
      }
      next.set(base, n + 1);
      final.set(row, label);
      shown.add(keyOf(label, row));
      if (!generated) server.add(shownAs(label));
    }
  }
  return named.map((row) => ({ credential: row.credential, label: final.get(row) ?? row.label, start: row.start }));
}

// Add a device (issue #714) sits in the section, for a member: addDevice is
// it, or null for anyone else. It is there only while the section is open,
// so closing it forgets a link just made.
export function YourSignIns({
  accountName,
  onEndThis,
  onUnauthorized,
  addDevice = null,
}: {
  readonly accountName: string;
  readonly onEndThis: (label: string, mark: api.CredentialMark | null) => void;
  readonly onUnauthorized: () => void;
  readonly addDevice?: ReactNode;
}) {
  const id = useId();
  const [open, setOpen] = useState(false);
  const [loaded, setLoaded] = useState<Loaded>({ kind: 'loading' });
  // The other sign-in waiting for its yes, by id, if one is.
  const [confirming, setConfirming] = useState<number | null>(null);
  const [busy, setBusy] = useState(false);
  const [line, setLine] = useState<{ readonly text: string; readonly refused: boolean } | null>(null);
  const cancel = useRef<HTMLButtonElement>(null);
  const currentLabel = 'This device';
  // A rename leaves existing credential labels as they were. Remember the
  // account names seen in this session so those labels still use the fallback.
  // Kept as the page draws them, as the labels they are compared with are.
  const [accountNames, setAccountNames] = useState(() => new Set([shownAs(accountName)]));
  if (!accountNames.has(shownAs(accountName))) setAccountNames(new Set([...accountNames, shownAs(accountName)]));
  // Ending this browser's own sign-in waits while a password change is out:
  // it would replace the credential the row names (issue #2706).
  const replacing = useCredentialReplacing();
  const zone = useTimeZone();

  // Labels and ordinals stay stable until the next list read, unless a zone
  // change moves the displayed start minutes they distinguish.
  const acceptList = useEffectEvent((list: readonly OwnCredentialV1[], mark: api.CredentialMark | null) => {
    setLoaded({ kind: 'ready', list, rows: signInRows(list, accountNames, currentLabel), mark });
  });
  const relabel = useEffectEvent(() => {
    setLoaded((was) => was.kind === 'ready' ? { ...was, rows: signInRows(was.list, accountNames, currentLabel) } : was);
  });
  useLayoutEffect(() => { relabel(); }, [zone]);

  // A password change replaces this page's credential (issue #2706): the list
  // read before it names one that is gone, so it is read again, and a
  // question about it is dropped.
  const [reads, setReads] = useState(0);
  useEffect(
    () =>
      api.onCredentialReplacing((event) => {
        if (event.phase !== 'end' || !event.rotated) return;
        setConfirming(null);
        setReads((n) => n + 1);
      }),
    [],
  );

  // Read afresh each time the section opens: a sign-in may have started or
  // ended elsewhere since.
  useEffect(() => {
    if (!open) return;
    let live = true;
    setLoaded({ kind: 'loading' });
    const mark = api.credentialMark();
    void api.listSignIns().then((result) => {
      if (!live) return;
      if (result.ok) acceptList(result.value, mark);
      else if (result.failure === 'unauthorized') onUnauthorized();
      else setLoaded({ kind: 'failed', line: result.failure === 'network' ? 'Cannot reach the server.' : 'Could not read your sign-ins.' });
    });
    return () => {
      live = false;
    };
  }, [open, reads, onUnauthorized]);

  // The question takes focus on its safe answer, so Enter keeps the sign-in.
  useEffect(() => {
    if (confirming !== null) cancel.current?.focus();
  }, [confirming]);

  function end(signInId: number, label: string) {
    if (busy) return;
    setBusy(true);
    setLine(null);
    void api.endSignIn(signInId).then((result) => {
      setBusy(false);
      setConfirming(null);
      if (result.ok || result.code === 'credential_not_found') {
        // Gone either way: ended now, or no longer one of the caller's.
        setLoaded((was) => (was.kind === 'ready' ? {
          ...was,
          list: was.list.filter(({ id }) => id !== signInId),
          rows: was.rows.filter(({ credential }) => credential.id !== signInId),
        } : was));
        setLine({ text: result.ok ? `Ended the sign-in “${label}”.` : `The sign-in “${label}” had already ended.`, refused: false });
        return;
      }
      if (result.failure === 'unauthorized') {
        onUnauthorized();
        return;
      }
      setLine({ text: endLine(result), refused: true });
      if (lostAnswer(result)) setReads((n) => n + 1);
    });
  }

  return (
    <div className="signins">
      <button
        type="button"
        aria-expanded={open}
        aria-controls={`${id}-panel`}
        onClick={() => {
          setOpen(!open);
          setConfirming(null);
          setLine(null);
        }}
      >
        Your sign-ins
      </button>
      <div id={`${id}-panel`} role="region" aria-label="Your sign-ins" className="signins-panel" hidden={!open}>
        <p className="hint">
          Each entry is a browser or app signed in as you. “Sign-in link” means an operator’s link was used. “Device link” means a link you made under
          Add a device was used. End any sign-in you did not authorize and tell an operator. For “Other sign-in”, check the start time and any entry number.
        </p>
        {loaded.kind === 'loading' ? (
          <p className="empty">Loading your sign-ins…</p>
        ) : loaded.kind === 'failed' ? (
          <p role="alert" className="notice">
            {loaded.line}
          </p>
        ) : (
          <ul aria-label="Sign-ins" className="signin-list">
            {loaded.rows.map(({ credential: c, label, start }) => {
              const labelId = `${id}-label-${String(c.id)}`;
              const showLabel = c.current !== true || label !== currentLabel;
              const waits = c.current === true && replacing;
              return (
                <li key={c.id}>
                  <span id={labelId}>
                    {showLabel ? label : null}
                    {c.current === true ? (
                      <>{showLabel ? ' ' : null}<strong className="signin-here">{currentLabel}</strong></>
                    ) : null}{' '}
                    <span className="hint">
                      · since <time dateTime={c.created_at}>{start}</time>
                    </span>
                  </span>{' '}
                  {confirming === c.id ? (
                    <div role="group" aria-labelledby={`${id}-question`} className="signout-confirm">
                      <p id={`${id}-question`}>
                        End the sign-in “{label}”? It started on <time dateTime={c.created_at}>{start}</time>. Whatever browser or app uses it will be signed out.
                      </p>
                      <div className="actions">
                        <button
                          type="button"
                          disabled={busy}
                          onClick={() => {
                            end(c.id, label);
                          }}
                        >
                          Yes, end it
                        </button>
                        <button
                          ref={cancel}
                          type="button"
                          disabled={busy}
                          onClick={() => {
                            setConfirming(null);
                          }}
                        >
                          Cancel
                        </button>
                      </div>
                    </div>
                  ) : (
                    <>
                      <button
                        type="button"
                        aria-describedby={waits ? `${labelId} ${id}-wait` : labelId}
                        disabled={busy || waits}
                        onClick={() => {
                          setLine(null);
                          if (c.current === true) {
                            setConfirming(null);
                            onEndThis(showLabel ? `${label} (${currentLabel})` : label, loaded.mark);
                          } else setConfirming(c.id);
                        }}
                      >
                        {c.current === true ? 'Sign out here' : 'End this sign-in'}
                      </button>
                      {waits ? (
                        <span id={`${id}-wait`} className="hint">
                          {' '}
                          {passwordChangeWait}
                        </span>
                      ) : null}
                    </>
                  )}
                </li>
              );
            })}
          </ul>
        )}
        <p role="status" className={line?.refused === true ? 'notice' : 'hint'}>
          {line?.text ?? ''}
        </p>
        {open ? addDevice : null}
      </div>
    </div>
  );
}
