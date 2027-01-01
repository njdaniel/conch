import { describe, expect, it } from 'vitest';
import { CallLine, type LineLook, type LineState } from './line';

// One step of a timeline: at a second, what happens, and what the line then is.
type Step = readonly [at: number, what: LineLook | 'reconnecting' | 'reconnected' | 'peer left' | 'peer came', line: LineState];

const up = (heard: number | null): LineLook => ({ path: 'up', heard });
const down = (heard: number | null): LineLook => ({ path: 'down', heard });

// quiet is one look a second in which nothing more is heard.
const quiet = (from: number, to: number, look: LineLook, line: LineState): Step[] =>
  Array.from({ length: to - from + 1 }, (_, i): Step => [from + i, look, line]);

describe('the line of a call', () => {
  it.each<{ name: string; steps: readonly Step[] }>([
    { name: 'is up while sound arrives', steps: [[1, up(50), 'up'], [2, up(100), 'up'], [3, up(150), 'up']] },
    { name: 'is this page\'s as soon as the browser marks its path dead, and up when it answers', steps: [[1, up(50), 'up'], [6, down(50), 'own'], [7, down(50), 'own'], [8, up(60), 'up']] },
    { name: 'is quiet about a reconnect that heals within 3 s', steps: [[1, 'reconnecting', 'up'], [2, up(50), 'up'], [3, 'reconnected', 'up'], [9, up(90), 'up']] },
    { name: 'is this page\'s once a reconnect takes 3 s', steps: [[1, 'reconnecting', 'up'], [4, up(50), 'own'], [5, 'reconnecting', 'own'], [6, 'reconnected', 'up']] },
    { name: 'is quiet about a person back within 3 s', steps: [[1, 'peer left', 'up'], [3, up(null), 'up'], [3, 'peer came', 'up'], [9, up(null), 'up']] },
    { name: 'is the other person\'s once they are away for 3 s, until they come back', steps: [[1, 'peer left', 'up'], [4, up(null), 'peer'], [20, up(null), 'peer'], [21, 'peer came', 'up']] },
    { name: 'is the other person\'s once their sound stays away, until it comes', steps: [...quiet(1, 8, up(50), 'up'), [9, up(50), 'peer'], [10, up(51), 'up']] },
    { name: 'stays the other person\'s when they leave after their sound stayed away', steps: [...quiet(1, 8, up(50), 'up'), [9, up(50), 'peer'], [10, 'peer left', 'peer'], [11, up(null), 'peer'], [12, 'peer came', 'up']] },
    { name: 'expects no sound from somebody muted', steps: quiet(1, 20, up(null), 'up') },
    { name: 'waits anew for somebody who unmutes', steps: [...quiet(1, 20, up(null), 'up'), ...quiet(21, 28, up(50), 'up'), [29, up(50), 'peer']] },
    { name: 'never blames the other person for this page\'s line', steps: [[1, up(50), 'up'], ...quiet(2, 6, up(50), 'up'), ...quiet(7, 30, down(50), 'own'), ...quiet(31, 37, up(50), 'up')] },
    { name: 'counts the other person\'s absence only from this page\'s return', steps: [[1, down(null), 'own'], [2, 'peer left', 'own'], [30, down(null), 'own'], [31, up(null), 'up'], [33, up(null), 'peer']] },
    { name: 'says nothing of the time a computer slept', steps: [[1, up(50), 'up'], [2, up(50), 'up'], [3600, up(50), 'up'], [3601, down(50), 'own']] },
    { name: 'goes by the SDK where the browser does not say', steps: [[1, { path: null, heard: 5 }, 'up'], [2, 'reconnecting', 'up'], [5, { path: null, heard: 5 }, 'own'], [6, 'reconnected', 'up']] },
    { name: 'blames nobody for silence where the browser does not say, until the SDK does', steps: [...quiet(1, 14, { path: null, heard: 5 }, 'up'), [15, 'reconnecting', 'up'], [18, { path: null, heard: 5 }, 'own'], [20, 'reconnected', 'up'], ...quiet(21, 40, { path: null, heard: 5 }, 'up'), [41, 'peer left', 'up'], [44, { path: null, heard: null }, 'peer']] },
    { name: 'counts silence only from when the browser says the path is up', steps: [...quiet(1, 20, { path: null, heard: 5 }, 'up'), ...quiet(21, 28, up(5), 'up'), [29, up(5), 'peer']] },
  ])('$name', ({ steps }) => {
    let told = 0;
    const line = new CallLine(() => { told++; });
    let changes = 0;
    let before: LineState = 'up';
    for (const [at, what, expected] of steps) {
      const now = 1_000_000 + at * 1000;
      if (what === 'reconnecting') line.reconnect(true, now);
      else if (what === 'reconnected') line.reconnect(false, now);
      else if (what === 'peer left') line.peer(false, now);
      else if (what === 'peer came') line.peer(true, now);
      else line.look(what, now);
      expect(line.state(), `at ${String(at)} s`).toBe(expected);
      if (expected !== before) changes++;
      before = expected;
    }
    // Told once for each change, and never again for the same state.
    expect(told).toBe(changes);
  });
});
