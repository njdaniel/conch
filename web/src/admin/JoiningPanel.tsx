// The Server section's Joining panel, for an operator (issue #714, design §2;
// ADR-014 design §10.2, issue #1018): whether the server's bare address makes
// an account for anyone who asks (open sign-up; a server that predates it
// still reads the older nothing-or-accounts choice), a pause, how long a
// member link lasts when it names no expiry, and the channels the address
// admits to; every invite, with the brake that pauses them all; the live guest
// visits; and End all guest visits, which first says what it would end (a dry
// run) and ends them only on a yes.
//
// Every control keys on whoami (permissions.ts): one the caller cannot use is
// disabled with the reason. The server decides each request again, and a
// refusal is shown by its code and the permission it names.
//
// The server decides every one of these again, in the transaction that
// writes: settings that cannot stand together are refused
// (join_policy_conflict) and said so here. Changing them, and ending visits,
// need a recent proof of the operator's password and code, which the page
// asks for over this form and then sends the same change again (Reauth.tsx):
// what was chosen here is kept meanwhile.
//
// Guest mode opens nothing that invitations close. Allowing guests changes no
// invite: each invite says whom it admits, and every invite made before
// guests, or without a choice, admits accounts only. The bare address admits
// guests only when its own mode says so, and only to the channels chosen
// here. Turning guests off ends no visit already live.
import { useCallback, useContext, useEffect, useId, useRef, useState, type SyntheticEvent } from 'react';
import * as api from '../api';
import { busyButton } from '../busyButton';
import { guestName } from '../guestName';
import { InviteSettings } from '../InviteSettings';
import { JoiningSettings, SettingsOpen } from '../joiningSettings';
import type { ChannelV0 } from '../schema/channel';
import type { EndGuestsResponseV1, GuestAdminV1, JoinSettingsResponseV1, JoinWarning, OpenJoiningMode, PutJoinSettingsRequestV1 } from '../schema/guest';
import type { Permission, PermissionRowV1, SetupChoice } from '../schema/permission';
import type { WhoAmIResponseV1 } from '../schema/principal';
import { InvitesList } from './InvitesList';
import { canDo, lostAnswer, readRefusalLine, reasonFor, writeRefusalLine } from './permissions';
import { dateTimeOf } from '../time';

type Line = { readonly text: string; readonly refused: boolean };

// Guests are off for now (issue #1005): the address offers nothing or accounts.
const modes: readonly { readonly mode: OpenJoiningMode; readonly label: string }[] = [
  { mode: 'off', label: 'Nothing: invite-only' },
  { mode: 'account', label: 'Create an account' },
];

// warningLine is what the operator is told of a warning the server gives.
export function warningLine(warning: JoinWarning, live: number): string {
  switch (warning) {
    case 'live_guests_remain':
      return `${live === 1 ? '1 guest visit is' : `${String(live)} guest visits are`} still live. Turning guests off does not end them: End all guest visits does.`;
    case 'trusted_proxy_unset':
      return 'conchd has no trusted proxy set, so callers may all share one address, and the guest limit per address binds them together.';
    case 'one_address':
      return 'Every live guest came from one address.';
    case 'reserved_names_in_use':
      return 'An account has a name kept for guests. Guests cannot be allowed until it is renamed.';
    case 'server_name_in_use':
      return 'An account holds the server’s name, or one that looks the same. It is kept; you may rename it.';
    case 'no_default_channel':
      return 'No channel is a default channel, so someone who joins through a link or the address lands in no channel.';
    case 'members_can_invite':
      return 'The server’s address lets no one in, but members can still bring people in with member links.';
    default:
      // A warning a newer server added (issue #1051): shown by its name.
      return warning;
  }
}

// addressAdmitsNoOne reports whether the saved settings leave the bare
// address closed to new accounts: open sign-up off (or, on a server that
// predates it, a known mode that offers no account), or joining paused.
function addressAdmitsNoOne(settings: JoinSettingsResponseV1['settings']): boolean {
  if (settings.joining_paused) return true;
  if (settings.open_signup !== undefined) return !settings.open_signup;
  return settings.open_joining === 'off' || settings.open_joining === 'guest';
}

