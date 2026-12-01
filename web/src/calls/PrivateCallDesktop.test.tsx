import { act, cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';
import conflict from '../../../pkg/schema/testdata/private-call-conflict-v1.json';
import accepted from '../../../pkg/schema/testdata/private-call-response-v1-accepted.json';
import active from '../../../pkg/schema/testdata/private-call-state-v1.json';
import ended from '../../../pkg/schema/testdata/private-call-v1-ended.json';
import history from '../../../pkg/schema/testdata/list-private-calls-response-v1.json';
import idle from '../../../pkg/schema/testdata/private-call-snapshot-v1-idle.json';
import outgoing from '../../../pkg/schema/testdata/private-call-response-v1.json';
import ring from '../../../pkg/schema/testdata/private-call-ringing-v1.json';
import stopped from '../../../pkg/schema/testdata/private-call-stop-ringing-v1.json';
import { restore } from '../api';
import type { BridgeReply, BridgeRequest, DesktopVoiceBridge, FeedHandlers } from '../platform/desktop/bridge';
import { signedIn } from '../platform/desktop/credentials';
import { silenceTimeout, firstDelay } from '../state/feed';
import { privateCallAPI } from './api';
import { DMCallControls, PrivateCallBanner, PrivateCallProvider } from './PrivateCallControls';
import { platform } from '../platform';

vi.mock('../platform', () => import('../platform/desktop'));

const scope = { origin: 'https://conch.example.test', account: ring.call.callee_id };
const conversationId = ring.call.conversation_id;
const channelVoice = { isBusy: () => false, leave: () => Promise.resolve() };
const missed = history.calls.filter((call) => call.state === 'missed');

async function desktop(answer: (request: BridgeRequest) => Promise<BridgeReply>) {
  const feeds: FeedHandlers[] = [];
  const unsubscribe = vi.fn();
  const request = vi.fn((request: BridgeRequest) => request.operation === 'whoami'
    ? Promise.resolve(reply({ id: scope.account, kind: 'human', name: 'Ada', role: 'member' }))
    : answer(request));
  const privateCall = vi.fn<NonNullable<DesktopVoiceBridge['privateCall']>>(() => Promise.resolve({ ok: true }));
  signedIn(true);
  vi.stubGlobal('conchDesktop', {
    request, privateCall,
    subscribe: (_feed: unknown, events: FeedHandlers) => {
      feeds.push(events);
      queueMicrotask(events.onOpen);
      return unsubscribe;
    },
  });
  expect((await restore()).ok).toBe(true);
  return { feeds, unsubscribe, request, privateCall };
}

const reply = (body: unknown): BridgeReply => ({ kind: 'reply', status: 200, body });
const renderCalls = (account = scope.account, voice = channelVoice) => render(
  <PrivateCallProvider scope={{ ...scope, account }} options={{ api: privateCallAPI, ...platform.privateCallMedia, alert: () => () => undefined }} channelVoice={voice}>
    <PrivateCallBanner conversationId={conversationId} />
    <DMCallControls conversationId={conversationId} />
  </PrivateCallProvider>,
);
const emit = (events: FeedHandlers | undefined, body: unknown) => {
  if (events === undefined) throw new Error('desktop person feed did not open');
  act(() => { events.onFrame(JSON.stringify(body)); });
};
const click = (name: string) => act(() => {
  fireEvent.click(screen.getByRole('button', { name }));
  return Promise.resolve();
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

it('starts the desktop helper when the accepted frame beats the Answer reply and stops it on Hang up', async () => {
  let finishAnswer: (value: BridgeReply) => void = () => undefined;
  const bridge = await desktop(({ operation }) => {
    if (operation === 'acceptPrivateCall') return new Promise((resolve) => { finishAnswer = resolve; });
    return Promise.resolve(reply(operation === 'hangupPrivateCall' ? { call: { ...ended, role: 'callee' } } : { calls: [] }));
  });
  renderCalls();
  await act(async () => {});
  emit(bridge.feeds[0], idle);
  emit(bridge.feeds[0], ring);
  await click('Answer');
  expect(bridge.request).toHaveBeenCalledWith(expect.objectContaining({ operation: 'acceptPrivateCall' }));
  expect(bridge.privateCall.mock.calls.map(([intent]) => intent.action)).toEqual(['arm-answer']);

  emit(bridge.feeds[0], stopped);
  emit(bridge.feeds[0], { ...active, call: accepted.call });
  await act(async () => {});
  expect(bridge.privateCall).toHaveBeenLastCalledWith(expect.objectContaining({ action: 'start', call: accepted.call.id }));
  await act(() => { finishAnswer(reply(accepted)); return Promise.resolve(); });
  expect(screen.queryByText('Call unavailable')).toBeNull();
  await click('Hang up');
  expect(bridge.request).toHaveBeenCalledWith(expect.objectContaining({ operation: 'hangupPrivateCall' }));
  expect(bridge.privateCall.mock.calls.map(([intent]) => intent.action)).toEqual(['arm-answer', 'start', 'stop']);
  expect(bridge.privateCall.mock.invocationCallOrder[2]).toBeLessThan(bridge.request.mock.invocationCallOrder.at(-1) ?? 0);
});

it('starts outgoing call audio only after the peer accepts and stops on the terminal frame', async () => {
  let finishHistory: (value: BridgeReply) => void = () => undefined;
  const bridge = await desktop(({ operation }) => operation === 'listPrivateCalls'
    ? new Promise((resolve) => { finishHistory = resolve; })
    : Promise.resolve(reply(outgoing)));
  renderCalls(ring.call.caller_id);
  await act(async () => {});
  expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Call' }).disabled).toBe(true);
  emit(bridge.feeds[0], idle);
  await click('Call');
  await act(() => { finishHistory(reply({ calls: missed.map((call) => ({ ...call, role: 'caller' })) })); return Promise.resolve(); });
  expect(screen.queryByRole('button', { name: 'Cancel' })).toBeNull();
  expect(bridge.privateCall.mock.calls.map(([intent]) => intent.action)).toEqual(['arm-invite']);
  emit(bridge.feeds[0], { ...active, call: { ...accepted.call, role: 'caller' } });
  await act(async () => {});
  expect(bridge.privateCall).toHaveBeenLastCalledWith(expect.objectContaining({ action: 'start', call: accepted.call.id }));
  emit(bridge.feeds[0], { ...active, call: ended });
  expect(bridge.privateCall.mock.calls.map(([intent]) => intent.action)).toEqual(['arm-invite', 'start', 'stop']);
});

it.each(['frame', '409'] as const)('releases the outgoing permit before Cancel, even when Accept wins via %s', async (source) => {
  let finishCancel: (value: BridgeReply) => void = () => undefined;
  const bridge = await desktop(({ operation }) => {
    if (operation === 'cancelPrivateCall') return new Promise((resolve) => { finishCancel = resolve; });
    if (operation === 'hangupPrivateCall') return Promise.resolve(reply({ call: ended }));
    return Promise.resolve(reply(operation === 'invitePrivateCall' ? outgoing : { calls: [] }));
  });
  renderCalls(ring.call.caller_id);
  await act(async () => {});
  emit(bridge.feeds[0], idle);
  await click('Call');
  emit(bridge.feeds[0], { ...active, call: outgoing.call });
  await click('Cancel');
  expect(bridge.request).toHaveBeenLastCalledWith(expect.objectContaining({ operation: 'cancelPrivateCall' }));
  const arm = bridge.privateCall.mock.calls[0]?.[0];
  expect(arm).toMatchObject({ action: 'arm-invite' });
  expect(bridge.privateCall.mock.calls[1]?.[0]).toEqual({ action: 'stop', permit: arm?.permit });
  expect(bridge.privateCall.mock.invocationCallOrder[1]).toBeLessThan(bridge.request.mock.invocationCallOrder.at(-1) ?? 0);

  const call = { ...accepted.call, role: 'caller' };
  if (source === '409') {
    await act(() => { finishCancel({ kind: 'reply', status: 409, body: { ...conflict, call } }); return Promise.resolve(); });
    expect(bridge.request).toHaveBeenLastCalledWith(expect.objectContaining({ operation: 'hangupPrivateCall' }));
    expect(screen.queryByRole('button', { name: 'Join call' })).toBeNull();
  }
  emit(bridge.feeds[0], { ...active, call });
  expect(screen.getByRole('button', { name: 'Join call' })).toBeDefined();
  expect(bridge.privateCall.mock.calls.map(([intent]) => intent.action)).toEqual(['arm-invite', 'stop']);
});

it.each(['503', '409', 'timeout'] as const)('releases a failed Answer reservation after confirming a channel switch (%s)', async (failure) => {
  vi.useFakeTimers();
  const bridge = await desktop(({ operation }) => {
    if (operation !== 'acceptPrivateCall') return Promise.resolve(reply({ calls: [] }));
    if (failure === 'timeout') return new Promise(() => undefined);
    return Promise.resolve(failure === '503' ? { kind: 'reply', status: 503, body: {} }
      : { kind: 'reply', status: 409, body: { ...conflict, call: accepted.call } });
  });
  renderCalls(scope.account, { ...channelVoice, isBusy: () => true });
  await act(async () => {});
  emit(bridge.feeds[0], idle);
  emit(bridge.feeds[0], ring);
  await click('Answer');
  await click('Leave and answer');
  if (failure === 'timeout') await act(async () => { await vi.advanceTimersByTimeAsync(10_000); });

  const arm = bridge.privateCall.mock.calls[0]?.[0];
  expect(arm).toMatchObject({ action: 'arm-answer', leaveChannel: true });
  expect(bridge.privateCall.mock.calls[1]?.[0]).toEqual({ action: 'stop', permit: arm?.permit });
  emit(bridge.feeds[0], { ...active, call: accepted.call });
  expect(screen.getByRole('button', { name: 'Join call' })).toBeDefined();
  expect(bridge.privateCall.mock.calls.map(([intent]) => intent.action)).toEqual(['arm-answer', 'stop']);
});

it('recovers a silent desktop person feed through a replacement snapshot', async () => {
  vi.useFakeTimers();
  const bridge = await desktop(() => Promise.resolve(reply({ calls: [] })));
  renderCalls();
  await act(async () => { await vi.advanceTimersByTimeAsync(0); });
  emit(bridge.feeds[0], idle);
  await act(async () => { await vi.advanceTimersByTimeAsync(silenceTimeout); });
  expect(bridge.unsubscribe).toHaveBeenCalledOnce();
  expect(bridge.request.mock.calls.map(([request]) => request.operation)).toEqual(['whoami', 'listPrivateCalls']);
  await act(async () => { await vi.advanceTimersByTimeAsync(firstDelay); });
  expect(bridge.feeds).toHaveLength(2);
  emit(bridge.feeds[1], idle);
  emit(bridge.feeds[1], ring);
  expect(screen.getByRole('button', { name: 'Answer' })).toBeDefined();
});

it('shows a missed desktop call from history after restarting on an idle snapshot', async () => {
  const bridge = await desktop(() => Promise.resolve(reply({ calls: missed })));
  renderCalls();
  await act(async () => {});
  emit(bridge.feeds[0], idle);
  expect(screen.getByRole('list', { name: 'Missed calls' }).textContent).toContain('Missed call');
  expect(screen.queryByText('Call ended')).toBeNull();
  expect(bridge.privateCall).not.toHaveBeenCalled();
});
