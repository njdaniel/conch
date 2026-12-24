// Permissions V2 B1c (issue #2676, docs/design/permissions-v2/03-design.md
// §4.1, §4.3, B1 criteria 8–10): the first-owner setup card, the Joining
// panel's "Who can invite" line and the sign-in page's static sentence,
// against conchd servers of this spec's own. The suite's shared community has
// its choice answered (global-setup.ts), and a choice is made once, so each
// test starts a fresh server: `conchd bootstrap-operator` with no terminal and
// no --members leaves the choice pending, as the design says a script must.
//
// An existing server is one the B1 freeze migration found with history. This
// build can't make a database of the previous schema, so the "existing" test
// writes the row that migration writes (setup_choice = existing) into a
// stopped server's database with Node's own SQLite, then starts it: the card
// must never show there.
import { spawn, spawnSync, type ChildProcess } from 'node:child_process';
import { closeSync, mkdirSync, openSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import type { Locator, Page } from '@playwright/test';
import { permissionsResponseV1, type PermissionsResponseV1 } from '../src/schema/permission';
import { credentialField, expect, statusLine, test } from './fixtures';
import { loadWorld, repoRoot, safePath } from './world';

const directorySentence = 'Members won’t see a list of everyone on the server, only the people they share a channel with.';
const openDescription = 'Anyone here can start channels and invite people. Good for trying Conch with friends who’ll bring others.';
const signInSentence = 'You need an invite link or an account to join.';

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

// startServer bootstraps an owner into a fresh data directory (the choice
// stays pending), lets before change the stopped database, and serves the
// built client.
async function startServer(label: string, before?: (database: string) => void): Promise<Server> {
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
  before?.(join(data, 'conch.db'));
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
  throw new Error(`the setup-choice spec’s conchd did not become healthy:\n${readFileSync(logPath, 'utf8')}`);
}

async function api(server: Server, method: 'GET' | 'PUT', path: string, body?: unknown): Promise<{ readonly status: number; readonly text: string }> {
  const res = await fetch(server.origin + path, {
    method,
    headers: { Authorization: `Bearer ${server.token}`, Accept: 'application/json', ...(body === undefined ? {} : { 'Content-Type': 'application/json' }) },
    body: body === undefined ? undefined : JSON.stringify(body),
    signal: AbortSignal.timeout(10_000),
  });
  return { status: res.status, text: await res.text() };
}

async function permissions(server: Server): Promise<PermissionsResponseV1> {
  const got = await api(server, 'GET', '/v1/permissions');
  expect(got.status).toBe(200);
  const body: unknown = JSON.parse(got.text);
  expect(permissionsResponseV1(body)).toEqual([]);
  return body as PermissionsResponseV1;
}

async function setMemberLinks(server: Server, granted: boolean): Promise<void> {
  const doc = await permissions(server);
  const put = await api(server, 'PUT', '/v1/permissions', { revision: doc.revision, changes: [{ permission: 'make_member_links', role: 'member', granted }] });
  expect(put.status, put.text).toBe(200);
}

const memberCell = (doc: PermissionsResponseV1, permission: string) => doc.rows.find((r) => r.permission === permission)?.member;

// ownerIn signs the owner in with the bootstrap's script credential, and
// waits for the page to have read the setup choice.
async function ownerIn(page: Page, server: Server): Promise<void> {
  const read = page.waitForResponse((r) => r.url() === `${server.origin}/v1/permissions` && r.request().method() === 'GET');
  await page.goto(server.appUrl);
  await (await credentialField(page)).fill(server.token);
  await page.getByRole('button', { name: 'Use credential' }).click();
  await page.getByRole('button', { name: 'Continue anyway' }).click();
  await expect(statusLine(page)).toContainText(server.name);
  await read;
}

// whoCanInvite opens Settings and the Joining panel, and answers the line.
async function whoCanInvite(page: Page): Promise<Locator> {
  await page.getByRole('button', { name: 'Settings' }).click();
  const toggle = page.getByRole('button', { name: 'Joining', exact: true });
  if ((await toggle.getAttribute('aria-expanded')) !== 'true') await toggle.click();
  const region = page.getByRole('region', { name: 'Joining' });
  await expect(region.getByLabel(/Open sign-up/)).toBeVisible();
  return region.getByTestId('who-can-invite');
}

async function closeSettings(page: Page): Promise<void> {
  await page.keyboard.press('Escape');
}

test('B1 the first owner of a pending server is asked what members can do, sees the warning meanwhile, and chooses open', async ({ meet, secrets }) => {
  const server = await startServer('b1-open');
  secrets.push(server.token);
  try {
    expect((await permissions(server)).setup_choice).toBe('pending');
    const { page } = await meet({ viewport: { width: 1440, height: 900 } });
    await ownerIn(page, server);
    const card = page.getByRole('region', { name: 'What can members do?' });
    await expect(card).toBeVisible();
    // Both choices and what each does, before either is chosen; restricted's
    // directory sentence is in full, on the card, not behind a "more" link.
    await expect(card.getByText(openDescription)).toBeVisible();
    await expect(card.getByText(directorySentence, { exact: false })).toBeVisible();
    await expect(card.getByRole('button', { name: /more/i })).toHaveCount(0);
    await expect(card.getByRole('link')).toHaveCount(0);

    // Pending runs the defaults without the owner having chosen them: the
    // "Who can invite" line is a visible warning with a link to the cell.
    let line = await whoCanInvite(page);
    await expect(line).toContainText('The address doesn’t let anyone in. Who can invite: members and operators.');
    await expect(line).toHaveClass(/\bnotice\b/);
    await expect(line.getByRole('button', { name: 'Change who can make member links' })).toBeVisible();
    await closeSettings(page);

    await card.getByRole('button', { name: 'Choose open' }).click();
    await expect(page.getByText('Members’ permissions are set: Open.', { exact: false })).toBeVisible();
    await expect(card).toHaveCount(0);
    const after = await permissions(server);
    expect(after.setup_choice).toBe('open');
    expect(memberCell(after, 'make_member_links')).toBe(true);
    expect(memberCell(after, 'see_member_directory')).toBe(true);

    // On an open server members inviting is intended: the line is neutral.
    line = await whoCanInvite(page);
    await expect(line).toContainText('Who can invite: members and operators.');
    await expect(line).toHaveClass(/\bhint\b/);
    await expect(line.getByRole('button', { name: 'Change who can make member links' })).toHaveCount(0);

    // A choice is made once: the card does not come back.
    await page.reload();
    await expect(statusLine(page)).toContainText('Connected');
    await expect(page.getByRole('region', { name: 'What can members do?' })).toHaveCount(0);
  } finally {
    server.process.kill('SIGTERM');
  }
});

test('B1 the first owner chooses restricted, which hides the directory, and the line warns once members can invite again', async ({ meet, secrets }) => {
  const server = await startServer('b1-restricted');
  secrets.push(server.token);
  try {
    const { page } = await meet({ viewport: { width: 1440, height: 900 } });
    await ownerIn(page, server);
    const card = page.getByRole('region', { name: 'What can members do?' });
    const restricted = card.getByRole('group', { name: 'Restricted' });
    await expect(restricted.getByText(directorySentence, { exact: false })).toBeVisible();
    await restricted.getByRole('button', { name: 'Choose restricted' }).click();
    await expect(page.getByText('Members’ permissions are set: Restricted.', { exact: false })).toBeVisible();
    const after = await permissions(server);
    expect(after.setup_choice).toBe('restricted');
    expect(memberCell(after, 'make_member_links')).toBe(false);
    expect(memberCell(after, 'see_member_directory')).toBe(false);

    // Restricted, members can't invite: operators only, neutrally.
    let line = await whoCanInvite(page);
    await expect(line).toHaveText('The address doesn’t let anyone in. Who can invite: operators only.');
    await expect(line).toHaveClass(/\bhint\b/);
    await closeSettings(page);

    // The owner turns member links back on: the warnings follow the cells,
    // and on a restricted server the line is a visible warning.
    await setMemberLinks(server, true);
    expect((await permissions(server)).warnings).toContain('member_links_while_invite_only');
    await page.reload();
    await expect(statusLine(page)).toContainText('Connected');
    line = await whoCanInvite(page);
    await expect(line).toContainText('Who can invite: members and operators.');
    await expect(line).toHaveClass(/\bnotice\b/);
    await line.getByRole('button', { name: 'Change who can make member links' }).click();
    await expect(page.getByRole('checkbox', { name: 'Bring new people in, Members' })).toBeFocused();
  } finally {
    server.process.kill('SIGTERM');
  }
});

test('B1 an existing server never shows the setup card, and warns who can invite', async ({ meet, secrets }) => {
  const server = await startServer('b1-existing', (database) => {
    // What the freeze migration writes on a database with history.
    const db = new DatabaseSync(database);
    try {
      db.prepare(`UPDATE setup_choice SET choice = 'existing', chosen_by = NULL, chosen_at = ? WHERE id = 1`).run(Date.now());
    } finally {
      db.close();
    }
  });
  secrets.push(server.token);
  try {
    expect((await permissions(server)).setup_choice).toBe('existing');
    const { page } = await meet({ viewport: { width: 1440, height: 900 } });
    await ownerIn(page, server);
    await expect(page.getByRole('region', { name: 'What can members do?' })).toHaveCount(0);
    const line = await whoCanInvite(page);
    await expect(line).toHaveClass(/\bnotice\b/);
    // Neither the new card nor the older preset card.
    await expect(page.getByRole('region', { name: 'Set up this server' })).toHaveCount(0);
    await expect(page.getByRole('region', { name: 'What can members do?' })).toHaveCount(0);
  } finally {
    server.process.kill('SIGTERM');
  }
});

test('@cross B1 the sign-in page says one static sentence, and GET /v1/join is the same bytes whatever the member cell says', async ({ meet, secrets }) => {
  const server = await startServer('b1-signin');
  secrets.push(server.token);
  try {
    const joinBody = async () => {
      const res = await fetch(`${server.origin}/v1/join`, { signal: AbortSignal.timeout(10_000) });
      expect(res.status).toBe(200);
      return res.text();
    };
    const { page } = await meet();
    const frontDoor = async () => {
      await page.goto(server.appUrl);
      await expect(page.getByText(signInSentence)).toBeVisible();
      await expect(page.getByText(/invite-only/i)).toHaveCount(0);
      await expect(page.getByText(/who can invite/i)).toHaveCount(0);
      return page.locator('main.signin').innerText();
    };
    const withLinks = await joinBody();
    const pageWithLinks = await frontDoor();
    await setMemberLinks(server, false);
    expect((await permissions(server)).warnings).not.toContain('member_links_while_invite_only');
    expect(await joinBody()).toBe(withLinks);
    expect(await frontDoor()).toBe(pageWithLinks);
  } finally {
    server.process.kill('SIGTERM');
  }
});