// WhoCanInvite is the "Who can invite" line (Permissions V2 B1, design §3.2,
// §4.3), shown while the address lets no one in. Who can invite comes from
// the make_member_links row in the server's permissions document. On a
// server whose setup choice is open, members inviting is intended, so the
// line is neutral; on a pending, restricted or existing server (or a choice
// this page does not know), it is a visible warning with a link to the cell.
// A server that reports no setup choice predates the warning: no line.
export function WhoCanInvite({
  memberLinks,
  setupChoice,
  onOpenRoles,
}: {
  readonly memberLinks: Pick<PermissionRowV1, 'member' | 'operator'>;
  readonly setupChoice: SetupChoice;
  readonly onOpenRoles?: (permission: Permission) => void;
}) {
  const loud = memberLinks.member && setupChoice !== 'open';
  const roles = memberLinks.operator ? (memberLinks.member ? 'members and operators' : 'operators only') : 'owners only';
  return (
    <p className={`who-can-invite ${loud ? 'notice' : 'hint'}`} data-testid="who-can-invite">
      <span>
        The address doesn’t let anyone in. <em>Who can invite:</em> {roles}.
      </span>
      {!loud ? null : (
        <>
          <span>
            {setupChoice === 'pending'
              ? 'No one has chosen what members can do yet, so members can bring people in with member links.'
              : 'Members can bring people in with member links.'}
          </span>
          {onOpenRoles === undefined ? null : (
            <button
              type="button"
              className="link"
              onClick={() => {
                onOpenRoles('make_member_links');
              }}
            >
              Change who can make member links
            </button>
          )}
        </>
      )}
    </p>
  );
}

type EndAll =
  | { readonly phase: 'idle' }
  | { readonly phase: 'checking' }
  | { readonly phase: 'asked'; readonly found: EndGuestsResponseV1 }
  | { readonly phase: 'ending' };

const hoursOf = (seconds: number): string => String(seconds / 3600);

const expiryOf = (settings: JoinSettingsResponseV1['settings']): string => (settings.member_link_default_expiry_seconds === undefined ? '' : hoursOf(settings.member_link_default_expiry_seconds));

// A server that still reads a guest mode (an older one) shows as off.
const modeOf = (settings: JoinSettingsResponseV1['settings']): OpenJoiningMode => (settings.open_joining === 'account' ? 'account' : 'off');

// retick puts what this person ticked or unticked, against the list they saw,
// onto the list the server has now (issue #3934).
function retick(chosen: ReadonlySet<string>, saw: readonly string[], now: readonly string[]): ReadonlySet<string> {
  const next = new Set(now);
  for (const name of chosen) if (!saw.includes(name)) next.add(name);
  for (const name of saw) if (!chosen.has(name)) next.delete(name);
  return next;
}

