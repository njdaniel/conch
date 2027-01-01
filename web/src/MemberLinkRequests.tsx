// "Ask for a link" (Permissions V2 B2b, issue #2949): a member who may not make
// member links (the right is off, or an operator turned their invites off)
// asks for one. A holder of manage_members decides in the server's link-request
// channel, which is a normal approval card and needs nothing here. Once it is
// approved the requester claims the link, once, and the page shows it exactly as
// a link just made is shown: only now, with Copy and Done, and kept nowhere.
//
// The page lists the caller's own requests and says each one's state in plain
// words. When the server names no link-request channel it is not taking requests
// and the page says so instead of showing the form. Every refusal is said in the
// page's own words by its code: the server's message is never shown. The limits
// on a request (its note, how many people, how long) are the server's, and its
// answer is what the form is held to.
import { useCallback, useEffect, useRef, useState, type SyntheticEvent } from 'react';
import * as api from './api';
import { busyButton } from './busyButton';
import { waitWords } from './Invite';
import { platform } from './platform';
import { inviteLink } from './route';
import type { MemberLinkRequestV1 } from './schema/generated';
import { dateTimeOf } from './time';

const day = 24 * 60 * 60;

// How long an approved link lasts once it is made. The marked one is the
// server's own default, so it is sent as nothing at all.
const lifetimes: readonly { readonly label: string; readonly seconds: number; readonly isDefault?: true }[] = [
  { label: '1 day', seconds: day },
  { label: '3 days', seconds: 3 * day },
  { label: '7 days', seconds: 7 * day, isDefault: true },
];
const defaultLifetime = '7 days';

// How many people the link may admit: one to five. The marked one is the
// server's default and is sent as nothing; the server decides again.
const peopleChoices: readonly string[] = ['1', '2', '3', '4', '5'];
const defaultPeople = '5';

export const requestsOffLine = 'This server is not taking requests for invite links. Ask someone who can make one to send you the link.';

const requestRefusals: Readonly<Record<string, string>> = {
  link_requests_off: requestsOffLine,
  link_request_not_needed: 'You may make invite links yourself: make one directly.',
  link_request_open: 'You already have a request waiting, or have asked as often as you may today. Try again when it is settled, or tomorrow.',
  channel_archived: 'The channel that takes these requests is archived, so it cannot be asked. Tell an operator.',
  invalid_request: 'The server did not accept that request. Check the note.',
  human_required: 'Only people ask for invite links.',
  forbidden: 'The server does not allow you to ask for a link.',
  permission_denied: 'The server does not allow you to ask for a link.',
};

const claimRefusals: Readonly<Record<string, string>> = {
  link_request_not_found: 'That request is gone.',
  approval_not_approved: 'That request has not been approved.',
  approval_run_window_passed: 'The time to get this link has passed. Ask again.',
  approval_already_run: 'That link was already claimed. It is shown only once, to you, when you get it.',
  invite_not_allowed: 'The link cannot be made now: the person who approved it can no longer approve, or your invites were turned off since.',
  invite_allowance_exceeded: 'You already have as many open links as you may. Close one, or wait until one expires.',
  invites_paused: 'Invites are paused on this server for now.',
  invite_kind_retired: 'This server no longer makes that kind of invite.',
};

type Refused = { readonly failure: api.ApiFailure; readonly code?: string; readonly retryAfter?: number };

// lineFor is the plain words for a refusal, from a table of codes.
function lineFor(result: Refused, table: Readonly<Record<string, string>>, fallback: string): string {
  if (result.failure === 'network') return 'Cannot reach the server. Try again.';
  if (result.code === 'rate_limited') return `Too many tries. Try again in ${waitWords(result.retryAfter)}.`;
  return (result.code === undefined ? undefined : table[result.code]) ?? fallback;
}

// stateLine is what has become of a request, in words.
function stateLine(request: MemberLinkRequestV1): string {
  switch (request.state) {
    case 'pending':
      return 'Waiting for a decision';
    case 'approved':
      return request.claim_by === undefined ? 'Approved: get the link' : `Approved: get the link by ${dateTimeOf(request.claim_by)}`;
    case 'refused':
      return 'Refused';
    case 'expired':
      return 'Expired: it was not decided or claimed in time';
    case 'claimed':
      return request.claimed_at === undefined ? 'The link was claimed' : `The link was claimed on ${dateTimeOf(request.claimed_at)}`;
    default:
      // A state a newer server sent, shown by its name.
      return request.state;
  }
}

