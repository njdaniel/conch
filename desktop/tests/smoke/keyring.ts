// An isolated Secret Service for the smoke tests (issue #2077): a private
// session bus and a gnome-keyring of its own, in a throwaway directory, so the
// packaged app's safeStorage meets a real keyring without the developer's own.
//
// The bus has NO service directories, so nothing on it is ever started by
// activation: no portal, no keyring from the developer's data directory, no
// prompter. With `keyring: 'unlocked'` a gnome-keyring is started on it with a
// fresh login keyring (its data directory is the throwaway one) and unlocked
// with a fixed test password; with `keyring: 'none'` the bus has no Secret
// Service at all, which is what a desktop without a keyring looks like to
// Chromium. The test can lock and unlock its existing login collection on
// the same bus. Nothing outside the throwaway directories is read or written.
//
// On Windows there is nothing to isolate and nothing to start: protected
// storage is DPAPI, always there, and its key lies sealed in the app's own data
// directory. The bus is then an empty stand-in (issue #3784), and the tests
// that need a keyring to be missing or locked do not run.
//
// The bus socket lives in a short private directory under /tmp, because a
// Unix socket path is limited to 108 bytes and a test's tmpdir may be long.
import { execFile, spawn, spawnSync, type ChildProcess } from 'node:child_process';
import { chmodSync, existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';

import { windows } from './launch.ts';

export interface SecretBus {
  // The environment the app is launched with: the private bus, the throwaway
  // XDG directories and a desktop name Chromium maps to libsecret.
  readonly env: Readonly<Record<string, string>>;
  readonly lock: () => Promise<void>;
  readonly unlock: () => Promise<void>;
  readonly stop: () => Promise<void>;
}

const SERVICE = 'org.freedesktop.secrets';
const COLLECTION = '/org/freedesktop/secrets/collection/login';
const PASSPHRASE = 'conch-smoke-keyring';
const KEYRING_STARTUP_MS = 30_000;

function onPath(command: string): boolean {
  return spawnSync('sh', ['-c', `command -v ${command}`], { stdio: 'ignore' }).status === 0;
}

// Why an isolated Secret Service cannot be made here, or null when it can.
export function secretBusMissing(): string | null {
  if (windows) return null;
  const missing = ['dbus-daemon', 'gnome-keyring-daemon', 'busctl'].filter((c) => !onPath(c));
  return missing.length === 0 ? null : `an isolated Secret Service needs ${missing.join(', ')} on PATH`;
}

// Whether a saved credential is sealed with a key of the protected storage. On
// Linux Chromium marks the keyring's key (v11). Windows has one kind of key, so
// what can be said of the file is that no credential (conch_…) is readable in
// it.
export function sealed(bytes: Buffer): boolean {
  if (windows) return bytes.length > 0 && !bytes.includes('conch_');
  return bytes.subarray(0, 3).toString('latin1') === 'v11';
}

// A check returns null when ready, or the latest observation for the timeout.
// Readiness counts only if the check finishes before the monotonic deadline.
async function waitFor(check: (remaining: number) => string | null | Promise<string | null>, ms: number, what: string): Promise<void> {
  const deadline = performance.now() + ms;
  let pending = '';
  for (let remaining = ms; remaining > 0; remaining = deadline - performance.now()) {
    const result = await check(remaining);
    const timeLeft = deadline - performance.now();
    if (result !== null) pending = result;
    if (timeLeft <= 0) break;
    if (result === null) return;
    await delay(Math.min(100, timeLeft));
  }
  throw new Error(`${what} within ${String(ms)} ms\n${pending}`);
}

function watchDaemon(child: ChildProcess, name: string): () => string {
  let spawnError: Error | undefined;
  let stderr = '';
  child.on('error', (error) => { spawnError = error; });
  child.stderr?.setEncoding('utf8').on('data', (chunk: string) => {
    stderr = (stderr + chunk).slice(-2_000);
  });
  return () => {
    if (spawnError !== undefined) throw new Error(`could not run ${name}`, { cause: spawnError });
    const status = child.signalCode ?? child.exitCode;
    const output = stderr.trim() === '' ? '' : `\n${name} stderr:\n${stderr.trim()}`;
    if (status !== null) throw new Error(`${name} exited during startup (${String(status)})${output}`);
    return output;
  };
}

function stopChild(child: ChildProcess | null): Promise<void> {
  if (child?.pid === undefined || child.exitCode !== null || child.signalCode !== null) return Promise.resolve();
  return new Promise((resolve) => {
    const timer = setTimeout(() => child.kill('SIGKILL'), 3_000);
    child.once('exit', () => {
      clearTimeout(timer);
      resolve();
    });
    child.kill('SIGTERM');
  });
}

export async function startSecretBus(options: { readonly keyring: 'unlocked' | 'none' }): Promise<SecretBus> {
  if (windows) {
    const never = () => Promise.reject(new Error('Windows has no keyring to lock'));
    if (options.keyring === 'none') throw new Error('Windows always has its protected storage');
    return { env: {}, lock: never, unlock: never, stop: () => Promise.resolve() };
  }
  const home = mkdtempSync(join(tmpdir(), 'conch-desktop-keyring-'));
  const sock = mkdtempSync(join(existsSync('/tmp') ? '/tmp' : tmpdir(), 'cdk-'));
  chmodSync(sock, 0o700);
  const xdg = {
    XDG_DATA_HOME: join(home, 'data'),
    XDG_CONFIG_HOME: join(home, 'config'),
    XDG_CACHE_HOME: join(home, 'cache'),
  };
  for (const dir of Object.values(xdg)) mkdirSync(dir, { recursive: true, mode: 0o700 });
  const control = join(home, 'control');
  mkdirSync(control, { mode: 0o700 });
  const config = join(home, 'session.conf');
  writeFileSync(
    config,
    `<!DOCTYPE busconfig PUBLIC "-//freedesktop//DTD D-Bus Bus Configuration 1.0//EN" "http://www.freedesktop.org/standards/dbus/1.0/busconfig.dtd">
<busconfig>
  <type>session</type>
  <listen>unix:dir=${sock}</listen>
  <auth>EXTERNAL</auth>
  <policy context="default">
    <allow send_destination="*" eavesdrop="true"/>
    <allow eavesdrop="true"/>
    <allow own="*"/>
  </policy>
</busconfig>
`,
  );
  // The bus daemon gets only the throwaway directories, never the caller's
  // own, so that nothing it could start reads the developer's keyring.
  const base = { PATH: process.env['PATH'] ?? '/usr/bin:/bin', HOME: home, ...xdg };
  const bus = spawn('dbus-daemon', ['--config-file', config, '--nofork', '--print-address=1'], { env: base, stdio: ['ignore', 'pipe', 'pipe'] });
  const busStatus = watchDaemon(bus, 'dbus-daemon');
  let address = '';
  bus.stdout.on('data', (chunk: Buffer) => {
    address += chunk.toString('utf8');
  });
  let keyring: ChildProcess | null = null;
  const stop = async (): Promise<void> => {
    await stopChild(keyring);
    await stopChild(bus);
    rmSync(home, { recursive: true, force: true });
    rmSync(sock, { recursive: true, force: true });
  };
  try {
    await waitFor(() => {
      const output = busStatus();
      return address.includes('\n') ? null : `waiting for the private bus address${output}`;
    }, 10_000, 'the private bus did not start');
    const busAddress = address.trim();
    const env = { ...base, DBUS_SESSION_BUS_ADDRESS: busAddress };
    const startKeyring = async (locked: boolean): Promise<void> => {
      // --unlock reads the password on stdin. The daemon connects to D-Bus
      // and opens or creates the login keyring before serving the collection.
      // Service.Lock may leave the collection waiting on a prompt, which cannot
      // run on this bus. Start without --unlock to serve the collection locked.
      const args = ['--foreground', '--components=secrets', `--control-directory=${control}`];
      if (!locked) args.push('--unlock');
      keyring = spawn('gnome-keyring-daemon', args, { env, stdio: [locked ? 'ignore' : 'pipe', 'ignore', 'pipe'] });
      const keyringStatus = watchDaemon(keyring, 'gnome-keyring-daemon');
      let stdinError: Error | undefined;
      keyring.stdin?.on('error', (error) => { stdinError = error; });
      keyring.stdin?.end(PASSPHRASE);

      const expected = `b ${String(locked)}`;
      let lastProbeError = '';
      await waitFor(async (remaining) => {
        busStatus();
        keyringStatus();
        if (stdinError !== undefined) throw new Error('could not send the test keyring password', { cause: stdinError });
        // A D-Bus reply with the expected value proves the login collection is
        // usable. Bound each probe by the remaining startup budget and let the
        // event loop collect daemon diagnostics while waiting for the reply.
        const timeout = Math.min(3_000, Math.ceil(remaining));
        const result = await new Promise<string | null>((resolve) => {
          execFile('busctl', ['--user', 'get-property', SERVICE, COLLECTION, 'org.freedesktop.Secret.Collection', 'Locked'], {
            env, encoding: 'utf8', timeout, killSignal: 'SIGKILL',
          }, (error, stdout, stderr) => {
            if (error === null && stdout.trim() === expected) {
              resolve(null);
            } else if (error?.killed === true) {
              const previous = lastProbeError === '' ? '' : `\nprevious probe: ${lastProbeError}`;
              resolve(`busctl sent no reply within ${String(timeout)} ms${previous}`);
            } else {
              lastProbeError = error === null ? `Locked returned ${stdout.trim()}, expected ${expected}` : stderr.trim() || error.message.trim();
              resolve(lastProbeError);
            }
          });
        });
        // Either daemon may have exited while busctl was running. Recheck
        // before accepting the reply or passing the last probe to the timeout.
        busStatus();
        const output = keyringStatus();
        return result === null ? null : `last busctl probe: ${result}${output}`;
      }, KEYRING_STARTUP_MS, locked ? 'the test keyring did not lock' : 'the test keyring did not unlock');
    };
    if (options.keyring === 'unlocked') await startKeyring(false);

    // GNOME: a desktop name Chromium maps to its libsecret backend, as it does
    // COSMIC (measured with Electron 44 for #2077).
    return {
      env: { ...env, XDG_CURRENT_DESKTOP: 'GNOME' },
      lock: async () => {
        await stopChild(keyring);
        await startKeyring(true);
      },
      unlock: async () => {
        // --unlock applies at daemon startup. Reopen the existing collection
        // from the same data directory and serve it on the same private bus.
        await stopChild(keyring);
        await startKeyring(false);
      },
      stop,
    };
  } catch (err) {
    await stop();
    throw err;
  }
}
