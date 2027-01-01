package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

const hookTokenBytes = 32

func (s *Server) handleCreateHook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req schema.CreateHookRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the maximum size")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
		return
	}
	if strings.TrimSpace(req.Channel) == "" || req.Principal <= 0 {
		writeError(w, http.StatusBadRequest, "invalid_request", "channel must not be empty and principal must be positive")
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	caller, authed := callerFrom(ctx)
	channel, err := s.store.ChannelByName(ctx, req.Channel)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		logStoreErr(ctx, "hooks: find channel failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	// Without manage_channels a hook goes only into a channel the caller is
	// in (ADR-014 design §7.3), and a name that is no channel gets the
	// answer a channel it is not in gets, so the route is not an oracle on
	// private channels' names (the security review of #1015).
	if authed {
		all, ok := s.canOrFail(w, r, caller, schema.PermManageChannels)
		if !ok {
			return
		}
		if !all {
			in := false
			if err == nil {
				if in, err = s.store.IsChannelMember(ctx, channel.ID, caller.ID); err != nil {
					slog.ErrorContext(ctx, "hooks: check channel membership failed", "error", err)
					writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
					return
				}
			}
			if !in {
				s.denyForbiddenFor(w, r, caller, schema.ErrorCodePermissionDenied,
					"a hook into a channel you are not in needs the manage_channels permission",
					refusedPermission(caller, schema.PermManageChannels))
				return
			}
		}
	}
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusBadRequest, "channel_not_found", "channel not found")
		return
	}
	principal, err := s.store.PrincipalByID(ctx, req.Principal)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusBadRequest, "principal_not_found", "principal not found")
		return
	} else if err != nil {
		slog.ErrorContext(ctx, "hooks: find principal failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	forbidOwner := authed && !isOwner(caller)
	if forbidOwner && principal.IsOwner() {
		s.denyForbidden(w, r, caller, "forbidden", "only an owner may act on an owner")
		return
	}
	// A hook is a posting credential for its principal, so a disabled
	// principal cannot be given one (issue #101).
	if principal.DisabledAt != nil {
		writeError(w, http.StatusConflict, "principal_disabled", "principal is disabled")
		return
	}
	// Nor can a profiled bot (issue #2926, server-chatbots.md §2.2(1)): a
	// hook never posts as one, so one that could never work is not issued.
	// The refusal is audited (TM T13).
	if principal.Kind == store.PrincipalAgent {
		bot, err := s.store.BotStatus(ctx, principal.ID)
		if err != nil {
			slog.ErrorContext(ctx, "hooks: read bot status failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
			return
		}
		if bot.Profiled {
			s.denyForbidden(w, r, caller, schema.ErrorCodeBotRoute, "a hook cannot post as a server bot")
			return
		}
	}
	tokenBytes := make([]byte, hookTokenBytes)
	if _, err := rand.Read(tokenBytes); err != nil {
		slog.ErrorContext(ctx, "hooks: generate token failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	token := base64.RawURLEncoding.EncodeToString(tokenBytes)
	s.authorityWriteGap()
	hook, err := s.store.CreateHookWithFormat(ctx, auditActor(ctx), token, req.Label, req.Format, channel.ID, req.Principal, forbidOwner)
	if s.refuseLostPermission(w, r, caller, err) {
		return
	}
	if errors.Is(err, store.ErrOwnerProtected) {
		s.denyForbidden(w, r, caller, "forbidden", "only an owner may act on an owner")
		return
	}
	if errors.Is(err, store.ErrCredentialInvalid) {
		// The acting credential ended since the request was authenticated.
		writeUnauthenticated(w)
		return
	}
	if room := (*store.TemporaryRoomError)(nil); errors.As(err, &room) {
		// A temporary room takes no hook (issue #3235). Said only to someone
		// in the room or who holds manage_channels (above).
		s.refuseRoom(w, r, room)
		return
	}
	var denied *store.PermissionError
	if errors.As(err, &denied) && errors.Is(err, store.ErrPermissionDenied) {
		// A hook for an agent whose grant the caller lacks (issue #2286).
		s.denyForbiddenFor(w, r, caller, schema.ErrorCodePermissionDenied, denied.Reason, denied.Permission)
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "hooks: create failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	// The one place the token is ever returned; it must not be cached.
	writeSecretJSON(w, http.StatusCreated, schema.CreateHookResponse{ID: hook.ID, Token: token})
}

func (s *Server) handleListHooks(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, authed := callerFrom(ctx)
	hooks, err := s.store.ListHooks(ctx, authed && !isOwner(caller))
	if err != nil {
		slog.ErrorContext(ctx, "hooks: list failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	resp := schema.ListHooksResponseV1{Hooks: hooks}
	if authed {
		// Without manage_channels, a hook posting in a channel the caller is
		// not in is left out and counted (ADR-014 design §7.3, SF-1).
		sight, err := s.channelSightFor(ctx, caller)
		if err != nil {
			slog.ErrorContext(ctx, "hooks: read channel sight failed", "principal", caller.ID, "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
			return
		}
		resp = hooksAsSeen(resp, sight)
	}
	writeJSON(w, http.StatusOK, resp)
}

// hooksAsSeen is resp with only the hooks in channels sight shows; the rest
// are counted in OtherHooks.
func hooksAsSeen(resp schema.ListHooksResponseV1, sight channelSight) schema.ListHooksResponseV1 {
	if sight.all {
		return resp
	}
	shown := make([]schema.HookV1, 0, len(resp.Hooks))
	for _, h := range resp.Hooks {
		if sight.seesName(h.Channel) {
			shown = append(shown, h)
			continue
		}
		resp.OtherHooks++
	}
	resp.Hooks = shown
	return resp
}

// handleRevokeHook revokes a hook by its numeric id (never its token), the way
// credentials are revoked. Revoking an already-revoked hook succeeds.
func (s *Server) handleRevokeHook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := pathID(w, r, "id", "hook")
	if !ok {
		return
	}
	caller, authed := callerFrom(ctx)
	err := s.store.RevokeHook(ctx, auditActor(ctx), id, authed && !isOwner(caller))
	if s.refuseLostPermission(w, r, caller, err) {
		return
	}
	switch {
	case errors.Is(err, store.ErrHookNotFound):
		writeError(w, http.StatusNotFound, "hook_not_found", "hook not found")
		return
	case err != nil:
		slog.ErrorContext(ctx, "hooks: revoke failed", "hook", id, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleIngestHook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	hook, m, ok := s.hookGate(ctx, w, r)
	if !ok {
		return
	}
	// A hook is a posting credential for its agent, so a post through it
	// spends the agent's messages.post budget like any other (issue #80):
	// otherwise a hook would be the way round the limit. Unlike hookGate's
	// refusals this one is not disguised: only a sender holding a working
	// token can reach it, and 429 with Retry-After is what a webhook sender
	// knows how to obey. It is spent here, once, and not at the second gate.
	if limited := s.spendAgentBudget(ctx, hook.PrincipalID, r.Pattern, m, schema.CapabilityMessagesPost); limited != nil {
		writeRateLimited(w, limited)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxMessageBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the maximum size")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "request body is invalid")
		return
	}
	// The body took as long as its sender liked. A hook that was revoked since
	// the gate above, or whose principal was disabled (issue #3426), lost the
	// channel or lost the manifest grant (issue #3482), posts nothing and
	// answers like an unknown token. Not cancelled with the request: a sender
	// that goes away once its body is sent is not a check that failed.
	if hook, _, ok = s.hookGate(context.WithoutCancel(ctx), w, r); !ok {
		return
	}
	// Read after the body too: the post finds its channel by name, and a name
	// read before it could be another channel's by now.
	channel, err := s.store.ChannelByID(ctx, hook.ChannelID)
	if err != nil {
		logStoreErr(ctx, "hooks: find channel failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}

	// Rendered text posts as-is; anything else must be exactly the v1 post
	// shape (schema-first, CLAUDE.md rule 2 — no ingest-only aliases). The
	// author is always the hook's principal, regardless of what was sent.
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	// A Discord- or Slack-format hook reads its vendor's body instead
	// (issue #3036, webhook-adapter.md §13). Every check above is the same
	// for every format, so a refusal there does not depend on it.
	if hook.Format != schema.HookFormatConch {
		s.ingestCompatHook(w, r, hook, channel, mediaType, body)
		return
	}
	var post schema.PostMessageRequestV1
	if mediaType == "text/plain" {
		// A stored body is always valid UTF-8: the JSON routes get that from
		// the decoder, which replaces each byte that is not with U+FFFD, and
		// rendered text must end up the same as if it had been sent that way.
		post = schema.PostMessageRequestV1{Body: validUTF8(string(body))}
	} else if err := decodeHookPost(body, &post); err != nil {
		// A Discord or Slack body sent to a conch hook is told which hook it
		// needs (§13.1); the format is still never chosen from the body.
		if other, ok := looksLikeOtherFormat(body, schema.HookFormatConch); ok {
			writeHookFormatMismatch(w, schema.HookFormatConch, other)
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "request body must be a v1 post message object")
		return
	}
	// A hook posts as its principal without being that principal, so it may
	// not attach files (issue #23): its holder could otherwise publish, and
	// then read, an upload only the principal could see. postMessage refuses
	// the same payload for any post without a verified caller; this route is
	// the one that asserts an author and passes on a payload, so it says no
	// itself rather than rely on where it happens to hand the request.
	if post.Payload != nil && post.Payload.Schema == schema.FileAttachmentV1Name {
		writeError(w, http.StatusBadRequest, errFilesNeedAuth.Code, "a webhook cannot attach files")
		return
	}
	post.AuthorID = hook.PrincipalID
	// The post is stored from the decoded value, not re-encoded into the
	// request body for handlePostMessageV1: json.Marshal writes each <, > and
	// & as a six-byte escape, so a body inside the limit could be measured
	// again over it (issue #238). The limit has applied once, to what the
	// sender sent. This route has no verified caller, so there is no author
	// binding to do; the author is the hook's principal set above.
	if err := post.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.postMessage(w, hookPostRequest(r, channel.Name), post.AuthorID, post.Body, post.Payload, apiV1, store.PostingWebhook)
}

// hookPostRequest is r as the post route is handed it: it names the hook's own
// channel, and has none of the sender's query. A hook posts where it is bound,
// so a channel_id in its address (issue #3736) is ignored like the rest.
func hookPostRequest(r *http.Request, channel string) *http.Request {
	r = r.Clone(r.Context())
	r.URL.RawQuery = ""
	r.SetPathValue("channel", channel)
	return r
}

// hookGate decides whether the hook the request names may post now: the token
// is a hook's, and its principal is enabled, not a profiled bot and, when
// authentication is required, a member of the channel whose manifest, if it is
// an agent, grants the post. handleIngestHook asks it before the body is read
// and again after. When it reports false it has written the response, and has
// audited the refusal of an agent. The manifest is the agent's, for the caller
// to spend the rate limit from; it is empty when none was asked.
func (s *Server) hookGate(ctx context.Context, w http.ResponseWriter, r *http.Request) (store.Hook, schema.AgentManifestV1, bool) {
	var m schema.AgentManifestV1
	fail := func(what string, err error) (store.Hook, schema.AgentManifestV1, bool) {
		slog.ErrorContext(ctx, "hooks: "+what+" failed", "error", err)
		writeInternalError(w)
		return store.Hook{}, schema.AgentManifestV1{}, false
	}
	refuse := func() (store.Hook, schema.AgentManifestV1, bool) {
		writeError(w, http.StatusNotFound, "hook_not_found", "hook not found")
		return store.Hook{}, schema.AgentManifestV1{}, false
	}
	hook, err := s.store.HookByToken(ctx, r.PathValue("token"))
	if errors.Is(err, store.ErrNotFound) {
		return refuse()
	}
	if err != nil {
		return fail("resolve", err)
	}
	// A hook posts as its principal. Disabling the principal switches it off
	// everywhere, in every auth mode, so its hooks stop too and answer exactly
	// like an unknown token (issue #101). Enabling the principal brings them
	// back.
	hookPrincipal, err := s.store.PrincipalByID(ctx, hook.PrincipalID)
	if err != nil {
		return fail("find principal", err)
	}
	if hookPrincipal.DisabledAt != nil {
		return refuse()
	}
	isAgent := hookPrincipal.Kind == store.PrincipalAgent
	// A hook never posts as a profiled bot (issue #2925, server-chatbots.md
	// §2.2(1)). Checked here, right after the token resolves and before the
	// membership, rate-limit (429) and body checks, so such a hook answers
	// exactly like an unknown token whatever it is sent; and again inside
	// the insert transaction (store.ErrHookBotProfiled), so an ingest in
	// flight cannot outlive a profile attached meanwhile. In every auth
	// mode, as for a disabled principal. The refusal is audited.
	if isAgent {
		refusal, err := s.botRefusal(ctx, hookPrincipal.ID, false)
		if err != nil {
			return fail("read bot status", err)
		}
		if refusal != nil {
			s.auditAgentDenial(ctx, hookPrincipal.ID, r.Pattern, schema.CapabilityMessagesPost, hook.ChannelID, refusal.Code)
			return refuse()
		}
	}
	// A hook posts as its principal, so it inherits that principal's channel
	// membership (issue #90): once the principal is removed from the channel,
	// or if it was never a member, the hook stops working and answers exactly
	// like an unknown token. As with every membership check, this applies only
	// when authentication is required.
	if !s.cfg.authRequired() {
		return hook, m, true
	}
	member, err := s.store.IsChannelMember(ctx, hook.ChannelID, hook.PrincipalID)
	if err != nil {
		return fail("check membership", err)
	}
	if !member {
		if isAgent {
			s.auditAgentDenial(ctx, hookPrincipal.ID, r.Pattern, schema.CapabilityMessagesPost, hook.ChannelID, denyNotMember)
		}
		return refuse()
	}
	// A hook bound to an agent posts as that agent, so it is also held to
	// the agent's manifest (issue #79). A refusal is audited and looks
	// like an unknown token to the sender.
	if isAgent {
		var allowed bool
		m, allowed, err = s.agentManifestCheck(ctx, hookPrincipal.ID, r.Pattern, schema.CapabilityMessagesPost, hook.ChannelID, schema.ChannelPermissionPost)
		if err != nil {
			return fail("load manifest", err)
		}
		if !allowed {
			return refuse()
		}
	}
	return hook, m, true
}

// validUTF8 returns s with each byte that is not part of valid UTF-8 replaced
// by U+FFFD, one replacement for each such byte: what encoding/json does when
// it decodes or encodes the same bytes. (strings.ToValidUTF8 replaces a whole
// run of them with one, which would make two stray bytes read as one.)
func validUTF8(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	return string([]rune(s))
}

func decodeHookPost(body []byte, post *schema.PostMessageRequestV1) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(post); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("server: hook body must contain one JSON object")
	}
	return nil
}
