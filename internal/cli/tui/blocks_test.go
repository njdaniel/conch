package tui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/njdaniel/conch/internal/cli"
	"github.com/njdaniel/conch/pkg/schema"
)

// Personal blocks in the history (issue #2049).

// blocksAPI answers GET /v1/blocks with each of answers in turn, the last one
// repeating.
type blocksAPI struct {
	stubAPI
	mu      sync.Mutex
	answers []blocksLoaded
	reads   int
}

func (a *blocksAPI) ListBlocks(context.Context) (schema.ListBlocksResponseV1, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reads++
	if len(a.answers) == 0 {
		return blockList().list, nil
	}
	answer := a.answers[min(a.reads, len(a.answers))-1]
	return answer.list, answer.err
}

func blockList(ids ...int64) blocksLoaded {
	list := schema.ListBlocksResponseV1{Blocks: []schema.BlockV1{}, Limit: schema.MaxBlocks}
	for _, id := range ids {
		list.Blocks = append(list.Blocks, schema.BlockV1{PrincipalID: id, Name: "p", Kind: schema.PrincipalHuman})
	}
	return blocksLoaded{list: list}
}

func said(id, author int64, body string) schema.MessageV2 {
	return schema.MessageV2{Schema: schema.MessageSchemaV2, ID: id, AuthorID: author, Body: body}
}

// blockModel is a chat view of #general holding messages, its block list read.
func blockModel(t *testing.T, api API, blocked []int64, messages ...schema.MessageV2) Model {
	t.Helper()
	m := NewModel(context.Background(), api, 1, []string{"general", "ops"})
	m.width, m.height = 100, 24
	m, _ = update(m, messagesLoaded{channel: "general", messages: messages})
	m, _ = update(m, blockList(blocked...))
	return m
}

func reveal(m Model) Model {
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyCtrlE})
	return m
}

func TestBlockedMessagesCollapse(t *testing.T) {
	payload := func(name string) *schema.Payload { return &schema.Payload{Schema: name, Data: []byte(`{}`)} }
	removed := said(1, 7, schema.MessageRemovedBody)
	removed.Removed = true
	approval, admin, chart, reply, whisper := said(1, 7, "SECRET"), said(1, 7, "SECRET"), said(1, 7, "SECRET"), said(2, 7, "SECRET"), said(1, 7, "SECRET")
	approval.Payload, admin.Payload, chart.Payload = payload(schema.ApprovalV1Name), payload(schema.AdminActionV1Name), payload("conch.chart.v1")
	reply.ThreadRootID = 1
	whisper.Audience = &schema.Audience{Kind: schema.AudienceKindPrincipals, PrincipalIDs: []int64{1}}
	tests := []struct {
		name      string
		blocked   []int64
		message   schema.MessageV2
		collapsed bool
	}{
		{"a blocked person's", []int64{7}, said(1, 7, "SECRET"), true},
		{"someone else's", []int64{8}, said(1, 7, "SECRET"), false},
		{"nobody blocked", nil, said(1, 7, "SECRET"), false},
		{"one's own", []int64{7}, said(1, 1, "SECRET"), false},
		{"a thread reply", []int64{7}, reply, true},
		{"a whisper", []int64{7}, whisper, true},
		{"another payload", []int64{7}, chart, true},
		{"an approval card", []int64{7}, approval, false},
		{"an admin action card", []int64{7}, admin, false},
		{"a tombstone", []int64{7}, removed, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := blockModel(t, &blocksAPI{}, tt.blocked, tt.message)
			lines := m.messageBlock("general", tt.message, 60)
			view := m.View()
			if got := strings.Contains(view, blockedRow); got != tt.collapsed {
				t.Fatalf("collapsed = %v, want %v:\n%s", got, tt.collapsed, view)
			}
			if tt.collapsed && (len(lines) != 1 || lines[0] != statusStyle.Render(blockedRow) || strings.Contains(view, "SECRET")) {
				t.Errorf("collapsed block = %q, want the one row and no text:\n%s", lines, view)
			}
			if got := strings.Contains(view, "show blocked"); got != tt.collapsed {
				t.Errorf("key hint shown = %v, want %v:\n%s", got, tt.collapsed, view)
			}
		})
	}
}

