// Whether a log still follows its end, for a channel (issue #3863) and a
// direct message (issue #3867): by where the log is, and by where the wheel is
// about to take it.
//
// Input: the log, the end it was last at, and turns of the wheel over it.
// Output: whether to go on to the new end. It owns only the note of a turn.
// Firefox tells of the wheel a frame or two before the log moves, and a write
// to the scroll in between throws the reader's own away.
//
// A turn need not move the log: it can be over something that covers it or
// keeps the scroll to itself, and no browser says so. The note is forgotten
// once the log has come no further for some frames. Frames and not a time: on
// a busy page the log moves later too.
import { useState } from 'react';

// The log moves 20 to 40 ms after the wheel: 3 frames at 60 Hz, 10 at 240 Hz.
const patience = 12;

// How close to the bottom still counts as being at it, in pixels.
export const nearBottom = 24;

export function endOfLog(log: HTMLElement): number {
  return Math.max(0, log.scrollHeight - log.clientHeight);
}

interface Turn {
  readonly deltaY: number;
  readonly ctrlKey: boolean;
  readonly shiftKey: boolean;
}

export interface WheelAhead {
  // The wheel has turned over the log. end says which end the log follows, or
  // null: what a row that grows or shrinks adds is not the reader's own way.
  turned(turn: Turn, log: HTMLElement, end: () => number | null): void;
  // Whether a reader who was at this end is to be kept at the log's end. If
  // only a turn under way says no and it comes to nothing, resume is called
  // with the reader still there: only the last one given.
  follows(log: HTMLElement, end: number, resume: () => void): boolean;
  // Something else has moved the log: the turn no longer counts.
  forget(): void;
}

export function wheelAhead(): WheelAhead {
  let goal: number | null = null;
  let frame = 0;
  let measure = () => 0;
  let instead: (() => void) | null = null;
  const forget = () => {
    goal = null;
    instead = null;
    cancelAnimationFrame(frame);
  };
  return {
    forget,
    follows(log, end, resume) {
      // The browser can clamp to the end of a taller log before a second
      // resize makes it shorter again. Use the near-end distance at the old
      // or new size, even if the scroll event has yet to fire.
      const near = () => Math.min(end, endOfLog(log)) - log.scrollTop <= nearBottom;
      if (!near()) return false;
      if (goal === null || goal <= nearBottom) return true;
      // The log got taller, or its rows shorter, and the browser moved it to
      // the new end: nothing of the turn has come yet that following undoes.
      if (endOfLog(log) < end && endOfLog(log) - log.scrollTop <= 1) return true;
      instead = () => {
        if (log.isConnected && near()) resume();
      };
      return false;
    },
    turned({ deltaY, ctrlKey, shiftKey }, log, end) {
      // With Ctrl it is a zoom, with Shift a turn sideways.
      if (deltaY >= 0 || ctrlKey || shiftKey) {
        forget();
        return;
      }
      if (goal === null) {
        const first = end() ?? Infinity;
        measure = () => Math.min(end() ?? first, endOfLog(log)) - log.scrollTop;
      }
      let last = measure();
      goal = Math.min((goal ?? last) - deltaY, last + log.scrollTop);
      let still = 0;
      const look = () => {
        const now = measure();
        still = now > last ? 0 : still + 1;
        last = now;
        if (goal === null || now >= goal - 1) forget();
        else if (still < patience) frame = requestAnimationFrame(look);
        else {
          const act = instead;
          forget();
          act?.();
        }
      };
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(look);
    },
  };
}

export function useWheelAhead(): WheelAhead {
  return useState(wheelAhead)[0];
}
