// Main's one owner of voice (issue #1373, D3-2 of #771; linux-desktop.md §0
// D1-2, §4, §4.1, §5, §9; tui-voice.md §11, §15). Input: the person's intents
// (join, leave, retry, mute, deafen, devices, talk mode) and the identity of
// the activation in force. Output: one NativeVoiceView, every change sent to
// subscribers, drawn from the #948 supervisor's state and main's own memory
// of the destination, and nothing the renderer says.
// Owns the channel or call destination, the channel retry settings, and
// the single helper. PrivateCalls authorizes its call destinations from the
// person feed and coordinates native call teardown.
//
// What it keeps:
//   - the bearer is read from the activation at join time only, handed to
//     Supervisor.start and held nowhere here; the renderer never sees it;
//   - the 30 s missed-release ceiling (D3-1) is passed on every start, and so
//     is --share-audio-owner companion (#1581): the renderer's screen
//     companion plays watched shares' sound, never the helper;
//   - a join that a sign-out, switch or 401 overtakes is stopped and
//     reported nowhere;
//   - after the installed files were replaced (#1600) join and retry start no
//     helper and say so; a running helper is untouched until the person
//     restarts;
//   - teardown leaves and stops the helper within VoiceControlStopKillAfterMS;
//   - the logind watcher of #773 calls setMute and leave (decision D-1); while
//     the screen is locked, setMute(false) is refused (`locked`) and every
//     start is muted, so nothing transmits again until a deliberate unmute
//     after unlock (issue #1588).
import { GeometricSampler, type MainLog } from '../diagnostics.ts';
import { VOICE_CONTROL_STOP_KILL_AFTER_MS, type VoiceControlTalkMode } from '../../../web/src/schema/generated.ts';
import type {
  NativeVoiceDevicesResult,
  NativeVoiceHelper,
  NativeVoiceStatus,
  NativeVoiceView,
  ShareSoundView,
  VoiceCommandResult,
  VoiceDeviceKey,
  VoiceKeyAction,
  VoiceKeyDevicesResult,
  VoiceSaveResult,
  VoiceTalkModeResult,
  VoiceTalkBindingResult,
  VoiceTalkBindingRequest,
} from '../../../web/src/platform/desktop/bridge.ts';
import { windowsKey } from '../../../web/src/platform/desktop/windows-keys.ts';
import { devicePath, KEY_DEVICE_DISCLOSURE, listKeyDevices, type KeyDeviceDeps } from './keydevices.ts';
import { isPageSaveKey, keyCodeText, saveValueFits, type OneShot } from './oneshot.ts';
import type { CallQualityResult, CommandResult, HelperView, StartRequest, VoiceState } from './supervisor.ts';
import type { ShareTarget } from './protocol.ts';
import { fingerprint, type SavedTalkKey, type TalkKeyName } from './talk-key-name.ts';

// The longest a push-to-talk transmission may last without a release
// (decision D-3: not each open-mic opening). Nick set 30 s on 2026-10-28.
export const DESKTOP_MISSED_RELEASE_SECS = 30;

// The helper options every start carries (D3-1 / #1372).
export const CEILING_ARGS: readonly string[] = ['--transmit-ceiling-secs', String(DESKTOP_MISSED_RELEASE_SECS)];

// Who plays other participants' share audio (#934, #1581): the renderer's
// companion, p<id>.screen, does. Without this flag the helper would play it as
// well, and a watched share would be heard twice. The helper learns the
// companion's identity from its own session response; main passes nothing else.
export const SHARE_AUDIO_ARGS: readonly string[] = ['--share-audio-owner', 'companion'];

// Main alone owns mute (#1631). Disable the managed helper's mute key so
// a binding in voice.toml cannot bypass VoiceService.setMute while the screen
// is locked. The lock path and the desktop hotkey both use setMute. The TUI
// passes nothing and keeps its mute key.
export const MUTE_OWNER_ARGS: readonly string[] = ['--no-mute-key'];

// Echo cancellation is on for the desktop app (#186): on open speakers the
// microphone picks up the others' voices, and without it they hear
// themselves. The helper runs captured audio through the SDK's echo canceller,
// with what it plays as the reference, before the transmit gate, which still
// decides what is sent. `audio.echo_cancellation = false` in voice.toml turns
// it off; the TUI and `join` pass nothing and keep it off unless the file says.
export const ECHO_ARGS: readonly string[] = ['--echo-cancellation-default'];

// Every option a start carries, the ceiling last.
export const HELPER_ARGS: readonly string[] = [...SHARE_AUDIO_ARGS, ...MUTE_OWNER_ARGS, ...ECHO_ARGS, ...CEILING_ARGS];

// The keys are the computer's (issue #2632): each start names the directory
// whose voice.toml holds the session's snapshot of `[keys]`.
// The helper reads the snapshot in place of the profile's own bindings. A
// profile with no voice.toml of its own, a server just added, has the talk
// key all the same. The TUI and `join` pass nothing and read their own.
export const KEYS_DIR_ARGS: readonly string[] = ['--keys-dir'];

// The part of the Supervisor this service uses; a test stands in for it.
export interface VoiceSupervisor {
  readonly state: VoiceState;
  subscribe(listener: (s: VoiceState) => void): () => void;
  start(req: StartRequest): Promise<VoiceState>;
  stop(): Promise<void>;
  setMute(muted: boolean): Promise<CommandResult>;
  setDeafen(deafened: boolean): Promise<CommandResult>;
  setDevices(devices: { readonly input?: string; readonly output?: string }): Promise<CommandResult>;
  setTalkMode(mode: VoiceControlTalkMode): Promise<CommandResult>;
  // v3's (issue #1854), used by main's share sound alone. A supervisor without
  // them (a test's) has no share-sound route: every call is unsupported.
  setShareAudio?(want: { readonly capturing: false } | { readonly capturing: true; readonly applicationName: string; readonly target: ShareTarget }): Promise<CommandResult>;
  setShareAudioMute?(muted: boolean): Promise<CommandResult>;
  // How loud each person is played, in percent, for this helper and every
  // later one (issue #3576).
  setVolumes?(volumes: ReadonlyMap<number, number>): void;
  // Each other person's call quality, asked once (issue #2826).
  callQuality?(): Promise<CallQualityResult>;
}

