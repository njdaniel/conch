package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/njdaniel/conch/internal/cli"
	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Run reads and timers separately so that tests can hold a list request open.
func inboxCommands(t *testing.T, cmd tea.Cmd) (tea.Cmd, tea.Cmd) {
	t.Helper()
	if cmd == nil {
		t.Fatal("opening the inbox started no commands")
	}
	batch, ok := cmd().(tea.BatchMsg)
	if !ok || len(batch) != 2 {
		t.Fatalf("opening the inbox did not start a read and a timer: %v", batch)
	}
	return batch[0], batch[1]
}

func TestApprovalRefreshLifecycle(t *testing.T) {
	for _, tt := range []struct {
		name string
		exit tea.KeyType
		open tea.KeyType
	}{
		{"through agents", tea.KeyTab, tea.KeyShiftTab},
		{"through channels", tea.KeyShiftTab, tea.KeyTab},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := NewModel(t.Context(), stubAPI{}, 7, []string{"general"})
			m.after = func(delay time.Duration, msg tea.Msg) tea.Cmd {
				if delay != 5*time.Second {
					t.Errorf("refresh delay = %v, want 5 seconds", delay)
				}
				return func() tea.Msg { return msg }
			}
			m, cmd := updated(t, m, tea.KeyMsg{Type: tea.KeyTab})
			read, timer := inboxCommands(t, cmd)
			old := m.inboxCtx
			// More than one tick can arrive before a slow read finishes.
			for range 2 {
				m, timer = updated(t, m, timer())
				if timer == nil {
					t.Fatal("the inbox stopped its timer during a slow read")
				}
				if _, batch := timer().(tea.BatchMsg); batch {
					t.Fatal("the inbox started a second read during a slow read")
				}
			}
			m, _ = updated(t, m, tea.KeyMsg{Type: tt.exit})
			if !errors.Is(old.Err(), context.Canceled) {
				t.Fatal("leaving the inbox did not cancel its read")
			}
			if _, cmd := updated(t, m, timer()); cmd != nil {
				t.Fatal("a closed inbox started another refresh")
			}
			m, cmd = updated(t, m, tea.KeyMsg{Type: tt.open})
			if cmd == nil {
				t.Fatal("reopening left no timer")
			}
			if _, batch := cmd().(tea.BatchMsg); batch {
				t.Fatal("reopening started a second read before the old one returned")
			}
			m, cmd = updated(t, m, read())
			if cmd == nil {
				t.Fatal("the old read returned but the reopened inbox did not refresh")
			}
			if got := cmd().(approvalsLoaded).ctx; got != m.inboxCtx {
				t.Fatal("the new read used the previous inbox context")
			}
		})
	}
}

func TestApprovalRefreshKeepsPlace(t *testing.T) {
	first, selected, newest := testApproval("first", 2), testApproval(numberedBody(80), 2), testApproval("new", 2)
	first.ID, selected.ID, newest.ID = 1, 2, 3
	selected.Title = "Selected approval"
	for _, tt := range []struct {
		name   string
		mode   mode
		list   []schema.ApprovalV1
		closed bool
	}{
		{"reading after a reorder", modeInbox, []schema.ApprovalV1{newest, first, selected}, false},
		{"deciding after a reorder", modeDecision, []schema.ApprovalV1{newest, first, selected}, false},
		{"selected approval closes while reading", modeInbox, []schema.ApprovalV1{newest}, true},
		{"selected approval closes while deciding", modeDecision, []schema.ApprovalV1{newest}, true},
		{"last approval closes while deciding", modeDecision, nil, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := approvalModel(t, tt.mode, 80, 24, first)
			m.approvals = append(m.approvals, selected)
			m.selApproval, m.selOption, m.bodyOffset = 1, 1, 4
			m.decisionReason = "a half-written reason"
			m, _ = updated(t, m, approvalsLoaded{approvals: tt.list})
			if m.mode != tt.mode || m.decisionReason != "a half-written reason" || m.bodyOffset != 4 || m.selOption != 1 {
				t.Fatalf("refresh changed the view, draft, body offset or option: %v %q %d %d", m.mode, m.decisionReason, m.bodyOffset, m.selOption)
			}
			if tt.closed {
				view := m.View()
				if m.keptApproval == nil || m.keptApproval.ID != selected.ID ||
					m.selApproval != -1 || !strings.Contains(view, "Selected approval") || !strings.Contains(view, "No longer open") {
					t.Fatalf("closed selection was lost:\n%s", view)
				}
				if got, cmd := updated(t, m, tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil || got.decisionReason != m.decisionReason {
					t.Fatal("enter targeted an unrelated approval or discarded the reason")
				}
			} else if app := m.selectedApproval(); app == nil || app.ID != selected.ID || m.selApproval != 2 {
				t.Fatalf("selected row %d, want approval %d in row 2", m.selApproval, selected.ID)
			}
		})
	}
}

