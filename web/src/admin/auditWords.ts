// The words of the permission audit view (Permissions V2 B7a-7, issue #3256;
// docs/design/permissions-v2/03-design.md §7 item 7): a category's name and
// help, and each row in words: who did it (an agent with "agent of" its
// sponsor), what they did, to what, and when.
//
// The server owns which actions a category holds (GET /v1/audit/permissions,
// issue #3253); this module only says them. An action or a category this page
// has no words for, which a newer server may send, is shown by its name, and
// a reference it cannot read ("principal:7" for someone the page does not
// know) is shown by its number. The detail is the server's record, shown as
// it came, as text.
import { PERMISSION_AUDIT_AGENTS_HELP, type AuditEventV1, type KnownPermissionAuditCategory, type PermissionAuditCategory } from '../schema/generated';

export interface CategoryWords {
  readonly value: KnownPermissionAuditCategory;
  readonly label: string;
  readonly help: string;
}

// The categories, in the order the picker offers them. All comes first: it is
// what the view opens on.
export const auditCategories: readonly CategoryWords[] = [
  { value: 'all', label: 'Everything', help: 'Every change to who may do what on this server, newest first.' },
  {
    value: 'permissions',
    label: 'Permissions',
    help: 'Changes to the roles and permissions: cells, presets and limits, how the server began, the member profile, and role changes.',
  },
  { value: 'brakes', label: 'Per-person switches', help: 'An operator turning one person’s invites, voice or direct messages off or on.' },
  {
    value: 'member_links',
    label: 'Links made by members',
    help: 'Invite links members made, closed, suspended or resumed, and requests for invite links. Links operators and owners make are not here.',
  },
  // The agents category's help is the server's (schema.PermissionAuditAgentsHelp).
  // The bound on an agent's voice and video rows is added here once agents
  // may use them (Permissions V2 B4).
  { value: 'agents', label: 'Agents', help: PERMISSION_AUDIT_AGENTS_HELP },
  {
    value: 'operator_standing',
    label: 'Operator standing',
    help: 'An operator joining a private channel, or taking over its management, because they are an operator.',
  },
  { value: 'temporary_rooms', label: 'Temporary rooms', help: 'Changes to temporary rooms and their settings.' },
];

// categoryLabel is a category's name, or the value itself for one this page
// does not know.
export function categoryLabel(category: PermissionAuditCategory): string {
  return auditCategories.find((c) => c.value === category)?.label ?? category;
}

// What each action this page knows did, as the start of a sentence.
const actionWords: Readonly<Record<string, string>> = {
  // The permissions document.
  permissions_changed: 'Changed the permissions',
  permissions_initialized: 'Set up the permissions',
  setup_chosen: 'Chose how the server starts',
  permissions_frozen: 'Kept the permissions of an existing server',
  profile_chosen: 'Chose the member profile',
  principal_role_changed: 'Changed a role',
  // The per-person switches.
  invite_permission_changed: 'Changed whether someone may invite',
  voice_permission_changed: 'Changed whether someone may use voice',
  dm_permission_changed: 'Changed whether someone may send direct messages',
  // Agents.
  manifest_created: 'Set an agent’s access',
  manifest_replaced: 'Changed an agent’s access',
  agent_scope_requested: 'Asked to widen an agent’s access',
  agent_scope_applied: 'Widened an agent’s access',
  agent_scope_voided: 'Voided a request to widen an agent’s access',
  agent_scope_channel_set: 'Named the channel that decides agent access',
  agent_sponsor_set: 'Set an agent’s sponsor',
  agent_sponsor_reassigned: 'Moved an agent to a new sponsor',
  agent_sponsors_backfilled: 'Gave existing agents their sponsors',
  agent_paused_sponsor_lost: 'Paused an agent whose sponsor left',
  agent_grant_suspended: 'Suspended an agent’s grant',
  agent_grant_restored: 'Restored an agent’s grant',
  agent_access_revoked: 'Took away an agent’s access',
  admin_grant_changed: 'Changed an AI administrator’s rights',
  ai_admin_created: 'Made an AI administrator',
  ai_admin_revoked: 'Removed an AI administrator',
  // Links made by members, and link requests.
  link_requested: 'Asked for an invite link',
  link_request_claimed: 'Got a requested invite link',
  link_request_channel_set: 'Named the channel that decides link requests',
  invite_created: 'Made an invite link',
  invite_closed: 'Closed an invite link',
  invite_suspended: 'Suspended an invite link',
  invite_resumed: 'Resumed an invite link',
  // Operator standing.
  channel_joined_by_operator_standing: 'Joined a private channel as an operator',
  channel_manages_granted_by_operator_standing: 'Took over managing a private channel as an operator',
  // Temporary rooms. Each temporary_room_ action of pkg/schema has its words
  // here: a test reads its fixtures and names one that has none.
  temporary_room_settings_changed: 'Changed the temporary room settings',
  temporary_room_created: 'Started a temporary room',
  temporary_room_owner_changed: 'Passed a temporary room on, or left it without an owner',
  temporary_room_access_changed: 'Changed who may come into a temporary room',
  temporary_room_closed: 'Closed a temporary room',
  temporary_room_purged: 'Deleted the messages of a closed temporary room',
  temporary_room_read: 'Read the messages of a closed temporary room',
};

