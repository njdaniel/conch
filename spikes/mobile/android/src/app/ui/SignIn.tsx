// Sign-in: a password, or a one-use sign-in link, and an operator's
// authenticator code after the password. The bearer the server answers with is
// held in the client's memory (client.ts); the server address is typed here
// and is not stored either.
// On the code step an operator may choose "Keep me signed in on this phone"
// (#2857; ADR-012, phone amendment). It starts off, and is offered only where
// the phone can keep it (the release build, an https:// server, a screen lock,
// a hardware-backed key); otherwise the form says why and the sign-in stays in
// memory. Kept, the sign-in is sealed behind the phone's biometric or screen
// lock (keptSignIn.ts). The password is never kept.
import { useEffect, useState } from 'react';
import { Alert, ScrollView, Switch, Text, TextInput, View } from 'react-native';
import { keepText, type KeepAvailability } from '../../logic/kept';
import { client, kept, signedIn } from '../services';
import { Button, Note, Screen, styles } from './common';

const refusals: Readonly<Record<string, string>> = {
  auth_failed: 'The name or password is not right.',
  sign_in_link_invalid: 'That link no longer works. Ask for a new one.',
  rate_limited: 'Too many tries. Wait a minute and try again.',
  link_other_server: 'That link is for a different server than the one typed above. Check the address, or ask for a new link.',
  link_malformed: 'That link is not written correctly. Paste it again, or paste just its code.',
};

type Step = { readonly kind: 'password' } | { readonly kind: 'code'; readonly challenge: string };

