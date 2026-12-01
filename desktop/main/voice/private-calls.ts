// Main owns call actions and the intent to join. The person feed supplies
// current state for this credential and the helper obtains its own grant.
import { randomUUID } from 'node:crypto';
import type { NativeVoiceView, PrivateCallIntent, PrivateCallResult } from '../../../web/src/platform/desktop/bridge.ts';
import {
  privateCallConflictV1, privateCallResponseV1, type PrivateCallV1, type PrivateCallConflictV1, type PrivateCallResponseV1,
} from '../../../web/src/schema/generated.ts';
import { fromServer } from '../../../web/src/schema/validate.ts';
import type { PersonFrame } from '../../../web/src/state/personStream.ts';
import type { Client, Send } from '../api/client.ts';
import { validCallId } from '../../shared/private-call.ts';
import type { VoiceService } from './service.ts';

interface Deps {
  readonly voice: Pick<VoiceService, 'joinCall' | 'leaveCall' | 'leave'>;
  readonly client: () => Pick<Client, 'send'> | null;
  readonly confirmSwitch: () => Promise<boolean>;
  readonly endCompanion: () => Promise<unknown>;
}

const unavailable = { ok: false, problem: 'unavailable' } as const;
const cancelled = { ok: false, problem: 'cancelled' } as const;
// Cleanup has to finish before a profile teardown drops its credential.
const RESET_DEADLINE_MS = 2_000;

type JoinableCall = PrivateCallV1 & { readonly state: 'accepted' | 'active'; readonly selected_here: true };

function canJoin(call: PrivateCallV1 | null): call is JoinableCall {
  return call !== null && call.selected_here && (call.state === 'accepted' || call.state === 'active');
}

export class PrivateCalls {
  private call: PrivateCallV1 | null = null;
  private pending = false;
  private epoch = 0;
  private outgoing: { readonly id: string; readonly current: () => boolean } | null = null;
  private joining: { readonly id: string } | null = null;

  constructor(private readonly deps: Deps) {}

  async reset(): Promise<void> {
    const call = this.localCall();
    const client = this.deps.client();
    const epoch = ++this.epoch;
    this.pending = false;
    this.outgoing = null;
    this.joining = null;
    this.call = null;
    if (call === null) return;
    if (client === null) {
      await this.deps.voice.leaveCall(call.id);
      return;
    }
    // Cleanup belongs to main and can outlive the renderer. The first
    // request and any Hang up after a conflict share one deadline.
    const signal = AbortSignal.timeout(RESET_DEADLINE_MS);
    await this.end(client, call, () => epoch === this.epoch && this.deps.client() === client && !signal.aborted, { signal });
  }

  private localCall(): PrivateCallV1 | null {
    const call = this.call;
    if (canJoin(call)) return call;
    return call?.state === 'ringing' && (call.selected_here || this.joining?.id === call.id) ? call : null;
  }

  // App-level Leave covers channel voice, a call, and a pending switch
  // between them. Stop media and signal the server in parallel.
  async leaveVoice(): ReturnType<VoiceService['leave']> {
    const call = this.localCall();
    const client = this.deps.client();
    const epoch = this.epoch;
    const ending = call === null || client === null ? undefined
      : this.end(client, call, () => epoch === this.epoch && this.deps.client() === client, { stopMedia: false });
    const [view] = await Promise.all([this.deps.voice.leave(), ending]);
    return view;
  }

  observe(person: PersonFrame): void {
    if (person.kind !== 'call') return;
    const { frame } = person;
    switch (frame.schema) {
      case 'conch.private_call_snapshot.v1':
        this.update(frame.call ?? null, true);
        break;
      case 'conch.private_call_ringing.v1':
      case 'conch.private_call_state.v1':
        this.update(frame.call);
        break;
    }
  }

  private update(next: PrivateCallV1 | null, snapshot = false): void {
    if (next !== null && !validCallId(next.id)) return;
    const previous = this.call;
    if (next !== null && previous?.id === next.id && next.revision <= previous.revision) return;
    if (next === null && !snapshot) return;
    this.call = next;
    if (previous !== null && (next?.id !== previous.id || !canJoin(next))) {
      void this.deps.voice.leaveCall(previous.id);
      if (this.outgoing?.id === previous.id && (next?.id !== previous.id || next.state !== 'ringing')) {
        this.outgoing = null;
      }
    }
    this.joinOutgoing();
  }

  private async send(client: Pick<Client, 'send'>, request: Send, current: () => boolean): Promise<{ readonly ok: boolean; readonly call: PrivateCallV1 } | null> {
    if (!current()) return null;
    const answer = await client.send(request);
    if (!current() || answer.kind !== 'answer') return null;
    if (answer.ok && fromServer(privateCallResponseV1)(answer.body).length === 0) {
      return { ok: true, call: (answer.body as PrivateCallResponseV1).call };
    }
    if (answer.status === 409 && fromServer(privateCallConflictV1)(answer.body).length === 0) {
      const conflict = answer.body as PrivateCallConflictV1;
      if (conflict.code === 'call_state_changed') return { ok: false, call: conflict.call };
    }
    return null;
  }

