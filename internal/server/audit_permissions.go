package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/njdaniel/conch/internal/server/approvals"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The permission audit view (Permissions V2 B7a-4, issue #3253;
// docs/design/permissions-v2/03-design.md §7 items 4 and 7; decisions
// D-B7-4 and D-B7-6). GET /v1/audit/permissions answers one page of the
// audit trail narrowed to one category of permission change, newest first,
// as JSON. It has the export's guard (read_audit_log, a proof from anyone
// but an owner, agents refused unless the admin door dispatched it,
// break-glass refused), so it shows the export's rows as stored and redacts
// nothing more: one rule set for who reads the trail, not two.

// AuditPermissionAuditViewed is the row a read of the permission audit view
// writes: actor the reader, subject audit:permissions, detail
// category=<c> before=<id> limit=<n>. It is written at most once per
// credential and category in permissionAuditViewEvery, whatever the cursor,
// so paging through a category is one row and not one per page.
const AuditPermissionAuditViewed = "permission_audit_viewed"

// permissionAuditViewEvery is the window of AuditPermissionAuditViewed's
// throttle.
const permissionAuditViewEvery = 10 * time.Minute

// permissionAuditViewKey is who read which category: the credential (0
// under AuthOff) and the audit actor.
type permissionAuditViewKey struct {
	credential int64
	actor      string
	category   schema.PermissionAuditCategory
}

// permissionAuditViews is the throttle's memory, keyed by the store this
// server serves (one per Server). A restart forgets it, which costs at most
// one more row per reader and category. The zero value is ready to use.
type permissionAuditViews struct {
	mu   sync.Mutex
	last map[permissionAuditViewKey]time.Time
}

// take reports whether a row is due for k at now, and if so marks it taken,
// under the lock, so two concurrent reads write one row.
func (v *permissionAuditViews) take(k permissionAuditViewKey, now time.Time) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if at, ok := v.last[k]; ok && now.Sub(at) < permissionAuditViewEvery && !now.Before(at) {
		return false
	}
	if v.last == nil {
		v.last = map[permissionAuditViewKey]time.Time{}
	}
	if len(v.last) >= 4096 {
		for key, at := range v.last {
			if now.Sub(at) >= permissionAuditViewEvery || now.Before(at) {
				delete(v.last, key)
			}
		}
	}
	v.last[k] = now
	return true
}

// release forgets a mark whose row could not be written, so the next read
// tries again.
func (v *permissionAuditViews) release(k permissionAuditViewKey, now time.Time) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if at, ok := v.last[k]; ok && at.Equal(now) {
		delete(v.last, k)
	}
}

// permissionAuditCategory is what one category holds: the rows of actions,
// whoever wrote them, and the rows of memberLinkActions whose subject is an
// invite a member made (store.PermissionAuditQuery).
type permissionAuditCategory struct {
	actions           []string
	memberLinkActions []string
}

