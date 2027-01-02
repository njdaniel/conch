// The translation client's rules (issue #2837, docs/design/chat-translation.md
// §4.5, §6.2, §7): what the page asks, which answers it applies, and what a
// reset drops. No network, no browser, no conchd: the API, the person stream
// and the clock are the fakes of fakes.ts.
import { describe, expect, it } from 'vitest';
import { MAX_TRANSLATE_BATCH, TRANSLATION_AUTO_MAX_ATTEMPTS, type MessageTranslationV1 } from '../schema/generated';
import { keyOf, placeKey, type TranslationPlace } from './client';
import { general, item, random, revision, rig, settingsFor, settle, type Rig } from './fakes';

async function started(setup?: Parameters<typeof rig>[0]): Promise<Rig> {
  const r = rig(setup);
  await r.client.start();
  await settle();
  return r;
}

const key = keyOf(general, 1);

describe('with no provider (ADR-002)', () => {
  it('reads the settings once and then asks nothing, subscribes to nothing and offers nothing', async () => {
    const r = await started((api) => { api.settingsAnswer = { ok: false, failure: 'unavailable' }; });
    expect(r.client.getSnapshot().status).toBe('unavailable');
    expect(r.client.enabled).toBe(false);
    expect(r.hub.subscribers.size).toBe(0);
    r.client.translate(general, 1, revision);
    r.client.observe(general, 1, revision);
    r.clock.advance(60_000);
    await settle();
    expect(r.api.sent).toEqual([]);
    expect(r.api.settingsReads).toBe(1);
  });

  it('with the server switch off draws nothing either', async () => {
    const r = await started((api) => { api.settingsAnswer = { ok: true, value: settingsFor('p1', 1, { enabled: false }) }; });
    expect(r.client.enabled).toBe(false);
    r.client.translate(general, 1, revision);
    await settle();
    expect(r.api.sent).toEqual([]);
  });
});

describe("the provider's language list", () => {
  it('is read again shortly while the server has not yet read it, and no more once it has', async () => {
    const r = await started((api) => { api.settingsAnswer = { ok: true, value: settingsFor('p1', 1, { languages: [] }) }; });
    expect(r.api.settingsReads).toBe(1);
    r.api.settingsAnswer = { ok: true, value: settingsFor() };
    r.clock.advance(2_000);
    await settle();
    expect(r.api.settingsReads).toBe(2);
    expect(r.client.getSnapshot().settings?.languages?.length).toBeGreaterThan(0);
    r.clock.advance(120_000);
    await settle();
    expect(r.api.settingsReads).toBe(2);
  });

  it('until it is read, an explicit request goes to the reader\'s own language', async () => {
    const r = await started((api) => { api.settingsAnswer = { ok: true, value: settingsFor('p1', 1, { languages: [] }) }; api.prefsAnswer = { auto: false, disclosure_ack_provider_id: 'p1' }; });
    r.client.translate(general, 1, revision);
    await settle();
    expect(r.api.last().request.target).toBe('en');
  });

  it('gives up after a few reads when the provider never lists any', async () => {
    const r = await started((api) => { api.settingsAnswer = { ok: true, value: settingsFor('p1', 1, { languages: [] }) }; });
    for (let i = 0; i < 10; i++) {
      r.clock.advance(60_000);
      await settle();
    }
    expect(r.api.settingsReads).toBe(6);
  });
});

