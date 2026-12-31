package communities

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/njdaniel/conch/e2e/bench/benchwire"
	"github.com/njdaniel/conch/e2e/internal/routetable"
	"github.com/njdaniel/conch/internal/cellhost"
	"github.com/njdaniel/conch/internal/mcpclient"
	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/pkg/schema"
)

// The P2 rows (issue #3289). Each is the P2 form of a row of 04 §4.4 (or
// 08's B-4): cell-local credentials, under /c/<slug>/ only.

// covered is every row this suite runs, with the test that runs it; the
// coverage test holds it, and pending.go, to the full list.
var covered = []struct {
	id, form, test string
}{
	{"I-1", "P2: bravo's owner, member and agent reading alpha by name and id: 401, byte for byte a never-issued credential's", "TestRowsCrossCellCredentials"},
	{"I-1", "the same, against the cellhostd binary", "TestRowsCrossCellCredentialsCellhostd"},
	{"I-2", "P2: the same people writing to alpha, on every write route: 401 as unknown, nothing written", "TestRowsCrossCellCredentials"},
	{"I-2", "P2: bravo's path and body secrets on every alpha route that takes no credential: byte for byte a never-issued one, and still good in bravo", "TestRowsCrossCellSecrets"},
	{"I-4", "P2: bravo's agent credential on /c/alpha/mcp and /c/alpha/v1/...: 401 as unknown", "TestRowsCrossCellCredentials"},
	{"I-6", "P2: bravo's sockets while alpha is active: no alpha frame or marker; alpha's socket ticket refused in bravo", "TestRowI6Sockets"},
	{"I-6", "P2: bravo's socket ticket on every alpha route that takes one: byte for byte a never-issued one, and still good in bravo", "TestRowI6Tickets"},
	{"I-10", "P2: the same bytes as file 1 in each; bravo's credential on alpha's file is a 401; bravo's expiry leaves alpha's blob", "TestRowI10Files"},
	{"I-13", "P2: bravo's owner on alpha's settings, members and act-as routes: 401 as unknown", "TestRowsCrossCellCredentials"},
	{"I-14", "P2: the approval chain in each community only (#3283)", "TestApprovalChainAcrossCommunities"},
	{"I-14", "P2: bravo's people deciding alpha's approval 1: 401 as unknown, nothing written", "TestRowsCrossCellCredentials"},
	{"I-23", "functional: alpha floods, and every bravo operation is admitted", "TestRowI23Flood"},
	{"I-24", "metrics and logs carry community ids only", "TestRowI24MetricsAndLogs"},
	{"I-24", "the same for all the cellhostd binary writes, over the directories it makes itself: serving, and with a cell that cannot be opened", "TestRowI24Cellhostd"},
	{"B-4", "failure isolation: a corrupt database, a failed migration and a missing directory quarantine only their own cell; refusals identical", "TestRowB4FailureIsolation"},
}

// repoRoot is the repository, from this package's directory.
const repoRoot = "../.."

// probe is one request of the route sweep.
type probe struct {
	route        string // the route table's pattern
	method, path string // path below /c/<slug>
	exempt       bool
}

// exemptPattern finds the routes of routes.go that take no credential.
var exemptPattern = regexp.MustCompile(`"((?:(?:GET|POST|PUT|DELETE|PATCH|HEAD) )?/[^"]*)",\s*(?:access:\s*)?accessExempt\b`)

