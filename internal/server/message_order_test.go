package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket/wsjson"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Issue #3831: a message is stored first and broadcast afterwards, and two
// posts at the same moment could reach the sockets the other way round.

// orderFixture is a scopedFixture with every way to post a message into ops.
type orderFixture struct {
	*scopedFixture
	root int64 // where a replay starts, and the start of the thread
	hook string
	// posts is one function per way, by name. Each returns the message's id,
	// or 0 after it has reported an error: they run on goroutines of the test.
	posts map[string]func(t *testing.T) int64
}

func newOrderFixture(t *testing.T) *orderFixture {
	t.Helper()
	f := &orderFixture{scopedFixture: newScopedFixture(t), hook: "order-hook"}
	f.root = f.mustPost(t, "ann", `{"body":"root"}`)
	if _, err := f.srv.store.CreateHook(t.Context(), "system", f.hook, f.ops.ID, f.p("wes").ID); err != nil {
		t.Fatal(err)
	}
	f.manifest(t, "aria", nil, schema.ChannelPermissionRead, schema.ChannelPermissionPost, schema.ChannelPermissionWhisper)
	olga := f.p("olga").ID
	rest := func(who, body string) func(*testing.T) int64 {
		return func(t *testing.T) int64 { return f.postID(t, who, body) }
	}
	mcp := func(args map[string]any) func(*testing.T) int64 {
		args["channel"], args["body"] = "ops", "mcp"
		return func(t *testing.T) int64 {
			out := f.mcpCall(t, f.p("aria").token, "post_message", args)
			var resp struct {
				Result struct {
					Structured schema.PostMessageResponseV2 `json:"structuredContent"`
				} `json:"result"`
			}
			if err := json.Unmarshal([]byte(out.body), &resp); err != nil || out.isError {
				t.Errorf("post_message %v = %s (%v)", args, out.body, err)
			}
			return resp.Result.Structured.Message.ID
		}
	}
	f.posts = map[string]func(t *testing.T) int64{
		"post":        rest("ann", `{"body":"post"}`),
		"reply":       rest("nina", fmt.Sprintf(`{"body":"reply","thread_root_id":%d}`, f.root)),
		"whisper":     rest("ann", `{"body":"psst",`+whisperAudience(olga)+`}`),
		"mcp post":    mcp(map[string]any{}),
		"mcp reply":   mcp(map[string]any{"thread_root_id": f.root}),
		"mcp whisper": mcp(map[string]any{"audience": map[string]any{"kind": "principals", "principal_ids": []int64{olga}}}),
		"webhook": func(t *testing.T) int64 {
			res := f.callREST(t, http.MethodPost, "/v1/hooks/"+f.hook, "", `{"body":"hook"}`)
			var resp schema.PostMessageResponseV1
			if err := json.Unmarshal([]byte(res.body), &resp); err != nil || res.status != http.StatusCreated {
				t.Errorf("webhook = %d %s (%v)", res.status, res.body, err)
			}
			return resp.Message.ID
		},
	}
	return f
}

// postAtOnce runs every way to post rounds times, all at the same time, and
// returns the ids, sorted. Every third handler is slow to get from its commit
// to the delivery, as it is on a busy server.
func (f *orderFixture) postAtOnce(t *testing.T, rounds int) []int64 {
	t.Helper()
	f.srv.beforeDelivery = func(m store.Message) {
		if m.ID%3 == 0 {
			time.Sleep(time.Millisecond)
		}
	}
	var mu sync.Mutex
	var ids []int64
	var wg sync.WaitGroup
	for _, post := range f.posts {
		for range 3 {
			wg.Go(func() {
				for range rounds {
					id := post(t)
					mu.Lock()
					ids = append(ids, id)
					mu.Unlock()
				}
			})
		}
	}
	wg.Wait()
	slices.Sort(ids)
	return ids
}

// readToEnd reads frames up to the message "end" and returns their ids. It
// never calls FailNow, so it may run on a goroutine of the test.
func (s *socket) readToEnd(t *testing.T) []int64 {
	t.Helper()
	var ids []int64
	for {
		id, end, err := s.next()
		if err != nil {
			t.Errorf("read after %d frames: %v", len(ids), err)
			return ids
		}
		if ids = append(ids, id); end {
			return ids
		}
	}
}

// next reads one frame: its message's id, and whether it is the message "end".
func (s *socket) next() (id int64, end bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var m struct {
		ID   int64  `json:"id"`
		Body string `json:"body"`
	}
	err = wsjson.Read(ctx, s.conn, &m)
	return m.ID, m.Body == "end", err
}

