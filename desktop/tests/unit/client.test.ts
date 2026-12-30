import { afterEach, describe, expect, it, vi } from 'vitest';
import { readFileSync } from 'node:fs';

import { Client } from '../../main/api/client.ts';
import { Session } from '../../main/api/session.ts';
import { Files } from '../../main/files.ts';
import { makePki, sendJson, startHttp, startHttps, stack, who, type Fake, type Pki } from './support.ts';

const servers: Fake[] = [];
afterEach(async () => {
  await Promise.all(servers.splice(0).map((s) => s.close()));
});
const serve = async (...args: Parameters<typeof startHttp>): Promise<Fake> => {
  const fake = await startHttp(...args);
  servers.push(fake);
  return fake;
};

describe('the request executor', () => {
  it('preserves the server call revision in a desktop action conflict', async () => {
    const body = readFileSync(new URL('../../../pkg/schema/testdata/private-call-conflict-v1.json', import.meta.url), 'utf8');
    const session = new Session();
    session.setOrigin('https://chat.example');
    session.adopt('local-test-credential');
    const client = new Client({ session, fetch: () => Promise.resolve(new Response(body, { status: 409 })) });
    expect(await client.send({
      op: 'acceptPrivateCall',
      params: { call: 'c4Kq9ZxT2mWb7LpR1vNs3A' },
      body: { action_id: '0f1e2d3c4b5a69788796a5b4c3d2e1f0', revision: 1 },
    })).toMatchObject({ kind: 'answer', status: 409, body: { code: 'call_state_changed', call: { revision: 2 } } });
  });
  it('sends the bearer for a bearer operation only, and never an Origin or a Cookie', async () => {
    const fake = await serve((_r, res) => {
      sendJson(res, 200, who);
    });
    const { session, client } = stack();
    session.setOrigin(fake.origin);
    session.adopt('bearer-canary-1');
    await client.send({ op: 'whoami' });
    await client.send({ op: 'health' });
    const [authed, open] = fake.seen;
    expect(authed?.headers['authorization']).toBe('Bearer bearer-canary-1');
    expect(open?.headers['authorization']).toBeUndefined();
    for (const seen of fake.seen) {
      expect(seen.headers['origin']).toBeUndefined();
      expect(seen.headers['cookie']).toBeUndefined();
      expect(seen.headers['referer']).toBeUndefined();
    }
  });

  it('sends Conch-Preview-As on a previewable read only, and on no other request (issue #1540)', async () => {
    const fake = await serve((_r, res) => {
      sendJson(res, 200, {});
    });
    const { session, client } = stack();
    session.setOrigin(fake.origin);
    session.adopt('t');
    await client.send({ op: 'listChannels', previewAs: 7 });
    await client.send({ op: 'listChannels' });
    // Anything not marked previewable in the table is refused before the wire.
    const refused = [
      await client.send({ op: 'whoami', previewAs: 7 }),
      await client.send({ op: 'postMessage', params: { channel: 'a' }, body: { body: 'x' }, previewAs: 7 }),
      await client.send({ op: 'health', previewAs: 7 }),
    ];
    expect(refused.map((x) => x.kind)).toEqual(['none', 'none', 'none']);
    expect(fake.seen).toHaveLength(2);
    expect(fake.seen[0]?.headers['conch-preview-as']).toBe('7');
    expect(fake.seen[1]?.headers['conch-preview-as']).toBeUndefined();
  });

  it('sends If-Match on a conditional write only, and gives the tag of a tagged read only (issue #3581)', async () => {
    const tag = `"${'a'.repeat(64)}"`;
    const policy = { policy: 'all', muted: [], preview: true, quiet_when_unreachable: false };
    let etag = tag;
    const fake = await serve((r, res) => {
      res.setHeader('ETag', etag);
      if (r.method === 'PUT') sendJson(res, 412, { code: 'conflict', message: 'changed' });
      else sendJson(res, 200, r.url === '/v1/voice/preferences' ? { volumes: [] } : policy);
    });
    const { session, client } = stack();
    session.setOrigin(fake.origin);
    session.adopt('t');
    const body = { volumes: [] };
    expect(await client.send({ op: 'getVoicePreferences' })).toMatchObject({ kind: 'answer', status: 200, etag: tag });
    expect(await client.send({ op: 'putVoicePreferences', body, ifMatch: tag })).toMatchObject({ kind: 'answer', status: 412, ok: false, body: { code: 'conflict' } });
    await client.send({ op: 'putVoicePreferences', body });
    const other = await client.send({ op: 'getNotificationPreferences' });
    expect(other).toMatchObject({ kind: 'answer', status: 200 });
    expect(other).not.toHaveProperty('etag');
    etag = `W/${tag}`;
    expect(await client.send({ op: 'getVoicePreferences' })).not.toHaveProperty('etag');
    expect(fake.seen.map((r) => r.headers['if-match'])).toEqual([undefined, tag, undefined, undefined, undefined]);
    expect(await client.send({ op: 'putNotificationPreferences', body: policy, ifMatch: tag })).toEqual({ kind: 'none', reason: 'unsupported' });
    expect(fake.seen).toHaveLength(5);
  });

  it('builds the URL from the operation and encodes a value into one path segment', async () => {
    const fake = await serve((_r, res) => {
      sendJson(res, 200, { messages: [] });
    });
    const { session, client } = stack();
    session.setOrigin(fake.origin);
    session.adopt('t');
    await client.send({ op: 'listMessages', params: { channel: 'a b' }, query: 'limit=3' });
    expect(fake.seen[0]?.url).toBe('/v2/channels/a%20b/messages?limit=3');
    expect(fake.seen[0]?.method).toBe('GET');
  });

  it('refuses a path value that would leave its segment, without asking anyone', async () => {
    const fake = await serve((_r, res) => {
      sendJson(res, 200, {});
    });
    const { session, client } = stack();
    session.setOrigin(fake.origin);
    session.adopt('t');
    for (const channel of ['a/b', '..', 'a%2fb']) {
      expect(await client.send({ op: 'listMessages', params: { channel } })).toEqual({ kind: 'none', reason: 'unsupported' });
    }
    expect(fake.seen).toHaveLength(0);
  });

  it('is a 401 without asking when there is no credential, and with no address there is no request', async () => {
    const fake = await serve((_r, res) => {
      sendJson(res, 200, who);
    });
    const { session, client } = stack();
    expect(await client.send({ op: 'whoami' })).toEqual({ kind: 'none', reason: 'no-server' });
    session.setOrigin(fake.origin);
    expect(await client.send({ op: 'whoami' })).toEqual({ kind: 'unauthorized' });
    expect(fake.seen).toHaveLength(0);
  });

  it('does not follow a redirect, on a bearer operation or any other, and the target never sees the credential', async () => {
    const target = await serve((_r, res) => {
      sendJson(res, 200, who);
    });
    const origin = await serve((_r, res) => {
      res.writeHead(307, { Location: `${target.origin}/v1/whoami` });
      res.end();
    });
    const { session, client } = stack();
    session.setOrigin(origin.origin);
    session.adopt('redirect-canary');
    expect(await client.send({ op: 'whoami' })).toEqual({ kind: 'none', reason: 'redirect' });
    expect(await client.send({ op: 'login', body: { name: 'a', password: 'redirect-password' } })).toEqual({ kind: 'none', reason: 'redirect' });
    expect(target.seen).toHaveLength(0);
    // The signed-in state is untouched: a redirect is not a 401.
    expect(session.signedIn).toBe(true);
  });

  it('refuses a response over the cap, declared or streamed', async () => {
    const fake = await serve((request, res) => {
      if (request.url.endsWith('/healthz')) {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.write('{"status":"');
        res.write('x'.repeat(5000));
        res.end('"}');
        return;
      }
      sendJson(res, 200, who);
    });
    const { session } = stack();
    const client = new Client({ fetch: globalThis.fetch, session, maxResponseBytes: 1000 });
    session.setOrigin(fake.origin);
    session.adopt('t');
    expect(await client.send({ op: 'health' })).toEqual({ kind: 'none', reason: 'oversize' });
    expect((await client.send({ op: 'whoami' })).kind).toBe('answer');
  });

  it('validates the answer before anyone sees it', async () => {
    const fake = await serve((request, res) => {
      sendJson(res, 200, request.url === '/v1/whoami' ? { id: 'seven' } : { not: 'an error' });
    });
    const { session, client } = stack();
    session.setOrigin(fake.origin);
    session.adopt('t');
    expect(await client.send({ op: 'whoami' })).toEqual({ kind: 'none', reason: 'invalid' });
  });

  it('passes a refusal’s error document and drops any other body of a refusal', async () => {
    let n = 0;
    const fake = await serve((_r, res) => {
      n++;
      if (n === 1) sendJson(res, 429, { code: 'rate_limited', message: 'slow' }, { 'Retry-After': '12', 'X-Request-Id': 'rid-9' });
      else sendJson(res, 500, { stack: 'secret internals' });
    });
    const { session, client } = stack();
    session.setOrigin(fake.origin);
    session.adopt('t');
    expect(await client.send({ op: 'listChannels' })).toEqual({
      kind: 'answer',
      status: 429,
      ok: false,
      body: { code: 'rate_limited', message: 'slow' },
      retryAfter: 12,
      requestId: 'rid-9',
    });
    expect(await client.send({ op: 'listChannels' })).toEqual({ kind: 'answer', status: 500, ok: false });
  });

  it('keeps the code and message of a refusal that carries a key added later (issue #1534)', async () => {
    const fake = await serve((_r, res) => {
      sendJson(res, 401, { code: 'auth_failed', message: 'Wrong password', added_later: true });
    });
    const { session, client } = stack();
    session.setOrigin(fake.origin);
    const answer = await client.send({ op: 'login', body: { name: 'a', password: 'b' } });
    expect(answer).toMatchObject({ kind: 'answer', status: 401, body: { code: 'auth_failed', message: 'Wrong password' } });
  });

  it('signs out on a 401 for a bearer operation, but not for one that takes a secret, and not for a sign-in', async () => {
    const fake = await serve((_r, res) => {
      sendJson(res, 401, { code: 'auth_failed', message: 'no' });
    });
    const { session, client } = stack();
    session.setOrigin(fake.origin);
    session.adopt('t');
    const secret = await client.send({ op: 'reauth', body: { password: 'p' } });
    expect(secret).toMatchObject({ kind: 'answer', status: 401 });
    expect(session.signedIn).toBe(true);
    expect(await client.send({ op: 'login', body: { name: 'a', password: 'b' } })).toMatchObject({ kind: 'answer', status: 401 });
    expect(session.signedIn).toBe(true);
    expect(await client.send({ op: 'whoami' })).toEqual({ kind: 'unauthorized' });
    expect(session.signedIn).toBe(false);
  });

  it('drops an answer that arrives for an older generation, and aborts the request in flight', async () => {
    let release: () => void = () => undefined;
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    const fake = await serve((_r, res) => {
      void gate.then(() => {
        sendJson(res, 200, who);
      });
    });
    const { session, client } = stack();
    session.setOrigin(fake.origin);
    session.adopt('account-a');
    const pending = client.send({ op: 'whoami' });
    await new Promise((r) => setTimeout(r, 50));
    // The identity changes (sign-out, a switch) while the answer is delayed.
    session.forget();
    session.adopt('account-b');
    release();
    expect(await pending).toEqual({ kind: 'none', reason: 'stale' });
  });

  it('drops a late answer even when the request was not aborted in time (a response already read)', async () => {
    const fake = await serve((_r, res) => {
      sendJson(res, 200, who);
    });
    const { session, client } = stack();
    session.setOrigin(fake.origin);
    session.adopt('a');
    const capture = session.capture();
    session.forget();
    expect(await client.send({ op: 'whoami', capture })).toEqual({ kind: 'none', reason: 'stale' });
  });

  it('sends no body unless the caller has one, and a JSON body with its type', async () => {
    const fake = await serve((_r, res) => {
      sendJson(res, 200, {});
    });
    const { session, client } = stack();
    session.setOrigin(fake.origin);
    session.adopt('t');
    await client.send({ op: 'listChannels' });
    await client.send({ op: 'markRead', params: { channel: 'a' }, body: { last_seen_id: 3 } });
    expect(fake.seen[0]?.headers['content-type']).toBeUndefined();
    expect(fake.seen[1]?.headers['content-type']).toBe('application/json');
    expect(fake.seen[1]?.body).toBe('{"last_seen_id":3}');
  });
});

