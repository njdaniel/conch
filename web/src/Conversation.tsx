import { BlockedRow, isCollapsedFor, useBlocksContext } from './blocks';
import { platform } from './platform';
import { hashForMessage } from './route';
import { ModerationConfirm, useMayModerate, useMayRemoveOwn, useTombstones } from './Moderation';
import { createContext, Fragment, memo, useCallback, useContext, useEffect, useEffectEvent, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent, type ReactNode, type Ref, type RefObject } from 'react';
import { createPortal } from 'react-dom';
import * as api from './api';
import { channelRef } from './channelTarget';
import { archivedLine } from './archived';
import { announcementLine } from './announcement';
import { ReactionBar, ReactionScope, useReactionPicker } from './Reactions';
import { audienceOf, Composer } from './Composer';
import { ReplyBox, replyPausedText, replyWaitsText } from './ReplyBox';
import { guestName } from './guestName';
import { Avatar, PrivateMark } from './Icons';
import { IdentityMarks } from './Identity';
import { ProfileCard } from './ProfileCard';
import { usePhone } from './phone';
import { partsUnder, placeOffset, placeStillThere, readThreadPlace, restoreThreadPlace, type PartInView, type ThreadPlace } from './threadPlace';
import type { IdentityKey } from './identityMarks';
import { Linkified, previewText } from './Linkified';
import { useDisplayBody } from './spoilerFiles';
import { ImageAttachment } from './ImageAttachment';
import { loadStored, saveEdit, saveReplies } from './state/draftStore';
import { canEdit, EditedMarker, editEnds, editsLeft, editWindowMs, MessageEditor } from './MessageEdit';
import { ActionsMenu, useOpeners, type MenuItem } from './MessageMenu';
import { AdminApprovals } from './AdminApprovals';
import { approvalPayloadSchema, approvalV1, type ApprovalV1 } from './schema/approval';
import type { ChannelVisibility } from './schema/channel';
import { fileAttachmentPayloadSchema, fileAttachmentV1, type FileAttachmentV1 } from './schema/file';
import { MAX_MESSAGE_EDITS, type Audience, type MessageV2 } from './schema/message';
import type { Target, TargetAction } from './state/drafts';
import type { ChannelChat, PendingSend } from './state/messages';
import { canLoadOlder, editsKnown, isLater, lastId, oldestId, ordered, pageSize } from './state/messages';
import { noticesInWindow, timeline, type TimelineItem } from './state/notices';
import type { ChannelNoticeV1 } from './schema/generated';
import type { LiveStatus, Person, Reading } from './useLiveChannel';
import { mentions } from './useNotifications';
import { useAuthorNames } from './useAuthorNames';
import { useWheelAhead } from './wheelAhead';
import { dateOf, dateTimeOf, sameLocalDay, timeOf } from './time';
import { fromServer } from './schema/validate';
import { useMessageTranslation } from './translation/MessageTranslation';
import { TranslationNotes } from './translation/ConversationNotes';
import { audienceScope, type DraftAttachment } from './state/attachments';
import { TypingLine, useTyping } from './TypingLine';

// KeepView is the conversation's own scroll keeper, which a row calls when a
// translation swaps its text (chat translation design §6.2): a reader in older
// history keeps the message they were reading where it was (UX-07).
const KeepView = createContext<(() => void) | null>(null);

// The time of day, in the reader's own locale and time zone (time.ts).
export function clock(when: string | number): string {
  return timeOf(when);
}

// newestSent: the id of the viewer's newest message in the channel feed, when
// it is one sent from this page and confirmed; null otherwise. The feed and
// thread share this choice so "Sent" shows only once (F26, #2711).
export function newestSent(messages: readonly MessageV2[], viewer: number, sentIds: ReadonlySet<number>): number | null {
  let newest: MessageV2 | null = null;
  for (const message of messages) {
    if (message.author_id === viewer && (newest === null || message.id > newest.id)) newest = message;
  }
  return newest !== null && sentIds.has(newest.id) ? newest.id : null;
}

// The author's name from the members list; #<id> for anyone not on it.
function nameOf(people: ReadonlyMap<number, Person>, id: number): string {
  return people.get(id)?.name ?? `#${String(id)}`;
}

// audienceLabel is the scope of a message that does not go to the whole
// channel, as the TUI shows it. A whisper names how many others hear it.
export function audienceLabel(audience: Audience, viewer: number, nets: ReadonlyMap<number, string>): string {
  if (audience.kind === 'net') return `→ net ${nets.get(audience.net_id) ?? `#${String(audience.net_id)}`}`;
  const others = audience.principal_ids.filter((id) => id !== viewer);
  // Only the viewer: count them rather than say nobody.
  return `→ whisper to ${String(others.length > 0 ? others.length : audience.principal_ids.length)}`;
}

// approvalOf reads the approval a message carries, or null if it has none
// (or one that is not the shape this client knows: then it is a plain message).
function approvalOf(message: MessageV2): ApprovalV1 | null {
  const payload = message.payload;
  if (payload?.schema !== approvalPayloadSchema || fromServer(approvalV1)(payload.data).length > 0) return null;
  return payload.data as ApprovalV1;
}

// ApprovalCard draws an approval a message carries. Anyone in the channel can
// post such a message with any payload, so it is never a place to decide:
// the deciding card, AI administrators' included, is drawn only from the
// server's own approval objects (AdminApprovals, GET /v1/approvals), never
// from a message (security review of #1344).
function ApprovalCard({ approval, people }: { readonly approval: ApprovalV1; readonly people: ReadonlyMap<number, Person> }) {
  return (
    <article className="approval-card" aria-label="Approval request">
      <strong>{approval.title}</strong>
      <div>Requested by {nameOf(people, approval.requester_id)}</div>
      <div>State: {approval.state}</div>
      <div className="hint">Decide in the terminal client: conch approvals</div>
    </article>
  );
}

// How long after an author's message their next one is drawn under it,
// without their name and time again (both stay in the text read out).
const sameRun = 5 * 60 * 1000;

const authorMarks: readonly IdentityKey[] = ['agent', 'manager', 'operator'];

export function MessageLine({
  at,
  author,
  authorId,
  person,
  avatar = person?.avatar,
  viewer,
  badge = null,
  tag = null,
  tone,
  interactive = true,
  onCardDisappear,
  children,
}: {
  readonly at: string;
  readonly author: string;
  readonly authorId: number;
  readonly person?: Person;
  readonly avatar?: string | null;
  readonly viewer: number;
  readonly badge?: string | null;
  readonly tag?: string | null;
  readonly tone?: 'failed' | 'unconfirmed';
  readonly interactive?: boolean;
  readonly onCardDisappear?: () => void;
  readonly children: ReactNode;
}) {
  // The badge comes first, as in the TUI, so a name or a body cannot pass for
  // one. On screen the header reads name, identity marks, time, audience.
  return (
    <>
      <Avatar id={authorId} name={author} avatar={avatar} agent={person?.kind === 'agent'} />
      <div className="msg-head">
        {badge === null ? null : <span className="audience">{badge} </span>}
        <time dateTime={at} title={dateTimeOf(at)}>{clock(at)}</time> {interactive ? <ProfileCard id={authorId} person={person} avatar={avatar} viewer={viewer} name={author} className="author" onDisappear={onCardDisappear} /> : <span className="author">{author}</span>}
        <IdentityMarks kind={person?.kind} role={person?.role} manages={person?.manages} only={authorMarks} textForm />
        <span className="vh">: </span>
      </div>
      <div className="body">{children}</div>
      {tag === null ? null : <span className={tone === undefined ? 'state' : `state ${tone}`}> {tag}</span>}
    </>
  );
}

// startOfToday is when the reader's day began, in ms: one value all day, for
// rows whose words depend on the day.
function startOfToday(): number {
  return new Date().setHours(0, 0, 0, 0);
}

// authorOf names a message's author. A post made during a guest visit is
// named by the attribution stored with it (issue #713, design §4.4), the same
// for ever: after the visit ended, after the guest made an account, and
// whoever is in the members list now. Anyone else is named from the list.
export function authorOf(message: MessageV2, people: ReadonlyMap<number, Person>): string {
  return message.guest_author === undefined ? nameOf(people, message.author_id) : guestName(message.guest_author);
}

function attachmentsOf(message: MessageV2): FileAttachmentV1 | null {
  const payload = message.payload;
  if (payload?.schema !== fileAttachmentPayloadSchema || fromServer(fileAttachmentV1)(payload.data).length > 0) return null;
  return payload.data as FileAttachmentV1;
}

// messageName says whose message it is and when, for the names of its
// controls: "member-1's message, 21:38". Ids stay out of accessible names.
export function messageName(message: MessageV2, people: ReadonlyMap<number, Person>): string {
  return `${authorOf(message, people)}'s message, ${clock(message.created_at)}`;
}

type MessageProps = Omit<Parameters<typeof ShownMessage>[0], 'row'>;

// Search results and their context have no reply quotes, so Show can stay
// with the row there.
export function Message(props: MessageProps) {
  const { blocked } = useBlocksContext();
  const [revealed, setRevealed] = useState(false);
  const onShow = !revealed && isCollapsedFor(blocked, props.message) ? () => { setRevealed(true); } : undefined;
  return <MessageRow {...props} onShow={onShow} />;
}

// The log and each open thread keep their own reveals for the life of the
// view, so a quote or a thread label can follow the row's Show button.
function useMessageVisibility() {
  const { blocked } = useBlocksContext();
  const [revealed, setRevealed] = useState<ReadonlySet<number>>(() => new Set());
  const reveal = useCallback((id: number) => { setRevealed((ids) => new Set(ids).add(id)); }, []);
  const isCollapsed = useCallback((message: MessageV2) => !revealed.has(message.id) && isCollapsedFor(blocked, message), [blocked, revealed]);
  return { isCollapsed, reveal };
}

function MessageRow({ onShow, ...props }: MessageProps & { readonly onShow: ((id: number) => void) | undefined }) {
  // A profile card can return focus to the row after its message collapses.
  const row = useRef<HTMLLIElement>(null);
  if (onShow !== undefined) {
    return (
      <li ref={row} className="message blocked" data-message-id={props.message.id} tabIndex={props.stop === true ? 0 : -1}>
        <BlockedRow onShow={() => { onShow(props.message.id); }} />
        {props.thread}
      </li>
    );
  }
  return <ShownMessage {...props} row={row} />;
}

// Row is a message of a conversation's log or thread. It is drawn again only
// when one of its props changed, or something it reads by itself (its
// reactions, its translation): a key typed in a message box draws
// none of them (issue #3817). So everything a row shows that can change must
// come in one of those two ways, and its props must be values, or objects and
// functions that stay the same while nothing in them does.
const Row = memo(MessageRow);