// orderFaults says how got differs from want: what came after a higher id,
// what is missing, and what came twice.
func orderFaults(got, want []int64) string {
	var swapped, lost, doubled []int64
	seen := map[int64]int{}
	for i, id := range got {
		if seen[id]++; seen[id] == 2 {
			doubled = append(doubled, id)
		}
		if i > 0 && id < got[i-1] {
			swapped = append(swapped, id)
		}
	}
	for _, id := range want {
		if seen[id] == 0 {
			lost = append(lost, id)
		}
	}
	return fmt.Sprintf("%d frames, want %d; after a higher id %v, lost %v, doubled %v", len(got), len(want), swapped, lost, doubled)
}

// wide is the ids above root that v0 and v1 and the Broadcaster are sent.
func (f *orderFixture) wide(t *testing.T) []int64 {
	t.Helper()
	msgs, err := f.srv.store.ListVisibleMessages(t.Context(), f.ops.ID, store.Reader{PrincipalID: f.p("olga").ID}, f.root, 10000)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, m := range msgs {
		ids = append(ids, m.ID)
	}
	return ids
}

// orderSockets are the message sockets, by version.
var orderSockets = []struct {
	name, path string
	scoped     bool // is sent the whispers to its reader
}{
	{"v0", "/v0/ws?channel=ops", false},
	{"v1", "/v1/ws?channel=ops", false},
	{"v2", "/v2/ws?channel=ops", true},
	{"v2 after a replay", "/v2/ws?channel=ops&after=%d", true},
}

// open opens one of orderSockets as olga. A replay starts after the root.
func (f *orderFixture) open(t *testing.T, path string) *socket {
	t.Helper()
	if strings.Contains(path, "%d") {
		path = fmt.Sprintf(path, f.root)
	}
	s := openSocket(t, f.base, path, f.p("olga").token)
	if s.status != http.StatusSwitchingProtocols {
		t.Fatalf("%s: %d %s", path, s.status, s.body)
	}
	return s
}

// A post whose handler is held between its commit and the delivery is passed
// by the next post. Whatever way it was posted, every socket gets it first,
// and gets it without waiting for its handler.
func TestHeldPostIsDeliveredFirst(t *testing.T) {
	f := newOrderFixture(t)
	hold := holdDeliveries(f.srv)
	for name, post := range f.posts {
		t.Run(name, func(t *testing.T) {
			socks := make([]*socket, len(orderSockets))
			for i, tt := range orderSockets {
				socks[i] = f.open(t, tt.path)
			}
			tapped := len(f.rec.seen())
			held := hold(t)
			done := make(chan int64, 1)
			go func() { done <- post(t) }()
			low := held.wait(t)
			high := f.mustPost(t, "ann", `{"body":"high"}`)

			scoped := strings.Contains(name, "whisper")
			next := func(i int, want int64) {
				t.Helper()
				if id, _, err := socks[i].next(); err != nil || id != want {
					t.Fatalf("%s: got %d (%v), want %d of the posts %d and %d", orderSockets[i].name, id, err, want, low, high)
				}
			}
			for i, tt := range orderSockets {
				if !scoped || tt.scoped {
					next(i, low)
				}
				next(i, high)
			}
			held.release()
			if id := <-done; id != low {
				t.Errorf("the held post answered %d, want %d", id, low)
			}
			// Nothing is sent again when the held handler goes on.
			end := f.mustPost(t, "ann", `{"body":"end"}`)
			for i := range orderSockets {
				next(i, end)
				_ = socks[i].conn.CloseNow()
			}
			want := []int64{low, high, end}
			if scoped {
				want = want[1:]
			}
			if got := f.rec.seen()[tapped:]; !slices.Equal(got, want) {
				t.Errorf("Broadcaster tap: got %v, want %v", got, want)
			}
			f.root = end
		})
	}
}

// stallingBroadcaster stops in the first message it is given, before it passes
// it on. It lets any other through meanwhile (sync.Once would hold them too).
type stallingBroadcaster struct {
	Broadcaster
	begun   atomic.Bool
	stalled chan struct{}
	gate    chan struct{}
}

func (b *stallingBroadcaster) BroadcastMessage(ctx context.Context, m schema.MessageV0) {
	if !b.begun.Swap(true) {
		close(b.stalled)
		<-b.gate
	}
	b.Broadcaster.BroadcastMessage(ctx, m)
}

