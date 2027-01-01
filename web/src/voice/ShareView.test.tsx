// The voice panel's share and watch controls, and the watch view, over the
// real voice client and a stub room (issue #444): watch only asks for no
// microphone, a share is watched with its own volume and mute, a phone's
// "tap to play sound" step, and the sharer's side says what is happening. No
// SDK, no network, no device.
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { useSyncExternalStore, type ReactNode } from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import * as api from '../api';
import type { ShareClaimResult, VoiceSessionResult } from '../api';
import { ModerationScope } from '../Moderation';
import type { WhoAmIResponseV1 } from '../schema/principal';
import { windowOf } from '../fakewindow';
import { Lobby } from '../Lobby';
import { platform } from '../platform';
import type { VoicePresenceV2 } from '../schema/voice';
import { initialChannels } from '../state/channels';
import type { Person } from '../useLiveChannel';
import { lineEvery, VoiceClient, type Room, type RoomEvents, type ShareSink } from './connection';
import { FakeClock, noCamera, settle } from './fakes';
import { resumeLimit, settleQuality, type Captured, type KeptScreen, type SettledQuality, type ShareFeatures, type ShareQuality, type ShareSample } from './share';
import { controlsIdleMs, ShareReadout, ShareView } from './ShareView';
import type { Snapshot, VoiceControl } from './useVoice';
import { VoicePanel } from './VoicePanel';
import { watchScreenCapture } from './sdk';

class StubRoom implements Room {
  events: RoomEvents | null = null;
  publish: boolean | null = null;
  calls: string[] = [];
  watching: boolean[] = [];
  sink: ShareSink | null = null;
  readonly streamSinks = new Map<number, ShareSink>();
  streamWatches: { readonly watched: number[]; readonly focused: number | null }[] = [];
  shareAudio = true;
  connect = (_url: string, _token: string, _room: string, publish: boolean, events: RoomEvents): Promise<void> => {
    this.publish = publish;
    this.events = events;
    return Promise.resolve();
  };
  setSending = (): Promise<void> => Promise.resolve();
  setDeafened = (): void => undefined;
  startAudio = (): Promise<void> => Promise.resolve();
  setVolume = (): void => undefined;
  level = (): number => 0;
  close = (): Promise<void> => Promise.resolve();
  publishMicrophone = (): Promise<void> => {
    this.calls.push('microphone');
    return Promise.resolve();
  };
  setWatches = (watched: ReadonlySet<number>, focused: number | null): void => {
    this.streamWatches.push({ watched: [...watched], focused });
    this.watching.push(watched.size > 0);
  };
  // The live previews asked for, each time (issue #2556), and their elements.
  previews: number[][] = [];
  readonly previewSinks = new Map<number, HTMLVideoElement>();
  setPreviews = (previewed: ReadonlySet<number>): void => {
    this.previews.push([...previewed]);
  };
  attachPreview = (principal: number, el: HTMLVideoElement | null): void => {
    if (el === null) this.previewSinks.delete(principal);
    else this.previewSinks.set(principal, el);
  };
  attachStream = (principal: number, sink: ShareSink | null): void => {
    this.sink = sink;
    if (sink === null) this.streamSinks.delete(principal);
    else this.streamSinks.set(principal, sink);
  };
  pickScreen = (): Promise<Captured> => {
    this.calls.push('pick');
    return Promise.resolve({ audio: this.shareAudio });
  };
  qualities: ShareQuality[] = [];
  sample: ShareSample | null = null;
  // The size of the screen captured, for Auto to settle against.
  capture: { width: number; height: number } = { width: 1920, height: 1080 };
  settled = (quality: ShareQuality): SettledQuality => settleQuality(quality, this.capture);
  setShareQuality = (quality: ShareQuality): Promise<void> => {
    this.qualities.push(quality);
    return Promise.resolve();
  };
  readShareStats = (): Promise<ShareSample | null> => Promise.resolve(this.sample);
  publishScreen = (): Promise<void> => {
    this.calls.push('publish');
    return Promise.resolve();
  };
  stopScreen = (): Promise<void> => { this.calls.push('stop'); return Promise.resolve(); };
  keepScreen = (): KeptScreen | null => ({ audio: true, live: () => true, onEnded: null, stop: () => undefined });
  adoptScreen = (): void => undefined;
  setMicrophone = (): void => undefined;
  switchMicrophone = (): Promise<void> => Promise.resolve();
  microphones = (): Promise<null> => Promise.resolve(null);
  microphoneInUse = (): null => null;
  setProcessing = (): void => undefined;
  microphoneProcessing = (): null => null;
  switchOutput = (): Promise<void> => Promise.resolve();
  outputs = (): Promise<never[]> => Promise.resolve([]);
  private readonly camera = noCamera();
  captureCamera = this.camera.captureCamera;
  awaitCameraGrant = this.camera.awaitCameraGrant;
  publishCamera = this.camera.publishCamera;
  stopCamera = this.camera.stopCamera;
  keepCamera = this.camera.keepCamera;
  adoptCamera = this.camera.adoptCamera;
  cameraTrack = this.camera.cameraTrack;
  cameraInUse = this.camera.cameraInUse;
  cameras = this.camera.cameras;
  switchCamera = this.camera.switchCamera;
  attachSelf = this.camera.attachSelf;
  attachShareSelf = (): void => undefined;
  shareSurface = (): null => null;
  setViewing = this.camera.setViewing;
  setShown = this.camera.setShown;
  setCameras = this.camera.setCameras;
  attachCamera = this.camera.attachCamera;
}

const session: VoiceSessionResult = {
  ok: true,
  value: {
    livekit_url: 'wss://lk.example',
    identity: 'p7',
    rooms: [{ room: 'r', token: 't', can_publish: true, expires_at: '2026-10-16T00:00:15.000Z' }],
  },
};
const granted: ShareClaimResult = { ok: true, value: { principal_id: 7, started_at: '2026-10-16T00:00:00.000Z', audio: true } };
const busy: ShareClaimResult = { ok: false, failure: 'invalid', status: 409, code: 'voice_share_full' };

const presence = (sharing: number | null, audio = false, cameras: readonly number[] = []): VoicePresenceV2 => ({
  schema: 'conch.voice_presence.v2',
  channel_id: 1,
  configured: true,
  available: true,
  rooms: [
    {
      participants: [7, 8, 9].map((id) => ({
        principal_id: id,
        can_publish: true,
        transmitting: false,
        joined_at: '2026-10-16T00:00:00.000Z',
        ...(id === sharing ? { sharing: true, share_started_at: '2026-10-16T00:00:00.000Z', ...(audio ? { sharing_audio: true } : {}) } : {}),
        ...(cameras.includes(id) ? { camera: true } : {}),
      })),
    },
  ],
});

const people: ReadonlyMap<number, Person> = new Map([
  [7, { name: 'ada', kind: 'human' }],
  [8, { name: 'bea', kind: 'human' }],
  [9, { name: 'carol', kind: 'human' }],
]);

const chrome: ShareFeatures = { canShare: true, chromium: true, platform: 'linux' };

// wrap puts the panel where the page puts it, for a test of the layout.
function setup(claims: ShareClaimResult[] = [], features: ShareFeatures = chrome, wrap?: (panel: ReactNode) => ReactNode, viewed = 'general', channels: readonly { id: number; name: string; created_at: string; manages?: boolean }[] = []) {
  const rooms: StubRoom[] = [];
  const clock = new FakeClock();
  const client = new VoiceClient({
    clock,
    mode: { get: () => 'ptt', set: () => undefined },
    random: () => 0.5,
    createSession: () => Promise.resolve(session),
    report: () => Promise.resolve('ok'),
    newRoom: () => {
      const r = new StubRoom();
      rooms.push(r);
      return r;
    },
    claimShare: () => Promise.resolve(claims.shift() ?? granted),
    stopShare: () => Promise.resolve(),
  });
  const joins: string[] = [];
  let snapshot: Snapshot = { kind: 'presence', presence: presence(null) };
  function Panel() {
    const state = useSyncExternalStore(client.subscribe, client.snapshot);
    const control: VoiceControl = {
      state,
      snapshot,
      shown: 'general',
      talkKey: 'Backquote',
      capturing: false,
      secure: true,
      features,
      client,
      setVolume: () => undefined,
      setMuted: () => undefined,
      volumesNote: null,
      setTalkKey: () => undefined,
      setReleaseDelay: () => undefined,
      capture: () => undefined,
      join: () => {
        joins.push('join');
        client.join('general');
      },
      watchOnly: () => {
        joins.push('watch only');
        client.join('general', { watchOnly: true });
      },
      leave: () => {
        void client.leave();
      },
    };
    return <VoicePanel voice={control} viewer={7} people={people} viewed={viewed} channels={channels} onOpen={() => undefined} />;
  }
  const tree = () => (wrap === undefined ? <Panel /> : wrap(<Panel />));
  const view = render(tree());
  // A presence document from the socket: the panel shows it, the client reads it.
  const seen = (p: VoicePresenceV2) => {
    snapshot = { kind: 'presence', presence: p };
    act(() => {
      client.presence(p, p.schema);
    });
    view.rerender(tree());
  };
  return { client, clock, rooms, joins, seen, view };
}

