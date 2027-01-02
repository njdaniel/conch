import { ModerationReads, ModerationScope, type ModerationOperation } from './Moderation';
// The browser client's top level: sign-in, the operator warning, then the
// lobby. The auth, connection and channels reducers hold the state; src/api.ts
// does every call and is the only code that sees the credential.
import { useCallback, useEffect, useLayoutEffect, useMemo, useReducer, useRef, useState, type ReactNode } from 'react';
import * as api from './api';
import { privateCallAPI, type PrivateCallMedia } from './calls/api';
import { platform } from './platform';
import { uploadRefusalLine, uploadWaitSeconds } from './fileSize';
import { AvatarSettings } from './AvatarSettings';
import { ChangeName } from './ChangeName';
import { ChannelDirectory } from './ChannelDirectory';
import { CreateChannel } from './CreateChannel';
import { Conversation } from './Conversation';
import { GuestVisit } from './Guest';
import { displayName, visitOf } from './guestName';
import { channelWords, Invite, refusalLine, waitWords } from './Invite';
import { InvitePanel } from './InvitePanel';
import { FirstRun } from './FirstRun';
import { Lobby } from './Lobby';
import { ReportProblem } from './Report';
import { OperatorWarning } from './OperatorWarning';
import { archivedLine, channelArchived, isArchived } from './archived';
import { channelMismatch, channelMoved, channelRef, nameMovedSendLine } from './channelTarget';
import { announcementLine, channelAnnouncementOnly, postingRestricted } from './announcement';
import { ChannelSettingsAsk } from './ChannelSettingsAsk';
import { RenameChannel } from './RenameChannel';
import { SetTopic } from './SetTopic';
import { DmContext, DmMissedCalls, useDmValue, type DmMissedCallMarks } from './dm/DmContext';
import { scopeKey } from './dm/keys';
import type { DmDraftHandoff } from './dm/sessionDrafts';
import { channelFromHash, messageFromHash, forgetChannel, hashForChannel, rememberChannel, rememberedChannel, showChannelInAddress, takeLinkFromAddress } from './route';
import type { ChannelDocV1, ChannelV0 } from './schema/channel';
import type { ChannelNoticeV1 } from './schema/generated';
import type { WhoAmIResponseV1 } from './schema/principal';
import type { ReadStateV1 } from './schema/readstate';
import { SignIn, SignInComplete } from './SignIn';
import { SignedInElsewhere } from './SignedInElsewhere';
import { YourSignIns } from './SignIns';
import { SignInLink } from './SignInLink';
import { AccountNotices, useAccountNotices } from './AccountNotices';
import { SetupChoiceCard } from './admin/SetupChoiceCard';
import { AddDevice } from './AddDevice';
import { AdminConsole } from './AdminConsole';
import { canDo, memberLine } from './admin/permissions';
import { OwnWhy } from './admin/WhyPanel';
import { ManifestReads } from './admin/AIAdminCard';
import { useManifestReadControl } from './admin/manifestReads';
import { Reauth } from './Reauth';
import { PasswordSettings, ScriptCredentialHint } from './Settings';
import { Setup } from './Setup';
import { authReducer, initialAuth, isSought, keptAcross, operatorSession } from './state/auth';
import { channelsReducer, initialChannels, type ChannelsAction } from './state/channels';
import { connectionReducer, publishConnection } from './state/connection';
import { backoff } from './state/feed';
import { ComposerAttachmentProvider, whisperNotice, type ComposerAttachmentContextValue } from './Composer';
import { clearStored, forgetChannelStored, loadStored, pruneStored, saveDrafts, savePending, storedAudience, type StoredTarget } from './state/draftStore';
import { draftFor, draftsReducer, initialDrafts, initialTargets, targetFor, targetsReducer, type Target, type TargetAction } from './state/drafts';
import type { Audience, MessageV2 } from './schema/message';
import {
  attachmentDraftsReducer,
  attachmentPayload,
  attachmentsFor,
  noDraftAttachments,
  initialAttachmentDrafts,
  normalizeAudience,
  type AttachmentDraftAction,
  type AttachmentDrafts,
  type DraftAttachment,
  type NewDraftAttachment,
} from './state/attachments';
import { attachedIds, canLoadOlder, canUploadAgain, chatFor, chatReducer, initialChat, lastId, mayBeRemovedSend, oldestId, ordered, sameSend, type ChatAction, type PendingSend } from './state/messages';
import { createSendLanes } from './state/sendLane';
import { onSettingsSignal, sendSettingsSignal } from './state/settingsTabs';
import { useLiveChannel } from './useLiveChannel';
import { Pictures, usePictures } from './pictures';
import { AvatarUnauthorized, clearAvatars } from './useAvatar';
import { useNotifications } from './useNotifications';
import { usePush } from './usePush';
import { NotificationCenter } from './NotificationCenter';
import { NotificationSettings } from './NotificationSettings';
import { SearchPanel } from './SearchPanel';
import { focusWasLost } from './pageModal';
import { useFeedVisibility, useReadState } from './useReadState';
import { useFrames } from './useFrames';
import { useChannelRefresh } from './useChannelRefresh';
import { MembersPanel } from './agents/MembersPanel';
import { CommunityMembers } from './Members';
import { useDirectoryChanged } from './useDirectoryChanged';
import { BlockedPeople, BlocksProvider, useBlocks } from './blocks';
import { personHub } from './state/personHub';
import { TranslationProvider } from './translation/context';
import { TranslationSettings } from './translation/TranslationSettings';
import { RunDetail } from './agents/RunDetail';
import { useAgents } from './agents/useAgents';
import { useNow } from './agents/useNow';
import { VoiceStatus } from './VoiceStatus';
import { VoiceKeepAliveBar } from './VoiceKeepAliveBar';
import { usePageReady } from './pageRecovery';
import { useOccupancy } from './voice/useOccupancy';
import { leaveVoice, useInVoice } from './voice/useVoice';
import { useNativeVoice } from './voice/native/useNativeVoice';
import { nativePhoneVoiceLabel } from './phone';
import { useOccupantNames } from './voice/useOccupantNames';
import { connectPrivateCall } from './voice/sdk';
import { BrowserCallControls, browserCallStart } from './calls/BrowserCallControls';
import { needsHttps } from './transport';
import { PreviewBanner } from './PreviewBanner';
import { leaveVoiceFirst, PreviewEntry } from './preview/entry';
import { PreviewControls, PreviewConversation, PreviewPanel, PreviewVoice } from './preview/PreviewParts';
import { usePreview } from './preview/usePreview';
import { AppearanceSettings } from './AppearanceSettings';
import { TypingContext, TypingSetting, type Typing } from './TypingLine';
import { TypingBoard, TypingSender, typingClock, typingOff } from './typing';
import type { TypingV1 } from './schema/generated';
import { applyAppearance, defaultAppearance, type AppearancePreferences } from './appearance';
import { canRead, unreadableLine } from './lostFiles';
import { forgetFileNames, rememberFileName, storedName } from './spoilerFiles';
import { askToShowApproval, forgetRefusals, useOpenApprovals, waitingByChannel, waitingForDecision } from './useOpenApprovals';
import type { WaitingDecision } from './NotificationCenter';
import { useTimeZone } from './time';

const noUnread: ReadonlyMap<string, number> = new Map();
const browserCallMedia: PrivateCallMedia = { connect: (_scope, grant, signal, onDisconnected) => connectPrivateCall(grant, signal, onDisconnected, browserCallStart()) };
const checkingAudience = 'Checking who this draft goes to…';
const audienceGone = 'Who this draft was for is no longer available. Choose who it goes to before sending.';

// The attachment drafts kept across a sign-in that ended: by channel id
// instead of name (issue #1067), the audience scope of each kept as it is.
interface KeptAttachments {
  readonly byChannel: Readonly<Record<number, Readonly<Record<string, readonly DraftAttachment[]>>>>;
  readonly nextClientId: number;
}

function keepAttachments(drafts: AttachmentDrafts, channels: readonly { readonly id: number; readonly name: string }[]): KeptAttachments {
  const byChannel: Record<number, Readonly<Record<string, readonly DraftAttachment[]>>> = {};
  for (const channel of channels) {
    const scopes = drafts.channels[channel.name];
    if (scopes !== undefined) byChannel[channel.id] = scopes;
  }
  return { byChannel, nextClientId: drafts.nextClientId };
}

function restoreAttachments(kept: KeptAttachments, channels: readonly { readonly id: number; readonly name: string }[], generation: number): AttachmentDrafts {
  const named: Record<string, Readonly<Record<string, readonly DraftAttachment[]>>> = {};
  for (const [id, scopes] of Object.entries(kept.byChannel)) {
    const name = channels.find((c) => String(c.id) === id)?.name;
    if (name !== undefined) named[name] = scopes;
  }
  return { channels: named, nextClientId: kept.nextClientId, generation };
}

// App is the page. A guest who creates an account (issue #713) becomes a
// member with a new credential, and every socket, session and list the page
// held was the guest's: the page starts over, as on a reload, with the
// member's credential, rather than mend each of them in place.
export function App({ origin }: { readonly origin: string }) {
  const [generation, setGeneration] = useState(0);
  const restart = useCallback(() => {
    setGeneration((n) => n + 1);
  }, []);
  return <Session key={generation} origin={origin} onRestart={restart} />;
}

