// How a request names a channel, and what the server says when the name is not
// that channel's any more (issues #728 and #3736). Every channel-addressed
// route takes the name, and a name can move: a channel is renamed, and another
// may take the name it had.

// How every channel-addressed route answers a name that is not a channel of
// the caller's: unknown, not theirs, or renamed since the page read the list
// (issue #728). The page then reads the list again to tell which.
export const channelNotFound = 'channel_not_found';

// The server's 409 when the name is another channel's than the id sent with it
// (pkg/schema ErrorCodeChannelMismatch, issue #3736): the channel was renamed
// and another one took its name. Nothing was done.
export const channelMismatch = 'channel_mismatch';

// channelMovedLine is the page's words for it; what was not done follows.
export const channelMovedLine = "This channel's name changed.";

// nameMovedSendLine is shown beside the composer for a message refused with it.
// The message stays as a line with Retry, which sends it under the new name.
export const nameMovedSendLine = `${channelMovedLine} Your message was not sent; press Retry to send it.`;

// channelMoved says whether a refusal means that the channel is not found
// under the name the page used for it. The page then reads its list.
export function channelMoved(code: string | undefined): boolean {
  return code === channelNotFound || code === channelMismatch;
}

// What a request that names a channel is given: the name alone, or the name
// with the id of the channel that is meant. With the id the server refuses the
// request when the name has moved to another channel (channelMismatch); an
// older server does not read the id, and answers by the name.
export interface ChannelRef {
  readonly name: string;
  readonly id: number;
}
export type ChannelTarget = string | ChannelRef;

// channelRef is the target of a request for the channel called name, with its
// id when the caller knows it.
export function channelRef(name: string, id: number | null | undefined): ChannelTarget {
  return id === null || id === undefined || id <= 0 ? name : { name, id };
}
