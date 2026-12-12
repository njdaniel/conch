// Fakes for the profile tests: files in memory, a vault in memory, and
// activations that record what was done to them.
import type { ProfileFiles, ReadText } from '../../main/profiles/files.ts';
import type { ActivationSpec } from '../../main/profiles/service.ts';
import type { Account, Activation } from '../../main/profiles/switch.ts';
import type { Classification, GetResult, LegacyDecide, LegacyEnd, PutResult, RemoveResult, Vault } from '../../main/vault/vault.ts';

export interface MemoryFiles extends ProfileFiles {
  text: string | null;
  readonly writes: number;
  readonly dirs: Set<string>;
  readonly quarantined: number;
  // What the last quarantine moved aside.
  readonly aside: string[];
  failQuarantine: boolean;
  failWrite: boolean;
}

export function memoryFiles(initial?: string): MemoryFiles {
  const state = { text: initial ?? null, writes: 0, dirs: new Set<string>(), quarantined: 0, aside: [] as string[], failQuarantine: false, failWrite: false };
  return {
    get text() {
      return state.text;
    },
    get writes() {
      return state.writes;
    },
    get dirs() {
      return state.dirs;
    },
    get quarantined() {
      return state.quarantined;
    },
    get aside() {
      return state.aside;
    },
    get failQuarantine() {
      return state.failQuarantine;
    },
    set failQuarantine(v: boolean) {
      state.failQuarantine = v;
    },
    get failWrite() {
      return state.failWrite;
    },
    set failWrite(v: boolean) {
      state.failWrite = v;
    },
    read: (): Promise<ReadText> => Promise.resolve(state.text === null ? { kind: 'absent' } : { kind: 'text', text: state.text }),
    write: (text) => {
      if (state.failWrite) return Promise.reject(new Error('disk full'));
      state.writes++;
      state.text = text;
      return Promise.resolve();
    },
    quarantine: () => {
      if (state.failQuarantine) return Promise.reject(new Error('EXDEV'));
      state.quarantined++;
      if (state.text !== null) state.aside.push(state.text);
      state.text = null;
      return Promise.resolve();
    },
    ensureProfileDir: (id) => {
      state.dirs.add(id);
      return Promise.resolve();
    },
    removeProfileDir: (id) => {
      state.dirs.delete(id);
      return Promise.resolve();
    },
  };
}

export interface FakeVault extends Vault {
  classification: Classification;
  readonly secrets: Map<string, string>;
  removeFails: boolean;
  // remove never answers (a keyring prompt that is never closed).
  removeHangs: boolean;
  // put waits for this before it writes, when set.
  putGate: Promise<void> | null;
  unusable: Set<string>;
  // Entries an older build sealed with the built-in key (issue #2217), by
  // profile id: what a decrypt would give.
  readonly legacy: Map<string, string>;
  // The search for them fails, or never answers.
  findFails: boolean;
  findHangs: boolean;
  // Legacy entries that cannot be decrypted, or deleted.
  unopenable: Set<string>;
  legacyRemoveFails: boolean;
  readonly calls: string[];
}

