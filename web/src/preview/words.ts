// The page's own words in Preview as member (issue #1517). The server's
// refusals are shown by code elsewhere; these are the fixed lines of the
// placeholders and the controls.
import { canDo } from '../admin/permissions';
import type { Capability, ChannelPermission, KnownSuspendedGrantReason, SuspendedGrantReason } from '../schema/generated';
import type { WhoAmIResponseV1 } from '../schema/principal';
import { timeOf } from '../time';

export const messagesPlaceholder = 'Messages are not shown in preview. Open the channel as yourself to read it.';
export const readOnlyLine = 'Read-only preview: nothing can be sent, changed or joined from here.';
export const voicePreviewNote = 'Voice is a permission preview only. Nothing joins, and your microphone is not used.';

export const loadedLine = (at: number): string => `· read at ${timeOf(new Date(at).toISOString())}`;

export interface ControlLine {
  readonly label: string;
  readonly available: boolean;
  // One line of why, for a control that is not available, or what it allows.
  readonly reason: string;
}

// controlLines is what the previewed person holds, in the words of the
// controls they would see. Every answer is canDo on the target, the helper
// the page uses for itself; this file holds no table of permissions.
export function controlLines(who: WhoAmIResponseV1): readonly ControlLine[] {
  const people = who.role === 'operator' ? 'Operators' : 'Members';
  const channels = canDo(who, 'create_public_channels') || canDo(who, 'create_private_channels');
  const links = canDo(who, 'make_member_links') && who.may_invite !== false;
  const voice = canDo(who, 'use_voice') && who.voice_allowed !== false;
  return [
    {
      label: 'Create channel',
      available: channels,
      reason: channels ? `${who.name} can create channels.` : `${people} can't create channels on this server.`,
    },
    {
      label: 'Member links',
      available: links,
      reason: links ? `${who.name} can make member links.` : who.may_invite === false && canDo(who, 'make_member_links') ? `Member links are off for ${who.name}.` : `${people} can't make member links on this server.`,
    },
    {
      label: 'Voice',
      available: voice,
      reason: voice ? `${who.name} could join voice here.` : canDo(who, 'use_voice') ? `Voice is off for ${who.name}.` : `Voice is off for ${people.toLowerCase()}.`,
    },
    {
      label: 'Share screen',
      available: voice && canDo(who, 'share_screen'),
      reason: voice && canDo(who, 'share_screen') ? `${who.name} could share their screen.` : `${people} can't share their screen.`,
    },
    {
      label: 'Camera',
      available: voice && canDo(who, 'use_camera'),
      reason: voice && canDo(who, 'use_camera') ? `${who.name} could turn a camera on.` : `${people} can't use a camera.`,
    },
    {
      label: 'See everyone on the server',
      available: canDo(who, 'see_member_directory'),
      reason: canDo(who, 'see_member_directory') ? `${who.name} sees every member.` : `${who.name} sees the people they share a channel with.`,
    },
    {
      label: 'Manage members',
      available: canDo(who, 'manage_members'),
      reason: canDo(who, 'manage_members') ? `${who.name} manages members.` : `${who.name} does not manage members.`,
    },
    {
      label: 'Manage channels',
      available: canDo(who, 'manage_channels'),
      reason: canDo(who, 'manage_channels') ? `${who.name} manages channels.` : `${who.name} does not manage channels.`,
    },
  ];
}

// The words of an agent's preview (issue #3255, 03-design.md §5.6, D-B7-5):
// what its manifest grants, and why a grant is suspended. A value this bundle
// has no words for is shown by its name.
const capabilityWords: Readonly<Record<Capability, string>> = {
  'messages.read': 'read messages',
  'messages.post': 'post messages',
  'approvals.request': 'request approvals',
  'approvals.await': 'wait for approvals',
  'approvals.check': 'check approvals',
  'sessions.manage': 'report its sessions',
  'runs.manage': 'report its runs',
  'admin.act': 'act as an administrator',
  'files.upload': 'upload files',
  'channels.create_owned': 'create channels of its own',
  'channels.join_public': 'join public channels',
  'directory.read': 'read the member directory',
  'voice.join': 'use voice',
};

const channelPermissionWords: Readonly<Record<ChannelPermission, string>> = {
  read: 'read',
  post: 'post',
  post_net: 'post to nets',
  whisper: 'whisper',
  whisper_agent: 'whisper to agents',
  attach: 'attach files',
  voice_listen: 'listen in voice',
  voice_talk: 'talk in voice',
};

const suspendedWords: Readonly<Record<KnownSuspendedGrantReason, string>> = {
  sponsor_lacks_permission: "its sponsor doesn't hold this",
  sponsor_not_member: "its sponsor isn't a member of that channel",
  sponsor_membership_by_operator_standing: 'its sponsor is in that channel only as an operator',
  sponsor_lacks_use_voice: "its sponsor can't use voice",
  sponsor_lacks_use_camera: "its sponsor can't use a camera",
  sponsor_lacks_share_screen: "its sponsor can't share a screen",
};

const byName = (table: Readonly<Record<string, string>>) => new Map(Object.entries(table));
const capabilityByName = byName(capabilityWords);
const channelPermissionByName = byName(channelPermissionWords);
const suspendedByName = byName(suspendedWords);

export const capabilityName = (c: string): string => capabilityByName.get(c) ?? c;
export const channelPermissionName = (p: string): string => channelPermissionByName.get(p) ?? p;
export const suspendedReason = (r: SuspendedGrantReason): string => suspendedByName.get(r) ?? r;
