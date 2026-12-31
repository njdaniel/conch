package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// ErrUploadQuota is returned by an upload when the uploader already holds as
// many pending uploads, as many pending bytes, or as many total bytes as the
// quota allows (#2292, #2323).
var ErrUploadQuota = errors.New("store: upload quota exceeded")

// UploadQuota caps what one principal may hold in pending uploads: files
// uploaded, to a channel or a conversation, and not yet attached to a message.
// It also caps all their uploaded bytes, attached and pending. A zero field is
// no cap on that count. The caps cover DM files and channel files together, so
// a person cannot hold the allowance twice over.
type UploadQuota struct {
	// MaxCount is the most pending uploads one principal may hold.
	MaxCount int64
	// MaxBytes is the most bytes the pending uploads of one principal may total.
	MaxBytes int64
	// MaxTotalBytes is the most bytes all uploads of one principal may total.
	MaxTotalBytes int64
}

// checkUploadQuotaTx refuses an upload of size bytes that would take uploader
// past q. It runs in the insert's own transaction, under the write lock, so
// two uploads arriving together cannot both pass a cap only one fits under.
func checkUploadQuotaTx(ctx context.Context, tx execer, uploader, size int64, q UploadQuota) error {
	if q.MaxTotalBytes > 0 {
		bytes, err := totalUploadBytesTx(ctx, tx, uploader)
		if err != nil {
			return err
		}
		if bytes+size > q.MaxTotalBytes {
			return ErrUploadQuota
		}
	}
	if q.MaxCount <= 0 && q.MaxBytes <= 0 {
		return nil
	}
	count, bytes, err := pendingUploadsTx(ctx, tx, uploader)
	if err != nil {
		return err
	}
	if (q.MaxCount > 0 && count+1 > q.MaxCount) || (q.MaxBytes > 0 && bytes+size > q.MaxBytes) {
		return ErrUploadQuota
	}
	return nil
}

// pendingUploadsTx is how many pending uploads uploader holds, in channels and
// conversations, and their bytes in all.
func pendingUploadsTx(ctx context.Context, tx execer, uploader int64) (count, bytes int64, err error) {
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(size), 0) FROM files WHERE uploader_id = ? AND message_id IS NULL`,
		uploader).Scan(&count, &bytes)
	if err != nil {
		return 0, 0, fmt.Errorf("store: count pending uploads of principal %d: %w", uploader, err)
	}
	// DM files are read only in dm_visibility.go; this asks it for the
	// uploader's own pending ones.
	dmCount, dmBytes, err := dmPendingUploadsTx(ctx, tx, uploader)
	if err != nil {
		return 0, 0, err
	}
	count, bytes = count+dmCount, bytes+dmBytes
	return count, bytes, nil
}

// totalUploadBytesTx is how many bytes uploader holds in channels and
// conversations, whether the files are attached or pending.
func totalUploadBytesTx(ctx context.Context, tx execer, uploader int64) (bytes int64, err error) {
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(size), 0) FROM files WHERE uploader_id = ?`, uploader).Scan(&bytes); err != nil {
		return 0, fmt.Errorf("store: count upload bytes of principal %d: %w", uploader, err)
	}
	dmBytes, err := dmTotalUploadBytesTx(ctx, tx, uploader)
	if err != nil {
		return 0, err
	}
	return bytes + dmBytes, nil
}

// PendingUploads reports what uploader holds in pending uploads: how many, and
// their bytes in all.
func (s *Store) PendingUploads(ctx context.Context, uploader int64) (count, bytes int64, err error) {
	return count, bytes, s.readTx(ctx, func(tx execer) error {
		count, bytes, err = pendingUploadsTx(ctx, tx, uploader)
		return err
	})
}

// TotalUploadBytes reports how many bytes uploader holds in attached and
// pending uploads, in channels and conversations together.
func (s *Store) TotalUploadBytes(ctx context.Context, uploader int64) (bytes int64, err error) {
	return bytes, s.readTx(ctx, func(tx execer) error {
		bytes, err = totalUploadBytesTx(ctx, tx, uploader)
		return err
	})
}

// UploadBytesByPrincipal is the administrative aggregate for a page of
// principals. Both tables are counted from the same snapshot, with the same
// per-upload accounting as TotalUploadBytes.
func (s *Store) UploadBytesByPrincipal(ctx context.Context, ids []int64) (map[int64]int64, error) {
	totals := make(map[int64]int64, len(ids))
	if len(ids) == 0 {
		return totals, nil
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, fmt.Errorf("store: encode upload usage principals: %w", err)
	}
	err = s.readTx(ctx, func(tx execer) error {
		if err := sumUploadBytes(ctx, tx, `SELECT uploader_id, SUM(size) FROM files
			WHERE uploader_id IN (SELECT value FROM json_each(?)) GROUP BY uploader_id`, string(raw), totals); err != nil {
			return err
		}
		return dmSumUploadBytes(ctx, tx, string(raw), totals)
	})
	if err != nil {
		return nil, err
	}
	return totals, nil
}

