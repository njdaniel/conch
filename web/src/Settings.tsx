// Settings → Password (issue #714, design §5.2, §6.1): a member changes
// their password with the current one, and an operator with a code from
// their authenticator as well; a member from before passwords sets a first
// one with the enrollment code an operator gave them. The reset landing page
// (SignInLink.tsx) takes its form from here too.
//
// Passwords and codes stay in their fields, never in the page's state, and
// go only in a request body; a field is emptied once what it held is sent.
// No form here is shown on a page that is not served over HTTPS (beyond this
// machine): what it would send could be read on the way.
//
// Recovery codes have their own entry alongside Password. An operator can
// still send a reset link after verifying a member's identity. Host recovery
// can reset an operator's password and authenticator together.
import { useEffect, useId, useRef, useState, type ReactNode, type RefObject, type SyntheticEvent } from 'react';
import * as api from './api';
import { busyButton } from './busyButton';
import { ariaShortcut, navigationShortcuts } from './KeyboardShortcuts';
import { noAnswer } from './noAnswer';
import { RecoveryCodes } from './RecoveryCodes';
import { grouped, revealLimits, sharingLine, useTabSharing } from './Reveal';
import type { TOTPEnrollmentV1 } from './schema/auth';
import { passwordProblem } from './CreateAccount';
import { serverLine, waitWords } from './Invite';
import type { WhoAmIResponseV1 } from './schema/principal';
import { memberSession } from './state/auth';
import { typedCode } from './SignIn';
import { insecureLine } from './transport';

// The limits of recovery, said wherever a password is.
export const memberRecoveryLine =
  'If you forget your password, use a recovery code or ask an operator for a reset link.';
export const operatorRecoveryLine =
  'An operator needs both a recovery code and their authenticator to reset a password here. For host recovery, use conchd operator recover.';

// Settings → Help → Keyboard shortcuts (issue #2721): the shortcut sheet
// without a keyboard. The lobby opens it and gives focus back to this button.
export function KeyboardShortcutsEntry({ onOpen }: { readonly onOpen: (opener: HTMLButtonElement) => void }) {
  const { label, shortcut } = navigationShortcuts.help;
  return <button type="button" aria-haspopup="dialog" aria-keyshortcuts={ariaShortcut(shortcut)} onClick={(event) => { onOpen(event.currentTarget); }}>{label}</button>;
}

type Line = { readonly text: string; readonly refused: boolean };

// The words for a refusal every password write shares.
function passwordRefusal(result: { readonly failure: api.ApiFailure; readonly code?: string; readonly message?: string; readonly retryAfter?: number }, wrong: string): string {
  if (result.failure === 'network') return noAnswer('the password changed', 'If the old one stops working, use the new one.');
  switch (result.code) {
    case 'auth_failed':
      return wrong;
    case 'password_unacceptable':
      return 'That password is too common, a repeated pattern such as aaaa, blank, or has your name in it. Choose another.';
    case 'invalid_request':
      return serverLine(result.message, 'The server did not take that password.');
    case 'rate_limited':
      return `Too many tries. Try again in ${waitWords(result.retryAfter)}.`;
    case 'https_required':
      return insecureLine;
    default:
      return 'The server refused. Your password is as it was.';
  }
}

// NewPassword is the new password, typed twice. The caller reads the two
// fields by their refs when the form is sent.
export function NewPassword({
  chosen,
  again,
  label = 'New password',
}: {
  readonly chosen: RefObject<HTMLInputElement | null>;
  readonly again: RefObject<HTMLInputElement | null>;
  readonly label?: string;
}) {
  const id = useId();
  return (
    <>
      <label htmlFor={`${id}-new`}>{label}</label>
      <p id={`${id}-help`} className="hint">
        A few words with spaces between them work well.
      </p>
      <input id={`${id}-new`} ref={chosen} type="password" autoComplete="new-password" aria-describedby={`${id}-help`} />
      <label htmlFor={`${id}-again`}>Type it again</label>
      <input id={`${id}-again`} ref={again} type="password" autoComplete="new-password" />
    </>
  );
}

