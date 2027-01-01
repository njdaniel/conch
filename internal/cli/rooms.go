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

// `conch rooms create|set|end|messages` (Permissions V2 B3, issues #3234 and
// #3236; the other subcommands are room_access.go's): starting a temporary
// voice room from a lobby, and its owner's changes to its name and capacity,
// over POST /v1/channels/{lobby}/temporary-rooms and PUT
// /v1/temporary-rooms/{id}; ending it, over DELETE of the same; and reading a
// closed one, over GET /v1/temporary-rooms/{id}/messages. The server decides
// who may; a refusal is printed in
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
		schema.ErrorCodeVoiceNotConfigured: errVoiceNotConfigured.Error() + ", and a temporary room needs it",
	},
	"set": {
		"forbidden":                             "only the room's owner, or an operator holding manage_channels, may change it",
		"channel_not_found":                     "no such temporary room, or you are not in it",
		"channel_exists":                        "there is already a channel with that name, perhaps one you are not in; choose another name",
		"channel_archived":                      "the room is closed",
		schema.ErrorCodeTemporaryRoomQuota:      roomQuota,
		schema.ErrorCodeTemporaryRoomNotAllowed: "a temporary room cannot be changed that way",
	},
	"end": {
		"forbidden":         "only the room's owner, a manager of its lobby, or an operator holding manage_channels, may end it",
		"channel_not_found": "no such temporary room, or you may not see it; one that is not in your channel list is ended by its id",
	},
	"messages": {
		"forbidden":                             closedRoomReaders,
		schema.ErrorCodePermissionDenied:        closedRoomReaders,
		"channel_not_found":                     "no such temporary room; name a closed one by its id, which the audit log gives as channel:<id>",
		schema.ErrorCodeTemporaryRoomNotAllowed: "the room is still open; its messages are read this way once it has closed",
	},
}

const closedRoomReaders = "only an operator holding manage_channels or read_audit_log may read a closed room"

