package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// errAdminPayloadAuthored is the refusal of an approval create that carries
// the admin door's payload (F1 of #1328's review; ai-administrators §3.5.2).
const errAdminPayloadAuthored = "the payload schema conch.admin_action.v1 is the admin door's: no client may author it"

// adminPayloadAuthored reports whether a client-supplied approval payload
// claims to be the admin door's. Only the door composes it.
func adminPayloadAuthored(p *schema.Payload) bool {
	return p != nil && p.Schema == schema.AdminActionV1Name
}

// The action catalog (ai-administrators §3.3): every action an AI
// administrator may take, each one existing route with the permission it
// needs, its default gate and what it targets. The structural test
// (TestAdminCatalogMatchesRouteTable) keeps it honest against the route
// table: every pattern exists, an accessPermission route needs the
// catalog's permission, and no wrapper admits dispatch on a route outside it.

// adminBuildInput is what a builder has: the caller, the target with its
// current name, and the agent's params.
type adminBuildInput struct {
	caller adminCaller
	target *schema.AdminTargetV1
	params json.RawMessage
}

// adminTouches is what a built action touches beyond its target: the
// channels it changes (the approval channel is refused among them), the
// second entity of a channel-member action, and the params as clamped,
// which a gated action stores and shows.
type adminTouches struct {
	channels []int64
	member   int64
	params   json.RawMessage
}

type adminBuilder func(ctx context.Context, s *Server, in adminBuildInput) (adminRequest, adminTouches, *adminRefusal)

// adminCatalogEntry is one catalog row.
type adminCatalogEntry struct {
	action     schema.AdminAction
	pattern    string
	permission schema.Permission
	// decisionPermission, when set, requires the approving human and direct
	// operator callers to hold a stronger permission than the agent's.
	decisionPermission schema.Permission
	gate               schema.AdminGate
	target             schema.AdminTargetKind
	build              adminBuilder
	// changesTarget: the action changes the channel it targets, so it is
	// refused on the agent's approval channel (§3.5.6).
	changesTarget bool
	// refusedOnRoom: the store refuses the door this action on a temporary
	// room (issue #3235), so no approval is raised for one.
	refusedOnRoom bool
	// gatedWhen, when set, makes the gate per request (issue #2307, design
	// §3.3): gate is the gate of an ordinary request, and a request whose
	// built body makes gatedWhen true runs by approval instead (lifting a
	// brake; a member link that lands people in channels). It reads the body
	// the route will read, with the route's own typed decoder, so spelling
	// cannot make it see otherwise. The catalog lists such an entry as
	// approval, the stricter of the two.
	gatedWhen func(body json.RawMessage) bool
}

func (e adminCatalogEntry) operatorPermission() schema.Permission {
	if e.decisionPermission != "" {
		return e.decisionPermission
	}
	return e.permission
}

// adminActionDecisionPermission is the permission a human must hold now to
// decide an approval that gates action: the catalog entry's
// operatorPermission, not its agent permission. The store's admin_actions
// approval gate resolves through it (Store.OnAdminActionPermission; issues
// #2287, #2672). An action not in the catalog answers false, which the store
// refuses: fail closed.
func adminActionDecisionPermission(action string) (schema.Permission, bool) {
	e, ok := adminCatalogByAction[schema.AdminAction(action)]
	if !ok {
		return "", false
	}
	return e.operatorPermission(), true
}

// gateFor is the gate of one request, given its built body: gate, or
// approval when gatedWhen says the body is the gated kind.
func (e adminCatalogEntry) gateFor(body json.RawMessage) schema.AdminGate {
	if e.gatedWhen != nil && e.gatedWhen(body) {
		return approval
	}
	return e.gate
}

// listedGate is the gate the catalog shows: approval for an entry that is
// ever gated by request.
func (e adminCatalogEntry) listedGate() schema.AdminGate {
	if e.gatedWhen != nil {
		return approval
	}
	return e.gate
}

// decodeRouteBody decodes body as the routes of the invite and voice
// permissions do: strictly, one value, typed (so field names fold case and
// a later duplicate wins, as the route's decoder has it).
func decodeRouteBody(body json.RawMessage, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data")
	}
	return nil
}

// liftsVoiceBrake is gatedWhen for set_voice_permission: anything but a body
// the route reads as voice_allowed=false. A body the route would refuse is
// treated as lifting (fail closed: a refused gated request costs a decider
// nothing).
func liftsVoiceBrake(body json.RawMessage) bool {
	var b voicePermissionBody
	return decodeRouteBody(body, &b) != nil || b.VoiceAllowed
}

// liftsInviteBrake is gatedWhen for set_invite_permission, as above for
// may_invite. The route's body has a plain bool, so a missing field reads
// false there; here it is treated as lifting, which only gates more.
func liftsInviteBrake(body json.RawMessage) bool {
	var b schema.InvitePermissionRequestV1
	if decodeRouteBody(body, &b) != nil {
		return true
	}
	m, err := paramsObject(body)
	if err != nil {
		return true
	}
	present := false
	for k := range m {
		if strings.EqualFold(k, "may_invite") {
			present = true
		}
	}
	return b.MayInvite || !present
}