// After one's own decision the list moves on; it doesn't keep the approval as
// one that somebody else closed.
func TestApprovalRefreshAfterOwnDecision(t *testing.T) {
	first, own, last := testApproval("first", 2), testApproval("own", 2), testApproval("last", 2)
	first.ID, own.ID, last.ID = 1, 2, 3
	for _, tt := range []struct {
		name string
		list []schema.ApprovalV1
		want int64
	}{
		{"the next one takes its place", []schema.ApprovalV1{first, last}, 3},
		{"the last row was decided", []schema.ApprovalV1{first}, 1},
		{"nothing is left", nil, 0},
		{"a second decision is still needed", []schema.ApprovalV1{first, own, last}, 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := approvalModel(t, modeDecision, 80, 24, first)
			m.approvals = append(m.approvals, own, last)
			m.selApproval, m.decisionReason, m.decisionSending = 1, "fine", true
			m, _ = updated(t, m, decisionCast{id: own.ID})
			m, _ = updated(t, m, approvalsLoaded{approvals: tt.list})
			if m.keptApproval != nil || m.mode != modeInbox || m.status() != "decision cast" {
				t.Fatalf("after the own decision: kept %v, mode %v, status %q", m.keptApproval, m.mode, m.status())
			}
			var got int64
			if app := m.selectedApproval(); app != nil {
				got = app.ID
			}
			if got != tt.want {
				t.Errorf("selected approval %d, want %d", got, tt.want)
			}
		})
	}
}

// castRecorder notes each decision sent, and whether requests have a limit.
type castRecorder struct {
	stubAPI
	t     *testing.T
	casts *[]int64
}

func (c castRecorder) CastDecision(ctx context.Context, id int64, _ schema.CastDecisionRequestV1) (schema.CastDecisionResponseV1, error) {
	if _, ok := ctx.Deadline(); !ok {
		c.t.Error("a decision waits for the server without a limit")
	}
	*c.casts = append(*c.casts, id)
	return schema.CastDecisionResponseV1{}, nil
}

func (c castRecorder) ListApprovals(ctx context.Context) (schema.ListApprovalsResponseV1, error) {
	if _, ok := ctx.Deadline(); !ok {
		c.t.Error("a read of the inbox waits for the server without a limit")
	}
	return schema.ListApprovalsResponseV1{}, nil
}

// A reason belongs to the approval it was typed for. Whatever closes that
// approval, and whenever the answer comes, the prompt never goes on to another.
func TestReasonNeverReachesAnotherApproval(t *testing.T) {
	typed := func(text string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(text)} }
	enter := tea.KeyMsg{Type: tea.KeyEnter}
	own, other := testApproval("own", 2), testApproval("other", 2)
	own.ID, other.ID = 1, 2
	for _, tt := range []struct {
		name  string
		steps func(m Model) Model
	}{
		{"typed on while the decision was being sent", func(m Model) Model {
			m, _ = updated(t, m, typed(" and more"))
			m, _ = updated(t, m, decisionCast{id: own.ID})
			m, _ = updated(t, m, approvalsLoaded{approvals: []schema.ApprovalV1{other}})
			return m
		}},
		{"opened again for a second decision, then closed by somebody", func(m Model) Model {
			m, _ = updated(t, m, decisionCast{id: own.ID})
			m, _ = updated(t, m, approvalsLoaded{approvals: []schema.ApprovalV1{own, other}})
			m, _ = updated(t, m, enter)
			m, _ = updated(t, m, typed("a second reason"))
			m, _ = updated(t, m, approvalsLoaded{approvals: []schema.ApprovalV1{other}})
			if m.keptApproval == nil || m.keptApproval.ID != own.ID || m.decisionReason != "a second reason" {
				t.Fatal("the open prompt left its own approval")
			}
			return m
		}},
		{"gone from the list before the answer came", func(m Model) Model {
			m, _ = updated(t, m, approvalsLoaded{approvals: []schema.ApprovalV1{other}})
			m, _ = updated(t, m, decisionCast{id: own.ID})
			if m.keptApproval != nil || m.selectedApproval() == nil {
				t.Fatal("the list did not move on after the own decision")
			}
			return m
		}},
		{"left while the decision was being sent", func(m Model) Model {
			m, _ = updated(t, m, tea.KeyMsg{Type: tea.KeyEsc})
			if m.status() != decisionOnItsWay {
				t.Fatalf("leaving a sent decision said %q", m.status())
			}
			m, _ = updated(t, m, tea.KeyMsg{Type: tea.KeyDown})
			if next, _ := updated(t, m, enter); next.mode != modeInbox {
				t.Fatal("another prompt opened while a decision was being sent")
			}
			return m
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var casts []int64
			m := approvalModel(t, modeDecision, 80, 24, own)
			m.api, m.approvals = castRecorder{t: t, casts: &casts}, append(m.approvals, other)
			m, _ = updated(t, m, typed("a reason for the first"))
			m, cmd := updated(t, m, enter)
			if cmd == nil {
				t.Fatal("the decision was not sent")
			}
			_ = cmd()
			m = tt.steps(m)
			if m.mode == modeDecision && (m.shownApproval() == nil || m.shownApproval().ID != own.ID) {
				t.Fatalf("an open prompt moved to approval %v with reason %q", m.shownApproval(), m.decisionReason)
			}
			if m, cmd = updated(t, m, enter); cmd != nil {
				_ = cmd()
			}
			if m.mode == modeDecision && m.shownApproval().ID == other.ID && m.decisionReason != "" {
				t.Errorf("the prompt of another approval opened with %q", m.decisionReason)
			}
			if !slices.Equal(casts, []int64{own.ID}) {
				t.Errorf("decisions went to %v, want only %d", casts, own.ID)
			}
		})
	}
}

