// How loud this page plays each other person in voice, and what of it is saved
// (issue #3575; the server's side is #2630, docs/design/voice-control-plane.md
// §14).
//
// Input: the signed-in account, the person's saved document (read and written
// through env), their block list, and what they set on this page: a volume, a
// mute, an unmute. Output: one map of who plays at other than full volume,
// handed to the voice client (env.apply), and a note when what they set is not
// saved. It owns the rule that makes the one out of the others (playing) and
// when a save is sent; nothing else decides a volume.
//
// The rule: someone blocked is silent, unless the person chose to hear them on
// this page; everyone else plays at what was set here, else at what is saved,
// else at full volume. A block is never written into the document, so lifting
// it leaves what was saved, a mute included.
//
// Saving. The server's document is replaced whole, so every save reads it first
// and changes only the people set here since the last save: entries of people
// who are not in the room, and entries another device wrote, stay. The write
// names the document it was made from, and the server refuses it when another
// device has written since; the save then reads again and writes again, with at
// most conflictRetries retries, so at most four writes for one save (issue
// #3581). A server that gives its document no tag
// is older, and there the later of two writes at once still wins. What a change
// on this page sets holds here whatever the server answers, until the page reads
// the document again with that change saved.
//
// Another device's change is read at sign-in, at a join, at a save, and when the
// page is shown again after a while (shownAgain). None of these moves a volume
// that was set here and is not saved yet, so none pulls at a slider being
// dragged.
//
// It holds one account's settings at a time: another account, or signing out,
// drops them, and an answer to a request made for the last account is ignored.
import { readVoicePreferences, writeVoicePreferences, type ApiResult } from '../api';
import { MAX_VOICE_VOLUME_PERCENT, MAX_VOICE_VOLUMES, type VoicePreferencesV1, type VoiceVolumeV1 } from '../schema/generated';
import type { Clock } from '../state/feed';

const full = MAX_VOICE_VOLUME_PERCENT;

// How long a slider rests before its volume is saved.
export const restDelay = 800;
// The least time between two saves, and once `quickSaves` were sent within the
// server's window (60 writes in 10 minutes), the time that keeps well inside it.
export const saveSpacing = 2_000;
export const quickSaves = 20;
export const slowSpacing = 20_000;
const saveWindow = 600_000;
// How long a join waits for the saved volumes, and how old a read may be for a
// join to do without another.
export const readyWait = 2_000;
export const freshFor = 10_000;
// How old the last read is before a page shown again reads once more.
export const staleAfter = 60_000;
// How many times one save is retried because another device wrote first. The
// first write is not a retry: one save sends at most this many and one more.
export const conflictRetries = 3;
// The waits before a read or a save that got no answer is tried again.
const firstRetry = 5_000;
const lastRetry = 120_000;

// One person's setting: percent is what plays, 0 being a mute, and unmute the
// volume an unmute of it returns to.
interface Setting {
  readonly percent: number;
  readonly unmute: number;
}

const untouched: Setting = { percent: full, unmute: full };

// Why what was set here is not on the server. retrying is worth another try,
// and gets one; refused is not, until the person changes something.
type Unsaved = 'retrying' | 'refused' | 'full' | 'own_sign_in' | 'guest';

const unsavedWords: Readonly<Record<Unsaved, string>> = {
  retrying: 'Not saved yet: your mutes and volumes hold on this page. Trying again.',
  refused: 'Not saved: your mutes and volumes hold on this page only.',
  full: `Not saved: your account already keeps ${String(MAX_VOICE_VOLUMES)} volumes. This one holds on this page only.`,
  own_sign_in: 'Not saved: this sign-in was made for you. Your mutes and volumes hold on this page only.',
  guest: 'Not saved: a guest’s mutes and volumes hold on this page only.',
};
export const unreadWords = 'Your saved mutes and volumes could not be read yet.';

