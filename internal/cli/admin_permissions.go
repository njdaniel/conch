package cli

import (
	"context"
	"flag"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/njdaniel/conch/internal/setupchoice"
	"github.com/njdaniel/conch/pkg/schema"
)

// `conch admin permissions show|set|preset|profile|setup|limits` (ADR-014,
// issue #1022; setup is Permissions V2 B1b, issue #2675; limits is B6, issue
// #3156; profile is B6, issue #3159): the console's permission controls, as
// a client of GET and PUT /v1/permissions and PUT /v1/permissions/setup.
// The CLI decides nothing: it names no more than the schema's own checks, and
// the server refuses whatever it will not do.

// permissionDescriptions are the permissions whose effect is worth saying in
// full wherever the document is shown (ADR-014, design §4). The words are the
// design's; act_as_members adds what it no longer reaches (issue #2042).
var permissionDescriptions = map[schema.Permission]string{
	schema.PermActAsMembers: "can sign in as, and post as, any member who isn't an owner. It does not reach their direct messages or calls directly; a password set or reset through a link someone else made is recorded in the audit log and the member is told",
	schema.PermReadAuditLog: "sees every member and every private channel's name in the audit trail",
	// Row 13 (Permissions V2 B3, issue #3230): its plain-language name, that
	// nothing uses it yet (issue #3414), and the restricted-server disclosure
	// of design 03 §6.2, word for word.
	schema.PermCreateTemporaryRooms: "Start temporary voice rooms. Not available yet: turning this on changes nothing until a later release adds them. Members who can start rooms can make them invite-only, with a chat only the people they add can read, while the room lasts.",
}

// warningTexts say what a warning of the document means. A warning this
// client does not know is shown by its name.
var warningTexts = map[schema.PermissionsWarning]string{
	schema.PermissionsWarningDefaultChannelExposesMembers: "members cannot see the member directory, but everyone in a default channel sees everyone else there",
	schema.PermissionsWarningOpenSignupOn:                 "members cannot make member links, but open sign-up still lets anyone in through the address",
}

// permissionsOpts holds the flags of `permissions set`.
type permissionsOpts struct {
	members, operators string
}

func bindPermissionsSet(fs *flag.FlagSet, o *adminOpts) {
	fs.StringVar(&o.permissions.members, "members", "", "on or off: the members' cell")
	fs.StringVar(&o.permissions.operators, "operators", "", "on or off: the operators' cell (owners only)")
	bindDryRun(fs, o)
}

// adminPermissionsShow prints the permission table, the preset the member
// column matches, and the warnings.
func adminPermissionsShow(ctx context.Context, r *adminRun) error {
	doc, err := r.client.GetPermissions(ctx)
	if err != nil {
		return err
	}
	if r.opts.asJSON {
		return r.printJSON(doc)
	}
	return writePermissions(r.stdout, doc)
}

