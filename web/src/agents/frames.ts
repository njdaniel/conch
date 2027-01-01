import { messageRemovedV1, messageRemovedV1Schema, type MessageRemovedV1 } from '../schema/message';
// What the events socket sends: one pkg/schema document per text frame, told
// apart by its schema field. Each is checked with its validator before the
// page looks at it; a frame of a schema this client does not know is skipped
// (a newer server may send more), and so is one that does not validate.
import { activitySchema, agentActivityV1, type AgentActivityV1 } from '../schema/activity';
import { channelDocSchema, channelDocV1, channelMembersSchema, channelMembersV1, type ChannelDocV1, type ChannelMembersV1 } from '../schema/channel';
import { interventionSchema, interventionV1, type InterventionV1 } from '../schema/intervention';
import { messageEditedV1, messageEditedV1Schema, messageV2, type MessageEditedV1, type MessageV2 } from '../schema/message';
import { blocksChangedV1, blocksChangedV1Schema, channelsChangedV1, channelsChangedV1Schema, directoryChangedV1, directoryChangedV1Schema, messageV2Schema, permissionsChangedV1, permissionsChangedV1Schema, readStateV1, readStateV1Schema, type ReadStateV1 } from '../schema/generated';
import { typingV1, typingV1Schema, type TypingV1 } from '../schema/generated';
import { channelNoticeV1, channelNoticeV1Schema, type ChannelNoticeV1 } from '../schema/generated';
import { runSchema, runV1, type RunV1 } from '../schema/run';
import { sessionRosterSchema, sessionRosterV1, type SessionRosterV1 } from '../schema/session';
import { fromServer } from '../schema/validate';

export type EventFrame =
  | { readonly kind: 'roster'; readonly roster: SessionRosterV1 }
  | { readonly kind: 'members'; readonly members: ChannelMembersV1 }
  | { readonly kind: 'run'; readonly run: RunV1 }
  | { readonly kind: 'activity'; readonly entry: AgentActivityV1 }
  | { readonly kind: 'intervention'; readonly intervention: InterventionV1 }
  // The channel as it now is, sent when it is renamed (issue #728) or its topic or settings change.
  | { readonly kind: 'channel'; readonly channel: ChannelDocV1 }
  | { readonly kind: 'readState'; readonly state: ReadStateV1 }
  | { readonly kind: 'message'; readonly message: MessageV2 }
  // A message edited (issue #845): never a new one, so it never notifies.
  | { readonly kind: 'messageRemoved'; readonly message: MessageV2 }
  | { readonly kind: 'messageEdited'; readonly message: MessageV2 }
  // A notice the server wrote into the channel's timeline (issue #3189):
  // never a message, so it never notifies or counts as unread.
  | { readonly kind: 'channelNotice'; readonly notice: ChannelNoticeV1 }
  // The person's own channels may have changed (issue #1027): no content, only
  // a hint to read the list again.
  | { readonly kind: 'channelsChanged' }
  // The person's own permissions may have changed (ADR-014 design §8.6): no
  // content, only a hint to read whoami (and the document) again.
  | { readonly kind: 'permissionsChanged' }
  // The community's directory answer may have changed (issue #993, design
  // §13.6): no content, only a hint to read the directory again and replace.
  | { readonly kind: 'directoryChanged' }
  // The person's own block list may have changed (issue #1832): no content,
  // only a hint to read GET /v1/blocks again and replace.
  | { readonly kind: 'blocksChanged' }
  // Someone is writing a message this person could read, or has stopped
  // (issue #1829). Nothing is kept of it, here or on the server.
  | { readonly kind: 'typing'; readonly typing: TypingV1 };

export function parseEventFrame(data: unknown): EventFrame | null {
  if (typeof data !== 'string') return null;
  let doc: unknown;
  try {
    doc = JSON.parse(data);
  } catch {
    return null;
  }
  if (typeof doc !== 'object' || doc === null) return null;
  switch ((doc as { schema?: unknown }).schema) {
    case sessionRosterSchema:
      return fromServer(sessionRosterV1)(doc).length === 0 ? { kind: 'roster', roster: doc as SessionRosterV1 } : null;
    case channelMembersSchema:
      return fromServer(channelMembersV1)(doc).length === 0 ? { kind: 'members', members: doc as ChannelMembersV1 } : null;
    case runSchema:
      return fromServer(runV1)(doc).length === 0 ? { kind: 'run', run: doc as RunV1 } : null;
    case activitySchema:
      return fromServer(agentActivityV1)(doc).length === 0 ? { kind: 'activity', entry: doc as AgentActivityV1 } : null;
    case interventionSchema:
      return fromServer(interventionV1)(doc).length === 0 ? { kind: 'intervention', intervention: doc as InterventionV1 } : null;
    case channelDocSchema:
      return fromServer(channelDocV1)(doc).length === 0 ? { kind: 'channel', channel: doc as ChannelDocV1 } : null;
    case readStateV1Schema:
      return fromServer(readStateV1)(doc).length === 0 ? { kind: 'readState', state: doc as ReadStateV1 } : null;
    case messageV2Schema:
      return fromServer(messageV2)(doc).length === 0 ? { kind: 'message', message: doc as MessageV2 } : null;
    case messageRemovedV1Schema:
      return fromServer(messageRemovedV1)(doc).length === 0 ? { kind: 'messageRemoved', message: (doc as MessageRemovedV1).message } : null;
    case messageEditedV1Schema:
      return fromServer(messageEditedV1)(doc).length === 0 ? { kind: 'messageEdited', message: (doc as MessageEditedV1).message } : null;
    case channelNoticeV1Schema:
      return fromServer(channelNoticeV1)(doc).length === 0 ? { kind: 'channelNotice', notice: doc as ChannelNoticeV1 } : null;
    case channelsChangedV1Schema:
      // The frame has no content, and a field a newer server adds is ignored:
      // only the document's own schema is checked.
      return channelsChangedV1({ schema: channelsChangedV1Schema }).length === 0 ? { kind: 'channelsChanged' } : null;
    case permissionsChangedV1Schema:
      return permissionsChangedV1({ schema: permissionsChangedV1Schema }).length === 0 ? { kind: 'permissionsChanged' } : null;
    case directoryChangedV1Schema:
      return directoryChangedV1({ schema: directoryChangedV1Schema }).length === 0 ? { kind: 'directoryChanged' } : null;
    case blocksChangedV1Schema:
      return blocksChangedV1({ schema: blocksChangedV1Schema }).length === 0 ? { kind: 'blocksChanged' } : null;
    case typingV1Schema:
      return fromServer(typingV1)(doc).length === 0 ? { kind: 'typing', typing: doc as TypingV1 } : null;
    default:
      return null;
  }
}
