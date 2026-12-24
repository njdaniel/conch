// Package setupchoice holds the words every place that offers the setup
// choice shows (Permissions V2 B1, docs/design/permissions-v2/03-design.md
// §4.1, "Disclosing the hidden directory"): the bootstrap commands of conchd
// and `conch admin permissions setup`. Its input is a choice, open or
// restricted; its output is display text, never a wire shape (those are
// pkg/schema's). It owns the one statement of that text, so the host and the
// client say the same thing, and restricted always says it hides the member
// directory before the choice is made.
package setupchoice

import "github.com/njdaniel/conch/pkg/schema"

// DirectorySentence is the disclosure the design requires wherever
// restricted is offered: restricted is the personal preset, which turns
// see_member_directory off for members.
const DirectorySentence = "Members won't see a list of everyone on the server, only the people they share a channel with."

// Description is the one-sentence description of a choice at setup (design
// §4.1 table), or "" for a value that is not a choice.
func Description(c schema.SetupChoice) string {
	switch c {
	case schema.SetupChoiceOpen:
		return "Anyone here can start channels and invite people. Good for trying Conch with friends who'll bring others."
	case schema.SetupChoiceRestricted:
		return "Only you and your operators create channels and invite people. Members can still talk, share and join public channels. " + DirectorySentence
	default:
		return ""
	}
}

// TurnsOff says what a choice turns off for members, for help text, or ""
// for a value that is not a choice.
func TurnsOff(c schema.SetupChoice) string {
	switch c {
	case schema.SetupChoiceOpen:
		return "turns off for members creating private channels, and caps the channels each member creates at 10 over their lifetime; members create public channels, make member links, see the member directory, and use voice, screen share and camera (the Community member profile)"
	case schema.SetupChoiceRestricted:
		return "turns off for members creating public and private channels, making member links, and the member directory (" + DirectorySentence + "); voice, screen share and camera stay on, and members create no channels over their lifetime (the Private member profile)"
	default:
		return ""
	}
}

// Choices are the two choices an owner can make, in the order they are
// offered.
var Choices = []schema.SetupChoice{schema.SetupChoiceOpen, schema.SetupChoiceRestricted}

// Both is both choices with their descriptions, one paragraph each, as the
// bootstrap commands print them before they ask.
func Both() string {
	out := ""
	for _, c := range Choices {
		out += "  " + string(c) + ": " + Description(c) + "\n" +
			"    (" + TurnsOff(c) + ")\n"
	}
	return out
}