// writePermissions prints the document. Every string in it came from the
// server and is made safe for one line.
func writePermissions(w interface{ Write([]byte) (int, error) }, doc schema.PermissionsResponseV1) error {
	var sb strings.Builder
	fmt.Fprintf(&sb, "revision: %d\n", doc.Revision)
	tw := tabwriter.NewWriter(&sb, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "PERMISSION\tMEMBERS\tOPERATORS\tFIXED")
	for _, row := range doc.Rows {
		var fixed []string
		if row.MemberFixed {
			fixed = append(fixed, "members")
		}
		if row.OperatorFixed {
			fixed = append(fixed, "operators")
		}
		fixedText := "-"
		if len(fixed) > 0 {
			fixedText = strings.Join(fixed, ", ")
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", safeLine(string(row.Permission)), onOffText(row.Member), onOffText(row.Operator), fixedText)
	}
	_ = tw.Flush()
	for _, row := range doc.Rows {
		if text, ok := permissionDescriptions[row.Permission]; ok {
			fmt.Fprintf(&sb, "%s: %s\n", safeLine(string(row.Permission)), text)
		}
	}
	writeLimits(&sb, doc.Limits)
	if doc.Preset == "" {
		sb.WriteString("preset: none (the member column matches no preset)\n")
	} else {
		fmt.Fprintf(&sb, "preset: %s\n", safeLine(string(doc.Preset)))
	}
	switch {
	case doc.Profile == schema.ProfileCustom:
		sb.WriteString("profile: custom (edited since a profile was stored)\n")
	case doc.Profile != "":
		fmt.Fprintf(&sb, "profile: %s\n", safeLine(string(doc.Profile)))
	case len(doc.Profiles) > 0:
		sb.WriteString("profile: none stored yet\n")
	}
	if len(doc.Editable) > 0 {
		names := make([]string, len(doc.Editable))
		for i, e := range doc.Editable {
			names[i] = safeLine(string(e))
		}
		fmt.Fprintf(&sb, "you may change: %s\n", strings.Join(names, ", "))
	} else {
		sb.WriteString("you may change: nothing\n")
	}
	for _, warn := range doc.Warnings {
		sb.WriteString(warningLine(warn) + "\n")
	}
	_, err := w.Write([]byte(sb.String()))
	return err
}

// writeLimits prints the limits block (Permissions V2 B6), when the server
// sends one: each limit's stored value ("-" where it reads its default),
// default and effective bound ("no cap" where none applies, which only
// channels_per_member can be), and ceiling ("-" where the host sets none).
// A limit this client does not know is shown by its name.
func writeLimits(sb *strings.Builder, limits []schema.PermissionLimitV1) {
	if len(limits) == 0 {
		return
	}
	tw := tabwriter.NewWriter(sb, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "LIMIT\tSET\tDEFAULT\tEFFECTIVE\tCEILING")
	for _, l := range limits {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", safeLine(string(l.Limit)), optionalCount(l.Value), boundCount(l.Default), boundCount(l.Effective), optionalCount(l.Ceiling))
	}
	_ = tw.Flush()
}

// optionalCount is n, or "-" when absent. 0 is shown as 0: none allowed.
func optionalCount(n *int64) string {
	if n == nil {
		return "-"
	}
	return strconv.FormatInt(*n, 10)
}

// boundCount is a default or effective bound: n, or "no cap" when absent,
// which the server sends for no bound. 0 is shown as 0: none allowed.
func boundCount(n *int64) string {
	if n == nil {
		return "no cap"
	}
	return strconv.FormatInt(*n, 10)
}

func onOffText(b bool) string { return either(b, "on", "off") }

func warningLine(w schema.PermissionsWarning) string {
	if text, ok := warningTexts[w]; ok {
		return "warning: " + safeLine(string(w)) + ": " + text
	}
	return "warning: " + safeLine(string(w))
}

// adminPermissionsSet changes one permission's cells.
func adminPermissionsSet(ctx context.Context, r *adminRun) error {
	const cmd = "admin permissions set"
	perm := schema.Permission(r.pos[0])
	if !perm.Valid() {
		known := make([]string, len(schema.Permissions))
		for i, p := range schema.Permissions {
			known[i] = string(p)
		}
		return fmt.Errorf("cli: %s: %s is not a permission this conch knows (known: %s)", cmd, safeLine(r.pos[0]), strings.Join(known, ", "))
	}
	var changes []schema.PermissionChangeV1
	for _, c := range []struct {
		flagName string
		role     schema.PermissionRole
	}{{"members", schema.PermissionRoleMember}, {"operators", schema.PermissionRoleOperator}} {
		if !r.given[c.flagName] {
			continue
		}
		v := r.opts.permissions.members
		if c.role == schema.PermissionRoleOperator {
			v = r.opts.permissions.operators
		}
		granted, err := onOff(c.flagName, v)
		if err != nil {
			return fmt.Errorf("cli: %s: %w", cmd, err)
		}
		if granted == nil { // given empty
			return fmt.Errorf("cli: %s: --%s must be on or off", cmd, c.flagName)
		}
		changes = append(changes, schema.PermissionChangeV1{Permission: perm, Role: c.role, Granted: *granted})
	}
	if len(changes) == 0 {
		return fmt.Errorf("cli: %s: give --members or --operators (usage: conch admin permissions set [--server <url>] [--json] [--members on|off] [--operators on|off] <permission>)", cmd)
	}
	doc, err := r.client.GetPermissions(ctx)
	if err != nil {
		return err
	}
	req := schema.PutPermissionsRequestV1{Revision: doc.Revision, Changes: changes}
	// The schema's own checks, so a cell that can never be set costs no
	// request.
	if err := req.Validate(); err != nil {
		return fmt.Errorf("cli: %s: %w", cmd, err)
	}
	if r.opts.dryRun {
		return r.dryRunPermissions(ctx, cmd, req)
	}
	out, err := r.putPermissions(ctx, cmd, req)
	if err != nil {
		return err
	}
	if r.opts.asJSON {
		return r.printJSON(out)
	}
	for _, row := range out.Rows {
		if row.Permission == perm {
			if err := r.say("%s: members %s, operators %s (revision %d)\n", safeLine(string(perm)), onOffText(row.Member), onOffText(row.Operator), out.Revision); err != nil {
				return err
			}
		}
	}
	return r.sayPermissionsAftermath(out)
}

// adminPermissionsPreset sets the member column to a preset, after showing
// what it changes. A server with member profiles (Permissions V2 B6) chooses
// the nearest profile instead (D-B6-2), so the preview is the profile's.
func adminPermissionsPreset(ctx context.Context, r *adminRun) error {
	const cmd = "admin permissions preset"
	preset := schema.PermissionPreset(r.pos[0])
	if !preset.Valid() {
		return fmt.Errorf("cli: %s: %s is not a preset this conch knows (known: personal, group)", cmd, safeLine(r.pos[0]))
	}
	doc, err := r.client.GetPermissions(ctx)
	if err != nil {
		return err
	}
	if v, ok := docProfile(doc, preset.Profile()); ok {
		return r.chooseProfile(ctx, cmd, doc, v,
			fmt.Sprintf("this server replaced presets with member profiles: the %s preset chooses the %s profile.\n", preset, v.Profile),
			schema.PutPermissionsRequestV1{Revision: doc.Revision, Preset: preset})
	}
	idx := slices.IndexFunc(doc.Presets, func(p schema.PermissionPresetV1) bool { return p.Preset == preset })
	if idx < 0 {
		return fmt.Errorf("cli: %s: the server does not define the %s preset", cmd, safeLine(string(preset)))
	}
	var diff []string
	for _, row := range doc.Rows {
		if row.MemberFixed {
			continue
		}
		if want := slices.Contains(doc.Presets[idx].Member, row.Permission); want != row.Member {
			diff = append(diff, fmt.Sprintf("  %s: members %s -> %s", safeLine(string(row.Permission)), onOffText(row.Member), onOffText(want)))
		}
	}
	if len(diff) == 0 {
		if r.opts.asJSON {
			return r.printJSON(doc)
		}
		return r.say("the member column already matches the %s preset; nothing to change\n", preset)
	}
	preview := fmt.Sprintf("the %s preset changes the member column:\n%s\n", preset, strings.Join(diff, "\n"))
	if r.opts.asJSON {
		// Standard output carries the response document alone; the person
		// still sees what they are asked to approve.
		if _, err := fmt.Fprint(r.stderr, preview); err != nil {
			return err
		}
	} else if err := r.say("%s", preview); err != nil {
		return err
	}
	if r.opts.dryRun {
		return r.dryRunPermissions(ctx, cmd, schema.PutPermissionsRequestV1{Revision: doc.Revision, Preset: preset})
	}
	if !r.opts.invite.yes {
		ok, err := r.prompt.confirm(fmt.Sprintf("Apply the %s preset?", preset))
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("cli: %s: not applied", cmd)
		}
	}
	out, err := r.putPermissions(ctx, cmd, schema.PutPermissionsRequestV1{Revision: doc.Revision, Preset: preset})
	if err != nil {
		return err
	}
	if r.opts.asJSON {
		return r.printJSON(out)
	}
	if err := r.say("applied the %s preset (revision %d)\n", preset, out.Revision); err != nil {
		return err
	}
	return r.sayPermissionsAftermath(out)
}

