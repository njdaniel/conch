import { newClientNonce } from '../api';
import { withRequestDeadline } from '../requestDeadline';
import {
  privateCallSessionV1,
  type PrivateCallSnapshotV1, type PrivateCallStopRingingV1, type PrivateCallV1,
} from '../schema/generated';
import { deviceReason, errorName } from '../voice/devices';
import type { CallAlert } from './alerts';
import type {
  CallAction, CallEvent, PrivateCallMediaHandle, CallReply, CallScope, NativeCallTarget, NativePrivateCallMedia, PrivateCallAPI, PrivateCallMedia,
} from './api';

export function live(call: Pick<PrivateCallV1, 'state'>): boolean {
  return call.state === 'ringing' || joinable(call);
}

function joinable(call: Pick<PrivateCallV1, 'state'>): boolean {
  return call.state === 'accepted' || call.state === 'active';
}

export function incoming(call: PrivateCallV1 | null): boolean {
  return call?.state === 'ringing' && call.role === 'callee';
}

function sameRevision(left: PrivateCallV1 | null, right: PrivateCallV1 | null): boolean {
  return left?.id === right?.id && left?.revision === right?.revision;
}

// How long to wait before asking again whether a call is still on.
const checkAgainMs = 2_000;

const callActionProblem = 'Could not complete the call action. Try again.';

export type CallNotice = Pick<PrivateCallV1, 'id' | 'conversation_id' | 'created_at' | 'role' | 'reason'> & {
  readonly state: PrivateCallV1['state'] | 'unknown';
};

interface View {
  readonly current: PrivateCallV1 | null;
  readonly finished: readonly PrivateCallV1[];
  readonly notices: ReadonlyMap<number, CallNotice>;
  readonly bannerNotice: CallNotice | null;
  readonly available: boolean;
  readonly stream: 'disconnected' | 'snapshot' | 'live';
  readonly reconnecting: boolean;
  readonly pending: ReadonlySet<string | number>;
  readonly unavailableFor: ReadonlySet<number>;
  readonly media: 'idle' | 'joining' | 'joined';
  // The call whose audio ended on its own, until the server says whether the
  // call is still on (issue #3823).
  readonly checking: string | null;
  readonly problems: ReadonlyMap<string | number, string>;
}

const idle: View = { current: null, finished: [], notices: new Map(), bannerNotice: null, available: false, stream: 'disconnected', reconnecting: false, pending: new Set(), unavailableFor: new Set(), media: 'idle', checking: null, problems: new Map() };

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

// The person stream owns the live view. Each connection starts with a
// replacement snapshot, then advances each call by revision. HTTP actions
// own their pending controls and outcomes. History supplies final labels.
export class PrivateCalls {
  private view = idle;
  private readonly listeners = new Set<() => void>();
  private readonly calls = new Map<string, PrivateCallV1>();
  private readonly stopHints = new Map<string, PrivateCallStopRingingV1>();
  private readonly retired = new Set<string>();
  private readonly openConversations = new Set<number>();
  private readonly actionFeedback = new Set<{ conversation: number; show: boolean }>();
  private binding: AbortController | undefined;
  private capture: AbortController | undefined;
  private nativeCapture: NativeCapture | undefined;
  private closeAlert: (() => void) | undefined;
  private connection = 0;
  private handle: PrivateCallMediaHandle | undefined;
  private dismissedRing: PrivateCallV1 | undefined;

  constructor(
    private readonly scope: CallScope,
    private readonly api: PrivateCallAPI,
    private readonly media: PrivateCallMedia | NativePrivateCallMedia | undefined,
    private readonly alert: CallAlert,
  ) {}

