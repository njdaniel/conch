package server

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/approvals"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Issue #3426: a request whose body is still arriving when its credential
// ends must not run. Every test here is over real HTTP, because the gap is
// between the headers and the body of one request on one connection.

// heldRequest is a request whose headers have been sent and whose handler is
// waiting for the body, or for the rest of it.
type heldRequest struct {
	conn net.Conn
	br   *bufio.Reader
	rest string
}

// holdRequest sends the headers of a request and none of its body. It asks for
// "100 Continue", which the server sends when the handler first reads the
// body: by then the request has been authenticated, so what a test does next
// falls between the two, and the handler does nothing until finish. held is false for a route that answered without
// reading its body; its status is returned instead.
func holdRequest(t *testing.T, base, method, path, token, body string) (h *heldRequest, status int, held bool) {
	t.Helper()
	addr := strings.TrimPrefix(base, "http://")
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	auth := ""
	if token != "" {
		auth = "Authorization: Bearer " + token + "\r\n"
	}
	if _, err := fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: %s\r\n%sContent-Type: application/json\r\nAccept: application/json, text/event-stream\r\nExpect: 100-continue\r\nContent-Length: %d\r\n\r\n",
		method, path, addr, auth, len(body)); err != nil {
		t.Fatal(err)
	}
	h = &heldRequest{conn: conn, br: bufio.NewReader(conn), rest: body}
	resp, err := http.ReadResponse(h.br, nil)
	if err != nil {
		t.Fatalf("%s %s: read interim response: %v", method, path, err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusContinue {
		_ = conn.Close()
		return nil, resp.StatusCode, false
	}
	return h, 0, true
}

// mustHold is holdRequest for a route that reads its body, with the first byte
// sent, as in issue #3426. The handler reads that byte when it comes to it,
// before or after what the test does next.
func mustHold(t *testing.T, base, method, path, token, body string) *heldRequest {
	t.Helper()
	h, status, held := holdRequest(t, base, method, path, token, body)
	if !held {
		t.Fatalf("%s %s answered %d without reading its body", method, path, status)
	}
	if _, err := io.WriteString(h.conn, h.rest[:1]); err != nil {
		t.Fatal(err)
	}
	h.rest = h.rest[1:]
	return h
}

// finish sends the rest of the body and returns the answer.
func (h *heldRequest) finish(t *testing.T) (int, http.Header, string) {
	t.Helper()
	if _, err := io.WriteString(h.conn, h.rest); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(h.br, nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, string(b)
}

// heldServer serves srv over real HTTP. It closes in the test's cleanup, after
// the connections holdRequest opened: a server waits for its requests to end.
func heldServer(t *testing.T, srv *Server) string {
	t.Helper()
	web := httptest.NewServer(srv.Handler())
	t.Cleanup(web.Close)
	return web.URL
}

func heldTestDB(t *testing.T, srv *Server) *sql.DB {
	t.Helper()
	path, ok := testDBPaths.Load(srv)
	if !ok {
		t.Fatal("the fixture's database path is not recorded")
	}
	db, err := sql.Open("sqlite", "file:"+path.(string)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func countRows(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// credentialEnd is one way a credential stops being live.
type credentialEnd struct {
	name string
	end  func(t *testing.T, st *store.Store, db *sql.DB, id int64)
}

var credentialEnds = []credentialEnd{
	{"revoked", func(t *testing.T, st *store.Store, _ *sql.DB, id int64) {
		t.Helper()
		if err := st.RevokeCredential(context.Background(), "system", id); err != nil {
			t.Fatal(err)
		}
	}},
	{"expired", func(t *testing.T, _ *store.Store, db *sql.DB, id int64) {
		t.Helper()
		if _, err := db.Exec("UPDATE credentials SET expires_at = ? WHERE id = ?", time.Now().Add(-time.Second).UnixMilli(), id); err != nil {
			t.Fatal(err)
		}
	}},
}

func heldCredential(t *testing.T, st *store.Store, principalID int64) (int64, string) {
	t.Helper()
	cred, tok, err := st.CreateCredential(context.Background(), "system", principalID, "held", nil)
	if err != nil {
		t.Fatal(err)
	}
	return cred.ID, tok
}

// TestHeldRESTWriteAfterCredentialEnds holds REST writes of several kinds,
// ends the credential, and sends the rest: each is the 401 of a dead
// credential and writes nothing. The same held request on a credential that
// stays live goes through, so a slow sender is not refused for being slow.
func TestHeldRESTWriteAfterCredentialEnds(t *testing.T) {
	srvFixture := func(t *testing.T) (*authFixture, string, *sql.DB) {
		f := newAuthFixtureWithConfig(t, Config{AuthMode: AuthRequired, MaxUploadBytes: 1 << 20})
		base := heldServer(t, f.srv)
		return f, base, heldTestDB(t, f.srv)
	}
	for _, tt := range []struct {
		name, method, path string
		body               func(f *authFixture) string
		count              string
		wantLive           int
	}{
		{"v1 message", "POST", "/v1/channels/general/messages",
			func(*authFixture) string { return `{"body":"held"}` },
			"SELECT COUNT(*) FROM messages", http.StatusCreated},
		{"v2 message", "POST", "/v2/channels/general/messages",
			func(*authFixture) string { return `{"body":"held"}` },
			"SELECT COUNT(*) FROM messages", http.StatusCreated},
		{"file upload", "POST", "/v2/channels/general/files?filename=held.bin",
			func(*authFixture) string { return strings.Repeat("held", 1000) },
			"SELECT COUNT(*) FROM files", http.StatusCreated},
		{"new channel", "POST", "/v1/channels",
			func(*authFixture) string { return `{"name":"held","visibility":"public"}` },
			"SELECT COUNT(*) FROM channels", http.StatusCreated},
		{"approval request", "POST", "/v1/approvals",
			func(*authFixture) string { return createApprovalBody(1, 0) },
			"SELECT COUNT(*) FROM approvals", http.StatusCreated},
		{"new session", "POST", "/v1/sessions",
			func(*authFixture) string { return `{"client":"held"}` },
			"SELECT COUNT(*) FROM sessions", http.StatusCreated},
		{"new credential", "POST", "/v1/principals/1/credentials",
			func(*authFixture) string { return `{"label":"held"}` },
			"SELECT COUNT(*) FROM credentials", http.StatusCreated},
	} {
		for _, end := range credentialEnds {
			t.Run(tt.name+"/"+end.name, func(t *testing.T) {
				f, base, db := srvFixture(t)
				id, tok := heldCredential(t, f.srv.store, f.root.ID)
				before := countRows(t, db, tt.count)
				h := mustHold(t, base, tt.method, tt.path, tok, tt.body(f))
				end.end(t, f.srv.store, db, id)
				status, header, body := h.finish(t)
				if status != http.StatusUnauthorized || !strings.Contains(body, `"unauthenticated"`) || header.Get("WWW-Authenticate") == "" {
					t.Errorf("held request after the credential was %s = %d %s, want the 401 of a dead credential", end.name, status, body)
				}
				if got := countRows(t, db, tt.count); got != before {
					t.Errorf("rows = %d, want %d: the held request wrote", got, before)
				}
			})
		}
		t.Run(tt.name+"/still live", func(t *testing.T) {
			f, base, db := srvFixture(t)
			_, tok := heldCredential(t, f.srv.store, f.root.ID)
			before := countRows(t, db, tt.count)
			status, _, body := mustHold(t, base, tt.method, tt.path, tok, tt.body(f)).finish(t)
			if status != tt.wantLive {
				t.Errorf("held request on a live credential = %d %s, want %d", status, body, tt.wantLive)
			}
			if got := countRows(t, db, tt.count); got != before+1 {
				t.Errorf("rows = %d, want %d", got, before+1)
			}
		})
	}
}

// storedRows is every row of every table, each as "table: values", with how
// often it occurs.
func storedRows(t *testing.T, db *sql.DB) map[string]int {
	t.Helper()
	query := func(q string, each func(values []any)) {
		rows, err := db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			values, into := make([]any, len(cols)), make([]any, len(cols))
			for i := range values {
				into[i] = &values[i]
			}
			if err := rows.Scan(into...); err != nil {
				t.Fatal(err)
			}
			each(values)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	var tables []string
	query("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'", func(v []any) {
		tables = append(tables, fmt.Sprint(v[0]))
	})
	out := map[string]int{}
	for _, table := range tables {
		query(`SELECT * FROM "`+table+`"`, func(v []any) { out[fmt.Sprintf("%s: %v", table, v)]++ })
	}
	return out
}

// changedRows names the rows that differ between two storedRows: "+" for one
// written, "-" for one gone, both for one updated.
func changedRows(before, after map[string]int) []string {
	var out []string
	for row, n := range after {
		if n > before[row] {
			out = append(out, "+ "+row)
		}
	}
	for row, n := range before {
		if n > after[row] {
			out = append(out, "- "+row)
		}
	}
	slices.Sort(out)
	return out
}

// heldRouteMayWrite is what a route may still store after its held request was
// refused: a word of the row, by route. A counted avatar upload whose body was
// not received in full is audited as interrupted, whoever broke it off.
var heldRouteMayWrite = map[string]string{
	"PUT /v1/principals/{id}/avatar": store.AuditAvatarSetRefused + " principal:1 reason=interrupted",
}

// TestHeldRequestOnEveryAuthenticatedRoute holds a request to every
// authenticated route that reads its body, with the path and body the route
// matrix names, and revokes the credential: every one is a 401 and stores
// nothing. The rows are compared because the status alone proves little: the
// 401 replaces whatever the handler answered, so one that ignored the failed
// read and wrote anyway would give it too. A route added later is covered as
// soon as it is in the matrix, which TestRouteTable requires.
func TestHeldRequestOnEveryAuthenticatedRoute(t *testing.T) {
	f := newAuthFixtureWithConfig(t, Config{AuthMode: AuthRequired, MaxUploadBytes: 1 << 20})
	base := heldServer(t, f.srv)
	db := heldTestDB(t, f.srv)
	allowed := map[string]bool{}
	var heldRoutes, ran, unread []string
	patterns := make([]string, 0, len(routeExpectations))
	for pattern := range routeExpectations {
		patterns = append(patterns, pattern)
	}
	slices.Sort(patterns)
	for _, pattern := range patterns {
		want := routeExpectations[pattern]
		method, _, ok := strings.Cut(pattern, " ")
		if want.class == classExempt || !ok || method == http.MethodGet {
			continue
		}
		body := want.body
		if len(body) < 2 {
			body = "{}" // something to hold back
		}
		id, tok := heldCredential(t, f.srv.store, f.root.ID)
		h, status, held := holdRequest(t, base, method, want.path, tok, body)
		if !held {
			unread = append(unread, fmt.Sprintf("%s (%d)", pattern, status))
			continue
		}
		heldRoutes = append(heldRoutes, pattern)
		if err := f.srv.store.RevokeCredential(context.Background(), "system", id); err != nil {
			t.Fatal(err)
		}
		// Taken while the handler waits for the body, so that what it stores
		// from here on is stored on a dead credential.
		before := storedRows(t, db)
		if status, _, body := h.finish(t); status != http.StatusUnauthorized {
			ran = append(ran, fmt.Sprintf("%s = %d %s", pattern, status, strings.TrimSpace(body)))
		}
		for _, row := range changedRows(before, storedRows(t, db)) {
			if may := heldRouteMayWrite[pattern]; may != "" && strings.HasPrefix(row, "+ audit_events: ") && strings.Contains(row, may) && !allowed[pattern] {
				allowed[pattern] = true // once
				continue
			}
			t.Errorf("%s: a held request changed what is stored after its credential was revoked: %s", pattern, row)
		}
	}
	for pattern := range heldRouteMayWrite {
		if !allowed[pattern] {
			t.Errorf("%s no longer writes the row heldRouteMayWrite allows it: remove the entry", pattern)
		}
	}
	for _, r := range ran {
		t.Errorf("a held request ran on after its credential was revoked: %s", r)
	}
	t.Logf("%d routes held:\n%s", len(heldRoutes), strings.Join(heldRoutes, "\n"))
	t.Logf("%d routes answered without reading a body:\n%s", len(unread), strings.Join(unread, "\n"))
	// The sweep is worth something only while it holds requests.
	if len(heldRoutes) < 30 {
		t.Errorf("only %d routes were held", len(heldRoutes))
	}
}

// TestHeldSweepSeesAWriteBehindThe401 is the sweep's own check: a handler that
// ignores the failed read and writes is answered 401 all the same, and only
// the comparison of the rows tells.
func TestHeldSweepSeesAWriteBehindThe401(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	f.srv.mux.HandleFunc("POST /v1/careless", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		if _, err := f.srv.store.CreateChannel(r.Context(), "careless"); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	base := heldServer(t, f.srv)
	db := heldTestDB(t, f.srv)
	id, tok := heldCredential(t, f.srv.store, f.root.ID)
	h, status, held := holdRequest(t, base, "POST", "/v1/careless", tok, "{}")
	if !held {
		t.Fatalf("answered %d without reading its body", status)
	}
	if err := f.srv.store.RevokeCredential(context.Background(), "system", id); err != nil {
		t.Fatal(err)
	}
	before := storedRows(t, db)
	if status, _, _ := h.finish(t); status != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", status)
	}
	changed := changedRows(before, storedRows(t, db))
	if !slices.ContainsFunc(changed, func(row string) bool {
		return strings.HasPrefix(row, "+ channels: ") && strings.Contains(row, "careless")
	}) {
		t.Errorf("changed rows = %q, want the channel the handler wrote", changed)
	}
}

// TestHeldMCPRequestAfterCredentialEnds is the request of issue #3426: the
// headers and one byte arrive on a live credential, the credential ends, and
// the rest arrives. It is answered 401, reads nothing and posts nothing.
func TestHeldMCPRequestAfterCredentialEnds(t *testing.T) {
	const secret = "posted after the revocation"
	call := func(tool, args string) string {
		return fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, tool, args)
	}
	ends := append(slices.Clone(credentialEnds), credentialEnd{"disabled with its agent", func(t *testing.T, _ *store.Store, db *sql.DB, id int64) {
		t.Helper()
		if _, err := db.Exec("UPDATE principals SET disabled_at = 1 WHERE id = (SELECT principal_id FROM credentials WHERE id = ?)", id); err != nil {
			t.Fatal(err)
		}
	}})
	for _, tool := range []struct{ name, body string }{
		{"read_channel", call("read_channel", `{"channel":"general"}`)},
		{"post_message", call("post_message", `{"channel":"general","body":"held"}`)},
	} {
		for _, end := range ends {
			t.Run(tool.name+"/"+end.name, func(t *testing.T) {
				f := newMCPAuthFixture(t, Config{})
				base := heldServer(t, f.srv)
				db := heldTestDB(t, f.srv)
				cred, tok := f.issue(t, f.agent.ID, nil)
				h := mustHold(t, base, "POST", "/mcp", tok, tool.body)
				end.end(t, f.srv.store, db, cred.ID)
				_, otherTok := f.issue(t, f.other.ID, nil)
				if status, body := callMCP(t, base, otherTok, call("post_message", fmt.Sprintf(`{"channel":"general","body":%q}`, secret))); status != http.StatusOK {
					t.Fatalf("the other agent's post = %d %s", status, body)
				}
				status, header, body := h.finish(t)
				if status != http.StatusUnauthorized || header.Get("WWW-Authenticate") == "" {
					t.Errorf("held call after the credential was %s = %d, want 401", end.name, status)
				}
				if strings.Contains(body, secret) {
					t.Errorf("the held call read a message posted after the credential was %s", end.name)
				}
				if got := countRows(t, db, "SELECT COUNT(*) FROM messages"); got != 1 {
					t.Errorf("messages = %d, want 1: the held call posted", got)
				}
			})
		}
		t.Run(tool.name+"/still live", func(t *testing.T) {
			f := newMCPAuthFixture(t, Config{})
			base := heldServer(t, f.srv)
			_, tok := f.issue(t, f.agent.ID, nil)
			if status, _, body := mustHold(t, base, "POST", "/mcp", tok, tool.body).finish(t); status != http.StatusOK || strings.Contains(body, `"isError":true`) {
				t.Errorf("held call on a live credential = %d %s, want 200", status, body)
			}
		})
	}
	t.Run("static mapping whose agent was disabled", func(t *testing.T) {
		srv := newTestServerWithConfig(t, Config{MCPBearerTokens: map[string]int64{"static-token": 1}})
		agent, err := srv.store.CreatePrincipal(context.Background(), store.PrincipalAgent, "agent")
		if err != nil || agent.ID != 1 {
			t.Fatalf("agent = %+v, %v; want id 1", agent, err)
		}
		base := heldServer(t, srv)
		h := mustHold(t, base, "POST", "/mcp", "static-token", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
		if _, err := heldTestDB(t, srv).Exec("UPDATE principals SET disabled_at = 1 WHERE id = 1"); err != nil {
			t.Fatal(err)
		}
		if status, _, body := h.finish(t); status != http.StatusUnauthorized {
			t.Errorf("held call after the agent was disabled = %d %s, want 401", status, body)
		}
	})
}

func callMCP(t *testing.T, base, token, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest("POST", base+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

// TestHeldHookPostAfterHookEnds holds a webhook post in each body format,
// ends the hook, and sends the rest: it answers as an unknown token does,
// and posts nothing.
func TestHeldHookPostAfterHookEnds(t *testing.T) {
	ctx := context.Background()
	for _, format := range []struct {
		format schema.HookFormat
		body   string
	}{
		{schema.HookFormatConch, `{"body":"held"}`},
		{schema.HookFormatDiscord, `{"content":"held"}`},
		{schema.HookFormatSlack, `{"text":"held"}`},
	} {
		for _, tt := range []struct {
			name string
			end  func(t *testing.T, f *authFixture, db *sql.DB, hook store.Hook)
			want int
		}{
			{"revoked", func(t *testing.T, f *authFixture, _ *sql.DB, hook store.Hook) {
				if err := f.srv.store.RevokeHook(ctx, "system", hook.ID); err != nil {
					t.Fatal(err)
				}
			}, 0},
			{"principal disabled", func(t *testing.T, _ *authFixture, db *sql.DB, hook store.Hook) {
				if _, err := db.Exec("UPDATE principals SET disabled_at = 1 WHERE id = ?", hook.PrincipalID); err != nil {
					t.Fatal(err)
				}
			}, 0},
			{"still live", func(*testing.T, *authFixture, *sql.DB, store.Hook) {}, 1},
		} {
			t.Run(string(format.format)+"/"+tt.name, func(t *testing.T) {
				f := newAuthFixture(t, AuthRequired)
				base := heldServer(t, f.srv)
				db := heldTestDB(t, f.srv)
				hook, err := f.srv.store.CreateHookWithFormat(ctx, "system", "hook-token", "", format.format, 1, f.alice.ID)
				if err != nil {
					t.Fatal(err)
				}
				h := mustHold(t, base, "POST", "/v1/hooks/hook-token", "", format.body)
				tt.end(t, f, db, hook)
				status, _, body := h.finish(t)
				if tt.want == 0 && (status != http.StatusNotFound || !strings.Contains(body, `"hook_not_found"`)) {
					t.Errorf("held post after the hook's end = %d %s, want 404 hook_not_found", status, body)
				}
				if tt.want == 1 && status >= 300 {
					t.Errorf("held post through a live hook = %d %s", status, body)
				}
				if got := countRows(t, db, "SELECT COUNT(*) FROM messages"); got != tt.want {
					t.Errorf("messages = %d, want %d", got, tt.want)
				}
			})
		}
	}
}

// TestHeldHookPostAfterAccessLost holds a webhook post in each body format,
// takes the hook's person or agent out of the channel, or narrows the agent's
// manifest, and sends the rest (issue #3482). It answers as an unknown token
// does, posts nothing, and an agent's refusal is audited once. With nothing
// changed the post goes through and spends the agent's budget once.
func TestHeldHookPostAfterAccessLost(t *testing.T) {
	ctx := context.Background()
	post := []schema.ChannelPermission{schema.ChannelPermissionRead, schema.ChannelPermissionPost}
	manifest := func(t *testing.T, f *memberFixture, caps []schema.Capability, perms []schema.ChannelPermission) {
		t.Helper()
		if _, _, err := f.srv.store.PutAgentManifest(ctx, "system", f.bot.ID, schema.PutAgentManifestRequestV1{
			DisplayName: "test agent", Tier: schema.AgentTierC, Capabilities: caps,
			Channels:   []schema.ChannelGrant{{ChannelID: f.general.ID, Permissions: perms}},
			RateLimits: []schema.RateLimit{{Capability: schema.CapabilityMessagesPost, Max: 2, WindowSeconds: 3600}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	caps := []schema.Capability{schema.CapabilityMessagesRead, schema.CapabilityMessagesPost}
	remove := func(t *testing.T, f *memberFixture, id int64) {
		t.Helper()
		if removed, err := f.srv.store.RemoveChannelMember(ctx, "system", f.general.ID, id); err != nil || !removed {
			t.Fatalf("remove member = %v, %v", removed, err)
		}
	}
	unchanged := func(*testing.T, *memberFixture, int64) {}
	for _, format := range []struct {
		format schema.HookFormat
		body   string
	}{
		{schema.HookFormatConch, `{"body":"held"}`},
		{schema.HookFormatDiscord, `{"content":"held"}`},
		{schema.HookFormatSlack, `{"text":"held"}`},
	} {
		for _, tt := range []struct {
			name   string
			agent  bool
			change func(t *testing.T, f *memberFixture, id int64)
			posts  bool
			reason string // of the agent's one access_denied row
		}{
			{"person removed", false, remove, false, ""},
			{"agent removed", true, remove, false, denyNotMember},
			{"agent loses the capability", true, func(t *testing.T, f *memberFixture, _ int64) {
				manifest(t, f, caps[:1], post)
			}, false, denyCapability},
			{"agent loses post in the channel", true, func(t *testing.T, f *memberFixture, _ int64) {
				manifest(t, f, caps, post[:1])
			}, false, denyChannelPermission},
			{"person unchanged", false, unchanged, true, ""},
			{"agent unchanged", true, unchanged, true, ""},
		} {
			t.Run(string(format.format)+"/"+tt.name, func(t *testing.T) {
				f := newMemberFixture(t)
				manifest(t, f, caps, post)
				base := heldServer(t, f.srv)
				db := heldTestDB(t, f.srv)
				id := f.alice.ID
				if tt.agent {
					id = f.bot.ID
				}
				if _, err := f.srv.store.CreateHookWithFormat(ctx, "system", "hook-token", "", format.format, f.general.ID, id); err != nil {
					t.Fatal(err)
				}
				unknownStatus, unknownBody := callWith(t, base, "POST", "/v1/hooks/no-such-token", "", format.body)

				h := mustHold(t, base, "POST", "/v1/hooks/hook-token", "", format.body)
				tt.change(t, f, id)
				status, _, body := h.finish(t)

				want := 0
				if tt.posts {
					want = 1
					if status >= 300 {
						t.Errorf("held post with nothing changed = %d %s", status, body)
					}
				} else if status != http.StatusNotFound || status != unknownStatus || body != unknownBody {
					t.Errorf("held post after access was lost = %d %s, want the unknown token's %d %s", status, body, unknownStatus, unknownBody)
				}
				if got := countRows(t, db, "SELECT COUNT(*) FROM messages"); got != want {
					t.Errorf("messages = %d, want %d", got, want)
				}
				var denied []string
				for _, e := range f.audit(t) {
					if e.Action == "access_denied" {
						denied = append(denied, e.Actor+" "+e.Subject+" "+e.Detail)
					}
				}
				var wantDenied []string
				if tt.reason != "" {
					wantDenied = []string{fmt.Sprintf("principal:%d POST /v1/hooks/{token} capability=messages.post target=channel:%d reason=%s", id, f.general.ID, tt.reason)}
				}
				if !slices.Equal(denied, wantDenied) {
					t.Errorf("audited refusals = %q, want %q", denied, wantDenied)
				}
				if tt.agent && tt.posts {
					// The manifest allows two posts: the held one was one of them.
					if status, body := callWith(t, base, "POST", "/v1/hooks/hook-token", "", format.body); status >= 300 {
						t.Errorf("second post = %d %s, want it within the budget", status, body)
					}
					if status, _ := callWith(t, base, "POST", "/v1/hooks/hook-token", "", format.body); status != http.StatusTooManyRequests {
						t.Errorf("third post = %d, want 429", status)
					}
				}
			})
		}
	}
}

// TestHeldHookPostFollowsItsChannel renames the hook's channel while a post is
// held, and gives the old name to a new channel: the post lands in the channel
// the hook was made for, whose membership was checked, and not in the new one.
func TestHeldHookPostFollowsItsChannel(t *testing.T) {
	ctx := context.Background()
	f := newMemberFixture(t)
	base := heldServer(t, f.srv)
	db := heldTestDB(t, f.srv)
	if _, err := f.srv.store.CreateHook(ctx, "system", "hook-token", f.general.ID, f.alice.ID); err != nil {
		t.Fatal(err)
	}
	h := mustHold(t, base, "POST", "/v1/hooks/hook-token", "", `{"body":"held"}`)
	if _, err := f.srv.store.RenameChannel(ctx, "system", f.general.ID, f.general.Name, "renamed", time.Now()); err != nil {
		t.Fatal(err)
	}
	other, err := f.srv.store.CreateChannel(ctx, f.general.Name)
	if err != nil {
		t.Fatal(err)
	}
	if status, _, body := h.finish(t); status != http.StatusCreated {
		t.Errorf("held post after a rename = %d %s, want 201", status, body)
	}
	if n := countRows(t, db, "SELECT COUNT(*) FROM messages WHERE channel_id = ?", f.general.ID); n != 1 {
		t.Errorf("messages in the hook's channel = %d, want 1", n)
	}
	if n := countRows(t, db, "SELECT COUNT(*) FROM messages WHERE channel_id = ?", other.ID); n != 0 {
		t.Errorf("messages in the channel that took its name = %d, want none", n)
	}
}

// TestHeldDecisionAfterCredentialEndsFullChain is the rule 3 chain for issue
// #3426: request -> notify -> a held decision whose credential ends before
// its body does, refused -> resolve on a live credential -> notify -> audit.
// It runs for an ordinary approval and for one that gates an administrative
// action, which must not run on the refused decision either.
func TestHeldDecisionAfterCredentialEndsFullChain(t *testing.T) {
	ctx := context.Background()
	for _, gated := range []bool{false, true} {
		for _, end := range credentialEnds {
			kind := "ordinary"
			if gated {
				kind = "administrative action"
			}
			t.Run(kind+"/"+end.name, func(t *testing.T) {
				d := newDoorFixture(t, schema.PermManageMembers)
				base := heldServer(t, d.srv)

				// Request and notify.
				var id, requester int64
				option := "approve"
				if gated {
					id = d.submitGated(t, submitBody(schema.AdminActionDisableMember, principalTarget(d.alice.ID), "", "alice asked to leave"))
					requester, option = d.agent.ID, "run"
				} else {
					status, body := callWith(t, base, "POST", "/v1/approvals", d.aliceTok, createApprovalBody(1, 0))
					if status != http.StatusCreated {
						t.Fatalf("request = %d %s", status, body)
					}
					var created schema.CreateApprovalResponseV1
					if err := json.Unmarshal([]byte(body), &created); err != nil {
						t.Fatal(err)
					}
					id, requester = created.Approval.ID, d.alice.ID
				}
				d.waitNtfy(t, 1, "approval request")

				// The held decision is refused and leaves no trace on the approval.
				path := fmt.Sprintf("/v1/approvals/%d/decisions", id)
				decision := fmt.Sprintf(`{"option_id":%q,"reason":"held"}`, option)
				credID, tok := heldCredential(t, d.srv.store, d.root.ID)
				h := mustHold(t, base, "POST", path, tok, decision)
				end.end(t, d.srv.store, d.db, credID)
				if status, _, body := h.finish(t); status != http.StatusUnauthorized || !strings.Contains(body, `"unauthenticated"`) {
					t.Errorf("held decision after the credential was %s = %d %s, want 401", end.name, status, body)
				}
				if a, err := d.srv.store.ApprovalByID(ctx, id); err != nil || a.State != schema.ApprovalStatePending {
					t.Fatalf("approval after the refused decision = %s, %v; want pending", a.State, err)
				}
				if n := countRows(t, d.db, "SELECT COUNT(*) FROM approval_decisions WHERE approval_id = ?", id); n != 0 {
					t.Fatalf("decisions = %d, want none", n)
				}
				if gated {
					if rec := d.run(t, id, d.agentTok); rec.Code < 400 || d.aliceDisabled(t) {
						t.Fatalf("the undecided action ran: %d %s", rec.Code, rec.Body)
					}
				}

				// A live credential of the same person decides, and it resolves.
				status, body := callWith(t, base, "POST", path, d.rootTok, decision)
				if status != http.StatusOK {
					t.Fatalf("decision on a live credential = %d %s", status, body)
				}
				d.waitNtfy(t, 2, "approval resolution")
				if gated {
					if rec := d.run(t, id, d.agentTok); rec.Code != http.StatusOK || !d.aliceDisabled(t) {
						t.Fatalf("run after approval = %d %s", rec.Code, rec.Body)
					}
				}

				// Audit: one decision, by root, after the request.
				d.srv.approvals.Close() // flush the notification rows
				var chain []string
				for _, e := range d.audit(t) {
					if e.Subject != fmt.Sprintf("approval:%d", id) {
						continue
					}
					switch e.Action {
					case store.AuditApprovalCreated, approvals.AuditNotifySent, store.AuditDecisionCast, store.AuditApprovalResolved:
						chain = append(chain, e.Action+" "+e.Actor)
					}
				}
				want := []string{
					store.AuditApprovalCreated + fmt.Sprintf(" principal:%d", requester),
					approvals.AuditNotifySent + " system",
					store.AuditDecisionCast + fmt.Sprintf(" principal:%d", d.root.ID),
					store.AuditApprovalResolved + " system",
					approvals.AuditNotifySent + " system",
				}
				if !slices.Equal(chain, want) {
					t.Errorf("audit chain = %q, want %q", chain, want)
				}
			})
		}
	}
}

// TestDecisionCredentialEndsBeforeTheDecidingTransaction ends the credential
// after the whole body was read and the handler's own checks passed: the
// deciding transaction refuses it, so there is no moment left in which a
// dead credential decides.
func TestDecisionCredentialEndsBeforeTheDecidingTransaction(t *testing.T) {
	ctx := context.Background()
	for _, gated := range []bool{false, true} {
		for _, end := range credentialEnds {
			t.Run(fmt.Sprintf("gated=%v/%s", gated, end.name), func(t *testing.T) {
				d := newDoorFixture(t, schema.PermManageMembers)
				base := heldServer(t, d.srv)
				credID, tok := heldCredential(t, d.srv.store, d.root.ID)
				var id int64
				option := "approve"
				if gated {
					id, option = d.submitGated(t, submitBody(schema.AdminActionDisableMember, principalTarget(d.alice.ID), "", "x")), "run"
				} else {
					rec := d.do(t, "POST", "/v1/approvals", d.aliceTok, createApprovalBody(1, 0))
					id = decodeBody[schema.CreateApprovalResponseV1](t, rec).Approval.ID
				}
				d.srv.beforeDecide = func() { end.end(t, d.srv.store, d.db, credID) }
				status, body := callWith(t, base, "POST", fmt.Sprintf("/v1/approvals/%d/decisions", id), tok, fmt.Sprintf(`{"option_id":%q,"reason":"late"}`, option))
				if status != http.StatusUnauthorized || !strings.Contains(body, `"unauthenticated"`) {
					t.Errorf("decision = %d %s, want 401", status, body)
				}
				if a, err := d.srv.store.ApprovalByID(ctx, id); err != nil || a.State != schema.ApprovalStatePending {
					t.Errorf("approval = %s, %v; want pending", a.State, err)
				}
				if n := countRows(t, d.db, "SELECT COUNT(*) FROM approval_decisions WHERE approval_id = ?", id); n != 0 {
					t.Errorf("decisions = %d, want none", n)
				}
			})
		}
	}
}

// TestHeldDMWriteAfterCredentialEnds holds a private message and a private
// file: 401, and nothing stored. The store's own transaction refuses these too
// (withDMCredentialWrite), so this pins the answer, not only the body check.
func TestHeldDMWriteAfterCredentialEnds(t *testing.T) {
	for _, tt := range []struct{ name, path, body, count string }{
		{"message", "messages", `{"body":"held","client_nonce":"held"}`, "SELECT COUNT(*) FROM direct_messages"},
		{"file", "files?filename=held.txt", "held file", "SELECT COUNT(*) FROM dm_files"},
	} {
		for _, end := range credentialEnds {
			t.Run(tt.name+"/"+end.name, func(t *testing.T) {
				f := newDMFixture(t)
				f.srv.cfg.MaxUploadBytes = 1 << 20
				base := heldServer(t, f.srv)
				db := heldTestDB(t, f.srv)
				a, b := f.join(t), f.join(t)
				conv := f.mustOpen(t, a, b.p.ID)
				id := countRows(t, db, "SELECT id FROM credentials WHERE principal_id = ?", a.p.ID)
				h := mustHold(t, base, "POST", fmt.Sprintf("/v1/dms/%d/%s", conv.ID, tt.path), a.tok, tt.body)
				end.end(t, f.srv.store, db, int64(id))
				if status, _, body := h.finish(t); status != http.StatusUnauthorized {
					t.Errorf("held DM %s = %d %s, want 401", tt.name, status, body)
				}
				if n := countRows(t, db, tt.count); n != 0 {
					t.Errorf("rows = %d, want none", n)
				}
			})
		}
	}
}

// TestCredentialBody covers what the HTTP tests above cannot time: which reads
// ask, what a handler gets once the answer is no, and what the sender is told.
func TestCredentialBody(t *testing.T) {
	// parts yields one part per read and then EOF on a read of its own, as a
	// chunked body does.
	parts := func(p ...string) io.ReadCloser {
		rs := make([]io.Reader, len(p))
		for i := range p {
			rs[i] = strings.NewReader(p[i])
		}
		return io.NopCloser(io.MultiReader(rs...))
	}
	serve := func(b *credentialBody, h http.HandlerFunc) *httptest.ResponseRecorder {
		b.refuse = func(w http.ResponseWriter) {
			if b.err != nil {
				writeInternalError(w)
				return
			}
			writeUnauthenticated(w)
		}
		rec := httptest.NewRecorder()
		w := &credentialBodyWriter{ResponseWriter: rec, body: b}
		h(w, &http.Request{Body: b, Header: http.Header{}})
		w.finish()
		return rec
	}

	t.Run("a value complete before the end of the body is withheld", func(t *testing.T) {
		calls := 0
		b := &credentialBody{ReadCloser: parts(`{"a":`, `1}`, " "), live: func() (bool, error) { calls++; return calls < 2, nil }}
		ran := false
		rec := serve(b, func(w http.ResponseWriter, r *http.Request) {
			var v map[string]int
			// A handler that decodes one value and does not look further.
			if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
				writeError(w, http.StatusBadRequest, "invalid_request", "bad")
				return
			}
			ran = true
		})
		if ran || rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "invalid_request") {
			t.Errorf("ran = %v, answer = %d %s; want the 401 alone", ran, rec.Code, rec.Body)
		}
	})
	t.Run("a handler that answers nothing is answered for", func(t *testing.T) {
		b := &credentialBody{ReadCloser: parts("x"), live: func() (bool, error) { return false, nil }}
		if rec := serve(b, func(_ http.ResponseWriter, r *http.Request) { _, _ = io.ReadAll(r.Body) }); rec.Code != http.StatusUnauthorized {
			t.Errorf("status = %d, want 401", rec.Code)
		}
	})
	t.Run("a store failure refuses with 500", func(t *testing.T) {
		b := &credentialBody{ReadCloser: parts("x"), live: func() (bool, error) { return true, io.ErrClosedPipe }}
		rec := serve(b, func(w http.ResponseWriter, r *http.Request) {
			if data, err := io.ReadAll(r.Body); err == nil || len(data) != 0 {
				t.Errorf("read %q, %v; want nothing and an error", data, err)
			}
			w.WriteHeader(http.StatusNoContent)
		})
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("status = %d, want 500", rec.Code)
		}
	})
	t.Run("a refused body stays refused", func(t *testing.T) {
		live := false
		b := &credentialBody{ReadCloser: parts("one", "two"), live: func() (bool, error) { return live, nil }}
		for range 2 {
			if n, err := b.Read(make([]byte, 8)); n != 0 || err == nil {
				t.Errorf("Read = %d, %v; want 0 and an error", n, err)
			}
			live = true
		}
	})
	t.Run("an upload asks seldom, and always at its end", func(t *testing.T) {
		calls, last := 0, 0
		const size = 64 << 20
		b := &credentialBody{ReadCloser: io.NopCloser(io.LimitReader(zeros{}, size)), live: func() (bool, error) { calls++; return true, nil }}
		buf := make([]byte, 32<<10)
		start := time.Now()
		for {
			last = calls
			if _, err := b.Read(buf); err != nil {
				break
			}
		}
		most := bodyRecheckEveryRead/len(buf) + int(time.Since(start)/bodyRecheckInterval) + 3
		if calls > most || calls != last+1 || b.read != size {
			t.Errorf("%d checks (at most %d), %d at the end, %d bytes; want the last read checked", calls, most, calls-last, b.read)
		}
	})
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// BenchmarkHeldBodyRecheck measures what asking again costs an ordinary
// request, whose body came with its headers: the check alone, and a whole
// message post around it.
func BenchmarkHeldBodyRecheck(b *testing.B) {
	st, err := store.Open(context.Background(), b.TempDir()+"/conch.db")
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	ctx := context.Background()
	root, _, tok, err := st.BootstrapOperator(ctx, "root")
	if err != nil {
		b.Fatal(err)
	}
	ch, err := st.CreateChannel(ctx, "general")
	if err != nil {
		b.Fatal(err)
	}
	if _, err := st.AddChannelMember(ctx, "system", ch.ID, root.ID, 0); err != nil {
		b.Fatal(err)
	}
	h := New(Config{AuthMode: AuthRequired, DataDir: b.TempDir()}, st).Handler()
	_, cred, err := st.ResolveRequestCredential(ctx, tok)
	if err != nil {
		b.Fatal(err)
	}
	b.Run("check", func(b *testing.B) {
		for b.Loop() {
			if live, err := st.RequestCredentialLive(ctx, cred); err != nil || !live {
				b.Fatal(live, err)
			}
		}
	})
	b.Run("post", func(b *testing.B) {
		for b.Loop() {
			req := httptest.NewRequest("POST", "/v1/channels/general/messages", strings.NewReader(`{"body":"hello"}`))
			req.Header.Set("Authorization", "Bearer "+tok)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusCreated {
				b.Fatal(rec.Code, rec.Body)
			}
		}
	})
}
