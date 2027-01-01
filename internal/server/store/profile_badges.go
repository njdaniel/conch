package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/njdaniel/conch/internal/server/names"
	"github.com/njdaniel/conch/pkg/schema"
)

// Profile badges (issue #3790, docs/design/profile-badges.md): small emblems
// that a holder of manage_members makes and gives to a person or an agent. A
// badge gives no rights. Nothing outside this file reads or writes its two
// tables, except the reads of a member list, through profileBadgesSQL, and a
// hide, through deleteProfileBadgesTx: TestProfileBadgesDecideNothing fails on
// any other use, so no permission check can come to depend on a badge.

// Audit actions written by profile badges (design §6). Doing something that
// changes nothing writes none of them.
const (
	// AuditBadgeCreated is a badge made: subject badge:<id>, detail its name,
	// icon and colour.
	AuditBadgeCreated = "badge_created"
	// AuditBadgeChanged is a badge's name, icon or colour changed: subject
	// badge:<id>, detail what changed, from and to.
	AuditBadgeChanged = "badge_changed"
	// AuditBadgeDeleted is a badge deleted, and so taken off everyone: subject
	// badge:<id>, detail its name and how many held it.
	AuditBadgeDeleted = "badge_deleted"
	// AuditBadgeGiven is a badge given: subject the wearer, detail badge=<id>.
	AuditBadgeGiven = "badge_given"
	// AuditBadgeRemoved is a badge taken off: subject the wearer, detail
	// badge=<id>, and self=true when the wearer did it.
	AuditBadgeRemoved = "badge_removed"
)

var (
	// ErrBadgeNotFound is a badge id nothing has.
	ErrBadgeNotFound = errors.New("store: badge not found")
	// ErrBadgeNameTaken is a badge name that is, or looks like, another
	// badge's.
	ErrBadgeNameTaken = errors.New("store: another badge has this name, or one that looks like it")
	// ErrBadgeNameReserved is the error for a badge name that holds a word
	// that sounds like authority. It comes as a *BadgeNameReservedError.
	ErrBadgeNameReserved = errors.New("store: badge name is reserved")
	// ErrTooManyBadges is the 51st badge of the server, or the 11th of one
	// wearer. ErrTooManyWorn, which matches it, is the second.
	ErrTooManyBadges = errors.New("store: too many badges")
	ErrTooManyWorn   = fmt.Errorf("%w on one wearer", ErrTooManyBadges)
)

// BadgeNameReservedError says which word a refused badge name holds.
type BadgeNameReservedError struct{ Word string }

func (e *BadgeNameReservedError) Error() string {
	return fmt.Sprintf("%v: it reads as %q", ErrBadgeNameReserved, e.Word)
}

func (e *BadgeNameReservedError) Is(target error) bool { return target == ErrBadgeNameReserved }

// profileBadgesMigration is the migration profile_badges. The name keys are
// names.KeysOf's, unique each, as principals' are. AUTOINCREMENT keeps a
// deleted badge's id from being used again: the audit trail names badges by
// id, and a page that is still open may. The id of a principal_badges row is
// the order badges were given in, which a clock cannot be.
var profileBadgesMigration = []string{
	`CREATE TABLE profile_badges (
		id            INTEGER PRIMARY KEY AUTOINCREMENT,
		name          TEXT    NOT NULL,
		name_folded   TEXT    NOT NULL UNIQUE CHECK (name_folded <> ''),
		name_skeletal TEXT    NOT NULL UNIQUE CHECK (name_skeletal <> ''),
		icon          TEXT    NOT NULL,
		colour        TEXT    NOT NULL,
		created_at    INTEGER NOT NULL
	)`,
	`CREATE TABLE principal_badges (
		id           INTEGER PRIMARY KEY,
		principal_id INTEGER NOT NULL REFERENCES principals (id),
		badge_id     INTEGER NOT NULL REFERENCES profile_badges (id),
		given_by     INTEGER REFERENCES principals (id),
		given_at     INTEGER NOT NULL,
		UNIQUE (principal_id, badge_id)
	)`,
	`CREATE INDEX principal_badges_by_badge ON principal_badges (badge_id)`,
}

// wearsInListsSQL is whose badges anyone is sent, as a condition on a
// principals row aliased p: a member or an agent, enabled and not hidden,
// which is who the directory lists. A disabled account keeps its badges and
// shows none (design §7); a guest has none.
const wearsInListsSQL = `((` + memberPredicateSQL + `) OR (p.kind = 'agent' AND p.disabled_at IS NULL AND p.hidden_at IS NULL))`

