// The picture of a principal where only their id is known (issue #3763): what
// the one source answers and when it reads the directory, and that each place
// draws it. fetch and the picture's own checks are stubbed: no network.
import { act, cleanup, render, waitFor } from '@testing-library/react';
import type { ReactNode } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import * as api from './api';
import { ChannelList } from './ChannelList';
import { DmProvider } from './dm/DmContext';
import { DmInbox } from './dm/DmInbox';
import { DmPeerHeading, DmTranscript } from './dm/DmTranscript';
import { conversation, fake, me } from './dm/testkit';
import * as image from './image';
import { Face, Pictures, usePictures } from './pictures';
import type { ServerMemberV1 } from './schema/generated';
import { clearAvatars } from './useAvatar';
import type { Person } from './useLiveChannel';
import { CallView, type Tile } from './voice/CallView';
import { initialVoice, VoiceClient } from './voice/connection';
import { FakeClock } from './voice/fakes';
import { Roster } from './voice/VoicePanel';

type Directory = Awaited<ReturnType<typeof api.directoryMembers>>;

const directory = vi.fn<() => Promise<Directory>>();
const picture = vi.fn<typeof api.fetchAvatar>();
vi.mock('./api', async (original) => ({
  ...await original<typeof import('./api')>(),
  directoryMembers: () => directory(),
  fetchAvatar: (...args: Parameters<typeof api.fetchAvatar>) => picture(...args),
}));

const listing = (hashes: Record<number, string | undefined>): Directory => ({
  ok: true,
  value: { members: Object.entries(hashes).map(([id, sha]): ServerMemberV1 => ({ id: Number(id), kind: 'human', name: `p${id}`, created_at: '2026-10-14T10:42:00Z', ...(sha === undefined ? {} : { avatar_sha256: sha }) })) },
});

