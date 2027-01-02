import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';
import * as api from './api';
import { ChangeName } from './ChangeName';

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const form = (name: string) => <ChangeName id={2} name={name} onRenamed={() => undefined} onUnauthorized={() => undefined} />;
const field = () => screen.getByRole<HTMLInputElement>('textbox', { name: 'New name' });

it('follows the latest name until the field is edited', () => {
  const rename = vi.spyOn(api, 'renamePrincipal').mockResolvedValue({ ok: false, failure: 'network' });
  const { rerender } = render(form('Ada'));
  fireEvent.click(screen.getByRole('button', { name: 'Change your name' }));
  rerender(form('Grace'));
  expect(field().value).toBe('Grace');
  fireEvent.submit(screen.getByRole('form', { name: 'Change your name' }));
  expect(rename).not.toHaveBeenCalled();
});

it('keeps a typed name and explains the change before saving', () => {
  const { rerender } = render(form('Ada'));
  fireEvent.click(screen.getByRole('button', { name: 'Change your name' }));
  fireEvent.change(field(), { target: { value: 'Draft' } });
  rerender(form('Grace'));
  expect(field().value).toBe('Draft');
  expect(screen.getByText('Your name changed while you were typing.')).toBeDefined();
});
