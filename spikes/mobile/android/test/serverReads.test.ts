/// <reference types="node" />
// Every read of the server (#3798). A server may add a field to an answer or a
// frame at any time, and an app that is installed cannot be fixed from there: so
// each read has to take a document with fields it does not know, and still
// refuse one without a field it needs. A read added to the app has to be added
// here: the table names every request (the compiler asks for a new one), the
// frames are compared with the ones the stream knows, and the last test finds a
// validator used without fromServer.
//
// The notification feed is read by the native side: PushCoreTests.kt.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { ApiClient, callNow } from '../src/app/client';
import type { DmResult } from '../src/logic/dm';
import { parsePersonFrame } from '../src/logic/personStream';
import type { RequestName } from '../src/logic/requests';
import * as generated from '../src/logic/schema/generated';

const testdata = '../../../pkg/schema/testdata';
const names = readdirSync(testdata).map((file) => file.replace(/\.json$/, ''));
const load = (name: string): unknown => JSON.parse(readFileSync(`${testdata}/${name}.json`, 'utf8'));
// A type's golden documents: its own and its variants'.
const documents = (base: string): string[] => names.filter((name) => name === base || name.startsWith(`${base}-`));

const later = 'field_of_a_later_server';

// extended is the document with an unknown field in every object of it.
function extended(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(extended);
  if (typeof value !== 'object' || value === null) return value;
  return { ...Object.fromEntries(Object.entries(value).map(([key, item]) => [key, extended(item)])), [later]: { a: 1 } };
}

// without is the document less the field at path, such as members.0.created_at.
function without(value: unknown, path: string): unknown {
  const copy = structuredClone(value);
  const keys = path.split('.');
  const last = keys.pop() ?? '';
  const holder = keys.reduce<Record<string, unknown>>((at, key) => at[key] as Record<string, unknown>, copy as Record<string, unknown>);
  assert.ok(last in holder, `${path} is in the document`);
  Reflect.deleteProperty(holder, last);
  return copy;
}

interface Read {
  // The golden documents of the answer's type; needs is in the first of them.
  readonly answers: readonly string[];
  readonly needs: string;
  readonly run: (api: ApiClient) => Promise<{ readonly ok: boolean }>;
}

const call = 'c4Kq9ZxT2mWb7LpR1vNs3A';
const action = { action_id: 'a1', revision: 1 };
const preferences = load('notification-preferences-v1') as Parameters<ApiClient['putNotificationPreferences']>[0];
const contact = load('dm-preferences-v1') as Parameters<ApiClient['putDmPreferences']>[0];

const noDocument = 'its answer is not a document the app reads';
const notAsked = 'the app does not ask for it';

