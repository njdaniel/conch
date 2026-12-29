package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// The permissions document (issue #1013, ADR-014,
// docs/design/admin-roles.md §4, §5, §7.1 and §9): each permission of the
// catalog (schema.Permissions) has a member cell and an operator cell, kept
// in role_permissions. An absent row reads as the catalog default
// (schema.Permission.Default), and a fixed cell (schema.Permission.Fixed) is
// decided here in code, never read from a row. Owners hold every permission
// and have no column; agents hold none.
//
// permittedTx is the one store question "does this principal hold this
// permission now"; every write a permission gates asks it again inside its
// own IMMEDIATE transaction (design §7.1). The document is read per call,
// with no cache.

// permissionsMigration is the number of the migration that adds
// role_permissions (issue #1013, design §9).
const permissionsMigration = 39

// The server_settings keys of the permissions document.
const (
	// settingPermissionsRevision is the document's revision: 1 until the
	// first change, and one more on every write that changes a cell or a
	// limit (limits.go). An absent row reads 1.
	settingPermissionsRevision = "permissions_revision"
	// settingHideMembers is community-model §13.1's hide_members switch,
	// which ADR-014 replaces with the member cell of see_member_directory.
	// The permissions migration maps it where one exists and nothing reads
	// it after (design §9).
	settingHideMembers = "hide_members"
)

// Audit actions of the permissions document (design §8.5). Subject is
// always "server".
const (
	// AuditPermissionsChanged records a write that changed at least one
	// cell or limit: actor the caller, detail revision=<n>, then
	// profile=<name> when the write chose a member profile (and
	// preset=<name> when it was asked for by a preset; profiles.go), then
	// each changed cell as <role>.<permission>=<old>-><new>, and each
	// changed limit as limit.<name>=<old>-><new> (a number, "default" where
	// none is stored, or "unreadable"; limits.go), then
	// profile=<old>->custom when an edit ended the stored profile, all
	// joined by ";".
	AuditPermissionsChanged = "permissions_changed"
	// AuditPermissionsInitialized is written once, by the permissions
	// migration: actor "system", detail revision=1;source=defaults, or
	// revision=1;hide_members=<v>->member.see_member_directory=<!v> where
	// a hide_members setting was mapped.
	AuditPermissionsInitialized = "permissions_initialized"
)

// Errors of PutPermissions. Each refusal is returned as a *PermissionError
// wrapping one of these, so errors.Is matches the sentinel and errors.As
// gives the permission it names.
var (
	// ErrPermissionsInvalid: the request is malformed on its own (it fails
	// schema.PutPermissionsRequestV1.Validate), or names an unknown
	// permission or role, or a fixed cell. HTTP 400 invalid_request.
	ErrPermissionsInvalid = errors.New("store: invalid permissions change")
	// ErrPermissionsStale: the request's revision is not the document's
	// current one. HTTP 409 permissions_stale.
	ErrPermissionsStale = errors.New("store: permissions revision is stale")
	// ErrPermissionsConflict: the document the write would leave breaks
	// precedence (a member cell on while the operator cell is off) or a
	// dependency (schema.Permission.Requires) in a column. HTTP 409
	// permissions_conflict, naming the permission.
	ErrPermissionsConflict = errors.New("store: permissions conflict")
	// ErrPermissionsOwnerRequired: a writer who is not an owner sent a change
	// to the operator column. HTTP 403 forbidden, "owner required".
	ErrPermissionsOwnerRequired = errors.New("store: owner required to change the operator column")
	// ErrPermissionDenied: the writer lacks a permission the write needs:
	// change_server_settings to write the document at all, or, to turn a
	// member cell on, that permission itself (design §4.4.4). HTTP 403
	// permission_denied, naming the permission.
	ErrPermissionDenied = errors.New("store: permission denied")
)

// PermissionError is a refusal of PutPermissions. Err is one of the
// sentinels above; Permission and Role name the cell it concerns, when it
// concerns one. Reason is a plain sentence for the refusal's message; it
// never holds a token or a secret.
type PermissionError struct {
	Err        error
	Permission schema.Permission
	Role       schema.PermissionRole
	Reason     string
}

func (e *PermissionError) Error() string {
	if e.Reason == "" {
		return e.Err.Error()
	}
	return e.Err.Error() + ": " + e.Reason
}

func (e *PermissionError) Unwrap() error { return e.Err }

// permissionCell names one cell of the document.
type permissionCell struct {
	role schema.PermissionRole
	perm schema.Permission
}

// permissionColumns are the document's two columns, in the order the audit
// detail and every walk over the cells use.
var permissionColumns = [...]schema.PermissionRole{schema.PermissionRoleMember, schema.PermissionRoleOperator}

// permissionDoc is the document as stored: the cells that have a row whose
// role and permission this build knows and which is not a fixed cell. Every
// other cell reads its fixed value or its default (cell).
type permissionDoc struct {
	stored map[permissionCell]bool
}

// cell reports the value of role r's cell for p, as the document says it:
// a fixed cell's fixed value, else the stored row, else the default. An
// unknown permission or role reads off.
func (d permissionDoc) cell(r schema.PermissionRole, p schema.Permission) bool {
	if fixed, v := p.Fixed(r); fixed {
		return v
	}
	if v, ok := d.stored[permissionCell{r, p}]; ok {
		return v
	}
	return p.Default(r)
}

// with returns a copy of d with the given cells set.
func (d permissionDoc) with(changes []PermissionCellChange) permissionDoc {
	out := permissionDoc{stored: make(map[permissionCell]bool, len(d.stored)+len(changes))}
	for k, v := range d.stored {
		out.stored[k] = v
	}
	for _, c := range changes {
		out.stored[permissionCell{c.Role, c.Permission}] = c.Granted
	}
	return out
}

// roleHolds reports whether role r's cell for p is on and, for members,
// whether operators' cell is on too (precedence). The store never writes a
// member cell above the operator's; applying the rule here as well means a
// row written by hand cannot grant past it. The dependencies are
// principalHolds's, since a brake on a permission required counts.
func (d permissionDoc) roleHolds(r schema.PermissionRole, p schema.Permission) bool {
	if !p.Valid() || !r.Valid() || !d.cell(r, p) {
		return false
	}
	return r != schema.PermissionRoleMember || d.cell(schema.PermissionRoleOperator, p)
}

