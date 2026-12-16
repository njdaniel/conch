// The world the chat translation spec and capture run in (issue #2837,
// docs/design/chat-translation.md §8): a fake LibreTranslate provider in this
// process, and a conchd of the spec's own pointed at it. The suite's shared
// conchd has no provider, and must keep none (ADR-002: nothing changes
// without one), so translation is tried on a second server, as the operator
// spec (23-operator-auth.spec.ts) does for TOTP.
//
// The fake speaks the API conchd's adapter reads (internal/server/translate/
// libretranslate.go): GET /languages, POST /detect and POST /translate, JSON
// bodies, an explicit source. It is deterministic, as the Go fake is
// (translatetest): a translation is "[target] text", every placeholder kept.
// Switches: detection per text, latency, 500s, and dropped connections.
import { spawn, spawnSync, type ChildProcess } from 'node:child_process';
import { closeSync, mkdirSync, openSync, readFileSync } from 'node:fs';
import { createServer, type IncomingMessage, type Server as HttpServer, type ServerResponse } from 'node:http';
import { join } from 'node:path';
import { createInviteResponseV2, redeemInviteResponseV1 } from '../src/schema/generated';
import { postMessageResponseV2, type MessageV2 } from '../src/schema/message';
import { fromServer, type Validator } from '../src/schema/validate';
import { accountPassword } from './fixtures';
import { repoRoot, safePath, type World } from './world';

export interface ProviderCall {
  readonly path: string;
  readonly q: readonly string[];
  readonly source?: string;
  readonly target?: string;
}

// A detection rule: text containing match detects as lang at confidence.
export interface DetectRule {
  readonly match: string;
  readonly lang: string;
  readonly confidence: number;
}

const languages: Record<string, readonly string[]> = {
  en: ['es', 'de', 'fr'],
  es: ['en', 'de', 'fr'],
  de: ['en', 'es'],
  fr: ['en', 'es'],
};

export class FakeProvider {
  // The default detection, for text no rule matches.
  lang = 'es';
  confidence = 95;
  rules: DetectRule[] = [];
  // Each detect and translate answer waits this long.
  delayMs = 0;
  // A status other than 0 answers every detect and translate with it.
  status = 0;
  // Every connection is dropped without an answer: a provider that is down.
  down = false;
  readonly calls: ProviderCall[] = [];
  private server: HttpServer | null = null;
  private port = 0;

  static async start(): Promise<FakeProvider> {
    const fake = new FakeProvider();
    await fake.listen();
    return fake;
  }

  private listen(): Promise<void> {
    return new Promise((resolve) => {
      const server = createServer((request, response) => { this.serve(request, response); });
      server.listen(0, '127.0.0.1', () => {
        const address = server.address();
        this.port = typeof address === 'object' && address !== null ? address.port : 0;
        resolve();
      });
      this.server = server;
    });
  }

  // The address conchd is given; the path is part of the provider's identity.
  get url(): string {
    return `http://127.0.0.1:${String(this.port)}/`;
  }

  count(path: string): number {
    return this.calls.filter((c) => c.path === path).length;
  }

  stop(): Promise<void> {
    return new Promise((resolve) => {
      const server = this.server;
      if (server === null) {
        resolve();
        return;
      }
      server.closeAllConnections();
      server.close(() => { resolve(); });
    });
  }

  private serve(request: IncomingMessage, response: ServerResponse): void {
    const chunks: Uint8Array[] = [];
    request.on('data', (chunk) => { chunks.push(chunk); });
    request.on('end', () => {
      const path = (request.url ?? '/').split('?')[0]?.split('/').filter((p) => p !== '').at(-1) ?? '';
      let body: { q?: unknown; source?: unknown; target?: unknown } = {};
      if (request.method === 'POST') {
        try {
          const text = new TextDecoder().decode(concat(chunks));
          body = JSON.parse(text) as typeof body;
        } catch {
          body = {};
        }
      }
      const q = Array.isArray(body.q) ? body.q.map(String) : typeof body.q === 'string' ? [body.q] : [];
      this.calls.push({
        path,
        q,
        ...(typeof body.source === 'string' ? { source: body.source } : {}),
        ...(typeof body.target === 'string' ? { target: body.target } : {}),
      });
      if (this.down) {
        request.socket.destroy();
        return;
      }
      const answer = () => { this.answer(path, q, typeof body.target === 'string' ? body.target : '', response); };
      if (path !== 'languages' && this.delayMs > 0) setTimeout(answer, this.delayMs);
      else answer();
    });
  }

