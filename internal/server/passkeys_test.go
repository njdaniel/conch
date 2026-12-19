package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

func TestParsePasskeySettings(t *testing.T) {
	for _, tt := range []struct {
		name, rpID, origin, related string
		want                        PasskeySettings
		wantErr                     string
		warns                       bool
	}{
		{name: "off", want: PasskeySettings{}},
		{name: "host, default origin", rpID: "chat.example.org", want: PasskeySettings{"chat.example.org", "https://chat.example.org"}},
		{name: "upper case is folded", rpID: "Chat.Example.ORG", origin: "HTTPS://CHAT.example.org", want: PasskeySettings{"chat.example.org", "https://chat.example.org"}},
		{name: "a port is kept", rpID: "chat.example.org", origin: "https://chat.example.org:8443", want: PasskeySettings{"chat.example.org", "https://chat.example.org:8443"}},
		{name: "the default port is dropped", rpID: "chat.example.org", origin: "https://chat.example.org:443", want: PasskeySettings{"chat.example.org", "https://chat.example.org"}},
		{name: "a trailing slash is dropped", rpID: "chat.example.org", origin: "https://chat.example.org/", want: PasskeySettings{"chat.example.org", "https://chat.example.org"}},
		{name: "localhost over http", rpID: "localhost", origin: "http://localhost:8080", want: PasskeySettings{"localhost", "http://localhost:8080"}},
		{name: "localhost over http, default port", rpID: "localhost", origin: "http://localhost:80", want: PasskeySettings{"localhost", "http://localhost"}},
		{name: ".local warns", rpID: "conch.local", want: PasskeySettings{"conch.local", "https://conch.local"}, warns: true},
		{name: "punycode", rpID: "xn--bcher-kva.example", want: PasskeySettings{"xn--bcher-kva.example", "https://xn--bcher-kva.example"}},
		{name: "IPv4", rpID: "192.0.2.1", wantErr: "IP address"},
		{name: "IPv6", rpID: "::1", wantErr: "host name alone"},
		{name: "IPv6 brackets", rpID: "[::1]", wantErr: "host name alone"},
		{name: "short IPv4", rpID: "127.1", wantErr: "IPv4"},
		{name: "hex IPv4", rpID: "0x7f.0.0.1", wantErr: "IPv4"},
		{name: "numeric last label", rpID: "example.123", wantErr: "IPv4"},
		{name: "scheme", rpID: "https://chat.example.org", wantErr: "no scheme"},
		{name: "port", rpID: "chat.example.org:443", wantErr: "no port"},
		{name: "path", rpID: "chat.example.org/x", wantErr: "no port"},
		{name: "trailing dot", rpID: "chat.example.org.", wantErr: "dot"},
		{name: "single label", rpID: "conch", wantErr: "single-label"},
		{name: "underscore", rpID: "my_host.example.org", wantErr: "not a host name"},
		{name: "hyphen at an end", rpID: "-chat.example.org", wantErr: "not a host name"},
		{name: "empty label", rpID: "chat..example.org", wantErr: "not a host name"},
		{name: "non-ASCII", rpID: "bücher.example", wantErr: "xn--"},
		{name: "origin on a parent domain", rpID: "chat.example.org", origin: "https://example.org", wantErr: "exactly the RP ID"},
		{name: "origin on a sibling", rpID: "chat.example.org", origin: "https://other.example.org", wantErr: "exactly the RP ID"},
		{name: "origin over http", rpID: "chat.example.org", origin: "http://chat.example.org", wantErr: "http"},
		{name: "origin with a path", rpID: "chat.example.org", origin: "https://chat.example.org/app", wantErr: "no path"},
		{name: "origin with a query", rpID: "chat.example.org", origin: "https://chat.example.org?x=1", wantErr: "nothing else"},
		{name: "origin with a user", rpID: "chat.example.org", origin: "https://u@chat.example.org", wantErr: "nothing else"},
		{name: "origin with a bad port", rpID: "chat.example.org", origin: "https://chat.example.org:99999", wantErr: "port"},
		{name: "origin with another scheme", rpID: "chat.example.org", origin: "ftp://chat.example.org", wantErr: "https"},
		{name: "origin without an RP ID", origin: "https://chat.example.org", wantErr: "needs CONCHD_PASSKEY_RP_ID"},
		{name: "related origins", rpID: "chat.example.org", related: "https://other.example", wantErr: "not supported"},
		{name: "related origins with passkeys off", related: "https://other.example", wantErr: "not supported"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, warns, err := ParsePasskeySettings(tt.rpID, tt.origin, tt.related)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want one containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
			if (len(warns) > 0) != tt.warns {
				t.Errorf("warnings %v, want some: %t", warns, tt.warns)
			}
		})
	}
}

