package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// waiting is how many questions wait for the next read of key.
func (j *joinedReads[K, A, V]) waiting(key K) int {
	j.mu.Lock()
	defer j.mu.Unlock()
	if next := j.running[key]; next != nil {
		return len(next.asked)
	}
	return 0
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// joinedWorld is a value that changes, and reads of it that the test holds
// open one by one.
type joinedWorld struct {
	j       joinedReads[int, int, string]
	mu      sync.Mutex
	value   string
	reads   [][]int       // the questions of each read, in order
	begun   chan struct{} // one for each read that has read the value
	proceed chan error    // ends one read
}

func newJoinedWorld() *joinedWorld {
	return &joinedWorld{value: "old", begun: make(chan struct{}, 10), proceed: make(chan error, 10)}
}

func (w *joinedWorld) set(v string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.value = v
}

type joinedAnswer struct {
	v   string
	at  int
	err error
}

func (w *joinedWorld) ask(ctx context.Context, who int) chan joinedAnswer {
	out := make(chan joinedAnswer, 1)
	go func() {
		v, at, err := w.j.do(ctx, 1, who, func(_ context.Context, asked []int) (string, error) {
			w.mu.Lock()
			v := w.value
			w.reads = append(w.reads, append([]int(nil), asked...))
			w.mu.Unlock()
			w.begun <- struct{}{}
			err := <-w.proceed
			return v, err
		})
		out <- joinedAnswer{v, at, err}
	}()
	return out
}

// TestJoinedReadsAnswerFromALaterRead is the rule joining rests on: a
// question is answered only by a read that began after it was asked. A change
// that lands while a read runs is in the answer of everyone who asks from
// then on, and those questions together cost one more read, not one each.
func TestJoinedReadsAnswerFromALaterRead(t *testing.T) {
	w := newJoinedWorld()
	first := w.ask(t.Context(), 0)
	<-w.begun // it has read "old" and is still running
	w.set("new")
	later := make([]chan joinedAnswer, 0, 20)
	for i := range 20 {
		later = append(later, w.ask(t.Context(), i+1))
	}
	eventually(t, "20 questions to wait", func() bool { return w.j.waiting(1) == 20 })
	w.proceed <- nil
	if got := <-first; got.v != "old" || got.err != nil {
		t.Fatalf("the first question got %+v, want what its own read saw", got)
	}
	<-w.begun // the joined read has read "new"
	w.set("newer")
	last := w.ask(t.Context(), 99)
	eventually(t, "a question that came during the second read to wait", func() bool { return w.j.waiting(1) == 1 })
	w.proceed <- nil
	w.mu.Lock()
	joined := w.reads[1]
	w.mu.Unlock()
	for i, c := range later {
		got := <-c
		if got.v != "new" || got.err != nil {
			t.Errorf("question %d got %+v; it was asked after the change", i+1, got)
		}
		if joined[got.at] != i+1 {
			t.Errorf("question %d was told place %d, which is question %d's", i+1, got.at, joined[got.at])
		}
	}
	<-w.begun
	w.proceed <- nil
	if got := <-last; got.v != "newer" || got.err != nil {
		t.Errorf("a question asked during the second read got %+v, want a read of its own", got)
	}
	if len(w.reads) != 3 {
		t.Errorf("%d reads for 22 questions, want 3: %v", len(w.reads), w.reads)
	}
	if len(w.j.running) != 0 {
		t.Errorf("%d keys are still held with nothing running", len(w.j.running))
	}
}

// TestJoinedReadsEnd: what one caller or one read runs into stays with those
// it concerns, and the next question is served.
func TestJoinedReadsEnd(t *testing.T) {
	t.Run("an error reaches those who were in the read, and no one else", func(t *testing.T) {
		w := newJoinedWorld()
		boom := errors.New("boom")
		first := w.ask(t.Context(), 0)
		<-w.begun
		a, b := w.ask(t.Context(), 1), w.ask(t.Context(), 2)
		eventually(t, "two to wait", func() bool { return w.j.waiting(1) == 2 })
		w.proceed <- nil
		<-w.begun
		w.proceed <- boom
		if got := <-first; got.err != nil {
			t.Errorf("the read before failed too: %v", got.err)
		}
		for _, c := range []chan joinedAnswer{a, b} {
			if got := <-c; !errors.Is(got.err, boom) {
				t.Errorf("err = %v, want the read's", got.err)
			}
		}
		w.proceed <- nil
		if got := <-w.ask(t.Context(), 3); got.err != nil {
			t.Errorf("the next question failed: %v", got.err)
		}
	})

	t.Run("a caller that leaves does not take the others' answer along", func(t *testing.T) {
		w := newJoinedWorld()
		first := w.ask(t.Context(), 0)
		<-w.begun
		// The first to wait makes the read for the rest; the second only waits.
		gone, leave := context.WithCancel(t.Context())
		maker := w.ask(gone, 1)
		eventually(t, "the maker of the next read", func() bool { return w.j.waiting(1) == 1 })
		quitter := w.ask(gone, 2)
		stays := w.ask(t.Context(), 3)
		eventually(t, "three to wait", func() bool { return w.j.waiting(1) == 3 })
		leave()
		if got := <-quitter; !errors.Is(got.err, context.Canceled) {
			t.Errorf("a waiting caller whose context ended got %+v", got)
		}
		w.set("new")
		w.proceed <- nil
		w.proceed <- nil
		<-first
		if got := <-stays; got.v != "new" || got.err != nil {
			t.Errorf("the caller that stayed got %+v", got)
		}
		<-maker
	})

	t.Run("a read that panics releases those who wait", func(t *testing.T) {
		var j joinedReads[int, int, string]
		started, blow := make(chan struct{}), make(chan struct{})
		go func() {
			defer func() { _ = recover() }()
			_, _, _ = j.do(t.Context(), 1, 0, func(context.Context, []int) (string, error) {
				close(started)
				<-blow
				panic("in a read")
			})
		}()
		<-started
		out := make(chan joinedAnswer, 1)
		go func() {
			v, at, err := j.do(t.Context(), 1, 1, func(context.Context, []int) (string, error) { return "fine", nil })
			out <- joinedAnswer{v, at, err}
		}()
		eventually(t, "one to wait", func() bool { return j.waiting(1) == 1 })
		close(blow)
		if got := <-out; got.v != "fine" || got.err != nil {
			t.Errorf("the question after a panic got %+v", got)
		}
	})
}

// TestMessageVisibleTakesOnlyTheReader: messageVisibleTo may put a column in
// the place of every parameter only because every parameter is the reader's
// id.
func TestMessageVisibleTakesOnlyTheReader(t *testing.T) {
	for _, scoped := range []bool{true, false} {
		_, args := visibilityArgs(Reader{PrincipalID: 42, Scoped: scoped})
		if n := strings.Count(messageVisible(scoped), "?"); n != len(args) {
			t.Errorf("scoped %v: %d parameters and %d arguments", scoped, n, len(args))
		}
		for i, a := range args {
			if a != int64(42) {
				t.Errorf("scoped %v: argument %d is %v, not the reader's id", scoped, i, a)
			}
		}
		if got := messageVisibleTo(scoped, "asked.id"); strings.Contains(got, "?") {
			t.Errorf("scoped %v: a parameter is left in %s", scoped, got)
		}
	}
}

// joinedReaders are readers of every kind for one channel with messages of
// every kind: on a net or not, in a whisper or not, never a member, banned,
// disabled, a guest and a member held to a history bound, no reader at all.
func joinedReaders(t *testing.T, f *audienceFixture) (readers map[string]Reader, messages []int64) {
	t.Helper()
	ctx := t.Context()
	person := func(name string) Principal {
		p, err := f.s.CreatePrincipal(ctx, PrincipalHuman, name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.AddChannelMember(ctx, "system", f.ch.ID, p.ID, 0); err != nil {
			t.Fatal(err)
		}
		return p
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := f.s.db.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	bounded, banned, disabled, guest := person("bounded"), person("banned"), person("disabled"), person("visitor")
	all := []Principal{f.alice, f.bob, f.dave, f.erin, f.frank, bounded, banned, disabled, guest}
	some := func() []int64 {
		root := f.wide(t, f.frank, "a thread")
		net, _ := f.toNet(t, f.alice, f.n1, "to a net")
		other, _ := f.toNet(t, f.erin, f.n2, "to another net")
		return []int64{root, net, other,
			f.whisper(t, f.erin, "to two", f.dave, bounded),
			f.whisper(t, f.frank, "to those who left", banned, disabled),
			f.whisper(t, f.frank, "to the guest", guest),
			f.wide(t, f.alice, "from alice")}
	}
	messages = some()
	reply := func() {
		m, _, err := f.s.InsertReplyMessage(ctx, ReplyPost{ChannelID: f.ch.ID, RootID: messages[0], AuthorID: f.alice.ID, Body: "in the old thread"}, Reader{f.alice.ID, true})
		if err != nil {
			t.Fatal(err)
		}
		messages = append(messages, m.ID)
	}
	reply()
	bound := messages[len(messages)-1]
	messages = append(messages, some()...)
	reply()
	if _, err := f.s.RemoveOwnMessage(ctx, f.ch.ID, Reader{f.alice.ID, true}, messages[6], "system", time.Now()); err != nil {
		t.Fatal(err)
	}
	exec("UPDATE channel_members SET history_after = ? WHERE principal_id IN (?, ?)", bound, bounded.ID, guest.ID)
	exec("INSERT INTO guest_visits (principal_id, handle, label, origin, state, started_at, idle_ms, expires_at) VALUES (?, 'g1', 'Pat', 'address', 'active', 1, 1000, 99999999999999)", guest.ID)
	exec("INSERT INTO channel_bans (channel_id, principal_id, created_at) VALUES (?, ?, 1)", f.ch.ID, banned.ID)
	exec("UPDATE principals SET disabled_at = 1 WHERE id = ?", disabled.ID)
	readers = map[string]Reader{"never a member": {f.carol.ID, true}, "no one": {0, true}, "unknown": {9999, true}}
	for _, p := range all {
		readers[p.Name] = Reader{p.ID, true}
		readers[p.Name+", v1"] = Reader{p.ID, false}
	}
	return readers, messages
}

// together calls ask for every reader at the same moment, so that the reads
// are joined.
func together(readers map[string]Reader, ask func(name string, r Reader)) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	for name, r := range readers {
		wg.Go(func() {
			<-start
			ask(name, r)
		})
	}
	close(start)
	wg.Wait()
}

// TestJoinedMessageIsTheReadersOwn: whoever asks together, each reader is
// given exactly what its own ListVisibleMessages gives it.
func TestJoinedMessageIsTheReadersOwn(t *testing.T) {
	f := newAudienceFixture(t)
	readers, messages := joinedReaders(t, f)
	ctx := t.Context()
	check := func(t *testing.T, channelID, id int64) (seen, hidden int) {
		t.Helper()
		var mu sync.Mutex
		together(readers, func(name string, r Reader) {
			got, ok, err := f.s.JoinedVisibleMessage(ctx, channelID, r, id)
			if err != nil {
				t.Errorf("%s, message %d: %v", name, id, err)
				return
			}
			own, err := f.s.ListVisibleMessages(ctx, channelID, r, id-1, 1)
			if err != nil {
				t.Errorf("%s: %v", name, err)
				return
			}
			want := len(own) == 1 && own[0].ID == id
			if ok != want {
				t.Errorf("%s, message %d: visible %v, want %v", name, id, ok, want)
			}
			if ok && want && !reflect.DeepEqual(got, own[0]) {
				t.Errorf("%s, message %d: %+v, want %+v", name, id, got, own[0])
			}
			if !ok && !reflect.DeepEqual(got, Message{}) {
				t.Errorf("%s, message %d: refused, and given %+v", name, id, got)
			}
			mu.Lock()
			defer mu.Unlock()
			if ok {
				seen++
			} else {
				hidden++
			}
		})
		return seen, hidden
	}
	seen, hidden := 0, 0
	for range 2 {
		for _, id := range messages {
			s, h := check(t, f.ch.ID, id)
			seen, hidden = seen+s, hidden+h
		}
	}
	if seen == 0 || hidden == 0 {
		t.Fatalf("%d answers with a message and %d without: the readers do not differ", seen, hidden)
	}
	if s, _ := check(t, f.ch.ID, messages[len(messages)-1]+100); s != 0 {
		t.Error("a message that does not exist was found")
	}
	if s, _ := check(t, f.ch.ID+1000, messages[0]); s != 0 {
		t.Error("a message was found under another channel")
	}
	// A closed temporary room shows its messages to no one. This channel
	// becomes one here, which the trigger does not let a used channel do.
	for _, q := range []string{"DROP TRIGGER channels_room_starts_empty", "UPDATE channels SET temporary = 1, archived_at = 5"} {
		if _, err := f.s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if s, _ := check(t, f.ch.ID, messages[0]); s != 0 {
		t.Error("a closed room's message was found")
	}
}

// TestJoinedMembersAreTheLiveOnes: the joined membership check says what
// IsChannelMember says.
func TestJoinedMembersAreTheLiveOnes(t *testing.T) {
	f := newAudienceFixture(t)
	readers, _ := joinedReaders(t, f)
	together(readers, func(name string, r Reader) {
		got, err := f.s.JoinedIsChannelMember(t.Context(), f.ch.ID, r.PrincipalID)
		want, werr := f.s.IsChannelMember(t.Context(), f.ch.ID, r.PrincipalID)
		if err != nil || werr != nil || got != want {
			t.Errorf("%s: member %v (%v), want %v (%v)", name, got, err, want, werr)
		}
	})
}

// TestJoinedUnreadIsTheReadersOwn: a count that is kept up to date by adding
// new messages stays the count made whole, through posts of every kind, marks
// that move and the limit, and each reader gets its own.
func TestJoinedUnreadIsTheReadersOwn(t *testing.T) {
	f := newAudienceFixture(t)
	readers, messages := joinedReaders(t, f)
	ctx := t.Context()
	have := map[string]UnreadCount{}
	var mu sync.Mutex
	const limit = 25
	counts := map[int]bool{}
	verify := func(step string) {
		t.Helper()
		together(readers, func(name string, r Reader) {
			mu.Lock()
			prev := have[name]
			mu.Unlock()
			got, err := f.s.JoinedUnreadMessages(ctx, f.ch.ID, r, prev, limit)
			if err != nil {
				t.Errorf("%s, %s: %v", step, name, err)
				return
			}
			marks, err := f.s.ReadMarksFor(ctx, r.PrincipalID)
			if err != nil {
				t.Errorf("%s, %s: %v", step, name, err)
				return
			}
			mark := marks[f.ch.ID]
			whole, err := f.s.CountVisibleUnreadMessagesAfter(ctx, f.ch.ID, r, mark.LastReadID, limit)
			if err != nil {
				t.Errorf("%s, %s: %v", step, name, err)
				return
			}
			if got.Unread != whole || got.Mark != mark {
				t.Errorf("%s, %s: %d unread after %+v, want %d after %+v", step, name, got.Unread, got.Mark, whole, mark)
			}
			mu.Lock()
			have[name] = got
			counts[got.Unread] = true
			mu.Unlock()
		})
	}
	verify("at first")
	verify("with nothing new")
	rng := rand.New(rand.NewPCG(1, 2)) // #nosec G404 -- a repeatable order, not a secret
	markers := []Principal{f.alice, f.dave, f.frank}
	for i := range 18 {
		switch rng.IntN(5) {
		case 0:
			f.toNet(t, f.alice, f.n1, "net")
		case 1:
			f.whisper(t, f.erin, "whisper", f.dave)
		case 2:
			p := markers[rng.IntN(len(markers))]
			upTo := messages[0] + int64(rng.IntN(40))
			if rng.IntN(3) == 0 {
				upTo = 1 << 40 // everything; MarkRead stops at the newest
			}
			if _, err := f.s.MarkRead(ctx, f.ch.ID, Reader{p.ID, true}, upTo, time.Now()); err != nil {
				t.Fatal(err)
			}
			if rng.IntN(2) == 0 {
				f.wide(t, f.bob, "together with a mark")
			}
		default:
			for range 1 + rng.IntN(3) {
				f.wide(t, f.frank, "wide")
			}
		}
		verify(fmt.Sprintf("step %d", i))
	}
	if !counts[limit] || !counts[0] || len(counts) < 10 {
		t.Errorf("the counts seen, %v, do not cover none, the limit and between", counts)
	}
}

// TestJoinedUnreadFallsBackToTheReadersOwn: a joined count that runs out of
// time fails nobody who waited for it. Each reader is counted alone, adding to
// the count it has, and gets its own.
func TestJoinedUnreadFallsBackToTheReadersOwn(t *testing.T) {
	f := newAudienceFixture(t)
	readers, _ := joinedReaders(t, f)
	const limit = 100
	have := map[string]UnreadCount{}
	waiters, counts := map[bool]int{}, map[int]bool{}
	for name, r := range readers {
		got, err := f.s.JoinedUnreadMessages(t.Context(), f.ch.ID, r, UnreadCount{}, limit)
		if err != nil {
			t.Fatal(err)
		}
		counts[got.Unread] = true
		// One too many: an answer that is one too many too added to this one.
		got.Unread++
		have[name] = got
		scoped, _ := visibilityArgs(r)
		waiters[scoped]++
	}
	if len(counts) < 2 || waiters[true] < 2 || waiters[false] < 2 {
		t.Fatalf("counts %v, readers %v: the test shows nothing", counts, waiters)
	}

	// A read is held open until all the readers wait for the one after it, so
	// that each has another place in it. That one is out of time at once.
	f.s.joinedUnread.timeout = time.Nanosecond
	release := make(chan struct{})
	var held sync.WaitGroup
	for scoped := range waiters {
		held.Go(func() {
			_, _, _ = f.s.joinedUnread.do(t.Context(), unreadKey{f.ch.ID, scoped, limit}, unreadAsk{}, func(context.Context, []unreadAsk) ([]UnreadCount, error) {
				<-release
				return nil, nil
			})
		})
		eventually(t, "the held read", func() bool {
			f.s.joinedUnread.mu.Lock()
			defer f.s.joinedUnread.mu.Unlock()
			_, busy := f.s.joinedUnread.running[unreadKey{f.ch.ID, scoped, limit}]
			return busy
		})
	}
	held.Go(func() {
		together(readers, func(name string, r Reader) {
			got, err := f.s.JoinedUnreadMessages(t.Context(), f.ch.ID, r, have[name], limit)
			if err != nil || got != have[name] {
				t.Errorf("%s: %+v, error %v; want %+v", name, got, err, have[name])
			}
		})
	})
	for scoped, n := range waiters {
		eventually(t, "all readers", func() bool { return f.s.joinedUnread.waiting(unreadKey{f.ch.ID, scoped, limit}) == n })
	}
	close(release)
	held.Wait()

	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.s.JoinedUnreadMessages(gone, f.ch.ID, Reader{PrincipalID: 1}, UnreadCount{}, limit); err == nil {
		t.Error("a caller whose context has ended got a count")
	}
}

// unreadStatement is one unreadAskedSQL statement observed by unreadDriver.
type unreadStatement struct {
	scoped    bool
	questions [][3]int64
	failed    bool
}

// unreadDriver is SQLite with the questions of every unread statement recorded.
// Tests can delay a statement or fail one by number, without a hook in the store.
type unreadDriver struct {
	driver.Driver
	mu         sync.Mutex
	statements []unreadStatement
	delay      time.Duration
	failAt     int
}

type unreadConn struct {
	driver.Conn
	d *unreadDriver
}

func (d *unreadDriver) Open(name string) (driver.Conn, error) {
	c, err := d.Driver.Open(name)
	if err != nil {
		return nil, err
	}
	return &unreadConn{Conn: c, d: d}, nil
}

func (c *unreadConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if !strings.Contains(query, "WITH questions AS MATERIALIZED") {
		return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	}
	list, ok := args[0].Value.(string)
	if !ok {
		return nil, fmt.Errorf("unread questions have type %T", args[0].Value)
	}
	var questions [][3]int64
	if err := json.Unmarshal([]byte(list), &questions); err != nil {
		return nil, fmt.Errorf("decode unread questions: %w", err)
	}
	c.d.mu.Lock()
	c.d.statements = append(c.d.statements, unreadStatement{
		scoped:    strings.Contains(query, "m.audience_kind IS NULL OR ("),
		questions: questions,
	})
	at := len(c.d.statements)
	delay, fail := c.d.delay, c.d.failAt == at
	c.d.statements[at-1].failed = fail
	c.d.mu.Unlock()
	if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if fail {
		return nil, errors.New("test: unread statement failed")
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func (c *unreadConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c *unreadConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
}

func (d *unreadDriver) reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.statements = nil
	d.delay = 0
	d.failAt = 0
}

func (d *unreadDriver) snapshot() []unreadStatement {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]unreadStatement(nil), d.statements...)
}

var unreadDriverID atomic.Int64

// newJoinedUnreadFixture is newAudienceFixture with unread statements observed.
func newJoinedUnreadFixture(t *testing.T) (*audienceFixture, *unreadDriver) {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	d := &unreadDriver{Driver: db.Driver()}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("sqlite-unread-%d", unreadDriverID.Add(1))
	sql.Register(name, d)
	s, err := OpenWithOptions(t.Context(), newTestDBPath(t), OpenOptions{Driver: name})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	f := &audienceFixture{netFixture: &netFixture{s: s}}
	ctx := t.Context()
	if f.ch, err = s.CreateChannel(ctx, "general"); err != nil {
		t.Fatal(err)
	}
	if f.other, err = s.CreateChannel(ctx, "other"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []struct {
		name string
		dst  *Principal
	}{{"alice", &f.alice}, {"bob", &f.bob}, {"carol", &f.carol}, {"dave", &f.dave}, {"erin", &f.erin}, {"frank", &f.frank}} {
		if *p.dst, err = s.CreatePrincipal(ctx, PrincipalHuman, p.name); err != nil {
			t.Fatal(err)
		}
		if p.dst != &f.carol {
			if _, err := s.AddChannelMember(ctx, "system", f.ch.ID, p.dst.ID, 0); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.n1 = f.mustNet(t, "n1")
	f.n2 = f.mustNet(t, "n2")
	f.put(t, "n1", f.alice, schema.NetRoleMember)
	f.put(t, "n1", f.bob, schema.NetRoleMonitor)
	f.put(t, "n1", f.dave, schema.NetRoleMember)
	f.put(t, "n2", f.alice, schema.NetRoleMember)
	f.put(t, "n2", f.erin, schema.NetRoleMember)
	return f, d
}

// holdUnread leaves a joined read running until the returned function is called.
func holdUnread(t *testing.T, s *Store, key unreadKey) func() {
	t.Helper()
	begun := make(chan struct{})
	release := make(chan struct{})
	var held sync.WaitGroup
	held.Go(func() {
		_, _, _ = s.joinedUnread.do(t.Context(), key, unreadAsk{}, func(context.Context, []unreadAsk) ([]UnreadCount, error) {
			close(begun)
			<-release
			return nil, nil
		})
	})
	<-begun
	return func() {
		close(release)
		held.Wait()
	}
}

type namedUnreadAnswer struct {
	name string
	have UnreadCount
	got  UnreadCount
	err  error
}

// TestJoinedUnreadAsksOneQuestionForOnePerson: sockets of one person with the
// same mark and cursor ask once. Each still adds its own earlier count.
func TestJoinedUnreadAsksOneQuestionForOnePerson(t *testing.T) {
	f, d := newJoinedUnreadFixture(t)
	reader := Reader{f.frank.ID, true}
	f.wide(t, f.alice, "one")
	f.wide(t, f.bob, "two")
	f.whisper(t, f.alice, "three", f.frank)
	const limit = 100
	initial, err := f.s.JoinedUnreadMessages(t.Context(), f.ch.ID, reader, UnreadCount{}, limit)
	if err != nil {
		t.Fatal(err)
	}
	later := initial
	later.Unread++
	d.reset()

	key := unreadKey{f.ch.ID, true, limit}
	release := holdUnread(t, f.s, key)
	answers := make(chan namedUnreadAnswer, 30)
	var callers sync.WaitGroup
	for i := range 30 {
		callers.Go(func() {
			have := initial
			if i%2 == 1 {
				have = later
			}
			got, err := f.s.JoinedUnreadMessages(t.Context(), f.ch.ID, reader, have, limit)
			answers <- namedUnreadAnswer{have: have, got: got, err: err}
		})
	}
	eventually(t, "all sockets of one person", func() bool { return f.s.joinedUnread.waiting(key) == 30 })
	release()
	callers.Wait()
	close(answers)

	statements := d.snapshot()
	if len(statements) != 1 || len(statements[0].questions) != 1 {
		t.Fatalf("30 equal questions made these statements: %+v", statements)
	}
	if got := statements[0].questions[0][0]; got != reader.PrincipalID {
		t.Errorf("the statement asked for reader %d, want %d", got, reader.PrincipalID)
	}
	whole, err := f.s.CountVisibleUnreadMessagesAfter(t.Context(), f.ch.ID, reader, initial.Mark.LastReadID, limit)
	if err != nil {
		t.Fatal(err)
	}
	for a := range answers {
		if a.err != nil {
			t.Errorf("socket: %v", a.err)
			continue
		}
		want := min(whole+a.have.Unread-initial.Unread, limit)
		if a.got.Unread != want || a.got.Mark != initial.Mark {
			t.Errorf("socket with earlier count %d got %+v, want count %d and mark %+v", a.have.Unread, a.got, want, initial.Mark)
		}
	}
}

func addJoinedReaders(t *testing.T, f *audienceFixture, readers map[string]Reader, n int) {
	t.Helper()
	for i := range n {
		p, err := f.s.CreatePrincipal(t.Context(), PrincipalHuman, fmt.Sprintf("extra-%d", i))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.AddChannelMember(t.Context(), "system", f.ch.ID, p.ID, 0); err != nil {
			t.Fatal(err)
		}
		readers[fmt.Sprintf("extra %d, scoped", i)] = Reader{p.ID, true}
		readers[fmt.Sprintf("extra %d, unscoped", i)] = Reader{p.ID, false}
	}
}

// TestJoinedUnreadBoundsEachStatement: more readers than a statement holds are
// counted in order, in statements that each get the full joined-read timeout.
func TestJoinedUnreadBoundsEachStatement(t *testing.T) {
	f, d := newJoinedUnreadFixture(t)
	readers, _ := joinedReaders(t, f)
	addJoinedReaders(t, f, readers, 100)
	const limit = 100
	waiters := map[bool]int{}
	for _, r := range readers {
		scoped, _ := visibilityArgs(r)
		waiters[scoped]++
	}
	for scoped, n := range waiters {
		if n <= 100 {
			t.Fatalf("scoped %v has only %d readers", scoped, n)
		}
	}

	releases := map[bool]func(){}
	for scoped := range waiters {
		releases[scoped] = holdUnread(t, f.s, unreadKey{f.ch.ID, scoped, limit})
	}
	answers := make(chan namedUnreadAnswer, len(readers))
	var callers sync.WaitGroup
	callers.Go(func() {
		together(readers, func(name string, r Reader) {
			got, err := f.s.JoinedUnreadMessages(t.Context(), f.ch.ID, r, UnreadCount{}, limit)
			answers <- namedUnreadAnswer{name: name, got: got, err: err}
		})
	})
	for scoped, n := range waiters {
		eventually(t, "all readers waiting", func() bool { return f.s.joinedUnread.waiting(unreadKey{f.ch.ID, scoped, limit}) == n })
	}
	d.reset()
	d.mu.Lock()
	d.delay = 1100 * time.Millisecond
	d.mu.Unlock()
	f.s.joinedUnread.timeout = 2 * time.Second
	for _, release := range releases {
		release()
	}
	callers.Wait()
	close(answers)

	gotSizes := map[bool][]int{}
	for _, statement := range d.snapshot() {
		if statement.failed {
			t.Errorf("a statement outlived its own time limit: %+v", statement)
		}
		gotSizes[statement.scoped] = append(gotSizes[statement.scoped], len(statement.questions))
	}
	for scoped, n := range waiters {
		want := []int{50, 50, n - 100}
		if !reflect.DeepEqual(gotSizes[scoped], want) {
			t.Errorf("scoped %v statement sizes %v, want %v", scoped, gotSizes[scoped], want)
		}
	}
	for a := range answers {
		r := readers[a.name]
		marks, err := f.s.ReadMarksFor(t.Context(), r.PrincipalID)
		if err != nil {
			t.Errorf("%s: %v", a.name, err)
			continue
		}
		want, err := f.s.CountVisibleUnreadMessagesAfter(t.Context(), f.ch.ID, r, marks[f.ch.ID].LastReadID, limit)
		if err != nil {
			t.Errorf("%s: %v", a.name, err)
			continue
		}
		if a.err != nil || a.got.Unread != want || a.got.Mark != marks[f.ch.ID] {
			t.Errorf("%s: got %+v, error %v; want count %d and mark %+v", a.name, a.got, a.err, want, marks[f.ch.ID])
		}
	}
}

// TestJoinedUnreadKeepsAnswersBeforeAFailedStatement: a failed batch costs only
// its own and later questions their joined answer. Earlier answers are kept.
func TestJoinedUnreadKeepsAnswersBeforeAFailedStatement(t *testing.T) {
	f, d := newJoinedUnreadFixture(t)
	all, _ := joinedReaders(t, f)
	addJoinedReaders(t, f, all, 100)
	readers := map[string]Reader{}
	for name, r := range all {
		if scoped, _ := visibilityArgs(r); scoped {
			readers[name] = r
		}
	}
	const limit = 100
	key := unreadKey{f.ch.ID, true, limit}
	release := holdUnread(t, f.s, key)
	answers := make(chan namedUnreadAnswer, len(readers))
	var callers sync.WaitGroup
	callers.Go(func() {
		together(readers, func(name string, r Reader) {
			got, err := f.s.JoinedUnreadMessages(t.Context(), f.ch.ID, r, UnreadCount{}, limit)
			answers <- namedUnreadAnswer{name: name, got: got, err: err}
		})
	})
	eventually(t, "all scoped readers waiting", func() bool { return f.s.joinedUnread.waiting(key) == len(readers) })
	d.reset()
	d.mu.Lock()
	d.failAt = 2
	d.mu.Unlock()
	release()
	callers.Wait()
	close(answers)

	statements := d.snapshot()
	remaining := len(readers) - 50
	if len(statements) != 2+remaining {
		t.Fatalf("%d statements for %d readers and one failure, want %d: %+v", len(statements), len(readers), 2+remaining, statements)
	}
	if len(statements[0].questions) != 50 || statements[0].failed {
		t.Errorf("the first statement did not answer 50 readers: %+v", statements[0])
	}
	if len(statements[1].questions) != 50 || !statements[1].failed {
		t.Errorf("the second statement is not the failing batch: %+v", statements[1])
	}
	answered := map[int64]bool{}
	for _, q := range statements[0].questions {
		answered[q[0]] = true
	}
	for _, statement := range statements[2:] {
		if len(statement.questions) != 1 || answered[statement.questions[0][0]] {
			t.Errorf("a reader answered before the failure was asked again: %+v", statement)
		}
	}
	for a := range answers {
		r := readers[a.name]
		marks, err := f.s.ReadMarksFor(t.Context(), r.PrincipalID)
		if err != nil {
			t.Errorf("%s: %v", a.name, err)
			continue
		}
		want, err := f.s.CountVisibleUnreadMessagesAfter(t.Context(), f.ch.ID, r, marks[f.ch.ID].LastReadID, limit)
		if err != nil {
			t.Errorf("%s: %v", a.name, err)
			continue
		}
		if a.err != nil || a.got.Unread != want || a.got.Mark != marks[f.ch.ID] {
			t.Errorf("%s: got %+v, error %v; want count %d and mark %+v", a.name, a.got, a.err, want, marks[f.ch.ID])
		}
	}
}

type joinedBatchAnswer struct {
	values []string
	at     int
	err    error
}

func askJoinedBatch(j *joinedReads[int, int, []string], ctx context.Context, who int, read func(context.Context, []int) ([]string, error)) chan joinedBatchAnswer {
	out := make(chan joinedBatchAnswer, 1)
	go func() {
		values, at, err := j.doBatched(ctx, 1, who, read)
		out <- joinedBatchAnswer{values: values, at: at, err: err}
	}()
	return out
}

func awaitJoinedBatch(t *testing.T, out chan joinedBatchAnswer) joinedBatchAnswer {
	t.Helper()
	select {
	case got := <-out:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for a joined batch caller")
		return joinedBatchAnswer{}
	}
}

func joinedBatchValues(asked []int) []string {
	out := make([]string, len(asked))
	for i, who := range asked {
		out[i] = fmt.Sprintf("answer-%d", who)
	}
	return out
}

// TestJoinedBatchedReadStopsWhenAllCallersLeave holds the first of three
// statements until its read is cancelled. Nobody may start another statement,
// and the next question for the key must still be answered.
func TestJoinedBatchedReadStopsWhenAllCallersLeave(t *testing.T) {
	var j joinedReads[int, int, []string]
	predecessorStarted := make(chan struct{})
	releasePredecessor := make(chan struct{})
	predecessor := make(chan error, 1)
	go func() {
		_, _, err := j.doBatched(t.Context(), 1, -1, func(context.Context, []int) ([]string, error) {
			close(predecessorStarted)
			<-releasePredecessor
			return nil, nil
		})
		predecessor <- err
	}()
	<-predecessorStarted

	var statements atomic.Int32
	began := make(chan struct{})
	read := func(ctx context.Context, asked []int) ([]string, error) {
		for range 3 {
			if statements.Add(1) == 1 {
				close(began)
				<-ctx.Done()
				// SQLite's own word for it, which wraps no context error.
				return nil, errors.New("interrupted (9)")
			}
		}
		return joinedBatchValues(asked), nil
	}
	makerCtx, cancelMaker := context.WithCancel(t.Context())
	maker := askJoinedBatch(&j, makerCtx, 0, read)
	eventually(t, "the maker of the batched read", func() bool { return j.waiting(1) == 1 })
	otherCtx, cancelOther := context.WithCancel(t.Context())
	other := askJoinedBatch(&j, otherCtx, 1, read)
	eventually(t, "both batched readers", func() bool { return j.waiting(1) == 2 })
	close(releasePredecessor)
	if err := <-predecessor; err != nil {
		t.Fatal(err)
	}
	<-began
	cancelMaker()
	cancelOther()
	if got := awaitJoinedBatch(t, other); !errors.Is(got.err, context.Canceled) {
		t.Errorf("the waiting caller got %+v, want its context error", got)
	}
	if got := awaitJoinedBatch(t, maker); !errors.Is(got.err, context.Canceled) {
		t.Errorf("the maker got %+v, want its context error", got)
	}
	if got := statements.Load(); got != 1 {
		t.Errorf("%d statements began after every caller left, want 1", got)
	}

	values, at, err := j.doBatched(t.Context(), 1, 2, func(_ context.Context, asked []int) ([]string, error) {
		return joinedBatchValues(asked), nil
	})
	if err != nil || at != 0 || !reflect.DeepEqual(values, []string{"answer-2"}) {
		t.Errorf("the question after cancellation got values %v, place %d, error %v", values, at, err)
	}
}

// TestJoinedBatchedReadContinuesForRemainingCaller tries both possibilities:
// the caller making the read stays, or one who only waits for it stays.
func TestJoinedBatchedReadContinuesForRemainingCaller(t *testing.T) {
	for _, makerStays := range []bool{true, false} {
		name := "another caller stays"
		if makerStays {
			name = "the maker stays"
		}
		t.Run(name, func(t *testing.T) {
			var j joinedReads[int, int, []string]
			predecessorStarted := make(chan struct{})
			releasePredecessor := make(chan struct{})
			predecessor := make(chan error, 1)
			go func() {
				_, _, err := j.doBatched(t.Context(), 1, -1, func(context.Context, []int) ([]string, error) {
					close(predecessorStarted)
					<-releasePredecessor
					return nil, nil
				})
				predecessor <- err
			}()
			<-predecessorStarted

			var statements atomic.Int32
			began := make(chan struct{})
			finishFirst := make(chan struct{})
			read := func(ctx context.Context, asked []int) ([]string, error) {
				for range 3 {
					if statements.Add(1) == 1 {
						close(began)
						<-finishFirst
					}
					if err := ctx.Err(); err != nil {
						return nil, err
					}
				}
				return joinedBatchValues(asked), nil
			}
			makerCtx, cancelMaker := context.WithCancel(t.Context())
			defer cancelMaker()
			otherCtx, cancelOther := context.WithCancel(t.Context())
			defer cancelOther()
			thirdCtx, cancelThird := context.WithCancel(t.Context())
			defer cancelThird()
			contexts := []context.Context{makerCtx, otherCtx, thirdCtx}
			cancels := []context.CancelFunc{cancelMaker, cancelOther, cancelThird}
			answers := make([]chan joinedBatchAnswer, 3)
			for i := range 3 {
				answers[i] = askJoinedBatch(&j, contexts[i], i, read)
				eventually(t, "the next batched reader", func() bool { return j.waiting(1) == i+1 })
			}
			j.mu.Lock()
			held := j.running[1]
			j.mu.Unlock()
			stillWait := func(n int) func() bool {
				return func() bool {
					j.mu.Lock()
					defer j.mu.Unlock()
					return held.waiters == n
				}
			}
			eventually(t, "all three to be counted", stillWait(3))
			close(releasePredecessor)
			if err := <-predecessor; err != nil {
				t.Fatal(err)
			}
			<-began

			stays := 1
			if makerStays {
				stays = 0
				cancels[1]()
			} else {
				cancels[0]()
			}
			cancels[2]()
			// Both have left before the statement ends: a read that is wrongly
			// cancelled for them is caught by the check after it.
			eventually(t, "two callers to leave", stillWait(1))
			close(finishFirst)

			for i, out := range answers {
				got := awaitJoinedBatch(t, out)
				if i == stays {
					if got.err != nil || got.at != i || !reflect.DeepEqual(got.values, []string{"answer-0", "answer-1", "answer-2"}) {
						t.Errorf("the caller that stayed got %+v, want its own answer at %d", got, i)
					}
				} else if i != 0 && !errors.Is(got.err, context.Canceled) {
					t.Errorf("caller %d got %+v, want its context error", i, got)
				}
			}
			if got := statements.Load(); got != 3 {
				t.Errorf("%d statements ran with one caller left, want 3", got)
			}
		})
	}
}

// TestJoinedReadAcceptsACallerAfterEverybodyLeaves: zero waiters before a read
// begins does not abandon it. A later caller can still join that waiting read.
func TestJoinedReadAcceptsACallerAfterEverybodyLeaves(t *testing.T) {
	var j joinedReads[int, int, []string]
	predecessorStarted := make(chan struct{})
	releasePredecessor := make(chan struct{})
	predecessor := make(chan error, 1)
	go func() {
		_, _, err := j.doBatched(t.Context(), 1, -1, func(context.Context, []int) ([]string, error) {
			close(predecessorStarted)
			<-releasePredecessor
			return nil, nil
		})
		predecessor <- err
	}()
	<-predecessorStarted

	read := func(ctx context.Context, asked []int) ([]string, error) {
		return joinedBatchValues(asked), ctx.Err()
	}
	makerCtx, cancelMaker := context.WithCancel(t.Context())
	maker := askJoinedBatch(&j, makerCtx, 0, read)
	eventually(t, "the maker of the waiting read", func() bool { return j.waiting(1) == 1 })
	otherCtx, cancelOther := context.WithCancel(t.Context())
	other := askJoinedBatch(&j, otherCtx, 1, read)
	eventually(t, "both callers waiting", func() bool { return j.waiting(1) == 2 })
	cancelMaker()
	cancelOther()
	if got := awaitJoinedBatch(t, other); !errors.Is(got.err, context.Canceled) {
		t.Errorf("the waiting caller got %+v, want its context error", got)
	}
	eventually(t, "both callers to leave their waiting read", func() bool {
		j.mu.Lock()
		defer j.mu.Unlock()
		next := j.running[1]
		return next != nil && next.waiters == 0
	})

	newcomer := askJoinedBatch(&j, t.Context(), 2, read)
	eventually(t, "the newcomer to join the same read", func() bool { return j.waiting(1) == 3 })
	close(releasePredecessor)
	if err := <-predecessor; err != nil {
		t.Fatal(err)
	}
	if got := awaitJoinedBatch(t, newcomer); got.err != nil || got.at != 2 || !reflect.DeepEqual(got.values, []string{"answer-0", "answer-1", "answer-2"}) {
		t.Errorf("the newcomer got %+v, want its own answer from the waiting read", got)
	}
	<-maker
}
