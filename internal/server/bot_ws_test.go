package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// A server bot's stream (issue #2926, server-chatbots.md §2.2(2), §2.2(3),
// §2.4): resume=1 only, the frame gate on every live and swept frame, the
// server-held cursor and its bootstrap boundary, and the cutoff.

// readFrames reads every message frame of conn into the returned channel,
// which closes when the socket does. (A read whose context ends closes the
// socket, so the tests read on their own goroutine and wait on this.)
func readFrames(conn *websocket.Conn) <-chan schema.MessageV2 {
	out := make(chan schema.MessageV2, 64)
	go func() {
		defer close(out)
		for {
			_, data, err := conn.Read(context.Background())
			if err != nil {
				return
			}
			var m schema.MessageV2
			if json.Unmarshal(data, &m) == nil && m.ID != 0 {
				out <- m
			}
		}
	}()
	return out
}

// collect gathers frames. It first waits, up to 10 s, until every id in want
// has arrived, and then until d passes with no frame, so that nothing more, and
// nothing twice, is seen. It also ends when the socket closes. It returns all
// it saw, whether or not the wanted frames came.
func collect(frames <-chan schema.MessageV2, d time.Duration, want ...int64) []schema.MessageV2 {
	var got []schema.MessageV2
	missing := map[int64]bool{}
	for _, id := range want {
		missing[id] = true
	}
	deadline := time.After(10 * time.Second)
	for {
		end := deadline
		if len(missing) == 0 {
			end = time.After(d)
		}
		select {
		case m, ok := <-frames:
			if !ok {
				return got
			}
			got = append(got, m)
			delete(missing, m.ID)
		case <-end:
			return got
		}
	}
}

func frameIDs(ms []schema.MessageV2) map[int64]int {
	out := map[int64]int{}
	for _, m := range ms {
		out[m.ID]++
	}
	return out
}

// storePost stores a message as alice through the store, with no hub
// broadcast: a broadcast delayed past everything, or lost.
func (w *botWorld) storePost(t *testing.T, body string) store.Message {
	t.Helper()
	m, err := w.srv.store.InsertMessageV1(context.Background(), w.general.ID, w.alice.ID, body, nil, store.PostingAuthenticated)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// botSocket dials the helper's stream. The socket is admitted when the dial
// returns: botStreamAdmit subscribes and starts the cursor before the upgrade.
func (w *botWorld) botSocket(t *testing.T, base string) <-chan schema.MessageV2 {
	t.Helper()
	return readFrames(dialBot(t, base+"/v2/ws?channel=general&resume=1", w.helperTok))
}

// watchSweeps sets the swept hook and returns a wait for a sweep that left the
// cursor at or past id: the server has then decided every message up to id, and
// sends none of them again. Call it before the socket is dialled.
func (w *botWorld) watchSweeps(t *testing.T) func(id int64) {
	t.Helper()
	var cursor atomic.Int64
	w.srv.botHooks.swept = func(_, c int64) {
		for old := cursor.Load(); c > old && !cursor.CompareAndSwap(old, c); old = cursor.Load() {
		}
	}
	return func(id int64) {
		t.Helper()
		waitFor(t, fmt.Sprintf("a sweep past message %d", id), func() bool { return cursor.Load() >= id })
	}
}

// waitBotSocketsGone waits until the server has no socket of the helper left,
// so that a closed one cannot still sweep and move the cursor.
func (w *botWorld) waitBotSocketsGone(t *testing.T) {
	t.Helper()
	_, credID, err := w.srv.store.ResolveCredentialDetail(context.Background(), w.helperTok)
	if err != nil {
		t.Fatal(err)
	}
	waitSockets(t, w.srv, credID, 0)
}

// The connection rules: resume=1 is required, after is refused with
// bot_route (audited) whatever its value, every other socket kind refuses
// the bot, and a hosted bot is refused at admission.
func TestBotStreamAdmission(t *testing.T) {
	w := newBotWorld(t)
	for _, tt := range []struct {
		name, path string
		status     int
		code       string
	}{
		{"no resume", "/v2/ws?channel=general", http.StatusBadRequest, "invalid_request"},
		{"after=0", "/v2/ws?channel=general&resume=1&after=0", http.StatusForbidden, schema.ErrorCodeBotRoute},
		{"after", "/v2/ws?channel=general&after=5", http.StatusForbidden, schema.ErrorCodeBotRoute},
		{"v1", "/v1/ws?channel=general", http.StatusForbidden, schema.ErrorCodeBotRoute},
		{"events", "/v1/events/ws?channel=general", http.StatusForbidden, schema.ErrorCodeBotRoute},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assertErrorBody(t, w.do(t, http.MethodGet, tt.path, w.helperTok, ""), tt.status, tt.code)
		})
	}
	if !w.denied(t, schema.ErrorCodeBotRoute) {
		t.Fatal("after was not audited")
	}
	t.Run("hosted", func(t *testing.T) {
		hosted := botTestProfile(true)
		hosted.ProviderLocality = schema.BotLocalityHosted
		hosted.ProviderEndpoint = "https://api.example.com"
		hosted.ProviderRetention = "kept 30 days"
		if _, err := w.srv.store.PutBotProfile(context.Background(), "system", w.helper.ID, hosted, w.srv.now()); err != nil {
			t.Fatal(err)
		}
		assertErrorBody(t, w.do(t, http.MethodGet, "/v2/ws?channel=general&resume=1", w.helperTok, ""), http.StatusForbidden, schema.ErrorCodeBotHostedUnavailable)
	})
}