func TestPasskeyCeremonyCaps(t *testing.T) {
	now := time.Now()
	n := 0
	start := func() (string, time.Time, error) {
		n++
		return fmt.Sprint("c", n), now.Add(5 * time.Minute), nil
	}
	c := newPasskeyCeremonyCaps()
	for i := 0; i < maxPasskeyCeremoniesPerPrincipal; i++ {
		if ok, err := c.begin(1, "a", now, start); !ok || err != nil {
			t.Fatalf("begin %d = %t, %v", i, ok, err)
		}
	}
	if ok, _ := c.begin(1, "b", now, start); ok {
		t.Error("a fifth ceremony for one principal was allowed")
	}
	for i := 0; i < maxPasskeyCeremoniesPerAddress-maxPasskeyCeremoniesPerPrincipal; i++ {
		if ok, _ := c.begin(int64(10+i), "a", now, start); !ok {
			t.Fatalf("another principal's ceremony %d on the address was refused", i)
		}
	}
	if ok, _ := c.begin(99, "a", now, start); ok {
		t.Error("a ninth ceremony for one address was allowed")
	}
	c.finish("c1")
	if ok, _ := c.begin(1, "b", now, start); !ok {
		t.Error("a finished ceremony still counts")
	}
	if ok, _ := c.begin(99, "a", now.Add(6*time.Minute), start); !ok {
		t.Error("expired ceremonies still count")
	}
}

// softPasskey is a software ES256 authenticator for the end-to-end tests.
type softPasskey struct {
	key    *ecdsa.PrivateKey
	credID []byte
}

func newSoftPasskey(t *testing.T) *softPasskey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 32)
	if _, err := rand.Read(id); err != nil {
		t.Fatal(err)
	}
	return &softPasskey{key: k, credID: id}
}

// Minimal CBOR for the attestation object: unsigned and negative ints,
// byte and text strings, and maps, in the order given.
func cborHead(major byte, n uint64) []byte {
	switch {
	case n < 24:
		return []byte{major<<5 | byte(n)}
	case n < 1<<8:
		return []byte{major<<5 | 24, byte(n)}
	default:
		return binary.BigEndian.AppendUint16([]byte{major<<5 | 25}, uint16(n)) //nolint:gosec // test sizes are small
	}
}

func cborInt(v int64) []byte {
	if v >= 0 {
		return cborHead(0, uint64(v))
	}
	return cborHead(1, uint64(-1-v))
}
func cborBytes(b []byte) []byte { return append(cborHead(2, uint64(len(b))), b...) }
func cborText(s string) []byte  { return append(cborHead(3, uint64(len(s))), s...) }
func cborMap(pairs ...[]byte) []byte {
	out := cborHead(5, uint64(len(pairs)/2))
	for _, p := range pairs {
		out = append(out, p...)
	}
	return out
}

