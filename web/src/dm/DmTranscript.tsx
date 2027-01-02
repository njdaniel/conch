// The DM transcript: one conversation, by id, as a view of its own. It takes
// everything from props (the API, the scope, the viewer), so the inbox route
// mounts it and a test mounts it alone against fixtures.
//
// Shown: the other person's name (kept for old messages when they and the
// viewer stop sharing a channel: the name is the conversation's, not looked up
// in the directory), history oldest first with "Load earlier", sends with
// Retry, the author's own edit and removal, the removal tombstone (the
// server's copy, so it is the same after a reconnect), read marks, and the
// access the viewer has now. No reactions, threads, mentions or typed
// payloads: a DM has none. Where the server translates, the other person's
// messages have a menu with the translation items and Copy (issue #2838).
import { memo, useCallback, useEffect, useId, useLayoutEffect, useRef, useState, useSyncExternalStore, type KeyboardEvent, type ReactNode, type RefObject, type SyntheticEvent } from 'react';
import { useBlocksContext } from '../blocks';
import { useComposerFiles } from '../Composer';
import { MessageLine } from '../Conversation';
import { EditConflictNotice, editPausedText, editWaitsText, revealEditor, useEditConflict } from '../EditConflict';
import { deferEditAction, EditSaveWait, useEditPosition, type EditHandoff } from '../MessageEdit';
import { Glyph } from '../Icons';
import { Face, usePicture } from '../pictures';
import { ActionsMenu, useOpeners, type MenuItem } from '../MessageMenu';
import { formatSize } from '../fileSize';
import { notSentLine } from '../lostFiles';
import type { DMConversationV1, DMFileV1, DMMessageV1, DMReadStateV1 } from '../schema/generated';
import { dateTimeOf, timeOf, useTimeZone } from '../time';
import { useTranslationClient, useTranslationOffered } from '../translation/context';
import { TranslationNotes } from '../translation/ConversationNotes';
import { useMessageTranslation } from '../translation/MessageTranslation';
import { useCopy } from '../useCopy';
import { useFeedVisibility } from '../useReadState';
import { isDmOperationServed, type DmApi, type DmFailure } from './api';
import { DmComposer } from './DmComposer';
import { dmDraft, unnamedFile, type DmDraft, type DmEditDraft } from './drafts';
import { canRetrySend, canUploadAgain, cannotMessage, fileNotAttachable, filesToUpload, noAccess, peerName, removedBody, withNameOf, type Pending, type PendingSends } from './model';
import { useDmTranscript } from './useDmTranscript';
import { JumpToLatest } from '../toLatest';
import { transcriptRows, useTranscriptPlace } from './useTranscriptPlace';

export interface DmConversationViewProps {
  readonly conversationId: number;
  // The same conversation in the inbox, which is read again when the peer's
  // name changes. This view reads its own once, as it opens (issue #3816).
  readonly inboxRow?: DMConversationV1;
  readonly api: DmApi;
  // Whose ids and drafts these are: an origin and an account. A change of it
  // empties the view.
  readonly scope: string;
  readonly viewer: number;
  // The viewer's own name and picture (sha-256), for their messages. Without
  // them a message of theirs is authored "You".
  readonly viewerName?: string;
  readonly viewerAvatar?: string | null;
  readonly draft: string;
  readonly onDraft: (conversation: number, text: string) => void;
  readonly draftOwner?: DmDraft;
  readonly pendingSends?: PendingSends;
  readonly onRead?: (state: DMReadStateV1) => void;
  readonly enabled?: boolean;
  readonly snapshotVersion?: number;
  readonly viewing?: boolean;
  // The conversation's pending missed-call entry, if any (issue #2881), and
  // where to say that a read mark has ended it.
  readonly missedCall?: string | null;
  readonly onMissedCallRead?: (entry: string) => void;
  readonly renderHeader?: (conversation?: DMConversationV1, search?: ReactNode) => ReactNode;
}

export function DmPeerHeading({ conversation }: { readonly conversation: DMConversationV1 }) {
  const peer = peerName(conversation);
  return <><Face id={conversation.peer_id} name={peer} /><h2 title={peer}>{peer}</h2></>;
}

const failureLine = (failure: DmFailure): string => (failure === 'unavailable' ? cannotMessage : failure === 'rate_limited' ? 'You are sending too fast. Wait a moment.' : 'The server refused that. Try again.');

function EditSaveFailure({ failure }: { readonly failure: DmFailure | null }) {
  if (failure === null) return null;
  const line = failure === 'network' ? 'Could not confirm the save. Your edit is kept.'
    : failure === 'dms_off' ? 'The edit was not saved because direct messages were off.'
      : failureLine(failure);
  return <p role="alert" className="hint">{line}</p>;
}