// sweep is one probe per route of internal/server's table, and for a route
// that names a channel (as {channel}, or as /channels/{id}), one by name
// ("general") and one by id (1): every other id-shaped segment is 1, which is a real object in every cell.
func sweep(t *testing.T) []probe {
	t.Helper()
	routes, err := routetable.Read(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(filepath.Join(repoRoot, "internal", "server", "routes.go"))
	if err != nil {
		t.Fatal(err)
	}
	exempt := map[string]bool{}
	for _, m := range exemptPattern.FindAllStringSubmatch(string(src), -1) {
		exempt[m[1]] = true
	}
	if !exempt["/mcp"] || !exempt["POST /v1/login"] {
		t.Fatalf("the exempt routes of routes.go were not found: %v", exempt)
	}
	var out []probe
	for _, r := range routes {
		method, path, ok := strings.Cut(r.Text, " ")
		if !ok {
			method, path = "POST", r.Text
		}
		variants := []string{path}
		for _, seg := range []string{"{channel}", "/channels/{id}"} {
			if strings.Contains(path, seg) {
				named := strings.Replace(seg, seg[strings.Index(seg, "{"):], "general", 1)
				variants = []string{strings.ReplaceAll(path, seg, named), strings.ReplaceAll(path, seg, strings.Replace(named, "general", "1", 1))}
			}
		}
		for _, v := range variants {
			segs := strings.Split(v, "/")
			for i, s := range segs {
				if strings.HasPrefix(s, "{") {
					segs[i] = "1"
				}
			}
			out = append(out, probe{route: r.Text, method: method, path: strings.Join(segs, "/"), exempt: exempt[r.Text]})
		}
	}
	if len(out) < 200 {
		t.Fatalf("the route sweep has %d probes; the table was not read", len(out))
	}
	return out
}

// send is one probe under /c/<slug> on base, with token as its bearer.
func (p probe) send(t *testing.T, base, slug, token string) answer {
	t.Helper()
	path := "/c/" + slug + p.path
	switch {
	case p.path == "/mcp":
		return call(t, base, p.method, path, token, "application/json",
			strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"communities-e2e","version":"1"}}}`),
			"Accept", "application/json, text/event-stream")
	case strings.HasSuffix(p.path, "/ws"):
		return call(t, base, p.method, path, token, "", nil, upgradeHeaders...)
	case p.method == "GET" || p.method == "DELETE" || p.method == "HEAD":
		return call(t, base, p.method, path, token, "", nil)
	default:
		return call(t, base, p.method, path, token, "application/json", strings.NewReader("{}"))
	}
}

// upgradeHeaders make a request a WebSocket handshake.
var upgradeHeaders = []string{"Upgrade", "websocket", "Connection", "Upgrade", "Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==", "Sec-WebSocket-Version", "13"}

// crossCellCredentials is rows I-1, I-2, I-4, I-13 and I-14's decide half in
// their P2 form, on every route of the table under /c/<a.slug>/: each of b's
// credentials (owner, member, agent) gets byte for byte the answer of a
// credential no community issued, and on every authenticated route and on
// /mcp that answer is a 401. Then nothing of a changed: its message 1, its
// approval 1 and its audit log are as they were.
func crossCellCredentials(t *testing.T, base string, a, b cell) {
	t.Helper()
	// Positive controls: each cell's own credentials work, so the 401s
	// below are about whose credential it is.
	for _, c := range []cell{a, b} {
		// The agent too, so I-4's 401 cannot pass on a dead agent token.
		for _, who := range []struct{ name, token string }{{"owner", c.owner}, {"member", c.member}, {"agent", c.agent}} {
			if got := call(t, base, "GET", "/c/"+c.slug+"/v1/channels/general/messages", who.token, "", nil); got.status != http.StatusOK || !strings.Contains(got.body, c.marker) {
				t.Fatalf("%s's own %s credential on its general = %s", c.slug, who.name, got)
			}
		}
	}
	before := snapshot(t, base, a)

	ghost := neverIssued(t)
	refused := 0
	for _, p := range sweep(t) {
		if p.exempt && p.path != "/mcp" {
			// The route takes no credential (sign-in, invites, health), so
			// whose credential is sent cannot change its answer; its
			// anonymous answers under /c/ are I-34's, in P3. /mcp checks its
			// own bearer and is swept.
			continue
		}
		want := p.send(t, base, a.slug, ghost)
		if want.status != http.StatusUnauthorized {
			t.Errorf("%s %s with a never-issued credential = %s, want 401", p.method, p.path, want)
			continue
		}
		refused++
		for _, who := range []struct{ name, token string }{
			{b.slug + "'s owner", b.owner}, {b.slug + "'s member", b.member}, {b.slug + "'s agent", b.agent},
		} {
			got := p.send(t, base, a.slug, who.token)
			if !got.same(want) {
				t.Errorf("%s %s on %s as %s:\n got %s\nwant %s (a never-issued credential's)", p.method, p.path, a.slug, who.name, got, want)
			}
			if l := leaks(got.body+headerText(got.header), a); len(l) > 0 {
				t.Errorf("%s %s as %s holds %s's %q", p.method, p.path, who.name, a.slug, l)
			}
		}
	}
	t.Logf("%d probes refused alike under /c/%s/", refused, a.slug)
	if after := snapshot(t, base, a); after != before {
		t.Errorf("%s changed under %s's credentials:\nbefore %s\n after %s", a.slug, b.slug, before, after)
	}
}

// snapshot is what of c a write would change: general's messages, approval
// 1, the channel list and the audit log, as c's owner reads them.
func snapshot(t *testing.T, base string, c cell) string {
	t.Helper()
	var b strings.Builder
	for _, path := range []string{"/v1/channels/general/messages", "/v1/approvals/1", "/v1/channels", "/v1/audit"} {
		got := call(t, base, "GET", "/c/"+c.slug+path, c.owner, "", nil)
		if got.status != http.StatusOK {
			t.Fatalf("%s %s = %s", c.slug, path, got)
		}
		body := got.body
		if path == "/v1/audit" {
			// Reading the audit log audits the read: drop those rows,
			// which are this snapshot's own.
			var kept []string
			for _, line := range strings.Split(body, "\n") {
				if !strings.Contains(line, `"action":"audit_exported"`) {
					kept = append(kept, line)
				}
			}
			body = strings.Join(kept, "\n")
		}
		fmt.Fprintf(&b, "%s: %s\n", path, body)
	}
	return b.String()
}

// TestRowsCrossCellCredentials: I-1, I-2, I-4, I-13 and I-14 (decide), P2
// form, both ways round, in the in-process host.
func TestRowsCrossCellCredentials(t *testing.T) {
	w := newWorld(t, worldOptions{})
	crossCellCredentials(t, w.url, w.alpha, w.bravo)
	crossCellCredentials(t, w.url, w.bravo, w.alpha)
}

// TestRowsCrossCellCredentialsCellhostd: the same rows against the cellhostd
// binary (#3282) over the colliding world, so the binary the benchmarks and
// the P2 runs use is held to them too.
func TestRowsCrossCellCredentialsCellhostd(t *testing.T) {
	base, c00, c01 := runCellhostd(t)
	crossCellCredentials(t, base, c00, c01)
	crossCellCredentials(t, base, c01, c00)
	// Its refusal of an unknown slug and of every root path is the host's
	// one 404.
	unknown := call(t, base, "GET", "/c/zulu/v1/channels", c00.owner, "", nil)
	if unknown.status != http.StatusNotFound || unknown.body != notFoundBody {
		t.Errorf("cellhostd unknown slug = %s", unknown)
	}
	if root := call(t, base, "GET", "/v1/channels", c00.owner, "", nil); !root.same(unknown) {
		t.Errorf("cellhostd root path = %s, want the unknown slug's %s", root, unknown)
	}
}

// notFoundBody is the host's one refusal body (10 §10.2.5).
const notFoundBody = `{"code":"not_found","message":"not found"}` + "\n"

// busyBody is admission's one refusal body (10 §10.3.5).
const busyBody = `{"code":"server_busy","message":"the server is busy; retry shortly","retry_after_seconds":1}` + "\n"

// frames collects what one socket was sent.
type frames struct {
	what string
	mu   sync.Mutex
	got  []string
	done chan struct{}
}

func (f *frames) all() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.got)
}

func (f *frames) holds(s string) bool {
	return slices.ContainsFunc(f.all(), func(fr string) bool { return strings.Contains(fr, s) })
}

// listen dials path on base with token (as a bearer, or as ?ticket= when
// ticket is set) and reads every frame until the test ends.
func listen(t *testing.T, base, what, path, token string, ticket bool) *frames {
	t.Helper()
	u := "ws" + strings.TrimPrefix(base, "http") + path
	opts := &websocket.DialOptions{}
	if ticket {
		u += "&ticket=" + url.QueryEscape(token)
	} else {
		opts.HTTPHeader = http.Header{"Authorization": {"Bearer " + token}}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, u, opts) //nolint:bodyclose // upgraded
	if err != nil {
		t.Fatalf("dial %s: %v", what, err)
	}
	conn.SetReadLimit(1 << 20)
	f := &frames{what: what, done: make(chan struct{})}
	rctx, rcancel := context.WithCancel(context.Background())
	go func() {
		defer close(f.done)
		for {
			_, raw, err := conn.Read(rctx)
			if err != nil {
				return
			}
			f.mu.Lock()
			f.got = append(f.got, string(raw))
			f.mu.Unlock()
		}
	}()
	t.Cleanup(func() { rcancel(); _ = conn.CloseNow(); <-f.done })
	return f
}

// ticketFor is a socket ticket of c's credential token.
func ticketFor(t *testing.T, base string, c cell, token string) string {
	t.Helper()
	got := call(t, base, "POST", "/c/"+c.slug+"/v1/ws-tickets", token, "", nil)
	if got.status != http.StatusCreated {
		t.Fatalf("%s ws-ticket = %s", c.slug, got)
	}
	var tk schema.WSTicketV1
	if err := json.Unmarshal([]byte(got.body), &tk); err != nil {
		t.Fatal(err)
	}
	return tk.Ticket
}

// TestRowI6Sockets: I-6, P2 form. Bravo's people hold every kind of socket
// in bravo while alpha is busy (posts by its owner, its member and its agent
// over MCP, an upload, an approval); bravo's sockets get bravo's frames and
// none holds a byte of alpha's markers, names or credentials. A socket
// ticket alpha issued is refused in bravo byte for byte as a ticket nobody
// issued, and is still good in alpha afterwards (the refusal did not spend
// it).
func TestRowI6Sockets(t *testing.T) {
	w := newWorld(t, worldOptions{})
	a, b := w.alpha, w.bravo
	bravoTicket := ticketFor(t, w.url, b, b.member)
	socks := []*frames{
		listen(t, w.url, "bravo owner v2", "/c/bravo/v2/ws?channel=general", b.owner, false),
		listen(t, w.url, "bravo member v2 (ticket)", "/c/bravo/v2/ws?channel=general", bravoTicket, true),
		listen(t, w.url, "bravo owner v1", "/c/bravo/v1/ws?channel=general", b.owner, false),
		listen(t, w.url, "bravo agent v2", "/c/bravo/v2/ws?channel=general", b.agent, false),
		listen(t, w.url, "bravo owner events", "/c/bravo/v1/events/ws?channel=general", b.owner, false),
		listen(t, w.url, "bravo owner person events", "/c/bravo/v1/events/person/ws", b.owner, false),
	}
	// Bravo's message sockets, which must see bravo's own sentinel.
	messageSocks := socks[:4]
	alphaSock := listen(t, w.url, "alpha owner v2", "/c/alpha/v2/ws?channel=general", a.owner, false)

	// Alpha's activity, every bit of it carrying alpha's marker.
	for _, tok := range []string{a.owner, a.member} {
		if got := call(t, w.url, "POST", "/c/alpha/v2/channels/general/messages", tok, "application/json",
			strings.NewReader(fmt.Sprintf(`{"body":%q}`, "busy alpha "+a.marker))); got.status != http.StatusCreated {
			t.Fatalf("alpha post = %s", got)
		}
	}
	agent := mcpclient.New(w.url+"/c/alpha", a.agent)
	ctx := context.Background()
	if err := agent.Initialize(ctx, "communities-e2e"); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.PostMessage(ctx, "general", "agent says "+a.marker); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.RequestApproval(ctx, schema.CreateApprovalRequestV1{
		RequesterID: 2, ChannelID: 1, Title: "alpha " + a.marker, Body: a.marker,
		Options: []schema.Option{
			{ID: "approve", Label: "Approve", Kind: schema.OptionKindApprove},
			{ID: "reject", Label: "Reject", Kind: schema.OptionKindReject},
		},
		Deadline: schema.NewTimestamp(time.Now().Add(time.Hour)), Quorum: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if got := call(t, w.url, "POST", "/c/alpha/v2/channels/general/files?filename="+url.QueryEscape(a.marker+".txt"), a.owner, "text/plain",
		strings.NewReader(a.marker)); got.status != http.StatusCreated {
		t.Fatalf("alpha upload = %s", got)
	}
	waitFor(t, "alpha's own socket sees alpha's activity", func() bool { return alphaSock.holds("agent says " + a.marker) })

	// Then bravo's sentinel: once each message socket has it, every frame
	// alpha's activity could have caused has been sent.
	sentinel := "bravo sentinel " + randHex(t, 4)
	if got := call(t, w.url, "POST", "/c/bravo/v2/channels/general/messages", b.owner, "application/json",
		strings.NewReader(fmt.Sprintf(`{"body":%q}`, sentinel))); got.status != http.StatusCreated {
		t.Fatalf("bravo post = %s", got)
	}
	for _, s := range messageSocks {
		waitFor(t, s.what+" sees bravo's sentinel", func() bool { return s.holds(sentinel) })
	}
	time.Sleep(200 * time.Millisecond)
	for _, s := range socks {
		for _, fr := range s.all() {
			if l := leaks(fr, a); len(l) > 0 {
				t.Errorf("%s got a frame holding alpha's %q: %s", s.what, l, fr)
			}
		}
	}

	// Alpha's ticket in bravo: the same refusal as a ticket nobody issued.
	alphaTicket := ticketFor(t, w.url, a, a.member)
	cross := call(t, w.url, "GET", "/c/bravo/v2/ws?channel=general&ticket="+url.QueryEscape(alphaTicket), "", "", nil, upgradeHeaders...)
	ghost := call(t, w.url, "GET", "/c/bravo/v2/ws?channel=general&ticket="+url.QueryEscape(neverIssuedTicket(t)), "", "", nil, upgradeHeaders...)
	if cross.status != http.StatusUnauthorized || !cross.same(ghost) {
		t.Errorf("alpha's ticket in bravo:\n got %s\nwant 401 and %s (a never-issued ticket's)", cross, ghost)
	}
	back := listen(t, w.url, "alpha member v2 (ticket)", "/c/alpha/v2/ws?channel=general", alphaTicket, true)
	if got := call(t, w.url, "POST", "/c/alpha/v2/channels/general/messages", a.owner, "application/json", strings.NewReader(`{"body":"ticket check"}`)); got.status != http.StatusCreated {
		t.Fatalf("alpha post = %s", got)
	}
	waitFor(t, "alpha's ticket opens alpha's socket", func() bool { return back.holds("ticket check") })
}

// fileID is the id of an upload's 201.
func fileID(t *testing.T, got answer) int64 {
	t.Helper()
	if got.status != http.StatusCreated {
		t.Fatalf("upload = %s", got)
	}
	var f schema.FileV1
	if err := json.Unmarshal([]byte(got.body), &f); err != nil {
		t.Fatal(err)
	}
	return f.ID
}

// TestRowI10Files: I-10, P2 form. The same bytes uploaded to each community
// are file 1 in each; bravo's credentials on alpha's file 1 are refused as a
// never-issued credential is; and when bravo's copy expires (its row is made
// two hours old while the cell is stopped, bravo's pending uploads live an
// hour, and the sweep runs when the cell starts), bravo's file 1 is gone and
// its blob removed while alpha's file 1 is still served, byte for byte.
func TestRowI10Files(t *testing.T) {
	w := newWorld(t, worldOptions{config: func(slug string, cfg *server.Config) {
		if slug == bravoSeed.slug {
			cfg.PendingUploadTTL = time.Hour
		}
	}})
	a, b := w.alpha, w.bravo
	for _, c := range []cell{a, b} {
		got := call(t, w.url, "POST", "/c/"+c.slug+"/v2/channels/general/files?filename=same.txt", c.owner, "text/plain", strings.NewReader(sameFileBytes))
		if id := fileID(t, got); id != 1 {
			t.Fatalf("%s's upload is file %d; the world needs colliding file 1", c.slug, id)
		}
	}
	for _, path := range []string{"/c/alpha/v2/files/1", "/c/alpha/v2/files/1/meta"} {
		want := call(t, w.url, "GET", path, neverIssued(t), "", nil)
		for _, tok := range []string{b.owner, b.member, b.agent} {
			if got := call(t, w.url, "GET", path, tok, "", nil); got.status != http.StatusUnauthorized || !got.same(want) {
				t.Errorf("GET %s with a bravo credential:\n got %s\nwant 401 and %s", path, got, want)
			}
		}
	}
	blobs := func(c cell) int {
		n := 0
		_ = filepath.WalkDir(filepath.Join(c.dir, "files"), func(_ string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				n++
			}
			return nil
		})
		return n
	}
	if blobs(a) != 1 || blobs(b) != 1 {
		t.Fatalf("blobs before the expiry: alpha %d, bravo %d; want one each", blobs(a), blobs(b))
	}

	ctx := context.Background()
	if err := w.Stop(ctx, b.id); err != nil {
		t.Fatal(err)
	}
	backdateUpload(t, b.dir, 2*time.Hour)
	if err := w.Start(ctx, b.id); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "bravo is active again", func() bool { s, _ := w.CellStatus(b.id); return s.State == cellhost.StateActive })
	waitFor(t, "bravo's file 1 has expired", func() bool {
		return call(t, w.url, "GET", "/c/bravo/v2/files/1", b.owner, "", nil).status == http.StatusNotFound
	})
	waitFor(t, "bravo's blob is removed", func() bool { return blobs(b) == 0 })
	if got := call(t, w.url, "GET", "/c/alpha/v2/files/1", a.owner, "", nil); got.status != http.StatusOK || got.body != sameFileBytes {
		t.Errorf("alpha's file 1 after bravo's expiry = %s, want its bytes", got)
	}
	if blobs(a) != 1 {
		t.Errorf("alpha has %d blobs after bravo's expiry, want 1", blobs(a))
	}
}

// backdateUpload makes file 1 of the stopped cell in dir older by age. A short
// lifetime instead would race the sweep of the cell's first start, which may
// run after the upload.
func backdateUpload(t *testing.T, dir string, age time.Duration) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "conch.db"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := db.Exec("UPDATE files SET created_at = created_at - ? WHERE id = 1", age.Milliseconds())
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("made %d uploads older (%v), want file 1", n, err)
	}
}

// TestRowI23Flood: I-23, functional form, admission on. Alpha floods its
// general with posts from 48 clients at once, over a host budget of 8
// slots; meanwhile bravo's people do a round of ordinary work (read, post,
// upload, fetch, an approval, MCP, a socket) three times over, and every one
// of bravo's operations is admitted and answered as it would be on a quiet
// host. Every refusal alpha gets is admission's one 503, byte for byte. The
// margin half of the row (alpha within B-3's) is #3290's.
func TestRowI23Flood(t *testing.T) {
	w := newWorld(t, worldOptions{host: cellhost.Options{Admission: cellhost.AdmissionOptions{InFlight: 8, Queued: 16}}})
	a, b := w.alpha, w.bravo
	sock := listen(t, w.url, "bravo owner v2", "/c/bravo/v2/ws?channel=general", b.owner, false)

	stop := make(chan struct{})
	var stopOnce sync.Once
	stopFlood := func() { stopOnce.Do(func() { close(stop) }) }
	var flood sync.WaitGroup
	t.Cleanup(func() { stopFlood(); flood.Wait() })
	var refusals, other, posted atomic.Int64
	var badRefusal, floodErr atomic.Value
	// The flood's own client, keeping a connection per flooder, so 48
	// goroutines reuse their connections rather than open a new loopback
	// connection per request (and pile up TIME_WAIT under -race).
	floodClient := &http.Client{Transport: &http.Transport{MaxIdleConns: 64, MaxIdleConnsPerHost: 64}}
	t.Cleanup(floodClient.CloseIdleConnections)
	for i := 0; i < 48; i++ {
		flood.Add(1)
		go func() {
			defer flood.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				req, _ := http.NewRequest("POST", w.url+"/c/alpha/v1/channels/general/messages", strings.NewReader(`{"body":"flood"}`))
				req.Header.Set("Authorization", "Bearer "+a.owner)
				req.Header.Set("Content-Type", "application/json")
				resp, err := floodClient.Do(req)
				if err != nil {
					select {
					case <-stop: // the flood was stopped: expected
					default:
						floodErr.Store(err.Error())
					}
					return
				}
				body, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				switch resp.StatusCode {
				case http.StatusCreated:
					posted.Add(1)
				case http.StatusServiceUnavailable:
					refusals.Add(1)
					if string(body) != busyBody || resp.Header.Get("Retry-After") != "1" || resp.Header.Get("Conch-Community") != "" {
						badRefusal.Store(fmt.Sprintf("%v %q", resp.Header, body))
					}
				default:
					other.Add(1)
				}
			}
		}()
	}
	// Let the flood take every slot before bravo arrives.
	waitFor(t, "alpha's flood is under way", func() bool { return posted.Load()+refusals.Load() > 50 })

	ctx := context.Background()
	agent := mcpclient.New(w.url+"/c/bravo", b.agent)
	for round := 0; round < 3; round++ {
		ops := []struct {
			what                      string
			method, path, token, kind string
			body                      string
			want                      int
		}{
			{"list channels", "GET", "/v1/channels", b.member, "", "", http.StatusOK},
			{"read general", "GET", "/v1/channels/general/messages", b.member, "", "", http.StatusOK},
			{"post", "POST", "/v2/channels/general/messages", b.member, "application/json", fmt.Sprintf(`{"body":"bravo round %d"}`, round), http.StatusCreated},
			{"upload", "POST", fmt.Sprintf("/v2/channels/general/files?filename=r%d.txt", round), b.owner, "text/plain", "bravo bytes", http.StatusCreated},
			{"fetch file 1", "GET", "/v2/files/1", b.owner, "", "", http.StatusOK},
			{"read approval 1", "GET", "/v1/approvals/1", b.owner, "", "", http.StatusOK},
			{"list approvals", "GET", "/v1/approvals", b.owner, "", "", http.StatusOK},
			{"ticket", "POST", "/v1/ws-tickets", b.owner, "", "", http.StatusCreated},
		}
		for _, op := range ops {
			var body io.Reader
			if op.body != "" {
				body = strings.NewReader(op.body)
			}
			if got := call(t, w.url, op.method, "/c/bravo"+op.path, op.token, op.kind, body); got.status != op.want {
				t.Errorf("round %d, bravo %s during alpha's flood = %s, want %d", round, op.what, got, op.want)
			}
		}
		if err := agent.Initialize(ctx, "communities-e2e"); err != nil {
			t.Errorf("round %d, bravo's agent initialize during the flood: %v", round, err)
		} else if _, err := agent.ReadChannel(ctx, "general", 0, 10); err != nil {
			t.Errorf("round %d, bravo's agent read_channel during the flood: %v", round, err)
		}
		want := fmt.Sprintf("bravo round %d", round)
		waitFor(t, "bravo's socket gets "+want, func() bool { return sock.holds(want) })
	}
	stopFlood()
	flood.Wait()
	floodClient.CloseIdleConnections()
	if v := floodErr.Load(); v != nil {
		t.Errorf("an alpha flood request failed before the flood was stopped: %s", v)
	}
	if v := badRefusal.Load(); v != nil {
		t.Errorf("an alpha refusal was not admission's one 503: %s", v)
	}
	if n := other.Load(); n != 0 {
		t.Errorf("%d of alpha's flood requests got neither 201 nor 503", n)
	}
	t.Logf("alpha's flood: %d posted, %d refused", posted.Load(), refusals.Load())
}

// logCapture is the process's slog output while a test runs.
type logCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logCapture) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logCapture) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// captureLogs sends slog's default logger to a buffer until the test ends.
// The host and its cells log through it (each Server, and the host's
// quarantine lines). Called before the world is made, its restore runs
// after the world has stopped.
func captureLogs(t *testing.T) *logCapture {
	t.Helper()
	l := &logCapture{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return l
}

// TestRowI24MetricsAndLogs: I-24 (T19). With traffic in both communities
// (posts, uploads, refused credentials, a socket, an approval), a third cell
// quarantined at start, and a stop and start of bravo, every conch_ series of
// the host's one registry is labelled with a cell's opaque id, and neither
// the metrics nor any log line holds a slug, an owner's name, a marker or a
// credential. The quarantine's log line names its cell by id.
func TestRowI24MetricsAndLogs(t *testing.T) {
	logs := captureLogs(t)
	quarantined := cellhost.CellSpec{ID: cellIDOf("charlie"), Slug: "charlie", Dir: filepath.Join(t.TempDir(), string(cellIDOf("charlie"))), Config: cellConfig()}
	w := newWorld(t, worldOptions{extra: []cellhost.CellSpec{quarantined}})
	waitFor(t, "charlie is quarantined", func() bool {
		s, _ := w.CellStatus(quarantined.ID)
		return s.State == cellhost.StateQuarantined
	})
	ghost := neverIssued(t)
	for _, c := range []cell{w.alpha, w.bravo} {
		other := w.bravo
		if c.slug == other.slug {
			other = w.alpha
		}
		sock := listen(t, w.url, c.slug+" v2", "/c/"+c.slug+"/v2/ws?channel=general", c.owner, false)
		if got := call(t, w.url, "POST", "/c/"+c.slug+"/v2/channels/general/messages", c.member, "application/json",
			strings.NewReader(fmt.Sprintf(`{"body":%q}`, "metrics "+c.marker))); got.status != http.StatusCreated {
			t.Fatalf("%s post = %s", c.slug, got)
		}
		waitFor(t, c.slug+"'s socket gets the post", func() bool { return sock.holds("metrics " + c.marker) })
		fileID(t, call(t, w.url, "POST", "/c/"+c.slug+"/v2/channels/general/files?filename=m.txt", c.owner, "text/plain", strings.NewReader(c.marker)))
		for _, tok := range []string{ghost, other.owner, "not-a-credential"} {
			if got := call(t, w.url, "GET", "/c/"+c.slug+"/v1/channels", tok, "", nil); got.status != http.StatusUnauthorized {
				t.Fatalf("%s with a bad credential = %s", c.slug, got)
			}
		}
		if got := call(t, w.url, "POST", "/c/"+c.slug+"/v1/login", "", "application/json",
			strings.NewReader(fmt.Sprintf(`{"name":%q,"password":"wrong password"}`, c.ownerName))); got.status/100 != 4 {
			t.Fatalf("%s bad login = %s", c.slug, got)
		}
	}
	ctx := context.Background()
	if err := w.Stop(ctx, w.bravo.id); err != nil {
		t.Fatal(err)
	}
	if err := w.Start(ctx, w.bravo.id); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "bravo is active again", func() bool { s, _ := w.CellStatus(w.bravo.id); return s.State == cellhost.StateActive })

	rec := httptest.NewRecorder()
	w.MetricsHandler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/metrics = %d", rec.Code)
	}
	metrics := rec.Body.String()
	ids := map[string]bool{string(w.alpha.id): true, string(w.bravo.id): true, string(quarantined.ID): true}
	community := regexp.MustCompile(`community="([^"]*)"`)
	seen := map[string]bool{}
	for _, line := range strings.Split(metrics, "\n") {
		if strings.HasPrefix(line, "#") || !strings.HasPrefix(line, "conch_") {
			continue
		}
		m := community.FindStringSubmatch(line)
		if m == nil || !ids[m[1]] {
			t.Errorf("a series without a cell's id: %s", line)
			continue
		}
		seen[m[1]] = true
	}
	for id := range ids {
		if !seen[id] {
			t.Errorf("no series for cell %s", id)
		}
	}

	forbidden := []string{"alpha", "bravo", "charlie", "/c/"}
	for _, c := range []cell{w.alpha, w.bravo} {
		forbidden = append(forbidden, c.secrets()...)
	}
	w.stop()
	logText := logs.String()
	for _, s := range forbidden {
		if strings.Contains(metrics, s) {
			t.Errorf("the metrics hold %q", s)
		}
		if strings.Contains(logText, s) {
			for _, line := range strings.Split(logText, "\n") {
				if strings.Contains(line, s) {
					t.Errorf("a log line holds %q: %s", s, line)
				}
			}
		}
	}
	if !strings.Contains(logText, "cellhost: cell quarantined") || !strings.Contains(logText, "cell="+string(quarantined.ID)) {
		t.Errorf("no quarantine line naming cell %s in the logs:\n%s", quarantined.ID, logText)
	}
}

