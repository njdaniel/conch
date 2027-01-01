package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/njdaniel/conch/pkg/schema"
)

// The restricted operator (issue #1015, ADR-014,
// docs/design/admin-roles.md §7.7 item 1). The owner makes an operator, R,
// who manages a private channel of its own, and, through the real
// PUT /v1/permissions, cuts manage_members, act_as_members and
// manage_channels from every operator. Then R tries, and is refused:
//
//   - every accessPermission route of the table (read from routes.go, so a
//     route added later gets its row): 403 permission_denied naming the
//     route's permission;
//   - the channel-manager routes on A's channel: the 404 a channel that
//     never existed gets, byte for byte;
//   - in its own channel, setting can_decide or manages (403, audited with
//     permission=manage_channels), adding an agent, and removing an approver
//     or the owner, as a manager is refused;
//   - a link naming A's channel ("a channel you are not in"), an open link
//     and a link granting may_invite;
//   - the joining settings naming A's channel, after the owner grants it
//     change_server_settings: 403 permission_denied, manage_channels;
//   - A's channel's member list and nets: 404; GET /v1/invites lists its own
//     only, and closing A's open link is 404;
//   - a session in its own channel is listed without runtime or host;
//   - a sign-in link it made before the cut is refused at redemption, and a
//     link it made before the cut naming A's channel is redeemed without it.
//
// The owner then gives the operator column back, so the rest of the run is
// as before.

// permissionConsts names each schema.Permission constant, for reading the
// .needs(schema.Perm...) of routes.go.
var permissionConsts = map[string]schema.Permission{
	"PermCreatePublicChannels":  schema.PermCreatePublicChannels,
	"PermCreatePrivateChannels": schema.PermCreatePrivateChannels,
	"PermMakeMemberLinks":       schema.PermMakeMemberLinks,
	"PermSeeMemberDirectory":    schema.PermSeeMemberDirectory,
	"PermUseVoice":              schema.PermUseVoice,
	"PermShareScreen":           schema.PermShareScreen,
	"PermManageMembers":         schema.PermManageMembers,
	"PermActAsMembers":          schema.PermActAsMembers,
	"PermManageChannels":        schema.PermManageChannels,
	"PermChangeServerSettings":  schema.PermChangeServerSettings,
	"PermReadAuditLog":          schema.PermReadAuditLog,
	"PermUseCamera":             schema.PermUseCamera,
}

// permissionRoute finds a route of the permission class and its permission.
var permissionRoute = regexp.MustCompile(`rt\("([^"]+)", accessPermission, [^\n]*?\.needs\(schema\.(Perm[A-Za-z]+)\)`)

// permissionRoutes reads every accessPermission route of routes.go and the
// permission it needs.
func permissionRoutes(repo string) (map[string]schema.Permission, error) {
	src, err := os.ReadFile(filepath.Join(repo, "internal", "server", "routes.go")) // #nosec G304 -- the repository this run is in
	if err != nil {
		return nil, err
	}
	out := map[string]schema.Permission{}
	for _, m := range permissionRoute.FindAllStringSubmatch(string(src), -1) {
		p, ok := permissionConsts[m[2]]
		if !ok {
			return nil, fmt.Errorf("routes.go: %s needs schema.%s, which this check does not know", m[1], m[2])
		}
		out[m[1]] = p
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("routes.go has no accessPermission route this check can read")
	}
	return out, nil
}

var pathParam = regexp.MustCompile(`\{[^}]+\}`)

// errorOf decodes an error document.
func errorOf(body []byte) (schema.Error, error) {
	var e schema.Error
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil {
		return e, fmt.Errorf("not an error document: %s", body)
	}
	return e, nil
}

// refusedNaming requires a 403 error answer of code and permission.
func refusedNaming(what string, status int, body []byte, err error, code string, perm schema.Permission) error {
	const wantStatus = http.StatusForbidden
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if status != wantStatus {
		return fmt.Errorf("%s = %d %s, want %d %s", what, status, body, wantStatus, code)
	}
	e, derr := errorOf(body)
	if derr != nil {
		return fmt.Errorf("%s: %w", what, derr)
	}
	if e.Code != code || e.Permission != perm {
		return fmt.Errorf("%s = %s, want code %q permission %q", what, body, code, perm)
	}
	return nil
}

// sameAnswer requires that two requests got the same answer, byte for byte.
func sameAnswer(what string, s1 int, b1 []byte, s2 int, b2 []byte) error {
	if s1 != s2 || !bytes.Equal(b1, b2) {
		return fmt.Errorf("%s: %d %s, but a thing that never existed gets %d %s", what, s1, b1, s2, b2)
	}
	return nil
}

// setOperatorCells sets the operator column's cells for perms, as the owner,
// through the real PUT.
func (w *world) setOperatorCells(granted bool, perms ...schema.Permission) error {
	return w.setCells(schema.PermissionRoleOperator, granted, perms...)
}

// setCameraCells turns use_camera on or off for both columns in one PUT, as
// the owner: on needs the operator's cell with the member's (member implies
// operator, admin-roles §4.4.1), and so does off.
func (w *world) setCameraCells(on bool) error {
	var doc schema.PermissionsResponseV1
	if err := w.op.call(http.MethodGet, "/v1/permissions", nil, &doc); err != nil {
		return err
	}
	req := schema.PutPermissionsRequestV1{Revision: doc.Revision, Changes: []schema.PermissionChangeV1{
		{Permission: schema.PermUseCamera, Role: schema.PermissionRoleOperator, Granted: on},
		{Permission: schema.PermUseCamera, Role: schema.PermissionRoleMember, Granted: on},
	}}
	if err := w.op.call(http.MethodPut, "/v1/permissions", req, nil); err != nil {
		return fmt.Errorf("the owner turns use_camera %v for both columns: %w", map[bool]string{true: "on", false: "off"}[on], err)
	}
	return nil
}

// setCells sets the cells of role's column for perms, as the owner, through
// the real PUT.
func (w *world) setCells(role schema.PermissionRole, granted bool, perms ...schema.Permission) error {
	var doc schema.PermissionsResponseV1
	if err := w.op.call(http.MethodGet, "/v1/permissions", nil, &doc); err != nil {
		return err
	}
	req := schema.PutPermissionsRequestV1{Revision: doc.Revision}
	for _, p := range perms {
		req.Changes = append(req.Changes, schema.PermissionChangeV1{Permission: p, Role: role, Granted: granted})
	}
	return w.op.call(http.MethodPut, "/v1/permissions", req, nil)
}

// auditDenials counts the access_denied rows by actor whose detail names perm,
// in the owner's audit export.
func (w *world) auditDenials(actor int64, perm schema.Permission) (int, error) {
	status, body, err := w.op.do(http.MethodGet, "/v1/audit", nil)
	if err != nil {
		return 0, fmt.Errorf("the audit export: %w", err)
	}
	if status != http.StatusOK {
		return 0, fmt.Errorf("the audit export = %d %s", status, body)
	}
	n := 0
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var e schema.AuditEventV1
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return 0, err
		}
		if e.Actor == "principal:"+itoa(actor) && e.Action == "access_denied" && strings.Contains(e.Detail, "permission="+string(perm)) {
			n++
		}
	}
	return n, sc.Err()
}

// auditRows is the rows of the owner's audit export whose action is action.
func (w *world) auditRows(action string) ([]schema.AuditEventV1, error) {
	status, body, err := w.op.do(http.MethodGet, "/v1/audit", nil)
	if err != nil {
		return nil, fmt.Errorf("the audit export: %w", err)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("the audit export = %d %s", status, body)
	}
	var out []schema.AuditEventV1
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var e schema.AuditEventV1
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return nil, err
		}
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out, sc.Err()
}

