// Package tui implements the interactive Conch terminal client.
package tui

import (
	"context"
	"errors"
	"fmt"
	"github.com/coder/websocket"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/njdaniel/conch/internal/cli"
	"github.com/njdaniel/conch/pkg/schema"
)

// historyLimit is how many of a channel's newest messages the first load reads:
// the most the server returns in one page.
const historyLimit = 100

const (
	archivedChannelNotice = "This channel is archived."
	archivedChannelTag    = " archived"
)

// API is the shared Conch client surface used by the TUI.
type API interface {
	// Messages travel through the v2 methods only: a v1 reader would render a
	// scoped message as an open one, so the v1 methods are deliberately not
	// part of this interface and the TUI cannot call them.
	ListMessagesV2Page(context.Context, string, cli.MessagesPage, int) (schema.ListMessagesResponseV2, error)
	PostMessageV2(ctx context.Context, channel string, authorID int64, body string, audience *schema.Audience) (schema.MessageV2, error)
	// SubscribeV2After sends the visible messages with an id above the given
	// one, then carries on live. The TUI loads a page over REST first and
	// follows from the last id it holds, so a reconnect needs no reload.
	// opened is called once the server has accepted the socket.
	SubscribeV2After(ctx context.Context, channel string, after int64, opened func(), receive func(schema.MessageV2) error) error
	ListNets(context.Context, string) (schema.ListNetsResponseV1, error)
	ListChannelMembers(context.Context, string) (schema.ListChannelMembersResponseV1, error)
	ListChannels(context.Context) (schema.ListChannelsResponse, error)
	ListApprovals(context.Context) (schema.ListApprovalsResponseV1, error)
	CastDecision(context.Context, int64, schema.CastDecisionRequestV1) (schema.CastDecisionResponseV1, error)
	WhoAmI(context.Context) (schema.WhoAmIResponseV1, error)
	// The session calls: the TUI's own session, the events socket that keeps
	// it online and carries the roster, and the runs of a channel.
	CreateSession(context.Context, schema.CreateSessionRequestV1) (schema.SessionV1, error)
	EndSession(context.Context, int64) error
	SubscribeEvents(ctx context.Context, channel string, session int64, handler cli.EventHandler) error
	ListRuns(ctx context.Context, channel string, session int64, page cli.RunsPage, limit int) (schema.ListRunsResponseV1, error)
	// Run detail: one run, its activity and its interventions, and the ask.
	GetRun(ctx context.Context, id int64) (schema.RunV1, error)
	ListActivity(ctx context.Context, run, after int64, limit int) (schema.ListActivityResponseV1, error)
	CreateIntervention(ctx context.Context, run int64, request schema.CreateInterventionRequestV1) (schema.InterventionV1, error)
	ListInterventions(ctx context.Context, run, after int64, limit int) (schema.ListInterventionsResponseV1, error)
	// Read state: the unread count of each channel, and moving the read mark.
	ListReadState(context.Context) (schema.ListReadStateResponseV1, error)
	MarkRead(ctx context.Context, channel string, lastReadID int64) (schema.ReadStateV1, error)
}

type channelsLoaded struct {
	// refresh marks a re-read after a channel-list signal or reconnect. A
	// failure then keeps the list already on screen.
	refresh  bool
	channels []schema.ChannelV0
	err      error
}
type messagesLoaded struct {
	channel  string
	messages []schema.MessageV2
	err      error
	// rev is the revision of what the model held under the name when the read
	// began (subscriptions.life); an answer of another revision is dropped.
	rev int
	// following is set on a load that opens the channel's message socket once
	// the page is in (loadAndFollow); when that load fails there is no socket
	// and the model retries it.
	following bool
}
type messageReceived struct {
	channel string
	// gen is the generation of the socket that read it (subscriptions).
	gen     int
	message schema.MessageV2
}

// netsLoaded carries a channel's net roster. resolve is set when the load was
// started by "/net <want>" because the name was not in the roster we had.
type netsLoaded struct {
	channel string
	nets    []schema.NetV1
	err     error
	resolve bool
	want    string
}

// membersLoaded carries a channel's member list, which names the authors of its
// messages.
type membersLoaded struct {
	channel  string
	revision uint64
	members  []schema.ChannelMemberV1
	err      error
}

// netTarget is where plain messages go instead of the whole channel.
type netTarget struct {
	channel string
	id      int64
	name    string
}

// subscriptionOpened says the server accepted channel's message socket. A
// resumed stream may have nothing to send for a long time, so this, not a
// message, is what ends "reconnecting".
type subscriptionOpened struct {
	channel string
	gen     int
}
type subscriptionEnded struct {
	channel string
	gen     int
	err     error
	// lived is how long the subscription ran; one that stayed up for a while
	// was healthy, so the next drop starts the backoff over.
	lived time.Duration
}

// resubscribeDue fires when a dropped subscription's backoff delay elapses.
type resubscribeDue struct{ channel string }

// statusReconnecting is shown while the selected channel's live subscription
// is down and a retry is scheduled.
const statusReconnecting = "live updates: reconnecting…"

const (
	minResubscribeDelay = cli.MinResubscribeDelay
	maxResubscribeDelay = cli.MaxResubscribeDelay
)

// messageSent is the result of one post. raw is the text as typed, so the input
// is cleared only if the user has not started something new since.
type messageSent struct {
	channel   string
	channelID int64
	rev       int
	raw       string
	whisper   bool
	message   schema.MessageV2
	err       error
}
type approvalsLoaded struct {
	ctx       context.Context
	approvals []schema.ApprovalV1
	// readOnly are the ids, among approvals, this person may see but not
	// decide (issue #450).
	readOnly []int64
	err      error
}

const (
	approvalRefreshInterval = 5 * time.Second
	// How long a read of the list and a decision wait for the server.
	approvalReadLimit = 10 * time.Second
	decisionLimit     = 30 * time.Second
)

type approvalRefreshDue struct{ ctx context.Context }

const (
	approvalNoLongerOpen = "This approval is no longer open."
	approvalTerminal     = "This approval was already decided, or it ran out."
	decisionOnItsWay     = "Your decision is on its way. Wait for the answer."
	decisionUnsure       = "No answer: your decision may have counted. Check before you try again."
)

type whoAmILoaded struct {
	// refresh marks a re-read after a permissions change: success updates
	// what the caller holds and nothing else, and a failure changes nothing.
	refresh bool
	who     schema.WhoAmIResponseV1
	err     error
}
type decisionCast struct {
	id  int64
	err error
}

type mode int

const (
	modeChannels mode = iota
	modeInbox
	modeDecision
	// modeAgents follows modeDecision so the modes that existed keep their
	// values; tab reaches it from the inbox.
	modeAgents
	// modeRun is run detail, opened from the Agents view or the Runs view; esc
	// goes back to the one it came from.
	modeRun
	// modeRuns is the Runs view: the channel's runs. r in the Agents view enters
	// it, a goes back, tab moves on to the channels.
	modeRuns
	// modeDirectory is the channel directory and modeCommunity the community's
	// members (ADR-013, directory.go and community.go). Both are entered from
	// the chat view and esc goes back to it.
	modeDirectory
	modeCommunity
	modeDM
)

// Model is the root Bubble Tea model. Network results enter Update as messages,
// keeping state transitions deterministic and independently testable.
type Model struct {
	dm       dmView
	ctx      context.Context
	api      API
	authorID int64
	// authenticated is true when the client sends a credential; the author is
	// then whoever the server says it is, learned from whoami.
	authenticated bool
	userName      string
	// visit is the person's guest visit, from whoami, while they are a
	// temporary guest (ADR-009): their name is then shown as "Guest:
	// <label> · <tag>", with when the visit ends. nil for everyone else.
	visit *schema.GuestV1
	// whoErr is why whoami failed; nil while it is pending or after success.
	whoErr   error
	channels []string
	// channelIDs lets a refresh follow a channel whose name changed.
	channelIDs map[string]int64
	// channelTopics is the one-line topic of each channel from the last list.
	channelTopics map[string]string
	// subs holds each channel's message socket and its generation.
	subs *subscriptions
	// archivedAt holds each archived channel's timestamp. Map presence marks an
	// archive; a nil timestamp is one learned from a channel_archived refusal.
	archivedAt map[string]*time.Time
	selected   int
	messages   map[string][]schema.MessageV2
	subscribed map[string]bool
	input      string
	// channelStatus and inboxStatus are the status line of each mode. A
	// background result writes the status of the mode it belongs to, so it
	// cannot replace what the user is looking at in another mode. The decision
	// prompt shares inboxStatus: it is entered from the inbox, esc returns to
	// it, and a refresh of the approvals it decides on reports there.
	channelStatus  string
	inboxStatus    string
	width          int
	height         int
	events         chan tea.Msg
	mode           mode
	approvals      []schema.ApprovalV1
	inboxCtx       context.Context
	inboxCancel    context.CancelFunc
	inboxReading   bool
	inboxReadAgain bool
	inboxReadError string
	// keptApproval stays in the details pane when it leaves the open list.
	// While it is shown, selApproval is -1 and no open row is selected.
	keptApproval    *schema.ApprovalV1
	decisionSending bool
	decisionReason  string
	// decidedID is the approval this person decided last. It leaves the open
	// list because of them, so the list moves on rather than keep it.
	decidedID int64
	// readOnly holds the approvals shown that this person may not decide
	// (issue #450): they are marked in the list and cannot be opened for a
	// decision.
	readOnly    map[int64]bool
	selApproval int
	selOption   int
	// bodyOffset is the first line of the selected approval's body shown in
	// the details pane. Only pgup/pgdn move it, and it is back to 0 whenever
	// the selected approval changes.
	bodyOffset int
	// scroll is how many lines the message pane is scrolled up from the newest
	// line of the selected channel; 0 follows the newest. It is counted from
	// the bottom so that a message arriving while it is above 0 can move it
	// along (addMessages) and the lines on screen stay where they are. A
	// message can take several lines; a resize, which wraps them again, keeps
	// the same message at the bottom (scrollAnchor).
	scroll int
	// loadingChannels is true while the channel list is being fetched from the
	// server; initially the model has no channels until channelsLoaded arrives.
	loadingChannels bool
	// channelsAgain collapses signals received during a fetch into one more.
	channelsAgain bool
	// notice is a channel-list notice that must survive the "connected" status
	// a backfill would otherwise write.
	notice string
	// channelsErr is why the channel list could not be read. There are then
	// no channels, and the message pane says what failed and where.
	channelsErr error
	// backoff is the delay the next failure of a channel's subscription will
	// wait; absent means minResubscribeDelay.
	backoff map[string]time.Duration
	// retryPending marks channels whose resubscribeDue timer is in flight. It
	// is what keeps "select away and back" from starting a second subscription
	// while the timer is still going to start one.
	retryPending map[string]bool
	// nets is each channel's net roster as last loaded; it resolves "/net
	// <name>" and the names shown in scope badges.
	nets map[string][]schema.NetV1
	// members is each channel's member names as last loaded, by principal id.
	// A channel whose list never loaded has no entry, and its authors show as
	// numbers.
	members        map[string]map[int64]schema.ChannelMemberV1
	memberRevision map[string]uint64
	// departed is what the channel's authors route named for authors the member
	// list does not have, and authorsAsked the ids it has been asked about
	// (authors.go). Both are dropped when the member list is read again.
	departed     map[string]map[int64]schema.ChannelAuthorV1
	authorsAsked map[string]map[int64]bool
	// now and loc give the clock and the time zone message times are shown in.
	// Injectable so tests do not depend on the machine or on today's date; a nil
	// loc means the local zone.
	now func() time.Time
	loc *time.Location
	// target is the net plain messages are sent to; nil means the channel.
	// It is never carried across channels, and nothing ever falls back from a
	// scoped send to a channel-wide one.
	target *netTarget
	// pendingNet is the name a "/net <name>" lookup is waiting on, "" for
	// none. Only the lookup the user last asked for may change the target: a
	// later "/net", another "/net <name>" or a channel switch clears or
	// replaces it, and a result that arrives after that is only a roster
	// refresh.
	pendingNet string
	// sending is true while a post is in flight, so a second enter cannot
	// send the same text twice.
	sending bool
	// whisperNoted records that the audit-log notice was shown this session.
	whisperNoted bool
	// after schedules msg to be delivered once d has elapsed. Injectable so
	// tests can observe the delay instead of sleeping through it.
	after func(d time.Duration, msg tea.Msg) tea.Cmd
	// voice is the selected channel's presence subscription and roster. It is
	// display only and never gets in the way of typing or messages.
	voice voiceModel
	// wrapped holds the selected approval's body as last laid out. It is a
	// pointer so View, which cannot change the model, can fill it: a body
	// can be megabytes, too much to lay out again on every keystroke.
	wrapped *wrappedBody
	// own is the TUI's own session, shared by every copy of the model so that
	// Run can end it after the program has returned. session is its id once
	// created; sessionFailed says creating it failed, which leaves the roster
	// unavailable without stopping anything else.
	own           *ownSession
	session       int64
	sessionFailed bool
	// ev is the events socket of the selected channel and its roster. Roster
	// frames change nothing but this: not the draft, not the selection.
	ev eventsModel
	// loaded marks channels whose first page of history has arrived: from then
	// on the message socket is opened after the stream mark, with no reload.
	loaded map[string]bool
	// streamed is, per channel, the highest message id that came from the
	// server's stream of the channel: a loaded page or a subscription frame.
	// A dropped subscription resumes after it. A message this client sent
	// is not counted: its reply can carry a higher id than messages others
	// posted while the socket was down, and resuming after it would skip
	// them.
	streamed map[string]int64
	// selAgent is the principal id of the selected agent in the Agents view,
	// and expanded the agents whose sessions are shown.
	selAgent int64
	expanded map[int64]bool
	// selSub is the cursor under the selected agent when it is expanded: 0 is
	// the agent's own line, then its sessions and their newest runs.
	selSub int
	// sessionRuns is the newest runs of each session that was unfolded, read
	// from the server and then kept current by the run frames.
	sessionRuns map[sessionRunKey][]schema.RunV1
	// agentsStatus is the one line the Agents view shows in place of its name,
	// until the next key: why run detail closed, or a failed read.
	agentsStatus string
	// rd is the open run of run detail; the zero value is none.
	rd runDetail
	// runs is the Runs view of the selected channel.
	runs runsView
	// rs is the person's read state: the unread counts and the read mark.
	rs readState
	// react is whole reaction state by channel and message, hydrated over REST
	// and replaced by events or write responses.
	react reactionModel
	// mod is the confirmed moderation operation and its in-flight request.
	mod moderationModel
	// blocks is who the person blocks (blocks.go).
	blocks blocksModel
	// clockTicking is true while the once-a-second redraw (clockTick) is armed.
	clockTicking bool
	// focus is the pane of the chat view the arrow keys move. Like the draft
	// and the selection it is not about the terminal, so a resize keeps it.
	focus paneFocus
	// help is true while the help overlay is open (help.go), and helpTop is
	// its first line on screen when it is longer than the pane.
	help    bool
	helpTop int
	// helpTopic is what the help overlay shows: the keys of the view, or
	// the voice pages that /voice help and /voice status open.
	helpTopic helpTopic
	// vc is voice: the supervisor of the conch-voice helper this TUI owns,
	// and what it last said (voicectl.go).
	vc voiceCtl
	// comm is the client's community calls, nil when it has none. role is the
	// caller's role from whoami: the voice switch is offered to operators.
	// dir and people are the directory and the member view.
	comm CommunityAPI
	role schema.PrincipalRole
	// owner and permissions are what whoami said the caller holds; permsKnown
	// is false for a server that sends no permissions.
	owner       bool
	permissions []schema.Permission
	permsKnown  bool
	dir         directoryView
	community   communityView
}

