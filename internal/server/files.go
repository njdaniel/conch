package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// File uploads (issue #23).
//
// Two things make this code security-sensitive. The first is who may read a
// file: it is a second way to read what a message carries, so it is fetchable
// only by its uploader and by those the message it is attached to is visible
// to, decided by the store (FileVisibleTo, in audience.go, with the message
// visibility rule). Every refusal is one and the same 404.
//
// The second is that the server stores and returns bytes it did not write,
// under a name it did not choose. Nothing a caller sends is ever part of a
// path: the file on disk is <data>/files/<sha256[:2]>/<sha256>, where the hash
// is computed here from the bytes. The filename and the media type are
// metadata, kept in the database and returned as data, and a download is never
// rendered: it is application/octet-stream, an attachment, nosniff.

const (
	// DefaultMaxUploadBytes is the upload limit conchd uses when none is set.
	DefaultMaxUploadBytes = 10 << 20

	// filesDirName is the directory of file bytes under the data directory.
	filesDirName = "files"
	// uploadTempPrefix names the temporary file an upload is written to. It
	// is a constant of ours; the random part comes from os.CreateTemp.
	uploadTempPrefix = ".upload-"

	// denyAgentFiles is an agent refused on a route that fetches a file. No
	// capability lets an agent read one (issues #23, #1798): files.upload is
	// for uploading, and its refusals have the reasons of every manifest gate
	// (agent_uploads.go).
	denyAgentFiles = "agents_no_files"
)

var (
	// errInvalidFileAttachment is the one answer to a post whose
	// conch.file_attachment.v1 payload cannot be honoured, whichever way it
	// fails: malformed, an unknown file, another channel's, someone else's,
	// or already attached.
	errInvalidFileAttachment = &schema.Error{Code: "invalid_file_attachment", Message: "every attached file must be one you uploaded to this channel and have not yet attached"}
	errFileNotFound          = &schema.Error{Code: "file_not_found", Message: "file not found"}
	// errFilesNeedAuth answers every file route when there is no verified
	// caller: with authentication off, nobody can be shown to be a member or
	// an uploader.
	errFilesNeedAuth = &schema.Error{Code: "files_require_auth", Message: "files require authentication"}
)

// filesDir is the directory the bytes of uploaded files live in, or "" when
// the server has no data directory to put them in.
func (s *Server) filesDir() string {
	if s.cfg.DataDir == "" {
		return ""
	}
	return filepath.Join(s.cfg.DataDir, filesDirName)
}

// blobPath is where the bytes whose SHA-256 is sum live. sum is checked to be
// 64 lowercase hex characters, so it cannot contain a separator or a dot
// segment; it is the whole of what reaches the path.
func (s *Server) blobPath(sum string) (string, error) {
	if !schema.ValidSHA256Hex(sum) || s.filesDir() == "" {
		return "", errors.New("server: not a file hash")
	}
	return filepath.Join(s.filesDir(), sum[:2], sum), nil
}

// removeStaleUploads deletes temporary files an interrupted upload left in the
// files directory. It runs at start, before anything can be uploading.
func (s *Server) removeStaleUploads() {
	dir := s.filesDir()
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Error("files: list the files directory failed", "error", err)
		}
		return
	}
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasPrefix(e.Name(), uploadTempPrefix) {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil { // #nosec G122 -- a name read from our own directory
				slog.Error("files: remove stale upload failed", "error", err)
			}
		}
	}
}

func writeFileNotFound(w http.ResponseWriter) {
	writeError(w, http.StatusNotFound, errFileNotFound.Code, errFileNotFound.Message)
}

// fileToWire is the wire form of a stored file's metadata.
func fileToWire(f store.File) schema.FileV1 {
	return schema.FileV1{
		Schema: schema.FileSchemaV1, ID: f.ID, ChannelID: f.ChannelID, UploaderID: f.UploaderID,
		Filename: f.Filename, MediaType: f.MediaType, Size: f.Size, SHA256: f.SHA256,
		CreatedAt: schema.NewTimestamp(f.CreatedAt),
	}
}

