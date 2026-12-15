package schema

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestCredentialGoldenFixtures(t *testing.T) {
	tests := []struct {
		file string
		new  func() any
	}{
		{"credential-v1.json", func() any { return new(CredentialV1) }},
		{"credential-v1-kept.json", func() any { return new(CredentialV1) }},
		{"credential-v1-revoked.json", func() any { return new(CredentialV1) }},
		{"credential-v1-renews.json", func() any { return new(CredentialV1) }},
		{"credential-v1-renewed.json", func() any { return new(CredentialV1) }},
		// An idle bound and the setup scope (ADR-009, issue #704).
		{"credential-v1-idle.json", func() any { return new(CredentialV1) }},
		{"credential-v1-setup.json", func() any { return new(CredentialV1) }},
		{"own-credential-v1-idle.json", func() any { return new(OwnCredentialV1) }},
		{"create-credential-request-v1.json", func() any { return new(CreateCredentialRequestV1) }},
		{"create-credential-request-v1-renews.json", func() any { return new(CreateCredentialRequestV1) }},
		{"renew-credential-request-v1.json", func() any { return new(RenewCredentialRequestV1) }},
		{"create-credential-response-v1.json", func() any { return new(CreateCredentialResponseV1) }},
		{"rotate-credential-response-v1.json", func() any { return new(RotateCredentialResponseV1) }},
		{"list-credentials-response-v1.json", func() any { return new(ListCredentialsResponseV1) }},
		{"list-credentials-response-v1-empty.json", func() any { return new(ListCredentialsResponseV1) }},
		{"own-credential-v1.json", func() any { return new(OwnCredentialV1) }},
		{"own-credential-v1-kept.json", func() any { return new(OwnCredentialV1) }},
		{"own-credential-v1-kept-android.json", func() any { return new(OwnCredentialV1) }},
		{"own-credential-v1-current.json", func() any { return new(OwnCredentialV1) }},
		// A sign-in with an active push registration (issue #1712).
		{"own-credential-v1-push.json", func() any { return new(OwnCredentialV1) }},
		{"list-own-credentials-response-v1.json", func() any { return new(ListOwnCredentialsResponseV1) }},
		{"list-own-credentials-response-v1-empty.json", func() any { return new(ListOwnCredentialsResponseV1) }},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			assertGoldenFixture(t, tt.file, tt.new)
		})
	}
}

func TestCredentialFixtureTokenShape(t *testing.T) {
	for _, file := range []string{"create-credential-response-v1.json", "rotate-credential-response-v1.json"} {
		raw, err := os.ReadFile(filepath.Join("testdata", file)) // #nosec G304 -- fixture name from this test's own table
		if err != nil {
			t.Fatal(err)
		}
		var resp CreateCredentialResponseV1
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(resp.Token, CredentialTokenPrefix) || len(resp.Token) != CredentialTokenLength {
			t.Errorf("%s: token %q is not prefix+43 chars (%d)", file, resp.Token, CredentialTokenLength)
		}
	}
}

// TestCredentialV1HasNoSecretFields pins the exact JSON key set of the
// credential object, in both the fixtures and a fully populated value: no
// token, hash, or secret may ever appear on it.
func TestCredentialV1HasNoSecretFields(t *testing.T) {
	want := []string{"created_at", "expires_at", "id", "label", "principal_id", "renews", "revoked_at"}

	ts := NewTimestamp(time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC))
	full := CredentialV1{ID: 1, PrincipalID: 2, Label: "l", CreatedAt: ts, ExpiresAt: &ts, RevokedAt: &ts, Renews: true}
	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	var got []string
	for k := range keys {
		got = append(got, k)
	}
	sort.Strings(got)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("CredentialV1 keys = %v, want %v", got, want)
	}

	for _, file := range []string{"credential-v1.json", "credential-v1-revoked.json", "credential-v1-renews.json"} {
		b, err := os.ReadFile(filepath.Join("testdata", file)) // #nosec G304 -- fixture name from this test's own table
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		for k := range m {
			if !slices.Contains(want, k) {
				t.Errorf("%s has unexpected key %q", file, k)
			}
		}
	}
}

// TestOwnCredentialV1HasNoSecretFields pins the key set of a sign-in as its
// holder sees it (issue #496): no token, hash or secret, and no principal.
func TestOwnCredentialV1HasNoSecretFields(t *testing.T) {
	ts := NewTimestamp(time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC))
	full := OwnCredentialV1{ID: 1, Label: "l", CreatedAt: ts, ExpiresAt: &ts, Renews: true, Current: true, Push: true}
	if got, want := jsonKeys(t, full), "created_at,current,expires_at,id,label,push,renews"; got != want {
		t.Errorf("OwnCredentialV1 keys = %s, want %s", got, want)
	}
	if got, want := jsonKeys(t, OwnCredentialV1{}), "created_at,id,label"; got != want {
		t.Errorf("a bare OwnCredentialV1's keys = %s, want %s", got, want)
	}
}

