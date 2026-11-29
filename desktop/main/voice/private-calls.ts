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
  readonly voice: Pick<VoiceService, 'joinCall' | 'leaveCall'>;
  readonly client: () => Pick<Client, 'send'> | null;
  readonly confirmSwitch: () => Promise<boolean>;
  readonly endCompanion: () => Promise<unknown>;
}

const unavailable = { ok: false, problem: 'unavailable' } as const;
const cancelled = { ok: false, problem: 'cancelled' } as const;

type JoinableCall = PrivateCallV1 & { readonly state: 'accepted' | 'active'; readonly selected_here: true };

function canJoin(call: PrivateCallV1 | null): call is JoinableCall {
  return call !== null && call.selected_here && (call.state === 'accepted' || call.state === 'active');
}

export class PrivateCalls {
  private call: PrivateCallV1 | null = null;
  private pending = false;
  private epoch = 0;
  private outgoing: { readonly id: string; readonly current: () => boolean } | null = null;
  private joining: string | null = null;

  constructor(private readonly deps: Deps) {}

  reset(): void {
    this.epoch++;
    this.pending = false;
    this.outgoing = null;
    this.joining = null;
    const call = this.call;
    this.call = null;
    if (call !== null) void this.deps.voice.leaveCall(call.id);
  }

  observe(frame: PersonFrame): void {
    switch (frame.kind) {
      case 'call_snapshot':
        this.update(frame.snapshot.call ?? null, true);
        break;
      case 'call_ringing':
        this.update(frame.ringing.call);
        break;
      case 'call_state':
        this.update(frame.state.call);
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
      return { ok: false, call: (answer.body as PrivateCallConflictV1).call };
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
      const call = this.call;
      if (call?.id !== intent.call || !call.selected_here) return unavailable;
      return this.end(client, call, current);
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
      const stillRinging = () => current() && this.call?.id === ring.id && this.call.state === 'ringing';
      const result: { accepted: PrivateCallV1 | null; asked: boolean } = { accepted: null, asked: false };
      const joined = await this.deps.voice.joinCall(ring.id, {
        confirm: this.deps.confirmSwitch,
        endCompanion: this.deps.endCompanion,
        current: () => current() && this.call?.id === ring.id && (this.call.state === 'ringing' || result.asked && canJoin(this.call)),
        prepare: async () => {
          if (!stillRinging()) return false;
          result.asked = true;
          const reply = await this.send(client, request, current);
          if (reply === null || this.call?.id !== ring.id) return false;
          this.update(reply.call);
          if (!reply.ok || !canJoin(this.call)) return false;
          result.accepted = this.call;
          return true;
        },
      });
      if (joined && result.accepted !== null) return { ok: true, call: result.accepted };
      if (result.accepted !== null && current()) await this.end(client, result.accepted, current);
      return result.asked ? unavailable : cancelled;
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
    this.joining = call.id;
    const current = () => intent.current() && this.joining === call.id && this.call?.id === call.id && canJoin(this.call);
    void this.deps.voice.joinCall(call.id, {
      confirm: this.deps.confirmSwitch, current, endCompanion: this.deps.endCompanion,
    }).then(async (joined) => {
      if (!joined && current()) await this.end(client, this.call ?? call, intent.current);
    }).finally(() => {
      if (this.joining === call.id) this.joining = null;
    }).catch(() => undefined);
  }

  private async end(
    client: Pick<Client, 'send'>,
    call: PrivateCallV1,
    current: () => boolean,
    mediaStopped = false,
  ): Promise<PrivateCallResult> {
    if (this.outgoing?.id === call.id) this.outgoing = null;
    if (this.joining === call.id) this.joining = null;
    const leaving = mediaStopped ? undefined : this.deps.voice.leaveCall(call.id);
    const op = call.state === 'ringing' ? 'privateCallCancel' : 'privateCallHangup';
    const send = (revision: number) => this.send(client, {
      op, params: { call: call.id }, body: { action_id: randomUUID(), revision },
    }, current);
    let reply = await send(call.revision);
    if (reply?.ok === false && canJoin(reply.call)) {
      reply = await this.send(client, {
        op: 'privateCallHangup', params: { call: call.id }, body: { action_id: randomUUID(), revision: reply.call.revision },
      }, current);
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
      void this.end(client, call, () => this.epoch === epoch && this.deps.client() === client, true);
    }
  }
}
