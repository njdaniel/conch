package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// The limits block (Permissions V2 B6, issue #3156): each limit's layers are
// normalised (0 is none allowed, absent the default, unreadable refuses) and
// the smaller of the stored value and the host's ceiling is enforced.

// storeLimit writes l's stored value directly, as a row a PUT may refuse to
// write (above the ceiling) or one that cannot be read.
func (f *inviteFixture) storeLimit(l schema.PermissionLimit, value any) {
	f.t.Helper()
	if _, err := f.s.db.ExecContext(f.ctx,
		`INSERT INTO permission_limits (name, value, set_by, set_at) VALUES (?, ?, 'system', 0)
		 ON CONFLICT (name) DO UPDATE SET value = excluded.value`, string(l), value); err != nil {
		f.t.Fatal(err)
	}
}

// putLimits is the owner's PUT /v1/permissions with limits at the current
// revision.
func (f *inviteFixture) putLimits(cs ...schema.PermissionLimitChangeV1) (PermissionsWrite, error) {
	f.t.Helper()
	doc, err := f.s.Permissions(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	return f.s.PutPermissions(f.ctx, principalActor(f.op.ID), f.op.ID,
		schema.PutPermissionsRequestV1{Revision: doc.Revision, Limits: cs}, f.now)
}

func setLimit(l schema.PermissionLimit, v int64) schema.PermissionLimitChangeV1 {
	return schema.PermissionLimitChangeV1{Limit: l, Value: &v}
}

func clearLimit(l schema.PermissionLimit) schema.PermissionLimitChangeV1 {
	return schema.PermissionLimitChangeV1{Limit: l, Clear: true}
}

// enforced is how many acts l lets alice do before it refuses: links held
// open, channels created; for the hourly bound, the store's answer, which
// the server's limiter enforces (internal/server/limits_test.go).
func (f *inviteFixture) enforced(l schema.PermissionLimit, most int) (int, error) {
	f.t.Helper()
	switch l {
	case schema.LimitMemberLinkAllowance:
		for n := 0; n <= most; n++ {
			_, err := f.createLink(f.alice, memberLink())
			if errors.Is(err, ErrInviteAllowanceExceeded) {
				return n, nil
			}
			if err != nil {
				return n, err
			}
		}
	case schema.LimitChannelsPerDay:
		// The lifetime cap out of the way: on a new database its default
		// equals this one's, and it answers first (#3157).
		f.storeLimit(schema.LimitChannelsPerMember, int64(1000))
		for n := 0; n <= most; n++ {
			_, err := f.s.CreateChannelV1(f.ctx, ChannelCreate{CallerID: f.alice.ID, Name: fmt.Sprintf("made-%d", n),
				Visibility: schema.ChannelPublic, Attempts: 1000}, f.now)
			var limited *RenameLimitedError
			if errors.As(err, &limited) {
				return n, nil
			}
			if err != nil {
				return n, err
			}
		}
	case schema.LimitMemberLinksPerHour:
		return f.s.MemberLinksPerHour(f.ctx)
	case schema.LimitChannelsPerMember:
		// A day apart, so channels_per_day never answers first.
		for n := 0; n <= most; n++ {
			_, err := f.s.CreateChannelV1(f.ctx, ChannelCreate{CallerID: f.alice.ID, Name: fmt.Sprintf("kept-%d", n),
				Visibility: schema.ChannelPublic, Attempts: 1000}, f.now.Add(time.Duration(n)*25*time.Hour))
			var capped *ChannelCapError
			if errors.As(err, &capped) {
				return n, nil
			}
			if err != nil {
				return n, err
			}
		}
	default:
		// The temporary-room limits: what the store answers a write that asks
		// (CreateTemporaryRoom's tests are where they bound a room).
		read, ok := f.roomLimits()[l]
		if !ok {
			f.t.Fatalf("no enforcement of %s", l)
		}
		n := 0
		return n, f.s.withImmediateTx(f.ctx, func(tx execer) (err error) {
			n, err = read(f.ctx, tx)
			return err
		})
	}
	return most + 1, nil
}

// roomLimits is each temporary-room limit's one read function.
func (f *inviteFixture) roomLimits() map[schema.PermissionLimit]func(context.Context, execer) (int, error) {
	return map[schema.PermissionLimit]func(context.Context, execer) (int, error){
		schema.LimitTemporaryRoomsOwnedPerPerson:  f.s.temporaryRoomsOwnedPerPersonTx,
		schema.LimitTemporaryRoomCreationsPerHour: f.s.temporaryRoomCreationsPerHourTx,
		schema.LimitTemporaryRoomsAtOnce:          f.s.temporaryRoomsAtOnceTx,
		schema.LimitTemporaryRoomMaxCapacity:      f.s.temporaryRoomMaxCapacityTx,
	}
}

// roomDefaults are the temporary-room limits' own defaults (D-B3-2), spelled
// out: neither the host's flag nor an upgrade moves them.
var roomDefaults = map[schema.PermissionLimit]int64{
	schema.LimitTemporaryRoomsOwnedPerPerson:  1,
	schema.LimitTemporaryRoomCreationsPerHour: 6,
	schema.LimitTemporaryRoomsAtOnce:          20,
	schema.LimitTemporaryRoomMaxCapacity:      25,
}

// TestTemporaryRoomLimits is each temporary-room limit under a host flag
// above its default, and with none: absent reads the default and not the
// flag, 0 is none allowed at either layer, the smaller of the stored value
// and the ceiling binds, and the owner's write stops at the ceiling.
func TestTemporaryRoomLimits(t *testing.T) {
	if len(roomDefaults) != len(schema.TemporaryRoomLimits) {
		t.Fatalf("defaults for %d limits, want %d", len(roomDefaults), len(schema.TemporaryRoomLimits))
	}
	for l, def := range roomDefaults {
		raised := BoundOf(def + 10)
		for _, tt := range []struct {
			name    string
			host    Bound
			set     *int64 // the owner's write; nil for none
			refused bool
			want    int64
			ceiling int64
		}{
			{"absent, no flag", Bound{}, nil, false, def, def},
			{"absent, a higher flag", raised, nil, false, def, def + 10},
			{"absent, a lower flag", BoundOf(def - 1), nil, false, def - 1, def - 1},
			{"absent, a flag of 0", BoundOf(0), nil, false, 0, 0},
			{"0", raised, ptr64(0), false, 0, def + 10},
			{"the ceiling", raised, ptr64(def + 10), false, def + 10, def + 10},
			{"the ceiling + 1", raised, ptr64(def + 11), true, def, def + 10},
			{"the default + 1, no flag", Bound{}, ptr64(def + 1), true, def, def},
		} {
			t.Run(string(l)+"/"+tt.name, func(t *testing.T) {
				f := newInviteFixture(t)
				f.s.SetLimitCeilings(LimitCeilings{l: tt.host})
				if tt.set != nil {
					if _, err := f.putLimits(setLimit(l, *tt.set)); errors.Is(err, ErrLimitAboveCeiling) != tt.refused || (err != nil && !tt.refused) {
						t.Fatalf("set %d: %v, want refused %v", *tt.set, err, tt.refused)
					}
				}
				if got, err := f.enforced(l, 0); err != nil || int64(got) != tt.want {
					t.Errorf("reads %d (%v), want %d", got, err, tt.want)
				}
				block, err := f.s.PermissionLimits(f.ctx)
				if err != nil {
					t.Fatal(err)
				}
				i := slices.IndexFunc(block, func(v schema.PermissionLimitV1) bool { return v.Limit == l })
				if i < 0 || !isN(block[i].Default, def) || !isN(block[i].Effective, tt.want) || !isN(block[i].Ceiling, tt.ceiling) {
					t.Errorf("block %+v, want default %d, effective %d, ceiling %d", block, def, tt.want, tt.ceiling)
				}
			})
		}
	}
	// The shared read refuses a limit that is not one of the four.
	f := newInviteFixture(t)
	if err := f.s.withImmediateTx(f.ctx, func(tx execer) error {
		_, err := f.s.temporaryRoomCeilingTx(f.ctx, tx, schema.LimitChannelsPerDay)
		return err
	}); !errors.Is(err, ErrLimitUnreadable) {
		t.Errorf("temporaryRoomCeilingTx(channels_per_day) = %v, want ErrLimitUnreadable", err)
	}
}

// TestLimitZeroAndAbsent is finding 9's table for every limit: absent reads
// the default, 0 is none allowed, a value at or under the ceiling is itself,
// and one above it (stored behind the PUT's back, or left by a ceiling
// lowered since) is the ceiling.
func TestLimitZeroAndAbsent(t *testing.T) {
	const ceiling = 4
	for _, l := range schema.PermissionLimits {
		// A limit's default is its ceiling, but for the lifetime channel cap
		// (#3157) and the temporary-room limits (#3233), whose defaults are
		// their own. The ceiling binds a default above it.
		wantDefault := int64(ceiling)
		if l == schema.LimitChannelsPerMember {
			wantDefault = DefaultChannelsPerMember
		} else if d, ok := roomDefaults[l]; ok {
			wantDefault = d
		}
		for _, tt := range []struct {
			name   string
			stored any // nil: no row
			want   int
		}{
			{"absent", nil, int(min(wantDefault, ceiling))},
			{"0 is none allowed", int64(0), 0},
			{"1", int64(1), 1},
			{"the default", int64(ceiling), ceiling},
			{"the ceiling", int64(ceiling), ceiling},
			{"above the ceiling", int64(ceiling + 1), ceiling},
		} {
			t.Run(string(l)+"/"+tt.name, func(t *testing.T) {
				f := newInviteFixture(t)
				f.s.SetLimitCeilings(LimitCeilings{l: BoundOf(ceiling)})
				if tt.stored != nil {
					f.storeLimit(l, tt.stored)
				}
				got, err := f.enforced(l, ceiling+2)
				if err != nil || got != tt.want {
					t.Fatalf("enforced %d (%v), want %d", got, err, tt.want)
				}
				block, err := f.s.PermissionLimits(f.ctx)
				if err != nil {
					t.Fatal(err)
				}
				for _, v := range block {
					if v.Limit != l {
						continue
					}
					if !isN(v.Effective, int64(tt.want)) || !isN(v.Default, wantDefault) || !isN(v.Ceiling, ceiling) {
						t.Errorf("block entry %+v, want effective %d, default %d and ceiling %d", v, tt.want, wantDefault, ceiling)
					}
					if (v.Value != nil) != (tt.stored != nil) {
						t.Errorf("block value %v, want stored %v", v.Value, tt.stored)
					}
				}
			})
		}
	}
}

// isN reports whether a block field is present and n.
func isN(p *int64, n int64) bool { return p != nil && *p == n }

// A host ceiling of 0 is none allowed too, and an unset one is the compiled
// bound: what each limit was before the block. The lifetime channel cap has
// no compiled bound: unset, a new database reads its default.
func TestLimitHostLayer(t *testing.T) {
	for _, tt := range []struct {
		name  string
		host  Bound
		limit schema.PermissionLimit
		want  int
	}{
		{"allowance unset", Bound{}, schema.LimitMemberLinkAllowance, DefaultPersonalInviteAllowance},
		{"allowance 0", BoundOf(0), schema.LimitMemberLinkAllowance, 0},
		{"per hour unset", Bound{}, schema.LimitMemberLinksPerHour, DefaultMemberLinksPerHour},
		{"per hour 0", BoundOf(0), schema.LimitMemberLinksPerHour, 0},
		{"per day unset", Bound{}, schema.LimitChannelsPerDay, DefaultChannelsPerDay},
		{"per day 0", BoundOf(0), schema.LimitChannelsPerDay, 0},
		{"per member unset", Bound{}, schema.LimitChannelsPerMember, DefaultChannelsPerMember},
		{"per member 0", BoundOf(0), schema.LimitChannelsPerMember, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newInviteFixture(t)
			f.s.SetLimitCeilings(LimitCeilings{tt.limit: tt.host})
			if got, err := f.enforced(tt.limit, DefaultMemberLinksPerHour+1); err != nil || got != tt.want {
				t.Errorf("enforced %d (%v), want %d", got, err, tt.want)
			}
		})
	}
}

