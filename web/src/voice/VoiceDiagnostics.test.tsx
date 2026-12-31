import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import type { SetStateAction } from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { VoiceCallQualityResult } from '../platform/desktop/bridge';
import { helperWithoutQuality, noQualityYet, VoiceDiagnostics, type HelperCall } from './VoiceDiagnostics';
import { startDiagnostics, type StatsReport } from './stats';

const stateUpdates = vi.hoisted(() => vi.fn());
vi.mock('react', async (importOriginal) => {
  const real = await importOriginal<typeof import('react')>();
  return {
    ...real,
    useState: <T,>(initial?: T | (() => T)) => {
      const [value, setValue] = real.useState<T | undefined>(initial);
      if (initial !== undefined) return [value, setValue] as const;
      return [value, (next: SetStateAction<T | undefined>) => {
        stateUpdates(next);
        setValue(next);
      }] as const;
    },
  };
});

vi.mock('./stats', async (importOriginal) => {
  const real = await importOriginal<typeof import('./stats')>();
  return { ...real, startDiagnostics: vi.fn(real.startDiagnostics) };
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.mocked(startDiagnostics).mockReset();
  stateUpdates.mockClear();
});

it('shows watched resolution, fps, bitrate and packet loss on a phone', async () => {
  vi.useFakeTimers();
  vi.stubGlobal('matchMedia', () => ({ matches: true, addEventListener: vi.fn(), removeEventListener: vi.fn() }));
  const track = (kind: 'video' | 'audio', received: number, lost: number) => {
    const stat = { id: kind, type: 'inbound-rtp', kind, ssrc: 8 };
    return {
      getRTCStatsReport: vi.fn<() => Promise<StatsReport>>()
        .mockResolvedValueOnce(new Map([[kind, { ...stat, timestamp: 1000, packetsReceived: 1000, packetsLost: 10 }]]))
        .mockResolvedValue(new Map([[kind, { ...stat, timestamp: 3000, packetsReceived: 1000 + received, packetsLost: 10 + lost }]])),
    };
  };
  const participant = { principal: 8, name: 'Alice' };
  const audio = track('audio', 98, 2);
  const video = track('video', 95, 5);
  const first = { id: 'video', type: 'inbound-rtp', kind: 'video', ssrc: 8, timestamp: 1000, bytesReceived: 100_000, packetsReceived: 1000, packetsLost: 10, framesReceived: 140, framesRendered: 120, frameWidth: 1280, frameHeight: 720 };
  const next = { ...first, timestamp: 3000, bytesReceived: 3_100_000, packetsReceived: 1095, packetsLost: 15, framesReceived: 190, framesRendered: 160 };
  video.getRTCStatsReport.mockReset().mockResolvedValueOnce(new Map([['video', first]])).mockResolvedValue(new Map([['video', next]]));
  render(<VoiceDiagnostics client={{ diagnosticsSources: () => [
    { kind: 'audio', principal: participant.principal, track: audio },
    { kind: 'received', principal: participant.principal, track: video, video: undefined },
  ] }} participants={[participant]} watched={[participant]} sharing={false} />);

  fireEvent.click(screen.getByRole('button', { name: 'Voice diagnostics' }));
  const share = within(screen.getByRole('region', { name: 'Screen-share quality' })).getByRole('listitem');
  const call = within(screen.getByRole('region', { name: 'Call quality' })).getByRole('listitem');
  await act(async () => { await vi.advanceTimersByTimeAsync(0); });
  expect(share.textContent).toContain('Bitrate —');
  expect(share.textContent).toContain('Packet loss —');
  await act(async () => { await vi.advanceTimersByTimeAsync(2000); });
  expect(share.textContent).toContain('Received 25 fps');
  expect(share.textContent).toContain('Resolution 1280×720');
  expect(share.textContent).toContain('Bitrate 12 Mbps');
  expect(share.textContent).toContain('Packet loss 5%');
  expect(call.textContent).toContain('Packet loss 2%');
});

