import { expect, it } from 'vitest';
import { downloadCapturePlan } from './download';

it('names the plain macOS browser sign-in screenshot for the state it shows', () => {
  const origin = 'http://127.0.0.1:1234';
  const appUrl = `${origin}/app/`;
  const signInFiles = downloadCapturePlan({ origin, appUrl }).flatMap(({ shots }) => shots.filter((shot) => shot.url === appUrl));
  expect(signInFiles.map(({ file }) => file)).toEqual(['signin-desktop.png', 'signin-mac-browser.png', 'signin-phone.png']);
});
