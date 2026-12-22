package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/e2e/fixtures"
	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// runFixture runs `conchd agent fixture <args>` and returns stdout, stderr
// and the error.
func runFixture(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	err := runAgent(append([]string{"fixture"}, args...), &out, &errOut)
	return out.String(), errOut.String(), err
}

// fixtureWorld is an aiWorld (one owner, root, who may sponsor) with three
// channels: alpha and beta, public, root a member of each, and gamma, which
// the fixture is never granted.
func fixtureWorld(t *testing.T) (*aiWorld, map[string]store.Channel) {
	t.Helper()
	w := newAIWorld(t, false)
	ctx := context.Background()
	chs := map[string]store.Channel{}
	for _, n := range []string{"alpha", "beta", "gamma"} {
		ch, err := w.st.CreateUnownedChannel(ctx, "system", n, schema.ChannelPublic)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.st.PutChannelMember(ctx, "system", ch.ID, w.root.ID, 0, nil); err != nil {
			t.Fatal(err)
		}
		chs[n] = ch
	}
	return w, chs
}

func (w *aiWorld) fixture(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	return runFixture(t, append([]string{"--data", w.dir}, args...)...)
}

// checkedInManifest decodes the checked-in file on its own, as a test of
// #1607 would, without the command's code.
func checkedInManifest(t *testing.T) schema.PutAgentManifestRequestV1 {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "e2e", "fixtures", "fixture-agent-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, fixtures.FixtureAgentManifest) {
		t.Fatal("the embedded fixture manifest is not the checked-in file")
	}
	var m schema.PutAgentManifestRequestV1
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

// assertExactManifest is 03 §5.5's check: the server holds exactly the
// checked-in manifest, with one read+post grant per named channel and
// nothing else.
func assertExactManifest(t *testing.T, st *store.Store, agentID int64, name string, channelIDs ...int64) {
	t.Helper()
	want := checkedInManifest(t)
	got, err := st.AgentManifestByPrincipal(context.Background(), agentID)
	if err != nil {
		t.Fatal(err)
	}
	if got.DisplayName != name || got.Tier != want.Tier ||
		!reflect.DeepEqual(got.Capabilities, want.Capabilities) ||
		len(got.RateLimits) != len(want.RateLimits) || (len(want.RateLimits) > 0 && !reflect.DeepEqual(got.RateLimits, want.RateLimits)) ||
		len(got.Permissions) != 0 || got.Admin != nil {
		t.Errorf("manifest = %+v, want the checked-in %+v named %q", got, want, name)
	}
	var grants []schema.ChannelGrant
	for _, id := range channelIDs {
		grants = append(grants, schema.ChannelGrant{ChannelID: id, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead, schema.ChannelPermissionPost}})
	}
	if !reflect.DeepEqual(got.Channels, grants) {
		t.Errorf("channel grants = %+v, want %+v", got.Channels, grants)
	}
}

