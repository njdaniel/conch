package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/njdaniel/conch/pkg/schema"
)

// `conch rooms join|add|remove|ban|unban|bans|access|owner` (Permissions V2
// B3f, issue #3235, and B3h, issue #3237): who is in a temporary room, and who
// owns it. Joining is POST /v1/temporary-rooms/{id}/join, access is PUT
// /v1/temporary-rooms/{id} and owner is PUT /v1/temporary-rooms/{id}/owner;
// the rest are the channel's own member and ban routes, which a room answers
// by its rules. `conch channels leave` and `conch channels members` serve a
// room as they serve any channel.

// roomManager is the 403 of the routes only a room's owner or a holder of
// manage_channels passes. The manager of the lobby is refused too, but on most
// of them only while the room has an owner, so the line says that much.
const roomManager = "only the room's owner, or an operator holding manage_channels, may do this, and not to an operator or an owner; a manager of its lobby may not let people in, and may do the rest only while the room has no owner"

// notInRoom is the 404 of a room: gone, invite-only and the caller outside it,
// or never there. The server does not say which.
const notInRoom = "no such temporary room, or you are not in it"

// roomPeople is the lines of the commands that name a person.
var roomPeople = refusalLines{
	"forbidden":         roomManager,
	"channel_not_found": notInRoom,
	"channel_archived":  "the room is closed",
	// One answer for everybody an add cannot reach.
	"principal_not_found":                         "that person cannot be added: no such person, one you may not know, or one who may not come in",
	schema.ErrorCodeRoomFull:                      "the room is full",
	schema.ErrorCodeTemporaryRoomNotAllowed:       "a temporary room does not allow that: its owner adds no agents, and nobody adds a guest or a person who may not use voice",
	schema.ErrorCodeOperatorJoinNeedsConfirmation: "this server uses the Private member profile: adding yourself to an invite-only room by operator standing needs confirming, which this command does not do; use 'conch admin member add --confirm'",
}

// roomAccessVerbs are the subcommands of this file: what follows <room>, and
// the lines of their refusals.
var roomAccessVerbs = map[string]struct {
	arg   string // "" when the room is all
	lines refusalLines
}{
	"join": {"", refusalLines{
		"forbidden":                                   communityOnly,
		"channel_not_found":                           "no such temporary room, or it is invite-only: its owner must add you",
		schema.ErrorCodeChannelNotJoinable:            "you may not join this room: you were removed from it or from its lobby, or its lobby is not open to you",
		schema.ErrorCodeRoomFull:                      "the room is full",
		schema.ErrorCodeOperatorJoinNeedsConfirmation: "this server uses the Private member profile: this room was opened by operator standing, so joining it by operator standing needs confirming, and its owner is told. Run it again with --confirm",
	}},
	"add":    {"principal-id", roomPeople},
	"remove": {"principal-id", roomPeople},
	"ban":    {"principal-id", roomPeople},
	"unban":  {"principal-id", refusalLines{"forbidden": "only the room's owner may lift a ban they made; an operator holding manage_channels may lift any", "channel_not_found": notInRoom}},
	"bans":   {"", refusalLines{"forbidden": roomManager, "channel_not_found": notInRoom}},
	"owner": {"principal-id", refusalLines{
		"forbidden":                             "only a manager of the room's lobby, or an operator holding manage_channels, may say who owns it",
		"channel_not_found":                     notInRoom + "; one that is not in your channel list is named by its id",
		"channel_archived":                      "the room is closed",
		schema.ErrorCodeTemporaryRoomNotAllowed: "this person cannot own the room now: it must be a person who is in its voice, is in its lobby, may start temporary rooms and does not own as many as the limit",
	}},
	"access": {"member-visible|invite-only", refusalLines{"forbidden": roomManager, "channel_not_found": notInRoom, "channel_archived": "the room is closed"}},
}

// JoinTemporaryRoom joins a member-visible temporary room (POST
// /v1/temporary-rooms/{id}/join), or says the caller is already in it.
func (c *Client) JoinTemporaryRoom(ctx context.Context, id int64, request schema.JoinChannelRequestV1) (schema.JoinChannelResponseV1, error) {
	var result schema.JoinChannelResponseV1
	if err := c.roundTrip(ctx, "join temporary room", http.MethodPost, c.resolve("v1", "temporary-rooms", strconv.FormatInt(id, 10), "join"), request, &result); err != nil {
		return schema.JoinChannelResponseV1{}, err
	}
	return result, nil
}