// What the voice view takes from main's share sound (issue #1854;
// voice/share-audio.ts): its part of the view, and the order to end the sound
// at a leave, which must come before the helper's leave is written (a helper
// that is leaving takes no command).
export interface ShareSoundSource {
  view(): ShareSoundView | undefined;
  allowsStreams(): boolean;
  leaving(): Promise<void>;
}

// The activation in force, as voice needs it. Everything but the credential
// is main's own: never a renderer value.
export interface VoiceIdentity {
  // Names conch/<profile-id> in the runtime directory.
  readonly profileId: string;
  // The profile's own directory (CONCH_CONFIG_DIR): its voice.toml (the
  // devices and the talk mode) never crosses accounts.
  readonly configDir: string;
  // The computer's key directory (issue #2632): the one voice.toml whose
  // [keys] every voice session snapshots and every key save writes.
  // The keys belong to the keyboard, not to a server, so a
  // profile added later has them from its first join.
  readonly keysDir: string;
  // The verified principal the profile is bound to.
  readonly principalId: number;
  // The credential and the canonical origin, read at join time only.
  credential(): { readonly origin: string; readonly token: string } | null;
  // Whether this identity is still the one in force.
  current(): boolean;
}

export interface VoiceServiceDeps {
  readonly supervisor: VoiceSupervisor;
  // The helper's one-shot runs: the device list and a save (issue #1378).
  readonly oneShot: Pick<OneShot, 'devices' | 'save' | 'saveMuteBinding' | 'saveTalkBinding' | 'cancel'>;
  // The identity in force, or null (no profile, signed out, no private data
  // directory).
  readonly identity: (current: () => boolean) => Promise<VoiceIdentity | null>;
  readonly log: MainLog;
  // The talk key's name, one for the computer (issue #2767). Absent means the
  // view never names it.
  readonly talkKey?: Pick<TalkKeyName, 'of' | 'saved' | 'refresh' | 'onAnswer'>;
  // Test seams for the key-device listing (issue #1381).
  readonly keyDevices?: KeyDeviceDeps;
  readonly platform?: NodeJS.Platform;
  // Whether the installed files were replaced under this running app (issue
  // #1600): a new helper is then not started from them. Absent means never.
  readonly updated?: () => boolean;
  // Reads the installed stamp again before a helper is started, so an update
  // that landed since the last focus or tick is seen (issue #1600).
  readonly recheck?: () => Promise<void>;
  // How long teardown waits for the stop; the contract's kill bound.
  readonly stopBoundMs?: number;
  // Whether the screen is locked (Lifecycle.locked, issue #1588). While it
  // is, nothing unmutes and any join or retry starts muted. Required: a
  // caller that leaves it out would fail open (tests pass `() => false`).
  readonly locked: () => boolean;
  readonly muteKey?: {
    // Suspend or unavailable lock observation permits only muting by key.
    readonly blocked: () => boolean;
    readonly snapshot: (keysDir: string) => { readonly dir: string; readonly release: () => void };
    readonly watch: (configDir: string, onPress: () => void) => () => void;
  };
}

type CallJoin = { readonly call: string; muted: boolean; deafened: boolean };
type Destination = JoinRequest | CallJoin;

interface CallSwitch {
  readonly confirm: () => Promise<boolean>;
  readonly prepare?: () => Promise<boolean>;
  readonly current?: () => boolean;
  readonly endCompanion?: () => Promise<unknown>;
}

export interface JoinRequest {
  readonly channel: string;
  readonly muted: boolean;
  readonly deafened: boolean;
}

// The supervisor's failures and losses a new attempt could fix (tui-voice.md
// §15): everything not here, and every EndpointRefusal, is not retryable.
// attach-* are the hello timeout's kin; events-ended is a lost helper.
const RETRYABLE_PROBLEMS: ReadonlySet<string> = new Set([
  'hello-timeout',
  'ack-timeout',
  'malformed',
  'exited',
  'events-ended',
  'write-failed',
  'spawn-failed',
  'busy',
  'attach-timeout',
  'attach-refused',
  'attach-too-long',
  'attach-second-connection',
  'attach-ended',
]);

// The reasons a helper that ended on its own gives which a new attempt could
// fix (§15's list, and the connection reasons a person would just retry).
// voice_removed (issue #1457) is not one: a moderator put the person out, and
// going back is theirs to choose with Join, which the ended view leaves on.
const RETRYABLE_REASONS: ReadonlySet<string> = new Set([
  'duplicate_identity',
  'server_unreachable',
  'voice_unavailable',
  'audio_unavailable',
  'start_timeout',
  'internal_error',
  'protocol_error',
  'connect_failed',
  'connection_lost',
  'reconnect_timed_out',
]);

const NOT_SIGNED_IN = 'not-signed-in';

// The problem a join or retry is refused with after the install was replaced
// (the page words it: "Restart Conch to finish the update").
export const UPDATE_PENDING = 'update-pending';

function callStartFlag(pending: boolean | undefined, reported: boolean | undefined, saved: boolean | undefined): boolean {
  return pending ?? reported ?? saved ?? false;
}

