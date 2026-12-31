// The managed voice-helper control protocol as the desktop owner speaks it
// (issue #948; docs/design/tui-voice.md, linux-desktop.md §5): lines framed
// and read exactly as pkg/schema's Go readers read them, over the types
// generated from pkg/schema into web/src/schema/generated.ts.
//
// Input: the bytes of one line (no line feed) from the helper's events
// connection, and the commands the supervisor wants written. Output: a typed
// event or the refusal code the Go reader would give (ParseVoiceControlEvent,
// ParseVoiceControlEventV2, ParseVoiceControlEventV3, the v4 call session’s
// ack, state and error, v5's and v6's events, and ParseVoiceControlPipeAttached);
// command lines.
// Owns: the framing rules (4096 bytes, valid UTF-8, exactly one JSON object,
// no key twice, no lone surrogate escape, exact field names, unknown fields
// ignored), each event's consistency rules, the version negotiation, and the
// owner's reading rules for a stream (the tracker). It does no I/O, so the
// fixtures in pkg/schema/testdata/voice-control*/ drive it directly
// (tests/unit/voice-protocol.test.ts replays every conformance case).
//
// It never repeats a line, a field's value or the nonce in what it returns:
// a refusal is a code and a fixed phrase.
import {
  MAX_VOICE_VOLUME_PERCENT,
  VOICE_CONTROL_MAX_CHANNEL_BYTES,
  VOICE_CONTROL_MAX_HELPER_VERSION_BYTES,
  VOICE_CONTROL_MAX_ID,
  VOICE_CONTROL_MAX_LINE_BYTES,
  VOICE_CONTROL_MAX_SHARE_AUDIO_STREAMS,
  VOICE_CONTROL_MAX_RETRY_IN_MS,
  VOICE_CONTROL_MAX_SERVER_BYTES,
  VOICE_CONTROL_MAX_VERSIONS,
  VOICE_CONTROL_MAX_VOLUMES_PER_LINE,
  VOICE_CONTROL_PIPE_NONCE_CHARS,
  VOICE_DEVICES_MAX_NAME_BYTES,
  voiceControlAckV1,
  voiceControlAckV1Schema,
  voiceControlAckV2,
  voiceControlAckV3,
  voiceControlGetStateV1,
  voiceControlGetStateV1Schema,
  voiceControlGetStateV2,
  voiceControlGetStateV2Schema,
  voiceControlGetStateV3,
  voiceControlGetStateV3Schema,
  voiceControlHelloV1,
  voiceControlLeaveV1,
  voiceControlLeaveV2,
  voiceControlLeaveV3,
  voiceControlPipeAttachedV1,
  voiceControlPipeAttachedV1Schema,
  voiceControlProtocolErrorV1,
  voiceControlProtocolErrorV2,
  voiceControlProtocolErrorV3,
  voiceControlSetDeafenV1,
  voiceControlSetDeafenV2,
  voiceControlSetDeafenV3,
  voiceControlSetDevicesV2,
  voiceControlSetDevicesV3,
  voiceControlSetMuteV1,
  voiceControlSetMuteV2,
  voiceControlSetMuteV3,
  voiceControlSetShareAudioMuteV3,
  voiceControlSetShareAudioV3,
  voiceControlSetTalkModeV2,
  voiceControlSetTalkModeV3,
  voiceControlStartV1,
  voiceControlStartV2,
  voiceControlStartV2Schema,
  voiceControlStartV3,
  voiceControlStartV3Schema,
  voiceControlStartV4,
  voiceControlStartV4Schema,
  type VoiceControlGetStateV4,
  type VoiceControlLeaveV4,
  type VoiceControlSetMuteV4,
  type VoiceControlSetDeafenV4,
  type VoiceControlSetDevicesV4,
  type VoiceControlSetTalkModeV4,
  type VoiceControlSetShareAudioV4,
  type VoiceControlSetShareAudioMuteV4,
  type VoiceControlStartV4,
  voiceControlStateV1,
  voiceControlStateV2,
  voiceControlStateV3,
  type VoiceControlAckV1,
  type VoiceControlAckV2,
  type VoiceControlAckV3,
  type VoiceControlBlock,
  type VoiceControlCapture,
  type VoiceControlErrorCode,
  type VoiceControlEventKind,
  type VoiceControlGetStateV1,
  type VoiceControlGetStateV2,
  type VoiceControlGetStateV3,
  type VoiceControlHelloV1,
  type VoiceControlLeaveV1,
  type VoiceControlLeaveV2,
  type VoiceControlLeaveV3,
  type VoiceControlPhase,
  type VoiceControlPipeAttachedV1,
  type VoiceControlPlayback,
  type VoiceControlProtocolErrorV1,
  type VoiceControlProtocolErrorV2,
  type VoiceControlProtocolErrorV3,
  type VoiceControlPTT,
  type VoiceControlPTTProblem,
  type VoiceControlReason,
  type VoiceControlSetDeafenV1,
  type VoiceControlSetDeafenV2,
  type VoiceControlSetDeafenV3,
  type VoiceControlSetDevicesV2,
  type VoiceControlSetDevicesV3,
  type VoiceControlSetMuteV1,
  type VoiceControlSetMuteV2,
  type VoiceControlSetMuteV3,
  type VoiceControlSetShareAudioMuteV3,
  type VoiceControlSetShareAudioV3,
  type VoiceControlSetTalkModeV2,
  type VoiceControlSetTalkModeV3,
  type VoiceControlShareAudio,
  type VoiceControlShareAudioProblem,
  type VoiceControlShareAudioStreamV3,
  type VoiceControlStartV1,
  type VoiceControlStartV2,
  type VoiceControlStartV3,
  type VoiceControlStateV1,
  type VoiceControlStateV2,
  type VoiceControlStateV3,
  type VoiceControlTalkMode,
  type VoiceShareAudioScope,
  voiceControlSetShareAudioV5,
  voiceControlSetShareAudioV5Schema,
  type VoiceControlSetShareAudioV5,
  voiceControlSetVolumesV6,
  voiceControlSetVolumesV6Schema,
  type VoiceControlSetVolumesV6,
  voiceControlCallQualityV4,
  type VoiceControlCallQualityV4,
  voiceControlGetCallQualityV4,
  type VoiceControlGetCallQualityV4,
} from '../../../web/src/schema/generated.ts';
import type { Validator } from '../../../web/src/schema/validate.ts';
import { validCallId } from '../../shared/private-call.ts';
import { isShareAudioStreams } from '../../shared/share-audio-streams.ts';
import { selectionProblem, validShareAudioApp, validShareAudioWindow, type ShareAudioSelection } from '../../shared/share-audio-selection.ts';

export const SCHEMA_V1 = voiceControlAckV1Schema;
export const SCHEMA_V2 = voiceControlStartV2Schema;
export const SCHEMA_V3 = voiceControlStartV3Schema;
export const SCHEMA_V4 = voiceControlStartV4Schema;
export const SCHEMA_V5 = voiceControlSetShareAudioV5Schema;
export const SCHEMA_V6 = voiceControlSetVolumesV6Schema;
export const PIPE_SCHEMA_V1 = voiceControlPipeAttachedV1Schema;

// The versions this owner implements, best first.
export type Version = typeof SCHEMA_V1 | typeof SCHEMA_V2 | typeof SCHEMA_V3 | typeof SCHEMA_V4 | typeof SCHEMA_V5 | typeof SCHEMA_V6;
// The fallback offer for owners that need neither share sound nor the native
// microphone's participant SID.
export const OWNER_VERSIONS: readonly Version[] = [SCHEMA_V2, SCHEMA_V1];
// When share sound is off (issues #1854, #2554), Linux, Windows and macOS
// still need v5 to relay mute and deafen to conchd. The native helper owns
// the microphone's participant SID, which the renderer needs to report
// either control (#2614). Main sends no share sound commands in this mode.
// v6 is v5 and how loud each person is played (issue #3576).
export const OWNER_VERSIONS_PRESENCE: readonly Version[] = [SCHEMA_V6, SCHEMA_V5, ...OWNER_VERSIONS];
// What it offers with the switch on (the Linux default, issue #2554): v6 first
// (v5 and each person's volume), then v5 (one application's sound, issue
// #2557), then v3, whose only route is everything but the call and which
// share-audio.ts therefore never asks for sound (old-helper), then the
// fallback (v2 silent).
export const OWNER_VERSIONS_SHARE_AUDIO: readonly Version[] = [SCHEMA_V6, SCHEMA_V5, SCHEMA_V3, SCHEMA_V2, SCHEMA_V1];

// set_share_audio's application_name bound and the largest share_audio_sources
// a state may count (linux-share-audio.md §7; pkg/schema/voice_control_v3.go).
export const MAX_APPLICATION_NAME_BYTES = 128;
const VOICE_CONTROL_MAX_SHARE_AUDIO_SOURCES = 1024;

// The scopes this owner writes on Linux (issue #2557, #3184, linux-share-audio.md
// §19, §19.13): everything but the call, the default of every share, or one
// application's sound, the one the person chose from the helper's list or the
// profile remembers (v5 only).
export const LINUX_SHARE_AUDIO_SCOPE = 'system_excluding_call' as const satisfies VoiceShareAudioScope;
export const APPLICATION_SCOPE = 'application' as const satisfies VoiceShareAudioScope;