// readPermissionDocTx reads the stored cells. A row whose role or
// permission this build does not know is ignored, and so is a row for a
// fixed cell: cell decides fixed cells in code.
func readPermissionDocTx(ctx context.Context, tx execer) (permissionDoc, error) {
	rows, err := tx.QueryContext(ctx, "SELECT role, permission, granted FROM role_permissions")
	if err != nil {
		return permissionDoc{}, fmt.Errorf("store: read permissions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	d := permissionDoc{stored: make(map[permissionCell]bool)}
	for rows.Next() {
		var role, perm string
		var granted int
		if err := rows.Scan(&role, &perm, &granted); err != nil {
			return permissionDoc{}, fmt.Errorf("store: read permissions: %w", err)
		}
		r, p := schema.PermissionRole(role), schema.Permission(perm)
		if !r.Valid() || !p.Valid() {
			continue
		}
		if fixed, _ := p.Fixed(r); fixed {
			continue
		}
		d.stored[permissionCell{r, p}] = granted == 1
	}
	if err := rows.Err(); err != nil {
		return permissionDoc{}, fmt.Errorf("store: read permissions: %w", err)
	}
	return d, nil
}

// readPermissionsRevisionTx reads the document's revision and when it last
// changed. An absent row is revision 1, never changed (a zero time). A
// stored value that is not a positive integer is an error, so nothing is
// written over a revision the store cannot read.
func readPermissionsRevisionTx(ctx context.Context, tx execer) (int64, time.Time, error) {
	var v string
	var at int64
	switch err := tx.QueryRowContext(ctx,
		"SELECT value, updated_at FROM server_settings WHERE key = ?", settingPermissionsRevision).Scan(&v, &at); {
	case errors.Is(err, sql.ErrNoRows):
		return 1, time.Time{}, nil
	case err != nil:
		return 0, time.Time{}, fmt.Errorf("store: read permissions revision: %w", err)
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 1 {
		return 0, time.Time{}, fmt.Errorf("store: permissions revision %q is not a positive integer", v)
	}
	return n, time.UnixMilli(at), nil
}

// principalHolds reports whether principal p holds perm under document d
// (design §7.1), in this order:
//
//  1. an agent, a guest, a disabled or a hidden principal holds nothing;
//  2. an owner holds everything, and no brake applies to it (§4.3);
//  3. anyone else holds what its role holds (roleHolds: fixed cells in
//     code, else the stored cell or its default), only while no brake on
//     it withholds it (voice_allowed withholds use_voice, share_screen and
//     use_camera from members and operators, and may_invite withholds
//     make_member_links from members only, §5), and only while it holds
//     every permission perm requires (share_screen and use_camera need
//     use_voice, act_as_members needs manage_members), brakes included.
func principalHolds(p Principal, d permissionDoc, perm schema.Permission) bool {
	if !perm.Valid() {
		return false
	}
	// 1a (issue #1326, ai-administrators §3.2): an agent that is not
	// disabled or hidden holds exactly its manifest's agent-grantable
	// permissions, as withAgentGrantTx read them; no cell, brake or
	// dependency applies. An agent whose grant was not loaded holds nothing.
	if p.Kind == PrincipalAgent {
		if p.guestTarget() || p.DisabledAt != nil || p.HiddenAt != nil {
			return false
		}
		return perm.AgentGrantable() && p.agentGrant&agentGrantBit(perm) != 0
	}
	if p.Kind != PrincipalHuman || p.guestTarget() || p.DisabledAt != nil || p.HiddenAt != nil {
		return false
	}
	if p.IsOwner() {
		return true
	}
	var r schema.PermissionRole
	switch p.Role {
	case RoleOperator:
		r = schema.PermissionRoleOperator
	case RoleMember:
		r = schema.PermissionRoleMember
	default:
		return false
	}
	if !d.roleHolds(r, perm) || brakeWithholds(p, perm) {
		return false
	}
	for _, req := range perm.Requires() {
		if !principalHolds(p, d, req) {
			return false
		}
	}
	return true
}

// agentGrantBit is perm's bit in Principal.agentGrant: its catalog position.
// A permission outside the catalog has no bit and is never held.
func agentGrantBit(perm schema.Permission) uint64 {
	for i, p := range schema.Permissions {
		if p == perm && i < 64 {
			return 1 << uint(i)
		}
	}
	return 0
}

// adminDispatchKey marks a context as a request the admin door dispatched
// (issue #1326, ai-administrators §3.4): the one place an agent's grant is
// authority. No network request can carry a context value, so the mark is
// set only by code: the server's dispatcher (S3, #1330) and tests.
type adminDispatchKey struct{}

// WithAdminDispatch returns ctx marked as dispatched by the admin door. An
// agent's grant authorizes it only in a context so marked: everywhere else
// (a REST request an agent makes directly, an MCP tool) an agent holds
// nothing, exactly as before the grant existed, so no gated action can run
// without its approval by a route that never asks for one.
func WithAdminDispatch(ctx context.Context) context.Context {
	return context.WithValue(ctx, adminDispatchKey{}, true)
}

// adminDispatched reports whether ctx carries the admin door's mark.
func adminDispatched(ctx context.Context) bool {
	v, _ := ctx.Value(adminDispatchKey{}).(bool)
	return v
}

// withAgentAuthorityTx is withAgentGrantTx for a question of authority (may
// p do this now?): the grant is read only in a context the admin door
// dispatched, and an agent anywhere else holds nothing.
func withAgentAuthorityTx(ctx context.Context, tx execer, p Principal) (Principal, error) {
	if p.Kind != PrincipalAgent || !adminDispatched(ctx) {
		p.agentGrant = 0
		return p, nil
	}
	return withAgentGrantTx(ctx, tx, p)
}

// withAgentGrantTx returns p with its agent grant read from its manifest
// (issue #1326, ai-administrators §3.2 rule 1a). Anyone but an agent is
// returned unchanged. An agent with no manifest, or one whose stored row does
// not decode or validate, holds nothing (fail closed, F3 of #1328's
// review), and only agent-grantable permissions are ever set. Nor does an
// agent whose sponsor is not eligible now, read in tx (issue #3148, the
// at-use rule): it holds nothing whether or not the sponsor's loss paused it.
// And of what it lists, it holds only what is within its sponsor's ceiling
// now (issue #3150, permissionWithinCeilingTx): a permission the sponsor
// does not hold is suspended alone.
func withAgentGrantTx(ctx context.Context, tx execer, p Principal) (Principal, error) {
	if p.Kind != PrincipalAgent {
		return p, nil
	}
	p.agentGrant = 0
	if ok, err := agentSponsorEligibleTx(ctx, tx, p.ID); err != nil || !ok {
		return p, err
	}
	m, err := agentManifestTx(ctx, tx, p.ID)
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrInvalidManifest):
		return p, nil
	case err != nil:
		return p, err
	}
	// The ceiling (issue #3150): a permission the sponsor does not hold now
	// is suspended, and the agent holds the rest.
	sp, err := agentCeilingSponsorTx(ctx, tx, p.ID)
	if err != nil {
		return p, err
	}
	for _, perm := range m.Permissions {
		if !m.HoldsPermission(perm) {
			continue
		}
		within, _, err := permissionWithinCeilingTx(ctx, tx, sp, perm)
		if err != nil {
			p.agentGrant = 0
			return p, err
		}
		if within {
			p.agentGrant |= agentGrantBit(perm)
		}
	}
	return p, nil
}

// permittedTx reports whether principalID holds perm now, reading the
// principal and the document inside tx (design §7.1; principalHolds gives
// the order). A principal id with no row, and an unknown permission, answer
// false. Actor 0 (the system, or a server run with --auth off) has no row
// and so answers false too: each caller decides what actor 0 may do.
func permittedTx(ctx context.Context, tx execer, principalID int64, perm schema.Permission) (bool, error) {
	if !perm.Valid() {
		return false, nil
	}
	p, found, err := queryPrincipal(ctx, tx, principalID)
	if err != nil || !found {
		return false, err
	}
	if p, err = withAgentAuthorityTx(ctx, tx, p); err != nil {
		return false, err
	}
	d, err := readPermissionDocTx(ctx, tx)
	if err != nil {
		return false, err
	}
	return principalHolds(p, d, perm), nil
}

// requirePermissionTx is the write-side form of permittedTx (issue #2306,
// permissions-v2 G04): inside the write's own IMMEDIATE transaction, actorID
// must hold perm now, or the write is refused with a *PermissionError
// wrapping ErrPermissionDenied that names perm. A permission removed between
// the route guard and the write is therefore seen. Owners hold everything
// (principalHolds); actor 0, which has no row, is refused here as permittedTx
// refuses it, so a call site that lets the system or a host command write
// decides that itself (requireActorPermissionTx does, for the audit actor).
func requirePermissionTx(ctx context.Context, tx execer, actorID int64, perm schema.Permission) error {
	ok, err := permittedTx(ctx, tx, actorID, perm)
	if err != nil {
		return err
	}
	if !ok {
		return &PermissionError{Err: ErrPermissionDenied, Permission: perm,
			Reason: "this needs the " + string(perm) + " permission"}
	}
	return nil
}

// systemActor is the one audit actor that names no principal and is not
// asked for a permission: a host command, or a server run with --auth off.
const systemActor = "system"

// requireActorPermissionTx is requirePermissionTx for a store write that
// names its actor only by the audit actor string. The literal "system" is not
// asked, as before the check existed. A principal actor ("principal:<id>")
// must hold perm now. Any other string names nobody the store can ask, and
// is refused (fail closed), so a caller cannot slip past by a malformed
// actor. It never weakens what a route guard decided: it adds the
// in-transaction answer.
func requireActorPermissionTx(ctx context.Context, tx execer, actor string, perm schema.Permission) error {
	if actor == systemActor {
		return nil
	}
	id, ok := principalOfActor(actor)
	if !ok {
		return &PermissionError{Err: ErrPermissionDenied, Permission: perm,
			Reason: "this needs the " + string(perm) + " permission"}
	}
	return requirePermissionTx(ctx, tx, id, perm)
}

// forbidOwnerTx is the owner protection a write applies to its target
// (ADR-010 §4.1), decided on the actor's owner mark as the transaction reads
// it, not on the mark the route guard saw (G04): a second owner demoted
// between the guard and the write is no longer one. requested is the
// caller's own answer and can only tighten it. The system names no principal
// and is protected against nothing, as before; any other actor that is not a
// present owner is refused owner targets.
func forbidOwnerTx(ctx context.Context, tx execer, actor string, requested bool) (bool, error) {
	if requested {
		return true, nil
	}
	if actor == systemActor {
		return false, nil
	}
	owner, err := actorIsOwnerTx(ctx, tx, actor)
	if err != nil {
		return false, err
	}
	return !owner, nil
}

// standingPermittedTx is permittedTx for a question about what someone made
// earlier, not about the request at hand: does the principal who listed a
// channel still hold what the listing needs? An agent's grant counts
// whatever the context, as for a link it made (makerRightsTx standing), so a
// listing an AI administrator made stands while its grant does.
func standingPermittedTx(ctx context.Context, tx execer, principalID int64, perm schema.Permission) (bool, error) {
	if !perm.Valid() {
		return false, nil
	}
	p, found, err := queryPrincipal(ctx, tx, principalID)
	if err != nil || !found {
		return false, err
	}
	if p, err = withAgentGrantTx(ctx, tx, p); err != nil {
		return false, err
	}
	d, err := readPermissionDocTx(ctx, tx)
	if err != nil {
		return false, err
	}
	return principalHolds(p, d, perm), nil
}

// principalPermittedTx is permittedTx for a principal already read inside
// tx: it reads only the document. A caller that has just re-read the actor
// under the write lock uses it to decide that actor's standing (§7.2.1).
func principalPermittedTx(ctx context.Context, tx execer, p Principal, perm schema.Permission) (bool, error) {
	if !perm.Valid() {
		return false, nil
	}
	p, err := withAgentAuthorityTx(ctx, tx, p)
	if err != nil {
		return false, err
	}
	d, err := readPermissionDocTx(ctx, tx)
	if err != nil {
		return false, err
	}
	return principalHolds(p, d, perm), nil
}

// ErrManageMembersRequired is a write on another principal's account (its
// name, its credentials) by an actor that does not hold manage_members now
// (ADR-014 design §7.2): the operator-or-self routes. HTTP 403 forbidden,
// naming manage_members to a role that could hold it.
var ErrManageMembersRequired = errors.New("store: acting on another principal needs manage_members")

// selfOrAdministratorTx is the standing of actorID writing to targetID's
// account, decided inside the write transaction (ADR-010 D7), so a
// permission removed after the handler asked cannot pass on the old answer.
// administers is true for actor 0 (the system, or --auth off) and for a
// holder of manage_members; otherwise the actor may act only on itself, and
// acting on anyone else is ErrManageMembersRequired.
func selfOrAdministratorTx(ctx context.Context, tx execer, actorID, targetID int64) (administers bool, err error) {
	if actorID == 0 {
		return true, nil
	}
	if administers, err = permittedTx(ctx, tx, actorID, schema.PermManageMembers); err != nil {
		return false, err
	}
	if !administers && actorID != targetID {
		return false, ErrManageMembersRequired
	}
	return administers, nil
}

// brakeWithholds reports whether a per-person brake on p withholds perm
// (design §5), whatever the document says of perm: voice_allowed = 0
// withholds use_voice, share_screen and use_camera from members and
// operators (ADR-015 amends ADR-014 decision 4; there is no camera-only
// brake), and may_invite = 0 withholds make_member_links from members only.
// An owner skips brakes (§4.3). It is the one statement of the brakes: principalHolds
// ANDs it in, and SetMayInvite asks it alone, so a permission switched off
// by the document (reversible) is never taken for the brake (final).
func brakeWithholds(p Principal, perm schema.Permission) bool {
	if p.IsOwner() {
		return false
	}
	switch perm {
	case schema.PermUseVoice, schema.PermShareScreen, schema.PermUseCamera:
		return !p.VoiceAllowed
	case schema.PermMakeMemberLinks:
		return PermissionRoleOf(p) == schema.PermissionRoleMember && !p.MayInvite
	}
	return false
}

// mayInviteBrakeBindsTx reports whether principalID's may_invite brake, as it
// is now in tx, withholds make_member_links (brakeWithholds). A principal
// with no row answers false.
func mayInviteBrakeBindsTx(ctx context.Context, tx execer, principalID int64) (bool, error) {
	p, found, err := queryPrincipal(ctx, tx, principalID)
	if err != nil || !found {
		return false, err
	}
	return brakeWithholds(p, schema.PermMakeMemberLinks), nil
}

// PermissionRoleOf is the document column that p's role reads (design §1):
// operator for an operator, owner or not, and member for anyone else. It
// names a column; it decides nothing, and an owner holds every permission
// whatever its column says (principalHolds). A client of it asks
// Permission.Fixed whether a refusal can be lifted for that role, to word
// the refusal (design §7.4).
func PermissionRoleOf(p Principal) schema.PermissionRole {
	if p.Role == RoleOperator {
		return schema.PermissionRoleOperator
	}
	return schema.PermissionRoleMember
}

// Permitted reports whether principalID holds perm now (permittedTx), read
// in one read transaction. A write that a permission gates asks permittedTx
// again inside its own transaction instead.
func (s *Store) Permitted(ctx context.Context, principalID int64, perm schema.Permission) (bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, fmt.Errorf("store: permitted: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return permittedTx(ctx, tx, principalID, perm)
}

// HeldBy reports which of perms p holds by the document as it is now, in
// one read of the document and none of the principal: for a reader that has
// just read p and asks about several permissions at once, as an events
// socket does for each roster. The answer is in perms' order. It decides
// reads only; a write a permission gates asks permittedTx in its own
// transaction.
func (s *Store) HeldBy(ctx context.Context, p Principal, perms ...schema.Permission) ([]bool, error) {
	p, err := withAgentAuthorityTx(ctx, s.db, p)
	if err != nil {
		return nil, err
	}
	d, err := readPermissionDocTx(ctx, s.db)
	if err != nil {
		return nil, err
	}
	out := make([]bool, len(perms))
	for i, perm := range perms {
		out[i] = principalHolds(p, d, perm)
	}
	return out, nil
}

// effectivePermissionsTx lists what principalID holds now, in catalog
// order: every permission for an owner, an agent's manifest grant (issue
// #1326; none without one), none for a guest, a disabled, hidden or unknown
// principal, and otherwise its role's cells with its brakes applied. Never
// nil.
func effectivePermissionsTx(ctx context.Context, tx execer, principalID int64) ([]schema.Permission, error) {
	out := []schema.Permission{}
	p, found, err := queryPrincipal(ctx, tx, principalID)
	if err != nil || !found {
		return out, err
	}
	if p, err = withAgentAuthorityTx(ctx, tx, p); err != nil {
		return nil, err
	}
	d, err := readPermissionDocTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	for _, perm := range schema.Permissions {
		if principalHolds(p, d, perm) {
			out = append(out, perm)
		}
	}
	return out, nil
}

// EffectivePermissions lists what principalID holds now, in catalog order
// (effectivePermissionsTx), with the document's revision: what whoami
// reports (design §8.3). The slice is the caller's.
func (s *Store) EffectivePermissions(ctx context.Context, principalID int64) ([]schema.Permission, int64, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, fmt.Errorf("store: effective permissions: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	perms, err := effectivePermissionsTx(ctx, tx, principalID)
	if err != nil {
		return nil, 0, err
	}
	rev, _, err := readPermissionsRevisionTx(ctx, tx)
	if err != nil {
		return nil, 0, err
	}
	return perms, rev, nil
}

// PermissionsDocument is the permissions document as the store holds it:
// the parts of schema.PermissionsResponseV1 that are the document's own.
// The caller adds the editable columns, the warnings and issued_to_others.
type PermissionsDocument struct {
	Revision int64
	// Rows is every permission of the catalog once, in catalog order, with
	// fixed cells at their fixed value and marked fixed. Each Rows is a new
	// slice, the caller's.
	Rows []schema.PermissionRowV1
	// Preset is the preset the member column equals, or "".
	Preset schema.PermissionPreset
	// Presets is every preset, in the order of its vocabulary, with what
	// members would hold once it was applied to this document. The slices
	// are the caller's.
	Presets []schema.PermissionPresetV1
	// UpdatedAt is when the document last changed: when a cell last
	// changed, or when it was initialized. Zero where neither is recorded.
	UpdatedAt time.Time
	// SetupChoice is the stored setup choice (setup_choice.go), read in the
	// same transaction, for the answer to say whether to ask the owner. It
	// is reported, never decided on: no check in the store reads it.
	SetupChoice schema.SetupChoice
	// Profile is the stored member profile (profiles.go), or "" when none
	// is stored. Reported, never decided on: no authorization check reads
	// it.
	Profile schema.MemberProfile
}

func permissionsDocumentTx(ctx context.Context, tx execer) (PermissionsDocument, error) {
	d, err := readPermissionDocTx(ctx, tx)
	if err != nil {
		return PermissionsDocument{}, err
	}
	rev, at, err := readPermissionsRevisionTx(ctx, tx)
	if err != nil {
		return PermissionsDocument{}, err
	}
	choice, err := setupChoiceTx(ctx, tx)
	if err != nil {
		return PermissionsDocument{}, err
	}
	profile, err := memberProfileTx(ctx, tx)
	if err != nil {
		return PermissionsDocument{}, err
	}
	return PermissionsDocument{Revision: rev, Rows: d.rows(), Preset: d.matchedPreset(), Presets: d.presets(), UpdatedAt: at, SetupChoice: choice.Choice,
		Profile: profile.Profile}, nil
}

// rows builds the document's rows in catalog order.
func (d permissionDoc) rows() []schema.PermissionRowV1 {
	out := make([]schema.PermissionRowV1, 0, len(schema.Permissions))
	for _, p := range schema.Permissions {
		mFixed, _ := p.Fixed(schema.PermissionRoleMember)
		oFixed, _ := p.Fixed(schema.PermissionRoleOperator)
		out = append(out, schema.PermissionRowV1{
			Permission:    p,
			Member:        d.cell(schema.PermissionRoleMember, p),
			Operator:      d.cell(schema.PermissionRoleOperator, p),
			MemberFixed:   mFixed,
			OperatorFixed: oFixed,
		})
	}
	return out
}

// presetCells reports the member cells applying preset pr writes, and their
// values: the table of the profile it chooses, as putProfileTx writes it for
// a preset (asB6), so a cell chosen by name only (create_temporary_rooms,
// D-B3-7) is not among them. What the answer says a preset does (presets)
// and which preset is in force (matchedPreset) both come from here, and so
// from the table a write uses. ok is false for an unknown preset.
func presetCells(pr schema.PermissionPreset) (cells map[schema.Permission]bool, ok bool) {
	t, ok := profileTableOf(pr.Profile())
	if !ok {
		return nil, false
	}
	cells = make(map[schema.Permission]bool, len(t.member))
	for _, c := range t.asB6().member {
		cells[schema.Permission(c.permission)] = c.granted
	}
	return cells, true
}

// presets is every preset, in the order of its vocabulary, with the member
// column it would leave on d, in catalog order: a cell it does not write
// stands as it is, so a client that compares the list with the rows finds
// exactly what applying the preset changes.
func (d permissionDoc) presets() []schema.PermissionPresetV1 {
	out := []schema.PermissionPresetV1{}
	for _, name := range schema.Vocabularies["PermissionPreset"] {
		pr := schema.PermissionPreset(name)
		cells, ok := presetCells(pr)
		if !ok {
			continue
		}
		member := []schema.Permission{}
		for _, p := range schema.Permissions {
			on, written := cells[p]
			if !written {
				on = d.cell(schema.PermissionRoleMember, p)
			}
			if on {
				member = append(member, p)
			}
		}
		out = append(out, schema.PermissionPresetV1{Preset: pr, Member: member})
	}
	return out
}

// matchedPreset reports the preset whose member cells (presetCells) d holds,
// or "". The limits are not compared, as they are not for the label the
// upgrade stored (ADR-014 amendment B6-C).
func (d permissionDoc) matchedPreset() schema.PermissionPreset {
	for _, name := range schema.Vocabularies["PermissionPreset"] {
		pr := schema.PermissionPreset(name)
		cells, ok := presetCells(pr)
		if !ok {
			continue
		}
		match := true
		for p, v := range cells {
			if d.cell(schema.PermissionRoleMember, p) != v {
				match = false
				break
			}
		}
		if match {
			return pr
		}
	}
	return ""
}

// Permissions reads the permissions document (GET /v1/permissions).
func (s *Store) Permissions(ctx context.Context) (PermissionsDocument, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return PermissionsDocument{}, fmt.Errorf("store: permissions: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return permissionsDocumentTx(ctx, tx)
}

// PermissionCellChange is one cell a write changed, from !Granted to
// Granted.
type PermissionCellChange struct {
	Role       schema.PermissionRole
	Permission schema.Permission
	Granted    bool
}

// PermissionsWrite is the outcome of PutPermissions.
type PermissionsWrite struct {
	// Document is the document after the write.
	Document PermissionsDocument
	// Changes are the cells the write changed, in catalog order, member
	// before operator; empty for a write that changed nothing, which kept
	// the revision and wrote no row.
	Changes []PermissionCellChange
	// Limits are the limits the write changed (a request with limits sets
	// no cell), in schema.PermissionLimits order; empty otherwise.
	Limits []LimitChange
}

// PutPermissions applies a PUT /v1/permissions (design §4.4, §8.2) for the
// principal actorID; actor is its audit actor. It runs in one IMMEDIATE
// transaction, which re-reads the writer and the stored cells under the
// write lock and checks, in this order:
//
//  1. the request on its own (schema.PutPermissionsRequestV1.Validate, run
//     again here), and no change to an unknown or a fixed cell:
//     ErrPermissionsInvalid;
//  2. the writer: an enabled, visible human who is not a guest, and either
//     an owner, or a writer holding change_server_settings who sends no
//     change to the operator column (ErrPermissionsOwnerRequired, else
//     ErrPermissionDenied naming change_server_settings). Actor 0 has no
//     row and is refused;
//  3. the revision: ErrPermissionsStale unless it is the current one;
//  4. a profile (Permissions V2 B6), or a preset, which chooses the nearest
//     profile (D-B6-2), is putProfileTx's: it expands into every member cell
//     and limit the profile names and is checked exactly as those changes
//     sent by hand would be, with nothing clamped. A patch that changes no
//     cell returns the document as it is: no row, no audit, the same
//     revision;
//  5. the document the write would leave: in both columns every
//     dependency holds, and every member cell that is on is on for
//     operators too (ErrPermissionsConflict, naming the permission);
//  6. a writer who is not an owner turning a member cell on holds that
//     permission itself (permittedTx's rule, applied to the writer and the
//     rows read here: its role's cell and its own brakes), else
//     ErrPermissionDenied naming it. Turning a cell off is never
//     bounded. An owner holds everything.
//
// A request with limits (Permissions V2 B6) passes checks 1 to 3 the same
// way, then sets and clears the limits it names (limitChangesTx): a value
// above its ceiling is ErrLimitAboveCeiling, for an owner too; raising one
// up to its ceiling needs nothing more than the guard (ADR-014 amendment
// D-B6-3).
//
// A write that changes something writes each changed cell or limit, moves
// the revision on by one and appends one permissions_changed audit row, all
// in the same transaction. When it changed a member cell or a limit the
// stored member profile names, the label becomes custom in that transaction
// too (markProfileCustomTx).
func (s *Store) PutPermissions(ctx context.Context, actor string, actorID int64, req schema.PutPermissionsRequestV1, now time.Time) (PermissionsWrite, error) {
	out, _, err := s.putPermissions(ctx, actor, actorID, req, now, false)
	return out, err
}

// PermissionsDryRun is the outcome of PutPermissionsDry.
type PermissionsDryRun struct {
	// PermissionsWrite is what the write would return: the document after
	// it, and the cells and limits it would change.
	PermissionsWrite
	// Limits is the limits block as the write would leave it, read in its
	// transaction (PermissionLimits).
	Limits []schema.PermissionLimitV1
	// Consequences is what the write would change for whom.
	Consequences DryRunConsequences
}

// PutPermissionsDry is PutPermissions, run to the end of its transaction
// and rolled back (Permissions V2 B7a, permissions_dry_run.go): every check
// is the real write's, so is every refusal, and nothing is committed. The
// consequences name only the principals actorID may see now.
func (s *Store) PutPermissionsDry(ctx context.Context, actor string, actorID int64, req schema.PutPermissionsRequestV1, now time.Time) (PermissionsDryRun, error) {
	out, dry, err := s.putPermissions(ctx, actor, actorID, req, now, true)
	if err != nil {
		return PermissionsDryRun{}, err
	}
	dry.PermissionsWrite = out
	return dry, nil
}

// putPermissions is PutPermissions and its dry run: with dry set, the
// transaction runs the same write between the dry run's snapshots and is
// rolled back.
func (s *Store) putPermissions(ctx context.Context, actor string, actorID int64, req schema.PutPermissionsRequestV1, now time.Time, dry bool) (PermissionsWrite, PermissionsDryRun, error) {
	var result PermissionsDryRun
	// The change is attributed to the writer who is checked, and to no one
	// else (the security review of #1013): an audit actor that is not
	// actorID's is refused before anything is read. Actor 0 has no audit
	// actor of its own and no row, and is refused below as before.
	if actorID != 0 && actor != principalActor(actorID) {
		return PermissionsWrite{}, result, &PermissionError{Err: ErrPermissionsInvalid, Reason: "the audit actor is not the writer"}
	}
	if err := req.Validate(); err != nil {
		return PermissionsWrite{}, result, &PermissionError{Err: ErrPermissionsInvalid, Reason: strings.TrimPrefix(err.Error(), "schema: ")}
	}
	for _, c := range req.Changes {
		if !c.Permission.Valid() || !c.Role.Valid() {
			return PermissionsWrite{}, result, &PermissionError{Err: ErrPermissionsInvalid, Reason: "unknown permission or role"}
		}
		if fixed, _ := c.Permission.Fixed(c.Role); fixed {
			return PermissionsWrite{}, result, &PermissionError{Err: ErrPermissionsInvalid, Permission: c.Permission, Role: c.Role,
				Reason: fmt.Sprintf("the %s cell of %s is fixed", c.Role, c.Permission)}
		}
	}
	now = now.Truncate(time.Millisecond)
	var out PermissionsWrite
	var moved []RoomOwnerChange
	write := func(tx execer) error {
		moved = nil
		var err error
		out, err = putPermissionsTx(ctx, tx, s, actor, actorID, req, now)
		if err != nil {
			return err
		}
		// A changed cell moves every non-owner sponsor's ceiling (issue
		// #3150): the agents' grants are suspended or restored here.
		if len(out.Changes) > 0 {
			if err := reconcileAllCeilingsTx(ctx, tx, actor, now); err != nil {
				return err
			}
			// And it may take create_temporary_rooms or use_voice from the
			// owners of temporary rooms (issue #3237).
			if err := s.settleRoomOwnersTx(ctx, tx, &moved, now); err != nil {
				return err
			}
		}
		for _, change := range out.Changes {
			if change.Permission == schema.PermUseVoice && !change.Granted {
				return reconcilePrivateCalls(ctx, tx, now)
			}
		}
		return nil
	}
	err := s.withPrivateCallTx(ctx, func(tx execer) error {
		if !dry {
			return write(tx)
		}
		var err error
		result.Consequences, err = s.dryRunTx(ctx, tx, actorID, now, func() error {
			if err := write(tx); err != nil {
				return err
			}
			var err error
			result.Limits, err = s.permissionLimitsTx(ctx, tx)
			return err
		})
		return err
	})
	if err = finishDryRun(err); err != nil {
		return PermissionsWrite{}, PermissionsDryRun{}, err
	}
	if !dry {
		s.announceRoomOwners(moved)
	}
	return out, result, nil
}

// putPermissionsTx is PutPermissions' transaction; s holds the host's
// ceilings for a write of limits (limits.go).
func putPermissionsTx(ctx context.Context, tx execer, s *Store, actor string, actorID int64, req schema.PutPermissionsRequestV1, now time.Time) (PermissionsWrite, error) {
	writer, found, err := queryPrincipal(ctx, tx, actorID)
	if err != nil {
		return PermissionsWrite{}, err
	}
	denied := &PermissionError{Err: ErrPermissionDenied, Permission: schema.PermChangeServerSettings,
		Reason: "changing the permissions document needs change_server_settings"}
	// A person writes it, or an AI administrator through the admin door
	// (issue #1330, set_permissions): an agent holds only its grant, read
	// here as authority, is never an owner, so it changes the member column
	// alone and gives members nothing it does not hold.
	if !found || (writer.Kind != PrincipalHuman && writer.Kind != PrincipalAgent) || writer.guestTarget() || writer.DisabledAt != nil || writer.HiddenAt != nil {
		return PermissionsWrite{}, denied
	}
	if writer, err = withAgentAuthorityTx(ctx, tx, writer); err != nil {
		return PermissionsWrite{}, err
	}
	owner := writer.IsOwner()
	d, err := readPermissionDocTx(ctx, tx)
	if err != nil {
		return PermissionsWrite{}, err
	}
	if !owner {
		for _, c := range req.Changes {
			if c.Role == schema.PermissionRoleOperator {
				return PermissionsWrite{}, &PermissionError{Err: ErrPermissionsOwnerRequired, Permission: c.Permission, Role: c.Role,
					Reason: "only an owner changes the operator column"}
			}
		}
		if !principalHolds(writer, d, schema.PermChangeServerSettings) {
			return PermissionsWrite{}, denied
		}
	}

	rev, _, err := readPermissionsRevisionTx(ctx, tx)
	if err != nil {
		return PermissionsWrite{}, err
	}
	if req.Revision != rev {
		return PermissionsWrite{}, &PermissionError{Err: ErrPermissionsStale,
			Reason: fmt.Sprintf("the document is at revision %d, not %d", rev, req.Revision)}
	}
	if req.Limits != nil {
		return s.putLimitsTx(ctx, tx, actor, actorID, rev, req.Limits, now)
	}
	// A profile, or a preset, which chooses the nearest profile (ADR-014
	// amendment D-B6-2).
	if req.Profile != "" {
		return s.putProfileTx(ctx, tx, writer, d, actor, rev, req.Profile, "request", req.ProfileValues, now)
	}
	if req.Preset != "" {
		profile := req.Preset.Profile()
		if profile == "" {
			return PermissionsWrite{}, &PermissionError{Err: ErrPermissionsInvalid, Reason: fmt.Sprintf("unknown preset %q", req.Preset)}
		}
		return s.putProfileTx(ctx, tx, writer, d, actor, rev, profile, "preset:"+string(req.Preset), nil, now)
	}

	changes, err := cellChanges(d, req)
	if err != nil {
		return PermissionsWrite{}, err
	}
	if len(changes) == 0 {
		doc, err := permissionsDocumentTx(ctx, tx)
		return PermissionsWrite{Document: doc, Changes: []PermissionCellChange{}}, err
	}

	if err := checkPermissionDoc(d.with(changes)); err != nil {
		return PermissionsWrite{}, err
	}
	if !owner {
		for _, c := range changes {
			if c.Granted && !principalHolds(writer, d, c.Permission) {
				return PermissionsWrite{}, &PermissionError{Err: ErrPermissionDenied, Permission: c.Permission, Role: c.Role,
					Reason: fmt.Sprintf("you can't give members %s, which you don't hold yourself", c.Permission)}
			}
		}
	}

	detail := []string{"revision=" + strconv.FormatInt(rev+1, 10)}
	for _, c := range changes {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO role_permissions (role, permission, granted, updated_at) VALUES (?, ?, ?, ?)
			 ON CONFLICT (role, permission) DO UPDATE SET granted = excluded.granted, updated_at = excluded.updated_at`,
			string(c.Role), string(c.Permission), boolInt(c.Granted), now.UnixMilli()); err != nil {
			return PermissionsWrite{}, fmt.Errorf("store: write permission %s.%s: %w", c.Role, c.Permission, err)
		}
		detail = append(detail, fmt.Sprintf("%s.%s=%t->%t", c.Role, c.Permission, !c.Granted, c.Granted))
	}
	// A member cell the stored profile names makes the label custom.
	custom, err := markProfileCustomTx(ctx, tx, actorID, changes, nil, now)
	if err != nil {
		return PermissionsWrite{}, err
	}
	if custom != "" {
		detail = append(detail, custom)
	}
	if err := writePermissionsRevisionTx(ctx, tx, rev+1, now); err != nil {
		return PermissionsWrite{}, err
	}
	if err := appendAuditEventTx(ctx, tx, actor, AuditPermissionsChanged, "server", strings.Join(detail, ";"), now); err != nil {
		return PermissionsWrite{}, err
	}
	// The links this write suspends or resumes, one row each (design §7.5).
	if err := auditLinkSuspensionsTx(ctx, tx, d, d.with(changes), now); err != nil {
		return PermissionsWrite{}, err
	}
	doc, err := permissionsDocumentTx(ctx, tx)
	if err != nil {
		return PermissionsWrite{}, err
	}
	return PermissionsWrite{Document: doc, Changes: changes}, nil
}

// putLimitsTx is the limits half of putPermissionsTx, after the writer and
// the revision are checked: it sets and clears the limits, moves the
// revision on and audits permissions_changed, or, when nothing changes,
// returns the document as it is with no row.
func (s *Store) putLimitsTx(ctx context.Context, tx execer, actor string, actorID, rev int64, req []schema.PermissionLimitChangeV1, now time.Time) (PermissionsWrite, error) {
	limits, err := s.limitChangesTx(ctx, tx, req)
	if err != nil {
		return PermissionsWrite{}, err
	}
	if len(limits) == 0 {
		doc, err := permissionsDocumentTx(ctx, tx)
		return PermissionsWrite{Document: doc, Changes: []PermissionCellChange{}, Limits: []LimitChange{}}, err
	}
	if err := writeLimitChangesTx(ctx, tx, actor, limits, now); err != nil {
		return PermissionsWrite{}, err
	}
	detail := []string{"revision=" + strconv.FormatInt(rev+1, 10)}
	for _, c := range limits {
		detail = append(detail, limitAuditDetail(c))
	}
	// A limit the stored profile names makes the label custom.
	custom, err := markProfileCustomTx(ctx, tx, actorID, nil, limits, now)
	if err != nil {
		return PermissionsWrite{}, err
	}
	if custom != "" {
		detail = append(detail, custom)
	}
	if err := writePermissionsRevisionTx(ctx, tx, rev+1, now); err != nil {
		return PermissionsWrite{}, err
	}
	if err := appendAuditEventTx(ctx, tx, actor, AuditPermissionsChanged, "server", strings.Join(detail, ";"), now); err != nil {
		return PermissionsWrite{}, err
	}
	doc, err := permissionsDocumentTx(ctx, tx)
	if err != nil {
		return PermissionsWrite{}, err
	}
	return PermissionsWrite{Document: doc, Changes: []PermissionCellChange{}, Limits: limits}, nil
}

// cellChanges turns a validated patch into the cells it changes against d,
// in catalog order, member before operator: the cells it names whose value
// it changes. Cells already at the requested value are left out. A preset
// or a profile is putProfileTx's, never this.
func cellChanges(d permissionDoc, req schema.PutPermissionsRequestV1) ([]PermissionCellChange, error) {
	want := make(map[permissionCell]bool)
	for _, c := range req.Changes {
		want[permissionCell{c.Role, c.Permission}] = c.Granted
	}
	var out []PermissionCellChange
	for _, p := range schema.Permissions {
		for _, r := range permissionColumns {
			v, ok := want[permissionCell{r, p}]
			if !ok || d.cell(r, p) == v {
				continue
			}
			if fixed, _ := p.Fixed(r); fixed {
				return nil, &PermissionError{Err: ErrPermissionsInvalid, Permission: p, Role: r,
					Reason: fmt.Sprintf("the %s cell of %s is fixed", r, p)}
			}
			out = append(out, PermissionCellChange{Role: r, Permission: p, Granted: v})
		}
	}
	return out, nil
}

// checkPermissionDoc checks the invariants of a whole document (design
// §4.4.1 and §4.4.2): for every permission a member cell that is on is on
// for operators too, and in each column every cell that is on has every
// cell it requires on. It names the first permission in catalog order that
// breaks one.
func checkPermissionDoc(d permissionDoc) error {
	for _, p := range schema.Permissions {
		if d.cell(schema.PermissionRoleMember, p) && !d.cell(schema.PermissionRoleOperator, p) {
			return &PermissionError{Err: ErrPermissionsConflict, Permission: p, Role: schema.PermissionRoleMember,
				Reason: fmt.Sprintf("members can't hold %s while operators don't", p)}
		}
		for _, r := range permissionColumns {
			if !d.cell(r, p) {
				continue
			}
			for _, req := range p.Requires() {
				if !d.cell(r, req) {
					return &PermissionError{Err: ErrPermissionsConflict, Permission: p, Role: r,
						Reason: fmt.Sprintf("%s needs %s, which is off for %ss", p, req, r)}
				}
			}
		}
	}
	return nil
}

func writePermissionsRevisionTx(ctx context.Context, tx execer, rev int64, now time.Time) error {
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO server_settings (key, value, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		settingPermissionsRevision, strconv.FormatInt(rev, 10), now.UnixMilli()); err != nil {
		return fmt.Errorf("store: write permissions revision: %w", err)
	}
	return nil
}

// initializePermissions is the Go step of the permissions migration
// (design §9). The table starts empty, so every cell reads its default. A
// hide_members setting, if one exists, becomes the member cell of
// see_member_directory (on exactly when members were not hidden) and is
// not read again; a value that is not a boolean is read as hidden, the
// narrower answer. Then the revision is written as 1 and one
// permissions_initialized row is audited.
//
// A new database, one with no principal, no audit row and no setting yet,
// is left as it is: "a new server writes nothing, and the defaults apply"
// (design §9), and an absent revision reads 1. So the trail of a new server
// starts with what its people do, and only an upgraded server records
// where its document began.
func initializePermissions(ctx context.Context, tx *sql.Tx) error {
	var history bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM principals) OR EXISTS (SELECT 1 FROM audit_events)
		     OR EXISTS (SELECT 1 FROM server_settings)`).Scan(&history); err != nil {
		return fmt.Errorf("read whether the database is new: %w", err)
	}
	if !history {
		return nil
	}
	now := credentialNow().Truncate(time.Millisecond)
	detail := "revision=1;source=defaults"
	var v string
	switch err := tx.QueryRowContext(ctx, "SELECT value FROM server_settings WHERE key = ?", settingHideMembers).Scan(&v); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return fmt.Errorf("read hide_members: %w", err)
	default:
		hide, perr := strconv.ParseBool(v)
		if perr != nil {
			slog.Warn("store: the hide_members setting is not a boolean; members start hidden from each other (member see_member_directory off)")
			hide = true
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO role_permissions (role, permission, granted, updated_at) VALUES (?, ?, ?, ?)",
			string(schema.PermissionRoleMember), string(schema.PermSeeMemberDirectory), boolInt(!hide), now.UnixMilli()); err != nil {
			return fmt.Errorf("map hide_members: %w", err)
		}
		detail = fmt.Sprintf("revision=1;hide_members=%t->member.%s=%t", hide, schema.PermSeeMemberDirectory, !hide)
	}
	if err := writePermissionsRevisionTx(ctx, tx, 1, now); err != nil {
		return err
	}
	return appendAuditEventTx(ctx, tx, "system", AuditPermissionsInitialized, "server", detail, now)
}

// auditLinkSuspensionsTx writes, for a write that takes the document from
// before to after, one audit row per link whose maker's standing it
// changes (design §7.5, §8.5): invite_suspended or invite_resumed for each
// open personal invite whose maker's make_member_links flips, and
// sign_in_link_suspended or sign_in_link_resumed for each live sign-in,
// reset or enrolment link whose maker's act_as_members flips. Actor system,
// subject the link, detail reason=permission. Nothing is closed: the links
// are judged again at every preview and redemption (makerRightsTx,
// makerMayActAsTx), and these rows say when that judgement changed. A link
// that was never open, or no longer is (closed, used, expired), writes none,
// and neither does a link whose maker's standing is the same under both
// documents, whatever the cell did for someone else. Device links (made by
// their own person) and conversion permits (read as a role check until
// #1005) do not read act_as_members and write none.
func auditLinkSuspensionsTx(ctx context.Context, tx execer, before, after permissionDoc, now time.Time) error {
	type link struct {
		id, maker int64
	}
	collect := func(query string, args ...any) ([]link, error) {
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("store: list links for suspension: %w", err)
		}
		defer func() { _ = rows.Close() }()
		var out []link
		for rows.Next() {
			var l link
			if err := rows.Scan(&l.id, &l.maker); err != nil {
				return nil, fmt.Errorf("store: list links for suspension: %w", err)
			}
			out = append(out, l)
		}
		return out, rows.Err()
	}
	invites, err := collect(
		`SELECT id, created_by FROM invites
		 WHERE kind = ? AND closed_at IS NULL AND expires_at > ? AND (max_uses IS NULL OR uses < max_uses)
		 ORDER BY id`, string(schema.InviteKindPersonal), now.UnixMilli())
	if err != nil {
		return err
	}
	signIns, err := collect(
		`SELECT l.id, l.created_by FROM sign_in_links l JOIN principals p ON p.id = l.principal_id
		 WHERE l.used_at IS NULL AND l.closed_at IS NULL AND l.expires_at > ? AND l.auth_generation = p.auth_generation
		   AND l.purpose NOT IN (?, ?)
		 ORDER BY l.id`, now.UnixMilli(), string(schema.SignInLinkPurposeDevice), string(schema.SignInLinkPurposeConversion))
	if err != nil {
		return err
	}
	makers := map[int64]Principal{}
	flip := func(maker int64, perm schema.Permission) (suspended, resumed bool, err error) {
		p, ok := makers[maker]
		if !ok {
			var found bool
			if p, found, err = queryPrincipal(ctx, tx, maker); err != nil || !found {
				return false, false, err
			}
			makers[maker] = p
		}
		was, is := principalHolds(p, before, perm), principalHolds(p, after, perm)
		return was && !is, !was && is, nil
	}
	write := func(links []link, perm schema.Permission, subject func(int64) string, suspended, resumed string) error {
		for _, l := range links {
			off, on, err := flip(l.maker, perm)
			if err != nil {
				return err
			}
			action := ""
			switch {
			case off:
				action = suspended
			case on:
				action = resumed
			default:
				continue
			}
			if err := appendAuditEventTx(ctx, tx, "system", action, subject(l.id),
				fmt.Sprintf("reason=permission permission=%s maker=%d", perm, l.maker), now); err != nil {
				return err
			}
		}
		return nil
	}
	if err := write(invites, schema.PermMakeMemberLinks, inviteSubject, AuditInviteSuspended, AuditInviteResumed); err != nil {
		return err
	}
	return write(signIns, schema.PermActAsMembers, signInLinkSubject, AuditSignInLinkSuspended, AuditSignInLinkResumed)
}
