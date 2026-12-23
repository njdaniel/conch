package main

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/njdaniel/conch/pkg/schema"
)

// The personal-preset phase (issue #1017, ADR-014, docs/design/admin-roles.md
// §7.7 item 3; it replaces community-model §13.9's hide-members phase and
// absorbs it when #988 lands). The owner, through the real
// PUT /v1/permissions:
//
//  1. applies preset personal, which turns every member permission off but
//     use_voice, share_screen and use_camera, as the owner's restricted
//     setup choice through PUT /v1/permissions/setup (Permissions V2 B1b,
//     issue #2675), which must find the choice pending and be refused a
//     second time;
//  2. member link creation is refused, 403 invite_not_allowed naming
//     make_member_links (design §7.4: one code per question, whichever check
//     refused), by v2; v1 answers 409 invite_kind_retired to a member
//     whatever the right (issue #990);
//  3. member channel creation is refused, 403 permission_denied naming the
//     create permission for the body's visibility;
//  4. the directory rows (issue #1190, community-model §13.9; hiderows.go):
//     the directory narrows to the people the viewer may know, bob's and
//     zed's names and ids are markers in alice's register across the routes
//     she reads, carol is known through her link, the authors route names
//     the departed author alone, and conch.directory_changed.v1 reaches
//     only the viewers whose answer changed;
//  5. applies preset group, which chooses the Community profile (Permissions
//     V2 B6, issue #3159, D-B6-2), after which link and public channel
//     creation work again, private channel creation stays refused (Community
//     leaves it off), the directory widens and the signal arrives.
//
// The member profiles themselves, each with the matrix run under it, are
// the profile phase (profiles.go).
//
// Both applications are signalled to the four sockets the phase holds open.

// chooseRestricted makes the owner's setup choice restricted through the
// real PUT /v1/permissions/setup (Permissions V2 B1b, issue #2675): the
// personal preset, applied once, with every cell written. The choice must
// still be pending here (the harness bootstraps with no terminal and no
// --members), the answer must be the personal column and the Private
// profile (issue #3159), and a second choice is refused 409
// setup_already_chosen.
func (w *world) chooseRestricted() error {
	var doc schema.PermissionsResponseV1
	if err := w.op.call(http.MethodGet, "/v1/permissions", nil, &doc); err != nil {
		return err
	}
	if doc.SetupChoice != schema.SetupChoicePending {
		return fmt.Errorf("the setup choice is %q before the phase, want pending", doc.SetupChoice)
	}
	var out schema.PermissionsResponseV1
	if err := w.op.call(http.MethodPut, "/v1/permissions/setup",
		schema.PermissionsSetupRequestV1{Choice: schema.SetupChoiceRestricted, Revision: doc.Revision}, &out); err != nil {
		return err
	}
	if out.SetupChoice != schema.SetupChoiceRestricted || out.Preset != schema.PresetPersonal || out.Profile != schema.ProfilePrivate {
		return fmt.Errorf("the restricted choice answered setup_choice %q preset %q profile %q, want restricted, personal and private", out.SetupChoice, out.Preset, out.Profile)
	}
	status, body, err := w.op.do(http.MethodPut, "/v1/permissions/setup",
		schema.PermissionsSetupRequestV1{Choice: schema.SetupChoiceOpen, Revision: out.Revision})
	if err != nil {
		return err
	}
	if status != http.StatusConflict || !strings.Contains(string(body), schema.ErrorCodeSetupAlreadyChosen) {
		return fmt.Errorf("a second setup choice = %d %s, want 409 %s", status, body, schema.ErrorCodeSetupAlreadyChosen)
	}
	return nil
}

// applyPreset applies a preset as the owner, through the real PUT. A preset
// chooses its member profile (issue #3159): group Community, personal
// Private.
func (w *world) applyPreset(p schema.PermissionPreset) error {
	var doc schema.PermissionsResponseV1
	if err := w.op.call(http.MethodGet, "/v1/permissions", nil, &doc); err != nil {
		return err
	}
	return w.op.call(http.MethodPut, "/v1/permissions", schema.PutPermissionsRequestV1{Revision: doc.Revision, Preset: p}, nil)
}

// wantCreated requires a 201 answer.
func wantCreated(what string, status int, body []byte, err error) error {
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if status != http.StatusCreated {
		return fmt.Errorf("%s = %d %s, want 201", what, status, body)
	}
	return nil
}

