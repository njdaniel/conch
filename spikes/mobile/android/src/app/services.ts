// The app's singletons, built once: the diagnostics, the API client (which
// holds the bearer in memory), the voice controller, and the wiring of the
// lifecycle bridge to the OS. Nothing here persists but a kept operator
// sign-in, which the native module seals (kept, #2857).
import { AppState } from 'react-native';
import { Diagnostics } from '../logic/diagnostics';
import { ApiClient } from './client';
import { appStateOf, deliver } from './bridge';
import { VoiceController } from './controller';
import { LiveKitRoom } from './livekit';
import { quietSdk } from './logging';
import { PeopleSession } from './peopleSession';
import { isLocked, nativePort, onNativeEvent, routes } from './native';
import type { LocalAudioTrack } from 'livekit-client';
import { cameraStore } from './camera/store';
import type { AuthSignal, AuthStep } from '../logic/auth';
import { KeptGate } from '../logic/kept';
import { keptPort } from './kept';
import { KeptSignIn } from './keptSignIn';

export const diagnostics = new Diagnostics(200);
quietSdk(diagnostics);

// The signed-in principal, read by the presence check. In memory only.
const who = { id: -1, name: '' };

// The microphone track, for the open-microphone level probe.
let mic: LocalAudioTrack | null = null;
const micListeners = new Set<() => void>();
export const micStore = {
  get: (): LocalAudioTrack | null => mic,
  subscribe: (listener: () => void): (() => void) => {
    micListeners.add(listener);
    return () => {
      micListeners.delete(listener);
    };
  },
};

// What the app does when the credential is refused (logic/auth.ts): media is
// torn down, then signed out is shown. A 1008 revalidates instead.
let onSignedOut: () => void = () => undefined;
export function whenSignedOut(listener: () => void): void {
  onSignedOut = listener;
}

async function onSignal(signal: AuthSignal, steps: readonly AuthStep[]): Promise<void> {
  diagnostics.add('info', `auth signal ${signal}`);
  for (const step of steps) {
    if (step === 'tear_down_media') await controller.tearDown();
    else if (step === 'show_signed_out') {
      peopleSession.stop();
      who.id = -1;
      // A refused kept sign-in is dead on the server: delete it here too.
      await kept.refused();
      keptGate.reset();
      setLocked(false);
      onSignedOut();
    } else {
      const again = await client.whoami();
      if (!again.ok && again.failure === 'unauthorized') return;
    }
  }
}

export const client = new ApiClient({
  fetch: (url, init) => fetch(url, init),
  onSignal: (signal, steps) => {
    void onSignal(signal, steps);
  },
  note: (message) => {
    diagnostics.add('http', message);
  },
});

// The kept operator sign-in (keptSignIn.ts) and its gate on a return to the
// app (logic/kept.ts KeptGate).
export const kept = new KeptSignIn({
  port: keptPort,
  client,
  note: (message) => {
    diagnostics.add('kept', message);
  },
  hold: (...secrets) => {
    diagnostics.hold(...secrets);
  },
});
const keptGate = new KeptGate();

// Whether the app's screens are hidden behind the gate's prompt, and who is
// told when that changes (App.tsx).
let locked = false;
let onLock: (locked: boolean) => void = () => undefined;
export function whenLocked(listener: (locked: boolean) => void): void {
  onLock = listener;
}
function setLocked(next: boolean): void {
  if (locked === next) return;
  locked = next;
  onLock(next);
}
export function isGated(): boolean {
  return locked;
}

// unlockKept runs the gate's prompt. Ended (the screen lock removed, the key
// invalidated) revokes best-effort and deletes the record (keptSignIn.ts), and
// then signs out here: media first, as signOut. Answers the line to show, or
// null when unlocked. After an ended answer the screens stay hidden until the
// app has moved to sign-in and calls clearGate.
export async function unlockKept(): Promise<{ readonly ended: boolean; readonly line: string } | null> {
  const outcome = await kept.unlock();
  if (outcome.kind === 'ok') {
    keptGate.reset();
    setLocked(false);
    return null;
  }
  if (outcome.kind === 'retry') return { ended: false, line: outcome.line };
  await controller.tearDown();
  peopleSession.stop();
  client.signOut();
  who.id = -1;
  keptGate.reset();
  return { ended: true, line: outcome.line };
}