export function SignIn(props: { onDone: () => void; notice?: string }) {
  const [server, setServer] = useState('');
  const [name, setName] = useState('');
  const [password, setPassword] = useState('');
  const [link, setLink] = useState('');
  const [code, setCode] = useState('');
  const [step, setStep] = useState<Step>({ kind: 'password' });
  const [keep, setKeep] = useState(false);
  const [availability, setAvailability] = useState<KeepAvailability | null>(null);
  const [problem, setProblem] = useState<string | null>(props.notice ?? null);
  const [busy, setBusy] = useState(false);

  // The code step asks whether this phone can keep the sign-in, once per step.
  useEffect(() => {
    if (step.kind !== 'code') return;
    let live = true;
    setAvailability(null);
    setKeep(false);
    void kept.availability(client.server).then((a) => {
      if (live) setAvailability(a);
    });
    return () => {
      live = false;
    };
  }, [step]);

  const finish = async (): Promise<void> => {
    const me = await client.whoami();
    if (!me.ok) {
      // A credential held for a person we cannot name is not kept.
      await kept.signOut();
      client.signOut();
      setPassword('');
      setLink('');
      setProblem('Signed in, but the server did not say who you are.');
      return;
    }
    signedIn(me.value.id, me.value.name);
    setPassword('');
    setLink('');
    props.onDone();
  };

  const words = (r: { failure: string; code?: string; status?: number }): string => {
    if (r.failure === 'network') return 'Could not reach the server. Check the address and that this phone can reach it.';
    if (r.code !== undefined && refusals[r.code] !== undefined) return refusals[r.code] ?? '';
    return `The server refused (${r.status ?? 'no status'}).`;
  };

  const withPassword = async (): Promise<void> => {
    setBusy(true);
    setProblem(null);
    client.setServer(server);
    const result = await client.login(name.trim(), password);
    setPassword('');
    if (!result.ok) {
      setProblem(words(result));
      setLink('');
    } else if (result.value.next === 'totp') {
      setCode('');
      setStep({ kind: 'code', challenge: result.value.challenge });
    } else {
      await finish();
    }
    setBusy(false);
  };

  const withCode = async (challenge: string): Promise<void> => {
    setBusy(true);
    setProblem(null);
    const wantKeep = keep && availability?.available === true;
    const result = await client.loginTotp(challenge, code.trim(), wantKeep);
    setCode('');
    if (!result.ok) {
      setProblem(
        result.code === 'auth_failed'
          ? 'That code is not right, or this sign-in has expired. Try the next code, or start over.'
          : words(result),
      );
      setBusy(false);
      return;
    }
    if (result.value.next !== 'signed_in') {
      setStep({ kind: 'password' });
      setProblem('The server asked for another step. Start over.');
      setBusy(false);
      return;
    }
    const { principal, credential, token } = result.value;
    if (wantKeep) {
      if (credential.kept === true) {
        const sealed = await kept.keep(client.server, principal.id, token);
        if (!sealed.ok) {
          setStep({ kind: 'password' });
          setProblem(sealed.line);
          setBusy(false);
          return;
        }
      } else {
        Alert.alert('Not kept', keepText.notKeptByServer);
      }
    }
    await finish();
    setBusy(false);
  };

  const withLink = async (): Promise<void> => {
    setBusy(true);
    setProblem(null);
    client.setServer(server);
    const result = await client.redeemSignInLink(link);
    if (!result.ok) {
      setProblem(words(result));
      setPassword('');
      setLink('');
    } else await finish();
    setBusy(false);
  };

  if (step.kind === 'code') {
    const offered = availability?.available === true;
    const keepLine = availability === null ? keepText.checking : offered ? (keep ? keepText.on : keepText.off) : kept.refusal(availability.reason);
    return (
      <Screen title="Authenticator code">
        <ScrollView keyboardShouldPersistTaps="handled">
          <Text style={styles.label}>The code from your authenticator</Text>
          <TextInput
            style={styles.input}
            value={code}
            onChangeText={setCode}
            autoCapitalize="none"
            autoCorrect={false}
            keyboardType="number-pad"
            textContentType="oneTimeCode"
            autoComplete="one-time-code"
            accessibilityLabel="Authenticator code"
          />
          {offered ? (
            <View style={[styles.row, { alignItems: 'center', marginTop: 12 }]}>
              <Switch value={keep} onValueChange={setKeep} disabled={busy} accessibilityLabel={keepText.label} />
              <Text style={[styles.noteText, styles.grow]}>{keepText.label}</Text>
            </View>
          ) : null}
          <Text style={styles.small} accessibilityLiveRegion="polite">
            {keepLine}
          </Text>
          <Button label="Sign in" kind="primary" disabled={busy || code.trim() === '' || availability === null} onPress={() => void withCode(step.challenge)} />
          <Button
            label="Start over"
            disabled={busy}
            onPress={() => {
              setCode('');
              setProblem(null);
              setStep({ kind: 'password' });
            }}
          />
          <Note text={problem} kind="warn" />
        </ScrollView>
      </Screen>
    );
  }

  return (
    <Screen title="Sign in">
      <ScrollView keyboardShouldPersistTaps="handled">
        <Text style={styles.label}>Server</Text>
        <TextInput
          style={styles.input}
          value={server}
          onChangeText={setServer}
          autoCapitalize="none"
          autoCorrect={false}
          keyboardType="url"
          accessibilityLabel="Server address"
          placeholder="https://… or http://… (development)"
        />
        <Text style={styles.label}>Name</Text>
        <TextInput style={styles.input} value={name} onChangeText={setName} autoCapitalize="none" autoCorrect={false} accessibilityLabel="Name" />
        <Text style={styles.label}>Password</Text>
        <TextInput style={styles.input} value={password} onChangeText={setPassword} secureTextEntry autoCapitalize="none" autoCorrect={false} accessibilityLabel="Password" />
        <Button label="Sign in" kind="primary" disabled={busy || server.trim() === '' || name.trim() === '' || password === ''} onPress={() => void withPassword()} />
        <View style={{ height: 16 }} />
        <Text style={styles.label}>Or a one-use sign-in link</Text>
        <TextInput
          style={styles.input}
          value={link}
          onChangeText={setLink}
          autoCapitalize="none"
          autoCorrect={false}
          accessibilityLabel="Sign-in link"
          placeholder="Paste the link or its code"
        />
        <Button label="Use the link" disabled={busy || server.trim() === '' || link.trim() === ''} onPress={() => void withLink()} />
        <Note text={problem} kind="warn" />
        <Note text={`Your sign-in is kept in memory only. Closing the app signs you out. ${keepText.operatorOnly}`} />
      </ScrollView>
    </Screen>
  );
}
