package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/njdaniel/conch/internal/fairshare"
	"github.com/njdaniel/conch/internal/server/approvals"
	"github.com/njdaniel/conch/internal/server/avatar"
	"github.com/njdaniel/conch/internal/server/hub"
	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/push"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/internal/webauthn"
	"github.com/njdaniel/conch/pkg/schema"
)

// Config configures a Server. It is populated from conchd's flags/environment.
type Config struct {
	// DataDir is the directory holding the SQLite database. It is provided for
	// operator context and future endpoints/logging; the store itself is opened
	// by the caller.
	DataDir string
	// Listen is the TCP address the HTTP server binds to (e.g. ":8080").
	Listen string
	// Version is the build version, reported by /healthz.
	Version string
	// Broadcaster, when set, receives each message after it has been persisted
	// and delivered to the server's own WebSocket hub — an additional tap for
	// tests and future integrations (e.g. ntfy), not a replacement for the hub.
	Broadcaster Broadcaster
	// MCPBearerTokens maps bearer tokens to agent principal IDs for the MCP endpoint.
	MCPBearerTokens map[string]int64
	// Ntfy configures optional approval and recovery push notifications. When
	// unconfigured, notification hooks are silent and append no audit rows.
	Ntfy approvals.NtfyConfig
	// AuthMode selects REST/WebSocket authentication. Unset means
	// AuthRequired; only an explicit AuthOff opens the server. See auth.go.
	AuthMode AuthMode
	// LiveKit configures optional voice. The zero value means voice is not
	// configured. Building the server contacts nothing; when voice is
	// configured, Serve looks at LiveKit once at start (the presence
	// poller's first sweep) without waiting for the answer.
	LiveKit livekit.Config
	// MaxUploadBytes is the largest file an upload may carry. Zero or less
	// disables uploads (fetching existing files still works). conchd defaults
	// it to DefaultMaxUploadBytes; the zero value here is off.
	MaxUploadBytes int64
	// MaxPendingUploads and MaxPendingUploadBytes cap what one principal may
	// hold in pending uploads: files uploaded, to a channel or a
	// conversation, and not yet sent in a message (issue #2292). Zero or less
	// is no cap on that count; conchd defaults them to
	// DefaultMaxPendingUploads and DefaultMaxPendingUploadBytes.
	MaxPendingUploads     int64
	MaxPendingUploadBytes int64
	// MaxTotalUploadBytes caps all the bytes one principal has uploaded,
	// attached and pending, in channels and conversations together (issue
	// #2323). Zero or less is no total cap; conchd defaults it to
	// DefaultMaxTotalUploadBytes.
	MaxTotalUploadBytes int64
	// PendingUploadTTL is how long a pending upload is kept before the sweep
	// deletes it, row and bytes. Zero or less keeps them for good, which
	// leaves only the cap to bound them; conchd defaults it to
	// DefaultPendingUploadTTL.
	PendingUploadTTL time.Duration
	// AgentUploadsPerHour is how many files an hour each agent may upload,
	// under the grant of issue #1798 (agent_uploads.go). Zero or less means
	// agents upload nothing, whatever their manifests grant. conchd defaults
	// it to DefaultAgentUploadsPerHour; the zero value here is off. People
	// have no upload budget.
	AgentUploadsPerHour int
	// WebDir, when set, is a built web client served at /app/ (see
	// static.go). It wins over WebFS. With neither, no /app/ routes exist.
	WebDir string
	// WebFS, when set and WebDir is not, is the web client embedded in the
	// binary (internal/web), rooted at the directory holding index.html.
	WebFS fs.FS
	// AllowedOrigins are extra origins the WebSocket upgrade accepts besides
	// the server's own, so a dev server on another port can connect. Empty
	// keeps the same-origin check. See ParseAllowedOrigins.
	AllowedOrigins []string
	// SessionStale and SessionOffline are how long a session may go without
	// a heartbeat before it shows as stale and then as offline (issue #265).
	// Zero means DefaultSessionStale and DefaultSessionOffline. Serve refuses
	// to start unless stale is shorter than offline.
	SessionStale   time.Duration
	SessionOffline time.Duration
	// TrustedProxies are the reverse proxies whose X-Forwarded-For conchd
	// believes, for the invite routes' per-address rate limits (see
	// clientaddr.go). Empty, the header is never read and the client is the
	// connection's peer.
	TrustedProxies []netip.Prefix
	// InviteAllowance is the host's ceiling on the member link allowance
	// (--invite-allowance; Permissions V2 B6, limits.go): how many open
	// member links one maker without manage_members may hold, which an
	// owner can lower. Unset means store.DefaultPersonalInviteAllowance; a
	// set 0 means none allowed, never the default.
	InviteAllowance store.Bound
	// ChannelsPerMember is the host's ceiling on the lifetime channel cap
	// (--channels-per-member; issue #3157, limits.go): how many channels
	// one member without manage_channels may create on this server. Unset,
	// the default, the host does not bound it; a set 0 means none allowed.
	ChannelsPerMember store.Bound
	// The host's ceilings on the temporary-room limits (issue #3233,
	// limits.go), which an owner can lower: how many rooms one person owns
	// at once and makes in an hour, how many are live at once, and the
	// largest capacity of one. Unset means the compiled bound
	// (schema.DefaultTemporaryRooms... and its three siblings); a set 0
	// means none allowed. They change nothing while the feature is off.
	TemporaryRoomsOwnedPerPerson  store.Bound
	TemporaryRoomCreationsPerHour store.Bound
	TemporaryRoomsAtOnce          store.Bound
	TemporaryRoomMaxCapacity      store.Bound
	// MetricsListen, when set, is the address of a second listener that
	// serves Prometheus metrics at /metrics and nothing else (issue #562,
	// metrics.go). Empty, the default, means no such listener. /metrics is
	// never served on Listen.
	MetricsListen string
	// MetricsAllowRemote lets MetricsListen be an address that is not
	// loopback. Without it such an address stops the server at start.
	MetricsAllowRemote bool
	// TestRelaxInviteLimits raises the per-address rate limits of the invite and
	// sign-in-link routes, and the per-principal limit on making invites and
	// sign-in links (invite_limits.go), so that a browser suite, which redeems
	// everything from one address and makes nearly everything as one operator,
	// does not share one budget across its specs (issues #609, #1161). It is for test servers only: Listen refuses it
	// unless every address the server binds is loopback and no trusted proxy
	// is set, and logs a warning when it is on. Off, the default, the limits are the production ones.
	TestRelaxInviteLimits bool
	// ServerName is the label the front door shows (GET /v1/join) and a name
	// no guest label (issue #710) and no permanent principal (issue #760)
	// may take. Empty means DefaultServerName.
	// conchd checks it with ValidateServerName.
	ServerName string
	// TOTPKey is the host key operators' TOTP secrets are sealed under
	// (issue #709, totp.go): kept outside the database and its backups,
	// and backed up on its own. Nil, operators cannot enrol a second factor
	// or sign in with a password, and every TOTP check fails closed;
	// everything else works. conchd reads it from CONCHD_TOTP_KEY only.
	TOTPKey *TOTPKey
	// Mode is the server's mode (ADR-011, issue #866). Empty or
	// store.ModeNormal is normal; store.ModeTemporary makes /healthz and
	// whoami say the server is temporary, and allows password-only
	// operators. conchd reads it from CONCHD_MODE only.
	Mode store.Mode
	// OperatorTOTP is whether an operator needs an authenticator to sign in
	// to the browser (ADR-012, issue #875). store.OperatorTOTPOptional
	// allows password-only operators on any server; empty or required
	// allows them only in temporary mode. conchd reads it from
	// CONCHD_OPERATOR_TOTP only. conchd records what the two settings allow
	// with store.StartMode before New, and the store's own checks read what
	// was recorded, so a Config that allows password-only over a store that
	// does not still asks for the code.
	OperatorTOTP store.OperatorTOTP
	// Passkeys is the relying party passkeys run as (ADR-025, issue #3084):
	// the zero value is passkeys off, and every passkey route answers 503
	// passkeys_unavailable. conchd makes it with ParsePasskeySettings and
	// records it with store.StartPasskeys before New.
	Passkeys PasskeySettings
	// DisableOperatorKeepSignIn turns off the ADR-012 desktop opt-in.
	// conchd also records the policy in the store before serving traffic.
	DisableOperatorKeepSignIn bool
	// Push configures phone push (issue #1714). The zero value is push off:
	// the routes answer as the design says and nothing is sent. conchd loads
	// the VAPID key and records it with the store before New (see
	// cmd/conchd), so a key that changed has already ended the registrations
	// made under the old one.
	Push PushConfig
	// Translation configures the optional chat-translation provider (issue
	// #2836, ADR-021). The zero value is no provider: every translation
	// route answers 404 translation_unavailable and nothing runs. Serve
	// records the provider before it binds; a provider that is not the one
	// recorded deletes the old one's consents and cache rows (translation.go).
	Translation TranslationConfig
	// Host is the services this Server shares with the other Servers of its
	// process (host.go), when a cell host runs several. Nil, as conchd's
	// single mode leaves it, means the Server builds every one for itself.
	Host *HostServices
	// ShareKey is this Server's key in the host's fair-share budgets, for
	// its cell-local work (design 10-p2-cells.md §10.5, issue #3284): the
	// cell host sets fairshare.Community(the cell's id). It is per Server
	// because Host is one pointer every cell shares. Serve and Run refuse a
	// Host without a key; with Host nil it is unused.
	ShareKey fairshare.ShareKey
}

