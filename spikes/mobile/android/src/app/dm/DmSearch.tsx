// Search within the open conversation (#3335), drawn over it: the words, what
// was found, and the way to a hit the conversation has loaded. The rules and
// all it shows are logic/dmSearch.ts's; the words being typed are this
// screen's until they are searched for.
import { useEffect, useRef, useState, type ComponentRef } from 'react';
import { FlatList, Keyboard, Pressable, Text, TextInput, View } from 'react-native';
import { dmWords, whenOf } from '../../logic/dm';
import { canSearch, foundLine, tooLong, tooLongLine, type ConversationSearch, type Hit, type SearchState } from '../../logic/dmSearch';
import { dms } from '../services';
import { Button, Note, Screen, colours, styles } from '../ui/common';
import { dmStyles } from './styles';

function Row(props: { hit: Hit; name: string; onShow: (message: number) => void }) {
  const { message: m, loaded } = props.hit;
  const author = m.author_id === dms.me ? 'You' : props.name;
  const edited = m.edited_at !== undefined;
  const when = whenOf(m.created_at, new Date());
  const files = m.file_ids?.length ?? 0;
  const attached = files === 0 ? null : files === 1 ? 'With 1 attachment.' : `With ${files} attachments.`;
  const spoken = [`${author}, ${when}`, m.body, ...(edited ? ['edited'] : []), ...(attached === null ? [] : [attached])].join('. ');
  const inside = (
    <>
      <View style={dmStyles.head}>
        <Text style={dmStyles.author}>{author}</Text>
        <Text style={styles.small}>{edited ? `${when} (edited)` : when}</Text>
      </View>
      <Text style={dmStyles.body}>{m.body}</Text>
      {attached === null ? null : <Text style={dmStyles.fileLine}>{attached}</Text>}
    </>
  );
  // An older one is all here: the conversation has not loaded that far back.
  if (!loaded) {
    return (
      <View style={dmStyles.hit} accessible accessibilityLabel={spoken}>
        {inside}
      </View>
    );
  }
  return (
    <Pressable
      accessibilityRole="button"
      accessibilityLabel={spoken}
      accessibilityHint="Shows it in the conversation"
      onPress={() => {
        props.onShow(m.id);
      }}
      style={({ pressed }) => [dmStyles.hit, pressed && styles.pressed]}
    >
      {inside}
      <Text style={dmStyles.hitLink}>Show in conversation</Text>
    </Pressable>
  );
}

export function DmSearch(props: { search: ConversationSearch; state: SearchState; name: string; lost: boolean }) {
  const { search, state } = props;
  const [typed, setTyped] = useState(state.query ?? '');
  const [focused, setFocused] = useState(false);
  const run = (words: string): void => {
    if (!canSearch(words)) return;
    Keyboard.dismiss();
    void search.run(words);
  };
  const found = foundLine(state);
  // A page that failed is said where it was asked for, at the end of the list.
  const list = useRef<ComponentRef<typeof FlatList<Hit>>>(null);
  const pageProblem = state.hits.length > 0 ? state.problem : null;
  useEffect(() => {
    if (pageProblem === null) return;
    const timer = setTimeout(() => list.current?.scrollToEnd({ animated: false }), 100);
    return () => {
      clearTimeout(timer);
    };
  }, [pageProblem]);
  return (
    <Screen title="Search this conversation">
      <View style={dmStyles.composer}>
        <TextInput
          style={[styles.input, dmStyles.composerInput, focused && styles.inputFocused]}
          accessibilityLabel="Words to search for"
          placeholder="Words to search for"
          placeholderTextColor={colours.muted}
          selectionColor={colours.accent}
          cursorColor={colours.accent}
          autoFocus={state.query === null}
          autoCapitalize="none"
          autoComplete="off"
          importantForAutofill="no"
          returnKeyType="search"
          value={typed}
          onChangeText={setTyped}
          // The field's own text: typed can be some letters behind it.
          onSubmitEditing={(event) => {
            run(event.nativeEvent.text);
          }}
          onFocus={() => setFocused(true)}
          onBlur={() => setFocused(false)}
        />
        <Button label="Search" kind="primary" disabled={!canSearch(typed)} busy={state.busy === 'first'} onPress={() => run(typed)} />
      </View>
      <Note text={props.lost ? dmWords.lost : null} kind="warn" />
      <Note text={tooLong(typed) ? tooLongLine : pageProblem === null ? state.problem : null} kind="warn" />
      {found === null ? null : (
        <Text style={dmStyles.found} accessibilityLiveRegion="polite">
          {found}
        </Text>
      )}
      <FlatList
        ref={list}
        style={styles.grow}
        keyboardShouldPersistTaps="handled"
        data={state.hits}
        keyExtractor={(hit) => String(hit.message.id)}
        renderItem={({ item }) => (
          <Row
            hit={item}
            name={props.name}
            onShow={(message) => {
              search.show(message);
            }}
          />
        )}
        ListFooterComponent={
          <>
            <Note text={pageProblem} kind="warn" />
            {state.hasMore ? <Button label="More results" busy={state.busy === 'more'} disabled={state.busy !== null} onPress={() => void search.more()} /> : null}
          </>
        }
      />
      <Button
        label="Back"
        spoken="Back to the conversation"
        onPress={() => {
          search.close();
        }}
      />
    </Screen>
  );
}
