// The page of someone not signed in: the bare address's front door (issue
// #713, ADR-009, design §3.1, §3.2). It offers what the server's front door
// says the address allows now (Create an account, or nothing, with honest words
// for paused; guests are removed for now, issue #1005), then Sign in with a name
// and a password for a returning member, then the advanced way in: a
// credential an operator issued, for operators and scripts. The server
// decides again whatever is sent; hiding a button is not enforcement.
//
// An operator signs in with a password and then a code from an authenticator
// app (issue #714, design §5.3). A right password alone signs nobody in: the
// page then shows the code's step and nothing of the server, and the step
// ends at the challenge's five minutes. An operator's first setup, from a
// token made on the host, is its own page (Setup.tsx), reached from here.
import { useEffect, useLayoutEffect, useRef, useState, type SyntheticEvent } from 'react';
import * as api from './api';
import { CreateAccount, type AccountProblem } from './CreateAccount';
import { browserDownloadPlatform, downloadChoicePath, downloadPagePath } from './download';
import { ForgotPassword } from './ForgotPassword';
import { heldLine, joinProblem } from './Invite';
import { platform } from './platform';
import { forgotPasswordHash } from './route';
import type { JoinInfoV1 } from './schema/guest';
import type { WhoAmIResponseV1 } from './schema/principal';
import { ServerVersion } from './ServerVersion';
import { noticeText, type AuthNotice } from './state/auth';
import { insecureLine, needsHttps } from './transport';
import { timeWithSeconds } from './time';

// Said when a join went through but this browser would not keep its sign-in.
const keepLine = 'You joined, but this browser will not let the page keep your sign-in. Allow this site to keep data, then try again.';
const passwordFormWaitMs = 15_000;
const pendingPasswordRefusal = Symbol('pending password refusal');

type Info = { readonly state: 'loading' } | { readonly state: 'ready'; readonly info: JoinInfoV1 } | { readonly state: 'unknown' };

// inviteOnlyLine is the front door's one line on a server whose address
// admits no one: the same words on every such server.
export const inviteOnlyLine = 'You need an invite link or an account to join.';

// What the page says of a setup token pasted where a credential goes: it is
// not one, and is not sent as one.
export const setupTokenLine = 'That is a setup token, not a credential. Use it under Set up an operator account.';
const setupTokenPrefix = 'conch_setup_';

// The code's step, while an operator's password was right (issue #714).
export interface CodeStep {
  readonly name: string;
  readonly until: string;
  readonly checking: boolean;
  readonly line?: string;
}