vi.mock('../api', async (original) => ({ ...await original<typeof import('../api')>(), moderate: vi.fn() }));

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const voice = () => screen.getByRole('region', { name: 'Voice' });

// bea (8) and carol (9) both sharing with sound, carol's started later.
function twoSharing(): VoicePresenceV2 {
  const both = presence(8, true);
  const room = both.rooms[0];
  if (room === undefined) throw new Error('no room');
  room.participants.push({ principal_id: 9, can_publish: true, transmitting: false, joined_at: '2026-10-16T00:00:00.000Z', sharing: true, sharing_audio: true, share_started_at: '2026-10-16T00:01:00.000Z' });
  return both;
}

// The watched stream of the person named.
function streamView(name: string): HTMLElement {
  const view = screen.getAllByRole('region', { name: 'Shared screen' }).find((v) => v.textContent.includes(`${name} · LIVE`));
  if (view === undefined) throw new Error(`${name}'s stream is not playing`);
  return view;
}

describe('watch only', () => {
  it('joins without the microphone, and asks for it only when the person chooses to talk', async () => {
    const t = setup();
    fireEvent.click(within(voice()).getByRole('button', { name: 'Watch only in #general' }));
    await act(settle);
    expect(t.joins).toEqual(['watch only']);
    expect(t.rooms[0]?.publish).toBe(false);
    expect(await within(voice()).findByText(/Watch only: your microphone is off/)).toBeTruthy();
    expect(within(voice()).getByRole('button', { name: 'Hold to talk' }).hasAttribute('disabled')).toBe(true);
    expect(t.rooms[0]?.calls).toEqual([]);
    fireEvent.click(within(voice()).getByRole('button', { name: 'Use microphone' }));
    await act(settle);
    expect(t.rooms[0]?.calls).toEqual(['microphone']);
    expect(within(voice()).getByRole('button', { name: 'Hold to talk' }).hasAttribute('disabled')).toBe(false);
  });

  it('is offered beside Join voice, and says a share can be watched from it', async () => {
    const t = setup();
    t.seen(presence(8));
    expect(within(voice()).getByRole('button', { name: 'Join voice in #general' })).toBeTruthy();
    expect(await within(voice()).findByText('bea is sharing a screen. Join, or watch only, to see it.')).toBeTruthy();
  });
});

// Live stream previews (issue #2556, voice-multi-share.md §7.6), over the
// real client: each unwatched stream's tile previews its picture alone, at
// most maxPreviews at once, and Watch stream puts the stream on the stage.
describe('live previews', () => {
  // Sharers from 8 on, each started a minute after the one before.
  function sharing(count: number): VoicePresenceV2 {
    const p = presence(null);
    const room = p.rooms[0];
    if (room === undefined) throw new Error('no room');
    for (let i = 0; i < count; i++) {
      const id = 8 + i;
      const at = `2026-10-16T00:0${String(i)}:00.000Z`;
      const existing = room.participants.find((x) => x.principal_id === id);
      if (existing !== undefined) Object.assign(existing, { sharing: true, share_started_at: at });
      else room.participants.push({ principal_id: id, can_publish: true, transmitting: false, joined_at: '2026-10-16T00:00:00.000Z', sharing: true, share_started_at: at });
    }
    return p;
  }
  async function joined(p: VoicePresenceV2) {
    const t = setup();
    t.client.join('general', { watchOnly: true });
    await act(settle);
    t.seen(p);
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    return { ...t, room };
  }
  const tile = (name: string) => screen.getByRole('region', { name: `${name}'s stream` });

  it('previews two sharers, each a muted picture with no audio element, and Watch stream switches the stage to one while the other previews on', async () => {
    const t = await joined(twoSharing());
    expect(t.room.previews.at(-1)).toEqual([8, 9]);
    for (const name of ['bea', 'carol']) {
      const video = within(tile(name)).getByLabelText<HTMLVideoElement>(`Preview of ${name}'s screen`);
      expect(video.muted).toBe(true);
      expect(tile(name).querySelector('audio')).toBeNull();
    }
    expect(t.room.previewSinks.get(8)).toBe(within(tile('bea')).getByLabelText(`Preview of bea's screen`));
    fireEvent.click(within(tile('carol')).getByRole('button', { name: 'Watch stream' }));
    // Watched and focused: the stage is carol's, her tile marked as watched,
    // and bea's preview runs on; carol's preview gave way to her player.
    expect(t.client.snapshot().watched).toEqual(new Set([9]));
    expect(t.client.snapshot().focusedShare).toBe(9);
    expect(t.room.streamWatches.at(-1)).toEqual({ watched: [9], focused: 9 });
    expect(t.room.previews.at(-1)).toEqual([8]);
    const call = screen.getByRole('region', { name: 'Video call' });
    expect(within(call).getByText("Watching carol's screen")).toBeTruthy();
    expect(streamView('carol').closest('li')?.className).toBe('call-share main');
    expect(within(streamView('carol')).getByText('Watching')).toBeTruthy();
    expect(within(tile('bea')).getByLabelText(`Preview of bea's screen`)).toBeTruthy();
    // Watch stream on the other: the stage switches; the first stays watched.
    fireEvent.click(within(tile('bea')).getByRole('button', { name: 'Watch stream' }));
    expect(t.client.snapshot().focusedShare).toBe(8);
    expect(t.room.previews.at(-1)).toEqual([]);
    expect(streamView('bea').closest('li')?.className).toBe('call-share main');
    expect(streamView('carol').closest('li')?.className).toBe('call-share in-strip');
  });

  it('watches a stream alone on the stage without focusing it: it already fills the call view', async () => {
    const t = await joined(presence(8, true));
    fireEvent.click(within(tile('bea')).getByRole('button', { name: 'Watch stream' }));
    expect(t.client.snapshot().watched).toEqual(new Set([8]));
    expect(t.client.snapshot().focusedShare).toBeNull();
    expect(streamView('bea').closest('li')?.className).toBe('call-share');
    expect(screen.queryByRole('button', { name: 'Back to grid' })).toBeNull();
  });

  it('runs at most maxPreviews, the earliest streams first; the rest are still cards with Watch stream', async () => {
    const t = await joined(sharing(6));
    expect(t.room.previews.at(-1)).toEqual([8, 9, 10, 11]);
    expect(screen.getAllByLabelText(/^Preview of /)).toHaveLength(4);
    for (const name of ['Member 12', 'Member 13']) {
      const card = screen.getAllByRole('region').find((r) => r.getAttribute('aria-label')?.endsWith("'s stream") === true && r.textContent.includes(name));
      if (card === undefined) throw new Error(`no tile for ${name}`);
      expect(card.querySelector('video')).toBeNull();
      expect(within(card).getByRole('button', { name: 'Watch stream' })).toBeTruthy();
    }
    // The client itself refuses a fifth.
    expect(t.client.previewStream(12, true)).toBe(false);
    expect(t.client.previewStream(7, true)).toBe(false);
  });

  it('gives a stream without a preview layer the still card, and its place to the next', async () => {
    const t = await joined(sharing(5));
    expect(t.room.previews.at(-1)).toEqual([8, 9, 10, 11]);
    act(() => { t.room.events?.onPreviewUnavailable?.(9, true); });
    expect(tile('carol').querySelector('video')).toBeNull();
    expect(t.room.previews.at(-1)).toEqual([8, 10, 11, 12]);
  });

  // Review of #2556: a new room judges every share afresh, so the last
  // room's word that a share had no preview layer is not kept.
  it('forgets which shares had no preview layer when the room is replaced', async () => {
    const t = await joined(sharing(5));
    act(() => { t.room.events?.onPreviewUnavailable?.(9, true); });
    expect(t.room.previews.at(-1)).toEqual([8, 10, 11, 12]);
    act(() => { t.room.events?.onDisconnected('room_deleted'); });
    await act(settle);
    act(() => { t.clock.advance(60_000); });
    await act(settle);
    const next = t.rooms[1];
    if (next === undefined) throw new Error('no second room');
    expect(t.client.snapshot().previewUnavailable).toEqual(new Set());
    // Back on the panel's plan: the first four, 9 among them again.
    expect([...(next.previews.at(-1) ?? [])].sort((x, y) => x - y)).toEqual([8, 9, 10, 11]);
  });

  it('stops every preview while the page is hidden', async () => {
    let hidden = false;
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => (hidden ? 'hidden' : 'visible') });
    try {
      const t = await joined(twoSharing());
      expect(t.room.previews.at(-1)).toEqual([8, 9]);
      hidden = true;
      act(() => { document.dispatchEvent(new Event('visibilitychange')); });
      expect(t.room.previews.at(-1)).toEqual([]);
      hidden = false;
      act(() => { document.dispatchEvent(new Event('visibilitychange')); });
      expect(t.room.previews.at(-1)).toEqual([8, 9]);
    } finally {
      Reflect.deleteProperty(document, 'visibilityState');
    }
  });

  it('runs none under a data saver', async () => {
    vi.stubGlobal('navigator', Object.assign(Object.create(navigator) as Navigator, { connection: Object.assign(new EventTarget(), { saveData: true }) }));
    const t = await joined(twoSharing());
    expect(t.room.previews.flat()).toEqual([]);
    expect(screen.queryAllByLabelText(/^Preview of /)).toHaveLength(0);
    expect(within(tile('bea')).getByRole('button', { name: 'Watch stream' })).toBeTruthy();
  });

  // Review of #2556: the preview's subscription is kept on Watch, so its
  // picture arrives no second time; a share without sound tells nothing more.
  it('shows the picture of a silent stream watched from its preview at once, not a wait for it', async () => {
    const t = await joined(presence(8, false));
    act(() => { t.room.events?.onStreamTracks(8, { video: true, audio: false }); });
    fireEvent.click(within(tile('bea')).getByRole('button', { name: 'Watch stream' }));
    expect(t.client.snapshot().streamTracks.get(8)).toEqual({ video: true, audio: false });
    expect(within(streamView('bea')).queryByText('Waiting for the picture')).toBeNull();
  });

  it('waits for the picture of a stream watched before its preview had one', async () => {
    const t = await joined(presence(8, false));
    fireEvent.click(within(tile('bea')).getByRole('button', { name: 'Watch stream' }));
    expect(t.client.snapshot().streamTracks.has(8)).toBe(false);
    expect(within(streamView('bea')).getByText('Waiting for the picture')).toBeTruthy();
  });

  // A phone watching a stream previews nothing, on the stage or back on the
  // grid: Back to grid ends the focus, not the watch.
  it('on a phone, previews nothing while a stream is watched, Back to grid included', async () => {
    windowOf(true);
    const t = await joined(twoSharing());
    expect(t.room.previews.at(-1)).toEqual([8, 9]);
    fireEvent.click(within(tile('carol')).getByRole('button', { name: 'Watch stream' }));
    expect(t.client.snapshot().focusedShare).toBe(9);
    expect(t.room.previews.at(-1)).toEqual([]);
    fireEvent.click(screen.getByRole('button', { name: 'Back to grid' }));
    expect(t.client.snapshot().focusedShare).toBeNull();
    expect(t.client.snapshot().watched).toEqual(new Set([9]));
    expect(t.room.previews.at(-1)).toEqual([]);
    expect(screen.queryAllByLabelText(/^Preview of /)).toHaveLength(0);
  });

  it("says a preview's picture has arrived, and forgets it when the preview stops", async () => {
    const t = await joined(twoSharing());
    expect(within(tile('bea')).getByText('Starting preview')).toBeTruthy();
    act(() => { t.room.events?.onStreamTracks(8, { video: true, audio: false }); });
    expect(t.client.snapshot().previewPictures).toEqual(new Set([8]));
    expect(within(tile('bea')).queryByText('Starting preview')).toBeNull();
    act(() => { t.client.previewStream(8, false); });
    expect(t.client.snapshot().previewPictures).toEqual(new Set());
  });
});

