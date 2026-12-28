package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// A request is authenticated when its headers arrive, but it acts on its body,
// and a body takes as long as its sender likes. Without a second look, a
// request opened before its credential was revoked would still run after it,
// whenever the sender chose to finish it (issue #3426). So the middleware
// hands every handler a body that asks again as it is read: what arrives on a
// credential that has ended is never handed over, and the request is answered
// as any other with a dead credential is.
//
// It is here, and not in the handlers, so that no route that reads a body can
// forget it. A route that reads none runs as soon as its headers are in. The
// two that authenticate themselves look again themselves: /mcp (mcp_auth.go)
// and the webhooks (hooks.go).

const (
	// Within the size of an ordinary JSON request the credential is checked
	// on every read, so that not even the last byte of one is accepted late.
	// Beyond it, in an upload, at most once per bodyRecheckInterval, and
	// always at the end, which is what an upload waits for before it stores
	// anything.
	bodyRecheckEveryRead = schema.MaxPostRequestBytes
	bodyRecheckInterval  = time.Second
)

// errBodyCredentialEnded is what reading a body returns once its credential is
// no longer live, or could not be checked. The handler's own answer to it is
// replaced (credentialBodyWriter).
var errBodyCredentialEnded = errors.New("server: the credential ended while the request body was arriving")

// withLiveCredentialBody returns w and r for the handler of a request
// authenticated with cred, and done, to call when the handler has returned. It
// replaces r.Body, so r must be the middleware's own copy. A request without a
// body is left as it is.
func (s *Server) withLiveCredentialBody(w http.ResponseWriter, r *http.Request, cred store.RequestCredential) (http.ResponseWriter, *http.Request, func()) {
	if r.Body == nil || r.Body == http.NoBody {
		return w, r, func() {}
	}
	ctx := r.Context()
	body := &credentialBody{ReadCloser: r.Body}
	// Not cancelled with the request: a client that goes away once its body is
	// sent is not a credential that could not be checked, and the handler
	// already has its own answer to it.
	body.live = func() (bool, error) { return s.store.RequestCredentialLive(context.WithoutCancel(ctx), cred) }
	body.refuse = func(w http.ResponseWriter) {
		if body.err != nil {
			// Fail closed, as the middleware does when it cannot resolve a
			// credential.
			slog.ErrorContext(ctx, "auth: check credential again failed", "error", body.err)
			writeInternalError(w)
			return
		}
		s.metrics.authFailed("invalid_credential")
		writeUnauthenticated(w)
	}
	r.Body = body
	bw := &credentialBodyWriter{ResponseWriter: w, body: body}
	return bw, r, bw.finish
}

// credentialBody is a request body that is read only while the credential the
// request came with is live.
type credentialBody struct {
	io.ReadCloser
	live   func() (bool, error)
	refuse func(http.ResponseWriter)

	read    int64     // bytes read so far
	checked time.Time // when the credential was last found live here
	eof     bool      // the whole body arrived on a live credential
	ended   bool      // the credential was not live, or err says why unknown
	err     error
}

func (b *credentialBody) Read(p []byte) (int, error) {
	if b.ended {
		return 0, errBodyCredentialEnded
	}
	n, err := b.ReadCloser.Read(p)
	b.read += int64(n)
	atEOF := errors.Is(err, io.EOF)
	switch {
	case b.eof, n == 0 && !atEOF:
		return n, err
	case !atEOF && b.read > bodyRecheckEveryRead && time.Since(b.checked) < bodyRecheckInterval:
		return n, err
	}
	live, liveErr := b.live()
	if liveErr != nil || !live {
		b.ended, b.err = true, liveErr
		// What was read is withheld: a decoder that got a whole value would
		// use it, whatever error came with it.
		clear(p[:n])
		return 0, errBodyCredentialEnded
	}
	b.checked, b.eof = time.Now(), atEOF
	return n, err
}

// credentialBodyWriter answers a request whose credential ended while its body
// was arriving. To the handler that is a body it could not read, and each
// route has its own words for that; the sender is told what every request with
// a dead credential is told.
type credentialBodyWriter struct {
	http.ResponseWriter
	body     *credentialBody
	answered bool // the handler's own answer has begun
	refused  bool // the refusal was written in its place
}

// refuse writes the refusal, once, if one is due and nothing was answered yet,
// and reports whether the handler's answer is replaced.
func (w *credentialBodyWriter) refuse() bool {
	if w.body.ended && !w.answered && !w.refused {
		w.refused = true
		w.body.refuse(w.ResponseWriter)
	}
	return w.refused
}

func (w *credentialBodyWriter) WriteHeader(code int) {
	if w.refuse() {
		return
	}
	w.answered = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *credentialBodyWriter) Write(b []byte) (int, error) {
	if w.refuse() {
		return len(b), nil
	}
	w.answered = true
	return w.ResponseWriter.Write(b)
}

// finish answers for a handler that wrote nothing after its body was refused.
func (w *credentialBodyWriter) finish() { w.refuse() }

// Unwrap lets http.ResponseController reach the writer it wraps, as
// statusWriter does.
func (w *credentialBodyWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
