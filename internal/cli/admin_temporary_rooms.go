package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"strconv"

	"github.com/njdaniel/conch/pkg/schema"
)

// `conch admin temporary-rooms settings` (Permissions V2 B3d, issue #3233):
// the switch for temporary rooms and their grace period, over GET and PUT
// /v1/temporary-rooms/settings. The four quotas are set with `conch admin
// permissions limits set`, and a lobby is marked with `conch admin channel
// settings --lobby on`.

// roomOpts are the flags of `temporary-rooms settings`.
type roomOpts struct {
	enable, disable bool
	// grace is a number of seconds, or "" (not given).
	grace string
}

func bindTemporaryRoomSettings(fs *flag.FlagSet, o *adminOpts) {
	fs.BoolVar(&o.rooms.enable, "enable", false, "let members with the permission start temporary rooms")
	fs.BoolVar(&o.rooms.disable, "disable", false, "stop temporary rooms")
	fs.StringVar(&o.rooms.grace, "grace", "", "how many seconds an empty room lasts before it closes")
}

var temporaryRoomRefusals = refusalLines{
	"forbidden": operatorOnly,
}

// temporaryRoomDisclosure is said wherever the settings are shown (03-design
// §6.2): what turning the feature on lets members do.
const temporaryRoomDisclosure = "Members who can start rooms can make them invite-only, with a chat only the people they add can read, while the room lasts."

// TemporaryRoomSettings reads the temporary-room settings (GET
// /v1/temporary-rooms/settings).
func (c *Client) TemporaryRoomSettings(ctx context.Context) (schema.TemporaryRoomSettingsV1, error) {
	var result schema.TemporaryRoomSettingsV1
	if err := c.roundTrip(ctx, "read temporary-room settings", http.MethodGet, c.resolve("v1", "temporary-rooms", "settings"), nil, &result); err != nil {
		return schema.TemporaryRoomSettingsV1{}, err
	}
	return result, nil
}

// PutTemporaryRoomSettings changes the settings the request gives (PUT
// /v1/temporary-rooms/settings, change_server_settings).
func (c *Client) PutTemporaryRoomSettings(ctx context.Context, request schema.PutTemporaryRoomSettingsRequestV1) (schema.TemporaryRoomSettingsV1, error) {
	var result schema.TemporaryRoomSettingsV1
	if err := c.roundTrip(ctx, "write temporary-room settings", http.MethodPut, c.resolve("v1", "temporary-rooms", "settings"), request, &result); err != nil {
		return schema.TemporaryRoomSettingsV1{}, err
	}
	return result, nil
}

// temporaryRoomSettingsRequest builds the change from the flags and checks it
// as the server will. ok is false when no flag was given, which is a read.
func temporaryRoomSettingsRequest(o roomOpts) (req schema.PutTemporaryRoomSettingsRequestV1, ok bool, err error) {
	if o.enable && o.disable {
		return req, false, errors.New("give --enable or --disable, not both")
	}
	if o.enable || o.disable {
		req.Enabled = &o.enable
	}
	if o.grace != "" {
		n, err := strconv.ParseInt(o.grace, 10, 64)
		if err != nil {
			return req, false, errors.New("--grace must be a whole number of seconds")
		}
		req.GraceSeconds = &n
	}
	if req.Enabled == nil && req.GraceSeconds == nil {
		return req, false, nil
	}
	return req, true, req.Validate()
}

// adminTemporaryRoomSettings prints the settings, after changing them when a
// flag asks for that.
func adminTemporaryRoomSettings(ctx context.Context, r *adminRun) error {
	req, write, err := temporaryRoomSettingsRequest(r.opts.rooms)
	if err != nil {
		return fmt.Errorf("cli: admin temporary-rooms settings: %w", err)
	}
	var out schema.TemporaryRoomSettingsV1
	if write {
		out, err = r.client.PutTemporaryRoomSettings(ctx, req)
	} else {
		out, err = r.client.TemporaryRoomSettings(ctx)
	}
	if err != nil {
		return refused(err, temporaryRoomRefusals)
	}
	if r.opts.asJSON {
		return r.printJSON(out)
	}
	if err := r.say("temporary rooms: %s\ngrace: %d seconds\n", onOffText(out.Enabled), out.GraceSeconds); err != nil {
		return err
	}
	if !out.Available {
		if err := r.say("%s\n", temporaryRoomsUnavailable); err != nil {
			return err
		}
	}
	if n := out.RoomsOpen; n != nil && *n > 0 {
		if err := r.say("%s\n", temporaryRoomsOpenLine(*n)); err != nil {
			return err
		}
	}
	return r.say("%s\n", temporaryRoomDisclosure)
}

