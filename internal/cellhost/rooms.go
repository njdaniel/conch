package cellhost

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/store"
)

// The shared LiveKit room poller and its sweep gate (issue #3288; design
// docs/design/multi-community/05-media.md §5.1, D11; 10-p2-cells.md §10.6,
// decision Q13).
//
// Every cell of a host names its rooms under a prefix of its own,
// store.CellVoiceRoomPrefix of its opaque id ("conch-<id>-"), never its slug,
// so a rename never orphans a room. One poller lists LiveKit's rooms for the
// whole host, where N Servers would each list everything, and hands each
// cell only the rooms of its own exact name shape (store.IsVoiceRoomName):
// a room of another cell, of a prefix that merely begins like this one
// ("conch-ab-" beside "conch-abc-"), of another server or host on the same
// LiveKit, or of the legacy shape is never in a cell's listing. The one
// exception is the default community's cell (CellSpec.LegacyRooms), which is
// also fed the rooms of the exact legacy shape ("conch-" and the random part)
// that it named before it was a cell, so that its retired ones are still
// deleted from its rows. A cell's sweep does all it did in single mode over
// that listing, its orphan sweep under the gate below; and since a cell's
// orphan sweep deletes only names of its own current prefix, the legacy
// rooms it is fed are deleted only when its store holds them as retired.
//
// The gate: no cell deletes a room as an orphan unless every cell of the
// host is active. A cell that is loading, quarantined, stopping or stopped
// may hold rows that nobody can read, so while one is, every orphan sweep is
// skipped, and the next one after all are active deletes what is left;
// nothing is lost by waiting. (Restoring and importing, the other states of
// 05 §5.1, are P7's.)
//
// The host deletes nothing itself. A room whose prefix is no cell's may be a
// single-mode conchd's on the same LiveKit (any operator may choose a
// prefix such as "conch-staging-") or another host's cell's, so it is never
// touched. The rooms of a community that leaves the host are deleted by its
// removal (P3/P6), which knows its exact prefix.

const (
	// roomPollInterval is how often the host lists LiveKit's rooms and runs
	// its own sweep: a cell's sweep interval (voiceSweepInterval).
	roomPollInterval = 30 * time.Second
	// roomListMaxAge is how old a listing a cell's sweep may be handed: one
	// poll interval and some slack, so that while the host's own poll runs,
	// cells never list again between polls. Past it (the host's poll is
	// late) a cell's sweep lists on demand, for every cell asking then.
	roomListMaxAge = roomPollInterval + 5*time.Second
	// roomListErrorAge is how long a failed listing is handed out before
	// the next sweep that asks lists again: a cell's shortest backoff
	// (voiceBackoffMin), so an outage is found to have ended as soon as in
	// single mode.
	roomListErrorAge = time.Second
	// roomListTimeout bounds the one listing every waiting cell shares.
	roomListTimeout = 10 * time.Second
)

// roomService is what the host's poller needs of LiveKit (it lists; it
// never deletes): *livekit.Client,
// or a test's double.
type roomService interface {
	ListRooms(ctx context.Context) ([]livekit.Room, error)
}

// roomPoller is the host's one room listing and its sweep gate. It is the
// server.RoomFeed of every cell.
type roomPoller struct {
	h  *Host
	lk roomService
	// prefixes is each cell's room prefix, by opaque id, and cells the
	// reverse; legacy is the id of the one cell also fed legacy-shaped
	// rooms, or empty. Fixed in New.
	prefixes map[string]string
	cells    map[string]CellID
	legacy   string

	// mu guards the listing and the list under way.
	mu sync.Mutex
	// rooms, listErr and listedAt are the latest listing; listed is false
	// before the first.
	rooms    []livekit.Room
	listErr  error
	listedAt time.Time
	listed   bool
	// listing is closed when the list under way ends; nil when none is.
	listing chan struct{}
}

var _ server.RoomFeed = (*roomPoller)(nil)

// newRoomPoller is the poller of h's cells over lk. h.cells must be built.
func newRoomPoller(h *Host, lk roomService) (*roomPoller, error) {
	p := &roomPoller{h: h, lk: lk, prefixes: make(map[string]string, len(h.cells)), cells: make(map[string]CellID, len(h.cells))}
	for _, c := range h.cells {
		prefix, err := store.CellVoiceRoomPrefix(string(c.spec.ID))
		if err != nil {
			return nil, fmt.Errorf("cellhost: cell %s: %w", c.spec.ID, err)
		}
		if other, dup := p.cells[prefix]; dup {
			// Unreachable while ids are unique; refused all the same, since
			// two cells over one prefix could each delete the other's rooms.
			return nil, fmt.Errorf("cellhost: cells %s and %s have the same room prefix", other, c.spec.ID)
		}
		p.prefixes[string(c.spec.ID)] = prefix
		p.cells[prefix] = c.spec.ID
		if c.spec.LegacyRooms {
			if p.legacy != "" {
				return nil, fmt.Errorf("cellhost: cells %s and %s both claim the legacy rooms; only the default community's cell may", p.legacy, c.spec.ID)
			}
			p.legacy = string(c.spec.ID)
		}
	}
	return p, nil
}

