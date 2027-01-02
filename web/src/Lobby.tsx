import { useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from 'react';
import { PrivateCallBanner, PrivateCallProvider, type PrivateCallOptions } from './calls/PrivateCallControls';
import { ChannelList, type ChannelNotificationControls } from './ChannelList';
import { ChannelNav, usePageShortcuts } from './ChannelNav';
import { UserPanel } from './UserPanel';
import { GroupsPanel } from './ChannelGroups';
import { visualOrder } from './arrangement';
import { formattingControls } from './Composer';
import { useArrangement } from './useArrangement';
import { onCredentialReplacing, type CredentialMark } from './api';
import { passwordChangeWait, useCredentialReplacing } from './useCredentialReplacing';
import type { SettingsChange } from './ChannelSettingsAsk';
import { channelVoiceBusy, leaveVoiceForCall, readKey } from './voice/useVoice';
import { translationSettingsHeading } from './translation/About';
import { keyLabel } from './voice/keys';
import { talkKeyInUse } from './voice/native/words';
import type { InVoice } from './voice/useOccupancy';
import { ChannelJoin, type ChannelJoinHandler } from './voice/channelJoin';
import { headingId } from './Conversation';
import { Avatar, Glyph } from './Icons';
import { AndroidAppBanner, useAndroidAppBanner } from './AndroidAppBanner';
import { desktopAppUrl } from './desktopApp';
import { downloadChoicePath, downloadPagePath } from './download';
import { KeyboardShortcuts, matchesShortcut, navigationShortcuts } from './KeyboardShortcuts';
import { DmInbox } from './dm/DmInbox';
import { DmOpened, useDm } from './dm/DmContext';
import { DmRoute } from './dm/DmRoute';
import { ServerVersion, TemporaryBanner, useServerHealth } from './ServerVersion';
import { AddPerson, JoiningSettings, OpenApproval, OpenTranslationSettings, SettingsOpen, type JoiningRequest, type OpenApprovalCard } from './joiningSettings';
import { dismissOnEscape, DrawerOver, LeaveDrawer, OverlayReport, setPageModal, usePageModal } from './pageModal';
import { ShowConversation } from './NotificationCenter';
import { MicTestShown, phoneViews, RosterInList, phoneVoiceLabel, ShowChat, useAppHeight, usePhone, useRoomForBanner, VoicePhase, VoiceWatching, VoiceSheet, VoiceStrip, type PhoneView } from './phone';
import { platform } from './platform';
import { DesktopOS } from './platform/os';
import type { ChannelV0 } from './schema/channel';
import { StageHost } from './stage';
import type { ChannelsState } from './state/channels';
import { connectionLabel, type ConnectionState } from './state/connection';
import { publishUnread } from './state/unread';
import type { Phase } from './voice/connection';
import { KeyboardShortcutsEntry } from './Settings';
import { YourServers } from './YourServers';

// At this width and wider the members panel is a column beside the
// conversation; below it, a panel drawn over the page (issue #536). The same
// width is in app.css.
const wide = '(min-width: 1100px)';
const channelVoice = { isBusy: () => channelVoiceBusy(), leave: leaveVoiceForCall };
const desktopAppDismissalKey = 'conch.web.voice.desktop-app-hint.v1';

function isWide(): boolean {
  return typeof window.matchMedia !== 'function' || window.matchMedia(wide).matches;
}

// A landmark takes programmatic focus without becoming a regular tab stop
// or gaining focus when someone clicks an empty part of it (issue #2196).
function focusLandmark(target: HTMLElement, options?: FocusOptions): void {
  const temporary = !target.hasAttribute('tabindex');
  if (temporary) target.tabIndex = -1;
  target.focus(options);
  if (!temporary) return;
  if (document.activeElement === target) target.addEventListener('blur', () => { target.removeAttribute('tabindex'); }, { once: true });
  else target.removeAttribute('tabindex');
}

// The talk key as the person knows it: the browser's key for this tab, or the
// desktop app's native one (undefined when none is set there).
function talkKeyName(): string | undefined {
  return platform.nativeVoice === undefined ? keyLabel(readKey()) : talkKeyInUse(platform.nativeVoice.snapshot());
}

// useWide follows the window across the breakpoint. Only classes and focus
// follow it: nothing is mounted or unmounted, so a call or a share carries on.
function useWide(): boolean {
  const [wideNow, setWide] = useState(isWide);
  useEffect(() => {
    if (typeof window.matchMedia !== 'function') return;
    const query = window.matchMedia(wide);
    const change = () => {
      setWide(query.matches);
    };
    query.addEventListener('change', change);
    return () => {
      query.removeEventListener('change', change);
    };
  }, []);
  return wideNow;
}

// What signing out costs, said before it is done (issue #493). A person
// with no password (one who joined before passwords, or was made by an
// operator) can only be let back into this account by an operator; one with
// a password signs in again with it (issue #713).
export const signOutWarning = 'To come back into this account, you will need a new link from an operator.';
export const passwordSignOutWarning = 'To come back into this account, sign in again with your name and password.';
// A question with a label names one credential, by its mark (issue #2706).
type SignOutConfirmation =
  | { readonly kind: 'here'; readonly label?: string; readonly mark?: CredentialMark | null }
  | { readonly kind: 'everywhere' };

function signOutQuestion(confirmation: SignOutConfirmation, passwordSet: boolean, desktop: boolean): string {
  const warning = passwordSet ? passwordSignOutWarning : signOutWarning;
  const place = desktop ? 'this app' : 'this browser';
  if (confirmation.kind === 'everywhere') return `Sign out on every device, ${place} included? ${warning}`;
  if (confirmation.label !== undefined) return `End the sign-in “${confirmation.label}”? ${warning}`;
  return `Sign out of ${place}? ${warning}`;
}

// The lobby: a top bar (who, which server, the connection, Invite, Members,
// Settings), channels on the left, the open channel in the middle, the
// members panel on the right, and the voice strip across the bottom. The
// middle is the conversation the caller gives it; the panel is the caller's
// too (who is here and what is running).
export function Lobby({
  origin,
  name,
  me = 0,
  avatar,
  temporary,
  channels,
  unread,
  decisions,
  feedShown = false,
  occupancy,
  voiceNames,
  notificationCenter,
  connection,
  conversation,
  firstRun,
  panel,
  voice,
  nativeVoiceLabel,
  invites,
  newChannel,
  canRename,
  renderRename,
  canSetTopic,
  renderTopic,
  canManage,
  renderSettings,
  onInviteTo,
  onLeft,
  onLeaveLost,
  channelNotifications,
  onUnauthorized,
  onAddPerson,
  onOpenApproval,
  account,
  profilePicture,
  accountSecurity,
  appearance,
  signIns,
  report,
  onOpen,
  arrivals = 0,
  onBrowse,
  directoryTick = 0,
  onRetry,
  onSignOut,
  onSignOutEverywhere,
  signOutProblem,
  passwordSet = false,
  banner,
  band,
  privateCalls,
  visit,
  admin,
  onSettingsOpen,
  overlay,
}: {
  readonly privateCalls?: PrivateCallOptions;
  readonly origin: string;
  readonly name: string;
  // The signed-in principal's id and picture, for the top bar and drawer.
  readonly me?: number;
  readonly avatar?: string | null;
  // Whoami said this is a temporary server (ADR-011): the banner shows.
  readonly temporary?: boolean;
  readonly channels: ChannelsState;
  readonly unread: ReadonlyMap<string, number>;
  // How many approvals wait for the viewer's decision in each channel, by
  // channel id (issue #2689); absent, none are shown.
  readonly decisions?: ReadonlyMap<number, number>;
  // The open channel's feed has messages on screen (issue #2684).
  readonly feedShown?: boolean;
  // Who is in each channel's voice (issues #596, #1103), shown in the list,
  // and the names the page has for them by principal id.
  readonly occupancy?: InVoice;
  readonly voiceNames?: ReadonlyMap<number, string>;
  readonly notificationCenter?: ReactNode;
  readonly connection: ConnectionState;
  readonly conversation: ReactNode;
  // The first-run panel for an operator with no channels (issue #1032). It
  // stands where the conversation would; on a phone, where that is not shown
  // with nothing open, it is drawn in the Channels view instead. Never both.
  readonly firstRun?: ReactNode;
  readonly panel: ReactNode;
  // The voice section: kept by the caller, which owns the voice client. It is
  // rendered in one place only, the strip, whatever the window's width.
  readonly voice: ReactNode;
  // The desktop helper's state for the status line in a narrow window.
  readonly nativeVoiceLabel?: string;
  // "Invite someone" (issue #440), or null for a person who may not invite.
  readonly invites: ReactNode;
  // "New channel" (issue #695), under the channel list, or null for a person
  // who may not make one.
  readonly newChannel?: ReactNode;
  // Per-channel actions in each row's ⋯ menu (issues #1135, #1095): who may
  // rename or set the topic of which channel, their forms, the opener of the
  // invite panel, and the channel-removal handler after a Leave succeeds.
  readonly canRename?: (channel: ChannelV0) => boolean;
  readonly renderRename?: (channel: ChannelV0, close: () => void) => ReactNode;
  // Whether this viewer may set that channel's topic (an operator, or its
  // manager); absent, nobody. The server still decides.
  readonly canSetTopic?: (channel: ChannelV0) => boolean;
  // The set-topic form for a channel, shown in place under its row; `close`
  // hides it and returns focus to the row's ⋯.
  readonly renderTopic?: (channel: ChannelV0, close: () => void) => ReactNode;
  readonly canManage?: boolean;
  readonly renderSettings?: (channel: ChannelV0, change: SettingsChange, close: () => void) => ReactNode;
  readonly onInviteTo?: (channel: ChannelV0) => void;
  readonly onLeft?: (name: string) => void;
  readonly onLeaveLost?: () => void;
  // Each channel's notifications, in its ⋯ menu (issue #1831); absent, none.
  readonly channelNotifications?: ChannelNotificationControls;
  readonly onUnauthorized?: () => void;
  // The console's Members section asks for the member-link panel (issue
  // #1020, "Add a person"): Settings closes, then the page opens it.
  readonly onAddPerson?: () => void;
  // The console's Requests section opens an approval's card (issue #3256):
  // Settings closes, then the page opens the channel with the card in view.
  readonly onOpenApproval?: OpenApprovalCard;
  // The caller's standing and preferences, in Settings.
  readonly account?: ReactNode;
  // The profile picture sits beside the name, above Account and security.
  readonly profilePicture?: ReactNode;
  readonly accountSecurity?: ReactNode;
  readonly appearance?: ReactNode;
  // "Your sign-ins" (issue #496), in Settings. Ending this browser's own
  // sign-in is signing out, so the section is handed endThis, which asks the
  // sign-out's question.
  readonly signIns?: (endThis: (label: string, mark: CredentialMark | null) => void) => ReactNode;
  // "Report a problem" (issue #446): in Settings beside the sign-outs, and
  // again where the page says it cannot reach the server.
  readonly report?: ReactNode;
  readonly onOpen: (channel: string) => void;
  // Goes up when a link or a notification opened something, or a link could
  // not be opened and the conversation says so.
  readonly arrivals?: number;
  // The quick switcher's "Join" rows: show that public channel's directory row.
  // Absent for a viewer with no directory.
  readonly onBrowse?: (channel: string) => void;
  // Changes when the directory or the viewer's permissions did (issue #1492).
  readonly directoryTick?: number;
  readonly onRetry: () => void;
  // expected: the credential a labelled question named; the sign-out acts
  // only while it is still the one held.
  readonly onSignOut: (expected?: CredentialMark | null) => void;
  // Sign out everywhere (issue #439), and why it last failed, if it did.
  readonly onSignOutEverywhere: () => void;
  readonly signOutProblem: string | null;
  // Whether the person has a password to sign in again with (whoami's
  // auth.password_set), which changes what signing out is said to cost.
  readonly passwordSet?: boolean;
  // Shown above the conversation: a guest's visit, or what signing in from
  // an invite did not do (issue #713).
  readonly banner?: ReactNode;
  // A band across the page under the top bar, on every phone view (Preview as
  // member, issue #1517); the page has none otherwise.
  readonly band?: ReactNode;
  // For a temporary guest, what Settings says in place of the sign-outs:
  // a visit ends with End visit, in the banner.
  readonly visit?: ReactNode;
  // The server's own settings, for an operator (issue #714): joining and
  // guests, in Settings.
  readonly admin?: ReactNode;
  // Called each time Settings opens, so what it shows from whoami is fresh.
  readonly onSettingsOpen?: () => void;
  // A question over the whole page, Settings included (issue #714: a recent
  // proof of the password). While it is shown everything else is inert and
  // stays as it was, so what was being typed is kept.
  readonly overlay?: ReactNode;
}) {
  const desktop = useContext(DesktopOS) !== null;
  const browser = platform.name === 'browser';
  let totalUnread = 0;
  for (const count of unread.values()) totalUnread += count;
  // For the desktop app's inbox row of this server (issue #3037): whether
  // anything is unread, not what.
  const anyUnread = totalUnread > 0;
  useEffect(() => {
    publishUnread('channels', anyUnread);
  }, [anyUnread]);
  useEffect(() => () => {
    publishUnread('channels', null);
  }, []);
  // Refresh availability when the connection returns, including after a server rollback.
  const health = useServerHealth(connection === 'connected');
  const [desktopAppDismissed, setDesktopAppDismissed] = useState(
    () => browser && platform.credentials.readPreference(desktopAppDismissalKey) === 'dismissed',
  );
  // Android's browser and PWA are offered the Android app instead (issue #2889).
  const androidApp = useAndroidAppBanner(health);
  const joinVoice = useRef<ChannelJoinHandler | null>(null);
  const [channelPanelOpen, setPanelOpen] = useState(isWide);
  const wideNow = useWide();
  // A column left open would cover the page once the window narrows: it
  // closes, and Members opens it again.
  const [wasWide, setWasWide] = useState(wideNow);
  if (wasWide !== wideNow) {
    setWasWide(wideNow);
    if (!wideNow) setPanelOpen(false);
  }
  // The phone layout (issue #929): below 700 px one of three views is drawn at
  // a time. All of them stay mounted, so a switch only changes what is shown:
  // the draft, the log's place and the call are untouched.
  const phone = usePhone();
  const roomForBanner = useRoomForBanner();
  // Direct messages (ADR-017): a separate inbox beside Channels, and an open
  // conversation that takes the middle of the page. Neither touches the voice
  // strip, which is mounted below and does not read this.
  const dm = useDm();
  const directOpen = dm?.inbox.state.selected ?? null;
  const selectDirect = dm?.inbox.select;
  // The person's own favorites, groups and order (issue #1493).
  const arranged = useArrangement(origin, me, channels.channels, channels.loaded);
  const inVisualOrder = useMemo(() => visualOrder(arranged.arrangement, channels.channels), [arranged.arrangement, channels.channels]);
  useAppHeight(phone);
  // Until a view is chosen: Chat once a channel is open, Channels while the
  // list is loading, failed to load, or has nothing open to chat in.
  const [chosen, setView] = useState<PhoneView | null>(null);
  // Chat with nothing open (the channel was lost or closed on this tab) is
  // Channels.
  const chatOpen = (channels.loaded && channels.selected !== null) || directOpen !== null;
  const wanted: PhoneView = chosen ?? 'chat';
  const view: PhoneView = wanted === 'chat' && !chatOpen ? 'channels' : wanted;
  const [voicePhase, setVoicePhase] = useState<Phase>('idle');
  const [watchingShare, setWatchingShare] = useState(false);
  const live = voicePhase !== 'idle' && voicePhase !== 'stopped';
  const voiceLabel = nativeVoiceLabel ?? phoneVoiceLabel(voicePhase);
  const directVisible = directOpen !== null && (!phone || view === 'chat');
  // A drawer (below 1100 px) that a visible DM collapses is closed, not kept:
  // opened from the phone's Channels or Voice with a DM selected, then
  // widened past 699 px, it would otherwise come back over the view when the
  // window narrows again (issue #2699). The wide column is a setting, and is
  // kept for when the channel is back.
  if (directVisible && !wideNow && channelPanelOpen) setPanelOpen(false);
  // Collapse Members while the DM is visible and keep the channel view's preference.
  const panelOpen = !directVisible && channelPanelOpen;
  // Leaving voice under Chat or Channels takes the strip off the screen
  // (Join voice was focused in it): focus goes to the Voice button, where Join
  // voice now is, rather than to the page's top. Only focus that was in the
  // strip, or nowhere.
  const dock = useRef<HTMLDivElement>(null);
  const voiceTab = useRef<HTMLButtonElement>(null);
  const channelsHeading = useRef<HTMLHeadingElement>(null);
  // The strip's state button opens the Voice view (issue #1028). It is not
  // drawn there, so focus goes to the Voice button, now the current view's.
  const openVoice = useCallback(() => {
    voiceTab.current?.focus();
    setView('voice');
  }, []);
  // The conversation's height while a view that shows it (or leaves it laid out
  // at the same size) is current, kept as --chat-height on the lobby for the
  // Voice view, which lays it out hidden behind. Resizing it there would clamp
  // the log's scroll position, and a reader a few pixels above the end would
  // come back to somewhere else. Set through the CSSOM (no inline style).
  const lobbyEl = useRef<HTMLDivElement>(null);
  const conversationEl = useRef<HTMLElement>(null);
  useEffect(() => {
    const box = lobbyEl.current;
    const el = conversationEl.current;
    if (!phone || view === 'voice' || box === null || el === null || typeof ResizeObserver !== 'function') return;
    const watch = new ResizeObserver(() => {
      box.style.setProperty('--chat-height', `${String(el.getBoundingClientRect().height)}px`);
    });
    watch.observe(el);
    return () => {
      watch.disconnect();
    };
  }, [phone, view]);
  const wasLive = useRef(false);
  useEffect(() => {
    const left = wasLive.current && !live;
    wasLive.current = live;
    if (!left || !phone || view === 'voice') return;
    const at = document.activeElement;
    if (at === null || at === document.body || dock.current?.contains(at) === true) voiceTab.current?.focus();
  }, [phone, live, view]);
  // Choosing a channel on a phone returns to Chat, and focus follows the page
  // to the conversation's heading (the list it was on is no longer shown).
  const toHeading = useRef(false);
  useEffect(() => {
    if (view !== 'chat' || !toHeading.current) return;
    toHeading.current = false;
    document.getElementById(headingId)?.focus();
  }, [view]);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [shortcutsOpen, setShortcutsOpen] = useState(false);
  const shortcutsOpener = useRef<HTMLElement | null>(null);
  // Settings with Joining expanded, asked for from the invite panel
  // (issue #909).
  const [joiningAsks, setJoiningAsks] = useState(0);
  // Opened from there, the section takes focus, not the heading, so the
  // switch is in view.
  const toJoining = useRef(false);
  const joining = useMemo<JoiningRequest>(
    () => ({
      count: joiningAsks,
      open: () => {
        toJoining.current = true;
        setJoiningAsks((n) => n + 1);
        setSettingsOpen(true);
      },
    }),
    [joiningAsks],
  );
  // Settings at Language and translation, asked for from a message's
  // translation line (issue #2863): its heading takes focus, and focus goes
  // back to that line's control after.
  const toTranslation = useRef(false);
  const translationOpener = useRef<HTMLElement | null>(null);
  const openTranslation = useCallback((opener: HTMLElement) => {
    toTranslation.current = true;
    translationOpener.current = opener;
    setSettingsOpen(true);
  }, []);
  const asking = overlay !== undefined && overlay !== null;
  // The members panel is drawn over the page below the wide breakpoint, with a
  // backdrop, and then it is a modal drawer like Settings: focus goes into it,
  // the rest of the page is inert, and focus goes back to Members after. As a
  // side column (wide) it is none of that.
  const membersOver = panelOpen && !wideNow;
  // The voice options sheet is open (VoiceSheet): the page behind it is inert
  // with the same attribute as Settings and re-authentication, in one
  // expression each. Re-authentication outranks it: the sheet is told it is
  // blocked and closes; the dock, the nav and the overlay are never made inert
  // for the sheet.
  const [sheetOpen, setSheetOpen] = useState(false);
  const voiceSheet = sheetOpen && !asking;
  // Modals drawn outside the lobby's own (the quick switcher, in the body) say
  // they are open through OverlayReport; they are counted here.
  const [overlays, setOverlays] = useState(0);
  const [callConfirmation, setCallConfirmation] = useState(false);
  const callOpener = useRef<HTMLButtonElement | null>(null);
  const reportCallConfirmation = useCallback((opener: HTMLButtonElement | null) => {
    if (opener !== null) callOpener.current = opener;
    setCallConfirmation(opener !== null);
  }, []);
  const reportOverlay = useCallback((open: boolean) => {
    setOverlays((n) => Math.max(0, n + (open ? 1 : -1)));
  }, []);
  // Settings, keyboard shortcuts, re-authentication or one of those is up
  // over the voice sheet: told to it as behind, so it takes focus back when
  // the modal over it goes.
  const behind = settingsOpen || shortcutsOpen || asking || membersOver || overlays > 0 || callConfirmation;
  const sheetLink = useMemo(() => ({ report: setSheetOpen, blocked: asking, behind }), [asking, behind]);
  // What the lobby does not draw but the page does (the desktop strip, the
  // update notices) is inert for the same modals: said here, once, to them.
  const modalNow = settingsOpen || shortcutsOpen || asking || voiceSheet || membersOver || callConfirmation;
  // On a phone these views take over the chat pane. On a wider screen a
  // drawer or dialog can leave the feed readable beside or around it.
  const coversFeed = phone && (view !== 'chat' || modalNow || overlays > 0);
  const pageModal = usePageModal();
  useEffect(() => {
    setPageModal(modalNow);
    return () => {
      setPageModal(false);
    };
  }, [modalNow]);
  // Whether the sheet is the modal that is left when Settings closes.
  const sheetModal = useRef(false);
  useEffect(() => {
    sheetModal.current = voiceSheet;
  }, [voiceSheet]);
  // Which sign-out is waiting for its yes, if one is.
  const [confirming, setConfirming] = useState<SignOutConfirmation | null>(null);
  const [stage, setStage] = useState<HTMLElement | null>(null);
  const cancel = useRef<HTMLButtonElement>(null);
  const membersButton = useRef<HTMLButtonElement>(null);
  const membersBody = useRef<HTMLDivElement>(null);
  const settingsButton = useRef<HTMLButtonElement>(null);
  const settingsHeading = useRef<HTMLHeadingElement>(null);

  function openShortcuts(opener: HTMLElement | null) {
    shortcutsOpener.current = opener ?? settingsButton.current;
    setShortcutsOpen(true);
  }

  useLayoutEffect(() => {
    // Wait for the lobby and any controls outside it to lose inert. If the
    // Settings drawer is still open, its entry is ready after the first render.
    if (shortcutsOpen || shortcutsOpener.current === null || (pageModal && !modalNow)) return;
    const opener = shortcutsOpener.current;
    shortcutsOpener.current = null;
    // A region F6 focused has given up its tabindex since: it takes one again.
    opener.focus({ preventScroll: true });
    if (document.activeElement !== opener && opener.matches('[data-shortcut-region], section[aria-label], [role="region"]')) focusLandmark(opener, { preventScroll: true });
    if (document.activeElement !== opener) settingsButton.current?.focus({ preventScroll: true });
  }, [shortcutsOpen, modalNow, pageModal]);

  // Ctrl+/ (Cmd+/ on macOS) opens the shortcut sheet, by the same rule as
  // Ctrl+K: in the composer or outside any text field (issue #2721).
  usePageShortcuts([navigationShortcuts.help.shortcut], (event) => {
    if (event.defaultPrevented) return;
    event.preventDefault();
    const at = document.activeElement;
    openShortcuts(at instanceof HTMLElement && at !== document.body ? at : null);
  });
  // F6 / Shift+F6 move focus to the next or previous region shown: the
  // sidebar, the conversation, the composer, the members panel, the voice
  // area. F6 types nothing, so it works from any field. A talk key set to F6
  // keeps F6: talking wins, and the event goes on to the talk key's listener.
  usePageShortcuts([navigationShortcuts.nextRegion.shortcut, navigationShortcuts.previousRegion.shortcut], (event) => {
    if (event.defaultPrevented) return;
    const next = matchesShortcut(event, navigationShortcuts.nextRegion.shortcut);
    if (talkKeyName() === navigationShortcuts.nextRegion.shortcut.key) return;
    // The conversation contains the composer, so the closest stop to the
    // focus says where to start; DOM order is the cycle's order. A stop
    // marked "inside" (the dock) is focused at the first named landmark in
    // it, and is skipped when it holds none; one marked "field" (the
    // composer) at its text field, or at itself while that is disabled.
    const shown = (el: HTMLElement) => el.closest('[hidden], [inert]') === null && el.getClientRects().length > 0 && getComputedStyle(el).visibility === 'visible';
    const landmark = (stop: HTMLElement) => {
      const kind = stop.dataset.shortcutRegion;
      if (kind === 'inside') return [...stop.querySelectorAll<HTMLElement>('section[aria-label], [role="region"][aria-label]')].find(shown);
      if (kind === 'field') return stop.querySelector<HTMLElement>('[data-shortcut-focus]:not(:disabled)') ?? stop;
      return stop;
    };
    const regions = [...(lobbyEl.current?.querySelectorAll<HTMLElement>('[data-shortcut-region]') ?? [])].filter((el) => shown(el) && landmark(el) !== undefined);
    if (regions.length === 0) return;
    const current = document.activeElement?.closest<HTMLElement>('[data-shortcut-region]') ?? null;
    const index = current === null ? -1 : regions.indexOf(current);
    const stop = index === -1
      ? (next ? regions[0] : regions.at(-1))
      : regions[(index + (next ? 1 : -1) + regions.length) % regions.length];
    const destination = stop === undefined ? undefined : landmark(stop);
    if (destination === undefined) return;
    event.preventDefault();
    if (destination.matches('[data-shortcut-focus]')) destination.focus();
    else focusLandmark(destination);
  }, { anyField: true });

  useLayoutEffect(() => {
    if (modalNow || overlays > 0 || callOpener.current === null) return;
    const opener = callOpener.current;
    callOpener.current = null;
    if (opener.isConnected && !opener.disabled && opener.closest('[hidden], [inert]') === null) opener.focus();
    else settingsButton.current?.focus();
  }, [modalNow, overlays]);
  // The question takes focus on its safe answer, so Enter keeps the account.
  useEffect(() => {
    if (confirming !== null) cancel.current?.focus();
  }, [confirming]);
  // A question with a label names one credential (from Your sign-ins). A
  // password change replaces this page's credential, and Yes would then end
  // the new one, which the question does not name (issue #2706): while the
  // change is out, Yes waits (replacing), and once it has replaced the
  // credential the question is dropped.
  const replacing = useCredentialReplacing();
  // On a phone what a link or a notification opened is in Chat (issue #3945),
  // and a drawer over it closes. A question in Settings stays until answered.
  // Changed while drawing, so that a linked message already there can take
  // the focus.
  const [seenArrivals, setSeenArrivals] = useState(arrivals);
  if (seenArrivals !== arrivals) {
    setSeenArrivals(arrivals);
    // Also in a wide window, which may be a phone on its side.
    setView('chat');
    if (phone) {
      setPanelOpen(false);
      if (!asking && confirming === null) setSettingsOpen(false);
    }
  }
  // The focus goes to the conversation's heading, as after choosing a channel,
  // or to a direct message's first control, unless the linked message or
  // something else there has it already. Once for each: a phone that is turned
  // later leaves the focus where it is.
  const answered = useRef(arrivals);
  useEffect(() => {
    if (answered.current === arrivals) return;
    answered.current = arrivals;
    if (!phone) return;
    translationOpener.current = null;
    if (centre.current?.contains(document.activeElement) === true) return;
    (centre.current?.querySelector<HTMLElement>('[data-dm-entry]') ?? document.getElementById(headingId))?.focus();
  }, [arrivals, phone]);
  const waitsForPassword = replacing && confirming?.kind === 'here' && confirming.label !== undefined;
  useEffect(
    () =>
      onCredentialReplacing((event) => {
        if (event.phase !== 'end' || !event.rotated) return;
        setConfirming((was) => (was?.kind === 'here' && was.label !== undefined ? null : was));
      }),
    [],
  );
  // Focus in the members column when the window narrows would be lost as the
  // column closes: it goes to Members first.
  useEffect(() => {
    if (typeof window.matchMedia !== 'function') return;
    const query = window.matchMedia(wide);
    const narrowed = () => {
      if (!query.matches && membersBody.current?.contains(document.activeElement) === true) membersButton.current?.focus();
    };
    query.addEventListener('change', narrowed);
    return () => {
      query.removeEventListener('change', narrowed);
    };
  }, []);
  // Focus goes back to Settings once the panel has closed: until then the
  // button is inert behind it, and cannot take focus. Unless the voice options
  // sheet is open: it is modal, the button stays inert behind it, and focus
  // goes back into the sheet. Re-authentication is above Settings and makes it
  // inert: while it is up nothing here moves focus (the restore waits), and
  // when it clears focus goes to what is next, the Settings panel if it is
  // still open, else the button Settings was opened from.
  const settingsClosed = useRef(false);
  useEffect(() => {
    if (settingsOpen) onSettingsOpen?.();
  }, [settingsOpen, onSettingsOpen]);
  useEffect(() => {
    if (asking) return;
    if (settingsOpen) {
      const translation = toTranslation.current ? document.getElementById(translationSettingsHeading) : null;
      toTranslation.current = false;
      if (toJoining.current) toJoining.current = false;
      else if (translation !== null) {
        // To the top, not only into view: what it explains comes after it.
        translation.scrollIntoView({ block: 'start' });
        translation.focus({ preventScroll: true });
      } else settingsHeading.current?.focus();
    } else if (settingsClosed.current) {
      settingsClosed.current = false;
      // The button is inert behind the voice options sheet: focus belongs in
      // the sheet, which takes it (VoicePanel) now that nothing is over it.
      // And focus the person already has somewhere usable is left alone: it
      // moves only from the body, nothing, the closed panel or an inert subtree.
      const at = document.activeElement;
      const stranded = at === null || at === document.body || at.closest('[inert]') !== null || at.closest('#settings-panel') !== null;
      const opener = translationOpener.current;
      translationOpener.current = null;
      // The message may have been drawn again, or be gone, by now.
      const back = opener?.isConnected === true && opener.closest('[hidden], [inert]') === null ? opener : settingsButton.current;
      if (!sheetModal.current && stranded) back?.focus();
    }
  }, [settingsOpen, asking]);
  // Focus goes back to Members once the panel has closed: until then the
  // button is inert behind it, and cannot take focus.
  const membersClosed = useRef(false);
  // The drawer was closed by an action that shows something in the centre
  // (LeaveDrawer): focus goes there, not to Members.
  const toCentre = useRef(false);
  const centre = useRef<HTMLElement>(null);
  const restoreCallBannerFocus = useCallback((opener: HTMLElement | null) => {
    const composer = centre.current?.querySelector<HTMLTextAreaElement>('.dm-composer textarea');
    for (const target of [composer, opener, settingsButton.current]) {
      if (target?.isConnected !== true || target.matches(':disabled') || target.closest('[hidden], [inert]') !== null) continue;
      target.focus();
      if (document.activeElement === target) return;
    }
  }, []);
  const dmOpener = useRef<{ readonly button: HTMLElement; readonly view: PhoneView } | null>(null);
  const [dmFocus, setDmFocus] = useState<'enter' | 'return' | null>(null);
  const openDirect = useCallback((opener: HTMLElement) => {
    let button = opener;
    if (membersBody.current?.contains(opener) === true) {
      if (membersOver) setPanelOpen(false);
      button = membersButton.current ?? opener;
    } else if (settingsOpen && opener.closest('#settings-panel') !== null) {
      setSettingsOpen(false);
      translationOpener.current = null;
      button = settingsButton.current ?? opener;
    }
    dmOpener.current = { button, view };
    if (phone) setView('chat');
    setDmFocus('enter');
  }, [membersOver, settingsOpen, view, phone]);

  function closeDirect() {
    selectDirect?.(null);
    if (phone) setView(dmOpener.current?.view ?? 'channels');
    setDmFocus('return');
  }

  useLayoutEffect(() => {
    if (dmFocus === null || modalNow || overlays > 0) return;
    if (dmFocus === 'enter') {
      if (directOpen === null) return;
      centre.current?.querySelector<HTMLElement>('[data-dm-entry]')?.focus();
    } else {
      const opener = dmOpener.current?.button;
      if (opener?.isConnected === true && opener.closest('[hidden], [inert]') === null) opener.focus();
      else if (!phone || view === 'channels') lobbyEl.current?.querySelector<HTMLElement>('[data-dm-inbox-heading]')?.focus();
      else if (view === 'chat') document.getElementById(headingId)?.focus();
      else voiceTab.current?.focus();
      dmOpener.current = null;
    }
    setDmFocus(null);
  }, [dmFocus, directOpen, modalNow, overlays, phone, view]);
  // A DM already selected also comes into view without being opened: the
  // phone's Channels or Voice view widens past 699 px. Members collapses then,
  // as for any visible DM, and its button is disabled: focus in the drawer or
  // on the button would be left nowhere, so it goes to the DM's Back (issue
  // #2699). Focus anywhere else usable stays where it is.
  const directWasVisible = useRef(directVisible);
  useLayoutEffect(() => {
    const was = directWasVisible.current;
    directWasVisible.current = directVisible;
    if (was || !directVisible || dmFocus !== null) return;
    const at = document.activeElement;
    const stranded = at === null || at === document.body || at === membersButton.current || membersBody.current?.contains(at) === true;
    if (stranded) centre.current?.querySelector<HTMLElement>('[data-dm-entry]')?.focus();
  }, [directVisible, dmFocus]);
  // What the focus recovery below reads, as of the last render.
  const over = useRef({ over: false, blocked: false });
  over.current = { over: membersOver, blocked: settingsOpen || asking || overlays > 0 };
  // While the drawer is modal and nothing is over it, focus that ends up
  // nowhere usable (the body, nothing, a subtree that is inert) comes back to
  // the drawer: a row that remounted under focus, re-authentication that went
  // away. Usable focus, and a modal of another kind, are left alone.
  const recoverFocus = useCallback(() => {
    if (!over.current.over || over.current.blocked) return;
    const at = document.activeElement;
    if (at !== null && at !== document.body && at.closest('[inert]') === null) return;
    membersBody.current?.focus({ preventScroll: true });
  }, []);
  // The channel the drawer was opened on, by id: a rename keeps it. A channel
  // shown that the list does not hold (yet) is no change; none shown is null.
  const shownChannel = channels.selected === null ? null : (channels.channels.find((c) => c.name === channels.selected)?.id ?? undefined);
  const membersPanel = useRef<HTMLElement>(null);
  // The column stays mounted across channels and while the drawer is closed.
  // Start at the first row when a channel or the panel opens (issue #2703).
  useLayoutEffect(() => {
    const scroller = membersPanel.current;
    if (panelOpen && scroller !== null) scroller.scrollTop = 0;
  }, [panelOpen, shownChannel]);
  const openedOn = useRef<number | null>(null);
  const wasOver = useRef(false);
  useEffect(() => {
    const entered = membersOver && !wasOver.current;
    wasOver.current = membersOver;
    if (entered) {
      openedOn.current = shownChannel ?? null;
      membersBody.current?.focus({ preventScroll: true });
    } else if (membersOver) recoverFocus();
    else if (membersClosed.current) {
      membersClosed.current = false;
      membersButton.current?.focus();
    } else if (toCentre.current) {
      toCentre.current = false;
      // The heading of what the action showed, else the conversation's.
      (centre.current?.querySelector<HTMLElement>('[data-centre-target]') ?? document.getElementById(headingId))?.focus();
    }
  }, [membersOver, asking, recoverFocus]);
  // A row that remounts under focus drops it with no event to hear.
  useEffect(() => {
    const body = membersBody.current;
    if (!membersOver || body === null || typeof MutationObserver === 'undefined') return;
    // One task later, and only if focus is still nowhere: the browser's own
    // Tab (out of a row's menu, say) moves it first, and it is not ours to take.
    let later = 0;
    const watch = new MutationObserver(() => {
      window.clearTimeout(later);
      later = window.setTimeout(recoverFocus, 0);
    });
    watch.observe(body, { childList: true, subtree: true });
    return () => {
      window.clearTimeout(later);
      watch.disconnect();
    };
  }, [membersOver, recoverFocus]);
  // Another channel (or none) is shown than the one the drawer was opened on:
  // it closes rather than stay over a page it has made inert. Only a change
  // after the opening counts: a shown channel that was still settling when the
  // drawer opened (none, then the first one) is taken as the one it opened on,
  // and showing the same channel again changes nothing. The wide side column
  // stays open across channels.
  useEffect(() => {
    if (!over.current.over) return;
    if (shownChannel === undefined) return;
    if (openedOn.current === null) {
      openedOn.current = shownChannel;
      return;
    }
    if (shownChannel === openedOn.current) return;
    const at = document.activeElement;
    if (at === null || at === document.body || membersBody.current?.contains(at) === true) membersClosed.current = true;
    setPanelOpen(false);
  }, [shownChannel]);
  // "Needs your decision" opened a channel (issue #2689): its card is in the
  // conversation, so a phone shows that.
  const showChat = useCallback(() => {
    if (phone) setView('chat');
  }, [phone]);
  const leaveDrawer = useCallback(() => {
    // Runs use the channel conversation pane, including with Members beside it.
    selectDirect?.(null);
    dmOpener.current = null;
    setDmFocus(null);
    if (!over.current.over) return;
    toCentre.current = true;
    setPanelOpen(false);
    // On a phone the centre is the Chat view's: the other views hide it, and
    // what is shown there could not take focus.
    if (phone) setView('chat');
  }, [phone, selectDirect]);
  // Arriving (signing in, or a sign-in restored on reload) leaves focus on
  // the page's body, where the next Tab starts from the top: the first time a
  // conversation is shown, focus goes to its heading (issue #590). Only then:
  // opening another channel later leaves focus where it is.
  const arrived = useRef(false);
  const hasFirstRun = firstRun !== null && firstRun !== undefined;
  const showing = channels.loaded && ((conversation !== null && conversation !== undefined) || hasFirstRun);
  useEffect(() => {
    if (!showing || arrived.current) return;
    const heading = document.getElementById(headingId);
    if (heading === null) return;
    arrived.current = true;
    if (document.activeElement === null || document.activeElement === document.body) heading.focus();
  }, [showing]);

  // Safari can click a button without focusing it. On leaving Voice, wait
  // until the dock changes and the sheet releases the inert page before
  // recovering focus that fell to the body or stayed in a hidden control.
  const previousView = useRef(view);
  const viewButton = useRef<HTMLButtonElement | null>(null);
  useEffect(() => {
    if (voiceSheet && view !== 'voice') return;
    const leftVoice = previousView.current === 'voice' && view !== 'voice';
    previousView.current = view;
    if (!leftVoice) return;
    const button = viewButton.current;
    viewButton.current = null;
    if (!phone || behind) return;
    const at = document.activeElement;
    if (at !== null && at !== document.body) {
      const hiddenInDock = dock.current?.contains(at) === true &&
        (at.closest('[hidden]') !== null || at.getClientRects().length === 0 || getComputedStyle(at).visibility !== 'visible');
      if (!hiddenInDock) return;
    }
    const destination = button ?? (view === 'chat' ? document.getElementById(headingId) ?? centre.current : channelsHeading.current);
    if (destination === null) return;
    // The centre takes no tabindex of its own (a press on it must not focus
    // it, issue #2196): it gets one only for this focus, and loses it on blur.
    if (destination === centre.current) focusLandmark(destination);
    else destination.focus();
  }, [phone, view, voiceSheet, behind]);

  function closeSettings() {
    setSettingsOpen(false);
    setConfirming(null);
    settingsClosed.current = true;
  }
  function addPerson() {
    closeSettings();
    onAddPerson?.();
  }
  function openApproval(approval: number, channel: number) {
    closeSettings();
    showChat();
    onOpenApproval?.(approval, channel);
  }
  function closeMembers() {
    setPanelOpen(false);
    membersClosed.current = true;
  }
  // Everything behind a drawer is inert, so Tab past its
  // last control would leave the page for the browser's own chrome: it wraps
  // instead, first to last and last to first, as in any modal dialog. A key
  // something inside has already used (a menu, the profile card) is left alone.
  function onDrawerKey(event: KeyboardEvent<HTMLElement>, close: () => void) {
    if (event.key === 'Escape') {
      dismissOnEscape(event, close);
      return;
    }
    if (event.key !== 'Tab' || event.defaultPrevented) return;
    const body = event.currentTarget;
    const laidOut = body.getClientRects().length > 0;
    const stops = [body, ...body.querySelectorAll<HTMLElement>('a[href], button, input, select, textarea, summary, [tabindex]')].filter(
      (el) => el.tabIndex >= 0 && !el.matches(':disabled') && el.closest('[hidden], [inert], details:not([open]) > :not(summary)') === null
        && (!laidOut || (el.getClientRects().length > 0 && getComputedStyle(el).visibility === 'visible')),
    );
    const first = stops[0];
    const last = stops[stops.length - 1];
    if (first === undefined || last === undefined) return;
    // In an open row menu, the menu's own ⋯ button is the stop: Tab from it
    // closes the menu, and the page goes on from the button, not from an item.
    const focused = document.activeElement;
    const menu = focused?.closest('[role="menu"]') ?? null;
    const at = menu === null || !body.contains(menu) ? focused : (menu.parentElement?.querySelector('[aria-haspopup="menu"]') ?? focused);
    if (event.shiftKey ? at === first : at === last) {
      event.preventDefault();
      (event.shiftKey ? last : first).focus();
    }
  }
  const showCalls = privateCalls !== undefined && me > 0 && visit === undefined;
  // Not tied to voice: a banner that came and went with joining and leaving
  // moved the page by its height each time (issue #3127). It gives way only
  // to a watched share, whose stage needs the rows (and the window's height,
  // under roomForBanner).
  const showDesktopAppBanner = browser && !phone && roomForBanner && !watchingShare && !desktopAppDismissed && androidApp.offer === null;
  // Gone while in voice on a phone: the strip and a call's controls keep the
  // phone's room (issue #2889).
  const showAndroidAppBanner = androidApp.show && !live;
  const hasBand = band !== undefined || showCalls || showDesktopAppBanner || showAndroidAppBanner;
  const lobby = (
    <JoiningSettings.Provider value={joining}>
    <SettingsOpen.Provider value={settingsOpen}>
    <OpenTranslationSettings.Provider value={openTranslation}>
    <OverlayReport.Provider value={reportOverlay}>
    <DmOpened.Provider value={openDirect}>
    <AddPerson.Provider value={onAddPerson === undefined ? null : addPerson}>
    <OpenApproval.Provider value={onOpenApproval === undefined ? null : openApproval}>
      <div ref={lobbyEl} inert={callConfirmation || shortcutsOpen} className={`${phone ? `lobby phone view-${view}${live ? ' in-voice' : ''}` : 'lobby'}${hasBand ? ' has-band' : ''}`}>
        {/* While Settings is open the rest of the page is inert: the panel is
            modal, and focus cannot wander behind its backdrop. */}
        <div className="top-group" inert={hasBand && (settingsOpen || asking || voiceSheet || membersOver)}>
        {showDesktopAppBanner ? (
          <section aria-label="Get the desktop app" className="desktop-app-banner">
            <p>Get the Conch desktop app — push-to-talk that works in other apps.</p>
            <a className="desktop-app-download" href={desktopAppUrl} target="_blank" rel="noopener noreferrer">Download</a>
            <button type="button" className="quiet" aria-label="Dismiss desktop app banner" onClick={(event) => {
              if (document.activeElement === event.currentTarget) settingsButton.current?.focus();
              setDesktopAppDismissed(true);
              platform.credentials.writePreference(desktopAppDismissalKey, 'dismissed');
            }}>×</button>
          </section>
        ) : null}
        {showAndroidAppBanner ? (
          <AndroidAppBanner choosePlatform={androidApp.offer === 'choose'} onDismiss={(hadFocus) => {
            if (hadFocus) settingsButton.current?.focus();
            androidApp.dismiss();
          }} />
        ) : null}
        <header className="topbar" inert={settingsOpen || asking || voiceSheet || membersOver}>
          <h1 className="brand">Conch</h1>
          {/* A phone keeps who you are and the connection up here; wider windows
              have them in the user panel at the foot of the sidebar. */}
          {phone ? (
            <div role="status" aria-label="Status" className="status">
              <Avatar id={me} name={name} avatar={avatar} />
              <span className="status-who">{name}</span>
              {/* The full address wraps in Settings for hosts that are cut short here. */}
              <span className="status-server">{origin.replace(/^https?:\/\//, '')}</span>
              <span className={`conn conn-${connection}`}>{connectionLabel(connection)}</span>
              <span className="status-voice">{voiceLabel}</span>
            </div>
          ) : null}
          <div className="topbar-actions">
            <ShowConversation.Provider value={showChat}>{notificationCenter}</ShowConversation.Provider>
            <DrawerOver.Provider value={membersOver}>{invites}</DrawerOver.Provider>
            <button
              ref={membersButton}
              type="button"
              className="icon-button"
              aria-expanded={panelOpen}
              aria-controls="members-body"
              disabled={directVisible}
              onClick={() => {
                setPanelOpen(!panelOpen);
              }}
            >
              <Glyph name="members" />
              <span className="label">Members</span>
            </button>
            {phone ? (
              <button
                ref={settingsButton}
                type="button"
                className="icon-button"
                aria-expanded={settingsOpen}
                aria-controls="settings-panel"
                aria-label={`Settings, signed in as ${name}`}
                onClick={() => {
                  if (settingsOpen) closeSettings();
                  else setSettingsOpen(true);
                }}
              >
                <Glyph name="settings" />
                <span className="label">Settings</span>
              </button>
            ) : null}
          </div>
        </header>
        {band}
        {showCalls ? (
          <PrivateCallBanner conversationId={phone && view !== 'chat' ? undefined : directOpen ?? undefined}
            nameOf={(id) => voiceNames?.get(id)} restoreFocus={restoreCallBannerFocus} />
        ) : null}
        </div>
        {/* The areas hold the members panel, which stays live while it is drawn over
            the page: every other part of them is inert then, one by one. */}
        <div className={panelOpen ? 'areas' : 'areas side-closed'} inert={settingsOpen || asking || voiceSheet}>
          {/* The switcher's entry is above the Channels navigation, not in it: that holds channel controls only. */}
          <div className="channels" role="region" aria-label="Channel sidebar" data-shortcut-region="" inert={membersOver || (directOpen !== null && phone && view !== 'channels')}>
            {channels.loaded ? (
            <ChannelNav
              channels={inVisualOrder}
              unread={unread}
              selected={channels.selected}
              me={me}
              refresh={directoryTick}
              onOpen={(name) => {
                selectDirect?.(null);
                onOpen(name);
                if (phone) {
                  toHeading.current = true;
                  setView('chat');
                }
              }}
              {...(onBrowse === undefined
                ? {}
                : {
                    onBrowse: (name: string) => {
                      onBrowse(name);
                      if (phone) setView('channels');
                    },
                  })}
            />
            ) : null}
          <nav aria-label="Channels">
            <h2 ref={channelsHeading} tabIndex={-1}>Channels</h2>
            {channels.loaded ? (
              <>
                <ChannelList
                  {...(visit === undefined ? { arrangement: arranged } : {})}
                  channels={channels.channels}
                  selected={channels.selected}
                  showCurrent={directOpen === null}
                  unread={unread}
                  {...(decisions === undefined ? {} : { decisions })}
                  feedShown={feedShown}
                  occupancy={occupancy}
                  voiceNames={voiceNames}
                  viewer={me}
                  empty={newChannel === null || newChannel === undefined ? undefined : 'No channels yet'}
                  {...(canRename === undefined ? {} : { canRename })}
                  {...(renderRename === undefined ? {} : { renderRename })}
                  {...(canSetTopic === undefined ? {} : { canSetTopic })}
                  {...(renderTopic === undefined ? {} : { renderTopic })}
                  {...(canManage === undefined ? {} : { canManage })}
                  {...(renderSettings === undefined ? {} : { renderSettings })}
                  {...(onInviteTo === undefined ? {} : { onInvite: onInviteTo })}
                  {...(onLeft === undefined ? {} : { onLeft })}
                  {...(onLeaveLost === undefined ? {} : { onLeaveLost })}
                  {...(channelNotifications === undefined ? {} : { notifications: channelNotifications })}
                  {...(onUnauthorized === undefined ? {} : { onUnauthorized })}
                  onJoinVoice={(channel) => {
                    joinVoice.current?.(channel);
                  }}
                  onOpen={(name) => {
                    selectDirect?.(null);
                    onOpen(name);
                    if (phone) {
                      toHeading.current = true;
                      setView('chat');
                    }
                  }}
                />
                <ShowChat.Provider
                  value={() => {
                    if (!phone) return;
                    toHeading.current = true;
                    setView('chat');
                  }}
                >
                  {newChannel}
                </ShowChat.Provider>
                {phone ? firstRun : null}
              </>
            ) : connection === 'reconnecting' ? (
              <div className="problem">
                <p className="empty">Cannot reach the server</p>
                <button type="button" onClick={onRetry}>
                  Try again
                </button>
                {report}
              </div>
            ) : (
              <p className="empty">Loading channels…</p>
            )}
          </nav>
            <DmInbox onOpen={openDirect} />
            {channels.loaded && visit === undefined && channels.channels.length > 0 ? <GroupsPanel controls={arranged} /> : null}
            {phone ? null : (
              <UserPanel id={me} name={name} avatar={avatar} origin={origin} connection={connection} settingsOpen={settingsOpen}
                settingsButton={settingsButton} onToggleSettings={() => {
                  if (settingsOpen) closeSettings();
                  else setSettingsOpen(true);
                }} />
            )}
          </div>
          <main ref={centre} className="centre" inert={membersOver}>
            <div ref={setStage} className="stage" />
            <section ref={conversationEl} aria-label="Conversation" className="conversation" data-shortcut-region="" inert={directOpen !== null && phone && view !== 'chat'}>
              {temporary === true ? <TemporaryBanner /> : null}
              {banner}
              {channels.lost === undefined ? null : (
                <p role="alert" className="banner">
                  You no longer have access to #{channels.lost}
                </p>
              )}
              {directOpen === null ? null : (
                <DmRoute
                  conversationId={directOpen}
                  onClose={closeDirect}
                  viewerName={name}
                  viewerAvatar={avatar}
                  viewing={!modalNow && overlays === 0 && (!phone || view === 'chat')}
                />
              )}
              {/* Kept mounted while a DM is open: the channel's feed and drafts carry on. */}
              <div className="keep-mounted" hidden={directOpen !== null} data-feed-covered={coversFeed || undefined}>
                {conversation}
                {phone ? null : firstRun}
              </div>
            </section>
          </main>
          <aside ref={membersPanel} aria-label="Members panel" className="panel">
            <div
              ref={membersBody}
              id="members-body"
              hidden={!panelOpen}
              tabIndex={panelOpen ? 0 : undefined}
              aria-label="Members list"
              data-shortcut-region=""
              role="region"
              onKeyDown={membersOver ? (event) => { onDrawerKey(event, closeMembers); } : undefined}
              onBlur={membersOver ? (event) => {
                if (event.relatedTarget === null) window.setTimeout(recoverFocus, 0);
              } : undefined}
            >
              {membersOver ? (
                <button type="button" className="icon-button close" onClick={closeMembers}>
                  <Glyph name="close" />
                  <span className="label">Close</span>
                </button>
              ) : null}
              <LeaveDrawer.Provider value={leaveDrawer}>{panel}</LeaveDrawer.Provider>
            </div>
          </aside>
          {membersOver ? <div className="backdrop" onClick={closeMembers} /> : null}
        </div>
        {/* The dock is one stop for F6; what takes focus is the landmark
            inside it, the Voice section (or a call's), which has its name. */}
        <div ref={dock} className="dock" data-shortcut-region="inside" inert={settingsOpen || asking || membersOver}>
          <VoicePhase.Provider value={setVoicePhase}>
           <VoiceWatching.Provider value={setWatchingShare}>
            <MicTestShown.Provider value={!phone || view === 'voice'}>
              <VoiceStrip.Provider value={phone && view !== 'voice' ? openVoice : null}>
               <RosterInList.Provider value={!phone}>
                <StageHost.Provider value={stage}>
                  <VoiceSheet.Provider value={sheetLink}>
                    <ChannelJoin.Provider value={joinVoice}>{voice}</ChannelJoin.Provider>
                  </VoiceSheet.Provider>
                </StageHost.Provider>
               </RosterInList.Provider>
              </VoiceStrip.Provider>
            </MicTestShown.Provider>
           </VoiceWatching.Provider>
          </VoicePhase.Provider>
        </div>
        {phone ? (
          <nav aria-label="Main navigation" className="phone-nav" inert={settingsOpen || asking || membersOver}>
            {phoneViews.map(({ view: v, label }) => (
              <button
                key={v}
                ref={v === 'voice' ? voiceTab : undefined}
                type="button"
                aria-current={view === v ? 'page' : undefined}
                aria-describedby={v === 'voice' && live ? 'nav-voice-live' : undefined}
                onClick={(event) => {
                  if (view === 'voice' && v !== 'voice') viewButton.current = event.currentTarget;
                  setView(v);
                }}
              >
                <Glyph name={v === 'chat' ? 'chat' : v === 'channels' ? 'channels' : 'headphones'} />
                <span className="nav-label">{label}</span>
                {v === 'voice' && live ? <span className="nav-live" aria-hidden="true" /> : null}
              </button>
            ))}
            {/* Outside the button, so the button's name stays Voice. */}
            {live ? (
              <span id="nav-voice-live" className="vh">
                {voicePhase === 'connected' ? 'You are in voice' : voiceLabel}
              </span>
            ) : null}
          </nav>
        ) : null}
        {settingsOpen && !asking ? <div className="backdrop" onClick={closeSettings} /> : null}
        <div
          id="settings-panel"
          role="dialog"
          aria-modal="true"
          aria-labelledby="settings-heading"
          className="drawer" hidden={!settingsOpen} inert={asking} onKeyDown={(event) => { onDrawerKey(event, closeSettings); }}>
          <div className="drawer-head">
            <h2 id="settings-heading" ref={settingsHeading} tabIndex={-1}>
              Settings
            </h2>
            {browser && health?.downloadPage ? (
              <a className="get-app-link" href={androidApp.offer === 'choose' ? downloadChoicePath : downloadPagePath} target="_blank" rel="noopener noreferrer">Get the apps</a>
            ) : null}
            <button type="button" className="icon-button close" onClick={closeSettings}>
              <Glyph name="close" />
              <span className="label">Close</span>
            </button>
          </div>
          <div className="drawer-body">
            <section aria-label="Account" className="drawer-section">
              <p className="who">
                <Avatar id={me} name={name} avatar={avatar} />
                <span>
                  Signed in as <strong>{name}</strong>
                  <br />
                  <span className="hint">{origin}</span>
                </span>
              </p>
              {profilePicture}
              {account}
              {accountSecurity == null && signIns === undefined ? null : (
                <section aria-labelledby="account-security-heading" className="account-security">
                  <h3 id="account-security-heading">Account and security</h3>
                  {accountSecurity}
                  {signIns?.((label, mark) => {
                    setConfirming({ kind: 'here', label, mark });
                  })}
                </section>
              )}
            </section>
            {appearance}
            {browser && !desktop ? <YourServers self={origin} unread={totalUnread} /> : null}
            {admin === undefined || admin === null ? null : (
              <section aria-label="Administration" className="drawer-section">
                {admin}
              </section>
            )}
            <section aria-label="Sign out" className="drawer-section signout">
              {visit !== undefined ? (
                visit
              ) : confirming === null ? (
                <>
                  <div className="actions">
                    <button
                      type="button"
                      onClick={() => {
                        setConfirming({ kind: 'here' });
                      }}
                      aria-describedby="signout-note"
                    >
                      Sign out
                    </button>
                    <button
                      type="button"
                      className="danger"
                      onClick={() => {
                        setConfirming({ kind: 'everywhere' });
                      }}
                      aria-describedby="signout-note"
                    >
                      Sign out everywhere
                    </button>
                  </div>
                  <p id="signout-note" className="hint">
                    Sign out ends this sign-in {desktop ? 'in this app' : 'in every tab of this browser'}. Sign out everywhere ends all of yours, on every device.
                    {passwordSet
                      ? ' Either way, you sign in again with your name and password.'
                      : ' Either way, you will need a new link from an operator to come back into this account.'}
                  </p>
                </>
              ) : (
                <div role="group" aria-labelledby="signout-question" className="signout-confirm">
                  <p id="signout-question">{signOutQuestion(confirming, passwordSet, desktop)}</p>
                  {waitsForPassword ? <p className="hint">{passwordChangeWait}</p> : null}
                  <div className="actions">
                    <button
                      type="button"
                      className="danger"
                      disabled={waitsForPassword}
                      onClick={() => {
                        setConfirming(null);
                        if (confirming.kind === 'here') onSignOut(confirming.label === undefined ? undefined : confirming.mark ?? null);
                        else onSignOutEverywhere();
                      }}
                    >
                      {confirming.kind === 'here' ? 'Yes, sign out' : 'Yes, sign out everywhere'}
                    </button>
                    <button
                      ref={cancel}
                      type="button"
                      onClick={() => {
                        setConfirming(null);
                      }}
                    >
                      Cancel
                    </button>
                  </div>
                </div>
              )}
              {signOutProblem === null ? null : (
                <p role="alert" className="notice">
                  {signOutProblem}
                </p>
              )}
            </section>
            <section aria-label="Help" className="drawer-section">
              <KeyboardShortcutsEntry onOpen={openShortcuts} />
              {browser && androidApp.offer === null ? (
                <a href={desktopAppUrl} target="_blank" rel="noopener noreferrer">Get the desktop app</a>
              ) : null}
              {report}
              <ServerVersion className="hint" quiet health={health} />
            </section>
          </div>
        </div>
        {overlay}
      </div>
      {shortcutsOpen ? (
        <KeyboardShortcuts
          formatting={formattingControls}
          talkKey={talkKeyName()}
          desktop={desktop}
          onClose={() => { setShortcutsOpen(false); }}
        />
      ) : null}
    </OpenApproval.Provider>
    </AddPerson.Provider>
    </DmOpened.Provider>
    </OverlayReport.Provider>
    </OpenTranslationSettings.Provider>
    </SettingsOpen.Provider>
    </JoiningSettings.Provider>
  );
  return (
    <PrivateCallProvider scope={{ origin, account: me }} options={showCalls ? privateCalls : undefined} channelVoice={channelVoice} onConfirmation={reportCallConfirmation}>
      {lobby}
    </PrivateCallProvider>
  );
}
