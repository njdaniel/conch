package schema

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// goodAvatarSHA is the hash every avatar fixture carries.
const goodAvatarSHA = "02595ae9a7a29590ab2314e00c150e78ab7b293fc8a59d5163a81c682f82aee2"

func TestAvatarGoldenFixtures(t *testing.T) {
	assertGoldenFixture(t, "principal-avatar-v1.json", func() any { return new(PrincipalAvatarV1) })
}

// Every avatar fixture is a document its type accepts, and carries the same
// hash.
func TestAvatarFixturesValidate(t *testing.T) {
	tests := []struct {
		file string
		doc  interface{ Validate() error }
	}{
		{"principal-avatar-v1.json", new(PrincipalAvatarV1)},
		{"channel-author-v1-avatar.json", new(ChannelAuthorV1)},
		{"whoami-response-v1-avatar.json", new(WhoAmIResponseV1)},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			decodeFixture(t, tt.file, tt.doc)
			if err := tt.doc.Validate(); err != nil {
				t.Errorf("Validate = %v, want nil", err)
			}
		})
	}
	t.Run("server-member-v1-avatar.json", func(t *testing.T) {
		var m ServerMemberV1
		decodeFixture(t, "server-member-v1-avatar.json", &m)
		if m.AvatarSHA256 != goodAvatarSHA {
			t.Errorf("avatar_sha256 = %q, want %q", m.AvatarSHA256, goodAvatarSHA)
		}
		if err := (ServerMembersResponseV1{Members: []ServerMemberV1{m}}).Validate(); err != nil {
			t.Errorf("Validate = %v, want nil", err)
		}
	})
	t.Run("channel-member-v1-avatar.json", func(t *testing.T) {
		var m ChannelMemberV1
		decodeFixture(t, "channel-member-v1-avatar.json", &m)
		if m.AvatarSHA256 != goodAvatarSHA {
			t.Errorf("avatar_sha256 = %q, want %q", m.AvatarSHA256, goodAvatarSHA)
		}
		doc := ChannelMembersV1{Schema: ChannelMembersSchemaV1, ChannelID: 7, Members: []ChannelMemberV1{m}}
		if err := doc.Validate(); err != nil {
			t.Errorf("Validate = %v, want nil", err)
		}
	})
}

func TestAvatarConstants(t *testing.T) {
	if MaxAvatarUploadBytes != 2*1024*1024 {
		t.Errorf("MaxAvatarUploadBytes = %d, want 2 MiB", MaxAvatarUploadBytes)
	}
	if MaxAvatarSourceAxis != 4096 || MaxAvatarSourcePixels != 12_000_000 {
		t.Errorf("source bounds = %d, %d", MaxAvatarSourceAxis, MaxAvatarSourcePixels)
	}
	if AvatarSize != 256 || AvatarMediaType != "image/png" {
		t.Errorf("rendition = %d %q, want 256 image/png", AvatarSize, AvatarMediaType)
	}
	if err := ValidateMediaType(AvatarMediaType); err != nil {
		t.Errorf("AvatarMediaType: %v", err)
	}
}

func TestAvatarErrorCodes(t *testing.T) {
	assertErrorCodes(t, map[string]string{
		ErrorCodeAvatarInvalid:  "avatar_invalid",
		ErrorCodeAvatarNotFound: "avatar_not_found",
		ErrorCodeAvatarBusy:     "avatar_busy",
		ErrorCodeAgentsNoAvatar: "agents_no_avatar",
	})
}