// setStatus records status for mode; modeDecision shares the inbox's.
func (m *Model) setStatus(mode mode, status string) {
	status = sanitize(status)
	if mode == modeChannels {
		m.channelStatus = status
		return
	}
	m.inboxStatus = status
}

// status is the status line of the mode the user is in.
func (m Model) status() string {
	switch m.mode {
	case modeChannels:
		if m.blocks.warning != "" {
			return m.blocks.warning
		}
		return m.channelStatus
	case modeAgents:
		if m.agentsStatus != "" {
			return m.agentsStatus
		}
		// The mode is named, and so is the channel it is about.
		return "agents: " + sanitize(m.current())
	case modeRun:
		return m.runStatus()
	case modeRuns:
		return m.runsStatus()
	case modeDirectory:
		return m.directoryStatus()
	case modeCommunity:
		return m.communityStatus()
	case modeDM:
		return m.dm.status
	}
	return m.inboxStatus
}

func tickAfter(d time.Duration, msg tea.Msg) tea.Cmd {
	return tea.Tick(d, func(time.Time) tea.Msg { return msg })
}

// NewModel constructs a model for the configured channels. When channels is
// empty (after trimming) the model starts with no channels and asks the server
// for the list in Init.
func NewModel(ctx context.Context, api API, authorID int64, channels []string) Model {
	clean := make([]string, 0, len(channels))
	seen := make(map[string]bool)
	for _, channel := range channels {
		channel = strings.TrimSpace(channel)
		if channel != "" && !seen[channel] {
			clean = append(clean, channel)
			seen[channel] = true
		}
	}
	m := Model{ctx: ctx, api: api, authorID: authorID,
		channelIDs: make(map[string]int64), channelTopics: make(map[string]string), subs: newSubscriptions(), archivedAt: make(map[string]*time.Time),
		messages: make(map[string][]schema.MessageV2), nets: make(map[string][]schema.NetV1), members: make(map[string]map[int64]schema.ChannelMemberV1), memberRevision: make(map[string]uint64), now: time.Now, subscribed: make(map[string]bool),
		events: make(chan tea.Msg, 64), mode: modeChannels,
		backoff: make(map[string]time.Duration), retryPending: make(map[string]bool), after: tickAfter, wrapped: &wrappedBody{},
		own: &ownSession{}, loaded: make(map[string]bool), streamed: make(map[string]int64), expanded: make(map[int64]bool),
		sessionRuns: make(map[sessionRunKey][]schema.RunV1), rs: newReadState(), react: newReactionModel(api), mod: newModerationModel(api)}
	if v, ok := api.(VoiceAPI); ok {
		m.voice.api = v
	}
	if c, ok := api.(CommunityAPI); ok {
		m.comm = c
	}
	// Init reads the block list.
	_, m.blocks.loading = api.(blockAPI)
	if len(clean) == 0 {
		m.loadingChannels = true
		return m
	}
	m.channels = clean
	m.subscribed[clean[0]] = true
	return m
}

// WithCredential marks the model as running with a bearer credential: Init
// asks the server who the user is, and that answer replaces the author ID.
func (m Model) WithCredential() Model {
	m.authenticated = true
	// Identity comes from the server only; never act as a caller-supplied id.
	m.authorID = 0
	return m
}

// Init starts REST backfill and the live subscription for the selected
// channel, or fetches the channel list first when none was configured.
func (m Model) Init() tea.Cmd {
	var who tea.Cmd
	if m.authenticated {
		who = m.loadWhoAmI()
	}
	if m.loadingChannels {
		return tea.Batch(who, m.startSession(), m.loadChannels(), m.loadReadState(), m.readBlocks(), m.waitEvent())
	}
	return tea.Batch(who, m.startSession(), m.loadAndFollow(), m.loadNets(false, ""), m.loadMembers(), m.kickVoice(), m.loadReadState(), m.readBlocks(), m.waitEvent())
}

// typedBurst reports whether msg is several typed characters that arrived in
// one read of the terminal. Bubble Tea hands those over as one KeyRunes
// message, and its String() is the characters themselves, so the two typed
// letters "u" and "p" read as the name of the up arrow, "e", "n", "d" as the
// end key, and "t", "a", "b" as tab. The key handlers match on that string.
// Pasted text (Paste set, whose String() is bracketed) and Alt chords are not
// bursts.
func typedBurst(msg tea.Msg) (tea.KeyMsg, bool) {
	key, ok := msg.(tea.KeyMsg)
	return key, ok && key.Type == tea.KeyRunes && len(key.Runes) > 1 && !key.Paste && !key.Alt
}

// typeBurst applies the characters of a burst one at a time, in order, as the
// person typed them: text goes into the draft and none of it is a named key
// (issue #1156, where "p309interrupted" lost its "up" and moved the selection
// to the channel above).
func (m Model) typeBurst(key tea.KeyMsg) (tea.Model, tea.Cmd) {
	var next tea.Model = m
	cmds := make([]tea.Cmd, 0, len(key.Runes))
	for _, r := range key.Runes {
		var cmd tea.Cmd
		next, cmd = next.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		cmds = append(cmds, cmd)
	}
	return next, tea.Batch(cmds...)
}

// Update applies keyboard, window, and injected API-result messages.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.update(msg)
	// A blocked message asked for is shown in this view only: leaving the chat
	// view collapses it again.
	if after, ok := next.(Model); ok && m.mode == modeChannels && after.mode != modeChannels {
		after.blocks.revealed = nil
		next = after
	}
	return next, cmd
}