describe('matching an answer to the outstanding request (design §4.5)', () => {
  async function asked(): Promise<Rig> {
    const r = await started();
    r.client.translate(general, 1, revision);
    await settle();
    return r;
  }

  const wrong: readonly [string, (good: MessageTranslationV1) => MessageTranslationV1][] = [
    ['another request_id', (g) => ({ ...g, request_id: 'someone-else' })],
    ['another kind (a DM sharing the id)', (g) => {
      const dm: MessageTranslationV1 = { ...g, kind: 'dm', conversation_id: 7 };
      delete dm.channel_id;
      return dm;
    }],
    ['another channel', (g) => ({ ...g, channel_id: 8 })],
    ['another revision (an older text)', (g) => ({ ...g, revision: revision - 1 })],
    ['another target', (g) => ({ ...g, target: 'fr' })],
  ];

  it.each(wrong)('drops an answer with %s', async (_name, spoil) => {
    const r = await asked();
    const good = item(r.api.last(), 1);
    expect(r.client.apply(spoil(good))).toBe(false);
    r.hub.ready(spoil(good));
    expect(r.client.getSnapshot().entries.get(key)?.answer?.state).toBe('pending');
    // The right one still lands.
    expect(r.client.apply(good)).toBe(true);
    expect(r.client.getSnapshot().entries.get(key)?.answer?.state).toBe('translated');
  });

  it('applies the frame for a pending item, and a late pending for the same request after it is dropped', async () => {
    const r = await started((api) => {
      // The POST's answer arrives after the frame.
      api.answer = () => ({ ok: false, failure: 'network' });
    });
    r.client.translate(general, 1, revision);
    const sent = r.api.last();
    r.hub.ready(item(sent, 1));
    expect(r.client.getSnapshot().entries.get(key)?.answer?.state).toBe('translated');
    expect(r.client.apply(item(sent, 1, { state: 'pending' }))).toBe(false);
    expect(r.client.getSnapshot().entries.get(key)?.answer?.state).toBe('translated');
  });

  it('matches not_found on everything but the revision, which it lacks', async () => {
    const r = await asked();
    const gone = item(r.api.last(), 1, { state: 'not_found' });
    expect(gone.revision).toBeUndefined();
    expect(r.client.apply(gone)).toBe(true);
  });

  it('replaces the outstanding request on a new one, so the abandoned answer cannot land', async () => {
    const r = await asked();
    const first = r.api.last();
    r.client.translate(general, 1, revision, 'fr');
    await settle();
    expect(r.client.apply(item(first, 1))).toBe(false);
    expect(r.client.apply(item(r.api.last(), 1))).toBe(true);
    expect(r.client.getSnapshot().entries.get(key)?.answer?.target).toBe('fr');
  });
});

// A direct conversation (issue #2838) that has the channel's own id, with a
// message that has the channel message's.
describe('direct messages', () => {
  const dm: TranslationPlace = { kind: 'dm', conversationId: 7 };

  it('are other messages than a channel\'s with the same ids: neither gets the other\'s answer', async () => {
    const r = await started();
    r.client.translate(general, 1, revision);
    const channel = r.api.last();
    r.client.translate(dm, 1, revision);
    const direct = r.api.last();
    await settle();
    expect([channel.place, direct.place]).toEqual([general, dm]);
    r.hub.ready(item(direct, 1));
    const state = (place: TranslationPlace) => r.client.getSnapshot().entries.get(keyOf(place, 1))?.answer?.state;
    expect([state(general), state(dm)]).toEqual(['pending', 'translated']);
    r.hub.ready(item(channel, 1));
    expect([state(general), state(dm)]).toEqual(['translated', 'translated']);
  });

  it.each<readonly [string, (good: MessageTranslationV1) => MessageTranslationV1]>([
    ['another conversation', (g) => ({ ...g, conversation_id: 8 })],
    ['a channel sharing the id', (g) => {
      const channel: MessageTranslationV1 = { ...g, kind: 'channel', channel_id: 7 };
      delete channel.conversation_id;
      return channel;
    }],
    ['both a conversation and a channel', (g) => ({ ...g, channel_id: 7 })],
  ])('drop an answer that names %s', async (_name, spoil) => {
    const r = await started();
    r.client.translate(dm, 1, revision);
    await settle();
    const good = item(r.api.last(), 1);
    expect(r.client.apply(spoil(good))).toBe(false);
    expect(r.client.apply(good)).toBe(true);
  });

  it.each(['dm', 'channel'] as const)('a %s reset drops that conversation only', async (scope) => {
    const r = await started();
    r.client.translate(general, 1, revision);
    r.client.translate(dm, 1, revision);
    await settle();
    r.hub.reset(scope, 'off', scope === 'dm' ? { conversation_id: 7 } : { channel_id: 7 });
    expect([...r.client.getSnapshot().entries.keys()]).toEqual([keyOf(scope === 'dm' ? general : dm, 1)]);
  });

  it('auto mode asks for them in a request of their own; translation_off there leaves the channel on', async () => {
    const r = await started((api) => {
      api.prefsAnswer = { auto: true, target: 'en', disclosure_ack_provider_id: 'p1' };
      api.answer = (s) => ({ ok: true, value: { translations: s.request.message_ids.map((id) => item(s, id, { state: s.place.kind === 'dm' ? 'translation_off' : 'pending' })) } });
    });
    r.client.observe(general, 1, revision);
    r.client.observe(dm, 1, revision);
    r.client.observe(dm, 2, revision);
    r.clock.advance(100);
    await settle();
    expect(r.api.sent.map((s) => [s.place, s.request.message_ids])).toEqual([[general, [1]], [dm, [1, 2]]]);
    expect(r.client.autoOn(placeKey(dm))).toBe(false);
    expect(r.client.autoOn(placeKey(general))).toBe(true);
  });
});

