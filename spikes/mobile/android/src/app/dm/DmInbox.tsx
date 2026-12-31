// The inbox: the person's conversations, the newest message first (#3332).
// Their own settings for direct messages are a view of it, and each row has a
// menu to hide the conversation or block the person (#3336).
import { useEffect, useState, useSyncExternalStore } from 'react';
import { ActivityIndicator, BackHandler, FlatList, Pressable, StyleSheet, Text, View } from 'react-native';
import { dmWords, peerName, whenOf } from '../../logic/dm';
import { hideExplanation } from '../../logic/dmSettings';
import type { DMConversationV1 } from '../../logic/schema/generated';
import { dms } from '../services';
import { Button, Note, Screen, colours, styles } from '../ui/common';
import { Ask } from './Ask';
import { AskBlock, Blocks } from './Blocks';
import { DmSettings } from './DmSettings';
import { dmStyles } from './styles';

function Row(props: { conversation: DMConversationV1; busy: string | null; onOpen: (id: number) => void; onMenu: (conversation: DMConversationV1) => void }) {
  const c = props.conversation;
  const name = peerName(c);
  const when = c.last_message_at === undefined ? 'No messages yet' : whenOf(c.last_message_at, new Date());
  const small = props.busy ?? (c.state === 'archived' ? `Archived · ${when}` : when);
  return (
    <View style={own.row}>
      <Pressable
        accessibilityRole="button"
        accessibilityLabel={`${name}${c.unread === 0 ? '' : `, ${c.unread} unread`}, ${small}`}
        onPress={() => {
          props.onOpen(c.id);
        }}
        style={({ pressed }) => [dmStyles.row, own.open, pressed && styles.pressed]}
      >
        <View style={styles.grow}>
          <Text style={[dmStyles.name, c.unread > 0 && dmStyles.unreadName]}>{name}</Text>
          <Text style={styles.small}>{small}</Text>
        </View>
        {c.unread === 0 ? null : (
          <View style={dmStyles.badge}>
            <Text style={dmStyles.badgeText}>{c.unread}</Text>
          </View>
        )}
      </Pressable>
      <Pressable
        accessibilityRole="button"
        accessibilityLabel={`Hide or block ${name}`}
        accessibilityState={{ disabled: props.busy !== null, busy: props.busy !== null }}
        disabled={props.busy !== null}
        onPress={() => {
          props.onMenu(c);
        }}
        style={({ pressed }) => [own.menu, pressed && styles.pressed]}
      >
        {props.busy === null ? <Text style={own.dots}>⋮</Text> : <ActivityIndicator size="small" color={colours.text} />}
      </Pressable>
    </View>
  );
}

// Menu is a row's: hiding the conversation, or blocking the person, which is
// asked once more.
function Menu(props: { conversation: DMConversationV1; onClose: () => void }) {
  const { conversation: c, onClose } = props;
  const [blocking, setBlocking] = useState(false);
  const person = { id: c.peer_id, name: peerName(c) };
  if (blocking) return <AskBlock person={person} onClose={onClose} />;
  return (
    <Ask title={person.name} onClose={onClose}>
      <Button
        label="Hide conversation"
        onPress={() => {
          void dms.hide(c.id);
          onClose();
        }}
      />
      <Text style={[styles.noteText, own.hint]}>{hideExplanation}</Text>
      <Button label={`Block ${person.name}…`} kind="danger" onPress={() => setBlocking(true)} />
      <Button label="Cancel" onPress={onClose} />
    </Ask>
  );
}

type Place = 'list' | 'settings' | 'blocks' | 'choosing';
// Where Back goes from each.
const before: Record<Exclude<Place, 'list'>, Place> = { settings: 'list', blocks: 'settings', choosing: 'blocks' };

