package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Authentication for the /mcp endpoint (issues #97, #79). This file is the
// only part of the MCP front-end that touches the store directly; the tools in
// mcp.go reach data only through agentScope (authz.go).

// mcpIdentity is who an /mcp request authenticated as, and by which means.
type mcpIdentity struct {
	principalID int64
	// credentialID is the stored credential the request presented, or 0 when
	// it authenticated through a deprecated static --mcp-token mapping.
	credentialID int64
	// credential is what the middleware would have learned of that
	// credential, for the admin door's dispatch (issue #1331); zero for a
	// static mapping.
	credential store.RequestCredential
}

// mcpIdentityKey carries the authenticated identity from the /mcp wrapper to
// the per-request server factory, so a request is authenticated exactly once.
type mcpIdentityKey struct{}

func (s *Server) mcpHandler() http.Handler {
	// This state lives with the registered /mcp handler, shared by all credentials.
	principals := &mcpLargePrincipals{active: make(map[int64]bool)}
	if n := len(s.cfg.MCPBearerTokens); n > 0 {
		slog.Warn("mcp: static --mcp-token mappings are deprecated; issue credentials with POST /v1/principals/{id}/credentials instead", "mappings", n)
	}
	h := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		identity, ok := r.Context().Value(mcpIdentityKey{}).(mcpIdentity)
		if !ok {
			return nil
		}
		return s.mcpServerFor(identity)
	}, &mcp.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true,
		// The library refuses a non-loopback Host on a loopback listener, as
		// a guard against DNS rebinding (issue #1479). A deployed conchd
		// listens on loopback behind a proxy that keeps the public Host, so
		// that guard refused every agent. Rebinding lets a web page reach a
		// local server without credentials; every request here has already
		// presented a bearer credential (below, in every auth mode), which
		// such a page does not hold: /mcp honours no cookie or session, and
		// no CORS header lets a page send one. Revisit this if either changes.
		DisableLocalhostProtection: true,
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		identity, ok := s.authenticateMCP(r)
		if !ok {
			writeMCPUnauthenticated(w)
			return
		}
		// A disabled server bot is answered nothing at all, not initialize
		// or tools/list either (issue #2926, SB2 security review note 3):
		// 403 bot_disabled, audited. Disabling is not revoking; the tool
		// guard (agentScope.botGate) refuses each call besides.
		if refusal, err := s.botRefusal(r.Context(), identity.principalID, true); err != nil || refusal != nil {
			if err != nil {
				slog.ErrorContext(r.Context(), "mcp: read bot status failed", "principal", identity.principalID, "error", err)
				writeInternalError(w)
				return
			}
			s.refuseBot(w, r, identity.principalID, refusal)
			return
		}
		// A request is held to the size a REST post may be (issue #237).
		// Without a bound an agent could store a message of any size, which
		// the server would then hold several times over and send to
		// subscribers as a frame none of them will read (clients read at most
		// schema.MaxMessageFrameBytes, sized for a request within this limit).
		// It is read here, after authentication and never before, so that the
		// refusal is one stable answer instead of whatever the MCP library
		// makes of a body that ends early. One caller may send more, for the
		// images of a post_message (issue #1798); readMCPBody has the rules.
		if r.Method == http.MethodPost && r.Body != nil {
			body, release, ok := s.readMCPBody(w, r, identity, principals)
			if !ok {
				return
			}
			// A large request keeps its place among the few the server takes
			// at once until the tool has answered: the MCP library decodes
			// the body several times over, and that is the memory the place
			// stands for.
			defer release()
			// The body took as long as its sender liked, so the credential
			// that opened the request may have ended since (issue #3426).
			// This is one primary-key read, well under the cost of the call,
			// and not cancelled with the request, so that a client that left
			// is not logged as a store failure.
			live, err := s.mcpStillAuthenticated(context.WithoutCancel(r.Context()), identity)
			if err != nil {
				slog.ErrorContext(r.Context(), "mcp: check credential again failed", "principal", identity.principalID, "error", err)
			}
			if err != nil || !live {
				writeMCPUnauthenticated(w)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = int64(len(body))
		}
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), mcpIdentityKey{}, identity)))
	})
}

