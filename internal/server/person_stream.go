package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The per-person events stream (issue #2040, child of #2013; ADR-017 and
// docs/design/direct-messages.md §2.3).
//
// GET /v1/events/person/ws is scoped to one signed-in person, not to a
// channel. A member with no channel open still gets their direct-message
// frames and incoming-call rings on it.
//
// Why a route of its own, not /v1/events/ws without ?channel=: the channel
// socket's hub, its subscription and every frame it builds are keyed by a
// channel, and its checks (membership, manifest, roster) are the channel's.
// Making channel optional would put a second, person-scoped mode inside code
// whose one job is to carry channel documents, and "this socket never carries
// a channel frame" would depend on a branch inside it. Here it is structural:
// the only way a frame reaches a socket is through a registered DM frame, a
// committed call revision, a translation frame (below), or one of the
// two signals without content: the owner's own block-list signal
// (notifyBlocksChanged) and the direct-message settings signal
// (notifyDMSettingsChanged). It carries no
// channel's message, roster or event stream; the one exception is a reader's
// own translation of a channel message, addressed to that reader and checked
// against their current access before it is written.
//
// What a socket sends, in order: conch.person_stream_hello.v1 (its own
// instance id), conch.dm_snapshot.v1, a private call snapshot (sent again
// mid-stream, in place of a call revision, when a directory-visibility
// change moves whether this person sees a call), then the
// frames addressed to its principal and the heartbeat every socket gets
// (conch.heartbeat.v1, keepalive.go), which a client's silence watchdog lives
// on and which names no one. Frames are addressed by principal id:
// a frame published for principal 7 reaches only 7's sockets. A frame that
// arrives while the snapshot is being taken is held and sent after it; a DM
// frame for a conversation at or below the Revision the snapshot reported for
// that conversation is already reflected in the snapshot and is not sent
// (DMSnapshotV1: the ordering is per conversation, by Revision; there is no
// global high-water mark). What a socket missed while it was away is not
// replayed here: the client reads it from GET /v1/dms/{c}/changes?after=.
//
// conch.blocks_changed.v1 (issue #3710) goes to the owner's sockets when a
// block or unblock of theirs took effect, and to no one else's. It is owed as
// a flag, so changes that pile up owe one frame. A change made while the
// stream is opening is sent after the snapshots. One made while no socket was
// open is not replayed: the client reads GET /v1/blocks when the stream opens.
//
// conch.dm_settings_changed.v1 (issue #3782) goes to one person's sockets when
// their own direct-message switch was turned, and to everybody's when the
// server-wide one was. It is owed as a flag too, and sent after the snapshots
// if the stream is still opening. It names nobody and no value, and it is not
// a DM frame: dmFrameAccess, which refuses everything while direct messages
// are off, does not judge it. The client reads the DM snapshot again.
//
// Delivery needs current access, decided when a frame is about to be written,
// not when it was queued (direct-messages.md §3.2). The credential must be
// live, the person enabled, and dmFrameAccess must allow the frame. A block
// leaves private signals and author echoes eligible and allows peer message
// changes whose revision is still readable through /changes. A frame whose
// access check denies it is dropped. A failed check closes the socket and
// the client reconnects and re-reads.
//
// Who may open it: a verified human member's own credential, one the person
// made for themselves (selfMadeCredentialRoutes, provenance.go). The guard
// refuses an agent with 403 forbidden before checking credential provenance.
// A person using a credential made by someone else is refused with 403
// own_sign_in_required. The stream also refuses guests with 403
// guest_not_allowed. These checks precede the upgrade.
//
// Revocation: principalDisabled, authChanged, guestsEnded and
// credentialRevoked close the sockets at once through dropPrincipalAll and
// dropCredential, as for channel sockets; and the interval re-check and the
// re-check before each write close a socket whose credential or
// principal lapsed without a drop reaching it (fail closed).
//
// Chat translation (issue #2836) adds two kinds. translation_ready carries a
// reader's own translation of a channel message they asked for: the one
// channel content this socket carries; or of a direct message (issue #2838).
// It is queued only by
// publishTranslation, never by publish, and before each is written the
// socket asks translationDeliverable whether the reader may still read the
// message at that revision with that provider, and has consented to it
// (fail closed: TestTranslationNoFrameWithoutAccess). translation_reset
// names no one and no message and goes to every socket.
//
// This file holds no DM visibility rule and no SQL beyond the credential and
// principal re-checks. DM handlers compute recipients against current state
// and publish committed changes. The snapshot comes from the same source as
// REST recovery (dm_sync.go).

const (
	// personQueueMax bounds the frames waiting for one socket. A socket that
	// falls this far behind is closed (slow consumer) rather than allowed to
	// hold memory or slow a writer; it reconnects and gets a fresh snapshot.
	personQueueMax = 256
)

// personDoc is a document the stream can carry.
type personDoc interface{ Validate() error }

// personFrameKind is one entry of the stream's frame-kind registry. A frame
// kind is a schema this stream may carry; publish refuses a document no entry
// accepts, so a channel document (or any other) cannot be sent on it by
// mistake. Call frames are built separately for the receiving credential.
type personFrameKind struct {
	// schema is the schema name the frame carries, for logs.
	schema string
	// accept reports whether doc is this kind's document, the DM conversation
	// it concerns and the conversation Revision it carries (0 for a kind with
	// none; used to drop a change the snapshot already reflects).
	accept func(doc personDoc) (dmKey, bool)
}

// dmKey identifies the conversation, the message author and revision, or the
// owner of reader-private data. Zero means the field does not apply.
type dmKey struct {
	conversationID int64
	revision       int64
	authorID       int64
	readerID       int64
}

// kindOf builds the registry entry for document type T.
func kindOf[T personDoc](name string, key func(T) dmKey) personFrameKind {
	return personFrameKind{schema: name, accept: func(doc personDoc) (dmKey, bool) {
		d, ok := doc.(T)
		if !ok {
			return dmKey{}, false
		}
		return key(d), true
	}}
}

func messageKey(m schema.DMMessageV1) dmKey {
	return dmKey{conversationID: m.ConversationID, revision: m.Revision, authorID: m.AuthorID}
}

// readerDMChange binds a change signal to the reader whose projection changed.
// Publishers take readerID from the changed row or its visibility check,
// independently of the addressee. Only DMChangedV1 is encoded on the wire.
type readerDMChange struct {
	schema.DMChangedV1
	readerID int64
}

func (d readerDMChange) Validate() error {
	if d.readerID <= 0 {
		return errors.New("DM change requires a reader")
	}
	if !d.Kind.Valid() {
		return errors.New("unrecognized DM change kind")
	}
	return d.DMChangedV1.Validate()
}

// personFrameKinds is the registry. Only the frames of ADR-017 that are
// addressed to one person belong here. The hello and the snapshot are the
// socket's own and are not published, so they are not in it.
var personFrameKinds = []personFrameKind{
	kindOf(schema.DMMessageSchemaV1, messageKey),
	kindOf(schema.DMMessageEditedSchemaV1, func(f schema.DMMessageEditedV1) dmKey { return messageKey(f.Message) }),
	kindOf(schema.DMMessageRemovedSchemaV1, func(f schema.DMMessageRemovedV1) dmKey { return messageKey(f.Message) }),
	// A change signal names a conversation but no revision: it is never
	// dropped as a duplicate (it only asks the client to re-read).
	kindOf(schema.DMChangedSchemaV1, func(f readerDMChange) dmKey {
		return dmKey{conversationID: f.ConversationID, readerID: f.readerID}
	}),
	// Chat translation (issue #2836): a reader's own translation outcome,
	// only through publishTranslation, which binds the reference the socket
	// checks before writing; and the reset, which names no one and no
	// message.
	kindOf(schema.TranslationReadySchemaV1, func(translationReadyFrame) dmKey { return dmKey{} }),
	kindOf(schema.TranslationResetSchemaV1, func(schema.TranslationResetV1) dmKey { return dmKey{} }),
}

// translationReadyFrame binds a ready frame to what its delivery check needs.
// Only TranslationReadyV1 is encoded on the wire.
type translationReadyFrame struct {
	schema.TranslationReadyV1
	ref translationRef
}

func (f translationReadyFrame) Validate() error {
	if f.ref.providerID == "" || f.ref.messageID <= 0 {
		return errors.New("a translation frame needs its delivery reference")
	}
	return f.TranslationReadyV1.Validate()
}

// personFrame is an encoded DM frame or a reference to a persisted call
// revision. A call document is built only when its socket can write it.
type personFrame struct {
	raw []byte
	key dmKey // the DM conversation and revision it carries

	callID       string
	callRevision int64

	// translation, when set, is a ready frame's reference: the socket asks
	// translationDeliverable before writing it.
	translation *translationRef

	// once marks a signal to read again that says the same each time: a
	// socket with an equal one waiting needs no second (enqueue).
	once bool
}

var errPersonFrameKind = errors.New("server: a document that is not a person-stream frame")

// newPersonFrame validates and encodes doc if a registered kind accepts it.
func newPersonFrame(doc personDoc) (personFrame, error) {
	for _, k := range personFrameKinds {
		key, ok := k.accept(doc)
		if !ok {
			continue
		}
		if err := doc.Validate(); err != nil {
			return personFrame{}, fmt.Errorf("server: person stream %s frame: %w", k.schema, err)
		}
		raw, err := json.Marshal(doc)
		if err != nil {
			return personFrame{}, fmt.Errorf("server: encode person stream %s frame: %w", k.schema, err)
		}
		return personFrame{raw: raw, key: key}, nil
	}
	return personFrame{}, fmt.Errorf("%w: %T", errPersonFrameKind, doc)
}

// personHub is the registry of person-stream sockets.
type personHub struct {
	mu     sync.Mutex
	subs   map[*personSub]struct{}
	closed bool
}

func newPersonHub() *personHub {
	return &personHub{subs: make(map[*personSub]struct{})}
}

// personSub is one socket's subscription. queue and gone are guarded by
// hub.mu.
type personSub struct {
	hub          *personHub
	principalID  int64
	credentialID int64
	// instanceID is the socket's own id (PersonStreamHelloV1).
	instanceID string
	// wake has room for one signal; writers only ever send non-blocking.
	wake    chan struct{}
	dropped chan struct{}
	queue   []personFrame
	gone    bool
	// resnapshot is owed: a directory-visibility change may have moved what
	// this person sees of a call. It is a flag, not a frame, so any number of
	// changes owe one re-read (as the events hub coalesces its own signals),
	// and it carries no call: the socket's read decides what is sent.
	resnapshot bool
	// blocksChanged is owed one conch.blocks_changed.v1
	// (notifyBlocksChanged, issue #3710): a flag, as resnapshot is.
	blocksChanged bool
	// dmSettingsChanged is owed one conch.dm_settings_changed.v1
	// (notifyDMSettingsChanged, issue #3782): a flag, as resnapshot is.
	dmSettingsChanged bool
}

// newInstanceID is 128 random bits as lowercase hex.
func newInstanceID() (string, error) {
	var b [schema.PersonStreamInstanceIDLen / 2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("server: person stream instance id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// subscribe registers a socket. After closeAll it returns one that is
// already dropped.
func (h *personHub) subscribe(principalID, credentialID int64, instanceID string) *personSub {
	sub := &personSub{hub: h, principalID: principalID, credentialID: credentialID, instanceID: instanceID, wake: make(chan struct{}, 1), dropped: make(chan struct{})}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		sub.gone = true
		close(sub.dropped)
		return sub
	}
	h.subs[sub] = struct{}{}
	return sub
}

func (sub *personSub) cancel() {
	sub.hub.mu.Lock()
	defer sub.hub.mu.Unlock()
	delete(sub.hub.subs, sub)
}

// dropLocked closes sub's dropped channel once. h.mu is held.
func (h *personHub) dropLocked(sub *personSub) {
	if sub.gone {
		return
	}
	sub.gone = true
	sub.queue = nil
	close(sub.dropped)
}

// publish queues doc for every socket of principalID and for no one else. It
// never blocks and never reads the store. A socket whose queue is full is
// dropped (slow consumer). It reports an error, and sends nothing, for a
// document no registered kind accepts or that fails its Validate.
func (h *personHub) publish(principalID int64, doc personDoc) error {
	if principalID <= 0 {
		return errors.New("server: person stream frame has no addressee")
	}
	if _, ready := doc.(translationReadyFrame); ready {
		// A translation goes only through publishTranslation, which binds
		// the reference the socket checks before writing it.
		return errors.New("server: a translation frame is published by publishTranslation only")
	}
	f, err := newPersonFrame(doc)
	if err != nil {
		return err
	}
	if f.key.readerID != 0 && f.key.readerID != principalID {
		return errors.New("server: DM change addressed to a different reader")
	}
	if change, ok := doc.(readerDMChange); ok {
		f.once = change.Kind == schema.DMChangeParticipant
	}
	h.enqueue(principalID, f)
	return nil
}

// publishTranslation queues a ready frame for principalID's sockets, each
// written only if translationDeliverable still allows it then.
func (h *personHub) publishTranslation(principalID int64, doc schema.TranslationReadyV1, ref translationRef) error {
	if principalID <= 0 {
		return errors.New("server: translation frame has no addressee")
	}
	f, err := newPersonFrame(translationReadyFrame{TranslationReadyV1: doc, ref: ref})
	if err != nil {
		return err
	}
	f.translation = &ref
	h.enqueue(principalID, f)
	return nil
}

// publishAll queues doc, a frame that names no one, for every socket: the
// translation reset. A ready frame never goes this way.
func (h *personHub) publishAll(doc schema.TranslationResetV1) {
	f, err := newPersonFrame(doc)
	if err != nil {
		slog.Error("server: built an invalid translation reset", "error", err)
		return
	}
	h.mu.Lock()
	ids := make(map[int64]bool, len(h.subs))
	for sub := range h.subs {
		ids[sub.principalID] = true
	}
	h.mu.Unlock()
	for id := range ids {
		h.enqueue(id, f)
	}
}

// listening reports who has a person socket, as of now.
func (h *personHub) listening() func(principalID int64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	ids := make(map[int64]bool, len(h.subs))
	for sub := range h.subs {
		if !sub.gone {
			ids[sub.principalID] = true
		}
	}
	return func(principalID int64) bool { return ids[principalID] }
}

func (h *personHub) enqueue(principalID int64, f personFrame) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs {
		if sub.principalID != principalID || sub.gone {
			continue
		}
		if f.once && slices.ContainsFunc(sub.queue, func(waiting personFrame) bool { return bytes.Equal(waiting.raw, f.raw) }) {
			continue
		}
		if len(sub.queue) >= personQueueMax {
			h.dropLocked(sub)
			continue
		}
		sub.queue = append(sub.queue, f)
		select {
		case sub.wake <- struct{}{}:
		default:
		}
	}
}

// take returns what is waiting and empties it, or live=false once dropped.
func (sub *personSub) take() (frames []personFrame, live bool) {
	sub.hub.mu.Lock()
	defer sub.hub.mu.Unlock()
	if sub.gone {
		return nil, false
	}
	frames, sub.queue = sub.queue, nil
	return frames, true
}

// notifyBlocksChanged owes every person socket of ownerID one
// conch.blocks_changed.v1 (issue #3710): their answer to GET /v1/blocks
// changed. It is the owner's alone: no other principal's socket, the blocked
// principal's least of all, is flagged or woken. It never blocks and never
// reads the store. A zero id matches nothing.
func (h *personHub) notifyBlocksChanged(ownerID int64) {
	if ownerID == 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs {
		if sub.gone || sub.principalID != ownerID {
			continue
		}
		sub.blocksChanged = true
		select {
		case sub.wake <- struct{}{}:
		default:
		}
	}
}

// notifyDMSettingsChanged owes every person socket of principalID one
// conch.dm_settings_changed.v1 (issue #3782): their own direct-message switch
// was turned. No other principal's socket is flagged or woken, so nobody they
// write with learns of it. It never blocks and never reads the store.
func (h *personHub) notifyDMSettingsChanged(principalID int64) {
	if principalID <= 0 {
		return // not a principal: nobody, and never everybody
	}
	h.oweDMSettings(func(sub *personSub) bool { return sub.principalID == principalID })
}

// notifyAllDMSettingsChanged is notifyDMSettingsChanged for the server-wide
// switch: it applies to everybody, so every person socket is owed the signal.
func (h *personHub) notifyAllDMSettingsChanged() {
	h.oweDMSettings(func(*personSub) bool { return true })
}

func (h *personHub) oweDMSettings(concerns func(*personSub) bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs {
		if sub.gone || !concerns(sub) {
			continue
		}
		sub.dmSettingsChanged = true
		select {
		case sub.wake <- struct{}{}:
		default: // already signalled
		}
	}
}

// takeDMSettings reports and clears an owed conch.dm_settings_changed.v1.
func (sub *personSub) takeDMSettings() bool {
	sub.hub.mu.Lock()
	defer sub.hub.mu.Unlock()
	owed := sub.dmSettingsChanged && !sub.gone
	sub.dmSettingsChanged = false
	return owed
}

// takeBlocks reports and clears an owed conch.blocks_changed.v1.
func (sub *personSub) takeBlocks() bool {
	sub.hub.mu.Lock()
	defer sub.hub.mu.Unlock()
	owed := sub.blocksChanged && !sub.gone
	sub.blocksChanged = false
	return owed
}

// dropPrincipalAll closes principalID's person sockets. A zero principal
// matches nothing.
func (h *personHub) dropPrincipalAll(principalID int64) {
	if principalID == 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs {
		if sub.principalID == principalID {
			h.dropLocked(sub)
		}
	}
}

// dropCredential closes the person sockets opened with credentialID; the
// principal's sockets through its other credentials stay. A zero credential
// matches nothing.
func (h *personHub) dropCredential(credentialID int64) {
	if credentialID == 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs {
		if sub.credentialID == credentialID {
			h.dropLocked(sub)
		}
	}
}

// closeAll drops every socket and refuses new ones: shutdown.
func (h *personHub) closeAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for sub := range h.subs {
		h.dropLocked(sub)
	}
}

func (h *personHub) isClosed() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closed
}

