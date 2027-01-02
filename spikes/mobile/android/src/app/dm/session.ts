// Copied from web/src/dm/useDmInbox.ts, web/src/dm/useDmTranscript.ts and the
// `live` part of web/src/dm/api.ts at aef390b9 and adapted for the phone
// (#3332): there they are React hooks, here plain objects over ports (the API
// client, a clock), so that the unit tests drive them without React Native.
// No React and no SDK is imported here.
//
// DmSession is one sign-in's direct messages: the inbox, the block list, the
// open conversation and the per-person stream that keeps them current.
//
//  - In memory only (ADR-016's amendment, item 1). end() forgets everything;
//    the client calls it whenever the bearer is forgotten: sign-out, a 401, a
//    revoked credential. An answer that arrives after that is dropped.
//  - Live only while the app is in front. JavaScript timers pause in the
//    background, so leaving the front closes the stream, and coming back
//    opens it, reads the inbox again and asks the open conversation for what
//    changed since the last revision it holds. Nothing is missed or doubled.
//  - The stream opens after the first inbox read succeeded. A sign-in the
//    server's DM guard refuses therefore never opens a socket, and the client
//    asks for nothing more with it.
//  - It never logs. The client notes a route's name and its status.
import type { Clock } from '../../logic/clock';
import { BlockList, withoutBlocked } from '../../logic/blocks';
import {
  advance,
  bodyOf,
  byRecent,
  against,
  canRetry,
  canSave,
  canSend,
  changeLine,
  dmWords,
  fitOf,
  isSaved,
  leftOf,
  maxAttached,
  merge,
  mergeRow,
  mergeRows,
  mixedAxes,
  nothingAttached,
  ordered,
  peerName,
  peopleOf,
  readRow,
  revisionOf,
  settle,
  uploading,
  uploadLine,
  type Attachment,
  type Change,
  type Composing,
  type DmFailure,
  type DmRefusal,
  type DmResult,
  type Held,
  type Pending,
  type Person,
  type Picture,
} from '../../logic/dm';
import { ContactPreference, hideLine, noHides, type HideState } from '../../logic/dmSettings';
import { ConversationSearch, hasSearch, noSearch, type SearchState } from '../../logic/dmSearch';
import { maxDelay, PersonStream, type PersonEvent } from '../../logic/personStream';
import type { ChannelMemberV1, DMConversationV1, DMMessageV1, DMReadStateV1, DMSnapshotV1 } from '../../logic/schema/generated';
import type { ApiClient } from '../client';
import { PictureViewer, type PicturePort } from './pictures';

export type DmClient = Pick<
  ApiClient,
  | 'whoami'
  | 'setDmState'
  | 'dmPreferences'
  | 'putDmPreferences'
  | 'putBlock'
  | 'deleteBlock'
  | 'channels'
  | 'members'
  | 'dmSnapshot'
  | 'listDms'
  | 'openDm'
  | 'getDm'
  | 'listDmMessages'
  | 'listDmChanges'
  | 'searchDmMessages'
  | 'postDmMessage'
  | 'editDmMessage'
  | 'removeDmMessage'
  | 'uploadDmFile'
  | 'dmFile'
  | 'dmFileContent'
  | 'markDmRead'
  | 'listBlocks'
  | 'openPersonSocket'
>;

export interface DmSessionOptions {
  readonly api: DmClient;
  readonly clock: Clock;
  // One value per send, never the same twice (the server stores a message
  // once per nonce).
  readonly nonce: () => string;
  readonly now: () => Date;
  readonly pictures: PicturePort;
}

// Why this sign-in has no direct messages. All are final for it.
export type DmEnd = 'own_sign_in_required' | 'forbidden' | 'unsupported';

export interface InboxState {
  readonly status: 'loading' | 'ready' | 'failed' | DmEnd;
  // The newest message first; blocked people and hidden conversations absent.
  readonly conversations: readonly DMConversationV1[];
  readonly unread: number;
  // The server's word on whether this person may send at all.
  readonly enabled: boolean;
  // The live connection was lost and is not back.
  readonly lost: boolean;
}

export interface PeopleResult {
  readonly people: readonly Person[];
  // Some channel's members could not be read, so people may be missing.
  readonly incomplete: boolean;
}

// A failed read is tried again after this long, and without a live connection
// everything is asked again this often.
export const retryAfter = 5_000;
export const pollEvery = 15_000;
// How often the block list is asked while a direct message screen is shown,
// beside the signal on the person stream (logic/blocks.ts says why).
export const blocksEvery = 60_000;

const emptyInbox: InboxState = { status: 'loading', conversations: [], unread: 0, enabled: true, lost: false };

const isEnd = (failure: DmFailure): failure is DmEnd => failure === 'own_sign_in_required' || failure === 'forbidden' || failure === 'unsupported';

class Listeners {
  private readonly all = new Set<() => void>();

  readonly subscribe = (listener: () => void): (() => void) => {
    this.all.add(listener);
    return () => {
      this.all.delete(listener);
    };
  };

  tell(): void {
    for (const listener of [...this.all]) listener();
  }
}

export class DmSession {
  readonly blocks: BlockList;
  // Who can message this person (#3336).
  readonly contact: ContactPreference;
  // The calls issue listens here too.
  readonly stream: PersonStream;
  // Bound, so a screen can hand it to useSyncExternalStore.
  readonly subscribe: (listener: () => void) => () => void;

