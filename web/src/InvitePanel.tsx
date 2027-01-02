// "Invite someone" (issues #440, #990, ADR-013): member links. Every member
// whose make-member-links right is on makes one, with an optional expiry and
// use limit; the link lands a newcomer in the server's default channels and
// grants nothing else. No expiry named means the server's default (7 days);
// "never expires" is offered to someone who holds manage_members alone, and the
// server decides again. The panel lists the person's own links with their uses
// and joiners, shows who joined through each, and closes them. The new link is
// the one place the page shows an invite code, once, to its maker.
//
// A member whose right is off is told why and is not offered the form. A
// holder of manage_members also gets "Disable joiners" on a link; a member does
// not (design O2). Every refusal is said in the page's own words by its code:
// the server's message is never shown.
//
// Opened from a channel, a holder of manage_channels is also offered "Also add
// them to #<channel>" (issue #2910): the link then names that channel as its
// landing channel (ADR-014 O5), which the server takes in place of the default
// channels. The server's rule is the maker's manage_channels alone, checked
// when the link is made and again when it is used; it does not check that the
// maker is in the channel. The page is narrower: it offers only the channel
// the panel was opened from, which comes from the person's own channel list.
// It is on by default for a private channel.
// Anyone else, a channel manager included (a Permissions V2 question, #2265),
// is shown the step to add the person after they join, as before.
import { useCallback, useContext, useEffect, useId, useRef, useState, type SyntheticEvent } from 'react';
import * as api from './api';
import { busyButton } from './busyButton';
import { DESKTOP_UNAVAILABLE, desktopUnavailableLine } from './appLimit';
import { canDo, lostAnswer, readRefusalLine, writeRefusalLine } from './admin/permissions';
import { clock } from './Conversation';
import { Glyph } from './Icons';
import { waitWords } from './Invite';
import { JoiningSettings } from './joiningSettings';
import { MemberLinkRequests } from './MemberLinkRequests';
import { DrawerOver } from './pageModal';
import { platform } from './platform';
import { inviteLink } from './route';
import type { ChannelV0 } from './schema/channel';
import type { CreateInviteRequestV2 } from './schema/invite';
import type { InviteJoinerV1, InviteV2 } from './schema/permission';
import type { WhoAmIResponseV1 } from './schema/principal';
import { dateTimeOf } from './time';

// How long a link lasts. The marked one is the server's default, sent as no
// expiry at all so the server applies it. Never is offered to a holder of
// manage_members only, and is sent as never_expires.
interface Lifetime {
  readonly label: string;
  readonly seconds?: number;
  readonly isDefault?: true;
  readonly never?: true;
}

const day = 24 * 60 * 60;
const neverLabel = 'Never expires';

const lifetimes: readonly Lifetime[] = [
  { label: '1 day', seconds: day },
  { label: '7 days', seconds: 7 * day, isDefault: true },
  { label: '30 days', seconds: 30 * day },
];
const neverLifetime: Lifetime = { label: neverLabel, never: true };

const defaultLabel = '7 days';

// The most people one link may admit (pkg/schema MaxInviteMaxUses).
const maxUses = 1_000_000;

// An operator's limited link needs no password (issue #2830): it expires
// within 30 days, admits at most limitedUses people and lands in the default
// channels. The server decides; the form starts an operator on one, capped at
// operatorDefaultUses, so the common case never asks. A member's links never
// ask, and a member's form starts uncapped as before.
const limitedUses = 10;
const operatorDefaultUses = '5';
const asksPasswordLine = 'A link for more than 10 people, or one that never expires, asks for your password first.';
// A link that names a landing channel is never limited (issue #2830).
const landingAsksPasswordLine = 'A link that adds people to a channel asks for your password first.';

// An operator can lift the pause, so is told where (issue #909). A member is
// told the plain line, once a refusal has shown it: they have no route to read
// the pause state (F21).
const pausedForMember = 'Invites are paused on this server for now.';
const pausedForOperator = 'Invites are paused on this server. Resume them in Settings → Joining.';