func (m Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if key, ok := typedBurst(msg); ok {
		return m.typeBurst(key)
	}
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		// A history read scrolled up keeps the same message at the bottom of
		// the pane, however its lines wrap at the new width.
		message, below, anchored := m.scrollAnchor()
		m.width, m.height = msg.Width, msg.Height
		if anchored {
			m = m.scrollTo(message, below)
		}
	case tea.MouseMsg:
		return m.mouse(msg)
	case tea.KeyMsg:
		// Said once: the warning goes with the next key.
		if m.mode == modeChannels {
			m.blocks.warning = ""
		}
		if m.help {
			next, handled := m.helpKey(msg.String())
			if handled {
				return next, nil
			}
			// ctrl+c: the help is closed, and the key goes on to the view.
			m = next
		}
		if m.opensHelp(msg.String()) {
			m.help, m.helpTop, m.helpTopic = true, 0, topicKeys
			return m, nil
		}
		if m.mode == modeDM {
			return m.dmKey(msg)
		}
		if m.mode == modeDirectory {
			return m.directoryKey(msg)
		}
		if m.mode == modeCommunity {
			return m.communityKey(msg)
		}
		if m.mode == modeChannels {
			if m.mod.pending != nil {
				return m.moderationKey(msg)
			}
			// Not typed text: the directory and the community.
			switch msg.String() {
			case "ctrl+d":
				return m.enterDirectory()
			case "ctrl+g":
				return m.enterDM(0)
			case "ctrl+p":
				return m.enterCommunity()
			case "ctrl+r", "ctrl+u":
				if next, refused := m.refuseArchivedWrite(); refused {
					return next, nil
				}
				command := "react"
				if msg.String() == "ctrl+u" {
					command = "unreact"
				}
				return m.reactionKeyCommand(command), nil
			case "ctrl+o":
				return m.reactionKeyCommand("reactors"), nil
			case revealKey:
				return m.reveal(), nil
			}
		}
		if m.mode == modeRun {
			if m.channelArchived(m.current()) && m.runWriteKey(msg) {
				next, _ := m.refuseArchivedWrite()
				return next, nil
			}
			return m.runKey(msg)
		}
		if m.mode == modeAgents {
			// A line about the last key is read once.
			m.agentsStatus = ""
			if msg.String() == "r" {
				return m.enterRuns()
			}
		}
		if m.mode == modeRuns {
			if next, cmd, ok := m.runsKey(msg.String()); ok {
				return next, cmd
			}
		}
		switch msg.String() {
		case "ctrl+c", "esc":
			if m.mode == modeDecision {
				m.mode = modeInbox
				m.decisionReason = ""
				if m.decisionSending {
					m.setStatus(modeInbox, decisionOnItsWay)
				} else {
					m.setStatus(modeInbox, "canceled decision")
				}
				return m, nil
			}
			m.stopApprovalRefresh()
			return m, tea.Quit
		case "tab":
			switch m.mode {
			case modeChannels:
				return m.openInbox()
			case modeInbox:
				m.stopApprovalRefresh()
				m.mode = modeAgents
				return m, nil
			case modeAgents, modeRuns:
				// The channel status is left as it is: results that landed
				// while the user was away are already recorded in it.
				m.mode = modeChannels
				return m, m.markReading()
			}
		case "shift+tab":
			// The views in the other direction. A decision in progress is
			// left with esc, as tab does not leave it either.
			switch m.mode {
			case modeChannels:
				m.mode = modeAgents
				return m, nil
			case modeAgents:
				return m.openInbox()
			case modeRuns:
				m.mode = modeAgents
				return m, nil
			case modeInbox:
				m.stopApprovalRefresh()
				m.mode = modeChannels
				return m, m.markReading()
			}
		case "left", "right":
			// The chat view's two panes; anywhere else the arrows have no
			// sideways meaning.
			if m.mode == modeChannels {
				m.focus = focusChannels
				if msg.String() == "right" {
					m.focus = focusMessages
				}
			}
			return m, nil
		case "home", "end":
			if m.mode == modeChannels {
				if msg.String() == "end" {
					return m.scrolled(-m.scroll)
				}
				channel := m.current()
				return m.scrolled(m.historyHeight(channel, m.messages[channel]))
			}
		case "up":
			switch m.mode {
			case modeChannels:
				if m.focus == focusMessages {
					return m.scrolled(1)
				}
				return m.selectChannel(-1)
			case modeInbox:
				m.selectApproval(m.selApproval - 1)
				return m, nil
			case modeDecision:
				m.selOption = max(0, m.selOption-1)
				return m, nil
			case modeAgents:
				return m.moveAgent(-1), nil
			}
		case "down":
			switch m.mode {
			case modeChannels:
				if m.focus == focusMessages {
					return m.scrolled(-1)
				}
				return m.selectChannel(1)
			case modeInbox:
				m.selectApproval(m.selApproval + 1)
				return m, nil
			case modeDecision:
				app := m.selectedApproval()
				if app == nil || len(app.Options) == 0 {
					return m, nil
				}
				m.selOption = min(len(app.Options)-1, m.selOption+1)
				return m, nil
			case modeAgents:
				return m.moveAgent(1), nil
			}
		case "pgup", "pgdown":
			if m.mode == modeInbox || m.mode == modeDecision {
				return m.scrollBody(msg.String() == "pgdown"), nil
			}
			if m.mode == modeChannels {
				step := max(1, m.layout().messageRows()-1)
				if msg.String() == "pgdown" {
					step = -step
				}
				return m.scrolled(step)
			}
		case "enter":
			switch m.mode {
			case modeChannels:
				return m.submit()
			case modeAgents:
				return m.activateAgent()
			case modeInbox:
				if m.keptApproval != nil {
					m.setStatus(modeInbox, approvalNoLongerOpen)
					return m, nil
				}
				if m.decisionSending {
					m.setStatus(modeInbox, decisionOnItsWay)
					return m, nil
				}
				app := m.selectedApproval()
				if app != nil && m.readOnly[app.ID] {
					m.setStatus(modeInbox, "view only: you may not decide this")
					return m, nil
				}
				if app != nil {
					m.mode = modeDecision
					m.selOption = 0
					m.decisionReason = ""
					m.setStatus(modeInbox, "type reason to decide")
					return m, nil
				}
			case modeDecision:
				if m.keptApproval != nil {
					m.setStatus(modeInbox, approvalNoLongerOpen)
					return m, nil
				}
				if m.decisionSending {
					m.setStatus(modeInbox, decisionOnItsWay)
					return m, nil
				}
				reason := strings.TrimSpace(m.decisionReason)
				if reason == "" {
					m.setStatus(modeInbox, "reason is required")
					return m, nil
				}
				if m.authorID <= 0 {
					m.setStatus(modeInbox, m.noAuthorStatus("decide"))
					return m, nil
				}
				app := m.selectedApproval()
				if app == nil {
					m.setStatus(modeInbox, "no approval selected")
					m.mode = modeInbox
					return m, nil
				}
				if m.readOnly[app.ID] {
					m.setStatus(modeInbox, "view only: you may not decide this")
					return m, nil
				}
				if len(app.Options) == 0 || m.selOption < 0 || m.selOption >= len(app.Options) {
					m.setStatus(modeInbox, "select a decision option")
					return m, nil
				}
				// Only an option the person can see may be cast: on a terminal
				// too small to lay the decision out, nothing is chosen.
				if d, ok := m.selectedDetails(); !ok || !d.optionShown {
					m.setStatus(modeInbox, "terminal too small to decide; enlarge it")
					return m, nil
				}
				opt := app.Options[m.selOption]
				m.decisionSending = true
				m.setStatus(modeInbox, "casting decision…")
				return m, m.castDecision(app.ID, opt.ID, reason)
			}
		default:
			if m.mode == modeDecision {
				m.decisionReason = editDraft(m.decisionReason, msg)
			} else if m.mode == modeChannels && !m.channelArchived(m.current()) {
				m.input = editDraft(m.input, msg)
			}
		}
	case dmPollDue:
		if m.mode == modeDM && m.dm.ctx == msg.ctx {
			cmd := m.refreshDM()
			return m, tea.Batch(cmd, dmPoll(msg.ctx))
		}
	case dmLoaded:
		return m.dmLoadDone(msg), nil
	case dmOpened:
		return m.dmOpenDone(msg)
	case dmWritten:
		return m.dmWriteDone(msg)
	case directoryLoaded:
		return m.directoryLoaded(msg)
	case channelActed:
		return m.channelActed(msg)
	case communityLoaded:
		return m.communityLoaded(msg)
	case voiceSwitched:
		return m.voiceSwitched(msg)
	case blocksLoaded:
		return m.blocksDone(msg)
	case eventsBlocksReceived:
		if msg.gen != m.ev.gen {
			return m, m.waitEvent()
		}
		return m, tea.Batch(m.waitEvent(), m.refreshBlocks())
	case readStateLoaded:
		return m.readStateLoaded(msg)
	case readMarked:
		return m.readMarked(msg)
	case markDue:
		return m.markDue(msg)
	case voiceKick:
		return m, m.beginVoice()
	case voicePresenceReceived:
		return m.voicePresence(msg)
	case voiceEnded:
		return m.voiceEnded(msg)
	case voiceRetryDue:
		return m.voiceRetry(msg)
	case voiceStatusMsg:
		return m.voiceStatus(msg)
	case voiceDone:
		return m.voiceDone(msg)
	case voicePage:
		return m.openVoicePage(msg), nil
	case sessionStarted:
		return m.sessionStarted(msg)
	case eventsRosterReceived:
		return m.eventsRoster(msg)
	case reactionSummaryReceived:
		return m.reactionEvent(msg)
	case reactionConfirmationDue:
		return m, m.retryReactionConfirmation(msg)
	case reactionHydrationDue:
		return m, m.flushReactionHydration(msg.channel)
	case reactionsLoaded:
		return m.reactionLoadDone(msg)
	case reactionWritten:
		if cli.IsServerCode(msg.err, schema.ErrorCodeChannelArchived) {
			m.react.writing = false
			return m.archiveRefusal(msg.channel, msg.channelID, msg.rev)
		}
		return m.reactionDone(msg)
	case reactorsListed:
		return m.reactorsDone(msg), nil
	case moderationDone:
		return m.moderationFinished(msg), nil
	case membersEventReceived:
		return m.membersEvent(msg)
	case messageRemovalReceived:
		return m.messageRemoval(msg)
	case messagesReconciled:
		return m.reconciled(msg)
	case reconcileDue:
		return m.reconcileRetry(msg)
	case eventsRunReceived:
		return m.eventsRun(msg)
	case eventsActivityReceived:
		return m.eventsActivity(msg)
	case eventsInterventionReceived:
		return m.eventsIntervention(msg)
	case eventsChannelsReceived:
		if msg.gen != m.ev.gen {
			return m, m.waitEvent()
		}
		return m, tea.Batch(m.waitEvent(), m.refreshChannels())
	case eventsPermissionsReceived:
		// The frame says only that they may have changed: whoami is read
		// again, and the pane and the offered commands follow its answer.
		if msg.gen != m.ev.gen {
			return m, m.waitEvent()
		}
		return m, tea.Batch(m.waitEvent(), m.reloadWhoAmI())
	case runRead:
		return m.runRead(msg)
	case activityRead:
		return m.activityRead(msg)
	case interventionsRead:
		return m.interventionsRead(msg)
	case interventionSent:
		if cli.IsServerCode(msg.err, schema.ErrorCodeChannelArchived) {
			if msg.runID == m.rd.runID {
				m.rd.sending = false
			}
			return m.archiveRefusal(msg.channel, msg.channelID, msg.rev)
		}
		return m.interventionSent(msg)
	case sessionRunsLoaded:
		return m.sessionRunsLoaded(msg)
	case runsLoaded:
		return m.runsLoaded(msg)
	case clockTick:
		return m.clockTicked()
	case eventsEnded:
		return m.eventsEnded(msg)
	case eventsRetryDue:
		return m.eventsRetry(msg)
	case whoAmILoaded:
		if msg.refresh {
			if msg.err == nil {
				m.role = msg.who.Role
				m.owner = msg.who.Owner
				m.permissions = msg.who.Permissions
				m.permsKnown = msg.who.Permissions != nil || msg.who.PermissionsRevision > 0
				m = m.permissionsMoved()
			}
			return m, nil
		}
		if msg.err != nil {
			m.whoErr = msg.err
			m.setStatus(modeChannels, whoErrText(msg.err))
			if errors.Is(msg.err, cli.ErrUnauthenticated) {
				// Signed out: the login no longer works, so voice stops.
				return m.voiceSignedOut()
			}
			return m, nil
		}
		m.whoErr = nil
		m.authorID = msg.who.ID
		m.userName = msg.who.Name
		m.role = msg.who.Role
		m.owner = msg.who.Owner
		m.permissions = msg.who.Permissions
		m.permsKnown = msg.who.Permissions != nil || msg.who.PermissionsRevision > 0
		m.visit = nil
		if g := msg.who.Guest; g != nil {
			// Shown from the visit the server describes, never from the
			// name's text (cli.WhoAmI has checked that it is well-formed).
			visit := *g
			m.visit = &visit
			m.userName = schema.GuestDisplayName(g.Label, g.Handle)
			m.setStatus(modeChannels, "signed in as "+sanitize(m.userName)+", a temporary guest until "+m.clockTime(g.ExpiresAt)+"; your messages remain after the visit ends")
			return m.voiceIdentity(msg.who.ID)
		}
		m.setStatus(modeChannels, "signed in as "+sanitize(msg.who.Name))
		// A helper started for another account would speak as them.
		return m.voiceIdentity(msg.who.ID)
	case approvalRefreshDue:
		if m.inboxCtx == msg.ctx && msg.ctx != nil {
			read := m.refreshApprovals()
			return m, tea.Batch(read, m.nextApprovalRefresh())
		}
	case approvalsLoaded:
		return m.approvalsLoadDone(msg)
	case decisionCast:
		m.decisionSending = false
		// The answer may come when another approval is on the screen: then it
		// says which one it is about.
		about := ""
		if app := m.shownApproval(); app != nil && app.ID != msg.id {
			about = fmt.Sprintf("Approval %d: ", msg.id)
		}
		var unanswered *url.Error
		switch {
		case cli.IsServerCode(msg.err, "approval_terminal"):
			if app := m.selectedApproval(); app != nil && app.ID == msg.id {
				m.keptApproval = app
				m.approvals = slices.Concat(m.approvals[:m.selApproval], m.approvals[m.selApproval+1:])
				m.selApproval = -1
			}
			m.setStatus(modeInbox, about+approvalTerminal)
		case errors.As(msg.err, &unanswered):
			m.setStatus(modeInbox, about+decisionUnsure)
		case msg.err != nil:
			m.setStatus(modeInbox, about+msg.err.Error())
		default:
			m.setStatus(modeInbox, "decision cast")
			m.decidedID = msg.id
			// No other prompt can have been opened while this one was being
			// sent, so an open one is this approval's: it closes, with whatever
			// was typed since. A reason never goes on to another approval.
			if m.mode == modeDecision {
				m.mode = modeInbox
				m.decisionReason = ""
			}
			if m.keptApproval != nil && m.keptApproval.ID == msg.id {
				m.keptApproval, m.selApproval, m.bodyOffset = nil, 0, 0
			}
		}
		if (msg.err == nil || cli.IsServerCode(msg.err, "approval_terminal")) && m.inboxCtx != nil {
			if m.inboxReading {
				// A list started before the decision may still show the approval.
				m.inboxReadAgain = true
			}
			return m, m.refreshApprovals()
		}
	case channelsLoaded:
		return m.channelsLoadDone(msg)
	case netsLoaded:
		return m.netsLoaded(msg)
	case membersLoaded:
		// A failure changes nothing: names already known stay, and without any
		// the authors show as numbers. The next open or reconnect asks again.
		if msg.err == nil && msg.revision == m.memberRevision[msg.channel] {
			return m.replaceMembers(msg.channel, msg.members)
		}
	case authorsLoaded:
		return m.authorsLoaded(msg)
	case messagesLoaded:
		if !m.subs.liveRev(msg.channel, msg.rev) {
			// A read for a channel that was renamed or lost; the name may be
			// another channel's now.
			return m, nil
		}
		// The result of a channel the user has since left must not overwrite
		// the status of the channel they are looking at.
		stale := msg.channel != m.current()
		if msg.err != nil {
			// The socket was to open after this page: without it there is
			// nothing to follow from, so it retries like a dropped one.
			var retry tea.Cmd
			if channelGone(msg.err) {
				retry = m.refreshChannels()
			}
			if msg.following {
				m.subscribed[msg.channel] = false
				if !stale {
					retry = tea.Batch(retry, m.scheduleResubscribe(msg.channel))
				}
			}
			if stale {
				return m, retry
			}
			// A channel-list notice explains the failure better than the
			// fallback channel's own load error does.
			if m.notice != "" {
				m.setStatus(modeChannels, m.notice)
			} else {
				m.setStatus(modeChannels, msg.err.Error())
			}
			return m, retry
		}
		m.loaded[msg.channel] = true
		m.addMessages(msg.channel, msg.messages)
		m.markStreamed(msg.channel, msg.messages...)
		naming := m.nameAuthors(msg.channel)
		hydrate := m.loadReactions(msg.channel, msg.messages)
		if stale {
			return m, tea.Batch(naming, hydrate)
		}
		switch {
		case m.notice != "":
			m.setStatus(modeChannels, m.notice)
		case m.retryPending[msg.channel]:
			// History loaded, but the live subscription is down and a
			// retry is waiting: "connected" would be untrue.
			m.setStatus(modeChannels, statusReconnecting)
		default:
			m.setStatus(modeChannels, "connected")
		}
		return m, tea.Batch(m.markReading(), naming, hydrate)
	case messageReceived:
		if !m.subs.live(msg.channel, msg.gen) {
			// A socket of a channel that was renamed or lost: its name may
			// belong to another channel now.
			return m, m.waitEvent()
		}
		// Data flowing proves the subscription is healthy.
		delete(m.backoff, msg.channel)
		var hydrate, arrival tea.Cmd
		held := slices.ContainsFunc(m.messages[msg.channel], func(message schema.MessageV2) bool { return message.ID == msg.message.ID })
		heldRemoved := slices.ContainsFunc(m.messages[msg.channel], func(message schema.MessageV2) bool { return message.ID == msg.message.ID && message.Removed })
		if !msg.message.Removed && !heldRemoved && !m.mod.knows(msg.channel, msg.message.ID) {
			arrival = m.countArrival(msg.channel, msg.message)
			if !held {
				hydrate = m.queueReactionHydration(msg.channel, msg.message)
			}
		}
		m.addMessages(msg.channel, []schema.MessageV2{msg.message})
		m.markStreamed(msg.channel, msg.message)
		return m, tea.Batch(m.waitEvent(), arrival, m.markReading(), m.nameAuthors(msg.channel), hydrate)
	case subscriptionOpened:
		if !m.subs.live(msg.channel, msg.gen) {
			return m, m.waitEvent()
		}
		if msg.channel == m.current() && m.channelStatus == statusReconnecting && m.notice == "" {
			m.setStatus(modeChannels, "connected")
		}
		if m.rs.dropped[msg.channel] {
			// Messages may have come while it was down: ask what is unread now.
			delete(m.rs.dropped, msg.channel)
			return m, tea.Batch(m.waitEvent(), m.loadReadState(), m.flushMark(msg.channel))
		}
		return m, tea.Batch(m.waitEvent(), m.flushMark(msg.channel))
	case subscriptionEnded:
		return m.subscriptionEnded(msg)
	case resubscribeDue:
		if !m.retryPending[msg.channel] {
			// Superseded: the channel already resubscribed some other way.
			return m, nil
		}
		delete(m.retryPending, msg.channel)
		if msg.channel != m.current() || m.subscribed[msg.channel] {
			// The user left; selectChannel resubscribes when they return.
			return m, nil
		}
		m.subscribed[msg.channel] = true
		// Resume from the last id held: the server sends what came after it,
		// so nothing is missed and the channel is not loaded again. Only a
		// channel whose first page never arrived loads it now.
		if !m.loaded[msg.channel] {
			return m, tea.Batch(m.loadAndFollow(), m.loadMembers())
		}
		return m, tea.Batch(m.loadMembers(), m.startSubscription(msg.channel))
	case messageSent:
		m.sending = false
		if cli.IsServerCode(msg.err, schema.ErrorCodeChannelArchived) {
			return m.archiveRefusal(msg.channel, msg.channelID, msg.rev)
		}
		if msg.err != nil {
			// The typed text stays so it can be fixed or retried by hand;
			// nothing else is sent in its place. The error text comes from
			// the server, so it is made safe for the terminal like a body.
			m.setStatus(modeChannels, sanitize(msg.err.Error()))
			return m, nil
		}
		if msg.message.ID > 0 {
			// The same message also arrives on the subscription; ids dedupe.
			m.addMessages(msg.channel, []schema.MessageV2{msg.message})
		}
		// What was sent leaves the input; anything typed after enter stays.
		m.input = strings.TrimPrefix(m.input, msg.raw)
		status := "sent"
		if msg.whisper && !m.whisperNoted {
			m.whisperNoted = true
			status += ". " + whisperNotice
		}
		m.setStatus(modeChannels, status)
	}
	return m, nil
}

