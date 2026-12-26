package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The permissions document's routes (issue #1015, ADR-014,
// docs/design/admin-roles.md §8.2): GET /v1/permissions for any operator,
// and PUT /v1/permissions for a holder of change_server_settings, the
// operator column for an owner alone. The store holds the document and
// checks every write (store.PutPermissions); this file answers the routes,
// keeps the safety net (enforcedPermissions), joins issued_to_others and
// says what changed on the events socket.

// enforcedPermissions is every permission whose every gate reads can() or
// permittedTx today, so that turning its cell off is honoured everywhere it
// applies (SF-3, design §12). The PUT refuses a change to any other cell
// (409 permissions_conflict, "this server does not enforce <permission>
// yet"), so a release that ships a permission's cell before its gates
// refuses the change rather than ignoring it.
//
//   - Rows 1 and 2 are enforced by member channel creation (#981): the
//     store asks them under its write lock.
//   - Row 4 is enforced by the member directory (#983): the route asks it
//     for each viewer, and a manager's add asks it under the write lock.
//   - Rows 7-11 are enforced by the route classes of this issue and the
//     store's standing checks of A3a (#1014).
//   - Rows 3 (make_member_links), 5 (use_voice) and 6 (share_screen) joined
//     in A4 (#1016), which ships in the same release: the store's making and
//     redeeming of links, every voice route, the poller's passes and the
//     share routes read them.
//   - Row 12 (use_camera) joined with webcam C3 (#1240), enforced
//     vacuously: nothing reads it until C4 (#1241) adds
//     POST /v1/channels/{channel}/voice/camera, whose route asks it. Until
//     then an owner may turn the cell on, and it grants nothing.
//   - Row 13 (create_temporary_rooms) joined with Permissions V2 B3a
//     (#3230), enforced vacuously in the same way: nothing reads it until
//     POST /v1/channels/{channel}/temporary-rooms (D-B3-3) exists, whose
//     route asks it. Until then the cell can be turned on and grants
//     nothing.
//
// TestEnforcedPermissionsAreHonest fails when a permission is listed here
// while one of its gates still reads only the role or the brake.
var enforcedPermissions = []schema.Permission{
	schema.PermCreatePublicChannels,
	schema.PermCreatePrivateChannels,
	schema.PermMakeMemberLinks,
	schema.PermSeeMemberDirectory,
	schema.PermUseVoice,
	schema.PermShareScreen,
	schema.PermManageMembers,
	schema.PermActAsMembers,
	schema.PermManageChannels,
	schema.PermChangeServerSettings,
	schema.PermReadAuditLog,
	schema.PermUseCamera,
	schema.PermCreateTemporaryRooms,
}

