// One activation of a profile, in Electron (issue #945): its own identity in
// main (a Session, the Client and Service over it, its feeds), its own
// document gate, and its own window in a fresh in-memory partition. Nothing
// is shared with the activation before it or after it, so nothing of one
// profile's can reach another's: a switch makes all of this anew and destroys
// the old.
//
// Input: the app's fixed environment and the profile to open with the
// credential main found for it. Output: an Activation for the switch sequence,
// and a Live that the one IPC registry reads its current parts from.
import { GeometricSampler, type FeedDiagnosticKey, type MainLog } from '../diagnostics.ts';
import type { BrowserWindow } from 'electron';

import { FEED_EVENTS } from '../../shared/bridge-names.ts';
import type { Health } from '../../../web/src/schema/health.ts';
import { whoAmIResponseV1 } from '../../../web/src/schema/principal.ts';
import { fromServer } from '../../../web/src/schema/validate.ts';
import { Client } from '../api/client.ts';
import { Feeds, type Connect, type FeedsDeps } from '../api/feeds.ts';
import type { Files } from '../files.ts';
import { Service } from '../api/service.ts';
import { Session } from '../api/session.ts';
import { DocumentGate } from '../document.ts';
import { guardSession, type GuardDeps } from '../guards.ts';
import type { ContentsLike } from '../ipc.ts';
import { handle, SCHEME, type Manifest, type SchemeDeps } from '../scheme.ts';
import { createWindow, partitionFor, type WindowMaximized } from '../window.ts';
import type { HealthResult } from '../compat.ts';
import type { ActivationSpec, ProbeResult, StoredCheck } from './service.ts';
import { accountFromWhoami, type Account, type Activation } from './switch.ts';

export interface ActivationEnv {
  readonly packaged: boolean;
  readonly appPath: string;
  readonly maximized?: WindowMaximized;
  readonly manifest: Manifest;
  readonly readUi: (path: string) => Promise<Uint8Array>;
  readonly connect: Connect;
  // The attachments of one activation: over its own client and session.
  // What the session's guards need: the same ones installGuards gave the web
  // contents, so that a new partition keeps the clipboard and link rules.
  readonly guard: GuardDeps;
  readonly personFrame?: FeedsDeps['personFrame'];
  readonly personClosed?: FeedsDeps['personClosed'];
  readonly feedSamples: GeometricSampler<FeedDiagnosticKey>;
  readonly makeFiles: (client: Client, session: Session) => Files;
  readonly now: () => number;
  readonly log: MainLog;
}

// What the one IPC registry calls into: always the newest activation's parts.
// The parts of a finished activation stay until the next opens, and answer
// nothing (their window is gone, so every caller is refused).
export class Live {
  service: Service | null = null;
  feeds: Feeds | null = null;
  files: Files | null = null;
  gate: DocumentGate = new DocumentGate();
  window: BrowserWindow | null = null;
  // True while an activation's window is being destroyed on purpose, so that
  // the last window closing is not the app ending.
  destroying = false;

  owned(): ContentsLike | null {
    return this.window === null || this.window.isDestroyed() ? null : this.window.webContents;
  }
}

type Bounds = { x: number; y: number; width: number; height: number };

export function activationFactory(env: ActivationEnv, live: Live): (spec: ActivationSpec) => Promise<Activation> {
  let bounds: Bounds | undefined;
  // The same installed files back every partition.
  const scheme: SchemeDeps = {
    manifest: env.manifest,
    readFile: (path) => env.readUi(path),
    log: env.log,
    samples: new GeometricSampler(),
  };
  return (spec) => {
    const { profile, token, onRevokeAll } = spec;
    const identity = new Session();
    const client = new Client({ fetch: globalThis.fetch, session: identity });
    const service = new Service({ client, session: identity, now: env.now, log: env.log, onInvalid: spec.onInvalid,
      ...(onRevokeAll === undefined ? {} : { onRevokeAll }),
    });
    if (profile !== null) {
      identity.setOrigin(profile.origin);
      if (token !== null) identity.adopt(token);
    }
    const gate = new DocumentGate();
    let window: BrowserWindow | null = null;
    const owned = (): ContentsLike | null => (window === null || window.isDestroyed() ? null : window.webContents);
    const feeds = new Feeds({
      session: identity,
      client,
      connect: env.connect,
      ...(env.personFrame === undefined ? {} : { personFrame: env.personFrame }),
      ...(env.personClosed === undefined ? {} : { personClosed: env.personClosed }),
      deliver: (document, event) => {
        const contents = owned();
        if (contents !== null && gate.shows(document)) window?.webContents.send(FEED_EVENTS, event);
      },
      log: env.log,
      samples: env.feedSamples,
    });
    gate.onEnd((current) => {
      feeds.endDocument(current);
    });
    window = createWindow(env.packaged, env.appPath, gate, {
      partition: partitionFor(spec.generation),
      ...(bounds === undefined ? {} : { bounds }),
      ...(env.maximized === undefined ? {} : { maximized: env.maximized }),
      prepare: (made) => {
        const ses = made.webContents.session;
        guardSession(ses, env.guard);
        ses.protocol.handle(SCHEME, (request) => handle(request, scheme));
      },
    });
    live.service = service;
    live.feeds = feeds;
    live.files = env.makeFiles(client, identity);
    live.gate = gate;
    live.window = window;

    const activation: Activation = {
      profileId: profile?.id ?? null,
      token: () => identity.capture().token,
      beginRestore: () => {
        if (profile === null || identity.signedIn || window.isDestroyed()) return null;
        const before = identity.capture();
        const document = gate.generation;
        const stillSignedOut = (): boolean => identity.current(before) && gate.shows(document) && !window.isDestroyed();
        return {
          stillSignedOut,
          apply: (token) => {
            if (!stillSignedOut()) return;
            // End the signed-out document's IPC and feeds before the new
            // identity can be used. The gate reopens on navigation commit.
            gate.begin();
            if (token !== null) identity.adopt(token);
            // The same window and profile stay in place. The shell reads the
            // verdict and restores its stand-in when the new document mounts.
            window.webContents.reload();
          },
        };
      },
      voiceCredential: () => identity.voiceCredential(),
      voiceGeneration: () => identity.signedIn && identity.origin !== null ? identity.generation : null,
      voiceCurrent: (generation) => identity.generation === generation && live.service === service,
      async whoami(): Promise<Account | null> {
        const outcome = await service.restore();
        if (!outcome.ok || outcome.who === null || fromServer(whoAmIResponseV1)(outcome.who).length > 0) return null;
        const who = outcome.who;
        return accountFromWhoami(who);
      },
      signOut: () => service.signOut(),
      endSockets: () => {
        gate.begin();
      },
      endRequests: () => {
        identity.forget();
      },
      async destroy() {
        const w = window;
        if (w.isDestroyed()) return;
        const ses = w.webContents.session;
        // Never the size of full screen (#3661): the one it had before.
        if (!w.isMaximized()) bounds = w.isFullScreen() ? w.getNormalBounds() : w.getBounds();
        live.destroying = true;
        try {
          await new Promise<void>((done) => {
            w.once('closed', () => {
              done();
            });
            w.destroy();
          });
        } finally {
          live.destroying = false;
        }
        // The partition is in memory; what it held is dropped now rather than
        // when the process ends.
        await ses.clearStorageData().catch(() => undefined);
        await ses.clearCache().catch(() => undefined);
        await ses.clearAuthCache().catch(() => undefined);
        await ses.closeAllConnections().catch(() => undefined);
      },
    };
    return Promise.resolve(activation);
  };
}