// TestRowI24Cellhostd: I-24 (T19) for the cellhostd binary, over the
// directories it makes itself (issue #3323). A cell's open error and some of
// the store's log lines name the cell's directory, so a directory named by the
// slug puts the slug in the log. The binary makes and seeds two communities;
// then it serves them, and is run again with one cell's directory changed in
// each way that is reported with its path, or that quarantines the cell.
// Nothing it writes, on stdout or stderr, may hold a slug.
//
// The test finds the directories by listing them, so it damages the right one
// under any layout. No slug here can be in an id, a request id or any other
// hex text by accident: each has letters past f.
func TestRowI24Cellhostd(t *testing.T) {
	slugs := []string{"quokka", "wombat"}
	dir := t.TempDir()
	start := func(t *testing.T, args ...string) *cellhostdProc {
		return startCellhostd(t, append([]string{"--dir", dir, "--cells", "2", "--slugs", strings.Join(slugs, ",")}, args...)...)
	}
	// idsOnly fails on every line p wrote that names a community otherwise
	// than by its id.
	idsOnly := func(t *testing.T, p *cellhostdProc) {
		t.Helper()
		for _, line := range strings.Split(p.stdout.String()+p.stderr.String(), "\n") {
			for _, s := range append([]string{"/c/"}, slugs...) {
				if strings.Contains(line, s) {
					t.Errorf("cellhostd wrote %q: %s", s, line)
				}
			}
		}
	}

	p := start(t)
	front, admin := p.url(t, "front"), p.url(t, "admin")
	var list benchwire.Communities
	if err := json.Unmarshal([]byte(call(t, admin, "GET", benchwire.CommunitiesPath, "", "", nil).body), &list); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i, c := range list.Communities {
		ids = append(ids, c.ID)
		if c.Slug != slugs[i] {
			t.Fatalf("community %s is %q, want %q", c.ID, c.Slug, slugs[i])
		}
		base := "/c/" + c.Slug
		for _, probe := range []struct {
			path, token string
			want        int
		}{
			{base + "/v1/whoami", c.OperatorToken, http.StatusOK},
			{base + "/v1/whoami", neverIssued(t), http.StatusUnauthorized},
			{base, c.OperatorToken, http.StatusNotFound},
			{base + "/v1/no/such/route", c.OperatorToken, http.StatusNotFound},
		} {
			if got := call(t, front, "GET", probe.path, probe.token, "", nil); got.status != probe.want {
				t.Fatalf("GET %s = %s, want %d", probe.path, got, probe.want)
			}
		}
		if got := call(t, front, "POST", base+"/v1/login", "", "application/json",
			strings.NewReader(`{"name":"bench-op","password":"wrong password"}`)); got.status/100 != 4 {
			t.Fatalf("%s bad login = %s", c.Slug, got)
		}
	}
	p.stop(t)
	idsOnly(t, p)

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, e := range entries {
		dirs = append(dirs, e.Name())
	}
	if !slices.Equal(dirs, ids) {
		t.Errorf("cellhostd's data directories are %q, want the cells' ids %q", dirs, ids)
	}
	if len(dirs) != 2 {
		t.Fatalf("cellhostd made %d directories, want one per cell", len(dirs))
	}
	cellDir := filepath.Join(dir, dirs[1])
	db := filepath.Join(cellDir, "conch.db")

	// aside moves path away until the subtest ends, and has put make
	// something else in its place.
	aside := func(t *testing.T, path string, put func() error) {
		t.Helper()
		kept := filepath.Join(t.TempDir(), "kept")
		if err := os.Rename(path, kept); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := errors.Join(os.RemoveAll(path), os.Rename(kept, path)); err != nil {
				t.Error(err)
			}
		})
		if err := put(); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name   string
		change func(t *testing.T)
		want   string // in a line of the log
		path   bool   // that line names the cell's directory
		serves bool
		// quarantined: the host opened the cell and could not.
		quarantined bool
	}{
		{name: "database readable by others", serves: true, path: true, want: "readable by other users",
			change: func(t *testing.T) {
				if err := os.Chmod(db, 0o644); err != nil { // #nosec G302 -- the loose mode is the case
					t.Fatal(err)
				}
			}},
		{name: "database cannot be opened", quarantined: true, path: true, want: "cellhost: cell quarantined",
			change: func(t *testing.T) { aside(t, db, func() error { return os.Mkdir(db, 0o700) }) }},
		{name: "database is corrupt", quarantined: true, want: "cellhost: cell quarantined",
			change: func(t *testing.T) {
				aside(t, db, func() error {
					return os.WriteFile(db, bytes.Repeat([]byte("this is not a database. "), 512), 0o600)
				})
			}},
		{name: "directory is a file", path: true, want: "not a directory",
			change: func(t *testing.T) {
				aside(t, cellDir, func() error { return os.WriteFile(cellDir, nil, 0o600) })
			}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.change(t)
			p := start(t, "--seed=false")
			if tt.serves {
				p.url(t, "front")
				p.stop(t)
			} else if err := p.wait(t); err == nil {
				t.Error("cellhostd exited cleanly with a cell it could not open")
			}
			idsOnly(t, p)
			log := p.stderr.String()
			if !slices.ContainsFunc(strings.Split(log, "\n"), func(line string) bool {
				return strings.Contains(line, tt.want) && (!tt.path || strings.Contains(line, cellDir)) &&
					(!tt.quarantined || strings.Contains(line, "cell="+ids[1]+" "))
			}) {
				t.Errorf("no log line holds %q as this case needs:\n%s", tt.want, log)
			}
			if tt.quarantined && !strings.Contains(log, "not every cell became active: "+ids[1]+" is quarantined (store_open_failed)") {
				t.Errorf("the exit does not name cell %s:\n%s", ids[1], log)
			}
		})
	}
}