const reads: Readonly<Record<RequestName, Read | typeof noDocument | typeof notAsked>> = {
  login: { answers: ['login-response-v1'], needs: 'principal.name', run: (a) => a.login('sam', 'pw') },
  redeemSignInLink: { answers: ['redeem-sign-in-link-response-v1'], needs: 'token', run: (a) => a.redeemSignInLink('code') },
  logout: noDocument,
  listChannels: { answers: ['list-channels-response'], needs: 'channels.0.name', run: (a) => a.channels() },
  listMembers: { answers: ['list-channel-members-response-v1'], needs: 'members.0.principal_id', run: (a) => a.members('general') },
  whoami: { answers: ['whoami-response-v1'], needs: 'name', run: (a) => a.whoami() },
  createSession: { answers: ['session-v1'], needs: 'id', run: (a) => a.createSession() },
  heartbeatSession: { answers: ['session-v1'], needs: 'id', run: (a) => a.heartbeatSession(1, new AbortController().signal) },
  endSession: noDocument,
  wsTicket: { answers: ['ws-ticket-v1'], needs: 'ticket', run: (a) => a.openPersonSocket({ onOpen: () => undefined, onFrame: () => undefined, onClose: () => undefined }) },
  voiceSession: { answers: ['voice-session-response-v1'], needs: 'rooms.0.token', run: (a) => a.voiceSession('general') },
  voicePresence: { answers: ['voice-presence-v3', 'voice-presence-v1'], needs: 'rooms.0.participants.0.principal_id', run: (a) => a.presence('general') },
  voiceTransmit: noDocument,
  voiceOccupancy: notAsked,
  claimCamera: { answers: ['voice-camera-v1'], needs: 'started_at', run: (a) => a.claimCamera('general') },
  stopCamera: noDocument,
  pushConfig: { answers: ['push-config-v1'], needs: 'transports', run: (a) => a.pushConfig() },
  notificationPreferences: { answers: ['notification-preferences-v1'], needs: 'policy', run: (a) => a.notificationPreferences() },
  putNotificationPreferences: { answers: ['notification-preferences-v1'], needs: 'policy', run: (a) => a.putNotificationPreferences(preferences) },
  voiceSocket: notAsked,
  occupancySocket: notAsked,
  openDm: { answers: ['open-dm-response-v1'], needs: 'conversation.id', run: (a) => a.openDm(5) },
  listDms: { answers: ['list-dm-conversations-response-v1'], needs: 'conversations.0.peer_id', run: (a) => a.listDms() },
  dmSnapshot: { answers: ['dm-snapshot-v1'], needs: 'conversations.0.revision', run: (a) => a.dmSnapshot() },
  dmPreferences: { answers: ['dm-preferences-v1'], needs: 'accept', run: (a) => a.dmPreferences() },
  putDmPreferences: { answers: ['dm-preferences-v1'], needs: 'accept', run: (a) => a.putDmPreferences(contact) },
  getDm: { answers: ['dm-conversation-v1'], needs: 'id', run: (a) => a.getDm(12) },
  setDmState: { answers: ['dm-conversation-v1'], needs: 'id', run: (a) => a.setDmState(12, 'hidden') },
  listDmChanges: { answers: ['list-dm-changes-response-v1'], needs: 'messages.0.body', run: (a) => a.listDmChanges(12, 7) },
  markDmRead: { answers: ['dm-read-state-v1'], needs: 'last_read_id', run: (a) => a.markDmRead(12, 9) },
  listDmMessages: { answers: ['list-dm-messages-response-v1'], needs: 'messages.0.author_id', run: (a) => a.listDmMessages(12) },
  postDmMessage: { answers: ['post-dm-message-response-v1'], needs: 'message.id', run: (a) => a.postDmMessage(12, { body: 'x', client_nonce: 'n' }) },
  editDmMessage: { answers: ['edit-dm-message-response-v1'], needs: 'message.id', run: (a) => a.editDmMessage(12, 9, 'y') },
  removeDmMessage: noDocument,
  uploadDmFile: { answers: ['dm-file-v1'], needs: 'id', run: (a) => a.uploadDmFile(12, 'a.png', 'image/png', new Blob(['x'])) },
  dmFile: { answers: ['dm-file-v1'], needs: 'media_type', run: (a) => a.dmFile(12, 41) },
  dmFileContent: noDocument,
  searchDmMessages: { answers: ['search-dm-messages-response-v1'], needs: 'messages.0.body', run: (a) => a.searchDmMessages(12, 'a') },
  listBlocks: { answers: ['list-blocks-response-v1'], needs: 'blocks.0.principal_id', run: (a) => a.listBlocks() },
  putBlock: { answers: ['block-v1'], needs: 'principal_id', run: (a) => a.putBlock(5) },
  deleteBlock: noDocument,
  invitePrivateCall: { answers: ['private-call-response-v1'], needs: 'call.id', run: (a) => a.invitePrivateCall(12, { action_id: 'a1' }) },
  listPrivateCalls: { answers: ['list-private-calls-response-v1'], needs: 'calls.0.state', run: (a) => a.listPrivateCalls(12) },
  currentPrivateCall: { answers: ['private-call-snapshot-v1'], needs: 'call.id', run: (a) => a.currentPrivateCall() },
  acceptPrivateCall: { answers: ['private-call-response-v1'], needs: 'call.state', run: (a) => a.acceptPrivateCall(call, action) },
  declinePrivateCall: { answers: ['private-call-response-v1'], needs: 'call.state', run: (a) => a.declinePrivateCall(call, action) },
  cancelPrivateCall: { answers: ['private-call-response-v1'], needs: 'call.state', run: (a) => a.cancelPrivateCall(call, action) },
  hangupPrivateCall: { answers: ['private-call-response-v1'], needs: 'call.state', run: (a) => a.hangupPrivateCall(call, action) },
  privateCallSession: { answers: ['private-call-session-v1'], needs: 'token', run: (a) => a.privateCallSession(call) },
  // Its frames are below.
  personSocket: noDocument,
};

function client(status: number, body: unknown): ApiClient {
  const api = new ApiClient({
    fetch: () => Promise.resolve({ status, json: () => Promise.resolve(structuredClone(body)) }),
    onSignal: () => undefined,
    socket: () => ({ close: () => undefined }),
  });
  api.restore('https://conch.example.test', 'b');
  return api;
}

const app = readFileSync('src/app/client.ts', 'utf8');

