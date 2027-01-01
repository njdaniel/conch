// The landing page of a member link (issues #440, #990): who invited you and
// where you land, then how to join with it, then the lobby. The link is
// previewed through POST /v2/invites/preview and makes an account (a name and
// a password together) through POST /v2/invites/redeem. Guests are removed
// for now (issue #1005), so the page offers an account when the server's
// preview says the link allows it. First choose whether to sign in or make
// an account; the page never routes to the guest flow. The code is a prop
// held in memory by App, sent only in request bodies, and never rendered:
// nothing on this page shows it. The one other place it goes is the
// conch:// link of the "Open in the desktop app" button
// (issue #1592), made at the click and handed to the platform; it is not in
// the page, and the page never navigates there by itself.
import { useEffect, useRef, useState } from 'react';
import * as api from './api';
import { CreateAccount, type AccountProblem } from './CreateAccount';
import { platform } from './platform';
import { desktopInviteLink } from './route';
import type { InvitePreviewV2 } from './schema/invite';
import type { WhoAmIResponseV1 } from './schema/principal';
import { isNameMessage, nameRefusalLine } from './nameRefusal';
import { noAnswer } from './noAnswer';
import { ServerVersion } from './ServerVersion';
import { noticeText } from './state/auth';
import { fallbackChannel } from './state/channels';
import { insecureLine, needsHttps } from './transport';
import { dateTimeOf } from './time';

// The one answer for a code that is unknown, used, expired or closed. The
// server does not say which, so neither does the page. Someone who joined from
// a personal link and comes back to it signs in with their name and password,
// or, without one, needs a sign-in link (issue #593); the heading says the
// rest, in other words.
export const noLongerWorks = 'Ask the person who sent it for a new one. If you already joined from this link, sign in instead.';
export const goneHeading = "This link can't be used";

// waitWords says how long Retry-After asks the page to wait, in words.
export function waitWords(seconds: number | undefined): string {
  if (seconds === undefined) return 'a few minutes';
  if (seconds < 60) return seconds === 1 ? '1 second' : `${String(seconds)} seconds`;
  const minutes = Math.ceil(seconds / 60);
  return minutes === 1 ? '1 minute' : `${String(minutes)} minutes`;
}

// serverLine is the server's own line for a request it could not take, as a
// sentence: its schema messages name the rule broken.
export function serverLine(message: string | undefined, fallback: string): string {
  const line = (message ?? '').replace(/^schema:\s*/, '');
  if (line === '') return fallback;
  return `${line.charAt(0).toUpperCase()}${line.slice(1)}${/[.!?]$/.test(line) ? '' : '.'}`;
}

// What the page says when the server refuses a password
// because the connection is not HTTPS (design §5.4): what the operator has to
// do, not just that it failed.
export const httpsRequiredLine =
  'The server takes passwords only over HTTPS, and it does not see this connection as HTTPS. Ask the operator to serve Conch over HTTPS. Behind a reverse proxy, conchd must be started with --trusted-proxies naming the proxy, and the proxy must set X-Forwarded-Proto.';

// A refusal of the server's, as the invite, joining and sign-in calls give it.
export type Refusal = { readonly failure: api.ApiFailure; readonly code?: string; readonly message?: string; readonly retryAfter?: number };

// refusalLine is the plain words for an invite the server would not preview
// or redeem, and for the refusals every joining route shares. No answer to
// the making of an account is joinProblem's.
export function refusalLine(result: Refusal): string {
  if (result.failure === 'network') return 'Cannot reach the server. Check your connection and try again.';
  switch (result.code) {
    case 'invite_invalid':
      return noLongerWorks;
    case 'invites_paused':
      return 'Invites are paused on this server for now. Try the link again later.';
    case 'rate_limited':
      return `Too many tries from your network. Try again in ${waitWords(result.retryAfter)}.`;
    case 'https_required':
      return httpsRequiredLine;
    case 'accounts_require_auth':
      return 'This server runs without sign-in, so it has no accounts.';
    default:
      return 'The server gave an unexpected reply. Try again.';
  }
}

