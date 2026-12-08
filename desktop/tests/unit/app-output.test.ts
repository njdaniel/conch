import { expect, test } from 'vitest';
import { assertNoAppSecrets } from '../fixtures/app-output';

test.each([
  ['conch_recovery_', 'a recovery code', 22],
  ['conch_sil_', 'a sign-in or reset link secret', 43],
  ['conch_', 'a bearer token', 43],
  ['conch_setup_', 'a setup token', 43],
  ['conch_wst_', 'a WebSocket ticket', 43],
  ['conch_inv_', 'an invite code', 43],
  ['conch_chal_', 'a pending login challenge', 43],
] as const)('desktop output scan detects %s in surrounding text', (prefix, label, length) => {
  const token = `${prefix}${'A'.repeat(length)}`;
  const cases = [
    ['hyphen', `value=${token}-`],
    ['underscore', `value=${token}_foo`],
    ['alphanumeric', `value=${token}abc`],
    ['whitespace', `value=${token}\n`],
    ['punctuation', `value=${token}.`],
    ['end of text', `value=${token}`],
    ['encoded delimiter', `value%3D${token}\n`],
    ['adjacent text on both ends', `before${token}after`],
  ] as const;
  for (const [name, text] of cases) {
    expect(() => { assertNoAppSecrets(text); }, name).toThrow(new Error(`secret leak in desktop app output: ${label}`));
  }
  // B has nonzero unused bits at the token's final position.
  expect(() => { assertNoAppSecrets(`value=${prefix}${'B'.repeat(length)}_longer`); }, 'longer identifier').not.toThrow();
});

test('desktop output scan reports only labels even after an encoded delimiter', () => {
  const bearer = `conch_${'A'.repeat(43)}`;
  const code = `conch_recovery_${'B'.repeat(21)}Q`;
  const link = `conch_sil_${'C'.repeat(42)}8`;
  expect(() => { assertNoAppSecrets(`bearer%3D${bearer}`, `code=${code}\nlink=${link}`); }).toThrow(
    /^secret leak in desktop app output: a recovery code, a sign-in or reset link secret, a bearer token$/,
  );
  expect(() => { assertNoAppSecrets('recovery request refused'); }).not.toThrow();
});
