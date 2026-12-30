package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/njdaniel/conch/e2e/fixtures"
	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The fixture agent host command (Permissions V2 B5i, issue #3153;
// docs/design/permissions-v2/03-design.md §5.0 "Fixture agent", §5.5;
// 04-multi-community.md §5.3):
//
//	conchd agent fixture --data <dir> --channels <name,...> [--voice-channel <id>]
//	                     [--name fixture-agent] [--sponsor <person>] [--replace]
//	                     [--credential-file <path>] [--community <slug>]
//	                     [--server-name <name>]
//
// It provisions, offline on the data directory, the one narrow agent that
// automated tests drive over MCP: the manifest checked in at
// e2e/fixtures/fixture-agent-manifest.json (messaging capabilities only, no
// permissions, no admin block, no voice), plus one channel grant per channel
// named with --channels, and one credential, printed once.
//
// With --voice-channel (issue #3248, decision D-B4-4 (b)) it is the other
// checked-in manifest, fixture-agent-voice-manifest.json: the narrow one plus
// voice.join. The one channel named by its id is granted voice_listen and
// voice_talk beside read and post, and no other channel is. What those
// grants may do is the server's to say, on every request: this command gives
// no way into voice on a server that lets no agent in (agentVoiceReady,
// internal/server/agent_voice.go).
//
// Only the host provisions one. No REST route and no MCP tool reaches this
// code, and a server never runs it on its own. Everything it writes is
// audited with the host's actor, "system", as the other host commands are.
// A host write applies directly (decision D-B5-3 (c)): it raises no scope
// re-approval.
//
// The credential is the only secret it handles. It goes to stdout, alone on
// one line, or to --credential-file, a new file created 0600, and nowhere
// else: not on stderr, not in an error, not in an audit row (the store's
// credential_created names the credential's id and label only). Every
// refusal that can be decided from what is stored is made before anything is
// written.

const (
	// agentFixtureDefaultName is the agent's name when --name is not given;
	// it is the checked-in manifest's display name.
	agentFixtureDefaultName = "fixture-agent"
	// agentFixtureCredentialLabel labels every credential the command mints.
	agentFixtureCredentialLabel = "fixture-agent"
	// agentFixtureCredentialLifetime is the credential's renewable lifetime,
	// as for an AI administrator's.
	agentFixtureCredentialLifetime = 90 * 24 * time.Hour
	// defaultCommunitySlug is the one --community value a single-mode server
	// accepts. Multi mode (04-multi-community.md, P2+) gives other slugs a
	// meaning; until then the default community is the whole server.
	defaultCommunitySlug = "default"
)

func agentUsage(w io.Writer) {
	_, _ = fmt.Fprint(w, `Usage:
  conchd agent fixture --data <dir> --channels <name,...> [--voice-channel <id>]
                     [--name fixture-agent] [--sponsor <person>] [--replace]
                     [--credential-file <path>] [--community default]
                     [--server-name <name>]

fixture provisions the fixture agent for automated tests: an agent holding
exactly the manifest checked in at e2e/fixtures/fixture-agent-manifest.json
(read and post only), granted and seated in each channel --channels names,
which must exist. Its sponsor is the lowest-id owner, or the operator or owner
--sponsor names; with neither it refuses. It prints the agent's credential
once, on stdout, or writes it to --credential-file, a new file created 0600.
A name that exists is refused unless --replace, which rewrites the agent's
manifest to the checked-in one and revokes its earlier credentials.

--voice-channel <id> uses e2e/fixtures/fixture-agent-voice-manifest.json
instead: the same, plus joining, hearing and talking in the voice of that one
channel, which is granted read and post as well. --channels may then be left
out.
`)
}

func runAgent(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		agentUsage(stderr)
		return errors.New("agent: no command given")
	}
	switch args[0] {
	case "fixture":
		return runAgentFixture(args[1:], stdout, stderr)
	case "-h", "--help", "help":
		agentUsage(stdout)
		return nil
	default:
		agentUsage(stderr)
		return fmt.Errorf("agent: unknown command %q", args[0])
	}
}