// presetPhase runs the personal-preset phase. It answers how many rows were
// run.
func (w *world) presetPhase() (int, error) {
	tag := newTag(w.tag, w.btag, w.ptag, w.qtag)
	name := func(s string) string { return "pre-" + tag + "-" + s }
	room := name("room")
	if err := w.op.call(http.MethodPost, "/v0/channels", schema.CreateChannelRequest{Name: room}, nil); err != nil {
		return 0, err
	}
	m, err := w.newPerson(name("member"), room)
	if err != nil {
		return 0, err
	}
	// The person's own brake is open, so that the column is what decides.
	if err := w.op.call(http.MethodPut, "/v1/principals/"+itoa(m.id)+"/invite-permission", schema.InvitePermissionRequestV1{MayInvite: true}, nil); err != nil {
		return 0, err
	}
	memberLink := func() (int, []byte, error) {
		return m.api.do(http.MethodPost, "/v2/invites", schema.CreateInviteRequestV2{Kind: schema.InviteKindMember})
	}
	createChannel := func(vis schema.ChannelVisibility, label string) (int, []byte, error) {
		return m.api.do(http.MethodPost, "/v1/channels", schema.CreateChannelRequestV1{Name: name(label), Visibility: vis})
	}

	// The control: before the preset, a member makes a member link.
	status, body, err := memberLink()
	if err := wantCreated("a member's member link before the preset", status, body, err); err != nil {
		return 0, err
	}

	// The hide-members world (hiderows.go), made while members still hold
	// see_member_directory, with its sockets open.
	mtag := newTag(w.tag, w.btag, w.ptag, w.qtag, tag)
	hw, err := w.buildHideWorld(name, mtag, newTag(w.tag, w.btag, w.ptag, w.qtag, tag, mtag))
	if err != nil {
		return 0, fmt.Errorf("the hide-members world: %w", err)
	}
	defer hw.closeSockets()

	// 1. Personal, as the owner's restricted setup choice through the real
	// PUT /v1/permissions/setup (issue #2675), which has the effects of
	// PUT /v1/permissions: every member and operator with a socket is told
	// the directory may have changed.
	if err := hw.signalStep("the owner applies personal",
		w.chooseRestricted,
		hw.aliceF, hw.bobF, hw.zedF, hw.ownerF); err != nil {
		return 0, fmt.Errorf("the owner applies personal: %w", err)
	}
	rows := 0

	// 2. Member link creation: invite_not_allowed, make_member_links.
	status, body, err = memberLink()
	if err := refusedNaming("a member makes a member link under personal", status, body, err, schema.ErrorCodeInviteNotAllowed, schema.PermMakeMemberLinks); err != nil {
		return rows, err
	}
	rows++
	status, body, err = m.api.do(http.MethodPost, "/v1/invites", schema.CreateInviteRequestV1{Kind: schema.InviteKindPersonal, Channels: []string{room}})
	// The v1 route refuses every caller before it looks at the body (issues
	// #990, #1134): 409 invite_kind_retired, naming no permission.
	if err != nil {
		return rows, fmt.Errorf("a member makes a v1 link under personal: %w", err)
	}
	if e, derr := errorOf(body); status != http.StatusConflict || derr != nil || e.Code != schema.ErrorCodeInviteKindRetired || e.Permission != "" {
		return rows, fmt.Errorf("a member makes a v1 link under personal = %d %s, want 409 %s naming no permission", status, body, schema.ErrorCodeInviteKindRetired)
	}
	rows++

	// 3. Member channel creation: permission_denied, the permission of the
	// visibility asked.
	for _, c := range []struct {
		vis  schema.ChannelVisibility
		perm schema.Permission
	}{
		{schema.ChannelPublic, schema.PermCreatePublicChannels},
		{schema.ChannelPrivate, schema.PermCreatePrivateChannels},
	} {
		status, body, err := createChannel(c.vis, "denied-"+string(c.vis))
		if err := refusedNaming("a member creates a "+string(c.vis)+" channel under personal", status, body, err, schema.ErrorCodePermissionDenied, c.perm); err != nil {
			return rows, err
		}
		rows++
	}

	// 3b. The camera (issue #1241, ADR-015 as amended by #1361): personal
	// keeps use_camera, as group does, so a member's claim is not refused for
	// the right; it is judged on its merits (this member holds no voice
	// session). The claim sits behind "voice is not configured", so the row
	// runs only with LiveKit.
	if w.lk != nil {
		if err := cameraNotRefused(m, room, "personal"); err != nil {
			return rows, err
		}
		rows++
	}

	// 4. The directory rows: under personal the member column lacks
	// see_member_directory, so the directory lists the may-know list (scope
	// shared_channels) and community-model §13.9's rows run.
	n, err := w.hidePersonalRows(hw)
	rows += n
	if err != nil {
		return rows, fmt.Errorf("the directory under personal: %w", err)
	}

	// 5. Group: it chooses Community (issue #3159), so links and public
	// channels come back and private channels stay the owner's and the
	// operators'.
	if err := hw.signalStep("the owner applies group",
		func() error { return w.applyPreset(schema.PresetGroup) },
		hw.aliceF, hw.bobF, hw.zedF, hw.ownerF); err != nil {
		return rows, fmt.Errorf("the owner applies group: %w", err)
	}
	status, body, err = memberLink()
	if err := wantCreated("a member's member link after group", status, body, err); err != nil {
		return rows, err
	}
	status, body, err = createChannel(schema.ChannelPublic, "back")
	if err := wantCreated("a member creates a public channel after group", status, body, err); err != nil {
		return rows, err
	}
	status, body, err = createChannel(schema.ChannelPrivate, "still-denied")
	if err := refusedNaming("a member creates a private channel after group (Community)", status, body, err, schema.ErrorCodePermissionDenied, schema.PermCreatePrivateChannels); err != nil {
		return rows, err
	}
	rows += 3
	// Community keeps use_camera, as the defaults do (#1361).
	if w.lk != nil {
		if err := cameraNotRefused(m, room, "group"); err != nil {
			return rows, err
		}
		rows++
	}
	// The directory widens to everyone (the signal arrived above, on every
	// socket).
	n, err = w.hideGroupRows(hw)
	rows += n
	if err != nil {
		return rows, fmt.Errorf("the directory under group: %w", err)
	}
	return rows, nil
}

// cameraNotRefused checks that a member's camera claim under preset is
// judged on its merits, not refused for the right: both presets keep
// use_camera (issue #1361). This member holds no voice session, so the
// answer is 409 voice_no_session.
func cameraNotRefused(m *member, room, preset string) error {
	status, body, err := m.api.do(http.MethodPost, "/v1/channels/"+room+"/voice/camera", nil)
	if err != nil {
		return fmt.Errorf("a member claims a camera under %s: %w", preset, err)
	}
	if status != http.StatusConflict || errorCode(body) != schema.ErrorCodeVoiceNoSession {
		return fmt.Errorf("a member claims a camera under %s = %d %s, want 409 %s (judged on its merits, not refused for use_camera)", preset, status, body, schema.ErrorCodeVoiceNoSession)
	}
	return nil
}