interface DiscardPrompt {
  readonly onDiscard: () => void;
  readonly onKeep: () => void;
}

function AskToDiscard({ onDiscard, onKeep }: DiscardPrompt) {
  const discard = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => { discard.current?.focus(); }, []);
  return (
    <div role="alertdialog" aria-label="Discard your edit?" className="edit-discard" onKeyDown={(event) => {
      if (event.key !== 'Escape' || event.nativeEvent.isComposing) return;
      event.preventDefault();
      event.stopPropagation();
      onKeep();
    }}>
      <p>Discard your edit?</p>
      <button ref={discard} type="button" onClick={onDiscard}>Discard</button>{' '}
      <button type="button" onClick={onKeep}>Keep editing</button>
    </div>
  );
}

function FileChip({ api, conversation, id }: { readonly api: DmApi; readonly conversation: number; readonly id: number }) {
  const [file, setFile] = useState<DMFileV1 | 'unavailable' | null>(null);
  const [problem, setProblem] = useState('');
  useEffect(() => {
    let current = true;
    setFile(null);
    void api.fileMeta(conversation, id).then((r) => {
      if (current) setFile(r.ok ? r.value : 'unavailable');
    });
    return () => {
      current = false;
    };
  }, [api, conversation, id]);
  if (file === null) return <span className="hint">Loading file…</span>;
  if (file === 'unavailable') return <span className="hint">File unavailable</span>;
  const held = file;
  async function save(button: HTMLButtonElement) {
    setProblem('');
    if (api.saveFile !== undefined) {
      const result = await api.saveFile(conversation, id);
      if (button.isConnected && !result.ok) setProblem('Could not download the file.');
      return;
    }
    // In the browser, download the bytes as the server sent them.
    const result = await api.fileBytes(conversation, id);
    if (!button.isConnected) return;
    if (!result.ok) {
      setProblem('Could not download the file.');
      return;
    }
    const url = URL.createObjectURL(result.value);
    const link = document.createElement('a');
    link.href = url;
    link.download = held.filename;
    link.click();
    URL.revokeObjectURL(url);
  }
  return (
    <span className="dm-file">
      <button type="button" aria-label={`Download ${held.filename}`} onClick={(event) => void save(event.currentTarget)}>
        {held.filename}
      </button>{' '}
      <span className="hint">{formatSize(held.size)}</span>
      {problem === '' ? null : <span role="alert" className="hint"> {problem}</span>}
    </span>
  );
}

