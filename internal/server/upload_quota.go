package server

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Pending uploads (issue #2292). An upload is pending from the moment its bytes
// are stored until its uploader sends it in a message. Two things bound what a
// pending upload costs, so a handful of sign-ups cannot fill the disk:
//
//   - a per-principal cap on pending uploads, by count and by bytes, shared by
//     DM files and channel files (Config.MaxPendingUploads,
//     Config.MaxPendingUploadBytes). An upload past it is refused with
//     429 upload_quota_exceeded: before the body is read when the cap is
//     already reached, and again, under the store's write lock, when the
//     upload would pass it. Sending a file in a message, or the expiry below, gives the
//     allowance back;
//   - an expiry: the sweep deletes a pending upload older than
//     Config.PendingUploadTTL, and with it any bytes no other row names.
//
// A file a message carries is never swept.
//
// Lock order, the one rule of blobMu: blobMu first, then the database, never
// the other way. An upload stages its body (reads the network, writes a
// temporary file) holding nothing, so a client that stalls blocks no one; it
// then read-locks blobMu around placing its bytes and committing its row,
// which the sweep, holding it for writing while it expires rows and removes
// bytes, waits out. An agent's attachments take the read lock before the
// store's transaction begins, never inside it.
const (
	// DefaultMaxPendingUploads is how many pending uploads one principal may
	// hold when none is set. Twenty is a DM upload burst; fifty leaves room for
	// a person who stages a handful of attachments in several conversations.
	DefaultMaxPendingUploads = 50
	// DefaultMaxPendingUploadBytes is how many bytes of pending uploads one
	// principal may hold when none is set: ten files of the default size.
	DefaultMaxPendingUploadBytes = 100 << 20
	// DefaultPendingUploadTTL is how long a pending upload is kept when none is
	// set. A day outlasts any draft a person comes back to.
	DefaultPendingUploadTTL = 24 * time.Hour

	// defaultUploadSweepInterval is how often the sweep runs. A pending upload
	// therefore lives at most its TTL plus this.
	defaultUploadSweepInterval = 10 * time.Minute

	// fileNameHeader carries an upload's file name, percent-encoded as a URI
	// component (a space is %20), so it stays out of a reverse proxy's access
	// log, which records the request line and not the headers.
	fileNameHeader = "X-Conch-Filename"
)

// errUploadQuota is the refusal of an upload past the pending-upload cap.
var errUploadQuota = &schema.Error{Code: "upload_quota_exceeded", Message: "too many files are waiting to be sent: send or wait for them to expire before uploading more"}

// uploadQuota is the configured cap, as the store takes it.
func (s *Server) uploadQuota() store.UploadQuota {
	return store.UploadQuota{MaxCount: s.cfg.MaxPendingUploads, MaxBytes: s.cfg.MaxPendingUploadBytes}
}

func writeUploadQuota(w http.ResponseWriter) {
	// Close the connection after answering, as a refused size does: the body
	// may not have been read, and the server would otherwise wait for it.
	w.Header().Set("Connection", "close")
	writeError(w, http.StatusTooManyRequests, errUploadQuota.Code, errUploadQuota.Message)
}

// uploadQuotaReached reports whether uploader already holds the whole count
// or byte allowance, so an upload that cannot fit is refused before its body
// is read. A true is final; a false is rechecked by the store at the insert.
func (s *Server) uploadQuotaReached(ctx context.Context, uploader int64) (bool, error) {
	q := s.uploadQuota()
	if q.MaxCount <= 0 && q.MaxBytes <= 0 {
		return false, nil
	}
	count, bytes, err := s.store.PendingUploads(ctx, uploader)
	if err != nil {
		return false, err
	}
	return (q.MaxCount > 0 && count >= q.MaxCount) || (q.MaxBytes > 0 && bytes >= q.MaxBytes), nil
}

// uploadFilename is the file name of an upload request: the X-Conch-Filename
// header when there is one, else the "filename" query parameter older clients
// send. Exactly one value of the one used, and a valid name. On a refusal it
// has written the answer.
func uploadFilename(w http.ResponseWriter, r *http.Request) (string, bool) {
	var raw string
	if values := r.Header.Values(fileNameHeader); len(values) > 0 {
		if len(values) != 1 {
			writeError(w, http.StatusBadRequest, "invalid_filename", "exactly one filename is required")
			return "", false
		}
		name, err := url.PathUnescape(values[0])
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_filename", "the filename header is not a valid percent-encoded name")
			return "", false
		}
		raw = name
	} else {
		names := r.URL.Query()["filename"]
		if len(names) != 1 {
			writeError(w, http.StatusBadRequest, "invalid_filename", "exactly one filename is required")
			return "", false
		}
		raw = names[0]
	}
	if err := schema.ValidateFileName(raw); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_filename", err.Error())
		return "", false
	}
	return raw, true
}

// sweepUploads deletes the pending uploads older than the TTL, and then the
// bytes no row names any more. blobMu is held for writing for that second
// step only, so no upload that has placed its bytes and not yet committed its
// row loses them to it. A failure is logged; the next pass tries again.
func (s *Server) sweepUploads(ctx context.Context) {
	ttl := s.cfg.PendingUploadTTL
	if ttl <= 0 || s.filesDir() == "" {
		return
	}
	s.blobMu.Lock()
	defer s.blobMu.Unlock()
	hashes, rows, err := s.store.ExpirePendingUploads(ctx, s.now().Add(-ttl))
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "files: expire pending uploads failed", "error", err)
		}
		return
	}
	if rows == 0 {
		return
	}
	free, err := s.store.UnreferencedBlobs(ctx, hashes)
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "files: find unreferenced bytes failed", "error", err)
		}
		return
	}
	removed := s.removeBlobs(ctx, free)
	slog.InfoContext(ctx, "files: expired pending uploads", "uploads", rows, "blobs_removed", removed)
}

// startUploadSweeper runs sweepUploads on its interval until ctx ends, and
// returns the function that stops it and waits for it.
func (s *Server) startUploadSweeper(ctx context.Context) (stop func()) {
	interval := s.uploadSweepInterval
	if interval <= 0 {
		interval = defaultUploadSweepInterval
	}
	ctx, cancel := context.WithCancel(ctx)
	ticker := time.NewTicker(interval)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer ticker.Stop()
		s.sweepUploads(ctx)
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.sweepUploads(ctx)
			}
		}
	}()
	return func() {
		cancel()
		wg.Wait()
	}
}
