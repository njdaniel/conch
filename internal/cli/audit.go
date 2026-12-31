package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/njdaniel/conch/pkg/schema"
)

// ExportAudit streams GET /v1/audit to w exactly as the server sends it: JSON
// Lines of conch.audit_event.v1, not decoded and not re-encoded. after is the
// last id already held (0 for the start); a limit of 0 means no limit, which
// the server ends at the last id when the request began. A refusal is the
// server's error and nothing is written to w.
func (c *Client) ExportAudit(ctx context.Context, after, limit int64, w io.Writer) error {
	endpoint := c.resolve("v1", "audit")
	q := url.Values{}
	if after > 0 {
		q.Set("after", strconv.FormatInt(after, 10))
	}
	if limit > 0 {
		q.Set("limit", strconv.FormatInt(limit, 10))
	}
	endpoint.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return fmt.Errorf("cli: create audit export request: %w", err)
	}
	resp, err := c.do(req)
	if err != nil {
		return fmt.Errorf("cli: audit export: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return c.decodeError(resp)
	}
	// Copied as it arrives: the trail is never held whole.
	if _, err := io.Copy(w, resp.Body); err != nil {
		return fmt.Errorf("cli: audit export: %w", err)
	}
	return nil
}

func runAudit(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("cli: audit requires a subcommand (export)")
	}
	switch args[0] {
	case "export":
		return runAuditExport(ctx, args[1:], stdout, stderr)
	default:
		return fmt.Errorf("cli: unknown audit subcommand %q", args[0])
	}
}

func runAuditExport(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("audit export", stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	after := fs.Int64("after", 0, "export only events with an id above this")
	limit := fs.Int64("limit", 0, "export at most this many events")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("cli: audit export: %w", err)
	}
	if fs.NArg() != 0 {
		return errors.New("cli: audit export takes no positional arguments")
	}
	given := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if *after < 0 {
		return errors.New("cli: audit export: --after must not be negative")
	}
	// An explicit --limit 0 is a mistake, not "no limit": leave the flag out
	// for that, as the server also refuses limit=0.
	if *limit < 0 || (given["limit"] && *limit == 0) {
		return errors.New("cli: audit export: --limit must be a positive integer")
	}
	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	if err := client.ExportAudit(ctx, *after, *limit, stdout); err != nil {
		return &serverText{msg: safeLine(err.Error()), err: err}
	}
	return nil
}

// PermissionAuditFilter selects one page of the permission audit view. A
// zero field is left to the server: every category, the newest rows, its
// default page size.
type PermissionAuditFilter struct {
	Category string
	Before   int64
	Limit    int
}

// PermissionAudit reads one page of GET /v1/audit/permissions (Permissions
// V2 B7a-4, issue #3253): audit rows of one category, newest first, and the
// activity counts.
func (c *Client) PermissionAudit(ctx context.Context, f PermissionAuditFilter) (schema.PermissionAuditPageV1, error) {
	endpoint := c.resolve("v1", "audit", "permissions")
	q := url.Values{}
	if f.Category != "" {
		q.Set("category", f.Category)
	}
	if f.Before > 0 {
		q.Set("before", strconv.FormatInt(f.Before, 10))
	}
	if f.Limit > 0 {
		q.Set("limit", strconv.Itoa(f.Limit))
	}
	endpoint.RawQuery = q.Encode()
	var page schema.PermissionAuditPageV1
	if err := c.roundTrip(ctx, "permission audit", http.MethodGet, endpoint, nil, &page); err != nil {
		return schema.PermissionAuditPageV1{}, err
	}
	if err := page.Validate(); err != nil {
		return schema.PermissionAuditPageV1{}, fmt.Errorf("cli: permission audit: %w", err)
	}
	if page.Events == nil {
		page.Events = []schema.AuditEventV1{}
	}
	return page, nil
}

// permissionAuditOpts holds the flags of `admin audit permissions`.
type permissionAuditOpts struct {
	category string
	before   int64
	limit    int
}

func bindPermissionAudit(fs *flag.FlagSet, o *adminOpts) {
	fs.StringVar(&o.permissionAudit.category, "category", "", "only rows of this category: "+strings.Join(schema.Vocabularies["PermissionAuditCategory"], ", ")+" (default all)")
	fs.Int64Var(&o.permissionAudit.before, "before", 0, "only rows with an id below this: the next page's cursor")
	fs.IntVar(&o.permissionAudit.limit, "limit", 0, fmt.Sprintf("at most this many rows, 1 to %d (default %d)", schema.MaxPermissionAuditLimit, schema.DefaultPermissionAuditLimit))
}

// permissionAuditRefusals are the view's own words for its refusals.
var permissionAuditRefusals = refusalLines{
	"forbidden": "only an operator who holds read_audit_log may read the permission audit view",
}

// adminAuditPermissions prints one page of the permission audit view, one
// line per row, newest first:
// `<id> <created_at> <action> actor <actor>[ sponsor <sponsor>] subject <subject|-> <detail|->`
// (the detail last, as it may hold spaces), then the activity counts and,
// when there is more, the --before that reads the next page.
func adminAuditPermissions(ctx context.Context, r *adminRun) error {
	o := r.opts.permissionAudit
	if o.category != "" && !schema.PermissionAuditCategory(o.category).Valid() {
		return fmt.Errorf("cli: admin audit permissions: --category must be one of: %s", strings.Join(schema.Vocabularies["PermissionAuditCategory"], ", "))
	}
	if o.before < 0 || (r.given["before"] && o.before == 0) {
		return errors.New("cli: admin audit permissions: --before must be a positive audit id")
	}
	if r.given["limit"] && (o.limit < 1 || o.limit > schema.MaxPermissionAuditLimit) {
		return fmt.Errorf("cli: admin audit permissions: --limit must be between 1 and %d", schema.MaxPermissionAuditLimit)
	}
	page, err := r.client.PermissionAudit(ctx, PermissionAuditFilter{Category: o.category, Before: o.before, Limit: o.limit})
	if err != nil {
		return refused(err, permissionAuditRefusals)
	}
	if r.opts.asJSON {
		return r.printJSON(page)
	}
	if len(page.Events) == 0 {
		if err := r.say("no %s rows\n", safeLine(string(page.Category))); err != nil {
			return err
		}
	}
	for _, e := range page.Events {
		sponsor := ""
		if e.Sponsor != "" {
			sponsor = " sponsor " + safeLine(e.Sponsor)
		}
		if err := r.say("%d %s %s actor %s%s subject %s %s\n", e.ID, formatTimestamp(e.CreatedAt), safeLine(e.Action),
			safeLine(e.Actor), sponsor, dashIfEmpty(safeLine(e.Subject)), dashIfEmpty(safeLine(e.Detail))); err != nil {
			return err
		}
	}
	if a := page.Activity; a != nil {
		if err := r.say("members created %d channel(s) in the last 7 days\n", a.MemberChannelsCreated7d); err != nil {
			return err
		}
		if n := a.TemporaryRoomsOpen; n != nil && *n > 0 {
			if err := r.say("%s\n", temporaryRoomsOpenLine(*n)); err != nil {
				return err
			}
		}
	}
	if page.NextBefore > 0 {
		return r.say("more: run again with --before %d\n", page.NextBefore)
	}
	return nil
}
