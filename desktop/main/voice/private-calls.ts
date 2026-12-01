// Main owns native media and local teardown. Only its person feed authorizes
// starting the helper, which obtains its own session grant.
import { randomUUID } from 'node:crypto';
import { EventEmitter, once } from 'node:events';
import type { BridgeReply, NativeVoiceView, PrivateCallIntent, PrivateCallResult } from '../../../web/src/platform/desktop/bridge.ts';
import { privateCallConflictV1, privateCallResponseV1, type PrivateCallConflictV1, type PrivateCallResponseV1, type PrivateCallV1 } from '../../../web/src/schema/generated.ts';
import { fromServer } from '../../../web/src/schema/validate.ts';
import type { PersonFrame } from '../../../web/src/state/personStream.ts';
import type { Client } from '../api/client.ts';
import { validCallId } from '../../shared/private-call.ts';
import type { VoiceService } from './service.ts';

interface Deps {
  readonly voice: Pick<VoiceService, 'joinCall' | 'leaveCall' | 'leave'>;
  readonly client: () => Pick<Client, 'send'> | null;
  readonly confirmSwitch: () => Promise<boolean>;
  readonly endCompanion: () => Promise<unknown>;
}

type Arm = Extract<PrivateCallIntent, { action: 'arm-invite' | 'arm-answer' | 'arm-join' }>;
interface Permit {
  readonly arm: Arm;
  readonly current: () => boolean;
  readonly abort: AbortController;
  readonly previous: string | undefined;
  readonly expires: NodeJS.Timeout;
  call?: string;
  answer?: { readonly start: (allowed: boolean) => void; readonly joined: Promise<boolean> };
  starting?: string;
}

const unavailable = { ok: false } as const;
const ok = { ok: true } as const;
// Allow for the server's 40 s ring plus time for signaling and reconnect.
const GESTURE_WINDOW_MS = 60_000;
const FEED_WAIT_MS = 10_000;
// Cleanup has to finish before a profile teardown drops its credential.
const RESET_DEADLINE_MS = 2_000;

// An invite the renderer sent through main whose reply main has not yet seen.
// A reset marks it orphaned: the reply then belongs to main, which cancels the
// call it opened. The signal bounds that by the reset deadline, however many
// resets follow.
interface Invite {
  orphan?: AbortSignal;
  settled: Promise<void>;
}

function canJoin(call: PrivateCallV1 | null): call is PrivateCallV1 & { readonly selected_here: true } {
  return call !== null && call.selected_here && (call.state === 'accepted' || call.state === 'active');
}

function matches(permit: Permit, call: PrivateCallV1): boolean {
  const { arm } = permit;
  if (permit.call !== undefined) return call.id === permit.call;
  return arm.action === 'arm-invite'
    ? call.id !== permit.previous && call.role === 'caller' && call.conversation_id === arm.conversation
    : call.id === arm.call;
}

export class PrivateCalls {
  private call: PrivateCallV1 | null = null;
  private hasSnapshot = false;
  private permit: Permit | undefined;
  private readonly feed = new EventEmitter();
  private ending: { readonly call: string; readonly done: Promise<void> } | undefined;
  private readonly invites = new Set<Invite>();

  constructor(private readonly deps: Deps) {}

  private dropPermit(permit = this.permit): void {
    if (permit === undefined || this.permit !== permit) return;
    this.permit = undefined;
    clearTimeout(permit.expires);
    permit.abort.abort();
  }

  async reset(): Promise<void> {
    const call = this.localCall();
    this.disconnect();
    this.dropPermit();
    this.call = null;
    // A reset while an earlier one's Cancel or Hang up is still in flight must
    // not return before it: teardown would drop the credential under it.
    const earlier = this.ending?.done;
    const orphaned = [...this.invites].map((invite) => this.orphan(invite));
    await Promise.all([call === null ? earlier : this.end(call), ...orphaned]);
  }

  // trackInvite passes the renderer's invite reply through and keeps main's own
  // copy of it. If the document is gone by the time the reply arrives (a reset
  // marked it orphaned) and the server opened a call as caller, main cancels
  // that call, or hangs up if the callee already accepted it.
  trackInvite(reply: Promise<BridgeReply>): Promise<BridgeReply> {
    const invite: Invite = { settled: Promise.resolve() };
    invite.settled = reply.then((answer) => this.settleInvite(invite, answer), () => undefined)
      .finally(() => { this.invites.delete(invite); });
    this.invites.add(invite);
    return reply;
  }

  private orphan(invite: Invite): Promise<void> {
    invite.orphan ??= AbortSignal.timeout(RESET_DEADLINE_MS);
    const { orphan } = invite;
    if (orphan.aborted) return Promise.resolve();
    return new Promise<void>((resolve) => {
      orphan.addEventListener('abort', () => { resolve(); }, { once: true });
      void invite.settled.then(resolve);
    });
  }

