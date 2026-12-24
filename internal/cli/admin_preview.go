package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/njdaniel/conch/pkg/schema"
)

func bindPreviewAs(fs *flag.FlagSet, o *adminOpts) {
	fs.StringVar(&o.previewAs, "preview-as", "", "read as this member (name or principal id)")
}

func resolvePreviewMember(ctx context.Context, client *Client, member string) (int64, error) {
	if id, err := strconv.ParseInt(member, 10, 64); err == nil {
		if id <= 0 {
			return 0, errors.New("cli: preview member id must be a positive integer")
		}
		return id, nil
	}
	if member == "" {
		return 0, errors.New("cli: preview member must be a name or positive principal id")
	}
	var after int64
	for page := 0; ; page++ {
		if page == maxDirectoryPages {
			return 0, errors.New("cli: preview member lookup: the server's pages do not end")
		}
		resp, err := client.DirectoryMembers(ctx, after, schema.MaxListPrincipalsLimit)
		if err != nil {
			return 0, err
		}
		var found int64
		for _, candidate := range resp.Members {
			if candidate.Name != member {
				continue
			}
			if found != 0 {
				return 0, fmt.Errorf("cli: preview member %s is listed more than once", safeLine(member))
			}
			found = candidate.ID
		}
		if found != 0 {
			return found, nil
		}
		if resp.After == 0 {
			return 0, fmt.Errorf("cli: no member %s in the directory", safeLine(strconv.Quote(member)))
		}
		if resp.After <= after {
			return 0, errors.New("cli: preview member lookup: the server's pages do not move forward")
		}
		after = resp.After
	}
}

func adminPreview(ctx context.Context, r *adminRun) error {
	id, err := resolvePreviewMember(ctx, r.client, r.pos[0])
	if err != nil {
		return err
	}
	preview, err := r.client.Preview(ctx, id)
	if err != nil {
		return err
	}
	channels, err := r.client.ListChannelsPreview(ctx, id)
	if err != nil {
		return err
	}
	// An agent without directory.read is refused the directory, as it would
	// be on its own credential (issue #3252): that refusal is part of its
	// view, so it is shown, not treated as a failure.
	directory, err := readDirectoryMembers(ctx, r, id)
	var refused *ServerError
	if err != nil && (preview.Kind != schema.PrincipalAgent || !errors.As(err, &refused) || refused.Status != http.StatusForbidden) {
		return err
	}
	if r.opts.asJSON {
		var third any = directory
		if refused != nil {
			third = schema.Error{Code: refused.Code, Message: refused.Message}
		}
		enc := json.NewEncoder(r.stdout)
		for _, document := range []any{preview, channels, third} {
			if err := enc.Encode(document); err != nil {
				return err
			}
		}
		return nil
	}
	return writeAdminPreview(r.stdout, preview, channels, directory, refused)
}

func writeAdminPreview(w io.Writer, preview schema.PreviewResponseV1, channels schema.ListChannelsResponse, directory schema.ServerMembersResponseV1, directoryRefused *ServerError) error {
	label := "member"
	if preview.Kind == schema.PrincipalAgent {
		label = "agent"
	}
	if _, err := fmt.Fprintf(w, "%s: %s (id %d)\nrole: %s\nowner: %t\n", label, safeLine(preview.Name), preview.ID, safeLine(string(preview.Role)), preview.Owner); err != nil {
		return err
	}
	permissions := make([]string, len(preview.Permissions))
	for i, permission := range preview.Permissions {
		permissions[i] = safeLine(string(permission))
	}
	if _, err := fmt.Fprintf(w, "permissions: %s\nchannels:\n", dashIfEmpty(strings.Join(permissions, ", "))); err != nil {
		return err
	}
	for _, channel := range channels.Channels {
		if _, err := fmt.Fprintf(w, "%d %s %s %s %s\n", channel.ID, safeLine(string(channel.Visibility)),
			either(channel.Manages, "manages", "-"), either(channel.Default, "default", "-"), safeLine(channel.Name)); err != nil {
			return err
		}
	}
	if preview.Agent != nil {
		if err := writeAdminPreviewAgent(w, *preview.Agent); err != nil {
			return err
		}
	}
	if directoryRefused != nil {
		_, err := fmt.Fprintf(w, "directory: refused (%s)\n", safeLine(directoryRefused.Code))
		return err
	}
	scope := directory.Scope
	if scope == "" {
		scope = schema.DirectoryScopeEveryone
	}
	if _, err := fmt.Fprintf(w, "directory: %s\nmembers:\n", safeLine(string(scope))); err != nil {
		return err
	}
	return writeDirectoryMembers(w, directory.Members)
}

// writeAdminPreviewAgent prints an agent target's block (issue #3252): its
// manifest's capabilities, channel grants (and how many are hidden from the
// caller), operator permissions, brakes, sponsor and suspended grants.
func writeAdminPreviewAgent(w io.Writer, a schema.PreviewAgentV1) error {
	names := func(values []string) string {
		out := make([]string, len(values))
		for i, v := range values {
			out[i] = safeLine(v)
		}
		return dashIfEmpty(strings.Join(out, ", "))
	}
	capabilities := make([]string, len(a.Capabilities))
	for i, c := range a.Capabilities {
		capabilities[i] = string(c)
	}
	permissions := make([]string, len(a.Permissions))
	for i, p := range a.Permissions {
		permissions[i] = string(p)
	}
	if _, err := fmt.Fprintf(w, "manifest: %t\ncapabilities: %s\nchannel grants:\n", a.Manifest, names(capabilities)); err != nil {
		return err
	}
	for _, g := range a.ChannelGrants {
		perms := make([]string, len(g.Permissions))
		for i, p := range g.Permissions {
			perms[i] = string(p)
		}
		if _, err := fmt.Fprintf(w, "%d %s\n", g.ChannelID, names(perms)); err != nil {
			return err
		}
	}
	sponsor := "-"
	if a.Sponsor != nil {
		sponsor = fmt.Sprintf("%s (principal:%d)", safeLine(a.Sponsor.Name), a.Sponsor.PrincipalID)
	}
	if _, err := fmt.Fprintf(w, "hidden channel grants: %d\nagent permissions: %s\nvoice: %s\nsponsor: %s\nsuspended:%s\n",
		a.HiddenChannelGrants, names(permissions), either(a.Brakes.VoiceAllowed, "on", "off"), sponsor, either(len(a.Suspended) == 0, " -", "")); err != nil {
		return err
	}
	for _, g := range a.Suspended {
		var what string
		switch {
		case g.Capability != "":
			what = "capability " + safeLine(string(g.Capability))
		case g.Permission != "":
			what = "permission " + safeLine(string(g.Permission))
		default:
			what = fmt.Sprintf("channel %d %s", g.ChannelID, safeLine(string(g.ChannelPermission)))
		}
		if _, err := fmt.Fprintf(w, "%s %s\n", what, safeLine(string(g.Reason))); err != nil {
			return err
		}
	}
	return nil
}
