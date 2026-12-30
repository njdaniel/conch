package server

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/njdaniel/conch/internal/fairshare"
	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/push"
)

// defaultGzipWorkers is how many static-file compressions one Server runs at
// once when its host shares no pool (static.go).
const defaultGzipWorkers = 2

// HostServices is what one process hosting several Servers (cells, ADR-024
// Decision 5; docs/design/multi-community/02-alternatives.md §2.8) shares
// among them. Config.Host nil, conchd's single mode, means each Server
// builds every one of these for itself, exactly as it always has.
//
// ForCell copies this struct by value, so every field must be a reference
// type (a pointer, chan, map or func) shared by all copies, and a value field
// such as a mutex or a counter must sit behind a pointer.
//
// Every field is nil-able, and nil means "this Server builds its own". The
// fields are unexported so that only this package decides a shared budget's
// capacity: a host gets one from NewHostServices and hands the same pointer
// to each Server it builds. Each instance budget and shared service joins
// this struct with the issue that wires it (#3284, #3286, #3287, #3288).
type HostServices struct {
	// gzWorkers bounds the static-file compressions running at once across
	// every Server holding this host (static.go). Its capacity is the bound.
	// A nil one gives each Server a pool of defaultGzipWorkers.
	gzWorkers chan struct{}
	// metrics is the host's one metrics registry set (hostmetrics.go,
	// issue #3287), shared by every ForCell copy. Nil gives each Server a
	// registry of its own, as single mode always has.
	metrics *hostMetrics
	// community is the opaque id of the cell a ForCell copy is for, the
	// value of the community label on every series of that cell's Server.
	// Empty on the host's own services and in single mode: no label.
	community string
	// passwords is the two password-hash pools every cell's sign-in and
	// password work draws on, each under the cell's Config.ShareKey
	// (password.go, issue #3284). Nil gives each Server two of its own.
	passwords *hostHashPools
	// budgets is the host's other fair-share budgets (issues #3286,
	// #3312): the avatar decoder, the large-MCP places, the server-wide
	// redeem limit, the push wake budget, the per-server recovery cap and
	// the setup attempts, each cell charged under its Config.ShareKey, and
	// those two routes' limits per address, which count across the cells
	// (#3420). Nil gives each Server its own, as today.
	budgets *hostBudgets
	// rooms is the host's one LiveKit room listing (issue #3288,
	// internal/cellhost/rooms.go), which feeds each cell only the rooms of
	// its own exact name shape and gates every cell's orphan sweep. Nil, as
	// in single mode, gives each Server its own ListRooms, exactly as today.
	rooms RoomFeed
}

// RoomFeed is a cell host's shared LiveKit room poller (issue #3288; design
// docs/design/multi-community/05-media.md §5.1). One host lists LiveKit's
// rooms once for every cell, where N Servers would list everything N times.
type RoomFeed interface {
	// Rooms is LiveKit's rooms whose name has exactly the shape the rooms
	// of community have (store.IsVoiceRoomName with that community's
	// prefix), from the host's latest listing, or that listing's error.
	// It never returns a room of another community, a room whose prefix
	// merely begins like this community's, or a legacy-shaped room unless
	// the community's prefix is the legacy one. community is the opaque id
	// ForCell was given.
	Rooms(ctx context.Context, community string) ([]livekit.Room, error)
	// MaySweep reports whether a cell may delete rooms of its shape that
	// its store does not hold (the orphan sweep). It is false while any
	// cell of the host is not active (loading, quarantined, stopping or
	// stopped): a registry that is not all loaded never deletes a room.
	MaySweep() bool
}

// SetRoomFeed makes f the room listing of every Server built over h's
// ForCell copies. Call it before the first ForCell; a copy made earlier
// keeps its own listing.
func (h *HostServices) SetRoomFeed(f RoomFeed) { h.rooms = f }

// roomFeed is the host's room listing, or nil for a Server's own.
func (h *HostServices) roomFeed() RoomFeed {
	if h == nil {
		return nil
	}
	return h.rooms
}

// hostBudgets is the instance budgets of design 10-p2-cells.md §10.6 that
// #3286 makes host-wide, each at one Server's figures today, divided by the
// fair-share rule (§10.4). Adding a cell never adds to any of them.
type hostBudgets struct {
	// avatars is the one avatar decoder (T = 1, §10.4.2): turns in round
	// robin by community, each community's queue bounded (avatars.go).
	avatars *fairshare.Pool
	// mcpLarge is the two places for /mcp requests over the ordinary bound,
	// taken without waiting (mcp_auth.go).
	mcpLarge *fairshare.Pool
	// redeem is the server-wide redemption limit, 20 a minute across the
	// host, with a share per community (invite_limits.go).
	redeem *fairshare.Rate
	// pushWakes is the push wake budget, 600 a minute across the host, with
	// a share per community, beside each cell's own (push/limiter.go).
	pushWakes *fairshare.Rate
	// recovery is the per-server cap of password-recovery requests, 20 a
	// minute across the host, with a share per community
	// (recovery_requests.go, issue #3312).
	recovery *fairshare.Rate
	// setup is the setup attempts, every setup try across the host, 200 a
	// minute, with a share per community (operator_auth.go, issues #3312,
	// #3420). Single mode has no such total.
	setup *fairshare.Rate
	// setupAddrs, recoveryAddrs and recoveryBursts are the limits per
	// address of the two routes nobody has signed in to, counted across the
	// host (issue #3420): an address that tries many communities has the
	// tries of one, so a few addresses cannot use up a community's share.
	setupAddrs, recoveryAddrs, recoveryBursts addressBuckets
}

