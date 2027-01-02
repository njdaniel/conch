import { spawn, spawnSync } from 'node:child_process';
import { closeSync, mkdtempSync, openSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { createChannelResponse, openDMResponseV1, redeemInviteResponseV1 } from '../src/schema/generated';
import { makeMemberLink } from './api';
import { accountPassword, expect, openChannel, signInWithPassword, statusLine, test } from './fixtures';
import { ok, repoRoot, safePath } from './world';

const buffer = (globalThis as unknown as { Buffer: { from(value: string): Uint8Array<ArrayBuffer> } }).Buffer;

test('#3944 a full upload allowance leaves the same refusal and Retry in a channel and a DM', async ({ meet, secrets, world }) => {
  const dir = mkdtempSync(join(world.root, 'dm-upload-quota-'));
  const data = join(dir, 'data');
  const env = { PATH: safePath(), HOME: dir, XDG_CONFIG_HOME: join(dir, 'config'), TMPDIR: join(world.root, 'tmp') };
  const conchd = join(world.root, 'bin', 'conchd');
  const boot = spawnSync(conchd, ['bootstrap-operator', '--data', data, '--name', 'quota-operator'], {
    cwd: dir, env, encoding: 'utf8', timeout: 20_000,
  });
  if (boot.status !== 0 || boot.stdout.trim() === '') throw new Error('Could not bootstrap the upload quota server');
  const operator = boot.stdout.trim();
  secrets.push(operator);
  const logPath = join(dir, 'conchd.log');
  const log = openSync(logPath, 'a');
  const child = spawn(conchd, ['serve', '--listen', '127.0.0.1:0', '--data', data, '--web-dir',
    join(repoRoot, 'web', 'dist'), '--max-total-upload-bytes', '8'], { cwd: dir, env, stdio: ['ignore', log, log] });
  closeSync(log);
  try {
    let origin = '';
    await expect.poll(async () => {
      const address = /conchd \S+ listening on (\S+:\d+) /.exec(readFileSync(logPath, 'utf8'))?.[1];
      if (address === undefined) return false;
      origin = `http://${address}`;
      const health = await fetch(`${origin}/healthz`, { signal: AbortSignal.timeout(2_000) }).catch(() => undefined);
      return health?.ok === true;
    }).toBe(true);
    const local = { ...world, origin, appUrl: `${origin}/app/` };
    const channel = 'quota-room';
    await ok(local, operator, 'POST', '/v0/channels', createChannelResponse, { name: channel });
    const { code } = await makeMemberLink(local, operator, { kind: 'member', max_uses: 2, landing_channels: [channel] });
    secrets.push(code);
    const redeem = (name: string) => ok(local, '', 'POST', '/v2/invites/redeem', redeemInviteResponseV1, { code, name, password: accountPassword });
    const alice = await redeem('quota-alice');
    const bob = await redeem('quota-bob');
    secrets.push(alice.token, bob.token);
    const { conversation } = await ok(local, alice.token, 'POST', '/v1/dms', openDMResponseV1, { peer_id: bob.principal.id });

    const { page } = await meet({ serviceWorkers: 'block' });
    await page.goto(local.appUrl);
    await signInWithPassword(page, 'quota-alice');
    await expect(statusLine(page)).toContainText('Connected');
    await page.getByRole('navigation', { name: 'Direct messages' }).getByRole('button', { name: /^quota-bob\b/ }).click();
    const dm = page.getByRole('region', { name: 'Conversation with quota-bob' });
    const text = dm.getByRole('textbox', { name: 'Message to quota-bob' });
    const send = dm.getByRole('button', { name: 'Send', exact: true });
    const picker = dm.getByLabel('Attach a file');
    const dmUpload = `/v1/dms/${String(conversation.id)}/files`;
    const uploadReply = (path: string) => page.waitForResponse((reply) =>
      reply.request().method() === 'POST' && new URL(reply.url()).pathname === path);

    await picker.setInputFiles({ name: 'fills-allowance.txt', mimeType: 'text/plain', buffer: buffer.from('12345678') });
    await send.click();
    await expect(dm.getByRole('button', { name: 'Download fills-allowance.txt' })).toBeVisible();

    const filename = 'next.txt';
    const next = { name: filename, mimeType: 'text/plain', buffer: buffer.from('x') };
    const retryName = `Retry upload of ${filename}`;
    const removeName = `Remove ${filename}`;
    const line = `${filename}: You've reached your limit for uploaded files on this server.`;
    await openChannel(page, channel);
    await page.getByLabel('Choose files').setInputFiles(next);
    await page.getByRole('button', { name: 'Send', exact: true }).click();
    const files = page.getByRole('list', { name: 'Files to send' });
    await expect(files.getByRole('alert')).toHaveText(line);
    await expect(files.getByRole('button', { name: retryName })).toBeEnabled();
    await files.getByRole('button', { name: removeName }).click();

    await page.getByRole('navigation', { name: 'Direct messages' }).getByRole('button', { name: /^quota-bob\b/ }).click();
    const draft = 'Send these words without the file.';
    await text.fill(draft);
    const [refused] = await Promise.all([uploadReply(dmUpload), picker.setInputFiles(next)]);
    expect(refused.status()).toBe(429);
    expect(await refused.headerValue('Retry-After')).toBeNull();
    expect(await refused.json()).toMatchObject({ code: 'upload_quota_exceeded' });
    await expect(dm.getByRole('alert')).toHaveText(line);
    await expect(text).toHaveValue(draft);
    await expect(send).toBeDisabled();

    const retry = dm.getByRole('button', { name: retryName });
    await expect(retry).toBeEnabled();
    const [retried] = await Promise.all([uploadReply(dmUpload), retry.click()]);
    expect(retried.status()).toBe(429);
    await expect(dm.getByRole('alert')).toHaveText(line);
    await dm.getByRole('button', { name: removeName }).click();
    await expect(text).toHaveValue(draft);
    await send.click();
    await expect(dm.getByRole('log', { name: 'Messages' }).getByText(draft, { exact: true })).toBeVisible();
    await expect(dm.getByRole('button', { name: `Download ${filename}` })).toHaveCount(0);
  } finally {
    if (child.exitCode === null && child.signalCode === null) {
      const exited = new Promise<void>((resolve) => { child.once('exit', () => { resolve(); }); });
      child.kill('SIGTERM');
      await exited;
    }
  }
});