function Session({ origin, onRestart }: { readonly origin: string; readonly onRestart: () => void }) {
  useTimeZone();
  const [auth, dispatchAuth] = useReducer(authReducer, undefined, () => initialAuth(api.hasToken()));
  const [connection, dispatchConnection] = useReducer(connectionReducer, 'signedOut');
  // The desktop server rail shows it on the active server's entry (#2725).
  useEffect(() => {
    publishConnection(connection);
  }, [connection]);
  useEffect(
    () => () => {
      publishConnection(null);
    },
    [],
  );
  const [channels, dispatchChannelsRaw] = useReducer(channelsReducer, initialChannels);
  const [chat, dispatchRaw] = useReducer(chatReducer, initialChat);
  const [lastPosts, setLastPosts] = useState<ReadonlyMap<number, ReadonlyMap<number, Pick<MessageV2, 'id' | 'created_at'>>>>(new Map());
  const [drafts, dispatchDrafts] = useReducer(draftsReducer, initialDrafts);
  const [targets, dispatchTargets] = useReducer(targetsReducer, initialTargets);
  const [attachmentDrafts, dispatchAttachmentsRaw] = useReducer(attachmentDraftsReducer, initialAttachmentDrafts);
  const attachmentsNow = useRef(attachmentDrafts);
  const dispatchAttachments = useCallback((action: AttachmentDraftAction) => {
    attachmentsNow.current = attachmentDraftsReducer(attachmentsNow.current, action);
    dispatchAttachmentsRaw(action);
  }, []);
  const uploadControllers = useRef(new Map<string, { readonly controller: AbortController; readonly channelId: number }>());
  const channelEpochs = useRef(new Map<number, number>());
  const originNow = useRef(origin);
  originNow.current = origin;
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      for (const upload of uploadControllers.current.values()) upload.controller.abort();
      uploadControllers.current.clear();
    };
  }, []);
  // Whether this tab has shown the audit-log notice: once per tab.
  const whisperNoted = useRef(false);
  const [attempt, setAttempt] = useState(0);
  // Why the last sign out everywhere did not happen, shown in the lobby.
  const [everywhereFailed, setEverywhereFailed] = useState<string | null>(null);
  // A sign-out is on its way: a password change waits for it (issue #2706).
  const [signingOutNow, setSigningOutNow] = useState(false);
  // The invite a person chose to sign in instead of using (issue #713): its
  // channels and who sent it, so the lobby can say if the account they
  // signed in to is not in them. Signing in uses nothing of an invite.
  const [destination, setDestination] = useState<{ readonly channels: readonly string[]; readonly inviter: string } | null>(null);
  // The newest chat state, for code that outlives a render (the socket's resume point).
  // It is moved by the same reducer in the same call as the state, so it is
  // never behind: the history is loaded and the socket opened in one tick.
  const chatNow = useRef(chat);
  const dispatchChat = useCallback((action: ChatAction) => {
    chatNow.current = chatReducer(chatNow.current, action);
    dispatchRaw(action);
  }, []);
  // The newest channel list, kept the same way: a channel renamed (issue #728)
  // is called by its new name from the moment the rename is applied, so a
  // socket frame or an answer arriving before the next render goes under it.
  const channelsNow = useRef(channels);
  const dispatchChannels = useCallback((action: ChannelsAction) => {
    channelsNow.current = channelsReducer(channelsNow.current, action);
    dispatchChannelsRaw(action);
  }, []);
  // A channel's name now, by its id.
  const nameOf = useCallback((id: number) => channelsNow.current.channels.find((c) => c.id === id)?.name ?? null, []);

  // A credential left by an earlier load of this tab is checked once it can be:
  // no answer, or a server that fails (a proxy in front answers 502 while
  // conchd restarts), says nothing about it, and is asked again (issue #3810).
  const restoring = auth.phase === 'restoring';
  const sought = auth.phase === 'restoring' ? auth.sought : undefined;
  usePageReady(!restoring);
  const [restoreAsked, setRestoreAsked] = useState(0);
  useEffect(() => {
    if (!restoring) return;
    const ended = new AbortController();
    let retry: number | undefined;
    const check = (tries: number) => {
      void api.restore(ended.signal, sought === undefined ? undefined : (who) => isSought(sought, who)).then((result) => {
        if (ended.signal.aborted) return;
        if (!result.ok) {
          if (result.failure === 'other') dispatchAuth({ type: 'elsewhere', principal: result.principal });
          else if (result.failure === 'network' || (result.failure === 'invalid' && (result.status ?? 0) >= 500)) {
            dispatchAuth({ type: 'unreachable' });
            retry = window.setTimeout(() => { check(tries + 1); }, backoff(tries));
          } else dispatchAuth({ type: 'failed', failure: result.failure });
        }
        // An operator credential found where only a member's may last is held
        // back for the warning, as at sign-in.
        else if (result.value.warn) dispatchAuth({ type: 'held', principal: result.value.principal });
        else dispatchAuth({ type: 'verified', principal: result.value.principal });
      });
    };
    check(0);
    return () => {
      ended.abort();
      window.clearTimeout(retry);
    };
  }, [restoring, sought, restoreAsked]);

  const signedIn = auth.phase === 'signedIn';
  const principal = auth.phase === 'signedIn' ? auth.principal : null;
  const whoReads = useRef(0);
  // The pictures belong to this server and account. Revoke their URLs before
  // the next session paints, including when this one unmounts on restart.
  useLayoutEffect(() => () => {
    whoReads.current++;
    clearAvatars();
  }, [origin, signedIn, principal?.id]);
  const seesDirectory = principal !== null && canDo(principal, 'see_member_directory');
  useLayoutEffect(() => seesDirectory ? clearAvatars : undefined, [seesDirectory]);
  // A temporary guest's live visit (issue #713), and how the page names the
  // person: a guest by its attribution, never by the text of its handle.
  const visit = principal === null ? null : visitOf(principal);
  // conchd keeps volumes and mutes for the sign-ins it opens DMs to: a person's
  // own. whoami says which this is, so no page asks what is known to be refused.
  const volumesKept = visit !== null ? 'guest' : principal?.capabilities?.dm === true ? 'server' : 'own_sign_in';

  // The lobby loads the caller's channels. A 401 here, or anywhere later,
  // sends the page back to sign-in. Anything else is asked again by itself:
  // no socket is open before there is a channel, so nothing else would find
  // out that the server is back (issue #3810).
  useEffect(() => {
    if (!signedIn) return;
    let live = true;
    let retry: number | undefined;
    if (attempt === 0) dispatchConnection({ type: 'started' });
    const load = (tries: number) => {
      void api.listChannels().then((result) => {
        if (!live) return;
        if (result.ok) {
          dispatchConnection({ type: 'reached' });
          dispatchChannels({
            type: 'loaded',
            channels: result.value,
            preferred: channelFromHash(window.location.hash),
            remembered: rememberedChannel(),
          });
        } else if (result.failure === 'unauthorized') {
          dispatchAuth({ type: 'unauthorized' });
        } else {
          dispatchConnection({ type: 'lost' });
          retry = window.setTimeout(() => { load(tries + 1); }, backoff(tries));
        }
      });
    };
    load(0);
    return () => {
      live = false;
      window.clearTimeout(retry);
    };
  }, [signedIn, attempt, dispatchChannels]);

  // What was being typed when a sign-in ended by itself (issue #714: an
  // operator's session runs out after an hour without use, or any
  // credential is revoked mid-sentence), kept in memory for the same person
  // signing back in, and for nobody else. A sign-out the person chose
  // forgets it.
  const keptChannels = useRef<{
    readonly principal: number;
    // By channel id, as the audiences are (issue #1039): a channel renamed,
    // or a new one given the old name, while signed out never gets the text.
    readonly drafts: Readonly<Record<number, string>>;
    // Images by channel id too, each under the audience scope it was added to
    // (issue #1067): they come back to the same channel and the same
    // audience, which is held until checked like the text's.
    readonly attachments: KeptAttachments;
    readonly pending: Readonly<Record<string, readonly PendingSend[]>>;
    // Who each channel's draft was for, by channel id (issue #1039): text
    // kept without it would come back addressed to the whole channel.
    readonly targets: Readonly<Record<number, StoredTarget>>;
  } | null>(null);
  // Whether the drafts and pending sends kept in this tab for a reload (issues
  // #1039 and #3813) have been given back; until then nothing is written, so
  // the empty start cannot overwrite them.
  const [draftsReady, setDraftsReady] = useState(false);
  // The audiences kept across a reload that are not yet checked against the
  // channel's nets and members, by channel id. Until then the draft cannot
  // be sent, and what was kept is what stays stored.
  //
  // The rule for every kept draft, across a reload and across a sign-in that
  // ended by itself: it never reaches a wider audience than the one it was
  // written for. The audience is kept through one function (storedAudience);
  // it comes back held, unsendable, until it is known to stand, and then
  // whole (the 'restore' action replaces, never merges); a choice the person
  // makes meanwhile wins and the kept one is dropped (chooseTarget). Whatever
  // comes back, from storage, from the drafts kept across a sign-in or from
  // a send a 401 gave back, is protected: Escape never changes it, and only
  // choosing the channel or a net does. When in doubt, the draft stays
  // unsendable.
  const pendingTargets = useRef(new Map<number, StoredTarget>());
  // The audience of a send whose text a 401 gave back to the composer, by
  // channel id; null is the whole channel. The text goes with the audience
  // it was sent to, never with whatever the composer shows by then.
  const returnedAudiences = useRef(new Map<number, StoredTarget | null>());
  const draftsNow = useRef(drafts);
  useEffect(() => {
    draftsNow.current = drafts;
  }, [drafts]);
  const targetsNow = useRef(targets);
  useEffect(() => {
    targetsNow.current = targets;
  }, [targets]);
  const lastSignedIn = useRef<number | null>(null);
  const endedNotice = auth.phase === 'signedOut' ? auth.notice : null;
  const kept = useRef<DmDraftHandoff['kept']['current']>({ dms: null });
  // The person's block list (issue #1832): a guest keeps none.
  const blocks = useBlocks(principal?.kind === 'human' && visit === null ? `${origin}/${String(principal.id)}` : null,
    { expectsStream: principal?.capabilities?.dm === true });
  const { dm, dmAccess, selectDm } = useDmValue(principal?.capabilities?.dm, scopeKey(origin, principal?.id ?? 0), principal?.id ?? 0, undefined, {
    kept, keepEnded: auth.phase === 'signedOut' ? keptAcross(endedNotice) : undefined,
  }, blocks.blocked);

  useEffect(() => {
    if (auth.phase === 'signedOut') {
      // Once, as the sign-in ends; the notice is the one it ended with.
      if (lastSignedIn.current !== null) {
        const typed: Record<number, string> = {};
        for (const channel of channelsNow.current.channels) {
          const text = draftsNow.current[channel.name];
          if (text !== undefined && text !== '') typed[channel.id] = text;
        }
        const files = keepAttachments(attachmentsNow.current, channelsNow.current.channels);
        const pending: Record<string, readonly PendingSend[]> = {};
        if (keptAcross(endedNotice)) {
          for (const [channel, chat] of Object.entries(chatNow.current.channels)) {
            if (chat.pending.length === 0) continue;
            pending[channel] = chat.pending.map((p): PendingSend =>
              p.phase === 'posting' || p.phase === 'reconciling' ? { ...p, status: 'unconfirmed', phase: 'unconfirmed' } : p,
            );
          }
        }
        // Each channel's audience goes with its text: one still being checked
        // is kept as it was, never as the placeholder.
        const audiences: Record<number, StoredTarget> = {};
        for (const channel of channelsNow.current.channels) {
          const returned = returnedAudiences.current.get(channel.id);
          const audience = returned !== undefined ? returned : (pendingTargets.current.get(channel.id) ?? storedAudience(targetFor(targetsNow.current, channel.name)));
          if (audience !== null) audiences[channel.id] = audience;
        }
        keptChannels.current = keptAcross(endedNotice) && (Object.keys(typed).length > 0 || Object.keys(files.byChannel).length > 0 || Object.keys(pending).length > 0)
          ? { principal: lastSignedIn.current, drafts: typed, attachments: files, pending, targets: audiences }
          : null;
        lastSignedIn.current = null;
      }
      for (const upload of uploadControllers.current.values()) upload.controller.abort();
      uploadControllers.current.clear();
      dispatchConnection({ type: 'closed' });
      dispatchChannels({ type: 'reset' });
      dispatchChat({ type: 'reset' });
      setLastPosts(new Map());
      dispatchDrafts({ type: 'reset' });
      dispatchTargets({ type: 'reset' });
      dispatchAttachments({ type: 'reset' });
      // Nothing of this person's stays readable in the tab (issue #1039),
      // unless the sign-in only could not be checked: a reload with the
      // server away leaves the drafts for when it is back.
      if (endedNotice !== 'network') clearStored();
      pendingTargets.current.clear();
      returnedAudiences.current.clear();
      setDraftsReady(false);
      setAttempt(0);
      setEverywhereFailed(null);
    }
  }, [auth.phase, dispatchChannels, dispatchChat, dispatchAttachments]);

  // Signing out forgets the invite a person signed in instead of using: the
  // next person here did not open it.
  const lastPhase = useRef(auth.phase);
  useEffect(() => {
    if (lastPhase.current === 'signedIn' && auth.phase !== 'signedIn') setDestination(null);
    lastPhase.current = auth.phase;
  }, [auth.phase]);

  const [messageLink, setMessageLink] = useState(() => messageFromHash(window.location.hash));
  const [linkNotice, setLinkNotice] = useState('');
  // Counts what was opened from outside the page's own lists: a link, Back or
  // Forward, a notification. A phone shows Chat for each (issue #3945).
  const [arrivals, setArrivals] = useState(0);
  const arrive = useCallback(() => {
    setArrivals((n) => n + 1);
  }, []);
  const [highlightedId, setHighlightedId] = useState<number | null>(null);
  // Counts requests to show a message, so asking for the one already
  // highlighted goes to it again (issue #2685).
  const [highlightRequest, setHighlightRequest] = useState(0);
  const highlight = useCallback((id: number) => {
    setHighlightedId(id);
    setHighlightRequest((n) => n + 1);
  }, []);
  // The hash names the open channel, so back, forward and a pasted link work.
  // A hash that names a channel this person cannot open is corrected to the one
  // shown, in place (F26). Message links use the same unavailable notice
  // for every inaccessible destination.
  useEffect(() => {
    if (!signedIn) return;
    function onHash() {
      const linked = messageFromHash(window.location.hash);
      setMessageLink(linked);
      if (linked !== null) setSearchOpen(false);
      setLinkNotice('');
      setHighlightedId(null);
      const name = channelFromHash(window.location.hash);
      if (name === null) return;
      arrive();
      selectDm(null);
      const held = channelsNow.current;
      if (held.selected !== null && !held.channels.some((c) => c.name === name)) {
        if (messageFromHash(window.location.hash) !== null) setLinkNotice("This message isn't available");
        showChannelInAddress(held.selected);
        return;
      }
      dispatchChannels({ type: 'select', name });
    }
    window.addEventListener('hashchange', onHash);
    return () => {
      window.removeEventListener('hashchange', onHash);
    };
  }, [signedIn, arrive, dispatchChannels, selectDm]);

  // The open channel is remembered and in the address, under its new name
  // once it is renamed.
  useEffect(() => {
    if (channels.selected === null) return;
    rememberChannel(channels.selected);
    const hash = hashForChannel(channels.selected);
    if (window.location.hash === hash || messageFromHash(window.location.hash)?.channel === channels.selected) return;
    // The address names a channel that is not this person's to open (a pasted
    // link, say): it is corrected in place, not added to the history.
    const asked = channelFromHash(window.location.hash);
    if (asked !== null && !channels.channels.some((c) => c.name === asked)) {
      if (messageFromHash(window.location.hash) !== null) setLinkNotice("This message isn't available");
      showChannelInAddress(channels.selected);
    } else {
      // Keep the history entry for Back. Only browser navigation needs to
      // fire hashchange and close a DM.
      window.history.pushState(null, '', hashForChannel(channels.selected));
      setMessageLink(null);
      setLinkNotice('');
      setHighlightedId(null);
    }
  }, [channels.selected]);

  const invalidateChannel = useCallback((id: number) => {
    channelEpochs.current.set(id, (channelEpochs.current.get(id) ?? 0) + 1);
    for (const [key, upload] of uploadControllers.current) {
      if (upload.channelId !== id) continue;
      upload.controller.abort();
      uploadControllers.current.delete(key);
    }
  }, []);

  // Everything the page keeps of a channel it can no longer open: its
  // messages, draft and audience go too, so a later channel given the same
  // name starts empty (issue #1027).
  const dropChannel = useCallback((id: number, name: string) => {
    invalidateChannel(id);
    // Any cached picture may have been visible only through this channel.
    clearAvatars();
    for (const scope of Object.keys(attachmentsNow.current.channels[name] ?? {})) {
      dispatchAttachments({ type: 'clear', channel: name, audience: audienceForScope(scope) });
    }
    dispatchChat({ type: 'forget', channel: name });
    setLastPosts((known) => {
      if (!known.has(id)) return known;
      const next = new Map(known);
      next.delete(id);
      return next;
    });
    dispatchDrafts({ type: 'forget', channel: name });
    dispatchTargets({ type: 'forget', channel: name });
    // The draft and any open edit kept for a reload go with it (issue #1039).
    pendingTargets.current.delete(id);
    if (principalNow.current !== null) forgetChannelStored(principalNow.current, id);
  }, [invalidateChannel, dispatchAttachments, dispatchChat]);

  const leftChannel = useCallback((name: string) => {
    const left = channelsNow.current.channels.find((c) => c.name === name);
    if (left !== undefined) dropChannel(left.id, left.name);
    dispatchChannels({ type: 'left', name });
  }, [dispatchChannels, dropChannel]);

  const loseChannel = useCallback((id: number, name: string) => {
    dropChannel(id, name);
    dispatchChannels({ type: 'lost', name });
  }, [dispatchChannels, dropChannel]);

  // Everything kept by the name of a channel moves to its new one (issue
  // #728); nothing is reloaded and no socket is reopened. All the renamed
  // channels at once, by id: one may have the name another had, and two may
  // have swapped theirs (issue #3723).
  const moveNames = useCallback(
    (now: ReadonlyMap<number, string>) => {
      const names = new Map<string, string>();
      const unsettled: (() => void)[] = [];
      for (const { id, name: was } of channelsNow.current.channels) {
        const name = now.get(id);
        if (name === undefined || name === was) continue;
        names.set(was, name);
        for (const send of chatFor(chatNow.current, was).pending) {
          if (send.phase !== 'posting' && send.phase !== 'reconciling') continue;
          unsettled.push(() => {
            dispatchChat({
              type: 'sendFailed',
              channel: name,
              localId: send.localId,
              outcome: 'unconfirmed',
              ...(send.requestId === undefined ? {} : { requestId: send.requestId }),
            });
          });
        }
        for (const [scope, attachments] of Object.entries(attachmentsNow.current.channels[was] ?? {})) {
          for (const attachment of attachments) {
            if (attachment.status !== 'uploading') continue;
            unsettled.push(() => {
              dispatchAttachments({
                type: 'cancelled',
                channel: name,
                audience: audienceForScope(scope),
                clientId: attachment.clientId,
                generation: attachmentsNow.current.generation,
                attempt: attachment.attempt,
              });
            });
          }
        }
        invalidateChannel(id);
      }
      dispatchChat({ type: 'renamed', names });
      dispatchDrafts({ type: 'renamed', names });
      dispatchTargets({ type: 'renamed', names });
      dispatchAttachments({ type: 'renamed', names });
      for (const settle of unsettled) settle();
    },
    [invalidateChannel, dispatchChat, dispatchAttachments],
  );

  // The slow way (issue #728): a call for a channel answered
  // channel_not_found. The list is read again and the channel found by its
  // id: under a new name, the page applies the rename; not there at all, it
  // is lost, as after a 1008. It resolves to the channel's name now, or null.
  // One read at a time for a channel: calls that fail together share it.
  //
  // A channel whose new name another one has here takes that one along: it has
  // a new name too, or is gone (issue #3723).
  const refinding = useRef(new Map<number, Promise<string | null>>());
  const refind = useCallback(
    (id: number): Promise<string | null> => {
      const asked = refinding.current.get(id);
      if (asked !== undefined) return asked;
      const reading = api.listChannels().then((result) => {
        refinding.current.delete(id);
        if (!result.ok) {
          if (result.failure === 'unauthorized') dispatchAuth({ type: 'unauthorized' });
          return null;
        }
        const held = channelsNow.current.channels;
        const names = new Map<number, string>();
        let was = held.find((c) => c.id === id);
        while (was !== undefined && !names.has(was.id)) {
          const { id: at, name } = was;
          const now = result.value.find((c) => c.id === at)?.name;
          if (now === undefined) loseChannel(at, name);
          if (now === undefined || now === name) break;
          names.set(at, now);
          was = held.find((c) => c.name === now);
        }
        if (names.size > 0) {
          moveNames(names);
          dispatchChannels({ type: 'renamed', names });
        }
        return result.value.find((c) => c.id === id)?.name ?? null;
      });
      refinding.current.set(id, reading);
      return reading;
    },
    [loseChannel, moveNames, dispatchChannels],
  );
  const refreshNow = useRef<() => void>(() => undefined);

  // A channel renamed, as the operator's own answer or the events socket says.
  // While another one here has that name, the list says what became of that.
  const renamed = useCallback(
    (id: number, name: string) => {
      const held = channelsNow.current.channels;
      if (!held.some((c) => c.id === id && c.name !== name)) return;
      if (held.some((c) => c.name === name)) {
        void refind(id).then(() => {
          if (nameOf(id) !== name) refreshNow.current();
        });
        return;
      }
      const names = new Map([[id, name]]);
      moveNames(names);
      dispatchChannels({ type: 'renamed', names });
    },
    [refind, moveNames, nameOf, dispatchChannels],
  );

  // A channel the person made or joined, which is opened. Another one here may
  // still have its name: that one has another name now, which the list tells
  // (issue #3736). Until it does, nothing kept by the name goes to the new one.
  const enterChannel = useCallback((channel: ChannelV0) => {
    const enter = () => {
      dispatchChannels({ type: 'created', channel });
    };
    const holder = () => channelsNow.current.channels.find((c) => c.name === channel.name && c.id !== channel.id);
    const other = holder();
    if (other === undefined) {
      enter();
      return;
    }
    const asked = principalNow.current;
    void refind(other.id).then(() => {
      // Signed out meanwhile, or in as somebody else.
      if (!channelsNow.current.loaded || principalNow.current !== asked) return;
      if (holder() === undefined) enter();
      else refreshNow.current();
    });
  }, [refind, dispatchChannels]);

  const onMissing = useCallback(
    (id: number) => {
      void refind(id);
    },
    [refind],
  );
  const onChannel = useCallback(
    (doc: ChannelDocV1) => {
      renamed(doc.channel_id, doc.name);
      dispatchChannels({ type: 'topic', id: doc.channel_id, topic: doc.topic });
      dispatchChannels({ type: 'settings', id: doc.channel_id, visibility: doc.visibility, default: doc.default, archivedAt: doc.archived_at, posting: doc.posting });
    },
    [renamed, dispatchChannels],
  );
  const onManages = useCallback(
    (id: number, manages: boolean) => {
      dispatchChannels({ type: 'managed', id, manages });
    },
    [dispatchChannels],
  );

  const onUnauthorized = useCallback(() => {
    dispatchAuth({ type: 'unauthorized' });
  }, []);
  const onLost = useCallback(
    (name: string) => {
      const channel = channelsNow.current.channels.find((c) => c.name === name);
      if (channel !== undefined) loseChannel(channel.id, name);
    },
    [loseChannel],
  );
  const [searchOpen, setSearchOpen] = useState(false);
  // Asks from the first-run panel for the New channel form (issue #1032).
  const [createAsks, setCreateAsks] = useState(0);
  // The quick switcher asked to show a public channel's directory row (issue #1492).
  const [browseAsk, setBrowseAsk] = useState<{ readonly n: number; readonly name: string } | undefined>(undefined);
  // A channel's ⋯ menu (issue #1135) or Add a person asked for the invite
  // panel: a count, so asking twice opens it twice, and the channel's id if
  // it came from a row. The explanation uses the current membership and settings.
  const [inviteAsk, setInviteAsk] = useState<{ readonly n: number; readonly channelId?: number } | undefined>(undefined);
  const inviteChannelId = inviteAsk?.channelId;
  const inviteChannel = inviteChannelId === undefined
    ? undefined
    : channels.channels.find((channel) => channel.id === inviteChannelId && !isArchived(channel));
  const restoreSearchFocus = useRef(false);
  useEffect(() => {
    if (searchOpen) {
      restoreSearchFocus.current = true;
      return;
    }
    if (!restoreSearchFocus.current) return;
    restoreSearchFocus.current = false;
    if (focusWasLost()) document.getElementById('channel-search-open')?.focus();
  }, [searchOpen]);
  // The one way a channel is opened: from the list, or from the voice strip.
  const onOpen = useCallback(
    (name: string) => {
      setSearchOpen(false);
      selectDm(null);
      dispatchChannels({ type: 'select', name });
    },
    [dispatchChannels, selectDm],
  );
  const getAfter = useCallback((name: string) => lastId(chatFor(chatNow.current, name)), []);
  // One older page at a time, and none past maxHeld.
  const getOldest = useCallback((name: string) => {
    const held = chatFor(chatNow.current, name);
    return held.older === 'loading' || !canLoadOlder(held) ? null : oldestId(held);
  }, []);

  const shownName = principal === null ? '' : displayName(principal);
  const selected = signedIn ? channels.selected : null;
  const currentChannel = channels.channels.find((c) => c.name === selected) ?? null;
  const channelId = currentChannel?.id ?? null;
  // The browser's own session, the events socket and what the panel and run
  // detail show from them. The member list it keeps current also names the
  // authors in the conversation.
  // The list read again and replaced (issue #1027), on the events socket's word
  // and on focus; the counts are then read again too.
  const reloadReadState = useRef<(() => void) | null>(null);
  const reloadCounts = useCallback(() => {
    reloadReadState.current?.();
  }, []);
  // Preview as member (issue #1517): one at a time, in this tab's memory. It is
  // offered to a human holding manage_members and manage_channels, not to a
  // guest's visit. The desktop carries the header through its bridge (#1540).
  const mayPreview = principal !== null && visit === null && principal.kind === 'human' && canDo(principal, 'manage_members') && canDo(principal, 'manage_channels');
  // In voice by the browser's engine or by the desktop's native helper: the
  // helper keeps capturing while a preview hides the strip, so its starting,
  // running and stopping states count as voice too.
  const browserInVoice = useInVoice();
  const nativeVoice = useNativeVoice();
  const nativeStatus = nativeVoice.view.status;
  const inVoice = browserInVoice || nativeStatus === 'starting' || nativeStatus === 'running' || nativeStatus === 'stopping';
  const preview = usePreview({ signedIn, mayPreview, inVoice, onUnauthorized });
  const previewing = preview.state.phase === 'on';
  const previewSignal = preview.signal;
  const startPreview = preview.start;
  const previewEntry = useMemo(
    () => (mayPreview ? { start: (person: { readonly id: number; readonly name: string }) => { startPreview({ id: person.id, name: person.name }); }, blocked: inVoice ? leaveVoiceFirst : null } : null),
    [mayPreview, startPreview, inVoice],
  );
  const refreshOwnChannels = useChannelRefresh({
    signedIn,
    channelsNow,
    empty: channels.loaded && channels.channels.length === 0,
    dispatchChannels,
    renamed: moveNames,
    forget: dropChannel,
    onUnauthorized,
    reloadReadState: reloadCounts,
  });
  // The content-free word that the channels changed also reads the preview again.
  const refreshChannels = useCallback(() => {
    refreshOwnChannels();
    previewSignal();
  }, [refreshOwnChannels, previewSignal]);
  refreshNow.current = refreshChannels;
  const { frames, push: pushFrame, clear: clearFrames } = useFrames();
  const onMessageFrame = useCallback((message: MessageV2) => { pushFrame({ kind: 'message', message }); }, [pushFrame]);
  const onReadStateFrame = useCallback((state: ReadStateV1) => { pushFrame({ kind: 'readState', state }); }, [pushFrame]);
  useEffect(() => {
    clearFrames();
  }, [clearFrames, signedIn, principal?.id]);
  // File ids belong to one server and one sign-in: the stored names recorded
  // from their metadata (spoilerFiles) are dropped when the session ends or is
  // replaced (sign-out, another account, another origin, unmount on restart or
  // profile switch), so none can match the next session's ids.
  useEffect(() => forgetFileNames, [origin, signedIn, principal?.id]);
  // An edited message (issue #845): the copy goes to whatever the page holds
  // of it, the open conversation and a notification alike, and is dropped
  // where nothing holds it. It is never a new message.
  const edited = useCallback((message: MessageV2) => {
    const name = nameOf(message.channel_id);
    if (name !== null) dispatchChat({ type: 'edited', channel: name, message });
  }, [nameOf, dispatchChat]);
  useEffect(() => api.watchRemovals((message) => {
    const name = nameOf(message.channel_id);
    if (name !== null) dispatchChat({ type: 'removed', channel: name, message });
    pushFrame({ kind: 'edited', message });
  }), [nameOf, pushFrame]);
  const editFinal = useCallback((id: number) => {
    if (selected !== null) dispatchChat({ type: 'editFinal', channel: selected, id });
  }, [selected, dispatchChat]);
  // A notice the server wrote into the open channel (issue #3189): held with
  // its messages and drawn between them. It is not a message, so it reaches
  // neither the notification hook nor the unread count.
  const onChannelNotice = useCallback((notice: ChannelNoticeV1) => {
    const name = nameOf(notice.channel_id);
    if (name !== null) dispatchChat({ type: 'noticesLoaded', channel: name, channelId: notice.channel_id, notices: [notice] });
  }, [nameOf, dispatchChat]);
  const onMessageEdited = useCallback((message: MessageV2) => {
    pushFrame({ kind: 'edited', message });
    edited(message);
  }, [edited, pushFrame]);
  // The server's word that the permissions changed (ADR-014 design §8.6):
  // whoami is read again, and what the console shows from them via the tick.
  const [permissionsTick, setPermissionsTick] = useState(0);
  // whoami read again, newest request wins: an answer to an earlier read that
  // arrives after a later one's is dropped, so it cannot restore older
  // permissions.
  const readWho = useCallback(() => {
    const mine = ++whoReads.current;
    void api.whoAmI().then((result) => {
      if (mine !== whoReads.current) return;
      if (result.ok) dispatchAuth({ type: 'refreshed', principal: result.value });
      else if (result.failure === 'unauthorized') dispatchAuth({ type: 'unauthorized' });
    });
  }, []);
  useLayoutEffect(() => {
    if (principal?.id === undefined) return;
    return onSettingsSignal('name', origin, principal.id, (signal) => {
      if (signal === true) readWho();
    });
  }, [origin, principal?.id, readWho]);
  const permissionsChanged = useCallback(() => {
    setPermissionsTick((n) => n + 1);
    readWho();
    previewSignal();
  }, [readWho, previewSignal]);
  const directory = useDirectoryChanged();
  const directorySignal = directory.signal;
  const directoryChanged = useCallback(() => {
    directorySignal();
    previewSignal();
  }, [directorySignal, previewSignal]);
  const [typingBoard] = useState(() => new TypingBoard(typingClock));
  const [typingServer] = useState(() => ({ unsupported: false }));
  const onTyping = useCallback((frame: TypingV1) => { typingBoard.receive(frame); }, [typingBoard]);
  const agents = useAgents({
    signedIn,
    channel: channelId === null ? null : selected,
    channelId,
    nameOf,
    viewer: principal?.id ?? 0,
    onUnauthorized,
    onChannel,
    onManages,
    onMissing,
    onReadState: onReadStateFrame,
    onMessage: onMessageFrame,
    onMessageEdited,
    onChannelNotice,
    onChannelsChanged: refreshChannels,
    onPermissionsChanged: permissionsChanged,
    onDirectoryChanged: directoryChanged,
    onBlocksChanged: blocks.signal,
    onTyping,
  });
  // Typing indicators (issue #1829). Who is typing is for the open channel,
  // and is forgotten when another is opened. What this person types is said
  // through a sender of the channel's own, which holds its audience.
  useEffect(() => () => { typingBoard.clear(); }, [typingBoard, channelId]);
  const typing = useMemo((): Typing | null => channelId === null ? null : {
    board: typingBoard,
    sender: new TypingSender(typingClock, (draft, stopped) => {
      const name = nameOf(channelId);
      return name === null ? Promise.resolve('failed') : api.sendTyping(channelRef(name, channelId), draft, stopped);
    }, typingOff, typingServer),
  }, [typingBoard, typingServer, channelId, nameOf]);
  // Each events-socket open reads the permissions again; count it so its
  // directory answer can lift a 404 stop when the signal was lost (#3843).
  const manifestReads = useManifestReadControl(signedIn, directory.tick + permissionsTick);
  // The server's word that the directory changed (issue #993): the community
  // panel, the picker and this channel's people are read again and replaced.
  // The open channel's people moved (conch.channel_members.v1): the preview
  // reads again too. Only the signal is used; the frame's own list is the
  // administrator's and is never shown in a preview.
  const membersNow = agents.members;
  const previewingNow = useRef(previewing);
  previewingNow.current = previewing;
  useEffect(() => {
    if (previewingNow.current) previewSignal();
  }, [membersNow, previewSignal]);
  const refreshMembers = agents.refreshMembers;
  const directoryMemberRead = useRef<{ tick: number; before: typeof membersNow | null }>({ tick: 0, before: null });
  useEffect(() => {
    if (principal === null || directory.tick === 0) return;
    const { tick, before } = directoryMemberRead.current;
    const newSignal = tick !== directory.tick;
    if (newSignal) {
      directoryMemberRead.current = { tick: directory.tick, before: membersNow };
      refreshMembers();
    } else if (before === null || before === membersNow) return;
    if (agents.membersFor !== channelId) return;
    // Another browser can change this account's picture or name too, and an
    // operator its name. A members frame may have arrived before the signal.
    // Otherwise check the refreshed list.
    const own = membersNow.find((member) => member.principal_id === principal.id);
    const changed = own !== undefined
      && (own.avatar_sha256 !== principal.avatar_sha256 || (own.name !== undefined && own.name !== principal.name));
    if (changed || !newSignal) directoryMemberRead.current.before = null;
    if (changed) readWho();
  }, [directory.tick, refreshMembers, readWho, principal, membersNow, agents.membersFor, channelId]);
  // With no channel open, or one this account isn't in, no list shows a change
  // made elsewhere (issue #3816): ask when the page comes to the front.
  const inOpenChannel = channelId !== null && membersNow.some((member) => member.principal_id === principal?.id);
  useEffect(() => {
    if (!signedIn || inOpenChannel) return;
    const front = () => {
      if (document.visibilityState === 'visible') readWho();
    };
    document.addEventListener('visibilitychange', front);
    window.addEventListener('focus', front);
    return () => {
      document.removeEventListener('visibilitychange', front);
      window.removeEventListener('focus', front);
    };
  }, [signedIn, inOpenChannel, readWho]);
  // The people the page knows by name, for Settings → Reports (issue #1029):
  // the open channel's members. A sender it does not know is "person #id".
  const memberNames = useMemo(() => {
    const names = new Map<number, string>();
    for (const m of agents.members) if (m.name !== undefined) names.set(m.principal_id, m.name);
    return names;
  }, [agents.members]);
  const live = useLiveChannel({
    channel: channelId === null ? null : selected,
    channelId,
    nameOf,
    me: principal === null ? { id: 0, name: '', kind: 'human' } : { id: principal.id, name: shownName, kind: principal.kind },
    members: agents.members,
    getAfter,
    getOldest,
    dispatchChat,
    dispatchConnection,
    onUnauthorized,
    onLost,
    onRenamed: renamed,
    onMissing,
  });

  // Whether the reader is at the newest message of the open channel; a channel
  // newly opened starts at it. By id, so a rename is not another channel.
  const [bottom, setBottom] = useState<{ readonly channel: number | null; readonly atBottom: boolean }>({ channel: null, atBottom: true });
  // A channel opened again starts at the bottom, whatever it was left at.
  const [bottomFor, setBottomFor] = useState(channelId);
  if (bottomFor !== channelId) {
    setBottomFor(channelId);
    setBottom({ channel: channelId, atBottom: true });
  }
  const held = selected === null ? null : chatFor(chat, selected);
  const historyMessages = held?.byId;
  const removedMessages = held?.removed;
  // History is paginated and its window is replaced on reopen or reconnect.
  // Keep the latest post seen per author for this sign-in, using only the
  // messages the server delivered to this viewer. An older post the viewer
  // has never loaded cannot supply a timestamp (issue #2703).
  useEffect(() => {
    if (channelId === null || historyMessages === undefined) return;
    setLastPosts((known) => {
      const latest = new Map(known.get(channelId));
      let changed = false;
      for (const [author, post] of latest) {
        if (removedMessages?.has(post.id) !== true) continue;
        latest.delete(author);
        changed = true;
      }
      for (const message of historyMessages.values()) {
        if (message.channel_id !== channelId || message.removed === true) continue;
        const previous = latest.get(message.author_id);
        if (previous !== undefined && previous.id >= message.id) continue;
        latest.set(message.author_id, { id: message.id, created_at: message.created_at });
        changed = true;
      }
      return changed ? new Map(known).set(channelId, latest) : known;
    });
  }, [channelId, historyMessages, removedMessages]);
  const headId = held === null ? 0 : lastId(held);
  const head = held?.byId.get(headId);
  const feed = useFeedVisibility();
  const feedReplaced = searchOpen || agents.state.detail !== null;
  const { counts: unread, openingMark } = useReadState({
    signedIn,
    channels: channels.channels,
    loaded: channels.loaded,
    open: channelId === null ? null : selected,
    paused: previewing,
    history: held?.history ?? 'idle',
    newest: head === undefined ? null : { id: head.id, author: head.author_id },
    atBottom: bottom.channel === channelId ? bottom.atBottom : true,
    feed,
    status: live.status,
    eventsLive: agents.state.link === 'live',
    frames,
    me: principal?.id ?? 0,
    onUnauthorized,
    onMissing,
    reload: reloadReadState,
  });
  // One sign-out at a time: a second click while the first is with the server
  // does nothing, and a notification click cannot open a DM during sign-out.
  const signingOut = useRef(false);
  const notifications = useNotifications({
    openChannel: feed.shown && !previewing ? channelId : null,
    signedIn,
    origin,
    principal: principal === null ? null : { id: principal.id, name: shownName },
    channels: channels.channels,
    loaded: channels.loaded,
    eventsLive: agents.state.link === 'live',
    frames,
    onOpen: (channel) => {
      arrive();
      onOpen(channel);
    },
    blocked: blocks.blocked,
    waitingForBlocks: blocks.waitingForBlocks,
    channelSettingsAllowed: principal !== null && principal.kind === 'human' && visit === null,
    dmApi: dm?.api ?? null,
    openDm: previewing ? null : dm?.inbox.state.selected ?? null,
    onOpenDm: (conversation) => {
      if (signingOut.current) return;
      arrive();
      setSearchOpen(false);
      selectDm(conversation);
    },
  });
  const { missedCalls, missedCallRead } = notifications;
  const missedCallMarks = useMemo<DmMissedCallMarks>(() => ({ pending: missedCalls, marked: missedCallRead }), [missedCalls, missedCallRead]);
  // The approvals that wait for the viewer's decision (issue #2689): the
  // page's one poll of the open approvals, shared by the open channel's
  // cards and its Agents panel. Only the channels the viewer has: the
  // server's list is already theirs, and nothing here widens it.
  const openApprovals = useOpenApprovals(signedIn && !previewing && principal !== null ? principal.id : null, onUnauthorized);
  const { decisions, decisionCounts } = useMemo(() => {
    const names = new Map(channels.channels.map((c) => [c.id, c.name]));
    const mine = waitingForDecision(openApprovals).filter((a) => names.has(a.channel_id));
    const listed: WaitingDecision[] = mine.map((a) => ({ id: a.id, title: a.title, channel: names.get(a.channel_id) ?? '' }));
    return { decisions: listed, decisionCounts: waitingByChannel(openApprovals === null ? null : { ...openApprovals, approvals: mine }) };
  }, [openApprovals, channels.channels]);
  // The viewer's permissions changed: a decision the server refused as not
  // theirs may be theirs now, so it counts again until the server says no.
  const settledViewer = principal?.id ?? null;
  useEffect(() => {
    if (settledViewer !== null && permissionsTick > 0) forgetRefusals(settledViewer);
  }, [permissionsTick, settledViewer]);
  const closeRunDetail = agents.closeRun;
  const openDecision = useCallback(
    (decision: WaitingDecision) => {
      askToShowApproval(decision.id);
      // Run detail and search are drawn in place of the conversation, so the
      // card would be hidden under them: leave them (onOpen closes search).
      if (agents.state.detail !== null) closeRunDetail();
      // Search closes too (onOpen), and must not take focus back to its
      // button from the card the person asked for.
      restoreSearchFocus.current = false;
      onOpen(decision.channel);
    },
    [onOpen, agents.state.detail, closeRunDetail],
  );
  // "Notify me when Conch is closed" (issue #1826). Only a person with a full
  // credential: the server refuses a guest and an agent.
  const push = usePush({
    signedIn,
    eligible: principal !== null && principal.kind === 'human' && visit === null,
    account: principal?.id ?? 0,
    policy: notifications.policy,
    muted: notifications.muted,
  });

  // A member's own notices (issue #2042), shown in the lobby's banner and in
  // Settings from this one state, so dismissing in one clears both.
  const accountNotices = useAccountNotices(signedIn && principal !== null && principal.kind === 'human' && visit === null, onUnauthorized);

  const now = useNow(signedIn);

  // A server that predates voice_allowed says nothing: voice, as the invite
  // panel reads it. Agents have no voice (ADR-004).
  const voiceAllowed = principal !== null && principal.voice_allowed !== false && principal.kind === 'human';
  // Whether whoami says the person may turn a camera on (ADR-015): use_camera
  // held, which the owner always does. A server that sends no permissions
  // predates the camera, and offers none. The server decides every claim.
  const cameraAllowed = voiceAllowed && principal.permissions !== undefined && canDo(principal, 'use_camera');
  // How many are in each channel's voice (issue #596): one socket for the
  // page, for the list and the strip. Never opened for someone without voice.
  const rereadVoice = useRef<(() => void) | null>(null);
  const occupancy = useOccupancy({ signedIn, voiceAllowed, reachable: connection === 'connected', onUnauthorized, reread: rereadVoice });
  const rereadMessages = live.retry;
  const rereadModeration = useCallback((op: ModerationOperation) => {
    if (op === 'kickVoice') rereadVoice.current?.();
    if (op === 'removeMessage' || op === 'removeOwnMessage') rereadMessages();
  }, [rereadMessages]);
  // Their names (issue #1103), from the channel's members; the page's own
  // people first.
  const voiceNames = useOccupantNames({ occupancy, channels: channels.channels, people: live.people, viewer: principal?.id ?? 0, viewerName: shownName });
  // Their pictures, and those of the people in direct messages (issue #3763).
  // The permissions are counted too: they are read at each open of the events
  // socket, and a directory signal sent while a channel was opened reached no
  // one here (issue #3841).
  const pictures = usePictures({ viewer: principal?.id ?? null, avatar: principal?.avatar_sha256, people: live.people, tick: directory.tick + permissionsTick, reachable: connection === 'connected', onUnauthorized });

  // Go to message: run detail closes, and once the conversation is on screen
  // again it shows the message the run answers, with focus on it. A
  // message older than the history held is said so, since there is nothing to
  // scroll to.
  const [scrollTo, setScrollTo] = useState<number | null>(null);
  const closeRun = agents.closeRun;
  const goToMessage = useCallback(
    (id: number) => {
      setSearchOpen(false);
      if (selected !== null && ordered(chatFor(chatNow.current, selected)).some((m) => m.id === id)) {
        closeRun(`Run answers message #${String(id)}`);
        setScrollTo(id);
      } else {
        closeRun(`Message #${String(id)} is older than the history held`);
      }
    },
    [selected, closeRun],
  );
  const detailOpen = agents.state.detail !== null;
  useEffect(() => {
    if (scrollTo === null || detailOpen || searchOpen) return;
    setScrollTo(null);
    // As a message link does, so the conversation decides where the message
    // is shown: a reply opens its thread, and on a phone a feed message closes
    // the thread view that covers it (issue #2685).
    highlight(scrollTo);
  }, [scrollTo, detailOpen, searchOpen, highlight]);

  // Only viewer-filtered history is examined. Missing, removed and inaccessible
  // targets share one notice, including when the held-history budget runs out.
  useEffect(() => {
    if (!signedIn || messageLink === null || !channels.loaded) return;
    if (!channels.channels.some((channel) => channel.name === messageLink.channel) || messageLink.id === null) {
      setLinkNotice("This message isn't available");
      setMessageLink(null);
      return;
    }
    if (selected === null || selected !== messageLink.channel) return;
    const held = chatFor(chat, selected);
    if (held.history === 'loading' || held.history === 'idle' || held.older === 'loading') return;
    const target = held.byId.get(messageLink.id);
    if (target !== undefined && target.removed !== true) {
      setSearchOpen(false);
      closeRun('');
      highlight(target.id);
      setMessageLink(null);
    } else if (target === undefined && held.history === 'ready' && held.older !== 'error' && canLoadOlder(held) && oldestId(held) > messageLink.id) {
      live.loadOlder();
    } else {
      setLinkNotice("This message isn't available");
      setMessageLink(null);
    }
  }, [signedIn, messageLink, selected, channels, chat, live.loadOlder, closeRun, highlight]);
  useEffect(() => {
    if (highlightedId === null) return;
    const timer = window.setTimeout(() => { setHighlightedId(null); }, 4000);
    return () => { window.clearTimeout(timer); };
  }, [highlightedId, highlightRequest]);

  const principalId = principal?.id ?? null;
  const [appearance, setAppearance] = useState<AppearancePreferences>(defaultAppearance);
  useLayoutEffect(() => {
    const next = principalId === null ? defaultAppearance : api.readAppearancePreferences(origin, principalId);
    applyAppearance(next);
    setAppearance(next);
  }, [origin, principalId]);
  const changeAppearance = useCallback((next: AppearancePreferences) => {
    applyAppearance(next);
    setAppearance(next);
    if (principalId !== null) api.writeAppearancePreferences(origin, principalId, next);
  }, [origin, principalId]);
  const principalNow = useRef(principalId);
  principalNow.current = principalId;
  // Sends come back after a reload with the ids they had (issue #3813), so the
  // ids of this page must not repeat them: an answer to one would then act on
  // the other, and could widen a draft's audience (issue #1066).
  const [pageNonce] = useState(api.newClientNonce);
  const nextRequest = useRef(1);
  const sendLanes = useRef(createSendLanes());
  // The generation whose credential the server has refused. The reset that
  // starts the next one comes only after a render, and until then the lane
  // would start the next message, lose it to the same 401 and put its text over
  // the one just given back (issue #3818).
  const endedGeneration = useRef<number | null>(null);

  const activeSend = useCallback((send: FrozenSend): boolean => {
    return mounted.current && originNow.current === send.origin && principalNow.current === send.principal &&
      attachmentsNow.current.generation === send.generation && endedGeneration.current !== send.generation &&
      (channelEpochs.current.get(send.channelId) ?? 0) === send.channelEpoch &&
      channelsNow.current.channels.some((channel) => channel.id === send.channelId && channel.name === send.channel);
  }, []);

  const freezeSend = useCallback((channelId: number, channel: string, body: string, audience: Audience | undefined, attachments: readonly DraftAttachment[], threadRootId?: number): FrozenSend | null => {
    if (principalId === null) return null;
    const normalized = normalizeAudience(audience);
    const frozen = [...attachments];
    return {
      origin,
      principal: principalId,
      channelId,
      channel,
      channelEpoch: channelEpochs.current.get(channelId) ?? 0,
      generation: attachmentsNow.current.generation,
      requestId: `browser-send-${pageNonce}-${String(nextRequest.current++)}`,
      body,
      ...(normalized === undefined ? {} : { audience: normalized }),
      ...(threadRootId === undefined ? {} : { threadRootId }),
      attachments: frozen,
      ...(frozen.length === 0 ? {} : { payload: attachmentPayload(frozen) }),
    };
  }, [principalId, origin, pageNonce]);

  const markSent = useCallback((send: FrozenSend, localId: number, message: MessageV2) => {
    const name = nameOf(send.channelId) ?? send.channel;
    dispatchChat({ type: 'sent', channel: name, localId, message, requestId: send.requestId });
    if (send.threadRootId === undefined && send.audience?.kind === 'principals') {
      const note = whisperNoted.current ? null : whisperNotice;
      whisperNoted.current = true;
      // By the send's own request id, never by who it went to (issue #1066):
      // the reducer ends the whisper only if the composer still holds the
      // draft this send took.
      dispatchTargets({ type: 'whispered', channel: name, requestId: send.requestId, note });
    }
  }, [nameOf, dispatchChat]);

  // Reads what the channel got since a send went out. The message with its text
  // or files settles it; absent runs only when the reading was complete and the
  // message is not in it. Anything less leaves the send not confirmed.
  const lookFor = useCallback((send: FrozenSend, localId: number, after: number, absent: (pending: PendingSend, since: readonly MessageV2[]) => void) => {
    if (!activeSend(send)) return;
    const name = nameOf(send.channelId) ?? send.channel;
    dispatchChat({ type: 'reconciling', channel: name, localId, requestId: send.requestId });
    void api.loadMessagesAscending(channelRef(send.channel, send.channelId), after).then((result) => {
      if (!activeSend(send)) return;
      const currentName = nameOf(send.channelId) ?? send.channel;
      const held = chatFor(chatNow.current, currentName);
      const pending = held.pending.find((p) => p.localId === localId && p.requestId === send.requestId);
      if (pending === undefined || pending.channelId !== send.channelId) return;
      if (!result.ok) {
        if (channelMoved(result.code)) onMissing(send.channelId);
        if (result.failure === 'unauthorized') dispatchAuth({ type: 'unauthorized' });
        else dispatchChat({ type: 'reconciliationFailed', channel: currentName, localId, requestId: send.requestId });
        return;
      }
      const since = result.value.filter((message) => !held.sentIds.has(message.id));
      const found = since.find((message) =>
        message.channel_id === send.channelId && message.author_id === send.principal && message.id > after && sameSend(pending, message),
      );
      if (found !== undefined) markSent(send, localId, found);
      else if (!result.complete) dispatchChat({ type: 'reconciliationFailed', channel: currentName, localId, requestId: send.requestId });
      else absent(pending, since);
    });
  }, [activeSend, nameOf, dispatchChat, markSent, onMissing]);

  // The server refused the files of a send (issue #3943). That is one answer for
  // a file that expired and for one a stored message has, so the channel is read
  // after it, and then the server is asked for each file: an expired one is not
  // found, one in a message is. A file of a removed message is not found either,
  // so a removed message that could be this one leaves the send not confirmed.
  const filesRefused = useCallback((send: FrozenSend, localId: number) => {
    const name = nameOf(send.channelId) ?? send.channel;
    const after = chatFor(chatNow.current, name).pending.find((p) => p.localId === localId && p.requestId === send.requestId)?.reconcileAfter;
    if (after === undefined) return;
    dispatchChat({ type: 'sendFailed', channel: name, localId, outcome: 'unconfirmed', requestId: send.requestId });
    lookFor(send, localId, after, (pending, since) => {
      const ids = attachedIds(pending.payload);
      if (since.some((message) => mayBeRemovedSend(pending, message))) {
        dispatchChat({ type: 'reconciliationFailed', channel: nameOf(send.channelId) ?? send.channel, localId, requestId: send.requestId, maybeRemoved: true });
        return;
      }
      void Promise.all(ids.map((id) => api.getFileMeta(id))).then((answers) => {
        if (!activeSend(send)) return;
        if (answers.some((answer) => !answer.ok && answer.failure === 'unauthorized')) {
          dispatchAuth({ type: 'unauthorized' });
          return;
        }
        const channel = nameOf(send.channelId) ?? send.channel;
        const lost = ids.filter((_, index) => {
          const answer = answers[index];
          return answer?.ok === false && answer.failure === 'unavailable';
        });
        if (lost.length === 0 || answers.some((answer) => !answer.ok && answer.failure !== 'unavailable')) {
          dispatchChat({ type: 'reconciliationFailed', channel, localId, requestId: send.requestId });
        } else {
          dispatchChat({ type: 'sendFailed', channel, localId, outcome: 'failed', requestId: send.requestId, lost });
        }
      });
    });
  }, [activeSend, nameOf, dispatchChat, lookFor]);

  // One POST per click. Nothing here sends a message a second time on its own.
  const post = useCallback((send: FrozenSend, localId: number): Promise<void> => {
    if (!activeSend(send)) return Promise.resolve();
    return api.postMessage(channelRef(send.channel, send.channelId), send.body, send.threadRootId === undefined ? send.audience : undefined, send.payload, send.threadRootId).then((result) => {
      if (!activeSend(send)) return;
      const name = nameOf(send.channelId) ?? send.channel;
      if (result.ok) {
        markSent(send, localId, result.message);
      } else if (result.outcome === 'unauthorized') {
        if (send.attachments.length === 0 && send.threadRootId === undefined) {
          // Text alone returns to the composer; attachments stay in the pending
          // line so their bytes and uploaded file ids survive the sign-in.
          if ((draftsNow.current[name] ?? '') === '') {
            dispatchDrafts({ type: 'edit', channel: name, text: send.body });
            dispatchTargets({ type: 'edited', channel: name });
            returnedAudiences.current.set(send.channelId, storedAudienceOf(send.audience, send.netUnder));
          }
          dispatchChat({ type: 'discard', channel: name, localId, requestId: send.requestId });
        } else {
          dispatchChat({ type: 'sendFailed', channel: name, localId, outcome: 'failed', requestId: send.requestId });
        }
        endedGeneration.current = send.generation;
        dispatchAuth({ type: 'unauthorized' });
      } else if (result.outcome === 'refused' && result.code === 'invalid_file_attachment' && send.payload !== undefined) {
        filesRefused(send, localId);
      } else {
        // A refusal stays as a Failed line with Retry and Dismiss, so the text
        // is never lost; the server's own line is shown beside the composer.
        // A channel archived under the page: say so in the page's words, and read
        // the list again so the composer gives way (issue #844).
        const archived = result.outcome === 'refused' && result.code === channelArchived;
        const announcement = result.outcome === 'refused' && result.code === channelAnnouncementOnly;
        if (result.outcome === 'refused') dispatchTargets({ type: 'refused', channel: name, line: archived ? archivedLine : announcement ? announcementLine : result.code === channelMismatch ? nameMovedSendLine : result.reason });
        if (archived || announcement) refreshChannels();
        if (result.outcome === 'refused' && channelMoved(result.code)) onMissing(send.channelId);
        dispatchChat({
          type: 'sendFailed',
          channel: name,
          localId,
          outcome: result.outcome === 'refused' ? 'failed' : 'unconfirmed',
          requestId: send.requestId,
        });
      }
    });
  }, [activeSend, nameOf, markSent, filesRefused, dispatchChat, onMissing, refreshChannels]);

  // Only the request waits. post asks activeSend again when the lane starts it,
  // so a send left behind by a sign-out or a lost channel never goes out.
  const queuePost = useCallback((send: FrozenSend, localId: number) => {
    sendLanes.current.enqueue(send.generation, send.channelId, () => post(send, localId));
  }, [post]);

  // Uploads one file and says how it ended. It leaves the composer's own files
  // alone: a file of a waiting message is none of them (issue #3943).
  const uploadFile = useCallback(async (send: FrozenSend, attachment: DraftAttachment, key: string): Promise<DraftAttachment & { readonly unreadable?: boolean }> => {
    const attempt = attachment.attempt + 1;
    const controller = new AbortController();
    uploadControllers.current.set(key, { controller, channelId: send.channelId });
    const result = await api.uploadFile(channelRef(send.channel, send.channelId), storedName(attachment), attachment.mediaType, attachment.bytes, controller.signal);
    if (uploadControllers.current.get(key)?.controller === controller) uploadControllers.current.delete(key);
    if (!activeSend(send)) return { ...attachment, status: 'cancelled', attempt };
    if (result.ok) return { ...attachment, status: 'ready', attempt, fileId: result.file.id, error: undefined };
    if (result.outcome === 'cancelled') return { ...attachment, status: 'cancelled', attempt, error: undefined };
    if (result.outcome === 'unauthorized') {
      endedGeneration.current = send.generation;
      dispatchAuth({ type: 'unauthorized' });
      return { ...attachment, status: 'failed', attempt, error: 'Your sign-in ended before the upload finished.' };
    }
    if (result.outcome === 'network') {
      const readable = await canRead(attachment.bytes);
      if (!activeSend(send)) return { ...attachment, status: 'cancelled', attempt };
      if (!readable) return { ...attachment, status: 'failed', attempt, unreadable: true, error: unreadableLine(attachment.filename) };
      return { ...attachment, status: 'failed', attempt, error: 'Cannot reach the server. The file is still here; try again.' };
    }
    if ('code' in result && result.code === channelAnnouncementOnly) {
      dispatchTargets({ type: 'refused', channel: nameOf(send.channelId) ?? send.channel, line: announcementLine });
      refreshChannels();
    }
    if ('code' in result && channelMoved(result.code)) onMissing(send.channelId);
    const wait = result.code === 'rate_limited' ? uploadWaitSeconds(result.retryAfter) : undefined;
    const retryAt = wait === undefined ? undefined : performance.now() + wait * 1000;
    const error = uploadRefusalLine(attachment.filename, result.code, result.reason, wait);
    return { ...attachment, status: 'failed', attempt, error, retryAt };
  }, [activeSend, nameOf, onMissing, refreshChannels]);

  const uploadOne = useCallback(async (send: FrozenSend, attachment: DraftAttachment): Promise<DraftAttachment> => {
    if (attachment.status === 'ready') return attachment;
    if (!activeSend(send)) return { ...attachment, status: 'cancelled' };
    const target = { ...(send.audience === undefined ? {} : { audience: send.audience }), clientId: attachment.clientId, generation: send.generation };
    dispatchAttachments({ ...target, type: 'uploading', channel: nameOf(send.channelId) ?? send.channel });
    const uploaded = await uploadFile(send, attachment, `${String(send.generation)}:${String(attachment.clientId)}`);
    if (!activeSend(send)) return uploaded;
    const action = { ...target, channel: nameOf(send.channelId) ?? send.channel, attempt: uploaded.attempt };
    if (uploaded.status === 'ready' && uploaded.fileId !== undefined) dispatchAttachments({ ...action, type: 'uploaded', fileId: uploaded.fileId });
    else if (uploaded.status === 'cancelled') dispatchAttachments({ ...action, type: 'cancelled' });
    else dispatchAttachments({ ...action, type: 'uploadFailed', error: uploaded.error, retryAt: uploaded.retryAt });
    return uploaded;
  }, [activeSend, nameOf, dispatchAttachments, uploadFile]);

  const beginSend = useCallback((send: FrozenSend) => {
    const name = nameOf(send.channelId) ?? send.channel;
    const localId = chatFor(chatNow.current, name).nextLocalId;
    // A send of the composer's draft takes it by request id (issue #1066); a
    // reply in a thread leaves the composer's draft as it is.
    dispatchTargets(send.threadRootId === undefined ? { type: 'posting', channel: name, requestId: send.requestId } : { type: 'posting', channel: name });
    dispatchChat({
      type: 'sending',
      channel: name,
      channelId: send.channelId,
      authorId: send.principal,
      body: send.body,
      at: Date.now(),
      attachments: send.attachments,
      requestId: send.requestId,
      ...(send.audience === undefined ? {} : { audience: send.audience }),
      ...(send.threadRootId === undefined ? {} : { threadRootId: send.threadRootId }),
    });
    if (send.threadRootId === undefined) dispatchDrafts({ type: 'edit', channel: name, text: '' });
    queuePost(send, localId);
  }, [nameOf, dispatchChat, queuePost]);

  const send = useCallback((channelId: number, channel: string, body: string, audience: Audience | undefined, files: readonly DraftAttachment[], threadRootId?: number) => {
    const plain = freezeSend(channelId, channel, body, audience, files, threadRootId);
    if (plain === null) return;
    // The net under a whisper, as the composer shows it at the press: a 401
    // gives the text back with it (issue #1039).
    const under = audience?.kind === 'principals' && threadRootId === undefined ? targetFor(targetsNow.current, channel).net : null;
    const frozen: FrozenSend = under === null ? plain : { ...plain, netUnder: under };
    if (files.length === 0) {
      beginSend(frozen);
      return;
    }
    // Known limit (issue #3818): files upload outside the lane. This send joins
    // only when every upload is ready and beginSend runs, in that completion order.
    dispatchAttachments({ type: 'seal', channel: nameOf(channelId) ?? channel, ...(audience === undefined ? {} : { audience }) });
    void (async () => {
      let attachments = [...frozen.attachments];
      for (let index = 0; index < attachments.length; index++) {
        const attachment = attachments[index];
        if (attachment === undefined || attachment.status === 'ready') continue;
        const uploaded = await uploadOne(frozen, attachment);
        attachments = [...attachments.slice(0, index), uploaded, ...attachments.slice(index + 1)];
        if (uploaded.status !== 'ready') return;
      }
      if (!activeSend(frozen) || attachments.some((attachment) => attachment.status !== 'ready')) return;
      const ready = { ...frozen, attachments, payload: attachmentPayload(attachments) };
      const name = nameOf(channelId) ?? channel;
      dispatchAttachments({ type: 'clear', channel: name, ...(frozen.audience === undefined ? {} : { audience: frozen.audience }) });
      beginSend(ready);
    })();
  }, [freezeSend, beginSend, uploadOne, activeSend, nameOf, dispatchAttachments]);

  const reconcile = useCallback((send: FrozenSend, localId: number, after: number) => {
    lookFor(send, localId, after, () => {
      dispatchChat({ type: 'retrying', channel: nameOf(send.channelId) ?? send.channel, localId, requestId: send.requestId });
      queuePost(send, localId);
    });
  }, [lookFor, nameOf, dispatchChat, queuePost]);

  // Uploads the lost files of a waiting send again and then posts it. Each new
  // id is kept as it comes, so a Retry after a failure goes on from there.
  const sendWithNewFiles = useCallback(async (send: FrozenSend, localId: number, lost: readonly number[]) => {
    dispatchChat({ type: 'retrying', channel: nameOf(send.channelId) ?? send.channel, localId, requestId: send.requestId });
    const attachments = [...send.attachments];
    for (const [index, attachment] of attachments.entries()) {
      const was = attachment.fileId;
      if (was === undefined || !lost.includes(was)) continue;
      const uploaded = await uploadFile(send, attachment, `${send.requestId}:${String(index)}`);
      if (!activeSend(send)) return;
      const channel = nameOf(send.channelId) ?? send.channel;
      if (uploaded.status !== 'ready' || uploaded.fileId === undefined) {
        if (uploaded.error !== undefined) dispatchTargets({ type: 'refused', channel, line: uploaded.error });
        // The name is kept for the line, which then asks for the file again.
        if (uploaded.unreadable === true) rememberFileName(was, storedName(attachment));
        dispatchChat({ type: 'sendFailed', channel, localId, outcome: 'failed', requestId: send.requestId, ...(uploaded.unreadable === true ? { unreadable: was } : {}) });
        return;
      }
      attachments[index] = uploaded;
      dispatchChat({ type: 'uploadedAgain', channel, localId, requestId: send.requestId, was, fileId: uploaded.fileId });
    }
    queuePost({ ...send, attachments, payload: attachmentPayload(attachments) }, localId);
  }, [activeSend, nameOf, dispatchChat, queuePost, uploadFile]);

  const retrySend = useCallback((channelId: number, channel: string, localId: number) => {
    const pending = chatFor(chatNow.current, channel).pending.find((p) => p.localId === localId);
    if (pending === undefined || pending.status === 'sending' || pending.channelId !== channelId) return;
    const current = channelsNow.current.channels.find((c) => c.id === pending.channelId);
    if (current === undefined || current.name !== channel) return;
    const frozen = freezeSend(pending.channelId, current.name, pending.body, pending.audience, pending.attachments, pending.threadRootId);
    if (frozen === null) return;
    const send = { ...frozen, requestId: pending.requestId ?? frozen.requestId, ...(pending.payload === undefined ? {} : { payload: pending.payload }) };
    const lost = pending.lost ?? [];
    if (lost.length > 0 && !canUploadAgain(pending)) return;
    // A Retry is not the composer's draft: it never takes it (issue #1066).
    dispatchTargets({ type: 'posting', channel: current.name });
    if (lost.length > 0) void sendWithNewFiles(send, localId, lost);
    else if (pending.phase === 'unconfirmed') reconcile(send, localId, pending.reconcileAfter);
    else {
      dispatchChat({ type: 'retrying', channel: current.name, localId, requestId: send.requestId });
      queuePost(send, localId);
    }
  }, [freezeSend, reconcile, sendWithNewFiles, dispatchChat, queuePost]);

  // Voice is left first, while the credential still works: the camera's
  // capture stops and its claim is released, naming it, before anything is
  // done as anyone else (ADR-015, design §6.2). Then the agent session.
  const releaseAgents = agents.release;
  const releaseSession = useCallback(async () => {
    await leaveVoice();
    await releaseAgents();
  }, [releaseAgents]);
  // expected is the credential a question from Your sign-ins named (issue
  // #2706). It is checked before anything is released: held still, and no
  // password change out (the page does not offer one meanwhile). If not, the
  // person is asked again, and nothing is ended or released. A labelled
  // question with no mark is never answered with a revoke.
  const signOut = useCallback((expected?: api.CredentialMark | null) => {
    if (signingOut.current) return;
    if (expected !== undefined && (expected === null || !api.credentialIsStill(expected))) {
      setEverywhereFailed(signInReplaced);
      return;
    }
    signingOut.current = true;
    setSigningOutNow(true);
    setEverywhereFailed(null);
    // The session is ended first, and waited for: the request needs the
    // credential that signing out revokes, and the revoke ends the session.
    void releaseSession()
      .then(() => api.signOut(principalId ?? undefined))
      .then((told) => {
        signingOut.current = false;
        setSigningOutNow(false);
        forgetChannel();
        dispatchAuth({ type: 'signOut', notice: told ? null : 'untold' });
      });
  }, [releaseSession, principalId]);

  // Sign out everywhere revokes every credential of the person. If the server
  // does not do it, the person stays signed in here and is told, so they can
  // try again: dropping the credential would leave the others alive with no
  // way left to end them from this browser.
  const signOutEverywhere = useCallback(() => {
    if (signingOut.current || principalId === null) return;
    signingOut.current = true;
    setSigningOutNow(true);
    setEverywhereFailed(null);
    void leaveVoice().then(() => api.signOutEverywhere(principalId)).then((result) => {
      signingOut.current = false;
      setSigningOutNow(false);
      if (result.ok) {
        forgetChannel();
        dispatchAuth({ type: 'signOut', notice: 'everywhere' });
      } else if (result.failure === 'unauthorized') {
        dispatchAuth({ type: 'unauthorized' });
      } else {
        setEverywhereFailed(everywhereFailure(result));
      }
    });
  }, [principalId]);

  // Another tab of this browser signing the shared credential out signs this
  // one out too.
  useEffect(() => {
    if (!signedIn) return;
    return api.onSignedOutElsewhere(() => {
      forgetChannel();
      dispatchAuth({ type: 'signOut', notice: 'elsewhere' });
    });
  }, [signedIn]);

  // A visit's hard end (issue #713): when it comes, the page asks who it is,
  // and the server's 401 signs the guest out with its own words. The server
  // ends the visit whether or not the page is open; this only stops the page
  // from showing a visit that is over until its next request.
  const visitEnds = visit?.expires_at ?? null;
  useEffect(() => {
    if (visitEnds === null) return;
    const wait = Math.min(Math.max(0, Date.parse(visitEnds) - Date.now()) + 1_000, 2 ** 31 - 1);
    const timer = window.setTimeout(() => {
      void api.whoAmI().then((result) => {
        if (!result.ok && result.failure === 'unauthorized') dispatchAuth({ type: 'unauthorized' });
      });
    }, wait);
    return () => {
      window.clearTimeout(timer);
    };
  }, [visitEnds]);

  // Signed in (issues #714 and #3813): drafts and pending sends kept from this
  // person's last sign-in or in this tab's sessionStorage come back; anyone
  // else's are dropped. An interrupted POST is unconfirmed, so its first retry
  // reconciles before posting again. Pending sends wait for the channel list
  // and follow their frozen ids across renames.
  useEffect(() => {
    if (principalId === null || !channels.loaded) return;
    lastSignedIn.current = principalId;
    const was = keptChannels.current;
    keptChannels.current = null;
    if (was !== null && was.principal === principalId) {
      const pending: Record<string, PendingSend[]> = {};
      for (const [channel, sends] of Object.entries(was.pending)) {
        for (const send of sends) {
          const name = channelsNow.current.channels.find((c) => c.id === send.channelId)?.name ?? channel;
          pending[name] = [...(pending[name] ?? []), send];
        }
      }
      // Text goes to the channel it was typed in, by id, under its name now;
      // a channel that is gone takes its text with it.
      const typed: Record<string, string> = {};
      for (const [id, text] of Object.entries(was.drafts)) {
        const name = channelsNow.current.channels.find((c) => String(c.id) === id)?.name;
        if (name !== undefined) typed[name] = text;
      }
      dispatchDrafts({ type: 'restore', drafts: typed });
      // Images go to the channel they were added in, by id, under its name
      // now; a channel that is gone takes its images with it (issue #1067).
      dispatchAttachments({ type: 'restore', drafts: restoreAttachments(was.attachments, channelsNow.current.channels, attachmentsNow.current.generation) });
      dispatchChat({ type: 'restored', pending });
    }
    // An audience is never guessed: the box starts as a whisper to nobody,
    // which cannot be sent, until the channel's nets and members say the
    // audience still stands (below).
    const hold = (id: number, target: StoredTarget) => {
      const name = channelsNow.current.channels.find((c) => c.id === id)?.name;
      if (name === undefined) return;
      pendingTargets.current.set(id, target);
      dispatchTargets({ type: 'held', channel: name, line: checkingAudience });
    };
    if (was !== null && was.principal === principalId) {
      for (const [id, target] of Object.entries(was.targets)) hold(Number(id), target);
    }
    // The drafts and pending sends this tab kept across a reload (issues #1039
    // and #3813), by channel id so a rename since does not matter. What was
    // typed since wins. What belongs to a channel the person can no longer open
    // is dropped first.
    pruneStored(principalId, (id) => channelsNow.current.channels.some((c) => c.id === id));
    const stored = loadStored(principalId);
    const back: Record<string, string> = {};
    for (const [id, text] of Object.entries(stored.drafts)) {
      const name = channelsNow.current.channels.find((c) => String(c.id) === id)?.name;
      if (name !== undefined) back[name] = text;
    }
    if (Object.keys(back).length > 0) dispatchDrafts({ type: 'restore', drafts: back });
    const pending: Record<string, PendingSend[]> = {};
    for (const [id, sends] of Object.entries(stored.pending)) {
      const name = channelsNow.current.channels.find((c) => String(c.id) === id)?.name;
      if (name === undefined) continue;
      pending[name] = sends.map(({ outcome, ...send }): PendingSend => ({ ...send, status: outcome, phase: outcome, attachments: [] }));
      // File names are not stored. The server is asked for them while it still
      // has the uploads, to name the one to choose again later (issue #3943).
      for (const fileId of sends.flatMap((send) => attachedIds(send.payload))) {
        void api.getFileMeta(fileId).then((result) => {
          if (result.ok && principalNow.current === principalId) rememberFileName(fileId, result.value.filename);
        });
      }
    }
    if (Object.keys(pending).length > 0) dispatchChat({ type: 'restored', pending });
    for (const [id, target] of Object.entries(stored.targets)) hold(Number(id), target);
    setDraftsReady(true);
  }, [principalId, channels.loaded, dispatchAttachments, dispatchChat]);

  // Keep the drafts and audiences for a reload: only text and ids, only in
  // this tab (issue #1039).
  useEffect(() => {
    if (!draftsReady || principalId === null) return;
    const byId: Record<number, string> = {};
    const audiences: Record<number, StoredTarget> = {};
    for (const channel of channels.channels) {
      const text = drafts[channel.name];
      if (text !== undefined) byId[channel.id] = text;
      const audience = pendingTargets.current.get(channel.id) ?? storedAudience(targetFor(targets, channel.name));
      if (audience !== null) audiences[channel.id] = audience;
    }
    saveDrafts(principalId, byId, audiences);
  }, [drafts, targets, channels.channels, draftsReady, principalId]);

  // Keep the pending sends the same way (issue #3813). The chat changes with
  // every message that arrives, so the tab's storage is written only when the
  // sends themselves changed.
  const pendingKept = useRef<{ readonly principal: number; readonly sends: ReadonlyMap<number, readonly PendingSend[]> } | null>(null);
  useEffect(() => {
    if (!draftsReady || principalId === null) {
      pendingKept.current = null;
      return;
    }
    const sends = new Map<number, readonly PendingSend[]>();
    for (const channel of channels.channels) {
      const pending = chat.channels[channel.name]?.pending ?? [];
      if (pending.length > 0) sends.set(channel.id, pending);
    }
    const kept = pendingKept.current;
    if (kept !== null && kept.principal === principalId && kept.sends.size === sends.size && [...sends].every(([id, pending]) => kept.sends.get(id) === pending)) return;
    pendingKept.current = { principal: principalId, sends };
    savePending(principalId, Object.fromEntries(sends));
  }, [chat, channels.channels, draftsReady, principalId]);

  // An audience kept across a reload is given back once the open channel's
  // nets and members are here and it still stands: the net is one the person
  // may transmit to, every recipient is still a member. Otherwise the text
  // stays, unsendable, until they choose who it goes to.
  useEffect(() => {
    if (channelId === null || selected === null) return;
    const kept = pendingTargets.current.get(channelId);
    if (kept === undefined || live.netsFor !== channelId || agents.membersFor !== channelId) return;
    pendingTargets.current.delete(channelId);
    // The whisper first, as the composer sends it. A whisper to nobody never
    // stands: it would leave the draft one Escape from the whole channel.
    const netStands = (net: number) => live.nets.has(net) && !live.monitored.has(net);
    if (kept.whisper === null) {
      if (kept.net !== null && netStands(kept.net)) dispatchTargets({ type: 'restore', channel: selected, net: kept.net, whisper: null });
      else dispatchTargets({ type: 'held', channel: selected, line: audienceGone });
      return;
    }
    if (!(kept.whisper.length > 0 && kept.whisper.every((id) => id !== principalId && live.people.has(id)))) {
      dispatchTargets({ type: 'held', channel: selected, line: audienceGone });
      return;
    }
    // The net under the whisper is checked on its own and kept only if it
    // stands, for the To: list and Send. Either way the draft comes back
    // protected, so Escape cannot take it anywhere.
    const under = kept.net !== null && netStands(kept.net) ? kept.net : null;
    dispatchTargets({ type: 'restore', channel: selected, net: under, whisper: kept.whisper });
  }, [channelId, selected, live.netsFor, live.nets, live.monitored, live.people, agents.membersFor, principalId]);

  // The audience controls (issue #1039): the person's own choice, in a channel
  // whose kept audience is still being checked, wins, and the kept one is
  // dropped, so the check can never add to what they chose. Escape is not a
  // choice: it cannot end a hold (the reducer keeps it), so it leaves the
  // check running too.
  const chooseTarget = useCallback((action: TargetAction) => {
    if (action.type === 'channel' || action.type === 'net' || action.type === 'whisper' || action.type === 'toggle') {
      const id = channelsNow.current.channels.find((c) => c.name === action.channel)?.id;
      if (id !== undefined) pendingTargets.current.delete(id);
    }
    dispatchTargets(action);
  }, []);

  // An operator's session ends at its twelve hours (issue #714, design
  // §5.3): when it comes, the page asks who it is, and the server's 401
  // signs out with the operator's own words, as a visit's hard end does. An
  // hour without use ends it too, which the next request learns.
  const sessionEnds = principal !== null && operatorSession(principal) ? (principal.auth?.expires_at ?? null) : null;
  useEffect(() => {
    if (sessionEnds === null) return;
    const wait = Math.min(Math.max(0, Date.parse(sessionEnds) - Date.now()) + 1_000, 2 ** 31 - 1);
    const timer = window.setTimeout(() => {
      void api.whoAmI().then((result) => {
        if (!result.ok && result.failure === 'unauthorized') dispatchAuth({ type: 'unauthorized' });
      });
    }, wait);
    return () => {
      window.clearTimeout(timer);
    };
  }, [sessionEnds]);

  // The recent proof (issue #714): a call answered reauth_required asks
  // here, over the page, and api.ts sends it again once the proof stands.
  // Whatever form asked stays as it was underneath. Leaving the lobby
  // answers a question still open with no.
  const [asking, setAsking] = useState(false);
  const answer = useRef<((proved: boolean) => void) | null>(null);
  const finishReauth = useCallback((proved: boolean) => {
    const resolve = answer.current;
    answer.current = null;
    setAsking(false);
    resolve?.(proved);
  }, []);
  useEffect(() => {
    if (!signedIn) return;
    api.onReauthRequired(
      () =>
        new Promise<boolean>((resolve) => {
          answer.current = resolve;
          setAsking(true);
        }),
    );
    return () => {
      api.onReauthRequired(null);
      finishReauth(false);
    };
  }, [signedIn, finishReauth]);

  // whoami read again after a change to the person's own account (a
  // password set or changed).
  const refreshWho = readWho;

  // End visit: the session is ended first, as for a sign-out, then the
  // visit. Only the server's word that it ended signs the guest out here.
  const endVisit = useCallback(async (): Promise<'ended' | 'unconfirmed'> => {
    if (signingOut.current) return 'unconfirmed';
    signingOut.current = true;
    await releaseSession();
    const outcome = await api.endVisit();
    signingOut.current = false;
    if (outcome === 'unconfirmed') return outcome;
    // unsent: this tab no longer held the credential, so it told the server
    // nothing, and says so.
    forgetChannel();
    dispatchAuth({ type: 'signOut', notice: outcome === 'ended' ? 'visitEnded' : 'visitUntold' });
    return 'ended';
  }, [releaseSession]);

  // Forget the visit in this tab after an End visit the server did not
  // confirm: the sign-out tries once more to tell the server.
  const forgetVisit = useCallback(() => {
    if (signingOut.current) return;
    signingOut.current = true;
    void api.signOut().then((told) => {
      signingOut.current = false;
      forgetChannel();
      dispatchAuth({ type: 'signOut', notice: told ? 'visitEnded' : 'visitUntold' });
    });
  }, []);

  // Create an account during the visit. Made, the page starts over as the
  // member; a visit that is over signs out with the way back in; anything
  // else is the guest panel's to say, and the guest is as it was.
  const convert = useCallback(
    async (name: string, password: string): Promise<api.ConvertResult> => {
      const result = await api.convertGuest(name, password);
      if (result.ok) {
        onRestart();
      } else if (result.failure === 'gone' || result.failure === 'unkept') {
        forgetChannel();
        dispatchAuth({ type: 'signOut', notice: result.failure === 'gone' ? 'convertGone' : 'convertUnkept' });
      }
      return result;
    },
    [onRestart],
  );

  // What of the invite a person signed in instead of using is not theirs.
  const missing =
    destination === null || !signedIn || !channels.loaded ? [] : destination.channels.filter((name) => !channels.channels.some((c) => c.name === name));

  // The code of an invite link (issue #440) or a sign-in link (issue #493),
  // held here in memory only: never stored, and dropped once it is used or
  // the person goes back. It is taken out of the address before the first
  // paint, and again when a link is pasted into a tab that is already open (a
  // hashchange, no reload). The newest link wins.
  const [inviteCode, setInviteCode] = useState<string | null>(null);
  const [signInCode, setSignInCode] = useState<string | null>(null);
  // An operator's setup from a host-made token (issue #714) is a page of its
  // own, reached from the sign-in page, or from a setup link (ADR-011), whose
  // token waits in a ref (never in state) until Setup puts it in its field.
  const [settingUp, setSettingUp] = useState(false);
  const setupLink = useRef<string | null>(null);
  // Counts the setup links taken (a number, not a secret): Setup is keyed by
  // it, so each link gets a fresh page with its own token in the field.
  const [setupGeneration, setSetupGeneration] = useState(0);
  // Whether someone is signed in, for take() below, which outlives renders.
  const signedInNow = useRef(false);
  signedInNow.current = auth.phase === 'signedIn' || auth.phase === 'operatorWarning' || auth.phase === 'signInComplete';
  // A setup link is for a signed-out browser. One that waits while someone
  // is signed in (or that sign-in restored under) is dropped, so a stale
  // token is never pre-filled after they sign out.
  useEffect(() => {
    if (auth.phase !== 'signedIn' && auth.phase !== 'operatorWarning') return;
    setupLink.current = null;
    setSettingUp(false);
  }, [auth.phase]);
  useLayoutEffect(() => {
    function take() {
      const found = takeLinkFromAddress();
      if (found?.kind === 'invite') {
        setSignInCode(null);
        setInviteCode(found.inviteCode);
      } else if (found?.kind === 'signin') {
        setInviteCode(null);
        setSignInCode(found.signInCode);
      } else if (found?.kind === 'setup') {
        setInviteCode(null);
        setSignInCode(null);
        if (signedInNow.current) {
          // Not used: sign out first, then open the link again.
          setupLink.current = null;
          return;
        }
        setupLink.current = found.setupToken;
        setSetupGeneration((n) => n + 1);
        setSettingUp(true);
      }
    }
    take();
    window.addEventListener('hashchange', take);
    return () => {
      window.removeEventListener('hashchange', take);
    };
  }, []);

  // Continue as a new person, or as the person a sign-in link is for:
  // whoever is signed in is signed out properly first, their credential
  // revoked, before the invite or the link signs someone in.
  const leaveForInvite = useCallback(async (): Promise<boolean> => {
    await releaseSession();
    const told = await api.signOut(principalId ?? undefined);
    forgetChannel();
    dispatchAuth({ type: 'signOut', notice: told ? null : 'untold' });
    return told;
  }, [releaseSession, principalId]);

  // Joined, or signed back in through a sign-in link: the code is dropped and
  // the lobby opens, on the first channel an invite granted. A redemption is
  // a sign-in, so it takes a pasted credential's two steps. When whoami did
  // not answer, it is asked again.
  const joined = useCallback((who: WhoAmIResponseV1 | null, channel: string | undefined) => {
    setInviteCode(null);
    setSignInCode(null);
    if (channel !== undefined) window.location.hash = hashForChannel(channel);
    dispatchAuth({ type: 'submit' });
    if (who !== null) {
      dispatchAuth({ type: 'verified', principal: who });
      return;
    }
    void api.whoAmI().then((result) => {
      if (result.ok) dispatchAuth({ type: 'verified', principal: result.value });
      else dispatchAuth({ type: 'failed', failure: result.failure });
    });
  }, []);

  const submit = useCallback((credential: string) => {
    dispatchAuth({ type: 'submit' });
    void api.signIn(credential).then((result) => {
      if (result.ok) dispatchAuth({ type: 'verified', principal: result.value });
      else if (result.failure === 'stored') dispatchAuth({ type: 'recheck', sought: 'unknown' });
      else dispatchAuth({ type: 'failed', failure: result.failure });
    });
  }, []);

  const acceptPasswordSignIn = useCallback(async (who: WhoAmIResponseV1, own: boolean, asMember = false) => {
    const completion = who.role === 'operator' ? await platform.signInCompletion?.() : undefined;
    // An operator's password sign-in that the server issued as a member's
    // (api.signInWithPassword decided it, once) is the operator's own, not a
    // script's credential (issues #3093, #3161).
    dispatchAuth({ type: 'verified', principal: who, own, ...(asMember ? { asMember } : {}), ...(completion === undefined ? {} : { completion }) });
  }, []);

  // A returning member signs in with a name and a password (issue #713).
  const submitPassword = useCallback((name: string, password: string) => {
    dispatchAuth({ type: 'submit' });
    void api.signInWithPassword(name, password).then((result) => {
      if (result.ok) {
        void acceptPasswordSignIn(result.value, true, 'asMember' in result && result.asMember);
        return;
      }
      switch (result.failure) {
        case 'stored':
          dispatchAuth({ type: 'recheck', sought: { name } });
          return;
        case 'held':
          dispatchAuth({ type: 'failed', failure: 'held' });
          return;
        case 'unchecked':
          void api.whoAmI().then((who) => {
            if (who.ok) void acceptPasswordSignIn(who.value, true, 'asMember' in result && result.asMember);
            else dispatchAuth({ type: 'failed', failure: who.failure });
          });
          return;
        case 'unkept':
          dispatchAuth({ type: 'refused', line: 'This browser will not let the page keep your sign-in. Allow this site to keep data, then sign in again.' });
          return;
        case 'totp':
          // A right password for an account that needs a code: nobody is
          // signed in yet (issue #714).
          dispatchAuth({ type: 'challenged', name, until: result.expiresAt });
          return;
        default:
          dispatchAuth({ type: 'refused', line: passwordRefusal(result), rateLimited: result.code === 'rate_limited' });
      }
    });
  }, [acceptPasswordSignIn]);

  // An operator's code, the second step (issue #714). A code that is not
  // right leaves the step open for the next; a step out of time or of tries
  // goes back to the password, as does a kept sign-in that could not be saved.
  const submitCode = useCallback((code: string, keep?: boolean) => {
    dispatchAuth({ type: 'codeSent' });
    void api.signInWithCode(code, keep).then((result) => {
      if (result.ok) {
        void acceptPasswordSignIn(result.value, false);
        return;
      }
      switch (result.failure) {
        case 'over':
          dispatchAuth({ type: 'signOut', notice: 'codeOver' });
          return;
        case 'held':
          dispatchAuth({ type: 'failed', failure: 'held' });
          return;
        case 'unchecked':
          void api.whoAmI().then((who) => {
            if (who.ok) dispatchAuth({ type: 'verified', principal: who.value, own: true });
            else dispatchAuth({ type: 'failed', failure: who.failure });
          });
          return;
        case 'unkept':
          dispatchAuth({ type: 'refused', line: 'This browser will not let the page keep your sign-in. Allow this site to keep data, then sign in again.' });
          return;
        default:
          if (platform.name === 'desktop' && result.code === 'operator_keep_save_failed') {
            dispatchAuth({ type: 'refused', line: 'Conch couldn’t save this sign-in to protected storage and ended it. Sign in again. To continue without saving, leave “Keep me signed in on this computer” unchecked on the code step.' });
            return;
          }
          if (platform.name === 'desktop' && result.code === 'operator_keep_save_unconfirmed') {
            dispatchAuth({ type: 'refused', line: 'Conch couldn’t save this sign-in to protected storage. You’re signed out here. The sign-in may still be active on the server. Sign in again, then open Settings and choose Your sign-ins to end it.' });
            return;
          }
          dispatchAuth({ type: 'codeRefused', line: codeRefusal(result) });
      }
    });
  }, [acceptPasswordSignIn]);

  const codeOver = useCallback((over: boolean) => {
    api.cancelCodeSignIn();
    dispatchAuth({ type: 'signOut', notice: over ? 'codeOver' : null });
  }, []);

  // Forgetting a stored sign-in that could not be checked (issue #469): it is
  // revoked if the server answers, then dropped, and signing in is open again.
  const forgetStored = useCallback(() => {
    void api.forgetStored().then((told) => {
      dispatchAuth({ type: 'signOut', notice: told ? null : 'untold' });
    });
  }, []);

  const previousOrigin = useRef(origin);
  useEffect(() => {
    if (previousOrigin.current === origin) return;
    previousOrigin.current = origin;
    for (const upload of uploadControllers.current.values()) upload.controller.abort();
    uploadControllers.current.clear();
    dispatchAttachments({ type: 'reset' });
  }, [origin, dispatchAttachments]);

  const composerTarget: Target | null = selected === null ? null : targetFor(targets, selected);
  const composerAudience = useMemo(() => composerTarget === null ? undefined : audienceForTarget(composerTarget), [composerTarget]);
  // Every change to the draft's images makes it a newer draft than any send
  // on its way (issue #1066), from the moment one is chosen, pasted or dropped.
  const editedImages = useCallback(() => {
    if (selected !== null) dispatchTargets({ type: 'edited', channel: selected });
  }, [selected]);
  const addAttachments = useCallback((files: readonly NewDraftAttachment[]) => {
    if (selected === null || channelId === null) return;
    editedImages();
    dispatchAttachments({ type: 'add', channel: selected, ...(composerAudience === undefined ? {} : { audience: composerAudience }), files });
  }, [selected, channelId, composerAudience, editedImages, dispatchAttachments]);
  const removeAttachment = useCallback((clientId: number) => {
    if (selected === null) return;
    editedImages();
    dispatchAttachments({ type: 'remove', channel: selected, ...(composerAudience === undefined ? {} : { audience: composerAudience }), clientId });
  }, [selected, composerAudience, editedImages, dispatchAttachments]);
  const spoilerAttachment = useCallback((clientId: number, spoiler: boolean) => {
    if (selected === null) return;
    dispatchAttachments({ type: 'spoiler', channel: selected, ...(composerAudience === undefined ? {} : { audience: composerAudience }), clientId, spoiler });
  }, [selected, composerAudience, dispatchAttachments]);
  const cancelAttachment = useCallback((clientId: number) => {
    if (selected === null) return;
    const attachment = attachmentsFor(attachmentsNow.current, selected, composerAudience).find((a) => a.clientId === clientId);
    if (attachment === undefined) return;
    editedImages();
    uploadControllers.current.get(`${String(attachmentsNow.current.generation)}:${String(clientId)}`)?.controller.abort();
    dispatchAttachments({
      type: 'cancelled',
      channel: selected,
      ...(composerAudience === undefined ? {} : { audience: composerAudience }),
      clientId,
      generation: attachmentsNow.current.generation,
      attempt: attachment.attempt,
    });
  }, [selected, composerAudience, editedImages, dispatchAttachments]);
  const retryAttachment = useCallback((clientId: number) => {
    if (selected === null || channelId === null) return;
    const attachment = attachmentsFor(attachmentsNow.current, selected, composerAudience).find((a) => a.clientId === clientId);
    if (attachment === undefined || attachment.status === 'ready' || attachment.status === 'uploading') return;
    if ((attachment.retryAt ?? 0) > performance.now()) return;
    editedImages();
    const frozen = freezeSend(channelId, selected, draftFor(draftsNow.current, selected), composerAudience, [attachment]);
    if (frozen !== null) void uploadOne(frozen, attachment);
  }, [selected, channelId, composerAudience, editedImages, freezeSend, uploadOne]);
  const composerAttachments: ComposerAttachmentContextValue = useMemo(() => ({
    attachments: selected === null ? noDraftAttachments : attachmentsFor(attachmentDrafts, selected, composerAudience),
    editing: editedImages,
    add: addAttachments,
    remove: removeAttachment,
    spoiler: spoilerAttachment,
    cancel: cancelAttachment,
    retry: retryAttachment,
  }), [attachmentDrafts, selected, composerAudience, editedImages, addAttachments, removeAttachment, spoilerAttachment, cancelAttachment, retryAttachment]);

  const voiceBar = <VoiceKeepAliveBar voice={platform.nativeVoice} />;
  const withVoiceBar = (page: ReactNode) => <>{voiceBar}{page}</>;

  // An invite link is answered before anything else, once a stored sign-in
  // has been checked, so the page can say who is signed in already.
  if (inviteCode !== null && auth.phase !== 'restoring') {
    const signedInAs = auth.phase === 'signedIn' || auth.phase === 'operatorWarning' ? auth.principal.name : null;
    return withVoiceBar(
      <Invite
        origin={origin}
        inviteCode={inviteCode}
        signedInAs={signedInAs}
        unchecked={signedInAs === null && api.heldElsewhere()}
        onNewPerson={leaveForInvite}
        onBack={() => {
          setInviteCode(null);
        }}
        onJoined={joined}
        onSignIn={(inviteChannels, inviter) => {
          setInviteCode(null);
          setDestination({ channels: inviteChannels, inviter });
        }}
      />
    );
  }

  // A sign-in link likewise, once a stored sign-in has been checked.
  if (signInCode !== null && auth.phase !== 'restoring') {
    const signedInAs = auth.phase === 'signedIn' || auth.phase === 'operatorWarning' ? auth.principal.name : null;
    return withVoiceBar(
      <SignInLink
        origin={origin}
        signInCode={signInCode}
        signedInAs={signedInAs}
        unchecked={signedInAs === null && api.heldElsewhere()}
        onSignOutFirst={leaveForInvite}
        onBack={() => {
          setSignInCode(null);
        }}
        onSignedIn={(who) => {
          joined(who, undefined);
        }}
      />
    );
  }

  if (settingUp && (auth.phase === 'signedOut' || auth.phase === 'checking')) {
    return withVoiceBar(
      <Setup
        key={setupGeneration}
        origin={origin}
        link={setupLink}
        onDone={(skipped) => {
          setSettingUp(false);
          dispatchAuth({ type: 'signOut', notice: skipped ? 'setupSkipped' : 'setupDone' });
        }}
        onBack={() => {
          setSettingUp(false);
        }}
      />
    );
  }

  switch (auth.phase) {
    case 'code':
      return withVoiceBar(
        <SignIn
          origin={origin}
          notice={null}
          checking={false}
          code={{ name: auth.name, until: auth.until, checking: auth.checking, ...(auth.line === undefined ? {} : { line: auth.line }) }}
          onSubmit={submit}
          onPassword={submitPassword}
          onCode={submitCode}
          onCodeOver={codeOver}
          onForget={forgetStored}
          onJoined={(who) => {
            joined(who, undefined);
          }}
        />
      );
    case 'restoring':
      return withVoiceBar(
        <main className="signin">
          <h1>Conch</h1>
          {auth.unreachable === true ? (
            <>
              <p role="status">Cannot reach the server. Trying again…</p>
              <div className="actions">
                <button type="button" onClick={() => { setRestoreAsked((n) => n + 1); }}>Try again</button>
                <button type="button" onClick={() => { dispatchAuth({ type: 'failed', failure: 'network' }); }}>Use another sign-in</button>
              </div>
            </>
          ) : <p role="status">Checking your sign-in…</p>}
        </main>
      );
    case 'signedOut':
    case 'checking':
      return withVoiceBar(
        <SignIn
          origin={origin}
          notice={auth.phase === 'signedOut' ? auth.notice : null}
          {...(auth.phase === 'signedOut' && auth.line !== undefined ? { line: auth.line } : {})}
          rateLimited={auth.phase === 'signedOut' && auth.rateLimited === true}
          checking={auth.phase === 'checking'}
          onSubmit={submit}
          onPassword={submitPassword}
          onForget={forgetStored}
          onJoined={(who) => {
            joined(who, undefined);
          }}
          onSetup={() => {
            setSettingUp(true);
          }}
        />
      );
    case 'elsewhere': {
      const { principal: who } = auth;
      return withVoiceBar(
        <SignedInElsewhere
          origin={origin}
          name={displayName(who)}
          onContinue={() => { dispatchAuth({ type: 'recheck', sought: { id: who.id } }); }}
          onBack={() => { dispatchAuth({ type: 'signOut' }); }}
        />
      );
    }
    case 'signInComplete':
      return withVoiceBar(<SignInComplete origin={origin} line={auth.line} onContinue={() => { dispatchAuth({ type: 'continue' }); }} />);
    case 'operatorWarning':
      return withVoiceBar(
        <OperatorWarning
          name={auth.principal.name}
          onContinue={() => {
            if (api.continueAsOperator()) dispatchAuth({ type: 'continue' });
            else dispatchAuth({ type: 'failed', failure: 'invalid' });
          }}
          onSignOut={() => {
            signOut();
          }}
        />
      );
    case 'signedIn':
      if (preview.state.phase === 'on') {
        // Preview as member: the shell draws the preview store and nothing of
        // the administrator's own channels, chat, people or voice. A new key
        // so no state of the normal shell (Settings open, say) carries in.
        const { store, selected: shown, problem } = preview.state;
        return (
          <Lobby
            key="preview"
            origin={origin}
            name={shownName}
            me={auth.principal.id}
            channels={{ channels: store.channels, loaded: true, selected: shown }}
            unread={noUnread}
            connection={connection}
            band={<><PreviewBanner store={store} problem={problem} onExit={preview.exit} onRefresh={preview.refresh} />{voiceBar}</>}
            conversation={<PreviewConversation store={store} channel={shown} />}
            panel={<AvatarUnauthorized.Provider value={onUnauthorized}><PreviewPanel store={store} channel={shown} /></AvatarUnauthorized.Provider>}
            newChannel={<PreviewControls store={store} />}
            voice={<PreviewVoice store={store} channel={shown} />}
            invites={null}
            onOpen={preview.select}
            onRetry={() => {
              setAttempt((n) => n + 1);
            }}
            onSignOut={signOut}
            onSignOutEverywhere={signOutEverywhere}
            signOutProblem={everywhereFailed}
          />
        );
      }
      return (
        <AvatarUnauthorized.Provider value={onUnauthorized}>
        <Pictures.Provider value={pictures}>
        <ManifestReads.Provider value={manifestReads}>
        <PreviewEntry.Provider value={previewEntry}>
        <ComposerAttachmentProvider value={composerAttachments}>
        {/* whoami reports whether the signed-in credential may use DM routes. */}
        <DmContext.Provider value={dmAccess}>
        <DmMissedCalls.Provider value={missedCallMarks}>
        <BlocksProvider value={blocks}>
        {/* Chat translation (issue #2837): one client per person, asking
            nothing unless whoami says the server offers translation. */}
        <TranslationProvider key={auth.principal.id} available={auth.principal.capabilities?.translation === true} hub={personHub} guest={visit !== null} onUnauthorized={onUnauthorized}>
        <ModerationReads.Provider value={rereadModeration}>
        <Lobby
          origin={origin}
          name={shownName}
          me={auth.principal.id}
          arrivals={arrivals}
          avatar={auth.principal.avatar_sha256}
          nativeVoiceLabel={nativeVoice.present ? nativePhoneVoiceLabel(nativeVoice.view) : undefined}
          privateCalls={dm === null ? undefined : { api: privateCallAPI, ...(platform.privateCallMedia ?? { media: browserCallMedia, MediaControls: BrowserCallControls }) }}
          temporary={auth.principal.server_mode === 'temporary'}
          passwordSet={auth.principal.auth?.password_set === true}
          banner={
            <>
              {preview.notice === null ? null : (
                <div role="status" className="banner destination">
                  <p>{preview.notice}</p>
                  <button type="button" onClick={preview.dismissNotice}>
                    Dismiss
                  </button>
                </div>
              )}
              {/* A member's own notices, such as a password set through a link
                  someone else made (issue #2042): on a sign-in of their own. */}
              <AccountNotices state={accountNotices} />
              {/* The owner is asked once what members can do, while the
                  server's setup choice is pending (Permissions V2 B1). */}
              {visit === null ? <SetupChoiceCard who={auth.principal} refresh={permissionsTick} onUnauthorized={onUnauthorized} /> : null}
              {visit === null ? null : <GuestVisit guest={visit} insecure={needsHttps(origin)} onConvert={convert} onEnd={endVisit} onForget={forgetVisit} />}
              {missing.length === 0 || destination === null ? null : (
                <div role="status" className="banner destination">
                  <p>
                    Signing in did not use the invite from {destination.inviter}: this account is not in {channelWords(missing)}.
                    Ask {destination.inviter} to add you.
                  </p>
                  <button
                    type="button"
                    onClick={() => {
                      setDestination(null);
                    }}
                  >
                    Dismiss
                  </button>
                </div>
              )}
            </>
          }
          {...(visit === null
            ? {}
            : {
                visit: (
                  <p className="hint">
                    You are visiting as a temporary guest. To leave, use End visit at the top of the conversation: closing the
                    tab does not end the visit.
                  </p>
                ),
              })}
          channels={channels}
          unread={unread}
          decisions={decisionCounts}
          feedShown={feed.shown && held?.history === 'ready' && held.byId.size > 0}
          directoryTick={directory.tick + permissionsTick}
          {...(auth.principal.kind === 'human' && visit === null
            ? {
                onBrowse: (name: string) => {
                  setBrowseAsk((ask) => ({ n: (ask?.n ?? 0) + 1, name }));
                },
              }
            : {})}
          occupancy={occupancy}
          voiceNames={voiceNames}
          notificationCenter={
            <NotificationCenter alerts={notifications.alerts} onOpen={notifications.openAlert} onClear={notifications.clearAlerts} decisions={decisions} onOpenDecision={openDecision} />
          }
          connection={connection}
          panel={
            <>
              <MembersPanel
                agents={agents}
                now={now}
                approvals={openApprovals?.approvals}
                lastPosts={channelId === null ? undefined : lastPosts.get(channelId)}
                controls={
                  currentChannel === null
                    ? null
                    : {
                        channel: currentChannel,
                        channels: channels.channels,
                        viewer: { ...auth.principal, guest: visit !== null },
                        // A reconnect owes no frame for what changed while it was down, so the
                        // picker also re-reads on the permission tick every socket open bumps.
                        directoryTick: directory.tick + permissionsTick,
                        onUnauthorized,
                      }
                }
              />
              {auth.principal.kind === 'human' && visit === null ? (
                <CommunityMembers viewer={auth.principal.id} who={auth.principal} origin={origin} permissionsTick={permissionsTick} directoryTick={directory.tick} channelIds={channels.channels.map((c) => String(c.id)).join(',')} onUnauthorized={onUnauthorized} />
              ) : null}
            </>
          }
          appearance={<><AppearanceSettings value={appearance} onChange={changeAppearance} /><TranslationSettings guest={visit !== null} /></>}
          account={
            <>
              <div className="standing">
                <h3>Your role</h3>
                <p>{administrationLine(auth.principal, channels.channels, visit !== null)}</p>
                {/* A member's rights, read from whoami (design §10.1). */}
                {auth.principal.role === 'member' && visit === null && memberLine(auth.principal) !== null ? (
                  <p className="hint">{memberLine(auth.principal)}</p>
                ) : null}
                {/* Each denied item, with a "Why?" about themselves (issue #3255). */}
                {auth.principal.role === 'member' && visit === null && auth.principal.kind === 'human' ? <OwnWhy who={auth.principal} onUnauthorized={onUnauthorized} /> : null}
              </div>
              <NotificationSettings
                policy={notifications.policy}
                native={notifications.native}
                permission={notifications.browserPermission}
                supported={notifications.browserSupported}
                channels={channels.channels}
                muted={notifications.muted}
                onToggleMute={notifications.toggleMute}
                {...(principal !== null && principal.kind === 'human' && visit === null ? {
                  overrides: { settings: notifications.channelSettings, loaded: notifications.channelSettingsLoaded, onClear: notifications.clearChannelSettings },
                } : {})}
                direct={dm === null ? undefined : {
                  conversations: dm.inbox.state.conversations,
                  muted: notifications.mutedDms,
                  onToggleMute: notifications.toggleDmMute,
                }}
                push={{
                  state: push.state,
                  failure: push.failure,
                  mutesCut: push.mutesCut,
                  onEnable: () => {
                    void push.enable();
                  },
                  onDisable: () => {
                    void push.disable();
                  },
                }}
                onPolicy={notifications.setPolicy}
                onEnable={() => {
                  void notifications.enableNative();
                }}
              />
              <TypingSetting />
              {auth.principal.kind === 'human' && visit === null ? (
                <>
                  <BlockedPeople />
                  {auth.principal.role === 'operator' && !operatorSession(auth.principal) ? <ScriptCredentialHint who={auth.principal} /> : null}
                  <AccountNotices state={{
                    ...accountNotices,
                    notices: auth.principal.auth === undefined
                      ? accountNotices.notices
                      : accountNotices.notices.filter((notice) => notice.kind !== 'password_set_by_link'),
                  }} />
                </>
              ) : null}
            </>
          }
          profilePicture={auth.principal.kind === 'human' && visit === null ? (
            <AvatarSettings
              key={scopeKey(origin, auth.principal.id)}
              id={auth.principal.id}
              avatar={auth.principal.avatar_sha256}
              onChanged={(sha256) => {
                // A whoami already in flight predates this write.
                whoReads.current++;
                dispatchAuth({ type: 'refreshed', principal: { ...auth.principal, avatar_sha256: sha256 ?? undefined } });
              }}
              onUnauthorized={onUnauthorized}
            />
          ) : null}
          accountSecurity={auth.principal.kind === 'human' && visit === null ? (
            <>
              {/* A person renames themselves; an agent's name is an operator's to
                  set, and a guest's is its handle (issue #713). */}
              <ChangeName
                key={scopeKey(origin, auth.principal.id)}
                id={auth.principal.id}
                name={auth.principal.name}
                onRenamed={(p) => {
                  dispatchAuth({ type: 'renamed', name: p.name });
                  // A whoami already in flight may predate this write. The
                  // new read drops it, and brings what else it was asked for.
                  readWho();
                  sendSettingsSignal('name', origin, p.id, true);
                }}
                onUnauthorized={onUnauthorized}
              />
              {/* A server that predates passwords says nothing of them. */}
              {auth.principal.auth === undefined ? null : (
                <PasswordSettings
                  who={auth.principal}
                  insecure={needsHttps(origin)}
                  held={signingOutNow ? 'Signing out. The password cannot change meanwhile.' : null}
                  notice={
                    <AccountNotices state={{
                      ...accountNotices,
                      notices: accountNotices.notices.filter((notice) => notice.kind === 'password_set_by_link'),
                    }} />
                  }
                  onChanged={refreshWho}
                  onUnauthorized={onUnauthorized}
                />
              )}
            </>
          ) : null}
          {...(visit === null
            ? {
                signIns: (endThis: (label: string, mark: api.CredentialMark | null) => void) => (
                  <YourSignIns
                    accountName={auth.principal.name}
                    onEndThis={endThis}
                    onUnauthorized={onUnauthorized}
                    // Add a device is a member's alone (design §6.2): an
                    // operator signs in elsewhere with a password and a code.
                    addDevice={
                      auth.principal.kind === 'human' && auth.principal.role === 'member' && auth.principal.auth !== undefined ? (
                        <AddDevice origin={origin} insecure={needsHttps(origin)} onUnauthorized={onUnauthorized} />
                      ) : null
                    }
                  />
                ),
              }
            : {})}
          onSettingsOpen={readWho}
          admin={
            // By role on purpose: the console's routes are accessOperator, and
            // its sections gate their own writes with canDo.
            auth.principal.role === 'operator' ? (
              // The names the page knows are the open channel's members.
              <AdminConsole
                who={auth.principal}
                origin={origin}
                channels={channels.channels}
                names={memberNames}
                permissionsChanged={permissionsTick}
                directoryChanged={directory.tick}
                onChannelsChanged={refreshChannels}
                onUnauthorized={onUnauthorized}
              />
            ) : null
          }
          overlay={
            asking ? (
              <Reauth operator={auth.principal.role === 'operator' && auth.principal.auth?.totp_enrolled === true} insecure={needsHttps(origin)} onDone={finishReauth} onUnauthorized={onUnauthorized} />
            ) : null
          }
          report={<ReportProblem onUnauthorized={onUnauthorized} />}
          voice={
            <ModerationScope who={auth.principal} members={agents.membersFor === channelId ? agents.members : []} guest={visit !== null}><VoiceStatus
              signedIn={signedIn}
              channel={selected}
              viewer={auth.principal.id}
              viewerName={shownName}
              people={live.people}
              voiceAllowed={voiceAllowed}
              cameraAllowed={cameraAllowed}
              reachable={connection === 'connected'}
              channels={channels.channels}
              occupancy={occupancy}
              volumesKept={volumesKept}
              onUnauthorized={onUnauthorized}
              onOpen={onOpen}
            /></ModerationScope>
          }
          // Operators and each channel's managers may rename it, and set its
          // topic, from that row's ⋯ menu (issues #728, #1135, #1504). A visit
          // gets neither.
          canRename={(channel) => visit === null && (canDo(auth.principal, 'manage_channels') || channel.manages === true)}
          renderRename={(channel, close) => (
            <RenameChannel
              channel={channel}
              onRenamed={(renamedTo) => {
                renamed(renamedTo.id, renamedTo.name);
              }}
              onStale={refind}
              onUnauthorized={onUnauthorized}
              onClose={close}
            />
          )}
          canSetTopic={(channel) => visit === null && (canDo(auth.principal, 'manage_channels') || channel.manages === true)}
          renderTopic={(channel, close) => (
            <SetTopic
              channel={channel}
              onSet={(updated) => {
                dispatchChannels({ type: 'topic', id: updated.id, topic: updated.topic });
              }}
              onUnauthorized={onUnauthorized}
              onLost={refreshChannels}
              onClose={close}
            />
          )}
          // Holders of manage_channels make a channel public or private, a
          // default or not, from its ⋯ menu (issue #1183). whoami says who
          // holds it; the server decides each change. An account member may
          // leave a listed channel; a guest visit uses End visit (#1095).
          canManage={visit === null && canDo(auth.principal, 'manage_channels')}
          renderSettings={(channel, change, close) => (
            <ChannelSettingsAsk
              channel={channel}
              change={change}
              onApplied={(now) => {
                dispatchChannels({ type: 'settings', id: now.id, visibility: now.visibility, default: now.default, archivedAt: now.archived_at, posting: now.posting });
              }}
              onUnauthorized={onUnauthorized}
              onLost={refreshChannels}
              onClose={close}
            />
          )}
          {...(auth.principal.kind === 'human' && visit === null ? { onLeft: leftChannel } : {})}
          onLeaveLost={refreshChannels}
          {...(auth.principal.kind === 'human' && visit === null ? {
            channelNotifications: {
              policy: notifications.policy,
              legacyMuted: notifications.muted,
              settings: notifications.channelSettings,
              isKnown: notifications.isChannelSettingKnown,
              onLevel: notifications.setChannelLevel,
              onMute: notifications.muteChannel,
            },
          } : {})}
          onUnauthorized={onUnauthorized}
          onOpenApproval={(approval: number, channel: number) => {
            // From the console's Requests section (issue #3256): the card is
            // in the approval's channel, which the caller is in or the
            // section offers no button.
            const at = channels.channels.find((c) => c.id === channel);
            if (at !== undefined) openDecision({ id: approval, title: '', channel: at.name });
          }}
          {...(auth.principal.may_invite === true && channels.channels.length > 0
            ? {
                onAddPerson: () => {
                  // The member-link panel. A member link names no channel (#990):
                  // it lands people in the server's default channels.
                  setInviteAsk((ask) => ({ n: (ask?.n ?? 0) + 1 }));
                },
              }
            : {})}
          {...(auth.principal.may_invite === true
            ? {
                onInviteTo: (channel) => {
                  setInviteAsk((ask) => ({ n: (ask?.n ?? 0) + 1, channelId: channel.id }));
                },
              }
            : {})}
          newChannel={
            // Any member browses the directory and, where whoami says they may,
            // makes a public or private channel; the server decides each.
            auth.principal.kind === 'human' && visit === null ? (
              <>
                <ChannelDirectory
                  channels={channels.channels}
                  onJoined={(channel) => {
                    setSearchOpen(false);
                    selectDm(null);
                    enterChannel(channel);
                  }}
                  onLeft={leftChannel}
                  onOpen={onOpen}
                  onUnauthorized={onUnauthorized}
                  {...(browseAsk === undefined ? {} : { reveal: browseAsk })}
                />
                {canDo(auth.principal, 'create_public_channels') || canDo(auth.principal, 'create_private_channels') ? (
                  <CreateChannel
                    asks={createAsks}
                    canPublic={canDo(auth.principal, 'create_public_channels')}
                    canPrivate={canDo(auth.principal, 'create_private_channels')}
                    onCreated={(channel) => {
                      selectDm(null);
                      enterChannel(channel);
                    }}
                    onUnauthorized={onUnauthorized}
                    onLost={refreshChannels}
                  />
                ) : null}
              </>
            ) : null
          }
          invites={
            // Everyone signed in is offered the panel; one whose right to make
            // links is off is told why and gets no form (issue #990). A guest
            // visit has none.
            visit === null ? (
              <InvitePanel
                origin={origin}
                me={auth.principal}
                request={inviteAsk === undefined ? undefined : { n: inviteAsk.n, channel: inviteChannel }}
                onUnauthorized={onUnauthorized}
              />
            ) : null
          }
          firstRun={
            // Whoever may make a channel (POST /v1/channels checks
            // create_public_channels and create_private_channels in the
            // store) on a server with no channels is shown what to do first;
            // anyone else keeps the channel list's own line.
            channels.loaded &&
            channels.channels.length === 0 &&
            (canDo(auth.principal, 'create_public_channels') || canDo(auth.principal, 'create_private_channels')) &&
            visit === null ? (
              <FirstRun
                operator={auth.principal.role === 'operator'}
                onMakeChannel={() => {
                  setCreateAsks((n) => n + 1);
                }}
              />
            ) : null
          }
          conversation={
            selected === null || channelId === null ? (linkNotice === '' ? null : <p role="status">{linkNotice}</p>) : (
              <ModerationScope who={auth.principal} members={agents.membersFor === channelId ? agents.members : []} guest={visit !== null}>
                {agents.state.detail === null ? null : <RunDetail agents={agents} now={now} onGoToMessage={goToMessage} />}
                {!searchOpen ? null : (
                  <SearchPanel
                    key={channelId}
                    channelId={channelId}
                    channel={selected}
                    live={live.status}
                    people={live.people}
                    nets={live.nets}
                    viewer={auth.principal.id}
                    onMissing={onMissing}
                    onUnauthorized={onUnauthorized}
                    onClose={() => {
                      setSearchOpen(false);
                    }}
                  />
                )}
                {linkNotice === '' ? null : <p role="status">{linkNotice}</p>}
                <div className="conversation-body" hidden={feedReplaced}>
              <TypingContext.Provider value={typing}>
              <Conversation
                feedRef={feed.ref}
                highlightedId={highlightedId}
                highlightRequest={highlightRequest}
                key={channelId}
                openingMark={openingMark}
                density={appearance.density}
                historyBounded={agents.membersFor === channelId && (agents.members.find((m) => m.principal_id === auth.principal.id)?.history_after ?? 0) > 0}
                channelId={channelId}
                channel={selected}
                topic={currentChannel?.topic}
                {...(currentChannel?.visibility === undefined ? {} : { visibility: currentChannel.visibility })}
                archived={isArchived(currentChannel)}
                announcementOnly={postingRestricted(currentChannel ?? undefined, auth.principal, visit !== null)}
                chat={chatFor(chat, selected)}
                live={live.status}
                rereading={live.rereading}
                people={live.people}
                nets={live.nets}
                monitored={live.monitored}
                viewer={auth.principal.id}
                draft={draftFor(drafts, selected)}
                target={targetFor(targets, selected)}
                onDraft={(text) => {
                  dispatchDrafts({ type: 'edit', channel: selected, text });
                  // Whatever is typed or inserted now is a newer draft than
                  // any send on its way (issue #1066).
                  dispatchTargets({ type: 'edited', channel: selected });
                }}
                onTarget={chooseTarget}
                onSend={(body, audience, files?: readonly DraftAttachment[]) => {
                  send(channelId, selected, body, audience, files ?? []);
                }}
                onReplySend={(body, root, audience) => {
                  send(channelId, selected, body, audience, [], root);
                }}
                onRetrySend={(localId) => {
                  retrySend(channelId, selected, localId);
                }}
                onDismissSend={(localId) => {
                  const pending = chatFor(chatNow.current, selected).pending.find((p) => p.localId === localId);
                  dispatchChat({ type: 'discard', channel: selected, localId, ...(pending?.requestId === undefined ? {} : { requestId: pending.requestId }) });
                }}
                onEdited={edited}
                onEditFinal={editFinal}
                onLoadOlder={live.loadOlder}
                reading={live.reading}
                onReload={live.retry}
                onSearch={() => {
                  setSearchOpen(true);
                }}
                onUnauthorized={onUnauthorized}
                onBottom={(atBottom) => {
                  setBottom((prev) => (prev.channel === channelId && prev.atBottom === atBottom ? prev : { channel: channelId, atBottom }));
                }}
              />
              </TypingContext.Provider>
                </div>
              </ModerationScope>
            )
          }
          onOpen={onOpen}
          onRetry={() => {
            setAttempt((n) => n + 1);
          }}
          onSignOut={signOut}
          onSignOutEverywhere={signOutEverywhere}
          signOutProblem={everywhereFailed}
        />
        </ModerationReads.Provider>
        </TranslationProvider>
        </BlocksProvider>
        </DmMissedCalls.Provider>
        </DmContext.Provider>
        </ComposerAttachmentProvider>
        </PreviewEntry.Provider>
        </ManifestReads.Provider>
        </Pictures.Provider>
        </AvatarUnauthorized.Provider>
      );
  }
}

