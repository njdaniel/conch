// The people this person blocks, with Unblock, and blocking someone more
// (#3336). The list and its changes are logic/blocks.ts's; here they are drawn.
import { useEffect, useState, useSyncExternalStore } from 'react';
import { ActivityIndicator, FlatList, StyleSheet, Text, View } from 'react-native';
import { blockExplanation, type Named } from '../../logic/blocks';
import { dms } from '../services';
import { Button, Note, Screen, colours, styles } from '../ui/common';
import { Ask } from './Ask';
import { PeoplePicker } from './PeoplePicker';
import { dmStyles } from './styles';

// AskBlock says what a block does before it is made. The block goes on by
// itself after that; the screen underneath shows how it went.
export function AskBlock(props: { person: Named; onClose: () => void }) {
  return (
    <Ask title={`Block ${props.person.name}?`} onClose={props.onClose}>
      {blockExplanation.map((line) => (
        <Text key={line} style={[styles.noteText, own.line]}>
          {line}
        </Text>
      ))}
      <Button
        label="Block"
        kind="danger"
        onPress={() => {
          void dms.blocks.set(props.person, true);
          props.onClose();
        }}
      />
      <Button label="Cancel" onPress={props.onClose} />
    </Ask>
  );
}

export function Blocks(props: { choosing: boolean; onChoosing: (choosing: boolean) => void; onBack: () => void }) {
  const blocks = useSyncExternalStore(dms.subscribe, () => dms.blocks.state);
  const [asking, setAsking] = useState<Named | null>(null);
  useEffect(
    () => () => {
      dms.blocks.seen();
    },
    [],
  );

  if (props.choosing) {
    return (
      <>
        <PeoplePicker title="Block someone" verb="Block" onPick={setAsking} onBack={() => props.onChoosing(false)} />
        {asking === null ? null : (
          <AskBlock
            person={asking}
            onClose={() => {
              // Blocked, the person is on their way into the list; else the
              // choosing goes on.
              if (dms.blocks.state.changing.has(asking.id)) props.onChoosing(false);
              setAsking(null);
            }}
          />
        )}
      </>
    );
  }
  let body;
  if (!blocks.loaded) {
    body = (
      <View style={styles.grow}>
        <Note text={blocks.failed ? 'Could not load the people you blocked. Conch keeps trying.' : 'Loading the people you blocked…'} kind={blocks.failed ? 'warn' : 'plain'} />
      </View>
    );
  } else {
    // Someone being blocked is not in the server's list yet.
    const coming = [...blocks.changing].filter(([id, block]) => block && !blocks.blocked.has(id)).length;
    body = (
      <>
        <Note text={blocks.problem?.line ?? null} kind="warn" />
        <Note text={blocks.failed ? 'Could not read this list again, so it may have changed. Conch keeps trying.' : null} kind="warn" />
        {coming === 0 ? null : (
          <View style={[styles.row, own.line]} accessible accessibilityLabel="Blocking" accessibilityLiveRegion="polite">
            <ActivityIndicator size="small" color={colours.text} />
            <Text style={styles.noteText}>Blocking…</Text>
          </View>
        )}
        <FlatList
          style={styles.grow}
          data={blocks.list}
          keyExtractor={(b) => String(b.principal_id)}
          renderItem={({ item }) => {
            const busy = blocks.changing.has(item.principal_id);
            const name = item.kind === 'agent' ? `${item.name} (agent)` : item.name;
            return (
              <View style={[dmStyles.row, own.row]}>
                <Text style={[dmStyles.name, own.name]}>{name}</Text>
                <Button
                  label={busy ? 'Unblocking…' : 'Unblock'}
                  spoken={busy ? `Unblocking ${name}` : `Unblock ${name}`}
                  disabled={busy}
                  busy={busy}
                  onPress={() => void dms.blocks.set({ id: item.principal_id, name: item.name }, false)}
                />
              </View>
            );
          }}
          ListEmptyComponent={coming > 0 ? undefined : <Text style={[styles.noteText, dmStyles.empty]}>You have not blocked anyone.</Text>}
        />
        <Button label="Block someone" onPress={() => props.onChoosing(true)} />
      </>
    );
  }
  return (
    <Screen title="Blocked people">
      {body}
      <Button label="Back" onPress={props.onBack} />
    </Screen>
  );
}

const own = StyleSheet.create({
  line: { marginTop: 8 },
  row: { flexWrap: 'wrap', justifyContent: 'space-between' },
  name: { flexShrink: 1 },
});
