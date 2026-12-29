// The Android app banner (issue #2889): Android's browser and its installed
// PWA are offered this server's Android app, a link to /get-conch, until the
// banner is dismissed. Never in the desktop app, an Android WebView or a
// desktop browser, and never on a development server.
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { useContext, useEffect, type ReactNode } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { androidAppDismissalKey } from './AndroidAppBanner';
import { windowOf } from './fakewindow';
import { Lobby } from './Lobby';
import { VoicePhase } from './phone';
import { platform } from './platform';
import { DesktopOS } from './platform/os';
import { initialChannels } from './state/channels';

const name = 'Get the Conch Android app';
const dismissName = 'Dismiss Android app banner';
const androidChrome = 'Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36';
const androidWebView = 'Mozilla/5.0 (Linux; Android 14; Pixel 8 Build/AP1A.240305.019; wv) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/131.0.0.0 Mobile Safari/537.36';
const desktopChrome = 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36';

function tree(voice: ReactNode = null, os: string | null = null) {
  return (
    <DesktopOS.Provider value={os}><Lobby
      origin="http://127.0.0.1:8080"
      name="ada"
      me={2}
      channels={initialChannels}
      unread={new Map()}
      connection="connected"
      conversation={<p>conversation</p>}
      panel={<p>Nobody</p>}
      voice={voice}
      invites={null}
      onOpen={() => undefined}
      onRetry={() => undefined}
      onSignOut={() => undefined}
      onSignOutEverywhere={() => undefined}
      signOutProblem={null}
    /></DesktopOS.Provider>
  );
}

// The server's /healthz, with a release version and its download page unless
// told otherwise.
function serve(health: { readonly version?: string; readonly download_page?: boolean } = {}) {
  const body = { status: 'ok', db: 'ok', voice: 'ok', version: 'v0.1.0-alpha.28', download_page: true, ...health };
  vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(Response.json(body))));
}

function userAgent(agent: string) {
  vi.spyOn(navigator, 'userAgent', 'get').mockReturnValue(agent);
}

// Lets the health answer arrive.
async function settle() {
  await act(async () => {});
}

beforeEach(() => {
  serve();
});
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  window.localStorage.clear();
});

