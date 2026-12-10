import { defineConfig } from '@playwright/test';

export default defineConfig({
  testDir: '.',
  testMatch: '*.spec.ts',
  workers: 1,
  retries: 0,
  forbidOnly: process.env['CI'] !== undefined,
  timeout: 90_000,
  reporter: 'list',
  outputDir: '../../test-results/linux-voice-e2e',
  use: {
    // The packaged app and the test pattern are the only Wayland windows.
    browserName: 'chromium',
    headless: true,
    viewport: { width: 1920, height: 1080 },
    launchOptions: { args: [
      '--disable-features=WebRtcHideLocalIpsWithMdns',
      // Only the headless watcher publishes with a fake mic. The packaged
      // sharer reads the synthetic PCM through the real PipeWire device.
      '--use-fake-device-for-media-stream', '--use-fake-ui-for-media-stream',
    ] },
  },
});
