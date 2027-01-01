package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Dry runs of permission writes (Permissions V2 B7a, issue #3250;
// docs/design/permissions-v2/03-design.md §7 item 3, §13 finding 8;
// decision D-B7-3): PutPermissionsDry, SetVoiceAllowedDry and
// SetMayInviteDry. Each runs its write's own transaction function, with
// every check the real write makes (the writer re-read under the write lock,
// requirePermissionTx, the revision, the dependency and conflict checks, the
// B6 ceilings and profile expansion, the B5 ceiling reconcile), and then
// rolls the transaction back. So a refusal is the real write's refusal, and
// nothing a dry run did is ever committed: no cell, no audit row, no
// revision, no notice. The consequences are worked out inside that same
// transaction, from a snapshot taken before the write and one taken after
// it, the state the real write's effects read.

// errDryRunRollback ends a dry run's transaction: returned from inside it so
// withImmediateTx rolls back, and never returned to a caller.
var errDryRunRollback = errors.New("store: dry run: roll back")

// DryRunConsequences is what a dry run found, by principal id; the server
// adds live media (which only it knows) and builds the wire shape through
// People, which applies the caller's view.
type DryRunConsequences struct {
	// MemberLinks and MemberLinkMakers: open member links and personal
	// invites that stop working, and their distinct makers.
	MemberLinks      int
	MemberLinkMakers []int64
	// SignInLinks and SignInLinkMakers: live sign-in, reset and enrolment
	// links whose maker loses act_as_members, and their distinct makers.
	SignInLinks      int
	SignInLinkMakers []int64
	// LoseVoice, LoseShare, LoseCamera and DirectoryNarrowed: people who
	// stop holding use_voice, share_screen, use_camera and
	// see_member_directory.
	LoseVoice, LoseShare, LoseCamera, DirectoryNarrowed []int64
	// AgentGrants and GrantAgents: agent grants newly suspended over their
	// sponsor's ceiling, and the distinct agents.
	AgentGrants int
	GrantAgents []int64
	// Profile is the member profile label's move, or nil when it stays.
	Profile *schema.PermissionProfileChangeV1
	// Limits is each limit whose effective bound moves, in
	// schema.PermissionLimits order.
	Limits []schema.PermissionLimitConsequenceV1

	// visible is the caller's view, read before the write: the names of
	// the principals the caller may see now. Nobody else is named.
	visible map[int64]string
}

// People is ids as a consequence reports them: every id counted, and only
// those the caller may see now named (ADR-013 decision 9), in id order. ids
// may repeat; each principal counts once. At most
// schema.MaxPermissionConsequenceNamed are named, the lowest ids first; the
// rest are counted in Others, so an answer stays small on a large server.
func (c DryRunConsequences) People(ids []int64) schema.PermissionPeopleV1 {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	out := schema.PermissionPeopleV1{Count: len(ids), Named: []schema.PermissionPersonV1{}}
	for _, id := range ids {
		if name, ok := c.visible[id]; ok && len(out.Named) < schema.MaxPermissionConsequenceNamed {
			out.Named = append(out.Named, schema.PermissionPersonV1{ID: id, Name: name})
			continue
		}
		out.Others++
	}
	return out
}

// V1 is the consequences on the wire, without live media: the server fills
// VoiceSessionsEnded, SharesEnded and CamerasEnded from what it holds.
func (c DryRunConsequences) V1() schema.PermissionConsequencesV1 {
	limits := c.Limits
	if limits == nil {
		limits = []schema.PermissionLimitConsequenceV1{}
	}
	return schema.PermissionConsequencesV1{
		MemberLinksSuspended: schema.PermissionLinksConsequenceV1{Links: c.MemberLinks, Makers: c.People(c.MemberLinkMakers)},
		SignInLinksSuspended: schema.PermissionLinksConsequenceV1{Links: c.SignInLinks, Makers: c.People(c.SignInLinkMakers)},
		LoseVoice:            c.People(c.LoseVoice),
		LoseShare:            c.People(c.LoseShare),
		LoseCamera:           c.People(c.LoseCamera),
		VoiceSessionsEnded:   c.People(nil),
		SharesEnded:          c.People(nil),
		CamerasEnded:         c.People(nil),
		DirectoryNarrowed:    c.People(c.DirectoryNarrowed),
		AgentGrantsSuspended: schema.PermissionGrantsConsequenceV1{Grants: c.AgentGrants, Agents: c.People(c.GrantAgents)},
		Profile:              c.Profile,
		Limits:               limits,
	}
}

// dryRunHolds is what one person holds, of the permissions a consequence
// reports.
type dryRunHolds struct {
	voice, share, camera, directory bool
}

// dryRunSnapshot is the state a dry run compares, read inside its
// transaction.
type dryRunSnapshot struct {
	holds map[int64]dryRunHolds
	// memberLinks and signInLinks are the live links, by id, with their
	// maker: open, and the maker holds what the link stands on.
	memberLinks, signInLinks map[int64]int64
	// suspensions is every suspended agent grant, by agent and key.
	suspensions map[int64]map[string]bool
	limits      map[schema.PermissionLimit]Bound
	profile     schema.MemberProfile
}

// dryRunTx runs write inside tx, between two snapshots, and returns the
// consequences and errDryRunRollback, which rolls tx back; a refusal of
// write is returned as it is. callerID is whose view names people (0, no
// caller: nobody is named).
func (s *Store) dryRunTx(ctx context.Context, tx execer, callerID int64, now time.Time, write func() error) (DryRunConsequences, error) {
	visible, err := dryRunViewTx(ctx, tx, callerID)
	if err != nil {
		return DryRunConsequences{}, err
	}
	before, err := s.dryRunSnapshotTx(ctx, tx, now)
	if err != nil {
		return DryRunConsequences{}, err
	}
	if err := write(); err != nil {
		return DryRunConsequences{}, err
	}
	after, err := s.dryRunSnapshotTx(ctx, tx, now)
	if err != nil {
		return DryRunConsequences{}, err
	}
	c := diffDryRun(before, after)
	c.visible = visible
	return c, errDryRunRollback
}

// dryRunViewTx is the names of the principals callerID may see now, by the
// member directory's rule (knownPrincipalsSQL, listDirectoryTx): everyone
// listed for a holder of see_member_directory, else the people they may
// know. Hidden, disabled and guest principals are never named. Caller 0 sees
// nobody (fail closed).
func dryRunViewTx(ctx context.Context, tx execer, callerID int64) (map[int64]string, error) {
	out := map[int64]string{}
	if callerID == 0 {
		return out, nil
	}
	seeAll, err := permittedTx(ctx, tx, callerID, schema.PermSeeMemberDirectory)
	if err != nil {
		return nil, err
	}
	cond, args, _ := knownPrincipalsSQL(callerID, seeAll)
	rows, err := tx.QueryContext(ctx,
		`SELECT p.id, p.name FROM principals p
		 WHERE (`+cond+`)
		   AND ((`+memberPredicateSQL+`)
		        OR (p.kind = 'agent' AND p.disabled_at IS NULL AND p.hidden_at IS NULL))`, // #nosec G202 -- cond and the predicate are constants; every value is an argument
		args...)
	if err != nil {
		return nil, fmt.Errorf("store: dry run: read the caller's view: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, fmt.Errorf("store: dry run: read the caller's view: %w", err)
		}
		out[id] = name
	}
	return out, rows.Err()
}

// dryRunSnapshotTx reads the state a dry run compares.
func (s *Store) dryRunSnapshotTx(ctx context.Context, tx execer, now time.Time) (dryRunSnapshot, error) {
	snap := dryRunSnapshot{
		holds:       map[int64]dryRunHolds{},
		suspensions: map[int64]map[string]bool{},
		limits:      map[schema.PermissionLimit]Bound{},
	}
	d, err := readPermissionDocTx(ctx, tx)
	if err != nil {
		return snap, err
	}
	ids, err := queryIDs(ctx, tx, `SELECT id FROM principals WHERE kind = 'human' AND disabled_at IS NULL AND hidden_at IS NULL ORDER BY id`)
	if err != nil {
		return snap, err
	}
	for _, id := range ids {
		p, found, err := queryPrincipal(ctx, tx, id)
		if err != nil {
			return snap, err
		}
		if !found {
			continue
		}
		snap.holds[id] = dryRunHolds{
			voice:     principalHolds(p, d, schema.PermUseVoice),
			share:     principalHolds(p, d, schema.PermShareScreen),
			camera:    principalHolds(p, d, schema.PermUseCamera),
			directory: principalHolds(p, d, schema.PermSeeMemberDirectory),
		}
	}
	// A link stands while it is open and its maker holds what it stands on
	// now (makerRightsTx, makerMayActAsTx); an agent's grant counts, as
	// standingPermittedTx reads it. Each principal is read once, and every
	// answer is principalHolds under d, the document this snapshot read.
	makers := map[int64]*Principal{}
	standingHolds := func(id int64, perm schema.Permission) (bool, error) {
		p, ok := makers[id]
		if !ok {
			q, found, err := queryPrincipal(ctx, tx, id)
			if err != nil {
				return false, err
			}
			if found {
				if q, err = withAgentGrantTx(ctx, tx, q); err != nil {
					return false, err
				}
				p = &q
			}
			makers[id] = p
		}
		return p != nil && principalHolds(*p, d, perm), nil
	}
	live := func(query string, perm schema.Permission, args ...any) (map[int64]int64, error) {
		pairs, err := queryPairs(ctx, tx, query, args...)
		if err != nil {
			return nil, err
		}
		out := map[int64]int64{}
		for _, pr := range pairs {
			holds, err := standingHolds(pr[1], perm)
			if err != nil {
				return nil, err
			}
			if holds {
				out[pr[0]] = pr[1]
			}
		}
		return out, nil
	}
	// A member link or personal invite stands on its maker's
	// make_member_links (inviteRow.usable), except one minted from an
	// approved request, which stands on its approver's manage_members and
	// is still reported against its maker.
	if snap.memberLinks, err = live(
		`SELECT id, created_by FROM invites
		 WHERE (kind = 'personal' OR link = 'member') AND approved_by IS NULL
		   AND closed_at IS NULL AND expires_at > ? AND (max_uses IS NULL OR uses < max_uses)
		 ORDER BY id`, schema.PermMakeMemberLinks, now.UnixMilli()); err != nil {
		return snap, err
	}
	approved, err := queryTriples(ctx, tx,
		`SELECT id, created_by, approved_by FROM invites
		 WHERE link = 'member' AND approved_by IS NOT NULL
		   AND closed_at IS NULL AND expires_at > ? AND (max_uses IS NULL OR uses < max_uses)
		 ORDER BY id`, now.UnixMilli())
	if err != nil {
		return snap, err
	}
	for _, tr := range approved {
		holds, err := standingHolds(tr[2], schema.PermManageMembers)
		if err != nil {
			return snap, err
		}
		if holds {
			snap.memberLinks[tr[0]] = tr[1]
		}
	}
	if snap.signInLinks, err = live(
		`SELECT l.id, l.created_by FROM sign_in_links l JOIN principals p ON p.id = l.principal_id
		 WHERE l.used_at IS NULL AND l.closed_at IS NULL AND l.expires_at > ? AND l.auth_generation = p.auth_generation
		   AND l.purpose NOT IN (?, ?)
		 ORDER BY l.id`, schema.PermActAsMembers,
		now.UnixMilli(), string(schema.SignInLinkPurposeDevice), string(schema.SignInLinkPurposeConversion)); err != nil {
		return snap, err
	}
	if ok, err := tableExistsTx(ctx, tx, "agent_grant_suspensions"); err != nil {
		return snap, err
	} else if ok {
		rows, err := tx.QueryContext(ctx, "SELECT agent_id, grant_key FROM agent_grant_suspensions")
		if err != nil {
			return snap, fmt.Errorf("store: dry run: read suspended grants: %w", err)
		}
		for rows.Next() {
			var agent int64
			var key string
			if err := rows.Scan(&agent, &key); err != nil {
				_ = rows.Close()
				return snap, fmt.Errorf("store: dry run: read suspended grants: %w", err)
			}
			if snap.suspensions[agent] == nil {
				snap.suspensions[agent] = map[string]bool{}
			}
			snap.suspensions[agent][key] = true
		}
		if err := rows.Close(); err != nil {
			return snap, fmt.Errorf("store: dry run: read suspended grants: %w", err)
		}
		if err := rows.Err(); err != nil {
			return snap, fmt.Errorf("store: dry run: read suspended grants: %w", err)
		}
	}
	for _, l := range schema.PermissionLimits {
		b, err := s.effectiveLimitTx(ctx, tx, l)
		switch {
		case errors.Is(err, ErrLimitUnreadable):
			// What the server enforces for it: none allowed.
			b = BoundOf(0)
		case err != nil:
			return snap, err
		}
		snap.limits[l] = b
	}
	// The label, through the document's own read: reported, decided on by
	// nothing.
	doc, err := permissionsDocumentTx(ctx, tx)
	if err != nil {
		return snap, err
	}
	snap.profile = doc.Profile
	return snap, nil
}

// diffDryRun is what moved from before to after.
func diffDryRun(before, after dryRunSnapshot) DryRunConsequences {
	var c DryRunConsequences
	ids := make([]int64, 0, len(before.holds))
	for id := range before.holds {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		was, is := before.holds[id], after.holds[id]
		if was.voice && !is.voice {
			c.LoseVoice = append(c.LoseVoice, id)
		}
		if was.share && !is.share {
			c.LoseShare = append(c.LoseShare, id)
		}
		if was.camera && !is.camera {
			c.LoseCamera = append(c.LoseCamera, id)
		}
		if was.directory && !is.directory {
			c.DirectoryNarrowed = append(c.DirectoryNarrowed, id)
		}
	}
	stopped := func(was, is map[int64]int64) (n int, makers []int64) {
		for id, maker := range was {
			if _, ok := is[id]; ok {
				continue
			}
			n++
			makers = append(makers, maker)
		}
		return n, makers
	}
	c.MemberLinks, c.MemberLinkMakers = stopped(before.memberLinks, after.memberLinks)
	c.SignInLinks, c.SignInLinkMakers = stopped(before.signInLinks, after.signInLinks)
	for agent, keys := range after.suspensions {
		// Grants, not reasons: a voice_talk that loses the microphone, the
		// camera and the screen share at once is one (suspensionKey).
		newly := map[string]bool{}
		for k := range keys {
			if !before.suspensions[agent][k] {
				newly[grantOfKey(k)] = true
			}
		}
		if len(newly) > 0 {
			c.AgentGrants += len(newly)
			c.GrantAgents = append(c.GrantAgents, agent)
		}
	}
	if before.profile != after.profile {
		c.Profile = &schema.PermissionProfileChangeV1{From: before.profile, To: after.profile}
	}
	for _, l := range schema.PermissionLimits {
		old, cur := before.limits[l], after.limits[l]
		if old == cur {
			continue
		}
		c.Limits = append(c.Limits, schema.PermissionLimitConsequenceV1{Limit: l, Old: wireBound(old), New: wireBound(cur)})
	}
	return c
}

// queryIDs reads one integer column.
func queryIDs(ctx context.Context, tx execer, query string, args ...any) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: dry run: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: dry run: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// queryPairs reads two integer columns.
func queryPairs(ctx context.Context, tx execer, query string, args ...any) ([][2]int64, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: dry run: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out [][2]int64
	for rows.Next() {
		var pr [2]int64
		if err := rows.Scan(&pr[0], &pr[1]); err != nil {
			return nil, fmt.Errorf("store: dry run: %w", err)
		}
		out = append(out, pr)
	}
	return out, rows.Err()
}

// queryTriples reads three integer columns.
func queryTriples(ctx context.Context, tx execer, query string, args ...any) ([][3]int64, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: dry run: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out [][3]int64
	for rows.Next() {
		var tr [3]int64
		if err := rows.Scan(&tr[0], &tr[1], &tr[2]); err != nil {
			return nil, fmt.Errorf("store: dry run: %w", err)
		}
		out = append(out, tr)
	}
	return out, rows.Err()
}

// finishDryRun is a dry run's outcome as its caller returns it: the
// rollback is the success, and anything else the write's own refusal.
func finishDryRun(err error) error {
	if errors.Is(err, errDryRunRollback) {
		return nil
	}
	return err
}
