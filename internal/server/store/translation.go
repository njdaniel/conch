package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Chat translation's store (issue #2836, docs/design/chat-translation.md §4,
// §5.2; ADR-021): the server's provider state, people's preferences, and the
// two derived cache tables. What reads a message (the sources, the admission
// check, the conditional writes and the delivery check) is in audience.go,
// the one file that reads message rows, and for direct messages in
// dm_visibility.go.

// Audit actions of the translation settings. A translation itself is never
// audited (design §4.4): a row naming the reader would put reading on the log.
const (
	AuditTranslationProviderChanged = "translation_provider_changed"
	AuditTranslationSettingsChanged = "translation_settings_changed"
)

// TranslationTouchEvery is how often a cache row's last_read_at is moved when
// the row is used: at most once an hour, to spare writes (design §4.3).
const TranslationTouchEvery = time.Hour

// ErrTranslationConsentStale is SetTranslationPreferences' answer to an
// acknowledgement or opt-in that names a provider other than the current one.
var ErrTranslationConsentStale = errors.New("store: the consent names a provider that is not the current one")

// TranslationState is the server's provider state: the configured provider,
// its epoch, and the operator's two switches.
type TranslationState struct {
	ProviderID    string
	ProviderEpoch int64
	Enabled       bool
	HostedPrivate bool
}

// TranslationProviderChange is what ConfigureTranslationProvider did.
type TranslationProviderChange struct {
	State TranslationState
	// Changed is true when the provider was not the one stored: consents and
	// cache rows of every other provider were deleted and the epoch moved on.
	Changed bool
}

// TranslationStateNow returns the stored state, and false when no provider
// was ever configured.
func (s *Store) TranslationStateNow(ctx context.Context) (TranslationState, bool, error) {
	return translationStateTx(ctx, s.db)
}

func translationStateTx(ctx context.Context, q execer) (TranslationState, bool, error) {
	var st TranslationState
	err := q.QueryRowContext(ctx,
		`SELECT provider_id, provider_epoch, enabled, hosted_private FROM translation_state WHERE id = 1`).
		Scan(&st.ProviderID, &st.ProviderEpoch, &st.Enabled, &st.HostedPrivate)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return TranslationState{}, false, nil
	case err != nil:
		return TranslationState{}, false, fmt.Errorf("store: read translation state: %w", err)
	}
	return st, true, nil
}