// emptied clears every field it is given.
function emptied(...fields: readonly RefObject<HTMLInputElement | null>[]): void {
  for (const field of fields) if (field.current !== null) field.current.value = '';
}

export function PasswordSettings({
  who,
  insecure,
  onChanged,
  onUnauthorized,
  held = null,
  notice = null,
}: {
  readonly who: WhoAmIResponseV1;
  readonly insecure: boolean;
  // Why the password cannot change now, if it cannot: a sign-out is on its
  // way, and a new credential would come to a page signing out (issue #2706).
  readonly held?: string | null;
  readonly notice?: ReactNode;
  // The password is set or changed: whoami says something new.
  readonly onChanged: () => void;
  readonly onUnauthorized: () => void;
}) {
  const id = useId();
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [line, setLine] = useState<Line | null>(null);
  const currentField = useRef<HTMLInputElement>(null);
  const codeField = useRef<HTMLInputElement>(null);
  const proofField = useRef<HTMLInputElement>(null);
  const chosen = useRef<HTMLInputElement>(null);
  const again = useRef<HTMLInputElement>(null);
  const operator = who.role === 'operator';
  // An operator is asked for a code only with an authenticator enrolled
  // (ADR-012); one without, on a server that allows it, sends the password
  // alone.
  const coded = operator && who.auth?.totp_enrolled === true;
  const hasPassword = who.auth?.password_set === true;

  // Closing the section forgets whatever was typed in it.
  useEffect(() => {
    if (!open) emptied(currentField, codeField, proofField, chosen, again);
  }, [open]);

  function check(): { readonly chosen: string } | null {
    const said = passwordProblem(chosen.current?.value ?? '', again.current?.value ?? '');
    if (said !== null) {
      emptied(again);
      setLine({ text: said, refused: true });
      chosen.current?.focus();
      return null;
    }
    return { chosen: chosen.current?.value ?? '' };
  }

  function settle(result: api.PasswordResult, done: string, wrong: string) {
    setBusy(false);
    if (result.ok) {
      emptied(currentField, codeField, proofField, chosen, again);
      setLine({ text: done, refused: false });
      onChanged();
      return;
    }
    if (result.failure === 'unauthorized' || result.failure === 'unkept') {
      onUnauthorized();
      return;
    }
    emptied(currentField, codeField);
    setLine({ text: passwordRefusal(result, wrong), refused: true });
  }

  function change(event: SyntheticEvent) {
    event.preventDefault();
    if (busy || held !== null) return;
    const current = currentField.current?.value ?? '';
    if (current === '') {
      setLine({ text: 'Type your current password.', refused: true });
      currentField.current?.focus();
      return;
    }
    let code: string | undefined;
    if (coded) {
      const typed = typedCode(codeField.current?.value ?? '');
      if (typed === null) {
        setLine({ text: `Type the ${String(api.codeDigits)} digits your authenticator app shows.`, refused: true });
        codeField.current?.focus();
        return;
      }
      code = typed;
    }
    const next = check();
    if (next === null) return;
    setBusy(true);
    setLine(null);
    void api.changePassword(current, next.chosen, code).then((result) => {
      settle(
        result,
        'Your password is changed. Every other sign-in of yours has ended; this one goes on.',
        coded ? 'The current password or the code is not right.' : 'The current password is not right.',
      );
    });
  }

  function setFirst(event: SyntheticEvent) {
    event.preventDefault();
    if (busy || held !== null) return;
    const proof = (proofField.current?.value ?? '').trim();
    if (proof === '') {
      setLine({ text: 'Paste the enrollment code an operator gave you.', refused: true });
      proofField.current?.focus();
      return;
    }
    const next = check();
    if (next === null) return;
    setBusy(true);
    setLine(null);
    void api.setPassword(next.chosen, proof).then((result) => {
      if (!result.ok && result.failure !== 'unkept' && result.failure !== 'network' && result.code === 'sign_in_link_invalid') {
        setBusy(false);
        emptied(proofField);
        setLine({ text: 'That enrollment code does not work. Each works once, for a short time: ask an operator for a new one.', refused: true });
        return;
      }
      if (!result.ok && result.failure !== 'unkept' && result.failure !== 'network' && result.code === 'enrollment_proof_required') {
        // Not a recent-proof question: there is no password to prove. The
        // code field is what is missing (issue #815).
        setBusy(false);
        setLine({ text: 'Setting a first password needs the enrollment code an operator gave you. Paste it above.', refused: true });
        proofField.current?.focus();
        return;
      }
      settle(result, 'Your password is set. From now on you sign in with your name and this password.', 'The server refused.');
    });
  }

  let body: ReactNode;
  if (insecure) {
    body = <p className="notice insecure">{insecureLine}</p>;
  } else if (hasPassword) {
    body = (
      <form aria-label="Change your password" onSubmit={change}>
        <label htmlFor={`${id}-current`}>Current password</label>
        <input id={`${id}-current`} ref={currentField} type="password" autoComplete="current-password" />
        {coded ? (
          <>
            <label htmlFor={`${id}-code`}>Code from your authenticator app</label>
            <input
              id={`${id}-code`}
              ref={codeField}
              type="text"
              inputMode="numeric"
              autoComplete="one-time-code"
              autoCapitalize="off"
              autoCorrect="off"
              spellCheck={false}
            />
          </>
        ) : null}
        <NewPassword chosen={chosen} again={again} />
        <p className="hint">Changing it ends every other sign-in of yours, on every device.</p>
        {held === null ? null : <p className="hint">{held}</p>}
        <button type="submit" aria-busy={busy} disabled={held !== null}>
          {busy ? 'Changing…' : 'Change password'}
        </button>
      </form>
    );
  } else if (operator) {
    body = <p className="hint">An operator’s password is set on the server’s host, with a setup token: conchd operator setup.</p>;
  } else {
    body = (
      <form aria-label="Set up a password" onSubmit={setFirst}>
        <p className="hint">
          Your account has no password yet. Ask an operator for an enrollment code, then choose a password: from then on you
          sign in with your name and it.
        </p>
        <label htmlFor={`${id}-proof`}>Enrollment code from an operator</label>
        <input
          id={`${id}-proof`}
          ref={proofField}
          type="password"
          autoComplete="off"
          autoCapitalize="off"
          autoCorrect="off"
          spellCheck={false}
        />
        <NewPassword chosen={chosen} again={again} label="Choose a password" />
        {held === null ? null : <p className="hint">{held}</p>}
        <button type="submit" aria-busy={busy} disabled={held !== null}>
          {busy ? 'Setting…' : 'Set password'}
        </button>
      </form>
    );
  }

  return (
    <>
      <div className="password-settings">
        <button
          type="button"
          aria-expanded={open}
          aria-controls={`${id}-panel`}
          onClick={() => {
            setOpen(!open);
            setLine(null);
          }}
        >
          Password
        </button>
        <div id={`${id}-panel`} role="region" aria-label="Password" hidden={!open} className="password-panel">
          {notice}
          {body}
          <p className="hint">{operator ? operatorRecoveryLine : memberRecoveryLine}</p>
          <p role="status" className={line?.refused === true ? 'notice' : 'hint'}>
            {line?.text ?? ''}
          </p>
        </div>
      </div>
      {hasPassword && !insecure ? <RecoveryCodeSettings principal={who.id} onUnauthorized={onUnauthorized} /> : null}
      {hasPassword && !insecure && operator ? (
        <AuthenticatorSettings enrolled={who.auth?.totp_enrolled === true} held={held} onChanged={onChanged} onUnauthorized={onUnauthorized} />
      ) : null}
    </>
  );
}

