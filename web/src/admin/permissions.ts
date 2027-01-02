// What the administration console decides from whoami (ADR-014 design §10):
// which controls the caller is offered, the words for a permission, and the
// words for a refusal. The browser only hides or disables; the server decides
// every request again, so none of this is enforcement.
//
// Unknown permission values are tolerated: a permission a newer server
// names is shown by its name and never sent anywhere.
import type { ApiFailure } from '../api';
import { DESKTOP_UNAVAILABLE, desktopUnavailableLine } from '../appLimit';
import type { AgentManifestV1 } from '../schema/admin';
import type { KnownMemberProfile, KnownPermissionLimit, KnownPermissionPreset, MemberProfileV1, Permission, PermissionConsequencesV1, PermissionLimitV1, PermissionPeopleV1, PermissionsResponseV1, PermissionsWarning } from '../schema/permission';
import type { WhoAmIResponseV1 } from '../schema/principal';

// canDo reports whether whoami says the caller holds permission. The owner
// always does. A server that predates permissions sends none: an operator is
// then taken to hold all of them (the server answers each request itself).
export function canDo(who: Pick<WhoAmIResponseV1, 'role' | 'owner' | 'permissions'>, permission: Permission): boolean {
  if (who.role === 'operator' && who.owner === true) return true;
  if (who.permissions === undefined) return who.role === 'operator';
  return who.permissions.includes(permission);
}

// The words for each permission the page knows, as part of a sentence about
// what a person may do.
const doing: Readonly<Record<Permission, string>> = {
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
};

// permissionName is a permission's words, or the value itself when this page
// has none for it (a permission a newer server added).
export function permissionName(permission: string): string {
  return doingByName.get(permission) ?? permission;
}

const doingByName: ReadonlyMap<string, string> = new Map(Object.entries(doing));

function list(items: readonly string[]): string {
  if (items.length <= 1) return items.join('');
  return `${items.slice(0, -1).join(', ')} and ${items[items.length - 1] ?? ''}`;
}

// memberLine is the read-only line a member sees under "Your role",
// drawn from whoami.permissions: "You can create channels and make member
// links. Voice is on." Null where whoami carries no permissions (an older
// server), so the page says nothing it was not told. create_temporary_rooms
// is left out: there are no temporary rooms to start yet (issue #3414).
export function memberLine(who: WhoAmIResponseV1): string | null {
  const held = who.permissions;
  if (held === undefined) return null;
  const has = (p: Permission) => held.includes(p);
  const things: string[] = [];
  if (has('create_public_channels') && has('create_private_channels')) things.push('create channels');
  else if (has('create_public_channels')) things.push('create public channels');
  else if (has('create_private_channels')) things.push('create private channels');
  if (has('make_member_links')) things.push('make member links');
  if (has('see_member_directory')) things.push('see everyone on the server');
  if (has('share_screen')) things.push('share your screen');
  if (has('use_camera')) things.push('turn on your camera');
  // Anything this page has no word for is named, not hidden.
  for (const p of held) if (!doingByName.has(p)) things.push(p);
  const can = things.length === 0 ? 'You can read and write in the channels you are in.' : `You can ${list(things)}.`;
  return `${can} Voice is ${has('use_voice') ? 'on' : 'off'}.`;
}

// A failed call, as the console's writes and reads hand it back.
export interface Refusal {
  readonly failure: ApiFailure;
  readonly code?: string;
  readonly message?: string;
  readonly permission?: string;
}

// The lines for a refused or failed call, from the server's code and the
// permission it names (design §7.4). The server's message is other people's
// text as far as this page is concerned: it is never shown. nothing says what
// was left as it was.
//
// A read and a write have a line each (issue #3934): a write that got no
// answer may have been done, so its line never says that nothing was changed.

// lostAnswer reports whether a failed call may have been done all the same:
// no answer came, or one without the server's error document (the connection
// broke part way, or something between the two answered). A refusal the
// server did give carries its code.
export function lostAnswer(result: Refusal): boolean {
  return result.failure === 'network' || (result.failure === 'invalid' && result.code === undefined && result.permission === undefined);
}

