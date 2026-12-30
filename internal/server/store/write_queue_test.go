package store

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Issue #3629: the writers of one store stand in line, so none is overtaken
// for ever, and whoever leaves the line, however it leaves, holds nobody up.

// awaitInLine waits until n goroutines stand in s's line. It reads their
// stacks, since a channel does not tell who waits on it. Where there is no
// line it gives up after a while and lets the test's own checks speak.
func (s *txStore) awaitInLine(t *testing.T, n int) {
	t.Helper()
	frame := fmt.Sprintf("store.(*Store).takeWriteTurn(%p", s.Store)
	buf := make([]byte, 4<<20)
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		in := 0
		for _, g := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
			head, _, _ := strings.Cut(g, "\n")
			if strings.Contains(head, "[select") && strings.Contains(g, frame) {
				in++
			}
		}
		if in >= n {
			return
		}
	}
	t.Logf("fewer than %d writers came to stand in line", n)
}

// holdTurn starts a write transaction that stays open until the returned
// function is called, which also waits for its end.
func (s *txStore) holdTurn(t *testing.T) (release func()) {
	t.Helper()
	held, let, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		ended <- s.withImmediateTx(context.Background(), func(execer) error {
			close(held)
			<-let
			return nil
		})
	}()
	<-held
	return sync.OnceFunc(func() {
		close(let)
		if err := <-ended; err != nil {
			t.Errorf("the holder: %v", err)
		}
	})
}

// assertTurnFree: nobody holds the turn, and the next write gets it at once.
func (s *txStore) assertTurnFree(t *testing.T) {
	t.Helper()
	if n := len(s.writeTurn); n != 0 {
		t.Errorf("the turn is still taken")
	}
	wait := s.writeTurnWait
	s.writeTurnWait = 100 * time.Millisecond
	defer func() { s.writeTurnWait = wait }()
	if _, err := s.AppendAuditEvent(context.Background(), "tx-test", "turn-free", "s", "d"); err != nil {
		t.Errorf("the next write: %v", err)
	}
}

// markers returns the actions of the audit rows written by the tests' own
// actor, in the order they were committed.
func (s *txStore) markers(t *testing.T) []string {
	t.Helper()
	rows, err := s.db.Query("SELECT action FROM audit_events WHERE actor = 'tx-test' ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			t.Fatal(err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestRemovalIsNotOvertakenByPosts is the fault itself. A removal waits for a
// write that is going on; then three posters start and never pause. When the
// write ends the removal is next. Before, each of the posters could take the
// lock while the removal slept between two looks at it, and after 5 s of that
// the removal was refused.
func TestRemovalIsNotOvertakenByPosts(t *testing.T) {
	s := openTxStore(t, 0)
	ctx := context.Background()
	channel, err := s.CreateChannel(ctx, "ops")
	if err != nil {
		t.Fatal(err)
	}
	var people [2]Principal
	for i, name := range []string{"poster", "leaver"} {
		if people[i], err = s.CreatePrincipal(ctx, PrincipalHuman, name); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddChannelMember(ctx, "system", channel.ID, people[i].ID, 0); err != nil {
			t.Fatal(err)
		}
	}

	release := s.holdTurn(t)
	defer release()
	removed := make(chan error, 1)
	go func() {
		_, err := s.RemoveChannelMember(ctx, "system", channel.ID, people[1].ID)
		removed <- err
	}()
	s.awaitInLine(t, 1)
	// SQLite's busy handler looks again after 1, 2, 5, 10 … ms and settles at
	// 100 ms after a third of a second: from then on a newcomer beats it.
	time.Sleep(400 * time.Millisecond)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	halt := sync.OnceFunc(func() { close(stop); wg.Wait() })
	defer halt()
	for range 3 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := s.InsertMessageV1(ctx, channel.ID, people[0].ID, "hello", nil); err != nil {
					t.Errorf("post: %v", err)
					return
				}
			}
		})
	}
	// Released while the posters are new: they look for the lock every
	// millisecond or two, the removal every 100.
	time.Sleep(2 * time.Millisecond)
	release()
	if err := <-removed; err != nil {
		t.Fatalf("remove: %v", err)
	}
	time.Sleep(20 * time.Millisecond) // some posts after it, too
	halt()

	var before, after int
	if err := s.db.QueryRow(`SELECT COALESCE(SUM(m.id < r.id), 0), COALESCE(SUM(m.id > r.id), 0)
		FROM audit_events m, (SELECT id FROM audit_events WHERE action = ?) r
		WHERE m.action = 'message.post'`, AuditMemberRemoved).Scan(&before, &after); err != nil {
		t.Fatal(err)
	}
	if before != 0 || after == 0 {
		t.Errorf("%d posts went before the removal and %d after it, want none before and some after", before, after)
	}
}

