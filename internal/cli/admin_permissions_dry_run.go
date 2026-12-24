package cli

import (
	"context"
	"flag"
	"fmt"
	"strconv"
	"strings"

	"github.com/njdaniel/conch/pkg/schema"
)

// `--dry-run` on `conch admin permissions set|preset|profile|limits` and on
// the brakes, `conch admin principal invite-permission|voice` (Permissions
// V2 B7a, issue #3250): the same request with ?dry_run=1, which the server
// runs to the end of its transaction and rolls back. It prints what the
// change would do for whom and changes nothing. A dry run asks no
// confirmation, since it changes nothing; a refusal is the real write's.

func bindDryRun(fs *flag.FlagSet, o *adminOpts) {
	fs.BoolVar(&o.dryRun, "dry-run", false, "say what the change would do for whom, and change nothing")
}

func bindYesDryRun(fs *flag.FlagSet, o *adminOpts) {
	bindYes(fs, o)
	bindDryRun(fs, o)
}

// dryRunPermissions sends req as a dry run and prints its consequences.
func (r *adminRun) dryRunPermissions(ctx context.Context, cmd string, req schema.PutPermissionsRequestV1) error {
	out, err := r.client.PutPermissionsDryRun(ctx, req)
	if IsServerCode(err, schema.ErrorCodePermissionsStale) {
		return fmt.Errorf("cli: %s: the permissions changed since they were read; look with `conch admin permissions show` and run it again", cmd)
	}
	if err != nil {
		return err
	}
	if r.opts.asJSON {
		return r.printJSON(out)
	}
	if err := r.say("%s", consequencesText(out.Consequences)); err != nil {
		return err
	}
	if err := r.sayPermissionsAftermath(out.Document); err != nil {
		return err
	}
	return r.say("dry run: nothing was changed\n")
}

// sayBrakeDryRun prints a brake's dry run.
func (r *adminRun) sayBrakeDryRun(out schema.PrincipalBrakeDryRunResponseV1) error {
	if r.opts.asJSON {
		return r.printJSON(out)
	}
	if !out.Changed {
		if err := r.say("%d already has that setting; it would change nothing\n", out.PrincipalID); err != nil {
			return err
		}
	} else if err := r.say("%s", consequencesText(out.Consequences)); err != nil {
		return err
	}
	return r.say("dry run: nothing was changed\n")
}

// consequencesText is one line for each consequence that touches anyone, or
// a line saying none does. Every name came from the server and is made safe
// for one line.
func consequencesText(c schema.PermissionConsequencesV1) string {
	var lines []string
	add := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	links := func(what string, l schema.PermissionLinksConsequenceV1) {
		if l.Links > 0 {
			add("would stop %s %s made by %s", countOf(l.Links, "", ""), what, peopleText(l.Makers))
		}
	}
	links("member link(s)", c.MemberLinksSuspended)
	links("sign-in link(s)", c.SignInLinksSuspended)
	for _, p := range []struct {
		what   string
		people schema.PermissionPeopleV1
	}{
		{"would lose voice", c.LoseVoice},
		{"would lose screen share", c.LoseShare},
		{"would lose the camera", c.LoseCamera},
		{"would be removed from voice now", c.VoiceSessionsEnded},
		{"would have their screen share ended now", c.SharesEnded},
		{"would have their camera ended now", c.CamerasEnded},
		{"would see only the people they share a channel with in the member directory", c.DirectoryNarrowed},
	} {
		if p.people.Count > 0 {
			add("%s %s", peopleText(p.people), p.what)
		}
	}
	if g := c.AgentGrantsSuspended; g.Grants > 0 {
		add("would suspend %s of %s over their sponsor's ceiling", countOf(g.Grants, "agent grant", "agent grants"), peopleText(g.Agents))
	}
	if c.Profile != nil {
		add("the member profile would go from %s to %s", profileText(c.Profile.From), profileText(c.Profile.To))
	}
	for _, l := range c.Limits {
		add("%s would go from %s to %s", safeLine(string(l.Limit)), boundCount(l.Old), boundCount(l.New))
	}
	if len(lines) == 0 {
		return "it would change nothing for anyone now\n"
	}
	return strings.Join(lines, "\n") + "\n"
}

// countOf is n with its noun ("" for none).
func countOf(n int, one, many string) string {
	s := strconv.Itoa(n)
	switch {
	case one == "":
		return s
	case n == 1:
		return s + " " + one
	default:
		return s + " " + many
	}
}

// peopleText names the people the server named and counts the rest.
func peopleText(p schema.PermissionPeopleV1) string {
	names := make([]string, 0, len(p.Named)+1)
	for _, n := range p.Named {
		names = append(names, safeLine(n.Name))
	}
	if p.Others > 0 {
		names = append(names, countOf(p.Others, "other", "others"))
	}
	if len(names) == 0 {
		return countOf(p.Count, "person", "people")
	}
	return strings.Join(names, ", ")
}

func profileText(p schema.MemberProfile) string {
	if p == "" {
		return "none"
	}
	return safeLine(string(p))
}
