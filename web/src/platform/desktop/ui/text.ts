// What the server list says, in words (issue #945). Pure functions of the
// bridge's view; no component state.
import type { IntegrationId, IntegrationRow, IntegrationState, IntegrationsView, IntegrationWhy, InviteAccept, InviteRefusal, ProfileAddResult, ProfileNotice, ProfileSignIn, ProfileView, SettingsResult, StorageStatus, UpgradeView } from '../bridge';

// Written in two parts: the page's source holds no absolute URL.
export const example = ['https:', 'chat.example.org'].join('//');

export const addRefusalLines: Readonly<Record<Extract<ProfileAddResult, { ok: false }>['refusal'], string>> = {
  malformed: `That is not a web address. Write it like ${example}`,
  scheme: 'Use a secure (https) address. A plain http address is accepted only for this computer (localhost, 127.0.0.1 or [::1]).',
  userinfo: 'Leave the user name and password out of the address.',
  path: 'Give the server’s address alone: no path, query or #fragment after the host.',
  unreachable: 'That server could not be reached. Check the address and the connection.',
  unsupported: 'That address could not be saved.',
  certificate:
    'This computer does not trust that server’s certificate, so nothing was sent. If the server uses a private certificate authority, install it in the system’s certificate store (see desktop/README.md), then try again.',
  'not-conch': 'That address answered, but not as a Conch server.',
  full: 'There are as many saved servers as the app keeps. Remove one first.',
};

// Why an invite link was not accepted or could not be opened. Never the link
// or its code: the person sees the rule, not what they pasted.
export const inviteRefusalLines: Readonly<Record<InviteRefusal, string>> = {
  type: 'That is not an invite link.',
  length: 'That is not an invite link: it is empty or too long.',
  characters: 'That link has spaces, hidden or look-alike characters in it, so it was not used.',
  scheme: 'An invite link is a secure (https) address. A plain http link is accepted only for this computer (localhost, 127.0.0.1 or [::1]).',
  userinfo: 'That link contains a user name or password, so it was not used.',
  host: 'The server’s address in that link is written with hidden or look-alike characters, so it was not used.',
  path: 'That is not an invite link: it does not end in /app/#/invite/ and a code.',
  query: 'That is not an invite link: it has extra parts after the address.',
  fragment: 'That is not an invite link: it does not end in #/invite/ and a code.',
  code: 'The code in that link is not one Conch makes.',
  malformed: 'That is not an invite link.',
};

export const inviteAcceptLines: Readonly<Record<Exclude<Extract<InviteAccept, { ok: false }>['refusal'], 'in-call'>, string>> = {
  expired: 'That invite link was not used in time. Paste it again.',
  'just-arrived': 'A new invite link just arrived. Check the server, then choose again.',
  'voice-started': 'Voice started after the link was checked, and opening the invite on that server would leave it. Check the link again.',
  'unknown-profile': 'That saved server is no longer there. Paste the link again.',
  unsupported: 'The desktop app could not open that invite.',
  full: addRefusalLines.full,
  unreachable: addRefusalLines.unreachable,
  certificate: addRefusalLines.certificate,
  'not-conch': addRefusalLines['not-conch'],
  'operator-window-only': 'Opening this invite on another server signs you out of your operator sign-in here. Choose again to confirm.',
};

const keyringRestartHelp = 'Quit Conch, unlock your keyring, and reopen Conch.';

