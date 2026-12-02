import { afterEach, describe, expect, it, vi } from 'vitest';

import { dmTransport } from '../api';
import { privateCallAPI } from './api';

// A call request that never went out (the sign-in changed while it waited
// for a credential replacement) is a plain failure, not no-reply: no-reply
// makes the controller resend, and that resend would bind to whoever is
// signed in by then (#2314 security review).
describe('privateCallAPI send results', () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  const scope = { origin: 'https://conch.test', account: 7 };

  it.each([
    { name: 'unsent is a failure', reply: { kind: 'unsent' } as const, want: 'failed' },
    { name: 'no answer is no-reply', reply: { kind: 'none' } as const, want: 'no-reply' },
    { name: 'unauthorized is access lost', reply: { kind: 'unauthorized' } as const, want: 'access-lost' },
  ])('$name', async ({ reply, want }) => {
    vi.spyOn(dmTransport, 'write').mockResolvedValue(reply);
    const got = await privateCallAPI.invite(scope, 12, { client_nonce: 'n1' } as never, new AbortController().signal);
    expect(got.kind).toBe(want);
  });
});