// answeredLine is a refusal the server gave.
function answeredLine(result: Refusal, nothing: string): string {
  if (result.code === DESKTOP_UNAVAILABLE) return `${desktopUnavailableLine} ${nothing}`;
  switch (result.code) {
    case 'permission_denied':
      return result.permission === undefined
        ? `You do not hold the permission for that. ${nothing}`
        : `You need the permission to ${permissionName(result.permission)} for that. ${nothing}`;
    case 'forbidden':
      return `The server does not allow you to do that. ${nothing}`;
    case 'reauth_required':
      return `It needs your password first. ${nothing}`;
    case 'permissions_stale':
      return `The permissions changed since this page read them. ${nothing}`;
    case 'permissions_conflict':
      return `That change would break a rule of the permissions. ${nothing}`;
    case 'setup_already_chosen':
      return `What members can do was already chosen for this server. ${nothing}`;
    case 'join_policy_conflict':
      return `Those joining settings cannot stand together. ${nothing}`;
    case 'invalid_request':
      return `The server did not take that. ${nothing}`;
    case 'limit_above_ceiling':
      return `That is more than this host allows. ${nothing}`;
    default:
      return `The server refused. ${nothing}`;
  }
}

// readRefusalLine is the line for a read, or a dry run, that failed.
export function readRefusalLine(result: Refusal, nothing: string): string {
  if (result.failure === 'network') return `Cannot reach the server. ${nothing}`;
  return answeredLine(result, nothing);
}

// writeRefusalLine is the line for a request that changes something. unsure
// finishes "This page cannot tell whether …". The caller reads its facts
// again after a lost answer (lostAnswer), and sends nothing again by itself.
export function writeRefusalLine(result: Refusal, nothing: string, unsure: string): string {
  if (lostAnswer(result)) return `No answer from the server. This page cannot tell whether ${unsure}.`;
  return answeredLine(result, nothing);
}

// refusalLine is for the recovery queue alone (RecoveryRequests.tsx), whose
// second sentence claims nothing either way. Its type takes no other words.
export function refusalLine(result: Refusal, unconfirmed: `Could not confirm ${string}`): string {
  return readRefusalLine(result, unconfirmed);
}

// reasonFor is why a control is disabled when the caller lacks permission.
export function reasonFor(permission: Permission): string {
  return `Needs the permission to ${permissionName(permission)}.`;
}

// shownPermissionsWarnings are the document's warnings the console lists.
// member_links_while_invite_only is left out on a server whose setup choice
// is open, where members inviting is intended (Permissions V2 B1, design
// §4.3): the Joining panel's "Who can invite" line says it neutrally there.
export function shownPermissionsWarnings(doc: Pick<PermissionsResponseV1, 'warnings' | 'setup_choice'>): readonly PermissionsWarning[] {
  return doc.warnings.filter((w) => !(w === 'member_links_while_invite_only' && doc.setup_choice === 'open'));
}

// The words for each limit of the limits block (Permissions V2 B6) the page
// knows. A limit a newer server adds is shown by its name.
const limitWords: Readonly<Record<KnownPermissionLimit, string>> = {
  member_link_allowance: 'Open member links per person',
  member_links_per_hour: 'Member links one person makes per hour',
  channels_per_day: 'Channels one member creates per day',
  channels_per_member: 'Channels one member creates in all',
  temporary_rooms_owned_per_person: 'Temporary rooms one person owns at once',
  temporary_room_creations_per_hour: 'Temporary rooms one person makes per hour',
  temporary_rooms_at_once: 'Temporary rooms in this community at once',
  temporary_room_max_capacity: 'Largest capacity of a temporary room',
};

const limitWordsByName: ReadonlyMap<string, string> = new Map(Object.entries(limitWords));

// limitName is a limit's words, or its name when this page has none.
export function limitName(limit: string): string {
  return limitWordsByName.get(limit) ?? limit;
}