// restrictedPhase runs the restricted operator's rows. It answers how many
// were run.
func (w *world) restrictedPhase() (int, error) {
	tag := w.names.tag("rho-*-", "no-such-channel-*")
	name := func(s string) string { return "rho-" + tag + "-" + s }
	var whoami schema.WhoAmIResponseV1
	if err := w.op.call(http.MethodGet, "/v1/whoami", nil, &whoami); err != nil {
		return 0, err
	}
	owner := whoami.ID

	// R's channel, made by the owner, with R as its manager, a member, an
	// approver and the owner in it; an agent with a session in it; and an
	// agent outside it.
	rchan := name("room")
	var created schema.CreateChannelResponse
	if err := w.op.call(http.MethodPost, "/v0/channels", schema.CreateChannelRequest{Name: rchan}, &created); err != nil {
		return 0, err
	}
	r, err := w.newPerson(name("operator"), rchan)
	if err != nil {
		return 0, err
	}
	if err := w.op.call(http.MethodPut, "/v1/principals/"+itoa(r.id)+"/role", schema.RoleChangeRequestV1{Role: schema.RoleOperator}, nil); err != nil {
		return 0, err
	}
	yes := true
	member := func(id int64) string { return "/v1/channels/" + rchan + "/members/" + itoa(id) }
	if err := w.op.call(http.MethodPut, member(r.id), schema.PutChannelMemberRequestV1{Manages: &yes}, nil); err != nil {
		return 0, err
	}
	rmember, err := w.newPerson(name("member"), rchan)
	if err != nil {
		return 0, err
	}
	approver, err := w.newPerson(name("approver"), rchan)
	if err != nil {
		return 0, err
	}
	if err := w.op.call(http.MethodPut, member(approver.id), schema.PutChannelMemberRequestV1{CanDecide: &yes}, nil); err != nil {
		return 0, err
	}
	// A second operator in R's channel, whom a manager may not remove.
	op2, err := w.newPerson(name("operator2"), rchan)
	if err != nil {
		return 0, err
	}
	if err := w.op.call(http.MethodPut, "/v1/principals/"+itoa(op2.id)+"/role", schema.RoleChangeRequestV1{Role: schema.RoleOperator}, nil); err != nil {
		return 0, err
	}
	if err := w.op.call(http.MethodPut, member(owner), nil, nil); err != nil {
		return 0, err
	}
	bot, err := w.newAgent(name("bot"), &group{channels: []string{rchan}, chanIDs: []int64{created.Channel.ID}})
	if err != nil {
		return 0, err
	}
	var sess schema.SessionV1
	if err := bot.api.call(http.MethodPost, "/v1/sessions", schema.CreateSessionRequestV1{Client: name("client"), Runtime: "fixture", Host: name("host")}, &sess); err != nil {
		return 0, err
	}
	var outsider schema.CreatePrincipalResponse
	if err := w.op.call(http.MethodPost, "/v0/principals", schema.CreatePrincipalRequest{Kind: schema.PrincipalAgent, Name: name("outsider")}, &outsider); err != nil {
		return 0, err
	}

	// Before the cut, R makes a sign-in link for its member, and a link
	// naming its channel and A's, which it may while it holds
	// manage_channels.
	var link schema.CreateSignInLinkResponseV1
	if err := r.api.call(http.MethodPost, "/v1/principals/"+itoa(rmember.id)+"/sign-in-links", schema.CreateSignInLinkRequestV1{}, &link); err != nil {
		return 0, err
	}
	w.h.secret("the restricted operator's sign-in link code", link.Code)
	inv, err := w.invite(r.api, schema.CreateInviteRequestV1{Kind: schema.InviteKindPersonal, Channels: []string{rchan, w.a.main()}})
	if err != nil {
		return 0, err
	}
	// A second link of the same two channels, never redeemed, for the list
	// the cut will filter; and a member for the rename and revoke-all rows.
	listed, err := w.invite(r.api, schema.CreateInviteRequestV1{Kind: schema.InviteKindPersonal, Channels: []string{rchan, w.a.main()}})
	if err != nil {
		return 0, err
	}
	victim, err := w.newPerson(name("victim"), rchan)
	if err != nil {
		return 0, err
	}
	// The member's picture, for the removal row (issue #2596).
	if status, body, err := rmember.api.send(http.MethodPut, avatarPathOf(rmember.id), "image/png", avatarPNG(7)); err != nil {
		return 0, fmt.Errorf("the member sets a picture: %w", err)
	} else if status != http.StatusOK {
		return 0, fmt.Errorf("the member sets a picture: %d %s", status, body)
	}
	// And the member's badge, for the same (issue #3790).
	badge, err := w.makeBadge("folk-"+w.names.tag("folk-*"), rmember.id)
	if err != nil {
		return 0, err
	}
	// R lists a public channel of its own making in the bare address's
	// default channels while it holds manage_channels and
	// change_server_settings: it stands behind that channel until it loses
	// one of them.
	if err := w.setOperatorCells(true, schema.PermChangeServerSettings); err != nil {
		return 0, err
	}
	var addressBefore schema.JoinSettingsResponseV1
	if err := w.op.call(http.MethodGet, "/v1/join/settings", nil, &addressBefore); err != nil {
		return 0, err
	}
	if len(addressBefore.Settings.OpenChannels) == 0 {
		return 0, fmt.Errorf("the bare address lists no default channel before the restricted phase: the address join and the name filter rows would prove nothing")
	}
	ochan := name("listed")
	var ocreated schema.CreateChannelResponseV1
	if err := w.op.call(http.MethodPost, "/v1/channels", schema.CreateChannelRequestV1{Name: ochan, Visibility: schema.ChannelPublic}, &ocreated); err != nil {
		return 0, err
	}
	withMine := append(slices.Clone(addressBefore.Settings.OpenChannels), ochan)
	if err := r.api.call(http.MethodPut, "/v1/join/settings", schema.PutJoinSettingsRequestV1{OpenChannels: &withMine}, nil); err != nil {
		return 0, fmt.Errorf("the operator lists a public channel while it holds manage_channels: %w", err)
	}
	if err := w.setOperatorCells(false, schema.PermChangeServerSettings); err != nil {
		return 0, err
	}

	// The cut, through the real PUT.
	cut := []schema.Permission{schema.PermManageMembers, schema.PermActAsMembers, schema.PermManageChannels}
	if err := w.setOperatorCells(false, cut...); err != nil {
		return 0, fmt.Errorf("the owner's cut: %w", err)
	}
	var mine schema.WhoAmIResponseV1
	if err := r.api.call(http.MethodGet, "/v1/whoami", nil, &mine); err != nil {
		return 0, err
	}
	for _, p := range cut {
		if slices.Contains(mine.Permissions, p) {
			return 0, fmt.Errorf("the restricted operator's whoami still lists %s after the cut", p)
		}
	}

	rows := 0
	// Every route of the permission class.
	routes, err := permissionRoutes(w.h.repo)
	if err != nil {
		return 0, err
	}
	for route, perm := range routes {
		method, path, _ := strings.Cut(route, " ")
		path = pathParam.ReplaceAllString(path, "1")
		var body any
		if method != http.MethodGet {
			body = map[string]any{}
		}
		status, resp, err := r.api.do(method, path, body)
		if err := refusedNaming("the restricted operator on a permission route: "+route, status, resp, err, schema.ErrorCodePermissionDenied, perm); err != nil {
			return rows, err
		}
		rows++
	}

	// Someone else's name and someone else's credentials need manage_members
	// in the handler, not only at the route (the table's class is
	// operator-or-self): refused naming it, and nothing changed.
	renamed := name("renamed")
	status, resp, err := r.api.do(http.MethodPut, "/v1/principals/"+itoa(rmember.id)+"/name", schema.RenamePrincipalRequestV1{Name: renamed})
	if err := refusedNaming("the restricted operator renames a member", status, resp, err, "forbidden", schema.PermManageMembers); err != nil {
		return rows, err
	}
	status, resp, err = r.api.do(http.MethodPost, "/v1/principals/"+itoa(victim.id)+"/credentials/revoke-all", nil)
	if err := refusedNaming("the restricted operator revokes every credential of a member", status, resp, err, "forbidden", schema.PermManageMembers); err != nil {
		return rows, err
	}
	var still schema.WhoAmIResponseV1
	if err := rmember.api.call(http.MethodGet, "/v1/whoami", nil, &still); err != nil {
		return rows, fmt.Errorf("the restricted operator's refused rename left the member unreadable: %w", err)
	}
	if still.Name != rmember.name {
		return rows, fmt.Errorf("the restricted operator's refused rename changed the member to %q", still.Name)
	}
	if err := victim.api.call(http.MethodGet, "/v1/whoami", nil, nil); err != nil {
		return rows, fmt.Errorf("the restricted operator's refused revoke-all still ended the member's credential: %w", err)
	}
	rows += 2
	// Removing someone else's picture needs manage_members in the handler
	// too (issue #2596): refused naming it, and the picture still there.
	status, resp, err = r.api.do(http.MethodDelete, avatarPathOf(rmember.id), nil)
	if err := refusedNaming("the restricted operator removes a member's picture", status, resp, err, schema.ErrorCodePermissionDenied, schema.PermManageMembers); err != nil {
		return rows, err
	}
	if status, _, err := rmember.api.do(http.MethodGet, avatarPathOf(rmember.id), nil); err != nil {
		return rows, fmt.Errorf("the member reads her picture: %w", err)
	} else if status != http.StatusOK {
		return rows, fmt.Errorf("the restricted operator's refused removal took the member's picture: %d", status)
	}
	rows++
	// So does taking a badge off someone else (issue #3790).
	status, resp, err = r.api.do(http.MethodDelete, badgePathOf(rmember.id, badge.ID), nil)
	if err := refusedNaming("the restricted operator takes a badge off a member", status, resp, err, schema.ErrorCodePermissionDenied, schema.PermManageMembers); err != nil {
		return rows, err
	}
	rows++
	// Who can, and why (issue #3251) has the preview's caller rule: about
	// anyone else it needs manage_members, refused naming it, the same for
	// its own member, A's member and an id nobody has. About itself it
	// needs nothing, and without manage_channels A's channel answers as a
	// channel that never existed: not a member, and nothing more.
	why := func(q string) (int, []byte, error) { return r.api.do(http.MethodGet, "/v1/permissions/why?"+q, nil) }
	var firstWhy []byte
	for _, about := range []int64{rmember.id, w.a.people[0].id, w.ghost().id} {
		status, body, err := why("action=use_voice&principal=" + itoa(about))
		if err := refusedNaming("the restricted operator asks who can and why about someone else", status, body, err, schema.ErrorCodePermissionDenied, schema.PermManageMembers); err != nil {
			return rows, err
		}
		if firstWhy == nil {
			firstWhy = body
		} else if err := sameAnswer("the restricted operator asks who can and why about someone else", status, body, status, firstWhy); err != nil {
			return rows, err
		}
	}
	ws1, wb1, err := why("action=read&channel=" + itoa(w.a.chanIDs[0]))
	if err != nil {
		return rows, err
	}
	ws2, wb2, err := why("action=read&channel=" + itoa(w.ghost().id))
	if err != nil {
		return rows, err
	}
	if ws1 != http.StatusOK {
		return rows, fmt.Errorf("the restricted operator asks who can and why about itself in A's channel = %d %s, want 200", ws1, wb1)
	}
	var mineWhy schema.PermissionWhyResponseV1
	if err := json.Unmarshal(wb1, &mineWhy); err != nil {
		return rows, err
	}
	if mineWhy.Allowed || len(mineWhy.Chain) != 1 || mineWhy.Chain[0].Kind != schema.PermissionWhyLinkChannelMembership {
		return rows, fmt.Errorf("who can and why about itself in A's channel = %s, want one failing membership link", wb1)
	}
	if err := sameAnswer("the restricted operator asks who can and why in A's channel", ws1,
		bytes.Replace(wb1, []byte(`"channel":`+itoa(w.a.chanIDs[0])), []byte(`"channel":C`), 1), ws2,
		bytes.Replace(wb2, []byte(`"channel":`+itoa(w.ghost().id)), []byte(`"channel":C`), 1)); err != nil {
		return rows, err
	}
	rows += 4

	// The channel's settings: the handler refuses before it reads the id, so
	// R's own channel, A's and one that never existed are one answer.
	var settingsAnswers [3]struct {
		status int
		body   []byte
	}
	for i, id := range []string{itoa(created.Channel.ID), itoa(w.a.chanIDs[0]), "999999999"} {
		settingsAnswers[i].status, settingsAnswers[i].body, err = r.api.do(http.MethodPut, "/v1/channels/"+id+"/settings", schema.ChannelSettingsRequestV1{Default: &yes})
		if err := refusedNaming("the restricted operator changes a channel's settings", settingsAnswers[i].status, settingsAnswers[i].body, err,
			schema.ErrorCodePermissionDenied, schema.PermManageChannels); err != nil {
			return rows, err
		}
	}
	for i := 1; i < len(settingsAnswers); i++ {
		if err := sameAnswer("the restricted operator changes a channel's settings: its own channel, A's and a ghost", settingsAnswers[0].status, settingsAnswers[0].body,
			settingsAnswers[i].status, settingsAnswers[i].body); err != nil {
			return rows, err
		}
	}
	// Archiving is the same route and the same gate (issue #844): the answer
	// for the same three ids is the same bytes, whatever the field asked for.
	archived := true
	for i, id := range []string{itoa(created.Channel.ID), itoa(w.a.chanIDs[0]), "999999999"} {
		status, body, err := r.api.do(http.MethodPut, "/v1/channels/"+id+"/settings", schema.ChannelSettingsRequestV1{Archived: &archived})
		if err := refusedNaming("the restricted operator archives a channel", status, body, err,
			schema.ErrorCodePermissionDenied, schema.PermManageChannels); err != nil {
			return rows, err
		}
		if err := sameAnswer("the restricted operator archives a channel: its own, A's and a ghost, against the default mark's answer", settingsAnswers[0].status, settingsAnswers[0].body, status, body); err != nil {
			return rows, fmt.Errorf("id %d: %w", i, err)
		}
	}
	rows++

	// The manager class on A's channel: the uniform 404.
	aChan, ghost := w.a.main(), "no-such-channel-"+tag
	aID := itoa(w.a.chanIDs[0])
	for _, c := range []struct{ route, method, a, g string }{
		{"POST /v1/channels/{channel}/members", http.MethodPost, "/v1/channels/" + aChan + "/members", "/v1/channels/" + ghost + "/members"},
		{"PUT /v1/channels/{channel}/members/{principal_id}", http.MethodPut, "/v1/channels/" + aChan + "/members/" + itoa(rmember.id), "/v1/channels/" + ghost + "/members/" + itoa(rmember.id)},
		{"DELETE /v1/channels/{channel}/members/{principal_id}", http.MethodDelete, "/v1/channels/" + aChan + "/members/" + itoa(rmember.id), "/v1/channels/" + ghost + "/members/" + itoa(rmember.id)},
		{"PUT /v1/channels/{id}/name", http.MethodPut, "/v1/channels/" + aID + "/name", "/v1/channels/999999999/name"},
		{"DELETE .../reactions/{emoji}/{principal_id}", http.MethodDelete, "/v2/channels/" + aChan + "/messages/1/reactions/%F0%9F%91%8D/1", "/v2/channels/" + ghost + "/messages/1/reactions/%F0%9F%91%8D/1"},
		{"DELETE .../reactors/{principal_id}", http.MethodDelete, "/v2/channels/" + aChan + "/messages/1/reactors/1", "/v2/channels/" + ghost + "/messages/1/reactors/1"},
		{"GET /v1/channels/{channel}/members", http.MethodGet, "/v1/channels/" + aChan + "/members", "/v1/channels/" + ghost + "/members"},
		{"GET /v1/channels/{channel}/nets", http.MethodGet, "/v1/channels/" + aChan + "/nets", "/v1/channels/" + ghost + "/nets"},
		// Stopping an A member's camera (issue #1241): R lost
		// manage_channels and is not in A's channel.
		{"DELETE /v1/channels/{channel}/voice/camera?principal=", http.MethodDelete,
			"/v1/channels/" + aChan + "/voice/camera?principal=" + itoa(w.a.people[0].id), "/v1/channels/" + ghost + "/voice/camera?principal=" + itoa(w.a.people[0].id)},
		// Removing an A member from voice only (issue #850, moderation.md
		// §9 case 1): the same uniform 404.
		// Channel entry bans (issue #851): the same uniform 404.
		{"GET /v1/channels/{channel}/bans", http.MethodGet, "/v1/channels/" + aChan + "/bans", "/v1/channels/" + ghost + "/bans"},
		{"PUT /v1/channels/{channel}/bans/{principal_id}", http.MethodPut,
			"/v1/channels/" + aChan + "/bans/" + itoa(w.a.people[0].id), "/v1/channels/" + ghost + "/bans/" + itoa(w.a.people[0].id)},
		{"DELETE /v1/channels/{channel}/bans/{principal_id}", http.MethodDelete,
			"/v1/channels/" + aChan + "/bans/" + itoa(w.a.people[0].id), "/v1/channels/" + ghost + "/bans/" + itoa(w.a.people[0].id)},
		{"DELETE /v1/channels/{channel}/voice/participants/{principal_id}", http.MethodDelete,
			"/v1/channels/" + aChan + "/voice/participants/" + itoa(w.a.people[0].id), "/v1/channels/" + ghost + "/voice/participants/" + itoa(w.a.people[0].id)},
		// The moderator's mute (issue #3607): the same uniform 404.
		{"PUT /v1/channels/{channel}/voice/participants/{principal_id}/mute", http.MethodPut,
			"/v1/channels/" + aChan + "/voice/participants/" + itoa(w.a.people[0].id) + "/mute", "/v1/channels/" + ghost + "/voice/participants/" + itoa(w.a.people[0].id) + "/mute"},
		{"DELETE /v1/channels/{channel}/voice/participants/{principal_id}/mute", http.MethodDelete,
			"/v1/channels/" + aChan + "/voice/participants/" + itoa(w.a.people[0].id) + "/mute", "/v1/channels/" + ghost + "/voice/participants/" + itoa(w.a.people[0].id) + "/mute"},
		{"GET /v1/channels/{channel}/voice/mutes", http.MethodGet, "/v1/channels/" + aChan + "/voice/mutes", "/v1/channels/" + ghost + "/voice/mutes"},
	} {
		var body any
		if c.method == http.MethodPost || c.method == http.MethodPut {
			body = map[string]any{}
		}
		s1, b1, err := r.api.do(c.method, c.a, body)
		if err != nil {
			return rows, err
		}
		s2, b2, err := r.api.do(c.method, c.g, body)
		if err != nil {
			return rows, err
		}
		if s1 != http.StatusNotFound {
			return rows, fmt.Errorf("the restricted operator: %s on A's channel = %d %s, want 404", c.route, s1, b1)
		}
		if err := sameAnswer("the restricted operator: "+c.route+" on A's channel", s1, bytes.ReplaceAll(b1, []byte(aChan), []byte(ghost)), s2, b2); err != nil {
			return rows, err
		}
		rows++
	}

	// In its own channel: a member-manager's rights, refused and audited.
	before, err := w.auditDenials(r.id, schema.PermManageChannels)
	if err != nil {
		return rows, err
	}
	for _, c := range []struct {
		what   string
		method string
		path   string
		body   any
		status int
		code   string
	}{
		{"makes its member an approver", http.MethodPut, member(rmember.id), schema.PutChannelMemberRequestV1{CanDecide: &yes}, http.StatusForbidden, "forbidden"},
		{"makes its member a manager", http.MethodPut, member(rmember.id), schema.PutChannelMemberRequestV1{Manages: &yes}, http.StatusForbidden, "forbidden"},
		{"adds an agent", http.MethodPut, member(outsider.Principal.ID), nil, http.StatusNotFound, "principal_not_found"},
		{"removes the approver", http.MethodDelete, member(approver.id), nil, http.StatusForbidden, "forbidden"},
		{"removes another operator", http.MethodDelete, member(op2.id), nil, http.StatusForbidden, "forbidden"},
		{"removes the owner", http.MethodDelete, member(owner), nil, http.StatusForbidden, "forbidden"},
		// A camera's stop is manage_channels' alone, stricter than the
		// share's (ADR-015, N1): a manager of the channel without it is
		// refused, naming it for an operator, whose cell it is.
		{"stops a member's camera", http.MethodDelete, "/v1/channels/" + rchan + "/voice/camera?principal=" + itoa(rmember.id), nil, http.StatusForbidden, schema.ErrorCodePermissionDenied},
	} {
		status, body, err := r.api.do(c.method, c.path, c.body)
		if err != nil {
			return rows, err
		}
		if status != c.status {
			return rows, fmt.Errorf("the restricted operator %s in its own channel = %d %s, want %d", c.what, status, body, c.status)
		}
		if e, err := errorOf(body); err != nil || e.Code != c.code {
			return rows, fmt.Errorf("the restricted operator %s in its own channel = %s, want code %s", c.what, body, c.code)
		}
		if c.code == schema.ErrorCodePermissionDenied {
			if err := refusedNaming("the restricted operator stops a member's camera in its own channel", status, body, nil, c.code, schema.PermManageChannels); err != nil {
				return rows, err
			}
		}
		rows++
	}
	after, err := w.auditDenials(r.id, schema.PermManageChannels)
	if err != nil {
		return rows, err
	}
	if after-before < 6 {
		return rows, fmt.Errorf("the restricted operator's refusals in its own channel wrote %d access_denied rows with permission=manage_channels, want 6", after-before)
	}

	// The v1 route refuses every caller whatever it names (issues #990,
	// #1134): the same 409 for A's channel, a ghost, an open link and
	// the right to invite, naming no permission.
	inviteAs := func(req schema.CreateInviteRequestV1) (int, []byte, error) {
		return r.api.do(http.MethodPost, "/v1/invites", req)
	}
	retired := func(what string, status int, body []byte, err error) error {
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if e, derr := errorOf(body); status != http.StatusConflict || derr != nil || e.Code != schema.ErrorCodeInviteKindRetired || e.Permission != "" {
			return fmt.Errorf("%s = %d %s, want 409 %s naming no permission", what, status, body, schema.ErrorCodeInviteKindRetired)
		}
		return nil
	}
	s1, b1, err := inviteAs(schema.CreateInviteRequestV1{Kind: schema.InviteKindPersonal, Channels: []string{aChan}})
	if err := retired("the restricted operator: a v1 invite naming A's channel", s1, b1, err); err != nil {
		return rows, err
	}
	s2, b2, err := inviteAs(schema.CreateInviteRequestV1{Kind: schema.InviteKindPersonal, Channels: []string{ghost}})
	if err != nil {
		return rows, err
	}
	if err := sameAnswer("the restricted operator: a v1 invite naming A's channel", s1, b1, s2, b2); err != nil {
		return rows, err
	}
	status, body, err := inviteAs(schema.CreateInviteRequestV1{Kind: schema.InviteKindOpen, Channels: []string{rchan}})
	if err := retired("the restricted operator: a v1 open link", status, body, err); err != nil {
		return rows, err
	}
	status, body, err = inviteAs(schema.CreateInviteRequestV1{Kind: schema.InviteKindPersonal, Channels: []string{rchan}, MayInvite: &yes})
	if err := retired("the restricted operator: a v1 invite granting may_invite", status, body, err); err != nil {
		return rows, err
	}
	rows += 3

	// Member links (issue #985): A's channel as a landing channel, and a link
	// that never expires.
	linkAs := func(req schema.CreateInviteRequestV2) (int, []byte, error) {
		return r.api.do(http.MethodPost, "/v2/invites", req)
	}
	s1, b1, err = linkAs(schema.CreateInviteRequestV2{Kind: schema.InviteKindMember, LandingChannels: []string{aChan}})
	if err := refusedNaming("the restricted operator: a link landing in A's channel", s1, b1, err, schema.ErrorCodeInviteGrantExceedsInviter, schema.PermManageChannels); err != nil {
		return rows, err
	}
	s2, b2, err = linkAs(schema.CreateInviteRequestV2{Kind: schema.InviteKindMember, LandingChannels: []string{ghost}})
	if err != nil {
		return rows, err
	}
	if err := sameAnswer("the restricted operator: a link landing in A's channel", s1, b1, s2, b2); err != nil {
		return rows, err
	}
	status, body, err = linkAs(schema.CreateInviteRequestV2{Kind: schema.InviteKindMember, NeverExpires: true})
	if err := refusedNaming("the restricted operator: a link that never expires", status, body, err, schema.ErrorCodeInviteNotAllowed, schema.PermManageMembers); err != nil {
		return rows, err
	}
	rows += 2

	// The joining settings naming A's channel, once R may change settings.
	if err := w.setOperatorCells(true, schema.PermChangeServerSettings); err != nil {
		return rows, err
	}
	status, body, err = r.api.do(http.MethodPut, "/v1/join/settings", schema.PutJoinSettingsRequestV1{OpenChannels: &[]string{rchan, aChan}})
	if err := refusedNaming("the restricted operator: the joining settings naming A's channel", status, body, err, schema.ErrorCodePermissionDenied, schema.PermManageChannels); err != nil {
		return rows, err
	}
	gs, gb, err := r.api.do(http.MethodPut, "/v1/join/settings", schema.PutJoinSettingsRequestV1{OpenChannels: &[]string{rchan, ghost}})
	if err != nil {
		return rows, err
	}
	if err := sameAnswer("the restricted operator: the joining settings naming A's channel", status, body, gs, gb); err != nil {
		return rows, err
	}
	rows++

	// The settings it may read name the default channels it is in and count
	// the rest (other_open_channels); the channel it listed itself, which it
	// is not in, is among the rest.
	const nameRow = "the joining settings R may read name the default channels it is in"
	var current schema.JoinSettingsResponseV1
	if err := w.op.call(http.MethodGet, "/v1/join/settings", nil, &current); err != nil {
		return rows, err
	}
	status, body, err = r.api.do(http.MethodGet, "/v1/join/settings", nil)
	if err != nil {
		return rows, err
	}
	var seen schema.JoinSettingsResponseV1
	if status != http.StatusOK || json.Unmarshal(body, &seen) != nil {
		return rows, fmt.Errorf("%s = %d %s, want 200", nameRow, status, body)
	}
	if got, want := int64(len(current.Settings.OpenChannels)), seen.Settings.OtherOpenChannels; got != want || len(seen.Settings.OpenChannels) != 0 {
		return rows, fmt.Errorf("%s: names %v and counts %d others; the owner's list is %v and R is in none of it", nameRow, seen.Settings.OpenChannels, want, current.Settings.OpenChannels)
	}
	if len(seen.DefaultChannels) > 0 {
		return rows, fmt.Errorf("%s: names the default channels %v, which R is not in", nameRow, seen.DefaultChannels)
	}
	if leaks := w.leaks(body, asked{}); len(leaks) > 0 {
		return rows, fmt.Errorf("%s: holds %s", nameRow, strings.Join(leaks, "; "))
	}
	for _, listedName := range current.Settings.OpenChannels {
		if bytes.Contains(body, []byte(listedName)) {
			return rows, fmt.Errorf("%s: names the default channel %q, which R is not in", nameRow, listedName)
		}
	}
	rows++

	// An address join, after R lost manage_channels, lands only in the
	// default channels whose lister still stands behind them: the channel R
	// listed is left out, and the drop is audited.
	joinerName := name("addressed")
	var joined schema.JoinAccountResponseV1
	if err := w.entryCall(w.newcomer(joinerName+" (joining)"), "/v1/join/account", schema.JoinAccountRequestV1{Name: joinerName, Password: joinPassword}, &joined); err != nil {
		return rows, fmt.Errorf("an address join after its lister lost manage_channels: %w", err)
	}
	w.h.secret(joinerName+"'s credential", joined.Token)
	addressed := api{h: w.h, base: w.d.baseURL, who: joinerName, token: joined.Token}
	var landed schema.ListChannelsResponse
	if err := addressed.call(http.MethodGet, "/v1/channels", nil, &landed); err != nil {
		return rows, err
	}
	var landedNames []string
	for _, c := range landed.Channels {
		landedNames = append(landedNames, c.Name)
	}
	if slices.Contains(landedNames, ochan) {
		return rows, fmt.Errorf("an address join after its lister lost manage_channels landed in %q, which R listed and can no longer stand behind: %v", ochan, landedNames)
	}
	for _, want := range addressBefore.Settings.OpenChannels {
		if !slices.Contains(landedNames, want) {
			return rows, fmt.Errorf("an address join after its lister lost manage_channels did not land in %q, which the owner listed: %v", want, landedNames)
		}
	}
	dropped, err := w.auditRows("join_channel_dropped")
	if err != nil {
		return rows, err
	}
	if !slices.ContainsFunc(dropped, func(e schema.AuditEventV1) bool { return e.Subject == "channel:"+itoa(ocreated.Channel.ID) }) {
		return rows, fmt.Errorf("an address join after its lister lost manage_channels wrote no join_channel_dropped row for channel %d", ocreated.Channel.ID)
	}
	// The owner's write puts the list back and vouches for what it leaves.
	if err := w.op.call(http.MethodPut, "/v1/join/settings", schema.PutJoinSettingsRequestV1{OpenChannels: &addressBefore.Settings.OpenChannels}, nil); err != nil {
		return rows, fmt.Errorf("the owner puts the default channels back: %w", err)
	}
	if err := w.setOperatorCells(false, schema.PermChangeServerSettings); err != nil {
		return rows, err
	}
	rows++

	// Invites: its own only, and A's open link is not its to close.
	var invites schema.ListInvitesResponseV1
	status, body, err = r.api.do(http.MethodGet, "/v1/invites", nil)
	if err != nil {
		return rows, err
	}
	if status != http.StatusOK || json.Unmarshal(body, &invites) != nil {
		return rows, fmt.Errorf("the restricted operator's invite list = %d %s, want 200", status, body)
	}
	for _, i := range invites.Invites {
		if i.CreatedBy != r.id {
			return rows, fmt.Errorf("the restricted operator's invite list holds invite %d of principal %d", i.ID, i.CreatedBy)
		}
	}
	// A link of R's that lands its joiner in R's channel and A's lists the
	// channel R is in and counts the other (other_channels), and its list
	// holds nothing of A's.
	const linkRow = "R's link of two channels is listed with the one R is in"
	var listedLink *schema.InviteV1
	for i := range invites.Invites {
		if invites.Invites[i].ID == listed.Invite.ID {
			listedLink = &invites.Invites[i]
		}
	}
	if listedLink == nil {
		return rows, fmt.Errorf("%s: link %d, which R made, is not listed", linkRow, listed.Invite.ID)
	}
	if len(listedLink.Channels) != 1 || listedLink.Channels[0].Name != rchan || listedLink.OtherChannels != 1 {
		return rows, fmt.Errorf("%s: it names %+v and %d other channels, want R's channel and 1", linkRow, listedLink.Channels, listedLink.OtherChannels)
	}
	if leaks := w.leaks(body, asked{}); len(leaks) > 0 {
		return rows, fmt.Errorf("%s: the list holds %s", linkRow, strings.Join(leaks, "; "))
	}
	rows++
	s1, b1, err = r.api.do(http.MethodDelete, "/v1/invites/"+itoa(w.a.openInviteID), nil)
	if err != nil {
		return rows, err
	}
	s2, b2, err = r.api.do(http.MethodDelete, "/v1/invites/999999999", nil)
	if err != nil {
		return rows, err
	}
	if s1 != http.StatusNotFound {
		return rows, fmt.Errorf("the restricted operator closes A's open link = %d %s, want 404", s1, b1)
	}
	if err := sameAnswer("R closes A's open link", s1, b1, s2, b2); err != nil {
		return rows, err
	}
	rows += 2

	// A session in its own channel: no runtime or host.
	var list schema.SessionRosterV1
	if err := r.api.call(http.MethodGet, "/v1/sessions?channel="+rchan, nil, &list); err != nil {
		return rows, err
	}
	found := false
	for _, s := range list.Sessions {
		if s.ID == sess.ID {
			found = true
			if s.Runtime != "" || s.Host != "" {
				return rows, fmt.Errorf("the restricted operator sees the session's runtime %q and host %q", s.Runtime, s.Host)
			}
		}
	}
	if !found {
		return rows, fmt.Errorf("the restricted operator's channel's session %d is not listed to R", sess.ID)
	}
	rows++

	// What R made before the cut: the sign-in link is refused, the link
	// lands its joiner in R's channel alone.
	nobody := api{h: w.h, base: w.d.baseURL, who: "the restricted operator's member (redeeming)"}
	status, body, err = nobody.do(http.MethodPost, "/v1/sign-in-links/redeem", schema.RedeemSignInLinkRequestV1{Code: link.Code})
	if err != nil {
		return rows, err
	}
	if status != http.StatusNotFound {
		return rows, fmt.Errorf("the restricted operator's sign-in link after the cut = %d %s, want 404", status, body)
	}
	if e, err := errorOf(body); err != nil || e.Code != schema.ErrorCodeSignInLinkInvalid {
		return rows, fmt.Errorf("the restricted operator's sign-in link after the cut = %s, want %s", body, schema.ErrorCodeSignInLinkInvalid)
	}
	joiner, err := w.redeem(inv.Code, name("joiner"))
	if err != nil {
		return rows, fmt.Errorf("the restricted operator's link after the cut: %w", err)
	}
	var chans schema.ListChannelsResponse
	if err := joiner.api.call(http.MethodGet, "/v1/channels", nil, &chans); err != nil {
		return rows, err
	}
	var names []string
	for _, c := range chans.Channels {
		names = append(names, c.Name)
	}
	if !slices.Contains(names, rchan) || slices.Contains(names, aChan) {
		return rows, fmt.Errorf("the restricted operator's joiner is in %v: want R's channel and not A's", names)
	}
	rows += 2

	// With manage_members and act_as_members back but manage_channels still
	// cut, a hook or a manifest into A's channel is refused as one into a
	// channel that never existed (the security review of #1015).
	if err := w.setOperatorCells(true, schema.PermManageMembers, schema.PermActAsMembers); err != nil {
		return rows, err
	}
	hookInto := func(channel string) (int, []byte, error) {
		return r.api.do(http.MethodPost, "/v1/hooks", schema.CreateHookRequest{Channel: channel, Principal: bot.id})
	}
	s1, b1, err = hookInto(aChan)
	if err := refusedNaming("the restricted operator: a hook into A's channel", s1, b1, err, schema.ErrorCodePermissionDenied, schema.PermManageChannels); err != nil {
		return rows, err
	}
	if s2, b2, err = hookInto(ghost); err != nil {
		return rows, err
	}
	if err := sameAnswer("the restricted operator: a hook into A's channel", s1, b1, s2, b2); err != nil {
		return rows, err
	}
	grant := func(channelID int64) (int, []byte, error) {
		return r.api.do(http.MethodPut, "/v1/principals/"+itoa(bot.id)+"/manifest", schema.PutAgentManifestRequestV1{DisplayName: bot.name, Tier: schema.AgentTierA,
			Capabilities: schema.Capabilities(), Channels: []schema.ChannelGrant{{ChannelID: channelID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead}}}})
	}
	s1, b1, err = grant(w.a.chanIDs[0])
	if err := refusedNaming("the restricted operator: a manifest granting A's channel", s1, b1, err, schema.ErrorCodePermissionDenied, schema.PermManageChannels); err != nil {
		return rows, err
	}
	if s2, b2, err = grant(999999999); err != nil {
		return rows, err
	}
	if err := sameAnswer("the restricted operator: a manifest granting A's channel", s1, b1, s2, b2); err != nil {
		return rows, err
	}
	rows += 2

	// The hook list: a hook into R's channel and one into A's exist; R
	// reads the first, counts the second (other_hooks) and sees nothing of
	// A's. The owner makes both, with a posting principal of R's own.
	var mineHook, theirsHook schema.CreateHookResponse
	if err := w.op.call(http.MethodPost, "/v1/hooks", schema.CreateHookRequest{Channel: rchan, Principal: bot.id}, &mineHook); err != nil {
		return rows, err
	}
	if err := w.op.call(http.MethodPost, "/v1/hooks", schema.CreateHookRequest{Channel: aChan, Principal: bot.id}, &theirsHook); err != nil {
		return rows, err
	}
	w.h.secret("the restricted operator's hook token", mineHook.Token)
	w.h.secret("a hook token into A's channel", theirsHook.Token)
	status, body, err = r.api.do(http.MethodGet, "/v1/hooks", nil)
	if err != nil {
		return rows, err
	}
	var hooks schema.ListHooksResponseV1
	if status != http.StatusOK || json.Unmarshal(body, &hooks) != nil {
		return rows, fmt.Errorf("the restricted operator's hook list = %d %s, want 200", status, body)
	}
	var sawMine bool
	for _, h := range hooks.Hooks {
		if h.Channel != rchan {
			return rows, fmt.Errorf("the restricted operator's hook list holds hook %d into %q, a channel R is not in", h.ID, h.Channel)
		}
		sawMine = sawMine || h.ID == mineHook.ID
	}
	if !sawMine || hooks.OtherHooks < 1 {
		return rows, fmt.Errorf("the restricted operator's hook list = %s, want the hook into R's channel and a count of the others", body)
	}
	if leaks := w.leaks(body, asked{}); len(leaks) > 0 {
		return rows, fmt.Errorf("the restricted operator's hook list holds %s", strings.Join(leaks, "; "))
	}
	rows++

	// A creator without manage_channels is bound, the bound the store decides
	// under its write lock: ten channels a day, the eleventh refused.
	for i := 1; i <= 11; i++ {
		status, body, err = r.api.do(http.MethodPost, "/v1/channels", schema.CreateChannelRequestV1{Name: name(fmt.Sprintf("made-%d", i)), Visibility: schema.ChannelPrivate})
		if i <= 10 {
			if err := wantCreated(fmt.Sprintf("the restricted operator's channel creation is bounded: channel %d", i), status, body, err); err != nil {
				return rows, err
			}
			continue
		}
		if err != nil {
			return rows, err
		}
		if status != http.StatusTooManyRequests || errorCode(body) != schema.ErrorCodeRateLimited {
			return rows, fmt.Errorf("the restricted operator's channel creation is bounded: the eleventh = %d %s, want 429 %s", status, body, schema.ErrorCodeRateLimited)
		}
	}
	rows++

	// The operator column back, for the rest of the run.
	if err := w.setOperatorCells(true, cut...); err != nil {
		return rows, fmt.Errorf("give the operator column back: %w", err)
	}

	// The controls: with the column back, the same requests are not refused
	// for want of the permission. The hook list shows A's hook, the link
	// lists both channels, the joining settings (once R may read them) list
	// the whole of the bare address's channels, the channel's settings are
	// judged (a private channel cannot be a default one), the eleventh
	// channel is made, and R renames a member and ends another's credentials.
	status, body, err = r.api.do(http.MethodGet, "/v1/hooks", nil)
	if err != nil {
		return rows, err
	}
	hooks = schema.ListHooksResponseV1{}
	if status != http.StatusOK || json.Unmarshal(body, &hooks) != nil || hooks.OtherHooks != 0 || !slices.ContainsFunc(hooks.Hooks, func(h schema.HookV1) bool { return h.Channel == aChan }) {
		return rows, fmt.Errorf("the control: with manage_channels back the restricted operator's hook list = %d %s, want it to hold the hook into A's channel", status, body)
	}
	for _, id := range []int64{mineHook.ID, theirsHook.ID} {
		if err := w.op.call(http.MethodDelete, "/v1/hooks/"+itoa(id), nil, nil); err != nil {
			return rows, err
		}
	}
	invites = schema.ListInvitesResponseV1{}
	if err := r.api.call(http.MethodGet, "/v1/invites", nil, &invites); err != nil {
		return rows, err
	}
	if !slices.ContainsFunc(invites.Invites, func(i schema.InviteV1) bool {
		return i.ID == listed.Invite.ID && len(i.Channels) == 2 && i.OtherChannels == 0
	}) {
		return rows, fmt.Errorf("the control: with manage_channels back the restricted operator's link lists %+v, want both channels", invites.Invites)
	}
	if err := w.setOperatorCells(true, schema.PermChangeServerSettings); err != nil {
		return rows, err
	}
	var whole schema.JoinSettingsResponseV1
	if err := r.api.call(http.MethodGet, "/v1/join/settings", nil, &whole); err != nil {
		return rows, err
	}
	if !slices.Equal(whole.Settings.OpenChannels, addressBefore.Settings.OpenChannels) || whole.Settings.OtherOpenChannels != 0 {
		return rows, fmt.Errorf("the control: with manage_channels back the restricted operator's joining settings list %v and %d others, want %v", whole.Settings.OpenChannels, whole.Settings.OtherOpenChannels, addressBefore.Settings.OpenChannels)
	}
	// The control for the address join: R lists its channel again while it
	// holds manage_channels, and an address join now lands in it.
	if err := r.api.call(http.MethodPut, "/v1/join/settings", schema.PutJoinSettingsRequestV1{OpenChannels: &withMine}, nil); err != nil {
		return rows, fmt.Errorf("the control: the operator lists its channel again: %w", err)
	}
	againName := name("addressed-again")
	var again schema.JoinAccountResponseV1
	if err := w.entryCall(w.newcomer(againName+" (joining)"), "/v1/join/account", schema.JoinAccountRequestV1{Name: againName, Password: joinPassword}, &again); err != nil {
		return rows, fmt.Errorf("the control: an address join while R's listing stands: %w", err)
	}
	w.h.secret(againName+"'s credential", again.Token)
	var landedAgain schema.ListChannelsResponse
	if err := (api{h: w.h, base: w.d.baseURL, who: againName, token: again.Token}).call(http.MethodGet, "/v1/channels", nil, &landedAgain); err != nil {
		return rows, err
	}
	if !slices.ContainsFunc(landedAgain.Channels, func(c schema.ChannelV0) bool { return c.Name == ochan }) {
		return rows, fmt.Errorf("the control: an address join while R holds manage_channels did not land in R's listed channel %q", ochan)
	}
	if err := w.op.call(http.MethodPut, "/v1/join/settings", schema.PutJoinSettingsRequestV1{OpenChannels: &addressBefore.Settings.OpenChannels}, nil); err != nil {
		return rows, fmt.Errorf("the owner puts the default channels back: %w", err)
	}
	if err := w.setOperatorCells(false, schema.PermChangeServerSettings); err != nil {
		return rows, err
	}
	status, body, err = r.api.do(http.MethodPut, "/v1/channels/"+itoa(created.Channel.ID)+"/settings", schema.ChannelSettingsRequestV1{Default: &yes})
	if err != nil {
		return rows, err
	}
	if status != http.StatusConflict || errorCode(body) != schema.ErrorCodeChannelSettingsConflict {
		return rows, fmt.Errorf("the control: with manage_channels back the restricted operator's change to R's private channel = %d %s, want 409 %s", status, body, schema.ErrorCodeChannelSettingsConflict)
	}
	status, body, err = r.api.do(http.MethodPost, "/v1/channels", schema.CreateChannelRequestV1{Name: name("made-11"), Visibility: schema.ChannelPrivate})
	if err := wantCreated("the control: with manage_channels back the restricted operator's eleventh channel", status, body, err); err != nil {
		return rows, err
	}
	var revoked schema.RevokeAllCredentialsResponseV1
	if err := r.api.call(http.MethodPost, "/v1/principals/"+itoa(victim.id)+"/credentials/revoke-all", nil, &revoked); err != nil {
		return rows, fmt.Errorf("the control: with manage_members back the restricted operator revokes a member's credentials: %w", err)
	}
	status, _, err = victim.api.do(http.MethodGet, "/v1/whoami", nil)
	if err != nil {
		return rows, err
	}
	if status != http.StatusUnauthorized {
		return rows, fmt.Errorf("the control: the member's credential after R's revoke-all = %d, want 401", status)
	}
	var renamedTo schema.RenamePrincipalResponseV1
	if err := r.api.call(http.MethodPut, "/v1/principals/"+itoa(rmember.id)+"/name", schema.RenamePrincipalRequestV1{Name: renamed}, &renamedTo); err != nil {
		return rows, fmt.Errorf("the control: with manage_members back the restricted operator renames a member: %w", err)
	}
	if err := r.api.call(http.MethodDelete, avatarPathOf(rmember.id), nil, nil); err != nil {
		return rows, fmt.Errorf("the control: with manage_members back the restricted operator removes a member's picture: %w", err)
	}
	var badges schema.ListProfileBadgesResponseV1
	if err := r.api.call(http.MethodGet, "/v1/badges", nil, &badges); err != nil {
		return rows, fmt.Errorf("the control: with manage_members back the restricted operator lists the badges: %w", err)
	}
	if !slices.ContainsFunc(badges.Badges, func(b schema.ProfileBadgeEntryV1) bool { return b.ID == badge.ID && b.Holders == 1 }) {
		return rows, fmt.Errorf("the restricted operator's refused removal took the member's badge: %+v", badges.Badges)
	}
	if err := r.api.call(http.MethodDelete, badgePathOf(rmember.id, badge.ID), nil, nil); err != nil {
		return rows, fmt.Errorf("the control: with manage_members back the restricted operator takes a badge off a member: %w", err)
	}

	// The restricted member: the voice and share routes.
	talker, err := w.newPerson(name("talker"), rchan)
	if err != nil {
		return rows, err
	}
	n, skipped, err := w.voiceMemberRows(rchan, talker, w.b.people[0])
	rows += n
	if err != nil {
		return rows, fmt.Errorf("the restricted member's voice rows: %w", err)
	}
	if w.lk != nil {
		// The live-media gates (issue #1217): a participant in a room, a
		// live share.
		n, err := w.voiceGateRows(rchan, name)
		rows += n
		if err != nil {
			return rows, fmt.Errorf("the restricted member's live voice rows: %w", err)
		}
		w.h.say("ok   voice gates: a member whose voice was switched off was removed before the PUT answered, a token signed before the switch was removed by the next pass, and a share whose share_screen was cut in the store was ended by the pass; a camera whose use_camera was cut in the store was ended by the pass, and a camera holder demoted to a role without use_camera had its camera withdrawn and audited within the bound; with the cell back each is entitled again")
	} else {
		skipped += "; the live-media voice gates (a participant removed when use_voice is cut, a share ended when share_screen is cut)"
	}
	if skipped != "" {
		w.h.say("     skipped, no LiveKit in this run: %s", skipped)
	}
	return rows, nil
}