func TestKeysOnAClosedApproval(t *testing.T) {
	closed, open := testApproval("closed", 2), testApproval("open", 2)
	closed.ID, open.ID = 1, 2
	for _, how := range []tea.Msg{
		approvalsLoaded{approvals: []schema.ApprovalV1{open}},
		decisionCast{id: closed.ID, err: &cli.ServerError{Code: "approval_terminal"}},
	} {
		for _, key := range []tea.KeyType{tea.KeyUp, tea.KeyDown, tea.KeyPgUp, tea.KeyPgDown, tea.KeyEnter, tea.KeyBackspace} {
			m := approvalModel(t, modeDecision, 80, 24, closed)
			m.approvals = append(m.approvals, open)
			m, _ = updated(t, m, how)
			m, cmd := updated(t, m, tea.KeyMsg{Type: key})
			if cmd != nil || m.keptApproval == nil || m.keptApproval.ID != closed.ID {
				t.Errorf("%T then %v: command %v, kept %v", how, key, cmd != nil, m.keptApproval)
			}
			_ = m.View()
		}
	}
}

// A list read that began before the decision may still hold the approval.
func TestApprovalRefreshDiscardsAReadFromBeforeTheDecision(t *testing.T) {
	var casts []int64
	app := testApproval("body", 2)
	m := NewModel(t.Context(), castRecorder{t: t, casts: &casts}, 7, []string{"general"})
	m.after = func(_ time.Duration, msg tea.Msg) tea.Cmd { return func() tea.Msg { return msg } }
	m, _ = updated(t, m, tea.KeyMsg{Type: tea.KeyTab})
	m.decisionSending = true
	m, cmd := updated(t, m, decisionCast{id: app.ID})
	if cmd != nil {
		t.Fatal("a second read started beside the first")
	}
	m, cmd = updated(t, m, approvalsLoaded{ctx: m.inboxCtx, approvals: []schema.ApprovalV1{app}})
	if len(m.approvals) != 0 || cmd == nil {
		t.Fatalf("the old list was shown (%d approvals) or not read again", len(m.approvals))
	}
	if _, ok := cmd().(approvalsLoaded); !ok {
		t.Fatal("the list was not read again")
	}
}

func TestLateAnswerNamesItsApproval(t *testing.T) {
	first, second := testApproval("first", 2), testApproval("second", 2)
	first.ID, second.ID = 1, 2
	m := approvalModel(t, modeInbox, 80, 24, first)
	m.approvals, m.selApproval, m.decisionSending = append(m.approvals, second), 1, true
	m, _ = updated(t, m, decisionCast{id: first.ID, err: &cli.ServerError{Code: "approval_terminal"}})
	if want := "Approval 1: " + approvalTerminal; m.status() != want {
		t.Errorf("status = %q, want %q", m.status(), want)
	}
}

