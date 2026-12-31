// Direct messages (#3332): the inbox, one conversation, and choosing a person.
// A state switch of its own, so that App.tsx knows one screen kind. The data is
// the session's (session.ts); nothing here keeps any.
import { useEffect, useState } from 'react';
import { BackHandler } from 'react-native';
import type { DMConversationV1 } from '../../logic/schema/generated';
import { dms } from '../services';
import { DmConversation } from './DmConversation';
import { DmInbox } from './DmInbox';
import { PeoplePicker } from './PeoplePicker';

type At = { kind: 'inbox' } | { kind: 'conversation'; id: number } | { kind: 'people' };

// onCall is the calls issue's: without it no call button is shown.
export function DmScreens(props: { onBack: () => void; onCall?: (conversation: DMConversationV1) => void }) {
  const [at, setAt] = useState<At>({ kind: 'inbox' });

  useEffect(() => dms.screenShown(), []);

  const { onBack } = props;
  useEffect(() => {
    const sub = BackHandler.addEventListener('hardwareBackPress', () => {
      if (at.kind === 'inbox') onBack();
      else setAt({ kind: 'inbox' });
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
      return <DmConversation key={at.id} id={at.id} onBack={toInbox} {...(props.onCall === undefined ? {} : { onCall: props.onCall })} />;
    case 'people':
      return <PeoplePicker onOpened={open} onBack={toInbox} />;
  }
}
