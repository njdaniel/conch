import { defineConfig } from 'vitest/config';

// Unit tests need no Electron runtime, no display and no network: Electron is
// mocked where a module imports it.
const quarantine = (process.env['CONCH_QUARANTINE_DESKTOP_VITEST'] ?? '').split('\n').filter((id) => id !== '');

export default defineConfig({
  test: {
    environment: 'node',
    include: ['tests/unit/**/*.test.ts'],
    ...(quarantine.length === 0 ? {} : { setupFiles: ['./tests/testQuarantine.ts'], provide: { quarantine } }),
  },
});