// hostHashPools is the host's anonymous and authenticated hash pools: one
// of each kind, at one Server's figures, divided by the fair-share rule
// (design 10-p2-cells.md §10.4.3). Two pools of two hashes bound the host's
// Argon2 memory to today's, whatever the number of cells.
type hostHashPools struct {
	anonymous, authenticated *fairshare.Pool
}

// NewHostServices builds the services a host shares among its Servers, each
// at the capacity one Server has on its own today. Pass the one result as
// Config.Host of every Server in the process, each with its own
// Config.ShareKey.
func NewHostServices() *HostServices {
	return &HostServices{
		gzWorkers: make(chan struct{}, defaultGzipWorkers),
		metrics:   newHostMetrics(),
		passwords: newHostHashPools(),
		budgets:   newHostBudgets(),
	}
}

// newHostBudgets builds the host's other fair-share budgets at today's
// per-Server figures.
func newHostBudgets() *hostBudgets {
	return &hostBudgets{
		avatars: fairshare.New("avatars", fairshare.Options{
			Running: avatarDecodeSlots, Queued: avatarHostQueued, MaxWait: avatarSlotWait}),
		mcpLarge: fairshare.New("mcp_large", fairshare.Options{Running: mcpLargeRequestSlots}),
		redeem: fairshare.NewRate(defaultInviteLimits().redeemGlobal.name, fairshare.RateOptions{
			Burst: defaultRedeemGlobal, Window: defaultRedeemGlobalWindow}),
		pushWakes: fairshare.NewRate("push_wakes", fairshare.RateOptions{
			Burst: push.DefaultMaxPerMinute, Window: time.Minute}),
		recovery: fairshare.NewRate(recoveryPerServer.name, fairshare.RateOptions{
			Burst: recoveryPerServer.burst, Window: recoveryPerServer.window, Floor: recoveryFloor}),
		setup: fairshare.NewRate(setupPerServer.name, fairshare.RateOptions{
			Burst: setupPerServer.burst, Window: setupPerServer.window, Floor: setupFloor}),
	}
}

// hostBudgetsOf is h's budgets, or nil for a Server's own.
func (h *HostServices) hostBudgetsOf() *hostBudgets {
	if h == nil {
		return nil
	}
	return h.budgets
}

// avatarPool is the host's avatar decoder, or nil for a Server's own.
func (h *HostServices) avatarPool() *fairshare.Pool {
	if b := h.hostBudgetsOf(); b != nil {
		return b.avatars
	}
	return nil
}

// mcpLargePool is the host's large-MCP places, or nil for a Server's own.
func (h *HostServices) mcpLargePool() *fairshare.Pool {
	if b := h.hostBudgetsOf(); b != nil {
		return b.mcpLarge
	}
	return nil
}

// redeemRate is the host's server-wide redeem limit, or nil for a
// Server's own.
func (h *HostServices) redeemRate() *fairshare.Rate {
	if b := h.hostBudgetsOf(); b != nil {
		return b.redeem
	}
	return nil
}

// pushWakeRate is the host's push wake budget, or nil for none beyond each
// Server's own.
func (h *HostServices) pushWakeRate() *fairshare.Rate {
	if b := h.hostBudgetsOf(); b != nil {
		return b.pushWakes
	}
	return nil
}

// recoveryRate is the host's per-server recovery cap, or nil for a
// Server's own.
func (h *HostServices) recoveryRate() *fairshare.Rate {
	if b := h.hostBudgetsOf(); b != nil {
		return b.recovery
	}
	return nil
}

// setupRate is the host's setup attempts, or nil for none (single mode).
func (h *HostServices) setupRate() *fairshare.Rate {
	if b := h.hostBudgetsOf(); b != nil {
		return b.setup
	}
	return nil
}

// AvatarUsage reports, in one snapshot, what each of keys holds and has
// waiting in the host's avatar decoder, for the host's tests and metrics.
// Nil for a host without shared budgets.
func (h *HostServices) AvatarUsage(keys ...fairshare.ShareKey) []fairshare.KeyUsage {
	if p := h.avatarPool(); p != nil {
		return p.Usage(keys...)
	}
	return nil
}

// newHostHashPools builds the two shared hash pools.
func newHostHashPools() *hostHashPools {
	opts := fairshare.Options{Running: hashPoolRunning, Queued: hashPoolQueued, MaxWait: hashPoolMaxWait}
	return &hostHashPools{
		anonymous:     fairshare.New("anonymous", opts),
		authenticated: fairshare.New("authenticated", opts),
	}
}

