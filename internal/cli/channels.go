package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/njdaniel/conch/pkg/schema"
)

// `conch channels list|join|leave|create|topic|members` (ADR-013, issue
// #994; members, issue #3147): the channel directory and the community's own
// channel routes. The server decides who may, and an ordinary refusal is
// printed in this file's words, by its code (refusal.go). A preview refusal
// keeps the server's code, message and permission.

var channelRefusals = map[string]refusalLines{
	"list": {"forbidden": communityOnly},
	"join": {
		schema.ErrorCodeChannelNotJoinable: "you cannot join this channel: only a person in the community can, and not one removed from it",
		// The Private profile's operator-join confirmation (issue #3220).
		schema.ErrorCodeOperatorJoinNeedsConfirmation: "this server uses the Private member profile: this channel was made public by operator standing, so joining it by operator standing needs confirming, and its managers are told. Run it again with --confirm",
	},
	"leave": {
		"forbidden":                       communityOnly,
		schema.ErrorCodeChannelLastMember: "you are the last member of this private channel: someone else must be added before you can leave",
	},
	// One line for every collision: a name in use, one that reads the same,
	// and one in a channel the caller cannot see (community model R2).
	"create": {
		"forbidden":      communityOnly,
		"channel_exists": "there is already a channel with that name, perhaps one you are not in; choose another name",
		// The lifetime cap (issue #3157): the server's message has the
		// numbers; this line says what cures it.
		schema.ErrorCodeChannelCapReached: "you have created as many channels as this server allows each member, archived ones included; an owner can raise the limit (channels_per_member)",
	},
	"topic": {
		"forbidden": "only an owner, an operator holding manage_channels, or a channel manager may set the topic",
	},
	// The member list answers anyone it refuses with channel_not_found.
	"members": {},
}

