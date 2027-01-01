package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// maxManifestInput caps what `manifest put` reads, as the server caps a
// request body, so a pipe that never ends cannot fill memory.
const maxManifestInput = 1 << 20

// adminOpts holds the flags of every admin command. A command binds only its
// own.
type adminOpts struct {
	server    string
	asJSON    bool
	previewAs string
	// whyChannel is the --channel of `why` (issue #3251), in admin_why.go.
	whyChannel string
	kind       string
	label      string
	expiresAt  string
	// renewDays, when given, issues a renewable credential (issue #439).
	renewDays *int64
	file      string
	// noDecide adds a member without the right to decide approvals; off
	// revokes a membership right (issue #450).
	noDecide bool
	off      bool
	// confirm confirms the caller's own join of a private channel by
	// operator standing on a Private-profile server (`member add
	// --confirm`, issue #3160).
	confirm bool
	name    string
	owner   bool
	noOwner bool
	// invite holds the flags of `invite` and of the principal commands that
	// administer invites (issue #438).
	invite inviteOpts
	// markdown and limit are the flags of `reports` (issue #446).
	markdown bool
	limit    int
	// principal holds the flags of `principal list` and `principal hide`
	// (issue #445).
	principal principalOpts
	// rooms holds the flags of `temporary-rooms settings` (issue #3233), in
	// admin_temporary_rooms.go.
	rooms roomOpts
	// join holds the flags of `join` and `guest` (issue #715), in
	// admin_guest.go.
	join joinOpts
	// permissions holds the flags of `permissions set` (issue #1022).
	permissions permissionsOpts
	// dryRun sends a permission write as a dry run (Permissions V2 B7a,
	// issue #3250): `permissions set|preset|profile|limits` and the brakes.
	dryRun bool
	// community holds the flags of `channel settings` (issue #994), in
	// admin_community.go.
	community communityOpts
	// aiAdmin holds the flags of `ai-admin create` (issue #1332), in
	// admin_ai_admin.go.
	aiAdmin aiAdminOpts
	// permissionAudit holds the flags of `audit permissions` (issue
	// #3253), in audit.go.
	permissionAudit permissionAuditOpts
	reactionYes     bool
	moderationYes   bool
	// agentVoiceYes gives an agent voice without asking (`manifest put
	// --yes`, issue #3241), in admin_agent_voice.go.
	agentVoiceYes bool
}

// principalOpts holds the flags of the principal list, hide and sign-in-link
// commands.
type principalOpts struct {
	state    string
	prefix   string
	inviteID int64
	yes      bool
	// expires is when a sign-in link stops working (issue #493); empty is
	// the server's default.
	expires string
	// purpose is what a link is for: sign_in (the default), reset or
	// enrollment (issue #715).
	purpose string
}

// adminRun is what a command's run function gets once its arguments are
// checked and the client is built.
type adminRun struct {
	client *Client
	opts   *adminOpts
	// pos are the positional arguments; id is the one named by idAt, parsed.
	pos    []string
	id     int64
	given  map[string]bool
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
	// prompt asks the person a question; it shares stdin with the
	// re-authentication prompt.
	prompt *prompter
}

// adminCommand is one `conch admin <group> <verb>`.
type adminCommand struct {
	group, verb string
	// args names the positional arguments, in order.
	args []string
	// idAt is the 1-based position of the argument that must be a positive
	// integer id, or 0 for none.
	idAt int
	// optionalArgs is how many trailing positional arguments may be omitted.
	optionalArgs int
	// flags is the command's own flags as the usage line shows them.
	flags string
	// required lists the flags that must be given.
	required []string
	bind     func(fs *flag.FlagSet, o *adminOpts)
	run      func(ctx context.Context, r *adminRun) error
	// help, when set, is what --help prints after the usage line, on
	// standard output, in place of the usage error.
	help string
}