// What the share's sound is to be: everything but the call (the default,
// #3184, §19.13), or an application by its name from the helper's list or the
// key the profile remembers it by. The window kind (the picked window's
// application, matched by the helper from the title as the pick gave it; with
// none, or no match, the one application playing, else nothing) is #2557's
// former default, which the desktop no longer builds. Main builds the target;
// the page only ever names an app the helper listed, or all apps.
export type ShareTarget =
  | { readonly kind: 'window'; readonly title?: string }
  | { readonly kind: 'app'; readonly name: string }
  | { readonly kind: 'system' };

// The consent scope a target needs.
export function scopeOf(target: ShareTarget): VoiceShareAudioScope {
  return target.kind === 'system' ? LINUX_SHARE_AUDIO_SCOPE : APPLICATION_SCOPE;
}

// ---------------------------------------------------------------- framing

// A refusal: the wire code Go's reader returns, and a fixed phrase that never
// holds anything from the line.
export interface Refusal {
  readonly ok: false;
  readonly code: VoiceControlErrorCode;
  readonly detail: string;
}

function refuse(code: VoiceControlErrorCode, detail: string): Refusal {
  return { ok: false, code, detail };
}

// One decoded JSON value. Numbers keep their text, so an integer field is
// read as Go's encoding/json reads an int64 (no fraction, no exponent).
export type Json =
  | { readonly t: 'str'; readonly v: string }
  | { readonly t: 'num'; readonly raw: string }
  | { readonly t: 'bool'; readonly v: boolean }
  | { readonly t: 'null' }
  | { readonly t: 'arr'; readonly items: readonly Json[] }
  // start and end are the object's span in the text, for a reader that reads
  // the object again under rules of its own (the device list's devices).
  | { readonly t: 'obj'; readonly start: number; readonly end: number };

export type Fields = ReadonlyMap<string, Json>;

const utf8 = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true });

export class Malformed extends Error {}
// Anything but white space after the object: a second value, for a reader
// that tells it from a malformed one.
export class Trailing extends Malformed {}

// A strict JSON reader over one line: exactly RFC 8259, the whitespace Go
// allows, and Go's one extra refusal of a \u escape of a surrogate that is not
// half of a pair (hasLoneSurrogateEscape). Duplicate keys are refused at the
// top level only, as decodeVoiceControlObject does.
export class Reader {
  private at = 0;

  constructor(readonly text: string) {}

  object(): Map<string, Json> {
    this.ws();
    if (this.text[this.at] !== '{') throw new Malformed();
    this.at++;
    const fields = new Map<string, Json>();
    this.ws();
    if (this.text[this.at] === '}') {
      this.at++;
    } else {
      for (;;) {
        this.ws();
        const key = this.string();
        this.ws();
        if (this.text[this.at] !== ':') throw new Malformed();
        this.at++;
        const value = this.value();
        if (fields.has(key)) throw new Duplicate();
        fields.set(key, value);
        this.ws();
        const c = this.text[this.at];
        this.at++;
        if (c === '}') break;
        if (c !== ',') throw new Malformed();
      }
    }
    this.ws();
    if (this.at !== this.text.length) throw new Trailing();
    return fields;
  }

  private ws(): void {
    for (;;) {
      const c = this.text[this.at];
      if (c === ' ' || c === '\t' || c === '\r' || c === '\n') this.at++;
      else return;
    }
  }

  private value(): Json {
    this.ws();
    const c = this.text[this.at];
    switch (c) {
      case '"':
        return { t: 'str', v: this.string() };
      case '{': {
        const start = this.at;
        this.skipObject();
        return { t: 'obj', start, end: this.at };
      }
      case '[':
        return { t: 'arr', items: this.array() };
      case 't':
        this.word('true');
        return { t: 'bool', v: true };
      case 'f':
        this.word('false');
        return { t: 'bool', v: false };
      case 'n':
        this.word('null');
        return { t: 'null' };
      default:
        return { t: 'num', raw: this.number() };
    }
  }

  private word(w: string): void {
    if (this.text.slice(this.at, this.at + w.length) !== w) throw new Malformed();
    this.at += w.length;
  }

  private skipObject(): void {
    this.at++; // {
    this.ws();
    if (this.text[this.at] === '}') {
      this.at++;
      return;
    }
    for (;;) {
      this.ws();
      this.string();
      this.ws();
      if (this.text[this.at] !== ':') throw new Malformed();
      this.at++;
      this.value();
      this.ws();
      const c = this.text[this.at];
      this.at++;
      if (c === '}') return;
      if (c !== ',') throw new Malformed();
    }
  }

  private array(): Json[] {
    this.at++; // [
    const items: Json[] = [];
    this.ws();
    if (this.text[this.at] === ']') {
      this.at++;
      return items;
    }
    for (;;) {
      items.push(this.value());
      this.ws();
      const c = this.text[this.at];
      this.at++;
      if (c === ']') return items;
      if (c !== ',') throw new Malformed();
    }
  }

  private static readonly NUMBER = /-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?/y;

  private number(): string {
    Reader.NUMBER.lastIndex = this.at;
    const m = Reader.NUMBER.exec(this.text);
    if (m === null || m[0] === '') throw new Malformed();
    this.at += m[0].length;
    return m[0];
  }

  private hex4(): number {
    const h = this.text.slice(this.at, this.at + 4);
    if (!/^[0-9A-Fa-f]{4}$/.test(h)) throw new Malformed();
    this.at += 4;
    return Number.parseInt(h, 16);
  }

  private string(): string {
    if (this.text[this.at] !== '"') throw new Malformed();
    this.at++;
    let out = '';
    for (;;) {
      const c = this.text[this.at];
      if (c === undefined) throw new Malformed();
      this.at++;
      if (c === '"') return out;
      if (c < ' ') throw new Malformed();
      if (c !== '\\') {
        out += c;
        continue;
      }
      const e = this.text[this.at];
      this.at++;
      switch (e) {
        case '"':
        case '\\':
        case '/':
          out += e;
          break;
        case 'b':
          out += '\b';
          break;
        case 'f':
          out += '\f';
          break;
        case 'n':
          out += '\n';
          break;
        case 'r':
          out += '\r';
          break;
        case 't':
          out += '\t';
          break;
        case 'u': {
          const unit = this.hex4();
          if (unit >= 0xdc00 && unit <= 0xdfff) throw new LoneSurrogate();
          if (unit >= 0xd800 && unit < 0xdc00) {
            if (this.text.slice(this.at, this.at + 2) !== '\\u') throw new LoneSurrogate();
            this.at += 2;
            const low = this.hex4();
            if (low < 0xdc00 || low > 0xdfff) throw new LoneSurrogate();
            out += String.fromCharCode(unit, low);
          } else {
            out += String.fromCharCode(unit);
          }
          break;
        }
        default:
          throw new Malformed();
      }
    }
  }
}

export class Duplicate extends Error {}
export class LoneSurrogate extends Error {}

// decodeObject applies the framing rules shared by every reader
// (decodeVoiceControlObject) and returns the object's fields.
export function decodeObject(line: Uint8Array): { readonly ok: true; readonly fields: Fields } | Refusal {
  if (line.length > VOICE_CONTROL_MAX_LINE_BYTES) return refuse('too_long', 'the line is too long');
  let text: string;
  try {
    text = utf8.decode(line);
  } catch {
    return refuse('malformed', 'not valid UTF-8');
  }
  if (text.includes('\n')) return refuse('malformed', 'a line feed inside the line');
  try {
    return { ok: true, fields: new Reader(text).object() };
  } catch (err) {
    if (err instanceof Duplicate) return refuse('malformed', 'a key given twice');
    if (err instanceof LoneSurrogate) return refuse('malformed', 'a lone surrogate escape');
    return refuse('malformed', 'not exactly one JSON object');
  }
}

// ----------------------------------------------------------- field readers

const INTEGER = /^(?:0|-?[1-9][0-9]*)$/;
const INT64_MIN = -(2n ** 63n);
const INT64_MAX = 2n ** 63n - 1n;

// asInt reads integer text in int64 range, refusing negative zero as the Go
// and Rust protocol readers do. Values past VOICE_CONTROL_MAX_ID are clamped to one
// past it, which every caller refuses.
function asInt(v: Json | undefined): number | undefined {
  if (v?.t !== 'num' || !INTEGER.test(v.raw)) return undefined;
  const n = BigInt(v.raw);
  if (n < INT64_MIN || n > INT64_MAX) return undefined;
  if (n > BigInt(VOICE_CONTROL_MAX_ID)) return VOICE_CONTROL_MAX_ID + 1;
  if (n < -BigInt(VOICE_CONTROL_MAX_ID)) return -VOICE_CONTROL_MAX_ID - 1;
  return Number(n);
}

function fieldString(fields: Fields, key: string): string | undefined {
  const v = fields.get(key);
  return v?.t === 'str' ? v.v : undefined;
}

// FieldReader takes fields by exact name and remembers the first required
// one that was missing, null or of the wrong type (Go's fieldReader).
class FieldReader {
  missing = '';

  constructor(private readonly fields: Fields) {}

  private miss(key: string): void {
    if (this.missing === '') this.missing = key;
  }

