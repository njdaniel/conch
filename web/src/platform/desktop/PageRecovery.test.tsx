import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { useState, type ReactNode } from 'react';
import { afterEach, expect, it, vi } from 'vitest';
import { App } from '../../App';
import { PageErrorBoundary } from '../../PageErrorBoundary';
import type { WhoAmIResponseV1 } from '../../schema/principal';
import { VoiceClient, initialVoice, type VoiceState } from '../../voice/connection';
import * as companion from '../../voice/native/useCompanion';
import type { BridgeReply, BridgeRequest, DesktopVoiceBridge, NativeVoiceView, ProfilesView, SignInOutcome } from './bridge';
import { credentials } from './credentials';
import { platform } from './index';
import { DesktopShell } from './Shell';
import { setServerOrigin } from './state';
import { nativeVoice } from './voice';

vi.mock('#platform-selected', () => import('./index'));

const origin = 'https://conch.example';
const member = { id: 2, kind: 'human', name: 'test-member', role: 'member' } satisfies WhoAmIResponseV1;
const id = 'a'.repeat(32);
const profile = { id, label: 'Conch server', host: 'conch.example', origin, account: member.name, active: true, signIn: 'this-run' } as const;
const profiles: ProfilesView = {
  profiles: [profile], active: id, storage: { kind: 'protected' }, keep: false, keepHelp: null,
  recovery: false, notice: null, platform: 'linux',
  compat: { state: 'supported', server: 'v1.0.0', desktop: 'v1.0.0', override: false, invalid: null },
};

function installBridge(status: NativeVoiceView['status'], readProfiles = () => Promise.resolve(profiles)) {
  let online = true;
  let view: NativeVoiceView = {
    status, generation: nativeVoice.snapshot().generation + 1, channel: 'general', retryable: false,
    helper: { version: 5, phase: 'connected', capture: 'on', transmitting: true, muted: false, deafened: false, blocked: [], ptt: 'not_configured' },
  };
  const voiceState = () => Promise.resolve(view);
  const voiceLeave = vi.fn(() => {
    view = { status: 'idle', generation: view.generation + 1, channel: null, retryable: false };
    return voiceState();
  });
  vi.stubGlobal('conchDesktop', {
    profiles: readProfiles,
    restore: (): Promise<SignInOutcome> => Promise.resolve(online
      ? { ok: true, who: member, answer: {} }
      : { ok: false, kind: 'network' }),
    request: ({ operation }: BridgeRequest): Promise<BridgeReply> => {
      if (!online) return Promise.resolve({ kind: 'none' });
      if (operation === 'whoami') return Promise.resolve({ kind: 'reply', status: 200, body: member });
      if (operation === 'listChannels') return Promise.resolve({ kind: 'reply', status: 200, body: { channels: [] } });
      return Promise.resolve({ kind: 'reply', status: 404 });
    },
    subscribe: () => () => undefined,
    notificationSupported: () => false,
    onVoiceState: () => () => undefined,
    voiceState,
    voiceJoin: voiceState,
    voiceLeave,
    voiceRetry: voiceState,
    voiceSetMute: () => Promise.resolve({ ok: true }),
    voiceSetDeafen: () => Promise.resolve({ ok: true }),
    voiceSetDevices: () => Promise.resolve({ ok: true }),
    voiceSetTalkMode: () => Promise.resolve({ ok: true }),
  } satisfies Partial<DesktopVoiceBridge> & Record<string, unknown>);
  return { voiceLeave, goOffline: () => { online = false; } };
}

function Client() {
  return <App origin={platform.services.origin()} />;
}

function renderDesktop(probe?: ReactNode) {
  return render(
    <PageErrorBoundary voice={nativeVoice} browser={false}>
      <DesktopShell><Client /></DesktopShell>
      {probe}
    </PageErrorBoundary>,
    { onCaughtError: () => undefined },
  );
}

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  setServerOrigin('');
  const held = credentials.read();
  if (held !== null) credentials.drop(held);
});

function failSettingsFocus() {
  // The wrapper applies focus to the same element.
  // eslint-disable-next-line @typescript-eslint/unbound-method
  const focus = HTMLElement.prototype.focus;
  vi.spyOn(HTMLElement.prototype, 'focus').mockImplementation(function (this: HTMLElement, options) {
    if (this.id === 'settings-heading') throw new Error('settings fault');
    focus.call(this, options);
  });
}

function CrashButton() {
  const [crash, setCrash] = useState(false);
  if (crash) throw new Error('test render fault');
  return <button type="button" onClick={() => { setCrash(true); }}>Crash the page</button>;
}

