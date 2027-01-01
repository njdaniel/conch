import { useCallback, useEffect, useState, useSyncExternalStore } from 'react';
import { FlatList, Pressable, Text, View } from 'react-native';
import type { ChannelV0 } from '../../logic/schema/generated';
import { developmentNotice } from '../../logic/development';
import { client, dms, principal } from '../services';
import { push } from '../push';
import { Button, Note, Screen, colours, styles } from './common';

// notice is a line from a notification tap (#2866): a channel no longer
// reachable, or a direct message, which is read under Messages.
export function Channels(props: { onOpen: (channel: string) => void; onMessages: () => void; onDiagnostics: () => void; onNotifications: () => void; onSignOut: () => void; notice?: string | null }) {
  const [channels, setChannels] = useState<readonly ChannelV0[]>([]);
  const [problem, setProblem] = useState<string | null>(null);

  const { unread } = useSyncExternalStore(dms.subscribe, () => dms.state);

  const load = useCallback(async () => {
    const result = await client.channels();
    if (result.ok) {
      setChannels(result.value.channels.filter((c) => c.archived_at === undefined));
      setProblem(null);
      // Notifications of channels no longer listed are withdrawn (#2866).
      const me = principal();
      if (me.id > 0) {
        void push
          .reconcile(
            client.server,
            me.id,
            result.value.channels.map((c) => c.id),
          )
          .catch(() => undefined);
      }
    } else if (result.failure !== 'unauthorized') {
      setProblem('Could not load the channels.');
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  return (
    <Screen title="Channels" right={<Text style={styles.small}>{principal().name}</Text>}>
      <Button label={unread === 0 ? 'Messages' : `Messages, ${unread} unread`} hint="Opens your direct messages" onPress={props.onMessages} />
      <FlatList
        data={channels}
        keyExtractor={(c) => String(c.id)}
        renderItem={({ item }) => (
          <Pressable
            accessibilityRole="button"
            accessibilityLabel={`Open ${item.name}`}
            onPress={() => {
              props.onOpen(item.name);
            }}
            style={{ minHeight: 48, justifyContent: 'center', borderBottomWidth: 1, borderBottomColor: colours.border }}
          >
            <Text style={{ fontSize: 17, color: colours.text }}>{'# ' + item.name}</Text>
          </Pressable>
        )}
        ListEmptyComponent={<Text style={styles.small}>No channels.</Text>}
      />
      <Note text={props.notice ?? null} kind="warn" />
      <Note text={developmentNotice(client.server, 'channels')} kind="warn" />
      <Note text={problem} kind="warn" />
      <View style={styles.row}>
        <View style={styles.grow}>
          <Button label="Refresh" onPress={() => void load()} />
        </View>
        <View style={styles.grow}>
          <Button label="Diagnostics" onPress={props.onDiagnostics} />
        </View>
      </View>
      <Button label="Notifications" onPress={props.onNotifications} />
      <Button label="Sign out" onPress={props.onSignOut} />
    </Screen>
  );
}
