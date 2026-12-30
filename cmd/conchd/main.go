// Command conchd is the Conch server: SQLite-backed message log, REST/WS API,
// and MCP endpoint for agents. See ROADMAP.md. P0 provides config, the serve
// command, a health endpoint, and graceful shutdown.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/njdaniel/conch/internal/buildinfo"
	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/internal/server/approvals"
	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/push"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/internal/web"
	"github.com/njdaniel/conch/pkg/schema"
)

// version is set by the linker (-X main.version=...) and is empty in a build
// that was not stamped; buildVersion is what the binary reports.
var version string

// buildVersion is the stamped version, or the commit the binary was built from.
func buildVersion() string { return buildinfo.Version(version) }

// embeddedWeb is the web client built into this binary; a variable so a test
// can stand in for a binary built with -tags conchweb.
var embeddedWeb = web.Files

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "conchd:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		usage(os.Stderr)
		return errors.New("no command given")
	}
	switch args[0] {
	case "serve":
		return runServe(args[1:])
	case "bootstrap-operator":
		return runBootstrapOperator(args[1:], os.Stdout, os.Stderr)
	case "operator":
		return runOperator(args[1:], os.Stdout, os.Stderr)
	case "ai-admin":
		return runAIAdmin(args[1:], os.Stdout, os.Stderr)
	case "agent":
		return runAgent(args[1:], os.Stdout, os.Stderr)
	case "restore":
		return runRestore(args[1:], os.Stdout, os.Stderr)
	case "version":
		fmt.Println(buildVersion())
		fmt.Println("web: " + embeddedWebName())
		return nil
	case "-h", "--help", "help":
		usage(os.Stdout)
		return nil
	default:
		usage(os.Stderr)
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func usage(w *os.File) {
	_, _ = fmt.Fprint(w, `conchd — the Conch server

Usage:
  conchd serve [--data <dir>] [--listen <addr>] [--auth off|required] [--ntfy-server <url>]
                     [--livekit-url <ws-url>] [--livekit-api-url <http-url>]
                     [--web-dir <dir> | --no-web] [--allowed-origins <origin,...>]
                     [--trusted-proxies <cidr,...>] [--invite-allowance <n>] [--channels-per-member <n>]
                     [--temporary-rooms-owned-per-person <n>] [--temporary-room-creations-per-hour <n>]
                     [--temporary-rooms-at-once <n>] [--temporary-room-max-capacity <n>]
                     [--metrics-listen <addr> [--metrics-allow-remote]]
                     [--push-webpush [--push-webpush-allow-private] [--push-vapid-subject <uri>]
                      [--push-max-per-minute <n>] [--push-expire <duration>]]
                     [--test-relax-invite-limits]
  conchd bootstrap-operator --data <dir> --name <name> [--keep-existing-credentials]
                     [--server-name <name>] [--members open|restricted]
  conchd operator bootstrap --data <dir> [--keep-existing-credentials]
                     [--server-name <name>] [--members open|restricted] <name>
  conchd operator setup     --data <dir> <principal id>
  conchd operator recover   --data <dir> <principal id>
  conchd ai-admin create --data <dir> --origin https://<host> [--channel admin]
                     [--grant <permission,...>] [--decider <principal id>]... <name>
  conchd ai-admin revoke --data <dir> <principal id>
  conchd agent fixture --data <dir> --channels <name,...> [--name fixture-agent]
                     [--sponsor <person>] [--replace] [--credential-file <path>]
  conchd restore --data <dir> [--force]
  conchd version

bootstrap-operator works offline on the data directory: it creates the first
operator (a human principal) and one credential, prints the token once, and
refuses if an operator already exists. It also revokes every credential and
deletes every webhook hook created before the operator existed (they came from
open endpoints) unless --keep-existing-credentials is given. Agent manifests
are kept; it reports how many exist so you can review them. Its token is a
script credential: powerful, with no second factor. It refuses to name the
operator the server's name, or one that looks the same: give it the
--server-name (or CONCHD_SERVER_NAME) that serve is given, default conch.
"operator bootstrap" takes the same flag and refuses the same names.

Both bootstraps make the owner's one-time setup choice, what members can do:
--members open (anyone here can start channels and invite people) or
--members restricted (only owners and operators create channels and invite
people; members won't see a list of everyone on the server, only the people
they share a channel with). Without --members a terminal is asked, after both
descriptions; a script leaves the choice pending, which keeps the defaults
(open) until the owner chooses at first sign-in or with
"conch admin permissions setup". On a database whose choice is already made,
--members is refused and nothing is written.

The operator commands work offline too and print a one-use setup token (ten
minutes) for the restricted setup flow, in which an operator sets a password
and enrols an authenticator app, then signs in with both. "operator bootstrap"
makes the first operator that way, with no script credential; "operator setup"
gives an existing operator whose setup is incomplete a token and revokes
nothing; "operator recover" revokes every credential of the operator, removes
its password and authenticator and ends its pending sign-ins first. There is no
network route that resets an operator.

ai-admin works offline too: "create" makes an AI administrator (an agent that
holds a few operator permissions and asks the approval channel's deciders
before anything gated), prints its MCP client entry once on stdout, and
refuses when no owner is able to sign in; "revoke" disables it. Run
"conchd ai-admin help" for the flags.

agent fixture works offline too: it provisions the fixture agent for
automated tests, an agent holding exactly the manifest checked in at
e2e/fixtures/fixture-agent-manifest.json (read and post) in the channels
--channels names, and prints its credential once on stdout (or writes it to
--credential-file, a new file created 0600). It refuses a name that exists
unless --replace, which rewrites the manifest and revokes the agent's earlier
credentials. Run "conchd agent help" for the flags.

restore works offline too, on a data directory unpacked from a backup and
before any conchd serves it: every credential, sign-in link, pending sign-in,
re-authentication and setup token in the backup stops working, every guest
visit in it ends, and authenticator codes are refused for about a minute
after the first start. Accounts, passwords, authenticators and messages stay.
The restore procedure (docs/deploy.md) puts a file named restore-pending in
the data directory before it unpacks the backup; serve refuses to start while
it is there, and restore removes it once it has finished. Running restore
again is safe. restore refuses a directory without restore-pending, which is
most likely a live one, unless --force is given; bootstrap-operator and the
operator commands refuse one with it.

Authentication is required by default: every REST and WebSocket request needs
a bearer credential, so run bootstrap-operator first. --auth off opens every
endpoint to anyone who can reach the port and is for local development only.

Flags for serve:
  --data    directory for the SQLite database (env CONCHD_DATA)
  --listen  HTTP listen address (env CONCHD_LISTEN, default :8080)
  --auth    REST/WebSocket authentication: required or off (env CONCHD_AUTH, default required)
  --max-upload-bytes     largest file an upload may carry, in bytes; 0 disables uploads
                         (env CONCHD_MAX_UPLOAD_BYTES, default 10485760). Files are stored
                         under <data>/files, not in the database.
  --max-pending-uploads  most uploads one account may hold that are not yet sent in a message,
                         DM files and channel files together; 0 is no cap
                         (env CONCHD_MAX_PENDING_UPLOADS, default 50). Past it an upload
                         is refused with 429 upload_quota_exceeded.
  --max-pending-upload-bytes  most bytes of such uploads one account may hold; 0 is no cap
                         (env CONCHD_MAX_PENDING_UPLOAD_BYTES, default 104857600)
  --max-total-upload-bytes  most bytes one account may hold in all uploads, attached and
                         pending, DM files and channel files together; 0 is no cap
                         (env CONCHD_MAX_TOTAL_UPLOAD_BYTES, default 1073741824)
  --pending-upload-ttl   how long an upload not yet sent is kept before it is deleted, with
                         its bytes; 0 keeps it for good (env CONCHD_PENDING_UPLOAD_TTL,
                         default 24h)
  --agent-uploads-per-hour  how many images an hour each agent may upload, when its
                         manifest grants files.upload; 0 lets no agent upload
                         (env CONCHD_AGENT_UPLOADS_PER_HOUR, default 20). People have no
                         upload budget.
  --session-stale        how long without a heartbeat before a session shows as stale
                         (env CONCHD_SESSION_STALE, default 30s)
  --session-offline      how long without a heartbeat before a session shows as offline
                         (env CONCHD_SESSION_OFFLINE, default 90s). Must be longer than
                         --session-stale; serve refuses to start otherwise.
  --mcp-token            token=principal_id mapping for MCP bearer auth; comma-separate (env CONCHD_MCP_TOKENS)
  --ntfy-server          ntfy server URL (env CONCHD_NTFY_SERVER)
  --ntfy-topic           topic for new and resolved approvals (env CONCHD_NTFY_TOPIC)
  --ntfy-urgent-topic    topic for escalations (env CONCHD_NTFY_URGENT_TOPIC)
                         With --ntfy-server, set both: what a missing topic
                         would carry is not sent.
  --livekit-url          ws:// or wss:// LiveKit address given to clients (env CONCHD_LIVEKIT_URL)
  --livekit-api-url      http:// or https:// LiveKit address conchd calls (env CONCHD_LIVEKIT_API_URL,
                         default: --livekit-url with ws->http, wss->https)
  --livekit-room-prefix  start of the name of every new voice room (env CONCHD_LIVEKIT_ROOM_PREFIX,
                         default conch-). Lower-case letters, digits and '-', at most 32
                         characters, ending in '-'. Rooms already stored keep their names.
  --web-dir              a built web client (a directory holding index.html) to serve at /app/ on
                         the API's own origin; / then redirects to /app/ (env CONCHD_WEB_DIR).
                         Unset, the web client built into this binary is served instead, if there
                         is one (conchd version says "web: embedded" or "web: none"); with neither
                         there is no /app/. serve refuses to start if the directory is unusable.
  --no-web               do not serve /app/ at all, even when a client is built in
                         (env CONCHD_NO_WEB=1). Not valid together with --web-dir.
  --allowed-origins      comma-separated extra Origins the WebSocket upgrade accepts, such as
                         http://localhost:5173 (env CONCHD_ALLOWED_ORIGINS). It exists only so a
                         Vite dev server on another port can connect; unset keeps the same-origin
                         check. Each entry is one exact origin; wildcards are refused.
  --trusted-proxies      comma-separated CIDRs of reverse proxies whose X-Forwarded-For is
                         believed, such as 127.0.0.1/32,::1/128 for a proxy on this host
                         (env CONCHD_TRUSTED_PROXIES, default none). The client address is
                         used only for the invite and guest routes' rate limits and the
                         per-address cap on guest visits. Unset, the header is
                         never read and every request counts as coming from its connection's
                         peer: behind a proxy, from the proxy.
  --invite-allowance     how many open member links one person who may invite can hold
                         at once, a ceiling the owner can lower; 0 allows none; operators
                         have no allowance (env CONCHD_INVITE_ALLOWANCE, default 5)
  --channels-per-member  the most channels one member may create over their lifetime on this
                         server, archived ones included: a ceiling on the owner's limit, which
                         is 10 on a server created from this release and none on one upgraded
                         to it; 0 allows none; holders of manage_channels are not bounded
                         (env CONCHD_CHANNELS_PER_MEMBER, default unset: no ceiling)
  --temporary-rooms-owned-per-person
                         how many temporary rooms one person owns at once, a ceiling the owner
                         can lower; 0 allows none
                         (env CONCHD_TEMPORARY_ROOMS_OWNED_PER_PERSON, default 1)
  --temporary-room-creations-per-hour
                         how many temporary rooms one person makes in an hour, a ceiling the
                         owner can lower; 0 allows none
                         (env CONCHD_TEMPORARY_ROOM_CREATIONS_PER_HOUR, default 6)
  --temporary-rooms-at-once
                         how many temporary rooms in this community at once, a ceiling the
                         owner can lower; 0 allows none
                         (env CONCHD_TEMPORARY_ROOMS_AT_ONCE, default 20)
  --temporary-room-max-capacity
                         the most people a temporary room can be set to admit, a ceiling the
                         owner can lower; 0 allows none
                         (env CONCHD_TEMPORARY_ROOM_MAX_CAPACITY, default 25)
                         A higher flag lets the owner raise the limit; the limit's default
                         does not follow it. No conchd creates a temporary room yet.
  --passkey-rp-id        the instance's exact host name, such as chat.example.org, that
                         passkeys are bound to (env CONCHD_PASSKEY_RP_ID, default none:
                         passkeys off). Never a parent domain, an IP address or a .local
                         name; non-ASCII names in their xn-- form. CONCHD_PASSKEY_ORIGIN
                         sets the one browser origin (default https://<rp-id>); see
                         docs/deploy.md. Changing it leaves every passkey unusable.
  --server-name          the server's label on its front door, GET /v1/join, at most 64
                         characters; no guest may take it as a label and no account as a
                         name (env CONCHD_SERVER_NAME, default conch). It may not begin with
                         hidden- or guest, or a look-alike of either: those names are the
                         server's to give. Anyone who can reach the server can read it.
  --metrics-listen       address of a second listener serving Prometheus metrics at /metrics,
                         such as 127.0.0.1:9464 (env CONCHD_METRICS_LISTEN, default none: no
                         metrics listener). /metrics is never served on --listen. It has no
                         authentication and counts people, rooms and shares, so the address
                         must be loopback; serve refuses to start otherwise.
  --metrics-allow-remote let --metrics-listen be an address that is not loopback
                         (env CONCHD_METRICS_ALLOW_REMOTE=1). Anyone who can reach it can
                         read the metrics; conchd logs a warning when it is used.
  --push-webpush         turn on Web Push, the transport that wakes a phone's app (env
                         CONCHD_PUSH_WEBPUSH=1, default off: with it off push is off, and
                         conchd needs no key and sends nothing). On the first start with it
                         conchd makes the server's VAPID key in <data>/push-vapid-key.pem,
                         mode 0600, and reuses it; serve refuses to start if that file is
                         unreadable, is not a P-256 key, or is readable by group or others.
                         Back the file up with the data directory: a lost or replaced key
                         ends every Web Push registration.
  --push-webpush-allow-private
                         with --push-webpush, accept push endpoints that resolve to private,
                         loopback or link-local addresses, and on any port, for a
                         UnifiedPush distributor on your own network (env
                         CONCHD_PUSH_WEBPUSH_ALLOW_PRIVATE=1). Without it an endpoint must
                         be https on port 443 and resolve only to public addresses. serve
                         refuses it without --push-webpush.
  --push-vapid-subject   with --push-webpush, the contact a push service may use to reach
                         you about this server's traffic, sent as the VAPID sub claim: a
                         mailto: or https: URI (env CONCHD_PUSH_VAPID_SUBJECT, default none:
                         no sub is sent). Some push services want one. It is public to every
                         push service your members use. serve refuses any other form.
  --push-max-per-minute  with --push-webpush, the most wakes the server sends in a minute,
                         all phones together (env CONCHD_PUSH_MAX_PER_MINUTE, default 600).
                         Wakes over it are dropped and counted; each phone still gets one
                         when it next opens the app.
  --push-expire          with --push-webpush, how long a push service keeps a wake it could
                         not deliver, such as while a phone is off (env CONCHD_PUSH_EXPIRE,
                         default 24h; at least 1s, at most 672h, which is 28 days). serve
                         refuses a value outside that.
  --test-relax-invite-limits
                         TEST SERVERS ONLY. Raises the per-address limits of the invite and
                         sign-in-link routes, and the per-person limit on making them, so a
                         browser suite that redeems everything from one address and makes
                         most invites as one operator does not share a budget between specs.
                         Flag only, no
                         environment variable. serve refuses to start with it unless every
                         address it binds is loopback and no trusted proxy is set, and logs
                         a warning when it is on. Any reverse proxy or tunnel in front of it,
                         trusted or not, makes it reachable: never use it on such a server.

Chat translation is off unless --translate-url names a LibreTranslate endpoint
you run (env CONCHD_TRANSLATE_URL; docs/adr/ADR-021-optional-translation-providers.md).
Its other settings, each also read from CONCHD_TRANSLATE_<NAME>, mean nothing
without it: --translate-api-key-file (a file holding the provider's key; never
a flag value), --translate-locality (self_hosted; hosted stops serve until
hosted providers ship), --translate-provider-retention (what the provider
keeps, shown to members), --translate-max-chars (2000) and --translate-max-batch
(16), the provider's own limits, --translate-cache-ttl (720h) and
--translate-cache-max-bytes (268435456), --translate-concurrency (4) and
--translate-server-rate (10 a second). Changing the provider deletes every
member's consent and every cached translation of the old one. Translation down
never stops chat: messages, approvals and audit work without it.

Operators' authenticator secrets are kept encrypted under a host key read only
from the environment, never a flag: CONCHD_TOTP_KEY, the base64 of 32 random
bytes (openssl rand -base64 32). Back it up apart from the data directory: a
backup of the data directory alone cannot sign an operator in. Without it
serve starts, operators cannot enrol or sign in with a password, and every
code is refused; a value that is not such a key stops serve.

CONCHD_MODE=temporary, also read only from the environment, makes a
temporary server (docs/adr/ADR-011-temporary-servers.md): /healthz and whoami
say the server is temporary, and operators may sign in with a password alone,
as with CONCHD_OPERATOR_TOTP=optional. Unset, empty or normal is a normal
server; any other value stops serve.

CONCHD_OPERATOR_TOTP, read only from the environment, says whether an
operator needs an authenticator app (docs/adr/ADR-012-optional-operator-totp.md).
optional, the default on every server when the line is unset or empty, makes
two-factor each operator's choice: operators sign in and stay signed in as
members do, an operator with no authenticator signs in with the password
alone, one who has enrolled gives the code at sign-in, to re-authenticate and
to change the password, and no one is asked to re-authenticate before an
administrative action. A password alone then controls the server. required asks every operator for a code at
sign-in and again for sensitive actions; set it before upgrading to keep that
on a server that had no line. required with CONCHD_MODE=temporary, or any
other value, stops serve. Starting with required after optional signs out
every operator's sign-in and kept sign-in and ends every recent
re-authentication, pending sign-in and unfinished setup; script credentials
keep working. Starting with optional after required revokes nothing.

CONCHD_OPERATOR_KEEP_SIGNIN defaults to on. Set it to off to disable kept
desktop and Android operator sign-ins and revoke any already issued. With
CONCHD_OPERATOR_TOTP=optional operators keep a sign-in as members do, and
this setting has nothing to turn off.

Voice (LiveKit) is all or nothing: set none of the LiveKit settings and voice is
off; set some but not all and serve refuses to start. The signing key pair is
read only from the environment, never a flag: CONCHD_LIVEKIT_API_KEY and
CONCHD_LIVEKIT_API_SECRET. Startup does not wait for LiveKit: conchd starts and
serves whether or not LiveKit answers, and looks at it once straight away.
`)
}

// serveOptions is what `conchd serve` resolved from its flags and environment.
type serveOptions struct {
	dataDir           string
	listen            string
	authMode          server.AuthMode
	mcpTokens         map[string]int64
	ntfyServer        string
	ntfyTopic         string
	ntfyUrgentTopic   string
	livekit           livekit.Config
	livekitRoomPrefix string
	maxUploadBytes    int64
	// The upload caps and pending-upload expiry (issues #2292 and #2323); 0 is
	// no cap, no expiry.
	maxPendingUploads     int64
	maxPendingUploadBytes int64
	maxTotalUploadBytes   int64
	pendingUploadTTL      time.Duration
	agentUploads          int
	webDir                string
	webFS                 fs.FS  // the embedded client, when it is the one served
	webSource             string // what the start-up line names: dir <path>, embedded or none
	allowedOrigins        []string
	sessionStale          time.Duration
	sessionOffline        time.Duration
	trustedProxies        []netip.Prefix
	inviteAllowance       int
	channelsPerMember     store.Bound
	temporaryRooms        temporaryRoomCeilings
	metricsListen         string
	metricsRemote         bool
	relaxInviteLimits     bool
	pushWebPush           bool
	pushAllowPrivate      bool
	pushSubject           string
	pushMaxPerMinute      int
	pushExpire            time.Duration
	serverName            string
	mode                  store.Mode
	operatorTOTP          store.OperatorTOTP
	operatorKeepSignIn    bool
	// translation is the optional chat-translation provider (issue #2836);
	// the zero value is off.
	translation server.TranslationConfig
	// passkeys is the passkey relying party (issue #3084); the zero value
	// is off. passkeyWarnings are logged at start.
	passkeys        server.PasskeySettings
	passkeyWarnings []string
}

// parseServeArgs resolves the serve flags and their environment fallbacks.
// It is separate from runServe so the resolved values — the authentication
// mode above all — can be tested without starting a server.
func parseServeArgs(args []string) (serveOptions, error) {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	dataDir := fs.String("data", os.Getenv("CONCHD_DATA"), "directory for the SQLite database")
	listen := fs.String("listen", envOr("CONCHD_LISTEN", ":8080"), "HTTP listen address")
	mcpTokensRaw := fs.String("mcp-token", os.Getenv("CONCHD_MCP_TOKENS"), "comma-separated token=agent_principal_id mappings for MCP bearer auth")
	authFlag := fs.String("auth", envOr("CONCHD_AUTH", string(defaultAuthMode)), "REST/WebSocket authentication: required or off")
	ntfyServer := fs.String("ntfy-server", os.Getenv("CONCHD_NTFY_SERVER"), "ntfy server URL")
	ntfyTopic := fs.String("ntfy-topic", os.Getenv("CONCHD_NTFY_TOPIC"), "normal approvals ntfy topic")
	ntfyUrgentTopic := fs.String("ntfy-urgent-topic", os.Getenv("CONCHD_NTFY_URGENT_TOPIC"), "urgent escalation ntfy topic")
	livekitURL := fs.String("livekit-url", os.Getenv(livekit.EnvURL), "ws:// or wss:// LiveKit address given to clients")
	livekitAPIURL := fs.String("livekit-api-url", os.Getenv(livekit.EnvAPIURL), "http:// or https:// LiveKit address conchd calls (default: derived from --livekit-url)")
	livekitRoomPrefix := fs.String("livekit-room-prefix", envOr(livekit.EnvRoomPrefix, store.DefaultVoiceRoomPrefix), "start of the name of every new voice room")
	webDir := fs.String("web-dir", os.Getenv("CONCHD_WEB_DIR"), "built web client directory to serve at /app/")
	// An off switch that is set to something it cannot read must not be
	// taken as unset: that would serve the client the operator meant to
	// turn off.
	noWebDefault, err := envBool("CONCHD_NO_WEB")
	if err != nil {
		return serveOptions{}, err
	}
	noWeb := fs.Bool("no-web", noWebDefault, "do not serve /app/, even when a web client is built in")
	originsRaw := fs.String("allowed-origins", os.Getenv("CONCHD_ALLOWED_ORIGINS"), "extra Origins the WebSocket upgrade accepts (Vite dev server only)")
	// The environment seeds the default of each; a flag given on the command
	// line wins because the flag set parses it afterwards.
	staleDefault, err := envDuration("CONCHD_SESSION_STALE", server.DefaultSessionStale)
	if err != nil {
		return serveOptions{}, err
	}
	offlineDefault, err := envDuration("CONCHD_SESSION_OFFLINE", server.DefaultSessionOffline)
	if err != nil {
		return serveOptions{}, err
	}
	sessionStale := fs.Duration("session-stale", staleDefault, "how long without a heartbeat before a session shows as stale")
	sessionOffline := fs.Duration("session-offline", offlineDefault, "how long without a heartbeat before a session shows as offline")
	trustedProxiesRaw := fs.String("trusted-proxies", os.Getenv("CONCHD_TRUSTED_PROXIES"), "comma-separated CIDRs of reverse proxies whose X-Forwarded-For is believed")
	inviteAllowance := fs.Int("invite-allowance", store.DefaultPersonalInviteAllowance, "open member links one member may hold at once: a ceiling the owner can lower; 0 allows none")
	if raw := os.Getenv("CONCHD_INVITE_ALLOWANCE"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			return serveOptions{}, fmt.Errorf("serve: CONCHD_INVITE_ALLOWANCE: %q is not a whole number", raw)
		}
		*inviteAllowance = v
	}
	// Unset by default, unlike --invite-allowance: the lifetime channel cap
	// has no compiled ceiling (issue #3157), so the flag is read as text and
	// an absent one bounds nothing.
	channelsPerMemberRaw := fs.String("channels-per-member", os.Getenv("CONCHD_CHANNELS_PER_MEMBER"), "the most channels one member may create over their lifetime: a ceiling on the owner's limit; 0 allows none; unset, no ceiling")
	// The temporary-room ceilings (issue #3233), read as text for the same
	// reason: unset is the compiled bound, and only a set one is the host's.
	roomsOwnedRaw := fs.String("temporary-rooms-owned-per-person", os.Getenv("CONCHD_TEMPORARY_ROOMS_OWNED_PER_PERSON"), "how many temporary rooms one person owns at once: a ceiling the owner can lower; 0 allows none; default 1")
	roomCreationsRaw := fs.String("temporary-room-creations-per-hour", os.Getenv("CONCHD_TEMPORARY_ROOM_CREATIONS_PER_HOUR"), "how many temporary rooms one person makes in an hour: a ceiling the owner can lower; 0 allows none; default 6")
	roomsAtOnceRaw := fs.String("temporary-rooms-at-once", os.Getenv("CONCHD_TEMPORARY_ROOMS_AT_ONCE"), "how many temporary rooms in this community at once: a ceiling the owner can lower; 0 allows none; default 20")
	roomCapacityRaw := fs.String("temporary-room-max-capacity", os.Getenv("CONCHD_TEMPORARY_ROOM_MAX_CAPACITY"), "the most people a temporary room can be set to admit: a ceiling the owner can lower; 0 allows none; default 25")
	metricsListen := fs.String("metrics-listen", os.Getenv("CONCHD_METRICS_LISTEN"), "address of a second listener serving Prometheus metrics at /metrics (loopback only unless --metrics-allow-remote)")
	// As with --no-web: a switch set to something unreadable is an error, not
	// unset.
	metricsRemoteDefault, err := envBool("CONCHD_METRICS_ALLOW_REMOTE")
	if err != nil {
		return serveOptions{}, err
	}
	metricsRemote := fs.Bool("metrics-allow-remote", metricsRemoteDefault, "let --metrics-listen be an address that is not loopback")
	// Phone push (issue #1714). Off unless asked for; a switch set to something
	// unreadable is an error, not unset, as with --no-web.
	pushWebPushDefault, err := envBool("CONCHD_PUSH_WEBPUSH")
	if err != nil {
		return serveOptions{}, err
	}
	pushWebPush := fs.Bool("push-webpush", pushWebPushDefault, "turn on Web Push, the transport that wakes a phone's app (makes a VAPID key in the data directory)")
	pushAllowPrivateDefault, err := envBool("CONCHD_PUSH_WEBPUSH_ALLOW_PRIVATE")
	if err != nil {
		return serveOptions{}, err
	}
	pushAllowPrivate := fs.Bool("push-webpush-allow-private", pushAllowPrivateDefault, "with --push-webpush, accept push endpoints on private addresses and any port (a distributor on your own network)")
	// How the sender behaves (issue #1715). They mean nothing with Web Push
	// off, and are checked either way, so a bad value is found when it is
	// written and not when push is first turned on.
	pushSubject := fs.String("push-vapid-subject", os.Getenv("CONCHD_PUSH_VAPID_SUBJECT"), "with --push-webpush, the VAPID sub claim: a mailto: or https: URI (default none)")
	pushMaxPerMinuteDefault := push.DefaultMaxPerMinute
	if raw := os.Getenv("CONCHD_PUSH_MAX_PER_MINUTE"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			return serveOptions{}, fmt.Errorf("serve: CONCHD_PUSH_MAX_PER_MINUTE: %q is not a whole number", raw)
		}
		pushMaxPerMinuteDefault = v
	}
	pushMaxPerMinute := fs.Int("push-max-per-minute", pushMaxPerMinuteDefault, "with --push-webpush, the most wakes sent per minute, all phones together")
	pushExpireDefault, err := envDuration("CONCHD_PUSH_EXPIRE", push.DefaultExpire)
	if err != nil {
		return serveOptions{}, err
	}
	pushExpire := fs.Duration("push-expire", pushExpireDefault, "with --push-webpush, how long a push service keeps an undelivered wake (at most 672h)")
	// A flag and nothing else: an environment variable could be left set in
	// a service file by accident, a flag has to be typed.
	relaxInviteLimits := fs.Bool("test-relax-invite-limits", false, "TEST SERVERS ONLY: raise the per-address and per-person invite and sign-in-link limits (loopback listeners only)")
	serverName := fs.String("server-name", os.Getenv("CONCHD_SERVER_NAME"), "the server's label on its front door (default "+server.DefaultServerName+")")
	passkeyRPID := fs.String("passkey-rp-id", os.Getenv("CONCHD_PASSKEY_RP_ID"), "the instance's exact host name passkeys are bound to (default none: passkeys off)")
	maxUpload := fs.Int64("max-upload-bytes", server.DefaultMaxUploadBytes, "largest file an upload may carry, in bytes; 0 disables uploads")
	// The environment seeds the default; a flag given on the command line
	// wins because the flag set parses it afterwards.
	if raw := os.Getenv("CONCHD_MAX_UPLOAD_BYTES"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return serveOptions{}, fmt.Errorf("serve: CONCHD_MAX_UPLOAD_BYTES: %q is not a whole number of bytes", raw)
		}
		*maxUpload = v
	}
	pendingCount := fs.Int64("max-pending-uploads", server.DefaultMaxPendingUploads, "most uploads one account may hold that are not yet sent in a message; 0 is no cap")
	pendingBytes := fs.Int64("max-pending-upload-bytes", server.DefaultMaxPendingUploadBytes, "most bytes of such uploads one account may hold; 0 is no cap")
	totalBytes := fs.Int64("max-total-upload-bytes", server.DefaultMaxTotalUploadBytes, "most bytes one account may hold in all uploads, attached and pending; 0 is no cap")
	pendingTTL := fs.Duration("pending-upload-ttl", server.DefaultPendingUploadTTL, "how long an upload not yet sent is kept before it is deleted; 0 keeps it for good")
	for _, e := range []struct {
		name string
		dst  *int64
	}{{"CONCHD_MAX_PENDING_UPLOADS", pendingCount}, {"CONCHD_MAX_PENDING_UPLOAD_BYTES", pendingBytes}, {"CONCHD_MAX_TOTAL_UPLOAD_BYTES", totalBytes}} {
		if raw := os.Getenv(e.name); raw != "" {
			v, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				return serveOptions{}, fmt.Errorf("serve: %s: %q is not a whole number", e.name, raw)
			}
			*e.dst = v
		}
	}
	if raw := os.Getenv("CONCHD_PENDING_UPLOAD_TTL"); raw != "" {
		v, err := time.ParseDuration(raw)
		if err != nil {
			return serveOptions{}, fmt.Errorf("serve: CONCHD_PENDING_UPLOAD_TTL: %q is not a duration", raw)
		}
		*pendingTTL = v
	}
	agentUploadsDefault := server.DefaultAgentUploadsPerHour
	if raw := os.Getenv("CONCHD_AGENT_UPLOADS_PER_HOUR"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			return serveOptions{}, fmt.Errorf("serve: CONCHD_AGENT_UPLOADS_PER_HOUR: %q is not a whole number", raw)
		}
		agentUploadsDefault = v
	}
	agentUploads := fs.Int("agent-uploads-per-hour", agentUploadsDefault, "how many images an hour each agent may upload, when its manifest grants files.upload; 0 lets no agent upload")
	translateFlags := registerTranslateFlags(fs)
	// Hosted server bots in private scopes (docs/design/server-chatbots.md
	// §2.5): the switch exists so an operator's service file is refused
	// loudly, not ignored, until hosted delivery ships (SB10). A flag only.
	botsHostedPrivate := fs.Bool("bots-hosted-private", false, "let hosted server bots answer in private channels and whispers (refused: hosted bots are not available yet)")
	if err := fs.Parse(args); err != nil {
		return serveOptions{}, err
	}
	if *botsHostedPrivate {
		return serveOptions{}, errors.New("serve: --bots-hosted-private is refused: hosted server bots are not available yet")
	}
	translation, err := translateFlags.resolve()
	if err != nil {
		return serveOptions{}, err
	}
	if *dataDir == "" {
		return serveOptions{}, errors.New("serve: --data (or CONCHD_DATA) is required")
	}
	if *maxUpload < 0 {
		return serveOptions{}, errors.New("serve: --max-upload-bytes must not be negative (0 disables uploads)")
	}
	if *pendingCount < 0 || *pendingBytes < 0 || *totalBytes < 0 || *pendingTTL < 0 {
		return serveOptions{}, errors.New("serve: --max-pending-uploads, --max-pending-upload-bytes, --max-total-upload-bytes and --pending-upload-ttl must not be negative (0 is no cap, no expiry)")
	}
	if *agentUploads < 0 {
		return serveOptions{}, errors.New("serve: --agent-uploads-per-hour must not be negative (0 lets no agent upload)")
	}
	// A ceiling of the limits block (Permissions V2 B6): 0 means none
	// allowed, as at every layer, never the default. Below 0 cannot be read,
	// so conchd refuses to start (04-multi-community.md §3.6).
	if *inviteAllowance < 0 {
		return serveOptions{}, errors.New("serve: --invite-allowance must be 0 or more")
	}
	channelsPerMember, err := parseCeiling("channels-per-member", *channelsPerMemberRaw)
	if err != nil {
		return serveOptions{}, err
	}
	var rooms temporaryRoomCeilings
	for _, c := range []struct {
		flag, raw string
		to        *store.Bound
	}{
		{"temporary-rooms-owned-per-person", *roomsOwnedRaw, &rooms.ownedPerPerson},
		{"temporary-room-creations-per-hour", *roomCreationsRaw, &rooms.creationsPerHour},
		{"temporary-rooms-at-once", *roomsAtOnceRaw, &rooms.atOnce},
		{"temporary-room-max-capacity", *roomCapacityRaw, &rooms.maxCapacity},
	} {
		if *c.to, err = parseCeiling(c.flag, c.raw); err != nil {
			return serveOptions{}, err
		}
	}
	if *serverName != "" {
		if err := server.ValidateServerName(*serverName); err != nil {
			return serveOptions{}, fmt.Errorf("serve: --server-name: %w", err)
		}
	}
	// Passkeys (ADR-025, issue #3084): the RP ID and origin are read here,
	// at start, and never from a request.
	passkeys, passkeyWarnings, err := server.ParsePasskeySettings(*passkeyRPID, os.Getenv("CONCHD_PASSKEY_ORIGIN"), os.Getenv("CONCHD_PASSKEY_RELATED_ORIGINS"))
	if err != nil {
		return serveOptions{}, fmt.Errorf("serve: %w", err)
	}
	trustedProxies, err := server.ParseTrustedProxies(*trustedProxiesRaw)
	if err != nil {
		return serveOptions{}, fmt.Errorf("serve: --trusted-proxies: %w", err)
	}
	if err := server.ValidateSessionThresholds(*sessionStale, *sessionOffline); err != nil {
		return serveOptions{}, fmt.Errorf("serve: %w", err)
	}
	authMode, err := server.ParseAuthMode(*authFlag)
	if err != nil {
		return serveOptions{}, fmt.Errorf("serve: --auth: %w", err)
	}
	mcpTokens, err := parseMCPTokens(*mcpTokensRaw)
	if err != nil {
		return serveOptions{}, err
	}
	// The key pair has no flag on purpose: a flag would show in the process list.
	lk, err := livekit.ParseConfig(*livekitURL, *livekitAPIURL, os.Getenv(livekit.EnvAPIKey), os.Getenv(livekit.EnvAPISecret))
	if err != nil {
		return serveOptions{}, fmt.Errorf("serve: %w", err)
	}
	// The TOTP key has no flag either, for the same reason. It is checked
	// here, so a bad one stops serve with the other settings, and read again
	// by runServe straight into the server's Config: the resolved options
	// never hold it.
	if _, err := totpKeyFromEnv(); err != nil {
		return serveOptions{}, err
	}
	// The mode has no flag either: it changes only by editing the env file
	// on the host and restarting (ADR-011 item 1), and anything but the two
	// values stops serve here.
	mode, err := store.ParseMode(os.Getenv("CONCHD_MODE"))
	if err != nil {
		return serveOptions{}, fmt.Errorf("serve: CONCHD_MODE: %w", err)
	}
	// The same for the operator's authenticator (ADR-012 item 1); its
	// default follows the mode, and temporary with required is refused.
	operatorTOTP, err := store.ParseOperatorTOTP(os.Getenv("CONCHD_OPERATOR_TOTP"), mode)
	if err != nil {
		return serveOptions{}, fmt.Errorf("serve: CONCHD_OPERATOR_TOTP: %w", err)
	}
	operatorKeepSignIn, err := store.ParseOperatorKeepSignIn(os.Getenv("CONCHD_OPERATOR_KEEP_SIGNIN"))
	if err != nil {
		return serveOptions{}, fmt.Errorf("serve: CONCHD_OPERATOR_KEEP_SIGNIN: %w", err)
	}
	if err := store.ValidateVoiceRoomPrefix(*livekitRoomPrefix); err != nil {
		return serveOptions{}, fmt.Errorf("serve: --livekit-room-prefix: %w", err)
	}
	origins, err := server.ParseAllowedOrigins(*originsRaw)
	if err != nil {
		return serveOptions{}, fmt.Errorf("serve: --allowed-origins: %w", err)
	}
	webFS, webSource, err := resolveWeb(*webDir, *noWeb)
	if err != nil {
		return serveOptions{}, err
	}
	// Like --metrics-allow-remote, a flag that only relaxes another is a
	// mistake given alone: it would look like a protection was loosened that
	// was never on.
	if *pushAllowPrivate && !*pushWebPush {
		return serveOptions{}, errors.New("serve: --push-webpush-allow-private needs --push-webpush")
	}
	if err := push.ValidateSubject(*pushSubject); err != nil {
		return serveOptions{}, fmt.Errorf("serve: --push-vapid-subject: %w", err)
	}
	if err := push.ValidateMaxPerMinute(*pushMaxPerMinute); err != nil {
		return serveOptions{}, fmt.Errorf("serve: --push-max-per-minute: %w", err)
	}
	if err := push.ValidateExpire(*pushExpire); err != nil {
		return serveOptions{}, fmt.Errorf("serve: --push-expire: %w", err)
	}
	if *metricsRemote && *metricsListen == "" {
		return serveOptions{}, errors.New("serve: --metrics-allow-remote needs --metrics-listen")
	}
	if *metricsListen != "" {
		if err := server.ValidateMetricsListen(*metricsListen, *metricsRemote); err != nil {
			return serveOptions{}, fmt.Errorf("serve: --metrics-listen: %w", err)
		}
	}
	return serveOptions{
		webDir: *webDir, webFS: webFS, webSource: webSource, allowedOrigins: origins,
		livekit: lk, livekitRoomPrefix: *livekitRoomPrefix, maxUploadBytes: *maxUpload,
		maxPendingUploads: *pendingCount, maxPendingUploadBytes: *pendingBytes, maxTotalUploadBytes: *totalBytes, pendingUploadTTL: *pendingTTL, agentUploads: *agentUploads,
		sessionStale: *sessionStale, sessionOffline: *sessionOffline,
		trustedProxies: trustedProxies, inviteAllowance: *inviteAllowance, channelsPerMember: channelsPerMember, temporaryRooms: rooms,
		metricsListen: *metricsListen, metricsRemote: *metricsRemote, relaxInviteLimits: *relaxInviteLimits,
		pushWebPush: *pushWebPush, pushAllowPrivate: *pushAllowPrivate,
		pushSubject: *pushSubject, pushMaxPerMinute: *pushMaxPerMinute, pushExpire: *pushExpire,
		translation: translation, passkeys: passkeys, passkeyWarnings: passkeyWarnings,
		serverName: *serverName, mode: mode, operatorTOTP: operatorTOTP, operatorKeepSignIn: operatorKeepSignIn,
		dataDir: *dataDir, listen: *listen, authMode: authMode, mcpTokens: mcpTokens,
		ntfyServer: *ntfyServer, ntfyTopic: *ntfyTopic, ntfyUrgentTopic: *ntfyUrgentTopic,
	}, nil
}