// permissionAuditCategories is the server's table from a category to its
// audit actions. Every audit action the code writes is either here or in
// notPermissionAuditActions: TestPermissionAuditCategoriesCoverEveryAction
// reads the source and fails on one that is in neither, so a new action
// cannot be left out of the view by accident. PermissionAuditAll is not
// here: it is the union (permissionAuditAll).
var permissionAuditCategories = map[schema.PermissionAuditCategory]permissionAuditCategory{
	// The permissions document: cells, presets and limits
	// (permissions_changed), the document's first write, the setup choice,
	// an existing server's freeze, the member profile, and role changes,
	// which move a principal between the document's columns.
	schema.PermissionAuditPermissions: {actions: []string{
		store.AuditPermissionsChanged,
		store.AuditPermissionsInitialized,
		schema.AuditActionSetupChosen,
		schema.AuditActionPermissionsFrozen,
		schema.AuditActionProfileChosen,
		store.AuditPrincipalRoleChanged,
	}},
	// The per-person switches an operator sets: may_invite, voice and DMs.
	schema.PermissionAuditBrakes: {actions: []string{
		store.AuditInvitePermissionChanged,
		store.AuditVoicePermissionChanged,
		store.AuditDMPermissionChanged,
	}},
	// Agents: manifests (store.PutAgentManifest writes manifest_created or
	// manifest_replaced), scope requests, sponsors, the ceiling's
	// suspensions, a pause, AI administrators, and access an act-as
	// narrowing took away.
	schema.PermissionAuditAgents: {actions: []string{
		"manifest_created",
		"manifest_replaced",
		schema.AuditActionAgentScopeRequested,
		schema.AuditActionAgentScopeApplied,
		schema.AuditActionAgentScopeVoided,
		schema.AuditActionAgentScopeChannelSet,
		schema.AuditActionAgentSponsorSet,
		schema.AuditActionAgentSponsorReassigned,
		schema.AuditActionAgentSponsorsBackfilled,
		schema.AuditActionAgentPausedSponsorLost,
		schema.AuditActionAgentGrantSuspended,
		schema.AuditActionAgentGrantRestored,
		store.AuditAgentAccessRevoked,
		store.AuditAdminGrantChanged,
		store.AuditAIAdminCreated,
		store.AuditAIAdminRevoked,
	}},
	// Member-made links (Q11): an invite's own rows only when its maker is
	// a member, so an operator's links are not in it; the link requests'
	// rows always, since only a member asks.
	schema.PermissionAuditMemberLinks: {
		actions: []string{
			schema.AuditActionLinkRequested,
			schema.AuditActionLinkRequestClaimed,
			schema.AuditActionLinkRequestChannelSet,
		},
		memberLinkActions: []string{
			store.AuditInviteCreated,
			store.AuditInviteClosed,
			store.AuditInviteSuspended,
			store.AuditInviteResumed,
		},
	},
	// An operator in a private channel by standing (B6c, design §3.7).
	schema.PermissionAuditOperatorStanding: {actions: []string{
		schema.AuditActionChannelJoinedByOperatorStanding,
		schema.AuditActionChannelManagesGrantedByOperatorStanding,
	}},
	// Temporary rooms (B3): the settings, and each room's life. The settings
	// (issue #3233), a room's creation (issue #3234), its access (issue
	// #3235) and its end, reads and purge (issue #3236) have a writer; the
	// owner's change gets one with issue #3237. A new temporary_room_ action
	// belongs here: TestPermissionAuditCategoryTable refuses one that is
	// not, and the browser's words for each are in web/src/admin/auditWords.ts.
	// A lobby mark is a channel setting, in channel_settings_changed.
	schema.PermissionAuditTemporaryRooms: {actions: []string{
		schema.AuditActionTemporaryRoomSettingsChanged,
		schema.AuditActionTemporaryRoomCreated,
		schema.AuditActionTemporaryRoomOwnerChanged,
		schema.AuditActionTemporaryRoomAccessChanged,
		schema.AuditActionTemporaryRoomClosed,
		schema.AuditActionTemporaryRoomPurged,
		schema.AuditActionTemporaryRoomRead,
	}},
}

