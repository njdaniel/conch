package webauthn

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"log/slog"
	"slices"
	"sync"
	"time"
)

// Purpose is what a ceremony is for (design §8.4). A ceremony begun for
// one purpose is refused, and spent, when finished for another.
type Purpose string

// The purposes. Only PurposeRegister is a registration; the rest are
// assertions.
const (
	PurposeRegister      Purpose = "register"
	PurposePasswordless  Purpose = "passwordless"
	PurposeSecondFactor  Purpose = "second_factor"
	PurposeReauth        Purpose = "reauth"
	PurposeRecoveryReset Purpose = "recovery_reset"
	PurposeHandoffSignIn Purpose = "handoff_sign_in"
	PurposeHandoffReauth Purpose = "handoff_reauth"
)

// needsSubject reports whether a purpose must be bound to a subject: a
// principal, a pending login, a bearer, a pending reset or a hand-off.
// Passwordless sign-in has none, and a hand-off's sign-in may have none.
func (p Purpose) needsSubject() bool {
	return p != PurposePasswordless && p != PurposeHandoffSignIn
}

// forcesUV reports whether a purpose requires user verification whatever
// the caller asks: a stand-alone sign-in or a hand-off (ADR-025 decisions
// 1 and 7).
func (p Purpose) forcesUV() bool {
	return p == PurposePasswordless || p == PurposeHandoffSignIn || p == PurposeHandoffReauth
}

// needsUserHandle reports whether the assertion must carry userHandle:
// where the principal comes from the passkey row alone (design §8.4).
func (p Purpose) needsUserHandle() bool {
	return p == PurposePasswordless || p == PurposeHandoffSignIn
}

// pool is the capacity pool a purpose's ceremonies count against. Anyone
// can begin one with no subject, so those never crowd out the rest.
func (p Purpose) pool() poolID {
	if p.needsSubject() {
		return boundPool
	}
	return unboundPool
}

func (p Purpose) assertion() bool {
	switch p {
	case PurposePasswordless, PurposeSecondFactor, PurposeReauth, PurposeRecoveryReset,
		PurposeHandoffSignIn, PurposeHandoffReauth:
		return true
	}
	return false
}

const (
	// ChallengeLifetime is how long a ceremony may be finished after it
	// began. At exactly this age it is refused.
	ChallengeLifetime = 5 * time.Minute
	// MaxPending bounds the ceremonies held at once that are bound to a
	// subject: registrations and the subject-bound assertions.
	MaxPending = 10000
	// MaxPendingUnbound bounds, separately, the ceremonies held at once
	// with no subject (PurposePasswordless and PurposeHandoffSignIn), which
	// need no session to begin. A full unbound pool never refuses a
	// subject-bound begin, such as an operator's second factor.
	MaxPendingUnbound = 2000
	// MaxAllowCredentials bounds the credential ids one assertion allows.
	MaxAllowCredentials = 64

	challengeBytes = 32
	idBytes        = 16
)

// Config is the relying party a Ceremonies verifies for. The caller
// validates and normalises the settings (design §6.2) before it gets here.
type Config struct {
	// RPID is the relying party ID, the instance's exact host.
	RPID string
	// Origin is the one origin accepted, compared byte for byte with the
	// client data's origin.
	Origin string
	// Now is the clock; nil means time.Now. Tests inject one.
	Now func() time.Time
	// Rand is the source of ceremony ids and challenges; nil means
	// crypto/rand. Only tests set it, to replay recorded ceremonies.
	Rand io.Reader
	// Logger receives every refusal, naming the failed check and the
	// purpose (never the subject, the challenge or anything the browser
	// sent); nil means slog.Default().
	Logger *slog.Logger
}

// Ceremonies holds the pending ceremonies of one relying party, in memory
// only. Its zero value is not usable; make one with New. It is safe for
// concurrent use.
type Ceremonies struct {
	rpIDHash []byte
	origin   string
	now      func() time.Time
	rand     io.Reader
	log      *slog.Logger

	mu      sync.Mutex
	pending map[string]*pending
	pools   [2]pool // indexed by poolID
	seq     uint64  // numbers each begun ceremony
}

type pending struct {
	purpose   Purpose
	subject   string
	challenge []byte
	expires   time.Time
	algs      []Algorithm // a registration's offered algorithms
	allow     [][]byte    // an assertion's allowed credential ids; empty allows any
	requireUV bool
	seq       uint64
}

type poolID int

const (
	boundPool poolID = iota
	unboundPool
)