export interface VolumesEnv {
  readonly clock: Clock;
  readonly now: () => number;
  readonly read: () => Promise<ApiResult<VoicePreferencesV1>>;
  // Refused with 412 when tag, a read's, is not the stored document's any more.
  readonly write: (preferences: VoicePreferencesV1, tag?: string) => Promise<ApiResult<VoicePreferencesV1>>;
  // Calls back each time the page is shown again, until the returned function
  // is called.
  readonly onShown: (callback: () => void) => () => void;
  // Plays everyone at these volumes, 0 to 1, by principal, and whoever is not
  // among them at 1.
  readonly apply: (volumes: ReadonlyMap<number, number>) => void;
}

// Whether this sign-in's settings are kept on the server, and if not, why not:
// a guest's never are, nor those of a sign-in someone else made for the person.
export type VolumesKept = 'server' | 'own_sign_in' | 'guest';

export type SetVolume = (principal: number, volume: number) => void;
export type SetMuted = (principal: number, muted: boolean) => void;

function settingOf(entry: VoiceVolumeV1): Setting {
  return { percent: entry.volume_percent, unmute: entry.unmute_percent ?? full };
}

function entryOf(principal: number, setting: Setting): VoiceVolumeV1 {
  return {
    principal_id: principal,
    volume_percent: setting.percent,
    ...(setting.percent === 0 && setting.unmute !== full ? { unmute_percent: setting.unmute } : {}),
  };
}

const same = (a: Setting, b: Setting): boolean => a.percent === b.percent && (a.percent !== 0 || a.unmute === b.unmute);

// The server's refusal of a write made from a document that has changed since.
const outdated = 412;

// A failure worth another try by itself: no answer, a limit, the server's own
// fault, or other devices that kept writing first. Any other refusal would be
// the same again.
function passing(result: { readonly failure: string; readonly status?: number }): boolean {
  return result.failure === 'network' || result.status === 429 || result.status === outdated || (result.status ?? 0) >= 500;
}

export class PersonVolumes {
  private account: number | null = null;
  // Where the settings are kept, by what the page knows of the sign-in, or
  // what the server has said of it since.
  private kept: VolumesKept = 'guest';
  // Counts the accounts this held: an answer for an earlier one is ignored.
  private epoch = 0;
  private saved: ReadonlyMap<number, Setting> = new Map();
  private changes = new Map<number, Setting>();
  // What someone was at when their slider began to move, until it rests: what
  // a slider taken to 0 is unmuted to.
  private readonly before = new Map<number, Setting>();
  private restTimer: unknown = null;
  private blocked: ReadonlySet<number> = new Set();
  // The blocked people the person chose to hear on this page.
  private readonly heard = new Set<number>();
  private loaded = false;
  private readAt = -Infinity;
  private reading: Promise<void> | null = null;
  // Whether a read failed, or a join went ahead without one.
  private unread = false;
  private failedReads = 0;
  private readTimer: unknown = null;
  private saving = false;
  // Counts the edges of a write: a read that spans one may hold the document
  // from before it, and is let go.
  private writes = 0;
  private sentAt: number[] = [];
  private saveTimer: unknown = null;
  private saveDue = 0;
  private failedSaves = 0;
  private unsaved: Unsaved | null = null;
  // Resolves once the block list is known, or readyWait after sign-in.
  private blocksKnown: Promise<void> = Promise.resolve();
  private tellBlocks: () => void = () => undefined;
  private blocksTimer: unknown = null;
  private stopShown: () => void = () => undefined;
  private said: string | null = null;
  private readonly listeners = new Set<() => void>();

  constructor(private readonly env: VolumesEnv) {}