function helperOf(h: HelperView): NativeVoiceHelper {
  const audio = h.shareAudio;
  return {
    version: h.version,
    phase: h.phase,
    ...(h.participantSid === undefined ? {} : { participantSid: h.participantSid }),
    ...(h.reason === undefined ? {} : { reason: h.reason }),
    ...(h.retryInMs === undefined ? {} : { retryInMs: h.retryInMs }),
    capture: h.capture,
    ...(h.playback === undefined ? {} : { playback: h.playback }),
    transmitting: h.transmitting,
    muted: h.muted,
    deafened: h.deafened,
    blocked: [...h.blocked],
    ...(h.talkMode === undefined ? {} : { talkMode: h.talkMode }),
    ptt: h.ptt,
    ...(h.pttProblem === undefined ? {} : { pttProblem: h.pttProblem }),
    ...(audio === undefined ? {} : { shareAudio: {
      state: audio.state,
      muted: audio.muted,
      sources: audio.sources,
      ...(audio.problem === undefined ? {} : { problem: audio.problem }),
      // What the sound is and what plays (v5, issue #2557): the strip's words
      // and its chooser. Display names only, checked at the helper boundary.
      ...(audio.selection === undefined ? {} : { selection: audio.selection }),
      ...(audio.app === undefined ? {} : { app: audio.app }),
      ...(audio.apps === undefined ? {} : { apps: [...audio.apps] }),
    } }),
  };
}

export class VoiceService {
  private readonly oneShotRefusals = new GeometricSampler<typeof UPDATE_PENDING>();
  private channel: string | null = null;
  private call: string | null = null;
  private switchingCall: { readonly request: CallJoin; cancelled: boolean } | null = null;
  private last: JoinRequest | null = null;
  private lastGeneration = 0;
  private joining = false;
  // The join in progress, so that a leave can wait for it to be stopped.
  private inflight: Promise<NativeVoiceView> | null = null;
  // Counts leaves and teardowns: a join begun before one is overtaken by it.
  private epoch = 0;
  // Whether the supervisor holds volumes of the person's (issue #3576).
  private volumesSet = false;
  // Counts teardowns alone: a one-shot begun before one is overtaken by it
  // (a leave of the channel does not touch the person's device list).
  private teardowns = 0;
  // The identity the current join began under; its current() fences what the
  // supervisor reports.
  private active: VoiceIdentity | null = null;
  // Set when the service itself decides what the view is (no identity).
  private override: NativeVoiceView | null = null;
  private readonly listeners = new Set<(view: NativeVoiceView) => void>();
  private readonly bound: number;
  private unsubscribe: (() => void) | null = null;
  // The names of the last key-device listing, by the opaque id it gave each:
  // an id means nothing in any other listing. Replaced by every listing and
  // dropped at teardown.
  private listing = new Map<string, string>();
  private bindingSave = false;
  private talkModeSave = false;
  // Presses can arrive before the helper reports the effect of the previous
  // command. Toggle and call switch decisions use pending intents; the view
  // stays confirmed.
  private pendingMute: { readonly muted: boolean } | undefined;
  private pendingDeafen: { readonly deafened: boolean } | undefined;
  private stopMuteKey: (() => void) | undefined;
  // Successful app saves since the Linux channel session took its snapshot.
  private savedSessionBindings: Set<VoiceKeyAction> | undefined;
  // The running session's keys, as its snapshot pinned them, and their talk
  // key's name once known: a later save names the next session's key only.
  private sessionKeys: { readonly print: string; label: string | undefined } | undefined;
  // What the last view sent said of the saved talk key.
  private toldTalkKey: SavedTalkKey = {};
  // Set when main muted the person at a screen lock (issue #1588): the view
  // says so until they unmute or leave.
  private lockMuted = false;
  // Main's share sound (issue #1854), attached only with the Linux switch on.
  // With none, the view carries nothing of it and a leave orders nothing.
  private sound: ShareSoundSource | null = null;

  constructor(private readonly deps: VoiceServiceDeps) {
    this.bound = deps.stopBoundMs ?? VOICE_CONTROL_STOP_KILL_AFTER_MS;
    this.unsubscribe = deps.supervisor.subscribe((s) => {
      this.onSupervisor(s);
    });
    deps.talkKey?.onAnswer(() => {
      if (this.active === null || this.active.current()) this.emit(this.state());
    });
  }

  // close detaches from the supervisor; the service reports nothing after.
  close(): void {
    this.endMuteKeyWatch();
    this.savedSessionBindings = undefined;
    this.unsubscribe?.();
    this.unsubscribe = null;
    this.listeners.clear();
  }

  // state is the view now.
  state(): NativeVoiceView {
    return this.withSound(this.plain());
  }

  // plain is the view without main's share sound: the helper's and the
  // voice service's own. The share sound reads this one (state() asks it for
  // its part, so it must not ask state()).
  plain(): NativeVoiceView {
    // A join that sign-out, a switch or a 401 has overtaken shows nothing:
    // not its channel, not its helper.
    if (this.active !== null && !this.active.current()) return { status: 'idle', generation: this.lastGeneration, channel: null, retryable: false };
    return this.withLockNote(this.override === null ? this.view(this.deps.supervisor.state) : this.withTalkKey(this.override));
  }

  // attachShareSound makes main's share sound part of the view (issue #1854).
  // Called once at startup, and only with the Linux switch on.
  attachShareSound(source: ShareSoundSource): void {
    this.sound = source;
  }

  // shareSoundChanged sends the view again after main's share sound changed
  // its part of it (the choice, a reason).
  shareSoundChanged(): void {
    if (this.sound === null || (this.active !== null && !this.active.current())) return;
    this.emit(this.state());
  }

