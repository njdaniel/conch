package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coder/websocket"
	"golang.org/x/term"

	"github.com/njdaniel/conch/pkg/schema"
)

// defaultServer is the server used when nothing names one: no --server, no
// CONCH_SERVER, and not exactly one stored login. A variable so tests can point
// it at a port nothing listens on.
var defaultServer = "http://127.0.0.1:8080"

// Run dispatches a conch command using the supplied standard output streams.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer, version string) error {
	return RunWithStdin(ctx, args, os.Stdin, stdout, stderr, version)
}

// RunWithStdin is Run with an explicit standard input, which `conch login`
// reads the token from.
func RunWithStdin(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, version string) error {
	if len(args) == 0 {
		Usage(stderr)
		return errors.New("cli: no command given")
	}
	switch args[0] {
	case "remove-message":
		return runRemoveOwnMessage(ctx, args[1:], stdin, stdout, stderr)
	case "dm":
		return runDM(ctx, args[1:], stdout, stderr)
	case "send":
		return runSend(ctx, args[1:], stderr)
	case "tail":
		return runTail(ctx, args[1:], stdout, stderr)
	case "search":
		return runSearch(ctx, args[1:], stdout, stderr)
	case "react":
		return runReact(ctx, args[1:], stdout, stderr, true)
	case "unreact":
		return runReact(ctx, args[1:], stdout, stderr, false)
	case "reactions":
		return runReactions(ctx, args[1:], stdout, stderr)
	case "thread":
		return runThread(ctx, args[1:], stdout, stderr)
	case "upload":
		return runUpload(ctx, args[1:], stdout, stderr)
	case "download":
		return runDownload(ctx, args[1:], stdout, stderr)
	case "nets":
		return runNets(ctx, args[1:], stdout, stderr)
	case "channels":
		return runChannels(ctx, args[1:], stdout, stderr)
	case "rooms":
		return runRooms(ctx, args[1:], stdout, stderr)
	case "invites":
		return runInvites(ctx, args[1:], stdout, stderr)
	case "admin":
		return runAdmin(ctx, args[1:], stdin, stdout, stderr)
	case "voice":
		return runVoice(ctx, args[1:], stdin, stdout, stderr)
	case "audit":
		return runAudit(ctx, args[1:], stdout, stderr)
	case "approvals":
		return runApprovals(ctx, args[1:], stdout, stderr)
	case "approve":
		return runApprovalsDecision(ctx, args[1:], stdout, stderr, "approve")
	case "reject":
		return runApprovalsDecision(ctx, args[1:], stdout, stderr, "reject")
	case "login":
		return runLogin(ctx, args[1:], stdin, stdout, stderr)
	case "logout":
		return runLogout(ctx, args[1:], stdout, stderr)
	case "join":
		return runJoin(ctx, args[1:], stdin, stdout, stderr)
	case "account":
		return runAccount(ctx, args[1:], stdin, stdout, stderr)
	case "end-visit":
		return runEndVisit(ctx, args[1:], stdout, stderr)
	case "password":
		return runPassword(ctx, args[1:], stdin, stdout, stderr)
	case "reauth":
		return runReauth(ctx, args[1:], stdin, stdout, stderr)
	case "setup":
		return runSetup(ctx, args[1:], stdin, stdout, stderr)
	case "device-link":
		return runDeviceLink(ctx, args[1:], stdin, stdout, stderr)
	case "whoami":
		return runWhoAmI(ctx, args[1:], stdout, stderr)
	case "why":
		return runWhy(ctx, args[1:], stdout, stderr)
	case "avatar":
		return runAvatar(ctx, args[1:], stdout, stderr)
	case "notices":
		return runNotices(ctx, args[1:], stdout)
	case "rename":
		return runRename(ctx, args[1:], stdout, stderr)
	case "block":
		return runBlock(ctx, args[1:], stdout, stderr)
	case "report":
		return runReport(ctx, args[1:], stdin, stdout, stderr, version)
	case "version":
		_, err := fmt.Fprintln(stdout, version)
		return err
	case "-h", "--help", "help":
		Usage(stdout)
		return nil
	default:
		Usage(stderr)
		return fmt.Errorf("cli: unknown command %q", args[0])
	}
}

