// The Electron owner's supervisor for conch-voice on Linux (issue #948, D2-9
// of #770; linux-desktop.md §5.3, L-F3) and on Windows (issue #1785;
// windows-desktop.md §3.4, §3.6). Model B: the helper is the person's one
// voice participant, and main owns it.
//
// macOS (issue #1743, macos-desktop.md §3) uses the Unix transport and stop
// sequence with its own socket directory and helper environment.
//
// Windows differs only where the platform does: the events endpoint is a
// named pipe the owner creates (no runtime directory), the nonce is spent at
// the attach and not kept, a stray 43-character token-shaped value is
// redacted from the stderr tail, and a stop has no SIGTERM step (Node's
// kill() on Windows is forcible, so it is the one escalation, at
// VoiceControlStopKillAfterMS). There is no parent-pid watch on Windows: the
// helper leaves on the end of its standard input or of the events pipe.//
// Input: a start request from main (the profile, its configuration
// directory, the token, the server, the channel, the principal), and
// set_mute, set_deafen, get_state, set_devices, set_talk_mode, how loud each
// person is played, and stop.
// Output: one typed state for the UI (VoiceState), every change sent to
// subscribers. #771 builds Join/Leave, mute and devices on this; #945's
// profile switch calls stop() before identity changes.
// Owns: one helper process per instance: its endpoint, spawn, attach,
// hello, version negotiation, start, the commands and their acks, the stop
// escalation and the reap. It never restarts a helper by itself.
//
// The rules it keeps (linux-desktop.md §5, tui-voice.md §5–§8):
//   - authority only on standard input; nothing is ever written on the events
//     connection;
//   - the hello within VoiceControlHelloTimeoutMS of the spawn; the highest
//     version both sides implement, or nothing written at all;
//   - every command acknowledged within VoiceControlAckTimeoutMS, at most
//     VoiceControlMaxInFlight unanswered;
//   - in a v6 session every volume is written after the start and before
//     anything else is shown: the helper plays nobody until it has them
//     (issue #3576);
//   - stop is leave, close standard input, SIGTERM at
//     VoiceControlStopTermAfterMS and SIGKILL at VoiceControlStopKillAfterMS
//     from the start of the stop, through the ChildProcess object only, then
//     wait for its exit and close the events connection. Without a Leave to
//     deliver, close events at once. No new helper is spawned until the old
//     one is reaped;
//   - helper loss (the process exits, the events connection ends, or a line
//     breaks the protocol) is one typed state, and only that: the rest of the
//     app goes on;
//   - neither the token nor the nonce is ever logged, in argv, or in a state.
//     Not even the nonce's shape: on Windows any 43-character base64url run in
//     the stderr tail is replaced, so that nothing needs to keep the nonce
//     after the attach has spent it.
import type { MainLog } from '../diagnostics.ts';
import { randomBytes } from 'node:crypto';
import type { ChildProcessWithoutNullStreams } from 'node:child_process';
import type { Socket } from 'node:net';

import {
  VOICE_CONTROL_ACK_TIMEOUT_MS,
  VOICE_CONTROL_HELLO_TIMEOUT_MS,
  MAX_VOICE_VOLUME_PERCENT,
  VOICE_CONTROL_MAX_IN_FLIGHT,
  VOICE_CONTROL_MAX_VOLUMES_PER_LINE,
  VOICE_CONTROL_PIPE_NONCE_BYTES,
  VOICE_CONTROL_PIPE_NONCE_CHARS,
  VOICE_CONTROL_STOP_KILL_AFTER_MS,
  VOICE_CONTROL_STOP_TERM_AFTER_MS,
  type VoiceControlAckV1,
  type VoiceControlAckV2,
  type VoiceControlAckV3,
  type VoiceControlBlock,
  type VoiceControlCapture,
  type VoiceControlErrorCode,
  type VoiceControlHelloV1,
  type VoiceControlPhase,
  type VoiceControlPlayback,
  type VoiceControlPTT,
  type VoiceControlPTTProblem,
  type VoiceControlReason,
  type VoiceControlShareAudio,
  type VoiceControlShareAudioProblem,
  type VoiceControlShareAudioStreamV3,
  type VoiceControlStateV1,
  type VoiceControlStateV2,
  type VoiceControlStateV3,
  type VoiceControlTalkMode,
} from '../../../web/src/schema/generated.ts';
import { EndpointError, listenPipe, listenUnix, type AttachFailure, type EndpointDeps, type EndpointRefusal, type Listening } from './endpoint.ts';
import { validProfileId } from '../vault/files.ts';
import {
  OWNER_VERSIONS,
  OWNER_VERSIONS_PRESENCE,
  OWNER_VERSIONS_SHARE_AUDIO,
  SCHEMA_V2,
  SCHEMA_V3,
  LineSplitter,
  Tracker,
  command,
  encodeCommand,
  finalPhase,
  negotiate,
  startCommand,
  startCallCommand,
  SCHEMA_V4,
  SCHEMA_V5,
  SCHEMA_V6,
  type Command,
  type Event,
  type PersonVolume,
  type Version,
  type ShareTarget,
  type Want,
} from './protocol.ts';
import type { ShareAudioSelection } from '../../shared/share-audio-selection.ts';
import { defaultSpawn, findHelper, HelperError, helperArgs, helperEnv, spawnHelper, type FindDeps, type HelperRefusal, type SpawnFn, type UntrustedCause } from './spawn.ts';

// What the helper says it is doing, as the UI may show it.
export interface HelperView {
  readonly version: 1 | 2 | 3 | 4 | 5 | 6;
  readonly helperVersion: string;
  readonly phase: VoiceControlPhase;
  readonly participantSid?: string;
  readonly reason?: VoiceControlReason;
  readonly retryInMs?: number;
  readonly capture: VoiceControlCapture;
  readonly playback?: VoiceControlPlayback;
  readonly transmitting: boolean;
  readonly muted: boolean;
  readonly deafened: boolean;
  readonly blocked: readonly VoiceControlBlock[];
  readonly talkMode?: VoiceControlTalkMode;
  readonly ptt: VoiceControlPTT;
  readonly pttProblem?: VoiceControlPTTProblem;
  // The confirmed state of the share's sound (v3 and later): what the helper
  // said, never what was asked.
  readonly shareAudio?: ShareAudioView;
}

export interface ShareAudioView {
  readonly state: VoiceControlShareAudio;
  readonly muted: boolean;
  readonly problem?: VoiceControlShareAudioProblem;
  readonly sources: number;
  readonly streams?: readonly VoiceControlShareAudioStreamV3[];
  // v5's word on what the sound is, while it is on (issue #2557).
  readonly selection?: ShareAudioSelection['selection'];
  readonly app?: string;
  readonly apps?: readonly string[];
}

