// The one button that joins and leaves voice (#3712), apart from the screen so
// that it can be tested. It stays in one place for the whole attempt, and its
// words are the browser's: "Leave voice" from the first moment of joining on.
//
// Input: the phase, and when the button is touched. Output: which button to
// show, and what a tap means, if anything. The same for a press on Hold to talk.
import type { Phase } from './controller';

export type JoinAction = 'join' | 'cancel' | 'leave';

export interface JoinButton {
  readonly action: JoinAction;
  readonly label: string;
  readonly enabled: boolean;
}

// joinButton is the button for a phase. mine: the attempt is for the channel on
// screen. In voice somewhere else there is none.
export function joinButton(phase: Phase, mine: boolean): JoinButton | null {
  if (phase === 'idle') return { action: 'join', label: 'Join voice', enabled: true };
  if (!mine) return phase === 'checking' || phase === 'joining' ? { action: 'join', label: 'Join voice', enabled: false } : null;
  if (phase === 'confirm') return { action: 'cancel', label: 'Cancel', enabled: true };
  return { action: 'leave', label: 'Leave voice', enabled: true };
}

// How long after a control changed what it does a touch is not meant for what it
// does now, in ms. Android counts two taps within 300 ms as a double tap, and a
// person needs 200 to 300 ms to see a change and hold a finger back. Much longer
// would swallow a tap that is meant.
export const guardTime = 500;

// TapGuard tells a tap that is meant for the button as it stands from the second
// tap of a pair, and from one that was on its way when the button changed. A
// change of the phase that leaves the button's meaning alone guards nothing: who
// taps Leave voice just as the connection is there wants to leave.
export class TapGuard {
  private shown: JoinAction | null = null;
  private since = -Infinity;
  private touched: { readonly action: JoinAction | null; readonly meant: boolean } | null = null;

  constructor(private readonly now: () => number) {}

  // shows is told what is on the screen, after each drawing.
  shows(action: JoinAction | null): void {
    if (action === this.shown) return;
    // The first one on a screen just opened has replaced nothing.
    if (this.shown !== null) this.since = this.now();
    this.shown = action;
  }

  touch(): void {
    const since = this.now() - this.since;
    // (Less than nothing is the phone's clock set back.)
    this.touched = { action: this.shown, meant: since < 0 || since >= guardTime };
  }

  // tap is the finger lifted again, or a screen reader's tap, which has no
  // touch before it. It gives what to do.
  tap(): JoinAction | null {
    if (this.touched === null) this.touch();
    const touched = this.touched;
    this.touched = null;
    return touched?.meant === true && touched.action === this.shown ? this.shown : null;
  }
}

// What a finger on Hold to talk does now: nothing, wait for the guard time to
// end, or talk.
export type Hold = 'off' | 'waiting' | 'talk';

// TalkPress is the finger on Hold to talk. The button appears where Join here
// was, so a press in its first moment may be the second tap of a pair. Such a
// tap is lifted again at once. A press that is still held when the guard time
// ends is meant, and talks from then on: who joins and presses at once must not
// speak to nobody.
export class TalkPress {
  hold: Hold = 'off';

  // settled: the button has been there for the guard time.
  touch(settled: boolean, enabled: boolean): Hold {
    this.hold = !enabled ? 'off' : settled ? 'talk' : 'waiting';
    return this.hold;
  }

  // settle is the end of the guard time. True: the press counts from now on.
  settle(enabled: boolean): boolean {
    if (this.hold !== 'waiting') return false;
    this.hold = enabled ? 'talk' : 'off';
    return enabled;
  }

  // lift is the finger gone, or the touch taken by the system.
  lift(): void {
    this.hold = 'off';
  }
}
