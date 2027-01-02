// The console's Roles and permissions section (ADR-014 design §4, §6, §8.2,
// §10.2, §10.3, issue #1019; Permissions V2 B7a, issue #3254): the
// permissions page. Its heading names the scope ("Permissions in <server>").
// Above the table: the setup choice while it is pending, or the member
// profile's badge and the profiles to choose from, the preset cards and the
// warnings (the document's, and "Members created N channels this week" from
// the permission audit view's activity). The table's rows are actions in
// plain words; its columns are Members and Operators, the cells, and Agents,
// read-only, the agents whose manifests reach the row. Under it, the limits
// block with its numbers editable.
//
// Everything here is drawn from GET /v1/permissions: the rows and their order,
// the fixed cells, the columns the caller may edit (`editable`), the presets,
// the profiles and their tables, and the limits. The page holds no copy of a
// table. Everything also keys on whoami (permissions.ts), and the server
// decides each request again; hiding or disabling is never enforcement.
//
// A write is one change of one kind, as the route takes it: the cells that
// changed, the limits that changed, a preset or a profile, with the revision
// just read. Every change is first sent as a dry run (PUT
// /v1/permissions?dry_run=1, #3250), and Save is offered only once the dry
// run's consequences for exactly that change are on the page; Save sends the
// very body the dry run was sent. A dry run that needs a recent proof asks
// for it once, and the save that follows reuses it. A stale answer reads the
// document again and says what changed, and never sends the change a second
// time by itself. Every line about a refusal is the page's own, chosen by the
// server's code and the permission it names; the server's message is never
// shown (it is only searched for the name of a permission the page already
// knows).
import { useCallback, useContext, useEffect, useId, useMemo, useRef, useState, type SyntheticEvent } from 'react';
import * as api from '../api';
import { busyButton } from '../busyButton';
import { SettingsOpen } from '../joiningSettings';
import { isOwner } from '../memberActions';
import { usePhone } from '../phone';
import type {
  IssuedByOperatorV1,
  KnownMemberProfile,
  KnownPermission,
  KnownPermissionPreset,
  MemberProfile,
  MemberProfileV1,
  Permission,
  PermissionAuditActivityV1,
  PermissionChangeV1,
  PermissionLimitChangeV1,
  PermissionLimitV1,
  PermissionPreset,
  PermissionRowV1,
  PermissionsDryRunResponseV1,
  PermissionsResponseV1,
  PermissionsWarning,
  PutPermissionsRequestV1,
} from '../schema/permission';
import type { WhoAmIResponseV1 } from '../schema/principal';
import { PreviewAgentButton } from '../preview/PreviewAgentButton';
import { ManifestReads } from './AIAdminCard';
import { agentHolds, canDo, consequenceLines, limitDiffers, limitLine, limitName, lostAnswer, presetLimitLines, profileLimitLines, profileTable, readRefusalLine, reasonFor, shownPermissionsWarnings, writeRefusalLine, type Refusal } from './permissions';
import { isRoomLimit, notYet, roomsOpenLine, temporaryRoomsDisclosure, temporaryRoomsNotYet } from './temporaryRooms';
import { WhyButton } from './WhyPanel';
import { presetChanges } from './ServerSection';
import { dateTimeOf } from '../time';

type Role = 'member' | 'operator';
const roles: readonly Role[] = ['member', 'operator'];
const roleLabels: Readonly<Record<Role, string>> = { member: 'Members', operator: 'Operators' };

// The sentences the issue and the design fix, word for word.
export const actAsMembersSentence = "can sign in as, and post as, any member who isn't an owner";
export const auditSentence = "sees every member and every private channel's name in the audit trail";
// What act_as_members does not reach (issue #2042, decisions 4 and B on
// #2013): a credential or link made for a member by someone else is refused
// on their direct messages and calls, so the member must sign in themselves;
// a password set through a link someone else made is audited and told to the
// member. It does not claim more: on a server without end-to-end encryption
// the operator can still reach messages through the database.
export const actAsMembersPrivate = 'It does not reach their direct messages or calls directly; a password set or reset through a link someone else made is recorded in the audit log and the member is told.';
export const actAsMembersNotEnded = 'Taking this away does not end credentials and hooks already issued; the answer lists them.';
export const ownersLine = 'Owners hold every permission.';
export const managersBlock = 'In their channels: add and remove members, rename, stop a share, moderate. Set per channel in Channels.';
// What Agents column says about itself (ADR-014 decision 1: an agent holds
// no cell; its manifest grants what it may do).
export const agentsLine = 'Agents hold no cell: the Agents column counts the agents whose grants reach each action, and lists them with their grants.';

interface RowInfo {
  readonly label: string;
  readonly text: string;
}

// The page's words for each permission it knows (design §4.1, shortened;
// Permissions V2 design §7 item 2: the rows are actions in plain words), in
// catalog order. A permission not here is shown by its name and is read-only.
const info: Readonly<Record<KnownPermission, RowInfo>> = {
  create_public_channels: { label: 'Create public channels', text: 'Create a public channel, and manage it.' },
  create_private_channels: { label: 'Create private channels', text: 'Create a private channel, and manage it.' },
  make_member_links: { label: 'Bring new people in', text: 'Make member links that bring people onto the server.' },
  see_member_directory: { label: 'See the member directory', text: 'See everyone on the server, not just the people in shared channels.' },
  use_voice: { label: 'Use voice', text: 'Join voice in the channels they are in.' },
  share_screen: { label: 'Share a screen', text: 'Share a screen in voice. Needs voice.' },
  manage_members: { label: 'Manage members', text: 'Create, rename, disable and remove people and agents; list and revoke their credentials and hooks; run invites and the brakes.' },
  act_as_members: { label: 'Act as members', text: `Holders ${actAsMembersSentence}. ${actAsMembersPrivate} Needs manage members.` },
  manage_channels: { label: 'Manage channels', text: 'Administer every channel, and see the names of channels they are not in.' },
  change_server_settings: { label: 'Change server settings', text: 'Change joining, open sign-up, the default link expiry and what members may do.' },
  read_audit_log: { label: 'Read the audit log', text: `Holders ${auditSentence}.` },
  use_camera: { label: 'Use a camera', text: 'Turn on a camera in voice. Needs voice.' },
  create_temporary_rooms: { label: 'Start temporary voice rooms', text: 'Start a temporary voice room from a lobby. Needs voice.' },
};

function known(permission: string): permission is KnownPermission {
  return Object.hasOwn(info, permission);
}

// labelOf is a permission's name on the page, or the value itself when the
// page has no words for it (a permission a newer server added).
export function labelOf(permission: string): string {
  return known(permission) ? info[permission].label : permission;
}

function cellOf(row: PermissionRowV1, role: Role): boolean {
  return role === 'member' ? row.member : row.operator;
}

function fixedOf(row: PermissionRowV1, role: Role): boolean {
  return (role === 'member' ? row.member_fixed : row.operator_fixed) === true;
}

const keyOf = (permission: string, role: Role) => `${permission}:${role}`;

const presetNames: Readonly<Record<KnownPermissionPreset, string>> = { personal: 'Personal server', group: 'Group server' };
const presetShort: Readonly<Record<KnownPermissionPreset, string>> = { personal: 'Personal', group: 'Group' };

function knownPreset(preset: string): preset is KnownPermissionPreset {
  return Object.hasOwn(presetNames, preset);
}

// presetLabel is a preset's words from names, or the value itself when the
// page has none for it (a preset a newer server added, issue #1051).
function presetLabel(names: Readonly<Record<KnownPermissionPreset, string>>, preset: PermissionPreset): string {
  return knownPreset(preset) ? names[preset] : preset;
}

// presetEffect gives the changes and refusals the page can see.
// Null when nothing would change, or the server does not define it.
function presetEffect(doc: PermissionsResponseV1, who: WhoAmIResponseV1, preset: PermissionPreset): { readonly on: readonly string[]; readonly off: readonly string[]; readonly limits: readonly string[]; readonly refusals: readonly string[] } | null {
  const cells = presetChanges(doc, preset);
  if (cells === null) return null;
  const { changes: limits, refusals } = presetLimitLines(doc, preset);
  if (cells.on.length + cells.off.length + limits.length === 0) return null;
  const member = doc.presets.find((p) => p.preset === preset)?.member ?? [];
  return { ...cells, limits, refusals: [...refusals, ...grantRefusals(doc, who, member, cells.on)] };
}

function grantRefusals(doc: PermissionsResponseV1, who: WhoAmIResponseV1, member: readonly Permission[], on: readonly string[]): string[] {
  const refusals: string[] = [];
  const needsOperator = new Set(doc.rows.filter((row) => !row.operator && member.includes(row.permission)).map((row) => row.permission));
  const turnOn = doc.editable.includes('operator') ? 'Turn on' : 'Ask an owner to turn on';
  for (const permission of needsOperator) refusals.push(`${turnOn} “${labelOf(permission)}” in the Operators column first.`);
  for (const permission of on) {
    if (!needsOperator.has(permission) && !canDo(who, permission)) {
      refusals.push(`You do not hold “${labelOf(permission)}” yourself, so you cannot give it to others.`);
    }
  }
  return refusals;
}