// resolveWeb decides which web client /app/ serves. A --web-dir wins and is
// checked here, as always; with none, the client built into the binary, if
// any; --no-web turns all of it off. Naming both a directory and --no-web
// contradicts itself and is refused rather than guessed at.
func resolveWeb(webDir string, noWeb bool) (fsys fs.FS, source string, err error) {
	switch {
	case webDir != "" && noWeb:
		return nil, "", errors.New("serve: --web-dir and --no-web contradict each other")
	case noWeb:
		return nil, "none (--no-web)", nil
	case webDir != "":
		if err := server.CheckWebDir(webDir); err != nil {
			return nil, "", fmt.Errorf("serve: --web-dir: %w", err)
		}
		return nil, "dir " + webDir, nil
	}
	if fsys, ok := embeddedWeb(); ok {
		if err := server.CheckWebFS(fsys); err != nil {
			return nil, "", fmt.Errorf("serve: %w", err)
		}
		return fsys, "embedded", nil
	}
	return nil, "none", nil
}

// embeddedWebName is what `conchd version` says about the build.
func embeddedWebName() string {
	if _, ok := embeddedWeb(); ok {
		return "embedded"
	}
	return "none"
}

// installRequestLogging makes every line logged for a request carry its
// request_id (issue #446), and keeps the log reading as it always has: the
// default handler, its format and its timestamps, written to w. Making the
// wrapper the default would also route the log package through slog, and the
// default handler writes through the log package, so that would loop; the log
// package is pointed back at w with its usual flags.
func installRequestLogging(w io.Writer) {
	base := slog.Default().Handler()
	slog.SetDefault(slog.New(server.LogHandler(base)))
	log.SetOutput(w)
	log.SetFlags(log.LstdFlags)
}