function MessageRow({ message, viewer, author, avatar, api, conversation, canWrite, draft, edit, discard, waits, focusEditor, editPaused, translates, log, onStartEdit, onEdit, onRemove }: {
  readonly message: DMMessageV1;
  readonly viewer: number;
  readonly author: string;
  readonly avatar?: string | null;
  readonly api: DmApi;
  readonly conversation: number;
  readonly canWrite: boolean;
  readonly draft: DmDraft;
  readonly edit: DmEditDraft | null;
  readonly discard?: DiscardPrompt;
  // Edit was chosen here while another message's edit is being saved.
  readonly waits: boolean;
  readonly focusEditor: RefObject<number | null>;
  readonly editPaused: string | undefined;
  // False while direct messages are off: the server translates none then.
  readonly translates: boolean;
  readonly log: RefObject<HTMLDivElement | null>;
  readonly onStartEdit: (id: number) => void;
  readonly onEdit: (id: number, body: string) => Promise<DmFailure | null>;
  readonly onRemove: (id: number) => Promise<DmFailure | null>;
}) {
  useTimeZone();
  const [removing, setRemoving] = useState(false);
  const [removeProblem, setRemoveProblem] = useState('');
  const [removeBusy, setRemoveBusy] = useState(false);
  const [menuAccess, setMenuAccess] = useState<boolean | null>(null);
  const mine = message.author_id === viewer;
  const removed = message.removed === true;
  const canDownload = isDmOperationServed('dmFileMeta') && isDmOperationServed('dmFileBytes');
  const when = timeOf(message.created_at);
  const row = useRef<HTMLLIElement>(null);
  const more = useRef<HTMLButtonElement>(null);
  const editor = useRef<HTMLTextAreaElement>(null);
  const form = useRef<HTMLFormElement>(null);
  const pause = useId();
  const conflict = useEditConflict(edit?.original ?? message.body, message.body, edit?.lastSent ?? null, (body) => {
    if (edit !== null && !edit.saving) draft.setEdit(edit, { ...edit, original: body, lastSent: null });
  }, editor);
  useLayoutEffect(() => {
    if (conflict.warning !== null) revealEditor(form.current, conflict.warning);
  }, [conflict.warning]);
  const keepButton = useRef<HTMLButtonElement>(null);
  const resumeEditorFocus = useRef(false);
  const restore = useRef(false);
  const lastFocus = useRef<HTMLElement | null>(null);
  // An edit under way when writing stops (direct messages turned off, the
  // other person out of reach) is put away, not ended: it comes back with what
  // was typed if writing does. What stopped it is the conversation's to say.
  const shownMode = removed ? 'view' : edit !== null && canWrite ? 'edit' : removing ? 'remove' : 'view';
  const who = mine ? `your message from ${when}` : `${author}'s message from ${when}`;
  const translation = useMessageTranslation({ message, place: { kind: 'dm', conversationId: conversation }, viewer, who, row, offered: !mine && translates });
  const copied = useCopy(removed, more);
  const chatMenu = useTranslationOffered();
  const translatable = translation.items.length > 0;
  const hasActions = (mine || translatable) && !removed && shownMode === 'view';
  const menuOpen = hasActions && menuAccess === canWrite;
  const setMenuOpen = (open: boolean) => { setMenuAccess(open ? canWrite : null); };
  // An access change dismisses the old action list. A fresh menu can still
  // offer Remove when editing is unavailable.
  if (menuAccess !== null && (removed || menuAccess !== canWrite)) setMenuAccess(null);
  const items: MenuItem[] = [];
  if (hasActions && mine) {
    if (canWrite) items.push({ key: 'edit', label: 'Edit', onSelect: () => { onStartEdit(message.id); } });
    items.push({ key: 'remove', label: 'Remove', onSelect: () => { setRemoving(true); } });
  } else if (hasActions) {
    // As in a channel, a translation item hands focus back to the button.
    items.push(...translation.items.map((item) => ({ ...item, onSelect: () => { more.current?.focus(); item.onSelect(); } })));
    // Copy text copies what is shown: the translation while it is shown.
    items.push({ key: 'copy-text', label: 'Copy text', onSelect: () => { copied.copy(translation.shownText ?? message.body, 'Text copied.'); } });
    if (translation.shownText !== null) items.push({ key: 'copy-original', label: 'Copy original', onSelect: () => { copied.copy(message.body, 'Original copied.'); } });
  }
  const openers = useOpeners(hasActions, () => { setMenuOpen(true); }, { skip: 'button' });

  useLayoutEffect(() => {
    if (row.current?.closest('[inert]') !== null) return;
    // A focused action or editor may have been removed in this commit.
    if (lastFocus.current?.isConnected === false && document.activeElement === document.body) {
      if (!canWrite && !removed && edit !== null) resumeEditorFocus.current = true;
      (more.current ?? row.current).focus({ preventScroll: true });
    }
  }, [canWrite, removed, translatable]);

  useLayoutEffect(() => {
    if (row.current?.closest('[inert]') !== null) return;
    if (shownMode === 'edit') {
      // A newly opened conversation leaves focus where it is. A pause in this
      // view can give focus back to the editor if the reader hasn't moved on.
      const active = document.activeElement;
      if (focusEditor.current === message.id) {
        focusEditor.current = null;
        editor.current?.focus();
      } else if (resumeEditorFocus.current && (active === document.body || row.current.contains(active))) {
        editor.current?.focus({ preventScroll: true });
      }
      resumeEditorFocus.current = false;
    } else if (shownMode === 'remove') keepButton.current?.focus();
    else if (restore.current) {
      (more.current ?? row.current).focus();
      restore.current = false;
    }
    if (lastFocus.current?.isConnected === false) lastFocus.current = null;
  }, [focusEditor, menuOpen, message.id, shownMode]);

  function focusBack() {
    const active = document.activeElement;
    if (row.current !== null && (active === document.body || row.current.contains(active))) {
      restore.current = true;
    }
  }

  function end() {
    focusBack();
    if (edit !== null) draft.setEdit(edit, null);
    setRemoving(false);
    setRemoveProblem('');
  }

  function cancelOnEscape(event: KeyboardEvent) {
    if (event.key !== 'Escape' || event.nativeEvent.isComposing) return;
    event.preventDefault();
    end();
  }

  const { start: trackSave } = useEditPosition();
  async function save(event: SyntheticEvent) {
    event.preventDefault();
    if (edit === null || draft.getEdit() !== edit || editPaused !== undefined || edit.saving || edit.text.trim() === '' || edit.text === message.body) return;
    if (conflict.warnBeforeSave()) {
      if (edit.failure !== null) draft.setEdit(edit, { ...edit, failure: null });
      return;
    }
    const saving = { ...edit, lastSent: edit.text, saving: true, failure: null };
    const checkPosition = trackSave(form.current);
    draft.setEdit(edit, saving);
    const failure = await onEdit(message.id, edit.text);
    const moved = checkPosition();
    if (draft.getEdit() !== saving) return;
    if (failure === null) {
      if (!moved) focusBack();
      draft.setEdit(saving, null);
    } else {
      draft.setEdit(saving, { ...saving, saving: false, failure });
    }
  }
  async function confirm() {
    setRemoveBusy(true);
    const failure = await onRemove(message.id);
    setRemoveBusy(false);
    if (failure === null) end();
    else setRemoveProblem(failureLine(failure));
  }

  return (
    <li ref={row} tabIndex={-1} className={`message dm-message${removed ? ' removed' : ''}${mine ? ' mine' : ''}${hasActions ? ' has-actions' : ''}`} data-message={`dm:${String(conversation)}:${String(message.id)}`} {...openers}
      onFocus={(event) => { lastFocus.current = event.target; }}
      onBlur={(event) => {
        if (event.relatedTarget !== null && !event.currentTarget.contains(event.relatedTarget)) lastFocus.current = null;
      }}>
      <MessageLine at={message.created_at} author={author} authorId={message.author_id} avatar={avatar} viewer={viewer} interactive={false}>
        {message.edited_at === undefined || removed ? null : <span className="hint"> (edited)</span>}
        {shownMode === 'edit' && edit !== null ? (
          <form ref={form} className="message-editor" onSubmit={(event) => void save(event)} onKeyDown={cancelOnEscape}>
            <label>
              Edit message
              <textarea
                ref={editor}
                rows={2}
                readOnly={edit.saving}
                value={edit.text}
                onChange={(event) => { draft.setEdit(edit, { ...edit, text: event.target.value, failure: null }); }}
              />
            </label>
            <EditSaveFailure failure={edit.failure} />
            {discard === undefined ? null : <AskToDiscard {...discard} onKeep={() => {
              discard.onKeep();
              editor.current?.focus();
            }} />}
            {editPaused === undefined ? null : <p id={pause} role="status" className="hint">{editPaused}</p>}
            <EditConflictNotice body={conflict.warning} />
            <div className="editor-actions">
              <button type="submit"
                disabled={editPaused === undefined && (edit.saving || edit.text.trim() === '' || edit.text === message.body)}
                aria-disabled={editPaused === undefined ? undefined : true}
                aria-describedby={editPaused === undefined ? undefined : pause}
                onKeyDown={conflict.guardSaveKey}
              >Save</button>
              <button type="button" onClick={end}>Cancel</button>
            </div>
          </form>
        ) : translation.body !== null ? <div className="dm-body">{translation.body}</div> : (
          <p className="dm-body" {...(translation.originalLang === undefined ? {} : { lang: translation.originalLang, dir: 'auto' })}>{removed ? <em>{message.body}</em> : message.body}</p>
        )}
        {translation.indicator}
        {!removed && canDownload ? (message.file_ids ?? []).map((id) => <FileChip key={id} api={api} conversation={conversation} id={id} />) : null}
      </MessageLine>
      {/* A copy's outcome shows; a translation's is for a screen reader
          only, so the row's height never changes for it (design §6.4). */}
      {copied.notice === '' && translation.announcement === '' ? null : <p role="status" className={copied.notice === '' ? 'vh' : 'hint'}>{copied.notice === '' ? translation.announcement : copied.notice}</p>}
      {copied.manual}
      <ActionsMenu label={`More actions for ${who}`} items={items} open={menuOpen} onOpenChange={setMenuOpen} button={more} scrollBoundary={log} {...(chatMenu ? { placement: 'chat' as const } : {})} />
      {shownMode === 'remove' ? (
        <span role="group" className="dm-remove-question" aria-label="Remove this message?" onKeyDown={cancelOnEscape}>
          Remove this message?{' '}
          <button type="button" disabled={removeBusy} onClick={() => void confirm()}>Yes, remove</button>
          <button ref={keepButton} type="button" onClick={end}>Keep</button>
        </span>
      ) : null}
      {waits ? <EditSaveWait anchor={more} /> : null}
      {removeProblem === '' ? null : <p role="alert" className="hint">{removeProblem}</p>}
    </li>
  );
}