describe('TLS', () => {
  let pki: Pki;
  afterEach(() => {
    pki.cleanup();
  });

  it('fails closed on a certificate this machine does not trust, and sends nothing after the handshake', async () => {
    pki = makePki();
    const https = await startHttps(pki, (_r, res) => {
      sendJson(res, 200, who);
    });
    servers.push(https);
    const session = new Session();
    const client = new Client({ fetch: globalThis.fetch, session });
    session.setOrigin(https.origin);
    session.adopt('tls-canary-token');
    expect(await client.send({ op: 'whoami' })).toEqual({ kind: 'none', reason: 'certificate' });
    expect(https.seen).toHaveLength(0);
  });

  it('is a plain no-answer, not a certificate failure, for a closed port', async () => {
    pki = makePki();
    const session = new Session();
    const client = new Client({ fetch: globalThis.fetch, session });
    const fake = await serve(() => undefined);
    const closed = fake.origin;
    await fake.close();
    servers.length = 0;
    session.setOrigin(closed);
    expect(await client.send({ op: 'health' })).toEqual({ kind: 'none' });
  });
});

describe('the identity', () => {
  it('counts a change of address, a credential and a sign-out as new identities, and ignores the same address again', () => {
    const { session } = stack();
    const g0 = session.generation;
    session.setOrigin('http://127.0.0.1:1');
    session.adopt('a');
    const g1 = session.generation;
    expect(g1).toBeGreaterThan(g0);
    session.setOrigin('http://127.0.0.1:1');
    expect(session.generation).toBe(g1);
    expect(session.forget()).toBe('a');
    expect(session.generation).toBeGreaterThan(g1);
    expect(session.forget()).toBeNull();
    session.adopt('b');
    session.setOrigin('http://127.0.0.1:2');
    expect(session.signedIn).toBe(false);
  });

  it('keeps a challenge as a handle, once, until it ends, and not past a new identity', () => {
    const { session } = stack();
    const handle = session.keepChallenge('real-challenge', 1_000);
    expect(handle).not.toContain('real-challenge');
    expect(session.challenge(handle, 999)).toBe('real-challenge');
    expect(session.challenge(handle, 1_000)).toBeNull();
    const again = session.keepChallenge('c2', 5_000);
    session.adopt('x');
    expect(session.challenge(again, 0)).toBeNull();
  });
});