// ctrl+e shows the lowest collapsed message on screen, one a press.
func TestBlockedReveal(t *testing.T) {
	messages := []schema.MessageV2{said(1, 7, "first-secret"), said(2, 8, "open"), said(3, 7, "second-secret")}
	tests := []struct {
		name   string
		keys   int
		shown  []string
		hidden []string
	}{
		{"none asked", 0, []string{"open"}, []string{"first-secret", "second-secret"}},
		{"the lowest first", 1, []string{"second-secret"}, []string{"first-secret"}},
		{"then the next up", 2, []string{"first-secret", "second-secret"}, nil},
		{"and no more", 3, []string{"first-secret", "second-secret", "no blocked message on screen"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := blockModel(t, &blocksAPI{}, []int64{7}, messages...)
			m.input = "draft"
			for range tt.keys {
				m = reveal(m)
			}
			view := m.View()
			for _, text := range tt.shown {
				if !strings.Contains(view, text) {
					t.Errorf("%q is not shown:\n%s", text, view)
				}
			}
			for _, text := range tt.hidden {
				if strings.Contains(view, text) {
					t.Errorf("%q is shown:\n%s", text, view)
				}
			}
			if m.input != "draft" {
				t.Errorf("draft = %q", m.input)
			}
		})
	}
}

// What was asked for is shown in that view only.
func TestBlockedRevealEndsWithTheView(t *testing.T) {
	tab := tea.KeyMsg{Type: tea.KeyTab}
	tests := []struct {
		name  string
		leave func(Model) Model
		shown bool
	}{
		{"staying", func(m Model) Model { m, _ = update(m, tea.WindowSizeMsg{Width: 90, Height: 24}); return m }, true},
		{"help and back", func(m Model) Model { return pressKey(pressK(m, tea.KeyMsg{Type: tea.KeyF1}), "esc") }, true},
		{"a new message", func(m Model) Model {
			m, _ = update(m, messageReceived{channel: "general", message: said(2, 8, "later")})
			return m
		}, true},
		{"another channel and back", func(m Model) Model {
			down, up := tea.KeyMsg{Type: tea.KeyDown}, tea.KeyMsg{Type: tea.KeyUp}
			return pressK(m, down, up)
		}, false},
		{"the inbox and round", func(m Model) Model { return pressK(m, tab, tab, tab) }, false},
		{"the direct messages and back", func(m Model) Model {
			return pressK(m, tea.KeyMsg{Type: tea.KeyCtrlG}, tea.KeyMsg{Type: tea.KeyEsc})
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &blocksDMAPI{}
			m := reveal(blockModel(t, api, []int64{7}, said(1, 7, "SECRET")))
			m = tt.leave(m)
			if m.mode != modeChannels || m.current() != "general" {
				t.Fatalf("mode %v on %q, want back in #general", m.mode, m.current())
			}
			if got := strings.Contains(m.View(), "SECRET"); got != tt.shown {
				t.Errorf("shown = %v, want %v:\n%s", got, tt.shown, m.View())
			}
		})
	}
}

// The list is read again on the signal and on a reconnect, and a change
// applies to what is open.
func TestBlockListChangesWhileOpen(t *testing.T) {
	signal := func(m Model) (Model, tea.Cmd) { return update(m, eventsBlocksReceived{gen: m.ev.gen}) }
	reconnect := func(m Model) (Model, tea.Cmd) {
		m.ev.state = eventsDown
		return update(m, eventsRosterReceived{gen: m.ev.gen})
	}
	tests := []struct {
		name      string
		start     []int64
		change    func(Model) (Model, tea.Cmd)
		answer    blocksLoaded
		collapsed bool
		reads     int
	}{
		{"signal, a block made", nil, signal, blockList(7), true, 1},
		{"signal, a block lifted", []int64{7}, signal, blockList(), false, 1},
		{"reconnect, a block made", nil, reconnect, blockList(7), true, 1},
		{"reconnect, a block lifted", []int64{7}, reconnect, blockList(), false, 1},
		{"a failed read keeps the list", []int64{7}, signal, blocksLoaded{err: errors.New("eof")}, true, 1},
		{"an old socket's signal", nil, func(m Model) (Model, tea.Cmd) {
			return update(m, eventsBlocksReceived{gen: m.ev.gen + 1})
		}, blockList(7), false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &blocksAPI{answers: []blocksLoaded{tt.answer}}
			m := blockModel(t, api, tt.start, said(1, 7, "SECRET"))
			m, cmd := tt.change(m)
			for _, msg := range collect(cmd) {
				if loaded, ok := msg.(blocksLoaded); ok {
					m, _ = update(m, loaded)
				}
			}
			if api.reads != tt.reads {
				t.Errorf("reads = %d, want %d", api.reads, tt.reads)
			}
			view := m.View()
			if got := !strings.Contains(view, "SECRET"); got != tt.collapsed {
				t.Errorf("collapsed = %v, want %v:\n%s", got, tt.collapsed, view)
			}
			if strings.Contains(view, blocksUnreadStatus) {
				t.Errorf("warned with a list held:\n%s", view)
			}
		})
	}
}