export const brakeOffLine = 'You may not make invite links. An operator has turned that off for you.';

// Said by a refusal's code, in the page's words.
const createRefusals: Readonly<Record<string, string>> = {
  invite_not_allowed: brakeOffLine,
  invite_grant_exceeds_inviter: 'Only someone who may manage channels can make a link that adds people to a channel.',
  invite_allowance_exceeded: 'You already have as many open links as you may. Close one, or wait until one expires.',
  invites_paused: pausedForMember,
  invite_kind_retired: 'This server no longer makes that kind of invite.',
  channel_not_found: 'One of those channels does not exist any more.',
  channel_archived: 'That channel is archived. Restore it first, or make the link without it.',
  human_required: 'Only people make invite links.',
  reauth_required: 'It needs your password first.',
};

type Refused = { readonly failure: api.ApiFailure; readonly code?: string; readonly retryAfter?: number };

// createLine is the plain words when making a link does not get a yes.
function createLine(result: Refused): string {
  if (lostAnswer(result)) return `${writeRefusalLine(result, '', 'the link was made')} It may exist now: look for it below before you make another.`;
  if (result.code === DESKTOP_UNAVAILABLE) return desktopUnavailableLine;
  if (result.code === 'rate_limited') return `You have made too many links for now. Try again in ${waitWords(result.retryAfter)}.`;
  if (result.code === 'invalid_request') return 'The server did not accept those settings. Check the number of people.';
  return (result.code === undefined ? undefined : createRefusals[result.code]) ?? 'The server refused the link.';
}

// otherLine is the words for a close, a read of joiners or a disabling that
// did not go through.
function otherLine(result: Refused, what: string): string {
  if (result.failure === 'network') return readRefusalLine(result, 'Try again.');
  if (result.code === 'permission_denied' || result.code === 'forbidden') return `The server does not allow you to ${what}.`;
  if (result.code === 'invite_not_found') return 'That link is gone.';
  if (result.code === 'reauth_required') return 'It needs your password first.';
  if (result.code === 'rate_limited') return `Too many tries. Try again in ${waitWords(result.retryAfter)}.`;
  return `Could not ${what}.`;
}

// stateOf is what has become of a link, from what the server says of it.
// A link that can still be used reads Unused until someone has used it, and
// Paused while invites are paused. "Open" is also the name of a kind of link,
// so a link never reads Open until it has been used.
function stateOf(invite: InviteV2, now: number, paused: boolean): string {
  if (invite.closed_at !== undefined) return 'Closed';
  if (invite.max_uses !== undefined && invite.uses >= invite.max_uses) return 'Used up';
  if (invite.expires_at !== undefined && Date.parse(invite.expires_at) <= now) return 'Expired';
  if (paused) return 'Paused';
  return invite.uses === 0 ? 'Unused' : 'Open';
}

// A link no one has closed, used up or let expire: Close still applies.
const closable = (state: string) => state === 'Unused' || state === 'Open' || state === 'Paused';

// The one-time copy box also goes away at the first use of a link.
const canCopyLink = (invite: InviteV2, now: number) => invite.uses === 0 && closable(stateOf(invite, now, false));

function usesOf(invite: InviteV2): string {
  return invite.max_uses === undefined ? `${String(invite.uses)} joined` : `${String(invite.uses)} of ${String(invite.max_uses)} joined`;
}

type Joiners =
  | { readonly state: 'loading' }
  | { readonly state: 'shown'; readonly joiners: readonly InviteJoinerV1[] }
  | { readonly state: 'failed'; readonly line: string };

// A question before disabling joiners: how many, from the dry run.
type Asking = { readonly id: number; readonly count: number };

type NewLink = { readonly url: string; readonly id: number; readonly expiresAt?: number | undefined };

// Whether "Also add them to #<channel>" starts on: for a private channel, the
// one a newcomer could not find for themselves.
function landingByDefault(channel: ChannelV0): boolean {
  return channel.visibility === 'private' && channel.default !== true;
}

