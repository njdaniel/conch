// The strip over the client in the desktop app: the active server's host and
// the account signed in, always (issue #945), and the server rail at the
// window's left edge (./ServerRail, issue #2725), whose Manage servers opens
// the server list. It asks main for the view periodically and when the window
// comes back from the tray, so a sign-in notice appears even if the window was
// hidden, and the rail's sign-in states follow. The rail's Inbox opens one
// view of what waits on every saved server (./Inbox, issue #3037).
import { useEffect, useState } from 'react';

import { usePageModal } from '../../../pageModal';
import { bridge, inviteBridge } from '../access';
import type { InviteCheck, ProfileSwitchRefusal, ProfilesView } from '../bridge';
import { CallLeave } from './CallLeave';
import { DevelopmentNote, Incompatible } from './Compat';
import { DesktopSettings } from './DesktopSettings';
import { Inbox } from './Inbox';
import { OperatorLeave } from './OperatorLeave';
import { ServerList } from './ServerList';
import { ServerRail } from './ServerRail';
import { noticeLine, operatorKeepCompletion } from './text';

const POLL_MS = 2_000;

export function ProfileBar({ initial }: { readonly initial: ProfilesView }) {
  const [view, setView] = useState(initial);
  const [open, setOpen] = useState(false);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [inboxOpen, setInboxOpen] = useState(false);
  // A conch:// link that reached the app (issue #1592), as main checked it.
  // It opens the server panel, where the invite choice or refusal is shown.
  // Nothing is contacted or switched until the person's click there.
  const [arrival, setArrival] = useState<InviteCheck | null>(null);
  // Add a server asks the list to focus its address field: a count, so that
  // each click asks again.
  const [addAsked, setAddAsked] = useState(0);
  // The server a rail switch was refused for: the operator confirmation is
  // shown (issue #2724).
  const [leaving, setLeaving] = useState<string | null>(null);
  const [leavingBusy, setLeavingBusy] = useState(false);
  // The switch main refused because a call is live (issue #2726): the server
  // asked for, where the call is, and whether the same switch also ends an
  // operator's window-only sign-in.
  const [callLeaving, setCallLeaving] = useState<{ readonly target: string; readonly where: string; readonly sharing: boolean; readonly operator: boolean } | null>(null);
  function refused(target: string, refusal: ProfileSwitchRefusal): void {
    if (refusal === 'operator-window-only') setLeaving(target);
    else setCallLeaving({ target, where: refusal.where, sharing: refusal.sharing === true, operator: refusal.endsOperatorSignIn === true });
  }

  // Asked for once at mount (a cold start's link waited for this page) and
  // whenever main says one arrived.
  useEffect(() => {
    const b = inviteBridge();
    if (b?.inviteArrived === undefined) return;
    let live = true;
    const ask = (): void => {
      void b.inviteArrived?.().then(
        (answer) => {
          if (!live || answer === null) return;
          setArrival(answer);
          setOpen(true);
        },
        () => undefined,
      );
    };
    ask();
    const stop = b.onInviteArrived?.(ask);
    return () => {
      live = false;
      stop?.();
    };
  }, []);

  useEffect(() => {
    const b = bridge();
    if (b === undefined) return;
    let live = true;
    let requested = 0;
    let applied = 0;
    const refresh = (): void => {
      const request = ++requested;
      void b.profiles().then(
        (next) => {
          if (live && request > applied) {
            applied = request;
            setView(next);
          }
        },
        () => undefined,
      );
    };
    const onVisibility = (): void => {
      if (document.visibilityState === 'visible') refresh();
    };
    const timer = setInterval(refresh, POLL_MS);
    window.addEventListener('focus', refresh);
    document.addEventListener('visibilitychange', onVisibility);
    return () => {
      live = false;
      clearInterval(timer);
      window.removeEventListener('focus', refresh);
      document.removeEventListener('visibilitychange', onVisibility);
    };
  }, []);

  const current = view.profiles.find((p) => p.id === view.active);
  const kept = view.storage.kind === 'protected';
  const operatorWindowOnly = view.notice === 'operator-window-only' || operatorKeepCompletion(view.notice) !== undefined;

  // Behind a modal of the lobby the strip, its notes and its panels are inert
  // (pageModal). The strip is a direct child of the page (the layout's rules
  // select it so), so it carries the attribute itself; the rest is in a
  // wrapper that draws nothing of its own.
  const modal = usePageModal();
  return (
    <>
      <ServerRail
        view={view}
        manageOpen={open}
        onAdd={() => {
          setOpen(true);
          setAddAsked((n) => n + 1);
        }}
        onManage={() => {
          setOpen(!open);
        }}
        onRefused={refused}
        inboxOpen={inboxOpen}
        onInbox={() => {
          setInboxOpen(!inboxOpen);
        }}
      />
      <header className="desktop-bar" aria-label="Server" inert={modal}>
        <span className="desktop-bar-host">{current?.host ?? 'No server'}</span>
        <span className="desktop-bar-account">{current?.account ?? 'not signed in yet'}</span>
        {kept || operatorWindowOnly ? null : <span className="desktop-bar-session">sign-in kept until the app closes</span>}
        {/* The open server list already shows the operator note; say it once. */}
        {view.notice === null || (open && operatorWindowOnly) ? null : <span className="desktop-bar-notice">{noticeLine(view.notice, current?.host ?? null)}</span>}
        <button
          type="button"
          className="desktop-bar-settings"
          aria-expanded={settingsOpen}
          onClick={() => {
            setSettingsOpen(!settingsOpen);
          }}
        >
          Desktop app
        </button>
      </header>
      <div className="page-scope" inert={modal}>
      {view.compat.override ? <DevelopmentNote compat={view.compat} /> : null}
      <Incompatible compat={view.compat} />
      {settingsOpen ? <DesktopSettings /> : null}
      {inboxOpen ? (
        <Inbox
          view={view}
          onClose={() => {
            setInboxOpen(false);
          }}
          onRefused={refused}
        />
      ) : null}
      {callLeaving === null ? null : (
        <CallLeave
          target={view.profiles.find((p) => p.id === callLeaving.target)?.label ?? 'that server'}
          where={callLeaving.where}
          sharing={callLeaving.sharing}
          {...(callLeaving.operator ? { operatorServer: current?.host ?? 'this server' } : {})}
          busy={leavingBusy}
          onConfirm={() => {
            const b = bridge();
            if (b === undefined || leavingBusy) return;
            setLeavingBusy(true);
            // The confirmation goes with this click (main checks the act).
            void b
              .profileSwitch(callLeaving.target, { leaveCall: true, ...(callLeaving.operator ? { endOperatorSignIn: true as const } : {}) })
              .catch(() => undefined)
              .finally(() => {
                setLeavingBusy(false);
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
          busy={leavingBusy}
          onConfirm={() => {
            const b = bridge();
            if (b === undefined || leavingBusy) return;
            setLeavingBusy(true);
            // The confirmation goes with this click (main checks the act).
            void b
              .profileSwitch(leaving, { endOperatorSignIn: true })
              .catch(() => undefined)
              .finally(() => {
                setLeavingBusy(false);
                setLeaving(null);
              });
          }}
          onStay={() => {
            setLeaving(null);
          }}
        />
      )}
      {open ? (
        <ServerList
          view={view}
          onView={setView}
          focusAdd={addAsked}
          arrival={arrival}
          onArrivalTaken={() => {
            setArrival(null);
          }}
        />
      ) : null}
      </div>
    </>
  );
}