// accountRefusal is the plain words for a refusal of an account by the
// server, whichever route was making it, and the field it is about; null
// when the refusal is not about the account itself.
export function accountRefusal(result: Refusal): AccountProblem | null {
  switch (result.code) {
    case 'principal_exists':
      return { line: 'That name is taken. Choose another.', field: 'name' };
    case 'password_unacceptable':
      return { line: 'That password is too common, a repeated pattern such as aaaa, blank, or has your name in it. Choose another.', field: 'password' };
    case 'invalid_request':
      // A refusal of the name never shows the server's own words: they speak
      // of a "principal name" (issue #1082).
      if (isNameMessage(result.message)) return { line: nameRefusalLine(result.message), field: 'name' };
      // Nor any other of its words: a password rule is matched on its words
      // and said in the page's own, and anything else gets one fixed line.
      if (/password/i.test(result.message ?? '')) return { line: 'That password cannot be used. Choose another.', field: 'password' };
      return { line: 'The server did not accept that name or password. Check both and try again.', field: 'name' };
    case 'joining_closed':
      return { line: 'Accounts cannot be made here now.' };
    case 'joining_paused':
      return { line: 'Joining is paused on this server for now. Try again later.' };
    case 'https_required':
      return { line: httpsRequiredLine };
    default:
      return null;
  }
}

// joinProblem is what the page says when an account was not made for certain,
// by an invite or from the front door. lost holds the names that were sent
// and got no answer, and is added to here: any of them may be an account by
// now, so "taken" may speak of the person's own (issue #3932).
export function joinProblem(result: Refusal, name: string, lost: Set<string>): AccountProblem {
  const same = name.normalize('NFC').toLowerCase();
  if (result.failure === 'network') {
    lost.add(same);
    return {
      line: noAnswer('your account was made', 'Try signing in with the name and password you just chose. If that fails, create the account again.'),
      signIn: true,
    };
  }
  const refused = accountRefusal(result) ?? { line: refusalLine(result) };
  if (result.code !== 'principal_exists' || !lost.has(same)) return refused;
  return { ...refused, line: `${refused.line} It may be the account you just made: then sign in with it.`, signIn: true };
}

// heldLine is said when this browser holds a sign-in that could not be
// checked. Once the server answers, a reload says whose it is and offers to
// sign it out, as for anyone signed in here.
export const heldLine =
  'This browser holds another sign-in that could not be checked. Reload the page when the server can be reached: it will say who is signed in here and offer to sign them out before you join.';

// What a link lets a new person do now, from its preview: make an account,
// or nothing. Guests are removed for now (issue #1005): whatever the server
// says of guests, this page offers none.
interface Offer {
  readonly account: boolean;
  readonly paused: boolean;
}

function offerOf(preview: InvitePreviewV2): Offer {
  return { account: preview.join.account, paused: preview.join.paused === true };
}

// channelWords names an invite's channels in a sentence: "#red and #blue".
export function channelWords(channels: readonly string[]): string {
  const named = channels.map((c) => `#${c}`);
  if (named.length <= 1) return named.join('');
  return `${named.slice(0, -1).join(', ')} and ${named[named.length - 1] ?? ''}`;
}

type Preview =
  | { readonly state: 'loading' }
  | { readonly state: 'ready'; readonly preview: InvitePreviewV2 }
  // gone is the invite that no longer works: nothing on the page can help,
  // and only someone signed in here has somewhere to go back to.
  | { readonly state: 'refused'; readonly line: string; readonly gone: boolean };

