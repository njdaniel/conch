package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/njdaniel/conch/pkg/schema"
)

// `conch rooms create|set` (Permissions V2 B3e, issue #3234; the other
// subcommands are room_access.go's): starting a temporary voice room from a
// lobby, and its owner's changes to its name and capacity, over POST /v1/channels/{lobby}/temporary-rooms and PUT
// /v1/temporary-rooms/{id}. The server decides who may; a refusal is printed in
// this file's words, by its code (refusal.go).

// roomQuota is the line for every limit a room can meet: the code does not say
// which, and the client prints nothing of the server's own message.
const roomQuota = "that is over one of this server's limits for temporary rooms: how many you own at once, how many you start in an hour, how many are open, or how many people one admits"

var roomRefusals = map[string]refusalLines{
	"create": {
		"forbidden":                        communityOnly,
		"channel_not_found":                commonRefusals["channel_not_found"] + ": a temporary room starts from a lobby you are in",
		"channel_exists":                   "there is already a channel with that name, perhaps one you are not in; choose another name",
		schema.ErrorCodeTemporaryRoomsOff:  "temporary rooms are off on this server, or its version cannot make them yet",
		schema.ErrorCodeTemporaryRoomQuota: roomQuota,
	},
	"set": {
		"forbidden":                             "only the room's owner, or an operator holding manage_channels, may change it",
		"channel_not_found":                     "no such temporary room, or you are not in it",
		"channel_exists":                        "there is already a channel with that name, perhaps one you are not in; choose another name",
		"channel_archived":                      "the room is closed",
		schema.ErrorCodeTemporaryRoomQuota:      roomQuota,
		schema.ErrorCodeTemporaryRoomNotAllowed: "a temporary room cannot be changed that way",
	},
}

var roomsUsage = map[string]string{
	"create": "conch rooms create [--server <url>] [--json] [--name <name>] [--invite-only] [--capacity <n>] <lobby>",
	"set":    "conch rooms set [--server <url>] [--json] [--name <name>] [--capacity <n>] <room>",
	"join":   "conch rooms join [--server <url>] [--json] [--confirm] <room>",
	"add":    "conch rooms add [--server <url>] <room> <principal-id>",
	"remove": "conch rooms remove [--server <url>] <room> <principal-id>",
	"ban":    "conch rooms ban [--server <url>] <room> <principal-id>",
	"unban":  "conch rooms unban [--server <url>] <room> <principal-id>",
	"bans":   "conch rooms bans [--server <url>] [--json] <room>",
	"access": "conch rooms access [--server <url>] [--json] <room> member-visible|invite-only",
}

// CreateTemporaryRoom starts a temporary room from a lobby the caller is in
// (POST /v1/channels/{lobby}/temporary-rooms); the caller owns it.
func (c *Client) CreateTemporaryRoom(ctx context.Context, lobby string, request schema.CreateTemporaryRoomRequestV1) (schema.CreateChannelResponseV1, error) {
	var result schema.CreateChannelResponseV1
	if err := c.roundTrip(ctx, "start temporary room", http.MethodPost, c.resolve("v1", "channels", lobby, "temporary-rooms"), request, &result); err != nil {
		return schema.CreateChannelResponseV1{}, err
	}
	return result, nil
}

// PutTemporaryRoom changes a temporary room (PUT /v1/temporary-rooms/{id}).
func (c *Client) PutTemporaryRoom(ctx context.Context, id int64, request schema.PutTemporaryRoomRequestV1) (schema.ChannelSettingsResponseV1, error) {
	var result schema.ChannelSettingsResponseV1
	if err := c.roundTrip(ctx, "change temporary room", http.MethodPut, c.resolve("v1", "temporary-rooms", strconv.FormatInt(id, 10)), request, &result); err != nil {
		return schema.ChannelSettingsResponseV1{}, err
	}
	return result, nil
}

