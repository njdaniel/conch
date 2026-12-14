// The Android app banner (issue #2889): in Android's browser, and in the PWA
// installed from it, a band over the top bar offers this server's Android
// app, until it is dismissed. It names the server's own download page, which
// gives the APK of the release the server runs; a server that is not a
// release build has no APK to give, and gets no banner (offersAndroidApk).
// Not in the desktop app, not in an Android app's WebView, not on a desktop
// browser. Settings keeps its Get the apps link whatever this does.
import { useState } from 'react';
import type { ServerHealth } from './api';
import { androidBrowser, downloadPagePath, offersAndroidApk } from './download';
import { platform } from './platform';

// Per browser and server (the page's origin), like the desktop app banner's.
export const androidAppDismissalKey = 'conch.web.android-app-banner.v1';

// The banner's line, which also names its region.
export const androidAppBannerName = 'Get the Conch Android app';

// inAndroidBrowser reads this page's user agent: see androidBrowser.
function inAndroidBrowser(): boolean {
  return platform.name === 'browser' && androidBrowser(navigator.userAgent, 'ReactNativeWebView' in window);
}

// useAndroidAppBanner says whether the banner is wanted before the server has
// answered (so a caller can leave room for other bands), and whether to draw
// it now, with the dismissal.
export function useAndroidAppBanner(health: ServerHealth | null): {
  readonly android: boolean;
  readonly show: boolean;
  readonly dismiss: () => void;
} {
  const [android] = useState(inAndroidBrowser);
  const [dismissed, setDismissed] = useState(
    () => android && platform.credentials.readPreference(androidAppDismissalKey) === 'dismissed',
  );
  return {
    android,
    show: android && !dismissed && offersAndroidApk(health),
    dismiss: () => {
      setDismissed(true);
      platform.credentials.writePreference(androidAppDismissalKey, 'dismissed');
    },
  };
}

// AndroidAppBanner draws the band. onDismiss is called after the banner has
// been dismissed; the caller moves focus that was on the dismiss button.
export function AndroidAppBanner({ onDismiss }: { readonly onDismiss: (hadFocus: boolean) => void }) {
  return (
    <section aria-labelledby="android-app-banner-line" className="android-app-banner">
      <p id="android-app-banner-line">{androidAppBannerName}</p>
      <a className="android-app-download" href={downloadPagePath} target="_blank" rel="noopener noreferrer">Download app</a>
      <button type="button" className="quiet" aria-label="Dismiss Android app banner" onClick={(event) => {
        onDismiss(document.activeElement === event.currentTarget);
      }}>×</button>
    </section>
  );
}