  private answer(path: string, q: readonly string[], target: string, response: ServerResponse): void {
    const json = (status: number, value: unknown) => {
      response.writeHead(status, { 'Content-Type': 'application/json' });
      response.end(JSON.stringify(value));
    };
    if (path !== 'languages' && this.status !== 0) {
      json(this.status, { error: 'fake failure' });
      return;
    }
    switch (path) {
      case 'languages':
        json(200, Object.entries(languages).map(([code, targets]) => ({ code, name: code, targets })));
        return;
      case 'detect': {
        const text = q.join(' ');
        const rule = this.rules.find((r) => text.includes(r.match));
        json(200, [{ language: rule?.lang ?? this.lang, confidence: rule?.confidence ?? this.confidence }]);
        return;
      }
      case 'translate':
        json(200, { translatedText: q.map((segment) => `[${target}] ${segment}`) });
        return;
      default:
        json(404, { error: 'not found' });
    }
  }
}

function concat(chunks: readonly Uint8Array[]): Uint8Array {
  const out = new Uint8Array(chunks.reduce((n, c) => n + c.length, 0));
  let at = 0;
  for (const c of chunks) {
    out.set(c, at);
    at += c.length;
  }
  return out;
}

function serverEnv(world: World): Record<string, string | undefined> {
  const home = join(world.root, 'home');
  return {
    PATH: safePath(),
    HOME: home,
    TMPDIR: join(world.root, 'tmp'),
    XDG_CONFIG_HOME: join(home, 'config'),
    XDG_DATA_HOME: join(home, 'data'),
    XDG_STATE_HOME: join(home, 'state'),
    XDG_CACHE_HOME: join(home, 'cache'),
  };
}

async function healthy(origin: string): Promise<boolean> {
  try {
    return (await fetch(`${origin}/healthz`, { signal: AbortSignal.timeout(2_000) })).ok;
  } catch {
    return false;
  }
}

// TranslationServer is a conchd of the spec's own, with a translation
// provider, its operator's credential and what it was started with.
export class TranslationServer {
  origin = '';
  private child: ChildProcess | null = null;
  private constructor(
    private readonly world: World,
    readonly dir: string,
    readonly operator: string,
    private providerUrl: string,
  ) {}

  get appUrl(): string {
    return `${this.origin}/app/`;
  }

  // start makes the data directory and its operator, then serves.
  static async start(world: World, label: string, providerUrl: string): Promise<TranslationServer> {
    const dir = join(world.root, `${label}-${String(Date.now())}`);
    mkdirSync(dir, { recursive: true });
    const conchd = join(world.root, 'bin', 'conchd');
    const made = spawnSync(conchd, ['bootstrap-operator', '--data', join(dir, 'data'), '--name', `${label}-operator`], { cwd: dir, env: serverEnv(world), encoding: 'utf8', timeout: 30_000 });
    if (made.status !== 0) throw new Error(`conchd bootstrap-operator failed: ${made.stderr}`);
    const server = new TranslationServer(world, dir, made.stdout.trim(), providerUrl);
    await server.serve('127.0.0.1:0');
    return server;
  }