// dmSnapshotSource builds the reader's DM snapshot with unread counts. A socket
// calls it after subscribing so that a frame published during the read is queued.
type dmSnapshotSource func(ctx context.Context, principalID int64) (personDMSnapshot, error)

type personDMSnapshot struct {
	doc schema.DMSnapshotV1
	// emptyViewers records the reader whose persisted state makes a
	// conversation without messages visible to them.
	emptyViewers map[int64]int64
}

// dmFrameAccess checks the recipient's live access to the conversation and
// whether any peer revision is still readable. A missing hook denies live
// DM frames.
type dmFrameAccess func(ctx context.Context, principalID, conversationID, peerRevision int64) (bool, error)

// emptyDMSnapshot is the fallback when either DM stream hook is missing.
func (s *Server) emptyDMSnapshot(_ context.Context, _ int64) (schema.DMSnapshotV1, error) {
	return schema.DMSnapshotV1{
		Schema:        schema.DMSnapshotSchemaV1,
		Conversations: []schema.DMConversationV1{},
		TakenAt:       schema.NewTimestamp(s.now()),
	}, nil
}

// personSnapshot validates that the recovery snapshot belongs to its reader.
// The snapshot includes retained conversations, including blocked pairs.
// The separate access hook governs live changes. With either hook missing
// the socket opens with the empty fallback.
func (s *Server) personSnapshot(ctx context.Context, principalID int64) (schema.DMSnapshotV1, error) {
	if s.dmSnapshotSource == nil || s.dmFrameAccess == nil {
		return s.emptyDMSnapshot(ctx, principalID)
	}
	result, err := s.dmSnapshotSource(ctx, principalID)
	if err != nil {
		return schema.DMSnapshotV1{}, err
	}
	snap := result.doc
	if err := snap.Validate(); err != nil {
		return schema.DMSnapshotV1{}, err
	}
	for _, c := range snap.Conversations {
		// Validate pins a two-person pair and a peer who is one of its
		// members. The reader is the other member.
		if c.PeerID == principalID || !slices.Contains(c.ParticipantIDs, principalID) {
			return schema.DMSnapshotV1{}, errors.New("person stream: snapshot row belongs to a different reader")
		}
		if c.CreatedAt == nil && result.emptyViewers[c.ID] != principalID {
			return schema.DMSnapshotV1{}, errors.New("person stream: empty conversation has no matching viewer state")
		}
	}
	return snap, nil
}

