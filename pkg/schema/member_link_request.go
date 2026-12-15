package schema

import (
	"errors"
	"fmt"
	"unicode"
	"unicode/utf8"
)

// Member link requests (Permissions V2 phase B2b, issue #2949;
// docs/design/permissions-v2/03-design.md §3.2 point 3 and §3.9, invariant
// I9). A member who may not make member links (the member cell is off, or an
// operator set their may_invite brake to 0) may ask for one. The request is a
// gated approval: it is raised in the server's link-request channel (named in
// the join settings, JoinSettingsV1.LinkRequestChannelID), a holder of
// manage_members other than the requester decides it, and after an approved
// decision the requester claims the link once. The link is minted at the
// claim, from the stored request, and its code is in the claim's answer and
// nowhere else: not in the approval, its notification or the audit log.
//
// These are additive REST bodies with no schema-name field, versioned by the
// V1 type suffix, like the invite shapes. The approval wire shapes don't
// change.

// The bounds of a requested link (design §3.2, "What gets minted"): the
// clamps the AI-admin door puts on a link, at most five uses and at most
// seven days, never "never expires" and no landing channels.
const (
	// MaxMemberLinkRequestUses is the most uses a requested link may have,
	// and the number it has when the request names none.
	MaxMemberLinkRequestUses int64 = 5
	// MaxMemberLinkRequestExpirySeconds is the longest a requested link may
	// live, counted from the claim, and how long it lives when the request
	// names nothing: seven days.
	MaxMemberLinkRequestExpirySeconds int64 = 7 * 24 * 60 * 60
	// MinMemberLinkRequestExpirySeconds is the shortest: one hour, so a link
	// is not dead by the time it is handed over.
	MinMemberLinkRequestExpirySeconds int64 = 60 * 60
	// MaxMemberLinkRequestNoteChars is the longest note a requester may add
	// for the decider, in characters (code points).
	MaxMemberLinkRequestNoteChars = 500
	// MaxMemberLinkRequestsPerDay is how many requests one member may make in
	// any 24 hours; MaxOpenMemberLinkRequests how many may be open at once.
	MaxMemberLinkRequestsPerDay = 5
	MaxOpenMemberLinkRequests   = 1
)

// MemberLinkRequestState is where a request is. The vocabulary is closed and
// client-tolerant: a client shows a value it does not know by its value.
type MemberLinkRequestState string

const (
	// MemberLinkRequestPending: the approval awaits a decision (pending or
	// escalated).
	MemberLinkRequestPending MemberLinkRequestState = "pending"
	// MemberLinkRequestApproved: approved and not claimed yet; the requester
	// may claim the link within the claim window.
	MemberLinkRequestApproved MemberLinkRequestState = "approved"
	// MemberLinkRequestRefused: the approval resolved with any outcome but
	// approved.
	MemberLinkRequestRefused MemberLinkRequestState = "refused"
	// MemberLinkRequestExpired: the approval expired undecided, or an
	// approved request was not claimed within the claim window.
	MemberLinkRequestExpired MemberLinkRequestState = "expired"
	// MemberLinkRequestClaimed: the link was minted; InviteID names it.
	MemberLinkRequestClaimed MemberLinkRequestState = "claimed"
)

// Valid reports whether s is a recognized request state.
func (s MemberLinkRequestState) Valid() bool {
	switch s {
	case MemberLinkRequestPending, MemberLinkRequestApproved, MemberLinkRequestRefused,
		MemberLinkRequestExpired, MemberLinkRequestClaimed:
		return true
	default:
		return false
	}
}

// Error codes of member link requests (HTTP 409 unless said). A claim that
// cannot run is answered with the admin door's codes, which mean the same
// thing for a one-shot claim: approval_not_approved, approval_run_window_passed
// and approval_already_run.
const (
	// ErrorCodeLinkRequestsOff: the server names no link-request channel, so
	// requests are off.
	ErrorCodeLinkRequestsOff = "link_requests_off"
	// ErrorCodeLinkRequestNotNeeded: the caller holds make_member_links now
	// and should make the link directly.
	ErrorCodeLinkRequestNotNeeded = "link_request_not_needed"
	// ErrorCodeLinkRequestOpen: the caller already has an open request (one
	// awaiting a decision, or approved and not claimed), or has made the
	// most requests a day allows.
	ErrorCodeLinkRequestOpen = "link_request_open"
	// ErrorCodeLinkRequestNotFound (HTTP 404): no request of the caller's has
	// this id. Another member's request is answered the same, so ids are not
	// probed.
	ErrorCodeLinkRequestNotFound = "link_request_not_found"
)

// Audit actions of member link requests. None carries a code or its hash.
const (
	// AuditActionLinkRequested: actor the requester, subject the approval,
	// detail the request's id, channel and clamps, and the brake when one
	// was on.
	AuditActionLinkRequested = "link_requested"
	// AuditActionLinkRequestClaimed: actor the requester, subject the
	// approval, detail the request, the invite minted and its approver.
	AuditActionLinkRequestClaimed = "link_request_claimed"
	// AuditActionLinkRequestChannelSet: actor the writer of the join
	// settings, subject "server", detail the channel before and after (none
	// for no channel).
	AuditActionLinkRequestChannelSet = "link_request_channel_set"
)