// handleGetPermissions serves GET /v1/permissions: the document, for any
// operator (O10; the route is accessOperator). With authentication off there
// is no caller, and nothing is editable.
func (s *Server) handleGetPermissions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	doc, err := s.store.Permissions(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "permissions: read the document failed", "error", err)
		writeInternalError(w)
		return
	}
	resp, err := s.permissionsResponse(ctx, doc)
	if err != nil {
		slog.ErrorContext(ctx, "permissions: build the answer failed", "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// permissionsResponse is the document as the routes answer it: the store's
// part, with the presets, the member profiles, what the caller may edit and
// the warnings.
func (s *Server) permissionsResponse(ctx context.Context, doc store.PermissionsDocument) (schema.PermissionsResponseV1, error) {
	return s.permissionsResponseWith(ctx, doc, nil)
}

// permissionsResponseWith is permissionsResponse with the limits block
// given, as a dry run read it in its transaction; nil reads it now.
func (s *Server) permissionsResponseWith(ctx context.Context, doc store.PermissionsDocument, limits []schema.PermissionLimitV1) (schema.PermissionsResponseV1, error) {
	resp := schema.PermissionsResponseV1{
		Revision:  doc.Revision,
		Rows:      doc.Rows,
		Preset:    doc.Preset,
		Presets:   permissionPresets(),
		Editable:  []schema.PermissionRole{},
		UpdatedAt: schema.NewTimestamp(doc.UpdatedAt),
		// Reported so a client knows whether to ask the owner (Permissions
		// V2 B1); nothing here or in any check decides on it.
		SetupChoice: doc.SetupChoice,
		// The stored member profile and every choosable one (Permissions V2
		// B6): reported, and decided on by no authorization check.
		Profile:  doc.Profile,
		Profiles: store.MemberProfiles(),
	}
	if caller, ok := callerFrom(ctx); ok {
		switch {
		case isOwner(caller):
			resp.Editable = []schema.PermissionRole{schema.PermissionRoleMember, schema.PermissionRoleOperator}
		default:
			settings, err := s.can(ctx, caller, schema.PermChangeServerSettings)
			if err != nil {
				return schema.PermissionsResponseV1{}, err
			}
			if settings {
				resp.Editable = []schema.PermissionRole{schema.PermissionRoleMember}
			}
		}
	}
	warnings, err := s.permissionsWarnings(ctx, doc)
	if err != nil {
		return schema.PermissionsResponseV1{}, err
	}
	resp.Warnings = warnings
	// The limits block (Permissions V2 B6): each limit through its one read
	// in the store, with the host's ceiling.
	if limits != nil {
		resp.Limits = limits
		return resp, nil
	}
	if resp.Limits, err = s.store.PermissionLimits(ctx); err != nil {
		return schema.PermissionsResponseV1{}, err
	}
	return resp, nil
}

// permissionPresets is every preset as the server defines it, in the order
// of its vocabulary, each member list in catalog order.
func permissionPresets() []schema.PermissionPresetV1 {
	out := []schema.PermissionPresetV1{}
	for _, name := range schema.Vocabularies["PermissionPreset"] {
		p := schema.PermissionPreset(name)
		on := schema.PresetMemberPermissions[p]
		member := []schema.Permission{}
		for _, perm := range schema.Permissions {
			if slices.Contains(on, perm) {
				member = append(member, perm)
			}
		}
		out = append(out, schema.PermissionPresetV1{Preset: p, Member: member})
	}
	return out
}

// memberCell reads the member cell of perm in rows.
func memberCell(rows []schema.PermissionRowV1, perm schema.Permission) bool {
	for _, row := range rows {
		if row.Permission == perm {
			return row.Member
		}
	}
	return perm.Default(schema.PermissionRoleMember)
}

// permissionsWarnings are the conditions of design §6, shown and never
// refused:
//
//   - default_channel_exposes_members: members do not hold
//     see_member_directory and at least one default channel exists, which
//     shows its members to each other whatever the cell says (design
//     §13.7).
//   - open_signup_on: member links are off for members, and the address
//     still admits accounts (open joining that takes accounts, not paused;
//     open sign-up once #987 replaces the joining modes).
//   - member_links_while_invite_only: the other direction (Permissions V2
//     B1, design §4.3): open sign-up is off, but the member cell of
//     make_member_links is on, so members can still bring people in. It
//     follows the cells alone, whatever the setup choice; the client decides
//     how loudly to show it.
func (s *Server) permissionsWarnings(ctx context.Context, doc store.PermissionsDocument) ([]schema.PermissionsWarning, error) {
	out := []schema.PermissionsWarning{}
	if !memberCell(doc.Rows, schema.PermSeeMemberDirectory) {
		has, err := s.store.HasDefaultChannel(ctx)
		if err != nil {
			return nil, err
		}
		if has {
			out = append(out, schema.PermissionsWarningDefaultChannelExposesMembers)
		}
	}
	join, _, err := s.store.JoinSettings(ctx)
	if err != nil {
		return nil, err
	}
	switch memberLinks := memberCell(doc.Rows, schema.PermMakeMemberLinks); {
	case !memberLinks && openSignupOn(join):
		out = append(out, schema.PermissionsWarningOpenSignupOn)
	case memberLinks && !openSignupOn(join):
		out = append(out, schema.PermissionsWarningMemberLinksWhileInviteOnly)
	}
	return out, nil
}

// openSignupOn reports whether the bare address admits accounts now: open
// joining that takes accounts, not paused. Both invite-only warnings read it,
// so each is exactly the other's missing direction.
func openSignupOn(join schema.JoinSettingsV1) bool {
	mode := join.OpenJoining
	return (mode == schema.OpenJoiningAccount || mode == schema.OpenJoiningBoth) && !join.JoiningPaused
}

// handlePutPermissions serves PUT /v1/permissions (accessPermission +
// change_server_settings, reauthAlways). It refuses, in this order:
//
//  1. a body that is not one well-formed request: 400 invalid_request;
//  2. no caller (authentication off): 401, since a change is made by an
//     owner or an operator it can name, never by the system (the store
//     refuses actor 0);
//  3. an operator-column change from someone who is not an owner: 403
//     forbidden "owner required", audited;
//  4. a change to a cell this server does not enforce yet
//     (enforcedPermissions): 409 permissions_conflict;
//  5. whatever the store refuses (store.PutPermissions): the stale revision
//     (409 permissions_stale), precedence and the dependencies (409
//     permissions_conflict), a member cell the writer does not hold itself
//     (403 permission_denied), a limit above its ceiling (409
//     limit_above_ceiling).
//
// A write that changed a limit (Permissions V2 B6), or chose a member
// profile, tells every human events socket (conch.permissions_changed.v1).
// A profile, or a preset, which chooses the nearest profile (D-B6-2), is
// checked as the cells and limits it expands into. A write that changed a
// cell tells
// every human events socket
// (conch.permissions_changed.v1), removes from voice everyone whose use_voice
// is now withheld (voiceWithheld), ends any share whose share_screen is now
// withheld, and, when it turned act_as_members off for operators, answers
// issued_to_others.
//
// With ?dry_run=1 (Permissions V2 B7a, permissions_dry_run.go) every check
// above runs the same, the store's write runs in its transaction and is
// rolled back, and none of the effects of a committed write run: the answer
// is PermissionsDryRunResponseV1. A malformed query is 400 invalid_request
// before the body is read.
func (s *Server) handlePutPermissions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	dry, ok := dryRunQuery(w, r)
	if !ok {
		return
	}
	var req schema.PutPermissionsRequestV1
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "the body must be one permissions change: revision, and changes, a preset, limits or a profile")
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	// As the role route does: the body first, then who is asking.
	caller, ok := callerFrom(ctx)
	if !ok {
		writeUnauthenticated(w)
		return
	}
	if !isOwner(caller) {
		for _, c := range req.Changes {
			if c.Role == schema.PermissionRoleOperator {
				s.denyForbidden(w, r, caller, "forbidden", "owner required")
				return
			}
		}
	}
	if perm, unenforced, ok := s.unenforcedChange(w, r, req); !ok {
		return
	} else if unenforced {
		writeError(w, http.StatusConflict, schema.ErrorCodePermissionsConflict,
			fmt.Sprintf("this server does not enforce %s yet", perm))
		return
	}

	// The temporary-room limits are named and valid in the schema (B3b,
	// #3231) but the store reads only schema.PermissionLimits, so a write of
	// one would answer 200 and change nothing. Refuse it, before the dry run
	// and the write, so a mixed request writes nothing either. B3c
	// (#3232/#3233) appends the limits to PermissionLimits and removes this.
	for _, c := range req.Limits {
		if !slices.Contains(schema.PermissionLimits, c.Limit) {
			writeError(w, http.StatusConflict, schema.ErrorCodePermissionsConflict,
				fmt.Sprintf("this server does not enforce %s yet", c.Limit))
			return
		}
	}

	if dry {
		s.dryRunPermissions(w, r, caller, req)
		return
	}
	out, err := s.store.PutPermissions(ctx, auditActor(ctx), caller.ID, req, s.now())
	if err != nil {
		s.writePermissionsRefusal(w, r, caller, err)
		return
	}
	if len(out.Changes) == 0 && (len(out.Limits) > 0 || req.Profile != "" || req.Preset != "") {
		// The document is server-wide, as for a cell (design §8.6). A write
		// that changed a cell says so in permissionsWritten.
		s.events.notifyPermissionsChangedAll()
	}
	s.answerPermissionsWrite(ctx, w, out.Document, out.Changes)
}

