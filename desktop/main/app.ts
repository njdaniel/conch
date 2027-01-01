// The shell's startup (linux-desktop.md §2, §3). Input: Electron's app events.
// Output: one hardened window showing the packaged web client, and nothing
// else but main's public-API client behind the bridge's IPC handlers (D2-3)
// and the live feeds main holds for the page (D2-4). The renderer itself
// makes no HTTP or WebSocket request but the screen companion's, to exactly
// the live grant's LiveKit origin, and no capture but one portal-picked screen
// (D4-03, #1580: guards.ts, display-capture.ts, portal.ts). WebRTC (ICE, STUN
// and TURN) and WebTransport are outside the CSP and the request filter, which
// see HTTP and WebSocket requests only (linux-desktop.md §3).
import { readFile } from 'node:fs/promises';
import { isAbsolute, join } from 'node:path';

import tls from 'node:tls';

import { app, BrowserWindow, desktopCapturer, dialog, ipcMain, Menu, Notification, powerMonitor, protocol, safeStorage, shell, Tray } from 'electron';

import { allowUnlisted, OVERRIDE_FLAG, parseCompat } from './compat.ts';
import { activationFactory, healthReader, Live, prober, revoker, verifier } from './profiles/activation.ts';
import { BadgePoller, countsReader } from './profiles/badges.ts';
import { deliverInvite, Invites, registerInviteProtocol } from './invites.ts';
import { createProfileFiles, snapshotVoiceKeys } from './profiles/files.ts';
import { TeardownHooks } from './profiles/hooks.ts';
import { deliverProfilesChanged, ProfilesService } from './profiles/service.ts';
import { ProfileStore } from './profiles/store.ts';
import { dataRootVerdict } from './data-root.ts';
import { acquire, keepNewest, prepareRoot } from './instance.ts';
import { Client } from './api/client.ts';
import { Session } from './api/session.ts';
import { deliverVoice } from './voice/events.ts';
import { Companion, stillHeldBy } from './voice/companion.ts';
import { watchMuteKey } from './voice/mute-key.ts';
import { OneShot } from './voice/oneshot.ts';
import { linuxShareAudioEnabled, registeredApplicationName, ShareSound } from './voice/share-audio.ts';
import { PrivateCalls } from './voice/private-calls.ts';
import { VoiceService } from './voice/service.ts';
import { createKeysAdoption } from './voice/computer-keys.ts';
import { TalkKeyName } from './voice/talk-key-name.ts';
import { createVoiceIdentity } from './voice/identity.ts';
import { Supervisor } from './voice/supervisor.ts';
import { quitter } from './quit-action.ts';
import { trayHostPresent } from './tray-detect.ts';
import { TrayController, unblankSoon } from './tray.ts';
import { createNodeConnect } from './api/socket.ts';
import { transportVerdict, trustSystemRoots } from './api/trust.ts';
import { debuggingVerdict } from './debugging.ts';
import { captureVerdict, DisplayCapture } from './display-capture.ts';
import { Files } from './files.ts';
import { Gestures } from './gestures.ts';
import { ShareAllowance } from './share-allowance.ts';
import { shareTeardown } from './share-hook.ts';
import { installGuards } from './guards.ts';
import { deliverUpdate, Installed, shouldAskAfterFailure } from './installed.ts';
import { updateDialogButtons, updateDialogDetail, updateDialogMessage } from '../../web/src/platform/desktop/ui/text.ts';
import { Ipc } from './ipc.ts';
import { keyStateFor } from './keystate.ts';
import { deliverUpgrade, UpdateNotice } from './update-notice.ts';
import { Links } from './links.ts';
import { integrationsView } from './integrations.ts';
import { Lifecycle } from './lifecycle.ts';
import { LinuxLifecycle } from './lifecycle-linux.ts';
import { WindowsLifecycle } from './lifecycle-windows.ts';
import { executable, Portal, runFile } from './portal.ts';
import { COMPANION_EVENTS, COMPANION_STOP_CAPTURE } from '../shared/bridge-names.ts';
import { Autostart } from './autostart.ts';
import { lifecycleNoticeHooks, Notifications, serverNoticeHooks, serverNoticeOpener, ServerNotices } from './notifications.ts';
import { createSettingsFiles, memorySettingsFiles, SettingsService } from './settings.ts';
import { hideWindow, WindowMaximized } from './window.ts';
import { Diagnostics, DiagnosticSamples, diagnosticsLogger, LogRing } from './diagnostics.ts';
import { saveChosenFile } from './save-file.ts';
import { parseManifest, SCHEME, SCHEME_PRIVILEGES } from './scheme.ts';
import { callLeave } from '../../web/src/platform/desktop/ui/text.ts';
import { liveCallName, type LiveCall } from './live-call.ts';
import { electronStorage } from './vault/electron-storage.ts';
import { profileConfigDir } from './vault/files.ts';
import { createVault, type Vault } from './vault/vault.ts';

// The hooks #771 (native voice) and #772 (share) register their teardown on:
// run first on every switch and sign-out (profiles/switch.ts).
export const teardownHooks = new TeardownHooks();

// When this run started: before Chromium first writes its Local State.
const STARTED_AT = Date.now();

// registerScheme must run before the app is ready.
export function registerScheme(): void {
  protocol.registerSchemesAsPrivileged([{ scheme: SCHEME, privileges: { ...SCHEME_PRIVILEGES } }]);
}

// The diagnostics ring (issue #2084) keeps only main's fixed diagnostic
// context. Call sites opt in explicitly with fixed diagnostic text.
const ring = new LogRing();
const samples = new DiagnosticSamples();
const log = diagnosticsLogger(ring, (line) => { console.error(line); });