// ScriptCredentialHint says that an operator's session here is a script's
// credential: no password or code was checked. It is not said of a
// member-shaped sign-in on a server whose /healthz says operators_as_members,
// which is the operator's own (issue #3161); where /healthz cannot be read, or
// lacks the field, it is said. While the answer is awaited, a member-shaped
// session says nothing.
export function ScriptCredentialHint({ who }: { readonly who: WhoAmIResponseV1 }) {
  const shaped = memberSession(who);
  const [asMembers, setAsMembers] = useState<boolean | null>(null);
  useEffect(() => {
    if (!shaped) return;
    let current = true;
    void api.serverHealth().then((h) => {
      if (current) setAsMembers(h?.operatorsAsMembers === true);
    });
    return () => {
      current = false;
    };
  }, [shaped]);
  if (shaped && asMembers !== false) return null;
  return (
    <p className="hint">
      This browser uses a script’s credential, not your sign-in: no password or code was checked, and it does not end after an
      hour without use. Sign out, and sign in with your name, password and a code.
    </p>
  );
}

// What turning two-factor on or off does to the operator's other sign-ins,
// said before either is confirmed.
const signsOutElsewhere =
  'This signs you out everywhere else: every other sign-in of yours ends. Script credentials are not affected. This one goes on.';

// authenticatorRefusal is the line for a refused enrolment or removal.
function authenticatorRefusal(result: { readonly failure: api.ApiFailure; readonly code?: string; readonly retryAfter?: number }): string {
  if (result.failure === 'network') return noAnswer('anything changed', 'Try again.');
  switch (result.code) {
    case 'auth_failed':
      return 'The password or the code is not right. Check the app’s clock, and try the next code it shows.';
    case 'rate_limited':
      return `Too many tries. Try again in ${waitWords(result.retryAfter)}.`;
    case 'totp_not_enrolled':
      return 'No authenticator is waiting to be confirmed, or you have none to remove. Reload this page and start again.';
    case 'totp_already_enrolled':
      return 'You have an authenticator already.';
    case 'forbidden':
      return 'This server requires an authenticator for every operator; only its host can change that.';
    case 'https_required':
      return insecureLine;
    default:
      return 'The server refused. Nothing changed.';
  }
}