func TestPrincipalAvatarV1Validate(t *testing.T) {
	good := func() PrincipalAvatarV1 {
		return PrincipalAvatarV1{
			PrincipalID: 3,
			SHA256:      goodAvatarSHA,
			MediaType:   AvatarMediaType,
			Width:       AvatarSize,
			Height:      AvatarSize,
			Size:        148213,
			CreatedAt:   NewTimestamp(time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)),
		}
	}
	tests := []struct {
		name    string
		mutate  func(*PrincipalAvatarV1)
		wantErr string
	}{
		{"valid", func(*PrincipalAvatarV1) {}, ""},
		// A small source is never upscaled.
		{"valid, one pixel", func(a *PrincipalAvatarV1) { a.Width, a.Height = 1, 1 }, ""},
		// Another media type is additive (avatars.md §3.3): the shape accepts it.
		{"valid, another media type", func(a *PrincipalAvatarV1) { a.MediaType = "image/jpeg" }, ""},

		{"zero principal_id", func(a *PrincipalAvatarV1) { a.PrincipalID = 0 }, "avatar principal_id must be positive, got 0"},
		{"negative principal_id", func(a *PrincipalAvatarV1) { a.PrincipalID = -1 }, "avatar principal_id must be positive, got -1"},
		{"no hash", func(a *PrincipalAvatarV1) { a.SHA256 = "" }, "avatar sha256 must be 64 lowercase hexadecimal characters"},
		{"short hash", func(a *PrincipalAvatarV1) { a.SHA256 = goodAvatarSHA[:63] }, "avatar sha256 must be 64"},
		{"upper-case hash", func(a *PrincipalAvatarV1) { a.SHA256 = strings.ToUpper(goodAvatarSHA) }, "avatar sha256 must be 64"},
		{"non-hex hash", func(a *PrincipalAvatarV1) { a.SHA256 = "g" + goodAvatarSHA[1:] }, "avatar sha256 must be 64"},
		{"no media type", func(a *PrincipalAvatarV1) { a.MediaType = "" }, "avatar media_type must be a bare type/subtype"},
		{"media type without subtype", func(a *PrincipalAvatarV1) { a.MediaType = "image" }, "avatar media_type must be a bare type/subtype"},
		{"media type with parameters", func(a *PrincipalAvatarV1) { a.MediaType = "image/png; charset=binary" }, "avatar media_type must be a bare type/subtype"},
		{"upper-case media type", func(a *PrincipalAvatarV1) { a.MediaType = "Image/PNG" }, "avatar media_type must be a bare type/subtype"},
		{"zero width", func(a *PrincipalAvatarV1) { a.Width = 0 }, "avatar width must be 1 to 256, got 0"},
		{"negative width", func(a *PrincipalAvatarV1) { a.Width = -1 }, "avatar width must be 1 to 256, got -1"},
		{"width over AvatarSize", func(a *PrincipalAvatarV1) { a.Width = AvatarSize + 1 }, "avatar width must be 1 to 256, got 257"},
		{"zero height", func(a *PrincipalAvatarV1) { a.Height = 0 }, "avatar height must be 1 to 256, got 0"},
		{"height over AvatarSize", func(a *PrincipalAvatarV1) { a.Height = AvatarSize + 1 }, "avatar height must be 1 to 256, got 257"},
		{"zero size", func(a *PrincipalAvatarV1) { a.Size = 0 }, "avatar size must be positive, got 0"},
		{"negative size", func(a *PrincipalAvatarV1) { a.Size = -1 }, "avatar size must be positive, got -1"},
		{"no created_at", func(a *PrincipalAvatarV1) { a.CreatedAt = Timestamp{} }, "avatar created_at is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := good()
			tt.mutate(&a)
			assertValidation(t, a.Validate(), tt.wantErr)
		})
	}
}

// The field is optional on all four naming documents: absent, it is not on
// the wire, so every document that predates avatars is byte-identical.
func TestAvatarSHA256IsOmittedWhenEmpty(t *testing.T) {
	docs := map[string]any{
		"ServerMemberV1":   ServerMemberV1{ID: 3, Kind: PrincipalHuman, Name: "wren"},
		"ChannelMemberV1":  ChannelMemberV1{PrincipalID: 3, Name: "wren", Kind: PrincipalHuman},
		"ChannelAuthorV1":  ChannelAuthorV1{PrincipalID: 3, Name: "wren", Kind: PrincipalHuman},
		"WhoAmIResponseV1": WhoAmIResponseV1{ID: 3, Kind: PrincipalHuman, Name: "wren", Role: RoleMember},
	}
	for name, doc := range docs {
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "avatar_sha256") {
			t.Errorf("%s without an avatar = %s, want no avatar_sha256", name, raw)
		}
	}
}

