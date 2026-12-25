package push

import (
	"testing"
	"time"
)

// Ring and end-of-ringing posts (issue #2867) are wakes like any other: the
// same content-free document, the same coalescing window and the same hourly
// cap per registration (docs/design/mobile-notifications.md §5.6, §5.7).

var (
	ringPost    = Post{ConversationID: 3, AuthorID: 99, CallID: "call", CallRevision: 1, CallRing: true}
	ringEndPost = Post{ConversationID: 3, AuthorID: 99, CallID: "call", CallRevision: 2, CallRing: true}
	missedPost  = Post{ConversationID: 3, AuthorID: 99, CallID: "call", CallRevision: 2}
)

// TestCallPostsAreOrdinaryWakes: each call post becomes the one content-free
// wake a message's is, byte for byte, and is rechecked before it is sent.
func TestCallPostsAreOrdinaryWakes(t *testing.T) {
	for _, tt := range []struct {
		name string
		post Post
	}{{"message", post}, {"ring", ringPost}, {"end of ringing", ringEndPost}, {"missed", missedPost}} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, harnessOpts{})
			h.start(t)
			h.sender.Enqueue(tt.post)
			d := h.prov.WaitFor(t, 1, 5*time.Second)[0]
			if d.DecryptErr != nil {
				t.Fatal(d.DecryptErr)
			}
			if want := `{"schema":"conch.push_wake.v1","registration":"` + h.target.RegistrationID + `"}`; string(d.Plain) != want {
				t.Errorf("body = %s, want %s", d.Plain, want)
			}
			waitFor(t, "the sender to finish", h.sender.Idle)
			h.src.mu.Lock()
			posts := append([]Post(nil), h.src.posts...)
			h.src.mu.Unlock()
			want := 1
			if tt.post.ConversationID != 0 {
				want = 2 // evaluated, then rechecked before the attempt
			}
			if len(posts) != want {
				t.Fatalf("the source was asked %d times, want %d", len(posts), want)
			}
			for _, p := range posts {
				if p != tt.post {
					t.Errorf("the source was asked about %+v, want %+v", p, tt.post)
				}
			}
		})
	}
}

// TestCallPostsCoalesceAndCap: an end of ringing within the window of the
// ring's wake, with no fetch between, is coalesced; after a fetch it is sent;
// and a ring past the registration's hourly cap is dropped as capped.
func TestCallPostsCoalesceAndCap(t *testing.T) {
	t.Run("coalesced without a fetch", func(t *testing.T) {
		h := newHarness(t, harnessOpts{})
		h.start(t)
		h.sender.Enqueue(ringPost)
		waitFor(t, "the ring's wake", h.sender.Idle)
		h.clk.Advance(time.Second)
		h.sender.Enqueue(ringEndPost)
		waitFor(t, "coalesced", func() bool { return h.obs.wake(OutcomeCoalesced) == 1 })
		if n := h.prov.Count(); n != 1 {
			t.Errorf("the provider got %d requests, want 1", n)
		}
	})
	t.Run("sent after a fetch", func(t *testing.T) {
		h := newHarness(t, harnessOpts{})
		h.start(t)
		h.sender.Enqueue(ringPost)
		waitFor(t, "the ring's wake", h.sender.Idle)
		h.clk.Advance(time.Second)
		h.src.mu.Lock()
		h.src.targets[0].LastFetchAt = h.clk.Now()
		h.src.mu.Unlock()
		h.clk.Advance(time.Second)
		h.sender.Enqueue(ringEndPost)
		h.prov.WaitFor(t, 2, 5*time.Second)
		// The outcome is recorded after the provider has answered, so wait for
		// it rather than reading it the moment the second request arrives.
		waitFor(t, "two sent", func() bool { return h.obs.wake(OutcomeSent) == 2 })
	})
	t.Run("capped", func(t *testing.T) {
		h := newHarness(t, harnessOpts{})
		for range HourlyCap {
			h.clk.Advance(CoalesceWindow / 4)
			target := h.target
			target.LastFetchAt = h.clk.Now()
			if got := h.sender.limits.admit(target); got != "" {
				t.Fatalf("filling the cap: %q", got)
			}
			h.clk.Advance(time.Millisecond)
		}
		h.src.mu.Lock()
		h.src.targets[0].LastFetchAt = h.clk.Now()
		h.src.mu.Unlock()
		h.clk.Advance(time.Millisecond)
		h.start(t)
		h.sender.Enqueue(ringPost)
		waitFor(t, "capped", func() bool { return h.obs.wake(OutcomeCapped) == 1 })
		if n := h.prov.Count(); n != 0 {
			t.Errorf("the provider got %d requests, want none", n)
		}
	})
}