  str(key: string): string {
    const v = this.fields.get(key);
    if (v?.t === 'str') return v.v;
    this.miss(key);
    return '';
  }

  // optWord: absent is none; present, it must be a non-empty string.
  optWord(key: string): string | undefined {
    const v = this.fields.get(key);
    if (v === undefined) return undefined;
    if (v.t === 'str' && v.v !== '') return v.v;
    this.miss(key);
    return undefined;
  }

  int(key: string): number {
    const n = asInt(this.fields.get(key));
    if (n !== undefined) return n;
    this.miss(key);
    return 0;
  }

  optInt(key: string): number | undefined {
    const v = this.fields.get(key);
    if (v === undefined) return undefined;
    const n = asInt(v);
    if (n === undefined) this.miss(key);
    return n;
  }

  bool(key: string): boolean {
    const v = this.fields.get(key);
    if (v?.t === 'bool') return v.v;
    this.miss(key);
    return false;
  }

  // strs: an array of strings; a null element is "" as encoding/json reads
  // it, which every caller then refuses as not a word of its vocabulary.
  strs(key: string): string[] {
    const v = this.fields.get(key);
    if (v?.t !== 'arr') {
      this.miss(key);
      return [];
    }
    const out: string[] = [];
    for (const item of v.items) {
      if (item.t === 'str') out.push(item.v);
      else if (item.t === 'null') out.push('');
      else {
        this.miss(key);
        return [];
      }
    }
    return out;
  }
}

// ------------------------------------------------------- consistency rules

const VERSION_NAME = /^conch\.voice_control\.v[1-9][0-9]{0,3}$/;
const ACK_REFUSALS: readonly string[] = ['unknown_kind', 'invalid', 'already_started', 'stopping'];
const FATAL: readonly string[] = ['too_long', 'malformed', 'unknown_schema', 'invalid', 'id_not_increasing', 'not_started'];
const BLOCK_ORDER: readonly VoiceControlBlock[] = [
  'not_connected',
  'no_publish_grant',
  'no_microphone',
  'deafened',
  'muted',
  'key_device_lost',
  'max_transmit',
];
const PHASES: readonly string[] = ['starting', 'connecting', 'connected', 'reconnecting', 'stopping', 'stopped', 'failed'];
const RETRY_REASONS: readonly string[] = [
  'room_deleted',
  'participant_removed',
  'connection_lost',
  'reconnect_timed_out',
  'connect_failed',
  'server_unreachable',
  'voice_unavailable',
  'no_session',
  'server_shutdown',
];
const STOP_REASONS: readonly string[] = ['left', 'owner_lost', 'signal'];
const FAIL_REASONS: readonly string[] = [
  'not_signed_in',
  'identity_mismatch',
  'bad_environment',
  'bad_config',
  'voice_requires_auth',
  'not_a_person',
  'voice_not_allowed',
  'not_a_member',
  'voice_not_configured',
  'duplicate_identity',
  // A moderator removed the person from voice only (issue #1457). v2's alone:
  // stateProblem refuses it in a v1 state, as VoiceControlStateV1.Validate does.
  'voice_removed',
  'audio_unavailable',
  'server_unreachable',
  'start_timeout',
  'protocol_error',
  'internal_error',
];
const ALL_REASONS: readonly string[] = [...RETRY_REASONS, ...STOP_REASONS, ...FAIL_REASONS];
// The reasons v2 has and v1 does not: v1's are the ones it was published with.
const V2_ONLY_REASONS: readonly string[] = ['voice_removed'];

export function finalPhase(phase: VoiceControlPhase): boolean {
  return phase === 'stopped' || phase === 'failed';
}

function validId(n: number): boolean {
  return Number.isSafeInteger(n) && n >= 1 && n <= VOICE_CONTROL_MAX_ID;
}

function helloProblem(h: VoiceControlHelloV1): string | null {
  if (h.seq !== 1) return 'hello seq must be 1';
  if (h.versions.length === 0 || h.versions.length > VOICE_CONTROL_MAX_VERSIONS) return 'hello versions out of range';
  for (let i = 0; i < h.versions.length; i++) {
    const v = h.versions[i] ?? '';
    if (!VERSION_NAME.test(v)) return 'hello version is not a voice control schema name';
    if (h.versions.slice(0, i).includes(v)) return 'hello offers a version twice';
  }
  const bytes = Buffer.from(h.helper_version, 'utf8');
  if (bytes.length === 0 || bytes.length > VOICE_CONTROL_MAX_HELPER_VERSION_BYTES) return 'hello helper_version out of range';
  for (const b of bytes) if (b < 0x20 || b > 0x7e) return 'hello helper_version is not printable ASCII';
  return null;
}

function ackProblem(a: { id: number; ok: boolean; error?: VoiceControlErrorCode | undefined }): string | null {
  if (!validId(a.id)) return 'ack id out of range';
  if (a.ok && a.error !== undefined) return 'ack with ok has an error';
  if (!a.ok && (a.error === undefined || !ACK_REFUSALS.includes(a.error))) return 'ack error is not a refusal';
  return null;
}

function blockedProblem(blocked: readonly string[]): string | null {
  let last = -1;
  for (const b of blocked) {
    const at = BLOCK_ORDER.indexOf(b as VoiceControlBlock);
    if (at < 0) return 'state block reason not recognized';
    if (at <= last) return 'state block reasons out of order';
    last = at;
  }
  return null;
}

function reasonProblem(phase: VoiceControlPhase, reason: VoiceControlReason | undefined, retry: number | undefined): string | null {
  if (reason !== undefined && !ALL_REASONS.includes(reason)) return 'state reason not recognized';
  switch (phase) {
    case 'starting':
    case 'connecting':
    case 'connected':
      if (reason !== undefined) return 'state phase takes no reason';
      break;
    case 'reconnecting':
      if (reason !== undefined && !RETRY_REASONS.includes(reason)) return 'state reason is not a reason to reconnect';
      break;
    case 'stopping':
      if (reason === undefined || !(STOP_REASONS.includes(reason) || FAIL_REASONS.includes(reason))) return 'state reason is not a reason to stop';
      break;
    case 'stopped':
      if (reason === undefined || !STOP_REASONS.includes(reason)) return 'state stopped needs a stop reason';
      break;
    case 'failed':
      if (reason === undefined || !FAIL_REASONS.includes(reason)) return 'state reason is not a reason to fail';
      break;
  }
  if (retry !== undefined) {
    if (phase !== 'reconnecting' || reason === undefined) return 'state retry_in_ms only while reconnecting for a reason';
    if (retry < 0 || retry > VOICE_CONTROL_MAX_RETRY_IN_MS) return 'state retry_in_ms out of range';
  }
  return null;
}

interface StateCore {
  seq: number;
  phase: VoiceControlPhase;
  reason?: VoiceControlReason | undefined;
  retry_in_ms?: number | undefined;
  capture: VoiceControlCapture;
  transmitting: boolean;
  muted: boolean;
  deafened: boolean;
  blocked: VoiceControlBlock[];
  ptt: VoiceControlPTT;
  ptt_problem?: VoiceControlPTTProblem | undefined;
}

// stateProblem is VoiceControlStateV1.Validate, and with v2 the
// VoiceControlStateV2.Validate changes (playback and talk_mode).
function stateProblem(s: StateCore, v2?: { playback: VoiceControlPlayback; talk_mode: VoiceControlTalkMode }): string | null {
  if (!validId(s.seq)) return 'seq out of range';
  if (!PHASES.includes(s.phase)) return 'state phase not recognized';
  const live = s.phase === 'connecting' || s.phase === 'connected' || s.phase === 'reconnecting';
  if (live && s.ptt === 'unknown') return 'state must say whether the key device is read';
  if (v2 !== undefined) {
    if (live && v2.playback === 'off') return 'state must have playback on or unavailable';
    if (s.phase === 'starting' && v2.talk_mode !== 'push_to_talk') return 'state starting must be push_to_talk';
    if (v2.playback !== 'off' && (s.phase === 'starting' || finalPhase(s.phase))) return 'state must have playback off';
  }
  const blocked = blockedProblem(s.blocked);
  if (blocked !== null) return blocked;
  if (v2 === undefined && s.reason !== undefined && V2_ONLY_REASONS.includes(s.reason)) return 'state reason is not a reason of v1';
  const reason = reasonProblem(s.phase, s.reason, s.retry_in_ms);
  if (reason !== null) return reason;
  const problem = s.ptt === 'unavailable' || s.ptt === 'lost';
  if (problem && s.ptt_problem === undefined) return 'state ptt needs a ptt_problem';
  if (!problem && s.ptt_problem !== undefined) return 'state ptt takes no ptt_problem';
  const blocks = (b: VoiceControlBlock): boolean => s.blocked.includes(b);
  if (s.muted !== blocks('muted')) return 'state muted disagrees with its block';
  if (s.deafened !== blocks('deafened')) return 'state deafened disagrees with its block';
  const open = v2?.talk_mode === 'open';
  if (open) {
    if (blocks('key_device_lost')) return 'state in open mode cannot block with key_device_lost';
  } else if ((s.ptt === 'lost') !== blocks('key_device_lost')) {
    return 'state ptt lost disagrees with its block';
  }
  if (s.phase !== 'connected' && !blocks('not_connected')) return 'state must block with not_connected';
  if (s.capture === 'on' && blocks('no_microphone')) return 'state capture on and no_microphone';
  if (s.capture === 'unavailable' && !blocks('no_microphone')) return 'state capture unavailable without no_microphone';
  if (s.capture !== 'off' && (s.phase === 'starting' || finalPhase(s.phase))) return 'state must have capture off';
  if (s.transmitting) {
    if (s.blocked.length !== 0) return 'state transmitting while blocked';
    if (s.capture !== 'on') return 'state transmitting without capture';
    if (!open && s.ptt !== 'ready') return 'state transmitting without ptt ready';
  }
  return null;
}