// ConfigureTranslationProvider records providerID as the configured provider
// (ADR-021 Decision 3, design §4.5). When it is not the stored one, in one
// transaction it deletes every disclosure acknowledgement, hosted opt-in and
// row of either cache table whose provider id is not providerID, moves the
// persisted epoch on (from 1 on the first configuration), and audits the
// change; switching from A to B and back to A therefore starts from zero.
// The enabled switch is kept (on the first configuration it starts as
// enabled); hosted_private is set to hostedPrivate on every change. The
// same provider again changes nothing.
func (s *Store) ConfigureTranslationProvider(ctx context.Context, providerID string, enabled, hostedPrivate bool, now time.Time) (TranslationProviderChange, error) {
	if providerID == "" {
		return TranslationProviderChange{}, errors.New("store: a translation provider needs an id")
	}
	var out TranslationProviderChange
	err := s.withImmediateTx(ctx, func(tx execer) error {
		cur, found, err := translationStateTx(ctx, tx)
		if err != nil {
			return err
		}
		if found && cur.ProviderID == providerID {
			out = TranslationProviderChange{State: cur}
			return nil
		}
		next := TranslationState{ProviderID: providerID, ProviderEpoch: 1, Enabled: enabled, HostedPrivate: hostedPrivate}
		if found {
			// The operator's on/off switch is kept; hosted_private is
			// the new provider's own question, so it starts again from
			// the configured value: a private-channel allowance given to
			// one provider never carries over to another.
			next.ProviderEpoch, next.Enabled = cur.ProviderEpoch+1, cur.Enabled
		}
		for _, stmt := range []string{
			`UPDATE translation_preferences SET disclosure_ack_provider_id = NULL WHERE disclosure_ack_provider_id IS NOT NULL AND disclosure_ack_provider_id <> ?`,
			`UPDATE translation_preferences SET hosted_opt_in_provider_id = NULL WHERE hosted_opt_in_provider_id IS NOT NULL AND hosted_opt_in_provider_id <> ?`,
			`DELETE FROM translation_cache WHERE provider_id <> ?`,
			`DELETE FROM translation_detections WHERE provider_id <> ?`,
		} {
			if _, err := tx.ExecContext(ctx, stmt, providerID); err != nil {
				return fmt.Errorf("store: reset translations for a new provider: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO translation_state (id, provider_id, provider_epoch, enabled, hosted_private, updated_at)
			 VALUES (1, ?, ?, ?, ?, ?)
			 ON CONFLICT (id) DO UPDATE SET provider_id = excluded.provider_id, provider_epoch = excluded.provider_epoch, hosted_private = excluded.hosted_private, updated_at = excluded.updated_at`,
			next.ProviderID, next.ProviderEpoch, next.Enabled, next.HostedPrivate, now.UnixMilli()); err != nil {
			return fmt.Errorf("store: record the translation provider: %w", err)
		}
		out = TranslationProviderChange{State: next, Changed: true}
		return appendAuditEventTx(ctx, tx, "system", AuditTranslationProviderChanged, "server",
			fmt.Sprintf("provider=%s epoch=%d", providerID, next.ProviderEpoch), now)
	})
	if err != nil {
		return TranslationProviderChange{}, err
	}
	return out, nil
}

// SetTranslationSwitches replaces the operator's two switches and returns the
// state. callerID's change_server_settings is asked again under the write
// lock (0: authentication off). A change is audited as
// translation_settings_changed; a repeat writes nothing. changed reports
// whether enabled went from on to off, which ends every translation in
// flight (design §5.1).
func (s *Store) SetTranslationSwitches(ctx context.Context, actor string, callerID int64, enabled, hostedPrivate bool, now time.Time) (st TranslationState, turnedOff bool, err error) {
	err = s.withImmediateTx(ctx, func(tx execer) error {
		if callerID != 0 {
			held, err := permittedTx(ctx, tx, callerID, schema.PermChangeServerSettings)
			if err != nil {
				return err
			}
			if !held {
				return &PermissionError{Err: ErrPermissionDenied, Permission: schema.PermChangeServerSettings,
					Reason: "changing the translation settings needs change_server_settings"}
			}
		}
		cur, found, err := translationStateTx(ctx, tx)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("store: no translation provider is configured")
		}
		st = cur
		if cur.Enabled == enabled && cur.HostedPrivate == hostedPrivate {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE translation_state SET enabled = ?, hosted_private = ?, updated_at = ? WHERE id = 1`,
			enabled, hostedPrivate, now.UnixMilli()); err != nil {
			return fmt.Errorf("store: set the translation switches: %w", err)
		}
		turnedOff = cur.Enabled && !enabled
		st.Enabled, st.HostedPrivate = enabled, hostedPrivate
		return appendAuditEventTx(ctx, tx, actor, AuditTranslationSettingsChanged, "server",
			fmt.Sprintf("enabled=%t hosted_private=%t", enabled, hostedPrivate), now)
	})
	if err != nil {
		return TranslationState{}, false, err
	}
	return st, turnedOff, nil
}

// TranslationPreferences returns principalID's preference, the default when
// they have written none.
func (s *Store) TranslationPreferences(ctx context.Context, principalID int64) (schema.TranslationPreferencesV1, error) {
	return translationPreferencesTx(ctx, s.db, principalID)
}

func translationPreferencesTx(ctx context.Context, q execer, principalID int64) (schema.TranslationPreferencesV1, error) {
	var p schema.TranslationPreferencesV1
	var never string
	var ack, optIn sql.NullString
	err := q.QueryRowContext(ctx,
		`SELECT target, auto, never_translate, disclosure_ack_provider_id, hosted_opt_in_provider_id
		 FROM translation_preferences WHERE principal_id = ?`, principalID).Scan(&p.Target, &p.Auto, &never, &ack, &optIn)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return schema.DefaultTranslationPreferences(), nil
	case err != nil:
		return schema.TranslationPreferencesV1{}, fmt.Errorf("store: read the translation preference of %d: %w", principalID, err)
	}
	if err := json.Unmarshal([]byte(never), &p.NeverTranslate); err != nil {
		return schema.TranslationPreferencesV1{}, fmt.Errorf("store: the translation preference of %d: %w", principalID, err)
	}
	if len(p.NeverTranslate) == 0 {
		p.NeverTranslate = nil
	}
	p.DisclosureAckProviderID, p.HostedOptInProviderID = ack.String, optIn.String
	return p, nil
}

// SetTranslationPreferences replaces principalID's preference. An
// acknowledgement or opt-in must name the provider configured now, read in
// the same transaction (ErrTranslationConsentStale), so a consent given to a
// provider that has since changed is never stored. Not audited: it is the
// person's own.
func (s *Store) SetTranslationPreferences(ctx context.Context, principalID int64, p schema.TranslationPreferencesV1, now time.Time) error {
	if err := p.Validate(); err != nil {
		return err
	}
	never, err := json.Marshal(append([]string{}, p.NeverTranslate...))
	if err != nil {
		return err
	}
	return s.withImmediateTx(ctx, func(tx execer) error {
		st, found, err := translationStateTx(ctx, tx)
		if err != nil {
			return err
		}
		for _, id := range []string{p.DisclosureAckProviderID, p.HostedOptInProviderID} {
			if id != "" && (!found || id != st.ProviderID) {
				return ErrTranslationConsentStale
			}
		}
		_, err = tx.ExecContext(ctx,
			`INSERT INTO translation_preferences (principal_id, target, auto, never_translate, disclosure_ack_provider_id, hosted_opt_in_provider_id, updated_at)
			 VALUES (?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), ?)
			 ON CONFLICT (principal_id) DO UPDATE SET target = excluded.target, auto = excluded.auto,
			   never_translate = excluded.never_translate, disclosure_ack_provider_id = excluded.disclosure_ack_provider_id,
			   hosted_opt_in_provider_id = excluded.hosted_opt_in_provider_id, updated_at = excluded.updated_at`,
			principalID, p.Target, p.Auto, string(never), p.DisclosureAckProviderID, p.HostedOptInProviderID, now.UnixMilli())
		if err != nil {
			return fmt.Errorf("store: write the translation preference of %d: %w", principalID, err)
		}
		return nil
	})
}

// TranslationKey is one cache key (design §4.1). A detection's key is the
// same without Target.
type TranslationKey struct {
	Kind schema.TranslationMessageKind
	// MessageID is TranslationSource.CacheID: unique within Kind, and the id
	// the edit and removal triggers delete by.
	MessageID  int64
	Revision   int64
	Target     string
	ProviderID string
}

// TranslationOutcome is a recorded terminal outcome: a translation, or
// unsupported_language, or failed with its reason. ExpiresAt is set on a
// transient failure only.
type TranslationOutcome struct {
	State     schema.TranslationState
	Reason    schema.TranslationReason
	Parts     []schema.TranslationPartV1
	ExpiresAt time.Time
	CreatedAt time.Time
}

// TranslationDetection is a recorded detection.
type TranslationDetection struct {
	Lang       string
	Confidence int
}

// TranslationOutcomeFor returns the recorded outcome for key, and false when
// there is none or the one there has expired (a transient failure past its
// recovery window), which then counts as absent. A row used is touched, at
// most once an hour.
func (s *Store) TranslationOutcomeFor(ctx context.Context, key TranslationKey, now time.Time) (TranslationOutcome, bool, error) {
	var o TranslationOutcome
	var reason, parts sql.NullString
	var expires sql.NullInt64
	var created, read int64
	err := s.db.QueryRowContext(ctx,
		`SELECT state, reason, parts_json, expires_at, created_at, last_read_at FROM translation_cache
		 WHERE kind = ? AND message_id = ? AND revision = ? AND target_lang = ? AND provider_id = ?`,
		string(key.Kind), key.MessageID, key.Revision, key.Target, key.ProviderID).
		Scan(&o.State, &reason, &parts, &expires, &created, &read)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return TranslationOutcome{}, false, nil
	case err != nil:
		return TranslationOutcome{}, false, fmt.Errorf("store: read a translation: %w", err)
	}
	if expires.Valid {
		o.ExpiresAt = time.UnixMilli(expires.Int64)
		if !now.Before(o.ExpiresAt) {
			return TranslationOutcome{}, false, nil
		}
	}
	o.Reason = schema.TranslationReason(reason.String)
	o.CreatedAt = time.UnixMilli(created)
	if parts.Valid {
		if err := json.Unmarshal([]byte(parts.String), &o.Parts); err != nil {
			return TranslationOutcome{}, false, fmt.Errorf("store: a stored translation: %w", err)
		}
	}
	if now.UnixMilli()-read >= TranslationTouchEvery.Milliseconds() {
		if _, err := s.execWrite(ctx,
			`UPDATE translation_cache SET last_read_at = ? WHERE kind = ? AND message_id = ? AND revision = ? AND target_lang = ? AND provider_id = ?`,
			now.UnixMilli(), string(key.Kind), key.MessageID, key.Revision, key.Target, key.ProviderID); err != nil {
			return TranslationOutcome{}, false, fmt.Errorf("store: touch a translation: %w", err)
		}
	}
	return o, true, nil
}