export function storageLine(storage: StorageStatus, platform: string): string {
  switch (storage.kind) {
    case 'protected':
      return platform === 'win32'
        ? 'Sign-ins are kept on this computer, sealed by Windows (DPAPI). That protects them from other users of this computer, not from other apps running as you.'
        : 'Sign-ins are kept on this computer, sealed by the system’s secret store.';
    case 'unavailable':
      if (platform === 'win32') return 'Windows credential protection did not answer. Sign-ins are kept only until the app closes. Retry to check again.';
      return 'The system’s secret store did not answer, so sign-ins are kept only until the app closes. Retry to check again.';
    case 'session-only':
      switch (storage.reason) {
        case 'unavailable':
          if (platform === 'win32') return 'Windows credential protection is unavailable. Sign-ins are kept only until the app closes. You will sign in again next time.';
          return 'This computer has no secret store available, so sign-ins are kept only until the app closes. You will sign in again next time.';
        case 'insecure-backend':
          return 'The system’s secret store here protects nothing (it uses a built-in password), so sign-ins are kept only until the app closes. You will sign in again next time.';
        case 'no-keyring':
          return `No system keyring is unlocked, so this run can keep sign-ins only until the app closes. ${keyringRestartHelp}`;
        case 'unknown-backend':
          return 'The app cannot tell that this computer’s secret store is a safe one, so sign-ins are kept only until the app closes. You will sign in again next time.';
        case 'unsafe-root':
          return 'The data directory is not private to you, so nothing is saved and sign-ins are kept only until the app closes. Fix the directory’s permissions, then Retry.';
      }
  }
}

// The desktop sign-in form's "Keep me signed in on this computer" choice
// (issue #2077): its label, the status beside it for each storage state, the
// operator rule, the help link and the text for a keyring restart.
export const keepText = {
  label: 'Keep me signed in on this computer',
  member: 'This choice applies to member sign-ins.',
  operator: 'Operators choose this on the code step, if the server asks for one.',
  operatorProtected: 'If the server allows it, Conch saves this sign-in in your computer’s protected storage.',
  operatorUnavailable: 'Protected storage is unavailable. This operator sign-in will last only in this window.',
  help: 'How staying signed in works',
  checking: 'Checking whether this computer can keep your sign-in…',
  retry: 'Check again',
  restart: 'Quit Conch',
  restartWarning: 'If you sign in now, your sign-in won’t be kept after Conch closes.',
  restartHelp: keyringRestartHelp,
};

// keepLine is the status beside the choice, and says what will happen, never
// something else: with the choice off, the sign-in lasts until the app
// closes; with it on, where a kept sign-in goes, or why none can be kept here.
// The choice starts off when storage is unavailable. After the person asks
// to keep a sign-in, the line gives the reason and any recovery step.
export function keepLine(storage: StorageStatus, platform: string, keep: boolean): string {
  const each = 'you’ll be asked to sign in each time Conch starts';
  if (!keep) return 'This sign-in will last only until Conch closes, and you’ll be asked to sign in next time.';
  const unless = 'If it answers before you sign in, your sign-in will be kept in it; uncheck this to keep it only until Conch closes.';
  switch (storage.kind) {
    case 'protected':
      if (platform === 'win32') return 'Your sign-in will be kept on this computer, sealed by Windows for your account.';
      if (platform === 'darwin') return 'Your sign-in will be kept in your macOS keychain.';
      return 'Your sign-in will be kept in the system keyring.';
    case 'unavailable':
      return `The system keyring has not answered yet. Unlock it, then choose ${keepText.retry}. ${unless}`;
    case 'session-only':
      switch (storage.reason) {
        case 'no-keyring':
          return `No system keyring is unlocked, so ${each}.`;
        case 'insecure-backend':
          return `This desktop gives Conch no keyring that protects anything, so ${each}.`;
        case 'unavailable':
          return platform === 'win32' ? `Windows credential protection is unavailable, so ${each}.` : `This computer has no secret store, so ${each}.`;
        case 'unknown-backend':
          return `Conch can’t tell that this computer’s keyring is a safe one, so ${each}.`;
        case 'unsafe-root':
          return `Conch’s data folder is not private to you, so nothing is saved and ${each}.`;
      }
  }
}

export function canRetryRestore(notice: ProfileNotice | null): boolean {
  return notice === 'could-not-verify' || notice === 'sign-in-again' || notice === 'server-unreachable';
}

