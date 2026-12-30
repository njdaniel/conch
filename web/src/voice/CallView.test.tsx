// The camera in the voice section (ADR-015, design §6.1, §7.1, §7.4): the
// Camera button and where it is offered, the indicators from the local track
// (S5), "Show video (n)", the roster's "camera", Voice options' words, and
// the call view's tiles and grid. Driven by a fake VoiceControl: no SDK, no
// network, no camera.
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { useSyncExternalStore } from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { VoiceStrip } from '../phone';
import type { VoicePresenceV2 } from '../schema/voice';
import type { Person } from '../useLiveChannel';
import { cameraOffForYou, watchOnlyCamera, type CameraState } from './camera';
import { CallView, callTiles, saidFor, type Tile } from './CallView';
import { CameraTest, previewNote } from './CameraTest';
import { initialVoice, VoiceClient, type VoiceState } from './connection';
import { FakeClock } from './fakes';
import { occupants } from './presence';
import type { ShareFeatures } from './share';
import type { Snapshot, VoiceControl } from './useVoice';
import { VoicePanel } from './VoicePanel';
import type { SetMuted } from './volumes';

const chrome: ShareFeatures = { canShare: true, chromium: true, platform: 'linux' };

const roomWith = (cameras: readonly number[], sharer: number | null = null): VoicePresenceV2 => ({
  schema: 'conch.voice_presence.v2',
  channel_id: 1,
  configured: true,
  available: true,
  rooms: [
    {
      participants: [
        { principal_id: 8, joined_at: '2026-11-03T10:00:01.000Z' },
        { principal_id: 7, joined_at: '2026-11-03T10:00:00.000Z' },
        { principal_id: 9, joined_at: '2026-11-03T10:00:02.000Z' },
      ].map((p) => ({
        ...p,
        can_publish: true,
        transmitting: false,
        ...(cameras.includes(p.principal_id) ? { camera: true } : {}),
        ...(sharer === p.principal_id ? { sharing: true, share_started_at: '2026-10-16T00:00:00.000Z', sharing_audio: true } : {}),
      })),
    },
  ],
});

const people: ReadonlyMap<number, Person> = new Map([
  [8, { name: 'member-1', kind: 'human' }],
  [9, { name: 'member-2', kind: 'human' }],
]);

function control(state: VoiceState, snapshot: Snapshot, client: VoiceClient): VoiceControl {
  return {
    state,
    snapshot,
    shown: state.channel,
    talkKey: 'Backquote',
    capturing: false,
    secure: true,
    features: chrome,
    client,
    setVolume: () => undefined,
    setMuted: () => undefined,
    volumesNote: null,
    setTalkKey: () => undefined,
    setReleaseDelay: () => undefined,
    capture: () => undefined,
    join: () => undefined,
    watchOnly: () => undefined,
    leave: () => undefined,
  };
}

function newClient(): VoiceClient {
  return new VoiceClient({
    clock: new FakeClock(),
    random: () => 0.5,
    createSession: () => new Promise(() => undefined),
    report: () => Promise.resolve('ok'),
    newRoom: () => {
      throw new Error('no room in this test');
    },
    claimShare: () => new Promise(() => undefined),
    stopShare: () => Promise.resolve(),
  });
}

const inVoice = (patch: Partial<VoiceState> = {}): VoiceState => ({ ...initialVoice, mode: 'ptt', phase: 'connected', channel: 'general', ...patch });

// watchAs makes the client watch what a state says it watches, focused as it
// says, so that Watch, Focus, Back and Stop watching go through the client as
// on the page.
function watchAs(client: VoiceClient, state: VoiceState): void {
  act(() => {
    for (const principal of client.snapshot().watched) if (!state.watched.has(principal)) client.watchStream(principal, false);
    for (const principal of state.watched) if (!client.snapshot().watched.has(principal)) client.watchStream(principal, true);
    client.focusShare(state.focusedShare);
  });
}

// Live is the panel over a fixed state but for what the client owns: which
// streams are watched and which one is focused.
function Live({ state, snapshot, client, allowed, viewed = 'general', onOpen = () => undefined }: { readonly state: VoiceState; readonly snapshot: Snapshot; readonly client: VoiceClient; readonly allowed: boolean; readonly viewed?: string; readonly onOpen?: (name: string) => void }) {
  const live = useSyncExternalStore(client.subscribe, client.snapshot);
  return <VoicePanel voice={control({ ...state, watched: live.watched, focusedShare: live.focusedShare }, snapshot, client)} viewer={7} people={people} viewed={viewed} cameraAllowed={allowed} onOpen={onOpen} />;
}

function panel(state: VoiceState, { cameras = [] as readonly number[], allowed = true, sharer = null as number | null } = {}) {
  const client = newClient();
  watchAs(client, state);
  const snapshot: Snapshot = { kind: 'presence', presence: roomWith(cameras, sharer) };
  const { rerender } = render(<Live state={state} snapshot={snapshot} client={client} allowed={allowed} />);
  const redraw = (next: VoiceState, nextCameras: readonly number[] = cameras, nextSharer: number | null = sharer) => {
    watchAs(client, next);
    rerender(<Live state={next} snapshot={{ kind: 'presence', presence: roomWith(nextCameras, nextSharer) }} client={client} allowed={allowed} />);
  };
  return { client, redraw, voice: screen.getByRole('region', { name: 'Voice' }) };
}

afterEach(() => {
  cleanup();
  window.localStorage.clear();
});

describe('the Camera button', () => {
  it('is offered beside Mute and Share to someone holding use_camera, unpressed until the camera is on', () => {
    const { voice, client, redraw } = panel(inVoice());
    const start = vi.spyOn(client, 'startCamera').mockResolvedValue(undefined);
    const button = within(voice).getByRole('button', { name: 'Camera' });
    expect(button.getAttribute('aria-pressed')).toBe('false');
    fireEvent.click(button);
    expect(start).toHaveBeenCalledTimes(1);
    const sending: CameraState = { kind: 'sending' };
    redraw(inVoice({ camera: sending, cameraTrack: 'published' }));
    const on = within(voice).getByRole('button', { name: 'Camera' });
    expect(on.getAttribute('aria-pressed')).toBe('true');
    const stop = vi.spyOn(client, 'stopCamera').mockResolvedValue(undefined);
    fireEvent.click(on);
    expect(stop).toHaveBeenCalledTimes(1);
  });

  it('is not offered without use_camera: Voice options says the camera is off here', () => {
    const { voice } = panel(inVoice(), { allowed: false });
    expect(within(voice).queryByRole('button', { name: 'Camera' })).toBeNull();
    expect(voice.textContent).toContain(cameraOffForYou);
  });

  it('stays while the camera is on, whatever whoami says by now, so it can be turned off', () => {
    const { voice } = panel(inVoice({ camera: { kind: 'sending' }, cameraTrack: 'published' }), { allowed: false });
    expect(within(voice).getByRole('button', { name: 'Camera' }).getAttribute('aria-pressed')).toBe('true');
  });

  it('is not offered in Watch only or Listen only, which publish nothing (O14)', () => {
    const { voice, redraw } = panel(inVoice({ watchOnly: true }));
    expect(within(voice).queryByRole('button', { name: 'Camera' })).toBeNull();
    expect(voice.textContent).toContain(watchOnlyCamera);
    redraw(inVoice({ listenOnly: true }));
    expect(within(voice).queryByRole('button', { name: 'Camera' })).toBeNull();
  });

  it('no key turns it on: a key press anywhere starts nothing', () => {
    const { client } = panel(inVoice());
    const start = vi.spyOn(client, 'startCamera').mockResolvedValue(undefined);
    for (const code of ['KeyC', 'KeyV', 'Space', 'Enter']) fireEvent.keyDown(window, { code, key: code });
    expect(start).not.toHaveBeenCalled();
  });
});

describe('the indicators (S5)', () => {
  it('"Camera in use" while captured and not sent, "Sending video" once published, from the local track alone', () => {
    const { voice, redraw } = panel(inVoice({ camera: { kind: 'claiming' }, cameraTrack: 'captured' }));
    expect(voice.textContent).toContain('Camera in use');
    expect(voice.textContent).not.toContain('Sending video');
    redraw(inVoice({ camera: { kind: 'sending' }, cameraTrack: 'published' }));
    expect(voice.textContent).toContain('Sending video');
    expect(voice.textContent).not.toContain('Camera in use');
  });

  it('presence saying this person holds a camera never says "Sending video" on this page', () => {
    const { voice } = panel(inVoice(), { cameras: [7] });
    expect(voice.textContent).not.toContain('Sending video');
    expect(voice.textContent).not.toContain('Camera in use');
    // And the viewer's own chip does not say "camera": that is presence.
    const mine = within(voice).getAllByRole('listitem').find((li) => li.textContent.includes('You'));
    expect(mine?.textContent).not.toContain('camera');
  });

  it('others see "camera" on the chip of someone with a camera on', () => {
    const { voice } = panel(inVoice(), { cameras: [8] });
    const theirs = within(voice).getAllByRole('listitem').find((li) => li.textContent.includes('member-1'));
    expect(theirs?.textContent).toContain('camera');
  });

  it.each([
    [{ kind: 'failed', reason: 'blocked' }, "The browser blocked the camera. Allow it in this site's settings."],
    [{ kind: 'failed', reason: 'full' }, 'This call already has 9 cameras on.'],
    [{ kind: 'failed', reason: 'stale' }, 'Your camera was turned off.'],
    [{ kind: 'off', ended: 'operator' }, 'An operator turned off your camera.'],
    [{ kind: 'off', ended: 'idle' }, 'Your camera stopped: nothing was being sent.'],
  ] as const)('says %j as %j, and voice and chat carry on', (camera, words) => {
    const { voice } = panel(inVoice({ camera }));
    expect(within(voice).getByText(words).getAttribute('role')).toBe('status');
    expect(within(voice).getByRole('button', { name: 'Leave voice' })).toBeTruthy();
  });
});