// TestWritesStandInLineInOrder: whatever kind of write it is, first come is
// first served.
func TestWritesStandInLineInOrder(t *testing.T) {
	s := openTxStore(t, 0)
	ctx := context.Background()
	kinds := []func(action string) error{
		func(a string) error {
			return s.withImmediateTx(ctx, func(tx execer) error { return insertMarker(ctx, tx, a) })
		},
		func(a string) error { _, err := s.AppendAuditEvent(ctx, "tx-test", a, "s", "d"); return err },
		func(a string) error {
			_, err := s.execWrite(ctx, "INSERT INTO audit_events (actor, action, subject, detail, created_at) VALUES ('tx-test', ?, 's', 'd', 1)", a)
			return err
		},
	}
	release := s.holdTurn(t)
	defer release()
	var want []string
	var wg sync.WaitGroup
	for i := range 12 {
		action := fmt.Sprintf("w%02d", i)
		want = append(want, action)
		wg.Go(func() {
			if err := kinds[i%len(kinds)](action); err != nil {
				t.Errorf("%s: %v", action, err)
			}
		})
		s.awaitInLine(t, i+1)
	}
	release()
	wg.Wait()
	if got := s.markers(t); !slices.Equal(got, want) {
		t.Errorf("written in the order %v, want %v", got, want)
	}
}

// TestGivingUpInLine: one that stops waiting writes nothing, says why, and
// neither takes the turn along nor keeps a place in front of the others.
func TestGivingUpInLine(t *testing.T) {
	tests := []struct {
		name  string
		wait  time.Duration
		ctx   func() (context.Context, context.CancelFunc)
		leave bool // the test cancels it
		want  error
	}{
		{"its request is cancelled", writeTurnWait, func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }, true, context.Canceled},
		{"its request's deadline passes", writeTurnWait, func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 50*time.Millisecond)
		}, false, context.DeadlineExceeded},
		{"the longest wait is over", 50 * time.Millisecond, func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }, false, errWriteTurnTimeout},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := openTxStore(t, 0)
			release := s.holdTurn(t)
			defer release()

			ctx, cancel := tt.ctx()
			defer cancel()
			s.writeTurnWait = tt.wait
			gone := make(chan error, 1)
			go func() {
				gone <- s.withImmediateTx(ctx, func(tx execer) error { return insertMarker(ctx, tx, "gave-up") })
			}()
			s.awaitInLine(t, 1)
			behind := make(chan error, 2)
			if tt.leave {
				// Two stand behind it before it goes.
				for i := range 2 {
					go func() {
						_, err := s.AppendAuditEvent(context.Background(), "tx-test", "behind", "s", "d")
						behind <- err
					}()
					s.awaitInLine(t, i+2)
				}
				cancel()
			}
			select {
			case err := <-gone:
				if !errors.Is(err, tt.want) || !strings.Contains(err.Error(), "write queue") {
					t.Errorf("err = %v, want %v from the write queue", err, tt.want)
				}
				if strings.Contains(err.Error(), "locked") {
					t.Errorf("err = %v blames SQLite", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("still waiting")
			}
			release()
			want := 0
			if tt.leave {
				want = 2
				for range want {
					if err := <-behind; err != nil {
						t.Errorf("one behind it: %v", err)
					}
				}
			}
			if got := s.markers(t); len(got) != want || slices.Contains(got, "gave-up") {
				t.Errorf("written: %v, want %d rows and none of the one that gave up", got, want)
			}
			s.assertTurnFree(t)
		})
	}
}

