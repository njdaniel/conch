package updateschema

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"strconv"
	"unicode/utf8"
)

// UpdateMaxSafeInteger is the largest integer the signed update documents
// carry: 2^53−1, the largest a JavaScript number holds exactly. The desktop
// verifier parses these documents with JSON.parse, so a larger integer would
// mean one thing to Go and another to the app (ADR-022 Decision 4).
const UpdateMaxSafeInteger = 1<<53 - 1

// updateStrictMaxDepth bounds nesting; the deepest update shape has three
// levels (document, list, entry).
const updateStrictMaxDepth = 8

var updateIntegerLiteral = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)

// decodeStrictUpdateJSON decodes one of the update documents (the feed, its
// signature list, the trusted key list, the release manifest) into out, a
// pointer to its struct.
//
// It deliberately breaks pkg/schema's usual rule that decoding tolerates
// unknown fields (ADR-022 Decision 4, design §3.2 "Strict parsing"). These
// documents decide what an installed app trusts, and the app and the Go tools
// must read the same bytes the same way, so anything the type does not say
// exactly is refused rather than ignored:
//
//   - an empty document, or one over maxBytes, before any parsing;
//   - bytes that are not UTF-8;
//   - anything but exactly one JSON object;
//   - a duplicated object key at any level (Go would keep the last one,
//     JavaScript too, but a reviewer reading the file might see the first);
//   - a number that is not a plain integer literal, or whose magnitude is
//     above UpdateMaxSafeInteger;
//   - a key the type does not declare, a key in another letter case (Go's
//     decoder would match it), a missing required key, a null, or a value of
//     the wrong type.
//
// The last group is found by re-encoding the decoded struct and comparing it,
// as a JSON value, with what was read: any difference is a field Go did not
// take exactly as written.
func decodeStrictUpdateJSON(data []byte, maxBytes int, what string, out any) error {
	if len(data) == 0 || len(data) > maxBytes {
		return fmt.Errorf("%s is empty or larger than %d bytes", what, maxBytes)
	}
	if !utf8.Valid(data) {
		return fmt.Errorf("%s is not UTF-8", what)
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	read, err := readStrictUpdateJSON(d, 0, what)
	if err != nil {
		return err
	}
	if _, ok := read.(map[string]any); !ok {
		return fmt.Errorf("%s must be a JSON object", what)
	}
	if _, err := d.Token(); err != io.EOF {
		return fmt.Errorf("%s must be a single JSON object", what)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	canonical, err := json.Marshal(out)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	typed := json.NewDecoder(bytes.NewReader(canonical))
	typed.UseNumber()
	var want any
	if err := typed.Decode(&want); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if !reflect.DeepEqual(read, want) {
		return fmt.Errorf("%s has unknown, missing, null or mistyped fields", what)
	}
	return nil
}

// readStrictUpdateJSON reads one JSON value token by token, before Go's
// case-insensitive struct decoder sees it, refusing duplicate keys and
// numbers outside the safe integers.
func readStrictUpdateJSON(d *json.Decoder, depth int, what string) (any, error) {
	if depth > updateStrictMaxDepth {
		return nil, fmt.Errorf("%s is nested too deeply", what)
	}
	token, err := d.Token()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	switch token := token.(type) {
	case json.Delim:
		switch token {
		case '{':
			object := make(map[string]any)
			for d.More() {
				key, err := d.Token()
				if err != nil {
					return nil, fmt.Errorf("%s: %w", what, err)
				}
				name, ok := key.(string)
				if !ok {
					return nil, fmt.Errorf("%s has an invalid object key", what)
				}
				if _, exists := object[name]; exists {
					return nil, fmt.Errorf("%s has the key %q twice", what, name)
				}
				if object[name], err = readStrictUpdateJSON(d, depth+1, what); err != nil {
					return nil, err
				}
			}
			if _, err := d.Token(); err != nil {
				return nil, fmt.Errorf("%s: %w", what, err)
			}
			return object, nil
		case '[':
			array := []any{}
			for d.More() {
				item, err := readStrictUpdateJSON(d, depth+1, what)
				if err != nil {
					return nil, err
				}
				array = append(array, item)
			}
			if _, err := d.Token(); err != nil {
				return nil, fmt.Errorf("%s: %w", what, err)
			}
			return array, nil
		}
		return nil, fmt.Errorf("%s: unexpected %v", what, token)
	case json.Number:
		if !safeUpdateInteger(string(token)) {
			return nil, fmt.Errorf("%s has a number that is not an integer from -(2^53-1) to 2^53-1", what)
		}
		return token, nil
	default:
		return token, nil
	}
}

func safeUpdateInteger(literal string) bool {
	if !updateIntegerLiteral.MatchString(literal) {
		return false
	}
	n, err := strconv.ParseInt(literal, 10, 64)
	return err == nil && n >= -UpdateMaxSafeInteger && n <= UpdateMaxSafeInteger
}
