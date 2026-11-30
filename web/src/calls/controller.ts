import { newClientNonce } from '../api';
import { withRequestDeadline } from '../requestDeadline';
import { privateCallSessionV1, type PrivateCallV1 } from '../schema/generated';
import type { CallAlert } from './alerts';
import type { CallAction, CallEvent, CallReply, CallScope, PrivateCallAPI, PrivateCallMedia } from './api';

export function live(call: PrivateCallV1): boolean {
  return call.state === 'ringing' || joinable(call);
}

function joinable(call: PrivateCallV1): boolean {
  return call.state === 'accepted' || call.state === 'active';
}

export function incoming(call: PrivateCallV1 | null): boolean {
  return call?.state === 'ringing' && call.role === 'callee';
}

type CallRevision = Pick<PrivateCallV1, 'id' | 'revision'>;

function sameRevision(left: CallRevision | null, right: CallRevision | null): boolean {
  return left?.id === right?.id && left?.revision === right?.revision;
}

interface View {
  readonly current: PrivateCallV1 | null;
  readonly finished: readonly PrivateCallV1[];
  readonly notice: PrivateCallV1 | null;
  readonly available: boolean;
  readonly reconnecting: boolean;
  readonly pending: boolean;
  readonly unavailableFor: number | null;
  readonly media: 'idle' | 'joining' | 'joined';
  readonly problem: string | null;
}

const idle: View = { current: null, finished: [], notice: null, available: false, reconnecting: false, pending: false, unavailableFor: null, media: 'idle', problem: null };

export class PrivateCalls {
  private view = idle;
  private readonly listeners = new Set<() => void>();
  private readonly calls = new Map<string, PrivateCallV1>();
  private readonly stopped = new Map<string, number>();
  private readonly retired = new Set<string>();
  private readonly seenCallIds = new Set<string>();
  private readonly openConversations = new Set<number>();
  private binding: AbortController | undefined;
  private command: { conversation: number; target: CallRevision | null; controller: AbortController } | undefined;
  private capture: AbortController | undefined;
  private closeAlert: (() => void) | undefined;
  private snapshotAt = -Infinity;

  constructor(
    private readonly scope: CallScope,
    private readonly api: PrivateCallAPI,
    private readonly media: PrivateCallMedia | undefined,
    private readonly alert: CallAlert,
  ) {}

