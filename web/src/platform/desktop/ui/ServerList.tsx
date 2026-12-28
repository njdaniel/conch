// The saved servers: switch, add, rename and remove (issue #945). Each entry
// shows the server's host and, once someone has signed in, the account the
// entry is for. A paused sign-in is explained on its own row (issue #2580).
// Main does every change; this only asks and shows. A switch away from an
// operator's window-only sign-in is refused by main until the person confirms
// it here (issue #2724). Over the client it is the server rail's Manage
// servers panel (issue #2725); Add a server opens it at the address field.
// A removal that kept its profile says so here, also when it ended after the
// page that asked was replaced by this one (issue #3444).
import { useEffect, useId, useRef, useState, type SyntheticEvent } from 'react';

import { bridge } from '../access';
import type { InviteCheck, ProfileSwitchOptions, ProfileView, ProfilesView } from '../bridge';
import { CallLeave } from './CallLeave';
import { InviteLink } from './InviteLink';
import { OperatorLeave } from './OperatorLeave';
import { StorageStatus } from './StorageStatus';
import { runUpgrade, useUpgrade } from './UpgradeNotice';
import {
  addRefusalLines, example, isTestBuild, noticeLine, pausedSavedSignIn, pausedVersion, serverReleaseLabel, switchingPrivacy, testBuildNextStep, unreachableSavedSignIn, unreadable,
} from './text';
import './servers.css';

// The line for a removal that kept its profile.
function notRemoved(label: string): string {
  return `${label} could not be removed. Its saved sign-in could not be deleted; try again.`;
}

interface Props {
  readonly view: ProfilesView;
  readonly onView: (view: ProfilesView) => void;
  // Shown when the list is the whole screen, not a panel over the client.
  readonly heading?: boolean;
  // The active profile is on the compatibility screen (./Compat).
  readonly paused?: { readonly checking: boolean; readonly retry: () => void };
  // Main's check of a conch:// link for the invite section below (issue #1592).
  // Undefined: the section asks for it itself.
  readonly arrival?: InviteCheck | null;
  readonly onArrivalTaken?: () => void;
  // The server rail's Add a server (issue #2725): each new value focuses the
  // address field. Zero or undefined asks nothing.
  readonly focusAdd?: number;
}