// notPermissionAuditActions is every audit action that is not a permission
// event, so in no category: messages, sessions, sign-in, voice and media,
// approvals, files, moderation and the rest of the trail. The export shows
// them all. An action belongs here only when it changes no one's authority.
var notPermissionAuditActions = []string{
	// The trail itself, reads and refusals.
	store.AuditExported, AuditPermissionAuditViewed, "access_denied", AuditPreviewViewed, AuditPermissionsExplained, store.AuditAgentRateLimited,
	// The approvals manager's own rows (internal/server/approvals).
	approvals.AuditNotifySent, approvals.AuditNotifyFailed, approvals.AuditApprovalsStarted,
	// Messages, reactions and files.
	"message.post", store.AuditMessageScoped, store.AuditMessageEdited, store.AuditMessageRemoved,
	store.AuditReactionSet, store.AuditReactionRemoved, store.AuditReactionModerated,
	store.AuditFileUploaded, store.AuditFileAttached, store.AuditFileExpired,
	// Approvals and interventions.
	store.AuditApprovalCreated, store.AuditDecisionCast, store.AuditApprovalResolved, store.AuditApprovalEscalated,
	store.AuditApprovalExpired, store.AuditApprovalGateUnregistered,
	store.AuditInterventionRequested, store.AuditInterventionAnswered, store.AuditInterventionUnsupported,
	store.AuditAdminActionRequested, store.AuditAdminActionRan, store.AuditAdminActionRefused,
	// Agent sessions and runs.
	store.AuditSessionStarted, store.AuditSessionEnded, store.AuditSessionOffline,
	store.AuditRunStarted, store.AuditRunEnded,
	// Channels, their members and their settings. A channel's managers and
	// deciders are the channel's own business, not the server's document.
	store.AuditChannelCreated, store.AuditChannelCreateRefused, store.AuditChannelRenamed, store.AuditChannelRenameRefused,
	store.AuditChannelTopicChanged, store.AuditChannelSettingsChanged,
	store.AuditMemberAdded, store.AuditMemberRemoved, store.AuditMemberAddRefused,
	store.AuditMemberDecideGranted, store.AuditMemberDecideRevoked, store.AuditMemberManageGranted, store.AuditMemberManageRevoked,
	store.AuditChannelBanAdded, store.AuditChannelBanRemoved,
	store.AuditNetCreated, store.AuditNetArchived, store.AuditNetMemberAdded, store.AuditNetMemberRoleChanged, store.AuditNetMemberRemoved,
	// Principals: made, named, pictured, disabled and hidden.
	store.AuditPrincipalCreated, store.AuditPrincipalRenamed, store.AuditPrincipalRenameRefused,
	store.AuditAvatarSet, store.AuditAvatarRemoved, store.AuditAvatarSetAttempted, store.AuditAvatarSetRefused,
	// Profile badges: an emblem that gives no rights (issue #3790).
	store.AuditBadgeCreated, store.AuditBadgeChanged, store.AuditBadgeDeleted, store.AuditBadgeGiven, store.AuditBadgeRemoved,
	"principal_disabled", "principal_enabled", store.AuditPrincipalHidden, store.AuditPrincipalUnhidden, store.AuditPrincipalsBulkHidden,
	store.AuditJoinersDisabled, store.AuditInviteesDisabled, store.AuditAccountNoticeDismissed,
	// Credentials, hooks, sign-in and recovery.
	"credential_created", "credential_revoked", "credential_rotated", "credentials_revoked_all",
	schema.AuditActionCredentialRenewed, schema.AuditActionCredentialExtended, store.AuditIssuedRevokedAll,
	"hook_created", "hook_revoked", "operator_bootstrapped",
	store.AuditLogin, "login_failed", store.AuditPasswordSet, store.AuditSetupRefused, store.AuditAuthGenerationBumped,
	store.AuditPasswordChanged, store.AuditPasswordReset, store.AuditPasswordResetIssued, "password_reset_refused",
	store.AuditEnrollmentIssued, store.AuditReauth,
	store.AuditTOTPEnrolled, store.AuditTOTPRemoved, store.AuditRecoveryCodesGenerated,
	store.AuditPasskeyAdded, store.AuditPasskeyRemoved, store.AuditPasskeyRenamed, store.AuditPasskeySettings,
	store.AuditSetupTokenIssued, store.AuditSetupTokenRedeemed, "setup_token_redeem_refused", store.AuditOperatorRecovered,
	store.AuditSignInLinkCreated, store.AuditSignInLinkRedeemed, store.AuditSignInLinkClosed,
	store.AuditSignInLinkSuspended, store.AuditSignInLinkResumed, "sign_in_link_redeem_refused",
	store.AuditDeviceLinkIssued, store.AuditConversionPermitIssued,
	store.AuditRecoveryRequestReceived, store.AuditRecoveryRequestIssued, store.AuditRecoveryRequestHandoff,
	store.AuditRecoveryRequestDismissed, store.AuditRecoveryRequestsListed, store.AuditRecoveryInstructionsUpdated,
	"recovery_request_refused", "recovery_request_rate_limited", "recovery_request_notify_sent", "recovery_request_notify_failed",
	schema.AuditActionPushRegistrationCreated, schema.AuditActionPushRegistrationEnded,
	// Joining: invites redeemed and refused, the pause, guests and the join
	// settings. Admission, not issuance (design §3.2): who may make links is
	// the document's make_member_links cell and the may_invite brake, above.
	store.AuditInviteRedeemed, "invite_rate_limited", "invite_redeem_refused", store.AuditInvitesPaused, store.AuditInvitesResumed,
	store.AuditGuestStarted, store.AuditGuestEnded, store.AuditGuestConverted, store.AuditGuestsEnded,
	store.AuditJoinSettingsChanged, store.AuditOpenChannelAdded, store.AuditOpenChannelRemoved, store.AuditJoinChannelDropped,
	// Server settings outside the permissions document.
	store.AuditDMSettingsChanged, store.AuditTranslationProviderChanged, store.AuditTranslationSettingsChanged,
	store.AuditServerMode, store.AuditCommunityMigrated, store.AuditRestoreInvalidated, store.AuditRestoreStarted,
	"membership_via_backfilled",
	// Problem reports.
	store.AuditProblemReported, store.AuditProblemReportFiled, "problem_report_rate_limited",
	// Server chatbots: a bot's persona and a channel's opt-in, which grant
	// the bot nothing its manifest does not (server-chatbots design).
	schema.AuditActionBotProfileCreated, schema.AuditActionBotProfileReplaced, schema.AuditActionBotProfileDisabled,
	schema.AuditActionBotChannelPolicyChanged,
	// Voice and media.
	store.AuditVoiceSessionIssued, store.AuditVoiceJoined, store.AuditVoiceLeft,
	store.AuditVoiceTransmitStarted, store.AuditVoiceTransmitStopped, store.AuditVoiceTransmitUnreported,
	store.AuditVoiceParticipantRemoved, store.AuditVoiceParticipantKicked, store.AuditVoiceEnforcementUnavailable,
	store.AuditVoiceReportRateLimited, store.AuditVoicePresenceStateRateLimited,
	store.AuditVoiceShareStarted, store.AuditVoiceShareStopped, store.AuditVoiceShareUnclaimed,
	store.AuditVoiceShareAudioStarted, store.AuditVoiceShareAudioStopped,
	store.AuditVoiceCameraStarted, store.AuditVoiceCameraStopped, store.AuditVoiceCameraUnclaimed,
	store.AuditVoiceCompanionRemoved, store.AuditVoiceRoomRotated,
	// A moderator's voice mute (issue #2631): named in pkg/schema before
	// #3607 writes them. Moderation, as a ban is, not a change of permissions.
	schema.AuditActionVoiceServerMuted, schema.AuditActionVoiceServerUnmuted,
}

