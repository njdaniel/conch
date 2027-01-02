// A disposable conchd on loopback for the smoke tests (issue #942): built from
// this checkout, with a throwaway data directory, one operator, one channel and
// two members who have a password. Nothing outside the temporary directory is
// touched and nothing is shared with a real server. With web, it also serves
// the browser build in web/dist at /app/, for a browser user beside the app
// (issue #943); make web-build makes it.
import { execFileSync, spawn, type ChildProcess } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { existsSync, mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { createServer } from 'node:net';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { createInterface } from 'node:readline';
import { whoAmIResponseV1, type WhoAmIResponseV1 } from '../../../web/src/schema/principal.ts';
import { fromServer } from '../../../web/src/schema/validate.ts';

const repo = resolve(import.meta.dirname, '../../..');

export interface Member {
  readonly name: string;
  readonly password: string;
  readonly token: string;
}

export interface Disposable {
  readonly origin: string;
  readonly operatorToken: string;
  readonly member: Member;
  // A second member, another principal, for the browser beside the app.
  readonly other: Member;
  addMember(name: string, password: string): Promise<Member>;
  operatorSetupToken(): Promise<string>;
  api(token: string, method: string, path: string, body?: unknown): Promise<{ status: number; body: unknown }>;
  stop(): Promise<void>;
}

function freePort(): Promise<number> {
  return new Promise((resolvePort, reject) => {
    const probe = createServer();
    probe.on('error', reject);
    probe.listen(0, '127.0.0.1', () => {
      const address = probe.address();
      const port = typeof address === 'object' && address !== null ? address.port : 0;
      probe.close(() => {
        resolvePort(port);
      });
    });
  });
}

// The release the app's allowlist names first (desktop/build/compat.json): a
// disposable conchd stamped with it is one the packaged app supports, and the
// same binary stamped with any other version is one it does not (issue #946).
export function listedVersion(): string {
  const doc = JSON.parse(readFileSync(join(repo, 'desktop', 'build', 'compat.json'), 'utf8')) as { servers: string[] };
  const first = doc.servers[0];
  if (first === undefined) throw new Error('desktop/build/compat.json lists no server release');
  return first;
}

export const UNLISTED_VERSION = 'v9.9.9-unlisted';

export const WEB_DIST = join(repo, 'web', 'dist');

export async function startConchd(options: {
  readonly web?: boolean;
  readonly version?: string;
  readonly maxUploadBytes?: number;
  readonly totp?: boolean;
  // CONCHD_OPERATOR_TOTP for the disposable server (issue #3128): a spec that
  // depends on an operator's sign-in rules names them, so a change of the
  // server's default does not change what it tests.
  readonly operatorTotp?: 'required' | 'optional';
  // A self-hosted translation provider for the server (issue #2863).
  readonly translateUrl?: string;
  // Each line of the server's log, for a harness that keeps it with a failure.
  readonly log?: (line: string) => void;
  readonly livekit?: { readonly url: string; readonly apiUrl: string; readonly key: string; readonly secret: string };
} = {}): Promise<Disposable> {
  if (options.web === true && !existsSync(join(WEB_DIST, 'index.html'))) {
    throw new Error(`${WEB_DIST} has no browser build; run make web-build first`);
  }
  const dir = mkdtempSync(join(tmpdir(), 'conch-desktop-conchd-'));
  const binary = join(dir, process.platform === 'win32' ? 'conchd.exe' : 'conchd');
  execFileSync('go', ['build', '-ldflags', `-X main.version=${options.version ?? listedVersion()}`, '-o', binary, './cmd/conchd'], { cwd: repo, stdio: 'inherit' });
  const data = join(dir, 'data');
  // As in web/e2e/23-operator-auth.spec.ts, only the disposable server gets
  // a fresh base64-encoded 32-byte TOTP key.
  const env = {
    PATH: process.env['PATH'] ?? '',
    ...(options.totp === true ? { CONCHD_TOTP_KEY: randomBytes(32).toString('base64') } : {}),
    ...(options.operatorTotp === undefined ? {} : { CONCHD_OPERATOR_TOTP: options.operatorTotp }),
    ...(options.maxUploadBytes === undefined ? {} : { CONCHD_MAX_UPLOAD_BYTES: String(options.maxUploadBytes) }),
  };
  const boot = execFileSync(binary, ['bootstrap-operator', '--data', data, '--name', 'smoke-operator', '--server-name', 'smokehost'], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'], env });
  const operatorToken = boot.split('\n')[0]?.trim() ?? '';
  const port = await freePort();
  const origin = `http://127.0.0.1:${String(port)}`;
  const livekit = options.livekit;
  // Each disposable server names its rooms under a prefix of its own (issue
  // #3353). Every conchd sweeps its LiveKit each 30 s and deletes the rooms
  // under its prefix that its database does not know (issue #782): two
  // servers on one LiveKit with the default prefix end each other's calls,
  // mid-press. A room name is its prefix and exactly 26 base32 characters,
  // and a prefix ends in '-', so a server never matches a room under
  // another's prefix (store.IsVoiceRoomName).
  const roomPrefix = `e2e${randomBytes(4).toString('hex')}-`;
  const child: ChildProcess = spawn(binary, ['serve', '--data', data, '--listen', `127.0.0.1:${String(port)}`, '--auth', 'required', ...(options.web === true ? ['--web-dir', WEB_DIST] : ['--no-web']), '--test-relax-invite-limits', ...(options.translateUrl === undefined ? [] : ['--translate-url', options.translateUrl, '--translate-locality', 'self_hosted', '--translate-provider-retention', 'The test provider keeps nothing.']), ...(livekit === undefined ? [] : ['--livekit-url', livekit.url, '--livekit-api-url', livekit.apiUrl, '--livekit-room-prefix', roomPrefix])], {
    stdio: ['ignore', 'ignore', options.log === undefined ? 'ignore' : 'pipe'],
    env: { ...env, ...(livekit === undefined ? {} : { CONCHD_LIVEKIT_API_KEY: livekit.key, CONCHD_LIVEKIT_API_SECRET: livekit.secret }) },
  });

  const { log } = options;
  if (log !== undefined && child.stderr !== null) createInterface({ input: child.stderr }).on('line', log);

  const api: Disposable['api'] = async (token, method, path, body) => {
    const response = await fetch(`${origin}${path}`, {
      method,
      headers: { Authorization: `Bearer ${token}`, ...(body === undefined ? {} : { 'Content-Type': 'application/json' }) },
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
    });
    const text = await response.text();
    return { status: response.status, body: text === '' ? null : (JSON.parse(text) as unknown) };
  };

  const deadline = Date.now() + 30_000;
  for (;;) {
    try {
      if ((await fetch(`${origin}/healthz`)).ok) break;
    } catch {
      // Not listening yet.
    }
    if (Date.now() > deadline) throw new Error('the disposable conchd did not start');
    await new Promise((r) => setTimeout(r, 100));
  }

  const made = await api(operatorToken, 'POST', '/v0/channels', { name: 'general' });
  if (made.status >= 300) throw new Error(`could not make a channel: ${JSON.stringify(made.body)}`);
  const invite = await api(operatorToken, 'POST', '/v2/invites', { kind: 'member', landing_channels: ['general'], max_uses: 5 });
  const code = (invite.body as { code?: string }).code;
  if (invite.status >= 300 || code === undefined) throw new Error(`could not make an invite: ${JSON.stringify(invite.body)}`);
  const enrol = async (name: string, password: string): Promise<Member> => {
    const redeemed = await fetch(`${origin}/v2/invites/redeem`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ code, name, password }),
    });
    const joined = (await redeemed.json()) as { token?: string };
    if (!redeemed.ok || joined.token === undefined) throw new Error(`could not make a member: ${JSON.stringify(joined)}`);
    return { name, password, token: joined.token };
  };
  const member = await enrol('ada', 'smoke-password-canary-5521');
  const other = await enrol('grace', 'smoke-password-canary-7713');

  return {
    origin,
    operatorToken,
    member,
    other,
    addMember: enrol,
    operatorSetupToken: async () => {
      const who = await api(operatorToken, 'GET', '/v1/whoami');
      if (who.status !== 200 || fromServer(whoAmIResponseV1)(who.body).length > 0) throw new Error('could not identify the smoke operator');
      const { id } = who.body as WhoAmIResponseV1;
      const setupToken = execFileSync(binary, ['operator', 'setup', '--data', data, String(id)], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'], env }).trim();
      if (!setupToken.startsWith('conch_setup_')) throw new Error('conchd operator setup printed no setup token');
      return setupToken;
    },
    api,
    stop: async () => {
      child.kill('SIGTERM');
      await new Promise((r) => setTimeout(r, 300));
      child.kill('SIGKILL');
      rmSync(dir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 });
    },
  };
}