function ShownMessage({
  row,
  message,
  people,
  nets,
  viewer,
  channel,
  sent,
  cont,
  onUnauthorized,
  onOpen,
  onReply,
  onOpenThread,
  threadOpen = false,
  replies,
  root,
  thread,
  onEdit,
  today,
  editor,
  notice,
  stop = false,
  reactionNavigation = false,
  highlighted = false,
  onJumped,
  onConfirming,
  inSearch = false,
}: {
  readonly row: RefObject<HTMLLIElement | null>;
  readonly message: MessageV2;
  readonly people: ReadonlyMap<number, Person>;
  readonly nets: ReadonlyMap<number, string>;
  readonly viewer: number;
  readonly channel: string;
  readonly sent: boolean;
  // Drawn under the author's message before it, without the header again.
  readonly cont: boolean;
  readonly onUnauthorized?: () => void;
  readonly onOpen?: (id: number) => void;
  readonly onReply?: (id: number, opener: HTMLElement) => void;
  readonly onOpenThread?: (id: number, opener: HTMLElement) => void;
  // Keep a reply's opener mounted while hidden so closing the thread can
  // return focus to it.
  readonly threadOpen?: boolean;
  // How many replies the page holds to this message, when it is a root.
  readonly replies?: number;
  // What a reply answers in the log. A collapsed root is passed as 'blocked',
  // a missing root as null. Undefined draws nothing.
  readonly root?: MessageV2 | 'blocked' | null;
  readonly thread?: ReactNode;
  // Edit in the message's menu (issue #845): only when the viewer may edit it
  // here. Non-removed messages always offer copying (#1833).
  readonly onEdit?: ((id: number) => void) | undefined;
  // When the reader's day began, for the words of the edited marker.
  readonly today?: number;
  // The inline editor, in place of the text, while the viewer edits it.
  readonly editor?: ReactNode;
  // A line about the message, under it: an edit that could not be made.
  readonly notice?: string | null;
  // This message is the log's one tab stop (issue #1040); the rest are -1.
  readonly stop?: boolean;
  readonly reactionNavigation?: boolean;
  readonly highlighted?: boolean;
  // When supplied, jump to the highlighted row and then report the scroll.
  readonly onJumped?: () => void;
  // Told while this row asks a question (Remove's confirmation), so the
  // phone's thread view does not cover it (issue #2685).
  readonly onConfirming?: (id: number, open: boolean) => void;
  // A search result or its context (SearchPanel): not in a conversation, so
  // its menu keeps the plain placement rather than the chat sheet above the
  // composer (design §6.3), which is hidden while search is open.
  readonly inSearch?: boolean;
}) {
  const jumpedNow = useRef(onJumped);
  jumpedNow.current = onJumped;
  useLayoutEffect(() => {
    const node = row.current;
    return () => {
      if (node !== null && document.activeElement?.closest('li[data-message-id], .thread-view') === node) node.focus();
    };
  }, [message.removed, row]);
  const mayModerate = useMayModerate();
  const mayRemoveOwn = useMayRemoveOwn() && message.author_id === viewer && !/^conch\.(approval|admin_action)(\.|$)/.test(message.payload?.schema ?? '');
  const mayRemove = mayModerate || mayRemoveOwn;
  const [removing, setRemoving] = useState(false);
  useEffect(() => { if (message.removed === true || !mayRemove) setRemoving(false); }, [message.removed, mayRemove]);
  const confirming = removing && mayRemove;
  useEffect(() => {
    if (!confirming || onConfirming === undefined) return;
    onConfirming(message.id, true);
    return () => { onConfirming(message.id, false); };
  }, [confirming, onConfirming, message.id]);
  const more = useRef<HTMLButtonElement>(null);
  const { addReaction, picker, hasReactionControls } = useReactionPicker(message.id, message.removed !== true, more);
  const who = messageName(message, people);
  const translation = useMessageTranslation({ message, channel, viewer, who, row });
  // A swap of the shown text, or of the line under it, changes the row's
  // height: the conversation keeps the reader's place.
  const keepView = useContext(KeepView);
  const swapped = `${translation.body === null ? 'o' : 't'}|${translation.indicator === null ? '' : 'i'}`;
  const lastSwap = useRef(swapped);
  useLayoutEffect(() => {
    if (lastSwap.current === swapped) return;
    lastSwap.current = swapped;
    keepView?.();
  }, [swapped, keepView]);
  const body = useDisplayBody(message);
  const context = replyContext(root, useDisplayBody(root === 'blocked' ? null : root), people);
  const approval = message.removed === true ? null : approvalOf(message);
  const attachments = message.removed === true ? null : attachmentsOf(message);
  // An image sent with no text has its filename as the body, and the figure
  // shows that name already: the name shows once. Display only; the post is
  // unchanged (F26).
  const [fileNames, setFileNames] = useState<ReadonlyMap<number, string>>(new Map());
  const nameOnly = attachments !== null && attachments.file_ids.every((id) => fileNames.has(id)) && message.body === attachments.file_ids.map((id) => fileNames.get(id)).join(', ');
  const [copyNotice, setCopyNotice] = useState('');
  const [manualCopy, setManualCopy] = useState<string | null>(null);
  const copyField = useRef<HTMLTextAreaElement>(null);
  const copyRequest = useRef(0);
  useLayoutEffect(() => {
    if (message.removed === true) {
      setManualCopy(null);
      setCopyNotice('');
    }
    // A clipboard result cannot restore content after removal or unmount.
    return () => { copyRequest.current++; };
  }, [message.removed]);
  useEffect(() => {
    if (manualCopy !== null) { copyField.current?.focus(); copyField.current?.select(); }
  }, [manualCopy]);
  useEffect(() => {
    if (!highlighted || jumpedNow.current === undefined) return;
    row.current?.scrollIntoView({ block: 'center', behavior: 'instant' });
    row.current?.focus({ preventScroll: true });
    jumpedNow.current();
  }, [highlighted]);
  function copy(kind: 'link' | 'text' | 'original') {
    if (message.removed === true) return;
    const request = ++copyRequest.current;
    // Copy text copies what is shown: the translation while it is shown.
    const value = kind === 'link' ? `${platform.services.origin()}/app/${hashForMessage(channel, message.id)}` : kind === 'text' ? translation.shownText ?? message.body : message.body;
    setManualCopy(null);
    more.current?.focus();
    void Promise.resolve().then(() => platform.services.copyText(value)).then(() => {
      if (request !== copyRequest.current) return;
      setCopyNotice(kind === 'link' ? 'Link copied.' : kind === 'original' ? 'Original copied.' : 'Text copied.');
    }).catch(() => {
      if (request !== copyRequest.current) return;
      setCopyNotice('Clipboard unavailable. Copy the selected text.');
      setManualCopy(value);
    });
  }
  const items: readonly MenuItem[] = message.removed === true ? [] : [
    ...(editor === undefined && onEdit !== undefined ? [{ key: 'edit', label: 'Edit', onSelect: () => { onEdit(message.id); } }] : []),
    ...(onReply === undefined || message.thread_root_id !== undefined ? [] : [{
      key: 'reply',
      label: 'Reply',
      onSelect: () => {
        const button = more.current;
        if (button === null) return;
        onReply(message.id, button);
      },
    }]),
    ...(addReaction === undefined ? [] : [addReaction]),
    ...(mayRemove ? [{ key: 'remove-message', label: mayRemoveOwn ? 'Remove' : 'Remove message', onSelect: () => { setRemoving(true); } }] : []),
    // A translation item hands focus back to the More actions button, as
    // Copy does: the menu item it was on goes with the menu, and a sheet it
    // opens returns focus there when it closes.
    ...(editor === undefined ? translation.items.map((item) => ({ ...item, onSelect: () => { more.current?.focus(); item.onSelect(); } })) : []),
    { key: 'copy-link', label: 'Copy link', onSelect: () => { copy('link'); } },
    { key: 'copy-text', label: 'Copy text', onSelect: () => { copy('text'); } },
    ...(translation.shownText === null || editor !== undefined ? [] : [{ key: 'copy-original', label: 'Copy original', onSelect: () => { copy('original'); } }]),
  ];
  const [menuOpen, setMenuOpen] = useState(false);
  const openers = useOpeners(items.length > 0, () => {
    setMenuOpen(true);
  }, { row: 'li[data-message-id], .thread-view', skip: '.reaction-pair' });
  const named = approval === null && editor === undefined && mentions(message.body, people.get(viewer)?.name ?? '');
  const classes = ['message', ...(message.removed === true ? ['removed'] : []), ...(highlighted ? ['message-linked'] : []), ...(cont ? ['cont'] : []), ...(named ? ['mentions-you'] : []), ...(items.length > 0 ? ['has-actions'] : []), ...(editor === undefined ? [] : ['editing'])];
  return (
    <li ref={row} className={classes.join(' ')} data-message-id={message.id} tabIndex={stop ? 0 : -1} aria-description={hasReactionControls && reactionNavigation ? "Use Right Arrow for reaction controls; Left and Right Arrow move between them, Escape returns to the message." : undefined} {...(context === undefined ? {} : { 'aria-describedby': `reply-context-${String(message.id)}` })} {...openers}>
      {named ? <span className="vh">Mentions you. </span> : null}
      {context === undefined ? null : (
        <p className="reply-context" id={`reply-context-${String(message.id)}`}>
          {context}
        </p>
      )}
      <MessageLine
        at={message.created_at}
        author={authorOf(message, people)}
        authorId={message.author_id}
        person={people.get(message.author_id)}
        avatar={message.guest_author === undefined && !cont ? people.get(message.author_id)?.avatar : null}
        viewer={viewer}
        interactive={message.removed !== true && !cont}
        onCardDisappear={() => { row.current?.focus(); }}
        badge={message.audience === undefined ? null : audienceLabel(message.audience, viewer, nets)}
        tag={sent && message.removed !== true ? 'Sent' : null}
      >
        {(message.removed === true ? null : editor) ?? (approval === null ? (
          <>
            {nameOnly ? null : translation.body ?? (translation.originalLang === undefined ? <Linkified text={body} /> : (
              <div className="original-body" lang={translation.originalLang} dir="auto"><Linkified text={body} /></div>
            ))}
            <EditedMarker message={message} channel={channel} viewer={viewer} today={today} onUnauthorized={onUnauthorized} />
            {translation.indicator}
          </>
        ) : <ApprovalCard approval={approval} people={people} />)}
        {attachments === null ? null : (
          <span className="attachments">
            {attachments.file_ids.map((fileId) => (
              <ImageAttachment key={fileId} fileId={fileId} channel={channel} viewer={viewer} onUnauthorized={onUnauthorized} onFilename={(name) => { setFileNames((known) => (known.get(fileId) === name ? known : new Map(known).set(fileId, name))); }} />
            ))}
          </span>
        )}
      </MessageLine>
      {/* The row's polite status line: a copy, or an explicit translation's
          outcome, said once (chat translation design §6.4). */}
      {/* The outcome is for a screen reader only (vh): the row's height
          never changes for it. A copy's notice shows as before. */}
      {message.removed === true || (copyNotice === '' && translation.announcement === '') ? null : <p role="status" {...(copyNotice === '' ? { className: 'vh' } : {})}>{copyNotice === '' ? translation.announcement : copyNotice}</p>}
      {message.removed === true || manualCopy === null ? null : <label>Copy manually<textarea ref={copyField} readOnly value={manualCopy} onFocus={(event) => { event.currentTarget.select(); }} /></label>}
      {notice === undefined || notice === null ? null : <p role="status" className="edit-notice">{notice}</p>}
      {items.length === 0 ? null : (
        <ActionsMenu label={`More actions for ${who}`} items={items} open={menuOpen} onOpenChange={setMenuOpen} button={more} {...(inSearch ? {} : { placement: 'chat' as const })} />
      )}
      {onOpen === undefined ? null : <button type="button" className="search-open" aria-label={`Open context for ${who}`} onClick={() => {
        onOpen(message.id);
      }}>Open context</button>}
      <ReactionBar enabled={message.removed !== true} logNavigation={reactionNavigation} id={message.id} channel={channel} label={who} people={people} onUnauthorized={onUnauthorized} picker={picker}>
        {onOpenThread === undefined || message.thread_root_id === undefined ? null : <button type="button" className="message-action" hidden={threadOpen} aria-label={`Open thread for ${who}`} onClick={(event) => {
          onOpenThread(message.thread_root_id as number, event.currentTarget);
        }}>Open thread</button>}
        {replies === undefined || replies === 0 || onOpenThread === undefined ? null : <button type="button" className="message-action reply-count" onClick={(event) => {
          onOpenThread(message.id, event.currentTarget);
        }}>{replies === 1 ? '1 reply' : `${String(replies)} replies`}</button>}
      </ReactionBar>
      {removing && mayRemove ? <ModerationConfirm op={mayRemoveOwn ? "removeOwnMessage" : "removeMessage"} id={message.id} name={who} channel={channel} channelId={message.channel_id} onUnauthorized={onUnauthorized} onClose={() => { setRemoving(false); more.current?.focus(); }} /> : null}
      {thread}
    </li>
  );
}

const excerptLength = 80;

// excerptOf is the first line of a body, cut to about excerptLength characters.
// It is drawn as text: markup in it shows as the characters it is.
export function excerptOf(body: string): string {
  const line = (previewText(body).split('\n').find((part) => part.trim() !== '') ?? '').trim();
  const chars = Array.from(line);
  return chars.length <= excerptLength ? line : `${chars.slice(0, excerptLength).join('').trimEnd()}…`;
}

// replyContext quotes the root from the copy this page holds, which the
// server sent to this viewer only if they may read it. An image-only root is
// quoted by its shown names, the stored ones matched when they are known
// (useDisplayBody, see attachmentNames).
function replyContext(root: MessageProps['root'], body: string, people: ReadonlyMap<number, Person>): string | undefined {
  if (root === undefined) return undefined;
  if (root === null) return 'Reply in a thread';
  if (root === 'blocked') return 'Replying to a blocked message';
  return `Replying to ${authorOf(root, people)}: ${excerptOf(body)}`;
}

function Pending({
  send,
  after,
  me,
  nets,
  viewer,
  onRetry,
  onDismiss,
}: {
  readonly send: PendingSend;
  readonly after: string | number | undefined;
  readonly me: Person;
  readonly nets: ReadonlyMap<number, string>;
  readonly viewer: number;
  readonly onRetry: ((localId: number) => void) | undefined;
  readonly onDismiss: (localId: number) => void;
}) {
  const tag =
    send.status === 'sending' ? 'Sending'
    : send.status === 'failed' ? 'Failed'
    : 'Not confirmed: check the conversation before retrying';
  return (
    <>
      {sameLocalDay(after, send.at) ? null : <DayDivider at={send.at} />}
      <li className="message pending">
        <MessageLine
          at={new Date(send.at).toISOString()}
          author={me.name}
          authorId={viewer}
          person={me}
          viewer={viewer}
          badge={send.audience === undefined ? null : audienceLabel(send.audience, viewer, nets)}
          tag={tag}
          {...(send.status === 'sending' ? {} : { tone: send.status })}
        >
          <Linkified text={send.body} />
        </MessageLine>
        {send.status === 'sending' ? null : (
          <div className="msg-actions">
            {' '}
            {onRetry === undefined ? null : (
              <button type="button" onClick={() => { onRetry(send.localId); }}>Retry</button>
            )}{' '}
            <button
              type="button"
              onClick={() => {
                onDismiss(send.localId);
              }}
            >
              Dismiss
            </button>
          </div>
        )}
      </li>
    </>
  );
}

// ChannelNotice is a line the server wrote into the channel (issue #3189),
// such as a bot joining: not a message and no one's, so it has no author, no
// picture and no actions, and is never a reply target or a tab stop of the
// log. Its body is the server's text, drawn as text whatever its kind (a kind
// this client does not know reads the same way).
export function ChannelNotice({ notice }: { readonly notice: ChannelNoticeV1 }) {
  return (
    <li className="channel-notice-row">
      <div className="channel-notice" role="note" aria-label="Channel notice">
        <time dateTime={notice.created_at} title={dateTimeOf(notice.created_at)}>{clock(notice.created_at)}</time>{' '}
        <span className="channel-notice-body">{notice.body}</span>
      </div>
    </li>
  );
}

function DayDivider({ at }: { readonly at: string | number }) {
  const date = dateOf(at);
  return (
    <li role="presentation">
      <div className="message-day" role="separator" aria-label={date}>{date}</div>
    </li>
  );
}

function audienceKey(audience: Audience | undefined): string {
  if (audience === undefined) return '';
  return audience.kind === 'net' ? `net ${String(audience.net_id)}` : `to ${audience.principal_ids.join(',')}`;
}

// continues says whether a message is drawn as part of the one before it: the
// same author, the same audience, soon after, and neither an approval.
function continues(before: MessageV2 | undefined, message: MessageV2): boolean {
  if (before === undefined || before.author_id !== message.author_id) return false;
  // A guest who made an account is the same principal: its posts as a guest
  // and as a member are drawn apart.
  if (before.guest_author?.handle !== message.guest_author?.handle) return false;
  if (audienceKey(before.audience) !== audienceKey(message.audience)) return false;
  if (approvalOf(before) !== null || approvalOf(message) !== null) return false;
  return Date.parse(message.created_at) - Date.parse(before.created_at) < sameRun;
}

function focusThreadStart(heading: HTMLHeadingElement) {
  const header = heading.parentElement;
  if (heading.closest('.thread-page') === null && typeof header?.scrollIntoView === 'function') {
    header.scrollIntoView({ block: 'start', behavior: 'instant' });
  }
  heading.focus({ preventScroll: true });
}

