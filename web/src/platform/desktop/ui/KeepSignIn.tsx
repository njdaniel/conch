// "Keep me signed in on this computer" on the desktop sign-in form (issue
// #2077). The box shows main's choice for the window. With no protected
// storage it starts off, and the reason appears when the person asks to keep
// their sign-in. Check again retries a skipped saved sign-in. A saved sign-in
// that needs a new process to use the keyring brings a warning and Quit Conch.
// The operator rule stays visible. The operator's choice appears on the code
// step with protected storage and starts unchecked. Where the server said
// operators sign in as members (issue #3128), the choice is everyone's: the
// note names no operator rule and the code step shows nothing of its own. No
// password passes through here, and nothing is stored by the page.
import { useEffect, useState } from 'react';

import { bridge } from '../access';
import type { ProfilesView } from '../bridge';
import { canRetryRestore, keepLine, keepText } from './text';

export function KeepSignIn({ operator = false, checking = false }: { readonly operator?: boolean; readonly checking?: boolean } = {}) {
  const [view, setView] = useState<ProfilesView | null>(null);
  const [busy, setBusy] = useState(false);
  // The person's click, shown at once until main's answer (its view) says
  // what the choice now is.
  const [clicked, setClicked] = useState<boolean | null>(null);

  useEffect(() => {
    let live = true;
    const b = bridge();
    if (b === undefined) return;
    void b.profiles().then(
      (first) => {
        if (live) setView(first);
      },
      () => undefined,
    );
    return () => {
      live = false;
    };
  }, []);

  async function ask(call: () => Promise<ProfilesView>): Promise<void> {
    if (busy) return;
    setBusy(true);
    try {
      setView(await call());
    } catch {
      // The choice and the status stay as main last said.
    } finally {
      setClicked(null);
      setBusy(false);
    }
  }

  if (view === null) {
    return (
      <p className="hint keep-signin" role="status">
        {keepText.checking}
      </p>
    );
  }
  // Operators sign in as members here (issue #3128): the choice made on the
  // password step is theirs too, and the code step adds none.
  const asMembers = view.operatorsAsMembers === true;
  if (operator && asMembers) return null;
  const kept = view.storage.kind === 'protected';
  const keep = clicked ?? view.keep;
  const restartNeeded = view.notice === 'restart-for-keyring';
  // A saved sign-in can outlast an unchecked storage default during a
  // keyring outage, but not an explicit decline: main says which it was
  // (issue #3002), so the warning stays right when the form is shown again.
  const declined = clicked === null ? view.declined === true : !clicked;
  const memberStatus = restartNeeded && !declined ? keepText.restartWarning : keepLine(view.storage, view.platform, keep);
  // Main names the help page (keepHelpFor in desktop/main/profiles/service.ts).
  const help = view.keepHelp;
  return (
    <div className="keep-signin">
      {operator && !kept ? null : (
        <label>
          <input
            type="checkbox"
            name="keep-signed-in"
            checked={operator ? undefined : keep}
            disabled={busy || checking}
            aria-describedby="keep-signin-status"
            onChange={operator ? undefined : (event) => {
              const keep = event.currentTarget.checked;
              const b = bridge();
              if (b === undefined || busy) return;
              setClicked(keep);
              void ask(() => b.profileKeep(keep));
            }}
          />
          {keepText.label}
        </label>
      )}
      <p id="keep-signin-status" className="hint" role="status" aria-label="Staying signed in">
        {operator
          ? (kept ? keepText.operatorProtected : keepText.operatorUnavailable)
          : asMembers ? memberStatus : `${keepText.member} ${memberStatus} ${keepText.operator}`}
      </p>
      {restartNeeded ? (
        <>
          <p id="keep-signin-restart" className="hint">{keepText.restartHelp}</p>
          <button
            type="button"
            disabled={busy || checking}
            aria-describedby="keep-signin-restart"
            onClick={() => {
              void bridge()?.keyringQuit().catch(() => undefined);
            }}
          >
            {keepText.restart}
          </button>
        </>
      ) : (!kept && (keep || operator)) || canRetryRestore(view.notice) ? (
        <button
          type="button"
          disabled={busy || checking}
          onClick={() => {
            const b = bridge();
            if (b !== undefined) void ask(() => b.storageRetry());
          }}
        >
          {keepText.retry}
        </button>
      ) : null}
      {help === null || (!kept && (!keep || operator)) ? null : (
        <a className="hint" href={help} target="_blank" rel="noopener noreferrer">
          {keepText.help}
        </a>
      )}
    </div>
  );
}
