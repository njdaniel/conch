// Public conchd page outside the app router (issue #2594).
export const downloadPagePath = '/get-conch';
export const downloadChoicePath = `${downloadPagePath}?platform=all`;

// The tag grammar internal/server/download.go's downloadTag uses (that of
// scripts/desktop-version.sh). A server whose version is such a tag is a
// release build, and its download page links the release's own Android APK;
// any other version (a git describe stamp, a Go pseudo-version, v0.0.0-dev)
// gets a link to the release list instead. Keep the two in step: the cases in
// download.test.ts are download_test.go's.
const releaseTag = /^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z]+(\.[0-9A-Za-z]+)*)?$/;

// offersAndroidApk says whether this server's download page offers an Android
// APK to download (issue #2889), from what /healthz says: the page is there
// (download_page, which an older server omits) and the version is a release
// tag. Two versions fit the grammar and are not releases, and download.go
// refuses both, as does this: buildinfo.Unknown (v0.0.0-dev, nothing stamped),
// and make build's stamp of an exact tag in a dirty worktree, which ends
// "-dirty" and would read as a prerelease named dirty.
const unstampedVersion = 'v0.0.0-dev';

export function offersAndroidApk(health: { readonly version: string; readonly downloadPage: boolean } | null): boolean {
  if (health === null || !health.downloadPage) return false;
  const { version } = health;
  return version !== unstampedVersion && !version.endsWith('-dirty') && releaseTag.test(version);
}

// downloadPlatform checks for Android's browser (Chrome, or
// the PWA installed from it), and not an Android app that shows web pages in a
// WebView: a WebView's user agent carries "; wv)" (Android's documented
// marker), and a React Native WebView also puts ReactNativeWebView on the
// window. Chrome's desktop-site mode reports Linux even on Android. When a
// browser reports Linux and has a touchscreen, let the person choose.
export function downloadPlatform(userAgent: string, reactNativeWebView: boolean, maxTouchPoints: number): 'android' | 'choose' | 'desktop' {
  if (reactNativeWebView || /;\s*wv\)/.test(userAgent)) return 'desktop';
  if (/\bAndroid\b/.test(userAgent)) return 'android';
  if (maxTouchPoints > 0 && /\bLinux\b/.test(userAgent)) return 'choose';
  return 'desktop';
}

export function browserDownloadPlatform(): ReturnType<typeof downloadPlatform> {
  return downloadPlatform(navigator.userAgent, 'ReactNativeWebView' in window, navigator.maxTouchPoints);
}