// subscriptionEnded clears the channel's subscribed flag so it can be started
// again, and for the selected channel schedules that restart after a backoff
// delay so a subscription that fails immediately cannot spin.
func (m Model) subscriptionEnded(msg subscriptionEnded) (tea.Model, tea.Cmd) {
	wait := m.waitEvent()
	if !m.subs.live(msg.channel, msg.gen) || errors.Is(msg.err, context.Canceled) || m.ctx.Err() != nil {
		return m, wait
	}
	if channelGone(msg.err) {
		// Removed from it, or it is gone: the list says which.
		wait = tea.Batch(wait, m.refreshChannels())
	}
	m.subscribed[msg.channel] = false
	m.rs.dropped[msg.channel] = true
	selected := msg.channel == m.current()
	if errors.Is(msg.err, cli.ErrUnauthenticated) {
		// Retrying cannot fix a missing login; the user must act, and
		// re-selecting the channel will try again afterwards. Voice, which
		// rests on the same login, stops.
		if selected && m.notice == "" {
			m.setStatus(modeChannels, msg.err.Error())
		}
		m, stop := m.voiceSignedOut()
		return m, tea.Batch(wait, stop)
	}
	if msg.lived >= maxResubscribeDelay {
		delete(m.backoff, msg.channel)
	}
	if !selected {
		// Nobody is looking; selectChannel resubscribes on return.
		return m, wait
	}
	if m.notice == "" {
		m.setStatus(modeChannels, statusReconnecting)
	}
	return m, tea.Batch(wait, m.scheduleResubscribe(msg.channel))
}

// scheduleResubscribe waits out the channel's backoff delay, which doubles up
// to a limit, and then asks to open the subscription again.
func (m Model) scheduleResubscribe(channel string) tea.Cmd {
	delay, ok := m.backoff[channel]
	if !ok {
		delay = minResubscribeDelay
	}
	m.backoff[channel] = delay * 2
	if m.backoff[channel] > maxResubscribeDelay {
		m.backoff[channel] = maxResubscribeDelay
	}
	m.retryPending[channel] = true
	return m.after(delay, resubscribeDue{channel: channel})
}

func (m Model) selectChannel(delta int) (tea.Model, tea.Cmd) {
	next := m.selected + delta
	if next < 0 || next >= len(m.channels) || next == m.selected {
		return m, nil
	}
	m.selected = next
	return m.openSelected()
}

// openSelected opens the selected channel: its nets, members, voice, events
// and history, as selecting it does.
func (m Model) openSelected() (Model, tea.Cmd) {
	m.scroll = 0
	m.blocks.revealed = nil
	// The Runs view is of one channel.
	m.runs = runsView{channel: m.current(), filter: m.runs.filter}
	// A target belongs to the channel it was chosen in.
	m.target = nil
	m.pendingNet = ""
	m.mod.pending = nil
	m.setStatus(modeChannels, "loading…")
	commands := []tea.Cmd{m.loadNets(false, ""), m.loadMembers(), m.beginVoice(), m.beginEvents(), m.markReading()}
	// A pending retry timer will start the subscription itself.
	switch {
	case m.subscribed[m.current()] || m.retryPending[m.current()]:
		commands = append(commands, m.loadCurrent())
	case m.loaded[m.current()]:
		// Held from an earlier visit: follow from the last id held while the
		// page is brought up to date.
		m.subscribed[m.current()] = true
		commands = append(commands, m.loadCurrent(), m.startSubscription(m.current()))
	default:
		m.subscribed[m.current()] = true
		commands = append(commands, m.loadAndFollow())
	}
	return m, tea.Batch(commands...)
}

// defaultChannel is the channel a person lands in when the server's list
// holds it, wherever it sorts (issue #557).
const defaultChannel = "general"

// defaultSelection is the index of the channel to open first from a loaded
// list: #general when the list holds it, otherwise the first channel.
func defaultSelection(names []string) int {
	if i := slices.Index(names, defaultChannel); i >= 0 {
		return i
	}
	return 0
}

// current returns the selected channel, or "" while there are no channels.
func (m Model) current() string {
	if m.selected < 0 || m.selected >= len(m.channels) {
		return ""
	}
	return m.channels[m.selected]
}

func (m Model) channelArchived(channel string) bool {
	_, ok := m.archivedAt[channel]
	return ok
}

func (m Model) markArchived(channel string) Model {
	if channel == "" {
		return m
	}
	if m.archivedAt == nil {
		m.archivedAt = make(map[string]*time.Time)
	}
	if _, ok := m.archivedAt[channel]; ok {
		return m
	}
	m.archivedAt[channel] = nil
	selected := m.current()
	selectedID := m.channelIDs[selected]
	// Sorted on a copy: earlier models share the old slice.
	m.channels = slices.Clone(m.channels)
	sort.SliceStable(m.channels, func(i, j int) bool {
		return !m.channelArchived(m.channels[i]) && m.channelArchived(m.channels[j])
	})
	for i, name := range m.channels {
		if selectedID > 0 && m.channelIDs[name] == selectedID || selectedID == 0 && name == selected {
			m.selected = i
			break
		}
	}
	return m
}

func (m Model) archiveRefusal(channel string, channelID int64, rev int) (Model, tea.Cmd) {
	if channelID > 0 {
		channel = ""
		for name, id := range m.channelIDs {
			if id == channelID {
				channel = name
				break
			}
		}
	} else if !slices.Contains(m.channels, channel) || !m.subs.liveRev(channel, rev) {
		// Without an id, only the same per-name lifetime may mark the channel.
		channel = ""
	}
	selected := m.current()
	if channel != "" {
		m = m.markArchived(channel)
		if channel == selected {
			if m.mode == modeRun {
				m.rd.status, m.rd.refusal = archivedChannelNotice, archivedChannelNotice
			} else {
				m.setStatus(modeChannels, archivedChannelNotice)
			}
		}
	}
	return m, m.refreshChannels()
}

func (m Model) refuseArchivedWrite() (Model, bool) {
	if !m.channelArchived(m.current()) {
		return m, false
	}
	if m.mode == modeRun {
		m.rd.status, m.rd.refusal = archivedChannelNotice, archivedChannelNotice
	} else {
		m.setStatus(modeChannels, archivedChannelNotice)
	}
	return m, true
}

func (m Model) runWriteKey(msg tea.KeyMsg) bool {
	key := msg.String()
	switch m.rd.input {
	case inputMessage:
		return key == "enter"
	case inputCancel:
		return key == "y" || key == "Y"
	default:
		switch key {
		case "m", "x", "p", "r":
			return true
		}
	}
	return false
}

func (m Model) noAuthorStatus(action string) string {
	if m.authenticated {
		if m.whoErr != nil {
			return whoErrText(m.whoErr)
		}
		return "waiting for your identity from the server; cannot " + action + " yet"
	}
	return "set CONCH_AUTHOR to " + action
}

func whoErrText(err error) string {
	if errors.Is(err, cli.ErrUnauthenticated) {
		return err.Error()
	}
	return "whoami: " + err.Error()
}