func runServe(args []string) error {
	opts, err := parseServeArgs(args)
	if err != nil {
		return err
	}

	// The data directory is an operator-supplied path by design; conchd runs
	// with the operator's own privileges, so this is configuration, not a
	// traversal vector.
	if err := os.MkdirAll(opts.dataDir, 0o750); err != nil { // #nosec G301,G703 -- trusted operator path
		return fmt.Errorf("serve: create data dir: %w", err)
	}

	// Signal-aware context: the first SIGINT/SIGTERM triggers graceful
	// shutdown. Once that fires, unregister the handler so a second signal
	// gets default handling and can force-kill a stuck drain.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop)

	installRequestLogging(os.Stderr)

	totpKey, err := totpKeyFromEnv()
	if err != nil {
		return err
	}

	// A backup unpacked here and not yet made safe holds every credential
	// and visit it held when it was taken: it is not served (issue #716).
	if err := refuseUnfinishedRestore("serve", opts.dataDir); err != nil {
		return err
	}
	// The push key is loaded before anything is opened or served: a key that
	// cannot be used stops the start with one line, and nothing is left half
	// started (issue #1714).
	var vapid *push.VAPIDKey
	if opts.pushWebPush {
		if vapid, err = push.LoadOrCreateVAPIDKey(opts.dataDir); err != nil {
			return fmt.Errorf("serve: %w", err)
		}
	}
	st, err := store.Open(ctx, filepath.Join(opts.dataDir, "conch.db"))
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	pushCfg, err := startPush(ctx, st, opts, vapid, time.Now())
	if err != nil {
		return err
	}
	// The first start after conchd restore refuses the TOTP steps an
	// operator may have used before, from this start's clock; any other
	// start finds nothing to do.
	floor, restored, err := st.StartRestored(ctx, time.Now())
	if err != nil {
		return err
	}
	if restored {
		slog.Warn("restore: first start on restored data; authenticator codes are refused until this time step has passed",
			"totp_floor_step", floor, "until", time.Unix((floor+1)*schema.TOTPPeriodSeconds, 0).UTC().Format(time.RFC3339))
	}
	if err := st.SetVoiceRoomPrefix(opts.livekitRoomPrefix); err != nil {
		return err
	}
	// The mode is recorded before anything is served: a switch back to
	// normal ends, in the same transaction, what temporary mode made
	// (ADR-011 item 5).
	started, err := st.StartModeWithKeepSignIn(ctx, opts.mode, store.PasswordOnlyAllowed(opts.mode, opts.operatorTOTP), opts.operatorKeepSignIn, time.Now())
	if err != nil {
		return err
	}
	logServerMode(opts.mode, opts.operatorTOTP, started)
	passkeyStart, err := st.StartPasskeys(ctx, opts.passkeys.RPID, opts.passkeys.Origin, time.Now())
	if err != nil {
		return err
	}
	logPasskeys(opts.passkeys, opts.passkeyWarnings, passkeyStart)

	srv := server.New(server.Config{
		DisableOperatorKeepSignIn: !opts.operatorKeepSignIn,

		DataDir:               opts.dataDir,
		Listen:                opts.listen,
		Version:               buildVersion(),
		MCPBearerTokens:       opts.mcpTokens,
		AuthMode:              opts.authMode,
		LiveKit:               opts.livekit,
		MaxUploadBytes:        opts.maxUploadBytes,
		MaxPendingUploads:     opts.maxPendingUploads,
		MaxPendingUploadBytes: opts.maxPendingUploadBytes,
		MaxTotalUploadBytes:   opts.maxTotalUploadBytes,
		PendingUploadTTL:      opts.pendingUploadTTL,
		AgentUploadsPerHour:   opts.agentUploads,
		WebDir:                opts.webDir,
		WebFS:                 opts.webFS,
		AllowedOrigins:        opts.allowedOrigins,
		SessionStale:          opts.sessionStale,
		SessionOffline:        opts.sessionOffline,
		TrustedProxies:        opts.trustedProxies,
		InviteAllowance:       store.BoundOf(int64(opts.inviteAllowance)),
		ChannelsPerMember:     opts.channelsPerMember,

		TemporaryRoomsOwnedPerPerson:  opts.temporaryRooms.ownedPerPerson,
		TemporaryRoomCreationsPerHour: opts.temporaryRooms.creationsPerHour,
		TemporaryRoomsAtOnce:          opts.temporaryRooms.atOnce,
		TemporaryRoomMaxCapacity:      opts.temporaryRooms.maxCapacity,

		MetricsListen:         opts.metricsListen,
		MetricsAllowRemote:    opts.metricsRemote,
		TestRelaxInviteLimits: opts.relaxInviteLimits,
		ServerName:            opts.serverName,
		TOTPKey:               totpKey,
		Mode:                  opts.mode,
		OperatorTOTP:          opts.operatorTOTP,
		Push:                  pushCfg,
		Translation:           opts.translation,
		Passkeys:              opts.passkeys,
		Ntfy: approvals.NtfyConfig{
			Server:         opts.ntfyServer,
			ApprovalsTopic: opts.ntfyTopic,
			UrgentTopic:    opts.ntfyUrgentTopic,
			Timeout:        2 * time.Second,
		},
	}, st)
	if restored {
		clearRestoredVoice(ctx, srv)
	}
	if err := srv.Listen(); err != nil {
		return err
	}

	fmt.Printf("conchd %s listening on %s (data %s)\n", buildVersion(), srv.Addr(), opts.dataDir)
	fmt.Printf("conchd web: %s\n", opts.webSource)
	if addr := srv.MetricsAddr(); addr != "" {
		fmt.Printf("conchd metrics: http://%s/metrics\n", addr)
	} else {
		fmt.Println("conchd metrics: off")
	}
	return srv.Serve(ctx)
}