export function SignIn({
  origin,
  notice,
  line,
  rateLimited = false,
  checking,
  code,
  onSubmit,
  onPassword,
  onCode,
  onCodeOver,
  onForget,
  onJoined,
  onSetup,
}: {
  readonly origin: string;
  readonly notice: AuthNotice | null;
  // The page's own words for a refused password sign-in, in place of a notice.
  readonly line?: string;
  readonly rateLimited?: boolean;
  readonly checking: boolean;
  // The code's step, when an operator's password was right.
  readonly code?: CodeStep;
  readonly onSubmit: (credential: string) => void;
  readonly onPassword: (name: string, password: string) => void;
  readonly onCode?: (code: string, keep?: boolean) => void;
  // The code's step given up, by the person or by its time running out
  // (over): the password comes first again.
  readonly onCodeOver?: (over: boolean) => void;
  // Opens an operator's setup from a host-made token.
  readonly onSetup?: () => void;
  // Forgetting a stored sign-in that could not be checked (issue #469),
  // offered only when signing in was refused because of one.
  readonly onForget: () => void;
  // Joined from the front door, with a new account. principal
  // is null when the credential was kept but whoami did not answer.
  readonly onJoined: (principal: WhoAmIResponseV1 | null) => void;
}) {
  const field = useRef<HTMLInputElement>(null);
  const nameField = useRef<HTMLInputElement>(null);
  const passwordField = useRef<HTMLInputElement>(null);
  const passwordSubmitted = useRef(false);
  // The names sent from the front door that got no answer.
  const lostNames = useRef(new Set<string>());
  const forgotLink = useRef<HTMLAnchorElement>(null);
  const recoveryName = useRef('');
  const wasInRecovery = useRef(false);
  const [recovering, setRecovering] = useState(() => window.location.hash === forgotPasswordHash);
  const [info, setInfo] = useState<Info>({ state: 'loading' });
  const [way, setWay] = useState<'account' | null>(null);
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<AccountProblem | null>(null);
  const [credentialLine, setCredentialLine] = useState<string | null>(null);
  // The disclosure for operators and scripts (F24), folded until opened.
  const [operatorOpen, setOperatorOpen] = useState(false);
  const [dismissedPasswordLine, setDismissedPasswordLine] = useState<string | typeof pendingPasswordRefusal>();
  const focusLine = dismissedPasswordLine === pendingPasswordRefusal || line === dismissedPasswordLine ? undefined : line;
  // Keep retry guidance visible even when opening the disclosure suppresses password focus.
  const passwordLine = rateLimited ? line : focusLine;
  const insecure = needsHttps(origin);

  useEffect(() => {
    function readRecoveryRoute() {
      setRecovering(window.location.hash === forgotPasswordHash);
    }
    window.addEventListener('hashchange', readRecoveryRoute);
    return () => {
      window.removeEventListener('hashchange', readRecoveryRoute);
    };
  }, []);

  useEffect(() => {
    let live = true;
    void api.joinInfo().then((result) => {
      if (!live) return;
      // A server that predates the front door, or none that answers: the
      // page offers sign-in alone, as before.
      setInfo(result.ok ? { state: 'ready', info: result.value } : { state: 'unknown' });
    });
    return () => {
      live = false;
    };
  }, []);

  useLayoutEffect(() => {
    if (!checking && dismissedPasswordLine === pendingPasswordRefusal) setDismissedPasswordLine(line);
  }, [checking, dismissedPasswordLine, line]);

  // After a refusal focus goes back where the next try is typed, so it needs
  // no mouse: the credential field for a refused credential, the password
  // for a refused password. A layout effect, so that it lands in the same
  // commit as the refusal's words, never after them (#2077).
  useLayoutEffect(() => {
    if (notice === 'rejected' || notice === 'held') field.current?.focus();
    else if (focusLine !== undefined) passwordField.current?.focus();
    else if (notice !== null) (nameField.current ?? field.current)?.focus();
  }, [notice, focusLine]);

  // The submitted password leaves the form once the answer is known, in the
  // same commit that shows a refusal (a layout effect: nobody, a test
  // included, can see the refusal with the password still in the field,
  // #2077), or after a bounded wait when the answer does not come.
  useLayoutEffect(() => {
    if (!passwordSubmitted.current) return;
    const input = passwordField.current;
    if (!checking) {
      passwordSubmitted.current = false;
      // Success removes the form. Clear the field when a refusal leaves it open.
      if (input !== null) input.value = '';
      return;
    }
    if (input === null || platform.name === 'desktop') return;
    // A stalled request must not leave the submitted password in the form.
    const timer = window.setTimeout(() => {
      input.value = '';
    }, passwordFormWaitMs);
    return () => {
      window.clearTimeout(timer);
    };
  }, [checking]);

  function submit(event: SyntheticEvent) {
    event.preventDefault();
    const input = field.current;
    if (input === null || checking) return;
    const credential = input.value.trim();
    // The field is emptied at once: the credential is held by the caller, not
    // by the page.
    input.value = '';
    setCredentialLine(null);
    if (credential === '') {
      input.focus();
      return;
    }
    // A host-made setup token signs nobody in (issue #714): it is not sent
    // as a credential, and the page says where it goes.
    if (credential.startsWith(setupTokenPrefix)) {
      setCredentialLine(setupTokenLine);
      input.focus();
      return;
    }
    onSubmit(credential);
  }

  function signIn(event: SyntheticEvent) {
    event.preventDefault();
    // A phone's keyboard adds a space after a word it completes. The password
    // goes as it was typed.
    const name = nameField.current?.value.trim() ?? '';
    const password = passwordField.current;
    if (password === null || checking || passwordSubmitted.current) return;
    const typed = password.value;
    if (name === '' || typed === '') {
      password.value = '';
      (name === '' ? nameField.current : password)?.focus();
      return;
    }
    // The browser's password manager can observe the filled form submission.
    // Electron uses the desktop's protected session storage instead.
    if (platform.name === 'desktop') password.value = '';
    // A new attempt can come back with the same refusal.
    setDismissedPasswordLine(undefined);
    passwordSubmitted.current = true;
    onPassword(name, typed);
  }

  function createAccount(name: string, password: string) {
    if (busy) return;
    setBusy(true);
    setProblem(null);
    void api.createAccount(name, password).then((result) => {
      setBusy(false);
      if (result.ok) {
        onJoined(result.value);
        return;
      }
      switch (result.failure) {
        case 'unchecked':
          onJoined(null);
          return;
        case 'held':
          setProblem({ line: heldLine });
          return;
        case 'unkept':
          setProblem({ line: keepLine });
          return;
        default:
          setProblem(joinProblem(result, name, lostNames.current));
      }
    });
  }

  // To the sign-in below, with the name of the account that may have been
  // made. The password goes with the form it was typed in.
  function signInInstead(name: string) {
    if (nameField.current !== null) nameField.current.value = name;
    setProblem(null);
    setWay(null);
    passwordField.current?.focus();
  }

  const ready = info.state === 'ready' ? info.info : null;
  const join = ready?.join;
  const passwordLogin = ready === null || ready.password_login;
  const showRecovery = recovering && passwordLogin && !insecure && code === undefined;
  const showPasswordForm = passwordLogin && !insecure;
  const passwordError = showPasswordForm ? passwordLine : undefined;
  const shown = passwordError === undefined ? passwordLine ?? (notice === null ? '' : noticeText(notice)) : '';
  // The disclosure stays open where the credential field is the one way in,
  // or an answer about the credential has to be read and acted on.
  const operatorForced = !passwordLogin || notice === 'rejected' || notice === 'held' || credentialLine !== null;
  // Once it has opened by itself it stays open: a retried credential has no
  // notice while it is checked, and the fold must not shut over the button.
  useEffect(() => {
    if (operatorForced) setOperatorOpen(true);
  }, [operatorForced]);

  useLayoutEffect(() => {
    if (wasInRecovery.current && !showRecovery) forgotLink.current?.focus();
    wasInRecovery.current = showRecovery;
  }, [showRecovery]);

  if (code !== undefined) {
    return <CodeSignIn origin={origin} step={code} insecure={insecure} onCode={onCode} onCodeOver={onCodeOver} />;
  }

  if (showRecovery) {
    return (
      <ForgotPassword
        origin={origin}
        initialName={recoveryName.current}
        onBack={() => {
          window.location.hash = '';
        }}
      />
    );
  }

  return (
    <main className="signin">
      <h1>Conch</h1>
      <p>
        Server: <code>{origin}</code>
        {ready !== null && ready.server_name !== '' ? <span className="server-name"> ({ready.server_name})</span> : null}
      </p>
      <p role={passwordError === undefined ? 'alert' : undefined} className="notice">
        {shown}
      </p>
      {insecure ? (
        <p className="notice insecure">{insecureLine}</p>
      ) : join === undefined ? null : !join.paused && !join.account ? (
        // Invite-only (issue #990): Sign in alone, and the one line. No guest
        // visit is ever offered, whatever the server says of guests. The line
        // is static, true whatever the permission cells say (Permissions V2
        // B1, design §4.3): GET /v1/join tells no cell-derived fact, such as
        // whether members can invite, to someone not signed in.
        <p className="hint front-door">{inviteOnlyLine}</p>
      ) : (
        <section aria-labelledby="join-heading" className="front-door">
          <h2 id="join-heading">Join</h2>
          {join.paused ? (
            <p className="notice">Joining is paused on this server for now. If you have an account, sign in below.</p>
          ) : (
            <>
              {way === null ? (
                <div className="actions">
                  <button
                    type="button"
                    onClick={() => {
                      setWay('account');
                    }}
                  >
                    Create an account
                  </button>
                </div>
              ) : null}
              {way === 'account' ? (
                <CreateAccount
                  purpose="join"
                  busy={busy}
                  problem={problem}
                  onSubmit={createAccount}
                  {...(showPasswordForm ? { onSignIn: signInInstead } : {})}
                  onCancel={() => {
                    if (busy) return;
                    setProblem(null);
                    setWay(null);
                  }}
                />
              ) : null}
            </>
          )}
        </section>
      )}
      {showPasswordForm ? (
        <section aria-labelledby="password-heading">
          <h2 id="password-heading">Sign in</h2>
          <p id="signin-password-error" role={passwordError === undefined ? undefined : 'alert'} className="notice password-error">
            {passwordError}
          </p>
          <form id="password-sign-in" method="post" onSubmit={signIn}>
            <label htmlFor="signin-name">Name</label>
            <input
              id="signin-name"
              name="username"
              ref={nameField}
              defaultValue={recoveryName.current}
              type="text"
              autoComplete="username"
              autoCapitalize="off"
              autoCorrect="off"
              spellCheck={false}
            />
            <label htmlFor="signin-password">Password</label>
            <input
              id="signin-password"
              name="password"
              ref={passwordField}
              type="password"
              autoComplete="current-password"
              aria-describedby={passwordError === undefined ? undefined : 'signin-password-error'}
            />
            {/* The desktop shell's keep choice and storage status (#2077); the browser has none. */}
            {platform.SignInKeep === undefined ? null : <platform.SignInKeep />}
            <button type="submit" aria-busy={checking}>
              {checking ? 'Checking…' : 'Sign in'}
            </button>
            {platform.name === 'desktop' ? null : (
              <p className="hint">Your browser’s password manager can save and fill this sign-in.</p>
            )}
          </form>
          <a
            ref={forgotLink}
            className="forgot-password-link"
            href={forgotPasswordHash}
            onClick={() => {
              recoveryName.current = nameField.current?.value ?? '';
            }}
          >
            Forgot password?
          </a>
          <p className="hint">Without a password yet, ask an operator for a sign-in link.</p>
        </section>
      ) : null}
      <details
        className="operator-signin"
        open={operatorForced || operatorOpen}
        onToggle={(event) => {
          const details = event.currentTarget;
          if (operatorForced) details.open = true;
          else setOperatorOpen(details.open);
        }}
      >
        <summary onClick={(event) => {
          if (operatorForced || event.currentTarget.parentElement?.hasAttribute('open')) return;
          // Record the opening before the browser dispatches the queued toggle.
          if (checking && passwordSubmitted.current) setDismissedPasswordLine(pendingPasswordRefusal);
          else if (passwordError !== undefined) setDismissedPasswordLine(passwordError);
        }}>
          Operator or script?
        </summary>
        <section aria-labelledby="credential-heading" className="credential-signin">
          <h2 id="credential-heading">Operators and scripts</h2>
          <p className="hint">
            An operator signs in above, with a name, a password and a code from an authenticator app. A credential pasted here
            is a script’s: no password or code is checked, so it is never an operator’s sign-in.
          </p>
          {onSetup === undefined || insecure ? null : (
            <div className="actions">
              <button type="button" onClick={onSetup}>
                Set up an operator account
              </button>
            </div>
          )}
          <form onSubmit={submit}>
            <label htmlFor="credential">Credential</label>
            <p id="credential-help" className="hint">
              Paste the credential an operator issued to you. People sign in with a name and a password above.
            </p>
            <input
              id="credential"
              ref={field}
              type="password"
              autoComplete="off"
              autoCapitalize="off"
              autoCorrect="off"
              spellCheck={false}
              aria-describedby="credential-help"
            />
            <button type="submit" aria-busy={checking}>
              {checking ? 'Checking…' : 'Use credential'}
            </button>
            {notice === 'held' && (
              <button type="button" onClick={onForget}>
                Forget the stored sign-in
              </button>
            )}
            <p role="status" className="notice">
              {credentialLine ?? ''}
            </p>
          </form>
        </section>
      </details>
      <ServerVersion className="hint" beforeVersion={({ downloadPage }) => {
        if (platform.name !== 'browser' || !downloadPage) return null;
        const device = browserDownloadPlatform();
        if (device === 'choose') return <a className="get-app-link" href={downloadChoicePath}>Get Conch for Android or desktop</a>;
        return <a className="get-app-link" href={downloadPagePath}>{device === 'android' ? 'Get the Conch Android app' : 'Get the app'}</a>;
      }} />
    </main>
  );
}