function audienceForTarget(target: Target): Audience | undefined {
  if (target.whisper !== null) return { kind: 'principals', principal_ids: [...target.whisper] };
  if (target.net !== null) return { kind: 'net', net_id: target.net };
  return undefined;
}

// storedAudienceOf is a send's audience as it is kept when a 401 gives its
// text back, with the net that was under its whisper: null for the whole
// channel. It came back, so it is protected.
function storedAudienceOf(audience: Audience | undefined, netUnder: number | undefined): StoredTarget | null {
  if (audience === undefined) return null;
  if (audience.kind === 'principals') return { net: netUnder ?? null, whisper: [...audience.principal_ids], protected: true };
  return { net: audience.net_id, whisper: null, protected: true };
}

function audienceForScope(scope: string): Audience | undefined {
  if (scope === 'channel') return undefined;
  if (scope.startsWith('net:')) return { kind: 'net', net_id: Number(scope.slice(4)) };
  return { kind: 'principals', principal_ids: scope.slice(11).split(',').map(Number) };
}

interface FrozenSend {
  readonly origin: string;
  readonly principal: number;
  readonly channelId: number;
  readonly channel: string;
  readonly channelEpoch: number;
  readonly generation: number;
  readonly requestId: string;
  readonly body: string;
  readonly audience?: Audience;
  // The net under a whisper when it was sent from the composer (issue #1039).
  readonly netUnder?: number;
  readonly threadRootId?: number;
  readonly attachments: readonly DraftAttachment[];
  readonly payload?: ReturnType<typeof attachmentPayload>;
}