// logPasskeys says, on a line of its own, whether passkeys are on and for
// which RP ID (design §6.1); when the RP ID changed, how many passkeys are
// unusable until it is moved back; and names each operator left enrolled
// with nothing usable, whom the host re-enrols with conchd operator setup.
// It does not refuse the start.
func logPasskeys(p server.PasskeySettings, warnings []string, started store.PasskeyStart) {
	if p.On() {
		slog.Info("passkeys: on", "rp_id", p.RPID, "origin", p.Origin)
	} else {
		slog.Info("passkeys: off: no passkey RP ID is set (CONCHD_PASSKEY_RP_ID or --passkey-rp-id)")
	}
	for _, w := range warnings {
		slog.Warn(w)
	}
	if started.Changed {
		slog.Warn("passkeys: the RP ID changed: passkeys registered under the old one cannot be used until it is set back; nothing was removed",
			"previous_rp_id", started.PreviousRPID, "rp_id", p.RPID, "unusable", started.Unusable)
	}
	for _, name := range started.SetupUnfinished {
		slog.Warn("passkeys: an operator has no usable second factor and cannot sign in: set them up again with conchd operator setup", "operator", name)
	}
}

// logServerMode says which mode the server starts in (ADR-011 item 1) and,
// in a line of its own, whether operators need an authenticator (ADR-012
// item 1); and when password-only sign-in stopped being allowed, what that
// ended and how many operators are left with no authenticator. It does not
// refuse the start: the host re-enrols them with conchd operator setup.
func logServerMode(mode store.Mode, operatorTOTP store.OperatorTOTP, started store.ModeStart) {
	if mode == store.ModeTemporary {
		slog.Warn("mode: temporary: the server says so to everyone; keep nothing here you need", "mode", mode)
	} else {
		slog.Info("mode: normal", "mode", mode)
	}
	if store.PasswordOnlyAllowed(mode, operatorTOTP) {
		slog.Warn("operator totp: optional: operators sign in and stay signed in as members do; one with no authenticator signs in with a password alone, and a password alone controls the server (set CONCHD_OPERATOR_TOTP=required to require an authenticator)", "operator_totp", operatorTOTP)
	} else {
		slog.Info("operator totp: required", "operator_totp", operatorTOTP)
	}
	if started.Ended {
		slog.Warn("operator totp: password-only sign-in is no longer allowed; operators' browser sessions, recent re-authentication, pending sign-ins and unfinished setups were ended",
			"sessions_revoked", started.SessionsRevoked, "proofs_cleared", started.ProofsCleared,
			"pending_logins_spent", started.PendingLoginsSpent, "setup_credentials_revoked", started.SetupCredentialsRevoked)
	}
	if started.Opened {
		slog.Warn("operator totp: this start moved the server from required to optional; operators with a password and no authenticator now sign in with the password alone; kept sign-ins were left as they are",
			"operators_password_only", started.OperatorsPasswordOnly)
	}
	if started.OperatorsWithoutAuthenticator > 0 {
		slog.Warn("operator totp: operators with a password and no authenticator cannot sign in to the browser until each is set up again with conchd operator setup",
			"operators_without_authenticator", started.OperatorsWithoutAuthenticator)
	}
}