function profileRefusals(doc: PermissionsResponseV1, who: WhoAmIResponseV1, profile: MemberProfileV1): string[] {
  const on = doc.rows.filter((row) => !row.member && !row.member_fixed && profile.member.includes(row.permission)).map((row) => row.permission);
  return [...profileLimitLines(doc, profile).refusals, ...grantRefusals(doc, who, profile.member, on)];
}

function canChooseMember(doc: PermissionsResponseV1, who: WhoAmIResponseV1): boolean {
  return doc.editable.includes('member') && canDo(who, 'change_server_settings');
}

function ChoiceRefusals({ id, title, refusals }: { readonly id: string; readonly title: string; readonly refusals: readonly string[] }) {
  return (
    <div id={id}>
      <p>{title}</p>
      {refusals.map((reason) => <p key={reason}>{reason}</p>)}
    </div>
  );
}

// issuedLabel is an issued item's kind in the page's words, or the value
// itself when the page has none for it (a kind a newer server added).
function issuedLabel(kind: string): string {
  return kind === 'credential' ? 'Credential' : kind === 'hook' ? 'Hook' : kind;
}

// warningText is a document warning in the words of this section; one the
// page has no words for is shown by its name.
function warningText(warning: PermissionsWarning): string {
  switch (warning) {
    case 'open_signup_on':
      return 'Members cannot make member links, yet open sign-up is on, so the server’s address still admits anyone.';
    case 'default_channel_exposes_members':
      return 'Members cannot see the member directory, yet a default channel still shows them to each other.';
    case 'member_links_while_invite_only':
      return 'Open sign-up is off, but members can still make member links, so they can bring people in.';
    default:
      return String(warning);
  }
}

// activityLines are the permission audit view's counts as warnings (design
// §7 item 4, D-B7-6): only a count above 0 is said.
export function activityLines(activity: PermissionAuditActivityV1 | null): string[] {
  if (activity === null) return [];
  const n = activity.member_channels_created_7d;
  const rooms = activity.temporary_rooms_open ?? 0;
  return [...(n > 0 ? [`Members created ${String(n)} ${n === 1 ? 'channel' : 'channels'} this week.`] : []), ...(rooms > 0 ? [roomsOpenLine(rooms)] : [])];
}

function labels(permissions: readonly string[]): string {
  return permissions.map(labelOf).join(', ');
}

// lockedReason says why a cell cannot be changed here, or null when it can.
// `value` is the cell as shown (with an unsaved edit); `other` is true while
// a change of another kind (limits, a preset or a profile) waits.
function lockedReason(doc: PermissionsResponseV1, who: WhoAmIResponseV1, row: PermissionRowV1, role: Role, value: boolean, busy: boolean, other = false): string | null {
  if (!known(row.permission)) return 'This page has no words for this permission, so it is shown by its name and cannot be changed here.';
  if (fixedOf(row, role)) {
    if (role === 'member') return 'Fixed: members cannot hold this permission.';
    return value ? 'Fixed: operators always hold this permission.' : 'Fixed: operators never hold this permission.';
  }
  if (!canDo(who, 'change_server_settings')) return reasonFor('change_server_settings');
  if (!doc.editable.includes(role)) return role === 'operator' ? 'Only an owner changes what operators may do.' : 'You may not change this column.';
  // A grant never exceeds the granter (design §4.4): the server refuses it, so
  // the page does not offer it.
  if (!value && !canDo(who, row.permission)) return 'You do not hold this permission yourself, so you cannot give it to others.';
  if (busy) return 'Saving…';
  if (other) return otherFirst;
  return null;
}

// The route takes one kind of change at a time.
const otherFirst = 'Save or discard the other change first.';

// ruleBreak finds, in the cells as they would stand, the first rule of the
// design §4.4 they break, in the page's own words; null when none.
function ruleBreak(rows: readonly PermissionRowV1[], valueOf: (row: PermissionRowV1, role: Role) => boolean): { readonly permission: string; readonly line: string } | null {
  const byName = new Map(rows.map((row) => [row.permission, row]));
  for (const row of rows) {
    if (valueOf(row, 'member') && !valueOf(row, 'operator')) {
      return { permission: row.permission, line: `“${labelOf(row.permission)}” cannot be on for members while it is off for operators.` };
    }
  }
  const needs: readonly (readonly [Permission, Permission])[] = [
    ['share_screen', 'use_voice'],
    ['use_camera', 'use_voice'],
    ['create_temporary_rooms', 'use_voice'],
    ['act_as_members', 'manage_members'],
  ];
  for (const [dependent, base] of needs) {
    const on = byName.get(dependent);
    const under = byName.get(base);
    if (on === undefined || under === undefined) continue;
    for (const role of roles) {
      if (valueOf(on, role) && !valueOf(under, role)) {
        return { permission: dependent, line: `“${labelOf(dependent)}” needs “${labelOf(base)}” in the same column.` };
      }
    }
  }
  return null;
}

// permissionIn finds the first permission the page knows by name in the
// server's message. The message itself is never shown.
function permissionIn(message: string | undefined): Permission | null {
  if (message === undefined || !message.includes('does not enforce')) return null;
  for (const name of Object.keys(info)) if (known(name) && message.includes(name)) return name;
  return null;
}

// movedCells says, in the page's words, which cells differ between two
// versions of the document. `now` is the word for the new state: "is now"
// for what changed on the server, "would be" for a dry run's document.
export function movedCells(before: PermissionsResponseV1, after: PermissionsResponseV1, now = 'is now'): string[] {
  const was = new Map(before.rows.map((row) => [row.permission, row]));
  const said: string[] = [];
  for (const row of after.rows) {
    const old = was.get(row.permission);
    for (const role of roles) {
      if (old === undefined) {
        said.push(`${labelOf(row.permission)} for ${roleLabels[role].toLowerCase()} is new`);
      } else if (cellOf(old, role) !== cellOf(row, role)) {
        said.push(`${labelOf(row.permission)} for ${roleLabels[role].toLowerCase()} ${now} ${cellOf(row, role) ? 'on' : 'off'}`);
      }
    }
  }
  return said;
}

// An agent the Agents column counts: its name, and the permission rows its
// manifest reaches (permissions.ts agentHolds), with the words for each.
export interface AgentHolding {
  readonly id: number;
  readonly name: string;
  readonly holds: ReadonlySet<string>;
  // Whether its manifest holds an administrator grant (a non-empty
  // permissions list, as AIAdminCard tests it); null while unknown.
  readonly admin?: boolean | null;
}

// The most agent manifests the page reads at once.
export const manifestReadsAtOnce = 4;

// The agents as the section has read them: not yet, failed, or the list.
export type AgentsRead = readonly AgentHolding[] | 'reading' | 'failed';

interface MatrixProps {
  readonly doc: PermissionsResponseV1;
  readonly who: WhoAmIResponseV1;
  readonly phone: boolean;
  readonly column: Role;
  // The unsaved cells, keyed permission:role.
  readonly edits: Readonly<Record<string, boolean>>;
  readonly stale: boolean;
  readonly flagged: string | null;
  readonly busy: boolean;
  // True while a change of another kind waits (limits, a preset, a profile).
  readonly other?: boolean;
  // True on a server that has no temporary rooms yet (temporaryRooms.ts).
  readonly noRooms?: boolean;
  // The document as the dry run on the page would leave it.
  readonly after?: PermissionsResponseV1 | null;
  // The stored profile's table and its words, for the customized markers.
  readonly profile?: { readonly name: string; readonly table: MemberProfileV1 } | null;
  // The Agents column; absent, it is not drawn.
  readonly agents?: AgentsRead;
  readonly onToggle: (permission: Permission, role: Role) => void;
}

// customizedOf reports whether a member cell, as shown, differs from the
// stored profile's table (B6): a profile names every member-grantable cell.
function customizedOf(props: MatrixProps, row: PermissionRowV1, role: Role, value: boolean): boolean {
  if (role !== 'member' || props.profile == null || fixedOf(row, role) || !known(row.permission)) return false;
  return props.profile.table.member.includes(row.permission) !== value;
}

// roomsLocked is why a cell cannot be turned on while this server has no
// temporary rooms: a switch that would seem to work and do nothing. One that
// is on, as a member profile or an operator's default leaves it, can still be
// turned off, and back.
function roomsLocked(props: MatrixProps, row: PermissionRowV1, role: Role, value: boolean): string | null {
  return props.noRooms === true && row.permission === 'create_temporary_rooms' && !value && !cellOf(row, role) ? temporaryRoomsNotYet : null;
}