// personStreamCaller reads the identity admitted by requireDMCredential and
// checks the upgrade request. With authentication off there is no caller.
func personStreamCaller(w http.ResponseWriter, r *http.Request) (store.Principal, int64, bool) {
	caller, ok := callerFrom(r.Context())
	if !ok {
		writeError(w, http.StatusBadRequest, schema.ErrorCodeDMRequireAuth, "the person stream requires authentication")
		return store.Principal{}, 0, false
	}
	credID, ok := credentialIDFrom(r.Context())
	if !ok {
		writeUnauthenticated(w)
		return store.Principal{}, 0, false
	}
	if caller.DisabledAt != nil || caller.HiddenAt != nil {
		writeUnauthenticated(w)
		return store.Principal{}, 0, false
	}
	// An ordinary HTTP request cannot upgrade.
	if len(r.Header.Values("Upgrade")) == 0 {
		w.Header().Set("Connection", "Upgrade")
		w.Header().Set("Upgrade", "websocket")
		http.Error(w, "a WebSocket upgrade is required", http.StatusUpgradeRequired)
		return store.Principal{}, 0, false
	}
	return caller, credID, true
}

// personStillAllowed reports whether the principal and the credential are
// still good: a live credential, and a person who is human, enabled, visible
// and not a guest. It fails closed: a store error is "no".
func (s *Server) personStillAllowed(ctx context.Context, principalID, credID int64) (ok bool, reason schema.SocketCloseReason, text string, err error) {
	cctx, cancel := context.WithTimeout(ctx, wsRecheckTimeout)
	defer cancel()
	p, err := s.store.PrincipalByID(cctx, principalID)
	switch {
	case errors.Is(err, store.ErrNotFound): // what PrincipalByID returns for a principal that is gone
		return false, schema.SocketCloseRevoked, reasonCredentialInvalid, nil
	case err != nil:
		return false, schema.SocketCloseError, "principal check failed", err
	case p.Kind != store.PrincipalHuman || p.IsGuest() || p.DisabledAt != nil || p.HiddenAt != nil:
		return false, schema.SocketCloseRevoked, reasonCredentialInvalid, nil
	}
	live, err := s.store.CredentialLive(cctx, credID)
	if err != nil {
		return false, schema.SocketCloseError, "credential check failed", err
	}
	if !live {
		return false, schema.SocketCloseRevoked, reasonCredentialInvalid, nil
	}
	return true, "", "", nil
}

