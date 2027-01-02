import { createElement } from 'react';
import { act, cleanup, fireEvent, render } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { dateOf, dateTimeOf, sameLocalDay, timeOf, timeWithSeconds } from './time';

// A moment built from local parts, so the expected text does not depend on the
// time zone the tests run in.
const at = new Date(2026, 10, 6, 20, 36, 8);
const early = new Date(2026, 10, 6, 9, 5, 2);
const beforeMidnight = '2026-12-31T23:59:00.000Z';
const afterMidnight = '2027-01-01T00:01:00.000Z';
const readerZone = process.env.TZ;

function openPage() {
  window.sessionStorage.clear();
  window.localStorage.clear();
  render(createElement(App, { origin: 'http://127.0.0.1:8080' }));
}

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.restoreAllMocks();
  Object.defineProperty(document, 'visibilityState', { value: 'visible', configurable: true });
  if (readerZone === undefined) delete process.env.TZ;
  else process.env.TZ = readerZone;
});

describe('the time helper', () => {
  it('writes every time on a 24-hour clock, to the minute or the second', () => {
    expect(timeOf(at)).toBe('20:36');
    expect(timeOf(early)).toBe('09:05');
    expect(timeWithSeconds(at)).toBe('20:36:08');
    expect(timeWithSeconds(early)).toBe('09:05:02');
  });

  it('writes a date and time with the same hour cycle as the time alone', () => {
    expect(dateTimeOf(at)).toContain(timeOf(at));
    expect(dateTimeOf(early)).toContain(timeOf(early));
    expect(dateTimeOf(at)).toContain(dateOf(at).replace(/,? 2026$/, ''));
    expect(dateTimeOf(at)).not.toMatch(/AM|PM/i);
  });

  it('takes a string, a number or a date, and the same moment reads the same', () => {
    expect(timeOf(at.toISOString())).toBe(timeOf(at));
    expect(timeOf(at.getTime())).toBe(timeOf(at));
  });

  it('compares local calendar days across midnight and a change of year', () => {
    const late = new Date(2026, 11, 31, 23, 59);
    const midnight = new Date(2027, 0, 1);
    expect(sameLocalDay(early, at)).toBe(true);
    expect(sameLocalDay(late.toISOString(), midnight.toISOString())).toBe(false);
    expect(sameLocalDay(new Date(2026, 0, 1), midnight)).toBe(false);
    expect(sameLocalDay(undefined, midnight)).toBe(false);
  });

  it('compares the time in the reader’s zone independently of the timestamp offset', () => {
    expect(sameLocalDay('2026-01-01T01:00:00+02:00', '2025-12-31T23:00:00Z')).toBe(true);
  });

  it('returns what it was given when that is not a time', () => {
    expect(timeOf('soon')).toBe('soon');
    expect(dateTimeOf('')).toBe('');
  });

  it('moves cached times and calendar days when focus finds a new zone, then reuses the new formats', () => {
    process.env.TZ = 'UTC';
    openPage();
    expect(timeOf(beforeMidnight)).toBe('23:59');
    expect(timeOf(afterMidnight)).toBe('00:01');
    expect(dateOf(afterMidnight)).toBe('Jan 1, 2027');
    expect(sameLocalDay(beforeMidnight, afterMidnight)).toBe(false);

    process.env.TZ = 'America/Los_Angeles';
    fireEvent.focus(window);
    expect(timeOf(beforeMidnight)).toBe('15:59');
    expect(timeOf(afterMidnight)).toBe('16:01');
    expect(dateOf(beforeMidnight)).toBe('Dec 31, 2026');
    expect(dateOf(afterMidnight)).toBe('Dec 31, 2026');
    expect(sameLocalDay(beforeMidnight, afterMidnight)).toBe(true);

    const made = vi.spyOn(Intl, 'DateTimeFormat');
    timeOf(beforeMidnight);
    dateOf(afterMidnight);
    expect(made).not.toHaveBeenCalled();
  });

  it('checks the zone once a minute while the page is visible', () => {
    vi.useFakeTimers();
    process.env.TZ = 'UTC';
    openPage();
    expect(timeOf(beforeMidnight)).toBe('23:59');
    process.env.TZ = 'America/Los_Angeles';
    act(() => { vi.advanceTimersByTime(59_999); });
    expect(timeOf(beforeMidnight)).toBe('23:59');
    act(() => { vi.advanceTimersByTime(1); });
    expect(timeOf(beforeMidnight)).toBe('15:59');
  });

  it('does not look while hidden, but looks at once when the page becomes visible', () => {
    vi.useFakeTimers();
    process.env.TZ = 'UTC';
    openPage();
    expect(timeOf(beforeMidnight)).toBe('23:59');
    const looked = vi.spyOn(Intl, 'DateTimeFormat');
    Object.defineProperty(document, 'visibilityState', { value: 'hidden', configurable: true });
    act(() => { document.dispatchEvent(new Event('visibilitychange')); });
    looked.mockClear();

    process.env.TZ = 'America/Los_Angeles';
    act(() => { vi.advanceTimersByTime(120_000); });
    expect(looked).not.toHaveBeenCalled();
    Object.defineProperty(document, 'visibilityState', { value: 'visible', configurable: true });
    act(() => { document.dispatchEvent(new Event('visibilitychange')); });
    expect(looked).toHaveBeenCalledOnce();
    expect(timeOf(beforeMidnight)).toBe('15:59');
  });
});