// fixtureAgentManifest decodes a checked-in manifest and returns the PUT
// body for an agent named name granted channels: the file's tier,
// capabilities and rate limits as they are, its display name replaced by
// name, and one grant per channel with the channel permissions the
// capabilities use. voiceChannel, one of channelIDs, is the only channel
// voice.join gives anything in: voice_listen and voice_talk. It is 0 for the
// narrow file, which must not list voice.join; a voice file must.
//
// It refuses a file that lists channel grants, permissions or an admin block,
// or any other capability: a fixture is narrow by construction, and a widened
// file is a review question, not something to apply.
func fixtureAgentManifest(raw []byte, name string, channelIDs []int64, voiceChannel int64) (schema.PutAgentManifestRequestV1, error) {
	var req schema.PutAgentManifestRequestV1
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, fmt.Errorf("the checked-in fixture manifest does not decode: %w", err)
	}
	if dec.More() {
		return req, errors.New("the checked-in fixture manifest has trailing data")
	}
	if len(req.Channels) != 0 || len(req.Permissions) != 0 || req.Admin != nil {
		return req, errors.New("the checked-in fixture manifest lists channel grants, permissions or an admin block; it may list none")
	}
	var perms []schema.ChannelPermission
	voice := false
	for _, c := range req.Capabilities {
		switch {
		case c == schema.CapabilityMessagesRead:
			perms = append(perms, schema.ChannelPermissionRead)
		case c == schema.CapabilityMessagesPost:
			perms = append(perms, schema.ChannelPermissionPost)
		case c == schema.CapabilityVoiceJoin && voiceChannel != 0:
			voice = true
		case voiceChannel != 0:
			return req, fmt.Errorf("the checked-in fixture voice manifest lists capability %q; only messages.read, messages.post and voice.join are allowed", c)
		default:
			return req, fmt.Errorf("the checked-in fixture manifest lists capability %q; only messages.read and messages.post are allowed", c)
		}
	}
	if len(perms) == 0 {
		return req, errors.New("the checked-in fixture manifest lists no capability")
	}
	if voiceChannel != 0 && !voice {
		return req, errors.New("the checked-in fixture voice manifest does not list voice.join")
	}
	req.DisplayName = name
	granted := false
	for _, id := range channelIDs {
		g := schema.ChannelGrant{ChannelID: id, Permissions: append([]schema.ChannelPermission(nil), perms...)}
		if voice && id == voiceChannel {
			g.Permissions = append(g.Permissions, schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk)
			granted = true
		}
		req.Channels = append(req.Channels, g)
	}
	if voice && !granted {
		return req, fmt.Errorf("channel %d, which voice is for, is not among the channels granted", voiceChannel)
	}
	return req, req.Validate()
}