describe('watching', () => {
  async function watching(t = setup(), audio = true) {
    t.client.join('general', { watchOnly: true });
    await act(settle);
    t.seen(presence(8, audio));
    fireEvent.click(await within(voice()).findByRole('button', { name: 'Watch stream' }));
    return t;
  }

  it('separates the phone identity and details without leading or trailing separators', () => {
    windowOf(true);
    const t = setup();
    const draw = (reconnecting: boolean) => <ShareView client={t.client} state={t.client.snapshot()} principal={8} name="Christopher Walker" audio reconnecting={reconnecting} watching />;
    const view = render(draw(false));
    const player = screen.getByRole('region', { name: 'Shared screen' });
    expect(player.classList.contains('watched-share')).toBe(true);
    expect(player.querySelector('.share-identity .live-name')?.textContent).toBe('Christopher Walker · LIVE');
    expect(player.querySelector('.watching-badge')?.textContent).toBe('Watching');
    // A viewer is told what arrives, never what the sharer asked for (#3127).
    expect(player.textContent).not.toContain('Requested');
    expect(player.querySelector('.share-declared-quality')).toBeNull();
    expect(player.querySelector('.share-sound')?.textContent).toBe('with sound');
    expect(player.querySelector('.share-readout')).toBeNull();

    view.rerender(draw(true));
    expect(player.querySelector('.share-publisher')?.textContent).toBe('Christopher Walker');
    expect(player.querySelector('.share-reconnecting')?.textContent).toBe(' · Reconnecting');
    expect(player.querySelector('.live-name')).toBeNull();
    expect(player.querySelector('.watching-badge')).toBeNull();
  });

  describe('picture-in-picture', () => {
    let current: Element | null = null;
    let exit: ReturnType<typeof vi.fn>;
    const enable = () => {
      Object.defineProperty(document, 'pictureInPictureEnabled', { configurable: true, value: true });
      Object.defineProperty(document, 'pictureInPictureElement', { configurable: true, get: () => current });
      Object.defineProperty(HTMLVideoElement.prototype, 'requestPictureInPicture', { configurable: true, value: vi.fn(function (this: HTMLVideoElement) {
        current = document.querySelector('video');
        this.dispatchEvent(new Event('enterpictureinpicture'));
        return Promise.resolve({});
      }) });
      exit = vi.fn(() => {
        const old = current;
        current = null;
        old?.dispatchEvent(new Event('leavepictureinpicture'));
        return Promise.resolve();
      });
      Object.defineProperty(document, 'exitPictureInPicture', { configurable: true, value: exit });
    };
    afterEach(() => {
      cleanup();
      current = null;
      Reflect.deleteProperty(document, 'pictureInPictureEnabled');
      Reflect.deleteProperty(document, 'pictureInPictureElement');
      Reflect.deleteProperty(document, 'exitPictureInPicture');
      Reflect.deleteProperty(HTMLVideoElement.prototype, 'requestPictureInPicture');
    });

    it('hides Pop out without the API or when disabled', async () => {
      await watching();
      expect(screen.queryByRole('button', { name: 'Pop out' })).toBeNull();
      cleanup();
      enable();
      Reflect.deleteProperty(HTMLVideoElement.prototype, 'requestPictureInPicture');
      await watching();
      expect(screen.queryByRole('button', { name: 'Pop out' })).toBeNull();
      cleanup();
      enable();
      Object.defineProperty(document, 'pictureInPictureEnabled', { configurable: true, value: false });
      await watching();
      expect(screen.queryByRole('button', { name: 'Pop out' })).toBeNull();
    });

    it('follows browser enter and leave, keeping the same video, sound and destination', async () => {
      enable();
      const t = await watching();
      const sink = t.rooms[0]?.sink;
      const before = t.client.snapshot();
      fireEvent.change(screen.getByLabelText('Share volume'), { target: { value: '0.3' } });
      fireEvent.click(screen.getByRole('button', { name: 'Mute share' }));
      const button = screen.getByRole('button', { name: 'Pop out', pressed: false });
      button.focus();
      expect(document.activeElement).toBe(button);
      fireEvent.click(button);
      await act(settle);
      expect(current).toBe(sink?.video);
      expect(screen.getByRole('button', { name: 'Return to stage', pressed: true })).toBeTruthy();
      expect(sink?.audio.volume).toBeCloseTo(0.3);
      expect(sink?.audio.muted).toBe(true);
      expect(sink?.video.muted).toBe(true);
      expect(t.client.snapshot().channel).toBe(before.channel);
      expect(t.rooms[0]?.calls).toEqual([]);
      await act(async () => { await document.exitPictureInPicture(); });
      expect(screen.getByRole('button', { name: 'Pop out', pressed: false })).toBeTruthy();
      expect(t.rooms[0]?.sink).toBe(sink);
    });

    it.each(['stop watching', 'share ends', 'leave voice'] as const)('closes when %s', async (action) => {
      enable();
      const t = await watching();
      fireEvent.click(screen.getByRole('button', { name: 'Pop out' }));
      await act(settle);
      expect(current).not.toBeNull();
      if (action === 'stop watching') fireEvent.click(screen.getByRole('button', { name: 'Stop watching' }));
      else if (action === 'share ends') t.seen(presence(null));
      else await act(async () => { await t.client.leave(); });
      await act(settle);
      expect(exit).toHaveBeenCalledOnce();
      expect(current).toBeNull();
    });

    // A renewed room (#1947 holds the watch): presence lists nobody, then
    // LiveKit deletes the room, then the share resumes in the next one. The
    // browser enters PiP only from a tap, so the view, and its video element,
    // stay through the wait and the next room plays into that same element.
    const renewed = { ...presence(null), rooms: [{ participants: [] }] };
    it('stays open through a renewal: empty presence, room deleted, the share resumed, in the same element', async () => {
      enable();
      const t = await watching();
      act(() => { t.rooms[0]?.events?.onStreamTracks(8, { video: true, audio: true }); });
      fireEvent.click(screen.getByRole('button', { name: 'Pop out' }));
      await act(settle);
      const video = t.rooms[0]?.streamSinks.get(8)?.video;
      expect(video).toBeDefined();
      expect(current).toBe(video);
      t.seen(renewed);
      const reconnecting = screen.getByRole('region', { name: 'Shared screen' });
      expect(reconnecting.textContent).toContain('bea · Reconnecting');
      expect(within(reconnecting).queryByText('LIVE')).toBeNull();
      expect(document.querySelector('video')).toBe(video);
      act(() => { t.rooms[0]?.events?.onDisconnected('room_deleted'); });
      await act(settle);
      expect(t.rooms).toHaveLength(2);
      expect(t.rooms[1]?.streamSinks.get(8)?.video).toBe(video);
      expect(screen.getByText('Waiting for the stream to come back')).toBeTruthy();
      expect(document.querySelector('video')).toBe(video);
      t.seen(presence(8, true));
      act(() => { t.rooms[1]?.events?.onStreamTracks(8, { video: true, audio: true }); });
      await act(settle);
      expect(streamView('bea')).toBeTruthy();
      expect(document.querySelector('video')).toBe(video);
      expect(t.rooms[1]?.streamSinks.get(8)?.video).toBe(video);
      expect(exit).not.toHaveBeenCalled();
      expect(current).toBe(video);
      expect(screen.getByRole('button', { name: 'Return to stage', pressed: true })).toBeTruthy();
    });

    it.each(['the wait runs out', 'stop watching'] as const)('closes when a renewal was waited for and %s', async (end) => {
      enable();
      const t = await watching();
      fireEvent.click(screen.getByRole('button', { name: 'Pop out' }));
      await act(settle);
      t.seen(renewed);
      act(() => { t.rooms[0]?.events?.onDisconnected('room_deleted'); });
      await act(settle);
      expect(exit).not.toHaveBeenCalled();
      if (end === 'stop watching') fireEvent.click(screen.getByRole('button', { name: 'Stop watching' }));
      else act(() => { t.clock.advance(resumeLimit); });
      await act(settle);
      expect(exit).toHaveBeenCalledOnce();
      expect(current).toBeNull();
      expect(screen.queryByRole('region', { name: 'Shared screen' })).toBeNull();
    });

    it('closes a request that finishes after Stop watching removed its tile', async () => {
      enable();
      const t = await watching();
      const video = t.rooms[0]?.sink?.video;
      if (video === undefined) throw new Error('no video');
      let finish = () => { /* Replaced when the request starts. */ };
      Object.defineProperty(HTMLVideoElement.prototype, 'requestPictureInPicture', { configurable: true, value: () => new Promise((resolve) => {
        finish = () => {
          current = video;
          video.dispatchEvent(new Event('enterpictureinpicture'));
          resolve({});
        };
      }) });
      fireEvent.click(screen.getByRole('button', { name: 'Pop out' }));
      fireEvent.click(screen.getByRole('button', { name: 'Stop watching' }));
      await act(async () => { finish(); await settle(); });
      expect(exit).toHaveBeenCalledOnce();
      expect(current).toBeNull();
    });

    // On the picture's corner, so the controls row keeps one line on a
    // phone; in compact the thumbnail is too small, and the row (which
    // scrolls, not wraps) carries it.
    it('puts Pop out on the picture, or in the compact row', () => {
      enable();
      const t = setup();
      const { rerender } = render(<ShareView client={t.client} state={t.client.snapshot()} principal={8} name="bea" audio={false} />);
      const pop = () => screen.getByRole('button', { name: 'Pop out' });
      expect(pop().closest('.share-frame')).not.toBeNull();
      expect(pop().closest('.share-controls')).toBeNull();
      rerender(<ShareView client={t.client} state={t.client.snapshot()} principal={8} name="bea" audio={false} compact onToggleLayout={vi.fn()} />);
      expect(pop().closest('.share-controls')).not.toBeNull();
      expect(pop().closest('.share-frame')).toBeNull();
    });

    it('reports a refused request without a false active state', async () => {
      enable();
      await watching();
      Object.defineProperty(HTMLVideoElement.prototype, 'requestPictureInPicture', { configurable: true, value: vi.fn().mockRejectedValue(new Error('refused')) });
      fireEvent.click(screen.getByRole('button', { name: 'Pop out' }));
      await act(settle);
      expect(screen.getByRole('button', { name: 'Pop out', pressed: false })).toBeTruthy();
      expect(screen.getByText(/Picture-in-picture could not open/)).toBeTruthy();
    });
  });

  it('subscribes on Watch and plays into an inline video and an unmuted audio element of its own', async () => {
    const t = await watching();
    const view = await screen.findByRole('region', { name: 'Shared screen' });
    expect(view.textContent).toContain('bea · LIVE');
    expect(t.rooms[0]?.watching.at(-1)).toBe(true);
    const sink = t.rooms[0]?.sink;
    expect(sink?.video.playsInline).toBe(true);
    expect(sink?.video.muted).toBe(true);
    expect(sink?.audio.tagName).toBe('AUDIO');
    expect(sink?.audio.muted).toBe(false);
    expect(within(view).getByRole('button', { name: 'Mute share', pressed: false })).toBeTruthy();
    expect(within(view).getByText('Waiting for the picture')).toBeTruthy();
    // No picture is on its way while the line is known to be down (#3825).
    const way = { now: 'down' as 'up' | 'down' };
    Object.assign(t.rooms[0] ?? {}, { path: () => way.now });
    act(() => { t.clock.advance(lineEvery); });
    expect(within(view).queryByText('Waiting for the picture')).toBeNull();
    expect(within(view).getByText('Waiting for the stream to come back')).toBeTruthy();
    way.now = 'up';
    act(() => { t.clock.advance(lineEvery); });
    expect(within(view).getByText('Waiting for the picture')).toBeTruthy();
    act(() => {
      t.rooms[0]?.events?.onStreamTracks(8, { video: true, audio: false });
    });
    expect(within(view).queryByText('Waiting for the picture')).toBeNull();
  });

  it("watching a second stream and stopping it leaves the first one's picture as it was", async () => {
    const t = await watching();
    t.seen(twoSharing());
    act(() => {
      t.rooms[0]?.events?.onStreamTracks(8, { video: true, audio: true });
    });
    fireEvent.click(within(screen.getByRole('region', { name: "carol's stream" })).getByRole('button', { name: 'Watch stream' }));
    act(() => {
      t.rooms[0]?.events?.onStreamTracks(9, { video: false, audio: false });
    });
    const carol = streamView('carol');
    expect(within(carol).getByText('Waiting for the picture')).toBeTruthy();
    fireEvent.click(within(carol).getByRole('button', { name: 'Stop watching' }));
    act(() => {
      t.rooms[0]?.events?.onStreamTracks(9, { video: false, audio: false });
    });
    expect(screen.getAllByRole('region', { name: 'Shared screen' })).toHaveLength(1);
    expect(within(streamView('bea')).queryByText('Waiting for the picture')).toBeNull();
  });

  // The SDK's startAudio (the tap) unmutes every element it plays, the share's
  // sound included, and then the playback event comes.
  it('keeps a muted share muted after the tap that starts playback', async () => {
    const t = await watching();
    const view = await screen.findByRole('region', { name: 'Shared screen' });
    const audio = t.rooms[0]?.streamSinks.get(8)?.audio;
    if (audio === undefined) throw new Error('no sink');
    act(() => {
      t.rooms[0]?.events?.onPlayback(false);
    });
    fireEvent.click(within(view).getByRole('button', { name: 'Mute share' }));
    expect(audio.muted).toBe(true);
    audio.muted = false;
    act(() => {
      t.rooms[0]?.events?.onPlayback(true);
    });
    expect(audio.muted).toBe(true);
  });

  it("keeps the tile's mute and volume when the SDK attaches its sound again, which unmutes the element", async () => {
    const t = await watching();
    const view = await screen.findByRole('region', { name: 'Shared screen' });
    const audio = t.rooms[0]?.streamSinks.get(8)?.audio;
    if (audio === undefined) throw new Error('no sink');
    fireEvent.change(within(view).getByLabelText('Share volume'), { target: { value: '0.3' } });
    fireEvent.click(within(view).getByRole('button', { name: 'Mute share' }));
    // What livekit's attachToElement does to an element given a track with
    // sound: unmuted. Then the track is told as arrived.
    audio.muted = false;
    audio.volume = 1;
    act(() => {
      t.rooms[0]?.events?.onStreamTracks(8, { video: true, audio: true });
    });
    expect(audio.muted).toBe(true);
    expect(audio.volume).toBeCloseTo(0.3);
    // And again on a new arrival with the tile unmuted: the volume holds.
    fireEvent.click(within(view).getByRole('button', { name: 'Unmute share' }));
    audio.volume = 1;
    act(() => {
      t.rooms[0]?.events?.onStreamTracks(8, { video: false, audio: true });
    });
    expect(audio.muted).toBe(false);
    expect(audio.volume).toBeCloseTo(0.3);
  });

  it('keeps the viewer volume when another share starts and when watching again', async () => {
    const t = await watching();
    const view = await screen.findByRole('region', { name: 'Shared screen' });
    fireEvent.change(within(view).getByLabelText('Share volume'), { target: { value: '0.35' } });
    t.seen(twoSharing());
    const still = streamView('bea');
    expect(still).toBe(view);
    expect(t.rooms[0]?.streamSinks.get(8)?.audio.muted).toBe(false);
    expect(t.rooms[0]?.streamSinks.get(8)?.audio.volume).toBeCloseTo(0.35);
    fireEvent.click(within(still).getByRole('button', { name: 'Stop watching' }));
    fireEvent.click(within(screen.getByRole('region', { name: "bea's stream" })).getByRole('button', { name: 'Watch stream' }));
    const reopened = streamView('bea');
    expect(t.rooms[0]?.streamSinks.get(8)?.audio.muted).toBe(false);
    expect(t.rooms[0]?.streamSinks.get(8)?.audio.volume).toBeCloseTo(0.35);
    expect(within(reopened).getByLabelText<HTMLInputElement>('Share volume').value).toBe('0.35');
  });

  it.each([false, true])('labels requested and received quality separately (phone: %s)', async (phone) => {
    windowOf(phone);
    const t = setup();
    t.client.join('general', { watchOnly: true });
    await act(settle);
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    const sharing = presence(8, true);
    const publisher = sharing.rooms[0]?.participants.find((person) => person.principal_id === 8);
    if (publisher === undefined) throw new Error('no publisher');
    Object.assign(publisher, { share_quality: { resolution: 'source', frame_rate: 60 } });
    t.seen(sharing);
    room.sample = { width: 1280, height: 720, fps: 19, lost: 0 };
    fireEvent.click(await within(voice()).findByRole('button', { name: 'Watch stream' }));
    const player = within(streamView('bea'));
    expect(player.queryByText(/Requested/)).toBeNull();
    const received = await player.findByRole('status', { name: 'Share quality' });
    expect(received.textContent).toBe('Receiving 1280×720 · 19 fps · 0.0% lost');
  });

  it('drops received quality during reconnect and ignores an unfinished poll from before it', async () => {
    vi.useFakeTimers();
    try {
      const t = setup();
      let finishOldPoll: (sample: ShareSample) => void = () => { throw new Error('no pending poll'); };
      const oldPoll = new Promise<ShareSample>((resolve) => { finishOldPoll = resolve; });
      const read = vi.spyOn(t.client, 'readShareStats')
        .mockResolvedValueOnce({ width: 1280, height: 720, fps: 19 })
        .mockReturnValueOnce(oldPoll)
        .mockResolvedValue(null);
      const draw = (reconnecting: boolean) => <ShareView client={t.client} state={t.client.snapshot()} principal={8} name="bea" audio={false} reconnecting={reconnecting} />;
      const view = render(draw(false));
      const readout = () => view.queryByRole('status', { name: 'Share quality' });
      await act(settle);
      expect(readout()?.textContent).toBe('Receiving 1280×720 · 19 fps');
      await act(async () => { await vi.advanceTimersByTimeAsync(1000); });
      expect(read).toHaveBeenCalledTimes(2);

      view.rerender(draw(true));
      expect(view.getByText('· Reconnecting')).toBeTruthy();
      expect(readout()).toBeNull();
      view.rerender(draw(false));
      await act(async () => { finishOldPoll({ width: 1920, height: 1080, fps: 30 }); await settle(); });
      expect(readout()).toBeNull();

      read.mockResolvedValueOnce({ width: 640, height: 360, fps: 15 });
      await act(async () => { await vi.advanceTimersByTimeAsync(1000); });
      expect(readout()?.textContent).toBe('Receiving 640×360 · 15 fps');
    } finally {
      vi.useRealTimers();
    }
  });

  it("the share's sound has its own volume and mute, apart from voice; deafen silences it too", async () => {
    const t = await watching();
    const view = await screen.findByRole('region', { name: 'Shared screen' });
    const audio = t.rooms[0]?.sink?.audio;
    expect(audio?.muted).toBe(false);
    fireEvent.change(within(view).getByLabelText('Share volume'), { target: { value: '0.4' } });
    expect(audio?.volume).toBeCloseTo(0.4);
    fireEvent.click(within(view).getByRole('button', { name: 'Mute share' }));
    expect(audio?.muted).toBe(true);
    // Voice's own mute is untouched.
    expect(t.client.snapshot().muted).toBe(false);
    fireEvent.click(within(view).getByRole('button', { name: 'Unmute share' }));
    expect(audio?.muted).toBe(false);
    act(() => {
      t.client.setDeafened(true);
    });
    expect(audio?.muted).toBe(true);
  });

  it('two watched tiles keep volume and mute independent of each other and of voice', async () => {
    const t = await watching();
    const both = presence(8, true);
    const room = both.rooms[0];
    if (room === undefined) throw new Error('no room');
    room.participants.push({ principal_id: 9, can_publish: true, transmitting: false, joined_at: '2026-10-16T00:00:00.000Z', sharing: true, sharing_audio: true, share_started_at: '2026-10-16T00:01:00.000Z' });
    t.seen(both);
    fireEvent.click(within(screen.getByRole('region', { name: "carol's stream" })).getByRole('button', { name: 'Watch stream' }));
    const views = await screen.findAllByRole('region', { name: 'Shared screen' });
    const bea = views.find((v) => v.textContent.includes('bea · LIVE'));
    const carol = views.find((v) => v.textContent.includes('carol · LIVE'));
    if (bea === undefined || carol === undefined) throw new Error('both streams are not playing');
    fireEvent.change(within(bea).getByLabelText('Share volume'), { target: { value: '0.35' } });
    fireEvent.click(within(bea).getByRole('button', { name: 'Mute share' }));
    const first = t.rooms[0]?.streamSinks.get(8)?.audio;
    const second = t.rooms[0]?.streamSinks.get(9)?.audio;
    expect(first?.volume).toBeCloseTo(0.35);
    expect(first?.muted).toBe(true);
    expect(second?.volume).toBe(1);
    expect(second?.muted).toBe(false);
    expect(t.client.snapshot().muted).toBe(false);
    expect(t.client.snapshot().volumes.size).toBe(0);
  });

  it('keeps the plain mute and volume controls for a share without sound', async () => {
    await watching(setup(), false);
    const view = await screen.findByRole('region', { name: 'Shared screen' });
    expect(within(view).getByRole('button', { name: 'Mute share' })).toBeTruthy();
    expect(within(view).getByLabelText('Share volume')).toBeTruthy();
  });

  it('offers a tap to play the sound when the browser will not start it by itself', async () => {
    const play = vi.spyOn(HTMLMediaElement.prototype, 'play').mockRejectedValueOnce(new Error('NotAllowedError')).mockResolvedValue(undefined);
    const t = await watching();
    act(() => {
      t.rooms[0]?.events?.onStreamTracks(8, { video: true, audio: true });
    });
    const tap = await screen.findByRole('button', { name: 'Tap to play sound' });
    fireEvent.click(tap);
    await act(settle);
    expect(play).toHaveBeenCalledTimes(2);
    expect(screen.queryByRole('button', { name: 'Tap to play sound' })).toBeNull();
  });

  it('fades its controls after a pause, shows them on a pointer move, and never while the share is not playing (issue #2187)', async () => {
    const play = vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined);
    const t = await watching();
    const view = await screen.findByRole('region', { name: 'Shared screen' });
    vi.useFakeTimers();
    try {
      // Waiting for the picture: shown, however long the pause.
      act(() => { vi.advanceTimersByTime(controlsIdleMs * 2); });
      expect(view.classList.contains('idle')).toBe(false);
      act(() => { t.rooms[0]?.events?.onStreamTracks(8, { video: true, audio: false }); });
      fireEvent.pointerMove(view);
      act(() => { vi.advanceTimersByTime(controlsIdleMs - 1); });
      expect(view.classList.contains('idle')).toBe(false);
      act(() => { vi.advanceTimersByTime(1); });
      expect(view.classList.contains('idle')).toBe(true);
      // The row is in the page still (it is faded, not removed).
      expect(within(view).getByRole('button', { name: 'Mute share' })).toBeTruthy();
      fireEvent.pointerMove(view);
      expect(view.classList.contains('idle')).toBe(false);
      act(() => { vi.advanceTimersByTime(controlsIdleMs); });
      expect(view.classList.contains('idle')).toBe(true);
      fireEvent.pointerDown(view);
      expect(view.classList.contains('idle')).toBe(false);
      // The sound needing a tap keeps them too.
      play.mockRejectedValue(new Error('NotAllowedError'));
      await act(async () => { t.rooms[0]?.events?.onStreamTracks(8, { video: true, audio: true }); await Promise.resolve(); });
      expect(within(view).getByRole('button', { name: 'Tap to play sound' })).toBeTruthy();
      act(() => { vi.advanceTimersByTime(controlsIdleMs * 2); });
      expect(view.classList.contains('idle')).toBe(false);
    } finally {
      vi.useRealTimers();
    }
  });

  it('draws the tap to play sound over the picture, not among the controls', async () => {
    vi.spyOn(HTMLMediaElement.prototype, 'play').mockRejectedValue(new Error('NotAllowedError'));
    const t = await watching();
    act(() => { t.rooms[0]?.events?.onStreamTracks(8, { video: true, audio: true }); });
    const tap = await screen.findByRole('button', { name: 'Tap to play sound' });
    expect(tap.closest('.share-frame')).not.toBeNull();
    expect(tap.closest('.share-controls')).toBeNull();
  });

  it('goes full screen on the share frame in the phone layout', async () => {
    windowOf(true);
    await watching();
    const view = await screen.findByRole('region', { name: 'Shared screen' });
    Object.defineProperty(document, 'fullscreenEnabled', { value: true, configurable: true });
    const requested = vi.fn(() => Promise.resolve());
    const frame = view.querySelector('.share-frame');
    if (!(frame instanceof HTMLElement)) throw new Error('no frame');
    frame.requestFullscreen = requested;
    fireEvent.click(within(view).getByRole('button', { name: 'Full screen' }));
    expect(requested).toHaveBeenCalledTimes(1);
    // Everything outside the frame is out of reach then: the way out is in it.
    Object.defineProperty(document, 'fullscreenElement', { value: frame, configurable: true });
    try {
      act(() => { document.dispatchEvent(new Event('fullscreenchange')); });
      expect(within(frame).getByRole('button', { name: 'Leave full screen (Esc)' })).toBeTruthy();
    } finally {
      Object.defineProperty(document, 'fullscreenElement', { value: null, configurable: true });
      act(() => { document.dispatchEvent(new Event('fullscreenchange')); });
    }
  });

  it('focuses and returns without restarting the tile or losing its sound, volume and mute', async () => {
    const t = await watching();
    const view = await screen.findByRole('region', { name: 'Shared screen' });
    const audio = t.rooms[0]?.streamSinks.get(8)?.audio;
    const video = t.rooms[0]?.streamSinks.get(8)?.video;
    fireEvent.change(within(view).getByLabelText('Share volume'), { target: { value: '0.4' } });
    fireEvent.click(within(view).getByRole('button', { name: 'Mute share' }));
    const attach = vi.spyOn(t.client, 'attachStream');
    t.seen(presence(8, true, [8]));
    // The people's tiles, bea's camera among them, come with the choice to
    // view (O8).
    act(() => {
      t.client.viewVideo(true);
    });
    const call = screen.getByRole('region', { name: 'Video call' });
    expect(within(call).getByRole('region', { name: 'Shared screen' })).toBe(view);
    expect(view.closest('li')?.className).toBe('call-share');
    fireEvent.click(within(view).getByRole('button', { name: "Focus bea's screen" }));
    expect(view.closest('li')?.className).toBe('call-share main');
    fireEvent.click(within(call).getByRole('button', { name: "Enlarge bea's video" }));
    expect(view.closest('li')?.className).toBe('call-share in-strip');
    // Its controls are still its own, in the strip.
    expect(within(view).getByRole('button', { name: 'Unmute share' })).toBeTruthy();
    expect(within(view).getByLabelText<HTMLInputElement>('Share volume').value).toBe('0.4');
    expect(within(view).getByRole('button', { name: 'Full screen' })).toBeTruthy();
    fireEvent.click(within(call).getByRole('button', { name: 'Back to grid' }));
    expect(view.closest('li')?.className).toBe('call-share');
    // Hide video takes the people's tiles away; the stream stays, the same
    // element.
    act(() => {
      t.client.viewVideo(false);
    });
    expect(screen.getByRole('region', { name: 'Shared screen' })).toBe(view);
    expect(screen.queryByRole('button', { name: "Enlarge bea's video" })).toBeNull();
    expect(attach).not.toHaveBeenCalled();
    expect(t.rooms[0]?.streamSinks.get(8)?.audio).toBe(audio);
    expect(t.rooms[0]?.streamSinks.get(8)?.video).toBe(video);
    expect(video?.isConnected).toBe(true);
    expect(audio?.volume).toBeCloseTo(0.4);
    expect(audio?.muted).toBe(true);
  });

  it('keeps Mute share, Stop watching and Expand working in compact, without the expanded volume and full-screen controls', () => {
    const t = setup();
    const expand = vi.fn();
    render(<ShareView client={t.client} state={t.client.snapshot()} principal={8} name="bea" audio={false} compact onToggleLayout={expand} />);
    const view = screen.getByRole('region', { name: 'Shared screen' });
    const watch = vi.spyOn(t.client, 'watchStream');
    fireEvent.click(within(view).getByRole('button', { name: 'Mute share', pressed: false }));
    expect(within(view).getByRole('button', { name: 'Unmute share', pressed: true })).toBeTruthy();
    fireEvent.click(within(view).getByRole('button', { name: 'Expand', pressed: true }));
    expect(expand).toHaveBeenCalledTimes(1);
    fireEvent.click(within(view).getByRole('button', { name: 'Stop watching' }));
    expect(watch).toHaveBeenCalledWith(8, false);
    expect(within(view).queryByLabelText('Share volume')).toBeNull();
    expect(within(view).queryByRole('button', { name: 'Full screen' })).toBeNull();
  });

  it('closes when the share ends, and on Stop watching', async () => {
    const t = await watching();
    expect(await screen.findByRole('region', { name: 'Shared screen' })).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Stop watching' }));
    expect(screen.queryByRole('region', { name: 'Shared screen' })).toBeNull();
    expect(t.rooms[0]?.watching.at(-1)).toBe(false);
    fireEvent.click(within(voice()).getByRole('button', { name: 'Watch stream' }));
    expect(await screen.findByRole('region', { name: 'Shared screen' })).toBeTruthy();
    t.seen(presence(null));
    expect(screen.queryByRole('region', { name: 'Shared screen' })).toBeNull();
    expect(within(voice()).queryByRole('button', { name: 'Watch stream' })).toBeNull();
  });
});

