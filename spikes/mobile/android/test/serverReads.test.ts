/// <reference types="node" />
// Every read of the server (#3798). A server may add a field to an answer at any
// time, and an app that is installed cannot be fixed from there: so each read has
// to take a document with fields it does not know, and still refuse one without a
// field it needs. A read added to the app has to be added here: the table names
// every request (the compiler asks for a new one), and the last test finds a
// validator used without fromServer.
//
// The notification feed is read by the native side: PushCoreTests.kt.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { ApiClient } from '../src/app/client';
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

const preferences = load('notification-preferences-v1') as Parameters<ApiClient['putNotificationPreferences']>[0];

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
  wsTicket: notAsked,
  voiceSession: { answers: ['voice-session-response-v1'], needs: 'rooms.0.token', run: (a) => a.voiceSession('general') },
  voicePresence: { answers: ['voice-presence-v1'], needs: 'rooms.0.participants.0.principal_id', run: (a) => a.presence('general') },
  voiceTransmit: noDocument,
  voiceOccupancy: notAsked,
  claimCamera: { answers: ['voice-camera-v1'], needs: 'started_at', run: (a) => a.claimCamera('general') },
  stopCamera: noDocument,
  pushConfig: { answers: ['push-config-v1'], needs: 'transports', run: (a) => a.pushConfig() },
  notificationPreferences: { answers: ['notification-preferences-v1'], needs: 'policy', run: (a) => a.notificationPreferences() },
  putNotificationPreferences: { answers: ['notification-preferences-v1'], needs: 'policy', run: (a) => a.putNotificationPreferences(preferences) },
  voiceSocket: notAsked,
  occupancySocket: notAsked,
};

function client(status: number, body: unknown): ApiClient {
  const api = new ApiClient({
    fetch: () => Promise.resolve({ status, json: () => Promise.resolve(structuredClone(body)) }),
    onSignal: () => undefined,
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

test('a refusal with fields of a later server keeps its code', async () => {
  // Those of version 0, the one the app reads.
  const refusals = names.filter((name) => name.startsWith('error') && generated.errorV0(load(name)).length === 0);
  assert.ok(refusals.length > 10);
  for (const name of refusals) {
    const document = load(name) as { code: string };
    const refused: { readonly ok: boolean; readonly code?: string } = await client(409, extended(document)).channels();
    assert.deepEqual([refused.ok, refused.code], [false, document.code], name);
  }
});

test('no validator checks what the server sent without fromServer', () => {
  const files = readdirSync('src', { recursive: true, encoding: 'utf8' }).filter((file) => /\.tsx?$/.test(file) && !file.startsWith('logic/schema/'));
  assert.ok(files.length > 10);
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