describe('Show video', () => {
  it('appears while someone else has a camera on, says how many, and opens the view only when pressed (O8)', () => {
    const { voice, client, redraw } = panel(inVoice());
    expect(within(voice).queryByRole('button', { name: /Show video/ })).toBeNull();
    redraw(inVoice(), [8, 9]);
    const show = within(voice).getByRole('button', { name: 'Show video (2)' });
    expect(screen.queryByRole('region', { name: 'Video call' })).toBeNull();
    const view = vi.spyOn(client, 'viewVideo').mockReturnValue(undefined);
    fireEvent.click(show);
    expect(view).toHaveBeenCalledWith(true);
    redraw(inVoice({ viewing: true }), [8, 9]);
    // In the controls, and in the view itself.
    const hide = within(voice).getAllByRole('button', { name: 'Hide video' });
    expect(hide).toHaveLength(2);
    fireEvent.click(hide[0] ?? voice);
    expect(view).toHaveBeenLastCalledWith(false);
  });
});

describe('the call view', () => {
  it('gives each person in voice a tile, in join order with the viewer last, on a 2x2 grid for three', () => {
    panel(inVoice({ viewing: true, cameraTrack: 'published', cameraTracks: new Set([8]) }), { cameras: [8] });
    const call = screen.getByRole('region', { name: 'Video call' });
    const grid = call.querySelector('.call-grid');
    expect(grid?.className).toBe('call-grid cols-2 rows-2');
    const tiles = within(call).getAllByRole('listitem').map((li) => li.querySelector('figcaption')?.textContent);
    expect(tiles).toEqual(['member-1', 'member-2', 'You']);
    // A camera that is on plays muted, inline and by itself; one that is off
    // shows the name and "Camera off".
    const video = within(call).getByLabelText("member-1's camera");
    expect(video).toBeInstanceOf(HTMLVideoElement);
    expect((video as HTMLVideoElement).muted).toBe(true);
    expect(video.hasAttribute('playsinline')).toBe(true);
    expect(video.hasAttribute('autoplay')).toBe(true);
    expect(within(call).getAllByText('Camera off')).toHaveLength(1);
    // The viewer's own tile is mirrored, by a class.
    expect(within(call).getByLabelText('Your camera').className).toBe('mirrored');
  });

  it('puts every stream beside camera and avatar tiles, newest last, with quality and Watch; the filter keeps streams', () => {
    const doc = roomWith([8]);
    const participants = doc.rooms[0]?.participants ?? [];
    const eight = participants.find((p) => p.principal_id === 8);
    const nine = participants.find((p) => p.principal_id === 9);
    if (eight === undefined || nine === undefined) throw new Error('missing participants');
    Object.assign(nine, { sharing: true, share_started_at: '2026-11-03T10:03:00.000Z' });
    Object.assign(eight, { sharing: true, sharing_audio: true, share_started_at: '2026-11-03T10:04:00.000Z', share_quality: { resolution: '720p', frame_rate: 15 } });
    const client = newClient();
    render(<VoicePanel voice={control(inVoice({ viewing: true }), { kind: 'presence', presence: doc }, client)} viewer={7} people={people} viewed="general" onOpen={() => undefined} />);
    const call = screen.getByRole('region', { name: 'Video call' });
    const labels = () => within(call).getAllByRole('listitem').map((li) => li.querySelector('.call-person-name')?.textContent ?? li.querySelector('.share-title')?.textContent);
    expect(labels()).toEqual(['member-1', 'member-2', 'You', 'member-2 · LIVE', 'member-1 · LIVE · 720p · 15 fps']);
    expect(within(call).getAllByRole('button', { name: 'Watch stream' })).toHaveLength(2);
    fireEvent.click(within(call).getByRole('button', { name: 'Hide non-video participants' }));
    expect(labels()).toEqual(['member-1', 'member-2 · LIVE', 'member-1 · LIVE · 720p · 15 fps']);
  });

  it('the page\'s own stream is You · LIVE with Stop sharing and no Watch', () => {
    panel(inVoice({ viewing: true, share: { kind: 'sharing', audio: true } }), { sharer: 7 });
    const own = screen.getByRole('region', { name: 'Your stream' });
    expect(own.textContent).toContain('You · LIVE');
    expect(within(own).getByRole('button', { name: 'Stop sharing' })).toBeTruthy();
    expect(within(own).queryByRole('button', { name: 'Watch stream' })).toBeNull();
  });

  it('streams share the nine-tile budget without being dropped', () => {
    const roster = Array.from({ length: 9 }, (_, i) => ({ principal: i + 1, transmitting: false, sharing: false, sharingAudio: false, camera: true, joinedAt: `2026-11-03T10:00:0${String(i)}Z` }));
    const selected = callTiles(roster, 7, false, (id) => `Member ${String(id)}`, '', false, 2);
    expect(selected.tiles).toHaveLength(7);
  });

  it('"Hide self-view" hides only the viewer\'s tile, and "Sending video" stays', () => {
    const { voice } = panel(inVoice({ viewing: true, camera: { kind: 'sending' }, cameraTrack: 'published' }));
    const call = screen.getByRole('region', { name: 'Video call' });
    fireEvent.click(within(call).getByRole('button', { name: 'Hide self-view' }));
    expect(within(call).queryByLabelText('Your camera')).toBeNull();
    expect(within(call).getAllByRole('listitem')).toHaveLength(2);
    expect(voice.textContent).toContain('Sending video');
  });

  it('Hide non-video participants hides every camera-off tile, the viewer included, and brings them back when off', () => {
    panel(inVoice({ viewing: true }), { cameras: [8] });
    const call = screen.getByRole('region', { name: 'Video call' });
    const toggle = within(call).getByRole('button', { name: 'Hide non-video participants' });
    expect(toggle.getAttribute('aria-pressed')).toBe('false');
    expect(captions()).toEqual(['member-1', 'member-2', 'You']);
    fireEvent.click(toggle);
    expect(toggle.getAttribute('aria-pressed')).toBe('true');
    expect(captions()).toEqual(['member-1']);
    fireEvent.click(toggle);
    expect(captions()).toEqual(['member-1', 'member-2', 'You']);
  });

  it('with the filter on and no camera or share, closes to the voice bar and focuses Show video when a camera returns without opening itself', () => {
    const { client, redraw } = panel(inVoice({ viewing: true }));
    const view = vi.spyOn(client, 'viewVideo');
    fireEvent.click(screen.getByRole('button', { name: 'Hide non-video participants' }));
    expect(view).toHaveBeenCalledWith(false);
    redraw(inVoice());
    expect(screen.queryByRole('region', { name: 'Video call' })).toBeNull();
    expect(screen.queryByRole('button', { name: /Show video/ })).toBeNull();
    redraw(inVoice(), [8]);
    const show = screen.getByRole('button', { name: 'Show video (1)' });
    expect(document.activeElement).toBe(show);
    expect(screen.queryByRole('region', { name: 'Video call' })).toBeNull();
  });

  it('with the filter on and no camera, a watched share stays on the stage alone and the view does not close', () => {
    const { client } = panel(inVoice({ viewing: true, watched: new Set([9]) }), { sharer: 9 });
    const view = vi.spyOn(client, 'viewVideo');
    const share = screen.getByRole('region', { name: 'Shared screen' });
    fireEvent.click(screen.getByRole('button', { name: 'Hide non-video participants' }));
    expect(view).not.toHaveBeenCalledWith(false);
    expect(screen.getByRole('region', { name: 'Video call' })).toBeTruthy();
    expect(screen.getByRole('region', { name: 'Shared screen' })).toBe(share);
    expect(share.closest('li')?.className).toBe('call-share');
    expect(captions()).toEqual(['share']);
  });

  it('the last camera going with the filter on is still announced after the view closes', () => {
    const { redraw } = panel(inVoice({ viewing: true }), { cameras: [8] });
    fireEvent.click(screen.getByRole('button', { name: 'Hide non-video participants' }));
    redraw(inVoice({ viewing: true }), []);
    expect(screen.getByText("member-1's camera is off").getAttribute('role')).toBe('status');
    redraw(inVoice(), []);
    expect(screen.getByText("member-1's camera is off").getAttribute('role')).toBe('status');
  });

  it('attaches each camera to its tile and lets go when the tile goes', () => {
    const client = newClient();
    const attach = vi.spyOn(client, 'attachCamera');
    const tiles = [{ principal: 8, name: 'member-1', me: false, camera: true }];
    const { unmount } = render(<CallView client={client} state={inVoice({ viewing: true })} tiles={tiles} hidden={0} open />);
    expect(attach.mock.calls[0]?.[0]).toBe(8);
    expect(attach.mock.calls[0]?.[1]).toBeInstanceOf(HTMLVideoElement);
    unmount();
    expect(attach.mock.calls.at(-1)).toEqual([8, null]);
  });
});

// Small groups (C6b, design §7.4, §7.7): the CallView alone, its tiles given.
const tile = (principal: number, name: string, camera = true, me = false): Tile => ({ principal, name, me, camera });
const threeTiles = [tile(8, 'member-1'), tile(9, 'member-2', false), tile(7, 'You', true, true)];

function callOf(tiles: readonly Tile[], patch: Partial<VoiceState> = {}) {
  const client = newClient();
  const draw = (t: readonly Tile[], p: Partial<VoiceState>, open: boolean) => <CallView client={client} state={inVoice({ viewing: open, ...p })} tiles={t} hidden={0} open={open} />;
  const { rerender } = render(draw(tiles, patch, true));
  const redraw = (t: readonly Tile[], p: Partial<VoiceState> = patch, open = true) => {
    rerender(draw(t, p, open));
  };
  return { client, redraw };
}

const callRegion = () => screen.getByRole('region', { name: 'Video call' });
const itemOf = (name: string): HTMLElement => {
  const li = within(callRegion())
    .getAllByRole('listitem')
    .find((x) => x.querySelector('.call-person-name')?.textContent === name);
  if (li === undefined) throw new Error(`no tile for ${name}`);
  return li;
};
const captions = () => within(callRegion()).getAllByRole('listitem').map((li) => li.querySelector('figcaption')?.textContent ?? 'share');
const listClass = () => callRegion().querySelector('ul')?.className;
const said = () => within(callRegion()).getByRole('status').textContent;

