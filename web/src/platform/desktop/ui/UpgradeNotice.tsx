// The "update available" notice (issue #2905; desktop-updates.md §8.1). Main
// checks GitHub, chooses the release and sends the state
// (desktop/main/update-notice.ts); this shows it and, on the person's click,
// asks main to open the page. It names no address: main builds each one. It
// shows nothing while a call or a screen share is on (main says show: false),
// and it downloads and installs nothing.
import { useEffect, useState } from 'react';

import { usePageModal } from '../../../pageModal';
import { upgradeBridge } from '../access';
import type { UpgradeView } from '../bridge';
import { upgradeLine, upgradeText } from './text';

// useUpgrade is main's state, asked once and then followed. ask is a value
// whose change asks again (the active server's version, which main reads at
// the time of the ask).
export function useUpgrade(ask?: unknown): UpgradeView | null {
  const [view, setView] = useState<UpgradeView | null>(null);
  useEffect(() => {
    const b = upgradeBridge();
    if (b?.upgradeState === undefined || b.onUpgradeState === undefined) return;
    let live = true;
    const off = b.onUpgradeState((next) => {
      if (live) setView(next);
    });
    b.upgradeState().then(
      (now) => {
        if (live) setView(now);
      },
      () => undefined,
    );
    return () => {
      live = false;
      off();
    };
  }, [ask]);
  return view;
}

// runUpgrade sends one verb on the person's click; a refusal changes nothing
// on screen.
export function runUpgrade(verb: 'upgradeOpen' | 'upgradeOpenServer' | 'upgradeDismiss'): void {
  void upgradeBridge()?.[verb]?.().catch(() => undefined);
}

export function UpgradeNotice() {
  const view = useUpgrade();
  // Behind a modal of the lobby the notice is inert (pageModal).
  const modal = usePageModal();
  if (view?.status !== 'available' || !view.show) return null;
  return (
    <section role="status" aria-label={upgradeText.label} className="notice desktop-update" inert={modal}>
      <p>{upgradeLine(view.newest, view.server)}</p>
      <p className="hint">{upgradeText.how}</p>
      {view.newest === null ? null : (
        <>
          <button
            type="button"
            onClick={() => {
              runUpgrade('upgradeOpen');
            }}
          >
            {upgradeText.get(view.newest)}
          </button>{' '}
        </>
      )}
      {view.server === null || view.server === view.newest ? null : (
        <>
          <button
            type="button"
            onClick={() => {
              runUpgrade('upgradeOpenServer');
            }}
          >
            {upgradeText.getForServer(view.server)}
          </button>{' '}
        </>
      )}
      <button
        type="button"
        onClick={() => {
          runUpgrade('upgradeDismiss');
        }}
      >
        {upgradeText.dismiss}
      </button>
    </section>
  );
}