describe('resets (design §4.5, ADR-021)', () => {
  async function shownAndPending(): Promise<Rig> {
    const r = await started();
    r.hub.hello();
    await settle();
    r.client.translate(general, 1, revision);
    r.hub.ready(item(r.api.last(), 1));
    r.client.translate(general, 2, revision);
    r.client.translate(random, 3, revision);
    await settle();
    const snap = r.client.getSnapshot();
    expect(snap.entries.get(keyOf(general, 1))?.answer?.state).toBe('translated');
    expect(snap.entries.get(keyOf(general, 2))?.answer?.state).toBe('pending');
    return r;
  }

  it('a server reset drops every pending request and every shown translation', async () => {
    const r = await shownAndPending();
    const pendingRequest = r.api.last();
    r.hub.reset('server', 'off');
    expect(r.client.getSnapshot().entries.size).toBe(0);
    // A completion for a dropped request finds nothing to land on.
    expect(r.client.apply(item(pendingRequest, 3))).toBe(false);
  });

  it('a channel reset drops that channel only', async () => {
    const r = await shownAndPending();
    r.hub.reset('channel', 'off', { channel_id: 7 });
    const left = [...r.client.getSnapshot().entries.keys()];
    expect(left).toEqual([keyOf(random, 3)]);
  });

  it('provider_changed takes the new epoch, reads the settings again and wants the new disclosure', async () => {
    const r = await shownAndPending();
    r.api.settingsAnswer = { ok: true, value: settingsFor('p2', 2) };
    r.hub.reset('server', 'provider_changed', { provider_epoch: 2 });
    await settle();
    expect(r.client.getSnapshot().entries.size).toBe(0);
    expect(r.client.getSnapshot().settings?.provider_id).toBe('p2');
    expect(r.client.consented).toBe(false);
    r.client.translate(general, 1, revision);
    expect(r.client.getSnapshot().sheet?.kind).toBe('disclosure');
    const before = r.api.sent.length;
    await settle();
    expect(r.api.sent.length).toBe(before);
  });

  it('an answer naming another provider is a reset too', async () => {
    const r = await shownAndPending();
    r.api.settingsAnswer = { ok: true, value: settingsFor('p2', 2) };
    r.client.translate(general, 4, revision);
    const other = item(r.api.last(), 4, {}, 'p2');
    expect(r.client.apply(other)).toBe(false);
    await settle();
    expect(r.client.getSnapshot().entries.size).toBe(0);
    expect(r.client.getSnapshot().settings?.provider_id).toBe('p2');
  });

  it('a new epoch seen after a reconnect resets before asking anything again (A to B and back to A)', async () => {
    const r = await shownAndPending();
    r.hub.drop();
    // While away: A to B and back to A. Same provider id, epoch moved on.
    r.api.settingsAnswer = { ok: true, value: settingsFor('p1', 3) };
    const before = r.api.sent.length;
    r.hub.hello();
    await settle();
    expect(r.client.getSnapshot().entries.size).toBe(0);
    expect(r.api.sent.length).toBe(before);
  });

  it('a reconnect with the same epoch asks again for what is pending, with a new request id', async () => {
    const r = await shownAndPending();
    const pending = r.client.getSnapshot().entries.get(keyOf(general, 2))?.outstanding?.requestId;
    r.hub.drop();
    r.hub.hello();
    await settle();
    const again = r.api.sent.filter((s) => s.request.message_ids.includes(2)).at(-1);
    expect(again?.request.request_id).not.toBe(pending);
    expect(r.client.getSnapshot().entries.get(keyOf(general, 2))?.outstanding?.requestId).toBe(again?.request.request_id);
    // The shown translation is not asked for again.
    expect(r.api.sent.filter((s) => s.request.message_ids.includes(1))).toHaveLength(1);
  });
});