// The channels a link adds its joiners to, by name, and how many more the
// reader may not see: empty for a link that lands in the defaults alone. An
// invite carries one list (store wireV2): a member link's landing channels,
// which replace the defaults, or a legacy invite's channels, which it grants
// beside them. other_channels counts what was left out of that one list.
function landingOf(invite: InviteV2): string {
  const legacy = invite.legacy === true;
  const named = ((legacy ? invite.channels : invite.landing_channels) ?? []).map((c) => `#${c.name}`);
  const other = invite.other_channels ?? 0;
  if (named.length === 0 && other === 0) return '';
  const others = other === 1 ? '1 other channel' : `${String(other)} other channels`;
  const listed = named.length === 0 ? others : other === 0 ? named.join(', ') : `${named.join(', ')} and ${others}`;
  return `${legacy ? 'also adds them to' : 'adds them to'} ${listed}`;
}

function channelInviteStep(channel: ChannelV0, mayManageChannels: boolean): string | undefined {
  if (channel.visibility === 'private') {
    return channel.manages === true || mayManageChannels
      ? `After they join the server, open #${channel.name} and use Add by name in the Members panel.`
      : `After they join the server, ask a channel manager or operator to add them to #${channel.name}.`;
  }
  if (channel.default === true) return `#${channel.name} is currently a default channel.`;
  if (channel.visibility === 'public') return `After they join the server, they can find #${channel.name} under Browse channels and join it there.`;
  return undefined;
}

