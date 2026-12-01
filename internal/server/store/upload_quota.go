package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrUploadQuota is returned by an upload when the uploader already holds as
// many pending uploads, or as many pending bytes, as the quota allows (#2292).
var ErrUploadQuota = errors.New("store: pending upload quota exceeded")

// UploadQuota caps what one principal may hold in pending uploads: files
// uploaded, to a channel or a conversation, and not yet attached to a message.
// A zero field is no cap on that count. The cap covers DM files and channel
// files together, so a person cannot hold the allowance twice over.
type UploadQuota struct {
	// MaxCount is the most pending uploads one principal may hold.
	MaxCount int64
	// MaxBytes is the most bytes the pending uploads of one principal may total.
	MaxBytes int64
}

// checkUploadQuotaTx refuses an upload of size bytes that would take uploader
// past q. It runs in the insert's own transaction, under the write lock, so
// two uploads arriving together cannot both pass a cap only one fits under.
func checkUploadQuotaTx(ctx context.Context, tx execer, uploader, size int64, q UploadQuota) error {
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

// PendingUploads reports what uploader holds in pending uploads: how many, and
// their bytes in all.
func (s *Store) PendingUploads(ctx context.Context, uploader int64) (count, bytes int64, err error) {
	return count, bytes, s.readTx(ctx, func(tx execer) error {
		count, bytes, err = pendingUploadsTx(ctx, tx, uploader)
		return err
	})
}

// ExpirePendingUploads deletes every upload created before cutoff that no
// message carries, from channels and conversations alike, and returns the
// hashes of the bytes they named and how many rows went. A hash another row
// still names is returned too: the caller decides, with UnreferencedBlobs,
// which bytes are free to remove. A file a message carries is never touched.
func (s *Store) ExpirePendingUploads(ctx context.Context, cutoff time.Time) (hashes []string, rows int64, err error) {
	ms := cutoff.UnixMilli()
	err = s.withImmediateTx(ctx, func(tx execer) error {
		hashes, rows = nil, 0
		found, err := tx.QueryContext(ctx, `SELECT DISTINCT sha256 FROM files WHERE message_id IS NULL AND created_at < ?`, ms)
		if err != nil {
			return fmt.Errorf("store: list expired uploads: %w", err)
		}
		for found.Next() {
			var h string
			if err := found.Scan(&h); err != nil {
				_ = found.Close()
				return fmt.Errorf("store: list expired uploads: %w", err)
			}
			hashes = append(hashes, h)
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
		dmHashes, dmRows, err := dmExpirePendingTx(ctx, tx, ms)
		if err != nil {
			return err
		}
		hashes, rows = append(hashes, dmHashes...), rows+dmRows
		return nil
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