// widensByLanding is gatedWhen for create_member_link: a link that names
// landing channels lets whoever redeems it join them, private ones included,
// so it needs a decision; a plain member link does not. An unreadable body is
// gated.
func widensByLanding(body json.RawMessage) bool {
	if emptyParams(body) {
		return false
	}
	var req schema.CreateInviteRequestV2
	if err := decodeRouteBody(body, &req); err != nil {
		return true
	}
	return len(req.LandingChannels) > 0
}

const (
	direct   = schema.AdminGateDirect
	approval = schema.AdminGateApproval

	tPrincipal  = schema.AdminTargetPrincipal
	tChannel    = schema.AdminTargetChannel
	tCredential = schema.AdminTargetCredential
	tHook       = schema.AdminTargetHook
	tInvite     = schema.AdminTargetInvite
	tReport     = schema.AdminTargetReport

	pMembers  = schema.PermManageMembers
	pChannels = schema.PermManageChannels
	pLinks    = schema.PermMakeMemberLinks
	pSettings = schema.PermChangeServerSettings
	pAudit    = schema.PermReadAuditLog
)

// Member links an AI administrator makes are clamped (§3.3).
const (
	adminLinkMaxUses   = 5
	adminLinkMaxExpiry = 7 * 24 * time.Hour
)