// probe asks an address whether it is a Conch server: /healthz, with no
// credential, through the same client (so the same trust and redirect rules).
export function prober(log: MainLog): (origin: string) => Promise<ProbeResult> {
  return async (origin) => {
    const session = new Session();
    session.setOrigin(origin);
    const client = new Client({ fetch: globalThis.fetch, session });
    const exchange = await client.send({ op: 'health' });
    session.forget();
    if (exchange.kind === 'none') {
      if (exchange.reason === 'certificate') return 'certificate';
      if (exchange.reason === 'invalid' || exchange.reason === 'oversize' || exchange.reason === 'redirect') return 'not-conch';
      log('conch-desktop: an address did not answer');
      return 'unreachable';
    }
    return exchange.kind === 'answer' && exchange.status === 200 ? 'ok' : 'not-conch';
  };
}

// healthReader asks an address what /healthz says of its release, with no
// credential, through the same client (so the same trust and redirect rules):
// the version it names. A different document counts as an answer with no
// version. An absent response or a status other than 200 is no answer.
// Strict (the sweep of #2217, which opens an older build's
// saved sign-in only for a server that answers): only the health document is
// an answer, and anything else at 200 is not.
export function healthReader(options: { readonly strict?: boolean } = {}): (origin: string) => Promise<HealthResult> {
  return async (origin) => {
    const session = new Session();
    session.setOrigin(origin);
    const client = new Client({ fetch: globalThis.fetch, session });
    const exchange = await client.send({ op: 'health' });
    session.forget();
    if (exchange.kind === 'none') return exchange.reason === 'invalid' && options.strict !== true ? { kind: 'answered', version: null } : { kind: 'unreachable' };
    if (exchange.kind !== 'answer' || exchange.status !== 200) return { kind: 'unreachable' };
    // The health operation has already validated the response against schema.Health.
    const body = exchange.body as Health;
    return { kind: 'answered', version: body.version, ...(body.operators_as_members === true && { operatorsAsMembers: true }) };
  };
}

// revoker tells a server that a credential held for a profile that is not
// active is over: a session of its own, the same client, the same revocation as
// sign-out. It never raises.
export function revoker(log: MainLog): (origin: string, token: string) => Promise<'ended' | 'unconfirmed' | 'unsent'> {
  return async (origin, token) => {
    const session = new Session();
    const client = new Client({ fetch: globalThis.fetch, session });
    const service = new Service({ client, session, now: Date.now, log });
    session.setOrigin(origin);
    session.adopt(token);
    return service.signOut().catch(() => 'unsent' as const);
  };
}

// verifier asks a server who a stored credential is, in a session of its own
// and before any window holds it (issue #945: a restored credential is checked
// against the principal its profile is bound to). It never raises.
export function verifier(log: MainLog): (origin: string, token: string) => Promise<StoredCheck> {
  return async (origin, token) => {
    const session = new Session();
    const client = new Client({ fetch: globalThis.fetch, session });
    const service = new Service({ client, session, now: Date.now, log });
    session.setOrigin(origin);
    session.adopt(token);
    try {
      const outcome = await service.restore();
      if (outcome.ok && outcome.who !== null && fromServer(whoAmIResponseV1)(outcome.who).length === 0) {
        const who = outcome.who;
        return { kind: 'account', account: accountFromWhoami(who) };
      }
      return !outcome.ok && outcome.kind === 'unauthorized' ? { kind: 'rejected' } : { kind: 'unreachable' };
    } catch {
      return { kind: 'unreachable' };
    } finally {
      session.forget();
    }
  };
}