// roomPrefix is cell id's room prefix, when the host has voice.
func (h *Host) roomPrefix(id CellID) (string, bool) {
	if h.rooms == nil {
		return "", false
	}
	prefix, ok := h.rooms.prefixes[string(id)]
	return prefix, ok
}

// sharedLiveKit is the one LiveKit every cell with voice uses, or the zero
// Config when none has voice. Cells on two different LiveKits are refused:
// one shared LiveKit is P2's topology (05 §5.1), and a LiveKit per community
// is P6's.
func sharedLiveKit(specs []CellSpec) (livekit.Config, error) {
	var lk livekit.Config
	var first CellID
	for _, spec := range specs {
		c := spec.Config.LiveKit
		if !c.Configured() {
			continue
		}
		if !lk.Configured() {
			lk, first = c, spec.ID
			continue
		}
		if c.APIURL != lk.APIURL || c.APIKey != lk.APIKey {
			return livekit.Config{}, fmt.Errorf("cellhost: cells %s and %s use different LiveKits; a host shares one", first, spec.ID)
		}
	}
	return lk, nil
}

// Rooms is server.RoomFeed's Rooms: the latest listing's rooms of
// community's exact shape. An id the host was not built with gets an error,
// never another cell's rooms.
func (p *roomPoller) Rooms(ctx context.Context, community string) ([]livekit.Room, error) {
	prefix, ok := p.prefixes[community]
	if !ok {
		return nil, errors.New("cellhost: rooms asked for by an unknown cell")
	}
	all, err := p.current(ctx)
	if err != nil {
		return nil, err
	}
	return roomsOf(prefix, community == p.legacy, all), nil
}

// roomsOf is the rooms of all whose name has exactly prefix's shape, and
// with legacy those of the exact legacy shape too, in a slice of their own.
func roomsOf(prefix string, legacy bool, all []livekit.Room) []livekit.Room {
	var out []livekit.Room
	for _, r := range all {
		if store.IsVoiceRoomName(prefix, r.Name) || legacy && store.IsVoiceRoomName(store.DefaultVoiceRoomPrefix, r.Name) {
			out = append(out, r)
		}
	}
	return out
}

// MaySweep is server.RoomFeed's MaySweep: whether every cell is active.
func (p *roomPoller) MaySweep() bool {
	p.h.mu.Lock()
	running := p.h.running && !p.h.closing
	p.h.mu.Unlock()
	if !running {
		return false
	}
	for _, c := range p.h.cells {
		c.mu.Lock()
		active := c.state == StateActive
		c.mu.Unlock()
		if !active {
			return false
		}
	}
	return true
}

// current is the latest listing while it is fresh, or a new one. Callers
// that arrive while a list is under way wait for it and share its answer:
// one ListRooms, however many cells ask.
func (p *roomPoller) current(ctx context.Context) ([]livekit.Room, error) {
	for {
		p.mu.Lock()
		if p.listed && p.listing == nil {
			age := p.h.opts.Now().Sub(p.listedAt)
			fresh := age >= 0 && age < roomListMaxAge
			if p.listErr != nil {
				fresh = age >= 0 && age < roomListErrorAge
			}
			if fresh {
				rooms, err := p.rooms, p.listErr
				p.mu.Unlock()
				return rooms, err
			}
		}
		if p.listing != nil {
			wait := p.listing
			p.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		p.mu.Unlock()
		return p.list(ctx)
	}
}

// list asks LiveKit for its rooms, records the answer as the latest
// listing and returns it. A list already under way is waited for instead.
// The call is the host's, not the caller's: a cell that stops while it runs
// does not cancel it for the others.
func (p *roomPoller) list(ctx context.Context) ([]livekit.Room, error) {
	p.mu.Lock()
	if p.listing != nil {
		wait := p.listing
		p.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		p.mu.Lock()
		rooms, err := p.rooms, p.listErr
		p.mu.Unlock()
		return rooms, err
	}
	done := make(chan struct{})
	p.listing = done
	p.mu.Unlock()

	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), roomListTimeout)
	rooms, err := p.lk.ListRooms(lctx)
	cancel()
	if err != nil {
		rooms = nil
	}

	p.mu.Lock()
	p.rooms, p.listErr, p.listedAt, p.listed = rooms, err, p.h.opts.Now(), true
	p.listing = nil
	p.mu.Unlock()
	close(done)
	return rooms, err
}

// loop polls every roomPollInterval until ctx ends, so the cells' sweeps
// find a fresh listing. The first poll is one interval in: each cell's first
// sweep lists on demand as it opens.
func (p *roomPoller) loop(ctx context.Context) {
	ticker := time.NewTicker(roomPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := p.poll(ctx); err != nil && ctx.Err() == nil {
				p.h.log.Warn("cellhost: room poll failed; the next one retries", "error", err)
			}
		}
	}
}

// poll lists LiveKit's rooms once for every cell. It deletes nothing.
func (p *roomPoller) poll(ctx context.Context) error {
	if _, err := p.list(ctx); err != nil {
		return fmt.Errorf("cellhost: list rooms: %w", err)
	}
	return nil
}
