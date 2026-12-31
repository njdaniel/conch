// Copied from web/src/dm/DmTranscript.tsx (Search) at e0e0440a and adapted for the phone (#3335).
//
// Search within the open conversation: every word, newest first, merged by id
// across the pages. The phone differs from the browser in three things. A hit
// is drawn from the conversation's own copy when it holds one, so an edit or a
// removal shows here too. A hit the transcript holds can be gone to. And the
// button is there only on a server that has the route (hasSearch).
//
// Input: the words, the route, and the messages the conversation holds.
// Output: what the search screen draws. Owns: the words and the hits, in
// memory only, until the conversation is closed. It never logs.
import { merge, ordered, refusalLine, type DmFailure, type DmRefusal, type DmResult, type Held } from './dm';
import type { DMMessageV1, SearchDMMessagesResponseV1 } from './schema/generated';

// What the server takes (internal/server: maxSearchQueryBytes).
export const maxQueryBytes = 256;

// hasSearch is what an answer says about the server: whether it has the route,
// or null when it says nothing. A 404 that names its reason is the route's own,
// about this one conversation.
export function hasSearch(result: DmResult<unknown>): boolean | null {
  if (result.ok) return true;
  switch (result.failure) {
    case 'unsupported':
      return false;
    case 'network':
    case 'rate_limited':
    case 'unauthorized':
    case 'own_sign_in_required':
      return null;
    default:
      return true;
  }
}

// queryOf is what is sent for what was typed. Half a surrogate pair would make
// encodeURIComponent throw.
export const queryOf = (typed: string): string => typed.replace(/[\ud800-\udfff]/gu, '\ufffd').trim();

export function tooLong(typed: string): boolean {
  let bytes = 0;
  for (const letter of queryOf(typed)) {
    const code = letter.codePointAt(0) ?? 0;
    bytes += code < 0x80 ? 1 : code < 0x800 ? 2 : code < 0x10000 ? 3 : 4;
  }
  return bytes > maxQueryBytes;
}

export const canSearch = (typed: string): boolean => queryOf(typed) !== '' && !tooLong(typed);

export interface Hit {
  readonly message: DMMessageV1;
  // The transcript holds it, so it can be shown there.
  readonly loaded: boolean;
}

export interface SearchState {
  readonly open: boolean;
  // What the hits are for; null before the first search.
  readonly query: string | null;
  // Newest first.
  readonly hits: readonly Hit[];
  readonly hasMore: boolean;
  readonly busy: 'first' | 'more' | null;
  readonly problem: string | null;
  // The message the transcript is to show, a new object each time one is
  // chosen.
  readonly target: { readonly id: number } | null;
}

export const noSearch: SearchState = { open: false, query: null, hits: [], hasMore: false, busy: null, problem: null, target: null };

export interface SearchPorts {
  readonly ask: (words: string, before?: number) => Promise<DmResult<SearchDMMessagesResponseV1>>;
  readonly held: () => Held;
  readonly changed: () => void;
  // Says if the refusal ended the conversation.
  readonly failed: (failure: DmFailure) => boolean;
}

export class ConversationSearch {
  private state: SearchState = noSearch;
  private found: Held = new Map();
  private next: number | null = null;
  // Each question is a turn; an answer to an older one is dropped.
  private turn = 0;

  constructor(
    private readonly conversation: number,
    private readonly ports: SearchPorts,
  ) {}

  get isOpen(): boolean {
    return this.state.open;
  }

  // view is the state as it is now, with the conversation's own copies.
  view(): SearchState {
    const held = this.ports.held();
    const live = [...this.found.keys()].flatMap((id) => held.get(id) ?? []);
    const hits = ordered(merge(this.found, live))
      .reverse()
      .filter((m) => m.removed !== true)
      .map((message) => ({ message, loaded: held.has(message.id) }));
    return { ...this.state, hits, hasMore: this.next !== null };
  }

  open(): void {
    this.set({ open: true, target: null });
  }

  // close goes back to the transcript. The hits stay for the next look.
  close(): void {
    this.set({ open: false });
  }

  // show goes to a hit in the transcript, if that holds it.
  show(message: number): void {
    if (this.ports.held().has(message)) this.set({ open: false, target: { id: message } });
  }

  // run starts a new search. What the last one found is gone at once, so no
  // hit ever stands under words it is not for.
  async run(typed: string): Promise<void> {
    if (!canSearch(typed)) return;
    this.found = new Map();
    this.next = null;
    this.set({ query: queryOf(typed), busy: 'first', problem: null });
    await this.ask();
  }

  async more(): Promise<void> {
    if (this.next === null || this.state.busy !== null) return;
    this.set({ busy: 'more', problem: null });
    await this.ask(this.next);
  }

  // clear forgets the words and the hits, and drops an answer on its way.
  clear(): void {
    this.turn++;
    this.found = new Map();
    this.next = null;
    this.state = noSearch;
  }

  private async ask(before?: number): Promise<void> {
    const mine = ++this.turn;
    const result = await this.ports.ask(this.state.query ?? '', before);
    if (mine !== this.turn) return;
    if (!result.ok) {
      if (!this.ports.failed(result.failure)) this.set({ busy: null, problem: searchLine(result) });
      return;
    }
    this.found = merge(this.found, result.value.messages.filter((m) => m.conversation_id === this.conversation));
    const next = result.value.next_before ?? null;
    // A page that does not lead further down would be asked for forever.
    this.next = next !== null && (before === undefined || next < before) ? next : null;
    this.set({ busy: null });
  }

  private set(next: Partial<SearchState>): void {
    this.state = { ...this.state, ...next };
    this.ports.changed();
  }
}

// ---- words

export const tooLongLine = 'That is too long to search for. Use fewer words.';

export function searchLine(refusal: DmRefusal): string {
  if (refusal.failure === 'unsupported') return 'This server cannot search a conversation.';
  return `Search failed. ${refusalLine(refusal, refusal.failure === 'rate_limited' ? 'Wait a moment, then try again.' : 'Try again.')}`;
}

// foundLine is what stands above the hits; null: nothing to say.
export function foundLine(state: SearchState): string | null {
  const { query, hits } = state;
  if (query === null) return null;
  if (state.busy === 'first') return 'Searching…';
  if (hits.length === 0 && !state.hasMore) return state.problem === null ? `Nothing found for “${query}”.` : null;
  const count = `${hits.length} ${hits.length === 1 ? 'message' : 'messages'} found`;
  return state.hasMore ? `${count} so far, the newest first.` : hits.length === 1 ? `${count}.` : `${count}, the newest first.`;
}