// reasonOf is why a cell cannot be changed now, or null when it can.
function reasonOf(props: MatrixProps, row: PermissionRowV1, role: Role): string | null {
  const value = props.edits[keyOf(row.permission, role)] ?? cellOf(row, role);
  return lockedReason(props.doc, props.who, row, role, value, props.busy, props.other === true) ?? roomsLocked(props, row, role, value);
}

// membersStartRooms reports whether the member cell of the temporary-rooms
// row is on, or is being turned on: by an unsaved edit, or by the preset or
// profile whose dry run is on the page.
function membersStartRooms(props: MatrixProps, row: PermissionRowV1): boolean {
  if (row.permission !== 'create_temporary_rooms') return false;
  return props.edits[keyOf(row.permission, 'member')] ?? props.after?.rows.find((r) => r.permission === row.permission)?.member ?? row.member;
}

// A cell: a checkbox that stays focusable when it is locked (aria-disabled,
// not disabled), so its reason is reachable on hover and on keyboard focus.
function Cell({
  id,
  row,
  role,
  props,
  label,
}: {
  readonly id: string;
  readonly row: PermissionRowV1;
  readonly role: Role;
  readonly props: MatrixProps;
  readonly label: string;
}) {
  const { edits, stale, onToggle } = props;
  const edit = edits[keyOf(row.permission, role)];
  const value = edit ?? cellOf(row, role);
  const reason = reasonOf(props, row, role);
  const reasonId = `${id}-reason`;
  const changed = edit !== undefined;
  const custom = customizedOf(props, row, role, value);
  return (
    <span className={`cell${reason === null ? '' : ' locked'}${changed ? (stale ? ' edited stale' : ' edited') : ''}`} title={reason ?? undefined}>
      <input
        id={id}
        type="checkbox"
        role={props.phone ? 'switch' : 'checkbox'}
        data-cell={keyOf(row.permission, role)}
        aria-label={label}
        aria-disabled={reason === null ? undefined : true}
        aria-describedby={reason === null ? undefined : reasonId}
        aria-invalid={props.flagged === row.permission ? true : undefined}
        checked={value}
        onChange={() => {
          if (reason === null && known(row.permission)) onToggle(row.permission, role);
        }}
      />
      {changed ? <span className="edit-mark">{stale ? ' (unsaved, may be stale)' : ' (unsaved)'}</span> : null}
      {custom && props.profile != null ? (
        <span className="custom-mark" data-custom={keyOf(row.permission, role)} title={`Differs from the ${props.profile.name} profile.`}>
          {' '}customized
        </span>
      ) : null}
      {reason === null ? null : (
        <span id={reasonId} role="tooltip" className="reason">
          {reason}
        </span>
      )}
    </span>
  );
}

// `said` is the reason the row's one cell gives beside it on a phone, so that
// the same words are not in the row twice.
function Describe({ row, props, said = null }: { readonly row: PermissionRowV1; readonly props: MatrixProps; readonly said?: string | null }) {
  return (
    <>
      <strong>{labelOf(row.permission)}</strong>
      <span className="what">{known(row.permission) ? info[row.permission].text : 'A permission this page has no words for.'}</span>
      {row.permission === 'act_as_members' ? <span className="what">{actAsMembersNotEnded}</span> : null}
      {row.permission === 'create_temporary_rooms' && props.noRooms === true && said !== temporaryRoomsNotYet ? <span className="what">{temporaryRoomsNotYet}</span> : null}
      {membersStartRooms(props, row) ? <span className="what">{temporaryRoomsDisclosure}</span> : null}
    </>
  );
}

const agentWord = (n: number) => `${String(n)} ${n === 1 ? 'agent' : 'agents'}`;

// grantsOf is what an agent's manifest reaches, in the page's words.
function grantsOf(agent: AgentHolding): string {
  return [...agent.holds].map(labelOf).join(', ');
}

// mayPreview is the rule AIAdminCard and MembersPanel hold: Preview as this
// agent needs manage_members and manage_channels, and an AI administrator is
// the owner's alone (#3252). The server decides again.
function mayPreview(who: WhoAmIResponseV1, agent: AgentHolding): boolean {
  if (!canDo(who, 'manage_members') || !canDo(who, 'manage_channels')) return false;
  return who.owner === true || agent.admin === false;
}

// AgentsCell is a row's Agents column: how many agents' grants reach the
// action, and, opened, each of them with all of its grants. Read-only.
function AgentsCell({ row, agents, who }: { readonly row: PermissionRowV1; readonly agents: AgentsRead; readonly who: WhoAmIResponseV1 }) {
  if (agents === 'reading') return <span className="hint">…</span>;
  if (agents === 'failed') return <span className="hint" title="The agents could not be read.">?</span>;
  const holding = agents.filter((a) => a.holds.has(row.permission));
  if (holding.length === 0) return <span className="hint agents-none">None</span>;
  return (
    <details className="agents-cell">
      <summary aria-label={`${labelOf(row.permission)}, Agents: ${agentWord(holding.length)}`}>{agentWord(holding.length)}</summary>
      <ul aria-label={`Agents that can ${labelOf(row.permission).toLowerCase()}`}>
        {holding.map((a) => (
          <li key={a.id}>
            <strong>{a.name}</strong>
            <span className="what">Grants: {grantsOf(a)}</span>
            {mayPreview(who, a) ? <PreviewAgentButton agent={{ id: a.id, name: a.name }} /> : null}
          </li>
        ))}
      </ul>
    </details>
  );
}

// agentsLineOf is a row's Agents column as one line, for the phone list.
function agentsLineOf(row: PermissionRowV1, agents: AgentsRead): string | null {
  if (agents === 'reading' || agents === 'failed') return null;
  const holding = agents.filter((a) => a.holds.has(row.permission));
  return holding.length === 0 ? null : `Agents: ${holding.map((a) => a.name).join(', ')}`;
}

// PermissionMatrix is the matrix: a table at desktop width, and on a phone one
// list of permissions with one switch per row for the column chosen above.
export function PermissionMatrix(props: MatrixProps) {
  const { doc, phone, column, agents, who } = props;
  const id = useId();
  if (phone) {
    return (
      <ul className="matrix-list" aria-label={`${roleLabels[column]} permissions`}>
        {doc.rows.map((row) => {
          const line = agents === undefined ? null : agentsLineOf(row, agents);
          return (
            <li key={row.permission} className={props.flagged === row.permission ? 'flagged' : undefined}>
              <label className="switch-row">
                <span className="describe">
                  <Describe row={row} props={props} said={reasonOf(props, row, column)} />
                  {line === null ? null : <span className="what agents-line">{line}</span>}
                </span>
                <Cell id={`${id}-${row.permission}`} row={row} role={column} props={props} label={`${labelOf(row.permission)}, ${roleLabels[column]}`} />
              </label>
            </li>
          );
        })}
        <li className="owners-line">{ownersLine}</li>
      </ul>
    );
  }
  return (
    <table className="matrix">
      <caption className="sr-only">Permissions by role</caption>
      <thead>
        <tr>
          <th scope="col">Action</th>
          <th scope="col">Members</th>
          <th scope="col">Operators</th>
          {agents === undefined ? null : <th scope="col" className="agents-col">Agents</th>}
        </tr>
      </thead>
      <tbody>
        {doc.rows.map((row) => (
          <tr key={row.permission} className={props.flagged === row.permission ? 'flagged' : undefined}>
            <th scope="row">
              <Describe row={row} props={props} />
            </th>
            {roles.map((role) => (
              <td key={role}>
                <Cell id={`${id}-${row.permission}-${role}`} row={row} role={role} props={props} label={`${labelOf(row.permission)}, ${roleLabels[role]}`} />
              </td>
            ))}
            {agents === undefined ? null : (
              <td className="agents">
                <AgentsCell row={row} agents={agents} who={who} />
              </td>
            )}
          </tr>
        ))}
      </tbody>
      <tfoot>
        <tr>
          <td colSpan={agents === undefined ? 3 : 4}>{ownersLine}</td>
        </tr>
      </tfoot>
    </table>
  );
}

type Line = { readonly text: string; readonly refused: boolean } | null;

// What the limits block may edit: the unsaved changes by limit, the stored
// profile's table for the customized markers, why nothing may be changed now
// (null when it may), and the three ways to change one.
export interface LimitsEditing {
  readonly edits: Readonly<Record<string, PermissionLimitChangeV1>>;
  readonly profile: { readonly name: string; readonly table: MemberProfileV1 } | null;
  readonly locked: string | null;
  readonly onSet: (limit: string, value: number) => void;
  readonly onClear: (limit: string) => void;
  readonly onUndo: (limit: string) => void;
}

// The most a value may be, whatever the ceiling (pkg/schema
// MaxPermissionLimitValue).
const maxLimitValue = 1_000_000;

