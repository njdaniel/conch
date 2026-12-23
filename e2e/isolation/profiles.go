package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/njdaniel/conch/pkg/schema"
)

// The member-profile phase (Permissions V2 B6, issue #3159, design 03 §4.4
// and §11 B6). For each profile the server offers, in the server's order
// (Private, Community, Workplace), the owner, through the real
// PUT /v1/permissions:
//
//  1. chooses the profile, and the answer carries it as the stored label
//     with the profile's member cells and channel cap;
//  2. a member's acts that the profile decides (a member link, a public and
//     a private channel) are allowed or refused as its member cells say,
//     each refusal naming its permission;
//  3. the isolation matrix's core rows (the sockets, channels, messages,
//     approvals, invites and directory of the cross-group matrix) and the
//     person stream's rows run again as one of B's members: whatever a
//     profile grants members, nothing of A's is reached. A row a member
//     cell decides (profileDecided) is asked the profile's refusal where
//     the profile turns the cell off. The rest of the matrix ran under the
//     defaults already; its recovery rows draw on a server-wide redemption
//     limit that a second run would wait on for minutes, and nothing in
//     them reads a member cell.
//
// It runs right after the first matrix, while the world is as that matrix
// found it, and before the setup choice, which it leaves pending: choosing
// a profile through PUT /v1/permissions is not the setup choice.
//
// The phase reads each profile's cells from the document the server sends,
// so it holds no copy of the table; the store's own test holds the literal
// one. It ends by putting the member column and the channel cap back to the
// defaults the phases after it were written for, through the same PUT, and
// that edit turns the label custom.

// chooseProfile chooses p as the owner, through the real PUT, and checks
// the answer: the label is p and the member cells are the profile's.
func (w *world) chooseProfile(p schema.MemberProfileV1) error {
	var doc schema.PermissionsResponseV1
	if err := w.op.call(http.MethodGet, "/v1/permissions", nil, &doc); err != nil {
		return err
	}
	var out schema.PermissionsResponseV1
	if err := w.op.call(http.MethodPut, "/v1/permissions", schema.PutPermissionsRequestV1{Revision: doc.Revision, Profile: p.Profile}, &out); err != nil {
		return err
	}
	if out.Profile != p.Profile {
		return fmt.Errorf("choosing %s answered profile %q", p.Profile, out.Profile)
	}
	if out.Revision <= doc.Revision {
		return fmt.Errorf("choosing %s left the revision at %d", p.Profile, out.Revision)
	}
	for _, row := range out.Rows {
		if row.MemberFixed {
			continue
		}
		if want := slices.Contains(p.Member, row.Permission); row.Member != want {
			return fmt.Errorf("after %s the member cell %s is %t, want %t", p.Profile, row.Permission, row.Member, want)
		}
	}
	for _, l := range p.Limits {
		for _, got := range out.Limits {
			if got.Limit == l.Limit && (got.Effective == nil || l.Value == nil || *got.Effective != *l.Value) {
				return fmt.Errorf("after %s the limit %s is %v, want %v", p.Profile, l.Limit, got.Effective, l.Value)
			}
		}
	}
	return nil
}

// profileMatrixRows are the matrix rows run under each profile.
func profileMatrixRows() []row {
	return slices.Concat(coreMatrixRows(), personMatrixRows())
}

// profileDecided are the matrix rows whose answer a member cell decides,
// keyed by route and what. Under a profile that turns the cell off, the row
// is asked the profile's refusal instead, which comes before anything of
// A's is read (and its ghost gets the same).
var profileDecided = map[string]struct {
	perm  schema.Permission
	under func(r row) row
}{
	"POST /v1/channels|makes a channel with A's private channel's name": {schema.PermCreatePrivateChannels, func(r row) row {
		r.want, r.after = answer{http.StatusForbidden, schema.ErrorCodePermissionDenied}, nil
		return r
	}},
	"POST /v2/invites|makes a link landing in A's channel": {schema.PermMakeMemberLinks, func(r row) row {
		r.want = answer{http.StatusForbidden, schema.ErrorCodeInviteNotAllowed}
		return r
	}},
	// A member link works only while its maker may make one: under a
	// profile without the cell the code answers as one that never existed.
	"POST /v2/invites/preview|previews A's member link": {schema.PermMakeMemberLinks, func(r row) row {
		r.own, r.inspect, r.want = false, nil, answer{http.StatusNotFound, schema.ErrorCodeInviteInvalid}
		return r
	}},
	"GET /v1/directory/members|lists the community's members": {schema.PermSeeMemberDirectory, func(r row) row {
		r.inspect = checkHiddenDirectoryOfB
		return r
	}},
}

