// The person's read state (UX-02): the unread count of each channel in the list,
// and the mark that says how far they have read. The server keeps one mark per
// person, shared by all their clients; the counts here are its last answer and
// live events, plus a local +1 for each message that arrives unseen in the open
// channel. The rules are the terminal client's.
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import * as api from './api';
import { channelMoved } from './channelTarget';
import type { ChannelV0 } from './schema/channel';
import { firstDelay, maxDelay } from './state/feed';
import type { HistoryStatus } from './state/messages';
import { noFrames, type Frame } from './useFrames';
import type { LiveStatus } from './useLiveChannel';

// The least time between two new marks for one channel; the newest id wins
// when it is over. A transient retry has its own growing delay below.
export const markInterval = 2000;

// A transient mark goes through the socket's 1 s .. 30 s back-off. A server's
// Retry-After can lengthen that wait, but not past five times its upper bound.
const retryAfterCap = 5 * maxDelay;
const retryDelay = (failures: number, retryAfter?: number) => Math.max(
  Math.min(maxDelay, firstDelay * 2 ** failures),
  Math.min(retryAfter === undefined ? 0 : retryAfter * 1000, retryAfterCap),
);

// No answer, too many requests and a server's or a proxy's error may pass; any
// other refusal is final.
const retryable = (result: { readonly failure: api.ApiFailure; readonly status?: number }): boolean =>
  result.failure === 'network' || result.status === 429 || (result.status ?? 0) >= 500;

// The server's cap on a count (schema.MaxUnreadCount): a count at it means
// "at least this many".
const cap = 1000;

// badgeText is what a count looks like: nothing at 0, 999+ at the cap.
export function badgeText(count: number): string | null {
  if (count <= 0) return null;
  return count >= cap ? `${String(cap - 1)}+` : String(count);
}

// The newest message of the open channel that the page holds.
export interface Newest {
  readonly id: number;
  readonly author: number;
}

// Everything here is kept by channel id, not name, so a channel renamed while
// open (issue #728) keeps its mark, its count and the timer of a mark on its
// way. The name is looked up only to ask the server, at the moment of asking.
interface Marks {
  // The newest id a mark was asked for, per channel. A transient failure rolls
  // it back and holds the newest id in pending for the back-off.
  marked: Map<number, number>;
  // The mark the server last confirmed. A read it served before that is older
  // than the person's own reading and must not bring a count back.
  acked: Map<number, number>;
  markedAt: Map<number, number>;
  pending: Map<number, number>;
  timers: Map<number, number>;
  // Consecutive transient failures, which set the next retry's delay.
  retries: Map<number, number>;
  // When counts were last read, and the timer that reads once the interval
  // is over, for opening channels quickly one after another.
  readAt: number;
  readTimer: number | null;
  // Live events win over HTTP responses that started before them.
  version: number;
  changed: Map<number, number>;
}

const newMarks = (): Marks => ({ marked: new Map(), acked: new Map(), markedAt: new Map(), pending: new Map(), timers: new Map(), retries: new Map(), readAt: 0, readTimer: null, version: 0, changed: new Map() });

const none: ReadonlyMap<string, number> = new Map();

const idOf = (channels: readonly ChannelV0[], name: string | null): number | null =>
  name === null ? null : (channels.find((c) => c.name === name)?.id ?? null);

const modalSelector = 'dialog[open], [aria-modal="true"]';

// The messages a log draws: a channel's and a thread's, and a direct message's.
const messageSelector = '[data-message-id], li[data-message]';

// How dark a layer behind a dialog is when the text under it no longer reads.
// Black at 0.5 or 0.55, as behind a question or a drawer, leaves it readable;
// at 0.75, as behind an enlarged picture, it does not.
const blinds = 0.7;

interface Box {
  readonly left: number;
  readonly top: number;
  readonly right: number;
  readonly bottom: number;
}

// Where the newest message drawn is, as far as it is in the log's view; all of
// that view when no message is.
function newestIn(log: Element, view: Box): Box {
  const rows = log.querySelectorAll(messageSelector);
  const row = rows[rows.length - 1]?.getBoundingClientRect();
  if (row === undefined) return view;
  const seen = { left: Math.max(row.left, view.left), top: Math.max(row.top, view.top), right: Math.min(row.right, view.right), bottom: Math.min(row.bottom, view.bottom) };
  return seen.left < seen.right && seen.top < seen.bottom ? seen : view;
}