// TranslationDetectionFor returns the recorded detection for key (its Target
// is ignored), touched as an outcome is.
func (s *Store) TranslationDetectionFor(ctx context.Context, key TranslationKey, now time.Time) (TranslationDetection, bool, error) {
	var d TranslationDetection
	var read int64
	err := s.db.QueryRowContext(ctx,
		`SELECT source_lang, confidence, last_read_at FROM translation_detections
		 WHERE kind = ? AND message_id = ? AND revision = ? AND provider_id = ?`,
		string(key.Kind), key.MessageID, key.Revision, key.ProviderID).Scan(&d.Lang, &d.Confidence, &read)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return TranslationDetection{}, false, nil
	case err != nil:
		return TranslationDetection{}, false, fmt.Errorf("store: read a detection: %w", err)
	}
	if now.UnixMilli()-read >= TranslationTouchEvery.Milliseconds() {
		if _, err := s.execWrite(ctx,
			`UPDATE translation_detections SET last_read_at = ? WHERE kind = ? AND message_id = ? AND revision = ? AND provider_id = ?`,
			now.UnixMilli(), string(key.Kind), key.MessageID, key.Revision, key.ProviderID); err != nil {
			return TranslationDetection{}, false, fmt.Errorf("store: touch a detection: %w", err)
		}
	}
	return d, true, nil
}

