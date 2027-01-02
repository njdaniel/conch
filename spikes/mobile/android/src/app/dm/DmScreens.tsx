// Direct messages (#3332): the inbox, one conversation, and choosing a person.
// A state switch of its own, so that App.tsx knows one screen kind. The data is
// the session's (session.ts); nothing here keeps any.
import { useEffect, useRef, useState, useSyncExternalStore } from 'react';
import { BackHandler } from 'react-native';
import type { DMConversationV1 } from '../../logic/schema/generated';
import { dms } from '../services';
import { DmConversation } from './DmConversation';
import { DmInbox } from './DmInbox';
import { PeoplePicker } from './PeoplePicker';

const openSearch = (): void => {
  dms.openSearch();
};

// again counts how often a conversation that had gone was asked for, so that it
// is made anew.
type At = { kind: 'inbox' } | { kind: 'conversation'; id: number; again?: number } | { kind: 'people' };

// onCall is the calls issue's: without it no call button is shown. open is the
// conversation a notification asked for (#3338), a new object for each tap.
export function DmScreens(props: { onBack: () => void; open?: { readonly id: number }; onCall?: (conversation: DMConversationV1) => void }) {
  const { open: asked } = props;
  const [at, setAt] = useState<At>(asked === undefined ? { kind: 'inbox' } : { kind: 'conversation', id: asked.id });
  const followed = useRef(asked);
  // The conversation that is up already stays as it is, with what is being
  // written there. Another one keeps its unsent text and its open edit
  // (session.ts), so the tap can lead away from it.
  useEffect(() => {
    if (asked === undefined || followed.current === asked) return;
    followed.current = asked;
    if (!dms.show(asked.id)) setAt((now) => ({ kind: 'conversation', id: asked.id, again: now.kind === 'conversation' ? (now.again ?? 0) + 1 : 0 }));
  }, [asked]);
  // A server without the search route gets no button for it (#3335).
  const canSearch = useSyncExternalStore(dms.subscribe, () => dms.canSearch);

  useEffect(() => dms.screenShown(), []);

  const { onBack } = props;
  useEffect(() => {
    const sub = BackHandler.addEventListener('hardwareBackPress', () => {
      if (at.kind === 'inbox') onBack();
      else if (!dms.closeSearch()) setAt({ kind: 'inbox' });
      return true;
    });
    return () => {
      sub.remove();
    };
  }, [at, onBack]);

  const open = (id: number): void => {
    setAt({ kind: 'conversation', id });
  };
  const toInbox = (): void => {
    setAt({ kind: 'inbox' });
  };
  switch (at.kind) {
    case 'inbox':
      return <DmInbox onOpen={open} onNew={() => setAt({ kind: 'people' })} onBack={onBack} />;
    case 'conversation':
      return <DmConversation key={`${at.id} ${at.again ?? 0}`} id={at.id} onBack={toInbox} {...(props.onCall === undefined ? {} : { onCall: props.onCall })} {...(canSearch ? { onSearch: openSearch } : {})} />;
    case 'people':
      return <PeoplePicker onOpened={open} onBack={toInbox} />;
  }
}