export function ServerList({ view, onView, heading = false, paused, arrival, onArrivalTaken, focusAdd }: Props) {
  const [line, setLine] = useState('');
  const [busy, setBusy] = useState(false);
  const [renaming, setRenaming] = useState<string | null>(null);
  const [removing, setRemoving] = useState<string | null>(null);
  // The profile a refused switch was for: the operator confirmation is shown.
  const [leaving, setLeaving] = useState<string | null>(null);
  // The switch main refused because a call is live (issue #2726).
  const [callLeaving, setCallLeaving] = useState<{ readonly target: string; readonly where: string; readonly sharing: boolean; readonly operator: boolean } | null>(null);
  const field = useRef<HTMLInputElement>(null);
  const addOptions = useRef<HTMLDetailsElement>(null);
  const id = useId();
  const current = view.profiles.find((profile) => profile.id === view.active);
  // The person may have many saved servers; the hold must be visible at the
  // top even when the current profile was the last one added.
  const held = paused === undefined ? undefined : current;
  const profiles = held === undefined ? view.profiles : [held, ...view.profiles.filter((profile) => profile.id !== held.id)];
  const { compat } = view;
  // A newer desktop release, for the unsupported server's row (issue #2905):
  // asked again when the server's version changes.
  const upgrade = useUpgrade(compat.server);
  const serverTag = upgrade?.status === 'available' ? upgrade.server : null;
  // Main's word that a removal kept its profile (issue #3444): removing the
  // active server opens this list before the removal ends, so the page that
  // asked is gone by then. Shown as the list's line when this page has none
  // of its own and is not acting; the next removal or switch ends it in main.
  // Once the person acts here (every act, a switch included, goes through
  // act below), this page has shown it: it is not shown again, as the old
  // page's line was not, until main's word changes (another profile, or none
  // and then a later removal's).
  const [dismissed, setDismissed] = useState<string | null>(null);
  if (dismissed !== null && view.unremoved !== dismissed) setDismissed(null);
  const unremoved = view.unremoved === undefined || view.unremoved === dismissed ? undefined : view.profiles.find((profile) => profile.id === view.unremoved);
  const shownLine = line !== '' ? line : busy || unremoved === undefined ? '' : notRemoved(unremoved.label);

  useEffect(() => {
    if (focusAdd === undefined || focusAdd === 0) return;
    if (addOptions.current !== null) addOptions.current.open = true;
    field.current?.focus();
  }, [focusAdd]);

  async function refresh(): Promise<void> {
    const b = bridge();
    if (b !== undefined) onView(await b.profiles());
  }

  async function act(run: () => Promise<unknown>): Promise<void> {
    if (busy) return;
    setBusy(true);
    setLine('');
    setDismissed(view.unremoved ?? null);
    try {
      await run();
    } catch {
      setLine('The desktop app could not do that.');
    } finally {
      setBusy(false);
    }
  }

  // switchTo asks main to switch; the confirmation, when the person gave it,
  // goes with the same click. A refusal switched nothing: the person is asked.
  async function switchTo(target: string, confirmed?: ProfileSwitchOptions): Promise<void> {
    const b = bridge();
    if (b === undefined) return;
    const answer = confirmed === undefined ? await b.profileSwitch(target) : await b.profileSwitch(target, confirmed);
    if (answer === 'operator-window-only') {
      setLine('');
      setLeaving(target);
    } else if (answer !== true && answer !== false) {
      setLine('');
      setLeaving(null);
      setCallLeaving({ target, where: answer.where, sharing: answer.sharing === true, operator: answer.endsOperatorSignIn === true });
    }
  }

  async function add(event: SyntheticEvent): Promise<void> {
    event.preventDefault();
    const b = bridge();
    const typed = field.current?.value.trim() ?? '';
    if (b === undefined) return;
    if (typed === '') {
      field.current?.focus();
      return;
    }
    await act(async () => {
      const added = await b.profileAdd(typed);
      if (!added.ok) {
        setLine(addRefusalLines[added.refusal]);
        return;
      }
      // Main replaces this page with the new server's. The promise may not
      // settle for the page that asked.
      setLine('Opening…');
      await switchTo(added.id);
    });
  }

  function rename(profile: ProfileView, event: SyntheticEvent<HTMLFormElement>): void {
    event.preventDefault();
    const b = bridge();
    const value = new FormData(event.currentTarget).get('label');
    if (b === undefined || typeof value !== 'string') return;
    void act(async () => {
      if (await b.profileRename(profile.id, value)) {
        setRenaming(null);
        await refresh();
      } else {
        setLine('That name cannot be used. Use 1 to 64 characters of plain text.');
      }
    });
  }

  function remove(profile: ProfileView): void {
    const b = bridge();
    if (b === undefined) return;
    void act(async () => {
      if (await b.profileRemove(profile.id)) {
        setRemoving(null);
        await refresh();
      } else {
        setLine(notRemoved(profile.label));
      }
    });
  }

  const addForms = (
    <>
      <form
        className="desktop-server-add"
        onSubmit={(event) => {
          void add(event);
        }}
      >
        <label htmlFor={id}>Server address</label>
        <input id={id} ref={field} type="text" inputMode="url" autoComplete="off" spellCheck={false} placeholder={example} />
        <button type="submit" disabled={busy}>
          Continue
        </button>
      </form>
      <InviteLink
        clientMounted={paused === undefined}
        leaving={{ server: current?.host ?? 'this server', help: view.keepHelp }}
        arrival={arrival}
        onArrivalTaken={onArrivalTaken}
        onInviteArrived={() => {
          if (addOptions.current !== null) addOptions.current.open = true;
        }}
      />
      <p className="hint">Another account on a server you have already saved is another entry: add the same address again.</p>
    </>
  );

  const storage = <StorageStatus view={view} onView={onView} />;
  const notice = view.notice === null ? null : (
    <p role="status" className="notice">
      {noticeLine(view.notice, current?.host ?? null)}
    </p>
  );

  return (
    <section className={held === undefined ? 'desktop-servers' : 'desktop-servers desktop-servers-paused'} aria-label="Servers">
      {heading ? <h2>Servers</h2> : null}
      {held === undefined ? (
        <>
          {notice}
          {storage}
        </>
      ) : null}
      {view.profiles.length === 0 ? <p className="hint">No servers are saved yet. Add the address of the Conch server you use.</p> : null}
      <ul className="desktop-server-list">
        {profiles.map((profile) => (
          <li key={profile.id} className={profile.active ? 'desktop-server desktop-server-active' : 'desktop-server'}>
            {renaming === profile.id ? (
              <form
                className="desktop-server-rename"
                onSubmit={(event) => {
                  rename(profile, event);
                }}
              >
                <label>
                  Name
                  <input name="label" type="text" defaultValue={profile.label} maxLength={64} autoComplete="off" spellCheck={false} />
                </label>
                <button type="submit" disabled={busy}>
                  Save name
                </button>
                <button
                  type="button"
                  onClick={() => {
                    setRenaming(null);
                  }}
                >
                  Cancel
                </button>
              </form>
            ) : (
              <>
                <span className="desktop-server-name">{profile.label}</span>
                <span className="desktop-server-host">{profile.host}</span>
                {profile === held && profile.account === null ? null : (
                  <span className="desktop-server-account">{profile.account ?? 'not signed in yet'}</span>
                )}
                {profile.active ? <span className="desktop-server-current">current</span> : null}
              </>
            )}
            {profile === held && paused !== undefined ? (
              <div className="desktop-server-hold">
                <p role="alert" className="notice">
                  {compat.state === 'unreachable' ? unreadable(compat.desktop) : pausedVersion(compat.server, compat.desktop)}
                </p>
                {profile.account === null || view.notice === 'server-unreachable' ? null : (
                  <p>{compat.state === 'unreachable' ? unreachableSavedSignIn : pausedSavedSignIn}</p>
                )}
                {compat.state !== 'unsupported' ? null : isTestBuild(compat.desktop) ? (
                  <p>{testBuildNextStep(compat.server)}</p>
                ) : (
                  <p>
                    <button
                      type="button"
                      onClick={() => {
                        runUpgrade('upgradeOpenServer');
                      }}
                    >
                      {serverReleaseLabel(serverTag)}
                    </button>{' '}
                    to sign in, or ask the server’s operator which app release to use.
                  </p>
                )}
                <button type="button" disabled={paused.checking} onClick={paused.retry}>
                  Check again
                </button>
              </div>
            ) : null}
            {removing === profile.id ? (
              <div className="desktop-server-confirm" role="alertdialog" aria-label={`Remove ${profile.label}`}>
                <p>
                  Remove {profile.label}? This deletes its saved sign-in and everything the app stored for it on this computer. Your account on the server is not
                  touched.
                </p>
                <button
                  type="button"
                  disabled={busy}
                  onClick={() => {
                    remove(profile);
                  }}
                >
                  Remove {profile.label}
                </button>
                <button
                  type="button"
                  onClick={() => {
                    setRemoving(null);
                  }}
                >
                  Keep
                </button>
              </div>
            ) : renaming === profile.id ? null : (
              <span className="desktop-server-actions">
                {profile.active ? null : (
                  <button
                    type="button"
                    disabled={busy}
                    aria-label={`Switch to ${profile.label}`}
                    onClick={() => {
                      void act(() => switchTo(profile.id));
                    }}
                  >
                    Switch
                  </button>
                )}
                <button
                  type="button"
                  aria-label={`Rename ${profile.label}`}
                  onClick={() => {
                    setRenaming(profile.id);
                  }}
                >
                  Rename
                </button>
                <button
                  type="button"
                  aria-label={`Remove ${profile.label}…`}
                  onClick={() => {
                    setRemoving(profile.id);
                  }}
                >
                  Remove
                </button>
              </span>
            )}
          </li>
        ))}
      </ul>
      <p className="hint">{switchingPrivacy}</p>
      {callLeaving === null ? null : (
        <CallLeave
          target={view.profiles.find((p) => p.id === callLeaving.target)?.label ?? 'that server'}
          where={callLeaving.where}
          sharing={callLeaving.sharing}
          {...(callLeaving.operator ? { operatorServer: current?.host ?? 'this server' } : {})}
          busy={busy}
          onConfirm={() => {
            void act(async () => {
              await switchTo(callLeaving.target, { leaveCall: true, ...(callLeaving.operator ? { endOperatorSignIn: true as const } : {}) });
              setCallLeaving(null);
            });
          }}
          onStay={() => {
            setCallLeaving(null);
          }}
        />
      )}
      {leaving === null ? null : (
        <OperatorLeave
          server={current?.host ?? 'this server'}
          help={view.keepHelp}
          busy={busy}
          onConfirm={() => {
            void act(() => switchTo(leaving, { endOperatorSignIn: true }));
          }}
          onStay={() => {
            setLeaving(null);
          }}
        />
      )}
      {shownLine === '' ? null : (
        <p role="alert" className="notice">
          {shownLine}
        </p>
      )}
      {held === undefined ? addForms : (
        <>
          {notice}
          <details ref={addOptions} className="desktop-server-options">
            <summary>Add a server or open an invite</summary>
            {addForms}
          </details>
          {storage}
        </>
      )}
    </section>
  );
}
