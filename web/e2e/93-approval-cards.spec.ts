// Issue #2688 (UX-20; approval-path, CLAUDE.md rule 3): an agent's ordinary
// approval, end to end in the browser. The agent opens an approval over the
// real /mcp door; alice, who decides approvals in the channel, sees a card
// with the request and is told an approval waits for her; bob, who does not
// decide, sees the same card read-only with the terminal command. Alice
// decides in the browser with a reason; her card, and bob's within the poll,
// turn resolved from the server's record ("Approved by alice · time ·
// reason"), and stay so after a reload. The agent sees the resolution, and
// the audit trail has the request, the decision and the resolution, in order.
//
// The suite shares one server, so the agent, the people and the channel have
// names no other spec uses, and the principals are removed at the end.
import { createCredentialResponseV1, createPrincipalResponse } from '../src/schema/credential';
import { getApprovalResponseV1 } from '../src/schema/approval';
import { expect, expectFits, openChannel, signIn, test } from './fixtures';
import { callAgent } from './ui-pass/agent';
import { call, ok, type World } from './world';

const stamp = Date.now().toString(36).slice(-6);
// The poll is every 4 s; a card appears or turns within two.
const poll = { timeout: 15_000 };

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

test('A2688 an agent approval, end to end: request, card and notice, decide in the browser, server-sourced resolution, audit', async ({ meet, secrets, world }) => {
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
  const channel = `apc-${stamp}`;
  const agent = await made('agent', `release-bot-${stamp}`);
  const alice = await made('human', `alice-${stamp}`);
  const bob = await made('human', `bob-${stamp}`);
  try {
    const created = must('channel', await call(world, owner, 'POST', '/v1/channels', { name: channel, visibility: 'private' })) as { channel: { id: number } };
    must('the agent joins', await call(world, owner, 'PUT', `/v1/channels/${channel}/members/${String(agent.id)}`, { can_decide: false }));
    must('alice decides', await call(world, owner, 'PUT', `/v1/channels/${channel}/members/${String(alice.id)}`, { can_decide: true }));
    must('bob watches', await call(world, owner, 'PUT', `/v1/channels/${channel}/members/${String(bob.id)}`, { can_decide: false }));
    must(
      'the manifest',
      await call(world, owner, 'PUT', `/v1/principals/${String(agent.id)}/manifest`, {
        display_name: agent.name,
        tier: 'C',
        capabilities: ['messages.post', 'approvals.request', 'approvals.check'],
        channels: [{ channel_id: created.channel.id, permissions: ['read', 'post'] }],
      }),
    );

    const a = await meet({ viewport: { width: 1440, height: 900 } });
    await signIn(a.page, world, alice.token, alice.name);
    await openChannel(a.page, channel);
    const b = await meet({ viewport: { width: 390, height: 844 }, deviceScaleFactor: 3, isMobile: true, hasTouch: true });
    await signIn(b.page, world, bob.token, bob.name);
    await openChannel(b.page, channel);

    // 1 Request: the agent opens an approval over MCP.
    const title = `Publish the release notes ${stamp}`;
    const raised = (await callAgent(world, agent.token, 'request_approval', {
      channel_id: created.channel.id,
      title,
      body: 'Publish <b>v1.2</b> notes to the blog.',
      options: [
        { id: 'approve', kind: 'approve', label: 'Approve' },
        { id: 'reject', kind: 'reject', label: 'Deny' },
      ],
      deadline: new Date(Date.now() + 60 * 60_000).toISOString(),
    })) as { id?: number; state?: string } | undefined;
    expect(raised?.state).toBe('pending');
    const id = raised?.id;
    if (typeof id !== 'number') throw new Error('request_approval returned no id');

    // 2 Notify: alice is told and sees the card, with who asked (an agent),
    // what, the options, the deadline and who decides.
    const card = a.page.getByRole('article', { name: `Approval #${String(id)}` });
    await expect(card).toBeVisible(poll);
    await expect(a.page.getByRole('status').filter({ hasText: 'An approval waits for your decision.' })).toHaveCount(1);
    await expect(card).toContainText(title);
    await expect(card).toContainText(agent.name);
    await expect(card.getByText('Agent', { exact: true })).toBeVisible();
    await expect(card).toContainText('Publish <b>v1.2</b> notes to the blog.');
    expect(await card.locator('b').count()).toBe(0);
    await expect(card).toContainText('Approve · Reject: Deny');
    await expect(card).toContainText('Deadline');
    // alice does not manage the channel, so the server tells her only that
    // she decides, not who else does (issue #450).
    await expect(card).toContainText('You, and anyone else who decides approvals in this channel');
    await expect(card.getByText('Approver', { exact: true })).toBeVisible();
    await expect(card.getByRole('button', { name: 'Approve' })).toBeVisible();
    await expect(card.getByRole('button', { name: 'Reject: Deny' })).toBeVisible();

    // bob may see it, not decide it: no controls, and the terminal command.
    const bobCard = b.page.getByRole('article', { name: `Approval #${String(id)}` });
    await expect(bobCard).toBeVisible(poll);
    await expect(bobCard).toContainText('conch approvals');
    await expect(bobCard.getByRole('button')).toHaveCount(0);
    await expect(bobCard.getByText('Approver', { exact: true })).toHaveCount(0);
    await expectFits(b.page, '390×844: the read-only approval card');

    // 3 Decide: alice approves in the browser, with a reason.
    const reason = `Notes reviewed ${stamp}.`;
    await card.getByLabel('Reason').fill(reason);
    await card.getByRole('button', { name: 'Approve' }).click();

    // 4 Resolve: the card's decided line is the server's record.
    const line = new RegExp(`^Approved by ${alice.name} · \\d{2}:\\d{2} · ${reason.replace('.', '\\.')}$`);
    await expect(card.getByRole('list', { name: 'Decision' }).getByText(line)).toBeVisible(poll);
    await expect(card.getByRole('button', { name: /Approve|Reject/ })).toHaveCount(0);
    const record = await ok(world, owner, 'GET', `/v1/approvals/${String(id)}`, getApprovalResponseV1);
    expect(record.approval.state).toBe('resolved');
    expect(record.resolution?.outcome).toBe('approved');
    expect(record.resolution?.decisions).toEqual([expect.objectContaining({ principal_id: alice.id, option_id: 'approve', reason })]);
    // bob's card turns too, within the poll: a decision made elsewhere.
    await expect(bobCard.getByRole('list', { name: 'Decision' }).getByText(line)).toBeVisible(poll);
    await expect(bobCard.getByText('Approver', { exact: true })).toHaveCount(0);
    // And it is the same after a reload.
    await a.page.reload();
    await expect(a.page.getByRole('article', { name: `Approval #${String(id)}` }).getByText(line)).toBeVisible(poll);

    // The agent sees the same resolution.
    const checked = (await callAgent(world, agent.token, 'check_decision', { approval_id: id })) as { state?: string; resolution?: { outcome?: string } } | undefined;
    expect(checked?.state).toBe('resolved');
    expect(checked?.resolution?.outcome).toBe('approved');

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
    for (const id of [agent.id, alice.id, bob.id]) await call(world, owner, 'POST', `/v1/principals/${String(id)}/hide`);
  }
});