// actionLine is what a row's actor did, or the action's own name when this
// page has no words for it.
export function actionLine(action: string): string {
  return actionWords[action] ?? action;
}

// knowsAction reports whether the page has words for an action.
export function knowsAction(action: string): boolean {
  return Object.hasOwn(actionWords, action);
}

// The names the page has, to say a reference in words.
export interface AuditNames {
  readonly principals: ReadonlyMap<number, string>;
  readonly channels: ReadonlyMap<number, string>;
}

// referenceOf splits "kind:id" into its parts; null for anything else.
function referenceOf(value: string): { readonly kind: string; readonly id: number } | null {
  const match = /^([a-z_]+):(\d+)$/.exec(value);
  if (match === null) return null;
  const id = Number(match[2]);
  return Number.isSafeInteger(id) ? { kind: match[1] ?? '', id } : null;
}

// personWords is a principal reference in words: the name the page knows,
// else the number.
function personWords(id: number, names: AuditNames): string {
  return names.principals.get(id) ?? `person #${String(id)}`;
}

// whoWords says an actor or a subject: a person or agent by name, a channel by
// name, an invite link or an approval by number, the server, or the value as
// it came.
export function whoWords(value: string, names: AuditNames): string {
  if (value === 'server') return 'the server';
  if (value === 'system') return 'Conch itself';
  const ref = referenceOf(value);
  if (ref === null) return value;
  switch (ref.kind) {
    case 'principal':
      return personWords(ref.id, names);
    case 'channel': {
      const name = names.channels.get(ref.id);
      return name === undefined ? `channel #${String(ref.id)}` : `#${name}`;
    }
    case 'invite':
      return `invite link #${String(ref.id)}`;
    case 'approval':
      return `approval #${String(ref.id)}`;
    default:
      return value;
  }
}

// actorWords is who did it: an agent's row says whose agent it is (the
// sponsor the server recorded with the row).
export function actorWords(event: Pick<AuditEventV1, 'actor' | 'sponsor'>, names: AuditNames): string {
  const actor = whoWords(event.actor, names);
  if (event.sponsor === undefined || event.sponsor === '') return actor;
  return `${actor}, agent of ${whoWords(event.sponsor, names)}`;
}

// subjectWords is what the row was done to, or null when there is nothing to
// say beyond the action (the subject is the actor themself, or empty).
export function subjectWords(event: Pick<AuditEventV1, 'actor' | 'subject'>, names: AuditNames): string | null {
  if (event.subject === '' || event.subject === event.actor) return null;
  return whoWords(event.subject, names);
}