// LimitRow is one limit, and with `edit` its form: a number, at most the
// ceiling as the page shows it (the server refuses more, limit_above_ceiling,
// whatever this field says), and Use the default for a stored value.
function LimitRow({ l, edit, profile, unused }: { readonly l: PermissionLimitV1; readonly edit: LimitsEditing | undefined; readonly profile: LimitsEditing['profile']; readonly unused: boolean }) {
  const id = useId();
  const [draft, setDraft] = useState('');
  const [bad, setBad] = useState(false);
  const line = limitLine(l);
  const pending = edit?.edits[l.limit];
  const shown = pending === undefined ? l.value : pending.clear === true ? undefined : pending.value;
  const custom = profile !== null && limitDiffers(profile.table, l.limit, shown);
  const mark = custom ? (
    <span className="custom-mark" title={`Differs from the ${profile.name} profile.`}>
      {' '}customized
    </span>
  ) : null;
  const read = (
    <>
      <strong>{line.name}</strong>: <span className="limit-effective">{line.effective}</span> <span className="hint">({line.detail})</span>
    </>
  );
  if (edit === undefined) {
    return (
      <li data-limit={l.limit}>
        {read}
        {mark}
        {unused ? <span className="hint"> {notYet}</span> : null}
      </li>
    );
  }
  const name = limitName(l.limit);
  function submit(event: SyntheticEvent) {
    event.preventDefault();
    if (edit === undefined || edit.locked !== null) return;
    const n = Number(draft);
    if (draft.trim() === '' || !Number.isInteger(n) || n < 0 || n > maxLimitValue) {
      setBad(true);
      return;
    }
    setBad(false);
    setDraft('');
    edit.onSet(l.limit, n);
  }
  return (
    <li data-limit={l.limit}>
      {read}
      {pending === undefined ? null : (
        <span className="edit-mark"> (unsaved: {pending.clear === true ? 'back to the default' : `set to ${String(pending.value ?? '')}`})</span>
      )}
      {mark}
      <form className="limit-form" noValidate aria-label={`Change ${name}`} onSubmit={submit}>
        <label htmlFor={`${id}-value`}>New value</label>
        <input
          id={`${id}-value`}
          type="number"
          inputMode="numeric"
          min={0}
          {...(l.ceiling === undefined ? {} : { max: l.ceiling })}
          value={draft}
          aria-invalid={bad ? true : undefined}
          aria-describedby={bad ? `${id}-bad` : undefined}
          disabled={edit.locked !== null}
          onChange={(event) => {
            setDraft(event.target.value);
            setBad(false);
          }}
        />
        <button type="submit" disabled={edit.locked !== null} title={edit.locked ?? undefined} aria-label={`Set ${name}`}>
          Set
        </button>
        {l.value === undefined || pending?.clear === true ? null : (
          <button
            type="button"
            disabled={edit.locked !== null}
            title={edit.locked ?? undefined}
            aria-label={`Use the default for ${name}`}
            onClick={() => {
              edit.onClear(l.limit);
            }}
          >
            Use the default
          </button>
        )}
        {pending === undefined ? null : (
          <button
            type="button"
            aria-label={`Undo the change to ${name}`}
            onClick={() => {
              edit.onUndo(l.limit);
            }}
          >
            Undo
          </button>
        )}
        {l.ceiling === undefined ? null : <span className="hint">At most {String(l.ceiling)}.</span>}
        {bad ? (
          <span id={`${id}-bad`} className="notice">
            Enter a whole number, 0 or more.
          </span>
        ) : null}
      </form>
    </li>
  );
}

// LimitsList is the limits block (Permissions V2 B6): each limit's bound in
// force, where it comes from and the host's ceiling, and with `edit` a form
// to set it or clear it back to its default (B7a). A server from before the
// block sends none and the list is not drawn. With `noRooms` the limits of
// temporary rooms are read-only and say why: they limit nothing yet.
export function LimitsList({ limits, edit, profile, noRooms = false, label = 'Limits' }: { readonly limits: readonly PermissionLimitV1[] | undefined; readonly edit?: LimitsEditing; readonly profile?: LimitsEditing['profile']; readonly noRooms?: boolean; readonly label?: string }) {
  if (limits === undefined || limits.length === 0) return null;
  return (
    <section className="limits-list" aria-label={label}>
      <h4>Limits</h4>
      {edit?.locked == null ? null : <p className="hint">{edit.locked}</p>}
      <ul>
        {limits.map((l) => {
          const unused = noRooms && isRoomLimit(l.limit);
          return <LimitRow key={l.limit} l={l} edit={unused ? undefined : edit} profile={profile ?? edit?.profile ?? null} unused={unused} />;
        })}
      </ul>
    </section>
  );
}

// The member profiles' words (Permissions V2 B6, ADR-014 amendment B6-B).
const profileNames: Readonly<Record<KnownMemberProfile, string>> = {
  private: 'Private',
  community: 'Community',
  workplace: 'Workplace',
  custom: 'Custom',
};
const profileHints: Readonly<Record<KnownMemberProfile, string>> = {
  private: 'friends and family: members talk and share, and only you and your operators create channels and invite',
  community: 'clubs and gaming: members create public channels and invite people',
  workplace: 'teams: members create public and private channels; admins invite',
  custom: 'the member column or the channel cap was edited after a profile was stored',
};

function knownProfile(profile: string): profile is KnownMemberProfile {
  return Object.hasOwn(profileNames, profile);
}

// profileName is a profile's words, or its name when this page has none.
export function profileName(profile: string): string {
  return knownProfile(profile) ? profileNames[profile] : profile;
}

// ProfileLabel is the stored member profile's badge (Permissions V2 B6). The
// label decides nothing; the cells below do. A server from before profiles,
// or one that has stored none yet, sends no label and nothing is drawn. A
// profile this bundle does not know is shown by its name.
export function ProfileLabel({ profile }: { readonly profile: MemberProfile | undefined }) {
  if (profile === undefined || profile === '') return null;
  const name = profileName(profile);
  const hint = knownProfile(profile) ? profileHints[profile] : null;
  return (
    <section className="member-profile" aria-label="Member profile">
      <p>
        Member profile: <strong>{name}</strong>
        {hint === null ? null : <span className="hint"> ({hint})</span>}
      </p>
    </section>
  );
}

// The change waiting to be saved, of the one kind the route takes at a time.
type Choice = { readonly preset: PermissionPreset } | { readonly profile: MemberProfile } | null;

// The dry run of the change shown: the body it was sent, by its key, and
// the server's answer.
interface Preview {
  readonly key: string;
  readonly request: PutPermissionsRequestV1;
  readonly result: PermissionsDryRunResponseV1;
}

export interface PermissionsSectionProps {
  readonly who: WhoAmIResponseV1;
  // Counts the times the server said the permissions changed.
  readonly refresh: number;
  // The people the page knows by name, for the issued_to_others list.
  readonly names?: ReadonlyMap<number, string>;
  // A request to bring a cell into view and focus (the Server section's
  // summary lines link here); n counts the requests, so each is met once.
  readonly focus?: { readonly permission: Permission; readonly n: number };
  // True on a server that has no temporary rooms yet (temporaryRooms.ts).
  readonly noRooms?: boolean;
  readonly onUnauthorized: () => void;
}