// clearRestoredVoice ends, before the first start on restored data accepts
// traffic, every media session LiveKit holds for this instance: they were
// joined under sign-ins the restore ended (issue #716). LiveKit is optional,
// so a LiveKit that does not answer does not stop the start; it is logged
// with what to do instead.
func clearRestoredVoice(ctx context.Context, srv *server.Server) {
	if !srv.VoiceConfigured() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	n, err := srv.ClearVoiceRooms(ctx)
	if err != nil {
		slog.Error("restore: could not end the media sessions LiveKit holds for this instance; restart LiveKit (systemctl restart livekit), which ends them all",
			"rooms_deleted", n, "error", err)
		return
	}
	slog.Info("restore: ended every media session LiveKit held for this instance", "rooms_deleted", n)
}

// runBootstrapOperator creates the instance's first operator offline. The token
// goes to stdout alone, so a script can capture it; the one-line notice goes to
// stderr. On any refusal nothing is written (the store does it all in one
// transaction) and the returned error makes conchd exit nonzero.
func runBootstrapOperator(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("bootstrap-operator", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data", os.Getenv("CONCHD_DATA"), "directory for the SQLite database")
	name := fs.String("name", "", "name of the operator principal")
	keep := fs.Bool("keep-existing-credentials", false, "do not revoke credentials or delete webhook hooks that already exist")
	serverNameFlag := fs.String("server-name", os.Getenv("CONCHD_SERVER_NAME"), "the server's name, which the operator may not take (default "+server.DefaultServerName+")")
	membersFlag := fs.String("members", "", membersFlagUsage)
	if err := fs.Parse(args); err != nil {
		return err
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	members, err := parseMembers("bootstrap-operator", *membersFlag, given["members"])
	if err != nil {
		return err
	}
	if *dataDir == "" {
		return errors.New("bootstrap-operator: --data (or CONCHD_DATA) is required")
	}
	serverName, err := offlineServerName("bootstrap-operator", *serverNameFlag)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*name) == "" {
		return errors.New("bootstrap-operator: --name is required")
	}
	// The operator's name enters logs, audit details and every client's
	// terminal like any principal name, so the same rule applies as to
	// POST /v0/principals (issue #204).
	if err := schema.ValidateDisplayName("operator name", *name, schema.MaxPrincipalNameLength); err != nil {
		return err
	}
	if err := refuseUnfinishedRestore("bootstrap-operator", *dataDir); err != nil {
		return err
	}
	if err := os.MkdirAll(*dataDir, 0o750); err != nil { // #nosec G301,G703 -- trusted operator path
		return fmt.Errorf("bootstrap-operator: create data dir: %w", err)
	}

	ctx := context.Background()
	dbPath := filepath.Join(*dataDir, "conch.db")
	// A mistyped --data would otherwise bootstrap an empty database and look
	// like success, leaving the real instance without an operator.
	_, statErr := os.Stat(dbPath) // #nosec G703 -- trusted operator path
	createdDB := errors.Is(statErr, os.ErrNotExist)
	st, err := store.Open(ctx, dbPath)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	st.SetServerName(serverName)
	if members, err = chooseMembers(ctx, "bootstrap-operator", st, members, stderr); err != nil {
		return err
	}

	res, err := st.BootstrapOperatorWith(ctx, *name, store.BootstrapOptions{KeepExistingCredentials: *keep, Members: members})
	switch {
	case isSetupChosen(err):
		return setupChosenRefusal("bootstrap-operator", "made")
	case errors.Is(err, store.ErrOperatorExists):
		return errors.New("bootstrap-operator: an operator already exists; nothing changed")
	case errors.Is(err, store.ErrGuestNameReserved):
		return fmt.Errorf("bootstrap-operator: names beginning with %s are reserved for guests; nothing changed", schema.ReservedGuestNameKeyPrefix)
	case errors.Is(err, store.ErrServerNameReserved):
		return serverNameRefusal("bootstrap-operator", serverName)
	case errors.Is(err, store.ErrNameReserved):
		return fmt.Errorf("bootstrap-operator: names beginning with %s are reserved for hidden accounts; nothing changed", schema.HiddenPrincipalNamePrefix)
	case errors.Is(err, store.ErrDuplicate):
		return fmt.Errorf("bootstrap-operator: a principal named %q, or a name that looks the same, already exists; nothing changed", *name)
	case errors.Is(err, store.ErrNameInvalid):
		return errors.New("bootstrap-operator: --name has no character a reader can see; nothing changed")
	case err != nil:
		return fmt.Errorf("bootstrap-operator: %w", err)
	}
	_, _ = fmt.Fprintln(stdout, res.Token)
	p := res.Principal
	if createdDB {
		_, _ = fmt.Fprintf(stderr, "note: no database existed at %s; a new one was created. If you meant an existing instance, check --data\n", dbPath)
	}
	if res.Revoked > 0 {
		_, _ = fmt.Fprintf(stderr, "revoked %d existing credential(s); pass --keep-existing-credentials to keep them\n", res.Revoked)
	}
	if res.RevokedHooks > 0 {
		_, _ = fmt.Fprintf(stderr, "deleted %d existing webhook hook(s); pass --keep-existing-credentials to keep them\n", res.RevokedHooks)
	}
	if res.Manifests > 0 {
		_, _ = fmt.Fprintf(stderr, "note: %d agent manifest(s) already exist and were kept; they were writable by anyone until now, so review them\n", res.Manifests)
	}
	_, _ = fmt.Fprintf(stderr, "operator %q (principal %d) created; the token printed on stdout will not be shown again\n", p.Name, p.ID)
	reportMembers(st, members, res.SetupChoice, stderr)
	return nil
}

// offlineServerName is the server's name an offline command that writes a
// permanent name reserves (issue #798), as serve does (#760): raw, from
// --server-name or CONCHD_SERVER_NAME, or the default when that is empty,
// checked as serve checks it. The command cannot know the name serve is
// given, so it is told it the same way.
func offlineServerName(cmd, raw string) (string, error) {
	if raw == "" {
		return server.DefaultServerName, nil
	}
	if err := server.ValidateServerName(raw); err != nil {
		return "", fmt.Errorf("%s: --server-name: %w", cmd, err)
	}
	return raw, nil
}

// serverNameRefusal is what an offline bootstrap says when the operator's
// name is the server's. Unlike the network routes' message it names the
// server's name: whoever runs conchd on the host chose it, and a mismatch
// with the one serve is given is the likeliest surprise.
func serverNameRefusal(cmd, serverName string) error {
	return fmt.Errorf("%s: the name is the server's, %q, or looks the same, and is reserved; choose another, or pass the --server-name that serve is given; nothing changed", cmd, serverName)
}

// totpKeyFromEnv reads the host's TOTP key from CONCHD_TOTP_KEY: nil when it
// is unset (the TOTP routes then fail closed), an error that does not show
// the value when it is not a key.
func totpKeyFromEnv() (*server.TOTPKey, error) {
	raw := os.Getenv("CONCHD_TOTP_KEY")
	if raw == "" {
		return nil, nil
	}
	k, err := server.ParseTOTPKey(raw)
	if err != nil {
		return nil, fmt.Errorf("serve: CONCHD_TOTP_KEY: %w", err)
	}
	return k, nil
}

// defaultAuthMode is what `conchd serve` uses when neither --auth nor
// CONCHD_AUTH is given. Authentication is on unless it is switched off.
const defaultAuthMode = server.AuthRequired

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// envDuration reads a duration from the environment variable key, or returns
// fallback when it is unset or empty. A value that is not a duration is an
// error, not a silent fallback.
func envDuration(key string, fallback time.Duration) (time.Duration, error) {
	raw := os.Getenv(key)
	if raw == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("serve: %s: %q is not a duration such as 30s", key, raw)
	}
	return d, nil
}

