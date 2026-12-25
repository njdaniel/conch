package cellhost

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/approvals"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The approvals manager per cell (issue #3283): each cell's Server.Run
// rehydrates its own approval timers, over its own store and through its own
// ntfy settings, before the cell is active, and closes them when the cell
// stops. The colliding-id world makes approval 1 exist in alpha and in bravo,
// so a timer, a notification or an audit row that crossed cells would be
// seen.

// fakeNtfy records the topics an ntfy server was posted to.
type fakeNtfy struct {
	*httptest.Server
	mu    sync.Mutex
	paths []string
}

func newFakeNtfy(t *testing.T) *fakeNtfy {
	t.Helper()
	f := &fakeNtfy{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(f.Close)
	return f
}

// posts is every path posted to, in order.
func (f *fakeNtfy) posts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.paths)
}

// approvalSpec is the spec of a cell in dir that notifies through ntfy on
// the topics <slug>-approvals and <slug>-urgent.
func approvalSpec(slug, dir string, ntfy *fakeNtfy) CellSpec {
	spec := specOf(slug, dir)
	spec.Config.Ntfy = approvals.NtfyConfig{Server: ntfy.URL, ApprovalsTopic: slug + "-approvals", UrgentTopic: slug + "-urgent", Timeout: 2 * time.Second}
	return spec
}

// setDeadline moves approval 1's deadline in dir's database to at, with its
// grace deadline an hour later, as a stopped server would find it.
func setDeadline(t *testing.T, dir string, at time.Time) {
	t.Helper()
	execSQL(t, dir, fmt.Sprintf("UPDATE approvals SET deadline = %d, grace_deadline = %d WHERE id = 1",
		at.UnixMilli(), at.Add(time.Hour).UnixMilli()))
}

// approvalState reads approval id through the host, as the cell's operator.
func (h *testHost) approvalState(t *testing.T, c seededCell, id int64) schema.ApprovalState {
	t.Helper()
	got := h.call(t, "GET", fmt.Sprintf("/c/%s/v1/approvals/%d", c.slug, id), c.token, nil)
	if got.status != http.StatusOK {
		t.Fatalf("%s approval %d = %d %s", c.slug, id, got.status, got.body)
	}
	var resp schema.GetApprovalResponseV1
	if err := json.Unmarshal([]byte(got.body), &resp); err != nil {
		t.Fatal(err)
	}
	return resp.Approval.State
}

// chain is the cell's audit trail of approval 1, read through the host's
// export as the cell's owner: each row's action, and a notify row's event.
func (h *testHost) chain(t *testing.T, c seededCell) []string {
	t.Helper()
	got := h.call(t, "GET", "/c/"+c.slug+"/v1/audit", c.token, nil)
	if got.status != http.StatusOK {
		t.Fatalf("%s audit = %d %s", c.slug, got.status, got.body)
	}
	return chainOf(t, got.body, 1)
}

func chainOf(t *testing.T, export string, id int64) []string {
	t.Helper()
	subject := fmt.Sprintf("approval:%d", id)
	var rows []string
	sc := bufio.NewScanner(strings.NewReader(export))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		var e schema.AuditEventV1
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatalf("audit line %s: %v", sc.Bytes(), err)
		}
		if e.Subject != subject {
			continue
		}
		switch e.Action {
		case approvals.AuditNotifySent, approvals.AuditNotifyFailed:
			event, _, _ := strings.Cut(e.Detail, " ")
			rows = append(rows, e.Action+" "+event)
		default:
			rows = append(rows, e.Action)
		}
	}
	return rows
}

