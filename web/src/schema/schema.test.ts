// Checks the TypeScript wire types, generated from pkg/schema by
// `go generate ./pkg/schema`, against pkg/schema's golden fixtures, the same
// files the Go tests decode. A generated validator that disagrees with Go
// fails here; one that disagrees with its type fails the typecheck.
import { describe, expect, it } from 'vitest';
import {
  agentActivityV1,
  approvalV1,
  channelMemberV1,
  channelV0,
  errorV0,
  escalationTarget,
  health,
  interventionV1,
  joinSettingsResponseV1,
  listChannelsResponse,
  listMessagesResponseV2,
  messageV2,
  permission,
  permissionsResponseV1,
  postMessageResponseV2,
  profileBadgeRequestV1,
  profileBadgeV1,
  runV1,
  serverMemberV1,
  sessionRosterV1,
  sessionV1,
  translateMessagesResponseV1,
  translationReadyV1,
  translationResetV1,
  translationSpoilerPartV1,
  messageTranslationV1,
  whoAmIResponseV1,
  wsTicketV1,
  type JoinSettingsResponseV1,
  type PermissionsResponseV1,
  type WhoAmIResponseV1,
} from './generated';
import { families } from './generated.families';
import type { Validator } from './validate';

// Read by relative path, so the test sees the fixtures of this checkout.
const fixtures = import.meta.glob<unknown>('../../../pkg/schema/testdata/*.json', {
  eager: true,
  import: 'default',
});

const byName = new Map(
  Object.entries(fixtures).map(([path, doc]) => [path.slice(path.lastIndexOf('/') + 1), doc]),
);

// families, generated from pkg/schema/ts.go, is each fixture family that has
// a TypeScript type. A family is a base name and its variants: message-v2 is
// message-v2.json and every message-v2-*.json, so a fixture Go adds later is
// checked without a change here.
function inFamily(file: string, family: string): boolean {
  return file === `${family}.json` || (file.startsWith(`${family}-`) && file.endsWith('.json'));
}

describe('golden fixtures', () => {
  it('are found', () => {
    expect(byName.size).toBeGreaterThan(0);
  });

  const cases = families.flatMap(([family, check]) =>
    [...byName.keys()].filter((file) => inFamily(file, family)).map((file) => ({ family, file, check })),
  );

  it.each(families.map(([family]) => family))('family %s has at least one fixture', (family) => {
    expect(cases.some((c) => c.family === family)).toBe(true);
  });

  it.each(cases)('$file matches its TypeScript type', ({ file, check }) => {
    expect(check(byName.get(file))).toEqual([]);
  });
});