  private readonly api: DmClient;
  private readonly clock: Clock;
  private readonly nonce: () => string;
  private readonly now: () => Date;
  private readonly pictures: PicturePort;
  private readonly listeners = new Listeners();
  // Each sign-in is a run of its own; null is signed out. What an older run
  // asked for is dropped when it answers.
  private run: object | null = null;
  private viewer = -1;
  private front = false;
  // The first inbox read of this run succeeded.
  private admitted = false;
  private screens = 0;
  private inbox: InboxState = emptyInbox;
  private shown: InboxState = emptyInbox;
  private rows: readonly DMConversationV1[] = [];
  // Counts what changed the rows; a read that one overtook is made again.
  private version = 0;
  private reading = false;
  private readAgain = false;
  private open: Conversation | null = null;
  private hides: HideState = noHides;
  // Sends and drafts by conversation, kept while the person is elsewhere.
  private readonly sends = new Map<number, readonly Pending[]>();
  private readonly drafts = new Map<number, string>();
  // An edit that was open when its conversation was left, kept as the drafts
  // are: a notification can lead away in the middle of one (#3338).
  private readonly edits = new Map<number, Change>();
  // The pictures attached to a message not sent yet, kept as the drafts are.
  private readonly composing = new Map<number, Composing>();
  private readonly uploads = new Map<string, AbortController>();
  private picking = false;
  // The line about location data has been up beside a picture that could be
  // sent. Once per sign-in: the app stores nothing to remember it longer.
  private toldLocation = false;
  // Whether this server can search a conversation (#3335). null: it has not
  // said yet. Asked once per sign-in.
  private searchable: boolean | null = null;
  private probing = false;
  private readonly timers = new Map<string, unknown>();

  constructor(options: DmSessionOptions) {
    this.api = options.api;
    this.clock = options.clock;
    this.nonce = options.nonce;
    this.now = options.now;
    this.pictures = options.pictures;
    this.subscribe = this.listeners.subscribe;
    this.blocks = new BlockList(
      () => this.api.listBlocks(),
      options.clock,
      () => {
        this.changed();
      },
      () => this.live,
      {
        block: (id) => this.personal(this.api.putBlock(id)),
        unblock: (id) => this.personal(this.api.deleteBlock(id)),
      },
    );
    this.contact = new ContactPreference(
      {
        read: () => this.personal(this.api.dmPreferences()),
        save: (body) => this.personal(this.api.putDmPreferences(body)),
      },
      () => {
        this.listeners.tell();
      },
    );
    this.stream = new PersonStream({ open: (events) => this.api.openPersonSocket(events), clock: options.clock });
    this.stream.subscribe((event) => {
      this.onStream(event);
    });
  }

  // ---- the sign-in

  start(viewer: number): void {
    this.end();
    this.run = {};
    this.viewer = viewer;
    if (this.front) this.resume();
  }

  // end forgets everything there is about direct messages.
  end(): void {
    this.run = null;
    this.viewer = -1;
    this.admitted = false;
    this.stream.stop();
    this.blocks.clear();
    this.contact.clear();
    this.hides = noHides;
    this.clearTimers();
    this.version++;
    this.reading = false;
    this.readAgain = false;
    this.rows = [];
    this.inbox = emptyInbox;
    this.sends.clear();
    this.drafts.clear();
    this.edits.clear();
    this.composing.clear();
    for (const upload of this.uploads.values()) upload.abort();
    this.uploads.clear();
    if (this.picking) this.pictures.cancel();
    this.picking = false;
    this.toldLocation = false;
    this.searchable = null;
    this.probing = false;
    const { open } = this;
    this.open = null;
    open?.forget();
    this.changed();
  }

  // setFront follows the app: in front, or not.
  setFront(front: boolean): void {
    if (front === this.front) return;
    this.front = front;
    if (this.run === null) return;
    if (front) this.resume();
    else {
      this.stream.stop();
      this.blocks.pause();
      this.clearTimers();
    }
  }

  get me(): number {
    return this.viewer;
  }

  private get ended(): boolean {
    return isEnd(this.inbox.status as DmFailure);
  }

  // live is whether anything may be asked for now.
  private get live(): boolean {
    return this.run !== null && this.front && !this.ended;
  }

  private resume(): void {
    if (!this.live) return;
    void this.blocks.refresh();
    void this.refresh();
    if (this.admitted) this.stream.start();
    this.open?.resume();
    void this.probeSearch();
    this.contact.resume();
    this.tick();
    this.tickBlocks();
  }

  // ---- timers, all of them only while the app is in front

  private later(name: string, ms: number, act: () => void): void {
    if (this.timers.has(name) || !this.live) return;
    this.timers.set(
      name,
      this.clock.setTimeout(() => {
        this.timers.delete(name);
        if (this.live) act();
      }, ms),
    );
  }

  private clearTimers(): void {
    for (const timer of this.timers.values()) this.clock.clearTimeout(timer);
    this.timers.clear();
  }

  // Without a live connection, and while the server has direct messages off
  // (it sends no live change then), everything is asked for at an interval.
  private tick(): void {
    this.later('poll', pollEvery, () => {
      if (this.stream.status !== 'open' || !this.inbox.enabled) {
        void this.refresh();
        this.open?.sync();
      }
      this.tick();
    });
  }

  private tickBlocks(): void {
    if (this.screens === 0) return;
    this.later('blocks', blocksEvery, () => {
      if (this.screens === 0) return;
      void this.blocks.refresh();
      this.tickBlocks();
    });
  }

  // screenShown says a direct message screen is up; what it returns, that it
  // is gone.
  screenShown(): () => void {
    this.screens++;
    if (this.live) void this.blocks.refresh();
    this.tickBlocks();
    let gone = false;
    return () => {
      if (gone) return;
      gone = true;
      this.screens--;
    };
  }

  // ---- the stream

