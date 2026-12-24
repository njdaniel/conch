// Issue #3255 (Permissions V2 B7a-6; 03-design.md §7 items 5 and 8, §5.6):
// against the real server, the owner asks "who can, and why" from the console
// for a member whose voice is turned off and for an agent whose sponsor is not
// in the channel its manifest grants, and reads the chain in words; the member
// asks "Why?" about their own denied item; and the owner previews the agent,
// sees its grants and the banner that marks it, and exits.
//
// The suite shares one server: the people, the agent and the channel have names
// no other spec uses, and the agent is hidden at the end.
import type { Page } from '@playwright/test';
import { createCredentialResponseV1, createPrincipalResponse } from '../src/schema/credential';
import { channelButton, expect, signIn, statusLine, test } from './fixtures';
import { call, ok, type World } from './world';

interface Made {
  readonly id: number;
  readonly name: string;
  readonly token: string;
}

async function made(world: World, secrets: string[], kind: 'agent' | 'human', name: string): Promise<Made> {
  const id = (await ok(world, world.tokens.operator, 'POST', '/v0/principals', createPrincipalResponse, { kind, name })).principal.id;
  const { token } = await ok(world, world.tokens.operator, 'POST', `/v1/principals/${String(id)}/credentials`, createCredentialResponseV1, { label: name });
  secrets.push(token);
  return { id, name, token };
}

function must(what: string, reply: { readonly status: number; readonly body: unknown }): unknown {
  expect(reply.status, `${what}: ${JSON.stringify(reply.body)}`).toBeLessThan(300);
  return reply.body;
}

async function ownerIn(page: Page, world: World): Promise<void> {
  await page.goto(world.appUrl);
  await page.getByLabel('Credential').or(page.locator('details.operator-signin summary')).first().waitFor();
  const disclosure = page.locator('details.operator-signin');
  if (!(await disclosure.evaluate((d) => (d as HTMLDetailsElement).open))) await disclosure.locator('summary').click();
  await page.getByLabel('Credential').fill(world.tokens.operator);
  await page.getByRole('button', { name: 'Use credential' }).click();
  await page.getByRole('button', { name: 'Continue anyway' }).click();
  await expect(statusLine(page)).toContainText('Connected');
}

const whyPanel = (page: Page) => page.getByRole('dialog', { name: 'Settings' }).getByRole('region', { name: /^Who can do what in / });

async function askWhy(page: Page, who: string, action: string, channel?: string): Promise<void> {
  const panel = whyPanel(page);
  await panel.getByRole('combobox', { name: 'Who' }).selectOption({ label: who });
  await panel.getByRole('combobox', { name: 'Action' }).selectOption({ label: action });
  if (channel !== undefined) await panel.getByRole('combobox', { name: 'Channel' }).selectOption({ label: `#${channel}` });
  await panel.getByRole('button', { name: 'Ask' }).click();
}

