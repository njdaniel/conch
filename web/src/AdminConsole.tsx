// The administration console (ADR-014 design §10.1, §10.3, issue #1018): the
// area of Settings an operator or the owner sees, and a member does not. It is
// a list of sections, each one an issue of its own:
//
//   Server (#1018), Roles and permissions (A7, #1019), Members (A8, #1020)
//   and Channels (A9, #1021), then Reports (#1029). Requests and Permission
//   history (Permissions V2 B7a-7, #3256) come first and last. Temporary voice
//   rooms (B7b, #3258) follows Channels, on a server that has them.
//
// A section whose issue has not merged is omitted, never shown as working: a
// later issue adds its row to `sections` below and nothing else here moves.
//
// On a wide window the sections are one under another in the Settings drawer.
// On a phone Settings is a page and the sections are a list; each opens as its
// own page with a Back control, and no section scrolls sideways.
//
// Every control inside keys on whoami (admin/permissions.ts). The server
// decides every request again: nothing here is enforcement.
import { useContext, useEffect, useId, useMemo, useRef, useState, type ReactNode } from 'react';
import * as api from './api';
import { JoiningSettings, SettingsOpen } from './joiningSettings';
import { usePhone } from './phone';
import type { ChannelV0 } from './schema/channel';
import type { Permission } from './schema/permission';
import type { WhoAmIResponseV1 } from './schema/principal';
import { canDo } from './admin/permissions';
import { ChannelsSection } from './admin/ChannelsSection';
import { MembersSection } from './admin/MembersSection';
import { PermissionAudit } from './admin/PermissionAudit';
import { PermissionsSection } from './admin/PermissionsSection';
import { ReportsSection } from './admin/ReportsSection';
import { RecoveryRequests, useRecoveryQueue } from './admin/RecoveryRequests';
import { RequestsInbox } from './admin/RequestsInbox';
import { ServerSection } from './admin/ServerSection';
import { useTemporaryRooms } from './admin/temporaryRooms';
import { TemporaryRoomsSection } from './admin/TemporaryRoomsSection';
import { WhoCanPanel } from './admin/WhyPanel';

interface Section {
  readonly id: string;
  readonly label: string;
  // The heading of the section's page on a phone, when it is not the label.
  readonly title?: string;
  readonly badge?: string;
  readonly render: () => ReactNode;
}

export interface AdminConsoleProps {
  readonly who: WhoAmIResponseV1;
  readonly origin: string;
  readonly channels: readonly ChannelV0[];
  // The names the page knows, for the Reports section.
  readonly names?: ReadonlyMap<number, string>;
  // Counts the times the server said the permissions changed.
  readonly permissionsChanged: number;
  // Counts the server's words that the directory changed (conch.directory_changed.v1).
  readonly directoryChanged: number;
  // The page's channel list is read again after a change made in Channels.
  readonly onChannelsChanged: () => void;
  readonly onUnauthorized: () => void;
}

