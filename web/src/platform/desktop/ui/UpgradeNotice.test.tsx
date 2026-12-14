// The "update available" notice (issue #2905): shown from main's state only,
// held back while main says a call or a share is on, and every action a verb
// with no argument; the page never names an address.
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { DesktopUpgradeBridge, UpgradeView } from '../bridge';
import { UpgradeNotice } from './UpgradeNotice';

function install(first: UpgradeView) {
  let listener: (view: UpgradeView) => void = () => undefined;
  const upgradeOpen = vi.fn(() => Promise.resolve());
  const upgradeOpenServer = vi.fn(() => Promise.resolve());
  const upgradeDismiss = vi.fn(() => Promise.resolve());
  const b: DesktopUpgradeBridge = {
    upgradeState: () => Promise.resolve(first),
    upgradeOpen,
    upgradeOpenServer,
    upgradeDismiss,
    onUpgradeState: (l) => {
      listener = l;
      return () => {
        listener = () => undefined;
      };
    },
  };
  Object.defineProperty(window, 'conchDesktop', { value: b, configurable: true, writable: true });
  return {
    push: (view: UpgradeView) => {
      act(() => {
        listener(view);
      });
    },
    upgradeOpen,
    upgradeOpenServer,
    upgradeDismiss,
  };
}

const settle = () =>
  act(async () => {
    await Promise.resolve();
  });

afterEach(() => {
  cleanup();
  Reflect.deleteProperty(window, 'conchDesktop');
});

describe('UpgradeNotice', () => {
  it.each([{ status: 'off' }, { status: 'unknown' }, { status: 'current' }] as const)('shows nothing for %o', async (view) => {
    install(view);
    const { container } = render(<UpgradeNotice />);
    await settle();
    expect(container.textContent).toBe('');
  });

  it('shows nothing without the upgrade bridge', () => {
    Object.defineProperty(window, 'conchDesktop', { value: {}, configurable: true, writable: true });
    const { container } = render(<UpgradeNotice />);
    expect(container.textContent).toBe('');
  });

  it('waits during a call or a share, and appears once main says neither is on', async () => {
    const w = install({ status: 'available', newest: 'v0.1.0-alpha.33', server: null, show: false });
    const { container } = render(<UpgradeNotice />);
    await settle();
    expect(container.textContent).toBe('');
    w.push({ status: 'available', newest: 'v0.1.0-alpha.33', server: null, show: true });
    expect(screen.getByText('Conch v0.1.0-alpha.33 is available.')).toBeTruthy();
    // A call starting again hides it.
    w.push({ status: 'available', newest: 'v0.1.0-alpha.33', server: null, show: false });
    expect(container.textContent).toBe('');
  });

  it('opens the newest through main, with no argument', async () => {
    const w = install({ status: 'available', newest: 'v0.1.0-alpha.33', server: 'v0.1.0-alpha.33', show: true });
    render(<UpgradeNotice />);
    expect(await screen.findByText('Conch v0.1.0-alpha.33 is available. It matches your server.')).toBeTruthy();
    // The server's match is the newest: one button, not two.
    expect(screen.queryByRole('button', { name: /for this server/ })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Get Conch v0.1.0-alpha.33' }));
    expect(w.upgradeOpen).toHaveBeenCalledWith();
    expect(screen.queryByRole('link')).toBeNull();
  });

  it('offers the server’s match beside the newest', async () => {
    const w = install({ status: 'available', newest: 'v0.1.0-alpha.33', server: 'v0.1.0-alpha.32', show: true });
    render(<UpgradeNotice />);
    expect(await screen.findByText('Conch v0.1.0-alpha.33 is available. Conch v0.1.0-alpha.32 matches your server.')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Get Conch v0.1.0-alpha.32 for this server' }));
    expect(w.upgradeOpenServer).toHaveBeenCalledWith();
  });

  it('with only the server’s match, offers only that', async () => {
    const w = install({ status: 'available', newest: null, server: 'v1.1.0-rc.1', show: true });
    render(<UpgradeNotice />);
    expect(await screen.findByText('Conch v1.1.0-rc.1 matches your server.')).toBeTruthy();
    expect(screen.queryByRole('button', { name: /^Get Conch v1\.1\.0-rc\.1$/ })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Get Conch v1.1.0-rc.1 for this server' }));
    expect(w.upgradeOpenServer).toHaveBeenCalledWith();
  });

  it('dismisses through main', async () => {
    const w = install({ status: 'available', newest: 'v0.1.0-alpha.33', server: null, show: true });
    render(<UpgradeNotice />);
    fireEvent.click(await screen.findByRole('button', { name: 'Not now' }));
    expect(w.upgradeDismiss).toHaveBeenCalledWith();
  });
});
