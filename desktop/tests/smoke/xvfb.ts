// A virtual X server of the test's own, with real key presses (#3661). A key
// sent over DevTools goes straight to the page, but Escape in full screen is
// the browser process's, so it has to come from the window system. The server
// is new and private: a key pressed here never reaches the display of whoever
// runs the suite. Needs Xvfb, as the CI job has it.
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { createConnection } from 'node:net';
import type { Readable } from 'node:stream';

// The X keycodes of the evdev keymap Xvfb starts with.
const KEYCODES = { Escape: 9 } as const;
const PRESS = 2;
const RELEASE = 3;

// The one place the tests press keys at, here or on Windows (windows-keys.ts).
export interface VirtualDisplay {
  // What the app is started with to open its window here and nowhere else.
  readonly env: Readonly<Record<string, string>>;
  readonly args: readonly string[];
  // pid is the app the key is for. This server has no other window to press it
  // at, and does not look.
  readonly press: (key: keyof typeof KEYCODES, pid: number | undefined) => Promise<void>;
  readonly stop: () => Promise<void>;
}

// request is one X11 request: its header, with the length in 4-byte units.
function request(opcode: number, data: number, body: Buffer): Buffer {
  const header = Buffer.from([opcode, data, 0, 0]);
  header.writeUInt16LE(1 + body.length / 4, 2);
  return Buffer.concat([header, body]);
}

// fakeKey presses and releases one key through the XTEST extension.
async function fakeKey(display: string, keycode: number): Promise<void> {
  const socket = createConnection(`/tmp/.X11-unix/X${display}`);
  try {
    await once(socket, 'connect');
    const read = async (length: number): Promise<Buffer> => {
      for (;;) {
        const chunk = socket.read(length) as Buffer | null;
        if (chunk !== null) return chunk;
        await once(socket, 'readable', { signal: AbortSignal.timeout(5_000) });
      }
    };
    // Little-endian, protocol 11.0, no authorisation: the server is ours.
    socket.write(Buffer.from([0x6c, 0, 11, 0, 0, 0, 0, 0, 0, 0, 0, 0]));
    const setup = await read(8);
    if (setup[0] !== 1) throw new Error('the X server refused the connection');
    await read(setup.readUInt16LE(6) * 4);
    const name = Buffer.from('XTEST\0\0\0');
    socket.write(request(98, 0, Buffer.concat([Buffer.from([5, 0, 0, 0]), name])));
    const extension = await read(32);
    if (extension[8] !== 1) throw new Error('the X server has no XTEST');
    for (const type of [PRESS, RELEASE]) {
      const body = Buffer.alloc(32);
      body[0] = type;
      body[1] = keycode;
      socket.write(request(extension[9] ?? 0, 2, body));
    }
    // GetInputFocus has a reply, so the server has taken the keys by then.
    socket.write(request(43, 0, Buffer.alloc(0)));
    // An event (the first key of a server comes with a MappingNotify) may be
    // ahead of it.
    let reply = await read(32);
    while ((reply[0] ?? 0) > 1) reply = await read(32);
    if (reply[0] !== 1) throw new Error(`the X server answered with error ${String(reply[1])}`);
  } finally {
    socket.destroy();
  }
}

export async function virtualDisplay(): Promise<VirtualDisplay> {
  const server = spawn('Xvfb', ['-displayfd', '3', '-screen', '0', '1280x1024x24', '-nolisten', 'tcp'], { stdio: ['ignore', 'ignore', 'ignore', 'pipe'] });
  const exited = once(server, 'exit');
  const [line] = await Promise.race([
    once(server.stdio[3] as Readable, 'data', { signal: AbortSignal.timeout(20_000) }) as Promise<[Buffer]>,
    exited.then(() => { throw new Error('Xvfb did not start'); }),
  ]);
  const display = line.toString().trim();
  return {
    // Not a Wayland session, whatever the caller's is.
    env: { DISPLAY: `:${display}`, WAYLAND_DISPLAY: '', XDG_SESSION_TYPE: 'x11', XAUTHORITY: '' },
    args: ['--ozone-platform=x11'],
    press: (key) => fakeKey(display, KEYCODES[key]),
    stop: async () => {
      server.kill();
      await exited;
    },
  };
}