// typedCode is a typed code as it is sent: six digits, as an authenticator
// shows them, spaces allowed between; null for anything else.
export function typedCode(typed: string): string | null {
  const digits = typed.replace(/\s+/g, '');
  return new RegExp(`^\\d{${String(api.codeDigits)}}$`).test(digits) ? digits : null;
}

// CodeSignIn is the second step of an operator's sign-in: the code from the
// authenticator app, for the name whose password was right. Nothing else of
// the page is shown, and nobody is signed in until the code is accepted. The
// code is in its field alone, never in the page's state, and the field is
// emptied as it is sent. The step ends by itself when the challenge does.
function CodeSignIn({
  origin,
  step,
  insecure,
  onCode,
  onCodeOver,
}: {
  readonly origin: string;
  readonly step: CodeStep;
  readonly insecure: boolean;
  readonly onCode: ((code: string, keep?: boolean) => void) | undefined;
  readonly onCodeOver: ((over: boolean) => void) | undefined;
}) {
  const field = useRef<HTMLInputElement>(null);
  const [local, setLocal] = useState<string | null>(null);

  useEffect(() => {
    field.current?.focus();
  }, [step.line]);

  // Out of time, the challenge is of no more use: the password comes first
  // again, before a code is typed in vain.
  useEffect(() => {
    const wait = Math.min(Math.max(0, Date.parse(step.until) - Date.now()), 2 ** 31 - 1);
    const timer = window.setTimeout(() => onCodeOver?.(true), wait);
    return () => {
      window.clearTimeout(timer);
    };
  }, [step.until, onCodeOver]);

  function send(event: SyntheticEvent<HTMLFormElement>) {
    event.preventDefault();
    const input = field.current;
    if (input === null || step.checking) return;
    const code = typedCode(input.value);
    input.value = '';
    if (code === null) {
      setLocal(`Type the ${String(api.codeDigits)} digits your authenticator app shows for this server.`);
      input.focus();
      return;
    }
    setLocal(null);
    if (platform.name === 'desktop' && new FormData(event.currentTarget).has('keep-signed-in')) onCode?.(code, true);
    else onCode?.(code);
  }

  const until = new Date(step.until);
  return (
    <main className="signin">
      <h1>Conch</h1>
      <p>
        Server: <code>{origin}</code>
      </p>
      <section aria-labelledby="code-heading">
        <h2 id="code-heading">Sign in: your code</h2>
        {insecure ? (
          <p className="notice insecure">{insecureLine}</p>
        ) : (
          <form onSubmit={send}>
            <p>
              The password for <strong>{step.name}</strong> was right. You are not signed in yet: type the code your
              authenticator app shows now.
            </p>
            <label htmlFor="signin-code">Code from your authenticator app</label>
            <input
              id="signin-code"
              ref={field}
              type="text"
              inputMode="numeric"
              autoComplete="one-time-code"
              autoCapitalize="off"
              autoCorrect="off"
              spellCheck={false}
              aria-describedby="signin-code-help"
            />
            <p id="signin-code-help" className="hint">
              This step ends at <time dateTime={step.until}>{timeWithSeconds(until)}</time>; after that, sign in with
              your password again. Lost your authenticator? Recovery happens on the server’s host: conchd operator recover.
            </p>
            {platform.SignInKeep === undefined ? null : <platform.SignInKeep operator checking={step.checking} />}
            <button type="submit" aria-busy={step.checking}>
              {step.checking ? 'Checking…' : 'Sign in'}
            </button>
            <button
              type="button"
              onClick={() => {
                onCodeOver?.(false);
              }}
            >
              Start again
            </button>
          </form>
        )}
        <p role="alert" className="notice">
          {local ?? step.line ?? ''}
        </p>
      </section>
      <ServerVersion className="hint" />
    </main>
  );
}

export function SignInComplete({ origin, line, onContinue }: { readonly origin: string; readonly line: string; readonly onContinue: () => void }) {
  const button = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => {
    button.current?.focus();
  }, []);
  return (
    <main className="signin">
      <h1>Conch</h1>
      <p>Server: <code>{origin}</code></p>
      <section aria-labelledby="sign-in-complete">
        <h2 id="sign-in-complete">Signed in</h2>
        <p id="sign-in-complete-status" role="status" className="notice">{line}</p>
        <button ref={button} type="button" aria-describedby="sign-in-complete-status" onClick={onContinue}>Continue</button>
      </section>
      <ServerVersion className="hint" />
    </main>
  );
}