// temporary reports whether the server runs in temporary mode. It decides
// the banner (server_mode on /healthz and whoami) and nothing else.
func (c Config) temporary() bool { return c.Mode == store.ModeTemporary }

// passwordOnlyAllowed reports whether an operator with no authenticator
// signs in, re-authenticates, changes their password and completes setup
// with a password alone (ADR-011 item 2.1, ADR-012 item 2): the server is
// temporary or its operator TOTP is optional.
func (c Config) passwordOnlyAllowed() bool {
	return store.PasswordOnlyAllowed(c.Mode, c.OperatorTOTP)
}

// Broadcaster is the delivery seam invoked after a message is persisted.
// The server's WebSocket hub implements it; Config.Broadcaster taps it. New
// messages reach it one at a time, in the order of their ids. It must not
// block: the posts after the message wait for it (deliverMessage).
type Broadcaster interface {
	BroadcastMessage(context.Context, schema.MessageV0)
}

type noopBroadcaster struct{}

func (noopBroadcaster) BroadcastMessage(context.Context, schema.MessageV0) {}

// shutdownTimeout bounds how long Serve waits for in-flight requests to drain
// on shutdown before forcing connections closed.
const shutdownTimeout = 10 * time.Second

// Server is conchd's HTTP server wrapped around the store. It owns the HTTP
// listener and mux; the store's lifecycle belongs to the caller.
type Server struct {
	// awaitPolled, when set, is called after each authorized poll of
	// await_decision, before it waits for the next. Tests only (#740): it
	// lets a test withdraw the authorization once the wait is polling, not
	// after a guess at how long that takes. Nil in production, where it does
	// nothing.
	awaitPolled func()
	// stopping is closed when Serve is asked to stop, so that an
	// await_decision answers then, with the last state it read, instead of
	// holding the stop up (issue #3802). Under Run it stays open: a cell host
	// ends its cells' requests itself.
	stopping chan struct{}
	// drain is how long Serve waits for the requests in flight on a stop:
	// shutdownTimeout, and shorter in tests.
	drain       time.Duration
	cfg         Config
	store       *store.Store
	hub         *hub.Hub
	approvals   *approvals.Manager
	broadcaster Broadcaster
	// lk is the LiveKit client; nil when voice is not configured. It is built
	// without contacting LiveKit (design note §2).
	lk *livekit.Client
	// callMedia is an optional test replacement for the private call media client.
	callMedia privateCallMediaService
	// voice is voice presence and enforcement (issue #127). It exists on
	// every server so presence can answer "not configured"; its goroutine
	// runs only when lk is set, started by Serve.
	voice *voicePoller
	// events is the subscribers of the events socket (events_ws.go). Like
	// voice it exists on every server.
	events *eventsHub
	http   *http.Server
	ln     net.Listener
	// metrics is the server's own registry and counts (metrics.go). It is
	// always kept, in memory; only metricsLn, bound when MetricsListen is
	// set, ever serves it.
	metrics *serverMetrics
	// pushSender sends the wakes (push_send.go); nil with Web Push off, and
	// then no goroutine of it ever runs.
	pushSender *push.Sender
	metricsLn  net.Listener
	// routes is the route table (routes.go); mux and routeByPattern are
	// derived from it and nothing else registers routes.
	routes         []route
	routeByPattern map[string]route
	mux            *http.ServeMux
	// credRecheckInterval is how often an authenticated WebSocket re-checks
	// its own credential. Unexported so tests can shorten it before serving.
	credRecheckInterval time.Duration
	// pingInterval and pingTimeout are the socket keepalive's (keepalive.go);
	// zero means the defaults. Unexported so tests can shorten them.
	pingInterval, pingTimeout time.Duration
	// limits counts agents' uses against their manifest rate limits and
	// denials coalesces repeated access_denied rows (issue #80). Both are in
	// memory only. now is their clock and the write probe's; tests replace it
	// before serving.
	limits  agentRateLimiter
	denials denialCoalescer
	now     func() time.Time
	// writeProbe spaces the test writes of /healthz on a full disk.
	writeProbe writeProbe
	// isTemporaryRoom says whether a channel is a temporary room, for the
	// route table's refusals (route_room_policy.go). New sets it to
	// channelIsTemporaryRoom; tests replace it before serving.
	isTemporaryRoom func(store.Channel) bool
	// agentVoice says whether agents are let into voice (agent_voice.go).
	// New sets it from agentVoiceReady and nothing else does; tests of the
	// agent branch set it before serving.
	agentVoice bool
	// makesRooms is temporaryRoomCreationReady (temporary_rooms.go), which
	// refuses every new temporary room while it is false. Unexported and set
	// by New alone, so that tests of the creation, and nothing else, turn it
	// on.
	makesRooms bool
	// bots is the server-wide bot gate generation (bot_profiles.go,
	// server-chatbots.md §2.2(3)): every bot profile write runs inside it.
	bots botGate
	// sessionSweepInterval is how often the session sweeper runs. Unexported
	// so tests can shorten it before serving.
	sessionSweepInterval time.Duration
	// uploadSweepInterval is how often the pending-upload sweep runs; zero
	// means defaultUploadSweepInterval. blobMu keeps that sweep from removing
	// bytes an upload in flight is about to name (upload_quota.go).
	uploadSweepInterval time.Duration
	blobMu              sync.RWMutex
	// roomPurgeInterval is how often closed temporary rooms are purged
	// (temporary_room_close.go); zero means defaultRoomPurgeInterval. Tests
	// set it.
	roomPurgeInterval time.Duration
	// guestSweepInterval is the guest deadline sweeper's fallback poll
	// (guests.go); zero means defaultGuestSweepInterval.
	guestSweepInterval time.Duration
	// keepAliveTicks starts the ticker that refreshes the session an events
	// socket was opened for, and returns its channel and its stop function.
	// Nil means every eventsKeepAliveInterval; tests replace it to drive the
	// ticks by hand.
	keepAliveTicks func() (<-chan time.Time, func())
	// eventsBeforeWrite, when set by a test, runs before every frame an
	// events socket writes: a test blocks in it to be a subscriber that is
	// stuck in a write.
	eventsBeforeWrite func()
	// person is the registry of per-person stream sockets (person_stream.go),
	// kept apart from events: it carries no channel.
	person *personHub
	// dmRenames tells the peers of a renamed person, in the background
	// (dm_sync.go).
	dmRenames *dmRenames
	// translation is the running translation service, nil with no provider
	// (translation.go). Replaced whole on a provider change.
	translation atomic.Pointer[translationService]
	// dmSnapshotSource builds the DM snapshot a person socket opens with.
	dmSnapshotSource dmSnapshotSource
	// dmFrameAccess decides, per DM frame at write time, whether a person
	// socket may be sent it (person_stream.go). Nil denies live DM frames.
	dmFrameAccess dmFrameAccess
	// eventsBeforeEpochWrite, when set by a test, runs before every frame an
	// events socket writes that is held to a read-state epoch (a read state
	// or a notification message), with the encoded frame. A test that must
	// land a revocation between a frame's build and its write picks the frame
	// it means by its schema; eventsBeforeWrite also sees the rosters and the
	// other frames, whose number and order depend on timing.
	eventsBeforeEpochWrite func(frame []byte)
	// reactionBeforeRead, when set by a test, runs in an events socket
	// just before it reads a message's reactions for a reference: a test
	// lands a removal in that window. Nil in conchd.
	reactionBeforeRead func()
	// eventsRosterFloor is the least time between two roster rebuilds for one
	// events socket (defaultEventsRosterFloor). It is measured on the
	// monotonic clock, not now: it paces work, it is not a time anyone reads.
	// Tests set it to zero to see each roster as it is owed.
	eventsRosterFloor time.Duration
	// tickets holds the unspent WebSocket tickets (issue #270), in memory
	// only; its clock is now.
	tickets wsTicketStore
	// sockets counts the open WebSockets per credential (issue #309), in
	// memory only.
	sockets socketCounter
	// renameFile moves a finished upload into place. It is os.Rename; tests
	// replace it to fail the step between the temporary file and the final
	// name.
	renameFile func(oldpath, newpath string) error
	// replayPageSize is how many messages one page of a /v2/ws ?after= replay
	// reads; zero means the default. replayHooks lets a test act at a chosen
	// point of a replay. Both are unexported and set by tests before serving.
	replayPageSize int
	replayHooks    wsReplayHooks
	// botSweepInterval is how often a profiled bot's socket sweeps its
	// channel (bot_ws.go); zero means defaultBotSweepInterval. botHooks lets
	// a test act at chosen points of a bot stream. Both are set by tests
	// before serving.
	botSweepInterval time.Duration
	botHooks         botStreamHooks
	// botGateBodyTimeout is how long the body of a request to a gate input
	// route may take to arrive (readBotGateBody); zero means
	// defaultBotGateBodyTimeout. Tests set it before serving.
	botGateBodyTimeout time.Duration
	// beforeDecide, when a test sets it, runs between the decision handler's
	// own membership and right checks and the deciding transaction, so a test
	// can land a revoke in that gap (issue #453). Nil in conchd.
	beforeDecide func()
	// afterAgentGate, when a test sets it, runs after each read of an
	// agent's manifest for an act (agentManifest) that found the sponsor
	// eligible, before the act's write, so a test can lose the agent's
	// sponsor, or disable the agent, in that gap (issue #3148, the security
	// review's S1). Nil in conchd.
	afterAgentGate func(principalID int64)
	// afterPermissionsCommit, when a test sets it, runs after a write of
	// the permissions document committed and before it is answered, so a
	// test can cancel the request there. Nil in conchd.
	afterPermissionsCommit func()
	// inviteLimits is the invite routes' rate limits (invite_limits.go), in
	// memory only; its clock is now. Tests replace it with setInviteLimits
	// before serving.
	inviteLimits *inviteLimiter
	// Recovery submissions have their own budgets. They share the anonymous
	// hashing pool with sign-in and use the ordinary operator ntfy topic.
	recoveryLimits recoveryRequestLimiter
	recoveryNtfy   *approvals.NtfyNotifier
	// diag is each principal's recent request ids and socket closes, and
	// connLogs thins the connection log (issue #446). Both are in memory
	// only.
	diag     diagRing
	connLogs connLogLimiter
	// reportLimits is the problem-report rate limit (reports.go), in memory
	// only; its clock is now. Tests replace it before serving.
	reportLimits *reportLimiter
	// reactionLimits is the people's reaction write limit (reactions.go), in
	// memory only; its clock is now. Tests replace it with setReactionLimit
	// before serving.
	reactionLimits *reactionLimiter
	// channelWriteLimits bounds a manager's name and topic changes of one
	// channel (channel_write_limit.go), in memory only; its clock is now.
	// Tests replace it with setChannelWriteLimit before serving.
	channelWriteLimits *channelWriteLimiter
	// dmNewLimits bounds how many new conversations one person introduces
	// (dm_limits.go), in memory only; tests replace it with setDMNewLimit.
	dmNewLimits    *dmWriteLimiter
	dmSendLimits   *dmWriteLimiter
	dmUploadLimits *dmWriteLimiter
	dmEditLimits   *dmWriteLimiter
	dmRemoveLimits *dmWriteLimiter
	dmReadLimits   *dmWriteLimiter
	// notificationLimits bounds the notification routes
	// (notification_limits.go), in memory only; its clock is now. Tests
	// replace it with setNotificationLimits before serving.
	notificationLimits *notificationLimiter
	// voicePreferenceLimits bounds the voice preferences routes
	// (voice_preference_limits.go), in memory only; its clock is now. Tests
	// replace it with setVoicePreferenceLimits before serving.
	voicePreferenceLimits *voicePreferenceLimiter
	// voicePreferencesTagKey keys the ETag of a voice preferences document
	// (voicePreferencesTag).
	voicePreferencesTagKey [32]byte
	// agentUploadLimits is each agent's upload budget (agent_uploads.go), in
	// memory only; its clock is now. Tests replace it with
	// setAgentUploadsPerHour before serving.
	agentUploadLimits *agentUploadLimiter
	// whySelfAudits thins who-can-and-why's audit rows for self-asks
	// (permissions_why.go), in memory only; its clock is now. Its zero
	// value is ready.
	whySelfAudits whyAuditThrottle
	// mcpLargeSlots holds one token for each /mcp request over
	// schema.MaxPostRequestBytes being handled (mcp_auth.go); its capacity is
	// how many the server takes at once. Tests replace it before serving.
	mcpLargeSlots chan struct{}
	// avatarSlots holds one token for each avatar upload being decoded
	// (avatars.go, issue #2596); its capacity is how many the server decodes
	// at once. avatarSlotWait is how long an upload waits for one, and
	// renderAvatar is avatar.Render; tests replace them before serving.
	avatarSlots    chan struct{}
	avatarSlotWait time.Duration
	renderAvatar   func(context.Context, avatar.Source) (avatar.Rendition, error)
	// messageEditLimits is the people's message edit limit (message_edit.go),
	// in memory only; its clock is now. Tests replace it with
	// setMessageEditLimit before serving.
	messageEditLimits *messageEditLimiter
	// typingLimits holds each credential to one typing signal per draft every
	// few seconds (typing.go, issue #1829).
	typingLimits *typingLimiter
	// typingBeforeRead, when set, runs in a socket's goroutine before it asks
	// whether a typing signal still reaches its reader. Tests only.
	typingBeforeRead func()
	// guestAddrs is which address each guest visit came from, for the
	// per-address cap (join.go), in memory only.
	guestAddrs guestAddressBook
	// permissionAuditViews throttles the permission audit view's read rows
	// (audit_permissions.go), in memory only.
	permissionAuditViews permissionAuditViews
	// converting is the guests with a conversion in flight (conversion.go):
	// one at a time each, so duplicates cost no hashing.
	converting principalSet
	// passwords is password hashing and its two bounded pools (password.go);
	// logins is the sign-in limits (login.go), in memory only, with now as
	// their clock. Tests replace logins with setLoginLimits before serving.
	passwords *passwords
	logins    *loginLimiter
	// setupLimits is the setup-token redemption's per-address limit
	// (operator_auth.go), in memory only, with now as its clock.
	setupLimits *setupLimiter
	// addressMAC keys the HMAC a pending login keeps of its client address
	// (pendingAddressKey): random per process, never stored or logged.
	addressMAC []byte
	// pendingCursorKey signs pending notification cursors and lives in memory.
	pendingCursorKey []byte
	// passkeyCeremonies holds the pending passkey ceremonies, in memory
	// only (internal/webauthn); nil while passkeys are off. passkeyCaps
	// counts them per principal and per address (passkey_settings.go).
	passkeyCeremonies *webauthn.Ceremonies
	passkeyCaps       *passkeyCeremonyCaps
	// beforeLoginIssue, when a test sets it, runs between a sign-in's
	// password verification and the transaction that issues what it earned,
	// so a test can land a disable or a password change in that gap. Nil in
	// conchd.
	beforeLoginIssue func()
	// beforePasswordWrite is the same seam for the password routes
	// (password_recovery.go) and the routes that make an account with one
	// (join.go, conversion.go): it runs after a password was verified or
	// hashed and before the transaction that writes. Nil in conchd.
	beforePasswordWrite func()
	// beforeAuthorityWrite is the same seam for authority routes the route
	// guard lets through: it runs after the guard and before the store's
	// write transaction, so a test can remove the caller's permission or
	// owner mark in that gap (issues #2306 and #2316, G04). Nil in conchd.
	beforeAuthorityWrite func()
	// beforeMessageInsert is the same seam for a channel-wide post: it runs
	// after the channel was resolved and checked and before the insert, so a
	// test can rename the channel in that gap (issue #3736). Nil in conchd.
	beforeMessageInsert func()
	// posted holds the order in which new messages are sent, and
	// beforeDelivery, when set by a test, runs in the poster's own handler
	// between the commit and the sending (message_delivery.go).
	posted         postQueue
	beforeDelivery func(store.Message)
	// gzWorkers is the static-file compression pool (static.go): the host's
	// when Config.Host shares one, otherwise this Server's own.
	gzWorkers chan struct{}
	// lifecycle records which of Serve and Run this Server has started
	// (lifecycleServed, lifecycleRan), so Run after either, and Serve after
	// Run, are refused rather than run over jobs and sockets one already
	// closed. A repeated Serve is not refused: it behaves as it always has.
	lifecycle atomic.Uint32
}

