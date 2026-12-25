// The confirmation before a switch leaves a live call (issue #2726).
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { CallLeave } from './CallLeave';
import { callLeave } from './text';

afterEach(cleanup);

function draw(extra: { operatorServer?: string } = {}) {
  const onConfirm = vi.fn();
  const onStay = vi.fn();
  render(<CallLeave target="Book club" where="#lounge on Camp Conch" busy={false} onConfirm={onConfirm} onStay={onStay} {...extra} />);
  return { onConfirm, onStay };
}

describe('CallLeave', () => {
  it('is an alertdialog with a name, and says what the switch leaves', () => {
    draw();
    const dialog = screen.getByRole('alertdialog', { name: callLeave.name });
    expect(dialog.querySelector('p')?.textContent).toBe('Switch to Book club? You are in voice in #lounge on Camp Conch. Switching leaves that call.');
    expect(screen.getByRole('button', { name: 'Leave voice and switch' })).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Stay here' })).toBeTruthy();
  });

  it('says the share stops when only a share is live', () => {
    const onStay = vi.fn();
    render(<CallLeave target="Book club" where="#lounge on Camp Conch" sharing busy={false} onConfirm={vi.fn()} onStay={onStay} />);
    expect(screen.getByRole('alertdialog').querySelector('p')?.textContent).toBe('Switch to Book club? You are sharing your screen in #lounge on Camp Conch. Switching stops the share.');
  });

  it('puts the focus on Stay here, and Escape picks it', () => {
    const { onConfirm, onStay } = draw();
    const stay = screen.getByRole('button', { name: 'Stay here' });
    expect(document.activeElement).toBe(stay);
    fireEvent.keyDown(stay, { key: 'Escape' });
    expect(onStay).toHaveBeenCalledTimes(1);
    expect(onConfirm).not.toHaveBeenCalled();
  });

  it('confirms only with the Leave button', () => {
    const { onConfirm, onStay } = draw();
    fireEvent.click(screen.getByRole('button', { name: 'Leave voice and switch' }));
    expect(onConfirm).toHaveBeenCalledTimes(1);
    expect(onStay).not.toHaveBeenCalled();
  });

  it('names the operator sign-in too, in the same dialog, when the switch also ends it', () => {
    draw({ operatorServer: 'camp.example' });
    expect(screen.getAllByRole('alertdialog')).toHaveLength(1);
    expect(screen.getByRole('alertdialog').textContent).toContain('operator sign-in on camp.example');
  });
});