// The avatar_sha256 rule on each naming document: absent is fine, present
// it is a lowercase hex SHA-256, and an agent never carries one (avatars.md
// §7 O7).
func TestAvatarSHA256Validate(t *testing.T) {
	at := NewTimestamp(time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC))
	tests := []struct {
		name    string
		kind    PrincipalKind
		sha     string
		wantErr string
	}{
		{"human without", PrincipalHuman, "", ""},
		{"human with", PrincipalHuman, goodAvatarSHA, ""},
		{"agent without", PrincipalAgent, "", ""},
		{"agent with", PrincipalAgent, goodAvatarSHA, "is an agent and must not carry avatar_sha256"},
		{"human with a short hash", PrincipalHuman, goodAvatarSHA[:10], "avatar_sha256 must be 64 lowercase hexadecimal characters"},
		{"human with an upper-case hash", PrincipalHuman, strings.ToUpper(goodAvatarSHA), "avatar_sha256 must be 64 lowercase hexadecimal characters"},
	}
	for _, tt := range tests {
		t.Run("ServerMembersResponseV1/"+tt.name, func(t *testing.T) {
			page := ServerMembersResponseV1{Members: []ServerMemberV1{{ID: 3, Kind: tt.kind, Name: "wren", CreatedAt: at, AvatarSHA256: tt.sha}}}
			assertValidation(t, page.Validate(), tt.wantErr)
		})
		t.Run("ChannelMembersV1/"+tt.name, func(t *testing.T) {
			doc := ChannelMembersV1{Schema: ChannelMembersSchemaV1, ChannelID: 7, Members: []ChannelMemberV1{{PrincipalID: 3, CreatedAt: at, Name: "wren", Kind: tt.kind, AvatarSHA256: tt.sha}}}
			assertValidation(t, doc.Validate(), tt.wantErr)
		})
		t.Run("ChannelAuthorV1/"+tt.name, func(t *testing.T) {
			a := ChannelAuthorV1{PrincipalID: 3, Name: "wren", Kind: tt.kind, AvatarSHA256: tt.sha}
			assertValidation(t, a.Validate(), tt.wantErr)
		})
		t.Run("WhoAmIResponseV1/"+tt.name, func(t *testing.T) {
			r := WhoAmIResponseV1{ID: 3, Kind: tt.kind, Name: "wren", AvatarSHA256: tt.sha}
			assertValidation(t, r.Validate(), tt.wantErr)
		})
	}
}

// ChannelAuthorV1.Validate carries the avatar rule alone: the author's other
// fields keep the contract they had, so a blank name, a zero id or a kind
// this package does not know are not refused by it.
func TestChannelAuthorV1Validate(t *testing.T) {
	tests := []struct {
		name    string
		author  ChannelAuthorV1
		wantErr string
	}{
		{"human", ChannelAuthorV1{PrincipalID: 4, Name: "bob", Kind: PrincipalHuman}, ""},
		{"agent", ChannelAuthorV1{PrincipalID: 5, Name: "builder", Kind: PrincipalAgent}, ""},
		{"zero id", ChannelAuthorV1{Name: "bob", Kind: PrincipalHuman}, ""},
		{"blank name", ChannelAuthorV1{PrincipalID: 4, Name: " ", Kind: PrincipalHuman}, ""},
		{"no name", ChannelAuthorV1{PrincipalID: 4, Kind: PrincipalHuman}, ""},
		{"unknown kind", ChannelAuthorV1{PrincipalID: 4, Name: "bob", Kind: "robot"}, ""},
		{"no kind", ChannelAuthorV1{PrincipalID: 4, Name: "bob"}, ""},
		{"unknown kind with an avatar", ChannelAuthorV1{PrincipalID: 4, Name: "bob", Kind: "robot", AvatarSHA256: goodAvatarSHA}, ""},
		{"blank name with an avatar", ChannelAuthorV1{PrincipalID: 4, Name: " ", Kind: PrincipalHuman, AvatarSHA256: goodAvatarSHA}, ""},
		{"agent with an avatar", ChannelAuthorV1{PrincipalID: 5, Name: "builder", Kind: PrincipalAgent, AvatarSHA256: goodAvatarSHA}, "author 5 is an agent and must not carry avatar_sha256"},
		{"bad hash", ChannelAuthorV1{PrincipalID: 4, Name: "bob", Kind: PrincipalHuman, AvatarSHA256: "abc"}, "author 4 avatar_sha256 must be 64 lowercase hexadecimal characters"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertValidation(t, tt.author.Validate(), tt.wantErr)
		})
	}
}