// The validators must be able to fail, or the test above proves nothing.
describe('validators refuse', () => {
  const whoami = { id: 1, kind: 'human', name: 'nick', role: 'operator' };
  const message = {
    schema: 'conch.message.v2',
    id: 42,
    channel_id: 7,
    author_id: 3,
    created_at: '2026-07-13T12:34:56.789Z',
    body: 'hello',
  };

  const session = {
    schema: 'conch.session.v1',
    id: 11,
    principal_id: 1,
    kind: 'human',
    name: 'Nick',
    client: 'browser',
    state: 'online',
    status: 'online',
    started_at: '2026-10-13T08:58:12.000Z',
    last_seen_at: '2026-10-13T09:05:00.000Z',
    interventions: [],
    outcome_unknown: false,
  };

  const refusals: { name: string; check: Validator<unknown>; value: unknown; want: string }[] = [
    { name: 'a missing required key', check: whoAmIResponseV1, value: { id: 1, kind: 'human', name: 'nick' }, want: '$.role: required key is missing' },
    { name: 'a value of the wrong type', check: whoAmIResponseV1, value: { ...whoami, id: '1' }, want: '$.id: want an integer' },
    { name: 'a fractional id', check: whoAmIResponseV1, value: { ...whoami, id: 1.5 }, want: '$.id: want an integer' },
    { name: 'a value outside a closed vocabulary', check: whoAmIResponseV1, value: { ...whoami, role: 'admin' }, want: '$.role: want one of operator, member' },
    { name: 'a key the type does not have', check: whoAmIResponseV1, value: { ...whoami, extra: true }, want: '$.extra: key is not in the TypeScript type' },
    { name: 'an inherited name as a key', check: whoAmIResponseV1, value: JSON.parse(`{"id":1,"kind":"human","name":"nick","role":"operator","constructor":1}`) as unknown, want: '$.constructor: key is not in the TypeScript type' },
    { name: 'something that is not an object', check: whoAmIResponseV1, value: [whoami], want: '$: want an object, got an array' },
    { name: 'a malformed timestamp', check: channelV0, value: { id: 7, name: 'general', created_at: '13 July 2026' }, want: '$.created_at: want an RFC 3339 timestamp' },
    { name: 'a bad element in a list', check: listChannelsResponse, value: { channels: [{ id: 7, name: 3, created_at: '2026-07-13T12:34:56Z' }] }, want: '$.channels[0].name: want a string' },
    { name: 'another envelope version', check: messageV2, value: { ...message, schema: 'conch.message.v1' }, want: '$.schema: want one of conch.message.v2' },
    { name: 'an unknown audience kind', check: messageV2, value: { ...message, audience: { kind: 'channel' } }, want: '$.audience.kind: want one of net, principals' },
    { name: 'a net audience listing principals', check: messageV2, value: { ...message, audience: { kind: 'net', net_id: 3, principal_ids: [3] } }, want: '$.audience.principal_ids: key is not in the TypeScript type' },
    { name: 'a principals audience without its list', check: messageV2, value: { ...message, audience: { kind: 'principals' } }, want: '$.audience.principal_ids: required key is missing' },
    { name: 'an optional key of the wrong type', check: channelMemberV1, value: { principal_id: 3, created_at: '2026-10-08T12:00:00.000Z', kind: 'robot' }, want: '$.kind: want one of human, agent' },
    { name: 'a ticket without its expiry', check: wsTicketV1, value: { ticket: 'conch_wst_x' }, want: '$.expires_at: required key is missing' },
    { name: 'an escalation to a principal naming a topic too', check: escalationTarget, value: { kind: 'principal', principal_id: 3, topic: 't' }, want: '$.topic: key is not in the TypeScript type' },
    { name: 'an escalation to a topic without one', check: escalationTarget, value: { kind: 'ntfy_topic' }, want: '$.topic: required key is missing' },
    { name: 'an approval in a state it cannot have', check: approvalV1, value: { state: 'maybe' }, want: '$.state: want one of pending, escalated, resolved, expired' },
    { name: 'a post response without a message', check: postMessageResponseV2, value: {}, want: '$.message: required key is missing' },
    { name: 'a session status outside the vocabulary', check: sessionV1, value: { ...session, status: 'busy' }, want: '$.status: want one of online, idle' },
    { name: 'a session without outcome_unknown', check: sessionV1, value: { ...session, outcome_unknown: undefined }, want: '$.outcome_unknown: want a boolean' },
    { name: 'a roster of another schema', check: sessionRosterV1, value: { schema: 'conch.session.v1', channel_id: 7, sessions: [] }, want: '$.schema: want one of conch.session_roster.v1' },
    { name: 'a run in a state it cannot have', check: runV1, value: { schema: 'conch.run.v1', id: 1, session_id: 1, principal_id: 1, channel_id: 1, state: 'paused', task: 't', started_at: '2026-10-13T09:01:00Z' }, want: '$.state: want one of queued' },
    { name: 'an intervention state outside the vocabulary', check: interventionV1, value: { schema: 'conch.intervention.v1', id: 1, run_id: 1, kind: 'cancel', state: 'done', requested_by: 1, requested_at: '2026-10-13T09:01:00Z' }, want: '$.state: want one of requested' },
    { name: 'an activity kind outside the vocabulary', check: agentActivityV1, value: { schema: 'conch.agent.activity.v1', id: 1, run_id: 1, principal_id: 1, kind: 'dance', summary: 's', at: '2026-10-13T09:01:00Z' }, want: '$.kind: want one of run_started' },
    { name: 'a page with a bad message', check: listMessagesResponseV2, value: { messages: [{ ...message, id: 'x' }] }, want: '$.messages[0].id: want an integer' },
    // server_mode (ADR-011, issue #865): normal mode omits the field, so
    // "normal" is never a wire value and only "temporary" is one.
    { name: 'a server mode that is said by omission', check: whoAmIResponseV1, value: { ...whoami, server_mode: 'normal' }, want: '$.server_mode: want one of temporary' },
    { name: 'a health answer with a server mode that is not one', check: health, value: { status: 'ok', version: 'v1', db: 'ok', voice: 'not_configured', server_mode: 'normal' }, want: '$.server_mode: want one of temporary' },
  ];

  it.each(refusals)('$name', ({ check, value, want }) => {
    const problems = check(value);
    expect(problems.some((p) => p.startsWith(want)), problems.join('; ')).toBe(true);
  });
});

