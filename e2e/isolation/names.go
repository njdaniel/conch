package main

import (
	"crypto/rand"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
)

// The names of a run. The marker scan (markers.go) looks for every run of
// window characters of a private name in the bodies another person was sent,
// and those bodies hold more than words: they hold the names of everybody the
// run has made, and what the server draws or computes itself, above all
// hashes (an avatar's, a file's, an ETag). A piece of a private name must be
// in none of these, or the scan reports a leak that is none (issue #3695: the
// tags were hexadecimal, and a piece of one was found where the member list
// shows hashes). Two rules keep it so:
//
//   - By the letters. A tag is vowel, consonant, vowel, consonant and so on,
//     of tagVowels and tagConsonants. None of these is a hexadecimal digit,
//     and the vowels are not in schema.GuestHandleAlphabet either; a tag
//     begins with one, so every run that holds a letter of a tag, whatever
//     fixed text it starts in, holds a vowel or a "-", and is in no hash and
//     no guest's handle. The consonants are rare ones, so that a run is no
//     piece of a word.
//   - By drawing again. No name shares a run of window characters with a name
//     that has another tag. Letters that would make it do so are drawn again.
//     So that some are left to draw for a private string (text), no two tags
//     that such strings go on after end alike (tagEnd).
const (
	tagVowels     = "lou"
	tagConsonants = "hjkqvwxyz"

	tagLetters  = 6 // of a tag
	textLetters = 8 // of what follows the tag in a private string (text)

	// tagEnd is how many characters at the end of a form that goes on after its
	// tag, the "-" included, are in no other such form. A run that begins there
	// ends in the first letters of a text. With one character more in common
	// only 3 first letters could follow, and with this many 27: the texts of
	// one tag can have them all, and the next tag has none left. With fewer
	// there are 81, too many for the texts of the other tags to have them all.
	tagEnd = window - 2

	// drawTries bounds the drawing: forms that share a run whatever the tag
	// is can never be satisfied, which is a mistake in the program.
	drawTries = 10000
)

// names draws the names of one run. Its zero value is ready to use.
type names struct {
	mu sync.Mutex
	// draw answers n letters; nil is drawLetters. A test gives its own.
	draw func(n int) string
	// taken is every run of window characters of every name drawn so far, with
	// the tag of the names it is in.
	taken map[string]string
	// texts are the strings text made, by prefix and label.
	texts map[[2]string]string
}

// drawLetters is n letters, a vowel first and then in turn.
func drawLetters(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	for i := range b {
		from := tagVowels
		if i%2 == 1 {
			from = tagConsonants
		}
		// 256 is no multiple of 9: some letters are drawn a little more
		// often, which is of no matter here.
		b[i] = from[int(b[i])%len(from)]
	}
	return string(b)
}

// runs are the runs of window characters of s.
func runs(s string) []string {
	var out []string
	for i := 0; i+window <= len(s); i++ {
		out = append(out, s[i:i+window])
	}
	return out
}

// tag draws a tag for names of the given forms, in each of which "*" stands
// for the tag ("pvb*", "alice*x"). A form of names that go on after the tag
// ends in the character that follows it ("folk-*-"). No run of window
// characters of the filled forms is in a name drawn before, and no two forms
// that go on have the same end.
func (n *names) tag(forms ...string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.free(tagLetters, strings.Join(forms, ", "), "", func(t string) []string {
		var rs []string
		for _, f := range forms {
			filled := strings.ReplaceAll(f, "*", t)
			rs = append(rs, runs(filled)...)
			if strings.HasSuffix(f, "*-") {
				// Shorter than a run, so no run is ever equal to it.
				rs = append(rs, filled[len(filled)-tagEnd:])
			}
		}
		return rs
	})
}

// text is a private string of the names of tag: before, the tag, "-", and
// letters drawn for what, the same for the same what. It is never a word, so
// that any run of window characters of it is in names of its tag alone.
func (n *names) text(before, tag, what string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	prefix := before + tag + "-"
	key := [2]string{prefix, what}
	if s, ok := n.texts[key]; ok {
		return s
	}
	if n.texts == nil {
		n.texts = map[[2]string]string{}
	}
	for {
		s := prefix + n.free(textLetters, prefix+"*", tag, func(t string) []string { return runs(prefix + t) })
		// Strings of one tag may share a run, but no two are the same.
		if !slices.Contains(slices.Collect(maps.Values(n.texts)), s) {
			n.texts[key] = s
			return s
		}
	}
}

// free draws letters until none of the runs they make (runsOf) is in a name of
// another tag than tag, and takes these for tag. An empty tag is a new one,
// the letters themselves: none of its runs may be in any name. n.mu is held.
func (n *names) free(letters int, what, tag string, runsOf func(string) []string) string {
	draw := n.draw
	if draw == nil {
		draw = drawLetters
	}
	if n.taken == nil {
		n.taken = map[string]string{}
	}
	for range drawTries {
		t := draw(letters)
		rs := runsOf(t)
		if slices.ContainsFunc(rs, func(r string) bool { by, ok := n.taken[r]; return ok && by != tag }) {
			continue
		}
		if tag == "" {
			tag = t
		}
		for _, r := range rs {
			n.taken[r] = tag
		}
		return t
	}
	panic(fmt.Sprintf("no letters are free for %s after %d draws", what, drawTries))
}