  async act(intent: PrivateCallIntent, documentCurrent: () => boolean): Promise<PrivateCallResult> {
    const client = this.deps.client();
    if (client === null) return unavailable;
    const epoch = this.epoch;
    const current = () => epoch === this.epoch && client === this.deps.client() && documentCurrent();
    if (!current()) return unavailable;
    if (intent.action === 'end') {
      const call = this.localCall();
      if (call?.id !== intent.call) return unavailable;
      return this.end(client, call, current);
    }
    if (intent.action === 'decline' && this.joining?.id === intent.call) {
      const ringing = this.call;
      if (ringing?.id === intent.call && ringing.state === 'ringing' && ringing.role === 'callee') return this.end(client, ringing, current);
    }
    if (this.pending) return unavailable;
    this.pending = true;
    try {
      if (intent.action === 'invite') {
        const previous = this.call;
        const reply = await this.send(client, {
          op: 'privateCallInvite', params: { conversation: intent.conversation }, body: { action_id: randomUUID() },
        }, current);
        if (reply === null) return unavailable;
        if (reply.ok && reply.call.role === 'caller' && reply.call.selected_here) {
          this.outgoing = { id: reply.call.id, current };
        }
        if (this.call === previous || this.call?.id === reply.call.id) this.update(reply.call);
        return reply.ok ? { ok: true, call: reply.call } : unavailable;
      }
      const ring = this.call;
      if (ring?.id !== intent.call || ring.state !== 'ringing' || ring.role !== 'callee') return unavailable;
      const request: Send = {
        op: intent.action === 'answer' ? 'privateCallAnswer' : 'privateCallDecline',
        params: { call: ring.id },
        body: { action_id: randomUUID(), revision: ring.revision },
      };
      if (intent.action === 'decline') {
        const reply = await this.send(client, request, current);
        if (reply !== null && this.call?.id === ring.id) this.update(reply.call);
        return reply?.ok === true ? { ok: true, call: reply.call } : unavailable;
      }
      const attempt = { id: ring.id };
      this.joining = attempt;
      const result: { accepted: PrivateCallV1 | null; asked: boolean } = { accepted: null, asked: false };
      const joinCurrent = () => current() && this.joining === attempt && this.call?.id === ring.id;
      try {
        const joined = await this.deps.voice.joinCall(ring.id, {
          confirm: this.deps.confirmSwitch,
          endCompanion: this.deps.endCompanion,
          current: () => joinCurrent() && (this.call?.state === 'ringing' || result.asked && canJoin(this.call)),
          prepare: async () => {
            if (!joinCurrent() || this.call?.state !== 'ringing') return false;
            result.asked = true;
            const reply = await this.send(client, request, joinCurrent);
            if (reply === null) return false;
            this.update(reply.call);
            if (!reply.ok || !canJoin(this.call)) return false;
            result.accepted = this.call;
            return true;
          },
        });
        if (joined && result.accepted !== null) return { ok: true, call: result.accepted };
        if (result.accepted !== null && joinCurrent()) await this.end(client, result.accepted, current);
        return result.asked ? unavailable : cancelled;
      } finally {
        if (this.joining === attempt) this.joining = null;
      }
    } finally {
      if (epoch === this.epoch) this.pending = false;
      this.joinOutgoing();
    }
  }

  private joinOutgoing(): void {
    const call = this.call;
    const intent = this.outgoing;
    const client = this.deps.client();
    if (this.pending || this.joining !== null || client === null || intent === null || call?.id !== intent.id || !canJoin(call)) return;
    this.outgoing = null;
    if (!intent.current()) return;
    const attempt = { id: call.id };
    this.joining = attempt;
    const current = () => intent.current() && this.joining === attempt && this.call?.id === call.id && canJoin(this.call);
    void this.deps.voice.joinCall(call.id, {
      confirm: this.deps.confirmSwitch, current, endCompanion: this.deps.endCompanion,
    }).then(async (joined) => {
      if (!joined && current()) await this.end(client, this.call ?? call, intent.current);
    }).finally(() => {
      if (this.joining === attempt) this.joining = null;
    }).catch(() => undefined);
  }

  private async end(
    client: Pick<Client, 'send'>,
    call: PrivateCallV1,
    current: () => boolean,
    { stopMedia = true, signal }: { readonly stopMedia?: boolean; readonly signal?: AbortSignal } = {},
  ): Promise<PrivateCallResult> {
    if (this.outgoing?.id === call.id) this.outgoing = null;
    if (this.joining?.id === call.id) this.joining = null;
    const leaving = stopMedia ? this.deps.voice.leaveCall(call.id) : undefined;
    const op = call.state !== 'ringing' ? 'privateCallHangup'
      : call.role === 'caller' ? 'privateCallCancel' : 'privateCallDecline';
    const send = (action: typeof op, revision: number) => this.send(client, {
      op: action, params: { call: call.id }, body: { action_id: randomUUID(), revision },
      ...(signal === undefined ? {} : { signal }),
    }, current);
    let revision = call.revision;
    let reply = await send(op, revision);
    // Accept can win a race with Cancel or Decline, and the call can
    // become active while the Hang up is on its way.
    while (reply?.ok === false && reply.call.id === call.id && reply.call.revision > revision && canJoin(reply.call)) {
      revision = reply.call.revision;
      reply = await send('privateCallHangup', revision);
    }
    await leaving;
    if (reply === null || !current()) return unavailable;
    if (this.call?.id === call.id) this.update(reply.call);
    return reply.ok ? { ok: true, call: reply.call } : unavailable;
  }

  helperState(view: NativeVoiceView): void {
    const call = this.call;
    const client = this.deps.client();
    if (client === null || view.call !== call?.id || !canJoin(call)) return;
    if (view.status === 'lost' || view.status === 'failed' || view.status === 'ended') {
      const epoch = this.epoch;
      void this.end(client, call, () => this.epoch === epoch && this.deps.client() === client, { stopMedia: false });
    }
  }
}
