package livekit

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)

func testClient(t *testing.T, apiURL string) *Client {
	t.Helper()
	c, err := New(Config{URL: "ws://lk.test", APIURL: apiURL, APIKey: "devkey", APISecret: NewSecret("s3cret-value")})
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return testNow }
	return c
}

// decodeJWT verifies the HS256 signature with secret and returns the header
// and claims. It fails the test on a bad signature.
func decodeJWT(t *testing.T, token, secret string) (header, claims map[string]any) {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d parts", len(parts))
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(want), []byte(parts[2])) {
		t.Fatal("signature does not verify")
	}
	for i, dst := range []*map[string]any{&header, &claims} {
		raw, err := base64.RawURLEncoding.DecodeString(parts[i])
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, dst); err != nil {
			t.Fatal(err)
		}
	}
	return header, claims
}

func TestJoinToken(t *testing.T) {
	tests := []struct {
		name       string
		canPublish bool
		lifetime   time.Duration
		backdate   time.Duration
	}{
		{"publisher", true, 60 * time.Second, 30 * time.Second},
		{"listener only", false, 60 * time.Second, 30 * time.Second},
		{"no backdate", true, 5 * time.Minute, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := testClient(t, "http://unused")
			tok, err := c.JoinToken(JoinParams{
				Identity: "p7", Room: "conch-abc", CanPublish: tt.canPublish,
				Lifetime: tt.lifetime, BackdateNotBefore: tt.backdate,
			})
			if err != nil {
				t.Fatal(err)
			}
			header, claims := decodeJWT(t, tok, "s3cret-value")
			if !reflect.DeepEqual(header, map[string]any{"alg": "HS256", "typ": "JWT"}) {
				t.Errorf("header = %v", header)
			}
			if got, want := len(claims), 6; got != want {
				t.Errorf("claims = %v, want exactly iss, sub, jti, nbf, exp, video", claims)
			}
			if id, _ := claims["jti"].(string); len(id) != 16 {
				t.Errorf("jti = %v, want 16 characters", claims["jti"])
			}
			if claims["iss"] != "devkey" || claims["sub"] != "p7" {
				t.Errorf("iss/sub = %v/%v", claims["iss"], claims["sub"])
			}
			if got, want := claims["nbf"], float64(testNow.Add(-tt.backdate).Unix()); got != want {
				t.Errorf("nbf = %v, want %v", got, want)
			}
			if got, want := claims["exp"], float64(testNow.Add(tt.lifetime).Unix()); got != want {
				t.Errorf("exp = %v, want %v", got, want)
			}
			wantVideo := map[string]any{
				"roomJoin": true, "room": "conch-abc", "canSubscribe": true,
				"canPublish": tt.canPublish, "canPublishData": false,
				"canPublishSources":    []any{"microphone"},
				"canUpdateOwnMetadata": false,
			}
			if !reflect.DeepEqual(claims["video"], wantVideo) {
				t.Errorf("video = %v, want %v", claims["video"], wantVideo)
			}
			// A wrong secret must not verify.
			parts := strings.Split(tok, ".")
			mac := hmac.New(sha256.New, []byte("wrong"))
			mac.Write([]byte(parts[0] + "." + parts[1]))
			if hmac.Equal([]byte(base64.RawURLEncoding.EncodeToString(mac.Sum(nil))), []byte(parts[2])) {
				t.Error("token verifies under the wrong secret")
			}
		})
	}
}

