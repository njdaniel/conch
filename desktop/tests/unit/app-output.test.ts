import { expect, test } from 'vitest';
import { assertNoAppSecrets } from '../fixtures/app-output';

test('desktop output scan reports only labels even after an encoded delimiter', () => {
  const bearer = `conch_${'A'.repeat(43)}`;
  const code = `conch_recovery_${'B'.repeat(22)}`;
  const link = `conch_sil_${'C'.repeat(43)}`;
  expect(() => { assertNoAppSecrets(`bearer%3D${bearer}`, `code=${code}\nlink=${link}`); }).toThrow(
    /^secret leak in desktop app output: a recovery code, a sign-in or reset link secret, a bearer token$/,
  );
  expect(() => { assertNoAppSecrets(`longer identifier: ${bearer}_longer`, 'recovery request refused'); }).not.toThrow();
});