// shareAudioProblem is VoiceControlStateV3.Validate's four rules about the
// share's sound, over the rules of v2 that stateProblem has already applied:
// off in starting and the final phases; a problem exactly when unavailable
// (no_sources never, for it), and no_sources beside on and nothing else;
// sources 0 unless on, and with on 0 exactly when no_sources.
function shareAudioProblem(s: VoiceControlStateV3): string | null {
  const off = s.share_audio === 'off';
  if (!off && (s.phase === 'starting' || finalPhase(s.phase))) return 'state in this phase must have share_audio off';
  if (s.share_audio_sources < 0 || s.share_audio_sources > VOICE_CONTROL_MAX_SHARE_AUDIO_SOURCES) return 'share_audio_sources out of range';
  const problem = s.share_audio_problem;
  switch (s.share_audio) {
    case 'off':
      if (problem !== undefined) return 'share_audio off takes no share_audio_problem';
      break;
    case 'unavailable':
      if (problem === undefined || problem === 'no_sources') return 'share_audio unavailable needs a problem other than no_sources';
      break;
    case 'on':
      if (problem !== undefined && problem !== 'no_sources') return 'share_audio on takes no problem but no_sources';
      if ((problem === 'no_sources') !== (s.share_audio_sources === 0)) return 'no_sources must agree with share_audio_sources being 0';
      break;
  }
  if (s.share_audio !== 'on' && s.share_audio_sources !== 0) return 'share_audio_sources must be 0 unless share_audio is on';
  return null;
}

// ------------------------------------------------------------------ events

export type EventV1 =
  | { readonly kind: 'hello'; readonly seq: number; readonly hello: VoiceControlHelloV1 }
  | { readonly kind: 'ack'; readonly seq: number; readonly ack: VoiceControlAckV1 }
  | { readonly kind: 'state'; readonly seq: number; readonly state: VoiceControlStateV1 }
  | { readonly kind: 'protocol_error'; readonly seq: number; readonly error: VoiceControlProtocolErrorV1 }
  | { readonly kind: 'unknown'; readonly seq: number };

export type EventV2 =
  | { readonly kind: 'ack'; readonly seq: number; readonly ack: VoiceControlAckV2 }
  | { readonly kind: 'state'; readonly seq: number; readonly state: VoiceControlStateV2 }
  | { readonly kind: 'protocol_error'; readonly seq: number; readonly error: VoiceControlProtocolErrorV2 }
  | { readonly kind: 'unknown'; readonly seq: number };

export type EventV3 =
  | { readonly kind: 'ack'; readonly seq: number; readonly ack: VoiceControlAckV3 }
  // selection: a v5 state's, present exactly while share_audio is on.
  | { readonly kind: 'state'; readonly seq: number; readonly state: VoiceControlStateV3; readonly selection?: ShareAudioSelection; readonly participantSid?: string }
  | { readonly kind: 'protocol_error'; readonly seq: number; readonly error: VoiceControlProtocolErrorV3 }
  // v4's and later: one person's call quality, before the ack of the
  // get_call_quality that asked for it (issue #2826).
  | { readonly kind: 'call_quality'; readonly seq: number; readonly quality: VoiceControlCallQualityV4 }
  | { readonly kind: 'unknown'; readonly seq: number };

export type Parsed<T> = ({ readonly ok: true } & T) | Refusal;

// checked runs the generated validator over a value this module built: the
// shape and every vocabulary come from pkg/schema, not from here.
function checked<T>(validator: Validator<T>, value: T): string | null {
  return validator(value).length === 0 ? null : 'not of the generated type';
}

const KNOWN_EVENTS: readonly string[] = ['hello', 'ack', 'state', 'protocol_error'];

interface Head {
  readonly fields: Fields;
  readonly seq: number;
  readonly kind: VoiceControlEventKind | null;
  // The kind as written, for the kinds only later versions have.
  readonly named: string;
}

function eventHead(line: Uint8Array, version: Version): { readonly ok: true; readonly head: Head } | Refusal {
  const decoded = decodeObject(line);
  if (!decoded.ok) return decoded;
  const { fields } = decoded;
  if (fieldString(fields, 'schema') !== version) return refuse('unknown_schema', 'schema is not the version in use');
  const seq = asInt(fields.get('seq'));
  if (seq === undefined || !validId(seq)) return refuse('invalid', 'seq out of range');
  const kind = fieldString(fields, 'kind');
  if (kind === undefined || kind === '') return refuse('invalid', 'kind must be a string');
  return { ok: true, head: { fields, seq, kind: KNOWN_EVENTS.includes(kind) ? (kind as VoiceControlEventKind) : null, named: kind } };
}

function done<T>(r: FieldReader, problem: string | null, value: T): Parsed<T> {
  if (r.missing !== '') return refuse('invalid', 'a field is missing or of the wrong type');
  if (problem !== null) return refuse('invalid', problem);
  return { ok: true, ...value };
}

// parseEventV1 is ParseVoiceControlEvent: the hello always, and every event
// of a v1 session.
export function parseEventV1(line: Uint8Array): Parsed<{ event: EventV1 }> {
  const h = eventHead(line, SCHEMA_V1);
  if (!h.ok) return h;
  const { fields, seq, kind } = h.head;
  if (kind === null) return { ok: true, event: { kind: 'unknown', seq } };
  const r = new FieldReader(fields);
  switch (kind) {
    case 'hello': {
      const hello: VoiceControlHelloV1 = { schema: SCHEMA_V1, kind, seq, versions: r.strs('versions'), helper_version: r.str('helper_version') };
      return done(r, r.missing === '' ? (helloProblem(hello) ?? checked(voiceControlHelloV1, hello)) : null, { event: { kind, seq, hello } });
    }
    case 'ack': {
      const ack: VoiceControlAckV1 = { schema: SCHEMA_V1, kind, seq, id: r.int('id'), ok: r.bool('ok') };
      const error = r.optWord('error');
      if (error !== undefined) ack.error = error as VoiceControlErrorCode;
      return done(r, r.missing === '' ? (ackProblem(ack) ?? checked(voiceControlAckV1, ack)) : null, { event: { kind, seq, ack } });
    }
    case 'state': {
      const state = readStateV1(r, seq);
      return done(r, r.missing === '' ? (stateProblem(state) ?? checked(voiceControlStateV1, state)) : null, { event: { kind, seq, state } });
    }
    case 'protocol_error': {
      const error: VoiceControlProtocolErrorV1 = { schema: SCHEMA_V1, kind, seq, code: r.str('code') as VoiceControlErrorCode };
      const problem = FATAL.includes(error.code) ? checked(voiceControlProtocolErrorV1, error) : 'protocol_error code does not end the session';
      return done(r, r.missing === '' ? problem : null, { event: { kind, seq, error } });
    }
  }
}

function readStateV1(r: FieldReader, seq: number): VoiceControlStateV1 {
  const state: VoiceControlStateV1 = {
    schema: SCHEMA_V1,
    kind: 'state',
    seq,
    phase: r.str('phase') as VoiceControlPhase,
    capture: 'off',
    transmitting: false,
    muted: false,
    deafened: false,
    blocked: [],
    ptt: 'unknown',
  };
  const reason = r.optWord('reason');
  const retry = r.optInt('retry_in_ms');
  state.capture = r.str('capture') as VoiceControlCapture;
  state.transmitting = r.bool('transmitting');
  state.muted = r.bool('muted');
  state.deafened = r.bool('deafened');
  state.blocked = r.strs('blocked') as VoiceControlBlock[];
  state.ptt = r.str('ptt') as VoiceControlPTT;
  const problem = r.optWord('ptt_problem');
  if (reason !== undefined) state.reason = reason as VoiceControlReason;
  if (retry !== undefined) state.retry_in_ms = retry;
  if (problem !== undefined) state.ptt_problem = problem as VoiceControlPTTProblem;
  return state;
}

