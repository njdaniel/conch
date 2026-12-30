// Share and watch in the desktop strip (issue #1582, D4-05), driven by a fake
// companion client: each state, each refusal, the notes, the quality choices
// and the tiles. The preview teardown test uses the real client with an
// offline room. No portal or network.
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { useSyncExternalStore } from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { CompanionGrantError, ShareSoundReason } from '../../platform/desktop/bridge';
import type { VoicePresenceV2 } from '../../schema/voice';
import type { Person } from '../../useLiveChannel';
import { VoiceClient, companionDefaultQuality, companionQualities, companionQualityChoices, companionRefusals, initialVoice, shareQualityRefusedNote, type VoiceState } from '../connection';
import { FakeClock, settle } from '../fakes';
import { stillEveryMs, stillForMs } from '../previews';
import { askedText, newLiveKitRoom } from '../sdk';
import { qualityLaterNote, type SettledQuality, type ShareDirection, type ShareQuality, type ShareSample, type ShareState } from '../share';
import { estimateWords, sourceSixtyNote } from '../ShareQualityMenu';
import { reloadSharePreview, resetSharePreview } from '../ShareView';
import { NativeStreams, ShareButton, ShareNotes, ShareSoundMute, shareDisabledReason } from './NativeShare';
import type { Companion, CompanionClient } from './useCompanion';
import type { ShareSoundUi } from './useShareSound';
import {
  indicatorWords,
  shareCauseWords,
  shareDisabledWords,
  shareElsewhereWords,
  shareFailedWords,
  shareFullWords,
  shareSoundWords,
  shareSourceClosedWords,
  shareUnavailableWords,
  shareWithSoundLabel,
  shareWithoutSoundNote,
  silentShareBefore,
  silentShareWhile,
  soundIndicatorWords,
} from './words';

afterEach(cleanup);

// Another publisher's preview, not the sharer's own (#2864).
const othersPreview = /^Preview of (?!your screen)/;

function fake(over: Partial<VoiceState> = {}, stats: ShareSample | null = null) {
  const calls: string[] = [];
  const reads: [ShareDirection, number | undefined][] = [];
  const previewStream = vi.fn<CompanionClient['previewStream']>((_principal, on) => on);
  const attachPreview = vi.fn<CompanionClient['attachPreview']>();
  const client: CompanionClient = {
    subscribe: () => () => undefined,
    snapshot: () => state,
    startCompanionShare: (c) => { calls.push(`share ${c}`); },
    watchCompanionStream: (c, p) => { calls.push(`watch ${c} ${String(p)}`); },
    stopShare: () => { calls.push('stop'); },
    restartShare: () => { calls.push('restart'); return Promise.resolve(); },
    watchStream: (p, on) => { calls.push(`watchStream ${String(p)} ${String(on)}`); },
    focusShare: (p) => { calls.push(`focus ${String(p)}`); },
    setShareQuality: (q) => { calls.push(`quality ${q.resolution}${String(q.frameRate)}`); return Promise.resolve(); },
    presence: () => undefined,
    attachStream: () => undefined,
    previewStream,
    attachPreview,
    readShareStats: (direction, principal) => { reads.push([direction, principal]); return Promise.resolve(stats); },
    diagnosticsSources: () => [],
    outOfVoice: () => undefined,
    attachShareSelf: () => undefined,
    shareSurface: () => null,
  };
  // The real client starts at the desktop's default, Source at 60 fps.
  const state: VoiceState = { ...initialVoice, shareQuality: companionDefaultQuality, ...over };
  return { companion: { client, state }, calls, reads, previewStream, attachPreview };
}

const idleShare = (over: Partial<Extract<ShareState, { kind: 'idle' }>> = {}): ShareState => ({ kind: 'idle', ended: null, ...over });
const reasonOf = (over: { joined?: string | null; shown?: string | null; live?: boolean } = {}) =>
  shareDisabledReason({ joined: 'general', shown: 'general', live: true, ...over });

function strip(c: Companion, over: { joined?: string | null; shown?: string | null; live?: boolean; soundRoute?: boolean } = {}) {
  const joined = over.joined === undefined ? 'general' : over.joined;
  const reason = reasonOf(over);
  return render(
    <>
      <ShareButton companion={c} joined={joined} reason={reason} />
      <ShareNotes companion={c} joined={joined} reason={reason} {...(over.soundRoute === undefined ? {} : { soundRoute: over.soundRoute })} />
    </>,
  );
}

it('shows capture loss and offers a manual restart in the desktop panel', () => {
  const t = fake({ share: { kind: 'sharing', audio: false }, shareCaptureStalled: true });
  const view = render(<ShareNotes companion={t.companion} joined="general" reason={null} />);
  expect(screen.getByText(/Screen capture is not delivering frames/)).toBeTruthy();
  fireEvent.click(screen.getByRole('button', { name: 'Restart share' }));
  expect(t.calls).toEqual(['restart']);
  view.rerender(<ShareNotes companion={{ ...t.companion, state: { ...t.companion.state, shareCaptureStalled: false } }} joined="general" reason={null} />);
  expect(screen.queryByRole('button', { name: 'Restart share' })).toBeNull();
});

describe('Share is offered only in the joined channel while the helper is connected', () => {
  it('starts the share in the joined channel from the click', () => {
    const t = fake();
    strip(t.companion);
    fireEvent.click(screen.getByRole('button', { name: 'Share screen' }));
    expect(t.calls).toEqual(['share general']);
  });

  it.each([
    ['not in voice', { joined: null }, shareDisabledWords.notJoined],
    ['another channel on screen', { shown: 'random' }, shareElsewhereWords('general')],
    ['the helper not connected', { live: false }, shareDisabledWords.connecting],
  ])('is disabled, with its reason, when %s', (_name, over, reason) => {
    const t = fake();
    strip(t.companion, over);
    const button = screen.getByRole<HTMLButtonElement>('button', { name: 'Share screen' });
    expect(button.disabled).toBe(true);
    expect(screen.getByText(reason)).toBeTruthy();
    expect(button.getAttribute('aria-describedby')).toBe('native-share-why');
    fireEvent.click(button);
    expect(t.calls).toEqual([]);
    // Nothing is promised about sound or quality while it is off.
    expect(screen.queryByText(silentShareBefore)).toBeNull();
    expect(screen.queryByLabelText('Resolution')).toBeNull();
    expect(screen.queryByLabelText('Frame rate')).toBeNull();
  });

  it.each([
    ['capture-unsupported' as const, 'Screen sharing is not available in this desktop app yet.'],
    ['no-portal' as const, 'This desktop has no screen-cast portal'],
    ['not-wayland' as const, shareUnavailableWords['not-wayland']],
  ])('says so, from the grant, on a desktop that cannot share (%s; Q-D4-4), and is not locked off', (companionShareUnavailable, words) => {
    const t = fake({ companionShareUnavailable });
    strip(t.companion);
    expect(screen.getByText(words)).toBeTruthy();
    // Not locked: the next click asks again, and the grant is what decides.
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Share screen' }).disabled).toBe(false);
  });
});

describe('the silent share', () => {
  it('is said before the picker opens, and the quality is chosen first', () => {
    strip(fake().companion);
    expect(screen.getByText(silentShareBefore)).toBeTruthy();
    expect(silentShareBefore).toBe("Your screen's sound isn't shared from the Linux app yet. Others will see your screen without sound.");
  });

  it('is said while the picker is open', () => {
    strip(fake({ share: { kind: 'picking' } }).companion);
    expect(screen.getByText(silentShareBefore)).toBeTruthy();
  });

  it('is said in short while sharing', () => {
    strip(fake({ phase: 'connected', channel: 'general', companion: true, share: { kind: 'sharing', audio: false } }).companion);
    expect(screen.getByText(silentShareWhile)).toBeTruthy();
    expect(screen.queryByText(silentShareBefore)).toBeNull();
  });

  it('is not said when the client reports a sound route', () => {
    const r = strip(fake().companion, { soundRoute: true });
    expect(screen.queryByText(silentShareBefore)).toBeNull();
    r.unmount();
    strip(fake({ share: { kind: 'sharing', audio: true } }).companion, { soundRoute: true });
    expect(screen.queryByText(silentShareWhile)).toBeNull();
  });
});