func TestReopenedInboxDropsClosedApproval(t *testing.T) {
	app := testApproval("body", 2)
	m := approvalModel(t, modeInbox, 80, 24, app)
	m, _ = updated(t, m, approvalsLoaded{})
	if m.keptApproval == nil {
		t.Fatal("the closed approval was not kept while it was read")
	}
	m, _ = updated(t, m, tea.KeyMsg{Type: tea.KeyShiftTab})
	m, _ = updated(t, m, tea.KeyMsg{Type: tea.KeyTab})
	if m.keptApproval != nil || m.selApproval != 0 {
		t.Errorf("reopened with kept %v, row %d", m.keptApproval, m.selApproval)
	}
}

func TestApprovalRefreshReadError(t *testing.T) {
	app := testApproval("body", 2)
	m := approvalModel(t, modeDecision, 80, 24, app)
	m.decisionReason = "keep this"
	first := approvalsLoaded{err: errors.New("cannot read approvals")}
	m, _ = updated(t, m, first)
	if m.status() != first.err.Error() || len(m.approvals) != 1 || m.approvals[0].ID != app.ID || m.decisionReason != "keep this" {
		t.Fatal("first failed read did not keep the list and draft or show the error")
	}
	m.setStatus(modeInbox, "another status")
	m, _ = updated(t, m, approvalsLoaded{err: errors.New("still cannot read approvals")})
	if m.status() != "another status" {
		t.Fatalf("repeated read error displaced the status: %q", m.status())
	}
	m, _ = updated(t, m, approvalsLoaded{approvals: []schema.ApprovalV1{app}})
	m, _ = updated(t, m, first)
	if m.status() != first.err.Error() {
		t.Fatalf("an error after recovery was not shown: %q", m.status())
	}
}

func TestApprovalDecisionKeepsReason(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want string
	}{
		{"someone else decided", &cli.ServerError{Code: "approval_terminal", Message: "resolved"}, approvalTerminal},
		{"deadline passed", &cli.ServerError{Code: "approval_terminal", Message: "expired"}, approvalTerminal},
		{"decision request failed", errors.New("connection lost"), "connection lost"},
		{"no answer", fmt.Errorf("cli: cast decision: %w", &url.Error{Op: "Post", URL: "http://x", Err: context.DeadlineExceeded}), decisionUnsure},
	} {
		t.Run(tt.name, func(t *testing.T) {
			app := testApproval("body", 2)
			m := approvalModel(t, modeDecision, 80, 24, app)
			m.decisionReason = "the full reason"
			m, cmd := updated(t, m, tea.KeyMsg{Type: tea.KeyEnter})
			if cmd == nil || m.decisionReason != "the full reason" {
				t.Fatal("submission did not start or discarded the draft before the answer")
			}
			if _, duplicate := updated(t, m, tea.KeyMsg{Type: tea.KeyEnter}); duplicate != nil {
				t.Fatal("enter sent the same decision twice")
			}
			m, _ = updated(t, m, decisionCast{id: app.ID, err: tt.err})
			if m.mode != modeDecision || m.decisionReason != "the full reason" || m.status() != tt.want {
				t.Fatalf("after refusal: mode %v, reason %q, status %q", m.mode, m.decisionReason, m.status())
			}
			if tt.want == approvalTerminal && (m.keptApproval == nil || len(m.approvals) != 0) {
				t.Fatal("terminal approval did not move from the list to retained details")
			}
		})
	}
}

func TestApprovalReasonSurvivesChatResult(t *testing.T) {
	m := approvalModel(t, modeInbox, 80, 24, testApproval("body", 2))
	m.input = "draft"
	m, _ = updated(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	m, _ = updated(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("draft my reason")})
	m, _ = updated(t, m, messageSent{channel: "general", raw: "draft"})
	if m.decisionReason != "draft my reason" || m.input != "" {
		t.Errorf("after chat send: reason %q, chat draft %q", m.decisionReason, m.input)
	}
}

func TestApprovalDeadlineInDisplayZone(t *testing.T) {
	zone := time.FixedZone("test-east", 5*60*60+30*60)
	for _, tt := range []struct {
		name, deadline, want string
	}{
		{"today locally across UTC midnight", "2027-01-01T20:00:00Z", "Deadline: 01:30"},
		{"tomorrow locally on the same UTC date", "2027-01-02T19:00:00Z", "Deadline: 01-03 00:30"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			at, err := time.Parse(time.RFC3339, tt.deadline)
			if err != nil {
				t.Fatal(err)
			}
			app := testApproval("body", 2)
			app.Deadline = schema.NewTimestamp(at)
			for _, md := range []mode{modeInbox, modeDecision} {
				m := approvalModel(t, md, 80, 24, app)
				m.loc = zone
				m.now = func() time.Time { return time.Date(2027, 1, 2, 8, 0, 0, 0, zone) }
				if v := m.View(); !strings.Contains(v, tt.want) {
					t.Errorf("mode %v lacks %q:\n%s", md, tt.want, v)
				}
			}
		})
	}
}

