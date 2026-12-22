package cells

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/njdaniel/conch/pkg/schema"
)

// CommunityHeader is echoed on every answer that reached a community
// (ADR-024 Decision 9).
const CommunityHeader = "Conch-Community"

// Router is the instance front: it authenticates against instance.db first,
// then resolves the community, then hands the request to that community's
// unmodified cell under the shadow credential (approach a).
//
// Route families (D3):
//   - /v1/instance/... : instance routes; instance-audience credentials only.
//   - /c/<slug>/...    : community routes.
//   - everything else  : the root, scoped to the default community.
type Router struct {
	inst  *Instance
	cells map[string]*Cell // by community id

	mu      sync.Mutex
	bearers map[bearerKey]string // shadow bearers, memory only

	instanceMux *http.ServeMux
}

type bearerKey struct {
	community string
	shadow    int64
}

// NewRouter builds a router over an instance and its cells.
func NewRouter(inst *Instance, cells ...*Cell) *Router {
	r := &Router{inst: inst, cells: map[string]*Cell{}, bearers: map[bearerKey]string{}}
	for _, c := range cells {
		r.cells[c.ID] = c
	}
	r.buildInstanceMux()
	return r
}

// The uniform refusals. Every unauthenticated answer is the same bytes, and
// every "no such community for you" answer is the same bytes, whatever the
// reason (S-M7, D13).
func writeUnauthenticated(w http.ResponseWriter) {
	writeErr(w, http.StatusUnauthorized, "unauthenticated", "authentication required")
}

func writeNotFound(w http.ResponseWriter) {
	writeErr(w, http.StatusNotFound, "not_found", "not found")
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	var b bytes.Buffer
	if err := json.NewEncoder(&b).Encode(schema.Error{Code: code, Message: msg}); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b.Bytes())
}

func bearerOf(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	if h == "" {
		return "", false
	}
	tok, ok := strings.CutPrefix(h, "Bearer ")
	return tok, ok
}

// ServeHTTP routes one request.
func (rt *Router) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// A client never chooses the community by header.
	r.Header.Del(CommunityHeader)
	path := r.URL.Path
	switch {
	case path == "/v1/instance" || strings.HasPrefix(path, "/v1/instance/"):
		rt.serveInstance(w, r)
	case strings.HasPrefix(path, "/c/"):
		slug, rest, _ := strings.Cut(strings.TrimPrefix(path, "/c/"), "/")
		rt.serveCommunity(w, r, slug, "/"+rest)
	default:
		rt.serveCommunity(w, r, "", path)
	}
}

// errRefused is a refusal the router has already answered.
var errRefused = errors.New("cells: refused")

