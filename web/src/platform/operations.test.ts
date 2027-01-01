import { readFileSync } from 'node:fs';
import { describe, expect, it } from 'vitest';
import { call, documentTag, fileQuery, ifMatchCall, isOperationServed, operations, pathOf, previewCall, queryOf, type OperationId } from './operations';

// Verify the operation table's availability against the handlers registered
// in internal/server/routes.go. The UI uses the same availability to offer controls.
// Read through Node's fs (vitest runs in Node, from web/), so the dev server
// needs no widened file access.
const routesSource = readFileSync('../internal/server/routes.go', 'utf8');

// A pattern is "METHOD /path" in a Go string; {name} wildcards are compared
// without their names (the server calls a principal {principal_id}, the table
// {principal}).
const pattern = (method: string, path: string) => `${method} ${path.replace(/\{\w+\}/g, '{}')}`;
const served = new Set([...routesSource.matchAll(/"((?:GET|POST|PUT|PATCH|DELETE) \/[^"\s]*)"/g)].map((match) => {
  const [method = '', path = ''] = (match[1] ?? '').split(' ');
  return pattern(method, path);
}));

const entries = Object.entries(operations) as [OperationId, (typeof operations)[OperationId]][];

describe('the preview header', () => {
  // The server answers the header on these five reads and refuses it on every
  // other route (internal/server/routes.go, asPreviewable). A change to this
  // list is a decision, made on the server first.
  it('is allowed on the five previewable reads and no other operation', () => {
    const allowed = entries.filter(([, entry]) => entry.previewable === true).map(([id]) => id).sort();
    expect(allowed).toEqual(['channelDirectory', 'directoryMembers', 'listChannels', 'listMembers', 'preview']);
    for (const [id, entry] of entries) if (entry.previewable === true) expect(entry.method, id).toBe('GET');
  });

  it('is set by previewCall alone, on a previewable operation', () => {
    expect(previewCall('listChannels', 7)).toEqual({ op: 'listChannels', previewAs: 7 });
    expect(call('listChannels').previewAs).toBeUndefined();
    expect(() => previewCall('postMessage', 7, { channel: 'x' })).toThrow();
    expect(() => previewCall('whoami', 7)).toThrow();
  });

  it('is marked on the route the server serves', () => {
    expect(routesSource).toMatch(/GET \/v1\/preview[^\n]*asPreviewable/);
  });
});

