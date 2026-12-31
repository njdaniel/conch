// One conversation: its messages, the newest at the bottom, and the composer
// (#3332). Opening it opens the session's Conversation, and leaving closes it,
// so a message is marked read only while this screen is up.
import { useEffect, useRef, useState, useSyncExternalStore, type ComponentRef } from 'react';
import { ActivityIndicator, FlatList, Text, TextInput, View } from 'react-native';
import { canRetry, dmWords, peerName, pendingLine, whenOf, type Pending } from '../../logic/dm';
import type { DMConversationV1, DMMessageV1 } from '../../logic/schema/generated';
import { dms } from '../services';
import { Button, Note, Screen, colours, styles } from '../ui/common';
import type { Conversation, ConversationState } from './session';
import { dmStyles } from './styles';

function filesLine(count: number): string {
  return count === 1 ? 'A file is attached. Open Conch in the browser to see it.' : `${count} files are attached. Open Conch in the browser to see them.`;
}

function Message(props: { message: DMMessageV1; author: string }) {
  const m = props.message;
  const when = whenOf(m.created_at, new Date());
  const files = m.file_ids?.length ?? 0;
  const removed = m.removed === true;
  const body = removed ? 'This message was removed by its author.' : m.body;
  const edited = !removed && m.edited_at !== undefined;
  const spoken = [`${props.author}, ${when}`, body, ...(edited ? ['edited'] : []), ...(files > 0 ? [filesLine(files)] : [])].filter((s) => s !== '').join('. ');
  return (
    <View style={dmStyles.message} accessible accessibilityLabel={spoken}>
      <View style={dmStyles.head}>
        <Text style={dmStyles.author}>{props.author}</Text>
        <Text style={styles.small}>{edited ? `${when} (edited)` : when}</Text>
      </View>
      {body === '' ? null : <Text style={[dmStyles.body, removed && dmStyles.removed]}>{body}</Text>}
      {files === 0 ? null : <Text style={styles.small}>{filesLine(files)}</Text>}
    </View>
  );
}

function Unsent(props: { send: Pending; canWrite: boolean; onRetry: () => void; onDiscard: () => void }) {
  const { send } = props;
  const failed = send.status !== 'sending';
  return (
    <View style={dmStyles.message}>
      <Text style={dmStyles.author}>You</Text>
      <Text selectable style={dmStyles.body}>
        {send.body}
      </Text>
      <Text style={failed ? dmStyles.failed : styles.small} accessibilityRole={failed ? 'alert' : 'text'} accessibilityLiveRegion="polite">
        {pendingLine(send)}
      </Text>
      {failed ? (
        <View style={styles.row}>
          {canRetry(send) && props.canWrite ? (
            <View style={styles.grow}>
              <Button label="Try again" onPress={props.onRetry} />
            </View>
          ) : null}
          <View style={styles.grow}>
            <Button label="Discard" onPress={props.onDiscard} />
          </View>
        </View>
      ) : null}
    </View>
  );
}

function Composer(props: { id: number; name: string; onSend: (text: string) => boolean }) {
  const [text, setText] = useState(() => dms.draft(props.id));
  const [focused, setFocused] = useState(false);
  const change = (next: string): void => {
    setText(next);
    dms.setDraft(props.id, next);
  };
  return (
    <View style={dmStyles.composer}>
      <TextInput
        style={[styles.input, dmStyles.composerInput, focused && styles.inputFocused]}
        accessibilityLabel={`Message to ${props.name}`}
        placeholder="Message"
        placeholderTextColor={colours.muted}
        selectionColor={colours.accent}
        cursorColor={colours.accent}
        multiline
        importantForAutofill="no"
        value={text}
        onChangeText={change}
        onFocus={() => setFocused(true)}
        onBlur={() => setFocused(false)}
      />
      <Button
        label="Send"
        kind="primary"
        disabled={text.trim() === ''}
        onPress={() => {
          if (props.onSend(text)) change('');
        }}
      />
    </View>
  );
}

type Item = { readonly key: string; readonly message: DMMessageV1 } | { readonly key: string; readonly send: Pending };

// Messages is the list, drawn upside down: its first item is the newest, and
// offset 0 is the end the newest is at. Someone at that end sees what arrives.
// Someone reading further up is not moved; a button says there is more below.
const atEndWithin = 40;

