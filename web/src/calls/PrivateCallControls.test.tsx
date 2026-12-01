import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { useLayoutEffect } from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import activeJSON from '../../../pkg/schema/testdata/private-call-state-v1.json';
import acceptedJSON from '../../../pkg/schema/testdata/private-call-response-v1-accepted.json';
import cancelledJSON from '../../../pkg/schema/testdata/private-call-v1-cancelled.json';
import conflictJSON from '../../../pkg/schema/testdata/private-call-conflict-v1.json';
import declinedJSON from '../../../pkg/schema/testdata/private-call-v1-declined.json';
import endedJSON from '../../../pkg/schema/testdata/private-call-v1-ended.json';
import failedJSON from '../../../pkg/schema/testdata/private-call-v1-failed-join-timeout.json';
import glareJSON from '../../../pkg/schema/testdata/private-call-response-v1-glare.json';
import historyJSON from '../../../pkg/schema/testdata/list-private-calls-response-v1.json';
import idleJSON from '../../../pkg/schema/testdata/private-call-snapshot-v1-idle.json';
import missedJSON from '../../../pkg/schema/testdata/private-call-v1-missed.json';
import outgoingJSON from '../../../pkg/schema/testdata/private-call-response-v1.json';
import ringingJSON from '../../../pkg/schema/testdata/private-call-ringing-v1.json';
import sessionJSON from '../../../pkg/schema/testdata/private-call-session-v1.json';
import snapshotJSON from '../../../pkg/schema/testdata/private-call-snapshot-v1.json';
import stoppedJSON from '../../../pkg/schema/testdata/private-call-stop-ringing-v1.json';
import unavailableJSON from '../../../pkg/schema/testdata/private-call-response-v1-unavailable.json';
import { Lobby } from '../Lobby';
import { DmProvider } from '../dm/DmContext';
import { conversation, fake, snapshot as dmSnapshot } from '../dm/testkit';
import {
  listPrivateCallsResponseV1, privateCallConflictV1, privateCallResponseV1, privateCallRingingV1,
  privateCallSessionV1, privateCallSnapshotV1, privateCallStateV1, privateCallStopRingingV1, privateCallV1,
  type PrivateCallState, type PrivateCallV1,
} from '../schema/generated';
import type { Validator } from '../schema/validate';
import { initialChannels } from '../state/channels';
import { VoiceClient } from '../voice/connection';
import * as channelVoice from '../voice/useVoice';
import { channelVoiceBusy, leaveVoice, useVoice } from '../voice/useVoice';
import { type CallEvent, type CallReply, type CallScope, type PrivateCallAPI, type PrivateCallMedia } from './api';
import type { PrivateCalls } from './controller';
import { DMCallControls, PrivateCallBanner, PrivateCallProvider, usePrivateCalls } from './PrivateCallControls';

function fixture<T>(value: unknown, validate: Validator<T>): T {
  const problems = validate(value);
  if (problems.length > 0) throw new Error(problems.join('\n'));
  return value as T;
}

const active = fixture(activeJSON, privateCallStateV1);
const accepted = fixture(acceptedJSON, privateCallResponseV1);
const cancelled = fixture(cancelledJSON, privateCallV1);
const conflict = fixture(conflictJSON, privateCallConflictV1);
const declined = fixture(declinedJSON, privateCallV1);
const ended = fixture(endedJSON, privateCallV1);
const failed = fixture(failedJSON, privateCallV1);
const glare = fixture(glareJSON, privateCallResponseV1);
const history = fixture(historyJSON, listPrivateCallsResponseV1);
const idle = fixture(idleJSON, privateCallSnapshotV1);
const missed = fixture(missedJSON, privateCallV1);
const outgoing = fixture(outgoingJSON, privateCallResponseV1);
const ringing = fixture(ringingJSON, privateCallRingingV1);
const session = fixture(sessionJSON, privateCallSessionV1);
const snapshot = fixture(snapshotJSON, privateCallSnapshotV1);
const stopped = fixture(stoppedJSON, privateCallStopRingingV1);
const unavailable = fixture(unavailableJSON, privateCallResponseV1);

const callee = { origin: 'https://conch.example.test', account: 5 };
const caller = { ...callee, account: 3 };
const conversationId = 12;
const ok = (value: Extract<CallReply, { kind: 'ok' }>['value']): CallReply => ({ kind: 'ok', value });
const stateChanged = (call: PrivateCallV1): CallReply => ({ kind: 'conflict', value: { ...conflict, call } });
const noVoice = { isBusy: () => false, leave: () => Promise.resolve() };
const validGrant = () => ({ ...session, identity: 'p5', expires_at: new Date(Date.now() + 15_000).toISOString() });

function fakeAPI() {
  const subscribers: ((event: CallEvent) => void)[] = [];
  let deliverySequence: (() => number) | undefined;
  const api = {
    subscribe: vi.fn<PrivateCallAPI['subscribe']>((_scope, receive, _signal, sampling) => {
      subscribers.push(receive);
      deliverySequence = sampling;
    }),
    current: vi.fn<PrivateCallAPI['current']>().mockResolvedValue(idle),
    invite: vi.fn<PrivateCallAPI['invite']>().mockResolvedValue(ok(outgoing)),
    action: vi.fn<PrivateCallAPI['action']>().mockResolvedValue(ok(accepted)),
    history: vi.fn<PrivateCallAPI['history']>().mockResolvedValue({ calls: [] }),
    session: vi.fn<NonNullable<PrivateCallAPI['session']>>().mockImplementation(() => Promise.resolve(validGrant())),
  };
  const emit = (event: CallEvent) => {
    act(() => { for (const receive of subscribers) receive(event); });
  };
  return { api, emit, subscribers, sequence: () => deliverySequence?.() };
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((done) => { resolve = done; });
  return { promise, resolve };
}

function seededRandom(seed: number) {
  let state = seed;
  return (limit: number) => {
    state = (state + 0x6d2b79f5) | 0;
    let value = Math.imul(state ^ (state >>> 15), state | 1);
    value ^= value + Math.imul(value ^ (value >>> 7), value | 61);
    return ((value ^ (value >>> 14)) >>> 0) % limit;
  };
}

function ObserveCalls({ observe }: { observe: (calls: PrivateCalls) => void }) {
  const calls = usePrivateCalls();
  useLayoutEffect(() => { if (calls !== undefined) observe(calls); }, [calls, observe]);
  return null;
}

function controls(api: PrivateCallAPI, scope: CallScope = callee, media?: PrivateCallMedia, channelVoice = noVoice) {
  return (
    <PrivateCallProvider scope={scope} options={{ api, media }} channelVoice={channelVoice}>
      <PrivateCallBanner conversationId={conversationId} />
      <p>DM text</p>
      <DMCallControls conversationId={conversationId} />
    </PrivateCallProvider>
  );
}

const ignoreUnauthorized = () => undefined;

function ChannelVoiceButtons() {
  const voice = useVoice({ signedIn: true, channel: 'general', voiceAllowed: true, reachable: false, onUnauthorized: ignoreUnauthorized });
  return <>
    <button type="button" onClick={() => { voice.join(); }}>Join voice</button>
    <button type="button" onClick={() => { voice.watchOnly(); }}>Watch only</button>
  </>;
}