// The fixed notices. legacy-not-ended and server-unreachable name their
// server, so they are made by noticeLine below.
export const noticeLines: Readonly<Record<Exclude<ProfileNotice, 'legacy-not-ended' | 'server-unreachable'>, string>> = {
  'operator-window-only':
    'This operator sign-in lasts only in this window. The server also ends it after a time, even while the window is open.',
  'operator-keep-needs-totp': 'This sign-in lasts only in this window. To stay signed in as an operator, set up an authenticator app first.',
  'operator-keep-disabled': 'This sign-in lasts only in this window. This server does not allow kept operator sign-ins.',
  'operator-keep-unavailable': keepText.operatorUnavailable,
  'sign-in-again': 'The saved sign-in for this server could not be read. Choose Check again or sign in again.',
  'sign-in-ended': 'Your saved sign-in for this server has ended: it was signed out elsewhere, revoked or expired. Sign in again.',
  'not-kept': 'Conch couldn’t save this sign-in to protected storage. It lasts only until the app closes.',
  'could-not-verify':
    'Conch couldn’t restore your saved sign-in. If you’ve unlocked your keyring or reconnected to the server, choose Check again.',
  'restart-for-keyring': `Conch couldn’t restore your saved sign-in. ${keyringRestartHelp}`,
  'account-mismatch':
    'That sign-in is for a different account than the one this saved server belongs to, so it was not kept. To use another account, add the server again as a new entry.',
  // Shown after a sign-out, and when a saved sign-in was written over (issue
  // #3033): the server was told but did not confirm, so it says how to check.
  'revocation-unconfirmed':
    'A sign-in was forgotten on this computer, but the server did not confirm that it ended, so it may still be active there. To make sure, sign in to this server with the same account, open Settings → Your sign-ins and choose End this sign-in if it is listed.',
  // Also shown when a saved sign-in was written over or deleted without the
  // server being told (issue #3002), so it says how to end it there.
  'revocation-unsent':
    'A sign-in was forgotten on this computer, but the server could not be told, so it may still be active there. To end it, sign in to this server with the same account, open Settings → Your sign-ins and choose End this sign-in.',
  'teardown-slow': 'Something that was using the old sign-in did not stop in time. It was left behind, and the new server was started without it.',
};

export function operatorKeepCompletion(notice: ProfileNotice | null): string | undefined {
  if (notice === 'operator-keep-needs-totp' || notice === 'operator-keep-disabled' || notice === 'operator-keep-unavailable') return noticeLines[notice];
  return undefined;
}

// Conch could not confirm that a saved sign-in was ended at the server.
// server is the active profile's host.
export const legacyNotEnded = (server: string): string =>
  `A saved sign-in for ${server} may still be active. Sign in to that server with the same account and open Settings → Your sign-ins. If you recognize the sign-in by its label and the date next to “since”, choose End this sign-in. You can also choose Sign out everywhere in Settings or ask an operator to revoke the sign-in.`;

// The server did not answer when its profile opened (issue #2724): the kept
// sign-in waits, and main tries again by itself. Never "sign in again".
export const serverUnreachable = (server: string): string => `Can’t reach ${server}. Your sign-in is kept; Conch will keep trying.`;

// noticeLine is what a notice says, for the active profile's server.
export function noticeLine(notice: ProfileNotice, server: string | null): string {
  if (notice === 'legacy-not-ended') return legacyNotEnded(server ?? 'this server');
  if (notice === 'server-unreachable') return serverUnreachable(server ?? 'the server');
  return noticeLines[notice];
}

// The confirmation before a switch ends an operator's window-only sign-in
// (issue #2724; ADR-012 keeps such a sign-in to its window).
export const operatorLeave = {
  line: (server: string): string =>
    `You’re signed in to ${server} as an operator for this window only. Switching signs you out; coming back needs your password and code.`,
  confirm: 'Switch and sign out',
  stay: 'Stay',
  help: keepText.help,
} as const;

// The confirmation before a switch leaves a live call (issue #2726;
// docs/design/mobile-app-ux.md section 5.4). `where` is main's display string
// ("#lounge on Camp Conch"); the label is the server being switched to.
export const callLeave = {
  name: 'Leave your call',
  title: (label: string): string => `Switch to ${label}?`,
  line: (where: string, sharing = false): string =>
    sharing ? `You are sharing your screen in ${where}. Switching stops the share.` : `You are in voice in ${where}. Switching leaves that call.`,
  alsoOperator: (server: string): string =>
    `It also signs you out of your operator sign-in on ${server}; coming back needs your password and code.`,
  confirm: 'Leave voice and switch',
  stay: 'Stay here',
} as const;

