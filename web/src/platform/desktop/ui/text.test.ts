import { describe, expect, it } from 'vitest';
import { releasesPage } from './text';

const releases = 'https://github.com/njdaniel/conch/releases';

describe('releasesPage', () => {
  it.each(['v1.2.3', 'v0.1.0-alpha.28'])('links to the release for %s', (version) => {
    expect(releasesPage(version)).toBe(`${releases}/tag/${version}`);
  });

  it.each([
    null,
    'v0.0.0-dev',
    'v1.2.3-dirty',
    'dev-01877d5d419e-dirty',
    'v0.1.0-alpha.27-1-g01877d5',
    'v0.0.0-20261206000000-01877d5d419e',
    'v01.2.3',
    'v1.2.3-alpha..28',
    'v1.2.3/../../releases',
  ])('links to the releases list for %s', (version) => {
    expect(releasesPage(version)).toBe(releases);
  });
});