func runAgentFixture(args []string, stdout, stderr io.Writer) error {
	const cmd = "agent fixture"
	// A broken pipe on stdout must come back as an error, not kill the
	// process between the credential and its printing: the credential is
	// then revoked again (as ai-admin create does).
	signal.Ignore(syscall.SIGPIPE)
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data", os.Getenv("CONCHD_DATA"), "directory for the SQLite database")
	channelsFlag := fs.String("channels", "", "channels to grant, comma-separated names (required without --voice-channel; each must exist)")
	voiceFlag := fs.Int64("voice-channel", 0, "the `id` of the one channel to grant voice in, beside read and post (uses the voice manifest)")
	name := fs.String("name", agentFixtureDefaultName, "the agent's name")
	sponsorFlag := fs.String("sponsor", "", "the agent's sponsor, an enabled operator or owner, by name (default the lowest-id owner)")
	replace := fs.Bool("replace", false, "rewrite an existing fixture agent's manifest and revoke its earlier credentials")
	credFile := fs.String("credential-file", "", "write the credential to this new file (created 0600) instead of stdout")
	community := fs.String("community", "", "the community, by slug (this server runs one: only "+defaultCommunitySlug+" is valid)")
	serverNameFlag := fs.String("server-name", os.Getenv("CONCHD_SERVER_NAME"), "the server's name, which the agent may not take (default "+server.DefaultServerName+")")
	positional, err := parseInterleaved(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 0 {
		return fmt.Errorf("%s: unexpected argument %q (the name is --name); nothing changed", cmd, positional[0])
	}
	if *community != "" && *community != defaultCommunitySlug {
		return fmt.Errorf("%s: --community %q: this server runs one community, so only the default community (--community %s, or no flag) is valid; nothing changed", cmd, *community, defaultCommunitySlug)
	}
	if err := schema.ValidateDisplayName("agent name", *name, schema.MaxPrincipalNameLength); err != nil {
		return fmt.Errorf("%s: %w; nothing changed", cmd, err)
	}
	var channelNames []string
	seenName := map[string]bool{}
	for _, c := range splitList(*channelsFlag) {
		if !seenName[c] {
			seenName[c] = true
			channelNames = append(channelNames, c)
		}
	}
	withVoice := false
	fs.Visit(func(f *flag.Flag) { withVoice = withVoice || f.Name == "voice-channel" })
	manifest := fixtures.FixtureAgentManifest
	if withVoice {
		if *voiceFlag <= 0 {
			return fmt.Errorf("%s: --voice-channel %d is no channel id; nothing changed", cmd, *voiceFlag)
		}
		manifest = fixtures.FixtureAgentVoiceManifest
	}
	if len(channelNames) == 0 && !withVoice {
		return fmt.Errorf("%s: --channels <name,...>, the channels to grant, is required; nothing changed", cmd)
	}
	// The manifest is checked as the store will check it, with placeholder
	// channel ids, before anything is opened or written.
	placeholders := make([]int64, len(channelNames))
	for i := range placeholders {
		placeholders[i] = int64(i + 1)
	}
	voicePlaceholder := int64(0)
	if withVoice {
		voicePlaceholder = int64(len(placeholders) + 1)
		placeholders = append(placeholders, voicePlaceholder)
	}
	if _, err := fixtureAgentManifest(manifest, *name, placeholders, voicePlaceholder); err != nil {
		return fmt.Errorf("%s: %w; nothing changed", cmd, err)
	}
	if *credFile == "" && tracedShell() {
		return fmt.Errorf("%s: the shell traces commands (set -x), which would echo the credential; run it without, or use --credential-file; nothing changed", cmd)
	}
	serverName, err := offlineServerName(cmd, *serverNameFlag)
	if err != nil {
		return err
	}
	if *dataDir != "" {
		if err := refuseUnfinishedRestore(cmd, *dataDir); err != nil {
			return err
		}
	}

	ctx := context.Background()
	st, err := openExisting(ctx, cmd, *dataDir)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	st.SetServerName(serverName)

	// Read-only phase: the channels, the existing agent and the sponsor.
	channelIDs := make([]int64, 0, len(channelNames))
	for _, c := range channelNames {
		ch, err := st.ChannelByName(ctx, c)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return fmt.Errorf("%s: no channel is named %q; create it first; nothing changed", cmd, c)
		case err != nil:
			return fmt.Errorf("%s: %w", cmd, err)
		case ch.Archived():
			return fmt.Errorf("%s: channel %q is archived; nothing changed", cmd, c)
		}
		channelIDs = append(channelIDs, ch.ID)
	}
	voiceChannel := ""
	if withVoice {
		ch, err := agentFixtureVoiceChannel(ctx, st, *voiceFlag)
		if err != nil {
			return fmt.Errorf("%s: --voice-channel %d: %w", cmd, *voiceFlag, err)
		}
		voiceChannel = ch.Name
		if !slices.Contains(channelIDs, ch.ID) {
			channelIDs = append(channelIDs, ch.ID)
			channelNames = append(channelNames, ch.Name)
		}
	}
	req, err := fixtureAgentManifest(manifest, *name, channelIDs, *voiceFlag)
	if err != nil {
		return fmt.Errorf("%s: %w; nothing changed", cmd, err)
	}
	existing, err := agentFixtureExisting(ctx, st, *name)
	if err != nil {
		return fmt.Errorf("%s: %w", cmd, err)
	}
	if existing != nil {
		if !*replace {
			return fmt.Errorf("%s: an agent named %q exists (principal %d); give --replace to rewrite its manifest and revoke its credentials, or choose another --name; nothing changed", cmd, *name, existing.ID)
		}
		if existing.DisabledAt != nil {
			return fmt.Errorf("%s: agent %q (principal %d) is disabled; an owner enables it first (conch admin principal enable), or choose another --name; nothing changed", cmd, *name, existing.ID)
		}
		m, err := st.AgentManifestByPrincipal(ctx, existing.ID)
		switch {
		case err == nil && (len(m.Permissions) != 0 || m.Admin != nil):
			return fmt.Errorf("%s: agent %q (principal %d) is an AI administrator, not a fixture agent; nothing changed (conchd ai-admin revoke retires it)", cmd, *name, existing.ID)
		case err != nil && !errors.Is(err, store.ErrNotFound):
			return fmt.Errorf("%s: %w", cmd, err)
		}
		if err := agentFixtureReplaceable(ctx, st, existing.ID); err != nil {
			return fmt.Errorf("%s: agent %q (principal %d) %w; --replace rewrites only a fixture agent; nothing changed", cmd, *name, existing.ID, err)
		}
	}
	var sponsorID int64
	switch {
	case *sponsorFlag != "":
		if sponsorID, err = aiAdminSponsor(ctx, st, *sponsorFlag); err != nil {
			return fmt.Errorf("%s: %w; nothing changed", cmd, err)
		}
	case existing == nil:
		id, found, err := st.LowestEligibleOwner(ctx)
		if err != nil {
			return fmt.Errorf("%s: %w", cmd, err)
		}
		if !found {
			return fmt.Errorf("%s: no owner may sponsor the agent (an enabled owner who is not a guest); finish an owner's setup first, or name an operator with --sponsor; nothing changed", cmd)
		}
		sponsorID = id
	default:
		// --replace with no --sponsor keeps the agent's sponsor only while
		// that sponsor may sponsor now (B5d's rule, read by the store);
		// otherwise the host's default, the lowest-id eligible owner, takes
		// over, and with none the command refuses here, before any write.
		ok, err := st.AgentSponsorEligible(ctx, existing.ID)
		if err != nil {
			return fmt.Errorf("%s: %w", cmd, err)
		}
		if !ok {
			id, found, err := st.LowestEligibleOwner(ctx)
			if err != nil {
				return fmt.Errorf("%s: %w", cmd, err)
			}
			if !found {
				return fmt.Errorf("%s: agent %q's sponsor may not sponsor it now and no owner may; name an operator with --sponsor; nothing changed", cmd, *name)
			}
			sponsorID = id
		}
	}

	// The credential's destination is opened before anything is written, so
	// a path that cannot take it refuses with nothing changed. O_EXCL refuses
	// an existing file or link: the credential is never written into a file
	// someone else made, or through a link.
	out := stdout
	var file *os.File
	if *credFile != "" {
		file, err = os.OpenFile(*credFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- the host's own path
		if err != nil {
			return fmt.Errorf("%s: --credential-file: %w (it must not exist); nothing changed", cmd, err)
		}
		out = file
	}
	removeFile := func() {
		if file != nil {
			_ = file.Close()
			_ = os.Remove(*credFile)
			file = nil
		}
	}

	agentID, token, err := agentFixtureWrite(ctx, st, agentFixturePlan{
		cmd: cmd, name: *name, existing: existing, sponsorID: sponsorID, channelIDs: channelIDs, req: req,
	})
	if err != nil {
		removeFile()
		return err
	}
	// The printed copy is the only one: if it cannot be written, the
	// credential is revoked again rather than left live with nobody holding it.
	_, werr := fmt.Fprintln(out, token)
	if file != nil && werr == nil {
		if werr = file.Sync(); werr == nil {
			werr = file.Close()
			file = nil
		}
	}
	if werr != nil {
		removeFile()
		if _, rerr := st.RevokeAllCredentials(ctx, "system", agentID); rerr != nil {
			return fmt.Errorf("%s: the credential could not be written and could not be revoked again: disable principal %d (conch admin principal disable %d)", cmd, agentID, agentID)
		}
		return fmt.Errorf("%s: the credential could not be written, so it was revoked again; run the command again with --replace", cmd)
	}
	where := "stdout"
	if *credFile != "" {
		where = *credFile
	}
	verb := "created"
	if existing != nil {
		verb = "replaced; its earlier credentials are revoked"
	}
	_, _ = fmt.Fprintf(stderr, "Fixture agent %q (principal %d) %s. It may read and post in: %s.\n", *name, agentID, verb, strings.Join(channelNames, ", "))
	if withVoice {
		_, _ = fmt.Fprintf(stderr, "Its manifest gives it voice in: %s. No server lets an agent into voice yet. The grant starts to count by itself with the version that does: the agent then hears and sees everything in that channel's voice, including cameras and screen shares, and may keep it. Remove the agent before then if you no longer need it.\n", voiceChannel)
	}
	_, _ = fmt.Fprintf(stderr, "Its credential is on %s and will not be shown again; it renews on use and lasts %d days idle. A running server accepts it already.\n",
		where, int(agentFixtureCredentialLifetime.Hours()/24))
	return nil
}

// agentFixtureVoiceChannel is the channel --voice-channel names, read-only. A
// temporary room is refused: an agent's voice there is decided by its lobby
// (issue #3249), so a grant on the room itself would do nothing. A lobby is
// refused for the other half of that rule: a grant on it reaches every
// member-visible room made from it (03-design.md §6.4), which is more than one
// channel. So is an archived channel, which has no voice. The returned error
// says what is wrong with the channel.
func agentFixtureVoiceChannel(ctx context.Context, st *store.Store, id int64) (store.Channel, error) {
	ch, err := st.ChannelByID(ctx, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return store.Channel{}, errors.New("no channel has that id; nothing changed")
	case err != nil:
		return store.Channel{}, err
	case ch.Temporary:
		return store.Channel{}, fmt.Errorf("%q is a temporary room, where no agent is given voice; nothing changed", ch.Name)
	case ch.TemporaryRoomLobby:
		return store.Channel{}, fmt.Errorf("%q is a lobby for temporary rooms, and voice there would reach every open room made from it; nothing changed", ch.Name)
	case ch.Archived():
		return store.Channel{}, fmt.Errorf("%q is archived and has no voice; nothing changed", ch.Name)
	}
	return ch, nil
}

// agentFixtureExisting finds the principal named exactly name, read-only. A
// person of that name is refused here, since --replace only rewrites an
// agent; a name that only looks the same is left to the creating
// transaction (ErrDuplicate).
func agentFixtureExisting(ctx context.Context, st *store.Store, name string) (*schema.PrincipalAdminV1, error) {
	page, err := st.ListPrincipals(ctx, store.PrincipalFilter{NamePrefix: name, Limit: 200}, time.Now())
	if err != nil {
		return nil, err
	}
	for i := range page {
		if page[i].Name != name {
			continue
		}
		if page[i].Kind != schema.PrincipalAgent {
			return nil, fmt.Errorf("principal %q (%d) is a person, not an agent; choose another --name; nothing changed", name, page[i].ID)
		}
		return &page[i], nil
	}
	return nil, nil
}

// agentFixtureReplaceable refuses --replace on an agent that is not a
// fixture agent: one holding a credential, live or revoked, that this command
// did not mint (a production agent, a posting agent, an agent given a
// credential by hand), or one with a bot profile (a server chatbot). Such an
// agent is never narrowed or signed out by this command. An agent with no
// credential at all, as a failed earlier run leaves it, passes. The returned
// error completes the sentence "agent X (principal N) ...".
func agentFixtureReplaceable(ctx context.Context, st *store.Store, agentID int64) error {
	bot, err := st.BotStatus(ctx, agentID)
	if err != nil {
		return err
	}
	if bot.Profiled {
		return errors.New("is a server bot (it has a bot profile), not a fixture agent")
	}
	creds, err := st.ListCredentials(ctx, agentID)
	if err != nil {
		return err
	}
	for _, c := range creds {
		if c.Label != agentFixtureCredentialLabel {
			return fmt.Errorf("holds credential %d, labelled %q, which agent fixture did not mint", c.ID, c.Label)
		}
	}
	return nil
}

// agentFixturePlan is everything agent fixture has decided before it writes.
type agentFixturePlan struct {
	cmd, name string
	// existing is the agent --replace rewrites, or nil to create one.
	existing *schema.PrincipalAdminV1
	// sponsorID is the sponsor to set: on create always; on replace when
	// --sponsor named one or the agent's sponsor may no longer sponsor it
	// (0 keeps the agent's sponsor).
	sponsorID  int64
	channelIDs []int64
	req        schema.PutAgentManifestRequestV1
}

// agentFixtureWrite makes (or, with an existing agent, rewrites) the agent,
// seats it in its channels, writes its manifest, revokes its earlier
// credentials and mints one, in that order, so no credential exists unless
// everything else does. A failure after the agent exists revokes its
// credentials, so nothing is left that anyone could use; on --replace those
// are fixture credentials only, since agentFixtureReplaceable refused any
// agent holding another. The token is in
// nothing it returns but the token itself: no error wraps it.
func agentFixtureWrite(ctx context.Context, st *store.Store, pl agentFixturePlan) (int64, string, error) {
	const actor = "system"
	var agentID int64
	if pl.existing == nil {
		agent, err := st.CreateAgentSponsoredAs(ctx, actor, pl.name, pl.sponsorID)
		switch {
		case errors.Is(err, store.ErrSponsorNotEligible):
			return 0, "", fmt.Errorf("%s: the sponsor must be an enabled operator or owner; nothing changed", pl.cmd)
		case errors.Is(err, store.ErrDuplicate):
			return 0, "", fmt.Errorf("%s: a principal named %q, or a name that looks the same, already exists; nothing changed", pl.cmd, pl.name)
		case errors.Is(err, store.ErrNameInvalid):
			return 0, "", fmt.Errorf("%s: the name has no character a reader can see; nothing changed", pl.cmd)
		case errors.Is(err, store.ErrServerNameReserved):
			return 0, "", serverNameRefusal(pl.cmd, pl.name)
		case errors.Is(err, store.ErrNameReserved):
			return 0, "", fmt.Errorf("%s: names beginning with %s are reserved for hidden accounts; nothing changed", pl.cmd, schema.HiddenPrincipalNamePrefix)
		case err != nil:
			return 0, "", fmt.Errorf("%s: %w", pl.cmd, err)
		}
		agentID = agent.ID
	} else {
		agentID = pl.existing.ID
		if pl.sponsorID != 0 {
			if _, err := st.SetAgentSponsor(ctx, actor, 0, agentID, pl.sponsorID); err != nil {
				if errors.Is(err, store.ErrSponsorNotEligible) {
					return 0, "", fmt.Errorf("%s: the sponsor must be an enabled operator or owner; nothing changed", pl.cmd)
				}
				return 0, "", fmt.Errorf("%s: set the sponsor: %w", pl.cmd, err)
			}
		}
	}
	fail := func(step string, err error) (int64, string, error) {
		if _, rerr := st.RevokeAllCredentials(ctx, actor, agentID); rerr != nil {
			return 0, "", fmt.Errorf("%s: %s: %w; the agent %q (principal %d) could not have its credentials revoked (%w): disable it (conch admin principal disable %d)",
				pl.cmd, step, err, pl.name, agentID, rerr, agentID)
		}
		return 0, "", fmt.Errorf("%s: %s: %w; the agent %q (principal %d) holds no credential: run the command again with --replace", pl.cmd, step, err, pl.name, agentID)
	}
	no := false
	for _, id := range pl.channelIDs {
		if _, err := st.PutChannelMember(ctx, actor, id, agentID, 0, &no); err != nil {
			return fail(fmt.Sprintf("seat the agent in channel %d", id), err)
		}
	}
	if _, _, err := st.PutAgentManifest(ctx, actor, agentID, pl.req); err != nil {
		return fail("write the manifest", err)
	}
	if pl.existing != nil {
		if _, err := st.RevokeAllCredentials(ctx, actor, agentID); err != nil {
			return fail("revoke the earlier credentials", err)
		}
	}
	_, token, err := st.CreateRenewableCredential(ctx, actor, agentID, agentFixtureCredentialLabel, agentFixtureCredentialLifetime)
	if err != nil {
		return fail("issue the credential", err)
	}
	return agentID, token, nil
}