// CreateMemberLinkRequestRequestV1 is the body of POST /v2/invites/requests.
// Every field is optional. Note is the requester's words to the decider, at
// most MaxMemberLinkRequestNoteChars characters of valid UTF-8 with no control
// character (it is quoted on one line of the approval's body, among lines the
// server composed). MaxUses is 1 to MaxMemberLinkRequestUses, that bound when
// absent; ExpiresInSeconds is how long the link lives after the claim,
// MinMemberLinkRequestExpirySeconds to MaxMemberLinkRequestExpirySeconds, that
// bound when absent. There is no field for landing channels, never_expires or
// the joiner's credential lifetime: a requested link has none of them (the
// joiner's credential gets the default lifetime). The server decodes the body
// strictly, so such a field is refused as unknown.
type CreateMemberLinkRequestRequestV1 struct {
	Note             string `json:"note,omitempty"`
	MaxUses          *int64 `json:"max_uses,omitempty"`
	ExpiresInSeconds *int64 `json:"expires_in_seconds,omitempty"`
}

// Validate reports whether the request is well formed.
func (r CreateMemberLinkRequestRequestV1) Validate() error {
	if !utf8.ValidString(r.Note) {
		return errors.New("schema: link request note is not valid UTF-8")
	}
	for _, c := range r.Note {
		if unicode.IsControl(c) {
			return fmt.Errorf("schema: link request note contains a control character (%U)", c)
		}
	}
	if n := utf8.RuneCountInString(r.Note); n > MaxMemberLinkRequestNoteChars {
		return fmt.Errorf("schema: link request note is %d characters, the most is %d", n, MaxMemberLinkRequestNoteChars)
	}
	if r.MaxUses != nil && (*r.MaxUses < 1 || *r.MaxUses > MaxMemberLinkRequestUses) {
		return fmt.Errorf("schema: link request max_uses must be between 1 and %d", MaxMemberLinkRequestUses)
	}
	if r.ExpiresInSeconds != nil && (*r.ExpiresInSeconds < MinMemberLinkRequestExpirySeconds || *r.ExpiresInSeconds > MaxMemberLinkRequestExpirySeconds) {
		return fmt.Errorf("schema: link request expires_in_seconds must be between %d and %d",
			MinMemberLinkRequestExpirySeconds, MaxMemberLinkRequestExpirySeconds)
	}
	return nil
}

// EffectiveMaxUses is the uses the link will have: MaxUses, or
// MaxMemberLinkRequestUses when absent.
func (r CreateMemberLinkRequestRequestV1) EffectiveMaxUses() int64 {
	if r.MaxUses != nil {
		return *r.MaxUses
	}
	return MaxMemberLinkRequestUses
}

// EffectiveExpiresInSeconds is how long the link will live after the claim:
// ExpiresInSeconds, or MaxMemberLinkRequestExpirySeconds when absent.
func (r CreateMemberLinkRequestRequestV1) EffectiveExpiresInSeconds() int64 {
	if r.ExpiresInSeconds != nil {
		return *r.ExpiresInSeconds
	}
	return MaxMemberLinkRequestExpirySeconds
}

// MemberLinkRequestV1 is one request, as its requester and a holder of
// manage_members see it, and the 201 answer of POST /v2/invites/requests. It
// never carries a code or its hash.
//
// MaxUses and ExpiresInSeconds are the stored clamps of the link the claim
// will mint. State says where the request is (MemberLinkRequestState);
// ApprovedBy names the approver once the request is approved, and ClaimedAt
// and InviteID are present once the link was minted. ClaimBy is the end of the
// claim window while the request is approved and unclaimed.
//
// RequesterBraked is true when the requester's may_invite brake was off at
// the time of the request (an operator took their links away): the decider is
// shown it before deciding. BrakedBy and BrakedByName name the operator, and
// BrakedAt says when, as the audit log recorded the brake; each is omitted
// when the log does not say (a brake set before the log recorded it).
type MemberLinkRequestV1 struct {
	ID               int64                  `json:"id"`
	ApprovalID       int64                  `json:"approval_id"`
	RequesterID      int64                  `json:"requester_id"`
	RequesterName    string                 `json:"requester_name"`
	ChannelID        int64                  `json:"channel_id"`
	Note             string                 `json:"note,omitempty"`
	MaxUses          int64                  `json:"max_uses"`
	ExpiresInSeconds int64                  `json:"expires_in_seconds"`
	State            MemberLinkRequestState `json:"state"`
	CreatedAt        Timestamp              `json:"created_at"`
	ApprovedBy       *int64                 `json:"approved_by,omitempty"`
	ClaimBy          *Timestamp             `json:"claim_by,omitempty"`
	ClaimedAt        *Timestamp             `json:"claimed_at,omitempty"`
	InviteID         *int64                 `json:"invite_id,omitempty"`
	RequesterBraked  bool                   `json:"requester_braked,omitempty"`
	BrakedBy         int64                  `json:"braked_by,omitempty"`
	BrakedByName     string                 `json:"braked_by_name,omitempty"`
	BrakedAt         *Timestamp             `json:"braked_at,omitempty"`
}

// MemberLinkRequestListV1 is the body of GET /v2/invites/requests: the
// caller's own requests, or every request for a holder of manage_members,
// newest first. RequestsOn says whether the server names a
// link-request channel now, so a client can say requests are off before the
// form is filled in. Requests is always a JSON array, never null.
type MemberLinkRequestListV1 struct {
	Requests   []MemberLinkRequestV1 `json:"requests"`
	RequestsOn bool                  `json:"requests_on"`
}

// ClaimMemberLinkRequestResponseV1 is the answer of POST
// /v2/invites/requests/{id}/claim: the request, now claimed, the link minted
// from it, and the link's code. The code is in this answer and nowhere else,
// once; the server sends it no-store.
type ClaimMemberLinkRequestResponseV1 struct {
	Request MemberLinkRequestV1 `json:"request"`
	Invite  InviteV2            `json:"invite"`
	Code    string              `json:"code"`
}