// parseEventV2 is ParseVoiceControlEventV2: every event of a v2 session after
// the hello. A hello in v2 is invalid.
export function parseEventV2(line: Uint8Array): Parsed<{ event: EventV2 }> {
  const h = eventHead(line, SCHEMA_V2);
  if (!h.ok) return h;
  const { fields, seq, kind } = h.head;
  if (kind === null) return { ok: true, event: { kind: 'unknown', seq } };
  const r = new FieldReader(fields);
  switch (kind) {
    case 'hello':
      return refuse('invalid', 'a hello is written in v1 only');
    case 'ack': {
      const ack: VoiceControlAckV2 = { schema: SCHEMA_V2, kind, seq, id: r.int('id'), ok: r.bool('ok') };
      const error = r.optWord('error');
      if (error !== undefined) ack.error = error as VoiceControlErrorCode;
      return done(r, r.missing === '' ? (ackProblem(ack) ?? checked(voiceControlAckV2, ack)) : null, { event: { kind, seq, ack } });
    }
    case 'state': {
      const v1 = readStateV1(r, seq);
      // Field order as Go reads them does not matter: every field is read.
      const state: VoiceControlStateV2 = {
        ...v1,
        schema: SCHEMA_V2,
        playback: r.str('playback') as VoiceControlPlayback,
        talk_mode: r.str('talk_mode') as VoiceControlTalkMode,
      };
      const problem = r.missing === '' ? (stateProblem(state, state) ?? checked(voiceControlStateV2, state)) : null;
      return done(r, problem, { event: { kind, seq, state } });
    }
    case 'protocol_error': {
      const error: VoiceControlProtocolErrorV2 = { schema: SCHEMA_V2, kind, seq, code: r.str('code') as VoiceControlErrorCode };
      const problem = FATAL.includes(error.code) ? checked(voiceControlProtocolErrorV2, error) : 'protocol_error code does not end the session';
      return done(r, r.missing === '' ? problem : null, { event: { kind, seq, error } });
    }
  }
}

// The labels are optional diagnostics. A bad list leaves the capture status usable.
function shareAudioStreams(value: Json | undefined, line: Uint8Array): VoiceControlShareAudioStreamV3[] | undefined {
  if (value?.t !== 'arr' || value.items.length === 0 || value.items.length > VOICE_CONTROL_MAX_SHARE_AUDIO_STREAMS) return undefined;
  const text = utf8.decode(line); // eventHead already checked the framing.
  const streams: unknown[] = [];
  for (const row of value.items) {
    if (row.t !== 'obj') return undefined;
    try {
      const fields = new Reader(text.slice(row.start, row.end)).object();
      streams.push(Object.fromEntries([...fields].map(([key, field]) => [key, field.t === 'str' ? field.v : null])));
    } catch {
      return undefined;
    }
  }
  return isShareAudioStreams(streams) ? streams : undefined;
}

function processingProblem(field: Json | undefined, line: Uint8Array): string | null {
  if (field?.t !== 'obj') return 'state needs microphone processing';
  try {
    const reader = new FieldReader(new Reader(utf8.decode(line).slice(field.start, field.end)).object());
    const echo = reader.bool('echo_cancellation');
    const noise = reader.bool('noise_suppression');
    if (reader.missing === '' && echo === noise) return null;
  } catch {
    // Malformed nested fields are refused as invalid state.
  }
  return 'invalid microphone processing';
}

// parseEventV3 is ParseVoiceControlEventV3: every event of a v3 session after
// the hello. A v3 state adds share-audio status and optional diagnostics to
// v2's state. A v1 or v2 line in a v3 session is
// unknown_schema, and a hello in v3 is invalid (it is v1's, read before the
// version is chosen).
// The desktop uses the shared ack, state and error fields in v4 and v5; a v5
// state adds what the share's sound is (ParseVoiceControlEventV5), and v6's
// events are v5's.
export function parseEventV3(line: Uint8Array, version: typeof SCHEMA_V3 | typeof SCHEMA_V4 | typeof SCHEMA_V5 | typeof SCHEMA_V6 = SCHEMA_V3): Parsed<{ event: EventV3 }> {
  const v5 = version === SCHEMA_V5 || version === SCHEMA_V6;
  const h = eventHead(line, version);
  if (!h.ok) return h;
  const { fields, seq, kind, named } = h.head;
  if (version !== SCHEMA_V3 && named === 'call_quality') return readCallQuality(fields, seq);
  if (kind === null) return { ok: true, event: { kind: 'unknown', seq } };
  const r = new FieldReader(fields);
  switch (kind) {
    case 'hello':
      return refuse('invalid', 'a hello is written in v1 only');
    case 'ack': {
      const ack: VoiceControlAckV3 = { schema: SCHEMA_V3, kind, seq, id: r.int('id'), ok: r.bool('ok') };
      const error = r.optWord('error');
      if (error !== undefined) ack.error = error as VoiceControlErrorCode;
      return done(r, r.missing === '' ? (ackProblem(ack) ?? checked(voiceControlAckV3, ack)) : null, { event: { kind, seq, ack } });
    }
    case 'state': {
      const v1 = readStateV1(r, seq);
      const state: VoiceControlStateV3 = {
        ...v1,
        schema: SCHEMA_V3,
        playback: r.str('playback') as VoiceControlPlayback,
        talk_mode: r.str('talk_mode') as VoiceControlTalkMode,
        share_audio: r.str('share_audio') as VoiceControlShareAudio,
        share_audio_muted: r.bool('share_audio_muted'),
        share_audio_sources: r.int('share_audio_sources'),
      };
      const problem = r.optWord('share_audio_problem');
      if (problem !== undefined) state.share_audio_problem = problem as VoiceControlShareAudioProblem;
      const streams = version === SCHEMA_V3 && state.share_audio === 'on' ? shareAudioStreams(fields.get('share_audio_streams'), line) : undefined;
      if (streams !== undefined) state.share_audio_streams = streams;
      const selection = v5 ? readSelection(r, fields) : undefined;
      const participantSid = v5 ? r.optWord('participant_sid') : undefined;
      const why = r.missing === '' ? (
        stateProblem(state, state) ?? shareAudioProblem(state) ?? checked(voiceControlStateV3, state) ??
        (version === SCHEMA_V3 ? null : processingProblem(fields.get('processing'), line)) ??
        (participantSid !== undefined && state.phase !== 'connected' ? 'participant_sid comes only while connected' : null) ??
        (v5 ? selectionPresence(state, selection) : null)
      ) : null;
      // A selection is kept only once selectionPresence found it whole and valid.
      return done(r, why, { event: {
        kind, seq, state,
        ...(selection === undefined || selection === null ? {} : { selection: selection as ShareAudioSelection }),
        ...(participantSid === undefined ? {} : { participantSid }),
      } });
    }
    case 'protocol_error': {
      const error: VoiceControlProtocolErrorV3 = { schema: SCHEMA_V3, kind, seq, code: r.str('code') as VoiceControlErrorCode };
      const problem = FATAL.includes(error.code) ? checked(voiceControlProtocolErrorV3, error) : 'protocol_error code does not end the session';
      return done(r, r.missing === '' ? problem : null, { event: { kind, seq, error } });
    }
  }
}

// readCallQuality is VoiceControlCallQualityV4 with its limits: a person, and
// the numbers the helper has of them. One it has none of is absent.
function readCallQuality(fields: Fields, seq: number): Parsed<{ event: EventV3 }> {
  const r = new FieldReader(fields);
  const quality: VoiceControlCallQualityV4 = { schema: SCHEMA_V4, kind: 'call_quality', seq, principal_id: r.int('principal_id') };
  const loss = r.optInt('loss_basis_points');
  const jitter = r.optInt('jitter_us');
  const rtt = r.optInt('rtt_us');
  if (loss !== undefined) quality.loss_basis_points = loss;
  if (jitter !== undefined) quality.jitter_us = jitter;
  if (rtt !== undefined) quality.rtt_us = rtt;
  return done(r, r.missing === '' ? checked(voiceControlCallQualityV4, quality) : null, { event: { kind: 'call_quality', seq, quality } });
}

// readSelection reads a v5 state's selection fields: null when none is there,
// a partial one when some are (selectionPresence refuses it unless whole).
function readSelection(r: FieldReader, fields: Fields): ShareAudioSelection | Partial<ShareAudioSelection> | null {
  const selection = r.optWord('share_audio_selection');
  const app = r.optWord('share_audio_app');
  const listed = fields.get('share_audio_apps');
  const apps = listed === undefined || listed.t === 'null' ? undefined : r.strs('share_audio_apps');
  if (selection === undefined && app === undefined && apps === undefined) return null;
  return {
    ...(selection === undefined ? {} : { selection: selection as ShareAudioSelection['selection'] }),
    ...(app === undefined ? {} : { app }),
    ...(apps === undefined ? {} : { apps }),
  };
}

// selectionPresence: the selection fields come exactly with share_audio on,
// all of them that the selection needs, under v5's rule.
function selectionPresence(state: VoiceControlStateV3, selection: ShareAudioSelection | Partial<ShareAudioSelection> | null | undefined): string | null {
  const on = state.share_audio === 'on';
  if (!on) return selection === null || selection === undefined ? null : 'the share sound selection comes only with share_audio on';
  if (selection?.selection === undefined || selection.apps === undefined) return 'share_audio on needs share_audio_selection and share_audio_apps';
  return selectionProblem(selection as ShareAudioSelection, state.share_audio_sources);
}

// ------------------------------------------------------------ attach line

const BASE64URL = /^[A-Za-z0-9_-]*$/;
const NONCE_LAST = 'AEIMQUYcgkosw048';

// validNonce is ValidateVoiceControlPipeNonce: 43 characters of canonical
// unpadded base64url, the encoding of 32 bytes.
export function validNonce(nonce: string): boolean {
  return nonce.length === VOICE_CONTROL_PIPE_NONCE_CHARS && BASE64URL.test(nonce) && NONCE_LAST.includes(nonce.slice(-1));
}