// reloadWhoAmI reads whoami again after a permissions change.
func (m Model) reloadWhoAmI() tea.Cmd {
	return func() tea.Msg {
		who, err := m.api.WhoAmI(m.ctx)
		return whoAmILoaded{who: who, err: err, refresh: true}
	}
}

// permissionsMoved drops what the caller can no longer use: the directory's
// every-channel view needs manage_channels. The offered keys and hints are
// decided from the permissions each time they are drawn.
func (m Model) permissionsMoved() Model {
	if m.mod.pending != nil && m.mod.pending.op != removeOwnMessage && !m.moderationStanding() {
		m.mod.pending = nil
	}
	if m.dir.all && !m.canManageChannels() {
		m.dir.all, m.dir.rows, m.dir.loaded = false, nil, false
	}
	return m
}

func (m Model) loadWhoAmI() tea.Cmd {
	return func() tea.Msg {
		who, err := m.api.WhoAmI(m.ctx)
		return whoAmILoaded{who: who, err: err}
	}
}

func (m Model) loadChannels() tea.Cmd {
	return func() tea.Msg {
		resp, err := m.api.ListChannels(m.ctx)
		return channelsLoaded{channels: resp.Channels, err: err}
	}
}

// refreshChannels starts one channel-list re-read. Signals that arrive during
// it ask for one more, never a parallel read.
func (m *Model) refreshChannels() tea.Cmd {
	if m.loadingChannels {
		m.channelsAgain = true
		return nil
	}
	m.loadingChannels = true
	return m.reloadChannels()
}

func (m Model) reloadChannels() tea.Cmd {
	return func() tea.Msg {
		resp, err := m.api.ListChannels(m.ctx)
		return channelsLoaded{channels: resp.Channels, err: err, refresh: true}
	}
}

func (m *Model) nextChannelsLoad(again bool, cmd tea.Cmd) tea.Cmd {
	if !again {
		return cmd
	}
	return tea.Batch(cmd, m.refreshChannels())
}

func (m Model) channelsLoadDone(msg channelsLoaded) (tea.Model, tea.Cmd) {
	if !m.loadingChannels {
		return m, nil
	}
	m.loadingChannels = false
	again := m.channelsAgain
	m.channelsAgain = false
	channels := make([]schema.ChannelV0, 0, len(msg.channels))
	for _, channel := range msg.channels {
		if name := strings.TrimSpace(channel.Name); name != "" {
			channel.Name = name
			channels = append(channels, channel)
		}
	}
	sort.SliceStable(channels, func(i, j int) bool {
		return channels[i].ArchivedAt == nil && channels[j].ArchivedAt != nil
	})
	names := make([]string, 0, len(channels))
	ids := make([]int64, 0, len(channels))
	nextArchived := make(map[string]*time.Time)
	nextTopics := make(map[string]string, len(channels))
	for _, channel := range channels {
		names = append(names, channel.Name)
		ids = append(ids, channel.ID)
		nextTopics[channel.Name] = channel.Topic
		if channel.ArchivedAt != nil {
			nextArchived[channel.Name] = channel.ArchivedAt
		}
	}
	if msg.err != nil {
		notice := "cannot read the channel list"
		if errors.Is(msg.err, cli.ErrUnauthenticated) {
			notice = msg.err.Error()
		}
		if msg.refresh {
			m.setStatus(modeChannels, notice)
			return m, m.nextChannelsLoad(again, nil)
		}
		// No stand-in channel: one that may not exist, on a server that may
		// not be there, only hid why nothing worked (issue #522). The
		// message pane gives the whole error; the status line is too short.
		m.channelsErr = msg.err
		m.notice = notice
		m.setStatus(modeChannels, notice)
		return m, m.nextChannelsLoad(again, nil)
	}

	empty := len(names) == 0
	if empty {
		names = []string{defaultChannel}
		ids = []int64{0}
	}
	nextIDs := make(map[string]int64, len(names))
	for i, name := range names {
		nextIDs[name] = ids[i]
	}
	if !msg.refresh {
		m.channels = names
		m.channelIDs = nextIDs
		m.channelTopics = nextTopics
		m.archivedAt = nextArchived
		m.selected = defaultSelection(names)
		m.notice = ""
		if empty {
			m.notice = "no channels on server"
		}
		m.setStatus(modeChannels, m.notice)
		// The channel on screen may have changed under the user.
		m.target = nil
		m.pendingNet = ""
		m.subscribed[m.current()] = true
		cmd := tea.Batch(m.loadAndFollow(), m.loadNets(false, ""), m.loadMembers(), m.beginVoice(), m.beginEvents())
		return m, m.nextChannelsLoad(again, cmd)
	}

	previous := m.current()
	previousID := m.channelIDs[previous]
	selected := -1
	for i, name := range names {
		if previousID > 0 && ids[i] == previousID || previousID == 0 && name == previous {
			selected = i
			break
		}
	}
	lost := previous != "" && selected < 0
	renamed := selected >= 0 && names[selected] != previous
	// A name that left the list, lost or renamed away, may be taken by another
	// channel: nothing of the old one stays under it, and its socket is closed.
	m.forgetMissing(m.channelIDs, nextIDs)
	if previous == "" {
		selected = defaultSelection(names)
	}
	if selected < 0 {
		selected = 0
	}
	m.channels = names
	m.channelIDs = nextIDs
	m.channelTopics = nextTopics
	m.archivedAt = nextArchived
	m.channelsErr = nil
	// The names move with the revision, in one step: a read begun from here
	// on carries both, so it cannot pair the old names with the new revision.
	m.rs.listRev++
	m.rs.names = make(map[int64]string, len(names))
	for i, name := range names {
		if ids[i] != 0 {
			m.rs.names[ids[i]] = name
		}
	}
	m.selected = selected
	if !m.channelArchived(m.current()) {
		if m.channelStatus == archivedChannelNotice {
			m.channelStatus = ""
		}
		if m.rd.status == archivedChannelNotice {
			m.rd.status, m.rd.refusal = "", ""
		}
	}
	m.notice = ""
	if empty {
		m.notice = "no channels on server"
	}
	var cmd tea.Cmd
	if lost || renamed || previous == "" {
		status := m.channelStatus
		m, cmd = m.openSelected()
		switch {
		case lost:
			m.notice = sanitize(fmt.Sprintf("#%s is no longer available to you.", previous))
			m.setStatus(modeChannels, m.notice)
		case previous == "":
			m.setStatus(modeChannels, m.notice)
		default:
			m.setStatus(modeChannels, status)
		}
	} else if m.notice != "" {
		m.setStatus(modeChannels, m.notice)
	}
	cmd = tea.Batch(cmd, m.loadReadStateFor(msg.channels))
	return m, m.nextChannelsLoad(again, cmd)
}

func (m Model) loadCurrent() tea.Cmd {
	channel := m.current()
	if channel == "" {
		return nil
	}
	ctx, rev := m.subs.life(m.ctx, channel)
	return func() tea.Msg {
		// One request for the newest page, whatever the channel's size; older
		// history is not shown, and the TUI has no scroll-back to fetch it.
		page, err := m.api.ListMessagesV2Page(ctx, channel, cli.MessagesPage{NewestFirst: true}, historyLimit)
		if err != nil {
			return messagesLoaded{channel: channel, rev: rev, err: err}
		}
		// The server sends newest first; the model holds ascending.
		messages := slices.Clone(page.Messages)
		slices.Reverse(messages)
		return messagesLoaded{channel: channel, rev: rev, messages: messages}
	}
}

// loadAndFollow loads the selected channel's history over REST and, once the
// page is in, opens the live subscription from the last id on it: the page and
// the socket meet with no gap and no replay of what the page holds.
func (m Model) loadAndFollow() tea.Cmd {
	channel := m.current()
	load := m.loadCurrent()
	if load == nil {
		return nil
	}
	ctx, gen := m.subs.open(m.ctx, channel)
	return func() tea.Msg {
		loaded := load().(messagesLoaded)
		loaded.following = true
		if loaded.err == nil {
			var after int64
			for _, message := range loaded.messages {
				if message.ID > after {
					after = message.ID
				}
			}
			m.follow(ctx, gen, channel, after)
		}
		return loaded
	}
}

// lastID is where a dropped subscription of channel resumes: the highest id
// the server streamed for it (streamed), 0 for none.
func (m Model) lastID(channel string) int64 {
	return m.streamed[channel]
}

// markStreamed raises channel's stream mark to the highest id in messages.
func (m *Model) markStreamed(channel string, messages ...schema.MessageV2) {
	for _, message := range messages {
		if message.ID > m.streamed[channel] {
			m.streamed[channel] = message.ID
		}
	}
}

// startSubscription follows channel from the last message held. A socket that
// dropped is opened the same way, so it asks for exactly what it missed.
func (m Model) startSubscription(channel string) tea.Cmd {
	if channel == "" {
		return nil
	}
	after := m.lastID(channel)
	ctx, gen := m.subs.open(m.ctx, channel)
	return func() tea.Msg {
		m.follow(ctx, gen, channel, after)
		return nil
	}
}