// credential is the browser's registration JSON for challenge, made for
// rpID and origin.
func (a *softPasskey) credential(t *testing.T, challenge, rpID, origin string) schema.PasskeyRegistrationV1 {
	t.Helper()
	pt, err := a.key.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	cose := cborMap(cborInt(1), cborInt(2), cborInt(3), cborInt(-7), cborInt(-1), cborInt(1),
		cborInt(-2), cborBytes(pt[1:33]), cborInt(-3), cborBytes(pt[33:]))
	h := sha256.Sum256([]byte(rpID))
	ad := append([]byte{}, h[:]...)
	ad = append(ad, 0x01|0x04|0x40) // UP, UV, AT
	ad = binary.BigEndian.AppendUint32(ad, 0)
	ad = append(ad, make([]byte, 16)...)
	ad = binary.BigEndian.AppendUint16(ad, uint16(len(a.credID))) //nolint:gosec // 32
	ad = append(ad, a.credID...)
	ad = append(ad, cose...)
	att := cborMap(cborText("fmt"), cborText("none"), cborText("attStmt"), cborMap(), cborText("authData"), cborBytes(ad))
	cd := fmt.Sprintf(`{"type":"webauthn.create","challenge":%q,"origin":%q,"crossOrigin":false}`, challenge, origin)
	id := base64.RawURLEncoding.EncodeToString(a.credID)
	return schema.PasskeyRegistrationV1{
		ID: id, RawID: id, Type: schema.PasskeyCredentialTypePublicKey,
		Response: schema.PasskeyAttestationResponseV1{
			ClientDataJSON:    base64.RawURLEncoding.EncodeToString([]byte(cd)),
			AttestationObject: base64.RawURLEncoding.EncodeToString(att),
			Transports:        []string{"internal"},
		},
	}
}

const (
	passkeyTestRPID   = "chat.example.org"
	passkeyTestOrigin = "https://chat.example.org" //nolint:gosec // G101: an origin, not a credential
)

func newPasskeyFixture(t *testing.T) *recoveryFixture {
	t.Helper()
	f := &recoveryFixture{loginFixture: newLoginFixture(t, Config{Passkeys: PasskeySettings{RPID: passkeyTestRPID, Origin: passkeyTestOrigin}})}
	var err error
	if f.wren, err = f.srv.store.CreatePrincipal(context.Background(), store.PrincipalHuman, "wren"); err != nil {
		t.Fatal(err)
	}
	return f
}

// beginRegistration begins a registration on token and returns the
// ceremony and the creation options.
func beginRegistration(t *testing.T, f *recoveryFixture, token string) schema.BeginPasskeyResponseV1 {
	t.Helper()
	rec := f.send(t, "POST", "/v1/passkeys/register/begin", token, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("begin = %d %s", rec.Code, rec.Body)
	}
	return decodeBody[schema.BeginPasskeyResponseV1](t, rec)
}

func finishRegistration(t *testing.T, f *recoveryFixture, token string, begun schema.BeginPasskeyResponseV1, a *softPasskey, label string) (int, string) {
	t.Helper()
	req := schema.FinishPasskeyRegistrationRequestV1{Ceremony: begun.Ceremony, Label: label,
		Credential: a.credential(t, begun.CreationOptions.Challenge, passkeyTestRPID, passkeyTestOrigin)}
	rec := f.send(t, "POST", "/v1/passkeys/register/finish", token, inviteJSON(t, req), "")
	return rec.Code, rec.Body.String()
}