function ThreadView({ highlightedId, onJumped, rootId, root, chat, sentMark, channel, channelId, live, rereading, archived, announcementOnly, people: known, nets, viewer, draft, onDraft, onClose, onReplySend, onRetrySend, onDismissSend, onUnauthorized, onEditLast, editorFor, notices }: {
  readonly highlightedId: number | null;
  readonly onJumped?: () => void;
  readonly notices: ReadonlyMap<number, string>;
  readonly onEditLast: (messages: readonly MessageV2[], composer: HTMLTextAreaElement) => boolean;
  readonly editorFor: (message: MessageV2, onSaved: (saved: MessageV2) => void) => ReactNode;
  readonly rootId: number;
  readonly root: MessageV2 | undefined;
  readonly chat: ChannelChat;
  readonly sentMark: number | null;
  readonly channelId: number | undefined;
  readonly channel: string;
  readonly live: LiveStatus;
  readonly rereading: boolean;
  // The channel is archived (issue #844): the thread reads, and takes no reply.
  readonly archived: boolean;
  readonly announcementOnly: boolean;
  readonly people: ReadonlyMap<number, Person>;
  readonly nets: ReadonlyMap<number, string>;
  readonly viewer: number;
  readonly draft: string;
  readonly onDraft: (text: string) => void;
  readonly onClose: () => void;
  readonly onReplySend: (body: string, root: number, audience: Audience | undefined) => void;
  readonly onRetrySend: (localId: number) => void;
  readonly onDismissSend: (localId: number) => void;
  readonly onUnauthorized?: () => void;
}) {
  const { isCollapsed, reveal } = useMessageVisibility();
  const { removed, safe } = useTombstones();
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    // On entry, reveal the header and leave the reply box below the messages.
    // A message link has its own scroll and focus target.
    if (highlightedId === null && heading.current !== null) focusThreadStart(heading.current);
  }, []);
  // What is written in the reply box shows in this thread alone, to whoever
  // could read the reply (issue #1829): like the reply, the signal names the
  // thread and no audience, and the server takes the first message's.
  const typing = useTyping()?.sender;
  useEffect(() => () => { typing?.stop(rootId); }, [typing, rootId]);
  const write = (text: string) => {
    // A reply that could not be sent now is not said to be coming.
    if (repliesPaused) typing?.stop(rootId);
    else typing?.edited({ threadRootId: rootId }, text);
    onDraft(text);
  };
  const sendReply = (audience: Audience | undefined) => {
    if (repliesPaused || live !== 'open' || draft.trim() === '') return;
    onReplySend(draft, rootId, audience);
    write('');
  };
  const previousLive = useRef(live);
  useEffect(() => {
    const reconnect = previousLive.current !== 'open' && live === 'open';
    previousLive.current = live;
    if (live !== 'open') {
      // With the replies goes the place to read on from: the next read, also
      // by Try again, starts at the root.
      setFetched((old) => old.length === 0 ? old : []);
      setNextAfter(undefined);
    }
    if (reconnect) void load(0, false);
  });
  const [fetched, setFetched] = useState<readonly MessageV2[]>([]);
  const [nextAfter, setNextAfter] = useState<number | undefined>();
  const [status, setStatus] = useState<'loading' | 'ready' | 'error'>('loading');
  const request = useRef(0);
  const closeNow = useRef(onClose);
  const unauthorizedNow = useRef(onUnauthorized);
  closeNow.current = onClose;
  unauthorizedNow.current = onUnauthorized;
  const load = useCallback(async (after: number, append: boolean) => {
    const current = ++request.current;
    setStatus('loading');
    const result = await api.loadThread(channelRef(channel, channelId), rootId, after);
    if (current !== request.current) return;
    if (!result.ok) {
      if (result.failure === 'unauthorized' || result.code === 'thread_not_found') {
        // Closing may await confirmation of unsaved text in this thread.
        setStatus('ready');
        closeNow.current();
        if (result.failure === 'unauthorized') unauthorizedNow.current?.();
      } else setStatus('error');
      return;
    }
    setFetched((previous) => append ? [...previous, ...result.value.messages.map(safe)] : result.value.messages.map(safe));
    setNextAfter(result.value.next_after);
    setStatus('ready');
  }, [channel, channelId, rootId, safe]);

  useEffect(() => {
    setFetched([]);
    setNextAfter(undefined);
    void load(0, false);
    return () => {
      request.current++;
    };
  }, [load]);

  useEffect(() => { setFetched((old) => old.map((m) => removed.get(m.id) ?? m)); }, [removed]);
  const byId = new Map<number, MessageV2>();
  if (root !== undefined) byId.set(root.id, root);
  for (const message of [...fetched, ...ordered(chat)]) {
    if (message.id !== rootId && message.thread_root_id !== rootId) continue;
    // The thread's own read and the channel's copy: the later edit wins.
    const held = byId.get(message.id);
    if (held === undefined || isLater(message, held)) byId.set(message.id, safe(message));
  }
  const messages = [...byId.values()].sort((a, b) => a.id - b.id);
  const threadAuthors = useMemo(() => [...new Set(messages.filter((m) => m.guest_author === undefined).map((m) => m.author_id))], [messages]);
  const people = useAuthorNames(channel, threadAuthors, known, onUnauthorized, channelId);
  const rootMessage = byId.get(rootId);
  const me = people.get(viewer) ?? { name: `#${String(viewer)}`, kind: null };
  const pending = chat.pending.filter((send) => send.threadRootId === rootId);
  // A break empties the replies read here, and with them a root older than the
  // channel's window. The reply box stays with the root it had, so writing goes
  // on (issue #3811); nothing is sent until the root has been read again.
  const lastRoot = useRef<MessageV2 | undefined>(undefined);
  if (rootMessage !== undefined) lastRoot.current = rootMessage;
  const replyTo = rootMessage ?? (lastRoot.current === undefined ? undefined : safe(lastRoot.current));
  const replyRemoved = useRef(false);
  replyRemoved.current = replyTo?.removed === true;
  // A removal takes away the reply box. If the focus was in it, the message gets
  // it, once its row is drawn: a blocked author's is a new one.
  const replyLost = useRef(false);
  const replyForm = useCallback((form: HTMLFormElement | null) => {
    if (form === null) return;
    return () => { if (replyRemoved.current && form.contains(document.activeElement)) replyLost.current = true; };
  }, []);
  useLayoutEffect(() => {
    if (!replyLost.current) return;
    replyLost.current = false;
    if (document.activeElement !== document.body) return;
    const view = heading.current?.closest('.thread-view');
    const message = view?.closest<HTMLElement>('li[data-message-id]')
      ?? view?.querySelector<HTMLElement>(`:scope > .messages > [data-message-id="${String(rootId)}"]`);
    message?.focus();
  });
  const rootCollapsed = replyTo !== undefined && isCollapsed(replyTo);
  const writable = live === 'open' || live === 'reconnecting';
  // While older messages are still being read again, the channel's copy of the
  // root may be one that is gone or out of sight by now. The thread's own read,
  // asked for as soon as the channel is open, settles that (issue #3815).
  const rootCurrent = rereading ? fetched.some((m) => m.id === rootId) : rootMessage !== undefined;
  const repliesPaused = live === 'reconnecting' || (live === 'open' && !rootCurrent);
  const today = startOfToday();
  return (
    <ReactionScope key={`${String(viewer)}/${channel}/${String(rootId)}`} channel={channel} channelId={messages[0]?.channel_id ?? 0} ids={messages.filter((m) => m.removed !== true).map((m) => m.id)} onUnauthorized={onUnauthorized}>
    <section className="thread-view" aria-label={rootMessage === undefined || rootCollapsed ? 'Thread' : `Thread around ${messageName(rootMessage, people)}`} onKeyDown={(event) => {
      if (event.key !== 'Escape' || event.defaultPrevented || event.nativeEvent.isComposing) return;
      event.preventDefault();
      event.stopPropagation();
      onClose();
    }}>
      <div className="thread-head">
        <h3 ref={heading} tabIndex={-1}>Thread</h3>
        <button type="button" onClick={() => { onClose(); }}>Close thread</button>
      </div>
      {status === 'loading' && fetched.length === 0 ? <p role="status">Loading thread…</p> : null}
      {status === 'error' ? (
        <div role="alert" className="banner problem">
          <p>Cannot load this thread.</p>
          <button type="button" onClick={() => {
            void load(nextAfter ?? 0, nextAfter !== undefined);
          }}>Try again</button>
        </div>
      ) : null}
      <ol className="messages" aria-label="Root and replies">
        {messages.map((message, i) => (
          <Fragment key={message.id}>
            {sameLocalDay(messages[i - 1]?.created_at, message.created_at) ? null : <DayDivider at={message.created_at} />}
            <Row today={today} highlighted={message.id === highlightedId} onJumped={onJumped} message={message} onShow={isCollapsed(message) ? reveal : undefined} people={people} nets={nets} viewer={viewer} channel={channel} sent={message.id === sentMark} cont={false} onUnauthorized={onUnauthorized} notice={notices.get(message.id) ?? null} editor={editorFor(message, (saved) => { setFetched((previous) => previous.map((held) => held.id === saved.id ? saved : held)); })} />
          </Fragment>
        ))}
        {pending.map((send, i) => <Pending key={`local-${String(send.localId)}`} send={send} after={pending[i - 1]?.at ?? messages.at(-1)?.created_at} me={me} nets={nets} viewer={viewer} onRetry={announcementOnly ? undefined : onRetrySend} onDismiss={onDismissSend} />)}
      </ol>
      {nextAfter === undefined ? null : (
        <button type="button" disabled={status === 'loading'} onClick={() => {
          void load(nextAfter, true);
        }}>Load more replies</button>
      )}
      {archived ? null : <TypingLine channelId={channelId} thread={rootId} people={people} viewer={viewer} />}
      {replyTo === undefined || replyTo.removed === true ? null : archived ? (
        <p role="status" className="hint archived-note">{archivedLine}</p>
      ) : announcementOnly ? (
        <p role="status" className="hint archived-note">{announcementLine}</p>
      ) : (
        <form ref={replyForm} className="reply-composer" onSubmit={(event) => {
          event.preventDefault();
          if (!repliesPaused) sendReply(replyTo.audience);
        }}>
          <p className="hint">
            Replying to <span className="reply-audience">{`${replyTo.audience === undefined ? `#${channel}` : audienceLabel(replyTo.audience, viewer, nets)};`}</span> the audience cannot be changed.
          </p>
          <label htmlFor={`reply-${String(rootId)}`}>{rootCollapsed ? 'Reply in thread' : `Reply to ${authorOf(replyTo, people)}`}</label>
          <ReplyBox id={`reply-${String(rootId)}`} draft={draft} enabled={writable} paused={repliesPaused} pausedText={live === 'open' ? replyWaitsText : replyPausedText} onDraft={write} onSend={() => { sendReply(replyTo.audience); }} onEditLast={(box) => onEditLast(messages, box)} />
        </form>
      )}
    </section>
    </ReactionScope>
  );
}

// The open channel's heading, where focus goes on arriving in the lobby
// (issue #590). It is not the composer: on a phone that would open the
// keyboard over the page.
export const headingId = 'conversation-heading';

// The controls inside a message that Tab would stop at.
const tabbable = 'button, a[href], textarea, input, select';

// syncStops makes the log one tab stop (issue #1040). The message that is the
// stop keeps its controls reachable by Tab; every other message's controls are
// taken out of the order, and given back (only those taken) when it becomes the
// stop. The expanded thread has its own tab order.
function syncStops(list: HTMLElement, stop: number | null) {
  for (const item of Array.from(list.children)) {
    if (!(item instanceof HTMLElement) || item.dataset.messageId === undefined) continue;
    const here = item.dataset.messageId === String(stop);
    if (here) {
      for (const el of Array.from(item.querySelectorAll<HTMLElement>('[data-roved]'))) {
        el.removeAttribute('tabindex');
        el.removeAttribute('data-roved');
      }
    } else {
      for (const el of Array.from(item.querySelectorAll<HTMLElement>(tabbable))) {
        if (el.tabIndex < 0 || el.closest('.thread-view') !== null) continue;
        el.setAttribute('tabindex', '-1');
        el.setAttribute('data-roved', '');
      }
    }
  }
}

// How close to the bottom still counts as being at it, in pixels.
const nearBottom = 24;
const feedRows = ':scope > .messages > li[data-message-id]';
type FeedPosition = { readonly id: string; readonly offset: number; readonly scrollTop: number };
type ClickedRow = { readonly id: string; readonly height: number };

function nearEnd(log: HTMLElement): boolean {
  return log.scrollHeight - log.clientHeight - log.scrollTop <= nearBottom;
}

function endOfLog(log: HTMLElement): number {
  return Math.max(0, log.scrollHeight - log.clientHeight);
}

// The message at the top of the log's view, its offset below the log's top,
// and how far the log is scrolled. Only the log's own rows count: an expanded
// thread repeats ids inside its root's row. Rows are in document order, so a
// binary search finds it.
function topOfView(log: HTMLElement): FeedPosition | null {
  const rows = log.querySelectorAll<HTMLElement>(feedRows);
  const top = log.getBoundingClientRect().top;
  const row = rows[endsBelow(rows, top)];
  if (row === undefined) return null;
  return { id: row.dataset.messageId ?? '', offset: row.getBoundingClientRect().top - top, scrollTop: log.scrollTop };
}

// The index of the first row that ends below a line, or of the last row.
function endsBelow(rows: NodeListOf<HTMLElement>, line: number): number {
  let lo = 0;
  let hi = rows.length - 1;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if ((rows[mid]?.getBoundingClientRect().bottom ?? 0) > line) hi = mid;
    else lo = mid + 1;
  }
  return lo;
}

// Every message in view, so that the place can be found again when some of
// them are gone. The one cut by the top comes last, and so does the first of
// the log, which loses its name line when more is read above it.
function rowsInView(log: HTMLElement): readonly FeedPosition[] {
  const all = log.querySelectorAll<HTMLElement>(feedRows);
  const { top } = log.getBoundingClientRect();
  const { scrollTop } = log;
  const rows: FeedPosition[] = [];
  const start = endsBelow(all, top);
  for (let i = start; i < all.length; i++) {
    const offset = (all[i]?.getBoundingClientRect().top ?? 0) - top;
    if (rows.length > 0 && offset >= log.clientHeight) break;
    rows.push({ id: all[i]?.dataset.messageId ?? '', offset, scrollTop });
  }
  const first = rows[0];
  return first !== undefined && (first.offset < 0 || start === 0) ? [...rows.slice(1), first] : rows;
}