function RecoverEdit({ edit, removed, discard, onDiscard }: {
  readonly edit: DmEditDraft;
  readonly removed: boolean;
  readonly discard?: DiscardPrompt;
  readonly onDiscard: () => void;
}) {
  const editor = useRef<HTMLTextAreaElement>(null);
  return (
    <div className="message-editor banner">
      <p role="alert" className="hint">
        {removed ? removedBody : 'The message you were editing is not in the loaded history.'} You can still copy your edit.
      </p>
      <label>
        Your unsaved edit
        <textarea ref={editor} readOnly rows={2} value={edit.text} />
      </label>
      <EditSaveFailure failure={edit.failure} />
      {discard === undefined ? null : <AskToDiscard {...discard} onKeep={() => {
        discard.onKeep();
        editor.current?.focus();
      }} />}
      <div className="editor-actions">
        <button type="button" onClick={onDiscard}>Discard edit</button>
      </div>
    </div>
  );
}

function ReviseRefusedSend({ pending, draft, onRestored }: { readonly pending: Pending; readonly draft: DmDraft; readonly onRestored: () => void }) {
  const { text, files } = useSyncExternalStore(draft.subscribe, draft.get);
  return (
    <button type="button" disabled={text !== '' || files.length !== 0} onClick={() => {
      if (draft.restoreRefused(pending.draftText, pending.files, pending.lost)) onRestored();
    }}>
      Edit draft
    </button>
  );
}