export function PermissionsSection({ who, refresh, names, focus, noRooms = false, onUnauthorized }: PermissionsSectionProps) {
  const shown = useContext(SettingsOpen);
  const manifests = useContext(ManifestReads);
  const phone = usePhone();
  const [doc, setDoc] = useState<PermissionsResponseV1 | null>(null);
  const [readLine, setReadLine] = useState<string | null>(null);
  const [edits, setEdits] = useState<Readonly<Record<string, boolean>>>({});
  const [limitEdits, setLimitEdits] = useState<Readonly<Record<string, PermissionLimitChangeV1>>>({});
  const [choice, setChoice] = useState<Choice>(null);
  const [stale, setStale] = useState(false);
  const [moved, setMoved] = useState<readonly string[] | null>(null);
  const [column, setColumn] = useState<Role>('member');
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const status = useRef<HTMLParagraphElement>(null);
  const [line, setLine] = useState<Line>(null);
  const [flagged, setFlagged] = useState<string | null>(null);
  // The list a write answered with; it stays (empty once all are revoked) until dismissed.
  const [issued, setIssued] = useState<readonly IssuedByOperatorV1[] | null>(null);
  // The dry run of the change shown, the key of one in flight, and the line
  // for one refused; `retry` counts the asks to run it again.
  const [preview, setPreview] = useState<Preview | null>(null);
  const [checking, setChecking] = useState<string | null>(null);
  const [previewLine, setPreviewLine] = useState<string | null>(null);
  const [retry, setRetry] = useState(0);
  const [serverName, setServerName] = useState<string | null>(null);
  const [activity, setActivity] = useState<PermissionAuditActivityV1 | null>(null);
  const [agents, setAgents] = useState<AgentsRead>('reading');
  const root = useRef<HTMLElement>(null);
  const choiceId = useId();
  // Counts the reads and answers started, so an answer to an earlier one is
  // dropped: the newest request wins.
  const reads = useRef(0);
  const dryRuns = useRef(0);
  const docRef = useRef<PermissionsResponseV1 | null>(null);
  const editsRef = useRef(edits);
  editsRef.current = edits;
  const limitEditsRef = useRef(limitEdits);
  limitEditsRef.current = limitEdits;
  const choiceRef = useRef(choice);
  choiceRef.current = choice;
  const whoRef = useRef(who);
  whoRef.current = who;
  const handled = useRef(0);
  // Read through refs by the reads made when the page opens, so a parent's
  // new callback, or the manifest gate's, sends none of them again.
  const unauthorized = useRef(onUnauthorized);
  unauthorized.current = onUnauthorized;
  const mayReadManifest = useRef(manifests.mayRead);
  mayReadManifest.current = manifests.mayRead;

  const canWrite = canDo(who, 'change_server_settings');
  const readsAudit = canDo(who, 'read_audit_log');
  const operator = who.role === 'operator';

  const take = useCallback((next: PermissionsResponseV1) => {
    docRef.current = next;
    setDoc(next);
  }, []);

  // After a stale answer, add to its notice once the new read is in.
  const read = useCallback((afterStale?: string) => {
    const mine = ++reads.current;
    void api.permissions().then((result) => {
      if (mine !== reads.current) return;
      if (result.ok) {
        const before = docRef.current;
        const next = result.value;
        // An edit the document now holds is no longer a change.
        const kept: Record<string, boolean> = {};
        const dropped: string[] = [];
        for (const [key, value] of Object.entries(editsRef.current)) {
          const [permission, role] = key.split(':');
          const row = next.rows.find((r) => r.permission === permission);
          if (row === undefined || (role !== 'member' && role !== 'operator') || cellOf(row, role) === value) continue;
          // A cell that is no longer the caller's to change loses its edit:
          // it could not be sent, and must not wait to be.
          if (lockedReason(next, whoRef.current, row, role, cellOf(row, role), false) !== null) {
            dropped.push(`${labelOf(row.permission)} for ${roleLabels[role].toLowerCase()} is no longer yours to change, so your edit to it was dropped`);
            continue;
          }
          kept[key] = value;
        }
        setEdits(kept);
        // So with the limits and the choice: one the document now holds is
        // no longer a change, and one for a limit it no longer has goes.
        const left: Record<string, PermissionLimitChangeV1> = {};
        for (const [limit, change] of Object.entries(limitEditsRef.current)) {
          const l = next.limits?.find((x) => x.limit === limit);
          if (l === undefined) {
            dropped.push(`${limitName(limit)} is no longer on this server, so your edit to it was dropped`);
            continue;
          }
          if (change.clear === true ? l.value === undefined : change.value === l.value) continue;
          left[limit] = change;
        }
        setLimitEdits(left);
        const was = choiceRef.current;
        let still = was;
        let droppedName: string | null = null;
        const writer = whoRef.current;
        const canChoose = canChooseMember(next, writer);
        if (was !== null && 'preset' in was) {
          const effect = presetEffect(next, writer, was.preset);
          if (!next.presets.some((p) => p.preset === was.preset) || (effect !== null && (
            effect.refusals.length > 0 || !canChoose
          ))) {
            droppedName = presetLabel(presetNames, was.preset);
            still = null;
          } else if (effect === null) {
            still = null;
          }
        } else if (was !== null) {
          const table = next.profiles?.find((p) => p.profile === was.profile);
          if (table === undefined || (next.profile !== was.profile && (!canChoose || profileRefusals(next, writer, table).length > 0))) {
            droppedName = `the ${profileName(was.profile)} profile`;
            still = null;
          } else if (next.profile === was.profile) {
            still = null;
          }
        }
        if (droppedName !== null) dropped.push(`your choice of ${droppedName} was dropped because it can no longer be applied`);
        setChoice(still);
        const pending = Object.keys(kept).length > 0 || Object.keys(left).length > 0 || still !== null;
        take(next);
        setReadLine(null);
        if (afterStale !== undefined) {
          const readAgain = pending ? 'They have been read again; check your changes and save again.' : 'They have been read again.';
          setLine({ text: `${afterStale} ${readAgain}`, refused: true });
        }
        if (before !== null && (before.revision !== next.revision || dropped.length > 0)) {
          setMoved([...(before.revision === next.revision ? [] : movedCells(before, next)), ...dropped]);
          setStale(pending);
        } else if (!pending) {
          setStale(false);
        }
      } else if (result.failure === 'unauthorized') onUnauthorized();
      else {
        if (afterStale !== undefined) setLine(null);
        setReadLine(result.failure === 'network' ? 'Cannot reach the server.' : 'Could not read the permissions.');
      }
    });
  }, [onUnauthorized, take]);

  // Read afresh each time Settings opens, and when the server says the
  // permissions changed.
  useEffect(() => {
    if (shown) read();
  }, [shown, refresh, read]);

  // The server's name, for the heading, when Settings opens.
  useEffect(() => {
    if (!shown || !operator) return;
    let current = true;
    void api.joinSettings().then((result) => {
      if (current && result.ok) setServerName(result.value.server_name);
    });
    return () => {
      current = false;
    };
  }, [shown, operator]);

  // The activity counts, once each time the page opens: every read of the
  // permission audit view is recorded in the trail. Without read_audit_log,
  // or without a recent proof, there is no count to say.
  useEffect(() => {
    if (!shown || !readsAudit) {
      setActivity(null);
      return;
    }
    let current = true;
    void api.permissionActivity().then((result) => {
      if (!current) return;
      if (result.ok) setActivity(result.value);
      else if (result.failure === 'unauthorized') unauthorized.current();
      else setActivity(null);
    });
    return () => {
      current = false;
    };
  }, [shown, readsAudit]);

  // The agents and their manifests, for the Agents column, once each time
  // the page opens, at most manifestReadsAtOnce at a time. An agent whose
  // manifest cannot be read is counted as holding nothing.
  useEffect(() => {
    if (!shown || !operator) return;
    const gone = new AbortController();
    // A call, so the check after the manifests are read is made afresh.
    const stopped = () => gone.signal.aborted;
    void api.directoryMembers().then(async (result) => {
      if (stopped()) return;
      if (!result.ok) {
        if (result.failure === 'unauthorized') unauthorized.current();
        else setAgents('failed');
        return;
      }
      const listed = result.value.members.filter((m) => m.kind === 'agent');
      const read: AgentHolding[] = listed.map((agent) => ({ id: agent.id, name: agent.name, holds: new Set<string>() }));
      let next = 0;
      const worker = async () => {
        while (next < listed.length && !stopped()) {
          const i = next++;
          const agent = listed[i];
          if (agent === undefined || !mayReadManifest.current(agent.id)) continue;
          const manifest = await api.agentManifest(agent.id);
          if (manifest.ok) read[i] = { id: agent.id, name: agent.name, holds: agentHolds(manifest.value), admin: (manifest.value.permissions ?? []).length > 0 };
        }
      };
      await Promise.all(Array.from({ length: Math.min(manifestReadsAtOnce, listed.length) }, worker));
      if (!stopped()) setAgents(read);
    });
    return () => {
      gone.abort();
    };
  }, [shown, operator]);

  // Losing the permission closes a confirmation that was open: it never sends.
  const operatorEditable = doc?.editable.includes('operator') ?? false;
  useEffect(() => {
    if (!canWrite || !operatorEditable) setConfirming(false);
  }, [canWrite, operatorEditable]);

  // A link from the Server section brings a cell into view, once.
  const focusN = focus?.n ?? 0;
  const focusWhat = focus?.permission;
  const loaded = doc !== null;
  useEffect(() => {
    if (focusN === 0 || focusN === handled.current || !loaded || focusWhat === undefined) return;
    if (phone && column !== 'member') {
      setColumn('member');
      return;
    }
    const cell = root.current?.querySelector<HTMLElement>(`[data-cell="${keyOf(focusWhat, 'member')}"]`);
    if (cell === null || cell === undefined) return;
    handled.current = focusN;
    cell.focus();
    if (typeof cell.scrollIntoView === 'function') cell.scrollIntoView({ block: 'center' });
  }, [focusN, focusWhat, loaded, phone, column]);

  const valueOf = useCallback(
    (row: PermissionRowV1, role: Role) => editsRef.current[keyOf(row.permission, role)] ?? cellOf(row, role),
    [],
  );

  // The patch: the cells that differ from the document, in its order.
  const patch = useMemo(() => {
    const out: PermissionChangeV1[] = [];
    if (doc === null) return out;
    for (const row of doc.rows) {
      if (!known(row.permission)) continue;
      for (const role of roles) {
        const edit = edits[keyOf(row.permission, role)];
        if (edit !== undefined && edit !== cellOf(row, role)) out.push({ permission: row.permission, role, granted: edit });
      }
    }
    return out;
  }, [doc, edits]);

  // The limits that changed, in the block's order.
  const limitPatch = useMemo(() => {
    const out: PermissionLimitChangeV1[] = [];
    for (const l of doc?.limits ?? []) {
      const edit = limitEdits[l.limit];
      if (edit !== undefined) out.push(edit);
    }
    return out;
  }, [doc, limitEdits]);

  // The one body this change is, against the revision read; null for none.
  const request = useMemo((): PutPermissionsRequestV1 | null => {
    if (doc === null) return null;
    if (choice !== null) return 'preset' in choice ? { revision: doc.revision, preset: choice.preset } : { revision: doc.revision, profile: choice.profile };
    if (limitPatch.length > 0) return { revision: doc.revision, limits: limitPatch };
    if (patch.length > 0) return { revision: doc.revision, changes: patch };
    return null;
  }, [doc, choice, limitPatch, patch]);
  const requestKey = request === null ? null : JSON.stringify(request);
  const requestRef = useRef(request);
  requestRef.current = request;

  const turnsOnActAs = patch.some((c) => c.permission === 'act_as_members' && c.role === 'operator' && c.granted);

  // refused is the line for a refused dry run or write, and the cell it
  // names; a stale answer reads the document again. nothing says what was
  // left as it was.
  // said is the shared line, a read's or a write's, where no cell says more.
  function refused(result: Refusal, nothing: string, sent: PutPermissionsRequestV1, said: string): { readonly text: string; readonly flagged: string | null } {
    if (result.failure !== 'network' && result.code === 'permissions_conflict' && doc !== null && sent.changes !== undefined) {
      const broken = ruleBreak(doc.rows, valueOf);
      if (broken !== null) return { text: `${broken.line} ${nothing}`, flagged: broken.permission };
      const named = permissionIn(result.message);
      if (named !== null) return { text: `This server does not enforce “${labelOf(named)}” yet, so that cell cannot be changed. ${nothing}`, flagged: named };
    }
    if (result.failure !== 'network' && result.code === 'limit_above_ceiling' && doc !== null) {
      const over = (sent.limits ?? []).find((c) => {
        const l = doc.limits?.find((x) => x.limit === c.limit);
        return c.value !== undefined && l?.ceiling !== undefined && c.value > l.ceiling;
      });
      const ceiling = doc.limits?.find((x) => x.limit === over?.limit)?.ceiling;
      if (over !== undefined && ceiling !== undefined) return { text: `“${limitName(over.limit)}” can be at most ${String(ceiling)} on this host. ${nothing}`, flagged: null };
    }
    return { text: said, flagged: null };
  }

  // Every change is sent as a dry run first, and its consequences shown;
  // Save waits for the answer to this very body. An answer to an earlier
  // body is dropped.
  useEffect(() => {
    const sent = requestRef.current;
    if (sent === null || requestKey === null || !canWrite) {
      dryRuns.current++;
      setChecking(null);
      setPreviewLine(null);
      return;
    }
    const mine = ++dryRuns.current;
    setChecking(requestKey);
    setPreviewLine(null);
    void api.dryRunPermissions(sent).then((result) => {
      if (mine !== dryRuns.current) return;
      setChecking(null);
      if (result.ok) {
        setPreview({ key: requestKey, request: sent, result: result.value });
        return;
      }
      if (result.failure === 'unauthorized') {
        onUnauthorized();
        return;
      }
      setPreview(null);
      const nothing = 'Nothing was saved.';
      if (result.code === 'permissions_stale') {
        const said = readRefusalLine(result, nothing);
        setPreviewLine(`${said} Reading them again…`);
        read(said);
        return;
      }
      const why = refused(result, nothing, sent, readRefusalLine(result, nothing));
      setFlagged(why.flagged);
      setPreviewLine(why.text);
    });
    // The body is read through requestRef: requestKey is its value.
  }, [requestKey, canWrite, retry]);

  const ready = preview !== null && requestKey !== null && preview.key === requestKey && checking === null;

  function clearPending() {
    setEdits({});
    setLimitEdits({});
    setChoice(null);
    setPreview(null);
    setPreviewLine(null);
    setStale(false);
    setConfirming(false);
    setFlagged(null);
  }

  function toggle(permission: Permission, role: Role) {
    if (doc === null || busy || !canWrite || choice !== null || limitPatch.length > 0) return;
    const row = doc.rows.find((r) => r.permission === permission);
    if (row === undefined) return;
    const key = keyOf(permission, role);
    const now = edits[key] ?? cellOf(row, role);
    // Back to what the document holds is no change at all.
    const next = Object.fromEntries(Object.entries(edits).filter(([k]) => k !== key));
    if (now === cellOf(row, role)) next[key] = !now;
    setEdits(next);
    setConfirming(false);
    setLine(null);
    setFlagged(null);
    if (Object.keys(next).length === 0) setStale(false);
  }

  function editLimit(limit: string, change: PermissionLimitChangeV1 | null) {
    if (doc === null || busy || !canWrite || choice !== null || patch.length > 0) return;
    const next = Object.fromEntries(Object.entries(limitEdits).filter(([k]) => k !== limit));
    const l = doc.limits?.find((x) => x.limit === limit);
    // Setting the value stored, or clearing none, is no change.
    if (change !== null && l !== undefined && !(change.clear === true ? l.value === undefined : change.value === l.value)) next[limit] = change;
    setLimitEdits(next);
    setLine(null);
    setFlagged(null);
  }

  function choose(next: Choice) {
    if (doc === null || busy || !canWrite || patch.length > 0 || limitPatch.length > 0) return;
    setChoice(next);
    setLine(null);
    setFlagged(null);
  }

  // After a write answered: the document and what it left.
  function answered(result: Awaited<ReturnType<typeof api.putPermissions>>, done: string, sent: PutPermissionsRequestV1) {
    setBusy(false);
    setConfirming(false);
    // Save is off after this (nothing left to save, or a new preview first), so
    // the line that says how it went takes the focus.
    if (result.ok || (result.failure !== 'network' && result.code === 'permissions_stale')) status.current?.focus();
    if (result.ok) {
      // Anything read before this answer is older than it.
      reads.current++;
      take(result.value);
      clearPending();
      setMoved(null);
      setLine({ text: done, refused: false });
      if (result.value.issued_to_others !== undefined) setIssued(result.value.issued_to_others);
      return;
    }
    if (result.failure === 'unauthorized') {
      onUnauthorized();
      return;
    }
    const nothing = 'Nothing was saved.';
    if (result.code === 'permissions_stale') {
      // Never retried blind: read again, say what changed, decide again.
      const said = writeRefusalLine(result, nothing, 'it was saved');
      setLine({ text: `${said} Reading them again…`, refused: true });
      read(said);
      return;
    }
    const why = refused(result, nothing, sent, writeRefusalLine(result, nothing, 'it was saved'));
    setFlagged(why.flagged);
    setLine({ text: why.text, refused: true });
    // No answer: what the document holds now is read, and edits it holds
    // already are no longer changes.
    if (lostAnswer(result)) read();
  }

  // doneLine is what a saved change says.
  function doneLine(sent: PutPermissionsRequestV1): string {
    if (sent.preset !== undefined) return `Applied ${presetLabel(presetNames, sent.preset)}.`;
    if (sent.profile !== undefined) return `Chose the ${profileName(sent.profile)} profile.`;
    return 'Saved.';
  }

  // save sends the body the dry run on the page was sent, and nothing else.
  function save() {
    if (doc === null || busy || !canWrite || !ready) return;
    if (turnsOnActAs && !confirming) {
      setConfirming(true);
      return;
    }
    const sent = preview.request;
    setBusy(true);
    setLine(null);
    setFlagged(null);
    void api.putPermissions(sent).then((result) => {
      answered(result, doneLine(sent), sent);
    });
  }

  const dirty = request !== null;
  const writeReason = !canWrite ? reasonFor('change_server_settings') : doc !== null && doc.editable.length === 0 ? 'You may not change any column.' : null;
  const canPreset = doc !== null && canChooseMember(doc, who);
  const table = doc === null ? null : profileTable(doc);
  const profile = table === null ? null : { name: profileName(table.profile), table };
  const heading = serverName === null || serverName === '' ? 'Permissions on this server' : `Permissions in ${serverName}`;

  if (doc === null) {
    return (
      <section ref={root} className="roles-section" aria-label="Roles and permissions">
        <h4>{heading}</h4>
        {readLine === null ? (
          <p className="hint" role="status">
            Reading the permissions…
          </p>
        ) : (
          <p role="alert" className="notice">
            {readLine}
          </p>
        )}
      </section>
    );
  }

  const warnings = [...shownPermissionsWarnings(doc).map(warningText), ...activityLines(activity)];
  const choosable = (doc.profiles ?? []).filter((p) => p.profile !== 'custom');
  const pendingProfile = choice !== null && 'profile' in choice ? choice.profile : null;
  const pendingPreset = choice !== null && 'preset' in choice ? choice.preset : null;
  const cellsPending = patch.length > 0;
  const limitsPending = limitPatch.length > 0;
  const lines = ready ? consequenceLines(preview.result.consequences, profileName) : [];
  const cellsLines = ready ? movedCells(doc, preview.result.document, 'would be') : [];
  const issuedAfter = ready ? (preview.result.document.issued_to_others?.length ?? 0) : 0;
  const limitsLocked = !canWrite ? reasonFor('change_server_settings') : busy ? 'Saving…' : cellsPending || choice !== null ? otherFirst : null;

  return (
    <section ref={root} className="roles-section" aria-label="Roles and permissions">
      <h4>{heading}</h4>
      {readLine === null ? null : (
        <p role="alert" className="notice">
          {readLine}
        </p>
      )}
      {writeReason === null ? null : (
        <div className="hint">
          {writeReason}
          {/* The caller's own denied item, and its "Why?" (issue #3255). */}
          {canWrite ? null : (
            <>
              {' '}
              <WhyButton action="change_server_settings" label="change server settings" onUnauthorized={onUnauthorized} />
            </>
          )}
        </div>
      )}

      {doc.setup_choice === 'pending' ? (
        <section className="member-profile setup-pending" aria-label="Setup choice">
          <p>
            Setup choice: <strong>not made yet</strong>
            <span className="hint"> (the owner chooses what members can do on the card at the top of the page)</span>
          </p>
        </section>
      ) : (
        <ProfileLabel profile={doc.profile} />
      )}

      {choosable.length === 0 || !canPreset ? null : (
        <div role="group" aria-label="Member profiles" className="profile-choices">
          {choosable.map((p) => {
            const here = doc.profile === p.profile;
            const picked = pendingProfile === p.profile;
            const other = cellsPending || limitsPending || pendingPreset !== null;
            const refusals = here ? [] : profileRefusals(doc, who, p);
            const blocked = refusals.length > 0;
            const reasonId = `${choiceId}-profile-${p.profile}`;
            return (
              <div key={p.profile}>
                <button
                  type="button"
                  aria-pressed={picked}
                  aria-describedby={blocked ? reasonId : undefined}
                  disabled={busy || here || other || blocked}
                  title={blocked ? undefined : here ? 'This is the stored profile.' : other ? otherFirst : undefined}
                  onClick={() => {
                    choose(picked ? null : { profile: p.profile });
                  }}
                >
                  Use {profileName(p.profile)} profile
                </button>
                {blocked ? <ChoiceRefusals id={reasonId} title="Cannot use this profile." refusals={refusals} /> : null}
              </div>
            );
          })}
        </div>
      )}

      <div className="preset-cards">
        {doc.presets.map((p) => {
          const effect = presetEffect(doc, who, p.preset);
          const here = doc.preset === p.preset;
          const picked = pendingPreset === p.preset;
          const cells = effect !== null && effect.on.length + effect.off.length > 0;
          const other = cellsPending || limitsPending || pendingProfile !== null;
          const blocked = effect !== null && effect.refusals.length > 0;
          const reasonId = `${choiceId}-preset-${p.preset}`;
          return (
            <section key={p.preset} className={`preset-card${here ? ' current' : ''}`} aria-label={`${presetLabel(presetShort, p.preset)} preset`}>
              <h5>
                {presetLabel(presetNames, p.preset)}
                {here ? <span className="current-mark"> (the members’ column matches this)</span> : null}
                {picked ? <span className="edit-mark"> (chosen, not saved)</span> : null}
              </h5>
              {cells || blocked ? null : <p className="hint">Changes nothing in the members’ column now.</p>}
              {blocked ? (
                <ChoiceRefusals id={reasonId} title={cells ? 'Cannot use this preset.' : 'This preset can’t be applied in full.'} refusals={effect.refusals} />
              ) : effect === null ? null : (
                <>
                  {effect.on.length === 0 ? null : <p>Would turn on: {labels(effect.on)}.</p>}
                  {effect.off.length === 0 ? null : <p>Would turn off: {labels(effect.off)}.</p>}
                  {effect.limits.length === 0 ? null : <p>Would change: {effect.limits.join('; ')}.</p>}
                </>
              )}
              <button
                type="button"
                aria-pressed={picked}
                aria-describedby={blocked ? reasonId : undefined}
                disabled={!canPreset || busy || other || effect === null || blocked}
                title={blocked ? undefined : other ? 'Save or discard your changes first.' : effect === null ? 'Already applied.' : undefined}
                onClick={() => {
                  choose(picked ? null : { preset: p.preset });
                }}
              >
                Use {presetLabel(presetShort, p.preset)} preset
              </button>
            </section>
          );
        })}
      </div>
      {cellsPending || limitsPending ? <p className="hint">Save or discard your changes below before using a preset.</p> : null}

      {warnings.length === 0 ? null : (
        <ul className="join-warnings" aria-label="Warnings about these permissions">
          {warnings.map((w) => (
            <li key={w}>{w}</li>
          ))}
        </ul>
      )}

      {moved === null ? null : (
        <div role="status" className="notice">
          <p>{stale ? 'The permissions changed on the server while you were editing. Your unsaved changes are kept and marked; check them, then save or discard.' : 'The permissions changed on the server.'}</p>
          {moved.length === 0 ? null : <p>Since you read them: {moved.join('; ')}.</p>}
        </div>
      )}

      {phone ? (
        <div role="group" aria-label="Column" className="segmented">
          {roles.map((role) => (
            <button
              key={role}
              type="button"
              aria-pressed={column === role}
              onClick={() => {
                setColumn(role);
              }}
            >
              {roleLabels[role]}
            </button>
          ))}
        </div>
      ) : null}

      <PermissionMatrix
        doc={doc}
        who={who}
        phone={phone}
        column={column}
        edits={edits}
        stale={stale}
        flagged={flagged}
        busy={busy}
        other={choice !== null || limitsPending}
        noRooms={noRooms}
        after={ready ? preview.result.document : null}
        profile={profile}
        {...(operator ? { agents } : {})}
        onToggle={toggle}
      />

      <p className="managers-block">{managersBlock}</p>
      {operator ? <p className="hint agents-note">{agentsLine}</p> : null}

      <LimitsList
        limits={doc.limits}
        profile={profile}
        noRooms={noRooms}
        // The forms are the writer's alone; anyone else reads the block.
        {...(canWrite ? { edit: {
          edits: limitEdits,
          profile,
          locked: limitsLocked,
          onSet: (limit, value) => {
            editLimit(limit, { limit, value });
          },
          onClear: (limit) => {
            editLimit(limit, { limit, clear: true });
          },
          onUndo: (limit) => {
            editLimit(limit, null);
          },
        } } : {})}
      />

      {dirty ? (
        <section className="consequences" aria-label="What this changes" aria-live="polite">
          <h5>What this changes</h5>
          {checking !== null ? (
            <p className="hint">Checking what this changes…</p>
          ) : previewLine !== null ? (
            <>
              <p className="notice">{previewLine}</p>
              <button
                type="button"
                onClick={() => {
                  setRetry((n) => n + 1);
                }}
              >
                Check again
              </button>
            </>
          ) : ready ? (
            <ul>
              {cellsLines.length === 0 ? null : <li>{cellsLines.join('; ')}.</li>}
              {lines.map((l) => (
                <li key={l}>{l}</li>
              ))}
              {lines.length === 0 ? <li>Nobody loses anything they have now.</li> : null}
              {issuedAfter > 0 ? <li>Operators issued {String(issuedAfter)} credentials and hooks to other people; they keep working after this change.</li> : null}
            </ul>
          ) : null}
        </section>
      ) : null}

      <div className="actions">
        <button
          type="button"
          disabled={!dirty || !canWrite || !ready}
          title={dirty && !ready ? 'Save waits until what this changes is shown.' : undefined}
          {...busyButton(busy)}
          onClick={save}
        >
          {busy ? 'Saving…' : 'Save changes'}
        </button>
        <button
          type="button"
          disabled={!dirty || busy}
          onClick={() => {
            clearPending();
            setMoved(null);
            setLine(null);
          }}
        >
          Discard changes
        </button>
        {cellsPending ? <span className="hint">{String(patch.length)} unsaved {patch.length === 1 ? 'change' : 'changes'}</span> : null}
        {limitsPending ? <span className="hint">{String(limitPatch.length)} unsaved {limitPatch.length === 1 ? 'limit' : 'limits'}</span> : null}
      </div>

      {confirming && canWrite && operatorEditable && turnsOnActAs ? (
        <div role="group" aria-label="Confirm Act as members" className="signout-confirm">
          <p>
            Operators {actAsMembersSentence}. {actAsMembersPrivate} Turn it on for operators?
          </p>
          <div className="actions">
            <button type="button" disabled={!canWrite} {...busyButton(busy)} onClick={save}>
              Turn it on for operators
            </button>
            <button
              type="button"
              disabled={busy}
              onClick={() => {
                setConfirming(false);
              }}
            >
              Cancel
            </button>
          </div>
        </div>
      ) : null}

      <p ref={status} role="status" tabIndex={-1} className={line?.refused === true ? 'notice' : 'hint'}>
        {line?.text ?? ''}
      </p>

      {issued === null ? null : (
        <IssuedList
          who={who}
          items={issued}
          {...(names === undefined ? {} : { names })}
          onDone={(gone) => {
            setIssued((now) => (now ?? []).filter((i) => !gone(i)));
          }}
          onDismiss={() => {
            setIssued(null);
          }}
          onUnauthorized={onUnauthorized}
        />
      )}
    </section>
  );
}

