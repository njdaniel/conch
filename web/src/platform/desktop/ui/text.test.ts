import { describe, expect, it } from 'vitest';
import { noticeLine, railInitial, railName, serverReleaseLabel, upgradeLine, upgradeStatusLine } from './text';

// Issue #3033: a revocation the server did not confirm, like one it was not
// told of, says the sign-in may still be live and how to end it there; it is
// not only what a sign-out did.
describe('the revocation notices', () => {
  it.each(['revocation-unconfirmed', 'revocation-unsent'] as const)('%s says what to do', (notice) => {
    const line = noticeLine(notice, 'a.example');
    expect(line).toMatch(/may still be active there/);
    expect(line).toMatch(/Settings → Your sign-ins/);
    expect(line).toMatch(/End this sign-in/);
    expect(line).not.toMatch(/^Signed out/);
  });
});

// Issue #2905: the unsupported server's row names a release only when main
// found it; the address is main's, never built here.
describe('serverReleaseLabel', () => {
  it('leads with the release main found for the server', () => {
    expect(serverReleaseLabel('v0.1.0-alpha.32')).toBe('Get Conch v0.1.0-alpha.32 for this server');
  });

  it('offers the releases list otherwise', () => {
    expect(serverReleaseLabel(null)).toBe('Get the app release that matches this server');
  });
});

describe('the upgrade lines', () => {
  it('names the newest and, beside it, the server’s match', () => {
    expect(upgradeLine('v0.1.0-alpha.33', null)).toBe('Conch v0.1.0-alpha.33 is available.');
    expect(upgradeLine('v0.1.0-alpha.33', 'v0.1.0-alpha.33')).toBe('Conch v0.1.0-alpha.33 is available. It matches your server.');
    expect(upgradeLine('v0.1.0-alpha.33', 'v0.1.0-alpha.32')).toBe('Conch v0.1.0-alpha.33 is available. Conch v0.1.0-alpha.32 matches your server.');
    // A stable app whose server runs a pre-release: only the match.
    expect(upgradeLine(null, 'v1.1.0-rc.1')).toBe('Conch v1.1.0-rc.1 matches your server.');
  });

  it('never says up to date when the check failed', () => {
    expect(upgradeStatusLine({ status: 'unknown' })).not.toMatch(/newest|up to date/i);
    expect(upgradeStatusLine({ status: 'current' })).toBe('This is the newest release.');
    expect(upgradeStatusLine({ status: 'off' })).toBe('');
  });
});

// Issue #2725: the server rail's names and squares.
describe('the server rail', () => {
  it('names an entry by its label and account, or says it is not signed in', () => {
    expect(railName({ label: 'home', account: 'ada' })).toBe('home — ada');
    expect(railName({ label: 'home', account: null })).toBe('home — not signed in');
  });

  it.each([
    ['chat.example.org', 'C'],
    ['  élan', 'É'],
    ['🐚 shells', '🐚'],
    ['', '?'],
  ])('draws %j as %j', (label, initial) => {
    expect(railInitial(label)).toBe(initial);
  });
});