describe('the call view in a small group', () => {
  it('a speaking person gets a ring and the word "speaking"; the order and the focus stay where they were', () => {
    const { redraw } = callOf(threeTiles);
    const enlarge = within(callRegion()).getByRole('button', { name: "Enlarge member-1's video" });
    enlarge.focus();
    expect(callRegion().textContent).not.toContain('speaking');
    redraw(threeTiles, { speaking: new Set([9]) });
    expect(itemOf('member-2').classList.contains('speaking')).toBe(true);
    expect(within(itemOf('member-2')).getByText('speaking')).toBeTruthy();
    expect(itemOf('member-1').classList.contains('speaking')).toBe(false);
    expect(captions()).toEqual(['member-1', 'member-2', 'You']);
    redraw(threeTiles, { speaking: new Set([7, 8]) });
    expect(within(itemOf('You')).getByText('speaking')).toBeTruthy();
    expect(within(itemOf('member-1')).getByText('speaking')).toBeTruthy();
    expect(within(itemOf('member-2')).queryByText('speaking')).toBeNull();
    expect(captions()).toEqual(['member-1', 'member-2', 'You']);
    expect(document.activeElement).toBe(enlarge);
  });

  it.each([
    ['Muted', { muted: true }],
    ['Deafened', { muted: true, deafened: true }],
  ] as const)('shows the %s icon on your tile and omits you from the speakers', (label, patch) => {
    callOf(threeTiles, { ...patch, speaking: new Set([7, 8]) });
    const mine = itemOf('You');
    expect(within(mine).getByRole('img', { name: label })).toBeTruthy();
    expect(mine.classList.contains('speaking')).toBe(false);
    expect(within(mine).queryByText('speaking')).toBeNull();
    expect(within(itemOf('member-1')).getByText('speaking')).toBeTruthy();
    expect(callRegion().querySelector('.call-context')?.textContent).toContain('Speaking: member-1');
    expect(callRegion().querySelector('.call-context')?.textContent).not.toContain('You');
  });

  it.each([
    ['Muted', { muted: true }],
    ['Deafened', { deafened: true }],
  ] as const)('shows the remote %s icon and preserves confirmed activity', (label, controls) => {
    const presence = roomWith([8]);
    const withControls = (transmitting: boolean) => occupants({ ...presence, rooms: [{ participants:
      (presence.rooms[0]?.participants ?? []).map((p) => p.principal_id === 8 ? { ...p, transmitting, ...controls } : p),
    }] });
    const names = (id: number) => people.get(id)?.name ?? 'You';
    const { tiles } = callTiles(withControls(false), 7, false, names);
    const patch = { speaking: new Set([8, 9]) };
    const { redraw } = callOf(tiles, patch);
    const remote = itemOf('member-1');
    expect(within(remote).getByRole('img', { name: label })).toBeTruthy();
    expect(remote.classList.contains('speaking')).toBe(false);
    expect(within(remote).queryByText('speaking')).toBeNull();
    expect(callRegion().querySelector('.call-context')?.textContent).toContain('Speaking: member-2');
    redraw(callTiles(withControls(true), 7, false, names).tiles, patch);
    expect(within(remote).getByRole('img', { name: label })).toBeTruthy();
    expect(remote.classList.contains('speaking')).toBe(true);
    redraw(callTiles(occupants(presence), 7, false, names).tiles, patch);
    expect(within(remote).queryByRole('img', { name: label })).toBeNull();
    expect(remote.classList.contains('speaking')).toBe(true);
  });

  it('only a tile with a camera is a button, the self-view included: a "Camera off" tile enlarges nothing', () => {
    callOf(threeTiles);
    const names = within(callRegion())
      .getAllByRole('button')
      .map((b) => b.getAttribute('aria-label') ?? b.textContent);
    expect(names.filter((n) => n.startsWith('Enlarge'))).toEqual(["Enlarge member-1's video", 'Enlarge your video']);
    expect(within(itemOf('member-2')).queryByRole('button')).toBeNull();
    // The video keeps its own label, and the name is visible text.
    expect(within(itemOf('member-1')).getByLabelText("member-1's camera")).toBeInstanceOf(HTMLVideoElement);
    expect(within(itemOf('member-1')).getByText('member-1').closest('figcaption')).not.toBeNull();
  });

  it('a click enlarges a tile, the rest go in a strip, and focus moves to it; Escape returns, focus on the tile it came from', () => {
    callOf(threeTiles);
    expect(listClass()).toBe('call-grid cols-2 rows-2');
    fireEvent.click(within(callRegion()).getByRole('button', { name: "Enlarge member-1's video" }));
    expect(listClass()).toBe('call-grid focus');
    expect(itemOf('member-1').classList.contains('main')).toBe(true);
    expect(itemOf('member-2').classList.contains('in-strip')).toBe(true);
    expect(itemOf('You').classList.contains('in-strip')).toBe(true);
    // The order is the same: only the classes change.
    expect(captions()).toEqual(['member-1', 'member-2', 'You']);
    // In words, and focus on the enlarged tile.
    expect(callRegion().textContent).toContain("member-1's video is enlarged");
    expect(document.activeElement?.getAttribute('aria-label')).toBe("member-1's video is enlarged");
    // The enlarged tile is no button now; the self-view in the strip still is.
    expect(within(callRegion()).queryByRole('button', { name: "Enlarge member-1's video" })).toBeNull();
    expect(within(callRegion()).getByRole('button', { name: 'Enlarge your video' })).toBeTruthy();
    fireEvent.keyDown(document.activeElement ?? document.body, { key: 'Escape', code: 'Escape' });
    expect(listClass()).toBe('call-grid cols-2 rows-2');
    expect(callRegion().textContent).not.toContain('enlarged');
    expect(document.activeElement).toBe(within(callRegion()).getByRole('button', { name: "Enlarge member-1's video" }));
  });

  it('"Back to grid" returns too; a tile in the strip is enlarged in place of the other, and focus goes back to it', () => {
    callOf(threeTiles);
    expect(within(callRegion()).queryByRole('button', { name: 'Back to grid' })).toBeNull();
    fireEvent.click(within(callRegion()).getByRole('button', { name: "Enlarge member-1's video" }));
    fireEvent.click(within(callRegion()).getByRole('button', { name: 'Enlarge your video' }));
    expect(itemOf('You').classList.contains('main')).toBe(true);
    expect(itemOf('member-1').classList.contains('in-strip')).toBe(true);
    expect(document.activeElement?.getAttribute('aria-label')).toBe('Your video is enlarged');
    fireEvent.click(within(callRegion()).getByRole('button', { name: 'Back to grid' }));
    expect(listClass()).toBe('call-grid cols-2 rows-2');
    expect(document.activeElement).toBe(within(callRegion()).getByRole('button', { name: 'Enlarge your video' }));
  });

  it('the enlarged tile has Full screen, as the share has, on the tile alone', () => {
    callOf(threeTiles);
    fireEvent.click(within(callRegion()).getByRole('button', { name: "Enlarge member-1's video" }));
    Object.defineProperty(document, 'fullscreenEnabled', { value: true, configurable: true });
    const frame = itemOf('member-1').querySelector('figure');
    if (frame === null) throw new Error('no frame');
    const requested = vi.fn(() => Promise.resolve());
    frame.requestFullscreen = requested;
    // Only the enlarged tile has it.
    expect(within(callRegion()).getAllByRole('button', { name: 'Full screen' })).toHaveLength(1);
    fireEvent.click(within(itemOf('member-1')).getByRole('button', { name: 'Full screen' }));
    expect(requested).toHaveBeenCalledTimes(1);
  });

  it("Escape inside full screen is the browser's, to leave full screen: the tile stays enlarged", () => {
    callOf(threeTiles);
    fireEvent.click(within(callRegion()).getByRole('button', { name: "Enlarge member-1's video" }));
    const frame = itemOf('member-1').querySelector('figure');
    Object.defineProperty(document, 'fullscreenElement', { value: frame, configurable: true });
    try {
      fireEvent(document, new Event('fullscreenchange'));
      fireEvent.keyDown(document.activeElement ?? document.body, { key: 'Escape', code: 'Escape' });
      expect(listClass()).toBe('call-grid focus');
    } finally {
      Object.defineProperty(document, 'fullscreenElement', { value: null, configurable: true });
    }
    // Leaving full screen drops focus; it comes back to Full screen, and the
    // next Escape returns to the grid.
    (document.activeElement as HTMLElement | null)?.blur();
    fireEvent(document, new Event('fullscreenchange'));
    expect(document.activeElement).toBe(within(itemOf('member-1')).getByRole('button', { name: 'Full screen' }));
    fireEvent.keyDown(document.activeElement ?? document.body, { key: 'Escape', code: 'Escape' });
    expect(listClass()).toBe('call-grid cols-2 rows-2');
  });

  it("the enlarged person's camera going returns to the grid: focus to Hide video, and the live region says why", () => {
    const { redraw } = callOf(threeTiles);
    fireEvent.click(within(callRegion()).getByRole('button', { name: "Enlarge member-1's video" }));
    redraw([tile(8, 'member-1', false), tile(9, 'member-2', false), tile(7, 'You', true, true)]);
    expect(listClass()).toBe('call-grid cols-2 rows-2');
    expect(within(itemOf('member-1')).getByText('Camera off')).toBeTruthy();
    expect(document.activeElement).toBe(within(callRegion()).getByRole('button', { name: 'Hide video' }));
    expect(said()).toBe("member-1's camera is off");
  });

  it('the enlarged person leaving returns to the grid too; focus that was elsewhere stays there', () => {
    const { redraw } = callOf(threeTiles);
    fireEvent.click(within(callRegion()).getByRole('button', { name: "Enlarge member-1's video" }));
    redraw([tile(9, 'member-2', false), tile(7, 'You', true, true)]);
    expect(listClass()).toBe('call-grid cols-2 rows-1');
    expect(document.activeElement).toBe(within(callRegion()).getByRole('button', { name: 'Hide video' }));
    // Someone typing elsewhere keeps their place.
    const outside = document.createElement('input');
    document.body.append(outside);
    try {
      redraw([tile(8, 'member-1'), tile(9, 'member-2', false), tile(7, 'You', true, true)]);
      fireEvent.click(within(callRegion()).getByRole('button', { name: 'Enlarge your video' }));
      outside.focus();
      redraw([tile(8, 'member-1'), tile(9, 'member-2', false), tile(7, 'You', false, true)]);
      expect(listClass()).toBe('call-grid cols-2 rows-2');
      expect(document.activeElement).toBe(outside);
    } finally {
      outside.remove();
    }
  });

  it('a focused tile that goes, not enlarged, hands focus to Hide video while the view stays open', () => {
    // Two cameras with camera-off tiles filtered out: focus sits on member-1's
    // tile, member-1's camera goes off and the filter drops the tile.
    const { redraw } = callOf([tile(8, 'member-1'), tile(9, 'member-2'), tile(7, 'You', true, true)]);
    within(callRegion()).getByRole('button', { name: "Enlarge member-1's video" }).focus();
    redraw([tile(9, 'member-2'), tile(7, 'You', true, true)]);
    expect(document.activeElement).toBe(within(callRegion()).getByRole('button', { name: 'Hide video' }));
  });

  it("the live region says someone else's camera starting and stopping, never the person's own", () => {
    const off = [tile(8, 'member-1', false), tile(9, 'member-2', false), tile(7, 'You', false, true)];
    const { redraw } = callOf(off);
    expect(said()).toBe('');
    redraw([tile(8, 'member-1'), tile(9, 'member-2', false), tile(7, 'You', false, true)]);
    expect(said()).toBe("member-1's camera is on");
    // The person's own camera is CameraNote's, said once.
    redraw([tile(8, 'member-1'), tile(9, 'member-2', false), tile(7, 'You', true, true)]);
    expect(said()).toBe("member-1's camera is on");
    redraw([tile(8, 'member-1', false), tile(9, 'member-2'), tile(7, 'You', true, true)]);
    expect(said()).toBe("member-2's camera is on. member-1's camera is off");
  });

  it('the live region lets go of what it said after a while, so it is not read again as new', () => {
    vi.useFakeTimers();
    try {
      const { redraw } = callOf([tile(8, 'member-1', false), tile(7, 'You', false, true)]);
      redraw([tile(8, 'member-1'), tile(7, 'You', false, true)]);
      expect(said()).toBe("member-1's camera is on");
      act(() => {
        vi.advanceTimersByTime(saidFor - 1);
      });
      expect(said()).toBe("member-1's camera is on");
      act(() => {
        vi.advanceTimersByTime(1);
      });
      expect(said()).toBe('');
    } finally {
      vi.useRealTimers();
    }
  });

  it('an enlarged camera has the way out inside its full screen, and focus comes back to Full screen (#3661)', () => {
    callOf(threeTiles);
    fireEvent.click(within(callRegion()).getByRole('button', { name: "Enlarge member-1's video" }));
    const frame = itemOf('member-1').querySelector('figure');
    try {
      Object.defineProperty(document, 'fullscreenElement', { value: frame, configurable: true });
      fireEvent(document, new Event('fullscreenchange'));
      const leave = within(callRegion()).getByRole('button', { name: 'Leave full screen (Esc)' });
      expect(frame?.contains(leave)).toBe(true);
      leave.focus();
      Object.defineProperty(document, 'fullscreenElement', { value: null, configurable: true });
      fireEvent(document, new Event('fullscreenchange'));
      expect(document.activeElement).toBe(within(callRegion()).getByRole('button', { name: 'Full screen' }));
      expect(within(callRegion()).queryByRole('button', { name: 'Leave full screen (Esc)' })).toBeNull();
    } finally {
      Object.defineProperty(document, 'fullscreenElement', { value: null, configurable: true });
    }
  });

  it('the enlarged camera going while it is full screen: it leaves full screen, and focus goes to Hide video once it has', () => {
    const { redraw } = callOf(threeTiles);
    fireEvent.click(within(callRegion()).getByRole('button', { name: "Enlarge member-1's video" }));
    const frame = itemOf('member-1').querySelector('figure');
    const exit = vi.fn(() => Promise.resolve());
    Object.defineProperty(document, 'exitFullscreen', { value: exit, configurable: true });
    Object.defineProperty(document, 'fullscreenElement', { value: frame, configurable: true });
    try {
      fireEvent(document, new Event('fullscreenchange'));
      redraw([tile(8, 'member-1', false), tile(9, 'member-2', false), tile(7, 'You', true, true)]);
      expect(exit).toHaveBeenCalledTimes(1);
      expect(listClass()).toBe('call-grid cols-2 rows-2');
      const hide = within(callRegion()).getByRole('button', { name: 'Hide video' });
      expect(document.activeElement).not.toBe(hide);
      // The browser leaves full screen, dropping focus; then it moves.
      Object.defineProperty(document, 'fullscreenElement', { value: null, configurable: true });
      (document.activeElement as HTMLElement | null)?.blur();
      fireEvent(document, new Event('fullscreenchange'));
      expect(document.activeElement).toBe(hide);
      expect(said()).toBe("member-1's camera is off");
    } finally {
      Object.defineProperty(document, 'fullscreenElement', { value: null, configurable: true });
      Reflect.deleteProperty(document, 'exitFullscreen');
    }
  });

  it('says nothing while the view is closed, nor for the cameras already on when it opens', () => {
    const { redraw } = panel(inVoice());
    redraw(inVoice(), [8]);
    redraw(inVoice(), [8, 9]);
    expect(screen.queryByText(/camera is (on|off)/)).toBeNull();
    redraw(inVoice({ viewing: true }), [8, 9]);
    expect(said()).toBe('');
    redraw(inVoice({ viewing: true }), [8]);
    expect(said()).toBe("member-2's camera is off");
    // Closed again: nothing.
    redraw(inVoice(), [8, 9]);
    expect(screen.queryByText(/camera is (on|off)/)).toBeNull();
  });

  it('with a share watched and the view closed, changes to cameras are not said', () => {
    const { redraw } = panel(inVoice({ watched: new Set([9]) }), { sharer: 9 });
    const share = screen.getByRole('region', { name: 'Shared screen' });
    redraw(inVoice({ watched: new Set([9]) }), [8]);
    redraw(inVoice({ watched: new Set([9]) }), []);
    expect(screen.queryByText(/camera is (on|off)/)).toBeNull();
    expect(screen.getByRole('region', { name: 'Shared screen' })).toBe(share);
  });
});

