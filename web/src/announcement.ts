import type { ChannelV0 } from './schema/channel';
import type { WhoAmIResponseV1 } from './schema/generated';

export const announcementLine = 'Only channel managers and operators can post here.';
export const channelAnnouncementOnly = 'channel_announcement_only';

export function postingRestricted(
  channel: Pick<ChannelV0, 'posting' | 'manages'> | undefined,
  person: Pick<WhoAmIResponseV1, 'kind' | 'role'>,
  guest: boolean,
): boolean {
  return channel?.posting === 'managers' &&
    (guest || person.kind !== 'human' || (person.role !== 'operator' && channel.manages !== true));
}