describe('the operation table', () => {
  it('reads the server route table', () => {
    expect(served.size).toBeGreaterThan(50);
    expect(served.has('GET /v1/whoami')).toBe(true);
  });

  // Registering a handler requires clearing awaitingServer so the UI can use it.
  it.each(entries)('%s matches the availability of its conchd route', (id, entry) => {
    const route = served.has(pattern(entry.method, entry.path));
    expect(isOperationServed(id), `${entry.method} ${entry.path} ${route ? 'is registered in routes.go' : 'is missing from routes.go'}`).toBe(route);
  });

  it.each([['getDmPreferences', 'GET'], ['putDmPreferences', 'PUT']])('binds %s to the caller’s DM preferences', (id, method) => {
    const entry = entries.find(([name]) => name === id)?.[1];
    expect(entry).toMatchObject({ method, path: '/v1/dms/preferences', auth: 'bearer' });
  });

  it('binds the per-person DM switch to its authenticated operation', () => {
    const entry = Object.entries(operations).find(([name]) => name === 'setDmPermission')?.[1];
    expect(entry).toMatchObject({ method: 'PUT', path: '/v1/principals/{id}/dm-permission', auth: 'bearer' });
  });

  it('has one entry per request: no method and path twice', () => {
    const seen = entries.map(([, entry]) => pattern(entry.method, entry.path));
    expect(new Set(seen).size).toBe(seen.length);
  });

  it('validates the two dedicated voice operations strictly', () => {
    const request = operations.voicePresenceState.request;
    const transmit = operations.voiceTransmit.request;
    const controls = { participant_sid: 'PA_mic', revision: 1, muted: true, deafened: true };
    expect(transmit?.({ state: 'started' })).toEqual([]);
    expect(transmit?.(controls)).not.toEqual([]);
    expect(transmit?.({ state: 'started', muted: true })).not.toEqual([]);
    expect(request?.(controls)).toEqual([]);
    expect(request?.({ ...controls, principal_id: 3 })).not.toEqual([]);
    expect(request?.({ ...controls, state: 'started' })).not.toEqual([]);
    expect(request?.({ ...controls, muted: null })).not.toEqual([]);
    expect(request?.({ ...controls, deafened: null })).not.toEqual([]);
    expect(request?.({ ...controls, revision: 0 })).not.toEqual([]);
  });

  it('names only absolute paths, and a credential field only where the answer holds one', () => {
    for (const [id, entry] of entries) {
      expect(entry.path.startsWith('/'), id).toBe(true);
      expect(entry.path.includes('?'), id).toBe(false);
      if (entry.credentials !== undefined) expect(entry.renderer, `${id} holds a credential`).toBe(false);
    }
  });

  // The desktop renderer may not invoke these (an answer that holds a
  // credential, a socket ticket, or the person's own voice grant). The browser
  // holds them itself and is unaffected. Avatar operations wait for desktop
  // support for avatar upload and download. A change to this list is a decision.
  it('pins what the desktop renderer cannot invoke', () => {
    const blocked = entries.filter(([, entry]) => !entry.renderer).map(([id]) => id).sort();
    expect(blocked).toEqual(
      [
        'avatarBytes',
        'changePassword',
        'convertGuest',
        'createHook',
        'createMemberLink',
        'createPrincipalCredential',
        'createPrincipalSignInLink',
        'createSignInLink',
        'deleteAvatar',
        'issueRecoveryResetLink',
        'joinAccount',
        'joinGuest',
        'login',
        'loginTotp',
        'privateCallSession',
        'putAvatar',
        'reauth',
        'redeemInvite',
        'redeemInviteGuest',
        'redeemSignInLink',
        'resetPassword',
        'redeemRecoveryCode',
        'generateRecoveryCodes',
        'setPassword',
        'setupRedeem',
        'totpEnroll',
        'voiceSession',
        // The person's own voice is the helper's there (issue #3879).
        'voiceSessionCurrent',
        'voiceViewer',
        // Main keeps the record of the desktop's screen companion and ends it
        // itself (issue #1579).
        'voiceViewerEnd',
        'wsTicket',
      ].sort(),
    );
  });

  it('marks the channel voice session grant, and every operation whose answer holds a token, as not the renderer’s', () => {
    expect(operations.voiceSession.renderer).toBe(false);
    for (const [id, entry] of entries) {
      if (entry.credentials?.includes('token') === true) expect(entry.renderer, id).toBe(false);
    }
  });

  // Every response field that is a token, a code, a ticket or a secret: the
  // operation that returns it is the main process's, with the field named.
  it('blocks, and names the field of, every operation whose answer carries a secret', () => {
    const carrying: Partial<Record<OperationId, string>> = {
      login: 'token',
      loginTotp: 'token',
      changePassword: 'token',
      setPassword: 'token',
      resetPassword: 'token',
      redeemRecoveryCode: 'token',
      generateRecoveryCodes: 'codes',
      setupRedeem: 'token',
      redeemInvite: 'token',
      redeemInviteGuest: 'token',
      redeemSignInLink: 'token',
      joinGuest: 'token',
      joinAccount: 'token',
      convertGuest: 'token',
      wsTicket: 'ticket',
      voiceSession: 'rooms',
      privateCallSession: 'token',
      voiceViewer: 'token',
      createSignInLink: 'code',
      createMemberLink: 'code',
      totpEnroll: 'secret',
      createPrincipalSignInLink: 'code',
      issueRecoveryResetLink: 'code',
      createPrincipalCredential: 'token',
      createHook: 'token',
    };
    for (const [id, field] of Object.entries(carrying) as [OperationId, string][]) {
      expect(operations[id].renderer, id).toBe(false);
      expect(operations[id].credentials, id).toContain(field);
    }
  });

  // The call grant is as the channel voice grant: the room's name and its token
  // are credentials, and the renderer cannot reach the operation.
  it('keeps the private call session grant out of the renderer, with its token and room named as credentials', () => {
    expect(operations.privateCallSession.renderer).toBe(false);
    expect(operations.privateCallSession.credentials).toEqual(expect.arrayContaining(['token', 'room']));
  });

  it('marks the routes that take a secret with a working credential', () => {
    const secret = entries.filter(([, entry]) => entry.secret === true).map(([id]) => id).sort();
    expect(secret).toEqual(['changePassword', 'reauth', 'setPassword', 'totpConfirm', 'totpRemove']);
  });

  it('opens its sockets by ticket on GET routes', () => {
    const sockets = entries.filter(([, entry]) => entry.socket === true);
    expect(sockets.map(([id]) => id).sort()).toEqual(['eventsSocket', 'messagesSocket', 'occupancySocket', 'personSocket', 'voiceSocket']);
    for (const [, entry] of sockets) expect(entry.method).toBe('GET');
  });
});