// Usage writes the command-line help text.
func Usage(w io.Writer) {
	_, _ = fmt.Fprint(w, `conch — the Conch command-line client

Usage:
  conch send [--server <url>] [--author <id>] [--net <name> | --to <id>[,<id>...] | --reply-to <id>] <channel> <text>
  conch remove-message [--server <url>] [--yes] <channel> <message-id>
  conch tail [--server <url>] <channel>
`+dmUsage+`  conch thread [--server <url>] <channel> <id>
  conch search [--server <url>] [--limit <n>] [--before <id>] <channel> <words...>
  conch react [--server <url>] [--json] [--text] <channel> <message-id> <emoji-or-shortcode>
  conch unreact [--server <url>] [--json] [--text] <channel> <message-id> <emoji-or-shortcode>
  conch reactions [--server <url>] [--json] [--text] [--limit <n>] <channel> <message-id> [<emoji-or-shortcode>]
  conch upload [--server <url>] [--message <text>] <channel> <path>
  conch download [--server <url>] [-o <path>] <file-id>
  conch nets list [--server <url>] <channel>
  conch nets create [--server <url>] <channel> <name>
  conch nets archive [--server <url>] <channel> <name>
  conch nets add [--server <url>] <channel> <name> <principal-id> [--monitor]
  conch nets remove [--server <url>] <channel> <name> <principal-id>
  conch invites request [--server <url>] [--json] [--note <text>] [--uses <1-5>] [--expires <duration up to 7d>]
  conch invites requests [--server <url>] [--json]
  conch invites claim [--server <url>] [--json] <request-id>
  conch channels list [--server <url>] [--json] [--all] [--preview-as <member>]
  conch channels join [--server <url>] [--json] [--confirm] <channel>
  conch channels leave [--server <url>] [--json] <channel>
  conch channels create [--server <url>] [--json] [--private] <name>
  conch channels topic [--server <url>] [--json] [--clear] <channel> [<text>]   (put -- before a <text> that starts with -)
  conch channels members [--server <url>] [--json] <channel>
  conch rooms create [--server <url>] [--json] [--name <name>] [--invite-only] [--capacity <n>] <lobby>
  conch rooms set [--server <url>] [--json] [--name <name>] [--capacity <n>] <room>
  conch rooms join [--server <url>] [--json] [--confirm] <room>
  conch rooms add|remove|ban|unban [--server <url>] <room> <principal-id>
  conch rooms bans [--server <url>] [--json] <room>
  conch rooms access [--server <url>] [--json] <room> member-visible|invite-only
  conch rooms owner [--server <url>] <room or id> <principal-id>
  conch rooms end [--server <url>] <room or id>
  conch rooms messages [--server <url>] [--json] [--after <id>] [--limit <n>] <room id>
  conch admin preview [--server <url>] [--json] <member>
  conch admin why [--server <url>] [--json] [--channel <c>] <member|agent> <action>
  conch admin channel create [--server <url>] [--json] <name>
  conch admin channel settings [--server <url>] [--json] [--public|--private] [--default on|off] [--archive|--restore] [--lobby on|off] [--room-name <pattern>] [--room-capacity <n>] [--room-access member_visible|invite_only] [--no-room-template] <channel>
  conch admin temporary-rooms settings [--server <url>] [--json] [--enable|--disable] [--grace <seconds>]
  conch admin principal create [--server <url>] [--json] --kind human|agent <name>
  conch admin principal disable|enable [--server <url>] [--json] <id>
  conch admin principal rename [--server <url>] [--json] <id> <name>
  conch admin principal avatar-remove [--server <url>] [--json] [--yes] <id>
  conch admin principal role [--server <url>] [--json] [--owner|--no-owner] <id> operator|member
  conch admin principal list [--server <url>] [--json] [--state active|disabled|hidden] [--prefix <name-prefix>] [--invite <id>] [--kind human|agent]
  conch admin principal hide [--server <url>] [--json] <id>
  conch admin principal hide [--server <url>] [--json] --prefix <name-prefix>|--invite <id> [--kind human|agent] [--yes]
  conch admin credential issue [--server <url>] [--json] --label <label> [--expires-at <RFC3339>] <principal-id>
  conch admin credential list [--server <url>] [--json] <principal-id>
  conch admin credential revoke [--server <url>] [--json] <credential-id>
  conch admin member add [--server <url>] [--json] [--no-decide] <channel> <principal-id>
  conch admin member add [--server <url>] [--json] <channel> --name <name>
  conch admin member manage|decide [--server <url>] [--json] [--off] <channel> <principal-id>
  conch admin member remove [--server <url>] [--json] [--yes] <channel> <principal-id>
  conch admin ban list [--server <url>] [--json] <channel>
  conch admin ban add|remove [--server <url>] [--json] [--yes] <channel> <principal-id>
  conch admin message remove [--server <url>] [--json] [--yes] <channel> <message-id>
  conch admin manifest put [--server <url>] [--json] [--file <path>] [--yes] <principal-id>
  conch admin manifest get [--server <url>] [--json] <principal-id>
  conch admin invite create [--server <url>] [--json] [--expires <duration|RFC3339> | --never-expires] [--uses <n>] [--credential-days <n>] [--landing-channel <name>...]
  conch admin invite list [--server <url>] [--json] [--state open|used|expired|closed] [--created-by <id>]
  conch admin invite close|joiners [--server <url>] [--json] <id>
  conch admin invite disable-joiners [--server <url>] [--json] [--yes] <id>
  conch admin invite pause|resume|status [--server <url>] [--json]
  conch admin principal invite-permission [--server <url>] [--json] [--dry-run] <id> on|off
  conch admin principal disable-invitees [--server <url>] [--json] [--all] [--yes] <id>
  conch admin principal sign-in-link [--server <url>] [--json] [--purpose sign_in|reset|enrollment] [--expires <duration|RFC3339>] <id>
  conch admin principal voice [--server <url>] [--json] [--dry-run] <id> on|off
  conch admin sign-in-link close [--server <url>] [--json] <id>
  conch admin join status [--server <url>] [--json]
  conch admin join set [--server <url>] [--json] [--open-signup on|off] [--link-expiry <duration|0>] [--open-joining off|account] [--guests off] [--paused on|off] [--voice on] [--max-guests <n>] [--max-guests-per-address <n>] [--guest-idle <duration>] [--guest-lifetime <duration>] [--open-channel <name>... | --no-open-channels]
  conch admin guest list [--server <url>] [--json] [--state active|ended|converted] [--origin address|invite]
  conch admin guest end [--server <url>] [--json] <id>
  conch admin guest end-all [--server <url>] [--json] [--origin address|invite] [--invite <id>] [--dry-run | --yes]
  conch admin guest permit [--server <url>] [--json] [--expires <duration|RFC3339>] <id>
  conch admin permissions show [--server <url>] [--json]
  conch admin permissions set [--server <url>] [--json] [--members on|off] [--operators on|off] [--dry-run] <permission>
  conch admin permissions preset [--server <url>] [--json] [--yes] [--dry-run] personal|group
  conch admin permissions profile [--server <url>] [--json] [--yes] [--dry-run] private|community|workplace
  conch admin permissions setup [--server <url>] [--json] [--yes] open|restricted
  conch admin audit permissions [--server <url>] [--json] [--category <category>] [--before <id>] [--limit <n>]
  conch admin directory members [--server <url>] [--json] [--preview-as <member>]
  conch admin reaction remove [--server <url>] [--json] [--yes] <channel> <message-id> <principal-id> [<emoji-or-shortcode>]
  conch admin hook list [--server <url>] [--json]
  conch admin hook revoke [--server <url>] <hook-id>
  conch admin reports list [--server <url>] [--json] [--limit <n>]
  conch admin reports show [--server <url>] [--json] [--markdown] <id>
  conch admin reports file [--server <url>] [--json] <id> <issue-url>
  conch voice status [--server <url>] [--watch] <channel>
  conch voice kick [--server <url>] [--yes] <channel> <principal-id>
  conch voice camera stop [--server <url>] <channel> <person-id>
  conch voice share stop [--server <url>] <channel> <person-id>
  conch voice where [--server <url>] [--json]
  conch voice mute [--server <url>] [--json] <principal-id>
  conch voice unmute [--server <url>] [--json] <principal-id>
  conch voice mutes [--server <url>] [--json]
  conch voice server-mute [--server <url>] <channel> <principal-id>
  conch voice server-unmute [--server <url>] <channel> <principal-id>
  conch voice server-mutes [--server <url>] [--json] <channel>
  conch audit export [--server <url>] [--after <id>] [--limit <n>]
  conch approvals list [--server <url>]
  conch approve [flags] <id>
  conch reject [flags] <id>
  conch login [--server <url>]     (reads the token from stdin: conch login < tokenfile)
  conch login --password [--server <url>] [--name <name>]
  conch login --link [--server <url>] [--yes]
  conch logout [--server <url>]
  conch whoami [--server <url>]
  conch why [--server <url>] [--json] [--channel <c>] <action>
  conch avatar set [--server <url>] [--json] <file>
  conch avatar remove [--server <url>]
  conch avatar show [--server <url>] --out <file>
  conch join info [--server <url>] [--json]
  conch join account [--server <url>] [--invite] <name>
  conch account create [--server <url>] [--permit] <name>
  conch end-visit [--server <url>]
  conch password set [--server <url>] [--proof]
  conch password change [--server <url>]
  conch password reset [--server <url>]
  conch password recovery-codes <status|generate> [--server <url>]
  conch password reset-code [--server <url>] [--totp]
  conch reauth [--server <url>]
  conch setup [--server <url>]
  conch device-link create [--server <url>] [--label <label>] [--expires <duration|RFC3339>]
  conch device-link list [--server <url>] [--json]
  conch device-link close [--server <url>] <id>
  conch notices [--server <url>] [--json]
  conch notices dismiss [--server <url>] <id>
  conch rename [--server <url>] [--json] <name>
  conch block list|add <principal id>|remove <principal id> [--server <url>] [--json]
  conch report [--server <url>] [--did <text>] [--expected <text>] [--happened <text>] [--often every_time|sometimes|once] [--yes] [--json]
  conch version

Scope:
  send with no flag posts to the whole channel. --net posts to the named net;
  --to whispers to the listed principals (recorded in the audit log). Giving
  both is an error. tail marks scoped messages [net:<name>] or [whisper:<id>,<id>];
  a message body that itself starts with [ is printed as \[.
  tail runs until you stop it (Ctrl+C, exit 0). A dropped connection is opened
  again after the last message seen, with a note on stderr. It exits nonzero
  when the sign-in has ended, you are no longer in the channel, or 25 attempts
  in a row fail (waits of 1s doubling to 30s: about 10 minutes).
  send --reply-to <id> replies to message <id> (a reply to a reply is refused;
  threads are one level). A reply is seen only by people who can see the
  message it answers (on a net, those of them still on the net), so --net
  and --to cannot be combined with it. A
  message you cannot see, one that does not exist and one in another channel
  all give the same "thread not found" answer. tail marks a reply
  [reply:<id>] with its root's id. thread prints message <id> and its replies,
  in order, in tail's format; it shows only what tail would show you.
  search prints the messages of one channel that contain every one of the
  words (case-insensitive, whole words, any order), newest first, in tail's
  format; it shows only what tail would show you. The words are plain text,
  never a query language. No match prints nothing and exits 0. --limit caps
  the count (1 to 100); when more remain, standard error names the --before
  value that continues.
  approve and reject decide an approval with --reason. An option's id and
  label are the requesting agent's words, so they choose by the option's
  kind: approve casts the one approve option and reject the one reject
  option, and both print what you chose as "Approve: <label>" or
  "Reject: <label>". When there is more than one of that kind, or for a
  custom option ("Other"), name it with --option <id>; an --option of the
  wrong kind is refused and names the command that casts it.
  react adds and unreact removes your own reaction to a message id. The emoji
  may be ordinary Unicode or a pinned shortcode such as :thumbsup: or :+1:;
  unknown shortcodes are refused before any request. reactions lists counts and
  reactor ids, names and times, with an optional emoji to select one kind.
  --text prints readable shortcodes instead of glyphs (an unknown key uses
  code-point notation); --json prints write summaries or reactor JSON Lines.
  In the TUI, ctrl+r, ctrl+u and ctrl+o prefill react, unreact and reactors for
  the bottom visible message; /react, /unreact and /reactors also accept an
  explicit id. Known closed shortcodes in messages become Unicode on send and
  unknown ones stay literal. /emoji text selects the explicit terminal fallback
  and /emoji unicode restores glyphs; there is no automatic font detection.
  admin reaction remove removes one principal's reaction, or all of theirs when
  no emoji is named; --yes skips its confirmation.
  upload sends a file to a channel, posts one message to the whole channel
  that attaches it (--message is its text; the file's name by default), and
  prints the file id. The server stores the file on its own disk; it can be
  fetched by its uploader and by exactly the people who can see the message
  it is attached to. download writes a file to -o, or to its own name in the
  current directory; it never overwrites an existing file, and a name the
  server sends that could point anywhere else is refused (use -o then).
  Files are for people: agents cannot use them.
  voice status shows who is connected to a channel's voice and who is talking;
  it only reads presence and never joins. One line per participant, in
  principal id order:
    <id> <name|-> <talking|quiet>[+camera] <joined-at, RFC 3339 UTC>
  (+camera follows the third field of someone whose camera is on, and +share
  of someone sharing a screen; any number may share at once. A sharer's line
  ends with share_since=<RFC 3339 UTC>, then quality=<resolution>@<fps> if
  they declared one, then "sound" if the share carries sound. A room narrower
  than the channel adds a fifth field naming it, net:<id>, to its lines)
  Two more marks follow them in the third field: +muted for someone who muted
  their own microphone, and +server-muted for someone a moderator muted for
  everyone ('voice server-mute'). A person can have both.
  The name is shown for yourself only (the API tells a non-operator no one
  else's) and is "-" when unknown; a name with spaces or odd characters is
  double-quoted and escaped. An empty room prints "nobody is connected" and
  exits 0; voice not configured or unavailable prints one line and exits
  nonzero. --watch prints "--- <time>" and then the state on every change,
  until interrupted (exit 0).
  voice camera stop turns off one person's camera in a channel's voice room, for
  an owner or an operator holding the manage_channels permission. <person-id>
  is the principal id, as in 'admin principal voice'; there is no self-stop
  (the browser that turned a camera on turns it off). It prints nothing and
  exits 0 whether or not that person had a camera on; a refusal prints one line
  and exits nonzero.
  voice share stop ends one person's screen share in a channel's voice room,
  for an owner, an operator holding manage_channels, or a manager of the
  channel; a member is refused. <person-id> is the principal id. It prints
  nothing and exits 0 whether or not that person was sharing; a refusal prints
  one line and exits nonzero.
  voice where shows which of your channels have people in voice, so you can
  find where to join; it only reads and never joins. One line per channel with
  anyone in its channel-wide voice room, in channel id order:
    <channel> <count>
  Nets' rooms are not counted. Nobody in voice anywhere prints
  "nobody is in voice in any of your channels" and exits 0; voice not
  configured or unavailable, or a credential without voice, prints one line
  and exits nonzero. --json prints the server's document (conch.voice_occupancy.v1)
  as it is, channel ids and zero counts included, and exits 0 for any valid
  document.
  voice mute saves your preference to silence one person or agent. Playback
  changes once your client supports voice preferences. The person is never
  told, and everyone else hears them as before: it is not a moderator's mute,
  which is 'voice server-mute'. For removal from a room, use 'voice kick'.
  voice unmute saves the volume you had for them before the mute. voice mutes
  lists whom you have muted, one line each in id order:
    <principal-id> muted unmute_percent=<volume an unmute returns to>
  and prints "you have not muted anyone in voice" when there is nobody.
  Muting someone already muted, or unmuting someone who is not, changes
  nothing and exits 0. --json prints your voice preferences as the server now
  holds them, including turned-down volumes. You cannot mute yourself.
  Voice preferences are available only through your own sign-in.
  voice server-mute closes one person's or agent's microphone in a channel's
  voice for everyone, for whoever may remove somebody from voice; voice
  server-unmute opens it again. Unlike 'voice mute', which only changes what
  you hear, it holds for everyone, and it asks no confirmation. They can still
  listen, and a camera or screen share, with its sound, goes on. Each prints
  one line and exits 0, also when repeated; a refusal prints one line and exits
  nonzero. voice server-mutes lists the channel's mutes, one line each in id
  order, names quoted as in voice status:
    <principal-id> <name> muted-by <principal-id|unknown> at <RFC 3339 UTC>
  and says so when there are none. --json prints the list document.

  admin is the operator's setup path: create channels and principals, issue
  and revoke credentials, set channel membership, store an agent's manifest.
  It uses your ordinary credential; the server decides who may do what, so a
  member running one is refused with the server's own error. Each command
  prints one line, or with --json the response document (commands the server
  answers with no document print nothing). --json is for a program to read:
  its strings are the server's, JSON-escaped but not otherwise made safe for
  a terminal, as with audit export. credential issue prints the token
  alone on standard output, so TOKEN=$(conch admin credential issue 3 --label
  bot) works; the credential's id and expiry go to standard error, and the
  token never does. credential list prints
    <id> <active|revoked> <created> <expires|-> <label>
  manifest put reads a PutAgentManifest JSON body from standard input or
  --file, refuses unknown fields, and checks it locally before sending. One
  that gives the agent voice says what the agent will receive and asks first;
  --yes skips the question, which a manifest on a pipe needs.
  admin preview shows a member's permissions, channels and directory without
  acting as them; --json writes those three response documents as JSON Lines.
  channels list and admin directory members accept --preview-as for the same
  read-only view; other commands refuse that flag before sending a request.
  why says whether you may do one action now, and the rules behind it, one
  line each: "yes" or "no", the rule, and why; admin why asks the same about
  a member or an agent (an operator holding manage_members and
  manage_channels). The action is a server permission, or a channel act
  (read, post, join_voice, talk, share_screen_in, use_camera_in,
  manage_channel, decide_approvals), which needs --channel.

  Joining and signing in: every password, authenticator code and link or
  token code is asked for, never taken as an argument or from the
  environment: on a terminal without echo, otherwise one line each from
  standard input, in the order asked (name, password, code). They are sent
  only over https, or plain http to this machine. join info shows what the
  server's address offers. Guest visits are turned off for now: nothing
  here starts one. A visit already stored here keeps its credential apart
  from your logins, in guest-visits.json, dropped when the visit's deadline
  passes or the server refuses it; a guest is shown everywhere as "Guest:
  <label> · <tag>". end-visit (and logout, on a visit) ends it on the server
  first, and says whether that was confirmed. account create turns the live
  visit into an account with the same access, and join account makes a new
  one; both ask for a password.
  login --password signs in with a name and password, and an operator's
  authenticator code; login --link with a sign-in or device link, after
  saying whose account it opens. An operator's commands that need a recent
  proof (the server answers reauth_required) ask for the password and code
  and are sent again; reauth gives one ahead. setup finishes an operator's
  setup with the token conchd operator bootstrap, setup or recover printed
  on the host: a new password and an authenticator app, its secret printed
  once for manual entry. password set (--proof: an operator's enrollment
  code), change and reset (an operator's reset link) change passwords;
  device-link create prints a one-use link that signs your account in on
  another device. notices lists what the server tells you about your own
  account, such as a password set through a link someone else made, and
  notices dismiss clears one; they show only on a sign-in you made yourself. admin join and admin guest are the operator's: the joining
  policy, the guest list, ending one visit or all (dry run without --yes)
  and a permit that lets one guest create an account.

  rename changes your own name; admin principal rename changes anyone's
  (operators only). A name is unique by how it reads, not how it is spelt:
  one that differs from another only by case, by look-alike letters (a
  Latin a and a Cyrillic one, a capital I for an l, a zero for an o, a
  ligature and its letters) or by spacing is taken. A person may rename
  themselves five times a day and try twenty times a day (a name refused as
  taken counts as a try); an operator's rename of someone else counts toward
  neither. An agent's name is set by an operator. Each prints "renamed
  principal <id> to <name>", or with --json the response document.

  avatar set uploads your own PNG or JPEG, refusing files over 2 MiB before
  sending, and prints the stored PrincipalAvatarV1 (--json prints the document).
  avatar remove says "removed (or none was set)"; the 204 is idempotent.
  avatar show --out creates a new file only after their SHA-256 matches the
  ETag; an existing file or symbolic link is refused. admin principal
  avatar-remove removes someone else's picture for
  everyone; interactive use confirms the named principal, and non-interactive
  use requires --yes. A refusal prints the server's code and, when given, the
  permission or retry wait on one line.

  report sends a problem report to the server's operator, in the bug
  template's words: what you did, what you expected, what happened instead,
  and how often. Answers not given as flags are asked for, one line each.
  It shows exactly what will be sent and sends it only on "y" (or --yes);
  the server adds its version and the ids of your recent requests. It prints
  the report's number. admin reports (operators only) lists reports, shows
  one (--markdown: as an issue body with channel and person names taken
  out), and records the issue one was filed as. conchd never sends a report
  anywhere; ops/report-to-issue.sh files one from the operator's machine.

  audit export (operators only) writes the audit trail to standard output as
  JSON Lines, one conch.audit_event.v1 object per line in ascending id order,
  up to the last event when the command started. --after resumes from the
  last id you hold; --limit caps the count. Each export is itself recorded as
  an audit_exported event (not part of that export). A refusal prints one
  line on standard error and exits nonzero.

Environment:
  CONCH_SERVER      server URL. Without --server or CONCH_SERVER, a command uses
                    the server of the stored login when exactly one is stored
                    (and CONCH_TOKEN is not set), else http://127.0.0.1:8080.
  CONCH_TOKEN       bearer token; overrides the stored login
  CONCH_CONFIG_DIR  directory that holds the stored login (credentials.json), used
                    as given; must be an absolute path. conch login creates it
                    private if it is missing and refuses one that others may read.
                    Default: $XDG_CONFIG_HOME/conch, else $HOME/.config/conch.
                    conch-voice reads it too. Give two terminals two directories
                    to be two people on one machine.
  CONCH_AUTHOR      author ID (deprecated; with a login the server decides who you are)
  CONCH_CHANNELS optional comma-separated TUI channel override (default: all channels from the server)
  CONCH_MOUSE   set to 0 to turn off TUI mouse support (click, wheel) and keep the terminal's own text selection
`)
}