  private async settleInvite(invite: Invite, answer: BridgeReply): Promise<void> {
    const { orphan } = invite;
    if (orphan === undefined || orphan.aborted || answer.kind !== 'reply' || answer.status < 200 || answer.status > 299) return;
    if (fromServer(privateCallResponseV1)(answer.body).length !== 0) return;
    const { call } = answer.body as PrivateCallResponseV1;
    if (call.role !== 'caller' || !validCallId(call.id) || (call.state !== 'ringing' && !canJoin(call))) return;
    await this.end(call, true, orphan);
  }

  private localCall(): PrivateCallV1 | null {
    const call = this.call;
    if (canJoin(call)) return call;
    return call?.state === 'ringing' && (call.selected_here ||
      (this.permit?.answer !== undefined && matches(this.permit, call))) ? call : null;
  }

  // App-level Leave covers channel voice, a call, and a pending switch
  // between them. Stop media and signal the server in parallel.
  async leaveVoice(): ReturnType<VoiceService['leave']> {
    const call = this.localCall();
    this.dropPermit();
    const ending = call === null ? undefined : this.end(call, false);
    const [view] = await Promise.all([this.deps.voice.leave(), ending]);
    return view;
  }

  observe(person: PersonFrame): void {
    if (person.kind !== 'call') return;
    const { frame } = person;
    switch (frame.schema) {
      case 'conch.private_call_snapshot.v1':
        if (this.hasSnapshot) return;
        this.hasSnapshot = true;
        this.update(frame.call ?? null, true);
        break;
      case 'conch.private_call_ringing.v1':
      case 'conch.private_call_state.v1':
        if (this.hasSnapshot) this.update(frame.call);
        break;
      case 'conch.private_call_stop_ringing.v1': {
        const { call, permit } = this;
        if (this.hasSnapshot && permit !== undefined && call?.id === frame.call_id && call.state === 'ringing' &&
          call.revision < frame.revision && frame.state !== 'accepted' && matches(permit, call)) this.dropPermit(permit);
        break;
      }
    }
  }

  disconnect(): void {
    this.hasSnapshot = false;
  }

  private update(next: PrivateCallV1 | null, snapshot = false): void {
    if (next !== null && !validCallId(next.id)) return;
    const previous = this.call;
    if (!snapshot && next !== null && previous?.id === next.id && next.revision <= previous.revision) return;
    const permit = this.permit;
    if (next !== null && next.state !== 'ringing' && next.state !== 'accepted' && next.state !== 'active' &&
      previous?.id !== next.id) {
      if (permit !== undefined && (permit.call === next.id || permit.arm.action !== 'arm-invite' && permit.arm.call === next.id)) {
        this.dropPermit(permit);
      }
      return;
    }
    this.call = next;
    if (permit !== undefined) {
      if (next !== null && matches(permit, next)) {
        if ((next.state === 'ringing' && !(previous?.id === next.id && canJoin(previous)) && (next.role === 'callee' || next.selected_here)) ||
          canJoin(next)) permit.call = next.id;
        else this.dropPermit();
      } else if (permit.call !== undefined || previous !== null && matches(permit, previous)) this.dropPermit();
    }
    if (previous !== null && (next?.id !== previous.id || canJoin(previous) && !canJoin(next))) {
      void this.deps.voice.leaveCall(previous.id);
    }
    this.feed.emit('state');
  }

  async act(intent: PrivateCallIntent, documentCurrent: () => boolean): Promise<PrivateCallResult> {
    const client = this.deps.client();
    if (client === null || !documentCurrent()) return unavailable;
    if (intent.action === 'start' || intent.action === 'stop') {
      const permit = this.permit;
      if (permit?.arm.permit !== intent.permit || !permit.current()) return unavailable;
      if (intent.action === 'start') return this.start(permit, intent.call);
      // The renderer's action owns its HTTP write. Release its reservation
      // here even if the call is still ringing, and stop any helper it started.
      this.dropPermit();
      if (permit.starting !== undefined) await this.deps.voice.leaveCall(permit.starting);
      await permit.answer?.joined;
      return ok;
    }

    if (this.permit?.starting !== undefined) return unavailable;
    const call = this.call;
    if (intent.action === 'arm-answer' && (call?.id !== intent.call || call.state !== 'ringing' || call.role !== 'callee')) return unavailable;
    const previousAnswer = this.permit?.answer?.joined;
    this.dropPermit();
    const abort = new AbortController();
    const current = () => !abort.signal.aborted && client === this.deps.client() && documentCurrent();
    const expires = setTimeout(() => { this.dropPermit(permit); }, GESTURE_WINDOW_MS).unref();
    const permit: Permit = { arm: intent, current, abort, expires, previous: call?.id };
    this.permit = permit;
    if (intent.action !== 'arm-answer') return ok;
    if (previousAnswer !== undefined) await previousAnswer;
    if (!current()) return unavailable;

    // Reserve the helper across the switch. The shared Answer confirmation
    // supplies consent to leave channel voice, and the accept write waits
    // for prepare. Start authorizes the switch after the feed selects this
    // device. Dropping the permit resolves the wait and frees the reservation.
    let ready: (value: boolean) => void = () => undefined;
    let start: (value: boolean) => void = () => undefined;
    const prepared = new Promise<boolean>((resolve) => { ready = resolve; });
    const starting = new Promise<boolean>((resolve) => { start = resolve; });
    abort.signal.addEventListener('abort', () => { start(false); }, { once: true });
    const joined = this.deps.voice.joinCall(intent.call, {
      confirm: () => Promise.resolve(intent.leaveChannel),
      endCompanion: this.deps.endCompanion,
      current,
      prepare: () => { ready(true); return starting; },
    }).catch(() => false).finally(() => { ready(false); });
    permit.answer = { start, joined };
    if (await prepared) return ok;
    this.dropPermit(permit);
    return unavailable;
  }

