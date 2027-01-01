package server

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/njdaniel/conch/internal/server/approvals"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Member link requests on the REST API (Permissions V2 B2b, issue #2949;
// docs/design/permissions-v2/03-design.md §3.2 point 3, §3.9). A member who
// may not make member links asks for one; the request is a gated approval in
// the server's link-request channel, decided by a holder of manage_members
// other than the requester; after an approved decision the requester claims
// the link once. The store (store/member_link_requests.go) holds every rule;
// these handlers map its answers to statuses and codes and add the rate
// limits and body limits only HTTP has.
//
// There is no MCP tool: asking for a link is a person's act, and parity holds
// through REST. Nothing here logs, audits or echoes an invite code: the code
// is in the claim's 200 body and nowhere else, sent no-store.

// linkRequestApprovalTTL is how long a request's approval waits for a
// decision before it escalates; it expires after as long again (the
// approvals manager's default grace). The design names no deadline; three
// days is the choice made here.
const linkRequestApprovalTTL = 72 * time.Hour

// composeLinkRequestApproval writes a request's approval title and body from
// what the request's transaction read (store.MemberLinkRequestFacts). Every
// line is the server's but the note, which is quoted and labelled as the
// requester's words and has no control character (schema Validate), so it
// cannot add a line. A braked requester's brake is the first line of the
// body and is named in the title, so a notification cut short still shows
// it. No code exists yet, and none is ever written here.
func composeLinkRequestApproval(at time.Time) func(store.MemberLinkRequestFacts) (string, string) {
	return func(f store.MemberLinkRequestFacts) (string, string) {
		title := fmt.Sprintf("Member link request from %q", f.RequesterName)
		var sb strings.Builder
		if f.Braked {
			title += " (invite permission turned off)"
			sb.WriteString(brakeSentence(f.BrakedByName, f.BrakedAt))
			sb.WriteString("\n")
		}
		fmt.Fprintf(&sb, "Requested by member %q (#%d) at %s.\n", f.RequesterName, f.RequesterID, at.UTC().Format(time.RFC3339))
		fmt.Fprintf(&sb, "Link:       a member link, at most %d uses, lasting %s after it is claimed; no landing channels.\n",
			f.MaxUses, time.Duration(f.ExpiresInSeconds)*time.Second)
		if f.Note != "" {
			fmt.Fprintf(&sb, "Their note: %q\n", f.Note)
		}
		fmt.Fprintf(&sb, "If approved, %q may claim the link once within %s. It is theirs and counts against their allowance, and it works only while the approver holds manage_members.",
			f.RequesterName, store.MemberLinkRequestClaimWindow)
		return title, sb.String()
	}
}

// brakeSentence is how a braked requester is shown before anyone decides
// (§3.2): who turned their invite permission off, and when, as far as the
// audit log says.
func brakeSentence(by string, at time.Time) string {
	who, when := "an operator", "an unknown date"
	if by != "" {
		who = by
	}
	if !at.IsZero() {
		when = at.UTC().Format("2006-01-02")
	}
	return fmt.Sprintf("Their invite permission was turned off by %s on %s.", who, when)
}