// Issue #1954: someone else's camera pops out into the browser's
// picture-in-picture, as a watched share does (#1839), from its tile's own
// button, in the grid, the strip or enlarged; the person's own camera never.
// Issue #3575: the viewer's own mute of someone, on their tile.
describe('Mute for me on a tile', () => {
  const draw = (patch: Partial<VoiceState>, onMute?: SetMuted, tiles: readonly Tile[] = threeTiles) =>
    <CallView client={newClient()} state={inVoice({ viewing: true, ...patch })} tiles={tiles} hidden={0} open {...(onMute === undefined ? {} : { onMute })} />;
  const muted = { volumes: new Map([[8, 0]]) };

  it('is on everyone else’s tile, saying who, and Unmute once muted', () => {
    const onMute = vi.fn();
    const { rerender } = render(draw({}, onMute));
    const names = () => within(callRegion()).getAllByRole('button').map((b) => b.getAttribute('aria-label')).filter((n) => n?.includes('ute') === true);
    expect(names()).toEqual(['Mute member-1 for you', 'Mute member-2 for you']);
    fireEvent.click(within(callRegion()).getByRole('button', { name: 'Mute member-1 for you' }));
    expect(onMute).toHaveBeenLastCalledWith(8, true);
    rerender(draw(muted, onMute));
    expect(names()).toEqual(['Unmute member-1', 'Mute member-2 for you']);
    fireEvent.click(within(callRegion()).getByRole('button', { name: 'Unmute member-1' }));
    expect(onMute).toHaveBeenLastCalledWith(8, false);
  });

  it('says "muted by you" in the tile’s name and beside the person’s, with an icon that is not their own mute’s', () => {
    render(draw({ ...muted, }, vi.fn(), [tile(8, 'member-1'), { ...tile(9, 'member-2', false), silence: 'muted' }, tile(7, 'You', true, true)]));
    const item = itemOf('member-1');
    expect(item.querySelector('figure')?.getAttribute('aria-label')).toBe('member-1, muted by you');
    expect(item.querySelector('figcaption')?.textContent).toBe('member-1muted by you');
    const mine = item.querySelector('.call-muted svg')?.innerHTML;
    expect(mine).toBeTruthy();
    expect(mine).not.toBe(itemOf('member-2').querySelector('.voice-silence svg')?.innerHTML);
    expect(itemOf('member-2').querySelector('.call-muted')).toBeNull();
  });

  it('is in words on the enlarged tile, and nowhere in a compact view, which still says who is muted', () => {
    const { rerender } = render(draw({}, vi.fn()));
    fireEvent.click(within(callRegion()).getByRole('button', { name: "Enlarge member-1's video" }));
    expect(within(callRegion()).getByRole('button', { name: 'Mute member-1 for you' }).textContent).toBe('Mute for me');
    rerender(draw(muted, vi.fn()));
    fireEvent.click(within(callRegion()).getByRole('button', { name: 'Compact' }));
    expect(within(callRegion()).queryByRole('button', { name: /^Unmute|for you$/ })).toBeNull();
    expect(itemOf('member-1').querySelector('.call-muted')).not.toBeNull();
  });

  // The tile without a camera has no button but this one, and it is not where
  // focus lands: a press there would mute someone.
  it('takes no focus when the enlarged camera goes: Hide video does', () => {
    const { rerender } = render(draw({}, vi.fn()));
    fireEvent.click(within(callRegion()).getByRole('button', { name: "Enlarge member-1's video" }));
    rerender(draw({}, vi.fn(), [tile(8, 'member-1', false), tile(9, 'member-2', false), tile(7, 'You', true, true)]));
    expect(document.activeElement).toBe(within(callRegion()).getByRole('button', { name: 'Hide video' }));
  });

  it('is not offered where the page cannot do it, as in the desktop app', () => {
    render(draw({}));
    expect(within(callRegion()).queryByRole('button', { name: /for you$/ })).toBeNull();
  });
});