describe('sharing', () => {
  it('says what sound will be shared before the picker opens, then whether sound came', async () => {
    const t = setup();
    t.client.join('general');
    await act(settle);
    expect(await within(voice()).findByText(/only a tab shares its sound/)).toBeTruthy();
    // And that a whole screen or this window would show this page and its chat.
    expect(within(voice()).getByText(/entire screen or this browser window shows this page too, chat included/)).toBeTruthy();
    fireEvent.click(within(voice()).getByRole('button', { name: 'Share screen' }));
    await act(settle);
    expect(t.rooms[0]?.calls).toEqual(['pick', 'publish']);
    expect(await within(voice()).findByText('You are sharing your screen with sound.')).toBeTruthy();
    fireEvent.click(within(voice()).getByRole('button', { name: 'Stop sharing' }));
    await act(settle);
    expect(await within(voice()).findByText('You stopped sharing.')).toBeTruthy();
  });

  it('shows a capture stalled for 3 seconds, clears on unmute, and restarts only on a click', async () => {
    const t = setup();
    t.client.join('general');
    await act(settle);
    fireEvent.click(within(voice()).getByRole('button', { name: 'Share screen' }));
    await act(settle);
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    class Capture extends EventTarget {
      muted = false;
      readyState = 'live';
      mute() { this.muted = true; this.dispatchEvent(new Event('mute')); }
      unmute() { this.muted = false; this.dispatchEvent(new Event('unmute')); }
    }
    const capture = new Capture();
    const log = vi.spyOn(console, 'warn').mockImplementation(() => undefined);
    const report = vi.fn();
    platform.services.reportVoiceDiagnostic = report;
    vi.useFakeTimers();
    const off = watchScreenCapture(capture as unknown as MediaStreamTrack, (stalled) => room.events?.onScreenStalled?.(stalled));
    try {
      act(() => { capture.mute(); vi.advanceTimersByTime(2999); });
      expect(screen.queryByRole('button', { name: 'Restart share' })).toBeNull();
      act(() => { vi.advanceTimersByTime(1); });
      expect(within(voice()).getByText(/Screen capture is not delivering frames/)).toBeTruthy();
      expect(within(voice()).getByRole('button', { name: 'Restart share' })).toBeTruthy();
      expect(room.calls).toEqual(['pick', 'publish']);
      expect(log).toHaveBeenCalledTimes(1);
      expect(report).toHaveBeenCalledExactlyOnceWith('capture-stalled');
      act(() => { capture.unmute(); });
      expect(screen.queryByRole('button', { name: 'Restart share' })).toBeNull();
      act(() => { capture.mute(); vi.advanceTimersByTime(3000); });
      fireEvent.click(within(voice()).getByRole('button', { name: 'Restart share' }));
      await act(settle);
      expect(room.calls).toEqual(['pick', 'publish', 'stop', 'pick', 'publish']);
      expect(screen.queryByRole('button', { name: 'Restart share' })).toBeNull();
    } finally {
      act(off);
      vi.useRealTimers();
      log.mockRestore();
      delete platform.services.reportVoiceDiagnostic;
    }
  });

  it('tells the sharer when the capture has no sound track, in words for the browser', async () => {
    for (const [features, text] of [
      [chrome, "Sharing without sound. To share sound, share a browser tab and keep 'Share tab audio' on."],
      [{ canShare: true, chromium: false, platform: 'mac' }, "Sharing without sound. This browser can't share sound."],
    ] as const) {
      const t = setup([], features);
      t.client.join('general');
      await act(settle);
      const room = t.rooms[0];
      if (room === undefined) throw new Error('no room');
      room.shareAudio = false;
      fireEvent.click(within(voice()).getByRole('button', { name: 'Share screen' }));
      await act(settle);
      expect(await within(voice()).findByText(text)).toBeTruthy();
      cleanup();
    }
  });

  it('offers resolution and frame rate before and during a share, defaulting to 1080p at 30 fps (issue #3127)', async () => {
    const t = setup();
    t.client.join('general');
    await act(settle);
    fireEvent.click(await within(voice()).findByRole('button', { name: 'Voice options' }));
    const resolution = within(voice()).getByLabelText<HTMLSelectElement>('Share resolution');
    const frameRate = within(voice()).getByLabelText<HTMLSelectElement>('Share frame rate');
    expect(resolution.value).toBe('1080p');
    expect(frameRate.value).toBe('30');
    fireEvent.change(resolution, { target: { value: '720p' } });
    fireEvent.change(frameRate, { target: { value: '15' } });
    expect(t.client.snapshot().shareQuality).toEqual({ resolution: '720p', frameRate: 15 });
    fireEvent.click(within(voice()).getByRole('button', { name: 'Share screen' }));
    await act(settle);
    expect(t.rooms[0]?.calls).toEqual(['pick', 'publish']);
    expect(within(voice()).getByLabelText('Share resolution')).toBeTruthy();
    fireEvent.change(resolution, { target: { value: 'source' } });
    fireEvent.change(frameRate, { target: { value: '60' } });
    await act(settle);
    expect(t.rooms[0]?.qualities).toEqual([
      { resolution: '1080p', frameRate: 30 },
      { resolution: '720p', frameRate: 30 },
      { resolution: '720p', frameRate: 15 },
      { resolution: 'source', frameRate: 15 },
      { resolution: 'source', frameRate: 60 },
    ]);
  });

  it('shows the sharer what the sent top layer reports', async () => {
    const t = setup();
    t.client.join('general');
    await act(settle);
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    room.sample = { width: 1280, height: 720, fps: 15, bytes: 1000, timestamp: 1000 };
    fireEvent.click(within(voice()).getByRole('button', { name: 'Share screen' }));
    await act(settle);
    expect(await within(voice()).findByText('Sending: 1280×720 · 15 fps')).toBeTruthy();
  });

  it('the sharer\'s line is one status line: what was asked, then what is sent', async () => {
    const t = setup();
    t.client.join('general');
    await act(settle);
    const room = t.rooms[0];
    if (room === undefined) throw new Error('no room');
    room.sample = { width: 1920, height: 1080, fps: 30, lost: 0.004 };
    fireEvent.click(within(voice()).getByRole('button', { name: 'Share screen' }));
    await act(settle);
    const line = await within(voice()).findByRole('status', { name: 'Share quality' });
    expect(line.textContent).toBe('Asked 1080p · 30 fps. Sending: 1920×1080 · 30 fps · 0.4% lost');
  });

  it('a second person trying to share is told who is sharing', async () => {
    const t = setup([busy]);
    t.client.join('general');
    await act(settle);
    t.seen(presence(8));
    const button = await within(voice()).findByRole('button', { name: 'Share screen' });
    expect(button.hasAttribute('disabled')).toBe(false);
    fireEvent.click(button);
    await act(settle);
    expect(await within(voice()).findByText('This call already has 6 streams live.')).toBeTruthy();
    expect(t.rooms[0]?.calls).toEqual([]);
    expect(voice().textContent).not.toContain('One person shares at a time.');
  });

  // Issue #487: the sharer's own presence says why the server ended the
  // share, and the panel says it in those words.
  it('the sharer is told why the server ended the share', async () => {
    for (const [reason, text] of [
      ['operator', 'An operator stopped your share.'],
      // Not in the room, by the server; the page did not leave (issue #3825).
      ['left', 'Your share ended when the voice connection dropped. Share again if you want to.'],
      ['access_lost', "Your share ended: you're no longer allowed to share in this channel."],
      // Not an end while the capture lasts: the share is resumed (issue #516).
      ['rotated', 'The voice room was renewed. Resuming your share…'],
      ['idle', 'Your share ended because no picture of it reached the server for a while.'],
    ] as const) {
      const t = setup();
      t.client.join('general');
      await act(settle);
      fireEvent.click(await within(voice()).findByRole('button', { name: 'Share screen' }));
      await act(settle);
      expect(await within(voice()).findByText('You are sharing your screen with sound.')).toBeTruthy();
      t.seen(presence(7));
      t.seen({ ...presence(null), share_ended: { reason, started_at: '2026-10-16T00:00:00.000Z', ended_at: '2026-10-16T00:01:00.000Z' } });
      await act(settle);
      expect(await within(voice()).findByText(text), reason).toBeTruthy();
      cleanup();
    }
  });

  // Issue #516: the room renewed under the share.
  it('the sharer is told the share is being resumed, then that it carried on, or why it could not', async () => {
    const renewed = { ...presence(null), rooms: [{ participants: [] }], share_ended: { reason: 'rotated' as const, started_at: '2026-10-16T00:00:00.000Z', ended_at: '2026-10-16T00:01:00.000Z' } };
    for (const [answer, text] of [
      [granted, 'The voice room was renewed, and your share carried on in the new one.'],
      [busy, 'This call already has 6 streams live.'],
    ] as const) {
      const t = setup([granted, granted, answer]);
      t.client.join('general');
      await act(settle);
      fireEvent.click(await within(voice()).findByRole('button', { name: 'Share screen' }));
      await act(settle);
      expect(await within(voice()).findByText('You are sharing your screen with sound.')).toBeTruthy();
      t.seen(presence(7));
      t.seen(renewed);
      expect(await within(voice()).findByText('The voice room was renewed. Resuming your share…')).toBeTruthy();
      if (answer === busy) t.seen({ ...presence(8), share_ended: renewed.share_ended });
      act(() => {
        t.rooms[0]?.events?.onDisconnected('room_deleted');
      });
      await act(settle);
      expect(await within(voice()).findByText(text), text).toBeTruthy();
      cleanup();
    }
  });

  // Issue #3876.
  it('the sharer is told that a share waits for the connection, and nothing of a renewed room', async () => {
    const t = setup();
    t.client.join('general');
    await act(settle);
    fireEvent.click(await within(voice()).findByRole('button', { name: 'Share screen' }));
    await act(settle);
    act(() => {
      t.rooms[0]?.events?.onScreenInterrupted();
    });
    expect(await within(voice()).findByText('Voice is reconnecting. Your share goes on once it is back.')).toBeTruthy();
    act(() => {
      t.rooms[0]?.events?.onReconnected();
    });
    await act(settle);
    expect(await within(voice()).findByText('You are sharing your screen with sound.')).toBeTruthy();
    expect(within(voice()).queryByText(/voice room was renewed/)).toBeNull();
  });

  it('the reason may come after the room withdrew the share, and replaces the guess', async () => {
    const t = setup();
    t.client.join('general');
    await act(settle);
    fireEvent.click(await within(voice()).findByRole('button', { name: 'Share screen' }));
    await act(settle);
    act(() => {
      t.rooms[0]?.events?.onScreenEnded('server');
    });
    await act(settle);
    expect(await within(voice()).findByText(/The server ended your share/)).toBeTruthy();
    t.seen({ ...presence(null), share_ended: { reason: 'operator', started_at: '2026-10-16T00:00:00.000Z', ended_at: '2026-10-16T00:01:00.000Z' } });
    expect(await within(voice()).findByText('An operator stopped your share.')).toBeTruthy();
  });

  it('a browser without a picker is not offered sharing, and is told it can still watch', async () => {
    const t = setup([], { canShare: false, chromium: false, platform: 'ios' });
    t.client.join('general');
    await act(settle);
    expect(await within(voice()).findByText(/cannot share a screen.*You can still watch/)).toBeTruthy();
    expect(within(voice()).queryByRole('button', { name: 'Share screen' })).toBeNull();
  });
});