// TranslationSweep is what one sweep deleted.
type TranslationSweep struct {
	Aged, Expired, Evicted int64
}

// translationSweepBatch is the most rows one sweep transaction deletes: the
// sweep holds the write lock for one short batch at a time, never for the
// whole sweep (issue #2836 security review). A variable so a test can make
// it small.
var translationSweepBatch = 256

// translationSweepTx, when a test sets it, is told how many rows each sweep
// transaction deleted.
var translationSweepTx func(deleted int64)

// The size a row counts for in the cap, per table (design §4.3): a
// detection has no parts to measure and counts a fixed 128 bytes; a cache
// row counts its parts plus the same overhead.
const (
	translationCacheSizeExpr     = `COALESCE(length(parts_json), 0) + 128`
	translationDetectionSizeExpr = `128`
)

// SweepTranslations deletes rows of both tables unused for ttl (0: none by
// age), transient failures past their window, and then, while both tables
// together count more than maxBytes (0: no cap), the least recently used
// rows of either (design §4.3). Every step is a run of short transactions of
// at most translationSweepBatch rows; the size is measured once and what
// each batch deleted is subtracted from it, so no transaction re-reads the
// whole cache.
func (s *Store) SweepTranslations(ctx context.Context, now time.Time, ttl time.Duration, maxBytes int64) (TranslationSweep, error) {
	var out TranslationSweep
	if ttl > 0 {
		cutoff := now.Add(-ttl).UnixMilli()
		for {
			n, _, err := s.evictTranslationBatch(ctx, &cutoff)
			if err != nil {
				return out, err
			}
			out.Aged += n
			if n == 0 {
				break
			}
		}
	}
	for {
		var n int64
		err := s.withImmediateTx(ctx, func(tx execer) error {
			res, err := tx.ExecContext(ctx,
				`DELETE FROM translation_cache WHERE (kind, message_id, revision, target_lang, provider_id) IN (
				   SELECT kind, message_id, revision, target_lang, provider_id FROM translation_cache
				   WHERE expires_at IS NOT NULL AND expires_at <= ? LIMIT ?)`, now.UnixMilli(), translationSweepBatch)
			if err != nil {
				return fmt.Errorf("store: sweep expired translations: %w", err)
			}
			n, _ = res.RowsAffected()
			return nil
		})
		if err != nil {
			return out, err
		}
		if translationSweepTx != nil {
			translationSweepTx(n)
		}
		out.Expired += n
		if n == 0 {
			break
		}
	}
	if maxBytes <= 0 {
		return out, nil
	}
	size, err := translationBytesTx(ctx, s.db)
	if err != nil {
		return out, err
	}
	for size > maxBytes {
		n, freed, err := s.evictTranslationBatch(ctx, nil)
		if err != nil {
			return out, err
		}
		if n == 0 {
			break
		}
		out.Evicted += n
		size -= freed
	}
	return out, nil
}