// AuthenticatorSettings is Settings → Security's two-factor control for an
// operator on a server that does not require one (issue #3139, ADR-012
// amendment): Set up authenticator (the key, shown once, then the password
// and a code) when they have none, Remove authenticator (the password and a
// current code) when they have one. It shows nothing on a server that
// requires an authenticator, where /healthz does not say operators_as_members.
// No QR code is drawn (that would be a new dependency): the key is typed into
// the app, as in Setup.
//
// The password and the code stay in their fields, never in the page's state.
// A refusal leaves them filled, so the person corrects one and sends again.
export function AuthenticatorSettings({
  enrolled,
  held = null,
  onChanged,
  onUnauthorized,
}: {
  // Whoami says an authenticator is set.
  readonly enrolled: boolean;
  readonly held?: string | null;
  readonly onChanged: () => void;
  readonly onUnauthorized: () => void;
}) {
  const id = useId();
  const sharing = useTabSharing();
  const [allowed, setAllowed] = useState(false);
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const [line, setLine] = useState<Line | null>(null);
  const passwordField = useRef<HTMLInputElement>(null);
  const codeField = useRef<HTMLInputElement>(null);
  // The authenticator's key, in memory only, shown on Reveal.
  const enrollment = useRef<TOTPEnrollmentV1 | null>(null);
  const [started, setStarted] = useState(false);
  const [revealed, setRevealed] = useState(false);
  // Whether the section is open now, for an answer that comes late.
  const openNow = useRef(false);
  openNow.current = open;

  useEffect(() => {
    let current = true;
    void api.serverHealth().then((h) => {
      if (current) setAllowed(h?.operatorsAsMembers === true);
    });
    return () => {
      current = false;
    };
  }, []);

  // A share that starts hides the key at once.
  useEffect(() => {
    if (sharing) setRevealed(false);
  }, [sharing]);

  // Closing the section, or whoami saying something new (two-factor turned
  // on or off), forgets the key and whatever was typed in it.
  useEffect(() => {
    emptied(passwordField, codeField);
    enrollment.current = null;
    setStarted(false);
    setRevealed(false);
  }, [open, enrolled]);

  if (!allowed) return null;

  function settled(result: api.InviteResult<unknown>, done: string) {
    setBusy(false);
    if (result.ok) {
      // Nothing is left to shown or typed once it is done, whatever whoami
      // says next (as Setup does).
      emptied(passwordField, codeField);
      enrollment.current = null;
      setStarted(false);
      setRevealed(false);
      setLine({ text: done, refused: false });
      onChanged();
      return;
    }
    if (result.failure === 'unauthorized') {
      onUnauthorized();
      return;
    }
    setLine({ text: authenticatorRefusal(result), refused: true });
  }

  function start() {
    if (busy || held !== null) return;
    setBusy(true);
    setLine(null);
    void api.startOwnAuthenticator().then((result) => {
      setBusy(false);
      if (result.ok) {
        // An answer that comes after the section was closed is dropped: the
        // key is shown only in an open section, and after Reveal.
        if (!openNow.current) return;
        enrollment.current = result.value;
        setStarted(true);
        setRevealed(false);
        return;
      }
      if (result.failure === 'unauthorized') {
        onUnauthorized();
        return;
      }
      setLine({ text: authenticatorRefusal(result), refused: true });
    });
  }

  // read takes the two fields, or says what is missing.
  function read(): { readonly password: string; readonly code: string } | null {
    const password = passwordField.current?.value ?? '';
    if (password === '') {
      setLine({ text: 'Type your current password.', refused: true });
      passwordField.current?.focus();
      return null;
    }
    const code = typedCode(codeField.current?.value ?? '');
    if (code === null) {
      setLine({ text: `Type the ${String(api.codeDigits)} digits your authenticator app shows.`, refused: true });
      codeField.current?.focus();
      return null;
    }
    return { password, code };
  }

  function confirm(event: SyntheticEvent) {
    event.preventDefault();
    if (busy || held !== null) return;
    const typed = read();
    if (typed === null) return;
    setBusy(true);
    setLine(null);
    void api.confirmOwnAuthenticator(typed.password, typed.code).then((result) => {
      settled(result, 'Two-factor is on. Your other sign-ins have ended; this one goes on. From now on you sign in with a code.');
    });
  }

  function remove(event: SyntheticEvent) {
    event.preventDefault();
    if (busy || held !== null) return;
    const typed = read();
    if (typed === null) return;
    setBusy(true);
    setLine(null);
    void api.removeOwnAuthenticator(typed.password, typed.code).then((result) => {
      settled(result, 'Two-factor is off. Your other sign-ins have ended; this one goes on. From now on you sign in with your password alone.');
    });
  }

  const fields = (
    <>
      <label htmlFor={`${id}-password`}>Current password</label>
      <input id={`${id}-password`} ref={passwordField} type="password" autoComplete="current-password" />
      <label htmlFor={`${id}-code`}>{enrolled ? 'Code from your authenticator app' : 'Code the app shows now'}</label>
      <input
        id={`${id}-code`}
        ref={codeField}
        type="text"
        inputMode="numeric"
        autoComplete="one-time-code"
        autoCapitalize="off"
        autoCorrect="off"
        spellCheck={false}
      />
      <p className="hint">{signsOutElsewhere}</p>
      {held === null ? null : <p className="hint">{held}</p>}
    </>
  );
  const shown = revealed && !sharing ? enrollment.current : null;

  let body: ReactNode;
  if (enrolled) {
    body = (
      <form aria-label="Remove authenticator" onSubmit={remove}>
        <p className="hint">An authenticator app is set up for your account. Removing it means you sign in with your password alone.</p>
        {fields}
        <button type="submit" aria-busy={busy} disabled={held !== null}>
          {busy ? 'Removing…' : 'Remove authenticator'}
        </button>
      </form>
    );
  } else if (!started) {
    body = (
      <>
        <p className="hint">
          No authenticator is set up. With one, you sign in with your password and a code from an app on a device you keep
          with you.
        </p>
        <button type="button" disabled={held !== null} {...busyButton(busy)} onClick={start}>
          {busy ? 'Starting…' : 'Set up authenticator'}
        </button>
      </>
    );
  } else {
    body = (
      <>
        <p>Add this server to an authenticator app by typing its key. The key is shown once: the server never shows it again.</p>
        <p className="hint">{revealLimits}</p>
        {sharing ? (
          <p role="status" className="notice">
            {sharingLine}
          </p>
        ) : null}
        {shown === null ? null : (
          <dl className="totp-key" aria-label="Authenticator key">
            <dt>Key</dt>
            <dd>
              <code>{grouped(shown.secret)}</code>
            </dd>
            <dt>Account</dt>
            <dd>{shown.account}</dd>
            <dt>Issuer</dt>
            <dd>{shown.issuer}</dd>
            <dt>Type</dt>
            <dd>
              Time-based, {shown.algorithm}, {shown.digits} digits, every {shown.period_seconds} seconds
            </dd>
          </dl>
        )}
        <div className="actions">
          {shown === null ? (
            <button
              type="button"
              disabled={sharing}
              onClick={() => {
                setRevealed(true);
              }}
            >
              Reveal the key
            </button>
          ) : (
            <button
              type="button"
              onClick={() => {
                setRevealed(false);
              }}
            >
              Hide the key
            </button>
          )}
        </div>
        <form aria-label="Confirm authenticator" onSubmit={confirm}>
          {fields}
          <button type="submit" aria-busy={busy} disabled={held !== null}>
            {busy ? 'Confirming…' : 'Confirm authenticator'}
          </button>
        </form>
      </>
    );
  }

  return (
    <div className="authenticator-settings">
      <button
        type="button"
        aria-expanded={open}
        aria-controls={`${id}-panel`}
        onClick={() => {
          setOpen(!open);
          setLine(null);
        }}
      >
        Two-factor
      </button>
      <div id={`${id}-panel`} role="region" aria-label="Two-factor" hidden={!open} className="password-panel">
        {body}
        <p role="status" className={line?.refused === true ? 'notice' : 'hint'}>
          {line?.text ?? ''}
        </p>
      </div>
    </div>
  );
}