// storeApprovalState opens a stopped cell's store and reads approval id.
func storeApprovalState(t *testing.T, dir string, id int64) schema.ApprovalState {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(dir, "conch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	a, err := st.ApprovalByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return a.State
}

var (
	escalatedChain = []string{store.AuditApprovalCreated, store.AuditApprovalEscalated, approvals.AuditNotifySent + " event=escalated"}
	createdChain   = []string{store.AuditApprovalCreated}
)

// TestApprovalsRehydratePerCell: approval 1 is past due in alpha and an hour
// off in bravo. Each cell is rehydrated before it is active (its
// approvals_started row is written by ready, and a request then is refused);
// alpha's deadline escalates alpha's approval 1 alone, notifies on alpha's
// urgent topic alone, and writes alpha's audit alone. Bravo is untouched.
func TestApprovalsRehydratePerCell(t *testing.T) {
	w := newWorld(t)
	alpha, bravo := w[0], w[1]
	setDeadline(t, alpha.dir, time.Now().Add(-time.Second))
	na, nb := newFakeNtfy(t), newFakeNtfy(t)

	var first *Host
	var mu sync.Mutex
	rehydrated := map[CellID]bool{}
	refused := map[CellID]bool{}
	k := hooks{at: func(p point, id CellID, st *store.Store) error {
		if p != pointRunReady {
			return nil
		}
		_, err := st.LastAuditEvent(context.Background(), approvals.AuditApprovalsStarted)
		rec := httptest.NewRecorder()
		slug := map[CellID]string{idOf("alpha"): "alpha", idOf("bravo"): "bravo"}[id]
		first.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/c/"+slug+"/healthz", nil))
		mu.Lock()
		rehydrated[id] = err == nil
		refused[id] = rec.Code == http.StatusNotFound && rec.Body.String() == string(notFoundBody)
		mu.Unlock()
		return nil
	}}
	h := runHostWith(t, []CellSpec{approvalSpec(alpha.slug, alpha.dir, na), approvalSpec(bravo.slug, bravo.dir, nb)}, Options{}, k, func(h *Host) { first = h })
	for _, id := range []CellID{idOf("alpha"), idOf("bravo")} {
		mu.Lock()
		r, f := rehydrated[id], refused[id]
		mu.Unlock()
		if !r {
			t.Errorf("%s was ready before its approvals were rehydrated", id)
		}
		if !f {
			t.Errorf("%s served a request before it was active", id)
		}
	}

	waitFor(t, "alpha's approval 1 escalates and is notified", func() bool {
		return slices.Equal(h.chain(t, alpha), escalatedChain)
	})
	if got := na.posts(); !slices.Equal(got, []string{"/alpha-urgent"}) {
		t.Errorf("alpha's ntfy = %v, want one post on /alpha-urgent", got)
	}
	// Bravo's approval 1 has a deadline an hour off: nothing of alpha's
	// reached it.
	time.Sleep(200 * time.Millisecond)
	if s := h.approvalState(t, bravo, 1); s != schema.ApprovalStatePending {
		t.Errorf("bravo's approval 1 is %s, want pending", s)
	}
	if got := h.chain(t, bravo); !slices.Equal(got, createdChain) {
		t.Errorf("bravo's chain of approval 1 = %q, want %q", got, createdChain)
	}
	if got := nb.posts(); len(got) != 0 {
		t.Errorf("bravo's ntfy = %v, want none", got)
	}
}

// TestApprovalsStopClosesOnlyItsTimers: Stop(alpha) cancels alpha's timers
// and not bravo's. Alpha's deadline passes while it is stopped and nothing
// fires; bravo's fires on time. After Start(alpha) the overdue deadline
// escalates once (decision Q9), not twice.
func TestApprovalsStopClosesOnlyItsTimers(t *testing.T) {
	w := newWorld(t)
	alpha, bravo := w[0], w[1]
	alphaDue := time.Now().Add(3 * time.Second)
	setDeadline(t, alpha.dir, alphaDue)
	setDeadline(t, bravo.dir, alphaDue.Add(500*time.Millisecond))
	na, nb := newFakeNtfy(t), newFakeNtfy(t)
	h := runHost(t, []CellSpec{approvalSpec(alpha.slug, alpha.dir, na), approvalSpec(bravo.slug, bravo.dir, nb)}, Options{StopTimeout: 100 * time.Millisecond})
	if time.Now().After(alphaDue) {
		t.Fatal("the host took longer to start than alpha's deadline leaves; the test proves nothing")
	}
	if err := h.Stop(context.Background(), idOf("alpha")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "bravo's approval 1 escalates and is notified", func() bool {
		return slices.Equal(h.chain(t, bravo), escalatedChain)
	})
	time.Sleep(time.Until(alphaDue.Add(300 * time.Millisecond)))
	if got := na.posts(); len(got) != 0 {
		t.Errorf("stopped alpha notified %v", got)
	}
	if s := storeApprovalState(t, alpha.dir, 1); s != schema.ApprovalStatePending {
		t.Fatalf("stopped alpha's approval 1 is %s; a stopped cell's timers must not fire", s)
	}

	if err := h.Start(context.Background(), idOf("alpha")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "alpha's overdue approval 1 escalates on Start", func() bool {
		return slices.Equal(h.chain(t, alpha), escalatedChain)
	})
	time.Sleep(300 * time.Millisecond)
	if got := h.chain(t, alpha); !slices.Equal(got, escalatedChain) {
		t.Errorf("alpha's chain after Start = %q, want one escalation: %q", got, escalatedChain)
	}
	if got := na.posts(); !slices.Equal(got, []string{"/alpha-urgent"}) {
		t.Errorf("alpha's ntfy = %v, want one post on /alpha-urgent", got)
	}
	if got := nb.posts(); !slices.Equal(got, []string{"/bravo-urgent"}) {
		t.Errorf("bravo's ntfy = %v, want one post on /bravo-urgent", got)
	}
}

// TestApprovalsRehydrateFailureQuarantines: a rehydrate that cannot read
// alpha's open approvals quarantines alpha alone, with rehydrate_failed and
// its store closed; alpha arms no timer and sends nothing, and Start runs
// the whole open again and fails the same way. Bravo rehydrates and
// escalates its own past-due approval 1.
func TestApprovalsRehydrateFailureQuarantines(t *testing.T) {
	w := newWorld(t)
	alpha, bravo := w[0], w[1]
	// Approval 1's options can no longer be read: ListOpenApprovals fails.
	// The gate check reads the schema, not the rows, so store.Open passes.
	execSQL(t, alpha.dir, "UPDATE approvals SET options_json = 'not json' WHERE id = 1")
	setDeadline(t, alpha.dir, time.Now().Add(-time.Second))
	setDeadline(t, bravo.dir, time.Now().Add(-time.Second))
	na, nb := newFakeNtfy(t), newFakeNtfy(t)
	h := runHost(t, []CellSpec{approvalSpec(alpha.slug, alpha.dir, na), approvalSpec(bravo.slug, bravo.dir, nb)}, Options{})

	if s := h.state(t, idOf("alpha")); s.State != StateQuarantined || s.Reason != ReasonRehydrate {
		t.Fatalf("alpha = %s (%s), want quarantined (%s)", s.State, s.Reason, ReasonRehydrate)
	}
	if lines := h.logs.lines("cell quarantined", "cell="+string(idOf("alpha"))+" ", "reason=rehydrate_failed", "rehydrate approvals"); len(lines) != 1 {
		t.Errorf("quarantine log lines = %q, want one", lines)
	}
	if got := h.call(t, "GET", "/c/alpha/healthz", "", nil); got.status != http.StatusNotFound || got.body != string(notFoundBody) {
		t.Errorf("quarantined alpha answered %d %q", got.status, got.body)
	}
	waitFor(t, "bravo's approval 1 escalates and is notified", func() bool {
		return slices.Equal(h.chain(t, bravo), escalatedChain)
	})
	if err := h.Start(context.Background(), idOf("alpha")); err == nil {
		t.Error("Start of alpha with the same unreadable approval succeeded")
	}
	if s := h.state(t, idOf("alpha")); s.State != StateQuarantined || s.Reason != ReasonRehydrate {
		t.Errorf("alpha after Start = %s (%s), want quarantined (%s)", s.State, s.Reason, ReasonRehydrate)
	}
	time.Sleep(300 * time.Millisecond)
	if got := na.posts(); len(got) != 0 {
		t.Errorf("quarantined alpha notified %v", got)
	}
	if got := nb.posts(); !slices.Equal(got, []string{"/bravo-urgent"}) {
		t.Errorf("bravo's ntfy = %v, want one post on /bravo-urgent", got)
	}
	h.stop()
	// The store was closed by the failed open: it opens again, and the
	// past-due approval is still pending.
	execSQL(t, alpha.dir, `UPDATE approvals SET options_json = '[{"id":"approve","label":"Approve","kind":"approve"},{"id":"reject","label":"Reject","kind":"reject"}]' WHERE id = 1`)
	if s := storeApprovalState(t, alpha.dir, 1); s != schema.ApprovalStatePending {
		t.Errorf("quarantined alpha's approval 1 is %s, want pending", s)
	}
}

// panickingTransport panics on every request to one host, as a notifier with
// a bug would, and hands every other request to next.
type panickingTransport struct {
	host string
	next http.RoundTripper
}

func (p panickingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host == p.host {
		panic("a notifier bug")
	}
	return p.next.RoundTrip(r)
}

// TestApprovalsNotifierPanicInOneCell: alpha's notifier panics (the
// errNotifierPanicked path) on its escalation. Alpha records the delivery
// as failed and goes on serving; bravo's escalation is notified as usual.
func TestApprovalsNotifierPanicInOneCell(t *testing.T) {
	w := newWorld(t)
	alpha, bravo := w[0], w[1]
	setDeadline(t, alpha.dir, time.Now().Add(-time.Second))
	setDeadline(t, bravo.dir, time.Now().Add(-time.Second))
	na, nb := newFakeNtfy(t), newFakeNtfy(t)
	// The ntfy notifier's client uses the default transport. Swapped before
	// the host runs and restored after it has stopped (cleanups run last
	// first).
	orig := http.DefaultTransport
	http.DefaultTransport = panickingTransport{host: strings.TrimPrefix(na.URL, "http://"), next: orig}
	t.Cleanup(func() { http.DefaultTransport = orig })
	h := runHost(t, []CellSpec{approvalSpec(alpha.slug, alpha.dir, na), approvalSpec(bravo.slug, bravo.dir, nb)}, Options{})

	wantAlpha := []string{store.AuditApprovalCreated, store.AuditApprovalEscalated, approvals.AuditNotifyFailed + " event=escalated"}
	waitFor(t, "alpha records its escalation's delivery as failed", func() bool {
		return slices.Equal(h.chain(t, alpha), wantAlpha)
	})
	waitFor(t, "bravo's approval 1 escalates and is notified", func() bool {
		return slices.Equal(h.chain(t, bravo), escalatedChain)
	})
	if got := nb.posts(); !slices.Equal(got, []string{"/bravo-urgent"}) {
		t.Errorf("bravo's ntfy = %v, want one post on /bravo-urgent", got)
	}
	for _, c := range w {
		if s := h.state(t, idOf(c.slug)); s.State != StateActive {
			t.Errorf("%s = %s, want active", c.slug, s.State)
		}
		if got := h.call(t, "GET", "/c/"+c.slug+"/healthz", "", nil); got.status != http.StatusOK {
			t.Errorf("%s /healthz = %d", c.slug, got.status)
		}
	}
	if lines := h.logs.lines("panic"); len(lines) != 0 {
		// The manager logs through slog's default, not the host's log: the
		// host saw no failure of either cell.
		t.Errorf("the host logged %q", lines)
	}
}

// primeNotifications runs the cells once and stops them, so that each log
// holds an approvals_started row with notifications on, which the next
// start's catch-up reads from.
func primeNotifications(t *testing.T, specs []CellSpec) {
	t.Helper()
	runHost(t, specs, Options{}).stop()
}

// TestApprovalsCrashBetweenRehydrateAndActive: an open is killed after its
// rehydrate and before the cell is active, and the cell never served. Either
// alpha's approval 1 was escalated by a process that died before it
// notified, and the killed open's catch-up made the owed delivery; or it is
// pending and past due, and the killed open's timer (clamped to zero)
// escalated and notified inside the open. Either way a fresh host after the
// crash neither escalates nor notifies a second time.
func TestApprovalsCrashBetweenRehydrateAndActive(t *testing.T) {
	for _, tc := range []struct {
		name string
		// deadEscalation commits the escalation before the open, with no
		// notify row, as a process that died between the two leaves it.
		deadEscalation bool
	}{
		{"escalated by a dead process, not notified", true},
		{"pending and past due", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			alpha, bravo := w[0], w[1]
			na, nb := newFakeNtfy(t), newFakeNtfy(t)
			specs := []CellSpec{approvalSpec(alpha.slug, alpha.dir, na), approvalSpec(bravo.slug, bravo.dir, nb)}
			primeNotifications(t, specs)
			setDeadline(t, alpha.dir, time.Now().Add(-time.Second))
			if tc.deadEscalation {
				func() {
					st, err := store.Open(context.Background(), filepath.Join(alpha.dir, "conch.db"))
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = st.Close() }()
					if ok, err := st.EscalateApproval(context.Background(), 1); err != nil || !ok {
						t.Fatalf("EscalateApproval = %v, %v", ok, err)
					}
				}()
			}

			var first *Host
			var refused, rehydrated, escalatedInOpen bool
			k := hooks{at: func(p point, id CellID, st *store.Store) error {
				if p != pointRunReady || id != idOf("alpha") {
					return nil
				}
				t.Cleanup(func() { _ = st.Close() })
				_, err := st.LastAuditEvent(context.Background(), approvals.AuditApprovalsStarted)
				rehydrated = err == nil
				// The open goes no further until the escalation is in the
				// store: the timer at zero fired inside the open.
				for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
					if a, err := st.ApprovalByID(context.Background(), 1); err == nil && a.State == schema.ApprovalStateEscalated {
						escalatedInOpen = true
						break
					}
				}
				rec := httptest.NewRecorder()
				first.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/c/alpha/healthz", nil))
				refused = rec.Code == http.StatusNotFound
				return errKilled
			}}
			h := runHostWith(t, specs, Options{}, k, func(h *Host) { first = h })
			if !rehydrated || !refused || !escalatedInOpen {
				t.Fatalf("at the kill point: rehydrated %v, refused %v, escalated %v; want all", rehydrated, refused, escalatedInOpen)
			}
			if s := h.state(t, idOf("alpha")); s.State == StateActive {
				t.Fatal("a killed open became active")
			}
			h.stop()

			fresh := runHost(t, specs, Options{})
			if s := fresh.state(t, idOf("alpha")); s.State != StateActive {
				t.Fatalf("after the crash alpha = %s (%s)", s.State, s.Reason)
			}
			time.Sleep(300 * time.Millisecond)
			if got := fresh.chain(t, alpha); !slices.Equal(got, escalatedChain) {
				t.Errorf("alpha's chain = %q, want one escalation, notified once: %q", got, escalatedChain)
			}
			if got := na.posts(); !slices.Equal(got, []string{"/alpha-urgent"}) {
				t.Errorf("alpha's ntfy = %v, want one post on /alpha-urgent", got)
			}
			if got := nb.posts(); len(got) != 0 {
				t.Errorf("bravo's ntfy = %v, want none", got)
			}
		})
	}
}

