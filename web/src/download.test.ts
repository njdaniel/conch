import { describe, expect, it } from 'vitest';
import { downloadChoicePath, downloadPagePath, downloadPlatform, offersAndroidApk } from './download';

const chrome = 'Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36';
const webView = 'Mozilla/5.0 (Linux; Android 14; Pixel 8 Build/AP1A.240305.019; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/131.0.0.0 Mobile Safari/537.36';
const desktop = 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36';
const iphone = 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1';

describe('the download page', () => {
  it('is the server page outside the app', () => {
    expect(downloadPagePath).toBe('/get-conch');
    expect(downloadChoicePath).toBe('/get-conch?platform=all');
  });

  // internal/server/download_test.go's TestDownloadLinksMatchServerRelease:
  // the versions whose page links an APK, and those whose page does not.
  it.each([
    ['v0.1.0-alpha.28', true],
    ['v1.2.3', true],
    ['', false],
    ['dev-01877d5d419e-dirty', false],
    ['v0.0.0-dev', false],
    ['v1.2.3-dirty', false],
    ['v0.1.0-alpha.27-1-g01877d5', false],
    ['v0.0.0-20261206000000-01877d5d419e', false],
  ])('offers an Android APK for version %j: %s', (version, offered) => {
    expect(offersAndroidApk({ version, downloadPage: true })).toBe(offered);
  });

  it('offers no APK from a server without the page, or one not heard from', () => {
    expect(offersAndroidApk({ version: 'v1.2.3', downloadPage: false })).toBe(false);
    expect(offersAndroidApk(null)).toBe(false);
  });

  it.each([
    ['Android Chrome', chrome, false, 5, 'android'],
    ['an Android tablet', chrome.replace(' Mobile Safari', ' Safari'), false, 5, 'android'],
    ['Android desktop-site mode', desktop, false, 5, 'choose'],
    ['an Android WebView', webView, false, 5, 'desktop'],
    ['a React Native WebView', chrome, true, 5, 'desktop'],
    ['a desktop browser', desktop, false, 0, 'desktop'],
    ['a Windows touchscreen', desktop.replace('X11; Linux x86_64', 'Windows NT 10.0; Win64; x64'), false, 5, 'desktop'],
    ['an iPhone', iphone, false, 5, 'desktop'],
  ] as const)('selects downloads for %s', (_what, userAgent, reactNative, touchPoints, want) => {
    expect(downloadPlatform(userAgent, reactNative, touchPoints)).toBe(want);
  });
});
