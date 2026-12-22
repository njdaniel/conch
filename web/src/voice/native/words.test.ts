import { describe, expect, it } from 'vitest';
import type { NativeShareAudio, NativeVoiceHelper, NativeVoiceStatus, NativeVoiceView, ShareSoundReason } from '../../platform/desktop/bridge';
import type { VoiceControlBlock, VoiceControlPTT, VoiceControlPTTProblem, VoiceControlReason } from '../../schema/generated';
import type { CompanionGrantError } from '../../platform/desktop/bridge';
import type { ShareCause, ShareEnd, ShareState } from '../share';
import { companionRefusals } from '../connection';
import { removedFromVoice } from '../useVoice';
import {
  blockWords,
  indicatorWords,
  noSoundRoute,
  pttProblemWords,
  pttWords,
  reasonWords,
  shareCauseWords,
  shareFailedWords,
  shareFullWords,
  shareNote,
  shareSoundMuteLabel,
  shareSoundWords,
  shareSourceClosedWords,
  shareUnavailableWords,
  shareWithSoundLabel,
  shareWithoutSoundNote,
  silentShareBefore,
  silentShareWhile,
  soundFromWords,
  soundIndicatorWords,
  shareSoundSelectionWords,
  statusWords,
  words,
} from './words';

// Each Record is exhaustive at compile time; a vocabulary value added in Go
// fails the typecheck here until it is listed, and the tables below until it
// has words.
const statuses: Record<NativeVoiceStatus, true> = { idle: true, unavailable: true, starting: true, running: true, stopping: true, ended: true, failed: true, lost: true };
const reasons: Record<VoiceControlReason, true> = {
  room_deleted: true, participant_removed: true, connection_lost: true, reconnect_timed_out: true, connect_failed: true, server_unreachable: true,
  voice_unavailable: true, no_session: true, server_shutdown: true, left: true, owner_lost: true, signal: true, not_signed_in: true,
  identity_mismatch: true, bad_environment: true, bad_config: true, voice_requires_auth: true, not_a_person: true, voice_not_allowed: true,
  not_a_member: true, voice_not_configured: true, duplicate_identity: true, voice_removed: true, audio_unavailable: true, start_timeout: true,
  protocol_error: true, internal_error: true,
};
const blocks: Record<VoiceControlBlock, true> = { not_connected: true, no_publish_grant: true, no_microphone: true, deafened: true, muted: true, key_device_lost: true, max_transmit: true };
const ptts: Record<VoiceControlPTT, true> = { unknown: true, ready: true, not_configured: true, unavailable: true, lost: true };
const problems: Record<VoiceControlPTTProblem, true> = { cannot_open: true, refused: true, read_failed: true, ended: true, partial_record: true };

function view(over: Partial<NativeVoiceView> = {}): NativeVoiceView {
  return { status: 'running', generation: 1, channel: 'general', retryable: false, ...over };
}
function helper(over: Partial<NativeVoiceHelper> = {}): NativeVoiceHelper {
  return { version: 2, phase: 'connected', capture: 'on', transmitting: false, muted: false, deafened: false, blocked: [], ptt: 'ready', ...over };
}
const running = (h: Partial<NativeVoiceHelper>, binding?: string) => words(view({ helper: helper(h) }), binding).text;

describe('words tables cover every vocabulary value', () => {
  it.each(Object.keys(statuses))('status %s', (k) => {
    expect(statusWords[k as NativeVoiceStatus]).not.toBe('');
  });
  it.each(Object.keys(reasons))('reason %s', (k) => {
    expect(reasonWords[k as VoiceControlReason]).not.toBe('');
  });
  it.each(Object.keys(blocks))('block %s', (k) => {
    expect(blockWords[k as VoiceControlBlock]).not.toBe('');
  });
  it.each(Object.keys(ptts))('ptt %s', (k) => {
    expect(pttWords[k as VoiceControlPTT]).not.toBe('');
  });
  it.each(Object.keys(problems))('ptt problem %s', (k) => {
    expect(pttProblemWords[k as VoiceControlPTTProblem]).not.toBe('');
  });
  it('has no row beyond the vocabulary', () => {
    expect(Object.keys(reasonWords).sort()).toEqual(Object.keys(reasons).sort());
    expect(Object.keys(blockWords).sort()).toEqual(Object.keys(blocks).sort());
    expect(Object.keys(pttWords).sort()).toEqual(Object.keys(ptts).sort());
    expect(Object.keys(pttProblemWords).sort()).toEqual(Object.keys(problems).sort());
    expect(Object.keys(statusWords).sort()).toEqual(Object.keys(statuses).sort());
  });
});