// adminCommands is the whole of `conch admin`, in the order the usage line
// lists the groups.
var adminCommands = []adminCommand{
	{group: "preview", args: []string{"member"}, run: adminPreview},
	// Who can, and why (issue #3251), in admin_why.go.
	{group: "why", args: []string{"member|agent", "action"}, flags: "[--channel <c>] ", bind: bindWhyChannel, run: adminWhy},
	{group: "channel", verb: "create", args: []string{"name"}, run: adminChannelCreate},
	// The community model (ADR-013, issue #994), in admin_community.go.
	{group: "channel", verb: "settings", args: []string{"channel"}, flags: "[--public|--private] [--default on|off] [--archive|--restore] [--lobby on|off] [--room-name <pattern>] [--room-capacity <n>] [--room-access member_visible|invite_only] [--no-room-template] ",
		bind: bindChannelSettings, run: adminChannelSettings},
	// The temporary-room settings (issue #3233), in admin_temporary_rooms.go.
	{group: "temporary-rooms", verb: "settings", flags: "[--enable|--disable] [--grace <seconds>] ",
		bind: bindTemporaryRoomSettings, run: adminTemporaryRoomSettings},
	{group: "principal", verb: "create", args: []string{"name"}, flags: "--kind human|agent ", required: []string{"kind"},
		bind: func(fs *flag.FlagSet, o *adminOpts) { fs.StringVar(&o.kind, "kind", "", "human or agent") },
		run:  adminPrincipalCreate},
	{group: "principal", verb: "disable", args: []string{"id"}, idAt: 1, run: adminPrincipalDisable},
	{group: "principal", verb: "enable", args: []string{"id"}, idAt: 1, run: adminPrincipalEnable},
	{group: "principal", verb: "rename", args: []string{"id", "name"}, idAt: 1, run: adminPrincipalRename},
	{group: "principal", verb: "avatar-remove", args: []string{"id"}, idAt: 1, flags: "[--yes] ",
		bind: func(fs *flag.FlagSet, o *adminOpts) {
			fs.BoolVar(&o.moderationYes, "yes", false, "remove without asking")
		}, run: adminPrincipalAvatarRemove},
	{group: "principal", verb: "role", args: []string{"id", "operator|member"}, idAt: 1, flags: "[--owner|--no-owner] ",
		bind: func(fs *flag.FlagSet, o *adminOpts) {
			fs.BoolVar(&o.owner, "owner", false, "grant the owner mark")
			fs.BoolVar(&o.noOwner, "no-owner", false, "remove the owner mark")
		},
		run: adminPrincipalRole},
	// The principal list and hiding accounts (issue #445).
	{group: "principal", verb: "list", flags: "[--state active|disabled|hidden] [--prefix <name-prefix>] [--invite <id>] [--kind human|agent] ",
		bind: bindPrincipalList, run: adminPrincipalList},
	{group: "principal", verb: "hide", args: []string{"id"}, idAt: 1, optionalArgs: 1,
		flags: "[--prefix <name-prefix> | --invite <id>] [--kind human|agent] [--yes] ",
		bind:  bindPrincipalHide, run: adminPrincipalHide},
	{group: "credential", verb: "issue", args: []string{"principal-id"}, idAt: 1, flags: "--label <label> [--expires-at <RFC3339> | --renew-days <N>] ", required: []string{"label"},
		bind: func(fs *flag.FlagSet, o *adminOpts) {
			fs.StringVar(&o.label, "label", "", "what the credential is for")
			fs.StringVar(&o.expiresAt, "expires-at", "", "RFC 3339 time after which the credential stops working")
			fs.Func("renew-days", "a credential that lasts N days and renews by being used; one unused for N days expires", func(v string) error {
				n, err := strconv.ParseInt(v, 10, 64)
				if err != nil {
					return errors.New("must be a whole number of days")
				}
				o.renewDays = &n
				return nil
			})
		},
		run: adminCredentialIssue},
	{group: "credential", verb: "list", args: []string{"principal-id"}, idAt: 1, run: adminCredentialList},
	{group: "credential", verb: "revoke", args: []string{"credential-id"}, idAt: 1, run: adminCredentialRevoke},
	{group: "member", verb: "add", args: []string{"channel", "principal-id"}, idAt: 2, optionalArgs: 1, flags: "[--name <name>] [--no-decide] [--confirm] ",
		bind: func(fs *flag.FlagSet, o *adminOpts) {
			fs.StringVar(&o.name, "name", "", "add the person with this exact name instead of a principal id")
			fs.BoolVar(&o.noDecide, "no-decide", false, "with an id, add the member without the right to decide the channel's approvals")
			fs.BoolVar(&o.confirm, "confirm", false, "confirm adding yourself to a private channel by operator standing on a server with the Private member profile; its managers are told")
		},
		run: adminMemberAdd},
	{group: "member", verb: "manage", args: []string{"channel", "principal-id"}, idAt: 2, flags: "[--off] ",
		bind: func(fs *flag.FlagSet, o *adminOpts) {
			fs.BoolVar(&o.off, "off", false, "take channel management away instead of granting it")
		},
		run: adminMemberManage},
	{group: "member", verb: "decide", args: []string{"channel", "principal-id"}, idAt: 2, flags: "[--off] ",
		bind: func(fs *flag.FlagSet, o *adminOpts) {
			fs.BoolVar(&o.off, "off", false, "take the right away instead of granting it")
		},
		run: adminMemberDecide},
	{group: "member", verb: "remove", args: []string{"channel", "principal-id"}, idAt: 2, flags: "[--yes] ",
		bind: func(fs *flag.FlagSet, o *adminOpts) {
			fs.BoolVar(&o.moderationYes, "yes", false, "remove without asking")
		}, run: adminMemberRemove},
	{group: "ban", verb: "list", args: []string{"channel"}, run: adminBanList},
	{group: "ban", verb: "add", args: []string{"channel", "principal-id"}, idAt: 2, flags: "[--yes] ",
		bind: func(fs *flag.FlagSet, o *adminOpts) {
			fs.BoolVar(&o.moderationYes, "yes", false, "ban without asking")
		}, run: adminBanAdd},
	{group: "ban", verb: "remove", args: []string{"channel", "principal-id"}, idAt: 2, flags: "[--yes] ",
		bind: func(fs *flag.FlagSet, o *adminOpts) {
			fs.BoolVar(&o.moderationYes, "yes", false, "unban without asking")
		}, run: adminBanRemove},
	{group: "message", verb: "remove", args: []string{"channel", "message-id"}, idAt: 2, flags: "[--yes] ",
		bind: func(fs *flag.FlagSet, o *adminOpts) {
			fs.BoolVar(&o.moderationYes, "yes", false, "remove without asking")
		}, run: adminMessageRemove},
	{group: "manifest", verb: "put", args: []string{"principal-id"}, idAt: 1, flags: "[--file <path>] [--yes] ",
		bind: func(fs *flag.FlagSet, o *adminOpts) {
			fs.StringVar(&o.file, "file", "", "read the manifest from this file instead of standard input")
			fs.BoolVar(&o.agentVoiceYes, "yes", false, "give the agent voice without asking")
		},
		run: adminManifestPut},
	{group: "manifest", verb: "get", args: []string{"principal-id"}, idAt: 1, run: adminManifestGet},
	// Agents and their sponsors (issue #3148), in admin_agents.go.
	{group: "agents", verb: "list", run: adminAgentsList},
	{group: "agents", verb: "sponsor", args: []string{"agent", "person"}, run: adminAgentsSponsor},
	// Agent scope re-approval (issue #3151), in admin_agents.go.
	{group: "agents", verb: "requests", run: adminAgentsRequests},
	{group: "agents", verb: "apply", args: []string{"request-id"}, idAt: 1, run: adminAgentsApply},
	{group: "agents", verb: "settings", run: adminAgentsSettings},
	{group: "agents", verb: "scope-channel", args: []string{"channel-id|none"}, run: adminAgentsScopeChannel},
	// AI administrators (issue #1332), in admin_ai_admin.go.
	{group: "ai-admin", verb: "create", args: []string{"name"},
		flags: "[--channel <name>] [--grant <perm,...>] [--require-approval <action,...>] [--ttl <duration>] [--run-window <duration>] [--quorum <n>] [--max-pending <n>] [--credential-days <n>] [--client json|claude-code] [--entry-name <entry>] ",
		bind:  bindAIAdminCreate, run: adminAIAdminCreate},
	{group: "ai-admin", verb: "list", run: adminAIAdminList},
	{group: "ai-admin", verb: "show", args: []string{"id"}, idAt: 1, run: adminAIAdminShow},
	{group: "ai-admin", verb: "revoke", args: []string{"id"}, idAt: 1, run: adminAIAdminRevoke},
	// Invites and their administration (issue #438), in admin_invite.go.
	{group: "invite", verb: "create", flags: "[--expires <duration|RFC3339> | --never-expires] [--uses <n>] [--credential-days <n>] [--landing-channel <name>...] ",
		bind: bindInviteCreate, run: adminInviteCreate},
	{group: "invite", verb: "list", flags: "[--state open|used|expired|closed] [--created-by <id>] ",
		bind: bindInviteList, run: adminInviteList},
	{group: "invite", verb: "close", args: []string{"id"}, idAt: 1, run: adminInviteClose},
	{group: "invite", verb: "joiners", args: []string{"id"}, idAt: 1, run: adminInviteJoiners},
	{group: "invite", verb: "disable-joiners", args: []string{"id"}, idAt: 1, flags: "[--yes] ",
		bind: bindYes, run: adminInviteDisableJoiners},
	{group: "invite", verb: "pause", run: adminInvitePause},
	{group: "invite", verb: "resume", run: adminInviteResume},
	{group: "invite", verb: "status", run: adminInviteStatus},
	// What a principal issued to others (issue #1463).
	{group: "principal", verb: "revoke-issued", args: []string{"id"}, idAt: 1, flags: "[--yes] ",
		bind: bindIssuedYes, run: adminPrincipalRevokeIssued},
	{group: "principal", verb: "invite-permission", args: []string{"id", "on|off"}, idAt: 1, flags: "[--dry-run] ",
		bind: bindDryRun, run: adminPrincipalInvitePermission},
	{group: "principal", verb: "disable-invitees", args: []string{"id"}, idAt: 1, flags: "[--all] [--yes] ",
		bind: bindDisableInvitees, run: adminPrincipalDisableInvitees},
	// A one-time link back into a member's account (issue #493), in
	// admin_invite.go.
	{group: "principal", verb: "sign-in-link", args: []string{"id"}, idAt: 1, flags: "[--purpose sign_in|reset|enrollment] [--expires <duration|RFC3339>] ",
		bind: bindSignInLink, run: adminPrincipalSignInLink},
	{group: "principal", verb: "voice", args: []string{"id", "on|off"}, idAt: 1, flags: "[--dry-run] ",
		bind: bindDryRun, run: adminPrincipalVoice},
	// Closing one that leaked, by the link's id (the id `principal
	// sign-in-link` prints), without disabling its person.
	{group: "sign-in-link", verb: "close", args: []string{"id"}, idAt: 1, run: adminSignInLinkClose},
	// The joining policy and guest visits (issue #715), in admin_guest.go.
	{group: "join", verb: "status", run: adminJoinStatus},
	{group: "join", verb: "set", flags: "[--open-signup on|off] [--link-expiry <duration|0>] [--open-joining off|account] [--guests off] [--paused on|off] [--voice on] [--max-guests <n>] [--max-guests-per-address <n>] [--guest-idle <duration>] [--guest-lifetime <duration>] [--open-channel <name>... | --no-open-channels] ",
		bind: bindJoinSet, run: adminJoinSet},
	{group: "guest", verb: "list", flags: "[--state active|ended|converted] [--origin address|invite] ", bind: bindGuestList, run: adminGuestList},
	{group: "guest", verb: "end", args: []string{"id"}, idAt: 1, run: adminGuestEnd},
	{group: "guest", verb: "end-all", flags: "[--origin address|invite] [--invite <id>] [--dry-run | --yes] ", bind: bindGuestEndAll, run: adminGuestEndAll},
	{group: "guest", verb: "permit", args: []string{"id"}, idAt: 1, flags: "[--expires <duration|RFC3339>] ", bind: bindGuestPermit, run: adminGuestPermit},
	// The permissions document (ADR-014, issue #1022), in admin_permissions.go.
	{group: "permissions", verb: "show", run: adminPermissionsShow},
	{group: "permissions", verb: "set", args: []string{"permission"}, flags: "[--members on|off] [--operators on|off] [--dry-run] ",
		bind: bindPermissionsSet, run: adminPermissionsSet},
	{group: "permissions", verb: "preset", args: []string{"personal|group"}, flags: "[--yes] [--dry-run] ",
		bind: bindYesDryRun, run: adminPermissionsPreset},
	// Member profiles (Permissions V2 B6, issue #3159).
	{group: "permissions", verb: "profile", args: []string{"private|community|workplace"}, flags: "[--yes] [--dry-run] ",
		bind: bindYesDryRun, run: adminPermissionsProfile},
	// The limits block (Permissions V2 B6, issue #3156).
	{group: "permissions", verb: "limits", args: []string{"set|clear", "limit", "n"}, optionalArgs: 1, flags: "[--dry-run] ",
		bind: bindDryRun, run: adminPermissionsLimits},
	// The owner's one-time setup choice (Permissions V2 B1b, issue #2675).
	{group: "permissions", verb: "setup", args: []string{"open|restricted"}, flags: "[--yes] ",
		bind: bindYes, run: adminPermissionsSetup, help: permissionsSetupHelp()},
	{group: "directory", verb: "members", flags: "[--preview-as <member>] ", bind: bindPreviewAs, run: adminDirectoryMembers},
	{group: "reaction", verb: "remove", args: []string{"channel", "message-id", "principal-id", "emoji"}, idAt: 3, optionalArgs: 1, flags: "[--yes] ",
		bind: func(fs *flag.FlagSet, o *adminOpts) {
			fs.BoolVar(&o.reactionYes, "yes", false, "remove without asking")
		}, run: adminReactionRemove},
	// Webhook hooks (issue #1228), in admin_hook.go.
	{group: "hook", verb: "list", run: adminHookList},
	{group: "hook", verb: "revoke", args: []string{"hook-id"}, idAt: 1, run: adminHookRevoke},
	// The permission audit view (Permissions V2 B7a-4, issue #3253), in
	// audit.go.
	{group: "audit", verb: "permissions", flags: "[--category <category>] [--before <id>] [--limit <n>] ",
		bind: bindPermissionAudit, run: adminAuditPermissions},
	// Problem reports (issue #446), in admin_report.go.
	{group: "reports", verb: "list", flags: "[--limit <n>] ", bind: bindReportsList, run: adminReportsList},
	{group: "reports", verb: "show", args: []string{"id"}, idAt: 1, flags: "[--markdown] ", bind: bindReportsShow, run: adminReportsShow},
	{group: "reports", verb: "file", args: []string{"id", "issue-url"}, idAt: 1, run: adminReportsFile},
}