// The registration and management routes end to end, with a software
// authenticator (issue #3084).
func TestPasskeyRoutesEndToEnd(t *testing.T) {
	f := newPasskeyFixture(t)
	f.setPassword(t, f.wren.ID, wrenPassword)
	_, tok := f.signIn(t, "wren", wrenPassword)

	// No proof yet: a fresh password sign-in makes none.
	if rec := f.send(t, "POST", "/v1/passkeys/register/begin", tok, "", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("begin with no proof = %d %s, want 403", rec.Code, rec.Body)
	}
	if rec := f.reauth(t, tok, wrenPassword); rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
		t.Fatalf("reauth = %d %s", rec.Code, rec.Body)
	}
	begun := beginRegistration(t, f, tok)
	opts := begun.CreationOptions
	if opts == nil || opts.RP.ID != passkeyTestRPID || len(opts.ExcludeCredentials) != 0 || opts.Attestation != schema.PasskeyAttestationNone {
		t.Fatalf("options = %+v", opts)
	}
	a := newSoftPasskey(t)
	code, body := finishRegistration(t, f, tok, begun, a, "Laptop")
	if code != http.StatusCreated {
		t.Fatalf("finish = %d %s", code, body)
	}
	// A ceremony is spent once.
	if code, _ := finishRegistration(t, f, tok, begun, newSoftPasskey(t), "Again"); code != http.StatusUnauthorized {
		t.Errorf("a replayed ceremony = %d, want 401", code)
	}
	// The same credential again, on a new ceremony, is passkey_invalid.
	again := beginRegistration(t, f, tok)
	if len(again.CreationOptions.ExcludeCredentials) != 1 {
		t.Errorf("excludeCredentials = %+v, want the passkey", again.CreationOptions.ExcludeCredentials)
	}
	if code, body := finishRegistration(t, f, tok, again, a, "Laptop"); code != http.StatusUnauthorized || !strings.Contains(body, schema.ErrorCodePasskeyInvalid) {
		t.Errorf("a duplicate credential = %d %s, want 401 passkey_invalid", code, body)
	}
	// A ceremony another sign-in began is refused, even the same person's.
	_, other := f.signIn(t, "wren", wrenPassword)
	f.reauth(t, other, wrenPassword)
	theirs := beginRegistration(t, f, other)
	if code, _ := finishRegistration(t, f, tok, theirs, newSoftPasskey(t), "Stolen"); code != http.StatusUnauthorized {
		t.Errorf("another sign-in's ceremony = %d, want 401", code)
	}

	list := decodeBody[schema.ListPasskeysResponseV1](t, f.send(t, "GET", "/v1/passkeys/mine", tok, "", ""))
	if len(list.Passkeys) != 1 || list.Passkeys[0].Label != "Laptop" || !list.Passkeys[0].Usable {
		t.Fatalf("mine = %+v", list)
	}
	id := list.Passkeys[0].ID
	if rec := f.send(t, "PUT", fmt.Sprintf("/v1/passkeys/mine/%d", id), tok, `{"label":"Work laptop"}`, ""); rec.Code != http.StatusNoContent {
		t.Errorf("rename = %d %s", rec.Code, rec.Body)
	}
	// Another person cannot rename or remove it through the own routes.
	if rec := f.send(t, "PUT", fmt.Sprintf("/v1/passkeys/mine/%d", id), f.aliceTok, `{"label":"x"}`, ""); rec.Code != http.StatusNotFound {
		t.Errorf("another's rename = %d, want 404", rec.Code)
	}
	if rec := f.send(t, "DELETE", fmt.Sprintf("/v1/passkeys/mine/%d", id), tok, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("remove = %d %s", rec.Code, rec.Body)
	} else if got := decodeBody[schema.PasskeysRemovedV1](t, rec); len(got.Removed) != 1 || got.Removed[0] != id {
		t.Errorf("removed %+v", got)
	}
	if list := decodeBody[schema.ListPasskeysResponseV1](t, f.send(t, "GET", "/v1/passkeys/mine", tok, "", "")); len(list.Passkeys) != 0 {
		t.Errorf("after removal = %+v", list)
	}
}