  private async serve(listen: string): Promise<void> {
    const logPath = join(this.dir, 'conchd.log');
    const log = openSync(logPath, 'a');
    const before = readFileSync(logPath, 'utf8').length;
    const conchd = join(this.world.root, 'bin', 'conchd');
    const args = ['serve', '--listen', listen, '--web-dir', join(repoRoot, 'web', 'dist'), '--data', join(this.dir, 'data'),
      '--translate-url', this.providerUrl, '--translate-locality', 'self_hosted', '--translate-provider-retention', 'The test provider keeps nothing.'];
    const child = spawn(conchd, args, { cwd: this.dir, env: serverEnv(this.world), stdio: ['ignore', log, log] });
    closeSync(log);
    this.child = child;
    const deadline = Date.now() + 20_000;
    while (Date.now() < deadline) {
      const address = /conchd \S+ listening on (\S+:\d+) /.exec(readFileSync(logPath, 'utf8').slice(before))?.[1];
      if (address !== undefined && (await healthy(`http://${address}`))) {
        this.origin = `http://${address}`;
        return;
      }
      if (child.exitCode !== null) break;
      await new Promise((resolve) => setTimeout(resolve, 100));
    }
    child.kill('SIGTERM');
    throw new Error(`the translation spec's conchd did not become healthy:\n${readFileSync(logPath, 'utf8').slice(before)}`);
  }

  async stop(): Promise<void> {
    const child = this.child;
    this.child = null;
    if (child === null || child.exitCode !== null || child.signalCode !== null) return;
    await new Promise<void>((resolve) => {
      child.once('exit', () => { resolve(); });
      child.kill('SIGTERM');
    });
  }

  // restart serves the same data on the same address, with providerUrl as
  // its provider: a provider change while the page is away from it.
  async restart(providerUrl: string): Promise<void> {
    const listen = new URL(this.origin).host;
    await this.stop();
    this.providerUrl = providerUrl;
    await this.serve(listen);
  }

  async call(token: string, method: 'GET' | 'POST' | 'PUT' | 'DELETE', path: string, body?: unknown): Promise<{ readonly status: number; readonly body: unknown }> {
    const res = await fetch(`${this.origin}${path}`, {
      method,
      headers: { ...(token === '' ? {} : { Authorization: `Bearer ${token}` }), ...(body === undefined ? {} : { 'Content-Type': 'application/json' }) },
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
      signal: AbortSignal.timeout(10_000),
    });
    const text = await res.text();
    let parsed: unknown = null;
    try {
      parsed = text === '' ? null : JSON.parse(text);
    } catch {
      parsed = text;
    }
    return { status: res.status, body: parsed };
  }

  async ok<T>(token: string, method: 'GET' | 'POST' | 'PUT' | 'DELETE', path: string, check: Validator<T> | null, body?: unknown): Promise<T> {
    const reply = await this.call(token, method, path, body);
    if (reply.status < 200 || reply.status > 299) throw new Error(`${method} ${path}: status ${String(reply.status)} ${JSON.stringify(reply.body)}`);
    if (check !== null && fromServer(check)(reply.body).length > 0) throw new Error(`${method} ${path}: not the expected shape`);
    return reply.body as T;
  }

  // member makes a person who joined by a member link, so that their
  // credential is their own sign-in: the person socket and the translation
  // consent refuse one an operator made for them (provenance.go).
  async member(name: string): Promise<{ readonly id: number; readonly token: string }> {
    const { code } = await this.ok(this.operator, 'POST', '/v2/invites', createInviteResponseV2, { kind: 'member', max_uses: 1 });
    const joined = await this.ok('', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name, password: accountPassword });
    return { id: joined.principal.id, token: joined.token };
  }

  async channel(name: string, members: readonly number[]): Promise<void> {
    await this.ok(this.operator, 'POST', '/v0/channels', null, { name });
    for (const id of members) await this.ok(this.operator, 'PUT', `/v1/channels/${encodeURIComponent(name)}/members/${String(id)}`, null);
  }

  async post(token: string, channel: string, body: string): Promise<MessageV2> {
    const posted = await this.ok(token, 'POST', `/v2/channels/${encodeURIComponent(channel)}/messages`, postMessageResponseV2, { body });
    return posted.message;
  }

  // switch sets the server's translation switch, as an operator.
  async switch(enabled: boolean): Promise<void> {
    await this.ok(this.operator, 'PUT', '/v1/translation/settings', null, { enabled, hosted_private: false });
  }
}