// TestApprovalsCrashDuringStop: the process dies while alpha is stopping,
// after its Run (and its timers) are gone and before its store is closed,
// and alpha's deadline passes while it is dead. Nothing fires then; a fresh
// host escalates the overdue approval once and notifies once, and bravo's
// approval 1 is untouched throughout.
func TestApprovalsCrashDuringStop(t *testing.T) {
	w := newWorld(t)
	alpha, bravo := w[0], w[1]
	alphaDue := time.Now().Add(3 * time.Second)
	setDeadline(t, alpha.dir, alphaDue)
	na, nb := newFakeNtfy(t), newFakeNtfy(t)
	specs := []CellSpec{approvalSpec(alpha.slug, alpha.dir, na), approvalSpec(bravo.slug, bravo.dir, nb)}

	var first *Host
	var killed bool
	var stateAtKill schema.ApprovalState
	k := hooks{at: func(p point, id CellID, st *store.Store) error {
		if p != pointStopDrained || id != idOf("alpha") || killed {
			return nil
		}
		killed = true
		t.Cleanup(func() { _ = st.Close() })
		time.Sleep(time.Until(alphaDue.Add(300 * time.Millisecond)))
		if a, err := st.ApprovalByID(context.Background(), 1); err == nil {
			stateAtKill = a.State
		}
		return errKilled
	}}
	h := runHostWith(t, specs, Options{StopTimeout: 50 * time.Millisecond}, k, func(h *Host) { first = h })
	if time.Now().After(alphaDue) {
		t.Fatal("the host took longer to start than alpha's deadline leaves; the test proves nothing")
	}
	if err := first.Stop(context.Background(), idOf("alpha")); err != nil {
		t.Fatal(err)
	}
	if stateAtKill != schema.ApprovalStatePending {
		t.Fatalf("alpha's approval 1 at the kill was %q, want pending: a stopping cell's timer fired", stateAtKill)
	}
	if got := na.posts(); len(got) != 0 {
		t.Errorf("alpha notified %v while stopping", got)
	}
	h.stop()

	fresh := runHost(t, specs, Options{})
	waitFor(t, "alpha's overdue approval 1 escalates after the crash", func() bool {
		return slices.Equal(fresh.chain(t, alpha), escalatedChain)
	})
	time.Sleep(300 * time.Millisecond)
	if got := fresh.chain(t, alpha); !slices.Equal(got, escalatedChain) {
		t.Errorf("alpha's chain = %q, want %q", got, escalatedChain)
	}
	if got := na.posts(); !slices.Equal(got, []string{"/alpha-urgent"}) {
		t.Errorf("alpha's ntfy = %v, want one post on /alpha-urgent", got)
	}
	if got := fresh.chain(t, bravo); !slices.Equal(got, createdChain) {
		t.Errorf("bravo's chain = %q, want %q", got, createdChain)
	}
	if got := nb.posts(); len(got) != 0 {
		t.Errorf("bravo's ntfy = %v, want none", got)
	}
}