// The frame gate on live frames, across scopes: a mention, a reply in a
// thread whose root mentions the bot, a whisper to the bot alone; never a
// message that does not invoke, a whisper with another agent, a whisper not
// to the bot, a net message, an edit (not even one that adds the mention),
// or the bot's own reply.
func TestBotStreamFrameGate(t *testing.T) {
	w := newBotWorld(t)
	ctx := context.Background()
	net, err := w.srv.store.CreateNet(ctx, "system", w.general.ID, "ops", w.root.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{w.alice.ID, w.helper.ID} {
		if _, err := w.srv.store.PutNetMember(ctx, "system", w.general.ID, "ops", id, schema.NetRoleMember, w.root.ID); err != nil {
			t.Fatal(err)
		}
	}
	// The edit below is a gate input, and may discard a frame gated across
	// it; the sweep sends that one.
	w.srv.botSweepInterval = 30 * time.Millisecond
	waitSwept := w.watchSweeps(t)
	base := wsTestServer(t, w.srv)
	frames := w.botSocket(t, base)

	mention := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "@helper hello"})
	inThread := w.post(t, w.carolTok, schema.PostMessageRequestV2{Body: "in the thread", ThreadRootID: mention.ID})
	toBot := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "psst", Audience: w.whisper(w.alice.ID, w.helper.ID)})
	plain := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "no mention"})
	withAgent := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "two agents", Audience: w.whisper(w.alice.ID, w.helper.ID, w.bot.ID)})
	notBot := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "@helper not you", Audience: w.whisper(w.alice.ID, w.carol.ID)})
	onNet := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "@helper on the net", Audience: &schema.Audience{Kind: schema.AudienceKindNet, NetID: net.ID}})
	if rec := w.do(t, http.MethodPut, fmt.Sprintf("/v2/channels/general/messages/%d/body", plain.ID), w.aliceTok, `{"body":"@helper now"}`); rec.Code != http.StatusOK {
		t.Fatalf("edit = %d %s", rec.Code, rec.Body)
	}
	rec := w.reply(t, mention.ID, "an answer")
	if rec.Code != http.StatusCreated {
		t.Fatalf("reply = %d %s", rec.Code, rec.Body)
	}
	var answer schema.PostMessageResponseV2
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}

	// The reply is the last message: once the cursor has passed it, every
	// message above has been gated.
	waitSwept(answer.Message.ID)
	got := frameIDs(collect(frames, 300*time.Millisecond, mention.ID, inThread.ID, toBot.ID))
	for _, id := range []int64{mention.ID, inThread.ID, toBot.ID} {
		if got[id] != 1 {
			t.Errorf("message %d sent %d times, want once", id, got[id])
		}
	}
	for _, id := range []int64{plain.ID, withAgent.ID, notBot.ID, onNet.ID} {
		if got[id] != 0 {
			t.Errorf("message %d was sent", id)
		}
	}
	if len(got) != 3 {
		t.Errorf("frames %v, want exactly the three triggers", got)
	}
}