// The warning when the development override lets an untested release through
// (issue #946). The server's version comes from /healthz, when available.
export const untested = (server: string | null, desktop: string): string =>
  `This server’s version (${server ?? 'unknown'}) has not been tested with this app (${desktop}).`;

// What the paused server's row says (issue #2580). The app's version is
// already provided by main. Release packages use a release tag; test builds
// use the development stamp, even when packaged (scripts/desktop-build.sh).
export const pausedVersion = (server: string | null, desktop: string): string =>
  `This app (${desktop}) hasn’t been tested with this server version (${server ?? 'unknown'}).`;

// The renderer knows which account the profile belongs to. That does not
// tell it whether a saved credential still exists.
export const pausedSavedSignIn = 'If you have a saved sign-in, you’re still signed in, waiting for a compatible version.';
export const unreachableSavedSignIn = 'Any saved sign-in is kept while the server is unreachable.';

export const isTestBuild = (desktop: string): boolean => desktop === '0.0.0' || desktop.startsWith('0.0.0-dev+');

export const testBuildNextStep = (server: string | null): string =>
  server === null
    ? 'This is a test build. Check the server version and the tested list in desktop/build/compat.json.'
    : 'This is a test build. Its desktop/build/compat.json is missing this server version. Use a compatible build.';

// The unsupported server's row (#2594 security review; issue #2905) leads with
// the release matching the server only when main found that tag in GitHub's
// list of releases and it is newer than this app; otherwise it offers the
// releases list. Main opens the page (upgradeOpenServer), built from a fixed
// GitHub prefix and a tag it checked; never a server-provided page, since a
// hostile server could claim any version and lead the person to a fake
// installer.
export const serverReleaseLabel = (tag: string | null): string => (tag === null ? 'Get the app release that matches this server' : `Get Conch ${tag} for this server`);

export const unreadable = (desktop: string): string =>
  `This server’s version could not be read because it did not answer, so it cannot be checked against this app (${desktop}).`;

export const overrideLine = 'Development build: servers that are not on the tested list are allowed (--allow-unlisted-server). A packaged app has no such option.';

export const incompatibleLine = (family: string, server: string | null, desktop: string): string =>
  `This server’s ${family} answers are not what this app (${desktop}) expects, so its version (${server ?? 'unknown'}) is incompatible with it. This is not a network problem; use a server version that has been tested with this app.`;

// The "update available" notice (issue #2905). The tags are main's, checked
// to be release tags, and shown as text. The notice only opens a page.
export const upgradeText = {
  label: 'Update available',
  get: (tag: string): string => `Get Conch ${tag}`,
  getForServer: (tag: string): string => `Get Conch ${tag} for this server`,
  dismiss: 'Not now',
  how: 'This opens the release page on GitHub. Conch downloads and installs nothing itself.',
} as const;

export function upgradeLine(newest: string | null, server: string | null): string {
  if (newest === null) return server === null ? '' : `Conch ${server} matches your server.`;
  const line = `Conch ${newest} is available.`;
  if (server === newest) return `${line} It matches your server.`;
  return server === null ? line : `${line} Conch ${server} matches your server.`;
}

// The settings line under "Check for updates" (issue #2905): what the last
// check found. A failed check is never "up to date".
export function upgradeStatusLine(view: UpgradeView): string {
  switch (view.status) {
    case 'off':
      return '';
    case 'unknown':
      return 'Conch hasn’t been able to check for updates yet. It will try again later.';
    case 'current':
      return 'This is the newest release.';
    case 'available':
      return view.newest === null ? upgradeLine(null, view.server) : `Conch ${view.newest} is available.`;
  }
}