// handlePersonEventsWS serves GET /v1/events/person/ws. The route takes a
// ticket, as the channel socket does: it is the socket a browser opens.
//
// It follows events_ws.go: the subscription is registered before the last
// checks, so a disable or a revoke that commits in between closes it, and
// nothing is upgraded for a refusal.
func (s *Server) handlePersonEventsWS(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, credID, ok := personStreamCaller(w, r)
	if !ok || !s.admitPersonConnect(w, credID) {
		return
	}
	instanceID, err := newInstanceID()
	if err != nil {
		slog.ErrorContext(ctx, "person stream: no instance id", "error", err)
		writeInternalError(w)
		return
	}
	sub := s.person.subscribe(caller.ID, credID, instanceID)
	defer sub.cancel()
	allowed, _, _, err := s.personStillAllowed(ctx, caller.ID, credID)
	switch {
	case err != nil:
		slog.ErrorContext(ctx, "person stream: check failed", "principal", caller.ID, "error", err)
		writeInternalError(w)
		return
	case !allowed:
		writeUnauthenticated(w)
		return
	}
	// The snapshot is taken after the subscription, so a frame published
	// while it is being built is queued, and sent after it unless the
	// snapshot already reflects it (its conversation's Revision).
	snap, err := s.personSnapshot(ctx, caller.ID)
	if err != nil {
		slog.ErrorContext(ctx, "person stream: snapshot failed", "principal", caller.ID, "error", err)
		writeInternalError(w)
		return
	}
	allowed, _, _, err = s.personStillAllowed(ctx, caller.ID, credID)
	switch {
	case err != nil:
		slog.ErrorContext(ctx, "person stream: check after snapshot failed", "principal", caller.ID, "error", err)
		writeInternalError(w)
		return
	case !allowed:
		writeUnauthenticated(w)
		return
	}
	conn, ctx, done, ok := s.acceptSocket(w, r)
	if !ok {
		return
	}
	defer done()
	ticker := time.NewTicker(s.credRecheckInterval)
	defer ticker.Stop()
	ps := &personStream{s: s, conn: conn, sub: sub, principalID: caller.ID, credID: credID, snapRevisions: snapshotRevisions(snap)}
	ps.run(ctx, snap, ticker.C)
}