// permissionAuditAll is every category's selection together.
func permissionAuditAll() permissionAuditCategory {
	var all permissionAuditCategory
	for _, c := range schema.Vocabularies["PermissionAuditCategory"] {
		def := permissionAuditCategories[schema.PermissionAuditCategory(c)]
		all.actions = append(all.actions, def.actions...)
		all.memberLinkActions = append(all.memberLinkActions, def.memberLinkActions...)
	}
	return all
}

// permissionAuditSelection is what category c selects, and false for a
// category this server does not know.
func permissionAuditSelection(c schema.PermissionAuditCategory) (permissionAuditCategory, bool) {
	if c == schema.PermissionAuditAll {
		return permissionAuditAll(), true
	}
	def, ok := permissionAuditCategories[c]
	return def, ok && c.Valid()
}

// handlePermissionAudit serves GET /v1/audit/permissions: one page of the
// permission audit view. ?category= picks the rows (default all), ?before=
// an audit id the page starts below (default: the newest), ?limit= the page
// size (default 50, at most 200). The answer carries the activity counts on
// every page. A read is recorded as AuditPermissionAuditViewed, at most once
// per credential and category in permissionAuditViewEvery; a read whose row
// is due and cannot be written is refused (fail closed, as preview_viewed).
func (s *Server) handlePermissionAudit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	category, before, limit, msg := parsePermissionAuditQuery(r)
	if msg != "" {
		writeError(w, http.StatusBadRequest, "invalid_request", msg)
		return
	}
	sel, ok := permissionAuditSelection(category)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_request", "unknown category")
		return
	}
	now := s.now()
	credential, _ := credentialIDFrom(ctx)
	actor := auditActor(ctx)
	key := permissionAuditViewKey{credential: credential, actor: actor, category: category}
	if s.permissionAuditViews.take(key, now) {
		if _, err := s.store.AppendAuditEvent(context.WithoutCancel(ctx), actor, AuditPermissionAuditViewed, "audit:permissions",
			fmt.Sprintf("category=%s before=%d limit=%d", category, before, limit)); err != nil {
			s.permissionAuditViews.release(key, now)
			slog.ErrorContext(ctx, "audit: record permission audit view failed", "error", err)
			writeInternalError(w)
			return
		}
	}
	// One row more than the page, so next_before is sent only when there is
	// more.
	rows, err := s.store.ListPermissionAuditEvents(ctx, store.PermissionAuditQuery{
		Actions: sel.actions, MemberLinkActions: sel.memberLinkActions, Before: before, Limit: limit + 1,
	})
	if err != nil {
		slog.ErrorContext(ctx, "audit: list permission events failed", "error", err)
		writeInternalError(w)
		return
	}
	created, err := s.store.CountMemberChannelsCreated(ctx, now.Add(-time.Duration(schema.PermissionAuditActivityWindowSeconds)*time.Second), now)
	if err != nil {
		slog.ErrorContext(ctx, "audit: count member channels failed", "error", err)
		writeInternalError(w)
		return
	}
	roomsOpen, err := s.temporaryRoomsOpen(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "audit: count temporary rooms failed", "error", err)
		writeInternalError(w)
		return
	}
	page := schema.PermissionAuditPageV1{
		Category: category,
		Events:   make([]schema.AuditEventV1, 0, min(len(rows), limit)),
		Activity: &schema.PermissionAuditActivityV1{MemberChannelsCreated7d: created, TemporaryRoomsOpen: &roomsOpen},
	}
	if len(rows) > limit {
		rows = rows[:limit]
		page.NextBefore = rows[limit-1].ID
	}
	for _, e := range rows {
		page.Events = append(page.Events, auditEventWire(e))
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, page)
}