export function DmInbox(props: { onOpen: (id: number) => void; onNew: () => void; onBack: () => void }) {
  const inbox = useSyncExternalStore(dms.subscribe, () => dms.state);
  const [view, setView] = useState<Place>('list');
  const { status } = inbox;
  // Without direct messages there is nothing to set.
  const at = status === 'loading' || status === 'ready' || status === 'failed' ? view : 'list';
  // DmScreens.tsx listens for Android's back button too. The last to listen is
  // asked first, so while one of these views is up, this one is.
  useEffect(() => {
    if (at === 'list') return;
    const sub = BackHandler.addEventListener('hardwareBackPress', () => {
      setView(before[at]);
      return true;
    });
    return () => {
      sub.remove();
    };
  }, [at]);
  switch (at) {
    case 'list':
      return <List {...props} onSettings={() => setView('settings')} />;
    case 'settings':
      return <DmSettings onBlocks={() => setView('blocks')} onBack={() => setView('list')} />;
    default:
      return <Blocks choosing={at === 'choosing'} onChoosing={(choosing) => setView(choosing ? 'choosing' : 'blocks')} onBack={() => setView('settings')} />;
  }
}

function List(props: { onOpen: (id: number) => void; onNew: () => void; onBack: () => void; onSettings: () => void }) {
  const inbox = useSyncExternalStore(dms.subscribe, () => dms.state);
  const blocks = useSyncExternalStore(dms.subscribe, () => dms.blocks.state);
  const contact = useSyncExternalStore(dms.subscribe, () => dms.contact.state);
  const hides = useSyncExternalStore(dms.subscribe, () => dms.hidden);
  const [menu, setMenu] = useState<DMConversationV1 | null>(null);
  // What went wrong was shown here, and need not be shown again.
  useEffect(
    () => () => {
      dms.blocks.seen();
      dms.contact.seen();
      dms.hideSeen();
    },
    [],
  );
  const busy = (c: DMConversationV1): string | null => (hides.hiding.has(c.id) ? 'Hiding…' : blocks.changing.has(c.peer_id) ? 'Blocking…' : null);
  let body;
  switch (inbox.status) {
    case 'loading':
      body = (
        <View style={dmStyles.centre} accessible accessibilityLabel="Loading your messages">
          <ActivityIndicator color={colours.text} />
          <Text style={styles.noteText}>Loading your messages…</Text>
        </View>
      );
      break;
    case 'failed':
      body = (
        <View style={styles.grow}>
          <Note text="Could not load your messages. Conch keeps trying." kind="warn" />
          <Button
            label="Try again"
            onPress={() => {
              dms.tryAgain();
            }}
          />
        </View>
      );
      break;
    case 'ready':
      body = (
        <>
          <Note text={inbox.lost ? dmWords.lost : null} kind="warn" />
          <Note text={inbox.enabled ? null : `${dmWords.off} You can read, but not write.`} kind="warn" />
          <Note text={blocks.problem?.line ?? null} kind="warn" />
          <Note text={contact.problem} kind="warn" />
          <Note text={hides.problem?.line ?? null} kind="warn" />
          <FlatList
            style={styles.grow}
            data={inbox.conversations}
            extraData={[hides, blocks]}
            keyExtractor={(c) => String(c.id)}
            renderItem={({ item }) => <Row conversation={item} busy={busy(item)} onOpen={props.onOpen} onMenu={setMenu} />}
            ListEmptyComponent={<Text style={[styles.noteText, dmStyles.empty]}>No conversations yet.</Text>}
          />
          {inbox.enabled ? <Button label="New message" kind="primary" onPress={props.onNew} /> : null}
        </>
      );
      break;
    default:
      // This sign-in has no direct messages, and asking again changes nothing.
      body = (
        <View style={styles.grow}>
          <Note text={dmWords[inbox.status]} kind="warn" />
        </View>
      );
  }
  return (
    <Screen title="Messages" {...(inbox.status === 'ready' ? { right: <Button label="Settings" spoken="Message settings" onPress={props.onSettings} /> } : {})}>
      {body}
      {menu === null ? null : <Menu conversation={menu} onClose={() => setMenu(null)} />}
      <Button label="Back" onPress={props.onBack} />
    </Screen>
  );
}

const own = StyleSheet.create({
  row: { flexDirection: 'row', alignItems: 'stretch' },
  open: { flex: 1 },
  menu: { minWidth: 48, minHeight: 48, alignItems: 'center', justifyContent: 'center', borderBottomWidth: 1, borderBottomColor: colours.border },
  dots: { fontSize: 22, fontWeight: '700', color: colours.text },
  hint: { marginTop: 4, marginBottom: 8, color: colours.muted },
});
