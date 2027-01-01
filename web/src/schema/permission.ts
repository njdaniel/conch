// The wire types of pkg/schema/permission.go (ADR-014), generated into
// generated.ts: the permission catalog, the document GET and PUT
// /v1/permissions carry (the limits block too, Permissions V2 B6), and the
// live signal that it changed, and the stored member profile (Permissions V2
// B6). Member links
// (invites v2) are here too, since the console lists them. The permission
// vocabularies are client-tolerant (issue #1051): each type is any string,
// and Known… is the values this bundle has words for.
export {
  inviteV2,
  listInvitesResponseV2,
  inviteJoinersResponseV1,
  permission,
  permissionsResponseV1,
  permissionsSetupRequestV1,
  putPermissionsRequestV1,
  type InviteJoinerV1,
  type IssuedByOperatorV1,
  type InviteJoinersResponseV1,
  type InviteV2,
  type KnownPermission,
  type KnownPermissionLimit,
  type KnownPermissionPreset,
  type ListInvitesResponseV2,
  type Permission,
  type PermissionChangeV1,
  type PermissionLimit,
  type PermissionLimitV1,
  type PermissionPreset,
  type PermissionPresetV1,
  type PermissionRowV1,
  type PermissionsResponseV1,
  type PermissionsSetupRequestV1,
  type PermissionsWarning,
  type PutPermissionsRequestV1,
  type KnownSetupChoice,
  type SetupChoice,
  type KnownMemberProfile,
  type MemberProfile,
  type MemberProfileV1,
  // The dry runs of the permission writes (Permissions V2 B7a, #3250) and
  // the permission audit view's activity counts (#3253).
  permissionsDryRunResponseV1,
  principalBrakeDryRunResponseV1,
  permissionAuditPageV1,
  type PermissionsDryRunResponseV1,
  type PrincipalBrakeDryRunResponseV1,
  type PermissionConsequencesV1,
  type PermissionPeopleV1,
  type PermissionLimitChangeV1,
  type PermissionAuditActivityV1,
  type PermissionAuditPageV1,
  // The temporary-room settings (Permissions V2 B7b, #3258).
  temporaryRoomSettingsV1,
  MIN_TEMPORARY_ROOM_GRACE_SECONDS,
  MAX_TEMPORARY_ROOM_GRACE_SECONDS,
  type TemporaryRoomSettingsV1,
  type PutTemporaryRoomSettingsRequestV1,
} from './generated';
