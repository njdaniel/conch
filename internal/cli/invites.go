package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// `conch invites request|requests|claim` (Permissions V2 phase B2b, issue
// #2949). A member who may not make member links asks for one; a holder of
// manage_members approves the request as an ordinary approval ('conch
// approve'); the requester then claims the link once. The claim's answer is
// the only place the link's code is ever shown.

const invitesVerbs = "request, requests, claim"

var linkRequestRefusals = refusalLines{
	schema.ErrorCodeLinkRequestsOff:         "this server takes no member link requests; ask an operator for a link",
	schema.ErrorCodeLinkRequestNotNeeded:    "you may make member links yourself: use 'conch admin invite create'",
	schema.ErrorCodeLinkRequestOpen:         "you already have an open request, or have made as many as a day allows; claim or wait for it ('conch invites requests')",
	schema.ErrorCodeLinkRequestNotFound:     "no such request of yours",
	schema.ErrorCodeApprovalNotApproved:     "that request has not been approved, so there is no link to claim yet ('conch invites requests')",
	schema.ErrorCodeApprovalRunWindowPassed: "the time to claim that link has passed; make a new request",
	schema.ErrorCodeApprovalAlreadyRun:      "that link was already claimed; its code is shown only once, so make a new request if you lost it",
	schema.ErrorCodeInviteNotAllowed:        "you may not make invite links; ask an operator",
	schema.ErrorCodeInviteAllowanceExceeded: "you have made as many invite links as you may; close one or ask an operator",
	schema.ErrorCodeInvitesPaused:           "invites are paused; an operator resumes them with 'conch admin invite resume'",
}

