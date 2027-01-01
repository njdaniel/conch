package names

import (
	"regexp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// authorityWords are the words that sound like standing on the server
// (docs/design/profile-badges.md §5). A profile badge's name may hold none of
// them as a word of its own: a badge gives no rights and must not read as if
// it did. The list is English only. It stops mistakes and easy tricks, not a
// determined operator; the main protection is that a badge is never drawn as
// an identity mark is.
var authorityWords = []string{
	"owner", "admin", "administrator", "operator", "manager", "moderator", "mod", "approver",
	"agent", "bot", "staff", "official", "verified", "guest", "system", "conch",
}

// authorityParts are the words that claim standing also as the first or the
// last part of a longer word: "Superadmin", "Comoderator", "Adminteam". Inside
// one they do not count, for that is where "Badminton" has its.
var authorityParts = []string{"admin", "administrator", "moderator"}

// authorityPattern finds one of the words in a reading (authorityReading).
// Each is found with an s after it too: "Admins" claims what "Admin" does.
type authorityPattern struct {
	word string
	// spaced is the word with anything but a letter allowed between its
	// letters: "A.d.m.i.n", "Ad min". A one, a bar or an exclamation mark
	// stands for its i or l, and a nought for its o.
	spaced *regexp.Regexp
	// digits is the word in one piece, where more digits and signs stand for
	// the letters they are used for: "4dm1n", "5taff", "Bo+".
	digits *regexp.Regexp
	// part is a word of authorityParts in one piece at the start or the end of
	// a longer one, and nil for the other words. In one piece, or "Ad mint"
	// and "Mad min" would hold one.
	part *regexp.Regexp
}

var authorityPatterns = compileAuthorityPatterns()

// spacedLetters and digitLetters are what stands for a letter in each form.
// An i and an l are one letter here, for a capital I and a small l look alike.
// The long s is an s that looks like an f.
var (
	spacedLetters = map[rune]string{'i': `[il1!|]`, 'l': `[il1!|]`, 'o': `[o0]`, 'f': `[fſ]`, 's': `[sſ]`}
	digitLetters  = map[rune]string{'i': `[il1!|]`, 'l': `[il1!|]`, 'o': `[o0]`, 'f': `[fſ]`, 's': `[sſ5]`,
		'a': `[a4]`, 'b': `[b8]`, 'e': `[e3]`, 'g': `[g69]`, 't': `[t7+]`}
)

func compileAuthorityPatterns() []authorityPattern {
	letters := func(word string, stands map[rune]string, between string) string {
		var parts []string
		for _, r := range word {
			if class, ok := stands[r]; ok {
				parts = append(parts, class)
				continue
			}
			parts = append(parts, string(r))
		}
		return strings.Join(parts, between)
	}
	const start, end, gap = `(?:^|[^\p{L}])`, `(?:$|[^\p{L}])`, `[^\p{L}]*`
	out := make([]authorityPattern, 0, len(authorityWords))
	for _, word := range authorityWords {
		read := authorityReading(word, false)
		whole := letters(read, digitLetters, "")
		p := authorityPattern{
			word:   word,
			spaced: regexp.MustCompile(start + letters(read, spacedLetters, gap) + `(?:` + gap + `s)?` + end),
			digits: regexp.MustCompile(start + whole + `[s5]?` + end),
		}
		if slices.Contains(authorityParts, word) {
			p.part = regexp.MustCompile(start + whole + `|` + whole + `[s5]?` + end)
		}
		out = append(out, p)
	}
	return out
}

// AuthorityWord returns the word of authorityWords that name holds or looks
// as if it holds, or "" when it holds none. It reads the name as a person
// would: whatever the case, accents, script or style of its letters, with
// characters nobody can see left out, with digits and signs put for letters,
// and with a word pulled apart by spaces, dots or dashes. A word counts only
// when no other letter touches it: "Modern art" is no mod. Only the words of
// authorityParts count also as the start or the end of a longer one. A capital
// after a small letter starts a word, so "GameAdmin" is an admin, and so does
// a small letter after a run of capitals, so "ADMINteam" is one.
//
// It refuses a few harmless names, such as "What a gent". That costs somebody
// another name, and the other mistake would make a badge look like standing.
func AuthorityWord(name string) string {
	var readings []string
	for _, form := range []string{name, splitCapitals(name, false), splitCapitals(name, true)} {
		readings = append(readings, authorityReading(form, false), authorityReading(form, true))
	}
	for _, p := range authorityPatterns {
		if slices.ContainsFunc(readings, func(read string) bool { return p.spaced.MatchString(read) || p.digits.MatchString(read) }) {
			return p.word
		}
	}
	for _, p := range authorityPatterns {
		if p.part != nil && slices.ContainsFunc(readings, p.part.MatchString) {
			return p.word
		}
	}
	return ""
}

// splitCapitals puts a space where the case of the letters says that a word
// starts: before a capital that follows a small letter ("GameAdmin"), and
// where a run of two or more capitals meets a small letter. There the last
// capital may end its word ("ADMINteam") or start the next one ("ADMINTeam"),
// so the caller asks for both: lastStarts is the second. One capital is no
// run: "Artist" stays whole. A digit or a sign that may stand for a letter
// does not end a run ("ADM1Nteam").
func splitCapitals(name string, lastStarts bool) string {
	var out []rune
	small, capitals, last := false, 0, 0 // last is where in out the last capital is
	for _, r := range norm.NFD.String(name) {
		switch {
		case unicode.IsMark(r) || isDefaultIgnorable(r):
		case unicode.IsUpper(r):
			if small {
				out = append(out, ' ')
			}
			small, last = false, len(out)
			capitals++
		case unicode.IsLower(r):
			if capitals > 1 && lastStarts {
				out = slices.Insert(out, last, ' ')
			} else if capitals > 1 {
				out = append(out, ' ')
			}
			small, capitals = true, 0
		case unicode.IsDigit(r) || strings.ContainsRune("!|+", r):
			small = false
		default:
			small, capitals = false, 0
		}
		out = append(out, r)
	}
	return string(out)
}

// authorityReading spells name in small ASCII letters as far as it looks like
// them, one character at a time, so that one odd letter cannot change how the
// others are read. It goes further than Keys, which must keep two people's
// names apart and so keeps accents: here "Admín" is "Admin". Everything that
// is not a letter stays what it is, for a digit may stand for a letter or end
// a word; authorityPattern decides. digitLetter is whether a digit of another
// script that looks like a letter is read as that letter (an Arabic seven is a
// v) or ends the word.
func authorityReading(name string, digitLetter bool) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(name) {
		switch {
		case unicode.IsMark(r) || isDefaultIgnorable(r):
		case unicode.IsLetter(r):
			b.WriteString(letterReading(r))
		case r > unicode.MaxASCII && unicode.IsDigit(r):
			b.WriteString(digitReading(r, digitLetter))
		default:
			b.WriteRune(r)
		}
	}
	// Two v are read as a w ("Ovvner"); two letters that look like an m are
	// already one spelling in the tables (rn).
	return strings.ReplaceAll(b.String(), "vv", "w")
}