// adminPermissionsProfile is `permissions profile private|community|workplace`
// (Permissions V2 B6, issue #3159): choose a member profile, after showing
// every member cell and limit it changes and what it turns off. The server
// expands the profile and checks it as those changes sent by hand; it
// refuses rather than clamps.
func adminPermissionsProfile(ctx context.Context, r *adminRun) error {
	const cmd = "admin permissions profile"
	profile := schema.MemberProfile(r.pos[0])
	if !profile.Choosable() {
		return fmt.Errorf("cli: %s: %s is not a member profile you can choose (choose private, community or workplace)", cmd, safeLine(r.pos[0]))
	}
	doc, err := r.client.GetPermissions(ctx)
	if err != nil {
		return err
	}
	v, ok := docProfile(doc, profile)
	if !ok {
		return fmt.Errorf("cli: %s: the server does not offer the %s member profile (it may be older than member profiles)", cmd, safeLine(string(profile)))
	}
	// The values previewed go with the choice: if the server's table changed
	// since the GET, it answers permissions_stale rather than apply values
	// nobody was shown.
	return r.chooseProfile(ctx, cmd, doc, v, "", schema.PutPermissionsRequestV1{Revision: doc.Revision, Profile: profile, ProfileValues: &v})
}

// docProfile is p as the server defines it in doc.
func docProfile(doc schema.PermissionsResponseV1, p schema.MemberProfile) (schema.MemberProfileV1, bool) {
	if p == "" {
		return schema.MemberProfileV1{}, false
	}
	idx := slices.IndexFunc(doc.Profiles, func(v schema.MemberProfileV1) bool { return v.Profile == p })
	if idx < 0 {
		return schema.MemberProfileV1{}, false
	}
	return doc.Profiles[idx], true
}

