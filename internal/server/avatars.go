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

	"github.com/njdaniel/conch/internal/fairshare"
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
	// bounded and audited. An attempt is counted before its body is read,
	// so every upload the server reads or decodes counts, whatever becomes
	// of it.
	avatarSetsPerDay     = 10
	avatarAttemptsPerDay = 30
	// avatarDecodeSlots is how many uploads the server decodes at once,
	// whoever sends them (§3.2 step 6). Inspect refuses any source whose
	// decode it estimates at over avatar.MaxDecodeBytes (160 MiB allocated,
	// the RGBA, EXIF and resize copies included), so one slot bounds what
	// avatar decodes allocate at once to that. It is an estimate of bytes
	// allocated, not process RSS: garbage from the previous render can
	// linger until collected (measured up to about 240 MiB over repeated
	// worst-case renders).
	avatarDecodeSlots = 1
	// avatarSlotWait is how long an upload waits for the slot before it is
	// refused 503 avatar_busy.
	avatarSlotWait = 5 * time.Second
	// avatarHostQueued is the host total of uploads waiting for the host's
	// one decoder under a cell host (issue #3286), divided among the
	// communities waiting (design 10-p2-cells.md §10.4.1). A Server of its
	// own bounds its waiters only by the wait. Each waiter holds its read
	// body, and at about a second a decode, more than a few would outwait
	// avatarSlotWait anyway.
	avatarHostQueued = 8
	// avatarBusyRetry is the Retry-After of an upload refused busy.
	avatarBusyRetry = 2 * time.Second
	// avatarReadTimeout is how long an upload's body may take to arrive:
	// the server sets no read timeout of its own, so without one a slow
	// sender could hold a request open indefinitely.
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