const adminGroups = "channel|temporary-rooms|principal|credential|member|ban|message|manifest|invite|join|guest|reports|sign-in-link|permissions|audit|directory|agents|ai-admin|reaction"

func (c adminCommand) name() string { return strings.TrimSpace(c.group + " " + c.verb) }

// usage is the one line shown for a malformed command.
func (c adminCommand) usage() string {
	line := "conch admin " + c.name() + " [--server <url>] [--json] " + c.flags
	args := ""
	for i, a := range c.args {
		arg := "<" + a + ">"
		if i >= len(c.args)-c.optionalArgs {
			arg = "[" + arg + "]"
		}
		args += arg + " "
	}
	return strings.TrimSpace(line + args)
}

func runAdmin(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("cli: admin: usage: conch admin <%s> <subcommand>", adminGroups)
	}
	group := args[0]
	if group == "preview" || group == "why" {
		for _, c := range adminCommands {
			if c.group == group && c.verb == "" {
				return runAdminCommand(ctx, c, args[1:], stdin, stdout, stderr)
			}
		}
	}
	var verbs []string
	for _, c := range adminCommands {
		if c.group == group {
			verbs = append(verbs, c.verb)
		}
	}
	if len(verbs) == 0 {
		return fmt.Errorf("cli: admin: unknown subcommand %q (usage: conch admin <%s> ...)", group, adminGroups)
	}
	if len(args) == 1 {
		return fmt.Errorf("cli: admin %s: usage: conch admin %s <%s>", group, group, strings.Join(verbs, "|"))
	}
	for _, c := range adminCommands {
		if c.group == group && c.verb == args[1] {
			return runAdminCommand(ctx, c, args[2:], stdin, stdout, stderr)
		}
	}
	return fmt.Errorf("cli: admin %s: unknown subcommand %q (usage: conch admin %s <%s> ...)", group, args[1], group, strings.Join(verbs, "|"))
}