// voiceMemberRows is the restricted member (design §7.7 item 1, issue #1190):
// a member of rchan whose voice switch is off, then whose column has lost share_screen, is
// refused at the voice routes naming the permission, and a person who is not
// in the channel still gets the channel's 404 (membership is read first).
// These need no LiveKit: use_voice is read before the room is looked at; the
// share claim sits behind the "voice is not configured" answer, so its row
// runs only when the run has LiveKit, and says so when it does not. It
// answers how many rows ran, and gives the column back.
func (w *world) voiceMemberRows(rchan string, talker, stranger *member) (rows int, skipped string, err error) {
	voice := "/v1/channels/" + rchan + "/voice"
	// The control, with the column as it is: not refused.
	for _, c := range []struct{ what, path string }{{"the voice presence", voice}, {"the voice occupancy", "/v1/voice/occupancy"}} {
		var doc json.RawMessage
		if err := talker.api.call(http.MethodGet, c.path, nil, &doc); err != nil {
			return rows, "", fmt.Errorf("the control: a member who holds use_voice reads %s: %w", c.what, err)
		}
	}
	// use_voice is cut by the person's own switch, which the permission ANDs
	// in for a member (issue #437): cutting the member column would end
	// every member's voice, B's open sockets among them.
	voiceSwitch := func(allowed bool) error {
		return w.op.call(http.MethodPut, "/v1/principals/"+itoa(talker.id)+"/voice-permission", schema.VoicePermissionRequestV1{VoiceAllowed: allowed}, nil)
	}
	if err := voiceSwitch(false); err != nil {
		return rows, "", fmt.Errorf("the owner switches the member's voice off: %w", err)
	}
	transmit := schema.VoiceTransmitReportV1{State: schema.VoiceTransmitStateStarted}
	for _, c := range []struct {
		what, method, path string
		body               any
	}{
		{"a member without use_voice at the voice session", http.MethodPost, voice + "/session", nil},
		{"a member without use_voice at the voice transmit report", http.MethodPost, voice + "/transmit", transmit},
		{"a member without use_voice at the voice presence", http.MethodGet, voice, nil},
		{"a member without use_voice at voice occupancy", http.MethodGet, "/v1/voice/occupancy", nil},
		{"a member without use_voice at the share claim", http.MethodPost, voice + "/share", nil},
		{"a member without use_voice at the camera claim", http.MethodPost, voice + "/camera", nil},
	} {
		status, body, err := talker.api.do(c.method, c.path, c.body)
		if err := refusedNaming(c.what, status, body, err, schema.ErrorCodeVoiceNotAllowed, schema.PermUseVoice); err != nil {
			return rows, "", err
		}
		rows++
	}
	// Membership first: a person outside the channel is told the channel
	// does not exist, not that voice is withheld.
	status, body, err := stranger.api.do(http.MethodGet, voice, nil)
	if err != nil {
		return rows, "", err
	}
	if _, err := checkAnswer(result{status: status, body: body}, channelNotFound); err != nil {
		return rows, "", fmt.Errorf("a person outside the channel at the voice presence, use_voice cut: %w", err)
	}
	rows++
	// use_voice back; share_screen cut from the member column (a share is
	// no one's now, so no live share is ended).
	if err := voiceSwitch(true); err != nil {
		return rows, "", err
	}
	for _, c := range []struct{ what, path string }{{"the voice presence", voice}, {"the voice occupancy", "/v1/voice/occupancy"}} {
		var doc json.RawMessage
		if err := talker.api.call(http.MethodGet, c.path, nil, &doc); err != nil {
			return rows, "", fmt.Errorf("the control: with the voice switch back the member reads %s: %w", c.what, err)
		}
	}
	if err := w.setCells(schema.PermissionRoleMember, false, schema.PermShareScreen); err != nil {
		return rows, "", fmt.Errorf("the owner cuts share_screen from the member column: %w", err)
	}
	if w.lk == nil {
		skipped = "the share claim of a member without share_screen (it sits behind voice_not_configured when LiveKit is not up)"
	} else {
		status, body, err := talker.api.do(http.MethodPost, voice+"/share", nil)
		if err := refusedNaming("a member without share_screen at the share claim", status, body, err, schema.ErrorCodeVoiceNotAllowed, schema.PermShareScreen); err != nil {
			return rows, "", err
		}
		rows++
	}
	if err := w.setCells(schema.PermissionRoleMember, true, schema.PermShareScreen); err != nil {
		return rows, "", fmt.Errorf("give the member column back: %w", err)
	}
	// With use_camera turned off for both columns (it is on by default since
	// #1361), the claim is refused naming it, 403 permission_denied, the
	// camera's own code. Like the share's, the claim sits behind "voice is
	// not configured".
	if w.lk == nil {
		skipped += "; the camera claim of a member without use_camera"
	} else {
		if err := w.setCameraCells(false); err != nil {
			return rows, "", err
		}
		status, body, err := talker.api.do(http.MethodPost, voice+"/camera", nil)
		if err := refusedNaming("a member without use_camera at the camera claim", status, body, err, schema.ErrorCodePermissionDenied, schema.PermUseCamera); err != nil {
			return rows, "", err
		}
		rows++
		// The control: with the camera back on for both columns (the
		// default), the claim is judged on its merits (no voice session), not
		// refused for the right.
		if err := w.setCameraCells(true); err != nil {
			return rows, "", err
		}
		status, body, err = talker.api.do(http.MethodPost, voice+"/camera", nil)
		if err != nil {
			return rows, "", err
		}
		if status != http.StatusConflict || errorCode(body) != schema.ErrorCodeVoiceNoSession {
			return rows, "", fmt.Errorf("the control: with use_camera on the camera claim of a member with no session = %d %s, want 409 %s", status, body, schema.ErrorCodeVoiceNoSession)
		}
	}
	if w.lk != nil {
		// The control: with the column back the claim is judged on its merits
		// (this member holds no voice session), not refused for the right.
		status, body, err := talker.api.do(http.MethodPost, voice+"/share", nil)
		if err != nil {
			return rows, "", err
		}
		if status == http.StatusForbidden && errorCode(body) == schema.ErrorCodeVoiceNotAllowed {
			return rows, "", fmt.Errorf("the control: with share_screen back the claim is still refused: %s", body)
		}
	}
	return rows, skipped, nil
}
