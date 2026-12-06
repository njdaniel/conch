// What the app says of the server's release (issue #946): the state that
// replaces the client for a server that is not on the tested list, and the
// development warnings. The blocked server's row explains the hold. Main
// decides; this only shows.
import { useState } from 'react';

import { bridge } from '../access';
import type { CompatView, ProfilesView } from '../bridge';
import { ServerList } from './ServerList';
import { incompatibleLine, overrideLine, untested } from './text';

// blocks: the states in which the client is not shown at all.
export function blocks(compat: CompatView): boolean {
  return compat.state === 'unsupported' || compat.state === 'unreachable';
}

export function Unsupported({ view, onView }: { readonly view: ProfilesView; readonly onView: (view: ProfilesView) => void }) {
  const { compat } = view;
  const [busy, setBusy] = useState(false);

  async function retry(): Promise<void> {
    const b = bridge();
    if (b === undefined || busy) return;
    setBusy(true);
    try {
      const next = await b.storageRetry();
      // Main reloads the document if the server becomes compatible.
      if (blocks(next.compat)) onView(next);
    } catch {
      // The last verdict stays on screen.
    } finally {
      setBusy(false);
    }
  }

  return (
    <main className="signin desktop-chooser">
      <h1>Conch</h1>
      <ServerList
        view={view}
        onView={onView}
        heading
        paused={{
          checking: busy,
          retry: () => {
            void retry();
          },
        }}
      />
      {compat.override ? <DevelopmentNote compat={compat} /> : null}
    </main>
  );
}

// DevelopmentNote is the persistent warning of the development flag, and, for
// a server it let through, the untested version.
export function DevelopmentNote({ compat }: { readonly compat: CompatView }) {
  return (
    <section role="note" aria-label="Development build" className="notice desktop-dev-note">
      <p>{overrideLine}</p>
      {compat.state === 'unlisted' ? <p>{untested(compat.server, compat.desktop)}</p> : null}
    </section>
  );
}

export function Incompatible({ compat }: { readonly compat: CompatView }) {
  return compat.invalid === null ? null : (
    <p role="alert" className="notice desktop-incompatible">
      {incompatibleLine(compat.invalid, compat.server, compat.desktop)}
    </p>
  );
}
