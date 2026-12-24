package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// The AI administrator's phase (issue #1330, docs/design/ai-administrators.md
// §3.4): an agent of B's the owner granted every agent-grantable permission
// is refused on every administrative route it calls directly, exactly as B's
// ungranted agent is, and through the admin door its catalog's reads answer.

// disableThrough is the door's request to disable principal id.
func disableThrough(id int64) schema.SubmitAdminActionRequestV1 {
	return schema.SubmitAdminActionRequestV1{Action: schema.AdminActionDisableMember,
		Target: &schema.AdminTargetV1{Kind: schema.AdminTargetPrincipal, ID: id}}
}

func listUploadStorage(name string) schema.SubmitAdminActionRequestV1 {
	return schema.SubmitAdminActionRequestV1{Action: schema.AdminActionListMembers,
		Params: json.RawMessage(fmt.Sprintf(`{"name_prefix":%q}`, name))}
}

// adminClassRoute finds the administrative routes of routes.go: the
// permission, operator, owner and channel-manager classes.
var adminClassRoute = regexp.MustCompile(`\brt\("((?:GET|POST|PUT|DELETE) /[^"]*)",\s*access(?:Permission|Operator|Owner|ChannelManager)\b`)

func (w *world) aiAdminPhase() (direct, door int, err error) {
	admin, err := w.newAgent(w.bName("admin"), w.b)
	if err != nil {
		return 0, 0, err
	}
	var grant []schema.Permission
	for _, p := range schema.Permissions {
		if p.AgentGrantable() {
			grant = append(grant, p)
		}
	}
	// The approval channel is the owner's own: its deciders must hold
	// manage_members (issue #2307), which B's members do not.
	var approvals schema.CreateChannelResponse
	if err := w.op.call(http.MethodPost, "/v0/channels", schema.CreateChannelRequest{Name: w.bName("ai-approvals")}, &approvals); err != nil {
		return 0, 0, fmt.Errorf("the approval channel: %w", err)
	}
	req := schema.PutAgentManifestRequestV1{DisplayName: admin.name, Tier: schema.AgentTierA, Capabilities: schema.Capabilities(),
		Channels:    []schema.ChannelGrant{{ChannelID: approvals.Channel.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead, schema.ChannelPermissionPost}}},
		Permissions: grant, Admin: &schema.AgentAdminV1{ApprovalChannelID: approvals.Channel.ID}}
	if err := w.op.call(http.MethodPut, fmt.Sprintf("/v1/principals/%d/manifest", admin.id), req, nil); err != nil {
		return 0, 0, fmt.Errorf("the owner's grant: %w", err)
	}
	// Ungranted again at the end, so the phases after see the world as it was.
	defer func() {
		req.Permissions, req.Admin = nil, nil
		if rerr := w.op.call(http.MethodPut, fmt.Sprintf("/v1/principals/%d/manifest", admin.id), req, nil); rerr != nil && err == nil {
			err = fmt.Errorf("revoking the grant: %w", rerr)
		}
	}()

	src, err := os.ReadFile(filepath.Join(w.h.repo, "internal", "server", "routes.go"))
	if err != nil {
		return 0, 0, err
	}
	answerOf := func(status int, body []byte) string {
		var e schema.Error
		_ = json.Unmarshal(body, &e)
		return fmt.Sprintf("%d %s", status, e.Code)
	}
	for _, m := range adminClassRoute.FindAllStringSubmatch(string(src), -1) {
		method, path, _ := strings.Cut(m[1], " ")
		path = fillGhost(path, w.b.main())
		var body any
		if method == http.MethodPost || method == http.MethodPut {
			body = map[string]any{}
		}
		gs, gb, err := admin.api.do(method, path, body)
		if err != nil {
			return direct, door, err
		}
		us, ub, err := w.b.agent.api.do(method, path, body)
		if err != nil {
			return direct, door, err
		}
		if got, want := answerOf(gs, gb), answerOf(us, ub); got != want || gs < 400 {
			return direct, door, fmt.Errorf("%s directly: the granted agent got %s, B's ungranted agent %s", m[1], got, want)
		}
		direct++
	}

	for _, a := range []schema.AdminAction{
		schema.AdminActionListMembers, schema.AdminActionListChannels, schema.AdminActionListHooks,
		schema.AdminActionListMemberLinks, schema.AdminActionGetJoinSettings, schema.AdminActionGetPermissions,
		schema.AdminActionListReports, schema.AdminActionExportAudit, schema.AdminActionReadPermissionAudit,
	} {
		var res schema.AdminActionResultV1
		if err := admin.api.call(http.MethodPost, "/v1/admin/actions", schema.SubmitAdminActionRequestV1{Action: a}, &res); err != nil {
			return direct, door, fmt.Errorf("%s through the door: %w", a, err)
		}
		if res.Status != schema.AdminActionRan || res.HTTPStatus != http.StatusOK {
			return direct, door, fmt.Errorf("%s through the door answered %s %d %s", a, res.Status, res.HTTPStatus, res.Result)
		}
		door++
	}
	if err := w.uploadStorageParity(admin); err != nil {
		return direct, door, err
	}
	door++
	if err := w.actAsCannotEscalateRow(admin); err != nil {
		return direct, door, err
	}
	if err := w.checkAIAdminRecoveryHandoff(admin, approvals.Channel.Name); err != nil {
		return direct, door, fmt.Errorf("approved recovery handoff: %w", err)
	}
	return direct, door, nil
}