// Why a start did not get as far as a running session.
export type StartFailure = AttachFailure | 'hello-timeout' | 'version-mismatch' | 'invalid-start' | 'start-refused' | 'spawn-failed' | 'busy';

// How a running helper was lost: the process exited, the events connection
// ended, a line broke the protocol, a command went unanswered, or standard
// input could not be written.
export type LossReason = 'exited' | 'events-ended' | 'malformed' | 'ack-timeout' | 'write-failed';

export type VoiceState =
  | { readonly status: 'idle' }
  // Voice cannot start on this machine or in this app: the helper is not
  // installed (text stays usable), not trusted, or the runtime directory or
  // socket refused. Nothing was spawned.
  | { readonly status: 'unavailable'; readonly reason: HelperRefusal | EndpointRefusal; readonly cause?: UntrustedCause }
  | { readonly status: 'starting'; readonly generation: number }
  // detail, while the helper reconnects for a connection reason, is as the
  // ended state's.
  | { readonly status: 'running'; readonly generation: number; readonly helper: HelperView; readonly detail?: string }
  | { readonly status: 'stopping'; readonly generation: number }
  // The helper reported its final state, as asked or for its own reason.
  // detail, for an end with a connection reason (connect_failed,
  // server_unreachable, internal_error), is the helper's own words for it,
  // redacted, printable and bounded.
  | { readonly status: 'ended'; readonly generation: number; readonly helper: HelperView; readonly detail?: string }
  | { readonly status: 'failed'; readonly generation: number; readonly reason: StartFailure }
  | { readonly status: 'lost'; readonly generation: number; readonly reason: LossReason };

export type StartRequest = {
  // The profile's random local id: names conch/<profile-id> in the runtime
  // directory.
  readonly profileId: string;
  // The profile's own configuration directory (CONCH_CONFIG_DIR).
  readonly configDir: string;
  readonly token: string;
  readonly server: string;
  readonly principalId: number;
  readonly muted?: boolean;
  readonly deafened?: boolean;
  // Further helper options, such as #771's missed-release default. Never a
  // secret; helperArgs refuses one holding the token or the nonce.
  readonly extraArgs?: readonly string[];
} & ({ readonly channel: string; readonly call?: never } | { readonly call: string; readonly channel?: never });

export interface Timings {
  readonly helloTimeoutMs: number;
  readonly ackTimeoutMs: number;
  readonly termAfterMs: number;
  readonly killAfterMs: number;
}

export const CONTRACT_TIMINGS: Timings = {
  helloTimeoutMs: VOICE_CONTROL_HELLO_TIMEOUT_MS,
  ackTimeoutMs: VOICE_CONTROL_ACK_TIMEOUT_MS,
  termAfterMs: VOICE_CONTROL_STOP_TERM_AFTER_MS,
  killAfterMs: VOICE_CONTROL_STOP_KILL_AFTER_MS,
};

export interface SupervisorDeps {
  // The app's resources directory, where the bundled conch-voice is.
  readonly resources: string;
  // Main's environment: the platform's runtime directory and allowlisted names.
  readonly env: NodeJS.ProcessEnv;
  readonly log: MainLog;
  readonly spawn?: SpawnFn;
  // The platform whose rules apply: process.platform by default. A test
  // stands in for Windows or macOS on Linux.
  readonly platform?: NodeJS.Platform;
  // Test seams.
  readonly nonce?: () => string;
  readonly endpoint?: EndpointDeps;
  readonly find?: FindDeps;
  readonly timings?: Partial<Timings>;
  // Main's Linux share-sound switch (issue #1854). With it off the owner
  // omits v3 and uses v5 or later on supported platforms for the participant SID.
  readonly shareAudio?: boolean;
}

export type CommandResult = { readonly ok: true } | { readonly ok: false; readonly error: VoiceControlErrorCode | 'not-running' | 'busy' | 'unsupported' | 'lost' };

// One person's call quality as the helper measured it, in the units of the
// page (issue #2826). A number the helper does not have is absent.
export interface PersonCallQuality {
  readonly principal: number;
  readonly lossPercent?: number;
  readonly jitterMs?: number;
  readonly rttMs?: number;
}

export type CallQualityResult =
  | { readonly ok: true; readonly people: readonly PersonCallQuality[] }
  | Extract<CommandResult, { readonly ok: false }>;

// The most people one answer holds; the helper measures at most 64.
const CALL_QUALITY_PEOPLE_MAX = 512;

interface Waiter {
  readonly resolve: (r: CommandResult) => void;
  readonly timer: NodeJS.Timeout;
}

// The lines of the helper's standard error kept for diagnostics, and their
// length; the token and the nonce are replaced before a line is kept.
const STDERR_LINES = 32;
const STDERR_LINE_BYTES = 512;

// How long the end of the events connection waits for the process's exit
// before it is the loss itself.
const EXIT_GRACE_MS = 100;

// How long the volumes wait when VoiceControlMaxInFlight commands are
// unanswered, before they are tried again.
const VOLUMES_RETRY_MS = 100;

class Run {
  readonly tracker = new Tracker();
  readonly splitter = new LineSplitter();
  readonly waiters = new Map<number, Waiter>();
  readonly stderr: StderrTail;
  // What must never be shown: the token and the nonce. On Windows the nonce
  // is removed after the attach has spent it.
  readonly secrets: string[];
  child: ChildProcessWithoutNullStreams | null = null;
  listening: Listening | null = null;
  socket: Socket | null = null;
  hello: VoiceControlHelloV1 | null = null;
  view: HelperView | null = null;
  // The last connection reason logged with its detail, so a state that
  // repeats it is not logged again.
  noted = '';
  version: Version | null = null;
  nextId = 1;
  started = false;
  // The volumes this helper has acknowledged, by principal; who is not in it
  // is played as sent. volumesBusy: a set_volumes is being written or waited
  // for, so that one change never overtakes another.
  readonly volumes = new Map<number, number>();
  volumesBusy = false;
  // The one get_call_quality being waited for and what it has brought so far
  // (issue #2826). noCallQuality: this helper does not know the command.
  asking: Promise<CallQualityResult> | null = null;
  people: Map<number, PersonCallQuality> | null = null;
  noCallQuality = false;
  // ready: the start was acknowledged, and in a v6 session every volume; from
  // then on states are shown.
  ready = false;
  stopping = false;
  // ownerStopped: stop() was called; it decides the state from then on.
  ownerStopped = false;
  exited = false;
  resyncing = false;
  // Set once: what became of this run, for the state after the reap.
  outcome: VoiceState | null = null;
  stopped: Promise<void> | null = null;
  // Whether the helper's one line about its key source was logged (#2657).
  keySourceLogged = false;
  // How many of the helper's lines about its microphone were logged (#3419).
  microphoneLines = 0;
  readonly reaped: Promise<void>;
  markReaped: () => void = () => undefined;
  // Told each line of the helper's standard error, redacted.
  stderrLine: (line: string) => void = () => undefined;
  helloSeen: (hello: VoiceControlHelloV1) => void = () => undefined;
  broken: (reason: LossReason) => void = () => undefined;