  // setShareAudio and setShareAudioMute are the helper's v3-and-later commands.
  // They are main's share sound's alone: no IPC function reaches them, so no
  // page names the scope or the mute, and an application only as main checked
  // it against the helper's own list (share-audio.ts, issue #2557).
  setShareAudio(want: { readonly capturing: false } | { readonly capturing: true; readonly applicationName: string; readonly target: ShareTarget }): Promise<CommandResult> {
    return this.deps.supervisor.setShareAudio?.(want) ?? Promise.resolve({ ok: false, error: 'unsupported' });
  }

  setShareAudioMute(muted: boolean): Promise<CommandResult> {
    return this.deps.supervisor.setShareAudioMute?.(muted) ?? Promise.resolve({ ok: false, error: 'unsupported' });
  }

  // Add the saved choice and, for the current pick, the helper's diagnostics.
  private withSound(view: NativeVoiceView, state = this.deps.supervisor.state): NativeVoiceView {
    const sound = this.sound;
    if (sound === null) return view;
    const shareSound = sound.view();
    const result = shareSound === undefined ? view : { ...view, shareSound };
    const { helper } = view;
    if (view.status !== 'running' || state.status !== 'running' || helper?.shareAudio?.state !== 'on' || !sound.allowsStreams()) return result;
    const streams = state.helper.shareAudio?.streams;
    if (!streams?.length) return result;
    return { ...result, helper: { ...helper, shareAudio: { ...helper.shareAudio, streams } } };
  }

  // setLockMuted records (or clears) that main muted the person at a lock,
  // and tells the page.
  setLockMuted(on: boolean): void {
    if (this.lockMuted === on) return;
    this.lockMuted = on;
    this.emit(this.state());
  }

  // The note rides on a running view only, and only while still muted.
  private withLockNote(view: NativeVoiceView): NativeVoiceView {
    if (!this.lockMuted) return view;
    return view.status === 'running' && view.helper?.muted === true ? { ...view, mutedByLock: true } : view;
  }