func runRooms(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	const verbs = "create, set, join, add, remove, ban, unban, bans, access"
	if len(args) == 0 {
		return fmt.Errorf("cli: rooms requires a subcommand (%s)", verbs)
	}
	verb := args[0]
	if _, ok := roomAccessVerbs[verb]; ok {
		return runRoomAccess(ctx, verb, args[1:], stdout, stderr)
	}
	lines, ok := roomRefusals[verb]
	if !ok {
		return fmt.Errorf("cli: unknown rooms subcommand %q (want %s)", verb, verbs)
	}
	fs := newFlagSet("rooms "+verb, stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	asJSON := fs.Bool("json", false, "print the server's response document")
	name := fs.String("name", "", "the room's name (a new room is named for its lobby's template when left out)")
	capacity := fs.String("capacity", "", "how many people the room admits")
	inviteOnly := new(bool)
	if verb == "create" {
		inviteOnly = fs.Bool("invite-only", false, "only people who are added may join, and nobody else sees the room (the lobby's template decides when left out)")
	}
	pos, err := roomPositionals(fs, args[1:])
	if err != nil {
		return fmt.Errorf("cli: rooms %s: %w", verb, err)
	}
	if len(pos) != 1 || pos[0] == "" {
		return fmt.Errorf("cli: rooms %s: expected <%s> (usage: %s)", verb, map[string]string{"create": "lobby", "set": "room"}[verb], roomsUsage[verb])
	}
	named := false
	fs.Visit(func(f *flag.Flag) { named = named || f.Name == "name" })
	if named && *name == "" {
		return fmt.Errorf("cli: rooms %s: --name is empty", verb)
	}
	var people *int64
	if *capacity != "" {
		n, err := strconv.ParseInt(*capacity, 10, 64)
		if err != nil {
			return fmt.Errorf("cli: rooms %s: %w", verb, errors.New("--capacity must be a whole number"))
		}
		people = &n
	}
	create := schema.CreateTemporaryRoomRequestV1{Name: *name, Capacity: people}
	if *inviteOnly {
		create.Access = schema.TemporaryRoomInviteOnly
	}
	set := schema.PutTemporaryRoomRequestV1{Capacity: people}
	if named {
		set.Name = name
	}
	// The check the server makes, so a request it would refuse is not sent.
	check := create.Validate
	if verb == "set" {
		check = set.Validate
	}
	if err := check(); err != nil {
		return fmt.Errorf("cli: rooms %s: %w", verb, err)
	}
	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	out := channelsOutput{stdout: stdout, asJSON: *asJSON}
	if verb == "create" {
		resp, err := client.CreateTemporaryRoom(ctx, pos[0], create)
		if err != nil {
			return refused(err, lines)
		}
		if out.asJSON {
			return out.json(resp)
		}
		return out.say("started %s\n", roomLine(resp.Channel))
	}
	id, err := roomID(ctx, client, pos[0], lines)
	if err != nil {
		return err
	}
	resp, err := client.PutTemporaryRoom(ctx, id, set)
	if err != nil {
		return refused(err, lines)
	}
	if out.asJSON {
		return out.json(resp)
	}
	return out.say("%s\n", roomLine(resp.Channel))
}

// roomPositionals parses args and returns what is no flag. Flags may follow
// the positionals.
func roomPositionals(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos, rest = append(pos, fs.Arg(0)), fs.Args()[1:]
	}
}

// roomLine is a room as the commands say it: "room <name> (id <id>): <access>,
// up to <n> people".
func roomLine(ch schema.ChannelV0) string {
	return fmt.Sprintf("room %s (id %d): %s, up to %d people", safeLine(ch.Name), ch.ID,
		either(ch.Visibility == schema.ChannelPrivate, "invite only", "anyone in the community may join"), ch.Capacity)
}

// roomID finds the room named name in the channel directory, since the route
// takes an id. One that is not there is said as the route's 404 is.
func roomID(ctx context.Context, client *Client, name string, lines refusalLines) (int64, error) {
	list, err := client.ChannelDirectory(ctx, false)
	if err != nil {
		return 0, refused(err, lines)
	}
	for _, ch := range list.Channels {
		if ch.Name == name {
			return ch.ID, nil
		}
	}
	return 0, &refusalError{line: lines["channel_not_found"]}
}
