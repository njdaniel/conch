// Issue #2689 (UX-20; approval-path, CLAUDE.md rule 3): the notify step of
// the approval chain in the browser. An agent opens an approval over the real
// /mcp door in a channel the approvers are not reading. alice (desktop) and
// carol (phone), who decide approvals there, see a count of 1 on the
// Notifications button (the phone's bell), and alice a badge on the channel's
// row; bob, who may see it but not decide, sees no count. carol's "Needs your
// decision" entry opens the channel at the card on her phone. alice decides
// from the entry; the count and the badge clear within the poll, on both
// approvers' pages, and the audit trail has the request, the decision and the
// resolution, in order.
//
// The suite shares one server, so the agent, the people and the channels have
// names no other spec uses, and the principals are removed at the end.
import type { Page } from '@playwright/test';
import { createCredentialResponseV1, createPrincipalResponse } from '../src/schema/credential';
import { getApprovalResponseV1 } from '../src/schema/approval';
import { channelButton, expect, expectFits, openChannel, signIn, test } from './fixtures';
import { callAgent } from './ui-pass/agent';
import { call, ok, type World } from './world';

const stamp = Date.now().toString(36).slice(-6);
// The poll is every 4 s; a count appears or clears within two.
const poll = { timeout: 15_000 };
const one = '1 approval waits for your decision';

interface AuditLine {
  readonly actor: string;
  readonly action: string;
  readonly subject: string;
}

async function audit(world: World): Promise<AuditLine[]> {
  const reply = await call(world, world.tokens.operator, 'GET', '/v1/audit');
  expect(reply.status).toBe(200);
  const text = typeof reply.body === 'string' ? reply.body : JSON.stringify(reply.body);
  return text
    .split('\n')
    .filter((l) => l !== '')
    .map((l) => JSON.parse(l) as AuditLine);
}

const bell = (page: Page) => page.getByRole('button', { name: /^Notifications/ });
const bellCount = (page: Page) => bell(page).locator('.decision-count');