  constructor(
    readonly generation: number,
    secrets: readonly string[],
    readonly windows = false,
    // Whose session it is: their own numbers are never passed on.
    readonly principal = 0,
  ) {
    this.secrets = [...secrets];
    this.stderr = new StderrTail(this.secrets, windows, (line) => {
      this.stderrLine(line);
    });
    this.reaped = new Promise((resolve) => {
      this.markReaped = resolve;
    });
  }
}

function viewOf(state: VoiceControlStateV1 | VoiceControlStateV2 | VoiceControlStateV3, helperVersion: string, version: Version | null, selection?: ShareAudioSelection, participantSid?: string): HelperView {
  const v3 = state.schema === SCHEMA_V3 ? state : null;
  const v2 = v3 ?? (state.schema === SCHEMA_V2 ? state : null);
  return {
    version: version === SCHEMA_V6 ? 6 : version === SCHEMA_V5 ? 5 : version === SCHEMA_V4 ? 4 : v3 !== null ? 3 : v2 === null ? 1 : 2,
    helperVersion,
    phase: state.phase,
    ...(participantSid === undefined ? {} : { participantSid }),
    ...(state.reason === undefined ? {} : { reason: state.reason }),
    ...(state.retry_in_ms === undefined ? {} : { retryInMs: state.retry_in_ms }),
    capture: state.capture,
    ...(v2 === null ? {} : { playback: v2.playback, talkMode: v2.talk_mode }),
    transmitting: state.transmitting,
    muted: state.muted,
    deafened: state.deafened,
    blocked: [...state.blocked],
    ptt: state.ptt,
    ...(state.ptt_problem === undefined ? {} : { pttProblem: state.ptt_problem }),
    ...(v3 === null
      ? {}
      : {
          shareAudio: {
            state: v3.share_audio,
            muted: v3.share_audio_muted,
            ...(v3.share_audio_problem === undefined ? {} : { problem: v3.share_audio_problem }),
            sources: v3.share_audio_sources,
            ...(v3.share_audio_streams === undefined ? {} : { streams: v3.share_audio_streams }),
            // v5's word on what the sound is, while it is on (issue #2557).
            ...(selection === undefined
              ? {}
              : { selection: selection.selection, ...(selection.app === undefined ? {} : { app: selection.app }), apps: [...selection.apps] }),
          },
        }),
  };
}

// The helper's line about its key source (voice/conch-voice/src/keydev.rs,
// choose): the source, and why in parentheses.
const KEY_SOURCE_PREFIX = 'conch-voice: warn: ';
const KEY_SOURCE_LINE = /^conch-voice: warn: keys: source: (?:evdev|xwayland|neither) \([\x20-\x7e]{1,300}\)$/u;

// The helper's lines about opening its microphone again (voice/conch-voice/src/
// session.rs, retry_line, back_line and MIC_LINES_LAST; #3419): fixed words
// and counts. The helper stops after ten of them, so that STDERR_LINES has
// room for the others; the bound here holds whatever it writes.
const MICROPHONE_LINE = /^conch-voice: warn: (microphone: (?:opening it again \(try \d{1,10}\): the stream before (?:could not be opened|gave nothing|is [a-z ]{1,24}, \d{1,20} samples in)|back \(tries: \d{1,10}\)|no more lines about it are logged in this run))$/u;
const MICROPHONE_LINES_MAX = 64;

// printable keeps a stderr line showable: printable ASCII, bounded, with
// every secret replaced.
function printable(line: string, secrets: readonly string[], nonceShape: boolean): string {
  let out = line;
  for (const s of secrets) if (s !== '') out = out.split(s).join('<redacted>');
  // The dot check keeps a long dotless run from costing the pattern's backtracking.
  if (out.includes('.')) out = out.replace(JWT_SHAPE, '<redacted>');
  out = out.replace(TOKEN_QUERY, '$1=<redacted>');
  if (nonceShape) out = out.replace(NONCE_SHAPE, '<redacted>');
  out = out.replace(/[^\x20-\x7e]/g, '?');
  return out.length > STDERR_LINE_BYTES ? `${out.slice(0, STDERR_LINE_BYTES)}…` : out;
}

// JWT_SHAPE is anything shaped like a JWT (a LiveKit access token is one):
// three base64url segments separated by dots, or two beginning eyJ (a JWT
// with its head or tail cut is still credential-equivalent). TOKEN_QUERY is
// the value of a token, access_token or any <word>_token parameter, in a URL
// or a line of text.
const JWT_SHAPE = /[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}|eyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{8,}/g;
const TOKEN_QUERY = /\b((?:[a-z0-9]+_)*token)=[^\s&"')\]]*/gi;

// The reasons whose words may be shown to the person and logged locally.
// internal_error is not among them: the helper writes no status line for it,
// so any line that seemed to give its words would be someone else's.
const DETAIL_REASONS: ReadonlySet<string> = new Set(['connect_failed', 'server_unreachable']);
const DETAIL_BYTES = 200;

// detailFrom finds the helper's words for a reason in its standard error: the
// helper's status line reads "not connected: connect failed (the error's
// text); ...". The control protocol has no detail field, so the stderr tail
// is the only place main can read it, and only a line that begins with that
// status (output.rs, Connection::Waiting) counts: an SDK record or a native
// library's line that happens to hold the phrase is not this reason's words.
// The result is redacted again, printable and bounded.
export function detailFrom(lines: readonly string[], reason: string, secrets: readonly string[] = [], nonceShape = false): string | undefined {
  if (!DETAIL_REASONS.has(reason)) return undefined;
  const prefix = `not connected: ${reason.replace(/_/g, ' ')} (`;
  for (let i = lines.length - 1; i >= 0; i--) {
    const line = lines[i] ?? '';
    if (!line.startsWith(prefix)) continue;
    const inner = line.slice(prefix.length).replace(/\)(?:; [^)]*)?$/, '');
    return bound(printable(inner, secrets, nonceShape));
  }
  return undefined;
}

function bound(text: string): string {
  return text.length > DETAIL_BYTES ? `${text.slice(0, DETAIL_BYTES)}…` : text;
}

