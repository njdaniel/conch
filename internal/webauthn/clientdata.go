package webauthn

import (
	"bytes"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"io"
	"strings"
	"unicode/utf8"
)

// The client data checks (WebAuthn L3 §7.1 steps 5 to 9, §7.2 steps 8 to
// 13; design §8.1 and the PK1 test list). clientDataJSON is read as the
// browser sent it, strictly: valid UTF-8, one JSON object and nothing after
// it, no repeated key, and no key that differs from a known one only in
// case (encoding/json would match those case-insensitively, so it is not
// used to fill a struct). Keys this package does not know are skipped, as
// L3 asks: Chrome adds one to discourage template matching.
//
// The hash is the caller's: SHA-256 over these same received bytes, never
// a re-serialisation.

const (
	clientDataCreate = "webauthn.create"
	clientDataGet    = "webauthn.get"

	maxJSONDepth = 4 // nesting inside a skipped value
)

// clientDataKeys are the members read; a key equal to one of these under
// case folding but not byte for byte is refused.
var clientDataKeys = []string{"type", "challenge", "origin", "crossOrigin", "topOrigin", "tokenBinding"}

// wrongType is the check that refuses a member of the wrong JSON type.
var wrongType = map[string]check{
	"type":        checkClientDataType,
	"challenge":   checkChallenge,
	"origin":      checkOrigin,
	"crossOrigin": checkCrossOrigin,
}

type clientData struct {
	typ, challenge, origin  string
	hasType, hasChallenge   bool
	hasOrigin, crossOrigin  bool
	hasTopOrigin            bool
	tokenBindingPresentFlag bool // tokenBinding.status was "present"
}

// checkClientData verifies raw against the ceremony: its type, the
// challenge issued, the configured origin byte for byte, crossOrigin false
// or absent, no topOrigin, and no token binding in use.
func checkClientData(raw []byte, wantType string, challenge []byte, origin string) error {
	cd, err := parseClientData(raw)
	if err != nil {
		return err
	}
	if !cd.hasType || cd.typ != wantType {
		return refuse(checkClientDataType)
	}
	if !cd.hasChallenge || !challengeMatches(cd.challenge, challenge) {
		return refuse(checkChallenge)
	}
	if !cd.hasOrigin || cd.origin != origin {
		return refuse(checkOrigin)
	}
	if cd.crossOrigin {
		return refuse(checkCrossOrigin)
	}
	if cd.hasTopOrigin {
		return refuse(checkTopOrigin)
	}
	if cd.tokenBindingPresentFlag {
		return refuse(checkTokenBinding)
	}
	return nil
}

// challengeMatches decodes got as unpadded base64url, and nothing else,
// and compares it with want in constant time.
func challengeMatches(got string, want []byte) bool {
	for i := 0; i < len(got); i++ {
		c := got[i]
		ok := c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_'
		if !ok {
			return false // padding, the standard alphabet, and the line breaks Go's decoder would skip
		}
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(got)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(b, want) == 1
}

func parseClientData(raw []byte) (clientData, error) {
	var cd clientData
	bad := refuse(checkClientDataJSON)
	if len(raw) > maxInput {
		return cd, refuse(checkInputSize)
	}
	if !utf8.Valid(raw) || len(raw) == 0 || raw[0] != '{' {
		return cd, bad
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return cd, bad
	}
	seen := make(map[string]bool)
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return cd, bad
		}
		key, ok := tok.(string)
		if !ok || seen[key] {
			return cd, bad
		}
		seen[key] = true
		switch key {
		case "type", "challenge", "origin", "crossOrigin":
			// A syntax error is the JSON's refusal; a value of the wrong
			// type is the member's.
			tok, err := dec.Token()
			if err != nil {
				return cd, bad
			}
			var ok bool
			switch key {
			case "type":
				cd.typ, ok = tok.(string)
				cd.hasType = ok
			case "challenge":
				cd.challenge, ok = tok.(string)
				cd.hasChallenge = ok
			case "origin":
				cd.origin, ok = tok.(string)
				cd.hasOrigin = ok
			default:
				cd.crossOrigin, ok = tok.(bool)
			}
			if !ok {
				return cd, refuse(wrongType[key])
			}
		case "topOrigin":
			// Present at all, whatever its value, is a refusal; the value
			// is still read so the decoder stays in step.
			cd.hasTopOrigin = true
			if err := skipValue(dec, 1); err != nil {
				return cd, bad
			}
		case "tokenBinding":
			present, err := readTokenBinding(dec)
			if err != nil {
				return cd, err
			}
			cd.tokenBindingPresentFlag = present
		default:
			for _, known := range clientDataKeys {
				if strings.EqualFold(key, known) {
					return cd, bad
				}
			}
			if err := skipValue(dec, 1); err != nil {
				return cd, bad
			}
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return cd, bad
	}
	// Nothing after the object, not even white space.
	if dec.InputOffset() != int64(len(raw)) {
		return cd, bad
	}
	return cd, nil
}

func readString(dec *json.Decoder) (string, bool) {
	tok, err := dec.Token()
	if err != nil {
		return "", false
	}
	s, ok := tok.(string)
	return s, ok
}

// readTokenBinding reads the legacy tokenBinding member: an object with a
// status of "present", "supported" or "not-supported" and an optional id.
// Conch never negotiates token binding, so "present" cannot match the
// connection and is refused by the caller.
func readTokenBinding(dec *json.Decoder) (present bool, err error) {
	bad := refuse(checkTokenBinding)
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false, bad
	}
	var status string
	var hasStatus, hasID bool
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return false, bad
		}
		switch tok {
		case "status":
			if hasStatus {
				return false, bad
			}
			status, hasStatus = readString(dec)
			if !hasStatus {
				return false, bad
			}
		case "id":
			if hasID {
				return false, bad
			}
			if _, hasID = readString(dec); !hasID {
				return false, bad
			}
		default:
			return false, bad
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return false, bad
	}
	switch status {
	case "present":
		return true, nil
	case "supported", "not-supported":
		return false, nil
	}
	return false, bad
}

// skipValue reads one JSON value of any kind, refusing nesting deeper than
// maxJSONDepth.
func skipValue(dec *json.Decoder, depth int) error {
	if depth > maxJSONDepth {
		return io.ErrUnexpectedEOF
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil // a string, number, bool or null
	}
	switch delim {
	case '{':
		seen := make(map[string]bool)
		for dec.More() {
			tok, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := tok.(string)
			if !ok || seen[key] {
				return io.ErrUnexpectedEOF
			}
			seen[key] = true
			if err := skipValue(dec, depth+1); err != nil {
				return err
			}
		}
	case '[':
		for dec.More() {
			if err := skipValue(dec, depth+1); err != nil {
				return err
			}
		}
	default:
		return io.ErrUnexpectedEOF
	}
	_, err = dec.Token() // the closing delimiter; Token checks it matches
	return err
}
