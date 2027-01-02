// Every time and date the page shows comes from here (F26), so a message's
// "21:36" and an invite's "expires Nov 6, 2026, 20:36" cannot disagree about
// the hour cycle: they use one Intl.DateTimeFormat family, in the reader's
// own locale (for the order and names of a date) and time zone, on a 24-hour
// clock, as the page's message times always were (accessible names and tests
// read "21:36", not "9:36 PM"). A value that is not a time is
// returned as it came, never thrown on.
import { useSyncExternalStore } from 'react';

type Instant = string | number | Date;

const hours: Intl.DateTimeFormatOptions = { hour: '2-digit', hourCycle: 'h23' };

const formats = new Map<string, Intl.DateTimeFormat>();
const listeners = new Set<() => void>();
let zone = new Intl.DateTimeFormat().resolvedOptions().timeZone;
let poll: number | undefined;

function lookAtZone() {
  const next = new Intl.DateTimeFormat().resolvedOptions().timeZone;
  if (next === zone) return;
  zone = next;
  formats.clear();
  for (const listener of listeners) listener();
}

function stopLooking() {
  window.clearInterval(poll);
  poll = undefined;
}

function startLooking() {
  if (poll !== undefined || document.visibilityState !== 'visible') return;
  lookAtZone();
  poll = window.setInterval(lookAtZone, 60_000);
}

function visibilityChanged() {
  if (document.visibilityState !== 'visible') stopLooking();
  else startLooking();
}

function focusGained() {
  if (document.visibilityState === 'visible') lookAtZone();
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  if (listeners.size === 1) {
    window.addEventListener('focus', focusGained);
    document.addEventListener('visibilitychange', visibilityChanged);
    startLooking();
  }
  return () => {
    listeners.delete(listener);
    if (listeners.size > 0) return;
    window.removeEventListener('focus', focusGained);
    document.removeEventListener('visibilitychange', visibilityChanged);
    stopLooking();
    formats.clear();
  };
}

export function useTimeZone(): string {
  return useSyncExternalStore(subscribe, () => zone);
}

function format(kind: string, options: Intl.DateTimeFormatOptions, at: Instant): string {
  const date = at instanceof Date ? at : new Date(at);
  if (Number.isNaN(date.getTime())) return String(at);
  let f = formats.get(kind);
  if (f === undefined) {
    f = new Intl.DateTimeFormat(undefined, options);
    formats.set(kind, f);
  }
  return f.format(date);
}

// timeOf: the time of day, to the minute.
export const timeOf = (at: Instant): string => format('time', { ...hours, minute: '2-digit' }, at);

// timeWithSeconds: the time of day, to the second.
export const timeWithSeconds = (at: Instant): string => format('seconds', { ...hours, minute: '2-digit', second: '2-digit' }, at);

// dateOf: the day.
export const dateOf = (at: Instant): string => format('date', { day: 'numeric', month: 'short', year: 'numeric' }, at);

// sameLocalDay compares the reader's calendar days, including at midnight
// when the dates in the server's UTC timestamps may still be the same.
export function sameLocalDay(before: Instant | undefined, at: Instant): boolean {
  if (before === undefined) return false;
  const start = before instanceof Date ? before : new Date(before);
  const end = at instanceof Date ? at : new Date(at);
  return start.getFullYear() === end.getFullYear() && start.getMonth() === end.getMonth() && start.getDate() === end.getDate();
}

// dateTimeOf: the day and the time of day, to the minute.
export const dateTimeOf = (at: Instant): string => format('datetime', { day: 'numeric', month: 'short', year: 'numeric', ...hours, minute: '2-digit' }, at);