// The host ceiling wins over a stored value above it, and a write above it
// is refused for the owner too, writing nothing; at the ceiling is allowed.
func TestLimitCeiling(t *testing.T) {
	f := newInviteFixture(t)
	f.s.SetLimitCeilings(LimitCeilings{schema.LimitMemberLinkAllowance: BoundOf(5)})
	if _, err := f.putLimits(setLimit(schema.LimitMemberLinkAllowance, 4)); err != nil {
		t.Fatal(err)
	}
	// The host lowers the flag below what the owner stored: the flag wins.
	f.s.SetLimitCeilings(LimitCeilings{schema.LimitMemberLinkAllowance: BoundOf(2)})
	if got, err := f.enforced(schema.LimitMemberLinkAllowance, 6); err != nil || got != 2 {
		t.Fatalf("enforced %d (%v), want the flag's 2", got, err)
	}
	before := f.s.mustRevision(t)
	_, err := f.putLimits(setLimit(schema.LimitMemberLinkAllowance, 3))
	var perr *PermissionError
	if !errors.Is(err, ErrLimitAboveCeiling) || !errors.As(err, &perr) || !strings.Contains(perr.Reason, "at most 2") {
		t.Fatalf("raise above the ceiling: error = %v, want ErrLimitAboveCeiling naming 2", err)
	}
	if after := f.s.mustRevision(t); after != before {
		t.Errorf("a refused write moved the revision %d -> %d", before, after)
	}
	if _, err := f.putLimits(setLimit(schema.LimitMemberLinkAllowance, 2)); err != nil {
		t.Errorf("set at the ceiling: %v", err)
	}
}