// pool is one capacity pool: how many of its ceremonies are pending, and
// their ids in the order begun. Every ceremony lives ChallengeLifetime, so
// that is the order they expire in, and sweeping from the front is enough.
// Entries of ceremonies already finished stay queued until swept; seq
// tells a queued entry from the pending ceremony it was made for.
type pool struct {
	max   int
	n     int
	order []queued
	head  int
}

type queued struct {
	id  string
	seq uint64
}

// New makes an empty set of ceremonies for cfg.
func New(cfg Config) (*Ceremonies, error) {
	if cfg.RPID == "" || cfg.Origin == "" {
		return nil, refuse(checkConfig)
	}
	h := sha256.Sum256([]byte(cfg.RPID))
	c := &Ceremonies{
		rpIDHash: h[:],
		origin:   cfg.Origin,
		now:      cfg.Now,
		rand:     cfg.Rand,
		log:      cfg.Logger,
		pending:  make(map[string]*pending),
	}
	c.pools[boundPool].max = MaxPending
	c.pools[unboundPool].max = MaxPendingUnbound
	if c.now == nil {
		c.now = time.Now
	}
	if c.rand == nil {
		c.rand = rand.Reader
	}
	if c.log == nil {
		c.log = slog.Default()
	}
	return c, nil
}

// Challenge is a begun ceremony: the id the client sends back at finish,
// and the challenge to put in the options.
type Challenge struct {
	ID        string
	Challenge []byte
	Expires   time.Time
}

// BeginRegistration begins a registration for subject (the principal of
// the session or setup credential), offering algs in the caller's order of
// preference. requireUV refuses a registration without user verification.
func (c *Ceremonies) BeginRegistration(subject string, algs []Algorithm, requireUV bool) (Challenge, error) {
	if len(algs) == 0 {
		return Challenge{}, c.refused(PurposeRegister, checkConfig)
	}
	for i, a := range algs {
		if !a.supported() || slices.Contains(algs[:i], a) {
			return Challenge{}, c.refused(PurposeRegister, checkConfig)
		}
	}
	return c.begin(PurposeRegister, subject, slices.Clone(algs), nil, requireUV)
}

// BeginAssertion begins an assertion for purpose, bound to subject.
// requireUV refuses an assertion without user verification; passwordless
// sign-in and both hand-offs require it whatever is passed.
//
// allow is the options' allowCredentials: the ids of the passkeys the
// assertion may use. FinishAssertion refuses any other (WebAuthn L3 §7.2
// step 5). For the subject-bound purposes (PurposeSecondFactor,
// PurposeReauth, PurposeRecoveryReset and PurposeHandoffReauth) it must be
// the usable passkeys of the principal the ceremony is for, and an empty
// list is refused. For PurposePasswordless and PurposeHandoffSignIn it is
// normally empty, which allows any passkey; a list given is enforced. At
// most MaxAllowCredentials ids, each 1 to 1023 bytes.
func (c *Ceremonies) BeginAssertion(purpose Purpose, subject string, allow [][]byte, requireUV bool) (Challenge, error) {
	if !purpose.assertion() {
		return Challenge{}, c.refused(purpose, checkConfig)
	}
	if len(allow) > MaxAllowCredentials || (purpose.needsSubject() && len(allow) == 0) {
		return Challenge{}, c.refused(purpose, checkConfig)
	}
	ids := make([][]byte, len(allow))
	for i, id := range allow {
		if len(id) == 0 || len(id) > maxCredentialIDLength {
			return Challenge{}, c.refused(purpose, checkConfig)
		}
		ids[i] = bytes.Clone(id)
	}
	return c.begin(purpose, subject, nil, ids, requireUV || purpose.forcesUV())
}