  private onStream(event: PersonEvent): void {
    if (this.run === null) return;
    switch (event.type) {
      case 'connecting':
        return;
      case 'open':
        this.set({ lost: false });
        this.open?.connected();
        // It may have changed while nobody was told.
        void this.blocks.refresh();
        return;
      case 'disconnected':
        this.set({ lost: true });
        return;
      case 'accessLost':
        this.set({ lost: true });
        void this.revalidate();
        return;
      case 'frame':
        break;
    }
    const { frame } = event;
    switch (frame.kind) {
      case 'snapshot':
        void this.apply(frame.snapshot, ++this.version);
        this.open?.onSnapshot(frame.snapshot);
        return;
      case 'message':
        this.onMessage(frame.message);
        return;
      case 'changed':
        void this.refresh();
        if (frame.changed.conversation_id === this.open?.id) this.open.sync();
        return;
      case 'blocks_changed':
        void this.blocks.refresh();
        return;
      case 'hello':
      case 'call':
        return;
    }
  }

  // The server ended the stream. A dead credential is a 401 here, which signs
  // out; with a live one the stream is tried again after the longest wait.
  private async revalidate(): Promise<void> {
    const { run } = this;
    await this.api.whoami();
    if (run !== this.run) return;
    this.later('stream', maxDelay, () => {
      this.stream.start();
    });
  }

  private onMessage(message: DMMessageV1): void {
    if (message.conversation_id === this.open?.id) this.open.onMessage(message);
    const row = this.rows.find((c) => c.id === message.conversation_id);
    if (fitOf(row, message) === 'duplicate') return;
    const rows = advance(this.rows, message);
    if (rows === null) {
      void this.refresh();
      return;
    }
    this.version++;
    this.setRows(rows);
  }

  // ---- the inbox

  get state(): InboxState {
    return this.shown;
  }

  // refresh reads the inbox. A read that something overtook is made again, so
  // what is shown is never older than what the app was already told.
  async refresh(): Promise<void> {
    if (!this.live) return;
    this.readAgain = true;
    if (this.reading) return;
    const { run } = this;
    this.reading = true;
    while (this.readAgain) {
      this.readAgain = false;
      const version = ++this.version;
      const result = await this.api.dmSnapshot();
      if (run !== this.run) return;
      if (version !== this.version) {
        // A failure says nothing new: it goes through the retry.
        if (result.ok) {
          this.readAgain = true;
          continue;
        }
      }
      if (result.ok) await this.apply(result.value, version);
      else this.failed(result.failure);
      if (run !== this.run) return;
    }
    this.reading = false;
  }

  // apply takes a snapshot, read or pushed. It holds a bounded number of
  // conversations; past that the rest is read page by page.
  private async apply(snapshot: DMSnapshotV1, version: number): Promise<void> {
    const { run } = this;
    const overtaken = (): boolean => run !== this.run || version !== this.version;
    const rows = new Map(snapshot.conversations.map((c) => [c.id, c]));
    if (snapshot.more) {
      for (const state of ['open', 'archived'] as const) {
        let cursor: string | undefined;
        const seen = new Set<string>();
        do {
          const page = await this.api.listDms(state, cursor);
          if (overtaken()) {
            if (run === this.run) void this.refresh();
            return;
          }
          if (!page.ok) {
            this.failed(page.failure);
            return;
          }
          for (const c of page.value.conversations) if ((rows.get(c.id)?.revision ?? 0) <= c.revision) rows.set(c.id, c);
          cursor = page.value.next_cursor;
          if (cursor !== undefined && seen.has(cursor)) {
            this.failed('network');
            return;
          }
          if (cursor !== undefined) seen.add(cursor);
        } while (cursor !== undefined);
      }
    }
    const incoming = [...rows.values()];
    const mixed = incoming.some((c) => mixedAxes(this.rows.find((h) => h.id === c.id), c));
    this.rows = mergeRows(this.rows, incoming);
    this.open?.rowChanged();
    this.set({ status: 'ready', enabled: snapshot.dms_enabled });
    if (mixed) this.retrySoon();
    if (!this.admitted) {
      this.admitted = true;
      if (this.live) this.stream.start();
    }
  }

  private retrySoon(): void {
    this.later('inbox', retryAfter, () => void this.refresh());
  }

  private failed(failure: DmFailure): void {
    if (failure === 'unauthorized') return; // The client has signed out.
    if (isEnd(failure)) {
      this.finish(failure);
      return;
    }
    if (this.inbox.status !== 'ready') this.set({ status: 'failed' });
    this.retrySoon();
  }

  // finish: this sign-in has no direct messages. Nothing is asked again.
  private finish(status: DmEnd): void {
    this.stream.stop();
    this.blocks.pause();
    this.clearTimers();
    this.version++;
    this.readAgain = false;
    this.rows = [];
    this.inbox = { ...emptyInbox, status };
    const { open } = this;
    this.open = null;
    open?.forget();
    this.changed();
  }

  private setRows(rows: readonly DMConversationV1[]): void {
    this.rows = rows;
    this.changed();
  }

  private set(next: Partial<Pick<InboxState, 'status' | 'enabled' | 'lost'>>): void {
    this.inbox = { ...this.inbox, ...next };
    this.changed();
  }

  // changed works out what the screens see: nothing until it is known who is
  // blocked, then the rows without them.
  private changed(): void {
    // Hidden after all, or gone: there is nothing left to say about it.
    const { problem } = this.hides;
    if (problem !== null && !this.rows.some((c) => c.id === problem.conversation)) this.hides = { ...this.hides, problem: null };
    const { blocked, loaded, failed } = this.blocks.state;
    const known = loaded || this.inbox.status !== 'ready';
    const status = known ? this.inbox.status : failed ? 'failed' : 'loading';
    const conversations = status === 'ready' ? withoutBlocked(blocked, this.rows, (c) => c.peer_id) : [];
    this.shown = { ...this.inbox, status, conversations, unread: conversations.reduce((sum, c) => sum + c.unread, 0) };
    this.open?.changed();
    this.listeners.tell();
  }