describe('the indicator and Stop', () => {
  it('names the channel and offers Stop, which stops the share and nothing of voice', () => {
    const t = fake({ phase: 'connected', channel: 'general', companion: true, share: { kind: 'sharing', audio: false } });
    strip(t.companion);
    expect(screen.getByText('Sharing your screen in #general')).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Share screen' })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Stop sharing' }));
    expect(t.calls).toEqual(['stop']);
  });

  // The desktop's capture is the helper's, with no browser track to play (#2197):
  // the sharer's stage has no preview and no control for one.
  it('shows no preview of the screen while sharing', () => {
    const t = fake({ phase: 'connected', channel: 'general', companion: true, share: { kind: 'sharing', audio: false } });
    const { container } = strip(t.companion);
    expect(container.querySelector('video')).toBeNull();
    expect(screen.queryByRole('button', { name: /preview of your screen/i })).toBeNull();
  });

  it.each<[ShareState, string]>([
    [{ kind: 'claiming' }, 'Starting your screen share…'],
    [{ kind: 'picking' }, 'Starting your screen share…'],
    [{ kind: 'stopping' }, 'Stopping your screen share…'],
  ])('says %j', (share, words) => {
    strip(fake({ share }).companion);
    expect(screen.getByText(words)).toBeTruthy();
  });

  it('Stop can cancel a share that is starting, and is disabled while stopping', () => {
    const t = fake({ share: { kind: 'picking' } });
    const r = strip(t.companion);
    fireEvent.click(screen.getByRole('button', { name: 'Stop sharing' }));
    expect(t.calls).toEqual(['stop']);
    r.unmount();
    strip(fake({ share: { kind: 'stopping' } }).companion);
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Stopping…' }).disabled).toBe(true);
  });
});

