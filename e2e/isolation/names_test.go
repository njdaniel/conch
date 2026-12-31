package main

import (
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// scripted answers each of draws in turn, and fails the test when they are
// used up.
func scripted(t *testing.T, draws ...string) func(int) string {
	return func(int) string {
		t.Helper()
		if len(draws) == 0 {
			t.Fatal("more was drawn than the test gives")
		}
		d := draws[0]
		draws = draws[1:]
		return d
	}
}

// TestNamesDrawAgain: letters that would give a name a run of six characters
// of a name drawn before are drawn again, wherever in the names the run is.
func TestNamesDrawAgain(t *testing.T) {
	type step struct {
		forms        []string // a tag of these forms,
		before, what string   // or a private string of the last tag
		want         string
	}
	for _, tc := range []struct {
		name  string
		draws []string
		steps []step
	}{
		{"the same tag", []string{"lojuqo", "lojuqo", "uhokov"}, []step{
			{forms: []string{"pva*"}, want: "lojuqo"}, {forms: []string{"pvb*"}, want: "uhokov"}}},
		{"no clash is not drawn again", []string{"lojuqo", "lojuqu"}, []step{
			{forms: []string{"pva*"}, want: "lojuqo"}, {forms: []string{"pvb*"}, want: "lojuqu"}}},
		{"a run of the fixed text and the start of the tag", []string{"lojuqo", "lohovo", "uhokov"}, []step{
			{forms: []string{"bob-*"}, want: "lojuqo"}, {forms: []string{"bob-*y"}, want: "uhokov"}}},
		{"a run of the tag and what follows it", []string{"lojuqo", "uojuqo", "uhokov"}, []step{
			{forms: []string{"pre-*-"}, want: "lojuqo"}, {forms: []string{"rho-*-x"}, want: "uhokov"}}},
		{"the end of a tag that goes on", []string{"uhokov", "lvlkov", "lojuqo"}, []step{
			{forms: []string{"alpha-*-"}, want: "uhokov"}, {forms: []string{"early-*-"}, want: "lojuqo"}}},
		{"the end of a tag that nothing follows", []string{"uhokov", "lvlkov"}, []step{
			{forms: []string{"alpha-*-"}, want: "uhokov"}, {forms: []string{"pva*"}, want: "lvlkov"}}},
		{"any of the forms clashes", []string{"lojuqo", "lohovo", "uhokov"}, []step{
			{forms: []string{"zed-*", "bob-*"}, want: "lojuqo"}, {forms: []string{"pvx*", "bob-*"}, want: "uhokov"}}},
		{"a private string clashes with a tag", []string{"lojuqo", "uhokov", "xxlojuqo", "ovovovov"}, []step{
			{forms: []string{"pvb*"}, want: "lojuqo"}, {forms: []string{"alpha-*-"}, want: "uhokov"},
			{before: "alpha-", what: "net", want: "alpha-uhokov-ovovovov"}}},
		{"a tag clashes with a private string", []string{"uhokov", "ovlojuqo", "lojuqo", "uququq"}, []step{
			{forms: []string{"alpha-*-"}, want: "uhokov"}, {before: "alpha-", what: "net", want: "alpha-uhokov-ovlojuqo"},
			{forms: []string{"pvb*"}, want: "uququq"}}},
		{"a private string is the same each time, and no other's", []string{"uhokov", "ovovovov", "ovovovov", "lululxlx"}, []step{
			{forms: []string{"alpha-*-"}, want: "uhokov"}, {before: "alpha-", what: "net", want: "alpha-uhokov-ovovovov"},
			{before: "alpha-", what: "net", want: "alpha-uhokov-ovovovov"}, {before: "alpha-", what: "file", want: "alpha-uhokov-lululxlx"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := &names{draw: scripted(t, tc.draws...)}
			tag := ""
			for i, s := range tc.steps {
				got := ""
				if s.before != "" {
					got = n.text(s.before, tag, s.what)
				} else {
					got = n.tag(s.forms...)
					tag = got
				}
				if got != s.want {
					t.Fatalf("step %d: drew %q, want %q", i+1, got, s.want)
				}
			}
		})
	}
}

// TestNamesNeverFree: forms no tag can satisfy end the run, and do not hang
// it.
func TestNamesNeverFree(t *testing.T) {
	n := &names{}
	n.tag("public-*-")
	defer func() {
		if recover() == nil {
			t.Error("a form that shares its fixed text with another was drawn a tag")
		}
	}()
	n.tag("public-*")
}

// TestNamesAreInNoRandomText: of the names of a whole run, no run of six
// characters could be in a hash or a guest's handle, whatever these are, and
// none is in a name of another tag. The names are the phases' own.
func TestNamesAreInNoRandomText(t *testing.T) {
	const hexDigits = "0123456789abcdef"
	for range 20 {
		n := &names{}
		owner := map[string]string{} // a run -> whose it is
		add := func(whose, name string) {
			for _, r := range runs(name) {
				for what, alphabet := range map[string]string{"a hash": hexDigits, "a guest's handle": schema.GuestHandleAlphabet} {
					if strings.Trim(r, alphabet) == "" {
						t.Errorf("%q of %q could be in %s", r, name, what)
					}
				}
				if o, ok := owner[r]; ok && o != whose {
					t.Errorf("%q of %q is in a name of %s too", r, name, o)
				}
				owner[r] = whose
			}
		}
		for _, forms := range [][]string{
			{"alpha-*-"}, {"bravo-*-"}, {"early-*-"}, {"plaza-*-"}, {"folk-*-"}, {"public-*-"},
			{"modx-*-", "side-*", "pub-*"}, {"modp-*-"}, {"rho-*-"}, {"pre-*-"},
			{"bob-*", "zed-*"}, {"alice*", "agent*", "carol*"},
			{"pva*"}, {"pvb*"}, {"pvx*", "pvadmin-*", "pvgone-*"}, {"alice*x"}, {"bob-*y"},
		} {
			tag := n.tag(forms...)
			for _, f := range forms {
				add(forms[0], strings.ReplaceAll(f, "*", tag))
			}
			if p := forms[0]; p == "alpha-*-" || p == "early-*-" || p == "modx-*-" {
				for i := range 60 {
					add(p, n.text(strings.TrimSuffix(p, "*-"), tag, itoa(int64(i))))
				}
			}
		}
	}
}