// NONCE_SHAPE is a run at least as long as the attach nonce, in its alphabet
// (a longer run is replaced whole, so a nonce after other characters of the
// alphabet leaves no tail).
const NONCE_SHAPE = new RegExp(`[A-Za-z0-9_-]{${String(VOICE_CONTROL_PIPE_NONCE_CHARS)},}`, 'g');

// The longest partial line held while waiting for its line feed.
const STDERR_PARTIAL_MAX = STDERR_LINE_BYTES * 4;
const STDERR_TOO_LONG = '<line too long>';

// StderrTail keeps the last lines of the helper's standard error, redacted,
// printable and bounded. A line is redacted whole or not kept at all: one
// that passes STDERR_PARTIAL_MAX before its line feed is dropped, with a
// fixed marker in its place, and the rest of it is skipped up to its line
// feed (as LineSplitter does). A fragment cut from a line is never kept,
// since a secret straddling the cut would survive redaction in part.
export class StderrTail {
  private partial = '';
  private skipping = false;
  readonly lines: string[] = [];

  // secrets is the caller's own list, read at every line: a secret removed
  // from it is no longer replaced by value. nonceShape is for a caller that
  // removes the nonce: the shape is replaced instead (Windows).
  constructor(
    private readonly secrets: readonly string[],
    private readonly nonceShape = false,
    // Told each line as it is kept, already redacted.
    private readonly kept: (line: string) => void = () => undefined,
  ) {}

  private keep(line: string): void {
    this.lines.push(line);
    if (this.lines.length > STDERR_LINES) this.lines.shift();
    this.kept(line);
  }

  push(chunk: string): void {
    let rest = chunk;
    while (rest !== '') {
      const lf = rest.indexOf('\n');
      const piece = lf < 0 ? rest : rest.slice(0, lf);
      rest = lf < 0 ? '' : rest.slice(lf + 1);
      if (this.skipping) {
        if (lf >= 0) this.skipping = false;
        continue;
      }
      if (this.partial.length + piece.length > STDERR_PARTIAL_MAX) {
        this.partial = '';
        this.skipping = lf < 0;
        this.keep(STDERR_TOO_LONG);
        continue;
      }
      if (lf < 0) {
        this.partial += piece;
      } else {
        this.keep(printable(this.partial + piece, this.secrets, this.nonceShape));
        this.partial = '';
      }
    }
  }
}

export class Supervisor {
  private current: Run | null = null;
  private generation = 0;
  private stateValue: VoiceState = { status: 'idle' };
  private readonly listeners = new Set<(s: VoiceState) => void>();
  private readonly timings: Timings;
  private readonly platform: NodeJS.Platform;
  private readonly shareAudio: boolean;
  private starting = false;
  // How loud the owner wants each person played, in percent, for this helper
  // and every later one; who is not in it is played as sent.
  private volumes: ReadonlyMap<number, number> = new Map();

  constructor(private readonly deps: SupervisorDeps) {
    this.timings = { ...CONTRACT_TIMINGS, ...deps.timings };
    this.platform = deps.platform ?? process.platform;
    this.shareAudio = this.platform === 'linux' && deps.shareAudio === true;
  }

  get state(): VoiceState {
    return this.stateValue;
  }

