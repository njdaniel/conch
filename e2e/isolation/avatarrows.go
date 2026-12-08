package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"

	"github.com/njdaniel/conch/pkg/schema"
)

// Avatars (issue #2596, docs/design/avatars.md §3.6). A picture is seen by
// exactly who may learn the name: the matrix rows hold B's members off A's
// pictures where the answer must not say whether one exists, and the
// hide-members phase runs the rows of §3.6 with see_member_directory off for
// members (personal) and on (group).

var avatarNotFound = answer{http.StatusNotFound, schema.ErrorCodeAvatarNotFound}

func avatarPathOf(n int64) string { return "/v1/principals/" + id(n) + "/avatar" }

// avatarMatrixRows: setting or removing another's picture is the caller's
// own or nobody's, refused before the id is looked up, the same for A's
// member as for an id nobody has; A's hidden principal and A's agent have
// no picture to fetch, the same 404 as the ghost's.
func avatarMatrixRows() []row {
	operator := func(what string, method string, p func(path string) probe) row {
		return row{route: method + " /v1/principals/{id}/avatar", what: what, pick: aMember, want: operatorOnly,
			probe: func(_ *world, s subject) probe { return p(avatarPathOf(s.id)) }}
	}
	fetch := func(what string, pick func(*world) subject) row {
		return row{route: "GET /v1/principals/{id}/avatar", what: what, pick: pick, want: avatarNotFound,
			probe: func(_ *world, s subject) probe { return get(avatarPathOf(s.id)) }}
	}
	return []row{
		operator("sets an A member's picture", http.MethodPut, func(path string) probe {
			return probe{method: http.MethodPut, path: path, raw: avatarPNG(1), contentType: "image/png"}
		}),
		operator("removes an A member's picture", http.MethodDelete, del),
		fetch("fetches the picture of A's hidden principal", aHidden),
		fetch("fetches the picture of A's agent", aAgent),
	}
}

// avatarPNG is a small picture, one per seed.
func avatarPNG(seed int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	for i := range img.Pix {
		img.Pix[i] = uint8(seed * (i + 7)) // #nosec G115 -- a test pattern: wrapping mod 256 is intended
	}
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 255
	}
	img.SetNRGBA(0, 0, color.NRGBA{R: uint8(seed), A: 255}) // #nosec G115 -- a test pattern: wrapping mod 256 is intended
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		panic(err) // an in-memory encode of a valid image does not fail
	}
	return b.Bytes()
}

// setHideAvatars gives alice, the departed author, carol, bob and zed a
// picture each, before the cell is cut; the owner and the agent have none.
func (hw *hideWorld) setHideAvatars() error {
	for i, m := range []*member{hw.alice, hw.dep, hw.carol, hw.bob, hw.zed} {
		status, body, err := m.api.send(http.MethodPut, avatarPathOf(m.id), "image/png", avatarPNG(i+1))
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return fmt.Errorf("%s sets her picture: %d %s", m.name, status, body)
		}
	}
	return nil
}

// checkAvatars runs §3.6's rows as alice and as bob: each target a viewer
// may know (or read a message of) is a 200 PNG, every other one is the
// ghost's 404, byte for byte. group is true with the cell on.
func (w *world) checkAvatars(hw *hideWorld, phase string, group bool) (int, error) {
	owner := &member{name: "the owner", id: hw.owner}
	type target struct {
		who  *member
		sees bool
	}
	viewers := []struct {
		who     *member
		targets []target
	}{
		{hw.alice, []target{
			{hw.alice, true},
			{hw.dep, true},   // a departed author of a message she reads
			{hw.carol, true}, // joined through her link
			{owner, false},   // known, with no picture
			{hw.agent, false},
			{hw.bob, group},
			{hw.zed, group},
		}},
		{hw.bob, []target{
			{hw.bob, true},
			{hw.alice, group},
			{hw.carol, group},
			{hw.dep, group},
			{hw.agent, false},
		}},
	}
	rows := 0
	for _, v := range viewers {
		gStatus, gBody, _, err := v.who.api.request(http.MethodGet, avatarPathOf(987654321), "", nil)
		if err != nil {
			return rows, err
		}
		if _, err := checkAnswer(result{status: gStatus, body: gBody}, avatarNotFound); err != nil {
			return rows, fmt.Errorf("%s: %s fetches a ghost's picture: %w", phase, v.who.name, err)
		}
		for _, t := range v.targets {
			status, body, hdr, err := v.who.api.request(http.MethodGet, avatarPathOf(t.who.id), "", nil)
			if err != nil {
				return rows, err
			}
			rows++
			if t.sees {
				if status != http.StatusOK || hdr.Get("Content-Type") != schema.AvatarMediaType || !bytes.HasPrefix(body, []byte("\x89PNG\r\n\x1a\n")) {
					return rows, fmt.Errorf("%s: %s fetches %s's picture: %d %s, want 200 image/png", phase, v.who.name, t.who.name, status, hdr.Get("Content-Type"))
				}
				continue
			}
			if status != gStatus || !bytes.Equal(body, gBody) {
				return rows, fmt.Errorf("%s: %s fetches %s's picture: %d %s, want the ghost's %d %s", phase, v.who.name, t.who.name, status, body, gStatus, gBody)
			}
		}
	}
	return rows, nil
}