// rateBound are the routes whose refusals draw on a rate limit (sign-in and
// proof per address, device links per person, refused member additions
// per manager): asked again
// under each profile they would answer 429, and none reads a member cell.
var rateBound = []string{"POST /v1/login", "POST /v1/login/totp", "POST /v1/reauth", "POST /v1/password/", "POST /v1/sign-in-links/"}

// rowsUnder is profileMatrixRows as asked under p: the rows a member cell
// decides take p's answer; the rows that spend B's spare credential (spent
// by the first matrix), the rows sent as B's manager and the rate-bound
// routes are left out.
func rowsUnder(p schema.MemberProfileV1) []row {
	var out []row
	for _, r := range profileMatrixRows() {
		if r.spare || r.manager || slices.ContainsFunc(rateBound, func(prefix string) bool {
			return r.route == prefix || (strings.HasSuffix(prefix, "/") && strings.HasPrefix(r.route, prefix))
		}) {
			continue
		}
		if d, ok := profileDecided[r.route+"|"+r.what]; ok && !slices.Contains(p.Member, d.perm) {
			r = d.under(r)
		}
		out = append(out, r)
	}
	return out
}

// checkHiddenDirectoryOfB checks a member of B's list of the community
// under a profile without see_member_directory: the list is the people she
// may know (scope shared_channels), and none of A's people is in it.
func checkHiddenDirectoryOfB(w *world, _ api, body []byte) error {
	var page schema.ServerMembersResponseV1
	if err := json.Unmarshal(body, &page); err != nil {
		return fmt.Errorf("the directory is not a member list: %w", err)
	}
	if err := page.Validate(); err != nil {
		return err
	}
	if page.Scope != schema.DirectoryScopeSharedChannels {
		return fmt.Errorf("the directory's scope is %q, want shared_channels", page.Scope)
	}
	for _, a := range w.a.people {
		if bytes.Contains(body, []byte(a.name)) {
			return fmt.Errorf("the hidden directory names A's %s", a.name)
		}
	}
	return nil
}

