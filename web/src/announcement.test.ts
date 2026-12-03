import { expect, it } from 'vitest';
import { announcementLine, channelAnnouncementOnly, postingRestricted } from './announcement';
import { uploadRefusalLine } from './fileSize';
import type { ChannelPosting } from './schema/channel';

it.each<readonly [ChannelPosting | undefined, 'member' | 'operator', boolean, boolean, boolean]>([
  [undefined, 'member', false, false, false],
  ['everyone', 'member', false, false, false],
  ['managers', 'member', false, false, true],
  ['managers', 'member', true, false, false],
  ['managers', 'operator', false, false, false],
  ['managers', 'member', false, true, true],
])('evaluates %s for role %s, channel manager %s, guest %s', (posting, role, manages, guest, restricted) => {
  const channel = posting === undefined ? { manages } : { posting, manages };
  expect(postingRestricted(channel, { kind: 'human', role }, guest)).toBe(restricted);
});

it('uses the announcement explanation for a refused upload', () => {
  expect(uploadRefusalLine('file.png', channelAnnouncementOnly, 'server words')).toBe(announcementLine);
});
