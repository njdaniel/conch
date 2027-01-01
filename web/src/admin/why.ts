// The page's own words for who can, and why (Permissions V2 B7a, issue #3255;
// docs/design/permissions-v2/03-design.md §7 items 5 and 8, D-B7-2): the
// actions that can be asked about, the links of the chain the server answers
// with (GET /v1/permissions/why), and the refusals of that route by code. The
// server decides the answer; nothing here decides anything.
//
// Both vocabularies are client-tolerant: an action or a link kind this bundle
// has no words for is shown by its name, and a link's own sentence (detail)
// is shown under it as text.
import type { KnownPermissionWhyAction, KnownPermissionWhyLinkKind, PermissionWhyAction, PermissionWhyLinkV1 } from '../schema/generated';
import { readRefusalLine, type Refusal } from './permissions';

// The actions, in the server's order, with the words that finish "Can X …?".
// There is no DM or call action, by construction (ADR-017 D3, D10).
const actionWords: Readonly<Record<KnownPermissionWhyAction, string>> = {
  create_public_channels: 'create public channels',
  create_private_channels: 'create private channels',
  make_member_links: 'make member links',
  see_member_directory: 'see everyone on the server',
  use_voice: 'use voice',
  share_screen: 'share their screen',
  manage_members: 'manage members',
  act_as_members: 'act as members',
  manage_channels: 'manage channels',
  change_server_settings: 'change server settings',
  read_audit_log: 'read the audit log',
  use_camera: 'use a camera',
  create_temporary_rooms: 'start temporary voice rooms',
  read: 'read messages',
  post: 'post',
  join_voice: 'join voice',
  talk: 'talk in voice',
  share_screen_in: 'share their screen in voice',
  use_camera_in: 'use a camera in voice',
  manage_channel: 'manage the channel',
  decide_approvals: 'decide approvals',
};

// The channel acts: the actions that need a channel.
const channelActs: ReadonlySet<string> = new Set<KnownPermissionWhyAction>(['read', 'post', 'join_voice', 'talk', 'share_screen_in', 'use_camera_in', 'manage_channel', 'decide_approvals']);

export const whyActions: readonly KnownPermissionWhyAction[] = Object.keys(actionWords) as KnownPermissionWhyAction[];
export const serverActions: readonly KnownPermissionWhyAction[] = whyActions.filter((a) => !channelActs.has(a));
export const channelActions: readonly KnownPermissionWhyAction[] = whyActions.filter((a) => channelActs.has(a));

const actionByName: ReadonlyMap<string, string> = new Map(Object.entries(actionWords));

// actionName is an action's words, or its name when this page has none.
export function actionName(action: PermissionWhyAction): string {
  return actionByName.get(action) ?? action;
}

// ownActionName is an action's words about the caller: "share your screen".
export function ownActionName(action: PermissionWhyAction): string {
  return actionName(action).replace(/\btheir\b/, 'your');
}

export function isChannelAct(action: PermissionWhyAction): boolean {
  return channelActs.has(action);
}

// The actions that hold back on a person's voice brake; make_member_links is
// the one on their invite brake.
const voiceFamily: ReadonlySet<string> = new Set(['use_voice', 'share_screen', 'use_camera', 'join_voice', 'talk', 'share_screen_in', 'use_camera_in']);

// The label of each link kind, as the line starts: "Role: …".
const kindLabels: Readonly<Record<KnownPermissionWhyLinkKind, string>> = {
  role_cell: 'Role',
  owner: 'Owner',
  brake: 'Brake',
  channel_membership: 'Membership',
  posting_rule: 'Posting rule',
  manager_standing: 'Channel manager',
  room_owner_standing: 'Room owner',
  manifest_grant: 'Manifest',
  sponsor_ceiling: 'Sponsor',
  suspended_grant: 'Suspended grant',
};

const labelByKind: ReadonlyMap<string, string> = new Map(Object.entries(kindLabels));

// linkLabel is a link kind's label, or its name when this page has none.
export function linkLabel(kind: string): string {
  return labelByKind.get(kind) ?? kind;
}

// Who the chain is about, as the words name them.
export interface WhySubject {
  // True when the caller asked about themselves: "you" rather than "they".
  readonly self: boolean;
  // True for an agent: "it".
  readonly agent: boolean;
}

// linkWords is one link in the page's own words, by kind and by whether it
// holds; null for a kind this page has no words for, which is then shown by
// its name and the server's sentence.
export function linkWords(link: Pick<PermissionWhyLinkV1, 'kind' | 'holds'>, action: PermissionWhyAction, who: WhySubject): string | null {
  const they = who.self ? 'you' : who.agent ? 'it' : 'they';
  const their = who.self ? 'your' : who.agent ? 'its' : 'their';
  const are = who.self || !who.agent ? 'are' : 'is';
  const arent = who.self || !who.agent ? "aren't" : "isn't";
  const does = who.self || !who.agent ? "don't" : "doesn't";
  const them = who.self ? 'you' : who.agent ? 'it' : 'them';
  // The verb's -s for an agent ("it holds"), none for you or them.
  const s = who.self || !who.agent ? '' : 's';
  const h = link.holds;
  switch (link.kind) {
    case 'role_cell':
      return h ? `${their} role allows this` : `${their} role doesn't allow this`;
    case 'owner':
      return h ? `${they} ${are} an owner, who holds every permission` : `${they} ${arent} an owner`;
    case 'brake':
      if (h) return 'no brake is on';
      return action === 'make_member_links' ? `${their} invite permission was turned off` : voiceFamily.has(action) ? `${their} voice permission was turned off` : 'a brake is on';
    case 'channel_membership':
      return h ? `${they} ${are} a member of this channel` : `${they} ${arent} a member of this channel`;
    case 'posting_rule':
      return h ? `the channel's posting rule lets ${them} post` : `the channel's posting rule doesn't let ${them} post, or it is archived`;
    case 'manager_standing':
      return h ? `${they} manage${s} this channel` : `${they} ${does} manage this channel`;
    case 'room_owner_standing':
      return h ? `${they} own${s} this temporary room` : `${they} ${does} own this temporary room`;
    case 'manifest_grant':
      return h ? `${their} manifest grants this` : `${their} manifest doesn't grant this`;
    case 'sponsor_ceiling':
      return h ? `${their} sponsor may sponsor ${them} now` : `${their} sponsor can't sponsor ${them} now, so ${they} hold${s} nothing`;
    case 'suspended_grant':
      return h ? `${their} sponsor's limits don't suspend this grant` : `${their} sponsor's limits suspend this grant`;
    default:
      return null;
  }
}

// whyRefusal is the page's own line for a refused ask, by code; the server's
// message is never shown.
export function whyRefusal(result: Refusal): string {
  if (result.failure !== 'network') {
    switch (result.code) {
      case 'principal_not_found':
        return 'That person or agent is gone, or you can no longer see them.';
      case 'channel_not_found':
        return 'That channel is gone, or you can no longer see it.';
      case 'forbidden':
        return 'The server does not let you ask about them: only an owner asks about an owner or an AI administrator.';
      default:
        break;
    }
  }
  return readRefusalLine(result, '').trim();
}

// hiddenChannel is how a channel the caller can't see is named.
export const hiddenChannel = "a channel you can't see";

// channelLabel names a channel by its id from the channels the caller knows,
// or as one they can't see.
export function channelLabel(id: number, known: ReadonlyMap<number, string>): string {
  const name = known.get(id);
  return name === undefined ? hiddenChannel : `#${name}`;
}
