package cellhost

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/internal/server/store"
)

// startAudit is what a start records in dir's audit log, oldest first.
func startAudit(t *testing.T, dir string) []string {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(dir, "conch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	events, err := st.ListAuditEvents(context.Background(), 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range events {
		if slices.Contains([]string{"restore_started", "server_mode", "passkey_settings"}, e.Action) {
			got = append(got, e.Action)
		}
	}
	return got
}

// TestCellPreparedAsConchd: a cell starts with the safety steps conchd's own
// start has (issue #3420): one whose restore has not finished is quarantined
// with its database untouched and its peer serving; once conchd restore has
// run, its first start refuses old authenticator steps, ends the media
// sessions of its own rooms alone, and records the mode and the passkeys.
func TestCellPreparedAsConchd(t *testing.T) {
	f := newFakeLK(t)
	alpha := seedVoiceCell(t, f, voiceSeeds[0], idOf("alpha"), "1")
	bravo := seedVoiceCell(t, f, voiceSeeds[1], idOf("bravo"), "1")
	marker := filepath.Join(alpha.dir, server.RestorePendingFile)
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(alpha.dir, "conch.db")
	before, err := os.ReadFile(db) // #nosec G304 -- the test's own file
	if err != nil {
		t.Fatal(err)
	}
	specs := []CellSpec{specFor(t, f, alpha), specFor(t, f, bravo)}
	specs[0].Config.Passkeys = server.PasskeySettings{RPID: "chat.example.org", Origin: "https://chat.example.org"}
	h := runHost(t, specs, Options{})

	if s := h.state(t, alpha.id); s.State != StateQuarantined || s.Reason != ReasonStoreOpen {
		t.Fatalf("a cell with an unfinished restore = %s (%s), want quarantined (%s)", s.State, s.Reason, ReasonStoreOpen)
	}
	if n := len(h.logs.lines("the restore has not finished", "conchd restore --data "+alpha.dir)); n != 1 {
		t.Errorf("%d log lines say what to run, want 1", n)
	}
	if after, err := os.ReadFile(db); err != nil || !slices.Equal(before, after) { // #nosec G304 -- the test's own file
		t.Errorf("the unfinished restore's database was touched (%v)", err)
	}
	if s := h.state(t, bravo.id); s.State != StateActive {
		t.Errorf("its peer = %s, want active", s.State)
	}

	// What conchd restore does.
	st, err := store.Open(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.InvalidateRestored(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := h.Start(context.Background(), alpha.id); err != nil {
		t.Fatalf("Start once the restore finished: %v", err)
	}
	if f.has(alpha.room) || !f.has(bravo.room) {
		t.Errorf("rooms after the restored start: alpha's %v, bravo's %v; want false, true", f.has(alpha.room), f.has(bravo.room))
	}
	h.stop()
	if got, want := startAudit(t, alpha.dir), []string{"restore_started", "server_mode", "passkey_settings"}; !slices.Equal(got, want) {
		t.Errorf("the cell's start recorded %q, want %q", got, want)
	}
}
