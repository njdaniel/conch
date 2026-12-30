// Sign-in: a password, or a one-use sign-in link. The bearer the server answers
// with is held in the client's memory (client.ts); the server address is typed
// here. Neither is stored unless the person turns notifications on (#2866).
//
// It looks and speaks as the browser app's sign-in page does (#3005,
// web/src/SignIn.tsx): the buttons say Checking… while the server is asked, a
// refusal stands beside the form it is about, and a button pressed too early
// goes to the field that is missing. The words are in logic/signin.ts.
import { useRef, useState, type ComponentRef, type RefObject } from 'react';
import { ScrollView, StyleSheet, Text, TextInput, View, type TextInputProps } from 'react-native';
import { client, signedIn } from '../services';
import { keptIsOther } from '../notifications';
import { push } from '../push';
import { refusalWords, secondStepWords, serverExample, serverProblem, signInWords } from '../../logic/signin';
import { Brand, Button, colours, styles } from './common';

type Way = 'password' | 'link';
type Input = ComponentRef<typeof TextInput>;

function Field(props: TextInputProps & { label: string; field: RefObject<Input | null> }) {
  const { label, field, ...rest } = props;
  const [focused, setFocused] = useState(false);
  return (
    <View>
      <Text style={styles.label}>{label}</Text>
      <TextInput
        {...rest}
        ref={field}
        style={[styles.input, focused && styles.inputFocused]}
        accessibilityLabel={label}
        autoCapitalize="none"
        autoCorrect={false}
        placeholderTextColor={colours.muted}
        selectionColor={colours.accent}
        cursorColor={colours.accent}
        onFocus={() => setFocused(true)}
        onBlur={() => setFocused(false)}
      />
    </View>
  );
}

function Problem(props: { text: string | null }) {
  if (props.text === null) return null;
  return (
    <Text accessibilityRole="alert" accessibilityLiveRegion="assertive" style={styles.problem}>
      {props.text}
    </Text>
  );
}

