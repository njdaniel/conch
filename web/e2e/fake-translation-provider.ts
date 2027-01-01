// A fake LibreTranslate provider in the test's own process (issue #2837,
// docs/design/chat-translation.md §8), for the browser specs and capture
// (translation-world.ts) and for the packaged desktop app's smoke test
// (desktop/tests/smoke/translation.spec.ts, issue #2863). It imports nothing
// of the browser suite: two copies of Playwright cannot load in one run.
//
// It speaks the API conchd's adapter reads (internal/server/translate/
// libretranslate.go): GET /languages, POST /detect and POST /translate, JSON
// bodies, an explicit source. It is deterministic, as the Go fake is
// (translatetest): a translation is "[target] text", every placeholder kept.
// Switches: detection per text, latency, 500s, and dropped connections.
import { createServer, type IncomingMessage, type Server as HttpServer, type ServerResponse } from 'node:http';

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