func runAdminCommand(ctx context.Context, c adminCommand, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	name := c.name()
	usageErr := func(format string, a ...any) error {
		return fmt.Errorf("cli: admin %s: %s (usage: %s)", name, fmt.Sprintf(format, a...), c.usage())
	}
	o := &adminOpts{}
	fs := newFlagSet("admin "+name, io.Discard)
	fs.StringVar(&o.server, "server", serverEnvOr(), "conchd HTTP URL")
	fs.BoolVar(&o.asJSON, "json", false, "print the server's response document")
	if c.bind != nil {
		c.bind(fs, o)
	}
	// Flags may follow the positionals, as they may for `nets`.
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) && c.help != "" {
				_, werr := fmt.Fprintf(stdout, "usage: %s\n\n%s", c.usage(), c.help)
				return werr
			}
			return usageErr("%v", err)
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
	given := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	for _, name := range c.required {
		if !given[name] {
			return usageErr("--%s is required", name)
		}
	}
	minArgs := len(c.args) - c.optionalArgs
	if len(pos) < minArgs || len(pos) > len(c.args) {
		return usageErr("expected <%s>", strings.Join(c.args, "> <"))
	}
	r := &adminRun{opts: o, pos: pos, given: given, stdin: stdin, stdout: stdout, stderr: stderr}
	if c.idAt > 0 && len(pos) >= c.idAt {
		id, err := strconv.ParseInt(pos[c.idAt-1], 10, 64)
		if err != nil || id <= 0 {
			return usageErr("%s must be a positive integer", c.args[c.idAt-1])
		}
		r.id = id
	}
	client, _, err := NewAuthClient(o.server)
	if err != nil {
		return err
	}
	// An operator signed in with a password holds a session, and the
	// sensitive commands need a recent proof on it (design §5.3): the server
	// says reauth_required, the person proves it, and the request is sent
	// again. A script credential is never asked.
	// One prompter serves the proof and any confirmation, so a piped stdin
	// is read through one buffer.
	r.prompt = newPrompter(ctx, stdin, stderr)
	askToReauth(client, r.prompt, stderr)
	r.client = client
	return c.run(ctx, r)
}

// printJSON writes v as the --json output: one document and a newline.
func (r *adminRun) printJSON(v any) error {
	return json.NewEncoder(r.stdout).Encode(v)
}

func adminChannelCreate(ctx context.Context, r *adminRun) error {
	ch, err := r.client.CreateChannel(ctx, r.pos[0])
	if err != nil {
		return err
	}
	if r.opts.asJSON {
		return r.printJSON(schema.CreateChannelResponse{Channel: ch})
	}
	_, err = fmt.Fprintf(r.stdout, "created channel %s (id %d)\n", safeLine(ch.Name), ch.ID)
	return err
}

func adminPrincipalCreate(ctx context.Context, r *adminRun) error {
	req := schema.CreatePrincipalRequest{Kind: schema.PrincipalKind(r.opts.kind), Name: r.pos[0]}
	// The same check the server makes, so a typo in --kind costs no request.
	if err := req.Validate(); err != nil {
		return fmt.Errorf("cli: admin principal create: %w", err)
	}
	p, err := r.client.CreatePrincipal(ctx, req.Kind, req.Name)
	if err != nil {
		return err
	}
	if r.opts.asJSON {
		return r.printJSON(schema.CreatePrincipalResponse{Principal: p})
	}
	_, err = fmt.Fprintf(r.stdout, "created %s %s (id %d)\n", safeLine(string(p.Kind)), safeLine(p.Name), p.ID)
	return err
}

// adminPrincipalRename renames any principal (issue #441). The name is checked
// as the server checks it first, so a name it would refuse costs no request.
func adminPrincipalRename(ctx context.Context, r *adminRun) error {
	req := schema.RenamePrincipalRequestV1{Name: r.pos[1]}
	if err := req.Validate(); err != nil {
		return fmt.Errorf("cli: admin principal rename: %w", err)
	}
	p, err := r.client.RenamePrincipal(ctx, r.id, req.Name)
	if err != nil {
		return err
	}
	if r.opts.asJSON {
		return r.printJSON(schema.RenamePrincipalResponseV1{Principal: p})
	}
	return r.say("renamed principal %d to %s\n", p.ID, safeLine(p.Name))
}

