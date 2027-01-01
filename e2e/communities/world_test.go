package communities

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" // #nosec G505 -- RFC 6238's hash, for the test's authenticator
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/cellhost"
	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The world of 04 §4.4 in its P2 form. P2 has no identity plane, so there is
// no shared member S, no shared agent G, no instance admin IA and no legacy
// holder L: each cell is a standalone server's data directory with its own
// people and its own credentials. What the world keeps is the collisions,
// seeded on purpose (#3281's fixture, internal/cellhost/fixture_test.go,
// grown by the people the rows need):
//
//   - principal 1 is each cell's owner (OA in alpha, OB in bravo), principal 2
//     its agent "deployer", principal 3 its member "sam" (in bravo, MB):
//     the same name in both, as different accounts;
//   - channel 1 is "general" in both; message 1 and approval 1 exist in both;
//   - file 1 is the same bytes in both, once a row uploads it.
//
// Each cell also holds a private marker: a string that is in its message 1
// and nowhere else, and its owner's name, which differs between the cells. A
// response or frame given to bravo that holds alpha's marker, owner name or
// any of alpha's credentials is a leak.

// sameFileBytes is file 1's content in every cell (I-10).
const sameFileBytes = "the same bytes in every community"

// cellSeed is what one cell is seeded from.
type cellSeed struct {
	slug      string
	ownerName string // principal 1; differs per cell, so it is a marker
}

// alphaSeed and bravoSeed are the two communities of the world.
var (
	alphaSeed = cellSeed{slug: "alpha", ownerName: "annika"}
	bravoSeed = cellSeed{slug: "bravo", ownerName: "benedikt"}
)

// cell is one seeded community.
type cell struct {
	cellSeed
	id  cellhost.CellID
	dir string
	// owner, agent and member are the bearer credentials of principals 1,
	// 2 and 3.
	owner, agent, member string
	// marker is in message 1's body and nowhere else.
	marker string
}

// secrets are what of c must never reach another community's people.
func (c cell) secrets() []string {
	return []string{c.marker, c.ownerName, c.owner, c.agent, c.member}
}

// templateDB is a migrated, empty conch.db that each cell of the world
// starts from, so the suite pays for the migrations once (TestMain), not per
// cell, as #3281's fixture does.
var templateDB string

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "communities-template-")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	templateDB = filepath.Join(dir, "conch.db")
	st, err := store.Open(context.Background(), templateDB)
	if err != nil {
		panic(err)
	}
	// Close checkpoints the write-ahead log, so the one file is the whole
	// database.
	if err := st.Close(); err != nil {
		panic(err)
	}
	code := m.Run()
	if cellhostdPath != "" {
		_ = os.RemoveAll(filepath.Dir(cellhostdPath))
	}
	return code
}

// seedCell makes c's data directory under parent, named by the cell's
// opaque id (never by its slug, as a log line may carry the path; T19), and
// fails unless every colliding id came out as the world needs.
func seedCell(t *testing.T, parent string, s cellSeed) cell {
	t.Helper()
	return seedCellIn(t, parent, cellIDOf(s.slug), s)
}