// longS is U+017F: an s that confusables.txt takes for an f. It stays as it
// is, and the patterns take it for either.
const longS = 'ſ'

// letterReading is what one letter looks like: by its Skeletal key, which
// reads it as it is drawn, else by its Folded key, else by the Latin letter it
// or a key of it is a form of (latinForms), else by the letters it is made of
// (a ligature, a raised letter), and else itself.
func letterReading(r rune) string {
	if r == longS {
		return string(r)
	}
	keys := KeysOf(string(r))
	skeletal, folded := withoutMarks(keys.Skeletal), withoutMarks(keys.Folded)
	for _, key := range []string{skeletal, folded} {
		if isPlain(key) {
			return key
		}
	}
	for _, form := range []string{string(r), skeletal, folded} {
		if base, ok := latinBase[form]; ok {
			return base
		}
	}
	if parts := norm.NFKD.String(string(r)); parts != string(r) {
		var b strings.Builder
		for _, part := range parts {
			if unicode.IsLetter(part) {
				b.WriteString(letterReading(part))
			}
		}
		return b.String()
	}
	return string(r)
}

// digitReading is what a digit of another script looks like: the ASCII digit
// that stands for a letter, or with digitLetter the letter itself. Anything
// else is a dot, which ends a word.
func digitReading(r rune, digitLetter bool) string {
	key := KeysOf(norm.NFKD.String(string(r))).Skeletal
	switch {
	case key == "l":
		return "1"
	case key == "o":
		return "0"
	case len(key) == 1 && key >= "3" && key <= "9":
		return key
	case digitLetter && isPlain(key):
		return key
	}
	return "."
}

// isPlain reports whether s is small ASCII letters and nothing else.
func isPlain(s string) bool {
	for _, r := range s {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return s != ""
}

// latinBase is the reading of each of latinForms, and of what the tables
// write for it: they take a Cyrillic "т" for a small capital T.
var latinBase = func() map[string]string {
	out := map[string]string{}
	for base, forms := range latinForms {
		for _, r := range forms {
			out[string(r)] = KeysOf(base).Folded
		}
	}
	return out
}()

// withoutMarks is s without its accents and other marks.
func withoutMarks(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsMark(r) {
			return -1
		}
		return r
	}, s)
}
