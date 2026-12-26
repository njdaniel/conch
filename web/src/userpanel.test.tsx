import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { UserPanel } from './UserPanel';
import type { ConnectionState } from './state/connection';

afterEach(cleanup);

function setup(connection: ConnectionState, settingsOpen = false) {
  const onToggleSettings = vi.fn();
  render(<UserPanel id={3} name="Alice" origin="https://chat.example.test" connection={connection} settingsOpen={settingsOpen}
    settingsButton={null} onToggleSettings={onToggleSettings} />);
  return onToggleSettings;
}

describe('UserPanel', () => {
  it('names you, the server and Settings', () => {
    setup('connected');
    const status = screen.getByRole('status', { name: 'Status' });
    expect(status.textContent).toContain('Alice');
    expect(status.textContent).toContain('https://chat.example.test');
    expect(screen.getByRole('button', { name: 'Settings' }).getAttribute('aria-expanded')).toBe('false');
  });

  it.each([
    ['connected', 'Connected'],
    ['connecting', 'Connecting'],
    ['reconnecting', 'Reconnecting'],
    ['signedOut', 'Signed out'],
  ] as const)('reads %s out as words, never colour alone', (state, words) => {
    setup(state);
    const status = screen.getByRole('status', { name: 'Status' });
    expect(status.textContent).toContain(words);
    // Connected is read out but not drawn; anything else is drawn as words.
    expect(status.querySelector('.user-conn')?.classList.contains('user-conn-ok')).toBe(state === 'connected');
    expect(status.querySelector('.user-dot')?.getAttribute('aria-hidden')).toBe('true');
  });

  it('toggles Settings and reports it open', () => {
    const toggle = setup('connected', true);
    const button = screen.getByRole('button', { name: 'Settings' });
    expect(button.getAttribute('aria-expanded')).toBe('true');
    fireEvent.click(button);
    expect(toggle).toHaveBeenCalledTimes(1);
  });
});
