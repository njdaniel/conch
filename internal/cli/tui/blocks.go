package tui

import (
	"context"
	"errors"
	"maps"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/njdaniel/conch/internal/cli"
	"github.com/njdaniel/conch/pkg/schema"
)

// Personal blocks (issue #2049, docs/design/blocks.md), as the web page has
// them: a message by someone the person blocks is one "Blocked message" line
// in the history until it is asked for, and nothing but this view changes.
// Approval and admin-action cards and tombstones never collapse. A direct
// conversation is not collapsed; it takes no new message.
//
// The list is GET /v1/blocks, read at start, on conch.blocks_changed.v1 and
// when the events socket comes back, because the signal is not replayed.

// blockAPI is the read of the block list, apart from API so that a client
// without it shows every message.
type blockAPI interface {
	ListBlocks(context.Context) (schema.ListBlocksResponseV1, error)
}

var _ blockAPI = (*cli.Client)(nil)

const (
	// blockedRow is all a collapsed message shows: not its author, its time or
	// its reactions, as on the web.
	blockedRow = "Blocked message"
	// revealKey shows the lowest collapsed message on screen. The history has
	// no cursor on messages.
	revealKey = "ctrl+e"

	blocksUnreadStatus = "couldn't load your block list; blocked messages are shown"
	// cannotMessage is the web page's words in a conversation with someone
	// blocked.
	cannotMessage = "Can't send a message to this person"
)

type blocksModel struct {
	// ids is who is blocked, from the last read that worked. It is replaced,
	// never changed, so copies of the model can share it; so is revealed.
	ids map[int64]bool
	// revealed is the messages asked for, by id, until the view is left.
	revealed map[int64]bool
	// loading is set while a read is out, and again when another was asked
	// for meanwhile: that answer may be older than the change.
	loading, again bool
	loaded         bool
	// warned is set once the failure to read has been said, and warning is
	// that line until the next key.
	warned  bool
	warning string
}

type blocksLoaded struct {
	list schema.ListBlocksResponseV1
	err  error
}

// eventsBlocksReceived carries a blocks_changed frame.
type eventsBlocksReceived struct{ gen int }

func (m Model) readBlocks() tea.Cmd {
	api, ok := m.api.(blockAPI)
	if !ok {
		return nil
	}
	ctx := m.ctx
	return func() tea.Msg {
		list, err := api.ListBlocks(ctx)
		return blocksLoaded{list: list, err: err}
	}
}

// refreshBlocks reads the list again, one read at a time.
func (m *Model) refreshBlocks() tea.Cmd {
	if m.blocks.loading {
		m.blocks.again = true
		return nil
	}
	cmd := m.readBlocks()
	m.blocks.loading = cmd != nil
	return cmd
}

func (m Model) blocksDone(msg blocksLoaded) (tea.Model, tea.Cmd) {
	m.blocks.loading = false
	var again tea.Cmd
	if m.blocks.again {
		m.blocks.again = false
		again = m.refreshBlocks()
	}
	if msg.err != nil {
		// A list already held stays in force.
		switch {
		case m.blocks.loaded:
		case noBlockList(msg.err):
			m.voiceBlocks(nil)
		default:
			if m.vc.owner != nil {
				m.vc.owner.mix.setUnread()
			}
			if !m.blocks.warned {
				m.blocks.warned, m.blocks.warning = true, blocksUnreadStatus
			}
		}
		return m, again
	}
	ids := make(map[int64]bool, len(msg.list.Blocks))
	for _, block := range msg.list.Blocks {
		ids[block.PrincipalID] = true
	}
	m.blocks.loaded, m.blocks.warning = true, ""
	m.voiceBlocks(ids)
	return m.keepingPlace(func(m *Model) { m.blocks.ids = ids }), again
}

// noBlockList reports whether err says there is no list to read, which is
// nothing to warn of: an older server, or a caller who keeps none (a guest, an
// agent, a server with authentication off) or is not signed in, which other
// lines say.
func noBlockList(err error) bool {
	return cli.BlocksUnsupported(err) || errors.Is(err, cli.ErrUnauthenticated) ||
		cli.IsServerCode(err, schema.ErrorCodeGuestNotAllowed) ||
		cli.IsServerCode(err, schema.ErrorCodeHumanRequired) ||
		cli.IsServerCode(err, schema.ErrorCodeReadStateRequireAuth)
}

// keepingPlace applies change, which may give messages more or fewer lines,
// and keeps the same message at the bottom of a history scrolled up.
func (m Model) keepingPlace(change func(*Model)) Model {
	message, below, anchored := m.scrollAnchor()
	change(&m)
	if anchored {
		m = m.scrollTo(message, below)
	}
	return m
}

// collapsed reports whether message is shown as blockedRow.
func (m Model) collapsed(message schema.MessageV2) bool {
	if !m.blocks.ids[message.AuthorID] || m.blocks.revealed[message.ID] || message.Removed {
		return false
	}
	return message.Payload == nil || !schema.BlockExemptPayload(message.Payload.Schema)
}

// lowestCollapsed is the index of the lowest collapsed message on screen. Like
// historyView it lays out only what is on screen and below it.
func (m Model) lowestCollapsed() (int, bool) {
	if len(m.blocks.ids) == 0 {
		return 0, false
	}
	l := m.chatLayout()
	channel := m.current()
	messages := m.messages[channel]
	need := m.scroll + l.messageRows()
	for i, got := len(messages)-1, 0; i >= 0 && got < need; i-- {
		lines := len(m.messageBlock(channel, messages[i], l.rightW))
		got += lines
		// Some line of it is above the bottom of what is scrolled past.
		if got > m.scroll && m.collapsed(messages[i]) {
			return i, true
		}
	}
	return 0, false
}

// reveal shows the lowest collapsed message on screen.
func (m Model) reveal() Model {
	at, ok := m.lowestCollapsed()
	if !ok {
		if len(m.blocks.ids) > 0 {
			m.setStatus(modeChannels, "no blocked message on screen")
		}
		return m
	}
	id := m.messages[m.current()][at].ID
	return m.keepingPlace(func(m *Model) {
		revealed := maps.Clone(m.blocks.revealed)
		if revealed == nil {
			revealed = make(map[int64]bool)
		}
		revealed[id] = true
		m.blocks.revealed = revealed
	})
}

// dmBlocked reports whether the open conversation is with someone blocked.
func (m Model) dmBlocked() bool {
	return m.dm.id != 0 && m.dm.conversation.ID == m.dm.id && m.blocks.ids[m.dm.conversation.PeerID]
}
