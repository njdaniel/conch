// Keeps the open channel live: reads its history, then follows the socket from
// the newest id held, and tells the page how the connection is. The history
// comes first so the socket's `after` is known; a message posted in between is
// replayed by the socket and, being the same id, is shown once.
import { useCallback, useEffect, useMemo, useRef, useState, type Dispatch, type RefObject } from 'react';
import * as api from './api';
import { channelMoved, channelRef } from './channelTarget';
import { memberName } from './guestName';
import { backoff, Feed, spread, whenRefused, type FeedStatus } from './state/feed';
import type { ConnectionAction } from './state/connection';
import { maxHeld, parseFrame, type ChatAction } from './state/messages';
import type { MessageV2 } from './schema/message';
import type { ChannelMemberV1 } from './schema/channel';
import type { PrincipalKind } from './schema/principal';

// loading: reading history or connecting for the first time. reconnecting: the
// socket closed, or the history could not be read, and the client is retrying,
// so what is shown may be out of date. failed: history could not be read, and
// nothing is retried until asked.
export type LiveStatus = 'loading' | 'open' | 'reconnecting' | 'failed';

export interface Person {
  readonly name: string;
  readonly kind: PrincipalKind | null;
  readonly avatar?: string | null;
  readonly role?: ChannelMemberV1['role'];
  readonly manages?: boolean;
  // Whether they decide approvals in this channel (an approval card names
  // who can decide, issue #2688).
  readonly can_decide?: boolean;
  readonly guest?: ChannelMemberV1['guest'];
}

export interface Live {
  readonly status: LiveStatus;
  // Open again after a break, with the newest messages current, while those
  // further up are still being read again and may be out of date.
  readonly rereading: boolean;
  readonly people: ReadonlyMap<number, Person>;
  readonly nets: ReadonlyMap<number, string>;
  // The nets the viewer only monitors: they cannot transmit to them.
  readonly monitored: ReadonlySet<number>;
  // The channel whose nets `nets` is the answer for, or null before it comes:
  // an empty list is only "no nets" once this is the open channel's id.
  readonly netsFor: number | null;
  readonly retry: () => void;
  // Asks for the page below the oldest message held; a 401 signs out.
  readonly loadOlder: () => void;
  // Set by the conversation shown, read after a break.
  readonly reading: Reading;
}

// Reading is how the conversation on the page has its messages read again after
// a break (issue #3815). wants says which: from is the oldest id the reader
// sees or is at work on, or null when the newest page will do; view is the
// newest id on screen when the newest page would not reach it, or null. note is
// called just before messages are replaced, so that the conversation can put
// back what is on screen then.
export type Reading = RefObject<{
  readonly wants: () => { readonly from: number | null; readonly view: number | null };
  readonly note: () => void;
} | null>;

const realClock = {
  setTimeout: (run: () => void, ms: number) => window.setTimeout(run, ms),
  clearTimeout: (handle: unknown) => {
    window.clearTimeout(handle as number);
  },
};

// The pause before a failed read is asked again: 1, 2, 4 … 15 s, spread.
// movedTries is how often a history read refused because the name moved is asked
// again by itself, before the page says it failed and offers to try again.
const movedTries = 3;
// The most pages read again after a break, besides the one the reader looks at:
// as many messages as are ever held.
const maxRefreshPages = maxHeld / api.historyLimit;
// One page read again: what it holds, whether there is more below it, and the
// newest id it answers for.
interface Page {
  readonly messages: readonly MessageV2[];
  readonly more: boolean;
  readonly upTo: number;
}
const retryDelay = (tries: number) => spread(Math.min(1000 * 2 ** tries, 15000));

