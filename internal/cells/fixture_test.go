package cells

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// fixture is two cells behind one router, built so that every id collides:
//
//	alpha (default): principal 1 "ann", principal 2 "dora"; channel 1 "general"
//	bravo:           principal 1 "ben", principal 2 "ann";  channel 1 "general"
//
// Account ann is linked to alpha's 1 and bravo's 2; ben to bravo's 1; dora
// to alpha's 2. Message 1, file 1 and shadow credential 1 exist in both
// cells, each belonging to a different person.
type fixture struct {
	t            *testing.T
	ctx          context.Context
	inst         *Instance
	alpha, bravo *Cell
	rt           *Router

	dir     string
	clockMu sync.Mutex
	clock   time.Time
	offset  time.Duration

	ann, ben, dora             Account
	annTok, benTok, doraTok    string
	annCred, benCred, doraCred Credential
	// principal ids
	annA, doraA, benB, annB int64
	generalA, generalB      int64
}

func newFixture(t *testing.T) *fixture { return newFixtureOpts(t, true) }

// newFixtureOpts builds the fixture; without bravo it is a single-community
// instance (alpha with ann and dora), for the second-community row.
func newFixtureOpts(t *testing.T, withBravo bool) *fixture {
	t.Helper()
	ctx := context.Background()
	f := &fixture{t: t, ctx: ctx, dir: t.TempDir(), clock: time.Now()}
	var err error
	if f.inst, err = OpenInstance(ctx, filepath.Join(f.dir, "instance.db")); err != nil {
		t.Fatal(err)
	}
	f.inst.now = f.now
	t.Cleanup(f.abandon)
	open := func(id, slug string, isDefault bool) *Cell {
		c, err := OpenCell(ctx, id, slug, f.cellDir(slug))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.inst.RegisterCommunity(ctx, id, slug, isDefault); err != nil {
			t.Fatal(err)
		}
		return c
	}
	f.alpha = open("c-alpha", "alpha", true)
	if !withBravo {
		f.rt = NewRouter(f.inst, f.alpha)
		f.annA = f.principal(f.alpha, "ann")
		f.doraA = f.principal(f.alpha, "dora")
		f.ann = f.account("ann")
		f.dora = f.account("dora")
		f.link(f.ann, f.alpha, f.annA)
		f.link(f.dora, f.alpha, f.doraA)
		f.annCred, f.annTok = f.issue(f.ann, audienceInstance)
		f.doraCred, f.doraTok = f.issue(f.dora, audienceInstance)
		f.generalA = f.channel(f.alpha, "general", f.annA)
		return f
	}
	f.bravo = open("c-bravo", "bravo", false)
	f.rt = NewRouter(f.inst, f.alpha, f.bravo)

	f.annA = f.principal(f.alpha, "ann")
	f.doraA = f.principal(f.alpha, "dora")
	f.benB = f.principal(f.bravo, "ben")
	f.annB = f.principal(f.bravo, "ann")
	if f.annA != f.benB || f.doraA != f.annB {
		t.Fatalf("principal ids do not collide: %d %d %d %d", f.annA, f.benB, f.doraA, f.annB)
	}
	f.ann = f.account("ann")
	f.ben = f.account("ben")
	f.dora = f.account("dora")
	f.link(f.ann, f.alpha, f.annA)
	f.link(f.ann, f.bravo, f.annB)
	f.link(f.ben, f.bravo, f.benB)
	f.link(f.dora, f.alpha, f.doraA)
	f.annCred, f.annTok = f.issue(f.ann, audienceInstance)
	f.benCred, f.benTok = f.issue(f.ben, audienceInstance)
	f.doraCred, f.doraTok = f.issue(f.dora, audienceInstance)

	f.generalA = f.channel(f.alpha, "general", f.annA)
	f.generalB = f.channel(f.bravo, "general", f.benB)
	if f.generalA != f.generalB {
		t.Fatalf("channel ids do not collide")
	}
	ma, err := f.alpha.Store.InsertMessage(ctx, f.generalA, f.annA, "alpha secret")
	if err != nil {
		t.Fatal(err)
	}
	mb, err := f.bravo.Store.InsertMessage(ctx, f.generalB, f.benB, "bravo secret")
	if err != nil {
		t.Fatal(err)
	}
	if ma.ID != mb.ID {
		t.Fatalf("message ids do not collide")
	}
	return f
}

func (f *fixture) cellDir(slug string) string { return filepath.Join(f.dir, "communities", slug) }

// now is the instance clock: real time plus the offset tests advance.
func (f *fixture) now() time.Time {
	f.clockMu.Lock()
	defer f.clockMu.Unlock()
	return time.Now().Add(f.offset)
}

// advance moves the instance clock on.
func (f *fixture) advance(d time.Duration) {
	f.clockMu.Lock()
	f.offset += d
	f.clockMu.Unlock()
}

// abandon drops the process state: router memory, cell jobs and every open
// handle. Committed data is in the files; an open transaction was rolled
// back when its goroutine unwound, as a dead process's is.
func (f *fixture) abandon() {
	if f.rt != nil {
		for _, c := range f.rt.cellList() {
			_ = c.Close()
		}
	}
	for _, c := range []*Cell{f.alpha, f.bravo} {
		if c != nil {
			_ = c.Close()
		}
	}
	if f.inst != nil {
		_ = f.inst.Close()
	}
}