// dryRunPermissions answers PUT /v1/permissions?dry_run=1 once the
// handler's own checks have passed: the store's dry run, refused exactly as
// the write would be, or the document it would leave with its consequences.
// issued_to_others is read as the real answer reads it, from the trail as it
// stands. No effect of a committed write runs.
func (s *Server) dryRunPermissions(w http.ResponseWriter, r *http.Request, caller store.Principal, req schema.PutPermissionsRequestV1) {
	ctx := r.Context()
	out, err := s.store.PutPermissionsDry(ctx, auditActor(ctx), caller.ID, req, s.now())
	if err != nil {
		s.writePermissionsRefusal(w, r, caller, err)
		return
	}
	doc, err := s.permissionsResponseWith(ctx, out.Document, out.Limits)
	if err != nil {
		slog.ErrorContext(ctx, "permissions: build the dry run's answer failed", "error", err)
		writeInternalError(w)
		return
	}
	if turnedOff(out.Changes, schema.PermissionRoleOperator, schema.PermActAsMembers) {
		issued, err := s.store.IssuedToOthers(ctx, s.now())
		if err != nil {
			slog.ErrorContext(ctx, "permissions: list what operators issued to others failed", "error", err)
		} else if len(issued) > 0 {
			doc.IssuedToOthers = issued
		}
	}
	writeJSON(w, http.StatusOK, schema.PermissionsDryRunResponseV1{
		DryRun: true, Document: doc, Consequences: s.dryRunConsequences(out.Consequences),
	})
}