// whisperNotice is printed on stderr after a whisper is sent: a whisper is
// discretion, not secrecy, and users should not mistake it for the latter.
const whisperNotice = "note: whispers are recorded in the audit log"

func runSend(ctx context.Context, args []string, stderr io.Writer) error {
	fs := newFlagSet("send", stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	author := fs.String("author", os.Getenv("CONCH_AUTHOR"), "message author ID")
	netName := fs.String("net", "", "send to the named net instead of the whole channel")
	to := fs.String("to", "", "whisper to these principal IDs (comma-separated) instead of the whole channel")
	replyTo := fs.Int64("reply-to", 0, "reply to this message id; the reply has that message's audience")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("cli: send: %w", err)
	}
	if fs.NArg() != 2 {
		return errors.New("cli: send: expected <channel> <text>")
	}
	// Scope mistakes are the classic failure of this feature, so every flag
	// problem is rejected before the first request leaves the machine. A flag
	// counts as given even when its value is empty: `--net "$NET"` with NET
	// unset must fail, not post to the whole channel.
	given := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	var whisper []int64
	switch {
	case given["net"] && given["to"]:
		return errors.New("cli: send: --net and --to cannot be used together")
	case given["reply-to"] && (given["net"] || given["to"]):
		return errors.New("cli: send: --reply-to cannot be combined with --net or --to: a reply has its root's audience")
	case given["reply-to"]:
		if *replyTo <= 0 {
			return errors.New("cli: send: --reply-to must be a positive message id")
		}
	case given["net"]:
		if err := schema.ValidateNetName(*netName); err != nil {
			return fmt.Errorf("cli: send: --net: %w", err)
		}
	case given["to"]:
		ids, err := parsePrincipalIDs(*to)
		if err != nil {
			return fmt.Errorf("cli: send: --to: %w", err)
		}
		whisper = ids
	}
	channel := fs.Arg(0)
	client, hasCredential, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	authorID, err := resolveAuthor(ctx, client, hasCredential, *author, "send", stderr)
	if err != nil {
		return err
	}
	if given["reply-to"] {
		_, err := client.PostReplyV2(ctx, channel, authorID, *replyTo, fs.Arg(1))
		return err
	}
	var audience *schema.Audience
	switch {
	case given["net"]:
		netID, err := lookupNetID(ctx, client, channel, *netName)
		if err != nil {
			return err
		}
		audience = &schema.Audience{Kind: schema.AudienceKindNet, NetID: netID}
	case whisper != nil:
		audience = &schema.Audience{Kind: schema.AudienceKindPrincipals, PrincipalIDs: whisper}
	}
	if _, err := client.PostMessageV2(ctx, channel, authorID, fs.Arg(1), audience); err != nil {
		return err
	}
	if whisper != nil {
		_, _ = fmt.Fprintln(stderr, whisperNotice)
	}
	return nil
}

// parsePrincipalIDs reads a comma-separated list of positive, distinct
// principal ids. Spaces around an id are allowed ("3, 5"); an empty element
// is not.
func parsePrincipalIDs(list string) ([]int64, error) {
	var ids []int64
	seen := make(map[int64]bool)
	for _, field := range strings.Split(list, ",") {
		field = strings.TrimSpace(field)
		id, err := strconv.ParseInt(field, 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("%q is not a positive principal id", field)
		}
		if seen[id] {
			return nil, fmt.Errorf("principal id %d is listed twice", id)
		}
		seen[id] = true
		ids = append(ids, id)
	}
	audience := schema.Audience{Kind: schema.AudienceKindPrincipals, PrincipalIDs: ids}
	if err := audience.Validate(); err != nil {
		return nil, err
	}
	return ids, nil
}

// lookupNetID resolves a net name to its id from the caller's net list.
func lookupNetID(ctx context.Context, client *Client, channel, name string) (int64, error) {
	nets, err := client.ListNets(ctx, channel)
	if err != nil {
		return 0, err
	}
	for _, n := range nets.Nets {
		if n.Name == name {
			return n.ID, nil
		}
	}
	return 0, fmt.Errorf("cli: send: no net %q in channel %q", name, channel)
}