// A closed vocabulary the client tolerates (issue #1051): Permission,
// PermissionsWarning, JoinWarning and the others pkg/schema/ts.go marks
// tolerant. A bundle built before a value shipped reads a document that
// carries it, and keeps the value, so a tab left open across an upgrade
// still signs in. A strict vocabulary beside it refuses as before.
describe('tolerant vocabularies', () => {
  // A permission no bundle knows: the twelfth and every later one look like
  // this to a bundle built before them.
  const future = 'fly_the_server';
  const whoami = byName.get('whoami-response-v1-permissions.json') as WhoAmIResponseV1;
  const permissions = byName.get('permissions-response-v1.json') as PermissionsResponseV1;
  const joining = byName.get('join-settings-response-v1.json') as JoinSettingsResponseV1;

  it('reads the fixtures this test builds on', () => {
    expect(whoami.permissions).toBeDefined();
    expect(permissions.rows.length).toBeGreaterThan(0);
    expect(joining.warnings).toBeDefined();
  });

  const accepted: { name: string; check: Validator<unknown>; value: unknown }[] = [
    { name: 'a whoami naming an unknown permission', check: whoAmIResponseV1, value: { ...whoami, permissions: [...(whoami.permissions ?? []), future] } },
    { name: 'a refusal naming an unknown permission', check: errorV0, value: { code: 'permission_denied', message: 'no', permission: future } },
    {
      name: 'a permissions document with an unknown permission, warning, preset and column',
      check: permissionsResponseV1,
      value: {
        ...permissions,
        rows: [...permissions.rows, { permission: future, member: false, operator: true }],
        warnings: [...permissions.warnings, 'future_warning'],
        presets: [...permissions.presets, { preset: 'future_preset', member: [future] }],
        editable: [...permissions.editable, 'future_role'],
        issued_to_others: [{ kind: 'future_kind', id: 1, principal_id: 2, issued_by: 3, issued_at: '2026-10-23T12:00:00.000Z' }],
      },
    },
    { name: 'joining settings with an unknown warning', check: joinSettingsResponseV1, value: { ...joining, warnings: [...joining.warnings, 'future_warning'] } },
  ];

  it.each(accepted)('accepts $name', ({ check, value }) => {
    expect(check(value)).toEqual([]);
  });

  it('keeps the value as it came', () => {
    const doc = { ...whoami, permissions: [future] };
    expect(whoAmIResponseV1(doc)).toEqual([]);
    expect(doc.permissions).toEqual([future]);
  });

  const refused: { name: string; check: Validator<unknown>; value: unknown; want: string }[] = [
    { name: 'an empty string', check: permission, value: '', want: '$: want one of create_public_channels' },
    { name: 'something that is not a string', check: permission, value: 3, want: '$: want one of create_public_channels' },
    { name: 'a null', check: permission, value: null, want: '$: want one of create_public_channels' },
    { name: 'a strict vocabulary beside a tolerated value', check: whoAmIResponseV1, value: { ...whoami, permissions: [future], role: 'admin' }, want: '$.role: want one of operator, member' },
  ];

  it.each(refused)('still refuses $name', ({ check, value, want }) => {
    const problems = check(value);
    expect(problems.some((p) => p.startsWith(want)), problems.join('; ')).toBe(true);
  });
});