const covers = (el: Element, box: Box): boolean => {
  const bounds = el.getBoundingClientRect();
  return bounds.left <= box.left && bounds.top <= box.top && bounds.right >= box.right && bounds.bottom >= box.bottom;
};

// Whether el is a dialog's backdrop that hides what is under it at box: a layer
// over the page, never something the log is inside.
function darkens(el: Element | null, log: Element, box: Box): boolean {
  if (el === null || el.contains(log)) return false;
  const style = getComputedStyle(el);
  if (style.visibility === 'hidden' || (style.position !== 'fixed' && style.position !== 'absolute')) return false;
  // The computed colour is rgb(…), opaque, or rgba(…, alpha).
  const colour = /^rgba?\(([^)]*)\)$/.exec(style.backgroundColor)?.[1]?.split(/[\s,/]+/).filter((part) => part !== '');
  const alpha = colour === undefined ? 0 : Number(colour[3] ?? '1');
  return alpha >= blinds && covers(el, box);
}

// A message is read only if it can be. A dialog hides a log when what it puts
// over the page, its own box or a backdrop too dark to read through (issue
// #3941), is over all of the newest message in the log's view. A dialog that
// leaves that readable changes nothing.
export function hiddenByDialog(log: Element, view: Box): boolean {
  const newest = newestIn(log, view);
  return [...document.querySelectorAll(modalSelector)].some((modal) => {
    if (modal.contains(log) || getComputedStyle(modal).visibility === 'hidden') return false;
    // A backdrop is drawn beside its dialog, or around it.
    return covers(modal, newest) || darkens(modal.previousElementSibling, log, newest) || darkens(modal.parentElement, log, newest);
  });
}

// The feed stays mounted to keep its scroll position. Its owner says when
// another view covers it, and the log can also be outside the viewport.
export function useFeedVisibility() {
  const feed = useRef<HTMLElement | null>(null);
  const [shown, setShown] = useState(false);
  const isShown = useCallback(() => {
    const el = feed.current;
    if (el === null || !el.isConnected || el.matches('[inert]') || el.closest('[hidden], [data-feed-covered]') !== null) return false;
    if (document.fullscreenElement != null && !document.fullscreenElement.contains(el)) return false;
    const log = el.querySelector('[role="log"]');
    if (log === null || getComputedStyle(log).visibility === 'hidden') return false;
    if (typeof IntersectionObserver !== 'function') return true;
    const box = log.getBoundingClientRect();
    const left = Math.max(box.left, 0);
    const top = Math.max(box.top, 0);
    const right = Math.min(box.right, window.innerWidth);
    const bottom = Math.min(box.bottom, window.innerHeight);
    if (left >= right || top >= bottom) return false;
    return !hiddenByDialog(log, { left, top, right, bottom });
  }, []);
  const refresh = useCallback(() => { setShown(isShown()); }, [isShown]);
  const ref = useCallback((el: HTMLElement | null) => {
    if (el === null) return;
    feed.current = el;
    // Watch the wrappers that show or cover the feed, without watching posts.
    const attributes = new MutationObserver(refresh);
    for (let parent: HTMLElement | null = el; parent !== null; parent = parent.parentElement) {
      attributes.observe(parent, { attributeFilter: ['hidden', 'inert', 'data-feed-covered', 'class'] });
    }
    const log = el.querySelector('[role="log"]');
    const viewport = typeof IntersectionObserver === 'function' ? new IntersectionObserver(refresh) : null;
    if (log !== null) viewport?.observe(log);
    const modalSize = viewport !== null && typeof ResizeObserver === 'function' ? new ResizeObserver(refresh) : null;
    const watchModals = () => {
      modalSize?.disconnect();
      if (modalSize !== null) for (const modal of document.querySelectorAll(modalSelector)) modalSize.observe(modal);
      refresh();
    };
    const isModal = (node: Node) => node instanceof Element && (node.matches(modalSelector) || node.querySelector(modalSelector) !== null);
    const modals = viewport === null ? null : new MutationObserver((records) => {
      if (records.some((change) => change.type === 'attributes'
        ? change.attributeName === 'aria-modal' || (change.target instanceof HTMLDialogElement && change.attributeName === 'open') || isModal(change.target)
        : [...change.addedNodes, ...change.removedNodes].some(isModal))) watchModals();
    });
    modals?.observe(document.body, { childList: true, subtree: true, attributeFilter: ['aria-modal', 'open', 'hidden'] });
    // A sliding dialog can cover the log without changing either box's size.
    const onAnimationEnd = (event: AnimationEvent) => {
      if (event.target instanceof Element && event.target.matches(modalSelector)) refresh();
    };
    if (viewport !== null) document.addEventListener('animationend', onAnimationEnd);
    document.addEventListener('fullscreenchange', refresh);
    // Publish after the commit, as the observers do.
    queueMicrotask(() => { if (feed.current === el) watchModals(); });
    return () => {
      feed.current = null;
      attributes.disconnect();
      viewport?.disconnect();
      modalSize?.disconnect();
      modals?.disconnect();
      document.removeEventListener('animationend', onAnimationEnd);
      document.removeEventListener('fullscreenchange', refresh);
      queueMicrotask(refresh);
    };
  }, [refresh]);
  return { ref, shown, isShown, refresh };
}