describe('a document’s tag and a write’s condition (issue #3581)', () => {
  const hex = '0a'.repeat(32);

  it.each<[string, string | null, boolean]>([
    ['conchd’s', `"${hex}"`, true],
    ['none, from an older server', null, false],
    ['one a proxy made weak', `W/"${hex}"`, false],
    ['one a proxy marked with an encoding', `"${hex}-gzip"`, false],
    ['one without quotes', hex, false],
  ])('a tag is kept only as conchd made it: %s', (_what, etag, kept) => {
    expect(documentTag(etag)).toBe(kept ? etag : undefined);
  });

  it('are the voice preferences’ read and write alone', () => {
    expect(entries.filter(([, entry]) => entry.tagged === true).map(([id, entry]) => [id, entry.method])).toEqual([['getVoicePreferences', 'GET']]);
    expect(entries.filter(([, entry]) => entry.conditional === true).map(([id, entry]) => [id, entry.method])).toEqual([['putVoicePreferences', 'PUT']]);
  });

  it('a condition is set by ifMatchCall alone, on a conditional write', () => {
    expect(ifMatchCall('putVoicePreferences', `"${hex}"`)).toEqual({ op: 'putVoicePreferences', ifMatch: `"${hex}"` });
    expect(ifMatchCall('putVoicePreferences', undefined)).toEqual({ op: 'putVoicePreferences' });
    expect(() => ifMatchCall('getVoicePreferences', `"${hex}"`)).toThrow();
  });
});

describe('the direct message operations', () => {
  it('are the routes of pkg/schema/dm.go, in a conversation id space of their own', () => {
    expect(pathOf(call('openDm'))).toBe('/v1/dms');
    expect(pathOf(call('listDmMessages', { conversation: 12 }, queryOf({ order: 'desc' })))).toBe('/v1/dms/12/messages?order=desc');
    expect(operations.editDmMessage.method).toBe('PATCH');
    expect(pathOf(call('editDmMessage', { conversation: 12, message: 42 }))).toBe('/v1/dms/12/messages/42');
    expect(pathOf(call('removeDmMessage', { conversation: 12, message: 42 }))).toBe('/v1/dms/12/messages/42');
    expect(pathOf(call('dmFileMeta', { conversation: 12, file: 41 }))).toBe('/v1/dms/12/files/41');
  });
  it('are reads and writes of people with a bearer credential, and none can be previewed', () => {
    for (const [id, entry] of entries) {
      if (!/^dm|Dm/.test(id)) continue;
      expect(entry.auth, id).toBe('bearer');
      expect(entry.previewable, id).toBeUndefined();
    }
  });
});

describe('pathOf', () => {
  it('fills the template with encoded values and leaves a plain path alone', () => {
    expect(pathOf(call('whoami'))).toBe('/v1/whoami');
    expect(pathOf(call('listMessages', { channel: 'red team' }))).toBe('/v2/channels/red%20team/messages');
    expect(pathOf(call('putMember', { channel: 'a/b', principal: 7 }))).toBe('/v1/channels/a%2Fb/members/7');
    expect(pathOf(call('revokeAll', { principal: 3 }))).toBe('/v1/principals/3/credentials/revoke-all');
  });

  it('appends the query as given', () => {
    expect(pathOf(call('listMessages', { channel: 'x' }, queryOf({ order: 'asc', limit: '50', after: '9' })))).toBe('/v2/channels/x/messages?order=asc&limit=50&after=9');
    expect(pathOf(call('uploadFile', { channel: 'red team' }, fileQuery('screen shot.png')))).toBe('/v2/channels/red%20team/files?filename=screen%20shot.png');
    expect(pathOf(call('stopShare', { channel: 'x' }, ''))).toBe('/v1/channels/x/voice/share');
  });

  it('refuses a call that leaves a value out, rather than send the braces', () => {
    expect(() => pathOf(call('listMessages'))).toThrow(/needs channel/);
  });
});

describe('the share claim answer (issue #1638)', () => {
  const v1 = { principal_id: 7, started_at: '2026-11-09T12:00:00Z', audio: false };
  const quality = { resolution: '720p', frame_rate: 30 };

  it.each([
    ['a V1 answer', () => ({ ...v1 }), true],
    ['a V2 answer', () => ({ ...v1, quality: { ...quality } }), true],
    ['an empty object', () => ({}), false],
    ['a list', () => [v1], false],
    ['null', () => null, false],
  ])('%s', (_name, body, good) => {
    const validate = operations.claimShare.response;
    expect(validate).toBeDefined();
    expect(validate?.(body()).length === 0).toBe(good);
  });

  it('keeps the quality of a V2 answer', () => {
    const body: Record<string, unknown> = { ...v1, quality: { ...quality } };
    expect(operations.claimShare.response?.(body)).toEqual([]);
    expect(body['quality']).toEqual(quality);
  });
});
