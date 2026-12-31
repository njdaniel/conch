// The inbox: the person's conversations, the newest message first (#3332).
import { useSyncExternalStore } from 'react';
import { ActivityIndicator, FlatList, Pressable, Text, View } from 'react-native';
import { dmWords, peerName, whenOf } from '../../logic/dm';
import type { DMConversationV1 } from '../../logic/schema/generated';
import { dms } from '../services';
import { Button, Note, Screen, colours, styles } from '../ui/common';
import { dmStyles } from './styles';

function Row(props: { conversation: DMConversationV1; onOpen: (id: number) => void }) {
  const c = props.conversation;
  const name = peerName(c);
  const when = c.last_message_at === undefined ? 'No messages yet' : whenOf(c.last_message_at, new Date());
  const small = c.state === 'archived' ? `Archived · ${when}` : when;
  return (
    <Pressable
      accessibilityRole="button"
      accessibilityLabel={`${name}${c.unread === 0 ? '' : `, ${c.unread} unread`}, ${small}`}
      onPress={() => {
        props.onOpen(c.id);
      }}
      style={({ pressed }) => [dmStyles.row, pressed && styles.pressed]}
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
  );
}

export function DmInbox(props: { onOpen: (id: number) => void; onNew: () => void; onBack: () => void }) {
  const inbox = useSyncExternalStore(dms.subscribe, () => dms.state);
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
          <FlatList
            style={styles.grow}
            data={inbox.conversations}
            keyExtractor={(c) => String(c.id)}
            renderItem={({ item }) => <Row conversation={item} onOpen={props.onOpen} />}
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
    <Screen title="Messages">
      {body}
      <Button label="Back" onPress={props.onBack} />
    </Screen>
  );
}