// TestRowB4FailureIsolation: B-4 (08 §8.2) as an end-to-end row, with the
// refusals of 10 §10.2.5. Beside alpha and bravo the host runs a cell with a
// corrupt database, one whose migration fails, one whose directory is
// missing, one that is stopped and one that is stopping (a request in
// flight). The three broken cells are quarantined at the store's open and
// alpha and bravo serve their own data throughout. Then the unknown slug's
// answer, the 404 of the design, is byte for byte the answer of every
// quarantined, stopped and stopping cell, for an anonymous probe, a probe
// with a credential, a write and a socket handshake.
func TestRowB4FailureIsolation(t *testing.T) {
	parent := t.TempDir()
	broken := func(slug string, damage func(dir string)) (cell, cellhost.CellSpec) {
		c := seedCell(t, parent, cellSeed{slug: slug, ownerName: "owner"})
		damage(c.dir)
		return c, cellhost.CellSpec{ID: c.id, Slug: slug, Dir: c.dir, Config: cellConfig()}
	}
	_, corrupt := broken("corrupt", func(dir string) {
		for _, suffix := range []string{"-wal", "-shm"} {
			_ = os.Remove(filepath.Join(dir, "conch.db"+suffix))
		}
		if err := os.WriteFile(filepath.Join(dir, "conch.db"), bytes.Repeat([]byte("this is not a database. "), 512), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	_, migration := broken("migration", func(dir string) {
		// Back at version 0, migration 1 runs again over the tables it
		// made, and fails.
		db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "conch.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		if _, err := db.Exec("PRAGMA user_version = 0"); err != nil {
			t.Fatal(err)
		}
	})
	missing := cellhost.CellSpec{ID: cellIDOf("missing"), Slug: "missing", Dir: filepath.Join(parent, string(cellIDOf("missing"))), Config: cellConfig()}
	_, stopped := broken("stopped", func(string) {})
	stoppingCell, stopping := broken("stopping", func(string) {})

	w := newWorld(t, worldOptions{
		host:  cellhost.Options{OpenConcurrency: 8, StopTimeout: time.Second},
		extra: []cellhost.CellSpec{corrupt, migration, missing, stopped, stopping},
	})
	waitFor(t, "every cell settles", w.Settled)
	for _, spec := range []cellhost.CellSpec{corrupt, migration, missing} {
		s, _ := w.CellStatus(spec.ID)
		if s.State != cellhost.StateQuarantined || s.Reason != cellhost.ReasonStoreOpen {
			t.Errorf("%s is %s (%s), want quarantined (%s)", spec.Slug, s.State, s.Reason, cellhost.ReasonStoreOpen)
		}
	}
	serving := func(when string) {
		for _, c := range []cell{w.alpha, w.bravo} {
			if got := call(t, w.url, "GET", "/c/"+c.slug+"/v1/channels/general/messages", c.member, "", nil); got.status != http.StatusOK || !strings.Contains(got.body, c.marker) {
				t.Errorf("%s %s = %s, want its own first message", c.slug, when, got)
			}
		}
	}
	serving("beside three quarantined cells")

	ctx := context.Background()
	if err := w.Stop(ctx, stopped.ID); err != nil {
		t.Fatal(err)
	}
	// stopping: an upload whose body never ends keeps a request in flight,
	// so the cell stays stopping (decision Q17) until the test ends. It asks
	// for 100-continue, so its client sends the first bytes only once the
	// cell's handler has begun to read the body: when the write below
	// returns, the request is in the handler, and in flight.
	body, bodyW := io.Pipe()
	uploadDone := make(chan struct{})
	client := &http.Client{Transport: &http.Transport{ExpectContinueTimeout: time.Minute}}
	t.Cleanup(client.CloseIdleConnections)
	go func() {
		defer close(uploadDone)
		req, _ := http.NewRequest("POST", w.url+"/c/stopping/v2/channels/general/files?filename=a.txt", body)
		req.Header.Set("Authorization", "Bearer "+stoppingCell.member)
		req.Header.Set("Content-Type", "text/plain")
		req.Header.Set("Expect", "100-continue")
		if resp, err := client.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	if _, err := bodyW.Write([]byte("partial")); err != nil {
		t.Fatalf("the upload ended before its handler read it: %v", err)
	}
	stopDone := make(chan error, 1)
	go func() { stopDone <- w.Stop(ctx, stopping.ID) }()
	t.Cleanup(func() {
		_ = bodyW.CloseWithError(errors.New("test over"))
		select {
		case <-uploadDone:
		case <-time.After(30 * time.Second):
			t.Error("the stalled upload did not end within 30 s of its body being closed")
			return
		}
		select {
		case err := <-stopDone:
			if err != nil {
				t.Errorf("Stop stopping: %v", err)
			}
		case <-time.After(30 * time.Second):
			t.Error("Stop of the stopping cell did not return within 30 s of its upload ending")
		}
	})
	waitFor(t, "stopping is stopping", func() bool { s, _ := w.CellStatus(stopping.ID); return s.State == cellhost.StateStopping })
	if s, _ := w.CellStatus(stopped.ID); s.State != cellhost.StateStopped {
		t.Fatalf("stopped is %s", s.State)
	}
	serving("beside a stopped and a stopping cell")

	ghost := neverIssued(t)
	probes := []struct {
		what, method, path, token, kind, body string
		hdr                                   []string
	}{
		{what: "anonymous healthz", method: "GET", path: "/healthz"},
		{what: "channels with a credential", method: "GET", path: "/v1/channels", token: ghost},
		{what: "a post", method: "POST", path: "/v1/channels/general/messages", token: ghost, kind: "application/json", body: `{"body":"x"}`},
		{what: "a socket", method: "GET", path: "/v2/ws?channel=general", token: ghost, hdr: upgradeHeaders},
		{what: "mcp", method: "POST", path: "/mcp", token: ghost, kind: "application/json", body: `{}`},
	}
	for _, p := range probes {
		send := func(slug string) answer {
			var body io.Reader
			if p.body != "" {
				body = strings.NewReader(p.body)
			}
			return call(t, w.url, p.method, "/c/"+slug+p.path, p.token, p.kind, body, p.hdr...)
		}
		want := send("zulu")
		if want.status != http.StatusNotFound || want.body != notFoundBody || want.header.Get("Conch-Community") != "" {
			t.Errorf("unknown slug, %s = %s, want the design's 404", p.what, want)
		}
		for _, slug := range []string{"corrupt", "migration", "missing", "stopped", "stopping"} {
			if got := send(slug); !got.same(want) {
				t.Errorf("%s, %s:\n got %s\nwant %s (the unknown slug's)", slug, p.what, got, want)
			}
		}
	}
	if s, _ := w.CellStatus(stopping.ID); s.State != cellhost.StateStopping {
		t.Errorf("stopping left its state during the probes: %s", s.State)
	}
}

// secretRow is one route that takes no credential and is sent a secret one
// community issued, in its path or its body (issue #3325). It runs in a
// world of its own, so no earlier row's tries are in any rate limit.
type secretRow struct {
	route string // the route table's pattern
	// mint makes a live secret of this kind in c. It runs for alpha and
	// for bravo, so both are in the same state when bravo's is tried on
	// alpha.
	mint func(t *testing.T, w *world, c cell) minted
	// send sends m to the route under /c/<slug>/.
	send func(t *testing.T, w *world, slug string, m minted) answer
	// status and code are the refusal alpha must give both secrets. A rate
	// limit's answer is neither, so no limit can decide the row.
	status int
	code   string
	// use spends bravo's secret in bravo and fails unless it works.
	use func(t *testing.T, w *world, m minted)
}

// sendJSON posts body to path under /c/<slug>, with no credential.
func sendJSON(t *testing.T, w *world, slug, path string, body any) answer {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return call(t, w.url, "POST", "/c/"+slug+path, "", "application/json", bytes.NewReader(b))
}

// post is a send that posts body(m) to path.
func post(path string, body func(m minted) any) func(*testing.T, *world, string, minted) answer {
	return func(t *testing.T, w *world, slug string, m minted) answer {
		t.Helper()
		return sendJSON(t, w, slug, path, body(m))
	}
}

// works is a use that sends bravo's secret to bravo and wants status.
func works(send func(*testing.T, *world, string, minted) answer, status int) func(*testing.T, *world, minted) {
	return func(t *testing.T, w *world, m minted) {
		t.Helper()
		if got := send(t, w, w.bravo.slug, m); got.status != status {
			t.Errorf("bravo's secret in bravo after alpha refused it = %s, want %d", got, status)
		}
	}
}

func codeBody(m minted) any  { return map[string]string{"code": m.secret} }
func tokenBody(m minted) any { return map[string]string{"token": m.secret} }

// newAccount is a redemption of the member link m.
func newAccount(m minted) any {
	return schema.RedeemInviteRequestV2{Code: m.secret, Name: "newcomer", Password: "a long enough passphrase 41"}
}

// secretRows is every route that takes no credential and carries a secret.
func secretRows() []secretRow {
	hook := func(t *testing.T, w *world, slug string, m minted) answer {
		t.Helper()
		return sendJSON(t, w, slug, "/v1/hooks/"+m.secret, schema.PostMessageRequestV1{Body: "from a hook"})
	}
	previewV1 := post("/v1/invites/preview", codeBody)
	previewV2 := post("/v2/invites/preview", codeBody)
	redeemV2 := post("/v2/invites/redeem", newAccount)
	linkPreview := post("/v1/sign-in-links/preview", codeBody)
	linkRedeem := post("/v1/sign-in-links/redeem", codeBody)
	reset := post("/v1/password/reset", func(m minted) any {
		return schema.ResetPasswordRequestV1{Code: m.secret, Password: "a long enough passphrase 42"}
	})
	recovery := post("/v1/password/recovery/codes/redeem", func(m minted) any {
		return schema.RedeemRecoveryCodeRequestV1{Name: m.name, Code: m.secret, Password: "a long enough passphrase 43"}
	})
	login := post("/v1/login", func(m minted) any { return schema.LoginRequestV1{Name: m.name, Password: m.secret} })
	totp := post("/v1/login/totp", func(m minted) any { return schema.TOTPLoginRequestV1{Challenge: m.secret, Code: m.code} })
	setup := post("/v1/setup/redeem", tokenBody)
	return []secretRow{
		{"POST /v1/hooks/{token}", mintHook, hook, http.StatusNotFound, "hook_not_found", works(hook, http.StatusCreated)},
		{"POST /v1/invites/preview", mintInvite, previewV1, http.StatusNotFound, schema.ErrorCodeInviteInvalid, works(previewV1, http.StatusOK)},
		// v1 redemption and guest redemption answer before they read the
		// body; the code they are sent is still good afterwards.
		{"POST /v1/invites/redeem", mintMemberLink, post("/v1/invites/redeem", codeBody), http.StatusConflict, schema.ErrorCodePasswordRequired, works(redeemV2, http.StatusCreated)},
		{"POST /v1/invites/redeem-guest", mintMemberLink, post("/v1/invites/redeem-guest", codeBody), http.StatusForbidden, schema.ErrorCodeGuestsDisabled, works(redeemV2, http.StatusCreated)},
		{"POST /v2/invites/preview", mintMemberLink, previewV2, http.StatusNotFound, schema.ErrorCodeInviteInvalid, works(previewV2, http.StatusOK)},
		{"POST /v2/invites/redeem", mintMemberLink, redeemV2, http.StatusNotFound, schema.ErrorCodeInviteInvalid, works(redeemV2, http.StatusCreated)},
		{"POST /v1/sign-in-links/preview", mintSignInLink, linkPreview, http.StatusNotFound, schema.ErrorCodeSignInLinkInvalid, works(linkPreview, http.StatusOK)},
		{"POST /v1/sign-in-links/redeem", mintSignInLink, linkRedeem, http.StatusNotFound, schema.ErrorCodeSignInLinkInvalid, works(linkRedeem, http.StatusCreated)},
		{"POST /v1/password/reset", mintResetLink, reset, http.StatusNotFound, schema.ErrorCodeSignInLinkInvalid, works(reset, http.StatusOK)},
		{"POST /v1/password/recovery/codes/redeem", mintRecoveryCode, recovery, http.StatusNotFound, schema.ErrorCodeRecoveryCodeInvalid, works(recovery, http.StatusOK)},
		{"POST /v1/login", mintPassword, login, http.StatusUnauthorized, schema.ErrorCodeAuthFailed, works(login, http.StatusOK)},
		{"POST /v1/login/totp", mintChallenge, totp, http.StatusUnauthorized, schema.ErrorCodeAuthFailed, works(totp, http.StatusOK)},
		{"POST /v1/setup/redeem", mintSetupToken, setup, http.StatusNotFound, schema.ErrorCodeSetupTokenInvalid, works(setup, http.StatusCreated)},
	}
}

// secretless is every route that takes no credential and carries no secret a
// community issued, with why. TestEveryRowIsCoveredOrPending fails on an
// exempt route of the table that is in neither this nor secretRows.
var secretless = map[string]string{
	"GET /healthz":                           "no input",
	"GET /get-conch":                         "a static page",
	"GET /get-conch/style.css":               "a static file",
	"GET /v1/join":                           "no input",
	"POST /v1/join/guest":                    "refused before anything is read",
	"POST /v1/join/account":                  "a new account's own name and password",
	"POST /v1/password/recovery/requests":    "a name only",
	"GET /v1/password/recovery/instructions": "no input",
	"GET /.well-known/webauthn":              "no input",
	"/mcp":                                   "a bearer in the header, swept by TestRowsCrossCellCredentials",
}

// TestRowsCrossCellSecrets: I-2, P2 form, for the routes that take no
// credential. A live secret of bravo's sent to alpha gets byte for byte the
// answer of one nobody issued, and is still good in bravo afterwards.
func TestRowsCrossCellSecrets(t *testing.T) {
	for _, row := range secretRows() {
		t.Run(row.route, func(t *testing.T) {
			w := newWorld(t, worldOptions{config: secretConfig(t)})
			row.mint(t, w, w.alpha)
			m := row.mint(t, w, w.bravo)
			unissued := m
			unissued.secret = altered(t, m.secret)
			want := row.send(t, w, w.alpha.slug, unissued)
			if want.status != row.status || !strings.Contains(want.body, `"code":"`+row.code+`"`) {
				t.Fatalf("a never-issued secret on alpha = %s, want %d %s", want, row.status, row.code)
			}
			if got := row.send(t, w, w.alpha.slug, m); !got.same(want) {
				t.Errorf("bravo's secret on alpha:\n got %s\nwant %s (a never-issued one's)", got, want)
			}
			row.use(t, w, m)
		})
	}
}

// ticketRoutes is every route that takes a socket ticket, with the query it
// needs.
var ticketRoutes = []struct{ route, query string }{
	{"GET /v2/ws", "channel=general"},
	{"GET /v1/events/ws", "channel=general"},
	{"GET /v1/events/person/ws", ""},
	{"GET /v1/voice/ws", "channel=general"},
	{"GET /v1/voice/occupancy/ws", ""},
}

// TestRowI6Tickets: I-6, P2 form, for every ticket route. Bravo's ticket on
// alpha gets byte for byte the answer of a ticket nobody issued, and then
// opens the socket in bravo. The tickets are of bravo's member's own
// sign-in, which every one of these routes admits.
func TestRowI6Tickets(t *testing.T) {
	w := newWorld(t, worldOptions{})
	session := signIn(t, w, w.bravo, mintPassword(t, w, w.bravo)).Token
	for _, r := range ticketRoutes {
		t.Run(r.route, func(t *testing.T) {
			_, path, _ := strings.Cut(r.route, " ")
			at := func(slug, ticket string) string {
				return "/c/" + slug + path + "?" + r.query + "&ticket=" + url.QueryEscape(ticket)
			}
			ticket := ticketFor(t, w.url, w.bravo, session)
			want := handshake(t, w.url, at(w.alpha.slug, neverIssuedTicket(t)))
			if want.status != http.StatusUnauthorized {
				t.Fatalf("a never-issued ticket on alpha = %s, want 401", want)
			}
			if got := handshake(t, w.url, at(w.alpha.slug, ticket)); !got.same(want) {
				t.Errorf("bravo's ticket on alpha:\n got %s\nwant %s (a never-issued ticket's)", got, want)
			}
			if got := handshake(t, w.url, at(w.bravo.slug, ticket)); got.status != http.StatusSwitchingProtocols {
				t.Errorf("bravo's ticket in bravo after alpha refused it = %s, want 101", got)
			}
		})
	}
}

// exemptAndTicketRoutes reads from routes.go the patterns that take no
// credential and those that take a ticket, and fails if it misses one the
// text declares.
func exemptAndTicketRoutes(t *testing.T) (exempt, ticket []string) {
	t.Helper()
	src, err := os.ReadFile(filepath.Join(repoRoot, "internal", "server", "routes.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range exemptPattern.FindAllStringSubmatch(string(src), -1) {
		exempt = append(exempt, m[1])
	}
	for _, m := range ticketPattern.FindAllStringSubmatch(string(src), -1) {
		ticket = append(ticket, m[1])
	}
	for _, c := range []struct {
		mark string
		got  int
	}{{"accessExempt", len(exempt)}, {"acceptsTicket", len(ticket)}} {
		if n := strings.Count(string(src), c.mark); n != c.got {
			t.Fatalf("routes.go says %s %d times and %d routes were read", c.mark, n, c.got)
		}
	}
	return exempt, ticket
}

// ticketPattern finds the routes of routes.go that accept a socket ticket.
var ticketPattern = regexp.MustCompile(`pattern:\s*"([^"]+)"[^\n]*acceptsTicket:\s*true`)

// sameRoutes fails unless the routes of the table and those with a probe
// are the same, each once.
func sameRoutes(t *testing.T, what string, table, probed []string) {
	t.Helper()
	slices.Sort(table)
	slices.Sort(probed)
	if !slices.Equal(table, probed) {
		t.Errorf("%s routes of routes.go and their probes differ:\n table %q\nprobed %q", what, table, probed)
	}
}

// TestEveryRowIsCoveredOrPending: every row I-1 to I-53 is run by a test of
// this package (covered) or listed in pending.go with its phase and issue;
// every covered row names a test that exists; every pending row names a
// known phase and an issue; and B-4 is in one or the other. It also holds
// every route that takes no credential to secretRows or secretless, and every
// route that takes a ticket to ticketRoutes.
func TestEveryRowIsCoveredOrPending(t *testing.T) {
	exempt, ticket := exemptAndTicketRoutes(t)
	var probed, ticketed []string
	for _, r := range secretRows() {
		probed = append(probed, r.route)
	}
	for route := range secretless {
		probed = append(probed, route)
	}
	for _, r := range ticketRoutes {
		ticketed = append(ticketed, r.route)
	}
	sameRoutes(t, "the uncredentialed", exempt, probed)
	sameRoutes(t, "the ticket", ticket, ticketed)
	// The sweep asks the channel routes by name as well as by id.
	swept := map[string]bool{}
	for _, p := range sweep(t) {
		swept[p.method+" "+p.path] = true
	}
	for _, p := range []string{"settings", "name", "topic"} {
		for _, channel := range []string{"general", "1"} {
			if want := "PUT /v1/channels/" + channel + "/" + p; !swept[want] {
				t.Errorf("the sweep has no probe %s", want)
			}
		}
	}

	tests := testFuncs(t)
	have := map[string]bool{}
	for _, c := range covered {
		if !tests[c.test] {
			t.Errorf("covered row %s names %s, which is not a test of this package", c.id, c.test)
		}
		if c.form == "" {
			t.Errorf("covered row %s (%s) says nothing of its form", c.id, c.test)
		}
		have[c.id] = true
	}
	for _, p := range pending {
		if !phases[p.phase] {
			t.Errorf("pending row %s names phase %q", p.id, p.phase)
		}
		if p.issue <= 0 {
			t.Errorf("pending row %s names no issue", p.id)
		}
		if p.needs == "" {
			t.Errorf("pending row %s does not say what it needs", p.id)
		}
		if have[p.id] && p.form == "" {
			t.Errorf("row %s is covered and also pending as a whole; name the pending form", p.id)
		}
		have[p.id] = true
	}
	want := []string{"B-4"}
	for i := 1; i <= 53; i++ {
		want = append(want, "I-"+strconv.Itoa(i))
	}
	for _, id := range want {
		if !have[id] {
			t.Errorf("row %s is neither run by this suite nor in the pending table", id)
		}
	}
	for id := range have {
		if !slices.Contains(want, id) {
			t.Errorf("row %s is not a row of 04 §4.4 or B-4", id)
		}
	}
}

// testFuncs is the Test functions of this package's test files.
func testFuncs(t *testing.T) map[string]bool {
	t.Helper()
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	fset := token.NewFileSet()
	for _, f := range files {
		parsed, err := parser.ParseFile(fset, f, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range parsed.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") {
				out[fn.Name.Name] = true
			}
		}
	}
	return out
}
