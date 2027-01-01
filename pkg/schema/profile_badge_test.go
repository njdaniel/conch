package schema

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestProfileBadgeGoldenFixtures(t *testing.T) {
	tests := []struct {
		file string
		new  func() any
	}{
		{"profile-badge-v1.json", func() any { return new(ProfileBadgeV1) }},
		{"profile-badge-v1-beside.json", func() any { return new(ProfileBadgeV1) }},
		// An icon and a colour of a later version, as a reader may get them.
		{"profile-badge-v1-unknown.json", func() any { return new(ProfileBadgeV1) }},
		{"profile-badge-entry-v1.json", func() any { return new(ProfileBadgeEntryV1) }},
		{"list-profile-badges-response-v1.json", func() any { return new(ListProfileBadgesResponseV1) }},
		{"list-profile-badges-response-v1-empty.json", func() any { return new(ListProfileBadgesResponseV1) }},
		{"profile-badge-request-v1.json", func() any { return new(ProfileBadgeRequestV1) }},
		{"profile-badge-request-v1-letters.json", func() any { return new(ProfileBadgeRequestV1) }},
		{"server-member-v1-badges.json", func() any { return new(ServerMemberV1) }},
		{"server-member-v1-agent-badges.json", func() any { return new(ServerMemberV1) }},
		{"channel-member-v1-badges.json", func() any { return new(ChannelMemberV1) }},
		{"channel-members-v1-badges.json", func() any { return new(ChannelMembersV1) }},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			assertGoldenFixture(t, tt.file, tt.new)
			doc := tt.new()
			decodeFixture(t, tt.file, doc)
			assertValidation(t, doc.(interface{ Validate() error }).Validate(), "")
		})
	}
}

// The limits and the error codes are part of the wire: pin them.
func TestProfileBadgeConstants(t *testing.T) {
	numbers := map[string][2]int{
		"MaxProfileBadges":             {MaxProfileBadges, 50},
		"MaxProfileBadgesPerPrincipal": {MaxProfileBadgesPerPrincipal, 10},
		"MaxProfileBadgeNameLength":    {MaxProfileBadgeNameLength, 24},
	}
	for name, v := range numbers {
		if v[0] != v[1] {
			t.Errorf("%s = %d, want %d", name, v[0], v[1])
		}
	}
	codes := map[string]string{
		ErrorCodeBadgeNotFound:     "badge_not_found",
		ErrorCodeBadgeNameTaken:    "badge_name_taken",
		ErrorCodeBadgeNameReserved: "badge_name_reserved",
		ErrorCodeTooManyBadges:     "too_many_badges",
	}
	for got, want := range codes {
		if got != want {
			t.Errorf("error code = %q, want %q", got, want)
		}
	}
}

// The lists only grow. An icon that looks like authority or like a live state
// must never be in them (design §5).
func TestProfileBadgeVocabularies(t *testing.T) {
	icons := strings.Fields("star heart flame bolt sun moon leaf flower paw coffee cake music dice gamepad sword book brush rocket trophy bug")
	if got := Vocabularies["ProfileBadgeIcon"]; !slices.Equal(got, icons) {
		t.Errorf("icons = %v, want %v", got, icons)
	}
	colours := []string{"green", "blue", "violet", "pink", "orange", "cyan"}
	if got := Vocabularies["ProfileBadgeColour"]; !slices.Equal(got, colours) {
		t.Errorf("colours = %v, want %v", got, colours)
	}
	for _, out := range strings.Fields("crown shield key gavel tick lock robot bell warning eye microphone camera headphones screen") {
		if ProfileBadgeIcon(out).Valid() {
			t.Errorf("icon %q is valid, want it left out", out)
		}
	}
	for _, out := range []ProfileBadgeColour{"red", "yellow", "", "Green"} {
		if out.Valid() {
			t.Errorf("colour %q is valid, want it left out", out)
		}
	}
}

// badgeRow is n well-formed badges, changed by edit.
func badgeRow(n int, edit func([]ProfileBadgeV1)) []ProfileBadgeV1 {
	badges := make([]ProfileBadgeV1, n)
	for i := range badges {
		badges[i] = ProfileBadgeV1{ID: int64(i + 1), Name: "Game night", Icon: ProfileBadgeIconDice, Colour: ProfileBadgeColourGreen}
	}
	if edit != nil {
		edit(badges)
	}
	return badges
}

