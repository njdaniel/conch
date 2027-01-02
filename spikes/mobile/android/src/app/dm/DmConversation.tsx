// One conversation: its messages, the newest at the bottom, and the composer
// (#3332). Opening it opens the session's Conversation, and leaving closes it,
// so a message is marked read only while this screen is up. One's own messages
// can be edited and removed, and pictures sent and seen (#3334). Its search
// (#3335) is drawn over it, so the conversation stays open and where it was.
import { useEffect, useRef, useState, useSyncExternalStore, type ComponentRef, type RefObject } from 'react';
import { AccessibilityInfo, ActivityIndicator, FlatList, Image, Modal, Pressable, ScrollView, Text, TextInput, View } from 'react-native';
import { canRetry, canSave, canSend, dmWords, maxAttached, peerName, pendingLine, uploading, whenOf, type Composing, type Pending } from '../../logic/dm';
import type { DMConversationV1, DMMessageV1 } from '../../logic/schema/generated';
import { dms } from '../services';
import { Button, Note, Screen, colours, styles } from '../ui/common';
import { DmImage } from './DmImage';
import { DmSearch } from './DmSearch';
import type { Conversation, ConversationState } from './session';
import { dmStyles } from './styles';

type Change = NonNullable<ConversationState['change']>['kind'];

// Message is one stored message. One's own has a button beside it for editing
// and removing. TalkBack reads the text as one element and offers the same two
// as actions of it; the button stays outside it, or TalkBack could not reach it.
function Message(props: { message: DMMessageV1; author: string; mine: boolean; canWrite: boolean; conversation: Conversation; pictures: ConversationState['pictures']; target: object | null; focused: RefObject<object | null>; onActions: (message: DMMessageV1) => void }) {
  const { message: m, conversation, target, focused } = props;
  const text = useRef<ComponentRef<typeof View>>(null);
  // The message a search went to is the one TalkBack goes on from, once the
  // list has come to rest. Only once: the row is made anew when it is scrolled
  // back into sight.
  useEffect(() => {
    if (target === null || focused.current === target) return;
    const timer = setTimeout(() => {
      focused.current = target;
      if (text.current !== null) AccessibilityInfo.sendAccessibilityEvent(text.current, 'focus');
    }, 600);
    return () => {
      clearTimeout(timer);
    };
  }, [target, focused]);
  const when = whenOf(m.created_at, new Date());
  const removed = m.removed === true;
  const own = props.mine && !removed;
  const edited = !removed && m.edited_at !== undefined;
  const spoken = [`${props.author}, ${when}`, m.body, ...(edited ? ['edited'] : [])].join('. ');
  const actions: { name: Change; label: string }[] = own ? [...(props.canWrite ? [{ name: 'edit' as const, label: 'Edit' }] : []), { name: 'remove' as const, label: 'Remove' }] : [];
  return (
    <View style={[dmStyles.message, target !== null && dmStyles.target]}>
      <View style={dmStyles.own}>
        <View
          ref={text}
          style={styles.grow}
          accessible
          accessibilityLabel={spoken}
          accessibilityActions={actions}
          onAccessibilityAction={(event) => {
            conversation.begin(event.nativeEvent.actionName as Change, m.id);
          }}
        >
          <View style={dmStyles.head}>
            <Text style={dmStyles.author}>{props.author}</Text>
            <Text style={styles.small}>{edited ? `${when} (edited)` : when}</Text>
          </View>
          <Text style={[dmStyles.body, removed && dmStyles.removed]}>{m.body}</Text>
        </View>
        {own ? (
          <Pressable
            accessibilityRole="button"
            accessibilityLabel={props.canWrite ? 'Edit or remove this message' : 'Remove this message'}
            onPress={() => {
              props.onActions(m);
            }}
            style={({ pressed }) => [dmStyles.actions, pressed && styles.pressed]}
          >
            <Text style={dmStyles.actionsText}>⋮</Text>
          </Pressable>
        ) : null}
      </View>
      {(m.file_ids ?? []).map((file) => (
        <DmImage key={file} conversation={conversation} file={file} picture={props.pictures.get(file)} />
      ))}
    </View>
  );
}