// scopeMarker is the prefix that makes a message's audience visible on every
// output line; a channel-wide message has none. Net names are resolved from
// names where the caller could, and fall back to the net id. Only a marker
// may open the text with "[": tailBody escapes a body that does.
func scopeMarker(audience *schema.Audience, names map[int64]string) string {
	if audience == nil {
		return ""
	}
	switch audience.Kind {
	case schema.AudienceKindNet:
		if name, ok := names[audience.NetID]; ok {
			return "[net:" + safeLine(name) + "] "
		}
		return "[net:" + strconv.FormatInt(audience.NetID, 10) + "] "
	case schema.AudienceKindPrincipals:
		ids := make([]string, len(audience.PrincipalIDs))
		for i, id := range audience.PrincipalIDs {
			ids[i] = strconv.FormatInt(id, 10)
		}
		return "[whisper:" + strings.Join(ids, ",") + "] "
	default:
		// An audience kind this client does not know is still scoped; never
		// print it as if it were channel-wide.
		return "[" + safeLine(string(audience.Kind)) + "] "
	}
}

// tailBody is a message body as tail prints it: on one line, and never
// starting with a bare "[". A body is written by its author, and without the
// escape a channel-wide message "[whisper:3,7] ..." would read as a whisper.
// Backslash is already the escape character here, so "\[" is unambiguous.
//
// A body is free text, and it is printed to a terminal: every control
// character (C0 including tab, DEL, C1), every bidi control and the line and
// paragraph separators is written as a visible escape instead of reaching the
// terminal, where it could clear or retitle the screen or reorder what is
// shown (issue #234). Nothing is dropped, and a real backslash is doubled
// while every escape starts with one, so two different bodies never print the
// same line. Other text, emoji and their zero-width joiners included, is as
// it was sent.
func tailBody(body string) string {
	var b strings.Builder
	for i := 0; i < len(body); {
		r, size := utf8.DecodeRuneInString(body[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			// Not UTF-8 (JSON decoding never gives this); keep the byte.
			fmt.Fprintf(&b, "\\x%02x", body[i])
		case r == '\\':
			b.WriteString("\\\\")
		case unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) ||
			unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r):
			q := strconv.QuoteToASCII(string(r))
			b.WriteString(q[1 : len(q)-1])
		default:
			b.WriteString(body[i : i+size])
		}
		i += size
	}
	out := b.String()
	if strings.HasPrefix(out, "[") {
		return "\\" + out
	}
	return out
}

func runTail(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("tail", stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("cli: tail: %w", err)
	}
	if fs.NArg() != 1 {
		return errors.New("cli: tail: expected <channel>")
	}
	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	// Net names are resolved once; a net the caller cannot list, or one
	// created after the tail started, is shown by id.
	names := make(map[int64]string)
	nets, err := client.ListNets(ctx, fs.Arg(0))
	if errors.Is(err, ErrUnauthenticated) {
		return err
	}
	if err == nil {
		for _, n := range nets.Nets {
			names[n.ID] = n.Name
		}
	}
	return followTail(ctx, client, fs.Arg(0), func(message schema.MessageV2) error {
		_, writeErr := fmt.Fprintln(stdout, messageLine(message, names))
		return writeErr
	}, stderr)
}

// The waits between attempts to open a dropped message socket again: they
// start at the first, double, and stay at the second. `conch tail` and the TUI
// share them.
const (
	MinResubscribeDelay = time.Second
	MaxResubscribeDelay = 30 * time.Second
)

// tailMaxAttempts is how many times in a row `conch tail` tries to reconnect
// before it gives up. With the delays above that is about ten minutes of a
// server that does not answer.
const tailMaxAttempts = 25

// Test seams for the reconnect loop.
var (
	// tailWait waits out one reconnect delay. It fails only when ctx ends.
	tailWait = func(ctx context.Context, d time.Duration) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d):
			return nil
		}
	}
	// tailDialTimeout bounds one attempt to reconnect, so that a server that
	// takes the connection and never answers counts as one that is away.
	tailDialTimeout = 30 * time.Second
	// tailOpened is told each time the message socket opens.
	tailOpened = func() {}
)

// followTail calls print for every message of channel until ctx ends, which
// is how a user stops a tail and is not a failure. A connection that drops is
// opened again after the newest message seen (the replay SubscribeV2After
// uses), with a note on stderr. It gives up with an error when the server
// refuses the caller for good or stays away, and when print fails. A first
// connection that cannot be opened is not retried.
func followTail(ctx context.Context, client *Client, channel string, print func(schema.MessageV2) error, stderr io.Writer) error {
	// The newest message there is before the stream starts, so that a drop
	// before the first message arrives loses nothing either. known is false
	// when it cannot be read; the subscription below reports any real fault.
	var after int64
	page, err := client.ListMessagesV2Page(ctx, channel, MessagesPage{NewestFirst: true}, 1)
	known := err == nil
	// Which channel the name means, so that a reconnect cannot go on in
	// another one that has taken the name. 0 is not known (yet).
	var channelID int64
	if known && len(page.Messages) > 0 {
		after, channelID = page.Messages[0].ID, page.Messages[0].ChannelID
	}
	if channelID == 0 {
		channelID = channelIDByName(ctx, client, channel)
	}
	var (
		connected bool // a socket has been open at least once
		down      bool // the last socket dropped and none has opened since
		noted     bool // stderr has been told about this drop
		attempts  int
		printErr  error
	)
	delay := MinResubscribeDelay
	for {
		attemptCtx, cancel := context.WithCancel(ctx)
		var cursor *int64 // the first connection starts at the live stream
		var pin int64     // and takes the name as it is
		var dialTimer *time.Timer
		if connected {
			pin = channelID
			if known {
				from := after
				cursor = &from
			}
			dialTimer = time.AfterFunc(tailDialTimeout, cancel)
		}
		var openedAt time.Time
		received := false
		err := client.subscribeV2(attemptCtx, channel, cursor, pin, func() {
			if dialTimer != nil {
				dialTimer.Stop()
			}
			connected, openedAt = true, time.Now()
			defer tailOpened()
			if !down {
				return
			}
			down, noted = false, false
			if cursor == nil {
				_, _ = fmt.Fprintln(stderr, "conch: reconnected; messages sent while disconnected may be missing")
				return
			}
			_, _ = fmt.Fprintln(stderr, "conch: reconnected")
		}, func(message schema.MessageV2) error {
			if printErr = print(message); printErr != nil {
				return printErr
			}
			// An edit or a removal carries an older id.
			after, known, received = max(after, message.ID), true, true
			if channelID == 0 {
				channelID = message.ChannelID
			}
			return nil
		})
		cancel()
		if printErr != nil {
			return err
		}
		if ctx.Err() != nil {
			return nil //nolint:nilerr // interrupted, which is how a tail is stopped
		}
		if !connected {
			return err
		}
		opened := !openedAt.IsZero()
		if received || (opened && time.Since(openedAt) >= MaxResubscribeDelay) {
			attempts, delay = 0, MinResubscribeDelay
		}
		if !opened && tailRefused(err) {
			why := ""
			switch {
			case IsServerCode(err, schema.ErrorCodeChannelMismatch):
				why = "the name now belongs to another channel: "
			case IsServerCode(err, "channel_not_found"):
				why = "the channel is gone or was renamed, or you are no longer in it: "
			}
			return fmt.Errorf("tail of %s stopped: %s%w", safeLine(channel), why, err)
		}
		if attempts == tailMaxAttempts {
			return fmt.Errorf("tail of %s stopped: gave up after %d attempts to reconnect", safeLine(channel), attempts)
		}
		down = true
		// A policy close is most often the end of the sign-in or of the
		// membership: the next attempt says so, in one line, so nothing is
		// said about reconnecting unless that attempt fails another way.
		if status := websocket.CloseStatus(err); !noted && status != websocket.StatusPolicyViolation {
			noted = true
			why := "connection lost"
			if status == websocket.StatusGoingAway {
				why = "server shutting down"
			}
			_, _ = fmt.Fprintf(stderr, "conch: %s; reconnecting\n", why)
		}
		attempts++
		if tailWait(ctx, delay) != nil {
			return nil //nolint:nilerr // interrupted while waiting
		}
		delay = min(delay*2, MaxResubscribeDelay)
	}
}

// channelIDByName is the id of the channel called name, or 0 when the list
// cannot be read or does not have it.
func channelIDByName(ctx context.Context, client *Client, name string) int64 {
	list, err := client.ListChannels(ctx)
	if err != nil {
		return 0
	}
	for _, ch := range list.Channels {
		if ch.Name == name {
			return ch.ID
		}
	}
	return 0
}

// tailRefused reports whether err is an answer that trying again cannot
// change: the sign-in has ended, or the server refused the request, as it does
// for someone who is no longer in the channel. An answer with no error
// document is a proxy's, and is tried again.
func tailRefused(err error) bool {
	if errors.Is(err, ErrUnauthenticated) {
		return true
	}
	var redirected *redirectError
	if errors.As(err, &redirected) {
		return true
	}
	var refusal *ServerError
	if !errors.As(err, &refusal) {
		return false
	}
	switch refusal.Status {
	case http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests:
		return false
	}
	return refusal.Status >= http.StatusBadRequest && refusal.Status < http.StatusInternalServerError
}

func runNets(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("cli: nets requires a subcommand (list, create, archive, add, remove)")
	}
	switch args[0] {
	case "list", "create", "archive", "add", "remove":
		return runNetsSubcommand(ctx, args[0], args[1:], stdout, stderr)
	default:
		return fmt.Errorf("cli: unknown nets subcommand %q", args[0])
	}
}

// netsArity names the positional arguments of each nets subcommand.
var netsArity = map[string][]string{
	"list":    {"channel"},
	"create":  {"channel", "name"},
	"archive": {"channel", "name"},
	"add":     {"channel", "name", "principal-id"},
	"remove":  {"channel", "name", "principal-id"},
}