describe('picture-in-picture for a camera', () => {
  let current: Element | null = null;
  let exit: ReturnType<typeof vi.fn>;
  let request: ReturnType<typeof vi.fn>;
  const enable = () => {
    Object.defineProperty(document, 'pictureInPictureEnabled', { configurable: true, value: true });
    Object.defineProperty(document, 'pictureInPictureElement', { configurable: true, get: () => current });
    // Only member-1's camera pops out here; which element was asked is
    // request.mock.contexts.
    request = vi.fn(function (this: HTMLVideoElement) {
      current = document.querySelector("video[aria-label=\"member-1's camera\"]");
      this.dispatchEvent(new Event('enterpictureinpicture'));
      return Promise.resolve({});
    });
    Object.defineProperty(HTMLVideoElement.prototype, 'requestPictureInPicture', { configurable: true, value: request });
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
  const arrived = { cameraTracks: new Set([8]) };
  const popOut = () => within(callRegion()).queryByRole('button', { name: "Pop out member-1's video" });
  const back = () => within(callRegion()).queryByRole('button', { name: "Return member-1's video to the stage" });
  const videoOf = (name: string) => itemOf(name).querySelector('video');
  const settle = () => act(async () => { await Promise.resolve(); });

  it('is not offered without the API, or where the browser disables it', () => {
    callOf(threeTiles, arrived);
    expect(popOut()).toBeNull();
    cleanup();
    enable();
    Object.defineProperty(document, 'pictureInPictureEnabled', { configurable: true, value: false });
    callOf(threeTiles, arrived);
    expect(popOut()).toBeNull();
  });

  it("is offered on someone else's camera once its picture is there, never on the person's own or a camera that is off", () => {
    enable();
    const { redraw } = callOf(threeTiles);
    expect(popOut()).toBeNull();
    redraw(threeTiles, arrived);
    expect(popOut()?.getAttribute('aria-pressed')).toBe('false');
    expect(within(itemOf('You')).queryByRole('button', { name: /Pop out|Return/ })).toBeNull();
    expect(within(itemOf('member-2')).queryByRole('button')).toBeNull();
    const names = within(callRegion()).getAllByRole('button').map((b) => b.getAttribute('aria-label') ?? b.textContent);
    expect(names.filter((n) => /Pop out|Return/.test(n))).toEqual(["Pop out member-1's video"]);
    // It comes after the tile's enlarge button by Tab.
    const item = itemOf('member-1');
    const order = [...item.querySelectorAll('button')].map((b) => b.getAttribute('aria-label') ?? b.textContent);
    expect(order).toEqual(["Enlarge member-1's video", "Pop out member-1's video"]);
  });

  it('pops out and returns from the keyboard, with the same element, in the grid and enlarged', async () => {
    enable();
    const { client } = callOf(threeTiles, arrived);
    const attach = vi.spyOn(client, 'attachCamera');
    const video = videoOf('member-1');
    const button = popOut();
    if (button === null) throw new Error('no Pop out');
    button.focus();
    expect(document.activeElement).toBe(button);
    fireEvent.click(button);
    await settle();
    expect(request.mock.contexts).toEqual([video]);
    expect(current).toBe(video);
    expect(back()?.getAttribute('aria-pressed')).toBe('true');
    // Enlarged, the same element is out, and Return is still the tile's.
    fireEvent.click(within(callRegion()).getByRole('button', { name: "Enlarge member-1's video" }));
    expect(videoOf('member-1')).toBe(video);
    expect(current).toBe(video);
    expect(attach).not.toHaveBeenCalled();
    // Enlarged, it is in the controls row, after Full screen, which stays
    // the next stop from the tile; not on the picture's corner.
    const row = itemOf('member-1').querySelector('.call-tile-controls');
    expect([...(row?.querySelectorAll('button') ?? [])].map((b) => b.textContent)).toEqual(['Full screen', "Return member-1's video to the stage"]);
    expect(itemOf('member-1').querySelector('figure .call-pip')).toBeNull();
    fireEvent.click(back() ?? callRegion());
    await settle();
    expect(exit).toHaveBeenCalledOnce();
    expect(current).toBeNull();
    expect(popOut()?.getAttribute('aria-pressed')).toBe('false');
    expect(videoOf('member-1')).toBe(video);
  });

  it('a reconnect that lost the track while presence still shows the camera keeps the picture out and offers Return', async () => {
    enable();
    const { redraw } = callOf(threeTiles, arrived);
    fireEvent.click(popOut() ?? callRegion());
    await settle();
    redraw(threeTiles, { cameraTracks: new Set() });
    expect(exit).not.toHaveBeenCalled();
    expect(back()).not.toBeNull();
  });

  it.each(['the camera ends', 'the person leaves', 'the view closes', 'this page leaves voice'] as const)('closes when %s', async (action) => {
    enable();
    const { redraw } = callOf(threeTiles, arrived);
    fireEvent.click(popOut() ?? callRegion());
    await settle();
    expect(current).not.toBeNull();
    const returnButton = back();
    if (returnButton === null) throw new Error('no Return');
    returnButton.focus();
    expect(document.activeElement).toBe(returnButton);
    if (action === 'the camera ends') redraw([tile(8, 'member-1', false), ...threeTiles.slice(1)], { cameraTracks: new Set() });
    else if (action === 'the person leaves') redraw(threeTiles.slice(1), {});
    else if (action === 'the view closes') redraw(threeTiles, arrived, false);
    else cleanup();
    await settle();
    expect(exit).toHaveBeenCalledOnce();
    expect(current).toBeNull();
    if (action === 'the camera ends' || action === 'the person leaves') {
      expect(document.activeElement).toBe(within(callRegion()).getByRole('button', { name: 'Hide video' }));
    }
    if (action !== 'the camera ends') return;
    // On again: offered afresh, not still pressed.
    redraw(threeTiles, arrived);
    expect(popOut()?.getAttribute('aria-pressed')).toBe('false');
  });

  it('moves focus from Pop out in the grid to Hide video when the person leaves', () => {
    enable();
    const { redraw } = callOf(threeTiles, arrived);
    const button = popOut();
    if (button === null) throw new Error('no Pop out');
    button.focus();
    expect(document.activeElement).toBe(button);
    redraw(threeTiles.slice(1), {});
    expect(popOut()).toBeNull();
    expect(document.activeElement).toBe(within(callRegion()).getByRole('button', { name: 'Hide video' }));
  });

  it('a compact strip offers none: its picture is too small to carry it', () => {
    enable();
    callOf(threeTiles, arrived);
    fireEvent.click(within(callRegion()).getByRole('button', { name: 'Compact' }));
    expect(popOut()).toBeNull();
  });

  it('says so when the browser will not open it', async () => {
    enable();
    Object.defineProperty(HTMLVideoElement.prototype, 'requestPictureInPicture', { configurable: true, value: vi.fn().mockRejectedValue(new Error('refused')) });
    callOf(threeTiles, arrived);
    fireEvent.click(popOut() ?? callRegion());
    await settle();
    const status = within(callRegion()).getAllByRole('status').find((x) => x.textContent.startsWith('Picture-in-picture could not open.'));
    expect(status).toBeDefined();
    expect(popOut()?.getAttribute('aria-pressed')).toBe('false');
  });
});

describe('stream tiles in the call view', () => {
  const shareRegion = () => within(callRegion()).getByRole('region', { name: 'Shared screen' });

  it('a watched tile takes the stage on Focus, everything else goes to the strip, and Back to grid returns', () => {
    panel(inVoice({ viewing: true, watched: new Set([9]), cameraTrack: 'published' }), { cameras: [8], sharer: 9 });
    const share = shareRegion();
    expect(listClass()).toBe('call-grid cols-2 rows-2');
    expect(share.textContent).toContain('member-2 · LIVE');
    fireEvent.click(within(share).getByRole('button', { name: "Focus member-2's screen" }));
    expect(listClass()).toBe('call-grid focus');
    expect(share.closest('li')?.className).toBe('call-share main');
    for (const name of ['member-1', 'member-2', 'You']) expect(itemOf(name).classList.contains('in-strip')).toBe(true);
    expect(within(share).getByRole('button', { name: 'Mute share' })).toBeTruthy();
    expect(within(share).getByLabelText('Share volume')).toBeTruthy();
    fireEvent.click(within(callRegion()).getByRole('button', { name: 'Back to grid' }));
    expect(listClass()).toBe('call-grid cols-2 rows-2');
    expect(shareRegion()).toBe(share);
  });

  it('Stop watching unsubscribes one stream and returns its still card without removing the tile', () => {
    const { client } = panel(inVoice({ viewing: true, watched: new Set([9]) }), { cameras: [8], sharer: 9 });
    const watch = vi.spyOn(client, 'watchStream');
    const stop = within(shareRegion()).getByRole('button', { name: 'Stop watching' });
    stop.focus();
    fireEvent.click(stop);
    expect(watch).toHaveBeenCalledWith(9, false);
    expect(within(callRegion()).queryByRole('region', { name: 'Shared screen' })).toBeNull();
    expect(within(callRegion()).getByRole('region', { name: "member-2's stream" }).textContent).toContain('LIVE');
    expect(within(callRegion()).getByRole('button', { name: 'Watch stream' })).toBeTruthy();
    // Focus, gone with Stop watching, is on the card's Watch.
    expect(document.activeElement).toBe(within(callRegion()).getByRole('button', { name: 'Watch stream' }));
  });

  it('Escape returns from a focused stream, and the focused stream ending returns to the grid', () => {
    const { redraw } = panel(inVoice({ viewing: true, watched: new Set([9]) }), { cameras: [8], sharer: 9 });
    const share = shareRegion();
    fireEvent.click(within(share).getByRole('button', { name: "Focus member-2's screen" }));
    fireEvent.keyDown(share, { key: 'Escape' });
    expect(listClass()).toBe('call-grid cols-2 rows-2');
    fireEvent.click(within(share).getByRole('button', { name: "Focus member-2's screen" }));
    redraw(inVoice({ viewing: true, watched: new Set<number>() }), [], null);
    expect(within(callRegion()).queryByRole('region', { name: 'Shared screen' })).toBeNull();
    expect(listClass()).toBe('call-grid cols-2 rows-2');
  });
});

// The page's width as the phone rule reads it, (max-width: 699px), which a
// test can change as a window resized does.
function widthOf(narrow: boolean) {
  const listeners = new Set<() => void>();
  const phone = { matches: narrow, addEventListener: (_: string, l: () => void) => listeners.add(l), removeEventListener: (_: string, l: () => void) => listeners.delete(l) };
  const other = { matches: false, addEventListener: () => undefined, removeEventListener: () => undefined };
  vi.stubGlobal('matchMedia', vi.fn((query: string) => (query === '(max-width: 699px)' ? phone : other)));
  return {
    set: (now: boolean) => {
      phone.matches = now;
      act(() => {
        for (const l of listeners) l();
      });
    },
  };
}

// Two streams, member-1's (8) and member-2's (9), beside this person.
function twoStreams(cameras: readonly number[] = []): VoicePresenceV2 {
  const doc = roomWith(cameras, 9);
  const eight = doc.rooms[0]?.participants.find((p) => p.principal_id === 8);
  if (eight === undefined) throw new Error('missing participant');
  Object.assign(eight, { sharing: true, share_started_at: '2026-10-16T00:01:00.000Z' });
  return doc;
}

function streamsPanel(state: VoiceState, doc: VoicePresenceV2) {
  const client = newClient();
  watchAs(client, state);
  const view = render(<Live state={state} snapshot={{ kind: 'presence', presence: doc }} client={client} allowed />);
  return { client, view };
}

describe('stream tiles without video asked for (O8)', () => {
  it('puts the stream tiles on the stage alone: no person tile, no camera received, no Hide video; Show video adds the people', () => {
    const { client } = panel(inVoice(), { cameras: [8], sharer: 9 });
    const call = callRegion();
    expect(within(call).getByRole('region', { name: "member-2's stream" })).toBeTruthy();
    expect(within(call).getAllByRole('listitem')).toHaveLength(1);
    expect(within(call).queryByLabelText("member-1's camera")).toBeNull();
    expect(within(call).queryByRole('button', { name: 'Hide video' })).toBeNull();
    expect(within(call).queryByRole('button', { name: 'Hide non-video participants' })).toBeNull();
    const view = vi.spyOn(client, 'viewVideo').mockReturnValue(undefined);
    fireEvent.click(screen.getByRole('button', { name: 'Show video (1)' }));
    expect(view).toHaveBeenCalledWith(true);
  });

  it('with video asked for and then hidden, the people go and the stream tiles stay', () => {
    const { client, redraw } = panel(inVoice({ viewing: true, watched: new Set([9]) }), { cameras: [8], sharer: 9 });
    const share = within(callRegion()).getByRole('region', { name: 'Shared screen' });
    expect(within(callRegion()).getByLabelText("member-1's camera")).toBeTruthy();
    const view = vi.spyOn(client, 'viewVideo').mockReturnValue(undefined);
    fireEvent.click(within(callRegion()).getByRole('button', { name: 'Hide video' }));
    expect(view).toHaveBeenCalledWith(false);
    redraw(inVoice({ watched: new Set([9]) }));
    expect(within(callRegion()).queryByLabelText("member-1's camera")).toBeNull();
    expect(within(callRegion()).getByRole('region', { name: 'Shared screen' })).toBe(share);
  });
});

describe('the watched stream header', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it.each([['desktop', false], ['phone', true]] as const)('puts the Stop watching text in the %s stage header and keeps Full screen in the player', (_, narrow) => {
    widthOf(narrow);
    panel(inVoice(), { sharer: 9 });
    fireEvent.click(within(callRegion()).getByRole('button', { name: 'Watch stream' }));
    const share = within(callRegion()).getByRole('region', { name: 'Shared screen' });
    const stop = within(share).getByRole('button', { name: 'Stop watching' });
    expect(share.querySelector('header')?.contains(stop)).toBe(true);
    expect(stop.textContent).toBe('Stop watching');
    expect(stop.querySelector('svg')).toBeNull();
    const pictureControls = share.querySelector('.share-controls');
    if (!(pictureControls instanceof HTMLElement)) throw new Error('no picture controls');
    expect(within(pictureControls).getAllByRole('button').map((button) => button.textContent)).toEqual(['Mute share', 'Full screen']);
  });
});