var adminCatalog = []adminCatalogEntry{
	{action: schema.AdminActionListMembers, pattern: "GET /v1/principals", permission: pMembers, gate: direct,
		build: queryParams("kind", "role", "state", "invite_id", "guest", "name_prefix", "before", "limit")},
	{action: schema.AdminActionCreateMember, pattern: "POST /v0/principals", permission: pMembers, gate: direct, build: buildCreateMember},
	{action: schema.AdminActionRenameMember, pattern: "PUT /v1/principals/{id}/name", permission: pMembers, gate: direct, target: tPrincipal, build: passBody("")},
	{action: schema.AdminActionSetVoicePermission, pattern: "PUT /v1/principals/{id}/voice-permission", permission: pMembers, gate: direct, target: tPrincipal, build: passBody(""), gatedWhen: liftsVoiceBrake},
	{action: schema.AdminActionSetInvitePermission, pattern: "PUT /v1/principals/{id}/invite-permission", permission: pMembers, gate: direct, target: tPrincipal, build: passBody(""), gatedWhen: liftsInviteBrake},
	{action: schema.AdminActionDisableMember, pattern: "POST /v1/principals/{id}/disable", permission: pMembers, gate: approval, target: tPrincipal, build: noBody},
	{action: schema.AdminActionEnableMember, pattern: "POST /v1/principals/{id}/enable", permission: pMembers, gate: approval, target: tPrincipal, build: noBody},
	{action: schema.AdminActionHideMember, pattern: "POST /v1/principals/{id}/hide", permission: pMembers, gate: approval, target: tPrincipal, build: noBody},
	{action: schema.AdminActionListCredentials, pattern: "GET /v1/principals/{id}/credentials", permission: pMembers, gate: direct, target: tPrincipal, build: noBody},
	{action: schema.AdminActionRevokeCredential, pattern: "DELETE /v1/credentials/{credential_id}", permission: pMembers, gate: approval, target: tCredential, build: noBody},
	{action: schema.AdminActionRevokeAllCredentials, pattern: "POST /v1/principals/{id}/credentials/revoke-all", permission: pMembers, gate: approval, target: tPrincipal, build: noBody},
	{action: schema.AdminActionListHooks, pattern: "GET /v1/hooks", permission: pMembers, gate: direct, build: noBody},
	{action: schema.AdminActionRevokeHook, pattern: "DELETE /v1/hooks/{id}", permission: pMembers, gate: approval, target: tHook, build: noBody},

	{action: schema.AdminActionListChannels, pattern: "GET /v1/directory/channels", permission: pChannels, gate: direct, build: fixedQuery("scope=all")},
	{action: schema.AdminActionCreateChannel, pattern: "POST /v0/channels", permission: pChannels, gate: direct, build: passBody("")},
	{action: schema.AdminActionRenameChannel, pattern: "PUT /v1/channels/{id}/name", permission: pChannels, gate: direct, target: tChannel, build: buildRenameChannel, changesTarget: true},
	{action: schema.AdminActionSetChannelDefault, pattern: "PUT /v1/channels/{id}/settings", permission: pChannels, gate: direct, target: tChannel, build: onlyFields("default"), changesTarget: true},
	{action: schema.AdminActionSetChannelVisibility, pattern: "PUT /v1/channels/{id}/settings", permission: pChannels, gate: approval, target: tChannel, build: onlyFields("visibility"), changesTarget: true},
	{action: schema.AdminActionArchiveChannel, pattern: "PUT /v1/channels/{id}/settings", permission: pChannels, gate: approval, target: tChannel, build: fixedBody(`{"archived":true}`), changesTarget: true},
	{action: schema.AdminActionRestoreChannel, pattern: "PUT /v1/channels/{id}/settings", permission: pChannels, gate: direct, target: tChannel, build: fixedBody(`{"archived":false}`), changesTarget: true},
	{action: schema.AdminActionListChannelMembers, pattern: "GET /v1/channels/{channel}/members", permission: pChannels, gate: direct, target: tChannel, build: noBody},
	{action: schema.AdminActionAddChannelMember, pattern: "POST /v1/channels/{channel}/members", permission: pChannels, gate: direct, target: tChannel, build: buildAddChannelMember, changesTarget: true},
	{action: schema.AdminActionRemoveChannelMember, pattern: "DELETE /v1/channels/{channel}/members/{principal_id}", permission: pChannels, gate: approval, target: tChannel, build: buildMemberPath(false), changesTarget: true},
	{action: schema.AdminActionSetChannelMemberRights, pattern: "PUT /v1/channels/{channel}/members/{principal_id}", permission: pChannels, gate: approval, target: tChannel, build: buildMemberPath(true), changesTarget: true},

	{action: schema.AdminActionCreateMemberLink, pattern: "POST /v2/invites", permission: pLinks, gate: direct, build: buildMemberLink, gatedWhen: widensByLanding},
	{action: schema.AdminActionListMemberLinks, pattern: "GET /v2/invites", permission: pMembers, gate: direct, build: noBody},
	{action: schema.AdminActionCloseMemberLink, pattern: "DELETE /v1/invites/{id}", permission: pMembers, gate: direct, target: tInvite, build: noBody},
	{action: schema.AdminActionListLinkJoiners, pattern: "GET /v2/invites/{id}/joiners", permission: pMembers, gate: direct, target: tInvite, build: noBody},
	{action: schema.AdminActionDisableLinkJoiners, pattern: "POST /v1/invites/{id}/disable-joiners", permission: pMembers, gate: approval, target: tInvite, build: passBody("{}")},
	{action: schema.AdminActionDisableInvitees, pattern: "POST /v1/principals/{id}/disable-invitees", permission: pMembers, gate: approval, target: tPrincipal, build: passBody("{}")},
	{action: schema.AdminActionPauseInvites, pattern: "PUT /v1/invites/settings", permission: pMembers, gate: direct, build: fixedBody(`{"paused":true}`)},
	{action: schema.AdminActionResumeInvites, pattern: "PUT /v1/invites/settings", permission: pMembers, gate: approval, build: fixedBody(`{"paused":false}`)},

	{action: schema.AdminActionGetJoinSettings, pattern: "GET /v1/join/settings", permission: pSettings, gate: direct, build: noBody},
	{action: schema.AdminActionSetJoinSettings, pattern: "PUT /v1/join/settings", permission: pSettings, gate: approval, build: buildJoinSettings},
	{action: schema.AdminActionGetPermissions, pattern: "GET /v1/permissions", permission: pSettings, gate: direct, build: noBody},
	{action: schema.AdminActionSetPermissions, pattern: "PUT /v1/permissions", permission: pSettings, gate: approval, build: buildSetPermissions},

	{action: schema.AdminActionListReports, pattern: "GET /v1/reports", permission: pMembers, gate: direct, build: queryParams("limit")},
	{action: schema.AdminActionGetReport, pattern: "GET /v1/reports/{id}", permission: pMembers, gate: direct, target: tReport, build: noBody},
	{action: schema.AdminActionUpdateReport, pattern: "PUT /v1/reports/{id}", permission: pMembers, gate: direct, target: tReport, build: passBody("")},

	{action: schema.AdminActionExportAudit, pattern: "GET /v1/audit", permission: pAudit, gate: direct, build: queryParams("after", "limit")},

	// Channel entry bans (moderation M3, issue #851; #849 Q4). The list is a
	// read; a ban removes a person from the channel and keeps them out, so it
	// is gated, and so is lifting one. Both name the member in params, as the
	// member actions do, and carry no body: a ban has no reason or expiry.
	// The route's own rules are not relaxed for the agent: the store gives it
	// operator standing only where it holds manage_channels, and an owner is
	// out of an operator's reach. A temporary room's bans are neither listed
	// nor lifted here (issue #3235); banning from one and removing someone
	// from one work as in any channel.
	{action: schema.AdminActionListChannelBans, pattern: "GET /v1/channels/{channel}/bans", permission: pChannels, gate: direct, target: tChannel, build: noBody, refusedOnRoom: true},
	{action: schema.AdminActionBanChannelMember, pattern: "PUT /v1/channels/{channel}/bans/{principal_id}", permission: pChannels, gate: approval, target: tChannel, build: buildMemberPath(false), changesTarget: true},
	{action: schema.AdminActionUnbanChannelMember, pattern: "DELETE /v1/channels/{channel}/bans/{principal_id}", permission: pChannels, gate: approval, target: tChannel, build: buildMemberPath(false), changesTarget: true, refusedOnRoom: true},

	// A channel's topic (issue #1523, docs/design/channel-topic.md §4.3):
	// direct, as rename_channel is. The route's own standing check is not
	// relaxed for the agent: the store gives it operator standing only where
	// it holds manage_channels, and the route's write-rate bound (#1667)
	// applies to the agent as to anyone.
	{action: schema.AdminActionSetChannelTopic, pattern: "PUT /v1/channels/{id}/topic", permission: pChannels, gate: direct, target: tChannel, build: buildSetChannelTopic, changesTarget: true},
	{action: schema.AdminActionRemoveMessage, pattern: "DELETE /v2/channels/{channel}/messages/{message_id}", permission: pChannels, gate: approval, target: tChannel, build: buildRemoveMessage, changesTarget: true},
	{action: schema.AdminActionListRecoveryRequests, pattern: "GET /v1/password/recovery/requests", permission: pMembers,
		decisionPermission: schema.PermActAsMembers, gate: approval, build: noBody},
	{action: schema.AdminActionIssueRecoveryResetLink, pattern: "POST /v1/password/recovery/requests/{id}/issue", permission: pMembers,
		decisionPermission: schema.PermActAsMembers, gate: approval, target: schema.AdminTargetRecoveryRequest, build: noBody},
	{action: schema.AdminActionSetChannelPosting, pattern: "PUT /v1/channels/{id}/settings", permission: pChannels, gate: approval, target: tChannel, build: buildSetChannelPosting, changesTarget: true},

	// The permission audit view (issue #3272): export_audit's gate and
	// permission, as the view's rows are the export's, narrowed. The route
	// validates category, before and limit and writes permission_audit_viewed
	// under its own throttle, the agent as actor; the door adds nothing.
	{action: schema.AdminActionReadPermissionAudit, pattern: "GET /v1/audit/permissions", permission: pAudit, gate: direct, build: queryParams("category", "before", "limit")},
}