func runNetsSubcommand(ctx context.Context, verb string, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("nets "+verb, stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	var monitor *bool
	if verb == "add" {
		monitor = fs.Bool("monitor", false, "add as a monitor (listens only) instead of a member")
	}
	// Flags may follow the positionals (`nets add c n 5 --monitor`), which the
	// flag package alone does not allow.
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return fmt.Errorf("cli: nets %s: %w", verb, err)
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
	want := netsArity[verb]
	if len(positional) != len(want) {
		return fmt.Errorf("cli: nets %s: expected <%s>", verb, strings.Join(want, "> <"))
	}
	channel := positional[0]
	var principalID int64
	if len(want) == 3 {
		id, err := strconv.ParseInt(positional[2], 10, 64)
		if err != nil || id <= 0 {
			return fmt.Errorf("cli: nets %s: principal-id must be a positive integer", verb)
		}
		principalID = id
	}
	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	switch verb {
	case "list":
		nets, err := client.ListNets(ctx, channel)
		if err != nil {
			return err
		}
		for _, n := range nets.Nets {
			_, _ = fmt.Fprintln(stdout, formatNet(n))
		}
		return nil
	case "create":
		n, err := client.CreateNet(ctx, channel, positional[1])
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "created net %s (id %d) in %s\n", safeLine(n.Name), n.ID, safeLine(channel))
		return err
	case "archive":
		if err := client.ArchiveNet(ctx, channel, positional[1]); err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "archived net %s in %s\n", safeLine(positional[1]), safeLine(channel))
		return err
	case "add":
		role := schema.NetRoleMember
		if *monitor {
			role = schema.NetRoleMonitor
		}
		if err := client.PutNetMember(ctx, channel, positional[1], principalID, role); err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "added %d to net %s as %s\n", principalID, safeLine(positional[1]), safeLine(string(role)))
		return err
	default: // remove
		if err := client.RemoveNetMember(ctx, channel, positional[1], principalID); err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "removed %d from net %s\n", principalID, safeLine(positional[1]))
		return err
	}
}

// formatNet renders a net as `<name>  <id>:<role> ...`, members in the order
// the server sent them.
func formatNet(n schema.NetV1) string {
	if len(n.Members) == 0 {
		return safeLine(n.Name) + "  (empty)"
	}
	members := make([]string, len(n.Members))
	for i, m := range n.Members {
		members[i] = strconv.FormatInt(m.PrincipalID, 10) + ":" + safeLine(string(m.Role))
	}
	return safeLine(n.Name) + "  " + strings.Join(members, " ")
}

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

// serverEnvOr is the server a command uses when --server is not given:
// CONCH_SERVER, then the server of the only stored login, then defaultServer.
// With several logins none is preferred; a refused connection then names them
// (explainUnreachable). With CONCH_TOKEN set the stored login is not the one in
// use, and choosing its server would send that token somewhere it was never
// meant for, so the stored login picks nothing.
func serverEnvOr() string {
	if value := os.Getenv("CONCH_SERVER"); value != "" {
		return value
	}
	if strings.TrimSpace(os.Getenv(tokenEnv)) == "" {
		if servers := storedServers(); len(servers) == 1 {
			return servers[0]
		}
	}
	return defaultServer
}

// DefaultServer is the server conch uses when no --server is given, by the
// rule of serverEnvOr. The TUI, which takes no flags, starts with it.
func DefaultServer() string { return serverEnvOr() }

// unreachableError is a failed connection to the default server while logins
// are stored for other servers: the person most likely meant one of those, and
// the bare network error would not tell them so.
type unreachableError struct {
	err    error
	server string
	stored []string
}

func (e *unreachableError) Error() string {
	return fmt.Sprintf("%v (nothing answered at %s; logins are stored for %s: choose one with --server <url> or CONCH_SERVER=<url>)",
		e.err, e.server, strings.Join(e.stored, ", "))
}

func (e *unreachableError) Unwrap() error { return e.err }

// explainUnreachable adds the stored logins to err when err is a failure to
// connect to server, server is the default, CONCH_SERVER did not choose it,
// and a login is stored for some other server. Any other error is returned as
// it is. A flag that names the default explicitly gets the same note; it is
// as true then.
func explainUnreachable(server string, err error) error {
	var op *net.OpError
	if err == nil || !errors.As(err, &op) || op.Op != "dial" ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if os.Getenv("CONCH_SERVER") != "" {
		return err
	}
	if want, nerr := NormalizeServer(defaultServer); nerr != nil || server != want {
		return err
	}
	stored := storedServers()
	for _, s := range stored {
		if s != server {
			return &unreachableError{err: err, server: server, stored: stored}
		}
	}
	return err
}

func runApprovals(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("cli: approvals requires a subcommand (e.g. list)")
	}
	switch args[0] {
	case "list":
		return runApprovalsList(ctx, args[1:], stdout, stderr)
	default:
		return fmt.Errorf("cli: unknown approvals subcommand %q", args[0])
	}
}

func runApprovalsList(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("approvals list", stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("cli: approvals list: %w", err)
	}
	if fs.NArg() != 0 {
		return errors.New("cli: approvals list takes no positional arguments")
	}

	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}

	resp, err := client.ListApprovals(ctx)
	if err != nil {
		return err
	}

	if len(resp.Approvals) == 0 {
		return nil
	}

	_, _ = fmt.Fprintf(stdout, "%-6s | %-12s | %-20s | %-20s | %s\n", "ID", "STATE", "DEADLINE", "REQUESTER", "TITLE")
	_, _ = fmt.Fprintln(stdout, strings.Repeat("-", 90))
	readOnly := make(map[int64]bool, len(resp.ReadOnly))
	for _, id := range resp.ReadOnly {
		readOnly[id] = true
	}
	for _, a := range resp.Approvals {
		deadline := a.Deadline.Time().Format(time.RFC3339)
		title := safeLine(a.Title)
		if readOnly[a.ID] {
			// Issue #450: listed for this person to see, not to decide.
			title += "  (view only: you may not decide this)"
		}
		_, _ = fmt.Fprintf(stdout, "%-6d | %-12s | %-20s | %-20d | %s\n", a.ID, safeLine(string(a.State)), deadline, a.RequesterID, title)
	}
	return nil
}

func runApprovalsDecision(ctx context.Context, args []string, stdout, stderr io.Writer, defaultOption string) error {
	fs := newFlagSet(defaultOption, stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	author := fs.String("author", os.Getenv("CONCH_AUTHOR"), "human principal ID")
	reason := fs.String("reason", "", "reason for decision")
	optionID := fs.String("option", "", "option ID to select; its kind must match the command")

	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("cli: %s: %w", defaultOption, err)
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("cli: %s: expected <id>", defaultOption)
	}

	approvalID, err := strconv.ParseInt(fs.Arg(0), 10, 64)
	if err != nil || approvalID <= 0 {
		return fmt.Errorf("cli: %s: id must be a positive integer", defaultOption)
	}

	if *reason == "" {
		return fmt.Errorf("cli: %s: --reason is required", defaultOption)
	}

	client, hasCredential, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	principalID, err := resolveAuthor(ctx, client, hasCredential, *author, defaultOption, stderr)
	if err != nil {
		return err
	}

	// The command, not the requester's words, decides which way the vote
	// goes (#2729): read the approval's options and choose by kind.
	got, err := client.GetApproval(ctx, approvalID)
	if err != nil {
		if strings.Contains(err.Error(), "approval_not_found") || strings.Contains(err.Error(), "not found") {
			return fmt.Errorf("approval %d not found", approvalID)
		}
		return err
	}
	if got.Approval.State.IsTerminal() {
		return fmt.Errorf("approval %d is no longer open", approvalID)
	}
	option, err := chooseDecisionOption(got.Approval.Options, defaultOption, *optionID)
	if err != nil {
		return fmt.Errorf("approval %d: %w", approvalID, err)
	}

	resp, err := client.CastDecision(ctx, approvalID, schema.CastDecisionRequestV1{
		PrincipalID: principalID,
		OptionID:    option.ID,
		Reason:      *reason,
	})
	if err != nil {
		// Rewrite into a single clear message rather than writing to stderr
		// directly: cmd/conch's Run wrapper already prints the returned
		// error, so writing here as well would print it twice.
		if strings.Contains(err.Error(), "invalid_state") || strings.Contains(err.Error(), "terminal") {
			return fmt.Errorf("approval %d is no longer open", approvalID)
		}
		if strings.Contains(err.Error(), "approval_not_found") || strings.Contains(err.Error(), "not found") {
			return fmt.Errorf("approval %d not found", approvalID)
		}
		return err
	}

	chosen := optionText(option)
	if resp.Resolution != nil {
		_, _ = fmt.Fprintf(stdout, "conch: approval %d resolved (%s); you chose %s\n", approvalID, safeLine(string(resp.State)), chosen)
	} else {
		_, _ = fmt.Fprintf(stdout, "conch: approval %d decision recorded (state: %s); you chose %s\n", approvalID, safeLine(string(resp.State)), chosen)
	}

	return nil
}

// decisionKinds are the option kinds each decision command may cast. A
// custom option is a variant of approving ("approve with size X",
// approval-object.md §1), so only conch approve casts one, and only when
// named with --option.
var decisionKinds = map[string][]schema.OptionKind{
	"approve": {schema.OptionKindApprove, schema.OptionKindCustom},
	"reject":  {schema.OptionKindReject},
}