// follow opens channel's message socket after the message with id after, in a
// goroutine that reports every message, and its end, as events.
func (m Model) follow(ctx context.Context, gen int, channel string, after int64) {
	go func() {
		started := time.Now()
		opened := func() {
			select {
			case m.events <- subscriptionOpened{channel: channel, gen: gen}:
			case <-ctx.Done():
			}
		}
		err := m.api.SubscribeV2After(ctx, channel, after, opened, func(message schema.MessageV2) error {
			select {
			case m.events <- messageReceived{channel: channel, gen: gen, message: message}:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		select {
		case m.events <- subscriptionEnded{channel: channel, gen: gen, err: err, lived: time.Since(started)}:
		case <-ctx.Done():
		}
	}()
}

// channelGone reports whether err says the person is no longer in the channel
// the socket was opened for, or that it does not exist: a close for loss of
// membership, or the refusal a later attempt meets.
func channelGone(err error) bool {
	return err != nil && (websocket.CloseStatus(err) == websocket.StatusPolicyViolation ||
		cli.IsServerCode(err, errChannelNotFound))
}

// errChannelNotFound is the server's refusal for a channel the caller is not in
// as for one that does not exist.
const errChannelNotFound = "channel_not_found"

func (m Model) waitEvent() tea.Cmd {
	return func() tea.Msg {
		select {
		case msg := <-m.events:
			return msg
		case <-m.ctx.Done():
			return tea.Quit()
		}
	}
}

// send posts body to channel with the given audience, once. There is no retry
// and no fallback: whatever the server answers is reported as is.
func (m Model) send(channel, raw, body string, audience *schema.Audience, whisper bool) tea.Cmd {
	author := m.authorID
	channelID := m.channelIDs[channel]
	_, rev := m.subs.life(m.ctx, channel)
	return func() tea.Msg {
		posted, err := m.api.PostMessageV2(m.ctx, channel, author, body, audience)
		return messageSent{channel: channel, channelID: channelID, rev: rev, raw: raw, whisper: whisper, message: posted, err: err}
	}
}

func (m Model) openInbox() (Model, tea.Cmd) {
	m.mode = modeInbox
	if m.keptApproval != nil {
		m.keptApproval, m.selApproval = nil, 0
	}
	m.inboxCtx, m.inboxCancel = context.WithCancel(m.ctx)
	m.setStatus(modeInbox, "loading approvals…")
	read := m.refreshApprovals()
	return m, tea.Batch(read, m.nextApprovalRefresh())
}

func (m *Model) stopApprovalRefresh() {
	if m.inboxCancel != nil {
		m.inboxCancel()
	}
	m.inboxCtx, m.inboxCancel = nil, nil
	m.inboxReadError = ""
}

func (m Model) nextApprovalRefresh() tea.Cmd {
	return m.after(approvalRefreshInterval, approvalRefreshDue{ctx: m.inboxCtx})
}

func (m *Model) refreshApprovals() tea.Cmd {
	if m.inboxReading {
		return nil
	}
	m.inboxReading = true
	api, ctx := m.api, m.inboxCtx
	return func() tea.Msg {
		requestCtx, cancel := context.WithTimeout(ctx, approvalReadLimit)
		defer cancel()
		resp, err := api.ListApprovals(requestCtx)
		return approvalsLoaded{ctx: ctx, approvals: resp.Approvals, readOnly: resp.ReadOnly, err: err}
	}
}

func (m Model) approvalsLoadDone(msg approvalsLoaded) (Model, tea.Cmd) {
	m.inboxReading = false
	again := m.inboxReadAgain
	m.inboxReadAgain = false
	if msg.ctx != m.inboxCtx || again {
		if m.inboxCtx != nil {
			cmd := m.refreshApprovals()
			return m, cmd
		}
		return m, nil
	}
	if m.mode != modeInbox && m.mode != modeDecision {
		return m, nil
	}
	if msg.err != nil {
		if m.inboxReadError == "" {
			m.inboxReadError = sanitize(msg.err.Error())
			m.setStatus(modeInbox, m.inboxReadError)
		}
		return m, nil
	}
	if m.inboxStatus == "loading approvals…" || m.inboxStatus == m.inboxReadError {
		status := "inbox loaded"
		switch {
		case m.keptApproval != nil:
			status = approvalNoLongerOpen
		case m.mode == modeDecision:
			status = "type reason to decide"
		}
		m.setStatus(modeInbox, status)
	}
	m.inboxReadError = ""

	selected, row := m.selectedApproval(), m.selApproval
	m.approvals = msg.approvals
	m.readOnly = make(map[int64]bool, len(msg.readOnly))
	for _, id := range msg.readOnly {
		m.readOnly[id] = true
	}
	if selected != nil {
		m.selApproval = slices.IndexFunc(m.approvals, func(app schema.ApprovalV1) bool {
			return app.ID == selected.ID
		})
		switch {
		case m.selApproval >= 0:
		case selected.ID == m.decidedID && m.mode == modeInbox:
			// The approval that took its row is next. An open prompt stays with
			// its own approval.
			m.selApproval = max(0, min(row, len(m.approvals)-1))
			m.bodyOffset = 0
		default:
			m.keptApproval = selected
			m.setStatus(modeInbox, approvalNoLongerOpen)
		}
	}
	return m, nil
}

func (m Model) selectedApproval() *schema.ApprovalV1 {
	if m.selApproval < 0 || m.selApproval >= len(m.approvals) {
		return nil
	}
	return &m.approvals[m.selApproval]
}

// shownApproval is the approval whose details are on the screen: the selected
// one, or one kept there after it left the list.
func (m Model) shownApproval() *schema.ApprovalV1 {
	if m.keptApproval != nil {
		return m.keptApproval
	}
	return m.selectedApproval()
}

func (m *Model) selectApproval(row int) {
	if len(m.approvals) == 0 {
		return
	}
	if m.keptApproval != nil {
		m.keptApproval = nil
		m.setStatus(modeInbox, "")
	}
	m.selApproval = min(max(row, 0), len(m.approvals)-1)
	m.bodyOffset = 0
}

func (m Model) castDecision(approvalID int64, optionID string, reason string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, decisionLimit)
		defer cancel()
		_, err := m.api.CastDecision(ctx, approvalID, schema.CastDecisionRequestV1{PrincipalID: m.authorID, OptionID: optionID, Reason: reason})
		return decisionCast{id: approvalID, err: err}
	}
}

func mergeMessages(existing, incoming []schema.MessageV2) []schema.MessageV2 {
	byID := make(map[int64]schema.MessageV2, len(existing)+len(incoming))
	for _, message := range existing {
		byID[message.ID] = message
	}
	for _, message := range incoming {
		if held, ok := byID[message.ID]; ok && held.Removed && !message.Removed {
			continue
		}
		byID[message.ID] = message
	}
	merged := make([]schema.MessageV2, 0, len(byID))
	for _, message := range byID {
		merged = append(merged, message)
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i].ID < merged[j].ID })
	return merged
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// addMessages merges incoming into channel's history. While the pane is
// scrolled up, messages that arrive push the scroll along with them by the
// lines they take, so the lines on screen do not move.
func (m *Model) addMessages(channel string, incoming []schema.MessageV2) {
	incoming = m.mod.withoutRemoved(channel, incoming)
	if channel == m.current() && m.scroll > 0 {
		held := make(map[int64]bool, len(m.messages[channel])+len(incoming))
		for _, message := range m.messages[channel] {
			held[message.ID] = true
		}
		var fresh []schema.MessageV2
		for _, message := range incoming {
			if !held[message.ID] {
				held[message.ID] = true
				fresh = append(fresh, message)
			}
		}
		m.scroll += m.historyHeight(channel, fresh)
	}
	m.messages[channel] = mergeMessages(m.messages[channel], incoming)
}

// The smallest terminal the inbox and decision views are laid out for. On a
// smaller one they show tooSmall instead, and no decision can be cast.
const (
	minApprovalWidth  = 40
	minApprovalHeight = 14
)

// tooSmall fills the terminal, exactly, with a request to enlarge it.
func tooSmall(width, height int) string {
	lines := make([]string, height)
	text := []string{"Terminal too small for approvals.", fmt.Sprintf("Need at least %dx%d.", minApprovalWidth, minApprovalHeight), "tab: channels  esc: quit/cancel"}
	for i := range lines {
		if i < len(text) {
			lines[i] = fitCells(text[i], width)
		}
	}
	return strings.Join(lines, "\n")
}

// inboxLines is the approval list in rows lines of at most cols cells. A list
// longer than that shows the part around the selection, with how many
// approvals are above and below it.
func (m Model) inboxLines(cols, rows int) []string {
	if len(m.approvals) == 0 {
		return []string{statusStyle.Render(fitCells("No pending approvals", cols))}
	}
	start, end, marks := m.inboxWindow(rows)
	lines := make([]string, 0, rows)
	if marks {
		lines = append(lines, moreMark("↑", start, "", cols))
	}
	for i := start; i < end; i++ {
		app := m.approvals[i]
		prefix := "  "
		if i == m.selApproval {
			prefix = activeStyle.Render("› ")
		}
		esc, escWidth := "", 0
		if app.State == schema.ApprovalStateEscalated {
			esc, escWidth = badgeStyle.Render(" [ESC]"), 6
		}
		if m.readOnly[app.ID] {
			esc, escWidth = esc+statusStyle.Render(" [view]"), escWidth+7
		}
		title := fitCells(fmt.Sprintf("%d: %s", app.RequesterID, sanitize(app.Title)), cols-2-escWidth)
		lines = append(lines, prefix+title+esc)
	}
	if marks {
		lines = append(lines, moreMark("↓", len(m.approvals)-end, "", cols))
	}
	return lines
}

// inboxWindow is the part [start, end) of the approvals that inboxLines shows
// in rows lines, and whether it has a mark line above and below it.
func (m Model) inboxWindow(rows int) (start, end int, marks bool) {
	start, end = 0, len(m.approvals)
	if len(m.approvals) > rows {
		marks = true
		start, end = window(len(m.approvals), m.selApproval, rows-2)
	}
	return start, end, marks
}

// approvalAt is the approval on content row of the inbox list, if there is
// one: a mark line or an empty row is not.
func (m Model) approvalAt(row, rows int) (int, bool) {
	start, end, marks := m.inboxWindow(rows)
	if marks {
		row--
	}
	if row < 0 || start+row >= end {
		return 0, false
	}
	return start + row, true
}

// moreMark is the line standing for n items that are not shown, or an empty
// line when there are none.
func moreMark(arrow string, n int, what string, cols int) string {
	if n <= 0 {
		return ""
	}
	return statusStyle.Render(fitCells(fmt.Sprintf("%s %d more%s", arrow, n, what), cols))
}

// window is the part [start, end) of n items, rows long, that shows sel.
func window(n, sel, rows int) (start, end int) {
	if n == 0 {
		return 0, 0
	}
	rows = max(1, min(rows, n))
	if sel >= rows {
		start = min(sel-rows+1, n-rows)
	}
	return start, start + rows
}

// details is the details pane of one approval as it is drawn.
type details struct {
	lines []string
	// bodyRows is how many body lines are shown at once, maxOffset the
	// largest useful bodyOffset (0 when the whole body is shown).
	bodyRows, maxOffset int
	// optionShown is true when, in decision mode, the selected option is one
	// of the lines.
	optionShown bool
	// optionRows maps a line of lines to the option it shows, in decision
	// mode; mark lines are not in it.
	optionRows map[int]int
}

// bodyGutter starts every line of an approval's body. Nothing else in the
// pane starts with it, so a body cannot pass for the title, the requester,
// a mark, or an option, whatever text it contains.
const bodyGutter = "┊ "

// selectedDetails lays out the selected approval for the current terminal.
// View draws it and Update acts on it, so a key can only reach what is on the
// screen. ok is false when nothing is selected or the terminal is too small.
func (m Model) selectedDetails() (details, bool) {
	width, height := m.size()
	app := m.shownApproval()
	if app == nil || width < minApprovalWidth || height < minApprovalHeight {
		return details{}, false
	}
	l := m.layout()
	return m.approvalDetails(*app, l.rightW-2, l.contentH)
}

// approvalDetails lays out app in rows lines of at most cols cells. The
// title, the requester, the deadline and the options are always shown, in the
// same places; the body gets the rows left over. A body that does not fit is
// shown from bodyOffset, followed by a line saying how much is not shown, and
// options that do not fit are shown around the selected one, between lines
// saying how many are above and below. ok is false if even that does not fit.
func (m Model) approvalDetails(app schema.ApprovalV1, cols, rows int) (details, bool) {
	header := []string{activeStyle.Render(fitCells(sanitize(app.Title), cols))}
	requester := fmt.Sprintf("Requester: %d", app.RequesterID)
	deadline := "Deadline: " + m.clockTime(app.Deadline)
	if both := requester + "  " + deadline; cellWidth(both) <= cols {
		header = append(header, both)
	} else {
		header = append(header, fitCells(requester, cols), fitCells(deadline, cols))
	}
	if app.Payload != nil {
		header = append(header, badgeStyle.Render("["+fitCells(sanitize(app.Payload.Schema), cols-2)+"]"))
	}

	if m.keptApproval != nil {
		header = append(header, fitCells("No longer open", cols))
	}
	decision := m.mode == modeDecision && m.keptApproval == nil
	optHead := 0
	if decision {
		optHead = 1
	}
	body := m.wrapped.lines(app.Body, cols-cellWidth(bodyGutter))
	avail := rows - len(header)
	bodyRows, optRows := avail-optHead-len(app.Options), len(app.Options)
	windowed := bodyRows < min(len(body), 2)
	if windowed {
		// Every option cannot be shown with room for the body: the body gets
		// two lines (one and the mark), the options the rest, less two marks.
		bodyRows = min(len(body), 2)
		optRows = avail - bodyRows - optHead - 2
		if optRows < 1 {
			return details{}, false
		}
	}

	d := details{lines: header, bodyRows: bodyRows}
	switch {
	case len(body) <= bodyRows:
		spare := bodyRows - len(body)
		if spare >= 2 && len(body) > 0 {
			d.lines = append(d.lines, "")
		}
		d.lines = append(d.lines, gutter(body)...)
		if spare >= 1 {
			d.lines = append(d.lines, "")
		}
	default:
		shown := bodyRows - 1
		d.bodyRows, d.maxOffset = shown, len(body)-shown
		offset := min(max(m.bodyOffset, 0), d.maxOffset)
		d.lines = append(d.lines, gutter(body[offset:offset+shown])...)
		d.lines = append(d.lines, bodyMark(offset, len(body)-offset-shown, cols))
	}

	if decision {
		d.lines = append(d.lines, activeStyle.Render("Decision Options:"))
	}
	sel := 0
	if decision {
		sel = m.selOption
	}
	start, end := window(len(app.Options), sel, optRows)
	if windowed {
		d.lines = append(d.lines, moreMark("↑", start, " options", cols))
	}
	for i := start; i < end; i++ {
		label := optionText(app.Options[i])
		if decision {
			if d.optionRows == nil {
				d.optionRows = make(map[int]int)
			}
			d.optionRows[len(d.lines)] = i
		}
		switch {
		case !decision:
			d.lines = append(d.lines, "  - "+fitCells(label, cols-4))
		case i == m.selOption:
			d.optionShown = true
			d.lines = append(d.lines, activeStyle.Render("› ")+fitCells(label, cols-2))
		default:
			d.lines = append(d.lines, "  "+fitCells(label, cols-2))
		}
	}
	if windowed {
		d.lines = append(d.lines, moreMark("↓", len(app.Options)-end, " options", cols))
	}
	return d, true
}

