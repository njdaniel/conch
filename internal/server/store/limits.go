package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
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
// (memberLinkAllowanceTx, MemberLinksPerHour, channelsPerDayTx,
// ChannelsPerDay, channelsPerMemberTx and the four temporary-room functions
// built on temporaryRoomCeilingTx), which takes the smaller of the stored
// value (or the default) and the ceiling. Multi-community P2 changes
// these functions, not their callers. TestLimitReadsGoThroughTheirFunction
// pins it.
//
// One limit differs (issue #3157): channels_per_member, the lifetime cap on
// the channels one member creates. It has no compiled ceiling (its host flag
// is unset by default, and then nothing bounds a writer), its default is
// DefaultChannelsPerMember and not its ceiling, and it is the one limit with
// an unbounded state: a database that had history when migration
// channels_per_member_no_cap ran carries a "no cap" record
// (channel_cap_migration.go), and then its default is no bound. The record
// is read here only, never inferred from a missing row, and never written
// as 0 (ADR-014 amendment D-B6-1).
//
// The four temporary-room limits (issue #3233, decision D-B3-2) have a
// compiled default that is theirs and not their ceiling: a host that raises
// a flag lets the owner raise the limit, and raises nothing by itself.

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
	// DefaultChannelsPerMember is how many channels one member without
	// manage_channels creates over their lifetime on a database that has no
	// "no cap" record: one created after B6 (issue #3157, D-B6-1). It is a
	// default, not a ceiling: the host flag --channels-per-member, unset by
	// default, is the ceiling.
	DefaultChannelsPerMember = 10
)