// countText is a limit's number in words: 0 is none allowed, never "no
// limit". An absent default or bound is no cap, which only the lifetime
// channel cap of a server upgraded with history can be (#3157).
function countText(n: number | undefined): string {
  if (n === undefined) {
    return 'no cap';
  }
  return n === 0 ? 'none allowed' : String(n);
}

// limitLine is one limit as the read-only block shows it: the bound in force,
// whether an owner set it or it is the default, and the host's ceiling.
// Editing is the permissions page's later work (B7a); the server decides
// every write.
export function limitLine(l: PermissionLimitV1): { readonly name: string; readonly effective: string; readonly detail: string } {
  const source = l.value === undefined ? `the default, ${countText(l.default)}` : `set on this server, ${countText(l.value)}; the default is ${countText(l.default)}`;
  const ceiling = l.ceiling === undefined ? 'the host sets no ceiling' : `the host allows at most ${String(l.ceiling)}`;
  return { name: limitName(l.limit), effective: countText(l.effective), detail: `${source}; ${ceiling}` };
}

function plural(n: number, one: string, many: string): string {
  return `${String(n)} ${n === 1 ? one : many}`;
}

// peopleText is a group of people the server counted, in words: how many,
// then the names it gave (at most 100, only people the caller may see) and
// how many more it only counted. "3 people (ann, bob and 1 more)".
export function peopleText(p: PermissionPeopleV1, one = 'person', many = 'people'): string {
  const names = p.named.map((n) => n.name);
  if (p.others > 0 && names.length > 0) names.push(`${String(p.others)} more`);
  return names.length === 0 ? plural(p.count, one, many) : `${plural(p.count, one, many)} (${list(names)})`;
}

// consequenceLines is a dry run's consequences in plain words, one line
// each, in the order the server's shape gives them (design §7 item 3). Only
// what happens is said; an empty list means the write changes nobody's
// standing beyond the cells or limits themselves. profileWords names a member
// profile in the page's words.
export function consequenceLines(c: PermissionConsequencesV1, profileWords: (profile: string) => string = (p) => p): string[] {
  const out: string[] = [];
  const links = (what: string, l: PermissionConsequencesV1['member_links_suspended']) => {
    if (l.links > 0) out.push(`Suspends ${plural(l.links, `open ${what}`, `open ${what}s`)} made by ${peopleText(l.makers)}.`);
  };
  links('member link', c.member_links_suspended);
  links('sign-in link', c.sign_in_links_suspended);
  const people = (p: PermissionPeopleV1, what: string) => {
    if (p.count > 0) out.push(`${peopleText(p)} ${what}.`);
  };
  people(c.lose_voice, c.lose_voice.count === 1 ? 'loses voice' : 'lose voice');
  people(c.lose_share, c.lose_share.count === 1 ? 'loses screen sharing' : 'lose screen sharing');
  people(c.lose_camera, c.lose_camera.count === 1 ? 'loses the camera' : 'lose the camera');
  people(c.voice_sessions_ended, c.voice_sessions_ended.count === 1 ? 'in voice now is taken out of it' : 'in voice now are taken out of it');
  people(c.shares_ended, c.shares_ended.count === 1 ? 'sharing a screen now has the share ended' : 'sharing a screen now have their shares ended');
  people(c.cameras_ended, c.cameras_ended.count === 1 ? 'with a camera on now has it turned off' : 'with a camera on now have it turned off');
  people(c.directory_narrowed, c.directory_narrowed.count === 1 ? 'no longer sees the member directory' : 'no longer see the member directory');
  if (c.agent_grants_suspended.grants > 0) {
    out.push(`Suspends ${plural(c.agent_grants_suspended.grants, 'agent grant', 'agent grants')} held by ${peopleText(c.agent_grants_suspended.agents, 'agent', 'agents')}.`);
  }
  if (c.profile !== undefined && c.profile.from !== c.profile.to) {
    const from = c.profile.from === undefined || c.profile.from === '' ? null : profileWords(c.profile.from);
    const to = c.profile.to === undefined || c.profile.to === '' ? null : profileWords(c.profile.to);
    if (to === null) out.push(from === null ? 'No member profile is stored.' : `The member profile ${from} is no longer stored.`);
    else out.push(from === null ? `The member profile becomes ${to}.` : `The member profile changes from ${from} to ${to}.`);
  }
  for (const l of c.limits) {
    if (l.old === l.new) continue;
    out.push(`${limitName(l.limit)}: from ${countText(l.old)} to ${countText(l.new)}.`);
  }
  return out;
}