  // ---- the person's own settings (#3336)

  // personal makes one of their requests, and ends direct messages when the
  // answer says that this sign-in has none (ADR-017 Decision 7).
  private async personal<T>(request: Promise<DmResult<T>>): Promise<DmResult<T>> {
    const { run } = this;
    const result = await request;
    if (!result.ok && result.failure === 'own_sign_in_required' && run !== null && run === this.run && !this.ended) this.finish(result.failure);
    return result;
  }

  get hidden(): HideState {
    return this.hides;
  }

  // hide takes a conversation out of the person's own list. It leaves with the
  // server's answer, and the server brings it back with the next message.
  async hide(id: number): Promise<void> {
    const { run } = this;
    const row = this.rows.find((c) => c.id === id);
    if (run === null || row === undefined || this.hides.hiding.has(id)) return;
    this.hides = { hiding: new Set([...this.hides.hiding, id]), problem: null };
    this.changed();
    const result = await this.personal(this.api.setDmState(id, 'hidden'));
    if (run !== this.run) return;
    const hiding = new Set([...this.hides.hiding].filter((other) => other !== id));
    this.hides = { hiding, problem: result.ok ? this.hides.problem : { conversation: id, line: hideLine(peerName(row), result) } };
    if (result.ok) {
      // A read under way may be older than this, so it is made again. And a
      // message that came meanwhile has already brought the conversation back.
      this.version++;
      this.rows = this.rows.filter((c) => c.id !== id || c.revision > result.value.revision);
    }
    this.changed();
    void this.refresh();
  }

  // hideSeen: the screen that showed why a conversation was not hidden was left.
  hideSeen(): void {
    if (this.hides.problem === null) return;
    this.hides = { ...this.hides, problem: null };
    this.changed();
  }

  // tryAgain is the button under "could not load".
  tryAgain(): void {
    if (!this.blocks.state.loaded) void this.blocks.refresh();
    void this.refresh();
  }

  // ---- people

  // people is who "New message" offers, from the member lists of the channels
  // this person sees. null: nothing could be read.
  async people(): Promise<PeopleResult | null> {
    const { run, viewer } = this;
    const channels = await this.api.channels();
    if (run !== this.run || !channels.ok) return null;
    const names = channels.value.channels.filter((c) => c.archived_at === undefined).map((c) => c.name);
    const lists: (readonly ChannelMemberV1[])[] = [];
    let missed = 0;
    // A few at a time: a server can have many channels.
    const next = async (): Promise<void> => {
      for (let name = names.shift(); name !== undefined; name = names.shift()) {
        const members = await this.api.members(name);
        if (run !== this.run) return;
        if (members.ok) lists.push(members.value.members);
        else missed++;
      }
    };
    await Promise.all([next(), next(), next(), next()]);
    if (run !== this.run || (lists.length === 0 && missed > 0)) return null;
    return { people: peopleOf(lists, viewer), incomplete: missed > 0 };
  }

  // openWith opens or resumes the conversation with a person. The other side
  // sees nothing of it until a message is sent.
  async openWith(peer: number): Promise<DmResult<DMConversationV1>> {
    const { run } = this;
    const result = await this.api.openDm(peer);
    if (run !== this.run) return { ok: false, failure: 'unauthorized' };
    if (result.ok) {
      this.version++;
      const row = mergeRow(this.rows.find((c) => c.id === result.value.id), result.value);
      this.setRows([...this.rows.filter((c) => c.id !== row.id), row].sort(byRecent));
    } else if (result.failure === 'own_sign_in_required') this.finish(result.failure);
    else if (result.failure === 'unavailable') void this.blocks.refresh();
    else if (result.failure === 'dms_off') void this.refresh();
    return result;
  }

  // ---- the open conversation

  // conversation opens one; a screen closes it when it goes away. There is one
  // at a time.
  conversation(id: number): Conversation {
    this.open?.close();
    const { run } = this;
    const conversation: Conversation = new Conversation(id, {
      api: this.api,
      pictures: this.pictures,
      composing: () => this.composing.get(id) ?? nothingAttached,
      setComposing: (next) => {
        this.setComposing(id, next);
      },
      edit: () => this.edits.get(id) ?? null,
      keepEdit: (edit) => {
        if (edit === null) this.edits.delete(id);
        else if (this.run !== null) this.edits.set(id, edit);
      },
      viewer: this.viewer,
      now: this.now,
      nonce: this.nonce,
      front: () => this.live && this.open === conversation,
      row: () => this.rows.find((c) => c.id === id),
      inbox: () => this.inbox,
      blocked: (peer) => this.blocks.state.blocked.has(peer),
      sends: () => this.sends.get(id) ?? [],
      setSends: (next) => {
        if (next.length === 0) this.sends.delete(id);
        else this.sends.set(id, next);
        if (this.open?.id === id) this.open.changed();
      },
      later: (act) => {
        this.later('conversation', retryAfter, act);
      },
      loaded: () => void this.probeSearch(),
      searchMissing: () => {
        this.setSearchable(false);
      },
      read: (mark) => {
        this.version++;
        this.setRows(readRow(this.rows, mark));
      },
      refused: (failure) => {
        this.refused(failure);
      },
      stored: (message) => {
        this.onMessage(message);
      },
      saved: (edit, message) => {
        if (run === null || run !== this.run) return;
        if (isSaved(this.edits.get(id), edit)) this.edits.delete(id);
        if (this.open?.id === id) this.open.saved(edit);
        this.onMessage(message);
      },
      closed: () => {
        if (this.open === conversation) this.open = null;
      },
    });
    this.open = conversation;
    conversation.resume();
    return conversation;
  }