// authorityWriteGap runs beforeAuthorityWrite, when a test set it.
func (s *Server) authorityWriteGap() {
	if s.beforeAuthorityWrite != nil {
		s.beforeAuthorityWrite()
	}
}

// New builds a Server for cfg backed by st. It does not bind a socket; call
// Listen (or Serve, which binds lazily) to start accepting connections.
func New(cfg Config, st *store.Store) *Server {
	broadcaster := cfg.Broadcaster
	if broadcaster == nil {
		broadcaster = noopBroadcaster{}
	}
	// With no ntfy server configured (or an invalid one) there is no notifier
	// at all. The nil *NtfyNotifier must not be handed over as it is: inside
	// the Notifier interface it would not compare equal to nil, the manager
	// would take notifications to be on, and every transition would be
	// recorded as notify_sent although nothing was sent (issue #158).
	var notifier approvals.Notifier
	ntfy, err := approvals.NewNtfyNotifier(cfg.Ntfy)
	if err != nil {
		slog.Error("server: ntfy disabled by invalid configuration", "error", err)
	}
	if ntfy != nil {
		notifier = ntfy
		// Said once, here: with a topic left empty the notifications that
		// use it are never sent, and each is audited as not attempted (issue
		// #170). conchd starts all the same.
		if missing := ntfy.MissingTopics(); len(missing) > 0 {
			slog.Warn("server: an ntfy server is set but a topic is not; the notifications that use it will not be sent",
				"missing", strings.Join(missing, ", "), "not_sent", ntfyNotSent(missing))
		}
	}
	s := &Server{cfg: cfg, store: st, stopping: make(chan struct{}), drain: shutdownTimeout, hub: hub.New(), approvals: approvals.New(st, notifier), broadcaster: broadcaster, credRecheckInterval: defaultCredentialRecheckInterval, sessionSweepInterval: defaultSessionSweepInterval, now: time.Now, renameFile: os.Rename, inviteLimits: newInviteLimiterFor(inviteLimitsFor(cfg), cfg.Host, cfg.ShareKey), reportLimits: newReportLimiter(defaultReportLimit()), reactionLimits: newReactionLimiter(defaultReactionLimit()), channelWriteLimits: newChannelWriteLimiter(defaultChannelWriteLimit()), notificationLimits: newNotificationLimiter(defaultNotificationWriteLimit(), defaultNotificationReadLimit()), voicePreferenceLimits: newVoicePreferenceLimiter(defaultVoicePreferenceWriteLimit(), defaultVoicePreferenceReadLimit()), voicePreferencesTagKey: newVoicePreferencesTagKey(), agentUploadLimits: newAgentUploadLimiter(cfg.AgentUploadsPerHour), mcpLargeSlots: make(chan struct{}, mcpLargeRequestSlots), avatarSlots: make(chan struct{}, avatarDecodeSlots), avatarSlotWait: avatarSlotWait, renderAvatar: avatar.Render,
		dmNewLimits:    newDMWriteLimiter(defaultDMNewLimit()),
		dmSendLimits:   newDMWriteLimiter(inviteLimit{"dm_sends_per_principal", 20, 40 * time.Second}),
		dmUploadLimits: newDMWriteLimiter(inviteLimit{"dm_uploads_per_principal", 20, 40 * time.Second}),
		dmEditLimits:   newDMWriteLimiter(defaultMessageEditLimit()),
		dmRemoveLimits: newDMWriteLimiter(inviteLimit{"dm_removals_per_principal", 10, time.Minute}),
		dmReadLimits:   newDMWriteLimiter(inviteLimit{"dm_read_marks_per_principal", 20, 40 * time.Second}),
		passwords:      newPasswordsFor(cfg.Host, cfg.ShareKey), logins: newLoginLimiter(loginLimitsFor(cfg)), addressMAC: newAddressMACKey(),
		pendingCursorKey: newPendingCursorKey(),
		setupLimits:      newSetupLimiter(cfg), messageEditLimits: newMessageEditLimiter(defaultMessageEditLimit()), typingLimits: newTypingLimiter(),
		gzWorkers: cfg.Host.gzipWorkers(), isTemporaryRoom: channelIsTemporaryRoom, makesRooms: temporaryRoomCreationReady}
	s.agentVoice = agentVoiceReady
	s.recoveryLimits.useHost(cfg.Host, cfg.ShareKey)
	if ntfy != nil && strings.TrimSpace(cfg.Ntfy.ApprovalsTopic) != "" {
		s.recoveryNtfy = ntfy
	}
	s.passkeyCaps = newPasskeyCeremonyCaps()
	if cfg.Passkeys.On() {
		c, err := webauthn.New(webauthn.Config{RPID: cfg.Passkeys.RPID, Origin: cfg.Passkeys.Origin})
		if err != nil {
			// The settings were checked at start; a refusal here leaves
			// passkeys off, and everything else works (ADR-002).
			slog.Error("passkeys: off: the relying party could not be set up", "error", err)
			s.cfg.Passkeys = PasskeySettings{}
		} else {
			s.passkeyCeremonies = c
		}
	}
	// The server's name is a permanent name nobody may take (issue #760):
	// the store refuses it on every write of a name from here on.
	st.SetServerName(s.serverName())
	// The host's ceilings on the limits block (limits.go): from here on
	// every limit is read through its one function in the store.
	st.SetLimitCeilings(s.limitCeilings())
	s.removeStaleUploads()
	s.voice = newVoicePoller(s)
	s.events = newEventsHub()
	s.person = newPersonHub()
	s.dmRenames = newDMRenames(s.publishDMRename)
	st.OnPrivateCallUpdate(s.privateCallCommitted)
	st.OnMessagePosted(s.messagePosted)
	s.dmSnapshotSource = s.dmSnapshot
	s.dmFrameAccess = st.DMFrameAllowed
	s.metrics = newServerMetrics(s)
	s.pushSender = s.newPushSender()
	// Runs that end with their session change without SetRunState, so the
	// store reports them here, after its commit (issue #405).
	st.OnRunsEnded(func(runs []store.EndedRun) {
		for _, r := range runs {
			s.events.notifyRun(r.ChannelID, r.ID)
		}
	})
	// A guest visit can end through many calls (End visit, a sweep, a
	// revoke, a disable); the store reports each after its commit (issue
	// #705), and what follows is the same whichever it was.
	st.OnGuestsEnded(s.guestsEnded)
	// A sponsor's disable, hide or demotion pauses its agents in the same
	// transaction (issue #3148); the store reports them after the commit,
	// and each is dropped as a disabled principal is.
	st.OnAgentsPaused(s.agentsPaused)
	// Decision-time authority (issue #2287): a decision on an approval that
	// gates a catalog action needs that action's permission. The store's
	// admin_actions gate resolves through it (issue #2672).
	st.OnAdminActionPermission(adminActionDecisionPermission)
	// A restore run on a store this server holds moves every principal's
	// authentication generation on (issue #716); what they have open closes
	// as after any other bump.
	st.OnAuthChanged(func(ids []int64) {
		for _, id := range ids {
			s.authChanged(context.Background(), id)
		}
	})
	s.eventsRosterFloor = defaultEventsRosterFloor
	s.routes = append(s.routeTable(), s.webRoutes()...)
	s.routeByPattern = make(map[string]route, len(s.routes))
	s.mux = http.NewServeMux()
	for _, rt := range s.routes {
		// A route with no agent or break-glass decision is a wiring bug
		// (issue #3145): refuse to build a server with it, under any auth
		// mode, rather than serve it with a decision nobody made.
		mustDeclarePolicy(rt)
		s.routeByPattern[rt.pattern] = rt
		s.mux.Handle(rt.pattern, traceRoute(s.guarded(rt)))
	}
	s.logAgentsWithoutManifest(context.Background())
	s.logServerNameHolders(context.Background())
	s.checkTOTPKey(context.Background())
	if s.VoiceConfigured() {
		if s.lk, err = livekit.New(cfg.LiveKit); err != nil {
			// Unreachable: Configured() was just checked. Fail closed anyway:
			// with no client every voice endpoint answers voice_not_configured.
			slog.Error("voice: client not built", "error", err)
		} else {
			slog.Info("voice: configured", "livekit", cfg.LiveKit)
		}
	} else {
		slog.Info("voice: not configured")
	}
	var handler http.Handler = s.mux
	if cfg.authRequired() {
		handler = s.authMiddleware(handler)
	} else {
		slog.Warn("auth: authentication is OFF: every endpoint is open to anyone who can reach this port, and request bodies are trusted for identity; use this for local development only")
	}
	// Outside authentication, so every answer has a request id, a refusal
	// included (issue #446).
	handler = s.requestIDMiddleware(handler)
	// A process configured to require an operator's authenticator marks
	// every request it serves (REST, the sockets, /mcp and the admin door
	// alike, all of which are this handler), so no store check takes the
	// stored flag's word over this process's configuration (issue #3093).
	if !cfg.passwordOnlyAllowed() {
		handler = operatorTOTPRequiredMiddleware(handler)
	}
	// Outermost, so every answer carries a Permissions-Policy: the deny-all
	// one everywhere but the web client's own (ADR-015, design §6.4, N8).
	handler = permissionsPolicyMiddleware(handler)
	s.http = &http.Server{
		Addr:              cfg.Listen,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	// Last: in a host, a scrape of the shared registry can reach this
	// Server's collectors as soon as they are registered.
	s.metrics.publish(s)
	return s
}

// operatorTOTPRequiredMiddleware marks each request's context with
// store.WithOperatorTOTPRequired.
func operatorTOTPRequiredMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(store.WithOperatorTOTPRequired(r.Context())))
	})
}