const button = (name: string) => screen.getByRole<HTMLButtonElement>('button', { name });
const click = (name: string) => { fireEvent.click(button(name)); };

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe('private call controls', () => {
  it('mounts Call for the DM route and an incoming prompt across Lobby navigation', async () => {
    const { api, emit } = fakeAPI();
    const dm = fake({ snapshot: () => Promise.resolve({ ok: true, value: { ...dmSnapshot(), conversations: [conversation()] } }) });
    vi.stubGlobal('fetch', vi.fn(() => Promise.reject(new Error('No server'))));
    render(<DmProvider scope={callee.origin} me={callee.account} api={dm.api}>
      <Lobby origin={callee.origin} me={callee.account} name="Ada" channels={initialChannels}
      unread={new Map()} connection="connected" conversation={<p>Channel text</p>}
      panel={null} voice={null} invites={null} signOutProblem={null} onOpen={() => undefined}
      onRetry={() => undefined} onSignOut={() => undefined} onSignOutEverywhere={() => undefined}
      privateCalls={{ api }} />
    </DmProvider>);
    expect(screen.queryByRole('button', { name: 'Call' })).toBeNull();
    emit({ scope: callee, frame: ringing });
    expect(button('Answer')).toBeDefined();
    fireEvent.click(await screen.findByRole('button', { name: /^Grace/ }));
    expect(screen.getAllByRole('button', { name: 'Answer' })).toHaveLength(1);
    expect(api.subscribe).toHaveBeenCalledTimes(1);
    emit({ scope: callee, frame: stopped });
    expect(button('Call')).toBeDefined();
    await act(async () => {});
  });

  it('offers, cancels, and shows the same unavailable outcome for a refused invite', async () => {
    const { api } = fakeAPI();
    api.action.mockResolvedValue(ok({ call: { ...outgoing.call, revision: 2, state: 'cancelled', selected_here: false } }));
    render(controls(api, caller));
    click('Call');
    expect(await screen.findByText('Calling…')).toBeDefined();
    click('Cancel');
    expect(await screen.findByText('Call cancelled')).toBeDefined();
    expect(api.action).toHaveBeenCalledWith(caller, outgoing.call.id, 'cancel', expect.objectContaining({ revision: 1 }), expect.any(AbortSignal));
    api.invite.mockResolvedValue(ok({ call: { ...unavailable.call, id: 'another-attempt', created_at: '2026-11-19T10:01:00.000Z' } }));
    click('Call');
    expect(await screen.findByText('Call unavailable')).toBeDefined();
    expect(api.session).not.toHaveBeenCalled();
  });

  describe.each(['attempt', 'refusal'] as const)('unavailable invite %s', (kind) => {
    it.each([['A', 'B'], ['B', 'A']] as const)('keeps both DM outcomes when %s replies before %s', async (first, second) => {
      const { api } = fakeAPI();
      const invites = { A: deferred<CallReply>(), B: deferred<CallReply>() };
      const conversations = { A: conversationId, B: conversationId + 1 };
      const attempts = {
        A: unavailable.call,
        B: { ...unavailable.call, id: 'second-attempt', conversation_id: conversations.B, callee_id: 6,
          created_at: '2026-11-19T10:01:00.000Z', ended_at: '2026-11-19T10:01:00.000Z' },
      };
      api.invite.mockReturnValueOnce(invites.A.promise).mockReturnValueOnce(invites.B.promise);
      const page = (dm: 'A' | 'B') => (
        <PrivateCallProvider scope={caller} options={{ api }} channelVoice={noVoice}>
          <PrivateCallBanner conversationId={conversations[dm]} />
          <DMCallControls conversationId={conversations[dm]} />
        </PrivateCallProvider>
      );
      const { rerender } = render(page('A'));
      click('Call');
      rerender(page('B'));
      expect(button('Call').disabled).toBe(false);
      click('Call');
      expect(api.invite.mock.calls.map(([, conversation]) => conversation)).toEqual([conversations.A, conversations.B]);

      for (const dm of [first, second]) {
        await act(async () => {
          invites[dm].resolve(kind === 'attempt' ? ok({ call: attempts[dm] }) : { kind: 'unavailable' });
          await invites[dm].promise;
        });
      }

      for (const dm of ['A', 'B'] as const) {
        rerender(page(dm));
        const controls = within(screen.getByRole('region', { name: 'Private call controls' }));
        expect(controls.getByRole('status').textContent).toBe('Call unavailable');
        expect(controls.getByRole<HTMLButtonElement>('button', { name: 'Call' }).disabled).toBe(false);
      }
    });
  });

  it('clears a refused invite on a same-DM server event with the device clock 30 seconds ahead', async () => {
    vi.spyOn(Date, 'now').mockReturnValue(Date.parse(ringing.call.created_at) + 30_000);
    const { api, emit } = fakeAPI();
    // The transport reports an invite refused by voice policy as unavailable.
    api.invite.mockResolvedValue({ kind: 'unavailable' });
    const otherDM = conversationId + 1;
    const page = (dm: number) => (
      <PrivateCallProvider scope={callee} options={{ api }} channelVoice={noVoice}>
        <PrivateCallBanner conversationId={dm} />
        <DMCallControls conversationId={dm} />
      </PrivateCallProvider>
    );
    const status = () => within(screen.getByRole('region', { name: 'Private call controls' })).getByRole('status').textContent;
    const { rerender } = render(page(conversationId));
    click('Call');
    await screen.findByText('Call unavailable');
    rerender(page(otherDM));
    click('Call');
    await screen.findByText('Call unavailable');

    emit({ scope: callee, frame: ringing });
    expect(button('Answer')).toBeDefined();
    expect(status()).toBe('Call unavailable');
    // Disconnect reveals the DM status while recovery is waiting for a snapshot.
    emit({ scope: callee, disconnected: true });
    rerender(page(conversationId));
    expect(status()).toBe('');
    emit({ scope: callee, frame: { ...active, call: cancelled } });
    expect(status()).toBe('Call cancelled');
    rerender(page(otherDM));
    expect(status()).toBe('Call unavailable');
  });

  it.each([
    { source: 'a ringing frame', frame: ringing },
    { source: 'a snapshot', frame: snapshot },
  ])('drops a late call_in_progress invite refusal after $source shows an incoming ring', async ({ frame }) => {
    const { api, emit } = fakeAPI();
    const invite = deferred<CallReply>();
    // The transport maps call_in_progress to the unavailable reply kind.
    api.invite.mockReturnValueOnce(invite.promise);
    render(controls(api));
    click('Call');
    emit({ scope: callee, frame });
    expect(button('Answer')).toBeDefined();
    await act(async () => { invite.resolve({ kind: 'unavailable' }); await invite.promise; });
    expect(button('Answer')).toBeDefined();

    emit({ scope: callee, disconnected: true });
    expect(screen.queryByText('Call unavailable')).toBeNull();
  });

  it.each(['before', 'after'] as const)('prefers a newer revision that arrives %s a call-bound refusal', async (order) => {
    const { api, emit } = fakeAPI();
    const reply = deferred<CallReply>();
    api.action.mockReturnValue(reply.promise);
    render(controls(api));
    emit({ scope: callee, frame: ringing });
    click('Decline');
    const cancellation = { scope: callee, frame: { ...active, call: cancelled } };
    if (order === 'before') emit(cancellation);
    await act(async () => { reply.resolve({ kind: 'unavailable' }); await reply.promise; });
    if (order === 'after') {
      emit({ scope: callee, disconnected: true });
      expect(screen.getByText('Call unavailable')).toBeDefined();
      emit({ scope: callee, frame: stopped });
      expect(screen.queryByText('Call unavailable')).toBeNull();
      emit(cancellation);
    }
    expect(screen.getByText('Call cancelled')).toBeDefined();
    expect(screen.queryByText('Call unavailable')).toBeNull();
  });

  it.each([
    { kind: 'unavailable', local: 'Call unavailable' },
    { kind: 'failed', local: 'Could not complete the call action. Try again.' },
  ] as const)('clears a local $kind outcome when a history read applies a terminal call', async ({ kind, local }) => {
    const { api } = fakeAPI();
    const page = deferred<typeof history>();
    api.history.mockReturnValueOnce(page.promise);
    api.invite.mockResolvedValueOnce({ kind });
    render(controls(api, caller));
    click('Call');
    await screen.findByText(local);

    await act(async () => {
      page.resolve({ calls: [{ ...cancelled, role: 'caller' }] });
      await page.promise;
    });
    expect(screen.getByText('Call cancelled')).toBeDefined();
    expect(screen.queryByText(local)).toBeNull();
  });

  it('retries a committed invite with no reply within the same gesture without ringing again', async () => {
    const { api } = fakeAPI();
    const inviteSent = vi.fn();
    const sent = new Set<string>();
    api.invite.mockImplementation((_scope, _conversation, { action_id }) => {
      if (sent.has(action_id)) {
        return Promise.resolve(ok({ call: { ...missed, role: 'caller' }, replayed: true }));
      }
      sent.add(action_id);
      inviteSent();
      return Promise.resolve({ kind: 'no-reply' });
    });
    render(controls(api, caller));
    click('Call');
    expect(await screen.findByText('Call went unanswered')).toBeDefined();
    expect(inviteSent).toHaveBeenCalledTimes(1);
    expect(api.invite).toHaveBeenCalledTimes(2);
    expect(api.invite.mock.calls[1]?.[2].action_id).toBe(api.invite.mock.calls[0]?.[2].action_id);
    await act(() => { click('Call'); return Promise.resolve(); });
    expect(screen.getByText('Call went unanswered')).toBeDefined();
    expect(inviteSent).toHaveBeenCalledTimes(2);
    expect(api.invite.mock.calls[2]?.[2].action_id).not.toBe(api.invite.mock.calls[0]?.[2].action_id);
  });

  it.each(['failed reply', 'timeout'] as const)('sends a fresh invite on the next Call click after a %s', async (outcome) => {
    vi.useFakeTimers();
    const { api } = fakeAPI();
    const stalled = deferred<CallReply>();
    api.invite.mockReturnValueOnce(outcome === 'timeout' ? stalled.promise : Promise.resolve({ kind: 'failed' }));
    render(controls(api, caller));
    click('Call');
    await act(async () => { await vi.advanceTimersByTimeAsync(outcome === 'timeout' ? 10_000 : 0); });
    expect(screen.getByRole('alert').textContent).toBe('Could not complete the call action. Try again.');
    expect(api.invite).toHaveBeenCalledTimes(1);
    expect(button('Call').disabled).toBe(false);
    if (outcome === 'failed reply') vi.advanceTimersByTime(60 * 60 * 1000);
    await act(() => { click('Call'); return Promise.resolve(); });
    expect(screen.getByText('Calling…')).toBeDefined();
    expect(api.invite.mock.calls[0]?.[2].action_id).not.toBe(api.invite.mock.calls[1]?.[2].action_id);
    await act(async () => { stalled.resolve({ kind: 'access-lost' }); await stalled.promise; });
    expect(screen.getByText('Calling…')).toBeDefined();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('shows glare as incoming and supports decline without requesting audio', async () => {
    const { api } = fakeAPI();
    api.invite.mockResolvedValue(ok(glare));
    api.action.mockResolvedValue(ok({ call: { ...glare.call, revision: 2, state: 'declined' } }));
    render(controls(api, caller));
    click('Call');
    const prompt = await screen.findByRole('region', { name: 'Private call' });
    expect(prompt.textContent).toContain('Incoming private call');
    click('Decline');
    expect(await screen.findByText('Call declined')).toBeDefined();
    expect(api.action).toHaveBeenCalledWith(caller, glare.call.id, 'decline', expect.objectContaining({ revision: 1 }), expect.any(AbortSignal));
    expect(api.session).not.toHaveBeenCalled();
  });

  it('dismisses both windows on stop, ignores late ringing, and joins only after an explicit click', async () => {
    const { api, emit } = fakeAPI();
    const connect = vi.fn<PrivateCallMedia['connect']>().mockResolvedValue(undefined);
    const first = render(controls(api, callee, { connect }));
    const second = render(controls(api, callee, { connect }));
    expect(connect).not.toHaveBeenCalled();

    emit({ scope: callee, frame: ringing });
    emit({ scope: callee, frame: ringing });
    expect(screen.getAllByRole('button', { name: 'Answer' })).toHaveLength(2);
    const win = deferred<CallReply>();
    const lose = deferred<CallReply>();
    api.action.mockReturnValueOnce(win.promise).mockReturnValueOnce(lose.promise);
    fireEvent.click(within(first.container).getByRole('button', { name: 'Answer' }));
    fireEvent.click(within(second.container).getByRole('button', { name: 'Answer' }));
    emit({ scope: callee, frame: stopped });
    emit({ scope: callee, frame: ringing });
    expect(screen.queryByRole('button', { name: 'Answer' })).toBeNull();

    // Both tabs can see selected_here when they share a credential.
    emit({ scope: callee, frame: { ...active, call: accepted.call } });
    await act(async () => {
      win.resolve(ok(accepted));
      lose.resolve(stateChanged(accepted.call));
      await Promise.all([win.promise, lose.promise]);
    });
    expect(within(second.container).getByRole('button', { name: 'Join call' })).toBeDefined();
    expect(api.action).toHaveBeenCalledTimes(2);
    expect(api.session).not.toHaveBeenCalled();
    expect(connect).not.toHaveBeenCalled();

    fireEvent.click(within(first.container).getByRole('button', { name: 'Join call' }));
    await waitFor(() => { expect(connect).toHaveBeenCalledTimes(1); });
    expect(connect).toHaveBeenCalledWith(callee, expect.objectContaining({ call_id: accepted.call.id, revision: 2 }), expect.any(AbortSignal));
    emit({ scope: callee, frame: active });
    const signal = connect.mock.calls[0]?.[2];
    expect(signal?.aborted).toBe(false);
    const ended = history.calls[0];
    if (ended === undefined) throw new Error('missing ended fixture');
    api.action.mockResolvedValue(ok({ call: ended }));
    fireEvent.click(within(first.container).getByRole('button', { name: 'Hang up' }));
    await waitFor(() => { expect(signal?.aborted).toBe(true); });
    expect(api.action).toHaveBeenLastCalledWith(callee, accepted.call.id, 'hangup', expect.objectContaining({ revision: 3 }), expect.any(AbortSignal));
    expect(screen.getAllByText('Call ended')).toHaveLength(1);
  });

  it('prompts before leaving channel voice and supports Escape back to the Answer button', async () => {
    const { api, emit } = fakeAPI();
    const left = deferred<undefined>();
    const leave = vi.fn(() => left.promise);
    render(controls(api, callee, undefined, { isBusy: () => true, leave }));
    emit({ scope: callee, frame: ringing });
    click('Answer');
    const question = screen.getByRole('dialog', { name: 'Leave channel voice to answer this call?' });
    expect(document.activeElement).toBe(within(question).getByRole('button', { name: 'Keep channel voice' }));
    fireEvent.keyDown(document.activeElement ?? document.body, { key: 'Escape' });
    expect(document.activeElement).toBe(button('Answer'));
    expect(leave).not.toHaveBeenCalled();
    expect(api.action).not.toHaveBeenCalled();
    click('Answer');
    click('Leave and answer');
    expect(leave).toHaveBeenCalledTimes(1);
    expect(api.action).not.toHaveBeenCalled();
    await act(async () => { left.resolve(undefined); await left.promise; });
    expect(await screen.findByText('Call audio is unavailable.')).toBeDefined();
    expect(api.session).not.toHaveBeenCalled();
  });

  it.each<{ replay: string; events: CallEvent[] }>([
    { replay: 'socket snapshot', events: [{ scope: callee, frame: snapshot }] },
    { replay: 'recovery read followed by a socket snapshot', events: [
      { scope: callee, disconnected: true }, { scope: callee, frame: snapshot }, { scope: callee, frame: snapshot },
    ] },
  ])('sends Answer after Leave and answer survives an equal-revision $replay', async ({ events }) => {
    const { api, emit } = fakeAPI();
    const left = deferred<undefined>();
    const leave = vi.fn(() => left.promise);
    render(controls(api, callee, undefined, { isBusy: () => true, leave }));
    emit({ scope: callee, frame: ringing });
    click('Answer');
    click('Leave and answer');
    expect(leave).toHaveBeenCalledOnce();
    expect(api.action).not.toHaveBeenCalled();

    for (const event of events) emit(event);
    expect(button('Answer').disabled).toBe(true);
    expect(api.action).not.toHaveBeenCalled();
    await act(async () => { left.resolve(undefined); await left.promise; });
    expect(api.action).toHaveBeenCalledExactlyOnceWith(
      callee, ringing.call.id, 'accept', expect.objectContaining({ revision: ringing.call.revision }), expect.any(AbortSignal),
    );
    expect(await screen.findByText('Call accepted')).toBeDefined();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('makes the lobby inert during the leave confirmation and restores focus on Escape or stop ringing', async () => {
    const { api, emit } = fakeAPI();
    vi.spyOn(channelVoice, 'channelVoiceBusy').mockReturnValue(true);
    vi.stubGlobal('fetch', vi.fn(() => Promise.reject(new Error('No server'))));
    const { container } = render(<Lobby origin={callee.origin} me={callee.account} name="Ada" channels={initialChannels}
      unread={new Map()} connection="connected" conversation={<p>Channel text</p>}
      panel={null} voice={null} invites={null} signOutProblem={null} onOpen={() => undefined}
      onRetry={() => undefined} onSignOut={() => undefined} onSignOutEverywhere={() => undefined}
      privateCalls={{ api }} />);
    emit({ scope: callee, frame: ringing });
    const answer = button('Answer');
    answer.focus();
    click('Answer');
    expect(container.querySelector('.lobby[inert]')).not.toBeNull();
    const keep = button('Keep channel voice');
    expect(document.activeElement).toBe(keep);
    fireEvent.keyDown(keep, { key: 'Tab', shiftKey: true });
    const leave = button('Leave and answer');
    expect(document.activeElement).toBe(leave);
    fireEvent.keyDown(leave, { key: 'Tab' });
    expect(document.activeElement).toBe(keep);
    fireEvent.keyDown(keep, { key: 'Escape' });
    expect(container.querySelector('.lobby[inert]')).toBeNull();
    expect(document.activeElement).toBe(button('Answer'));
    click('Answer');
    emit({ scope: callee, frame: stopped });
    expect(container.querySelector('.lobby[inert]')).toBeNull();
    expect(screen.queryByRole('dialog', { name: /Leave channel voice/ })).toBeNull();
    expect(document.activeElement).toBe(button('Settings'));
    expect(api.action).not.toHaveBeenCalled();
    await act(async () => {});
  });

  it('blocks channel voice and watch-only joins while private audio connects and after it joins', async () => {
    const { api, emit } = fakeAPI();
    vi.stubGlobal('fetch', vi.fn(() => Promise.reject(new Error('No server'))));
    vi.stubGlobal('AudioContext', undefined);
    const connected = deferred<undefined>();
    const connect = vi.fn<PrivateCallMedia['connect']>(() => connected.promise);
    const channelJoin = vi.spyOn(VoiceClient.prototype, 'join').mockImplementation(() => undefined);
    render(
      <PrivateCallProvider scope={callee} options={{ api, media: { connect } }} channelVoice={{ isBusy: channelVoiceBusy, leave: leaveVoice }}>
        <PrivateCallBanner />
        <ChannelVoiceButtons />
      </PrivateCallProvider>,
    );
    emit({ scope: callee, frame: ringing });
    click('Answer');
    fireEvent.click(await screen.findByRole('button', { name: 'Join call' }));
    await waitFor(() => { expect(connect).toHaveBeenCalledOnce(); });
    click('Join voice');
    click('Watch only');
    expect(channelJoin).not.toHaveBeenCalled();
    await act(async () => { connected.resolve(undefined); await connected.promise; });
    expect(screen.queryByRole('button', { name: 'Joining…' })).toBeNull();
    click('Join voice');
    click('Watch only');
    expect(channelJoin).not.toHaveBeenCalled();
    emit({ scope: callee, accessLost: true });
    expect(connect.mock.calls[0]?.[2].aborted).toBe(true);
    click('Join voice');
    expect(channelJoin).toHaveBeenCalledExactlyOnceWith('general', expect.any(Object));
  });

  it('reconciles missed history after an idle snapshot and shows failed calls to the caller', async () => {
    const { api, emit } = fakeAPI();
    const { rerender } = render(controls(api));
    emit({ scope: callee, frame: snapshot });
    expect(button('Answer')).toBeDefined();
    api.history.mockResolvedValue(history);
    emit({ scope: callee, frame: { ...idle, taken_at: '2026-11-19T10:08:00.000Z' } });
    emit({ scope: callee, frame: ringing });
    expect(await screen.findByRole('list', { name: 'Missed calls' })).toBeDefined();
    expect(screen.queryByRole('button', { name: 'Answer' })).toBeNull();
    expect(api.session).not.toHaveBeenCalled();

    rerender(controls(api, caller));
    expect(screen.queryByRole('list', { name: 'Missed calls' })).toBeNull();
    emit({ scope: caller, frame: { ...active, call: failed } });
    expect(await screen.findByText('Call failed')).toBeDefined();
  });

  it('refreshes an open DM on reconnect for a missed call this tab never saw', async () => {
    const { api, emit } = fakeAPI();
    render(controls(api));
    await act(async () => {});
    expect(api.history).toHaveBeenCalledOnce();
    expect(screen.queryByRole('list', { name: 'Missed calls' })).toBeNull();

    emit({ scope: callee, disconnected: true });
    api.history.mockResolvedValue({ calls: [missed] });
    emit({ scope: callee, frame: { ...idle, taken_at: '2026-11-19T10:01:00.000Z' } });

    const list = await screen.findByRole('list', { name: 'Missed calls' });
    expect(within(list).getAllByRole('listitem')).toHaveLength(1);
    expect(api.history).toHaveBeenCalledTimes(2);
  });

  const next = {
    ...ringing.call, id: 'Pw6Ds1Jk4Hn8Ya2Fe7TbQo',
    created_at: '2026-11-19T10:01:00.000Z', ring_deadline: '2026-11-19T10:01:40.000Z',
  };
  const nextRing = { scope: callee, frame: { ...ringing, call: next } };
  const cancellation = { scope: callee, frame: { ...active, call: cancelled } };
  it.each<{ transition: string; events: CallEvent[]; completesBy?: 'reply' }>([
    { transition: 'cancellation', events: [cancellation, nextRing] },
    { transition: 'stop ringing', events: [{ scope: callee, frame: stopped }, nextRing] },
    { transition: 'replacement followed by a delayed cancellation', events: [nextRing, cancellation] },
    { transition: 'replacement followed by a stale Answer reply', events: [nextRing], completesBy: 'reply' },
    { transition: 'reconnect that misses the cancellation', events: [
      { scope: callee, disconnected: true },
      { scope: callee, frame: { ...idle, taken_at: next.created_at, call: next } },
    ] },
  ])('allows actions on a new ring after $transition while the previous Answer is pending', async ({ events, completesBy }) => {
    vi.useFakeTimers();
    const { api, emit } = fakeAPI();
    const answer = deferred<CallReply>();
    const decline = deferred<CallReply>();
    api.action.mockReturnValueOnce(answer.promise).mockReturnValueOnce(decline.promise);
    render(controls(api));
    emit({ scope: callee, frame: ringing });
    click('Answer');
    expect(button('Decline').disabled).toBe(true);

    const signal = api.action.mock.calls[0]?.[4];
    for (const event of events) {
      emit(event);
      expect(signal?.aborted).toBe(false);
    }
    const nextDecline = button('Decline');
    expect(button('Answer').disabled).toBe(false);
    expect(nextDecline.disabled).toBe(false);
    await act(async () => { await vi.advanceTimersByTimeAsync(9_999); });
    click('Decline');
    expect(api.action).toHaveBeenLastCalledWith(callee, next.id, 'decline', expect.objectContaining({ revision: 1 }), expect.any(AbortSignal));
    expect(api.action.mock.calls[1]?.[3].action_id).not.toBe(api.action.mock.calls[0]?.[3].action_id);
    if (completesBy === 'reply') {
      await act(async () => { answer.resolve(ok(accepted)); await answer.promise; });
      expect(signal?.aborted).toBe(false);
    } else {
      await act(async () => { await vi.advanceTimersByTimeAsync(1); });
      expect(signal?.aborted).toBe(true);
      await act(async () => { answer.resolve(ok(accepted)); await answer.promise; });
    }
    expect(screen.queryByRole('alert')).toBeNull();
    expect(button('Decline')).toBe(nextDecline);
    expect(nextDecline.disabled).toBe(true);
    expect(api.action.mock.calls[1]?.[4].aborted).toBe(false);
    await act(async () => { decline.resolve(ok({ call: { ...next, revision: 2, state: 'declined' } })); await decline.promise; });
    expect(screen.getByText('Call declined')).toBeDefined();
  });

  it('preserves the revisions of a call replaced in the UI without retiring its ID', () => {
    const { api, emit } = fakeAPI();
    render(controls(api));
    emit({ scope: callee, frame: ringing });
    emit(nextRing);
    emit({ scope: callee, frame: active });
    expect(button('Answer').disabled).toBe(false);

    emit({ scope: callee, frame: { ...active, call: { ...next, revision: 2, state: 'declined' } } });
    emit({ scope: callee, frame: { ...active, call: accepted.call } });
    expect(screen.queryByRole('button', { name: 'Hang up' })).toBeNull();

    emit({ scope: callee, frame: { ...idle, call: { ...active.call, revision: 4 } } });
    expect(screen.getByText('Call in progress')).toBeDefined();
    expect(button('Hang up').disabled).toBe(false);
  });

  it.each([
    { completion: 'a stale reply', byDeadline: false },
    { completion: 'its deadline', byDeadline: true },
  ])('keeps the same call locked through a state advance until Answer completes by $completion', async ({ byDeadline }) => {
    vi.useFakeTimers();
    const { api, emit } = fakeAPI();
    const answer = deferred<CallReply>();
    api.action.mockReturnValueOnce(answer.promise).mockResolvedValueOnce(ok({ call: { ...ended, role: 'callee' } }));
    render(controls(api));
    emit({ scope: callee, frame: ringing });
    click('Answer');
    emit({ scope: callee, frame: active });

    expect(button('Hang up').disabled).toBe(true);
    expect(api.action.mock.calls[0]?.[4].aborted).toBe(false);
    if (byDeadline) {
      await act(async () => { await vi.advanceTimersByTimeAsync(10_000); });
      expect(api.action.mock.calls[0]?.[4].aborted).toBe(true);
      expect(screen.queryByRole('alert')).toBeNull();
    }
    await act(async () => { answer.resolve(ok(accepted)); await answer.promise; });
    expect(screen.getByText('Call in progress')).toBeDefined();
    expect(button('Hang up').disabled).toBe(false);
    await act(() => { click('Hang up'); return Promise.resolve(); });
    expect(api.action).toHaveBeenLastCalledWith(callee, active.call.id, 'hangup', expect.objectContaining({ revision: 3 }), expect.any(AbortSignal));
    expect(screen.getByText('Call ended')).toBeDefined();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('retries Hang up when the call becomes active and keeps the action pending until it ends', async () => {
    const { api, emit } = fakeAPI();
    const retry = deferred<CallReply>();
    api.action.mockResolvedValueOnce(stateChanged(active.call)).mockReturnValueOnce(retry.promise);
    render(controls(api));
    emit({ scope: callee, frame: { ...active, call: accepted.call } });
    click('Hang up');

    expect(await screen.findByText('Call in progress')).toBeDefined();
    const first = api.action.mock.calls[0];
    if (first === undefined) throw new Error('missing Hang up request');
    expect(first[3].revision).toBe(2);
    expect(api.action).toHaveBeenNthCalledWith(2, callee, active.call.id, 'hangup', { ...first[3], revision: 3 }, first[4]);
    expect(button('Hang up').disabled).toBe(true);
    await act(async () => { retry.resolve(ok({ call: { ...ended, role: 'callee' } })); await retry.promise; });
    expect(screen.getByText('Call ended')).toBeDefined();
    expect(screen.queryByRole('button', { name: 'Hang up' })).toBeNull();
    expect(screen.queryByRole('alert')).toBeNull();
    expect(api.action).toHaveBeenCalledTimes(2);
  });

  it.each([accepted.call, active.call])('retries Cancel as Hang up when the call becomes $state', async (latest) => {
    const { api, emit } = fakeAPI();
    api.action.mockResolvedValueOnce(stateChanged({ ...latest, role: 'caller' })).mockResolvedValueOnce(ok({ call: ended }));
    render(controls(api, caller));
    emit({ scope: caller, frame: { ...active, call: outgoing.call } });
    click('Cancel');

    expect(await screen.findByText('Call ended')).toBeDefined();
    expect(api.action).toHaveBeenCalledTimes(2);
    expect(api.action).toHaveBeenNthCalledWith(1, caller, outgoing.call.id, 'cancel', expect.objectContaining({ revision: 1 }), expect.any(AbortSignal));
    expect(api.action).toHaveBeenNthCalledWith(2, caller, outgoing.call.id, 'hangup', expect.objectContaining({ revision: latest.revision }), expect.any(AbortSignal));
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('retries Decline as Hang up when another window answers first', async () => {
    const { api, emit } = fakeAPI();
    api.action.mockResolvedValueOnce(stateChanged(accepted.call)).mockResolvedValueOnce(ok({ call: { ...ended, role: 'callee' } }));
    render(controls(api));
    emit({ scope: callee, frame: ringing });
    click('Decline');

    expect(await screen.findByText('Call ended')).toBeDefined();
    expect(api.action).toHaveBeenCalledTimes(2);
    expect(api.action).toHaveBeenNthCalledWith(1, callee, ringing.call.id, 'decline', expect.objectContaining({ revision: 1 }), expect.any(AbortSignal));
    expect(api.action).toHaveBeenNthCalledWith(2, callee, ringing.call.id, 'hangup', expect.objectContaining({ revision: 2 }), expect.any(AbortSignal));
  });

  it('finishes quietly when the first conflict reports that the call already ended', async () => {
    const { api, emit } = fakeAPI();
    api.action.mockResolvedValueOnce(stateChanged({ ...ended, role: 'callee' }));
    render(controls(api));
    emit({ scope: callee, frame: active });
    click('Hang up');

    expect(await screen.findByText('Call ended')).toBeDefined();
    expect(api.action).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('does not retry a conflict for a different call', async () => {
    const { api, emit } = fakeAPI();
    api.action.mockResolvedValueOnce(stateChanged({ ...active.call, id: next.id }));
    render(controls(api));
    emit({ scope: callee, frame: { ...active, call: accepted.call } });
    click('Hang up');

    expect((await screen.findByRole('alert')).textContent).toBe('Could not complete the call action. Try again.');
    expect(screen.getByText('Call accepted')).toBeDefined();
    expect(api.action).toHaveBeenCalledTimes(1);
  });

  it.each([
    { reply: active.call, status: 'Call in progress', control: 'Hang up' },
    { reply: ended, status: 'Call ended', control: 'Call' },
  ])('shows the error after a second conflict reporting $reply.state', async ({ reply, status, control }) => {
    const { api, emit } = fakeAPI();
    api.action.mockResolvedValueOnce(stateChanged({ ...accepted.call, role: 'caller' }))
      .mockResolvedValueOnce(stateChanged({ ...reply, role: 'caller' }));
    render(controls(api, caller));
    emit({ scope: caller, frame: { ...active, call: outgoing.call } });
    click('Cancel');

    expect((await screen.findByRole('alert')).textContent).toBe('Could not complete the call action. Try again.');
    expect(screen.getByText(status)).toBeDefined();
    expect(button(control).disabled).toBe(false);
    expect(api.action).toHaveBeenCalledTimes(2);
  });

  it('uses the original 10-second deadline for the retry', async () => {
    vi.useFakeTimers();
    const { api, emit } = fakeAPI();
    const first = deferred<CallReply>();
    const retry = deferred<CallReply>();
    api.action.mockReturnValueOnce(first.promise).mockReturnValueOnce(retry.promise);
    render(controls(api));
    emit({ scope: callee, frame: { ...active, call: accepted.call } });
    click('Hang up');

    await act(async () => {
      await vi.advanceTimersByTimeAsync(9_000);
      first.resolve(stateChanged(active.call));
    });
    expect(api.action).toHaveBeenCalledTimes(2);
    expect(button('Hang up').disabled).toBe(true);
    await act(async () => { await vi.advanceTimersByTimeAsync(1_000); });
    expect(api.action.mock.calls[1]?.[4].aborted).toBe(true);
    expect(button('Hang up').disabled).toBe(false);
    expect(screen.getByRole('alert').textContent).toBe('Could not complete the call action. Try again.');
  });

  it.each([
    { control: 'Answer', scope: callee, call: ringing.call, reply: ok(accepted), status: 'Call accepted' },
    { control: 'Decline', scope: callee, call: ringing.call, reply: ok({ call: { ...declined, role: 'callee' } }), status: 'Call declined' },
    { control: 'Cancel', scope: caller, call: outgoing.call, reply: ok({ call: { ...cancelled, role: 'caller' } }), status: 'Call cancelled' },
    { control: 'Hang up', scope: caller, call: { ...active.call, role: 'caller' as const }, reply: ok({ call: ended }), status: 'Call ended' },
    { control: 'Call', scope: caller, call: undefined, reply: ok(outgoing), status: 'Calling…' },
  ])('keeps $control pending on equal-revision snapshots', async ({ control, scope, call, reply, status }) => {
    const { api, emit } = fakeAPI();
    const pending = deferred<CallReply>();
    api.invite.mockReturnValueOnce(pending.promise);
    api.action.mockReturnValueOnce(pending.promise);
    render(controls(api, scope));
    // An invite is keyed by the DM, so its replay is the same idle snapshot.
    const frame = { ...idle, ...(call === undefined ? {} : { call }), taken_at: outgoing.call.created_at };
    if (call === undefined) api.current.mockResolvedValueOnce({ ...idle, call: outgoing.call });
    emit({ scope, frame });
    click(control);
    emit({ scope, frame });
    expect(button(control).disabled).toBe(true);
    emit({ scope, disconnected: true });
    emit({ scope, frame });
    expect(button(control).disabled).toBe(true);
    const signal = control === 'Call' ? api.invite.mock.calls[0]?.[3] : api.action.mock.calls[0]?.[4];
    expect(signal?.aborted).toBe(false);

    await act(async () => { pending.resolve(reply); await pending.promise; });
    expect(screen.getByText(status)).toBeDefined();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it.each(['delayed cancellation', 'stale ringing', 'stale ringing snapshot', 'stop ringing'] as const)(
    'keeps the next invite pending on %s for a terminal call', async (replay) => {
      const { api, emit } = fakeAPI();
      const invite = deferred<CallReply>();
      const terminal = { ...cancelled, role: 'caller' as const };
      api.invite.mockReturnValueOnce(Promise.resolve(ok(outgoing))).mockReturnValueOnce(invite.promise);
      api.action.mockResolvedValueOnce(ok({ call: terminal }));
      render(controls(api, caller));
      click('Call');
      await screen.findByText('Calling…');
      click('Cancel');
      await screen.findByText('Call cancelled');
      click('Call');

      const frames = {
        'delayed cancellation': { ...active, call: terminal },
        'stale ringing': { ...active, call: outgoing.call },
        'stale ringing snapshot': { ...snapshot, call: outgoing.call },
        'stop ringing': stopped,
      };
      emit({ scope: caller, frame: frames[replay] });
      expect(button('Call').disabled).toBe(true);
      expect(api.invite.mock.calls[1]?.[3].aborted).toBe(false);
      await act(async () => { invite.resolve({ kind: 'unavailable' }); await invite.promise; });
      expect(screen.getByText('Call unavailable')).toBeDefined();
      expect(button('Call').disabled).toBe(false);
    },
  );

  it.each([
    { source: 'a terminal frame after a stop hint', recover: false },
    { source: 'a history read after an idle snapshot', recover: true },
  ])('keeps an invite pending when $source reports that the earlier call ended', async ({ recover }) => {
    const { api, emit } = fakeAPI();
    const invite = deferred<CallReply>();
    api.invite.mockReturnValueOnce(invite.promise);
    render(controls(api));

    if (recover) {
      click('Call');
      emit({ scope: callee, frame: ringing });
      api.history.mockResolvedValueOnce({ calls: [cancelled] });
      emit({ scope: callee, frame: idle });
      expect(await screen.findByText('Call cancelled')).toBeDefined();
    } else {
      emit({ scope: callee, frame: ringing });
      emit({ scope: callee, frame: stopped });
      click('Call');
      emit(cancellation);
    }
    expect(button('Call').disabled).toBe(true);
    expect(api.invite.mock.calls[0]?.[3].aborted).toBe(false);
    await act(async () => { invite.resolve({ kind: 'unavailable' }); await invite.promise; });
    expect(screen.getByText('Call cancelled')).toBeDefined();
    expect(screen.queryByText('Call unavailable')).toBeNull();
    expect(button('Call').disabled).toBe(false);
  });

  it('uses a terminal stop hint to block live updates while accepting the full outcome at the same revision', () => {
    const { api, emit } = fakeAPI();
    render(controls(api));
    emit({ scope: callee, frame: ringing });
    emit({ scope: callee, frame: { ...stopped, state: 'cancelled' } });
    expect(screen.queryByRole('button', { name: 'Answer' })).toBeNull();
    emit({ scope: callee, frame: active });
    expect(screen.queryByRole('button', { name: 'Hang up' })).toBeNull();
    emit(cancellation);
    expect(screen.getByText('Call cancelled')).toBeDefined();
  });

  it.each(['frame', 'snapshot'] as const)('restores Cancel on a current read and then shows Hang up on acceptance by %s', async (source) => {
    const { api, emit } = fakeAPI();
    const read = deferred<typeof idle>();
    api.current.mockReturnValueOnce(read.promise);
    render(controls(api, caller));
    click('Call');
    await screen.findByText('Calling…');

    // Even a snapshot taken in the same server millisecond replaces the view.
    const frame = { ...idle, taken_at: outgoing.call.created_at };
    emit({ scope: caller, frame });
    emit({ scope: caller, frame });
    expect(button('Call').disabled).toBe(false);
    expect(api.current).not.toHaveBeenCalled();
    // An equal-revision event for the omitted ID can ask for confirmation.
    emit({ scope: caller, frame: { ...active, call: outgoing.call } });
    emit({ scope: caller, frame: { ...active, call: outgoing.call } });
    expect(button('Call').disabled).toBe(false);
    expect(api.current).toHaveBeenCalledExactlyOnceWith(caller, expect.any(AbortSignal));
    await act(async () => { read.resolve({ ...frame, call: outgoing.call }); await read.promise; });
    emit({ scope: caller, frame: { ...active, call: outgoing.call } });
    expect(button('Cancel').disabled).toBe(false);

    const call = { ...accepted.call, role: 'caller' as const };
    emit({ scope: caller, frame: source === 'frame' ? { ...active, call } : { ...idle, taken_at: '2026-11-19T10:00:15.000Z', call } });
    expect(screen.getByText('Call accepted')).toBeDefined();
    expect(button('Hang up').disabled).toBe(false);
    emit({ scope: caller, frame: { ...active, call: outgoing.call } });
    expect(screen.queryByRole('button', { name: 'Cancel' })).toBeNull();
    expect(button('Hang up').disabled).toBe(false);
  });

  it('clears an expired outgoing ring on reconnect and allows a new call while history is pending', async () => {
    const { api, emit } = fakeAPI();
    const recovered = deferred<typeof history>();
    const nextInvite = deferred<CallReply>();
    const nextCall = { ...next, role: 'caller' as const, selected_here: true };
    api.invite.mockResolvedValueOnce(ok(outgoing)).mockReturnValueOnce(nextInvite.promise);
    api.current.mockResolvedValueOnce({ ...idle, taken_at: nextCall.created_at, call: nextCall });
    render(controls(api, caller));
    click('Call');
    await screen.findByText('Calling…');
    emit({ scope: caller, disconnected: true });
    api.history.mockReturnValueOnce(recovered.promise);
    emit({ scope: caller, frame: { ...idle, taken_at: '2026-11-19T10:00:41.000Z' } });

    expect(screen.queryByText('Calling…')).toBeNull();
    expect(screen.getByText('Call ended')).toBeDefined();
    expect(button('Call').disabled).toBe(false);
    expect(api.current).not.toHaveBeenCalled();
    click('Call');
    expect(api.invite).toHaveBeenCalledTimes(2);

    await act(async () => { recovered.resolve({ calls: [] }); await recovered.promise; });
    expect(screen.getByText('Call ended')).toBeDefined();
    expect(screen.queryByText('Call went unanswered')).toBeNull();
    expect(screen.queryByRole('list', { name: 'Missed calls' })).toBeNull();
    await act(async () => {
      nextInvite.resolve(ok({ call: nextCall }));
      await nextInvite.promise;
    });
    expect(await screen.findByText('Calling…')).toBeDefined();
  });

  it('keeps the call cleared when a replay and the current read arrive in the same server millisecond', async () => {
    const { api, emit } = fakeAPI();
    const read = deferred<typeof idle>();
    api.current.mockReturnValueOnce(read.promise);
    render(controls(api, caller));
    click('Call');
    await screen.findByText('Calling…');
    const frame = { ...idle, taken_at: outgoing.call.created_at };
    emit({ scope: caller, frame });
    emit({ scope: caller, frame: { ...active, call: outgoing.call } });
    expect(button('Call').disabled).toBe(false);
    await act(async () => { read.resolve(frame); await read.promise; });
    expect(screen.queryByText('Calling…')).toBeNull();
    expect(screen.getByText('Call ended')).toBeDefined();
    expect(button('Call').disabled).toBe(false);
    expect(api.current).toHaveBeenCalledOnce();
  });

  it('keeps a newer socket snapshot when an older current read arrives later', async () => {
    const { api, emit } = fakeAPI();
    const read = deferred<typeof idle>();
    api.current.mockReturnValueOnce(read.promise);
    render(controls(api, callee));
    emit({ scope: callee, frame: { ...active, call: accepted.call } });
    emit({ scope: callee, disconnected: true });
    emit({ scope: callee, frame: idle });
    expect(button('Call').disabled).toBe(false);
    emit({ scope: callee, frame: { ...active, call: accepted.call } });
    expect(api.current).toHaveBeenCalledOnce();

    // The current read sampled earlier than the socket snapshot but returns after it.
    emit({ scope: callee, frame: { ...idle, taken_at: '2026-11-19T10:00:15.000Z', call: active.call } });
    await act(async () => { read.resolve(idle); await read.promise; });
    expect(screen.getByText('Call in progress')).toBeDefined();
    expect(button('Hang up').disabled).toBe(false);
    expect(api.current).toHaveBeenCalledOnce();
  });

  it('clears an omitted active call immediately and blocks later live replays', async () => {
    const { api, emit } = fakeAPI();
    const recovered = deferred<typeof history>();
    render(
      <PrivateCallProvider scope={caller} options={{ api }} channelVoice={noVoice}>
        <PrivateCallBanner />
      </PrivateCallProvider>,
    );
    emit({ scope: caller, frame: { ...idle, call: { ...active.call, role: 'caller' } } });
    api.history.mockReturnValueOnce(recovered.promise);
    emit({ scope: caller, frame: { ...idle, taken_at: ended.ended_at ?? idle.taken_at } });

    expect(api.history).toHaveBeenCalledExactlyOnceWith(caller, conversationId, expect.any(AbortSignal));
    expect(api.current).not.toHaveBeenCalled();
    expect(screen.queryByRole('button', { name: 'Hang up' })).toBeNull();
    expect(screen.getByRole('status').textContent).toBe('Call ended');

    // A live replay cannot revive the attempt while its history is loading.
    const replay = { ...active.call, role: 'caller' as const, revision: ended.revision + 1 };
    emit({ scope: caller, frame: { ...active, call: replay } });
    expect(screen.queryByRole('button', { name: 'Hang up' })).toBeNull();

    await act(async () => { recovered.resolve({ calls: [ended] }); await recovered.promise; });
    expect(screen.queryByRole('button', { name: 'Hang up' })).toBeNull();
    expect(screen.getByRole('status').textContent).toBe('Call ended');

    // A snapshot listing the stale attempt cannot revive it either.
    emit({ scope: caller, frame: { ...idle, taken_at: '2026-11-19T10:08:00.000Z', call: replay } });
    expect(screen.queryByRole('button', { name: 'Hang up' })).toBeNull();
    expect(screen.getByRole('status').textContent).toBe('Call ended');
  });

  it('allows Cancel when the stream confirms an invite before its reply', async () => {
    const { api, emit } = fakeAPI();
    const invite = deferred<CallReply>();
    api.invite.mockReturnValueOnce(invite.promise).mockResolvedValueOnce({ kind: 'unavailable' });
    api.action.mockResolvedValueOnce(ok({ call: { ...cancelled, role: 'caller' } }));
    render(controls(api, caller));
    click('Call');
    emit({ scope: caller, frame: { ...active, call: outgoing.call } });

    expect(button('Cancel').disabled).toBe(false);
    expect(api.invite.mock.calls[0]?.[3].aborted).toBe(false);
    click('Cancel');
    await screen.findByText('Call cancelled');
    expect(button('Call').disabled).toBe(true);
    await act(async () => { invite.resolve(ok(outgoing)); await invite.promise; });
    expect(screen.getByText('Call cancelled')).toBeDefined();
    expect(screen.queryByRole('alert')).toBeNull();
    click('Call');
    expect(await screen.findByText('Call unavailable')).toBeDefined();
    expect(api.invite.mock.calls[1]?.[2].action_id).not.toBe(api.invite.mock.calls[0]?.[2].action_id);
  });

  // Unavailable attempts are only returned in HTTP replies and never streamed.
  const firstFrames = {
    ringing: { call: outgoing.call, status: 'Calling…', action: 'Cancel' },
    accepted: { call: accepted.call, status: 'Call accepted', action: 'Hang up' },
    active: { call: active.call, status: 'Call in progress', action: 'Hang up' },
    declined: { call: declined, status: 'Call declined' },
    cancelled: { call: cancelled, status: 'Call cancelled' },
    missed: { call: missed, status: 'Call went unanswered' },
    ended: { call: ended, status: 'Call ended' },
    failed: { call: failed, status: 'Call failed' },
  } satisfies Record<Exclude<PrivateCallState, 'unavailable'>, { call: PrivateCallV1; status: string; action?: string }>;

  it.each(Object.entries(firstFrames))('lets a stalled invite reach its deadline when its first frame is %s', async (_state, entry) => {
    vi.useFakeTimers();
    const { api, emit } = fakeAPI();
    const invite = deferred<CallReply>();
    const nextInvite = deferred<CallReply>();
    api.invite.mockReturnValueOnce(invite.promise).mockReturnValueOnce(nextInvite.promise);
    render(controls(api, caller));
    click('Call');
    expect(button('Call').disabled).toBe(true);
    await act(async () => { await vi.advanceTimersByTimeAsync(9_999); });

    emit({ scope: caller, frame: { ...active, call: { ...entry.call, role: 'caller' } } });
    const nextButton = 'action' in entry ? entry.action : 'Call';
    expect(screen.getByText(entry.status)).toBeDefined();
    expect(button(nextButton).disabled).toBe(!('action' in entry));
    expect(api.invite.mock.calls[0]?.[3].aborted).toBe(false);
    await act(async () => { await vi.advanceTimersByTimeAsync(1); });
    expect(api.invite.mock.calls[0]?.[3].aborted).toBe(true);
    expect(button(nextButton).disabled).toBe(false);
    expect(screen.queryByRole('alert')).toBeNull();

    if ('action' in entry) {
      // The live attempt must finish before the DM can start another one.
      const terminal = entry.action === 'Cancel' ? { ...cancelled, role: 'caller' as const } : ended;
      api.action.mockResolvedValueOnce(ok({ call: terminal }));
      await act(() => { click(entry.action); return Promise.resolve(); });
    }
    click('Call');
    expect(api.invite).toHaveBeenCalledTimes(2);
    expect(api.invite.mock.calls[1]?.[2].action_id).not.toBe(api.invite.mock.calls[0]?.[2].action_id);
    await act(async () => { invite.resolve({ kind: 'access-lost' }); await invite.promise; });
    expect(button('Call').disabled).toBe(true);
    expect(screen.queryByRole('alert')).toBeNull();
    await act(async () => {
      nextInvite.resolve(ok({ call: { ...next, role: 'caller', selected_here: true } }));
      await nextInvite.promise;
    });
    expect(screen.getByText('Calling…')).toBeDefined();
    expect(button('Cancel').disabled).toBe(false);
  });

  it('keeps a stalled invite pending on a terminal frame for another DM', async () => {
    const { api, emit } = fakeAPI();
    const invite = deferred<CallReply>();
    api.invite.mockReturnValueOnce(invite.promise);
    render(controls(api, caller));
    click('Call');

    emit({ scope: caller, frame: { ...active, call: { ...declined, id: next.id, conversation_id: conversationId + 1 } } });
    expect(button('Call').disabled).toBe(true);
    expect(api.invite.mock.calls[0]?.[3].aborted).toBe(false);
    await act(async () => { invite.resolve(ok(outgoing)); await invite.promise; });
    expect(button('Cancel').disabled).toBe(false);
  });

  it.each(['history', 'socket'] as const)('keeps an invite pending when %s first reports a sibling tab’s unseen call', async (first) => {
    const { api, emit } = fakeAPI();
    const pending = deferred<CallReply>();
    const page = deferred<typeof history>();
    const terminal = { ...cancelled, role: 'caller' as const };
    const nextCall = { ...next, role: 'caller' as const, selected_here: true };
    api.invite.mockReturnValueOnce(pending.promise);
    api.current.mockResolvedValueOnce({ ...idle, taken_at: nextCall.created_at, call: nextCall });
    render(controls(api, caller));
    click('Call');

    // The sibling tab started and cancelled this call before this tab saw it.
    api.history.mockReturnValueOnce(page.promise);
    emit({ scope: caller, disconnected: true });
    emit({ scope: caller, frame: idle });
    const deliverHistory = () => act(async () => { page.resolve({ calls: [terminal] }); await page.promise; });
    const deliverFrame = () => { emit({ scope: caller, frame: { ...active, call: terminal } }); };
    if (first === 'history') await deliverHistory();
    else deliverFrame();
    expect(button('Call').disabled).toBe(true);
    expect(api.invite.mock.calls[0]?.[3].aborted).toBe(false);

    if (first === 'history') deliverFrame();
    else await deliverHistory();
    expect(screen.getByText('Call cancelled')).toBeDefined();
    expect(button('Call').disabled).toBe(true);
    expect(api.invite.mock.calls[0]?.[3].aborted).toBe(false);

    await act(async () => {
      pending.resolve(ok({ call: nextCall }));
      await pending.promise;
    });
    expect(button('Cancel').disabled).toBe(false);
  });

  it.each([
    { state: 'idle', call: null },
    { state: 'showing a call in a different DM', call: { ...outgoing.call, conversation_id: conversationId + 1 } },
  ])('keeps a stalled invite scoped to its DM when $state', async ({ call }) => {
    vi.useFakeTimers();
    const { api, emit } = fakeAPI();
    api.invite.mockReturnValueOnce(deferred<CallReply>().promise).mockReturnValueOnce(deferred<CallReply>().promise);
    render(<PrivateCallProvider scope={caller} options={{ api }} channelVoice={noVoice}>
      <DMCallControls conversationId={conversationId} />
      <DMCallControls conversationId={conversationId + 1} />
    </PrivateCallProvider>);
    const [firstDM, secondDM] = screen.getAllByRole('region', { name: 'Private call controls' });
    if (firstDM === undefined || secondDM === undefined) throw new Error('Both DM controls must be rendered');
    const first = within(firstDM);
    const second = within(secondDM);
    const firstCall = first.getByRole<HTMLButtonElement>('button', { name: 'Call' });
    const secondCall = second.getByRole<HTMLButtonElement>('button', { name: 'Call' });
    fireEvent.click(firstCall);
    expect(firstCall.disabled).toBe(true);
    expect(secondCall.disabled).toBe(false);
    await act(async () => { await vi.advanceTimersByTimeAsync(1); });
    fireEvent.click(secondCall);
    expect(api.invite.mock.calls.map(([, conversation]) => conversation)).toEqual([conversationId, conversationId + 1]);
    if (call !== null) {
      emit({ scope: caller, frame: { ...active, call } });
      expect(second.getByRole<HTMLButtonElement>('button', { name: 'Cancel' }).disabled).toBe(false);
    }

    await act(async () => { await vi.advanceTimersByTimeAsync(9_999); });
    expect(first.getByRole('alert')).toBeDefined();
    expect(second.queryByRole('alert')).toBeNull();
    expect(api.invite.mock.calls[1]?.[3].aborted).toBe(false);
    await act(async () => { await vi.advanceTimersByTimeAsync(1); });
    expect(first.getByRole('alert')).toBeDefined();
    expect(second.queryByRole('alert') !== null).toBe(call === null);
  });

  it('restores an accepted call and Hang up outside the DM when the Answer reply is lost', async () => {
    const { api, emit } = fakeAPI();
    api.action.mockRejectedValueOnce(new Error('Lost reply'));
    render(
      <PrivateCallProvider scope={callee} options={{ api }} channelVoice={noVoice}>
        <PrivateCallBanner />
      </PrivateCallProvider>,
    );
    emit({ scope: callee, frame: ringing });
    click('Answer');
    await screen.findByRole('alert');
    emit({ scope: callee, disconnected: true });
    emit({ scope: callee, frame: { ...idle, call: accepted.call } });

    const banner = screen.getByRole('region', { name: 'Private call' });
    expect(within(banner).getByRole('status').textContent).toBe('Call accepted');
    const ended = history.calls[0];
    if (ended === undefined) throw new Error('missing ended fixture');
    api.action.mockResolvedValue(ok({ call: ended }));
    fireEvent.click(within(banner).getByRole('button', { name: 'Hang up' }));
    expect(await screen.findByText('Call ended', { selector: '.banner p' })).toBeDefined();
    expect(api.action).toHaveBeenLastCalledWith(callee, accepted.call.id, 'hangup', expect.objectContaining({ revision: 2 }), expect.any(AbortSignal));
    expect(api.session).not.toHaveBeenCalled();
  });

  it.each([['Answer', true], ['Decline', false]] as const)('restores focus from %s when a sibling answers', async (action, openDM) => {
    const { api, emit } = fakeAPI();
    const dm = fake({ snapshot: () => Promise.resolve({ ok: true, value: { ...dmSnapshot(), conversations: [conversation()] } }) });
    vi.stubGlobal('fetch', vi.fn(() => Promise.reject(new Error('No server'))));
    render(<DmProvider scope={callee.origin} me={callee.account} api={dm.api}>
      <Lobby origin={callee.origin} me={callee.account} name="Ada" channels={initialChannels}
        unread={new Map()} connection="connected" conversation={<p>Channel text</p>}
        panel={null} voice={null} invites={null} signOutProblem={null} onOpen={() => undefined}
        onRetry={() => undefined} onSignOut={() => undefined} onSignOutEverywhere={() => undefined}
        privateCalls={{ api }} />
    </DmProvider>);
    const row = await screen.findByRole('button', { name: /^Grace/ });
    let destination: HTMLElement = button('Members');
    if (openDM) {
      fireEvent.click(row);
      destination = await screen.findByRole('textbox', { name: 'Message to Grace' });
    } else {
      destination.focus();
    }
    emit({ scope: callee, frame: ringing });
    const focused = button(action);
    focused.focus();
    expect(document.activeElement).toBe(focused);
    emit({ scope: callee, frame: stopped });

    await waitFor(() => { expect(document.activeElement).toBe(destination); });
    expect(screen.queryByRole('button', { name: action })).toBeNull();
  });

  it('keeps an Answer request pending after the snapshot clears its ring and uses history for the outcome', async () => {
    const { api, emit } = fakeAPI();
    const answer = deferred<CallReply>();
    const finished = deferred<typeof history>();
    api.action.mockReturnValue(answer.promise);
    api.history.mockReturnValue(finished.promise);
    const connect = vi.fn<PrivateCallMedia['connect']>();
    render(
      <PrivateCallProvider scope={callee} options={{ api, media: { connect } }} channelVoice={noVoice}>
        <PrivateCallBanner />
      </PrivateCallProvider>,
    );
    emit({ scope: callee, frame: ringing });
    click('Answer');
    emit({ scope: callee, frame: { ...idle, taken_at: '2026-11-19T10:08:00.000Z' } });
    expect(screen.queryByRole('button', { name: 'Answer' })).toBeNull();
    expect(screen.getByRole('status').textContent).toBe('Call ended');
    expect(api.history).toHaveBeenCalledExactlyOnceWith(callee, conversationId, expect.any(AbortSignal));
    expect(api.action.mock.calls[0]?.[4].aborted).toBe(false);
    await act(async () => { answer.resolve(ok(accepted)); await answer.promise; });
    expect(screen.queryByRole('button', { name: 'Join call' })).toBeNull();
    expect(api.session).not.toHaveBeenCalled();
    await act(async () => { finished.resolve({ calls: [cancelled] }); await finished.promise; });
    expect(screen.queryByRole('button', { name: 'Join call' })).toBeNull();
    expect(screen.getByRole('status').textContent).toBe('Call cancelled');
  });

  it.each(['before', 'after'] as const)('does not revive an ended call when the delayed Answer reply arrives %s history', async (order) => {
    const { api, emit } = fakeAPI();
    const answer = deferred<CallReply>();
    const finished = deferred<typeof history>();
    const recovered = { ...idle, taken_at: '2026-11-19T10:08:00.000Z' };
    api.action.mockReturnValueOnce(answer.promise);
    api.current.mockResolvedValue(recovered);
    render(controls(api));
    emit({ scope: callee, frame: ringing });
    click('Answer');
    emit({ scope: callee, frame: stopped });
    emit({ scope: callee, disconnected: true });
    api.history.mockReturnValue(finished.promise);
    emit({ scope: callee, frame: recovered });
    expect(button('Call').disabled).toBe(false);
    expect(api.action.mock.calls[0]?.[4].aborted).toBe(false);

    const deliverHistory = async () => {
      await act(async () => { finished.resolve({ calls: [{ ...ended, role: 'callee' }] }); await finished.promise; });
    };
    if (order === 'after') await deliverHistory();
    await act(async () => { answer.resolve(ok(accepted)); await answer.promise; });
    expect(screen.queryByRole('button', { name: 'Hang up' })).toBeNull();
    expect(button('Call').disabled).toBe(false);
    if (order === 'before') await deliverHistory();
    expect(screen.getByText('Call ended')).toBeDefined();
    expect(api.current).toHaveBeenCalledTimes(order === 'before' ? 1 : 0);
  });

  it.each(['socket', 'current read'] as const)('restores Hang up after temporary visibility loss via a %s snapshot', async (source) => {
    const { api, emit } = fakeAPI();
    const visible = { ...idle, taken_at: '2026-11-19T10:01:00.000Z', call: active.call };
    const hidden = { ...idle, taken_at: '2026-11-19T10:02:00.000Z' };
    const restored = { ...visible, taken_at: '2026-11-19T10:03:00.000Z' };
    const read = deferred<typeof idle>();
    api.current.mockReturnValueOnce(read.promise);
    render(controls(api));
    emit({ scope: callee, frame: visible });
    expect(button('Hang up').disabled).toBe(false);

    emit({ scope: callee, disconnected: true });
    emit({ scope: callee, frame: hidden });
    expect(screen.queryByRole('button', { name: 'Hang up' })).toBeNull();
    expect(button('Call').disabled).toBe(false);
    if (source === 'socket') {
      emit({ scope: callee, frame: restored });
      expect(api.current).not.toHaveBeenCalled();
    } else {
      emit({ scope: callee, frame: active });
      emit({ scope: callee, frame: active });
      expect(screen.queryByRole('button', { name: 'Hang up' })).toBeNull();
      expect(api.current).toHaveBeenCalledExactlyOnceWith(callee, expect.any(AbortSignal));
      await act(async () => { read.resolve(restored); await read.promise; });
    }
    expect(button('Hang up').disabled).toBe(false);
    await act(async () => {});
  });

  it('alerts immediately for a first-seen ringing frame after an idle snapshot', async () => {
    const { api, emit } = fakeAPI();
    const closeAlert = vi.fn();
    const alert = vi.fn(() => closeAlert);
    render(<PrivateCallProvider scope={callee} options={{ api, alert }} channelVoice={noVoice}>
      <PrivateCallBanner />
    </PrivateCallProvider>);

    emit({ scope: callee, frame: { ...idle, taken_at: ringing.call.created_at } });
    emit({ scope: callee, frame: ringing });
    expect(button('Answer').disabled).toBe(false);
    expect(alert).toHaveBeenCalledExactlyOnceWith(callee);
    expect(api.current).not.toHaveBeenCalled();
    emit({ scope: callee, frame: stopped });
    expect(closeAlert).toHaveBeenCalledOnce();
    await act(async () => {});
  });

  it('keeps an active call when an older snapshot, frame, hint or reply arrives', async () => {
    const { api, emit } = fakeAPI();
    const reply = deferred<CallReply>();
    api.action.mockReturnValueOnce(reply.promise);
    render(controls(api));
    emit({ scope: callee, frame: ringing });
    click('Answer');
    emit({ scope: callee, frame: active });
    const oldRingSample = { ...snapshot, taken_at: '2026-11-19T10:00:16.000Z' };
    for (const frame of [oldRingSample, { ...active, call: cancelled }, { ...stopped, state: 'cancelled' as const }]) {
      emit({ scope: callee, frame });
      expect(button('Hang up').disabled).toBe(true);
      expect(screen.queryByRole('button', { name: 'Answer' })).toBeNull();
    }
    await act(async () => { reply.resolve(ok(accepted)); await reply.promise; });
    expect(button('Hang up').disabled).toBe(false);
    expect(screen.getByText('Call in progress')).toBeDefined();
    expect(api.current).not.toHaveBeenCalled();
  });

  it('re-samples a known omitted call that advances while its confirmation is pending', async () => {
    const { api, emit } = fakeAPI();
    const first = deferred<typeof idle>();
    const second = deferred<typeof idle>();
    api.current.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise);
    render(controls(api));
    emit({ scope: callee, frame: ringing });
    emit({ scope: callee, frame: idle });
    emit({ scope: callee, frame: ringing });
    emit({ scope: callee, frame: active });
    expect(api.current).toHaveBeenCalledOnce();
    await act(async () => { first.resolve(snapshot); await first.promise; });
    expect(screen.queryByRole('button', { name: 'Answer' })).toBeNull();
    expect(api.current).toHaveBeenCalledTimes(2);
    await act(async () => {
      second.resolve({ ...snapshot, call: active.call });
      await second.promise;
    });
    expect(button('Hang up').disabled).toBe(false);
    expect(screen.getByText('Call in progress')).toBeDefined();
  });

  it('keeps an existing call that advanced after an idle current read was sent', async () => {
    const { api, emit } = fakeAPI();
    const read = deferred<typeof idle>();
    api.current.mockReturnValueOnce(read.promise);
    render(controls(api));
    // The socket lists the second ID and omits the first, whose replay
    // requests confirmation while the second ID is already known.
    emit({ scope: callee, frame: ringing });
    emit({ scope: callee, frame: { ...snapshot, call: next, taken_at: next.created_at } });
    emit({ scope: callee, frame: ringing });
    expect(api.current).toHaveBeenCalledOnce();
    emit({ scope: callee, frame: { ...active, call: { ...active.call, id: next.id, created_at: next.created_at } } });
    await act(async () => {
      read.resolve({ ...idle, taken_at: '2026-11-19T10:01:01.000Z' });
      await read.promise;
    });
    expect(button('Hang up').disabled).toBe(false);
    expect(screen.getByText('Call in progress')).toBeDefined();
  });

  it('settles the live view and controls across 1,024 seeded call timelines', async () => {
    const failures: { seed: number; scenario: number; errors: string[] }[] = [];
    for (let seed = 1; seed <= 1024; seed++) {
      const random = seededRandom(seed);
      const scenario = seed % 4;
      const role = scenario === 1 || (scenario !== 0 && random(2) === 0) ? 'caller' : 'callee';
      const scope = role === 'caller' ? caller : callee;
      const selected = random(2) === 0;
      const { api, emit, sequence } = fakeAPI();
      let controller!: PrivateCalls;
      const { container, unmount } = render(
        <PrivateCallProvider scope={scope} options={{ api, media: { connect: async () => {} }, alert: () => undefined }} channelVoice={noVoice}>
          <ObserveCalls observe={(calls) => { controller = calls; }} />
          <PrivateCallBanner conversationId={conversationId} />
          <DMCallControls conversationId={conversationId} />
        </PrivateCallProvider>,
      );
      const errors: string[] = [];
      const check = (label: string, assertion: () => void) => {
        try { assertion(); } catch (error) { errors.push(`${label}: ${String(error)}`); }
      };
      const step = async (
        label: string, run: () => void | Promise<void>, expected: PrivateCallV1 | null | 'reconnecting', pending = false,
      ) => {
        await act(async () => { await run(); });
        if (expected !== 'reconnecting') {
          check(`${label} current`, () => { expect(controller.snapshot().current).toEqual(expected); });
        }
        check(`${label} controls`, () => {
          const names = expected === null || expected === 'reconnecting' ? ['Call']
            : expected.state === 'ringing' ? (role === 'caller' ? ['Cancel'] : ['Answer', 'Decline'])
              : [...(expected.selected_here ? ['Join call'] : []), 'Hang up'];
          const controls = [...container.querySelectorAll<HTMLButtonElement>('button')]
            .filter((button) => button.textContent !== 'Dismiss');
          expect(controls.map((button) => [button.textContent, button.disabled])).toEqual(
            names.map((name) => [name, pending || expected === 'reconnecting']),
          );
        });
      };

      const callerSelected = scenario === 1 || scenario === 2 || selected;
      const project = (call: PrivateCallV1): PrivateCallV1 => ({
        ...call, role, selected_here: call.ended_at === undefined &&
          (role === 'caller' ? callerSelected : call.state !== 'ringing' && selected),
      });
      const ring = project(ringing.call);
      const answered = project(accepted.call);
      const connected = project(active.call);
      const secondRing = project({
        ...next, created_at: '2026-11-19T10:08:00.000Z', ring_deadline: '2026-11-19T10:08:40.000Z',
      });
      const endedRing = project(cancelled);
      const known = new Map<string, PrivateCallV1>();
      let current: PrivateCallV1 | undefined;
      let visible = true;
      let time = Date.parse(ring.created_at) - 1;
      const sample = (): typeof idle => ({ ...idle, taken_at: new Date(time).toISOString(), call: visible ? current : undefined });
      type Connection = {
        initial: { frame: typeof idle; sampledAt: number | undefined } | undefined;
        seen: PrivateCallV1 | undefined;
        queued: PrivateCallV1[];
      };
      let socket: Connection | undefined;
      let recover: (() => CallEvent) | undefined;
      const open = () => {
        const frame = sample();
        socket = { initial: { frame, sampledAt: sequence() }, seen: frame.call, queued: [] };
        recover = undefined;
      };
      const disconnect = async () => {
        // Closing drops the undelivered socket tail. HTTP requests and replies
        // are still in flight. The retry can open before the recovery GET returns.
        socket = undefined;
        await step('disconnect', () => { emit({ scope, disconnected: true }); }, 'reconnecting');
        const sampledAt = sequence();
        recover = () => ({ scope, frame: sample(), sampledAt });
      };
      const commit = (call: PrivateCallV1) => {
        time = Math.max(time + 1, Date.parse(call.ended_at ?? call.created_at));
        known.set(call.id, call);
        current = call.state === 'ringing' || call.state === 'accepted' || call.state === 'active' ? call : undefined;
        socket?.queued.push(call);
      };
      const initial = async (expected: PrivateCallV1 | null, pending = false) => {
        const event = socket?.initial;
        if (socket === undefined || event === undefined) throw new Error('Missing initial socket snapshot');
        socket.initial = undefined;
        await step('initial socket snapshot', () => { emit({ scope, ...event }); }, expected, pending);
      };
      const sendQueued = async (
        expected: PrivateCallV1 | null, { hintOnly = false, pending = false } = {},
      ) => {
        if (socket === undefined || socket.initial !== undefined) throw new Error('Socket must send its initial snapshot first');
        const stream = socket;
        for (const call of stream.queued.splice(0)) {
          const seen = stream.seen?.id === call.id;
          const terminal = call.ended_at !== undefined;
          const selectedCredential = role === 'caller' ? callerSelected : selected && call.revision > 2;
          const deliverable = () => known.get(call.id)?.revision === call.revision &&
            (terminal ? seen || (selectedCredential && (stream.seen === undefined || stream.seen.ended_at !== undefined)) : visible);
          // The server re-reads each queued revision, so a superseded update
          // cannot be sent. Only a callee socket that saw the ring gets a hint.
          if ((seen && (stream.seen?.revision ?? 0) >= call.revision) || !deliverable()) continue;
          if (seen && role === 'callee' && stream.seen?.state === 'ringing' && call.revision === 2) {
            const hint = { ...stopped, call_id: call.id, revision: call.revision, state: call.state };
            await step(`stop hint ${call.state}`, () => { emit({ scope, frame: hint }); }, null);
            if (hintOnly) return;
            // The full state is authorized and read again after the hint.
            if (!deliverable()) continue;
          }
          const frame = { ...(call.state === 'ringing' && role === 'callee' ? ringing : active), call };
          await step(`socket ${call.state} r${String(call.revision)}`, () => { emit({ scope, frame }); },
            terminal ? null : expected, pending);
          stream.seen = call;
        }
      };

      type Read = { response: ReturnType<typeof deferred<typeof idle>>; frame?: typeof idle };
      const reads: Read[] = [];
      let delaySample = false;
      api.current.mockImplementation(() => {
        const response = deferred<typeof idle>();
        reads.push({ response, frame: delaySample ? undefined : sample() });
        return response.promise;
      });
      api.history.mockImplementation(() => Promise.resolve({
        calls: [...known.values()].filter((call) => call.ended_at !== undefined && (role === 'callee' || call.state !== 'missed')),
      }));
      const sampleReads = () => {
        for (const read of reads) read.frame ??= sample();
      };
      const deliverReads = async (label: string, expected: PrivateCallV1 | null) => {
        while (reads.length > 0) {
          const [read] = reads.splice(random(reads.length), 1);
          if (read?.frame === undefined) throw new Error('Current read must sample before delivery');
          const { frame } = read;
          await step(label, () => { read.response.resolve(frame); }, expected);
        }
      };
      const invite = deferred<CallReply>();
      api.invite.mockReturnValueOnce(invite.promise);

      try {
        if (scenario === 0) {
          // Blocker 1. An idle initial snapshot is followed by a new ID. If the
          // client asks for confirmation, it samples this ring, never the next one.
          open();
          await initial(null);
          commit(ring);
          await sendQueued(ring);
          if (random(2) === 0) {
            commit(endedRing);
            if (random(2) === 0) await sendQueued(null);
            commit(secondRing);
            await sendQueued(secondRing);
            await deliverReads('A response after B rang', secondRing);
            await step('settled without reconnect', () => {}, secondRing);
          } else {
            commit(answered);
            if (random(2) === 0) await sendQueued(answered);
            commit(connected);
            await sendQueued(connected);
            await deliverReads('ring response after acceptance', connected);
            await step('settled without reconnect', () => {}, connected);
          }
        } else if (scenario === 1) {
          // Blocker 2. The delayed invite reply asks about an omitted known
          // call. Vary the GET sample against the next socket's opening sample.
          open();
          await initial(null);
          let command: Promise<void> | undefined;
          await step('send invite', () => { command = controller.invite(conversationId); commit(ring); }, null, true);
          await disconnect();
          open();
          await initial(ring);
          await disconnect();
          visible = false;
          open();
          await initial(null, true);
          visible = true;
          delaySample = random(2) === 0;
          await step('deliver invite reply', async () => { invite.resolve(ok({ call: ring })); await command; }, null);
          check('known omitted ID needs confirmation', () => { expect(reads).toHaveLength(1); });
          await disconnect();
          if (delaySample) open();
          const later = random(2) === 0 ? 0 : 1;
          time += later;
          if (!delaySample) open();
          sampleReads();
          if (random(4) === 0) await deliverReads('ring GET before reconnect snapshot', ring);
          await initial(ring);
          commit(answered);
          if (random(2) === 0) await sendQueued(answered);
          commit(connected);
          await sendQueued(connected);
          await deliverReads('old ring sample after active state', connected);
          await step('settled at the active revision', () => {}, connected);
        } else if (scenario === 2) {
          if (role === 'caller') {
            // An initial socket sample can be delivered after an HTTP reply
            // revealed a call that did not exist when that socket opened.
            open();
            let command: Promise<void> | undefined;
            await step('send invite before snapshot delivery', () => { command = controller.invite(conversationId); commit(ring); }, null, true);
            await step('invite reply before initial snapshot', async () => { invite.resolve(ok({ call: ring })); await command; }, ring);
            await initial(ring);
            await sendQueued(ring);
            await step('settled with the new call', () => {}, ring);
          } else {
            // A current read can sample idle before a different ID first appears.
            commit(ring);
            open();
            await initial(ring);
            await disconnect();
            visible = false;
            open();
            await initial(null);
            visible = true;
            delaySample = true;
            commit(answered);
            await sendQueued(null);
            check('omitted call asks for a current read', () => { expect(reads).toHaveLength(1); });
            commit(project(ended));
            sampleReads();
            commit(secondRing);
            await sendQueued(secondRing);
            await deliverReads('idle response after a new ring', secondRing);
            await step('settled with the new call', () => {}, secondRing);
          }
        } else {
          commit(ring);
          open();
          await initial(ring);
          const finish = [cancelled, declined, missed, ended][random(4)] ?? ended;
          if (finish === ended) {
            const response = deferred<CallReply>();
            let command: Promise<void> | undefined;
            if (role === 'callee' && selected) {
              api.action.mockReturnValueOnce(response.promise);
              await step('send answer', () => { command = controller.act(ring, 'accept'); }, ring, true);
            }
            commit(answered);
            if (random(2) === 0) await sendQueued(answered, { pending: command !== undefined });
            if (command !== undefined && random(2) === 0) {
              await step('answer reply before active', async () => { response.resolve(ok({ call: answered })); await command; }, answered);
              command = undefined;
            }
            commit(connected);
            await sendQueued(connected, { pending: command !== undefined });
            commit(project(finish));
            await sendQueued(null);
            if (command !== undefined) {
              await step('answer reply after end', async () => { response.resolve(ok({ call: answered })); await command; }, null);
            }
          } else {
            const terminal = project(finish);
            commit(terminal);
            const loseTail = role === 'callee' && random(2) === 0;
            await sendQueued(null, { hintOnly: loseTail });
            if (loseTail) {
              await disconnect();
              if (recover !== undefined && random(2) === 0) {
                const response = recover();
                await step('recovery GET after the lost full state', () => { emit(response); }, null);
              } else {
                open();
                await initial(null);
              }
            }
          }
          await step('settled after the call ended', () => {}, null);
          check('missed history projection', () => {
            expect(container.querySelector('[aria-label="Missed calls"]') !== null).toBe(finish === missed && role === 'callee');
          });
        }
        check('all requested reads were delivered', () => { expect(reads).toHaveLength(0); });
      } catch (error) {
        errors.push(String(error));
      } finally {
        unmount();
      }
      if (errors.length > 0) failures.push({ seed, scenario, errors });
    }
    const counts = Array.from({ length: 4 }, (_, scenario) => failures.filter((failure) => failure.scenario === scenario).length);
    const examples = counts.flatMap((_, scenario) => failures.find((failure) => failure.scenario === scenario) ?? []);
    expect(failures, `${String(failures.length)} failed seeds by scenario [${counts.join(', ')}]
${JSON.stringify(examples, null, 2)}`)
      .toHaveLength(0);
  }, 30_000);

  it('confirms a previously seen ring after an idle snapshot and keeps a missed call in the DM history', async () => {
    const { api, emit } = fakeAPI();
    render(
      <PrivateCallProvider scope={callee} options={{ api }} channelVoice={noVoice}>
        <PrivateCallBanner />
        <DMCallControls conversationId={conversationId} />
      </PrivateCallProvider>,
    );
    emit({ scope: callee, frame: ringing });
    expect(button('Answer').disabled).toBe(false);
    emit({ scope: callee, frame: { ...idle, taken_at: '2026-11-19T10:00:01.000Z' } });
    // Clear the generic outcome for the earlier ring before a different missed call.
    click('Dismiss');
    emit({ scope: callee, frame: ringing });
    expect(screen.queryByRole('button', { name: 'Answer' })).toBeNull();
    expect(api.current).toHaveBeenCalledOnce();

    const fresh = { ...missed, id: 'new-attempt', created_at: '2026-11-19T10:01:00.000Z', ended_at: '2026-11-19T10:01:40.000Z' };
    emit({ scope: callee, frame: { ...active, call: fresh } });
    expect(await screen.findByRole('list', { name: 'Missed calls' })).toBeDefined();
    expect(screen.queryByRole('button', { name: 'Answer' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Dismiss' })).toBeNull();
    emit({ scope: callee, frame: { ...active, call: fresh } });
    expect(within(screen.getByRole('list', { name: 'Missed calls' })).getAllByRole('listitem')).toHaveLength(1);
    await act(async () => {});
  });

  it('rejects foreign events and ignores completions after permission loss or a scope change', async () => {
    const { api, emit, subscribers } = fakeAPI();
    const reply = deferred<CallReply>();
    api.action.mockReturnValue(reply.promise);
    const { rerender } = render(controls(api));

    emit({ scope: { ...callee, origin: 'https://other.example.test' }, frame: ringing });
    emit({ scope: caller, frame: ringing });
    emit({ scope: callee, frame: { ...ringing, call: { ...ringing.call, callee_id: 99 } } });
    expect(screen.queryByRole('button', { name: 'Answer' })).toBeNull();
    emit({ scope: callee, frame: ringing });
    click('Answer');
    emit({ scope: callee, accessLost: true });
    expect(screen.queryByRole('region', { name: 'Private call' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Call' })).toBeNull();

    const next = { ...callee, origin: 'https://other.example.test' };
    rerender(controls(api, next));
    await act(async () => { reply.resolve(ok(accepted)); await reply.promise; });
    act(() => { subscribers[0]?.({ scope: next, frame: ringing }); });
    expect(screen.queryByRole('button', { name: 'Answer' })).toBeNull();
    expect(button('Call')).toBeDefined();
    expect(api.session).not.toHaveBeenCalled();
  });

  it.each([
    { revision: 3 },
    { identity: 'p99' },
    { call_id: 'another-attempt' },
    { expires_at: '2000-01-01T00:00:00.000Z' },
  ])('rejects a grant with a mismatched binding (%o)', async (change) => {
    const { api, emit } = fakeAPI();
    const connect = vi.fn<PrivateCallMedia['connect']>().mockResolvedValue(undefined);
    api.session.mockResolvedValue({ ...validGrant(), ...change });
    render(controls(api, callee, { connect }));
    emit({ scope: callee, frame: ringing });
    click('Answer');
    fireEvent.click(await screen.findByRole('button', { name: 'Join call' }));
    await screen.findByRole('alert');
    expect(screen.getByRole('alert').textContent).toBe('Could not join call audio. Try again.');
    expect(connect).not.toHaveBeenCalled();
  });

  it('recovers from denied capture and aborts joined audio when call access is lost', async () => {
    const { api, emit } = fakeAPI();
    const connect = vi.fn<PrivateCallMedia['connect']>()
      .mockRejectedValueOnce(new DOMException('Permission denied', 'NotAllowedError'))
      .mockResolvedValueOnce(undefined);
    render(controls(api, callee, { connect }));
    emit({ scope: callee, frame: ringing });
    click('Answer');
    fireEvent.click(await screen.findByRole('button', { name: 'Join call' }));
    await screen.findByRole('alert');
    expect(connect.mock.calls[0]?.[2].aborted).toBe(true);
    click('Join call');
    await waitFor(() => { expect(screen.queryByRole('button', { name: 'Joining…' })).toBeNull(); });
    const signal = connect.mock.calls[1]?.[2];
    expect(signal?.aborted).toBe(false);
    emit({ scope: callee, accessLost: true });
    expect(signal?.aborted).toBe(true);
    expect(screen.queryByRole('button', { name: 'Hang up' })).toBeNull();
  });

  it('releases Join when a session request stalls', async () => {
    const { api, emit } = fakeAPI();
    const connect = vi.fn<PrivateCallMedia['connect']>();
    api.session.mockReturnValueOnce(deferred<ReturnType<typeof validGrant>>().promise);
    render(controls(api, callee, { connect }));
    emit({ scope: callee, frame: ringing });
    click('Answer');
    await screen.findByRole('button', { name: 'Join call' });
    vi.useFakeTimers();
    try {
      click('Join call');
      expect(button('Joining…')).toBeDefined();
      await act(async () => { await vi.advanceTimersByTimeAsync(10_000); });
      expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Join call' }).disabled).toBe(false);
      expect(screen.getByRole('alert').textContent).toBe('Could not join call audio. Try again.');
      expect(api.session.mock.calls[0]?.[2].aborted).toBe(true);
      expect(connect).not.toHaveBeenCalled();
    } finally {
      vi.useRealTimers();
    }
  });

  it('never forwards a late grant after a revision advance or revoked entitlement', async () => {
    const { api, emit } = fakeAPI();
    const connect = vi.fn<PrivateCallMedia['connect']>().mockResolvedValue(undefined);
    const grant = deferred<ReturnType<typeof validGrant>>();
    api.session.mockReturnValueOnce(grant.promise);
    render(controls(api, callee, { connect }));
    emit({ scope: callee, frame: ringing });
    click('Answer');
    fireEvent.click(await screen.findByRole('button', { name: 'Join call' }));
    emit({ scope: callee, frame: active });
    expect(button('Join call').disabled).toBe(false);
    expect(api.session.mock.calls[0]?.[2].aborted).toBe(true);
    await act(async () => { grant.resolve(validGrant()); await grant.promise; });
    expect(connect).not.toHaveBeenCalled();

    const revokedGrant = deferred<ReturnType<typeof validGrant>>();
    api.session.mockReturnValueOnce(revokedGrant.promise);
    click('Join call');
    emit({ scope: callee, accessLost: true });
    await act(async () => { revokedGrant.resolve({ ...validGrant(), revision: 3 }); await revokedGrant.promise; });
    expect(connect).not.toHaveBeenCalled();
    expect(api.session.mock.calls[1]?.[2].aborted).toBe(true);
  });
});