// The checked-in file is narrow: messaging only, no grants, no permissions,
// no admin block, no voice; and the command's reading of it is the file.
func TestFixtureManifestIsNarrow(t *testing.T) {
	m := checkedInManifest(t)
	if m.DisplayName != agentFixtureDefaultName || len(m.Channels) != 0 || len(m.Permissions) != 0 || m.Admin != nil ||
		!reflect.DeepEqual(m.Capabilities, []schema.Capability{schema.CapabilityMessagesRead, schema.CapabilityMessagesPost}) {
		t.Errorf("checked-in manifest = %+v", m)
	}
	tests := []struct {
		name, raw, wantErr string
	}{
		{"the file", string(fixtures.FixtureAgentManifest), ""},
		{"a grant", `{"display_name":"f","tier":"A","capabilities":["messages.read"],"channels":[{"channel_id":1,"permissions":["read"]}]}`, "may list none"},
		{"permissions", `{"display_name":"f","tier":"A","capabilities":["messages.read"],"permissions":["manage_members"]}`, "may list none"},
		{"an admin block", `{"display_name":"f","tier":"A","capabilities":["messages.read"],"admin":{"approval_channel_id":1}}`, "may list none"},
		{"another capability", `{"display_name":"f","tier":"A","capabilities":["messages.read","files.upload"]}`, `"files.upload"`},
		{"no capability", `{"display_name":"f","tier":"A"}`, "no capability"},
		{"an unknown field", `{"display_name":"f","tier":"A","capabilities":["messages.read"],"voice":true}`, "does not decode"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := fixtureAgentManifest([]byte(tt.raw), "fx", []int64{7})
			if tt.wantErr == "" {
				if err != nil || got.DisplayName != "fx" || len(got.Channels) != 1 || got.Channels[0].ChannelID != 7 {
					t.Errorf("got %+v, %v", got, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("err = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

// captureLogs sends the standard and structured loggers to a buffer for
// the rest of the test.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prevOut, prevFlags, prevSlog := log.Writer(), log.Flags(), slog.Default()
	log.SetOutput(&buf)
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
		slog.SetDefault(prevSlog)
	})
	return &buf
}

// The whole of a create: one token line on stdout, an agent holding exactly
// the checked-in manifest in the named channels and seated in them,
// sponsored by the lowest-id owner, audited as the host, and the token in
// no log line, no stderr and no audit row.
func TestAgentFixtureCreate(t *testing.T) {
	logs := captureLogs(t)
	w, chs := fixtureWorld(t)
	stdout, stderr, err := w.fixture(t, "--channels", "alpha, beta,alpha")
	if err != nil {
		t.Fatalf("fixture: %v\n%s", err, stderr)
	}
	token := strings.TrimSuffix(stdout, "\n")
	if strings.Count(stdout, "\n") != 1 || !strings.HasPrefix(token, schema.CredentialTokenPrefix) || len(token) != schema.CredentialTokenLength {
		t.Fatalf("stdout is not exactly one credential line: %q", stdout)
	}
	ctx := context.Background()
	who, err := w.st.ResolveCredential(ctx, token)
	if err != nil || who.Kind != store.PrincipalAgent || who.Name != agentFixtureDefaultName {
		t.Fatalf("the token resolves to %+v, %v", who, err)
	}
	assertExactManifest(t, w.st, who.ID, agentFixtureDefaultName, chs["alpha"].ID, chs["beta"].ID)
	for _, n := range []string{"alpha", "beta"} {
		if ok, err := w.st.IsChannelMember(ctx, chs[n].ID, who.ID); err != nil || !ok {
			t.Errorf("agent seated in %s = %v, %v", n, ok, err)
		}
	}
	if ok, _ := w.st.IsChannelMember(ctx, chs["gamma"].ID, who.ID); ok {
		t.Error("agent seated in gamma, which was not named")
	}
	if sp, found, err := w.st.AgentSponsor(ctx, who.ID); err != nil || !found || sp != w.root.ID {
		t.Errorf("sponsor = %d, %v, %v; want root %d", sp, found, err, w.root.ID)
	}
	creds, err := w.st.ListCredentials(ctx, who.ID)
	if err != nil || len(creds) != 1 || creds[0].Label != agentFixtureCredentialLabel {
		t.Errorf("credentials = %+v, %v", creds, err)
	}

	subject := fmt.Sprintf("principal:%d", who.ID)
	seen := map[string]bool{}
	for _, e := range w.audit(t) {
		if strings.Contains(e.Actor+e.Action+e.Subject+e.Detail, token) {
			t.Errorf("audit row %d holds the token", e.ID)
		}
		if e.Subject == subject {
			seen[e.Action] = true
			if e.Actor != "system" {
				t.Errorf("%s actor = %q, want the host", e.Action, e.Actor)
			}
			if e.Action == string(schema.AuditActionAgentSponsorSet) && e.Detail != fmt.Sprintf("sponsor=principal:%d", w.root.ID) {
				t.Errorf("agent_sponsor_set detail = %q", e.Detail)
			}
		}
	}
	for _, a := range []string{store.AuditPrincipalCreated, "manifest_created", string(schema.AuditActionAgentSponsorSet), "credential_created"} {
		if !seen[a] {
			t.Errorf("no %s audit row for the agent; saw %v", a, seen)
		}
	}
	if strings.Contains(stderr, token) {
		t.Error("stderr holds the token")
	}
	if !strings.Contains(stderr, "will not be shown again") {
		t.Errorf("stderr = %q", stderr)
	}
	if strings.Contains(logs.String(), token) {
		t.Error("a log line holds the token")
	}
}

// --credential-file writes the token to a new 0600 file and nothing to
// stdout; an existing file, or a link, is refused before anything is written.
func TestAgentFixtureCredentialFile(t *testing.T) {
	w, _ := fixtureWorld(t)
	path := filepath.Join(t.TempDir(), "fixture.cred")
	stdout, stderr, err := w.fixture(t, "--channels", "alpha", "--credential-file", path)
	if err != nil {
		t.Fatalf("fixture: %v\n%s", err, stderr)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want nothing", stdout)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(path) // #nosec G304 -- the test's own temp file
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSuffix(string(raw), "\n")
	if _, err := w.st.ResolveCredential(context.Background(), token); err != nil {
		t.Errorf("the file's token does not resolve: %v", err)
	}
	if strings.Contains(stderr, token) {
		t.Error("stderr holds the token")
	}

	// An existing file and a link to a missing one are both refused, the
	// file left as it was and nothing written.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Join(t.TempDir(), "absent"), link); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, link} {
		before := w.counts(t)
		if _, _, err := w.fixture(t, "--channels", "alpha", "--name", "other", "--credential-file", p); err == nil || !strings.Contains(err.Error(), "must not exist") {
			t.Errorf("%s: err = %v", p, err)
		}
		if after := w.counts(t); after != before {
			t.Errorf("%s: refused run changed %s -> %s", p, before, after)
		}
	}
	again, _ := os.ReadFile(path) // #nosec G304 -- the test's own temp file
	if !bytes.Equal(again, raw) {
		t.Error("the existing file was changed")
	}
}

// Each refusal writes nothing, prints nothing on stdout and says why.
func TestAgentFixtureRefusals(t *testing.T) {
	w, chs := fixtureWorld(t)
	if _, _, err := w.fixture(t, "--channels", "alpha"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	mustCreate(t, w.st, "mia")
	// An archived channel, and an AI administrator to refuse --replace on.
	db, err := sql.Open("sqlite", "file:"+filepath.Join(w.dir, "conch.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE channels SET archived_at = 1 WHERE id = ?", chs["gamma"].ID); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	admin, err := w.st.CreatePrincipalAs(ctx, "system", store.PrincipalAgent, "boss")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.st.PutAgentManifest(ctx, "system", admin.ID, aiAdminManifest("boss", chs["alpha"].ID, []schema.Permission{schema.PermManageMembers}, schema.AgentAdminV1{})); err != nil {
		t.Fatal(err)
	}
	// An agent with a credential this command did not mint, and a server
	// bot whose only credential carries the fixture label.
	prod, err := w.st.CreatePrincipalAs(ctx, "system", store.PrincipalAgent, "prod")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.st.PutAgentManifest(ctx, "system", prod.ID, schema.PutAgentManifestRequestV1{DisplayName: "prod", Tier: schema.AgentTierA,
		Capabilities: []schema.Capability{schema.CapabilityMessagesRead, schema.CapabilityMessagesPost, schema.CapabilityFilesUpload}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.st.CreateCredential(ctx, "system", prod.ID, "deploy", nil); err != nil {
		t.Fatal(err)
	}
	bot, err := w.st.CreatePrincipalAs(ctx, "system", store.PrincipalAgent, "bot")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.st.PutBotProfile(ctx, "system", bot.ID, schema.PutBotProfileRequestV1{
		Enabled: true, Persona: "Answers questions.", ProviderAdapter: schema.BotAdapterOllama,
		ProviderEndpoint: "HTTP://127.0.0.1:11434", ProviderLocality: schema.BotLocalitySelfHosted, Model: "llama3.1:8b",
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.st.CreateCredential(ctx, "system", bot.ID, agentFixtureCredentialLabel, nil); err != nil {
		t.Fatal(err)
	}
	disabled, err := w.st.CreatePrincipalAs(ctx, "system", store.PrincipalAgent, "sleepy")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.st.DisablePrincipal(ctx, "system", disabled.ID); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"no channels", nil, "--channels"},
		{"unknown channel", []string{"--channels", "alpha,nosuch", "--name", "fx2"}, `no channel is named "nosuch"`},
		{"archived channel", []string{"--channels", "gamma", "--name", "fx2"}, "archived"},
		{"existing name", []string{"--channels", "alpha"}, "give --replace"},
		{"a person's name", []string{"--channels", "alpha", "--name", "mia", "--replace"}, "is a person"},
		{"an AI administrator", []string{"--channels", "alpha", "--name", "boss", "--replace"}, "AI administrator"},
		{"a disabled agent", []string{"--channels", "alpha", "--name", "sleepy", "--replace"}, "is disabled"},
		{"an agent with a non-fixture credential", []string{"--channels", "alpha", "--name", "prod", "--replace"}, `labelled "deploy"`},
		{"a server bot", []string{"--channels", "alpha", "--name", "bot", "--replace"}, "bot profile"},
		{"a sponsor nobody is", []string{"--channels", "alpha", "--name", "fx2", "--sponsor", "nobody"}, "names no person"},
		{"a member sponsor", []string{"--channels", "alpha", "--name", "fx2", "--sponsor", "mia"}, "enabled operator or owner"},
		{"another community", []string{"--channels", "alpha", "--name", "fx2", "--community", "games"}, "only the default community"},
		{"a positional name", []string{"--channels", "alpha", "fx2"}, "unexpected argument"},
		{"a bad name", []string{"--channels", "alpha", "--name", " "}, "agent name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := w.counts(t)
			stdout, _, err := w.fixture(t, tt.args...)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("err = %v, want %q", err, tt.wantErr)
			}
			if stdout != "" {
				t.Errorf("a refusal printed %q", stdout)
			}
			if after := w.counts(t); after != before {
				t.Errorf("refused run changed %s -> %s", before, after)
			}
		})
	}
	// The refused --replace left prod's manifest and credential alone.
	if m, err := w.st.AgentManifestByPrincipal(ctx, prod.ID); err != nil || len(m.Capabilities) != 3 {
		t.Errorf("prod manifest = %+v, %v", m, err)
	}
	if creds, err := w.st.ListCredentials(ctx, prod.ID); err != nil || len(creds) != 1 || creds[0].RevokedAt != nil {
		t.Errorf("prod credentials = %+v, %v", creds, err)
	}
	// The default community, named, is accepted.
	if _, _, err := w.fixture(t, "--channels", "alpha", "--name", "fx3", "--community", defaultCommunitySlug); err != nil {
		t.Errorf("--community %s: %v", defaultCommunitySlug, err)
	}
	// A traced shell is refused for stdout and allowed with a file.
	t.Setenv("SHELLOPTS", "braceexpand:xtrace")
	if _, _, err := w.fixture(t, "--channels", "alpha", "--name", "fx4"); err == nil || !strings.Contains(err.Error(), "set -x") {
		t.Errorf("traced shell: err = %v", err)
	}
	if _, _, err := w.fixture(t, "--channels", "alpha", "--name", "fx4", "--credential-file", filepath.Join(t.TempDir(), "c")); err != nil {
		t.Errorf("traced shell with a file: %v", err)
	}
}

// With no owner who may sponsor, the command refuses and writes nothing.
func TestAgentFixtureNoEligibleSponsor(t *testing.T) {
	t.Setenv("CONCHD_DATA", "")
	t.Setenv("CONCHD_SERVER_NAME", "")
	dir := t.TempDir()
	st := openData(t, dir)
	ctx := context.Background()
	if _, err := st.CreateUnownedChannel(ctx, "system", "alpha", schema.ChannelPublic); err != nil {
		t.Fatal(err)
	}
	w := &aiWorld{dir: dir, st: st}
	before := w.counts(t)
	_, _, err := runFixture(t, "--data", dir, "--channels", "alpha")
	if err == nil || !strings.Contains(err.Error(), "no owner may sponsor") {
		t.Errorf("err = %v", err)
	}
	if after := w.counts(t); after != before {
		t.Errorf("refused run changed %s -> %s", before, after)
	}
}

// --replace rewrites a widened manifest back to the checked-in one in the
// channels now named, revokes every earlier credential and mints one; an
// explicit --sponsor moves the sponsor.
func TestAgentFixtureReplace(t *testing.T) {
	w, chs := fixtureWorld(t)
	ctx := context.Background()
	first, _, err := w.fixture(t, "--channels", "alpha")
	if err != nil {
		t.Fatal(err)
	}
	oldToken := strings.TrimSpace(first)
	who, err := w.st.ResolveCredential(ctx, oldToken)
	if err != nil {
		t.Fatal(err)
	}
	// A second fixture credential, and a manifest widened by hand.
	_, handToken, err := w.st.CreateCredential(ctx, "system", who.ID, agentFixtureCredentialLabel, nil)
	if err != nil {
		t.Fatal(err)
	}
	wide := checkedInManifest(t)
	wide.Capabilities = append(wide.Capabilities, schema.CapabilityFilesUpload)
	wide.Channels = []schema.ChannelGrant{{ChannelID: chs["gamma"].ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead, schema.ChannelPermissionAttach}}}
	if _, _, err := w.st.PutAgentManifest(ctx, "system", who.ID, wide); err != nil {
		t.Fatal(err)
	}
	opal := mustCreate(t, w.st, "opal").ID
	if _, err := w.st.SetRole(ctx, fmt.Sprintf("principal:%d", w.root.ID), w.root.ID, opal, store.RoleOperator, nil); err != nil {
		t.Fatal(err)
	}

	// An operator sponsor holds the agent to its ceiling (issue #3150):
	// opal joins beta itself, an ordinary membership.
	if _, err := w.st.JoinChannel(ctx, chs["beta"].ID, opal, time.Now()); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := w.fixture(t, "--channels", "beta", "--replace", "--sponsor", "opal")
	if err != nil {
		t.Fatalf("replace: %v\n%s", err, stderr)
	}
	newToken := strings.TrimSpace(stdout)
	for _, old := range []string{oldToken, handToken} {
		if _, err := w.st.ResolveCredential(ctx, old); err == nil {
			t.Error("an earlier credential still resolves")
		}
	}
	again, err := w.st.ResolveCredential(ctx, newToken)
	if err != nil || again.ID != who.ID {
		t.Fatalf("the new token resolves to %+v, %v; want principal %d", again, err, who.ID)
	}
	assertExactManifest(t, w.st, who.ID, agentFixtureDefaultName, chs["beta"].ID)
	if sp, _, _ := w.st.AgentSponsor(ctx, who.ID); sp != opal {
		t.Errorf("sponsor = %d, want opal %d", sp, opal)
	}
	if !strings.Contains(stderr, "earlier credentials are revoked") || strings.Contains(stderr, newToken) {
		t.Errorf("stderr = %q", stderr)
	}
	revoked := 0
	for _, e := range w.audit(t) {
		if e.Action == "credential_revoked" && e.Subject == fmt.Sprintf("principal:%d", who.ID) {
			revoked++
		}
		if strings.Contains(e.Detail, newToken) || strings.Contains(e.Detail, oldToken) {
			t.Errorf("audit row %d holds a token", e.ID)
		}
	}
	if revoked == 0 {
		t.Error("no credential_revoked audit row")
	}
}

func mustCreate(t *testing.T, st *store.Store, name string) store.Principal {
	t.Helper()
	p, err := st.CreatePrincipalAs(context.Background(), "system", store.PrincipalHuman, name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// mcpRPC is one JSON-RPC call to srv's /mcp as the bearer of token; it
// returns the HTTP status and the decoded result.
func mcpRPC(t *testing.T, srv *server.Server, token, method string, params any) (int, map[string]any) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	srv.Handler().ServeHTTP(rec, req)
	var resp struct {
		Result map[string]any `json:"result"`
	}
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s: decode %s: %v", method, rec.Body.String(), err)
		}
	}
	return rec.Code, resp.Result
}

// The end-to-end test of the issue: provision the fixture on the host, then,
// on a server over the same database, the agent posts and reads over MCP in
// its granted channels and is refused in a channel it was not granted; the
// tool list offers no way to provision one.
func TestAgentFixtureEndToEndOverMCP(t *testing.T) {
	w, chs := fixtureWorld(t)
	srv := server.New(server.Config{AuthMode: server.AuthRequired, Version: "t"}, w.st)
	stdout, _, err := w.fixture(t, "--channels", "alpha,beta")
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSpace(stdout)

	call := func(tool string, args map[string]any) (bool, map[string]any) {
		t.Helper()
		code, res := mcpRPC(t, srv, token, "tools/call", map[string]any{"name": tool, "arguments": args})
		if code != http.StatusOK {
			t.Fatalf("%s: status %d", tool, code)
		}
		isErr, _ := res["isError"].(bool)
		return isErr, res
	}
	for _, ch := range []string{"alpha", "beta"} {
		body := "hello from the fixture in " + ch
		if isErr, res := call("post_message", map[string]any{"channel": ch, "body": body}); isErr {
			t.Fatalf("post_message %s: %v", ch, res)
		}
		isErr, res := call("read_channel", map[string]any{"channel": ch})
		if isErr {
			t.Fatalf("read_channel %s: %v", ch, res)
		}
		raw, _ := json.Marshal(res)
		if !strings.Contains(string(raw), body) {
			t.Errorf("read_channel %s does not hold the post: %s", ch, raw)
		}
		if n, err := w.st.CountMessages(context.Background(), chs[ch].ID); err != nil || n != 1 {
			t.Errorf("%s holds %d messages, %v; want the one post", ch, n, err)
		}
	}
	for _, tool := range []string{"post_message", "read_channel"} {
		if isErr, _ := call(tool, map[string]any{"channel": "gamma", "body": "x"}); !isErr {
			t.Errorf("%s in gamma, not granted, was allowed", tool)
		}
	}

	// No MCP tool provisions an agent.
	code, res := mcpRPC(t, srv, token, "tools/list", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("tools/list status %d", code)
	}
	tools, _ := res["tools"].([]any)
	var names []string
	for _, tl := range tools {
		if m, ok := tl.(map[string]any); ok {
			n, _ := m["name"].(string)
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		t.Fatalf("tools/list = %v", res)
	}
	for _, n := range names {
		if strings.Contains(n, "fixture") || strings.Contains(n, "principal") || strings.Contains(n, "credential") || strings.Contains(n, "manifest") {
			t.Errorf("tools/list offers %q", n)
		}
	}
	if !slices.Contains(names, "post_message") || !slices.Contains(names, "read_channel") {
		t.Errorf("tools/list = %v", names)
	}

	// The creation trail names the sponsor.
	sp, found, err := w.st.AgentSponsor(context.Background(), w.agentID(t, agentFixtureDefaultName))
	if err != nil || !found || sp != w.root.ID {
		t.Errorf("sponsor = %d, %v, %v", sp, found, err)
	}
}

func TestAgentDispatch(t *testing.T) {
	tests := []struct {
		args    []string
		wantErr string
	}{
		{nil, "no command given"},
		{[]string{"bogus"}, "unknown command"},
		{[]string{"help"}, ""},
	}
	for _, tt := range tests {
		var out, errOut bytes.Buffer
		err := runAgent(tt.args, &out, &errOut)
		if tt.wantErr == "" {
			if err != nil || !strings.Contains(out.String(), "conchd agent fixture") {
				t.Errorf("%v: %v, %q", tt.args, err, out.String())
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
			t.Errorf("%v: err = %v", tt.args, err)
		}
	}
}

// --replace with no --sponsor keeps a sponsor only while they may sponsor:
// a demoted sponsor gives way to the lowest-id eligible owner, and with no
// eligible owner either the command refuses and writes nothing.
func TestAgentFixtureReplaceIneligibleSponsor(t *testing.T) {
	w, chs := fixtureWorld(t)
	ctx := context.Background()
	opal := mustCreate(t, w.st, "opal").ID
	rootActor := fmt.Sprintf("principal:%d", w.root.ID)
	if _, err := w.st.SetRole(ctx, rootActor, w.root.ID, opal, store.RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
	// An operator sponsor holds the agent to its ceiling (issue #3150).
	if _, err := w.st.JoinChannel(ctx, chs["alpha"].ID, opal, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.fixture(t, "--channels", "alpha", "--sponsor", "opal"); err != nil {
		t.Fatal(err)
	}
	agent := w.agentID(t, agentFixtureDefaultName)
	// Demoting opal pauses the agent (B5d); an owner enables it again under
	// a still-ineligible sponsor only by writing the row back by hand, so
	// the at-use rule is what --replace meets.
	if _, err := w.st.SetRole(ctx, rootActor, w.root.ID, opal, store.RoleMember, nil); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(w.dir, "conch.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(ctx, "UPDATE principals SET disabled_at = NULL WHERE id = ?", agent); err != nil {
		t.Fatal(err)
	}
	if ok, err := w.st.AgentSponsorEligible(ctx, agent); err != nil || ok {
		t.Fatalf("sponsor eligible = %v, %v; want an ineligible sponsor", ok, err)
	}

	// No eligible owner either: root is made a plain operator by hand.
	if _, err := db.ExecContext(ctx, "UPDATE principals SET owner = 0 WHERE id = ?", w.root.ID); err != nil {
		t.Fatal(err)
	}
	before := w.counts(t)
	creds, _ := w.st.ListCredentials(ctx, agent)
	if _, _, err := w.fixture(t, "--channels", "alpha", "--replace"); err == nil || !strings.Contains(err.Error(), "no owner may") {
		t.Errorf("no eligible owner: err = %v", err)
	}
	if after := w.counts(t); after != before {
		t.Errorf("refused run changed %s -> %s", before, after)
	}
	if again, _ := w.st.ListCredentials(ctx, agent); !reflect.DeepEqual(again, creds) {
		t.Errorf("refused run changed the credentials: %+v -> %+v", creds, again)
	}

	// With root an owner again, the sponsor moves to root.
	if _, err := db.ExecContext(ctx, "UPDATE principals SET owner = 1 WHERE id = ?", w.root.ID); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := w.fixture(t, "--channels", "alpha", "--replace")
	if err != nil {
		t.Fatalf("replace: %v\n%s", err, stderr)
	}
	if sp, _, _ := w.st.AgentSponsor(ctx, agent); sp != w.root.ID {
		t.Errorf("sponsor = %d, want root %d", sp, w.root.ID)
	}
	if ok, _ := w.st.AgentSponsorEligible(ctx, agent); !ok {
		t.Error("the sponsor is still ineligible")
	}
	if _, err := w.st.ResolveCredential(ctx, strings.TrimSpace(stdout)); err != nil {
		t.Errorf("the new credential does not resolve: %v", err)
	}
}