// A vault that stores nothing, for a data root that is not private to this user.
function refusingVault(): Vault {
  const unsafe = { kind: 'sessionOnly', reason: 'unsafe-root' } as const;
  return {
    classify: () => Promise.resolve(unsafe),
    put: () => Promise.resolve(unsafe),
    get: () => Promise.resolve(unsafe),
    // Nothing is kept under a root that is not private.
    has: () => Promise.resolve(false),
    remove: () => Promise.resolve({ kind: 'removed' }),
    // Nothing is read from a root that is not private, so there is nothing
    // to sweep (#2217).
    findLegacy: () => Promise.resolve([]),
    endLegacy: () => Promise.resolve({ kind: 'not-legacy' }),
  };
}

export async function start(): Promise<void> {
  if (debuggingVerdict(app.isPackaged, (name) => app.commandLine.hasSwitch(name), process.env, log) === 'refused') {
    app.exit(1);
    return;
  }
  if (transportVerdict(process.env, log) === 'refused') {
    app.exit(1);
    return;
  }
  // A launch that turned the PipeWire capturer off would let one source
  // stand in for the portal's pick (display-capture.ts).
  if (captureVerdict(app.isPackaged, (name) => app.commandLine.getSwitchValue(name), log) === 'refused') {
    app.exit(1);
    return;
  }
  // On Windows, a --user-data-dir must be under the user's profile, whose ACL
  // keeps other local accounts out (data-root.ts, issue #1788). Checked before
  // the lock below, which is the first thing to write into the root.
  const rootVerdict = dataRootVerdict(
    { platform: process.platform, hasSwitch: (name) => app.commandLine.hasSwitch(name), root: app.getPath('userData'), env: process.env },
    log,
  );
  if (rootVerdict === 'refused') {
    app.exit(1);
    return;
  }
  app.enableSandbox();
  // Screen capture goes through Chromium's PipeWire capturer, and so the
  // screen-cast portal's own picker, alone (Q-D4-4 on #1578). The switch is
  // read when Chromium starts its capturers, so it is set before ready.
  // Chromium uses that capturer only under Wayland; portal.ts says Share is
  // unavailable anywhere else.
  app.commandLine.appendSwitch('enable-features', 'WebRTCPipeWireCapturer');
  const live = new Live();
  // What the person has just done, and the one way out of the window: a link
  // they clicked, validated, to the OS browser (issue #947). Both read the
  // window of the activation in force.
  const owned = () => live.owned();
  const parent = () => (live.window === null || live.window.isDestroyed() ? null : live.window);
  const gestures = new Gestures(() => performance.now());
  const links = new Links({
    gestures,
    owned,
    openExternal: (url) => shell.openExternal(url),
    confirm: async (host, url) => {
      const window = parent();
      const options = {
        type: 'question' as const,
        message: 'Open this link in your browser?',
        detail: `${host}\n\n${url}`,
        buttons: ['Open', 'Cancel'],
        defaultId: 1,
        cancelId: 1,
        noLink: true,
      };
      const answer = await (window === null ? dialog.showMessageBox(options) : dialog.showMessageBox(window, options));
      return answer.response === 0;
    },
    tell: (message) => {
      const window = parent();
      const options = { type: 'warning' as const, message: 'Conch did not open that link', detail: message, buttons: ['OK'] };
      void (window === null ? dialog.showMessageBox(options) : dialog.showMessageBox(window, options));
    },
    log,
  });
  // Whether this desktop can share a screen (portal.ts): asked after ready,
  // and again with every companion grant.
  const portal = new Portal({ platform: process.platform, env: process.env, run: runFile, executable, log });
  // The LiveKit origin of the live companion grant: none until the companion
  // exists (below), and then its own, read afresh on every request.
  let liveOrigin = (): string | null => null;
  // The share allowance (share-allowance.ts): the Share click's act, spent
  // once on the grant and once on the capture. The gate it reads is the
  // newest activation's.
  const share = new ShareAllowance({ now: Date.now, generation: () => live.gate.generation });
  // The share sound's word that a capture was granted (issue #1854): nothing
  // until the share sound exists (below, with main's switch on).
  let captureGranted: (source: { readonly name: string }) => void = () => undefined;
  const capture = new DisplayCapture({
    owned: () => (live.window === null || live.window.isDestroyed() ? null : live.window.webContents),
    gate: () => live.gate,
    share,
    live: () => liveOrigin() !== null,
    available: () => portal.last(),
    getSources: (options) => desktopCapturer.getSources(options),
    granted: (source) => {
      captureGranted(source);
    },
    log,
  });
  // One set of guard dependencies, for every web contents and every
  // activation's partition alike.
  const guard = { log, blockedSamples: samples.blocked, gestures, owned, links, liveOrigin: () => liveOrigin(), capture };
  installGuards(app, guard);

  // One instance per data root: the lock comes before anything reads or
  // writes the root. A second launch focuses the first and exits.
  //
  // A conch:// invite link (issue #1592) arrives in a launch's arguments. The
  // invite router does not exist yet at this point, so what a second launch
  // sends before it does is kept (the newest four, newest last) and given to it first
  // thing. The arguments are never logged.
  let argvSink: ((argv: readonly string[]) => void) | null = null;
  const earlyArgv: (readonly string[])[] = [];
  const first = acquire(
    app,
    () => {
      const window = live.window;
      if (window === null || window.isDestroyed()) return;
      if (window.isMinimized()) window.restore();
      // A window hidden by a close comes back.
      window.show();
      window.focus();
    },
    (argv) => {
      if (argvSink !== null) argvSink(argv);
      else keepNewest(earlyArgv, argv, 4);
    },
  );
  if (!first) return;

  // Only the owning process registers the Windows invite handler. Failure
  // leaves pasted invites available; never include argv or a link in the log.
  if (!registerInviteProtocol(app)) log('conch-desktop: could not register the conch: protocol', { ring: true });

  // The app's settings, once the data root is known (below). Until then, and
  // with none, closing the last window quits.
  let settings: SettingsService | null = null;
  // The opt-in tray (#1589): made after voice, below. Until then, and while
  // closeToTray is off, there is none.
  let tray: TrayController | null = null;
  // Set once the app is ending, so that a close is never turned into a hide.
  let quitting = false;
  // Windows whose close has been decided to go ahead.
  const closing = new WeakSet<BrowserWindow>();
  app.on('window-all-closed', () => {
    // A window destroyed for a switch or a sign-out is not the app ending.
    // Otherwise closing quits (media stopped, helper reaped, in before-quit),
    // unless the person chose to keep running and a working tray exists.
    const action = settings === null ? (live.destroying ? 'stay' : 'quit') : settings.closeAction(live.destroying);
    if (action === 'quit') app.quit();
  });

  // Closing hides the window instead only while closeToTray is on and a
  // working tray exists, checked again now (the tray host may have gone since
  // the last check). Otherwise the close goes on and, as the last window,
  // quits (window-all-closed).
  app.on('browser-window-created', (_event, created) => {
    created.on('close', (event) => {
      const t = tray;
      if (quitting || live.destroying || created !== live.window || closing.has(created) || t === null || settings === null || !settings.current.closeToTray) return;
      event.preventDefault();
      // A check that fails lets the close go on: no answer is no tray.
      void t.check().then(
        () => t.working(),
        () => false,
      ).then((working) => {
        if (working && !created.isDestroyed()) {
          void hideWindow(created);
          return;
        }
        if (created.isDestroyed()) return;
        closing.add(created);
        created.close();
      });
    });
  });

  await app.whenReady();

  void portal.probe();

  // The first receipt: what this build really is.
  const versions = { app: app.getVersion(), electron: process.versions.electron, chrome: process.versions.chrome, node: process.versions.node, platform: process.platform };
  const versionsLine = `conch-desktop: versions ${JSON.stringify({ electron: versions.electron, chrome: versions.chrome, node: versions.node })}`;
  console.log(versionsLine);

  const appPath = app.getAppPath();
  const ui = join(appPath, 'out', 'ui');
  const manifest = parseManifest(await readFile(join(appPath, 'out', 'ui-manifest.json'), 'utf8'));

  // The allowlist of server releases this build was tested with (issue #946).
  // One that cannot be read supports nothing. The development flag is honoured
  // only by an unpackaged build, and says so on the log.
  const allowlist = parseCompat(await readFile(join(appPath, 'out', 'compat.json'), 'utf8').catch(() => ''));
  if (allowlist === null) log('conch-desktop: compat.json is missing or malformed; no server release is supported', { ring: true });
  const override = allowUnlisted(app.isPackaged, process.argv);
  if (override) log(`conch-desktop: ${OVERRIDE_FLAG}: servers that are not on the tested list are allowed (development build)`);

  // The data root, private to this user. The vault lives in <root>/vault,
  // which the vault itself creates and nothing else.
  const root = app.getPath('userData');
  const checked = await prepareRoot(root);
  if (!checked.ok) log('conch-desktop: the data directory is not private to you; nothing will be saved', { ring: true });
  const files = createProfileFiles(root);
  const maximized = process.platform === 'win32'
    ? new WindowMaximized(checked.ok ? createSettingsFiles(root, 'window-state.json') : memorySettingsFiles(), log)
    : undefined;
  await maximized?.load();
  // The app-wide settings: <root>/settings.json, in memory only when the root
  // is not private. The tray (below) answers trayWorking; with none, closing
  // always quits.
  // The release notice (below) follows the settings switch once it exists.
  let releaseNotice: UpdateNotice | null = null;
  // The rail's badges for servers not in force (issue #2727): made once the
  // profiles and the lock rules exist, below.
  let badges: BadgePoller | null = null;
  // The notices about those servers (issue #3037): made with the poller.
  let serverNotices: ServerNotices | null = null;
  const noticeHooks = serverNoticeHooks(() => serverNotices, () => badges);
  settings = new SettingsService({
    files: checked.ok ? createSettingsFiles(root) : memorySettingsFiles(),
    autostart: new Autostart({ packaged: app.isPackaged, execPath: process.execPath, env: process.env, home: app.getPath('home'), log }),
    trayWorking: () => tray?.working() ?? false,
    trayExists: () => tray?.exists ?? false,
    trayDetected: () => trayHostPresent(runFile),
    changed: () => {
      void tray?.sync().catch(() => {
        log('tray: could not follow the setting');
      });
      releaseNotice?.settingsChanged();
      badges?.settingsChanged();
      serverNotices?.settingsChanged();
    },
    log,
  });
  await settings.load();
  // Recheck launch at login after loading: the install may have been
  // loosened, or the setting restored on an unsupported platform.
  await settings.rejudge();
  const store = new ProfileStore(
    checked.ok
      ? files
      : {
          // Not private: the list is kept in memory only.
          read: () => Promise.resolve({ kind: 'absent' }),
          write: () => Promise.resolve(),
          quarantine: () => Promise.resolve(),
          ensureProfileDir: () => Promise.resolve(),
          removeProfileDir: () => Promise.resolve(),
        },
  );
  const vault = checked.ok
    ? createVault({ storage: electronStorage(safeStorage), root: join(root, 'vault'), platform: process.platform, isReady: () => app.isReady(), log })
    : refusingVault();
  // Windows only (keystate.ts, issue #3820). The wait starts now, so that a
  // sign-in some seconds later mostly finds the answer there.
  const keyState = keyStateFor(process.platform, app.getPath('sessionData'), STARTED_AT);
  void keyState?.wait();

  trustSystemRoots(tls);
  // The request executor of the activation in force, which the screen
  // companion asks conchd with (issue #1579): each activation makes its
  // attachments from its own client, below, so this is always the newest.
  let activeClient: Client | null = null;
  // The attachments of the activation in force: its own client and session.
  const makeFiles = (client: Client, identity: Session): Files => {
    activeClient = client;
    return new Files({
      client,
      session: identity,
      chooseSavePath: async (suggested) => {
        const options = { title: 'Save attachment', defaultPath: suggested, properties: ['showOverwriteConfirmation' as const, 'createDirectory' as const] };
        const window = parent();
        const chosen = await (window === null ? dialog.showSaveDialog(options) : dialog.showSaveDialog(window, options));
        return chosen.canceled || chosen.filePath === '' ? null : chosen.filePath;
      },
      writeFile: saveChosenFile,
      downloadsDir: () => app.getPath('downloads'),
      join,
      isAbsolute,
      log,
    });
  };
  const openActivation = activationFactory(
    {
      packaged: app.isPackaged, appPath, manifest, readUi: (path) => readFile(join(ui, ...path.split('/').slice(1))),
      connect: createNodeConnect(log), guard, feedSamples: samples.feeds, makeFiles, now: Date.now, log,
      personFrame: (frame) => { privateCalls.observe(frame); },
      personClosed: (code, reason) => {
        privateCalls.disconnect();
        if (code === 1008 && reason !== 'subscriber too slow') void privateCalls.reset();
      },
      ...(maximized === undefined ? {} : { maximized }),
    },
    live,
  );
  // What call is live (issue #2726), set once voice and the companion exist:
  // a switch asks it (profiles.callNow) and is refused while one is.
  let liveCall: () => LiveCall | null = () => null;
  const profiles = new ProfilesService({
    store,
    callInForce: () => liveCall(),
    vault,
    ...(keyState === null ? {} : { keyState }),
    hooks: teardownHooks,
    createActivation: async (spec) => {
      const activation = await openActivation(spec);
      // The switcher records the activation once this resolves: the menu is
      // filled from it on the next turn, not at the next 10 s check.
      unblankSoon(() => tray, (generation) => profiles.switcher.isCurrent(generation), spec.generation);
      return activation;
    },
    compat: { servers: allowlist?.servers ?? [], override },
    desktopVersion: app.getVersion(),
    readHealth: healthReader(),
    readSweepHealth: healthReader({ strict: true }),
    probe: prober(log),
    revokeStored: revoker(log),
    verifyStored: verifier(log),
    onNoticeChange: () => {
      try {
        tray?.refresh();
      } catch {
        log('tray: sign-in status could not be refreshed');
      }
    },
    // A switch or a recheck can change which release matches the server
    // (issue #2905): the notice is derived again, with no new request.
    onCompatChange: () => {
      releaseNotice?.refresh();
    },
    // A removal ended (issue #3444): the window is told, and asks for the
    // view itself. Same targets and gate as the invite's word.
    onProfilesChange: () => {
      deliverProfilesChanged({ contents: () => (live.owned() === null ? null : (live.window?.webContents ?? null)), gate: () => live.gate });
    },
    // The badge poll (issue #2727): the reads, with a credential this
    // service hands over for one call; the poller's state for the view; and
    // the profile now in force, whose badge goes at once.
    readCounts: countsReader(),
    badgeOf: (id) => badges?.view(id) ?? null,
    // Its notice goes too: its own client takes over (issue #3037).
    onActivated: noticeHooks.activated,
    platform: process.platform,
    now: Date.now,
    log,
  });

  // Notifications (issue #1590) belong to the activation and document that
  // showed them. The teardown hook also runs on quit; #1588 owns setLocked.
  const notifications = new Notifications({
    Notification,
    icon: join(ui, 'favicon-32.png'),
    window: () => live.window,
    current: () => {
      const activation = profiles.active;
      return activation === null ? null : { activation, gate: live.gate };
    },
  });
  // Media first: close all and refuse new ones, as the old renderer lives on
  // until its web contents are destroyed. The helper phase runs after that, so
  // it closes anything that slipped in and accepts notifications again.
  teardownHooks.media('notifications', () => {
    notifications.beginTeardown();
  });
  teardownHooks.helper('notifications', () => {
    notifications.endTeardown();
  });

  // Native voice (issue #1373): the one owner of the helper in this instance.
  // The helper is found only in the app's own resources directory, which is
  // Electron's, never an environment variable or an argument. Nothing here
  // starts voice: only the person's join and retry do (the IPC, issue #1374,
  // takes them only after a gesture). The
  // media hook leaves and stops the helper before identity changes.
  // The installed files replaced under this running app (issue #1600). The
  // stamp is resources/version, written by the build; it is read at start,
  // when a window gains focus and every ten minutes. Nothing restarts by
  // itself: the page's Restart button relaunches (a gesture-checked IPC), and
  // the relaunch goes through the quit below, so the helper is reaped first.
  // True once the app is quitting (set by before-quit below): a window or
  // renderer going away then is the quit, not a failed page.
  let ending = false;
  // Whether a call is running, said in the notice and the dialog; set once the
  // voice service exists.
  let callActive = (): boolean => false;
  // The keyring's Quit Conch uses the normal quit, which also bypasses close-to-tray.
  const quitForKeyring = quitter({
    quitting: () => quitting,
    quit: () => {
      app.quit();
    },
  });
  const installed = new Installed({
    read: () => readFile(join(process.resourcesPath, 'version'), 'utf8'),
    running: app.getVersion(),
    every: (fn, ms) => {
      const timer = setInterval(fn, ms);
      timer.unref();
      return () => {
        clearInterval(timer);
      };
    },
    relaunch: () => {
      // Never schedule a relaunch once a quit is under way.
      if (quitting) return;
      app.relaunch();
      app.quit();
    },
    ask: async (version) => {
      const options = {
        type: 'info' as const,
        message: updateDialogMessage(version),
        detail: updateDialogDetail(callActive()),
        buttons: [...updateDialogButtons],
        defaultId: 1,
        cancelId: 1,
        noLink: true,
      };
      const window = parent();
      const answer = await (window === null ? dialog.showMessageBox(options) : dialog.showMessageBox(window, options));
      return answer.response === 0;
    },
    log,
  });
  installed.subscribe((view) => {
    deliverUpdate({ contents: () => (live.owned() === null ? null : (live.window?.webContents ?? null)), gate: () => live.gate }, view);
  });
  app.on('browser-window-focus', () => {
    void installed.check();
  });
  // A page that starts after an update is measured; one that does not asks
  // for a restart in a native dialog, since it cannot show the notice itself.
  app.on('web-contents-created', (_event, contents) => {
    contents.on('did-finish-load', () => {
      installed.pageStarted();
    });
    contents.on('did-fail-load', (_e, code, _description, _url, isMainFrame) => {
      if (shouldAskAfterFailure({ kind: 'did-fail-load', code, isMainFrame, ending })) void installed.pageFailed();
    });
    contents.on('render-process-gone', (_e, details) => {
      if (shouldAskAfterFailure({ kind: 'render-process-gone', reason: details.reason, ending })) void installed.pageFailed();
    });
  });
  await installed.start();

  // The Linux screen share's sound (issue #1854): on by default on Linux
  // (issue #2554, Nick, 2026-12-05), read here once from main's own
  // environment. CONCH_LINUX_SHARE_AUDIO=0 is the opt-out: then channel voice
  // negotiation skips v3 and uses v5 or later for the microphone participant SID, and
  // share sound has no service, view or IPC handler. Neither the renderer nor
  // a profile can change the switch. On is
  // every application's sound except the call clients' and Conch's own
  // (issue #3184, linux-share-audio.md §19.13; it replaces #2557's one-app
  // default), whatever was picked: a window share carries other apps' sound
  // too. The person can narrow it to one application from the strip, and the
  // profile remembers that app for the next share until "All apps" widens it.
  const shareAudio = linuxShareAudioEnabled(process.env, process.platform);
  if (shareAudio) log('conch-desktop: the Linux screen share offers its sound (CONCH_LINUX_SHARE_AUDIO=0 turns it off)', { ring: true });
  // Set once Lifecycle exists (below); voice and the companion read it.
  let screenLocked: () => boolean = () => false;
  let unmuteBlocked: () => boolean = () => true;
  const hasMuteKey = process.platform === 'linux' || process.platform === 'win32';
  const oneShot = new OneShot({ resources: process.resourcesPath, env: process.env, log });
  // The computer's keys live in the data root's voice.toml (issue #2632).
  const adoptKeys = createKeysAdoption((from, current) => oneShot.adoptKeys(root, from, current));
  // That key's name, for the dock of every server (issue #2767).
  // Its reads have a runner of their own, so that none holds up a save.
  const keyReader = new OneShot({ resources: process.resourcesPath, env: process.env, log });
  const talkKey = new TalkKeyName(root, (dir) => keyReader.talkBinding(dir), log);
  const voice = new VoiceService({
    talkKey,
    locked: () => screenLocked() || (hasMuteKey && unmuteBlocked()),
    supervisor: new Supervisor({ resources: process.resourcesPath, env: process.env, log, shareAudio }),
    ...(hasMuteKey ? {
      muteKey: {
        blocked: () => unmuteBlocked(),
        snapshot: snapshotVoiceKeys,
        watch: (configDir: string, onPress: () => void) => watchMuteKey(process.resourcesPath, process.env, log, configDir, onPress),
      },
    } : {}),
    // The device list and the saves run the same trusted helper, with no token.
    oneShot,
    identity: async (current) => {
      const activation = profiles.active;
      const id = activation?.profileId ?? null;
      if (activation === null || id === null || !checked.ok) return null;
      const principal = store.get(id)?.principal ?? null;
      if (principal === null) return null;
      const canStart = () => current() && profiles.active === activation && !installed.updated();
      try {
        await files.ensureProfileDir(id);
      } catch {
        return null;
      }
      if (!canStart()) return null;
      await installed.check();
      if (!canStart()) return null;
      // Before anything reads or writes the computer's keys (every use of
      // them begins here): the active profile's first, then the others'.
      await adoptKeys([id, ...store.list().map((p) => p.id).filter((other) => other !== id)].map((p) => profileConfigDir(root, p)), canStart);
      if (!canStart()) return null;
      return createVoiceIdentity(activation, () => profiles.active === activation, {
        profileId: id,
        configDir: profileConfigDir(root, id),
        // The data root itself: private (prepareRoot), and already there.
        keysDir: root,
        principalId: principal.id,
      });
    },
    updated: () => installed.updated(),
    recheck: () => installed.check(),
    log,
  });
  if (checked.ok) void talkKey.refresh();
  callActive = () => voice.state().status === 'running';
  // Main's share sound, made below once the companion exists; the companion
  // tells it of every end of a share (its soundEnded).
  let sound: ShareSound | null = null;
  // The screen companion (issue #1579, D4-02 of #772): the one holder of the
  // p<id>.screen grant. Its media hook is registered before voice's, so a
  // switch, sign-out or quit tells the page and removes the companion while
  // the helper and the credential are still in force. A crash or a reload of
  // the owned window's page ends the document the grant was given to.
  const companion = new Companion({
    voice,
    locked: () => screenLocked(),
    client: () => activeClient,
    document: () => live.gate.generation,
    // Any end or stop clears the share allowance, held or not.
    ended: () => {
      share.clear();
    },
    tell: (document, event) => {
      const contents = live.owned() === null ? null : (live.window?.webContents ?? null);
      if (contents !== null && live.gate.shows(document)) contents.send(COMPANION_EVENTS, event);
    },
    // Asked again with every grant: a portal started since is found.
    share: async () => {
      const answer = await portal.probe();
      return answer === 'available' ? null : answer;
    },
    // The owned window's session is asked to close its connections when the
    // grant ends. That reaches idle and pending sockets only: a live
    // WebSocket survives closeAllConnections (S2 of #1621). What ends it is
    // conchd's DELETE; when that is not confirmed the document is reloaded.
    closeConnections: async () => {
      const w = live.window;
      if (w !== null && !w.isDestroyed()) await w.webContents.session.closeAllConnections();
    },
    contents: () => live.owned(),
    stopCapture: (contents, document) => {
      const w = live.window;
      if (w === null || w.isDestroyed() || !stillHeldBy({ contents: w.webContents, generation: live.gate.generation }, { contents, document })) return;
      w.webContents.send(COMPANION_STOP_CAPTURE);
    },
    // Only the contents and the document that held the grant (S2 of #1621): a
    // switch to another profile, or a new document, inside the removal's wait
    // is not reloaded.
    reload: (contents, document) => {
      const w = live.window;
      if (w === null || w.isDestroyed() || !stillHeldBy({ contents: w.webContents, generation: live.gate.generation }, { contents, document })) return;
      w.webContents.reload();
    },
    // The grant is issued: the share allowance's capture window starts here.
    granted: (contents, document) => {
      share.confirmGrant(contents, document);
    },
    // The id of the share's channel the sound learned from conchd, for the
    // companion's own DELETE after a rename (issue #1881). None with the
    // switch off.
    channelId: (held) => sound?.channelId(held) ?? null,
    // Every end and stop of a held share: the sound's helper stop, then its
    // consent's DELETE. Nothing with the switch off.
    soundEnded: (held, reason) => sound?.ended(held, reason) ?? Promise.resolve(),
    log,
  });
  const privateCalls = new PrivateCalls({
    voice,
    client: () => activeClient,
    confirmSwitch: async () => {
      const window = parent();
      if (window === null) return false;
      const answer = await dialog.showMessageBox(window, {
        type: 'question',
        title: 'Leave channel voice?',
        message: 'Leave channel voice and join the private call?',
        buttons: ['Leave and join', 'Stay in channel voice'],
        defaultId: 1,
        cancelId: 1,
      });
      return answer.response === 0;
    },
    endCompanion: () => companion.end('leave'),
  });
  const leaveVoice = () => privateCalls.leaveVoice();
  // Read-only: a display name only, never a credential or an id. Being in
  // voice counts whether or not the person talks; watching a stream does not.
  liveCall = () => liveCallName(voice.state(), companion.current()?.channel ?? null);
  liveOrigin = () => companion.liveOrigin();
  if (shareAudio) {
    const made = new ShareSound({
      voice,
      companion,
      // The choice is the active profile's own, kept by main; the page only
      // ever asks to change it, after a click.
      choice: () => profiles.shareSoundChoice(),
      setChoice: (choice) => profiles.setShareSoundChoice(choice),
      // The application the person last chose (#2557), by its key only.
      rememberedApp: () => profiles.shareSoundApp(),
      rememberApp: (key) => profiles.setShareSoundApp(key),
      forgetApp: () => profiles.clearShareSoundApp(),
      // The name this app's own audio streams carry, from the app's identity.
      applicationName: registeredApplicationName(app.name),
      log,
    });
    sound = made;
    // A granted capture is the share's, in the document the gate shows now;
    // the source's name no longer picks the sound (#3184), so it is not passed.
    captureGranted = () => {
      made.captureGranted(live.gate.generation);
    };
    voice.attachShareSound(made);
  }
  // End calls while the ending activation can still send their cleanup.
  teardownHooks.media('private calls', () => privateCalls.reset());
  teardownHooks.media(
    'share',
    shareTeardown({
      dropClient: () => {
        activeClient = null;
      },
      companion,
      ...(sound === null ? {} : { sound }),
    }),
  );
  app.on('render-process-gone', (_event, contents) => {
    if (contents === live.owned()) {
      void privateCalls.reset();
      void companion.end('crash');
    }
  });
  app.on('web-contents-created', (_event, contents) => {
    contents.on('did-start-navigation', (details) => {
      if (details.isMainFrame && !details.isSameDocument && contents === live.owned()) {
        void privateCalls.reset();
        void companion.end('reload');
      }
    });
  });
  teardownHooks.media('voice', () => voice.teardown());

  // Lock and suspend fail closed (issue #1588, D5-02): mute on lock, leave on
  // suspend, end the share, hide notification text. Linux observes the lock
  // through logind; Windows through powerMonitor (#1935). Where it cannot be, the
  // rules keep notification text hidden and mute voice on observation loss.
  //
  // The companion is the real one (issue #1579, above): lock ends a live share
  // with reason 'lock' and suspend with 'suspend'.
  // The notices about other servers (issue #3037) follow the same rules:
  // redacted with the message notifications, and closed at a lock from any
  // source (lifecycleNoticeHooks).
  const lockHooks = lifecycleNoticeHooks(notifications, () => serverNotices);
  const lifecycle = new Lifecycle({
    voice,
    leaveVoice,
    companion,
    notifications: lockHooks.notifications,
    lockChanged: lockHooks.lockChanged,
    log,
  });
  screenLocked = () => lifecycle.locked;
  unmuteBlocked = () => lifecycle.sleeping || lifecycle.lockObservation === 'unavailable';
  let watcher: LinuxLifecycle | WindowsLifecycle | null = null;
  if (process.platform === 'linux') {
    watcher = new LinuxLifecycle({ rules: lifecycle, powerMonitor, pid: process.pid, log });
    void watcher.start();
  } else if (process.platform === 'win32') {
    watcher = new WindowsLifecycle({ rules: lifecycle, powerMonitor });
    watcher.start();
  }
  // The rail's badges for servers not in force (issue #2727): polled in main,
  // members only, never while the machine sleeps or the screen is locked
  // (the lifecycle rules, and powerMonitor's own signals where they fire),
  // every 60 s while a Conch window is visible and every 5 min while not.
  const settingsNow = settings;
  const timer = (fn: () => void, ms: number): (() => void) => {
    const handle = setTimeout(fn, ms);
    handle.unref();
    return () => {
      clearTimeout(handle);
    };
  };
  const showWindow = (): void => {
    const window = live.window;
    if (window === null || window.isDestroyed()) return;
    if (window.isMinimized()) window.restore();
    window.show();
    window.focus();
  };
  // Notices about the servers not in force (issue #3037): made from the
  // poll's edges, titled with the profile's saved name (the fixed "Conch"
  // while the lifecycle rules redact) and saying only "New messages" or "N
  // decisions waiting". Closed and held back while the screen is locked (by
  // the rules' sources, or powerMonitor's own event on macOS) or the machine
  // asleep; the system's do-not-disturb (Focus Assist on Windows, the
  // notification server's own on Linux) applies at delivery, as Electron
  // offers no way to ask for it. A click (serverNoticeOpener) acts only on a
  // profile the poll may still ask about, then shows the window and switches
  // through the profiles service's own switch: one away from an operator's
  // window-only sign-in is refused there.
  const otherNotices = new ServerNotices({
    Notification,
    icon: join(ui, 'favicon-32.png'),
    enabled: () => settingsNow.current.checkOtherServers && settingsNow.current.notifyOtherServers,
    quiet: () => lifecycle.locked || lifecycle.sleeping,
    label: (id) => store.get(id)?.label ?? null,
    current: (id) => badges?.view(id)?.counts ?? null,
    open: serverNoticeOpener({
      profiles,
      showWindow,
      log,
      // The same words and buttons as the page's dialog (CallLeave).
      confirmLeave: async (id, where, sharing) => {
        const window = parent();
        if (window === null) return false;
        const answer = await dialog.showMessageBox(window, {
          type: 'question',
          title: callLeave.name,
          message: `Switch to ${store.get(id)?.label ?? 'that server'}?`,
          detail: callLeave.line(where, sharing),
          buttons: [callLeave.confirm, callLeave.stay],
          defaultId: 1,
          cancelId: 1,
        });
        return answer.response === 0;
      },
    }),
    now: Date.now,
    after: timer,
    // The rules told the message notifications before this existed.
    redacted: lifecycle.locked || lifecycle.lockObservation === 'unavailable',
  });
  otherNotices.setScreenLocked('rules', lifecycle.locked);
  serverNotices = otherNotices;
  const poller = new BadgePoller({
    targets: () => profiles.badgeTargets(),
    poll: (id, signal) => profiles.badgePoll(id, signal),
    enabled: () => settingsNow.current.checkOtherServers,
    visible: () => {
      const window = live.window;
      return window !== null && !window.isDestroyed() && window.isVisible() && !window.isMinimized();
    },
    paused: () => lifecycle.locked || lifecycle.sleeping,
    arrived: (id, edge) => {
      otherNotices.arrived(id, edge);
    },
    forgotten: (id) => {
      otherNotices.forget(id);
    },
    now: Date.now,
    random: Math.random,
    after: timer,
  });
  badges = poller;
  powerMonitor.on('suspend', () => {
    poller.suspend();
  });
  powerMonitor.on('resume', () => {
    poller.resume();
  });
  powerMonitor.on('lock-screen', () => {
    poller.lock();
    otherNotices.setScreenLocked('powerMonitor', true);
  });
  powerMonitor.on('unlock-screen', () => {
    poller.unlock();
    otherNotices.setScreenLocked('powerMonitor', false);
  });
  app.on('browser-window-focus', () => {
    poller.visibilityChanged();
  });
  // Every change of the helper's confirmed state goes to the owned window.
  voice.subscribe((view) => {
    privateCalls.helperState(view);
    deliverVoice({ contents: () => (live.owned() === null ? null : (live.window?.webContents ?? null)), gate: () => live.gate }, view);
  });

  // The one registry of IPC handlers, reading the newest activation's parts.
  // Nothing is registered before a window exists to be checked against.
  const current = <T>(part: T | null): T => {
    if (part === null) throw new Error('no activation');
    return part;
  };
  // Opening an invite link (issue #1591): parses in main, keeps the code
  // behind a handle, and switches only through the profiles service.
  const invites = new Invites({
    profiles,
    voiceRunning: () => {
      const { status } = voice.state();
      return status === 'starting' || status === 'running';
    },
    now: Date.now,
    log,
  });
  // A scheme link in any launch's arguments, this one's or a later one's, is
  // checked by the router and the page told; the page asks for the result
  // and shows the choice for a valid link or a message for a refusal. A link
  // arriving while a sign-in or switch is under way waits for the page.
  argvSink = (argv) => {
    if (invites.arrive(argv)) deliverInvite({ contents: () => (live.owned() === null ? null : (live.window?.webContents ?? null)), gate: () => live.gate });
  };
  for (const argv of [process.argv, ...earlyArgv]) argvSink(argv);
  earlyArgv.length = 0;
  // A newer desktop release on GitHub (issue #2905): its own credential-free
  // fetch of a fixed address, 30 s after start and every 6 h after, never a
  // download. The notice waits while a call or a screen share is on; main
  // opens only a page it built, after the person's click.
  const notice = new UpdateNotice({
    fetch: (url, init) => globalThis.fetch(url, init),
    running: app.getVersion(),
    enabled: () => settings.current.checkForUpdates,
    server: () => profiles.view().compat.server,
    busy: () => {
      const { status } = voice.state();
      return status === 'starting' || status === 'running' || companion.liveOrigin() !== null;
    },
    after: (fn, ms) => {
      const timer = setTimeout(fn, ms);
      timer.unref();
      return () => {
        clearTimeout(timer);
      };
    },
    random: Math.random,
    open: (url) => shell.openExternal(url),
    log,
  });
  releaseNotice = notice;
  notice.subscribe((view) => {
    deliverUpgrade({ contents: () => (live.owned() === null ? null : (live.window?.webContents ?? null)), gate: () => live.gate }, view);
  });
  voice.subscribe(() => {
    notice.refresh();
  });
  companion.onChange(() => {
    notice.refresh();
  });
  const ipc = new Ipc({
    owned: () => live.owned(),
    get gate() {
      return live.gate;
    },
    get service() {
      return current(live.service);
    },
    get feeds() {
      return current(live.feeds);
    },
    get files() {
      return current(live.files);
    },
    gestures,
    share,
    profiles,
    keyringQuit: () => {
      if (profiles.active?.token() === null && profiles.view().notice === 'restart-for-keyring') quitForKeyring();
    },
    voice,
    privateCalls,
    installed,
    upgrade: notice,
    invites,
    notifications,
    settings,
    integrations: {
      view: () =>
        integrationsView({
          settings: () => settingsService.view(),
          notificationSupported: () => notifications.supported(),
          lockObservation: () => lifecycle.lockObservation,
          lockTrying: () => watcher instanceof LinuxLifecycle && watcher.trying,
          share: () => portal.last(),
          storage: () => profiles.view().storage,
          voice: () => voice.state(),
        }),
    },
    diagnostics: new Diagnostics({
      ring,
      samples,
      versions,
      now: () => new Date(),
      chooseSavePath: async (suggested) => {
        const options = { title: 'Save diagnostics', defaultPath: suggested, properties: ['showOverwriteConfirmation' as const, 'createDirectory' as const] };
        const window = parent();
        const chosen = await (window === null ? dialog.showSaveDialog(options) : dialog.showSaveDialog(window, options));
        return chosen.canceled || chosen.filePath === '' ? null : chosen.filePath;
      },
      writeFile: saveChosenFile,
      downloadsDir: () => app.getPath('downloads'),
      join,
      isAbsolute,
      log,
    }),
    companion,
    ...(sound === null ? {} : { shareSound: sound }),
    now: Date.now,
    log,
  });
  ipc.register(ipcMain);
  ipc.registerNotificationSupport(ipcMain);

  // The tray (issue #1589, D5-03). Its Quit is app.quit(): the same
  // before-quit teardown as the window's own (the call ended, helper reaped
  // and the companion's DELETE sent by the media hooks).
  const settingsService = settings;
  const trayController = new TrayController({
    createTray: (icon) => new Tray(icon),
    buildMenu: (items) => Menu.buildFromTemplate([...items]),
    iconDir: join(appPath, 'build', 'icons', 'tray'),
    // The filled app icon is legible on both light and dark Windows taskbars.
    ...(process.platform === 'win32' ? { idleIcon: join(appPath, 'build', 'icons', '48.png') } : {}),
    voice,
    leaveVoice,
    sharing: () => companion.liveOrigin() !== null,
    endCompanion: () => companion.end('lock'),
    profile: () => {
      const id = profiles.active?.profileId ?? null;
      return id === null ? null : (store.get(id)?.label ?? null);
    },
    signInStatus: () => profiles.traySignInStatus(),
    show: () => {
      const window = live.window;
      if (window === null || window.isDestroyed()) return;
      if (window.isMinimized()) window.restore();
      window.show();
      window.focus();
    },
    hidden: () => live.window !== null && !live.window.isDestroyed() && !live.window.isVisible(),
    quit: () => {
      app.quit();
    },
    detect: () => trayHostPresent(runFile),
    revoke: () => {
      settingsService.revokeTrayConfirmation();
    },
    settings: () => settingsService.current,
    confirmed: () => settingsService.trayConfirmed,
    log,
  });
  tray = trayController;
  // Media ends for a switch or a sign-out: the menu shows nothing of the old
  // profile until it is rebuilt from the activation in force.
  teardownHooks.media('tray', () => {
    trayController.blank();
  });
  // The strip shows "Sharing your screen" as the companion starts and ends.
  companion.onChange(() => {
    trayController.refresh();
  });
  void trayController.sync().catch(() => {
    log('tray: could not start');
  });

  app.on('before-quit', (event) => {
    quitting = true;
    if (ending) return;
    ending = true;
    event.preventDefault();
    installed.stop();
    notice.stop();
    noticeHooks.quit();
    // Stop power listeners and, on Linux, the monitor child by its own handle.
    watcher?.stop();
    // Media stops before the process goes, and a sign-in kept nowhere is
    // revoked at its server, waited for one revoke bound at most (issue #3019).
    void profiles.close().finally(async () => {
      await maximized?.flush();
      await keyReader.cancel();
      app.quit();
    });
  });

  notice.start();
  await profiles.start();
  poller.start();
}