// VoiceConfigured reports whether LiveKit settings were supplied. Later voice
// endpoints answer voice_not_configured when it is false.
func (s *Server) VoiceConfigured() bool { return s.cfg.LiveKit.Configured() }

// Handler returns the HTTP handler, for use with httptest and future mounts.
func (s *Server) Handler() http.Handler {
	return s.http.Handler
}

// Listen binds the configured address, and the metrics address when one is
// set. It is separated from Serve so tests can bind ":0" and read the assigned
// port via Addr before serving. A metrics address that is refused, or cannot
// be bound, binds nothing.
func (s *Server) Listen() error {
	// A server behind a reverse proxy binds loopback too (Caddy forwards to
	// 127.0.0.1 in the deployment) yet is reachable from anywhere, so trusted
	// proxies rule the relaxed limits out as well (issue #609).
	if s.cfg.TestRelaxInviteLimits && len(s.cfg.TrustedProxies) > 0 {
		return errors.New("server: the test-only relaxed invite limits are on, but trusted proxies are set, so this server is reachable through a proxy; they are for a local test server only")
	}
	if s.ln != nil {
		return nil
	}
	if s.cfg.MetricsListen != "" {
		// Checked before the main bind, so a refused address leaves nothing
		// bound.
		if err := ValidateMetricsListen(s.cfg.MetricsListen, s.cfg.MetricsAllowRemote); err != nil {
			return fmt.Errorf("server: %w", err)
		}
	}
	ln, err := net.Listen("tcp", s.cfg.Listen)
	if err != nil {
		return fmt.Errorf("server: listen %s: %w", s.cfg.Listen, err)
	}
	if s.cfg.TestRelaxInviteLimits {
		if err := checkRelaxedLimitsLoopback("HTTP", ln); err != nil {
			_ = ln.Close()
			return err
		}
	}
	if s.cfg.MetricsListen != "" {
		mln, err := s.listenMetrics()
		if err != nil {
			_ = ln.Close()
			return err
		}
		if s.cfg.TestRelaxInviteLimits {
			if err := checkRelaxedLimitsLoopback("metrics", mln); err != nil {
				_ = mln.Close()
				_ = ln.Close()
				return err
			}
		}
		s.metricsLn = mln
	}
	s.ln = ln
	if s.cfg.TestRelaxInviteLimits {
		slog.Warn("invites: TEST-ONLY relaxed per-address invite and sign-in-link rate limits are ON; the brake on guessing invite codes from one address is off. Never run a real server this way", "addr", ln.Addr().String())
	}
	return nil
}

