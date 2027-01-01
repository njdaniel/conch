import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import type { SetStateAction } from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { VoiceCallQualityResult } from '../platform/desktop/bridge';
import { VoiceSheet } from '../phone';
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
  render(<VoiceDiagnostics shown client={{ diagnosticsSources: () => [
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
  render(<VoiceDiagnostics shown client={undefined} watched={[participant]} sharing={false} desktop={desktop} />);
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
  const { unmount } = render(<VoiceDiagnostics shown client={{ diagnosticsSources: () => [{ kind: 'sent', track }] }} sharing watched={[]} />);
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
    const panel = ({ shown = true, generation = 1 }: { shown?: boolean; generation?: number } = {}) => (
      <VoiceDiagnostics desktop client={undefined} shown={shown} participants={participants} helper={{ source, generation }} sharing={false} watched={[]} />
    );
    const ui = render(panel());
    return { callQuality, unmount: ui.unmount, again: (over?: Parameters<typeof panel>[0]) => { ui.rerender(panel(over)); } };
  }

  it('is each other person on a line of the browser\'s, read every two seconds while open and not at all closed', async () => {
    let loss = 1.24;
    const { callQuality } = draw(() => Promise.resolve(read({ principal: 8, lossPercent: loss, jitterMs: 3.06, rttMs: 20 }, { principal: 9, jitterMs: 0 }, { principal: 77, lossPercent: 9 })));
    await wait(10_000);
    expect(callQuality).not.toHaveBeenCalled();
    toggle();
    expect(rows()).toEqual(['Ada · Packet loss — · Jitter — · Server RTT —', 'Bo · Packet loss — · Jitter — · Server RTT —']);
    await wait(0);
    // The first answer's loss is since the helper was last asked: not said.
    expect(rows()).toEqual(['Ada · Packet loss — · Jitter 3.1 ms · Server RTT 20 ms', 'Bo · Packet loss — · Jitter 0 ms · Server RTT —']);
    expect(words()).toEqual([]);
    await wait(1999);
    expect(callQuality).toHaveBeenCalledTimes(1);
    await wait(1);
    expect(callQuality).toHaveBeenCalledTimes(2);
    expect(rows()[0]).toContain('Packet loss 1.2%');
    loss = 5;
    await wait(2000);
    expect(rows()[0]).toContain('Packet loss 5%');
    toggle();
    await wait(10_000);
    expect(callQuality).toHaveBeenCalledTimes(3);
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

// Out of sight, nothing is measured in either app, and a loss is not counted
// over that time (issue #3776).
describe('out of sight', () => {
  let phone = false;
  let hidden = false;
  const show = (now: boolean) => {
    hidden = !now;
    act(() => { document.dispatchEvent(new Event('visibilitychange')); });
  };
  afterEach(() => {
    phone = false;
    hidden = false;
    Reflect.deleteProperty(document, 'visibilityState');
  });

  // Ada talks and shares in the browser, which receives a hundred packets a
  // second of each. In the desktop app the helper has the talk, and its answer
  // is over the time since it was last asked.
  function draw(desktop: boolean) {
    vi.useFakeTimers();
    vi.stubGlobal('matchMedia', () => ({ matches: phone, addEventListener: vi.fn(), removeEventListener: vi.fn() }));
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => (hidden ? 'hidden' : 'visible') });
    const begun = Date.now();
    let lost = 0;
    let asked: { at: number; lost: number } | undefined;
    const reads = vi.fn();
    const packets = () => (Date.now() - begun) / 10;
    const track = (kind: 'audio' | 'video') => ({
      getRTCStatsReport: () => {
        reads();
        return Promise.resolve(new Map([[kind, { id: kind, type: 'inbound-rtp', kind, ssrc: 8, timestamp: Date.now(), jitter: 0.003, frameWidth: 1280, frameHeight: 720, framesReceived: packets(), packetsReceived: packets() - lost, packetsLost: lost }]]));
      },
    });
    const callQuality = () => {
      reads();
      const before = asked;
      asked = { at: packets(), lost };
      const lossPercent = before === undefined ? undefined : (lost - before.lost) / (packets() - before.at) * 100;
      return Promise.resolve<VoiceCallQualityResult>({ ok: true, people: [{ principal: 8, jitterMs: 3, ...(lossPercent === undefined ? {} : { lossPercent }) }] });
    };
    const ada = { principal: 8, name: 'Ada' };
    const video = { kind: 'received', principal: 8, track: track('video'), video: undefined } as const;
    const audio = { kind: 'audio', principal: 8, track: track('audio') } as const;
    const client = { diagnosticsSources: () => (desktop ? [video] : [audio, video]) };
    const source = { callQuality };
    const panel = ({ shown = true, behind = false } = {}) => (
      <VoiceSheet.Provider value={{ report: () => undefined, blocked: false, behind }}>
        <VoiceDiagnostics client={client} shown={shown} participants={[ada]} sharing={false} watched={[ada]} {...(desktop ? { desktop, helper: { source, generation: 1 } } : {})} />
      </VoiceSheet.Provider>
    );
    const ui = render(panel());
    fireEvent.click(screen.getByRole('button', { name: 'Voice diagnostics' }));
    return { reads, lose: (n: number) => { lost += n; }, again: (over?: Parameters<typeof panel>[0]) => { ui.rerender(panel(over)); } };
  }
  const wait = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
  const line = (name: string) => within(screen.getByRole('region', { name })).getByRole('listitem').textContent;

  type Drawn = ReturnType<typeof draw>;
  const ways: readonly (readonly [string, boolean, (d: Drawn) => void, (d: Drawn) => void])[] = [
    ['the options are closed, or give way to the strip or another view', false, (d) => { d.again({ shown: false }); }, (d) => { d.again(); }],
    ['Settings covers them on a phone', true, (d) => { d.again({ behind: true }); }, (d) => { d.again(); }],
    ['the page is in another tab or a hidden window', false, () => { show(false); }, () => { show(true); }],
  ];
  const apps = [['the browser', false], ['the desktop app', true]] as const;

  it.each(apps.flatMap(([app, desktop]) => ways.map(([what, onPhone, go, back]) => [app, what, desktop, onPhone, go, back] as const)))('in %s nothing is read while %s', async (_app, _what, desktop, onPhone, go, back) => {
    phone = onPhone;
    const d = draw(desktop);
    await wait(2000);
    d.lose(10);
    await wait(2000);
    expect(line('Call quality')).toContain('Packet loss 5%');
    expect(line('Screen-share quality')).toContain('Received 100 fps');
    const before = d.reads.mock.calls.length;

    // For less time than the helper remembers, with half of everything lost.
    go(d);
    expect(line('Call quality')).toContain('Packet loss — · Jitter —');
    await wait(1500);
    d.lose(75);
    await wait(1500);
    expect(d.reads).toHaveBeenCalledTimes(before);

    back(d);
    await wait(0);
    expect(d.reads).toHaveBeenCalledTimes(before + 2);
    // At once what is so now, but no loss and no rate until two readings.
    expect(line('Call quality')).toContain('Packet loss — · Jitter 3 ms');
    expect(line('Screen-share quality')).toContain('Received — · Rendered — · Playback freezes — · Resolution 1280×720');
    d.lose(2);
    await wait(2000);
    expect(line('Call quality')).toContain('Packet loss 1%');
    expect(line('Screen-share quality')).toContain('Received 100 fps');
  });

  it('goes on beside Settings on a wide window, where the options stay in view', async () => {
    const d = draw(false);
    await wait(2000);
    const before = d.reads.mock.calls.length;
    d.again({ behind: true });
    await wait(2000);
    expect(d.reads).toHaveBeenCalledTimes(before + 2);
    expect(line('Call quality')).toContain('Packet loss 0%');
  });

  it('reads nothing when it is opened out of sight', async () => {
    hidden = true;
    const d = draw(true);
    await wait(6000);
    expect(d.reads).not.toHaveBeenCalled();
  });
});
