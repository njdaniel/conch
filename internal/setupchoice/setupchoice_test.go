package setupchoice

import (
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// TestDisclosure: restricted's description and what it turns off say that
// it hides the member directory; open's do not claim it; both choices are
// in Both; nothing is said of a value that is not a choice.
func TestDisclosure(t *testing.T) {
	for _, tt := range []struct {
		choice    schema.SetupChoice
		directory bool
	}{
		{schema.SetupChoiceOpen, false},
		{schema.SetupChoiceRestricted, true},
	} {
		t.Run(string(tt.choice), func(t *testing.T) {
			for name, text := range map[string]string{"description": Description(tt.choice), "turns off": TurnsOff(tt.choice)} {
				if text == "" {
					t.Fatalf("%s is empty", name)
				}
				if got := strings.Contains(text, DirectorySentence); got != tt.directory {
					t.Errorf("%s contains the directory sentence = %v, want %v: %q", name, got, tt.directory, text)
				}
			}
			if !strings.Contains(Both(), Description(tt.choice)) {
				t.Errorf("Both() lacks %s's description", tt.choice)
			}
		})
	}
	for _, c := range []schema.SetupChoice{schema.SetupChoicePending, schema.SetupChoiceExisting, "private"} {
		if Description(c) != "" || TurnsOff(c) != "" {
			t.Errorf("%q is described, but it is not a choice", c)
		}
	}
}