// profileDiff is what choosing v would change on doc: one line per member
// cell and limit whose value moves, and the member cells it turns off.
// byName is false for a preset, which chooses v but leaves a cell chosen by
// name only (create_temporary_rooms, D-B3-7) as it stands.
func profileDiff(doc schema.PermissionsResponseV1, v schema.MemberProfileV1, byName bool) (diff []string, off []schema.Permission) {
	for _, row := range doc.Rows {
		if row.MemberFixed || (!byName && row.Permission.ChosenByNameOnly()) {
			continue
		}
		if want := slices.Contains(v.Member, row.Permission); want != row.Member {
			diff = append(diff, fmt.Sprintf("  %s: members %s -> %s", safeLine(string(row.Permission)), onOffText(row.Member), onOffText(want)))
			if !want {
				off = append(off, row.Permission)
			}
		}
	}
	for _, l := range v.Limits {
		if l.Value == nil {
			continue
		}
		idx := slices.IndexFunc(doc.Limits, func(x schema.PermissionLimitV1) bool { return x.Limit == l.Limit })
		if idx >= 0 && doc.Limits[idx].Value != nil && *doc.Limits[idx].Value == *l.Value {
			continue
		}
		if idx >= 0 && doc.Limits[idx].Value == nil && doc.Limits[idx].Effective != nil && *doc.Limits[idx].Effective == *l.Value {
			// The server stores the value explicitly, but nothing moves.
			continue
		}
		now := "-"
		if idx >= 0 {
			now = boundCount(doc.Limits[idx].Effective)
		}
		diff = append(diff, fmt.Sprintf("  %s: %s -> %d", safeLine(string(l.Limit)), now, *l.Value))
	}
	return diff, off
}