func adminPrincipalRole(ctx context.Context, r *adminRun) error {
	req := schema.RoleChangeRequestV1{Role: schema.PrincipalRole(r.pos[1])}
	if r.opts.owner && r.opts.noOwner {
		return errors.New("cli: admin principal role: give --owner or --no-owner, not both")
	}
	if r.opts.owner {
		req.Owner = &r.opts.owner
	} else if r.opts.noOwner {
		owner := false
		req.Owner = &owner
	}
	if err := req.Validate(); err != nil {
		return fmt.Errorf("cli: admin principal role: %w", err)
	}
	resp, err := r.client.ChangePrincipalRole(ctx, r.id, req)
	if err != nil {
		return err
	}
	if r.opts.asJSON {
		return r.printJSON(resp)
	}
	channels := make([]string, len(resp.Manages))
	for i, id := range resp.Manages {
		channels[i] = strconv.FormatInt(id, 10)
	}
	if err := r.say("principal %d role %s owner %t manages %s invites closed %d credentials revoked %d hooks revoked %d live credentials %d hooks bound %d\n",
		resp.Principal.ID, safeLine(string(resp.Principal.Role)), resp.Principal.Owner, dashIfEmpty(strings.Join(channels, ",")),
		resp.InvitesClosed, resp.CredentialsRevoked, resp.HooksRevoked, resp.LiveCredentials, resp.HooksBound); err != nil {
		return err
	}
	return r.sayIssued(resp.Principal.ID, resp.IssuedToOthers)
}

// sayIssued prints one line per live credential or hook principal id issued
// to someone else, which a demotion or a disable leaves live, and how to end
// them. Nothing is printed when there are none.
func (r *adminRun) sayIssued(id int64, items []schema.IssuedByOperatorV1) error {
	if len(items) == 0 {
		return nil
	}
	if err := r.say("%d issued to others and still live:\n", len(items)); err != nil {
		return err
	}
	for _, it := range items {
		if err := r.say("  %s %d held by principal %d issued %s\n", safeLine(string(it.Kind)), it.ID, it.PrincipalID, formatTimestamp(it.IssuedAt)); err != nil {
			return err
		}
	}
	return r.say("the owner may end them with: conch admin principal revoke-issued %d\n", id)
}

func bindIssuedYes(fs *flag.FlagSet, o *adminOpts) {
	fs.BoolVar(&o.invite.yes, "yes", false, "do it; without it, only say what it would do")
}

// issuedRefusals are revoke-issued's own words. Only the owner may do it.
var issuedRefusals = refusalLines{
	"forbidden": "only an owner may revoke what someone issued to others",
}

// adminPrincipalRevokeIssued revokes every live credential and hook the
// principal issued to others, or stands behind through a credential they
// made, and closes the open sign-in links and invites behind which they stand;
// the answer has no count of those. Without --yes it changes nothing.
func adminPrincipalRevokeIssued(ctx context.Context, r *adminRun) error {
	if !r.opts.invite.yes {
		return r.say("would revoke every live credential and hook principal %d issued to others. "+
			"This also ends what other people made while using a credential principal %d gave them, including credentials and hooks of agents, and closes the sign-in links from any of these that nobody has used yet. "+
			"Every open invite principal %d made, or somebody made with such a credential, closes too; whoever already joined stays. Sign-ins of their own stay. Run again with --yes to do it\n", r.id, r.id, r.id)
	}
	resp, err := r.client.RevokeIssued(ctx, r.id)
	if err != nil {
		return refused(err, issuedRefusals)
	}
	if r.opts.asJSON {
		return r.printJSON(resp)
	}
	return r.say("revoked %d credential(s) and %d hook(s)\n", resp.CredentialsRevoked, resp.HooksRevoked)
}

func bindPrincipalList(fs *flag.FlagSet, o *adminOpts) {
	fs.StringVar(&o.principal.state, "state", "", "only principals in this state: active, disabled or hidden (default: active and disabled)")
	fs.StringVar(&o.principal.prefix, "prefix", "", "only principals whose name begins with this, exactly as typed")
	fs.Int64Var(&o.principal.inviteID, "invite", 0, "only principals who joined through this invite")
	fs.StringVar(&o.kind, "kind", "", "only humans or only agents")
}

func bindPrincipalHide(fs *flag.FlagSet, o *adminOpts) {
	fs.StringVar(&o.principal.prefix, "prefix", "", "hide every principal whose name begins with this, exactly as typed")
	fs.Int64Var(&o.principal.inviteID, "invite", 0, "hide everyone who joined through this invite")
	fs.StringVar(&o.kind, "kind", "", "only humans or only agents")
	fs.BoolVar(&o.principal.yes, "yes", false, "do it; without it, only say whom it would hide")
}

// principalState is where a listed principal is: hidden, disabled or active.
func principalState(p schema.PrincipalAdminV1) schema.PrincipalState {
	switch {
	case p.HiddenAt != nil:
		return schema.PrincipalStateHidden
	case p.DisabledAt != nil:
		return schema.PrincipalStateDisabled
	default:
		return schema.PrincipalStateActive
	}
}

