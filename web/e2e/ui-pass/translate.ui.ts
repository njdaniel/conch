// The UI pass's translate flow (issue #2837; .claude/skills/ui-pass): chat
// translation's states in a channel, at the desktop and phone sizes, against
// a conchd of its own with the fake provider of translation-world.ts. It needs
// no LiveKit. CONCH_UI_FLOWS=translate selects it (or all).
import { mkdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import type { BrowserContextOptions, Locator, Page } from '@playwright/test';
import { messages, signIn, test } from '../fixtures';
import { FakeProvider, TranslationServer } from '../translation-world';

const out = process.env['CONCH_UI_OUT'] ?? fileURLToPath(new URL('../../test-results-ui/shots', import.meta.url));
const flows = new Set((process.env['CONCH_UI_FLOWS'] ?? 'talk,stream').split(',').map((f) => f.trim()));

interface Shot {
  readonly step: string;
  readonly person: string;
  readonly size: string;
  readonly file: string;
  readonly note: string;
}

const people: readonly (readonly [string, BrowserContextOptions])[] = [
  ['alice', { viewport: { width: 1440, height: 900 } }],
  ['bob', { viewport: { width: 390, height: 844 }, deviceScaleFactor: 3, isMobile: true, hasTouch: true }],
];

async function settle(page: Page, ms = 400): Promise<void> {
  await page.evaluate(() => new Promise<void>((resolve) => {
    requestAnimationFrame(() => { requestAnimationFrame(() => { resolve(); }); });
  }));
  await page.waitForTimeout(ms);
}

test('capture the translate flow', async ({ meet, world, secrets }, info) => {
  info.skip(!flows.has('translate') && !flows.has('all'), 'translate was not selected');
  test.setTimeout(600_000);
  mkdirSync(out, { recursive: true });
  const shots: Shot[] = [];
  const failures: { step: string; error: string }[] = [];
  const provider = await FakeProvider.start();
  const server = await TranslationServer.start(world, 'translate-capture', provider.url);
  try {
    secrets.push(server.operator);
    const ada = await server.member('ada');
    secrets.push(ada.token);
    for (const [person, options] of people) {
      const step = async (name: string, act: () => Promise<void>) => {
        try {
          await act();
        } catch (err) {
          failures.push({ step: `${name} (${person})`, error: String(err).slice(0, 300) });
        }
      };
      // A fresh process: the previous person's provider failures leave the
      // server's breaker open, which would hide every other state.
      if (person !== people[0]?.[0]) await server.restart(provider.url);
      const reader = await server.member(`${person}-reader`);
      secrets.push(reader.token);
      const channel = `translate-${person}`;
      await server.channel(channel, [reader.id, ada.id]);
      const bodies = [
        'Hola a todos, mañana publicamos la nueva versión.',
        '¿Alguien revisó los cambios de la base de datos?',
        'Plain English words for the meeting notes',
        'こんにちは皆さん、今日はいい天気ですね',
        'Por favor, lean https://example.org/notas antes de la reunión.',
      ];
      provider.rules = [
        { match: 'Plain English', lang: 'en', confidence: 99 },
        { match: 'こんにちは', lang: 'ja', confidence: 99 },
      ];
      for (const body of bodies) await server.post(ada.token, channel, body);
      const { page } = await meet(options);
      const size = `${String(options.viewport?.width)}×${String(options.viewport?.height)}`;
      const shoot = async (state: string, note: string) => {
        await settle(page);
        const file = `translate-${state}-${person}.png`;
        await page.screenshot({ path: join(out, file) });
        shots.push({ step: state, person, size, file, note });
      };
      const row = (text: string): Locator => messages(page).locator('li.message').filter({ hasText: text });
      const menu = async (text: string) => {
        await row(text).hover();
        await row(text).getByRole('button', { name: /^More actions for ada's message/ }).click();
        return page.getByRole('menu');
      };
      await signIn(page, server, reader.token, `${person}-reader`);
      if (person === 'bob') await page.getByRole('navigation', { name: 'Main navigation' }).getByRole('button', { name: 'Channels' }).click();
      await page.getByRole('navigation', { name: 'Channels' }).getByRole('button', { name: channel, exact: true }).click();
      if (person === 'bob') await page.getByRole('navigation', { name: 'Main navigation' }).getByRole('button', { name: 'Chat' }).click();
      await row(bodies[4] ?? '').waitFor();

      await step('menu', async () => {
        await menu(bodies[0] ?? '');
        await shoot('menu', 'The message menu with Translate and Translate to…, bounded above the composer.');
        await page.keyboard.press('Escape');
      });
      await step('disclosure', async () => {
        await (await menu(bodies[0] ?? '')).getByRole('menuitem', { name: 'Translate', exact: true }).click();
        await page.getByRole('dialog', { name: 'Before you translate' }).waitFor();
        await shoot('disclosure', 'The disclosure before the first translation: endpoint, locality and retention.');
        await page.getByRole('button', { name: 'Accept and translate' }).click();
        await row(`[en] ${bodies[0] ?? ''}`).waitFor();
      });
      await step('translated', async () => {
        for (const body of [bodies[1], bodies[2], bodies[3], bodies[4]]) {
          await (await menu(body ?? '')).getByRole('menuitem', { name: 'Translate', exact: true }).click();
          await row(body ?? '').locator('.translation-line').waitFor();
        }
        await shoot('translated', 'Translated, already in English, unsupported, and a translated link part shown as text.');
      });
      await step('translating', async () => {
        provider.delayMs = 30_000;
        const second = `Otra pregunta para ${person}: ¿cuándo es la reunión?`;
        await server.post(ada.token, channel, second);
        await (await menu(second)).getByRole('menuitem', { name: 'Translate', exact: true }).click();
        await row(second).getByText('Translating…').waitFor();
        await shoot('translating', 'A pending translation: the original stays readable.');
        provider.delayMs = 0;
      });
      await step('language-sheet', async () => {
        await (await menu(bodies[1] ?? '')).getByRole('menuitem', { name: 'Translate to…' }).click();
        await page.getByRole('dialog', { name: 'Translate to…' }).waitFor();
        await shoot('language-sheet', 'Translate to…: the language list with search.');
        await page.keyboard.press('Escape');
      });
      await step('translated-menu', async () => {
        await menu(`[en] ${bodies[0] ?? ''}`);
        await shoot('translated-menu', 'A translated message: Show original, Translate to… and Copy original.');
        await page.keyboard.press('Escape');
      });
      await step('settings', async () => {
        await page.getByRole('button', { name: /^Settings(?:, signed in as .+)?$/ }).click();
        const section = page.getByRole('region', { name: 'Language and translation' });
        await section.scrollIntoViewIfNeeded();
        await shoot('settings', 'Settings: preferred reading language, auto mode and the languages not to translate.');
        await page.keyboard.press('Escape');
      });
      await step('unavailable', async () => {
        provider.status = 500;
        await server.ok(reader.token, 'PUT', '/v1/translation/preferences', null, { target: 'en', auto: true, never_translate: ['en'], disclosure_ack_provider_id: (await server.ok<{ provider_id: string }>(reader.token, 'GET', '/v1/translation/settings', null)).provider_id });
        await page.reload();
        if (person === 'bob') await page.getByRole('navigation', { name: 'Main navigation' }).getByRole('button', { name: 'Chat' }).click();
        for (let i = 0; i < 6; i++) await server.post(ada.token, channel, `Mensaje número ${String(i)} para probar el fallo del proveedor.`);
        await page.getByText('Translation is unavailable right now. Messages are shown as written.').waitFor({ timeout: 60_000 });
        await shoot('unavailable', 'Provider down: one banner, originals shown as written.');
        provider.status = 0;
      });
    }
  } finally {
    writeFileSync(join(out, 'translate-manifest.json'), `${JSON.stringify({ shots, failures }, null, 2)}\n`);
    await server.stop();
    await provider.stop();
  }
});