export function InvitePanel({
  origin,
  me,
  request,
  onUnauthorized,
}: {
  readonly origin: string;
  readonly me: WhoAmIResponseV1;
  // Opens the panel from outside. The channel is context for the explanation.
  // `n` counts the asks, so asking twice opens it twice.
  readonly request?: { readonly n: number; readonly channel?: ChannelV0 | undefined } | undefined;
  readonly onUnauthorized: () => void;
}) {
  // GET /v1/invites/settings is role-gated (accessOperator), so reading the
  // pause stays by role; lifting it (PUT) needs manage_members: holdsMembers.
  const operator = me.role === 'operator';
  const [open, setOpen] = useState(false);
  const [closedAsk, setClosedAsk] = useState(0);
  const scopeId = useId();
  const toggle = useRef<HTMLButtonElement>(null);
  const [lifetime, setLifetime] = useState(defaultLabel);
  const [capped, setCapped] = useState(operator);
  const [cap, setCap] = useState(operator ? operatorDefaultUses : '10');
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);
  const joining = useContext(JoiningSettings);
  // The link just made: shown until Done, and never again.
  const [link, setLink] = useState<NewLink | null>(null);
  useEffect(() => {
    const expiresAt = link?.expiresAt;
    if (expiresAt === undefined) return;
    let timer: number | undefined;
    function expire(at: number) {
      const left = at - Date.now();
      if (left <= 0) setLink((shown) => shown === link ? null : shown);
      else timer = window.setTimeout(() => { expire(at); }, Math.min(left, 2 ** 31 - 1));
    }
    expire(expiresAt);
    return () => { window.clearTimeout(timer); };
  }, [link]);
  // Whether invites are paused: read by an operator, and for a member the
  // sign is a refusal as paused, since they have no route to read it.
  const [paused, setPaused] = useState(false);
  const [pauseReadFailed, setPauseReadFailed] = useState(false);
  // A member learns of a pause only from a refusal, so what was learnt is
  // forgotten when the panel closes: the next opening asks again.
  useEffect(() => {
    if (!open && !operator) setPaused(false);
  }, [open, operator]);
  const [copied, setCopied] = useState<'no' | 'yes' | 'failed'>('no');
  const [invites, setInvites] = useState<readonly InviteV2[] | null>(null);
  const [listProblem, setListProblem] = useState<string | null>(null);
  const [actionProblem, setActionProblem] = useState<string | null>(null);
  const listRead = useRef(0);
  // When the list was last read, so a list left open says how old it is.
  const [readAt, setReadAt] = useState<number | null>(null);
  const [joiners, setJoiners] = useState<ReadonlyMap<number, Joiners>>(new Map());
  const [asking, setAsking] = useState<Asking | null>(null);
  const [disabled, setDisabled] = useState<string | null>(null);
  const makeButton = useRef<HTMLButtonElement>(null);
  const refreshButton = useRef<HTMLButtonElement>(null);
  // Set at once when a link is asked for, since busy changes only on the next
  // render: a second press before then sends nothing.
  const making = useRef(false);
  // whoami as last re-read here: what is left of the allowance changes with
  // every link made, closed, used or expired, and only the server counts it.
  const [latest, setLatest] = useState<WhoAmIResponseV1 | null>(null);
  // What the page was told and what the server last said must both allow it: a
  // right turned off since is shown off as soon as the panel reads it again,
  // and the form never shows more than the server answered.
  const mayMake = me.may_invite === true && latest?.may_invite !== false;
  // Whoever holds manage_members may ask for a link that never expires and
  // disable the people a link brought in. As for mayMake, what the page was
  // told and what the server last said must both allow it (canDo reads
  // whoami's permissions, and takes an operator of a server that sends none
  // to hold them all).
  const holdsMembers = canDo(me, 'manage_members') && (latest === null || canDo(latest, 'manage_members'));
  // Losing a right closes what it opened: the question before disabling
  // joiners, the link just shown, and a choice of "Never expires".
  useEffect(() => {
    if (!holdsMembers) {
      setAsking(null);
      setLifetime((now) => (now === neverLabel ? defaultLabel : now));
    }
  }, [holdsMembers]);
  useEffect(() => {
    if (!mayMake) {
      setAsking(null);
      setLink(null);
    }
  }, [mayMake]);

  const meId = me.id;
  const refresh = useCallback(() => {
    const read = ++listRead.current;
    void api.memberLinks().then((result) => {
      if (read !== listRead.current) return;
      if (result.ok) {
        // A holder of manage_members is answered everyone's links (issue
        // #438); this panel is for the person's own.
        const mine = result.value.filter((invite) => invite.created_by === meId);
        setInvites(mine);
        const now = Date.now();
        // An older list may not have the new link yet. Only its own row
        // can tell us it is finished.
        setLink((shown) => {
          if (shown === null) return null;
          const row = mine.find((invite) => invite.id === shown.id);
          return row !== undefined && !canCopyLink(row, now) ? null : shown;
        });
        setReadAt(now);
        setListProblem(null);
      } else if (result.failure === 'unauthorized') onUnauthorized();
      else {
        if (result.code === 'invites_paused') setPaused(true);
        setListProblem('Could not load your links.');
      }
    });
    if (operator) {
      void api.inviteSettings().then((result) => {
        if (read !== listRead.current) return;
        if (result.ok) {
          setPaused(result.value.paused);
          setPauseReadFailed(false);
        } else if (result.failure === 'unauthorized') onUnauthorized();
        else setPauseReadFailed(true);
      });
    }
    // Without an answer the count shown is the last one the server gave.
    void api.whoAmI().then((result) => {
      if (read !== listRead.current) return;
      if (result.ok) setLatest(result.value);
      else if (result.failure === 'unauthorized') onUnauthorized();
    });
  }, [meId, operator, onUnauthorized]);

  useEffect(() => {
    if (open && mayMake) refresh();
  }, [open, mayMake, refresh]);

  // A link is used elsewhere, by someone else: while the panel is open, the
  // list is read again when the person comes back to the page. No timer polls
  // it (issue #593); Refresh reads it on demand.
  useEffect(() => {
    if (!open || !mayMake) return undefined;
    function onChange() {
      if (document.visibilityState !== 'hidden') refresh();
    }
    document.addEventListener('visibilitychange', onChange);
    return () => {
      document.removeEventListener('visibilitychange', onChange);
    };
  }, [open, mayMake, refresh]);

  // Asked for from outside: open, and take focus into the panel once shown.
  const body = useRef<HTMLDivElement>(null);
  // Counts the links asked for and the times the panel was re-aimed or
  // finished with; an answer from an older count is dropped.
  const generation = useRef(0);
  const [focusAsk, setFocusAsk] = useState(0);
  const asked = request?.n ?? 0;
  // The Members drawer is drawn over the page: this panel, painted over it
  // too and inert behind it, is hidden meanwhile, not closed, so what it
  // holds (the link just made, shown only once) is there when the drawer goes.
  const drawer = useContext(DrawerOver);
  const channel = open && asked !== closedAsk ? request?.channel : undefined;
  // "Also add them to #<channel>" as last set, and for which ask.
  const [landingChoice, setLandingChoice] = useState<{ readonly ask: number; readonly on: boolean } | null>(null);
  useEffect(() => {
    if (asked === 0) return;
    setOpen(true);
    // An earlier link is forgotten, and an answer still on its way changes
    // nothing.
    generation.current++;
    making.current = false;
    setBusy(false);
    setLink(null);
    setCopied('no');
    setProblem(null);
    setFocusAsk((n) => n + 1);
  }, [asked]);
  useEffect(() => {
    if (focusAsk > 0) body.current?.querySelector<HTMLElement>('input, button')?.focus();
  }, [focusAsk]);

  const who = latest ?? me;
  const mayManageChannels = canDo(me, 'manage_channels') && canDo(who, 'manage_channels');
  // "Also add them to #<channel>": offered only to a holder of
  // manage_channels, for a channel they are in (the page's own list). The
  // choice made is for this opening of the panel: a new ask starts from the
  // channel's default again.
  const offerLanding = channel !== undefined && mayManageChannels;
  const landingOn =
    offerLanding && (landingChoice !== null && landingChoice.ask === asked ? landingChoice.on : landingByDefault(channel));
  const landing = landingOn ? channel : undefined;
  const nextStep = channel === undefined || landing !== undefined ? undefined : channelInviteStep(channel, mayManageChannels);
  const scopeDescription = channel === undefined ? undefined : scopeId;
  // Absent for an operator, who has no allowance.
  const remaining = who.invites_remaining;
  const cappedUses = Number(cap);
  const capValid = Number.isInteger(cappedUses) && cappedUses >= 1 && cappedUses <= maxUses;
  const canCreate = !busy && !(capped && !capValid);
  const choices = holdsMembers ? [...lifetimes, neverLifetime] : lifetimes;
  // Whether an operator's choice is a limited link, which the server makes
  // without asking for the password; the server decides again.
  // A link that names a landing channel is never limited.
  const limited = capped && capValid && cappedUses <= limitedUses && lifetime !== neverLabel && landing === undefined;

  function create(event: SyntheticEvent) {
    event.preventDefault();
    if (!canCreate || making.current) return;
    making.current = true;
    const chosen = choices.find((l) => l.label === lifetime);
    const made: CreateInviteRequestV2 = {
      kind: 'member',
      ...(chosen?.never === true ? { never_expires: true } : {}),
      ...(chosen === undefined || chosen.isDefault === true || chosen.seconds === undefined
        ? {}
        : { expires_at: new Date(Date.now() + chosen.seconds * 1000).toISOString() }),
      ...(capped ? { max_uses: cappedUses } : {}),
      ...(landing === undefined ? {} : { landing_channels: [landing.name] }),
    };
    setBusy(true);
    setProblem(null);
    setLink(null);
    const mine = ++generation.current;
    void api.createMemberLink(made).then((result) => {
      // Asked again or closed meanwhile: this answer is for what was asked
      // then, and shows nothing.
      if (mine !== generation.current) return;
      making.current = false;
      setBusy(false);
      if (result.ok) {
        const { invite } = result.value;
        if (canCopyLink(invite, Date.now())) {
          const expiresAt = Date.parse(invite.expires_at ?? '');
          setLink({ url: inviteLink(origin, result.value.code), id: invite.id, expiresAt: Number.isFinite(expiresAt) ? expiresAt : undefined });
        }
        setCopied('no');
        if (!operator) setPaused(false);
        refresh();
      } else if (result.failure === 'unauthorized') onUnauthorized();
      else {
        // A pause is the banner's to say, not the problem line's.
        if (result.code === 'invites_paused') {
          setPaused(true);
          setProblem(null);
        } else {
          setProblem(createLine(result));
          if (lostAnswer(result)) refresh();
        }
      }
    });
  }

  function copy() {
    if (link === null) return;
    if (link.expiresAt !== undefined && link.expiresAt <= Date.now()) {
      setLink(null);
      return;
    }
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

  function close(id: number) {
    // The button that was pressed goes with the row's state: focus stays on
    // the panel's own Refresh.
    refreshButton.current?.focus();
    setActionProblem(null);
    void api.closeInvite(id).then((result) => {
      if (result.ok) {
        setLink((shown) => shown?.id === id ? null : shown);
        refresh();
      } else if (result.failure === 'unauthorized') onUnauthorized();
      else if (lostAnswer(result)) {
        setActionProblem(writeRefusalLine(result, '', 'the link was closed'));
        refresh();
      } else setListProblem(otherLine(result, 'close that link'));
    });
  }

  function showJoiners(id: number) {
    if (joiners.has(id)) {
      const next = new Map(joiners);
      next.delete(id);
      setJoiners(next);
      return;
    }
    setJoiners(new Map(joiners).set(id, { state: 'loading' }));
    readJoiners(id);
  }

  function readJoiners(id: number) {
    void api.memberLinkJoiners(id).then((result) => {
      if (result.ok) setJoiners((now) => (now.has(id) ? new Map(now).set(id, { state: 'shown', joiners: result.value }) : now));
      else if (result.failure === 'unauthorized') onUnauthorized();
      else setJoiners((now) => (now.has(id) ? new Map(now).set(id, { state: 'failed', line: otherLine(result, 'read who joined') }) : now));
    });
  }

  // Disabling joiners asks first, from a dry run that says how many.
  function askDisable(id: number) {
    if (!holdsMembers) return;
    setDisabled(null);
    setActionProblem(null);
    void api.disableJoiners(id, true).then((result) => {
      if (result.ok) setAsking({ id, count: result.value.count });
      else if (result.failure === 'unauthorized') onUnauthorized();
      else setListProblem(otherLine(result, 'disable the people who joined'));
    });
  }

  function disable(id: number) {
    setAsking(null);
    if (!holdsMembers) return;
    void api.disableJoiners(id, false).then((result) => {
      if (result.ok) {
        setLink((shown) => shown?.id === id ? null : shown);
        setDisabled(result.value.count === 1 ? 'Disabled 1 person.' : `Disabled ${String(result.value.count)} people.`);
        setJoiners(new Map());
        refresh();
      } else if (result.failure === 'unauthorized') onUnauthorized();
      else if (lostAnswer(result)) {
        setActionProblem(writeRefusalLine(result, '', 'the people who joined were disabled and the link was closed'));
        refresh();
        if (joiners.has(id)) readJoiners(id);
      } else setListProblem(otherLine(result, 'disable the people who joined'));
    });
  }

  const now = Date.now();
  // Focus goes into the panel when the toggle opens it (a count, as `asked`).
  const closePanel = () => {
    generation.current++;
    making.current = false;
    setBusy(false);
    setLink(null);
    setOpen(false);
    setClosedAsk(asked);
    toggle.current?.focus();
  };

  return (
    <section className="invites" aria-label="Invites">
      <button
        ref={toggle}
        type="button"
        className="icon-button"
        aria-expanded={open}
        aria-controls="invites-body"
        onClick={() => {
          if (open) closePanel();
          else {
            setOpen(true);
            setFocusAsk((n) => n + 1);
          }
        }}
        onKeyDown={(event) => {
          if (event.key !== 'Escape' || event.defaultPrevented || !open) return;
          event.preventDefault();
          closePanel();
        }}
      >
        <Glyph name="invite" />
        <span className="label">Invite someone</span>
      </button>
      {/* It opens over the page (issue #536): Escape closes it, as it does
          Settings and Members, and focus goes back to its button. */}
      <div
        id="invites-body"
        ref={body}
        hidden={!open || drawer}
        onKeyDown={(event) => {
          if (event.key !== 'Escape' || event.defaultPrevented) return;
          event.preventDefault();
          closePanel();
        }}
      >
        {!mayMake ? (
          <>
            <p className="notice" role="status">
              {brakeOffLine}
            </p>
            {/* Read only once the panel is opened: a member whose right is off asks the server nothing until then. */}
            {open ? <MemberLinkRequests origin={origin} onUnauthorized={onUnauthorized} /> : null}
          </>
        ) : (
          <>
            {paused ? (
              <div className="notice" role="status">
                <p>{holdsMembers ? pausedForOperator : pausedForMember}</p>
                {holdsMembers && joining !== null ? (
                  <button type="button" onClick={joining.open}>
                    Open Settings → Joining
                  </button>
                ) : null}
              </div>
            ) : null}
            {pauseReadFailed ? <p className="notice" role="alert">Could not check if invites are paused.</p> : null}
            {channel === undefined ? null : (
              <div id={scopeId}>
                {landing === undefined ? (
                  <p className="hint">This is a server member invite. New members start in the server&apos;s default channels.</p>
                ) : (
                  <p className="hint">
                    {`People who use this link join the server and #${landing.name}.`}
                    {landing.default === true ? ' They start there, not in the other default channels.' : ' They start there instead of in the default channels.'}
                  </p>
                )}
                {nextStep === undefined ? null : <p className="hint">{nextStep}</p>}
              </div>
            )}
            {link === null ? null : (
              <div className="invite-link" role="group" aria-label="New invite link" aria-describedby={scopeDescription}>
                <p>
                  <strong>Anyone with this link can join</strong>, until it expires, is used up or you close it. It is shown only now: copy
                  it and send it to the people you are inviting.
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
                      // Done unmounts itself: focus goes to Make link, inside the
                      // panel, so Escape still closes it. The list is read again,
                      // since the link may have been used while it was shown.
                      makeButton.current?.focus();
                      generation.current++;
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
            <form className="invite-form" onSubmit={create}>
              {channel === undefined ? <p className="hint">A link lands the people who use it in the server&apos;s default channels.</p> : null}
              {!offerLanding ? null : (
                <div className="invite-landing">
                  <label>
                    <input
                      type="checkbox"
                      checked={landingOn}
                      onChange={(event) => {
                        setLandingChoice({ ask: asked, on: event.target.checked });
                      }}
                    />{' '}
                    {`Also add them to #${channel.name}`}
                  </label>
                </div>
              )}
              <label>
                Expires after{' '}
                <select
                  value={lifetime}
                  onChange={(event) => {
                    setLifetime(event.target.value);
                  }}
                >
                  {choices.map((l) => (
                    <option key={l.label} value={l.label}>
                      {l.label}
                    </option>
                  ))}
                </select>
              </label>
              <div className="invite-cap">
                <label>
                  <input
                    type="checkbox"
                    checked={capped}
                    onChange={(event) => {
                      setCapped(event.target.checked);
                    }}
                  />{' '}
                  Limit the number of people
                </label>
                {capped ? (
                  <label>
                    At most{' '}
                    <input
                      type="number"
                      min={1}
                      max={maxUses}
                      step={1}
                      value={cap}
                      onChange={(event) => {
                        setCap(event.target.value);
                      }}
                    />
                  </label>
                ) : null}
              </div>
              {remaining === undefined ? null : <p className="hint">{remaining === 1 ? '1 link left' : `${String(remaining)} links left`}</p>}
              {operator && !limited ? <p className="hint">{landing === undefined ? asksPasswordLine : landingAsksPasswordLine}</p> : null}
              <button ref={makeButton} type="submit" disabled={capped && !capValid} {...busyButton(busy)} aria-describedby={scopeDescription}>
                {busy ? 'Making the link…' : 'Make link'}
              </button>
              <p role="alert" className="notice">
                {problem ?? ''}
              </p>
            </form>
            <h3>Your links</h3>
            {actionProblem === null ? null : <p className="notice" role="alert">{actionProblem}</p>}
            {listProblem === null ? null : <p className="notice" role="alert">{listProblem}</p>}
            {disabled === null ? null : (
              <p role="status" className="hint">
                {disabled}
              </p>
            )}
            {invites === null ? (
              <p className="hint">Loading…</p>
            ) : invites.length === 0 ? (
              <p className="hint">None yet.</p>
            ) : (
              <ul className="invite-list" aria-label="Your links">
                {invites.map((invite) => {
                  const state = stateOf(invite, now, paused);
                  const seen = joiners.get(invite.id);
                  const lands = landingOf(invite);
                  return (
                    <li key={invite.id}>
                      <span className="invite-state">{state}</span> <span>· {usesOf(invite)}</span>{' '}
                      <span>
                        ·{' '}
                        {invite.expires_at === undefined ? (
                          'never expires'
                        ) : (
                          <>
                            expires <time dateTime={invite.expires_at}>{dateTimeOf(invite.expires_at)}</time>
                          </>
                        )}
                      </span>
                      {lands === '' ? null : <span className="invite-lands"> · {lands}</span>}
                      <div className="actions">
                        {invite.joiners === 0 ? null : (
                          <button
                            type="button"
                            aria-expanded={seen !== undefined}
                            onClick={() => {
                              showJoiners(invite.id);
                            }}
                          >
                            {seen === undefined ? `Joiners (${String(invite.joiners)})` : 'Hide joiners'}
                          </button>
                        )}
                        {holdsMembers && invite.joiners > 0 ? (
                          <button
                            type="button"
                            onClick={() => {
                              askDisable(invite.id);
                            }}
                          >
                            Disable joiners
                          </button>
                        ) : null}
                        {closable(state) ? (
                          <button
                            type="button"
                            onClick={() => {
                              close(invite.id);
                            }}
                          >
                            Close
                          </button>
                        ) : null}
                      </div>
                      {!holdsMembers || asking === null || asking.id !== invite.id ? null : (
                        <div className="invite-ask" role="group" aria-label="Disable joiners">
                          <p>
                            {asking.count === 0
                              ? 'Nobody who joined through this link can be disabled.'
                              : `This signs out and disables ${asking.count === 1 ? '1 person' : `${String(asking.count)} people`} who joined through this link, and closes the link too.`}
                          </p>
                          <div className="actions">
                            {asking.count === 0 ? null : (
                              <button
                                type="button"
                                onClick={() => {
                                  refreshButton.current?.focus();
                                  disable(invite.id);
                                }}
                              >
                                Disable {asking.count === 1 ? '1 person' : `${String(asking.count)} people`}
                              </button>
                            )}
                            <button
                              type="button"
                              onClick={() => {
                                refreshButton.current?.focus();
                                setAsking(null);
                              }}
                            >
                              Cancel
                            </button>
                          </div>
                        </div>
                      )}
                      {seen === undefined ? null : seen.state === 'loading' ? (
                        <p className="hint">Loading…</p>
                      ) : seen.state === 'failed' ? (
                        <p className="notice">{seen.line}</p>
                      ) : (
                        <ul className="invite-joiners" aria-label="Joiners of this link">
                          {seen.joiners.map((joiner) => (
                            <li key={joiner.id}>
                              {joiner.name}
                              {joiner.disabled ? ' (disabled)' : ''}
                            </li>
                          ))}
                        </ul>
                      )}
                    </li>
                  );
                })}
              </ul>
            )}
            <button ref={refreshButton} type="button" onClick={refresh}>
              Refresh
            </button>
            {readAt === null ? null : (
              <>
                {' '}
                <span className="hint">
                  Read at <time dateTime={new Date(readAt).toISOString()}>{clock(readAt)}</time>
                </span>
              </>
            )}
          </>
        )}
      </div>
    </section>
  );
}
