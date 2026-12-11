// The UI pass's capture (.claude/skills/ui-pass/SKILL.md): screenshots of the
// client through the sign-in, chat, DM, settings, agent, talk, stream and
// public download flows, at three sizes,
// against the e2e world (and a real LiveKit for voice). A failed step goes in
// the manifest and the capture goes on, so one broken state never hides the rest.
//
// People and sizes:
// - alice: a desktop browser, 1440×900;
// - bob: a phone, 390×844;
// - carol: 1215×900 with the desktop presentation and strip (drawDesktopStrip).
//   The packaged app's own voice needs the Rust helper, so the capture runs
//   the desktop layout in Chromium with browser voice.
import { mkdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import type { Browser, BrowserContextOptions, Locator, Page } from '@playwright/test';
import {
  createCredentialResponseV1, createPrincipalResponse, listApprovalsResponseV1,
  loginResponseV1, type CastDecisionRequestV1, type Option,
} from '../../src/schema/generated';
import { post } from '../api';
import {
  accountPassword, closeAll, credentialField, drawDesktopStrip, expect, messages, openChannel, rememberPushToTalk,
  say, showView, signInWithPassword, test,
} from '../fixtures';
import { enter, inbound, joinVoice, keepConnections, leave, leaveVoice, type Someone } from '../people';
import { dockerAvailable, startVoiceWorld, watchPage, type Member, type VoiceWorld } from '../voice-world';
import { call, ok, type World } from '../world';
import { callAgent, makeAgent } from './agent';
import { busyHistoryBody, busyHistoryCount, enrollPassword, frameDesktopDm, openDesktopSignIn, seedBusyHistory, signInDesktop } from './client';
import { downloadCapturePlan } from './download';

const out = process.env['CONCH_UI_OUT'] ?? fileURLToPath(new URL('../../test-results-ui/shots', import.meta.url));
const clientFlows = ['signin', 'chat', 'dm', 'settings', 'agent', 'talk', 'stream'] as const;
const flows = new Set((process.env['CONCH_UI_FLOWS'] ?? 'talk,stream').split(',').map((f) => f.trim()));
if (flows.has('all')) for (const flow of [...clientFlows, 'get-conch']) flows.add(flow);

interface Shot {
  readonly step: string;
  readonly person: string;
  readonly size: string;
  readonly file: string;
  readonly note: string;
}
interface Failure {
  readonly step: string;
  readonly error: string;
}

const voice = (page: Page): Locator => page.getByRole('region', { name: 'Voice' });
const tile = (page: Page, name: string): Locator => page.locator('.call-share').filter({ hasText: `${name} · LIVE` });
const inbox = (page: Page): Locator => page.getByRole('navigation', { name: 'Direct messages' });
const messageButton = (page: Page, peer: string): Locator => page.getByRole('region', { name: 'Members list', exact: true })
  .getByRole('region', { name: 'Community members', exact: true })
  .getByRole('button', { name: `Message ${peer}`, exact: true });
const dm = (page: Page, peer: string): Locator => page.getByRole('region', { name: `Conversation with ${peer}`, exact: true });
const dmLog = (page: Page, peer: string): Locator => dm(page, peer).getByRole('log', { name: 'Messages', exact: true });
const settings = (page: Page): Locator => page.getByRole('dialog', { name: 'Settings' });

const clients = [
  ['alice', '1440×900 browser', { viewport: { width: 1440, height: 900 } }],
  ['bob', '390×844 phone', { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 }],
  ['carol', '1215×900 desktop layout', { viewport: { width: 1215, height: 900 } }],
] as const satisfies readonly (readonly ['alice' | 'bob' | 'carol', string, BrowserContextOptions])[];

// The voice fixture issues operator-made credentials, for which whoami omits
// capabilities.dm. DM routes require a credential the member made, so enroll
// the same account and sign in anew (carol's desktop sign-in already is one).
async function passwordMember(world: World, vw: VoiceWorld, member: Member): Promise<Member> {
  await enrollPassword(world, member, vw.addSecret);
  const login = await ok(world, '', 'POST', '/v1/login', loginResponseV1, { name: member.name, password: accountPassword });
  if (login.next !== 'signed_in') throw new Error(`${member.name} did not get a member sign-in`);
  vw.addSecret(login.token);
  return { ...member, token: login.token };
}

async function enterDesktop(browser: Browser, vw: VoiceWorld, member: Member, options: BrowserContextOptions): Promise<Someone> {
  const context = await browser.newContext(options);
  try {
    await rememberPushToTalk(context);
    const page = await context.newPage();
    const watch = await watchPage(page, vw);
    await page.addInitScript(keepConnections);
    const signedIn = await signInDesktop(page, vw, member, vw.addSecret);
    await openChannel(page, vw.channel);
    return { page, context, watch, member: signedIn, channel: vw.channel, close: () => leave({ context }) };
  } catch (err) {
    await closeAll(context);
    throw err;
  }
}

async function openDm(page: Page, peer: string): Promise<void> {
  await expect(inbox(page).getByLabel('Who can message me')).toHaveValue('everyone');
  const members = page.getByRole('button', { name: 'Members', exact: true });
  if ((await members.getAttribute('aria-expanded')) === 'false') await members.click();
  await messageButton(page, peer).click();
  await expect(dm(page, peer)).toBeVisible();
}

async function sendDm(page: Page, peer: string, body: string): Promise<void> {
  const transcript = dm(page, peer);
  await transcript.getByRole('textbox', { name: `Message to ${peer}`, exact: true }).fill(body);
  const [response] = await Promise.all([
    page.waitForResponse((r) =>
      r.request().method() === 'POST' && /^\/v1\/dms\/\d+\/messages$/.test(new URL(r.url()).pathname)),
    transcript.getByRole('button', { name: 'Send', exact: true }).click(),
  ]);
  expect(response.ok(), `sending a DM to ${peer} returned HTTP ${String(response.status())}`).toBe(true);
  await expect(dmLog(page, peer).getByText(body, { exact: true })).toBeVisible();
}

async function showInViewport(target: Locator): Promise<void> {
  await expect(target).toBeVisible();
  await target.scrollIntoViewIfNeeded();
  await expect(target).toBeInViewport();
}

async function frameSettings(target: Locator): Promise<void> {
  await expect(target).toBeVisible();
  await target.evaluate((anchor) => {
    const drawer = anchor.closest('[role="dialog"]');
    const header = drawer?.querySelector('.drawer-head') ?? null;
    if (drawer === null || header === null) throw new Error('Settings drawer header is missing');
    drawer.scrollTop += anchor.getBoundingClientRect().top - header.getBoundingClientRect().bottom - 12;
  });
  await expect(target).toBeInViewport();
}

// A state that fails is recorded and skipped; the capture goes on.
function bestEffort(failures: Failure[]) {
  return async (name: string, act: () => Promise<void>): Promise<boolean> => {
    try {
      await act();
      return true;
    } catch (err) {
      failures.push({ step: name, error: String(err).slice(0, 300) });
      return false;
    }
  };
}

// Two animation frames and a short pause, so transitions and late layout settle.
async function settle(page: Page, ms = 400): Promise<void> {
  await page.evaluate(() => new Promise<void>((resolve) => {
    requestAnimationFrame(() => { requestAnimationFrame(() => { resolve(); }); });
  }));
  await page.waitForTimeout(ms);
}

test('capture the client flows', async ({ browser, meet, world }, info) => {
  info.skip(!clientFlows.some((flow) => flows.has(flow)), 'client flows were not selected');
  if (!dockerAvailable()) {
    info.skip(true, 'the capture needs Docker for the pinned LiveKit image');
    return;
  }
  mkdirSync(out, { recursive: true });
  const shots: Shot[] = [];
  const failures: Failure[] = [];
  const step = bestEffort(failures);
  let service: VoiceWorld | undefined;
  const people: { readonly name: string; size: string; readonly p: Someone }[] = [];
  let n = 0;

  const save = async (state: string, note: string, page: Page, name: string, size: string): Promise<void> => {
    const file = `${String(n).padStart(2, '0')}-${state}-${name}.png`;
    await step(`${state} (${name} screenshot)`, async () => {
      await page.bringToFront();
      await settle(page);
      await page.screenshot({ path: join(out, file) });
      shots.push({ step: state, person: name, size, file, note });
    });
  };
  const shoot = async (state: string, note: string, only?: readonly string[]): Promise<void> => {
    n += 1;
    for (const { name, size, p } of people) {
      if (only === undefined || only.includes(name)) await save(state, note, p.page, name, size);
    }
  };

  // Wait for the state separately in each view. One client may miss a state
  // the others reached, and its screenshot would then tell the wrong story.
  const capture = async (state: string, note: string, act: (p: Someone) => Promise<void> | Promise<string | undefined>, only?: readonly string[]): Promise<void> => {
    n += 1;
    for (const { name, size, p } of people) {
      if (only !== undefined && !only.includes(name)) continue;
      let shotNote = note;
      if (await step(`${state} (${name})`, async () => {
        await p.page.bringToFront();
        shotNote = await act(p) ?? note;
      })) await save(state, shotNote, p.page, name, size);
    }
  };

  try {
    await step('start the capture world', async () => { service = await startVoiceWorld(world); });
    const vw = service;
    if (vw === undefined) return;
    const local = { ...world, origin: vw.origin, appUrl: vw.appUrl, tokens: { ...world.tokens, operator: vw.operator } };
    if (flows.has('signin')) {
      const signedOut: { name: string; size: string; page: Page }[] = [];
      n += 1;
      for (const [name, layout, options] of clients) {
        await step(`${name} opens sign-in`, async () => {
          const { page } = await meet(options);
          if (name === 'carol') await openDesktopSignIn(page, vw);
          else await page.goto(vw.appUrl);
          await expect(page.getByRole('button', { name: 'Sign in', exact: true })).toBeVisible();
          let size: string = layout;
          if (name === 'carol' && !await step('sign-in desktop strip', async () => { await drawDesktopStrip(page, { origin: vw.origin }); })) {
            size = '1215×900 desktop layout (strip failed)';
          }
          signedOut.push({ name, size, page });
          await save('signin-empty', 'Signed out at the password form.', page, name, size);
        });
      }
      n += 1;
      for (const { name, size, page } of signedOut) {
        if (await step(`${name} submits a wrong password`, async () => {
          await signInWithPassword(page, name, 'a wrong password for the capture');
          await expect(page.getByRole('alert')).toHaveText('The name or password is not right.');
        })) await save('signin-error', 'The password form shows a refused sign-in.', page, name, size);
      }
      n += 1;
      for (const { name, size, page } of signedOut) {
        if (await step(`${name} opens the operator disclosure`, async () => {
          await expect(await credentialField(page)).toBeVisible();
        })) await save('signin-operator', 'The operator or script disclosure is open.', page, name, size);
      }
    }

    // Keep the rotated credential even if the desktop page misses its state.
    let carolForHistory: Member | undefined;
    for (const [name, size, context] of clients) {
      await step(`${name} signs in and opens #${vw.channel}`, async () => {
        let p: Someone;
        if (name === 'carol') {
          carolForHistory = await enrollPassword(local, vw.carol, vw.addSecret);
          p = await enterDesktop(browser, vw, carolForHistory, context);
        } else {
          const member = flows.has('dm') || flows.has('settings') ? await passwordMember(local, vw, vw[name]) : vw[name];
          p = await enter(browser, vw, member, { context });
        }
        // Registered before anything else can fail, so cleanup always closes her.
        const person: (typeof people)[number] = { name, size, p };
        people.push(person);
        // Record a strip failure on the desktop layout and in the manifest.
        if (name === 'carol' && !await step('carol draws the desktop strip', async () => {
          await drawDesktopStrip(p.page, { origin: vw.origin, account: p.member.name });
        })) {
          person.size = '1215×900 desktop layout (strip failed)';
        }
      });
    }
    const alice = people.find(({ name }) => name === 'alice')?.p;
    const bob = people.find(({ name }) => name === 'bob')?.p;
    const carol = people.find(({ name }) => name === 'carol')?.p;

    if (flows.has('dm') && carol !== undefined) {
      await step('carol loads the desktop-layout DM inbox', async () => {
        await expect(inbox(carol.page).getByLabel('Who can message me')).toHaveValue('everyone');
      });
    }
    await shoot('lobby', 'Signed in, channel open, nobody in voice.');

    if (flows.has('chat')) {
      const root = 'The release notes are ready for review.';
      const reply = 'I checked the screenshots. They are ready to share.';
      const row = (page: Page) => messages(page).getByRole('listitem').filter({ hasText: root });
      const thread = (page: Page) => page.getByRole('region', { name: /^Thread around / });
      await capture('chat-empty', 'An empty channel and its composer.', async ({ page }) => {
        await expect(messages(page).getByText('No messages here that you can see yet.')).toBeVisible();
      });
      if (alice !== undefined && await step('alice sends a channel message', async () => { await say(alice.page, vw.channel, root); })) {
        await capture('chat-message', 'The channel after alice sends a message.', async ({ page }) => {
          await expect(row(page)).toBeVisible();
        });
        if (bob !== undefined) await step('bob replies in a thread', async () => {
          await row(bob.page).getByRole('button', { name: /^More actions for / }).press('Enter');
          await row(bob.page).getByRole('menuitem', { name: 'Reply', exact: true }).click();
          await thread(bob.page).getByRole('textbox', { name: /^Reply to (?!.*'s message, )/ }).fill(reply);
          await thread(bob.page).getByRole('button', { name: 'Send reply' }).click();
          await expect(thread(bob.page).getByText(reply, { exact: true })).toBeVisible();
        });
        await capture('chat-thread', 'The open thread with the root message and reply.', async ({ page }) => {
          if (!await thread(page).isVisible()) await row(page).getByRole('button', { name: '1 reply', exact: true }).click();
          await expect(thread(page).getByText(reply, { exact: true })).toBeVisible();
        });
        for (const { name, p: { page } } of people) {
          await step(`${name} closes the thread`, async () => {
            if (await thread(page).isVisible()) await thread(page).getByRole('button', { name: 'Close thread' }).click();
          });
        }
      }

      if (alice !== undefined) {
        const longBody = 'The release checklist covers browser sign-in, channel history, pinned messages, screen sharing, voice recovery, notification permissions and the mobile drawer. '.repeat(5).trim();
        if (await step('alice sends a long message', async () => { await say(alice.page, vw.channel, longBody); })) {
          await capture('chat-long-message', 'A long message wrapping in the channel feed.', async ({ page }) => {
            await showInViewport(messages(page).getByText(longBody, { exact: true }));
          });
        }

        const longName = 'Alexandria Montgomery-Worthington, Release Coordination and Documentation';
        const namedBody = 'I have updated the release checklist.';
        if (await step('a member with a long display name posts in the channel', async () => {
          const { principal } = await ok(local, vw.operator, 'POST', '/v0/principals', createPrincipalResponse, { kind: 'human', name: longName });
          const id = String(principal.id);
          const joined = await call(local, vw.operator, 'PUT', `/v1/channels/${vw.channel}/members/${id}`);
          if (joined.status !== 204) throw new Error(`Adding the long-name author returned HTTP ${String(joined.status)}`);
          const { token } = await ok(local, vw.operator, 'POST', `/v1/principals/${id}/credentials`, createCredentialResponseV1, { label: 'UI pass' });
          vw.addSecret(token);
          await post(local, token, vw.channel, namedBody);
        })) {
          await capture('chat-long-name', 'A message from a member with a long display name.', async ({ page }) => {
            const message = messages(page).getByRole('listitem').filter({ hasText: namedBody });
            await showInViewport(message.getByText(longName, { exact: true }));
          });
        }

        let messageId: number | undefined;
        const original = 'The release checklist is ready for a final review.';
        await step('seed the message for reaction, edit and removal', async () => {
          messageId = (await post(local, alice.member.token, vw.channel, original)).id;
        });
        if (messageId !== undefined) {
          const item = (page: Page) => messages(page).locator(`[data-message-id="${String(messageId)}"]`);
          const choose = async (name: string): Promise<void> => {
            const message = item(alice.page);
            await message.getByRole('button', { name: /^More actions for / }).press('Enter');
            await message.getByRole('menuitem', { name, exact: true }).click();
          };
          if (await step('alice reacts to a channel message', async () => {
            await choose('Add reaction');
            const search = alice.page.getByRole('dialog', { name: 'Emoji', exact: true }).getByRole('searchbox');
            await search.fill('thumbs up');
            await search.press('Enter');
          })) {
            await capture('chat-reaction', 'The thumbs-up reaction beneath the message.', async ({ page }) => {
              await showInViewport(item(page).getByRole('button', { name: 'thumbs up: 1 reaction', exact: true }));
            });
          }

          if (await step('alice opens the message editor', async () => {
            await choose('Edit');
            await showInViewport(item(alice.page).getByRole('textbox', { name: /^Edit / }));
          })) {
            await shoot('chat-editing', 'Alice’s inline message editor.', ['alice']);
            const edited = 'The release checklist is ready for a final review on Friday.';
            if (await step('alice saves the edited message', async () => {
              await item(alice.page).getByRole('textbox', { name: /^Edit / }).fill(edited);
              await item(alice.page).getByRole('button', { name: 'Save', exact: true }).click();
              await expect(item(alice.page)).toContainText(edited);
            })) {
              await capture('chat-edited', 'The saved message and its edited marker.', async ({ page }) => {
                await expect(item(page)).toContainText(edited);
                await showInViewport(item(page).getByText('(edited)', { exact: true }));
              });
            }
          }

          const confirm = item(alice.page).getByRole('group', { name: 'Confirm moderation' });
          if (await step('alice opens her message removal confirmation', async () => {
            await choose('Remove');
            await showInViewport(confirm);
          })) {
            await shoot('chat-delete-confirm', 'Alice’s confirmation before removing her message.', ['alice']);
            if (await step('alice removes her message', async () => {
              await confirm.getByRole('button', { name: 'Confirm', exact: true }).click();
            })) {
              await capture('chat-deleted', 'The removed message’s placeholder in the feed.', async ({ page }) => {
                await showInViewport(item(page).getByText('This message was removed by its author.', { exact: true }));
              });
            }
          }
        }

        if (await step('seed a busy channel history', async () => {
          await seedBusyHistory(local, vw.channel, alice.member, carolForHistory ?? bob?.member);
        })) {
          await capture('chat-scrolled-up', 'A busy channel feed scrolled back from its newest messages.', async ({ page }) => {
            const log = messages(page);
            const newest = log.getByText(busyHistoryBody(busyHistoryCount), { exact: true });
            await expect(newest).toBeVisible();
            await log.evaluate((element) => {
              element.scrollTop = (element.scrollHeight - element.clientHeight) / 2;
            });
            await expect.poll(() => log.evaluate((element) => {
              const { clientHeight, scrollHeight, scrollTop } = element;
              return scrollTop > 0 && scrollHeight - clientHeight - scrollTop > 100;
            })).toBe(true);
            await expect(newest).not.toBeInViewport();
          });
          for (const { name, p: { page } } of people) {
            await step(`${name} returns to the latest channel messages`, async () => {
              await showInViewport(messages(page).getByText(busyHistoryBody(busyHistoryCount), { exact: true }));
            });
          }
        }
      }
    }

    if (flows.has('dm')) {
      await capture('dm-desktop-entry', 'Carol can reach her inbox, contact preference and Message in the desktop layout.', async ({ page }) => {
        const preference = inbox(page).getByLabel('Who can message me');
        await expect(preference).toHaveValue('everyone');
        await showInViewport(preference);
        await showInViewport(messageButton(page, 'alice'));
      }, ['carol']);
      await capture('dm-inbox', 'Carol’s Direct messages section after password sign-in.',
        ({ page, member }) => frameDesktopDm(page, local, member.token), ['carol']);
      const body = 'Can you take one last look at the release notes?';
      const reply = 'I will review them this afternoon.';
      if (alice !== undefined && await step('alice opens an empty DM from Community members', async () => {
        await openDm(alice.page, 'bob');
        await expect(dmLog(alice.page, 'bob').getByText('No messages yet. Say hello to bob.', { exact: true })).toBeVisible();
      })) {
        await shoot('dm-empty', 'Alice opens a new conversation with Bob from the member directory.', ['alice']);
        const sent = await step('alice sends bob a direct message', async () => { await sendDm(alice.page, 'bob', body); });
        if (sent && bob !== undefined) {
          const nav = inbox(bob.page);
          const row = nav.getByRole('button', { name: /^alice\b/ });
          if (await step('bob sees an unread DM in Channels', async () => {
            await showView(bob.page, 'Channels');
            await expect(nav).toBeVisible();
            const badge = row.getByText('1 unread', { exact: true });
            await expect(badge).toBeVisible({ timeout: 25_000 });
            await showInViewport(badge);
          })) await shoot('dm-unread', 'Bob sees the unread message in the Direct messages list.', ['bob']);

          if (await step('bob opens the unread conversation and replies', async () => {
            await row.click();
            await expect(dmLog(bob.page, 'alice').getByText(body, { exact: true })).toBeVisible();
            await sendDm(bob.page, 'alice', reply);
          })) {
            await capture('dm-conversation', 'Alice and Bob see the two-way direct message conversation.', async ({ page, member }) => {
              const log = dmLog(page, member.name === 'alice' ? 'bob' : 'alice');
              for (const text of [body, reply]) await expect(log.getByText(text, { exact: true })).toBeInViewport();
            }, ['alice', 'bob']);
          }
        }
      }
      for (const { name, p: { page } } of people) {
        if (name !== 'carol') await step(`${name} returns to the channel from DMs`, async () => { await openChannel(page, vw.channel); });
      }
    }

    if (flows.has('settings')) {
      const opened: string[] = [];
      await capture('settings-open', 'The Settings drawer at the top of Account.', async ({ page, member }) => {
        await page.getByRole('button', { name: /^Settings(?:, signed in as .+)?$/ }).click();
        await expect(settings(page).getByRole('region', { name: 'Account', exact: true })).toBeVisible();
        opened.push(member.name);
      });
      const members = opened.filter((name) => name !== 'carol');
      const account = (page: Page) => settings(page).getByRole('region', { name: 'Account', exact: true });
      for (const [state, heading, note] of [
        ['standing', 'Who can administer', 'Who can administer the server and channels.'],
        ['notifications', 'Notifications', 'Message notification preferences and browser controls.'],
        ['background-notifications', 'When Conch is closed', 'Background notification availability for this server and browser.'],
        ['blocked-people', 'Blocked people', 'The member’s blocked people list.'],
        ['profile-picture', 'Profile picture', 'The controls for a profile picture.'],
      ] as const) {
        await capture(`settings-${state}`, note, async ({ page }) => {
          await frameSettings(account(page).getByRole('heading', { name: heading, exact: true }));
        }, members);
      }
      await capture('settings-channel-mutes', 'The expanded list of channels the member can mute.', async ({ page }) => {
        const toggle = account(page).getByText('Channel mutes', { exact: true });
        await toggle.click();
        await expect(account(page).getByRole('group', { name: 'Muted channels', exact: true })).toBeVisible();
        await frameSettings(toggle);
      }, members);
      for (const [state, label, note] of [
        ['name', 'Change your name', 'The open form for changing the account name.'],
        ['password', 'Password', 'Password and recovery controls.'],
        ['sign-ins', 'Your sign-ins', 'The current and other sign-ins for this account.'],
      ] as const) {
        await capture(`settings-${state}`, note, async ({ page }) => {
          const button = account(page).getByRole('button', { name: label, exact: true });
          await button.click();
          await expect(button).toHaveAttribute('aria-expanded', 'true');
          if (state === 'sign-ins') await expect(account(page).getByRole('list', { name: 'Sign-ins', exact: true })).toBeVisible();
          await frameSettings(button);
        }, members);
      }
      for (const [state, region, note] of [
        ['recovery-codes', 'Recovery codes', 'The recovery code status and generation control.'],
        ['add-device', 'Add a device', 'The form for adding another device.'],
      ] as const) {
        await capture(`settings-${state}`, note, async ({ page }) => {
          await frameSettings(account(page).getByRole('region', { name: region, exact: true }));
        }, members);
      }
      for (const [state, region, note] of [
        ['appearance', 'Appearance', 'Theme, accent color and chat density.'],
        ['sign-out', 'Sign out', 'The two sign-out options and what each one does.'],
        ['help', 'Help', 'The problem report and server version.'],
      ] as const) {
        await capture(`settings-${state}`, note, async ({ page }) => {
          await frameSettings(settings(page).getByRole('region', { name: region, exact: true }));
        }, opened);
      }
      for (const { name, p: { page } } of people) {
        await step(`${name} closes Settings`, async () => {
          const drawer = settings(page);
          if (await drawer.isVisible()) await drawer.getByRole('button', { name: 'Close', exact: true }).click();
          await expect(drawer).toBeHidden();
        });
      }
    }

    if (flows.has('agent')) {
      const approver = alice?.member ?? vw.alice;
      let agent: Awaited<ReturnType<typeof makeAgent>> | undefined;
      await step('create a channel agent and its credential', async () => {
        agent = await makeAgent(local, vw.channel, approver.token);
        vw.addSecret(agent.token);
      });
      const worker = agent;
      if (worker !== undefined) {
        const body = 'The release checks have passed. The release notes are ready.';
        if (await step('agent posts a channel message over MCP', async () => {
          await callAgent(local, worker.token, 'post_message', { channel: vw.channel, body });
        })) await capture('agent-message', 'A message posted by the agent through MCP.', async ({ page }) => {
          await expect(messages(page).getByText(body, { exact: true })).toBeVisible();
        });

        const title = 'Publish the release notes';
        let approvalId: number | undefined;
        await step('agent requests approval over MCP', async () => {
          const options: Option[] = [
            { id: 'approve', kind: 'approve', label: 'Approve' },
            { id: 'reject', kind: 'reject', label: 'Reject' },
          ];
          const raised = await callAgent(local, worker.token, 'request_approval', {
            channel_id: worker.channelId, title, body, options, deadline: new Date(Date.now() + 60 * 60_000).toISOString(),
          }) as { id?: number; state?: string } | undefined;
          if (typeof raised?.id !== 'number' || raised.state !== 'pending') throw new Error('MCP returned no pending approval');
          const pending = await ok(local, approver.token, 'GET', '/v1/approvals', listApprovalsResponseV1);
          if (!pending.approvals.some(({ id }) => id === raised.id)) throw new Error('Alice cannot see the pending approval in the API');
          approvalId = raised.id;
        });
        const id = approvalId;
        if (id !== undefined) {
          // The approval's own card (issue #2688), drawn from the server's
          // approval object, beside the agent's words about it.
          const approvalCard = (page: Page) => page.getByRole('article', { name: `Approval #${String(id)}` });
          const pending = `Waiting for approval #${String(id)} to publish the release notes.`;
          if (await step('agent posts the pending approval status', async () => {
            await callAgent(local, worker.token, 'post_message', { channel: vw.channel, body: pending });
          })) await capture('agent-pending', 'The agent reports its pending approval in the channel.', async ({ page }) => {
            await expect(messages(page).getByText(pending, { exact: true })).toBeVisible();
            await expect(approvalCard(page)).toBeVisible({ timeout: 15_000 });
          });
          if (await step('alice approves and the agent observes the resolution', async () => {
            const allowed = await call(local, vw.operator, 'PUT', `/v1/channels/${vw.channel}/members/${String(approver.id)}`, { can_decide: true });
            if (allowed.status !== 204) throw new Error(`Granting Alice approval rights returned HTTP ${String(allowed.status)}`);
            const request: CastDecisionRequestV1 = { principal_id: approver.id, option_id: 'approve', reason: 'Release notes reviewed.' };
            const decision = await call(local, approver.token, 'POST', `/v1/approvals/${String(id)}/decisions`, request);
            if (decision.status !== 200 && decision.status !== 204) throw new Error(`Decision returned HTTP ${String(decision.status)}`);
            const checked = await callAgent(local, worker.token, 'check_decision', { approval_id: id }) as {
              state?: string;
              resolution?: { approval_id?: number; outcome?: string };
            } | undefined;
            if (checked?.state !== 'resolved' || checked.resolution?.approval_id !== id || checked.resolution.outcome !== 'approved') {
              throw new Error('The agent did not see the approval resolve as approved');
            }
          })) {
            const status = 'Alice approved publishing the release notes.';
            if (await step('agent posts the approval outcome', async () => {
              await callAgent(local, worker.token, 'post_message', { channel: vw.channel, body: status });
            })) await capture('agent-resolved', 'The agent reports the real approval outcome in the channel.', async ({ page }) => {
              await expect(messages(page).getByText(status, { exact: true })).toBeVisible();
              await expect(approvalCard(page).getByRole('list', { name: 'Decision' })).toBeVisible({ timeout: 15_000 });
            });
          }
        }
      }
    }

    // Each person joins on their own, so one failure doesn't stop the others,
    // and a shot only ever names people who reached its state.
    const joined: string[] = [];
    if (flows.has('talk') || flows.has('stream')) {
      for (const { name, p } of people) {
        if (await step(`${name} joins voice`, async () => { await joinVoice(p, 'Join voice'); })) joined.push(name);
      }
      await shoot('in-voice-idle', `In voice (${joined.join(', ')}), push to talk, nobody talking.`, joined);
      if (bob !== undefined && joined.includes('bob') && await step('phone chat view in voice', async () => { await showView(bob.page, 'Chat'); })) {
        await shoot('phone-chat-in-voice', 'Phone on the Chat view while in voice.', ['bob']);
        await step('phone back to voice view', async () => { await showView(bob.page, 'Voice'); });
      }
    }

    if (flows.has('talk')) {
      if (alice !== undefined && joined.includes('alice')) {
        if (await step('alice holds the talk key', async () => {
          await alice.page.keyboard.down('Backquote');
          await alice.page.waitForTimeout(1500);
        })) await shoot('talking', 'alice holds push to talk: her own strip, and what the others see.');
        await step('alice releases the talk key', async () => { await alice.page.keyboard.up('Backquote'); });
        if (await step('alice mutes', async () => { await voice(alice.page).getByRole('button', { name: 'Mute', exact: true }).click(); })) {
          await shoot('muted', 'alice muted.', ['alice', 'carol']);
        }
        await step('alice unmutes', async () => { await voice(alice.page).getByRole('button', { name: 'Unmute', exact: true }).click(); });
      }
      for (const { name, p: who } of people) {
        const toggle = voice(who.page).getByRole('button', { name: 'Voice options' });
        if (await step(`${name} opens Voice options`, async () => { await toggle.click(); })) {
          await shoot('voice-options', 'Voice options open.', [name]);
          await step(`${name} closes Voice options`, async () => {
            await who.page.keyboard.press('Escape');
            await expect(voice(who.page).locator('#voice-options')).toBeHidden();
            await expect(toggle).toBeFocused();
          });
        }
      }
    }

    if (flows.has('stream') && alice !== undefined && joined.includes('alice')) {
      if (await step('alice opens the share quality menu', async () => { await voice(alice.page).getByRole('button', { name: /^Share quality/ }).click(); })) {
        await shoot('share-quality-menu', 'The share quality menu, before sharing.', ['alice']);
        await step('alice closes the share quality menu', async () => { await alice.page.keyboard.press('Escape'); });
      }
      if (await step('alice shares her screen', async () => {
        await voice(alice.page).getByRole('button', { name: 'Share screen' }).click();
        await voice(alice.page).getByText(/You are sharing your screen/).waitFor({ timeout: 30_000 });
      })) {
        await shoot('sharing', 'alice shares: her own view, and the share offered to the others before they watch.');
        // The channel list while alice shares (#2555): the people in the
        // channel's voice, from the occupancy document, on bob's phone
        // (its Channels view) and in carol's desktop layout.
        if (bob !== undefined && await step('phone channels view while alice shares', async () => {
          await showView(bob.page, 'Channels');
          if (carol !== undefined) await settle(carol.page, 1500);
        })) {
          await shoot('channel-list-sharing', 'The channel list while alice shares: who is in voice, under the channel.', ['bob', 'carol']);
          await step('phone back to voice view while alice shares', async () => { await showView(bob.page, 'Voice'); });
        }
        // Watching means decoded frames are arriving, not only that the
        // player is on screen (as 58-call-workspace waits).
        const watchers: string[] = [];
        for (const { name, p: who } of people) {
          if (name === 'alice' || !joined.includes(name)) continue;
          if (await step(`${name} watches`, async () => {
            await tile(who.page, 'alice').getByRole('button', { name: 'Watch stream' }).click({ timeout: 30_000 });
            await who.page.getByRole('region', { name: 'Shared screen' }).waitFor({ timeout: 30_000 });
            await expect.poll(async () => (await inbound(who.page)).frames, { timeout: 30_000 }).toBeGreaterThan(10);
          })) watchers.push(name);
        }
        if (watchers.length > 0) {
          await shoot('watching', `alice shares; ${watchers.join(' and ')} watch.`, ['alice', ...watchers]);
        }
        if (bob !== undefined && watchers.includes('bob') && await step('phone chat while watching', async () => { await showView(bob.page, 'Chat'); })) {
          await shoot('phone-chat-while-watching', 'Phone on the Chat view while watching a share.', ['bob']);
          await step('phone back to voice while watching', async () => { await showView(bob.page, 'Voice'); });
        }
        if (await step('alice stops sharing', async () => {
          await voice(alice.page).getByRole('button', { name: /^Stop shar/ }).click();
          await alice.page.waitForTimeout(2500);
        })) await shoot('share-ended', 'alice stopped sharing.');
      }
    }

    // leaveVoice waits for Join voice to come back, so the shot is after the leave.
    if (alice !== undefined && joined.includes('alice') && await step('alice leaves voice', async () => { await leaveVoice(alice); })) {
      const remain = joined.filter((x) => x !== 'alice');
      await capture('after-leave', `alice left voice; ${remain.length === 0 ? 'nobody remains' : `${remain.join(' and ')} remain`}.`, async (who) => {
        const strip = voice(who.page);
        if (who.member.name === 'alice') await expect(strip.getByText('Not in voice', { exact: true })).toBeVisible();
        // Other pages learn that Alice left when the poller observes the
        // departure and pushes the new snapshot to each socket.
        const roster = strip.locator('.voice-roster .who');
        await expect(roster).toHaveCount(remain.length, { timeout: 11_000 });
        expect((await roster.allTextContents()).sort()).toEqual([...remain].sort());
        expect(await who.page.getByText('alice stopped sharing.', { exact: true }).isVisible()).toBe(false);
        if (who.member.name === 'alice' && remain.length > 0) {
          const sidebar = who.page.getByRole('navigation', { name: 'Channels' });
          await expect(sidebar.getByRole('img', { name: `${String(remain.length)} in voice` })).toBeVisible();
          const peopleInVoice = sidebar.getByRole('list', { name: `In voice in #${vw.channel}` });
          await expect(peopleInVoice.getByRole('button', { name: 'alice', exact: true })).toHaveCount(0);
        }
      }, ['alice', ...remain]);
    }
  } finally {
    // Teardown runs whatever happened above, the manifest write included, so
    // LiveKit and conchd are never left running.
    try {
      writeFileSync(join(out, 'manifest.json'), `${JSON.stringify({ shots, failures }, null, 2)}\n`);
    } finally {
      for (const { p } of people) await p.close().catch(() => undefined);
      service?.stop();
    }
  }
});

test('capture the public download flow', async ({ meet, world }, info) => {
  info.skip(!flows.has('get-conch'), 'get-conch was not selected');
  mkdirSync(out, { recursive: true });
  const shots: Shot[] = [];
  const failures: Failure[] = [];
  const step = bestEffort(failures);
  for (const { person, options, shots: planned } of downloadCapturePlan(world)) {
    await step(`open the download browser (${person})`, async () => {
      const { page } = await meet(options);
      const size = `${String(options.viewport?.width)}×${String(options.viewport?.height)}`;
      for (const { state, file, url, heading, note } of planned) {
        await step(`${state} (${person})`, async () => {
          await page.goto(url);
          await page.getByRole('heading', { level: 1, name: heading }).waitFor();
          await settle(page);
          await page.screenshot({ path: join(out, file), fullPage: true });
          shots.push({ step: state, person, size, file, note });
        });
      }
    });
  }
  writeFileSync(join(out, 'download-manifest.json'), `${JSON.stringify({ shots, failures }, null, 2)}\n`);
});