  // show says whether this conversation is the one that is open, and puts it in
  // front of its search: a notification asks for it (#3338).
  show(id: number): boolean {
    if (this.open?.id !== id || this.open.state.status === 'gone') return false;
    this.closeSearch();
    return true;
  }

  // ---- searching it (#3335)

  // canSearch: the server has said that it has the route.
  get canSearch(): boolean {
    return this.searchable === true;
  }

  openSearch(): void {
    this.open?.search.open();
  }

  // closeSearch goes back from the search to its conversation, and says if
  // there was one to close.
  closeSearch(): boolean {
    const search = this.open?.search;
    if (search?.isOpen !== true) return false;
    search.close();
    return true;
  }

  // probeSearch asks the route without any words, which a server that has it
  // refuses before it looks at anything. Without an answer it is asked again
  // later: only a server that says so is one without search.
  private async probeSearch(): Promise<void> {
    const { run, open } = this;
    if (this.searchable !== null || this.probing || !this.live || open?.state.status !== 'ready') return;
    this.probing = true;
    const result = await this.api.searchDmMessages(open.id, '');
    if (run !== this.run) return;
    this.probing = false;
    const has = hasSearch(result);
    if (has !== null) this.setSearchable(has);
    else if (!result.ok) {
      this.refused(result.failure);
      this.later('search', pollEvery, () => void this.probeSearch());
    }
  }

  private setSearchable(has: boolean): void {
    this.searchable = has;
    this.listeners.tell();
  }

  draft(id: number): string {
    return this.drafts.get(id) ?? '';
  }

  setDraft(id: number, text: string): void {
    if (this.run === null || text === '') this.drafts.delete(id);
    else this.drafts.set(id, text);
  }

  // ---- attaching a picture (#3334)

  // attach lets the person choose a picture and uploads it at once. It stays
  // with the conversation's draft, whatever screen is up; the text of the
  // draft is never touched, whatever becomes of the picture.
  async attach(id: number): Promise<void> {
    const { run } = this;
    const before = this.composing.get(id) ?? nothingAttached;
    if (run === null || this.picking || uploading(before) || before.attached.length >= maxAttached) return;
    this.picking = true;
    this.change(id, (c) => ({ ...c, choosing: true, problem: null }));
    const picked = await this.pictures.pick();
    if (run !== this.run) {
      if (picked.status === 'picked') this.pictures.release(picked.bytes);
      return;
    }
    this.picking = false;
    this.change(id, (c) => ({ ...c, choosing: false }));
    if (picked.status !== 'picked') {
      this.change(id, (c) => ({ ...c, problem: picked.status === 'none' ? null : dmWords[picked.status] }));
      return;
    }
    const { name, type, bytes } = picked;
    const key = this.nonce();
    const upload = new AbortController();
    this.uploads.set(key, upload);
    this.change(id, (c) => ({ ...c, attached: [...c.attached, { key, name }], problem: null, location: c.location || !this.toldLocation }));
    // The small copy and the upload read the same bytes, and neither waits for
    // the other.
    const [, result] = await Promise.all([
      this.pictures.preview(bytes).then((preview) => {
        if (run === this.run && preview !== null) this.attachment(id, key, { preview });
      }),
      this.api.uploadDmFile(id, name, type, bytes, upload.signal),
    ]);
    this.pictures.release(bytes);
    // Signed out, or taken off again while it was on its way.
    if (run !== this.run || !this.uploads.delete(key)) return;
    if (result.ok) {
      this.toldLocation = true;
      this.attachment(id, key, { file: result.value.id });
      return;
    }
    this.change(id, (c) => ({ ...c, attached: c.attached.filter((a) => a.key !== key), problem: uploadLine(name, result) }));
    this.refused(result.failure);
  }

  // detach takes a picture off the draft again, uploaded or not. The server
  // deletes an upload nobody sent.
  detach(id: number, key: string): void {
    this.uploads.get(key)?.abort();
    this.uploads.delete(key);
    this.change(id, (c) => ({ ...c, attached: c.attached.filter((a) => a.key !== key), problem: null }));
  }

  private attachment(id: number, key: string, more: Partial<Attachment>): void {
    this.change(id, (c) => ({ ...c, attached: c.attached.map((a) => (a.key === key ? { ...a, ...more } : a)) }));
  }

  private change(id: number, next: (c: Composing) => Composing): void {
    this.setComposing(id, next(this.composing.get(id) ?? nothingAttached));
  }

  private setComposing(id: number, next: Composing): void {
    if (next.attached.length > 0 || next.problem !== null || next.choosing) this.composing.set(id, next.attached.length > 0 ? next : { ...next, location: false });
    else this.composing.delete(id);
    if (this.open?.id === id) this.open.changed();
  }

  // refused is what a refusal says about more than the request refused.
  private refused(failure: DmFailure): void {
    if (failure === 'own_sign_in_required') this.finish(failure);
    // Whether this is one's own block, or the switch, the server's lists say.
    else if (failure === 'unavailable') void this.blocks.refresh();
    else if (failure === 'dms_off') void this.refresh();
  }
}