// limitCompiled is each limit's compiled bound: its ceiling where the host
// names none, and its default (defaultLimitTx says which default follows the
// host's ceiling). channels_per_member has none: unbounded by the host
// unless its flag is set, with its own default (DefaultChannelsPerMember).
var limitCompiled = map[schema.PermissionLimit]int64{
	schema.LimitMemberLinkAllowance: DefaultPersonalInviteAllowance,
	schema.LimitMemberLinksPerHour:  DefaultMemberLinksPerHour,
	schema.LimitChannelsPerDay:      DefaultChannelsPerDay,

	schema.LimitTemporaryRoomsOwnedPerPerson:  schema.DefaultTemporaryRoomsOwnedPerPerson,
	schema.LimitTemporaryRoomCreationsPerHour: schema.DefaultTemporaryRoomCreationsPerHour,
	schema.LimitTemporaryRoomsAtOnce:          schema.DefaultTemporaryRoomsAtOnce,
	schema.LimitTemporaryRoomMaxCapacity:      schema.DefaultTemporaryRoomMaxCapacity,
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
// names none. Unset only for a limit with no compiled bound
// (channels_per_member) whose host flag is unset: nothing bounds it. A host
// value below 0 cannot be read.
func (s *Store) ceiling(l schema.PermissionLimit) (Bound, error) {
	if !l.Valid() {
		return Bound{}, fmt.Errorf("%w: unknown limit %q", ErrLimitUnreadable, l)
	}
	if c := s.limitCeilings.p.Load(); c != nil {
		if b, ok := (*c)[l]; ok && b.Set {
			if b.N < 0 {
				return Bound{}, fmt.Errorf("%w: the host's %s is %d", ErrLimitUnreadable, l, b.N)
			}
			return b, nil
		}
	}
	if compiled, ok := limitCompiled[l]; ok {
		return BoundOf(compiled), nil
	}
	return Bound{}, nil
}

// minBound is the smaller of two layers, where an unset one bounds nothing.
func minBound(a, b Bound) Bound {
	switch {
	case !a.Set:
		return b
	case !b.Set:
		return a
	default:
		return BoundOf(min(a.N, b.N))
	}
}

// defaultLimitTx is l's default, the value it reads with nothing stored.
// In single mode the default of a limit with a compiled bound is its
// ceiling: what the limit was before the block, so an upgrade, which stores
// nothing, changes no answer. A temporary-room limit's is its compiled
// default, whatever the host's ceiling. channels_per_member's is
// DefaultChannelsPerMember, or no bound on a database with the "no cap"
// record (D-B6-1); a record that cannot be read refuses the act.
func defaultLimitTx(ctx context.Context, tx execer, l schema.PermissionLimit, ceiling Bound) (Bound, error) {
	if slices.Contains(schema.TemporaryRoomLimits, l) {
		return BoundOf(limitCompiled[l]), nil
	}
	if l != schema.LimitChannelsPerMember {
		return ceiling, nil
	}
	noCap, err := channelCapNoCapTx(ctx, tx)
	if err != nil {
		return Bound{}, err
	}
	if noCap {
		return Bound{}, nil
	}
	return BoundOf(DefaultChannelsPerMember), nil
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

// channelCapNoCapTx reports whether this database carries D-B6-1's "no
// cap" record for channels_per_member (channel_cap_migration.go). A record
// that cannot be read refuses the act: it is never taken as absent, which
// would cap a server that should have none, nor as present.
func channelCapNoCapTx(ctx context.Context, tx execer) (bool, error) {
	var noCap bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM permission_limit_no_cap WHERE name = ?)`, channelCapNoCapLimit).Scan(&noCap); err != nil {
		return false, fmt.Errorf("%w: the no-cap record of %s: %w", ErrLimitUnreadable, channelCapNoCapLimit, err)
	}
	return noCap, nil
}

// limitReading is one limit as the store reads it: both layers and what
// they come to. An unset def, ceiling or effective is no bound.
type limitReading struct {
	stored  Bound
	def     Bound
	ceiling Bound
	// effective is min(stored, or def where unset; ceiling).
	effective Bound
}

// readLimitTx reads l's layers and normalises them (defaultLimitTx).
func (s *Store) readLimitTx(ctx context.Context, tx execer, l schema.PermissionLimit) (limitReading, error) {
	ceiling, err := s.ceiling(l)
	if err != nil {
		return limitReading{}, err
	}
	stored, err := storedLimitTx(ctx, tx, l)
	if err != nil {
		return limitReading{}, err
	}
	def, err := defaultLimitTx(ctx, tx, l, ceiling)
	if err != nil {
		return limitReading{}, err
	}
	r := limitReading{stored: stored, def: def, ceiling: ceiling}
	if stored.Set {
		r.effective = minBound(stored, ceiling)
	} else {
		r.effective = minBound(def, ceiling)
	}
	return r, nil
}

// effectiveLimitTx is l's effective bound, for l's one read function: unset
// is no bound, which only channels_per_member can be.
func (s *Store) effectiveLimitTx(ctx context.Context, tx execer, l schema.PermissionLimit) (Bound, error) {
	r, err := s.readLimitTx(ctx, tx, l)
	if err != nil {
		return Bound{}, err
	}
	return r.effective, nil
}

// boundedLimitTx is the effective bound of a limit that always has one
// (every limit but channels_per_member: each has a compiled ceiling). An
// unbounded answer cannot happen, and refuses the act if it does.
func (s *Store) boundedLimitTx(ctx context.Context, tx execer, l schema.PermissionLimit) (int, error) {
	b, err := s.effectiveLimitTx(ctx, tx, l)
	if err != nil {
		return 0, err
	}
	if !b.Set {
		return 0, fmt.Errorf("%w: %s has no bound", ErrLimitUnreadable, l)
	}
	return int(b.N), nil
}

// memberLinkAllowanceTx is the member link allowance: how many open member
// links and v1 personal invites one maker without manage_members may hold.
// The one read of LimitMemberLinkAllowance: link creation, the v1 invite,
// the claim of an approved link request and InvitesRemaining.
func (s *Store) memberLinkAllowanceTx(ctx context.Context, tx execer) (int, error) {
	return s.boundedLimitTx(ctx, tx, schema.LimitMemberLinkAllowance)
}

// MemberLinksPerHour is how many member links one person may make in an
// hour: the one read of LimitMemberLinksPerHour, for the server's in-memory
// limiter, which holds the tokens.
func (s *Store) MemberLinksPerHour(ctx context.Context) (int, error) {
	return s.boundedLimitTx(ctx, s.db, schema.LimitMemberLinksPerHour)
}

// channelsPerDayTx is how many channels one member without manage_channels
// may create in a day: the one read of LimitChannelsPerDay, under the
// creation's write lock.
func (s *Store) channelsPerDayTx(ctx context.Context, tx execer) (int, error) {
	return s.boundedLimitTx(ctx, tx, schema.LimitChannelsPerDay)
}

// ChannelsPerDay is channelsPerDayTx outside a transaction, for the
// refusal's message.
func (s *Store) ChannelsPerDay(ctx context.Context) (int, error) {
	return s.channelsPerDayTx(ctx, s.db)
}

// channelsPerMemberTx is how many channels one member without
// manage_channels may create over their lifetime, archived ones included
// (issue #3157): the one read of LimitChannelsPerMember, under the
// creation's write lock. Unset is no cap: a database with the "no cap"
// record, no stored value and no host flag. Never read as 0.
func (s *Store) channelsPerMemberTx(ctx context.Context, tx execer) (Bound, error) {
	return s.effectiveLimitTx(ctx, tx, schema.LimitChannelsPerMember)
}

// temporaryRoomCeilingTx is the bound of one temporary-room limit, read under
// the write that it bounds: the one place the four functions below read
// theirs, so multi-community P2 applies its instance quota here and nowhere
// else (04-multi-community.md §5.1). 0 is none allowed. A limit that is not
// a temporary-room one, or cannot be read, refuses the act.
func (s *Store) temporaryRoomCeilingTx(ctx context.Context, tx execer, l schema.PermissionLimit) (int, error) {
	if !slices.Contains(schema.TemporaryRoomLimits, l) {
		return 0, fmt.Errorf("%w: %s is not a temporary-room limit", ErrLimitUnreadable, l)
	}
	return s.boundedLimitTx(ctx, tx, l)
}

// temporaryRoomsOwnedPerPersonTx is how many temporary rooms one person owns
// at once: the one read of LimitTemporaryRoomsOwnedPerPerson.
func (s *Store) temporaryRoomsOwnedPerPersonTx(ctx context.Context, tx execer) (int, error) {
	return s.temporaryRoomCeilingTx(ctx, tx, schema.LimitTemporaryRoomsOwnedPerPerson)
}

// temporaryRoomCreationsPerHourTx is how many temporary rooms one person
// makes in an hour: the one read of LimitTemporaryRoomCreationsPerHour.
func (s *Store) temporaryRoomCreationsPerHourTx(ctx context.Context, tx execer) (int, error) {
	return s.temporaryRoomCeilingTx(ctx, tx, schema.LimitTemporaryRoomCreationsPerHour)
}

// temporaryRoomsAtOnceTx is how many temporary rooms are live in the
// community at once: the one read of LimitTemporaryRoomsAtOnce.
func (s *Store) temporaryRoomsAtOnceTx(ctx context.Context, tx execer) (int, error) {
	return s.temporaryRoomCeilingTx(ctx, tx, schema.LimitTemporaryRoomsAtOnce)
}

// temporaryRoomMaxCapacityTx is the largest capacity of a temporary room, and
// of a lobby template's default: the one read of
// LimitTemporaryRoomMaxCapacity.
func (s *Store) temporaryRoomMaxCapacityTx(ctx context.Context, tx execer) (int, error) {
	return s.temporaryRoomCeilingTx(ctx, tx, schema.LimitTemporaryRoomMaxCapacity)
}

// PermissionLimits is the limits block of the permissions document: every
// limit, in schema.PermissionLimits order. A limit whose stored value,
// ceiling or "no cap" record cannot be read is answered with no value and
// effective 0, which is what the server enforces for it (it refuses the
// act), so the owner can see it and write over it; the error is not
// returned. An unbounded default or effective value is sent absent, never
// as 0.
func (s *Store) PermissionLimits(ctx context.Context) ([]schema.PermissionLimitV1, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("store: permission limits: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return s.permissionLimitsTx(ctx, tx)
}

// permissionLimitsTx is PermissionLimits read in tx: a dry run's write
// (PutPermissionsDry) reads the block it would leave.
func (s *Store) permissionLimitsTx(ctx context.Context, tx execer) ([]schema.PermissionLimitV1, error) {
	out := make([]schema.PermissionLimitV1, 0, len(schema.PermissionLimits))
	for _, l := range schema.PermissionLimits {
		r, err := s.readLimitTx(ctx, tx, l)
		switch {
		case errors.Is(err, ErrLimitUnreadable):
			out = append(out, s.unreadableLimitTx(ctx, tx, l))
			continue
		case err != nil:
			return nil, err
		}
		out = append(out, schema.PermissionLimitV1{
			Limit:     l,
			Value:     wireBound(r.stored),
			Default:   wireBound(r.def),
			Effective: wireBound(r.effective),
			Ceiling:   wireBound(r.ceiling),
		})
	}
	return out, nil
}

// unreadableLimitTx is the block's entry for a limit that cannot be read:
// effective 0, what the server enforces (it refuses the act), no value, and
// the ceiling and default where those layers can still be read. A default
// that cannot be read is sent as compiled, never as "no bound".
func (s *Store) unreadableLimitTx(ctx context.Context, tx execer, l schema.PermissionLimit) schema.PermissionLimitV1 {
	v := schema.PermissionLimitV1{Limit: l, Effective: wireBound(BoundOf(0))}
	compiled, ok := limitCompiled[l]
	if !ok {
		compiled = DefaultChannelsPerMember
	}
	def := BoundOf(compiled)
	if c, err := s.ceiling(l); err == nil {
		v.Ceiling = wireBound(c)
		if d, err := defaultLimitTx(ctx, tx, l, c); err == nil {
			def = d
		}
	}
	v.Default = wireBound(def)
	return v
}

// wireBound is a layer as the block sends it: absent where unset (no value
// stored, or no bound), the number otherwise; 0 is none allowed.
func wireBound(b Bound) *int64 {
	if !b.Set {
		return nil
	}
	n := b.N
	return &n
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
			// An unset ceiling (channels_per_member with no host flag)
			// bounds nothing; the schema's MaxPermissionLimitValue still does.
			if ceiling.Set && *c.Value > ceiling.N {
				return nil, &PermissionError{Err: ErrLimitAboveCeiling,
					Reason: fmt.Sprintf("%s can be at most %d on this server, its ceiling", l, ceiling.N)}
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
// the row, a clear deletes it. A clear of channels_per_member leaves the
// "no cap" record where there is one, so that database stays uncapped
// (D-B6-3).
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
