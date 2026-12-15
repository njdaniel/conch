// The little of Node that the browser suite uses. @types/node is not a
// dependency of web/ (a new one needs Nick's sign-off, scripts/web-depgate.sh),
// so the few functions the setup and teardown call are declared here, and no
// more. If @types/node ever arrives, delete this file.

declare module 'node:fs' {
  export function existsSync(path: string): boolean;
  export function mkdtempSync(prefix: string): string;
  export function readFileSync(path: string, encoding: 'utf8'): string;
  export function readFileSync(path: string): Uint8Array<ArrayBuffer>;
  export function rmSync(path: string, options: { recursive: boolean; force: boolean }): void;
  export function openSync(path: string, flags: 'a'): number;
  export function closeSync(fd: number): void;
  export function mkdirSync(path: string, options: { recursive: boolean }): void;
  export function writeFileSync(path: string, data: Uint8Array | string): void;
}

declare module 'node:crypto' {
  // HMAC-SHA256 over a string, for the LiveKit admin token (livekit-admin.ts).
  export function createHmac(algorithm: 'sha256', key: string): { update(data: string): { digest(): Uint8Array } };
}

declare module 'node:url' {
  export function fileURLToPath(url: URL | string): string;
}

declare module 'node:os' {
  export function tmpdir(): string;
}

declare module 'node:path' {
  export function join(...parts: string[]): string;
  export function resolve(...parts: string[]): string;
}

declare module 'node:child_process' {
  export interface ChildProcess {
    readonly pid?: number;
    readonly exitCode: number | null;
    readonly signalCode: string | null;
    kill(signal?: 'SIGTERM' | 'SIGKILL'): boolean;
    unref(): void;
    once(event: 'exit', listener: () => void): ChildProcess;
  }
  export interface SpawnOptions {
    cwd?: string;
    env?: Record<string, string | undefined>;
    stdio?: 'ignore' | ('ignore' | number)[];
    timeout?: number;
    detached?: boolean;
  }
  export interface SpawnSyncResult {
    readonly status: number | null;
    readonly stdout: string;
    readonly stderr: string;
    readonly error?: Error;
  }
  export function spawn(command: string, args: string[], options?: SpawnOptions): ChildProcess;
  export function spawnSync(
    command: string,
    args: string[],
    options: { cwd?: string; env?: Record<string, string | undefined>; encoding: 'utf8'; timeout?: number },
  ): SpawnSyncResult;
}

declare module 'node:http' {
  // The fake translation provider of translation-world.ts (issue #2837): a
  // loopback HTTP server speaking the LibreTranslate API.
  export interface IncomingMessage {
    readonly method?: string;
    readonly url?: string;
    readonly socket: { destroy(): void };
    on(event: 'data', listener: (chunk: Uint8Array) => void): IncomingMessage;
    on(event: 'end', listener: () => void): IncomingMessage;
  }
  export interface ServerResponse {
    writeHead(status: number, headers?: Record<string, string>): ServerResponse;
    end(body?: string): void;
  }
  export interface Server {
    listen(port: number, host: string, listener: () => void): Server;
    address(): { readonly port: number } | string | null;
    close(listener?: () => void): Server;
    closeAllConnections(): void;
  }
  export function createServer(handler: (request: IncomingMessage, response: ServerResponse) => void): Server;
}

declare const process: {
  readonly env: Record<string, string | undefined>;
  kill(pid: number, signal: 'SIGTERM' | 'SIGKILL' | 0): true;
};

interface ImportMeta {
  readonly dirname: string;
}

declare module 'node:sqlite' {
  // 96-setup-choice.spec.ts writes the row the B1 freeze migration writes
  // into a stopped server's database (issue #2676).
  export class DatabaseSync {
    constructor(path: string);
    prepare(sql: string): { run(...params: (string | number | null)[]): unknown };
    close(): void;
  }
}
