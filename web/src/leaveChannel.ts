import { lostAnswer, writeRefusalLine } from './admin/permissions';
import * as api from './api';
import { channelMismatch, channelMovedLine } from './channelTarget';

// Leave refusals use the page's own words, by the server's code; the server's
// message is never shown.
export function leaveLine(result: api.InviteRefusal, name: string): string {
  if (lostAnswer(result)) return writeRefusalLine(result, '', `you left #${name}`);
  switch (result.code) {
    case 'channel_last_member':
      return 'You are the last member of this private channel. Add someone else before you leave.';
    case api.channelNotFound:
      return 'That channel is gone, or you can no longer see it.';
    case channelMismatch:
      return `${channelMovedLine} You have not left it. Try again.`;
    default:
      return 'The server could not take you out of the channel. Try again.';
  }
}
