// The person's own settings for direct messages (#3336): who can message them
// (GET and PUT /v1/dms/preferences, ADR-017 §3.3), and the words for hiding a
// conversation. Adapted from web/src/dm/DmInbox.tsx at aef390b9. No React and
// no request is made here.
//
// - What is shown as chosen is what the server said last. A choice being saved
//   is shown as being saved, and a refused one leaves the server's.
// - Without an answer nobody knows what the server has, so it is asked.
// - A save belongs to the sign-in, not to the screen: it goes on when the
//   screen is left, and why it failed is kept until a screen has shown it.
// - Another device can change the value and no signal says so. It is read when
//   the settings open and when the app comes back to them.
import type { DmRefusal, DmResult } from './dm';
import type { DMAcceptPolicy, DMPreferencesV1 } from './schema/generated';

export const contactPolicies: readonly { readonly value: DMAcceptPolicy; readonly label: string }[] = [
  { value: 'everyone', label: 'Everyone' },
  { value: 'shared_channel', label: 'People I share a channel with' },
  { value: 'nobody', label: 'Nobody' },
];

export const contactExplanation =
  'This also decides who can call you, and it counts for conversations you already have. Someone you leave out is told only that you can’t be messaged right now. You can still write to them.';

export interface ContactPorts {
  read(): Promise<DmResult<DMPreferencesV1>>;
  save(body: DMPreferencesV1): Promise<DmResult<DMPreferencesV1>>;
}

export interface ContactState {
  // What the server said last; null while that is not known.
  readonly accept: DMAcceptPolicy | null;
  readonly loading: boolean;
  readonly saving: DMAcceptPolicy | null;
  readonly problem: string | null;
}

const unknown: ContactState = { accept: null, loading: false, saving: null, problem: null };

// reason is a refusal in words. The codes are the server's; none of them is
// about another person.
function reason(refusal: DmRefusal): string {
  if (refusal.failure === 'rate_limited') return 'You changed this many times. Wait a moment, then try again.';
  if (refusal.failure === 'forbidden') return 'This sign-in cannot change it.';
  return 'The server refused it.';
}

export class ContactPreference {
  private held: ContactState = unknown;
  // The sign-in the requests belong to.
  private run = 0;
  // Counts reads and saves: an answer that a later one overtook says nothing.
  private asked = 0;
  private screens = 0;

  constructor(
    private readonly ports: ContactPorts,
    private readonly changed: () => void,
  ) {}

  get state(): ContactState {
    return this.held;
  }

  private set(next: ContactState): void {
    this.held = next;
    this.changed();
  }

  // shown says the settings are up; what it returns, that they are gone.
  shown(): () => void {
    this.screens++;
    void this.load(this.held.problem);
    let gone = false;
    return () => {
      if (gone) return;
      gone = true;
      this.screens--;
      this.seen();
    };
  }

  // seen: a screen that showed why a save failed was left.
  seen(): void {
    if (this.held.problem !== null) this.set({ ...this.held, problem: null });
  }

  // resume: the app is back in front.
  resume(): void {
    if (this.screens > 0) void this.load(this.held.problem);
  }

  // load asks the server. Until it answers, nothing is shown as chosen. problem
  // is what is still to be said about an earlier save.
  async load(problem: string | null = null): Promise<void> {
    if (this.held.saving !== null) return;
    const { run } = this;
    const mine = ++this.asked;
    this.set({ ...unknown, loading: true, problem });
    const result = await this.ports.read();
    if (run !== this.run || mine !== this.asked) return;
    this.set(result.ok ? { ...unknown, accept: result.value.accept, problem } : { ...unknown, problem: 'Could not load who can message you.' });
  }

  // save asks the server for a change. One at a time, and only from a value
  // that is known.
  async save(accept: DMAcceptPolicy): Promise<void> {
    const { held, run } = this;
    if (held.accept === null || held.saving !== null || accept === held.accept) return;
    this.asked++;
    this.set({ ...held, saving: accept, problem: null });
    const result = await this.ports.save({ accept });
    if (run !== this.run) return;
    if (result.ok) {
      this.set({ ...unknown, accept: result.value.accept });
      return;
    }
    if (result.failure !== 'network') {
      this.set({ ...unknown, accept: held.accept, problem: `Who can message you was not changed. ${reason(result)}` });
      return;
    }
    // It may have been saved all the same.
    const now = await this.ports.read();
    if (run !== this.run) return;
    if (!now.ok) this.set({ ...unknown, problem: 'No answer from the server. Who can message you may or may not have been changed.' });
    else this.set({ ...unknown, accept: now.value.accept, problem: now.value.accept === accept ? null : 'No answer from the server. Who can message you was not changed.' });
  }

  // clear forgets it: signed out.
  clear(): void {
    this.run++;
    this.asked++;
    this.held = unknown;
  }
}

// ---- hiding a conversation

export const hideExplanation = 'Only your list changes. It comes back with the next message, or when you open it from New message.';

export interface HideState {
  // The conversations being hidden now.
  readonly hiding: ReadonlySet<number>;
  // Why the last one was not hidden, while it is still in the list.
  readonly problem: { readonly conversation: number; readonly line: string } | null;
}

export const noHides: HideState = { hiding: new Set(), problem: null };

export function hideLine(name: string, refusal: DmRefusal): string {
  if (refusal.failure === 'network') return `No answer from the server, so the conversation with ${name} may not be hidden. Check, then try again.`;
  return `The conversation with ${name} was not hidden. ${refusal.failure === 'rate_limited' ? 'Wait a moment, then try again.' : 'The server refused it.'}`;
}