// One handler sends at a time. A post that commits while another's message is
// on its way out waits for it instead of passing it.
func TestPostWaitsForTheMessageBeingSent(t *testing.T) {
	f := newOrderFixture(t)
	slow := &stallingBroadcaster{Broadcaster: f.srv.broadcaster, stalled: make(chan struct{}), gate: make(chan struct{})}
	release := sync.OnceFunc(func() { close(slow.gate) })
	t.Cleanup(release)
	f.srv.broadcaster = slow
	tapped := len(f.rec.seen())

	first, second := make(chan int64, 1), make(chan int64, 1)
	go func() { first <- f.postID(t, "ann", `{"body":"first"}`) }()
	select {
	case <-slow.stalled:
	case <-time.After(10 * time.Second):
		t.Fatal("the first post was not sent")
	}
	go func() { second <- f.postID(t, "nina", `{"body":"second"}`) }()
	select {
	case id := <-second:
		t.Errorf("post %d was sent while the one before it was on its way", id)
		second <- id
	case <-time.After(200 * time.Millisecond):
	}
	release()
	want := []int64{<-first, <-second}
	if got := f.rec.seen()[tapped:]; !slices.Equal(got, want) {
		t.Errorf("Broadcaster tap: got %v, want %v", got, want)
	}
}

// The same for a server bot's reply, the one way to post that needs a world of
// its own, and for the events socket, which is told of every new message too.
func TestHeldBotReplyIsDeliveredFirst(t *testing.T) {
	w := newBotWorld(t)
	base := wsTestServer(t, w.srv)
	trigger := w.post(t, w.carolTok, schema.PostMessageRequestV2{Body: "@helper hello"})
	messages := openSocket(t, base, "/v2/ws?channel=general", w.aliceTok)
	events := openSocket(t, base, "/v1/events/ws?channel=general", w.aliceTok)
	for _, s := range []*socket{messages, events} {
		if s.status != http.StatusSwitchingProtocols {
			t.Fatalf("socket: %d %s", s.status, s.body)
		}
	}
	held := holdDeliveries(w.srv)(t)
	done := make(chan int, 1)
	go func() { done <- w.reply(t, trigger.ID, "an answer").Code }()
	low := held.wait(t)
	high := w.post(t, w.carolTok, schema.PostMessageRequestV2{Body: "high"}).ID

	for _, tt := range []struct {
		name string
		s    *socket
	}{{"messages", messages}, {"events", events}} {
		var got []int64
		for len(got) < 2 {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			var m struct {
				Schema string `json:"schema"`
				ID     int64  `json:"id"`
			}
			err := wsjson.Read(ctx, tt.s.conn, &m)
			cancel()
			if err != nil {
				t.Fatalf("%s: read after %v: %v", tt.name, got, err)
			}
			if m.Schema == schema.MessageSchemaV2 {
				got = append(got, m.ID)
			}
		}
		if want := []int64{low, high}; !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", tt.name, got, want)
		}
	}
	held.release()
	if code := <-done; code != http.StatusCreated {
		t.Errorf("the reply answered %d", code)
	}
}

// A reader gets the later of two posts while the earlier one's handler is
// held, disconnects, and resumes with the highest id it has: it gets the
// earlier post too, and each once.
func TestResumeAfterHeldPost(t *testing.T) {
	f := newOrderFixture(t)
	hold := holdDeliveries(f.srv)
	for name, post := range f.posts {
		for frames := 1; frames <= 2; frames++ {
			t.Run(fmt.Sprintf("%s, disconnect after %d", name, frames), func(t *testing.T) {
				f.root = f.mustPost(t, "ann", `{"body":"before"}`)
				s := f.open(t, "/v2/ws?channel=ops&after=%d")
				held := hold(t)
				done := make(chan int64, 1)
				go func() { done <- post(t) }()
				low := held.wait(t)
				high := f.mustPost(t, "ann", `{"body":"high"}`)
				var got []int64
				for range frames {
					id, _, err := s.next()
					if err != nil {
						t.Fatal(err)
					}
					got = append(got, id)
				}
				_ = s.conn.CloseNow()
				held.release()
				<-done
				f.root = slices.Max(got)
				s = f.open(t, "/v2/ws?channel=ops&after=%d")
				end := f.mustPost(t, "ann", `{"body":"end"}`)
				got = append(got, s.readToEnd(t)...)
				if want := []int64{low, high, end}; !slices.Equal(got, want) {
					t.Errorf("got %v, want %v: %s", got, want, orderFaults(got, want))
				}
			})
		}
	}
}