func (s *Store) mustRevision(t *testing.T) int64 {
	t.Helper()
	doc, err := s.Permissions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return doc.Revision
}

// A stored value that cannot be read refuses the act it bounds; the block
// shows it as enforced, effective 0, and the owner can write over it.
func TestLimitUnreadable(t *testing.T) {
	for _, l := range schema.PermissionLimits {
		for _, bad := range []any{"five", int64(-1), 2.5} {
			t.Run(fmt.Sprintf("%s/%v", l, bad), func(t *testing.T) {
				f := newInviteFixture(t)
				f.storeLimit(l, bad)
				if _, err := f.enforced(l, 1); !errors.Is(err, ErrLimitUnreadable) {
					t.Fatalf("act under an unreadable %s: error = %v, want ErrLimitUnreadable", l, err)
				}
				block, err := f.s.PermissionLimits(f.ctx)
				if err != nil {
					t.Fatal(err)
				}
				for _, v := range block {
					if v.Limit == l && (!isN(v.Effective, 0) || v.Value != nil) {
						t.Errorf("block entry %+v, want effective 0 and no value", v)
					}
				}
				out, err := f.putLimits(clearLimit(l))
				if err != nil || len(out.Limits) != 1 || !out.Limits[0].Old.Set || out.Limits[0].Old.N >= 0 {
					t.Fatalf("clearing the unreadable value: %+v, %v", out.Limits, err)
				}
				if ev, _ := lastPermissionsChanged(t, f.s); !strings.Contains(ev.Detail, "limit."+string(l)+"=unreadable->default") {
					t.Errorf("audit detail %q, want the repair", ev.Detail)
				}
				if _, err := f.enforced(l, 1); err != nil {
					t.Errorf("after the repair: %v", err)
				}
			})
		}
	}
}