// What an agent's manifest lets it do of a permission row (the Agents column,
// design §7 item 2): the agent-grantable permissions it lists, and the
// capabilities that act in a row's place (an agent creates its own channels
// where a member may, and reads the directory as its sponsor's view). Agents
// hold no cell (ADR-014 decision 1); this only reads the manifest, and the
// server decides each request.
const capabilityRows: Readonly<Record<string, readonly Permission[]>> = {
  'channels.create_owned': ['create_public_channels', 'create_private_channels'],
  'directory.read': ['see_member_directory'],
};

// agentHolds is the set of permission rows an agent's manifest reaches.
export function agentHolds(manifest: Pick<AgentManifestV1, 'permissions' | 'capabilities'>): ReadonlySet<string> {
  const held = new Set<string>(manifest.permissions ?? []);
  for (const c of manifest.capabilities ?? []) for (const p of capabilityRows[c] ?? []) held.add(p);
  return held;
}

// profileTable is the stored member profile's table (Permissions V2 B6), or
// null when the document stores none, stores custom (which has no table) or
// names a profile it sends no table for.
export function profileTable(doc: Pick<PermissionsResponseV1, 'profile' | 'profiles'>): MemberProfileV1 | null {
  if (doc.profile === undefined || doc.profile === '' || doc.profile === 'custom') return null;
  return doc.profiles?.find((p) => p.profile === doc.profile) ?? null;
}

// presetProfiles is the member profile each preset chooses (ADR-014 amendment
// D-B6-2; PermissionPreset.Profile in pkg/schema). What a profile sets is the
// document's to say.
const presetProfiles: Readonly<Record<KnownPermissionPreset, KnownMemberProfile>> = { personal: 'private', group: 'community' };
const presetProfilesByName: ReadonlyMap<string, string> = new Map(Object.entries(presetProfiles));

export function presetLimitLines(doc: Pick<PermissionsResponseV1, 'limits' | 'profiles'>, preset: string): { readonly changes: string[]; readonly refusals: string[] } {
  const profile = presetProfilesByName.get(preset);
  return profileLimitLines(doc, doc.profiles?.find((p) => p.profile === profile));
}

// profileLimitLines explains changes and ceiling refusals for limits the
// server describes. Older servers may send neither the limits nor profiles.
export function profileLimitLines(doc: Pick<PermissionsResponseV1, 'limits'>, profile: MemberProfileV1 | undefined): { readonly changes: string[]; readonly refusals: string[] } {
  const changes: string[] = [];
  const refusals: string[] = [];
  for (const set of profile?.limits ?? []) {
    const now = doc.limits?.find((l) => l.limit === set.limit);
    if (now === undefined || set.value === undefined) continue;
    const name = limitName(set.limit);
    // The server checks the ceiling even if the cap is already stored.
    if (now.ceiling !== undefined && set.value > now.ceiling) {
      refusals.push(`${name} would be set to ${String(set.value)}, but the host allows at most ${String(now.ceiling)}. Ask the host to raise the ceiling to at least ${String(set.value)} first.`);
    }
    if (now.value === set.value) continue;
    const next = countText(set.value);
    changes.push(now.effective === set.value
      ? `${name}, set to ${next} (the limit in use stays the same)`
      : `${name}, from ${countText(now.effective)} to ${next}`);
  }
  return { changes, refusals };
}

// limitDiffers reports whether a limit's stored value, as shown, departs
// from what the profile's table sets for it; false when the table does not
// name the limit.
export function limitDiffers(table: MemberProfileV1, limit: string, value: number | undefined): boolean {
  const set = table.limits.find((l) => l.limit === limit);
  if (set === undefined) return false;
  return set.clear === true ? value !== undefined : value !== set.value;
}