// inviteLimitsFor is the invite routes' limits cfg asks for.
func inviteLimitsFor(cfg Config) inviteLimits {
	if cfg.TestRelaxInviteLimits {
		return testRelaxedInviteLimits()
	}
	return defaultInviteLimits()
}

// checkRelaxedLimitsLoopback refuses relaxed invite limits on a listener that
// is not loopback, judged by the address it actually bound, so that ":8080",
// "0.0.0.0:0" and a name that resolves elsewhere are all refused. A relaxed
// limit on a reachable server would turn off the only brake on guessing
// invite codes from one address.
func checkRelaxedLimitsLoopback(what string, ln net.Listener) error {
	if tcp, ok := ln.Addr().(*net.TCPAddr); ok && tcp.IP.IsLoopback() {
		return nil
	}
	return fmt.Errorf("server: the test-only relaxed invite limits are on, but the %s listener is bound to %s, which is not loopback; they are for a local test server only", what, ln.Addr())
}

// MetricsAddr reports the metrics listener's bound address, or "" when there
// is none.
func (s *Server) MetricsAddr() string {
	if s.metricsLn == nil {
		return ""
	}
	return s.metricsLn.Addr().String()
}

// Addr reports the bound address, or "" if the server has not been bound yet.
func (s *Server) Addr() string {
	if s.ln == nil {
		return ""
	}
	return s.ln.Addr().String()
}