// reopen is a process start without the start-up pass: new instance handle,
// new cells from the files of every registered community, a new router
// with empty memory. The caller runs the repair (Router.Start).
func (f *fixture) reopen() {
	f.t.Helper()
	f.abandon()
	var err error
	if f.inst, err = OpenInstance(f.ctx, filepath.Join(f.dir, "instance.db")); err != nil {
		f.t.Fatal(err)
	}
	f.inst.now = f.now
	coms, err := f.inst.Communities(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	var cells []*Cell
	for _, com := range coms {
		c, err := OpenCell(f.ctx, com.ID, com.Slug, f.cellDir(com.Slug))
		if err != nil {
			f.t.Fatal(err)
		}
		cells = append(cells, c)
	}
	f.rt = NewRouter(f.inst, cells...)
	f.refresh()
}

// restart is reopen plus the start-up pass.
func (f *fixture) restart() {
	f.t.Helper()
	f.reopen()
	if err := f.rt.Start(f.ctx); err != nil {
		f.t.Fatal(err)
	}
}

// refresh re-reads the cell pointers (a restore replaces a cell).
func (f *fixture) refresh() {
	f.alpha = f.rt.Cell("c-alpha")
	f.bravo = f.rt.Cell("c-bravo")
}

func (f *fixture) principal(c *Cell, name string) int64 {
	f.t.Helper()
	p, err := c.Store.CreatePrincipal(f.ctx, store.PrincipalHuman, name)
	if err != nil {
		f.t.Fatal(err)
	}
	return p.ID
}

func (f *fixture) account(name string) Account {
	f.t.Helper()
	a, err := f.inst.CreateAccount(f.ctx, name)
	if err != nil {
		f.t.Fatal(err)
	}
	return a
}

func (f *fixture) issue(a Account, audience string) (Credential, string) {
	f.t.Helper()
	c, tok, err := f.inst.IssueCredential(f.ctx, a.ID, audience, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	return c, tok
}

// link is the join row of §4.5, without the pending ticket (slice 2): the
// cell's half first, then the instance's live link.
func (f *fixture) link(a Account, c *Cell, principalID int64) {
	f.t.Helper()
	ref, err := newRef()
	if err != nil {
		f.t.Fatal(err)
	}
	if err := c.SetLinkRef(f.ctx, principalID, ref); err != nil {
		f.t.Fatal(err)
	}
	if err := f.inst.PutLink(f.ctx, Link{AccountID: a.ID, CommunityID: c.ID, PrincipalID: principalID, Ref: ref, State: "live"}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) channel(c *Cell, name string, members ...int64) int64 {
	f.t.Helper()
	ch, err := c.Store.CreateChannel(f.ctx, name)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, m := range members {
		if _, err := c.Store.AddChannelMember(f.ctx, "system", ch.ID, m, 0); err != nil {
			f.t.Fatal(err)
		}
	}
	return ch.ID
}

type answer struct {
	code   int
	body   []byte
	header http.Header
}

func (f *fixture) do(method, path, tok string, body any) answer {
	f.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	default:
		buf, err := json.Marshal(b)
		if err != nil {
			f.t.Fatal(err)
		}
		rd = bytes.NewReader(buf)
	}
	req := httptest.NewRequest(method, path, rd)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	if _, ok := body.([]byte); ok {
		req.Header.Set("Content-Type", "text/plain")
	} else if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	f.rt.ServeHTTP(rec, req)
	return answer{rec.Code, rec.Body.Bytes(), rec.Header()}
}

func (f *fixture) whoami(path, tok string) schema.WhoAmIResponseV1 {
	f.t.Helper()
	a := f.do(http.MethodGet, path, tok, nil)
	if a.code != http.StatusOK {
		f.t.Fatalf("GET %s = %d %s", path, a.code, a.body)
	}
	var p schema.WhoAmIResponseV1
	if err := json.Unmarshal(a.body, &p); err != nil {
		f.t.Fatal(err)
	}
	return p
}

// shadowOf returns the shadow a credential has in a cell (failing if none).
func (f *fixture) shadowOf(c *Cell, credID int64) Shadow {
	f.t.Helper()
	sh, ok, err := c.ShadowFor(f.ctx, credID)
	if err != nil || !ok {
		f.t.Fatalf("no shadow of %d in %s: %v", credID, c.Slug, err)
	}
	return sh
}

func (f *fixture) countShadows(c *Cell, credID int64) int {
	f.t.Helper()
	var n int
	if err := c.side.QueryRowContext(f.ctx, `SELECT COUNT(*) FROM instance_credential_ref WHERE instance_credential_id = ?`, credID).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func pushTarget(n string) store.PushTarget {
	return store.PushTarget{Transport: schema.PushTransportWebPush, Platform: schema.PushPlatformAndroid, App: "org.spike.app",
		Endpoint: "https://push.invalid/" + n, P256DH: "p256dh-spike", Auth: "auth-spike"}
}

var _ = time.Second

func newRecorder() *httptest.ResponseRecorder { return httptest.NewRecorder() }