// Lowering, clearing and a write that changes nothing, through the store's
// PutPermissions: the revision moves only on a change, one
// permissions_changed row says what changed, and the guard is the
// document's (a member without change_server_settings is refused).
func TestPutPermissionsLimits(t *testing.T) {
	f := newInviteFixture(t)
	start := f.s.mustRevision(t)
	out, err := f.putLimits(setLimit(schema.LimitMemberLinkAllowance, 2), setLimit(schema.LimitChannelsPerDay, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Limits) != 2 || len(out.Changes) != 0 || out.Document.Revision != start+1 {
		t.Fatalf("write = %+v, want two limits and the next revision", out)
	}
	ev, n := lastPermissionsChanged(t, f.s)
	want := fmt.Sprintf("revision=%d;limit.member_link_allowance=default->2;limit.channels_per_day=default->0", start+1)
	if ev.Detail != want || ev.Actor != principalActor(f.op.ID) {
		t.Errorf("audit %q by %s, want %q by the owner", ev.Detail, ev.Actor, want)
	}
	// The same values again: no change, no row, the same revision.
	out, err = f.putLimits(setLimit(schema.LimitMemberLinkAllowance, 2))
	if err != nil || len(out.Limits) != 0 || out.Document.Revision != start+1 {
		t.Fatalf("no-op write = %+v, %v", out, err)
	}
	if _, again := lastPermissionsChanged(t, f.s); again != n {
		t.Errorf("a no-op write appended a row (%d -> %d)", n, again)
	}
	// Clearing reads the default again.
	if _, err := f.putLimits(clearLimit(schema.LimitChannelsPerDay)); err != nil {
		t.Fatal(err)
	}
	if ev, _ := lastPermissionsChanged(t, f.s); !strings.HasSuffix(ev.Detail, "limit.channels_per_day=0->default") {
		t.Errorf("clear audit %q", ev.Detail)
	}
	var rows int
	if err := f.s.db.QueryRowContext(f.ctx, `SELECT COUNT(*) FROM permission_limits`).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("stored rows = %d (%v), want only the allowance", rows, err)
	}
	// The guard: a member does not write the document.
	_, err = f.s.PutPermissions(f.ctx, principalActor(f.alice.ID), f.alice.ID,
		schema.PutPermissionsRequestV1{Revision: f.s.mustRevision(t), Limits: []schema.PermissionLimitChangeV1{setLimit(schema.LimitChannelsPerDay, 1)}}, f.now)
	if !errors.Is(err, ErrPermissionDenied) {
		t.Errorf("a member's write: error = %v, want ErrPermissionDenied", err)
	}
	// A stale revision is refused as for cells.
	_, err = f.s.PutPermissions(f.ctx, principalActor(f.op.ID), f.op.ID,
		schema.PutPermissionsRequestV1{Revision: start, Limits: []schema.PermissionLimitChangeV1{setLimit(schema.LimitChannelsPerDay, 1)}}, f.now)
	if !errors.Is(err, ErrPermissionsStale) {
		t.Errorf("a stale write: error = %v, want ErrPermissionsStale", err)
	}
}

// The migration stores no limit: a new database, and so an upgraded one,
// has no row, and every limit answers what it did before the block. The
// lifetime channel cap, new in #3157, reads its default of 10 on a new
// database (its upgrade is TestChannelCapMigration's).
func TestLimitsMigrationStoresNothing(t *testing.T) {
	f := newInviteFixture(t)
	var rows int
	if err := f.s.db.QueryRowContext(f.ctx, `SELECT COUNT(*) FROM permission_limits`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("rows after migrating = %d (%v), want 0", rows, err)
	}
	block, err := f.s.PermissionLimits(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[schema.PermissionLimit]int64{
		schema.LimitMemberLinkAllowance: 5, schema.LimitMemberLinksPerHour: 20, schema.LimitChannelsPerDay: 10,
		schema.LimitChannelsPerMember: 10,
	}
	for l, def := range roomDefaults {
		want[l] = def
	}
	if len(block) != len(want) {
		t.Fatalf("block = %+v", block)
	}
	for _, v := range block {
		if v.Value != nil || !isN(v.Effective, want[v.Limit]) || !isN(v.Default, want[v.Limit]) {
			t.Errorf("%+v, want no value and %d, the bound before B6", v, want[v.Limit])
		}
	}
}