export function Invite({
  origin,
  inviteCode,
  signedInAs,
  unchecked,
  onNewPerson,
  onBack,
  onJoined,
  onSignIn,
}: {
  readonly origin: string;
  readonly inviteCode: string;
  // The name of whoever is signed in on this page, or null.
  readonly signedInAs: string | null;
  // Whether this browser holds another sign-in that could not be checked (the
  // server did not answer when the page loaded). Redeeming would write over
  // it, so the page does not offer to.
  readonly unchecked: boolean;
  // Signs whoever is signed in out, first, and resolves to whether the server
  // was told (as signOut does).
  readonly onNewPerson: () => Promise<boolean>;
  readonly onBack: () => void;
  // The joiner, and the channel they land in: #general when the invite grants
  // it, else the first channel it grants. principal is null when the account
  // was made but whoami did not answer: App asks again.
  readonly onJoined: (principal: WhoAmIResponseV1 | null, channel: string | undefined) => void;
  // Sign in to an existing account instead, which uses nothing of the
  // invite: App says afterwards if that account is not in the invite's
  // channels.
  readonly onSignIn: (channels: readonly string[], inviter: string) => void;
}) {
  const [preview, setPreview] = useState<Preview>({ state: 'loading' });
  const [attempt, setAttempt] = useState(0);
  const [busy, setBusy] = useState(false);
  // Making an account starts only after the person chooses it.
  const [makingAccount, setMakingAccount] = useState(false);
  const [problem, setProblem] = useState<AccountProblem | null>(null);
  const [untold, setUntold] = useState(false);
  // Redeeming found another sign-in held here after all.
  const [held, setHeld] = useState(false);
  // The names that were sent with this invite and got no answer.
  const lost = useRef(new Set<string>());
  const heading = useRef<HTMLHeadingElement>(null);

  useEffect(() => {
    setMakingAccount(false);
    setProblem(null);
    lost.current.clear();
  }, [inviteCode]);

  useEffect(() => {
    let live = true;
    setPreview({ state: 'loading' });
    void api.previewMemberLink(inviteCode).then((result) => {
      if (!live) return;
      if (result.ok) setPreview({ state: 'ready', preview: result.value });
      else setPreview({ state: 'refused', line: refusalLine(result), gone: result.code === 'invite_invalid' });
    });
    return () => {
      live = false;
    };
  }, [inviteCode, attempt]);

  useEffect(() => {
    if (preview.state !== 'ready' || !makingAccount) heading.current?.focus();
  }, [preview.state, makingAccount]);

  const ready = preview.state === 'ready' ? preview.preview : null;
  const offer = ready === null ? null : offerOf(ready);
  // A page on plain HTTP beyond this machine offers no form that would send
  // a password (design §5.4): the server would refuse it,
  // but only after the password had crossed the network.
  const insecure = needsHttps(origin);
  const way = offer === null || insecure ? null : offer.account ? 'account' : null;

  const canChoose = way === 'account' && offer?.paused === false;

  // Only where the platform can hand a conch:// link to an installed app: the
  // browser. The desktop app is the app, and has no such button.
  const canOpenDesktop = platform.services.openDesktopApp !== undefined;

  function openInDesktop() {
    platform.services.openDesktopApp?.(desktopInviteLink(origin, inviteCode));
  }

  function newPerson() {
    if (busy) return;
    setBusy(true);
    void onNewPerson().then((told) => {
      setBusy(false);
      setUntold(!told);
    });
  }

  // joinedOr finishes a redemption that went through, or says why it did
  // not; refused is what to do with a refusal of the server's that is not
  // about the invite itself.
  function joinedOr(result: api.RedeemResult, refused: (r: api.InviteRefusal) => void) {
    if (ready === null) return;
    if (result.ok) {
      onJoined(result.value, fallbackChannel(ready.channels));
      return;
    }
    switch (result.failure) {
      case 'held':
        setHeld(true);
        return;
      case 'unchecked':
        onJoined(null, fallbackChannel(ready.channels));
        return;
      case 'unkept':
        setPreview({
          state: 'refused',
          line: 'You joined, but this browser will not let the page keep your sign-in. Allow this site to keep data, then sign in, or ask for a new invite.',
          gone: true,
        });
        return;
      case 'unauthorized':
      case 'network':
      case 'invalid':
        break;
    }
    if (result.code === 'invite_invalid') {
      const may = lost.current.size === 0 ? '' : 'Your last try, which got no answer, may have made your account: sign in with the name and password you chose. ';
      setPreview({ state: 'refused', line: `${may}${noLongerWorks}`, gone: true });
    } else refused(result);
  }

  function createAccount(name: string, password: string) {
    if (busy || ready === null || insecure) return;
    setBusy(true);
    setProblem(null);
    void api.redeemInvite(inviteCode, name, password).then((result) => {
      setBusy(false);
      joinedOr(result, (refusal) => {
        setProblem(
          refusal.code === 'joining_closed'
            ? { line: 'This invite cannot be used to make an account.' }
            : joinProblem(refusal, name, lost.current),
        );
      });
    });
  }

  return (
    <main className="signin invite" aria-labelledby="invite-heading">
      <h1 id="invite-heading" ref={heading} tabIndex={-1}>
        {preview.state === 'refused' && preview.gone ? goneHeading : 'You are invited to Conch'}
      </h1>
      <p>
        Server: <code>{origin}</code>
      </p>
      {preview.state === 'loading' ? <p role="status">Checking the invite…</p> : null}
      {preview.state === 'refused' ? (
        <>
          <p role="alert" className="notice">
            {preview.line}
          </p>
          {/* A person who came by an invite never had a credential to type:
              with nobody signed in, going back leads to the sign-in page. */}
          {preview.gone ? (
            <div className="actions">
              <button type="button" onClick={onBack}>
                {signedInAs === null ? 'Sign in' : 'Back to Conch'}
              </button>
            </div>
          ) : (
            <div className="actions">
              <button
                type="button"
                onClick={() => {
                  setPreview({ state: 'loading' });
                  setAttempt((n) => n + 1);
                }}
              >
                Try again
              </button>
              <button type="button" onClick={onBack}>
                Go back
              </button>
            </div>
          )}
        </>
      ) : null}
      {ready === null || offer === null ? null : (
        <>
          <dl className="invite-preview" aria-label="What the invite gives">
            <dt>Invited by</dt>
            <dd>{ready.inviter}</dd>
            <dt>Channels</dt>
            <dd>
              <ul className="invite-channels">
                {ready.channels.map((channel) => (
                  <li key={channel}>#{channel}</li>
                ))}
              </ul>
            </dd>
            <dt>Expires</dt>
            <dd>
              {ready.expires_at === undefined ? (
                'Does not expire'
              ) : (
                <time dateTime={ready.expires_at}>{dateTimeOf(ready.expires_at)}</time>
              )}
            </dd>
          </dl>
          {signedInAs !== null ? (
            <>
              <p>
                You are signed in here as <strong>{signedInAs}</strong>. This invite is for someone new: it does not add{' '}
                {signedInAs} to {channelWords(ready.channels)}. If {signedInAs} should be there, ask {ready.inviter} to add
                you. Continuing as a new person signs {signedInAs} out of this browser.
              </p>
              <div className="actions">
                <button type="button" onClick={newPerson} aria-busy={busy}>
                  Continue as a new person
                </button>
                <button type="button" onClick={onBack}>
                  Go back
                </button>
              </div>
            </>
          ) : unchecked || held ? (
            <>
              <p role="alert" className="notice">
                {heldLine}
              </p>
              <div className="actions">
                <button type="button" onClick={onBack}>
                  Go back
                </button>
              </div>
            </>
          ) : (
            <>
              {untold ? <p className="notice">{noticeText('untold')}</p> : null}
              {insecure ? (
                <p className="notice insecure">{insecureLine}</p>
              ) : offer.paused ? (
                <p className="notice">Joining through this invite is paused for now. Try the link again later.</p>
              ) : !offer.account ? (
                <p className="notice">This invite cannot be used to join right now. Ask {ready.inviter} for another way in.</p>
              ) : null}
              {canChoose && !makingAccount ? (
                <>
                  <p>Do you already have an account on this server?</p>
                  <div className="actions invite-choice">
                    <button
                      type="button"
                      onClick={() => {
                        onSignIn(ready.channels, ready.inviter);
                      }}
                    >
                      Sign in
                    </button>
                    <button
                      type="button"
                      onClick={() => {
                        setMakingAccount(true);
                      }}
                    >
                      Create an account
                    </button>
                  </div>
                  <p className="hint">
                    Signing in does not use this invite or add you to its channels. Ask {ready.inviter} or an operator to
                    add you to {channelWords(ready.channels)}.
                  </p>
                </>
              ) : null}
              {canChoose && makingAccount ? (
                <CreateAccount
                  purpose="invite"
                  busy={busy}
                  problem={problem}
                  onSubmit={createAccount}
                  onSignIn={() => { onSignIn(ready.channels, ready.inviter); }}
                  onCancel={() => {
                    if (busy) return;
                    setProblem(null);
                    setMakingAccount(false);
                  }}
                />
              ) : null}
              {!canChoose || makingAccount ? (
                <p className="hint">
                  Already have an account?{' '}
                  <button
                    type="button"
                    className="link"
                    onClick={() => {
                      onSignIn(ready.channels, ready.inviter);
                    }}
                  >
                    Sign in instead
                  </button>
                  . Signing in does not use this invite or add you to its channels.
                </p>
              ) : null}
            </>
          )}
          {canOpenDesktop ? (
            <p className="hint desktop-open">
              Have the Conch desktop app?{' '}
              <button type="button" className="link" onClick={openInDesktop}>
                Open in the desktop app
              </button>
              . If nothing happens, it is not installed here; carry on in this page.
            </p>
          ) : null}
        </>
      )}
      <ServerVersion className="hint" />
    </main>
  );
}