var roomsUsage = map[string]string{
	"create":   "conch rooms create [--server <url>] [--json] [--name <name>] [--invite-only] [--capacity <n>] <lobby>",
	"set":      "conch rooms set [--server <url>] [--json] [--name <name>] [--capacity <n>] <room>",
	"join":     "conch rooms join [--server <url>] [--json] [--confirm] <room>",
	"add":      "conch rooms add [--server <url>] <room> <principal-id>",
	"remove":   "conch rooms remove [--server <url>] <room> <principal-id>",
	"ban":      "conch rooms ban [--server <url>] <room> <principal-id>",
	"unban":    "conch rooms unban [--server <url>] <room> <principal-id>",
	"bans":     "conch rooms bans [--server <url>] [--json] <room>",
	"owner":    "conch rooms owner [--server <url>] <room or id> <principal-id>",
	"access":   "conch rooms access [--server <url>] [--json] <room> member-visible|invite-only",
	"end":      "conch rooms end [--server <url>] <room or id>",
	"messages": "conch rooms messages [--server <url>] [--json] [--after <id>] [--limit <n>] <room id>",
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

// PutTemporaryRoomOwner makes a person in a temporary room its owner (PUT
// /v1/temporary-rooms/{id}/owner).
func (c *Client) PutTemporaryRoomOwner(ctx context.Context, id, principalID int64) error {
	return c.roundTrip(ctx, "change the owner of a temporary room", http.MethodPut, c.resolve("v1", "temporary-rooms", strconv.FormatInt(id, 10), "owner"), schema.PutTemporaryRoomOwnerRequestV1{PrincipalID: principalID}, nil)
}

// EndTemporaryRoom closes a temporary room (DELETE /v1/temporary-rooms/{id}).
func (c *Client) EndTemporaryRoom(ctx context.Context, id int64) error {
	return c.roundTrip(ctx, "end temporary room", http.MethodDelete, c.resolve("v1", "temporary-rooms", strconv.FormatInt(id, 10)), nil, nil)
}

// ClosedRoomMessages returns one page of the messages of a closed temporary
// room, ascending by id from after (GET /v1/temporary-rooms/{id}/messages).
func (c *Client) ClosedRoomMessages(ctx context.Context, id, after int64, limit int) (schema.ListMessagesResponseV2, error) {
	endpoint := c.resolve("v1", "temporary-rooms", strconv.FormatInt(id, 10), "messages")
	query := endpoint.Query()
	query.Set("after", strconv.FormatInt(after, 10))
	query.Set("limit", strconv.Itoa(limit))
	endpoint.RawQuery = query.Encode()
	result := messagesV2Doc{rows: pageRows(limit, maxMessagePage)}
	if err := c.roundTrip(ctx, "read closed room", http.MethodGet, endpoint, nil, &result); err != nil {
		return schema.ListMessagesResponseV2{}, err
	}
	return result.ListMessagesResponseV2, nil
}

func runRooms(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	const verbs = "create, set, join, add, remove, ban, unban, bans, access, owner, end, messages"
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
	switch verb {
	case "end":
		return runRoomsEnd(ctx, args[1:], stdout, stderr)
	case "messages":
		return runRoomsMessages(ctx, args[1:], stdout, stderr)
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
	target, err := roomArg(fs, verb, args[1:], map[string]string{"create": "lobby", "set": "room"}[verb])
	if err != nil {
		return err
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
		resp, err := client.CreateTemporaryRoom(ctx, target, create)
		if err != nil {
			return refused(err, lines)
		}
		if out.asJSON {
			return out.json(resp)
		}
		return out.say("started %s\n", roomLine(resp.Channel))
	}
	id, err := roomID(ctx, client, target, lines)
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

// roomArg parses args, whose flags may follow the one argument, called what,
// and returns that argument.
func roomArg(fs *flag.FlagSet, verb string, args []string, what string) (string, error) {
	pos, err := roomPositionals(fs, args)
	if err != nil {
		return "", fmt.Errorf("cli: rooms %s: %w", verb, err)
	}
	if len(pos) != 1 || pos[0] == "" {
		return "", fmt.Errorf("cli: rooms %s: expected <%s> (usage: %s)", verb, what, roomsUsage[verb])
	}
	return pos[0], nil
}

// runRoomsEnd is `conch rooms end`. A room is named as in the channel list or,
// for a lobby's manager who does not see it there, by its id.
func runRoomsEnd(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("rooms end", stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	target, err := roomArg(fs, "end", args, "room or id")
	if err != nil {
		return err
	}
	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	lines := roomRefusals["end"]
	id, err := roomIDOrNumber(ctx, client, target, lines)
	if err != nil {
		return err
	}
	if err := client.EndTemporaryRoom(ctx, id); err != nil {
		return refused(err, lines)
	}
	_, err = fmt.Fprintf(stdout, "ended room %s\n", safeLine(target))
	return err
}

// runRoomsMessages is `conch rooms messages`: one page of a closed room, in the
// format tail prints, for a moderator. Each run is one read in the audit log.
// A closed room is in no channel list, so it is named by its id.
func runRoomsMessages(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("rooms messages", stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	asJSON := fs.Bool("json", false, "print the server's response document")
	after := fs.Int64("after", 0, "start after this message id")
	limit := fs.Int("limit", maxMessagePage, "how many messages, 1 to 100")
	target, err := roomArg(fs, "messages", args, "room id")
	if err != nil {
		return err
	}
	id, err := strconv.ParseInt(target, 10, 64)
	if err != nil || id <= 0 {
		return errors.New("cli: rooms messages: <room id> must be a number; the audit log names a closed room as channel:<id>")
	}
	if *after < 0 || *limit < 1 || *limit > maxMessagePage {
		return fmt.Errorf("cli: rooms messages: --after must be a message id and --limit from 1 to %d", maxMessagePage)
	}
	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	page, err := client.ClosedRoomMessages(ctx, id, *after, *limit)
	if err != nil {
		return refused(err, roomRefusals["messages"])
	}
	if *asJSON {
		return channelsOutput{stdout: stdout, asJSON: true}.json(page)
	}
	for _, message := range page.Messages {
		if _, err := fmt.Fprintln(stdout, messageLine(message, nil)); err != nil {
			return err
		}
	}
	if page.NextAfter > 0 {
		_, err = fmt.Fprintf(stderr, "more: --after %d\n", page.NextAfter)
	}
	return err
}

// roomLine is a room as the commands say it: "room <name> (id <id>): <access>,
// up to <n> people".
func roomLine(ch schema.ChannelV0) string {
	return fmt.Sprintf("room %s (id %d): %s, up to %d people", safeLine(ch.Name), ch.ID,
		either(ch.Visibility == schema.ChannelPrivate, "invite only", "anyone in the community may join"), ch.Capacity)
}

// roomIDOrNumber is roomID for the commands a lobby's manager may use on a room
// that is not in their channel list: a target that is no name there and is a
// number is the room's id.
func roomIDOrNumber(ctx context.Context, client *Client, target string, lines refusalLines) (int64, error) {
	id, err := roomID(ctx, client, target, lines)
	if err == nil {
		return id, nil
	}
	n, perr := strconv.ParseInt(target, 10, 64)
	var missing *refusalError
	if perr != nil || n <= 0 || !errors.As(err, &missing) || missing.line != lines["channel_not_found"] {
		return 0, err
	}
	return n, nil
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