// The bits of Server.lifecycle.
const (
	lifecycleServed uint32 = 1 << iota
	lifecycleRan
	lifecycleStopping
)

// Serve accepts connections until ctx is cancelled, then gracefully shuts down,
// draining in-flight requests up to shutdownTimeout. Agents waiting in
// await_decision are answered at once. A request that is still not done then,
// such as a stuck upload, loses its connection: that is logged and is no
// error, since the stop was asked for (issue #3802). The store is left open
// for the caller to close.
//
// Serve is Run's jobs with two things of its own around them: the listener
// (Listen) and the metrics listener. Like Run, it rehydrates the approvals
// manager's timers before the jobs start (here, after Listen and before the
// listener accepts) and stops them among their teardown. The order of every
// step is the one Serve has always had.
func (s *Server) Serve(ctx context.Context) error {
	if s.lifecycle.Or(lifecycleServed)&lifecycleRan != 0 {
		return errors.New("server: Serve called on a Server that has already run")
	}
	var stops stopList
	defer stops.run()
	if err := s.prepareJobs(ctx, &stops); err != nil {
		return err
	}
	if err := s.Listen(); err != nil {
		return err
	}
	// Deadline and escalation timers survive restarts by rehydrating from the
	// store before the listener starts accepting traffic.
	if err := s.approvals.Rehydrate(ctx); err != nil {
		return fmt.Errorf("server: rehydrate approvals: %w", err)
	}
	// Stop approval timers on shutdown; open approvals re-arm on next boot.
	s.startJobs(ctx, &stops, jobsOf{approvalsClose: s.approvals.Close, metrics: true})

	serveErr := make(chan error, 1)
	go func() { serveErr <- s.http.Serve(s.ln) }()

	select {
	case err := <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("server: serve: %w", err)
	case <-ctx.Done():
		if s.lifecycle.Or(lifecycleStopping)&lifecycleStopping == 0 {
			close(s.stopping)
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), s.drain)
		defer cancel()
		err := s.http.Shutdown(shutdownCtx)
		if errors.Is(err, context.DeadlineExceeded) {
			slog.Warn("server: requests were still running at the end of the shutdown wait; closing their connections", "waited", s.drain)
			err = s.http.Close()
		}
		if err != nil {
			return fmt.Errorf("server: shutdown: %w", err)
		}
		// Drain the serve goroutine; ErrServerClosed is the expected result.
		if err := <-serveErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("server: serve: %w", err)
		}
		return nil
	}
}