func runInvites(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("cli: invites requires a subcommand (%s)", invitesVerbs)
	}
	verb := args[0]
	switch verb {
	case "request", "requests", "claim":
	default:
		return fmt.Errorf("cli: unknown invites subcommand %q (want %s)", verb, invitesVerbs)
	}
	fs := newFlagSet("invites "+verb, stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	asJSON := fs.Bool("json", false, "print the server's response document")
	var note, expires *string
	var uses *int64
	if verb == "request" {
		note = fs.String("note", "", "a few words for whoever decides")
		uses = fs.Int64("uses", 0, fmt.Sprintf("how many people may use the link, 1 to %d (default %d)", schema.MaxMemberLinkRequestUses, schema.MaxMemberLinkRequestUses))
		expires = fs.String("expires", "", "how long the link lives after you claim it, such as 24h or 7d, up to 7d (default 7d)")
	}
	// Flags may follow the id.
	var pos []string
	for {
		if err := fs.Parse(args[1:]); err != nil {
			return fmt.Errorf("cli: invites %s: %w", verb, err)
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		args = append([]string{verb}, fs.Args()[1:]...)
	}
	usage := "cli: invites " + verb + ": usage: conch invites "
	switch verb {
	case "request":
		if len(pos) != 0 {
			return errors.New(usage + "request [--server <url>] [--json] [--note <text>] [--uses <1-5>] [--expires <duration up to 7d>]")
		}
	case "requests":
		if len(pos) != 0 {
			return errors.New(usage + "requests [--server <url>] [--json]")
		}
	case "claim":
		if len(pos) != 1 {
			return errors.New(usage + "claim [--server <url>] [--json] <request-id>")
		}
	}

	var req schema.CreateMemberLinkRequestRequestV1
	var id int64
	if verb == "request" {
		var err error
		if req, err = linkRequestFromFlags(*note, *uses, *expires); err != nil {
			return fmt.Errorf("cli: invites request: %w", err)
		}
	}
	if verb == "claim" {
		n, err := strconv.ParseInt(pos[0], 10, 64)
		if err != nil || n <= 0 {
			return errors.New("cli: invites claim: the request id must be a positive number (see 'conch invites requests')")
		}
		id = n
	}
	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	switch verb {
	case "request":
		got, err := client.RequestMemberLink(ctx, req)
		if err != nil {
			return refused(err, linkRequestRefusals)
		}
		if *asJSON {
			return json.NewEncoder(stdout).Encode(got)
		}
		_, err = fmt.Fprintf(stdout, "request %d %s\nA person who manages members decides it; check with 'conch invites requests', and when it is approved, run 'conch invites claim %d'.\n",
			got.ID, safeLine(string(got.State)), got.ID)
		return err
	case "requests":
		got, err := client.ListMemberLinkRequests(ctx)
		if err != nil {
			return refused(err, linkRequestRefusals)
		}
		if *asJSON {
			if got.Requests == nil {
				got.Requests = []schema.MemberLinkRequestV1{}
			}
			return json.NewEncoder(stdout).Encode(got)
		}
		return printLinkRequests(stdout, got)
	default:
		return claimLinkRequest(ctx, client, id, *asJSON, stdout, stderr)
	}
}

// linkRequestFromFlags builds the request body and checks it as the server
// would, so a mistake costs no request.
func linkRequestFromFlags(note string, uses int64, expires string) (schema.CreateMemberLinkRequestRequestV1, error) {
	req := schema.CreateMemberLinkRequestRequestV1{Note: note}
	if uses != 0 {
		req.MaxUses = &uses
	}
	if expires != "" {
		secs, err := parseLinkLifetime(expires)
		if err != nil {
			return req, err
		}
		req.ExpiresInSeconds = &secs
	}
	return req, req.Validate()
}

// parseLinkLifetime reads --expires as a length of time: a Go duration or a
// number of days (7d), in whole seconds.
func parseLinkLifetime(s string) (int64, error) {
	if days, ok := strings.CutSuffix(s, "d"); ok {
		if n, err := strconv.ParseInt(days, 10, 64); err == nil && n > 0 && n <= schema.MaxMemberLinkRequestExpirySeconds/86400 {
			return n * 86400, nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 && d%time.Second == 0 {
		return int64(d / time.Second), nil
	}
	return 0, errors.New("--expires must be a length of time such as 24h or 7d, between 1h and 7d")
}

// printLinkRequests prints
// `<id> <state> uses <n> lifetime <span> created <time> by <name>` per request,
// newest first, and under a request whose requester was braked the line that
// tells the decider so. The name is last because it may contain spaces.
func printLinkRequests(w io.Writer, list schema.MemberLinkRequestListV1) error {
	if !list.RequestsOn {
		if _, err := fmt.Fprintln(w, "link requests are off on this server"); err != nil {
			return err
		}
	}
	for _, r := range list.Requests {
		if _, err := fmt.Fprintf(w, "%d %s uses %d lifetime %s created %s by %s\n",
			r.ID, safeLine(string(r.State)), r.MaxUses, span(r.ExpiresInSeconds), formatTimestamp(r.CreatedAt), safeLine(r.RequesterName)); err != nil {
			return err
		}
		if r.RequesterBraked {
			if _, err := fmt.Fprintf(w, "  %s\n", brakeLine(r)); err != nil {
				return err
			}
		}
		if r.Note != "" {
			if _, err := fmt.Fprintf(w, "  note: %s\n", safeLine(r.Note)); err != nil {
				return err
			}
		}
	}
	return nil
}

// brakeLine says who turned a requester's invite permission off, and when.
func brakeLine(r schema.MemberLinkRequestV1) string {
	who, when := "an operator", "an unknown date"
	if r.BrakedByName != "" {
		who = safeLine(r.BrakedByName)
	}
	if r.BrakedAt != nil {
		when = r.BrakedAt.Time().Local().Format("2006-01-02")
	}
	return fmt.Sprintf("Their invite permission was turned off by %s on %s", who, when)
}

// claimLinkRequest mints the link and prints it once, as 'conch admin invite
// create' does: the link on stdout, a one-line summary on stderr, the code
// checked before it is printed and never in an error.
func claimLinkRequest(ctx context.Context, client *Client, id int64, asJSON bool, stdout, stderr io.Writer) error {
	resp, err := client.ClaimMemberLinkRequest(ctx, id)
	if err != nil {
		return refused(err, linkRequestRefusals)
	}
	if schema.ValidateInviteCode(resp.Code) != nil {
		return errors.New("cli: invites claim: the server returned a code in an unexpected form; it was not printed")
	}
	if asJSON {
		return json.NewEncoder(stdout).Encode(resp)
	}
	if _, err := fmt.Fprintln(stdout, client.resolve("app").String()+"/#/invite/"+resp.Code); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stderr, "invite %d %s %s expires %s; this link is shown once\n", resp.Invite.ID, safeLine(string(resp.Invite.Kind)),
		usesText(resp.Invite), linkExpiryText(resp.Invite))
	return err
}
