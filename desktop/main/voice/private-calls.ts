// Main owns native media and local teardown. Only its person feed authorizes
// starting the helper, which obtains its own session grant.
import { randomUUID } from 'node:crypto';
import { EventEmitter, once } from 'node:events';
import type { NativeVoiceView, PrivateCallIntent, PrivateCallResult } from '../../../web/src/platform/desktop/bridge.ts';
import type { PrivateCallConflictV1, PrivateCallV1 } from '../../../web/src/schema/generated.ts';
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
  private permit: Permit | undefined;
  private readonly feed = new EventEmitter();
  private ending: { readonly call: string; readonly done: Promise<void> } | undefined;

  constructor(private readonly deps: Deps) {}

  private dropPermit(permit = this.permit): void {
    if (permit === undefined || this.permit !== permit) return;
    this.permit = undefined;
    clearTimeout(permit.expires);
    permit.abort.abort();
  }

  async reset(): Promise<void> {
    const call = this.localCall();
    this.dropPermit();
    this.call = null;
    if (call !== null) await this.end(call);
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
        this.update(frame.call ?? null);
        break;
      case 'conch.private_call_ringing.v1':
      case 'conch.private_call_state.v1':
        this.update(frame.call);
        break;
    }
  }

  private update(next: PrivateCallV1 | null): void {
    if (next !== null && !validCallId(next.id)) return;
    const previous = this.call;
    if (next !== null && previous?.id === next.id && next.revision <= previous.revision) return;
    this.call = next;
    const permit = this.permit;
    if (permit !== undefined) {
      if (next !== null && matches(permit, next)) {
        if (next.state === 'ringing' || canJoin(next)) permit.call = next.id;
        else this.dropPermit();
      } else if (previous !== null && matches(permit, previous)) this.dropPermit();
    }
    if (previous !== null && (next?.id !== previous.id || (next.state !== 'ringing' && !canJoin(next)))) {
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
    const expires = setTimeout(() => { this.dropPermit(); }, GESTURE_WINDOW_MS).unref();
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
      return call?.id === id && canJoin(call) && matches(permit, call);
    };
    // An action reply can beat the frame, and a recovery read can beat a
    // reconnect snapshot. Only a frame received by main opens the gate.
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
    const stillCurrent = current();
    if (joined && stillCurrent) return ok;
    this.dropPermit(permit);
    if (stillCurrent && this.call !== null) await this.end(this.call);
    return unavailable;
  }

  private end(call: PrivateCallV1, stopMedia = true): Promise<void> {
    if (this.ending?.call === call.id) return this.ending.done;
    const leaving = stopMedia ? this.deps.voice.leaveCall(call.id) : undefined;
    const client = this.deps.client();
    const signal = AbortSignal.timeout(RESET_DEADLINE_MS);
    const current = () => this.deps.client() === client && !signal.aborted;
    const finished = Promise.all([leaving, this.hangUp(client, call, current, signal)]).then(() => undefined);
    this.ending = { call: call.id, done: finished };
    return finished.finally(() => {
      if (this.ending?.done === finished) this.ending = undefined;
    });
  }

  private async hangUp(client: ReturnType<Deps['client']>, call: PrivateCallV1, current: () => boolean, signal: AbortSignal): Promise<void> {
    if (client === null) return;
    let op: 'hangupPrivateCall' | 'cancelPrivateCall' | 'declinePrivateCall' = call.state !== 'ringing' ? 'hangupPrivateCall'
      : call.role === 'caller' ? 'cancelPrivateCall' : 'declinePrivateCall';
    let revision = call.revision;
    while (current()) {
      const reply = await client.send({ op, params: { call: call.id }, body: { action_id: randomUUID(), revision }, signal });
      if (reply.kind !== 'answer' || reply.status !== 409) return;
      // Accept can win a race with Cancel or Decline, and the call can
      // become active while Hang up is on its way. Client validated the
      // conflict. It can guide this cleanup, never authorize media.
      const conflict = reply.body as PrivateCallConflictV1 | undefined;
      if (conflict?.code !== 'call_state_changed' || conflict.call.id !== call.id ||
        conflict.call.revision <= revision || !canJoin(conflict.call)) return;
      revision = conflict.call.revision;
      op = 'hangupPrivateCall';
    }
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