export function SignIn(props: { onDone: () => void }) {
  const [server, setServer] = useState('');
  const [name, setName] = useState('');
  const [password, setPassword] = useState('');
  const [link, setLink] = useState('');
  // What went wrong, and which part of the page it is about.
  const [problem, setProblem] = useState<{ readonly about: 'server' | Way; readonly line: string } | null>(null);
  // The way being tried now: its button says so, and both wait.
  const [trying, setTrying] = useState<Way | null>(null);
  const serverField = useRef<Input>(null);
  const nameField = useRef<Input>(null);
  const passwordField = useRef<Input>(null);
  const linkField = useRef<Input>(null);
  const busy = trying !== null;

  const finish = async (way: Way): Promise<void> => {
    const me = await client.whoami();
    if (!me.ok) {
      // A credential held for a person we cannot name is not kept.
      client.signOut();
      setPassword('');
      setLink('');
      setProblem({ about: way, line: signInWords.nobody });
      return;
    }
    // A sign-in kept for notifications by another server or account is ended
    // before this one is used (#2866 security review).
    const kept = await push.storedSession().catch(() => null);
    if (keptIsOther(kept, client.server, me.value.id)) await push.disable().catch(() => undefined);
    signedIn(me.value.id, me.value.name);
    setPassword('');
    setLink('');
    props.onDone();
  };

  // ready says whether a try can start: an address that can work, and then the
  // way's own fields. Otherwise the first missing field gets the focus.
  const ready = (fields: readonly (readonly [string, RefObject<Input | null>])[]): boolean => {
    if (busy) return false;
    const wrong = serverProblem(server);
    if (wrong !== null) {
      setProblem({ about: 'server', line: wrong });
      serverField.current?.focus();
      return false;
    }
    const missing = fields.find(([value]) => value === '');
    missing?.[1].current?.focus();
    return missing === undefined;
  };

  const withPassword = async (): Promise<void> => {
    if (!ready([[name.trim(), nameField], [password, passwordField]])) return;
    setTrying('password');
    setProblem(null);
    client.setServer(server);
    const result = await client.login(name.trim(), password);
    if (!result.ok) {
      setProblem({ about: 'password', line: refusalWords('password', result, server, __DEV__) });
      setPassword('');
      setLink('');
      // The next try is typed in the password, as in the browser.
      if (result.code === 'auth_failed') passwordField.current?.focus();
    } else if (result.value.next !== 'signed_in') {
      setPassword('');
      setProblem({ about: 'password', line: secondStepWords(name.trim()) });
    } else {
      await finish('password');
    }
    setTrying(null);
  };

  const withLink = async (): Promise<void> => {
    if (!ready([[link.trim(), linkField]])) return;
    setTrying('link');
    setProblem(null);
    client.setServer(server);
    const result = await client.redeemSignInLink(link);
    if (!result.ok) {
      setProblem({ about: 'link', line: refusalWords('link', result, server, __DEV__) });
      setPassword('');
      setLink('');
    } else await finish('link');
    setTrying(null);
  };

  const about = (part: 'server' | Way): string | null => (problem?.about === part ? problem.line : null);

  return (
    <ScrollView style={page.scroll} contentContainerStyle={page.content} keyboardShouldPersistTaps="handled">
      <View style={page.column}>
        <Brand />
        <View style={page.server}>
          <Field label="Server address" field={serverField} value={server} onChangeText={setServer} keyboardType="url" placeholder={serverExample} returnKeyType="next" submitBehavior="submit" onSubmitEditing={() => nameField.current?.focus()} />
          <Problem text={about('server')} />
        </View>

        <Text accessibilityRole="header" style={styles.heading}>
          Sign in
        </Text>
        <Problem text={about('password')} />
        <Field label="Name" field={nameField} value={name} onChangeText={setName} returnKeyType="next" submitBehavior="submit" onSubmitEditing={() => passwordField.current?.focus()} />
        <Field label="Password" field={passwordField} value={password} onChangeText={setPassword} secureTextEntry returnKeyType="go" onSubmitEditing={() => void withPassword()} />
        <View style={page.action}>
          <Button label={trying === 'password' ? 'Checking…' : 'Sign in'} kind="primary" disabled={busy} busy={trying === 'password'} onPress={() => void withPassword()} />
        </View>
        <Text style={[styles.small, page.hint]}>Without a password yet, ask an operator for a sign-in link.</Text>

        <View style={page.other}>
          <Text accessibilityRole="header" style={[styles.heading, page.otherHeading]}>
            Sign in with a link
          </Text>
          <Problem text={about('link')} />
          <Field label="Sign-in link" field={linkField} value={link} onChangeText={setLink} placeholder="Paste the link or its code" returnKeyType="go" onSubmitEditing={() => void withLink()} />
          <View style={page.action}>
            <Button label={trying === 'link' ? 'Checking…' : 'Use the link'} disabled={busy} busy={trying === 'link'} onPress={() => void withLink()} />
          </View>
        </View>

        <Text style={[styles.small, page.kept]}>
          Your sign-in is kept in memory only, and closing the app signs you out, unless you turn on notifications: then this phone keeps it, encrypted, until you sign out.
        </Text>
      </View>
    </ScrollView>
  );
}

const page = StyleSheet.create({
  scroll: { flex: 1, backgroundColor: colours.bg },
  content: { flexGrow: 1, paddingHorizontal: 16, paddingVertical: 24, alignItems: 'center' },
  // The browser app's card is at most 30rem wide.
  column: { width: '100%', maxWidth: 480 },
  server: { marginTop: 12 },
  action: { marginTop: 8 },
  hint: { marginTop: 12 },
  other: { marginTop: 24, borderTopWidth: 1, borderTopColor: colours.border },
  otherHeading: { marginTop: 16 },
  kept: { marginTop: 24 },
});