  private async start(permit: Permit, id: string): Promise<PrivateCallResult> {
    if (permit.starting !== undefined || (permit.call !== undefined && permit.call !== id) ||
      (permit.arm.action !== 'arm-invite' && permit.arm.call !== id)) return unavailable;
    permit.starting = id;
    const selected = () => {
      const call = this.call;
      return this.hasSnapshot && call?.id === id && canJoin(call) && matches(permit, call);
    };
    // Main waits for its own stream, including a fresh snapshot on reconnect.
    const signal = AbortSignal.any([permit.abort.signal, AbortSignal.timeout(FEED_WAIT_MS)]);
    try {
      while (permit.current() && !selected()) await once(this.feed, 'state', { signal });
    } catch {
      this.dropPermit(permit);
      return unavailable;
    }
    const current = () => permit.current() && selected();
    if (!current()) {
      this.dropPermit(permit);
      return unavailable;
    }
    clearTimeout(permit.expires);

    const { answer, arm } = permit;
    answer?.start(true);
    const joined = await (answer?.joined ?? this.deps.voice.joinCall(id, {
      confirm: arm.action === 'arm-invite' ? this.deps.confirmSwitch : () => Promise.resolve(arm.leaveChannel),
      current,
      endCompanion: this.deps.endCompanion,
    }).catch(() => false));
    if (joined && current()) return ok;
    this.dropPermit(permit);
    return unavailable;
  }

  private end(call: PrivateCallV1, stopMedia = true, signal = AbortSignal.timeout(RESET_DEADLINE_MS)): Promise<void> {
    if (this.ending?.call === call.id) return this.ending.done;
    const leaving = stopMedia ? this.deps.voice.leaveCall(call.id) : undefined;
    const client = this.deps.client();
    const current = () => this.deps.client() === client && !signal.aborted;
    const finished = Promise.all([leaving, this.hangUp(client, call, current, signal)]).then(() => undefined);
    this.ending = { call: call.id, done: finished };
    return finished.finally(() => {
      if (this.ending?.done === finished) this.ending = undefined;
    });
  }

  private async hangUp(client: ReturnType<Deps['client']>, call: PrivateCallV1, current: () => boolean, signal: AbortSignal): Promise<void> {
    if (client === null) return;
    const op = call.state !== 'ringing' ? 'hangupPrivateCall'
      : call.role === 'caller' ? 'cancelPrivateCall' : 'declinePrivateCall';
    const action_id = randomUUID();
    const params = { call: call.id };
    const reply = await client.send({ op, params, body: { action_id, revision: call.revision }, signal });
    if (!current() || reply.kind !== 'answer' || reply.status !== 409) return;
    // The client can also return a generic error document for a 409.
    if (fromServer(privateCallConflictV1)(reply.body).length !== 0) return;
    // Accept can win the race with Cancel or Decline. Match the controller's
    // one retry with the same action ID and the revision from the conflict.
    const conflict = reply.body as PrivateCallConflictV1;
    if (conflict.code !== 'call_state_changed' || conflict.call.id !== call.id ||
      conflict.call.conversation_id !== call.conversation_id || conflict.call.role !== call.role) return;
    const latest = conflict.call;
    const retry = latest.state === 'accepted' || latest.state === 'active' ? 'hangupPrivateCall' : latest.state === 'ringing' ? op : undefined;
    if (retry !== undefined) await client.send({ op: retry, params, body: { action_id, revision: latest.revision }, signal });
  }

  helperState(view: NativeVoiceView): void {
    const call = this.call;
    if (view.call !== call?.id || !canJoin(call)) return;
    if (view.status === 'lost' || view.status === 'failed' || view.status === 'ended') {
      this.dropPermit();
      void this.end(call);
    }
  }
}