// bodyMark says how much of a cut body is above and below what is shown.
func bodyMark(above, below, cols int) string {
	parts := []string{}
	if below > 0 {
		parts = append(parts, fmt.Sprintf("%d more lines", below))
	}
	if above > 0 {
		parts = append(parts, fmt.Sprintf("%d above", above))
	}
	return statusStyle.Render(fitCells("… "+strings.Join(parts, ", ")+" (pgup/pgdn)", cols))
}

// bodyLines is an approval body as lines of at most cols cells: its own line
// breaks are kept, long lines are wrapped, and control characters removed.
// wrappedBody is bodyLines remembered for the last body and width asked for.
type wrappedBody struct {
	body   string
	cols   int
	result []string
	valid  bool
}

// lines is bodyLines(body, cols), laid out again only when either changed. A
// nil cache (a Model not made by NewModel) lays it out every time.
func (w *wrappedBody) lines(body string, cols int) []string {
	if w == nil {
		return bodyLines(body, cols)
	}
	if !w.valid || w.cols != cols || w.body != body {
		*w = wrappedBody{body: body, cols: cols, result: bodyLines(body, cols), valid: true}
	}
	return w.result
}

func bodyLines(body string, cols int) []string {
	body = sanitizeMultiline(body)
	body = strings.TrimRight(body, "\n")
	if body == "" {
		return nil
	}
	var lines []string
	for _, line := range strings.Split(body, "\n") {
		lines = append(lines, wrapCells(line, cols)...)
	}
	return lines
}

// gutter is body lines as drawn, each behind bodyGutter. Only the lines on
// screen are styled: a long body would otherwise cost a render per line.
func gutter(lines []string) []string {
	mark := statusStyle.Render(bodyGutter)
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = mark + line
	}
	return out
}

// scrollBody moves the selected approval's body one page down (or up).
func (m Model) scrollBody(down bool) Model {
	d, ok := m.selectedDetails()
	if !ok || d.maxOffset == 0 {
		return m
	}
	step := max(1, d.bodyRows-1)
	if !down {
		step = -step
	}
	m.bodyOffset = min(max(m.bodyOffset+step, 0), d.maxOffset)
	return m
}

type textCluster struct {
	text  string
	width int
}

// textClusters keeps terminal emoji and combining sequences together. It is
// deliberately local: the terminal already measures whole strings through
// lipgloss, and no additional dependency is needed for these Unicode rules.
func textClusters(s string) []textCluster {
	var clusters []textCluster
	start := 0
	for i, r := range s {
		if i == 0 || !clusterContinues(s[start:i], r) {
			if i > 0 {
				text := s[start:i]
				clusters = append(clusters, textCluster{text: text, width: max(1, lipgloss.Width(text))})
			}
			start = i
		}
	}
	if start < len(s) {
		text := s[start:]
		clusters = append(clusters, textCluster{text: text, width: max(1, lipgloss.Width(text))})
	}
	return clusters
}

func clusterContinues(cluster string, r rune) bool {
	if r == '\u200d' || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) ||
		r == '\ufe0e' || r == '\ufe0f' || r >= 0x1f3fb && r <= 0x1f3ff || r >= 0xe0020 && r <= 0xe007f {
		return true
	}
	if strings.HasSuffix(cluster, "\u200d") {
		return true
	}
	if r >= 0x1f1e6 && r <= 0x1f1ff {
		indicators := 0
		for _, existing := range cluster {
			if existing >= 0x1f1e6 && existing <= 0x1f1ff {
				indicators++
			}
		}
		return indicators%2 == 1
	}
	return false
}

// cellWidth measures whole emoji clusters, so a ZWJ sequence, skin tone or flag
// is neither split nor charged once per code point.
func cellWidth(s string) int {
	n := 0
	for _, cluster := range textClusters(s) {
		n += cluster.width
	}
	return n
}

// fitCells is s in at most width cells, ending in "…" when it was cut.
func fitCells(s string, width int) string {
	if width < 1 {
		return ""
	}
	if cellWidth(s) <= width {
		return s
	}
	var b strings.Builder
	used := 0
	for _, cluster := range textClusters(s) {
		if used+cluster.width > width-1 {
			break
		}
		used += cluster.width
		b.WriteString(cluster.text)
	}
	return b.String() + "…"
}

// wrapCells cuts s into lines of at most width cells; "" is one empty line.
func wrapCells(s string, width int) []string {
	width = max(width, 1)
	if cellWidth(s) <= width {
		return []string{s}
	}
	var lines []string
	var b strings.Builder
	used := 0
	for _, cluster := range textClusters(s) {
		if used+cluster.width > width && used > 0 {
			lines = append(lines, b.String())
			b.Reset()
			used = 0
		}
		used += cluster.width
		b.WriteString(cluster.text)
	}
	return append(lines, b.String())
}

// clip is value in at most width cells, its end cut and marked with "…".
func clip(value string, width int) string { return fitCells(value, width) }

// clipTail is value in at most width cells, its start cut and marked with
// "…": the end of a draft is where the typing is.
func clipTail(value string, width int) string {
	if width < 1 {
		return ""
	}
	if cellWidth(value) <= width {
		return value
	}
	clusters := textClusters(value)
	used, start := 0, len(clusters)
	for start > 0 && used+clusters[start-1].width <= width-1 {
		start--
		used += clusters[start].width
	}
	var b strings.Builder
	b.WriteString("…")
	for _, cluster := range clusters[start:] {
		b.WriteString(cluster.text)
	}
	return b.String()
}

// whisperNotice mirrors the plain CLI's note: a whisper is discretion, not
// secrecy, and users should not mistake it for the latter.
const whisperNotice = "note: whispers are recorded in the audit log"

const slashHint = `commands: /net [name], /w <ids> <text>, /react, /unreact, /reactors, /emoji, /channels, /people, /dm [id], /voice help, /help; start a message with // to send a literal /`

// submit handles enter in the channel pane: a slash command, or a message sent
// to the current target. Every refusal leaves the input as typed and sends
// nothing.
func (m Model) submit() (tea.Model, tea.Cmd) {
	body := strings.TrimSpace(m.input)
	if body == "" {
		return m, nil
	}
	// DMs are available even to people who have joined no channel.
	if name, rest := splitCommand(body); name == "/dm" {
		var id int64
		if rest != "" {
			var err error
			id, err = strconv.ParseInt(rest, 10, 64)
			if err != nil || id <= 0 {
				m.setStatus(modeChannels, "usage: /dm [principal-id]")
				return m, nil
			}
		}
		m.input = ""
		return m.enterDM(id)
	}
	if len(m.channels) == 0 {
		m.setStatus(modeChannels, "no channel selected yet")
		return m, nil
	}
	if m.sending {
		m.setStatus(modeChannels, "still sending the previous message…")
		return m, nil
	}
	if !strings.HasPrefix(body, "/") {
		return m.sendToTarget(cli.ExpandShortcodes(body))
	}
	// "//text" is the escape for a message that really starts with "/".
	if strings.HasPrefix(body, "//") {
		return m.sendToTarget(cli.ExpandShortcodes(body[1:]))
	}
	name, rest := splitCommand(body)
	switch name {
	case "/net":
		return m.netCommand(rest)
	case "/w":
		return m.whisperCommand(rest)
	case "/react", "/unreact", "/reactors":
		if name != "/reactors" {
			if next, refused := m.refuseArchivedWrite(); refused {
				return next, nil
			}
		}
		return m.reactionCommand(strings.TrimPrefix(name, "/"), rest)
	case "/emoji":
		return m.emojiCommand(rest), nil
	case "/remove-own-message":
		return m.moderationCommand("remove-own-message", rest)
	case "/voice-kick", "/member-remove", "/ban", "/unban", "/bans", "/remove-message":
		return m.moderationCommand(strings.TrimPrefix(name, "/"), rest)
	case "/help":
		m.input = ""
		m.help, m.helpTop, m.helpTopic = true, 0, topicKeys
		return m, nil
	case "/voice":
		return m.voiceCommand(rest)
	case "/channels":
		m.input = ""
		return m.enterDirectory()
	case "/people":
		m.input = ""
		return m.enterCommunity()
	default:
		m.setStatus(modeChannels, fmt.Sprintf("unknown command %q; %s", sanitize(name), slashHint))
		return m, nil
	}
}

// splitCommand cuts "/cmd rest" at the first whitespace.
func splitCommand(body string) (name, rest string) {
	i := strings.IndexFunc(body, unicode.IsSpace)
	if i < 0 {
		return body, ""
	}
	return body[:i], strings.TrimSpace(body[i:])
}

// sendToTarget posts text to the net target, or to the whole channel when
// there is none. A target that does not belong to the channel on screen is
// refused rather than sent anywhere else.
func (m Model) sendToTarget(text string) (tea.Model, tea.Cmd) {
	var audience *schema.Audience
	if m.target != nil {
		if m.target.channel != m.current() {
			m.setStatus(modeChannels, "transmit target is not in this channel; send refused (use /net)")
			return m, nil
		}
		audience = &schema.Audience{Kind: schema.AudienceKindNet, NetID: m.target.id}
	}
	return m.post(text, audience, false)
}

// post starts one send. The input is cleared only when the server accepts it.
func (m Model) post(text string, audience *schema.Audience, whisper bool) (tea.Model, tea.Cmd) {
	if next, refused := m.refuseArchivedWrite(); refused {
		return next, nil
	}
	if m.authorID <= 0 {
		m.setStatus(modeChannels, m.noAuthorStatus("send"))
		return m, nil
	}
	m.sending = true
	m.setStatus(modeChannels, "sending…")
	return m, m.send(m.current(), m.input, text, audience, whisper)
}

// whisperCommand handles "/w <ids> <text>". The target is left alone: a
// whisper is one-shot.
func (m Model) whisperCommand(rest string) (tea.Model, tea.Cmd) {
	idList, text := splitCommand(rest)
	if idList == "" || text == "" {
		m.setStatus(modeChannels, "usage: /w <id>[,<id>...] <text>")
		return m, nil
	}
	ids, err := parsePrincipalIDs(idList)
	if err != nil {
		m.setStatus(modeChannels, "/w: "+err.Error())
		return m, nil
	}
	if m.authorID > 0 && len(ids) == 1 && ids[0] == m.authorID {
		m.setStatus(modeChannels, "/w: a whisper needs someone other than you")
		return m, nil
	}
	return m.post(cli.ExpandShortcodes(text), &schema.Audience{Kind: schema.AudienceKindPrincipals, PrincipalIDs: ids}, true)
}

// parsePrincipalIDs reads a comma-separated list of positive, distinct
// principal ids. It repeats internal/cli's helper of the same name, which is
// unexported and which this change may not touch.
func parsePrincipalIDs(list string) ([]int64, error) {
	var ids []int64
	seen := make(map[int64]bool)
	for _, field := range strings.Split(list, ",") {
		field = strings.TrimSpace(field)
		id, err := strconv.ParseInt(field, 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("%q is not a positive principal id", sanitize(field))
		}
		if seen[id] {
			return nil, fmt.Errorf("principal id %d is listed twice", id)
		}
		seen[id] = true
		ids = append(ids, id)
	}
	audience := schema.Audience{Kind: schema.AudienceKindPrincipals, PrincipalIDs: ids}
	if err := audience.Validate(); err != nil {
		return nil, err
	}
	return ids, nil
}

// netCommand handles "/net" (back to the channel) and "/net <name>".
func (m Model) netCommand(rest string) (tea.Model, tea.Cmd) {
	args := strings.Fields(rest)
	switch len(args) {
	case 0:
		m.target = nil
		m.pendingNet = ""
		m.input = ""
		m.setStatus(modeChannels, "transmitting to the whole channel")
		return m, nil
	case 1:
	default:
		m.setStatus(modeChannels, "usage: /net [name]")
		return m, nil
	}
	name := args[0]
	if err := schema.ValidateNetName(name); err != nil {
		m.setStatus(modeChannels, "/net: "+err.Error())
		return m, nil
	}
	if n, ok := findNet(m.nets[m.current()], name); ok {
		m.pendingNet = ""
		return m.useNet(n), nil
	}
	// Not in the roster we have: it may have been created since, so ask once
	// before calling it unknown.
	m.pendingNet = name
	m.setStatus(modeChannels, "looking up net "+name+"…")
	return m, m.loadNets(true, name)
}

func findNet(nets []schema.NetV1, name string) (schema.NetV1, bool) {
	for _, n := range nets {
		if n.Name == name {
			return n, true
		}
	}
	return schema.NetV1{}, false
}