describe('the Android app banner', () => {
  it('offers the Android app in an Android Chrome tab, linking to the server’s download page', async () => {
    userAgent(androidChrome);
    render(tree());
    const banner = await screen.findByRole('region', { name });
    expect(banner.getAttribute('aria-labelledby')).toBe('android-app-banner-line');
    expect(banner.nextElementSibling).toBe(screen.getByRole('banner'));
    const download = within(banner).getByRole('link', { name: 'Download app' });
    expect(download.getAttribute('href')).toBe('/get-conch');
    expect(download.getAttribute('target')).toBe('_blank');
    expect(download.getAttribute('rel')).toBe('noopener noreferrer');
    const dismiss = within(banner).getByRole('button', { name: dismissName });
    expect(dismiss.getAttribute('type')).toBe('button');
    expect(dismiss.tabIndex).toBe(0);
    // The desktop app is not offered to Android.
    expect(screen.queryByRole('region', { name: 'Get the desktop app' })).toBeNull();
  });

  // The banner does not read the display mode: a tab and the installed PWA
  // (standalone) are the same page. On a phone both draw the phone layout.
  it('offers the Android app in the phone layout', async () => {
    userAgent(androidChrome);
    windowOf(true);
    const { container } = render(tree());
    expect(container.querySelector('.lobby.phone')).not.toBeNull();
    expect(await screen.findByRole('region', { name })).toBeDefined();
  });

  it('is not shown on a desktop browser', async () => {
    userAgent(desktopChrome);
    render(tree());
    await settle();
    expect(screen.queryByRole('region', { name })).toBeNull();
  });

  it('offers a choice on a touchscreen in desktop-site mode, including after dismissal', async () => {
    userAgent(desktopChrome);
    vi.stubGlobal('navigator', Object.create(navigator, { maxTouchPoints: { value: 5 } }));
    render(tree());
    const choice = await screen.findByRole('region', { name: 'Get Conch for Android or desktop' });
    expect(within(choice).getByRole('link', { name: 'Choose an app' }).getAttribute('href')).toBe('/get-conch?platform=all');
    expect(screen.queryByRole('region', { name: 'Get the desktop app' })).toBeNull();
    fireEvent.click(within(choice).getByRole('button', { name: 'Dismiss app banner' }));
    expect(choice.isConnected).toBe(false);
    fireEvent.click(screen.getByRole('button', { name: /^Settings/ }));
    const panel = within(screen.getByRole('dialog', { name: 'Settings' }));
    expect(panel.getByRole('link', { name: 'Get the apps' }).getAttribute('href')).toBe('/get-conch?platform=all');
    expect(panel.queryByRole('link', { name: 'Get the desktop app' })).toBeNull();
  });

  it('is not shown in an Android app’s WebView', async () => {
    userAgent(androidWebView);
    render(tree());
    await settle();
    expect(screen.queryByRole('region', { name })).toBeNull();
  });

  it('is not shown in the desktop app', async () => {
    userAgent(androidChrome);
    vi.spyOn(platform, 'name', 'get').mockReturnValue('desktop');
    render(tree(null, 'linux'));
    await settle();
    expect(screen.queryByRole('region', { name })).toBeNull();
  });

  it.each([
    ['a development build', { version: 'v0.0.0-dev' }],
    // The grammar alone would take this as a prerelease named dirty.
    ['a dirty build', { version: 'v1.2.3-dirty' }],
    ['a build past a tag', { version: 'v0.1.0-alpha.27-1-g01877d5' }],
    ['a server with no download page', { download_page: false }],
  ])('is not shown when the server offers no APK: %s', async (_what, health) => {
    userAgent(androidChrome);
    serve(health);
    render(tree());
    await settle();
    expect(screen.queryByRole('region', { name })).toBeNull();
  });

  it('is not shown when the server cannot be reached', async () => {
    userAgent(androidChrome);
    vi.stubGlobal('fetch', vi.fn(() => Promise.reject(new TypeError('Failed to fetch'))));
    render(tree());
    await settle();
    expect(screen.queryByRole('region', { name })).toBeNull();
  });

  it('goes while in voice and comes back after', async () => {
    function Voice({ live }: { readonly live: boolean }) {
      const reportPhase = useContext(VoicePhase);
      useEffect(() => {
        reportPhase(live ? 'connected' : 'idle');
      }, [live, reportPhase]);
      return null;
    }
    userAgent(androidChrome);
    const { rerender } = render(tree(<Voice live={false} />));
    expect(await screen.findByRole('region', { name })).toBeDefined();
    rerender(tree(<Voice live />));
    expect(screen.queryByRole('region', { name })).toBeNull();
    rerender(tree(<Voice live={false} />));
    expect(screen.getByRole('region', { name })).toBeDefined();
  });

  it('is dismissed for good: gone at once, after a remount, and kept per origin', async () => {
    userAgent(androidChrome);
    const { unmount } = render(tree());
    const banner = await screen.findByRole('region', { name });
    const dismiss = within(banner).getByRole('button', { name: dismissName });
    dismiss.focus();
    fireEvent.click(dismiss);
    expect(banner.isConnected).toBe(false);
    expect(document.activeElement).toBe(screen.getByRole('button', { name: /^Settings/ }));
    expect(window.localStorage.getItem(androidAppDismissalKey)).toBe('dismissed');
    unmount();

    render(tree());
    await settle();
    expect(screen.queryByRole('region', { name })).toBeNull();
    expect(screen.queryByRole('link', { name: 'Download app' })).toBeNull();
  });

  it('keeps Get the apps in Settings after the banner is dismissed', async () => {
    userAgent(androidChrome);
    window.localStorage.setItem(androidAppDismissalKey, 'dismissed');
    render(tree());
    await settle();
    expect(screen.queryByRole('region', { name })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: /^Settings/ }));
    const panel = within(screen.getByRole('dialog', { name: 'Settings' }));
    expect((await panel.findByRole('link', { name: 'Get the apps' })).getAttribute('href')).toBe('/get-conch');
    expect(panel.queryByRole('link', { name: 'Get the desktop app' })).toBeNull();
  });
});
