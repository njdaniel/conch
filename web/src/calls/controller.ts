import { newClientNonce } from '../api';
import { withRequestDeadline } from '../requestDeadline';
import {
  privateCallSessionV1,
  type PrivateCallSnapshotV1, type PrivateCallStopRingingV1, type PrivateCallV1,
} from '../schema/generated';
import type { CallAlert } from './alerts';
import type { CallAction, CallEvent, CallReply, CallScope, PrivateCallAPI, PrivateCallMedia } from './api';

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

const callActionProblem = 'Could not complete the call action. Try again.';

export type CallNotice = Pick<PrivateCallV1, 'id' | 'conversation_id' | 'created_at' | 'role'> & {
  readonly state: PrivateCallV1['state'] | 'unknown';
};

interface View {
  readonly current: PrivateCallV1 | null;
  readonly finished: readonly PrivateCallV1[];
  readonly notices: ReadonlyMap<number, CallNotice>;
  readonly bannerNotice: CallNotice | null;
  readonly available: boolean;
  readonly reconnecting: boolean;
  readonly pending: ReadonlySet<string | number>;
  readonly unavailableFor: ReadonlySet<number>;
  readonly media: 'idle' | 'joining' | 'joined';
  readonly problems: ReadonlyMap<string | number, string>;
}

const idle: View = { current: null, finished: [], notices: new Map(), bannerNotice: null, available: false, reconnecting: false, pending: new Set(), unavailableFor: new Set(), media: 'idle', problems: new Map() };