// handleUploadFile serves POST /v2/channels/{channel}/files: the request body
// is the file, and its name is the X-Conch-Filename header (or, from older
// clients, the filename query parameter). It is for people, and for an agent that holds
// the grant of issue #1798 (agent_uploads.go): files.upload, attach in the
// channel, and membership of it. An agent without the grant is refused here,
// first, with the 403 it always got on this route.
//
// The order of the checks is part of the design. A caller who is not a member
// of the channel is told it does not exist before anything else is said, so
// the disabled and size answers are never a way to probe a channel. Everything
// that can be refused without reading the body is refused before it is read.
//
// An agent's upload is held to more than a person's, in this order after the
// grant: the declared media type must be an image an agent may upload; the
// first bytes of the body must be that type; and its upload budget must have
// a file left. Nothing here changes what a person may upload.
func (s *Server) handleUploadFile(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, ok := callerFrom(ctx)
	if !ok {
		writeError(w, http.StatusBadRequest, errFilesNeedAuth.Code, errFilesNeedAuth.Message)
		return
	}
	agent := caller.Kind == store.PrincipalAgent
	var channel store.Channel
	var manifest schema.AgentManifestV1
	if agent {
		manifest, channel, ok = s.agentUploadChannel(w, r, caller.ID)
	} else {
		channel, ok = s.channelForCaller(w, r, r.PathValue("channel"), schema.CapabilityMessagesPost, schema.ChannelPermissionPost)
	}
	if !ok {
		return
	}
	limit := s.cfg.MaxUploadBytes
	if limit <= 0 || s.filesDir() == "" || (agent && !s.agentUploadsEnabled()) {
		writeError(w, http.StatusForbidden, errUploadsDisabled.Code, errUploadsDisabled.Message)
		return
	}
	if serr := s.postingRefusal(ctx, channel, caller.ID, store.PostingAuthenticated); serr != nil {
		writeError(w, scopedPostStatus(serr.Code), serr.Code, serr.Message)
		return
	}
	filename, ok := uploadFilename(w, r)
	if !ok {
		return
	}
	// An agent that uploads over REST holds pending uploads like a person
	// (only an MCP post carries its attachments with it and holds none), so
	// the cap applies to it too, and before its body is read.
	if reached, err := s.uploadQuotaReached(ctx, caller.ID); err != nil {
		slog.ErrorContext(ctx, "files: read upload quota failed", "error", err)
		writeInternalError(w)
		return
	} else if reached {
		writeUploadQuota(w)
		return
	}
	tooLarge := func() {
		// Close the connection after answering. Otherwise the server would
		// wait for the rest of a body it has already refused, and a client
		// that promises more than the limit and never sends it would be
		// answered only when it gave up.
		w.Header().Set("Connection", "close")
		writeError(w, http.StatusRequestEntityTooLarge, "file_too_large",
			fmt.Sprintf("a file may be at most %d bytes", limit))
	}
	mediaType := schema.NormalizeMediaType(r.Header.Get("Content-Type"))
	if agent && !schema.IsAgentUploadMediaType(mediaType) {
		writeError(w, http.StatusUnsupportedMediaType, errAgentMediaType.Code, errAgentMediaType.Message)
		return
	}
	if r.ContentLength > limit {
		tooLarge()
		return
	}

	// The limit is enforced while reading, whatever the request claims about
	// its own length, and the bytes are hashed as they are written.
	var body io.Reader = http.MaxBytesReader(w, r.Body, limit)
	var over *http.MaxBytesError
	// placed says the bytes are under their hash. Once they are, an agent's
	// upload stays counted against its budget, whatever becomes of its row: the
	// budget is what bounds the disk an agent can fill.
	placed := false
	if agent {
		checked, refusal, err := checkAgentUploadHead(body, mediaType)
		switch {
		case errors.As(err, &over):
			tooLarge()
			return
		case err != nil:
			writeError(w, http.StatusBadRequest, "upload_interrupted", "the upload was not received in full")
			return
		case refusal != nil:
			writeError(w, http.StatusUnsupportedMediaType, refusal.Code, refusal.Message)
			return
		}
		// Last before anything is written, so only an upload every check
		// allowed uses budget.
		if limited := s.spendAgentUploads(ctx, caller.ID, routeSubject(r), manifest, 1); limited != nil {
			writeRateLimited(w, limited)
			return
		}
		body = checked
		// Whatever becomes of the upload, a budget unit whose bytes were never
		// placed under their hash is given back: nothing reached the disk.
		defer func() {
			if !placed {
				s.refundAgentUploads(caller.ID, 1)
			}
		}()
	}
	// The body is read and staged outside every lock: a client may take as
	// long as it likes, and nothing here may wait on it. Only placing the
	// bytes and recording the row, below, hold blobMu.
	staged, err := s.stageBlob(body)
	if err == nil {
		defer staged.discard()
	}
	switch {
	case errors.As(err, &over):
		tooLarge()
		return
	case errors.Is(err, errUploadRead):
		// The client went away or sent a broken body. Nothing was kept.
		writeError(w, http.StatusBadRequest, "upload_interrupted", "the upload was not received in full")
		return
	case err != nil:
		slog.ErrorContext(ctx, "files: stage upload failed", "error", withoutPath(err))
		writeInternalError(w)
		return
	}

	// An agent's grant is decided again, now that the body has arrived: the
	// first decision was made before a byte was read, and an upload can take
	// as long as its sender likes. An agent whose grant was taken away in the
	// meantime gets the 403 of an agent without one, and no row. Its bytes
	// are only staged, and are discarded; nothing was placed, so the upload is
	// given back to the agent's budget.
	if agent {
		_, reason, err := s.agentUploadGrantIn(ctx, caller.ID, routeSubject(r), channel)
		if err != nil {
			slog.ErrorContext(ctx, "files: decide agent upload grant again failed", "principal", caller.ID, "error", err)
			writeInternalError(w)
			return
		}
		if reason != "" {
			writeError(w, http.StatusForbidden, errForbidden.Code, agentFilesRefusal)
			return
		}
	}

	// The bytes are placed last, inside the store's transaction, after the
	// quota and membership checks, as a DM file's are: a refused upload places
	// none. blobMu is read-locked from here to the commit so the pending
	// upload sweep cannot remove bytes that are placed and not yet named. The
	// lock order everywhere is blobMu, then the database.
	s.blobMu.RLock()
	defer s.blobMu.RUnlock()
	stored, err := s.store.InsertFile(ctx, store.NewFile{
		ChannelID: channel.ID, UploaderID: caller.ID, Filename: filename, Origin: store.PostingAuthenticated,
		MediaType: mediaType, Size: staged.size, SHA256: staged.sum, Quota: s.uploadQuota(),
		Place: func() error {
			if err := staged.place(); err != nil {
				return err
			}
			placed = true
			return nil
		},
	})
	if s.writeAgentActRefusal(w, r, err, caller.ID, schema.CapabilityFilesUpload, channel.ID) {
		// Refused in the record's own transaction (issue #3148); the
		// bytes are not kept.
		return
	}
	var room *store.TemporaryRoomError
	switch {
	case errors.As(err, &room):
		s.refuseRoom(w, r, room)
		return
	case errors.Is(err, store.ErrUploadQuota):
		writeUploadQuota(w)
		return
	case errors.Is(err, store.ErrNotChannelMember):
		// Removed from the channel while the body was arriving.
		writeChannelNotFound(w)
		return
	case errors.Is(err, store.ErrChannelAnnouncementOnly):
		writeError(w, http.StatusForbidden, errChannelAnnouncementOnly.Code, errChannelAnnouncementOnly.Message)
		return
	case errors.Is(err, store.ErrChannelArchived):
		// The store's archived guard (issue #844): the archived channel
		// refuses the upload; its bytes were never placed.
		writeError(w, http.StatusConflict, errChannelArchived.Code, errChannelArchived.Message)
		return
	case err != nil:
		slog.ErrorContext(ctx, "files: record upload failed", "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusCreated, fileToWire(stored))
}

// errUploadRead marks a failure to read the request body, as opposed to
// writing to our own disk.
var errUploadRead = errors.New("server: read upload")

// How bytes are stored: stageBlob copies the body into a temporary file in the
// files directory (the same filesystem as the destination, which is what makes
// the rename atomic; the destination directory is not known until the hash is),
// syncing and hashing it as it goes, and place renames it to
// <sha256[:2]>/<sha256>. A crash at any point leaves at worst a ".upload-"
// file, which the next start removes, and never a partial file under a hash
// name. Identical content is stored once. Every upload route stages first, with
// no lock held, and places last, inside the store's transaction, after its
// checks (the quota among them), so a refused upload places no bytes.

// stagedBlob is an upload whose bytes are written, synced and hashed, in a
// temporary file of the files directory, and not yet under their hash. It ends
// in place or in discard; a crash before either leaves a ".upload-" file,
// which the next start removes (removeStaleUploads).
type stagedBlob struct {
	s *Server
	// tmp is the temporary file, or "" once it has been placed or removed.
	tmp  string
	sum  string
	size int64
}

// stageBlob copies body into a temporary file of the files directory and
// returns it with the SHA-256 and size of what it read. On any error nothing
// is left behind.
func (s *Server) stageBlob(body io.Reader) (*stagedBlob, error) {
	root := s.filesDir()
	if err := os.MkdirAll(root, 0o750); err != nil { // #nosec G301,G703 -- under the operator's data directory
		return nil, fmt.Errorf("server: create files directory: %w", err)
	}
	tmp, err := os.CreateTemp(root, uploadTempPrefix+"*") // #nosec G304,G703 -- fixed prefix under the operator's data directory
	if err != nil {
		return nil, fmt.Errorf("server: create temporary file: %w", err)
	}
	b := &stagedBlob{s: s, tmp: tmp.Name()}
	staged := false
	defer func() {
		if !staged {
			_ = tmp.Close()
			b.discard()
		}
	}()

	h := sha256.New()
	b.size, err = io.Copy(io.MultiWriter(tmp, h), body)
	if err != nil {
		// io.Copy does not say which side failed. A write error is ours, but
		// the limit and a dropped connection arrive here too, and the caller
		// must tell a MaxBytesError apart: keep it wrapped.
		if isWriteError(err) {
			return nil, fmt.Errorf("server: write upload: %w", err)
		}
		return nil, fmt.Errorf("%w: %w", errUploadRead, err)
	}
	if err := tmp.Sync(); err != nil {
		return nil, fmt.Errorf("server: sync upload: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("server: close upload: %w", err)
	}
	b.sum = hex.EncodeToString(h.Sum(nil))
	staged = true
	return b, nil
}

// place moves the staged bytes to <sha256[:2]>/<sha256>, or, when that content
// is already stored, leaves it there and removes the temporary file. On an
// error the temporary file is still there, for discard.
func (b *stagedBlob) place() error {
	dest, err := b.s.blobPath(b.sum)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil { // #nosec G301,G703 -- derived from the hash
		return fmt.Errorf("server: create hash directory: %w", err)
	}
	if st, serr := os.Lstat(dest); serr == nil && st.Mode().IsRegular() && st.Size() == b.size {
		// Already stored.
		b.discard()
		return nil
	}
	if err := b.s.renameFile(b.tmp, dest); err != nil {
		return fmt.Errorf("server: place upload: %w", err)
	}
	b.tmp = ""
	syncDir(filepath.Dir(dest))
	return nil
}

// discard removes the temporary file, if place has not moved it.
func (b *stagedBlob) discard() {
	if b.tmp == "" {
		return
	}
	_ = os.Remove(b.tmp) // #nosec G703 -- a name os.CreateTemp made under the operator's data directory
	b.tmp = ""
}

// isWriteError reports whether err came from writing the temporary file
// rather than from reading the request body: the os package wraps those in
// *fs.PathError (or a syscall error).
func isWriteError(err error) bool {
	var pe *os.PathError
	return errors.As(err, &pe)
}

// syncDir makes a rename durable. A failure is not an upload failure: the file
// is in place, and only its survival of a power cut right now is in doubt.
func syncDir(dir string) {
	d, err := os.Open(dir) // #nosec G304 -- derived from the hash
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}

// fileForRequest resolves {id} for a fetch. It writes the one not-found
// answer and returns false for everything that is not a visible file: a bad
// id, an unknown id, a file in a channel the caller is not in, a file attached
// to a message the caller cannot see. Only the store's answer decides.
func (s *Server) fileForRequest(w http.ResponseWriter, r *http.Request) (store.File, bool) {
	ctx := r.Context()
	if _, ok := callerFrom(ctx); !ok {
		writeError(w, http.StatusBadRequest, errFilesNeedAuth.Code, errFilesNeedAuth.Message)
		return store.File{}, false
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeFileNotFound(w)
		return store.File{}, false
	}
	f, err := s.store.FileVisibleTo(ctx, id, readerFor(r, apiV2))
	if errors.Is(err, store.ErrNotFound) {
		writeFileNotFound(w)
		return store.File{}, false
	}
	if err != nil {
		slog.ErrorContext(ctx, "files: read file failed", "error", err)
		writeInternalError(w)
		return store.File{}, false
	}
	return f, true
}

// handleGetFileMeta serves GET /v2/files/{id}/meta.
func (s *Server) handleGetFileMeta(w http.ResponseWriter, r *http.Request) {
	f, ok := s.fileForRequest(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, fileToWire(f))
}

// handleGetFile serves GET /v2/files/{id}: the bytes, never rendered. The
// stored media type is information in the metadata and is not used here; the
// stored name is a parameter of Content-Disposition, encoded by the mime
// package, and nothing else.
func (s *Server) handleGetFile(w http.ResponseWriter, r *http.Request) {
	f, ok := s.fileForRequest(w, r)
	if !ok {
		return
	}
	s.serveFileBytes(w, r, "channel file", f.ID, f.SHA256, f.Filename, f.Size)
}

// serveFileBytes writes the bytes of a file the caller has already been shown
// to may read, by the one path for channel files and DM files alike: opened
// from the stored hash alone, checked against the recorded size, and sent as
// a download that is never rendered. kind ("channel file" or "dm file") only
// labels the log lines, whose ids are numbered apart; they never carry the
// blob's path, which is its content hash.
func (s *Server) serveFileBytes(w http.ResponseWriter, r *http.Request, kind string, id int64, sum, filename string, size int64) {
	ctx := r.Context()
	path, err := s.blobPath(sum)
	if err != nil {
		slog.ErrorContext(ctx, "files: stored hash is unusable", "kind", kind, "file", id)
		writeInternalError(w)
		return
	}
	blob, err := os.Open(path) // #nosec G304 -- derived from the stored hash alone
	if err != nil {
		slog.ErrorContext(ctx, "files: open stored file failed", "kind", kind, "file", id, "error", withoutPath(err))
		writeInternalError(w)
		return
	}
	defer func() { _ = blob.Close() }()
	if st, err := blob.Stat(); err != nil || !st.Mode().IsRegular() || st.Size() != size {
		slog.ErrorContext(ctx, "files: stored file does not match its record", "kind", kind, "file", id)
		writeInternalError(w)
		return
	}
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": filename})
	if disposition == "" {
		disposition = "attachment"
	}
	h := w.Header()
	h.Set("Content-Type", schema.FileDownloadMediaType)
	h.Set("Content-Disposition", disposition)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, no-store")
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(http.StatusOK)
	if _, err := io.CopyN(w, blob, size); err != nil {
		slog.WarnContext(ctx, "files: download interrupted", "kind", kind, "file", id, "error", withoutPath(err))
	}
}

// withoutPath is err without the file path an *fs.PathError or *os.LinkError names: the path of
// a blob is its content hash, which a log must not carry.
func withoutPath(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return fmt.Errorf("%s: %w", pe.Op, pe.Err)
	}
	var le *os.LinkError // a rename names both paths
	if errors.As(err, &le) {
		return fmt.Errorf("%s: %w", le.Op, le.Err)
	}
	return err
}

// removeBlobs deletes the bytes with these hashes, which the caller has found
// no row names, and returns how many it removed and those it could not. It is
// here with every other derivation of a path from a hash. finishRemoval calls
// it with blobMu held for writing.
//
// A file that is not there counts as gone, but not when the whole files
// directory is missing: it may be a link or a mount that comes back with the
// bytes. Then it could remove none of them.
func (s *Server) removeBlobs(ctx context.Context, sums []string) (removed int, failed []string) {
	if len(sums) == 0 {
		return 0, nil
	}
	if _, err := os.Stat(s.filesDir()); err != nil {
		slog.ErrorContext(ctx, "files: the files directory cannot be read, so expired bytes are not removed; the next pass tries again",
			"blobs", len(sums), "error", withoutPath(err))
		return 0, sums
	}
	var last error
	for _, sum := range sums {
		path, err := s.blobPath(sum)
		if err != nil {
			continue
		}
		if err := os.Remove(path); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				last, failed = err, append(failed, sum)
			}
			continue
		}
		removed++
	}
	if last != nil {
		slog.ErrorContext(ctx, "files: remove expired bytes failed; the next pass tries again", "blobs", len(failed), "error", withoutPath(last))
	}
	return removed, failed
}