// Actions is what can be done to one's own message: choosing, then the
// question before a removal. An edit is done in the composer (Editor).
function Actions(props: { conversation: Conversation; message: DMMessageV1 | null; canWrite: boolean; change: ConversationState['change']; files: number; onClose: () => void }) {
  const { conversation, message, change, onClose } = props;
  const removing = change?.kind === 'remove';
  if (message === null && !removing) return null;
  const close = (): void => {
    if (removing) conversation.stop();
    onClose();
  };
  return (
    <Modal transparent animationType="none" onRequestClose={close}>
      <View style={dmStyles.veil}>
        <ScrollView style={dmStyles.dialog} contentContainerStyle={dmStyles.dialogInner} accessibilityViewIsModal>
          <Text accessibilityRole="header" style={dmStyles.dialogTitle}>
            {removing ? 'Remove this message?' : 'Your message'}
          </Text>
          <Text style={dmStyles.body} numberOfLines={4}>
            {removing ? change.was : message?.body}
          </Text>
          {removing ? (
            <>
              <Text style={dmStyles.fileLine}>{`It is removed for both of you${props.files === 0 ? '' : ', with what is attached to it'}. This cannot be undone.`}</Text>
              {change.problem === null ? null : (
                <Text style={dmStyles.failed} accessibilityRole="alert" accessibilityLiveRegion="polite">
                  {change.problem}
                </Text>
              )}
              <Button label="Remove" kind="danger" disabled={change.busy} busy={change.busy} onPress={() => void conversation.confirm()} />
              <Button label="Keep" disabled={change.busy} onPress={close} />
            </>
          ) : message === null ? null : (
            <>
              {props.canWrite ? (
                <Button
                  label="Edit"
                  onPress={() => {
                    onClose();
                    conversation.begin('edit', message.id);
                  }}
                />
              ) : null}
              <Button
                label="Remove"
                kind="danger"
                onPress={() => {
                  onClose();
                  conversation.begin('remove', message.id);
                }}
              />
              <Button label="Cancel" onPress={close} />
            </>
          )}
        </ScrollView>
      </View>
    </Modal>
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
      {send.files === undefined ? null : <Text style={dmStyles.fileLine}>{send.files.length === 1 ? 'With 1 picture.' : `With ${send.files.length} pictures.`}</Text>}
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

// Field is the text field of the composer and of the editor.
function Field(props: { label: string; placeholder: string; text: string; onText: (text: string) => void; editable?: boolean; takesFocus?: boolean }) {
  const [focused, setFocused] = useState(false);
  const field = useRef<ComponentRef<typeof TextInput>>(null);
  // The field takes the focus once the dialog that opened it is gone, not
  // with autoFocus: focus taken while the dialog's window is still there is
  // one TalkBack does not follow, and it stays on the message's button.
  const first = props.takesFocus === true;
  useEffect(() => {
    if (!first) return;
    const timer = setTimeout(() => field.current?.focus(), 600);
    return () => {
      clearTimeout(timer);
    };
  }, [first]);
  return (
    <TextInput
      ref={field}
      style={[styles.input, dmStyles.composerInput, focused && styles.inputFocused]}
      accessibilityLabel={props.label}
      placeholder={props.placeholder}
      placeholderTextColor={colours.muted}
      selectionColor={colours.accent}
      cursorColor={colours.accent}
      multiline
      importantForAutofill="no"
      value={props.text}
      editable={props.editable ?? true}
      onChangeText={props.onText}
      onFocus={() => setFocused(true)}
      onBlur={() => setFocused(false)}
    />
  );
}

// Attached is what goes with the message being written.
function Attached(props: { id: number; composing: Composing }) {
  const { attached, problem, location } = props.composing;
  return (
    <>
      {attached.length === 0 ? null : (
        <ScrollView style={dmStyles.attachments} keyboardShouldPersistTaps="handled">
          {attached.map((a) => (
            <View key={a.key} style={dmStyles.attachment}>
              {a.preview === undefined ? <View style={dmStyles.thumb} /> : <Image source={{ uri: a.preview.uri }} style={dmStyles.thumb} fadeDuration={0} accessible={false} />}
              <View style={styles.grow} accessible accessibilityLabel={a.file === undefined ? `Uploading ${a.name}` : `Attached ${a.name}`} accessibilityLiveRegion="polite">
                <Text style={styles.noteText} numberOfLines={2}>
                  {a.name}
                </Text>
                <Text style={styles.small}>{a.file === undefined ? 'Uploading…' : 'Ready to send'}</Text>
              </View>
              <Pressable
                accessibilityRole="button"
                accessibilityLabel={`Take off ${a.name}`}
                onPress={() => {
                  dms.detach(props.id, a.key);
                }}
                style={({ pressed }) => [dmStyles.actions, pressed && styles.pressed]}
              >
                <Text style={dmStyles.actionsText}>✕</Text>
              </Pressable>
            </View>
          ))}
        </ScrollView>
      )}
      {location ? (
        <Text style={dmStyles.fileLine} accessibilityLiveRegion="polite">
          {dmWords.location}
        </Text>
      ) : null}
      {problem === null ? null : (
        <Text style={dmStyles.failed} accessibilityRole="alert" accessibilityLiveRegion="polite">
          {problem}
        </Text>
      )}
    </>
  );
}

function Composer(props: { id: number; name: string; composing: Composing; onSend: (text: string) => boolean }) {
  const { id, composing } = props;
  const [text, setText] = useState(() => dms.draft(id));
  const change = (next: string): void => {
    setText(next);
    dms.setDraft(id, next);
  };
  const full = composing.attached.length >= maxAttached;
  const off = full || composing.choosing || uploading(composing);
  return (
    <>
      <Attached id={id} composing={composing} />
      <View style={dmStyles.composer}>
        <Pressable
          accessibilityRole="button"
          accessibilityLabel={composing.choosing ? 'Reading the picture' : 'Add a picture'}
          accessibilityHint={full ? `A message can have ${maxAttached} pictures` : undefined}
          accessibilityState={{ disabled: off, busy: composing.choosing }}
          disabled={off}
          onPress={() => void dms.attach(id)}
          style={({ pressed }) => [styles.button, dmStyles.add, off && !composing.choosing && styles.disabled, pressed && styles.pressed]}
        >
          {composing.choosing ? <ActivityIndicator size="small" color={colours.text} /> : <Text style={styles.buttonText}>＋</Text>}
        </Pressable>
        <Field label={`Message to ${props.name}`} placeholder="Message" text={text} onText={change} />
        <Button
          label="Send"
          kind="primary"
          disabled={!canSend(text, composing)}
          onPress={() => {
            if (props.onSend(text)) change('');
          }}
        />
      </View>
    </>
  );
}

// Editor takes the composer's place while one's own message is edited. The
// draft and its pictures wait behind it.
function Editor(props: { conversation: Conversation; change: NonNullable<ConversationState['change']> }) {
  const { conversation, change } = props;
  // An edit whose message is found again by scrolling up does not bring up the
  // keyboard.
  const [waited] = useState(change.away !== null);
  const problem =
    change.problem === null ? null : (
      <Text style={dmStyles.failed} accessibilityRole="alert" accessibilityLiveRegion="polite">
        {change.problem}
      </Text>
    );
  if (change.away !== null) {
    return (
      <View>
        <Text accessibilityRole="header" style={styles.label}>
          Your unsaved edit
        </Text>
        <ScrollView style={dmStyles.newer}>
          <Text selectable style={dmStyles.body}>
            {change.text}
          </Text>
        </ScrollView>
        <Text style={dmStyles.failed} accessibilityRole="alert" accessibilityLiveRegion="polite">
          {change.away === 'removed' ? dmWords.editRemoved : dmWords.editUnloaded}
        </Text>
        {problem}
        <Button
          label="Discard edit"
          onPress={() => {
            conversation.stop();
          }}
        />
      </View>
    );
  }
  return (
    <View>
      <Text accessibilityRole="header" style={styles.label}>
        Editing your message
      </Text>
      <View style={dmStyles.composer}>
        <Field
          label="Your message"
          placeholder="Your message"
          text={change.text}
          editable={!change.busy}
          takesFocus={!waited}
          onText={(text) => {
            conversation.type(text);
          }}
        />
      </View>
      {change.changed ? (
        <>
          <Text style={dmStyles.failed} accessibilityRole="alert" accessibilityLiveRegion="polite">
            {dmWords.changed}
          </Text>
          <Text style={dmStyles.fileLine}>Newer message text</Text>
          <ScrollView style={dmStyles.newer}>
            <Text selectable style={dmStyles.body}>
              {change.was}
            </Text>
          </ScrollView>
        </>
      ) : null}
      {problem}
      <View style={styles.row}>
        <View style={styles.grow}>
          <Button
            label="Cancel"
            hint="Leaves the message as it is"
            disabled={change.busy}
            onPress={() => {
              conversation.stop();
            }}
          />
        </View>
        <View style={styles.grow}>
          <Button label="Save" kind="primary" disabled={!canSave(change)} busy={change.busy} onPress={() => void conversation.confirm()} />
        </View>
      </View>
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
  // One's own message whose actions are up.
  const [chosen, setChosen] = useState<number | null>(null);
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
  // A hit of the search is brought into sight. Rows are measured only when
  // they are drawn, so a far one takes some steps, each drawing more of them;
  // once it is there, the rows around it can still move it, so it is put in
  // place again. A finger on the list ends it.
  const { target } = state.search;
  const now = useRef(items);
  now.current = items;
  const focused = useRef<object | null>(null);
  const missed = useRef(false);
  const going = useRef<ReturnType<typeof setTimeout>>(undefined);
  useEffect(() => {
    if (target === null) return;
    let placed = 0;
    let steps = 0;
    const step = (): void => {
      const index = now.current.findIndex((item) => item.key === `m${target.id}`);
      if (index < 0) return;
      missed.current = false;
      list.current?.scrollToIndex({ index, viewPosition: 0.5, animated: false });
      if (!missed.current) placed++;
      if (placed < 3 && ++steps < 200) going.current = setTimeout(step, missed.current ? 50 : 250);
    };
    step();
    return () => {
      clearTimeout(going.current);
    };
  }, [target]);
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
        // A message can have ten pictures, each some megabytes when drawn: few
        // rows beyond the screen, two screens either way.
        initialNumToRender={4}
        maxToRenderPerBatch={4}
        windowSize={5}
        keyExtractor={(item) => item.key}
        keyboardShouldPersistTaps="handled"
        {...(atEnd ? {} : { maintainVisibleContentPosition: { minIndexForVisible: 0 } })}
        onScroll={(event) => {
          setAtEnd(event.nativeEvent.contentOffset.y <= atEndWithin);
        }}
        renderItem={({ item }) =>
          'message' in item ? (
            <Message
              message={item.message}
              author={item.message.author_id === dms.me ? 'You' : name}
              mine={item.message.author_id === dms.me}
              canWrite={state.canWrite}
              conversation={conversation}
              pictures={state.pictures}
              target={target?.id === item.message.id ? target : null}
              focused={focused}
              onActions={(message) => {
                setChosen(message.id);
              }}
            />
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
        onScrollToIndexFailed={({ index, averageItemLength }) => {
          missed.current = true;
          list.current?.scrollToOffset({ offset: index * averageItemLength, animated: false });
        }}
        onScrollBeginDrag={() => {
          clearTimeout(going.current);
        }}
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
      <Actions
        conversation={conversation}
        message={state.messages.find((m) => m.id === chosen && m.removed !== true) ?? null}
        canWrite={state.canWrite}
        change={state.change}
        files={state.messages.find((m) => m.id === state.change?.message)?.file_ids?.length ?? 0}
        onClose={() => {
          setChosen(null);
        }}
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
        {state.change?.kind === 'edit' ? (
          <Editor key={state.change.message} conversation={conversation} change={state.change} />
        ) : state.closed === null ? (
          <Composer id={conversation.id} name={name} composing={state.composing} onSend={(text) => conversation.send(text)} />
        ) : (
          <Note text={state.closed === 'blocked' ? dmWords.blocked : dmWords.off} kind="warn" />
        )}
      </>
    );
  }
  const searching = state.search.open;
  const canSearch = onSearch !== undefined && state.status === 'ready';
  const screen = (
    <Screen title={name}>
      {info !== null && (onCall !== undefined || canSearch) ? (
        <View style={styles.row}>
          {onCall === undefined ? null : (
            <View style={styles.grow}>
              <Button label="Call" onPress={() => onCall(info)} />
            </View>
          )}
          {!canSearch ? null : (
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
  return (
    <View style={styles.grow}>
      <View style={styles.grow} importantForAccessibility={searching ? 'no-hide-descendants' : 'auto'}>
        {screen}
      </View>
      {searching ? (
        <View style={dmStyles.over}>
          <DmSearch search={conversation.search} state={state.search} name={name} lost={inbox.lost} />
        </View>
      ) : null}
    </View>
  );
}

// A button is shown only when its handler is given: onCall is a later issue's,
// and onSearch depends on the server (DmScreens.tsx).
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
