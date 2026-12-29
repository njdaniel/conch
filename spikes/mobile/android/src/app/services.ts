// The app's singletons, built once: the diagnostics, the API client (which
// holds the bearer in memory), the voice controller, the update notice and the
// wiring of the lifecycle bridge to the OS. The native modules keep the update
// preferences (#2955) and, with notifications on, the sign-in (#2866).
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
import { updateActivity } from '../logic/updateNotice';
import { push } from './push';
import { signOutAll } from './notifications';
import { createUpdateNotice } from './updateNotice';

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
});

export const clock = {
  setTimeout: (run: () => void, ms: number): unknown => setTimeout(run, ms),
  clearTimeout: (handle: unknown): void => {
    clearTimeout(handle as ReturnType<typeof setTimeout>);
  },
};

export const updateNotice = createUpdateNotice(clock, (message) => diagnostics.add('info', message));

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

// signOut: media first (M-K3), then the push registration while the
// credential still works, then the credential on the server, then the bearer
// (#2866; app/notifications.ts signOutAll).
export async function signOut(): Promise<void> {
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
// and route events. The update notice follows the resulting foreground and
// media state. Installed once; the app never stops listening.
let bridged = false;
export function bridgeLifecycle(): void {
  if (bridged) return;
  bridged = true;
  controller.appState(appStateOf(AppState.currentState ?? 'active'));
  const syncUpdateActivity = () => {
    // A voice room stays busy through join and reconnect, covering any media
    // in the room, including a screen share.
    const { foreground, busy } = updateActivity(appStateOf(AppState.currentState ?? 'unknown'), controller.lifecycle.reasons, controller.state.phase !== 'idle');
    updateNotice.activityChanged(foreground, busy);
  };
  controller.subscribe(syncUpdateActivity);
  syncUpdateActivity();
  AppState.addEventListener('change', (state) => {
    diagnostics.add('lifecycle', `app ${state}`);
    controller.appState(appStateOf(state));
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
