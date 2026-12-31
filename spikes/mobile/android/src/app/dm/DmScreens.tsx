// Direct messages (#3332): the inbox, one conversation, and choosing a person.
// A state switch of its own, so that App.tsx knows one screen kind. The data is
// the session's (session.ts); nothing here keeps any.
import { useEffect, useState, useSyncExternalStore } from 'react';
import { BackHandler } from 'react-native';
import type { DMConversationV1 } from '../../logic/schema/generated';
import { dms } from '../services';
import { DmConversation } from './DmConversation';
import { DmInbox } from './DmInbox';
import { PeoplePicker } from './PeoplePicker';

const openSearch = (): void => {
  dms.openSearch();
};

type At = { kind: 'inbox' } | { kind: 'conversation'; id: number } | { kind: 'people' };

// onCall is the calls issue's: without it no call button is shown.
export function DmScreens(props: { onBack: () => void; onCall?: (conversation: DMConversationV1) => void }) {
  const [at, setAt] = useState<At>({ kind: 'inbox' });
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
      return <DmConversation key={at.id} id={at.id} onBack={toInbox} {...(props.onCall === undefined ? {} : { onCall: props.onCall })} {...(canSearch ? { onSearch: openSearch } : {})} />;
    case 'people':
      return <PeoplePicker onOpened={open} onBack={toInbox} />;
  }
}