function PendingRow({ pending, draft, viewer, author, avatar, canWrite, sendPaused, onRetry, onDiscard, onRestored }: { readonly pending: Pending; readonly draft: DmDraft; readonly viewer: number; readonly author: string; readonly avatar?: string | null; readonly canWrite: boolean; readonly sendPaused: boolean; readonly onRetry: () => void; readonly onDiscard: () => void; readonly onRestored: () => void }) {
  const sending = pending.status === 'queued' || pending.status === 'sending';
  const names = pending.files.flatMap((file) => file.filename === undefined ? [] : [file.filename]);
  const attachmentRefusal = names.length === 0 ? fileNotAttachable : `${fileNotAttachable} Check ${names.join(', ')}.`;
  const lost = pending.lost?.length ? filesToUpload(pending).map((file) => file.filename === unnamedFile ? undefined : file.filename) : [];
  const line =
    sending ? 'Sending…'
      : pending.status === 'unconfirmed' ? 'Not confirmed. It may not have been sent.'
        : canWrite && pending.uploadError !== undefined ? `Not sent: ${pending.uploadError}`
        : pending.failure === 'file_not_attachable' && lost.length > 0 ? notSentLine(lost, !canWrite ? 'none' : canUploadAgain(pending) ? 'retry' : 'choose')
        : pending.failure === 'file_not_attachable' ? `${pending.restored === true ? 'Failed. ' : ''}${attachmentRefusal}`
          : pending.failure === 'not_sent' ? 'Not sent.'
            : pending.restored === true ? 'Failed.'
              : pending.failure === 'unavailable' ? 'Not sent: this person couldn’t be messaged.'
                : pending.failure === 'dms_off' ? 'Not sent: direct messages were off.' : 'Not sent.';
  return (
    <li className="message dm-message pending" data-pending={pending.nonce}>
      <MessageLine at={pending.at} author={author} authorId={viewer} avatar={avatar} viewer={viewer} interactive={false}>
        <p className="dm-body">{pending.body}</p>
      </MessageLine>
      <span role={sending ? 'status' : 'alert'} className="hint">{line}</span>
      {sending ? null : (
        <div className="msg-actions">
          {canWrite && canRetrySend(pending) ? <button type="button" disabled={sendPaused} onClick={onRetry}>Retry</button> : null}
          {canWrite && pending.failure === 'file_not_attachable' ? <ReviseRefusedSend pending={pending} draft={draft} onRestored={onRestored} /> : null}
          <button type="button" onClick={onDiscard}>Discard</button>
        </div>
      )}
    </li>
  );
}

// Search results: this conversation only, merged by id across pages.
function Search({ api, conversation, viewer, viewerName, name, onClose }: {
  readonly api: DmApi;
  readonly conversation: number;
  readonly viewer: number;
  readonly viewerName: string;
  readonly name: string;
  readonly onClose: () => void;
}) {
  const [words, setWords] = useState('');
  const [found, setFound] = useState<{ readonly query: string; readonly messages: readonly DMMessageV1[]; readonly next: number | null } | null>(null);
  const [problem, setProblem] = useState('');
  const turn = useRef(0);
  const input = useRef<HTMLInputElement>(null);
  useLayoutEffect(() => {
    if (input.current?.closest('[inert]') === null) input.current.focus();
  }, []);
  useEffect(() => () => { turn.current++; }, []);

  async function run(query: string, before?: number) {
    const mine = ++turn.current;
    const result = await api.search(conversation, query, before);
    if (mine !== turn.current) return;
    if (!result.ok) {
      setProblem('Search failed. Try again.');
      return;
    }
    setProblem('');
    const next = result.value.next_before ?? null;
    setFound((held) => {
      const base = before === undefined || held === null ? [] : held.messages;
      const seen = new Set(base.map((m) => m.id));
      return { query, messages: [...base, ...result.value.messages.filter((m) => !seen.has(m.id))], next };
    });
  }

  return (
    <section aria-label="Search this conversation" className="dm-search" onKeyDown={(event) => {
      if (event.key !== 'Escape' || event.nativeEvent.isComposing) return;
      event.preventDefault();
      onClose();
    }}>
      <form
        role="search"
        onSubmit={(event) => {
          event.preventDefault();
          if (words.trim() !== '') void run(words.trim());
        }}
      >
        <label>
          Search this conversation
          <input ref={input} type="search" value={words} onChange={(event) => { setWords(event.target.value); }} />
        </label>
        <button type="submit" disabled={words.trim() === ''}>Search</button>
        <button type="button" onClick={onClose}>Close search</button>
      </form>
      {problem === '' ? null : <p role="alert" className="hint">{problem}</p>}
      {found === null ? null : found.messages.length === 0 ? (
        <p className="empty">{`Nothing found for “${found.query}”.`}</p>
      ) : (
        // A stop of its own: the results scroll, and nothing in them takes the
        // focus. Another search starts at its newest match.
        <ul key={found.query} aria-label="Search results" tabIndex={0}>
          {found.messages.map((m) => (
            <li key={m.id}>
              <strong>{m.author_id === viewer ? viewerName : name}</strong> <time dateTime={m.created_at}>{dateTimeOf(m.created_at)}</time>
              <p className="dm-body">{m.body}</p>
            </li>
          ))}
        </ul>
      )}
      {found?.next === null || found === null ? null : <button type="button" onClick={() => void run(found.query, found.next ?? undefined)}>More results</button>}
    </section>
  );
}