// adminCatalogByAction indexes adminCatalog.
var adminCatalogByAction = func() map[schema.AdminAction]adminCatalogEntry {
	m := make(map[schema.AdminAction]adminCatalogEntry, len(adminCatalog))
	for _, e := range adminCatalog {
		m[e.action] = e
	}
	return m
}()

// adminCatalogPatterns is every route pattern the catalog dispatches.
var adminCatalogPatterns = func() map[string]bool {
	m := make(map[string]bool, len(adminCatalog))
	for _, e := range adminCatalog {
		m[e.pattern] = true
	}
	return m
}()

func badParams(action schema.AdminAction, why string) *adminRefusal {
	return doorRefuse(http.StatusBadRequest, "invalid_request", fmt.Sprintf("%s: %s", action, why))
}

// entryOf is the catalog row a builder is building for.
func entryOf(ctx context.Context) adminCatalogEntry {
	e, _ := ctx.Value(adminBuildingKey{}).(adminCatalogEntry)
	return e
}

type adminBuildingKey struct{}

// fillPath fills the pattern's path parameters: {channel} with the target
// channel's name, {principal_id} or {message_id} with the secondary id,
// and any other with the target's id.
func fillPath(pattern string, target *schema.AdminTargetV1, secondaryID int64) (method, path string) {
	method, path, _ = strings.Cut(pattern, " ")
	for {
		i := strings.Index(path, "{")
		if i < 0 {
			return method, path
		}
		j := strings.Index(path[i:], "}")
		name := path[i+1 : i+j]
		val := ""
		switch {
		case name == "channel" && target != nil:
			val = url.PathEscape(target.Name)
		case name == "principal_id" || name == "message_id":
			val = strconv.FormatInt(secondaryID, 10)
		case target != nil:
			val = strconv.FormatInt(target.ID, 10)
		}
		path = path[:i] + val + path[i+j+1:]
	}
}

// canonicalJSON re-encodes a JSON value: keys sorted, exact duplicates
// collapsed to the last (as the route's decoder takes them), numbers kept as
// written. What the decider is shown, what is stored and what runs are these
// same bytes (security review of #1339). Two different keys of one object
// that are one key under case folding, at any depth, are refused (issue
// #3201): the route's decoder would read them as one field, the last
// winning, while the decider was shown both.
func canonicalJSON(raw json.RawMessage) (json.RawMessage, error) {
	if a, b, ok := paramKeyCollision(raw); ok {
		return nil, fmt.Errorf("keys %q and %q differ only in case", a, b)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, errors.New("trailing data")
	}
	return json.Marshal(v)
}

// paramKeyCollision reports the first two different keys of one object in
// raw, at any depth, that are equal under the case folding encoding/json
// uses to match a struct field (bytes.EqualFold, so "Value" and "value", or
// "kind" and "\u212aind" with the Kelvin sign). The route's decoder would
// take them as one field, the last in the document winning, so a decider
// shown both could not tell which applies (issue #3201). Exact duplicates are
// not a collision: canonicalJSON collapses them before the decider sees the
// body. raw that is not one JSON value reports none: the builder refuses it,
// as it always has.
//
// It reads tokens with an explicit stack, not recursion, so a deeply nested
// body costs memory in proportion to its size and no goroutine stack.
func paramKeyCollision(raw json.RawMessage) (first, second string, found bool) {
	type frame struct {
		object  bool
		wantKey bool
		seen    map[string]string // folded key to the key as written
	}
	if !json.Valid(raw) {
		return "", "", false
	}
	var stack []*frame
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	for {
		tok, err := dec.Token()
		if err != nil {
			// io.EOF at the end: raw is one valid value.
			return "", "", false
		}
		var top *frame
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		if top != nil && top.object && top.wantKey {
			if key, ok := tok.(string); ok {
				folded := string(foldJSONKey(key))
				if prev, dup := top.seen[folded]; dup && prev != key {
					return prev, key, true
				}
				top.seen[folded] = key
				top.wantKey = false
				continue
			}
		}
		ended := false
		switch tok {
		case json.Delim('{'):
			stack = append(stack, &frame{object: true, wantKey: true, seen: map[string]string{}})
		case json.Delim('['):
			stack = append(stack, &frame{})
		case json.Delim('}'), json.Delim(']'):
			stack = stack[:len(stack)-1]
			ended = true
		default:
			ended = true
		}
		if ended && len(stack) > 0 {
			if parent := stack[len(stack)-1]; parent.object {
				parent.wantKey = true
			}
		}
	}
}