// chooseProfile previews, confirms and sends a profile choice (req names v's
// profile, or a preset that chooses it). note, when set, opens the preview.
func (r *adminRun) chooseProfile(ctx context.Context, cmd string, doc schema.PermissionsResponseV1, v schema.MemberProfileV1, note string, req schema.PutPermissionsRequestV1) error {
	diff, off := profileDiff(doc, v, req.Preset == "")
	if len(diff) == 0 && doc.Profile == v.Profile {
		if r.opts.asJSON {
			return r.printJSON(doc)
		}
		return r.say("%sthe server already has the %s profile; nothing to change\n", note, v.Profile)
	}
	var sb strings.Builder
	sb.WriteString(note)
	if len(diff) == 0 {
		fmt.Fprintf(&sb, "the %s profile changes no cell or limit on this server; it stores the label.\n", v.Profile)
	} else {
		fmt.Fprintf(&sb, "the %s profile changes:\n%s\n", v.Profile, strings.Join(diff, "\n"))
	}
	if len(off) > 0 {
		names := make([]string, len(off))
		for i, p := range off {
			names[i] = safeLine(string(p))
		}
		fmt.Fprintf(&sb, "It turns off for members: %s.\n", strings.Join(names, ", "))
		if slices.Contains(off, schema.PermSeeMemberDirectory) {
			sb.WriteString(setupchoice.DirectorySentence + "\n")
		}
	}
	sb.WriteString("The operator column does not change. A later edit to a member cell or the lifetime channel cap makes the profile custom.\n")
	if r.opts.asJSON {
		// Standard output carries the response document alone; the person
		// still sees what they are asked to approve.
		if _, err := fmt.Fprint(r.stderr, sb.String()); err != nil {
			return err
		}
	} else if err := r.say("%s", sb.String()); err != nil {
		return err
	}
	if r.opts.dryRun {
		return r.dryRunPermissions(ctx, cmd, req)
	}
	if !r.opts.invite.yes {
		question, refusal := fmt.Sprintf("Choose the %s profile?", v.Profile), "not chosen"
		if req.Preset != "" {
			question, refusal = fmt.Sprintf("Apply the %s preset (the %s profile)?", req.Preset, v.Profile), "not applied"
		}
		ok, err := r.prompt.confirm(question)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("cli: %s: %s", cmd, refusal)
		}
	}
	out, err := r.putPermissions(ctx, cmd, req)
	if IsServerCode(err, schema.ErrorCodeLimitAboveCeiling) {
		return fmt.Errorf("cli: %s: %w; nothing was changed", cmd, err)
	}
	if err != nil {
		return err
	}
	if r.opts.asJSON {
		return r.printJSON(out)
	}
	if req.Preset != "" {
		if err := r.say("applied the %s preset, the %s profile (revision %d)\n", req.Preset, v.Profile, out.Revision); err != nil {
			return err
		}
	} else if err := r.say("chose the %s profile (revision %d)\n", v.Profile, out.Revision); err != nil {
		return err
	}
	return r.sayPermissionsAftermath(out)
}

// adminPermissionsLimits is `permissions limits set <limit> <n>` and
// `permissions limits clear <limit>`: one limit of the limits block
// (Permissions V2 B6), lowered under its ceiling, or cleared back to its
// default. 0 is none allowed. The server refuses a value above the ceiling.
func adminPermissionsLimits(ctx context.Context, r *adminRun) error {
	const cmd = "admin permissions limits"
	const usage = "usage: conch admin permissions limits [--server <url>] [--json] set <limit> <n> | clear <limit>"
	limit := schema.PermissionLimit(r.pos[1])
	change := schema.PermissionLimitChangeV1{Limit: limit}
	switch r.pos[0] {
	case "set":
		if len(r.pos) != 3 {
			return fmt.Errorf("cli: %s: set needs a limit and a number (%s)", cmd, usage)
		}
		n, err := strconv.ParseInt(r.pos[2], 10, 64)
		if err != nil {
			return fmt.Errorf("cli: %s: %s is not a whole number (%s)", cmd, safeLine(r.pos[2]), usage)
		}
		change.Value = &n
	case "clear":
		if len(r.pos) != 2 {
			return fmt.Errorf("cli: %s: clear takes a limit and no number (%s)", cmd, usage)
		}
		change.Clear = true
	default:
		return fmt.Errorf("cli: %s: %s is not set or clear (%s)", cmd, safeLine(r.pos[0]), usage)
	}
	if !limit.Valid() {
		known := make([]string, len(schema.PermissionLimits))
		for i, l := range schema.PermissionLimits {
			known[i] = string(l)
		}
		return fmt.Errorf("cli: %s: %s is not a limit this conch knows (known: %s)", cmd, safeLine(r.pos[1]), strings.Join(known, ", "))
	}
	doc, err := r.client.GetPermissions(ctx)
	if err != nil {
		return err
	}
	req := schema.PutPermissionsRequestV1{Revision: doc.Revision, Limits: []schema.PermissionLimitChangeV1{change}}
	// The schema's own checks, so a value that can never be set costs no
	// request.
	if err := req.Validate(); err != nil {
		return fmt.Errorf("cli: %s: %w", cmd, err)
	}
	if r.opts.dryRun {
		return r.dryRunPermissions(ctx, cmd, req)
	}
	out, err := r.putPermissions(ctx, cmd, req)
	if IsServerCode(err, schema.ErrorCodeLimitAboveCeiling) {
		return fmt.Errorf("cli: %s: %w; nothing was changed", cmd, err)
	}
	if err != nil {
		return err
	}
	if r.opts.asJSON {
		return r.printJSON(out)
	}
	for _, l := range out.Limits {
		if l.Limit != limit {
			continue
		}
		set := "default"
		if l.Value != nil {
			set = strconv.FormatInt(*l.Value, 10)
		}
		if err := r.say("%s: %s (effective %s, ceiling %s; revision %d)\n", safeLine(string(limit)), set, boundCount(l.Effective), optionalCount(l.Ceiling), out.Revision); err != nil {
			return err
		}
	}
	return r.sayPermissionsAftermath(out)
}