// The desktop app's own settings page (issue #1587).
export const settingsText = {
  heading: 'Desktop app',
  closeLegend: 'When I close the window',
  closeQuit: 'Quit Conch',
  closeTray: 'Keep running in the tray',
  noTray: 'No tray is available on this desktop',
  trayAsk: 'Can you see the Conch icon in your panel?',
  trayYes: 'Yes, I can see it',
  trayNo: 'No, quit when I close',
  launch: 'Open Conch when I log in',
  checkUpdates: 'Check for updates automatically',
  checkUpdatesNote: 'Asks GitHub for the list of Conch releases every few hours. Nothing about you or your servers is sent.',
  checkServers: 'Check my other servers for new messages',
  checkServersNote:
    'Asks each server you are signed in to as a member, about once a minute while Conch is open, whether anything is unread or waits for your decision. Only those two answers reach the window; each server hears only from its own sign-in.',
  // Issue #3037: the OS notification made from that check.
  notifyServers: 'Notify me about my other servers',
  notifyServersNote: 'A notification names the server and says only “New messages” or how many decisions wait. Clicking it switches to that server.',
  notifyServersNeedsCheck: 'Needs “Check my other servers for new messages”.',
  failed: 'The desktop app could not change that.',
} as const;

type SettingsRefusal = Extract<SettingsResult, { ok: false }>['reason'];

const settingsRefusalLines: Readonly<Record<SettingsRefusal, string>> = {
  unpackaged: 'Only an installed copy of Conch can open when you log in.',
  'launch-unsupported': 'Open at login is not available on this platform yet.',
  'unsafe-location': 'Launch at login needs the app installed in a place only you or the system can change.',
  'foreign-file': 'Another program already has a startup entry with Conch’s name, so it was left alone.',
  'no-tray': 'No tray is available on this desktop, so closing the window will quit Conch.',
  failed: 'The desktop app could not change that.',
};

// What works on this desktop (issue #1593, UX-23). Each row reads Working, Not
// available here or Unknown, then one sentence on what it means for the person.
// A reason is a fixed code from main; the sentences are written here, and none
// holds a path, device name, address, token or user name.
export const integrationsText = {
  heading: 'What works on this desktop',
  copy: 'Copy this list',
  copied: 'Copied.',
  copyFailed: 'Could not copy. Select the list and copy it by hand.',
  copyTitle: 'Conch desktop: what works here',
} as const;

// Save diagnostics (issue #2084): the bundle is shown first, then saved to a
// file the person picks. Nothing is sent.
export const diagnosticsText = {
  heading: 'Diagnostics',
  intro: 'Save a file containing build versions and recent diagnostic events. Read it before sharing. Nothing is sent automatically.',
  open: 'Save diagnostics…',
  shown: 'What the file will contain',
  save: 'Save to a file…',
  close: 'Close',
  saved: 'Saved.',
  cancelled: '',
  failed: 'Could not save the diagnostics. Open a new preview and try again.',
  unavailable: 'Could not read the diagnostics.',
} as const;

export const integrationNames: Readonly<Record<IntegrationId, string>> = {
  tray: 'Tray icon',
  notifications: 'Notifications',
  lock: 'Screen lock',
  capture: 'Screen sharing',
  storage: 'Saved sign-ins',
  launch: 'Open at login',
  shareSound: 'Sound when sharing',
  voiceHelper: 'Voice helper',
  talkKey: 'Talk key',
};

export const integrationStateWords: Readonly<Record<IntegrationState, string>> = {
  working: 'Working',
  unavailable: 'Not available here',
  unknown: 'Unknown',
};

const workingLines: Readonly<Record<IntegrationId, string>> = {
  tray: 'Conch can keep running in your panel when you close the window.',
  notifications: 'Conch can show a notification for a new message.',
  lock: 'Conch can tell when your screen locks, so locking mutes you and hides notification text.',
  capture: 'This desktop offers screen sharing, and shows its own picker first.',
  storage: 'Your sign-ins are kept on this computer, locked by your desktop’s password keyring.',
  launch: 'Conch can open when you log in, if you choose that.',
  // Unreachable today: main answers a fixed "unavailable" for this row until
  // #1585 and #1586 make a sound. It stays so the table is total by type and
  // the row reads correctly the day main reports it working.
  shareSound: 'Conch plays a sound when a share starts or ends.',
  voiceHelper: 'The voice helper is installed and running.',
  talkKey: 'Your talk key is set up and ready.',
};

