// The app's singletons, built once: the diagnostics, the API client (which
// holds the bearer in memory), the voice controller, and the wiring of the
// lifecycle bridge to the OS. Nothing here persists; with notifications on,
// the native push module keeps the sign-in (#2866, app/push.ts).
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
import { push } from './push';
import { signOutAll, Teller } from './notifications';
import type { Session } from '../logic/push';
import { picturePort } from './dm/picturePort';
import { DmSession } from './dm/session';
import { socketOpener } from './socket';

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
      // The credential is dead: the kept sign-in and its registration's local
      // state go too (the server has already ended the registration, §5.4).
      await push.forget().catch(() => undefined);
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
  clock: {
    setTimeout: (run, ms) => clock.setTimeout(run, ms),
    clearTimeout: (handle) => {
      clock.clearTimeout(handle);
    },
  },
  socket: socketOpener(WebSocket),
  onForgotten: () => {
    dms.end();
  },
});

export const clock = {
  setTimeout: (run: () => void, ms: number): unknown => setTimeout(run, ms),
  clearTimeout: (handle: unknown): void => {
    clearTimeout(handle as ReturnType<typeof setTimeout>);
  },
};

// Direct messages (#3332): in memory only, and gone with the bearer
// (onForgotten above). It logs nothing, so it is given no way to.
export const dms = new DmSession({
  api: client,
  clock,
  nonce: () => `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 12)}-${Math.random().toString(36).slice(2, 12)}`,
  now: () => new Date(),
  pictures: picturePort,
});

// session is whose notifications this app may be told of, or open.
export function session(): Session | null {
  return client.signedIn && who.id > 0 ? { origin: client.server, principalId: who.id } : null;
}

// What the push path needs to know with the app not running (#3338).
export const teller = new Teller({
  session,
  secret: () => client.secret,
  preferences: () => client.notificationPreferences(),
  status: () => push.status(),
  tell: push.tell,
});
dms.subscribe(() => {
  teller.blocks(dms.blocks.state);
});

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
  dms.start(id);
}

export function principal(): { id: number; name: string } {
  return { id: who.id, name: who.name };
}

// signOut: direct messages are forgotten at once, then media (M-K3), then the
// push registration while the credential still works, then the credential on
// the server, then the bearer (#2866; app/notifications.ts signOutAll).
export async function signOut(): Promise<void> {
  dms.end();
  await signOutAll({
    tearDownMedia: () => controller.tearDown(),
    stopPeople: () => {
      peopleSession.stop();
    },
    endPush: () => push.disable(),
    revoke: () => client.logout(),
    forget: () => {
      client.signOut();
      who.id = -1;
    },
  });
}

// The lifecycle bridge (bridge.ts): AppState, and the native lock, audio focus
// and route events. Installed once; the app never stops listening.
let bridged = false;
export function bridgeLifecycle(): void {
  if (bridged) return;
  bridged = true;
  controller.appState(appStateOf(AppState.currentState ?? 'active'));
  dms.setFront((AppState.currentState ?? 'active') === 'active');
  AppState.addEventListener('change', (state) => {
    diagnostics.add('lifecycle', `app ${state}`);
    controller.appState(appStateOf(state));
    dms.setFront(state === 'active');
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
    if (event.type === 'route') {
      void routes().then((kinds) => {
        controller.routeChanged(kinds.join(', '));
      });
    }
  });
}