// Puts the view back to the first of these messages that is still there. With
// none of them left, the next newer message takes the place they had.
function restoreRows(log: HTMLElement, rows: readonly FeedPosition[]) {
  const held = rows.find((row) => offsetOf(log, row.id) !== null);
  if (held !== undefined) {
    restoreView(log, held);
    return;
  }
  const gone = rows[0];
  if (gone === undefined) return;
  const next = Array.from(log.querySelectorAll<HTMLElement>(feedRows)).find((row) => Number(row.dataset.messageId) > Number(gone.id));
  if (next === undefined) log.scrollTop = log.scrollHeight;
  else restoreView(log, { ...gone, id: next.dataset.messageId ?? '', offset: Math.max(0, gone.offset) });
}

function feedRow(log: HTMLElement, id: string): HTMLElement | null {
  return log.querySelector<HTMLElement>(`:scope > .messages > li[data-message-id="${id}"]`);
}

// How far a message starts below the top of the view, or null without it.
function offsetOf(log: HTMLElement, id: string): number | null {
  const row = feedRow(log, id);
  return row === null ? null : row.getBoundingClientRect().top - log.getBoundingClientRect().top;
}

function clickHoldsView(log: HTMLElement, click: ClickedRow | null, below: number): boolean {
  if (click === null) return false;
  const row = feedRow(log, click.id);
  if (row === null) return false;
  const { top, height } = row.getBoundingClientRect();
  const start = top - log.getBoundingClientRect().top;
  return height > click.height && start >= 0 && start < below;
}

function restoreView(log: HTMLElement, held: FeedPosition | null) {
  const offset = held === null ? null : offsetOf(log, held.id);
  if (held !== null && offset !== null && offset !== held.offset) log.scrollTop += offset - held.offset;
}

// Whether the reader is writing in the log: the focus is in the editor of a
// message or in an open thread's reply box, and that is in view.
function writingIn(log: HTMLElement): boolean {
  const box = document.activeElement?.closest('.message-editor, .thread-view textarea');
  if (box == null || !log.contains(box)) return false;
  const { top, bottom } = box.getBoundingClientRect();
  const view = log.getBoundingClientRect();
  return bottom > view.top && top < view.bottom;
}

// Find the first message starting below the viewport. Day labels, pending
// sends and copies of replies in an expanded thread are not additional rows.
function messagesBelow(log: HTMLElement): number {
  const rows = log.querySelectorAll<HTMLElement>(feedRows);
  const bottom = log.getBoundingClientRect().top + log.clientTop + log.clientHeight;
  let lo = 0;
  let hi = rows.length;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if ((rows[mid]?.getBoundingClientRect().top ?? 0) < bottom) lo = mid + 1;
    else hi = mid;
  }
  const below = rows.length - lo;
  if (below > 0) return below;
  // The newest message can start on screen but extend well below it.
  // A reaction update can extend an already visible message. Stop at the
  // reaction bar so it doesn't add a Jump to latest row that moves the chip
  // when the reader scrolls it into view to tap.
  // The editor's growth is not a newer message either (issue #3123): the
  // editor scrolls itself into view, Save and Cancel included.
  if (rows[rows.length - 1]?.classList.contains('editing') === true) return 0;
  const reactions = rows[rows.length - 1]?.querySelector(':scope > .reaction-controls > .reactions');
  const end = reactions?.getBoundingClientRect().top ?? newestEnd(log);
  return end !== null && end > bottom + 1 ? 1 : 0;
}

// Where the newest message's own text ends, on screen: an expanded thread
// under it is separate from its channel row. Null with no message.
function newestEnd(log: HTMLElement): number | null {
  const rows = log.querySelectorAll<HTMLElement>(feedRows);
  const newest = rows[rows.length - 1];
  if (newest === undefined) return null;
  // The thread is drawn into its slot (issue #2685).
  const thread = newest.querySelector<HTMLElement>(':scope > .thread-slot .thread-view');
  return thread?.getBoundingClientRect().top ?? newest.getBoundingClientRect().bottom;
}

// Rows is the log's messages and notices. It is a component of its own so that
// what it draws from is its props and nothing else: while they stay the same,
// as they do for a key typed in a message box, none of it is gone through
// again (issue #3817).
const Rows = memo(function Rows({ list, items, chat, stop, linkedId, unreadId, divider, replyCounts, isCollapsed, reveal, people, nets, viewer, channel, today, sentMark, openThread, threadAnchor, inlineThread, inlineThreadOpen, notices, editable, editing, editor, onEdit, onOpenThread, onConfirming, onUnauthorized }: {
  readonly list: RefObject<HTMLOListElement | null>;
  readonly items: readonly TimelineItem[];
  readonly chat: ChannelChat;
  // The log's one tab stop (issue #1040).
  readonly stop: number | null;
  // The message a link goes to, when its row here is the one to show.
  readonly linkedId: number | undefined;
  readonly unreadId: number | null;
  readonly divider: Ref<HTMLDivElement>;
  readonly replyCounts: ReadonlyMap<number, number>;
  readonly isCollapsed: (message: MessageV2) => boolean;
  readonly reveal: (id: number) => void;
  readonly people: ReadonlyMap<number, Person>;
  readonly nets: ReadonlyMap<number, string>;
  readonly viewer: number;
  readonly channel: string;
  readonly today: number;
  readonly sentMark: number | null;
  readonly openThread: number | null;
  // The row the open thread is drawn in, and where.
  readonly threadAnchor: number | null;
  readonly inlineThread: ReactNode;
  readonly inlineThreadOpen: boolean;
  readonly notices: ReadonlyMap<number, string>;
  readonly editable: (message: MessageV2) => boolean;
  // The message being edited here, and its editor.
  readonly editing: number | undefined;
  readonly editor: ReactNode;
  readonly onEdit: ((id: number) => void) | undefined;
  readonly onOpenThread: (id: number, from: HTMLElement) => void;
  readonly onConfirming: (id: number, open: boolean) => void;
  readonly onUnauthorized: (() => void) | undefined;
}) {
  // Whenever the rows are drawn, before paint: new controls (an editor, a
  // thread) join the order only in the stop message. The conversation does it
  // for the first rows, which are drawn before the list is there to go
  // through, and watches for controls a row mounts by itself.
  useLayoutEffect(() => {
    if (list.current !== null) syncStops(list.current, stop);
  });
  return items.map((item, i) => {
    const previous = items[i - 1];
    const previousAt = previous === undefined ? undefined : previous.kind === 'message' ? previous.message.created_at : previous.notice.created_at;
    if (item.kind === 'notice') {
      const { notice } = item;
      return <Fragment key={`notice-${String(notice.id)}`}>
        {!sameLocalDay(previousAt, notice.created_at) ? <DayDivider at={notice.created_at} /> : null}
        <ChannelNotice notice={notice} />
      </Fragment>;
    }
    const { message } = item;
    // A notice between two messages starts a new run of them.
    const before = previous?.kind === 'message' ? previous.message : undefined;
    const startsDay = !sameLocalDay(previousAt, message.created_at);
    const sentInThread = threadAnchor !== null && (message.id === openThread || message.thread_root_id === openThread);
    const collapsed = isCollapsed(message);
    const root = collapsed || message.thread_root_id === undefined ? undefined : chat.byId.get(message.thread_root_id) ?? null;
    return <Fragment key={message.id}>
      {startsDay ? <DayDivider at={message.created_at} /> : null}
      {message.id === unreadId ? (
        <li className="new-messages-row" role="presentation">
          <div ref={divider} className="new-messages" role="separator" aria-label="New messages">New messages</div>
        </li>
      ) : null}
      <Row
        highlighted={message.id === linkedId}
        stop={message.id === stop}
        onConfirming={onConfirming}
        reactionNavigation
        replies={replyCounts.get(message.id) ?? 0}
        {...(root === undefined ? {} : { root: root !== null && isCollapsed(root) ? 'blocked' : root })}
        message={message}
        onShow={collapsed ? reveal : undefined}
        people={people}
        nets={nets}
        viewer={viewer}
        channel={channel}
        today={today}
        sent={message.id === sentMark && !sentInThread}
        cont={!startsDay && message.id !== unreadId && continues(before, message)}
        onUnauthorized={onUnauthorized}
        onReply={onOpenThread}
        onOpenThread={onOpenThread}
        threadOpen={inlineThreadOpen && message.thread_root_id === openThread}
        onEdit={editable(message) ? onEdit : undefined}
        notice={notices.get(message.id) ?? null}
        editor={message.id === editing ? editor : undefined}
        thread={message.id === threadAnchor ? inlineThread : null}
      />
    </Fragment>;
  });
});

