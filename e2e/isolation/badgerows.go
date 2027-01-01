package main

import (
	"fmt"
	"net/http"
	"slices"

	"github.com/njdaniel/conch/pkg/schema"
)

// Profile badges (issue #3790, docs/design/profile-badges.md §7, §8). A badge's
// name can be private ("Belgium trip"): only a holder of manage_members reads
// the list of them, and everyone else learns of one from the row of a wearer
// they may know. The matrix rows refuse B's members every badge route, the
// same about A's member as about an id nobody has; the hide-members phase
// reads who wears what with see_member_directory off for members (personal)
// and on (group), and watches whom a change is told to.

func badgePathOf(principal, badge int64) string {
	return "/v1/principals/" + id(principal) + "/badges/" + id(badge)
}

func badgeMatrixRows() []row {
	operator := func(route, what string, pick func(*world) subject, p func(w *world, s subject) probe) row {
		return row{route: route, what: what, pick: pick, probe: p, want: operatorOnly}
	}
	badge := schema.ProfileBadgeRequestV1{Name: "Painter", Icon: schema.ProfileBadgeIconBrush, Colour: schema.ProfileBadgeColourPink}
	return []row{
		operator("GET /v1/badges", "lists the badges", nil, func(*world, subject) probe { return get("/v1/badges") }),
		operator("POST /v1/badges", "makes a badge", nil, func(*world, subject) probe { return post("/v1/badges", badge) }),
		operator("PUT /v1/badges/{id}", "changes a badge", nil, func(*world, subject) probe { return put("/v1/badges/1", badge) }),
		operator("DELETE /v1/badges/{id}", "deletes a badge", nil, func(*world, subject) probe { return del("/v1/badges/1") }),
		operator("PUT /v1/principals/{id}/badges/{badge_id}", "gives an A member a badge", aMember, func(_ *world, s subject) probe {
			return put(badgePathOf(s.id, 1), nil)
		}),
		operator("DELETE /v1/principals/{id}/badges/{badge_id}", "takes a badge off an A member", aMember, func(_ *world, s subject) probe {
			return del(badgePathOf(s.id, 1))
		}),
	}
}

// hideBadges are the two badges of the hide-members world: shared, on alice
// and her channel's agent, and private, on bob and zed, whom alice may not know.
type hideBadges struct{ shared, private schema.ProfileBadgeV1 }

// makeBadge makes a badge as the owner and gives it to each of wearers.
func (w *world) makeBadge(name string, wearers ...int64) (schema.ProfileBadgeV1, error) {
	var b schema.ProfileBadgeV1
	if err := w.op.call(http.MethodPost, "/v1/badges", schema.ProfileBadgeRequestV1{Name: name, Icon: schema.ProfileBadgeIconStar, Colour: schema.ProfileBadgeColourGreen}, &b); err != nil {
		return b, fmt.Errorf("the owner makes a badge: %w", err)
	}
	for _, id := range wearers {
		if err := w.op.call(http.MethodPut, badgePathOf(id, b.ID), nil, nil); err != nil {
			return b, fmt.Errorf("the owner gives principal %d a badge: %w", id, err)
		}
	}
	return b, nil
}

// setHideBadges makes the world's badges before the cell is cut. The private
// one's name is a marker in alice's register: no route she reads, and no frame
// she is sent, holds it while the cell is off.
func (w *world) setHideBadges(hw *hideWorld) error {
	var err error
	if hw.badges.private, err = w.makeBadge("trip-"+w.names.tag("trip-*"), hw.bob.id, hw.zed.id); err != nil {
		return err
	}
	hw.marks.str("the name of bob's badge", hw.badges.private.Name)
	hw.badges.shared, err = w.makeBadge("club-"+w.names.tag("club-*"), hw.alice.id, hw.agent.id)
	return err
}

// checkBadges reads the badges in alice's directory and in her channel's
// member list: her own and the agent's in either phase, bob's and zed's, with
// their rows, only once the cell is on (group).
func (w *world) checkBadges(hw *hideWorld, phase string, group bool) (int, error) {
	wears := func(got []schema.ProfileBadgeV1, want schema.ProfileBadgeV1) bool {
		want.Beside = true
		return slices.Equal(got, []schema.ProfileBadgeV1{want})
	}
	listed, _, _, _, err := directoryOf(hw.alice.api, 200)
	if err != nil {
		return 0, err
	}
	for _, m := range []*member{hw.alice, hw.agent} {
		if got := listed[m.id].Badges; !wears(got, hw.badges.shared) {
			return 0, fmt.Errorf("%s: alice's directory shows %s wearing %+v, want the shared badge", phase, m.name, got)
		}
	}
	for _, m := range []*member{hw.bob, hw.zed} {
		if row, ok := listed[m.id]; ok != group || group && !wears(row.Badges, hw.badges.private) {
			return 0, fmt.Errorf("%s: alice's directory lists %s = %v, wearing %+v", phase, m.name, ok, row.Badges)
		}
	}
	var members schema.ListChannelMembersResponseV1
	if err := hw.alice.api.call(http.MethodGet, "/v1/channels/"+hw.p1+"/members", nil, &members); err != nil {
		return 1, err
	}
	for _, m := range members.Members {
		if on := m.PrincipalID == hw.alice.id || m.PrincipalID == hw.agent.id; on != wears(m.Badges, hw.badges.shared) {
			return 1, fmt.Errorf("%s: alice's member list shows %s wearing %+v", phase, m.Name, m.Badges)
		}
	}
	return 2, nil
}

// hideBadgeSignals changes each badge with the cell off and requires that the
// directory signal reaches the owner and whoever may know a wearer, and nobody
// else: alice is told nothing of a badge that only bob and zed wear.
func (w *world) hideBadgeSignals(hw *hideWorld) (int, error) {
	recolour := func(b *schema.ProfileBadgeV1) func() error {
		return func() error {
			b.Colour = schema.ProfileBadgeColourPink
			return w.op.call(http.MethodPut, "/v1/badges/"+id(b.ID), schema.ProfileBadgeRequestV1{Name: b.Name, Icon: b.Icon, Colour: b.Colour}, nil)
		}
	}
	if err := hw.signalStep("the badge of bob and zed changes", recolour(&hw.badges.private), hw.bobF, hw.zedF, hw.ownerF); err != nil {
		return 0, err
	}
	if err := hw.signalStep("the badge of alice and the agent changes", recolour(&hw.badges.shared), hw.aliceF, hw.ownerF); err != nil {
		return 1, err
	}
	if err := hw.signalStep("zed takes off his badge", func() error {
		return hw.zed.api.call(http.MethodDelete, badgePathOf(hw.zed.id, hw.badges.private.ID), nil, nil)
	}, hw.zedF, hw.ownerF); err != nil {
		return 2, err
	}
	if err := hw.signalStep("zed gets his badge back", func() error {
		return w.op.call(http.MethodPut, badgePathOf(hw.zed.id, hw.badges.private.ID), nil, nil)
	}, hw.zedF, hw.ownerF); err != nil {
		return 3, err
	}
	return 4, nil
}