// adminPrincipalList prints
// `<id> <kind> <role>[ owner] <active|disabled|hidden> creds <n> invite <id|-> voice <on|off|-> may-invite <on|off|-> <name>`
// per principal, newest first, following the server's pages to the end. The
// name is last because it may contain spaces.
func adminPrincipalList(ctx context.Context, r *adminRun) error {
	o := r.opts.principal
	if o.state != "" && !schema.PrincipalState(o.state).Valid() {
		return errors.New("cli: admin principal list: --state must be active, disabled or hidden")
	}
	if r.opts.kind != "" && r.opts.kind != string(schema.PrincipalHuman) && r.opts.kind != string(schema.PrincipalAgent) {
		return errors.New(`cli: admin principal list: --kind must be "human" or "agent"`)
	}
	if o.inviteID < 0 {
		return errors.New("cli: admin principal list: --invite must be a positive integer")
	}
	filter := PrincipalListFilter{State: o.state, NamePrefix: o.prefix, Kind: r.opts.kind, InviteID: o.inviteID, Limit: schema.MaxListPrincipalsLimit}
	all := []schema.PrincipalAdminV1{}
	for n := 0; ; n++ {
		if n == maxListPages {
			return errors.New("cli: admin principal list: the server's pages do not end")
		}
		page, err := r.client.ListPrincipals(ctx, filter)
		if err != nil {
			return err
		}
		all = append(all, page.Principals...)
		if page.NextBefore == 0 {
			break
		}
		// Pages go down by id; one that does not would never end.
		if filter.Before != 0 && page.NextBefore >= filter.Before {
			return errors.New("cli: admin principal list: the server's pages do not move forward")
		}
		filter.Before = page.NextBefore
	}
	if r.opts.asJSON {
		return r.printJSON(schema.ListPrincipalsResponseV1{Principals: all})
	}
	for _, p := range all {
		invite := "-"
		if p.InviteID != nil {
			invite = strconv.FormatInt(*p.InviteID, 10)
		}
		owner := ""
		if p.Owner {
			owner = " owner"
		}
		if _, err := fmt.Fprintf(r.stdout, "%d %s %s%s %s creds %d invite %s voice %s may-invite %s %s\n", p.ID, safeLine(string(p.Kind)), safeLine(string(p.Role)), owner,
			principalState(p), p.LiveCredentials, invite, optionalOnOff(p.VoiceAllowed), optionalOnOff(p.MayInvite), safeLine(p.Name)); err != nil {
			return err
		}
	}
	return nil
}

// adminPrincipalHide hides one principal by id, or every principal --prefix
// or --invite selects. A selection without --yes is a dry run: it prints whom
// it would hide and changes nothing.
func adminPrincipalHide(ctx context.Context, r *adminRun) error {
	o := r.opts.principal
	if r.id > 0 {
		if o.prefix != "" || o.inviteID != 0 || r.opts.kind != "" || o.yes {
			return errors.New("cli: admin principal hide: give an id, or --prefix or --invite, not both")
		}
		resp, err := r.client.HidePrincipal(ctx, r.id)
		if err != nil {
			return err
		}
		if r.opts.asJSON {
			return r.printJSON(resp)
		}
		return r.say("hid principal %d; it is now called %s\n", resp.Principal.ID, safeLine(resp.Principal.Name))
	}
	dryRun := !o.yes
	req := schema.HidePrincipalsRequestV1{InviteID: o.inviteID, NamePrefix: o.prefix, Kind: schema.PrincipalKind(r.opts.kind), DryRun: &dryRun}
	// The check the server makes, so a short prefix costs no request.
	if err := req.Validate(); err != nil {
		return fmt.Errorf("cli: admin principal hide: give an id, or --prefix or --invite: %w", err)
	}
	resp, err := r.client.HidePrincipals(ctx, req)
	if err != nil {
		return err
	}
	if r.opts.asJSON {
		if resp.Principals == nil {
			resp.Principals = []schema.HiddenPrincipalV1{}
		}
		return r.printJSON(resp)
	}
	for _, p := range resp.Principals {
		if _, err := fmt.Fprintf(r.stdout, "%d %s\n", p.ID, safeLine(p.Name)); err != nil {
			return err
		}
	}
	more := ""
	if resp.Remaining > 0 {
		more = fmt.Sprintf("; %d more match past the limit of %d a call", resp.Remaining, schema.MaxHidePrincipals)
	}
	if resp.DryRun {
		return r.say("would hide %d principal(s)%s; run again with --yes to do it\n", resp.Count, more)
	}
	if resp.Remaining > 0 {
		more += ", so run it again"
	}
	return r.say("hid %d principal(s)%s\n", resp.Count, more)
}

// The commands that answer 204 have no response document, so --json prints
// nothing for them and the exit status is the result. Disable answers 200
// with a body from a current server (issue #1463) and 204 from an older one.

func adminPrincipalDisable(ctx context.Context, r *adminRun) error {
	resp, err := r.client.DisablePrincipal(ctx, r.id)
	if err != nil {
		return err
	}
	if r.opts.asJSON {
		return r.printJSON(resp)
	}
	if err := r.say("disabled principal %d\n", r.id); err != nil {
		return err
	}
	return r.sayIssued(r.id, resp.IssuedToOthers)
}

func adminPrincipalEnable(ctx context.Context, r *adminRun) error {
	if err := r.client.EnablePrincipal(ctx, r.id); err != nil {
		return err
	}
	return r.say("enabled principal %d\n", r.id)
}

func adminCredentialRevoke(ctx context.Context, r *adminRun) error {
	if err := r.client.RevokeCredential(ctx, r.id); err != nil {
		return err
	}
	return r.say("revoked credential %d\n", r.id)
}

// operatorJoinRefusal is the line for a server that asks for the operator-join
// confirmation (issue #3160). Only that refusal is put in this file's words;
// every other one of member add prints as it always has.
var operatorJoinRefusal = refusalLines{
	schema.ErrorCodeOperatorJoinNeedsConfirmation: "this server uses the Private member profile: adding yourself by operator standing to a private channel, or to one made public by operator standing, needs confirming, and its managers are told. Run it again with --confirm",
}

// confirmRefusal puts the operator-join refusal in words and returns any
// other error unchanged.
func confirmRefusal(err error) error {
	var se *ServerError
	if errors.As(err, &se) && se.Code == schema.ErrorCodeOperatorJoinNeedsConfirmation {
		return refused(err, operatorJoinRefusal)
	}
	return err
}

