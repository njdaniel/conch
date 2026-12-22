package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// The limits block of the permissions document (Permissions V2 B6, issue
// #3156; docs/design/permissions-v2/03-design.md §3.3,
// 04-multi-community.md §3.6, §5.4 and §6 rule 3; ADR-014 amendment B6-D).
//
// A limit has two layers in single mode: the host's ceiling (a flag, or the
// compiled bound where there is no flag), which the server hands the store
// once with SetLimitCeilings, and the value an owner stored in
// permission_limits, which only a write that lowers (or sets) one makes. No
// migration writes a row, so an upgrade changes nothing. Each layer is
// normalised the same way: 0 is none allowed, absent is the default, and a
// value that cannot be read refuses the act it bounds (ErrLimitUnreadable).
// 0 never means "the default" or "no bound".
//
// Every read of a limit goes through its one function here
// (memberLinkAllowanceTx, MemberLinksPerHour, channelsPerDayTx and
// ChannelsPerDay), which takes the smaller of the stored value (or the
// default) and the ceiling. Multi-community P2 changes these functions, not
// their callers. TestLimitReadsGoThroughTheirFunction pins it.

// The compiled bounds: each limit's ceiling where the host names none, and
// so its default. They are read here only.
const (
	// DefaultPersonalInviteAllowance is how many open member links (and v1
	// personal invites) one person who may make them holds at once where the
	// host sets no --invite-allowance. A holder of manage_members has no
	// allowance.
	DefaultPersonalInviteAllowance = 5
	// DefaultMemberLinksPerHour is how many member links one person makes
	// in an hour. The server's in-memory limiter is built with it
	// (internal/server/invite_limits.go) and hands its burst back as the
	// ceiling.
	DefaultMemberLinksPerHour = 20
	// DefaultChannelsPerDay is how many channels one member without
	// manage_channels creates in a day (issue #981).
	DefaultChannelsPerDay = 10
)

// limitCompiled is each limit's compiled bound.
var limitCompiled = map[schema.PermissionLimit]int64{
	schema.LimitMemberLinkAllowance: DefaultPersonalInviteAllowance,
	schema.LimitMemberLinksPerHour:  DefaultMemberLinksPerHour,
	schema.LimitChannelsPerDay:      DefaultChannelsPerDay,
}

// Bound is a limit's value at one layer. Set false is absent: the layer
// names no value and the next one applies. Set with N 0 is none allowed. A
// Set N below 0 cannot be read, and refuses the act (fail closed).
type Bound struct {
	N   int64
	Set bool
}

// BoundOf is the Bound that names n.
func BoundOf(n int64) Bound { return Bound{N: n, Set: true} }

// LimitCeilings is the host layer: each limit's ceiling, by name. A limit
// it does not name, or names unset, has its compiled bound as its ceiling.
type LimitCeilings map[schema.PermissionLimit]Bound

// ErrLimitUnreadable is returned, wrapped, when a limit's stored value or
// ceiling cannot be read: the act it bounds is refused, never let through
// on a default.
var ErrLimitUnreadable = errors.New("store: a limit cannot be read")

// ErrLimitAboveCeiling is the sentinel of a *PermissionError: a PUT
// /v1/permissions set a limit above its ceiling. HTTP 409
// limit_above_ceiling. Nothing was written.
var ErrLimitAboveCeiling = errors.New("store: limit above its ceiling")

// limitCeilingsHolder is the Store's host layer, swapped whole.
type limitCeilingsHolder struct{ p atomic.Pointer[LimitCeilings] }

// SetLimitCeilings sets the host layer of every limit: the server calls it
// once with its flags before it serves, and tests that replace the server's
// invite limiter call it again. The map is copied.
func (s *Store) SetLimitCeilings(c LimitCeilings) {
	cp := make(LimitCeilings, len(c))
	for k, v := range c {
		cp[k] = v
	}
	s.limitCeilings.p.Store(&cp)
}

// ceiling is l's ceiling: the host's, or the compiled bound where the host
// names none. A host value below 0 cannot be read.
func (s *Store) ceiling(l schema.PermissionLimit) (int64, error) {
	compiled, ok := limitCompiled[l]
	if !ok {
		return 0, fmt.Errorf("%w: unknown limit %q", ErrLimitUnreadable, l)
	}
	if c := s.limitCeilings.p.Load(); c != nil {
		if b, ok := (*c)[l]; ok && b.Set {
			if b.N < 0 {
				return 0, fmt.Errorf("%w: the host's %s is %d", ErrLimitUnreadable, l, b.N)
			}
			return b.N, nil
		}
	}
	return compiled, nil
}