// personStream is one open person socket.
type personStream struct {
	s           *Server
	conn        *websocket.Conn
	sub         *personSub
	principalID int64
	credID      int64
	// snapRevisions is the Revision the snapshot reported for each
	// conversation it lists: a frame for one of them at or below it is
	// already in the snapshot. A conversation the snapshot does not list has
	// no entry, and its frames are all sent.
	snapRevisions map[int64]int64
	// call is the last call projection sent to this socket, including the
	// live attempt from its snapshot. Only one attempt per person can be live.
	call *schema.PrivateCallV1
}

func snapshotRevisions(snap schema.DMSnapshotV1) map[int64]int64 {
	revs := make(map[int64]int64, len(snap.Conversations))
	for _, c := range snap.Conversations {
		revs[c.ID] = c.Revision
	}
	return revs
}

// run sends the hello, the snapshot and then frames until the peer leaves,
// the subscription is dropped or the credential or person lapses.
func (p *personStream) run(ctx context.Context, snap schema.DMSnapshotV1, recheck <-chan time.Time) {
	ctx = p.s.keepAlive(ctx, p.conn, true)
	hello := schema.PersonStreamHelloV1{Schema: schema.PersonStreamHelloSchemaV1, InstanceID: p.sub.instanceID}
	if !p.sendDoc(ctx, hello) || !p.sendDoc(ctx, snap) || !p.sendPrivateCallSnapshot(ctx) {
		return
	}
	for {
		fanOutGive(ctx) // see eventsStream.run
		select {
		case <-ctx.Done():
			closeWS(ctx, p.conn, schema.SocketCloseClient, websocket.StatusNormalClosure, "")
			return
		case <-recheck:
			if !p.stillAllowed(ctx) {
				return
			}
		case <-p.sub.wake:
			fanOutTake(ctx)
			if !p.flush(ctx) {
				return
			}
		case <-p.sub.dropped:
			p.s.closePersonDropped(ctx, p.conn, p.principalID, p.credID)
			return
		}
	}
}