// parseAttached is ParseVoiceControlPipeAttached: the first line on the
// events endpoint. Whether the nonce is the owner's is the caller's to decide,
// in constant time. Nothing it returns holds the nonce but the value itself.
export function parseAttached(line: Uint8Array): Parsed<{ attached: VoiceControlPipeAttachedV1 }> {
  const decoded = decodeObject(line);
  if (!decoded.ok) return decoded;
  const { fields } = decoded;
  if (fieldString(fields, 'schema') !== PIPE_SCHEMA_V1) return refuse('unknown_schema', 'not an attach line');
  const kind = fieldString(fields, 'kind');
  if (kind === undefined || kind === '') return refuse('invalid', 'kind must be a string');
  const nonce = fieldString(fields, 'nonce');
  if (nonce === undefined || !validNonce(nonce)) return refuse('invalid', 'the nonce is not well-formed');
  if (kind !== 'attached') return refuse('unknown_kind', 'not a kind of the attach schema');
  const attached: VoiceControlPipeAttachedV1 = { schema: PIPE_SCHEMA_V1, kind, nonce };
  if (voiceControlPipeAttachedV1(attached).length !== 0) return refuse('invalid', 'not of the generated type');
  return { ok: true, attached };
}

// ---------------------------------------------------------------- commands

export interface StartParams {
  readonly server: string;
  readonly channel: string;
  readonly principalId: number;
  readonly muted: boolean;
  readonly deafened: boolean;
}

export type Command =
  | VoiceControlStartV1
  | VoiceControlStartV2
  | VoiceControlSetMuteV1
  | VoiceControlSetMuteV2
  | VoiceControlSetDeafenV1
  | VoiceControlSetDeafenV2
  | VoiceControlGetStateV1
  | VoiceControlGetStateV2
  | VoiceControlLeaveV1
  | VoiceControlLeaveV2
  | VoiceControlSetDevicesV2
  | VoiceControlSetTalkModeV2
  | VoiceControlStartV3
  | VoiceControlSetMuteV3
  | VoiceControlSetDeafenV3
  | VoiceControlGetStateV3
  | VoiceControlLeaveV3
  | VoiceControlSetDevicesV3
  | VoiceControlSetTalkModeV3
  | VoiceControlSetShareAudioV3
  | VoiceControlSetShareAudioMuteV3
  | VoiceControlGetStateV4
  | VoiceControlLeaveV4
  | VoiceControlSetMuteV4
  | VoiceControlSetDeafenV4
  | VoiceControlSetDevicesV4
  | VoiceControlSetTalkModeV4
  | VoiceControlSetShareAudioV4
  | VoiceControlSetShareAudioMuteV4
  | VoiceControlStartV4
  | VoiceControlGetCallQualityV4
  | CarriedV5
  | VoiceControlSetShareAudioV5
  | CarriedV6
  | VoiceControlSetVolumesV6;

// A v4 command carried into v5 unchanged but for its schema.
type WithSchemaV5<T> = T extends { readonly schema: unknown } ? Omit<T, 'schema'> & { schema: typeof SCHEMA_V5 } : never;
type CarriedV5 = WithSchemaV5<
  | VoiceControlGetStateV4
  | VoiceControlLeaveV4
  | VoiceControlSetMuteV4
  | VoiceControlSetDeafenV4
  | VoiceControlSetDevicesV4
  | VoiceControlSetTalkModeV4
  | VoiceControlSetShareAudioMuteV4
  | VoiceControlStartV4
  | VoiceControlGetCallQualityV4
>;

// A v5 command carried into v6 unchanged but for its schema.
type WithSchemaV6<T> = T extends { readonly schema: unknown } ? Omit<T, 'schema'> & { schema: typeof SCHEMA_V6 } : never;
type CarriedV6 = WithSchemaV6<CarriedV5 | VoiceControlSetShareAudioV5>;

// How loud one person's voice is played, 0 (silence) to 100 (as sent).
export interface PersonVolume {
  readonly principalId: number;
  readonly percent: number;
}

// The owner's wishes, before the version and the id are known.
export type Want =
  | { readonly kind: 'set_mute'; readonly muted: boolean }
  | { readonly kind: 'set_deafen'; readonly deafened: boolean }
  | { readonly kind: 'get_state' }
  // v4's and later: each person's call quality, once (issue #2826).
  | { readonly kind: 'get_call_quality' }
  | { readonly kind: 'leave' }
  | { readonly kind: 'set_devices'; readonly input?: string; readonly output?: string }
  | { readonly kind: 'set_talk_mode'; readonly talkMode: VoiceControlTalkMode }
  // v3's and later. The scope follows from the target (scopeOf): v3 and v4
  // carry only everything but the call, v5 one application as well. Main
  // builds the target; a page's word reaches it only as an application name
  // the helper itself listed, checked again here.
  | { readonly kind: 'set_share_audio'; readonly capturing: false }
  | { readonly kind: 'set_share_audio'; readonly capturing: true; readonly applicationName: string; readonly target: ShareTarget }
  | { readonly kind: 'set_share_audio_mute'; readonly muted: boolean }
  // v6's: how loud these people's voices are played, at most
  // VOICE_CONTROL_MAX_VOLUMES_PER_LINE of them; more says that the next one
  // belongs with it. The helper plays nobody until the first without more.
  | { readonly kind: 'set_volumes'; readonly volumes: readonly PersonVolume[]; readonly more: boolean };

const CONTROL = /\p{Cc}/u;
const LONE_SURROGATE = /\p{Cs}/u;