describe('auto mode (design §3, §6.2, §7)', () => {
  const auto = (api: Rig['api']) => { api.prefsAnswer = { auto: true, target: 'en', disclosure_ack_provider_id: 'p1' }; };

  it('asks in batches of at most fifty per channel', async () => {
    const r = await started(auto);
    for (let id = 1; id <= 60; id++) r.client.observe(general, id, revision);
    r.client.observe(random, 1, revision);
    r.clock.advance(100);
    await settle();
    const sizes = r.api.sent.map((s) => [s.place, s.request.message_ids.length, s.request.mode]);
    expect(sizes).toEqual([[general, MAX_TRANSLATE_BATCH, 'auto'], [general, 10, 'auto'], [random, 1, 'auto']]);
  });

  it('does not ask without an accepted disclosure', async () => {
    const r = await started((api) => { api.prefsAnswer = { auto: true, target: 'en' }; });
    r.client.observe(general, 1, revision);
    r.clock.advance(100);
    await settle();
    expect(r.api.sent).toEqual([]);
  });

  it('tries a transient failure three times, then shows one banner for the conversation', async () => {
    const r = await started((api) => {
      auto(api);
      api.answer = (s) => ({ ok: true, value: { translations: s.request.message_ids.map((id) => item(s, id, { state: 'failed' })) } });
    });
    r.client.observe(general, 1, revision);
    r.client.observe(general, 2, revision);
    r.clock.advance(100);
    await settle();
    for (let i = 0; i < 4; i++) {
      r.clock.advance(60_000);
      await settle();
    }
    const tries = r.api.sent.filter((s) => s.request.message_ids.includes(1));
    expect(tries).toHaveLength(TRANSLATION_AUTO_MAX_ATTEMPTS);
    expect(r.client.getSnapshot().banner.has(placeKey(general))).toBe(true);
  });

  it('a translation_off answer turns the channel off: no menu items there, and auto stops', async () => {
    const r = await started((api) => {
      auto(api);
      api.answer = (s) => ({ ok: true, value: { translations: s.request.message_ids.map((id) => item(s, id, { state: 'translation_off' })) } });
    });
    r.client.observe(general, 1, revision);
    r.clock.advance(100);
    await settle();
    expect(r.client.getSnapshot().off.has(placeKey(general))).toBe(true);
    expect(r.client.autoOn(placeKey(general))).toBe(false);
  });
});

describe('the disclosure (design §5.2)', () => {
  it('comes before the first translation, and the request goes once it is accepted', async () => {
    const r = await started((api) => { api.prefsAnswer = { auto: false, target: 'en' }; });
    r.client.translate(general, 1, revision);
    expect(r.client.getSnapshot().sheet?.kind).toBe('disclosure');
    expect(r.api.sent).toEqual([]);
    await r.client.acceptDisclosure();
    await settle();
    expect(r.api.puts.at(-1)?.disclosure_ack_provider_id).toBe('p1');
    expect(r.api.puts.at(-1)?.target).toBe('en');
    expect(r.api.sent).toHaveLength(1);
    expect(r.client.getSnapshot().sheet).toBeNull();
  });

  it('a guest stores the acknowledgement alone', async () => {
    const r = rig((api) => { api.prefsAnswer = { auto: false }; }, true);
    await r.client.start();
    await settle();
    r.client.translate(general, 1, revision);
    await r.client.acceptDisclosure();
    expect(r.api.puts.at(-1)).toEqual({ auto: false, disclosure_ack_provider_id: 'p1' });
  });

  it('a 409 on accepting reads the settings again and keeps the sheet up', async () => {
    const r = await started((api) => { api.prefsAnswer = { auto: false, target: 'en' }; });
    r.api.putAnswer = () => ({ ok: false, failure: 'disclosure' });
    r.client.translate(general, 1, revision);
    const reads = r.api.settingsReads;
    expect(await r.client.acceptDisclosure()).toBe('changed');
    expect(r.api.settingsReads).toBe(reads + 1);
    expect(r.api.sent).toEqual([]);
  });
});

