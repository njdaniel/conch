// The state of a joined browser call's line, told apart by whose it is (issue
// #3823): this page's own connection, or the other person's. Input: what the
// SDK says of the room and, once a second, what the page can see itself: the
// path to the server, and whether the other person's sound arrives. Output:
// one of three states, told when it changes. It owns no connection, no timer
// and no words.
//
// The SDK alone is slow: a line that goes dead is noticed after about 13 s,
// and LiveKit drops the other person after about 20 s. The browser marks its
// own path dead after about 5 s without an answer.
export type LineState = 'up' | 'own' | 'peer';

// What one look sees. path is the browser's own word on the way to the
// server, null where it does not say. heard counts the sound packets received
// from the other person, null while none are due: they are muted, or have no
// microphone here.
export interface LineLook {
  readonly path: 'up' | 'down' | null;
  readonly heard: number | null;
}

// A loss that heals within this is not worth a word.
const quietMs = 3_000;
// How long an unmuted person's sound may stay away. Longer than the browser
// takes to mark this page's own path dead, which stops their sound as well.
// It is counted only while the browser says the path is up: where it does not
// say, silence may be this page's own line, and only the SDK is gone by.
const silentMs = 8_000;
// Looks further apart than this were held up (a computer asleep, a page put
// aside), and say nothing of the time between them.
const heldUpMs = 4_000;

export class CallLine {
  private current: LineState = 'up';
  private path: LineLook['path'] = null;
  // Since when, or null while it is not so.
  private reconnecting: number | null = null;
  private away: number | null = null;
  private silent: number | null = null;
  private heard: number | null = null;
  private looked = 0;

  constructor(private readonly changed: () => void) {}

  state = (): LineState => this.current;

  // The SDK is reconnecting this page, or has.
  reconnect(under: boolean, now: number): void {
    this.reconnecting = under ? this.reconnecting ?? now : null;
    this.settle(now);
  }

  // The other person left the room without the call ending, or came.
  peer(here: boolean, now: number): void {
    // Said already, for their sound: that they left as well is not news.
    this.away = here ? null : this.away ?? (this.current === 'peer' ? now - quietMs : now);
    this.silent = null;
    this.settle(now);
  }

  look({ path, heard }: LineLook, now: number): void {
    this.path = path;
    const due = path === 'up' && heard !== null;
    if (!due || heard !== this.heard || now - this.looked > heldUpMs) this.silent = null;
    if (due) this.silent ??= now;
    this.heard = heard;
    this.looked = now;
    this.settle(now);
  }

  private settle(now: number): void {
    const since = (start: number | null, ms: number) => start !== null && now - start >= ms;
    const own = this.path === 'down' || since(this.reconnecting, quietMs);
    // Nothing is known of the other person while this page's line is down:
    // their time starts again after it.
    if (own || this.reconnecting !== null) {
      this.silent = null;
      if (this.away !== null) this.away = now;
    }
    const next = own ? 'own' : since(this.away, quietMs) || since(this.silent, silentMs) ? 'peer' : 'up';
    if (next === this.current) return;
    this.current = next;
    this.changed();
  }
}