describe('a 401 for a credential a password change has just replaced (issue #1046)', () => {
  // A conchd that takes NEW only, and holds the answer to a request carrying
  // OLD until released: the request was in flight when the change finished.
  const OLD = 'conch_old_rotation_canary';
  const NEW = 'conch_new_rotation_canary';
  async function racing() {
    let release: () => void = () => undefined;
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    const fake = await serve((r, res) => {
      const bearer = r.headers['authorization'];
      const answer = (): void => {
        if (bearer === `Bearer ${NEW}`) sendJson(res, 200, { channels: [] });
        else sendJson(res, 401, { code: 'unauthorized', message: 'no' });
      };
      if (r.url === '/v1/channels' && bearer === `Bearer ${OLD}`) void gate.then(answer);
      else answer();
    });
    const s = stack();
    s.session.setOrigin(fake.origin);
    s.session.adopt(OLD);
    return { ...s, fake, release };
  }
  const bearers = (fake: Fake): (string | undefined)[] => fake.seen.map((x) => x.headers['authorization']);

  it('re-sends a request in flight across the rotation exactly once, with the new credential, and stays signed in', async () => {
    const { session, client, fake, release } = await racing();
    const pending = client.send({ op: 'listChannels' });
    await vi.waitFor(() => {
      expect(fake.seen).toHaveLength(1);
    });
    expect(session.rotate(OLD, NEW)).toBe(true);
    release();
    expect(await pending).toMatchObject({ kind: 'answer', status: 200, ok: true });
    expect(bearers(fake)).toEqual([`Bearer ${OLD}`, `Bearer ${NEW}`]);
    expect(session.signedIn).toBe(true);
  });

  it('signs out when the re-send is refused too, and asks no third time', async () => {
    const fake = await serve((_r, res) => {
      sendJson(res, 401, { code: 'unauthorized', message: 'no' });
    });
    const { session, client } = stack();
    session.setOrigin(fake.origin);
    session.adopt(OLD);
    const pending = client.send({ op: 'listChannels' });
    session.rotate(OLD, NEW);
    expect(await pending).toEqual({ kind: 'unauthorized' });
    expect(session.signedIn).toBe(false);
    expect(fake.seen).toHaveLength(2);
  });

  it('signs out on a 401 for the credential in force', async () => {
    const { session, client, fake } = await racing();
    session.rotate(OLD, 'conch_revoked_since');
    expect(await client.send({ op: 'listChannels' })).toEqual({ kind: 'unauthorized' });
    expect(session.signedIn).toBe(false);
    expect(fake.seen).toHaveLength(1);
  });

  it.each([
    ['a sign-out', (s: Session) => {
        s.forget();
      }, false],
    ['a switch of account', (s: Session) => {
        s.adopt('conch_other_account');
      }, true],
    ['a switch of server', (s: Session) => {
        s.setOrigin('http://127.0.0.1:1');
      }, false],
  ])('does not re-send after %s', async (_name, change, signedIn) => {
    const { session, client, fake, release } = await racing();
    const pending = client.send({ op: 'listChannels' });
    await vi.waitFor(() => {
      expect(fake.seen).toHaveLength(1);
    });
    session.rotate(OLD, NEW);
    change(session);
    release();
    expect(await pending).toEqual({ kind: 'none', reason: 'stale' });
    expect(bearers(fake)).toEqual([`Bearer ${OLD}`]);
    expect(session.signedIn).toBe(signedIn);
  });

  it('does not re-send a write that carries a password', async () => {
    const fake = await serve((_r, res) => {
      sendJson(res, 401, { code: 'unauthorized', message: 'no' });
    });
    const { session, client } = stack();
    session.setOrigin(fake.origin);
    session.adopt(OLD);
    const pending = client.send({ op: 'convertGuest', body: { name: 'ada', password: 'pw-canary' } });
    session.rotate(OLD, NEW);
    expect(await pending).toEqual({ kind: 'unauthorized' });
    expect(fake.seen).toHaveLength(1);
    expect(session.signedIn).toBe(false);
  });
});