func sumUploadBytes(ctx context.Context, tx execer, query, ids string, totals map[int64]int64) error {
	rows, err := tx.QueryContext(ctx, query, ids)
	if err != nil {
		return fmt.Errorf("store: list upload bytes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, bytes int64
		if err := rows.Scan(&id, &bytes); err != nil {
			return fmt.Errorf("store: scan upload bytes: %w", err)
		}
		totals[id] += bytes
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: read upload bytes: %w", err)
	}
	return nil
}

// ExpirePendingUploads deletes every upload created before cutoff that no
// message carries, from channels and conversations alike, audits each expired
// file, and returns the hashes of the bytes they named and how many rows went.
// A hash another row still names is returned too: the caller decides, with
// UnreferencedBlobs, which bytes are free to remove. Each has a note until
// then (BlobNotes). A file a message carries is never touched.
func (s *Store) ExpirePendingUploads(ctx context.Context, cutoff time.Time) (hashes []string, rows int64, err error) {
	ms := cutoff.UnixMilli()
	now := time.Now().Truncate(time.Millisecond)
	err = s.withImmediateTx(ctx, func(tx execer) error {
		hashes, rows = nil, 0
		type expiredFile struct {
			id, channel, size int64
			sha256            string
		}
		var expired []expiredFile
		found, err := tx.QueryContext(ctx, `SELECT id, channel_id, size, sha256 FROM files WHERE message_id IS NULL AND created_at < ? ORDER BY id`, ms)
		if err != nil {
			return fmt.Errorf("store: list expired uploads: %w", err)
		}
		for found.Next() {
			var f expiredFile
			if err := found.Scan(&f.id, &f.channel, &f.size, &f.sha256); err != nil {
				_ = found.Close()
				return fmt.Errorf("store: list expired uploads: %w", err)
			}
			expired = append(expired, f)
		}
		if err := found.Close(); err != nil {
			return fmt.Errorf("store: list expired uploads: %w", err)
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM files WHERE message_id IS NULL AND created_at < ?`, ms)
		if err != nil {
			return fmt.Errorf("store: delete expired uploads: %w", err)
		}
		if rows, err = res.RowsAffected(); err != nil {
			return fmt.Errorf("store: delete expired uploads: %w", err)
		}
		seen := make(map[string]bool, len(expired))
		for _, f := range expired {
			if !seen[f.sha256] {
				hashes = append(hashes, f.sha256)
				seen[f.sha256] = true
			}
			if err := appendAuditEventTx(ctx, tx, hostActor, AuditFileExpired, fileSubject(f.id),
				fmt.Sprintf("channel=%d size=%d sha256=%s", f.channel, f.size, f.sha256), now); err != nil {
				return err
			}
		}
		dmHashes, dmRows, err := dmExpirePendingTx(ctx, tx, ms, now)
		if err != nil {
			return err
		}
		hashes, rows = append(hashes, dmHashes...), rows+dmRows
		return noteBlobsTx(ctx, tx, hashes)
	})
	if err != nil {
		return nil, 0, err
	}
	return hashes, rows, nil
}

// UnreferencedBlobs returns those of hashes that no file row, of a channel or
// of a conversation, names any more: the bytes that are safe to remove.
func (s *Store) UnreferencedBlobs(ctx context.Context, hashes []string) (free []string, err error) {
	err = s.readTx(ctx, func(tx execer) error {
		free = nil
		for _, h := range hashes {
			var used bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM files WHERE sha256 = ?)`, h).Scan(&used); err != nil {
				return fmt.Errorf("store: check blob references: %w", err)
			}
			if !used {
				if used, err = dmBlobReferencedTx(ctx, tx, h); err != nil {
					return err
				}
			}
			if !used {
				free = append(free, h)
			}
		}
		return nil
	})
	return free, err
}

// blobNotePrefix begins the server_settings key of a note that the bytes with
// the hash after it are to be removed.
const blobNotePrefix = "blob_delete/"

// noteBlobsTx notes that the bytes with these hashes are to be removed. Every
// transaction that deletes rows naming bytes calls it, so that a server which
// stops before it removed the bytes still knows of them (issue #3709).
func noteBlobsTx(ctx context.Context, tx execer, hashes []string) error {
	now := time.Now().UnixMilli()
	for _, h := range hashes {
		if _, err := tx.ExecContext(ctx, `INSERT INTO server_settings (key, value, updated_at) VALUES (?, '', ?)
			ON CONFLICT (key) DO NOTHING`, blobNotePrefix+h, now); err != nil {
			return fmt.Errorf("store: note bytes to remove: %w", err)
		}
	}
	return nil
}

// BlobNotes returns, in order, at most limit hashes after the given one whose
// bytes are noted to be removed.
func (s *Store) BlobNotes(ctx context.Context, after string, limit int) (hashes []string, err error) {
	err = s.readTx(ctx, func(tx execer) error {
		hashes = nil
		// '0' is the character after '/': the keys with the prefix, by the index.
		rows, err := tx.QueryContext(ctx, `SELECT substr(key, length(?1) + 1) FROM server_settings
			WHERE key > ?1 || ?2 AND key < 'blob_delete0' ORDER BY key LIMIT ?3`, blobNotePrefix, after, limit)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var h string
			if err := rows.Scan(&h); err != nil {
				return err
			}
			hashes = append(hashes, h)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("store: list bytes to remove: %w", err)
	}
	return hashes, nil
}

// ForgetBlobNotes deletes the notes of these hashes: their bytes are removed,
// or another row names them.
func (s *Store) ForgetBlobNotes(ctx context.Context, hashes []string) error {
	return s.withImmediateTx(ctx, func(tx execer) error {
		for _, h := range hashes {
			if _, err := tx.ExecContext(ctx, `DELETE FROM server_settings WHERE key = ?`, blobNotePrefix+h); err != nil {
				return fmt.Errorf("store: forget bytes to remove: %w", err)
			}
		}
		return nil
	})
}
