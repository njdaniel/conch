// A sign-in or a password change whose whoami check is cut short by the end
// of the window's identity (issue #2736): a profile switch aborts the window's
// requests and forgets the credential (Activation.endRequests), so nothing
// holds the credential the sign-in or the change was given. It is revoked at the server, once, and a
// credential the session still holds is never revoked. The real Session,
// Client and Service against a fake conchd.
import type { ServerResponse } from 'node:http';

import { afterEach, describe, expect, it } from 'vitest';

import { credential, principal, sendJson, stack, startHttp, who, type Fake } from './support.ts';

const DROPPED = 'conch_dropped_token_2736';
const OVERTAKER = 'conch_overtaker_token_2736';
const ROTATED = 'conch_rotated_token_2736';

const servers: Fake[] = [];
afterEach(async () => {
  await Promise.all(servers.splice(0).map((s) => s.close()));
});

// A conchd whose login gives DROPPED for "ada" and OVERTAKER for "bob", and
// whose password change gives ROTATED. Its whoami for DROPPED or ROTATED is
// never answered (the test ends the identity while it waits); whoami for
// OVERTAKER answers at once.
async function ready() {
  let arrived: () => void = () => undefined;
  const whoamiArrived = new Promise<void>((resolve) => {
    arrived = resolve;
  });
  const held: ServerResponse[] = [];
  const fake = await startHttp((request, res) => {
    const bearer = request.headers['authorization'];
    switch (`${request.method} ${request.url}`) {
      case 'POST /v1/login': {
        const body = JSON.parse(request.body) as { name: string };
        sendJson(res, 200, { next: 'signed_in', principal, credential, token: body.name === 'bob' ? OVERTAKER : DROPPED });
        return;
      }
      case 'PUT /v1/password/mine':
        sendJson(res, 200, { credential, token: ROTATED, revoked: 0 });
        return;
      case 'GET /v1/whoami':
        if (bearer === `Bearer ${DROPPED}` || bearer === `Bearer ${ROTATED}`) {
          held.push(res);
          arrived();
          return;
        }
        sendJson(res, 200, who);
        return;
      case 'DELETE /v1/credentials/current':
        res.writeHead(204);
        res.end();
        return;
      default:
        sendJson(res, 404, { code: 'not_found', message: 'no such route' });
    }
  });
  servers.push(fake);
  const logs: string[] = [];
  const s = stack((line) => logs.push(line));
  s.session.setOrigin(fake.origin);
  const revocations = (token: string): number =>
    fake.seen.filter((r) => r.method === 'DELETE' && r.url === '/v1/credentials/current' && r.headers['authorization'] === `Bearer ${token}`).length;
  // The detached revocation is awaited by signIn, but the #adopt one is not.
  const settled = async (): Promise<void> => {
    await new Promise((resolve) => setTimeout(resolve, 50));
  };
  return { fake, logs, whoamiArrived, revocations, settled, ...s };
}