export function useReadState({
  signedIn,
  channels,
  loaded,
  open,
  history,
  newest,
  atBottom,
  feed,
  status,
  eventsLive,
  frames,
  me,
  onUnauthorized,
  onMissing,
  reload,
  paused = false,
}: {
  readonly signedIn: boolean;
  readonly channels: readonly ChannelV0[];
  // Whether the channel list has been read.
  readonly loaded: boolean;
  readonly open: string | null;
  readonly history: HistoryStatus;
  readonly newest: Newest | null;
  // Whether the reader is at the newest message of the open channel.
  readonly atBottom: boolean;
  readonly feed: { readonly shown: boolean; readonly isShown: () => boolean; readonly refresh: () => void };
  readonly status: LiveStatus;
  readonly eventsLive: boolean;
  readonly frames: readonly Frame[];
  readonly me: number;
  readonly onUnauthorized: () => void;
  // A mark refused with channel_not_found (issue #728): the channel, by id,
  // may have been renamed since the list was read.
  readonly onMissing?: (channel: number) => void;
  // Set to a function that reads the counts again and replaces them (issue
  // #1027): the list was read again, so a channel may be new to it.
  readonly reload?: { current: (() => void) | null };
  // The conversation is hidden behind a preview of someone else's view (issue
  // #1517): no mark is made, and a mark waiting on its timer is dropped. The
  // newest message is marked again, if it is on screen, when the preview ends.
  readonly paused?: boolean;
}): { readonly counts: ReadonlyMap<string, number>; readonly openingMark: number | null } {
  const [counts, setCounts] = useState<ReadonlyMap<number, number>>(new Map());
  const openId = idOf(channels, open);
  const ready = history === 'ready';
  const canRead = ready && newest !== null;
  const [visible, setVisible] = useState(() => document.visibilityState === 'visible');
  // The subscription wakes the mark effect when the feed comes back. Check
  // the committed feed as well when a post and a view change arrive together.
  const reading = canRead && !paused && atBottom && feed.shown && visible;
  const isReading = () => canRead && !paused && atBottom && feed.isShown() && document.visibilityState === 'visible';
  const refreshFeed = feed.refresh;
  const connected = status === 'open' || (openId === null && eventsLive);

  const marks = useRef(newMarks());
  // Freeze the mark for this visit before sending any read of the open history.
  // Once known, reconnects and read-state events never advance this snapshot.
  const [opening, setOpening] = useState<{ readonly channel: number | null; readonly mark: number | null; readonly settled: boolean }>({ channel: openId, mark: null, settled: false });
  if (opening.channel !== openId) {
    setOpening({ channel: openId, mark: openId === null ? null : marks.current.acked.get(openId) ?? null, settled: openId !== null && marks.current.acked.has(openId) });
  }
  const openingMark = opening.channel === openId ? opening.mark : null;
  const consumed = useRef(noFrames);
  // Set when the server says it holds no read state for this credential (an
  // agent, or authentication off): from then on nothing is asked or shown.
  const off = useRef(false);
  // Moved on at sign-out: an answer to a question asked before is dropped.
  const epoch = useRef(0);
  // What the callbacks below read, as of the last render.
  const latest = useRef({ channels, open: openId, isReading, newest, connected, onUnauthorized, onMissing, paused });
  latest.current = { channels, open: openId, isReading, newest, connected, onUnauthorized, onMissing, paused };
  useEffect(() => {
    if (!paused) return;
    for (const timer of marks.current.timers.values()) window.clearTimeout(timer);
    marks.current.timers.clear();
    marks.current.pending.clear();
    marks.current.retries.clear();
  }, [paused]);
  useEffect(() => {
    const known = new Set(channels.map((channel) => channel.id));
    const m = marks.current;
    // A channel that leaves the list ends its queued mark as well as its view.
    for (const channel of m.pending.keys()) {
      if (known.has(channel)) continue;
      const timer = m.timers.get(channel);
      if (timer !== undefined) window.clearTimeout(timer);
      m.timers.delete(channel);
      m.pending.delete(channel);
      m.retries.delete(channel);
    }
  }, [channels]);

  const setCount = useCallback((channel: number, count: number) => {
    setCounts((prev) => {
      if ((prev.get(channel) ?? 0) === count) return prev;
      const next = new Map(prev);
      if (count > 0) next.set(channel, Math.min(count, cap));
      else next.delete(channel);
      return next;
    });
  }, []);

  // A failed call says nothing, except these: a 401 signs out, and a refusal of
  // this credential turns read state off.
  const failed = useCallback((result: { readonly failure: api.ApiFailure; readonly code?: string }) => {
    if (result.failure === 'unauthorized') latest.current.onUnauthorized();
    else if (result.code !== undefined && api.readStateRefusals.includes(result.code)) {
      off.current = true;
      setCounts(new Map());
    }
  }, []);

  const read = useCallback(() => {
    if (off.current) return;
    marks.current.readAt = Date.now();
    const asked = epoch.current;
    const version = marks.current.version;
    void api.listReadState().then((result) => {
      if (epoch.current !== asked || off.current) return;
      if (!result.ok) {
        failed(result);
        // A failed snapshot must not prevent ordinary reading for this visit.
        // Keep the unknown mark out of the divider calculation.
        setOpening((previous) => ({ ...previous, settled: true }));
        return;
      }
      const { channels: known, open: current, isReading: now } = latest.current;
      const ids = new Set(known.map((c) => c.id));
      for (const state of result.value) {
        if (ids.has(state.channel_id)) marks.current.acked.set(state.channel_id, Math.max(marks.current.acked.get(state.channel_id) ?? 0, state.last_read_id));
      }
      // A missing entry means this channel has never been read.
      for (const id of ids) if (!marks.current.acked.has(id)) marks.current.acked.set(id, 0);
      setOpening((previous) => previous.channel === current && previous.mark === null
        ? { channel: current, mark: current === null ? null : marks.current.acked.get(current) ?? 0, settled: true }
        : previous);
      const next = new Map<number, number>();
      for (const state of result.value) {
        const id = state.channel_id;
        if (ids.has(id) && state.unread > 0 && state.last_read_id >= (marks.current.acked.get(id) ?? 0)) {
          next.set(id, Math.min(state.unread, cap));
        }
      }
      // The server counted before it had our mark: what is on screen and
      // already marked is not unread.
      if (current !== null && now() && (marks.current.marked.get(current) ?? 0) > 0) next.delete(current);
      setCounts((prev) => {
        for (const [id, count] of prev) {
          if (ids.has(id) && (marks.current.changed.get(id) ?? 0) > version) next.set(id, count);
        }
        return next;
      });
    });
  }, [failed]);

  // A reload waits for the render that holds the new list, so the answer is
  // matched against it.
  const [reloads, setReloads] = useState(0);
  useEffect(() => {
    if (reload === undefined) return;
    reload.current = () => {
      setReloads((n) => n + 1);
    };
    return () => {
      reload.current = null;
    };
  }, [reload]);
  useEffect(() => {
    if (reloads > 0 && signedIn && loaded) read();
  }, [reloads, signedIn, loaded, read]);

  // readSoon is read for a channel just opened: at most once per interval, the
  // last ask winning.
  const readSoon = useCallback(() => {
    const m = marks.current;
    const wait = m.readAt + markInterval - Date.now();
    if (wait <= 0) {
      read();
      return;
    }
    if (m.readTimer !== null) return;
    m.readTimer = window.setTimeout(() => {
      m.readTimer = null;
      read();
    }, wait);
  }, [read]);

  const send = useCallback(
    function send(channel: number, id: number): void {
      // The channel's name as the list holds it now: a mark asked for after a
      // rename goes to the new one.
      const name = latest.current.channels.find((c) => c.id === channel)?.name;
      if (name === undefined) return;
      const m = marks.current;
      m.marked.set(channel, Math.max(m.marked.get(channel) ?? 0, id));
      m.markedAt.set(channel, Date.now());
      m.pending.delete(channel);
      const asked = epoch.current;
      const version = m.version;
      const later = (wait: number) => {
        const previous = m.timers.get(channel);
        if (previous !== undefined) window.clearTimeout(previous);
        const timer = window.setTimeout(() => {
          if (m.timers.get(channel) !== timer) return;
          m.timers.delete(channel);
          const pending = m.pending.get(channel) ?? 0;
          if (epoch.current !== asked || off.current || latest.current.paused) return;
          if (!latest.current.channels.some((candidate) => candidate.id === channel)) {
            m.pending.delete(channel);
            m.retries.delete(channel);
            return;
          }
          // A socket loss still leaves the mark for the reconnect path below.
          if (!latest.current.connected) return;
          if (pending > Math.max(m.marked.get(channel) ?? 0, m.acked.get(channel) ?? 0)) send(channel, pending);
        }, wait);
        m.timers.set(channel, timer);
      };
      void api.markRead({ name, id: channel }, id).then((result) => {
        if (epoch.current !== asked || off.current) return;
        if (!result.ok) {
          const missing = channelMoved(result.code);
          const again = retryable(result);
          // No answer or a transient refusal is taken back and sent with a
          // back-off. A name gone (renamed) is still held for the socket or the
          // refreshed list. An older answer cannot roll back a newer request.
          if ((again || missing) && m.marked.get(channel) === id && latest.current.channels.some((candidate) => candidate.id === channel)) {
            m.marked.set(channel, m.acked.get(channel) ?? 0);
            m.pending.set(channel, Math.max(m.pending.get(channel) ?? 0, id));
            if (again) {
              const failures = m.retries.get(channel) ?? 0;
              m.retries.set(channel, failures + 1);
              later(retryDelay(failures, result.retryAfter));
            }
          } else if (!again && m.marked.get(channel) === id) {
            m.retries.delete(channel);
          }
          if (missing) latest.current.onMissing?.(channel);
          failed(result);
          return;
        }
        // An older HTTP answer cannot bring back a count that a newer answer
        // already cleared.
        if (result.value.last_read_id < (m.acked.get(channel) ?? 0)) return;
        m.acked.set(channel, Math.max(m.acked.get(channel) ?? 0, result.value.last_read_id));
        m.retries.delete(channel);
        if ((m.pending.get(channel) ?? 0) <= result.value.last_read_id) {
          m.pending.delete(channel);
          const timer = m.timers.get(channel);
          if (timer !== undefined) window.clearTimeout(timer);
          m.timers.delete(channel);
        }
        const { open: current, isReading: now, newest: head } = latest.current;
        // A newer message is on screen and its mark is on the way: this count is
        // already out of date.
        if (channel === current && now() && (head?.id ?? 0) > result.value.last_read_id) return;
        if ((m.changed.get(channel) ?? 0) > version) return;
        setCount(channel, result.value.unread);
      });
    },
    [failed, setCount],
  );

  // The events socket carries the server's count for every visible channel,
  // not only the open one. A frame older than our acknowledged mark cannot
  // resurrect a badge; a newer mark from another client clears it.
  useEffect(() => {
    if (consumed.current === frames) return;
    consumed.current = frames;
    if (!signedIn || !loaded || off.current) return;
    const m = marks.current;
    for (const frame of frames) {
      if (frame.kind !== 'readState') continue;
      const { channel_id: id, last_read_id: mark, unread } = frame.state;
      if (!channels.some((channel) => channel.id === id)) continue;
      if (mark < (m.acked.get(id) ?? 0)) continue;
      m.version++;
      m.changed.set(id, m.version);
      m.acked.set(id, mark);
      if (id === openId) setOpening((previous) => previous.channel === openId && previous.mark === null && previous.settled
        ? { channel: openId, mark, settled: true } : previous);
      setCount(id, id === openId && latest.current.isReading() ? 0 : unread);
    }
  }, [signedIn, loaded, channels, frames, openId, setCount]);

  // Whether the tab can be seen.
  useEffect(() => {
    const onChange = () => {
      setVisible(document.visibilityState === 'visible');
    };
    document.addEventListener('visibilitychange', onChange);
    return () => {
      document.removeEventListener('visibilitychange', onChange);
    };
  }, []);

  // Signing out forgets everything, and signing in starts clean.
  useEffect(() => {
    if (!signedIn) return;
    return () => {
      epoch.current++;
      for (const timer of marks.current.timers.values()) window.clearTimeout(timer);
      if (marks.current.readTimer !== null) window.clearTimeout(marks.current.readTimer);
      marks.current = newMarks();
      off.current = false;
      setCounts(new Map());
    };
  }, [signedIn]);

  // The counts are read once the channels are known, after either socket
  // reconnects, and when another channel is opened.
  useEffect(() => {
    if (signedIn && loaded) read();
  }, [signedIn, loaded, read]);
  // By id: the open channel renamed is not another channel opened.
  const was = useRef<{ status: LiveStatus; open: number | null; eventsLive: boolean }>({ status, open: openId, eventsLive });
  useEffect(() => {
    const before = was.current;
    was.current = { status, open: openId, eventsLive };
    if (!signedIn || !loaded) return;
    if (status === 'open' && before.status === 'reconnecting' || eventsLive && !before.eventsLive) {
      read();
    } else if (openId !== null && openId !== before.open) readSoon();
  }, [signedIn, loaded, status, eventsLive, openId, read, readSoon]);

  // While the events socket is down, a message that arrives unseen in the open
  // channel is a local +1. Live read-state frames are already absolute counts.
  const seen = useRef<{ readonly channel: number; readonly id: number } | null>(null);
  const newestId = newest?.id ?? 0;
  const newestAuthor = newest?.author ?? 0;
  useEffect(() => {
    if (!signedIn || openId === null || !ready) return;
    const before = seen.current;
    seen.current = { channel: openId, id: newestId };
    if (before === null || before.channel !== openId || newestId <= before.id) return;
    if (eventsLive || newestId <= (marks.current.acked.get(openId) ?? 0) || latest.current.isReading() || newestAuthor === me || off.current) return;
    setCounts((prev) => new Map(prev).set(openId, Math.min((prev.get(openId) ?? 0) + 1, cap)));
  }, [signedIn, openId, ready, newestId, newestAuthor, eventsLive, reading, me]);

  // The mark moves to the newest message shown: when a channel is opened, when
  // a message arrives at the bottom, and when the newest comes back into view.
  useEffect(() => {
    if (!signedIn || paused || off.current) return;
    const m = marks.current;
    const readingNow = latest.current.isReading();
    // A post can arrive after a dialog covers the log and before its slide ends.
    if (reading && !readingNow) refreshFeed();
    if (openId !== null && opening.settled && readingNow) {
      setCount(openId, 0);
      if (newestId > (m.marked.get(openId) ?? 0) && newestId > (m.pending.get(openId) ?? 0)) m.pending.set(openId, newestId);
    }
    // Not while the socket is down: the server may be out of reach, and a mark
    // lost then would be taken for made. It is held, and sent on reconnect.
    if (!connected) return;
    // A pending id was already seen. Hiding the feed or selecting another
    // channel can stop new marks, but the earlier one still goes out.
    for (const [channel, id] of m.pending) {
      if (m.timers.has(channel)) continue;
      const wait = (m.markedAt.get(channel) ?? 0) + markInterval - Date.now();
      if (wait <= 0) send(channel, id);
      else m.timers.set(channel, window.setTimeout(() => {
        m.timers.delete(channel);
        const pending = m.pending.get(channel) ?? 0;
        if (!off.current && !latest.current.paused && latest.current.connected && pending > (m.marked.get(channel) ?? 0)) send(channel, pending);
      }, wait));
    }
  }, [signedIn, openId, opening.settled, reading, newestId, connected, paused, send, setCount, refreshFeed]);

  // The counts by name, as the list shows them, from the names it holds now.
  // Hide the opening badge while history is pending so it does not flicker.
  // Keep the count for a failed page or for a switch to another channel.
  const hideOpeningCount = !paused && (history === 'idle' || history === 'loading');
  const byName = useMemo(() => {
    const named = new Map<string, number>();
    for (const c of channels) {
      if (hideOpeningCount && c.id === openId) continue;
      const count = counts.get(c.id);
      if (count !== undefined) named.set(c.name, count);
    }
    return named;
  }, [channels, counts, hideOpeningCount, openId]);

  return { counts: off.current ? none : byName, openingMark: off.current ? null : openingMark };
}