// ErrRehydrate wraps Run's error when the approvals manager could not
// rehydrate its timers from the store: a cell host quarantines that cell with
// its own reason (#3283).
var ErrRehydrate = errors.New("server: rehydrate approvals")

// Run runs every background job Serve runs until ctx ends, then stops them
// all and closes the sockets the handler holds open; it returns only after
// every job it started has stopped. It binds nothing: requests reach the
// Server through Handler, which a cell host mounts (ADR-024 Decision 5).
//
// Run owns the approvals manager as Serve does (#3283): it rehydrates the
// deadline and escalation timers after the jobs are prepared and before
// they start, so before ready (and so before a cell host sends the Server a
// request), and closes the manager among the jobs' teardown, in Serve's own
// order. A manager runs once: a cell started again is a new Server, with a
// new manager that rehydrates from the store; overdue timers fire then
// (decision Q9). A rehydrate failure is returned wrapping ErrRehydrate.
//
// Rehydrate's own work can happen before ready: an overdue deadline it
// re-arms fires at once (the timer is clamped to zero), so its escalation and
// urgent notification may be made while a cell is still loading, and the
// audit-based catch-up posts the notifications a stopped server left undone.
// Serve does the same before its listener accepts. Nothing outside the
// Server can see it: no request reaches it before ready.
//
// Run refuses a configuration that only a listener of its own could honour:
// a metrics address (the host serves metrics, #3287) and the test-only
// relaxed invite limits, which are allowed only on a loopback listener that
// Run cannot check. A Server runs once: Run after Serve or Run is refused.
//
// ready, when not nil, is called once Run is serving, every job started: a
// cell host uses it to move a cell from starting to active (#3281). It is
// never called when the start fails.
func (s *Server) Run(ctx context.Context, ready func()) error {
	if s.cfg.MetricsListen != "" {
		return errors.New("server: Run binds no listener, so it cannot serve the metrics address; serve metrics from the host")
	}
	if s.cfg.TestRelaxInviteLimits {
		return errors.New("server: the test-only relaxed invite limits are on, but Run has no listener to check is loopback; they are for a local test server only")
	}
	if !s.lifecycle.CompareAndSwap(0, lifecycleRan) {
		return errors.New("server: Run called on a Server that has already run")
	}
	var stops stopList
	defer stops.run()
	if err := s.prepareJobs(ctx, &stops); err != nil {
		return err
	}
	// As in Serve: timers are re-armed before anything is served.
	if err := s.approvals.Rehydrate(ctx); err != nil {
		// Nothing is armed when Rehydrate fails, but Close makes sure of it
		// and drops anything catch-up may have queued.
		s.approvals.Close()
		return fmt.Errorf("%w: %w", ErrRehydrate, err)
	}
	s.startJobs(ctx, &stops, jobsOf{approvalsClose: s.approvals.Close})
	if ready != nil {
		ready()
	}
	<-ctx.Done()
	return nil
}

// prepareJobs is what Serve and Run do before anything is bound or started:
// refuse settings that cannot work, start translation when it is configured,
// and reconcile private calls. What it starts it pushes onto stops.
func (s *Server) prepareJobs(ctx context.Context, stops *stopList) error {
	// A cell with no share key would charge its work to no community's
	// share: refused (fail closed) rather than run unshared.
	if s.cfg.Host != nil && s.cfg.ShareKey.IsZero() {
		return errors.New("server: Config.Host is set but Config.ShareKey is not; a cell's work needs its share key")
	}
	// Before anything is bound or started: thresholds that cannot work are a
	// configuration error, not something to discover when sessions misbehave.
	stale, offline := s.sessionThresholds()
	if err := ValidateSessionThresholds(stale, offline); err != nil {
		return fmt.Errorf("server: %w", err)
	}
	// Push settings that cannot work are a configuration error too.
	if err := ValidatePushConfig(s.cfg.Push); err != nil {
		return fmt.Errorf("server: %w", err)
	}
	// Translation settings that cannot work (a hosted provider before T5)
	// stop the server too. With no provider, a start reads whether any
	// cached translations remain and deletes them, and does nothing else.
	if err := ValidateTranslationConfig(s.cfg.Translation); err != nil {
		return fmt.Errorf("server: %w", err)
	}
	if s.cfg.Translation.Configured() {
		if err := s.configureTranslation(ctx, s.cfg.Translation); err != nil {
			return fmt.Errorf("server: translation: %w", err)
		}
		stops.push(s.stopTranslation)
		stops.push(s.startTranslationSweeper(ctx))
	} else if n, err := s.store.ClearTranslationCache(ctx); err != nil {
		// With no provider the sweeper does not run: derived rows of a
		// provider that was removed are deleted here instead of
		// outliving their TTL. Nothing stored means nothing written.
		// Translation is optional, so a failure here is logged and the
		// server starts anyway; the next start tries again.
		slog.Warn("translate: could not delete the translations of a removed provider", "err", err)
	} else if n > 0 {
		slog.Info("translate: no provider configured; deleted the translations of the previous one", "rows", n)
	}
	if err := s.store.RestartPrivateCalls(ctx, s.now()); err != nil {
		return fmt.Errorf("server: reconcile private calls: %w", err)
	}
	return nil
}

