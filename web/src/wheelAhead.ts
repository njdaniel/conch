// How far up the wheel takes a log that follows its end, until the log is
// there (issue #3863).
//
// Input: turns of the wheel over the log, and the log's distance from the end
// it follows. Output: the distance to judge by. It owns only the note of a
// turn. Firefox tells of the wheel a frame or two before the log moves, and a
// write to the scroll in between throws the reader's own away.
//
// A turn need not move the log: it can be over something that covers it or
// keeps the scroll to itself, and no browser says so. The note is forgotten
// once the log has come no further for some frames. Frames and not a time: on
// a busy page the log moves later too.
import { useState } from 'react';

// The log moves 20 to 40 ms after the wheel: 3 frames at 60 Hz, 10 at 240 Hz.
const patience = 12;

interface Turn {
  readonly deltaY: number;
  readonly ctrlKey: boolean;
  readonly shiftKey: boolean;
}

export interface WheelAhead {
  // The wheel has turned over the log. distance says how far the log is above
  // the end it follows, without what a row that grows or shrinks adds.
  turned(turn: Turn, log: HTMLElement, distance: () => number): void;
  // The distance now, or the one the wheel is about to make of it.
  from(distance: number): number;
  // What to do if the turn under way comes to nothing. Only the last is kept.
  otherwise(act: () => void): void;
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
    from: (distance) => Math.max(distance, goal ?? distance),
    otherwise(act) {
      if (goal !== null) instead = act;
    },
    turned({ deltaY, ctrlKey, shiftKey }, log, distance) {
      // With Ctrl it is a zoom, with Shift a turn sideways.
      if (deltaY >= 0 || ctrlKey || shiftKey) {
        forget();
        return;
      }
      if (goal === null) measure = distance;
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