// A row's badges follow the same rules on both kinds of row, and in the page
// and the frame that carry them.
func TestRowBadgesValidate(t *testing.T) {
	tests := []struct {
		name    string
		badges  []ProfileBadgeV1
		wantErr string
	}{
		{"none", nil, ""},
		{"an empty list", []ProfileBadgeV1{}, ""},
		{"none beside the name", badgeRow(2, nil), ""},
		{"one beside the name, not the first", badgeRow(3, func(b []ProfileBadgeV1) { b[1].Beside = true }), ""},
		{"ten", badgeRow(10, nil), ""},
		{"an unknown icon", badgeRow(1, func(b []ProfileBadgeV1) { b[0].Icon = "kite" }), ""},
		{"an unknown colour", badgeRow(1, func(b []ProfileBadgeV1) { b[0].Colour = "teal" }), ""},
		{"a name of a later form", badgeRow(1, func(b []ProfileBadgeV1) { b[0].Name = "Game night (weekly), since 2026" }), ""},
		{"eleven", badgeRow(11, nil), "at most 10 badges, got 11"},
		{"one twice", badgeRow(3, func(b []ProfileBadgeV1) { b[2].ID = b[0].ID }), "badge 1 is listed twice"},
		{"two beside the name", badgeRow(3, func(b []ProfileBadgeV1) { b[0].Beside, b[2].Beside = true, true }), "at most one badge"},
		{"no id", badgeRow(1, func(b []ProfileBadgeV1) { b[0].ID = 0 }), "id must be positive"},
		{"no name", badgeRow(1, func(b []ProfileBadgeV1) { b[0].Name = "" }), "name is required"},
		{"a blank name", badgeRow(1, func(b []ProfileBadgeV1) { b[0].Name = "  " }), "name is required"},
		{"no icon", badgeRow(1, func(b []ProfileBadgeV1) { b[0].Icon = "" }), "icon is required"},
		{"no colour", badgeRow(1, func(b []ProfileBadgeV1) { b[0].Colour = "" }), "colour is required"},
	}
	var server ServerMembersResponseV1
	decodeFixture(t, "server-members-response-v1.json", &server)
	var channel ChannelMembersV1
	decodeFixture(t, "channel-members-v1-badges.json", &channel)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Person and agent alike.
			for _, kind := range []PrincipalKind{PrincipalHuman, PrincipalAgent} {
				assertValidation(t, ServerMemberV1{ID: 3, Kind: kind, Badges: tt.badges}.Validate(), tt.wantErr)
				assertValidation(t, ChannelMemberV1{PrincipalID: 3, Kind: kind, Badges: tt.badges}.Validate(), tt.wantErr)
			}
			page := ServerMembersResponseV1{Members: slices.Clone(server.Members)}
			page.Members[0].Badges = tt.badges
			assertValidation(t, page.Validate(), tt.wantErr)
			doc := channel
			doc.Members = slices.Clone(channel.Members)
			doc.Members[0].Badges = tt.badges
			assertValidation(t, doc.Validate(), tt.wantErr)
		})
	}
}

// A person without badges keeps the bytes they had before badges existed, and
// a badge that is not beside the name does not say so.
func TestBadgesAreOmittedWhenEmpty(t *testing.T) {
	for _, doc := range []any{
		ServerMemberV1{ID: 3}, ServerMemberV1{ID: 3, Badges: []ProfileBadgeV1{}},
		ChannelMemberV1{PrincipalID: 3}, ChannelMemberV1{PrincipalID: 3, Badges: []ProfileBadgeV1{}},
		ProfileBadgeV1{ID: 1},
	} {
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "badges") || strings.Contains(string(raw), "beside") {
			t.Errorf("%s = %s, want no badges or beside", reflect.TypeOf(doc), raw)
		}
	}
}