describe('focus on a phone', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('Watch focuses the stream, and Back to grid returns to the grid with it still watched', () => {
    widthOf(true);
    const { client } = panel(inVoice(), { sharer: 9 });
    fireEvent.click(within(callRegion()).getByRole('button', { name: 'Watch stream' }));
    expect(client.snapshot().focusedShare).toBe(9);
    const share = within(callRegion()).getByRole('region', { name: 'Shared screen' });
    expect(share.closest('li')?.className).toBe('call-share main');
    fireEvent.click(within(callRegion()).getByRole('button', { name: 'Back to grid' }));
    expect(client.snapshot().focusedShare).toBeNull();
    expect([...client.snapshot().watched]).toEqual([9]);
    expect(share.closest('li')?.className).toBe('call-share');
    expect(within(callRegion()).queryByRole('button', { name: 'Back to grid' })).toBeNull();
    expect(document.activeElement).toBe(within(share).getByRole('button', { name: "Focus member-2's screen" }));
  });

  it('shows the phone stream switcher only while there is a choice of live remote streams', () => {
    const width = widthOf(true);
    const state = inVoice({ watched: new Set([9]), focusedShare: 9 });
    const single = roomWith([], 9);
    const { client, view } = streamsPanel(state, single);
    const redraw = (presence: VoicePresenceV2) => {
      view.rerender(<Live state={state} snapshot={{ kind: 'presence', presence }} client={client} allowed />);
    };
    const call = within(callRegion());
    const watching = "Watching member-2's screen";
    expect(call.queryByRole('combobox')).toBeNull();
    expect(call.queryByText(watching)).toBeNull();
    const player = call.getByRole('region', { name: 'Shared screen' });
    expect(within(player).getByText('Watching')).toBeTruthy();

    fireEvent.click(call.getByRole('button', { name: 'Compact' }));
    const publisher = within(player).getByText('member-2', { exact: true });
    expect(publisher.closest('.call-title, [hidden]')).toBeNull();
    expect(call.queryByRole('combobox')).toBeNull();

    // Widening keeps the same player and a LIVE badge in the compact row.
    width.set(false);
    expect(within(player).queryByText('member-2', { exact: true })).toBeNull();
    expect(within(player).getByText('LIVE', { exact: true })).toBeTruthy();
    expect(call.getByRole('region', { name: 'Shared screen' })).toBe(player);
    width.set(true);
    expect(within(player).getByText('member-2', { exact: true })).toBeTruthy();
    fireEvent.click(call.getByRole('button', { name: 'Expand' }));

    redraw(twoStreams());
    const switcher = call.getByRole('combobox', { name: watching });
    expect(within(switcher).getAllByRole('option').map((option) => option.textContent)).toEqual(['member-2', 'member-1']);

    redraw(single);
    expect(call.queryByRole('combobox')).toBeNull();
    expect(call.getByRole('region', { name: 'Shared screen' })).toBe(player);
  });

  it.each([false, true])('recovers focus in the header when the other stream stops (compact: %s)', (compact) => {
    widthOf(true);
    const state = inVoice({ watched: new Set([9]), focusedShare: 9 });
    const { client, view } = streamsPanel(state, twoStreams());
    const call = within(callRegion());
    if (compact) fireEvent.click(call.getByRole('button', { name: 'Compact' }));
    const player = call.getByRole('region', { name: 'Shared screen' });
    const switcher = call.getByRole('combobox', { name: "Watching member-2's screen" });
    switcher.focus();
    expect(document.activeElement).toBe(switcher);

    view.rerender(<Live state={state} snapshot={{ kind: 'presence', presence: roomWith([], 9) }} client={client} allowed />);

    expect(call.queryByRole('combobox')).toBeNull();
    expect(call.getByRole('region', { name: 'Shared screen' })).toBe(player);
    expect(document.activeElement).toBe(call.getByRole('button', { name: compact ? 'Expand' : 'Back to grid' }));
  });

  it('Watch focuses the stream and moves keyboard focus onto its stage, and Escape from there returns to the grid', () => {
    widthOf(true);
    const { client } = panel(inVoice(), { sharer: 9 });
    fireEvent.click(within(callRegion()).getByRole('button', { name: 'Watch stream' }));
    const share = within(callRegion()).getByRole('region', { name: 'Shared screen' });
    expect(share.closest('li')?.className).toBe('call-share main');
    // The Watch pressed went with the still card: focus is on the stage, so
    // the next key is the view's.
    expect(document.activeElement).toBe(share.closest('li'));
    const at = document.activeElement;
    if (at === null) throw new Error('no focus');
    fireEvent.keyDown(at, { key: 'Escape' });
    expect(client.snapshot().focusedShare).toBeNull();
    expect(share.closest('li')?.className).toBe('call-share');
  });

  it('a desktop watching two streams that becomes narrow keeps the focused one, focused, and lets the other go', () => {
    const width = widthOf(false);
    const { client } = streamsPanel(inVoice({ watched: new Set([8, 9]), focusedShare: 9 }), twoStreams());
    expect(screen.getAllByRole('region', { name: 'Shared screen' })).toHaveLength(2);
    width.set(true);
    expect([...client.snapshot().watched]).toEqual([9]);
    expect(client.snapshot().focusedShare).toBe(9);
    expect(screen.getAllByRole('region', { name: 'Shared screen' })).toHaveLength(1);
    expect(screen.getByRole('region', { name: "member-1's stream" })).toBeTruthy();
  });

  it('with nothing focused, becoming narrow keeps the first watched stream in claim order and focuses it', () => {
    const width = widthOf(false);
    const { client } = streamsPanel(inVoice({ watched: new Set([9, 8]) }), twoStreams());
    width.set(true);
    // 9's claim started first (roomWith), so 9 is kept.
    expect([...client.snapshot().watched]).toEqual([9]);
    expect(client.snapshot().focusedShare).toBe(9);
    // Back on a desktop, nothing changes by itself.
    width.set(false);
    expect([...client.snapshot().watched]).toEqual([9]);
  });
});