// avatarRoute wraps every avatar route: with authentication off there is
// nobody whose picture it could be (401, as whoami). An agent is refused
// before this by the route's declared policy (refuseAgentsAvatar: 403
// agents_no_avatar, audited).
func (s *Server) avatarRoute(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := callerFrom(r.Context()); !ok {
			writeUnauthenticated(w)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// handlePutAvatar serves PUT /v1/principals/{id}/avatar: the caller's own
// picture, as a raw PNG or JPEG body (§3.2). The order is the security
// order: who (self only, before anything is read); the limits, which count
// this attempt in the same transaction (store.BeginAvatarAttempt), so an
// upload past them costs nothing and every other one is counted, whatever
// becomes of it; the declared size; the body (at most 2 MiB, within
// avatarReadTimeout); the format, dimensions and decode cost by content
// (avatar.Inspect); the decode slot (waited for at most avatarSlotWait or
// until the client goes);
// and the decode (avatar.Render, stopped at avatar.MaxDecodeTime or when the
// client goes). Every refusal after the limits is audited as
// avatar_set_refused with its reason.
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
	if err := s.store.BeginAvatarAttempt(ctx, id, lim, s.now()); err != nil {
		// The client can leave before the slot wait, while the attempt is
		// being counted. A failed attempt transaction has no refusal to audit.
		if ctx.Err() != nil {
			writeAvatarBusy(w)
		} else {
			s.writeAvatarStoreError(w, r, id, err)
		}
		return
	}
	// From here the client may go at any point; the audit rows and the
	// store write still happen.
	bg := context.WithoutCancel(ctx)
	refused := func(reason string) {
		if err := s.store.RecordAvatarRefused(bg, id, reason, s.now()); err != nil {
			slog.ErrorContext(ctx, "avatars: audit refused upload failed", "principal", id, "error", err)
		}
	}
	tooLarge := func() {
		refused(store.AvatarRefusedTooLarge)
		// Close the connection: the rest of a refused body is not read.
		w.Header().Set("Connection", "close")
		writeError(w, http.StatusRequestEntityTooLarge, "file_too_large", "an avatar may be at most 2 MiB")
	}
	invalid := func(reason, message string) {
		refused(reason)
		writeError(w, http.StatusBadRequest, schema.ErrorCodeAvatarInvalid, message)
	}
	if r.ContentLength > schema.MaxAvatarUploadBytes {
		tooLarge()
		return
	}
	body, err := readAvatarBody(w, r)
	var over *http.MaxBytesError
	switch {
	case errors.As(err, &over):
		tooLarge()
		return
	case err != nil:
		// The body did not arrive in full: the client went, or stalled.
		refused(store.AvatarRefusedInterrupted)
		writeError(w, http.StatusBadRequest, "upload_interrupted", "the upload was not received in full")
		return
	}
	src, err := avatar.Inspect(body)
	switch {
	case errors.Is(err, avatar.ErrTooLarge):
		invalid(store.AvatarRefusedInvalid, fmt.Sprintf("image too large: at most %d by %d and %d million pixels",
			schema.MaxAvatarSourceAxis, schema.MaxAvatarSourceAxis, schema.MaxAvatarSourcePixels/1_000_000))
		return
	case errors.Is(err, avatar.ErrTooCostly):
		invalid(store.AvatarRefusedInvalid, "image too costly to decode: send a smaller, non-progressive or 8-bit image")
		return
	case err != nil:
		invalid(store.AvatarRefusedInvalid, "not a PNG or JPEG image")
		return
	}
	release, ok := s.takeAvatarSlot(ctx)
	if !ok {
		refused(store.AvatarRefusedBusy)
		writeAvatarBusy(w)
		return
	}
	rend, err := func() (avatar.Rendition, error) {
		// Deferred, so that the slot comes back however the decode ends.
		defer release()
		return s.renderAvatar(ctx, src)
	}()
	switch {
	case errors.Is(err, avatar.ErrTimeout):
		invalid(store.AvatarRefusedTimeout, "image too costly to decode")
		return
	case errors.Is(err, avatar.ErrInvalid):
		invalid(store.AvatarRefusedInvalid, "not a PNG or JPEG image")
		return
	case err != nil:
		// The client went during the decode.
		refused(store.AvatarRefusedInterrupted)
		writeError(w, http.StatusBadRequest, "upload_interrupted", "the upload was abandoned")
		return
	}
	res, err := s.store.SetAvatar(bg, id, store.AvatarRendition{SHA256: rend.SHA256, Width: rend.Width, Height: rend.Height, Bytes: rend.PNG}, lim, s.now())
	if err != nil {
		s.writeAvatarStoreError(w, r, id, err)
		return
	}
	if res.Changed {
		// The hash rides the member lists and the directory: exactly the
		// signals a rename sends (§3.7).
		s.events.notifyRosters()
		s.directoryPrincipalChanged(bg, id, nil)
	}
	a := res.Avatar
	writeJSON(w, http.StatusOK, schema.PrincipalAvatarV1{PrincipalID: id, SHA256: a.SHA256, MediaType: a.MediaType,
		Width: a.Width, Height: a.Height, Size: a.Size, CreatedAt: schema.NewTimestamp(a.CreatedAt)})
}

func writeAvatarBusy(w http.ResponseWriter) {
	seconds := int(avatarBusyRetry / time.Second)
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	writeJSON(w, http.StatusServiceUnavailable, schema.Error{Code: schema.ErrorCodeAvatarBusy,
		Message:           "the server is processing as many pictures as it takes at once; retry shortly",
		RetryAfterSeconds: seconds})
}

// takeAvatarSlot waits for the server's decode slot, at most
// s.avatarSlotWait and as long as ctx lasts. It answers ok = false if
// the wait times out or ctx is done when the slot is taken.
func (s *Server) takeAvatarSlot(ctx context.Context) (release func(), ok bool) {
	if ctx.Err() != nil {
		return nil, false
	}
	if pool := s.cfg.Host.avatarPool(); pool != nil {
		return takeHostAvatarSlot(ctx, pool, s.cfg.ShareKey)
	}
	release = func() { <-s.avatarSlots }
	// A free slot is taken at once without starting a timer.
	select {
	case s.avatarSlots <- struct{}{}:
	default:
		timer := time.NewTimer(s.avatarSlotWait)
		defer timer.Stop()
		select {
		case s.avatarSlots <- struct{}{}:
		case <-timer.C:
			return nil, false
		case <-ctx.Done():
			return nil, false
		}
	}
	// If the slot and ctx.Done() both become ready, select can take the
	// slot. Recheck before handing it to the decoder.
	if ctx.Err() != nil {
		release()
		return nil, false
	}
	return release, true
}

// takeHostAvatarSlot is takeAvatarSlot under a cell host: the host's one
// decoder, in turns by community (design 10-p2-cells.md §10.4.2, T = 1),
// waited for at most avatarSlotWait. Every refusal, whatever its kind (a
// full queue, the wait, the zero key), is ok = false: a pool that will not
// grant the slot never means "decode without one".
func takeHostAvatarSlot(ctx context.Context, pool *fairshare.Pool, key fairshare.ShareKey) (func(), bool) {
	release, err := pool.Acquire(ctx, key)
	if err != nil {
		return nil, false
	}
	if ctx.Err() != nil {
		release()
		return nil, false
	}
	return release, true
}

// readAvatarBody reads the body, bounded by MaxAvatarUploadBytes and a read
// deadline. Nothing else is held while it reads: it runs before the decode
// slot is taken.
func readAvatarBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	// Not every ResponseWriter can set a deadline (a test's cannot); a real
	// connection can, and that is the one a slow sender is on.
	rc := http.NewResponseController(w)
	if rc.SetReadDeadline(time.Now().Add(avatarReadTimeout)) == nil {
		defer func() { _ = rc.SetReadDeadline(time.Time{}) }()
	}
	return io.ReadAll(http.MaxBytesReader(w, r.Body, schema.MaxAvatarUploadBytes))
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
	// The answer depends on who asks: a shared cache must not reuse one
	// caller's picture, or its 304, for another.
	h.Set("Vary", "Authorization")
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
