package cellhost

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/njdaniel/conch/pkg/schema"
)

// denyPermissionsPolicy is the Permissions-Policy every cell answers with
// outside /app/ (internal/server's denyPermissionsPolicy, ADR-015). The
// host's refusal carries it too; a test pins the two equal by asking a cell.
const denyPermissionsPolicy = "camera=(), microphone=(), display-capture=()"

// notFoundBody is the one refusal body (§10.2.5): schema.Error encoded by
// json.Encoder, with its trailing newline, as a cell writes its own errors.
var notFoundBody = encodeNotFound()

func encodeNotFound() []byte {
	var b bytes.Buffer
	// Encoding a struct of two strings cannot fail.
	_ = json.NewEncoder(&b).Encode(schema.Error{Code: "not_found", Message: "not found"})
	return b.Bytes()
}

// cellPrefix is the path prefix of every request a cell can be given.
const cellPrefix = "/c/"

// Handler is the dispatch of §10.2.4. A request whose escaped path is
// /c/<slug>/..., with <slug> an active cell's slug byte for byte, goes to
// that cell's handler with /c/<slug> stripped from its path; every other
// request (an unknown slug, a cell in any other state, /c/<slug> with no
// slash after it, a percent-encoded byte in the slug, any path outside /c/)
// gets the one 404 of notFound. The host reads no header, credential or body,
// and neither sets nor strips Conch-Community.
func (h *Host) Handler() http.Handler {
	return http.HandlerFunc(h.dispatch)
}

func (h *Host) dispatch(w http.ResponseWriter, r *http.Request) {
	slug, rest, ok := splitCellPath(r.URL.EscapedPath())
	if !ok {
		notFound(w)
		return
	}
	// The request is rewritten before the slug is looked up, so an unknown
	// slug and a known cell that is not active do the same work up to the
	// cell's lock: the host is no timing oracle either.
	r2, ok := stripCellPrefix(r, slug, rest)
	if !ok {
		notFound(w)
		return
	}
	c, ok := h.bySlug[slug]
	if !ok {
		notFound(w)
		return
	}
	handler, ok := c.acquire()
	if !ok {
		notFound(w)
		return
	}
	// Released when the cell's handler returns, a panic included (net/http
	// recovers it per request, as in single mode), so a stop's drain sees
	// every request end.
	defer c.release()
	handler.ServeHTTP(w, r2)
}

// splitCellPath splits an escaped path /c/<slug>/<rest> into the slug and
// /<rest>. A slug segment holding a percent-encoded byte is refused: no slug
// has one, so it could only be a way around the byte-for-byte match.
func splitCellPath(escaped string) (slug, rest string, ok bool) {
	tail, found := strings.CutPrefix(escaped, cellPrefix)
	if !found {
		return "", "", false
	}
	i := strings.IndexByte(tail, '/')
	if i <= 0 {
		return "", "", false
	}
	slug = tail[:i]
	if strings.IndexByte(slug, '%') >= 0 {
		return "", "", false
	}
	return slug, tail[i:], true
}

// stripCellPrefix is r with /c/<slug> taken off URL.Path and URL.RawPath,
// so the cell sees /v1/... as a single-mode server does. rest is the escaped
// path after the prefix. It refuses a request whose decoded path does not
// carry the same prefix, which a well-formed URL always does.
func stripCellPrefix(r *http.Request, slug, rest string) (*http.Request, bool) {
	prefix := cellPrefix + slug
	path, found := strings.CutPrefix(r.URL.Path, prefix)
	if !found || !strings.HasPrefix(path, "/") {
		return nil, false
	}
	r2 := new(http.Request)
	*r2 = *r
	u := new(url.URL)
	*u = *r.URL
	u.Path = path
	if u.RawPath != "" {
		u.RawPath = rest
	}
	r2.URL = u
	return r2, true
}

// notFound writes the one refusal: the same status, headers and bytes for
// every request the host does not hand to an active cell.
func notFound(w http.ResponseWriter) {
	hdr := w.Header()
	hdr.Set("Content-Type", "application/json")
	hdr.Set("Permissions-Policy", denyPermissionsPolicy)
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write(notFoundBody)
}