beforeEach(() => {
  let next = 0;
  directory.mockReset().mockResolvedValue(listing({ 5: 'five', 8: 'eight', 9: undefined }));
  picture.mockReset().mockImplementation(() => Promise.resolve({ ok: true, value: new Blob(['picture']) }));
  vi.spyOn(image, 'validateImage').mockResolvedValue({ ok: true, value: { format: 'png', width: 4, height: 4 } });
  vi.stubGlobal('URL', class extends URL {
    static override createObjectURL = () => `blob:picture-${String(++next)}`;
    static override revokeObjectURL = () => undefined;
  });
});
afterEach(() => {
  cleanup();
  clearAvatars();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

interface Page {
  readonly viewer?: number | null;
  readonly own?: string | null;
  readonly people?: ReadonlyMap<number, Person>;
  readonly tick?: number;
  readonly reachable?: boolean;
  readonly onUnauthorized?: () => void;
}
const nobody: ReadonlyMap<number, Person> = new Map();
const signedOut = () => undefined;

function Page({ viewer = me, own = 'mine', people = nobody, tick = 0, reachable = true, onUnauthorized = signedOut, children }: Page & { readonly children: ReactNode }) {
  return <Pictures.Provider value={usePictures({ viewer, avatar: own, people, tick, reachable, onUnauthorized })}>{children}</Pictures.Provider>;
}

const settle = () => act(async () => { for (let i = 0; i < 10; i++) await Promise.resolve(); });
// The hashes asked for, in order: "id:hash".
const asked = () => picture.mock.calls.map(([id, sha]) => `${String(id)}:${sha}`);

describe('where a picture comes from', () => {
  const faces = (ids: readonly number[], page: Page = {}) => <Page {...page}>{ids.map((id) => <Face key={id} id={id} name={`p${String(id)}`} />)}</Page>;
  const drawn = (root: Element) => [...root.querySelectorAll('.avatar')].map((a) => (a.querySelector('img') === null ? 'letter' : 'picture'));
  const open = new Map<number, Person>([[me, { name: 'ada', kind: 'human', avatar: null }], [8, { name: 'bea', kind: 'human', avatar: 'open' }], [9, { name: 'cyd', kind: 'human', avatar: null }]]);

  it('is whoami for the viewer and the open channel for its members, with no read of the directory', async () => {
    const { container } = render(faces([me, 8, 9], { people: open }));
    await settle();
    expect(asked()).toEqual([`${String(me)}:mine`, '8:open']);
    expect(drawn(container)).toEqual(['picture', 'picture', 'letter']);
    expect(directory).not.toHaveBeenCalled();
  });

  it('is the directory for everybody else, read once however many there are', async () => {
    const { container, rerender } = render(faces([5, 8]));
    expect(drawn(container)).toEqual(['letter', 'letter']);
    await settle();
    rerender(faces([5, 8, 9, 77]));
    await settle();
    expect(directory).toHaveBeenCalledOnce();
    expect(drawn(container)).toEqual(['picture', 'picture', 'letter', 'letter']);
    // 77 is not in it: somebody the viewer may not know is never asked for.
    expect(asked()).toEqual(['5:five', '8:eight']);
  });

  it('is not read while nobody is drawn who needs it, nor while the page is cut off or signed out', async () => {
    const { rerender } = render(faces([]));
    await settle();
    rerender(faces([5], { reachable: false }));
    await settle();
    rerender(faces([5], { viewer: null }));
    await settle();
    expect(directory).not.toHaveBeenCalled();
    rerender(faces([5]));
    await settle();
    expect(directory).toHaveBeenCalledOnce();
  });

  it('follows a change and a removal when the server says the directory changed', async () => {
    const { container, rerender } = render(faces([5]));
    await settle();
    directory.mockResolvedValue(listing({ 5: 'newer' }));
    rerender(faces([5], { tick: 1 }));
    await settle();
    expect(asked()).toEqual(['5:five', '5:newer']);
    expect(container.querySelector('img')?.getAttribute('src')).toBe('blob:picture-2');
    directory.mockResolvedValue(listing({ 5: undefined }));
    rerender(faces([5], { tick: 2 }));
    await settle();
    expect(drawn(container)).toEqual(['letter']);
    expect(directory).toHaveBeenCalledTimes(3);
  });

  it('reads again once the page is connected again: no signal says what changed meanwhile', async () => {
    const { rerender } = render(faces([5]));
    await settle();
    rerender(faces([5], { reachable: false }));
    directory.mockResolvedValue(listing({ 5: 'newer' }));
    rerender(faces([5]));
    await settle();
    expect(asked()).toEqual(['5:five', '5:newer']);
  });

  it('takes the open channel’s list over the directory, removed pictures too', async () => {
    const { container, rerender } = render(faces([8, 9]));
    await settle();
    expect(asked()).toEqual(['8:eight']);
    rerender(faces([8, 9], { people: new Map<number, Person>([[8, { name: 'bea', kind: 'human', avatar: null }], [9, { name: 'cyd', kind: 'human', avatar: 'new' }]]) }));
    await settle();
    expect(drawn(container)).toEqual(['letter', 'picture']);
  });

  it('shows the initial where the directory can’t be read, and passes a 401 on', async () => {
    const onUnauthorized = vi.fn();
    directory.mockResolvedValue({ ok: false, failure: 'network' });
    const { container, rerender } = render(faces([5], { onUnauthorized }));
    await settle();
    expect(drawn(container)).toEqual(['letter']);
    expect(directory).toHaveBeenCalledOnce();
    expect(onUnauthorized).not.toHaveBeenCalled();
    directory.mockResolvedValue({ ok: false, failure: 'unauthorized' });
    rerender(faces([5], { onUnauthorized, tick: 1 }));
    await settle();
    expect(onUnauthorized).toHaveBeenCalledOnce();
  });

  it('keeps nothing of one account for the next, an answer on its way included', async () => {
    let answer: (value: Directory) => void = () => undefined;
    directory.mockReturnValueOnce(new Promise((resolve) => { answer = resolve; }));
    const { rerender } = render(faces([5]));
    await settle();
    directory.mockResolvedValue(listing({}));
    rerender(faces([5], { viewer: 4 }));
    await settle();
    answer(listing({ 5: 'five' }));
    await settle();
    expect(directory).toHaveBeenCalledTimes(2);
    expect(asked()).toEqual([]);
  });
});

const call = (tile: Tile) => {
  const client = new VoiceClient({
    clock: new FakeClock(), random: () => 0.5, createSession: () => new Promise(() => undefined), report: () => Promise.resolve('ok'),
    newRoom: () => { throw new Error('no room in this test'); }, claimShare: () => new Promise(() => undefined), stopShare: () => Promise.resolve(),
  });
  return <CallView client={client} state={{ ...initialVoice, mode: 'ptt', phase: 'connected', channel: 'general', viewing: true }} tiles={[tile]} hidden={0} open />;
};

it('is the viewer’s own on their own tile with the camera off', async () => {
  const { container } = render(<Page>{call({ principal: me, name: 'You', me: true, camera: false })}</Page>);
  await waitFor(() => { expect(container.querySelector('.call-off img')).not.toBeNull(); });
  expect(asked()).toEqual([`${String(me)}:mine`]);
});

// Person 5 is "Grace" in the fixtures of the direct messages.
describe.each<{ readonly place: string; readonly at: string; readonly ui: () => ReactNode }>([
  {
    place: 'the people under a voice channel',
    at: '.in-voice-people .voice-person-face',
    ui: () => <ChannelList channels={[{ id: 1, name: 'general', created_at: '2026-10-14T10:42:00Z' }]} selected={null} unread={new Map()} occupancy={new Map([[1, { count: 1, people: [5] }]])} voiceNames={new Map([[5, 'Grace']])} viewer={me} onOpen={() => undefined} />,
  },
  {
    place: 'the voice panel’s list, joined or not',
    at: '.voice-roster .face',
    ui: () => <Roster roster={[{ principal: 5, transmitting: false, camera: false, sharing: false, sharingAudio: false, joinedAt: '2026-10-18T00:00:00Z' }]} people={new Map([[5, { name: 'Grace', kind: 'human' }]])} viewer={me} elsewhere={false} speaking={new Set()} volumes={new Map()} />,
  },
  {
    place: 'a tile with the camera off',
    at: '.call-off',
    ui: () => call({ principal: 5, name: 'Grace', me: false, camera: false }),
  },
  { place: 'the direct messages', at: '.dm-row', ui: () => <DmProvider api={fake().api} scope="https://a.example|3" me={me}><DmInbox /></DmProvider> },
  { place: 'a conversation’s header', at: '.dm-header', ui: () => <header className="dm-header"><DmPeerHeading conversation={conversation()} /></header> },
  { place: 'the other person’s direct messages', at: '.dm-message', ui: () => <DmTranscript conversationId={12} api={fake().api} scope="https://a.example|3" viewer={me} draft="" onDraft={() => undefined} /> },
])('$place', ({ at, ui }) => {
  const avatar = (root: Element) => [...root.querySelectorAll(`${at} .avatar`)].find((a) => a.classList.contains('hue-5')) ?? null;

  it('has the picture, the letter without one, and follows a change', async () => {
    const drawn = ui();
    const { container, rerender } = render(<Page>{drawn}</Page>);
    await waitFor(() => { expect(avatar(container)?.querySelector('img')?.getAttribute('src')).toBe('blob:picture-1'); });
    expect(avatar(container)?.hasAttribute('data-initial')).toBe(false);
    directory.mockResolvedValue(listing({ 5: 'newer' }));
    rerender(<Page tick={1}>{drawn}</Page>);
    await waitFor(() => { expect(avatar(container)?.querySelector('img')?.getAttribute('src')).toBe('blob:picture-2'); });
    directory.mockResolvedValue(listing({}));
    rerender(<Page tick={2}>{drawn}</Page>);
    await waitFor(() => { expect(avatar(container)?.getAttribute('data-initial')).toBe('G'); });
    expect(avatar(container)?.querySelector('img')).toBeNull();
    expect(asked()).toEqual(['5:five', '5:newer']);
  });

  it('has the letter for somebody the viewer may not know', async () => {
    directory.mockResolvedValue(listing({ 8: 'eight' }));
    const { container } = render(<Page>{ui()}</Page>);
    await waitFor(() => { expect(directory).toHaveBeenCalledOnce(); });
    await settle();
    expect(avatar(container)?.getAttribute('data-initial')).toBe('G');
    expect(picture).not.toHaveBeenCalled();
  });
});