export function useLiveChannel({
  channel,
  channelId,
  nameOf,
  me,
  members,
  getAfter,
  getOldest,
  dispatchChat,
  dispatchConnection,
  onUnauthorized,
  onLost,
  onRenamed,
  onMissing,
}: {
  readonly channel: string | null;
  readonly channelId: number | null;
  // The channel's name now, by id, as the page holds it: what each request,
  // reconnect and dispatch names, so a channel renamed while open (issue #728)
  // keeps its socket and its history and the next call uses the new name.
  readonly nameOf: (channelId: number) => string | null;
  readonly me: { readonly id: number; readonly name: string; readonly kind: PrincipalKind };
  // The channel's members, as the people panel holds them (useAgents): read
  // when the channel opens and kept current by the events socket. Names,
  // pictures and people who leave (a hidden account, #515) change here too.
  readonly members: readonly ChannelMemberV1[];
  readonly getAfter: (channel: string) => number;
  // The id to read below, or null when no older page is to be asked for now.
  readonly getOldest: (channel: string) => number | null;
  readonly dispatchChat: Dispatch<ChatAction>;
  readonly dispatchConnection: Dispatch<ConnectionAction>;
  readonly onUnauthorized: () => void;
  readonly onLost: (channel: string) => void;
  // The list read after a 1008 holds the channel under another name.
  readonly onRenamed: (channelId: number, name: string) => void;
  // A call for the channel says it is not the one under that name: it may have been
  // renamed under this page, which the page finds out by reading the list.
  readonly onMissing: (channelId: number) => void;
}): Live {
  const [status, setStatus] = useState<LiveStatus>('loading');
  const [rereading, setRereading] = useState(false);
  const [nets, setNets] = useState<ReadonlyMap<number, string>>(new Map());
  const [monitored, setMonitored] = useState<ReadonlySet<number>>(new Set());
  const [netsFor, setNetsFor] = useState<number | null>(null);
  const [attempt, setAttempt] = useState(0);
  // Moved on when the effect below is cleaned up (another channel, a retry,
  // sign-out): an older page asked for under an earlier one is then dropped.
  const generation = useRef(0);
  const reading: Reading = useRef(null);
  const meId = me.id;
  const meName = me.name;
  const meKind = me.kind;

  // Keyed on the channel's id, not its name: a rename of the open channel
  // neither reloads its history nor reopens its socket.
  const open = channel !== null;
  useEffect(() => {
    if (!open || channelId === null) return;
    const id = channelId;
    // The name as it was when the channel was opened, for a page whose list
    // no longer holds the id (it is lost, and this effect about to end).
    const opened = nameOf(id);
    if (opened === null) return;
    const name = () => nameOf(id) ?? opened;
    // What each request names: the channel as it is called then, and its id,
    // so that another channel that took the name is not read instead.
    const target = () => channelRef(name(), id);
    let live = true;
    let feed: Feed | null = null;
    let reached = false;
    let retryRefresh: unknown = null;
    // Whether the socket is open now: a refresh answered after it dropped does not make the channel current.
    let connected = false;
    // Moves on at every connection change: a refresh answers only for the connection that asked.
    let connection = 0;
    setStatus('loading');
    setRereading(false);
    setNets(new Map());
    setMonitored(new Set());
    setNetsFor(null);

    // The channel's nets, read when it opens and again after a reconnect, since
    // a net may have changed meanwhile. A failed read is tried again, and what
    // is already held stays until an answer comes. Only the latest sequence of
    // reads counts: a reconnect starts a new one.
    let netsRead = 0;
    let retryNets: unknown = null;
    function readNets() {
      if (retryNets !== null) realClock.clearTimeout(retryNets);
      retryNets = null;
      const asked = ++netsRead;
      const attempt = (tries: number) => {
        void api.listNets(target()).then((result) => {
          if (!live || asked !== netsRead) return;
          if (result.ok) {
            const names = new Map(result.value.map((n) => [n.id, n.name]));
            const watched = new Set(result.value.filter((n) => n.members.some((m) => m.principal_id === meId && m.role === 'monitor')).map((n) => n.id));
            // Unchanged nets keep the Map and Set held, so nothing redraws.
            setNets((held) => (held.size === names.size && [...names].every(([net, is]) => held.get(net) === is) ? held : names));
            setMonitored((held) => (held.size === watched.size && [...watched].every((net) => held.has(net)) ? held : watched));
            setNetsFor(id);
            return;
          }
          if (result.failure === 'unauthorized') {
            onUnauthorized();
            return;
          }
          if (channelMoved(result.code)) onMissing(id);
          retryNets = realClock.setTimeout(() => {
            attempt(tries + 1);
          }, retryDelay(tries));
        });
      };
      attempt(0);
    }
    readNets();

    // The channel's notices (issue #3189), read with its history and again
    // after a reconnect, since a frame may have been missed meanwhile. They are
    // optional: a read that fails draws nothing more and asks nothing, and the
    // messages are shown as they are. Held notices are kept and deduplicated.
    function readNotices() {
      void api.loadChannelNotices(target()).then((result) => {
        if (!live || !result.ok) return;
        dispatchChat({ type: 'noticesLoaded', channel: name(), channelId: id, notices: result.value });
      });
    }

    // After a break everything that stays on the page is read again (issue
    // #3815): a message edited or removed meanwhile, or one the reader may no
    // longer see, can be any of them, and the socket's replay may not say so.
    //
    // The newest page and the one the reader looks at are asked for side by
    // side. With both here, one page after the other follows, from the newest
    // down as far as the reader needs, and none once the channel changes or the
    // connection breaks again. Somebody at the newest message needs one page.
    //
    // The newest page is all that sending needs, so the channel is open with
    // it. Until a page further up has been read again its messages are shown
    // as they were, under the line that says they may be out of date. Each
    // page that comes puts right the part it is for at once, so a message that
    // is gone goes then. At the end all that was read replaces what is held;
    // what lies above it is dropped, and Load older messages brings it back.
    //
    // A page that fails is asked for again on its own: the socket tells about
    // later changes to those already here.
    function refresh() {
      const asked = connection;
      const since = getAfter(name());
      const looking = reading.current?.wants().view ?? null;
      // The page around the reader, until the walk from the newest meets it.
      let view: Page | null = null;
      // While that page is out the walk goes no further: an open thread is read
      // at that time too, and two requests side by side are enough.
      let waiting = looking !== null;
      let all: readonly MessageV2[] = [];
      let more = true;
      let pages = 0;
      let finished = false;
      const stopped = () => !live || asked !== connection || finished;
      const ask = (before: number | undefined, then: (page: Page) => void, tries = 0) => {
        void api.loadMessages(target(), before).then((result) => {
          if (stopped()) return;
          if (result.ok) {
            then({ messages: result.value, more: result.value.length >= api.historyLimit, upTo: before === undefined ? since : before - 1 });
            return;
          }
          if (result.failure === 'unauthorized') {
            onUnauthorized();
            return;
          }
          // A renamed channel answers not-found under the old name: the page
          // reads the list for the new one, and the retry (under whatever
          // name() is then) follows. A lost channel ends this effect instead.
          if (channelMoved(result.code)) onMissing(id);
          realClock.setTimeout(() => {
            if (!stopped()) ask(before, then, tries + 1);
          }, retryDelay(tries));
        });
      };
      const putRight = (page: Page) => {
        reading.current?.note();
        dispatchChat({ type: 'historyRefreshed', channel: name(), messages: page.messages, more: page.more, since: page.upTo, part: true });
      };
      const walk = (page: Page) => {
        pages++;
        all = [...page.messages, ...all];
        more = page.more;
        step(page);
      };
      // One page has come: joins what was read, then ends or asks for the next.
      const step = (page: Page) => {
        const lowest = all[0]?.id ?? 0;
        if (view !== null && more && lowest <= view.upTo + 1) {
          all = [...view.messages.filter((m) => m.id < lowest), ...all];
          more = view.more;
          view = null;
        }
        const oldest = all[0]?.id ?? 0;
        const from = reading.current?.wants().from ?? null;
        finished = !more || from === null || from >= oldest || pages >= maxRefreshPages;
        if (finished) {
          // An older page on its way belongs below what was held until now.
          generation.current++;
          reading.current?.note();
          dispatchChat({ type: 'historyRefreshed', channel: name(), messages: all, more, since });
          readNotices();
        } else {
          putRight(page);
          if (!waiting) ask(oldest, walk);
        }
        setStatus('open');
        setRereading(!finished);
      };
      ask(undefined, walk);
      if (looking !== null) {
        ask(looking + 1, (page) => {
          view = page;
          waiting = false;
          // The newest page is here already: the walk goes on from it.
          if (pages > 0) step(page);
          else putRight(page);
        });
      }
    }

    function onStatus(next: FeedStatus) {
      if (!live) return;
      // An open that follows an open is not a reconnect.
      const was = connected;
      connected = next === 'open';
      if (was && connected) return;
      connection++;
      setRereading(false);
      if (retryRefresh !== null) realClock.clearTimeout(retryRefresh);
      retryRefresh = null;
      switch (next) {
        case 'open':
          if (reached) {
            // A removal may be older than the replay cursor, so the held
            // window is not current until a re-read of it succeeds. Until the
            // newest page has come the channel stays "reconnecting" (stale,
            // sending paused), and a failed read is tried again.
            setStatus('reconnecting');
            refresh();
            readNets();
            dispatchConnection({ type: 'reached' });
            break;
          }
          reached = true;
          setStatus('open');
          dispatchConnection({ type: 'reached' });
          break;
        case 'connecting':
          if (reached) setStatus('reconnecting');
          break;
        case 'waiting':
          setStatus('reconnecting');
          dispatchConnection({ type: 'lost' });
          break;
        case 'unauthorized':
          onUnauthorized();
          break;
        case 'denied':
          // 1008 is lost access, a revoked credential, or a reader too slow;
          // the close reason is not read. Ask who we are, then whether the
          // channel is still ours. Anything unsettled waits out the backoff.
          setStatus('reconnecting');
          void api.whoAmI().then((who) => {
            if (!live) return;
            if (!who.ok) {
              if (who.failure === 'unauthorized') onUnauthorized();
              else feed?.retryLater();
              return;
            }
            void api.listChannels().then((list) => {
              if (!live) return;
              const found = list.ok ? list.value.find((c) => c.id === id) : undefined;
              if (!list.ok) {
                if (list.failure === 'unauthorized') onUnauthorized();
                else feed?.retryLater();
              } else if (found !== undefined) {
                // Still ours, by id: under a new name, if it was renamed.
                if (found.name !== name()) onRenamed(id, found.name);
                feed?.retryLater();
              } else onLost(name());
            });
          });
          break;
      }
    }

    // A read that fails is asked again by itself (issue #3810): only a socket
    // that opens starts the rest, and there is none until this has answered.
    // The page says meanwhile that it cannot load the messages, and offers to
    // try at once. moved counts the refusals for a name that moved.
    function readHistory(tries: number, moved: number) {
      retryRefresh = null;
      void api.loadMessages(target()).then((result) => {
        if (!live) return;
        if (!result.ok) {
          if (result.failure === 'unauthorized') {
            onUnauthorized();
            return;
          }
          if (result.failure === 'network') dispatchConnection({ type: 'lost' });
          if (channelMoved(result.code)) {
            // The page reads its list, and the history is asked for again under
            // the name found there. A lost channel ends this effect instead.
            onMissing(id);
          }
          if (channelMoved(result.code)) {
            if (moved < movedTries) {
              retryRefresh = realClock.setTimeout(() => {
                readHistory(tries, moved + 1);
              }, retryDelay(moved));
              return;
            }
            dispatchChat({ type: 'historyFailed', channel: name() });
            setStatus('failed');
            return;
          }
          dispatchChat({ type: 'historyFailed', channel: name() });
          setStatus('reconnecting');
          retryRefresh = realClock.setTimeout(() => {
            readHistory(tries + 1, moved);
          }, backoff(tries));
          return;
        }
        dispatchChat({ type: 'historyLoaded', channel: name(), messages: result.value, more: result.value.length >= api.historyLimit });
        readNotices();
        feed = new Feed({
          channel: name(),
          // Each attempt names the channel as it is called then.
          open: (_channel, after, events) => api.openSocket(target(), after, whenRefused(events, () => { onMissing(id); })),
          clock: realClock,
          after: () => getAfter(name()),
          onFrame: (data) => {
            const message = parseFrame(data, id);
            if (message === null) dispatchChat({ type: 'dropped', channel: name() });
            else dispatchChat({ type: 'received', channel: name(), message, own: message.author_id === meId });
          },
          onStatus,
          random: Math.random,
        });
        feed.start();
      });
    }

    dispatchChat({ type: 'historyLoading', channel: name() });
    readHistory(0, 0);

    return () => {
      generation.current++;
      live = false;
      if (retryRefresh !== null) realClock.clearTimeout(retryRefresh);
      if (retryNets !== null) realClock.clearTimeout(retryNets);
      feed?.stop();
    };
  }, [open, channelId, nameOf, attempt, meId, getAfter, dispatchChat, dispatchConnection, onUnauthorized, onLost, onRenamed, onMissing]);

  // Names are a convenience: without them an author reads as #<id>. The
  // viewer's own name is the one they are signed in with, which a rename of
  // their own changes before the member list does.
  const people = useMemo(() => {
    const named = new Map<number, Person>();
    for (const m of members) {
      const name = memberName(m);
      if (name !== undefined) named.set(m.principal_id, { name, kind: m.kind ?? null, avatar: m.avatar_sha256 ?? null, role: m.role, manages: m.manages, can_decide: m.can_decide, guest: m.guest });
    }
    const own = named.get(meId);
    named.set(meId, { ...own, name: meName, kind: meKind, avatar: own?.avatar ?? null });
    return named;
  }, [members, meId, meName, meKind]);

  const retry = useCallback(() => {
    setAttempt((n) => n + 1);
  }, []);

  const loadOlder = useCallback(() => {
    if (channelId === null) return;
    const id = channelId;
    const name = () => nameOf(id);
    const asking = name();
    if (asking === null) return;
    const before = getOldest(asking);
    if (before === null) return;
    const asked = generation.current;
    dispatchChat({ type: 'olderLoading', channel: asking });
    void api.loadMessages(channelRef(asking, id), before).then((result) => {
      // Answered after a rename: what it holds goes under the name now.
      const now = name();
      if (generation.current !== asked || now === null) return;
      if (!result.ok) {
        if (result.failure === 'unauthorized') {
          onUnauthorized();
          return;
        }
        // Not a lost connection (issue #3810): nothing here tries again, so
        // nothing would take it back. The sockets tell when the server is gone.
        if (channelMoved(result.code)) onMissing(id);
        dispatchChat({ type: 'olderFailed', channel: now });
        return;
      }
      dispatchChat({ type: 'olderLoaded', channel: now, messages: result.value, more: result.value.length >= api.historyLimit });
    });
  }, [channelId, nameOf, getOldest, dispatchChat, onUnauthorized, onMissing]);

  return { status, rereading, people, nets, monitored, netsFor, retry, loadOlder, reading };
}