// The row Validates of the member lists carry the avatar rule alone; the
// pages call them, and every other rule of a row stays the page's.
func TestServerMemberV1Validate(t *testing.T) {
	tests := []struct {
		name    string
		member  ServerMemberV1
		wantErr string
	}{
		{"human without", ServerMemberV1{ID: 3, Kind: PrincipalHuman, Name: "wren"}, ""},
		{"human with", ServerMemberV1{ID: 3, Kind: PrincipalHuman, Name: "wren", AvatarSHA256: goodAvatarSHA}, ""},
		{"agent without", ServerMemberV1{ID: 5, Kind: PrincipalAgent, Name: "leviathan"}, ""},
		// The page's rules are not the row's: a blank name passes here.
		{"blank name", ServerMemberV1{ID: 3, Kind: PrincipalHuman, Name: " "}, ""},
		{"agent with", ServerMemberV1{ID: 5, Kind: PrincipalAgent, Name: "leviathan", AvatarSHA256: goodAvatarSHA}, "member 5 is an agent and must not carry avatar_sha256"},
		{"short hash", ServerMemberV1{ID: 3, Kind: PrincipalHuman, Name: "wren", AvatarSHA256: goodAvatarSHA[:63]}, "member 3 avatar_sha256 must be 64 lowercase hexadecimal characters"},
		{"upper-case hash", ServerMemberV1{ID: 3, Kind: PrincipalHuman, Name: "wren", AvatarSHA256: strings.ToUpper(goodAvatarSHA)}, "member 3 avatar_sha256 must be 64"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertValidation(t, tt.member.Validate(), tt.wantErr)
		})
	}
}

func TestChannelMemberV1Validate(t *testing.T) {
	tests := []struct {
		name    string
		member  ChannelMemberV1
		wantErr string
	}{
		{"human without", ChannelMemberV1{PrincipalID: 3, Kind: PrincipalHuman, Name: "wren"}, ""},
		{"human with", ChannelMemberV1{PrincipalID: 3, Kind: PrincipalHuman, Name: "wren", AvatarSHA256: goodAvatarSHA}, ""},
		{"agent without", ChannelMemberV1{PrincipalID: 5, Kind: PrincipalAgent, Name: "bot"}, ""},
		// The older REST body may omit name and kind; the row rule does not
		// add them.
		{"no name or kind", ChannelMemberV1{PrincipalID: 3}, ""},
		{"agent with", ChannelMemberV1{PrincipalID: 5, Kind: PrincipalAgent, Name: "bot", AvatarSHA256: goodAvatarSHA}, "channel member 5 is an agent and must not carry avatar_sha256"},
		{"non-hex hash", ChannelMemberV1{PrincipalID: 3, Kind: PrincipalHuman, Name: "wren", AvatarSHA256: "g" + goodAvatarSHA[1:]}, "channel member 3 avatar_sha256 must be 64 lowercase hexadecimal characters"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertValidation(t, tt.member.Validate(), tt.wantErr)
		})
	}
}

// An explicit "avatar_sha256": "" decodes the same as absent and is read as
// no avatar, so it is not refused even on an agent row. A server never sends
// it: the field is omitempty.
func TestAvatarSHA256EmptyIsNoAvatar(t *testing.T) {
	var m ServerMemberV1
	if err := json.Unmarshal([]byte(`{"id":5,"kind":"agent","name":"leviathan","created_at":"2026-12-06T12:00:00.000Z","avatar_sha256":""}`), &m); err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(); err != nil {
		t.Errorf("agent row with avatar_sha256 \"\": Validate = %v, want nil", err)
	}
	if err := (ServerMembersResponseV1{Members: []ServerMemberV1{m}}).Validate(); err != nil {
		t.Errorf("page with that row: Validate = %v, want nil", err)
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "avatar_sha256") {
		t.Errorf("re-encoded row = %s, want no avatar_sha256", raw)
	}
}

// The published author fixtures are authors the new Validate accepts.
func TestChannelAuthorFixturesValidate(t *testing.T) {
	var a ChannelAuthorV1
	decodeFixture(t, "channel-author-v1.json", &a)
	if err := a.Validate(); err != nil {
		t.Errorf("channel-author-v1.json: Validate = %v", err)
	}
	for _, file := range []string{"channel-authors-response-v1.json", "channel-authors-response-v1-empty.json"} {
		var r ChannelAuthorsResponseV1
		decodeFixture(t, file, &r)
		for _, a := range r.Authors {
			if err := a.Validate(); err != nil {
				t.Errorf("%s: author %d: Validate = %v", file, a.PrincipalID, err)
			}
		}
	}
}