// TestTheTurnEndsOnEveryWayOut: a write gives its turn back however it ends.
func TestTheTurnEndsOnEveryWayOut(t *testing.T) {
	bg := context.Background()
	tests := []struct {
		name string
		run  func(t *testing.T, s *txStore) error
		want string // in the error; empty means none
	}{
		{"commit", func(_ *testing.T, s *txStore) error {
			return s.withImmediateTx(bg, func(tx execer) error { return insertMarker(bg, tx, "m") })
		}, ""},
		{"an error in the body", func(_ *testing.T, s *txStore) error {
			return s.withImmediateTx(bg, func(execer) error { return errors.New("body failed") })
		}, "body failed"},
		{"a refused commit", func(_ *testing.T, s *txStore) error {
			return s.withImmediateTx(bg, func(tx execer) error {
				if _, err := tx.ExecContext(bg, "PRAGMA defer_foreign_keys = ON"); err != nil {
					return err
				}
				_, err := tx.ExecContext(bg, "INSERT INTO channel_members (channel_id, principal_id, created_at) VALUES (424242, 424242, 1)")
				return err
			})
		}, "store: commit:"},
		{"a rollback that fails", func(_ *testing.T, s *txStore) error {
			s.rollbackSQL = "ROLLBACK TO no_such_savepoint"
			defer func() { s.rollbackSQL = "" }()
			return s.withImmediateTx(bg, func(execer) error { return errors.New("body failed") })
		}, "body failed"},
		{"a context cancelled in the body", func(_ *testing.T, s *txStore) error {
			ctx, cancel := context.WithCancel(bg)
			defer cancel()
			return s.withImmediateTx(ctx, func(tx execer) error {
				err := insertMarker(ctx, tx, "m")
				cancel()
				return err
			})
		}, "transaction abandoned"},
		{"a panic in the body", func(_ *testing.T, s *txStore) (err error) {
			defer func() { err = fmt.Errorf("recovered: %v", recover()) }()
			return s.withImmediateTx(bg, func(execer) error { panic("in the body") })
		}, "recovered: in the body"},
		{"no connection to be had", func(t *testing.T, s *txStore) error {
			s.db.SetMaxOpenConns(1)
			conn, err := s.db.Conn(bg)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			ctx, cancel := context.WithTimeout(bg, 50*time.Millisecond)
			defer cancel()
			return s.withImmediateTx(ctx, func(execer) error { return nil })
		}, "acquire connection"},
		{"a plain write that fails", func(_ *testing.T, s *txStore) error {
			_, err := s.execWrite(bg, "INSERT INTO no_such_table VALUES (1)")
			return err
		}, "no_such_table"},
		{"a panic in a plain write", func(_ *testing.T, s *txStore) (err error) {
			defer func() { err = fmt.Errorf("recovered: %v", recover()) }()
			return s.writeInTurn(bg, func(execer) error { panic("in the write") })
		}, "recovered: in the write"},
		{"a refused reaction", func(_ *testing.T, s *txStore) error {
			_, err := s.RemoveReaction(bg, 4242, Reader{PrincipalID: 4242}, 1, "👍", time.Now)
			return err
		}, ErrNotChannelMember.Error()},
		{"a write inside a write", func(_ *testing.T, s *txStore) error {
			s.writeTurnWait = 50 * time.Millisecond
			defer func() { s.writeTurnWait = writeTurnWait }()
			return s.withImmediateTx(bg, func(execer) error {
				_, err := s.AppendAuditEvent(bg, "tx-test", "nested", "s", "d")
				return err
			})
		}, errWriteTurnTimeout.Error()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := openTxStore(t, 0)
			err := tt.run(t, s)
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
			s.assertTurnFree(t)
		})
	}
}