// The holder's own sign-out everywhere reports the passkeys it removed and
// keeps those named; a password change does the same.
func TestPasskeySignOutAndChangeRoutes(t *testing.T) {
	f := newPasskeyFixture(t)
	f.setPassword(t, f.wren.ID, wrenPassword)
	_, tok := f.signIn(t, "wren", wrenPassword)
	f.reauth(t, tok, wrenPassword)
	register := func(tok string) int64 {
		begun := beginRegistration(t, f, tok)
		code, body := finishRegistration(t, f, tok, begun, newSoftPasskey(t), "Key")
		if code != http.StatusCreated {
			t.Fatalf("finish = %d %s", code, body)
		}
		var k schema.PasskeyV1
		if err := json.Unmarshal([]byte(body), &k); err != nil {
			t.Fatal(err)
		}
		return k.ID
	}
	a, b := register(tok), register(tok)

	rec := f.send(t, "PUT", "/v1/password/mine", tok, inviteJSON(t, schema.ChangePasswordRequestV1{
		Current: wrenPassword, Password: newAlicePassword, KeepPasskeys: []int64{b}}), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("change = %d %s", rec.Code, rec.Body)
	}
	changed := decodeBody[schema.PasswordUpdatedResponseV1](t, rec)
	if changed.PasskeysRemoved == nil || len(changed.PasskeysRemoved.Removed) != 1 || changed.PasskeysRemoved.Removed[0] != a {
		t.Errorf("change removed %+v, want [%d]", changed.PasskeysRemoved, a)
	}
	tok = changed.Token

	rec = f.send(t, "POST", fmt.Sprintf("/v1/principals/%d/credentials/revoke-all", f.wren.ID), tok, `{"keep_passkeys":[]}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke-all = %d %s", rec.Code, rec.Body)
	}
	out := decodeBody[schema.RevokeAllCredentialsResponseV1](t, rec)
	if out.PasskeysRemoved == nil || len(out.PasskeysRemoved.Removed) != 1 || out.PasskeysRemoved.Removed[0] != b {
		t.Errorf("sign-out removed %+v, want [%d]", out.PasskeysRemoved, b)
	}
}

func TestPasskeysOffAndWellKnown(t *testing.T) {
	off := newRecoveryFixture(t)
	on := newPasskeyFixture(t)
	for _, tt := range []struct {
		name string
		f    *recoveryFixture
		on   bool
	}{{"off", off, false}, {"on", on, true}} {
		t.Run(tt.name, func(t *testing.T) {
			rec := tt.f.send(t, "GET", "/.well-known/webauthn", "", "", "")
			if rec.Code != http.StatusNotFound {
				t.Errorf("/.well-known/webauthn = %d, want 404", rec.Code)
			}
			if !tt.on {
				rec := tt.f.send(t, "POST", "/v1/passkeys/register/begin", tt.f.aliceTok, "", "")
				assertErrorBody(t, rec, http.StatusServiceUnavailable, schema.ErrorCodePasskeysUnavailable)
			}
			join := decodeBody[schema.JoinInfoV1](t, tt.f.send(t, "GET", "/v1/join", "", "", ""))
			if join.Passkeys != tt.on {
				t.Errorf("join passkeys = %t, want %t", join.Passkeys, tt.on)
			}
			health := decodeBody[schema.Health](t, tt.f.send(t, "GET", "/healthz", "", "", ""))
			if health.Passkeys != tt.on {
				t.Errorf("health passkeys = %t, want %t", health.Passkeys, tt.on)
			}
		})
	}
}

// An owner reads and removes a member's passkey on a standing proof, and a
// revoke-all on another principal leaves passkeys alone whatever its body
// says (T2).
func TestPasskeyAdministratorRoutes(t *testing.T) {
	f := newPasskeyFixture(t)
	f.setPassword(t, f.wren.ID, wrenPassword)
	_, tok := f.signIn(t, "wren", wrenPassword)
	f.reauth(t, tok, wrenPassword)
	begun := beginRegistration(t, f, tok)
	code, body := finishRegistration(t, f, tok, begun, newSoftPasskey(t), "Key")
	if code != http.StatusCreated {
		t.Fatalf("finish = %d %s", code, body)
	}
	var k schema.PasskeyV1
	if err := json.Unmarshal([]byte(body), &k); err != nil {
		t.Fatal(err)
	}
	listPath := fmt.Sprintf("/v1/principals/%d/passkeys", f.wren.ID)
	// The store asks a standing proof of the administrator's credential,
	// which root's script credential does not hold.
	if rec := f.send(t, "GET", listPath, f.rootTok, "", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("list with no proof = %d %s, want 403", rec.Code, rec.Body)
	}
	_, rootCred, err := f.srv.store.ResolveRequestCredential(context.Background(), f.rootTok)
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, "UPDATE credentials SET recent_auth_until = ? WHERE id = ?", time.Now().Add(5*time.Minute).UnixMilli(), rootCred.ID)
	list := decodeBody[schema.ListPasskeysResponseV1](t, f.send(t, "GET", listPath, f.rootTok, "", ""))
	if len(list.Passkeys) != 1 || list.Passkeys[0].ID != k.ID {
		t.Fatalf("listed %+v", list)
	}
	// A member is refused at the route; alice is a member.
	if rec := f.send(t, "GET", listPath, f.aliceTok, "", ""); rec.Code != http.StatusForbidden {
		t.Errorf("a member's list = %d, want 403", rec.Code)
	}
	rec := f.send(t, "POST", fmt.Sprintf("/v1/principals/%d/credentials/revoke-all", f.wren.ID), f.rootTok, `{"keep_passkeys":[]}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke-all on another = %d %s", rec.Code, rec.Body)
	}
	if out := decodeBody[schema.RevokeAllCredentialsResponseV1](t, rec); out.PasskeysRemoved != nil {
		t.Errorf("revoke-all on another reported %+v", out.PasskeysRemoved)
	}
	if list := decodeBody[schema.ListPasskeysResponseV1](t, f.send(t, "GET", listPath, f.rootTok, "", "")); len(list.Passkeys) != 1 {
		t.Fatalf("revoke-all on another removed passkeys: %+v", list)
	}
	rec = f.send(t, "DELETE", fmt.Sprintf("/v1/passkeys/%d", k.ID), f.rootTok, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("remove another's = %d %s", rec.Code, rec.Body)
	}
	if rec := f.send(t, "DELETE", fmt.Sprintf("/v1/passkeys/%d", k.ID), f.rootTok, "", ""); rec.Code != http.StatusNotFound {
		t.Errorf("removing it again = %d, want 404", rec.Code)
	}
	notices, err := f.srv.store.ListAccountNotices(context.Background(), f.wren.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(notices) == 0 || notices[0].Kind != schema.AccountNoticeKindPasskeyRemoved || notices[0].ByName != f.root.Name {
		t.Errorf("notices %+v, want passkey_removed by %s", notices, f.root.Name)
	}
}

// Passkeys are for people (ADR-025 decision 7): over HTTPS with passkeys
// on, an agent is refused human_required by every route on the caller's own
// passkeys, as the route table declares (agentsRefusedByHandler; these
// routes are golden-blind, so this pins the declaration), and the routes on
// another's passkeys are refused by their class.
func TestPasskeyRoutesRefuseAgents(t *testing.T) {
	f := newPasskeyFixture(t)
	for _, tt := range []struct {
		method, path, body string
		token              string
		code               string
	}{
		{"POST", "/v1/passkeys/register/begin", "", f.botTok, schema.ErrorCodeHumanRequired},
		{"POST", "/v1/passkeys/register/finish", `{}`, f.botTok, schema.ErrorCodeHumanRequired},
		{"GET", "/v1/passkeys/mine", "", f.botTok, schema.ErrorCodeHumanRequired},
		{"PUT", "/v1/passkeys/mine/1", `{"label":"x"}`, f.botTok, schema.ErrorCodeHumanRequired},
		{"DELETE", "/v1/passkeys/mine/1", "", f.botTok, schema.ErrorCodeHumanRequired},
		{"GET", "/v1/principals/1/passkeys", "", f.botTok, "forbidden"},
		{"DELETE", "/v1/passkeys/1", "", f.botTok, "forbidden"},
		{"GET", "/v1/principals/1/passkeys", "", f.aliceTok, "forbidden"},
	} {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			rec := f.send(t, tt.method, tt.path, tt.token, tt.body, "")
			assertErrorBody(t, rec, http.StatusForbidden, tt.code)
		})
	}
}