describe('the refusals, each in its own words', () => {
  it.each<[CompanionGrantError, string]>([
    ['elsewhere', 'Your screen is being shared from another device of yours'],
    ['not-yet', 'Voice is still connecting; try again in a moment'],
    ['not-in-voice', companionRefusals['not-in-voice']],
    ['ended', companionRefusals.ended],
    ['failed', companionRefusals.failed],
  ])('grant refused: %s', (error, words) => {
    strip(fake({ phase: 'stopped', companion: true, companionRefusal: error, why: 'the client words' }).companion);
    expect(screen.getByText(words)).toBeTruthy();
    expect(screen.queryByText('the client words')).toBeNull();
  });

  it('voice_share_full: six are already sharing', () => {
    strip(fake({ share: idleShare({ ended: 'full' }) }).companion);
    expect(screen.getByText('Six people are already sharing in this room.')).toBeTruthy();
    expect(shareFullWords).toContain('Six');
  });

  it('a refused pick (NotAllowedError: main refused) says the screen could not be captured', () => {
    strip(fake({ share: idleShare({ ended: 'cancelled', cause: 'denied' }) }).companion);
    expect(screen.getAllByText('The screen could not be captured').length).toBeGreaterThan(0);
    expect(shareCauseWords.denied).toBe('The screen could not be captured');
  });

  it('a cancelled picker says nothing', () => {
    const { container } = strip(fake({ share: idleShare({ ended: 'cancelled' }) }).companion);
    expect(container.textContent).not.toMatch(/picker|cancel|closed|denied|portal/i);
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Share screen' }).disabled).toBe(false);
  });

  it('a share the person stopped says nothing', () => {
    const { container } = strip(fake({ share: idleShare({ ended: 'self' }) }).companion);
    expect(container.textContent).not.toMatch(/stopped/i);
  });

  it('a closed source says why', () => {
    strip(fake({ share: idleShare({ ended: 'browser' }) }).companion);
    expect(screen.getByText(shareSourceClosedWords)).toBeTruthy();
  });

  it('a share ended by a room renewal ends with words and is offered again, not resumed (Q-D4-2)', () => {
    const t = fake({ phase: 'stopped', companion: true, why: 'The voice room was renewed, so your screen ended. Share again to carry on.', share: idleShare({ ended: 'rotated' }) });
    strip(t.companion);
    expect(screen.getByText('The voice room was renewed, so your screen ended. Share again to carry on.')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Share screen' }));
    expect(t.calls).toEqual(['share general']);
  });

  it('a failed share says so', () => {
    strip(fake({ share: idleShare({ ended: 'failed' }) }).companion);
    expect(screen.getByText(shareFailedWords)).toBeTruthy();
    expect(shareFailedWords).toMatch(/not be permitted/);
  });
});

describe('the desktop quality choices', () => {
  it('defaults to Source at 60 fps with the 4K60 caution in the quality controls', () => {
    const t = fake();
    strip(t.companion);
    const resolution = screen.getByLabelText<HTMLSelectElement>('Resolution');
    const frameRate = screen.getByLabelText<HTMLSelectElement>('Frame rate');
    expect(Array.from(resolution.options).map((o) => o.value)).toEqual(['720p', '1080p', 'source']);
    // The default resolution offers all three frame rates.
    expect(Array.from(frameRate.options).map((o) => o.value)).toEqual(['15', '30', '60']);
    expect(resolution.value).toBe('source');
    expect(frameRate.value).toBe('60');
    expect(screen.getByRole('tooltip', { hidden: true }).textContent).toBe(sourceSixtyNote);
  });

  it.each([
    { resolution: '720p', label: '720p' },
    { resolution: '1080p', label: '1080p' },
    { resolution: 'source', label: 'Source (up to 4K)' },
  ] as const)('names $resolution and gives the browser’s estimate beside it', ({ resolution, label }) => {
    strip(fake().companion);
    const option = Array.from(screen.getByLabelText<HTMLSelectElement>('Resolution').options).find((o) => o.value === resolution);
    expect(option?.textContent).toBe(`${label} · ${estimateWords({ resolution, frameRate: 60 })}`);
  });

  it.each([{ kind: 'sharing' }])('is offered while the share is $kind, and a choice is sent to the client', ({ kind }) => {
    const t = fake({ phase: 'connected', channel: 'general', companion: true, share: { kind, audio: false } as unknown as ShareState });
    strip(t.companion);
    fireEvent.change(screen.getByLabelText('Frame rate'), { target: { value: '15' } });
    expect(t.calls).toEqual(['quality source15']);
  });

  it.each([{ kind: 'claiming' }, { kind: 'picking' }, { kind: 'publishing' }, { kind: 'resuming' }, { kind: 'stopping' }])('is not offered while the share is $kind', (share) => {
    strip(fake({ phase: 'connected', channel: 'general', companion: true, share: share as unknown as ShareState }).companion);
    expect(screen.queryByLabelText('Resolution')).toBeNull();
    expect(screen.queryByLabelText('Frame rate')).toBeNull();
  });

  it.each([shareQualityRefusedNote, qualityLaterNote])('says why while sharing when the choice did not apply: %s', (why) => {
    strip(fake({ phase: 'connected', channel: 'general', companion: true, share: { kind: 'sharing', audio: false }, why }).companion);
    expect(screen.getByText(why)).toBeTruthy();
  });

  it('shows no other note beside the live picker: it is not the picker’s', () => {
    strip(fake({ phase: 'connected', channel: 'general', companion: true, share: { kind: 'sharing', audio: false }, why: 'Something else went wrong earlier.' }).companion);
    expect(screen.queryByText('Something else went wrong earlier.')).toBeNull();
  });

  it.each(['720p', '1080p', 'source'] as const)('chooses 60 fps at %s without changing resolution (#2591)', (resolution) => {
    const t = fake({ shareQuality: { resolution, frameRate: 30 } });
    strip(t.companion);
    fireEvent.change(screen.getByLabelText('Frame rate'), { target: { value: '60' } });
    expect(t.calls).toEqual([`quality ${resolution}60`]);
  });

  it.each(['720p', '1080p', 'source'] as const)('chooses 15 fps at %s without changing resolution', (resolution) => {
    const t = fake({ shareQuality: { resolution, frameRate: 30 } });
    strip(t.companion);
    fireEvent.change(screen.getByLabelText('Frame rate'), { target: { value: '15' } });
    expect(t.calls).toEqual([`quality ${resolution}15`]);
  });

  it.each([
    { from: { resolution: '720p', frameRate: 15 }, to: '1080p', expected: '1080p15' },
    { from: { resolution: 'source', frameRate: 60 }, to: '1080p', expected: '1080p60' },
    { from: { resolution: 'source', frameRate: 60 }, to: '720p', expected: '720p60' },
  ] as const)('chooses $expected when changing resolution', ({ from, to, expected }) => {
    const t = fake({ shareQuality: from });
    strip(t.companion);
    fireEvent.change(screen.getByLabelText('Resolution'), { target: { value: to } });
    expect(t.calls).toEqual([`quality ${expected}`]);
  });

  it.each([false, true])('offers the new resolutions only with v3 support (%s)', (shareQualityV3) => {
    const t = fake({ shareQualityV3, shareQuality: { resolution: '1080p', frameRate: 15 } });
    strip(t.companion);
    const resolution = screen.getByLabelText<HTMLSelectElement>('Resolution');
    const newOptions = within(resolution).queryAllByRole('option', { name: /^(480p|1440p)/ });
    expect(newOptions).toHaveLength(shareQualityV3 ? 2 : 0);
    if (shareQualityV3) {
      fireEvent.change(resolution, { target: { value: '1440p' } });
      expect(t.calls).toEqual(['quality 1440p15']);
    }
  });

  it.each(companionQualityChoices(true))('describes Share screen and the quality controls at $resolution $frameRate only when needed', (shareQuality) => {
    strip(fake({ shareQuality, shareQualityV3: true }).companion);
    const warns = shareQuality.resolution === 'source' && shareQuality.frameRate === 60;
    const description = warns ? sourceSixtyNote : /^$/;
    const share = screen.getByRole('button', { name: 'Share screen', description });
    const resolution = screen.getByRole('combobox', { name: 'Resolution', description });
    const frameRate = screen.getByRole('combobox', { name: 'Frame rate', description });

    if (warns) {
      const caution = screen.getByRole('tooltip', { hidden: true });
      expect(caution.textContent).toBe(sourceSixtyNote);
      for (const control of [share, resolution, frameRate]) {
        expect(control.getAttribute('aria-describedby')).toBe(caution.id);
      }
    } else {
      expect(screen.queryByRole('tooltip', { hidden: true })).toBeNull();
    }
  });

  it('keeps the Source 60 caution in a 360×480 viewport as the dock scrolls', () => {
    const { companion } = fake();
    const { container } = render(
      <div className="dock">
        <section className="voice">
          <div className="voice-controls"><ShareButton companion={companion} joined="general" reason={null} /></div>
          <div className="voice-notes">
            <ShareNotes companion={companion} joined="general" reason={null} />
            <section aria-label="Voice diagnostics" />
          </div>
        </section>
      </div>,
    );
    const dock = container.querySelector('.dock');
    const controls = container.querySelector('.voice-controls');
    const [resolution, frameRate] = container.querySelectorAll('.share-quality');
    if (!dock || !controls || !resolution || !frameRate) throw new Error('Missing share controls');
    const caution = screen.getByRole('tooltip', { hidden: true });
    const height = vi.spyOn(document.documentElement, 'clientHeight', 'get').mockReturnValue(480);
    const width = vi.spyOn(document.documentElement, 'clientWidth', 'get').mockReturnValue(360);
    const visibleDock = vi.spyOn(dock, 'getBoundingClientRect').mockReturnValue(new DOMRect(0, 0, 360, 440));
    const controlBox = vi.spyOn(controls, 'getBoundingClientRect').mockReturnValue(new DOMRect(0, 8, 360, 36));
    const firstQuality = vi.spyOn(resolution, 'getBoundingClientRect').mockReturnValue(new DOMRect(12, 90, 170, 36));
    const lastQuality = vi.spyOn(frameRate, 'getBoundingClientRect').mockReturnValue(new DOMRect(12, 126, 170, 36));
    const tipBox = vi.spyOn(caution, 'getBoundingClientRect').mockReturnValue(new DOMRect(0, 0, 344, 96));
    const top = () => caution.style.getPropertyValue('--share-caution-top');
    try {
      fireEvent.scroll(dock);
      // Share screen is near the top and the diagnostics below the quality
      // controls can scroll offscreen. The caution fits just below the selects.
      expect(top()).toBe('170px');
      expect(caution.style.getPropertyValue('--share-caution-left')).toBe('8px');

      controlBox.mockReturnValue(new DOMRect(0, 330, 360, 36));
      firstQuality.mockReturnValue(new DOMRect(12, 368, 170, 36));
      lastQuality.mockReturnValue(new DOMRect(12, 404, 170, 36));
      fireEvent.scroll(dock);
      expect(top()).toBe('226px');

      // With space on neither outside edge, keep the caution above the selects.
      controlBox.mockReturnValue(new DOMRect(0, 8, 360, 36));
      fireEvent.scroll(dock);
      expect(top()).toBe('264px');
    } finally {
      for (const spy of [height, width, visibleDock, controlBox, firstQuality, lastQuality, tipBox]) spy.mockRestore();
    }
  });

  it.each([
    { what: 'one that is not offered', quality: { resolution: '720p', frameRate: 45 } as unknown as ShareQuality },
    { what: 'a stored Auto (issue #1659)', quality: { resolution: 'auto', frameRate: 30 } },
  ] as const)('shows $what as the default, and never offers Auto', ({ quality }) => {
    strip(fake({ shareQuality: quality }).companion);
    const select = screen.getByLabelText<HTMLSelectElement>('Resolution');
    expect(select.value).toBe('source');
    expect(screen.getByLabelText<HTMLSelectElement>('Frame rate').value).toBe('60');
    expect(Array.from(select.options).map((o) => o.textContent)).not.toContain('Auto');
    expect(screen.queryByRole('menu', { hidden: true })).toBeNull();
  });

  it('is offered while sharing, showing the choice in force', () => {
    strip(fake({ share: { kind: 'sharing', audio: false }, shareQuality: { resolution: '1080p', frameRate: 60 } }).companion);
    expect(screen.getByLabelText<HTMLSelectElement>('Resolution').value).toBe('1080p');
    expect(screen.getByLabelText<HTMLSelectElement>('Frame rate').value).toBe('60');
  });
});

// The sharer's Sending line (#1772): the browser's ShareReadout, fed from the
// companion's own publication stats (readShareStats), asked next to sending.
describe('the sharer’s readout', () => {
  const sample: ShareSample = { width: 1920, height: 1080, fps: 60, bytes: 1000, timestamp: 1000 };

  it.each(companionQualities.map((q) => ({ q })))('says what was asked of $q.resolution at $q.frameRate fps next to what is sent', async ({ q }) => {
    const t = fake({ shareQuality: q, phase: 'connected', channel: 'general', companion: true, share: { kind: 'sharing', audio: false } }, { ...sample, fps: q.frameRate });
    strip(t.companion);
    const readout = await screen.findByRole('status', { name: 'Share quality' });
    expect(readout.textContent).toContain(`${askedText(q as SettledQuality)}. `);
    expect(readout.textContent).toContain('Sending: ');
    expect(readout.textContent).toContain(`${String(q.frameRate)} fps`);
    expect(t.reads).toContainEqual(['sent', undefined]);
  });

  it('shows the CPU warning in the sharing strip from the companion’s outbound stats', async () => {
    vi.useFakeTimers();
    try {
      const t = fake({ phase: 'connected', companion: true, share: { kind: 'sharing', audio: false } }, { ...sample, fps: 1, limitation: 'cpu' });
      strip(t.companion);
      await act(async () => { await vi.advanceTimersByTimeAsync(4000); });
      expect(screen.getByText(/Your computer is too busy to send smoothly/)).toBeTruthy();
    } finally {
      vi.useRealTimers();
    }
  });

  it('reads the companion’s own stats, not a watched stream’s', async () => {
    const t = fake({ phase: 'connected', channel: 'general', companion: true, share: { kind: 'sharing', audio: false } }, sample);
    strip(t.companion);
    await screen.findByRole('status', { name: 'Share quality' });
    expect(t.reads.every(([direction]) => direction === 'sent')).toBe(true);
  });

  it.each([
    { kind: 'idle' as const },
    { kind: 'picking' as const },
    { kind: 'publishing' as const },
  ])('is not shown while the share is $kind', ({ kind }) => {
    const t = fake({ share: kind === 'idle' ? idleShare() : { kind } }, sample);
    strip(t.companion);
    expect(screen.queryByRole('status', { name: 'Share quality' })).toBeNull();
  });
});

describe('the others’ streams', () => {
  const people: ReadonlyMap<number, Person> = new Map([[2, { name: 'Ada' } as Person]]);
  function presenceWith(...sharers: readonly number[]): VoicePresenceV2 {
    return {
      schema: 'conch.voice_presence.v2',
      channel_id: 1,
      configured: true,
      available: true,
      rooms: [
        {
          participants: [1, ...sharers].map((id) => ({
            principal_id: id,
            can_publish: true,
            transmitting: false,
            joined_at: '2026-01-01T00:00:00Z',
            ...(id === 1 && !sharers.includes(1) ? {} : {
              sharing: true,
              sharing_audio: id === 2,
              share_started_at: '2026-01-01T00:00:01Z',
              share_quality: { resolution: '720p', frame_rate: 30 },
            }),
          })),
        },
      ],
    };
  }
  const tiles = (c: Companion, p: VoicePresenceV2 | null, over: { joined?: string | null; live?: boolean } = {}) =>
    render(<NativeStreams companion={c} presence={p} viewer={1} people={people} joined={over.joined === undefined ? 'general' : over.joined} live={over.live ?? true} />);
  const connected = (over: Partial<VoiceState> = {}) => fake({
    phase: 'connected', channel: 'general', companion: true, share: { kind: 'sharing', audio: false }, ...over,
  });

  // Issue #3245: the desktop's stream tiles mark an agent as the browser's do.
  it.each([
    { tile: 'not watched', watched: [], kind: 'agent' as const, marks: 1 },
    { tile: 'watched', watched: [2], kind: 'agent' as const, marks: 1 },
    { tile: 'not watched', watched: [], kind: 'human' as const, marks: 0 },
    { tile: 'watched', watched: [2], kind: 'human' as const, marks: 0 },
  ])('marks a $kind sharer\u2019s stream, $tile: $marks', ({ watched, kind, marks }) => {
    const t = connected({ watched: new Set(watched) });
    render(<NativeStreams companion={t.companion} presence={presenceWith(2)} viewer={1} people={new Map([[2, { name: 'Ada', kind }]])} joined="general" live />);
    expect(document.querySelectorAll('.identity-agent')).toHaveLength(marks);
  });

  // The sharer's own preview (#2864): the companion's capture, this page's
  // own track, in a muted thumbnail; the strip's Share button is its Stop.
  describe('the sharer\'s own preview', () => {
    afterEach(resetSharePreview);
    const withSelf = (c: Companion, attachShareSelf: CompanionClient['attachShareSelf']): Companion => ({ ...c, client: { ...c.client, attachShareSelf } });

    it('plays the companion\'s capture muted, first, with no Stop of its own, and lets it go when the share ends', () => {
      const attach = vi.fn<CompanionClient['attachShareSelf']>();
      const t = connected();
      const { rerender } = tiles(withSelf(t.companion, attach), presenceWith(1, 2));
      const own = screen.getByRole('region', { name: 'Your stream' });
      const video = within(own).getByLabelText<HTMLVideoElement>('Preview of your screen');
      expect(video.muted).toBe(true);
      expect(own.querySelector('audio')).toBeNull();
      expect(attach).toHaveBeenLastCalledWith(video);
      expect(within(own).getByRole('img', { name: 'sharing their screen' }).textContent).toBe('LIVE');
      expect(own.querySelector('.share-title')?.textContent).toBe('You · LIVE · 720p · 30 fps');
      expect(within(own).queryByRole('button', { name: 'Stop sharing' })).toBeNull();
      // First among the tiles, before the others' streams.
      expect(own.parentElement?.firstElementChild).toBe(own);
      // No watch, preview or subscription of the person's own stream.
      expect(t.previewStream).not.toHaveBeenCalledWith(1, expect.anything());
      expect(screen.queryByRole('region', { name: 'You\'s stream' })).toBeNull();
      rerender(<NativeStreams companion={withSelf({ ...t.companion, state: { ...t.companion.state, share: { kind: 'idle', ended: 'self' } } }, attach)} presence={presenceWith(2)} viewer={1} people={people} joined="general" live />);
      expect(screen.queryByRole('region', { name: 'Your stream' })).toBeNull();
      expect(attach).toHaveBeenLastCalledWith(null);
    });

    it('shows nothing while the share is starting, or for a share in another channel', () => {
      tiles(connected({ share: { kind: 'publishing' } }).companion, null);
      expect(screen.queryByRole('region', { name: 'Your stream' })).toBeNull();
      cleanup();
      tiles(connected({ channel: 'random' }).companion, null);
      expect(screen.queryByRole('region', { name: 'Your stream' })).toBeNull();
    });

    it('is hidden by its toggle, and the choice holds for the next share in this run', () => {
      const attach = vi.fn<CompanionClient['attachShareSelf']>();
      const t = connected();
      tiles(withSelf(t.companion, attach), presenceWith(1));
      fireEvent.click(screen.getByRole('button', { name: 'Hide preview of your screen' }));
      expect(screen.queryByLabelText('Preview of your screen')).toBeNull();
      expect(attach).toHaveBeenLastCalledWith(null);
      cleanup();
      reloadSharePreview();
      tiles(withSelf(t.companion, attach), presenceWith(1));
      expect(screen.queryByLabelText('Preview of your screen')).toBeNull();
      expect(screen.getByRole('button', { name: 'Show preview of your screen' })).toBeTruthy();
    });
  });

  it('offers Watch stream before the companion connects, and starts it on click', () => {
    const t = fake();
    tiles(t.companion, presenceWith(2));
    const tile = screen.getByRole('region', { name: "Ada's stream" });
    expect(tile.textContent).toContain('Ada · LIVE · 720p · 30 fps · with sound');
    expect(tile.querySelector('video')).toBeNull();
    expect(t.previewStream).not.toHaveBeenCalled();
    fireEvent.click(within(tile).getByRole('button', { name: 'Watch stream' }));
    expect(t.calls).toEqual(['watch general 2']);
  });

  it('shows at most four muted previews and skips streams without a preview layer', () => {
    const t = connected({ previewUnavailable: new Set([3]) });
    const { container } = tiles(t.companion, presenceWith(2, 3, 4, 5, 6, 7));
    const previews = screen.getAllByLabelText<HTMLVideoElement>(othersPreview);
    expect(previews).toHaveLength(4);
    expect(previews.every((video) => video.muted)).toBe(true);
    expect(container.querySelector('audio')).toBeNull();
    expect(t.previewStream.mock.calls).toEqual([[2, true], [4, true], [5, true], [6, true]]);
    expect(t.attachPreview.mock.calls).toEqual([[2, previews[0]], [4, previews[1]], [5, previews[2]], [6, previews[3]]]);
    expect(screen.getAllByRole('button', { name: 'Watch stream' })).toHaveLength(6);
  });

  it('pauses the companion preview when the panel is hidden and resumes it on return', () => {
    const visibility = vi.spyOn(document, 'visibilityState', 'get');
    try {
      visibility.mockReturnValue('visible');
      const t = connected();
      tiles(t.companion, presenceWith(2));
      const video = screen.getByLabelText("Preview of Ada's screen");
      visibility.mockReturnValue('hidden');
      act(() => { document.dispatchEvent(new Event('visibilitychange')); });
      expect(t.previewStream.mock.calls).toEqual([[2, true], [2, false]]);
      expect(t.attachPreview).toHaveBeenLastCalledWith(2, null);
      visibility.mockReturnValue('visible');
      act(() => { document.dispatchEvent(new Event('visibilitychange')); });
      expect(t.previewStream).toHaveBeenLastCalledWith(2, true);
      expect(t.attachPreview).toHaveBeenLastCalledWith(2, video);
    } finally {
      visibility.mockRestore();
    }
  });

  it('removes previews when data saver is on and leaves Watch stream available', () => {
    const connection = Object.assign(new EventTarget(), { saveData: true });
    vi.stubGlobal('navigator', Object.assign(Object.create(navigator) as Navigator, { connection }));
    try {
      const t = connected();
      tiles(t.companion, presenceWith(2));
      expect(screen.queryByLabelText(othersPreview)).toBeNull();
      expect(t.previewStream).not.toHaveBeenCalled();
      expect(screen.getByRole('button', { name: 'Watch stream' })).toBeTruthy();

      connection.saveData = false;
      act(() => { connection.dispatchEvent(new Event('change')); });
      expect(t.previewStream).toHaveBeenLastCalledWith(2, true);
      connection.saveData = true;
      act(() => { connection.dispatchEvent(new Event('change')); });
      expect(t.previewStream).toHaveBeenLastCalledWith(2, false);
      expect(screen.queryByLabelText(othersPreview)).toBeNull();
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('refreshes a still on a narrow panel and pauses previews while watching there', () => {
    vi.stubGlobal('matchMedia', () => Object.assign(new EventTarget(), { matches: true }));
    vi.useFakeTimers();
    try {
      const t = connected();
      const presence = presenceWith(2, 3);
      const { rerender } = tiles(t.companion, presence);
      expect(t.previewStream).toHaveBeenCalledWith(2, true);
      act(() => { vi.advanceTimersByTime(stillForMs); });
      expect(t.previewStream).toHaveBeenCalledWith(2, false);
      act(() => { vi.advanceTimersByTime(stillEveryMs - stillForMs); });
      expect(t.previewStream).toHaveBeenCalledTimes(6);
      expect(t.previewStream).toHaveBeenLastCalledWith(3, true);
      const watching = { ...t.companion, state: { ...t.companion.state, watched: new Set([2]) } };
      rerender(<NativeStreams companion={watching} presence={presence} viewer={1} people={people} joined="general" live />);
      expect(screen.queryByLabelText(othersPreview)).toBeNull();
      expect(t.previewStream).toHaveBeenLastCalledWith(3, false);
    } finally {
      vi.useRealTimers();
      vi.unstubAllGlobals();
    }
  });

  it('opens the watched stream in place of its preview', () => {
    const t = connected();
    const presence = presenceWith(2, 3);
    const { rerender } = tiles(t.companion, presence);
    const tile = screen.getByRole('region', { name: "Ada's stream" });
    fireEvent.click(within(tile).getByRole('button', { name: 'Watch stream' }));
    expect(t.calls).toEqual(['watch general 2']);
    const watching = { ...t.companion, state: { ...t.companion.state, watched: new Set([2]) } };
    rerender(<NativeStreams companion={watching} presence={presence} viewer={1} people={people} joined="general" live />);
    expect(screen.getByRole('region', { name: 'Shared screen' })).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Stop watching' })).toBeTruthy();
    expect(screen.queryByLabelText("Preview of Ada's screen")).toBeNull();
    expect(screen.getAllByLabelText(othersPreview)).toHaveLength(1);
    expect(t.previewStream.mock.calls).toEqual([[2, true], [3, true], [2, false]]);
  });

  it('does not preview during the last watch’s leave and previews on the next connection', async () => {
    let finishClose: (() => void) | undefined;
    const closing = new Promise<void>((resolve) => { finishClose = resolve; });
    const room = newLiveKitRoom();
    const nextRoom = newLiveKitRoom();
    for (const offline of [room, nextRoom]) {
      vi.spyOn(offline, 'connect').mockResolvedValue(undefined);
      vi.spyOn(offline, 'microphones').mockResolvedValue(null);
    }
    const close = vi.spyOn(room, 'close').mockReturnValue(closing);
    const previews = vi.spyOn(room, 'setPreviews');
    const attach = vi.spyOn(room, 'attachPreview');
    const nextPreviews = vi.spyOn(nextRoom, 'setPreviews');
    const nextAttach = vi.spyOn(nextRoom, 'attachPreview');
    const end = vi.fn(() => Promise.resolve());
    const client = new VoiceClient({
      clock: new FakeClock(),
      random: () => 0,
      createSession: () => Promise.resolve({ ok: false, failure: 'invalid' }),
      companion: {
        grant: () => Promise.resolve({ ok: true, grant: { livekitUrl: 'wss://lk.example', token: 'test', identity: 'p1.screen', expiresAt: '2026-12-07T00:00:00Z' } }),
        end,
        arm: () => Promise.resolve(),
        onEnd: () => () => undefined,
        onStopCapture: () => () => undefined,
        deafened: () => false,
        onDeafened: () => () => undefined,
      },
      report: () => Promise.resolve('ok'),
      newRoom: vi.fn(() => nextRoom).mockReturnValueOnce(room),
      claimShare: () => Promise.resolve({ ok: false, failure: 'invalid' }),
      stopShare: () => Promise.resolve(),
    });
    const presence = presenceWith(2, 3);
    function Panel() {
      const state = useSyncExternalStore(client.subscribe, client.snapshot);
      return <NativeStreams companion={{ client, state }} presence={presence} viewer={1} people={people} joined="general" live />;
    }
    const view = render(<Panel />);
    fireEvent.click(within(screen.getByRole('region', { name: "Ada's stream" })).getByRole('button', { name: 'Watch stream' }));
    await act(settle);
    expect(previews).toHaveBeenLastCalledWith(new Set([3]));
    previews.mockClear();
    attach.mockClear();

    // The last watch is cleared before the connection's snapshot goes idle.
    fireEvent.click(screen.getByRole('button', { name: 'Stop watching' }));
    expect(client.snapshot()).toMatchObject({ phase: 'connected', watched: new Set() });
    expect(previews.mock.calls).toEqual([[new Set()]]);
    expect(attach.mock.calls).toEqual([[3, null]]);
    expect(screen.queryAllByLabelText(othersPreview)).toHaveLength(0);

    await act(settle);
    expect(close).toHaveBeenCalledOnce();
    expect(end).not.toHaveBeenCalled();
    expect(screen.queryAllByLabelText(othersPreview)).toHaveLength(0);
    expect(previews).toHaveBeenCalledOnce();
    expect(attach).toHaveBeenCalledOnce();
    await act(() => {
      finishClose?.();
      return settle();
    });
    expect(end).toHaveBeenCalledOnce();

    const other = screen.getByRole('region', { name: "Member 3's stream" });
    fireEvent.click(within(other).getByRole('button', { name: 'Watch stream' }));
    await act(settle);
    expect(nextPreviews).toHaveBeenLastCalledWith(new Set([2]));
    expect(nextAttach).toHaveBeenLastCalledWith(2, screen.getByLabelText("Preview of Ada's screen"));
    view.unmount();
    await client.leave();
  });

  it('draws no tile for the person’s own stream, nor out of voice', () => {
    const own = tiles(fake().companion, presenceWith(1));
    expect(own.container.textContent).toBe('');
    own.unmount();
    expect(tiles(fake().companion, presenceWith(2), { joined: null }).container.textContent).toBe('');
  });

  it('Watch stream and previews are off while the helper is not connected', () => {
    const t = connected();
    tiles(t.companion, presenceWith(2), { live: false });
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Watch stream' }).disabled).toBe(true);
    expect(t.previewStream).not.toHaveBeenCalled();
  });

  it('a watched stream has focus, volume, full screen and Stop watching, and stopping keeps voice', () => {
    const t = fake({ phase: 'connected', companion: true, watched: new Set([2]) });
    tiles(t.companion, presenceWith(2));
    expect(screen.getByRole('region', { name: 'Shared screen' })).toBeTruthy();
    expect(screen.getByLabelText('Share volume')).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Full screen' })).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: "Focus Ada's screen" }));
    fireEvent.click(screen.getByRole('button', { name: 'Stop watching' }));
    expect(t.calls).toEqual(['focus 2', 'watchStream 2 false']);
  });

  // Issue #1512 (voice-multi-share.md §7.4): the companion is the one playback
  // owner of every watched stream's sound, so each watched tile has the sound
  // controls of its own, and one tile's mute leaves the other's alone.
  it('several watched streams each have their own mute and volume, and the unwatched one has Watch stream', () => {
    const many: ReadonlyMap<number, Person> = new Map([[2, { name: 'Ada' } as Person], [3, { name: 'Bo' } as Person], [4, { name: 'Cy' } as Person]]);
    const t = fake({ phase: 'connected', companion: true, watched: new Set([2, 3]), focusedShare: 2 });
    render(<NativeStreams companion={t.companion} presence={presenceWith(2, 3, 4)} viewer={1} people={many} joined="general" live />);
    expect(screen.getAllByRole('region', { name: 'Shared screen' })).toHaveLength(2);
    expect(screen.getAllByLabelText('Share volume')).toHaveLength(2);
    const mutes = screen.getAllByRole<HTMLButtonElement>('button', { name: 'Mute share' });
    expect(mutes).toHaveLength(2);
    fireEvent.click(mutes[0] as HTMLButtonElement);
    expect(screen.getAllByRole('button', { name: 'Unmute share' })).toHaveLength(1);
    expect(screen.getAllByRole('button', { name: 'Mute share' })).toHaveLength(1);
    const cy = screen.getByRole('region', { name: "Cy's stream" });
    expect(within(cy).getByRole('button', { name: 'Watch stream' })).toBeTruthy();
    expect(within(cy).queryByLabelText('Share volume')).toBeNull();
  });

  it('focus on the focused stream lets it go', () => {
    const t = fake({ phase: 'connected', companion: true, watched: new Set([2]), focusedShare: 2 });
    tiles(t.companion, presenceWith(2));
    fireEvent.click(screen.getByRole('button', { name: "Focus Ada's screen" }));
    expect(t.calls).toEqual(['focus null']);
  });
});

describe('no raw HTML or inline style', () => {
  it('renders the notes as text', () => {
    const spy = vi.spyOn(console, 'error');
    const { container } = strip(fake({ share: idleShare({ ended: 'failed' }) }).companion);
    expect(container.querySelector('[style]')).toBeNull();
    expect(spy).not.toHaveBeenCalled();
  });
});

// ---- the Linux share's sound (issue #1854)

const reasonsOfSound: readonly ShareSoundReason[] = ['old-helper', 'old-server', 'consent-failed', 'no-pipewire', 'no-process-tree', 'publish-refused', 'unavailable'];

// A share sound as the hook gives it, with its calls recorded.
function soundUi(over: Partial<ShareSoundUi> = {}): { readonly sound: ShareSoundUi; readonly calls: string[] } {
  const calls: string[] = [];
  const sound: ShareSoundUi = {
    view: { choice: 'system_excluding_call' },
    audio: undefined,
    live: false,
    busy: false,
    note: null,
    choose: (c) => { calls.push(`choose ${c}`); },
    mute: (m) => { calls.push(`mute ${String(m)}`); },
    ...over,
  };
  return { sound, calls };
}

const sharingState = (over: Partial<VoiceState> = {}): Companion => fake({ phase: 'connected', channel: 'general', companion: true, share: { kind: 'sharing', audio: false }, ...over }).companion;

function withSound(c: Companion, sound: ShareSoundUi | undefined, over: { joined?: string | null; reason?: string | null } = {}) {
  const joined = over.joined === undefined ? 'general' : over.joined;
  const reason = over.reason === undefined ? null : over.reason;
  return render(
    <>
      <ShareButton companion={c} joined={joined} reason={reason} />
      <ShareNotes companion={c} joined={joined} reason={reason} {...(sound === undefined ? {} : { sound })} />
      {sound === undefined ? null : <ShareSoundMute sound={sound} />}
    </>,
  );
}

describe('with main’s switch off (no share sound in the view)', () => {
  it('shows no toggle and no mute, and says what it said before', () => {
    withSound(fake().companion, undefined);
    expect(screen.queryByLabelText(shareWithSoundLabel)).toBeNull();
    expect(screen.queryByRole('button', { name: /share sound/ })).toBeNull();
    expect(screen.getByText(silentShareBefore)).toBeTruthy();
  });

  it('shows the original indicator and silent words while sharing', () => {
    withSound(sharingState(), undefined);
    expect(screen.getByText(indicatorWords('general'))).toBeTruthy();
    expect(screen.getByText(silentShareWhile)).toBeTruthy();
    expect(screen.queryByText(/its sound/)).toBeNull();
  });
});

it('shows stream names and decisions only while the share has sound', () => {
  const view = { choice: 'system_excluding_call' as const };
  const { sound } = soundUi({
    view,
    live: true,
    audio: {
      state: 'on', muted: false, sources: 1,
      streams: [
        { application: 'Firefox', media: 'Music', reason: 'captured' },
        { application: 'Conch', media: 'Remote voice', reason: 'call_playback' },
      ],
    },
  });
  const live = sharingState();
  const { rerender } = withSound(live, sound);
  fireEvent.click(screen.getByText('What’s being shared'));
  expect(screen.getByText(/Firefox.*Music/).textContent).toContain('Captured');
  expect(screen.getByText(/Conch.*Remote voice/).textContent).toContain('Excluded · Call playback');
  rerender(<ShareNotes companion={live} joined="general" reason={null} sound={{ ...sound, view: { ...view, choice: 'none' } }} />);
  expect(screen.queryByText('What’s being shared')).toBeNull();
});

describe('the toggle, before the picker', () => {
  it('is “Share with sound”, on by default, and replaces the silent note', () => {
    const { sound } = soundUi();
    withSound(fake().companion, sound);
    const box = screen.getByRole<HTMLInputElement>('checkbox', { name: shareWithSoundLabel });
    expect(box.checked).toBe(true);
    expect(box.disabled).toBe(false);
    expect(box.getAttribute('aria-describedby')).toBeNull();
    expect(screen.queryByText(silentShareBefore)).toBeNull();
    expect(screen.queryByText(shareWithoutSoundNote)).toBeNull();
  });

  it('“Share without sound” is one click: the choice goes to main, and the page shows main’s answer, not its own', () => {
    const { sound, calls } = soundUi();
    withSound(fake().companion, sound);
    fireEvent.click(screen.getByRole('checkbox', { name: shareWithSoundLabel }));
    expect(calls).toEqual(['choose none']);
    // Nothing is optimistic: the box still shows the confirmed choice.
    expect(screen.getByRole<HTMLInputElement>('checkbox', { name: shareWithSoundLabel }).checked).toBe(true);
  });

  it('with the choice none it is unchecked, says the share will be without sound, and one click turns it on', () => {
    const { sound, calls } = soundUi({ view: { choice: 'none' } });
    withSound(fake().companion, sound);
    const box = screen.getByRole<HTMLInputElement>('checkbox', { name: shareWithSoundLabel });
    expect(box.checked).toBe(false);
    expect(screen.getByText(shareWithoutSoundNote)).toBeTruthy();
    fireEvent.click(box);
    expect(calls).toEqual(['choose system_excluding_call']);
  });

  it('is operable from the keyboard: focusable, with a label', () => {
    const { sound } = soundUi();
    withSound(fake().companion, sound);
    const box = screen.getByRole<HTMLInputElement>('checkbox', { name: shareWithSoundLabel });
    box.focus();
    expect(document.activeElement).toBe(box);
    expect(box.tabIndex).toBe(0);
  });

  it.each(['old-helper', 'old-server'] as const)('is disabled with its reason when there is no route (%s), still shows main’s choice, and the share goes on silent', (reason) => {
    const { sound, calls } = soundUi({ view: { choice: 'system_excluding_call', unavailable: reason } });
    const t = fake();
    withSound(t.companion, sound);
    const box = screen.getByRole<HTMLInputElement>('checkbox', { name: shareWithSoundLabel });
    expect(box.disabled).toBe(true);
    // The box is main's choice, which the next share acts on (#1854 review F3).
    expect(box.checked).toBe(true);
    expect(box.getAttribute('aria-describedby')).toBe('native-share-sound-why');
    expect(screen.getByText(shareSoundWords[reason]).getAttribute('id')).toBe('native-share-sound-why');
    fireEvent.click(box);
    expect(calls).toEqual([]);
    // The share itself is still offered.
    fireEvent.click(screen.getByRole('button', { name: 'Share screen' }));
    expect(t.calls).toEqual(['share general']);
  });

  it.each(reasonsOfSound.filter((r) => r !== 'old-helper' && r !== 'old-server'))('is disabled before the picker when the helper’s last state is a failure (%s), with its words, and still shows main’s choice', (reason) => {
    const { sound, calls } = soundUi({ view: { choice: 'system_excluding_call', unavailable: reason } });
    withSound(fake().companion, sound);
    const box = screen.getByRole<HTMLInputElement>('checkbox', { name: shareWithSoundLabel });
    expect(box.disabled).toBe(true);
    expect(box.checked).toBe(true);
    expect(box.getAttribute('aria-describedby')).toBe('native-share-sound-why');
    expect(screen.getByText(shareSoundWords[reason])).toBeTruthy();
    fireEvent.click(box);
    expect(calls).toEqual([]);
  });

  it.each(reasonsOfSound)('agrees with main’s choice none whatever the reason (%s): unchecked', (reason) => {
    const { sound } = soundUi({ view: { choice: 'none', unavailable: reason } });
    withSound(fake().companion, sound);
    expect(screen.getByRole<HTMLInputElement>('checkbox', { name: shareWithSoundLabel }).checked).toBe(false);
  });

  // #1854 review round 2: while the share is only publishing the hook does
  // not hold it, so a choice then would end its sound at once. The toggle is
  // shown only where the hook counts the share live.
  it('is not shown while the share is publishing, and is again once it is sharing', () => {
    const { sound } = soundUi({ live: false });
    const r = withSound(sharingState({ share: { kind: 'publishing' } }), sound);
    expect(screen.queryByRole('checkbox', { name: shareWithSoundLabel })).toBeNull();
    r.unmount();
    const { sound: live } = soundUi({ live: true });
    withSound(sharingState(), live);
    expect(screen.getByRole('checkbox', { name: shareWithSoundLabel })).toBeTruthy();
  });

  it('is disabled while a choice waits for main', () => {
    const { sound } = soundUi({ busy: true });
    withSound(fake().companion, sound);
    expect(screen.getByRole<HTMLInputElement>('checkbox', { name: shareWithSoundLabel }).disabled).toBe(true);
  });

  it('is not offered while Share itself is off with its reason, and not while the picker opens', () => {
    const { sound } = soundUi();
    withSound(fake().companion, sound, { reason: shareDisabledWords.notJoined, joined: null });
    expect(screen.queryByLabelText(shareWithSoundLabel)).toBeNull();
    cleanup();
    withSound(fake({ share: { kind: 'picking' } }).companion, sound);
    expect(screen.queryByLabelText(shareWithSoundLabel)).toBeNull();
    expect(screen.queryByText(silentShareBefore)).toBeNull();
  });

  it('says a note for a choice that could not be kept', () => {
    const { sound } = soundUi({ note: "That choice couldn't be saved." });
    withSound(fake().companion, sound);
    expect(screen.getByText("That choice couldn't be saved.")).toBeTruthy();
  });
});

describe('every reason, said', () => {
  it.each(reasonsOfSound)('during a share, %s has its words, and the share goes on', (reason) => {
    const { sound } = soundUi({ view: { choice: 'system_excluding_call', unavailable: reason }, live: true });
    withSound(sharingState(), sound);
    expect(screen.getByText(shareSoundWords[reason])).toBeTruthy();
    // Still sharing; the indicator does not claim sound.
    expect(screen.getByText(soundIndicatorWords('general', undefined))).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Stop sharing' })).toBeTruthy();
  });

  it.each(reasonsOfSound.filter((r) => r !== 'old-helper' && r !== 'old-server'))('a failure of the sound (%s) leaves the toggle usable, to try again', (reason) => {
    const { sound, calls } = soundUi({ view: { choice: 'system_excluding_call', unavailable: reason }, live: true });
    withSound(sharingState(), sound);
    const box = screen.getByRole<HTMLInputElement>('checkbox', { name: shareWithSoundLabel });
    expect(box.disabled).toBe(false);
    expect(box.checked).toBe(true);
    fireEvent.click(box);
    expect(calls).toEqual(['choose none']);
  });
});

describe('the indicator', () => {
  const live = (audio: ShareSoundUi['audio']) => {
    const { sound } = soundUi({ audio, live: true });
    withSound(sharingState(), sound);
  };

  it('says with sound only once the helper said on, and names the channel', () => {
    live({ state: 'on', muted: false, sources: 3 });
    expect(screen.getByText('Sharing your screen and its sound in #general (sound from 3 apps)')).toBeTruthy();
  });

  it('on with nothing playing says nothing is playing', () => {
    live({ state: 'on', muted: false, sources: 0, problem: 'no_sources' });
    expect(screen.getByText('Sharing your screen and its sound in #general (nothing is playing)')).toBeTruthy();
  });

  it.each([
    ['no state yet (before the helper answered)', undefined],
    ['off', { state: 'off', muted: false, sources: 0 }],
    ['unavailable', { state: 'unavailable', muted: false, sources: 0, problem: 'no_pipewire' }],
  ] as const)('never says with sound with %s', (_name, audio) => {
    live(audio);
    expect(screen.getByText('Sharing your screen without sound in #general')).toBeTruthy();
    expect(screen.queryByText(/its sound/)).toBeNull();
  });

  it('is “Starting” before the share is live, and never with sound then either', () => {
    const { sound } = soundUi({ audio: { state: 'on', muted: false, sources: 2 } });
    withSound(fake({ share: { kind: 'picking' } }).companion, sound);
    expect(screen.getByText('Starting your screen share…')).toBeTruthy();
    expect(screen.queryByText(/its sound/)).toBeNull();
  });

  it('is not said at all outside a share', () => {
    const { sound } = soundUi({ audio: { state: 'on', muted: false, sources: 2 } });
    withSound(fake().companion, sound);
    expect(screen.queryByText(/Sharing your screen/)).toBeNull();
  });
});

describe('the share-sound mute', () => {
  const mute = (muted: boolean, over: Partial<ShareSoundUi> = {}) => {
    const u = soundUi({ audio: { state: 'on', muted, sources: 2 }, live: true, ...over });
    withSound(sharingState(), u.sound);
    return u;
  };

  it('sits beside Stop, labelled as the share’s sound, and is not pressed when the helper says it is not muted', () => {
    mute(false);
    const button = screen.getByRole<HTMLButtonElement>('button', { name: 'Mute share sound' });
    expect(button.getAttribute('aria-pressed')).toBe('false');
    expect(button.disabled).toBe(false);
    // Not the microphone's: there is no "Mute" here, and Stop is its neighbour in the strip.
    expect(screen.queryByRole('button', { name: 'Mute' })).toBeNull();
    expect(screen.getByRole('button', { name: 'Stop sharing' })).toBeTruthy();
  });

  it('shows the helper’s confirmed mute: pressed and “Unmute share sound”', () => {
    mute(true);
    const button = screen.getByRole('button', { name: 'Unmute share sound' });
    expect(button.getAttribute('aria-pressed')).toBe('true');
  });

  it('a click asks for the other state, and nothing else', () => {
    const a = mute(false);
    fireEvent.click(screen.getByRole('button', { name: 'Mute share sound' }));
    expect(a.calls).toEqual(['mute true']);
    cleanup();
    const b = mute(true);
    fireEvent.click(screen.getByRole('button', { name: 'Unmute share sound' }));
    expect(b.calls).toEqual(['mute false']);
  });

  it('waits for main while a call is out', () => {
    mute(false, { busy: true });
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Mute share sound' }).disabled).toBe(true);
  });

  it.each([
    ['the sound is not on', { state: 'unavailable', muted: false, sources: 0, problem: 'no_pipewire' }, true],
    ['the sound is off', { state: 'off', muted: false, sources: 0 }, true],
    ['the helper has no state (v1, v2)', undefined, true],
    ['the share is not live', { state: 'on', muted: false, sources: 1 }, false],
  ] as const)('is not offered when %s', (_name, audio, live) => {
    const { sound } = soundUi({ audio, live });
    withSound(live ? sharingState() : fake().companion, sound);
    expect(screen.queryByRole('button', { name: /share sound/ })).toBeNull();
  });
});

// ---- what the share's sound is (issue #2557)

describe('what the share’s sound is, and the chooser', () => {
  const on = { state: 'on' as const, muted: false };

  function sourceUi(audio: ShareSoundUi['audio'], over: Partial<ShareSoundUi> = {}): { readonly sound: ShareSoundUi; readonly calls: string[] } {
    const calls: string[] = [];
    const { sound } = soundUi({
      live: true,
      audio,
      source: (s) => {
        calls.push(s.kind === 'app' ? `source app ${s.name}` : 'source system');
      },
      ...over,
    });
    return { sound, calls };
  }

  const chooser = () => screen.queryByRole('group', { name: 'Sound from' });
  const choices = () => within(screen.getByRole('group', { name: 'Sound from' })).getAllByRole('button').map((b) => b.textContent);

  it('says "Sound: <App>" for the application the person narrowed the share to (now or before), with the chooser closed behind Change', () => {
    const { sound, calls } = sourceUi({ ...on, sources: 2, selection: 'app', app: 'Firefox', apps: ['Firefox', 'Jellyfin Media Player'] });
    withSound(sharingState(), sound);
    expect(screen.getByText('Sound: Firefox')).toBeTruthy();
    expect(screen.getByText(soundIndicatorWords('general', sound.audio))).toBeTruthy();
    expect(screen.getByText(/its sound/)).toBeTruthy();
    expect(chooser()).toBeNull();
    const change = screen.getByRole('button', { name: 'Change' });
    expect(change.getAttribute('aria-expanded')).toBe('false');
    // Change reveals the chooser, all apps first, and sends nothing.
    fireEvent.click(change);
    expect(change.getAttribute('aria-expanded')).toBe('true');
    expect(chooser()?.id).toBe(change.getAttribute('aria-controls'));
    expect(choices()).toEqual(['All apps (except the call)', 'Firefox', 'Jellyfin Media Player']);
    expect(calls).toEqual([]);
  });

  it('before the remembered app plays, says it is the app chosen last time, never its key, and keeps Change (#3184)', () => {
    const { sound, calls } = sourceUi({ ...on, sources: 0, selection: 'app', app: 'mozillafirefox', apps: ['mpv'] });
    withSound(sharingState(), sound);
    expect(screen.getByText('Sound: the app you chose last time (not playing yet)')).toBeTruthy();
    expect(screen.queryByText(/mozillafirefox/)).toBeNull();
    expect(chooser()).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Change' }));
    expect(choices()).toEqual(['All apps (except the call)', 'mpv']);
    fireEvent.click(screen.getByRole('button', { name: 'All apps (except the call)' }));
    expect(calls).toEqual(['source system']);
  });

  it('a choice from Change asks for it once and closes the chooser; the one in force asks nothing', () => {
    const { sound, calls } = sourceUi({ ...on, sources: 1, selection: 'app', app: 'Firefox', apps: ['Firefox', 'mpv'] });
    withSound(sharingState(), sound);
    fireEvent.click(screen.getByRole('button', { name: 'Change' }));
    fireEvent.click(screen.getByRole('button', { name: 'mpv' }));
    expect(calls).toEqual(['source app mpv']);
    expect(chooser()).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Change' }));
    fireEvent.click(screen.getByRole('button', { name: 'Firefox' }));
    expect(chooser()).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Change' }));
    fireEvent.click(screen.getByRole('button', { name: 'All apps (except the call)' }));
    expect(calls).toEqual(['source app mpv', 'source system']);
  });

  it('Escape closes the chooser opened by Change, sends nothing, and gives focus back to Change', () => {
    const { sound, calls } = sourceUi({ ...on, sources: 3, selection: 'system', apps: ['Firefox'] });
    withSound(sharingState(), sound);
    const change = screen.getByRole('button', { name: 'Change' });
    fireEvent.click(change);
    fireEvent.keyDown(screen.getByRole('button', { name: 'Firefox' }), { key: 'Escape' });
    expect(chooser()).toBeNull();
    expect(change.getAttribute('aria-expanded')).toBe('false');
    expect(document.activeElement).toBe(change);
    expect(calls).toEqual([]);
  });

  it('All apps keeps its place when an app stops playing (#2561)', () => {
    const { sound } = sourceUi({ ...on, sources: 0, selection: 'no_match', apps: ['Firefox', 'Jellyfin Media Player', 'mpv'] });
    const { rerender } = withSound(sharingState(), sound);
    const whole = (): HTMLElement => screen.getByRole('button', { name: 'All apps (except the call)' });
    const before = whole();
    expect(choices().indexOf('All apps (except the call)')).toBe(0);
    const fewer = sourceUi({ ...on, sources: 0, selection: 'no_match', apps: ['mpv'] }).sound;
    rerender(
      <>
        <ShareButton companion={sharingState()} joined="general" reason={null} />
        <ShareNotes companion={sharingState()} joined="general" reason={null} sound={fewer} />
        <ShareSoundMute sound={fewer} />
      </>,
    );
    expect(choices()).toEqual(['All apps (except the call)', 'mpv']);
    expect(whole()).toBe(before);
    expect(whole().previousElementSibling).toBeNull();
  });

  it('with more than one app playing and none decided says no sound is shared, offers each app and all apps as buttons, and chooses nothing itself', () => {
    const { sound, calls } = sourceUi({ ...on, sources: 0, selection: 'no_match', apps: ['Firefox', 'Jellyfin Media Player'] });
    withSound(sharingState(), sound);
    expect(screen.getByText(/No sound is shared yet\. Choose/)).toBeTruthy();
    expect(screen.getByText('Sharing your screen without sound in #general')).toBeTruthy();
    expect(choices()).toEqual(['All apps (except the call)', 'Firefox', 'Jellyfin Media Player']);
    expect(screen.queryByRole('button', { name: 'Change' })).toBeNull();
    expect(calls).toEqual([]);
    // Each choice is a button: its click is the person's act main requires.
    for (const b of within(screen.getByRole('group', { name: 'Sound from' })).getAllByRole('button')) expect(b.getAttribute('type')).toBe('button');
    fireEvent.click(screen.getByRole('button', { name: 'Jellyfin Media Player' }));
    fireEvent.click(screen.getByRole('button', { name: 'All apps (except the call)' }));
    expect(calls).toEqual(['source app Jellyfin Media Player', 'source system']);
  });

  it('nothing is asked while busy', () => {
    const busy = sourceUi({ ...on, sources: 0, selection: 'no_match', apps: ['mpv', 'Firefox'] }, { busy: true });
    withSound(sharingState(), busy.sound);
    expect(screen.getByRole('button', { name: 'mpv' }).hasAttribute('disabled')).toBe(true);
    fireEvent.click(screen.getByRole('button', { name: 'mpv' }));
    expect(busy.calls).toEqual([]);
  });

  it('with more than one possible app says so, and offers the chooser', () => {
    const { sound } = sourceUi({ ...on, sources: 0, selection: 'ambiguous', apps: ['mpv', 'Firefox'] });
    withSound(sharingState(), sound);
    expect(screen.getByText(/more than one app could be this window's/)).toBeTruthy();
    expect(choices()).toEqual(['All apps (except the call)', 'mpv', 'Firefox']);
  });

  it('with nothing playing says "Sound: none yet" and offers only all apps', () => {
    const { sound } = sourceUi({ ...on, sources: 0, selection: 'no_match', apps: [] });
    withSound(sharingState(), sound);
    expect(screen.getByText(/^Sound: none yet\. An app that starts playing sound may be shared automatically\./)).toBeTruthy();
    expect(choices()).toEqual(['All apps (except the call)']);
  });

  it('all apps, the default, says so, with the chooser behind Change', () => {
    const { sound } = sourceUi({ ...on, sources: 3, selection: 'system', apps: ['Firefox'] });
    withSound(sharingState(), sound);
    expect(screen.getByText('Sound: all apps except the call')).toBeTruthy();
    expect(chooser()).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Change' }));
    expect(choices()).toEqual(['All apps (except the call)', 'Firefox']);
  });

  it('all apps with nothing eligible playing says "Sound: none yet" and still names the scope (#3184)', () => {
    const { sound } = sourceUi({ ...on, sources: 0, selection: 'system', apps: [] });
    withSound(sharingState(), sound);
    expect(screen.getByText('Sound: none yet. An app that starts playing sound is shared (all apps except the call).')).toBeTruthy();
    expect(chooser()).toBeNull();
  });

  it('an app name is text, never markup', () => {
    const { sound } = sourceUi({ ...on, sources: 0, selection: 'no_match', apps: ['<b>x</b>', 'y'] });
    const { container } = withSound(sharingState(), sound);
    expect(container.querySelector('b')).toBeNull();
    expect(screen.getByRole('button', { name: '<b>x</b>' })).toBeTruthy();
  });

  it('an older helper, an older desktop or a share not live shows none of it', () => {
    withSound(sharingState(), soundUi({ live: true, audio: { ...on, sources: 1 } }).sound);
    expect(chooser()).toBeNull();
    cleanup();
    withSound(sharingState(), soundUi({ live: true, audio: { ...on, sources: 0, selection: 'no_match', apps: ['Firefox', 'mpv'] } }).sound);
    expect(screen.getByText(/No sound is shared/)).toBeTruthy();
    expect(chooser()).toBeNull();
    cleanup();
    withSound(sharingState(), soundUi({ live: false, audio: { ...on, sources: 0, selection: 'no_match', apps: ['Firefox', 'mpv'] }, source: () => undefined }).sound);
    expect(chooser()).toBeNull();
  });
});