  subscribe(listener: (view: NativeVoiceView) => void): () => void {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  private endMuteKeyWatch(): void {
    this.stopMuteKey?.();
    this.stopMuteKey = undefined;
  }

  private startMuteKeyWatch(configDir: string, epoch: number, generation: number, release?: () => void): void {
    const muteKey = this.deps.muteKey;
    if (muteKey === undefined) return;
    this.endMuteKeyWatch();
    const stop = muteKey.watch(configDir, () => {
      if (epoch !== this.epoch || this.stopMuteKey === undefined) return;
      const view = this.plain();
      if (view.status !== 'running' || view.helper === undefined || view.generation !== generation) return;
      const muted = this.pendingMute?.muted ?? view.helper.muted;
      void this.applyMute(!muted, true).catch(() => { this.deps.log('voice: the mute key command failed', { ring: true }); });
    });
    this.stopMuteKey = () => {
      try {
        stop();
      } finally {
        release?.();
      }
    };
  }

  private onSupervisor(s: VoiceState): void {
    if (s.status !== 'running') this.endMuteKeyWatch();
    if (s.status !== 'running' && s.status !== 'starting') {
      this.savedSessionBindings = undefined;
      this.pendingMute = undefined;
      this.pendingDeafen = undefined;
    }
    // A join that sign-out, a switch or a 401 has overtaken reports nothing.
    if (this.active !== null && !this.active.current()) return;
    this.override = null;
    // The note ends with the mute or the session.
    if (this.lockMuted && (s.status !== 'running' || !s.helper.muted)) this.lockMuted = false;
    this.emit(this.withSound(this.withLockNote(this.view(s)), s));
  }

  private emit(view: NativeVoiceView): void {
    this.toldTalkKey = view.talkKey ?? {};
    for (const l of [...this.listeners]) {
      try {
        l(view);
      } catch {
        // A listener's failure is its own.
      }
    }
  }

  // withTalkKey says what main knows of the computer's talk key.
  private withTalkKey(view: NativeVoiceView): NativeVoiceView {
    const names = this.deps.talkKey;
    if (names === undefined) return view;
    const saved = names.saved();
    const keys = view.status === 'running' ? this.sessionKeys : undefined;
    // Asked again until known: the helper may answer after the join.
    if (keys !== undefined) keys.label ??= names.of(keys.print);
    const talkKey = { ...saved, ...(keys?.label === undefined ? {} : { session: keys.label }) };
    return Object.keys(talkKey).length === 0 ? view : { ...view, talkKey };
  }

  private view(s: VoiceState): NativeVoiceView {
    return this.withTalkKey(this.helperView(s));
  }

  private helperView(s: VoiceState): NativeVoiceView {
    if ('generation' in s) this.lastGeneration = s.generation;
    const status: NativeVoiceStatus = s.status;
    const destination = this.call === null ? { channel: this.channel } : { channel: null, call: this.call };
    switch (s.status) {
      case 'idle':
        return { status, generation: this.lastGeneration, channel: null, retryable: false };
      case 'unavailable':
        return { status, generation: this.lastGeneration, channel: null, problem: s.reason, retryable: false, ...(s.cause === undefined ? {} : { cause: s.cause }) };
      case 'starting':
      case 'stopping':
        return { status, generation: s.generation, ...destination, retryable: false };
      case 'running': {
        const keys = this.savedSessionBindings;
        return {
          status, generation: s.generation, ...destination, retryable: false, helper: helperOf(s.helper),
          ...(s.detail === undefined ? {} : { detail: s.detail }),
          ...(keys === undefined ? {} : { keyBindings: { pending: [...keys] } }),
        };
      }
      case 'ended': {
        const reason = s.helper.reason;
        const retryable = this.call === null && reason !== undefined && RETRYABLE_REASONS.has(reason);
        return { status, generation: s.generation, ...destination, ...(reason === undefined ? {} : { problem: reason }), retryable, helper: helperOf(s.helper), ...(s.detail === undefined ? {} : { detail: s.detail }) };
      }
      case 'failed':
      case 'lost':
        return { status, generation: s.generation, ...destination, problem: s.reason, retryable: this.call === null && RETRYABLE_PROBLEMS.has(s.reason) };
    }
  }

  private running(): boolean {
    const st = this.deps.supervisor.state.status;
    return this.joining || st === 'starting' || st === 'running' || st === 'stopping';
  }

  // join starts channel voice. A live helper keeps its destination.
  async join(req: JoinRequest): Promise<NativeVoiceView> {
    return this.begin(req);
  }

  // Hold the voice destination across the prompt and the server's acceptance.
  // Releasing the gesture resolves prepare with false and frees the reservation
  // without starting a call helper.
  async joinCall(call: string, { confirm, prepare, current = () => true, endCompanion }: CallSwitch): Promise<boolean> {
    if (this.switchingCall !== null || this.call !== null && this.running()) return false;
    const request: CallJoin = { call, muted: false, deafened: false };
    const attempt = { request, cancelled: false };
    this.switchingCall = attempt;
    let epoch = this.epoch;
    const allowed = () => !attempt.cancelled && epoch === this.epoch && current();
    try {
      if (this.running()) {
        if (this.channel === null || !await confirm() || !allowed()) return false;
        // Read after the prompt so pending commands take precedence over the
        // channel helper's report. Use saved flags when there is no report.
        const { helper } = this.state();
        request.muted = this.deps.locked() || callStartFlag(this.pendingMute?.muted, helper?.muted, this.last?.muted);
        request.deafened = callStartFlag(this.pendingDeafen?.deafened, helper?.deafened, this.last?.deafened);
        const ending = endCompanion?.();
        const leaving = this.leave();
        epoch++;
        await Promise.all([ending, leaving]);
        if (this.running() || !allowed()) return false;
      }
      if (!allowed() || (prepare !== undefined && !await prepare()) || !allowed()) return false;
      const result = await this.begin(request, allowed);
      return allowed() && result.call === call && (result.status === 'running' || result.status === 'starting');
    } finally {
      this.switchingCall = null;
    }
  }

  async leaveCall(call: string): Promise<void> {
    if (this.switchingCall?.request.call === call) this.switchingCall.cancelled = true;
    if (this.call === call) await this.leave();
  }

  // retry is a new join of the last destination, with the mute and deafen the
  // person last set, offered only for a retryable failure.
  async retry(): Promise<NativeVoiceView> {
    const now = this.state();
    if (this.last === null || !now.retryable || this.running()) {
      this.deps.log('voice: retry refused');
      return now;
    }
    return this.begin(this.last);
  }

  // Rejoin the channel that requested the new keys. A newer session, a
  // profile switch or a leave during the stop cancels the rejoin.
  async rejoin(generation: number, current: () => boolean, endCompanion: () => Promise<unknown>): Promise<NativeVoiceView> {
    const now = this.state();
    if (!current() || this.joining || this.switchingCall !== null || now.status !== 'running' ||
        now.generation !== generation || now.channel === null || !now.keyBindings?.pending.length) return now;
    const request = {
      channel: now.channel,
      muted: callStartFlag(this.pendingMute?.muted, now.helper?.muted, this.last?.muted),
      deafened: callStartFlag(this.pendingDeafen?.deafened, now.helper?.deafened, this.last?.deafened),
    };
    const epoch = this.epoch + 1;
    const ending = endCompanion();
    await Promise.all([this.leave(), ending]);
    const allowed = () => epoch === this.epoch && current() && this.switchingCall === null;
    return allowed() ? this.begin(request, allowed) : this.state();
  }

  // replaced reads the stamp again and says whether the installed files were
  // replaced. A failed read changes nothing (the watcher logs it).
  private async replaced(): Promise<boolean> {
    try {
      await this.deps.recheck?.();
    } catch {
      // The last answer stands.
    }
    return this.deps.updated?.() === true;
  }

  private async begin(req: Destination, allowed?: () => boolean): Promise<NativeVoiceView> {
    // The read is first, so the busy check and the start below stay together
    // with no wait between them.
    const epoch = this.epoch;
    const replaced = await this.replaced();
    if (epoch !== this.epoch) return this.state();
    if (this.running() || (allowed === undefined ? this.switchingCall !== null : !allowed())) {
      this.deps.log('voice: join refused: busy');
      return { ...this.state(), problem: 'busy' };
    }
    if (replaced) return this.updatePending();
    const p = this.run(req, allowed);
    this.inflight = p;
    try {
      return await p;
    } finally {
      if (this.inflight === p) this.inflight = null;
    }
  }

  private async run(req: Destination, allowed?: () => boolean): Promise<NativeVoiceView> {
    this.joining = true;
    this.savedSessionBindings = undefined;
    this.sessionKeys = undefined;
    const epoch = this.epoch;
    const current = () => epoch === this.epoch && allowed?.() !== false;
    let releaseSnapshot: (() => void) | undefined;
    try {
      const identity = await this.deps.identity(current);
      const credential = identity?.credential() ?? null;
      if (allowed?.() === false) return this.state();
      if (this.deps.updated?.()) return this.updatePending();
      if (identity === null || credential === null || epoch !== this.epoch) return this.noIdentity();
      this.active = identity;
      this.override = null;
      const destination = 'call' in req ? { call: req.call } : { channel: req.channel };
      this.channel = 'channel' in req ? req.channel : null;
      this.call = 'call' in req ? req.call : null;
      this.last = 'channel' in req ? { ...req, muted: req.muted || this.deps.locked() } : null;
      let result: VoiceState;
      // A join or retry begun, or still waiting for its identity, when the
      // screen locks starts muted; read now, after the awaits.
      const muted = req.muted || this.deps.locked();
      let keysDir = identity.keysDir;
      // The join does not wait for the key's name.
      void this.deps.talkKey?.refresh();
      try {
        const snapshot = this.deps.muteKey?.snapshot(keysDir);
        if (snapshot !== undefined) {
          keysDir = snapshot.dir;
          if (this.deps.talkKey !== undefined) {
            const print = fingerprint(keysDir);
            this.sessionKeys = { print, label: this.deps.talkKey.of(print) };
          }
          releaseSnapshot = () => {
            try {
              snapshot.release();
            } catch {
              this.deps.log('voice: the session keys snapshot could not be removed', { ring: true });
            }
          };
          if ((this.deps.platform ?? process.platform) === 'linux' && 'channel' in req) {
            this.savedSessionBindings = new Set();
          }
        }
      } catch {
        this.deps.log('voice: the session keys snapshot could not be created, using shared keys directly', { ring: true });
      }
      try {
        // The token is read here, handed on, and not kept.
        result = await this.deps.supervisor.start({
          profileId: identity.profileId,
          configDir: identity.configDir,
          token: credential.token,
          server: credential.origin,
          ...destination,
          principalId: identity.principalId,
          muted,
          deafened: req.deafened,
          extraArgs: [...KEYS_DIR_ARGS, keysDir, ...HELPER_ARGS],
        });
      } catch {
        this.deps.log('voice: the start failed unexpectedly', { ring: true });
        result = { status: 'failed', generation: this.lastGeneration, reason: 'spawn-failed' };
      }
      if (!identity.current() || epoch !== this.epoch || allowed?.() === false) {
        // Overtaken: stop that helper and report nothing for it.
        await this.stopBounded();
        this.channel = null;
        this.call = null;
        this.active = null;
        return { status: 'idle', generation: this.lastGeneration, channel: null, retryable: false };
      }
      this.active = null;
      if (result.status === 'running' && this.deps.supervisor.state.status === 'running' && !this.deps.updated?.()) {
        this.startMuteKeyWatch(keysDir, epoch, result.generation, releaseSnapshot);
        releaseSnapshot = undefined;
      }
      if (result.status === 'unavailable' || result.status === 'idle') {
        this.channel = null;
        this.call = null;
      }
      return this.view(result);
    } finally {
      if (releaseSnapshot !== undefined) this.savedSessionBindings = undefined;
      releaseSnapshot?.();
      this.joining = false;
    }
  }

  // The install was replaced: no new helper is started from its files. A
  // helper already running is not touched (this is reached only when none is),
  // and leave still works.
  private updatePending(): NativeVoiceView {
    this.deps.log('voice: start refused: the installed files were replaced; restart to finish the update', { ring: true });
    const view: NativeVoiceView = { status: 'unavailable', generation: this.lastGeneration, channel: null, problem: UPDATE_PENDING, retryable: false };
    this.override = view;
    const named = this.withTalkKey(view);
    this.emit(named);
    return named;
  }

  private noIdentity(): NativeVoiceView {
    const view: NativeVoiceView = { status: 'unavailable', generation: this.lastGeneration, channel: null, problem: NOT_SIGNED_IN, retryable: false };
    this.override = view;
    const named = this.withTalkKey(view);
    this.emit(named);
    return named;
  }

  // leave ends voice: leave, close, reap. Safe with nothing running. #773's
  // logind watcher calls it too.
  async leave(): Promise<NativeVoiceView> {
    this.epoch++;
    this.endMuteKeyWatch();
    this.savedSessionBindings = undefined;
    this.pendingMute = undefined;
    this.pendingDeafen = undefined;
    this.lockMuted = false;
    // The share's sound ends first: its stop is written before the helper's
    // leave (a helper that is leaving takes no command), and the withdrawal
    // follows it. Begun here, synchronously, so no end of voice (a leave, a
    // suspend, a teardown) writes the leave ahead of the stop.
    const soundEnded = this.sound?.leaving().catch(() => undefined);
    await this.stopBounded(true);
    await soundEnded;
    this.channel = null;
    this.call = null;
    this.override = null;
    // Nothing left to retry: a later lost or ended state must not rejoin the
    // channel left (security review of #1374).
    this.last = null;
    return this.state();
  }

  // setVolumes is how loud the person hears everyone, as their page has it
  // (issue #3576): all of them at once, held for a retry and for the next
  // join. The page sends it before it asks for a join, so a helper is never
  // started without it. Nothing of it is logged.
  setVolumes(volumes: ReadonlyMap<number, number>): void {
    this.volumesSet = volumes.size > 0;
    this.deps.supervisor.setVolumes?.(volumes);
  }

  // callQuality is each other person's call quality now (issue #2826), for the
  // open Voice diagnostics: the page asks every two seconds while they are
  // open, and nothing here asks by itself. An answer that a leave, a switch or
  // a new session overtook is nobody's.
  async callQuality(): Promise<CallQualityResult> {
    const epoch = this.epoch;
    const answer = await (this.deps.supervisor.callQuality?.() ?? Promise.resolve({ ok: false as const, error: 'unsupported' as const }));
    return epoch === this.epoch ? answer : { ok: false, error: 'not-running' };
  }

  // teardown is the media hook of a switch, sign-out or quit: leave and
  // stop, resolving within the contract's kill bound.
  teardown(): Promise<void> {
    // A one-shot run belongs to the profile it began under: it is killed and
    // reaped with the helper, and one still waiting for its identity is
    // overtaken (issue #1378).
    this.teardowns++;
    this.listing = new Map();
    const teardowns = this.teardowns;
    return Promise.all([this.leave(), this.deps.oneShot.cancel()]).then(() => {
      // The volumes are the person's who is leaving: dropped once nothing
      // plays, so nobody muted is heard at the end. A page that came meanwhile
      // sends its own.
      if (this.volumesSet && teardowns === this.teardowns) this.setVolumes(new Map());
    });
  }

  // devices lists the microphones and speakers (`conch-voice devices --json`),
  // for the profile in force. It starts no voice and reads no login.
  async devices(): Promise<NativeVoiceDevicesResult> {
    // begun is taken before the stamp is read, so a teardown during the read
    // overtakes this run as it would one waiting for its identity.
    const begun = this.teardowns;
    if (await this.oneShotRefused()) return { ok: false, error: UPDATE_PENDING };
    const identity = await this.deps.identity(() => begun === this.teardowns);
    if (identity === null || begun !== this.teardowns) return { ok: false, error: NOT_SIGNED_IN };
    // The page lists the devices as it opens Voice options, which show the
    // name: a key changed outside the app meanwhile takes its name away, and
    // the helper is asked for the new one.
    const saved = this.deps.talkKey?.saved();
    if (saved?.saved !== this.toldTalkKey.saved || saved?.state !== this.toldTalkKey.state) this.emit(this.state());
    void this.deps.talkKey?.refresh();
    return this.deps.oneShot.devices(identity.configDir);
  }

  // oneShotRefused: a one-shot run starts the helper from the installed files
  // too, so after a replacement it is refused with the join's reason.
  private async oneShotRefused(): Promise<boolean> {
    if (!(await this.replaced())) return false;
    if (this.oneShotRefusals.sample(UPDATE_PENDING)) {
      this.deps.log('voice: one-shot run refused: the installed files were replaced; restart to finish the update', { ring: true });
    } else {
      this.deps.log('voice: one-shot run refused: the installed files were replaced; restart to finish the update');
    }
    return true;
  }

  // saveDevice runs `config set` for the profile in force. The key and value
  // are checked again here, whatever the caller.
  async saveDevice(request: { readonly key: VoiceDeviceKey; readonly value: string }): Promise<VoiceSaveResult> {
    // The key device and bindings are saved by saveTalkBinding alone.
    if (!isPageSaveKey(request.key) || !saveValueFits(request.key, request.value)) return { ok: false, error: 'invalid' };
    const begun = this.teardowns;
    if (await this.oneShotRefused()) return { ok: false, error: UPDATE_PENDING };
    const identity = await this.deps.identity(() => begun === this.teardowns);
    if (identity === null || begun !== this.teardowns) return { ok: false, error: NOT_SIGNED_IN };
    return this.deps.oneShot.save(identity.configDir, request.key, request.value);
  }

  // keyDevices lists the devices a talk key could be bound on, by name from
  // /dev/input/by-id, opening none (issue #1381). It needs no login and
  // starts no helper. On Windows it selects the device-free configuration UI.
  // xwayland says whether the helper can read the keys through XWayland, so a
  // device this user cannot read may still be saved (issue #2657).
  // The ids it gives on Linux are good for the next saveTalkBinding
  // until the next listing.
  async keyDevices(): Promise<VoiceKeyDevicesResult> {
    if ((this.deps.platform ?? process.platform) === 'win32') {
      return { ok: true, platform: 'win32', devices: [], disclosure: [] };
    }
    const begun = this.teardowns;
    try {
      // DISPLAY reaches the helper (spawn.ts PASSED_THROUGH); only Linux reads keys through XWayland.
      const display = (this.deps.platform ?? process.platform) === 'linux' ? process.env['DISPLAY'] : undefined;
      const { devices, xwayland } = await listKeyDevices({ uid: process.getuid?.(), display, ...this.deps.keyDevices });
      if (begun !== this.teardowns) return { ok: false, error: 'cancelled' };
      this.listing = new Map(devices.map((d) => [d.id, d.name]));
      return { ok: true, devices, disclosure: KEY_DEVICE_DISCLOSURE, xwayland };
    } catch {
      // No device name or path in the log.
      this.deps.log('voice: the key device list failed', { ring: true });
      return { ok: false, error: 'failed' };
    }
  }

  // saveTalkBinding saves keys.device (the by-id path of a device of the
  // current listing) and the binding (a key code 1..767) in the computer's
  // key directory (issue #2632), both in a single replacement of its
  // voice.toml. A mute save that would move the talk key's device, or take
  // the talk key's own code, is refused by the helper. The id and the code are
  // checked again here. Windows saves only the binding, translated from an
  // allowlisted physical code and fenced to the session.
  async saveTalkBinding(request: VoiceTalkBindingRequest): Promise<VoiceTalkBindingResult> {
    const binding = request.binding === 'mute' ? 'mute' : 'talk';
    if ('windowsCode' in request) return this.saveWindowsBinding(request, binding);
    if ((this.deps.platform ?? process.platform) === 'win32') return { ok: false, error: 'invalid' };
    const name = typeof request.deviceId === 'string' ? this.listing.get(request.deviceId) : undefined;
    const code = keyCodeText(request.code);
    if (name === undefined || code === null) return { ok: false, error: 'invalid' };
    const path = devicePath(name);
    if (!saveValueFits('keys.device', path)) return { ok: false, error: 'invalid' };
    if (this.bindingSave) return { ok: false, error: 'busy' };
    this.bindingSave = true;
    try {
      const begun = this.teardowns;
      if (await this.oneShotRefused()) return { ok: false, error: UPDATE_PENDING };
      const identity = await this.deps.identity(() => begun === this.teardowns);
      if (begun !== this.teardowns) return { ok: false, error: 'cancelled' };
      if (this.deps.updated?.()) return { ok: false, error: UPDATE_PENDING };
      if (identity === null) return { ok: false, error: NOT_SIGNED_IN };
      if (!identity.current()) return { ok: false, error: 'cancelled' };
      const saved = binding === 'mute'
        ? await this.deps.oneShot.saveMuteBinding(identity.keysDir, path, code)
        : await this.deps.oneShot.saveTalkBinding(identity.keysDir, path, code);
      // Also after a save overtaken by a switch: the key is the computer's.
      void this.deps.talkKey?.refresh();
      if (begun !== this.teardowns || !identity.current()) return { ok: false, error: 'cancelled' };
      const keys = this.savedSessionBindings;
      if (saved.ok && keys !== undefined && !keys.has(binding)) {
        keys.add(binding);
        if (this.deps.supervisor.state.status === 'running') this.emit(this.state());
      }
      if (binding === 'mute') return saved;
      return saved.ok ? { ok: true } : { ok: false, error: saved.error, failed: 'talk' };
    } finally {
      this.bindingSave = false;
    }
  }

  // Configuration never restarts or retargets voice. A running helper keeps
  // its binding until an explicit leave/join. Fence every awaited step by the
  // activation, lifecycle epoch and generation that configuration began in.
  private async saveWindowsBinding(request: { readonly windowsCode: string; readonly generation: number }, action: 'talk' | 'mute'): Promise<VoiceTalkBindingResult> {
    const binding = windowsKey(request.windowsCode);
    if ((this.deps.platform ?? process.platform) !== 'win32' || binding === null || request.generation !== this.state().generation) return { ok: false, error: 'invalid' };
    if (this.bindingSave) return { ok: false, error: 'busy' };
    this.bindingSave = true;
    const epoch = this.epoch;
    const current = () => epoch === this.epoch && request.generation === this.state().generation;
    try {
      if (await this.oneShotRefused()) return { ok: false, error: UPDATE_PENDING };
      const identity = await this.deps.identity(current);
      if (this.deps.updated?.()) return { ok: false, error: UPDATE_PENDING };
      if (identity === null || !identity.current() || !current()) return { ok: false, error: 'cancelled' };
      const saved = await this.deps.oneShot.save(identity.keysDir, `keys.${action}`, binding.value);
      void this.deps.talkKey?.refresh();
      if (!identity.current() || !current()) return { ok: false, error: 'cancelled' };
      return saved.ok ? { ok: true } : { ok: false, error: saved.error, failed: action };
    } finally {
      this.bindingSave = false;
    }
  }

  // waitForJoin: also wait for a join still inside Supervisor.start (before it
  // has a process for stop() to reach) to notice it was overtaken and stop
  // what it started, so a teardown never resolves with a helper about to
  // spawn. The same bound holds.
  private async stopBounded(waitForJoin = false): Promise<void> {
    let timer: NodeJS.Timeout | undefined;
    const late = new Promise<void>((resolve) => {
      timer = setTimeout(() => {
        this.deps.log('voice: the helper did not stop within its bound', { ring: true });
        resolve();
      }, this.bound);
    });
    try {
      const stopped = (async () => {
        await this.deps.supervisor.stop().catch(() => undefined);
        if (waitForJoin && this.inflight !== null) await this.inflight.catch(() => undefined);
      })();
      await Promise.race([stopped, late]);
    } finally {
      clearTimeout(timer);
    }
  }

  // The commands resolve with the helper's own ack, never optimistically; the
  // view changes when the helper's state says so.
  setMute(muted: boolean): Promise<VoiceCommandResult> {
    return this.applyMute(muted, false);
  }

  private async applyMute(muted: boolean, byKey: boolean): Promise<VoiceCommandResult> {
    // Make the decision and submit it to the supervisor without yielding.
    if (!muted && (this.deps.locked() || (byKey && this.deps.muteKey?.blocked()))) {
      if (!byKey) this.deps.log('voice: unmute refused: the screen is locked');
      return { ok: false, error: 'locked' };
    }
    // Keep the latest mute request for the new start even when the old
    // helper has already stopped taking commands.
    if (this.switchingCall !== null) this.switchingCall.request.muted = muted;
    const intent = { muted };
    const epoch = this.epoch;
    this.pendingMute = intent;
    try {
      const r = await this.deps.supervisor.setMute(muted);
      if (r.ok && epoch === this.epoch && this.last !== null) this.last = { ...this.last, muted };
      return r;
    } finally {
      if (this.pendingMute === intent) this.pendingMute = undefined;
    }
  }

  async setDeafen(deafened: boolean): Promise<VoiceCommandResult> {
    if (this.switchingCall !== null) this.switchingCall.request.deafened = deafened;
    const intent = { deafened };
    const epoch = this.epoch;
    this.pendingDeafen = intent;
    try {
      const r = await this.deps.supervisor.setDeafen(deafened);
      if (r.ok && epoch === this.epoch && this.last !== null) this.last = { ...this.last, deafened };
      return r;
    } finally {
      if (this.pendingDeafen === intent) this.pendingDeafen = undefined;
    }
  }

  setDevices(devices: { readonly input?: string; readonly output?: string }): Promise<VoiceCommandResult> {
    return this.deps.supervisor.setDevices(devices);
  }

  setTalkMode(mode: VoiceControlTalkMode): Promise<VoiceCommandResult> {
    return this.deps.supervisor.setTalkMode(mode);
  }

  // Both acts were authorized at IPC entry. Save only after the helper's ack
  // and keep the save in the activation that received the live command.
  async setAndSaveTalkMode(mode: VoiceControlTalkMode): Promise<VoiceTalkModeResult> {
    if (this.talkModeSave) return { ok: false, error: 'busy' };
    this.talkModeSave = true;
    const begun = this.teardowns;
    try {
      const applied = await this.setTalkMode(mode);
      if (!applied.ok) return applied;
      if (begun !== this.teardowns) return { ok: true, saved: { ok: false, error: 'cancelled' } };
      const saved = await this.saveDevice({ key: 'audio.talk_mode', value: mode });
      return { ok: true, saved };
    } finally {
      this.talkModeSave = false;
    }
  }
}
