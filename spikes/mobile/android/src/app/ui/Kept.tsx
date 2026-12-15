// The kept operator sign-in's two screens (#2857; ADR-012, phone amendment,
// items 5 and 6):
// - KeptRestore, at a cold start: the prompt opens the sealed sign-in, the
//   server confirms it, and the app goes on signed in. A sign-in that stays
//   sealed (no server, the prompt closed) offers Try again; a removed one goes
//   to the sign-in form with the reason.
// - KeptLock, over every screen on a return after a screen lock or 5 minutes
//   away: the prompt runs at once, and again from Unlock. Voice keeps running
//   behind it.
import { useCallback, useEffect, useRef, useState } from 'react';
import { ScrollView, Text } from 'react-native';
import { kept, signedIn, unlockKept } from '../services';
import { Button, Note, Screen, styles } from './common';

export function KeptRestore(props: { onRestored: () => void; onSignIn: (notice?: string) => void }) {
  const [busy, setBusy] = useState(true);
  const [line, setLine] = useState<string | null>(null);
  const started = useRef(false);

  const attempt = useCallback(async (): Promise<void> => {
    setBusy(true);
    setLine(null);
    const outcome = await kept.restore();
    switch (outcome.kind) {
      case 'restored':
        signedIn(outcome.principal, outcome.name);
        props.onRestored();
        return;
      case 'none':
        props.onSignIn();
        return;
      case 'ended':
        props.onSignIn(outcome.line);
        return;
      case 'retry':
        setLine(outcome.line);
        setBusy(false);
        return;
    }
  }, [props]);

  useEffect(() => {
    if (started.current) return;
    started.current = true;
    void attempt();
  }, [attempt]);

  return (
    <Screen title="Conch">
      <ScrollView>
        <Text style={styles.noteText}>{busy ? 'Unlocking your kept sign-in…' : 'Your kept sign-in is on this phone.'}</Text>
        <Note text={line} kind="warn" />
        <Button label="Try again" kind="primary" disabled={busy} onPress={() => void attempt()} />
        <Button
          label="Forget it and sign in"
          disabled={busy}
          hint="Removes the kept sign-in from this phone without opening it"
          onPress={() => {
            setBusy(true);
            void kept.discard().then(() => {
              props.onSignIn('The kept sign-in was removed from this phone. Until it ends within 7 days, it stays listed in Your sign-ins, where another sign-in can end it now.');
            });
          }}
        />
      </ScrollView>
    </Screen>
  );
}

export function KeptLock(props: { onEnded: (line: string) => void }) {
  const [busy, setBusy] = useState(false);
  const [line, setLine] = useState<string | null>(null);
  const started = useRef(false);

  const attempt = useCallback(async (): Promise<void> => {
    setBusy(true);
    setLine(null);
    const outcome = await unlockKept();
    if (outcome === null) return;
    if (outcome.ended) {
      props.onEnded(outcome.line);
      return;
    }
    setLine(outcome.line);
    setBusy(false);
  }, [props]);

  useEffect(() => {
    if (started.current) return;
    started.current = true;
    void attempt();
  }, [attempt]);

  return (
    <Screen title="Conch is locked">
      <Text style={styles.noteText}>Confirm it’s you to continue. If you’re in voice, it keeps running.</Text>
      <Note text={line} kind="warn" />
      <Button label="Unlock" kind="primary" disabled={busy} onPress={() => void attempt()} />
    </Screen>
  );
}