// The checkpoint (design §2.4): the bootstrap stores the tail B after the
// hub subscription is registered; a post committed between the two, its
// broadcast buffered, is below the floor and never sent; one committed after
// B whose broadcast is lost is sent by the first sweep; a post while no
// socket is open is sent after the reconnect; a re-add starts at the tail.
func TestBotStreamCheckpoint(t *testing.T) {
	w := newBotWorld(t)
	w.srv.botSweepInterval = 30 * time.Millisecond
	before := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "@helper before the bot connects"})
	var below store.Message
	w.srv.botHooks.afterSubscribe = func() {
		below = w.storePost(t, "@helper between registration and the tail")
		w.srv.hub.BroadcastMessageV1(context.Background(), messageV1FromStore(below))
	}
	waitSwept := w.watchSweeps(t)
	base := wsTestServer(t, w.srv)
	conn := dialBot(t, base+"/v2/ws?channel=general&resume=1", w.helperTok)
	frames := readFrames(conn)
	above := w.storePost(t, "@helper after B, broadcast lost")

	got := frameIDs(collect(frames, 200*time.Millisecond, above.ID))
	if got[before.ID] != 0 || got[below.ID] != 0 {
		t.Fatalf("frames %v hold a post at or below B (%d, %d)", got, before.ID, below.ID)
	}
	if got[above.ID] != 1 {
		t.Fatalf("frames %v lack the post after B (%d), once", got, above.ID)
	}

	// Disconnected: a post now is sent after the reconnect, once.
	// The cursor is stored past the post first, and the old socket is gone
	// before the next post, so it cannot take that one.
	waitSwept(above.ID)
	_ = conn.Close(websocket.StatusNormalClosure, "")
	w.waitBotSocketsGone(t)
	missed := w.storePost(t, "@helper while the bot was away")
	w.srv.botHooks.afterSubscribe = nil
	frames = w.botSocket(t, base)
	got = frameIDs(collect(frames, 200*time.Millisecond, missed.ID))
	if got[missed.ID] != 1 || got[above.ID] != 0 {
		t.Fatalf("after the reconnect frames %v: want %d once and not %d again", got, missed.ID, above.ID)
	}

	// Removed and re-added: the cursor went with the membership, and the
	// new one starts at the tail.
	ctx := context.Background()
	if _, err := w.srv.store.RemoveChannelMember(ctx, "system", w.general.ID, w.helper.ID); err != nil {
		t.Fatal(err)
	}
	gone := w.storePost(t, "@helper while the bot was not a member")
	if _, err := w.srv.store.AddChannelMember(ctx, "system", w.general.ID, w.helper.ID, 0); err != nil {
		t.Fatal(err)
	}
	frames = w.botSocket(t, base)
	fresh := w.storePost(t, "@helper after the re-add")
	got = frameIDs(collect(frames, 200*time.Millisecond, fresh.ID))
	if got[gone.ID] != 0 || got[fresh.ID] != 1 {
		t.Fatalf("after the re-add frames %v: want %d once and not %d", got, fresh.ID, gone.ID)
	}
}

// A trigger older than the stale window is skipped by the sweep, and the
// cursor still passes it.
func TestBotStreamSkipsStaleTriggers(t *testing.T) {
	w := newBotWorld(t)
	w.srv.botSweepInterval = 30 * time.Millisecond
	var offset atomic.Int64
	w.srv.now = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	waitSwept := w.watchSweeps(t)
	base := wsTestServer(t, w.srv)
	conn := dialBot(t, base+"/v2/ws?channel=general&resume=1", w.helperTok)
	_ = conn.Close(websocket.StatusNormalClosure, "")
	w.waitBotSocketsGone(t)
	old := w.storePost(t, "@helper long ago")
	offset.Store(int64(store.BotStaleTrigger + time.Minute))
	frames := w.botSocket(t, base)
	// The stale sweep is done before the clock is turned back.
	waitSwept(old.ID)
	if got := frameIDs(collect(frames, 150*time.Millisecond)); got[old.ID] != 0 {
		t.Fatalf("the stale trigger %d was sent", old.ID)
	}
	// The clock back: the cursor has passed the stale trigger, so it stays
	// unsent, and a fresh one is sent.
	offset.Store(0)
	fresh := w.storePost(t, "@helper now")
	got := frameIDs(collect(frames, 200*time.Millisecond, fresh.ID))
	if got[old.ID] != 0 || got[fresh.ID] != 1 {
		t.Fatalf("frames %v: want %d once and never %d", got, fresh.ID, old.ID)
	}
}