// temporaryRoomsUnavailable is said of a server from before temporary rooms,
// whose version makes none, whatever the switch says (issue #3258): the browser
// says the same.
const temporaryRoomsUnavailable = "not available on this server yet: these settings count once a later release adds temporary rooms"

// temporaryRoomsOpenLine is how many temporary rooms are open now, as the
// browser says it. Switching the feature off closes them.
func temporaryRoomsOpenLine(n int64) string {
	if n == 1 {
		return "1 temporary room is open"
	}
	return fmt.Sprintf("%d temporary rooms are open", n)
}

// lobbyOpts are the lobby flags of `channel settings`.
type lobbyOpts struct {
	// mark is on, off or "" (not given).
	mark string
	// name, capacity and access are the room template's fields, "" when not
	// given; clear asks for no template.
	name, capacity, access string
	clear                  bool
}

func bindLobby(fs *flag.FlagSet, o *lobbyOpts) {
	fs.StringVar(&o.mark, "lobby", "", "on or off: whether people start temporary rooms from the channel (a lobby is public); off drops its room template")
	fs.StringVar(&o.name, "room-name", "", "room template: the name a new room starts with; {owner} is the person starting it")
	fs.StringVar(&o.capacity, "room-capacity", "", "room template: how many people a new room admits")
	fs.StringVar(&o.access, "room-access", "", "room template: member_visible or invite_only")
	fs.BoolVar(&o.clear, "no-room-template", false, "remove the lobby's room template")
}

// lobbyRequest adds the lobby flags to req. A template is sent whole: the
// flags given are the template, and a field left out is not set in it.
func lobbyRequest(req *schema.ChannelSettingsRequestV1, o lobbyOpts) error {
	var err error
	if req.TemporaryRoomLobby, err = onOff("lobby", o.mark); err != nil {
		return err
	}
	given := o.name != "" || o.capacity != "" || o.access != ""
	if given && o.clear {
		return errors.New("give --no-room-template or the room template's fields, not both")
	}
	if !given && !o.clear {
		return nil
	}
	t := schema.TemporaryRoomTemplateV1{NamePattern: o.name, DefaultAccess: schema.TemporaryRoomAccess(o.access)}
	if o.capacity != "" {
		n, err := strconv.ParseInt(o.capacity, 10, 64)
		if err != nil {
			return errors.New("--room-capacity must be a whole number")
		}
		t.DefaultCapacity = &n
	}
	req.TemporaryRoomTemplate = &t
	return nil
}

// sayLobby says what a change did to the lobby mark and its template, from
// the server's answer.
func (r *adminRun) sayLobby(req schema.ChannelSettingsRequestV1, ch schema.ChannelV0) error {
	name := safeLine(ch.Name)
	if req.TemporaryRoomLobby != nil {
		if err := r.say("channel %s is %s\n", name, either(ch.TemporaryRoomLobby, "now a lobby: temporary rooms start from it when they are on", "not a lobby")); err != nil {
			return err
		}
	}
	if req.TemporaryRoomTemplate == nil {
		return nil
	}
	t := ch.TemporaryRoomTemplate
	if t == nil {
		return r.say("channel %s has no room template\n", name)
	}
	line := ""
	if t.NamePattern != "" {
		line += " name " + strconv.Quote(safeLine(t.NamePattern))
	}
	if t.DefaultCapacity != nil {
		line += fmt.Sprintf(" capacity %d", *t.DefaultCapacity)
	}
	if t.DefaultAccess != "" {
		line += " access " + safeLine(string(t.DefaultAccess))
	}
	return r.say("channel %s room template:%s\n", name, line)
}