func TestApprovalInboxEndToEnd(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "conch.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Error(err)
		}
	})
	owner, _, ownerToken, err := st.BootstrapOperator(ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	viewer, err := st.CreatePrincipal(ctx, store.PrincipalHuman, "viewer")
	if err != nil {
		t.Fatal(err)
	}
	requester, err := st.CreatePrincipal(ctx, store.PrincipalHuman, "requester")
	if err != nil {
		t.Fatal(err)
	}
	channel, err := st.CreateChannel(ctx, "general")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []store.Principal{owner, viewer, requester} {
		if _, err := st.AddChannelMember(ctx, "system", channel.ID, p.ID, 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.SetChannelMemberCanDecide(ctx, "system", channel.ID, viewer.ID, true); err != nil {
		t.Fatal(err)
	}
	_, viewerToken, err := st.CreateCredential(ctx, "system", viewer.ID, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, requesterToken, err := st.CreateCredential(ctx, "system", requester.ID, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.New(server.Config{AuthMode: server.AuthRequired, DataDir: t.TempDir()}, st).Handler())
	t.Cleanup(srv.Close)
	client, err := cli.NewClient(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	m := NewModel(ctx, client.WithToken(viewerToken), viewer.ID, []string{"general"})
	m.width, m.height = 80, 24
	m.after = func(_ time.Duration, msg tea.Msg) tea.Cmd { return func() tea.Msg { return msg } }
	m, cmd := updated(t, m, tea.KeyMsg{Type: tea.KeyTab})
	read, timer := inboxCommands(t, cmd)
	m, _ = updated(t, m, read())
	if len(m.approvals) != 0 {
		t.Fatal("inbox was not empty at the start")
	}
	request := schema.CreateApprovalRequestV1{
		ChannelID: channel.ID, Title: "Ship the staging build", Body: "All checks passed.",
		Deadline: schema.NewTimestamp(time.Now().Add(time.Minute)),
		Options: []schema.Option{
			{ID: "yes", Label: "Approve", Kind: schema.OptionKindApprove},
			{ID: "no", Label: "Reject", Kind: schema.OptionKindReject},
		},
	}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/approvals", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+requesterToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var created schema.CreateApprovalResponseV1
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("request returned %s", resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	m, cmd = updated(t, m, timer())
	read, timer = inboxCommands(t, cmd)
	m, _ = updated(t, m, read())
	if len(m.approvals) != 1 || m.approvals[0].ID != created.Approval.ID || !strings.Contains(m.View(), request.Title) {
		t.Fatal("the open inbox did not show the new request")
	}
	m, _ = updated(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	m, _ = updated(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("my unfinished reason")})
	ownerClient, err := cli.NewClient(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	ownerClient.WithToken(ownerToken)
	answer, err := ownerClient.CastDecision(ctx, created.Approval.ID, schema.CastDecisionRequestV1{
		PrincipalID: owner.ID, OptionID: "yes", Reason: "Reviewed elsewhere",
	})
	if err != nil || answer.State != schema.ApprovalStateResolved {
		t.Fatalf("other user did not resolve approval: state %v, error %v", answer.State, err)
	}
	m, cmd = updated(t, m, timer())
	read, _ = inboxCommands(t, cmd)
	m, _ = updated(t, m, read())
	if view := m.View(); len(m.approvals) != 0 || m.mode != modeDecision ||
		!strings.Contains(view, request.Title) || !strings.Contains(view, approvalNoLongerOpen) ||
		!strings.Contains(view, "my unfinished reason") {
		t.Fatalf("decision elsewhere was not reflected in the prompt:\n%s", view)
	}
	var audit bytes.Buffer
	if err := ownerClient.ExportAudit(ctx, 0, 0, &audit); err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, line := range bytes.Split(bytes.TrimSpace(audit.Bytes()), []byte{'\n'}) {
		var event schema.AuditEventV1
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatal(err)
		}
		if event.Subject == fmt.Sprintf("approval:%d", created.Approval.ID) {
			actions = append(actions, event.Action)
		}
	}
	want := []string{store.AuditApprovalCreated, store.AuditDecisionCast, store.AuditApprovalResolved}
	if !slices.Equal(actions, want) {
		t.Errorf("approval audit = %v, want %v", actions, want)
	}
}
