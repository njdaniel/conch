package names

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"

	"golang.org/x/text/unicode/norm"
	"golang.org/x/text/unicode/runenames"
)

// The reserved words of the accepted design (§5), and nothing else.
func TestAuthorityWordList(t *testing.T) {
	want := strings.Fields("owner admin administrator operator manager moderator mod approver agent bot staff official verified guest system conch")
	if !slices.Equal(authorityWords, want) {
		t.Errorf("words = %v, want %v", authorityWords, want)
	}
}

// Every word is found alone, in any case, in the plural, in the middle of a
// name, pulled apart, and with characters nobody can see in it.
func TestAuthorityWordFindsEachWord(t *testing.T) {
	zeroWidth, filler, selector, hyphen := string(rune(0x200b)), string(rune(0x3164)), string(rune(0xfe0f)), string(rune(0xad))
	accent := string(rune(0x301))
	for _, word := range authorityWords {
		title := strings.ToUpper(word[:1]) + word[1:]
		for how, name := range map[string]string{
			"alone":                    word,
			"title case":               title,
			"capitals":                 strings.ToUpper(word),
			"plural":                   title + "s",
			"at the start":             title + " maker",
			"in the middle":            "The " + word + " team",
			"at the end":               "Night " + word,
			"after a dash":             "co-" + word,
			"before a dash":            word + "-in-chief",
			"with a mark":              word + "!",
			"possessive":               title + "'s friend",
			"with a number":            title + "1",
			"after a number":           "2" + word,
			"between signs":            "." + word + ".",
			"two words without space":  "game" + title,
			"with dots":                strings.Join(strings.Split(word, ""), "."),
			"with spaces":              strings.Join(strings.Split(strings.ToUpper(word), ""), " "),
			"split once":               title[:2] + " " + title[2:],
			"with a zero-width space":  word[:1] + zeroWidth + word[1:],
			"with a Hangul filler":     word[:2] + filler + word[2:],
			"with variation selectors": strings.Join(strings.Split(word, ""), selector),
			"with a soft hyphen":       word[:1] + hyphen + word[1:],
			"with accents":             strings.Join(strings.Split(word, ""), accent) + accent,
		} {
			if got := AuthorityWord(name); got == "" {
				t.Errorf("%s: AuthorityWord(%+q) found nothing, want %q", how, name, word)
			}
		}
	}
}

// Each letter of each word may be replaced by any character that looks like
// it, by either of its keys or as a form of it. This tries every letter
// Unicode has.
func TestAuthorityWordFindsEveryLookAlike(t *testing.T) {
	looks := map[string][]rune{}
	for r := rune(0x80); r <= unicode.MaxRune; r++ {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			continue
		}
		keys := KeysOf(string(r))
		for _, key := range []string{keys.Folded, keys.Skeletal} {
			if !slices.Contains(looks[key], r) {
				looks[key] = append(looks[key], r)
			}
		}
	}
	for base, forms := range latinForms {
		key := KeysOf(base).Folded
		looks[key] = append(looks[key], []rune(forms)...)
	}
	// These are read by how they are drawn: a Greek capital Nu is an N
	// although its small form looks like a v.
	drawn := map[rune]bool{}
	for _, r := range "ΝΥϒГᎱⲄ𑢼" {
		drawn[r] = true
	}
	tried := 0
	for _, word := range authorityWords {
		for i, letter := range word {
			keys := KeysOf(string(letter))
			capital := KeysOf(strings.ToUpper(string(letter)))
			for _, key := range []string{keys.Folded, capital.Skeletal} {
				for _, r := range looks[key] {
					if base := norm.NFKD.String(string(r)); drawn[[]rune(base)[0]] {
						continue
					}
					tried++
					name := "My " + word[:i] + string(r) + word[i+1:] + " badge"
					if AuthorityWord(name) == "" {
						t.Errorf("AuthorityWord(%q) found nothing, want %q (%U for %c)", name, word, r, letter)
					}
				}
			}
		}
	}
	if tried < 2000 {
		t.Errorf("tried %d look-alikes, want thousands: the tables have changed", tried)
	}
}