describe('two rotations while a save dialog is open (issue #2321)', () => {
  const T0 = 'conch_t0_rotation_canary';
  const T1 = 'conch_t1_rotation_canary';
  const T2 = 'conch_t2_rotation_canary';

  // A conchd that takes T2 only once the dialog is open (T0 and T1 were replaced
  // at the server), for a real Files.save over a real Client and Session.
  async function saving(inForce: string) {
    const fake = await serve((r, res) => {
      const isMeta = r.url.endsWith('/meta');
      // The metadata is asked before the dialog, while T0 was still valid.
      if (r.headers['authorization'] !== `Bearer ${inForce}` && !(isMeta && r.headers['authorization'] === `Bearer ${T0}`)) {
        sendJson(res, 401, { code: 'unauthorized', message: 'no' });
      } else if (r.url === '/v2/files/5') {
        res.writeHead(200).end(Buffer.from([1, 2, 3]));
      } else if (isMeta) {
        sendJson(res, 200, { schema: 'conch.file.v1', id: 5, channel_id: 1, uploader_id: 7, filename: 'a.png', media_type: 'image/png', size: 3, sha256: 'a'.repeat(64), created_at: '2026-11-01T00:00:00Z' });
      } else {
        sendJson(res, 200, { channels: [] });
      }
    });
    const s = stack();
    s.session.setOrigin(fake.origin);
    s.session.adopt(T0);
    const written: Uint8Array[] = [];
    let rotate: () => void = () => undefined;
    const files = new Files({
      client: s.client,
      session: s.session,
      chooseSavePath: () => {
        rotate();
        return Promise.resolve('/tmp/conch-2321-a.png');
      },
      writeFile: (_p, bytes) => {
        written.push(bytes);
        return Promise.resolve();
      },
      downloadsDir: () => '/tmp',
      join: (...p) => p.join('/'),
      isAbsolute: (p) => p.startsWith('/'),
      log: () => undefined,
    });
    return { ...s, fake, files, written, onDialog: (f: () => void) => { rotate = f; } };
  }

  it('fails the save stale, keeps the sign-in, and keeps T2 in use', async () => {
    const { session, client, fake, files, written, onDialog } = await saving(T2);
    onDialog(() => {
      expect(session.rotate(T0, T1)).toBe(true);
      expect(session.rotate(T1, T2)).toBe(true);
    });
    expect(await files.save(5)).toBe('failed');
    expect(written).toHaveLength(0);
    expect(session.signedIn).toBe(true);
    // The metadata went out with T0 and the download with T0 (the capture's),
    // never with anything else; T2 is what the next request uses.
    expect(fake.seen.map((x) => x.headers['authorization'])).not.toContain(`Bearer ${T1}`);
    expect(await client.send({ op: 'listChannels' })).toMatchObject({ kind: 'answer', status: 200 });
    expect(fake.seen.at(-1)?.headers['authorization']).toBe(`Bearer ${T2}`);
  });

  it('still signs out on a 401 for the credential in force', async () => {
    const { session, files, onDialog } = await saving('conch_something_else');
    onDialog(() => {
      session.rotate(T0, T1);
    });
    // T0 -> T1 once: the download's 401 is re-sent with T1, refused, and ends the sign-in.
    expect(await files.save(5)).toBe('unauthorized');
    expect(session.signedIn).toBe(false);
  });
});

