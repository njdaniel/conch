package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/njdaniel/conch/e2e/internal/lkit"
)

// Where a marker was found, for the message of a failure: which piece of
// whose text, in which JSON field, and that field's value, so that a leak can
// be told from a chance match by reading the output (issue #3695). A value
// that is a secret, or holds one, is never shown.

// place is one value of a scanned body, and where it is.
type place struct{ field, value string }

const (
	placesShown = 3   // how many places a message names
	valueShown  = 120 // how much of a value it shows, in bytes
)

// secretField matches a field whose value is not shown, whatever it holds:
// not every secret a server answers with is registered with the harness, or
// has a form that redaction knows.
var secretField = regexp.MustCompile(`(?i)(token|secret|password|ticket|otpauth|jwt|grant|cookie|authorization|codes?(\[\d+\])*$|keys?(\[\d+\])*$)`)

// placesIn are the values of body: of a JSON document its strings, numbers
// and keys, in a fixed order, of headers (one a line) each header's, and of
// anything else the whole of it.
func placesIn(body []byte, asJSON bool) []place {
	if !asJSON {
		var out []place
		for line := range strings.Lines(string(body)) {
			name, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), ": ")
			out = append(out, place{"the header " + name, value}, place{"the name of a header", name})
		}
		return out
	}
	var doc any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if dec.Decode(&doc) != nil {
		return nil
	}
	var out []place
	var visit func(v any, field string)
	visit = func(v any, field string) {
		switch t := v.(type) {
		case map[string]any:
			for _, k := range slices.Sorted(maps.Keys(t)) {
				at := strings.TrimPrefix(field+"."+k, ".")
				out = append(out, place{"the name of the field " + at, k})
				visit(t[k], at)
			}
		case []any:
			for i, child := range t {
				visit(child, fmt.Sprintf("%s[%d]", field, i))
			}
		case string:
			out = append(out, place{field, t})
		case json.Number:
			out = append(out, place{field, t.String()})
		}
	}
	visit(doc, "")
	return out
}

// where says where the pieces are in body: the longest stretch of each value
// that is made of them, the value's field and the value. body holds at least
// one of them; the scan has seen it.
func (m *markers) where(body []byte, asJSON bool, pieces []string) string {
	var found []string
	for _, p := range placesIn(body, asJSON) {
		if s := longest(p.value, pieces); s != "" {
			found = append(found, m.describe(p, s))
		}
	}
	if len(found) == 0 {
		// Not JSON, or not in one value of it as decoded.
		p := place{"the body", string(body)}
		found = append(found, m.describe(p, longest(p.value, pieces)))
	}
	if more := len(found) - placesShown; more > 0 {
		found = append(found[:placesShown], fmt.Sprintf("%d more", more))
	}
	return strings.Join(found, ", and ")
}

// fieldOf is the first field of body that holds value, a secret, which the
// message therefore only names.
func fieldOf(body []byte, asJSON bool, value string) string {
	for _, p := range placesIn(body, asJSON) {
		if strings.Contains(p.value, value) {
			return p.field
		}
	}
	return "the body"
}

// longest is the longest stretch of value that is made of pieces, overlapping
// ones taken together: of a whole name, the name.
func longest(value string, pieces []string) string {
	in := make([]bool, len(value))
	for _, p := range pieces {
		for from := 0; p != ""; {
			i := strings.Index(value[from:], p)
			if i < 0 {
				break
			}
			for j := range len(p) {
				in[from+i+j] = true
			}
			from += i + 1
		}
	}
	best, start := "", 0
	for i := 0; i <= len(value); i++ {
		if i < len(value) && in[i] {
			continue
		}
		if i-start > len(best) {
			best = value[start:i]
		}
		start = i + 1
	}
	return best
}

// describe is one place of a message. Secrets are taken out of the value
// before it is cut, so that no part of one is left; where the piece itself is
// in a secret, neither is shown.
func (m *markers) describe(p place, piece string) string {
	value := m.safe(p.value)
	if secretField.MatchString(p.field) || !strings.Contains(value, piece) {
		return "in " + p.field + ", in a secret that is not shown"
	}
	if i := strings.Index(value, piece); len(value) > valueShown {
		from := max(0, min(i-(valueShown-len(piece))/2, len(value)-valueShown))
		to := min(len(value), max(from+valueShown, i+len(piece)))
		cut := strings.ToValidUTF8(value[from:to], "")
		if from > 0 {
			cut = "…" + cut
		}
		if to < len(value) {
			cut += "…"
		}
		value = cut
	}
	return fmt.Sprintf("%q in %s, which is %q", piece, p.field, value)
}

// safe takes every secret out of s: those the harness and this register know,
// and anything with the form of one. m.mu is held.
func (m *markers) safe(s string) string {
	s = m.redact(s)
	for _, mk := range m.secrets {
		s = strings.ReplaceAll(s, mk.value, "["+mk.what+" redacted]")
	}
	for _, p := range logSecretPatterns {
		s = p.pattern.ReplaceAllLiteralString(s, "["+p.label+" redacted]")
	}
	return lkit.JWT.ReplaceAllString(s, "[jwt redacted]")
}