// useNet makes n the target unless the caller only monitors it. A caller the
// roster does not list at all is let through: the server decides, and its
// refusal is shown on send.
func (m Model) useNet(n schema.NetV1) Model {
	for _, member := range n.Members {
		if member.PrincipalID == m.authorID && member.Role == schema.NetRoleMonitor {
			m.setStatus(modeChannels, fmt.Sprintf("you only monitor net %s; you cannot transmit to it", n.Name))
			return m
		}
	}
	m.target = &netTarget{channel: m.current(), id: n.ID, name: n.Name}
	if f := strings.Fields(m.input); len(f) == 2 && f[0] == "/net" && f[1] == n.Name {
		m.input = ""
	}
	m.setStatus(modeChannels, "transmitting to net "+n.Name)
	return m
}

func (m Model) loadNets(resolve bool, want string) tea.Cmd {
	channel := m.current()
	if channel == "" {
		return nil
	}
	return func() tea.Msg {
		resp, err := m.api.ListNets(m.ctx, channel)
		return netsLoaded{channel: channel, nets: resp.Nets, err: err, resolve: resolve, want: want}
	}
}

// loadMembers asks for the selected channel's member list. It is its own
// command, so a slow or refused list never holds up messages; its failure is
// dropped in Update.
func (m Model) loadMembers() tea.Cmd {
	channel := m.current()
	if channel == "" {
		return nil
	}
	revision := m.memberRevision[channel]
	return func() tea.Msg {
		resp, err := m.api.ListChannelMembers(m.ctx, channel)
		return membersLoaded{channel: channel, revision: revision, members: resp.Members, err: err}
	}
}

// netsLoaded records the roster and, for a "/net <name>" that had to wait for
// it, finishes the command. A plain refresh that fails is silent: the roster
// only names badges and resolves /net, and /net reports its own failures.
func (m Model) netsLoaded(msg netsLoaded) (tea.Model, tea.Cmd) {
	if msg.err == nil {
		m.nets[msg.channel] = msg.nets
	}
	// A lookup the user has since overridden changes nothing but the roster.
	if !msg.resolve || msg.channel != m.current() || msg.want != m.pendingNet {
		return m, nil
	}
	m.pendingNet = ""
	if msg.err != nil {
		m.setStatus(modeChannels, "/net: "+sanitize(msg.err.Error()))
		return m, nil
	}
	if n, ok := findNet(msg.nets, msg.want); ok {
		return m.useNet(n), nil
	}
	m.setStatus(modeChannels, fmt.Sprintf("no net %q in channel %s", msg.want, sanitize(msg.channel)))
	return m, nil
}

// optionText is a decision option as the TUI shows it: its kind in the
// client's own words, then the requester's label (#2729). The server records
// the outcome from the kind, and nothing ties a label to it, so a label alone
// could say "Deny" on an option that approves. A label that is blank once
// invisible characters are dropped is left out, so the kind always shows.
func optionText(o schema.Option) string {
	kind := "Other"
	switch o.Kind {
	case schema.OptionKindApprove:
		kind = "Approve"
	case schema.OptionKindReject:
		kind = "Reject"
	}
	label := strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, sanitize(o.Label)))
	if strings.IndexFunc(label, func(r rune) bool { return !unicode.Is(unicode.Mn, r) && !unicode.IsSpace(r) }) < 0 {
		return kind
	}
	return kind + ": " + label
}

// sanitize makes server- or author-supplied text safe to put on one terminal
// line: line breaks become a visible mark, tabs a space, and every other
// control character (ESC included, so no escape sequence survives) or bidi
// control is dropped. Dropping Bidi_Control characters deliberately strips
// all direction marks (including LRM, RLM) for safety against display spoofing.
func sanitize(text string) string {
	text = strings.NewReplacer("\r\n", " ↵ ", "\n", " ↵ ", "\r", " ↵ ", "\u2028", " ↵ ", "\u2029", " ↵ ", "\t", " ").Replace(text)
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, text)
}

// sanitizeMultiline strips control characters and bidi controls from
// multiline text while preserving newlines. Tabs are mapped to a space,
// and lone carriage returns as well as U+2028 and U+2029 are normalized to newlines.
func sanitizeMultiline(text string) string {
	text = strings.NewReplacer(
		"\r\n", "\n",
		"\r", "\n",
		"\u2028", "\n",
		"\u2029", "\n",
		"\t", " ",
	).Replace(text)
	return strings.Map(func(r rune) rune {
		if r == '\n' {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, text)
}

// netNames maps net ids of channel to names, from the roster.
func (m Model) netNames(channel string) map[int64]string {
	names := make(map[int64]string, len(m.nets[channel]))
	for _, n := range m.nets[channel] {
		names[n.ID] = n.Name
	}
	return names
}

// scopeText is the inside of a message's scope badge, "" for a channel-wide
// message. A net shows its name (or its id when the roster lacks it); a
// whisper lists the participants other than the viewer. An audience kind this
// client does not know is still shown as scoped, never as channel-wide.
func (m Model) scopeText(channel string, a *schema.Audience) string {
	if a == nil {
		return ""
	}
	switch a.Kind {
	case schema.AudienceKindNet:
		if name, ok := m.netNames(channel)[a.NetID]; ok {
			return "net:" + sanitize(name)
		}
		return "net:" + strconv.FormatInt(a.NetID, 10)
	case schema.AudienceKindPrincipals:
		others := make([]string, 0, len(a.PrincipalIDs))
		for _, id := range a.PrincipalIDs {
			if m.authorID <= 0 || id != m.authorID {
				others = append(others, strconv.FormatInt(id, 10))
			}
		}
		if len(others) == 0 { // only the viewer: show the whole list rather than nothing
			for _, id := range a.PrincipalIDs {
				others = append(others, strconv.FormatInt(id, 10))
			}
		}
		return "whisper:" + strings.Join(others, ",")
	default:
		// Never empty: an empty badge would show a scoped message as open.
		if kind := sanitize(string(a.Kind)); strings.TrimSpace(kind) != "" {
			return kind
		}
		return "scoped"
	}
}

// messageLine renders one message on exactly one line of at most width-2
// cells (the pane's border), the body cut to fit:
//
//	[scope] HH:MM name [agent] [payload]: body
//
// It is the first line of messageBlock for a message whose body fits on it.
// A message body or an author name must not be able to pass for a scope badge,
// the agent badge or the payload badge. That is guaranteed three ways, none of
// which depends on colour (a pipe, NO_COLOR or a monochrome terminal show no
// styling):
//  1. Position: the scope badge is the first thing on the line, before the
//     time and the author. Every other line starts with the time or the author,
//     and the body is always rendered after the author, never at column 0.
//     messageBlock starts every further line of a body with spaces and
//     contMark, so none of them starts where a message does either.
//  2. One line: sanitize removes line breaks and every control character, so
//     neither can start a second line (or an escape sequence) of its own.
//  3. Escape: a body or a name that starts with "[" is shown with a leading
//     backslash, and a name has any later "[" escaped too, so neither reads as
//     a badge, least of all as the "[agent]" badge that follows a name.
func (m Model) messageLine(channel string, message schema.MessageV2, width int) string {
	h := m.head(channel, message, width)
	if !h.fits {
		// Not even the head fits (a very narrow pane): as much of it as does,
		// and no body, so the line is still one row.
		return h.short
	}
	return h.styled + fitCells(escapeBadge(sanitize(message.Body)), width-2-h.cells)
}

func nonEmpty(parts ...string) []string {
	out := parts[:0:0]
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// narrowWidth is the terminal width below which messages carry no time.
const narrowWidth = 60

// messageTime is the time a message is shown with, in the model's time zone:
// "HH:MM" for today and "MM-DD HH:MM" for another day. It is "" for a message
// without a time, and on a terminal narrower than narrowWidth, where the time
// goes before the name does.
func (m Model) messageTime(message schema.MessageV2) string {
	if width, _ := m.size(); width < narrowWidth || message.CreatedAt.IsZero() {
		return ""
	}
	return m.clockTime(message.CreatedAt)
}

// authorName is how an author is shown: the name the member list gives, and
// whether it is an agent. An author the list does not have (they left, or it
// failed to load) is "#<id>".
func (m Model) authorName(channel string, id int64) (name string, agent bool) {
	if member, ok := m.members[channel][id]; ok {
		name = safeName(member.Name)
		agent = member.Kind == schema.PrincipalAgent
		// A live guest is shown by its visit's attribution, from the flag
		// the server keeps, never from the name's text (ADR-009 §4.1).
		if g := member.Guest; g != nil && g.Validate() == nil {
			name = safeName(schema.GuestDisplayName(g.Label, g.Handle))
		}
	}
	if _, listed := m.members[channel][id]; !listed {
		if a, ok := m.departed[channel][id]; ok {
			name = safeName(a.Name)
			agent = a.Kind == schema.PrincipalAgent
		}
	}
	if name == "" {
		return "#" + strconv.FormatInt(id, 10), false
	}
	return name, agent
}

// messageAuthor is how a message's author is shown. A message posted during
// a guest visit carries the attribution it was posted under, which never
// changes (ADR-009 §4.4): it shows as that guest after the visit ended and
// after the guest made an account, whatever the member list says now. One
// that is not well-formed is not trusted, and the author shows by id.
func (m Model) messageAuthor(channel string, message schema.MessageV2) (name string, agent bool) {
	if g := message.GuestAuthor; g != nil {
		if g.Validate() != nil {
			return "#" + strconv.FormatInt(message.AuthorID, 10), false
		}
		return safeName(schema.GuestDisplayName(g.Label, g.Handle)), false
	}
	return m.authorName(channel, message.AuthorID)
}

// clockTime is a server time as the TUI shows times: in the display zone,
// with the date when it is not today.
func (m Model) clockTime(ts schema.Timestamp) string {
	loc := m.loc
	if loc == nil {
		loc = time.Local
	}
	now := m.now
	if now == nil {
		now = time.Now
	}
	at, today := ts.Time().In(loc), now().In(loc)
	if at.Year() == today.Year() && at.YearDay() == today.YearDay() {
		return at.Format("15:04")
	}
	return at.Format("01-02 15:04")
}

// visitOver reports whether the person's guest visit has passed its hard
// deadline by the TUI's clock. The server has ended it by then; the TUI says
// so rather than go on looking signed in.
func (m Model) visitOver() bool {
	if m.visit == nil {
		return false
	}
	now := m.now
	if now == nil {
		now = time.Now
	}
	return !now().Before(m.visit.ExpiresAt.Time())
}

// safeName makes a principal's name fit to print. Names stored before the
// server's display-name rule existed can hold anything, so it goes through
// sanitize like a body, loses every Unicode format character (Cf: zero-width
// and soft-hyphen characters, tag characters and the like, which would let two
// different names look alike) and has "[" escaped so it cannot pose as a badge.
// ZWJ and ZWNJ are format characters too and go with them: a terminal does not
// shape the scripts that need them, so removing them is the conservative
// choice. A name of nothing but combining marks would draw on the space before
// it, so it counts as empty.
func safeName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, sanitize(name))
	name = strings.TrimSpace(name)
	if strings.IndexFunc(name, func(r rune) bool { return !unicode.Is(unicode.Mn, r) }) < 0 {
		return ""
	}
	return strings.ReplaceAll(name, "[", "\\[")
}

// promptWithin is prompt fitted to max cells. Only the channel name is ever
// shortened: a clipped prompt that lost its "/net" would read as the whole
// channel, which is the one mistake the prompt exists to prevent. On a
// terminal too narrow for even that, the net is what stays.
func (m Model) promptWithin(maxWidth int) string {
	full := m.prompt()
	if m.target == nil || cellWidth(full) <= maxWidth {
		return clip(full, maxWidth)
	}
	suffix := "/" + sanitize(m.target.name) + " >"
	room := maxWidth - cellWidth(suffix)
	if room < 1 {
		room = 1
	}
	return clip(sanitize(m.target.channel), room) + suffix
}

// prompt is the input prompt of the channel pane. It always names where the
// next plain message goes: the channel, or channel/net. The channel name comes
// from the server, so it is sanitized like everything else shown.
func (m Model) prompt() string {
	channel := sanitize(m.current())
	if channel == "" {
		channel = "(no channel)"
	}
	if m.target != nil {
		return sanitize(m.target.channel) + "/" + sanitize(m.target.name) + " >"
	}
	return channel + " >"
}