it.each([
  { place: 'desktop browser', phone: false, desktop: undefined },
  { place: 'desktop app on a narrow window', phone: true, desktop: true },
])('keeps bitrate and share packet loss out of the $place diagnostics', ({ phone, desktop }) => {
  vi.stubGlobal('matchMedia', () => ({ matches: phone, addEventListener: vi.fn(), removeEventListener: vi.fn() }));
  const participant = { principal: 8, name: 'Alice' };
  render(<VoiceDiagnostics client={undefined} watched={[participant]} sharing={false} desktop={desktop} />);
  fireEvent.click(screen.getByRole('button', { name: 'Voice diagnostics' }));
  const share = within(screen.getByRole('region', { name: 'Screen-share quality' })).getByRole('listitem');
  expect(share.textContent).toContain('Resolution —');
  expect(share.textContent).not.toContain('Bitrate');
  expect(share.textContent).not.toContain('Packet loss');
});

it.each(['sampler stops', 'callback already queued'] as const)('guards state when the readout unmounts with a pending read (%s)', async (scenario) => {
  vi.useFakeTimers();
  let resolve!: (report: StatsReport) => void;
  const promise = new Promise<StatsReport>((finish) => { resolve = finish; });
  const track = { getRTCStatsReport: vi.fn(() => promise) };
  const delivered = vi.fn();
  const stop = vi.fn();
  if (scenario === 'callback already queued') {
    // Model a late delivery even after cleanup, so the test can detect an
    // attempted state update that React would silently ignore after unmount.
    vi.mocked(startDiagnostics).mockImplementationOnce((_sources, publish) => {
      void track.getRTCStatsReport().then(() => {
        delivered();
        publish({ calls: new Map(), sent: undefined, received: new Map() });
      });
      return stop;
    });
  }
  const { unmount } = render(<VoiceDiagnostics client={{ diagnosticsSources: () => [{ kind: 'sent', track }] }} sharing watched={[]} />);
  fireEvent.click(screen.getByRole('button', { name: 'Voice diagnostics' }));
  expect(track.getRTCStatsReport).toHaveBeenCalledTimes(1);
  unmount();
  await act(async () => {
    resolve(new Map([['screen', { type: 'outbound-rtp', kind: 'video', frameWidth: 1280, frameHeight: 720 }]]));
    await vi.advanceTimersByTimeAsync(4000);
  });

  expect(track.getRTCStatsReport).toHaveBeenCalledTimes(1);
  if (scenario === 'callback already queued') {
    expect(stop).toHaveBeenCalledOnce();
    expect(delivered).toHaveBeenCalledOnce();
  }
  expect(stateUpdates).not.toHaveBeenCalled();
});

