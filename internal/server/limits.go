package server

import (
	"context"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The host layer of the limits block (Permissions V2 B6, issue #3156;
// docs/design/permissions-v2/04-multi-community.md §5.4 and §6 rule 3).
// Host flags are ceilings: the server reads them here, once, and hands them
// to the store (store.SetLimitCeilings), whose one read function per limit
// (internal/server/store/limits.go) takes the smaller of the owner's stored
// value and the ceiling. No handler reads Config.InviteAllowance, the
// invite limiter's per-person create burst or a compiled bound directly;
// TestLimitReadsGoThroughTheirFunction pins it.

// limitCeilings is the host layer: --invite-allowance for the member link
// allowance (unset, the compiled bound); the invite limiter's per-person
// create burst for links per hour (defaultCreatePerPrincipal, or the test
// relax flag's); the compiled bound for channels per day, which has no
// flag; and --channels-per-member for the lifetime channel cap (issue
// #3157), which has no compiled bound: unset, nothing bounds it; and the
// four --temporary-room* flags for the temporary-room quotas (issue #3233),
// each unset meaning its compiled bound.
func (s *Server) limitCeilings() store.LimitCeilings {
	return store.LimitCeilings{
		schema.LimitMemberLinkAllowance: s.cfg.InviteAllowance,
		schema.LimitMemberLinksPerHour:  store.BoundOf(int64(s.inviteLimits.limits.createPerPrincipal.burst)),
		schema.LimitChannelsPerMember:   s.cfg.ChannelsPerMember,

		schema.LimitTemporaryRoomsOwnedPerPerson:  s.cfg.TemporaryRoomsOwnedPerPerson,
		schema.LimitTemporaryRoomCreationsPerHour: s.cfg.TemporaryRoomCreationsPerHour,
		schema.LimitTemporaryRoomsAtOnce:          s.cfg.TemporaryRoomsAtOnce,
		schema.LimitTemporaryRoomMaxCapacity:      s.cfg.TemporaryRoomMaxCapacity,
	}
}

// memberLinksPerHour is the effective member links per hour for the invite
// limiter: the limit's one read (store.MemberLinksPerHour).
func (s *Server) memberLinksPerHour(ctx context.Context) (int, error) {
	return s.store.MemberLinksPerHour(ctx)
}