// storedLimitTx reads l's stored value: unset when there is no row. A row
// whose value is not a whole number from 0 cannot be read.
func storedLimitTx(ctx context.Context, tx execer, l schema.PermissionLimit) (Bound, error) {
	var raw any
	switch err := tx.QueryRowContext(ctx, `SELECT value FROM permission_limits WHERE name = ?`, string(l)).Scan(&raw); {
	case errors.Is(err, sql.ErrNoRows):
		return Bound{}, nil
	case err != nil:
		return Bound{}, fmt.Errorf("store: read limit %s: %w", l, err)
	}
	n, ok := raw.(int64)
	if !ok || n < 0 {
		return Bound{}, fmt.Errorf("%w: the stored %s is not a whole number from 0", ErrLimitUnreadable, l)
	}
	return BoundOf(n), nil
}

// limitReading is one limit as the store reads it: both layers and what
// they come to.
type limitReading struct {
	stored  Bound
	def     int64
	ceiling int64
	// effective is min(stored, or def where unset; ceiling).
	effective int64
}

// readLimitTx reads l's layers and normalises them. In single mode the
// default is the ceiling: what the limit was before the block, so an
// upgrade, which stores nothing, changes no answer.
func (s *Store) readLimitTx(ctx context.Context, tx execer, l schema.PermissionLimit) (limitReading, error) {
	ceiling, err := s.ceiling(l)
	if err != nil {
		return limitReading{}, err
	}
	stored, err := storedLimitTx(ctx, tx, l)
	if err != nil {
		return limitReading{}, err
	}
	r := limitReading{stored: stored, def: ceiling, ceiling: ceiling, effective: ceiling}
	if stored.Set {
		r.effective = min(stored.N, ceiling)
	}
	return r, nil
}

// effectiveLimitTx is l's effective bound, for l's one read function.
func (s *Store) effectiveLimitTx(ctx context.Context, tx execer, l schema.PermissionLimit) (int, error) {
	r, err := s.readLimitTx(ctx, tx, l)
	if err != nil {
		return 0, err
	}
	return int(r.effective), nil
}

// memberLinkAllowanceTx is the member link allowance: how many open member
// links and v1 personal invites one maker without manage_members may hold.
// The one read of LimitMemberLinkAllowance: link creation, the v1 invite,
// the claim of an approved link request and InvitesRemaining.
func (s *Store) memberLinkAllowanceTx(ctx context.Context, tx execer) (int, error) {
	return s.effectiveLimitTx(ctx, tx, schema.LimitMemberLinkAllowance)
}

// MemberLinksPerHour is how many member links one person may make in an
// hour: the one read of LimitMemberLinksPerHour, for the server's in-memory
// limiter, which holds the tokens.
func (s *Store) MemberLinksPerHour(ctx context.Context) (int, error) {
	return s.effectiveLimitTx(ctx, s.db, schema.LimitMemberLinksPerHour)
}

// channelsPerDayTx is how many channels one member without manage_channels
// may create in a day: the one read of LimitChannelsPerDay, under the
// creation's write lock.
func (s *Store) channelsPerDayTx(ctx context.Context, tx execer) (int, error) {
	return s.effectiveLimitTx(ctx, tx, schema.LimitChannelsPerDay)
}

// ChannelsPerDay is channelsPerDayTx outside a transaction, for the
// refusal's message.
func (s *Store) ChannelsPerDay(ctx context.Context) (int, error) {
	return s.channelsPerDayTx(ctx, s.db)
}