// The cutoff (design §2.2(3)): a frame gated while a change to the gate's
// inputs is in flight is discarded, whatever the change; when the frame
// still passes after it (the change rolled back, or concerned another
// bot), the next sweep sends it, once.
func TestBotStreamCutoffRedelivers(t *testing.T) {
	w := newBotWorld(t)
	w.srv.botSweepInterval = 40 * time.Millisecond
	var once sync.Once
	var discarded atomic.Bool
	w.srv.botHooks.afterGate = func(int64) {
		once.Do(func() {
			// A change begins and ends (it rolled back) between the gate and
			// the send.
			w.srv.bots.begin()()
			discarded.Store(true)
		})
	}
	base := wsTestServer(t, w.srv)
	frames := w.botSocket(t, base)
	trigger := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "@helper are you there?"})
	got := frameIDs(collect(frames, 300*time.Millisecond, trigger.ID))
	if !discarded.Load() {
		t.Fatal("the hook never ran")
	}
	if got[trigger.ID] != 1 {
		t.Fatalf("frames %v: the discarded trigger %d was not redelivered once", got, trigger.ID)
	}
}

// Overlapping changes: two in flight, one ended; a stamp taken in between is
// not stable, and one taken after both ended is.
func TestBotGateOverlappingChanges(t *testing.T) {
	var g botGate
	endA := g.begin()
	endB := g.begin()
	endA()
	mid := g.snapshot()
	if g.current(mid) {
		t.Fatal("a stamp with a change in flight holds")
	}
	endB()
	if g.current(mid) {
		t.Fatal("a stamp from before the second change ended holds")
	}
	after := g.snapshot()
	if !g.current(after) {
		t.Fatal("a stamp after both changes does not hold")
	}
}

// A reply gated before an edit that removes the root's mention is not sent:
// the edit is a gate input, so the frame is discarded, and the sweep finds
// the reply no longer invokes the bot.
func TestBotStreamRootEditCutsOff(t *testing.T) {
	w := newBotWorld(t)
	w.srv.botSweepInterval = 40 * time.Millisecond
	waitSwept := w.watchSweeps(t)
	base := wsTestServer(t, w.srv)
	root := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "@helper a thread"})
	var once sync.Once
	w.srv.botHooks.afterGate = func(id int64) {
		once.Do(func() {
			rec := w.do(t, http.MethodPut, fmt.Sprintf("/v2/channels/general/messages/%d/body", root.ID), w.aliceTok, `{"body":"never mind"}`)
			if rec.Code != http.StatusOK {
				t.Errorf("edit = %d %s", rec.Code, rec.Body)
			}
		})
	}
	frames := w.botSocket(t, base)
	reply := w.post(t, w.carolTok, schema.PostMessageRequestV2{Body: "a reply", ThreadRootID: root.ID})
	waitSwept(reply.ID)
	got := frameIDs(collect(frames, 300*time.Millisecond))
	if got[reply.ID] != 0 {
		t.Fatalf("the reply %d was sent after its root stopped mentioning the bot", reply.ID)
	}
}

// Queued frames and the bot's removal from the channel: when the removal
// lands between the gate and the send, nothing is written.
func TestBotStreamRemovalWritesNothing(t *testing.T) {
	w := newBotWorld(t)
	base := wsTestServer(t, w.srv)
	var once sync.Once
	removed := make(chan struct{})
	w.srv.botHooks.afterGate = func(int64) {
		once.Do(func() {
			defer close(removed)
			rec := w.do(t, http.MethodDelete, fmt.Sprintf("/v1/channels/general/members/%d", w.helper.ID), w.rootTok, "")
			if rec.Code/100 != 2 {
				t.Errorf("remove = %d %s", rec.Code, rec.Body)
			}
		})
	}
	frames := w.botSocket(t, base)
	for i := range 3 {
		w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: fmt.Sprintf("@helper %d", i)})
	}
	waitOr(t, removed, "the removal between a gate and its send")
	if got := collect(frames, 300*time.Millisecond); len(got) != 0 {
		t.Fatalf("%d frames written across the removal", len(got))
	}
}

// A read grant the sponsor's ceiling suspends stops the frames at the gate
// itself (issue #3417): the sponsor's membership ends in the store alone, so
// no route closes the socket and no generation moves, and the next trigger is
// not written. The gate's refusal closes the socket.
func TestBotStreamSuspendedReadWritesNothing(t *testing.T) {
	w := newBotWorld(t)
	sponsor := w.sponsoredByOperator(t)
	base := wsTestServer(t, w.srv)
	conn := dialBot(t, base+"/v2/ws?channel=general&resume=1", w.helperTok)
	frames := readFrames(conn)
	first := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "@helper within the ceiling"})
	if got := frameIDs(collect(frames, 50*time.Millisecond, first.ID)); got[first.ID] != 1 {
		t.Fatalf("frames %v before the change, want %d once", got, first.ID)
	}
	if _, err := w.srv.store.RemoveChannelMember(context.Background(), "system", w.general.ID, sponsor.ID); err != nil {
		t.Fatal(err)
	}
	w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "@helper above the ceiling"})
	select {
	case m, open := <-frames:
		if open {
			t.Fatalf("frame %d written under a suspended read grant", m.ID)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the socket stayed open under a suspended read grant")
	}
}