// Chat message translation (issue #2835). The rules between fields that a
// shape cannot say are generated from the Go Validate methods
// (cmd/schema-ts writeRules); each must refuse what Go refuses.
describe('translation', () => {
  // Every translation fixture is checked above only if its family is in the
  // generated list: a row removed from pkg/schema/ts.go must fail here, not
  // drop its fixtures from the check.
  it.each([...byName.keys()].filter((file) => file.includes('transl') && !file.startsWith('error-')))(
    '%s is in a generated family',
    (file) => {
      expect(families.some(([family]) => inFamily(file, family))).toBe(true);
    },
  );

  const provider = { id: 'p1', locality: 'self_hosted', endpoint: 'http://10.0.0.5:5000/' };
  const translated = {
    kind: 'channel',
    channel_id: 7,
    message_id: 42,
    revision: 1765622336789,
    target: 'en',
    request_id: 'r-1',
    state: 'translated',
    source_lang: 'es',
    confidence: 90,
    parts: [{ kind: 'text', text: 'hello' }],
    provider,
  };
  const pending = { ...translated, state: 'pending', source_lang: undefined, confidence: undefined, parts: undefined };
  // JSON drops undefined keys, as the wire would.
  const wire = (v: unknown): unknown => JSON.parse(JSON.stringify(v)) as unknown;

  it('accepts a valid item, response and frames', () => {
    expect(messageTranslationV1(wire(translated))).toEqual([]);
    expect(messageTranslationV1(wire(pending))).toEqual([]);
    expect(translateMessagesResponseV1(wire({ translations: [translated, { ...pending, message_id: 43 }] }))).toEqual([]);
    expect(translationResetV1({ schema: 'conch.translation_reset.v1', scope: 'server', reason: 'off' })).toEqual([]);
  });

  const reset = { schema: 'conch.translation_reset.v1', reason: 'off' };
  const refusals: { name: string; check: Validator<unknown>; value: unknown; want: string }[] = [
    { name: 'a channel item with both ids', check: messageTranslationV1, value: { ...translated, conversation_id: 31 }, want: '$: want channel_id alone' },
    { name: 'a channel item with neither id', check: messageTranslationV1, value: wire({ ...translated, channel_id: undefined }), want: '$: want channel_id alone' },
    { name: 'a channel item by conversation id', check: messageTranslationV1, value: wire({ ...translated, channel_id: undefined, conversation_id: 7 }), want: '$: want channel_id alone' },
    { name: 'a dm item by channel id', check: messageTranslationV1, value: { ...translated, kind: 'dm' }, want: '$: want channel_id alone' },
    { name: 'a pending item with parts', check: messageTranslationV1, value: wire({ ...pending, parts: [{ kind: 'text', text: 'x' }] }), want: '$.parts: want parts on translated' },
    { name: 'a translated item without parts', check: messageTranslationV1, value: { ...translated, parts: [] }, want: '$.parts: want parts on translated' },
    { name: 'a translated item without source_lang', check: messageTranslationV1, value: wire({ ...translated, source_lang: undefined, confidence: undefined }), want: '$.source_lang: want one on translated' },
    { name: 'a not_found item with a revision', check: messageTranslationV1, value: wire({ ...pending, state: 'not_found' }), want: '$.revision: want one on every state but not_found' },
    { name: 'a not_found item with a detection', check: messageTranslationV1, value: wire({ ...pending, state: 'not_found', revision: undefined, source_lang: 'es' }), want: '$: want no detection on not_found' },
    { name: 'a failed item without a reason', check: messageTranslationV1, value: wire({ ...pending, state: 'failed' }), want: '$.reason: want a reason on failed' },
    { name: 'a rate_limited item without a delay', check: messageTranslationV1, value: wire({ ...pending, state: 'rate_limited' }), want: '$.retry_after_ms: want one on rate_limited' },
    { name: 'a delay past the bound', check: messageTranslationV1, value: wire({ ...pending, retry_after_ms: 2764800001 }), want: '$.retry_after_ms: want an integer from 0 to 2764800000' },
    { name: 'a confidence over 100', check: messageTranslationV1, value: { ...translated, confidence: 101 }, want: '$.confidence: want an integer from 0 to 100' },
    { name: 'a bad language tag', check: messageTranslationV1, value: { ...translated, target: 'en_GB' }, want: '$.target: want a language tag' },
    { name: 'a bad request id', check: messageTranslationV1, value: { ...translated, request_id: 'a b' }, want: '$.request_id: want' },
    { name: 'an empty response', check: translateMessagesResponseV1, value: { translations: [] }, want: '$.translations: want 1 to 50 items' },
    { name: 'a response answering one message twice', check: translateMessagesResponseV1, value: { translations: [translated, translated] }, want: '$.translations: want one item per message' },
    { name: 'a pending ready frame', check: translationReadyV1, value: { schema: 'conch.translation_ready.v1', translation: wire(pending) }, want: '$.translation.state: want a completion' },
    { name: 'a dm reset with both ids', check: translationResetV1, value: { ...reset, scope: 'dm', channel_id: 7, conversation_id: 31 }, want: '$: want channel_id alone for a channel scope' },
    { name: 'a dm reset with neither id', check: translationResetV1, value: { ...reset, scope: 'dm' }, want: '$: want channel_id alone for a channel scope' },
    { name: 'a server reset with an id', check: translationResetV1, value: { ...reset, scope: 'server', channel_id: 7 }, want: '$: want channel_id alone for a channel scope' },
    { name: 'a spoiler inside a spoiler', check: translationSpoilerPartV1, value: { kind: 'spoiler', text: 'x' }, want: '$.kind: want a part a spoiler may hold' },
  ];

  it.each(refusals)('refuses $name', ({ check, value, want }) => {
    const problems = check(value);
    expect(problems.some((p) => p.startsWith(want)), problems.join('; ')).toBe(true);
  });
});