// Issue #536: in the lobby the watch view is drawn on the stage above the
// conversation, and opening panels or narrowing the window never mounts it
// again, so the picture and the sound carry on.
describe('in the lobby', () => {
  it('draws the watch view on the stage, and keeps it attached while panels open and the window narrows', async () => {
    const size = windowOf(true);
    vi.stubGlobal(
      'fetch',
      vi.fn(() => Promise.reject(new TypeError('Failed to fetch'))),
    );
    const t = setup([], chrome, (panel) => (
      <Lobby
        origin="http://127.0.0.1:8080"
        name="ada"
        me={7}
        channels={initialChannels}
        unread={new Map()}
        connection="connected"
        conversation={<p>the conversation</p>}
        panel={<p>Nobody</p>}
        voice={panel}
        invites={null}
        onOpen={() => undefined}
        onRetry={() => undefined}
        onSignOut={() => undefined}
        onSignOutEverywhere={() => undefined}
        signOutProblem={null}
      />
    ));
    const attached = vi.spyOn(t.client, 'attachStream');
    t.client.join('general', { watchOnly: true });
    await act(settle);
    t.seen(presence(8, true));
    // On a phone Watch is in the Voice view: the strip under Chat is four
    // controls (issue #1028).
    const nav = (name: string) => within(screen.getByRole('navigation', { name: 'Main navigation' })).getByRole('button', { name });
    fireEvent.click(nav('Voice'));
    fireEvent.click(await screen.findByRole('button', { name: 'Watch stream' }));
    const view = await screen.findByRole('region', { name: 'Shared screen' });
    expect(view.closest('.stage')).not.toBeNull();
    expect(voice().contains(view)).toBe(false);
    const video = view.querySelector('video');
    expect(video).not.toBeNull();

    fireEvent.click(screen.getByRole('button', { name: 'Members' }));
    fireEvent.click(screen.getByRole('button', { name: /^Settings/ }));
    fireEvent.keyDown(screen.getByRole('dialog', { name: 'Settings' }), { key: 'Escape' });
    fireEvent.click(within(voice()).getByRole('button', { name: 'Voice options' }));
    size.resize(false);
    fireEvent.click(screen.getByRole('button', { name: 'Members' }));
    fireEvent.keyDown(screen.getByRole('region', { name: 'Members list' }), { key: 'Escape' });
    size.resize(true);
    // Under Chat the section is the strip, and the watched share stays on
    // the stage.
    fireEvent.click(nav('Chat'));
    expect(within(voice()).queryByRole('button', { name: 'Voice options' })).toBeNull();

    expect(screen.getByRole('region', { name: 'Shared screen' }).querySelector('video')).toBe(video);
    expect(attached.mock.calls.map(([, sink]) => sink?.video ?? null)).toEqual([video]);
    expect(t.rooms).toHaveLength(1);
    expect(t.rooms[0]?.watching.at(-1)).toBe(true);
    expect(t.client.snapshot().phase).toBe('connected');
  });
});