// permissionsSetupHelp is `permissions setup --help`: what each choice says
// and turns off, restricted's hidden directory included (design §4.1,
// "Disclosing the hidden directory").
func permissionsSetupHelp() string {
	var sb strings.Builder
	sb.WriteString("The owner's one-time setup choice: what members can do on this server. It can be made once,\n" +
		"by an owner, while the server has not been set up; after it, change permissions with\n" +
		"`conch admin permissions set` and `conch admin permissions profile`.\n\n")
	for _, c := range setupchoice.Choices {
		fmt.Fprintf(&sb, "%s: %s\n  It %s.\n", c, setupchoice.Description(c), setupchoice.TurnsOff(c))
	}
	sb.WriteString("\n--yes applies the choice without asking.\n")
	return sb.String()
}

// adminPermissionsSetup makes the owner's setup choice through PUT
// /v1/permissions/setup, after printing what the choice says and turns off.
// The server decides whether it may be made; the CLI only says why not.
func adminPermissionsSetup(ctx context.Context, r *adminRun) error {
	const cmd = "admin permissions setup"
	choice := schema.SetupChoice(r.pos[0])
	if !choice.Choosable() {
		return fmt.Errorf("cli: %s: %s is not a setup choice (choose open or restricted)", cmd, safeLine(r.pos[0]))
	}
	doc, err := r.client.GetPermissions(ctx)
	if err != nil {
		return err
	}
	diff, err := setupDiff(doc, choice)
	if err != nil {
		return fmt.Errorf("cli: %s: %w", cmd, err)
	}
	change := "On this server it changes no cell."
	if len(diff) > 0 {
		change = "On this server it changes:\n" + strings.Join(diff, "\n")
	}
	preview := fmt.Sprintf("%s: %s\nIt %s.\n%s\n", choice, setupchoice.Description(choice), setupchoice.TurnsOff(choice), change)
	if r.opts.asJSON {
		// Standard output carries the response document alone; the person
		// still sees what they are asked to approve.
		if _, err := fmt.Fprint(r.stderr, preview); err != nil {
			return err
		}
	} else if err := r.say("%s", preview); err != nil {
		return err
	}
	if !r.opts.invite.yes {
		ok, err := r.prompt.confirm(fmt.Sprintf("Choose %s?", choice))
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("cli: %s: not chosen", cmd)
		}
	}
	out, err := r.client.PutPermissionsSetup(ctx, schema.PermissionsSetupRequestV1{Choice: choice, Revision: doc.Revision})
	switch {
	case IsServerCode(err, schema.ErrorCodeSetupAlreadyChosen):
		return fmt.Errorf("cli: %s: the setup choice has already been made; nothing was changed; change permissions with `conch admin permissions preset` or `set`", cmd)
	case IsServerCode(err, schema.ErrorCodePermissionsStale):
		return fmt.Errorf("cli: %s: the permissions changed since they were read; nothing was changed; run it again", cmd)
	case err != nil:
		return err
	}
	if r.opts.asJSON {
		return r.printJSON(out)
	}
	if err := r.say("chose %s (revision %d)\n", choice, out.Revision); err != nil {
		return err
	}
	return r.sayPermissionsAftermath(out)
}

