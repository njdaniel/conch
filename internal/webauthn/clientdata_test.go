package webauthn

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"testing"
)

// testChallenge encodes with both '-' and '_' in base64url, so the
// standard alphabet's '+' and '/' differ from it.
var testChallenge = bytes.Repeat([]byte{0xfb, 0xff, 0xbf}, 11)[:32]

func cdJSON(typ, challenge, origin, extra string) []byte {
	return fmt.Appendf(nil, `{"type":%q,"challenge":%q,"origin":%q%s}`, typ, challenge, origin, extra)
}

func TestClientData(t *testing.T) {
	ch := b64(testChallenge)
	ok := func(extra string) []byte { return cdJSON(clientDataGet, ch, testOrigin, extra) }
	origin := func(o string) []byte { return cdJSON(clientDataGet, ch, o, "") }
	other := b64(bytes.Repeat([]byte{7}, 32))

	tests := []struct {
		name     string
		raw      []byte
		wantType string // default webauthn.get
		want     check  // "" means accepted
	}{
		{"accepted", ok(""), "", ""},
		{"accepted with crossOrigin false", ok(`,"crossOrigin":false`), "", ""},
		{"accepted with Chrome's extra key", ok(`,"other_keys_can_be_added_here":"do not compare clientDataJSON against a template. See https://goo.gl/yabPex"`), "", ""},
		{"accepted with a nested unknown value", ok(`,"x":{"a":[1,2,{"b":null}]}`), "", ""},
		{"accepted with an escaped origin", []byte(`{"type":"webauthn.get","challenge":"` + ch + `","origin":"https:\/\/chat.conch.example"}`), "", ""},
		{"accepted registration", cdJSON(clientDataCreate, ch, testOrigin, ""), clientDataCreate, ""},
		{"accepted token binding supported", ok(`,"tokenBinding":{"status":"supported"}`), "", ""},

		// type
		{"type create in an assertion", cdJSON(clientDataCreate, ch, testOrigin, ""), "", checkClientDataType},
		{"type get in a registration", cdJSON(clientDataGet, ch, testOrigin, ""), clientDataCreate, checkClientDataType},
		{"type wrong case", cdJSON("WebAuthn.get", ch, testOrigin, ""), "", checkClientDataType},
		{"type with a space", cdJSON("webauthn.get ", ch, testOrigin, ""), "", checkClientDataType},
		{"type payment", cdJSON("payment.get", ch, testOrigin, ""), "", checkClientDataType},
		{"type missing", fmt.Appendf(nil, `{"challenge":%q,"origin":%q}`, ch, testOrigin), "", checkClientDataType},
		{"type not a string", fmt.Appendf(nil, `{"type":1,"challenge":%q,"origin":%q}`, ch, testOrigin), "", checkClientDataType},

		// challenge
		{"challenge of another ceremony", cdJSON(clientDataGet, other, testOrigin, ""), "", checkChallenge},
		{"challenge padded", cdJSON(clientDataGet, base64.URLEncoding.EncodeToString(testChallenge), testOrigin, ""), "", checkChallenge},
		{"challenge standard alphabet", cdJSON(clientDataGet, base64.RawStdEncoding.EncodeToString(testChallenge), testOrigin, ""), "", checkChallenge},
		{"challenge with a line break", []byte(`{"type":"webauthn.get","challenge":"` + ch[:10] + `\n` + ch[10:] + `","origin":"` + testOrigin + `"}`), "", checkChallenge},
		{"challenge with non-zero padding bits", cdJSON(clientDataGet, ch[:len(ch)-1]+"B", testOrigin, ""), "", checkChallenge},
		{"challenge truncated", cdJSON(clientDataGet, ch[:len(ch)-2], testOrigin, ""), "", checkChallenge},
		{"challenge empty", cdJSON(clientDataGet, "", testOrigin, ""), "", checkChallenge},
		{"challenge missing", fmt.Appendf(nil, `{"type":"webauthn.get","origin":%q}`, testOrigin), "", checkChallenge},
		{"challenge not a string", fmt.Appendf(nil, `{"type":"webauthn.get","challenge":[1],"origin":%q}`, testOrigin), "", checkChallenge},

		// origin, byte for byte
		{"origin another port", origin("https://chat.conch.example:8443"), "", checkOrigin},
		{"origin explicit :443", origin("https://chat.conch.example:443"), "", checkOrigin},
		{"origin upper-case host", origin("https://Chat.Conch.Example"), "", checkOrigin},
		{"origin upper-case scheme", origin("HTTPS://chat.conch.example"), "", checkOrigin},
		{"origin trailing dot", origin("https://chat.conch.example."), "", checkOrigin},
		{"origin trailing slash", origin("https://chat.conch.example/"), "", checkOrigin},
		{"origin http", origin("http://chat.conch.example"), "", checkOrigin},
		{"origin child subdomain", origin("https://a.chat.conch.example"), "", checkOrigin},
		{"origin parent domain", origin("https://conch.example"), "", checkOrigin},
		{"origin look-alike suffix", origin("https://chat.conch.example.evil.test"), "", checkOrigin},
		{"origin look-alike prefix", origin("https://evilchat.conch.example"), "", checkOrigin},
		{"origin null", origin("null"), "", checkOrigin},
		{"origin android apk key hash", origin("android:apk-key-hash:aGVsbG8"), "", checkOrigin},
		{"origin with userinfo", origin("https://user@chat.conch.example"), "", checkOrigin},
		{"origin empty", origin(""), "", checkOrigin},
		{"origin missing", fmt.Appendf(nil, `{"type":"webauthn.get","challenge":%q}`, ch), "", checkOrigin},
		{"origin not a string", fmt.Appendf(nil, `{"type":"webauthn.get","challenge":%q,"origin":null}`, ch), "", checkOrigin},

		// crossOrigin, topOrigin, tokenBinding
		{"crossOrigin true", ok(`,"crossOrigin":true`), "", checkCrossOrigin},
		{"crossOrigin a string", ok(`,"crossOrigin":"false"`), "", checkCrossOrigin},
		{"crossOrigin null", ok(`,"crossOrigin":null`), "", checkCrossOrigin},
		{"topOrigin present", ok(`,"topOrigin":"https://chat.conch.example"`), "", checkTopOrigin},
		{"topOrigin with crossOrigin", ok(`,"crossOrigin":true,"topOrigin":"https://evil.test"`), "", checkCrossOrigin},
		{"topOrigin empty", ok(`,"topOrigin":""`), "", checkTopOrigin},
		{"token binding present", ok(`,"tokenBinding":{"status":"present","id":"AAAA"}`), "", checkTokenBinding},
		{"token binding unknown status", ok(`,"tokenBinding":{"status":"maybe"}`), "", checkTokenBinding},
		{"token binding no status", ok(`,"tokenBinding":{}`), "", checkTokenBinding},
		{"token binding a string", ok(`,"tokenBinding":"present"`), "", checkTokenBinding},

		// strict JSON
		{"duplicate type", ok(`,"type":"webauthn.get"`), "", checkClientDataJSON},
		{"duplicate origin", ok(`,"origin":"https://evil.test"`), "", checkClientDataJSON},
		{"duplicate unknown key", ok(`,"x":1,"x":2`), "", checkClientDataJSON},
		{"wrong-case type key", ok(`,"Type":"webauthn.create"`), "", checkClientDataJSON},
		{"wrong-case origin key", ok(`,"ORIGIN":"https://evil.test"`), "", checkClientDataJSON},
		{"wrong-case crossOrigin key", ok(`,"crossorigin":true`), "", checkClientDataJSON},
		{"invalid UTF-8", ok(",\"x\":\"\xff\""), "", checkClientDataJSON},
		{"overlong UTF-8", ok(",\"x\":\"\xc0\xaf\""), "", checkClientDataJSON},
		{"trailing data", append(ok(""), 'x'), "", checkClientDataJSON},
		{"trailing object", append(ok(""), "{}"...), "", checkClientDataJSON},
		{"trailing space", append(ok(""), ' '), "", checkClientDataJSON},
		{"trailing newline", append(ok(""), '\n'), "", checkClientDataJSON},
		{"leading space", append([]byte(" "), ok("")...), "", checkClientDataJSON},
		{"an array", []byte(`["webauthn.get"]`), "", checkClientDataJSON},
		{"unterminated", ok("")[:40], "", checkClientDataJSON},
		{"empty", []byte{}, "", checkClientDataJSON},
		{"unknown value too deep", ok(`,"x":[[[[[1]]]]]`), "", checkClientDataJSON},
		{"over 16 KiB", ok(`,"x":"` + string(bytes.Repeat([]byte{'a'}, maxInput)) + `"`), "", checkInputSize},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			typ := tt.wantType
			if typ == "" {
				typ = clientDataGet
			}
			err := checkClientData(tt.raw, typ, testChallenge, testOrigin)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("refused by %q", checkOf(err))
				}
				return
			}
			wantCheck(t, err, tt.want)
		})
	}
}

func FuzzClientData(f *testing.F) {
	ch := b64(testChallenge)
	f.Add(cdJSON(clientDataGet, ch, testOrigin, ""))
	f.Add(cdJSON(clientDataGet, ch, testOrigin, `,"crossOrigin":false,"other":{"a":[1]}`))
	f.Add(cdJSON(clientDataGet, ch, testOrigin, `,"tokenBinding":{"status":"supported"}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		err := checkClientData(raw, clientDataGet, testChallenge, testOrigin)
		if err != nil {
			if !isRefusal(err) {
				t.Fatalf("not a refusal: %v", err)
			}
			return
		}
		// Accepted only if it really is this ceremony's client data.
		cd, err := parseClientData(raw)
		if err != nil || cd.typ != clientDataGet || cd.origin != testOrigin || !challengeMatches(cd.challenge, testChallenge) || cd.crossOrigin || cd.hasTopOrigin {
			t.Fatalf("accepted %q", raw)
		}
	})
}