func adminMemberAdd(ctx context.Context, r *adminRun) error {
	byName := r.given["name"]
	if (r.id > 0) == byName {
		return errors.New("cli: admin member add: give exactly one of <principal-id> or --name")
	}
	if byName {
		if r.opts.noDecide {
			return errors.New("cli: admin member add: --no-decide requires <principal-id>; adding by name already withholds that right")
		}
		req := schema.AddChannelMemberRequestV1{Name: r.opts.name, ConfirmOperatorStanding: r.opts.confirm}
		if err := req.Validate(); err != nil {
			return fmt.Errorf("cli: admin member add: %w", err)
		}
		member, err := r.client.AddChannelMemberV1(ctx, r.pos[0], req)
		if err != nil {
			return confirmRefusal(err)
		}
		if r.opts.asJSON {
			return r.printJSON(member)
		}
		return r.say("added %d to %s\n", member.PrincipalID, safeLine(r.pos[0]))
	}
	if r.opts.noDecide {
		no := false
		if err := r.client.PutChannelMemberV1(ctx, r.pos[0], r.id, schema.PutChannelMemberRequestV1{CanDecide: &no, ConfirmOperatorStanding: r.opts.confirm}); err != nil {
			return confirmRefusal(err)
		}
		return r.say("added %d to %s, without the right to decide its approvals\n", r.id, safeLine(r.pos[0]))
	}
	// Without --confirm the request is the bodiless PUT it has always been.
	var err error
	if r.opts.confirm {
		err = r.client.PutChannelMemberV1(ctx, r.pos[0], r.id, schema.PutChannelMemberRequestV1{ConfirmOperatorStanding: true})
	} else {
		err = r.client.PutChannelMember(ctx, r.pos[0], r.id)
	}
	if err != nil {
		return confirmRefusal(err)
	}
	return r.say("added %d to %s\n", r.id, safeLine(r.pos[0]))
}

func adminMemberManage(ctx context.Context, r *adminRun) error {
	manages := !r.opts.off
	if err := r.client.PutChannelMemberManage(ctx, r.pos[0], r.id, manages); err != nil {
		return err
	}
	if manages {
		return r.say("%d manages %s\n", r.id, safeLine(r.pos[0]))
	}
	return r.say("%d no longer manages %s\n", r.id, safeLine(r.pos[0]))
}

// adminMemberDecide grants a member the right to decide the channel's
// approvals, or with --off takes it away (issue #450). A principal not yet a
// member is added with the setting asked for.
func adminMemberDecide(ctx context.Context, r *adminRun) error {
	can := !r.opts.off
	if err := r.client.PutChannelMemberDecide(ctx, r.pos[0], r.id, &can); err != nil {
		return err
	}
	if can {
		return r.say("%d may decide approvals in %s\n", r.id, safeLine(r.pos[0]))
	}
	return r.say("%d may no longer decide approvals in %s\n", r.id, safeLine(r.pos[0]))
}

func adminMemberRemove(ctx context.Context, r *adminRun) error {
	channel := safeLine(r.pos[0])
	question := fmt.Sprintf("Remove principal %d from %s and its nets. This does not ban them or revoke their account; an authorized actor can re-add them.", r.id, channel)
	if err := confirmModeration(r.prompt, r.opts.moderationYes, question); err != nil {
		return err
	}
	if err := r.client.RemoveChannelMember(ctx, r.pos[0], r.id); err != nil {
		return refused(err, moderationRefusals)
	}
	return r.say("principal %d is removed or was already absent from %s and its nets; this is not a ban and no account was revoked\n", r.id, channel)
}

// say prints a result line unless --json asked for documents only.
func (r *adminRun) say(format string, a ...any) error {
	if r.opts.asJSON {
		return nil
	}
	_, err := fmt.Fprintf(r.stdout, format, a...)
	return err
}

// adminCredentialIssue prints the token alone on standard output so that
// TOKEN=$(conch admin credential issue ...) works. The token goes nowhere
// else: not to standard error, not into an error.
func adminCredentialIssue(ctx context.Context, r *adminRun) error {
	req := schema.CreateCredentialRequestV1{Label: r.opts.label}
	if r.opts.expiresAt != "" {
		t, err := time.Parse(time.RFC3339, r.opts.expiresAt)
		if err != nil {
			return errors.New("cli: admin credential issue: --expires-at must be an RFC 3339 time such as 2026-12-31T00:00:00Z")
		}
		ts := schema.NewTimestamp(t)
		req.ExpiresAt = &ts
	}
	if r.opts.renewDays != nil {
		// Checked in days, before multiplying, so a huge N cannot wrap into a
		// valid number of seconds.
		days := *r.opts.renewDays
		minDays, maxDays := int64(schema.MinCredentialRenewLifetimeSeconds/secondsPerDay), int64(schema.MaxCredentialRenewLifetimeSeconds/secondsPerDay)
		if days < minDays || days > maxDays {
			return fmt.Errorf("cli: admin credential issue: --renew-days must be between %d and %d", minDays, maxDays)
		}
		seconds := days * secondsPerDay
		req.RenewLifetimeSeconds = &seconds
	}
	if err := req.Validate(time.Now()); err != nil {
		return fmt.Errorf("cli: admin credential issue: %w", err)
	}
	resp, err := r.client.CreateCredential(ctx, r.id, req)
	if err != nil {
		return err
	}
	// The token is the one server string printed raw, so it is checked first.
	// The error says nothing of what was received.
	if !wellFormedToken(resp.Token) {
		return errors.New("cli: admin credential issue: the server returned a token in an unexpected form; it was not printed")
	}
	if r.opts.asJSON {
		return r.printJSON(resp)
	}
	if _, err := fmt.Fprintln(r.stdout, resp.Token); err != nil {
		return err
	}
	line := expiryText(resp.Credential.ExpiresAt)
	if resp.Credential.Renews {
		line += ", renewed by use"
	}
	_, err = fmt.Fprintf(r.stderr, "credential %d %s\n", resp.Credential.ID, line)
	return err
}

const secondsPerDay = 24 * 60 * 60

