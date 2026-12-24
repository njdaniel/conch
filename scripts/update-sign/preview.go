package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/njdaniel/conch/pkg/updateschema"
)

const previewMaxDiffs = 20

// previewReport compares update-prepare's preview feeds with update-sign's
// own and returns what differs, for the confirmation screen. The preview is
// never signed and never changes what is: a difference is only reported.
// A preview path that is a symlink or not a regular file is refused, like
// every other input; a missing one is reported.
func previewReport(root string, priv *privateDir, channel updateschema.UpdateChannel, plans []plan) ([]string, error) {
	var lines []string
	feedDir := []string{previewDir, "v1", "desktop", string(channel)}
	if _, err := os.Lstat(filepath.Join(root, previewDir)); errors.Is(err, fs.ErrNotExist) {
		return []string{"preview: none in the bundle"}, nil
	}
	ours := map[string]bool{}
	for _, pl := range plans {
		name := string(pl.platform) + ".json"
		ours[name] = true
		data, err := priv.copyIn(root, append(slices.Clone(feedDir), name), "preview-"+name, updateschema.UpdateFeedMaxBytes)
		if errors.Is(err, fs.ErrNotExist) {
			lines = append(lines, fmt.Sprintf("preview %s: missing", pl.platform))
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("preview: %w", err)
		}
		if bytes.Equal(data, pl.bytes) {
			lines = append(lines, fmt.Sprintf("preview %s: identical to what will be signed", pl.platform))
			continue
		}
		lines = append(lines, fmt.Sprintf("preview %s: DIFFERS from what will be signed (the preview is not signed):", pl.platform))
		var theirs, mine any
		if err := json.Unmarshal(data, &theirs); err != nil {
			lines = append(lines, "  the preview is not JSON")
			continue
		}
		if err := json.Unmarshal(pl.bytes, &mine); err != nil {
			return nil, err
		}
		diffs := jsonDiff("", theirs, mine, nil)
		if len(diffs) == 0 {
			diffs = []string{"formatting only"}
		}
		if len(diffs) > previewMaxDiffs {
			diffs = append(diffs[:previewMaxDiffs], fmt.Sprintf("… and %d more", len(diffs)-previewMaxDiffs))
		}
		for _, d := range diffs {
			lines = append(lines, "  "+d)
		}
	}
	dir := filepath.Join(append([]string{root}, feedDir...)...)
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if !ours[e.Name()] {
				lines = append(lines, fmt.Sprintf("preview: %s is not signed by this run", safeText(e.Name())))
			}
		}
	}
	return lines, nil
}

// jsonDiff lists the paths at which a (the preview) and b (the signed feed)
// differ. Keys and values pass through safeText, so a preview cannot put
// control characters on Nick's terminal.
func jsonDiff(path string, a, b any, out []string) []string {
	am, aok := a.(map[string]any)
	bm, bok := b.(map[string]any)
	if aok && bok {
		keys := map[string]bool{}
		for k := range am {
			keys[k] = true
		}
		for k := range bm {
			keys[k] = true
		}
		for _, k := range sortedKeys(keys) {
			out = jsonDiff(path+"."+safeText(k), am[k], bm[k], out)
		}
		return out
	}
	as, aok := a.([]any)
	bs, bok := b.([]any)
	if aok && bok {
		for i := range max(len(as), len(bs)) {
			var x, y any
			if i < len(as) {
				x = as[i]
			}
			if i < len(bs) {
				y = bs[i]
			}
			out = jsonDiff(fmt.Sprintf("%s[%d]", path, i), x, y, out)
		}
		return out
	}
	if jsonText(a) == jsonText(b) {
		return out
	}
	if path == "" {
		path = "(document)"
	}
	return append(out, fmt.Sprintf("%s: preview %s, signed %s", strings.TrimPrefix(path, "."), jsonText(a), jsonText(b)))
}

func jsonText(v any) string {
	if v == nil {
		return "(absent)"
	}
	data, err := json.Marshal(v)
	if err != nil {
		return "(unprintable)"
	}
	s := safeText(string(data))
	if len(s) > 100 {
		s = s[:100] + "…"
	}
	return s
}

// safeText returns s as is when it is printable ASCII, and quoted in ASCII
// otherwise, so bundle-supplied text cannot put control characters or
// look-alike Unicode on Nick's terminal.
func safeText(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return strconv.QuoteToASCII(s)
		}
	}
	return s
}
