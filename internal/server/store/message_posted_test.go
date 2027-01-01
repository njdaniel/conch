package store

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// TestStoredMessagesAreAnnounced is the structural guard: every function that
// stores a channel message does it in withMessageTx, so that OnMessagePosted
// is told of it in the order of the ids (issue #3831).
func TestStoredMessagesAreAnnounced(t *testing.T) {
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	inserts := []string{"insertChannelWideTx", "insertScopedTx"}
	storing := 0
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			var stores, rows, announced bool
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.CallExpr:
					stores = stores || slices.Contains(inserts, calledName(x))
					announced = announced || calledName(x) == "withMessageTx"
				case *ast.BasicLit:
					rows = rows || strings.Contains(x.Value, "INSERT INTO messages ")
				}
				return true
			})
			if stores {
				storing++
				if !announced {
					t.Errorf("%s: %s stores a message outside withMessageTx", name, fd.Name.Name)
				}
			}
			if rows && !slices.Contains(inserts, fd.Name.Name) {
				t.Errorf("%s: %s inserts into messages itself", name, fd.Name.Name)
			}
		}
	}
	if storing < 5 {
		t.Errorf("only %d functions found that store a message", storing)
	}
}

// postedWorld is a store with a channel, two members and a thread.
type postedWorld struct {
	s        *Store
	channel  int64
	ann, bob int64
	root     int64
}

func newPostedWorld(t *testing.T) *postedWorld {
	t.Helper()
	ctx := t.Context()
	w := &postedWorld{s: openTestStore(t)}
	ch, err := w.s.CreateChannel(ctx, "ops")
	if err != nil {
		t.Fatal(err)
	}
	w.channel = ch.ID
	for name, id := range map[string]*int64{"ann": &w.ann, "bob": &w.bob} {
		p, err := w.s.CreatePrincipal(ctx, PrincipalHuman, name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.s.AddChannelMember(ctx, "system", ch.ID, p.ID, 0); err != nil {
			t.Fatal(err)
		}
		*id = p.ID
	}
	root, err := w.s.InsertMessage(ctx, ch.ID, w.ann, "root")
	if err != nil {
		t.Fatal(err)
	}
	w.root = root.ID
	return w
}

// Each way to store a message tells the callback what the caller is told.
func TestOnMessagePosted(t *testing.T) {
	w := newPostedWorld(t)
	whisper := schema.Audience{Kind: schema.AudienceKindPrincipals, PrincipalIDs: []int64{w.ann, w.bob}}
	scoped, _, err := w.s.InsertScopedMessage(t.Context(), ScopedPost{ChannelID: w.channel, AuthorID: w.ann, Body: "psst", Audience: whisper})
	if err != nil {
		t.Fatal(err)
	}
	reply := func(root int64) func(context.Context) (Message, []int64, error) {
		return func(ctx context.Context) (Message, []int64, error) {
			return w.s.InsertReplyMessage(ctx, ReplyPost{ChannelID: w.channel, AuthorID: w.ann, RootID: root, Body: "x"},
				Reader{PrincipalID: w.ann, Scoped: true})
		}
	}
	post := func(author int64) func(context.Context) (Message, []int64, error) {
		return func(ctx context.Context) (Message, []int64, error) {
			m, err := w.s.InsertMessageV1(ctx, w.channel, author, "x", nil)
			return m, nil, err
		}
	}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	tests := []struct {
		name  string
		ctx   context.Context
		store func(context.Context) (Message, []int64, error)
		fails bool
	}{
		{"post", t.Context(), post(w.ann), false},
		{"reply", t.Context(), reply(w.root), false},
		{"scoped reply", t.Context(), reply(scoped.ID), false},
		{"scoped post", t.Context(), func(ctx context.Context) (Message, []int64, error) {
			return w.s.InsertScopedMessage(ctx, ScopedPost{ChannelID: w.channel, AuthorID: w.ann, Body: "x", Audience: whisper})
		}, false},
		{"refused post", t.Context(), post(9999), true},
		{"refused reply", t.Context(), reply(9999), true},
		{"abandoned post", gone, post(w.ann), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls []string
			w.s.OnMessagePosted(func(m Message, to []int64) func() {
				calls = append(calls, fmt.Sprintf("posted %+v to %v", m, to))
				return func() { calls = append(calls, "deliver") }
			})
			defer w.s.OnMessagePosted(nil)
			m, to, err := tt.store(tt.ctx)
			if tt.fails {
				if err == nil || len(calls) != 0 {
					t.Errorf("err = %v, calls = %q; want an error and no call", err, calls)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{fmt.Sprintf("posted %+v to %v", m, to), "deliver"}; !slices.Equal(calls, want) {
				t.Errorf("calls = %q, want %q", calls, want)
			}
		})
	}
}

// The callback is called in the order of the ids, one at a time, and a
// delivery that hangs holds up neither the other posts nor any other write.
func TestOnMessagePostedKeepsIDOrder(t *testing.T) {
	w := newPostedWorld(t)
	var told []int64 // written in turn only; -race says if it is not
	hang, hanging := make(chan struct{}), make(chan struct{})
	first := true
	w.s.OnMessagePosted(func(m Message, _ []int64) func() {
		told = append(told, m.ID)
		stuck := first
		first = false
		return func() {
			if stuck {
				close(hanging)
				<-hang
			}
		}
	})
	var stuck sync.WaitGroup
	stuck.Go(func() {
		if _, err := w.s.InsertMessage(context.Background(), w.channel, w.ann, "stuck"); err != nil {
			t.Error(err)
		}
	})
	defer stuck.Wait()
	defer close(hang)
	<-hanging

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 10 {
				if _, err := w.s.InsertMessage(ctx, w.channel, w.bob, "x"); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if _, err := w.s.AppendAuditEvent(ctx, "system", "test", "", ""); err != nil {
		t.Errorf("another write: %v", err)
	}
	if len(told) != 81 || !slices.IsSorted(told) {
		t.Errorf("told of %d messages, sorted %v: %v", len(told), slices.IsSorted(told), told)
	}
}

// A callback that panics does not keep the turn to write.
func TestOnMessagePostedPanicEndsTheTurn(t *testing.T) {
	w := newPostedWorld(t)
	boom := errors.New("boom")
	for _, inTurn := range []bool{true, false} {
		t.Run(fmt.Sprintf("in turn %v", inTurn), func(t *testing.T) {
			w.s.OnMessagePosted(func(Message, []int64) func() {
				if inTurn {
					panic(boom)
				}
				return func() { panic(boom) }
			})
			func() {
				defer func() {
					if got, _ := recover().(error); !errors.Is(got, boom) {
						t.Errorf("recovered %v, want the callback's panic", got)
					}
				}()
				_, _ = w.s.InsertMessage(t.Context(), w.channel, w.ann, "x")
			}()
			w.s.OnMessagePosted(nil)
			if _, err := w.s.InsertMessage(t.Context(), w.channel, w.ann, "next"); err != nil {
				t.Errorf("the next post: %v", err)
			}
		})
	}
}
