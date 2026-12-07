package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// Avatars in the store (issue #2596, docs/design/avatars.md §3.1, §3.6,
// §3.8).

// rendition is a stand-in rendition: the store stores bytes and the hash it
// is given, and never decodes them.
func rendition(seed int) AvatarRendition {
	b := []byte(fmt.Sprintf("png-%d", seed))
	sum := sha256.Sum256(b)
	return AvatarRendition{SHA256: hex.EncodeToString(sum[:]), Width: 8, Height: 8, Bytes: b}
}

func countAvatarAudit(t *testing.T, s *Store, action string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM audit_events WHERE action = ?", action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The visibility of a picture is the visibility of the name (§3.6): the
// base set first, then the directory predicate or the authored clause.
func TestAvatarVisible(t *testing.T) {
	w := newKnowsWorld(t)
	ctx := context.Background()
	// pub1 writes in the public C, which pub2 is in, then leaves it: pub2
	// knows pub1 by the authored clause alone. dave writes in A and stays.
	if _, err := w.s.InsertMessage(ctx, w.chC.ID, w.pub1.ID, "hello from pub1"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.db.ExecContext(ctx, "DELETE FROM channel_members WHERE channel_id = ? AND principal_id = ?", w.chC.ID, w.pub1.ID); err != nil {
		t.Fatal(err)
	}
	// carol, zed's joiner, writes nothing anywhere. bob writes in B, which
	// zed is not in.
	if _, err := w.s.InsertMessage(ctx, w.chB.ID, w.bob.ID, "in B"); err != nil {
		t.Fatal(err)
	}
	off, err := w.s.CreatePrincipal(ctx, PrincipalHuman, "off")
	if err != nil {
		t.Fatal(err)
	}
	gone, err := w.s.CreatePrincipal(ctx, PrincipalHuman, "gone")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []Principal{off, gone} {
		if _, err := w.s.AddChannelMember(ctx, "system", w.chA.ID, p.ID, 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.s.DisablePrincipal(ctx, "system", off.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.HidePrincipal(ctx, "system", gone.ID, HideOptions{}); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name           string
		viewer, target Principal
		seeAll         bool
		want           bool
	}{
		{"themself", w.zed, w.zed, false, true},
		{"a channel in common", w.zed, w.dave, false, true},
		{"the owner, in a channel in common", w.zed, w.root, false, true},
		{"a joiner of their own link", w.zed, w.carol, false, true},
		{"a stranger, the cell off", w.zed, w.bob, false, false},
		{"a stranger, the cell held", w.zed, w.bob, true, true},
		{"a departed author of a message the viewer may read", w.pub2, w.pub1, false, true},
		{"the departed author, the other way: pub2 wrote nothing", w.pub1, w.pub2, false, false},
		{"an author in a channel the viewer is not in", w.zed, w.bob, false, false},
		{"an agent in a channel in common", w.zed, w.agent, false, false},
		{"an agent, the cell held", w.zed, w.agent, true, false},
		{"disabled, in a channel in common", w.zed, off, false, false},
		{"disabled, the cell held", w.root, off, true, false},
		{"hidden, the cell held", w.root, gone, true, false},
		{"a ghost id, the cell held", w.zed, Principal{ID: 1 << 40}, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := avatarVisibleTx(ctx, w.s.db, tt.viewer.ID, tt.target.ID, tt.seeAll)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("avatarVisible(%s, %s, seeAll=%v) = %v, want %v", tt.viewer.Name, tt.target.Name, tt.seeAll, got, tt.want)
			}
		})
	}
}

// Set, replace with the same, replace with another; the hash on the naming
// reads follows, and none is shown for an agent.
func TestSetAvatar(t *testing.T) {
	w := newKnowsWorld(t)
	ctx := context.Background()
	now := time.Now()
	res, err := w.s.SetAvatar(ctx, w.zed.ID, rendition(1), AvatarLimits{}, now)
	if err != nil || !res.Changed || res.Avatar.SHA256 != rendition(1).SHA256 {
		t.Fatalf("first set = %+v, %v", res, err)
	}
	res, err = w.s.SetAvatar(ctx, w.zed.ID, rendition(1), AvatarLimits{}, now)
	if err != nil || res.Changed || res.Avatar.SHA256 != rendition(1).SHA256 {
		t.Fatalf("the same again = %+v, %v; want unchanged", res, err)
	}
	if n := countAvatarAudit(t, w.s, AuditAvatarSet); n != 1 {
		t.Errorf("%d avatar_set rows after a set and a same-picture replace, want 1", n)
	}
	res, err = w.s.SetAvatar(ctx, w.zed.ID, rendition(2), AvatarLimits{}, now)
	if err != nil || !res.Changed {
		t.Fatalf("another = %+v, %v", res, err)
	}
	if n := countAvatarAudit(t, w.s, AuditAvatarSet); n != 2 {
		t.Errorf("%d avatar_set rows, want 2", n)
	}
	got, err := w.s.AvatarFor(ctx, w.dave.ID, w.zed.ID)
	if err != nil || got.SHA256 != rendition(2).SHA256 || string(got.Bytes) != string(rendition(2).Bytes) {
		t.Fatalf("AvatarFor = %+v, %v", got, err)
	}
	if h, err := w.s.AvatarHash(ctx, w.zed.ID); err != nil || h != rendition(2).SHA256 {
		t.Errorf("AvatarHash = %q, %v", h, err)
	}
	for _, p := range []Principal{w.agent} {
		if _, err := w.s.SetAvatar(ctx, p.ID, rendition(3), AvatarLimits{}, now); !errors.Is(err, ErrAvatarNotAllowed) {
			t.Errorf("an agent's set = %v, want ErrAvatarNotAllowed", err)
		}
	}
	if _, err := w.s.SetAvatar(ctx, 1<<40, rendition(3), AvatarLimits{}, now); !errors.Is(err, ErrPrincipalNotFound) {
		t.Errorf("a ghost's set = %v", err)
	}
	// The member list and the authors list carry the hash.
	members, err := w.s.ListChannelMembers(ctx, w.chA.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range members {
		want := ""
		if m.PrincipalID == w.zed.ID {
			want = rendition(2).SHA256
		}
		if m.AvatarSHA256 != want {
			t.Errorf("member %s carries %q, want %q", m.Name, m.AvatarSHA256, want)
		}
	}
}

// The limits (§3.8): the 11th set in a day and the 31st attempt are
// refused, counted from audit rows, so a restart does not reset them. An
// attempt is counted when it begins, in the transaction that checks the
// limits, so concurrent uploads cannot pass a limit together.
func TestAvatarLimits(t *testing.T) {
	ctx := context.Background()
	lim := AvatarLimits{Sets: 10, Attempts: 30}
	now := time.Now()
	person := func(t *testing.T, s *Store, name string) Principal {
		t.Helper()
		p, err := s.CreatePrincipal(ctx, PrincipalHuman, name)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	attempts := func(t *testing.T, s *Store, id int64) int {
		t.Helper()
		var n int
		if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_events WHERE action = ? AND actor = ?",
			AuditAvatarSetAttempted, principalActor(id)).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	t.Run("sets", func(t *testing.T) {
		path := newTestDBPath(t)
		s := openTestStoreAt(t, path)
		p := person(t, s, "pic")
		for i := 0; i < 9; i++ {
			at := now.Add(time.Duration(i) * time.Second)
			if err := s.BeginAvatarAttempt(ctx, p.ID, lim, at); err != nil {
				t.Fatalf("attempt %d: %v", i+1, err)
			}
			if _, err := s.SetAvatar(ctx, p.ID, rendition(i), lim, at); err != nil {
				t.Fatalf("set %d: %v", i+1, err)
			}
		}
		// Two uploads begun at nine sets: both pass the first check, and
		// only one may store, since SetAvatar asks the set limit again
		// under its write lock.
		for range 2 {
			if err := s.BeginAvatarAttempt(ctx, p.ID, lim, now.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.SetAvatar(ctx, p.ID, rendition(10), lim, now.Add(time.Minute)); err != nil {
			t.Fatalf("the 10th set: %v", err)
		}
		_, err := s.SetAvatar(ctx, p.ID, rendition(99), lim, now.Add(time.Minute))
		var limited *AvatarLimitedError
		if !errors.As(err, &limited) {
			t.Fatalf("the 11th set = %v, want *AvatarLimitedError", err)
		}
		if want := now.Truncate(time.Millisecond).Add(AvatarWindow); !limited.Until.Equal(want) {
			t.Errorf("next allowed at %s, want %s (a day after the first)", limited.Until, want)
		}
		// The same picture again stores nothing, and is not refused for
		// the set limit.
		if res, err := s.SetAvatar(ctx, p.ID, rendition(10), lim, now.Add(time.Minute)); err != nil || res.Changed {
			t.Errorf("the current picture again = %+v, %v", res, err)
		}
		// The next upload is refused before it begins, and writes no row.
		before := attempts(t, s, p.ID)
		if err := s.BeginAvatarAttempt(ctx, p.ID, lim, now.Add(time.Minute)); !errors.Is(err, ErrAvatarLimited) {
			t.Errorf("an upload at ten sets = %v, want limited", err)
		}
		if n := attempts(t, s, p.ID); n != before {
			t.Errorf("a refused begin wrote a row: %d -> %d", before, n)
		}
		// A restart: a second store on the same file counts the same rows.
		again := openTestStoreAt(t, path)
		if err := again.BeginAvatarAttempt(ctx, p.ID, lim, now.Add(time.Minute)); !errors.Is(err, ErrAvatarLimited) {
			t.Errorf("after a restart an upload is %v, want limited", err)
		}
		// A day later the first sets have left the window.
		if err := again.BeginAvatarAttempt(ctx, p.ID, lim, now.Add(AvatarWindow+time.Hour)); err != nil {
			t.Errorf("a day later: %v", err)
		}
	})
	t.Run("attempts", func(t *testing.T) {
		path := newTestDBPath(t)
		s := openTestStoreAt(t, path)
		p := person(t, s, "pic")
		for i := 0; i < 30; i++ {
			if err := s.BeginAvatarAttempt(ctx, p.ID, lim, now); err != nil {
				t.Fatalf("attempt %d: %v", i+1, err)
			}
		}
		if err := s.BeginAvatarAttempt(ctx, p.ID, lim, now); !errors.Is(err, ErrAvatarLimited) {
			t.Fatalf("the 31st attempt = %v, want limited", err)
		}
		if n := attempts(t, s, p.ID); n != 30 {
			t.Errorf("%d attempt rows, want 30", n)
		}
		// Refusal rows say what became of an attempt; they count nothing.
		if err := s.RecordAvatarRefused(ctx, p.ID, AvatarRefusedInvalid, now); err != nil {
			t.Fatal(err)
		}
		again := openTestStoreAt(t, path)
		if err := again.BeginAvatarAttempt(ctx, p.ID, lim, now); !errors.Is(err, ErrAvatarLimited) {
			t.Errorf("after a restart the 31st attempt is %v, want limited", err)
		}
		// Someone else's attempts count for nothing of theirs.
		other := person(t, again, "other")
		if err := again.BeginAvatarAttempt(ctx, other.ID, lim, now); err != nil {
			t.Errorf("another person is limited: %v", err)
		}
	})
	t.Run("concurrent attempts", func(t *testing.T) {
		s := openTestStoreAt(t, newTestDBPath(t))
		p := person(t, s, "pic")
		var wg sync.WaitGroup
		var mu sync.Mutex
		begun, limited := 0, 0
		for range 100 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				err := s.BeginAvatarAttempt(ctx, p.ID, lim, now)
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err == nil:
					begun++
				case errors.Is(err, ErrAvatarLimited):
					limited++
				default:
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		if begun != 30 || limited != 70 || attempts(t, s, p.ID) != 30 {
			t.Errorf("100 concurrent attempts: %d begun, %d limited, %d rows; want 30, 70, 30", begun, limited, attempts(t, s, p.ID))
		}
	})
}

// Removal: self, a holder of manage_members (moderation, owner-protected),
// and nobody else; idempotent; the store decides the standing again.
func TestRemoveAvatar(t *testing.T) {
	w := newKnowsWorld(t)
	ctx := context.Background()
	now := time.Now()
	set := func(p Principal) {
		t.Helper()
		if _, err := w.s.SetAvatar(ctx, p.ID, rendition(int(p.ID)), AvatarLimits{}, now); err != nil {
			t.Fatal(err)
		}
	}
	actor := func(p Principal) string { return principalActor(p.ID) }
	set(w.zed)
	set(w.bob)
	set(w.root)
	tests := []struct {
		name      string
		by, of    Principal
		removed   bool
		err       error
		moderated bool
	}{
		{name: "a member removes someone else's", by: w.zed, of: w.bob, err: ErrManageMembersRequired},
		{name: "a member removes their own", by: w.zed, of: w.zed, removed: true},
		{name: "and again: nothing to remove", by: w.zed, of: w.zed},
		{name: "the owner removes a member's", by: w.root, of: w.bob, removed: true, moderated: true},
		{name: "an agent's", by: w.root, of: w.agent, err: ErrPrincipalNotFound},
		{name: "a ghost's", by: w.root, of: Principal{ID: 1 << 40}, err: ErrPrincipalNotFound},
		{name: "a member probes a ghost", by: w.zed, of: Principal{ID: 1 << 40}, err: ErrManageMembersRequired},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := countAvatarAudit(t, w.s, AuditAvatarRemoved)
			removed, err := w.s.RemoveAvatar(ctx, actor(tt.by), tt.by.ID, tt.of.ID, now)
			if tt.err != nil {
				if !errors.Is(err, tt.err) {
					t.Fatalf("err = %v, want %v", err, tt.err)
				}
			} else if err != nil || removed != tt.removed {
				t.Fatalf("RemoveAvatar = %v, %v; want %v", removed, err, tt.removed)
			}
			after := countAvatarAudit(t, w.s, AuditAvatarRemoved)
			if (after > before) != tt.removed {
				t.Errorf("avatar_removed rows %d -> %d, want a new one: %v", before, after, tt.removed)
			}
			if tt.removed {
				var detail string
				if err := w.s.db.QueryRow("SELECT detail FROM audit_events WHERE action = ? ORDER BY id DESC LIMIT 1", AuditAvatarRemoved).Scan(&detail); err != nil {
					t.Fatal(err)
				}
				if want := map[bool]string{true: "moderation=true", false: ""}[tt.moderated]; detail != want {
					t.Errorf("detail = %q, want %q", detail, want)
				}
			}
		})
	}
	// A non-owner operator holding manage_members may not touch an owner's.
	op, err := w.s.CreatePrincipal(ctx, PrincipalHuman, "op")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.SetRole(ctx, actor(w.root), w.root.ID, op.ID, RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.RemoveAvatar(ctx, actor(op), op.ID, w.root.ID, now); !errors.Is(err, ErrOwnerProtected) {
		t.Errorf("an operator removing the owner's = %v, want ErrOwnerProtected", err)
	}
	if _, err := w.s.AvatarFor(ctx, w.root.ID, w.root.ID); err != nil {
		t.Errorf("the owner's picture after the refusal: %v", err)
	}
}

// A hide drops the picture; a disable keeps it for a re-enable.
func TestAvatarHideAndDisable(t *testing.T) {
	w := newKnowsWorld(t)
	ctx := context.Background()
	for _, p := range []Principal{w.zed, w.dave} {
		if _, err := w.s.SetAvatar(ctx, p.ID, rendition(int(p.ID)), AvatarLimits{}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.s.DisablePrincipal(ctx, "system", w.dave.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.AvatarFor(ctx, w.root.ID, w.dave.ID); !errors.Is(err, ErrAvatarNotFound) {
		t.Errorf("a disabled person's picture = %v, want not found", err)
	}
	if h, _ := w.s.AvatarHash(ctx, w.dave.ID); h != "" {
		t.Errorf("a disabled person's hash is shown: %q", h)
	}
	if _, err := w.s.EnablePrincipal(ctx, "system", w.dave.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.AvatarFor(ctx, w.root.ID, w.dave.ID); err != nil {
		t.Errorf("after re-enable the picture is gone: %v", err)
	}
	if _, err := w.s.HidePrincipal(ctx, "system", w.zed.ID, HideOptions{}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := w.s.db.QueryRow("SELECT COUNT(*) FROM principal_avatars WHERE principal_id = ?", w.zed.ID).Scan(&n); err != nil || n != 0 {
		t.Errorf("a hidden person's row is kept: %d, %v", n, err)
	}
}