describe('a sign-in whose whoami is cut short', () => {
  it('revokes, exactly once, the credential a switch dropped during whoami', async () => {
    const { service, session, logs, whoamiArrived, revocations, settled } = await ready();
    const signingIn = service.signIn('login', { name: 'ada', password: 'pw' });
    await whoamiArrived;
    // What a profile switch does to the old window: Activation.endRequests.
    session.forget();
    const outcome = await signingIn;
    await settled();
    expect(outcome).toEqual({ ok: false, kind: 'network', reason: 'stale' });
    expect(session.signedIn).toBe(false);
    expect(revocations(DROPPED)).toBe(1);
    expect(logs.join('\n')).not.toContain(DROPPED);
  });

  it('revokes it once when a sign-out (a window-only operator ended by a switch) dropped it', async () => {
    const { service, session, whoamiArrived, revocations, settled } = await ready();
    const signingIn = service.signIn('login', { name: 'ada', password: 'pw' });
    await whoamiArrived;
    // The switch's afterSockets signs the window-only operator out, then the
    // window's requests end.
    expect(await service.signOut()).toBe('ended');
    session.forget();
    expect(await signingIn).toEqual({ ok: false, kind: 'network', reason: 'stale' });
    await settled();
    expect(revocations(DROPPED)).toBe(1);
  });

  it('never revokes a sign-in that overtook it, and revokes the dropped one once', async () => {
    const { service, session, whoamiArrived, revocations, settled } = await ready();
    const first = service.signIn('login', { name: 'ada', password: 'pw' });
    await whoamiArrived;
    const second = await service.signIn('login', { name: 'bob', password: 'pw' });
    expect(second).toMatchObject({ ok: true, who });
    expect(await first).toEqual({ ok: false, kind: 'network', reason: 'stale' });
    await settled();
    // The overtaking sign-in is kept and live; the dropped one was revoked
    // when it was replaced, and not a second time.
    expect(session.signedIn).toBe(true);
    expect(session.capture().token).toBe(OVERTAKER);
    expect(revocations(OVERTAKER)).toBe(0);
    expect(revocations(DROPPED)).toBe(1);
  });

  it('revokes, exactly once, the credential a password change was given when a switch cut its whoami short', async () => {
    const { service, session, logs, whoamiArrived, revocations, settled } = await ready();
    session.adopt(OVERTAKER);
    const changing = service.replaceCredential('changePassword', { current: 'old-password', password: 'new-password-2736' });
    await whoamiArrived;
    expect(session.capture().token).toBe(ROTATED);
    // The switch: Activation.endRequests.
    session.forget();
    expect(await changing).toEqual({ ok: false, kind: 'network', reason: 'stale' });
    await settled();
    expect(session.signedIn).toBe(false);
    expect(revocations(ROTATED)).toBe(1);
    // The credential the change replaced is the server's to end, not sent again.
    expect(revocations(OVERTAKER)).toBe(0);
    expect(logs.join('\n')).not.toContain(ROTATED);
  });

  it('revokes the rotated credential once when a sign-out ended it during the change\'s whoami', async () => {
    const { service, session, whoamiArrived, revocations, settled } = await ready();
    session.adopt(OVERTAKER);
    const changing = service.replaceCredential('changePassword', { current: 'old-password', password: 'new-password-2736' });
    await whoamiArrived;
    expect(await service.signOut()).toBe('ended');
    session.forget();
    expect(await changing).toEqual({ ok: false, kind: 'network', reason: 'stale' });
    await settled();
    expect(revocations(ROTATED)).toBe(1);
  });
});

// Issue #3109: whoami has already answered when the identity ends (the
// switch's teardown runs between that answer and the rest of the step). The
// account is no window's now: nothing is returned for bound() to bind to
// whichever window is in force, and the credential nobody holds is revoked
// once.
describe('a sign-in whose identity ends after its whoami answered (issue #3109)', () => {
  const ANSWERED = 'conch_answered_token_3109';
  const ROTATED_LATE = 'conch_rotated_late_token_3109';
  const OLD = 'conch_old_token_3109';

  async function answering() {
    const fake = await startHttp((request, res) => {
      switch (`${request.method} ${request.url}`) {
        case 'POST /v1/login':
          sendJson(res, 200, { next: 'signed_in', principal, credential, token: ANSWERED });
          return;
        case 'PUT /v1/password/mine':
          sendJson(res, 200, { credential, token: ROTATED_LATE, revoked: 0 });
          return;
        case 'GET /v1/whoami':
          sendJson(res, 200, who);
          return;
        case 'DELETE /v1/credentials/current':
          res.writeHead(204);
          res.end();
          return;
        default:
          sendJson(res, 404, { code: 'not_found', message: 'no such route' });
      }
    });
    servers.push(fake);
    const logs: string[] = [];
    const s = stack((line) => logs.push(line));
    s.session.setOrigin(fake.origin);
    // The switch: once whoami has answered, and before the step goes on,
    // Activation.endRequests forgets the credential.
    const send = s.client.send.bind(s.client);
    s.client.send = async (request) => {
      const exchange = await send(request);
      if (request.op === 'whoami') s.session.forget();
      return exchange;
    };
    const revocations = (token: string): number =>
      fake.seen.filter((r) => r.method === 'DELETE' && r.url === '/v1/credentials/current' && r.headers['authorization'] === `Bearer ${token}`).length;
    return { logs, revocations, ...s };
  }

  it.each<[string, string, (s: Awaited<ReturnType<typeof answering>>) => Promise<unknown>]>([
    ['a sign-in', ANSWERED, (s) => s.service.signIn('login', { name: 'ada', password: 'pw' })],
    ['a password change', ROTATED_LATE, (s) => {
      s.session.adopt(OLD);
      return s.service.replaceCredential('changePassword', { current: 'old-password', password: 'new-password-3109' });
    }],
  ])('%s is answered stale, and its credential revoked once', async (_name, token, step) => {
    const s = await answering();
    expect(await step(s)).toEqual({ ok: false, kind: 'network', reason: 'stale' });
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(s.session.signedIn).toBe(false);
    expect(s.revocations(token)).toBe(1);
    expect(s.revocations(OLD)).toBe(0);
    expect(s.logs.join('\n')).not.toContain(token);
  });
});
