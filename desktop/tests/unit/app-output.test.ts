import { expect, test } from 'vitest';
import { assertNoAppSecrets } from '../fixtures/app-output';

test.each([
  ['conch_setup_', 'a setup token'],
  ['conch_wst_', 'a WebSocket ticket'],
  ['conch_inv_', 'an invite code'],
  ['conch_chal_', 'a pending login challenge'],
])('desktop output scan detects %s after plain and encoded delimiters', (prefix, label) => {
  const token = `${prefix}${'A'.repeat(43)}`;
  for (const delimiter of ['=', '%3D']) {
    expect(() => { assertNoAppSecrets(`value${delimiter}${token}\n`); }).toThrow(
      new Error(`secret leak in desktop app output: ${label}`),
    );
  }
  expect(() => { assertNoAppSecrets(`longer identifier: ${token}_longer`); }).not.toThrow();
});

test('desktop output scan reports only labels even after an encoded delimiter', () => {
  const bearer = `conch_${'A'.repeat(43)}`;
  const code = `conch_recovery_${'B'.repeat(22)}`;
  const link = `conch_sil_${'C'.repeat(43)}`;
  expect(() => { assertNoAppSecrets(`bearer%3D${bearer}`, `code=${code}\nlink=${link}`); }).toThrow(
    /^secret leak in desktop app output: a recovery code, a sign-in or reset link secret, a bearer token$/,
  );
  expect(() => { assertNoAppSecrets(`longer identifier: ${bearer}_longer`, 'recovery request refused'); }).not.toThrow();
});