test('A2689 the waiting-decision count: an agent asks, the approvers are told, one decides, the count clears, audit', async ({ meet, secrets, world }) => {
  const owner = world.tokens.operator;
  const must = (what: string, reply: { readonly status: number; readonly body: unknown }) => {
    expect(reply.status, `${what}: ${JSON.stringify(reply.body)}`).toBeLessThan(300);
    return reply.body;
  };
  const made = async (kind: 'agent' | 'human', name: string) => {
    const id = (await ok(world, owner, 'POST', '/v0/principals', createPrincipalResponse, { kind, name })).principal.id;
    const token = (await ok(world, owner, 'POST', `/v1/principals/${String(id)}/credentials`, createCredentialResponseV1, { label: name })).token;
    secrets.push(token);
    return { id, name, token };
  };
  const channel = `dcn-${stamp}`;
  const elsewhere = `dco-${stamp}`;
  const agent = await made('agent', `deploy-bot-${stamp}`);
  const alice = await made('human', `alice-${stamp}`);
  const carol = await made('human', `carol-${stamp}`);
  const bob = await made('human', `bob-${stamp}`);
  try {
    const created = must('channel', await call(world, owner, 'POST', '/v1/channels', { name: channel, visibility: 'private' })) as { channel: { id: number } };
    must('the other channel', await call(world, owner, 'POST', '/v1/channels', { name: elsewhere, visibility: 'private' }));
    must('the agent joins', await call(world, owner, 'PUT', `/v1/channels/${channel}/members/${String(agent.id)}`, { can_decide: false }));
    for (const [who, decides] of [
      [alice, true],
      [carol, true],
      [bob, false],
    ] as const) {
      // alice manages the channel too: her row carries the most marks.
      must(`${who.name} joins`, await call(world, owner, 'PUT', `/v1/channels/${channel}/members/${String(who.id)}`, { can_decide: decides, ...(who === alice ? { manages: true } : {}) }));
      must(`${who.name} joins the other`, await call(world, owner, 'PUT', `/v1/channels/${elsewhere}/members/${String(who.id)}`, { can_decide: false }));
    }
    must(
      'the manifest',
      await call(world, owner, 'PUT', `/v1/principals/${String(agent.id)}/manifest`, {
        display_name: agent.name,
        tier: 'C',
        capabilities: ['messages.post', 'approvals.request', 'approvals.check'],
        channels: [{ channel_id: created.channel.id, permissions: ['read', 'post'] }],
      }),
    );

    // The approvers read another channel; bob reads the approval's.
    const a = await meet({ viewport: { width: 1440, height: 900 } });
    await signIn(a.page, world, alice.token, alice.name);
    await openChannel(a.page, elsewhere);
    const c = await meet({ viewport: { width: 390, height: 844 }, deviceScaleFactor: 3, isMobile: true, hasTouch: true });
    await signIn(c.page, world, carol.token, carol.name);
    await openChannel(c.page, elsewhere);
    const b = await meet({ viewport: { width: 390, height: 844 }, deviceScaleFactor: 3, isMobile: true, hasTouch: true });
    await signIn(b.page, world, bob.token, bob.name);
    await openChannel(b.page, channel);
    await expect(bellCount(a.page)).toHaveCount(0);

    // The agent says something first, so alice's row also has an unread count.
    await callAgent(world, agent.token, 'post_message', { channel, body: `Build 42 is ready ${stamp}.` });

    // 1 Request: the agent opens an approval over MCP.
    const title = `Deploy the staging build ${stamp}`;
    const raised = (await callAgent(world, agent.token, 'request_approval', {
      channel_id: created.channel.id,
      title,
      body: 'Deploy build 42 to staging.',
      options: [
        { id: 'approve', kind: 'approve', label: 'Approve' },
        { id: 'reject', kind: 'reject', label: 'Deny' },
      ],
      deadline: new Date(Date.now() + 60 * 60_000).toISOString(),
    })) as { id?: number; state?: string } | undefined;
    expect(raised?.state).toBe('pending');
    const id = raised?.id;
    if (typeof id !== 'number') throw new Error('request_approval returned no id');

    // 2 Notify: alice is told without opening the channel: the count on the
    // Notifications button, said in words, and a badge on the channel's row.
    await expect(bell(a.page)).toHaveAccessibleName(new RegExp(`^Notifications.*${one}$`), poll);
    await expect(bellCount(a.page)).toHaveText('1');
    const badge = a.page.getByRole('navigation', { name: 'Channels' }).getByRole('img', { name: one });
    await expect(badge).toBeVisible();
    await expect(badge).toHaveText('1');
    // The row stays one line in the 15rem column: the manager mark, the
    // waiting count, the unread count and the ⋯ beside the name, none wrapped.
    const row = a.page.getByRole('navigation', { name: 'Channels' }).getByRole('listitem').filter({ has: a.page.getByRole('button', { name: channel, exact: true }) });
    await expect(row.getByText('manages', { exact: true })).toBeVisible();
    await expect(row.getByRole('img', { name: /unread$/ })).toBeVisible(poll);
    const middleOf = (what: string, box: { readonly y: number; readonly height: number } | null) => {
      if (box === null) throw new Error(`${what} has no box`);
      return box.y + box.height / 2;
    };
    const middle = middleOf('the channel button', await channelButton(a.page, channel).boundingBox());
    for (const [what, el] of [
      ['the waiting count', badge],
      ['the unread count', row.getByRole('img', { name: /unread$/ })],
      ['the actions menu', row.getByRole('button', { name: `Actions for ${channel}` })],
    ] as const) {
      expect(Math.abs((middleOf(what, await el.boundingBox())) - middle), `${what} on the channel's line`).toBeLessThan(4);
    }
    await expect(channelButton(a.page, channel)).toHaveAttribute('aria-describedby', new RegExp(`(^| )${(await badge.getAttribute('id')) ?? 'none'}( |$)`));

    // carol's phone bell shows the count, and its entry opens the card in Chat.
    await expect(bellCount(c.page)).toBeVisible(poll);
    await expect(bellCount(c.page)).toHaveText('1');
    await expect(bell(c.page)).toHaveAccessibleName(new RegExp(one));
    await expectFits(c.page, '390×844: the bell with a waiting decision');
    await bell(c.page).click();
    // The open panel fits the phone: no entry is cut at either edge.
    const phoneEntry = c.page.getByRole('list', { name: 'Needs your decision' }).getByRole('button', { name: `${title}, in #${channel}` });
    await expect(phoneEntry).toBeVisible();
    for (const [what, el] of [
      ['the panel', c.page.getByRole('region', { name: 'Notifications' })],
      ['the entry', phoneEntry],
    ] as const) {
      const box = await el.boundingBox();
      if (box === null) throw new Error(`${what} has no box`);
      expect(box.x, `${what}'s left edge on screen`).toBeGreaterThanOrEqual(0);
      expect(box.x + box.width, `${what}'s right edge on screen`).toBeLessThanOrEqual(390);
    }
    await expectFits(c.page, '390×844: the open Notifications panel');
    await c.page.getByRole('list', { name: 'Needs your decision' }).getByRole('button', { name: `${title}, in #${channel}` }).click();
    const carolCard = c.page.getByRole('article', { name: `Approval #${String(id)}` });
    await expect(carolCard).toBeVisible(poll);
    await expect(carolCard).toBeFocused();
    await expect(carolCard.getByRole('button', { name: 'Approve' })).toBeVisible();

    // bob may see it, not decide it: his card is read-only and he has no count.
    const bobCard = b.page.getByRole('article', { name: `Approval #${String(id)}` });
    await expect(bobCard).toBeVisible(poll);
    await expect(bobCard).toContainText('conch approvals');
    await expect(bellCount(b.page)).toHaveCount(0);
    await expect(bell(b.page)).not.toHaveAccessibleName(/decision/);

    // 3 Decide: alice opens "Needs your decision" and approves at the card.
    await bell(a.page).click();
    const entry = a.page.getByRole('list', { name: 'Needs your decision' }).getByRole('button', { name: `${title}, in #${channel}` });
    await expect(entry).toBeVisible();
    await entry.click();
    const card = a.page.getByRole('article', { name: `Approval #${String(id)}` });
    await expect(card).toBeVisible(poll);
    await expect(card).toBeFocused();
    const reason = `Staging checked ${stamp}.`;
    await card.getByLabel('Reason').fill(reason);
    await card.getByRole('button', { name: 'Approve' }).click();

    // 4 Resolve: the server's record, and the count and badge clear within
    // the poll, on alice's page and carol's.
    const line = new RegExp(`^Approved by ${alice.name} · \\d{2}:\\d{2} · ${reason.replace('.', '\\.')}$`);
    await expect(card.getByRole('list', { name: 'Decision' }).getByText(line)).toBeVisible(poll);
    await expect(bellCount(a.page)).toHaveCount(0, poll);
    await expect(bell(a.page)).not.toHaveAccessibleName(/decision/);
    await expect(a.page.getByRole('img', { name: one })).toHaveCount(0);
    await expect(bellCount(c.page)).toHaveCount(0, poll);
    const record = await ok(world, owner, 'GET', `/v1/approvals/${String(id)}`, getApprovalResponseV1);
    expect(record.approval.state).toBe('resolved');
    expect(record.resolution?.outcome).toBe('approved');

    // 5 Audit, in order: the agent's request, alice's decision, the resolution.
    const lines = await audit(world);
    const subject = `approval:${String(id)}`;
    const wanted: readonly (readonly [string, string | null])[] = [
      ['approval_created', `principal:${String(agent.id)}`],
      ['decision_cast', `principal:${String(alice.id)}`],
      ['approval_resolved', null],
    ];
    let from = -1;
    for (const [action, actor] of wanted) {
      const at = lines.findIndex((l, i) => i > from && l.action === action && l.subject === subject);
      expect(at, `${action} on ${subject} after the one before it`).toBeGreaterThan(from);
      if (actor !== null) expect(lines[at]?.actor, `${action}'s actor`).toBe(actor);
      from = at;
    }
  } finally {
    for (const id of [agent.id, alice.id, carol.id, bob.id]) await call(world, owner, 'POST', `/v1/principals/${String(id)}/hide`);
  }
});
