import { describe, expect, it } from 'vitest';

import { expectNoLeakedTokens } from '../e2e/log-safety.ts';

describe('the live desktop log token check', () => {
  it('fails with the match count and line number, never the token or its line', () => {
    const secret = 'conch_FAKE_leaked_token_do_not_print';
    let failure: unknown;
    try {
      expectNoLeakedTokens(['a clean line', `helper stderr: ${secret}`, 'another clean line'], [secret]);
    } catch (error) {
      failure = error;
    }

    expect(failure).toBeInstanceOf(Error);
    const message = (failure as Error).message;
    expect(message).not.toContain(secret);
    expect(message).not.toContain('helper stderr');
    expect(message).toContain('1 captured log or console line(s)');
    expect(message).toContain('line(s) 2');
  });
});