for (const [name, read] of Object.entries(reads)) {
  if (typeof read === 'string') {
    if (read === notAsked) test(`${name} is not asked for`, () => assert.ok(!app.includes(`'${name}'`), `${name} is used now: give it a row`));
    continue;
  }
  test(`${name} takes an answer with fields of a later server, and none without what it needs`, async () => {
    const all = read.answers.flatMap(documents);
    assert.ok(all.length > 0);
    for (const document of all) {
      const result = await read.run(client(200, extended(load(document))));
      assert.equal(result.ok, true, document);
      assert.ok(!JSON.stringify(result).includes(later), `${document}: the unknown field is dropped`);
    }
    for (const answer of read.answers) {
      assert.equal((await read.run(client(200, without(load(answer), read.needs)))).ok, false, `${answer} without ${read.needs}`);
    }
  });
}

test("a refusal with fields of a later server keeps its code, and a changed call's says how the call is now", async () => {
  // Those of version 0, the one the app reads.
  const refusals = names.filter((name) => name.startsWith('error') && generated.errorV0(load(name)).length === 0);
  assert.ok(refusals.length > 10);
  for (const name of refusals) {
    const document = load(name) as { code: string };
    const refused: { readonly ok: boolean; readonly code?: string } = await client(409, extended(document)).channels();
    assert.deepEqual([refused.ok, refused.code], [false, document.code], name);
  }
  const conflict: DmResult<unknown> = await client(409, extended(load('private-call-conflict-v1'))).acceptPrivateCall(call, action);
  assert.ok(!conflict.ok);
  assert.equal(callNow(conflict)?.state, 'accepted');
});

// The person stream's frames: a golden document's name, and a field it needs.
const frames: readonly (readonly [string, string])[] = [
  ['person-stream-hello-v1', 'instance_id'],
  ['dm-snapshot-v1', 'conversations.0.id'],
  ['dm-message-v1', 'author_id'],
  ['dm-message-edited-v1', 'message.id'],
  ['dm-message-removed-v1', 'message.id'],
  ['dm-changed-v1', 'conversation_id'],
  ['blocks-changed-v1', 'schema'],
  ['private-call-ringing-v1', 'call.id'],
  ['private-call-snapshot-v1', 'call.state'],
  ['private-call-state-v1', 'call.id'],
  ['private-call-stop-ringing-v1', 'call_id'],
];

for (const [name, needs] of frames) {
  test(`the frame ${name} is read with fields of a later server, and not without what it needs`, () => {
    for (const document of documents(name)) {
      const frame = parsePersonFrame(JSON.stringify(extended(load(document))));
      assert.notEqual(frame, null, document);
      assert.ok(!JSON.stringify(frame).includes(later), `${document}: the unknown field is dropped`);
    }
    assert.equal(parsePersonFrame(JSON.stringify(without(load(name), needs))), null, `without ${needs}`);
  });
}

test('every frame the stream knows is in the table', () => {
  const source = readFileSync('src/logic/personStream.ts', 'utf8');
  const known = [...source.matchAll(/^ *case (\w+Schema):/gm)].map((m) => (generated as unknown as Record<string, string>)[m[1] ?? '']);
  assert.deepEqual(known.sort(), frames.map(([name]) => (load(name) as { schema: string }).schema).sort());
});

test('no validator checks what the server sent without fromServer', () => {
  const files = readdirSync('src', { recursive: true, encoding: 'utf8' }).filter((file) => /\.tsx?$/.test(file) && !file.startsWith('logic/schema/'));
  assert.ok(files.length > 20);
  const strict = files.flatMap((file) => {
    const source = readFileSync(`src/${file}`, 'utf8');
    const imported = [...source.matchAll(/import \{([^}]*)\} from '[./\w]*schema\/generated'/g)].flatMap((m) => (m[1] ?? '').match(/\w+/g) ?? []);
    const validators = imported.filter((name) => typeof (generated as unknown as Record<string, unknown>)[name] === 'function');
    // And what the file itself has as a validator: a constant or a parameter.
    const own = [...source.matchAll(/(\w+): Validator</g)].flatMap((m) => m[1] ?? []);
    if (validators.length + own.length === 0) return [];
    // A validator called by itself. Called with (value, path) it is a part of
    // another validator, which whoever reads puts into fromServer.
    const called = new RegExp(`(?<![\\w.])(?:${[...validators, ...own].join('|')})\\((?!value, path\\))`, 'g');
    return [...source.matchAll(called)].map((m) => `${file}: ${m[0]}…)`);
  });
  assert.deepEqual(strict, []);
});