// profileBadgesSQL is the badges a document naming the principals row aliased
// p carries: a JSON array, newest first, and NULL when there are none to show.
// It is part of the statement that lists the row, so whoever does not get the
// row does not get the badges. The directory, the channel member list and
// WornBadges are its only readers. A statement that holds it fails when a badge
// can't be read, so nothing that decides or writes may: channelMemberTx and
// ListChannelMembersBare do without.
const profileBadgesSQL = `(SELECT CASE WHEN COUNT(*) = 0 THEN NULL ELSE
	json_group_array(json_object('id', b.id, 'name', b.name, 'icon', b.icon, 'colour', b.colour) ORDER BY pb.id DESC) END
	FROM principal_badges pb JOIN profile_badges b ON b.id = pb.badge_id
	WHERE pb.principal_id = p.id AND ` + wearsInListsSQL + `)`

// profileBadgesOf reads a profileBadgesSQL column. The newest badge is the one
// beside the name (design §4).
func profileBadgesOf(column sql.NullString) ([]schema.ProfileBadgeV1, error) {
	if !column.Valid {
		return nil, nil
	}
	var badges []schema.ProfileBadgeV1
	if err := json.Unmarshal([]byte(column.String), &badges); err != nil {
		return nil, fmt.Errorf("store: read profile badges: %w", err)
	}
	if len(badges) > 0 {
		badges[0].Beside = true
	}
	return badges, nil
}

// WornBadges is what the rows of a member list show principalID wearing, for
// an answer that holds one such row. It is read after the write that the answer
// is about: a badge can't make an add or a join fail.
func (s *Store) WornBadges(ctx context.Context, principalID int64) ([]schema.ProfileBadgeV1, error) {
	var worn sql.NullString
	if err := s.db.QueryRowContext(ctx,
		"SELECT "+profileBadgesSQL+" FROM principals p WHERE p.id = ?", principalID).Scan(&worn); err != nil { // #nosec G202 -- a constant fragment
		return nil, fmt.Errorf("store: badges of principal %d: %w", principalID, err)
	}
	return profileBadgesOf(worn)
}

// BadgeWatch is who is owed the directory signal after a badge changed for
// everyone who wears it: the viewers who may know at least one wearer whose
// badges show. A badge nobody shows is owed to nobody.
type BadgeWatch struct {
	// Worn is whether any member list changed.
	Worn bool
	// Everyone is that every member knows every wearer; IDs is then empty.
	Everyone bool
	IDs      []int64
}