const when = (stamp: string) => dateTimeOf(stamp);

// IssuedList is the answer to turning act_as_members off for operators (design
// §7.5, O13): the live credentials and hooks operators issued to other people,
// which taking the permission away does not end. Each can be revoked here; a
// person's credentials can be signed out all at once.
export function IssuedList({
  who,
  items,
  names,
  title,
  intro,
  revokeAllFor,
  onDone,
  onDismiss,
  onUnauthorized,
}: {
  readonly who: WhoAmIResponseV1;
  readonly items: readonly IssuedByOperatorV1[];
  readonly names?: ReadonlyMap<number, string>;
  // For the list under one person (issue #1464): its own heading and lead-in,
  // and, for an owner, the one Revoke all for what that person issued.
  readonly title?: string;
  readonly intro?: string;
  readonly revokeAllFor?: { readonly principal: number; readonly name: string };
  readonly onDone: (gone: (item: IssuedByOperatorV1) => boolean) => void;
  readonly onDismiss: () => void;
  readonly onUnauthorized: () => void;
}) {
  const canRevoke = canDo(who, 'manage_members');
  // Revoke all is the owner's alone, as the server holds it (isOwner).
  const ownerAll = revokeAllFor !== undefined && isOwner(who);
  const [busy, setBusy] = useState<string | null>(null);
  const [line, setLine] = useState<Line>(null);
  // The question open: signing a person out everywhere, or revoking one of the
  // viewer's own. Nothing is sent before it is answered yes.
  const [asking, setAsking] = useState<{ readonly text: string; readonly yes: string; readonly go: () => void } | null>(null);
  const person = (id: number) => (id === who.id ? `${names?.get(id) ?? `person #${String(id)}`} (this is you)` : (names?.get(id) ?? `person #${String(id)}`));
  const plain = (id: number) => names?.get(id) ?? `person #${String(id)}`;

  // Losing manage_members closes the question: it never sends.
  useEffect(() => {
    if (!canRevoke) setAsking(null);
  }, [canRevoke]);

  function run(key: string, call: () => Promise<Awaited<ReturnType<typeof api.revokeIssuedHook>>>, gone: (item: IssuedByOperatorV1) => boolean, done: string) {
    if (busy !== null || !canRevoke) return;
    setBusy(key);
    setLine(null);
    void call().then((result) => {
      setBusy(null);
      if (result.ok) {
        onDone(gone);
        setLine({ text: done, refused: false });
      } else if (result.failure === 'unauthorized') onUnauthorized();
      else setLine({ text: writeRefusalLine(result, 'Nothing was revoked.', 'it was revoked'), refused: true });
    });
  }

  const credentials = items.filter((i) => i.kind === 'credential').length;
  const hooks = items.filter((i) => i.kind === 'hook').length;
  const counts = (c: number, h: number) => `${String(c)} credential${c === 1 ? '' : 's'} and ${String(h)} hook${h === 1 ? '' : 's'}`;

  // revokeAll is the owner's one confirmed call; the server answers with the
  // counts it ended, which can exceed the list (an expired credential that was
  // never revoked is ended too), and the list is cleared.
  function revokeAll() {
    if (revokeAllFor === undefined || busy !== null || !ownerAll) return;
    setBusy('revoke-all');
    setLine(null);
    void api.revokeIssued(revokeAllFor.principal).then((result) => {
      setBusy(null);
      if (result.ok) {
        onDone(() => true);
        setLine({ text: `Revoked ${String(result.value.credentials_revoked)} credentials and ${String(result.value.hooks_revoked)} hooks.`, refused: false });
      } else if (result.failure === 'unauthorized') onUnauthorized();
      else setLine({ text: writeRefusalLine(result, 'Nothing was revoked.', 'it was revoked'), refused: true });
    });
  }

  // The first credential of each person carries their one Sign out everywhere.
  const firstOf = new Set<string>();
  const leaders = new Set<string>();
  for (const item of items) {
    if (item.kind !== 'credential' || firstOf.has(String(item.principal_id))) continue;
    firstOf.add(String(item.principal_id));
    leaders.add(`${item.kind}-${String(item.id)}`);
  }

  return (
    <section className="issued-list" aria-label="Issued to others by operators">
      <h5>{title ?? 'Still working after this change'}</h5>
      <p>
        {intro ?? 'Operators issued these to other people. Taking “Act as members” away does not end them.'} {canRevoke ? '' : reasonFor('manage_members')}
      </p>
      {items.length === 0 ? <p className="hint">Nothing issued by operators is left on this list.</p> : null}
      <ul>
        {items.map((item) => {
          const key = `${item.kind}-${String(item.id)}`;
          // Revoked by its kind's route; a kind this page does not know it
          // cannot revoke here, and never sends to another kind's route.
          const revoke = item.kind === 'credential' ? () => api.revokeIssuedCredential(item.id) : item.kind === 'hook' ? () => api.revokeIssuedHook(item.id) : null;
          return (
            <li key={key}>
              <span>
                {issuedLabel(item.kind)} #{item.id} for {person(item.principal_id)}, issued by {person(item.issued_by)} on {when(item.issued_at)}
              </span>
              <span className="actions">
                {leaders.has(key) ? (
                  <button
                    type="button"
                    disabled={!canRevoke || busy !== null}
                    aria-label={`Sign out everywhere, ${plain(item.principal_id)}`}
                    onClick={() => {
                      setAsking({
                        text: `Sign ${person(item.principal_id)} out everywhere? Every credential of theirs ends, on every device${item.principal_id === who.id ? ', and you are signed out here too' : ''}.`,
                        yes: 'Yes, sign out everywhere',
                        go: () => {
                          run(`all-${String(item.principal_id)}`, () => api.signOutPrincipalEverywhere(item.principal_id), (i) => i.kind === 'credential' && i.principal_id === item.principal_id, `Signed ${plain(item.principal_id)} out everywhere.`);
                        },
                      });
                    }}
                  >
                    Sign out everywhere
                  </button>
                ) : null}
                <button
                  type="button"
                  disabled={!canRevoke || (busy !== null && busy !== key) || revoke === null}
                  {...busyButton(busy === key)}
                  title={revoke === null ? 'This page has no words for this kind, so it cannot revoke it here.' : undefined}
                  aria-label={`Revoke ${item.kind} #${String(item.id)}`}
                  onClick={() => {
                    if (revoke === null || busy !== null) return;
                    const go = () => {
                      run(key, revoke, (i) => i.kind === item.kind && i.id === item.id, `Revoked ${item.kind} #${String(item.id)}.`);
                    };
                    if (item.principal_id === who.id) {
                      setAsking({ text: `Revoke your own ${item.kind} #${String(item.id)}? It stops working at once.`, yes: 'Yes, revoke', go });
                    } else go();
                  }}
                >
                  Revoke
                </button>
              </span>
            </li>
          );
        })}
      </ul>
      {ownerAll && items.length > 0 ? (
        <button
          type="button"
          className="danger"
          disabled={busy !== null}
          onClick={() => {
            setAsking({
              text: `Revoke everything ${revokeAllFor.name} issued to other people? The ${counts(credentials, hooks)} listed here end at once, and so does any that has run out but was never revoked. This also ends what other people made while using a credential ${revokeAllFor.name} gave them, including credentials and hooks of agents. Sign-ins of their own stay. Open sign-in links and invites that ${revokeAllFor.name}, or somebody using such a credential, made close too; whoever already joined stays. Whatever was issued to an owner stays. This cannot be undone.`,
              yes: 'Yes, revoke all',
              go: revokeAll,
            });
          }}
        >
          Revoke all ({items.length})
        </button>
      ) : null}
      {asking === null || !canRevoke ? null : (
        <div role="group" aria-label="Confirm" className="signout-confirm">
          <p>{asking.text}</p>
          <div className="actions">
            <button
              type="button"
              className="danger"
              disabled={busy !== null || !canRevoke}
              onClick={() => {
                const go = asking.go;
                setAsking(null);
                go();
              }}
            >
              {asking.yes}
            </button>
            <button
              type="button"
              onClick={() => {
                setAsking(null);
              }}
            >
              Cancel
            </button>
          </div>
        </div>
      )}
      <p role="status" className={line?.refused === true ? 'notice' : 'hint'}>
        {line?.text ?? ''}
      </p>
      <button type="button" onClick={onDismiss}>
        Dismiss this list
      </button>
    </section>
  );
}