// stillAllowed closes the socket and reports false if the credential or the
// person lapsed.
func (p *personStream) stillAllowed(ctx context.Context) bool {
	ok, reason, text, err := p.s.personStillAllowed(ctx, p.principalID, p.credID)
	if err != nil && ctx.Err() == nil {
		slog.ErrorContext(ctx, "person stream: recheck failed", "principal", p.principalID, "error", err)
	}
	if !ok {
		code := websocket.StatusPolicyViolation
		if reason == schema.SocketCloseError {
			code = websocket.StatusInternalError
		}
		closeWS(ctx, p.conn, reason, code, text)
	}
	return ok
}

// flush sends what is waiting, after asking again whether the person may
// still read it: a socket sends nothing to someone who has lost access.
func (p *personStream) flush(ctx context.Context) bool {
	resync := p.sub.takeResnapshot()
	blocks := p.sub.takeBlocks()
	dmSettings := p.sub.takeDMSettings()
	frames, live := p.sub.take()
	if !live {
		p.s.closePersonDropped(ctx, p.conn, p.principalID, p.credID)
		return false
	}
	// The re-read comes first: it sees the latest state, so a call frame
	// queued before a hide is then judged against the hidden state, and one
	// queued after is dropped as a duplicate by revision.
	if resync && !p.resyncPrivateCall(ctx) {
		return false
	}
	for _, f := range frames {
		if f.callID != "" {
			if !p.sendPrivateCallUpdate(ctx, f.callID, f.callRevision) {
				return false
			}
			continue
		}
		if f.translation != nil {
			if !p.s.translationDeliverable(ctx, p.principalID, *f.translation) {
				continue // lost access, consent or the provider: nothing sent
			}
			if !p.write(ctx, f.raw) {
				return false
			}
			continue
		}
		if f.key.revision != 0 && f.key.revision <= p.snapRevisions[f.key.conversationID] {
			continue // the snapshot already reflects it
		}
		if f.key.conversationID != 0 {
			check := p.s.dmFrameAccess
			if check == nil {
				continue
			}
			var peerRevision int64
			if f.key.authorID != p.principalID {
				peerRevision = f.key.revision
			}
			allowed, err := check(ctx, p.principalID, f.key.conversationID, peerRevision)
			if err != nil {
				if ctx.Err() == nil {
					slog.ErrorContext(ctx, "person stream: access check failed", "principal", p.principalID, "error", err)
				}
				closeWS(ctx, p.conn, schema.SocketCloseError, websocket.StatusInternalError, "access check failed")
				return false
			}
			if !allowed {
				continue // no access now: this person is sent nothing of it
			}
		}
		if !p.write(ctx, f.raw) {
			return false
		}
	}
	// After the queued frames: what a block ends (a ringing call) was
	// published before the signal was owed, and is sent first.
	if blocks && !p.sendDoc(ctx, schema.BlocksChangedV1{Schema: schema.BlocksChangedSchemaV1}) {
		return false
	}
	return !dmSettings || p.sendDoc(ctx, schema.DMSettingsChangedV1{Schema: schema.DMSettingsChangedSchemaV1})
}