function administrationLine(who: WhoAmIResponseV1, channels: readonly { readonly name: string; readonly manages?: boolean }[], guest: boolean): string {
  if (who.role === 'operator' && who.owner === true) return 'You are the owner.';
  if (who.role === 'operator') return 'You are an operator. Only the owner changes roles or acts on the owner.';
  if (guest) return 'You are a guest; a visit cannot hold any right.';
  const managed = channels.filter((channel) => channel.manages === true).map((channel) => channel.name);
  if (managed.length > 0) return `You manage ${channelWords(managed)}.`;
  return 'You are a member.';
}

// signInReplaced says why ending this browser's sign-in from Your sign-ins
// did nothing: the credential the question named changed after it was asked
// (issue #2706).
const signInReplaced = 'This sign-in changed after you were asked, as a password change does. Nothing was ended: ask again from Your sign-ins.';

// passwordRefusal is the line shown for a refused password sign-in. Every
// wrong name or password is the server's one answer, and the page's too.
function passwordRefusal(result: api.InviteRefusal): string {
  switch (result.code) {
    case 'auth_failed':
    case 'invalid_request':
      return 'The name or password is not right.';
    case 'rate_limited':
      return `Too many tries. Try again in ${waitWords(result.retryAfter)}.`;
    default:
      return refusalLine(result);
  }
}

// codeRefusal is the line shown for a refused code, while the step is open.
function codeRefusal(result: api.InviteRefusal): string {
  if (result.failure === 'network') return 'Cannot reach the server. Try the code again.';
  switch (result.code) {
    case 'auth_failed':
    case 'invalid_request':
      return 'That code is not right. Type the code the app shows now.';
    case 'rate_limited':
      return `Too many tries. Try again in ${waitWords(result.retryAfter)}.`;
    default:
      return refusalLine(result);
  }
}

// everywhereFailure is the line shown when sign out everywhere did not happen.
function everywhereFailure(result: { readonly failure: api.ApiFailure; readonly code?: string }): string {
  if (result.failure === 'network') return 'Could not sign out everywhere: the server cannot be reached. You are still signed in; try again.';
  if (result.code === 'last_operator') return 'Could not sign out everywhere: you are the only operator who can sign in.';
  return 'Could not sign out everywhere: the server refused. You are still signed in.';
}