// TestReadsDoNotStandInLine: while a write is going on and others wait, a
// reaction among them, everything that only reads is answered. A summary of
// reactions is the one to watch: it shares a lock with the reaction writes.
func TestReadsDoNotStandInLine(t *testing.T) {
	s := openTxStore(t, 0)
	ctx := context.Background()
	channel, err := s.CreateChannel(ctx, "ops")
	if err != nil {
		t.Fatal(err)
	}
	ann, err := s.CreatePrincipal(ctx, PrincipalHuman, "ann")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddChannelMember(ctx, "system", channel.ID, ann.ID, 0); err != nil {
		t.Fatal(err)
	}
	msg, err := s.InsertMessageV1(ctx, channel.ID, ann.ID, "hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	reader := Reader{PrincipalID: ann.ID, Scoped: true}

	release := s.holdTurn(t)
	defer release()
	reacted := make(chan error, 1)
	go func() {
		_, err := s.SetReaction(ctx, channel.ID, reader, msg.ID, "👍", time.Now)
		reacted <- err
	}()
	s.awaitInLine(t, 1)

	reads := []struct {
		name string
		read func() error
	}{
		{"messages", func() error { _, err := s.ListVisibleMessages(ctx, channel.ID, reader, 0, 10); return err }},
		{"reactions", func() error {
			_, err := s.ReactionSummaryOf(ctx, channel.ID, reader, msg.ID, time.Now)
			return err
		}},
		{"members", func() error { _, err := s.ListChannelMembers(ctx, channel.ID); return err }},
		{"audit log", func() error { _, err := s.ListAuditEvents(ctx, 0, 10); return err }},
	}
	for _, r := range reads {
		got := make(chan error, 1)
		go func() { got <- r.read() }()
		select {
		case err := <-got:
			if err != nil {
				t.Errorf("%s: %v", r.name, err)
			}
		case <-time.After(2 * time.Second):
			t.Errorf("%s: a read waits for the writers", r.name)
		}
	}
	release()
	if err := <-reacted; err != nil {
		t.Errorf("the reaction: %v", err)
	}
}

// TestARefusalSaysWhoRefused: SQLite still refuses a writer when another
// process keeps the lock, and its error is not mistaken for the queue's.
func TestARefusalSaysWhoRefused(t *testing.T) {
	s := openTxStore(t, 1)
	ctx := context.Background()
	if _, err := s.db.Exec("PRAGMA busy_timeout = 50"); err != nil {
		t.Fatal(err)
	}
	other, err := Open(ctx, s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	release := (&txStore{Store: other, path: s.path}).holdTurn(t)
	_, err = s.AppendAuditEvent(ctx, "tx-test", "refused", "s", "d")
	release()
	if err == nil || !strings.Contains(err.Error(), "database is locked") || strings.Contains(err.Error(), "write queue") {
		t.Errorf("err = %v, want SQLite's own refusal", err)
	}
	s.assertTurnFree(t)
}

const writeQueueHelperEnv = "CONCH_TEST_WRITE_QUEUE_DB"

// TestWritersOfAnotherProcess: the line is this process's own. A second
// process with the file open (conchd's subcommands, a backup) is still held
// off, and waited for, by SQLite's lock, and nothing either writes is lost.
func TestWritersOfAnotherProcess(t *testing.T) {
	ctx := context.Background()
	if path := os.Getenv(writeQueueHelperEnv); path != "" {
		// The other process: it keeps the lock until its standard input
		// ends, then writes on.
		s, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		if err := s.withImmediateTx(ctx, func(tx execer) error {
			fmt.Println("holding")
			if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
				return err
			}
			return insertMarker(ctx, tx, "theirs")
		}); err != nil {
			t.Fatal(err)
		}
		for range 19 {
			if _, err := s.AppendAuditEvent(ctx, "tx-test", "theirs", "s", "d"); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Millisecond)
		}
		return
	}

	s := openTxStore(t, 0)
	cmd := exec.Command(os.Args[0], "-test.run=^TestWritersOfAnotherProcess$") // #nosec G204 G702 -- this test binary
	cmd.Env = append(os.Environ(), writeQueueHelperEnv+"="+s.path)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	letGo, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(out)
	for lines.Scan() && lines.Text() != "holding" {
	}
	first := make(chan error, 1)
	go func() {
		_, err := s.AppendAuditEvent(ctx, "tx-test", "ours", "s", "d")
		first <- err
	}()
	select {
	case err := <-first:
		t.Errorf("a write ended (%v) while the other process held the lock", err)
		first <- err
	case <-time.After(100 * time.Millisecond):
	}
	if err := letGo.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-first; err != nil {
		t.Fatalf("the write that waited: %v", err)
	}
	for i := range 19 {
		if _, err := s.AppendAuditEvent(ctx, "tx-test", "ours", "s", "d"); err != nil {
			t.Fatalf("write %d: %v", i+2, err)
		}
		time.Sleep(time.Millisecond)
	}
	for lines.Scan() {
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the other process: %v", err)
	}
	if ours, theirs := s.durable(t, "ours"), s.durable(t, "theirs"); ours != 20 || theirs != 20 {
		t.Errorf("durable: %d of ours and %d of theirs, want 20 of each", ours, theirs)
	}
}