func (p *personStream) sendDoc(ctx context.Context, doc personDoc) bool {
	if err := doc.Validate(); err != nil {
		slog.ErrorContext(ctx, "person stream: built an invalid document", "principal", p.principalID, "error", err)
		closeWS(ctx, p.conn, schema.SocketCloseError, websocket.StatusInternalError, "internal error")
		return false
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		slog.ErrorContext(ctx, "person stream: encode failed", "principal", p.principalID, "error", err)
		closeWS(ctx, p.conn, schema.SocketCloseError, websocket.StatusInternalError, "internal error")
		return false
	}
	return p.write(ctx, raw)
}

func (p *personStream) write(ctx context.Context, raw []byte) bool {
	// Encoding, access checks and earlier writes may outlast a credential.
	if !p.stillAllowed(ctx) {
		return false
	}
	// Check for a drop that landed during the liveness read.
	select {
	case <-p.sub.dropped:
		p.s.closePersonDropped(ctx, p.conn, p.principalID, p.credID)
		return false
	default:
	}
	wctx, cancel := context.WithTimeout(ctx, wsWriteTimeout)
	defer cancel()
	fanOutGive(ctx) // never across the network write (host.go)
	if err := countFrame(ctx, p.conn.Write(wctx, websocket.MessageText, raw)); err != nil {
		closeWS(ctx, p.conn, schema.SocketCloseError, websocket.StatusInternalError, "write failed")
		_ = p.conn.CloseNow()
		return false
	}
	fanOutTake(ctx)
	return true
}

// closePersonDropped closes conn after its subscription was dropped, saying
// why: shutdown, a revoked credential or a disabled person, or falling too
// far behind.
func (s *Server) closePersonDropped(ctx context.Context, conn *websocket.Conn, principalID, credID int64) {
	if s.person.isClosed() {
		closeWS(ctx, conn, schema.SocketCloseServerShutdown, websocket.StatusGoingAway, "server shutting down")
		return
	}
	// The request context may already be done; the reason is advisory.
	bg := context.WithoutCancel(ctx)
	if ok, _, _, err := s.personStillAllowed(bg, principalID, credID); err == nil && !ok {
		closeWS(ctx, conn, schema.SocketCloseRevoked, websocket.StatusPolicyViolation, reasonCredentialInvalid)
		return
	}
	closeWS(ctx, conn, schema.SocketCloseSlowConsumer, websocket.StatusPolicyViolation, "subscriber too slow")
}