func TestJoinTokenRejectsBadParams(t *testing.T) {
	c := testClient(t, "http://unused")
	tests := []struct {
		name string
		p    JoinParams
	}{
		{"no identity", JoinParams{Room: "r", Lifetime: time.Second}},
		{"no room", JoinParams{Identity: "p1", Lifetime: time.Second}},
		{"zero lifetime", JoinParams{Identity: "p1", Room: "r"}},
		{"a name longer than LiveKit admits", JoinParams{Identity: "p1", Room: "r", Lifetime: time.Second, Name: strings.Repeat("n", MaxNameBytes+1)}},
		{"negative backdate", JoinParams{Identity: "p1", Room: "r", Lifetime: time.Second, BackdateNotBefore: -time.Second}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tok, err := c.JoinToken(tt.p)
			if err == nil || tok != "" {
				t.Fatalf("token %q, err %v; want an error", tok, err)
			}
			if strings.Contains(err.Error(), "s3cret-value") {
				t.Error("error contains the secret")
			}
		})
	}
}

func TestNewRequiresConfig(t *testing.T) {
	if _, err := New(Config{}); err == nil {
		t.Fatal("New(Config{}) succeeded")
	}
}

// Every join token is a distinct string, even for the same identity and room
// at the same instant: the test client's clock is frozen, so only the random
// "jti" can tell them apart. Admin tokens carry none.
func TestJoinTokensAreDistinct(t *testing.T) {
	// A client of its own, with another secret, and the clock frozen.
	const secret = "another-s3cret"
	c, err := New(Config{URL: "ws://lk.test", APIURL: "http://unused", APIKey: "devkey", APISecret: NewSecret(secret)})
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return testNow }
	p := JoinParams{Identity: "p7", Room: "conch-room", CanPublish: true, Lifetime: 15 * time.Second}
	seen := map[string]bool{}
	ids := map[string]bool{}
	for i := 0; i < 50; i++ {
		token, err := c.JoinToken(p)
		if err != nil {
			t.Fatal(err)
		}
		if seen[token] {
			t.Fatalf("token %d repeats an earlier one", i)
		}
		seen[token] = true
		_, cl := decodeJWT(t, token, secret)
		id, _ := cl["jti"].(string)
		if len(id) != 16 || ids[id] {
			t.Fatalf("jti = %q: want 16 characters (96 random bits), never repeated", id)
		}
		ids[id] = true
	}
	admin, err := c.adminToken(adminGrant{RoomList: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, cl := decodeJWT(t, admin, secret); cl["jti"] != nil {
		t.Errorf("an admin token carries jti %v", cl["jti"])
	}
}

// The companion's and the viewer's grants (issue #933), decoded from the
// signed token. The person's own token is asserted by TestJoinToken and does
// not change.
func TestJoinTokenCompanionGrants(t *testing.T) {
	tests := []struct {
		name      string
		companion *CompanionJoin
		identity  string
		want      map[string]any
	}{
		{
			name: "companion that subscribes", companion: &CompanionJoin{CanSubscribe: true, PublishScreen: true}, identity: "p7.screen",
			want: map[string]any{
				"roomJoin": true, "room": "conch-abc", "canSubscribe": true,
				"canPublish": true, "canPublishData": false, "canPublishSources": []any{"screen_share"},
				"canUpdateOwnMetadata": false,
			},
		},
		{
			name: "publish-only companion", companion: &CompanionJoin{PublishScreen: true}, identity: "p7.screen",
			want: map[string]any{
				"roomJoin": true, "room": "conch-abc", "canSubscribe": false,
				"canPublish": true, "canPublishData": false, "canPublishSources": []any{"screen_share"},
				"canUpdateOwnMetadata": false,
			},
		},
		{
			name: "viewer", companion: &CompanionJoin{CanSubscribe: true}, identity: "p7.view",
			want: map[string]any{
				"roomJoin": true, "room": "conch-abc", "canSubscribe": true,
				"canPublish": false, "canPublishData": false, "canPublishSources": []any{},
				"canUpdateOwnMetadata": false,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := testClient(t, "http://unused")
			tok, err := c.JoinToken(JoinParams{Identity: tt.identity, Room: "conch-abc", Companion: tt.companion, Lifetime: 15 * time.Second})
			if err != nil {
				t.Fatal(err)
			}
			_, claims := decodeJWT(t, tok, "s3cret-value")
			if claims["sub"] != tt.identity {
				t.Errorf("sub = %v, want %s", claims["sub"], tt.identity)
			}
			if !reflect.DeepEqual(claims["video"], tt.want) {
				t.Errorf("video = %v, want %v", claims["video"], tt.want)
			}
			if _, hidden := claims["video"].(map[string]any)["hidden"]; hidden {
				t.Error("a companion grant sets hidden")
			}
			if got, want := claims["exp"], float64(testNow.Add(15*time.Second).Unix()); got != want {
				t.Errorf("exp = %v, want %v", got, want)
			}
			// The empty list is an empty array on the wire, never null.
			if raw := strings.Split(tok, ".")[1]; tt.name == "viewer" {
				body, _ := base64.RawURLEncoding.DecodeString(raw)
				if !strings.Contains(string(body), `"canPublishSources":[]`) {
					t.Errorf("viewer claims %s do not carry an empty source array", body)
				}
			}
		})
	}
}

// A caller cannot combine a companion's grant with the person's microphone
// right, nor with NoSubscribe.
func TestJoinTokenCompanionRefusesCanPublish(t *testing.T) {
	for _, tt := range []struct {
		name string
		p    JoinParams
	}{
		{"can publish", JoinParams{CanPublish: true}},
		{"no subscribe", JoinParams{NoSubscribe: true}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := testClient(t, "http://unused")
			tt.p.Identity, tt.p.Room, tt.p.Lifetime = "p7.screen", "r", time.Second
			tt.p.Companion = &CompanionJoin{PublishScreen: true}
			tok, err := c.JoinToken(tt.p)
			if err == nil || tok != "" {
				t.Fatalf("token %q, err %v; want an error", tok, err)
			}
		})
	}
}