// badgeWatchTx reads the watch of badgeID. A delete asks before it deletes.
func badgeWatchTx(ctx context.Context, tx execer, badgeID int64) (BadgeWatch, error) {
	var w BadgeWatch
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM principal_badges pb JOIN principals p ON p.id = pb.principal_id
		 WHERE pb.badge_id = ? AND `+wearsInListsSQL+`)`, badgeID).Scan(&w.Worn); err != nil { // #nosec G202 -- a constant fragment
		return BadgeWatch{}, fmt.Errorf("store: wearers of badge %d: %w", badgeID, err)
	}
	if !w.Worn {
		return w, nil
	}
	d, err := readPermissionDocTx(ctx, tx)
	if err != nil {
		return BadgeWatch{}, err
	}
	if w.Everyone = d.roleHolds(schema.PermissionRoleMember, schema.PermSeeMemberDirectory); w.Everyone {
		return w, nil
	}
	w.IDs, err = idsTx(ctx, tx,
		`SELECT v.id FROM principals v
		 WHERE v.kind = 'human' AND v.disabled_at IS NULL AND v.hidden_at IS NULL
		   AND (v.role = 'operator' OR v.owner = 1
		        OR EXISTS (SELECT 1 FROM principal_badges pb JOIN principals p ON p.id = pb.principal_id
		                   WHERE pb.badge_id = ? AND `+wearsInListsSQL+` AND `+knowsCond("v.id")+`))
		 ORDER BY v.id`, badgeID) // #nosec G202 -- constant fragments of wearsInListsSQL and knowsCond
	if err != nil {
		return BadgeWatch{}, fmt.Errorf("store: who knows a wearer of badge %d: %w", badgeID, err)
	}
	return w, nil
}

// ListProfileBadges returns every badge, by id, each with how many hold it, a
// disabled account among them. Badge names can be private ("Belgium trip"), so
// the caller must hold manage_members; the route's class decides it.
func (s *Store) ListProfileBadges(ctx context.Context) ([]schema.ProfileBadgeEntryV1, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT b.id, b.name, b.icon, b.colour, (SELECT COUNT(*) FROM principal_badges pb WHERE pb.badge_id = b.id)
		 FROM profile_badges b ORDER BY b.id`)
	if err != nil {
		return nil, fmt.Errorf("store: list profile badges: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []schema.ProfileBadgeEntryV1{}
	for rows.Next() {
		var b schema.ProfileBadgeEntryV1
		if err := rows.Scan(&b.ID, &b.Name, &b.Icon, &b.Colour, &b.Holders); err != nil {
			return nil, fmt.Errorf("store: list profile badges: %w", err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list profile badges: %w", err)
	}
	return out, nil
}

// CreateProfileBadge makes a badge, in one IMMEDIATE transaction with its
// audit row. The actor must hold manage_members now (*PermissionError). req
// must already be valid (schema.ProfileBadgeRequestV1.Validate); the store
// decides what needs its data or the look-alike tables: a reserved word
// (ErrBadgeNameReserved), a name another badge has or looks like
// (ErrBadgeNameTaken) and schema.MaxProfileBadges (ErrTooManyBadges).
func (s *Store) CreateProfileBadge(ctx context.Context, actor string, req schema.ProfileBadgeRequestV1, now time.Time) (schema.ProfileBadgeV1, error) {
	now = now.Truncate(time.Millisecond)
	var out schema.ProfileBadgeV1
	err := s.withImmediateTx(ctx, func(tx execer) error {
		out = schema.ProfileBadgeV1{}
		if err := requireActorPermissionTx(ctx, tx, actor, schema.PermManageMembers); err != nil {
			return err
		}
		keys, err := badgeNameTx(ctx, tx, req.Name, 0)
		if err != nil {
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM profile_badges").Scan(&n); err != nil {
			return fmt.Errorf("store: count profile badges: %w", err)
		}
		if n >= schema.MaxProfileBadges {
			return ErrTooManyBadges
		}
		res, err := tx.ExecContext(ctx,
			"INSERT INTO profile_badges (name, name_folded, name_skeletal, icon, colour, created_at) VALUES (?, ?, ?, ?, ?, ?)",
			req.Name, keys.Folded, keys.Skeletal, string(req.Icon), string(req.Colour), now.UnixMilli())
		if err != nil {
			return fmt.Errorf("store: create profile badge: %w", err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("store: create profile badge: %w", err)
		}
		out = schema.ProfileBadgeV1{ID: id, Name: req.Name, Icon: req.Icon, Colour: req.Colour}
		return appendAuditEventTx(ctx, tx, actor, AuditBadgeCreated, badgeSubject(id),
			fmt.Sprintf("name=%q icon=%s colour=%s", req.Name, req.Icon, req.Colour), now)
	})
	if err != nil {
		return schema.ProfileBadgeV1{}, err
	}
	return out, nil
}

// ChangeProfileBadge replaces a badge's name, icon and colour, with
// CreateProfileBadge's rules. The badge's own name is no clash, and a name that
// stays is not asked about reserved words again. When nothing changes, nothing
// is written and changed is false. watch is who is owed a signal.
func (s *Store) ChangeProfileBadge(ctx context.Context, actor string, id int64, req schema.ProfileBadgeRequestV1, now time.Time) (out schema.ProfileBadgeV1, watch BadgeWatch, changed bool, err error) {
	now = now.Truncate(time.Millisecond)
	err = s.withImmediateTx(ctx, func(tx execer) error {
		out, watch, changed = schema.ProfileBadgeV1{}, BadgeWatch{}, false
		if err := requireActorPermissionTx(ctx, tx, actor, schema.PermManageMembers); err != nil {
			return err
		}
		old, err := profileBadgeTx(ctx, tx, id)
		if err != nil {
			return err
		}
		out = schema.ProfileBadgeV1{ID: id, Name: req.Name, Icon: req.Icon, Colour: req.Colour}
		if out == old {
			return nil
		}
		keys := names.KeysOf(req.Name)
		var detail []string
		if req.Name != old.Name {
			if keys, err = badgeNameTx(ctx, tx, req.Name, id); err != nil {
				return err
			}
			detail = append(detail, fmt.Sprintf("name_from=%q name_to=%q", old.Name, req.Name))
		}
		if req.Icon != old.Icon {
			detail = append(detail, fmt.Sprintf("icon_from=%s icon_to=%s", old.Icon, req.Icon))
		}
		if req.Colour != old.Colour {
			detail = append(detail, fmt.Sprintf("colour_from=%s colour_to=%s", old.Colour, req.Colour))
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE profile_badges SET name = ?, name_folded = ?, name_skeletal = ?, icon = ?, colour = ? WHERE id = ?",
			req.Name, keys.Folded, keys.Skeletal, string(req.Icon), string(req.Colour), id); err != nil {
			return fmt.Errorf("store: change profile badge %d: %w", id, err)
		}
		if watch, err = badgeWatchTx(ctx, tx, id); err != nil {
			return err
		}
		changed = true
		return appendAuditEventTx(ctx, tx, actor, AuditBadgeChanged, badgeSubject(id), strings.Join(detail, " "), now)
	})
	if err != nil {
		return schema.ProfileBadgeV1{}, BadgeWatch{}, false, err
	}
	return out, watch, changed, nil
}

// DeleteProfileBadge deletes a badge and takes it off everyone, in one
// IMMEDIATE transaction with one audit row: the wearers get none of their own.
// The actor must hold manage_members now. An unknown id is ErrBadgeNotFound.
func (s *Store) DeleteProfileBadge(ctx context.Context, actor string, id int64, now time.Time) (BadgeWatch, error) {
	now = now.Truncate(time.Millisecond)
	var watch BadgeWatch
	err := s.withImmediateTx(ctx, func(tx execer) error {
		watch = BadgeWatch{}
		if err := requireActorPermissionTx(ctx, tx, actor, schema.PermManageMembers); err != nil {
			return err
		}
		b, err := profileBadgeTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if watch, err = badgeWatchTx(ctx, tx, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM principal_badges WHERE badge_id = ?", id)
		if err != nil {
			return fmt.Errorf("store: take profile badge %d off everyone: %w", id, err)
		}
		holders, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: take profile badge %d off everyone: %w", id, err)
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM profile_badges WHERE id = ?", id); err != nil {
			return fmt.Errorf("store: delete profile badge %d: %w", id, err)
		}
		return appendAuditEventTx(ctx, tx, actor, AuditBadgeDeleted, badgeSubject(id),
			fmt.Sprintf("name=%q holders=%d", b.Name, holders), now)
	})
	if err != nil {
		return BadgeWatch{}, err
	}
	return watch, nil
}

// GiveProfileBadge gives badgeID to principalID as actorID, in one IMMEDIATE
// transaction with its audit row. The actor must hold manage_members now, and
// only an owner gives one to an owner (ErrOwnerProtected). A guest and a
// hidden account are ErrPrincipalNotFound, as an id nobody has is; a disabled
// account may be given one, which shows when it is enabled. A badge already
// worn changes nothing. visible is whether a member list changed.
func (s *Store) GiveProfileBadge(ctx context.Context, actor string, actorID, principalID, badgeID int64, now time.Time) (visible bool, err error) {
	now = now.Truncate(time.Millisecond)
	err = s.withImmediateTx(ctx, func(tx execer) error {
		visible = false
		if err := requireActorPermissionTx(ctx, tx, actor, schema.PermManageMembers); err != nil {
			return err
		}
		p, err := principalByIDTx(ctx, tx, principalID)
		if err != nil {
			return err
		}
		if p.guestTarget() || p.HiddenAt != nil {
			return fmt.Errorf("store: give a badge to principal %d: %w", principalID, ErrPrincipalNotFound)
		}
		if err := badgeOwnerRuleTx(ctx, tx, actor, principalID); err != nil {
			return err
		}
		if _, err := profileBadgeTx(ctx, tx, badgeID); err != nil {
			return err
		}
		var worn int
		var has bool
		if err := tx.QueryRowContext(ctx,
			"SELECT COUNT(*), COALESCE(MAX(badge_id = ?), 0) FROM principal_badges WHERE principal_id = ?", badgeID, principalID).Scan(&worn, &has); err != nil {
			return fmt.Errorf("store: count badges of principal %d: %w", principalID, err)
		}
		if has {
			return nil
		}
		if worn >= schema.MaxProfileBadgesPerPrincipal {
			return ErrTooManyWorn
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO principal_badges (principal_id, badge_id, given_by, given_at) VALUES (?, ?, ?, ?)",
			principalID, badgeID, nullableID(actorID), now.UnixMilli()); err != nil {
			return fmt.Errorf("store: give badge %d to principal %d: %w", badgeID, principalID, err)
		}
		visible = p.DisabledAt == nil
		return appendAuditEventTx(ctx, tx, actor, AuditBadgeGiven, principalActor(principalID), badgeDetail(badgeID), now)
	})
	return visible && err == nil, err
}

// RemoveProfileBadge takes badgeID off principalID as actorID, in one IMMEDIATE
// transaction with its audit row. A person takes off their own; taking one off
// somebody else needs manage_members now (ErrManageMembersRequired), and an
// owner's only an owner takes off (ErrOwnerProtected). A badge that is not worn,
// or that does not exist, changes nothing and is no error: a member who tries
// ids must not learn which badges there are. visible is whether a member list
// changed.
func (s *Store) RemoveProfileBadge(ctx context.Context, actor string, actorID, principalID, badgeID int64, now time.Time) (visible bool, err error) {
	now = now.Truncate(time.Millisecond)
	self := actorID == principalID
	err = s.withImmediateTx(ctx, func(tx execer) error {
		visible = false
		administers, err := selfOrAdministratorTx(ctx, tx, actorID, principalID)
		if err != nil {
			return err
		}
		p, err := principalByIDTx(ctx, tx, principalID)
		if err != nil {
			return err
		}
		// The route refuses an agent and a guest; the store does not take
		// its word for it.
		if self && !administers && (p.Kind != PrincipalHuman || p.guestTarget() || p.DisabledAt != nil) {
			return ErrManageMembersRequired
		}
		if !self {
			if err := badgeOwnerRuleTx(ctx, tx, actor, principalID); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx,
			"DELETE FROM principal_badges WHERE principal_id = ? AND badge_id = ?", principalID, badgeID)
		if err != nil {
			return fmt.Errorf("store: take badge %d off principal %d: %w", badgeID, principalID, err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		visible = p.DisabledAt == nil
		detail := badgeDetail(badgeID)
		if self {
			detail += " self=true"
		}
		return appendAuditEventTx(ctx, tx, actor, AuditBadgeRemoved, principalActor(principalID), detail, now)
	})
	return visible && err == nil, err
}

// deleteProfileBadgesTx takes every badge off principalID with no audit row of
// its own: a hide does it, and the hide's own row records the hide (design §7).
func deleteProfileBadgesTx(ctx context.Context, tx execer, principalID int64) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM principal_badges WHERE principal_id = ?", principalID); err != nil {
		return fmt.Errorf("store: take every badge off principal %d: %w", principalID, err)
	}
	return nil
}

// badgeOwnerRuleTx refuses an actor who is not an owner when the wearer is
// one, by the marks as the transaction reads them.
func badgeOwnerRuleTx(ctx context.Context, tx execer, actor string, principalID int64) error {
	forbid, err := forbidOwnerTx(ctx, tx, actor, false)
	if err != nil {
		return err
	}
	return ownerProtectedTx(ctx, tx, principalID, forbid)
}

// profileBadgeTx reads badge id.
func profileBadgeTx(ctx context.Context, tx execer, id int64) (schema.ProfileBadgeV1, error) {
	b := schema.ProfileBadgeV1{ID: id}
	err := tx.QueryRowContext(ctx, "SELECT name, icon, colour FROM profile_badges WHERE id = ?", id).Scan(&b.Name, &b.Icon, &b.Colour)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return schema.ProfileBadgeV1{}, ErrBadgeNotFound
	case err != nil:
		return schema.ProfileBadgeV1{}, fmt.Errorf("store: read profile badge %d: %w", id, err)
	}
	return b, nil
}

// badgeNameTx decides the rules of a badge's name that schema cannot, for the
// badge self (0 for a new one), and returns its keys.
func badgeNameTx(ctx context.Context, tx execer, name string, self int64) (names.Keys, error) {
	if word := names.AuthorityWord(name); word != "" {
		return names.Keys{}, &BadgeNameReservedError{Word: word}
	}
	keys := names.KeysOf(name)
	if keys.Empty() {
		return names.Keys{}, ErrNameInvalid
	}
	var taken bool
	if err := tx.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM profile_badges WHERE (name_folded = ? OR name_skeletal = ?) AND id <> ?)",
		keys.Folded, keys.Skeletal, self).Scan(&taken); err != nil {
		return names.Keys{}, fmt.Errorf("store: check badge name: %w", err)
	}
	if taken {
		return names.Keys{}, ErrBadgeNameTaken
	}
	return keys, nil
}

func badgeSubject(id int64) string { return fmt.Sprintf("badge:%d", id) }

func badgeDetail(id int64) string { return fmt.Sprintf("badge=%d", id) }