  readonly subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => { this.listeners.delete(listener); };
  };

  // note is what the page says of a change that is not saved, or of saved
  // settings it could not read; null while there is nothing to say.
  readonly note = (): string | null => this.said;

  // use holds account's settings from here on, or nobody's (null). Where the
  // server keeps none it is not asked, and what is set holds on this page.
  use(account: number | null, kept: VolumesKept): void {
    this.epoch++;
    this.account = account;
    this.kept = kept;
    this.saved = new Map();
    this.changes = new Map();
    this.before.clear();
    this.heard.clear();
    this.blocked = new Set();
    this.loaded = false;
    this.readAt = -Infinity;
    this.reading = null;
    this.unread = false;
    this.failedReads = 0;
    this.saving = false;
    this.sentAt = [];
    this.failedSaves = 0;
    this.unsaved = null;
    for (const timer of [this.restTimer, this.readTimer, this.saveTimer, this.blocksTimer]) if (timer !== null) this.env.clock.clearTimeout(timer);
    this.restTimer = null;
    this.readTimer = null;
    this.saveTimer = null;
    this.blocksTimer = null;
    this.tellBlocks();
    this.stopShown();
    this.stopShown = () => undefined;
    this.publish();
    if (account === null || kept === 'guest') return;
    this.blocksKnown = new Promise((resolve) => { this.tellBlocks = resolve; });
    this.blocksTimer = this.env.clock.setTimeout(() => { this.tellBlocks(); }, readyWait);
    if (kept !== 'server') return;
    this.stopShown = this.env.onShown(() => { this.shownAgain(); });
    void this.load();
  }

  // shownAgain reads what another device may have changed while the page was
  // out of view. Not while a save is due, which reads by itself, nor before the
  // time a failed read waits for.
  private shownAgain(): void {
    if (this.kept !== 'server' || this.saving || this.saveTimer !== null || this.readTimer !== null) return;
    if (this.env.now() - this.readAt >= staleAfter) void this.load();
  }

  // setBlocked is the person's block list, and whether it has been read.
  setBlocked(blocked: ReadonlySet<number>, known: boolean): void {
    this.blocked = blocked;
    // Someone blocked again starts silent again.
    for (const id of [...this.heard]) if (!blocked.has(id)) this.heard.delete(id);
    if (known) this.tellBlocks();
    this.publish();
  }

  // ready resolves when a join may let people be heard: the saved settings read
  // just now, and the block list, or readyWait at the latest, so that a server
  // slow to answer never keeps someone out of voice. It never rejects.
  ready(): Promise<void> {
    if (this.account === null || this.kept === 'guest') return Promise.resolve();
    const read = this.kept !== 'server' || (this.loaded && this.env.now() - this.readAt < freshFor) ? Promise.resolve() : this.load();
    return new Promise((resolve) => {
      const mine = this.epoch;
      const timer = this.env.clock.setTimeout(() => {
        if (mine === this.epoch && !this.loaded) {
          this.unread = true;
          this.publish();
        }
        resolve();
      }, readyWait);
      void Promise.all([read, this.blocksKnown]).then(() => {
        this.env.clock.clearTimeout(timer);
        resolve();
      });
    });
  }

  // setVolume is a slider moved, from 0 to 1. At 0 it is a mute, which an unmute
  // takes back to where the slider was before it moved.
  readonly setVolume: SetVolume = (principal, volume) => {
    if (this.account === null) return;
    const percent = Number.isFinite(volume) ? Math.round(Math.min(1, Math.max(0, volume)) * full) : full;
    const from = this.before.get(principal) ?? this.settingOf(principal);
    this.before.set(principal, from);
    if (this.restTimer !== null) this.env.clock.clearTimeout(this.restTimer);
    this.restTimer = this.env.clock.setTimeout(() => {
      this.restTimer = null;
      this.before.clear();
    }, restDelay);
    if (percent === 0) this.silence(principal, from);
    else {
      if (this.blocked.has(principal)) this.heard.add(principal);
      this.changes.set(principal, { percent, unmute: full });
    }
    this.changed(restDelay);
  };

  readonly setMuted: SetMuted = (principal, muted) => {
    if (this.account === null || muted === (this.playing(principal) === 0)) return;
    this.before.delete(principal);
    const now = this.settingOf(principal);
    if (muted) this.silence(principal, now);
    else {
      if (this.blocked.has(principal)) this.heard.add(principal);
      if (now.percent === 0) this.changes.set(principal, { percent: now.unmute, unmute: full });
    }
    this.changed(0);
  };

  // silence mutes someone who was at from. Someone blocked is silenced by the
  // block again, which is not saved: their own setting is what it was.
  private silence(principal: number, from: Setting): void {
    if (this.blocked.has(principal)) {
      this.heard.delete(principal);
      if (this.changes.has(principal)) this.changes.set(principal, from);
      return;
    }
    this.changes.set(principal, from.percent === 0 ? from : { percent: 0, unmute: from.percent });
  }

  private settingOf(principal: number): Setting {
    return this.changes.get(principal) ?? this.saved.get(principal) ?? untouched;
  }

  // playing is how loud this page plays someone, in percent: the one place
  // that says it.
  private playing(principal: number): number {
    if (this.blocked.has(principal) && !this.heard.has(principal)) return 0;
    return this.settingOf(principal).percent;
  }

  private changed(delay: number): void {
    // Where nothing is saved, a change taken back is no change.
    if (this.kept !== 'server') {
      this.unsaved = this.kept;
      for (const [id, setting] of this.changes) if (same(setting, untouched)) this.changes.delete(id);
    }
    this.publish();
    this.save(delay);
  }

  private publish(): void {
    const volumes = new Map<number, number>();
    for (const id of new Set([...this.saved.keys(), ...this.changes.keys(), ...this.blocked])) {
      const percent = this.playing(id);
      if (percent !== full) volumes.set(id, percent / full);
    }
    // Signing out leaves the room as it plays until voice has ended: nobody
    // muted is heard in its last moments. The next account starts with its own.
    if (this.account !== null) this.env.apply(volumes);
    const said = this.changes.size > 0 && this.unsaved !== null ? unsavedWords[this.unsaved]
      : this.kept === 'server' && !this.loaded && this.unread ? unreadWords : null;
    if (said === this.said) return;
    this.said = said;
    for (const listener of this.listeners) listener();
  }

  // load reads the document, once at a time.
  private load(): Promise<void> {
    if (this.readTimer !== null) this.env.clock.clearTimeout(this.readTimer);
    this.readTimer = null;
    if (this.reading !== null) return this.reading;
    const mine = this.epoch;
    const writes = this.writes;
    const reading = this.env.read().then((result) => {
      if (mine !== this.epoch) return;
      this.reading = null;
      if (result.ok) {
        // A write since holds what is newer than this.
        if (writes !== this.writes) return;
        this.adopt(result.value);
      } else if (this.refusedForGood(result)) {
        // Nothing of theirs is saved by this sign-in, so there is nothing to say.
      } else {
        this.unread = true;
        this.failedReads++;
        if (passing(result)) this.readTimer = this.env.clock.setTimeout(() => { void this.load(); }, this.backoff(this.failedReads, result.retryAfter));
      }
      this.publish();
    });
    this.reading = reading;
    return reading;
  }

  private adopt(document: VoicePreferencesV1): void {
    this.saved = new Map(document.volumes.map((entry) => [entry.principal_id, settingOf(entry)]));
    this.loaded = true;
    this.readAt = this.env.now();
    this.unread = false;
    this.failedReads = 0;
  }

  // refusedForGood is whether the server will never take this sign-in's
  // settings: it is asked nothing more.
  private refusedForGood(result: { readonly code?: string }): boolean {
    if (result.code !== 'own_sign_in_required' && result.code !== 'guest_not_allowed') return false;
    this.kept = result.code === 'guest_not_allowed' ? 'guest' : 'own_sign_in';
    this.unsaved = this.kept;
    return true;
  }

  private backoff(failures: number, retryAfter = 0): number {
    return Math.max(Math.min(firstRetry * 2 ** (failures - 1), lastRetry), retryAfter * 1000);
  }

  // save sends what changed here after delay, or as soon as the last save is
  // done and far enough behind.
  private save(delay: number): void {
    if (this.kept !== 'server' || this.changes.size === 0 || this.account === null) return;
    const now = this.env.now();
    this.sentAt = this.sentAt.filter((at) => now - at < saveWindow);
    const last = this.sentAt.at(-1);
    const spacing = this.sentAt.length < quickSaves ? saveSpacing : slowSpacing;
    this.saveDue = Math.max(now + delay, last === undefined ? 0 : last + spacing);
    if (this.saveTimer !== null) this.env.clock.clearTimeout(this.saveTimer);
    this.saveTimer = null;
    // The save under way sends the rest when it is done.
    if (this.saving) return;
    if (this.saveDue <= now) void this.send();
    else this.saveTimer = this.env.clock.setTimeout(() => {
      this.saveTimer = null;
      void this.send();
    }, this.saveDue - now);
  }

  private async send(): Promise<void> {
    const mine = this.epoch;
    this.saving = true;
    const failure = await this.replace(mine);
    if (mine !== this.epoch) return;
    this.saving = false;
    const now = this.env.now();
    if (failure === null) {
      this.failedSaves = 0;
      this.unsaved = null;
      this.publish();
      // Changed again while it was being saved.
      this.save(Math.max(0, this.saveDue - now));
      return;
    }
    if (!this.refusedForGood(failure)) {
      this.unsaved = failure.code === tooMany ? 'full' : passing(failure) ? 'retrying' : 'refused';
      this.failedSaves++;
      if (this.unsaved === 'retrying') this.save(this.backoff(this.failedSaves, failure.retryAfter));
    }
    this.publish();
  }

  // replace reads the document, changes in it the people set here, and writes
  // it back: null once the server holds them. When another device wrote between
  // the two it does so again, from what that device left.
  private async replace(mine: number): Promise<Failure | null> {
    for (let again = 0; ; again++) {
      const failure = await this.replaceOnce(mine);
      if (failure?.status !== outdated || again === conflictRetries) return failure;
    }
  }

  private async replaceOnce(mine: number): Promise<Failure | null> {
    const read = await this.env.read();
    if (mine !== this.epoch) return null;
    if (!read.ok) return read;
    this.adopt(read.value);
    const sent = new Map(this.changes);
    const next = new Map(this.saved);
    for (const [id, setting] of sent) {
      if (same(setting, untouched)) next.delete(id);
      else next.set(id, setting);
    }
    if (next.size > MAX_VOICE_VOLUMES) return { ok: false, failure: 'invalid', code: tooMany };
    if (next.size !== this.saved.size || [...next].some(([id, setting]) => !same(this.saved.get(id) ?? untouched, setting))) {
      this.sentAt.push(this.env.now());
      this.writes++;
      const written = await this.env.write({ volumes: [...next].map(([id, setting]) => entryOf(id, setting)) }, read.tag);
      this.writes++;
      if (mine !== this.epoch) return null;
      if (!written.ok) return written;
      this.adopt(written.value);
    }
    // Saved, unless it was changed again meanwhile.
    for (const [id, setting] of sent) if (this.changes.get(id) === setting) this.changes.delete(id);
    return null;
  }
}

type Failure = Extract<ApiResult<never>, { readonly ok: false }>;

// The page's own code for a document over the server's limit, which is not sent.
const tooMany = 'too_many_volumes';

const clock: Clock = {
  setTimeout: (run, ms) => window.setTimeout(run, ms),
  clearTimeout: (handle) => { window.clearTimeout(handle as number); },
};

const onShown: VolumesEnv['onShown'] = (callback) => {
  const changed = () => { if (document.visibilityState === 'visible') callback(); };
  document.addEventListener('visibilitychange', changed);
  return () => { document.removeEventListener('visibilitychange', changed); };
};

// personVolumes is the page's own, over the API.
export function personVolumes(apply: VolumesEnv['apply']): PersonVolumes {
  return new PersonVolumes({ clock, now: Date.now, read: readVoicePreferences, write: writeVoicePreferences, onShown, apply });
}