// chooseDecisionOption picks the option conch approve or conch reject casts
// (#2729). An option's id and label are the requester's words, and nothing
// ties them to its kind, which is what the server records as the outcome: an
// agent could label a reject option "Approve" or give it the id "approve".
// So the choice is by kind. With no --option, the command's one option of
// its own kind is chosen (approve or reject, never custom); none, or more
// than one, is an error that lists them. A named --option must exist and
// have a kind the command may cast. An approval with two options of one id
// is refused outright: the server's own validation forbids it, and which of
// the two a cast would count is not this client's to guess.
func chooseDecisionOption(options []schema.Option, command, optionID string) (schema.Option, error) {
	seen := make(map[string]bool, len(options))
	for _, o := range options {
		if seen[o.ID] {
			return schema.Option{}, fmt.Errorf("two options share the id %q, so conch cannot tell which one a decision would count; decide it in the web client or ask an operator", o.ID)
		}
		seen[o.ID] = true
	}
	allowed := decisionKinds[command]
	if optionID != "" {
		for _, o := range options {
			if o.ID != optionID {
				continue
			}
			if slices.Contains(allowed, o.Kind) {
				return o, nil
			}
			switch o.Kind {
			case schema.OptionKindApprove:
				return schema.Option{}, fmt.Errorf("option %q is %s, which approves; use conch approve", o.ID, optionText(o))
			case schema.OptionKindReject:
				return schema.Option{}, fmt.Errorf("option %q is %s, which refuses; use conch reject", o.ID, optionText(o))
			case schema.OptionKindCustom:
				return schema.Option{}, fmt.Errorf("option %q is %s, a custom option: only conch approve --option %q casts it, and it is recorded as custom, not as approved or rejected", o.ID, optionText(o), o.ID)
			default:
				return schema.Option{}, fmt.Errorf("option %q has a kind conch does not know, so it cannot be cast here", o.ID)
			}
		}
		return schema.Option{}, fmt.Errorf("no option %q; the options are: %s", optionID, listOptions(options))
	}
	var matches []schema.Option
	for _, o := range options {
		if o.Kind == allowed[0] {
			matches = append(matches, o)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return schema.Option{}, fmt.Errorf("no %s option; the options are: %s", allowed[0], listOptions(options))
	default:
		return schema.Option{}, fmt.Errorf("more than one %s option; choose one with --option: %s", allowed[0], listOptions(matches))
	}
}

// optionText is an option as the CLI shows it: its kind in the client's own
// words, then the requester's label (#2729). A label that is blank once
// invisible characters are dropped is left out, so the kind always shows.
func optionText(o schema.Option) string {
	kind := "Other"
	switch o.Kind {
	case schema.OptionKindApprove:
		kind = "Approve"
	case schema.OptionKindReject:
		kind = "Reject"
	}
	label := strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) || unicode.IsControl(r) {
			return -1
		}
		return r
	}, o.Label))
	if strings.IndexFunc(label, func(r rune) bool { return !unicode.Is(unicode.Mn, r) && !unicode.IsSpace(r) }) < 0 {
		return kind
	}
	return kind + ": " + safeLine(label)
}

// listOptions lists options as "id" (Kind: label) for an error message. The
// id is quoted, so one cannot pose as several entries.
func listOptions(options []schema.Option) string {
	parts := make([]string, 0, len(options))
	for _, o := range options {
		parts = append(parts, fmt.Sprintf("%q (%s)", o.ID, optionText(o)))
	}
	return strings.Join(parts, ", ")
}

// NewAuthClient builds a client for server that carries the stored or
// CONCH_TOKEN credential when there is one. The bool reports whether a
// credential is in use.
func NewAuthClient(server string) (*Client, bool, error) {
	client, _, err := newSourcedClient(server)
	if err != nil {
		return nil, false, err
	}
	return client, client.token != "", nil
}

// newSourcedClient is NewAuthClient, and also says where the token came
// from. A guest visit's client removes the stored visit when the server
// refuses its credential.
func newSourcedClient(server string) (*Client, credentialSource, error) {
	client, err := NewClient(server, nil)
	if err != nil {
		return nil, sourceNone, err
	}
	token, source, err := loadCredential(server)
	if err != nil {
		return nil, sourceNone, err
	}
	client.WithToken(token)
	if source == sourceGuest {
		client.guestServer = client.Server()
	}
	return client, source, nil
}

// resolveAuthor decides which principal an action is performed as. With a
// credential the server's whoami answer is authoritative and --author may only
// repeat it; without one the legacy --author / CONCH_AUTHOR rules apply.
func resolveAuthor(ctx context.Context, client *Client, hasCredential bool, flagValue, command string, stderr io.Writer) (int64, error) {
	var asserted int64
	if flagValue != "" {
		id, err := strconv.ParseInt(flagValue, 10, 64)
		if err != nil || id <= 0 {
			return 0, fmt.Errorf("cli: %s: author must be a positive integer", command)
		}
		asserted = id
	}
	if !hasCredential {
		if asserted == 0 {
			return 0, fmt.Errorf("cli: %s: --author (or CONCH_AUTHOR) is required", command)
		}
		return asserted, nil
	}
	who, err := client.WhoAmI(ctx)
	if err != nil {
		return 0, err
	}
	if asserted != 0 {
		if asserted != who.ID {
			return 0, fmt.Errorf("cli: %s: --author %d does not match your login (principal %d)", command, asserted, who.ID)
		}
		_, _ = fmt.Fprintln(stderr, "warning: --author is deprecated; identity comes from your login")
	}
	return who.ID, nil
}

func runLogin(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if err := refuseSecretArgs("login", args, "password", "link"); err != nil {
		return err
	}
	fs := quietFlags("login")
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	withPassword := fs.Bool("password", false, "sign in with your name and password; they are asked for")
	withLink := fs.Bool("link", false, "sign in with a sign-in or device link; it is asked for")
	name := fs.String("name", "", "the name to sign in with (--password); asked for when not given")
	yes := fs.Bool("yes", false, "use the link without asking (--link)")
	pos, err := parseQuiet(fs, "login", args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return errors.New("cli: login takes no positional arguments; the token, password or link is read from stdin")
	}
	switch {
	case *withPassword && *withLink:
		return errors.New("cli: login: give --password or --link, not both")
	case *withPassword && !*yes:
		return loginWithPassword(ctx, *server, *name, stdin, stdout, stderr)
	case *withLink && *name == "":
		return loginWithLink(ctx, *server, *yes, stdin, stdout, stderr)
	case *name != "" || *yes || *withPassword || *withLink:
		return errors.New("cli: login: --name goes with --password, and --yes with --link")
	}
	client, err := NewClient(*server, nil)
	if err != nil {
		return err
	}
	token, err := readToken(ctx, stdin, stderr)
	if err != nil {
		return err
	}
	who, err := client.WithToken(token).WhoAmI(ctx)
	if errors.Is(err, ErrUnauthenticated) {
		return errors.New("login failed: token rejected (or the server is not running with --auth required)")
	}
	if err != nil {
		return err
	}
	if err := SaveToken(*server, token); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "logged in to %s as %s (%s)\n", safeLine(client.Server()), safeLine(who.Name), safeLine(string(who.Role)))
	return err
}

// Seams for the terminal branch of readToken, so tests can drive it without a
// real terminal. isTerminalFD reports whether fd is a terminal; readSecret
// reads one line from it with echo off, and must restore the terminal before it
// returns.
var (
	isTerminalFD = term.IsTerminal
	readSecret   = readSecretNoEcho
)

// readSecretNoEcho reads a line from the terminal fd with echo disabled.
// term.ReadPassword restores the terminal when it returns, but it does not
// notice an interrupt: main turns SIGINT into a context cancel, so Ctrl-C would
// be swallowed and the prompt would hang. On cancel the saved state is put back
// here and the blocked read is abandoned; the process is about to exit, so the
// goroutine does not outlive anything that matters.
//
// The abandoned goroutine can still write the terminal state once: turning
// echo off is ReadPassword's first act. If the cancel arrived before that
// happened, restoring at once would be undone a moment later and the user's
// shell would be left without echo. So the cancel branch waits until the
// goroutine has reached ReadPassword, allows it a moment to apply the change,
// and only then restores. A context that is already cancelled never starts
// the read at all.
func readSecretNoEcho(ctx context.Context, fd int) ([]byte, error) {
	state, err := term.GetState(fd)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	type result struct {
		secret []byte
		err    error
	}
	done := make(chan result, 1)
	started := make(chan struct{})
	go func() {
		close(started)
		secret, err := term.ReadPassword(fd)
		done <- result{secret, err}
	}()
	select {
	case r := <-done:
		return r.secret, r.err
	case <-ctx.Done():
		select {
		case <-started:
		case <-time.After(echoSettle * 10):
		}
		time.Sleep(echoSettle)
		_ = term.Restore(fd, state)
		return nil, ctx.Err()
	}
}

// echoSettle is how long the cancel branch of readSecretNoEcho lets the reader
// goroutine apply its echo-off before restoring the terminal over it. The
// change is a single ioctl made immediately after the goroutine starts.
const echoSettle = 20 * time.Millisecond

// readToken reads one line from stdin. On a terminal it prompts on stderr and
// reads without echo; it never falls back to reading with echo on, because the
// token is the whole credential and would land in scrollback and recordings.
func readToken(ctx context.Context, stdin io.Reader, stderr io.Writer) (string, error) {
	var line string
	if f, ok := stdin.(*os.File); ok && isTerminalFD(int(f.Fd())) { //nolint:gosec // fds fit in int
		_, _ = fmt.Fprint(stderr, "Token: ")
		secret, err := readSecret(ctx, int(f.Fd())) //nolint:gosec // fds fit in int
		// The user's Enter was not echoed either, so end the prompt line.
		_, _ = fmt.Fprintln(stderr)
		switch {
		case errors.Is(err, io.EOF):
			// Ctrl-D on an empty line: same as an empty stdin.
		case ctx.Err() != nil:
			return "", ctx.Err()
		case err != nil:
			return "", fmt.Errorf("cli: login: cannot read the token without echo (%w); use 'conch login < tokenfile'", err)
		}
		line = string(secret)
	} else {
		var err error
		line, err = bufio.NewReader(io.LimitReader(stdin, 64<<10)).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", fmt.Errorf("cli: login: read token: %w", err)
		}
	}
	token := strings.TrimSpace(line)
	if token == "" {
		return "", errors.New("cli: login: no token provided on stdin")
	}
	return token, nil
}

// runLogout forgets the member login stored for the server. A guest visit
// stored there is not forgotten but ended (design §3.4: sign out ends a
// visit), with End visit's confirmation: dropping its credential here alone
// would leave the visit live on the server until its deadline.
func runLogout(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("logout", stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("cli: logout: %w", err)
	}
	if fs.NArg() != 0 {
		return errors.New("cli: logout takes no positional arguments")
	}
	if err := checkSafeServer(*server); err != nil {
		return err
	}
	key, err := NormalizeServer(*server)
	if err != nil {
		return err
	}
	creds, err := readCredentials()
	if err != nil {
		return err
	}
	if creds[key].Token == "" {
		if visits, err := liveGuestVisits(); err == nil {
			if _, ok := visits[key]; ok && strings.TrimSpace(os.Getenv(tokenEnv)) == "" {
				return endVisit(ctx, *server, stdout, stderr)
			}
		}
	}
	return DeleteToken(*server)
}

