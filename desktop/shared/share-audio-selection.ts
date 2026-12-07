// What a Linux share's sound is (issue #2557, linux-share-audio.md §19): the
// application matched to the picked window or chosen by the person, or
// everything but the call, and the applications playing. The rules are Go's
// (pkg/schema/voice_control_v5.go), checked at the helper boundary (main's
// reader), at the renderer boundary (the preload) and on the person's choice
// (IPC), so a label that is not one never reaches the page or the helper.
import {
  VOICE_CONTROL_MAX_SHARE_AUDIO_APP_BYTES,
  VOICE_CONTROL_MAX_SHARE_AUDIO_APPS,
  VOICE_CONTROL_MAX_SHARE_AUDIO_WINDOW_BYTES,
  voiceControlShareAudioSelectionV5,
  type VoiceControlShareAudioSelectionV5,
} from '../../web/src/schema/generated.ts';

const encoder = new TextEncoder();

// Go's unicode.IsSpace at either end (strings.TrimSpace), a control character
// (unicode.IsControl: Cc), a bidirectional override or isolate, or half of a
// surrogate pair alone (not valid UTF-8 once encoded).
const EDGE_SPACE = /^\p{White_Space}|\p{White_Space}$/u;
const REFUSED = /[\p{Cc}\u202a-\u202e\u2066-\u2069]|\p{Cs}/u;

// validShareAudioLabel is validVoiceControlShareAudioLabel: 1 to `limit`
// bytes of printable text with nothing to trim.
export function validShareAudioLabel(label: string, limit: number): boolean {
  if (label === '' || label.length > limit || encoder.encode(label).length > limit) return false;
  return !EDGE_SPACE.test(label) && !REFUSED.test(label);
}

// An application's display name, as the helper says it and the person chooses it.
export function validShareAudioApp(app: unknown): app is string {
  return typeof app === 'string' && validShareAudioLabel(app, VOICE_CONTROL_MAX_SHARE_AUDIO_APP_BYTES);
}

// The picked window's title, as the portal's pick gave it (often nothing on Wayland).
export function validShareAudioWindow(title: unknown): title is string {
  return typeof title === 'string' && validShareAudioLabel(title, VOICE_CONTROL_MAX_SHARE_AUDIO_WINDOW_BYTES);
}

// The key an application is remembered by (#2557, Nick 2026-12-06): its
// name folded as the helper folds it (share_match.rs `fold`): letters and
// digits only, lower-case. "Firefox" and "firefox" are one; the helper's
// aliases are not applied ("Mozilla Firefox" stays its own key). null for a
// name with no letter or digit, or one that is not a valid name.
export function shareAudioAppKey(app: unknown): string | null {
  if (!validShareAudioApp(app)) return null;
  const key = app.replace(/[^\p{Alphabetic}\p{N}]/gu, '').toLowerCase();
  return isShareAudioAppKey(key) ? key : null;
}

// A remembered key as it is kept: what shareAudioAppKey gives, and nothing else.
export function isShareAudioAppKey(key: unknown): key is string {
  return typeof key === 'string' && key !== '' && encoder.encode(key).length <= VOICE_CONTROL_MAX_SHARE_AUDIO_APP_BYTES && /^[\p{Alphabetic}\p{N}]+$/u.test(key) && key === key.toLowerCase();
}

// The applications playing: at most VOICE_CONTROL_MAX_SHARE_AUDIO_APPS, each
// a valid name, none twice.
export function isShareAudioApps(value: unknown): value is string[] {
  if (!Array.isArray(value) || value.length > VOICE_CONTROL_MAX_SHARE_AUDIO_APPS) return false;
  return value.every((app, i) => validShareAudioApp(app) && value.indexOf(app) === i);
}

export interface ShareAudioSelection {
  readonly selection: VoiceControlShareAudioSelectionV5;
  // Present exactly when selection is 'app'.
  readonly app?: string;
  readonly apps: readonly string[];
}

// selectionProblem is the v5 state's rule for its selection while share_audio
// is on (VoiceControlStateV5.Validate), or null when it holds.
export function selectionProblem(s: ShareAudioSelection, sources: number): string | null {
  if (voiceControlShareAudioSelectionV5(s.selection).length !== 0) return 'share_audio_selection is not a word of its vocabulary';
  if ((s.selection === 'app') !== (s.app !== undefined)) return 'share_audio_app is present exactly when share_audio_selection is app';
  if (s.app !== undefined && !validShareAudioApp(s.app)) return 'share_audio_app is not a name';
  if ((s.selection === 'no_match' || s.selection === 'ambiguous') && sources !== 0) return 'no_match and ambiguous capture nothing';
  if (!isShareAudioApps(s.apps)) return 'share_audio_apps is not a bounded list of names';
  return null;
}

// isShareAudioSelection checks a selection as the view carries it, at the
// renderer boundary: only the three keys, under the same rule.
export function isShareAudioSelection(value: unknown, sources: number): value is ShareAudioSelection {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) return false;
  const s = value as Record<string, unknown>;
  if (!Object.keys(s).every((key) => key === 'selection' || key === 'app' || key === 'apps')) return false;
  if (typeof s['selection'] !== 'string' || (s['app'] !== undefined && typeof s['app'] !== 'string')) return false;
  return selectionProblem(s as unknown as ShareAudioSelection, sources) === null;
}