describe('the superseded credentials of a session (issue #2321)', () => {
  it.each([
    ['a sign-out', (s: Session) => void s.forget()],
    ['a switch of account', (s: Session) => { s.adopt('conch_other'); }],
    ['a switch of server', (s: Session) => { s.setOrigin('http://127.0.0.1:1'); }],
  ])('forgets every replaced credential after %s', (_name, change) => {
    const session = new Session();
    session.setOrigin('http://127.0.0.1:2');
    session.adopt('t0');
    session.rotate('t0', 't1');
    const capture = session.capture();
    expect(session.superseded(capture, 't0')).toBe(true);
    change(session);
    session.adopt('t9');
    expect(session.superseded(session.capture(), 't0')).toBe(false);
  });

  it('keeps the eight most recent, so the ninth rotation evicts the oldest, whose 401 signs out', async () => {
    const fake = await serve((_r, res) => {
      sendJson(res, 401, { code: 'unauthorized', message: 'no' });
    });
    const { session, client } = stack();
    session.setOrigin(fake.origin);
    session.adopt('t0');
    for (let i = 0; i < 9; i++) expect(session.rotate(`t${String(i)}`, `t${String(i + 1)}`)).toBe(true);
    const capture = session.capture();
    expect(session.superseded(capture, 't0')).toBe(false);
    expect(session.superseded(capture, 't1')).toBe(true);
    expect(session.superseded(capture, 't9')).toBe(false);
    // A request that started with the evicted t0 is refused: it is not known.
    expect(await client.send({ op: 'listChannels', capture: { ...capture, token: 't0' } })).toEqual({ kind: 'unauthorized' });
    expect(session.signedIn).toBe(false);
  });

  it('answers stale after exactly two requests when the re-sent credential is itself replaced', async () => {
    let release: () => void = () => undefined;
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    const fake = await serve((r, res) => {
      if (r.headers['authorization'] === 'Bearer t1') void gate.then(() => { sendJson(res, 401, { code: 'unauthorized', message: 'no' }); });
      else sendJson(res, 401, { code: 'unauthorized', message: 'no' });
    });
    const { session, client } = stack();
    session.setOrigin(fake.origin);
    session.adopt('t0');
    const pending = client.send({ op: 'listChannels' });
    session.rotate('t0', 't1');
    await vi.waitFor(() => {
      expect(fake.seen).toHaveLength(2);
    });
    session.rotate('t1', 't2');
    release();
    expect(await pending).toEqual({ kind: 'none', reason: 'stale' });
    expect(fake.seen).toHaveLength(2);
    expect(session.signedIn).toBe(true);
  });
});