// The open channel: its messages in id order, and the box to write in.
export function Conversation({
  feedRef,
  highlightedId = null,
  highlightRequest = 0,
  channelId,
  channel,
  topic,
  chat,
  live,
  rereading = false,
  people: members,
  nets,
  viewer,
  draft,
  target,
  monitored,
  onDraft,
  onTarget,
  onSend,
  onReplySend,
  onRetrySend,
  onDismissSend,
  onLoadOlder,
  reading,
  onReload,
  onBottom,
  onUnauthorized,
  onSearch,
  onEdited,
  onEditFinal,
  historyBounded = false,
  visibility,
  archived = false,
  announcementOnly = false,
  density = '',
  openingMark = null,
}: {
  readonly highlightedId?: number | null;
  // Counts requests to show highlightedId: a repeat goes to it again.
  readonly highlightRequest?: number;
  // The read mark captured when this channel opened, held for this visit.
  readonly openingMark?: number | null;
  // The channel is archived (issue #844): it opens read-only. History, search
  // and threads read as before; the composer is replaced by one line.
  readonly archived?: boolean;
  readonly announcementOnly?: boolean;
  // The chat density in force (issue #1497); a change of it keeps the reader's place.
  readonly density?: string;
  // The viewer's own membership here has a history bound (history_after), so
  // what was said before they joined is not shown (issue #1034). False when
  // it has none or is not known yet: the page never claims hiding it cannot see.
  readonly historyBounded?: boolean;
  // The channel's visibility (issue #991): a private one has a lock before its
  // name. Drawn from this alone, never from how many are in the channel.
  readonly visibility?: ChannelVisibility;
  // The channel's id, for keeping an open edit across a reload (issue #1039);
  // without it nothing is kept.
  readonly channelId?: number;
  readonly channel: string;
  readonly topic?: string;
  readonly chat: ChannelChat;
  readonly live: LiveStatus;
  // Open, but messages further up may be out of date still (issue #3815).
  readonly rereading?: boolean;
  readonly people: ReadonlyMap<number, Person>;
  readonly nets: ReadonlyMap<number, string>;
  readonly viewer: number;
  readonly draft: string;
  readonly target: Target;
  readonly monitored: ReadonlySet<number>;
  readonly onDraft: (text: string) => void;
  readonly onTarget: (action: TargetAction) => void;
  readonly onSend: (body: string, audience: Audience | undefined, attachments?: readonly DraftAttachment[]) => void;
  readonly onReplySend: (body: string, root: number, audience: Audience | undefined) => void;
  readonly onRetrySend: (localId: number) => void;
  readonly onDismissSend: (localId: number) => void;
  readonly onLoadOlder: () => void;
  // Where this says which messages the reader needs, when they are read again
  // after a break (issue #3815).
  readonly reading?: Reading;
  readonly onReload: () => void;
  // Told whether the reader is at the newest message, whenever that changes.
  readonly onBottom: (atBottom: boolean) => void;
  readonly feedRef?: Ref<HTMLDivElement>;
  readonly onUnauthorized?: () => void;
  readonly onSearch?: () => void;
  // An edit of the viewer's own message saved (issue #845): the server's copy,
  // for the page to hold. Without it nothing here offers Edit.
  readonly onEdited?: (message: MessageV2) => void;
  // A refusal ended a message's edits for good (issue #1031).
  readonly onEditFinal?: (id: number) => void;
}) {
  // Whoever wrote here and is not in the member list is named by the
  // channel's authors route (design §13.5); the composer's mention candidates
  // stay the member list alone.
  const authorIds = useMemo(() => [...new Set([...chat.byId.values()].filter((m) => m.guest_author === undefined).map((m) => m.author_id))], [chat.byId]);
  const people = useAuthorNames(channel, authorIds, members, onUnauthorized, channelId);
  // Typing (issue #1829): what the person types is said to the audience the
  // message would go to. Leaving the channel or choosing another audience says
  // they stopped; nothing is said again until they type.
  const typing = useTyping();
  const typingTo = typing?.sender;
  const targetAudience = audienceOf(target);
  const targetScope = audienceScope(targetAudience);
  useEffect(() => () => { typingTo?.stop(); }, [typingTo, targetScope]);
  // In a break the boxes stay open and sending waits (issue #3811): nothing is
  // said then, of the channel's draft or of a thread's.
  useEffect(() => { typingTo?.connected(live === 'open'); }, [typingTo, live]);
  // A message come in ends its author's line, without waiting for the word
  // that they stopped. What was already here when the channel opened does not.
  const lastSaid = useRef<number | null>(null);
  const board = typing?.board;
  useEffect(() => {
    if (chat.history !== 'ready') return;
    const before = lastSaid.current;
    lastSaid.current = Math.max(before ?? 0, lastId(chat));
    if (before === null) return;
    for (const m of chat.byId.values()) if (m.id > before) board?.said(m.channel_id, m.thread_root_id ?? null, m.author_id);
  }, [chat, board]);
  const { isCollapsed, reveal } = useMessageVisibility();
  const log = useRef<HTMLDivElement>(null);
  // The last measured end while following, or null when reading back.
  const followedEnd = useRef<number | null>(0);
  const wheel = useWheelAhead();
  // Where the reader was before older messages were drawn above them, and the
  // oldest id then: the anchor is spent when the oldest changes, not on the
  // renders in between (the request starting).
  const anchor = useRef<{ readonly height: number; readonly top: number; readonly oldest: number } | null>(null);
  const seen = useRef('');
  // The message at the top of the view and how far below the log's top it
  // sits, kept as the reader scrolls, so a change of chat density (which
  // changes every message's height) can put that message back.
  const view = useRef<FeedPosition | null>(null);
  // The messages in view when some were last read again after a break, until
  // the view is put back. That is due once what was read is drawn, and waits
  // while the log is not on screen. A scroll or a change of the log's size
  // before then is noted too.
  const place = useRef<{ readonly rows: readonly FeedPosition[]; readonly due: boolean } | null>(null);
  const shownDensity = useRef(density);
  // The log's size as the observer below last handled it; null before it
  // has, or without one.
  const sized = useRef<{ readonly width: number; readonly height: number } | null>(null);
  // The height of the log's rows, as that observer last handled it.
  const sizedRows = useRef(0);
  // The message the reader clicked in, until the frame after has been drawn.
  const clicked = useRef<ClickedRow | null>(null);
  // The reader's place in the open thread, and how far below the top of the
  // view it was when last looked at.
  const threadPlace = useRef<{ readonly place: ThreadPlace; readonly seen: number } | null>(null);
  const [newer, setNewer] = useState(0);
  // onBottom as of the last render, for the resize observer.
  const reportBottom = useRef(onBottom);
  useLayoutEffect(() => {
    reportBottom.current = onBottom;
  });
  const setFollowing = useCallback((el: HTMLDivElement, following: boolean) => {
    followedEnd.current = following ? endOfLog(el) : null;
    el.toggleAttribute('data-following', following);
  }, []);
  const canFollow = useCallback((el: HTMLDivElement) => {
    const previous = followedEnd.current;
    if (previous === null) return false;
    // The browser can clamp to the end of a taller log before a second
    // resize makes it shorter again. Use the near-end distance at the old
    // or new size, even if the scroll event has yet to fire.
    const near = () => Math.min(previous, endOfLog(el)) - el.scrollTop <= nearBottom;
    if (near()) {
      if (wheel.from(0) <= nearBottom) return true;
      // The log got taller, or its rows shorter, and the browser moved it to
      // the new end: nothing of the turn has come yet that following undoes.
      if (endOfLog(el) < previous && endOfLog(el) - el.scrollTop <= 1) return true;
      wheel.otherwise(() => {
        if (!el.isConnected || !near() || writingIn(el)) return;
        el.scrollTop = el.scrollHeight;
        // Already at the end, it does not scroll, and no event says so.
        setFollowing(el, true);
        view.current = topOfView(el);
        reportBottom.current(true);
      });
    }
    view.current = topOfView(el);
    setFollowing(el, false);
    reportBottom.current(false);
    return false;
  }, [setFollowing, wheel]);
  const followEnd = useCallback((el: HTMLDivElement) => {
    if (!canFollow(el)) return false;
    el.scrollTop = el.scrollHeight;
    setFollowing(el, true);
    view.current = topOfView(el);
    return true;
  }, [canFollow, setFollowing]);
  // The cue takes its own space below the log, so taking it away moves the
  // rows. While any press is down in the feed (the log, the cue and an
  // inline thread) it stays, and goes once the last of them, and the click it
  // makes, is over: reaching the bottom in the same frame as a press, as a
  // scroll into view before a tap does, must not move the pressed control out
  // from under it. Presses are counted by pointer, so a release elsewhere
  // ends none of them; leaving the page ends them all.
  const presses = useRef(new Set<number>());
  const heldCue = useRef(false);
  const feedWrap = useRef<HTMLDivElement>(null);
  const updateNewer = useCallback((el: HTMLDivElement) => {
    const next = followedEnd.current !== null || el.clientHeight === 0 ? 0 : messagesBelow(el);
    heldCue.current = next === 0 && presses.current.size > 0;
    if (!heldCue.current) setNewer(next);
  }, []);
  useEffect(() => {
    const settle = () => {
      if (presses.current.size > 0 || !heldCue.current) return;
      window.setTimeout(() => {
        if (log.current !== null) updateNewer(log.current);
      }, 0);
    };
    // Captured at the document: an inline thread is a portal, outside the
    // feed's React tree though inside its DOM.
    const down = (event: PointerEvent) => {
      if (event.target instanceof Node && feedWrap.current?.contains(event.target) === true) presses.current.add(event.pointerId);
    };
    const end = (event: PointerEvent) => {
      if (presses.current.delete(event.pointerId)) settle();
    };
    const release = () => {
      presses.current.clear();
      settle();
    };
    const hidden = () => {
      if (document.visibilityState === 'hidden') release();
    };
    document.addEventListener('pointerdown', down, true);
    window.addEventListener('pointerup', end, true);
    window.addEventListener('pointercancel', end, true);
    document.addEventListener('lostpointercapture', end, true);
    window.addEventListener('blur', release);
    document.addEventListener('visibilitychange', hidden);
    return () => {
      document.removeEventListener('pointerdown', down, true);
      window.removeEventListener('pointerup', end, true);
      window.removeEventListener('pointercancel', end, true);
      document.removeEventListener('lostpointercapture', end, true);
      window.removeEventListener('blur', release);
      document.removeEventListener('visibilitychange', hidden);
    };
  }, [updateNewer]);
  const phone = usePhone();
  const [openThread, setOpenThread] = useState<number | null>(null);
  // Feed rows asking a question just now (Remove's confirmation).
  const [confirming, setConfirming] = useState<ReadonlySet<number>>(() => new Set());
  const onConfirming = useCallback((id: number, open: boolean) => {
    setConfirming((previous) => {
      if (previous.has(id) === open) return previous;
      const next = new Set(previous);
      if (open) next.add(id);
      else next.delete(id);
      return next;
    });
  }, []);
  const highlighted = highlightedId === null ? undefined : chat.byId.get(highlightedId);
  const linkedId = highlighted?.id;
  const linkedThread = highlighted?.thread_root_id;
  const feedJump = useRef<number | null>(null);
  const opener = useRef<HTMLElement | null>(null);
  const [threadHost] = useState(() => {
    const host = document.createElement('div');
    host.className = 'thread-host';
    return host;
  });
  const inlineThreadSlot = useRef<HTMLDivElement>(null);
  const [inlineSlotChange, setInlineSlotChange] = useState(0);
  const detachedThread = useRef<{ readonly focus: HTMLElement | null; readonly place: ThreadPlace | null; readonly seen: readonly PartInView[]; readonly following: boolean } | null>(null);
  // Collapsing or revealing the row can replace the slot without changing
  // the anchor. Save the view before it goes and tell the placement effect.
  const [inlineThread] = useState(() => <div className="thread-slot" ref={(slot) => {
    if (slot === null) return;
    inlineThreadSlot.current = slot;
    if (detachedThread.current !== null) setInlineSlotChange((change) => change + 1);
    return () => {
      const el = log.current;
      const pane = threadHost.querySelector<HTMLElement>('.thread-view');
      if (threadHost.parentElement === slot && el !== null && pane !== null) {
        const active = document.activeElement;
        const end = followedEnd.current;
        const following = end !== null && Math.min(end, endOfLog(el)) - el.scrollTop <= nearBottom;
        const top = el.getBoundingClientRect().top + el.clientTop;
        // The reader is in this message or its thread when its row reaches
        // above the view. With another message at the top, the log's own place
        // is the one to keep.
        const row = slot.closest('li[data-message-id]');
        const reading = row !== null && row.getBoundingClientRect().top < top && pane.getBoundingClientRect().bottom > top;
        const held = threadPlace.current?.place;
        const place = !reading || following ? null : held !== undefined && placeOffset(held, el) !== null ? held : readThreadPlace(pane, el);
        detachedThread.current = {
          focus: active instanceof HTMLElement && pane.contains(active) ? active : null,
          place,
          seen: place === null ? [] : partsUnder(place, pane, el),
          following,
        };
      }
      inlineThreadSlot.current = null;
    };
  }} />);
  const pageThreadSlot = useRef<HTMLDivElement>(null);
  const placedThread = useRef<number | null>(null);
  // Follow the reader's place in the thread as they scroll and as its rows
  // change (issue #3134). A place that has not moved is kept as it was read,
  // so the browser's own scroll anchoring, and going back and forth between
  // the layouts, add up to nothing. When the width changed it is kept even if
  // it moved: that was the rows wrapping anew, not the reader. A change of
  // height alone wraps nothing, and a phone's address bar makes one as the
  // reader scrolls.
  const followThread = useCallback((scroller: HTMLElement, rewrapped: boolean) => {
    const pane = threadHost.querySelector<HTMLElement>('.thread-view');
    const held = threadPlace.current;
    const now = held === null ? null : placeOffset(held.place, scroller);
    if (held !== null && now !== null) {
      if (rewrapped) threadPlace.current = { place: held.place, seen: now };
      if (rewrapped || Math.abs(now - held.seen) < 1) return;
    }
    const place = pane === null || !scroller.contains(pane) ? null : readThreadPlace(pane, scroller);
    const seen = place === null ? null : placeOffset(place, scroller);
    threadPlace.current = place === null || seen === null ? null : { place, seen };
  }, [threadHost]);
  const threadReturn = useRef<{ readonly root: number; readonly anchor: number | null; readonly opener: HTMLElement | null } | null>(null);
  // The replies half-typed in this channel come back from the tab's kept
  // drafts (issue #1080): text by thread root, nothing else.
  const [replyDrafts, setReplyDrafts] = useState<ReadonlyMap<number, string>>(() => {
    const kept = new Map<number, string>();
    if (channelId === undefined) return kept;
    for (const [root, text] of Object.entries(loadStored(viewer).replies[String(channelId)] ?? {})) kept.set(Number(root), text);
    return kept;
  });
  const [repliesSettled, setRepliesSettled] = useState(replyDrafts.size === 0);
  const openNow = useRef(openThread);
  const chatNow = useRef(chat);
  openNow.current = openThread;
  chatNow.current = chat;
  const finishCloseThread = useCallback((destination?: number) => {
    if (destination !== undefined) {
      feedJump.current = destination;
      opener.current = null;
      setOpenThread(null);
      return;
    }
    const open = openNow.current;
    if (open !== null) {
      const loaded = ordered(chatNow.current);
      const anchor = loaded.some((message) => message.id === open) ? open : loaded.find((message) => message.thread_root_id === open)?.id ?? null;
      threadReturn.current = { root: open, anchor, opener: opener.current };
      opener.current = null;
      setReplyDrafts((previous) => {
        const next = new Map(previous);
        next.delete(open);
        return next;
      });
    }
    setOpenThread(null);
  }, []);
  useEffect(() => {
    if (openThread !== null || threadReturn.current === null) return;
    const back = threadReturn.current;
    threadReturn.current = null;
    const list = log.current;
    const target = back.opener?.isConnected === true ? back.opener
      : list?.querySelector<HTMLElement>(`[data-message-id="${String(back.root)}"] > .message-menu > .more-actions`)
        ?? list?.querySelector<HTMLElement>(`[data-message-id="${String(back.root)}"]`)
        ?? list?.querySelector<HTMLElement>(`[data-message-id="${String(back.anchor)}"]`);
    target?.focus({ preventScroll: phone });
  }, [openThread, phone]);

  // Editing (issue #845, docs/design/message-editing.md §13.2): one editor at
  // a time, its text kept here; a line under a message an edit could not
  // reach; and the time the window is counted from, moved on when the next
  // of the viewer's messages leaves it, so Edit goes when it can no longer be
  // used.
  type EditOrigin = { readonly composer: HTMLTextAreaElement; readonly thread: number | null };
  type EditRequest = { readonly id: number; readonly origin: EditOrigin | undefined };
  // What a discard prompt lets go ahead: another edit, closing the thread,
  // a link to a feed message, or (on a phone) opening a thread.
  type EditNext = EditRequest | 'close-thread' | { readonly feed: number } | { readonly thread: number; readonly from: HTMLElement | null };
  const [edit, setEdit] = useState<{ readonly id: number; readonly text: string; readonly next: EditNext | null } | null>(null);
  const [editFocus, setEditFocus] = useState(0);
  const [notices, setNotices] = useState<ReadonlyMap<number, string>>(new Map());
  const [now, setNow] = useState(() => Date.now());
  const focusBack = useRef<number | null>(null);
  const editOrigins = useRef(new Map<number, EditOrigin>());
  const editThread = edit === null ? null : (editOrigins.current.get(edit.id)?.thread ?? null);
  // Thread history can include messages outside the channel's loaded page.
  const threadEditMessages = useRef(new Map<number, MessageV2>());
  const viewerKind = people.get(viewer)?.kind ?? null;
  useEffect(() => {
    let next = Infinity;
    for (const message of chat.byId.values()) {
      if (message.author_id !== viewer) continue;
      const ends = editEnds(message);
      if (ends >= now && ends < next) next = ends;
    }
    if (next === Infinity) return;
    const handle = window.setTimeout(() => {
      setNow(Date.now());
    }, Math.min(Math.max(0, next - Date.now()) + 1, 2 ** 31 - 1));
    return () => {
      window.clearTimeout(handle);
    };
  }, [chat.byId, viewer, now]);
  // After the editor closes, focus goes back to the message's ⋯ button, or to
  // the message when it no longer offers one (its window closed meanwhile).
  // An Up-arrow edit returns to the composer that opened it instead.
  useEffect(() => {
    const id = focusBack.current;
    if (id === null || edit !== null) return;
    focusBack.current = null;
    const composer = editOrigins.current.get(id)?.composer;
    editOrigins.current.delete(id);
    if (composer?.isConnected === true) {
      composer.focus();
      return;
    }
    const item = log.current?.querySelector<HTMLElement>(`[data-message-id="${String(id)}"]`);
    (item?.querySelector<HTMLElement>('.more-actions') ?? item)?.focus();
  }, [edit]);
  // Whether the page still offers Edit on a message beyond who and when
  // (issue #1031): not at ten known edits, nor after a final refusal.
  const editable = useCallback((message: MessageV2, at = now) => !announcementOnly && canEdit(message, viewer, viewerKind, at) && editsLeft(editsKnown(chat, message.id), chat.final.has(message.id)),
    [announcementOnly, viewer, viewerKind, now, chat]);
  const note = useCallback((id: number, line: string | null) => {
    setNotices((previous) => {
      if (line === null && !previous.has(id)) return previous;
      const next = new Map(previous);
      if (line === null) next.delete(id);
      else next.set(id, line);
      return next;
    });
  }, []);
  const heldForEdit = useCallback((id: number) => {
    const held = chatNow.current.byId.get(id);
    const fetched = threadEditMessages.current.get(id);
    return fetched !== undefined && (held === undefined || isLater(fetched, held)) ? fetched : held;
  }, []);
  const acceptEdit = (request: EditRequest) => {
    const message = heldForEdit(request.id);
    if (edit !== null) editOrigins.current.delete(edit.id);
    if (message === undefined) {
      setEdit(null);
      return;
    }
    if (request.origin === undefined) editOrigins.current.delete(request.id);
    else editOrigins.current.set(request.id, request.origin);
    note(request.id, null);
    setEdit({ id: request.id, text: message.body, next: null });
  };
  const startEdit = (id: number, origin?: EditOrigin) => {
    if (edit?.id === id) {
      // Re-entering the same edit preserves its text and surface.
      setEditFocus((previous) => previous + 1);
      return;
    }
    if (heldForEdit(id) === undefined) return;
    const request = { id, origin };
    const was = edit === null ? undefined : heldForEdit(edit.id);
    if (edit !== null && was !== undefined && edit.text !== was.body) {
      setEdit({ ...edit, next: request });
      return;
    }
    acceptEdit(request);
  };
  const closeThread = (destination?: number) => {
    if (edit !== null && editThread === openNow.current) {
      const was = heldForEdit(edit.id);
      if (was !== undefined && edit.text !== was.body) {
        setEdit({ ...edit, next: destination === undefined ? 'close-thread' : { feed: destination } });
        return;
      }
      editOrigins.current.delete(edit.id);
      setEdit(null);
    }
    finishCloseThread(destination);
  };
  // On a phone an open thread is a view of its own that covers the feed
  // (issue #2685). The feed keeps nothing that needs the reader while it is
  // covered: a question asked there (Remove's confirmation) is answered
  // first, an edit left open there closes first (a changed one asks), a
  // pending Jump to first unread gives way, and anything that goes to a feed
  // message closes the thread first.
  const showThread = (id: number, from: HTMLElement | null) => {
    const asking = phone ? confirming.values().next().value : undefined;
    if (asking !== undefined) {
      log.current?.querySelector<HTMLElement>(`:scope > .messages > [data-message-id="${String(asking)}"] .member-confirm .actions > button:last-child`)?.focus();
      return;
    }
    if (phone && edit !== null && editThread !== id) {
      const was = heldForEdit(edit.id);
      if (was !== undefined && edit.text !== was.body) {
        setEdit({ ...edit, next: { thread: id, from } });
        return;
      }
      editOrigins.current.delete(edit.id);
      setEdit(null);
    }
    if (phone) setJumpUnread(false);
    opener.current = from;
    setOpenThread(id);
  };
  const openFrom = (id: number, from: HTMLElement) => {
    if (openThread === id) {
      const heading = threadHost.querySelector<HTMLHeadingElement>('.thread-head > h3');
      if (heading !== null) focusThreadStart(heading);
    }
    showThread(id, from);
  };
  // What a row calls: the same two functions for as long as this is open, each
  // doing what it would as of the last render.
  const rowCalls = useRef({ startEdit, openFrom });
  useLayoutEffect(() => {
    rowCalls.current = { startEdit, openFrom };
  });
  const editRow = useCallback((id: number) => { rowCalls.current.startEdit(id); }, []);
  const openRow = useCallback((id: number, from: HTMLElement) => { rowCalls.current.openFrom(id, from); }, []);
  const followLink = useEffectEvent((id: number, thread: number | undefined) => {
    if (thread === undefined) {
      if (phone && openThread !== null) closeThread(id);
      else feedJump.current = id;
      return;
    }
    if (thread === openThread) {
      // Asked again for a reply already shown: go to it again.
      const row = threadHost.querySelector<HTMLElement>(`.thread-view > .messages > [data-message-id="${String(id)}"]`);
      row?.scrollIntoView({ block: 'center', behavior: 'instant' });
      row?.focus({ preventScroll: true });
    }
    showThread(thread, null);
  });
  useEffect(() => {
    if (linkedId !== undefined) followLink(linkedId, linkedThread);
  }, [linkedId, linkedThread, highlightRequest]);
  const closeEdit = useCallback((id: number) => {
    focusBack.current = id;
    setEdit((current) => (current?.id === id ? null : current));
  }, []);

  // Choose the newest own message first, then check eligibility: an expired,
  // removed or exhausted newest message must never expose an older one.
  const editLast = (messages: readonly MessageV2[], composer: HTMLTextAreaElement, thread: number | null = null): boolean => {
    if (onEdited === undefined || archived || live !== 'open') return false;
    let newest: MessageV2 | undefined;
    for (const message of messages) {
      if (message.author_id === viewer && (newest === undefined || message.id > newest.id)) newest = message;
    }
    if (newest === undefined || !editable(newest, Date.now())) return false;
    if (thread !== null) threadEditMessages.current.set(newest.id, newest);
    startEdit(newest.id, { composer, thread });
    return true;
  };
  const editorFor = (message: MessageV2, onSaved?: (saved: MessageV2) => void): ReactNode => {
    if (announcementOnly || edit?.id !== message.id || onEdited === undefined) return undefined;
    return (
      <MessageEditor
        message={message}
        focusRequest={editFocus}
        channel={channel}
        label={`Edit ${messageName(message, people)}`}
        text={edit.text}
        onText={(text) => {
          setEdit((current) => (current?.id === message.id ? { ...current, text } : current));
        }}
        onCancel={() => {
          closeEdit(message.id);
        }}
        onSaved={(saved) => {
          if (threadEditMessages.current.has(saved.id)) threadEditMessages.current.set(saved.id, saved);
          onSaved?.(saved);
          onEdited(saved);
          closeEdit(message.id);
        }}
        onGone={(line) => {
          note(message.id, line);
          closeEdit(message.id);
        }}
        onUnauthorized={onUnauthorized}
        atLimit={editsKnown(chat, message.id) >= MAX_MESSAGE_EDITS}
        onFinal={() => { onEditFinal?.(message.id); }}
        discard={edit.next === null ? undefined : {
          onDiscard: () => {
            const next = edit.next;
            if (next === null) return;
            if (next === 'close-thread' || 'feed' in next || 'thread' in next) {
              editOrigins.current.delete(edit.id);
              setEdit(null);
              if (next === 'close-thread') finishCloseThread();
              else if ('feed' in next) finishCloseThread(next.feed);
              else {
                opener.current = next.from;
                setOpenThread(next.thread);
              }
            } else acceptEdit(next);
          },
          onKeep: () => {
            setEdit((current) => (current === null ? null : { ...current, next: null }));
          },
        }}
      />
    );
  };

  // An edit left open by a reload (issue #1039) reopens with its text once
  // the history and the members are here, if the message is still the
  // viewer's to edit; otherwise it is dropped. Nothing is written meanwhile.
  const savedEdit = useRef(channelId === undefined ? null : (loadStored(viewer).edits[String(channelId)] ?? null));
  const [editSettled, setEditSettled] = useState(savedEdit.current === null);
  useEffect(() => {
    const saved = savedEdit.current;
    if (saved === null || chat.history !== 'ready' || viewerKind === null) return;
    const message = chat.byId.get(saved.message);
    if (message === undefined) {
      // Not held is not gone: the message may be below the page read. While
      // the oldest held message is still inside the edit window, and older
      // ones exist, ask for them and look again; the saved text is kept.
      let oldest: MessageV2 | undefined;
      for (const held of chat.byId.values()) if (oldest === undefined || held.id < oldest.id) oldest = held;
      if (oldest !== undefined && saved.message < oldest.id && !chat.exhausted && Date.now() - Date.parse(oldest.created_at) <= editWindowMs) {
        if (chat.older === 'idle') onLoadOlder();
        return;
      }
    }
    savedEdit.current = null;
    if (message !== undefined && onEdited !== undefined && canEdit(message, viewer, viewerKind, Date.now())) {
      setEdit({ id: message.id, text: saved.text, next: null });
    }
    setEditSettled(true);
  }, [chat.history, chat.byId, chat.older, chat.exhausted, viewerKind, viewer, onEdited, onLoadOlder]);
  useEffect(() => {
    if (edit !== null && chat.byId.get(edit.id)?.removed === true) {
      focusBack.current = edit.id;
      setEdit(null);
    }
  }, [chat.byId, edit]);
  const editMessage = edit?.id ?? null;
  const editText = edit?.text ?? '';
  useEffect(() => {
    if (!editSettled || channelId === undefined) return;
    saveEdit(viewer, channelId, editMessage === null ? null : { message: editMessage, text: editText });
  }, [editSettled, channelId, viewer, editMessage, editText]);

  // Once the history is here, a kept reply whose root is not held (or is not
  // a root) is dropped without a word, and the thread of the newest root that
  // still holds one reopens, as an open edit does. Nothing is written before.
  // A kept reply reopens its thread as a person would open it, after any
  // kept edit is back; on a phone an edit in the feed keeps the feed, and
  // the reply waits in its draft.
  const restoreThread = useEffectEvent((id: number) => {
    if (phone && edit !== null && editThread !== id) return;
    showThread(id, null);
  });
  useEffect(() => {
    if (repliesSettled || !editSettled || chat.history !== 'ready') return;
    const kept = new Map<number, string>();
    for (const [root, text] of replyDrafts) {
      const held = chat.byId.get(root);
      if (held !== undefined && held.thread_root_id === undefined && text !== '') kept.set(root, text);
    }
    setReplyDrafts(kept);
    if (kept.size > 0 && openNow.current === null) restoreThread(Math.max(...kept.keys()));
    setRepliesSettled(true);
  }, [repliesSettled, editSettled, chat.history, chat.byId, replyDrafts]);
  useEffect(() => {
    if (!repliesSettled || channelId === undefined) return;
    saveReplies(viewer, channelId, replyDrafts);
  }, [repliesSettled, channelId, viewer, replyDrafts]);

  const shown = useMemo(() => ordered(chat), [chat]);
  // The channel's notices (issue #3189) within the loaded window, between the
  // messages by time. None before the history has answered: a notice is never
  // drawn above messages still to come.
  const items = useMemo(() => timeline(shown, chat.channelNotices === undefined || (chat.history !== 'ready' && shown.length === 0)
    ? []
    : noticesInWindow(chat.channelNotices.values(), shown, chat.exhausted && !chat.trimmed)), [shown, chat]);
  const pending = chat.pending.filter((send) => send.threadRootId === undefined);
  // Expanded threads share this channel timeline's mark; they deliberately
  // have no second divider or independent unread position.
  // The reducer retains the opening head across view remounts and live arrivals.
  // A fresh history load starts a new visit, even if a cached page rendered first.
  const [unreadBoundary, setUnreadBoundary] = useState<{ readonly head: number; readonly target?: number | null } | null>(null);
  if (unreadBoundary !== null && chat.history === 'loading') setUnreadBoundary(null);
  if (unreadBoundary === null && chat.history === 'ready') {
    setUnreadBoundary({ head: chat.openingHead ?? lastId(chat) });
  }
  // A held page beginning after the mark cannot prove which message was first.
  // Wait until paging crosses it (or exhausts visible history) before placing.
  if (unreadBoundary !== null && unreadBoundary.target === undefined && openingMark !== null
    && ((chat.byId.size > 0 && oldestId(chat) <= openingMark + 1) || chat.exhausted)) {
    const first = shown.find((m) => m.id > openingMark && m.id <= unreadBoundary.head && m.author_id !== viewer && m.removed !== true);
    setUnreadBoundary({ ...unreadBoundary, target: first?.id ?? null });
  }
  const unreadId = unreadBoundary?.target ?? null;
  const unreadHeld = unreadId !== null && chat.byId.has(unreadId);
  const hasUnread = openingMark !== null && unreadBoundary !== null && openingMark < unreadBoundary.head && unreadBoundary.target !== null;
  const divider = useRef<HTMLDivElement>(null);
  const [unreadVisible, setUnreadVisible] = useState(false);
  const [jumpUnread, setJumpUnread] = useState(false);
  const [unreadProblem, setUnreadProblem] = useState('');
  const sentMark = newestSent(shown, viewer, chat.sentIds);
  const today = startOfToday();
  // The message being edited in the feed, not in its thread.
  const editing = edit === null || editThread !== null ? undefined : chat.byId.get(edit.id);
  // The log's roving tab stop (issue #1040): the message last focused, else the
  // newest. A message arriving moves the stop, never focus.
  const list = useRef<HTMLOListElement>(null);
  const [lastFocused, setLastFocused] = useState<number | null>(null);
  const stop = lastFocused !== null && shown.some((message) => message.id === lastFocused) ? lastFocused : shown.at(-1)?.id ?? null;
  const stopNow = useRef(stop);
  stopNow.current = stop;
  useLayoutEffect(() => {
    if (list.current !== null) syncStops(list.current, stopNow.current);
  }, []);
  // Controls that mount later on their own (an image's button once it loads).
  useEffect(() => {
    const el = list.current;
    if (el === null || typeof MutationObserver !== 'function') return;
    const watch = new MutationObserver(() => {
      syncStops(el, stopNow.current);
    });
    watch.observe(el, { childList: true, subtree: true });
    return () => {
      watch.disconnect();
    };
  }, []);
  // The top-level message an element is in, if any (not a thread's own).
  function itemOf(target: EventTarget | null): HTMLElement | null {
    let el = target instanceof Element ? target : null;
    while (el !== null && el.parentElement !== list.current) el = el.parentElement;
    return el instanceof HTMLElement && el.dataset.messageId !== undefined ? el : null;
  }
  function onItemKey(event: KeyboardEvent<HTMLOListElement>) {
    if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey || event.nativeEvent.isComposing) return;
    // Only on the message itself: a text box or button inside keeps its keys.
    const item = event.target instanceof HTMLElement && event.target.parentElement === list.current ? itemOf(event.target) : null;
    if (item === null || list.current === null) return;
    const all = Array.from(list.current.children).filter((el): el is HTMLElement => el instanceof HTMLElement && el.dataset.messageId !== undefined);
    const at = all.indexOf(item);
    let to: number;
    switch (event.key) {
      case 'ArrowRight': {
        const reaction = item.querySelector<HTMLButtonElement>(':scope > .reaction-controls [data-reaction-control]:not(:disabled):not([aria-disabled="true"])');
        if (reaction !== null) { event.preventDefault(); reaction.focus(); }
        return;
      }
      case 'ArrowUp':
        to = Math.max(0, at - 1);
        break;
      case 'ArrowDown':
        to = Math.min(all.length - 1, at + 1);
        break;
      case 'Home':
        to = 0;
        break;
      case 'End':
        to = all.length - 1;
        break;
      default:
        return;
    }
    event.preventDefault();
    all[to]?.focus();
  }
  const replyCounts = useMemo(() => {
    const counts = new Map<number, number>();
    for (const held of chat.byId.values()) {
      if (held.thread_root_id !== undefined) counts.set(held.thread_root_id, (counts.get(held.thread_root_id) ?? 0) + 1);
    }
    return counts;
  }, [chat.byId]);
  const threadAnchor = openThread === null ? null : shown.some((message) => message.id === openThread) ? openThread : shown.find((message) => message.thread_root_id === openThread)?.id ?? null;
  const anchorMessage = threadAnchor === null ? undefined : chat.byId.get(threadAnchor);
  // Place the new slot in the block update itself so a closing profile card
  // can return focus to a row that is already back in the log.
  const anchorCollapsed = anchorMessage !== undefined && isCollapsed(anchorMessage);
  // The phone's thread view, unless an edit or a question in the feed needs
  // the feed (a window narrowed while one was open): the thread then stays
  // inline.
  const threadPage = phone && threadAnchor !== null && (edit === null || editThread === openThread) && confirming.size === 0;
  // A full-page thread already hides the feed. Leave its action rows in the
  // layout so the browser cannot clamp scrollTop before we save it.
  const inlineThreadOpen = threadAnchor !== null && !threadPage;
  // Recheck after a jump, before a resize observer can follow a stale bottom.
  const settleJump = useCallback(() => {
    const el = log.current;
    if (el === null || threadPage) return;
    place.current = null;
    const following = nearEnd(el);
    setFollowing(el, following);
    reportBottom.current(following);
    view.current = topOfView(el);
    updateNewer(el);
  }, [setFollowing, threadPage, updateNewer]);
  const thread = openThread === null || threadAnchor === null ? null : (
    <ThreadView
      highlightedId={highlightedId !== null && chat.byId.get(highlightedId)?.thread_root_id === openThread ? highlightedId : null}
      onJumped={settleJump}
      key={openThread}
      rootId={openThread}
      root={chat.byId.get(openThread)}
      chat={chat}
      sentMark={sentMark}
      channel={channel}
      channelId={channelId}
      live={live}
      rereading={rereading}
      archived={archived}
      announcementOnly={announcementOnly}
      people={people}
      nets={nets}
      viewer={viewer}
      draft={replyDrafts.get(openThread) ?? ''}
      onDraft={(text) => {
        setReplyDrafts((previous) => new Map(previous).set(openThread, text));
      }}
      onEditLast={(messages, composer) => editLast(messages, composer, openThread)}
      editorFor={(message, onSaved) => editThread === openThread ? editorFor(message, onSaved) : undefined}
      notices={notices}
      onClose={closeThread}
      onReplySend={onReplySend}
      onRetrySend={onRetrySend}
      onDismissSend={onDismissSend}
      onUnauthorized={onUnauthorized}
    />
  );
  const feedTopBeforeThread = useRef<number | null>(null);
  const hasOlder = canLoadOlder(chat);
  const loadingOlder = chat.older === 'loading';
  const olderHint = chat.trimmed || (!chat.exhausted && !hasOlder && shown.length > 0);
  const olderError = chat.older === 'error';
  const me = people.get(viewer) ?? { name: `#${String(viewer)}`, kind: null };
  const oldest = oldestId(chat);
  // Older history controls can grow the log without resizing the message list.
  const extent = `${String(oldest)}/${String(lastId(chat))}/${String(chat.pending.length)}/${String(hasOlder)}/${String(olderHint)}/${String(olderError)}`;

  useLayoutEffect(() => {
    const el = log.current;
    if (el === null) return;
    if (threadPage) {
      feedTopBeforeThread.current ??= el.scrollTop;
      reportBottom.current(false);
      return;
    }
    // Closing the thread puts a phone's feed back where it was when the
    // thread first covered it, through any inline spell in a wider window.
    if (threadAnchor === null && feedTopBeforeThread.current !== null) {
      if (phone) {
        el.scrollTop = feedTopBeforeThread.current;
        settleJump();
      }
      feedTopBeforeThread.current = null;
    }
  }, [phone, threadAnchor, threadPage, settleJump]);

  // Keep the same portal, including its loaded pages and controls, when its
  // slot changes or the phone's scrolling view takes over.
  useLayoutEffect(() => {
    const slot = threadPage ? pageThreadSlot.current : inlineThreadSlot.current;
    const detached = detachedThread.current;
    detachedThread.current = null;
    if (slot === null) {
      threadHost.remove();
      placedThread.current = null;
      threadPlace.current = null;
      return;
    }
    if (threadHost.parentElement === slot) {
      placedThread.current = openThread;
      return;
    }
    const el = log.current;
    const pane = threadHost.querySelector<HTMLElement>('.thread-view');
    if (el === null || pane === null || (detached === null && !threadHost.isConnected) || placedThread.current !== openThread) {
      threadPlace.current = null;
      slot.append(threadHost);
    } else {
      // Keep the line the reader was at the same distance below the top of
      // whichever view now scrolls the thread. The one read before the window
      // changed counts: by now the browser has wrapped and moved the rows.
      const from = threadPage ? el : pane;
      const held = threadPlace.current;
      const was = detached !== null ? detached.place
        : held !== null && placeOffset(held.place, from) !== null ? held.place : readThreadPlace(pane, from);
      const active = detached === null ? document.activeElement : detached.focus;
      slot.append(threadHost);
      if (active instanceof HTMLElement && pane.contains(active)) active.focus({ preventScroll: true });
      else if (threadPage && active === document.body) pane.querySelector<HTMLElement>('.thread-head > h3')?.focus({ preventScroll: true });
      // The focus was on something that went with the change, such as the reply
      // box of a message removed just now.
      else if (detached !== null && detached.focus !== null && document.activeElement === document.body) slot.closest<HTMLElement>('li[data-message-id]')?.focus({ preventScroll: true });
      const scroller = threadPage ? pane : el;
      const place = was === null || detached === null ? was : placeStillThere(was, detached.seen, pane, scroller);
      if (!threadPage && detached?.following === true) {
        el.scrollTop = el.scrollHeight;
        threadPlace.current = null;
      } else if (place !== null) {
        restoreThreadPlace(place, scroller);
        const seen = placeOffset(place, scroller);
        threadPlace.current = seen === null ? null : { place, seen };
      } else {
        threadPlace.current = null;
      }
      if (!threadPage) settleJump();
    }
    placedThread.current = openThread;
  }, [openThread, threadAnchor, threadHost, threadPage, settleJump, inlineSlotChange, anchorCollapsed]);

  useEffect(() => {
    const id = feedJump.current;
    if (threadPage || id === null) return;
    feedJump.current = null;
    const row = log.current?.querySelector<HTMLElement>(`:scope > .messages > li[data-message-id="${String(id)}"]`);
    row?.scrollIntoView({ block: 'center', behavior: 'instant' });
    row?.focus({ preventScroll: true });
    settleJump();
  });

  // What the page has read again after a break, and the place to come back to
  // when that is drawn (issue #3815).
  const wants = () => {
    const el = log.current;
    if (el === null) return { from: null, view: null };
    // What is open or has the focus, as far as it is a message of the feed.
    const needed = [threadAnchor, editThread === null ? editMessage : null, ...confirming, Number(itemOf(document.activeElement)?.dataset.messageId)]
      .filter((id): id is number => id !== null && chat.byId.has(id));
    let newestSeen: number | null = null;
    if (threadPage || !canFollow(el)) {
      if (el.clientHeight === 0) {
        // Not on screen (the search is open, say): the place noted before.
        needed.push(Number((place.current?.rows[0] ?? view.current)?.id));
      } else {
        const rows = el.querySelectorAll<HTMLElement>(feedRows);
        const { top } = el.getBoundingClientRect();
        // One view more, so that what is at the top can be put back there.
        needed.push(Number(rows[endsBelow(rows, top - el.clientHeight)]?.dataset.messageId));
        const last = endsBelow(rows, top + el.clientHeight);
        if (!threadPage && rows.length - endsBelow(rows, top) > pageSize) newestSeen = Number(rows[last]?.dataset.messageId);
      }
    }
    const ids = needed.filter(Number.isFinite);
    return { from: ids.length === 0 ? null : Math.min(...ids), view: newestSeen };
  };
  const notePlace = () => {
    const el = log.current;
    if (el === null) return;
    if (el.clientHeight > 0) {
      // A thread open in view counts before the rows after it: its own height
      // changes with the connection (the line about sending, its replies).
      const thread = itemOf(el.querySelector('.thread-view'))?.dataset.messageId;
      const rows = rowsInView(el);
      place.current = { rows: [...rows.filter((row) => row.id === thread), ...rows.filter((row) => row.id !== thread)], due: false };
    } else if (view.current !== null) {
      place.current ??= { rows: [view.current], due: false };
    }
  };
  const noteAgain = useRef(notePlace);
  useLayoutEffect(() => {
    noteAgain.current = notePlace;
    if (reading !== undefined) reading.current = { wants, note: notePlace };
  });
  useLayoutEffect(() => () => {
    if (reading !== undefined) reading.current = null;
  }, [reading]);
  const putBack = useCallback((el: HTMLDivElement) => {
    if (place.current?.due !== true || el.clientHeight === 0) return;
    restoreRows(el, place.current.rows);
    place.current = null;
    view.current = topOfView(el);
  }, []);
  const drawn = useRef(chat.byId);
  useLayoutEffect(() => {
    if (drawn.current === chat.byId) return;
    drawn.current = chat.byId;
    const el = log.current;
    if (el === null || place.current === null) return;
    // This counts from the message, not from the height (the anchor).
    anchor.current = null;
    if (!threadPage && followEnd(el)) {
      place.current = null;
      return;
    }
    place.current = { ...place.current, due: true };
    putBack(el);
    // Closing the thread puts the feed back to this.
    if (threadPage) feedTopBeforeThread.current = el.scrollTop;
  }, [chat.byId, threadPage, followEnd, putBack]);

  // Runs after every render, before it is painted: keep the reader where they
  // were when older messages came in, follow new ones when they were at the
  // bottom. Jump to latest is updated after these scroll adjustments below.
  useLayoutEffect(() => {
    const el = log.current;
    if (el === null || threadPage) return;
    const held = anchor.current;
    if (held !== null && chat.older === 'error') anchor.current = null;
    else if (held !== null && oldest !== held.oldest) {
      anchor.current = null;
      el.scrollTop = held.top + (el.scrollHeight - held.height);
    }
    if (extent === seen.current) return;
    seen.current = extent;
    followEnd(el);
  });

  // A change of chat density makes every message taller or shorter without
  // changing the newest one or the log: a reader at the bottom stays there,
  // and one who has scrolled up keeps the message they were reading in view.
  useLayoutEffect(() => {
    if (threadPage || shownDensity.current === density) return;
    shownDensity.current = density;
    const el = log.current;
    if (el === null) return;
    if (followEnd(el)) return;
    restoreView(el, view.current);
  }, [density, followEnd, threadPage]);

  // A translation swapping a row's text (chat translation design §6.2) keeps
  // the reader's place as the density change above does: one at the newest
  // message stays there, one who scrolled up keeps the message they were
  // reading where it was. Called from the row's layout effect, after the DOM
  // changed and before it is painted; a browser's own scroll anchoring may
  // already have done it, and then this moves nothing.
  const keepView = useCallback(() => {
    const el = log.current;
    if (el === null || threadPage) return;
    if (followEnd(el)) return;
    restoreView(el, view.current);
  }, [followEnd, threadPage]);

  // The New messages divider is usually placed after the log has settled at
  // the newest message: the opening read mark arrives after the history, or
  // paging crosses it. The divider, and the full header its first unread
  // message then shows, add height above the view without changing the newest
  // message, so the effect above does not follow it. A reader at the bottom
  // stays there; one who has scrolled up keeps the message they were reading
  // where it was. Only Jump to first unread scrolls to the divider.
  const placedUnread = useRef<number | null>(null);
  useLayoutEffect(() => {
    if (threadPage || placedUnread.current === unreadId) return;
    placedUnread.current = unreadId;
    const el = log.current;
    if (el === null) return;
    if (followEnd(el)) return;
    restoreView(el, view.current);
  }, [followEnd, unreadId, threadPage]);

  // Measure after history, live arrivals and other renders have settled the scroll.
  // Not while a phone's thread view covers the feed (issue #2685): the cue
  // keeps its place, so Close puts the feed back exactly where it was.
  useLayoutEffect(() => {
    if (log.current !== null && !threadPage) updateNewer(log.current);
  });

  // Changes to the log's height (the whisper picker, the voice strip, a
  // share's stage) or width (which can re-wrap messages) keep a reader at the
  // newest message there. A reader who has scrolled up is left where they
  // are. Browsers without a ResizeObserver, and jsdom, keep the behaviour
  // above alone.
  useEffect(() => {
    const el = log.current;
    if (el === null || threadPage || typeof ResizeObserver !== 'function') return;
    sized.current = null;
    let frame: number | null = null;
    // The height of the thread open in the feed, as last handled.
    let threadHeight = 0;
    const followResize = () => {
      frame = null;
      const rewrapped = sized.current?.width !== el.offsetWidth;
      sized.current = { width: el.offsetWidth, height: el.clientHeight };
      followEnd(el);
      putBack(el);
      if (el.clientHeight > 0) view.current = topOfView(el);
      if (place.current?.due === false) noteAgain.current();
      followThread(el, rewrapped);
      updateNewer(el);
    };
    const watch = new ResizeObserver(() => {
      if (frame !== null) cancelAnimationFrame(frame);
      frame = null;
      // The box's width, not the content's: a classic scrollbar coming as
      // rows grow past the log's end (a thread opening) narrows clientWidth
      // without the log being resized.
      const { offsetWidth: width, clientHeight: height } = el;
      const size = sized.current;
      const heldThread = threadHeight;
      threadHeight = el.querySelector<HTMLElement>('.thread-view')?.offsetHeight ?? 0;
      sizedRows.current = list.current?.offsetHeight ?? 0;
      if (size?.width !== width || size.height !== height) {
        const previous = followedEnd.current;
        if (previous !== null && !nearEnd(el)) {
          const moved = Math.min(previous, endOfLog(el)) - el.scrollTop;
          // A small move could be a clamp or the start of a scroll. Give
          // native scrolling another frame before writing to the log.
          if (moved > 0 && moved <= nearBottom) {
            frame = requestAnimationFrame(followResize);
            return;
          }
        }
        followResize();
        return;
      }
      // Keep the visible rows steady when content grows above them. The
      // browser handles this when reading back. An opened thread stays below
      // the view, so that it is read from its start, and so does a message
      // that a click has just made too tall to show its start at the end.
      // Nothing moves under a reader who is writing in the log. Anything else
      // that grows (a picture that has loaded, a reaction, an edit) keeps a
      // reader who was at the end there (issue #3809).
      if (canFollow(el)) {
        restoreView(el, view.current);
        const below = endOfLog(el) - el.scrollTop;
        const opened = threadHeight !== heldThread || clickHoldsView(el, clicked.current, below);
        if (below > 1 && !opened) {
          if (writingIn(el)) {
            // Chrome puts back a place it noted before the reader came to the
            // end, once following ends below. A scroll makes it forget that.
            const { scrollTop } = el;
            el.scrollTop = scrollTop - 1;
            el.scrollTop = scrollTop;
          } else {
            el.scrollTop = el.scrollHeight;
          }
        }
      }
      const following = nearEnd(el);
      setFollowing(el, following);
      reportBottom.current(following);
      view.current = topOfView(el);
      followThread(el, false);
      updateNewer(el);
    });
    watch.observe(el);
    // An attachment can resize the rows without changing the log's own box.
    if (list.current !== null) watch.observe(list.current);
    // Rows can get shorter and taller again before the observer runs (a
    // picture replaces its note and has its size only then), and the browser
    // moves the scroll to the end there was in between. Remember that end: a
    // scroll further up than it is the reader's own (issue #3809).
    const changes = new MutationObserver(() => {
      if (followedEnd.current !== null) followedEnd.current = Math.min(followedEnd.current, endOfLog(el));
    });
    changes.observe(el, { childList: true, subtree: true, characterData: true });
    return () => {
      if (frame !== null) cancelAnimationFrame(frame);
      changes.disconnect();
      watch.disconnect();
      sized.current = null;
    };
  }, [canFollow, followEnd, followThread, putBack, setFollowing, threadPage, updateNewer]);

  // The phone's thread view scrolls by itself; its place is followed as the
  // log's is, by the width last handled.
  useEffect(() => {
    const pane = threadHost.querySelector<HTMLElement>('.thread-view');
    if (!threadPage || pane === null || typeof ResizeObserver !== 'function') return;
    sized.current = null;
    const scrolled = () => {
      if (sized.current?.width === pane.offsetWidth) followThread(pane, false);
    };
    const watch = new ResizeObserver(() => {
      const rewrapped = sized.current?.width !== pane.offsetWidth;
      sized.current = { width: pane.offsetWidth, height: pane.clientHeight };
      followThread(pane, rewrapped);
    });
    watch.observe(pane);
    const rows = pane.querySelector(':scope > .messages');
    if (rows !== null) watch.observe(rows);
    pane.addEventListener('scroll', scrolled, { passive: true });
    return () => {
      pane.removeEventListener('scroll', scrolled);
      watch.disconnect();
      sized.current = null;
    };
  }, [followThread, openThread, threadHost, threadPage]);

  function showOlder() {
    const el = log.current;
    if (el !== null) anchor.current = { height: el.scrollHeight, top: el.scrollTop, oldest };
    onLoadOlder();
  }

  // Visibility is relative to the scrolling log, including after resizing on
  // a phone or opening a thread. The jump remains available for unloaded rows.
  useEffect(() => {
    const root = log.current;
    const bar = divider.current;
    setUnreadVisible(false);
    if (root === null || bar === null || typeof IntersectionObserver !== 'function') return;
    const observer = new IntersectionObserver(([entry]) => {
      setUnreadVisible(entry?.isIntersecting ?? false);
    }, { root });
    observer.observe(bar);
    return () => { observer.disconnect(); };
  }, [unreadId, unreadHeld]);

  useEffect(() => {
    if (threadPage || !jumpUnread || loadingOlder || chat.history !== 'ready') return;
    if (unreadId !== null && chat.byId.has(unreadId)) {
      const el = log.current;
      const row = list.current?.querySelector<HTMLElement>(`:scope > [data-message-id="${String(unreadId)}"]`);
      if (el !== null && row !== null && row !== undefined) {
        place.current = null;
        setFollowing(el, false);
        onBottom(false);
        row.scrollIntoView({ block: 'center' });
        row.focus({ preventScroll: true });
      }
      setJumpUnread(false);
    } else if (unreadBoundary?.target === null) {
      setUnreadProblem('The first unread message is no longer available.');
      setJumpUnread(false);
    } else if (chat.older === 'error') {
      setUnreadProblem('Cannot load older messages. Try jumping again.');
      setJumpUnread(false);
    } else if (hasOlder) {
      showOlder();
    } else {
      setUnreadProblem(chat.exhausted ? 'The first unread message is no longer available.' : 'Cannot reach the first unread message: the history limit has been reached.');
      setJumpUnread(false);
    }
  });

  function jump() {
    anchor.current = null;
    place.current = null;
    setJumpUnread(false);
    const el = log.current;
    // At the end of the log, unless a tall pending send after the newest
    // message would leave that message above the view: then its end is put
    // on the bottom edge. The log is then not at its end: it does not
    // follow (the cue going, the log growing, does not move it again), and
    // nothing arriving below is taken as read.
    let following = true;
    wheel.forget();
    if (el !== null) {
      el.scrollTop = el.scrollHeight;
      const end = newestEnd(el);
      const top = el.getBoundingClientRect().top + el.clientTop;
      if (end !== null && end < top) {
        el.scrollTop -= top + el.clientHeight - end;
        following = false;
      }
      setFollowing(el, following);
    }
    setNewer(0);
    onBottom(following);
  }

  return (
    <ReactionScope key={`${String(viewer)}/${String(channelId ?? channel)}`} channel={channel} channelId={channelId ?? shown[0]?.channel_id ?? 0} ids={shown.filter((m) => m.removed !== true).map((m) => m.id)} onUnauthorized={onUnauthorized}>
      <header className="conv-head" inert={threadPage}>
        {hasUnread && !unreadVisible ? (
          <button type="button" className="jump-unread primary" disabled={jumpUnread} onClick={() => { setUnreadProblem(''); setJumpUnread(true); }}>
            {jumpUnread ? 'Loading first unread…' : 'Jump to first unread'}
          </button>
        ) : null}
        <span className="hash" aria-hidden="true">
          #
        </span>
        {visibility === 'private' ? <PrivateMark /> : null}
        <div className="channel-heading">
          <h2 id={headingId} tabIndex={-1}>
            {channel}
          </h2>
          {topic === undefined || topic === '' ? null : <p className="channel-topic">{topic}</p>}
        </div>
        {onSearch === undefined ? null : <button id="channel-search-open" type="button" onClick={onSearch}>Search</button>}
      </header>
      <div ref={feedRef} className="conversation-feed" inert={threadPage}>
      {live === 'reconnecting' || rereading ? <p className="stale banner">This conversation may be out of date</p> : null}
      <TranslationNotes channelId={channelId} />
      {chat.history === 'error' ? (
        <div className="banner problem">
          <p>Cannot load the messages</p>
          <button type="button" onClick={onReload}>
            Try again
          </button>
        </div>
      ) : null}
      <AdminApprovals channelId={channelId} viewer={viewer} people={members} onUnauthorized={onUnauthorized} />
      <div className="log-wrap" ref={feedWrap}>
      <div
        ref={log}
        className="log"
        role="log"
        aria-label="Messages"
        {...(shown.length === 0 ? { tabIndex: 0 } : {})}
        onWheel={(event) => {
          const el = event.currentTarget;
          const end = followedEnd.current ?? Infinity;
          wheel.turned(event, el, () => Math.min(followedEnd.current ?? end, endOfLog(el)) - el.scrollTop);
        }}
        onScroll={(event) => {
          if (threadPage) return;
          const el = event.currentTarget;
          const size = sized.current;
          if (followedEnd.current !== null && size !== null
            && (el.offsetWidth !== size.width || el.clientHeight !== size.height || sizedRows.current !== (list.current?.offsetHeight ?? 0))) {
            // The log or its rows have a size the observer has yet to handle.
            // Remember a clamp to a taller log before another resize can
            // shorten it. A reader's scroll away still breaks following.
            // The browser's own move up leaves the view as it was noted, to be
            // put back. A move down (an editor opening) counts.
            if (canFollow(el)) {
              followedEnd.current = Math.min(followedEnd.current, endOfLog(el));
              if (view.current === null || el.scrollTop >= view.current.scrollTop) view.current = topOfView(el);
            }
          } else {
            const following = nearEnd(el);
            setFollowing(el, following);
            onBottom(following);
            view.current = topOfView(el);
          }
          updateNewer(el);
          if (place.current?.due === false) notePlace();
          // A scroll at a width not yet handled can be the browser's own.
          if (size?.width === el.offsetWidth) followThread(el, false);
          if (el.scrollTop === 0 && hasOlder && !loadingOlder && chat.older !== 'error') showOlder();
        }}
      >
        {olderHint ? <p className="hint">older history is not loaded</p> : null}
        {olderError ? <p role="alert">Cannot load older messages</p> : null}
        {hasOlder ? (
          <button type="button" className="quiet older" disabled={loadingOlder} onClick={showOlder}>
            Load older messages
          </button>
        ) : null}
        {chat.history === 'ready' && shown.length === 0 && chat.pending.length === 0 ? (
          <div className="hint empty-conversation">
            <p>No messages here that you can see yet.</p>
            {historyBounded ? <p>Messages sent before you joined aren&apos;t shown.</p> : null}
            <p>Write a message to start.</p>
          </div>
        ) : null}
        <KeepView.Provider value={keepView}>
        <ol
          ref={list}
          className="messages"
          onClickCapture={(event) => {
            // Show can replace the row, so keep its id and height before the click.
            const row = itemOf(event.target);
            const id = row?.dataset.messageId;
            const click = row === null || id === undefined ? null : { id, height: row.getBoundingClientRect().height };
            clicked.current = click;
            if (click === null) return;
            requestAnimationFrame(() => {
              requestAnimationFrame(() => {
                if (clicked.current === click) clicked.current = null;
              });
            });
          }}
          onKeyDown={onItemKey}
          onFocus={(event) => {
            const item = itemOf(event.target);
            if (item !== null) setLastFocused(Number(item.dataset.messageId));
          }}
        >
          <Rows
            list={list}
            items={items}
            chat={chat}
            stop={stop}
            linkedId={threadPage || linkedThread !== undefined ? undefined : linkedId}
            unreadId={unreadId}
            divider={divider}
            replyCounts={replyCounts}
            isCollapsed={isCollapsed}
            reveal={reveal}
            people={people}
            nets={nets}
            viewer={viewer}
            channel={channel}
            today={today}
            sentMark={sentMark}
            openThread={openThread}
            threadAnchor={threadAnchor}
            inlineThread={inlineThread}
            inlineThreadOpen={inlineThreadOpen}
            notices={notices}
            editable={editable}
            editing={editing?.id}
            editor={editing === undefined ? undefined : editorFor(editing)}
            onEdit={onEdited === undefined ? undefined : editRow}
            onOpenThread={openRow}
            onConfirming={onConfirming}
            onUnauthorized={onUnauthorized}
          />
          {pending.map((send, i) => (
            <Pending key={`local-${String(send.localId)}`} send={send} after={pending[i - 1]?.at ?? shown.at(-1)?.created_at} me={me} nets={nets} viewer={viewer} onRetry={announcementOnly ? undefined : onRetrySend} onDismiss={onDismissSend} />
          ))}
        </ol>
        </KeepView.Provider>
      </div>
      {unreadProblem === '' ? null : (
        <div className="unread-problem">
          <p role="status">{unreadProblem}</p>
          <button type="button" onClick={() => { setUnreadProblem(''); }}>Dismiss unread notice</button>
        </div>
      )}
      {/* Not while the unread notice is up: on a short log the two would
          meet. Dismissing the notice brings the cue back (issue #2684). */}
      {newer > 0 && unreadProblem === '' ? (
        <button type="button" className="jump primary" onClick={jump}>
          Jump to latest ({newer} newer {newer === 1 ? 'message' : 'messages'})
        </button>
      ) : null}
      </div>
      {archived ? null : <TypingLine channelId={channelId} people={people} viewer={viewer} />}
      {chat.dropped > 0 ? (
        <p className="hint">
          {String(chat.dropped)} unreadable {chat.dropped === 1 ? 'message was' : 'messages were'} ignored
        </p>
      ) : null}
      {archived ? (
        <p role="status" className="hint archived-note">{archivedLine}</p>
      ) : announcementOnly ? (
        <p role="status" className="hint archived-note">{announcementLine}</p>
      ) : (
      <Composer
        channel={channel}
        threadOpen={inlineThreadOpen}
        target={target}
        nets={nets}
        monitored={monitored}
        people={members}
        viewer={viewer}
        draft={draft}
        enabled={live === 'open' || live === 'reconnecting'}
        paused={live === 'reconnecting'}
        onDraft={(text) => {
          typingTo?.edited(targetAudience === undefined ? {} : { audience: targetAudience }, text);
          onDraft(text);
        }}
        onTarget={onTarget}
        onSend={(...message) => {
          typingTo?.stop();
          onSend(...message);
        }}
        onEditLast={(composer) => editLast(shown, composer)}
        atBottom={() => {
          const el = log.current;
          wheel.forget();
          if (el !== null) {
            el.scrollTop = el.scrollHeight;
            setFollowing(el, true);
            view.current = topOfView(el);
          }
          onBottom(true);
        }}
      />
      )}
      </div>
      {thread === null ? null : <div className="thread-slot thread-page" ref={pageThreadSlot} />}
      {thread === null ? null : createPortal(thread, threadHost)}
    </ReactionScope>
  );
}