// answerPermissionsWrite answers a committed write of the permissions
// document (PUT /v1/permissions and PUT /v1/permissions/setup). The write is
// kept whatever happens next, so its effects (permissionsWritten) and the
// answer run detached from the request's cancellation: a client that drops
// the connection after the commit cannot leave the notices unsent or voice,
// shares and cameras unwithdrawn. When building the answer fails, the
// effects still run and the answer is a 500.
func (s *Server) answerPermissionsWrite(ctx context.Context, w http.ResponseWriter, doc store.PermissionsDocument, changes []store.PermissionCellChange) {
	ctx = context.WithoutCancel(ctx)
	if s.afterPermissionsCommit != nil {
		s.afterPermissionsCommit()
	}
	resp, err := s.permissionsResponse(ctx, doc)
	if err != nil {
		slog.ErrorContext(ctx, "permissions: build the answer failed", "error", err)
		var unsent schema.PermissionsResponseV1
		s.permissionsWritten(ctx, changes, &unsent)
		writeInternalError(w)
		return
	}
	s.permissionsWritten(ctx, changes, &resp)
	writeJSON(w, http.StatusOK, resp)
}

// permissionsWritten runs what a committed write of the permissions document
// that changed cells does before it is answered: PUT /v1/permissions and PUT
// /v1/permissions/setup alike. Nothing, for a write that changed none.
func (s *Server) permissionsWritten(ctx context.Context, changes []store.PermissionCellChange, resp *schema.PermissionsResponseV1) {
	if len(changes) == 0 {
		return
	}
	// The document is server-wide, so telling everyone it changed
	// tells no one anything about anyone (design §8.6).
	s.events.notifyPermissionsChangedAll()
	// The member directory switched: every member's list may now be
	// everyone or only the people they may know (design §13.6).
	s.directorySettingChanged(changes)
	// Before the answer, in this order: everyone who lost use_voice
	// leaves voice (their shares and cameras end with them), then
	// whoever lost only share_screen loses the share (design §7.5), and
	// whoever lost only use_camera their camera (ADR-015 decision 6).
	if lostVoice(changes) {
		s.voiceWithheld(ctx)
	}
	if lostShare(changes) {
		s.endWithheldShares(ctx)
	}
	if lostCamera(changes) {
		s.endWithheldCameras(ctx)
	}
	// Any cell may move a sponsor's ceiling: the create cells end an agent's
	// implicit grant in the channels it created (issue #3152), the posting
	// and role cells its channel grants (issue #3150). Every sponsored
	// agent's subscriptions are checked again, before the answer.
	s.ceilingMoved(ctx, 0)
	if turnedOff(changes, schema.PermissionRoleOperator, schema.PermActAsMembers) {
		issued, err := s.store.IssuedToOthers(ctx, s.now())
		if err != nil {
			// The change is made; the list is a help to the owner, so
			// the answer goes without it and says so in the log.
			slog.ErrorContext(ctx, "permissions: list what operators issued to others failed", "error", err)
		} else if len(issued) > 0 {
			resp.IssuedToOthers = issued
		}
	}
}

// unenforcedChange reports the first cell req would change whose permission
// is not in enforcedPermissions. The cells are worked out from the document
// as it stands; when that is not the revision req read, the store refuses
// req as stale whatever it asks, so nothing is decided here (ok, false).
func (s *Server) unenforcedChange(w http.ResponseWriter, r *http.Request, req schema.PutPermissionsRequestV1) (schema.Permission, bool, bool) {
	doc, err := s.store.Permissions(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "permissions: read the document failed", "error", err)
		writeInternalError(w)
		return "", false, false
	}
	if doc.Revision != req.Revision {
		return "", false, true
	}
	cell := func(role schema.PermissionRole, perm schema.Permission) bool {
		for _, row := range doc.Rows {
			if row.Permission == perm {
				if role == schema.PermissionRoleMember {
					return row.Member
				}
				return row.Operator
			}
		}
		return perm.Default(role)
	}
	changes := req.Changes
	profile := req.Profile
	if req.Preset != "" {
		profile = req.Preset.Profile()
	}
	if profile != "" {
		// A profile (or a preset, which chooses one) as the member cells it
		// writes (store.MemberProfileValues). A preset leaves a cell chosen
		// by name only (create_temporary_rooms, D-B3-7) as it stands.
		values, _ := store.MemberProfileValues(profile)
		changes = nil
		for _, perm := range schema.Permissions {
			if fixed, _ := perm.Fixed(schema.PermissionRoleMember); fixed {
				continue
			}
			if req.Preset != "" && perm.ChosenByNameOnly() {
				continue
			}
			changes = append(changes, schema.PermissionChangeV1{Permission: perm, Role: schema.PermissionRoleMember, Granted: slices.Contains(values.Member, perm)})
		}
	}
	for _, c := range changes {
		if cell(c.Role, c.Permission) == c.Granted {
			continue
		}
		if !slices.Contains(enforcedPermissions, c.Permission) {
			return c.Permission, true, true
		}
	}
	return "", false, true
}

