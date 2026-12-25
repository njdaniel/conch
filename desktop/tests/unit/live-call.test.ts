import { describe, expect, it } from 'vitest';

import { liveCallName } from '../../main/live-call.ts';

describe('liveCallName (issue #2726)', () => {
  it.each([
    ['channel voice running', { status: 'running', channel: 'lounge' }, null, { name: '#lounge' }],
    ['channel voice starting', { status: 'starting', channel: '#lounge' }, null, { name: '#lounge' }],
    ['a private call', { status: 'running', channel: null, call: 'call-id' }, null, { name: 'a private call' }],
    ['an own share with no voice', { status: 'idle', channel: null }, 'lounge', { name: '#lounge', sharing: true }],
    ['idle, nothing shared (watching a stream is not a call)', { status: 'idle', channel: null }, null, null],
    ['voice that has ended', { status: 'ended', channel: 'lounge' }, null, null],
    ['voice that failed', { status: 'failed', channel: 'lounge' }, null, null],
  ] as const)('%s', (_name, voice, share, want) => {
    expect(liveCallName(voice, share)).toEqual(want);
  });

  it('never carries the call id', () => {
    expect(JSON.stringify(liveCallName({ status: 'running', channel: null, call: 'secret-call-id' }, null))).not.toContain('secret');
  });
});
