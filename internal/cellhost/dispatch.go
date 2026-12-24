package cellhost

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/pkg/schema"
)

// denyPermissionsPolicy is the Permissions-Policy every cell answers with
// outside /app/ (internal/server's denyPermissionsPolicy, ADR-015). The
// host's refusal carries it too; a test pins the two equal by asking a cell.
const denyPermissionsPolicy = "camera=(), microphone=(), display-capture=(), publickey-credentials-get=(), publickey-credentials-create=()"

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
	// every request end. A request waiting for admission counts too, so a
	// cell is never stopped while one of its requests could still run.
	defer c.release()
	if h.admission == nil {
		handler.ServeHTTP(w, r2)
		return
	}
	h.admitted(w, r2, c, handler)
}

// admitted runs one request of c under admission (§10.3): it waits for a
// slot, or is refused with the one 503 server_busy; once granted it runs
// under the slot's deadlines, with the slot in its context for Park and the
// fan-out bound, and gives the slot back when the handler returns, or at
// the handshake's Hijack for a socket.
func (h *Host) admitted(w http.ResponseWriter, r *http.Request, c *cell, handler http.Handler) {
	a := h.admission
	share := a.byID[c.spec.ID]
	class := a.routes.classify(r)
	if err := a.acquire(r.Context(), share, class.bounded()); err != nil {
		if errors.Is(err, errAdmissionBusy) {
			writeBusy(w)
		}
		// Otherwise the client went away while it waited: nothing to say.
		return
	}
	s := &slot{a: a, c: share, bounded: class.bounded(), held: true}
	defer s.give()
	sw := &slotWriter{ResponseWriter: w, s: s}
	r = r.WithContext(server.WithAdmission(r.Context(), s))
	clearDeadlines := setSlotDeadlines(w, r, a.deadlines[class])
	defer func() {
		if !sw.isHijacked() {
			clearDeadlines()
		}
	}()
	handler.ServeHTTP(sw, r)
}

// setSlotDeadlines sets the connection deadlines of a granted slot
// (decision Q15a) and returns what clears them. The body deadline is set
// only on a request with a body, and is cleared as soon as the body has been
// read: net/http's background read after the body would otherwise meet it,
// and end the request's context, however legitimately long its work. Not
// every ResponseWriter can set a deadline (a test's cannot); a real
// connection can, and that is the one a slow client is on.
func setSlotDeadlines(w http.ResponseWriter, r *http.Request, d slotDeadlines) (clearDeadlines func()) {
	rc := http.NewResponseController(w)
	now := time.Now()
	if r.Body != nil && r.Body != http.NoBody && d.body > 0 {
		if rc.SetReadDeadline(now.Add(d.body)) == nil {
			r.Body = &deadlineBody{ReadCloser: r.Body, clear: func() { _ = rc.SetReadDeadline(time.Time{}) }}
		}
	}
	if d.write > 0 {
		_ = rc.SetWriteDeadline(now.Add(d.write))
	}
	// Only the write deadline is cleared when the handler returns. A body
	// left unread keeps its read deadline: net/http reads what is left of it
	// after the handler, and a trickling client must not hold the connection
	// open without one. The next request's header read resets it.
	return func() { _ = rc.SetWriteDeadline(time.Time{}) }
}

// deadlineBody clears the body read deadline once the body is read to its
// end.
type deadlineBody struct {
	io.ReadCloser
	once  sync.Once
	clear func()
}

func (b *deadlineBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		b.done()
	}
	return n, err
}

func (b *deadlineBody) done() { b.once.Do(b.clear) }

// slotWriter is the ResponseWriter a cell's handler gets under admission.
// Its Hijack gives the slot back: an upgraded socket holds a slot only for
// its handshake, and an open socket never counts against the budget.
type slotWriter struct {
	http.ResponseWriter
	s *slot

	mu       sync.Mutex
	hijacked bool
}

// Unwrap lets http.ResponseController reach the connection.
func (sw *slotWriter) Unwrap() http.ResponseWriter { return sw.ResponseWriter }

// Flush is the underlying writer's, when it has one.
func (sw *slotWriter) Flush() { _ = http.NewResponseController(sw.ResponseWriter).Flush() }

// Hijack takes the connection over, clears the slot's deadlines on it, and
// gives the slot back.
func (sw *slotWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, brw, err := http.NewResponseController(sw.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	sw.mu.Lock()
	sw.hijacked = true
	sw.mu.Unlock()
	sw.s.give()
	return conn, brw, nil
}

func (sw *slotWriter) isHijacked() bool {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	return sw.hijacked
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