// TranslationBytes is what both tables count for in the size cap.
func (s *Store) TranslationBytes(ctx context.Context) (int64, error) {
	return translationBytesTx(ctx, s.db)
}

func translationBytesTx(ctx context.Context, q execer) (int64, error) {
	var n int64
	err := q.QueryRowContext(ctx,
		`SELECT COALESCE((SELECT SUM(`+translationCacheSizeExpr+`) FROM translation_cache), 0)
		      + COALESCE((SELECT SUM(`+translationDetectionSizeExpr+`) FROM translation_detections), 0)`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("store: measure the translation cache: %w", err)
	}
	return n, nil
}

// evictTranslationBatch deletes, in one short transaction, at most
// translationSweepBatch of the least recently used rows across both tables,
// only those used before *before when it is set, and reports how many went
// and the bytes they counted for.
func (s *Store) evictTranslationBatch(ctx context.Context, before *int64) (rows, freed int64, err error) {
	filter, args := "1", []any{}
	if before != nil {
		filter, args = "last_read_at < ?", []any{*before}
	}
	err = s.withImmediateTx(ctx, func(tx execer) error {
		// The batch-th oldest use across both tables: LRU across them.
		var cutoff sql.NullInt64
		if err := tx.QueryRowContext(ctx,
			`SELECT MAX(last_read_at) FROM (SELECT last_read_at FROM (
			   SELECT last_read_at FROM translation_cache WHERE `+filter+`
			   UNION ALL SELECT last_read_at FROM translation_detections WHERE `+filter+`)
			 ORDER BY last_read_at ASC LIMIT ?)`, append(append(append([]any{}, args...), args...), translationSweepBatch)...).Scan(&cutoff); err != nil {
			return fmt.Errorf("store: find the oldest translations: %w", err)
		}
		if !cutoff.Valid {
			return nil
		}
		left := int64(translationSweepBatch)
		for _, t := range []struct{ table, key, size string }{
			{"translation_cache", "kind, message_id, revision, target_lang, provider_id", translationCacheSizeExpr},
			{"translation_detections", "kind, message_id, revision, provider_id", translationDetectionSizeExpr},
		} {
			if left == 0 {
				break
			}
			pick := `SELECT ` + t.key + `, ` + t.size + ` AS size FROM ` + t.table +
				` WHERE ` + filter + ` AND last_read_at <= ? ORDER BY last_read_at ASC LIMIT ?`
			pargs := append(append([]any{}, args...), cutoff.Int64, left)
			var n, bytes int64
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(size), 0) FROM (`+pick+`)`, pargs...).Scan(&n, &bytes); err != nil {
				return fmt.Errorf("store: measure a batch of %s: %w", t.table, err)
			}
			if n == 0 {
				continue
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+t.table+` WHERE (`+t.key+`) IN (SELECT `+t.key+` FROM (`+pick+`))`, pargs...); err != nil {
				return fmt.Errorf("store: evict from %s: %w", t.table, err)
			}
			rows, freed, left = rows+n, freed+bytes, left-n
		}
		return nil
	})
	if err == nil && translationSweepTx != nil {
		translationSweepTx(rows)
	}
	return rows, freed, err
}

// ClearTranslationCache deletes every row of both cache tables, in short
// batches: what a start with no provider does, so derived rows of a
// provider that was removed do not outlive it (they would otherwise never
// be swept). Preferences and the provider state are kept. With nothing
// stored it writes nothing.
func (s *Store) ClearTranslationCache(ctx context.Context) (int64, error) {
	var total int64
	for {
		var found int
		if err := s.db.QueryRowContext(ctx,
			`SELECT EXISTS (SELECT 1 FROM translation_cache) OR EXISTS (SELECT 1 FROM translation_detections)`).Scan(&found); err != nil {
			return total, fmt.Errorf("store: look for translations: %w", err)
		}
		if found == 0 {
			return total, nil
		}
		n, _, err := s.evictTranslationBatch(ctx, nil)
		if err != nil {
			return total, err
		}
		total += n
	}
}

// translationConsentTx reports whether principalID's acknowledgement names
// providerID (design §5.2) and, when hosted is true, whether their hosted
// opt-in does too.
func translationConsentTx(ctx context.Context, q execer, principalID int64, providerID string, hosted bool) (ack, optIn bool, err error) {
	p, err := translationPreferencesTx(ctx, q, principalID)
	if err != nil {
		return false, false, err
	}
	return p.DisclosureAckProviderID == providerID, hosted && p.HostedOptInProviderID == providerID, nil
}