// A signal that comes while a read is out asks for one more read.
func TestBlockReadsDoNotOverlap(t *testing.T) {
	api := &blocksAPI{}
	m := NewModel(context.Background(), api, 1, []string{"general"})
	var cmd tea.Cmd
	for range 3 {
		m, cmd = update(m, eventsBlocksReceived{gen: m.ev.gen})
		if got := collect(cmd); slices.ContainsFunc(got, func(msg tea.Msg) bool { _, ok := msg.(blocksLoaded); return ok }) {
			t.Fatal("a second read began while one was out")
		}
	}
	m, cmd = update(m, blockList())
	m = feed(m, cmd)
	if api.reads != 1 || m.blocks.loading || m.blocks.again {
		t.Errorf("reads = %d, loading %v, again %v; want one more read and none out", api.reads, m.blocks.loading, m.blocks.again)
	}
}

func TestBlockListReadAtStart(t *testing.T) {
	for _, channels := range [][]string{{"general"}, nil} {
		api := &blocksAPI{}
		m := NewModel(context.Background(), api, 1, channels)
		var got int
		for _, msg := range collect(m.Init()) {
			if _, ok := msg.(blocksLoaded); ok {
				got++
			}
		}
		if got != 1 || api.reads != 1 {
			t.Errorf("channels %v: %d answers, %d reads; want one", channels, got, api.reads)
		}
	}
}

// A list that cannot be read is said once; an older server, and a caller who
// keeps no list, change nothing.
func TestBlockListUnread(t *testing.T) {
	older := httptest.NewServer(http.NotFoundHandler())
	defer older.Close()
	client, err := cli.NewClient(older.URL, older.Client())
	if err != nil {
		t.Fatal(err)
	}
	_, missing := client.ListBlocks(context.Background())
	if missing == nil {
		t.Fatal("an older server answered")
	}
	refused := func(code string) error { return &cli.ServerError{Status: 403, Code: code} }
	tests := []struct {
		name string
		err  error
		warn bool
	}{
		{"a network failure", errors.New("eof"), true},
		{"a server failure", &cli.ServerError{Status: 500, Code: "internal_error"}, true},
		{"an older server", missing, false},
		{"a guest", refused(schema.ErrorCodeGuestNotAllowed), false},
		{"an agent", refused(schema.ErrorCodeHumanRequired), false},
		{"authentication off", refused(schema.ErrorCodeReadStateRequireAuth), false},
		{"signed out", &cli.UnauthenticatedError{Server: "http://h:1"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := NewModel(context.Background(), &blocksAPI{}, 1, []string{"general"})
			m.width, m.height = 140, 24
			m, _ = update(m, blocksLoaded{err: tt.err})
			// The first page arrives after: the warning is still there.
			m, _ = update(m, messagesLoaded{channel: "general", messages: []schema.MessageV2{said(1, 7, "SECRET")}})
			view := m.View()
			if got := strings.Contains(view, blocksUnreadStatus); got != tt.warn {
				t.Errorf("warned = %v, want %v:\n%s", got, tt.warn, view)
			}
			if !strings.Contains(view, "SECRET") || strings.Contains(view, blockedRow) || strings.Contains(view, "show blocked") {
				t.Errorf("messages are not as they are:\n%s", view)
			}
			// Said once: a key clears it, and a second failure says nothing.
			m = pressKey(m, "x")
			m, _ = update(m, blocksLoaded{err: tt.err})
			if strings.Contains(m.View(), blocksUnreadStatus) {
				t.Errorf("said twice:\n%s", m.View())
			}
		})
	}
}