func (w *world) uploadStorageParity(admin *member) error {
	target := w.a.people[0]
	var direct schema.ListPrincipalsResponseV1
	if err := w.op.call(http.MethodGet, "/v1/principals?name_prefix="+url.QueryEscape(target.name), nil, &direct); err != nil {
		return fmt.Errorf("operator reads upload storage: %w", err)
	}
	if len(direct.Principals) != 1 || direct.Principals[0].ID != target.id ||
		direct.Principals[0].UploadStorage == nil || direct.Principals[0].UploadStorage.UsedBytes == 0 {
		return fmt.Errorf("the operator's upload storage read omitted the seeded upload for principal %d", target.id)
	}
	var res schema.AdminActionResultV1
	if err := admin.api.call(http.MethodPost, "/v1/admin/actions", listUploadStorage(target.name), &res); err != nil {
		return fmt.Errorf("AI admin reads upload storage: %w", err)
	}
	var page schema.ListPrincipalsResponseV1
	if res.Status != schema.AdminActionRan || res.HTTPStatus != http.StatusOK ||
		json.Unmarshal(res.Result, &page) != nil || len(page.Principals) != 1 ||
		page.Principals[0].ID != target.id || page.Principals[0].UploadStorage == nil ||
		*page.Principals[0].UploadStorage != *direct.Principals[0].UploadStorage {
		return fmt.Errorf("the AI administrator did not see the operator's upload storage totals for principal %d", target.id)
	}
	return nil
}

// actAsCannotEscalateRow is issue #2286: an operator who holds act_as_members
// but not the agent's grant (read_audit_log, change_server_settings) is
// refused a credential for the granted agent, mint and rotation alike, and
// the agent's own credential, the owner's, keeps working through the door.
// Renewal of an owner-issued fixed-expiry agent credential is refused too,
// without changing its expiry, and that credential keeps working through the door.
func (w *world) actAsCannotEscalateRow(admin *member) error {
	op, err := w.newPerson(w.bName("actas-operator"), w.b.main())
	if err != nil {
		return err
	}
	if err := w.op.call(http.MethodPut, "/v1/principals/"+itoa(op.id)+"/role", schema.RoleChangeRequestV1{Role: schema.RoleOperator}, nil); err != nil {
		return err
	}
	fixed, err := w.fixedCredential(admin, "fixed expiry")
	if err != nil {
		return fmt.Errorf("the owner issues the agent's fixed-expiry credential: %w", err)
	}
	for _, c := range []struct {
		what, method, path string
		body               any
	}{
		{"minting", http.MethodPost, fmt.Sprintf("/v1/principals/%d/credentials", admin.id), schema.CreateCredentialRequestV1{Label: "escalation"}},
		{"rotating", http.MethodPost, fmt.Sprintf("/v1/credentials/%d/rotate", admin.credID), nil},
		{"renewing", http.MethodPost, fmt.Sprintf("/v1/credentials/%d/renew", fixed.credID),
			schema.RenewCredentialRequestV1{ExpiresAt: schema.NewTimestamp(fixed.expiresAt.Time().Add(time.Hour))}},
	} {
		status, raw, err := op.api.do(c.method, c.path, c.body)
		if err != nil {
			return err
		}
		var e schema.Error
		_ = json.Unmarshal(raw, &e)
		if status != http.StatusForbidden || e.Code != schema.ErrorCodePermissionDenied {
			return fmt.Errorf("an operator without the agent's grant, %s its credential: %d %s, want 403 %s", c.what, status, e.Code, schema.ErrorCodePermissionDenied)
		}
	}
	if err := w.checkCredentialExpiry(fixed); err != nil {
		return fmt.Errorf("the refused agent credential renewal: %w", err)
	}
	var res schema.AdminActionResultV1
	if err := fixed.api.call(http.MethodPost, "/v1/admin/actions", schema.SubmitAdminActionRequestV1{Action: schema.AdminActionExportAudit}, &res); err != nil {
		return fmt.Errorf("the owner-issued agent credential after the refusals: %w", err)
	}
	if res.Status != schema.AdminActionRan {
		return fmt.Errorf("the owner-issued agent credential after the refusals: export_audit %s", res.Status)
	}
	w.h.say("ok   act-as: an operator holding act_as_members but not the agent's grant was refused a credential for it, minting, rotating and renewing; the owner-issued fixed-expiry credential still reaches export_audit through the door")
	return nil
}

// fillGhost fills a pattern's parameters with a channel name and an id
// nobody holds.
func fillGhost(path, channel string) string {
	for {
		i := strings.Index(path, "{")
		if i < 0 {
			return path
		}
		j := strings.Index(path[i:], "}")
		val := "999999999"
		if path[i+1:i+j] == "channel" {
			val = channel
		}
		path = path[:i] + val + path[i+j+1:]
	}
}