// claimsWithoutJTI decodes token's claims as the exact JSON bytes LiveKit
// receives, with the random "jti" value replaced by JTI, so that a test can
// compare the whole body byte for byte.
func claimsWithoutJTI(t *testing.T, token, secret string) string {
	t.Helper()
	_, cl := decodeJWT(t, token, secret)
	id, _ := cl["jti"].(string)
	if len(id) != 16 {
		t.Fatalf("jti = %v, want 16 characters", cl["jti"])
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.Split(token, ".")[1])
	if err != nil {
		t.Fatal(err)
	}
	return strings.Replace(string(raw), `"jti":"`+id+`"`, `"jti":"JTI"`, 1)
}

// Every token conchd's routes issue a person, over the inputs of the tests
// above and the metadata channel voice sets, byte for byte: what main issued
// before Name and Attributes existed (issue #3239), and since issue #3244
// canUpdateOwnMetadata false on every one, where it was left out of a token
// without metadata.
func TestJoinTokenWithoutMarks(t *testing.T) {
	tests := []struct {
		name string
		p    JoinParams
		want string
	}{
		{
			name: "publisher",
			p:    JoinParams{Identity: "p7", Room: "conch-abc", CanPublish: true, Lifetime: 60 * time.Second, BackdateNotBefore: 30 * time.Second},
			want: `{"iss":"devkey","sub":"p7","jti":"JTI","nbf":1791547170,"exp":1791547260,"video":{"roomJoin":true,"room":"conch-abc","canSubscribe":true,"canPublish":true,"canPublishData":false,"canPublishSources":["microphone"],"canUpdateOwnMetadata":false}}`,
		},
		{
			name: "listener only",
			p:    JoinParams{Identity: "p7", Room: "conch-abc", Lifetime: 60 * time.Second, BackdateNotBefore: 30 * time.Second},
			want: `{"iss":"devkey","sub":"p7","jti":"JTI","nbf":1791547170,"exp":1791547260,"video":{"roomJoin":true,"room":"conch-abc","canSubscribe":true,"canPublish":false,"canPublishData":false,"canPublishSources":["microphone"],"canUpdateOwnMetadata":false}}`,
		},
		{
			name: "no backdate",
			p:    JoinParams{Identity: "p7", Room: "conch-abc", CanPublish: true, Lifetime: 5 * time.Minute},
			want: `{"iss":"devkey","sub":"p7","jti":"JTI","nbf":1791547200,"exp":1791547500,"video":{"roomJoin":true,"room":"conch-abc","canSubscribe":true,"canPublish":true,"canPublishData":false,"canPublishSources":["microphone"],"canUpdateOwnMetadata":false}}`,
		},
		{
			name: "channel voice with its presence-owner metadata",
			p:    JoinParams{Identity: "p7", Room: "conch-abc", CanPublish: true, Metadata: "owner-marker", Lifetime: 15 * time.Second},
			want: `{"iss":"devkey","sub":"p7","jti":"JTI","nbf":1791547200,"exp":1791547215,"video":{"roomJoin":true,"room":"conch-abc","canSubscribe":true,"canPublish":true,"canPublishData":false,"canPublishSources":["microphone"],"canUpdateOwnMetadata":false},"metadata":"owner-marker"}`,
		},
		{
			name: "companion that subscribes",
			p:    JoinParams{Identity: "p7.screen", Room: "conch-abc", Companion: &CompanionJoin{CanSubscribe: true, PublishScreen: true}, Lifetime: 15 * time.Second},
			want: `{"iss":"devkey","sub":"p7.screen","jti":"JTI","nbf":1791547200,"exp":1791547215,"video":{"roomJoin":true,"room":"conch-abc","canSubscribe":true,"canPublish":true,"canPublishData":false,"canPublishSources":["screen_share"],"canUpdateOwnMetadata":false}}`,
		},
		{
			name: "publish-only companion",
			p:    JoinParams{Identity: "p7.screen", Room: "conch-abc", Companion: &CompanionJoin{PublishScreen: true}, Lifetime: 15 * time.Second},
			want: `{"iss":"devkey","sub":"p7.screen","jti":"JTI","nbf":1791547200,"exp":1791547215,"video":{"roomJoin":true,"room":"conch-abc","canSubscribe":false,"canPublish":true,"canPublishData":false,"canPublishSources":["screen_share"],"canUpdateOwnMetadata":false}}`,
		},
		{
			name: "viewer with metadata",
			p:    JoinParams{Identity: "p7.view", Room: "conch-abc", Companion: &CompanionJoin{CanSubscribe: true}, Metadata: "owner-marker", Lifetime: 15 * time.Second},
			want: `{"iss":"devkey","sub":"p7.view","jti":"JTI","nbf":1791547200,"exp":1791547215,"video":{"roomJoin":true,"room":"conch-abc","canSubscribe":true,"canPublish":false,"canPublishData":false,"canPublishSources":[],"canUpdateOwnMetadata":false},"metadata":"owner-marker"}`,
		},
		{
			name: "one that may talk and not listen",
			p:    JoinParams{Identity: "p7", Room: "conch-abc", CanPublish: true, NoSubscribe: true, Metadata: "owner-marker", Lifetime: 15 * time.Second},
			want: `{"iss":"devkey","sub":"p7","jti":"JTI","nbf":1791547200,"exp":1791547215,"video":{"roomJoin":true,"room":"conch-abc","canSubscribe":false,"canPublish":true,"canPublishData":false,"canPublishSources":["microphone"],"canUpdateOwnMetadata":false},"metadata":"owner-marker"}`,
		},
		{
			name: "an empty attribute map is unset",
			p:    JoinParams{Identity: "p7", Room: "conch-abc", CanPublish: true, Attributes: map[string]string{}, Lifetime: 5 * time.Minute},
			want: `{"iss":"devkey","sub":"p7","jti":"JTI","nbf":1791547200,"exp":1791547500,"video":{"roomJoin":true,"room":"conch-abc","canSubscribe":true,"canPublish":true,"canPublishData":false,"canPublishSources":["microphone"],"canUpdateOwnMetadata":false}}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := testClient(t, "http://unused")
			tok, err := c.JoinToken(tt.p)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Split(tok, ".")[0]; got != jwtHeader {
				t.Errorf("header = %q, want %q", got, jwtHeader)
			}
			if got := claimsWithoutJTI(t, tok, "s3cret-value"); got != tt.want {
				t.Errorf("claims =\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

// Name and Attributes write exactly the "name" and "attributes" claims
// (03-design §5.2, marking). Nothing else changes.
func TestJoinTokenNameAndAttributes(t *testing.T) {
	const base = `"iss":"devkey","sub":"p9","jti":"JTI","nbf":1791547200,"exp":1791547215,"video":{"roomJoin":true,"room":"conch-abc","canSubscribe":true,"canPublish":true,"canPublishData":false,"canPublishSources":["microphone"],"canUpdateOwnMetadata":false}`
	tests := []struct {
		name  string
		p     JoinParams
		want  string
		nAttr int
	}{
		{
			name: "name only",
			p:    JoinParams{Name: "[agent] ka-bot"},
			want: `{` + base + `,"name":"[agent] ka-bot"}`,
		},
		{
			name:  "attributes only, keys in sorted order",
			p:     JoinParams{Attributes: map[string]string{"conch.principal": "9", "conch.kind": "agent"}},
			want:  `{` + base + `,"attributes":{"conch.kind":"agent","conch.principal":"9"}}`,
			nAttr: 2,
		},
		{
			name:  "metadata, name and attributes",
			p:     JoinParams{Metadata: "owner-marker", Name: "[agent] ka-bot", Attributes: map[string]string{"conch.kind": "agent"}},
			want:  `{` + base + `,"metadata":"owner-marker","name":"[agent] ka-bot","attributes":{"conch.kind":"agent"}}`,
			nAttr: 1,
		},
		{
			name:  "an attribute with an empty value is written",
			p:     JoinParams{Attributes: map[string]string{"conch.kind": ""}},
			want:  `{` + base + `,"attributes":{"conch.kind":""}}`,
			nAttr: 1,
		},
		{
			name: "JSON-significant characters are escaped, not injected",
			p:    JoinParams{Name: `a","video":{"roomAdmin":true}`},
			want: `{` + base + `,"name":"a\",\"video\":{\"roomAdmin\":true}"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := testClient(t, "http://unused")
			p := tt.p
			p.Identity, p.Room, p.CanPublish, p.Lifetime = "p9", "conch-abc", true, 15*time.Second
			tok, err := c.JoinToken(p)
			if err != nil {
				t.Fatal(err)
			}
			if got := claimsWithoutJTI(t, tok, "s3cret-value"); got != tt.want {
				t.Errorf("claims =\n%s\nwant\n%s", got, tt.want)
			}
			_, cl := decodeJWT(t, tok, "s3cret-value")
			if p.Name != "" && cl["name"] != p.Name {
				t.Errorf("name = %v, want %q", cl["name"], p.Name)
			}
			attrs, _ := cl["attributes"].(map[string]any)
			if len(attrs) != tt.nAttr {
				t.Errorf("attributes = %v, want %d", cl["attributes"], tt.nAttr)
			}
			for k, v := range p.Attributes {
				if attrs[k] != v {
					t.Errorf("attribute %q = %v, want %q", k, attrs[k], v)
				}
			}
			if v := cl["video"].(map[string]any); v["roomAdmin"] != nil {
				t.Errorf("video grant gained roomAdmin: %v", v)
			}
		})
	}
}

// An attribute needs a key: LiveKit cannot address an empty one.
func TestJoinTokenRefusesEmptyAttributeKey(t *testing.T) {
	c := testClient(t, "http://unused")
	tok, err := c.JoinToken(JoinParams{Identity: "p9", Room: "r", Attributes: map[string]string{"": "x"}, Lifetime: time.Second})
	if err == nil || tok != "" {
		t.Fatalf("token %q, err %v; want an error", tok, err)
	}
}
