// "New message": the people in the channels this person sees, and the
// conversation with the one picked (#3332). Who is offered is logic/dm.ts
// peopleOf; whether they can be messaged is the server's to say, once asked.
// Blocks.tsx chooses whom to block with it, by giving onPick (#3336).
import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from 'react';
import { ActivityIndicator, FlatList, Pressable, Text, TextInput, View } from 'react-native';
import { withoutBlocked } from '../../logic/blocks';
import { matching, openLine, type Person } from '../../logic/dm';
import { dms } from '../services';
import { Button, Note, Screen, colours, styles } from '../ui/common';
import type { PeopleResult } from './session';
import { dmStyles } from './styles';

type Props = { onBack: () => void } & ({ onOpened: (conversation: number) => void } | { title: string; verb: string; onPick: (person: Person) => void });

export function PeoplePicker(props: Props) {
  const { title, verb } = 'onPick' in props ? props : { title: 'New message', verb: 'Message' };
  const [found, setFound] = useState<PeopleResult | 'loading' | 'failed'>('loading');
  const [typed, setTyped] = useState('');
  const [focused, setFocused] = useState(false);
  // The person whose conversation is being opened.
  const [opening, setOpening] = useState<number | null>(null);
  const [problem, setProblem] = useState<string | null>(null);
  const blocks = useSyncExternalStore(dms.subscribe, () => dms.blocks.state);
  const shown = useRef(true);

  const load = useCallback(async () => {
    const result = await dms.people();
    if (shown.current) setFound(result ?? 'failed');
  }, []);
  useEffect(() => {
    shown.current = true;
    void load();
    return () => {
      shown.current = false;
    };
  }, [load]);

  const pick = async (person: Person): Promise<void> => {
    if ('onPick' in props) {
      props.onPick(person);
      return;
    }
    if (opening !== null) return;
    setOpening(person.id);
    setProblem(null);
    const result = await dms.openWith(person.id);
    if (!shown.current) return;
    setOpening(null);
    if (result.ok) props.onOpened(result.value.id);
    else setProblem(openLine(result.failure));
  };

  let body;
  if (found === 'loading') {
    body = (
      <View style={dmStyles.centre} accessible accessibilityLabel="Loading people">
        <ActivityIndicator color={colours.text} />
        <Text style={styles.noteText}>Loading people…</Text>
      </View>
    );
  } else if (found === 'failed' || !blocks.loaded) {
    body = (
      <View style={styles.grow}>
        <Note text={'onPick' in props ? 'Could not load the people in your channels.' : 'Could not load the people you can write to.'} kind="warn" />
        <Button
          label="Try again"
          onPress={() => {
            setFound('loading');
            void dms.blocks.refresh();
            void load();
          }}
        />
      </View>
    );
  } else {
    const people = withoutBlocked(blocks.blocked, found.people, (p) => p.id);
    body = (
      <>
        <TextInput
          style={[styles.input, focused && styles.inputFocused]}
          accessibilityLabel="Find a person"
          placeholder="Find a person"
          placeholderTextColor={colours.muted}
          selectionColor={colours.accent}
          cursorColor={colours.accent}
          autoCapitalize="none"
          autoCorrect={false}
          autoComplete="off"
          importantForAutofill="no"
          value={typed}
          onChangeText={setTyped}
          onFocus={() => setFocused(true)}
          onBlur={() => setFocused(false)}
        />
        <Note text={problem} kind="warn" />
        <Note text={found.incomplete ? 'Some channels could not be loaded, so people may be missing.' : null} kind="warn" />
        <FlatList
          style={styles.grow}
          keyboardShouldPersistTaps="handled"
          data={matching(people, typed)}
          keyExtractor={(p) => String(p.id)}
          renderItem={({ item }) => (
            <Pressable
              accessibilityRole="button"
              accessibilityLabel={`${verb} ${item.name}`}
              accessibilityState={{ disabled: opening !== null, busy: opening === item.id }}
              disabled={opening !== null}
              onPress={() => void pick(item)}
              style={({ pressed }) => [dmStyles.row, pressed && styles.pressed]}
            >
              <Text style={[dmStyles.name, styles.grow]}>{item.name}</Text>
              {opening === item.id ? <ActivityIndicator size="small" color={colours.text} /> : null}
            </Pressable>
          )}
          ListEmptyComponent={<Text style={[styles.noteText, dmStyles.empty]}>{people.length === 0 ? 'Nobody else is in your channels yet.' : 'Nobody by that name.'}</Text>}
        />
      </>
    );
  }
  return (
    <Screen title={title}>
      {body}
      <Button label="Back" onPress={props.onBack} />
    </Screen>
  );
}
