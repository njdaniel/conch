import { fireEvent } from '@testing-library/react';
import { expect } from 'vitest';

// Presses a button twice while its request is held (issue #3777). A busy
// button keeps the focus, so it is not `disabled`; it says it is off and busy,
// and the second press must send nothing (the caller counts the requests).
export function pressTwice(button: HTMLElement): void {
  button.focus();
  fireEvent.click(button);
  expect(button.hasAttribute('disabled')).toBe(false);
  expect(button.getAttribute('aria-disabled')).toBe('true');
  expect(button.getAttribute('aria-busy')).toBe('true');
  fireEvent.click(button);
  expect(document.activeElement).toBe(button);
}

// held is a request the server never answers.
export const held = <T = Response>(): Promise<T> => new Promise<T>(() => undefined);