  snapshot = (): View => this.view;
  audioBusy = (): boolean => this.capture !== undefined;
  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => { this.listeners.delete(listener); };
  };

  private update(update: Partial<View>): void {
    this.view = { ...this.view, ...update };
    for (const listener of this.listeners) listener();
  }

  start(): () => void {
    const binding = new AbortController();
    this.binding = binding;
    this.update({ available: true });
    this.api.subscribe(this.scope, (event) => {
      if (!binding.signal.aborted) this.receive(event);
    }, binding.signal);
    return () => { this.clear(); };
  }

  private clear(): void {
    this.binding?.abort();
    this.binding = undefined;
    this.cancelCommand();
    this.stopCapture();
    this.closeAlert?.();
    this.closeAlert = undefined;
    this.snapshotAt = -Infinity;
    this.calls.clear();
    this.stopped.clear();
    this.retired.clear();
    this.seenCallIds.clear();
    this.update(idle);
  }

  private cancelCommand(): void {
    const command = this.command;
    this.command = undefined;
    command?.controller.abort();
  }

  private retireCommandFor(frame: CallRevision, conversation?: number): boolean {
    const seen = this.seenCallIds.has(frame.id);
    this.seenCallIds.add(frame.id);
    const command = this.command;
    if (command === undefined) return false;
    // An unbound invite can only match a newly seen attempt in its DM. Once
    // bound, only a higher revision of that attempt supersedes the action.
    if (command.target === null) {
      if (seen || conversation !== command.conversation) return false;
      command.target = frame;
    } else if (frame.id !== command.target.id || frame.revision <= command.target.revision) {
      return false;
    }
    this.cancelCommand();
    this.update({ pending: false });
    return true;
  }

  private stopCapture(): void {
    this.capture?.abort();
    this.capture = undefined;
  }

  private setCurrent(call: PrivateCallV1 | null): void {
    const previous = this.view.current;
    const revisionChanged = !sameRevision(previous, call);
    if (previous?.id !== call?.id || !incoming(call)) {
      this.closeAlert?.();
      this.closeAlert = undefined;
    }
    // Audio startup uses a revision-bound grant. Joined audio stays connected
    // as the same selected call advances from accepted to active.
    if (previous?.id !== call?.id || call?.selected_here !== true || (revisionChanged && this.view.media === 'joining')) {
      this.stopCapture();
    }
    this.update({
      current: call,
      pending: this.command !== undefined,
      media: this.capture === undefined ? 'idle' : this.view.media,
      problem: revisionChanged ? null : this.view.problem,
    });
  }

  private belongs(call: PrivateCallV1): boolean {
    return (call.role === 'caller' ? call.caller_id : call.callee_id) === this.scope.account &&
      call.caller_id !== call.callee_id;
  }

  private record(call: PrivateCallV1, source: 'stream' | 'snapshot' | 'reply' | 'history'): void {
    if (!this.belongs(call)) return;
    const previous = this.calls.get(call.id);
    if (previous !== undefined && (previous.conversation_id !== call.conversation_id || previous.caller_id !== call.caller_id ||
      previous.callee_id !== call.callee_id || previous.role !== call.role)) return;
    // Match frames even when the revision is already reflected in the view.
    let retiredCommand = false;
    if (source === 'stream' || source === 'snapshot') {
      retiredCommand = this.retireCommandFor(call, call.conversation_id);
    } else {
      // Remember attempts learned through replies or history, including calls
      // that ended before their stream frames reached this controller.
      this.seenCallIds.add(call.id);
    }
    if (previous !== undefined && (previous.revision >= call.revision || !live(previous))) return;
    if (call.revision < (this.stopped.get(call.id) ?? 0)) return;

    const current = this.view.current;
    if (live(call)) {
      if (this.retired.has(call.id)) return;
      if (previous === undefined && source !== 'snapshot' && Date.parse(call.created_at) < this.snapshotAt) return;
      if (current !== null && current.id !== call.id) {
        if (Date.parse(call.created_at) < Date.parse(current.created_at)) return;
        this.retired.add(current.id);
      }
      this.calls.set(call.id, call);
      this.setCurrent(call);
      if (source === 'stream' && incoming(call) && previous === undefined) this.closeAlert = this.alert(this.scope);
    } else {
      this.calls.set(call.id, call);
      if (current?.id === call.id) this.setCurrent(null);
      const lastNotice = this.view.notice;
      // A terminal frame can be the first confirmation of a pending invite.
      const showNotice = (retiredCommand || previous !== undefined || source === 'reply') &&
        (lastNotice === null || Date.parse(call.created_at) >= Date.parse(lastNotice.created_at));
      // The caller can see that ringing went unanswered. Only the callee
      // gets a missed-call history entry.
      const callerMissed = call.state === 'missed' && call.role === 'caller';
      this.update({
        ...(showNotice ? { notice: call } : {}),
        ...(callerMissed ? {} : { finished: [call, ...this.view.finished] }),
      });
    }
  }

  private receive(event: CallEvent): void {
    if (event.scope.origin !== this.scope.origin || event.scope.account !== this.scope.account) return;
    if ('accessLost' in event) {
      this.clear();
      return;
    }
    if ('disconnected' in event) {
      this.closeAlert?.();
      this.closeAlert = undefined;
      // The request keeps its original deadline while the stream recovers.
      if (this.view.media === 'joining') this.stopCapture();
      this.update({ reconnecting: true, media: this.capture === undefined ? 'idle' : this.view.media });
      return;
    }
    const { frame } = event;
    switch (frame.schema) {
      case 'conch.private_call_ringing.v1':
      case 'conch.private_call_state.v1':
        this.record(frame.call, 'stream');
        break;
      case 'conch.private_call_stop_ringing.v1': {
        this.retireCommandFor({ id: frame.call_id, revision: frame.revision });
        if (frame.revision <= (this.stopped.get(frame.call_id) ?? 0)) return;
        this.stopped.set(frame.call_id, frame.revision);
        const call = this.view.current;
        if (incoming(call) && call?.id === frame.call_id && call.revision < frame.revision) this.setCurrent(null);
        break;
      }
      case 'conch.private_call_snapshot.v1': {
        if (frame.call !== undefined && (!this.belongs(frame.call) || !live(frame.call))) return;
        const takenAt = Date.parse(frame.taken_at);
        if (takenAt < this.snapshotAt) return;
        // Refresh an open DM even if this tab never saw the ring. Include
        // both the recovery read and the socket snapshot, which can arrive later.
        const reconcile = new Set(this.view.reconnecting || this.snapshotAt !== -Infinity ? this.openConversations : []);
        this.snapshotAt = takenAt;
        if (this.view.reconnecting) this.update({ reconnecting: false });
        const current = this.view.current;
        // A reconnect snapshot can account for a terminal transition this
        // tab missed, even if a stop-ringing hint already cleared the UI.
        for (const call of this.calls.values()) {
          if (!live(call) || call.id === frame.call?.id || this.retired.has(call.id) || Date.parse(call.created_at) > takenAt) continue;
          this.retired.add(call.id);
          if (this.view.current?.id === call.id) this.setCurrent(null);
          reconcile.add(call.conversation_id);
        }
        for (const conversation of reconcile) void this.loadHistory(conversation);
        if (frame.call !== undefined && (current === null || current.id === frame.call.id || Date.parse(current.created_at) <= takenAt)) {
          this.record(frame.call, 'snapshot');
        }
        break;
      }
    }
  }

  watchHistory(conversation: number): () => void {
    this.openConversations.add(conversation);
    void this.loadHistory(conversation);
    return () => { this.openConversations.delete(conversation); };
  }

  async loadHistory(conversation: number): Promise<void> {
    const signal = this.binding?.signal;
    if (signal === undefined) return;
    try {
      const page = await withRequestDeadline(
        (requestSignal) => this.api.history(this.scope, conversation, requestSignal), undefined, signal,
      );
      if (signal.aborted || page === undefined) return;
      if (page === null) {
        this.clear();
        return;
      }
      for (const call of page.calls) {
        if (call.conversation_id === conversation && !live(call) && call.state !== 'unavailable') this.record(call, 'history');
      }
    } catch {
      // History is supplementary. The current call remains actionable.
    }
  }

  async invite(conversation: number): Promise<void> {
    if (this.binding === undefined || this.view.current !== null || this.view.pending || this.view.reconnecting) return;
    const request = { action_id: newClientNonce() };
    await this.request(conversation, null, async (signal) => {
      const reply = await this.api.invite(this.scope, conversation, request, signal);
      // A lost response can be retried within this gesture's original deadline.
      // Every new Call click starts with a fresh ID.
      if (reply.kind === 'no-reply' && !signal.aborted) return this.api.invite(this.scope, conversation, request, signal);
      return reply;
    });
  }

  async act(call: PrivateCallV1, action: CallAction, leaveVoice?: () => Promise<void>): Promise<void> {
    if (!this.isCurrent(call)) return;
    const ringing = call.state === 'ringing';
    const allowed = action === 'hangup' ? joinable(call) : ringing && (
      action === 'cancel' ? call.role === 'caller' : call.role === 'callee'
    );
    if (!allowed) return;

    const request = { action_id: newClientNonce(), revision: call.revision };
    if (action === 'hangup' && this.view.media === 'joining') {
      this.stopCapture();
      this.update({ media: 'idle' });
    }
    await this.request(call.conversation_id, call, async (signal) => {
      if (leaveVoice !== undefined) await leaveVoice();
      // The server checks the targeted revision even if the stream is reconnecting.
      if (signal.aborted) return undefined;
      return this.api.action(this.scope, call.id, action, request, signal);
    });
  }

  private async request(
    conversation: number,
    target: CallRevision | null,
    send: (signal: AbortSignal) => Promise<CallReply | undefined>,
  ): Promise<void> {
    if (this.binding === undefined || this.command !== undefined) return;
    const command = { conversation, target, controller: new AbortController() };
    this.command = command;
    const { signal } = command.controller;
    this.update({ pending: true, problem: null, unavailableFor: null });
    try {
      const reply = await withRequestDeadline(send, { kind: 'failed' }, signal);
      if (signal.aborted || reply === undefined) return;
      if (reply.kind === 'access-lost') {
        this.clear();
        return;
      }
      if (reply.kind === 'failed' || reply.kind === 'no-reply') throw new Error('Call request failed');
      if (reply.kind === 'unavailable') {
        this.update({ unavailableFor: conversation });
        return;
      }

      const call = reply.value.call;
      if (!this.belongs(call) || call.conversation_id !== conversation || (command.target !== null && call.id !== command.target.id)) {
        throw new Error('Call response did not match the request');
      }
      command.target ??= call;
      if (call.state === 'unavailable') {
        this.seenCallIds.add(call.id);
        this.update({ unavailableFor: conversation });
        return;
      }
      this.record(call, 'reply');
    } catch {
      if (!signal.aborted) this.update({ problem: 'Could not complete the call action. Try again.' });
    } finally {
      if (this.command === command) {
        this.command = undefined;
        this.update({ pending: false });
      }
    }
  }

  private isCurrent(call: PrivateCallV1): boolean {
    return !this.view.reconnecting && sameRevision(this.view.current, call);
  }

  async join(call: PrivateCallV1, channelVoiceBusy: () => boolean, leaveVoice?: () => Promise<void>): Promise<void> {
    const { media, api } = this;
    const session = api.session?.bind(api);
    const binding = this.binding;
    if (media === undefined || session === undefined || binding === undefined ||
      !this.isCurrent(call) || !joinable(call) || !call.selected_here || this.capture !== undefined || this.view.pending) return;

    const capture = new AbortController();
    this.capture = capture;
    this.update({ media: 'joining', problem: null });
    const stillBound = () => !binding.signal.aborted && !capture.signal.aborted &&
      this.isCurrent(call) && this.view.current?.selected_here === true && !this.view.pending && !channelVoiceBusy();

    try {
      if (leaveVoice !== undefined) await leaveVoice();
      if (!stillBound()) return;
      const grant = await withRequestDeadline(
        (signal) => session(this.scope, call.id, signal), undefined, capture.signal,
      );
      if (!stillBound()) return;
      if (grant === undefined || privateCallSessionV1(grant).length !== 0 || grant.call_id !== call.id ||
        grant.revision !== call.revision || grant.identity !== `p${String(this.scope.account)}` ||
        Date.parse(grant.expires_at) <= Date.now()) throw new Error('Call session binding changed');
      await media.connect(this.scope, grant, capture.signal);
      if (!capture.signal.aborted) this.update({ media: 'joined' });
    } catch {
      if (!capture.signal.aborted) this.update({ problem: 'Could not join call audio. Try again.' });
    } finally {
      if (this.capture === capture && this.view.media !== 'joined') {
        this.stopCapture();
        this.update({ media: 'idle' });
      }
    }
  }
}
