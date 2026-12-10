import { devices, type BrowserContextOptions } from '@playwright/test';
import { downloadPagePath } from '../../src/download';
import type { World } from '../world';

// The desktop app opens the download link in the OS browser.
const screens: readonly (readonly [string, BrowserContextOptions])[] = [
  ['desktop', { viewport: { width: 1440, height: 900 }, userAgent: 'Mozilla/5.0 (Windows NT 10.0; Win64; x64)' }],
  ['mac-browser', { viewport: { width: 1215, height: 900 }, userAgent: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)', colorScheme: 'dark' }],
  ['phone', { ...devices['iPhone 13'], viewport: { width: 390, height: 844 } }],
];

export function downloadCapturePlan(world: Pick<World, 'origin' | 'appUrl'>) {
  return screens.map(([person, options]) => ({
    person,
    options,
    shots: [
      { state: 'signin', file: `signin-${person}.png`, url: world.appUrl, heading: 'Conch', note: 'Signed-out browser with Get the app.' },
      { state: 'get-conch', file: `get-conch-${person}.png`, url: world.origin + downloadPagePath, heading: 'Get Conch', note: 'Public downloads ordered for this device.' },
    ],
  }));
}