interface ConversationPorts {
  readonly api: DmClient;
  readonly pictures: PicturePort;
  readonly composing: () => Composing;
  readonly setComposing: (next: Composing) => void;
  // The edit that was open when this conversation was last left.
  readonly edit: () => Change | null;
  readonly keepEdit: (edit: Change | null) => void;
  readonly viewer: number;
  readonly now: () => Date;
  readonly nonce: () => string;
  // The app is in front, signed in, and this is the conversation shown.
  readonly front: () => boolean;
  readonly row: () => DMConversationV1 | undefined;
  readonly inbox: () => InboxState;
  readonly blocked: (peer: number) => boolean;
  readonly sends: () => readonly Pending[];
  readonly setSends: (next: readonly Pending[]) => void;
  readonly later: (act: () => void) => void;
  // The conversation was read, so it is one that can be asked about.
  readonly loaded: () => void;
  // The server has no search after all.
  readonly searchMissing: () => void;
  readonly read: (mark: DMReadStateV1) => void;
  readonly refused: (failure: DmFailure) => void;
  // The server stored a send. This conversation may have been closed and
  // opened again since, so the session hands it to the one now open.
  readonly stored: (message: DMMessageV1) => void;
  // An edit was saved after this conversation was left.
  readonly saved: (edit: Change, message: DMMessageV1) => void;
  readonly closed: () => void;
}

export interface ConversationState {
  readonly status: 'loading' | 'ready' | 'failed' | 'gone';
  readonly conversation: DMConversationV1 | null;
  // Oldest first.
  readonly messages: readonly DMMessageV1[];
  readonly pending: readonly Pending[];
  // The pictures of the message being written, and those of the messages.
  readonly composing: Composing;
  readonly pictures: ReadonlyMap<number, Picture>;
  // One's own message being edited or removed.
  readonly change: Change | null;
  readonly search: SearchState;
  readonly hasOlder: boolean;
  readonly loadingOlder: boolean;
  readonly olderFailed: boolean;
  // Why there is no composer, when there is none.
  readonly closed: 'blocked' | 'off' | null;
  readonly canWrite: boolean;
}

const emptyConversation: ConversationState = {
  status: 'loading',
  conversation: null,
  messages: [],
  pending: [],
  composing: nothingAttached,
  pictures: new Map(),
  change: null,
  search: noSearch,
  hasOlder: false,
  loadingOlder: false,
  olderFailed: false,
  closed: null,
  canWrite: false,
};

// Conversation is the one conversation on the screen.
export class Conversation {
  readonly subscribe: (listener: () => void) => () => void;
  readonly search: ConversationSearch;

  private readonly listeners = new Listeners();
  private status: ConversationState['status'] = 'loading';
  private info: DMConversationV1 | null = null;
  private held: Held = new Map();
  private older: number | null = null;
  private loadingOlder = false;
  private olderFailed = false;
  private lastRead = 0;
  // The highest revision up to which nothing is missing. Only the first read
  // and the changes route move it: a live message or a send's answer can be
  // ahead of changes the app has not seen.
  private after: number | null = null;
  private loading = false;
  private catching = false;
  private catchAgain = false;
  // The message the last read mark named, while it is out or after it landed.
  private marked = 0;
  private forgotten = false;
  private shown: ConversationState = emptyConversation;
  private readonly viewer: PictureViewer;
  private changing: Change | null = null;

  constructor(
    readonly id: number,
    private readonly ports: ConversationPorts,
  ) {
    this.subscribe = this.listeners.subscribe;
    this.viewer = new PictureViewer(id, {
      api: ports.api,
      port: ports.pictures,
      refused: (refusal) => this.fail(refusal.failure),
      changed: () => {
        this.changed();
      },
    });
    this.search = new ConversationSearch(id, {
      ask: (words, before) => ports.api.searchDmMessages(id, words, before),
      held: () => this.held,
      changed: () => {
        this.changed();
      },
      failed: (failure) => {
        if (failure === 'unsupported') ports.searchMissing();
        return this.fail(failure);
      },
    });
    this.changed();
  }

  get state(): ConversationState {
    return this.shown;
  }

  // close: the screen is gone. An edit with something typed waits for the
  // conversation to be opened again, also when this one was being read again or
  // could not be. Before the first read, one from last time still waits.
  close(): void {
    const left = leftOf(this.changing);
    if (!this.forgotten && (left !== null || this.status === 'ready')) this.ports.keepEdit(left);
    this.forget();
    this.ports.closed();
  }

  // forget drops every message, and every answer still on its way.
  forget(): void {
    this.forgotten = true;
    this.held = new Map();
    this.info = null;
    this.viewer.close();
    this.search.clear();
    this.changing = null;
    this.status = 'gone';
    this.shown = { ...emptyConversation, status: 'gone' };
    this.listeners.tell();
  }

  changed(): void {
    if (this.forgotten) return;
    const { info } = this;
    const blocked = info !== null && this.ports.blocked(info.peer_id);
    const closed = blocked ? 'blocked' : this.ports.inbox().enabled ? null : 'off';
    // An edit is a write; a removal is always allowed (as in the browser).
    if (closed !== null && this.changing?.kind === 'edit') this.changing = null;
    if (this.changing !== null && this.status === 'ready') this.changing = against(this.changing, this.held.get(this.changing.message));
    this.shown = {
      status: this.status,
      conversation: info,
      messages: this.status === 'ready' ? ordered(this.held) : [],
      pending: this.ports.sends(),
      composing: this.ports.composing(),
      pictures: this.viewer.all,
      change: this.changing,
      search: this.search.view(),
      hasOlder: this.older !== null,
      loadingOlder: this.loadingOlder,
      olderFailed: this.olderFailed,
      closed,
      canWrite: this.status === 'ready' && closed === null,
    };
    this.listeners.tell();
    this.markRead();
  }