describe('focus when a stream is let go', () => {
  it('Stop watching the focused stream with video on puts focus on its Watch, not on Hide video', () => {
    panel(inVoice({ viewing: true, watched: new Set([9]) }), { cameras: [8], sharer: 9 });
    const share = within(callRegion()).getByRole('region', { name: 'Shared screen' });
    fireEvent.click(within(share).getByRole('button', { name: "Focus member-2's screen" }));
    expect(share.closest('li')?.className).toBe('call-share main');
    const stop = within(share).getByRole('button', { name: 'Stop watching' });
    stop.focus();
    fireEvent.click(stop);
    expect(listClass()).not.toBe('call-grid focus');
    const watch = within(within(callRegion()).getByRole('region', { name: "member-2's stream" })).getByRole('button', { name: 'Watch stream' });
    expect(document.activeElement).toBe(watch);
  });

  it('without video asked for, a focused stream that ends leaves focus on the first control left, there being no Hide video', () => {
    const state = inVoice({ watched: new Set([9]) });
    const { client, view } = streamsPanel(state, twoStreams());
    expect(within(callRegion()).queryByRole('button', { name: 'Hide video' })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: "Focus member-2's screen" }));
    act(() => {
      client.watchStream(9, false);
    });
    // 9's stream ends; 8's is still live, not watched.
    const eightOnly = roomWith([], null);
    const eight = eightOnly.rooms[0]?.participants.find((p) => p.principal_id === 8);
    if (eight === undefined) throw new Error('missing participant');
    Object.assign(eight, { sharing: true, share_started_at: '2026-10-16T00:01:00.000Z' });
    view.rerender(<Live state={state} snapshot={{ kind: 'presence', presence: eightOnly }} client={client} allowed />);
    expect(screen.queryByRole('region', { name: "member-2's stream" })).toBeNull();
    expect(document.activeElement).toBe(within(screen.getByRole('region', { name: "member-1's stream" })).getByRole('button', { name: 'Watch stream' }));
  });
});

describe('a focused stream that ends', () => {
  it('returns to the grid without the view changing the client while it draws', () => {
    const errors = vi.spyOn(console, 'error').mockImplementation(() => undefined);
    const state = inVoice({ viewing: true, watched: new Set([9]) });
    const { client, view } = streamsPanel(state, twoStreams());
    fireEvent.click(screen.getByRole('button', { name: "Focus member-2's screen" }));
    const focus = vi.spyOn(client, 'focusShare');
    expect(listClass()).toBe('call-grid focus');
    // The stream ends: presence no longer lists it, and the client lets the
    // watch go, and its focus with it (connection.ts follow).
    act(() => {
      client.watchStream(9, false);
    });
    view.rerender(<Live state={state} snapshot={{ kind: 'presence', presence: roomWith([], null) }} client={client} allowed />);
    expect(focus).not.toHaveBeenCalled();
    expect(listClass()).not.toBe('call-grid focus');
    expect(client.snapshot().focusedShare).toBeNull();
    expect(screen.queryByRole('region', { name: 'Shared screen' })).toBeNull();
    expect(errors).not.toHaveBeenCalled();
    errors.mockRestore();
  });
});

describe('the camera test', () => {
  it('shows a preview, "Preview: not sent", and stops the capture when it is taken away', async () => {
    const stops: string[] = [];
    const shown: (HTMLVideoElement | null)[] = [];
    const deps = {
      capture: () =>
        Promise.resolve({
          show: (el: HTMLVideoElement | null) => {
            shown.push(el);
          },
          stop: () => {
            stops.push('stop');
          },
        }),
    };
    const { unmount } = render(<CameraTest chosen="" choose={() => Promise.resolve('cam-1')} deps={deps} />);
    fireEvent.click(screen.getByRole('button', { name: 'Test camera' }));
    expect(await screen.findByText(previewNote)).toBeTruthy();
    await vi.waitFor(() => {
      expect(shown).toHaveLength(1);
    });
    expect(shown[0]?.className).toBe('mirrored');
    unmount();
    expect(stops).toEqual(['stop']);
  });

  it('a camera chosen while the test runs: the old capture stops, and the new camera is captured', async () => {
    const asked: (string | null)[] = [];
    const stopped: string[] = [];
    const deps = {
      capture: (choice: string | null) => {
        asked.push(choice);
        return Promise.resolve({
          show: () => undefined,
          stop: () => {
            stopped.push(choice ?? 'browser');
          },
        });
      },
    };
    let choice = 'cam-a';
    const choose = () => Promise.resolve(choice);
    const { rerender } = render(<CameraTest chosen={choice} choose={choose} deps={deps} />);
    fireEvent.click(screen.getByRole('button', { name: 'Test camera' }));
    await vi.waitFor(() => {
      expect(asked).toEqual(['cam-a']);
    });
    choice = 'cam-b';
    rerender(<CameraTest chosen={choice} choose={choose} deps={deps} />);
    await vi.waitFor(() => {
      expect(asked).toEqual(['cam-a', 'cam-b']);
    });
    expect(stopped).toEqual(['cam-a']);
  });

  it('a chosen camera that is not connected is said, and nothing is captured: never another camera', async () => {
    let asked = 0;
    const deps = {
      capture: () => {
        asked++;
        return Promise.reject(new Error('not to be asked'));
      },
    };
    render(<CameraTest chosen="" choose={() => Promise.resolve(false)} deps={deps} />);
    fireEvent.click(screen.getByRole('button', { name: 'Test camera' }));
    expect(await screen.findByText('Your chosen camera is not connected.')).toBeTruthy();
    expect(asked).toBe(0);
  });

  it('a refused capture says why, and nothing is shown', async () => {
    const deps = { capture: () => Promise.reject(new DOMException('no', 'NotAllowedError')) };
    render(<CameraTest chosen="" choose={() => Promise.resolve(null)} deps={deps} />);
    fireEvent.click(screen.getByRole('button', { name: 'Test camera' }));
    expect(await screen.findByText("The browser blocked the camera. Allow it in this site's settings.")).toBeTruthy();
    expect(screen.queryByText(previewNote)).toBeNull();
  });
});

// The camera on a phone (C7, design §8, ADR-015 O9-O11): in the phone layout
// under Chat and Channels the section is the strip, which draws no call view
// and receives no video; "Camera on" is in its state button, from the local
// track alone.
describe('the phone strip with the camera (C7)', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  function stripOf(state: VoiceState, opens: (() => void) | null, { cameras = [8], sharer = null as number | null } = {}, viewed = 'general', onOpen: (name: string) => void = () => undefined) {
    const client = newClient();
    const shown = vi.spyOn(client, 'showVideo');
    const page = (next: VoiceState, opening: (() => void) | null) => (
      <VoiceStrip.Provider value={opening}>
        <Live state={next} snapshot={{ kind: 'presence', presence: roomWith(cameras, sharer) }} client={client} allowed viewed={viewed} onOpen={onOpen} />
      </VoiceStrip.Provider>
    );
    watchAs(client, state);
    const { rerender } = render(page(state, opens));
    return {
      shown,
      client,
      voice: screen.getByRole('region', { name: 'Voice' }),
      redraw: (next: VoiceState, opening: (() => void) | null) => {
        watchAs(client, next);
        rerender(page(next, opening));
      },
    };
  }

  it('draws no call view and no camera tile under Chat and Channels, and is back in Voice with no tap', () => {
    const open = inVoice({ viewing: true, cameraTrack: 'published', camera: { kind: 'sending' }, cameraTracks: new Set([8]) });
    const { redraw, shown } = stripOf(open, () => undefined);
    expect(screen.queryByRole('region', { name: 'Video call' })).toBeNull();
    expect(screen.queryByLabelText("member-1's camera")).toBeNull();
    expect(shown).toHaveBeenLastCalledWith(false);
    redraw(open, null);
    expect(screen.getByRole('region', { name: 'Video call' })).toBeTruthy();
    expect(shown).toHaveBeenLastCalledWith(true);
    // And away again: the person's choice to view is kept, not asked again.
    redraw(open, () => undefined);
    expect(screen.queryByRole('region', { name: 'Video call' })).toBeNull();
    expect(shown).toHaveBeenLastCalledWith(false);
  });

  it('keeps a watched share on the stage under Chat and Channels: the share alone, no cameras', () => {
    widthOf(true);
    const open = inVoice({ viewing: true, watched: new Set([9]), focusedShare: 9 });
    stripOf(open, () => undefined, { cameras: [8], sharer: 9 });
    const share = screen.getByRole('region', { name: 'Shared screen' });
    const stop = within(share).getByRole('button', { name: 'Stop watching' });
    expect(share.querySelector('header')?.contains(stop)).toBe(true);
    expect(screen.queryByRole('region', { name: 'Video call' })).toBeNull();
    expect(screen.queryByLabelText("member-1's camera")).toBeNull();
    expect(screen.queryByRole('listitem')).toBeNull();
  });

  it('shows the compact context and VoiceState statuses under Chat, keeps the player, and announces every toggle once', () => {
    widthOf(true);
    const opened = vi.fn();
    const open = inVoice({ phase: 'reconnecting', viewing: true, watched: new Set([9]), focusedShare: 9, cameraTrack: 'published', camera: { kind: 'sending' }, speaking: new Set([8]), muted: true, deafened: true });
    // Compact is the Voice view's header's: under Chat the expanded stage is
    // the stream alone, and the log keeps its room (issue #1028).
    const { client, redraw } = stripOf(open, null, { cameras: [8], sharer: 9 }, 'elsewhere', opened);
    const share = screen.getByRole('region', { name: 'Shared screen' });
    const video = within(share).getByLabelText("member-2's screen");
    const item = video.closest('li');
    const inView = client.snapshot();
    fireEvent.click(within(screen.getByRole('region', { name: 'Video call' })).getByRole('button', { name: 'Compact' }));
    expect(client.snapshot()).toBe(inView);
    expect(screen.getAllByText('Call view compact.')).toHaveLength(1);
    redraw(open, () => undefined);
    expect(screen.queryByRole('region', { name: 'Video call' })).toBeNull();
    const before = client.snapshot();
    const header = () => {
      const found = document.querySelector('.call-stage.compact .call-head');
      if (!(found instanceof HTMLElement)) throw new Error('no compact phone header');
      return found;
    };
    for (const words of ['Sharing: member-2', 'Speaking: member-1', 'Reconnecting', 'Sending video', 'Muted: not sending', 'Deafened (you hear no one, and you are muted).', 'Waiting for the picture']) {
      expect(header().textContent).toContain(words);
    }
    // The microphone is no chip any more (issue #2198); the tooltip keeps it.
    expect(header().textContent).not.toContain('Microphone in use');
    expect(header().querySelector('.voice-sub')?.getAttribute('title')).toContain('Microphone in use');
    fireEvent.click(within(header()).getByRole('button', { name: '#general' }));
    expect(opened).toHaveBeenCalledExactlyOnceWith('general');
    expect(client.snapshot()).toBe(before);
    expect(screen.getByLabelText("member-2's screen")).toBe(video);
    expect(video.closest('li')).toBe(item);
    expect(screen.getAllByRole('button', { name: 'Expand' })).toHaveLength(1);
    fireEvent.click(within(header()).getByRole('button', { name: 'Expand' }));
    expect(screen.getAllByText('Call view expanded.')).toHaveLength(1);
    expect(screen.getByLabelText("member-2's screen")).toBe(video);
    expect(video.closest('li')).toBe(item);
    // Expanded under Chat, the stage is the stream alone: no toggle, no head.
    expect(screen.queryByRole('button', { name: 'Compact' })).toBeNull();
    expect(document.querySelector('.call-head')).toBeNull();
    expect(client.snapshot()).toBe(before);
    redraw(open, null);
    const again = client.snapshot();
    fireEvent.click(within(screen.getByRole('region', { name: 'Video call' })).getByRole('button', { name: 'Compact' }));
    expect(screen.getAllByText('Call view compact.')).toHaveLength(1);
    expect(screen.getByLabelText("member-2's screen")).toBe(video);
    expect(video.closest('li')).toBe(item);
    expect(client.snapshot()).toBe(again);
  });

  it('says "Camera on" in the state button from the local track, and still opens the Voice view', () => {
    let opened = 0;
    const { voice, redraw } = stripOf(inVoice({ cameraTrack: 'published', camera: { kind: 'sending' } }), () => {
      opened++;
    });
    const button = within(voice).getByRole('button', { name: /Camera on/ });
    // What a screen reader reads: its "Sending", drawn only while Hold to
    // talk sends, is hidden from it (#2691).
    const read = (b: Element) => {
      const copy = b.cloneNode(true) as Element;
      copy.querySelectorAll('[aria-hidden="true"]').forEach((hidden) => { hidden.remove(); });
      return b.getAttribute('aria-label') ?? copy.textContent;
    };
    expect(read(button)).toBe('Camera on in #general');
    expect(button.querySelector('.camera-on svg')).not.toBeNull();
    // Still four controls and the state button, no fifth.
    expect(Array.from(voice.querySelectorAll('.voice-row button'), read)).toEqual(['Camera on in #general', 'Hold to talk', 'Open mic', 'Mute', 'Leave voice']);
    fireEvent.click(button);
    expect(opened).toBe(1);
    // A capture not yet sent is in use too (the device is on either way).
    redraw(inVoice({ cameraTrack: 'captured', camera: { kind: 'claiming' } }), () => undefined);
    expect(within(voice).getByRole('button', { name: /Camera on/ })).toBeTruthy();
    // Still read out when the connection is not up.
    redraw(inVoice({ phase: 'reconnecting', cameraTrack: 'captured', camera: { kind: 'resuming' } }), () => undefined);
    expect(within(voice).getByRole('button', { name: /Camera on, Reconnecting/ })).toBeTruthy();
  });

  it('never says "Camera on" because presence shows this person holding a camera', () => {
    const { voice } = stripOf(inVoice({ cameraTrack: 'none' }), () => undefined, { cameras: [7, 8] });
    expect(within(voice).getByRole('button', { name: 'In voice in #general' })).toBeTruthy();
    expect(voice.textContent).not.toContain('Camera on');
  });
});

