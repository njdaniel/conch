package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/njdaniel/conch/internal/server/avatar"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Avatars (issue #2596, docs/design/avatars.md §3.2, §3.5–§3.8). A person
// sets, replaces or removes their own picture; a holder of manage_members
// removes anyone's but an owner's (unless an owner); anyone who may learn a
// person's name may fetch it. The upload is never stored as sent: the server
// decodes it with the PNG and JPEG decoders only, under a server-wide
// semaphore, and stores a fresh PNG (internal/server/avatar). No MCP tool
// reaches any of this, and an agent is refused all three routes.

const (
	// avatarSetsPerDay and avatarAttemptsPerDay bound a person's own avatar
	// writes in a store.AvatarWindow (avatars.md §3.8): enough to try a few
	// pictures, and few enough that a war of re-uploads with a moderator is
	// bounded and audited. Attempts count refused uploads too.
	avatarSetsPerDay     = 10
	avatarAttemptsPerDay = 30
	// avatarDecodeSlots is how many uploads the server reads and decodes at
	// once, whoever sends them (§3.2 step 5): a 16-bit source at the caps
	// decodes to about 96 MiB, so two at a time bound the memory avatars
	// can take.
	avatarDecodeSlots = 2
	// avatarBusyRetry is the Retry-After of an upload whose context ended
	// while it waited for a slot.
	avatarBusyRetry = 2 * time.Second
	// avatarReadTimeout is how long an upload's body may take to arrive
	// once it holds a slot: the server sets no read timeout of its own, so
	// without one two slow senders could keep everyone else's pictures out.
	avatarReadTimeout = time.Minute
	// avatarImmutable is the Cache-Control of a read that names the current
	// hash in ?v= (§3.7, O6): the bytes behind a hash never change.
	avatarImmutable = "private, max-age=604800, immutable"
	// avatarNoStore is the Cache-Control of any other read.
	avatarNoStore = "private, no-store"
)

// errAvatarNotFound is the one answer to every absence and refusal of an
// avatar read: unknown, disabled, hidden, an agent, no picture, or one the
// caller may not see. It is written the same way for all, so the answer is
// byte for byte the same.
var errAvatarNotFound = schema.Error{Code: schema.ErrorCodeAvatarNotFound, Message: "avatar not found"}

// avatarRoute wraps every avatar route: an agent is refused (403
// agents_no_avatar, audited), and with authentication off there is nobody
// whose picture it could be (401, as whoami).
func (s *Server) avatarRoute(next http.Handler) http.Handler {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := callerFrom(r.Context()); !ok {
			writeUnauthenticated(w)
			return
		}
		next.ServeHTTP(w, r)
	})
	return s.humansOnlyWithCode(schema.ErrorCodeAgentsNoAvatar, schema.ErrorCodeAgentsNoAvatar,
		"agents have no avatar: they cannot set, remove or fetch one", inner)
}