  // rowChanged: the inbox has the server's newer copy of this conversation.
  rowChanged(): void {
    const row = this.ports.row();
    if (this.info === null || row === undefined) return;
    this.info = { ...row, ...(row.peer_name === undefined && this.info.peer_name !== undefined ? { peer_name: this.info.peer_name } : {}) };
  }

  // ---- reading

  // resume: the screen opened, or the app is back in front.
  resume(): void {
    this.sync();
    this.markRead();
    this.viewer.again();
  }

  // connected: the live connection is back, so what failed without one is
  // tried again.
  connected(): void {
    this.viewer.again();
  }

  // showPicture says a row shows the file; what it returns, that it is gone.
  showPicture(file: number): () => void {
    return this.viewer.show(file);
  }

  retryPicture(file: number): void {
    this.viewer.retry(file);
  }

  // sync asks for whatever is missing.
  sync(): void {
    if (this.forgotten || !this.ports.front()) return;
    if (this.after === null) void this.load();
    else void this.catchUp();
  }

  // reload is the button under "could not load".
  reload(): void {
    this.after = null;
    this.status = 'loading';
    this.changed();
    void this.load();
  }

  private async load(): Promise<void> {
    if (this.loading || this.forgotten) return;
    this.loading = true;
    // The revision first, then the history: a change between the two is then
    // above the revision and is asked for, never lost.
    const info = await this.ports.api.getDm(this.id);
    const page = info.ok && !this.forgotten ? await this.ports.api.listDmMessages(this.id) : null;
    this.loading = false;
    if (this.forgotten) return;
    if (!info.ok || page === null) {
      this.loadFailed(info.ok ? 'network' : info.failure);
      return;
    }
    if (!page.ok) {
      this.loadFailed(page.failure);
      return;
    }
    this.status = 'ready';
    this.info = info.value;
    this.after = info.value.revision;
    this.older = page.value.next_before ?? null;
    this.lastRead = Math.max(this.lastRead, info.value.last_read_id);
    this.changing ??= this.ports.edit();
    this.ports.keepEdit(null);
    this.take(page.value.messages);
    this.ports.loaded();
    if (this.catchAgain || revisionOf([...this.held.values()], 0) > this.after) void this.catchUp();
  }

  private loadFailed(failure: DmFailure): void {
    if (this.fail(failure)) return;
    this.status = 'failed';
    this.changed();
    this.ports.later(() => {
      this.sync();
    });
  }

  // fail handles the refusals that end this screen, and says if it did.
  private fail(failure: DmFailure): boolean {
    if (failure === 'unauthorized') return true; // The client has signed out.
    this.ports.refused(failure);
    if (failure !== 'not_found' && failure !== 'forbidden' && failure !== 'own_sign_in_required') return this.forgotten;
    this.forget();
    return true;
  }

  // take holds messages from wherever they came, and settles the sends they
  // are the stored copies of.
  private take(messages: readonly DMMessageV1[]): void {
    const mine = messages.filter((m) => m.conversation_id === this.id);
    this.held = merge(this.held, mine);
    this.viewer.keep(new Set([...this.held.values()].flatMap((m) => m.file_ids ?? [])));
    const sends = this.ports.sends();
    const left = settle(sends, mine);
    // setSends draws; without a change there, draw here.
    if (left !== sends) this.ports.setSends(left);
    else this.changed();
  }

  onMessage(message: DMMessageV1): void {
    if (this.forgotten) return;
    this.take([message]);
    if (this.after === null || message.revision > this.after) this.sync();
  }

  onSnapshot(snapshot: DMSnapshotV1): void {
    const mine = snapshot.conversations.find((c) => c.id === this.id);
    if (mine !== undefined && (this.after === null || mine.revision > this.after)) this.sync();
  }

  // catchUp asks for the changes since the last revision held, page by page.
  private async catchUp(): Promise<void> {
    this.catchAgain = true;
    if (this.catching || this.loading) return;
    this.catching = true;
    try {
      while (this.catchAgain) {
        this.catchAgain = false;
        const { after } = this;
        if (after === null) return;
        const result = await this.ports.api.listDmChanges(this.id, after);
        if (this.forgotten || after !== this.after) return;
        if (!result.ok) {
          if (this.fail(result.failure)) return;
          if (result.failure === 'refused') {
            // The server knows no such revision (it was restored from a
            // backup): what is held may be wrong, so it is read afresh.
            this.held = new Map();
            this.after = null;
            this.status = 'loading';
            this.changed();
            this.ports.later(() => {
              this.sync();
            });
            return;
          }
          this.ports.later(() => {
            this.sync();
          });
          return;
        }
        const { messages, next_after: next } = result.value;
        this.after = revisionOf(messages, after);
        this.take(messages);
        if (next !== undefined && this.after > after) this.catchAgain = true;
      }
    } finally {
      this.catching = false;
    }
  }

  async loadOlder(): Promise<void> {
    const before = this.older;
    if (before === null || this.loadingOlder || this.forgotten || this.status !== 'ready') return;
    this.loadingOlder = true;
    this.olderFailed = false;
    this.changed();
    const result = await this.ports.api.listDmMessages(this.id, before);
    this.loadingOlder = false;
    if (this.forgotten) return;
    if (!result.ok) {
      if (this.fail(result.failure)) return;
      this.olderFailed = true;
      this.changed();
      return;
    }
    this.older = result.value.next_before ?? null;
    this.take(result.value.messages);
  }

