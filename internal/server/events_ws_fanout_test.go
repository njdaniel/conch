package server

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// One post to a channel with many events sockets (issue #3801): what it
// costs in reads, and that answering readers together sends nobody what they
// may no longer read.

// countingDriver is SQLite with every query counted. While slow is set, a
// query takes ten milliseconds longer, as on a busy server: whoever asks
// meanwhile waits for the next one, so the count depends little on how fast
// the machine wakes the test's readers.
type countingDriver struct {
	driver.Driver
	queries atomic.Int64
	slow    atomic.Bool
}

type countingConn struct {
	driver.Conn
	d *countingDriver
}

func (d *countingDriver) Open(name string) (driver.Conn, error) {
	c, err := d.Driver.Open(name)
	if err != nil {
		return nil, err
	}
	return &countingConn{Conn: c, d: d}, nil
}

func (c *countingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.d.queries.Add(1)
	if c.d.slow.Load() {
		time.Sleep(10 * time.Millisecond)
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func (c *countingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c *countingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
}

var countingSQLite = sync.OnceValue(func() *countingDriver {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		panic(err)
	}
	defer func() { _ = db.Close() }()
	d := &countingDriver{Driver: db.Driver()}
	sql.Register("sqlite-counting", d)
	return d
})

// TestEventsReadsPerPostDoNotGrowWithReaders: a post is read for all the
// events sockets of its channel together. Each socket used to make at least
// three queries of its own for a post, so 60 of them made over 180; now all
// of them together make fewer than one each.
func TestEventsReadsPerPostDoNotGrowWithReaders(t *testing.T) {
	const readers, posts = 60, 10
	d := countingSQLite()
	st, err := store.OpenWithOptions(t.Context(), newTestDBPath(t), store.OpenOptions{Driver: "sqlite-counting"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	srv := New(Config{AuthMode: AuthRequired, DataDir: t.TempDir(), Listen: "127.0.0.1:0", Version: "v1.2.3-test"}, st)
	base := wsTestServer(t, srv)
	ops, err := st.CreateChannel(t.Context(), "ops")
	if err != nil {
		t.Fatal(err)
	}
	join := func(name string) (store.Principal, string) {
		p, err := st.CreatePrincipal(t.Context(), store.PrincipalHuman, name)
		if err != nil {
			t.Fatal(err)
		}
		_, tok, err := st.CreateCredential(t.Context(), "system", p.ID, "test", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.AddChannelMember(t.Context(), "system", ops.ID, p.ID, 0); err != nil {
			t.Fatal(err)
		}
		return p, tok
	}
	author, _ := join("author")
	conns := make([]*eventsClient, readers)
	for i := range conns {
		_, tok := join(fmt.Sprintf("reader%d", i))
		conns[i] = dialEvents(t, base, "/v1/events/ws?channel=ops", tok)
	}
	// readAll reads each socket until it has the message with body.
	readAll := func(body string) {
		var wg sync.WaitGroup
		for _, c := range conns {
			wg.Go(func() {
				c.until(body, func(fr eventFrame) bool { return fr.schema == schema.MessageSchemaV2 && fr.message.Body == body })
			})
		}
		wg.Wait()
	}
	post := func(body string) {
		m, err := st.InsertMessageV1(t.Context(), ops.ID, author.ID, body, nil)
		if err != nil {
			t.Fatal(err)
		}
		srv.events.notifyReadState(ops.ID, author.ID)
		srv.events.notifyMessage(ops.ID, m.ID, author.ID)
	}
	post("settle")
	readAll("settle")
	d.slow.Store(true)
	defer d.slow.Store(false)
	before := d.queries.Load()
	for i := range posts {
		body := fmt.Sprintf("post %d", i)
		post(body)
		readAll(body)
	}
	perPost := float64(d.queries.Load()-before) / posts
	t.Logf("%.1f queries per post for %d readers", perPost, readers)
	if perPost >= readers {
		t.Errorf("a post costs %.1f queries with %d readers connected, want fewer than one per reader", perPost, readers)
	}
}

// bodiesBefore reads conn until it closes or has the message named last, and
// returns the bodies of the messages it was sent.
func bodiesBefore(conn *eventsClient, last string) (bodies []string, closed bool) {
	for {
		ctx, cancel := context.WithTimeout(context.Background(), eventsReadTimeout)
		_, raw, err := conn.conn.Read(ctx)
		cancel()
		if err != nil {
			return bodies, true
		}
		if frameSchema(raw) != schema.MessageSchemaV2 {
			continue
		}
		body := messageBody(raw)
		bodies = append(bodies, body)
		if body == last {
			return bodies, false
		}
	}
}

func messageBody(raw []byte) string {
	_, rest, _ := strings.Cut(string(raw), `"body":"`)
	body, _, _ := strings.Cut(rest, `"`)
	return body
}

// TestEventsAccessEndsDuringPosts: what ends a reader's access while others
// post ends its delivery as before, though its questions are answered
// together with everyone else's. Nothing posted after the change has
// committed reaches that reader, and every other reader gets every post once
// and in order. A block ends no delivery in a channel (docs/design/blocks.md):
// it is here so that it stays so.
func TestEventsAccessEndsDuringPosts(t *testing.T) {
	tests := []struct {
		name string
		// end takes something from ann, or not, and returns when the change
		// has committed.
		end   func(t *testing.T, f *scopedFixture)
		stays bool
	}{
		{"removed from the channel", func(t *testing.T, f *scopedFixture) {
			if res := f.callREST(t, "DELETE", fmt.Sprintf("/v1/channels/ops/members/%d", f.p("ann").ID), f.rootTok, ""); res.status != http.StatusNoContent {
				t.Errorf("remove = %d %s", res.status, res.body)
			}
		}, false},
		// No drop follows: only the read before each batch can find it. An
		// answer from a read that began before the removal would let it by.
		{"removed behind the server's back", func(t *testing.T, f *scopedFixture) {
			if _, err := f.srv.store.RemoveChannelMember(t.Context(), "system", f.ops.ID, f.p("ann").ID); err != nil {
				t.Error(err)
			}
		}, false},
		{"her credential revoked", func(t *testing.T, f *scopedFixture) {
			if res := f.callREST(t, "POST", fmt.Sprintf("/v1/principals/%d/credentials/revoke-all", f.p("ann").ID), f.rootTok, ""); res.status != http.StatusOK {
				t.Errorf("revoke = %d %s", res.status, res.body)
			}
		}, false},
		{"disabled", func(t *testing.T, f *scopedFixture) {
			if res := f.callREST(t, "POST", fmt.Sprintf("/v1/principals/%d/disable", f.p("ann").ID), f.rootTok, ""); res.status != http.StatusOK {
				t.Errorf("disable = %d %s", res.status, res.body)
			}
		}, false},
		{"she blocks the author", func(t *testing.T, f *scopedFixture) {
			if res := f.callREST(t, "PUT", fmt.Sprintf("/v1/blocks/%d", f.p("olga").ID), f.p("ann").token, ""); res.status/100 != 2 {
				t.Errorf("block = %d %s", res.status, res.body)
			}
		}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newScopedFixture(t)
			f.srv.credRecheckInterval = time.Hour // only the change itself may end it
			const posts, change = 60, 25
			names := []string{"ann", "ann", "nina", "mona", "wes", "dina"}
			conns := make([]*eventsClient, len(names))
			for i, who := range names {
				conns[i] = dialEvents(t, f.base, "/v1/events/ws?channel=ops", f.p(who).token)
				conns[i].until("the first roster", func(fr eventFrame) bool { return fr.schema == schema.SessionRosterSchemaV1 })
			}
			var ended atomic.Bool
			done := make(chan struct{})
			all := make([]string, 0, posts)
			after := map[string]bool{} // posted once the change had committed
			for i := range posts {
				body := fmt.Sprintf("post %d", i)
				if i == change {
					go func() {
						defer close(done)
						tt.end(t, f)
						ended.Store(true)
					}()
				}
				if i == posts-5 {
					<-done // some posts always come after it
				}
				after[body] = ended.Load()
				all = append(all, body)
				f.mustPost(t, "olga", fmt.Sprintf(`{"body":%q}`, body))
			}
			var wg sync.WaitGroup
			for i, who := range names {
				wg.Go(func() {
					got, closed := bodiesBefore(conns[i], all[posts-1])
					if who != "ann" || tt.stays {
						if closed || !slices.Equal(got, all) {
							t.Errorf("%s (closed %v) got %v, want every post once and in order", who, closed, got)
						}
						return
					}
					if !closed {
						t.Errorf("ann's socket %d was still open at the last post", i)
					}
					for _, body := range got {
						if after[body] {
							t.Errorf("ann's socket %d was sent %q, posted after the change", i, body)
						}
					}
					if !slices.Equal(got, all[:len(got)]) {
						t.Errorf("ann's socket %d got %v, want the posts in order up to the change", i, got)
					}
				})
			}
			wg.Wait()
		})
	}
}

// TestEventsAgentLosesTheChannelDuringPosts: an agent is asked for its
// manifest before every batch, as before; a manifest written straight to the
// store, with no drop after it, ends the socket at the next change.
func TestEventsAgentLosesTheChannelDuringPosts(t *testing.T) {
	f := newScopedFixture(t)
	f.srv.credRecheckInterval = time.Hour
	aria := dialEvents(t, f.base, "/v1/events/ws?channel=ops", f.p("aria").token)
	aria.until("the first roster", func(fr eventFrame) bool { return fr.schema == schema.SessionRosterSchemaV1 })
	f.manifest(t, "aria", nil, schema.ChannelPermissionPost)
	id := f.mustPost(t, "olga", `{"body":"to react to"}`)
	if _, err := f.srv.store.RemoveChannelMember(t.Context(), "system", f.ops.ID, f.p("mona").ID); err != nil {
		t.Fatal(err)
	}
	f.srv.events.notifyReactions(f.ops.ID, id)
	if ce := aria.closed(); ce.Reason != "manifest no longer permits reading this channel" {
		t.Errorf("the agent's socket closed with %d %q", ce.Code, ce.Reason)
	}
}
