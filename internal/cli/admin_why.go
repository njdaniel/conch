package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strconv"

	"github.com/njdaniel/conch/pkg/schema"
)

// Who can, and why (Permissions V2 B7a-2, issue #3251): `conch admin why
// <member|agent> <action> [--channel <c>]` asks about someone else and
// `conch why <action> [--channel <c>]` about yourself. Both are clients of
// GET /v1/permissions/why (CLAUDE.md rule 4); the server decides who may ask
// about whom, and the answer is printed as it came.

// whyDoc is the answer, read no further than a small bound: a chain is a
// handful of short links.
type whyDoc struct{ schema.PermissionWhyResponseV1 }

func (whyDoc) maxBody() int64 { return listSlack }

// PermissionsWhy asks GET /v1/permissions/why. principal 0 asks about the
// caller; channel 0 names none.
func (c *Client) PermissionsWhy(ctx context.Context, principal int64, action schema.PermissionWhyAction, channel int64) (schema.PermissionWhyResponseV1, error) {
	endpoint := c.resolve("v1", "permissions", "why")
	q := url.Values{"action": {string(action)}}
	if principal > 0 {
		q.Set("principal", strconv.FormatInt(principal, 10))
	}
	if channel > 0 {
		q.Set("channel", strconv.FormatInt(channel, 10))
	}
	endpoint.RawQuery = q.Encode()
	var result whyDoc
	if err := c.roundTrip(ctx, "who can and why", "GET", endpoint, nil, &result); err != nil {
		return schema.PermissionWhyResponseV1{}, err
	}
	why := result.PermissionWhyResponseV1
	if err := why.Validate(); err != nil {
		return schema.PermissionWhyResponseV1{}, fmt.Errorf("cli: invalid who-can-and-why answer: %w", err)
	}
	if why.Action != action || why.Channel != channel || (principal > 0 && why.Principal != principal) {
		return schema.PermissionWhyResponseV1{}, errors.New("cli: invalid who-can-and-why answer: it is not for the question asked")
	}
	return why, nil
}

// whyAction checks the action locally, so a typo costs no request.
func whyAction(arg string) (schema.PermissionWhyAction, error) {
	a := schema.PermissionWhyAction(arg)
	if !a.Valid() {
		return "", fmt.Errorf("unknown action %s (one of the server permissions, or read, post, join_voice, talk, share_screen_in, use_camera_in, manage_channel, decide_approvals)", safeLine(strconv.Quote(arg)))
	}
	return a, nil
}

// resolveWhyChannel names a channel by id or by name: a name among the
// caller's own channels, then among every channel the directory shows.
func resolveWhyChannel(ctx context.Context, client *Client, arg string) (int64, error) {
	if arg == "" {
		return 0, nil
	}
	if id, err := strconv.ParseInt(arg, 10, 64); err == nil {
		if id <= 0 {
			return 0, errors.New("cli: a channel id must be a positive integer")
		}
		return id, nil
	}
	mine, err := client.ListChannels(ctx)
	if err != nil {
		return 0, err
	}
	for _, ch := range mine.Channels {
		if ch.Name == arg {
			return ch.ID, nil
		}
	}
	dir, err := client.ChannelDirectory(ctx, true)
	if err != nil {
		return 0, err
	}
	for _, ch := range dir.Channels {
		if ch.Name == arg {
			return ch.ID, nil
		}
	}
	return 0, fmt.Errorf("cli: no channel named %s that you can see", safeLine(strconv.Quote(arg)))
}

// resolveWhyPrincipal names a person or an agent by id or by name, from the
// principal list.
func resolveWhyPrincipal(ctx context.Context, r *adminRun, arg string) (int64, error) {
	if id, err := strconv.ParseInt(arg, 10, 64); err == nil {
		if id <= 0 {
			return 0, errors.New("cli: admin why: an id must be a positive integer")
		}
		return id, nil
	}
	all, err := allPrincipals(ctx, r, "why")
	if err != nil {
		return 0, err
	}
	var found int64
	for _, p := range all {
		if p.Name != arg {
			continue
		}
		if found != 0 {
			return 0, fmt.Errorf("cli: admin why: more than one principal is named %s: give its id", safeLine(strconv.Quote(arg)))
		}
		found = p.ID
	}
	if found == 0 {
		return 0, fmt.Errorf("cli: admin why: no member or agent is named %s", safeLine(strconv.Quote(arg)))
	}
	return found, nil
}

func bindWhyChannel(fs *flag.FlagSet, o *adminOpts) {
	fs.StringVar(&o.whyChannel, "channel", "", "the channel a channel act is asked about (name or id)")
}

// adminWhy is `conch admin why <member|agent> <action> [--channel <c>]`.
func adminWhy(ctx context.Context, r *adminRun) error {
	action, err := whyAction(r.pos[1])
	if err != nil {
		return fmt.Errorf("cli: admin why: %w", err)
	}
	principal, err := resolveWhyPrincipal(ctx, r, r.pos[0])
	if err != nil {
		return err
	}
	channel, err := resolveWhyChannel(ctx, r.client, r.opts.whyChannel)
	if err != nil {
		return err
	}
	why, err := r.client.PermissionsWhy(ctx, principal, action, channel)
	if err != nil {
		return err
	}
	if r.opts.asJSON {
		return r.printJSON(why)
	}
	return writeWhy(r.stdout, why)
}

// runWhy is `conch why <action> [--channel <c>] [--server <url>] [--json]`:
// the same question about yourself.
func runWhy(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	const usage = "usage: conch why [--server <url>] [--json] [--channel <c>] <action>"
	fs := newFlagSet("why", stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	asJSON := fs.Bool("json", false, "print the server's response document")
	channelArg := fs.String("channel", "", "the channel a channel act is asked about (name or id)")
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return fmt.Errorf("cli: why: %w (%s)", err, usage)
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(pos) != 1 {
		return fmt.Errorf("cli: why: expected <action> (%s)", usage)
	}
	action, err := whyAction(pos[0])
	if err != nil {
		return fmt.Errorf("cli: why: %w", err)
	}
	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	channel, err := resolveWhyChannel(ctx, client, *channelArg)
	if err != nil {
		return err
	}
	why, err := client.PermissionsWhy(ctx, 0, action, channel)
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(stdout).Encode(why)
	}
	return writeWhy(stdout, why)
}

// writeWhy prints the answer: "<action>: allowed|not allowed", then one line
// per link, "  yes|no <kind>: <detail>". Every server string goes through
// safeLine.
func writeWhy(w io.Writer, why schema.PermissionWhyResponseV1) error {
	verdict := "not allowed"
	if why.Allowed {
		verdict = "allowed"
	}
	where := ""
	if why.Channel > 0 {
		where = fmt.Sprintf(" in channel %d", why.Channel)
	}
	if _, err := fmt.Fprintf(w, "%s%s for principal %d: %s\n", safeLine(string(why.Action)), where, why.Principal, verdict); err != nil {
		return err
	}
	for _, l := range why.Chain {
		if _, err := fmt.Fprintf(w, "  %s %s: %s\n", either(l.Holds, "yes", "no"), safeLine(string(l.Kind)), safeLine(l.Detail)); err != nil {
			return err
		}
	}
	return nil
}