// PermissionLimits is the limits block of the permissions document: every
// limit, in schema.PermissionLimits order. A limit whose stored value or
// ceiling cannot be read is answered with no value and effective 0, which is
// what the server enforces for it (it refuses the act), so the owner can
// see it and write over it; the error is not returned.
func (s *Store) PermissionLimits(ctx context.Context) ([]schema.PermissionLimitV1, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("store: permission limits: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	out := make([]schema.PermissionLimitV1, 0, len(schema.PermissionLimits))
	for _, l := range schema.PermissionLimits {
		r, err := s.readLimitTx(ctx, tx, l)
		switch {
		case errors.Is(err, ErrLimitUnreadable):
			v := schema.PermissionLimitV1{Limit: l, Default: limitCompiled[l], Effective: 0}
			if c, cerr := s.ceiling(l); cerr == nil {
				v.Default, v.Ceiling = c, &c
			}
			out = append(out, v)
			continue
		case err != nil:
			return nil, err
		}
		v := schema.PermissionLimitV1{Limit: l, Default: r.def, Effective: r.effective}
		if r.stored.Set {
			n := r.stored.N
			v.Value = &n
		}
		c := r.ceiling
		v.Ceiling = &c
		out = append(out, v)
	}
	return out, nil
}

// LimitChange is one limit a write changed. Old and New are unset where the
// limit read (or now reads) its default.
type LimitChange struct {
	Limit    schema.PermissionLimit
	Old, New Bound
}

// limitChangesTx works out and checks the limits a validated request sets
// or clears: a set above the ceiling is refused (ErrLimitAboveCeiling), for
// every writer alike (ADR-014 amendment D-B6-3); a set to the value stored,
// or a clear of a limit with none, changes nothing and is left out. A
// stored value that cannot be read may be written over or cleared: that is
// how an owner repairs it. The result is in schema.PermissionLimits order.
func (s *Store) limitChangesTx(ctx context.Context, tx execer, req []schema.PermissionLimitChangeV1) ([]LimitChange, error) {
	want := make(map[schema.PermissionLimit]schema.PermissionLimitChangeV1, len(req))
	for _, c := range req {
		want[c.Limit] = c
	}
	var out []LimitChange
	for _, l := range schema.PermissionLimits {
		c, ok := want[l]
		if !ok {
			continue
		}
		ceiling, err := s.ceiling(l)
		if err != nil {
			return nil, err
		}
		old, err := storedLimitTx(ctx, tx, l)
		unreadable := errors.Is(err, ErrLimitUnreadable)
		if err != nil && !unreadable {
			return nil, err
		}
		var next Bound
		if c.Value != nil {
			if *c.Value > ceiling {
				return nil, &PermissionError{Err: ErrLimitAboveCeiling,
					Reason: fmt.Sprintf("%s can be at most %d on this server, its ceiling", l, ceiling)}
			}
			next = BoundOf(*c.Value)
		}
		if !unreadable && old == next {
			continue
		}
		if unreadable {
			// Recorded as unreadable in the audit detail.
			old = Bound{N: -1, Set: true}
		}
		out = append(out, LimitChange{Limit: l, Old: old, New: next})
	}
	return out, nil
}

// writeLimitChangesTx stores each change, by actor at now: a set replaces
// the row, a clear deletes it.
func writeLimitChangesTx(ctx context.Context, tx execer, actor string, changes []LimitChange, now time.Time) error {
	for _, c := range changes {
		if !c.New.Set {
			if _, err := tx.ExecContext(ctx, `DELETE FROM permission_limits WHERE name = ?`, string(c.Limit)); err != nil {
				return fmt.Errorf("store: clear limit %s: %w", c.Limit, err)
			}
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO permission_limits (name, value, set_by, set_at) VALUES (?, ?, ?, ?)
			 ON CONFLICT (name) DO UPDATE SET value = excluded.value, set_by = excluded.set_by, set_at = excluded.set_at`,
			string(c.Limit), c.New.N, actor, now.UnixMilli()); err != nil {
			return fmt.Errorf("store: write limit %s: %w", c.Limit, err)
		}
	}
	return nil
}

// limitAuditValue is a layer's value in a permissions_changed detail:
// the number, "default" where unset, or "unreadable".
func limitAuditValue(b Bound) string {
	switch {
	case !b.Set:
		return "default"
	case b.N < 0:
		return "unreadable"
	default:
		return strconv.FormatInt(b.N, 10)
	}
}

// limitAuditDetail is one change in a permissions_changed detail:
// limit.<name>=<old>-><new>.
func limitAuditDetail(c LimitChange) string {
	return fmt.Sprintf("limit.%s=%s->%s", c.Limit, limitAuditValue(c.Old), limitAuditValue(c.New))
}

// permissionLimitsMigration is the statement of the migration that adds
// permission_limits. The table holds lowered (or set) values only; an
// absent row is the default, so the migration writes none and an upgrade
// changes no answer. value has no CHECK: a value the store cannot read is
// refused at read time (storedLimitTx), never trusted.
var permissionLimitsMigration = []string{
	`CREATE TABLE permission_limits (
		name   TEXT PRIMARY KEY,
		value  INTEGER NOT NULL,
		set_by TEXT NOT NULL,
		set_at INTEGER NOT NULL
	)`,
}