  snapshot = (): View => this.view;
  audioBusy = (): boolean => this.capture !== undefined;
  // The joined browser call's microphone switches, if its adapter gave any.
  mediaHandle = (): PrivateCallMediaHandle | undefined => this.handle;
  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => { this.listeners.delete(listener); };
  };

  private update(update: Partial<View>): void {
    this.view = { ...this.view, ...update };
    for (const listener of this.listeners) listener();
  }

  private hasUnsettledCall = (): boolean => {
    const { current, pending } = this.view;
    // A stop-ringing hint can clear the prompt before its full state arrives.
    return (current !== null && live(current)) || this.stopHints.size > 0 || pending.size > 0 || this.nativeCapture !== undefined;
  };

  start(): () => void {
    const binding = new AbortController();
    this.binding = binding;
    this.update({ available: true });
    this.api.subscribe(this.scope, (event) => {
      if (!binding.signal.aborted) this.receive(event);
    }, binding.signal, this.hasUnsettledCall);
    return () => { this.clear(); };
  }

  private clear(): void {
    this.binding?.abort();
    this.binding = undefined;
    this.stopCapture();
    this.closeAlert?.();
    this.closeAlert = undefined;
    this.connection = 0;
    this.dismissedRing = undefined;
    this.calls.clear();
    this.stopHints.clear();
    this.retired.clear();
    this.actionFeedback.clear();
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
    this.handle = undefined;
    capture?.abort();
    native?.abort.abort();
  }

  private releaseNative(intent: NativeCapture): void {
    if (this.nativeCapture !== intent) return;
    this.stopCapture();
    if (this.view.media !== 'idle') this.update({ media: 'idle' });
  }

  private matchesNative(intent: NativeCapture, call: PrivateCallV1): boolean {
    const { target } = intent;
    if (intent.call !== undefined) return intent.call === call.id;
    return 'call' in target ? target.call === call.id : call.role === 'caller' && target.conversation === call.conversation_id;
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
    const { current: call, stream } = this.view;
    if (intent?.start === undefined || this.capture !== undefined || stream !== 'live' || call === null ||
      !joinable(call) || !call.selected_here || !this.matchesNative(intent, call)) return;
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

  private setCurrent(call: PrivateCallV1 | null, changes: Partial<View> = {}): void {
    const previous = this.view.current;
    const revisionChanged = !sameRevision(previous, call);
    if (previous?.id !== call?.id || !incoming(call)) {
      this.closeAlert?.();
      this.closeAlert = undefined;
    }
    const intent = this.nativeCapture;
    if (intent !== undefined) {
      // A stop-ringing hint can hide an Answer before the full state selects
      // the answering device. Keep the reservation across that gap.
      if (call !== null) {
        if (!this.matchesNative(intent, call) ||
          (!call.selected_here && (joinable(call) || call.role === 'caller')) ||
          (!joinable(call) && this.capture === intent.abort)) this.stopCapture();
        else intent.call = call.id;
      }
    } else if (previous?.id !== call?.id || call?.selected_here !== true || !joinable(call)) {
      // A join in progress and joined audio both stay connected as the same
      // selected call advances (accepted to active, any non-terminal revision
      // bump, e.g. the peer entering the room). Only a different call, a
      // terminal state or losing the selection ends them (#2302).
      this.stopCapture();
    }
    const problems = new Map(changes.problems ?? this.view.problems);
    if (revisionChanged && previous !== null) problems.delete(previous.id);
    if (call !== null) problems.delete(call.conversation_id);
    this.update({
      ...changes,
      current: call,
      checking: previous?.id !== call?.id || revisionChanged || changes.stream !== undefined ? null : this.view.checking,
      media: this.capture === undefined && this.nativeCapture === undefined ? 'idle' : this.view.media,
      problems,
    });
    this.startNative();
  }

  private belongs(call: PrivateCallV1): boolean {
    return (call.role === 'caller' ? call.caller_id : call.callee_id) === this.scope.account &&
      call.caller_id !== call.callee_id;
  }

  private noticeChanges(call: CallNotice): Partial<Pick<View, 'notices' | 'bannerNotice'>> {
    const { notices, bannerNotice } = this.view;
    const lastNotice = notices.get(call.conversation_id);
    const createdAt = Date.parse(call.created_at);
    // Keep the latest attempt outcome in each DM and the newest in the app banner.
    if (lastNotice !== undefined && createdAt < Date.parse(lastNotice.created_at)) return {};
    return {
      notices: new Map(notices).set(call.conversation_id, call),
      ...(bannerNotice === null || createdAt >= Date.parse(bannerNotice.created_at) ? { bannerNotice: call } : {}),
    };
  }

  private streamChanged(
    conversation: number, changes: Partial<Pick<View, 'unavailableFor' | 'problems'>> = {},
  ): Pick<View, 'unavailableFor' | 'problems'> {
    // A fresh stream state supersedes this DM's local action feedback.
    // In-flight actions still hold their own pending locks.
    for (const feedback of this.actionFeedback) {
      if (feedback.conversation === conversation) feedback.show = false;
    }
    const unavailableFor = new Set(changes.unavailableFor ?? this.view.unavailableFor);
    unavailableFor.delete(conversation);
    const problems = new Map(changes.problems ?? this.view.problems);
    problems.delete(conversation);
    // A request failure can also be keyed to a call. Keep media errors
    // tied to their existing call and revision lifecycle.
    for (const [key, problem] of problems) {
      if (typeof key === 'string' && problem === callActionProblem && this.calls.get(key)?.conversation_id === conversation) {
        problems.delete(key);
      }
    }
    return { unavailableFor, problems };
  }

  private record(call: PrivateCallV1): void {
    if (!this.belongs(call) || this.retired.has(call.id)) return;
    const previous = this.calls.get(call.id);
    if (previous !== undefined && (call.revision <= previous.revision || call.conversation_id !== previous.conversation_id ||
      call.caller_id !== previous.caller_id || call.callee_id !== previous.callee_id || call.role !== previous.role)) return;
    const hint = this.stopHints.get(call.id);
    const isLive = live(call);
    // A full state can follow a hint at the same revision.
    if (hint !== undefined && (call.revision < hint.revision || isLive && hint.state !== 'accepted')) return;
    this.stopHints.delete(call.id);
    this.calls.set(call.id, call);
    if (isLive || this.dismissedRing?.id === call.id) this.dismissedRing = undefined;

    const changes = this.streamChanged(call.conversation_id);
    if (isLive) {
      this.setCurrent(call, changes);
      if (previous === undefined && incoming(call)) this.closeAlert = this.alert(this.scope);
      return;
    }

    this.retired.add(call.id);
    const intent = this.nativeCapture;
    if (intent !== undefined && (intent.call !== undefined || 'call' in intent.target) &&
      this.matchesNative(intent, call)) this.releaseNative(intent);
    // The caller can see an unanswered outcome even without a history entry.
    const notice = this.view.notices.get(call.conversation_id);
    const finished = {
      ...changes,
      ...(previous !== undefined || notice?.id === call.id || call.role === 'caller' ? this.noticeChanges(call) : {}),
      ...this.finishedChanges(call),
    };
    if (this.view.current?.id === call.id) this.setCurrent(null, finished);
    else this.update(finished);
  }

  private finishedChanges(call: PrivateCallV1): Partial<Pick<View, 'finished'>> {
    if (call.state === 'unavailable' || call.state === 'missed' && call.role === 'caller' ||
      this.view.finished.some((finished) => finished.id === call.id)) return {};
    return { finished: [call, ...this.view.finished] };
  }

  private stopRinging(frame: PrivateCallStopRingingV1): void {
    const id = frame.call_id;
    const current = this.view.current;
    if (current?.id !== id || !incoming(current) || current.revision >= frame.revision) return;
    this.stopHints.set(id, frame);
    this.dismissedRing = current;
    const intent = this.nativeCapture;
    if (intent !== undefined && frame.state !== 'accepted' && this.matchesNative(intent, current)) this.stopCapture();
    this.setCurrent(null, this.streamChanged(current.conversation_id));
  }

  private receive(event: CallEvent): void {
    if (event.scope.origin !== this.scope.origin || event.scope.account !== this.scope.account) return;
    if ('connecting' in event) {
      if (event.connection > this.connection) {
        this.connection = event.connection;
        this.update({ stream: 'snapshot' });
      }
      return;
    }
    if (event.connection !== this.connection || this.view.stream === 'disconnected') return;
    if ('accessLost' in event) {
      this.clear();
      return;
    }
    if ('disconnected' in event) {
      this.closeAlert?.();
      this.closeAlert = undefined;
      // Keep the last call and pending HTTP actions while the stream recovers.
      // A media join in progress can be retried with a fresh grant.
      if (this.view.media === 'joining' && this.nativeCapture === undefined) this.stopCapture();
      this.update({
        stream: 'disconnected', reconnecting: true,
        media: this.capture === undefined && this.nativeCapture === undefined ? 'idle' : this.view.media,
      });
      return;
    }
    const { frame } = event;
    if (frame.schema === 'conch.private_call_snapshot.v1') {
      if (this.view.stream === 'snapshot' && (frame.call === undefined || this.belongs(frame.call) && live(frame.call))) {
        this.applySnapshot(frame);
      }
    } else if (this.view.stream === 'live') {
      if (frame.schema === 'conch.private_call_stop_ringing.v1') this.stopRinging(frame);
      else this.record(frame.call);
    }
  }

  private applySnapshot(frame: PrivateCallSnapshotV1): void {
    const call = frame.call ?? null;
    const previous = this.view.current ?? this.dismissedRing;
    // Refresh an open DM on recovery even if this tab never saw the ring.
    const refresh = new Set(this.view.reconnecting ? this.openConversations : []);
    let changes: Partial<View> = {};
    // An omitted attempt has no live controls. History can refine its label.
    if (previous !== undefined && previous.id !== call?.id) {
      const { id, conversation_id, created_at, role } = previous;
      const label = this.view.finished.find((entry) => entry.id === id) ?? { id, conversation_id, created_at, role, state: 'unknown' };
      changes = { ...this.streamChanged(conversation_id), ...this.noticeChanges(label) };
      refresh.add(conversation_id);
    }
    if (call !== null && !sameRevision(this.view.current, call)) {
      changes = { ...changes, ...this.streamChanged(call.conversation_id, changes) };
    }
    this.calls.clear();
    this.stopHints.clear();
    this.dismissedRing = undefined;
    if (call !== null) this.calls.set(call.id, call);
    const intent = this.nativeCapture;
    if (call === null && intent !== undefined && (intent.call !== undefined || 'call' in intent.target)) this.stopCapture();
    this.setCurrent(call, { ...changes, stream: 'live', reconnecting: false });
    for (const conversation of refresh) void this.loadHistory(conversation);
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
      if (signal.aborted || page == null) return;
      for (const call of page.calls) {
        if (call.conversation_id !== conversation || !this.belongs(call) || live(call)) continue;
        const finished = this.finishedChanges(call);
        if (finished.finished === undefined) continue;
        const notice = this.view.notices.get(conversation);
        this.update({
          ...finished,
          ...(notice?.id === call.id && notice.state === 'unknown' ? this.noticeChanges(call) : {}),
        });
      }
    } catch {
      // The snapshot can still supply a generic outcome.
    }
  }

  async invite(conversation: number): Promise<void> {
    if (this.view.current !== null || this.view.stream !== 'live') return;
    const request = { action_id: newClientNonce() };
    await this.request(conversation, null, async (signal) => {
      const reply = await this.api.invite(this.scope, conversation, request, signal);
      // A lost response can be retried within this gesture's original deadline.
      // Every new Call click starts with a fresh ID.
      if (reply.kind === 'no-reply' && !signal.aborted) return this.api.invite(this.scope, conversation, request, signal);
      return reply;
    }, undefined, { target: { conversation }, permit: request.action_id });
  }

  async act(call: PrivateCallV1, action: CallAction, leaveVoice?: () => Promise<void>): Promise<void> {
    if (!this.isCurrent(call) || this.view.pending.has(call.id)) return;
    const ringing = call.state === 'ringing';
    const allowed = action === 'hangup' ? joinable(call) : ringing && (
      action === 'cancel' ? call.role === 'caller' : call.role === 'callee'
    );
    if (!allowed) return;

    const request = { action_id: newClientNonce(), revision: call.revision };
    if (action !== 'accept') {
      // Stop local media and release any permit before signaling. A stalled
      // request or an Accept that wins the race must leave audio off.
      this.stopCapture();
      if (this.view.media !== 'idle') this.update({ media: 'idle' });
    }
    const arm = action === 'accept' && this.media !== undefined && 'arm' in this.media ? {
      target: { call: call.id, answer: true, leaveChannel: leaveVoice !== undefined }, permit: request.action_id,
    } : undefined;
    const retryConflict = action === 'accept' ? undefined : (latest: PrivateCallV1, signal: AbortSignal) => {
      // Hang up is the ending action once the call has been answered.
      const retryAction = joinable(latest) ? 'hangup' : action;
      // A revision conflict does not consume the action ID.
      return this.api.action(this.scope, call.id, retryAction, { ...request, revision: latest.revision }, signal);
    };
    await this.request(call.conversation_id, call.id, async (signal) => {
      if (arm === undefined && leaveVoice !== undefined) await leaveVoice();
      // The server checks the targeted revision even if the stream is reconnecting.
      if (signal.aborted) return undefined;
      return this.api.action(this.scope, call.id, action, request, signal);
    }, retryConflict, arm);
  }

  private async request(
    conversation: number,
    callId: string | null,
    send: (signal: AbortSignal) => Promise<CallReply | undefined>,
    retryConflict?: (call: PrivateCallV1, signal: AbortSignal) => Promise<CallReply>,
    arm?: NativeArm,
  ): Promise<void> {
    const signal = this.binding?.signal;
    const key = callId ?? conversation;
    if (signal === undefined || this.view.pending.has(key)) return;
    const unavailableFor = new Set(this.view.unavailableFor);
    unavailableFor.delete(conversation);
    const problems = this.problemsWith(key);
    const notice = this.view.notices.get(conversation);
    if (callId === null && notice !== undefined) problems.delete(notice.id);
    const feedback = { conversation, show: true };
    this.actionFeedback.add(feedback);
    // Call actions lock their call ID, and invites lock their DM. Server
    // state may change during the request without changing either lock.
    this.update({
      pending: new Set([...this.view.pending, key]),
      problems,
      unavailableFor,
    });
    const checkReply = (call: PrivateCallV1) => {
      if (call.conversation_id !== conversation || (callId !== null && call.id !== callId) || !this.belongs(call)) {
        throw new Error('Call response did not match the request');
      }
    };
    const retry = { started: false };
    const sendWithRetry = retryConflict === undefined ? send : async (requestSignal: AbortSignal) => {
      const first = await send(requestSignal);
      if (requestSignal.aborted || first?.kind !== 'conflict' || !live(first.value.call)) return first;

      // Retry with the revision supplied by the conflict, within the original
      // deadline and under the same pending lock.
      checkReply(first.value.call);
      requestSignal.throwIfAborted();
      retry.started = true;
      feedback.show = true;
      return retryConflict(first.value.call, requestSignal);
    };
    const { media } = this;
    const intent: NativeCapture | undefined = arm !== undefined && media !== undefined && 'arm' in media
      ? { target: arm.target, abort: new AbortController() } : undefined;
    const release = () => { if (intent !== undefined) this.releaseNative(intent); };
    try {
      const reply = await withRequestDeadline(async (requestSignal) => {
        if (intent === undefined || arm === undefined || media === undefined || !('arm' in media)) return sendWithRetry(requestSignal);
        requestSignal.addEventListener('abort', release, { once: true });
        try {
          await this.armNative(media, intent, arm.permit);
          return await sendWithRetry(requestSignal);
        } finally {
          requestSignal.removeEventListener('abort', release);
        }
      }, undefined, signal);
      if (signal.aborted) return;
      if (reply === undefined || reply.kind === 'failed' || reply.kind === 'no-reply' || reply.kind === 'access-lost') {
        throw new Error('Call request failed');
      }
      if (reply.kind !== 'unavailable') checkReply(reply.value.call);
      if (intent !== undefined) {
        // A successful invite can keep its gesture during ringing. Only the
        // stream can start audio, including when acceptance beats the reply.
        if (reply.kind === 'ok' && !this.retired.has(reply.value.call.id) &&
          this.matchesNative(intent, reply.value.call) && reply.value.call.selected_here &&
          (joinable(reply.value.call) || callId === null && reply.value.call.state === 'ringing')) {
          intent.call = reply.value.call.id;
        } else release();
      }
      if (reply.kind === 'unavailable' || reply.kind === 'ok' && reply.value.call.state === 'unavailable') {
        if (feedback.show) {
          this.update({ unavailableFor: new Set(this.view.unavailableFor).add(conversation) });
        }
      } else if (reply.kind === 'conflict' && retry.started && this.view.current?.id === callId) {
        this.update({ problems: this.problemsWith(key, callActionProblem) });
      }
    } catch {
      release();
      const current = this.view.current;
      if (!signal.aborted && feedback.show &&
        (callId === null ? current?.conversation_id !== conversation : current?.id === callId)) {
        this.update({ problems: this.problemsWith(key, callActionProblem) });
      }
    } finally {
      if (!signal.aborted) {
        this.actionFeedback.delete(feedback);
        const pending = new Set(this.view.pending);
        pending.delete(key);
        this.update({ pending });
      }
    }
  }

  // check asks whether a call whose audio ended on its own is still on: the
  // person stream may be as dead as the audio was and not know it yet. Until
  // the server has answered, or the stream says something newer, the call is
  // not offered to be joined.
  private async check(call: PrivateCallV1, signal: AbortSignal): Promise<void> {
    const checking = () => !signal.aborted && this.view.checking === call.id;
    while (checking()) {
      const page = await withRequestDeadline(
        (requestSignal) => this.api.history(this.scope, call.conversation_id, requestSignal), undefined, signal,
      ).catch(() => null);
      if (!checking()) return;
      if (page != null) {
        // The history lists the calls that are over: one not in it is on.
        const over = page.calls.find((entry) => entry.id === call.id && !live(entry));
        this.update({ checking: null });
        if (over !== undefined) this.record(over);
        return;
      }
      await new Promise((resolve) => { setTimeout(resolve, checkAgainMs); });
    }
  }

  private isCurrent(call: PrivateCallV1): boolean {
    return sameRevision(this.view.current, call);
  }

  async join(call: PrivateCallV1, channelVoiceBusy: () => boolean, leaveVoice?: () => Promise<void>): Promise<void> {
    const { media, api } = this;
    const session = api.session?.bind(api);
    const binding = this.binding;
    const current = this.view.current;
    if (media === undefined || binding === undefined ||
      !this.isCurrent(call) || current === null || !joinable(current) || !current.selected_here ||
      this.capture !== undefined || this.view.media === 'joining' || this.view.pending.has(call.id)) return;

    if ('arm' in media) {
      const target = { call: call.id, answer: false, leaveChannel: leaveVoice !== undefined };
      const intent: NativeCapture = { target, abort: new AbortController() };
      this.update({ media: 'joining', problems: this.problemsWith(call.id) });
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
    const joinProblem = 'Could not join call audio. Try again.';
    this.capture = capture;
    this.update({ media: 'joining', problems: this.problemsWith(call.id) });
    const stillBound = () => {
      const current = this.view.current;
      // Same call, not same revision: a non-terminal bump never aborts (#2302).
      return !binding.signal.aborted && !capture.signal.aborted && current !== null && current.id === call.id &&
        joinable(current) && current.selected_here && !this.view.pending.has(call.id) && !channelVoiceBusy();
    };

    try {
      if (leaveVoice !== undefined) await leaveVoice();
      if (!stillBound()) return;
      const grant = await withRequestDeadline(
        (signal) => session(this.scope, call.id, signal), undefined, capture.signal,
      );
      if (!stillBound()) return;
      if (grant === undefined || privateCallSessionV1(grant).length !== 0 || grant.call_id !== call.id ||
        grant.revision < call.revision || grant.identity !== `p${String(this.scope.account)}` ||
        Date.parse(grant.expires_at) <= Date.now()) throw new Error('Call session binding changed');
      const handle = await media.connect(this.scope, grant, capture.signal, () => {
        if (this.capture !== capture) return;
        // The room only ends local media. The person stream owns call state.
        const joining = this.view.media === 'joining';
        const problems = joining ? this.problemsWith(call.id, joinProblem) : this.view.problems;
        this.stopCapture();
        this.update({ media: 'idle', problems, checking: joining ? null : call.id });
        if (!joining) void this.check(call, binding.signal);
      });
      if (!capture.signal.aborted) {
        this.handle = handle;
        this.update({ media: 'joined' });
      }
    } catch (error) {
      // A microphone that cannot be used is named, as channel voice does.
      if (!capture.signal.aborted) this.update({ problems: this.problemsWith(call.id, deviceReason(errorName(error), true) ?? joinProblem) });
    } finally {
      if (this.capture === capture && this.view.media !== 'joined') {
        this.stopCapture();
        this.update({ media: 'idle' });
      }
    }
  }
}