describe('words', () => {
  it('says each status', () => {
    expect(words(view({ status: 'idle', channel: null })).text).toBe('voice off');
    expect(words(view({ status: 'starting' })).text).toBe('joining #general…');
    expect(words(view({ status: 'stopping' })).text).toBe('leaving…');
    expect(words(view({ status: 'unavailable', problem: 'unsupported' })).text).toContain('text chat is unaffected');
    expect(words(view({ status: 'running' })).text).toBe('joining #general…');
  });

  it("says why voice is unavailable, by the kind and for an untrusted helper's writable folder (issue #1850)", () => {
    const unavailable = (v: Partial<NativeVoiceView>) => words(view({ status: 'unavailable', ...v })).text;
    expect(unavailable({ problem: 'untrusted', cause: 'folder-writable' })).toBe("voice is not available here; text chat is unaffected: the voice helper's folder can be changed by other users");
    expect(unavailable({ problem: 'untrusted' })).toContain("the voice helper isn't trusted");
    expect(unavailable({ problem: 'not-installed' })).toContain("the voice helper isn't installed");
    expect(unavailable({ problem: 'runtime-dir-unset' })).toBe('voice is not available here; text chat is unaffected');
    expect(unavailable({ problem: 'unsupported' })).toBe('voice is not available here; text chat is unaffected');
  });

  it("says why voice is unavailable, by the kind and for an untrusted helper's writable folder (issue #1850)", () => {
    const unavailable = (v: Partial<NativeVoiceView>) => words(view({ status: 'unavailable', ...v })).text;
    expect(unavailable({ problem: 'untrusted', cause: 'folder-writable' })).toBe("voice is not available here; text chat is unaffected: the voice helper's folder can be changed by other users");
    expect(unavailable({ problem: 'untrusted' })).toContain("the voice helper isn't trusted");
    expect(unavailable({ problem: 'not-installed' })).toContain("the voice helper isn't installed");
    expect(unavailable({ problem: 'runtime-dir-unset' })).toBe('voice is not available here; text chat is unaffected');
    expect(unavailable({ problem: 'unsupported' })).toBe('voice is not available here; text chat is unaffected');
  });

  it('names a failure by its reason and offers Retry only when retryable', () => {
    const f = words(view({ status: 'failed', problem: 'connect_failed', retryable: true }));
    expect(f).toEqual({ text: 'voice failed: could not connect', retry: true });
    expect(words(view({ status: 'lost', problem: 'owner_lost' })).retry).toBe(false);
  });

  // Issue #1457: the helper ended because a moderator removed the person from
  // voice. The strip says so in the browser client's words, never as an
  // internal error, and offers no Retry: joining again is Join's.
  it('says a voice kick as the browser client does, not as an internal error', () => {
    const kicked = words(view({ status: 'ended', problem: 'voice_removed', helper: helper({ phase: 'failed', reason: 'voice_removed' }) }));
    expect(kicked).toEqual({ text: 'voice ended: you were removed from voice', retry: false });
    expect(kicked.text.toLowerCase()).toContain(removedFromVoice.toLowerCase());
    expect(kicked.text).not.toContain(reasonWords.internal_error);
    // While the helper is still on its way out, the same reason.
    expect(words(view({ helper: helper({ phase: 'failed', reason: 'voice_removed' }) })).text).toBe('voice failed: you were removed from voice');
  });

  it('never shows a problem string that is not in the vocabulary', () => {
    expect(words(view({ status: 'failed', problem: 'ENOENT /home/x/helper' })).text).not.toContain('ENOENT');
  });

  it('covers every reason as a failure', () => {
    for (const r of Object.keys(reasons) as VoiceControlReason[]) {
      expect(words(view({ status: 'failed', problem: r })).text).toContain(reasonWords[r]);
    }
  });

  it('connecting and reconnecting', () => {
    expect(running({ phase: 'connecting' })).toBe('joining #general…');
    expect(running({ phase: 'reconnecting', reason: 'connection_lost', retryInMs: 2500 })).toBe('reconnecting (the connection was lost) in 3 s…');
    expect(running({ phase: 'stopping' })).toBe('leaving…');
    expect(words(view({ helper: helper({ phase: 'failed', reason: 'start_timeout' }), retryable: true }))).toEqual({
      text: 'voice failed: the voice helper did not start in time',
      retry: true,
    });
  });

  it('connected: mic on, talking, muted, deafened', () => {
    expect(running({}, 'Right Ctrl')).toBe('mic on · hold Right Ctrl to talk');
    expect(running({ talkMode: 'open' })).toBe('mic on · open mic');
    expect(running({ transmitting: true, ptt: 'ready' })).toBe('TALKING');
    expect(running({ muted: true })).toBe('muted');
    expect(running({ deafened: true, muted: true })).toBe('deafened');
  });

  it('connected: blocks', () => {
    for (const b of Object.keys(blocks) as VoiceControlBlock[]) {
      expect(running({ blocked: [b] })).toBe(blockWords[b]);
    }
    expect(running({ blocked: ['no_publish_grant'] })).toBe('listen only');
    expect(running({ blocked: ['max_transmit'] })).toBe('talk key held too long: release and press again');
  });

  it('says "no microphone", not "mic off", when capture is unavailable', () => {
    expect(running({ capture: 'unavailable' })).toBe('no microphone');
    expect(running({ capture: 'off' })).not.toContain('mic off');
  });

  it('connected: every ptt state and problem', () => {
    expect(running({ ptt: 'not_configured' })).toBe('no talk key: set one up');
    expect(running({ ptt: 'unknown' })).toBe('mic on');
    for (const p of ['unavailable', 'lost'] as const) {
      expect(running({ ptt: p })).toBe(pttWords[p]);
      for (const prob of Object.keys(problems) as VoiceControlPTTProblem[]) {
        expect(running({ ptt: p, pttProblem: prob })).toBe(pttProblemWords[prob]);
      }
    }
  });

  it('shows open mic when the helper loses the talk key', () => {
    expect(running({ talkMode: 'open', ptt: 'lost', pttProblem: 'read_failed' })).toBe('mic on · open mic');
    expect(running({ talkMode: 'open', ptt: 'lost', pttProblem: 'read_failed', muted: true })).toBe('muted');
  });
});