func runRoomAccess(ctx context.Context, verb string, args []string, stdout, stderr io.Writer) error {
	v := roomAccessVerbs[verb]
	fs := newFlagSet("rooms "+verb, stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	asJSON := new(bool)
	if verb == "join" || verb == "bans" || verb == "access" { // the others' answers have no document
		asJSON = fs.Bool("json", false, "print the server's response document")
	}
	confirm := new(bool)
	if verb == "join" {
		confirm = fs.Bool("confirm", false, "confirm joining, by operator standing, a room opened by operator standing on a server with the Private member profile; its owner is told")
	}
	pos, err := roomPositionals(fs, args)
	if err != nil {
		return fmt.Errorf("cli: rooms %s: %w", verb, err)
	}
	want, takes := 1, "<room>"
	if v.arg != "" {
		want, takes = 2, "<room> <"+v.arg+">"
	}
	if len(pos) != want || pos[0] == "" {
		return fmt.Errorf("cli: rooms %s: expected %s (usage: %s)", verb, takes, roomsUsage[verb])
	}
	var who int64
	var access schema.TemporaryRoomAccess
	switch v.arg {
	case "":
	case "principal-id":
		if who, err = positiveID(pos[1]); err != nil {
			return fmt.Errorf("cli: rooms %s: the principal id must be a positive integer; 'conch channels members' lists those in the room", verb)
		}
	default:
		switch pos[1] {
		case "member-visible":
			access = schema.TemporaryRoomMemberVisible
		case "invite-only":
			access = schema.TemporaryRoomInviteOnly
		default:
			return fmt.Errorf("cli: rooms access: expected member-visible or invite-only (usage: %s)", roomsUsage[verb])
		}
	}
	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	out := channelsOutput{stdout: stdout, asJSON: *asJSON}
	room := safeLine(pos[0])
	switch verb {
	case "add":
		if err := client.PutChannelMember(ctx, pos[0], who); err != nil {
			return refused(err, v.lines)
		}
		return out.say("principal %d is in room %s\n", who, room)
	case "remove":
		if err := client.RemoveChannelMember(ctx, pos[0], who); err != nil {
			return refused(err, v.lines)
		}
		return out.say("principal %d is out of room %s; they may join again while anyone may\n", who, room)
	case "ban":
		if err := client.BanChannelMember(ctx, pos[0], who); err != nil {
			return refused(err, v.lines)
		}
		return out.say("principal %d is out of room %s and may not come back; its lobby is unaffected\n", who, room)
	case "unban":
		if err := client.UnbanChannelMember(ctx, pos[0], who); err != nil {
			return refused(err, v.lines)
		}
		return out.say("principal %d is not banned from room %s; they are not put back in\n", who, room)
	case "bans":
		resp, err := client.ListChannelBans(ctx, pos[0])
		if err != nil {
			return refused(err, v.lines)
		}
		if out.asJSON {
			return out.json(resp)
		}
		return printBans(out.say, room, resp)
	}
	if verb == "owner" {
		id, err := roomIDOrNumber(ctx, client, pos[0], v.lines)
		if err != nil {
			return err
		}
		if err := client.PutTemporaryRoomOwner(ctx, id, who); err != nil {
			return refused(err, v.lines)
		}
		return out.say("principal %d owns room %s\n", who, room)
	}
	id, err := roomID(ctx, client, pos[0], v.lines)
	if err != nil {
		return err
	}
	if verb == "join" {
		resp, err := client.JoinTemporaryRoom(ctx, id, schema.JoinChannelRequestV1{ConfirmOperatorStanding: *confirm})
		if err != nil {
			return refused(err, v.lines)
		}
		if out.asJSON {
			return out.json(resp)
		}
		return out.say("you are in room %s\n", safeLine(resp.Channel.Name))
	}
	resp, err := client.PutTemporaryRoom(ctx, id, schema.PutTemporaryRoomRequestV1{Access: &access})
	if err != nil {
		return refused(err, v.lines)
	}
	if out.asJSON {
		return out.json(resp)
	}
	return out.say("%s\n", roomLine(resp.Channel))
}