func runWhoAmI(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("whoami", stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("cli: whoami: %w", err)
	}
	if fs.NArg() != 0 {
		return errors.New("cli: whoami takes no positional arguments")
	}
	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	who, err := client.WhoAmI(ctx)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "id: %d\nkind: %s\nname: %s\nrole: %s\n", who.ID, safeLine(string(who.Kind)), safeLine(who.Name), safeLine(string(who.Role)))
	if err != nil {
		return err
	}
	if who.Owner {
		if _, err := fmt.Fprintln(stdout, "owner: true"); err != nil {
			return err
		}
	}
	if who.ServerVersion != "" { // a server that predates the field says nothing
		if _, err := fmt.Fprintf(stdout, "server: %s\n", safeLine(who.ServerVersion)); err != nil {
			return err
		}
	}
	if who.ServerMode == schema.ServerModeTemporary {
		if _, err := fmt.Fprintln(stdout, "Temporary server: no backups, and it may be removed. Don't keep anything here you need."); err != nil {
			return err
		}
	}
	if err := writeIdentity(stdout, who); err != nil {
		return err
	}
	return writeWhoAmIPermissions(stdout, who)
}

// writeWhoAmIPermissions prints what the caller holds (ADR-014), in catalog
// order, each by the name the server sent: one this client does not know
// reads as well as one it does. A server that predates permissions sends
// neither them nor a revision, and nothing is printed; one that sends a
// revision and no permissions means the caller holds none.
func writeWhoAmIPermissions(w io.Writer, who schema.WhoAmIResponseV1) error {
	if len(who.Permissions) == 0 {
		if who.PermissionsRevision == 0 {
			return nil
		}
		_, err := fmt.Fprintln(w, "permissions: none")
		return err
	}
	names := make([]string, len(who.Permissions))
	for i, p := range who.Permissions {
		names[i] = safeLine(string(p))
	}
	_, err := fmt.Fprintf(w, "permissions: %s\n", strings.Join(names, ", "))
	return err
}

// writeIdentity prints what a server with guests and passwords adds to
// whoami (ADR-009): the identity class, a guest's visit and its bounds, and
// how the caller is signed in. A server that predates them sends none, and
// nothing is printed. Every line is "key: value", as whoami's others are.
func writeIdentity(w io.Writer, who schema.WhoAmIResponseV1) error {
	var lines []string
	if who.IdentityClass != "" {
		lines = append(lines, "class: "+safeLine(string(who.IdentityClass)))
	}
	if g := who.Guest; g != nil {
		lines = append(lines,
			"guest: "+safeLine(schema.GuestDisplayName(g.Label, g.Handle))+", a temporary visit from "+safeLine(string(g.Origin)),
			"visit ends: "+formatTimestamp(g.ExpiresAt)+" at the latest; unused, at "+formatTimestamp(g.IdleExpiresAt),
			"create an account: "+either(g.CanConvert, "open to this visit ('conch account create <name>')", "not open to this visit without an operator's permit"))
	}
	if a := who.Auth; a != nil {
		detail := "password " + either(a.PasswordSet, "set", "not set")
		if isOperatorWho(who) {
			detail += ", authenticator " + either(a.TOTPEnrolled, "enrolled", "not enrolled")
		}
		lines = append(lines, "setup: "+either(a.SetupComplete, "complete", "incomplete")+" ("+detail+")")
		if a.Scope != "" && a.Scope != schema.CredentialScopeFull {
			lines = append(lines, "scope: "+safeLine(string(a.Scope)))
		}
		if a.ExpiresAt != nil {
			line := "sign-in ends: " + formatTimestamp(*a.ExpiresAt)
			if a.IdleExpiresAt != nil {
				line += "; unused, at " + formatTimestamp(*a.IdleExpiresAt)
			}
			lines = append(lines, line)
		}
		if a.RecentAuthUntil != nil {
			lines = append(lines, "re-authenticated until: "+formatTimestamp(*a.RecentAuthUntil))
		}
	}
	for _, line := range lines {
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
	}
	return nil
}

// either is yes when b, else no.
func either(b bool, yes, no string) string {
	if b {
		return yes
	}
	return no
}

// runRename changes the caller's own name (issue #441): whoami says who the
// caller is, then PUT /v1/principals/{id}/name. The name is checked as the
// server checks it first, so a name it would refuse costs no request.
func runRename(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("rename", stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	asJSON := fs.Bool("json", false, "print the server's response document")
	// Flags may follow the name, as they may for admin.
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return fmt.Errorf("cli: rename: %w", err)
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(pos) != 1 {
		return errors.New("cli: rename: usage: conch rename [--server <url>] [--json] <name>")
	}
	req := schema.RenamePrincipalRequestV1{Name: pos[0]}
	if err := req.Validate(); err != nil {
		return fmt.Errorf("cli: rename: %w", err)
	}
	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	who, err := client.WhoAmI(ctx)
	if err != nil {
		return err
	}
	p, err := client.RenamePrincipal(ctx, who.ID, req.Name)
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(stdout).Encode(schema.RenamePrincipalResponseV1{Principal: p})
	}
	_, err = fmt.Fprintf(stdout, "renamed principal %d to %s\n", p.ID, safeLine(p.Name))
	return err
}

// voiceNow is the clock for the "--- <time>" line that opens each --watch
// block; a variable so tests can fix it.
var voiceNow = time.Now

func runVoice(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("cli: voice requires a subcommand (status, kick, where, mute, unmute, mutes, server-mute, server-unmute, server-mutes, camera stop, share stop)")
	}
	switch args[0] {
	case "status":
		return runVoiceStatus(ctx, args[1:], stdout, stderr)
	case "kick":
		return runVoiceKick(ctx, args[1:], stdin, stdout, stderr)
	case "where":
		return runVoiceWhere(ctx, args[1:], stdout, stderr)
	case "mute":
		return runVoiceMute(ctx, args[1:], stdout, stderr)
	case "unmute":
		return runVoiceUnmute(ctx, args[1:], stdout, stderr)
	case "mutes":
		return runVoiceMutes(ctx, args[1:], stdout, stderr)
	case "server-mute":
		return runVoiceServerMute(ctx, args[1:], stdout, stderr)
	case "server-unmute":
		return runVoiceServerUnmute(ctx, args[1:], stdout, stderr)
	case "server-mutes":
		return runVoiceServerMutes(ctx, args[1:], stdout, stderr)
	case "camera":
		return runVoiceCamera(ctx, args[1:], stdout, stderr)
	case "share":
		return runVoiceShare(ctx, args[1:], stdout, stderr)
	default:
		return fmt.Errorf("cli: unknown voice subcommand %q", args[0])
	}
}

// Sentinel refusals that voice status reports as one line and a nonzero exit.
var (
	errVoiceNotConfigured = errors.New("voice is not configured on this server")
	errVoiceUnavailable   = errors.New("voice is unavailable: the voice server cannot be reached right now")
)

// serverText is an error whose text may have come from the server. The text
// is made safe for one terminal line, and the cause stays reachable to
// errors.Is and errors.As.
type serverText struct {
	msg string
	err error
}

func (e *serverText) Error() string { return e.msg }
func (e *serverText) Unwrap() error { return e.err }

// safeLine makes text from the server fit on one line: anything that is not a
// printable character (newlines, escape and other control codes, bidi
// overrides) becomes a visible \u escape, so it can neither start another
// output line nor drive the terminal.
func safeLine(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsPrint(r) {
			b.WriteRune(r)
			continue
		}
		q := strconv.QuoteToASCII(string(r))
		b.WriteString(q[1 : len(q)-1])
	}
	return b.String()
}

// ErrorLine is an error as the final line a command prints: its text on one
// line, with anything that is not printable (a server's words reach many
// errors, wrapped in ways no one site can foresee) written as a visible
// escape. cmd/conch prints every error through it.
func ErrorLine(err error) string { return safeLine(err.Error()) }

// VoiceName is voiceName for other packages: a principal's name as `conch
// voice status` shows it, "-" when unknown.
func VoiceName(name string) string { return voiceName(name) }

// voiceName is a principal's name as a single field of a presence line:
// "-" when unknown, bare when it is plain printable text without spaces, and
// double-quoted and escaped otherwise, so a line always splits into exactly
// four fields.
func voiceName(name string) string {
	if name == "" {
		return "-"
	}
	plain := name != "-"
	for _, r := range name {
		if !unicode.IsPrint(r) || unicode.IsSpace(r) || r == '"' || r == '\\' {
			plain = false
			break
		}
	}
	if plain {
		return name
	}
	return strconv.QuoteToASCII(name)
}

// presenceName is voiceName for a presence line, where a name must not be able
// to pass for the kind=agent field. A quoted name keeps its spaces, so a script
// that splits on spaces would see that text inside one as a field of its own.
// Such a name, and only such a name, is quoted with its "=" written \x3d.
func presenceName(name string) string {
	const field, escaped = "kind=agent", `kind\x3dagent`
	shown := voiceName(name)
	if !strings.Contains(name, field) {
		return shown
	}
	if shown == name {
		shown = strconv.QuoteToASCII(name)
	}
	return strings.ReplaceAll(shown, field, escaped)
}

// writeVoicePresence prints the state of one presence document: one line per
// participant, in principal id order within each room, or one line saying
// nobody is connected. The first four fields are always the same. A room that
// carries a narrower audience than the channel adds a fifth, naming it
// (net:<id>), so its people can never read as being in the channel-wide room;
// V3 servers send only the channel-wide room. A camera is shown inside the
// third field (quiet+camera, talking+camera) so the field count never moves.
// Somebody who muted themselves has +muted and somebody a moderator muted
// (serverMuted[id]) +server-muted, both after the other marks.
// A camera is only ever in the channel-wide room (ADR-015), so one a server
// claims in a narrower room is not shown. A screen share is shown the same
// way (+share, after +camera). An agent (agents[id], from conchd's member
// record and never from a name or from LiveKit) adds kind=agent after the
// first four fields and after net:<id>, before any share field; a person's
// line has no such field. A share, there being several at once, adds trailing
// key=value fields to that line alone: share_since=<RFC 3339 UTC>, then
// quality=<resolution>@<fps> when the sharer declared one, then "sound" when
// the share carries sound. A share, too, is only ever in the channel-wide
// room.
func writeVoicePresence(w io.Writer, channel string, doc schema.VoicePresenceV2, names map[int64]string, agents, serverMuted map[int64]bool) error {
	lines := 0
	for _, room := range doc.Rooms {
		scope := ""
		if room.Audience != nil {
			// The marker without its brackets and trailing space: one field.
			scope = " " + strings.ReplaceAll(strings.Trim(scopeMarker(room.Audience, nil), "[] "), " ", "_")
		}
		people := append([]schema.VoiceParticipantV2(nil), room.Participants...)
		sort.Slice(people, func(i, j int) bool { return people[i].PrincipalID < people[j].PrincipalID })
		for _, p := range people {
			state := "quiet"
			if p.Transmitting {
				state = "talking"
			}
			if p.Camera && room.Audience == nil {
				state += "+camera"
			}
			kind := ""
			if agents[p.PrincipalID] {
				kind = " kind=agent"
			}
			share := ""
			if p.Sharing && room.Audience == nil {
				state += "+share"
				share = shareFields(p)
			}
			if p.Muted {
				state += "+muted"
			}
			if serverMuted[p.PrincipalID] {
				state += "+server-muted"
			}
			if _, err := fmt.Fprintf(w, "%d %s %s %s%s%s%s\n", p.PrincipalID, presenceName(names[p.PrincipalID]), state, p.JoinedAt.Time().Format(time.RFC3339), scope, kind, share); err != nil {
				return err
			}
			lines++
		}
	}
	if lines == 0 {
		_, err := fmt.Fprintf(w, "nobody is connected to voice in %s\n", safeLine(channel))
		return err
	}
	return nil
}