// validServer is validateVoiceControlServer for the addresses main uses: an
// http(s) URL with a lower-case host, no user, query, fragment or trailing
// slash.
export function validServer(server: string): boolean {
  if (server === '' || Buffer.byteLength(server, 'utf8') > VOICE_CONTROL_MAX_SERVER_BYTES) return false;
  let u: URL;
  try {
    u = new URL(server);
  } catch {
    return false;
  }
  if (!/^https?:\/\//.test(server)) return false;
  const rawHost = server.slice(server.indexOf('//') + 2).split(/[/?#]/, 1)[0] ?? '';
  if (rawHost === '' || rawHost !== rawHost.toLowerCase() || rawHost.includes('@')) return false;
  if (server.includes('?') || server.includes('#')) return false;
  return !u.pathname.endsWith('/') || (u.pathname === '/' && !server.endsWith('/'));
}

// validChannel is validateVoiceControlChannel.
export function validChannel(channel: string): boolean {
  return (
    channel.trim() !== '' &&
    Buffer.byteLength(channel, 'utf8') <= VOICE_CONTROL_MAX_CHANNEL_BYTES &&
    !LONE_SURROGATE.test(channel) &&
    !CONTROL.test(channel)
  );
}

// validDeviceName is the device-name rule the encoder applies; the IPC layer
// uses it too, so an invalid name never enters the service's state.
export function validDeviceName(name: string): boolean {
  return (
    name !== '' &&
    Buffer.byteLength(name, 'utf8') <= VOICE_DEVICES_MAX_NAME_BYTES &&
    !LONE_SURROGATE.test(name) &&
    !CONTROL.test(name) &&
    !name.includes('"') &&
    !name.includes('\\')
  );
}

// startCommand is the start, always with credential env: the desktop owner
// hands the token over in CONCH_TOKEN (linux-desktop.md §4.1).
export function startCommand(version: Version, id: number, p: StartParams): VoiceControlStartV1 | VoiceControlStartV2 | VoiceControlStartV3 | CarriedV5 | CarriedV6 {
  const body = { kind: 'start' as const, id, server: p.server, channel: p.channel, principal_id: p.principalId, credential: 'env' as const, muted: p.muted, deafened: p.deafened };
  if (version === SCHEMA_V6) return { schema: SCHEMA_V6, ...body };
  if (version === SCHEMA_V5) return { schema: SCHEMA_V5, ...body };
  if (version === SCHEMA_V3) return { schema: SCHEMA_V3, ...body };
  return version === SCHEMA_V2 ? { schema: SCHEMA_V2, ...body } : { schema: SCHEMA_V1, ...body };
}

export function startCallCommand(id: number, p: Omit<StartParams, 'channel'> & { readonly call: string }): VoiceControlStartV4 {
  return { schema: SCHEMA_V4, kind: 'start', id, server: p.server, call: p.call, principal_id: p.principalId, credential: 'env', muted: p.muted, deafened: p.deafened };
}

// command builds a later command in the session's version, or null when
// that version has no such command (set_devices and set_talk_mode are v2's
// and later's; share-audio commands are v3's and later; get_call_quality is v4's
// and later; set_volumes is v6's).
export function command(version: Version, id: number, want: Want): Command | null {
  if (version === SCHEMA_V6) {
    if (want.kind === 'set_volumes') {
      return {
        schema: SCHEMA_V6, kind: 'set_volumes', id,
        volumes: want.volumes.map((v) => ({ principal_id: v.principalId, volume_percent: v.percent })),
        more: want.more,
      };
    }
    const carried = command(SCHEMA_V5, id, want);
    return carried === null ? null : { ...carried, schema: SCHEMA_V6 };
  }
  if (version === SCHEMA_V5) {
    if (want.kind === 'set_share_audio' && want.capturing) return shareAudioV5(id, want.applicationName, want.target);
    if (want.kind === 'get_call_quality') return { schema: SCHEMA_V5, kind: 'get_call_quality', id };
    const carried = command(SCHEMA_V3, id, want);
    return carried === null ? null : { ...carried, schema: SCHEMA_V5 } as Command;
  }
  if (version === SCHEMA_V4) {
    if (want.kind === 'get_call_quality') return { schema: SCHEMA_V4, kind: 'get_call_quality', id };
    const carried = command(SCHEMA_V3, id, want);
    return carried === null ? null : { ...carried, schema: SCHEMA_V4 } as Command;
  }
  const v2 = version === SCHEMA_V2;
  const v3 = version === SCHEMA_V3;
  switch (want.kind) {
    case 'set_mute':
      if (v3) return { schema: SCHEMA_V3, kind: 'set_mute', id, muted: want.muted };
      return v2 ? { schema: SCHEMA_V2, kind: 'set_mute', id, muted: want.muted } : { schema: SCHEMA_V1, kind: 'set_mute', id, muted: want.muted };
    case 'set_deafen':
      if (v3) return { schema: SCHEMA_V3, kind: 'set_deafen', id, deafened: want.deafened };
      return v2
        ? { schema: SCHEMA_V2, kind: 'set_deafen', id, deafened: want.deafened }
        : { schema: SCHEMA_V1, kind: 'set_deafen', id, deafened: want.deafened };
    case 'get_state':
      if (v3) return { schema: voiceControlGetStateV3Schema, kind: 'get_state', id };
      return v2 ? { schema: voiceControlGetStateV2Schema, kind: 'get_state', id } : { schema: voiceControlGetStateV1Schema, kind: 'get_state', id };
    case 'leave':
      if (v3) return { schema: SCHEMA_V3, kind: 'leave', id };
      return v2 ? { schema: SCHEMA_V2, kind: 'leave', id } : { schema: SCHEMA_V1, kind: 'leave', id };
    case 'set_devices': {
      if (!v2 && !v3) return null;
      const c: VoiceControlSetDevicesV2 | VoiceControlSetDevicesV3 = v3 ? { schema: SCHEMA_V3, kind: 'set_devices', id } : { schema: SCHEMA_V2, kind: 'set_devices', id };
      if (want.input !== undefined) c.input = want.input;
      if (want.output !== undefined) c.output = want.output;
      return c;
    }
    case 'set_talk_mode':
      if (v3) return { schema: SCHEMA_V3, kind: 'set_talk_mode', id, talk_mode: want.talkMode };
      return v2 ? { schema: SCHEMA_V2, kind: 'set_talk_mode', id, talk_mode: want.talkMode } : null;
    case 'set_share_audio':
      // v3 and v4 cannot name an application: only everything but the call.
      if (!v3 || (want.capturing && want.target.kind !== 'system')) return null;
      // A stop carries no scope and no name, so none left over is read as a consent.
      return want.capturing
        ? { schema: SCHEMA_V3, kind: 'set_share_audio', id, capturing: true, scope: LINUX_SHARE_AUDIO_SCOPE, application_name: want.applicationName }
        : { schema: SCHEMA_V3, kind: 'set_share_audio', id, capturing: false };
    case 'set_share_audio_mute':
      return v3 ? { schema: SCHEMA_V3, kind: 'set_share_audio_mute', id, muted: want.muted } : null;
    case 'set_volumes':
    case 'get_call_quality':
      return null;
  }
}

// shareAudioV5 is v5's set_share_audio capturing: the scope the target needs,
// and the window's title or the application's name with the application scope.
function shareAudioV5(id: number, applicationName: string, target: ShareTarget): VoiceControlSetShareAudioV5 {
  const c: VoiceControlSetShareAudioV5 = { schema: SCHEMA_V5, kind: 'set_share_audio', id, capturing: true, scope: scopeOf(target), application_name: applicationName };
  if (target.kind === 'window' && target.title !== undefined) c.window = target.title;
  if (target.kind === 'app') c.app = target.name;
  return c;
}

// shareAudioV5Problem is VoiceControlSetShareAudioV5.Validate for what this
// owner writes: v3's rule for the base, and a window or an app only with the
// application scope, never both, each a valid label.
function shareAudioV5Problem(c: VoiceControlSetShareAudioV5): string | null {
  const { window, app, ...base } = c;
  if (base.capturing && base.scope === APPLICATION_SCOPE) {
    if (base.application_name === undefined || !validApplicationName(base.application_name)) return 'set_share_audio needs an application_name of printable ASCII';
  } else {
    const v3 = shareAudioCommandProblem({ ...base, schema: SCHEMA_V3 } as VoiceControlSetShareAudioV3);
    if (v3 !== null) return v3;
  }
  if (window !== undefined || app !== undefined) {
    if (base.scope !== APPLICATION_SCOPE) return 'set_share_audio window and app go with the application scope only';
    if (window !== undefined && app !== undefined) return 'set_share_audio carries a window or an app, not both';
    if (window !== undefined && !validShareAudioWindow(window)) return 'set_share_audio window is not a title';
    if (app !== undefined && !validShareAudioApp(app)) return 'set_share_audio app is not a name';
  }
  return checked(voiceControlSetShareAudioV5, c);
}

// validApplicationName is the rule of set_share_audio's application_name: 1 to
// 128 bytes of printable ASCII.
export function validApplicationName(name: string): boolean {
  return name.length >= 1 && name.length <= MAX_APPLICATION_NAME_BYTES && /^[\x20-\x7e]+$/.test(name);
}

function shareAudioCommandProblem(c: VoiceControlSetShareAudioV3): string | null {
  if (c.capturing) {
    // Never the application scope in v3 and v4: they cannot name the
    // application, so it would be nothing (v5 names it: shareAudioV5Problem).
    if (c.scope !== LINUX_SHARE_AUDIO_SCOPE) return 'set_share_audio capturing needs the system_excluding_call scope';
    if (c.application_name === undefined || !validApplicationName(c.application_name)) return 'set_share_audio needs an application_name of printable ASCII';
  } else if (c.scope !== undefined || c.application_name !== undefined) {
    return 'set_share_audio with capturing false carries no scope and no application_name';
  }
  return checked(voiceControlSetShareAudioV3, c);
}

// validVolume is the rule for one person's volume, everywhere main takes one:
// a principal id and a whole percentage, 0 to 100. A minus zero is not one
// (JSON would write it as 0, and Go refuses it on the wire).
export function validVolume(principalId: unknown, percent: unknown): boolean {
  return typeof principalId === 'number' && validId(principalId) &&
    typeof percent === 'number' && Number.isInteger(percent) && percent >= 0 && percent <= MAX_VOICE_VOLUME_PERCENT && !Object.is(percent, -0);
}

// setVolumesProblem is VoiceControlSetVolumesV6.Validate: no words of it name
// a person or a volume.
function setVolumesProblem(c: VoiceControlSetVolumesV6): string | null {
  const shape = checked(voiceControlSetVolumesV6, c);
  if (shape !== null) return shape;
  if (c.volumes.length > VOICE_CONTROL_MAX_VOLUMES_PER_LINE) return 'set_volumes names too many people';
  if (!c.volumes.every((v) => validVolume(v.principal_id, v.volume_percent))) return 'set_volumes holds an entry out of range';
  if (new Set(c.volumes.map((v) => v.principal_id)).size !== c.volumes.length) return 'set_volumes names a person twice';
  return null;
}

function commandProblem(c: Command): string | null {
  if (!validId(c.id)) return 'id out of range';
  if (c.schema === SCHEMA_V6) {
    return c.kind === 'set_volumes' ? setVolumesProblem(c) : commandProblem({ ...c, schema: SCHEMA_V5 });
  }
  if (c.schema === SCHEMA_V5) {
    if (c.kind === 'set_share_audio') return shareAudioV5Problem(c as VoiceControlSetShareAudioV5);
    if (c.kind === 'get_call_quality') return commandProblem({ ...c, schema: SCHEMA_V4 });
    if (c.kind !== 'start') return commandProblem({ ...c, schema: SCHEMA_V3 } as Command);
    // v5 starts as v4 does: a channel or a call, never both.
    const start = { ...c, schema: SCHEMA_V4 } as VoiceControlStartV4;
    if (start.channel !== undefined) {
      if (start.call !== undefined || !validChannel(start.channel)) return 'invalid channel destination';
      if (!validServer(start.server)) return 'the server address is not one a start may carry';
      if (!validId(start.principal_id)) return 'principal_id must be positive';
      return checked(voiceControlStartV4, start);
    }
    return commandProblem(start);
  }
  if (c.schema === SCHEMA_V4) {
    if (c.kind === 'get_call_quality') return checked(voiceControlGetCallQualityV4, c);
    if (c.kind !== 'start') return commandProblem({ ...c, schema: SCHEMA_V3 } as Command);
    const start = c as VoiceControlStartV4;
    if (!validServer(start.server)) return 'the server address is not one a start may carry';
    if (start.call === undefined || !validCallId(start.call) || start.channel !== undefined) return 'invalid call destination';
    if (!validId(start.principal_id)) return 'principal_id must be positive';
    return checked(voiceControlStartV4, start);
  }
  const v2 = c.schema === SCHEMA_V2;
  const v3 = c.schema === SCHEMA_V3;
  // The generated kind field is the whole vocabulary, so it does not narrow
  // the union; each command was built by this module for its kind.
  switch (c.kind) {
    case 'start': {
      const s = c as VoiceControlStartV1 | VoiceControlStartV2 | VoiceControlStartV3;
      if (!validServer(s.server)) return 'the server address is not one a start may carry';
      if (!validChannel(s.channel)) return 'the channel is not one a start may carry';
      if (!Number.isSafeInteger(s.principal_id) || s.principal_id <= 0) return 'principal_id must be positive';
      return checked<VoiceControlStartV1 | VoiceControlStartV2 | VoiceControlStartV3>(v3 ? voiceControlStartV3 : v2 ? voiceControlStartV2 : voiceControlStartV1, s);
    }
    case 'set_mute':
      return checked<VoiceControlSetMuteV1 | VoiceControlSetMuteV2 | VoiceControlSetMuteV3>(
        v3 ? voiceControlSetMuteV3 : v2 ? voiceControlSetMuteV2 : voiceControlSetMuteV1,
        c as VoiceControlSetMuteV1 | VoiceControlSetMuteV2 | VoiceControlSetMuteV3,
      );
    case 'set_deafen':
      return checked<VoiceControlSetDeafenV1 | VoiceControlSetDeafenV2 | VoiceControlSetDeafenV3>(
        v3 ? voiceControlSetDeafenV3 : v2 ? voiceControlSetDeafenV2 : voiceControlSetDeafenV1,
        c as VoiceControlSetDeafenV1 | VoiceControlSetDeafenV2 | VoiceControlSetDeafenV3,
      );
    case 'get_state':
      return checked<VoiceControlGetStateV1 | VoiceControlGetStateV2 | VoiceControlGetStateV3>(
        v3 ? voiceControlGetStateV3 : v2 ? voiceControlGetStateV2 : voiceControlGetStateV1,
        c,
      );
    case 'leave':
      return checked<VoiceControlLeaveV1 | VoiceControlLeaveV2 | VoiceControlLeaveV3>(v3 ? voiceControlLeaveV3 : v2 ? voiceControlLeaveV2 : voiceControlLeaveV1, c);
    case 'set_devices': {
      const d = c as VoiceControlSetDevicesV2 | VoiceControlSetDevicesV3;
      if (d.input === undefined && d.output === undefined) return 'set_devices must name a side';
      if (d.input !== undefined && !validDeviceName(d.input)) return 'set_devices input is not a device name';
      if (d.output !== undefined && !validDeviceName(d.output)) return 'set_devices output is not a device name';
      return checked<VoiceControlSetDevicesV2 | VoiceControlSetDevicesV3>(v3 ? voiceControlSetDevicesV3 : voiceControlSetDevicesV2, d);
    }
    case 'set_talk_mode':
      return checked<VoiceControlSetTalkModeV2 | VoiceControlSetTalkModeV3>(
        v3 ? voiceControlSetTalkModeV3 : voiceControlSetTalkModeV2,
        c as VoiceControlSetTalkModeV2 | VoiceControlSetTalkModeV3,
      );
    case 'set_share_audio':
      return v3 ? shareAudioCommandProblem(c as VoiceControlSetShareAudioV3) : 'set_share_audio is a command of v3';
    case 'set_share_audio_mute':
      return v3 ? checked(voiceControlSetShareAudioMuteV3, c as VoiceControlSetShareAudioMuteV3) : 'set_share_audio_mute is a command of v3';
    default:
      return 'not a command';
  }
}

// encodeCommand writes a command as one line with its line feed, refusing one
// a helper must refuse (MarshalVoiceControlLine). The error never holds a
// value from the command.
export function encodeCommand(c: Command): Buffer {
  const problem = commandProblem(c);
  if (problem !== null) throw new Error(`voice: refusing to write ${c.kind}: ${problem}`);
  const line = Buffer.from(JSON.stringify(c), 'utf8');
  if (line.length > VOICE_CONTROL_MAX_LINE_BYTES) throw new Error(`voice: refusing to write ${c.kind}: the line is too long`);
  return Buffer.concat([line, Buffer.from('\n')]);
}

// ------------------------------------------------------------- negotiation

// negotiate picks the highest version both sides implement, or null: then the
// owner writes nothing at all and closes standard input. offered is what this
// owner offers, best first: OWNER_VERSIONS, OWNER_VERSIONS_PRESENCE for native
// microphone state, or OWNER_VERSIONS_SHARE_AUDIO with the Linux share-sound
// switch on. An older v3 helper is spoken to in v2 with the switch off.
export function negotiate(hello: VoiceControlHelloV1, offered: readonly Version[] = OWNER_VERSIONS): Version | null {
  return offered.find((v) => hello.versions.includes(v)) ?? null;
}

// ------------------------------------------------------------------ lines

// LineSplitter cuts a byte stream into lines without their line feed and
// never holds more than one line's bound: past it, the line is reported as
// too long at once and the rest of it, up to its line feed, is discarded
// (Go's lineReader).
export class LineSplitter {
  private buffered: Buffer[] = [];
  private size = 0;
  private skipping = false;

  get pending(): boolean {
    return this.size !== 0;
  }

  push(chunk: Buffer, out: (line: Buffer | 'too_long') => void): void {
    let start = 0;
    while (start < chunk.length) {
      const lf = chunk.indexOf(0x0a, start);
      const end = lf < 0 ? chunk.length : lf;
      if (this.skipping) {
        if (lf >= 0) this.skipping = false;
      } else {
        const piece = chunk.subarray(start, end);
        if (this.size + piece.length > VOICE_CONTROL_MAX_LINE_BYTES) {
          this.buffered = [];
          this.size = 0;
          this.skipping = lf < 0;
          out('too_long');
        } else if (lf >= 0) {
          const line = Buffer.concat([...this.buffered, piece]);
          this.buffered = [];
          this.size = 0;
          out(line);
        } else {
          this.buffered.push(Buffer.from(piece));
          this.size += piece.length;
        }
      }
      start = lf < 0 ? chunk.length : lf + 1;
    }
  }
}

// ---------------------------------------------------------------- tracker

export type Event = EventV1 | EventV2 | EventV3;

export interface Reading {
  readonly event: Event;
  // gap: events were dropped before this one; the owner asks for a snapshot.
  readonly gap: boolean;
  // acked: the kind of the command an ack answers.
  readonly acked?: Command['kind'];
}

export type TrackResult = ({ readonly ok: true } & Reading) | { readonly ok: false; readonly detail: string };

// Tracker holds one helper's event stream to the owner's reading rules: the
// hello first and once, seq always increasing, nothing but the hello before
// the owner has written, acks in the order the commands were written,
// nothing after the final state (internal/cli/voicehelper's tracker). Before
// the version is chosen it reads v1, the hello's version.
export class Tracker {
  private lastSeq = 0;
  private hello: VoiceControlHelloV1 | null = null;
  private final = false;
  private wrote = false;
  private readonly pending: { readonly id: number; readonly kind: Command['kind'] }[] = [];
  version: Version = SCHEMA_V1;

  written(c: Command): void {
    this.wrote = true;
    this.pending.push({ id: c.id, kind: c.kind });
  }

  get unanswered(): number {
    return this.pending.length;
  }

  read(line: Buffer | 'too_long'): TrackResult {
    if (line === 'too_long') return { ok: false, detail: 'too_long' };
    const started = this.hello !== null;
    const parsed = started && this.version !== SCHEMA_V1 && this.version !== SCHEMA_V2 ? parseEventV3(line, this.version) : started && this.version === SCHEMA_V2 ? parseEventV2(line) : parseEventV1(line);
    if (!parsed.ok) return { ok: false, detail: parsed.code };
    const ev = parsed.event;
    if (this.final) return { ok: false, detail: 'an event after the final state' };
    if (this.hello === null && ev.kind !== 'hello') return { ok: false, detail: 'the first event is not a hello' };
    if (ev.seq <= this.lastSeq) return { ok: false, detail: 'seq did not increase' };
    if (ev.kind === 'hello' && this.hello !== null) return { ok: false, detail: 'a second hello' };
    if ((ev.kind === 'ack' || ev.kind === 'state' || ev.kind === 'protocol_error' || ev.kind === 'call_quality') && !this.wrote) {
      return { ok: false, detail: 'an event other than hello before any command' };
    }
    const gap = this.lastSeq !== 0 && ev.seq > this.lastSeq + 1;
    let acked: Command['kind'] | undefined;
    if (ev.kind === 'hello') this.hello = ev.hello;
    if (ev.kind === 'ack') {
      const next = this.pending[0];
      if (next?.id !== ev.ack.id) return { ok: false, detail: 'an ack for a command that is not the next one' };
      this.pending.shift();
      acked = next.kind;
    }
    if (ev.kind === 'state') this.final = finalPhase(ev.state.phase);
    this.lastSeq = ev.seq;
    return acked === undefined ? { ok: true, event: ev, gap } : { ok: true, event: ev, gap, acked };
  }
}
