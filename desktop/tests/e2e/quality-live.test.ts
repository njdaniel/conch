// The call quality of Voice diagnostics, live (issue #2826): e2e/desktop-voice
// starts conchd and LiveKit and runs this with its facts in the environment
// (`make desktop-voice-e2e`). Alice and Carol talk from two desktop instances;
// a third (Dan) and a person in a browser, who opens Voice diagnostics in the
// web client itself, both receive them. The helper's numbers, read through
// main's own service, are held against what the browser shows of the same two
// people in the same call.
//
// Everything is on one computer, so no packet is lost and the numbers are
// small: this shows that the helper reads LiveKit's real reports and that both
// sides name the same people with like numbers. How a loss is counted is the
// unit tests' (voice/conch-voice/src/quality.rs, web/src/voice/stats.test.ts).
import { chromium, type Browser, type Page } from '@playwright/test';
import { afterAll, afterEach, expect, it } from 'vitest';

import type { VoicePersonQuality } from '../../../web/src/platform/desktop/bridge.ts';
import { until } from '../unit/voice-support.ts';
import { HEAR_MS, closeOwners, eventually, need, note, owner, sleep, world } from './support.ts';

let browser: Browser | null = null;
afterEach(closeOwners);
afterAll(async () => { await browser?.close(); });

// How far apart the two medians may be. Each side has its own connection to
// LiveKit, its own jitter estimate and its own moment of reading.
const APART_MS = 15;
const READS = 6;

const median = (of: readonly number[]): number => [...of].sort((a, b) => a - b)[Math.floor(of.length / 2)] ?? Number.NaN;

// The web client, signed in and in the channel's voice, its diagnostics open.
async function joinInBrowser(): Promise<Page> {
  browser = await chromium.launch({ args: ['--use-fake-ui-for-media-stream', '--use-fake-device-for-media-stream', '--disable-features=WebRtcHideLocalIpsWithMdns'] });
  const page = await (await browser.newContext()).newPage();
  await page.goto(need('CONCH_E2E_APP_URL'));
  const disclosure = page.locator('details.operator-signin');
  await disclosure.waitFor({ state: 'attached' });
  if (!(await disclosure.evaluate((d) => (d as HTMLDetailsElement).open))) await disclosure.locator('summary').click();
  await page.getByLabel('Credential').fill(need('CONCH_E2E_V_TOKEN'));
  await page.getByRole('button', { name: 'Use credential' }).click();
  await page.getByRole('navigation', { name: 'Channels' }).getByRole('button', { name: world.channel, exact: true }).click({ timeout: 30_000 });
  const voice = page.getByRole('region', { name: 'Voice', exact: true });
  await voice.getByRole('button', { name: 'Join voice' }).click();
  await voice.filter({ hasText: new RegExp(`Connected · #${world.channel}`) }).waitFor({ timeout: 30_000 });
  await page.getByRole('button', { name: 'Voice options' }).click();
  await page.getByRole('button', { name: 'Voice diagnostics' }).click();
  return page;
}

// One person's line of the browser's Call quality, as numbers.
async function shown(page: Page, name: string): Promise<Omit<VoicePersonQuality, 'principal'>> {
  const line = (await page.getByRole('region', { name: 'Call quality' }).getByRole('listitem').filter({ hasText: name }).textContent()) ?? '';
  const read = (what: string) => {
    const n = new RegExp(`${what} ([\\d.]+)`, 'u').exec(line)?.[1];
    return n === undefined ? undefined : Number(n);
  };
  const [lossPercent, jitterMs, rttMs] = [read('Packet loss'), read('Jitter'), read('Server RTT')];
  return { ...(lossPercent === undefined ? {} : { lossPercent }), ...(jitterMs === undefined ? {} : { jitterMs }), ...(rttMs === undefined ? {} : { rttMs }) };
}

it('the helper and a browser have like numbers of the same people in the same call', async () => {
  const alice = owner({ name: 'desk-a', who: world.a, ceilingSecs: 100 });
  const carol = owner({ name: 'desk-c', who: world.c, ceilingSecs: 100 });
  const dan = owner({ name: 'desk-d', who: world.d, countTone: [world.a.tone, world.c.tone] });
  for (const o of [alice, carol, dan]) await o.join();
  const page = await joinInBrowser();
  alice.press();
  carol.press();
  const since = Date.now();
  await until(() => [world.a, world.c].every((who) => dan.heard.some((h) => h.at > since && h.speaker === `p${String(who.id)}` && h.audible > 50)), HEAR_MS, 'both to reach dan');

  const people = [{ who: world.a, name: 'desk-a' }, { who: world.c, name: 'desk-c' }];
  const ask = async (): Promise<ReadonlyMap<number, VoicePersonQuality>> => {
    const answer = await dan.service.callQuality();
    if (!answer.ok) throw new Error(`no call quality: ${answer.error}`);
    return new Map(answer.people.map((p) => [p.principal, p]));
  };
  // Every number of both people on both sides: a loss needs two readings.
  await eventually(async () => {
    const numbers = await ask();
    for (const { who, name } of people) for (const of of [numbers.get(who.id), await shown(page, name)]) if (of?.lossPercent === undefined || of.jitterMs === undefined || of.rttMs === undefined) return false;
    await sleep(1_800);
    return true;
  }, 30_000, 'every number of both people on both sides');

  const helper = new Map(people.map(({ who }) => [who.id, [] as VoicePersonQuality[]]));
  const web = new Map(people.map(({ who }) => [who.id, [] as Omit<VoicePersonQuality, 'principal'>[]]));
  for (let i = 0; i < READS; i++) {
    const numbers = await ask();
    expect(numbers.has(world.d.id), 'dan himself is not passed on').toBe(false);
    for (const { who, name } of people) {
      const one = numbers.get(who.id);
      if (one !== undefined) helper.get(who.id)?.push(one);
      web.get(who.id)?.push(await shown(page, name));
    }
    await sleep(2_000);
  }
  for (const { who, name } of people) {
    const [mine, theirs] = [helper.get(who.id) ?? [], web.get(who.id) ?? []];
    const of = (from: readonly Omit<VoicePersonQuality, 'principal'>[], key: 'lossPercent' | 'jitterMs' | 'rttMs') => median(from.map((q) => q[key] ?? Number.NaN));
    note(`${name}, helper against browser: loss ${String(of(mine, 'lossPercent'))} and ${String(of(theirs, 'lossPercent'))} %, jitter ${String(of(mine, 'jitterMs'))} and ${String(of(theirs, 'jitterMs'))} ms, round trip ${String(of(mine, 'rttMs'))} and ${String(of(theirs, 'rttMs'))} ms`);
    expect(Math.abs(of(mine, 'lossPercent') - of(theirs, 'lossPercent'))).toBeLessThan(1);
    expect(Math.abs(of(mine, 'jitterMs') - of(theirs, 'jitterMs'))).toBeLessThan(APART_MS);
    expect(Math.abs(of(mine, 'rttMs') - of(theirs, 'rttMs'))).toBeLessThan(APART_MS);
  }
  // Reading the reports disturbs nothing: the same helper, still connected.
  expect(dan.children).toHaveLength(1);
  expect(dan.helper.phase).toBe('connected');
  expect(dan.logs.filter((l) => /quality/i.test(l.line))).toEqual([]);
});