export function AdminConsole({ who, origin, channels, names, permissionsChanged, directoryChanged, onChannelsChanged, onUnauthorized }: AdminConsoleProps) {
  const phone = usePhone();
  const id = useId();
  // The section open as a page on a phone; null is the list.
  const [page, setPage] = useState<string | null>(null);
  const shown = useContext(SettingsOpen);
  const canRecover = who.role === 'operator' && canDo(who, 'act_as_members');
  // The inbox lists the recovery queue too, so opening its page reads it again.
  const recovery = useRecoveryQueue(shown && canRecover, phone && (page === 'recovery' || page === 'requests'), onUnauthorized);
  const serverName = useServerName(shown, onUnauthorized);
  const where = serverName === null || serverName === '' ? 'this server' : serverName;
  const channelNames = useMemo(() => new Map(channels.map((c) => [c.id, c.name])), [channels]);
  const pending = recovery.queue === null || recovery.queue === 'failed' ? 0 : recovery.queue.length;
  const recoveryBadge = pending > 0 ? `${String(pending)} pending` : '';
  const heading = useRef<HTMLHeadingElement>(null);
  const opener = useRef<string | null>(null);
  const list = useRef<HTMLUListElement>(null);
  // A request from the Server section's summary lines to bring a cell of the
  // matrix into view; n counts them so each is met once.
  const [jump, setJump] = useState<{ readonly permission: Permission; readonly n: number } | undefined>(undefined);
  // So with a lobby's "Channel settings": a row of Channels, by name.
  const [jumpChannel, setJumpChannel] = useState<{ readonly name: string; readonly n: number } | undefined>(undefined);
  const rooms = useTemporaryRooms(shown && who.role === 'operator', permissionsChanged, directoryChanged, onUnauthorized);
  const openRoles = (permission: Permission) => {
    setJump((now) => ({ permission, n: (now?.n ?? 0) + 1 }));
    setPage('roles');
  };

  // An operator sent to Joining from a refused invite lands on the Server
  // section, whichever page the phone was on.
  const sentHere = useContext(JoiningSettings)?.count ?? 0;
  useEffect(() => {
    if (sentHere > 0) setPage('server');
  }, [sentHere]);

  // The sections that exist, in order.
  const sections: readonly Section[] = [
    // Requests (issue #3256): what waits on someone, each opening the place
    // where it is decided. Every operator: the server lists what is theirs.
    {
      id: 'requests',
      label: 'Requests',
      title: `Requests in ${where}`,
      render: () => (
        <>
          {phone ? null : <h4 className="recovery-heading">Requests in {where}</h4>}
          <RequestsInbox
            who={who}
            channels={channelNames}
            {...(canRecover
              ? {
                  recovery,
                  onOpenRecovery: () => {
                    if (phone) setPage('recovery');
                    else document.getElementById(`${id}-recovery`)?.focus();
                  },
                }
              : {})}
            onUnauthorized={onUnauthorized}
          />
        </>
      ),
    },
    {
      id: 'server',
      label: 'Server',
      render: () => (
        <ServerSection
          who={who}
          origin={origin}
          channels={channels}
          refresh={permissionsChanged}
          onOpenRoles={openRoles}
          onUnauthorized={onUnauthorized}
        />
      ),
    },
    {
      id: 'roles',
      label: 'Roles and permissions',
      render: () => (
        <PermissionsSection
          who={who}
          refresh={permissionsChanged}
          {...(names === undefined ? {} : { names })}
          {...(jump === undefined ? {} : { focus: jump })}
          noRooms={rooms.available === false}
          onUnauthorized={onUnauthorized}
        />
      ),
    },
    // Who can, and why (Permissions V2 B7a, #3255): a person's or an agent's
    // yes or no for one action, and the chain behind it.
    {
      id: 'why',
      label: 'Who can, and why',
      render: () => <WhoCanPanel who={who} channels={channels} onUnauthorized={onUnauthorized} />,
    },
    // Members (A8, #1020): the directory with the operator fields, and the
    // one menu of what the viewer may do to each person.
    {
      id: 'members',
      label: 'Members',
      render: () => (
        <MembersSection who={who} origin={origin} refresh={permissionsChanged} directoryTick={directoryChanged} channelIds={channels.map((c) => String(c.id)).join(',')} onUnauthorized={onUnauthorized} />
      ),
    },
    // Channels (A9, #1021): only for a holder of manage_channels, who is the
    // one the server lets list every channel. A channel manager without it
    // manages their own channels from the channel itself.
    ...(canDo(who, 'manage_channels')
      ? [
          {
            id: 'channels',
            label: 'Channels',
            render: () => <ChannelsSection who={who} refresh={permissionsChanged} directoryTick={directoryChanged} {...(jumpChannel === undefined ? {} : { focus: jumpChannel })} onChannelsChanged={onChannelsChanged} onUnauthorized={onUnauthorized} />,
          },
        ]
      : []),
    // Temporary voice rooms (Permissions V2 B7b, #3258): for a holder of
    // change_server_settings, on a server that says it has them. One that
    // cannot make a room yet is offered no settings that would do nothing.
    ...(canDo(who, 'change_server_settings') && rooms.available === true
      ? [
          {
            id: 'rooms',
            label: 'Temporary voice rooms',
            render: () => (
              <TemporaryRoomsSection
                who={who}
                rooms={rooms}
                refresh={permissionsChanged}
                directoryTick={directoryChanged}
                onOpenRoles={() => {
                  openRoles('create_temporary_rooms');
                }}
                onOpenChannel={(name) => {
                  setJumpChannel((now) => ({ name, n: (now?.n ?? 0) + 1 }));
                  setPage('channels');
                }}
                onUnauthorized={onUnauthorized}
              />
            ),
          },
        ]
      : []),
    ...(canRecover ? [{
      id: 'recovery',
      label: 'Recovery requests',
      badge: recoveryBadge,
      render: () => shown ? (
        <>
          {phone ? null : <h4 id={`${id}-recovery`} tabIndex={-1} className="recovery-heading">Recovery requests {recoveryBadge ? <span className="recovery-badge">{recoveryBadge}</span> : null}</h4>}
          <RecoveryRequests origin={origin} state={recovery} onUnauthorized={onUnauthorized} />
        </>
      ) : null,
    }] : []),
    {
      id: 'reports',
      label: 'Reports',
      render: () => <ReportsSection {...(names === undefined ? {} : { names })} onUnauthorized={onUnauthorized} />,
    },
    // Permission history (issue #3256): for a holder of read_audit_log, the
    // one the server lets read the trail.
    ...(canDo(who, 'read_audit_log')
      ? [
          {
            id: 'history',
            label: 'Permission history',
            title: `Permission history in ${where}`,
            render: () => <PermissionAudit heading={`Permission history in ${where}`} channels={channelNames} alwaysOpen={phone} onUnauthorized={onUnauthorized} />,
          },
        ]
      : []),
  ];

  const current = sections.find((s) => s.id === page) ?? null;
  // The id, not the section: the sections are made afresh on every render, and
  // an effect that depended on them would take focus back on each one.
  const currentId = current?.id ?? null;

  // A page takes focus when it opens; the list gets it back on Back.
  useEffect(() => {
    if (!phone) return;
    if (currentId !== null) heading.current?.focus();
    else if (opener.current !== null) {
      list.current?.querySelector<HTMLElement>(`[data-section="${opener.current}"]`)?.focus();
      opener.current = null;
    }
  }, [phone, currentId]);

  if (!phone) {
    return (
      <div className="admin-console">
        <h3 id={`${id}-title`}>Server administration</h3>
        {sections.map((s) => (
          <div key={s.id} className="admin-section">
            {s.render()}
          </div>
        ))}
      </div>
    );
  }

  if (current === null) {
    return (
      <div className="admin-console phone">
        <h3 id={`${id}-title`}>Server administration</h3>
        <ul ref={list} className="section-list" aria-labelledby={`${id}-title`}>
          {sections.map((s) => (
            <li key={s.id}>
              <button
                type="button"
                data-section={s.id}
                onClick={() => {
                  opener.current = s.id;
                  setPage(s.id);
                }}
              >
                {s.label}
                {s.badge ? <> <span className="recovery-badge">{s.badge}</span></> : null}
              </button>
            </li>
          ))}
        </ul>
      </div>
    );
  }

  return (
    <div className="admin-console phone page">
      <button
        type="button"
        className="back"
        onClick={() => {
          setPage(null);
          setJumpChannel(undefined);
        }}
      >
        Back to administration
      </button>
      <h3 ref={heading} tabIndex={-1}>
        {current.title ?? current.label}
      </h3>
      {current.render()}
    </div>
  );
}

// useServerName reads the server's name each time Settings opens, for the
// headings "Requests in <name>" and "Permission history in <name>"; null
// until it is read, or when it cannot be.
function useServerName(shown: boolean, onUnauthorized: () => void): string | null {
  const [name, setName] = useState<string | null>(null);
  useEffect(() => {
    if (!shown) return;
    let live = true;
    void api.joinSettings().then((result) => {
      if (!live) return;
      if (result.ok) setName(result.value.server_name);
      else if (result.failure === 'unauthorized') onUnauthorized();
    });
    return () => {
      live = false;
    };
  }, [shown, onUnauthorized]);
  return name;
}