const whyLines: Readonly<Record<IntegrationWhy, string>> = {
  'no-tray-host': 'This desktop shows no tray, so closing the window quits Conch.',
  'tray-off': 'This desktop has a tray, and Conch uses it only if you choose “Keep running in the tray”.',
  'tray-unconfirmed': 'Conch has not been told yet that you can see its icon, so closing the window still quits it.',
  'notifications-unsupported': 'This desktop does not show notifications for Conch, so you will not be told of new messages while the window is out of sight.',
  'lock-checking': 'Conch is still checking whether it can tell when your screen locks.',
  'lock-unobserved': 'Conch can’t tell when your screen locks on this desktop: locking won’t mute you, and notification text stays hidden.',
  'capture-unsupported': 'Screen sharing is not available in this desktop app yet. You can watch other people’s shares.',
  'no-portal': 'This desktop has no screen-share service Conch can use, so you can watch shares but not start one.',
  'not-wayland': 'This desktop is not using the newer display system that Conch needs to share a screen, so you can watch shares but not start one here.',
  'portal-unasked': 'Conch has not checked yet whether this desktop can share a screen.',
  'secret-store-missing': 'This computer has no password keyring, so sign-ins are kept only until the app closes and you will sign in again next time.',
  'insecure-backend': 'The password keyring here protects nothing, so sign-ins are kept only until the app closes and you will sign in again next time.',
  'no-keyring': 'No password keyring is unlocked here, so sign-ins are kept only until the app closes and you will sign in again next time.',
  'unknown-backend': 'Conch can’t tell that the password keyring here is a safe one, so sign-ins are kept only until the app closes.',
  'unsafe-root': 'The folder where Conch keeps its files is not private to you, so nothing is saved and sign-ins are kept only until the app closes.',
  'secret-store-silent': 'The password keyring did not answer, so Conch can’t tell yet whether sign-ins will be kept.',
  unpackaged: 'Only an installed copy of Conch can open when you log in.',
  'launch-unsupported': settingsRefusalLines['launch-unsupported'],
  'unsafe-location': 'Launch at login needs Conch installed in a place only you or the system can change.',
  'share-silent': 'Conch makes no sound when a share starts or ends on this desktop yet, so look at the window instead.',
  'not-installed': 'The voice helper is not installed, so voice is off and text chat is unaffected.',
  untrusted: 'Conch does not trust the installed voice helper, so voice is off and text chat is unaffected.',
  'helper-not-started': 'The voice helper starts when you join voice, so Conch can’t tell until then.',
  'helper-starting': 'The voice helper is starting, so Conch can’t tell yet.',
  'helper-failed': 'The voice helper stopped because of a problem, so voice is off until you join again.',
  'voice-unavailable': 'Voice can’t start right now, and text chat is unaffected.',
  'key-not-configured': 'No talk key is set up yet, so set one in voice settings, or use the mute button.',
  'key-unsure': 'The voice helper is running but has not said whether your talk key works, so use the mute button for now.',
  'key-unavailable': 'Conch can’t read your talk key right now, so use the mute button.',
};

export function settingsRefusalLine(reason: SettingsRefusal, platform: string | null): string {
  return reason === 'launch-unsupported' && platform === 'win32'
    ? 'Open at login is not available on Windows yet.'
    : settingsRefusalLines[reason];
}

export function integrationSentence(row: IntegrationRow, platform: string | null = null): string {
  if (row.id === 'storage' && platform === 'win32') {
    switch (row.why) {
      case 'secret-store-missing':
        return storageLine({ kind: 'session-only', reason: 'unavailable' }, platform);
      case 'secret-store-silent':
        return storageLine({ kind: 'unavailable' }, platform);
    }
    if (row.state === 'working') return storageLine({ kind: 'protected' }, platform);
  }
  if (row.state === 'working') return workingLines[row.id];
  if (row.why === 'launch-unsupported') return settingsRefusalLine(row.why, platform);
  if (row.why !== undefined) return whyLines[row.why];
  return row.state === 'unknown' ? 'Conch can’t tell yet.' : 'This is not available on this desktop.';
}