it.each(['client', 'server list'] as const)('keeps the restart hint until the desktop %s works for ten seconds', async (page) => {
  vi.useFakeTimers();
  installBridge('idle', () => Promise.resolve(page === 'client' ? profiles : { ...profiles, active: null }));
  if (page === 'client') failSettingsFocus();
  const hint = 'If this keeps happening, quit and reopen Conch.';
  const readyScreen = () => page === 'client'
    ? screen.getByRole('button', { name: /^Settings/ })
    : screen.getByRole('heading', { name: 'Server address' });
  const advance = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
  const crash = () => fireEvent.click(screen.getByRole('button', { name: page === 'client' ? /^Settings/ : 'Crash the page' }));
  const reload = () => act(() => {
    fireEvent.click(screen.getByRole('button', { name: 'Reload page' }));
    return Promise.resolve();
  });

  await act(() => {
    renderDesktop(page === 'server list' ? <CrashButton /> : undefined);
    return Promise.resolve();
  });
  expect(readyScreen()).toBeDefined();
  await advance(30);
  crash();
  expect(screen.queryByText(hint)).toBeNull();

  await reload();
  expect(readyScreen()).toBeDefined();
  await advance(30);
  crash();
  expect(screen.getByText(hint)).toBeDefined();
  await advance(10_000);
  expect(screen.getByText(hint)).toBeDefined();

  await reload();
  expect(readyScreen()).toBeDefined();
  await advance(10_000);
  crash();
  expect(screen.queryByText(hint)).toBeNull();
});

it('reports that the desktop client’s screen share ended after a crash', async () => {
  installBridge('running');
  const state: VoiceState = {
    ...initialVoice, phase: 'connected', companion: true, channel: 'general', share: { kind: 'sharing', audio: false },
  };
  const client = new VoiceClient({
    clock: { setTimeout, clearTimeout: (handle) => { clearTimeout(handle as ReturnType<typeof setTimeout>); } },
    random: Math.random,
    createSession: vi.fn(),
    report: vi.fn(),
    newRoom: vi.fn(),
    claimShare: vi.fn(),
    stopShare: vi.fn(),
  });
  vi.spyOn(client, 'snapshot').mockReturnValue(state);
  vi.spyOn(companion, 'useCompanion').mockReturnValue({ client, state });

  renderDesktop();
  failSettingsFocus();
  fireEvent.click(await screen.findByRole('button', { name: /^Settings/ }));
  const recovery = await screen.findByRole('main', { name: 'Something went wrong' });
  expect(within(recovery).getByText('Your screen share ended.')).toBeDefined();
  expect(within(recovery).queryByText('You left your private call.')).toBeNull();
});

it('keeps Leave voice available when the real client remounts and cannot reach the server', async () => {
  const { voiceLeave, goOffline } = installBridge('running');
  renderDesktop();
  const settings = await screen.findByRole('button', { name: /^Settings/ });
  expect(screen.queryByText('You’re still in voice.')).toBeNull();
  failSettingsFocus();
  fireEvent.click(settings);
  const recovery = await screen.findByRole('main', { name: 'Something went wrong' });
  expect(within(recovery).getByRole('button', { name: 'Leave voice' })).toBeDefined();

  goOffline();
  fireEvent.click(within(recovery).getByRole('button', { name: 'Reload page' }));
  expect(await screen.findByText('Cannot reach the server')).toBeDefined();
  expect(screen.getByLabelText('Credential')).toBeDefined();
  expect(nativeVoice.snapshot().status).toBe('running');
  expect(voiceLeave).not.toHaveBeenCalled();

  expect(screen.getByText('You’re still in voice.')).toBeDefined();
  fireEvent.click(screen.getByRole('button', { name: 'Leave voice' }));
  await waitFor(() => {
    expect(screen.queryByRole('button', { name: 'Leave voice' })).toBeNull();
  });
  expect(voiceLeave).toHaveBeenCalledOnce();
});

it('shows Leave voice on an offline sign-in page without a crash', async () => {
  const { goOffline, voiceLeave } = installBridge('running');
  goOffline();
  renderDesktop();

  expect(await screen.findByLabelText('Name', { exact: true })).toBeDefined();
  expect(screen.getByText('You’re still in voice.')).toBeDefined();
  fireEvent.click(screen.getByRole('button', { name: 'Leave voice' }));
  await waitFor(() => {
    expect(screen.queryByRole('button', { name: 'Leave voice' })).toBeNull();
  });
  expect(voiceLeave).toHaveBeenCalledOnce();
});

it.each([
  ['blocked', 'running', { ...profiles, compat: { ...profiles.compat, state: 'unreachable' } }, /Check again/i, 'You’re still in voice.'],
  ['missing', 'starting', null, /connection to its main process is missing/, 'Voice is starting.'],
  ['recovery', 'stopping', { ...profiles, recovery: true }, /The list of servers could not be read/, 'Leaving voice…'],
  ['server list', 'running', { ...profiles, active: null }, /The address of the Conch server you use/, 'You’re still in voice.'],
] as const)('shows Leave voice on the %s screen with the helper %s', async (_screen, status, view, words, voiceLine) => {
  const { voiceLeave } = installBridge(status, () => view === null ? Promise.reject(new Error('profiles fault')) : Promise.resolve(view));
  renderDesktop();
  expect(await screen.findByText(words)).toBeDefined();
  expect(await screen.findByText(voiceLine, { selector: 'p[role="status"]' })).toBeDefined();
  fireEvent.click(screen.getByRole('button', { name: 'Leave voice' }));
  await waitFor(() => {
    expect(screen.queryByRole('button', { name: 'Leave voice' })).toBeNull();
  });
  expect(voiceLeave).toHaveBeenCalledOnce();
});