// writeMCPUnauthenticated writes the one response for every authentication
// failure: missing, malformed, unknown, expired, revoked, wrong principal
// kind, disabled, or a store error.
func writeMCPUnauthenticated(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="conch-mcp"`)
	http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
}

const (
	// mcpLargeRequestSlots is how many /mcp requests over
	// schema.MaxPostRequestBytes the server handles at once, whoever sends
	// them. One such request is held in memory several times over while it
	// is decoded (measured: 150 to 400 MiB of heap for one at the default
	// upload limit), so without a bound a handful sent together by one
	// granted agent, or with one stolen token, could have a small conchd
	// killed for memory. Requests within the ordinary bound are not counted
	// and never wait.
	mcpLargeRequestSlots = 2
	// mcpLargeRequestRetry is the Retry-After of a large request refused
	// because every place is taken: a place is held for about as long as
	// one image post takes.
	mcpLargeRequestRetry = 2 * time.Second
	// mcpLargeRequestReadTimeout is how long the body of a large request may
	// take to arrive. It holds a place while it does, and the server sets no
	// read timeout of its own, so without one two slow senders could keep
	// every other agent's images out for as long as they liked.
	mcpLargeRequestReadTimeout = 2 * time.Minute
)

// errMCPBusy answers a large /mcp request that arrives while the server is
// already handling as many as it takes at once.
var errMCPBusy = &schema.Error{Code: schema.ErrorCodeServerBusy,
	Message:           "the server is handling as many large requests as it takes at once; retry shortly",
	RetryAfterSeconds: int(mcpLargeRequestRetry / time.Second)}

func writeMCPRequestTooLarge(w http.ResponseWriter) {
	writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the maximum size")
}

// mcpLargePrincipals prevents one principal, including one using several
// credentials, from occupying both server-wide places. Only active holders
// are retained, so its size is bounded by mcpLargeRequestSlots.
type mcpLargePrincipals struct {
	mu     sync.Mutex
	active map[int64]bool
}

// takeMCPLargeSlot takes a server place and the principal's place atomically,
// without waiting. The returned release must be called once.
func (s *Server) takeMCPLargeSlot(principalID int64, principals *mcpLargePrincipals) (func(), bool) {
	principals.mu.Lock()
	defer principals.mu.Unlock()
	if principals.active[principalID] {
		return nil, false
	}
	if pool := s.cfg.Host.mcpLargePool(); pool != nil {
		// Under a cell host the places are the host's two, shared by
		// fair share among communities and never waited for (issue
		// #3286). The principal map stays this cell's: its ids are the
		// cell's, so the map is keyed by (community, principal). Every
		// refusal, the zero key's included, is a refusal: never a place
		// taken without the pool.
		release, ok := pool.TryAcquire(s.cfg.ShareKey)
		if !ok {
			return nil, false
		}
		principals.active[principalID] = true
		return func() {
			principals.mu.Lock()
			defer principals.mu.Unlock()
			delete(principals.active, principalID)
			release()
		}, true
	}
	select {
	case s.mcpLargeSlots <- struct{}{}:
		principals.active[principalID] = true
		return func() {
			principals.mu.Lock()
			defer principals.mu.Unlock()
			delete(principals.active, principalID)
			<-s.mcpLargeSlots
		}, true
	default:
		return nil, false
	}
}

// readMCPBody reads the body of an authenticated /mcp request and returns it
// with a function to call when the request has been answered. When it reports
// false it has written the response.
//
// Every request is held to schema.MaxPostRequestBytes, read as it always was,
// with one exception (issue #1798): an agent whose manifest grants the larger
// limit (mcpRequestLimit) may send a post_message whose attachments make it
// larger. The limit is chosen after the caller is known, and the manifest is
// read only for a request that says it is larger than the bound, or does not
// say. For that agent:
//
//   - a request that declares more than the larger limit is refused (413)
//     before any of it is read;
//   - the server handles only mcpLargeRequestSlots requests over the bound at
//     once, with at most one per principal. One more is refused before its
//     body is read: all of it when the length is declared, and all but the
//     first MaxPostRequestBytes+1 bytes when it is not (those are read to
//     learn that it is over the bound; a
//     request without a declared length that turns out to be small is an
//     ordinary one and takes no place). The refusal is 503 with Retry-After
//     and the usual error body, not 429: the limit is the server's, shared by
//     every agent, so it says nothing about the caller's own rate, is not the
//     caller's to wait out by its own budget, and is not audited as the
//     caller's rate limit;
//   - a body over the bound must be what the larger limit is for
//     (mcpOversizeIsAttachments), or it is refused (413) before the MCP
//     library sees it.
func (s *Server) readMCPBody(w http.ResponseWriter, r *http.Request, identity mcpIdentity, principals *mcpLargePrincipals) ([]byte, func(), bool) {
	base := int64(schema.MaxPostRequestBytes)
	limit := base
	if r.ContentLength > base || r.ContentLength < 0 {
		limit = s.mcpRequestLimit(r.Context(), identity)
	}
	release := func() {}
	// Keep ownership here until a successful return transfers it to the handler.
	handedOff := false
	defer func() {
		if !handedOff {
			release()
		}
	}()
	tooLarge := func() { writeMCPRequestTooLarge(w) }
	unreadable := func() {
		writeError(w, http.StatusBadRequest, "invalid_request", "request body could not be read")
	}
	var head []byte
	if limit > base {
		// A refusal sent without reading the rest of the body closes the
		// connection instead of waiting for what it has refused.
		unread := func(answer func()) {
			w.Header().Set("Connection", "close")
			answer()
		}
		if r.ContentLength > limit {
			unread(tooLarge)
			return nil, nil, false
		}
		if r.ContentLength < 0 {
			var err error
			if head, err = io.ReadAll(io.LimitReader(r.Body, base+1)); err != nil {
				unreadable()
				return nil, nil, false
			}
		}
		if r.ContentLength > base || int64(len(head)) > base {
			slotRelease, admitted := s.takeMCPLargeSlot(identity.principalID, principals)
			if !admitted {
				unread(func() {
					w.Header().Set("Retry-After", strconv.Itoa(errMCPBusy.RetryAfterSeconds))
					writeJSON(w, http.StatusServiceUnavailable, errMCPBusy)
				})
				return nil, nil, false
			}
			release = slotRelease
			// Not every ResponseWriter can set a deadline (a test's cannot);
			// a real connection can, and that is the one a slow sender is on.
			rc := http.NewResponseController(w)
			if rc.SetReadDeadline(time.Now().Add(mcpLargeRequestReadTimeout)) == nil {
				defer func() { _ = rc.SetReadDeadline(time.Time{}) }()
			}
		}
	}
	rest, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit-int64(len(head))))
	if err != nil {
		var over *http.MaxBytesError
		if errors.As(err, &over) {
			tooLarge()
		} else {
			unreadable()
		}
		return nil, nil, false
	}
	body := rest
	if len(head) > 0 {
		body = append(head, rest...)
	}
	if int64(len(body)) > base && !mcpOversizeIsAttachments(body, s.cfg.MaxUploadBytes) {
		tooLarge()
		return nil, nil, false
	}
	handedOff = true
	return body, release, true
}

// mcpRequestLimit is the most bytes of an /mcp request body the server reads
// from identity: schema.MaxPostRequestBytes, and, for an agent whose manifest
// could let it post an image somewhere, on a server that takes agents'
// uploads, that plus the base64 length of one upload (issue #1798). The
// attachments of one call share one MaxUploadBytes in total, so one call can
// never carry more than one upload by a person can.
//
// "Could post an image somewhere" is the capability files.upload and the
// permission attach in at least one channel. The whole grant cannot be decided
// here: which channel the call is for is in the body, and so is not known
// until it is read, and membership goes with the channel. The tool decides the
// grant in full, and audits a refusal; nothing is audited here. An agent with
// the capability and no channel to attach in can post no image anywhere, so
// it gets no larger limit to fill.
//
// Everything that is not a clear grant is the smaller limit: no manifest, an
// invalid one, a store failure.
func (s *Server) mcpRequestLimit(ctx context.Context, identity mcpIdentity) int64 {
	base := int64(schema.MaxPostRequestBytes)
	if !s.agentUploadsEnabled() {
		return base
	}
	m, reason, err := s.agentManifest(ctx, identity.principalID)
	if err != nil {
		slog.ErrorContext(ctx, "mcp: load manifest for the request limit failed", "principal", identity.principalID, "error", err)
		return base
	}
	if reason != "" || !m.Allows(schema.CapabilityFilesUpload) || !grantsAttachSomewhere(m) {
		return base
	}
	return base + base64Len(s.cfg.MaxUploadBytes)
}

// grantsAttachSomewhere reports whether m grants the channel permission attach
// in at least one channel.
func grantsAttachSomewhere(m schema.AgentManifestV1) bool {
	for _, g := range m.Channels {
		if m.AllowsChannel(g.ChannelID, schema.ChannelPermissionAttach) {
			return true
		}
	}
	return false
}

// base64Len is the length of n bytes in padded base64, held to a value that
// cannot overflow whatever n is configured.
func base64Len(n int64) int64 {
	const most = 1 << 60
	if n > most/2 {
		return most
	}
	return (n + 2) / 3 * 4
}

// mcpOversizeIsAttachments reports whether body, a request larger than
// schema.MaxPostRequestBytes, is one the larger limit is for: a single
// tools/call of post_message, in which
//
//   - there are at most schema.MaxAgentAttachments attachments;
//   - each data_base64 is a JSON string of padded standard base64 and nothing
//     else: no escape, no line break, no byte outside the alphabet;
//   - the decoded lengths of those strings come to at most maxUpload, what one
//     upload may be;
//   - everything else in the request is within schema.MaxPostRequestBytes.
//
// Anything else that large is refused as it always was, before the MCP library
// decodes it: another tool, a batch, a post whose text or payload is what
// makes it large, and a post whose "image data" is not data at all. So the
// larger limit is room for image bytes and for nothing else, and no message
// can be stored from more than MaxPostRequestBytes of request
// (schema.MaxMessageFrameBytes depends on it). The alphabet matters for
// memory: a string of bytes that are not text grows threefold when it is
// decoded, and the library decodes the request more than once.
//
// Routing keys must be unique under any case and use the SDK's exact
// spelling. Otherwise encoding/json and the SDK can disagree about the tool
// being called, letting a non-post tool hold a large-request place. The probe
// checks each routing object before scanning the attachment values. Exact key
// matching applies only to routing; attachment fields match case-insensitively.
// Each scanned object is limited to mcpProbeMaxObjectKeys keys (otherwise 413).
func mcpOversizeIsAttachments(body []byte, maxUpload int64) bool {
	// Validate once before the scanner borrows value slices. In particular this
	// rejects malformed JSON and trailing data without a decoder buffer.
	if !json.Valid(body) {
		return false
	}
	probe := mcpRoutingProbe{body: body}
	if !probe.object(0) {
		return false
	}
	var method, name string
	if json.Unmarshal(probe.method, &method) != nil || method != "tools/call" ||
		json.Unmarshal(probe.name, &name) != nil || name != "post_message" {
		return false
	}
	// Scan attachment fields too: encoding/json would allocate for a huge
	// ignored field name, even though the image values themselves are borrowed.
	attachments := mcpRoutingProbe{body: probe.attachments}
	if len(attachments.body) == 0 {
		return false
	}
	attachments.space()
	if bytes.Equal(bytes.TrimSpace(attachments.body), []byte("null")) {
		return len(body) <= schema.MaxPostRequestBytes
	}
	if attachments.body[attachments.pos] != '[' {
		return false
	}
	attachments.pos++
	rest := len(body)
	var decoded int64
	for count := 0; ; count++ {
		attachments.space()
		if attachments.body[attachments.pos] == ']' {
			break
		}
		if count >= schema.MaxAgentAttachments || !attachments.object(3) {
			return false
		}
		n, ok := base64StringLen(attachments.data)
		if !ok {
			return false
		}
		if decoded += n; decoded > maxUpload {
			return false
		}
		rest -= len(attachments.data)
		attachments.space()
		if attachments.body[attachments.pos] == ',' {
			attachments.pos++
		}
	}
	return rest <= schema.MaxPostRequestBytes
}

// mcpRoutingProbe walks the three routing objects in one pass, borrowing
// slices from an already validated JSON document. Only short escaped keys are
// decoded; ignored keys are never retained, and large string values are never
// copied. Attachment fields retain encoding/json's case-insensitive matching and last-value rule.
// Exact matching is guaranteed for routing keys only.
type mcpRoutingProbe struct {
	body                      []byte
	pos                       int
	method, name, attachments []byte
	data                      []byte
}

func (p *mcpRoutingProbe) space() {
	for p.pos < len(p.body) {
		switch p.body[p.pos] {
		case ' ', '\t', '\r', '\n':
			p.pos++
		default:
			return
		}
	}
}

// value skips one valid JSON value, including nested containers and escaped
// quotes. json.Valid has already checked delimiters, escapes and nesting depth.
func (p *mcpRoutingProbe) value() []byte {
	p.space()
	start := p.pos
	depth := 0
	for p.pos < len(p.body) {
		c := p.body[p.pos]
		switch c {
		case '"':
			p.pos++
			for p.body[p.pos] != '"' {
				if p.body[p.pos] == '\\' {
					p.pos++
				}
				p.pos++
			}
		case '{', '[':
			depth++
		case '}', ']':
			if depth == 0 {
				return p.body[start:p.pos]
			}
			depth--
		case ',', ':', ' ', '\t', '\r', '\n':
			if depth == 0 {
				return p.body[start:p.pos]
			}
		}
		p.pos++
		if depth == 0 {
			// Scalars other than strings continue until their delimiter.
			if c == '"' || c == '}' || c == ']' {
				return p.body[start:p.pos]
			}
		}
	}
	return p.body[start:p.pos]
}

// mcpProbeMaxObjectKeys bounds work and state per routing or attachment object.
// json.Valid still makes a single linear pass over the entire body.
const mcpProbeMaxObjectKeys = 32

const (
	mcpKeyMethod = iota
	mcpKeyParams
	mcpKeyName
	mcpKeyArguments
	mcpKeyAttachments
)

// mcpProbeKey compares raw key bytes first. An ASCII routing name can have at
// most six wire bytes per character (a Unicode escape), so longer escaped keys
// cannot match and need no unescaping. Unknown keys are never retained.
func mcpProbeKey(raw []byte, attachment bool) (key int, exact bool) {
	quoted := raw
	raw = raw[1 : len(raw)-1] // quotes, already checked by json.Valid
	if bytes.IndexByte(raw, '\\') >= 0 {
		if len(raw) > 6*len("attachments") {
			return -1, false
		}
		var decoded string
		if json.Unmarshal(quoted, &decoded) != nil {
			return -1, false
		}
		raw = []byte(decoded)
	}
	if attachment {
		return 0, bytes.EqualFold(raw, []byte("data_base64"))
	}
	// The SDK ignores Unicode case folds such as long s in routing keys.
	for _, c := range raw {
		if c >= 0x80 {
			return -1, false
		}
	}
	for i, name := range [...]string{"method", "params", "name", "arguments", "attachments"} {
		if bytes.EqualFold(raw, []byte(name)) {
			return i, bytes.Equal(raw, []byte(name))
		}
	}
	return -1, false
}

func (p *mcpRoutingProbe) object(level int) bool {
	p.space()
	if p.pos >= len(p.body) || p.body[p.pos] != '{' {
		return false
	}
	p.pos++
	var seen uint8
	p.data = nil
	for count := 0; ; count++ {
		p.space()
		if p.body[p.pos] == '}' {
			p.pos++
			return true
		}
		if count >= mcpProbeMaxObjectKeys {
			return false
		}
		key, exact := mcpProbeKey(p.value(), level == 3)
		if level < 3 && key >= 0 {
			bit := uint8(1 << key)
			if !exact || seen&bit != 0 {
				return false
			}
			seen |= bit
		}
		p.space()
		p.pos++ // colon, already checked by json.Valid
		if level == 0 && key == mcpKeyParams || level == 1 && key == mcpKeyArguments {
			if !p.object(level + 1) {
				return false
			}
		} else {
			value := p.value()
			switch {
			case level == 0 && key == mcpKeyMethod:
				p.method = value
			case level == 1 && key == mcpKeyName:
				p.name = value
			case level == 2 && key == mcpKeyAttachments:
				p.attachments = value
			case level == 3 && exact:
				p.data = value
			}
		}
		p.space()
		if p.body[p.pos] == ',' {
			p.pos++
		}
	}
}

// base64StringLen reports how many bytes raw decodes to, when raw is a JSON
// string, as it stands in a request, that holds padded standard base64 (RFC
// 4648 section 4) and nothing else: a quote, groups of four characters of the
// alphabet with at most two "=" at the very end, and a quote. ok is false for
// anything else, an absent value included.
func base64StringLen(raw []byte) (n int64, ok bool) {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return 0, false
	}
	text := raw[1 : len(raw)-1]
	if len(text)%4 != 0 {
		return 0, false
	}
	pad := 0
	for pad < 2 && pad < len(text) && text[len(text)-1-pad] == '=' {
		pad++
	}
	for _, c := range text[:len(text)-pad] {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '+', c == '/':
		default:
			return 0, false
		}
	}
	return int64(len(text)/4*3 - pad), true
}

// authenticateMCP resolves the request's bearer token to an agent principal.
// Stored credentials (issue #78) are tried first; the static --mcp-token map
// is a deprecated fallback. It never logs the token.
func (s *Server) authenticateMCP(r *http.Request) (mcpIdentity, bool) {
	raw := r.Header.Get("Authorization")
	if !strings.HasPrefix(raw, "Bearer ") {
		return mcpIdentity{}, false
	}
	token := strings.TrimSpace(strings.TrimPrefix(raw, "Bearer "))
	if token == "" {
		return mcpIdentity{}, false
	}
	ctx := r.Context()

	principal, cred, err := s.store.ResolveFullCredential(ctx, token)
	switch {
	case err == nil:
		// MCP is the agent front-end: a human's credential is not accepted here.
		if principal.Kind != store.PrincipalAgent {
			return mcpIdentity{}, false
		}
		return mcpIdentity{principalID: principal.ID, credentialID: cred.ID, credential: cred}, true
	case !errors.Is(err, store.ErrCredentialInvalid):
		// The store failed. Fail closed rather than fall through to the map.
		slog.ErrorContext(ctx, "mcp: resolve credential failed", "error", err)
		return mcpIdentity{}, false
	}

	// A token shaped like a stored credential is never honoured through the
	// static map, so configuration cannot bring a revoked or expired
	// credential back to life.
	if strings.HasPrefix(token, schema.CredentialTokenPrefix) {
		return mcpIdentity{}, false
	}
	principalID, ok := s.cfg.MCPBearerTokens[token]
	if !ok || principalID <= 0 {
		return mcpIdentity{}, false
	}
	live, err := s.staticAgentUsable(ctx, principalID)
	if err != nil {
		slog.ErrorContext(ctx, "mcp: authenticate principal failed", "error", err)
		return mcpIdentity{}, false
	}
	if !live {
		return mcpIdentity{}, false
	}
	return mcpIdentity{principalID: principalID}, true
}

// staticAgentUsable reports whether a principal reached through a static
// --mcp-token mapping may use MCP: it must exist, be an agent, and not be
// disabled. A static mapping is configuration, not a credential row, so
// disabling the principal (issue #101) revokes nothing there; this is the
// explicit check that keeps a disabled agent out.
func (s *Server) staticAgentUsable(ctx context.Context, principalID int64) (bool, error) {
	p, err := s.store.PrincipalByID(ctx, principalID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return p.Kind == store.PrincipalAgent && p.DisabledAt == nil, nil
}

// mcpStillAuthenticated re-checks an identity that authenticated earlier. A
// long-running tool (await_decision) calls it on every poll, so that revoking
// or expiring the credential, or disabling the principal, ends the call
// instead of letting it run to its timeout; mcpHandler calls it once the body
// of a request has arrived.
func (s *Server) mcpStillAuthenticated(ctx context.Context, identity mcpIdentity) (bool, error) {
	if identity.credentialID > 0 {
		return s.store.CredentialLive(ctx, identity.credentialID)
	}
	return s.staticAgentUsable(ctx, identity.principalID)
}