// Messages keep their place when the list changes under a history scrolled up.
func TestBlockChangeKeepsTheScroll(t *testing.T) {
	var messages []schema.MessageV2
	for i := int64(1); i <= 40; i++ {
		author, body := int64(8), "line "+strconv.FormatInt(i, 10)+" here"
		if i > 30 {
			author, body = 7, "a\nb\nc"
		}
		messages = append(messages, said(i, author, body))
	}
	m := blockModel(t, &blocksAPI{}, nil, messages...)
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRight})
	for range 35 {
		m = pressKey(m, "up")
	}
	bottom := func(m Model) int {
		at, _, ok := m.scrollAnchor()
		if !ok {
			t.Fatal("not scrolled up")
		}
		return at
	}
	before := bottom(m)
	m, _ = update(m, blockList(7))
	if got := bottom(m); got != before {
		t.Errorf("message %d is at the bottom after a block, want %d", got, before)
	}
}

// blocksDMAPI also has direct messages.
type blocksDMAPI struct {
	blocksAPI
	dmAPI
}

func (*blocksDMAPI) ListDMs(context.Context, schema.DMState, string) (schema.ListDMConversationsResponseV1, error) {
	return schema.ListDMConversationsResponseV1{}, nil
}

// A conversation with someone blocked reads as before and takes no message, as
// on the web.
func TestBlockedDirectMessage(t *testing.T) {
	tests := []struct {
		name    string
		blocked []int64
		closed  bool
	}{
		{"not blocked", nil, false},
		{"blocked", []int64{7}, true},
		{"someone else blocked", []int64{8}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := blockModel(t, &blocksDMAPI{}, tt.blocked)
			m, _ = m.enterDM(0)
			m.dm.busy, m.dm.id = false, 3
			m.dm.conversation = schema.DMConversationV1{ID: 3, PeerID: 7, PeerName: "eve", State: schema.DMStateOpen}
			m.dm.page = schema.ListDMMessagesResponseV1{Messages: []schema.DMMessageV1{{ID: 1, AuthorID: 7, Body: "their words"}}}
			m = pressKey(m, "h")
			view := m.View()
			if !strings.Contains(view, "their words") {
				t.Errorf("history is not shown:\n%s", view)
			}
			if got := strings.Contains(view, cannotMessage); got != tt.closed {
				t.Errorf("cannot message = %v, want %v:\n%s", got, tt.closed, view)
			}
			if got := m.dm.draft == ""; got != tt.closed {
				t.Errorf("draft = %q", m.dm.draft)
			}
			m.dm.draft = "hi"
			if _, cmd := m.dmSend(); (cmd == nil) != tt.closed {
				t.Errorf("sends = %v, want %v", cmd != nil, !tt.closed)
			}
		})
	}
}

func TestBlockedHelp(t *testing.T) {
	for _, blocked := range [][]int64{nil, {7}} {
		m := blockModel(t, &blocksAPI{}, blocked)
		has := slices.ContainsFunc(m.helpEntries(), func(e helpEntry) bool { return e.keys == revealKey })
		if !reflect.DeepEqual(has, blocked != nil) {
			t.Errorf("blocked %v: help names %s = %v", blocked, revealKey, has)
		}
	}
}

// A command without a message id never takes a collapsed message: nobody has
// seen what it would act on.
func TestBlockedMessagesAreNotTargets(t *testing.T) {
	mine, theirs := said(1, 1, "mine"), said(2, 7, "SECRET")
	tests := []struct {
		name     string
		blocked  []int64
		messages []schema.MessageV2
		reveals  int
		want     int64 // 0 for no target
	}{
		{"nobody blocked", nil, []schema.MessageV2{mine, theirs}, 0, 2},
		{"the bottom one collapsed", []int64{7}, []schema.MessageV2{mine, theirs}, 0, 1},
		{"after it is shown", []int64{7}, []schema.MessageV2{mine, theirs}, 1, 2},
		{"all collapsed", []int64{7}, []schema.MessageV2{theirs}, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := blockModel(t, &blocksAPI{}, tt.blocked, tt.messages...)
			for range tt.reveals {
				m = reveal(m)
			}
			if id, ok := m.reactionTarget(); id != tt.want || ok != (tt.want != 0) {
				t.Errorf("target = %d, %v; want %d", id, ok, tt.want)
			}
		})
	}
}
