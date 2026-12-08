package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Avatars (issue #2596, docs/design/avatars.md §3.1, §3.6, §3.8). A
// principal may have one stored picture, a row of principal_avatars holding
// the re-encoded PNG itself. Only a person sets their own; they or a holder
// of manage_members remove it; it is served to whoever may learn the
// person's name, and to nobody else.

const (
	// AuditAvatarSet is a picture stored with a hash different from the one
	// before (or none): actor and subject the person, detail the computed
	// sha256, size, width and height. A replace with the same picture writes
	// nothing.
	AuditAvatarSet = "avatar_set"
	// AuditAvatarRemoved is a picture deleted: actor the caller, subject the
	// person, detail empty when they removed their own and moderation=true
	// when someone else did. Removing nothing writes nothing.
	AuditAvatarRemoved = "avatar_removed"
	// AuditAvatarSetAttempted is an upload let past the limits: actor and
	// subject the person, no detail. BeginAvatarAttempt writes it before the
	// body is read, in the transaction that checked the limits, so every
	// upload the server spends work on counts toward the attempt limit
	// (whatever becomes of it: stored, unchanged, refused, interrupted or
	// abandoned), concurrent uploads cannot pass the limit together, and
	// the count holds across restarts.
	AuditAvatarSetAttempted = "avatar_set_attempted"
	// AuditAvatarSetRefused is an upload refused after it was counted: for
	// its content (invalid), its size (too_large), a decode that ran out of
	// time (timeout), a full decoder (busy) or a body that did not arrive
	// (interrupted). Actor and subject the person, detail the reason only.
	AuditAvatarSetRefused = "avatar_set_refused"
)

// The reasons an avatar_set_refused row gives.
const (
	AvatarRefusedInvalid     = "invalid"
	AvatarRefusedTooLarge    = "too_large"
	AvatarRefusedTimeout     = "timeout"
	AvatarRefusedBusy        = "busy"
	AvatarRefusedInterrupted = "interrupted"
)

// AvatarWindow is the period the avatar limits count over.
const AvatarWindow = RenameWindow

// ErrAvatarNotFound is every absence and every refusal of an avatar read:
// no such principal, one outside the base set (an agent, a guest, disabled,
// hidden), no picture, or one the viewer may not see. The route answers one
// byte-identical 404 for all of them.
var ErrAvatarNotFound = errors.New("store: avatar not found")

// ErrAvatarNotAllowed is a set for a principal that cannot have a picture: an
// agent, a guest, a disabled or a hidden principal (avatars.md §3.2, O7).
var ErrAvatarNotAllowed = errors.New("store: this principal cannot have an avatar")

// ErrAvatarLimited is the error SetAvatar and BeginAvatarAttempt return, as an
// *AvatarLimitedError, when the person has used up their sets or attempts.
var ErrAvatarLimited = errors.New("store: too many avatar changes")

// AvatarLimitedError says when the person may try again.
type AvatarLimitedError struct {
	Until time.Time
}

func (e *AvatarLimitedError) Error() string {
	return fmt.Sprintf("store: too many avatar changes; the next is allowed at %s", e.Until.UTC().Format(time.RFC3339))
}

func (e *AvatarLimitedError) Is(target error) bool { return target == ErrAvatarLimited }

// AvatarLimits bound a person's own avatar writes in an AvatarWindow. A zero
// field is no limit.
type AvatarLimits struct {
	// Sets is how many stored changes (avatar_set) may succeed.
	Sets int
	// Attempts is how many uploads may be begun (avatar_set_attempted).
	Attempts int
}

// Avatar is a stored picture.
type Avatar struct {
	PrincipalID int64
	SHA256      string
	MediaType   string
	Width       int
	Height      int
	Size        int64
	Bytes       []byte
	CreatedAt   time.Time
}

// AvatarRendition is what SetAvatar stores: the re-encoded bytes and what
// the server computed of them.
type AvatarRendition struct {
	SHA256 string
	Width  int
	Height int
	Bytes  []byte
}

// SetAvatarResult is what a set did. Changed is false when the stored hash
// was already the rendition's: nothing was written, audited or counted.
type SetAvatarResult struct {
	Avatar  Avatar
	Changed bool
}

// avatarHashSQL is the avatar_sha256 a document naming the principals row
// aliased p carries: the stored hash while p is in the avatar base set (a
// human member: enabled, not hidden, not a guest; memberPredicateSQL), and
// NULL otherwise, so a hash is never shown for a picture the read route
// would refuse. Every naming read (the directory, channel members, channel
// authors, whoami) selects it, so they cannot disagree.
const avatarHashSQL = `(SELECT pa.sha256 FROM principal_avatars pa WHERE pa.principal_id = p.id AND ` + memberPredicateSQL + `)`

func (s *Store) takeAvatarAttemptSlot(ctx context.Context) error {
	// A burst of attempts can exhaust SQLite's busy timeout. Queue the
	// limit checks and refusal audits before they acquire connections.
	select {
	case s.avatarAttemptSlot <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// BeginAvatarAttempt counts one upload of principalID's own picture
// against lim, in one IMMEDIATE transaction: when the person's sets or
// attempts in the window ending at now already reach lim it returns an
// *AvatarLimitedError and writes nothing; otherwise it appends
// avatar_set_attempted. The route calls it before it reads the body or
// waits for a decode slot, so an upload past the limit costs no read and no
// decode, and every one that costs either is counted.
func (s *Store) BeginAvatarAttempt(ctx context.Context, principalID int64, lim AvatarLimits, now time.Time) error {
	if err := s.takeAvatarAttemptSlot(ctx); err != nil {
		return err
	}
	defer func() { <-s.avatarAttemptSlot }()
	now = now.Truncate(time.Millisecond)
	return s.withImmediateTx(ctx, func(tx execer) error {
		if err := avatarLimitTx(ctx, tx, principalID, lim, now); err != nil {
			return err
		}
		return appendAuditEventTx(ctx, tx, principalActor(principalID), AuditAvatarSetAttempted, principalActor(principalID), "", now)
	})
}

// avatarLimitTx is the limit rule of avatars.md §3.8, counted from audit
// rows (windowFullTx, as renames are), so it needs no state of its own and
// survives a restart.
func avatarLimitTx(ctx context.Context, tx execer, id int64, lim AvatarLimits, now time.Time) error {
	var until time.Time
	for _, c := range []struct {
		limit   int
		actions []string
	}{
		{lim.Sets, []string{AuditAvatarSet}},
		{lim.Attempts, []string{AuditAvatarSetAttempted}},
	} {
		if c.limit <= 0 {
			continue
		}
		free, full, err := windowFullTx(ctx, tx, principalActor(id), c.actions, c.limit, now)
		if err != nil {
			return fmt.Errorf("store: count avatar changes of principal %d: %w", id, err)
		}
		if full && free.After(until) {
			until = free
		}
	}
	if until.IsZero() {
		return nil
	}
	return &AvatarLimitedError{Until: until}
}

// RecordAvatarRefused appends an avatar_set_refused row for principalID's
// own upload, refused for reason (one of the AvatarRefused* constants). It
// carries the reason only: no filename, bytes, declared type or address. The
// attempt was counted when it began; this row says what became of it.
func (s *Store) RecordAvatarRefused(ctx context.Context, principalID int64, reason string, now time.Time) error {
	if err := s.takeAvatarAttemptSlot(ctx); err != nil {
		return err
	}
	defer func() { <-s.avatarAttemptSlot }()
	_, err := s.AppendAuditEventAt(ctx, principalActor(principalID), AuditAvatarSetRefused, principalActor(principalID),
		"reason="+reason, now.Truncate(time.Millisecond))
	return err
}

// SetAvatar stores r as principalID's picture, in one IMMEDIATE transaction
// with its audit row. The principal must be in the avatar base set
// (ErrAvatarNotAllowed otherwise; ErrPrincipalNotFound for no principal).
// When the stored hash is already r's, nothing is written and the result is
// unchanged: a replace with the same picture writes and signals nothing
// (its attempt was counted when it began). Otherwise lim.Sets is checked
// again under the write lock, so two uploads begun together cannot both
// pass it, the row is replaced, and avatar_set is appended. lim.Attempts is
// not asked here: BeginAvatarAttempt counted this upload already. Only a person sets their own, so the
// actor is always the subject.
func (s *Store) SetAvatar(ctx context.Context, principalID int64, r AvatarRendition, lim AvatarLimits, now time.Time) (SetAvatarResult, error) {
	now = now.Truncate(time.Millisecond)
	var out SetAvatarResult
	err := s.withImmediateTx(ctx, func(tx execer) error {
		out = SetAvatarResult{}
		p, err := principalByIDTx(ctx, tx, principalID)
		if err != nil {
			return err
		}
		if !avatarBaseSet(p) {
			return ErrAvatarNotAllowed
		}
		current, found, err := avatarRowTx(ctx, tx, principalID, false)
		if err != nil {
			return err
		}
		if found && current.SHA256 == r.SHA256 {
			out.Avatar = current
			return nil
		}
		if err := avatarLimitTx(ctx, tx, principalID, AvatarLimits{Sets: lim.Sets}, now); err != nil {
			return err
		}
		a := Avatar{PrincipalID: principalID, SHA256: r.SHA256, MediaType: schema.AvatarMediaType,
			Width: r.Width, Height: r.Height, Size: int64(len(r.Bytes)), CreatedAt: now}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR REPLACE INTO principal_avatars (principal_id, sha256, media_type, width, height, size, bytes, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			a.PrincipalID, a.SHA256, a.MediaType, a.Width, a.Height, a.Size, r.Bytes, now.UnixMilli()); err != nil {
			return fmt.Errorf("store: set avatar of principal %d: %w", principalID, err)
		}
		if err := appendAuditEventTx(ctx, tx, principalActor(principalID), AuditAvatarSet, principalActor(principalID),
			fmt.Sprintf("sha256=%s size=%d width=%d height=%d", a.SHA256, a.Size, a.Width, a.Height), now); err != nil {
			return err
		}
		out = SetAvatarResult{Avatar: a, Changed: true}
		return nil
	})
	if err != nil {
		return SetAvatarResult{}, err
	}
	return out, nil
}

// avatarBaseSet reports whether p may have a picture: a human, enabled, not
// hidden, not a guest (memberPredicateSQL's rule, for a row already read).
func avatarBaseSet(p Principal) bool {
	return p.Kind == PrincipalHuman && p.DisabledAt == nil && p.HiddenAt == nil && !p.guestTarget()
}

// RemoveAvatar deletes principalID's picture as actorID, in one IMMEDIATE
// transaction (avatars.md §3.5). The standing is decided here, under the
// write lock (selfOrAdministratorTx): anyone removes their own; removing
// someone else's needs manage_members now (ErrManageMembersRequired, decided
// before the target is read) and is refused on an owner to a non-owner
// (ErrOwnerProtected). An unknown principal, an agent and a guest are one
// ErrPrincipalNotFound. Nothing to remove is removed = false, with no audit
// row; a removal appends avatar_removed, moderation=true when the actor is
// not the subject. actorID 0 (the system) administers.
func (s *Store) RemoveAvatar(ctx context.Context, actor string, actorID, principalID int64, now time.Time) (removed bool, err error) {
	now = now.Truncate(time.Millisecond)
	err = s.withImmediateTx(ctx, func(tx execer) error {
		removed = false
		if _, err := selfOrAdministratorTx(ctx, tx, actorID, principalID); err != nil {
			return err
		}
		p, err := principalByIDTx(ctx, tx, principalID)
		if err != nil {
			return err
		}
		if p.Kind != PrincipalHuman || p.guestTarget() {
			return fmt.Errorf("store: remove avatar of principal %d: %w", principalID, ErrPrincipalNotFound)
		}
		if actorID != principalID {
			forbid, err := forbidOwnerTx(ctx, tx, actor, false)
			if err != nil {
				return err
			}
			if err := ownerProtectedTx(ctx, tx, principalID, forbid); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM principal_avatars WHERE principal_id = ?", principalID)
		if err != nil {
			return fmt.Errorf("store: remove avatar of principal %d: %w", principalID, err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		detail := ""
		if actorID != principalID {
			detail = "moderation=true"
		}
		if err := appendAuditEventTx(ctx, tx, actor, AuditAvatarRemoved, principalActor(principalID), detail, now); err != nil {
			return err
		}
		removed = true
		return nil
	})
	return removed, err
}

// AvatarFor returns targetID's picture for viewerID to see, or
// ErrAvatarNotFound for every absence and refusal alike: the target is
// outside the base set, has no picture, or is one viewerID may not see by
// avatarVisibleTx. One read-only transaction answers both the rule and the
// bytes, so they cannot come from two moments.
func (s *Store) AvatarFor(ctx context.Context, viewerID, targetID int64) (Avatar, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Avatar{}, fmt.Errorf("store: avatar: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	seeAll, err := permittedTx(ctx, tx, viewerID, schema.PermSeeMemberDirectory)
	if err != nil {
		return Avatar{}, err
	}
	visible, err := avatarVisibleTx(ctx, tx, viewerID, targetID, seeAll)
	if err != nil {
		return Avatar{}, err
	}
	if !visible {
		return Avatar{}, ErrAvatarNotFound
	}
	a, found, err := avatarRowTx(ctx, tx, targetID, true)
	if err != nil {
		return Avatar{}, err
	}
	if !found {
		return Avatar{}, ErrAvatarNotFound
	}
	return a, nil
}

// avatarVisibleTx reports whether viewerID may see targetID's picture
// (avatars.md §3.6): exactly when they could learn its name. The target must
// be in the base set (memberPredicateSQL); then the viewer may know it by the
// directory's one predicate (knownPrincipalsSQL: see_member_directory, self,
// a shared channel, their own joiner), or it authored a message the viewer
// may read, in a channel the viewer is in, by messageVisible (the authors
// route's rule, community-model §13.5, and AuthorReaders' inverse). It
// reads whether, not what: the row is read separately.
func avatarVisibleTx(ctx context.Context, tx execer, viewerID, targetID int64, seeAll bool) (bool, error) {
	cond, args, _ := knownPrincipalsSQL(viewerID, seeAll)
	authored, authoredArgs := authoredReadableSQL(viewerID)
	q := `SELECT EXISTS (SELECT 1 FROM principals p
		 WHERE p.id = ? AND (` + memberPredicateSQL + `)
		   AND ((` + cond + `) OR ` + authored + `))`
	all := append(append([]any{targetID}, args...), authoredArgs...)
	var ok bool
	if err := tx.QueryRowContext(ctx, q, all...).Scan(&ok); err != nil {
		return false, fmt.Errorf("store: avatar of %d visible to %d: %w", targetID, viewerID, err)
	}
	return ok, nil
}

// avatarRowTx reads principalID's stored picture, with its bytes when
// withBytes is set.
func avatarRowTx(ctx context.Context, tx execer, principalID int64, withBytes bool) (Avatar, bool, error) {
	query := "SELECT sha256, media_type, width, height, size, created_at, x'' FROM principal_avatars WHERE principal_id = ?"
	if withBytes {
		query = "SELECT sha256, media_type, width, height, size, created_at, bytes FROM principal_avatars WHERE principal_id = ?"
	}
	a := Avatar{PrincipalID: principalID}
	var created int64
	err := tx.QueryRowContext(ctx, query, principalID).Scan(&a.SHA256, &a.MediaType, &a.Width, &a.Height, &a.Size, &created, &a.Bytes)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Avatar{}, false, nil
	case err != nil:
		return Avatar{}, false, fmt.Errorf("store: read avatar of principal %d: %w", principalID, err)
	}
	a.CreatedAt = time.UnixMilli(created)
	return a, true, nil
}

// AvatarHash is principalID's avatar_sha256 as a naming document carries it
// (avatarHashSQL): "" when it has none or is outside the base set. It is for
// whoami, the caller's own.
func (s *Store) AvatarHash(ctx context.Context, principalID int64) (string, error) {
	var sha sql.NullString
	err := s.db.QueryRowContext(ctx, "SELECT "+avatarHashSQL+" FROM principals p WHERE p.id = ?", principalID).Scan(&sha) // #nosec G202 -- a constant fragment
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("store: avatar hash of principal %d: %w", principalID, err)
	}
	return sha.String, nil
}

// deleteAvatarTx drops principalID's picture with no audit row of its own:
// a hide does it, and the hide's own row records the hide (avatars.md §3.1).
func deleteAvatarTx(ctx context.Context, tx execer, principalID int64) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM principal_avatars WHERE principal_id = ?", principalID); err != nil {
		return fmt.Errorf("store: drop avatar of principal %d: %w", principalID, err)
	}
	return nil
}