// foldJSONKey folds a key as encoding/json's foldName does: ASCII letters to
// upper case, any other rune to the smallest rune of its case-fold orbit, so
// foldJSONKey(x) == foldJSONKey(y) exactly when bytes.EqualFold(x, y).
func foldJSONKey(key string) []byte {
	out := make([]byte, 0, len(key))
	for i := 0; i < len(key); {
		if c := key[i]; c < utf8.RuneSelf {
			if 'a' <= c && c <= 'z' {
				c -= 'a' - 'A'
			}
			out = append(out, c)
			i++
			continue
		}
		r, n := utf8.DecodeRuneInString(key[i:])
		i += n
		for {
			r2 := unicode.SimpleFold(r)
			if r2 <= r {
				r = r2
				break
			}
			r = r2
		}
		out = utf8.AppendRune(out, r)
	}
	return out
}

func emptyParams(p json.RawMessage) bool {
	t := bytes.TrimSpace(p)
	return len(t) == 0 || bytes.Equal(t, []byte("{}")) || bytes.Equal(t, []byte("null"))
}

// paramsObject decodes params as one JSON object; nil for none.
func paramsObject(p json.RawMessage) (map[string]json.RawMessage, error) {
	if emptyParams(p) {
		return nil, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(p, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func targetChannels(in adminBuildInput) []int64 {
	if in.target != nil && in.target.Kind == schema.AdminTargetChannel {
		return []int64{in.target.ID}
	}
	return nil
}

// noBody: the route reads no body, and the action takes no params.
func noBody(ctx context.Context, _ *Server, in adminBuildInput) (adminRequest, adminTouches, *adminRefusal) {
	e := entryOf(ctx)
	if !emptyParams(in.params) {
		return adminRequest{}, adminTouches{}, badParams(e.action, "takes no params")
	}
	method, path := fillPath(e.pattern, in.target, 0)
	return adminRequest{method: method, path: path}, adminTouches{channels: touchedIf(e, in)}, nil
}

func touchedIf(e adminCatalogEntry, in adminBuildInput) []int64 {
	if e.changesTarget {
		return targetChannels(in)
	}
	return nil
}

// passBody: the params are the route's body, verbatim; the route's strict
// decoding refuses what it does not take. def is the body when there are no
// params ("" sends none).
func passBody(def string) adminBuilder {
	return func(ctx context.Context, _ *Server, in adminBuildInput) (adminRequest, adminTouches, *adminRefusal) {
		e := entryOf(ctx)
		method, path := fillPath(e.pattern, in.target, 0)
		body := []byte(def)
		var stored json.RawMessage
		if !emptyParams(in.params) {
			if _, err := paramsObject(in.params); err != nil {
				return adminRequest{}, adminTouches{}, badParams(e.action, "params must be a JSON object")
			}
			canon, err := canonicalJSON(in.params)
			if err != nil {
				return adminRequest{}, adminTouches{}, badParams(e.action, "params must be a JSON object")
			}
			body, stored = canon, canon
		}
		if len(body) == 0 {
			body = nil
		}
		return adminRequest{method: method, path: path, body: body}, adminTouches{channels: touchedIf(e, in), params: stored}, nil
	}
}

// fixedBody: the action is the route with this body, and takes no params.
func fixedBody(body string) adminBuilder {
	return func(ctx context.Context, _ *Server, in adminBuildInput) (adminRequest, adminTouches, *adminRefusal) {
		e := entryOf(ctx)
		if !emptyParams(in.params) {
			return adminRequest{}, adminTouches{}, badParams(e.action, "takes no params")
		}
		method, path := fillPath(e.pattern, in.target, 0)
		return adminRequest{method: method, path: path, body: []byte(body)}, adminTouches{channels: touchedIf(e, in)}, nil
	}
}

// fixedQuery: the route with this query, and no params.
func fixedQuery(query string) adminBuilder {
	return func(ctx context.Context, _ *Server, in adminBuildInput) (adminRequest, adminTouches, *adminRefusal) {
		e := entryOf(ctx)
		if !emptyParams(in.params) {
			return adminRequest{}, adminTouches{}, badParams(e.action, "takes no params")
		}
		method, path := fillPath(e.pattern, in.target, 0)
		return adminRequest{method: method, path: path, query: query}, adminTouches{}, nil
	}
}

// queryParams: the params are the route's query parameters, only those
// named, each a string, number or boolean.
func queryParams(allowed ...string) adminBuilder {
	return func(ctx context.Context, _ *Server, in adminBuildInput) (adminRequest, adminTouches, *adminRefusal) {
		e := entryOf(ctx)
		m, err := paramsObject(in.params)
		if err != nil {
			return adminRequest{}, adminTouches{}, badParams(e.action, "params must be a JSON object")
		}
		q := url.Values{}
		for k, raw := range m {
			if !slices.Contains(allowed, k) {
				return adminRequest{}, adminTouches{}, badParams(e.action, fmt.Sprintf("unknown param %q; it takes %s", k, strings.Join(allowed, ", ")))
			}
			var v any
			if err := json.Unmarshal(raw, &v); err != nil {
				return adminRequest{}, adminTouches{}, badParams(e.action, fmt.Sprintf("param %q is not JSON", k))
			}
			switch x := v.(type) {
			case string:
				q.Set(k, x)
			case float64:
				q.Set(k, strconv.FormatFloat(x, 'f', -1, 64))
			case bool:
				q.Set(k, strconv.FormatBool(x))
			default:
				return adminRequest{}, adminTouches{}, badParams(e.action, fmt.Sprintf("param %q must be a string, number or boolean", k))
			}
		}
		method, path := fillPath(e.pattern, in.target, 0)
		var stored json.RawMessage
		if len(m) > 0 {
			stored, _ = json.Marshal(m)
		}
		return adminRequest{method: method, path: path, query: q.Encode()}, adminTouches{params: stored}, nil
	}
}

// onlyFields: the params may carry only the named fields of the route's
// body (channel settings: one action per field, each with its own gate).
func onlyFields(fields ...string) adminBuilder {
	return func(ctx context.Context, _ *Server, in adminBuildInput) (adminRequest, adminTouches, *adminRefusal) {
		e := entryOf(ctx)
		m, err := paramsObject(in.params)
		if err != nil {
			return adminRequest{}, adminTouches{}, badParams(e.action, "params must be a JSON object")
		}
		if len(m) == 0 {
			return adminRequest{}, adminTouches{}, badParams(e.action, "needs "+strings.Join(fields, ", "))
		}
		for k := range m {
			if !slices.Contains(fields, k) {
				return adminRequest{}, adminTouches{}, badParams(e.action, fmt.Sprintf("takes only %s", strings.Join(fields, ", ")))
			}
		}
		method, path := fillPath(e.pattern, in.target, 0)
		canon, err := json.Marshal(m)
		if err != nil {
			return adminRequest{}, adminTouches{}, badParams(e.action, "params must be a JSON object")
		}
		return adminRequest{method: method, path: path, body: canon}, adminTouches{channels: touchedIf(e, in), params: canon}, nil
	}
}

// buildCreateMember: a person, always; an agent never creates an agent
// (§3.3), so the params are {name} and kind is the dispatcher's.
func buildCreateMember(ctx context.Context, _ *Server, in adminBuildInput) (adminRequest, adminTouches, *adminRefusal) {
	e := entryOf(ctx)
	var p struct {
		Name string `json:"name"`
	}
	dec := json.NewDecoder(bytes.NewReader(in.params))
	dec.DisallowUnknownFields()
	if emptyParams(in.params) || dec.Decode(&p) != nil {
		return adminRequest{}, adminTouches{}, badParams(e.action, `params are {"name": ...}; the kind is always human`)
	}
	body, _ := json.Marshal(schema.CreatePrincipalRequest{Kind: schema.PrincipalHuman, Name: p.Name})
	stored, _ := json.Marshal(p)
	return adminRequest{method: http.MethodPost, path: "/v0/principals", body: body}, adminTouches{params: stored}, nil
}

// buildRenameChannel: {name}; the route's "from" is the name the server read
// for the target, so a rename races nothing the decider did not see.
func buildRenameChannel(ctx context.Context, _ *Server, in adminBuildInput) (adminRequest, adminTouches, *adminRefusal) {
	e := entryOf(ctx)
	var p struct {
		Name string `json:"name"`
	}
	dec := json.NewDecoder(bytes.NewReader(in.params))
	dec.DisallowUnknownFields()
	if emptyParams(in.params) || dec.Decode(&p) != nil || p.Name == "" {
		return adminRequest{}, adminTouches{}, badParams(e.action, `params are {"name": ...}`)
	}
	body, _ := json.Marshal(schema.RenameChannelRequestV1{Name: p.Name, From: in.target.Name})
	method, path := fillPath(e.pattern, in.target, 0)
	stored, _ := json.Marshal(p)
	return adminRequest{method: method, path: path, body: body}, adminTouches{channels: targetChannels(in), params: stored}, nil
}

// buildSetChannelTopic: {topic}, "" clearing it. The field is required, so an
// agent that sends {} has not asked to clear the topic by accident. The topic
// is validated here, so a bad one is refused at submit with the door's own
// answer, and because the store does not check it (security review of
// #1531): a caller of the store must.
func buildSetChannelTopic(ctx context.Context, _ *Server, in adminBuildInput) (adminRequest, adminTouches, *adminRefusal) {
	e := entryOf(ctx)
	var p struct {
		Topic *string `json:"topic"`
	}
	dec := json.NewDecoder(bytes.NewReader(in.params))
	dec.DisallowUnknownFields()
	if emptyParams(in.params) || dec.Decode(&p) != nil || p.Topic == nil {
		return adminRequest{}, adminTouches{}, badParams(e.action, `params are {"topic": ...}; "" clears it`)
	}
	req := schema.SetChannelTopicRequestV1{Topic: *p.Topic}
	if err := req.Validate(); err != nil {
		return adminRequest{}, adminTouches{}, badParams(e.action, err.Error())
	}
	body, _ := json.Marshal(req)
	method, path := fillPath(e.pattern, in.target, 0)
	stored, _ := json.Marshal(req)
	return adminRequest{method: method, path: path, body: body}, adminTouches{channels: targetChannels(in), params: stored}, nil
}

// buildSetChannelPosting validates and stores the exact mode the human will approve.
func buildSetChannelPosting(ctx context.Context, _ *Server, in adminBuildInput) (adminRequest, adminTouches, *adminRefusal) {
	e := entryOf(ctx)
	var req schema.ChannelSettingsRequestV1
	dec := json.NewDecoder(bytes.NewReader(in.params))
	dec.DisallowUnknownFields()
	if emptyParams(in.params) || dec.Decode(&req) != nil || req.Posting == nil || !req.Posting.Valid() {
		return adminRequest{}, adminTouches{}, badParams(e.action, "posting must be everyone or managers")
	}
	// Reject even null legacy fields so the action takes only posting.
	fields, err := paramsObject(in.params)
	if err != nil || len(fields) != 1 {
		return adminRequest{}, adminTouches{}, badParams(e.action, "takes only posting")
	}
	body, _ := json.Marshal(req)
	method, path := fillPath(e.pattern, in.target, 0)
	return adminRequest{method: method, path: path, body: body}, adminTouches{channels: targetChannels(in), params: body}, nil
}

// memberParams is a channel-member action's params: the member, and for
// set_channel_member_rights the rights.
type memberParams struct {
	PrincipalID int64 `json:"principal_id"`
	CanDecide   *bool `json:"can_decide,omitempty"`
	Manages     *bool `json:"manages,omitempty"`
}

func decodeMemberParams(e adminCatalogEntry, raw json.RawMessage, rights bool) (memberParams, *adminRefusal) {
	var p memberParams
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	want := `{"principal_id": N}`
	if rights {
		want = `{"principal_id": N, "can_decide"?: bool, "manages"?: bool}`
	}
	if emptyParams(raw) || dec.Decode(&p) != nil || p.PrincipalID <= 0 {
		return p, badParams(e.action, "params are "+want)
	}
	if !rights && (p.CanDecide != nil || p.Manages != nil) {
		return p, badParams(e.action, "params are "+want+"; rights change only by set_channel_member_rights")
	}
	if rights && p.CanDecide == nil && p.Manages == nil {
		return p, badParams(e.action, "needs can_decide or manages")
	}
	return p, nil
}

// buildAddChannelMember: {principal_id}. The dispatched body names the
// member and nothing else: can_decide and manages are never in it, so an
// added member does not decide (§3.5.4 wall 3).
func buildAddChannelMember(ctx context.Context, _ *Server, in adminBuildInput) (adminRequest, adminTouches, *adminRefusal) {
	e := entryOf(ctx)
	p, r := decodeMemberParams(e, in.params, false)
	if r != nil {
		return adminRequest{}, adminTouches{}, r
	}
	// Only the member: Name and CanDecide stay empty and are omitted.
	body, _ := json.Marshal(schema.AddChannelMemberRequestV1{ID: p.PrincipalID})
	method, path := fillPath(e.pattern, in.target, 0)
	stored, _ := json.Marshal(p)
	return adminRequest{method: method, path: path, body: body}, adminTouches{channels: targetChannels(in), member: p.PrincipalID, params: stored}, nil
}

// buildMemberPath: the member in the path; for the rights action the rights
// are the body.
func buildMemberPath(rights bool) adminBuilder {
	return func(ctx context.Context, _ *Server, in adminBuildInput) (adminRequest, adminTouches, *adminRefusal) {
		e := entryOf(ctx)
		p, r := decodeMemberParams(e, in.params, rights)
		if r != nil {
			return adminRequest{}, adminTouches{}, r
		}
		method, path := fillPath(e.pattern, in.target, p.PrincipalID)
		var body []byte
		if rights {
			// A person's approval is the confirmation (issue #3160): a join
			// on standing through set_channel_member_rights on a
			// Private-profile server runs once approved, announced and
			// audited like any add on standing. It is confirmed only when
			// this caller's submit raises an approval (adminCaller.gated:
			// an agent, never a human at the door, who is gated by nothing
			// and so must confirm as on the REST route; the entry has no
			// per-request gate, so no body is needed to decide it). A run
			// that executes no approval confirms nothing.
			body, _ = json.Marshal(schema.PutChannelMemberRequestV1{CanDecide: p.CanDecide, Manages: p.Manages,
				ConfirmOperatorStanding: in.caller.gated(e, nil)})
		}
		stored, _ := json.Marshal(p)
		return adminRequest{method: method, path: path, body: body}, adminTouches{channels: targetChannels(in), member: p.PrincipalID, params: stored}, nil
	}
}

// buildRemoveMessage binds the channel and the message ID with no route body.
func buildRemoveMessage(ctx context.Context, _ *Server, in adminBuildInput) (adminRequest, adminTouches, *adminRefusal) {
	e := entryOf(ctx)
	var p schema.RemoveMessageParamsV1
	dec := json.NewDecoder(bytes.NewReader(in.params))
	dec.DisallowUnknownFields()
	if dec.Decode(&p) != nil || p.MessageID <= 0 {
		return adminRequest{}, adminTouches{}, badParams(e.action, "params must contain only a positive message_id")
	}
	method, path := fillPath(e.pattern, in.target, p.MessageID)
	stored, _ := json.Marshal(p)
	return adminRequest{method: method, path: path}, adminTouches{channels: touchedIf(e, in), params: stored}, nil
}

// buildMemberLink clamps the link (§3.3): a member link, at most five uses
// (five when unsaid), expiring within seven days (seven when unsaid), never
// "never expires", landing only in channels the agent may add to and never
// its approval channel. The store ties the link to the agent as maker.
func buildMemberLink(ctx context.Context, s *Server, in adminBuildInput) (adminRequest, adminTouches, *adminRefusal) {
	e := entryOf(ctx)
	var req schema.CreateInviteRequestV2
	if !emptyParams(in.params) {
		dec := json.NewDecoder(bytes.NewReader(in.params))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			return adminRequest{}, adminTouches{}, badParams(e.action, "params must be a CreateInviteRequestV2")
		}
	}
	if req.Kind != "" && req.Kind != schema.InviteKindMember {
		return adminRequest{}, adminTouches{}, badParams(e.action, "an AI administrator makes member links only")
	}
	req.Kind = schema.InviteKindMember
	if req.NeverExpires {
		return adminRequest{}, adminTouches{}, badParams(e.action, "an AI administrator's link always expires, within 7 days")
	}
	limit := s.now().Add(adminLinkMaxExpiry)
	if req.ExpiresAt == nil || req.ExpiresAt.Time().After(limit) {
		t := schema.NewTimestamp(limit)
		req.ExpiresAt = &t
	}
	if req.MaxUses == nil || *req.MaxUses > adminLinkMaxUses {
		n := int64(adminLinkMaxUses)
		req.MaxUses = &n
	}
	var touched []int64
	for _, name := range req.LandingChannels {
		ch, err := s.store.ChannelByName(ctx, name)
		if errors.Is(err, store.ErrNotFound) {
			continue // the route answers channel_not_found
		}
		if err != nil {
			return adminRequest{}, adminTouches{}, doorRefuse(http.StatusInternalServerError, errInternal.Code, errInternal.Message)
		}
		touched = append(touched, ch.ID)
	}
	body, err := json.Marshal(req)
	if err != nil {
		return adminRequest{}, adminTouches{}, doorRefuse(http.StatusInternalServerError, errInternal.Code, errInternal.Message)
	}
	return adminRequest{method: http.MethodPost, path: "/v2/invites", body: body}, adminTouches{channels: touched, params: body}, nil
}

// buildSetPermissions is set_permissions: the route's body, as passBody
// gives it, except that a profile choice is stored as the profile's name
// and its expansion (profile_values, store.MemberProfileValues), so what a
// decider sees is what is applied. The run sends both, and the route
// refuses it as stale if the profile's table changed since the request was
// raised (ADR-014 amendment B6-A). A preset, which chooses the nearest
// profile (D-B6-2), passes as it is: stored as the profile by name it would
// turn create_temporary_rooms on, which a request naming a preset never
// does (D-B3-7). Params that are not one PutPermissionsRequestV1 pass as
// they are, and the route refuses them.
func buildSetPermissions(ctx context.Context, s *Server, in adminBuildInput) (adminRequest, adminTouches, *adminRefusal) {
	pass := passBody("")
	if emptyParams(in.params) {
		return pass(ctx, s, in)
	}
	var req schema.PutPermissionsRequestV1
	if decodeRouteBody(in.params, &req) != nil {
		return pass(ctx, s, in)
	}
	profile := req.Profile
	values, ok := store.MemberProfileValues(profile)
	if !ok || req.ProfileValues != nil || req.Preset != "" {
		return pass(ctx, s, in)
	}
	req.Profile, req.Preset, req.ProfileValues = profile, "", &values
	raw, err := json.Marshal(req)
	if err != nil {
		return adminRequest{}, adminTouches{}, doorRefuse(http.StatusInternalServerError, errInternal.Code, errInternal.Message)
	}
	canon, err := canonicalJSON(raw)
	if err != nil {
		return adminRequest{}, adminTouches{}, doorRefuse(http.StatusInternalServerError, errInternal.Code, errInternal.Message)
	}
	return adminRequest{method: http.MethodPut, path: "/v1/permissions", body: canon}, adminTouches{params: canon}, nil
}

// buildJoinSettings passes the body, refusing the approval channel among
// open_channels.
func buildJoinSettings(ctx context.Context, s *Server, in adminBuildInput) (adminRequest, adminTouches, *adminRefusal) {
	e := entryOf(ctx)
	if emptyParams(in.params) {
		return adminRequest{}, adminTouches{}, badParams(e.action, "needs at least one setting")
	}
	var req schema.PutJoinSettingsRequestV1
	dec := json.NewDecoder(bytes.NewReader(in.params))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return adminRequest{}, adminTouches{}, badParams(e.action, "params must be a PutJoinSettingsRequestV1")
	}
	var touched []int64
	if req.OpenChannels != nil {
		for _, name := range *req.OpenChannels {
			ch, err := s.store.ChannelByName(ctx, name)
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return adminRequest{}, adminTouches{}, doorRefuse(http.StatusInternalServerError, errInternal.Code, errInternal.Message)
			}
			touched = append(touched, ch.ID)
		}
	}
	canon, err := canonicalJSON(in.params)
	if err != nil {
		return adminRequest{}, adminTouches{}, badParams(e.action, "params must be a PutJoinSettingsRequestV1")
	}
	return adminRequest{method: http.MethodPut, path: "/v1/join/settings", body: canon}, adminTouches{channels: touched, params: canon}, nil
}