  subscribe(listener: (s: VoiceState) => void): () => void {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  // diagnostics is the helper's recent standard error, redacted.
  diagnostics(): readonly string[] {
    return this.current === null ? [] : [...this.current.stderr.lines];
  }

  private set(next: VoiceState): void {
    this.stateValue = next;
    for (const l of this.listeners) {
      try {
        l(next);
      } catch {
        // A listener's failure is its own; the supervisor goes on.
      }
    }
  }

  private log(...args: Parameters<MainLog>): void {
    this.deps.log(...args);
  }

  // start starts one helper and joins the channel's voice. It resolves with
  // the state it reached: running, or why not. A start while a helper is
  // stopping waits for that helper to be reaped first; a start while one is
  // running or starting is refused (one helper per instance).
  async start(req: StartRequest): Promise<VoiceState> {
    if (this.starting) return { status: 'failed', generation: this.generation, reason: 'busy' };
    const previous = this.current;
    if (previous !== null && !previous.exited) {
      if (!previous.stopping) return { status: 'failed', generation: previous.generation, reason: 'busy' };
    }
    this.starting = true;
    try {
      if (previous !== null) await previous.reaped;
      return await this.launch(req);
    } finally {
      this.starting = false;
    }
  }

  private async launch(req: StartRequest): Promise<VoiceState> {
    const generation = ++this.generation;
    const params = { server: req.server, principalId: req.principalId, muted: req.muted ?? false, deafened: req.deafened ?? false };
    // A start the helper would have to refuse is refused here, before
    // anything is spawned.
    try {
      encodeCommand(req.call === undefined
        ? startCommand(SCHEMA_V2, 1, { ...params, channel: req.channel })
        : startCallCommand(1, { ...params, call: req.call }));
    } catch {
      this.log('voice: the start is not one the helper could accept', { ring: true });
      return { status: 'failed', generation, reason: 'invalid-start' };
    }
    const windows = this.platform === 'win32';
    let executable: string;
    let listening: Listening | undefined;
    const find = { ...this.deps.find, platform: this.platform };
    try {
      const deps = { ...this.deps.endpoint, log: this.deps.log, platform: this.platform };
      if (windows) {
        executable = await findHelper(this.deps.resources, find);
        // A pipe has no directory to verify or sweep; the profile id is still
        // checked, as the Linux endpoint's directory name is.
        if (!validProfileId(req.profileId)) throw new EndpointError('profile-id-invalid');
        listening = await listenPipe(deps);
      } else {
        try {
          listening = await listenUnix(this.deps.env, req.profileId, deps);
        } finally {
          // Check after binding the socket to shrink the check-to-spawn window.
          // A helper refusal still takes priority if endpoint setup also failed.
          executable = await findHelper(this.deps.resources, find);
        }
      }
    } catch (err) {
      listening?.close();
      return this.unavailable(err);
    }
    // A new nonce for every spawn, never reused (windows-desktop.md §3.4
    // rule 6).
    let nonce = this.deps.nonce?.() ?? randomBytes(VOICE_CONTROL_PIPE_NONCE_BYTES).toString('base64url');
    const run = new Run(generation, [req.token, nonce], windows, req.principalId);
    run.listening = listening;
    this.current = run;
    this.set({ status: 'starting', generation });

    let child: ChildProcessWithoutNullStreams;
    try {
      const env = helperEnv({ parent: this.deps.env, configDir: req.configDir, token: req.token, nonce, platform: this.platform });
      const args = helperArgs(listening.path, req.extraArgs ?? [], run.secrets);
      child = spawnHelper(this.deps.spawn ?? defaultSpawn, executable, args, env, this.platform);
    } catch {
      listening.close();
      if (windows) this.spend(run, nonce);
      run.exited = true;
      run.markReaped();
      return this.finish(run, { status: 'failed', generation, reason: 'spawn-failed' });
    }
    const spawnedAt = Date.now();
    run.child = child;
    this.watchChild(run, child);
    this.log(`voice: helper ${String(generation)} spawned`, { ring: true });

    // Attach: the one connection, its first line within the hello's
    // deadline, the nonce compared in constant time.
    const deadline = spawnedAt + this.timings.helloTimeoutMs;
    let socket: Socket;
    let rest: Buffer;
    try {
      ({ socket, rest } = await listening.attach(nonce, deadline));
      if (windows) this.spend(run, nonce);
      nonce = '';
      // The listener has done its work and holds the nonce's bytes no more.
      run.listening = null;
    } catch (err) {
      if (windows) this.spend(run, nonce);
      nonce = '';
      const reason: AttachFailure = err instanceof EndpointError && err.reason.startsWith('attach-') ? (err.reason as AttachFailure) : 'attach-ended';
      if (run.outcome === null) run.outcome = { status: 'failed', generation, reason };
      void this.stopRun(run, false);
      return this.settle(run);
    }
    run.socket = socket;
    this.log(`voice: helper ${String(generation)} attached`, { ring: true });

    const hello = new Promise<VoiceControlHelloV1 | LossReason | 'timeout'>((resolve) => {
      const timer = setTimeout(() => {
        resolve('timeout');
      }, Math.max(0, deadline - Date.now()));
      run.helloSeen = (h) => {
        clearTimeout(timer);
        resolve(h);
      };
      run.broken = (reason) => {
        clearTimeout(timer);
        resolve(reason);
      };
    });
    this.readEvents(run, socket, rest);
    const got = await hello;
    run.helloSeen = () => undefined;
    run.broken = () => undefined;
    if (got === 'timeout') {
      if (run.outcome === null) run.outcome = { status: 'failed', generation, reason: 'hello-timeout' };
      void this.stopRun(run, false);
      return this.settle(run);
    }
    if (typeof got === 'string') return run.ownerStopped ? (run.outcome ?? this.stateValue) : this.settle(run);
    run.hello = got;
    const nativeMic = this.platform === 'linux' || this.platform === 'win32' || this.platform === 'darwin';
    const channelVersions = this.shareAudio ? OWNER_VERSIONS_SHARE_AUDIO : nativeMic ? OWNER_VERSIONS_PRESENCE : OWNER_VERSIONS;
    const version = negotiate(got, req.call === undefined ? channelVersions : [SCHEMA_V4]);
    if (version === null) {
      // Nothing is written: the helper, never started, exits on the end of
      // its standard input having opened nothing.
      this.log(`voice: helper ${String(generation)} offers no version this app speaks`, { ring: true });
      if (run.outcome === null) run.outcome = { status: 'failed', generation, reason: 'version-mismatch' };
      void this.stopRun(run, false);
      return this.settle(run);
    }
    run.version = version;
    run.tracker.version = version;
    this.log(`voice: helper ${String(generation)} speaks ${version}`, { ring: true });

    if (run.stopping) return run.outcome ?? this.stateValue;
    const start = req.call === undefined
      ? startCommand(version, run.nextId++, { ...params, channel: req.channel })
      : startCallCommand(run.nextId++, { ...params, call: req.call });
    run.started = true;
    const started = await this.exchange(run, start);
    // The helper plays nobody until it has the volumes, so nobody turned down
    // is heard at another one first.
    const acked = started.ok ? await this.syncVolumes(run, true) : started;
    if (!acked.ok) {
      // Stopped meanwhile: the stop says what became of it.
      if (run.ownerStopped) return run.outcome ?? this.stateValue;
      if (run.outcome === null) run.outcome = { status: 'failed', generation, reason: 'start-refused' };
      void this.stopRun(run, true);
      return this.settle(run);
    }
    if (run.outcome !== null) return run.outcome;
    run.ready = true;
    // Whatever changed since the last line of them.
    if (!run.volumesBusy) void this.syncVolumes(run, false);
    this.publish(run);
    return this.stateValue;
  }

  // spend forgets the nonce once the attach has used it, or failed: the
  // owner keeps no copy of it (windows-desktop.md §3.4 rule 6). The stderr
  // tail redacts its shape from then on.
  private spend(run: Run, nonce: string): void {
    const at = run.secrets.indexOf(nonce);
    if (at >= 0) run.secrets.splice(at, 1);
  }

  private unavailable(err: unknown): VoiceState {
    if (err instanceof HelperError || err instanceof EndpointError) {
      const reason = err.reason as HelperRefusal | EndpointRefusal;
      this.log(`voice: unavailable: ${reason}`, { ring: true });
      // A HelperError can name the folder or file that failed. Keep that
      // path in main's local log.
      if (err instanceof HelperError) this.log(`voice: unavailable: ${reason}: ${printable(err.why, [], false)}`);
      const next: VoiceState = { status: 'unavailable', reason, ...(err instanceof HelperError && err.trustCause !== undefined ? { cause: err.trustCause } : {}) };
      this.set(next);
      return next;
    }
    this.log('voice: unavailable: the runtime directory could not be prepared', { ring: true });
    const next: VoiceState = { status: 'unavailable', reason: 'profile-dir-unsafe' };
    this.set(next);
    return next;
  }

  // settle shows the run's outcome now, without waiting for the reap.
  private settle(run: Run): VoiceState {
    const outcome = run.outcome ?? { status: 'lost', generation: run.generation, reason: 'exited' };
    return this.finish(run, outcome);
  }

  private finish(run: Run, outcome: VoiceState): VoiceState {
    run.outcome ??= outcome;
    if (this.current === run && !run.ownerStopped) this.set(run.outcome);
    return run.outcome;
  }

  // publish shows the running helper's latest state.
  private publish(run: Run): void {
    if (this.current !== run || run.outcome !== null || run.stopping || !run.ready) return;
    const view = run.view ?? null;
    if (view === null) return;
    const detail = view.reason === undefined || !(finalPhase(view.phase) || view.phase === 'reconnecting') ? undefined : this.noteDetail(run, view);
    const shown = detail === undefined ? {} : { detail };
    if (finalPhase(view.phase)) {
      run.outcome = { status: 'ended', generation: run.generation, helper: view, ...shown };
      this.set(run.outcome);
      return;
    }
    this.set({ status: 'running', generation: run.generation, helper: view, ...shown });
  }

  // noteDetail logs a connection reason once for each time the helper gives
  // it, with the helper's words for it if its standard error has them, and
  // returns those words. The helper's connect error is written to its
  // standard error only if the helper does so. The export keeps the phase
  // and reason, and the free-form words stay in the local log.
  private noteDetail(run: Run, view: HelperView): string | undefined {
    const reason = view.reason ?? '';
    if (!DETAIL_REASONS.has(reason)) return undefined;
    const detail = detailFrom(run.stderr.lines, reason, run.secrets, run.windows);
    const key = `${view.phase}:${reason}:${detail ?? ''}`;
    if (run.noted !== key) {
      run.noted = key;
      const phase = finalPhase(view.phase) ? 'ended' : view.phase;
      if (detail === undefined) {
        this.log(`voice: helper ${String(run.generation)} ${phase}: ${reason}: no detail from the helper`, { ring: true });
      } else {
        this.log(`voice: helper ${String(run.generation)} ${phase}: ${reason}`, { ring: true });
        this.log(`voice: helper ${String(run.generation)} ${phase}: ${reason}: ${detail}`);
      }
    }
    return detail;
  }

  private watchChild(run: Run, child: ChildProcessWithoutNullStreams): void {
    // Standard output is libwebrtc's, never the protocol: drained and
    // dropped. Standard error is kept, redacted and bounded.
    child.stdout.resume();
    child.stderr.setEncoding('utf8');
    run.stderrLine = (line) => {
      this.logMicrophone(run, line);
    };
    child.stderr.on('data', (chunk: string) => {
      run.stderr.push(chunk);
      this.logKeySource(run);
      // The helper's status line and its event travel apart: when the words
      // for a reason already shown arrive after it, show them then.
      const v = run.view;
      if (run.outcome === null && v !== null && v.phase === 'reconnecting' && v.reason !== undefined && DETAIL_REASONS.has(v.reason)) {
        const d = detailFrom(run.stderr.lines, v.reason, run.secrets, run.windows);
        if (`${v.phase}:${v.reason}:${d ?? ''}` !== run.noted) this.publish(run);
      }
    });
    child.stdin.on('error', () => {
      if (!run.stopping) this.lose(run, 'write-failed');
    });
    child.on('error', () => {
      // A spawn that failed (the file went between the check and the exec)
      // has no pid and no exit event. Any other error (a kill() that failed,
      // say) leaves a live process, which only its exit event reaps.
      if (child.pid !== undefined) return;
      if (run.outcome === null) run.outcome = { status: 'failed', generation: run.generation, reason: 'spawn-failed' };
      if (!run.exited) this.exitedRun(run, null, null);
    });
    child.once('exit', (code, signal) => {
      this.exitedRun(run, code, signal);
    });
  }

  private exitedRun(run: Run, code: number | null, signal: NodeJS.Signals | null): void {
    if (run.exited) return;
    run.exited = true;
    const exitStatus = signal ?? `code ${String(code)}`;
    this.log(`voice: helper ${String(run.generation)} exited (${exitStatus})`, { ring: true });
    this.logStderr(run);
    run.listening?.close();
    run.socket?.destroy();
    for (const [, w] of run.waiters) {
      clearTimeout(w.timer);
      w.resolve({ ok: false, error: 'lost' });
    }
    run.waiters.clear();
    if (!run.stopping && run.outcome === null) {
      run.outcome = { status: 'lost', generation: run.generation, reason: 'exited' };
      if (this.current === run) this.set(run.outcome);
    }
    // Whatever was waiting for the hello waits no longer.
    run.broken('exited');
    run.markReaped();
  }

  // logKeySource writes the helper's one line about where it reads the talk
  // key from (evdev, xwayland or neither, and why; #2657) to the local log at
  // once, whatever becomes of the run: a push-to-talk that does nothing is not
  // a failure the stderr tail would otherwise be logged for. The line is
  // already redacted and printable, and names no key, path or display.
  private logKeySource(run: Run): void {
    if (run.keySourceLogged) return;
    const line = run.stderr.lines.find((l) => KEY_SOURCE_LINE.test(l));
    if (line === undefined) return;
    run.keySourceLogged = true;
    this.log(`voice: helper ${String(run.generation)} ${line.slice(KEY_SOURCE_PREFIX.length)}`);
  }

  // logMicrophone writes the helper's lines about opening its microphone again
  // to the local log at once: how often it tried, what became of each stream,
  // and that it is back. The state says only that there is no microphone, so
  // without them one that stays away cannot be explained (#3419). A line is
  // matched whole, so it names no device.
  private logMicrophone(run: Run, line: string): void {
    const words = MICROPHONE_LINE.exec(line)?.[1];
    if (words === undefined || run.microphoneLines >= MICROPHONE_LINES_MAX) return;
    run.microphoneLines++;
    this.log(`voice: helper ${String(run.generation)} ${words}`);
  }

  // logStderr writes the helper's redacted stderr tail to the local log when it
  // went wrong: it exited unexpectedly, was lost, failed, or ended in a
  // failed phase. A helper that was asked to stop writes nothing.
  private logStderr(run: Run): void {
    const o = run.outcome;
    const wrong = o === null ? !run.stopping : o.status === 'lost' || o.status === 'failed' || (o.status === 'ended' && o.helper.phase === 'failed');
    if (!wrong) return;
    const prefix = `voice: helper ${String(run.generation)} stderr`;
    if (run.stderr.lines.length > 0) this.log(`voice: helper ${String(run.generation)} omitted ${String(run.stderr.lines.length)} stderr line(s) from diagnostics`, { ring: true });
    for (const line of run.stderr.lines) this.log(`${prefix}: ${line}`);
  }

  private readEvents(run: Run, socket: Socket, rest: Buffer): void {
    const onLine = (line: Buffer | 'too_long'): void => {
      if (run.outcome !== null && run.outcome.status !== 'ended') return;
      const r = run.tracker.read(line);
      if (!r.ok) {
        this.log(`voice: helper ${String(run.generation)} wrote a bad event: ${r.detail}`);
        this.lose(run, 'malformed');
        return;
      }
      this.onEvent(run, r.event, r.gap, r.acked);
    };
    socket.on('data', (chunk: Buffer) => {
      run.splitter.push(chunk, onLine);
    });
    // A helper that exits closes its end of the connection too, and the two
    // events race: the end of the connection is the loss only if the process
    // is still there a moment later.
    let endSeen = false;
    const ended = (): void => {
      if (endSeen) return;
      endSeen = true;
      setTimeout(() => {
        if (!run.stopping && !run.exited) this.lose(run, 'events-ended');
      }, EXIT_GRACE_MS);
    };
    socket.once('end', ended);
    socket.once('close', ended);
    socket.on('error', ended);
    if (rest.length > 0) run.splitter.push(rest, onLine);
    socket.resume();
  }

  private onEvent(run: Run, ev: Event, gap: boolean, acked: Command['kind'] | undefined): void {
    switch (ev.kind) {
      case 'hello':
        run.helloSeen(ev.hello);
        return;
      case 'unknown':
        return;
      case 'protocol_error':
        this.log(`voice: helper ${String(run.generation)} reported ${ev.error.code}`, { ring: true });
        return;
      case 'state': {
        const previous = run.view;
        run.view = viewOf(ev.state, run.hello?.helper_version ?? '', run.version,
          'selection' in ev ? ev.selection : undefined, 'participantSid' in ev ? ev.participantSid : undefined);
        // Log only checked protocol vocabulary. Raw input, device names and
        // helper stderr are unnecessary to distinguish a removal from a stall.
        const { ptt, pttProblem, talkMode } = run.view;
        if (run.windows && ptt === 'lost' && (previous?.ptt !== ptt || previous.pttProblem !== pttProblem)) {
          this.log(`voice: Windows talk key lost (${pttProblem ?? 'no reason'}, mode ${talkMode ?? 'unknown'})`, { ring: true });
        }
        if (run.outcome === null) this.publish(run);
        break;
      }
      case 'call_quality': {
        const { principal_id: principal, loss_basis_points: loss, jitter_us: jitter, rtt_us: rtt } = ev.quality;
        // The browser shows the others only, so the person's own microphone
        // goes no further. Nor does a line nobody asked for.
        if (run.people === null || principal === run.principal || run.people.size >= CALL_QUALITY_PEOPLE_MAX) break;
        run.people.set(principal, {
          principal,
          // To a tenth, as the page shows it: the line has whole basis points.
          ...(loss === undefined ? {} : { lossPercent: Math.round(loss / 10) / 10 }),
          ...(jitter === undefined ? {} : { jitterMs: jitter / 1000 }),
          ...(rtt === undefined ? {} : { rttMs: rtt / 1000 }),
        });
        break;
      }
      case 'ack':
        this.answered(run, ev.ack, acked);
        break;
    }
    if (gap && !run.resyncing && run.outcome === null && !run.stopping) {
      run.resyncing = true;
      void this.send({ kind: 'get_state' }, run).finally(() => {
        run.resyncing = false;
      });
    }
  }

  private answered(run: Run, ack: VoiceControlAckV1 | VoiceControlAckV2 | VoiceControlAckV3, kind: Command['kind'] | undefined): void {
    const w = run.waiters.get(ack.id);
    if (w === undefined) return;
    run.waiters.delete(ack.id);
    clearTimeout(w.timer);
    // A poll that found the call ending is refused every time: only a helper
    // without the command is worth a line, and it is not asked again.
    const quiet = kind === 'get_call_quality' && ack.error !== 'unknown_kind';
    if (!ack.ok && !quiet) this.log(`voice: helper ${String(run.generation)} refused ${kind ?? 'a command'}: ${ack.error ?? 'refused'}`);
    w.resolve(ack.ok ? { ok: true } : { ok: false, error: ack.error ?? 'invalid' });
  }

  // exchange writes one command and waits for its ack.
  private exchange(run: Run, c: Command): Promise<CommandResult> {
    if (run.exited || run.stopping || run.child === null) return Promise.resolve({ ok: false, error: 'not-running' });
    if (run.tracker.unanswered >= VOICE_CONTROL_MAX_IN_FLIGHT) return Promise.resolve({ ok: false, error: 'busy' });
    let line: Buffer;
    try {
      line = encodeCommand(c);
    } catch {
      return Promise.resolve({ ok: false, error: 'invalid' });
    }
    return new Promise<CommandResult>((resolve) => {
      const timer = setTimeout(() => {
        run.waiters.delete(c.id);
        resolve({ ok: false, error: 'lost' });
        this.log(`voice: helper ${String(run.generation)} did not answer ${c.kind} in time`, { ring: true });
        this.lose(run, 'ack-timeout');
      }, this.timings.ackTimeoutMs);
      run.waiters.set(c.id, { resolve, timer });
      run.tracker.written(c);
      run.child?.stdin.write(line);
    });
  }

  // send writes a command of the running session.
  private send(want: Want, run: Run | null = this.current): Promise<CommandResult> {
    if (run === null || run.version === null || run.outcome !== null || run.stopping || run.exited) {
      return Promise.resolve({ ok: false, error: 'not-running' });
    }
    const c = command(run.version, run.nextId, want);
    if (c === null) return Promise.resolve({ ok: false, error: 'unsupported' });
    run.nextId++;
    return this.exchange(run, c);
  }

  setMute(muted: boolean): Promise<CommandResult> {
    return this.send({ kind: 'set_mute', muted });
  }

  setDeafen(deafened: boolean): Promise<CommandResult> {
    return this.send({ kind: 'set_deafen', deafened });
  }

  refresh(): Promise<CommandResult> {
    return this.send({ kind: 'get_state' });
  }

  // setDevices and setTalkMode are v2's; in a v1 session they are
  // unsupported.
  setDevices(devices: { readonly input?: string; readonly output?: string }): Promise<CommandResult> {
    return this.send({ kind: 'set_devices', ...devices });
  }

  setTalkMode(talkMode: VoiceControlTalkMode): Promise<CommandResult> {
    return this.send({ kind: 'set_talk_mode', talkMode });
  }

  // callQuality asks the helper once for each person's call quality (issue
  // #2826). It has no timer: it is asked only when a page asks. One question at
  // a time, so whoever asks meanwhile gets the same answer. A helper older than
  // v4 is told nothing, and one that does not know the command is not asked
  // again. Nothing of it is logged.
  callQuality(): Promise<CallQualityResult> {
    const run = this.current;
    if (run?.ready !== true) return Promise.resolve({ ok: false, error: 'not-running' });
    if (run.noCallQuality) return Promise.resolve({ ok: false, error: 'unsupported' });
    run.asking ??= this.askCallQuality(run);
    return run.asking;
  }

  private async askCallQuality(run: Run): Promise<CallQualityResult> {
    const people = new Map<number, PersonCallQuality>();
    run.people = people;
    try {
      const sent = await this.send({ kind: 'get_call_quality' }, run);
      if (sent.ok) return { ok: true, people: [...people.values()] };
      if (sent.error !== 'unknown_kind') return sent;
      run.noCallQuality = true;
      return { ok: false, error: 'unsupported' };
    } finally {
      run.people = null;
      run.asking = null;
    }
  }

  // setVolumes is how loud every person is played from now on, all of them at
  // once: who is not in it is played as sent. It holds for the running helper
  // and for every later one, whose start waits for it. A helper older than v6
  // is told nothing and plays everyone as sent.
  setVolumes(volumes: ReadonlyMap<number, number>): void {
    this.volumes = new Map([...volumes].filter(([, percent]) => percent !== MAX_VOICE_VOLUME_PERCENT));
    const run = this.current;
    if (run?.ready === true && !run.volumesBusy) void this.syncVolumes(run, false);
  }

  // syncVolumes writes set_volumes until the helper has what the owner wants,
  // one at a time, so a slider that moves meanwhile ends at its last place.
  // The first of a session is written even with nobody to name: the helper
  // waits for it. It resolves once the helper has them all, or can't.
  private async syncVolumes(run: Run, first: boolean): Promise<CommandResult> {
    if (run.version !== SCHEMA_V6) return { ok: true };
    run.volumesBusy = true;
    try {
      for (let due = first; ; due = false) {
        const want = this.volumes;
        const changed: PersonVolume[] = [...want].filter(([id, percent]) => run.volumes.get(id) !== percent).map(([principalId, percent]) => ({ principalId, percent }));
        for (const principalId of run.volumes.keys()) if (!want.has(principalId)) changed.push({ principalId, percent: MAX_VOICE_VOLUME_PERCENT });
        if (!due && changed.length === 0) return { ok: true };
        for (let from = 0; ;) {
          const volumes = changed.slice(from, from + VOICE_CONTROL_MAX_VOLUMES_PER_LINE);
          const more = from + volumes.length < changed.length;
          const sent = await this.send({ kind: 'set_volumes', volumes, more }, run);
          if (!sent.ok && sent.error === 'busy') {
            await new Promise((resolve) => setTimeout(resolve, VOLUMES_RETRY_MS));
            continue;
          }
          if (!sent.ok) return sent;
          for (const { principalId, percent } of volumes) {
            if (percent === MAX_VOICE_VOLUME_PERCENT) run.volumes.delete(principalId);
            else run.volumes.set(principalId, percent);
          }
          from += volumes.length;
          if (!more) break;
        }
      }
    } finally {
      run.volumesBusy = false;
    }
  }

  // setShareAudio and setShareAudioMute are v3's and later (issue #1854): in a
  // v1 or v2 session, or with Linux share sound off, they are unsupported and
  // nothing is written. Only main's share sound calls them, after a recorded
  // consent of the target's scope.
  // The target is main's (issue #2557); a v3 or v4 session carries only
  // everything but the call, and an application target is unsupported there.
  setShareAudio(want: { readonly capturing: false } | { readonly capturing: true; readonly applicationName: string; readonly target: ShareTarget }): Promise<CommandResult> {
    if (!this.shareAudio) return Promise.resolve({ ok: false, error: 'unsupported' });
    return this.send(want.capturing ? { kind: 'set_share_audio', capturing: true, applicationName: want.applicationName, target: want.target } : { kind: 'set_share_audio', capturing: false });
  }

  setShareAudioMute(muted: boolean): Promise<CommandResult> {
    if (!this.shareAudio) return Promise.resolve({ ok: false, error: 'unsupported' });
    return this.send({ kind: 'set_share_audio_mute', muted });
  }

  // lose makes a running helper's loss its one state, and stops it.
  private lose(run: Run, reason: LossReason): void {
    if (run.outcome === null && !run.ownerStopped) {
      run.outcome = { status: 'lost', generation: run.generation, reason };
      this.log(`voice: helper ${String(run.generation)} lost: ${reason}`, { ring: true });
      if (this.current === run) this.set(run.outcome);
    }
    run.broken(reason);
    void this.stopRun(run, false);
  }

  // stop ends the current helper, if any, and resolves once it is reaped:
  // within VoiceControlStopKillAfterMS of the call and the reap. It is what
  // a profile switch or sign-out calls before identity changes (#945).
  async stop(): Promise<void> {
    const run = this.current;
    if (run === null) return;
    if (!run.stopping && !run.exited) this.set({ status: 'stopping', generation: run.generation });
    run.ownerStopped = true;
    await this.stopRun(run, true);
    if (this.current === run) this.set({ status: 'idle' });
  }

  private stopRun(run: Run, leave: boolean): Promise<void> {
    if (run.stopped !== null) return run.stopped;
    run.stopping = true;
    run.stopped = (async () => {
      const child = run.child;
      if (child === null || run.exited) {
        run.listening?.close();
        run.socket?.destroy();
        await run.reaped;
        return;
      }
      // leave, unless nothing was started or the session is already over.
      let leaveQueued = false;
      if (leave && run.started && run.version !== null && !finalPhase(run.view?.phase ?? 'starting') && child.stdin.writable) {
        const c = command(run.version, run.nextId++, { kind: 'leave' });
        if (c !== null) {
          try {
            run.tracker.written(c);
            child.stdin.write(encodeCommand(c), (error) => {
              if (error != null) run.socket?.destroy();
            });
            leaveQueued = true;
          } catch {
            // The stop goes on whatever the write did.
          }
        }
      }
      child.stdin.end();
      run.listening?.close();
      // stdin EOF follows Leave on the same pipe. Closing events now can
      // overtake it and start the helper's one-second owner-loss cutoff
      // before it reads Leave (#2424). exitedRun closes the attached socket.
      if (!leaveQueued) run.socket?.destroy();
      // Windows has no graceful signal: kill() there ends the process
      // forcibly, so the SIGTERM step is skipped and the one escalation is
      // the kill (windows-desktop.md §3.6). Still through the ChildProcess
      // object, never a pid or a name.
      const windows = this.platform === 'win32';
      const term = setTimeout(() => {
        if (!run.exited && !windows) {
          this.log(`voice: helper ${String(run.generation)} still running; SIGTERM`, { ring: true });
          child.kill('SIGTERM');
        }
      }, this.timings.termAfterMs);
      const kill = setTimeout(() => {
        if (!run.exited) {
          this.log(`voice: helper ${String(run.generation)} still running; ${windows ? 'killing it' : 'SIGKILL'}`, { ring: true });
          if (windows) child.kill();
          else child.kill('SIGKILL');
        }
      }, this.timings.killAfterMs);
      await run.reaped;
      clearTimeout(term);
      clearTimeout(kill);
      this.log(`voice: helper ${String(run.generation)} reaped`, { ring: true });
    })();
    return run.stopped;
  }
}