func (c *Ceremonies) begin(purpose Purpose, subject string, algs []Algorithm, allow [][]byte, requireUV bool) (Challenge, error) {
	if purpose.needsSubject() && subject == "" {
		return Challenge{}, c.refused(purpose, checkConfig)
	}
	buf := make([]byte, idBytes+challengeBytes)
	if _, err := io.ReadFull(c.rand, buf); err != nil {
		return Challenge{}, c.refused(purpose, checkRandom)
	}
	id := base64.RawURLEncoding.EncodeToString(buf[:idBytes])
	now := c.now()
	p := &pending{
		purpose:   purpose,
		subject:   subject,
		challenge: buf[idBytes:],
		expires:   now.Add(ChallengeLifetime),
		algs:      algs,
		allow:     allow,
		requireUV: requireUV,
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	pl := &c.pools[purpose.pool()]
	c.sweep(pl, now)
	if pl.n >= pl.max {
		return Challenge{}, c.refused(purpose, checkCapacity)
	}
	if _, taken := c.pending[id]; taken {
		return Challenge{}, c.refused(purpose, checkRandom) // 128 random bits repeated: the source is broken
	}
	c.seq++
	p.seq = c.seq
	c.pending[id] = p
	pl.n++
	pl.order = append(pl.order, queued{id: id, seq: p.seq})
	return Challenge{ID: id, Challenge: bytes.Clone(p.challenge), Expires: p.expires}, nil
}

// sweep drops the pool's expired ceremonies from the front of its queue,
// with the entries of ceremonies already finished, and stops at the first
// live one. It runs at every begin, so a begin costs amortised O(1)
// however full the pool. Called with c.mu held.
func (c *Ceremonies) sweep(pl *pool, now time.Time) {
	for pl.head < len(pl.order) {
		q := pl.order[pl.head]
		if p := c.pending[q.id]; p != nil && p.seq == q.seq {
			if now.Before(p.expires) {
				break
			}
			delete(c.pending, q.id)
			pl.n--
		}
		pl.order[pl.head] = queued{}
		pl.head++
	}
	switch {
	case len(pl.order) >= 2*pl.max:
		// Finished ceremonies queued behind a live one: keep only the
		// pending ones (at most max), so the queue stays under twice the
		// pool's size and this pass runs at most once in max begins.
		live := pl.order[:0]
		for _, q := range pl.order[pl.head:] {
			if p := c.pending[q.id]; p != nil && p.seq == q.seq {
				live = append(live, q)
			}
		}
		clear(pl.order[len(live):])
		pl.order, pl.head = live, 0
	case pl.head > 0 && pl.head >= len(pl.order)/2:
		pl.order, pl.head = append([]queued(nil), pl.order[pl.head:]...), 0
	}
}

// take removes the ceremony id and returns it: whatever happens next, it
// is spent. Of two finishes racing on one id, only one gets it.
func (c *Ceremonies) take(id string) *pending {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.pending[id]
	if p != nil {
		delete(c.pending, id)
		c.pools[p.purpose.pool()].n--
	}
	return p
}

// spend takes the ceremony and applies the checks every finish shares:
// it exists, is not expired, and was begun for this purpose and subject.
func (c *Ceremonies) spend(id string, purpose Purpose, subject string) (*pending, error) {
	p := c.take(id)
	if p == nil {
		return nil, c.refused(purpose, checkCeremonyUnknown)
	}
	if !c.now().Before(p.expires) {
		return nil, c.refused(purpose, checkCeremonyExpired)
	}
	if p.purpose != purpose {
		if p.purpose.assertion() != purpose.assertion() {
			return nil, c.refused(purpose, checkCeremonyKind)
		}
		return nil, c.refused(purpose, checkPurpose)
	}
	if p.subject != subject {
		return nil, c.refused(purpose, checkSubject)
	}
	return p, nil
}

func (c *Ceremonies) refused(purpose Purpose, ch check) error {
	c.log.Info("webauthn: ceremony refused", "purpose", string(purpose), "check", string(ch))
	return refuse(ch)
}

// refusedErr logs a refusal from the verification steps, which return
// *Error values.
func (c *Ceremonies) refusedErr(purpose Purpose, err error) error {
	e, ok := err.(*Error) //nolint:errorlint // every verification step returns a bare *Error
	if !ok {
		e = refuse(checkConfig)
	}
	return c.refused(purpose, e.check)
}

// RegistrationResponse is the browser's registration response
// (RegistrationResponseJSON), its base64url members decoded by the caller.
// The caller has already checked the JSON envelope: type "public-key" and
// id the base64url of rawId.
type RegistrationResponse struct {
	RawID             []byte
	ClientDataJSON    []byte
	AttestationObject []byte
}

// Registration is a verified registration. Only this package makes one.
type Registration struct {
	credentialID   []byte
	publicKey      []byte
	alg            Algorithm
	signCount      uint32
	aaguid         [16]byte
	userVerified   bool
	backupEligible bool
	backedUp       bool
}

// CredentialID is the attested credential id, equal to the response's rawId.
func (r *Registration) CredentialID() []byte { return bytes.Clone(r.credentialID) }

// PublicKey is the credential's COSE_Key as the authenticator sent it, to
// store and pass back as Credential.PublicKey.
func (r *Registration) PublicKey() []byte { return bytes.Clone(r.publicKey) }

// Algorithm is the public key's algorithm, one of those offered.
func (r *Registration) Algorithm() Algorithm { return r.alg }

// SignCount is the signature counter at registration, the stored value
// the first assertion is checked against.
func (r *Registration) SignCount() uint32 { return r.signCount }

// AAGUID is the authenticator model's id, unverified under attestation
// "none": a label at most.
func (r *Registration) AAGUID() [16]byte { return r.aaguid }

// UserVerified reports the UV flag (design §9.3 uv_at_registration).
func (r *Registration) UserVerified() bool { return r.userVerified }

// BackupEligible reports BE, which every later assertion must repeat.
func (r *Registration) BackupEligible() bool { return r.backupEligible }

// BackedUp reports BS.
func (r *Registration) BackedUp() bool { return r.backedUp }

// FinishRegistration spends the ceremony id and verifies resp against it
// (WebAuthn L3 §7.1): the client data, attestation "none", the RP ID hash,
// the flags, the attested credential id equal to rawId, and a public key of
// an offered algorithm. The caller then refuses a credential id already
// stored for anyone.
func (c *Ceremonies) FinishRegistration(id, subject string, resp RegistrationResponse) (*Registration, error) {
	p, err := c.spend(id, PurposeRegister, subject)
	if err != nil {
		return nil, err
	}
	reg, err := c.verifyRegistration(p, resp)
	if err != nil {
		return nil, c.refusedErr(PurposeRegister, err)
	}
	return reg, nil
}

func (c *Ceremonies) verifyRegistration(p *pending, resp RegistrationResponse) (*Registration, error) {
	if len(resp.RawID) == 0 || len(resp.RawID) > maxCredentialIDLength {
		return nil, refuse(checkCredentialID)
	}
	if err := checkClientData(resp.ClientDataJSON, clientDataCreate, p.challenge, c.origin); err != nil {
		return nil, err
	}
	raw, err := attestationNone(resp.AttestationObject)
	if err != nil {
		return nil, err
	}
	ad, err := parseAuthData(raw, true)
	if err != nil {
		return nil, err
	}
	if err := checkFlags(ad, c.rpIDHash, p.requireUV); err != nil {
		return nil, err
	}
	if !bytes.Equal(ad.credentialID, resp.RawID) {
		return nil, refuse(checkCredentialID)
	}
	if !slices.Contains(p.algs, ad.key.alg) {
		return nil, refuse(checkAlgorithm)
	}
	return &Registration{
		credentialID:   bytes.Clone(ad.credentialID),
		publicKey:      bytes.Clone(ad.publicKey),
		alg:            ad.key.alg,
		signCount:      ad.signCount,
		aaguid:         ad.aaguid,
		userVerified:   ad.flags&flagUV != 0,
		backupEligible: ad.flags&flagBE != 0,
		backedUp:       ad.flags&flagBS != 0,
	}, nil
}

// AssertionResponse is the browser's assertion response
// (AuthenticationResponseJSON), its base64url members decoded by the
// caller, which has checked the envelope as for a registration.
type AssertionResponse struct {
	RawID             []byte
	ClientDataJSON    []byte
	AuthenticatorData []byte
	Signature         []byte
	// UserHandle is nil, or empty, when the response carried none.
	UserHandle []byte
}

// Credential is a stored passkey, as the caller's row holds it.
type Credential struct {
	ID []byte
	// PublicKey is Registration.PublicKey as stored. Its algorithm is the
	// one the signature is checked with.
	PublicKey      []byte
	SignCount      uint32
	BackupEligible bool
	// UserHandle is the owning principal's WebAuthn user handle.
	UserHandle []byte
}

// Lookup finds the stored passkey with a credential id. It returns false
// when there is none, or when the caller cannot read it (the caller keeps
// its own error).
//
// For the subject-bound purposes (PurposeSecondFactor, PurposeReauth,
// PurposeRecoveryReset and PurposeHandoffReauth) it must return only a
// passkey of the principal the ceremony is bound to, and false for any
// other (design §8.4). FinishAssertion first refuses an id outside the
// list given to BeginAssertion, but that list comes from the caller too:
// this package knows no principals and cannot check a row's owner.
//
// For PurposePasswordless and PurposeHandoffSignIn the row names the
// principal signed in. FinishAssertion checks that the response's
// userHandle equals the returned Credential.UserHandle, so the caller must
// fill UserHandle with the handle of the row's own principal, read from
// the store and never from the request. That is what makes the row's
// principal and the userHandle agree.
type Lookup func(credentialID []byte) (Credential, bool)

// Assertion is a verified assertion. Only this package makes one.
type Assertion struct {
	credentialID   []byte
	userVerified   bool
	backupEligible bool
	backedUp       bool
	storedCount    uint32
	newCount       uint32
}

// CredentialID is the asserted passkey's credential id.
func (a *Assertion) CredentialID() []byte { return bytes.Clone(a.credentialID) }

// UserVerified reports the UV flag of this assertion, read from the signed
// authenticator data, never from what was asked for.
func (a *Assertion) UserVerified() bool { return a.userVerified }

// BackupEligible reports BE, equal to the stored value.
func (a *Assertion) BackupEligible() bool { return a.backupEligible }

// BackedUp reports BS.
func (a *Assertion) BackedUp() bool { return a.backedUp }

// CounterUpdate is the guarded write the caller makes in the transaction
// that mints the session or proof, when write is true:
//
//	UPDATE passkeys SET sign_count = :to WHERE id = :id AND sign_count = :from
//
// and if no row changed, another assertion moved the counter first: the
// caller refuses this one and rolls back. write is false only when both
// counts are 0 (an authenticator without a counter, as synced passkeys
// are), which needs no write and has nothing to race.
func (a *Assertion) CounterUpdate() (from, to uint32, write bool) {
	return a.storedCount, a.newCount, a.newCount != a.storedCount
}

// FinishAssertion spends the ceremony id and verifies resp (WebAuthn L3
// §7.2): rawId among the ceremony's allowed credential ids, when it has
// any, then, against the passkey lookup returns for resp.RawID, the client
// data, the RP ID hash, the flags, BE equal to the stored value, the
// signature with the stored key's algorithm over authenticatorData and the
// hash of the received clientDataJSON, the user handle, and the counter
// rule. The caller then makes the CounterUpdate write.
func (c *Ceremonies) FinishAssertion(id string, purpose Purpose, subject string, resp AssertionResponse, lookup Lookup) (*Assertion, error) {
	if !purpose.assertion() {
		c.take(id) // spent all the same
		return nil, c.refused(purpose, checkCeremonyKind)
	}
	p, err := c.spend(id, purpose, subject)
	if err != nil {
		return nil, err
	}
	if len(resp.RawID) == 0 || len(resp.RawID) > maxCredentialIDLength {
		return nil, c.refused(purpose, checkCredentialID)
	}
	if len(p.allow) > 0 && !slices.ContainsFunc(p.allow, func(id []byte) bool { return bytes.Equal(id, resp.RawID) }) {
		return nil, c.refused(purpose, checkCredentialNotAllowed)
	}
	cred, ok := lookup(bytes.Clone(resp.RawID))
	if !ok || !bytes.Equal(cred.ID, resp.RawID) {
		return nil, c.refused(purpose, checkCredentialID)
	}
	a, err := c.verifyAssertion(p, resp, cred)
	if err != nil {
		return nil, c.refusedErr(purpose, err)
	}
	return a, nil
}

func (c *Ceremonies) verifyAssertion(p *pending, resp AssertionResponse, cred Credential) (*Assertion, error) {
	key, err := parseCOSEKey(cred.PublicKey)
	if err != nil {
		return nil, err
	}
	if err := checkClientData(resp.ClientDataJSON, clientDataGet, p.challenge, c.origin); err != nil {
		return nil, err
	}
	ad, err := parseAuthData(resp.AuthenticatorData, false)
	if err != nil {
		return nil, err
	}
	if err := checkFlags(ad, c.rpIDHash, p.requireUV); err != nil {
		return nil, err
	}
	if (ad.flags&flagBE != 0) != cred.BackupEligible {
		return nil, refuse(checkBackupEligible)
	}
	if len(resp.Signature) > maxInput {
		return nil, refuse(checkInputSize)
	}
	hash := sha256.Sum256(resp.ClientDataJSON)
	signed := make([]byte, 0, len(resp.AuthenticatorData)+len(hash))
	signed = append(signed, resp.AuthenticatorData...)
	signed = append(signed, hash[:]...)
	if !key.verify(signed, resp.Signature) {
		return nil, refuse(checkSignature)
	}
	if len(resp.UserHandle) == 0 {
		if p.purpose.needsUserHandle() {
			return nil, refuse(checkUserHandle)
		}
	} else if len(cred.UserHandle) == 0 || !bytes.Equal(resp.UserHandle, cred.UserHandle) {
		return nil, refuse(checkUserHandle)
	}
	if ad.signCount <= cred.SignCount && (ad.signCount != 0 || cred.SignCount != 0) {
		return nil, refuse(checkCounter)
	}
	return &Assertion{
		credentialID:   bytes.Clone(cred.ID),
		userVerified:   ad.flags&flagUV != 0,
		backupEligible: ad.flags&flagBE != 0,
		backedUp:       ad.flags&flagBS != 0,
		storedCount:    cred.SignCount,
		newCount:       ad.signCount,
	}, nil
}