// profilePhase runs the member-profile phase. It answers how many rows were
// run.
func (w *world) profilePhase() (int, error) {
	var doc schema.PermissionsResponseV1
	if err := w.op.call(http.MethodGet, "/v1/permissions", nil, &doc); err != nil {
		return 0, err
	}
	var order []schema.MemberProfile
	for _, p := range doc.Profiles {
		order = append(order, p.Profile)
	}
	if !slices.Equal(order, schema.MemberProfiles) {
		return 0, fmt.Errorf("the server offers profiles %v, want %v", order, schema.MemberProfiles)
	}
	tag := newTag(w.tag, w.btag, w.ptag, w.qtag)
	name := func(s string) string { return "prf-" + tag + "-" + s }
	room := name("room")
	if err := w.op.call(http.MethodPost, "/v0/channels", schema.CreateChannelRequest{Name: room}, nil); err != nil {
		return 0, err
	}
	rows := 0
	for _, p := range doc.Profiles {
		if err := w.chooseProfile(p); err != nil {
			return rows, err
		}
		// A new member per profile, with the brake open, so that the
		// profile's cells are what decides and no earlier count binds.
		m, err := w.newPerson(name(string(p.Profile)+itoa(int64(rows))), room)
		if err != nil {
			return rows, err
		}
		if err := w.op.call(http.MethodPut, "/v1/principals/"+itoa(m.id)+"/invite-permission", schema.InvitePermissionRequestV1{MayInvite: true}, nil); err != nil {
			return rows, err
		}
		acts := []struct {
			perm schema.Permission
			act  func() (int, []byte, error)
			code string
		}{
			{schema.PermMakeMemberLinks, func() (int, []byte, error) {
				return m.api.do(http.MethodPost, "/v2/invites", schema.CreateInviteRequestV2{Kind: schema.InviteKindMember})
			}, schema.ErrorCodeInviteNotAllowed},
			{schema.PermCreatePublicChannels, func() (int, []byte, error) {
				return m.api.do(http.MethodPost, "/v1/channels", schema.CreateChannelRequestV1{Name: name(string(p.Profile) + "-pub" + itoa(int64(rows))), Visibility: schema.ChannelPublic})
			}, schema.ErrorCodePermissionDenied},
			{schema.PermCreatePrivateChannels, func() (int, []byte, error) {
				return m.api.do(http.MethodPost, "/v1/channels", schema.CreateChannelRequestV1{Name: name(string(p.Profile) + "-prv" + itoa(int64(rows))), Visibility: schema.ChannelPrivate})
			}, schema.ErrorCodePermissionDenied},
		}
		for _, a := range acts {
			what := fmt.Sprintf("under %s, a member's act needing %s", p.Profile, a.perm)
			status, body, err := a.act()
			if slices.Contains(p.Member, a.perm) {
				err = wantCreated(what, status, body, err)
			} else {
				err = refusedNaming(what, status, body, err, a.code, a.perm)
			}
			if err != nil {
				return rows, err
			}
			rows++
		}
		n, err := w.runMatrix(w.b.people[0], rowsUnder(p))
		rows += n
		if err != nil {
			return rows, fmt.Errorf("the matrix under %s: %w", p.Profile, err)
		}
	}
	return rows, w.restoreMemberColumn(doc)
}

// restoreMemberColumn puts the member column and the limits a profile names
// back as they were in start, through the real PUT as hand edits, and
// checks that the edit made the label custom (ADR-014 amendment B6-A).
func (w *world) restoreMemberColumn(start schema.PermissionsResponseV1) error {
	var doc schema.PermissionsResponseV1
	if err := w.op.call(http.MethodGet, "/v1/permissions", nil, &doc); err != nil {
		return err
	}
	var changes []schema.PermissionChangeV1
	for _, row := range start.Rows {
		if !row.MemberFixed {
			changes = append(changes, schema.PermissionChangeV1{Permission: row.Permission, Role: schema.PermissionRoleMember, Granted: row.Member})
		}
	}
	var out schema.PermissionsResponseV1
	if err := w.op.call(http.MethodPut, "/v1/permissions", schema.PutPermissionsRequestV1{Revision: doc.Revision, Changes: changes}, &out); err != nil {
		return fmt.Errorf("the member column back: %w", err)
	}
	var limits []schema.PermissionLimitChangeV1
	for _, l := range start.Limits {
		named := slices.ContainsFunc(start.Profiles, func(p schema.MemberProfileV1) bool {
			return slices.ContainsFunc(p.Limits, func(c schema.PermissionLimitChangeV1) bool { return c.Limit == l.Limit })
		})
		if named {
			limits = append(limits, schema.PermissionLimitChangeV1{Limit: l.Limit, Value: l.Value, Clear: l.Value == nil})
		}
	}
	if len(limits) > 0 {
		if err := w.op.call(http.MethodPut, "/v1/permissions", schema.PutPermissionsRequestV1{Revision: out.Revision, Limits: limits}, &out); err != nil {
			return fmt.Errorf("the limits back: %w", err)
		}
	}
	if out.Profile != schema.ProfileCustom {
		return fmt.Errorf("after the member column was edited back the label is %q, want custom", out.Profile)
	}
	for i, row := range out.Rows {
		if row.Member != start.Rows[i].Member {
			return fmt.Errorf("the member cell %s is %t after the edit back, want %t", row.Permission, row.Member, start.Rows[i].Member)
		}
	}
	return nil
}