// hashPools is the host's shared hash pools, or nil for a Server's own.
func (h *HostServices) hashPools() *hostHashPools {
	if h == nil {
		return nil
	}
	return h.passwords
}

// gzipWorkers is the compression pool a Server built over h uses: the
// host's, or a pool of its own.
func (h *HostServices) gzipWorkers() chan struct{} {
	if h != nil && h.gzWorkers != nil {
		return h.gzWorkers
	}
	return make(chan struct{}, defaultGzipWorkers)
}

// AnonymousHashUsage reports, in one snapshot, what each of keys holds and
// has waiting in the host's anonymous hash pool (sign-in, signup, invite
// redemption, reset), for the host's tests and metrics. Nil for a host
// without shared pools.
func (h *HostServices) AnonymousHashUsage(keys ...fairshare.ShareKey) []fairshare.KeyUsage {
	hp := h.hashPools()
	if hp == nil {
		return nil
	}
	return hp.anonymous.Usage(keys...)
}

// RoutePatterns lists the pattern of every route s serves, in table order.
// The cell host classifies each one for admission (internal/cellhost,
// issue #3285), and its test fails on a pattern it has not classified.
func (s *Server) RoutePatterns() []string {
	out := make([]string, 0, len(s.routes))
	for _, rt := range s.routes {
		out = append(out, rt.pattern)
	}
	return out
}

// Admission is what a cell host puts in the context of a request it has
// admitted (docs/design/multi-community/10-p2-cells.md §10.3, issue #3285).
// There is none in single mode: conchd builds no host, so no request carries
// one, and every caller below then does exactly what it did before.
type Admission interface {
	// Park gives the request's admission slot back, runs wait, then queues
	// for a slot again under the same cell. It returns wait's error,
	// ErrParkBusy when the way back is refused (the cell's queue is full or
	// its longest wait passes), or ctx's error.
	Park(ctx context.Context, wait func(context.Context) error) error
	// FanOut takes one of the cell's fan-out tokens, for a socket's work
	// building a frame (§10.3.6). It reports false only when ctx ended
	// first. The token is given back by calling release, never held across
	// a network write.
	FanOut(ctx context.Context) (release func(), ok bool)
}

// ErrParkBusy is Park's answer when the request could not get a slot back.
// The request then answers with what it last read; it never makes a state
// up (§10.3.3).
var ErrParkBusy = errors.New("server: no admission slot to come back to")

type admissionKey struct{}

// WithAdmission is ctx carrying a, for the handlers of the request a cell
// host has admitted.
func WithAdmission(ctx context.Context, a Admission) context.Context {
	return context.WithValue(ctx, admissionKey{}, a)
}

func admissionFrom(ctx context.Context) (Admission, bool) {
	a, ok := ctx.Value(admissionKey{}).(Admission)
	return a, ok && a != nil
}

// park runs wait outside the request's admission slot when a host admitted
// it, and directly, as always, when none did.
func park(ctx context.Context, wait func(context.Context) error) error {
	if a, ok := admissionFrom(ctx); ok {
		return a.Park(ctx, wait)
	}
	return wait(ctx)
}

// fanOutTurn is one socket goroutine's hold on its cell's fan-out token
// (§10.3.6): taken when a frame leaves the subscription, given back before
// the frame's network write, so a dead peer cannot pin it. It lives in the
// socket's context, and only when a host admitted the socket.
type fanOutTurn struct {
	a       Admission
	mu      sync.Mutex
	release func()
}

type fanOutTurnKey struct{}

// withFanOutTurn gives a socket's context its turn, when the request was
// admitted by a host; otherwise ctx is returned as it is.
func withFanOutTurn(ctx context.Context) context.Context {
	a, ok := admissionFrom(ctx)
	if !ok {
		return ctx
	}
	return context.WithValue(ctx, fanOutTurnKey{}, &fanOutTurn{a: a})
}

// hasFanOutTurn reports whether ctx is a socket's under a cell host.
func hasFanOutTurn(ctx context.Context) bool {
	t, _ := ctx.Value(fanOutTurnKey{}).(*fanOutTurn)
	return t != nil
}

// fanOutTake takes the socket's fan-out token if it does not hold it. It
// does nothing without a host. If ctx ends first it goes on without one:
// the socket is closing.
func fanOutTake(ctx context.Context) {
	t, _ := ctx.Value(fanOutTurnKey{}).(*fanOutTurn)
	if t == nil {
		return
	}
	t.mu.Lock()
	held := t.release != nil
	t.mu.Unlock()
	if held {
		return
	}
	release, ok := t.a.FanOut(ctx)
	if !ok {
		return
	}
	t.mu.Lock()
	t.release = release
	t.mu.Unlock()
}

// fanOutGive gives the socket's token back if it holds it.
func fanOutGive(ctx context.Context) {
	t, _ := ctx.Value(fanOutTurnKey{}).(*fanOutTurn)
	if t == nil {
		return
	}
	t.mu.Lock()
	release := t.release
	t.release = nil
	t.mu.Unlock()
	if release != nil {
		release()
	}
}