func TestAuthorityWord(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"the design's example: a Cyrillic letter", "\u0410dmin", "admin"},
		{"Greek capitals", "\u0392\u039f\u03a4", "bot"},
		{"Cyrillic and Greek in one word", "M\u043e\u03c1", ""},
		{"Cyrillic small letters drawn as capitals", "\u0432\u043e\u0442", "bot"},
		{"full width", "\uff21\uff44\uff4d\uff29\uff4e", "admin"},
		{"mathematical bold", "\U0001d400\U0001d41d\U0001d426\U0001d422\U0001d427", "admin"},
		{"raised letters", "\u1d43\u1d48\u1d50\u2071\u207f", "admin"},
		{"small capitals", "\u1d00\u1d05\u1d0d\u026a\u0274", "admin"},
		{"accents", "\u00c5dm\u00edn", "admin"},
		{"strokes", "M\u00f8\u0111", "mod"},
		{"a ligature", "Sta\ufb00", "staff"},
		{"a small l for a capital I", "ADMlN", "admin"},
		{"a one for an i", "Adm1n", "admin"},
		{"an exclamation mark for an i", "Adm!n!", "admin"},
		{"a nought for an o", "M0D", "mod"},
		{"several digits", "4dm1n", "admin"},
		{"a five for an s", "5taff", "staff"},
		{"a plus for a t", "Bo+", "bot"},
		{"r and n for an m", "Adrnin", "admin"},
		{"two v for a w", "Ovvner", "owner"},
		{"an Arabic nought", "M\u0665d", "mod"},
		{"a long s", "\u017ftaff", "staff"},
		{"an Arabic seven for a v", "O\u0667", ""},
		{"an Arabic seven after it", "Mod\u0667", "mod"},
		{"another digit after it", "Mod\u09e9", "mod"},
		{"a capital in the middle", "GameAdmin", "admin"},
		{"capitals that meet small letters", "ADMINteam", "admin"},
		{"and the other way round", "GAMEadmin", "admin"},
		{"a short word of them", "BOTman", "bot"},
		{"the last capital starts a word", "ADMINTeam", "admin"},
		{"and of a word that is no part", "BOTMan", "bot"},
		{"between two of them", "GAMEadminTEAM", "admin"},
		{"with a one among the capitals", "M0DERAT0Rteam", "moderator"},
		{"a digit in the run", "B0Troom", "bot"},
		{"with an accent at the seam", "BO\u0164man", "bot"},
		{"Cyrillic capitals", "\u0412\u041e\u0422man", "bot"},
		{"admin ends a longer word", "Superadmin", "admin"},
		{"another", "Sysadmin", "admin"},
		{"several of them", "SYSADMINS", "admin"},
		{"admin starts a longer word", "Adminteam", "admin"},
		{"with a Cyrillic letter and a one", "Super\u0430dm1n crew", "admin"},
		{"moderator ends one", "Comoderator", "moderator"},
		{"moderator starts one", "Moderatorship", "moderator"},
		{"the whole word before a part of it", "Administrator", "administrator"},
		{"administrator ends one", "Superadministrator", "administrator"},
		{"letters apart, a digit among them", "a d m 1 n", "admin"},
		{"a harmless name that reads so", "What a gent", "agent"},

		{"the design's example badge", "Game night", ""},
		{"early supporter", "Early supporter", ""},
		{"a longer word around it", "Modern art", ""},
		{"around it at the end", "Robot wars", ""},
		{"bottle", "Bottle & cake", ""},
		{"botany", "Botany", ""},
		{"gentleman", "A gentleman", ""},
		{"systematic", "Systematic", ""},
		{"ownership", "Ownership", ""},
		{"a tester", "Beta tester 2.0", ""},
		{"a unit", "B-07 crew", ""},
		{"admin inside a word", "Badminton", ""},
		{"and in a longer name", "Badminton crew", ""},
		{"in capitals", "BADMINTON", ""},
		{"admin across two words", "Ad mint", ""},
		{"at the end of one and the start of the next", "Mad min", ""},
		{"a word part that is none of the three", "Robotman", ""},
		{"ordinary capitals", "McDonald", ""},
		{"a short run", "PCgamer", ""},
		{"a run and a name", "LANParty", ""},
		{"Hindi", "\u0928\u092e\u0938\u094d\u0924\u0947", ""},
		{"Japanese", "\u30b2\u30fc\u30e0\u306e\u591c", ""},
		{"Russian", "\u041b\u044e\u0431\u0438\u0442\u0435\u043b\u044c \u043d\u0430\u0441\u0442\u043e\u043b\u043e\u043a", ""},
		{"nothing", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := AuthorityWord(tt.in); got != tt.want {
				t.Errorf("AuthorityWord(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// formName matches the Unicode name of a letter that is a form of one plain
// Latin letter.
var formName = regexp.MustCompile(`^(?:MODIFIER LETTER )?LATIN (?:SMALL |CAPITAL )?LETTER (?:SMALL CAPITAL |SMALL |CAPITAL )?` +
	`(?:OPEN |TURNED |REVERSED |SIDEWAYS |LONG |INSULAR )?([A-Z])(?: WITH .*| ROTUNDA)?$`)

func TestLatinFormsAreComplete(t *testing.T) {
	plain := regexp.MustCompile(`^[a-z]+$`)
	listed := map[rune]string{}
	for base, forms := range latinForms {
		for _, r := range forms {
			if at, twice := listed[r]; twice {
				t.Errorf("%c is listed for %s and %s", r, at, base)
			}
			listed[r] = base
		}
	}
	for r := rune(0x80); r <= unicode.MaxRune; r++ {
		if !unicode.Is(unicode.Latin, r) || !unicode.IsLetter(r) || norm.NFKD.String(string(r)) != string(r) {
			continue
		}
		keys := KeysOf(string(r))
		if plain.MatchString(withoutMarks(keys.Skeletal)) || plain.MatchString(withoutMarks(keys.Folded)) {
			continue
		}
		name := formName.FindStringSubmatch(runenames.Name(r))
		if name == nil {
			continue
		}
		want := strings.ToLower(name[1])
		if r == 0x28d { // the turned w
			want = "m"
		}
		if listed[r] != want {
			t.Errorf("%c (%U %s) is listed for %q, want %q", r, r, runenames.Name(r), listed[r], want)
		}
	}
}