// writePermissionsRefusal answers a refusal of store.PutPermissions.
func (s *Server) writePermissionsRefusal(w http.ResponseWriter, r *http.Request, caller store.Principal, err error) {
	var perr *store.PermissionError
	reason := ""
	var perm schema.Permission
	if errors.As(err, &perr) {
		reason, perm = perr.Reason, perr.Permission
	}
	switch {
	case errors.Is(err, store.ErrPermissionsInvalid):
		writeError(w, http.StatusBadRequest, "invalid_request", "the permissions change is not valid: "+reason)
	case errors.Is(err, store.ErrPermissionsStale):
		writeError(w, http.StatusConflict, schema.ErrorCodePermissionsStale,
			"the permissions changed since you read them: read them again and decide again")
	case errors.Is(err, store.ErrPermissionsConflict):
		writeError(w, http.StatusConflict, schema.ErrorCodePermissionsConflict, "the change would break a rule of the permissions: "+reason)
	case errors.Is(err, store.ErrLimitAboveCeiling):
		writeError(w, http.StatusConflict, schema.ErrorCodeLimitAboveCeiling, reason)
	case errors.Is(err, store.ErrPermissionsOwnerRequired):
		s.denyForbidden(w, r, caller, "forbidden", "owner required")
	case errors.Is(err, store.ErrPermissionDenied):
		if named := refusedPermission(caller, perm); named != "" {
			s.denyForbiddenFor(w, r, caller, schema.ErrorCodePermissionDenied, reason, named)
			return
		}
		s.denyForbidden(w, r, caller, "forbidden", "operator role required")
	default:
		slog.ErrorContext(r.Context(), "permissions: change failed", "principal", caller.ID, "error", err)
		writeInternalError(w)
	}
}

// turnedOff reports whether changes turned role's cell of perm off.
func turnedOff(changes []store.PermissionCellChange, role schema.PermissionRole, perm schema.Permission) bool {
	return slices.ContainsFunc(changes, func(c store.PermissionCellChange) bool {
		return c.Role == role && c.Permission == perm && !c.Granted
	})
}

// lostVoice reports whether changes may have withheld use_voice from
// someone: use_voice turned off in a column.
func lostVoice(changes []store.PermissionCellChange) bool {
	return slices.ContainsFunc(changes, func(c store.PermissionCellChange) bool {
		return !c.Granted && c.Permission == schema.PermUseVoice
	})
}

// lostShare reports whether changes may have withheld share_screen from
// someone: share_screen, or use_voice, which it needs, turned off in a
// column.
func lostShare(changes []store.PermissionCellChange) bool {
	return slices.ContainsFunc(changes, func(c store.PermissionCellChange) bool {
		return !c.Granted && (c.Permission == schema.PermShareScreen || c.Permission == schema.PermUseVoice)
	})
}

// sharingPrincipals is everyone the poller holds a share or a running claim
// for, in a live room or a retiring one, and everyone whose share a rotation
// ended in a room still retiring (its withdrawal may be in flight), each
// once, in id order: whom a change that may withhold share_screen from a
// whole column asks again (endWithheldShares). It reads p.mu only.
func (p *voicePoller) sharingPrincipals() []int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := map[int64]bool{}
	for _, r := range p.rooms {
		for pid := range r.shares {
			seen[pid] = true
		}
		if r.claimer != 0 {
			seen[r.claimer] = true
		}
	}
	for r, pid := range p.retiring {
		if pid != 0 {
			seen[pid] = true
		}
		// Whose share a rotation ended there and may still be withdrawing
		// (issue #1265).
		for _, pid := range r.retiredShares {
			seen[pid] = true
		}
	}
	out := make([]int64, 0, len(seen))
	for pid := range seen {
		out = append(out, pid)
	}
	slices.Sort(out)
	return out
}