export function clearGate(): void {
  setLocked(false);
}

export const clock = {
  setTimeout: (run: () => void, ms: number): unknown => setTimeout(run, ms),
  clearTimeout: (handle: unknown): void => {
    clearTimeout(handle as ReturnType<typeof setTimeout>);
  },
};

const peopleSession = new PeopleSession(client, clock);

export const controller = new VoiceController({
  api: client,
  native: nativePort,
  newRoom: () =>
    new LiveKitRoom({
      onMicrophone: (track) => {
        mic = track;
        for (const l of [...micListeners]) l();
      },
      onCameras: (tracks) => {
        cameraStore.set(tracks);
      },
    }),
  clock,
  random: Math.random,
  me: () => who.id,
  log: (message) => {
    diagnostics.add('voice', message);
  },
  hold: (...secrets) => {
    diagnostics.hold(...secrets);
  },
});

// signedIn records the principal, registers sign-in secrets with diagnostics,
// and starts the signed-in client session for People.
export function signedIn(id: number, name: string): void {
  who.id = id;
  who.name = name;
  const bearer = client.secret;
  if (bearer !== null) diagnostics.hold(bearer);
  if (client.server !== '') diagnostics.hold(client.server, client.server.replace(/^https?:\/\//, ''));
  peopleSession.start();
}

export function principal(): { id: number; name: string } {
  return { id: who.id, name: who.name };
}

// signOut: media first, then a kept sign-in revoked and deleted (it needs the
// bearer), then the bearer (M-K3).
export async function signOut(): Promise<void> {
  await controller.tearDown();
  peopleSession.stop();
  await kept.signOut();
  keptGate.reset();
  client.signOut();
  who.id = -1;
}

// The lifecycle bridge (bridge.ts): AppState, and the native lock, audio focus
// and route events. Installed once; the app never stops listening.
let bridged = false;
export function bridgeLifecycle(): void {
  if (bridged) return;
  bridged = true;
  controller.appState(appStateOf(AppState.currentState ?? 'active'));
  AppState.addEventListener('change', (state) => {
    diagnostics.add('lifecycle', `app ${state}`);
    controller.appState(appStateOf(state));
    // The kept sign-in's gate (item 5): leaving starts the clock; coming back
    // after a screen lock or 5 minutes hides the screens until the prompt
    // succeeds. Voice keeps running either way and is never prompted.
    if (kept.active) {
      if (state === 'active') {
        if (keptGate.returned(Date.now())) setLocked(true);
      } else if (state === 'background') {
        keptGate.left(Date.now());
      }
    }
    // Resync (#1758, S1): 'active' lifts a 'stopped' the native count may have
    // left on (a start it missed). Safe against the abandon rule: a block that
    // began has already abandoned any tap and is never undone by lifting it,
    // and while the permission dialog is up the activity stays paused, so
    // 'active' comes only after the answer.
    if (state === 'active') controller.activityStopped(false);
    // Back in front: ask the OS whether it is still locked, so a missed
    // broadcast cannot leave the lock block on, or off.
    if (state === 'active') {
      peopleSession.refresh();
      void isLocked().then((locked) => {
        controller.screenLocked(locked);
      });
    }
  });
  onNativeEvent((event) => {
    diagnostics.add('lifecycle', deliver(controller, event));
    if (event.type === 'lock' && event.state === 'locked' && kept.active) keptGate.screenLocked();
    if (event.type === 'route') {
      void routes().then((kinds) => {
        controller.routeChanged(kinds.join(', '));
      });
    }
  });
}