func TestListProfileBadgesResponseV1Validate(t *testing.T) {
	entries := func(n int, edit func([]ProfileBadgeEntryV1)) []ProfileBadgeEntryV1 {
		list := make([]ProfileBadgeEntryV1, n)
		for i := range list {
			list[i] = ProfileBadgeEntryV1{ID: int64(i + 1), Name: "Game night", Icon: ProfileBadgeIconDice, Colour: ProfileBadgeColourGreen}
		}
		if edit != nil {
			edit(list)
		}
		return list
	}
	tests := []struct {
		name    string
		badges  []ProfileBadgeEntryV1
		wantErr string
	}{
		{"fifty", entries(50, nil), ""},
		{"an unknown icon and colour", entries(1, func(b []ProfileBadgeEntryV1) { b[0].Icon, b[0].Colour = "kite", "teal" }), ""},
		{"null", nil, "must be an array, not null"},
		{"fifty-one", entries(51, nil), "at most 50 profile badges, got 51"},
		{"one twice", entries(2, func(b []ProfileBadgeEntryV1) { b[1].ID = 1 }), "ascending id order"},
		{"out of order", entries(2, func(b []ProfileBadgeEntryV1) { b[0].ID = 9 }), "ascending id order"},
		{"fewer than no holders", entries(1, func(b []ProfileBadgeEntryV1) { b[0].Holders = -1 }), "holders must not be negative"},
		{"a badge with no name", entries(1, func(b []ProfileBadgeEntryV1) { b[0].Name = "" }), "name is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertValidation(t, ListProfileBadgesResponseV1{Badges: tt.badges}.Validate(), tt.wantErr)
		})
	}
}

func TestProfileBadgeRequestV1Validate(t *testing.T) {
	const badName, badLength = "may contain only", "must be 1 to 24 characters"
	valid := ProfileBadgeRequestV1{Name: "Game night", Icon: ProfileBadgeIconDice, Colour: ProfileBadgeColourGreen}
	assertValidation(t, valid.Validate(), "")

	names := []struct{ name, value, wantErr string }{
		{"one character", "x", ""},
		{"every allowed mark", "R&D - it's v2.0!+", ""},
		{"24 characters of two bytes", strings.Repeat("\u00e9", 24), ""},
		{"an accent of its own", "Cafe\u0301", ""},
		{"another script", "\u0928\u092e\u0938\u094d\u0924\u0947 \u0967", ""},
		// The server decides these: a reserved word is no matter of form.
		{"a reserved word", "Admin", ""},
		{"empty", "", badLength},
		{"25 characters", strings.Repeat("a", 25), badLength},
		{"only a space", " ", badName},
		{"a space at the start", " Game", badName},
		{"a space at the end", "Game ", badName},
		{"square brackets", "[Owner]", badName},
		{"round brackets", "Owner (real)", badName},
		{"an emoji", "Game \U0001F3B2", badName},
		{"a tick", "Game \u2713", badName},
		{"a line break", "Game\nnight", badName},
		{"a no-break space", "Game\u00a0night", badName},
		{"a zero-width space", "Game\u200bnight", badName},
		{"a direction override", "Game\u202enight", badName},
		{"a variation selector", "Game\ufe0f", badName},
		{"a Hangul filler alone", "\u3164", badName},
		{"an accent on nothing", "\u0301", badName},
		{"an accent on a digit", "1\u0301", badName},
		{"not UTF-8", "Game\xff", badName},
	}
	for _, tt := range names {
		t.Run("name: "+tt.name, func(t *testing.T) {
			r := valid
			r.Name = tt.value
			err := r.Validate()
			assertValidation(t, err, tt.wantErr)
			if err != nil && len(tt.value) > 3 && strings.Contains(err.Error(), tt.value) {
				t.Errorf("error %q echoes the name", err)
			}
		})
	}

	rest := []struct {
		name    string
		edit    func(*ProfileBadgeRequestV1)
		wantErr string
	}{
		{"an unknown icon", func(r *ProfileBadgeRequestV1) { r.Icon = "crown" }, "icon must be one of: star, heart"},
		{"no icon", func(r *ProfileBadgeRequestV1) { r.Icon = "" }, "icon must be one of"},
		{"an unknown colour", func(r *ProfileBadgeRequestV1) { r.Colour = "red" }, "colour must be one of: green, blue"},
		{"no colour", func(r *ProfileBadgeRequestV1) { r.Colour = "" }, "colour must be one of"},
	}
	for _, tt := range rest {
		t.Run(tt.name, func(t *testing.T) {
			r := valid
			tt.edit(&r)
			assertValidation(t, r.Validate(), tt.wantErr)
		})
	}
}