// The desktop app's call is its voice helper's (issue #2826).
describe('call quality in the desktop app', () => {
  const ada = { principal: 8, name: 'Ada' };
  const bo = { principal: 9, name: 'Bo' };
  const read = (...people: readonly { readonly principal: number; readonly lossPercent?: number; readonly jitterMs?: number; readonly rttMs?: number }[]): VoiceCallQualityResult => ({ ok: true, people });
  const rows = () => within(screen.getByRole('region', { name: 'Call quality' })).queryAllByRole('listitem').map((li) => li.textContent);
  const words = () => within(screen.getByRole('region', { name: 'Call quality' })).queryAllByText(/./u, { selector: 'p' }).map((p) => p.textContent);
  const toggle = () => { fireEvent.click(screen.getByRole('button', { name: 'Voice diagnostics' })); };
  const wait = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });

  function draw(answer: () => Promise<VoiceCallQualityResult>, participants = [ada, bo]) {
    vi.useFakeTimers();
    const callQuality = vi.fn(answer);
    const source: HelperCall['source'] = { callQuality };
    const panel = (over: Partial<HelperCall> = {}, who = participants) => (
      <VoiceDiagnostics desktop client={undefined} participants={who} helper={{ source, generation: 1, shown: true, ...over }} sharing={false} watched={[]} />
    );
    const ui = render(panel());
    return { callQuality, unmount: ui.unmount, again: (over?: Partial<HelperCall>, who?: typeof participants) => { ui.rerender(panel(over, who)); } };
  }

  it('is each other person on a line of the browser\'s, read every two seconds while open and not at all closed', async () => {
    let loss = 1.24;
    const { callQuality } = draw(() => Promise.resolve(read({ principal: 8, lossPercent: loss, jitterMs: 3.06, rttMs: 20 }, { principal: 9, jitterMs: 0 }, { principal: 77, lossPercent: 9 })));
    await wait(10_000);
    expect(callQuality).not.toHaveBeenCalled();
    toggle();
    expect(rows()).toEqual(['Ada · Packet loss — · Jitter — · Server RTT —', 'Bo · Packet loss — · Jitter — · Server RTT —']);
    await wait(0);
    expect(rows()).toEqual(['Ada · Packet loss 1.2% · Jitter 3.1 ms · Server RTT 20 ms', 'Bo · Packet loss — · Jitter 0 ms · Server RTT —']);
    expect(words()).toEqual([]);
    loss = 5;
    await wait(1999);
    expect(callQuality).toHaveBeenCalledTimes(1);
    await wait(1);
    expect(callQuality).toHaveBeenCalledTimes(2);
    expect(rows()[0]).toContain('Packet loss 5%');
    toggle();
    await wait(10_000);
    expect(callQuality).toHaveBeenCalledTimes(2);
  });

  it('says that there are no numbers yet beside the people, only once the helper answered', async () => {
    let answer = read({ principal: 8 });
    draw(() => Promise.resolve(answer));
    toggle();
    expect(words()).toEqual([]);
    await wait(0);
    expect(rows()).toHaveLength(2);
    expect(words()).toEqual([noQualityYet]);
    answer = read({ principal: 9, rttMs: 20 });
    await wait(2000);
    expect(words()).toEqual([]);
  });

  it('says when nobody else is there, as the browser does', async () => {
    draw(() => Promise.resolve(read()), []);
    toggle();
    await wait(0);
    expect(words()).toEqual(['No remote participants.']);
  });

  it('says when the helper has none, asks it no more, and asks the next helper', async () => {
    const { callQuality, again } = draw(() => Promise.resolve({ ok: false, error: 'unsupported' }));
    toggle();
    await wait(10_000);
    expect(words()).toEqual([helperWithoutQuality]);
    expect(rows()).toEqual([]);
    expect(callQuality).toHaveBeenCalledTimes(1);
    callQuality.mockImplementation(() => Promise.resolve(read({ principal: 8, rttMs: 20 })));
    again({ generation: 2 });
    expect(words()).toEqual([]);
    await wait(0);
    expect(callQuality).toHaveBeenCalledTimes(2);
    expect(rows()[0]).toContain('Server RTT 20 ms');
  });

  it('leaves no old numbers standing after a read that failed', async () => {
    const { callQuality } = draw(() => Promise.resolve(read({ principal: 8, rttMs: 20 })));
    toggle();
    await wait(0);
    expect(rows()[0]).toContain('Server RTT 20 ms');
    callQuality.mockResolvedValue({ ok: false, error: 'lost' });
    await wait(2000);
    expect(rows()[0]).toContain('Server RTT —');
    expect(words()).toEqual([noQualityYet]);
    expect(callQuality).toHaveBeenCalledTimes(2);
  });

  it('asks one question at a time, and hears no answer once it is hidden or gone', async () => {
    let answer: (r: VoiceCallQualityResult) => void = () => undefined;
    const { callQuality, again, unmount } = draw(() => new Promise((resolve) => { answer = resolve; }));
    toggle();
    await wait(6000);
    expect(callQuality).toHaveBeenCalledTimes(1);
    again({ shown: false });
    await act(async () => { answer(read({ principal: 8, rttMs: 20 })); await vi.advanceTimersByTimeAsync(6000); });
    expect(callQuality).toHaveBeenCalledTimes(1);
    expect(rows()[0]).toContain('Server RTT —');
    again();
    expect(callQuality).toHaveBeenCalledTimes(2);
    unmount();
    await wait(6000);
    expect(callQuality).toHaveBeenCalledTimes(2);
  });
});