// auditEventWire is a stored row as the export and the view send it.
func auditEventWire(e store.AuditEvent) schema.AuditEventV1 {
	return schema.AuditEventV1{
		Schema:    schema.AuditEventSchemaV1,
		ID:        e.ID,
		Actor:     e.Actor,
		Action:    e.Action,
		Subject:   e.Subject,
		Detail:    e.Detail,
		CreatedAt: schema.NewTimestamp(e.CreatedAt),
		// Stored with the row, never looked up here (issue #3149).
		Sponsor: e.Sponsor,
	}
}

// parsePermissionAuditQuery reads category, before and limit. Each is
// optional and may be given once; before is a positive audit id and limit is
// 1 to schema.MaxPermissionAuditLimit, both in plain decimal; category is a
// known one. A non-empty message is the 400 text.
func parsePermissionAuditQuery(r *http.Request) (category schema.PermissionAuditCategory, before int64, limit int, msg string) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return "", 0, 0, "query must be valid URL encoding"
	}
	one := func(name string) (string, bool, string) {
		vals, present := q[name]
		if !present {
			return "", false, ""
		}
		if len(vals) != 1 {
			return "", true, name + " must be given once"
		}
		return vals[0], true, ""
	}
	category = schema.PermissionAuditAll
	raw, given, msg := one("category")
	if msg != "" {
		return "", 0, 0, msg
	}
	if given {
		category = schema.PermissionAuditCategory(raw)
		if !category.Valid() {
			return "", 0, 0, "category must be one of: " + strings.Join(schema.Vocabularies["PermissionAuditCategory"], ", ")
		}
	}
	raw, given, msg = one("before")
	if msg != "" {
		return "", 0, 0, msg
	}
	if given {
		n, err := strconv.ParseInt(raw, 10, 64)
		if !isDecimal(raw) || err != nil || n <= 0 {
			return "", 0, 0, "before must be a positive audit id"
		}
		before = n
	}
	limit = schema.DefaultPermissionAuditLimit
	raw, given, msg = one("limit")
	if msg != "" {
		return "", 0, 0, msg
	}
	if given {
		n, err := strconv.Atoi(raw)
		if !isDecimal(raw) || err != nil || n < 1 || n > schema.MaxPermissionAuditLimit {
			return "", 0, 0, fmt.Sprintf("limit must be between 1 and %d", schema.MaxPermissionAuditLimit)
		}
		limit = n
	}
	return category, before, limit, ""
}