// The list as plain text for a problem report: one line per row, the state
// then its sentence.
export function integrationsPlainText(view: IntegrationsView, platform: string | null = null): string {
  return [integrationsText.copyTitle, ...view.rows.map((row) => `${integrationNames[row.id]}: ${integrationStateWords[row.state]}. ${integrationSentence(row, platform)}`)].join('\n');
}

// The update notice (issue #1600). The version is main's, checked to be a
// release version, and is shown as text.
export const restartLabel = 'Restart';

// Said when voice is running: a restart quits the app, and the call with it.
export const restartEndsCall = 'Restarting ends your call.';

export function updatedLine(version: string | null, callActive = false): string {
  const line = version === null ? 'Conch was updated. Restart when you’re ready.' : `Conch was updated to ${version}. Restart when you’re ready.`;
  return callActive ? `${line} ${restartEndsCall}` : line;
}

// The native dialog main shows when a page did not start after an update (the
// page cannot show the notice itself then). The same words as the notice.
export const updateDialogButtons: readonly [string, string] = ['Restart', 'Later'];

export function updateDialogMessage(version: string | null): string {
  return version === null ? 'Conch was updated' : `Conch was updated to ${version}`;
}

export function updateDialogDetail(callActive: boolean): string {
  const detail = 'Restart Conch to finish the update. Your saved servers are kept. Nothing is restarted until you choose.';
  return callActive ? `${detail} ${restartEndsCall}` : detail;
}

// The server rail (issue #2725). Each sign-in state in words, so that none is
// said by colour alone (UX-22).
export const signInWords: Readonly<Record<ProfileSignIn, string>> = {
  kept: 'Signed in, kept on this computer',
  saving: 'Signed in, still being saved on this computer',
  'this-run': 'Signed in until the app closes',
  'window-only': 'Signed in for this window only',
  'signed-out': 'Not signed in',
  unreachable: 'Server unreachable; sign-in waits for it',
  paused: 'Sign-in paused for this server version',
  ended: 'Signed out',
};

export const rail = {
  label: 'Servers',
  add: 'Add a server',
  manage: 'Manage servers',
  expand: 'Show server names',
  collapse: 'Hide server names',
  switching: 'Switching…',
  // A server not in force that its badge poll could not reach (issue #2727):
  // the sign-in is kept, and main asks again later.
  unreachable: 'Can’t reach server',
  newMessages: 'New messages',
  inbox: 'Inbox',
} as const;

// The inbox across every saved server (issue #3037): each server's state in
// words, never a colour alone (UX-22).
export const inboxText = {
  heading: 'Inbox',
  hint: 'What waits on each of your servers. Choose one to switch to it.',
  here: 'This server',
  nothingNew: 'Nothing new',
  signedOut: 'Signed out',
  unreachable: 'Can’t reach server',
  // A server not checked: the setting is off, its sign-in is not a member’s,
  // or it has not answered yet.
  notChecked: 'Not checked',
  close: 'Close inbox',
} as const;

// The rail's count of approvals waiting for the person's decision on a
// server not in force (issue #2727): the words, with the full number.
export function decisionsWaiting(count: number): string {
  return count === 1 ? '1 decision waiting' : `${String(count)} decisions waiting`;
}

// The count as drawn on the badge: at most two characters.
export function decisionsBadge(count: number): string {
  return count > 9 ? '9+' : String(count);
}

// The privacy line of the Manage servers panel.
export const switchingPrivacy = 'Switching is private: neither server is told about the other.';

// An entry's accessible name and the first line of its tooltip: the server's
// name and the account it is for (UX-01).
export function railName(profile: Pick<ProfileView, 'label' | 'account'>): string {
  return `${profile.label} — ${profile.account ?? 'not signed in'}`;
}

// The letter in an entry's square: the label's first character, as a capital.
export function railInitial(label: string): string {
  const first = Array.from(label.trim())[0];
  return first === undefined ? '?' : first.toLocaleUpperCase();
}
