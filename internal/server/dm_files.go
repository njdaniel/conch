package server

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// DM file routes (#2023, ADR-017):
//
//	POST /v1/dms/{conversation}/files                      upload (body is the file; its name is the
//	                                                       X-Conch-Filename header, or the filename
//	                                                       query parameter of older clients) -> DMFileV1
//	GET  /v1/dms/{conversation}/files/{file}               metadata -> DMFileV1
//	GET  /v1/dms/{conversation}/files/{file}/content       the bytes (also what a client thumbnails from)
//
// A DM file is not a channel file. It lives in its own table, under its own
// ids (a number within its conversation, so ids sample nothing server-wide)
// and its own routes; no channel route can name it and no channel id names
// one. The store decides every question of ownership and policy
// (AddDMFile, DMFileVisibleTo); this file adds only the bytes. The routes are
// in selfMadeCredentialRoutes, so an agent, an act-as credential, a guest and
// a preview are refused before a handler runs. The bytes are the channel
// uploads' own: the same limit, the same content-addressed blob store, the
// same never-rendered download (serveFileBytes).
//
// Lifetime of an upload: it is pending until its uploader sends it in a
// message, and only the uploader can read it meanwhile. A pending upload
// counts against its uploader's cap (upload_quota.go, shared with channel
// uploads) and expires: the sweep deletes it, row and bytes, after the
// pending-upload TTL. A file whose message is removed stops being readable by
// either side but its bytes stay in the blob store, as a removed channel
// message's do. Backups of the data directory include both rows and bytes.

// dmFileToWire is the wire form of a DM file's metadata.
func dmFileToWire(f store.DMFile) schema.DMFileV1 {
	return schema.DMFileV1{
		Schema: schema.DMFileSchemaV1, ID: f.ID, ConversationID: f.ConversationID, UploaderID: f.UploaderID,
		Filename: f.Filename, MediaType: f.MediaType, Size: f.Size, SHA256: f.SHA256,
		CreatedAt: schema.NewTimestamp(f.CreatedAt),
	}
}

// handleUploadDMFile serves POST /v1/dms/{conversation}/files.
//
// The order is that of a send: the switches (dms_off), then the
// conversation (a stranger is told it does not exist), then the budget, then
// what can be refused without the body (filename, size), and only then the
// body. The store checks everything again under its write lock, where a block
// or a revoked credential that landed while the body arrived is caught, and
// the bytes are placed last, inside its transaction, so a refused upload
// leaves nothing under a hash name.
func (s *Server) handleUploadDMFile(w http.ResponseWriter, r *http.Request) {
	caller, ok := dmCaller(w, r)
	if !ok {
		return
	}
	convID, ok := pathID(w, r, "conversation", "conversation")
	if !ok {
		return
	}
	ctx := r.Context()
	if err := s.takeDMContactWriteToken(r, caller.ID, s.dmUploadLimits); err != nil {
		writeDMMessageError(w, r, err)
		return
	}
	if _, err := s.store.DMConversationFor(ctx, caller.ID, convID); err != nil {
		writeDMMessageError(w, r, err)
		return
	}
	limit := s.cfg.MaxUploadBytes
	if limit <= 0 || s.filesDir() == "" {
		writeError(w, http.StatusForbidden, errUploadsDisabled.Code, errUploadsDisabled.Message)
		return
	}
	filename, ok := uploadFilename(w, r)
	if !ok {
		return
	}
	if reached, err := s.uploadQuotaReached(ctx, caller.ID); err != nil {
		slog.ErrorContext(ctx, "dm files: read pending uploads failed", "error", err)
		writeInternalError(w)
		return
	} else if reached {
		writeUploadQuota(w)
		return
	}
	tooLarge := func() {
		// As the channel upload: close the connection rather than wait for
		// the rest of a body already refused.
		w.Header().Set("Connection", "close")
		writeError(w, http.StatusRequestEntityTooLarge, "file_too_large",
			fmt.Sprintf("a file may be at most %d bytes", limit))
	}
	if r.ContentLength > limit {
		tooLarge()
		return
	}
	mediaType := schema.NormalizeMediaType(r.Header.Get("Content-Type"))
	staged, err := s.stageBlob(http.MaxBytesReader(w, r.Body, limit))
	var over *http.MaxBytesError
	switch {
	case errors.As(err, &over):
		tooLarge()
		return
	case errors.Is(err, errUploadRead):
		writeError(w, http.StatusBadRequest, "upload_interrupted", "the upload was not received in full")
		return
	case err != nil:
		slog.ErrorContext(ctx, "dm files: stage upload failed", "error", withoutPath(err))
		writeInternalError(w)
		return
	}
	// Whatever happens next, a temporary file that was not placed goes.
	defer staged.discard()
	credential, _ := credentialIDFrom(ctx)
	// The bytes are placed inside the store's transaction; blobMu keeps the
	// pending upload sweep from removing them before the row is committed.
	s.blobMu.RLock()
	defer s.blobMu.RUnlock()
	stored, err := s.store.AddDMFileFromCredential(ctx, store.NewDMFile{
		ConversationID: convID, UploaderID: caller.ID, Filename: filename,
		MediaType: mediaType, Size: staged.size, SHA256: staged.sum, Quota: s.uploadQuota(),
		Place: staged.place,
	}, credential, s.now)
	if err != nil {
		writeDMMessageError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, dmFileToWire(stored))
}

// dmFileForRequest resolves {conversation} and {file} for a read, writing the
// one not-found answer for everything that is not a file the caller may read:
// a conversation they are not in, an unknown id, another person's pending
// upload, a removed message's file.
func (s *Server) dmFileForRequest(w http.ResponseWriter, r *http.Request) (store.DMFile, bool) {
	caller, ok := dmCaller(w, r)
	if !ok {
		return store.DMFile{}, false
	}
	convID, ok := pathID(w, r, "conversation", "conversation")
	if !ok {
		return store.DMFile{}, false
	}
	fileID, ok := pathID(w, r, "file", "file")
	if !ok {
		return store.DMFile{}, false
	}
	f, err := s.store.DMFileVisibleTo(r.Context(), caller.ID, convID, fileID)
	if err != nil {
		writeDMMessageError(w, r, err)
		return store.DMFile{}, false
	}
	return f, true
}

// handleGetDMFileMeta serves GET /v1/dms/{conversation}/files/{file}.
func (s *Server) handleGetDMFileMeta(w http.ResponseWriter, r *http.Request) {
	f, ok := s.dmFileForRequest(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, dmFileToWire(f))
}

// handleGetDMFile serves GET /v1/dms/{conversation}/files/{file}/content.
func (s *Server) handleGetDMFile(w http.ResponseWriter, r *http.Request) {
	f, ok := s.dmFileForRequest(w, r)
	if !ok {
		return
	}
	s.serveFileBytes(w, r, "dm file", f.ID, f.SHA256, f.Filename, f.Size)
}