// A message that a reader already has from the history, or from an earlier
// replay, is not sent again when its delivery comes after the reader resumed.
func TestResumeDoesNotRepeatAMessageStillBeingDelivered(t *testing.T) {
	f := newOrderFixture(t)
	hold := holdDeliveries(f.srv)
	for _, tt := range []struct {
		name  string
		after func(low int64) int64
		again bool // the replay sends it
	}{
		{"resumes after it", func(low int64) int64 { return low }, false},
		{"resumes before it", func(low int64) int64 { return low - 1 }, true},
		{"names a later id", func(low int64) int64 { return low + 1000 }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			held := hold(t)
			done := make(chan int64, 1)
			go func() { done <- f.posts["post"](t) }()
			low := held.wait(t)
			f.root = tt.after(low)
			s := f.open(t, "/v2/ws?channel=ops&after=%d")
			held.release()
			<-done
			want := []int64{f.mustPost(t, "ann", `{"body":"end"}`)}
			if tt.again {
				want = []int64{low, want[0]}
			}
			if got := s.readToEnd(t); !slices.Equal(got, want) {
				t.Errorf("got %v, want %v: %s", got, want, orderFaults(got, want))
			}
		})
	}
}

// heldPost is one post whose handler waits before it delivers.
type heldPost struct {
	stored  chan int64
	release func()
}

// wait returns the id of the post once it is committed.
func (h *heldPost) wait(t *testing.T) int64 {
	t.Helper()
	select {
	case id := <-h.stored:
		return id
	case <-time.After(10 * time.Second):
		t.Fatal("the post was not stored")
		return 0
	}
}

// holdDeliveries installs the seam between commit and delivery and returns the
// function that holds the next post, and only that one.
func holdDeliveries(srv *Server) func(t *testing.T) *heldPost {
	type held struct {
		stored chan int64
		gate   chan struct{}
	}
	var next atomic.Pointer[held]
	srv.beforeDelivery = func(m store.Message) {
		if h := next.Swap(nil); h != nil {
			h.stored <- m.ID
			<-h.gate
		}
	}
	return func(t *testing.T) *heldPost {
		h := &held{stored: make(chan int64, 1), gate: make(chan struct{})}
		next.Store(h)
		p := &heldPost{stored: h.stored, release: sync.OnceFunc(func() { close(h.gate) })}
		t.Cleanup(p.release)
		return p
	}
}

// Many posts at the same moment, by every way there is to post: each socket
// gets them in the order of their ids, once.
func TestMessagesArriveInIDOrder(t *testing.T) {
	f := newOrderFixture(t)
	const readers = 3
	got := make([][readers][]int64, len(orderSockets))
	var wg sync.WaitGroup
	for i, tt := range orderSockets {
		for r := range readers {
			s := f.open(t, tt.path)
			wg.Go(func() { got[i][r] = s.readToEnd(t) })
		}
	}
	all := f.postAtOnce(t, 5)
	all = append(all, f.mustPost(t, "ann", `{"body":"end"}`))
	wg.Wait()
	wide := f.wide(t)
	for i, tt := range orderSockets {
		want := wide
		if tt.scoped {
			want = all
		}
		for r := range readers {
			if !slices.Equal(got[i][r], want) {
				t.Errorf("%s, reader %d: %s", tt.name, r, orderFaults(got[i][r], want))
			}
		}
	}
	if seen := f.rec.seen()[1:]; !slices.Equal(seen, wide) {
		t.Errorf("Broadcaster tap: %s", orderFaults(seen, wide))
	}
}

// Readers that disconnect after every few frames and resume with the highest
// id they have get every message they may see, once, while many are posted.
func TestResumeMissesNoMessage(t *testing.T) {
	f := newOrderFixture(t)
	const readers = 8
	got := make([][]int64, readers)
	var wg sync.WaitGroup
	for r := range readers {
		wg.Go(func() {
			cursor := f.root
			for end := false; !end; {
				s := openSocket(t, f.base, fmt.Sprintf("/v2/ws?channel=ops&after=%d", cursor), f.p("olga").token)
				for n := 0; n <= r%4 && !end; n++ {
					var id int64
					var err error
					if id, end, err = s.next(); err != nil {
						t.Errorf("reader %d after %d: %v", r, cursor, err)
						return
					}
					got[r] = append(got[r], id)
					cursor = max(cursor, id)
				}
				_ = s.conn.CloseNow()
			}
		})
	}
	all := f.postAtOnce(t, 5)
	all = append(all, f.mustPost(t, "ann", `{"body":"end"}`))
	wg.Wait()
	for r, ids := range got {
		if !slices.Equal(ids, all) {
			t.Errorf("reader %d: %s", r, orderFaults(ids, all))
		}
	}
}