func runChannels(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	const verbs = "list, join, leave, create, topic, members"
	if len(args) == 0 {
		return fmt.Errorf("cli: channels requires a subcommand (%s)", verbs)
	}
	verb := args[0]
	if _, ok := channelRefusals[verb]; !ok {
		return fmt.Errorf("cli: unknown channels subcommand %q (want %s)", verb, verbs)
	}
	fs := newFlagSet("channels "+verb, stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	asJSON := fs.Bool("json", false, "print the server's response document")
	var all, private, clear, confirm *bool
	var previewAs *string
	switch verb {
	case "list":
		all = fs.Bool("all", false, "every channel with its member count, private ones too (operators)")
		previewAs = fs.String("preview-as", "", "read as this member (name or principal id)")
	case "create":
		private = fs.Bool("private", false, "make a private channel: only its members see it (the default is public)")
	case "topic":
		clear = fs.Bool("clear", false, "clear the channel's topic")
	case "join":
		confirm = fs.Bool("confirm", false, "confirm joining, by operator standing, a channel made public by operator standing on a server with the Private member profile; its managers are told")
	}
	// Flags may follow positionals. Parse one at a time so -- stays a hard stop.
	var pos []string
	rest := args[1:]
	for len(rest) > 0 {
		if rest[0] == "--" {
			pos = append(pos, rest[1:]...)
			break
		}
		if rest[0] == "-" || !strings.HasPrefix(rest[0], "-") {
			pos = append(pos, rest[0])
			rest = rest[1:]
			continue
		}
		name := strings.TrimPrefix(strings.TrimPrefix(rest[0], "-"), "-")
		name, _, hasValue := strings.Cut(name, "=")
		n := 1
		if f := fs.Lookup(name); f != nil && !hasValue {
			if boolean, ok := f.Value.(interface{ IsBoolFlag() bool }); !ok || !boolean.IsBoolFlag() {
				if len(rest) > 1 {
					n = 2
				}
			}
		}
		if err := fs.Parse(rest[:n]); err != nil {
			return fmt.Errorf("cli: channels %s: %w", verb, err)
		}
		rest = rest[n:]
	}
	if verb == "topic" {
		if len(pos) < 1 || len(pos) > 2 {
			return fmt.Errorf("cli: channels topic: expected <channel> [<text>] (usage: %s)", channelsUsage[verb])
		}
		if len(pos) == 2 && strings.TrimSpace(pos[1]) == "" && !*clear {
			// An empty "$TOPIC" in a script must not clear the topic by accident.
			return fmt.Errorf("cli: channels topic: the topic text is empty or blank; use --clear to clear the topic (usage: %s)", channelsUsage[verb])
		}
		if *clear && len(pos) != 1 {
			return fmt.Errorf("cli: channels topic: --clear cannot be used with text (usage: %s)", channelsUsage[verb])
		}
	} else {
		want := 1
		if verb == "list" {
			want = 0
		}
		if len(pos) != want {
			if want == 0 {
				return fmt.Errorf("cli: channels list: takes no arguments (usage: %s)", channelsUsage[verb])
			}
			return fmt.Errorf("cli: channels %s: expected <%s> (usage: %s)", verb, channelsArgName(verb), channelsUsage[verb])
		}
	}
	preview := false
	fs.Visit(func(f *flag.Flag) { preview = preview || f.Name == "preview-as" })
	if preview && *previewAs == "" {
		return fmt.Errorf("cli: channels list: --preview-as requires a member name or id")
	}
	var request schema.CreateChannelRequestV1
	if verb == "create" {
		request = schema.CreateChannelRequestV1{Name: pos[0], Visibility: schema.ChannelPublic}
		if *private {
			request.Visibility = schema.ChannelPrivate
		}
		// The check the server makes, so a name it would refuse costs no request.
		if err := request.Validate(); err != nil {
			return fmt.Errorf("cli: channels create: %w", err)
		}
	}
	var topicRequest schema.SetChannelTopicRequestV1
	writeTopic := verb == "topic" && (*clear || len(pos) == 2)
	if writeTopic {
		if len(pos) == 2 {
			topicRequest.Topic = pos[1]
		}
		if err := topicRequest.Validate(); err != nil {
			return fmt.Errorf("cli: channels topic: %w", err)
		}
	}
	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	var previewID int64
	if preview {
		previewID, err = resolvePreviewMember(ctx, client, *previewAs)
		if err != nil {
			return err
		}
	}
	out := channelsOutput{stdout: stdout, asJSON: *asJSON}
	lines := channelRefusals[verb]
	if verb == "list" && *all {
		// ?scope=all is an operator's listing.
		lines = refusalLines{"forbidden": operatorOnly}
	}
	switch verb {
	case "list":
		var resp schema.ChannelDirectoryResponseV1
		if preview {
			resp, err = client.ChannelDirectoryPreview(ctx, *all, previewID)
		} else {
			resp, err = client.ChannelDirectory(ctx, *all)
		}
		if err != nil {
			if preview {
				return err
			}
			return refused(err, lines)
		}
		return out.list(resp, *all)
	case "join":
		// Without --confirm the request is the bodiless POST it has always been.
		var resp schema.JoinChannelResponseV1
		if *confirm {
			resp, err = client.JoinChannelV1(ctx, pos[0], schema.JoinChannelRequestV1{ConfirmOperatorStanding: true})
		} else {
			resp, err = client.JoinChannel(ctx, pos[0])
		}
		if err != nil {
			return refused(err, lines)
		}
		return out.joined(resp)
	case "leave":
		if err := client.LeaveChannel(ctx, pos[0]); err != nil {
			return refused(err, lines)
		}
		return out.say("left channel %s\n", safeLine(pos[0]))
	case "topic":
		return runChannelTopic(ctx, client, out, lines, pos[0], topicRequest, writeTopic)
	case "members":
		resp, err := client.ListChannelMembers(ctx, pos[0])
		if err != nil {
			return refused(err, lines)
		}
		return out.members(resp)
	default: // create
		resp, err := client.CreateChannelV1(ctx, request)
		if err != nil {
			return refused(err, lines)
		}
		return out.created(resp)
	}
}

// runChannelTopic resolves the name from the caller's own channel list, then
// reads that entry or writes the topic through the id-addressed route.
func runChannelTopic(ctx context.Context, client *Client, out channelsOutput, lines refusalLines, name string, request schema.SetChannelTopicRequestV1, write bool) error {
	if !write && out.asJSON {
		return runChannelTopicJSON(ctx, client, out, name)
	}
	list, err := client.ListChannels(ctx)
	if err != nil {
		return refused(err, lines)
	}
	for _, channel := range list.Channels {
		if channel.Name != name {
			continue
		}
		if !write {
			if channel.Topic == "" {
				return nil
			}
			return out.say("%s\n", safeLine(channel.Topic))
		}
		resp, err := client.SetChannelTopic(ctx, channel.ID, request)
		if err != nil {
			return refused(err, lines)
		}
		return out.topic(resp)
	}
	// The same line as the route's 404, without revealing an invisible channel.
	return &refusalError{line: commonRefusals["channel_not_found"]}
}

// runChannelTopicJSON prints the one channel `channels list --json` would
// list under name: the same ChannelListingV1 element, from the same
// directory route, so a script reads both alike. A channel that listing does
// not carry (an archived public channel, or a private one, the caller is not
// a member of) is reported as not found rather than printed in another shape.
// The directory refuses an agent and a guest, so a refusal here has the
// lines `channels list` gives, not the topic write's.
func runChannelTopicJSON(ctx context.Context, client *Client, out channelsOutput, name string) error {
	dir, err := client.ChannelDirectory(ctx, false)
	if err != nil {
		return refused(err, channelRefusals["list"])
	}
	for _, channel := range dir.Channels {
		if channel.Name == name {
			return out.json(channel)
		}
	}
	return &refusalError{line: commonRefusals["channel_not_found"]}
}

var channelsUsage = map[string]string{
	"list":    "conch channels list [--server <url>] [--json] [--all] [--preview-as <member>]",
	"join":    "conch channels join [--server <url>] [--json] [--confirm] <channel>",
	"leave":   "conch channels leave [--server <url>] [--json] <channel>",
	"create":  "conch channels create [--server <url>] [--json] [--private] <name>",
	"topic":   "conch channels topic [--server <url>] [--json] [--clear] <channel> [<text>]   (put -- before a <text> that starts with -)",
	"members": "conch channels members [--server <url>] [--json] <channel>",
}

func channelsArgName(verb string) string {
	if verb == "create" {
		return "name"
	}
	return "channel"
}

// channelsOutput prints what the channel verbs answer.
type channelsOutput struct {
	stdout io.Writer
	asJSON bool
}

func (o channelsOutput) say(format string, a ...any) error {
	if o.asJSON {
		return nil
	}
	_, err := fmt.Fprintf(o.stdout, format, a...)
	return err
}

func (o channelsOutput) json(v any) error {
	return jsonLine(o.stdout, v)
}

// list prints `<id> <visibility> <default|-> <joined|-> <members|-> <archived|-> <name>`
// per channel in the server's order, id ascending. archived marks a channel
// that was archived (issue #844), added before the name so the fields before
// it keep their places. Members is a count only an operator's --all
// listing carries. The name is last because it may contain spaces.
func (o channelsOutput) list(resp schema.ChannelDirectoryResponseV1, all bool) error {
	if o.asJSON {
		if resp.Channels == nil {
			resp.Channels = []schema.ChannelListingV1{}
		}
		return o.json(resp)
	}
	for _, c := range resp.Channels {
		members := "-"
		if all && c.Members != nil {
			members = fmt.Sprintf("%d", *c.Members)
		}
		if err := o.say("%d %s %s %s %s %s %s\n", c.ID, safeLine(string(c.Visibility)),
			either(c.Default, "default", "-"), either(c.Joined, "joined", "-"), members, either(c.ArchivedAt != nil, "archived", "-"), safeLine(c.Name)); err != nil {
			return err
		}
	}
	return nil
}

// members prints `<id> <kind> <role|-> <manages|-> <via|-> <creator|-> <name>`
// per member in the server's order, principal id ascending. role and via are
// what the server shows the caller: an operator or a manager of the channel
// sees each person's role and how every membership was made (issue #3147);
// anyone else sees - for both. creator is "creator-approver" for the person
// who made the channel and still decides its approvals ("approver since they
// created it", issue #3257), shown to the same viewers; - otherwise. The name
// is last because it may contain spaces.
func (o channelsOutput) members(resp schema.ListChannelMembersResponseV1) error {
	if o.asJSON {
		if resp.Members == nil {
			resp.Members = []schema.ChannelMemberV1{}
		}
		return o.json(resp)
	}
	for _, m := range resp.Members {
		manages := m.Manages != nil && *m.Manages
		creator := m.Creator && m.CanDecide != nil && *m.CanDecide
		if err := o.say("%d %s %s %s %s %s %s\n", m.PrincipalID, dashIfEmpty(safeLine(string(m.Kind))),
			dashIfEmpty(safeLine(string(m.Role))), either(manages, "manages", "-"),
			dashIfEmpty(safeLine(string(m.Via))), either(creator, "creator-approver", "-"), safeLine(m.Name)); err != nil {
			return err
		}
	}
	return nil
}

func (o channelsOutput) joined(resp schema.JoinChannelResponseV1) error {
	if o.asJSON {
		return o.json(resp)
	}
	return o.say("you are in channel %s\n", safeLine(resp.Channel.Name))
}

func (o channelsOutput) created(resp schema.CreateChannelResponseV1) error {
	if o.asJSON {
		return o.json(resp)
	}
	kind := ""
	if v := resp.Channel.Visibility; v != "" {
		kind = safeLine(string(v)) + " "
	}
	return o.say("created %schannel %s (id %d)\n", kind, safeLine(resp.Channel.Name), resp.Channel.ID)
}

func (o channelsOutput) topic(resp schema.SetChannelTopicResponseV1) error {
	if o.asJSON {
		return o.json(resp)
	}
	name := safeLine(resp.Channel.Name)
	if resp.Channel.Topic == "" {
		return o.say("channel %s topic cleared\n", name)
	}
	return o.say("channel %s topic: %s\n", name, safeLine(resp.Channel.Topic))
}

// jsonLine writes v as one JSON document and a newline.
func jsonLine(w io.Writer, v any) error {
	return json.NewEncoder(w).Encode(v)
}