export function fakeVault(classification: Classification = { kind: 'protected' }): FakeVault {
  const secrets = new Map<string, string>();
  const legacy = new Map<string, string>();
  const calls: string[] = [];
  // One operation at a time per profile id, in the order they were asked, as
  // the real vault does.
  const tails = new Map<string, Promise<unknown>>();
  const serial = <T>(id: string, op: () => Promise<T>): Promise<T> => {
    const run = (tails.get(id) ?? Promise.resolve()).then(op);
    tails.set(id, run.catch(() => undefined));
    return run;
  };
  const vault: FakeVault = {
    classification,
    secrets,
    removeFails: false,
    removeHangs: false,
    putGate: null,
    unusable: new Set(),
    legacy,
    findFails: false,
    findHangs: false,
    unopenable: new Set(),
    legacyRemoveFails: false,
    calls,
    classify: () => Promise.resolve(vault.classification),
    put(id, secret): Promise<PutResult> {
      calls.push(`put ${id}`);
      return serial(id, async () => {
        if (vault.classification.kind !== 'protected') return vault.classification;
        if (vault.putGate !== null) await vault.putGate;
        secrets.set(id, secret);
        legacy.delete(id);
        return { kind: 'stored' } as const;
      });
    },
    // As the real vault: the entry is read in the profile's turn, and what
    // the keyring says about it is answered outside the turn, so a remove
    // asked meanwhile is not held up by it (and cannot be beaten by it).
    get(id): Promise<GetResult> {
      calls.push(`get ${id}`);
      return serial<{ done: GetResult } | { secret: string }>(id, () => {
        if (legacy.has(id)) {
          // Sealed with the built-in key: deleted unread, as the real vault does.
          if (vault.legacyRemoveFails) return Promise.resolve({ done: { kind: 'unusable' } } as const);
          legacy.delete(id);
          return Promise.resolve({ done: { kind: 'legacyRemoved' } } as const);
        }
        if (vault.unusable.has(id)) return Promise.resolve({ done: { kind: 'unusable' } } as const);
        const secret = secrets.get(id);
        if (secret === undefined) return Promise.resolve({ done: { kind: 'absent' } } as const);
        return Promise.resolve({ secret });
      }).then((read): GetResult => {
        if ('done' in read) return read.done;
        if (vault.classification.kind !== 'protected') return vault.classification;
        return { kind: 'found', secret: read.secret };
      });
    },
    // As the real vault: no decrypt and no turn; a legacy (built-in key) or
    // unusable entry is not one a get could open.
    has(id): Promise<boolean> {
      return Promise.resolve(secrets.has(id) && !legacy.has(id) && !vault.unusable.has(id));
    },
    remove(id): Promise<RemoveResult> {
      calls.push(`remove ${id}`);
      return serial(id, (): Promise<RemoveResult> => {
        if (vault.removeHangs) return new Promise<RemoveResult>(() => undefined);
        if (vault.removeFails) return Promise.resolve({ kind: 'failed' });
        secrets.delete(id);
        legacy.delete(id);
        return Promise.resolve({ kind: 'removed' });
      });
    },
    findLegacy(): Promise<readonly string[]> {
      calls.push('find-legacy');
      if (vault.findHangs) return new Promise<readonly string[]>(() => undefined);
      if (vault.findFails) return Promise.reject(new Error('EACCES'));
      return Promise.resolve([...legacy.keys()].sort());
    },
    endLegacy<T>(id: string, decide: LegacyDecide<T>): Promise<LegacyEnd<T>> {
      calls.push(`end-legacy ${id}`);
      return serial(id, async (): Promise<LegacyEnd<T>> => {
        const secret = legacy.get(id);
        if (secret === undefined) return { kind: 'not-legacy' };
        // Decided in the turn, as the real vault does.
        const use = await decide();
        let used: { readonly value: T } | null = null;
        if (use !== null && !vault.unopenable.has(id)) {
          calls.push(`decrypt ${id}`);
          used = { value: await use(secret) };
        }
        if (vault.legacyRemoveFails) return used === null ? { kind: 'ended', opened: false, removed: false } : { kind: 'ended', opened: true, used: used.value, removed: false };
        legacy.delete(id);
        return used === null ? { kind: 'ended', opened: false, removed: true } : { kind: 'ended', opened: true, used: used.value, removed: true };
      });
    },
  };
  return vault;
}

export interface FakeActivation extends Activation {
  readonly spec: ActivationSpec;
  held: string | null;
  account: Account | null;
  readonly done: string[];
  signedOut: boolean;
  // The window's document, as activation.ts's gate: a restore applied (with
  // or without a credential) reloads it, and a restore target taken before
  // that is stale. committed is false between the reload and its commit;
  // autoCommit (on by default) commits it in a microtask.
  document: number;
  committed: boolean;
  autoCommit: boolean;
}

// A factory that records every activation it makes, and everything done to
// each, in one shared log with a counter standing in for the clock.
export function fakeFactory(log: string[] = []) {
  const made: FakeActivation[] = [];
  const create = (spec: ActivationSpec): Promise<Activation> => {
    const n = made.length;
    const activation: FakeActivation = {
      spec,
      held: spec.token,
      account: null,
      done: [],
      signedOut: false,
      document: 0,
      committed: true,
      autoCommit: true,
      profileId: spec.profile?.id ?? null,
      token: () => activation.held,
      beginRestore: () => {
        if (activation.held !== null || activation.done.length > 0) return null;
        const mine = activation.document;
        const stillSignedOut = (): boolean => activation.held === null && activation.done.length === 0 && activation.committed && activation.document === mine;
        return {
          stillSignedOut,
          apply: (token) => {
            if (!stillSignedOut()) return;
            // gate.begin(), then the reload: the old document is over.
            activation.document++;
            activation.committed = false;
            activation.held = token;
            if (activation.autoCommit) {
              queueMicrotask(() => {
                activation.committed = true;
              });
            }
          },
        };
      },
      voiceGeneration: () => null,
      voiceCredential: () => null,
      voiceCurrent: () => activation.held !== null,
      whoami: () => Promise.resolve(activation.account),
      signOut: () => {
        activation.held = null;
        activation.signedOut = true;
        log.push(`${String(n)}:sign-out`);
        return Promise.resolve('ended');
      },
      endSockets: () => {
        activation.done.push('sockets');
        log.push(`${String(n)}:sockets`);
      },
      endRequests: () => {
        activation.held = null;
        activation.done.push('requests');
        log.push(`${String(n)}:requests`);
      },
      destroy: () => {
        activation.done.push('renderer');
        log.push(`${String(n)}:renderer`);
        return Promise.resolve();
      },
    };
    made.push(activation);
    log.push(`${String(n)}:open ${spec.profile?.id.slice(0, 4) ?? 'chooser'}`);
    return Promise.resolve(activation);
  };
  return { made, create, log };
}

export const ORIGIN_A = 'https://a.example';
export const ORIGIN_B = 'https://b.example';