// jobsOf is what of Serve's own startJobs runs among the jobs.
type jobsOf struct {
	// approvalsClose stops the approval timers; it runs after the sockets
	// are closed and before the message hub is. Serve and Run both set it.
	approvalsClose func()
	// metrics serves the metrics listener Listen bound, if any.
	metrics bool
}

// startJobs starts the background jobs, pushing onto stops what stops each.
// Every job stops with ctx and its stop waits for it, so none outlives the
// caller once stops has run.
func (s *Server) startJobs(ctx context.Context, stops *stopList, own jobsOf) {
	// WebSocket connections are hijacked, so http.Server.Shutdown neither
	// waits for nor closes them; closing the hub makes every WS handler drop
	// its subscription, close its connection, and return.
	stops.push(s.hub.Close)
	if own.approvalsClose != nil {
		stops.push(own.approvalsClose)
	}
	// Voice presence: the poller runs only when voice is configured, stops
	// with ctx, and is waited for (a pass in flight is cancelled, so this is
	// prompt). Presence sockets are hijacked like message sockets, so they
	// are closed explicitly.
	stops.push(s.voice.closeAll)
	// Events sockets are hijacked too, and are closed the same way.
	stops.push(s.events.closeAll)
	stops.push(s.person.closeAll)
	// Renames still to be told of: dropped, and the read in flight is
	// cancelled and waited for.
	stops.push(s.dmRenames.stop)
	if s.lk != nil {
		stops.push(s.voice.start(ctx))
	}

	// Sessions: the sweeper marks silent sessions stale and then offline. It
	// stops with ctx and is waited for, so no goroutine outlives the caller.
	stops.push(s.startSessionSweeper(ctx))

	// Pending uploads: the sweeper deletes those older than the TTL, with
	// their bytes. It stops with ctx, waited for like the rest.
	stops.push(s.startUploadSweeper(ctx))

	// Closed temporary rooms: the purger deletes the messages and files of
	// those whose retention is over. Waited for like the rest.
	stops.push(s.startRoomPurger(ctx))

	// Guest visits: the sweeper ends each at its deadline (access is refused
	// at the deadline already) and stops with ctx, waited for like the rest.
	stops.push(s.startGuestSweeper(ctx))

	// Private calls: enforce invitation, join and reconnect deadlines.
	stops.push(s.startPrivateCallSweeper(ctx))

	// Metrics, when configured, on their own listener; stopped with the rest.
	if own.metrics {
		stops.push(s.serveMetrics(ctx))
	}

	// Pending logins: spent and expired challenges are deleted (issue #709).
	stops.push(s.startPendingLoginSweeper(ctx))

	// The Web Push sender, when Web Push is on (issue #1715): stopped with
	// the rest, and waited for. Wakes still queued are dropped.
	stops.push(s.startPushSender(ctx))
}

// stopList is the stop functions of what Serve or Run started, in the order
// started. run calls them last first, as the defers they replace did, and
// goes on through the rest if one panics.
type stopList []func()

func (l *stopList) push(stop func()) { *l = append(*l, stop) }

func (l *stopList) run() { runStops(*l) }

func runStops(stops []func()) {
	if len(stops) == 0 {
		return
	}
	defer runStops(stops[:len(stops)-1])
	stops[len(stops)-1]()
}

// writeProbeEvery is the least time between two test writes of /healthz.
const writeProbeEvery = 30 * time.Second

// writeProbe spaces the test writes that /healthz makes while the store has
// no space (issue #3804). mu is held for the length of one.
type writeProbe struct {
	mu   sync.Mutex
	last time.Time
}

// probeFullStore gives a store whose writes need space one chance to show
// that they work again, at most once in writeProbeEvery and never two at once.
// It waits for the answer until ctx ends: a write can stand in line for longer
// than a health check may take, and then the state already known is the answer
// and a later request sees what the write found. A request that finds one
// running doesn't wait at all.
func (s *Server) probeFullStore(ctx context.Context) {
	if !s.writeProbe.mu.TryLock() {
		return
	}
	now := s.now()
	if !s.writeProbe.last.IsZero() && now.Sub(s.writeProbe.last) < writeProbeEvery {
		s.writeProbe.mu.Unlock()
		return
	}
	s.writeProbe.last = now
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer s.writeProbe.mu.Unlock()
		own, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeProbeEvery)
		defer cancel()
		_ = s.store.ProbeWrite(own)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// handleHealth serves GET /healthz: 200 with a schema.Health body when the
// store is reachable and has not refused writes for want of space, 503 with
// status "degraded" otherwise. Voice is reported but never decides either: it
// is optional, and the core works without it (ADR-002).
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	h := schema.Health{
		Status:       schema.HealthOK,
		Version:      s.cfg.Version,
		DB:           schema.HealthOK,
		Voice:        s.voice.health(),
		DownloadPage: true,
		// Passkeys are offered only where an RP ID is set and accounts
		// exist (ADR-025 decision 4).
		Passkeys: s.passkeysOn(),
	}
	// Public on purpose (ADR-011 item 2.3): the sign-in page shows the
	// banner before anyone signs in. Normal mode says nothing.
	if s.cfg.temporary() {
		h.ServerMode = schema.ServerModeTemporary
	}
	// Public on purpose too (issue #3093): a client chooses its sign-in flow
	// before anyone signs in. Where the host requires the authenticator the
	// field is omitted.
	h.OperatorsAsMembers = s.cfg.passwordOnlyAllowed()
	code := http.StatusOK

	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	full := s.store.WritesFull()
	if full {
		probe, stop := context.WithTimeout(ctx, time.Second)
		s.probeFullStore(probe)
		stop()
		full = s.store.WritesFull()
	}
	pingErr := s.store.Ping(ctx)
	if pingErr != nil {
		slog.ErrorContext(ctx, "healthz: store ping failed", "error", pingErr)
	}
	if full || pingErr != nil {
		// The wire body carries only the stable "degraded" marker; the
		// underlying error may embed driver detail or filesystem paths.
		h.Status = schema.HealthDegraded
		h.DB = schema.HealthDegraded
		code = http.StatusServiceUnavailable
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(h)
}

// ntfyNotSent says in words which approval notifications are lost to the
// missing ntfy settings.
func ntfyNotSent(missing []string) string {
	var lost []string
	for _, flag := range missing {
		switch flag {
		case "--ntfy-topic":
			lost = append(lost, "approval created, approval resolved or expired")
		case "--ntfy-urgent-topic":
			lost = append(lost, "approval escalated")
		}
	}
	return strings.Join(lost, "; ")
}
