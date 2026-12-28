// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { useEffect, useState } from 'react';
import { afterEach, expect, it, vi } from 'vitest';
import { BodyBoundary } from './Linkified';
import { PageErrorBoundary } from './PageErrorBoundary';
import type { NativeVoiceView } from './platform/desktop/bridge';
import type { NativeVoice } from './platform/types';
import { reportRenderError } from './renderError';

function fail(): never {
  const error = new TypeError('private error message');
  error.stack = 'private error stack';
  throw error;
}

function BrokenRender() {
  return fail();
}

function BrokenEffect() {
  useEffect(fail, []);
  return <p>Client page</p>;
}

const quiet = { onCaughtError: () => undefined };
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

it.each([
  ['render', BrokenRender],
  ['effect', BrokenEffect],
] as const)('shows recovery when a component throws in %s', (_where, Broken) => {
  const { container } = render(<PageErrorBoundary browser><Broken /></PageErrorBoundary>, quiet);

  expect(document.activeElement).toBe(screen.getByRole('heading', { name: 'Something went wrong' }));
  expect(screen.getByRole('button', { name: 'Reload page' })).toBeDefined();
  expect(screen.getByText('Reload the page to carry on. If you were signed in, you stay signed in.')).toBeDefined();
  expect(screen.getByText('Error name: TypeError', { selector: 'small' })).toBeDefined();
  expect(screen.getByText('If you were in a call, you left it.')).toBeDefined();
  expect(screen.queryByText('Client page')).toBeNull();
  expect(container.textContent).not.toContain('private error');
});

it('reports one name-only line when a message body catches a render error', () => {
  const log = vi.spyOn(console, 'error').mockImplementation(() => undefined);
  render(
    <PageErrorBoundary browser>
      <BodyBoundary text="Plain message body"><BrokenRender /></BodyBoundary>
    </PageErrorBoundary>,
    { onCaughtError: reportRenderError },
  );

  expect(screen.getByText('Plain message body')).toBeDefined();
  expect(screen.queryByRole('heading', { name: 'Something went wrong' })).toBeNull();
  expect(log.mock.calls).toEqual([['Conch render error: TypeError']]);
});

it.each([
  ['a name with spaces', Object.assign(new Error(), { name: 'private name' })],
  ['a name with a newline', Object.assign(new Error(), { name: 'TypeError\n' })],
  ['a non-string name', Object.assign(new Error(), { name: { toString: () => 'TypeError' } })],
] as const)('uses unknown for %s in the page and the console', (_case, thrown) => {
  const log = vi.spyOn(console, 'error').mockImplementation(() => undefined);
  function BrokenName(): never { throw thrown; }
  render(<PageErrorBoundary browser><BrokenName /></PageErrorBoundary>, { onCaughtError: reportRenderError });

  expect(screen.getByText('Error name: unknown', { selector: 'small' })).toBeDefined();
  expect(log.mock.calls).toEqual([['Conch render error: unknown']]);
});

it('limits the error name to 64 characters on the page and in the console', () => {
  const log = vi.spyOn(console, 'error').mockImplementation(() => undefined);
  const name = 'E'.repeat(64);
  reportRenderError(Object.assign(new Error(), { name }));
  function LongName(): never { throw Object.assign(new Error(), { name: `${name}E` }); }
  render(<PageErrorBoundary browser><LongName /></PageErrorBoundary>, { onCaughtError: reportRenderError });

  expect(screen.getByText('Error name: unknown', { selector: 'small' })).toBeDefined();
  expect(log.mock.calls).toEqual([[`Conch render error: ${name}`], ['Conch render error: unknown']]);
});

it('reports unknown for a thrown value that is not an Error', () => {
  const log = vi.spyOn(console, 'error').mockImplementation(() => undefined);
  reportRenderError('private error message');
  expect(log.mock.calls).toEqual([['Conch render error: unknown']]);
});

it('says the person left their known desktop private call', () => {
  const view: NativeVoiceView = {
    status: 'running', generation: 1, channel: null, retryable: false,
    call: 'test-call',
    helper: { version: 5, phase: 'connected', capture: 'on', transmitting: true, muted: false, deafened: false, blocked: [], ptt: 'not_configured' },
  };
  const voice = {
    snapshot: () => view,
    subscribe: () => () => undefined,
    leave: vi.fn<NativeVoice['leave']>(),
  };
  function Client() {
    const [crash, setCrash] = useState(false);
    if (crash) return fail();
    return <button type="button" onClick={() => { setCrash(true); }}>Crash the page</button>;
  }
  render(<PageErrorBoundary browser={false} voice={voice}><Client /></PageErrorBoundary>, quiet);

  fireEvent.click(screen.getByRole('button', { name: 'Crash the page' }));
  expect(screen.getByText('You left your private call.')).toBeDefined();
  expect(screen.queryByText('Your screen share ended.')).toBeNull();
});

it.each(['starting', 'running', 'stopping'] as const)('reports a failed leave when the reply says voice is still %s', async (status) => {
  const view: NativeVoiceView = { status, generation: 1, channel: 'general', retryable: false };
  const voice = {
    snapshot: () => view,
    subscribe: () => () => undefined,
    leave: vi.fn<NativeVoice['leave']>().mockResolvedValue({ ok: true, view }),
  };
  render(<PageErrorBoundary browser={false} voice={voice}><BrokenRender /></PageErrorBoundary>, quiet);

  fireEvent.click(screen.getByRole('button', { name: 'Leave voice' }));
  expect((await screen.findByRole('alert')).textContent).toBe('Could not leave voice. Try again or quit Conch.');
  expect(screen.getByRole('button', { name: 'Leave voice' })).toBeDefined();
  expect(document.activeElement).toBe(screen.getByRole('heading', { name: 'Something went wrong' }));
  expect(voice.leave).toHaveBeenCalledOnce();
});

it('lets the person leave desktop voice after a crash and retry a failed leave', async () => {
  const idle: NativeVoiceView = { status: 'idle', generation: 1, channel: null, retryable: false };
  let view: NativeVoiceView = { ...idle, status: 'running' };
  let notify: () => void = () => undefined;
  const leave = vi.fn<NativeVoice['leave']>()
    .mockResolvedValueOnce({ ok: false, error: 'lost' })
    .mockImplementationOnce(() => {
      view = idle;
      notify();
      return Promise.resolve({ ok: true, view });
    });
  const voice = {
    snapshot: () => view,
    subscribe(listener: () => void) {
      notify = listener;
      return () => { notify = () => undefined; };
    },
    leave,
  };
  render(<PageErrorBoundary browser={false} voice={voice}><BrokenRender /></PageErrorBoundary>, quiet);

  expect(leave).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole('button', { name: 'Leave voice' }));
  await screen.findByRole('alert');
  fireEvent.click(screen.getByRole('button', { name: 'Leave voice' }));
  await waitFor(() => {
    expect(screen.queryByRole('button', { name: 'Leave voice' })).toBeNull();
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Reload page' }));
  });
  expect(leave).toHaveBeenCalledTimes(2);
});