  // The read mark follows the newest message, only while this conversation is
  // on the screen, not behind its search, and the app is in front.
  private markRead(): void {
    if (this.forgotten || this.status !== 'ready' || !this.ports.front() || this.search.isOpen) return;
    const newest = Math.max(0, ...this.held.keys());
    if (newest <= this.lastRead || newest <= this.marked) return;
    this.marked = newest;
    void this.ports.api.markDmRead(this.id, newest).then((result) => {
      if (this.forgotten) return;
      if (result.ok) {
        this.lastRead = Math.max(this.lastRead, result.value.last_read_id);
        this.ports.read(result.value);
        return;
      }
      if (this.fail(result.failure)) return;
      if (this.marked !== newest) return;
      this.marked = 0;
      this.ports.later(() => {
        this.resume();
      });
    });
  }

  // ---- sending

  // send takes the text and the pictures over: they stand under the messages
  // until the message is stored or the person discards it. false: it cannot be
  // sent (a picture is still being uploaded, say), and stays as it is.
  send(text: string): boolean {
    const composing = this.ports.composing();
    if (!this.shown.canWrite || !canSend(text, composing)) return false;
    const files = composing.attached.flatMap((a) => (a.file === undefined ? [] : [a.file]));
    const entry: Pending = {
      nonce: this.ports.nonce(),
      at: this.ports.now().toISOString(),
      body: bodyOf(text, composing),
      ...(files.length === 0 ? {} : { files }),
      status: 'sending',
    };
    // A picture that is still being read goes with the next message.
    this.ports.setComposing({ ...nothingAttached, choosing: composing.choosing });
    this.ports.setSends([...this.ports.sends(), entry]);
    void this.transmit(entry);
    return true;
  }

  retry(nonce: string): void {
    const entry = this.ports.sends().find((p) => p.nonce === nonce);
    if (!this.shown.canWrite || entry === undefined || !canRetry(entry)) return;
    this.mark(nonce, 'sending');
    void this.transmit(entry);
  }

  discard(nonce: string): void {
    this.ports.setSends(this.ports.sends().filter((p) => p.nonce !== nonce));
  }

  private mark(nonce: string, status: Pending['status'], failure?: DmFailure): void {
    this.ports.setSends(this.ports.sends().map((p) => (p.nonce === nonce ? { nonce, at: p.at, body: p.body, ...(p.files === undefined ? {} : { files: p.files }), status, ...(failure === undefined ? {} : { failure }) } : p)));
  }

  private async transmit(entry: Pending): Promise<void> {
    const result = await this.ports.api.postDmMessage(this.id, { body: entry.body, ...(entry.files === undefined ? {} : { file_ids: [...entry.files] }), client_nonce: entry.nonce });
    // The person may have left the screen: the entry is kept for the
    // conversation (DmSession.sends), so it is settled there all the same.
    if (!this.ports.sends().some((p) => p.nonce === entry.nonce)) return;
    if (result.ok) {
      this.ports.stored(result.value);
      this.discard(entry.nonce);
      return;
    }
    if (result.failure === 'network') this.mark(entry.nonce, 'unconfirmed');
    else this.mark(entry.nonce, 'failed', result.failure);
    if (!this.forgotten) this.fail(result.failure);
  }

  // ---- changing one's own message (#3334)

  // begin starts an edit or asks about a removal. Only the author's own
  // messages, and only while they stand: the server decides the same again.
  begin(kind: Change['kind'], message: number): void {
    const held = this.held.get(message);
    if (this.forgotten || this.changing?.busy === true || held?.author_id !== this.ports.viewer || held.removed === true) return;
    if (kind === 'edit' && !this.shown.canWrite) return;
    this.setChange({ kind, message, was: held.body, text: held.body, sent: null, changed: false, away: null, busy: false, problem: null });
  }

  // saved: an edit made here before this conversation was last left has got
  // through after all.
  saved(edit: Change): void {
    if (isSaved(this.changing, edit)) this.setChange(null);
  }

  type(text: string): void {
    if (this.changing !== null && !this.changing.busy) this.setChange({ ...this.changing, text });
  }

  // stop leaves the message as it is.
  stop(): void {
    if (this.changing?.busy !== true) this.setChange(null);
  }

  // confirm saves the edit, or removes the message. The server's copy is what
  // is drawn: its answer to an edit, and the change a removal made.
  async confirm(): Promise<void> {
    const change = this.changing;
    if (change === null || change.busy || (change.kind === 'edit' && !canSave(change))) return;
    const asked: Change = { ...change, ...(change.kind === 'edit' ? { sent: change.text } : {}), busy: true, problem: null };
    this.setChange(asked);
    const { api } = this.ports;
    let refusal: DmRefusal | null;
    if (change.kind === 'edit') {
      const result = await api.editDmMessage(this.id, change.message, change.text);
      if (this.forgotten) {
        if (result.ok) this.ports.saved(asked, result.value);
        return;
      }
      if (result.ok) this.onMessage(result.value);
      refusal = result.ok ? null : result;
    } else {
      const result = await api.removeDmMessage(this.id, change.message);
      if (this.forgotten) return;
      if (result.ok) await this.catchUp();
      refusal = result.ok ? null : result;
    }
    if (this.forgotten) return;
    // Something else can have ended it meanwhile: the removal itself does,
    // when it arrives live before the answer.
    const mine = this.changing === asked;
    if (refusal === null) {
      if (mine) this.setChange(null);
      return;
    }
    // Only these say something about more than this one message: it may just
    // have been removed on another device, or be too old to edit.
    if (['unauthorized', 'own_sign_in_required', 'unavailable', 'dms_off'].includes(refusal.failure) || refusal.code === 'dm_not_found') {
      if (this.fail(refusal.failure)) return;
    }
    if (mine && this.changing === asked) this.setChange({ ...asked, busy: false, problem: changeLine(change.kind, refusal) });
    this.sync();
  }

  private setChange(next: Change | null): void {
    if (this.forgotten) return;
    this.changing = next;
    this.changed();
  }
}