// serveCommunity serves a community route. slug "" is the root: the default
// community.
func (rt *Router) serveCommunity(w http.ResponseWriter, r *http.Request, slug, rest string) {
	ctx := r.Context()
	root := slug == ""
	tok, hasBearer := bearerOf(r)
	if !hasBearer {
		// Exempt routes (healthz, join, hooks, ...) exist only at the root,
		// where the default cell answers them as today. Under /c/ they are
		// off, and the answer is the same for every slug (D13).
		if !root {
			writeUnauthenticated(w)
			return
		}
		com, ok, err := rt.inst.DefaultCommunity(ctx)
		if err != nil || !ok {
			writeNotFound(w)
			return
		}
		rt.forward(w, r, com.ID, rest, "")
		return
	}
	// Authenticate before resolving the slug.
	cred, err := rt.inst.Resolve(ctx, tok)
	if err != nil {
		writeUnauthenticated(w)
		return
	}
	var (
		com Community
		ok  bool
	)
	if root {
		com, ok, err = rt.inst.DefaultCommunity(ctx)
	} else {
		com, ok, err = rt.inst.CommunityBySlug(ctx, slug)
	}
	if err != nil {
		slog.Error("cells: community lookup failed", "error", err)
		writeErr(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	cell := rt.cells[com.ID]
	// Unknown, suspended, wrong audience and non-member: one answer.
	if !ok || com.State != "active" || cell == nil ||
		(cred.Audience != audienceInstance && cred.Audience != com.ID) {
		writeNotFound(w)
		return
	}
	bearer, shadow, err := rt.shadowBearer(ctx, cred, com, cell)
	switch {
	case errors.Is(err, errNotMember):
		writeNotFound(w)
		return
	case errors.Is(err, errRefused):
		writeUnauthenticated(w)
		return
	case err != nil:
		slog.Error("cells: shadow failed", "community", com.ID, "error", err)
		writeErr(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	// "Sign out of this community": write the terminal record first, then
	// let the cell revoke its shadow (§4.5 shadow revocation row).
	if r.Method == http.MethodDelete && rest == "/v1/credentials/current" {
		if err := rt.inst.RecordShadowRevocation(ctx, cred.ID, com.ID); err != nil {
			slog.Error("cells: shadow revocation failed", "error", err)
			writeErr(w, http.StatusInternalServerError, "internal", "internal error")
			return
		}
		rt.forget(com.ID, shadow.ID)
	}
	rt.forward(w, r, com.ID, rest, bearer)
}

var errNotMember = errors.New("cells: not a member")

// shadowBearer finds, or mints, the shadow of cred in com and returns the
// bearer the cell will see. It refuses (errRefused) a terminal pair and an
// instance credential issued before the community's last restore, and it
// never re-mints either.
func (rt *Router) shadowBearer(ctx context.Context, cred Credential, com Community, cell *Cell) (string, Shadow, error) {
	link, ok, err := rt.inst.LinkOf(ctx, cred.AccountID, com.ID)
	if err != nil {
		return "", Shadow{}, err
	}
	if !ok || link.State != "live" {
		return "", Shadow{}, errNotMember
	}
	// The link is checked both ways on every request: a ref the cell does
	// not hold for that principal is no link (T-M2).
	ref, ok, err := cell.LinkRef(ctx, link.PrincipalID)
	if err != nil {
		return "", Shadow{}, err
	}
	if !ok || !bytes.Equal(ref, link.Ref) {
		return "", Shadow{}, errNotMember
	}
	terminal, err := rt.inst.ShadowRevoked(ctx, cred.ID, com.ID)
	if err != nil {
		return "", Shadow{}, err
	}
	if terminal {
		return "", Shadow{}, errRefused
	}
	// Only credentials issued at or after the community's last restore may
	// enter it. Checked on every request, not only at mint: a restored file
	// can hold a live shadow from the backup, and the restore row's
	// revoke-all step (§4.5 step 4) runs after the swap.
	if cred.CreatedAt.Before(com.RestoreGenerationAt) {
		return "", Shadow{}, errRefused
	}
	sh, found, err := cell.ShadowFor(ctx, cred.ID)
	if err != nil {
		return "", Shadow{}, err
	}
	if found && sh.Revoked {
		// Revoked inside the cell (an operator revoke, a role change, a
		// disable): record it so it stays terminal whatever the cell file
		// becomes, and refuse. Never re-mint.
		if err := rt.inst.RecordShadowRevocation(ctx, cred.ID, com.ID); err != nil {
			return "", Shadow{}, err
		}
		rt.forget(com.ID, sh.ID)
		return "", Shadow{}, errRefused
	}
	if found && sh.PrincipalID != link.PrincipalID {
		// A shadow bound to another principal than the link names: the
		// cell and the instance disagree. Fail closed.
		return "", Shadow{}, errRefused
	}
	if !found {
		if sh, err = cell.MintShadow(ctx, cred.ID, link.PrincipalID, cred.ExpiresAt); err != nil {
			return "", Shadow{}, err
		}
	}
	key := bearerKey{com.ID, sh.ID}
	// First use after start rekeys the shadow. The lock spans the rekey so
	// the cell's hash and the cached bearer always agree.
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if b, have := rt.bearers[key]; have {
		return b, sh, nil
	}
	b, err := cell.RekeyShadow(ctx, sh.ID)
	if errors.Is(err, ErrInvalid) {
		return "", Shadow{}, errRefused
	}
	if err != nil {
		return "", Shadow{}, err
	}
	rt.bearers[key] = b
	return b, sh, nil
}

func (rt *Router) forget(community string, shadow int64) {
	rt.mu.Lock()
	delete(rt.bearers, bearerKey{community, shadow})
	rt.mu.Unlock()
}

// forward hands the request to the community's cell with the prefix
// stripped. The instance token never reaches a cell: Authorization is
// replaced by the shadow bearer, or removed.
func (rt *Router) forward(w http.ResponseWriter, r *http.Request, communityID, rest, bearer string) {
	cell := rt.cells[communityID]
	r2 := r.Clone(r.Context())
	r2.URL.Path = rest
	r2.URL.RawPath = ""
	r2.RequestURI = ""
	r2.Header.Del("Authorization")
	if bearer != "" {
		r2.Header.Set("Authorization", "Bearer "+bearer)
	}
	w.Header().Set(CommunityHeader, communityID)
	cell.Handler().ServeHTTP(w, r2)
}

// instanceRoute is one route of the instance family.
type instanceRoute struct {
	method, pattern string
	// bearerless routes are found by the token in their path (codes,
	// hooks): any Authorization header is ignored, so a community
	// credential gains nothing there (06 §6.1).
	bearerless bool
	handle     func(rt *Router, w http.ResponseWriter, r *http.Request, cred Credential)
}

// instanceRoutes is the spike's instance family. The D12 wire shapes
// (InstanceMeV1 and friends) are not in pkg/schema yet, so the spike answers
// with status codes only: no hand-rolled bodies.
var instanceRoutes = []instanceRoute{
	{method: http.MethodGet, pattern: "/v1/instance/me", handle: answerNoContent},
	{method: http.MethodGet, pattern: "/v1/instance/me/communities", handle: answerNoContent},
	{method: http.MethodGet, pattern: "/v1/instance/me/sessions", handle: answerNoContent},
	{method: http.MethodDelete, pattern: "/v1/instance/me/sessions/current", handle: (*Router).signOutEverywhere},
	{method: http.MethodPost, pattern: "/v1/instance/me/password", handle: answerNoContent},
	{method: http.MethodPost, pattern: "/v1/instance/me/recovery-codes", handle: answerNoContent},
	{method: http.MethodPost, pattern: "/v1/instance/push/registrations", handle: answerNoContent},
	{method: http.MethodGet, pattern: "/v1/instance/notifications/pending", handle: answerNoContent},
	{method: http.MethodGet, pattern: "/v1/instance/codes/{code}", bearerless: true, handle: answerUnknownCode},
	{method: http.MethodPost, pattern: "/v1/instance/hooks/{token}", bearerless: true, handle: answerUnknownCode},
}

func answerNoContent(_ *Router, w http.ResponseWriter, _ *http.Request, _ Credential) {
	w.WriteHeader(http.StatusNoContent)
}

// answerUnknownCode is the one answer for an unknown, revoked or suspended
// code or hook (06 §6.1). The spike has no CODE_INDEX yet (slice 2).
func answerUnknownCode(_ *Router, w http.ResponseWriter, _ *http.Request, _ Credential) {
	writeNotFound(w)
}

// signOutEverywhere revokes the instance credential first (the resolver
// refuses it from this commit), then fans out to every cell.
func (rt *Router) signOutEverywhere(w http.ResponseWriter, r *http.Request, cred Credential) {
	ctx := r.Context()
	if err := rt.inst.RevokeCredential(ctx, cred.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	// Fan-out failures are left to the repair pass: access is already gone.
	_ = rt.Repair(ctx)
	w.WriteHeader(http.StatusNoContent)
}

func (rt *Router) buildInstanceMux() {
	rt.instanceMux = http.NewServeMux()
	for _, ir := range instanceRoutes {
		rt.instanceMux.HandleFunc(ir.method+" "+ir.pattern, func(w http.ResponseWriter, r *http.Request) {
			if ir.bearerless {
				ir.handle(rt, w, r, Credential{})
				return
			}
			tok, ok := bearerOf(r)
			if !ok {
				writeUnauthenticated(w)
				return
			}
			cred, err := rt.inst.Resolve(r.Context(), tok)
			// A community-audience credential is refused on every instance
			// route, with the same answer as no credential at all.
			if err != nil || cred.Audience != audienceInstance {
				writeUnauthenticated(w)
				return
			}
			ir.handle(rt, w, r, cred)
		})
	}
}

func (rt *Router) serveInstance(w http.ResponseWriter, r *http.Request) {
	if _, pattern := rt.instanceMux.Handler(r); pattern == "" {
		writeNotFound(w)
		return
	}
	rt.instanceMux.ServeHTTP(w, r)
}

// Repair is the shadow half of the §4.5 repair pass, over every cell:
//   - a SHADOW_REVOCATION row whose shadow is live: revoke it in the cell;
//   - a shadow revoked in the cell with no SHADOW_REVOCATION row: write it;
//   - a shadow whose instance credential is dead: revoke it.
//
// It never mints and never un-revokes.
func (rt *Router) Repair(ctx context.Context) error {
	var errs []error
	for id, cell := range rt.cells {
		shadows, err := cell.Shadows(ctx)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, sh := range shadows {
			if sh.Revoked {
				errs = append(errs, rt.inst.RecordShadowRevocation(ctx, sh.InstanceCredentialID, id))
				continue
			}
			terminal, err := rt.inst.ShadowRevoked(ctx, sh.InstanceCredentialID, id)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			_, err = rt.inst.CredentialByID(ctx, sh.InstanceCredentialID)
			dead := errors.Is(err, ErrInvalid)
			if err != nil && !dead {
				errs = append(errs, err)
				continue
			}
			if terminal || dead {
				if !terminal {
					errs = append(errs, rt.inst.RecordShadowRevocation(ctx, sh.InstanceCredentialID, id))
				}
				errs = append(errs, cell.RevokeShadow(ctx, sh.ID))
				rt.forget(id, sh.ID)
			}
		}
	}
	return errors.Join(errs...)
}