test('W3255 who can and why for a braked member and a sponsored agent, the member asks why, and the owner previews the agent', async ({ meet, secrets, world }) => {
  const tag = `w3255-${Date.now().toString(36).slice(-6)}`;
  const member = await made(world, secrets, 'human', `${tag}-dana`);
  const agent = await made(world, secrets, 'agent', `${tag}-bot`);
  // The agent's sponsor: an operator (a sponsor is one), who is not in the channel.
  const sponsor = await made(world, secrets, 'human', `${tag}-erin`);
  const channel = `${tag}-ops`;
  try {
    // The member's voice is off: the brake.
    must('turning dana voice off', await call(world, world.tokens.operator, 'PUT', `/v1/principals/${String(member.id)}/voice-permission`, { voice_allowed: false }));
    // A private channel of the owner and the agent; the agent's manifest grants
    // read and post in it. Its sponsor, erin, is not in it.
    const created = must('the channel', await call(world, world.tokens.operator, 'POST', '/v1/channels', { name: channel, visibility: 'private' })) as { channel: { id: number } };
    must('the agent joins', await call(world, world.tokens.operator, 'PUT', `/v1/channels/${channel}/members/${String(agent.id)}`, { can_decide: false }));
    must(
      'the manifest',
      await call(world, world.tokens.operator, 'PUT', `/v1/principals/${String(agent.id)}/manifest`, {
        display_name: agent.name,
        tier: 'C',
        capabilities: ['messages.read', 'messages.post'],
        channels: [{ channel_id: created.channel.id, permissions: ['read', 'post'] }],
      }),
    );
    must('erin is an operator', await call(world, world.tokens.operator, 'PUT', `/v1/principals/${String(sponsor.id)}/role`, { role: 'operator' }));
    must('erin sponsors the agent', await call(world, world.tokens.operator, 'PUT', `/v1/principals/${String(agent.id)}/sponsor`, { sponsor_id: sponsor.id }));

    const { page } = await meet({ viewport: { width: 1440, height: 900 } });
    await ownerIn(page, world);
    await page.getByRole('button', { name: 'Settings' }).click();
    await expect(whyPanel(page)).toBeVisible();

    // The braked member: No, and the brake in words.
    await askWhy(page, member.name, 'share their screen');
    const answer = whyPanel(page).getByRole('group', { name: 'Answer' });
    await expect(answer).toContainText(`No · Can ${member.name} share their screen?`);
    await expect(answer.getByRole('list', { name: 'Why' })).toContainText('Brake: their voice permission was turned off');

    // The sponsored agent, in its channel: the manifest grants read, and the
    // sponsor's ceiling suspends it.
    await askWhy(page, `${agent.name} (agent)`, 'read messages', channel);
    await expect(answer).toContainText(`No · Can ${agent.name} read messages in #${channel}?`);
    const chain = answer.getByRole('list', { name: 'Why' });
    await expect(chain).toContainText('Manifest: its manifest grants this');
    await expect(chain).toContainText("Suspended grant: its sponsor's limits suspend this grant");
    await expect(chain).toContainText('Sponsor:');

    // Preview as this agent, from its card in the channel's people.
    await page.getByRole('dialog', { name: 'Settings' }).getByRole('button', { name: 'Close', exact: true }).click();
    await channelButton(page, channel).click();
    const agents = page.getByRole('list', { name: 'Agents' });
    // At 1440 the people panel is open beside the channel.
    await expect(agents).toBeVisible();
    await agents.getByRole('button', { name: `Show sessions for ${agent.name}` }).click();
    await agents.getByRole('button', { name: `Preview as this agent: ${agent.name}` }).click();
    const band = page.getByRole('region', { name: 'Preview', exact: true });
    await expect(band).toContainText(`Previewing agent ${agent.name}`);
    await expect(band).toContainText(', read-only');
    await expect(band.locator('[data-identity="agent"]')).toBeVisible();
    const grants = page.getByRole('region', { name: 'Agent grants' });
    await expect(grants).toContainText('read messages, post messages');
    await expect(grants).toContainText(`#${channel}: read, post`);
    await expect(grants).toContainText(sponsor.name);
    await expect(grants).toContainText("suspended, because its sponsor isn't a member of that channel");
    await band.getByRole('button', { name: 'Exit preview' }).click();
    await expect(band).toHaveCount(0);
    await expect(channelButton(page, channel)).toBeVisible();

    // The member asks about their own denied item, and sees only that.
    const own = (await meet({ viewport: { width: 1440, height: 900 } })).page;
    await signIn(own, world, member.token, member.name);
    await own.getByRole('button', { name: 'Settings' }).click();
    const settings = own.getByRole('dialog', { name: 'Settings' });
    await expect(settings.getByRole('region', { name: /^Who can do what in / })).toHaveCount(0);
    const mine = settings.getByRole('list', { name: "What you can't do" });
    await mine.getByRole('button', { name: "Why can't you use voice?" }).click();
    await expect(mine.getByRole('group', { name: 'Answer' })).toContainText('No · Can you use voice?');
    await expect(mine.getByRole('group', { name: 'Answer' })).toContainText('Brake: your voice permission was turned off');
  } finally {
    must('hiding the agent', await call(world, world.tokens.operator, 'POST', `/v1/principals/${String(agent.id)}/hide`));
  }
});