// envBool reads key as a boolean (1, t, true, 0, f, false and the like):
// unset is false, and anything else that is not a boolean is an error.
func envBool(key string) (bool, error) {
	raw := os.Getenv(key)
	if raw == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("serve: %s: %q is not a boolean such as 1 or 0", key, raw)
	}
	return b, nil
}

func parseMCPTokens(raw string) (map[string]int64, error) {
	mappings := make(map[string]int64)
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		token, idRaw, ok := strings.Cut(part, "=")
		if !ok || strings.TrimSpace(token) == "" || strings.TrimSpace(idRaw) == "" {
			return nil, fmt.Errorf("serve: invalid --mcp-token %q, want token=agent_principal_id", part)
		}
		id, err := strconv.ParseInt(strings.TrimSpace(idRaw), 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("serve: invalid MCP principal id %q", idRaw)
		}
		mappings[strings.TrimSpace(token)] = id
	}
	return mappings, nil
}

// temporaryRoomCeilings are the host's ceilings on the temporary-room limits
// (issue #3233), each unset where its flag is.
type temporaryRoomCeilings struct {
	ownedPerPerson, creationsPerHour, atOnce, maxCapacity store.Bound
}

// parseCeiling reads one of the ceiling flags that are unset by default, or
// its environment variable: --channels-per-member (issue #3157), where unset
// is no ceiling, and the --temporary-room* flags (issue #3233), where it is
// the compiled bound. Empty is unset; a whole number from 0 is the ceiling,
// 0 allowing none. Anything else cannot be read, so conchd refuses to start
// rather than run without the bound the host meant.
func parseCeiling(name, raw string) (store.Bound, error) {
	if raw == "" {
		return store.Bound{}, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return store.Bound{}, fmt.Errorf("serve: --%s: %q is not a whole number from 0", name, raw)
	}
	return store.BoundOf(n), nil
}