describe('removing someone from voice', () => {
  const who: WhoAmIResponseV1 = { id: 7, kind: 'human', name: 'ada', role: 'member', permissions: [] };
  const at = '2026-11-06T10:00:00Z';
  const manager = (id: number) => ({ principal_id: id, kind: 'human' as const, created_at: at, name: 'ada', role: 'member' as const, manages: true, can_decide: false });
  // Voice is joined in #general; the chat on screen is #ops, whose members are the ones held.
  async function joinedInGeneralViewingOps(generalManages: boolean) {
    const wrap = (panel: ReactNode) => <ModerationScope who={who} members={[manager(7)]} guest={false}>{panel}</ModerationScope>;
    const channels = [{ id: 1, name: 'general', created_at: at, manages: generalManages }, { id: 2, name: 'ops', created_at: at, manages: true }];
    const t = setup([], chrome, wrap, 'ops', channels);
    t.client.join('general', { watchOnly: true });
    await act(settle);
    t.seen(presence(null));
    return t;
  }

  it('offers it only where the viewer manages the channel voice is joined in, not the one on screen', async () => {
    await joinedInGeneralViewingOps(false);
    expect(within(voice()).getByText('bea', { selector: '.who' })).toBeTruthy();
    expect(within(voice()).queryByRole('button', { name: 'bea' })).toBeNull();
  });

  it('sends the removal, and asks the question, for the channel voice is joined in', async () => {
    vi.mocked(api.moderate).mockResolvedValue({ ok: true, value: null });
    await joinedInGeneralViewingOps(true);
    fireEvent.click(within(voice()).getByRole('button', { name: 'bea' }));
    fireEvent.click(within(voice()).getByRole('button', { name: 'Remove bea from voice' }));
    expect(screen.getByText(/Remove bea from voice in #general now/)).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Remove from voice' }));
    await act(settle);
    expect(api.moderate).toHaveBeenCalledWith({ name: 'general', id: 1 }, 'kickVoice', 8);
  });
});

describe('ShareReadout over time', () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  const client = (samples: { current: ShareSample | null }) => ({ readShareStats: (): Promise<ShareSample | null> => Promise.resolve(samples.current) });

  it('explains a shortfall after 5 s, and clears it 5 s after recovery, on a fake clock', async () => {
    vi.useFakeTimers();
    let clock = 0;
    const samples: { current: ShareSample | null } = { current: { width: 1920, height: 1080, fps: 31, limitation: 'cpu' } };
    const asked: SettledQuality = { resolution: '1080p', frameRate: 60 };
    const view = render(<ShareReadout client={client(samples)} direction="sent" prefix="Sending: " asked={asked} now={() => clock} />);
    // A second at a time, as the readout samples, the clock moving with it.
    const tick = async (ms: number) => {
      for (let spent = 0; spent < ms; spent += 1000) {
        clock += 1000;
        await act(async () => {
          await vi.advanceTimersByTimeAsync(1000);
        });
      }
    };
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    const line = () => view.getByRole('status', { name: 'Share quality' }).textContent;
    expect(line()).toBe('Asked 1080p · 60 fps. Sending: 1920×1080 · 31 fps');
    await tick(4000);
    expect(line()).not.toContain('Limited');
    await tick(2000);
    expect(line()).toBe('Asked 1080p · 60 fps. Sending: 1920×1080 · 31 fps. Limited by CPU.');
    samples.current = { width: 1920, height: 1080, fps: 60, limitation: 'none' };
    await tick(4000);
    expect(line()).toContain('Limited by CPU');
    await tick(2000);
    expect(line()).toBe('Asked 1080p · 60 fps. Sending: 1920×1080 · 60 fps');
  });

  it('warns only after 3 seconds of CPU reports for a single publication and clears on recovery', async () => {
    vi.useFakeTimers();
    const report = vi.fn();
    platform.services.reportVoiceDiagnostic = report;
    try {
      let clock = 0;
      const cpu = { width: 1920, height: 1080, fps: 1, limitation: 'cpu' } as const;
      const samples: { current: ShareSample | null } = { current: { ...cpu, publication: 'first' } };
      const view = render(<ShareReadout client={client(samples)} direction="sent" now={() => clock} />);
      const warning = () => view.queryByText(/Your computer is too busy to send smoothly/);
      const tick = async () => {
        clock += 1000;
        await act(async () => { await vi.advanceTimersByTimeAsync(1000); });
      };
      await act(async () => { await vi.advanceTimersByTimeAsync(0); });
      await tick();
      await tick();
      expect(warning()).toBeNull();
      samples.current = { ...cpu, publication: 'replacement' };
      await tick();
      await tick();
      await tick();
      expect(warning()).toBeNull();
      await tick();
      expect(warning()?.getAttribute('role')).toBe('status');
      samples.current = null;
      await tick();
      expect(warning()).not.toBeNull();
      expect(view.queryByRole('status', { name: 'Share quality' })).toBeNull();
      samples.current = { ...cpu, publication: 'replacement' };
      await tick();
      expect(warning()).not.toBeNull();
      expect(report).toHaveBeenCalledExactlyOnceWith('encoder-cpu');
      samples.current = { ...cpu, publication: 'replacement', limitation: 'bandwidth' };
      await tick();
      expect(warning()).toBeNull();
      samples.current = { ...cpu, publication: 'replacement' };
      await tick();
      expect(warning()).toBeNull();
    } finally {
      delete platform.services.reportVoiceDiagnostic;
    }
  });

  it('a changed ask starts the explanation over', async () => {
    vi.useFakeTimers();
    let clock = 0;
    // 1280×720 from a 1080p capture on a CPU-limited encoder.
    const samples: { current: ShareSample | null } = { current: { width: 1280, height: 720, fps: 30, limitation: 'cpu', captured: { width: 1920, height: 1080 } } };
    const source = client(samples);
    const view = render(<ShareReadout client={source} direction="sent" prefix="Sending: " asked={{ resolution: '1080p', frameRate: 30 }} now={() => clock} />);
    for (let spent = 0; spent <= 6000; spent += 1000) {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1000);
      });
      clock += 1000;
    }
    const line = () => view.getByRole('status', { name: 'Share quality' }).textContent;
    expect(line()).toContain('Limited by CPU');
    // The sharer lowers the ask to what is sent: the old reason goes at once.
    view.rerender(<ShareReadout client={source} direction="sent" prefix="Sending: " asked={{ resolution: '720p', frameRate: 30 }} now={() => clock} />);
    expect(line()).toBe('Asked 720p · 30 fps. Sending: 1280×720 · 30 fps');
    await act(async () => {
      await vi.advanceTimersByTimeAsync(3000);
    });
    expect(line()).not.toContain('Limited');
  });

  it('without an asked quality it is the measurement alone, and never a reason', async () => {
    vi.useFakeTimers();
    const samples: { current: ShareSample | null } = { current: { width: 1280, height: 720, fps: 3, limitation: 'cpu', lost: 0.005 } };
    const view = render(<ShareReadout client={client(samples)} direction="received" principal={3} />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000);
    });
    expect(view.getByRole('status', { name: 'Share quality' }).textContent).toBe('1280×720 · 3 fps · 0.5% lost');
    expect(view.queryByText(/Your computer is too busy/)).toBeNull();
  });
});