// ---- share and watch (issue #1582)

const grants: Record<CompanionGrantError, true> = { 'not-in-voice': true, 'not-yet': true, elsewhere: true, ended: true, failed: true };
const causes: Record<ShareCause, true> = { denied: true };
const idleShare = (ended: ShareEnd | null, cause?: ShareCause): ShareState => ({ kind: 'idle', ended, ...(cause === undefined ? {} : { cause }) });

describe('share words', () => {
  it.each(Object.keys(grants))('a refused grant: %s', (k) => {
    expect(companionRefusals[k as CompanionGrantError]).not.toBe('');
    expect(shareNote(idleShare(null), k as CompanionGrantError, 'the client words')).toBe(companionRefusals[k as CompanionGrantError]);
  });

  it.each(Object.keys(causes))('a cause: %s', (k) => {
    expect(shareCauseWords[k as ShareCause]).not.toBe('');
    expect(shareNote(idleShare('cancelled', k as ShareCause), null, null)).toBe(shareCauseWords[k as ShareCause]);
  });

  it('says the refusals the issue names, word for word', () => {
    expect(companionRefusals.elsewhere).toBe('Your screen is being shared from another device of yours');
    expect(companionRefusals['not-yet']).toBe('Voice is still connecting; try again in a moment');
    expect(shareUnavailableWords['no-portal']).toBe('This desktop has no screen-cast portal');
    expect(shareCauseWords.denied).toBe('The screen could not be captured');
    expect(shareNote(idleShare('full'), null, null)).toBe(shareFullWords);
    expect(shareFullWords).toBe('Six people are already sharing in this room.');
  });

  it('says nothing for a closed picker or a share the person stopped', () => {
    expect(shareNote(idleShare('cancelled'), null, null)).toBeNull();
    expect(shareNote(idleShare('self'), null, null)).toBeNull();
    expect(shareNote(idleShare(null), null, null)).toBeNull();
  });

  it('says why a share ended: the client reason first, then its own words', () => {
    expect(shareNote(idleShare('rotated'), null, 'renewed')).toBe('renewed');
    expect(shareNote(idleShare('rotated'), null, null)).toBeNull();
    expect(shareNote(idleShare('browser'), null, null)).toBe(shareSourceClosedWords);
    expect(shareNote(idleShare('failed'), null, null)).toBe(shareFailedWords);
    expect(shareNote(idleShare('operator'), null, null)).toBe('An operator stopped your share.');
  });

  it.each(['no-portal', 'not-wayland'] as const)('a desktop that cannot share (%s) is said from the grant, after a refused grant but before the share\'s end', (k) => {
    expect(shareNote(idleShare(null), null, null, k)).toBe(shareUnavailableWords[k]);
    expect(shareNote(idleShare(null), 'elsewhere', null, k)).toBe(companionRefusals.elsewhere);
  });

  it('says the companion\'s end words ahead of the unavailable note', () => {
    for (const ended of ['left', 'lost', 'rotated'] as const) {
      expect(shareNote(idleShare(ended), null, 'locked', 'no-portal')).toBe('locked');
    }
    expect(shareNote(idleShare(null), null, 'locked', 'not-wayland')).toBe('locked');
    // With nothing to say of an end, the note is still said.
    expect(shareNote(idleShare('cancelled'), null, null, 'no-portal')).toBe(shareUnavailableWords['no-portal']);
  });

  it('says nothing about a share that is not idle', () => {
    expect(shareNote({ kind: 'sharing', audio: false }, null, 'x')).toBeNull();
  });

  it('names the channel in the indicator', () => {
    expect(indicatorWords('general')).toBe('Sharing your screen in #general');
  });
});