// A hidden page stops the camera test on a phone (O9), and a desktop's keeps
// going.
describe('the camera test on a hidden page', () => {
  function hidden(phone: boolean) {
    vi.stubGlobal(
      'matchMedia',
      vi.fn(() => ({ matches: phone, addEventListener: () => undefined, removeEventListener: () => undefined })),
    );
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'hidden' });
    act(() => {
      document.dispatchEvent(new Event('visibilitychange'));
    });
  }
  afterEach(() => {
    vi.unstubAllGlobals();
    Reflect.deleteProperty(document, 'visibilityState');
  });
  const deps = (stops: string[], profiles: string[]) => ({
    capture: (_choice: string | null, profile: string) => {
      profiles.push(profile);
      return Promise.resolve({
        show: () => undefined,
        stop: () => {
          stops.push('stop');
        },
      });
    },
  });

  it('stops on a phone, and starts nothing when the page shows again', async () => {
    const stops: string[] = [];
    const profiles: string[] = [];
    vi.stubGlobal('matchMedia', vi.fn(() => ({ matches: true, addEventListener: () => undefined, removeEventListener: () => undefined })));
    render(<CameraTest chosen="" choose={() => Promise.resolve(null)} deps={deps(stops, profiles)} />);
    fireEvent.click(screen.getByRole('button', { name: 'Test camera' }));
    expect(await screen.findByText(previewNote)).toBeTruthy();
    // Chosen as it starts: a phone's profile.
    expect(profiles).toEqual(['phone']);
    hidden(true);
    expect(stops).toEqual(['stop']);
    expect(screen.queryByText(previewNote)).toBeNull();
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'visible' });
    act(() => {
      document.dispatchEvent(new Event('visibilitychange'));
    });
    expect(profiles).toEqual(['phone']);
    expect(screen.queryByText(previewNote)).toBeNull();
  });

  it('keeps going on a desktop', async () => {
    const stops: string[] = [];
    const profiles: string[] = [];
    vi.stubGlobal('matchMedia', vi.fn(() => ({ matches: false, addEventListener: () => undefined, removeEventListener: () => undefined })));
    render(<CameraTest chosen="" choose={() => Promise.resolve(null)} deps={deps(stops, profiles)} />);
    fireEvent.click(screen.getByRole('button', { name: 'Test camera' }));
    expect(await screen.findByText(previewNote)).toBeTruthy();
    expect(profiles).toEqual(['desktop']);
    hidden(false);
    expect(stops).toEqual([]);
    expect(screen.getByText(previewNote)).toBeTruthy();
  });
});

describe('the persistent call workspace (issue #1498)', () => {
  it('Compact and Expand keep the share item and video, call no subscription or attachment method, and keep focus on the toggle', () => {
    const { client } = panel(inVoice({ viewing: true, watched: new Set([9]), cameraTrack: 'published', cameraTracks: new Set([8]) }), { cameras: [8], sharer: 9 });
    const call = callRegion();
    const video = within(call).getByLabelText("member-2's screen");
    const item = video.closest('li');
    const watch = vi.spyOn(client, 'watchStream');
    const view = vi.spyOn(client, 'viewVideo');
    const attachStream = vi.spyOn(client, 'attachStream');
    const attachCamera = vi.spyOn(client, 'attachCamera');
    const toggle = within(call).getByRole('button', { name: 'Compact', pressed: false });
    toggle.focus();
    fireEvent.click(toggle);
    expect(call.classList.contains('compact')).toBe(true);
    expect(within(call).getByLabelText("member-2's screen")).toBe(video);
    expect(video.closest('li')).toBe(item);
    expect(toggle).toBe(within(call).getByRole('button', { name: 'Expand', pressed: true }));
    expect(document.activeElement).toBe(toggle);
    expect(said()).toBe('Call view compact.');
    fireEvent.click(toggle);
    expect(call.classList.contains('compact')).toBe(false);
    expect(within(call).getByLabelText("member-2's screen")).toBe(video);
    expect(video.closest('li')).toBe(item);
    expect(toggle).toBe(within(call).getByRole('button', { name: 'Compact', pressed: false }));
    expect(document.activeElement).toBe(toggle);
    expect(said()).toBe('Call view expanded.');
    for (const spy of [watch, view, attachStream, attachCamera]) expect(spy).not.toHaveBeenCalled();
  });

  it('hands a share its focus action only in the open call view, never in the closed one (issue #2187)', () => {
    const client = newClient();
    const focus: (((() => void) | undefined))[] = [];
    const tiles: Tile[] = [
      { principal: 9, name: 'member-2', me: false, camera: false, kind: 'share', watched: true, render: (f) => { focus.push(f); return <section>Shared screen</section>; } },
    ];
    const { rerender } = render(<CallView client={client} state={inVoice({ viewing: true })} tiles={tiles} hidden={0} open />);
    expect(focus.at(-1)).toBeTypeOf('function');
    rerender(<CallView client={client} state={inVoice({ viewing: false })} tiles={tiles} hidden={0} open={false} />);
    expect(focus.at(-1)).toBeUndefined();
  });

  it('names the voice channel, sharer and speaker in both layouts; the channel button only opens the channel', () => {
    const client = newClient();
    const opened = vi.fn();
    const tiles: Tile[] = [
      tile(8, 'member-1', false),
      { principal: 9, name: 'member-2', me: false, camera: false, kind: 'share', watched: true, render: () => <section>Shared screen</section> },
    ];
    render(<CallView client={client} state={inVoice({ viewing: true, speaking: new Set([8]) })} tiles={tiles} hidden={0} open viewed="elsewhere" onOpen={opened} nameOf={(id) => people.get(id)?.name ?? `Member ${String(id)}`} />);
    const header = () => callRegion().querySelector('.call-head')?.textContent ?? '';
    expect(header()).toContain('#general');
    expect(header()).toContain('Sharing: member-2');
    expect(header()).toContain('Speaking: member-1');
    // One line that may be cut short: its title holds all of it, and its
    // parts are spaced apart for a screen reader.
    const context = callRegion().querySelector('.call-context');
    expect(context?.getAttribute('title')).toBe('#general · Sharing: member-2 · Speaking: member-1');
    expect(context?.textContent).toBe('#general Sharing: member-2 Speaking: member-1');
    const before = client.snapshot();
    fireEvent.click(within(callRegion()).getByRole('button', { name: '#general' }));
    expect(opened).toHaveBeenCalledWith('general');
    expect(client.snapshot()).toBe(before);
    fireEvent.click(within(callRegion()).getByRole('button', { name: 'Compact' }));
    expect(header()).toContain('#general');
    expect(header()).toContain('Sharing: member-2');
    expect(header()).toContain('Speaking: member-1');
    expect(callRegion().querySelector('.call-head .voice-sub')?.getAttribute('title')).toBe('Microphone in use · Push to talk: not sending');
  });
});