function RecoveryCodeSettings({ principal, onUnauthorized }: { readonly principal: number; readonly onUnauthorized: () => void }) {
  const id = useId();
  const [open, setOpen] = useState(false);
  return (
    <div className="recovery-settings">
      <button type="button" aria-expanded={open} aria-controls={id} onClick={() => { setOpen(!open); }}>
        Recovery codes
      </button>
      <section id={id} aria-label="Recovery codes" hidden={!open}>
        {open ? <RecoveryCodes principal={principal} onUnauthorized={onUnauthorized} /> : null}
      </section>
    </div>
  );
}

// ResetPassword is the form of a reset link's landing page: a new password
// for the account the link names, typed twice. The caller sends it with the
// link's code.
export function ResetPassword({
  name,
  busy,
  problem,
  onSubmit,
}: {
  readonly name: string;
  readonly busy: boolean;
  // The server's refusal of the last try, in words, or null.
  readonly problem: string | null;
  readonly onSubmit: (password: string) => void;
}) {
  const chosen = useRef<HTMLInputElement>(null);
  const again = useRef<HTMLInputElement>(null);
  const [local, setLocal] = useState<string | null>(null);

  // A refused password is typed afresh.
  useEffect(() => {
    if (problem === null) return;
    emptied(chosen, again);
    chosen.current?.focus();
  }, [problem]);

  function submit(event: SyntheticEvent) {
    event.preventDefault();
    if (busy) return;
    const typed = chosen.current?.value ?? '';
    const said = passwordProblem(typed, again.current?.value ?? '');
    setLocal(said);
    if (said !== null) {
      emptied(again);
      chosen.current?.focus();
      return;
    }
    onSubmit(typed);
  }

  return (
    <form className="create-account" aria-label="Choose a new password" onSubmit={submit}>
      <p>
        Choose a new password for <strong>{name}</strong>. It replaces the old one, and every sign-in of the account ends:
        then sign in with the new one.
      </p>
      <NewPassword chosen={chosen} again={again} />
      <button type="submit" aria-busy={busy}>
        {busy ? 'Setting…' : 'Set the new password'}
      </button>
      <p role="alert" className="notice">
        {local ?? problem ?? ''}
      </p>
    </form>
  );
}
