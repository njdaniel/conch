// The Android spike's app (#1109, M4-C): sign in, the channel list, the voice
// screen and the diagnostics. A state switch, no navigation library.
// A kept operator sign-in (#2857) adds the restore screen at a cold start and
// the lock in front of every screen on a return after a screen lock or 5
// minutes away (ui/Kept.tsx).
import { useEffect, useState } from 'react';
import { BackHandler, StyleSheet, View } from 'react-native';
import { Channels } from './src/app/ui/Channels';
import { Diagnostics } from './src/app/ui/Diagnostics';
import { KeptLock, KeptRestore } from './src/app/ui/Kept';
import { SignIn } from './src/app/ui/SignIn';
import { Voice } from './src/app/ui/Voice';
import { bridgeLifecycle, clearGate, isGated, kept, signOut, whenLocked, whenSignedOut } from './src/app/services';

type Screen =
  | { kind: 'starting' }
  | { kind: 'restore' }
  | { kind: 'signin'; notice?: string }
  | { kind: 'channels' }
  | { kind: 'voice'; channel: string }
  | { kind: 'diagnostics' };

function App() {
  const [screen, setScreen] = useState<Screen>({ kind: 'starting' });
  const [gated, setGated] = useState(isGated());

  useEffect(() => {
    bridgeLifecycle();
    // The credential refused: the controller has torn media down (services.ts).
    whenSignedOut(() => {
      setScreen({ kind: 'signin' });
    });
    whenLocked(setGated);
    // A sealed kept sign-in is opened behind the prompt before anything else.
    void kept.stored().then((stored) => {
      setScreen(stored ? { kind: 'restore' } : { kind: 'signin' });
    });
  }, []);

  useEffect(() => {
    const sub = BackHandler.addEventListener('hardwareBackPress', () => {
      if (gated) return false;
      if (screen.kind === 'voice' || screen.kind === 'diagnostics') {
        setScreen({ kind: 'channels' });
        return true;
      }
      return false;
    });
    return () => {
      sub.remove();
    };
  }, [screen, gated]);

  let body;
  switch (screen.kind) {
    case 'starting':
      body = <View style={cover.fill} />;
      break;
    case 'restore':
      body = <KeptRestore onRestored={() => setScreen({ kind: 'channels' })} onSignIn={(notice) => setScreen(notice === undefined ? { kind: 'signin' } : { kind: 'signin', notice })} />;
      break;
    case 'signin':
      body = <SignIn notice={screen.notice} onDone={() => setScreen({ kind: 'channels' })} />;
      break;
    case 'channels':
      body = (
        <Channels
          onOpen={(channel) => setScreen({ kind: 'voice', channel })}
          onDiagnostics={() => setScreen({ kind: 'diagnostics' })}
          onSignOut={() => {
            void signOut().then(() => {
              setScreen({ kind: 'signin' });
            });
          }}
        />
      );
      break;
    case 'voice':
      body = <Voice channel={screen.channel} onBack={() => setScreen({ kind: 'channels' })} />;
      break;
    case 'diagnostics':
      body = <Diagnostics onBack={() => setScreen({ kind: 'channels' })} />;
      break;
  }

  // The gate hides the screens and keeps them mounted, so voice is not ended
  // by it; they are hidden from accessibility too.
  return (
    <View style={cover.fill}>
      <View style={cover.fill} importantForAccessibility={gated ? 'no-hide-descendants' : 'auto'}>
        {body}
      </View>
      {gated ? (
        <View style={cover.over}>
          <KeptLock
            onEnded={(line) => {
              setScreen({ kind: 'signin', notice: line });
              clearGate();
            }}
          />
        </View>
      ) : null}
    </View>
  );
}

const cover = StyleSheet.create({
  fill: { flex: 1, backgroundColor: '#ffffff' },
  over: { position: 'absolute', top: 0, right: 0, bottom: 0, left: 0, backgroundColor: '#ffffff' },
});

export default App;