function Messages(props: { conversation: Conversation; state: ConversationState; name: string }) {
  const { conversation, state, name } = props;
  const list = useRef<ComponentRef<typeof FlatList<Item>>>(null);
  const [atEnd, setAtEnd] = useState(true);
  // The newest message when the end was last in sight.
  const [seen, setSeen] = useState(0);
  const newest = state.messages.at(-1)?.id ?? 0;
  if (atEnd && seen !== newest) setSeen(newest);
  const toEnd = (): void => {
    list.current?.scrollToOffset({ offset: 0, animated: false });
    setAtEnd(true);
  };
  // One's own message is always shown.
  const sends = state.pending.length;
  const had = useRef(sends);
  useEffect(() => {
    if (sends > had.current) toEnd();
    had.current = sends;
  }, [sends]);

  const items: Item[] = [
    ...state.messages.map((message) => ({ key: `m${message.id}`, message })),
    ...state.pending.map((send) => ({ key: `s${send.nonce}`, send })),
  ].reverse();
  if (items.length === 0) {
    return (
      <View style={dmStyles.centre}>
        <Text style={styles.noteText}>No messages yet.</Text>
      </View>
    );
  }
  return (
    <>
      <FlatList
        ref={list}
        style={styles.grow}
        inverted
        data={items}
        keyExtractor={(item) => item.key}
        keyboardShouldPersistTaps="handled"
        {...(atEnd ? {} : { maintainVisibleContentPosition: { minIndexForVisible: 0 } })}
        onScroll={(event) => {
          setAtEnd(event.nativeEvent.contentOffset.y <= atEndWithin);
        }}
        renderItem={({ item }) =>
          'message' in item ? (
            <Message message={item.message} author={item.message.author_id === dms.me ? 'You' : name} />
          ) : (
            <Unsent
              send={item.send}
              canWrite={state.canWrite}
              onRetry={() => {
                conversation.retry(item.send.nonce);
              }}
              onDiscard={() => {
                conversation.discard(item.send.nonce);
              }}
            />
          )
        }
        onEndReachedThreshold={0.5}
        onEndReached={() => {
          if (!state.olderFailed) void conversation.loadOlder();
        }}
        ListFooterComponent={
          state.olderFailed ? (
            <View>
              <Note text="Could not load earlier messages." kind="warn" />
              <Button label="Try again" onPress={() => void conversation.loadOlder()} />
            </View>
          ) : state.hasOlder ? (
            <Text style={[styles.small, dmStyles.empty]}>Loading earlier messages…</Text>
          ) : undefined
        }
      />
      {!atEnd && newest > seen ? <Button label="New messages below" hint="Goes to the newest message" onPress={toEnd} /> : null}
    </>
  );
}

function Shown(props: { conversation: Conversation; onBack: () => void; onCall?: (conversation: DMConversationV1) => void; onSearch?: (conversation: DMConversationV1) => void }) {
  const { conversation } = props;
  const state = useSyncExternalStore(conversation.subscribe, () => conversation.state);
  const inbox = useSyncExternalStore(dms.subscribe, () => dms.state);
  // The inbox knows the name before the conversation is read.
  const info = state.conversation ?? inbox.conversations.find((c) => c.id === conversation.id) ?? null;
  const name = info === null ? 'Messages' : peerName(info);
  const { onCall, onSearch } = props;

  let body;
  if (state.status === 'loading') {
    body = (
      <View style={dmStyles.centre} accessible accessibilityLabel="Loading messages">
        <ActivityIndicator color={colours.text} />
        <Text style={styles.noteText}>Loading messages…</Text>
      </View>
    );
  } else if (state.status === 'failed') {
    body = (
      <View style={styles.grow}>
        <Note text="Could not load this conversation. Conch keeps trying." kind="warn" />
        <Button
          label="Try again"
          onPress={() => {
            conversation.reload();
          }}
        />
      </View>
    );
  } else if (state.status === 'gone') {
    const ended = inbox.status === 'own_sign_in_required' || inbox.status === 'forbidden' || inbox.status === 'unsupported';
    body = (
      <View style={styles.grow}>
        <Note text={ended ? dmWords[inbox.status] : dmWords.gone} kind="warn" />
      </View>
    );
  } else {
    body = (
      <>
        <Note text={inbox.lost ? dmWords.lost : null} kind="warn" />
        <Messages conversation={conversation} state={state} name={name} />
        {state.closed === null ? (
          <Composer id={conversation.id} name={name} onSend={(text) => conversation.send(text)} />
        ) : (
          <Note text={state.closed === 'blocked' ? dmWords.blocked : dmWords.off} kind="warn" />
        )}
      </>
    );
  }
  return (
    <Screen title={name}>
      {info !== null && (onCall !== undefined || onSearch !== undefined) ? (
        <View style={styles.row}>
          {onCall === undefined ? null : (
            <View style={styles.grow}>
              <Button label="Call" onPress={() => onCall(info)} />
            </View>
          )}
          {onSearch === undefined ? null : (
            <View style={styles.grow}>
              <Button label="Search" onPress={() => onSearch(info)} />
            </View>
          )}
        </View>
      ) : null}
      {body}
      <Button label="Back" onPress={props.onBack} />
    </Screen>
  );
}

// onCall and onSearch are later issues': a button is shown only when given.
export function DmConversation(props: { id: number; onBack: () => void; onCall?: (conversation: DMConversationV1) => void; onSearch?: (conversation: DMConversationV1) => void }) {
  const { id, ...rest } = props;
  const [conversation, setConversation] = useState<Conversation | null>(null);
  useEffect(() => {
    const opened = dms.conversation(id);
    setConversation(opened);
    return () => {
      opened.close();
    };
  }, [id]);
  return conversation === null ? <Screen title="Messages">{null}</Screen> : <Shown conversation={conversation} {...rest} />;
}
