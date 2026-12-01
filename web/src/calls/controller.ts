import { newClientNonce } from '../api';
import { withRequestDeadline } from '../requestDeadline';
import { privateCallSessionV1, type PrivateCallV1 } from '../schema/generated';
import type { CallAlert } from './alerts';
import type { CallAction, CallEvent, CallReply, CallScope, NativeCallTarget, NativePrivateCallMedia, PrivateCallAPI, PrivateCallMedia } from './api';

export function live(call: PrivateCallV1): boolean {
  return call.state === 'ringing' || joinable(call);
}

function joinable(call: PrivateCallV1): boolean {
  return call.state === 'accepted' || call.state === 'active';
}

export function incoming(call: PrivateCallV1 | null): boolean {
  return call?.state === 'ringing' && call.role === 'callee';
}

function sameRevision(left: PrivateCallV1 | null, right: PrivateCallV1 | null): boolean {
  return left?.id === right?.id && left?.revision === right?.revision;
}

interface View {
  readonly current: PrivateCallV1 | null;
  readonly finished: readonly PrivateCallV1[];
  readonly notice: PrivateCallV1 | null;
  readonly available: boolean;
  readonly reconnecting: boolean;
  readonly pending: ReadonlySet<string | number>;
  readonly unavailableFor: number | null;
  readonly media: 'idle' | 'joining' | 'joined';
  readonly problems: ReadonlyMap<string | number, string>;
}

const idle: View = { current: null, finished: [], notice: null, available: false, reconnecting: false, pending: new Set(), unavailableFor: null, media: 'idle', problems: new Map() };

interface NativeCapture {
  readonly target: NativeCallTarget;
  readonly abort: AbortController;
  start?: (call: string) => Promise<void>;
  call?: string;
}

interface NativeArm {
  readonly target: NativeCallTarget;
  readonly permit: string;
}

export class PrivateCalls {
  private view = idle;
  private readonly listeners = new Set<() => void>();
  private readonly calls = new Map<string, PrivateCallV1>();
  private readonly stopped = new Map<string, number>();
  private readonly retired = new Set<string>();
  private readonly openConversations = new Set<number>();
  private binding: AbortController | undefined;
  private capture: AbortController | undefined;
  private nativeCapture: NativeCapture | undefined;
  private closeAlert: (() => void) | undefined;
  private snapshotAt = -Infinity;

  constructor(
    private readonly scope: CallScope,
    private readonly api: PrivateCallAPI,
    private readonly media: PrivateCallMedia | NativePrivateCallMedia | undefined,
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
    this.stopCapture();
    this.closeAlert?.();
    this.closeAlert = undefined;
    this.snapshotAt = -Infinity;
    this.calls.clear();
    this.stopped.clear();
    this.retired.clear();
    this.update(idle);
  }

  private problemsWith(key: string | number, message?: string): Map<string | number, string> {
    const problems = new Map(this.view.problems);
    if (message === undefined) problems.delete(key);
    else problems.set(key, message);
    return problems;
  }

  private stopCapture(): void {
    const capture = this.capture;
    const native = this.nativeCapture;
    this.capture = undefined;
    this.nativeCapture = undefined;
    capture?.abort();
    native?.abort.abort();
  }

  private releaseNative(intent: NativeCapture): void {
    if (this.nativeCapture !== intent) return;
    this.stopCapture();
    if (this.view.media !== 'idle') this.update({ media: 'idle' });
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
    if (this.nativeCapture !== undefined) {
      const intent = this.nativeCapture;
      // A stop-ringing hint can precede the accepted state from the same
      // Answer. Keep its intent until the authoritative state arrives.
      if (call === null ? this.capture === intent.abort
        : !this.matchesNative(intent, call) || (joinable(call) && !call.selected_here)) this.stopCapture();
      else if (call !== null) intent.call = call.id;
    } else if (previous?.id !== call?.id || call?.selected_here !== true || (revisionChanged && this.view.media === 'joining')) {
      this.stopCapture();
    }
    const problems = new Map(this.view.problems);
    if (revisionChanged && previous !== null) problems.delete(previous.id);
    if (call !== null) problems.delete(call.conversation_id);
    this.update({
      current: call,
      media: this.capture === undefined ? 'idle' : this.view.media,
      problems,
    });
    this.startNative();
  }

