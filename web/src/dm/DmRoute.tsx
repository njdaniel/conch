// The route shell for an open conversation, and the typed slot its view fills.
//
// The shell owns what is around the view (a heading to come back from, the
// conversation's key, the draft that outlives it) and nothing in it: the view
// is a DmConversationView, a function of DmConversationViewProps. The default
// slot is the exported transcript, so mounting the shell mounts it; another
// view (a placeholder in a test, a later design) is a different value of the
// same type. The view is keyed by scope and conversation, so another
// conversation, account or server is a new view with nothing carried over.
import { useContext, type ReactNode } from 'react';
import { DMCallControls } from '../calls/PrivateCallControls';
import { DmMissedCalls, useDm } from './DmContext';
import { DmTranscript, DmPeerHeading, type DmConversationViewProps } from './DmTranscript';
import { peerName } from './model';

export type DmConversationView = (props: DmConversationViewProps) => ReactNode;

export const transcriptView: DmConversationView = (props) => <DmTranscript {...props} />;

export function DmRoute({ conversationId, view, onClose, viewing = true, viewerName, viewerAvatar }: {
  readonly conversationId: number;
  readonly view?: DmConversationView;
  readonly onClose?: () => void;
  readonly viewing?: boolean;
  readonly viewerName?: string;
  readonly viewerAvatar?: string | null;
}) {
  const dm = useDm();
  const missed = useContext(DmMissedCalls);
  if (dm === null) return null;
  const { api, scope, me, inbox, drafts, sendsFor } = dm;
  const inboxRow = inbox.state.conversations.find((row) => row.id === conversationId);
  const header: NonNullable<DmConversationViewProps['renderHeader']> = (conversation = inboxRow, search) => (
    <DMCallControls
      conversationId={conversationId}
      peer={conversation === undefined ? undefined : peerName(conversation)}
      enabled={inbox.state.enabled}
      renderHeader={(invite) => (
        <header className="dm-header">
          {onClose === undefined ? null : <button type="button" className="dm-back" data-dm-entry onClick={onClose}>Back</button>}
          {conversation === undefined ? null : <DmPeerHeading conversation={conversation} />}
          {search}
          {invite}
        </header>
      )}
    />
  );
  const draft = drafts.forConversation(conversationId);
  const props: DmConversationViewProps = {
    conversationId,
    ...(inboxRow === undefined ? {} : { inboxRow }),
    api,
    scope,
    viewer: me,
    viewerName,
    viewerAvatar,
    draft: draft.get().text,
    onDraft: (conversation, text) => { drafts.forConversation(conversation).setText(text); },
    draftOwner: draft,
    pendingSends: sendsFor(conversationId),
    onRead: inbox.read,
    enabled: inbox.state.enabled,
    snapshotVersion: inbox.state.snapshotVersion,
    viewing,
    missedCall: missed?.pending.get(conversationId) ?? null,
    onMissedCallRead: missed === null ? undefined : (entry) => { missed.marked(conversationId, entry); },
  };
  return (
    <div className="dm-route" data-conversation={`dm:${String(conversationId)}`} onKeyDown={(event) => {
      if (onClose === undefined || event.key !== 'Escape' || event.defaultPrevented || event.nativeEvent.isComposing) return;
      event.preventDefault();
      onClose();
    }}>
      <div key={`${scope}/${String(conversationId)}`} className="dm-view">
        {view === undefined || view === transcriptView ? transcriptView({ ...props, renderHeader: header }) : <>{header()}{view(props)}</>}
      </div>
    </div>
  );
}