export function JoiningPanel({
  who,
  channels,
  setupChoice,
  onOpenRoles,
  onUnauthorized,
}: {
  readonly who: WhoAmIResponseV1;
  readonly channels: readonly ChannelV0[];
  // The server's setup choice (GET /v1/permissions), for the "Who can
  // invite" line; undefined on a server that predates it, or not yet read.
  readonly setupChoice?: SetupChoice;
  // Where the line links to the make_member_links cell.
  readonly onOpenRoles?: (permission: Permission) => void;
  readonly onUnauthorized: () => void;
}) {
  const canChange = canDo(who, 'change_server_settings');
  const canMembers = canDo(who, 'manage_members');
  const id = useId();
  const [open, setOpen] = useState(false);
  // Settings stays mounted while it is shut.
  const shown = useContext(SettingsOpen);
  // Expanded when the invite panel sends an operator here (issue #909).
  // It takes focus, which scrolls it into view with the switch below it.
  const sentHere = useContext(JoiningSettings)?.count ?? 0;
  const toggle = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    if (sentHere === 0) return;
    setOpen(true);
    toggle.current?.focus();
  }, [sentHere]);
  const [loaded, setLoaded] = useState<JoinSettingsResponseV1 | null>(null);
  const [memberLinks, setMemberLinks] = useState<PermissionRowV1>();
  const [loadLine, setLoadLine] = useState<string | null>(null);
  // What is chosen here, not yet saved.
  const [mode, setMode] = useState<OpenJoiningMode>('off');
  const [paused, setPaused] = useState(false);
  // Open sign-up and the default link expiry, in hours as typed; only where
  // the server sends the field.
  const [signup, setSignup] = useState(false);
  const [expiry, setExpiry] = useState('');
  const [openChannels, setOpenChannels] = useState<ReadonlySet<string>>(new Set());
  const [busy, setBusy] = useState(false);
  const [line, setLine] = useState<Line | null>(null);
  const [live, setLive] = useState<readonly GuestAdminV1[] | null>(null);
  const [endAll, setEndAll] = useState<EndAll>({ phase: 'idle' });
  const [endLine, setEndLine] = useState<Line | null>(null);

  // The document the choices above were made against.
  const seen = useRef<JoinSettingsResponseV1 | null>(null);
  // take shows a document. With keep, what was chosen or typed and not saved
  // stays, whatever the server now holds; the rest follows the server.
  const take = useCallback((doc: JoinSettingsResponseV1, keep = false) => {
    const was = keep ? seen.current?.settings : undefined;
    const now = doc.settings;
    seen.current = doc;
    setLoaded(doc);
    setMode((chosen) => (was !== undefined && chosen !== modeOf(was) ? chosen : modeOf(now)));
    setPaused((chosen) => (was !== undefined && chosen !== was.joining_paused ? chosen : now.joining_paused));
    setSignup((chosen) => (was !== undefined && chosen !== (was.open_signup === true) ? chosen : now.open_signup === true));
    setExpiry((typed) => (was !== undefined && typed !== expiryOf(was) ? typed : expiryOf(now)));
    setOpenChannels((chosen) => (was === undefined ? new Set(now.open_channels) : retick(chosen, was.open_channels, now.open_channels)));
  }, []);

  const readGuests = useCallback(() => {
    void api.listGuests().then((result) => {
      if (result.ok) setLive(result.value);
      else if (result.failure === 'unauthorized') onUnauthorized();
    });
  }, [onUnauthorized]);

  // Counts the reads and answers, so an older answer is dropped.
  const reads = useRef(0);
  const read = useCallback(() => {
    const mine = ++reads.current;
    setLoadLine(null);
    void api.joinSettings().then((result) => {
      if (mine !== reads.current) return;
      if (result.ok) take(result.value, true);
      else if (result.failure === 'unauthorized') onUnauthorized();
      else setLoadLine(result.failure === 'network' ? 'Cannot reach the server.' : 'Could not read the joining settings.');
    });
  }, [take, onUnauthorized]);

  // Read afresh each time the section opens, and each time Settings does
  // with the section open.
  const visible = open && shown;
  useEffect(() => {
    if (!visible) return;
    read();
    readGuests();
    return () => {
      reads.current++;
    };
  }, [visible, read, readGuests]);

  // Read the role cells when the panel opens and when permissions change.
  useEffect(() => {
    if (!visible || setupChoice === undefined) return;
    let live = true;
    setMemberLinks(undefined);
    void api.permissions().then((result) => {
      if (!live) return;
      if (result.ok) setMemberLinks(result.value.rows.find((row) => row.permission === 'make_member_links'));
      else if (result.failure === 'unauthorized') onUnauthorized();
    });
    return () => {
      live = false;
    };
  }, [visible, setupChoice, who.permissions_revision, onUnauthorized]);

  function save(event: SyntheticEvent) {
    event.preventDefault();
    if (busy || loaded === null) return;
    const was = loaded.settings;
    const before = was.open_channels;
    const chosen = openChannels;
    const ticked = [...chosen].some((name) => !before.includes(name)) || before.some((name) => !chosen.has(name));
    // Only an edited expiry is checked and sent. One the server holds that is
    // not a whole number of hours (5400 s shows as 1.5) goes back untouched,
    // by not being sent at all.
    const edited = was.member_link_default_expiry_seconds !== undefined && expiry !== hoursOf(was.member_link_default_expiry_seconds);
    const hours = Number(expiry);
    if (edited && (expiry.trim() === '' || !Number.isInteger(hours) || hours < 0)) {
      setLine({ text: 'The default link expiry is a whole number of hours, or 0 for none.', refused: true });
      return;
    }
    const request: PutJoinSettingsRequestV1 = {
      ...(was.open_signup === undefined
        ? mode === (was.open_joining === 'account' ? 'account' : 'off')
          ? {}
          : { open_joining: mode }
        : signup === was.open_signup
          ? {}
          : { open_signup: signup }),
      ...(edited && hours * 3600 !== was.member_link_default_expiry_seconds ? { member_link_default_expiry_seconds: hours * 3600 } : {}),
      ...(paused === was.joining_paused ? {} : { joining_paused: paused }),
    };
    if (Object.keys(request).length === 0 && !ticked) {
      setLine({ text: 'Nothing has changed.', refused: false });
      return;
    }
    setBusy(true);
    setLine(null);
    void put(request, ticked ? { chosen, before } : null);
  }

  // put sends one change, once. The channel list is read just before, and
  // only what this person ticked or unticked is changed on it: another
  // operator's channels stay. A change of theirs between that read and this
  // write is still lost; the route takes the whole list.
  async function put(request: PutJoinSettingsRequestV1, channelChange: { readonly chosen: ReadonlySet<string>; readonly before: readonly string[] } | null) {
    let body = request;
    if (channelChange !== null) {
      const fresh = await api.joinSettings();
      if (!fresh.ok) {
        setBusy(false);
        if (fresh.failure === 'unauthorized') onUnauthorized();
        else setLine({ text: readRefusalLine(fresh, 'Nothing was changed.'), refused: true });
        return;
      }
      body = { ...request, open_channels: [...retick(channelChange.chosen, channelChange.before, fresh.value.settings.open_channels)].sort() };
    }
    await api.putJoinSettings(body).then((result) => {
      setBusy(false);
      if (result.ok) {
        reads.current++;
        take(result.value);
        setLine({ text: 'Saved.', refused: false });
        readGuests();
        return;
      }
      if (result.failure === 'unauthorized') {
        onUnauthorized();
        return;
      }
      // What was chosen stays chosen, to change and save again.
      setLine({ text: writeRefusalLine(result, 'Nothing was changed.', 'the joining settings were saved'), refused: true });
      if (lostAnswer(result)) {
        read();
        readGuests();
      }
    });
  }

  function dryRun() {
    if (endAll.phase !== 'idle') return;
    setEndAll({ phase: 'checking' });
    setEndLine(null);
    void api.endAllGuests(true).then((result) => {
      if (result.ok) {
        if (result.value.count === 0) {
          setEndAll({ phase: 'idle' });
          setEndLine({ text: 'No guest visit is live: there is nothing to end.', refused: false });
        } else setEndAll({ phase: 'asked', found: result.value });
        return;
      }
      setEndAll({ phase: 'idle' });
      if (result.failure === 'unauthorized') onUnauthorized();
      else setEndLine({ text: readRefusalLine(result, 'No visit was ended.'), refused: true });
    });
  }

  function confirmEnd() {
    if (endAll.phase !== 'asked') return;
    setEndAll({ phase: 'ending' });
    void api.endAllGuests(false).then((result) => {
      setEndAll({ phase: 'idle' });
      if (result.ok) {
        const n = result.value.count;
        setEndLine({ text: n === 1 ? 'Ended 1 guest visit.' : `Ended ${String(n)} guest visits.`, refused: false });
        readGuests();
        read();
        return;
      }
      if (result.failure === 'unauthorized') onUnauthorized();
      else {
        setEndLine({ text: writeRefusalLine(result, 'No visit was ended.', 'the guest visits were ended'), refused: true });
        if (lostAnswer(result)) {
          readGuests();
          read();
        }
      }
    });
  }

  const asked = endAll.phase === 'asked' ? endAll.found : null;
  const showWhoCanInvite = loaded !== null && addressAdmitsNoOne(loaded.settings) && setupChoice !== undefined && memberLinks !== undefined;
  // The warnings listed as they are; members_can_invite is the "Who can
  // invite" line's instead, where the page knows the setup choice and cells.
  const listed = loaded === null ? [] : loaded.warnings.filter((w) => !showWhoCanInvite || w !== 'members_can_invite');

  return (
    <div className="guest-settings">
      <button
        ref={toggle}
        type="button"
        aria-expanded={open}
        aria-controls={`${id}-panel`}
        onClick={() => {
          setOpen(!open);
          setLine(null);
          setEndLine(null);
          setEndAll({ phase: 'idle' });
        }}
      >
        Joining
      </button>
      <div id={`${id}-panel`} role="region" aria-label="Joining" hidden={!open} className="guest-settings-panel">
        {loadLine === null ? null : (
          <p role="alert" className="notice">
            {loadLine}
          </p>
        )}
        <InviteSettings open={visible} asked={sentHere} onUnauthorized={onUnauthorized} {...(canMembers ? {} : { disabledReason: reasonFor('manage_members') })} />
        <InvitesList who={who} open={visible} onUnauthorized={onUnauthorized} />
        {loaded === null ? (
          loadLine === null ? (
            <p className="hint">Loading…</p>
          ) : null
        ) : (
          <>
            <form aria-label="Joining" onSubmit={save}>
              {canChange ? null : <p className="hint">{reasonFor('change_server_settings')}</p>}
              {loaded.settings.open_signup === undefined ? (
                <fieldset disabled={!canChange}>
                  <legend>The server’s address offers</legend>
                  {modes.map((m) => (
                    <label key={m.mode}>
                      <input
                        type="radio"
                        name={`${id}-mode`}
                        checked={mode === m.mode}
                        onChange={() => {
                          setMode(m.mode);
                        }}
                      />{' '}
                      {m.label}
                    </label>
                  ))}
                </fieldset>
              ) : (
                <label>
                  <input
                    type="checkbox"
                    checked={signup}
                    disabled={!canChange}
                    onChange={(event) => {
                      setSignup(event.target.checked);
                    }}
                  />{' '}
                  Open sign-up: anyone who asks at the server’s address can make an account
                </label>
              )}
              <p className="hint">Someone with no invite may join only as the address offers, and only to the channels below.</p>
              {loaded.settings.member_link_default_expiry_seconds === undefined ? null : (
                <>
                  <label htmlFor={`${id}-expiry`}>Default link expiry (hours, 0 for none)</label>
                  <input
                    id={`${id}-expiry`}
                    type="text"
                    inputMode="numeric"
                    value={expiry}
                    disabled={!canChange}
                    onChange={(event) => {
                      setExpiry(event.target.value);
                    }}
                  />
                </>
              )}
              <fieldset disabled={!canChange}>
                <legend>Channels the address admits to</legend>
                {channels.length === 0 ? <p className="hint">You are in no channels.</p> : null}
                {channels.map((channel) => (
                  <label key={channel.id}>
                    <input
                      type="checkbox"
                      checked={openChannels.has(channel.name)}
                      onChange={(event) => {
                        const next = new Set(openChannels);
                        if (event.target.checked) next.add(channel.name);
                        else next.delete(channel.name);
                        setOpenChannels(next);
                      }}
                    />{' '}
                    #{channel.name}
                  </label>
                ))}
                <p className="hint">Choosing a channel does not show its older private history to people who join.</p>
              </fieldset>
              <label>
                <input
                  type="checkbox"
                  checked={paused}
                  disabled={!canChange}
                  onChange={(event) => {
                    setPaused(event.target.checked);
                  }}
                />{' '}
                Pause joining from the address
              </label>
              <button type="submit" aria-busy={busy} disabled={!canChange}>
                {busy ? 'Saving…' : 'Save joining'}
              </button>
              <p role="status" className={line?.refused === true ? 'notice' : 'hint'}>
                {line?.text ?? ''}
              </p>
            </form>
            {showWhoCanInvite ? (
              <WhoCanInvite memberLinks={memberLinks} setupChoice={setupChoice} {...(onOpenRoles === undefined ? {} : { onOpenRoles })} />
            ) : null}
            {listed.length === 0 ? null : (
              <ul className="join-warnings" aria-label="Warnings">
                {listed.map((w) => (
                  <li key={w}>{warningLine(w, loaded.live_guests)}</li>
                ))}
              </ul>
            )}
          </>
        )}
        {live === null || live.length === 0 ? null : (
          <>
          <h3>Live guest visits</h3>
          <ul className="signin-list" aria-label="Live guest visits">
            {live.map((g) => (
              <li key={g.id}>
                <span>{guestName(g)}</span>
                <span className="hint">
                  {' '}
                  · {g.origin === 'invite' ? 'through an invite' : 'from the address'} · ends by{' '}
                  <time dateTime={g.expires_at}>{dateTimeOf(g.expires_at)}</time>
                </span>
              </li>
            ))}
          </ul>
          </>
        )}
        {live === null || live.length === 0 ? null : asked === null ? (
          <div className="actions">
            <button type="button" className="danger" onClick={dryRun} {...busyButton(endAll.phase === 'checking')} disabled={endAll.phase !== 'idle' && endAll.phase !== 'checking'}>
              {endAll.phase === 'ending' ? 'Ending…' : 'End all guest visits'}
            </button>
          </div>
        ) : (
          <div role="group" aria-labelledby={`${id}-end-question`} className="signout-confirm">
            <p id={`${id}-end-question`}>
              End {asked.count === 1 ? '1 guest visit' : `${String(asked.count)} guest visits`}? Yes ends every visit live at that
              moment, which may be more than counted here if guests join meanwhile. Each guest is signed out at once and cannot come
              back as the same guest. Their messages stay.
            </p>
            {asked.guests.length === 0 ? null : (
              <ul className="end-list" aria-label="Visits it would end">
                {asked.guests.map((g) => (
                  <li key={g.id}>{g.handle}</li>
                ))}
              </ul>
            )}
            <div className="actions">
              <button type="button" className="danger" onClick={confirmEnd}>
                Yes, end {asked.count === 1 ? 'it' : 'them'}
              </button>
              <button
                type="button"
                onClick={() => {
                  setEndAll({ phase: 'idle' });
                }}
              >
                Cancel
              </button>
            </div>
          </div>
        )}
        <p role="status" className={endLine?.refused === true ? 'notice' : 'hint'}>
          {endLine?.text ?? ''}
        </p>
      </div>
    </div>
  );
}