// handleCreateLinkRequest serves POST /v2/invites/requests: the caller asks
// for a member link. 201 with the request.
func (s *Server) handleCreateLinkRequest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, ok := s.inviteCaller(w, r)
	if !ok {
		return
	}
	if limit, ok, retry := s.inviteLimits.takeCreate(caller.ID, s.now()); !ok {
		s.refuseInviteRateLimited(w, r, limit, retry, caller.ID, clientAddr(r, s.cfg.TrustedProxies))
		return
	}
	var req schema.CreateMemberLinkRequestRequestV1
	if !decodeInviteBody(w, r, &req) {
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	channel, on, err := s.store.LinkRequestChannel(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "link requests: read channel failed", "error", err)
		writeInternalError(w)
		return
	}
	if !on {
		writeLinkRequestsOff(w)
		return
	}
	now := s.now().UTC().Truncate(time.Millisecond)
	created, err := s.approvals.Create(ctx, store.ApprovalParams{
		RequesterID: caller.ID,
		ChannelID:   channel,
		// Placeholders: the store composes both under the write lock, from
		// what it reads there (composeLinkRequestApproval).
		Title: "Member link request",
		Body:  "Member link request",
		Options: []schema.Option{
			{ID: store.MemberLinkRequestApproveOption, Label: "Approve the link", Kind: schema.OptionKindApprove},
			{ID: store.MemberLinkRequestRefuseOption, Label: "Refuse", Kind: schema.OptionKindReject},
		},
		Deadline: now.Add(linkRequestApprovalTTL),
		Quorum:   1,
		Origin:   store.PostingAuthenticated,
		MemberLinkRequest: &store.MemberLinkRequestParams{
			Request: req,
			Compose: composeLinkRequestApproval(now),
		},
	})
	var room *store.TemporaryRoomError
	switch {
	case errors.As(err, &room):
		// The stored link-request channel is a temporary room (issue #3234).
		s.refuseRoom(w, r, room)
		return
	case errors.Is(err, store.ErrLinkRequestsOff), errors.Is(err, store.ErrLinkRequestChannelChanged):
		writeLinkRequestsOff(w)
		return
	case errors.Is(err, store.ErrLinkRequestNotNeeded):
		writeError(w, http.StatusConflict, schema.ErrorCodeLinkRequestNotNeeded, "you may make member links yourself: make the link directly")
		return
	case errors.Is(err, store.ErrLinkRequestOpen):
		writeError(w, http.StatusConflict, schema.ErrorCodeLinkRequestOpen, "you already have a link request open: wait for its decision, or claim the approved link")
		return
	case errors.Is(err, store.ErrLinkRequestDailyLimit):
		writeError(w, http.StatusConflict, schema.ErrorCodeLinkRequestOpen,
			fmt.Sprintf("you have made %d link requests in the last 24 hours, the most there may be", schema.MaxMemberLinkRequestsPerDay))
		return
	case errors.Is(err, store.ErrLinkRequestNotMember):
		s.denyForbidden(w, r, caller, schema.ErrorCodeInviteNotAllowed, "only a member may ask for a member link")
		return
	case errors.Is(err, store.ErrLinkRequestBanned):
		s.denyForbidden(w, r, caller, schema.ErrorCodeInviteNotAllowed, "you may not ask for a member link on this server")
		return
	case errors.Is(err, store.ErrChannelArchived):
		writeError(w, http.StatusConflict, errChannelArchived.Code, "the link-request channel is archived")
		return
	case errors.Is(err, approvals.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid_request", "the link request is not valid")
		return
	case err != nil:
		slog.ErrorContext(ctx, "link requests: create failed", "principal", caller.ID, "error", err)
		writeInternalError(w)
		return
	}
	out, err := s.store.MemberLinkRequestByApproval(ctx, created.ID, s.now())
	if err != nil {
		slog.ErrorContext(ctx, "link requests: read back failed", "approval", created.ID, "error", err)
		writeInternalError(w)
		return
	}
	slog.InfoContext(ctx, "link requests: requested", "principal", caller.ID, "request", out.ID, "approval", created.ID, "braked", out.RequesterBraked)
	if ok := s.keepBraker(w, r, caller, &out); !ok {
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

// keepBraker leaves out who turned the requester's invite permission off
// (braked_by, braked_by_name) for a reader who does not hold
// manage_members: the requester learns that they are braked and when, never
// by which operator. A decider sees it on the approval. It reports false
// when the permission check failed and the answer is written.
func (s *Server) keepBraker(w http.ResponseWriter, r *http.Request, caller store.Principal, reqs ...*schema.MemberLinkRequestV1) bool {
	manager, ok := s.canOrFail(w, r, caller, schema.PermManageMembers)
	if !ok {
		return false
	}
	if !manager {
		for _, q := range reqs {
			q.BrakedBy, q.BrakedByName = 0, ""
		}
	}
	return true
}

func writeLinkRequestsOff(w http.ResponseWriter) {
	writeError(w, http.StatusConflict, schema.ErrorCodeLinkRequestsOff, "member link requests are off on this server: no link-request channel is named")
}

// handleListLinkRequests serves GET /v2/invites/requests: the caller's own
// requests, or every request for a holder of manage_members, newest first.
func (s *Server) handleListLinkRequests(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, ok := s.inviteCaller(w, r)
	if !ok {
		return
	}
	everyone, ok := s.canOrFail(w, r, caller, schema.PermManageMembers)
	if !ok {
		return
	}
	var requester int64
	if !everyone {
		requester = caller.ID
	}
	list, err := s.store.ListMemberLinkRequests(ctx, requester, s.now())
	if err != nil {
		slog.ErrorContext(ctx, "link requests: list failed", "principal", caller.ID, "error", err)
		writeInternalError(w)
		return
	}
	_, on, err := s.store.LinkRequestChannel(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "link requests: read channel failed", "error", err)
		writeInternalError(w)
		return
	}
	if !everyone {
		// The braking operator is a manager's to know (keepBraker).
		for i := range list {
			list[i].BrakedBy, list[i].BrakedByName = 0, ""
		}
	}
	writeJSON(w, http.StatusOK, schema.MemberLinkRequestListV1{Requests: list, RequestsOn: on})
}

// handleClaimLinkRequest serves POST /v2/invites/requests/{id}/claim: the
// requester claims the link of an approved request, once. The link is
// minted from the stored request, never from the body (there is none), and
// its code is in this answer only.
func (s *Server) handleClaimLinkRequest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, ok := s.inviteCaller(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "id", "link request")
	if !ok {
		return
	}
	// The claim mints a member link: it spends from member links per hour,
	// read through its function (limits.go); unreadable refuses it.
	perHour, err := s.memberLinksPerHour(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "link requests: read member links per hour failed", "principal", caller.ID, "error", err)
		writeInternalError(w)
		return
	}
	if limit, ok, retry := s.inviteLimits.takeMemberLink(caller.ID, perHour, s.now()); !ok {
		s.refuseInviteRateLimited(w, r, limit, retry, caller.ID, clientAddr(r, s.cfg.TrustedProxies))
		return
	}
	resp, err := s.store.ClaimMemberLinkRequest(ctx, auditActor(ctx), id, caller.ID, s.now())
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, schema.ErrorCodeLinkRequestNotFound, "link request not found")
	case errors.Is(err, store.ErrApprovalNotApproved):
		writeError(w, http.StatusConflict, schema.ErrorCodeApprovalNotApproved, "the request is not approved: nothing is made")
	case errors.Is(err, store.ErrApprovalRunWindowPassed):
		writeError(w, http.StatusConflict, schema.ErrorCodeApprovalRunWindowPassed, "the approval is older than the claim window: ask again")
	case errors.Is(err, store.ErrApprovalAlreadyRun):
		writeError(w, http.StatusConflict, schema.ErrorCodeApprovalAlreadyRun, "this request's link was already claimed")
	case errors.Is(err, store.ErrLinkRequestAuthorityLost):
		s.denyForbidden(w, r, caller, schema.ErrorCodeInviteNotAllowed, "the approval no longer stands: ask again")
	case errors.Is(err, store.ErrInvitesPaused):
		writeInvitesPaused(w)
	case errors.Is(err, store.ErrInviteAllowanceExceeded):
		s.denyForbidden(w, r, caller, schema.ErrorCodeInviteAllowanceExceeded, "you already have as many open member links as you may")
	case errors.Is(err, store.ErrCredentialInvalid):
		writeUnauthenticated(w)
	case err != nil:
		slog.ErrorContext(ctx, "link requests: claim failed", "principal", caller.ID, "request", id, "error", err)
		writeInternalError(w)
	default:
		slog.InfoContext(ctx, "link requests: claimed", "principal", caller.ID, "request", id, "invite", resp.Invite.ID)
		if ok := s.keepBraker(w, r, caller, &resp.Request); !ok {
			return
		}
		writeSecretJSON(w, http.StatusOK, resp)
	}
}