// setupDiff is what choice would change in doc, by the server's rule
// (store.chooseSetupTx): the member value of the choice's profile (open is
// Community, restricted Private; D-B6-2), or of its preset on a server from
// before member profiles, never above the operator cell, and for restricted
// never above the member cell as it stands (restricted never turns a member
// cell on); and the profile's limits. The operator column does not change.
func setupDiff(doc schema.PermissionsResponseV1, choice schema.SetupChoice) ([]string, error) {
	preset := schema.PresetGroup
	if choice == schema.SetupChoiceRestricted {
		preset = schema.PresetPersonal
	}
	var member []schema.Permission
	profile, hasProfile := docProfile(doc, preset.Profile())
	if hasProfile {
		member = profile.Member
	} else {
		idx := slices.IndexFunc(doc.Presets, func(p schema.PermissionPresetV1) bool { return p.Preset == preset })
		if idx < 0 {
			return nil, fmt.Errorf("the server does not define the %s preset", safeLine(string(preset)))
		}
		member = doc.Presets[idx].Member
	}
	var diff []string
	for _, row := range doc.Rows {
		// The setup choice leaves a cell chosen by name only as it stands
		// (create_temporary_rooms, D-B3-7).
		if row.MemberFixed || row.Permission.ChosenByNameOnly() {
			continue
		}
		want := slices.Contains(member, row.Permission) && row.Operator
		if choice == schema.SetupChoiceRestricted {
			want = want && row.Member
		}
		if want != row.Member {
			diff = append(diff, fmt.Sprintf("  %s: members %s -> %s", safeLine(string(row.Permission)), onOffText(row.Member), onOffText(want)))
		}
	}
	if hasProfile {
		// The profile's limits (the server stores at most each ceiling).
		limits, _ := profileDiff(schema.PermissionsResponseV1{Limits: doc.Limits}, profile, false)
		diff = append(diff, limits...)
	}
	return diff, nil
}

// putPermissions sends the change. A stale revision is not retried: the
// document is read again, to say what it is now, and the person decides.
func (r *adminRun) putPermissions(ctx context.Context, cmd string, req schema.PutPermissionsRequestV1) (schema.PermissionsResponseV1, error) {
	out, err := r.client.PutPermissions(ctx, req)
	if !IsServerCode(err, schema.ErrorCodePermissionsStale) {
		return out, err
	}
	now, readErr := r.client.GetPermissions(ctx)
	if readErr != nil {
		return schema.PermissionsResponseV1{}, fmt.Errorf("cli: %s: the permissions changed since they were read; nothing was changed (and reading them again failed: %w)", cmd, readErr)
	}
	if req.ProfileValues != nil && now.Revision == req.Revision {
		// The document did not move; the server's profile table did.
		return schema.PermissionsResponseV1{}, fmt.Errorf("cli: %s: the server's %s profile changed since it was shown; nothing was changed; run it again to see what it sets now", cmd, safeLine(string(req.Profile)))
	}
	return schema.PermissionsResponseV1{}, fmt.Errorf("cli: %s: the permissions changed since they were read (revision %d, now %d); nothing was changed; look with `conch admin permissions show` and run it again", cmd, req.Revision, now.Revision)
}

// sayPermissionsAftermath prints what the document's answer adds to a write:
// its warnings, and what operators issued that outlives act_as_members.
func (r *adminRun) sayPermissionsAftermath(doc schema.PermissionsResponseV1) error {
	for _, w := range doc.Warnings {
		if err := r.say("%s\n", warningLine(w)); err != nil {
			return err
		}
	}
	if len(doc.IssuedToOthers) == 0 {
		return nil
	}
	if err := r.say("operators issued these to other people; turning act_as_members off does not end them. Revoke each you do not want:\n"); err != nil {
		return err
	}
	for _, item := range doc.IssuedToOthers {
		if err := r.say("%s\n", issuedLine(item)); err != nil {
			return err
		}
	}
	return nil
}

// issuedLine describes one credential or hook an operator issued to someone
// else, with the command that revokes it. An item with an id that cannot name
// anything, or a kind this client does not know, gets no command.
func issuedLine(item schema.IssuedByOperatorV1) string {
	who := "principal " + strconv.FormatInt(item.PrincipalID, 10) + ", issued by " + strconv.FormatInt(item.IssuedBy, 10)
	kind := safeLine(string(item.Kind))
	if item.ID <= 0 {
		return fmt.Sprintf("  %s %s (%s): no valid id to revoke", kind, strconv.FormatInt(item.ID, 10), who)
	}
	id := strconv.FormatInt(item.ID, 10)
	switch item.Kind {
	case schema.IssuedCredential:
		return fmt.Sprintf("  credential %s (%s): conch admin credential revoke %s", id, who, id)
	case schema.IssuedHook:
		return fmt.Sprintf("  hook %s (%s): conch admin hook revoke %s", id, who, id)
	default:
		return fmt.Sprintf("  %s %s (%s): this conch does not know how to revoke it", kind, id, who)
	}
}