// limitsOf says what the request asked for, from what the server kept of it.
// The console's Requests section (issue #3256) says it in the same words.
export function limitsOf(request: Pick<MemberLinkRequestV1, 'max_uses' | 'expires_in_seconds'>): string {
  const people = request.max_uses === 1 ? '1 person' : `${String(request.max_uses)} people`;
  const days = request.expires_in_seconds / day;
  const lasts = Number.isInteger(days) && days >= 1 ? `${String(days)} ${days === 1 ? 'day' : 'days'}` : `${String(Math.round(request.expires_in_seconds / 3600))} hours`;
  return `${people}, lasts ${lasts}`;
}

type Listing =
  | { readonly state: 'loading' }
  | { readonly state: 'failed' }
  | { readonly state: 'shown'; readonly requests: readonly MemberLinkRequestV1[]; readonly on: boolean };

export function MemberLinkRequests({ origin, onUnauthorized }: { readonly origin: string; readonly onUnauthorized: () => void }) {
  const [listing, setListing] = useState<Listing>({ state: 'loading' });
  const [note, setNote] = useState('');
  const [lifetime, setLifetime] = useState(defaultLifetime);
  const [people, setPeople] = useState(defaultPeople);
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);
  const [claiming, setClaiming] = useState<number | null>(null);
  const [claimProblem, setClaimProblem] = useState<string | null>(null);
  // The link just claimed: shown until Done, and never again. It is the only
  // place this component holds a code, and it holds it as a link.
  const [link, setLink] = useState<{ readonly url: string; readonly id: number } | null>(null);
  const [copied, setCopied] = useState<'no' | 'yes' | 'failed'>('no');
  const sending = useRef(false);
  const claimingNow = useRef(false);
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);

  const refresh = useCallback(() => {
    void api.memberLinkRequests().then((result) => {
      if (!alive.current) return;
      if (result.ok) setListing({ state: 'shown', requests: result.value.requests, on: result.value.requests_on });
      else if (result.failure === 'unauthorized') onUnauthorized();
      else setListing({ state: 'failed' });
    });
  }, [onUnauthorized]);
  useEffect(() => {
    refresh();
  }, [refresh]);

  function ask(event: SyntheticEvent) {
    event.preventDefault();
    if (busy || sending.current) return;
    sending.current = true;
    const chosen = lifetimes.find((l) => l.label === lifetime);
    const text = note.trim();
    setBusy(true);
    setProblem(null);
    void api
      .askForMemberLink({
        ...(text === '' ? {} : { note: text }),
        ...(people === defaultPeople ? {} : { max_uses: Number(people) }),
        ...(chosen === undefined || chosen.isDefault === true ? {} : { expires_in_seconds: chosen.seconds }),
      })
      .then((result) => {
        sending.current = false;
        if (!alive.current) return;
        setBusy(false);
        if (result.ok) {
          setNote('');
          refresh();
        } else if (result.failure === 'unauthorized') onUnauthorized();
        else {
          setProblem(lineFor(result, requestRefusals, 'The server refused the request.'));
          // Learn what the server now says: requests may be off, or one open.
          if (result.code === 'link_requests_off' || result.code === 'link_request_open') refresh();
        }
      });
  }

  function claim(id: number) {
    if (claimingNow.current) return;
    claimingNow.current = true;
    setClaiming(id);
    setClaimProblem(null);
    void api.claimMemberLink(id).then((result) => {
      claimingNow.current = false;
      if (!alive.current) return;
      setClaiming(null);
      if (result.ok) {
        const claimed = result.value;
        setLink({ url: inviteLink(origin, claimed.code), id: claimed.invite.id });
        setCopied('no');
        refresh();
      } else if (result.failure === 'unauthorized') onUnauthorized();
      else {
        setClaimProblem(lineFor(result, claimRefusals, 'The server refused to give the link.'));
        refresh();
      }
    });
  }

  function copy() {
    if (link === null) return;
    try {
      void platform.services.copyText(link.url).then(
        () => {
          setCopied('yes');
        },
        () => {
          setCopied('failed');
        },
      );
    } catch {
      // No clipboard here (a page not served over https): select it by hand.
      setCopied('failed');
    }
  }

  if (listing.state === 'loading') return <p className="hint">Reading your requests…</p>;
  if (listing.state === 'failed') {
    return (
      <div className="notice" role="status">
        <p>Could not read your link requests.</p>
        <button type="button" onClick={refresh}>
          Try again
        </button>
      </div>
    );
  }

  const waiting = listing.requests.some((r) => r.state === 'pending' || r.state === 'approved');
  return (
    <section className="invite-requests" aria-label="Ask for an invite link">
      {link === null ? null : (
        <div className="invite-link" role="group" aria-label="Your invite link">
          <p>
            <strong>Anyone with this link can join</strong>, until it expires or is used up. It is shown only now: copy it and send it to
            the people you are inviting.
          </p>
          <input
            type="text"
            readOnly
            value={link.url}
            aria-label="Invite link"
            onFocus={(event) => {
              event.currentTarget.select();
            }}
          />
          <div className="actions">
            <button type="button" onClick={copy}>
              Copy link
            </button>
            <button
              type="button"
              onClick={() => {
                setLink(null);
                refresh();
              }}
            >
              Done
            </button>
          </div>
          <p role="status" className="hint">
            {copied === 'yes' ? 'Copied.' : copied === 'failed' ? 'Could not copy: select the link and copy it.' : ''}
          </p>
        </div>
      )}
      {listing.on ? (
        waiting ? (
          <p className="hint">You have a request open. You can ask again when it is settled.</p>
        ) : (
          <form className="invite-form" onSubmit={ask}>
            <p className="hint">Ask for an invite link. Someone who can approve it will see your request, and you can then get the link here.</p>
            <label>
              Why do you need it? (optional){' '}
              <textarea
                value={note}
                onChange={(event) => {
                  setNote(event.target.value);
                }}
              />
            </label>
            <label>
              Number of people{' '}
              <select
                value={people}
                onChange={(event) => {
                  setPeople(event.target.value);
                }}
              >
                {peopleChoices.map((n) => (
                  <option key={n} value={n}>
                    {n}
                  </option>
                ))}
              </select>
            </label>
            <label>
              Lasts{' '}
              <select
                value={lifetime}
                onChange={(event) => {
                  setLifetime(event.target.value);
                }}
              >
                {lifetimes.map((l) => (
                  <option key={l.label} value={l.label}>
                    {l.label}
                  </option>
                ))}
              </select>
            </label>
            <div className="actions">
              <button type="submit" {...busyButton(busy)}>
                {busy ? 'Asking…' : 'Ask for a link'}
              </button>
            </div>
            {problem === null ? null : (
              <p role="alert" className="error">
                {problem}
              </p>
            )}
          </form>
        )
      ) : (
        <p className="notice" role="status">
          {requestsOffLine}
        </p>
      )}
      {claimProblem === null ? null : (
        <p role="alert" className="error">
          {claimProblem}
        </p>
      )}
      {listing.requests.length === 0 ? null : (
        <>
          <h3>Your requests</h3>
          <ul className="invite-list">
            {listing.requests.map((request) => (
              <li key={request.id}>
                <p>
                  <strong>{stateLine(request)}</strong>
                  {` · asked ${dateTimeOf(request.created_at)} · ${limitsOf(request)}`}
                </p>
                {request.note === undefined || request.note === '' ? null : <p className="hint">{request.note}</p>}
                {request.requester_braked === true ? (
                  <p className="hint">
                    {`Your invite permission was turned off${request.braked_by_name === undefined ? '' : ` by ${request.braked_by_name}`}${request.braked_at === undefined ? '' : ` on ${dateTimeOf(request.braked_at)}`}.`}
                  </p>
                ) : null}
                {request.state === 'approved' ? (
                  <button
                    type="button"
                    disabled={claiming !== null && claiming !== request.id}
                    {...busyButton(claiming === request.id)}
                    onClick={() => {
                      claim(request.id);
                    }}
                  >
                    {claiming === request.id ? 'Getting the link…' : 'Get the link'}
                  </button>
                ) : null}
              </li>
            ))}
          </ul>
        </>
      )}
    </section>
  );
}
