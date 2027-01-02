// The Android spike's app (#1109, M4-C): sign in, the channel list, the voice
// screen, the diagnostics, the notification settings (#2866) and direct
// messages (#3332). A state switch, no navigation library.
import { useEffect, useState } from 'react';
import { AppState, BackHandler } from 'react-native';
import { DmScreens } from './src/app/dm/DmScreens';
import { Channels } from './src/app/ui/Channels';
import { Diagnostics } from './src/app/ui/Diagnostics';
import { Notifications } from './src/app/ui/Notifications';
import { SignIn } from './src/app/ui/SignIn';
import { Starting } from './src/app/ui/Starting';
import { Voice } from './src/app/ui/Voice';
import { bridgeLifecycle, client, session, signedIn, signOut, teller, whenSignedOut } from './src/app/services';
import { onPushEvent, push } from './src/app/push';
import { foregroundAction, restoreCheck, Taps, type TapOutcome } from './src/app/notifications';
import { tapWords } from './src/logic/push';

type Screen =
  | { kind: 'starting' }
  | { kind: 'signin' }
  | { kind: 'channels'; notice?: string }
  | { kind: 'voice'; channel: string }
  | { kind: 'diagnostics' }
  | { kind: 'notifications' }
  // open: the conversation a notification asks for, a new object for each tap.
  | { kind: 'dms'; open?: { readonly id: number } };

// restore takes back the sign-in the push module kept while notifications
// were on, and checks it with the server before it is used (#2866).
async function restore(): Promise<boolean> {
  const kept = await push.storedSession().catch(() => null);
  if (kept === null) return false;
  client.restore(kept.origin, kept.bearer);
  const result = restoreCheck(kept, await client.whoami());
  if (result.kind === 'not_member') {
    // A live credential that is not a member's: its registration is deleted
    // with it and nothing is kept (#2866 security review).
    await push.disable().catch(() => undefined);
    client.signOut();
    return false;
  }
  if (result.kind === 'signed_out') {
    // Dead, or another person's: forgotten here and natively.
    client.signOut();
    await push.forget().catch(() => undefined);
    return false;
  }
  signedIn(result.id, result.name);
  if (result.kind === 'signed_in') void teller.preview().catch(() => undefined);
  return true;
}

// screenOf is where a tap's outcome leads; null stays where the app is. Signed
// out already shows sign-in (a 401 got there through whenSignedOut); another
// account's tap opens nothing.
function screenOf(outcome: TapOutcome): Screen | null {
  switch (outcome.kind) {
    case 'channel':
      return { kind: 'voice', channel: outcome.channel.name };
    case 'conversation':
      return { kind: 'dms', open: { id: outcome.id } };
    case 'channel_lost':
    case 'conversation_lost':
    case 'conversation_hidden':
    case 'unreachable':
      return { kind: 'channels', notice: tapWords[outcome.kind] };
    case 'sign_in':
    case 'discarded':
      return null;
  }
}

function App() {
  const [screen, setScreen] = useState<Screen>({ kind: 'starting' });

  // A notification tap: opened only for the account signed in now, after
  // whoami and the channel list, or the conversation, are asked afresh
  // (app/notifications.ts).
  const [taps] = useState(
    () =>
      new Taps({
        take: () => push.takeTap(),
        session,
        secret: () => client.secret,
        api: client,
        open: (outcome) => {
          const next = screenOf(outcome);
          if (next !== null) setScreen(next);
        },
      }),
  );

  useEffect(() => {
    bridgeLifecycle();
    // The credential refused: the controller has torn media down (services.ts).
    whenSignedOut(() => {
      setScreen({ kind: 'signin' });
    });
    void (async () => {
      const ok = await restore().catch(() => false);
      setScreen(ok ? { kind: 'channels' } : { kind: 'signin' });
      await taps.start();
    })();
    const stopEvents = onPushEvent((e) => {
      if (e.type === 'tap') void taps.handle();
    });
    const appState = AppState.addEventListener('change', (state) => {
      if (state !== 'active') return;
      if (client.signedIn) {
        void (async () => {
          // The role is checked afresh each time: a member made operator
          // stops being notified on this phone.
          const action = foregroundAction(await client.whoami());
          if (action === 'disable') await push.disable();
          else if (action === 'refresh') {
            await push.refresh();
            await teller.preview();
          }
        })().catch(() => undefined);
      }
      void taps.handle();
    });
    return () => {
      stopEvents();
      appState.remove();
    };
  }, [taps]);

  // The direct message screens go back among themselves (DmScreens.tsx).
  useEffect(() => {
    const sub = BackHandler.addEventListener('hardwareBackPress', () => {
      if (screen.kind === 'voice' || screen.kind === 'diagnostics' || screen.kind === 'notifications') {
        setScreen({ kind: 'channels' });
        return true;
      }
      return false;
    });
    return () => {
      sub.remove();
    };
  }, [screen]);

  switch (screen.kind) {
    case 'starting':
      return <Starting />;
    case 'signin':
      return <SignIn onDone={() => setScreen({ kind: 'channels' })} />;
    case 'channels':
      return (
        <Channels
          notice={screen.notice ?? null}
          onOpen={(channel) => setScreen({ kind: 'voice', channel })}
          onMessages={() => setScreen({ kind: 'dms' })}
          onDiagnostics={() => setScreen({ kind: 'diagnostics' })}
          onNotifications={() => setScreen({ kind: 'notifications' })}
          onSignOut={() => {
            void signOut().then(() => {
              setScreen({ kind: 'signin' });
            });
          }}
        />
      );
    case 'voice':
      return <Voice channel={screen.channel} onBack={() => setScreen({ kind: 'channels' })} />;
    case 'diagnostics':
      return <Diagnostics onBack={() => setScreen({ kind: 'channels' })} />;
    case 'notifications':
      return <Notifications onBack={() => setScreen({ kind: 'channels' })} />;
    case 'dms':
      return <DmScreens {...(screen.open === undefined ? {} : { open: screen.open })} onBack={() => setScreen({ kind: 'channels' })} />;
  }
}

export default App;
