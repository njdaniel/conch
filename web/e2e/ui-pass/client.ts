import type { Page } from '@playwright/test';
import {
  createSignInLinkResponseV1, errorV0, passwordUpdatedResponseV1, whoAmIResponseV1, type ErrorV0,
} from '../../src/schema/generated';
import { post } from '../api';
import { accountPassword, expect, signInWithPassword, statusLine, useDesktopLayout } from '../fixtures';
import type { Member } from '../voice-world';
import { call, ok, type World } from '../world';

// The voice fixture starts with operator-made credentials. Enrollment rotates
// the one it used, independently of whether the member can sign in on a page.
export async function enrollPassword(world: World, member: Member, addSecret: (secret: string) => void): Promise<Member> {
  const { code } = await ok(world, world.tokens.operator, 'POST', `/v1/principals/${String(member.id)}/sign-in-links`,
    createSignInLinkResponseV1, { purpose: 'enrollment' });
  addSecret(code);
  const { token } = await ok(world, member.token, 'POST', '/v1/password/mine',
    passwordUpdatedResponseV1, { password: accountPassword, proof: code });
  if (token === undefined) throw new Error(`Password enrollment returned no replacement credential for ${member.name}`);
  addSecret(token);
  return { ...member, token };
}

export async function openDesktopSignIn(page: Page, world: Pick<World, 'appUrl'>): Promise<void> {
  await useDesktopLayout(page, world.appUrl);
  await page.goto(world.appUrl);
}

export async function signInDesktop(page: Page, world: Pick<World, 'appUrl'>, member: Member, addSecret: (secret: string) => void): Promise<Member> {
  await openDesktopSignIn(page, world);
  await signInWithPassword(page, member.name);
  await expect(statusLine(page).locator('.status-who'), 'password sign-in reached the lobby').toHaveText(member.name);
  await expect(statusLine(page)).toContainText('Connected');
  const token = await page.evaluate(() => window.localStorage.getItem('conch.web.token'));
  if (token === null) throw new Error('The password sign-in kept no credential');
  addSecret(token);
  return { ...member, token };
}

export const busyHistoryCount = 30;

export function busyHistoryBody(index: number): string {
  return `Checklist update ${String(index)}: The browser, desktop and phone views are ready for another review.`;
}

export async function seedBusyHistory(world: World, channel: string, alice: Member, second: Member = alice): Promise<void> {
  for (let index = 1; index <= busyHistoryCount; index += 1) {
    const author = index % 2 === 0 ? alice : second;
    await post(world, author.token, channel, busyHistoryBody(index));
  }
}

// Frame the real inbox or the Channels view that omits it. In the latter case
// the manifest records the server's refusal next to the unmodified UI shot.
export async function frameDesktopDm(page: Page, world: World, token: string): Promise<string | undefined> {
  const principal = await ok(world, token, 'GET', '/v1/whoami', whoAmIResponseV1);
  const inbox = page.getByRole('navigation', { name: 'Direct messages' });
  if (principal.capabilities?.dm === true) {
    await expect(inbox).toBeVisible();
    await expect(inbox.getByText('Loading messages…', { exact: true })).toBeHidden();
    await inbox.scrollIntoViewIfNeeded();
    await expect(inbox).toBeInViewport({ ratio: 1 });
    return;
  }

  // Since #2687 the inbox stays and says DMs are unavailable here.
  await expect(inbox.getByRole('status')).toContainText('Direct messages are unavailable here.');
  const channels = page.locator('.channels');
  await expect(channels).toBeInViewport();
  await channels.evaluate((panel) => { panel.scrollTop = 0; });
  const { status, body } = await call(world, token, 'GET', '/v1/dms/snapshot');
  const refusal = status === 403 && errorV0(body).length === 0 ? body as ErrorV0 : undefined;
  const detail = refusal === undefined ? '' : ` ${refusal.code} — ${refusal.message}`;
  return `Direct messages capability is absent from /v1/whoami. GET /v1/dms/snapshot returned HTTP ${String(status)}.${detail}`;
}