// A row is drawn again when something of it or the reader's zone changes, not
// with each key typed in the box below (issue #3817).
const Row = memo(MessageRow);

export function DmTranscript(props: DmConversationViewProps) {
  return <TranscriptView key={`${props.scope}/${String(props.viewer)}/${String(props.conversationId)}`} {...props} />;
}

function TranscriptView({ conversationId, inboxRow, api, scope, viewer, viewerName = 'You', viewerAvatar, draft, onDraft, draftOwner, onRead, pendingSends, enabled = true, snapshotVersion = 0, viewing = true, missedCall = null, onMissedCallRead, renderHeader }: DmConversationViewProps) {
  const { blocked } = useBlocksContext();
  const [initialDraft] = useState(() => draftOwner ?? dmDraft(api, conversationId, draft));
  const filesAndText = draftOwner ?? initialDraft;
  const edit = useSyncExternalStore(filesAndText.subscribeEdit, filesAndText.getEdit);
  useLayoutEffect(() => {
    if (draftOwner !== undefined) return;
    initialDraft.start();
    return initialDraft.stop;
  }, [draftOwner, initialDraft]);
  // Nothing is read under a dialog that hides the newest message, by the same
  // rule as a channel's feed (issue #3941). The route says when another view
  // covers the transcript (viewing).
  const sight = useFeedVisibility();
  const t = useDmTranscript(api, scope, conversationId, viewing && sight.shown, enabled, blocked, onRead, pendingSends, snapshotVersion, missedCall, onMissedCallRead, filesAndText);
  const { state, canWrite } = t;
  const files = useComposerFiles(canWrite && !t.sendPaused ? filesAndText.add : null);
  const fileError = files.error === null ? null : <p role="alert" className="notice">{files.error}</p>;
  const [searching, setSearching] = useState(false);
  const log = useRef<HTMLDivElement>(null);
  const composerBox = useRef<HTMLTextAreaElement>(null);
  const focusEditor = useRef<number | null>(null);
  // The message chosen for the next edit while the one at hand is unsaved: the
  // question, or with saving, the wait for its save. Every save ends, if only
  // at the request's deadline. Saving from the editor itself ends the question.
  const [nextEdit, setNextEdit] = useState<EditHandoff<{ readonly from: number; readonly to: number }> | null>(null);
  const { start: trackHandoff, finish: finishHandoff } = useEditPosition();
  if (nextEdit !== null && (!canWrite || (edit === null ? !nextEdit.saving : nextEdit.action.from !== edit.id || (edit.saving && !nextEdit.saving)))) setNextEdit(null);

  const startEdit = useCallback((id: number, discard?: number) => {
    const message = state.messages.get(id);
    const held = filesAndText.getEdit();
    if (!canWrite || message === undefined || message.removed === true || message.author_id !== viewer) return;
    if (held?.id === id || (discard !== undefined && held?.id !== discard)) return;
    const previous = held === null ? undefined : state.messages.get(held.id);
    if (held !== null) {
      const next = deferEditAction({ from: held.id, to: id }, held.saving, discard === undefined && held.text !== held.original &&
        (previous?.removed === true || held.text !== previous?.body));
      if (next !== null) {
        if (next.saving) trackHandoff(log.current?.querySelector(`[data-message="dm:${String(conversationId)}:${String(id)}"]`) ?? null);
        setNextEdit(next);
        return;
      }
    }
    setNextEdit(null);
    focusEditor.current = id;
    filesAndText.setEdit(held, { id, text: message.body, original: message.body, lastSent: null, saving: false, failure: null });
  }, [canWrite, conversationId, filesAndText, state.messages, trackHandoff, viewer]);
  useLayoutEffect(() => {
    if (nextEdit === null) finishHandoff();
    if (nextEdit?.saving !== true || edit?.saving === true) return;
    // Nobody who has moved on, to write in the box below for one, loses the
    // focus to this.
    const active = document.activeElement;
    const waiting = !finishHandoff() && (active === document.body || active?.closest('[data-message]')?.getAttribute('data-message') === `dm:${String(conversationId)}:${String(nextEdit.action.to)}`);
    if (edit !== null) {
      setNextEdit(waiting ? { ...nextEdit, saving: false } : null);
      return;
    }
    setNextEdit(null);
    startEdit(nextEdit.action.to);
    if (!waiting) focusEditor.current = null;
  }, [conversationId, edit, finishHandoff, nextEdit, startEdit]);
  const discardPrompt = nextEdit === null || nextEdit.saving || nextEdit.action.from !== edit?.id ? undefined : {
    onDiscard: () => { startEdit(nextEdit.action.to, nextEdit.action.from); },
    onKeep: () => { setNextEdit(null); },
  };
  // Direct messages on: while they are off, history is all there is.
  const translates = enabled && state.access !== 'off';
  const translation = useTranslationClient();
  useEffect(() => {
    if (!translates) translation?.directOff();
  }, [translates, translation]);
  const pageOpener = useRef<HTMLButtonElement | null>(null);
  const searchButton = useRef<HTMLButtonElement>(null);
  const conversation = state.conversation === null || inboxRow === undefined ? state.conversation : withNameOf(state.conversation, inboxRow);
  const peer = conversation === null ? '' : peerName(conversation);
  const peerPicture = usePicture(conversation?.peer_id ?? 0);
  const newest = t.messages.at(-1)?.id;
  const newestPending = t.pending.at(-1)?.nonce;

  // A new message is brought into view for a reader at the newest one, and for
  // whoever sends it here. Only the send itself says so: the newest pending
  // message also changes as a later one is confirmed or discarded.
  const sent = useRef(false);
  const feed = useRef<HTMLElement>(null);
  const { ref: sightRef, refresh: look } = sight;
  const section = useCallback((el: HTMLElement | null) => {
    feed.current = el;
    const stop = sightRef(el);
    return () => {
      feed.current = null;
      stop?.();
    };
  }, [sightRef]);
  // The log is drawn after the section: look again when it is there.
  useLayoutEffect(() => { look(); }, [look, newest, state.status]);
  const { arrived, jump, newer, clicked } = useTranscriptPlace({ log, feed, shown: state.status === 'ready', oldest: t.messages[0]?.id, newest, onReached: t.reach });
  // Before it is painted: the cue and the message it counts come together.
  useLayoutEffect(() => {
    arrived(sent.current);
    sent.current = false;
  }, [arrived, newest, newestPending, state.status]);

  useLayoutEffect(() => {
    if (state.loadingOlder) return;
    const opener = pageOpener.current;
    pageOpener.current = null;
    if (opener === null || opener.isConnected || document.activeElement !== document.body) return;
    const target = log.current?.querySelector<HTMLElement>('ol > .dm-message') ?? log.current;
    // The reader's place is kept: the messages just loaded are above it.
    target?.focus({ preventScroll: true });
  }, [state.loadingOlder, state.older]);

  if (state.status === 'gone' || state.status === 'own_sign_in_required') {
    return (
      <section aria-label="Conversation" className="dm-transcript">
        {renderHeader?.()}
        <p role="alert" className="banner">{state.status === 'gone' ? noAccess : 'Direct messages need your own sign-in.'}</p>
      </section>
    );
  }
  if (state.status === 'loading') {
    return (
      <section aria-label="Conversation" className="dm-transcript" aria-busy="true" {...files.drop}>
        {renderHeader?.()}
        <p className="empty">Loading conversation…</p>
        {fileError}
      </section>
    );
  }
  if (state.status === 'failed' || conversation === null) {
    return (
      <section aria-label="Conversation" className="dm-transcript" {...files.drop}>
        {renderHeader?.()}
        <div className="problem">
          <p className="empty" role="alert">Cannot load this conversation</p>
          <button type="button" onClick={t.reload}>Try again</button>
        </div>
        {fileError}
      </section>
    );
  }

  const historyAvailable = state.status === 'ready';
  const editMessage = edit === null ? undefined : state.messages.get(edit.id);
  const canSearch = historyAvailable && isDmOperationServed('searchDmMessages');
  const search = canSearch ? (
    <button ref={searchButton} type="button" className="dm-search-button" aria-label="Search" title="Search" aria-expanded={searching} onClick={() => { setSearching((on) => !on); }}>
      <Glyph name="search" />
    </button>
  ) : null;
  return (
    <section ref={section} aria-label={`Conversation with ${peer}`} className="dm-transcript" tabIndex={-1}
      {...(canWrite && isDmOperationServed('uploadDmFile') ? files.drop : {})}>
      {renderHeader === undefined ? <header className="dm-header"><DmPeerHeading conversation={conversation} />{search}</header> : renderHeader(conversation, search)}
      {conversation.state === 'archived' ? <p className="dm-archived hint">Archived</p> : null}
      {state.access === 'unavailable' || blocked.has(conversation.peer_id) ? <p role="status" className="banner">{cannotMessage}</p> : null}
      {historyAvailable && translates ? <TranslationNotes place={`dm:${String(conversationId)}`} /> : null}
      {!translates ? <p role="status" className="banner">Direct messages are off.</p> : null}
      {searching && canSearch ? <Search api={api} conversation={conversationId} viewer={viewer} viewerName={viewerName} name={peer} onClose={() => {
        setSearching(false);
        searchButton.current?.focus();
      }} /> : null}
      {edit !== null && (editMessage === undefined || editMessage.removed === true) ? (
        <RecoverEdit edit={edit} removed={editMessage?.removed === true} discard={discardPrompt} onDiscard={() => {
          (composerBox.current ?? log.current ?? feed.current)?.focus({ preventScroll: true });
          filesAndText.setEdit(edit, null);
        }} />
      ) : null}
      {historyAvailable ? (
      <div ref={log} role="log" aria-label="Messages" aria-live="polite" tabIndex={0} className="dm-log">
        {state.older === null ? null : (
          <button type="button" className="dm-older" aria-disabled={state.loadingOlder} onClick={(event) => {
            if (state.loadingOlder) return;
            pageOpener.current = document.activeElement === event.currentTarget ? event.currentTarget : null;
            void t.loadOlder();
          }}>
            {state.loadingOlder ? 'Loading earlier messages…' : 'Load earlier messages'}
          </button>
        )}
        {state.olderFailed ? <p role="alert" className="hint">Could not load earlier messages.</p> : null}
        {t.messages.length === 0 && t.pending.length === 0 ? (
          <p className="empty">No messages yet. Say hello to <span className="dm-empty-peer">{peer}.</span></p>
        ) : null}
        <ol
          aria-label="Messages in order, oldest first"
          onClickCapture={(event) => { clicked(event.target instanceof Element ? event.target.closest<HTMLElement>('[data-message]') : null); }}
        >
          {t.messages.map((m) => (
            <Row
              key={m.id}
              message={m}
              viewer={viewer}
              author={m.author_id === viewer ? viewerName : peer}
              avatar={m.author_id === viewer ? viewerAvatar : peerPicture}
              api={api}
              conversation={conversationId}
              canWrite={canWrite}
              draft={filesAndText}
              edit={edit?.id === m.id ? edit : null}
              discard={edit?.id === m.id ? discardPrompt : undefined}
              waits={nextEdit?.saving === true && nextEdit.action.to === m.id}
              focusEditor={focusEditor}
              editPaused={state.editSync === 'offline' ? editPausedText : state.editSync === 'rereading' ? editWaitsText : undefined}
              translates={translates}
              log={log}
              onStartEdit={startEdit}
              onEdit={t.edit}
              onRemove={t.remove}
            />
          ))}
          {t.pending.map((p) => (
            <PendingRow key={p.nonce} pending={p} draft={filesAndText} viewer={viewer} author={viewerName} avatar={viewerAvatar} canWrite={canWrite} sendPaused={t.sendPaused} onRetry={() => void t.retry(p.nonce)} onDiscard={() => { t.discard(p.nonce); }} onRestored={() => {
              t.discard(p.nonce);
              composerBox.current?.focus();
            }} />
          ))}
        </ol>
      </div>
      ) : <p className="empty" role="status">Message history is unavailable on this server.</p>}
      {historyAvailable && newer > 0 ? <JumpToLatest newer={newer} onJump={jump} log={log} rowSelector={transcriptRows} /> : null}
      {historyAvailable && canWrite ? (
        <DmComposer
          name={peer}
          draft={filesAndText}
          inputRef={composerBox}
          paused={t.sendPaused}
          onFiles={(incoming) => { void files.add(incoming); }}
          onDraft={draftOwner === undefined ? (next) => { onDraft(conversationId, next); } : undefined}
          onSend={(draftText, files) => {
            sent.current = t.send(draftText, files);
            return sent.current;
          }}
        />
      ) : null}
      {canWrite ? fileError : null}
    </section>
  );
}