// ---- the Linux share's sound (issue #1854)

// Exhaustive at compile time: a reason added to the bridge fails the typecheck
// here until it is listed, and the tests below until it has words.
const soundReasons: Record<ShareSoundReason, true> = {
  'old-helper': true,
  'old-server': true,
  'consent-failed': true,
  'no-pipewire': true,
  'no-process-tree': true,
  'publish-refused': true,
  unavailable: true,
};

const audio = (over: Partial<NativeShareAudio> = {}): NativeShareAudio => ({ state: 'on', muted: false, sources: 3, ...over });

describe('the share sound’s words', () => {
  it.each(Object.keys(soundReasons))('a reason with words, and none that names a machine, a room or a token: %s', (k) => {
    const text = shareSoundWords[k as ShareSoundReason];
    expect(text).not.toBe('');
    expect(text).not.toMatch(/pipewire|pid|\/|token|room|process|device|#/i);
    expect(Object.keys(shareSoundWords).sort()).toEqual(Object.keys(soundReasons).sort());
  });

  it('says each failure as the design proposes (§11), word for word', () => {
    expect(shareSoundWords['old-server']).toBe("This server can't record a sound consent for the Linux app yet. Your screen is shared without sound.");
    expect(shareSoundWords['consent-failed']).toBe("Sound couldn't be added to this share; try Share again.");
    expect(shareSoundWords['publish-refused']).toBe("Sound couldn't be added to this share; try Share again.");
    expect(shareSoundWords['no-pipewire']).toBe("Your screen's sound can't be shared right now: the sound system isn't reachable.");
    expect(shareSoundWords['no-process-tree']).toBe("Your screen's sound can't be shared right now.");
    // A helper with no route, and one that cannot carry it, say the generic line.
    expect(shareSoundWords['old-helper']).toBe("Your screen's sound can't be shared right now.");
    expect(shareSoundWords.unavailable).toBe("Your screen's sound can't be shared right now.");
  });

  it('only the two reasons with no route at all disable the toggle', () => {
    expect([...noSoundRoute].sort()).toEqual(['old-helper', 'old-server']);
  });

  it('labels the toggle and the one-click alternative', () => {
    expect(shareWithSoundLabel).toBe('Share with sound');
    expect(shareWithoutSoundNote).toBe('Your screen will be shared without sound.');
  });

  it('labels the share-sound mute as its own, never the microphone’s', () => {
    expect(shareSoundMuteLabel(false)).toBe('Mute share sound');
    expect(shareSoundMuteLabel(true)).toBe('Unmute share sound');
    expect(shareSoundMuteLabel(false)).not.toBe('Mute');
  });

  it('says "with sound" only when the helper said on', () => {
    expect(soundIndicatorWords('general', audio())).toBe('Sharing your screen and its sound in #general (sound from 3 apps)');
    expect(soundIndicatorWords('general', audio({ sources: 1 }))).toBe('Sharing your screen and its sound in #general (sound from 1 app)');
    // Nothing is playing: still with sound, and says so.
    expect(soundIndicatorWords('general', audio({ sources: 0, problem: 'no_sources' }))).toBe('Sharing your screen and its sound in #general (nothing is playing)');
    // A muted track says so.
    expect(soundIndicatorWords('general', audio({ muted: true }))).toBe('Sharing your screen and its sound in #general (sound muted, sound from 3 apps)');
    // Anything else, and no state at all (an older helper): without sound.
    for (const state of ['off', 'unavailable'] as const) {
      expect(soundIndicatorWords('general', audio({ state, sources: 0 }))).toBe('Sharing your screen without sound in #general');
    }
    expect(soundIndicatorWords('general', undefined)).toBe('Sharing your screen without sound in #general');
  });

  it('the count is a number of apps and never a name', () => {
    expect(soundFromWords(2)).toBe('sound from 2 apps');
    expect(soundFromWords(1024)).toBe('sound from 1024 apps');
  });

  it('leaves the words of the share before this issue as they were', () => {
    expect(indicatorWords('general')).toBe('Sharing your screen in #general');
    expect(silentShareBefore).toBe("Your screen's sound isn't shared from the Linux app yet. Others will see your screen without sound.");
    expect(silentShareWhile).toBe("Sharing without sound: your screen's sound isn't shared from the Linux app yet.");
  });
});

describe('what the share’s sound is (issue #2557)', () => {
  const on: NativeShareAudio = { state: 'on', muted: false, sources: 1 };

  it('names the one application, or all apps but the call (#3184)', () => {
    expect(shareSoundSelectionWords({ ...on, selection: 'app', app: 'Jellyfin Media Player', apps: ['Jellyfin Media Player'] })).toBe('Sound: Jellyfin Media Player');
    expect(shareSoundSelectionWords({ ...on, selection: 'system', apps: [] })).toBe('Sound: all apps except the call');
    expect(shareSoundSelectionWords({ ...on, sources: 0, selection: 'system', apps: [] })).toBe('Sound: none yet. An app that starts playing sound is shared (all apps except the call).');
  });

  it('never shows the remembered key: until the remembered app plays it is "the app you chose last time" (#3184)', () => {
    // The helper names the remembered application by its folded key until it plays.
    expect(shareSoundSelectionWords({ ...on, sources: 0, selection: 'app', app: 'mozillafirefox', apps: [] })).toBe('Sound: the app you chose last time (not playing yet)');
    expect(shareSoundSelectionWords({ ...on, sources: 0, selection: 'app', app: 'mozillafirefox', apps: ['mpv'] })).toBe('Sound: the app you chose last time (not playing yet)');
    expect(shareSoundSelectionWords({ ...on, sources: 0, selection: 'app', app: 'mozillafirefox', apps: [] })).not.toContain('mozillafirefox');
    // Once it plays it is named by its own display name, even one that is key-shaped.
    expect(shareSoundSelectionWords({ ...on, selection: 'app', app: 'Mozilla Firefox', apps: ['Mozilla Firefox'] })).toBe('Sound: Mozilla Firefox');
    expect(shareSoundSelectionWords({ ...on, selection: 'app', app: 'mpv', apps: ['mpv'] })).toBe('Sound: mpv');
    // A display name that is not a key is shown as it is, playing or not.
    expect(shareSoundSelectionWords({ ...on, sources: 0, selection: 'app', app: 'Mozilla Firefox', apps: [] })).toBe('Sound: Mozilla Firefox');
  });

  it('says "none yet" with no app playing and warns an app may be taken; otherwise asks for a choice', () => {
    expect(shareSoundSelectionWords({ ...on, sources: 0, selection: 'no_match', apps: ['Firefox', 'mpv'] })).toBe("No sound is shared yet. Choose which app's sound to share.");
    expect(shareSoundSelectionWords({ ...on, sources: 0, selection: 'no_match', apps: ['mpv'] })).toBe("No sound is shared yet. Choose which app's sound to share.");
    expect(shareSoundSelectionWords({ ...on, sources: 0, selection: 'no_match', apps: [] })).toBe('Sound: none yet. An app that starts playing sound may be shared automatically.');
    expect(shareSoundSelectionWords({ ...on, sources: 0, selection: 'ambiguous', apps: ['mpv', 'Firefox'] })).toMatch(/more than one app/);
  });

  it('says nothing for an older helper, and the indicator is without sound while nothing is captured', () => {
    expect(shareSoundSelectionWords(on)).toBeNull();
    expect(soundIndicatorWords('general', { ...on, sources: 0, selection: 'no_match', apps: ['Firefox'] })).toBe('Sharing your screen without sound in #general');
    expect(soundIndicatorWords('general', { ...on, sources: 0, selection: 'ambiguous', apps: [] })).toBe('Sharing your screen without sound in #general');
  });
});