// cameraStopRefusals are voice camera stop's own sentences for a refusal, by
// the server's code; what the server wrote is never printed.
var cameraStopRefusals = refusalLines{
	schema.ErrorCodeVoiceNotConfigured: errVoiceNotConfigured.Error(),
	schema.ErrorCodeVoiceUnavailable:   errVoiceUnavailable.Error(),
	// A member is told no permission (it would be one their role cannot
	// hold), an operator is told manage_channels: either way, say who may.
	schema.ErrorCodePermissionDenied: "only an owner, or an operator holding manage_channels, may turn off someone's camera",
}

func runVoiceCamera(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("cli: voice camera requires a subcommand (stop)")
	}
	if args[0] != "stop" {
		return fmt.Errorf("cli: unknown voice camera subcommand %q", args[0])
	}
	return runVoiceCameraStop(ctx, args[1:], stdout, stderr)
}

// runVoiceCameraStop turns off one person's camera: DELETE
// /v1/channels/{channel}/voice/camera?principal=<id>. It prints nothing on
// success, which also does not say whether a camera was on (the route never
// says whether the person exists).
func runVoiceCameraStop(ctx context.Context, args []string, _, stderr io.Writer) error {
	fs := newFlagSet("voice camera stop", stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return fmt.Errorf("cli: voice camera stop: %w", err)
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(positional) != 2 {
		return errors.New("cli: voice camera stop: expected <channel> <person-id>")
	}
	id, err := strconv.ParseInt(positional[1], 10, 64)
	if err != nil || id <= 0 || positional[1] != strconv.FormatInt(id, 10) {
		return errors.New("cli: voice camera stop: <person-id> must be a principal id (a positive number)")
	}
	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	if err := client.StopVoiceCamera(ctx, positional[0], id); err != nil {
		return stopFailure(err, cameraStopRefusals)
	}
	return nil
}

// voiceNames resolves principal ids to names with at most one request: whoami,
// so only the caller's own name is shown. Any failure leaves the map empty,
// and every participant is then shown by id.
func voiceNames(ctx context.Context, client *Client) map[int64]string {
	who, err := client.WhoAmI(ctx)
	if err != nil {
		return nil
	}
	return map[int64]string{who.ID: who.Name}
}

// voiceKinds says which people in voice are agents, from conchd's member list
// of the channel, matched by principal id. The list is read when someone is in
// voice whom no earlier read covered, so an agent who joins during a watch is
// marked, and presence changes among people already looked up ask nothing.
type voiceKinds struct {
	client  *Client
	channel string
	agents  map[int64]bool // by id, every member any read has returned
	// unlisted holds the people in voice a read did not cover, because they
	// have no member record or it failed. They are not asked about again until
	// they leave voice and return; someone else's arrival reads the list anew.
	unlisted map[int64]bool
}

// lookUp returns the agents among the members, after reading the list if doc
// calls for it. A failed or refused read is not an error: nobody new is marked.
func (k *voiceKinds) lookUp(ctx context.Context, doc schema.VoicePresenceV2) map[int64]bool {
	present := map[int64]bool{}
	read := false
	for _, room := range doc.Rooms {
		for _, p := range room.Participants {
			present[p.PrincipalID] = true
			if _, known := k.agents[p.PrincipalID]; !known && !k.unlisted[p.PrincipalID] {
				read = true
			}
		}
	}
	for id := range k.unlisted {
		if !present[id] {
			delete(k.unlisted, id)
		}
	}
	if !read {
		return k.agents
	}
	if k.agents == nil {
		k.agents, k.unlisted = map[int64]bool{}, map[int64]bool{}
	}
	if list, err := k.client.ListChannelMembers(ctx, k.channel); err == nil {
		for _, m := range list.Members {
			k.agents[m.PrincipalID] = m.Kind == schema.PrincipalAgent
			delete(k.unlisted, m.PrincipalID)
		}
	}
	for id := range present {
		if _, known := k.agents[id]; !known {
			k.unlisted[id] = true
		}
	}
	return k.agents
}

func runVoiceStatus(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("voice status", stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	watch := fs.Bool("watch", false, "follow the presence socket and print on every change")
	// Flags may follow the channel (`voice status general --watch`).
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return fmt.Errorf("cli: voice status: %w", err)
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(positional) != 1 {
		return errors.New("cli: voice status: expected <channel>")
	}
	channel := positional[0]
	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	if *watch {
		return watchVoice(ctx, client, channel, stdout, stderr)
	}
	doc, serverMuted, err := client.voiceStatusPresence(ctx, channel)
	if err != nil {
		return voiceFailure(err)
	}
	switch {
	case !doc.Configured:
		return errVoiceNotConfigured
	case !doc.Available:
		return errVoiceUnavailable
	}
	var names map[int64]string
	if len(doc.Rooms) > 0 && len(doc.Rooms[0].Participants) > 0 {
		names = voiceNames(ctx, client)
	}
	kinds := voiceKinds{client: client, channel: channel}
	return writeVoicePresence(stdout, channel, doc, names, kinds.lookUp(ctx, doc), serverMuted)
}

// voiceFailure makes a client error safe to print on one line.
func voiceFailure(err error) error {
	return &serverText{msg: safeLine(err.Error()), err: err}
}

// watchVoice follows the presence socket. The first document decides whether
// following makes sense: voice that is not configured will not become
// configured while connected, so that ends in the same error as the snapshot.
// Unavailable, on the other hand, comes and goes: it is printed like any other
// state and the watch carries on.
func watchVoice(ctx context.Context, client *Client, channel string, stdout, stderr io.Writer) error {
	names := voiceNames(ctx, client)
	kinds := voiceKinds{client: client, channel: channel}
	first := true
	err := client.subscribeVoiceStatus(ctx, channel, func(doc schema.VoicePresenceV2, serverMuted map[int64]bool) error {
		if first && !doc.Configured {
			return errVoiceNotConfigured
		}
		first = false
		if _, err := fmt.Fprintf(stdout, "--- %s\n", voiceNow().UTC().Format(time.RFC3339)); err != nil {
			return err
		}
		switch {
		case !doc.Configured:
			_, err := fmt.Fprintln(stdout, errVoiceNotConfigured.Error())
			return err
		case !doc.Available:
			_, err := fmt.Fprintln(stdout, errVoiceUnavailable.Error())
			return err
		}
		return writeVoicePresence(stdout, channel, doc, names, kinds.lookUp(ctx, doc), serverMuted)
	})
	if errors.Is(err, errVoiceNotConfigured) {
		return errVoiceNotConfigured
	}
	switch websocket.CloseStatus(err) {
	case websocket.StatusNormalClosure:
		// The server ended the stream in an orderly way: nothing failed.
		return nil
	case websocket.StatusGoingAway:
		_, _ = fmt.Fprintln(stderr, "conch: server shutting down")
		return nil
	case websocket.StatusPolicyViolation:
		var closeErr websocket.CloseError
		if errors.As(err, &closeErr) && closeErr.Reason == string(schema.SocketCloseVoiceRemoved) {
			return fmt.Errorf("voice presence for %s closed: you were removed from voice; you are still a member of the channel and may join again", safeLine(channel))
		}
		return fmt.Errorf("voice presence for %s closed: you are no longer a member of the channel, or your credential is disabled or signed out", safeLine(channel))
	}
	// Interrupting a watch is how a user stops it; that is not a failure.
	if errors.Is(err, context.Canceled) {
		return nil
	}
	if err == nil {
		return nil
	}
	return voiceFailure(err)
}

// runVoiceWhere prints which channels have people in voice (issue #611): one
// read of GET /v1/voice/occupancy, with channel names from the channel list
// because the document carries ids alone. It never joins anything.
func runVoiceWhere(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("voice where", stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	asJSON := fs.Bool("json", false, "print the server's document")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("cli: voice where: %w", err)
	}
	if fs.NArg() != 0 {
		return errors.New("cli: voice where: takes no arguments")
	}
	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	doc, err := client.VoiceOccupancy(ctx)
	if err != nil {
		return voiceFailure(err)
	}
	if *asJSON {
		return json.NewEncoder(stdout).Encode(doc)
	}
	switch {
	case !doc.Configured:
		return errVoiceNotConfigured
	case !doc.Available:
		return errVoiceUnavailable
	}
	var busy []schema.VoiceChannelOccupancy
	for _, c := range doc.Channels {
		if c.InVoice > 0 {
			busy = append(busy, c)
		}
	}
	if len(busy) == 0 {
		_, err := fmt.Fprintln(stdout, "nobody is in voice in any of your channels")
		return err
	}
	// A name that cannot be looked up leaves the channel shown by its id.
	names := map[int64]string{}
	if list, err := client.ListChannels(ctx); err == nil {
		for _, ch := range list.Channels {
			names[ch.ID] = ch.Name
		}
	}
	for _, c := range busy {
		name, ok := names[c.ChannelID]
		if ok {
			name = voiceName(name)
		} else {
			name = "#" + strconv.FormatInt(c.ChannelID, 10)
		}
		if _, err := fmt.Fprintf(stdout, "%s %d\n", name, c.InVoice); err != nil {
			return err
		}
	}
	return nil
}
