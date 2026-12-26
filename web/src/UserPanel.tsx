import type { Ref } from 'react';
import { Avatar, Glyph } from './Icons';
import { connectionLabel, type ConnectionState } from './state/connection';

// Who you are, which server, the connection and Settings, at the foot of the
// channel sidebar on a desktop-width window. The connection is a dot on the
// avatar plus words whenever it is not Connected; "Connected" stays in the
// text read out, hidden from sight, so the state is never colour alone (UX-01).
// A phone keeps these in its top bar instead.
export function UserPanel({ id, name, avatar, origin, connection, settingsOpen, settingsButton, onToggleSettings }: {
  readonly id: number;
  readonly name: string;
  readonly avatar?: string | null;
  readonly origin: string;
  readonly connection: ConnectionState;
  readonly settingsOpen: boolean;
  readonly settingsButton: Ref<HTMLButtonElement>;
  readonly onToggleSettings: () => void;
}) {
  return (
    <div className="user-panel">
      <div role="status" aria-label="Status" className="user-status">
        <span className={`user-face conn-${connection}`}>
          <Avatar id={id} name={name} avatar={avatar} />
          <span className="user-dot" aria-hidden="true" />
        </span>
        <span className="user-text">
          <span className="user-who">{name}</span>
          {/* The full address is its tooltip, and wraps in Settings for hosts cut short here. */}
          <span className="user-server" title={origin}>{origin}</span>
          <span className={`user-conn conn-${connection}${connection === 'connected' ? ' user-conn-ok' : ''}`}>{connectionLabel(connection)}</span>
        </span>
      </div>
      <button
        ref={settingsButton}
        type="button"
        className="icon-button quiet"
        aria-expanded={settingsOpen}
        aria-controls="settings-panel"
        title="Settings"
        onClick={onToggleSettings}
      >
        <Glyph name="settings" />
        <span className="label">Settings</span>
      </button>
    </div>
  );
}