  private matchesNative(intent: NativeCapture, call: PrivateCallV1): boolean {
    const { target } = intent;
    return intent.call === undefined
      ? 'call' in target ? target.call === call.id : call.role === 'caller' && target.conversation === call.conversation_id
      : intent.call === call.id;
  }

  private async armNative(media: NativePrivateCallMedia, intent: NativeCapture, permit: string): Promise<void> {
    this.stopCapture();
    this.nativeCapture = intent;
    intent.start = await media.arm(intent.target, permit, intent.abort.signal);
    intent.abort.signal.throwIfAborted();
    this.startNative();
  }

  private startNative(): void {
    const intent = this.nativeCapture;
    const call = this.view.current;
    if (intent?.start === undefined || this.capture !== undefined || call === null ||
      !joinable(call) || !call.selected_here || !this.matchesNative(intent, call)) return;
    intent.call = call.id;
    this.capture = intent.abort;
    this.update({ media: 'joining', problems: this.problemsWith(call.id) });
    void intent.start(call.id).then(() => {
      if (!intent.abort.signal.aborted) this.update({ media: 'joined' });
    }, () => {
      if (intent.abort.signal.aborted) return;
      this.stopCapture();
      this.update({ media: 'idle', problems: this.problemsWith(call.id, 'Could not join call audio. Try again.') });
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
      const intent = this.nativeCapture;
      if (intent !== undefined && (intent.call !== undefined || 'call' in intent.target || source !== 'history') &&
        this.matchesNative(intent, call)) this.stopCapture();
      if (current?.id === call.id) this.setCurrent(null);
      const lastNotice = this.view.notice;
      // The caller can receive a terminal outcome before seeing the ring.
      const showNotice = (previous !== undefined || (source !== 'history' && call.role === 'caller')) &&
        (lastNotice === null || Date.parse(call.created_at) >= Date.parse(lastNotice.created_at));
      // The caller can see that ringing went unanswered. Only the callee
      // gets a missed-call history entry.
      const callerMissed = call.state === 'missed' && call.role === 'caller';
      this.update({
        ...(showNotice ? { notice: call } : {}),
        ...(callerMissed || call.state === 'unavailable' ? {} : { finished: [call, ...this.view.finished] }),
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
      if (this.view.media === 'joining' && this.nativeCapture === undefined) this.stopCapture();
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
          const intent = this.nativeCapture;
          if (intent !== undefined && this.matchesNative(intent, call)) this.releaseNative(intent);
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
    if (this.view.current !== null || this.view.reconnecting) return;
    const request = { action_id: newClientNonce() };
    await this.request(conversation, null, async (signal) => {
      const reply = await this.api.invite(this.scope, conversation, request, signal);
      // A lost response can be retried within this gesture's original deadline.
      // Every new Call click starts with a fresh ID.
      if (reply.kind === 'no-reply' && !signal.aborted) return this.api.invite(this.scope, conversation, request, signal);
      return reply;
    }, { target: { conversation }, permit: request.action_id });
  }

  async act(call: PrivateCallV1, action: CallAction, leaveVoice?: () => Promise<void>): Promise<void> {
    if (!this.isCurrent(call) || this.view.pending.has(call.id)) return;
    const ringing = call.state === 'ringing';
    const allowed = action === 'hangup' ? joinable(call) : ringing && (
      action === 'cancel' ? call.role === 'caller' : call.role === 'callee'
    );
    if (!allowed) return;

    const request = { action_id: newClientNonce(), revision: call.revision };
    // Withdraw local audio intent before signaling. A racing Accept can
    // still update the view, and the person can explicitly Join if needed.
    if (action !== 'accept') {
      this.stopCapture();
      if (this.view.media !== 'idle') this.update({ media: 'idle' });
    }
    const arm = action === 'accept' && this.media !== undefined && 'arm' in this.media ? {
      target: { call: call.id, answer: true, leaveChannel: leaveVoice !== undefined }, permit: request.action_id,
    } : undefined;
    await this.request(call.conversation_id, call.id, async (signal) => {
      if (arm === undefined && leaveVoice !== undefined) await leaveVoice();
      // The server checks the targeted revision even if the stream is reconnecting.
      if (signal.aborted) return undefined;
      return this.api.action(this.scope, call.id, action, request, signal);
    }, arm);
  }

  private async request(
    conversation: number,
    target: string | null,
    send: (signal: AbortSignal) => Promise<CallReply | undefined>,
    arm?: NativeArm,
  ): Promise<void> {
    const signal = this.binding?.signal;
    const key = target ?? conversation;
    if (signal === undefined || this.view.pending.has(key)) return;
    // Call actions lock their call ID, and invites lock their DM. Server
    // state may change during the request without changing either lock.
    this.update({
      pending: new Set([...this.view.pending, key]),
      problems: this.problemsWith(key),
      unavailableFor: this.view.unavailableFor === conversation ? null : this.view.unavailableFor,
    });
    let intent: NativeCapture | undefined;
    const release = () => { if (intent !== undefined) this.releaseNative(intent); };
    try {
      const reply = await withRequestDeadline(async (requestSignal) => {
        const { media } = this;
        if (arm === undefined || media === undefined || !('arm' in media)) return send(requestSignal);
        intent = { target: arm.target, abort: new AbortController() };
        // Keep the deadline attached through the write and response body.
        requestSignal.addEventListener('abort', release, { once: true });
        try {
          await this.armNative(media, intent, arm.permit);
          intent.abort.signal.throwIfAborted();
          return await send(requestSignal);
        } finally {
          requestSignal.removeEventListener('abort', release);
        }
      }, undefined, signal);
      if (signal.aborted) return;
      // Apply a conflict's state only after releasing the gesture. A
      // successful outgoing ring keeps its permit while it awaits an answer.
      if (reply?.kind !== 'ok') release();
      if (reply === undefined || reply.kind === 'failed' || reply.kind === 'no-reply') throw new Error('Call request failed');
      if (reply.kind === 'access-lost') {
        this.clear();
        return;
      }
      if (reply.kind === 'unavailable') {
        this.update({ unavailableFor: conversation });
        return;
      }

      const call = reply.value.call;
      if (call.conversation_id !== conversation || (target !== null && call.id !== target) || !this.belongs(call)) {
        throw new Error('Call response did not match the request');
      }
      if (intent !== undefined && (!this.matchesNative(intent, call) || !call.selected_here ||
        !(joinable(call) || (target === null && call.state === 'ringing')))) release();
      this.record(call, 'reply');
    } catch {
      release();
      const current = this.view.current;
      if (!signal.aborted && (target === null ? current?.conversation_id !== conversation : current?.id === target)) {
        this.update({ problems: this.problemsWith(key, 'Could not complete the call action. Try again.') });
      }
    } finally {
      if (!signal.aborted) {
        const pending = new Set(this.view.pending);
        pending.delete(key);
        this.update({ pending });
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
    if (media === undefined || binding === undefined ||
      !this.isCurrent(call) || !joinable(call) || !call.selected_here || this.capture !== undefined || this.view.pending.has(call.id)) return;

    if ('arm' in media) {
      this.update({ media: 'joining', problems: this.problemsWith(call.id) });
      const target = { call: call.id, answer: false, leaveChannel: leaveVoice !== undefined };
      const intent: NativeCapture = { target, abort: new AbortController() };
      try {
        await this.armNative(media, intent, newClientNonce());
      } catch {
        if (this.nativeCapture === intent) {
          this.stopCapture();
          this.update({ media: 'idle', problems: this.problemsWith(call.id, 'Could not join call audio. Try again.') });
        }
      }
      return;
    }
    if (session === undefined) return;

    const capture = new AbortController();
    this.capture = capture;
    this.update({ media: 'joining', problems: this.problemsWith(call.id) });
    const stillBound = () => !binding.signal.aborted && !capture.signal.aborted &&
      this.isCurrent(call) && this.view.current?.selected_here === true && !this.view.pending.has(call.id) && !channelVoiceBusy();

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
      if (!capture.signal.aborted) this.update({ problems: this.problemsWith(call.id, 'Could not join call audio. Try again.') });
    } finally {
      if (this.capture === capture && this.view.media !== 'joined') {
        this.stopCapture();
        this.update({ media: 'idle' });
      }
    }
  }
}
