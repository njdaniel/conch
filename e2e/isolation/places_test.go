package main

import (
	"net/http"
	"strings"
	"testing"
)

// avatarHash is the hash of a picture the hide-members phase sets.
const avatarHash = "6ab7d85dd422067024a5f7af37676fd8cc0d6863132a4f4fe0cd855982bfe6ee"

// TestLeakMessage: a failure says which piece was found, in which field, and
// what that field holds, and shows no secret.
func TestLeakMessage(t *testing.T) {
	const (
		token   = "conch_AbCdEfGhIjKlMnOpQrStUvWxYz0123456789_uhokovAA"
		ticket  = "conch_wst_AbCdEfGhIjKlMnOpQrStUvWxYz01234uhokovAAAAA"
		special = "a passphrase holding pvbuhokov itself"
	)
	h := &harness{secrets: map[string]string{}}
	h.secret("a credential", token)
	h.secret("a password", special)
	register := func(room string) *markers {
		m := newMarkers(h.redact)
		m.str("the room's name", room)
		m.secret("an A credential", "conch_tok_abcdefghijklmnop")
		return m
	}
	members := func(name string) string {
		return `{"members":[{"id":5,"name":"bravo-bea"},{"id":60,"name":"` + name + `","avatar_sha256":"` + avatarHash + `"}],"scope":"everyone"}`
	}
	for _, tc := range []struct {
		name, room, body string
		want             []string
		not              []string
	}{
		// The names as they were drawn before issue #3695: the tag of six
		// hexadecimal digits is in an avatar's hash.
		{"a chance match in a hash", "pvb" + avatarHash[8:14], members("alice"),
			[]string{"a piece of A's text (the room's name)", `"d42206" in members[1].avatar_sha256, which is "` + avatarHash + `"`}, nil},
		{"a chance match of the prefix's last letter", "pvbd85ddf", `{"sha256":"0bd85dd0"}`,
			[]string{`"bd85dd" in sha256, which is "0bd85dd0"`}, nil},
		{"a real leak shows the whole name", "pvbuhokov", members("pvbuhokov"),
			[]string{`"pvbuhokov" in members[1].name, which is "pvbuhokov"`}, nil},
		{"a name cut short", "pvbuhokov", `{"snippet":["x","at pvbuho…"]}`, []string{`"pvbuho" in snippet[1], which is "at pvbuho…"`}, nil},
		{"a key", "pvbuhokov", `{"counts":{"pvbuhokov":2}}`, []string{`"pvbuhokov" in the name of the field counts.pvbuhokov`}, nil},
		{"several places", "pvbuhokov", `{"a":"pvbuhokov","b":"pvbuhokov","c":"pvbuhokov","d":"pvbuhokov","e":"pvbuhokov"}`,
			[]string{"in a,", "in b,", "in c,", "and 2 more"}, []string{"in d,"}},
		{"not JSON", "pvbuhokov", `no channel pvbuhokov`, []string{`"pvbuhokov" in the body, which is "no channel pvbuhokov"`}, nil},
		{"a long value is cut", "pvbuhokov", `{"text":"` + strings.Repeat("w", 400) + "pvbuhokov" + strings.Repeat("z", 400) + `"}`,
			[]string{`"pvbuhokov" in text, which is "…ww`, `zz…"`}, []string{strings.Repeat("w", 100)}},
		{"a secret beside the piece", "pvbuhokov", `{"text":"pvbuhokov ` + token + `"}`,
			[]string{`which is "pvbuhokov [a credential redacted]"`}, []string{token[:20]}},
		{"a secret beside the piece, where the value is cut", "pvbuhokov", `{"text":"` + strings.Repeat("w", 100) + token + "pvbuhokov" + strings.Repeat("w", 100) + `"}`,
			[]string{`"pvbuhokov" in text`}, []string{"conch_", "xYz0123"}},
		{"in a known secret", "pvbuhokov", `{"text":"` + special + `"}`, []string{"in text, in a secret that is not shown"}, []string{"uhokov", "passphrase"}},
		{"in a secret by its form", "uhokov", `{"text":"` + ticket + `"}`, []string{"in text, in a secret that is not shown"}, []string{"uhokov", "conch_wst"}},
		{"in a secret by its field", "uhokov", `{"credential":{"token":"xxuhokovxx"},"codes":["yyuhokovyy"]}`,
			[]string{"in codes[0], in a secret that is not shown", "in credential.token, in a secret that is not shown"}, []string{"uhokov"}},
		{"a secret of the register", "pvbuhokov", `{"credential":{"label":"conch_tok_abcdefghijklmnop"}}`,
			[]string{"an A credential (in credential.label)"}, []string{"conch_tok"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := strings.Join(register(tc.room).leaks([]byte(tc.body), asked{}), "; ")
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("the message is\n%s\nwant it to say\n%s", got, want)
				}
			}
			for _, not := range tc.not {
				if strings.Contains(got, not) {
					t.Errorf("the message shows %q:\n%s", not, got)
				}
			}
		})
	}
	t.Run("a header", func(t *testing.T) {
		got := strings.Join(register("pvbuhokov").headerLeaks(http.Header{"Etag": {`"xpvbuhokov"`}}, asked{}), "; ")
		if want := `"pvbuhokov" in the header Etag, which is "\"xpvbuhokov\""`; !strings.Contains(got, want) {
			t.Errorf("the message is\n%s\nwant it to say\n%s", got, want)
		}
	})
}