// handlePutAvatar serves PUT /v1/principals/{id}/avatar: the caller's own
// picture, as a raw PNG or JPEG body (§3.2). The order is the security
// order: who (self only, before anything is read), the limits (counted from
// audit rows, before the body), the declared size, then a decode slot, then
// the body, the format and dimensions by content, and the decode. Every
// refusal after the limits costs an attempt (avatar_set_refused).
func (s *Server) handlePutAvatar(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := pathID(w, r, "id", "principal")
	if !ok {
		return
	}
	caller, _ := callerFrom(ctx)
	// Only the principal itself (O1): an operator removes, never sets.
	if caller.ID != id {
		s.denyForbidden(w, r, caller, "forbidden", "only the principal itself may set its avatar")
		return
	}
	lim := store.AvatarLimits{Sets: avatarSetsPerDay, Attempts: avatarAttemptsPerDay}
	if err := s.store.CheckAvatarLimit(ctx, id, lim, s.now()); err != nil {
		s.writeAvatarStoreError(w, r, id, err)
		return
	}
	refused := func(reason string) {
		// The client may have gone; the attempt still counts.
		if err := s.store.RecordAvatarRefused(context.WithoutCancel(ctx), id, reason, s.now()); err != nil {
			slog.ErrorContext(ctx, "avatars: audit refused upload failed", "principal", id, "error", err)
		}
	}
	tooLarge := func() {
		refused(store.AvatarRefusedTooLarge)
		// Close the connection: the rest of a refused body is not read.
		w.Header().Set("Connection", "close")
		writeError(w, http.StatusRequestEntityTooLarge, "file_too_large", "an avatar may be at most 2 MiB")
	}
	if r.ContentLength > schema.MaxAvatarUploadBytes {
		tooLarge()
		return
	}
	// The slot is taken before the body is read, so the uploads waiting for
	// one hold no body in memory: at most avatarDecodeSlots bodies and
	// decodes are held at once.
	release, ok := s.takeAvatarSlot(ctx)
	if !ok {
		refused(store.AvatarRefusedBusy)
		w.Header().Set("Retry-After", strconv.Itoa(int(avatarBusyRetry/time.Second)))
		writeJSON(w, http.StatusServiceUnavailable, schema.Error{Code: schema.ErrorCodeAvatarBusy,
			Message:           "the server is processing as many pictures as it takes at once; retry shortly",
			RetryAfterSeconds: int(avatarBusyRetry / time.Second)})
		return
	}
	rend, err := s.readAndRender(w, r)
	release()
	var over *http.MaxBytesError
	switch {
	case errors.As(err, &over):
		tooLarge()
		return
	case errors.Is(err, avatar.ErrTooLarge):
		refused(store.AvatarRefusedInvalid)
		writeError(w, http.StatusBadRequest, schema.ErrorCodeAvatarInvalid,
			fmt.Sprintf("image too large: at most %d by %d and %d million pixels",
				schema.MaxAvatarSourceAxis, schema.MaxAvatarSourceAxis, schema.MaxAvatarSourcePixels/1_000_000))
		return
	case errors.Is(err, avatar.ErrInvalid):
		refused(store.AvatarRefusedInvalid)
		writeError(w, http.StatusBadRequest, schema.ErrorCodeAvatarInvalid, "not a PNG or JPEG image")
		return
	case err != nil:
		// The body did not arrive in full: the client went, or stalled.
		writeError(w, http.StatusBadRequest, "upload_interrupted", "the upload was not received in full")
		return
	}
	res, err := s.store.SetAvatar(ctx, id, store.AvatarRendition{SHA256: rend.SHA256, Width: rend.Width, Height: rend.Height, Bytes: rend.PNG}, lim, s.now())
	if err != nil {
		s.writeAvatarStoreError(w, r, id, err)
		return
	}
	if res.Changed {
		// The hash rides the member lists and the directory: exactly the
		// signals a rename sends (§3.7).
		s.events.notifyRosters()
		s.directoryPrincipalChanged(ctx, id, nil)
	}
	a := res.Avatar
	writeJSON(w, http.StatusOK, schema.PrincipalAvatarV1{PrincipalID: id, SHA256: a.SHA256, MediaType: a.MediaType,
		Width: a.Width, Height: a.Height, Size: a.Size, CreatedAt: schema.NewTimestamp(a.CreatedAt)})
}

// takeAvatarSlot waits, as long as ctx lasts, for one of the server's decode
// slots. It answers ok = false when ctx ended first.
func (s *Server) takeAvatarSlot(ctx context.Context) (release func(), ok bool) {
	select {
	case s.avatarSlots <- struct{}{}:
		return func() { <-s.avatarSlots }, true
	case <-ctx.Done():
		return nil, false
	}
}

// readAndRender reads the body (bounded by MaxAvatarUploadBytes and a read
// deadline), checks it by content and renders it. The caller holds a slot.
func (s *Server) readAndRender(w http.ResponseWriter, r *http.Request) (avatar.Rendition, error) {
	// Not every ResponseWriter can set a deadline (a test's cannot); a real
	// connection can, and that is the one a slow sender is on.
	rc := http.NewResponseController(w)
	if rc.SetReadDeadline(time.Now().Add(avatarReadTimeout)) == nil {
		defer func() { _ = rc.SetReadDeadline(time.Time{}) }()
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, schema.MaxAvatarUploadBytes))
	if err != nil {
		return avatar.Rendition{}, err
	}
	src, err := avatar.Inspect(body)
	if err != nil {
		return avatar.Rendition{}, err
	}
	return avatar.Render(src)
}

// writeAvatarStoreError answers a store refusal of an avatar write.
func (s *Server) writeAvatarStoreError(w http.ResponseWriter, r *http.Request, id int64, err error) {
	ctx := r.Context()
	var limited *store.AvatarLimitedError
	switch {
	case errors.As(err, &limited):
		seconds := max(1, int(math.Ceil(limited.Until.Sub(s.now()).Seconds())))
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		writeJSON(w, http.StatusTooManyRequests, schema.Error{
			Code: schema.ErrorCodeRateLimited,
			Message: fmt.Sprintf("you may change your picture at most %d times, and try at most %d times, a day",
				avatarSetsPerDay, avatarAttemptsPerDay),
			RetryAfterSeconds: seconds,
		})
	case errors.Is(err, store.ErrAvatarNotAllowed):
		caller, _ := callerFrom(ctx)
		s.denyForbidden(w, r, caller, "forbidden", "this account cannot have an avatar")
	case errors.Is(err, store.ErrPrincipalNotFound):
		writeError(w, http.StatusNotFound, "principal_not_found", "principal not found")
	default:
		slog.ErrorContext(ctx, "avatars: write failed", "principal", id, "error", err)
		writeInternalError(w)
	}
}

