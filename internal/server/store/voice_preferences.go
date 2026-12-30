package store

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Personal voice preferences (issue #2630,
// docs/design/voice-control-plane.md §14). A row (owner, participant) says
// how loud the participant plays for the owner, zero being a mute. It is the
// owner's preference and nothing else: no membership, visibility, permission
// or voice predicate reads this table, the poller and the session routes do
// not know it exists, and so it changes nothing anyone but the owner can
// read and nothing the participant named can observe. Only the owner's own
// document consults it (VoicePreferences).
//
// The participant's id is stored as given and never looked up: an id that is
// nobody, a hidden principal or someone the owner cannot see is kept and
// answered like any other, so neither a write nor the read after it tells
// the owner who exists.
//
// Nothing here writes an audit row (see migration 71).

// ErrVoiceVolumeSelf is returned by SetVoicePreferences when the owner names
// themself: nobody hears themself in voice, so there is nothing to set.
var ErrVoiceVolumeSelf = errors.New("store: a principal has no voice volume for themself")

// ErrVoicePreferencesChanged is returned by ReplaceVoicePreferences when the
// stored document is not the one the write was made from. Nothing is written.
var ErrVoicePreferencesChanged = errors.New("store: the voice preferences changed since they were read")

// VoicePreferences returns ownerID's voice preferences: one entry per
// participant they have turned down or muted, ascending by principal id,
// never nil. An owner who has set nothing, or an id that is nobody, gets the
// default, everyone at full volume.
func (s *Store) VoicePreferences(ctx context.Context, ownerID int64) (schema.VoicePreferencesV1, error) {
	volumes, err := voiceVolumesTx(ctx, s.db, ownerID)
	if err != nil {
		return schema.VoicePreferencesV1{}, err
	}
	return schema.VoicePreferencesV1{Volumes: volumes}, nil
}

// voiceVolumesTx reads ownerID's rows, ascending by principal id, never nil.
func voiceVolumesTx(ctx context.Context, q execer, ownerID int64) ([]schema.VoiceVolumeV1, error) {
	rows, err := q.QueryContext(ctx, `SELECT principal_id, volume_percent, unmute_percent
		FROM voice_volumes WHERE owner_id = ? ORDER BY principal_id`, ownerID)
	if err != nil {
		return nil, fmt.Errorf("store: read the voice preferences of %d: %w", ownerID, err)
	}
	defer func() { _ = rows.Close() }()
	out := []schema.VoiceVolumeV1{}
	for rows.Next() {
		var v schema.VoiceVolumeV1
		if err := rows.Scan(&v.PrincipalID, &v.VolumePercent, &v.UnmutePercent); err != nil {
			return nil, fmt.Errorf("store: read the voice preferences of %d: %w", ownerID, err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read the voice preferences of %d: %w", ownerID, err)
	}
	return out, nil
}

// normalizeVoiceVolumes returns the entries as they are stored and answered:
// an entry at full volume is the default and is left out, an UnmutePercent of
// full volume is the default too and is cleared, and the rest are in
// ascending principal id order. It copies; in is not changed.
func normalizeVoiceVolumes(in []schema.VoiceVolumeV1) []schema.VoiceVolumeV1 {
	out := make([]schema.VoiceVolumeV1, 0, len(in))
	for _, v := range in {
		if v.VolumePercent == schema.MaxVoiceVolumePercent {
			continue
		}
		if v.UnmutePercent == schema.MaxVoiceVolumePercent {
			v.UnmutePercent = 0
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PrincipalID < out[j].PrincipalID })
	return out
}

// SetVoicePreferences replaces ownerID's voice preferences with prefs and
// returns what is now stored, normalised (normalizeVoiceVolumes). prefs must
// validate, which bounds it to schema.MaxVoiceVolumes entries; an entry that
// names the owner fails with ErrVoiceVolumeSelf and nothing is written. The
// ids are not looked up (see the file comment).
//
// Only what differs is written: a row is inserted, updated or deleted when
// its entry is new, changed or gone, so a document sent back unchanged
// writes nothing and each row's updated_at is when that entry last changed.
// The read and the writes are one immediate transaction, so two concurrent
// PUTs leave exactly one of the two documents, never a mix. It is not
// audited (migration 71).
func (s *Store) SetVoicePreferences(ctx context.Context, ownerID int64, prefs schema.VoicePreferencesV1, now time.Time) (schema.VoicePreferencesV1, error) {
	return s.ReplaceVoicePreferences(ctx, ownerID, prefs, nil, now)
}

// ReplaceVoicePreferences is SetVoicePreferences on a condition (issue
// #3581): current is asked about the document stored now, inside the
// transaction that writes, and unless it says true the write fails with
// ErrVoicePreferencesChanged and nothing is written. So of two writers that
// read the same document, only one can replace it. A nil current asks
// nothing. current must not use the store.
func (s *Store) ReplaceVoicePreferences(ctx context.Context, ownerID int64, prefs schema.VoicePreferencesV1, current func(schema.VoicePreferencesV1) bool, now time.Time) (schema.VoicePreferencesV1, error) {
	if err := prefs.Validate(); err != nil {
		return schema.VoicePreferencesV1{}, err
	}
	for _, v := range prefs.Volumes {
		if v.PrincipalID == ownerID {
			return schema.VoicePreferencesV1{}, ErrVoiceVolumeSelf
		}
	}
	want := normalizeVoiceVolumes(prefs.Volumes)
	err := s.withImmediateTx(ctx, func(tx execer) error {
		have, err := voiceVolumesTx(ctx, tx, ownerID)
		if err != nil {
			return err
		}
		if current != nil && !current(schema.VoicePreferencesV1{Volumes: have}) {
			return ErrVoicePreferencesChanged
		}
		stored := make(map[int64]schema.VoiceVolumeV1, len(have))
		for _, v := range have {
			stored[v.PrincipalID] = v
		}
		for _, v := range want {
			old, ok := stored[v.PrincipalID]
			delete(stored, v.PrincipalID)
			if ok && old == v {
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO voice_volumes (owner_id, principal_id, volume_percent, unmute_percent, updated_at)
				VALUES (?, ?, ?, ?, ?)
				ON CONFLICT (owner_id, principal_id) DO UPDATE SET volume_percent = excluded.volume_percent,
					unmute_percent = excluded.unmute_percent, updated_at = excluded.updated_at`,
				ownerID, v.PrincipalID, v.VolumePercent, v.UnmutePercent, now.UnixMilli()); err != nil {
				return fmt.Errorf("store: set the voice preferences of %d: %w", ownerID, err)
			}
		}
		// What is left in stored is in the old document and not the new.
		for id := range stored {
			if _, err := tx.ExecContext(ctx, `DELETE FROM voice_volumes WHERE owner_id = ? AND principal_id = ?`, ownerID, id); err != nil {
				return fmt.Errorf("store: set the voice preferences of %d: %w", ownerID, err)
			}
		}
		return nil
	})
	if err != nil {
		return schema.VoicePreferencesV1{}, err
	}
	return schema.VoicePreferencesV1{Volumes: want}, nil
}