export class PrivateCalls {
  private view = idle;
  private readonly listeners = new Set<() => void>();
  private readonly calls = new Map<string, PrivateCallV1>();
  private readonly acceptedHints = new Map<string, number>();
  private readonly retired = new Set<string>();
  private readonly openConversations = new Set<number>();
  private readonly lastServerSeq = new Map<number, number>();
  private serverSeq = 0;
  private binding: AbortController | undefined;
  private capture: AbortController | undefined;
  private closeAlert: (() => void) | undefined;
  private latestSnapshot: PrivateCallSnapshotV1 | undefined;
  private dismissedRing: PrivateCallV1 | undefined;
  private currentReadAlerts: Set<string> | undefined;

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
    this.stopCapture();
    this.closeAlert?.();
    this.closeAlert = undefined;
    this.latestSnapshot = undefined;
    this.dismissedRing = undefined;
    this.currentReadAlerts = undefined;
    this.calls.clear();
    this.acceptedHints.clear();
    this.retired.clear();
    this.lastServerSeq.clear();
    this.update(idle);
  }

  private problemsWith(key: string | number, message?: string): Map<string | number, string> {
    const problems = new Map(this.view.problems);
    if (message === undefined) problems.delete(key);
    else problems.set(key, message);
    return problems;
  }

  private stopCapture(): void {
    this.capture?.abort();
    this.capture = undefined;
  }

  private setCurrent(call: PrivateCallV1 | null, changes: Partial<View> = {}): void {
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
    const problems = new Map(changes.problems ?? this.view.problems);
    if (revisionChanged && previous !== null) problems.delete(previous.id);
    if (call !== null) problems.delete(call.conversation_id);
    this.update({
      ...changes,
      current: call,
      media: this.capture === undefined ? 'idle' : this.view.media,
      problems,
    });
  }

  private belongs(call: PrivateCallV1): boolean {
    return (call.role === 'caller' ? call.caller_id : call.callee_id) === this.scope.account &&
      call.caller_id !== call.callee_id;
  }

  private recordServerEvent(
    conversation: number, changes: Partial<Pick<View, 'unavailableFor' | 'problems'>> = {},
  ): Pick<View, 'unavailableFor' | 'problems'> {
    // Applied server state advances this DM's sequence and clears any local
    // request outcome. A reply in flight can still complete its own lock.
    this.lastServerSeq.set(conversation, ++this.serverSeq);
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

  private noticeChanges(call: CallNotice): Partial<Pick<View, 'notices' | 'bannerNotice'>> {
    const { notices, bannerNotice } = this.view;
    const lastNotice = notices.get(call.conversation_id);
    const createdAt = Date.parse(call.created_at);
    // Replies can arrive out of order across DMs. Keep the latest outcome in
    // each DM, and the newest across DMs in the app banner.
    if (lastNotice !== undefined && createdAt < Date.parse(lastNotice.created_at)) return {};
    return {
      notices: new Map(notices).set(call.conversation_id, call),
      ...(bannerNotice === null || createdAt >= Date.parse(bannerNotice.created_at) ? { bannerNotice: call } : {}),
    };
  }

  private record(call: PrivateCallV1, source: 'stream' | 'reply' | 'history'): void {
    if (!this.belongs(call)) return;
    const previous = this.calls.get(call.id);
    if (previous !== undefined && (previous.conversation_id !== call.conversation_id || previous.caller_id !== call.caller_id ||
      previous.callee_id !== call.callee_id || previous.role !== call.role)) return;
    const current = this.view.current;
    if (live(call)) {
      if (this.retired.has(call.id)) return;
      const alertRing = source === 'stream' && incoming(call) && previous === undefined;
      // A frame or delayed reply for an omitted ID could be a new call,
      // a visible-again call, or a replay. Ask for a fresh snapshot.
      if (this.latestSnapshot !== undefined && this.latestSnapshot.call?.id !== call.id) {
        void this.readCurrent(alertRing ? call.id : undefined);
        return;
      }
      if ((previous?.revision ?? 0) >= call.revision || (this.acceptedHints.get(call.id) ?? 0) > call.revision) return;

      // Before the first snapshot, revisions only order updates for the
      // same ID. Keep a newer attempt visible if an older reply arrives.
      this.calls.set(call.id, call);
      if (current !== null && current.id !== call.id && Date.parse(call.created_at) < Date.parse(current.created_at)) return;
      if (this.dismissedRing?.id === call.id) this.dismissedRing = undefined;
      this.setCurrent(call, this.recordServerEvent(call.conversation_id));
      if (alertRing) this.closeAlert = this.alert(this.scope);
      return;
    }

    // A terminal state is final even when history is the first to report it.
    // A full state can supply the outcome after a terminal stop hint.
    if (previous !== undefined && !live(previous)) return;
    this.retired.add(call.id);
    this.acceptedHints.delete(call.id);
    this.calls.set(call.id, call);
    if (this.dismissedRing?.id === call.id) this.dismissedRing = undefined;
    // The caller can receive a terminal outcome before seeing the ring, and
    // can see that a ring went unanswered without getting a history entry.
    const showNotice = previous !== undefined || (source !== 'history' && call.role === 'caller');
    const callerMissed = call.state === 'missed' && call.role === 'caller';
    const changes = {
      ...this.recordServerEvent(call.conversation_id),
      ...(showNotice ? this.noticeChanges(call) : {}),
      ...(callerMissed || call.state === 'unavailable' ? {} : { finished: [call, ...this.view.finished] }),
    };
    if (current?.id === call.id) this.setCurrent(null, changes);
    else this.update(changes);
  }

  private stopRinging(frame: PrivateCallStopRingingV1): void {
    const id = frame.call_id;
    if (this.retired.has(id)) return;
    const call = this.calls.get(id);
    const accepted = frame.state === 'accepted';
    if (accepted) {
      // An accepted hint dismisses an older ring. The full accepted state
      // can still arrive at the hint's revision.
      if (Math.max(call?.revision ?? 0, this.acceptedHints.get(id) ?? 0) >= frame.revision) return;
      this.acceptedHints.set(id, frame.revision);
    } else {
      this.retired.add(id);
      this.acceptedHints.delete(id);
    }
    if (call === undefined) return;
    const changes = this.recordServerEvent(call.conversation_id);
    const current = this.view.current;
    if (current?.id === id && (!accepted || incoming(current))) {
      this.dismissedRing = current;
      this.setCurrent(null, changes);
    } else this.update(changes);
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
      case 'conch.private_call_stop_ringing.v1':
        this.stopRinging(frame);
        break;
      case 'conch.private_call_snapshot.v1':
        this.applySnapshot(frame);
        break;
    }
  }

  private applySnapshot(frame: PrivateCallSnapshotV1, ringAlerts?: ReadonlySet<string>): void {
    if (frame.call !== undefined && (!this.belongs(frame.call) || !live(frame.call))) return;
    const previousSnapshot = this.latestSnapshot;
    // Socket and HTTP snapshots can arrive in the opposite order to their reads.
    if (previousSnapshot !== undefined && Date.parse(frame.taken_at) < Date.parse(previousSnapshot.taken_at)) {
      if (this.view.reconnecting) this.update({ reconnecting: false });
      return;
    }
    this.latestSnapshot = frame;

    // Refresh an open DM on recovery even if this tab never saw the ring.
    const reconcile = new Set(this.view.reconnecting || previousSnapshot !== undefined ? this.openConversations : []);
    const call = frame.call !== undefined && !this.retired.has(frame.call.id) ? frame.call : null;
    const current = this.view.current;
    const dismissed = this.dismissedRing;
    this.dismissedRing = undefined;
    const previous = current ?? dismissed;
    let changes: Partial<View> = {};
    if (previous != null && previous.id !== call?.id) {
      const { id, conversation_id, created_at, role } = previous;
      changes = {
        ...this.recordServerEvent(conversation_id),
        ...this.noticeChanges({ id, conversation_id, created_at, role, state: 'unknown' }),
      };
      reconcile.add(conversation_id);
    }

    // A stop-ringing hint may already have cleared the UI. Fetch history
    // for the outcome there too.
    if (dismissed !== undefined && dismissed.id !== call?.id) reconcile.add(dismissed.conversation_id);

    // Replace the live view, including at an equal revision after a temporary omission.
    if (call !== null) {
      this.calls.set(call.id, call);
      if (!sameRevision(current, call)) changes = { ...changes, ...this.recordServerEvent(call.conversation_id, changes) };
    }
    this.setCurrent(call, { ...changes, reconnecting: false });
    if (call !== null && current?.id !== call.id && incoming(call) && ringAlerts?.has(call.id)) this.closeAlert = this.alert(this.scope);
    for (const conversation of reconcile) void this.loadHistory(conversation);
  }

  private async readCurrent(alertFor?: string): Promise<void> {
    const signal = this.binding?.signal;
    if (signal === undefined) return;
    // Keep the stream's first-ring alert if the read confirms it. A snapshot
    // on its own is silent.
    const ringAlerts = this.currentReadAlerts ?? new Set<string>();
    if (alertFor !== undefined) ringAlerts.add(alertFor);
    if (this.currentReadAlerts !== undefined) return;
    this.currentReadAlerts = ringAlerts;
    try {
      const frame = await withRequestDeadline(
        (requestSignal) => this.api.current(this.scope, requestSignal), undefined, signal,
      );
      if (signal.aborted || frame === undefined) return;
      if (frame === null) this.clear();
      else this.applySnapshot(frame, ringAlerts);
    } catch {
      // A later stream snapshot can still settle the current call.
    } finally {
      if (this.currentReadAlerts === ringAlerts) this.currentReadAlerts = undefined;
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
      // The snapshot can still supply a generic outcome.
    }
  }

  async invite(conversation: number): Promise<void> {
    if (this.view.current !== null || this.view.reconnecting) return;
    const gestureSeq = this.lastServerSeq.get(conversation);
    const request = { action_id: newClientNonce() };
    await this.request(conversation, null, gestureSeq, async (signal) => {
      const reply = await this.api.invite(this.scope, conversation, request, signal);
      // A lost response can be retried within this gesture's original deadline.
      // Every new Call click starts with a fresh ID.
      if (reply.kind === 'no-reply' && !signal.aborted) return this.api.invite(this.scope, conversation, request, signal);
      return reply;
    });
  }

  async act(call: PrivateCallV1, action: CallAction, leaveVoice?: () => Promise<void>): Promise<void> {
    if (!this.isCurrent(call) || this.view.pending.has(call.id)) return;
    const ringing = call.state === 'ringing';
    const allowed = action === 'hangup' ? joinable(call) : ringing && (
      action === 'cancel' ? call.role === 'caller' : call.role === 'callee'
    );
    if (!allowed) return;

    const gestureSeq = this.lastServerSeq.get(call.conversation_id);
    const request = { action_id: newClientNonce(), revision: call.revision };
    if (action === 'hangup' && this.view.media === 'joining') {
      this.stopCapture();
      this.update({ media: 'idle' });
    }
    const retryConflict = action === 'accept' ? undefined : (latest: PrivateCallV1, signal: AbortSignal) => {
      // Hang up is the ending action once the call has been answered.
      const retryAction = joinable(latest) ? 'hangup' : action;
      // A revision conflict does not consume the action ID.
      return this.api.action(this.scope, call.id, retryAction, { ...request, revision: latest.revision }, signal);
    };
    await this.request(call.conversation_id, call.id, gestureSeq, async (signal) => {
      if (leaveVoice !== undefined) await leaveVoice();
      // The server checks the targeted revision even if the stream is reconnecting.
      if (signal.aborted) return undefined;
      return this.api.action(this.scope, call.id, action, request, signal);
    }, retryConflict);
  }

  private async request(
    conversation: number,
    callId: string | null,
    gestureSeq: number | undefined,
    send: (signal: AbortSignal) => Promise<CallReply | undefined>,
    retryConflict?: (call: PrivateCallV1, signal: AbortSignal) => Promise<CallReply>,
  ): Promise<void> {
    const signal = this.binding?.signal;
    const key = callId ?? conversation;
    if (signal === undefined || this.view.pending.has(key)) return;
    const unavailableFor = new Set(this.view.unavailableFor);
    unavailableFor.delete(conversation);
    const problems = this.problemsWith(key);
    const notice = this.view.notices.get(conversation);
    if (callId === null && notice !== undefined) problems.delete(notice.id);
    // Call actions lock their call ID, and invites lock their DM. Server
    // state may change during the request without changing either lock.
    this.update({
      pending: new Set([...this.view.pending, key]),
      problems,
      unavailableFor,
    });
    const recordReply = (call: PrivateCallV1) => {
      if (call.conversation_id !== conversation || (callId !== null && call.id !== callId) || !this.belongs(call)) {
        throw new Error('Call response did not match the request');
      }
      this.record(call, 'reply');
    };
    const retry = { started: false, failureSeq: gestureSeq };
    const sendWithRetry = retryConflict === undefined ? send : async (requestSignal: AbortSignal) => {
      const first = await send(requestSignal);
      if (requestSignal.aborted || first?.kind !== 'conflict' || !live(first.value.call)) return first;

      // Apply the conflict state before retrying within the original deadline
      // and keep the same pending lock across both sends.
      recordReply(first.value.call);
      requestSignal.throwIfAborted();
      retry.started = true;
      retry.failureSeq = this.lastServerSeq.get(conversation);
      return retryConflict(first.value.call, requestSignal);
    };
    try {
      const reply = await withRequestDeadline(sendWithRetry, undefined, signal);
      if (signal.aborted) return;
      if (reply === undefined || reply.kind === 'failed' || reply.kind === 'no-reply') throw new Error('Call request failed');
      if (reply.kind === 'access-lost') {
        this.clear();
        return;
      }
      if (reply.kind === 'unavailable') {
        if (this.lastServerSeq.get(conversation) === gestureSeq) {
          this.update({ unavailableFor: new Set(this.view.unavailableFor).add(conversation) });
        }
        return;
      }

      recordReply(reply.value.call);
      if (retry.started && reply.kind === 'conflict') {
        // Apply the reply first so that advancing the revision cannot clear
        // the error from this retry.
        this.update({ problems: this.problemsWith(key, callActionProblem) });
      }
    } catch {
      const current = this.view.current;
      if (!signal.aborted && this.lastServerSeq.get(conversation) === retry.failureSeq &&
        (callId === null ? current?.conversation_id !== conversation : current?.id === callId)) {
        this.update({ problems: this.problemsWith(key, callActionProblem) });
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
    if (media === undefined || session === undefined || binding === undefined ||
      !this.isCurrent(call) || !joinable(call) || !call.selected_here || this.capture !== undefined || this.view.pending.has(call.id)) return;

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