// Disabling the bot closes its socket and refuses it everywhere with
// bot_disabled, as the dispositions walk checks route by route.
func TestBotStreamDisableCloses(t *testing.T) {
	w := newBotWorld(t)
	base := wsTestServer(t, w.srv)
	conn := dialBot(t, base+"/v2/ws?channel=general&resume=1", w.helperTok)
	if rec := w.putProfile(t, w.helper.ID, botTestProfile(false)); rec.Code/100 != 2 {
		t.Fatalf("disable = %d %s", rec.Code, rec.Body)
	}
	waitClosed(t, "bot", conn)
	assertErrorBody(t, w.do(t, http.MethodGet, "/v2/ws?channel=general&resume=1", w.helperTok, ""), http.StatusForbidden, schema.ErrorCodeBotDisabled)
}

// The cutoff's one allowance (design §2.2(3)): a change that commits between
// a frame's send check and its write leaves that frame, of the old
// generation, written, and no other. Three triggers are gated in one replay
// page under one stamp; the policy turns the bot away while the first is
// between its check and its write (the beforeWrite hook, a barrier inside
// the stream, no sleep). The first is written; the other two fail the send
// check and are discarded, and the next sweep, under the new policy, passes
// them by. A marker posted once the policy is back is the next frame.
func TestBotStreamCommitBeforeWriteLeavesOneFrame(t *testing.T) {
	ctx := context.Background()
	w := newBotWorld(t)
	setPolicy := func(bots schema.ChannelBotsPolicy) {
		t.Helper()
		if _, err := w.srv.store.PutChannelBotPolicy(ctx, "system", w.general.ID, schema.PutChannelBotPolicyRequestV1{Bots: bots}, w.srv.now()); err != nil {
			t.Fatal(err)
		}
	}
	setPolicy(schema.ChannelBotsAny)
	// The cursor at the tail, as a first connection leaves it, so the
	// triggers below are the reconnect's replay.
	epoch, err := w.srv.store.BotMembershipEpoch(ctx, w.helper.ID, w.general.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.srv.store.BotCursorStart(ctx, w.helper.ID, w.general.ID, epoch, w.srv.now()); err != nil {
		t.Fatal(err)
	}
	triggers := []store.Message{w.storePost(t, "@helper one"), w.storePost(t, "@helper two"), w.storePost(t, "@helper three")}

	swept := make(chan int64, 64)
	w.srv.botSweepInterval = 10 * time.Millisecond
	w.srv.botHooks.swept = func(_, c int64) {
		select {
		case swept <- c:
		default:
		}
	}
	var once sync.Once
	committed := make(chan struct{})
	w.srv.botHooks.beforeWrite = func(int64) {
		once.Do(func() {
			end := w.srv.bots.begin()
			setPolicy(schema.ChannelBotsOff)
			end()
			close(committed)
		})
	}
	frames := w.botSocket(t, wsTestServer(t, w.srv))
	deadline := time.After(10 * time.Second)
	wait := func(what string) {
		t.Helper()
		select {
		case <-swept:
		case <-deadline:
			t.Fatalf("no %s sweep", what)
		}
	}
	wait("replay")
	select {
	case <-committed:
	case <-deadline:
		t.Fatal("the change never ran between a check and a write")
	}
	wait("second")
	setPolicy(schema.ChannelBotsAny)
	marker := w.storePost(t, "@helper marker")
	var got []int64
	for done := false; !done; {
		select {
		case m, ok := <-frames:
			if !ok {
				t.Fatalf("the socket closed after %v", got)
			}
			got = append(got, m.ID)
			done = m.ID == marker.ID
		case <-deadline:
			t.Fatalf("frames %v: the marker %d never came", got, marker.ID)
		}
	}
	if len(got) != 2 || got[0] != triggers[0].ID {
		t.Fatalf("frames %v, want the in-flight trigger %d and then the marker %d alone", got, triggers[0].ID, marker.ID)
	}
}