// seedCellIn is seedCell for a cell of the given id.
func seedCellIn(t *testing.T, parent string, id cellhost.CellID, s cellSeed) cell {
	t.Helper()
	dir := filepath.Join(parent, string(id))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	tmpl, err := os.ReadFile(templateDB) // #nosec G304 -- the suite's own template
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "conch.db"), tmpl, 0o600); err != nil { // #nosec G703 -- a test temp directory
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(dir, "conch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	c := cell{cellSeed: s, id: id, dir: dir, marker: s.slug + "-private-" + randHex(t, 8)}
	op, _, ownerTok, err := st.BootstrapOperator(ctx, s.ownerName)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := st.CreateChannel(ctx, "general")
	if err != nil {
		t.Fatal(err)
	}
	agent, err := st.CreatePrincipal(ctx, store.PrincipalAgent, "deployer")
	if err != nil {
		t.Fatal(err)
	}
	member, err := st.CreatePrincipal(ctx, store.PrincipalHuman, "sam")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{op.ID, agent.ID, member.ID} {
		if _, err := st.AddChannelMember(ctx, "system", ch.ID, id, 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := st.PutAgentManifest(ctx, "system", agent.ID, schema.PutAgentManifestRequestV1{
		DisplayName: "deployer", Tier: schema.AgentTierC,
		Capabilities: []schema.Capability{
			schema.CapabilityMessagesRead, schema.CapabilityMessagesPost,
			schema.CapabilityApprovalsRequest, schema.CapabilityApprovalsAwait, schema.CapabilityApprovalsCheck,
		},
		Channels: []schema.ChannelGrant{{ChannelID: ch.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead, schema.ChannelPermissionPost}}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetAgentSponsor(ctx, "system", 0, agent.ID, op.ID); err != nil {
		t.Fatal(err)
	}
	if _, c.agent, err = st.CreateCredential(ctx, "system", agent.ID, "e2e", nil); err != nil {
		t.Fatal(err)
	}
	if _, c.member, err = st.CreateCredential(ctx, "system", member.ID, "e2e", nil); err != nil {
		t.Fatal(err)
	}
	c.owner = ownerTok
	msg, err := st.InsertMessage(ctx, ch.ID, op.ID, "first words: "+c.marker)
	if err != nil {
		t.Fatal(err)
	}
	a, err := st.CreateApproval(ctx, store.ApprovalParams{
		RequesterID: agent.ID, ChannelID: ch.ID, Title: "deploy", Body: "now",
		Options: []schema.Option{
			{ID: "approve", Label: "Approve", Kind: schema.OptionKindApprove},
			{ID: "reject", Label: "Reject", Kind: schema.OptionKindReject},
		},
		Deadline: time.Now().Add(time.Hour), Quorum: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range []struct {
		what     string
		id, want int64
	}{
		{"owner", op.ID, 1}, {"agent", agent.ID, 2}, {"member", member.ID, 3},
		{"general", ch.ID, 1}, {"message", msg.ID, 1}, {"approval", a.ID, 1},
	} {
		if got.id != got.want {
			t.Fatalf("%s: %s id is %d, want %d; the world needs colliding ids", s.slug, got.what, got.id, got.want)
		}
	}
	return c
}

// world is the running host and its two communities.
type world struct {
	*cellhost.Host
	url          string
	alpha, bravo cell
	stop         func()
}

// worldOptions vary a world for a row.
type worldOptions struct {
	host cellhost.Options
	// config, when set, changes a cell's server settings.
	config func(slug string, cfg *server.Config)
	// extra are more cells, run in the same host after alpha and bravo.
	extra []cellhost.CellSpec
}

// cellConfig is the server settings every cell of the world gets.
func cellConfig() server.Config {
	return server.Config{AuthMode: server.AuthRequired, Version: "communities-e2e", MaxUploadBytes: 1 << 20}
}

// specFor is c's cell spec under o.
func specFor(c cell, o worldOptions) cellhost.CellSpec {
	cfg := cellConfig()
	if o.config != nil {
		o.config(c.slug, &cfg)
	}
	return cellhost.CellSpec{ID: c.id, Slug: c.slug, Dir: c.dir, Config: cfg}
}

// newWorld seeds alpha and bravo and runs them in one host on a loopback
// listener, until the test ends.
func newWorld(t *testing.T, o worldOptions) *world {
	t.Helper()
	parent := t.TempDir()
	alpha, bravo := seedCell(t, parent, alphaSeed), seedCell(t, parent, bravoSeed)
	if o.host.StopTimeout == 0 {
		o.host.StopTimeout = 200 * time.Millisecond
	}
	specs := append([]cellhost.CellSpec{specFor(alpha, o), specFor(bravo, o)}, o.extra...)
	h, err := cellhost.New(specs, o.host)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	srv := httptest.NewServer(h.Handler())
	var once sync.Once
	stop := func() {
		once.Do(func() {
			srv.Close()
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("Run: %v", err)
				}
			case <-time.After(30 * time.Second):
				t.Error("Run did not return after its context ended")
			}
		})
	}
	t.Cleanup(stop)
	waitFor(t, "alpha and bravo are active", func() bool {
		a, _ := h.CellStatus(alpha.id)
		b, _ := h.CellStatus(bravo.id)
		return a.State == cellhost.StateActive && b.State == cellhost.StateActive
	})
	return &world{Host: h, url: srv.URL, alpha: alpha, bravo: bravo, stop: stop}
}

// answer is everything a client was sent, bar the transport's own.
type answer struct {
	status int
	header http.Header
	body   string
}

// same reports whether a and b are byte for byte the same answer: status,
// body, and every header but Date, which is the clock's, and X-Request-Id,
// which is a fresh random value on every answer (16 hex digits in both, or
// absent from both).
func (a answer) same(b answer) bool {
	return a.status == b.status && a.body == b.body && headerText(a.header) == headerText(b.header) &&
		requestIDShape(a.header) == requestIDShape(b.header)
}

// requestID matches the request id every cell sets.
var requestID = regexp.MustCompile(`^[0-9a-f]{16}$`)

// requestIDShape is "absent", "id" for a well-formed request id, or the
// value itself when it is anything else, so a malformed id never compares
// equal to a real one.
func requestIDShape(h http.Header) string {
	v, ok := h["X-Request-Id"]
	switch {
	case !ok:
		return "absent"
	case len(v) == 1 && requestID.MatchString(v[0]):
		return "id"
	default:
		return strings.Join(v, ",")
	}
}

func (a answer) String() string {
	return fmt.Sprintf("%d %s %q", a.status, headerText(a.header), a.body)
}

// headerText is h without Date, in a stable order.
func headerText(h http.Header) string {
	var keys []string
	for k := range h {
		if k != "Date" && k != "X-Request-Id" {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s: %s; ", k, strings.Join(h[k], ", "))
	}
	return b.String()
}

// call sends one request to base+path, with token as its bearer when it is
// not empty, and returns what came back.
func call(t *testing.T, base, method, path, token, contentType string, body io.Reader, hdr ...string) answer {
	t.Helper()
	req, err := http.NewRequest(method, base+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return answer{status: resp.StatusCode, header: resp.Header, body: string(b)}
}

// neverIssued is a credential of the right shape that no cell issued.
func neverIssued(t *testing.T) string {
	t.Helper()
	return schema.CredentialTokenPrefix + randB64(t, schema.CredentialTokenRandomBytes)
}

// neverIssuedTicket is a socket ticket of the right shape that no cell
// issued.
func neverIssuedTicket(t *testing.T) string {
	t.Helper()
	return schema.WSTicketPrefix + randB64(t, schema.WSTicketRandomBytes)
}

func randB64(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func randHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// leaks is every secret of owner found in text.
func leaks(text string, owner cell) []string {
	var out []string
	for _, s := range owner.secrets() {
		if s != "" && strings.Contains(text, s) {
			out = append(out, s)
		}
	}
	return out
}

// minted is a secret one cell issued, as a route that takes no credential is
// sent it: with the name that goes with a password or a recovery code, and
// the authenticator code that goes with a sign-in challenge.
type minted struct {
	secret, name, code string
}

// altered is a secret of the same shape as s that nobody issued: one of its
// characters is swapped for another of its own.
func altered(t *testing.T, s string) string {
	t.Helper()
	for i := len(s) / 2; i < len(s); i++ {
		for _, c := range []byte(s) {
			if c != s[i] && alnum(c) && alnum(s[i]) {
				return s[:i] + string([]byte{c}) + s[i+1:]
			}
		}
	}
	t.Fatal("the secret has no character to swap")
	return ""
}

func alnum(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// secretConfig gives both cells the same TOTP key, so only the community
// tells one cell's sign-in from the other's.
func secretConfig(t *testing.T) func(string, *server.Config) {
	t.Helper()
	key, err := server.ParseTOTPKey(base64.StdEncoding.EncodeToString(make([]byte, server.TOTPKeyBytes)))
	if err != nil {
		t.Fatal(err)
	}
	return func(_ string, cfg *server.Config) { cfg.TOTPKey = key }
}

// inStore runs do on c's database, beside the running cell.
func inStore(t *testing.T, c cell, do func(ctx context.Context, st *store.Store) error) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(c.dir, "conch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	if err := do(ctx, st); err != nil {
		t.Fatal(err)
	}
}

// api sends body to c's path with token, wants status, and decodes the
// answer into out when out is not nil.
func api(t *testing.T, w *world, c cell, path, token string, body any, status int, out any) {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	got := call(t, w.url, "POST", "/c/"+c.slug+path, token, "application/json", bytes.NewReader(b))
	if got.status != status {
		t.Fatalf("%s POST %s = %s, want %d", c.slug, path, got, status)
	}
	if out != nil {
		if err := json.Unmarshal([]byte(got.body), out); err != nil {
			t.Fatal(err)
		}
	}
}

func mintHook(t *testing.T, _ *world, c cell) minted {
	t.Helper()
	token := randB64(t, 32)
	inStore(t, c, func(ctx context.Context, st *store.Store) error {
		_, err := st.CreateHook(ctx, "system", token, 1, 3)
		return err
	})
	return minted{secret: token}
}

func mintInvite(t *testing.T, _ *world, c cell) minted {
	t.Helper()
	var m minted
	inStore(t, c, func(ctx context.Context, st *store.Store) error {
		got, err := st.CreateInvite(ctx, "system", 1, schema.CreateInviteRequestV1{Kind: schema.InviteKindOpen, Channels: []string{"general"}}, store.InviteOptions{}, time.Now())
		m.secret = got.Code
		return err
	})
	return m
}

func mintMemberLink(t *testing.T, _ *world, c cell) minted {
	t.Helper()
	var m minted
	inStore(t, c, func(ctx context.Context, st *store.Store) error {
		got, err := st.CreateMemberLink(ctx, "system", 1, schema.CreateInviteRequestV2{Kind: schema.InviteKindMember}, store.InviteOptions{}, time.Now())
		m.secret = got.Code
		return err
	})
	return m
}

// mintLink is a link of purpose for c's member, made by its owner.
func mintLink(t *testing.T, c cell, purpose schema.SignInLinkPurpose) minted {
	t.Helper()
	m := minted{name: "sam"}
	inStore(t, c, func(ctx context.Context, st *store.Store) error {
		got, err := st.CreateSignInLink(ctx, "system", 1, 3, schema.CreateSignInLinkRequestV1{Purpose: purpose}, time.Now())
		m.secret = got.Code
		return err
	})
	return m
}

func mintSignInLink(t *testing.T, _ *world, c cell) minted {
	t.Helper()
	return mintLink(t, c, schema.SignInLinkPurposeSignIn)
}

// mintPassword gives c's member a password, through an enrollment link.
func mintPassword(t *testing.T, w *world, c cell) minted {
	t.Helper()
	proof := mintLink(t, c, schema.SignInLinkPurposeEnrollment)
	password := "a passphrase of its own " + randHex(t, 8)
	api(t, w, c, "/v1/password/mine", c.member, schema.SetPasswordRequestV1{Password: password, Proof: proof.secret}, http.StatusOK, nil)
	return minted{secret: password, name: "sam"}
}

func mintResetLink(t *testing.T, w *world, c cell) minted {
	t.Helper()
	mintPassword(t, w, c)
	return mintLink(t, c, schema.SignInLinkPurposeReset)
}

// signIn is c's member signed in with the password pw.
func signIn(t *testing.T, w *world, c cell, pw minted) schema.LoginResponseV1 {
	t.Helper()
	var in schema.LoginResponseV1
	api(t, w, c, "/v1/login", "", schema.LoginRequestV1{Name: pw.name, Password: pw.secret}, http.StatusOK, &in)
	return in
}

// mintRecoveryCode is a recovery code of c's member, made as the member
// makes it: signed in, with a recent proof of the password.
func mintRecoveryCode(t *testing.T, w *world, c cell) minted {
	t.Helper()
	pw := mintPassword(t, w, c)
	in := signIn(t, w, c, pw)
	api(t, w, c, "/v1/reauth", in.Token, schema.ReauthRequestV1{Password: pw.secret}, http.StatusOK, nil)
	var set schema.RecoveryCodeSetV1
	api(t, w, c, "/v1/password/recovery/codes", in.Token, struct{}{}, http.StatusOK, &set)
	return minted{secret: set.Codes[0], name: pw.name}
}

func mintSetupToken(t *testing.T, _ *world, c cell) minted {
	t.Helper()
	var m minted
	inStore(t, c, func(ctx context.Context, st *store.Store) error {
		got, err := st.IssueSetupToken(ctx, 1, time.Now())
		m.secret = got.Token
		return err
	})
	return m
}

// mintChallenge sets c's owner up with a password and an authenticator, as
// the setup page does, and signs in as far as the second factor.
func mintChallenge(t *testing.T, w *world, c cell) minted {
	t.Helper()
	var setup schema.RedeemSetupTokenResponseV1
	api(t, w, c, "/v1/setup/redeem", "", schema.RedeemSetupTokenRequestV1{Token: mintSetupToken(t, w, c).secret}, http.StatusCreated, &setup)
	password := "an operator's passphrase " + randHex(t, 8)
	api(t, w, c, "/v1/password/mine", setup.Token, schema.SetPasswordRequestV1{Password: password}, http.StatusOK, nil)
	var enrolled schema.TOTPEnrollmentV1
	api(t, w, c, "/v1/totp/enroll", setup.Token, struct{}{}, http.StatusOK, &enrolled)
	step := time.Now().Unix() / int64(enrolled.PeriodSeconds)
	api(t, w, c, "/v1/totp/confirm", setup.Token, schema.ConfirmTOTPRequestV1{Code: totpCode(t, enrolled.Secret, step)}, http.StatusNoContent, nil)
	var in schema.LoginResponseV1
	api(t, w, c, "/v1/login", "", schema.LoginRequestV1{Name: c.ownerName, Password: password}, http.StatusOK, &in)
	// The next step's code: confirming spent this one's.
	return minted{secret: in.Challenge, code: totpCode(t, enrolled.Secret, step+1)}
}

// totpCode is the RFC 6238 code of secret (SHA-1, six digits) at step.
func totpCode(t *testing.T, secret string, step int64) string {
	t.Helper()
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha1.New, key)
	_ = binary.Write(mac, binary.BigEndian, step)
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[off:])&0x7fffffff)%1000000)
}

// handshake is call for a socket handshake that may succeed: a 101 has no
// body to read, so its connection is closed at once.
func handshake(t *testing.T, base, path string) answer {
	t.Helper()
	req, err := http.NewRequest("GET", base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(upgradeHeaders); i += 2 {
		req.Header.Set(upgradeHeaders[i], upgradeHeaders[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("handshake: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	got := answer{status: resp.StatusCode, header: resp.Header}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		got.body = string(b)
	}
	return got
}

// cellhostd is the test-only binary (#3282), built once per test binary.
var (
	cellhostdOnce sync.Once
	cellhostdPath string
	cellhostdErr  error
)

// buildCellhostd builds e2e/internal/cellhostd into a directory of its own.
func buildCellhostd(t *testing.T) string {
	t.Helper()
	cellhostdOnce.Do(func() {
		dir, err := os.MkdirTemp("", "communities-cellhostd-")
		if err != nil {
			cellhostdErr = err
			return
		}
		cellhostdPath = filepath.Join(dir, "cellhostd")
		cmd := exec.Command("go", "build", "-o", cellhostdPath, "github.com/njdaniel/conch/e2e/internal/cellhostd") // #nosec G204 -- fixed arguments
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			cellhostdErr = fmt.Errorf("go build cellhostd: %w\n%s", err, out)
		}
	})
	if cellhostdErr != nil {
		t.Fatal(cellhostdErr)
	}
	return cellhostdPath
}

// cellhostdProc is one run of the cellhostd binary.
type cellhostdProc struct {
	cancel context.CancelFunc // kills it
	cmd    *exec.Cmd
	// stdout and stderr are all it wrote; stderr is where it logs.
	stdout, stderr logCapture
	exited         chan struct{}
	err            error // of Wait; written before exited is closed
}

// startCellhostd runs the binary with args until the test ends.
func startCellhostd(t *testing.T, args ...string) *cellhostdProc {
	t.Helper()
	bin := buildCellhostd(t)
	ctx, cancel := context.WithCancel(context.Background())
	p := &cellhostdProc{cancel: cancel, cmd: exec.CommandContext(ctx, bin, args...), exited: make(chan struct{})} // #nosec G204 -- the binary this test built
	p.cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	p.cmd.Stdout, p.cmd.Stderr = &p.stdout, &p.stderr
	if err := p.cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	go func() { p.err = p.cmd.Wait(); close(p.exited) }()
	t.Cleanup(func() {
		cancel()
		<-p.exited
		if t.Failed() {
			t.Logf("cellhostd stderr:\n%s", p.stderr.String())
		}
	})
	return p
}

// url is the listener ("front" or "admin") cellhostd reports on stdout once
// every cell is active.
func (p *cellhostdProc) url(t *testing.T, listener string) string {
	t.Helper()
	deadline := time.After(60 * time.Second)
	for {
		for _, l := range strings.SplitAfter(p.stdout.String(), "\n") {
			if addr, ok := strings.CutPrefix(l, listener+" "); ok && strings.HasSuffix(addr, "\n") {
				return "http://" + strings.TrimSpace(addr)
			}
		}
		select {
		case <-p.exited:
			t.Fatalf("cellhostd exited before it served: %s", p.stderr.String())
		case <-deadline:
			t.Fatalf("cellhostd did not serve within a minute: %s", p.stderr.String())
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// wait is cellhostd's exit error once it has ended by itself or by a signal.
func (p *cellhostdProc) wait(t *testing.T) error {
	t.Helper()
	select {
	case <-p.exited:
	case <-time.After(60 * time.Second):
		t.Fatalf("cellhostd did not exit within a minute: %s", p.stderr.String())
	}
	return p.err
}

// stop ends cellhostd as an operator does, and fails unless it stops cleanly.
func (p *cellhostdProc) stop(t *testing.T) {
	t.Helper()
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := p.wait(t); err != nil {
		t.Fatalf("cellhostd after SIGTERM: %v", err)
	}
}

// runCellhostd seeds the colliding world under cellhostd's own names (its
// cells are c-00 and c-01, at /c/c00/ and /c/c01/, in --dir/c-00 and
// --dir/c-01) and runs the binary over it with --seed=false, so the cells it
// serves are the world's. It returns the front listener's URL and the two
// cells.
func runCellhostd(t *testing.T) (string, cell, cell) {
	t.Helper()
	dir := t.TempDir()
	c00 := seedCellIn(t, dir, "c-00", cellSeed{slug: "c00", ownerName: alphaSeed.ownerName})
	c01 := seedCellIn(t, dir, "c-01", cellSeed{slug: "c01", ownerName: bravoSeed.ownerName})
	return startCellhostd(t, "--dir", dir, "--cells", "2", "--seed=false").url(t, "front"), c00, c01
}