// wellFormedToken reports whether s has the shape of a credential token: the
// prefix, then unpadded base64url to the fixed length. Anything else could
// carry terminal control sequences to the operator's screen.
func wellFormedToken(s string) bool {
	if len(s) != schema.CredentialTokenLength || !strings.HasPrefix(s, schema.CredentialTokenPrefix) {
		return false
	}
	for _, c := range s[len(schema.CredentialTokenPrefix):] {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

func expiryText(expiresAt *schema.Timestamp) string {
	if expiresAt == nil {
		return "does not expire"
	}
	return "expires " + formatTimestamp(*expiresAt)
}

func formatTimestamp(ts schema.Timestamp) string {
	return ts.Time().Format("2006-01-02T15:04:05.000Z07:00")
}

// adminCredentialList prints `<id> <active|revoked> <created> <expires|-> <label>`
// per credential. The label is last because it may contain spaces.
func adminCredentialList(ctx context.Context, r *adminRun) error {
	resp, err := r.client.ListCredentials(ctx, r.id)
	if err != nil {
		return err
	}
	if r.opts.asJSON {
		if resp.Credentials == nil {
			resp.Credentials = []schema.CredentialV1{}
		}
		return r.printJSON(resp)
	}
	for _, c := range resp.Credentials {
		status, expires := "active", "-"
		if c.RevokedAt != nil {
			status = "revoked"
		}
		if c.ExpiresAt != nil {
			expires = formatTimestamp(*c.ExpiresAt)
		}
		if _, err := fmt.Fprintf(r.stdout, "%d %s %s %s %s\n", c.ID, status, formatTimestamp(c.CreatedAt), expires, safeLine(c.Label)); err != nil {
			return err
		}
	}
	return nil
}

// adminManifestPut reads a PutAgentManifestRequestV1 from --file or standard
// input. Unknown fields are refused: a misspelled "capabilitys" would
// otherwise silently grant nothing. A manifest that fails Validate is refused
// before any request is sent.
func adminManifestPut(ctx context.Context, r *adminRun) error {
	in := r.stdin
	if r.opts.file != "" {
		f, err := os.Open(r.opts.file)
		if err != nil {
			return fmt.Errorf("cli: admin manifest put: open --file: %w", err)
		}
		defer func() { _ = f.Close() }()
		in = f
	}
	data, err := io.ReadAll(io.LimitReader(in, maxManifestInput+1))
	if err != nil {
		return fmt.Errorf("cli: admin manifest put: read manifest: %w", err)
	}
	if len(data) > maxManifestInput {
		return fmt.Errorf("cli: admin manifest put: manifest is larger than %d bytes", maxManifestInput)
	}
	var req schema.PutAgentManifestRequestV1
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return fmt.Errorf("cli: admin manifest put: manifest is not a valid manifest request: %w", err)
	}
	// More reports false for a stray closing bracket, so ask for the next
	// token: only the end of the input is acceptable after the document.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("cli: admin manifest put: manifest has data after the JSON document")
	}
	if err := req.Validate(); err != nil {
		return fmt.Errorf("cli: admin manifest put: invalid manifest: %w", err)
	}
	// Giving an agent voice is said and asked first (issue #3241).
	if err := confirmAgentVoice(ctx, r, req, nil); err != nil {
		return err
	}
	answer, err := r.client.PutManifestAnswer(ctx, r.id, req)
	if err != nil {
		return err
	}
	if r.opts.asJSON {
		return r.printJSON(answer)
	}
	// A widening held for approval (issue #3151) wrote nothing: say so, and
	// how to apply it once it is approved.
	if sr := answer.ScopeRequest; sr != nil {
		return r.say("held for approval: scope request %d (approval %d) for principal %d; nothing was written yet; once approved, apply it with conch admin agents apply %d\n",
			sr.ID, sr.ApprovalID, sr.AgentID, sr.ID)
	}
	// A suspended grant (issue #3150) is named, so whoever wrote it knows it
	// does not work yet.
	if len(answer.Suspended) > 0 {
		return r.say("stored manifest for principal %d; suspended %s\n", answer.Manifest.PrincipalID, suspendedNames(answer.Suspended))
	}
	return r.say("stored manifest for principal %d\n", answer.Manifest.PrincipalID)
}

// suspendedNames spells the grants the sponsor's ceiling suspends, each with
// its reason: "channel:<id>/<perm>(<reason>)", "permission:<name>(<reason>)"
// or "capability:<name>(<reason>)", comma-separated. An entry of a kind this
// client does not know is shown by its reason alone.
func suspendedNames(list []schema.SuspendedGrantV1) string {
	out := make([]string, len(list))
	for i, g := range list {
		var name string
		switch {
		case g.ChannelID != 0:
			name = "channel:" + strconv.FormatInt(g.ChannelID, 10) + "/" + safeLine(string(g.ChannelPermission))
		case g.Permission != "":
			name = "permission:" + safeLine(string(g.Permission))
		case g.Capability != "":
			name = "capability:" + safeLine(string(g.Capability))
		default:
			name = "grant"
		}
		out[i] = name + "(" + safeLine(string(g.Reason)) + ")"
	}
	return strings.Join(out, ",")
}

// adminManifestGet prints `<principal-id> tier <T> capabilities <c,...> channels <id:perm,perm ...> <name>`,
// with `permissions ...`, `approvals-in <id>` and `suspended <grant(reason),...>` before the name when there are any.
func adminManifestGet(ctx context.Context, r *adminRun) error {
	answer, err := r.client.GetManifestAnswer(ctx, r.id)
	if err != nil {
		return err
	}
	if r.opts.asJSON {
		return r.printJSON(answer)
	}
	m := answer.Manifest
	caps := make([]string, len(m.Capabilities))
	for i, c := range m.Capabilities {
		caps[i] = safeLine(string(c))
	}
	grants := make([]string, len(m.Channels))
	for i, g := range m.Channels {
		perms := make([]string, len(g.Permissions))
		for j, p := range g.Permissions {
			perms[j] = safeLine(string(p))
		}
		grants[i] = strconv.FormatInt(g.ChannelID, 10) + ":" + strings.Join(perms, ",")
	}
	// A grant (issue #1332) is shown only when there is one, so the line of an
	// ordinary agent is unchanged.
	granted := ""
	if len(m.Permissions) > 0 {
		granted = " permissions " + permissionNames(m)
		if m.Admin != nil {
			granted += " approvals-in " + strconv.FormatInt(m.Admin.ApprovalChannelID, 10)
		}
	}
	// So is a suspended grant (issue #3150), listed only to an owner and
	// the agent's sponsor.
	if len(answer.Suspended) > 0 {
		granted += " suspended " + suspendedNames(answer.Suspended)
	}
	_, err = fmt.Fprintf(r.stdout, "%d tier %s capabilities %s channels %s%s %s\n",
		m.PrincipalID, safeLine(string(m.Tier)), dashIfEmpty(strings.Join(caps, ",")), dashIfEmpty(strings.Join(grants, " ")), granted, safeLine(m.DisplayName))
	return err
}

func dashIfEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
