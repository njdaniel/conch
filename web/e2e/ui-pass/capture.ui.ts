// The UI pass's capture (.claude/skills/ui-pass/SKILL.md): screenshots of the
// client through the sign-in, chat, DM, settings, agent, talk, stream and
// public download flows, at three sizes,
// against the e2e world (and a real LiveKit for voice). A failed step goes in
// the manifest and the capture goes on, so one broken state never hides the rest.
//
// People and sizes:
// - alice: a desktop browser, 1440×900;
// - bob: a phone, 390×844;
// - carol: 1215×900 with the desktop presentation, strip (drawDesktopStrip) and,
//   from the lobby on, the server rail with two servers (drawDesktopRail).
//   The packaged app's own voice needs the Rust helper, so the capture runs
//   the desktop layout in Chromium with browser voice.
import { mkdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { chromium, type Browser, type BrowserContextOptions, type Locator, type Page } from '@playwright/test';
import {
  createCredentialResponseV1, createPrincipalResponse, listApprovalsResponseV1,
  createChannelResponse, listChannelsResponse, loginResponseV1, readStateV1, whoAmIResponseV1, type CastDecisionRequestV1, type Option,
} from '../../src/schema/generated';
import { history, post, reply } from '../api';
import { toneFile } from '../tone';
import {
  accountPassword, closeAll, credentialField, drawDesktopRail, drawDesktopStrip, expect, messages, openChannel, openCommunityMembers, rememberPushToTalk,
  say, showView, signIn, signInWithPassword, test,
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

const voice = (page: Page): Locator => page.getByRole('region', { name: 'Voice', exact: true });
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
  const members = page.getByRole('button', { name: 'Members', exact: true });
  if ((await members.getAttribute('aria-expanded')) === 'false') await members.click();
  await openCommunityMembers(page);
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
        await expect(inbox(carol.page).getByRole('button', { name: 'DM contact preferences' })).toBeVisible();
      });
    }
    await shoot('lobby', 'Signed in, channel open, nobody in voice.');

    // Issue #2725: the desktop app's server rail, with two saved servers,
    // collapsed and with names shown. It stays drawn for carol's later shots,
    // as it is in the app.
    if (carol !== undefined && await step('carol draws the server rail with two servers', async () => {
      await drawDesktopRail(carol.page, [
        { label: new URL(vw.origin).host, account: carol.member.name, active: true, signIn: 'kept' },
        { label: 'home.example.org', account: 'carol', active: false, signIn: 'this-run' },
      ]);
    })) {
      await shoot('server-rail', 'The desktop server rail with two saved servers, collapsed.', ['carol']);
      const rail = carol.page.getByRole('navigation', { name: 'Servers' });
      if (await step('carol hovers the second server', async () => {
        await rail.getByRole('button', { name: 'home.example.org — carol' }).hover();
        await expect(rail.locator('.desktop-rail-card')).toContainText('Signed in until the app closes');
      })) await shoot('server-rail-hover', 'Hovering a collapsed rail entry shows its name, account and sign-in state.', ['carol']);
      if (await step('carol shows the server names', async () => {
        await rail.getByRole('button', { name: 'Show server names' }).click();
        await expect(rail).toHaveClass(/\bexpanded\b/);
      })) {
        await shoot('server-rail-expanded', 'The desktop server rail with names, accounts and sign-in states shown.', ['carol']);
        await step('carol hides the server names', async () => {
          await rail.getByRole('button', { name: 'Hide server names' }).click();
        });
      }
    }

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
              await confirm.getByRole('button', { name: 'Remove message', exact: true }).click();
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
        await inbox(page).getByRole('button', { name: 'DM contact preferences' }).click();
        const preference = inbox(page).getByLabel('Who can message me');
        await expect(preference).toHaveValue('everyone');
        await showInViewport(preference);
        await openCommunityMembers(page);
        await showInViewport(messageButton(page, 'alice'));
      }, ['carol']);
      await capture('dm-inbox', 'Carol’s Direct messages section after password sign-in.',
        async ({ page, member }) => {
          const gear = inbox(page).getByRole('button', { name: 'DM contact preferences', expanded: true });
          if (await gear.isVisible()) await gear.click();
          return frameDesktopDm(page, local, member.token);
        }, ['carol']);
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
        ['standing', /^(Your role|Who can administer)$/, 'The member’s role and permissions.'],
        ['notifications', 'Notifications', 'Message notification preferences and controls.'],
        ['background-notifications', 'When Conch is closed', 'Background notification availability for this server and browser.'],
        ['blocked-people', 'Blocked people', 'The member’s blocked people list.'],
        ['profile-picture', 'Profile picture', 'The controls for a profile picture.'],
      ] as const) {
        await capture(`settings-${state}`, note, async ({ page }) => {
          await frameSettings(account(page).getByRole('heading', { name: heading, exact: true }));
          if (state === 'notifications') {
            await expect(account(page).getByRole('combobox', { name: 'Message notifications', exact: true }))
              .toBeInViewport({ ratio: 1 });
          }
        }, state === 'notifications' ? opened : members);
      }
      await capture('settings-channel-mutes', 'The expanded list of channels the member can mute.', async ({ page }) => {
        const toggle = account(page).getByText('Channel mutes', { exact: true });
        await toggle.click();
        await expect(account(page).getByRole('group', { name: 'Muted channels', exact: true })).toBeVisible();
        await frameSettings(toggle);
      }, members);
      for (const [state, label, note] of [
        ['name', 'Change your name', 'The Account and security heading and the open form for changing the account name.'],
        ['password', 'Password', 'The password form.'],
        ['sign-ins', 'Your sign-ins', 'The current and other sign-ins for this account.'],
      ] as const) {
        await capture(`settings-${state}`, note, async ({ page }) => {
          const button = account(page).getByRole('button', { name: label, exact: true });
          await button.click();
          await expect(button).toHaveAttribute('aria-expanded', 'true');
          if (state === 'sign-ins') await expect(account(page).getByRole('list', { name: 'Sign-ins', exact: true })).toBeVisible();
          const anchor = state === 'name' ? account(page).getByRole('heading', { name: 'Account and security', exact: true }) : button;
          await frameSettings(anchor);
        }, members);
      }
      for (const [state, region, note] of [
        ['recovery-codes', 'Recovery codes', 'The recovery code status and generation control.'],
        ['add-device', 'Add a device', 'The form for adding another device.'],
      ] as const) {
        await capture(`settings-${state}`, note, async ({ page }) => {
          if (state === 'recovery-codes') {
            const password = account(page).getByRole('button', { name: 'Password', exact: true, expanded: true });
            if (await password.isVisible()) await password.click();
            await account(page).getByRole('button', { name: 'Recovery codes', exact: true }).click();
          }
          const panel = account(page).getByRole('region', { name: region, exact: true });
          if (state === 'recovery-codes') await expect(panel.getByText(/\d+ recovery codes? remaining\.|You have no recovery codes\./)).toBeVisible();
          await frameSettings(panel);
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
      await capture('settings-sign-out-confirm', 'The confirmation before signing out on every device.', async ({ page }) => {
        const signOut = settings(page).getByRole('region', { name: 'Sign out', exact: true });
        await signOut.getByRole('button', { name: 'Sign out everywhere', exact: true }).click();
        await frameSettings(signOut.getByRole('group', { name: /^Sign out on every device/ }));
      }, opened);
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
          const allowed = await call(local, vw.operator, 'PUT', `/v1/channels/${vw.channel}/members/${String(approver.id)}`, { can_decide: true });
          if (allowed.status !== 204) throw new Error(`Granting Alice approval rights returned HTTP ${String(allowed.status)}`);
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
          // The approval's own card (issue #2688) shows the agent's request
          // and the decision from the server's approval record.
          const approvalCard = (page: Page) => page.getByRole('article', { name: `Approval #${String(id)}` });
          await capture('agent-pending', 'The agent’s approval card is waiting for a decision.', async ({ page, member }) => {
            await showView(page, 'Chat');
            const card = approvalCard(page);
            const waiting = card.getByText('Waiting for a decision', { exact: true });
            await expect(waiting).toBeVisible({ timeout: 15_000 });
            await expect(card.getByText(title, { exact: true })).toBeVisible();
            await showInViewport(card);
            const members = page.getByRole('region', { name: 'Members list', exact: true });
            if (member.name === 'bob') {
              await expect(members).toBeHidden();
              await expect(waiting).toBeInViewport();
              return;
            }
            if (!await members.isVisible()) await page.getByRole('button', { name: 'Members', exact: true }).click();
            await expect(members).toBeVisible();
            const aliceRow = members.locator('.ag-person').filter({ has: page.getByRole('button', { name: approver.name, exact: true }) });
            await showInViewport(aliceRow.getByText('Approver', { exact: true }));
            return 'The agent’s approval card is pending with Alice marked Approver in Members.';
          });
          const reason = 'Release notes reviewed.';
          if (await step('alice approves and the agent observes the resolution', async () => {
            const request: CastDecisionRequestV1 = { principal_id: approver.id, option_id: 'approve', reason };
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
            await capture('agent-resolved', 'The agent’s approval card shows Alice’s decision and reason.', async ({ page, member }) => {
              await showView(page, 'Chat');
              if (member.name === 'bob') await expect(page.getByRole('region', { name: 'Members list', exact: true })).toBeHidden();
              const card = approvalCard(page);
              const decision = card.getByRole('list', { name: 'Decision' });
              await expect(decision).toContainText(reason, { timeout: 15_000 });
              await showInViewport(card);
              await expect(decision).toBeInViewport();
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
        // The strip's roster on a phone; beside the channel list its rows (#3365).
        const roster = who.page.locator('.voice-roster .who, .in-voice-people .voice-person-name').filter({ visible: true });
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

// The README's screenshots (issue #2758): `CONCH_UI_FLOWS=readme`, not part of
// `all`. The same real client and a real LiveKit as the flows above, but a
// community that reads like a real one: ordinary names, channels and
// conversation, no test fixtures in view. Nothing is hidden by injected CSS;
// every state is one a person reaches (a banner is dismissed with its own
// button). Files are readme-*.png in CONCH_UI_OUT. Dark theme, the default.
test('capture the README shots', async ({ world }, info) => {
  info.skip(!flows.has('readme'), 'readme was not selected');
  if (!dockerAvailable()) {
    info.skip(true, 'the capture needs Docker for the pinned LiveKit image');
    return;
  }
  mkdirSync(out, { recursive: true });
  const shots: Shot[] = [];
  const failures: Failure[] = [];
  const step = bestEffort(failures);
  let service: VoiceWorld | undefined;
  const open: Someone[] = [];
  const closers: (() => Promise<void>)[] = [];
  const place = 'squad-voice';
  const jpeg = new Set((process.env['CONCH_README_JPEG'] ?? '').split(',').filter((x) => x !== ''));

  try {
    await step('start the capture world', async () => { service = await startVoiceWorld(world); });
    const vw = service;
    if (vw === undefined) return;
    const local = { ...world, origin: vw.origin, appUrl: vw.appUrl, tokens: { ...world.tokens, operator: vw.operator } };

    // Names: the harness makes alice, bob and carol in #voice-room, run by
    // "web-voice-operator". Rename them, as an operator would, before anyone
    // opens a page.
    const rename = async (id: number, name: string): Promise<void> => {
      const r = await call(local, vw.operator, 'PUT', `/v1/principals/${String(id)}/name`, { name });
      if (r.status !== 200 && r.status !== 204) throw new Error(`renaming #${String(id)} to ${name} returned HTTP ${String(r.status)}`);
    };
    const roster = { alice: 'Maya', bob: 'Theo', carol: 'Priya' } as const;
    let sam: Member | undefined;
    await step('name the people and the channels', async () => {
      sam = await vw.addMember('Sam');
      for (const key of ['alice', 'bob', 'carol'] as const) await rename(vw[key].id, roster[key]);
      const whoami = await ok(local, vw.operator, 'GET', '/v1/whoami', whoAmIResponseV1);
      await rename(whoami.id, 'Harbor');
      const { channels } = await ok(local, vw.operator, 'GET', '/v1/channels', listChannelsResponse);
      const id = channels.find((c) => c.name === vw.channel)?.id;
      if (id === undefined) throw new Error('no voice channel');
      const r = await call(local, vw.operator, 'PUT', `/v1/channels/${String(id)}/name`, { name: place, from: vw.channel });
      if (r.status !== 200 && r.status !== 204) throw new Error(`renaming the channel returned HTTP ${String(r.status)}`);
    });
    const here = { ...vw, channel: place };
    await step('add Sam and the other channels', async () => {
      for (const name of ['general', 'release']) {
        await ok(local, vw.operator, 'POST', '/v0/channels', createChannelResponse, { name });
      }
      for (const m of [vw.alice, vw.bob, vw.carol, ...(sam === undefined ? [] : [sam])]) {
        for (const name of ['general', 'release']) {
          const r = await call(local, vw.operator, 'PUT', `/v1/channels/${name}/members/${String(m.id)}`);
          if (r.status !== 204) throw new Error(`adding ${m.name} to #${name} returned HTTP ${String(r.status)}`);
        }
      }
    });
    const samAt = sam;
    if (samAt === undefined) return;
    const samT = samAt.token;
    const mayaT = vw.alice.token, theoT = vw.bob.token, priyaT = vw.carol.token;

    // A conversation people would have: the channel, a thread and a reaction.
    await step('seed the conversation', async () => {
      await post(local, samT, 'general', 'Morning all. Standup notes are pinned in #release.');
      await post(local, mayaT, 'general', 'Thanks Sam. I will add the retro link after lunch.');
      await post(local, mayaT, place, 'Anyone up for a run tonight? I can host from 8.');
      await post(local, theoT, place, 'In. I will bring the new map.');
      await post(local, samT, place, 'Count me in too. Hopping into voice in a few.');
      const idea = await post(local, priyaT, place, 'I will share my screen so we can look at the route together.');
      await reply(local, mayaT, place, idea.id, 'Perfect, that will save us a lot of typing.');
      await reply(local, theoT, place, idea.id, 'Agreed. Give me a minute to get set up.');
      await post(local, samT, place, 'Sounds good. See you all at 8.');
      await post(local, priyaT, place, 'Route is up. Grabbing a coffee first.');
      const thumbs = encodeURIComponent('👍');
      for (const token of [mayaT, theoT, samT]) {
        const r = await call(local, token, 'PUT', `/v2/channels/${place}/messages/${String(idea.id)}/reactions/${thumbs}`);
        if (r.status >= 300) throw new Error(`reaction returned HTTP ${String(r.status)}`);
      }
    });

    // The agent in #release. alpha.30 has no deciding approval card in the
    // web client (an approval a message carries is drawn read-only), so the
    // shot is the agent's status in the channel, among people.
    await step('release-bot posts its status', async () => {
      const agent = await makeAgent(local, 'release', vw.alice.token);
      vw.addSecret(agent.token);
      await post(local, theoT, 'release', 'Release notes are drafted. Sam, can you read through them?');
      await callAgent(local, agent.token, 'post_message', { channel: 'release', body: 'Build 0.4.2 passed all checks: 128 tests passed, 0 failed.' });
      await callAgent(local, agent.token, 'post_message', { channel: 'release', body: 'The release notes are ready for review.' });
      await post(local, samT, 'release', 'Read through them. All good from me.');
    });

    // Accounts of their own (so DMs work), and what they have already read:
    // everything in #squad-voice and #general, so no "jump to first unread"
    // hangs over the feed. #release stays unread for them, as a channel they
    // have not opened would be.
    const accounts = {
      maya: await passwordMember(local, vw, { ...vw.alice, name: 'Maya' }),
      theo: await passwordMember(local, vw, { ...vw.bob, name: 'Theo' }),
      priya: await passwordMember(local, vw, { ...vw.carol, name: 'Priya' }),
    } as const;
    for (const account of Object.values(accounts)) {
      for (const channel of account.name === 'Maya' ? [place, 'general', 'release'] : [place, 'general']) {
        const last = (await history(local, account.token, channel)).at(-1);
        if (last !== undefined) await ok(local, account.token, 'PUT', `/v1/channels/${channel}/read-state`, readStateV1, { last_read_id: last.id });
      }
    }

    // The server is reached as http://localhost, port 80, mapped to the
    // capture's conchd by the browser's own resolver rules, so the header
    // shows a plain address and no random port. localhost is a secure origin
    // for voice and share (needsHttps in src/transport.ts).
    const host = 'localhost';
    const site = { ...here, origin: `http://${host}`, appUrl: `http://${host}/app/` };
    const own = await chromium.launch({
      args: [
        '--use-fake-ui-for-media-stream',
        '--use-fake-device-for-media-stream',
        `--use-file-for-fake-audio-capture=${toneFile()}`,
        '--disable-features=WebRtcHideLocalIpsWithMdns',
        `--host-resolver-rules=MAP ${host} 127.0.0.1:${new URL(vw.origin).port}`,
      ],
    });
    closers.push(() => own.close());

    // Priya shares a screen of a route she is planning, drawn on a canvas:
    // the browser's own fake source is a green test pattern.
    const planning = () => {
      const canvas = document.createElement('canvas');
      canvas.width = 1280;
      canvas.height = 720;
      const g = canvas.getContext('2d');
      if (g === null) return;
      const route: readonly (readonly [number, number])[] = [[160, 560], [330, 470], [470, 500], [640, 360], [800, 390], [960, 250], [1120, 180]];
      let t = 0;
      const draw = () => {
        t += 1;
        g.fillStyle = '#e8edf2';
        g.fillRect(0, 0, 1280, 720);
        g.fillStyle = '#cfe3d4';
        g.fillRect(60, 80, 360, 220);
        g.fillStyle = '#c6dcef';
        g.beginPath();
        g.ellipse(980, 560, 260, 110, 0, 0, Math.PI * 2);
        g.fill();
        g.strokeStyle = '#ffffff';
        g.lineWidth = 14;
        for (let x = 80; x < 1280; x += 200) { g.beginPath(); g.moveTo(x, 0); g.lineTo(x - 60, 720); g.stroke(); }
        for (let y = 100; y < 720; y += 170) { g.beginPath(); g.moveTo(0, y); g.lineTo(1280, y + 40); g.stroke(); }
        g.strokeStyle = '#2f6fed';
        g.lineWidth = 8;
        g.lineJoin = 'round';
        g.beginPath();
        route.forEach(([x, y], i) => { if (i === 0) g.moveTo(x, y); else g.lineTo(x, y); });
        g.stroke();
        const k = (t % 240) / 240 * (route.length - 1);
        const i = Math.min(Math.floor(k), route.length - 2);
        const a = route[i] ?? [0, 0], b = route[i + 1] ?? [0, 0];
        const x = a[0] + (b[0] - a[0]) * (k - i), y = a[1] + (b[1] - a[1]) * (k - i);
        g.fillStyle = '#ffffff';
        g.beginPath(); g.arc(x, y, 18, 0, Math.PI * 2); g.fill();
        g.fillStyle = '#f0553c';
        g.beginPath(); g.arc(x, y, 11, 0, Math.PI * 2); g.fill();
        g.fillStyle = '#1b2430';
        g.fillRect(0, 0, 1280, 64);
        g.fillStyle = '#ffffff';
        g.font = '600 26px sans-serif';
        g.fillText('Harbor Run  -  Route 3', 28, 42);
        g.font = '20px sans-serif';
        g.fillStyle = '#aab6c4';
        g.fillText('12.4 km  -  about 38 min', 1000, 40);
        g.fillStyle = '#1b2430';
        g.font = '600 22px sans-serif';
        g.fillText('North dock', 130, 600);
        g.fillText('Lighthouse', 1060, 160);
      };
      draw();
      window.setInterval(draw, 33);
      const stream = canvas.captureStream(30);
      // A silent audio track, so the share goes out with sound as a shared
      // tab with audio does.
      navigator.mediaDevices.getDisplayMedia = () => {
        const context = new AudioContext();
        const sink = context.createMediaStreamDestination();
        const hum = context.createOscillator();
        const mute = context.createGain();
        mute.gain.value = 0;
        hum.connect(mute).connect(sink);
        hum.start();
        for (const track of sink.stream.getAudioTracks()) stream.addTrack(track);
        return Promise.resolve(stream);
      };
    };

    const sizes = {
      maya: { viewport: { width: 1440, height: 900 } },
      theo: { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 },
      priya: { viewport: { width: 1215, height: 900 } },
    } as const satisfies Record<string, BrowserContextOptions>;
    const who: Partial<Record<keyof typeof sizes, Someone>> = {};
    for (const name of ['maya', 'theo', 'priya'] as const) {
      await step(`${name} signs in`, async () => {
        const p = await enter(own, site, accounts[name], {
          context: sizes[name],
          ...(name === 'priya' ? { before: async (page: Page) => { await page.addInitScript(planning); } } : {}),
        });
        open.push(p);
        who[name] = p;
        await dismissBanners(p.page);
        if (name === 'priya') await drawReadmeStrip(p.page, 'Priya', host);
      });
    }
    const maya = who.maya, theo = who.theo, priya = who.priya;

    const save = async (file: string, note: string, page: Page, size: string, type: 'png' | 'jpeg' = 'png'): Promise<void> => {
      await step(`${file} (${note})`, async () => {
        await page.bringToFront();
        await settle(page, 800);
        const ext = type === 'jpeg' ? 'jpg' : 'png';
        const name = `${file}.${ext}`;
        await page.screenshot({ path: join(out, name), type, ...(type === 'jpeg' ? { quality: 85 } : {}) });
        shots.push({ step: file, person: file, size, file: name, note });
      });
    };
    const kind = (file: string): 'png' | 'jpeg' => (jpeg.has(file) ? 'jpeg' : 'png');

    // Everyone joins voice first, so the DM shots show a person in a call.
    const joined: Someone[] = [];
    for (const p of [maya, theo, priya]) {
      if (p !== undefined && await step(`${p.member.name} joins voice`, async () => {
        await openChannel(p.page, place);
        await joinVoice(p, 'Join voice');
      })) joined.push(p);
    }
    // 3: direct messages.
    if (maya !== undefined && theo !== undefined) {
      if (await step('maya and theo talk in DMs', async () => {
        await openDm(maya.page, 'Theo');
        await sendDm(maya.page, 'Theo', 'Are you still good for tonight? I have the lobby ready.');
        const row = inbox(theo.page).getByRole('button', { name: /^Maya\b/ });
        await showView(theo.page, 'Channels');
        await expect(row).toBeVisible({ timeout: 25_000 });
        await row.click();
        await expect(dmLog(theo.page, 'Maya').getByText('Are you still good for tonight? I have the lobby ready.', { exact: true })).toBeVisible();
        await sendDm(theo.page, 'Maya', 'Yes. Just finishing dinner, back by 7:45.');
        await expect(dmLog(maya.page, 'Theo').getByText('Yes. Just finishing dinner, back by 7:45.', { exact: true })).toBeVisible();
        await sendDm(maya.page, 'Theo', 'Great. Bring the new map if you can.');
      })) {
        await save('readme-dm', 'A direct message conversation.', maya.page, '1440×900', kind('readme-dm'));
        await save('readme-phone-dm', 'The same conversation on a phone.', theo.page, '390×844');
      }
      for (const p of [maya, theo]) await step('back to the voice channel', async () => { await openChannel(p.page, place); });
    }

    // 6: the agent's status among people, while Maya is in voice.
    if (maya !== undefined) {
      if (await step('maya opens #release', async () => {
        await openChannel(maya.page, 'release');
        await expect(messages(maya.page).getByText('The release notes are ready for review.')).toBeVisible({ timeout: 20_000 });
      })) await save('readme-agent', 'release-bot reports in #release, among people.', maya.page, '1440×900', kind('readme-agent'));
    }
    if (maya !== undefined) await step('maya returns to the voice channel', async () => { await openChannel(maya.page, place); });

    if (theo !== undefined && joined.includes(theo)) {
      if (await step('phone chat in voice', async () => { await showView(theo.page, 'Chat'); })) {
        await save('readme-phone-chat-voice', 'Phone: the channel chat while in voice.', theo.page, '390×844', kind('readme-phone-chat-voice'));
      }
      await step('phone voice view', async () => { await showView(theo.page, 'Voice'); });
    }
    if (priya !== undefined && joined.includes(priya)) {
      if (await step('priya shares her screen', async () => {
        await voice(priya.page).getByRole('button', { name: 'Share screen' }).click();
        await voice(priya.page).getByText(/You are sharing your screen/).waitFor({ timeout: 30_000 });
      })) {
        const watchers: Someone[] = [];
        for (const p of [maya, theo]) {
          if (p === undefined || !joined.includes(p)) continue;
          await step(`${p.member.name} sees the share`, async () => {
            await tile(p.page, 'Priya').waitFor({ timeout: 30_000 });
          });
        }
        // Hero: the share offered in the call, before watching.
        if (maya !== undefined && joined.includes(maya)) {
          await save('readme-hero', 'Desktop: chat, voice and a live share on offer.', maya.page, '1440×900', kind('readme-hero'));
          if (await step('maya compacts the video panel', async () => { await maya.page.getByRole('button', { name: 'Compact', exact: true }).click(); })) {
            await save('readme-hero-compact', 'Desktop: the same with the video panel compact.', maya.page, '1440×900');
            await step('maya expands the video panel', async () => { await maya.page.getByRole('button', { name: /^(Expand|Full|Larger|Comfortable)/ }).first().click(); });
          }
        }
        for (const p of [maya, theo]) {
          if (p === undefined || !joined.includes(p)) continue;
          if (await step(`${p.member.name} watches`, async () => {
            await tile(p.page, 'Priya').getByRole('button', { name: 'Watch stream' }).click({ timeout: 30_000 });
            await p.page.getByRole('region', { name: 'Shared screen' }).waitFor({ timeout: 30_000 });
            await expect.poll(async () => (await inbound(p.page)).frames, { timeout: 30_000 }).toBeGreaterThan(10);
            // The share ramps up to its full size over a few seconds.
            await expect.poll(async () => (await inbound(p.page)).width, { timeout: 45_000 }).toBeGreaterThanOrEqual(960);
          })) watchers.push(p);
        }
        if (maya !== undefined && watchers.includes(maya)) {
          await save('readme-watching', 'Desktop: watching a shared screen.', maya.page, '1440×900', kind('readme-watching'));
        }
        if (theo !== undefined && watchers.includes(theo)) {
          await save('readme-phone-voice', 'Phone: voice view while watching a share.', theo.page, '390×844', kind('readme-phone-voice'));
        }
        await save('readme-desktop-app', 'Desktop-app layout, in voice and sharing.', priya.page, '1215×900', kind('readme-desktop-app'));
      }
    }
  } finally {
    try {
      writeFileSync(join(out, 'readme-manifest.json'), `${JSON.stringify({ shots, failures }, null, 2)}\n`);
    } finally {
      for (const p of open) await p.close().catch(() => undefined);
      for (const close of closers) await close().catch(() => undefined);
      service?.stop();
    }
  }
});

// A new browser may show a desktop-app banner and an account notice; each
// has its own Dismiss button, which a person would press.
async function dismissBanners(page: Page): Promise<void> {
  for (const name of ['Dismiss desktop app banner', 'Dismiss']) {
    for (const button of await page.getByRole('button', { name, exact: true }).all()) {
      if (await button.isVisible()) await button.click();
    }
  }
}

// The desktop app's strip (drawDesktopStrip in fixtures.ts) with a plausible
// host and the person's own name instead of its placeholders.
async function drawReadmeStrip(page: Page, account: string, host: string): Promise<void> {
  await drawDesktopStrip(page);
  await page.evaluate(([who, address]) => {
    const bar = document.querySelector('.desktop-bar-host');
    const name = document.querySelector('.desktop-bar-account');
    if (bar !== null) bar.textContent = address ?? '';
    if (name !== null) name.textContent = who ?? '';
  }, [account, host]);
}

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
      await step(`download-settings (${person})`, async () => {
        await signIn(page, world, world.tokens.browser, 'browser-test');
        await page.getByRole('button', { name: /^Settings(?:, signed in as .+)?$/ }).click();
        const drawer = settings(page);
        await expect(drawer.getByRole('region', { name: 'Account', exact: true })).toBeVisible();
        // Wait for health to settle on both the before and after builds.
        await drawer.locator('.version').waitFor({ state: 'attached' });
        await settle(page);
        const file = `download-settings-${person}.png`;
        await page.screenshot({ path: join(out, file), fullPage: true });
        shots.push({ step: 'download-settings', person, size, file, note: 'Signed-in browser at the top of Settings.' });
      });
    });
  }
  writeFileSync(join(out, 'download-manifest.json'), `${JSON.stringify({ shots, failures }, null, 2)}\n`);
});