// Profile badges (issue #3789): a row keeps an icon or a colour this bundle
// does not know, and a request naming one is refused, as in Go.
describe('profile badges', () => {
  it.each(['profile-badge', 'list-profile-badges'].flatMap((start) => [...byName.keys()].filter((file) => file.startsWith(start))))(
    '%s is in a generated family',
    (file) => {
      expect(families.some(([family]) => inFamily(file, family))).toBe(true);
    },
  );

  const later = { id: 9, name: 'Later', icon: 'kite', colour: 'teal' };
  const rows: { name: string; check: Validator<unknown>; file: string }[] = [
    { name: 'a server member', check: serverMemberV1, file: 'server-member-v1-badges.json' },
    { name: 'a channel member', check: channelMemberV1, file: 'channel-member-v1-badges.json' },
  ];

  it.each(rows)('$name keeps a badge with an unknown icon and colour', ({ check, file }) => {
    const row = { ...(byName.get(file) as object), badges: [later] };
    expect(check(row)).toEqual([]);
    expect(row.badges).toEqual([{ id: 9, name: 'Later', icon: 'kite', colour: 'teal' }]);
  });

  it('refuses a badge without an icon', () => {
    expect(profileBadgeV1({ ...later, icon: '' })).not.toEqual([]);
  });

  const request = { name: 'Game night', icon: 'dice', colour: 'green' };
  const badName = '$.name: want only letters';
  const badLength = '$.name: want 1 to 24 characters';

  it.each(['x', "R&D - it's v2.0!+", '\u00e9'.repeat(24), 'Cafe\u0301', '\u0928\u092e\u0938\u094d\u0924\u0947 \u0967', '\u{20000}'.repeat(24)])(
    'takes the name %j',
    (name) => {
      expect(profileBadgeRequestV1({ ...request, name })).toEqual([]);
    },
  );

  const refused: { name: string; change: object; want: string }[] = [
    { name: 'an unknown icon', change: { icon: 'crown' }, want: '$.icon: want one of star, heart' },
    { name: 'an unknown colour', change: { colour: 'red' }, want: '$.colour: want one of green, blue' },
    { name: 'a beside mark', change: { beside: true }, want: '$.beside: key is not in the TypeScript type' },
    { name: 'an empty name', change: { name: '' }, want: badLength },
    { name: '25 characters', change: { name: 'a'.repeat(25) }, want: badLength },
    { name: 'a space at the end', change: { name: 'Game ' }, want: badName },
    { name: 'brackets', change: { name: '[Owner]' }, want: badName },
    { name: 'an emoji', change: { name: 'Game \u{1f3b2}' }, want: badName },
    { name: 'a line break at the end', change: { name: 'Game\n' }, want: badName },
    { name: 'a zero-width space', change: { name: 'Game\u200bnight' }, want: badName },
    { name: 'a variation selector', change: { name: 'Game\ufe0f' }, want: badName },
    { name: 'a Hangul filler', change: { name: '\u3164' }, want: badName },
  ];

  it.each(refused)('refuses a request with $name', ({ change, want }) => {
    const problems = profileBadgeRequestV1({ ...request, ...change });
    expect(problems.some((p) => p.startsWith(want)), problems.join('; ')).toBe(true);
  });
});