// endWithheldShare ends principalID's share, in every room, because its
// share_screen was withheld: the stop path's access_lost, as every other
// revocation's.
func (s *Server) endWithheldShare(ctx context.Context, principalID int64) {
	s.voice.endSharesOf(ctx, principalID, 0, voiceShareStopAccessLost)
}

// endShareIfWithheld is endWithheldShares for one principal: after a change
// to that principal alone (a role change).
func (s *Server) endShareIfWithheld(ctx context.Context, principalID int64) {
	if s.lk == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	holds, err := s.store.Permitted(ctx, principalID, schema.PermShareScreen)
	if err != nil {
		slog.ErrorContext(ctx, "permissions: read share_screen failed; ending the share", "principal", principalID, "error", err)
	} else if holds {
		return
	}
	s.endWithheldShare(ctx, principalID)
}

// endWithheldShares ends the share of everyone the poller holds one or a
// claim for who no longer holds share_screen (the security review of #1061,
// S1): the voice passes read only the person's brake, not the document, so
// without this a share would live on until stopped. It runs after the
// change is committed and before it is answered.
func (s *Server) endWithheldShares(ctx context.Context) {
	if s.lk == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	for _, pid := range s.voice.sharingPrincipals() {
		holds, err := s.store.Permitted(ctx, pid, schema.PermShareScreen)
		if err != nil {
			// Fail closed: a share whose right cannot be read is ended.
			slog.ErrorContext(ctx, "permissions: read share_screen failed; ending the share", "principal", pid, "error", err)
		} else if holds {
			continue
		}
		s.endWithheldShare(ctx, pid)
	}
}

// lostCamera reports whether changes may have withheld use_camera from
// someone: use_camera, or use_voice, which it needs, turned off in a column.
func lostCamera(changes []store.PermissionCellChange) bool {
	return slices.ContainsFunc(changes, func(c store.PermissionCellChange) bool {
		return !c.Granted && (c.Permission == schema.PermUseCamera || c.Permission == schema.PermUseVoice)
	})
}

// endCameraIfWithheld ends principalID's camera claims, in every room, if
// they no longer hold use_camera: after a change to that principal alone (a
// role change). A read that fails ends them (fail closed).
func (s *Server) endCameraIfWithheld(ctx context.Context, principalID int64) {
	if s.lk == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	holds, err := s.store.Permitted(ctx, principalID, schema.PermUseCamera)
	if err != nil {
		slog.ErrorContext(ctx, "permissions: read use_camera failed; ending the camera", "principal", principalID, "error", err)
	} else if holds {
		return
	}
	s.voice.endCamerasOf(ctx, principalID, 0, voiceCameraStopAccessLost)
}

// endWithheldCameras ends the camera claims of everyone the poller holds one
// or a running claim for who no longer holds use_camera (ADR-015 decision 6,
// design §4.6): through the stop path, under each room's claims, after the
// change is committed and before it is answered. A read that fails ends them
// (fail closed). It never fails the request.
func (s *Server) endWithheldCameras(ctx context.Context) {
	if s.lk == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	for _, pid := range s.voice.cameraPrincipals() {
		holds, err := s.store.Permitted(ctx, pid, schema.PermUseCamera)
		if err != nil {
			slog.ErrorContext(ctx, "permissions: read use_camera failed; ending the camera", "principal", pid, "error", err)
		} else if holds {
			continue
		}
		s.voice.endCamerasOf(ctx, pid, 0, voiceCameraStopAccessLost)
	}
}

// refuseLostPermission answers a write the store refused because the caller
// no longer holds the permission the route's guard let it pass on (issue
// #2306, G04: the store asks again inside the write transaction). It writes
// the guard's own 403 permission_denied, naming the permission, and reports
// true; any other error reports false and writes nothing.
func (s *Server) refuseLostPermission(w http.ResponseWriter, r *http.Request, caller store.Principal, err error) bool {
	var denied *store.PermissionError
	if !errors.As(err, &denied) || !errors.Is(err, store.ErrPermissionDenied) {
		return false
	}
	s.denyForbiddenFor(w, r, caller, schema.ErrorCodePermissionDenied, denied.Reason,
		refusedPermission(caller, denied.Permission))
	return true
}