describe('explicit outcomes', () => {
  it('Retry sends retry: true and an outcome is announced once', async () => {
    const r = await started((api) => {
      api.answer = (s) => ({ ok: true, value: { translations: s.request.message_ids.map((id) => item(s, id, { state: 'failed', retry_after_ms: 5_000 })) } });
    });
    r.client.translate(general, 1, revision);
    await settle();
    expect(r.client.getSnapshot().announcement).toEqual({ key, line: "Couldn't translate" });
    r.client.announced();
    r.client.translate(general, 1, revision, undefined, true);
    expect(r.api.last().request.retry).toBe(true);
    expect(r.api.last().request.mode).toBe('explicit');
  });

  it('an edit drops the entry for the old revision', async () => {
    const r = await started();
    r.client.translate(general, 1, revision);
    await settle();
    r.client.forget(key);
    expect(r.client.getSnapshot().entries.has(key)).toBe(false);
  });
});

describe('the review of #2837', () => {
  it('a failed preference read never goes ready on a made-up one, and Accept writes nothing until a real one is read', async () => {
    const r = rig((api) => {
      api.prefsAnswer = { auto: true, target: 'fr', never_translate: ['fr', 'en'], disclosure_ack_provider_id: 'p0' };
      api.prefsFailures = 1;
    });
    await r.client.start();
    await settle();
    expect(r.client.getSnapshot().status).toBe('loading');
    expect(r.client.enabled).toBe(false);
    expect(await r.client.acceptDisclosure()).toBe('failed');
    expect(await r.client.savePreferences({ auto: false })).toMatchObject({ ok: false });
    expect(r.api.puts).toEqual([]);
    // Read again with backoff; the real preference arrives and is kept whole.
    r.clock.advance(15_000);
    await settle();
    expect(r.client.getSnapshot().status).toBe('ready');
    r.client.translate(general, 1, revision);
    expect(await r.client.acceptDisclosure()).toBe('ok');
    expect(r.api.puts.at(-1)).toEqual({ auto: true, target: 'fr', never_translate: ['fr', 'en'], disclosure_ack_provider_id: 'p1' });
  });

  it('a failed preference read after the first keeps the one already read and tries again', async () => {
    const r = await started();
    r.api.prefsFailures = 1;
    r.hub.hello();
    await settle();
    expect(r.client.getSnapshot().prefs).toEqual(r.api.prefsAnswer);
    expect(r.client.getSnapshot().status).toBe('ready');
  });

  it('re-requests unsettled items on the first reconnect of a subscriber that joined mid-connection', async () => {
    const r = await started();
    // Joined an open connection: told it is open, never its hello.
    r.hub.emit({ connection: 1, connecting: true });
    r.hub.emit({ connection: 1, open: true });
    r.client.translate(general, 1, revision);
    await settle();
    const before = r.api.sent.length;
    r.hub.drop();
    r.hub.hello();
    await settle();
    expect(r.api.sent.length).toBe(before + 1);
    expect(r.api.last().request.request_id).not.toBe(r.api.sent[before - 1]?.request.request_id);
  });

  it('restarts after a stop (StrictMode mounts twice): reads again and subscribes again', async () => {
    const r = rig();
    const first = r.client.start();
    r.client.stop();
    await first;
    await r.client.start();
    await settle();
    expect(r.client.getSnapshot().status).toBe('ready');
    expect(r.hub.subscribers.size).toBe(1);
  });

  it('a channel marked off is cleared when the server is on again', async () => {
    const r = await started((api) => { api.prefsAnswer = { auto: false, target: 'en', disclosure_ack_provider_id: 'p1' }; });
    r.hub.hello();
    await settle();
    r.api.answer = (sent) => ({ ok: true, value: { translations: sent.request.message_ids.map((id) => item(sent, id, { state: 'translation_off' })) } });
    r.client.translate(general, 1, revision);
    await settle();
    expect(r.client.getSnapshot().off.has(placeKey(general))).toBe(true);
    r.api.settingsAnswer = { ok: true, value: settingsFor('p1', 1, { enabled: false }) };
    r.hub.reset('server', 'off');
    await settle();
    r.api.settingsAnswer = { ok: true, value: settingsFor() };
    r.hub.drop();
    r.hub.hello();
    await settle();
    expect(r.client.enabled).toBe(true);
    expect(r.client.getSnapshot().off.has(placeKey(general))).toBe(false);
  });

  it('a channel reset clears that channel being off', async () => {
    const r = await started();
    r.hub.hello();
    await settle();
    r.api.answer = (sent) => ({ ok: true, value: { translations: sent.request.message_ids.map((id) => item(sent, id, { state: 'translation_off' })) } });
    r.client.translate(general, 1, revision);
    await settle();
    r.hub.reset('channel', 'off', { channel_id: 7 });
    expect(r.client.getSnapshot().off.has(placeKey(general))).toBe(false);
  });

  it('the watchdog asks again when the answer never applies (one for another revision)', async () => {
    const r = await started((api) => {
      api.answer = (sent) => ({ ok: true, value: { translations: sent.request.message_ids.map((id) => item(sent, id, { state: 'pending', revision: revision + 5_000 })) } });
    });
    r.hub.hello();
    await settle();
    r.client.translate(general, 1, revision);
    await settle();
    const sent = r.api.sent.length;
    r.clock.advance(61_000);
    await settle();
    expect(r.api.sent.length).toBe(sent + 1);
  });

  it.each([
    ['a whole request refused (400)', { ok: false, failure: 'refused', code: 'invalid_request' } as const, 'failed'],
    ['no answer (the network)', { ok: false, failure: 'network' } as const, 'failed'],
    ['rate limited', { ok: false, failure: 'refused', code: 'rate_limited', retryAfterMs: 5_000 } as const, 'rate_limited'],
    ['own sign-in required', { ok: false, failure: 'refused', code: 'own_sign_in_required' } as const, 'own_sign_in'],
  ])('%s: an explicit request ends, said on its row, with no "Translating…"', async (_name, failure, kind) => {
    const r = await started((api) => { api.answer = () => failure; });
    r.hub.hello();
    await settle();
    r.client.translate(general, 1, revision);
    await settle();
    const entry = r.client.getSnapshot().entries.get(key);
    expect(entry?.outstanding).toBeNull();
    expect(entry?.local?.kind).toBe(kind);
    expect(r.client.getSnapshot().announcement).toEqual({ key, line: "Couldn't translate" });
  });

  it('an auto request with no answer is tried again, then the banner, which a working settings read ends', async () => {
    const r = await started((api) => {
      api.prefsAnswer = { auto: true, target: 'en', disclosure_ack_provider_id: 'p1' };
      api.answer = () => ({ ok: false, failure: 'network' });
    });
    r.hub.hello();
    await settle();
    r.client.observe(general, 1, revision);
    for (let i = 0; i < 6; i++) {
      r.clock.advance(60_000);
      await settle();
    }
    expect(r.api.sent.length).toBe(TRANSLATION_AUTO_MAX_ATTEMPTS);
    expect(r.client.getSnapshot().banner.has(placeKey(general))).toBe(true);
    r.hub.drop();
    r.hub.hello();
    await settle();
    expect(r.client.getSnapshot().banner.has(placeKey(general))).toBe(false);
  });

  it('the banner goes after five minutes with nothing failing', async () => {
    const r = await started((api) => {
      api.prefsAnswer = { auto: true, target: 'en', disclosure_ack_provider_id: 'p1' };
      api.answer = (sent) => ({ ok: true, value: { translations: sent.request.message_ids.map((id) => item(sent, id, { state: 'failed' })) } });
    });
    r.hub.hello();
    await settle();
    r.client.observe(general, 1, revision);
    for (let i = 0; i < 4; i++) {
      r.clock.advance(30_000);
      await settle();
    }
    expect(r.client.getSnapshot().banner.has(placeKey(general))).toBe(true);
    r.clock.advance(5 * 60_000);
    await settle();
    expect(r.client.getSnapshot().banner.has(placeKey(general))).toBe(false);
  });

  it('a batch answered by another provider drops everything and reads the settings once', async () => {
    const r = await started((api) => { api.prefsAnswer = { auto: true, target: 'en', disclosure_ack_provider_id: 'p1' }; });
    r.hub.hello();
    await settle();
    r.api.answer = (sent) => ({ ok: true, value: { translations: sent.request.message_ids.map((id) => item(sent, id, {}, 'p2')) } });
    const reads = r.api.settingsReads;
    for (const id of [1, 2, 3]) r.client.observe(general, id, revision);
    r.clock.advance(100);
    await settle();
    expect(r.api.settingsReads).toBe(reads + 1);
    expect(r.client.getSnapshot().entries.size).toBe(0);
  });
});