// handleDeleteAvatar serves DELETE /v1/principals/{id}/avatar (§3.5):
// anyone removes their own; removing someone else's needs manage_members,
// is refused on an owner to a non-owner, and is audited as moderation. Who
// may is decided before the target is looked at, so a refused caller learns
// nothing of it; the store decides it again under its write lock. Removing
// nothing is a 204 with no audit row and no signal.
func (s *Server) handleDeleteAvatar(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := pathID(w, r, "id", "principal")
	if !ok {
		return
	}
	caller, _ := callerFrom(ctx)
	if caller.ID != id {
		allowed, ok := s.canOrFail(w, r, caller, schema.PermManageMembers)
		if !ok {
			return
		}
		if !allowed {
			s.denyAvatarRemoval(w, r, caller)
			return
		}
		if s.ownerProtected(w, r, id) {
			return
		}
	}
	removed, err := s.store.RemoveAvatar(ctx, auditActor(ctx), caller.ID, id, s.now())
	switch {
	case errors.Is(err, store.ErrManageMembersRequired):
		s.denyAvatarRemoval(w, r, caller)
		return
	case errors.Is(err, store.ErrOwnerProtected):
		s.denyForbidden(w, r, caller, "forbidden", "only an owner may act on an owner")
		return
	case errors.Is(err, store.ErrPrincipalNotFound):
		writeError(w, http.StatusNotFound, "principal_not_found", "principal not found")
		return
	case err != nil:
		slog.ErrorContext(ctx, "avatars: remove failed", "principal", id, "error", err)
		writeInternalError(w)
		return
	}
	if removed {
		s.events.notifyRosters()
		s.directoryPrincipalChanged(ctx, id, nil)
	}
	w.WriteHeader(http.StatusNoContent)
}

// denyAvatarRemoval refuses a removal of someone else's picture by a caller
// without manage_members: an operator, who could hold it, is told
// permission_denied naming it; a member, who cannot, forbidden (ADR-014
// design §7.4, as the permission routes answer).
func (s *Server) denyAvatarRemoval(w http.ResponseWriter, r *http.Request, caller store.Principal) {
	if named := refusedPermission(caller, schema.PermManageMembers); named != "" {
		s.denyForbiddenFor(w, r, caller, schema.ErrorCodePermissionDenied,
			fmt.Sprintf("removing someone else's picture needs the %s permission, which you do not hold on this server", named), named)
		return
	}
	s.denyForbidden(w, r, caller, "forbidden", "only the principal itself, or an operator, may remove its avatar")
}

// handleGetAvatar serves GET (and HEAD) /v1/principals/{id}/avatar (§3.5,
// §3.6, §3.7): the stored PNG when the caller may see it, and otherwise one
// 404, the same for every reason. ?v= is a cache key only: the current bytes
// are served whatever it says, and it decides only whether the answer may be
// cached for a week.
func (s *Server) handleGetAvatar(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := pathID(w, r, "id", "principal")
	if !ok {
		return
	}
	caller, _ := callerFrom(ctx)
	a, err := s.store.AvatarFor(ctx, caller.ID, id)
	switch {
	case errors.Is(err, store.ErrAvatarNotFound):
		writeJSON(w, http.StatusNotFound, errAvatarNotFound)
		return
	case err != nil:
		slog.ErrorContext(ctx, "avatars: read failed", "principal", id, "error", err)
		writeInternalError(w)
		return
	}
	etag := `"` + a.SHA256 + `"`
	h := w.Header()
	h.Set("ETag", etag)
	h.Set("X-Content-Type-Options", "nosniff")
	if r.URL.Query().Get("v") == a.SHA256 {
		h.Set("Cache-Control", avatarImmutable)
	} else {
		h.Set("Cache-Control", avatarNoStore)
	}
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", a.MediaType)
	h.Set("Content-Length", strconv.Itoa(len(a.Bytes)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	if _, err := w.Write(a.Bytes); err != nil {
		slog.DebugContext(ctx, "avatars: write response failed", "error", err)
	}
}

// etagMatches reports whether an If-None-Match header names etag: "*", or a
// list holding it, weak or strong (RFC 9110 §13.1.2 compares weakly).
func etagMatches(header, etag string) bool {
	header = strings.TrimSpace(header)
	if header == "" {
		return false
	}
	if header == "*" {
		return true
	}
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimPrefix(strings.TrimSpace(part), "W/")
		if part == etag {
			return true
		}
	}
	return false
}
