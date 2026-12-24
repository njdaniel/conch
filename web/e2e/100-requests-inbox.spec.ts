// Permissions V2 B7a-7 (issue #3256; docs/design/permissions-v2/03-design.md
// §7 items 6 and 7): Settings → Requests lists a link request and an agent
// scope request, each opening its own approval card in the approval channel,
// and Settings → Permission history shows the permissions_changed row a
// change wrote. Against a conchd of this spec's own, so the requests and the
// trail are only this spec's: the owner (a script credential, so no proof is
// asked) opens the server, names one channel for both kinds of request, and
// makes Ada, a member whose invites are turned off, and Grace, an operator
// who sponsors the agent scout.
import { spawn, spawnSync, type ChildProcess } from 'node:child_process';
import { closeSync, mkdirSync, openSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import type { Page } from '@playwright/test';
import {
  createChannelResponse,
  createCredentialResponseV1,
  createPrincipalResponse,
  memberLinkRequestV1,
  permissionAuditPageV1,
  putAgentManifestResponseV1,
  type CreateMemberLinkRequestRequestV1,
  type InvitePermissionRequestV1,
  type PutAgentManifestRequestV1,
  type PutAgentSettingsRequestV1,
} from '../src/schema/generated';
import { permissionsResponseV1 } from '../src/schema/permission';
import type { Validator } from '../src/schema/validate';
import { credentialField, expect, expectFits, statusLine, test } from './fixtures';
import { loadWorld, repoRoot, safePath } from './world';

interface Server {
  readonly origin: string;
  readonly appUrl: string;
  readonly name: string;
  readonly token: string;
  readonly process: ChildProcess;
}

async function healthy(origin: string): Promise<boolean> {
  try {
    return (await fetch(`${origin}/healthz`, { signal: AbortSignal.timeout(2_000) })).ok;
  } catch {
    return false;
  }
}

// startServer bootstraps an owner into a fresh data directory and serves the
// built client, as 96-setup-choice.spec.ts does.
async function startServer(label: string): Promise<Server> {
  const world = loadWorld();
  const dir = join(world.root, `${label}-${String(Date.now())}`);
  const data = join(dir, 'data');
  mkdirSync(dir, { recursive: true });
  const env = { PATH: safePath(), HOME: dir, XDG_CONFIG_HOME: join(dir, 'config'), TMPDIR: join(world.root, 'tmp') };
  const conchd = join(world.root, 'bin', 'conchd');
  const name = `${label}-owner`;
  const boot = spawnSync(conchd, ['bootstrap-operator', '--data', data, '--name', name], { cwd: dir, env, encoding: 'utf8', timeout: 30_000 });
  if (boot.status !== 0) throw new Error(`conchd bootstrap-operator failed: ${boot.stderr}`);
  const token = boot.stdout.trim();
  if (token === '') throw new Error('conchd bootstrap-operator printed no credential');
  const logPath = join(dir, 'conchd.log');
  const log = openSync(logPath, 'a');
  const child = spawn(conchd, ['serve', '--listen', '127.0.0.1:0', '--web-dir', join(repoRoot, 'web', 'dist'), '--data', data], { cwd: dir, env, stdio: ['ignore', log, log] });
  closeSync(log);
  const deadline = Date.now() + 20_000;
  while (Date.now() < deadline) {
    const address = /conchd \S+ listening on (\S+:\d+) /.exec(readFileSync(logPath, 'utf8'))?.[1];
    if (address !== undefined && (await healthy(`http://${address}`))) {
      return { origin: `http://${address}`, appUrl: `http://${address}/app/`, name, token, process: child };
    }
    if (child.exitCode !== null) break;
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
  child.kill('SIGTERM');
  throw new Error(`the requests spec’s conchd did not become healthy:\n${readFileSync(logPath, 'utf8')}`);
}

// send makes one request as token's holder and wants a 2xx; check, when
// given, is the answer's shape.
async function send<T>(server: Server, token: string, method: 'GET' | 'POST' | 'PUT', path: string, body?: unknown, check?: Validator<T>): Promise<T> {
  const res = await fetch(server.origin + path, {
    method,
    headers: { Authorization: `Bearer ${token}`, Accept: 'application/json', ...(body === undefined ? {} : { 'Content-Type': 'application/json' }) },
    body: body === undefined ? undefined : JSON.stringify(body),
    signal: AbortSignal.timeout(10_000),
  });
  const text = await res.text();
  expect(res.status, `${method} ${path}: ${text}`).toBeGreaterThanOrEqual(200);
  expect(res.status, `${method} ${path}: ${text}`).toBeLessThan(300);
  const parsed: unknown = text === '' ? null : JSON.parse(text);
  if (check !== undefined) expect(check(parsed), `${method} ${path}`).toEqual([]);
  return parsed as T;
}

// person makes a human principal with a credential of its own.
async function person(server: Server, secrets: string[], name: string): Promise<{ readonly id: number; readonly token: string }> {
  const { principal } = await send(server, server.token, 'POST', '/v0/principals', { kind: 'human', name }, createPrincipalResponse);
  const { token } = await send(server, server.token, 'POST', `/v1/principals/${String(principal.id)}/credentials`, { label: name }, createCredentialResponseV1);
  secrets.push(token);
  return { id: principal.id, token };
}

interface Seeded {
  readonly linkApproval: number;
  readonly scopeApproval: number;
}

async function seed(server: Server, secrets: string[]): Promise<Seeded> {
  const doc = await send(server, server.token, 'GET', '/v1/permissions', undefined, permissionsResponseV1);
  await send(server, server.token, 'PUT', '/v1/permissions/setup', { choice: 'open', revision: doc.revision });
  const { channel } = await send(server, server.token, 'POST', '/v1/channels', { name: 'requests', visibility: 'private' }, createChannelResponse);
  await send(server, server.token, 'PUT', '/v1/join/settings', { link_request_channel_id: channel.id });
  await send(server, server.token, 'PUT', '/v1/agents/settings', { scope_request_channel_id: channel.id } satisfies PutAgentSettingsRequestV1);

  // Ada, whose invites the owner turned off, asks for a link.
  const ada = await person(server, secrets, 'Ada');
  await send(server, server.token, 'PUT', `/v1/principals/${String(ada.id)}/invite-permission`, { may_invite: false } satisfies InvitePermissionRequestV1);
  const link = await send(server, ada.token, 'POST', '/v2/invites/requests', { note: 'For my sister' } satisfies CreateMemberLinkRequestRequestV1, memberLinkRequestV1);

  // Grace, an operator, makes the agent scout (its sponsor) and widens its
  // access: not an owner, so the write is held for approval.
  const grace = await person(server, secrets, 'Grace');
  await send(server, server.token, 'PUT', `/v1/principals/${String(grace.id)}/role`, { role: 'operator' });
  const { principal: scout } = await send(server, grace.token, 'POST', '/v0/principals', { kind: 'agent', name: 'scout' }, createPrincipalResponse);
  const manifest: PutAgentManifestRequestV1 = { display_name: 'scout', tier: 'A', capabilities: ['messages.read'] };
  const held = await send(server, grace.token, 'PUT', `/v1/principals/${String(scout.id)}/manifest`, manifest, putAgentManifestResponseV1);
  if (held.scope_request === undefined) throw new Error('the widening was not held');
  return { linkApproval: link.approval_id, scopeApproval: held.scope_request.approval_id };
}

async function ownerIn(page: Page, server: Server): Promise<void> {
  await page.goto(server.appUrl);
  await (await credentialField(page)).fill(server.token);
  await page.getByRole('button', { name: 'Use credential' }).click();
  await page.getByRole('button', { name: 'Continue anyway' }).click();
  await expect(statusLine(page)).toContainText(server.name);
  await expect(statusLine(page)).toContainText('Connected');
}

const requests = (page: Page) => page.getByRole('list', { name: 'Requests' });

test('B7a-7 the requests inbox opens a link request’s and a scope request’s cards, and the history shows a permissions change', async ({ meet, secrets }) => {
  const server = await startServer('b7a7');
  secrets.push(server.token);
  try {
    const seeded = await seed(server, secrets);
    const { page } = await meet({ viewport: { width: 1440, height: 900 } });
    await ownerIn(page, server);

    await page.getByRole('button', { name: 'Settings' }).click();
    await expect(page.getByRole('heading', { name: /^Requests in / })).toBeVisible();
    const link = requests(page).getByRole('listitem').filter({ hasText: 'Ada asked for an invite link' });
    const scope = requests(page).getByRole('listitem').filter({ hasText: 'Grace asked to widen agent scout’s access' });
    await expect(link).toBeVisible();
    await expect(link).toContainText('Ada’s invite permission was turned off');
    await expect(scope).toBeVisible();
    await page.getByRole('group', { name: 'Open requests' }).screenshot({ path: test.info().outputPath('requests-1440.png') });

    // Each opens its own card, in the approval channel, with Settings closed.
    await link.getByRole('button', { name: 'Open the approval for Ada’s invite link' }).click();
    await expect(page.locator('#settings-panel')).toBeHidden();
    await expect(page.getByRole('article', { name: `Approval #${String(seeded.linkApproval)}` })).toBeVisible();
    await page.getByRole('button', { name: 'Settings' }).click();
    await scope.getByRole('button', { name: 'Open the approval for scout’s access' }).click();
    await expect(page.getByRole('article', { name: `Approval #${String(seeded.scopeApproval)}` })).toBeVisible();

    // A change to the permissions, then its row in the history.
    const doc = await send(server, server.token, 'GET', '/v1/permissions', undefined, permissionsResponseV1);
    await send(server, server.token, 'PUT', '/v1/permissions', { revision: doc.revision, changes: [{ permission: 'create_public_channels', role: 'member', granted: false }] });
    await page.getByRole('button', { name: 'Settings' }).click();
    await page.getByRole('button', { name: /^Permission history in / }).click();
    const history = page.getByRole('region', { name: 'Permission history' });
    await history.getByRole('combobox').selectOption('permissions');
    const row = history.getByRole('list', { name: 'Permission changes' }).getByRole('listitem').filter({ hasText: 'Changed the permissions' }).first();
    await expect(row).toBeVisible();
    await expect(row).toContainText(`By ${server.name}`);
    await expect(row).toContainText('create_public_channels');
    // The server agrees: the newest permissions row is that change.
    const page1 = await send(server, server.token, 'GET', '/v1/audit/permissions?category=permissions', undefined, permissionAuditPageV1);
    expect(page1.events[0]?.action).toBe('permissions_changed');
    await history.screenshot({ path: test.info().outputPath('history-1440.png') });
  } finally {
    server.process.kill('SIGTERM');
  }
});

test('B7a-7 on a phone, Requests and Permission history are pages that fit', async ({ meet, secrets }) => {
  const server = await startServer('b7a7-phone');
  secrets.push(server.token);
  try {
    await seed(server, secrets);
    const { page } = await meet({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });
    await ownerIn(page, server);
    await page.getByRole('button', { name: 'Settings' }).click();
    await page.getByRole('button', { name: 'Requests', exact: true }).click();
    await expect(page.getByRole('heading', { name: /^Requests in / })).toBeFocused();
    await expect(requests(page).getByRole('listitem')).toHaveCount(2);
    await expectFits(page, 'requests');
    await page.screenshot({ path: test.info().outputPath('requests-390.png'), fullPage: true });
    await page.getByRole('button', { name: 'Back to administration' }).click();
    await page.getByRole('button', { name: 'Permission history', exact: true }).click();
    await expect(page.getByRole('region', { name: 'Permission history' }).getByRole('list', { name: 'Permission changes' })).toBeVisible();
    await expectFits(page, 'permission history');
    await page.screenshot({ path: test.info().outputPath('history-390.png'), fullPage: true });
  } finally {
    server.process.kill('SIGTERM');
  }
});