describe('the second review of #2837', () => {
  it('the provider gone, then back with a failed preference read: Accept writes nothing', async () => {
    const r = await started((api) => { api.prefsAnswer = { auto: true, target: 'fr', never_translate: ['fr', 'en'], disclosure_ack_provider_id: 'p1' }; });
    r.hub.hello();
    await settle();
    r.api.settingsAnswer = { ok: false, failure: 'unavailable' };
    r.hub.drop();
    r.hub.hello();
    await settle();
    expect(r.client.getSnapshot().status).toBe('unavailable');
    r.api.settingsAnswer = { ok: true, value: settingsFor('p2', 2) };
    r.api.prefsFailures = 1;
    r.hub.drop();
    r.hub.hello();
    await settle();
    expect(r.client.enabled).toBe(false);
    r.client.translate(general, 1, revision);
    expect(await r.client.acceptDisclosure()).toBe('failed');
    expect(r.api.puts).toEqual([]);
  });

  it('100 pending items are asked again in at most two requests per hello, and per watchdog', async () => {
    const r = await started((api) => { api.prefsAnswer = { auto: true, target: 'en', disclosure_ack_provider_id: 'p1' }; });
    r.hub.hello();
    await settle();
    for (let id = 1; id <= 100; id++) r.client.observe(general, id, revision);
    r.clock.advance(100);
    await settle();
    expect(r.api.sent.map((sent) => sent.request.message_ids.length)).toEqual([MAX_TRANSLATE_BATCH, MAX_TRANSLATE_BATCH]);
    let mark = r.api.sent.length;
    r.hub.drop();
    r.hub.hello();
    await settle();
    expect(r.api.sent.length - mark).toBeLessThanOrEqual(2);
    expect(r.api.sent.slice(mark).reduce((n, sent) => n + sent.request.message_ids.length, 0)).toBe(100);
    mark = r.api.sent.length;
    r.clock.advance(60_500);
    await settle();
    expect(r.api.sent.length - mark).toBeLessThanOrEqual(2);
    expect(r.api.sent.slice(mark).reduce((n, sent) => n + sent.request.message_ids.length, 0)).toBe(100);
  });

  it('an abandoned start (StrictMode) schedules no read of its own', async () => {
    const r = rig();
    const first = r.client.start();
    r.client.stop();
    const second = r.client.start();
    await first;
    await second;
    await settle();
    const reads = r.api.settingsReads;
    r.clock.advance(60_000);
    await settle();
    expect(r.api.settingsReads).toBe(reads);
  });
});