func TestCreateCredentialRequestValidate(t *testing.T) {
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	future := NewTimestamp(now.Add(time.Hour))
	past := NewTimestamp(now.Add(-time.Hour))
	atNow := NewTimestamp(now)

	tests := []struct {
		name    string
		req     CreateCredentialRequestV1
		wantErr string
	}{
		{"label only", CreateCredentialRequestV1{Label: "ci"}, ""},
		{"future expiry", CreateCredentialRequestV1{Label: "ci", ExpiresAt: &future}, ""},
		{"label at limit", CreateCredentialRequestV1{Label: strings.Repeat("a", 100)}, ""},
		{"multibyte label at limit", CreateCredentialRequestV1{Label: strings.Repeat("é", 100)}, ""},
		{"empty label", CreateCredentialRequestV1{}, "blank"},
		{"blank label", CreateCredentialRequestV1{Label: " \t\n"}, "blank"},
		{"label too long", CreateCredentialRequestV1{Label: strings.Repeat("a", 101)}, "at most 100"},
		{"multibyte label too long", CreateCredentialRequestV1{Label: strings.Repeat("é", 101)}, "at most 100"},
		{"label with newline", CreateCredentialRequestV1{Label: "ci\nbuilds"}, "control characters"},
		{"label with bidi override", CreateCredentialRequestV1{Label: "ci\u202ebuilds"}, "bidi controls"},
		{"label with leading space", CreateCredentialRequestV1{Label: " ci"}, "whitespace"},
		{"expiry in past", CreateCredentialRequestV1{Label: "ci", ExpiresAt: &past}, "future"},
		{"expiry exactly now", CreateCredentialRequestV1{Label: "ci", ExpiresAt: &atNow}, "future"},
		{"renewable", CreateCredentialRequestV1{Label: "web", RenewLifetimeSeconds: seconds(90 * 24 * 60 * 60)}, ""},
		{"renewable at the floor", CreateCredentialRequestV1{Label: "web", RenewLifetimeSeconds: seconds(MinCredentialRenewLifetimeSeconds)}, ""},
		{"renewable at the ceiling", CreateCredentialRequestV1{Label: "web", RenewLifetimeSeconds: seconds(MaxCredentialRenewLifetimeSeconds)}, ""},
		{"renewable below the floor", CreateCredentialRequestV1{Label: "web", RenewLifetimeSeconds: seconds(MinCredentialRenewLifetimeSeconds - 1)}, "between"},
		{"renewable for a day never renews", CreateCredentialRequestV1{Label: "web", RenewLifetimeSeconds: seconds(24 * 60 * 60)}, "between"},
		{"renewable above the ceiling", CreateCredentialRequestV1{Label: "web", RenewLifetimeSeconds: seconds(MaxCredentialRenewLifetimeSeconds + 1)}, "between"},
		{"renewable zero", CreateCredentialRequestV1{Label: "web", RenewLifetimeSeconds: seconds(0)}, "between"},
		{"renewable negative", CreateCredentialRequestV1{Label: "web", RenewLifetimeSeconds: seconds(-1)}, "between"},
		{"renewable with a fixed expiry", CreateCredentialRequestV1{Label: "web", ExpiresAt: &future, RenewLifetimeSeconds: seconds(MinCredentialRenewLifetimeSeconds)}, "cannot both"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.req.Validate(now)
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("Validate() = %v, want nil", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("Validate() = %v, want error containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestRenewCredentialRequestValidate(t *testing.T) {
	now := time.Date(2026, 12, 2, 15, 0, 0, 999999, time.UTC)
	for _, tt := range []struct {
		name string
		at   time.Time
		want bool
	}{
		{"future", now.Add(time.Hour), true},
		{"past", now.Add(-time.Hour), false},
		{"at now after normalization", now, false},
		{"next millisecond", now.Truncate(time.Millisecond).Add(time.Millisecond), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := RenewCredentialRequestV1{ExpiresAt: NewTimestamp(tt.at)}
			if err := req.Validate(now); (err == nil) != tt.want {
				t.Errorf("Validate() = %v, want valid %v", err, tt.want)
			}
		})
	}
	t.Run("required", func(t *testing.T) {
		if err := (RenewCredentialRequestV1{}).Validate(now); err == nil {
			t.Error("a missing expires_at was accepted")
		}
	})
}

func TestRenewCredentialRequestCanonicalizes(t *testing.T) {
	var req RenewCredentialRequestV1
	if err := json.Unmarshal([]byte(`{"expires_at":"2026-12-02T17:00:00.123456+01:00"}`), &req); err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"expires_at":"2026-12-02T16:00:00.123Z"}`; string(got) != want {
		t.Errorf("wire form = %s, want %s", got, want)
	}
}

// seconds is a renew_lifetime_seconds value.
func seconds(s int64) *int64 { return &s }
