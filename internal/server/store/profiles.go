package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Member profiles (Permissions V2 B6, issue #3159;
// docs/design/permissions-v2/03-design.md §4.4; ADR-014 amendment B6-A to
// B6-C): Private, Community and Workplace, a stored label on the
// permissions document plus the member cells and limits that choosing one
// last wrote.
//
// The label decides no authorization. permittedTx, the standing checks and
// every limit read never read member_profile: the cells and the limits
// block stay authoritative. The store reads the label to report it
// (permissionsDocumentTx), to turn it into custom when an edit departs from
// it (markProfileCustomTx), and to say what a choice replaced
// (putProfileTx); the one behaviour keyed on it is the Private operator-join
// confirmation of #3160 (operatorJoinConfirmationTx), which removes no right
// and only asks for a confirmation. TestMemberProfileDecidesNothing and
// TestMemberProfileReaders pin both.
//
// The table is a literal (memberProfilesB6), as B1's freeze is
// (setup_choice_migration.go): never derived from schema.Default or the
// presets, so a later change of a default moves no server. A test pins it
// against the hand-written fixture pkg/schema/testdata/member-profiles-b3.json,
// and its B6 cells (asB6) against member-profiles-b6.json, which is
// published and stays byte-identical. The upgrade's labelling
// (profile_migration.go) reads the same table, as B6 wrote it.

// profileCell is one member cell a profile names, and its value.
type profileCell struct {
	permission string
	granted    bool
}

// profileLimit is one limit a profile sets, and its value.
type profileLimit struct {
	limit string
	value int64
}

// profileTable is one profile's values: every member-grantable cell, in
// catalog order, and every limit it sets, in the block's order.
type profileTable struct {
	profile string
	member  []profileCell
	limits  []profileLimit
}

// memberProfilesB6 is ADR-014 amendment B6-B's table: the member cells and
// limits of each profile, in schema.MemberProfiles order. These are literals
// on purpose. Change them only with the design and the fixture, never by a
// call into the catalog.
//
// create_temporary_rooms joined with Permissions V2 B3 (issue #3230; ADR-014
// amendment B6-B and its paragraph "create_temporary_rooms belongs to B3";
// D-B3-7): Private off, Community and Workplace on. It is a cell a profile
// writes only when chosen by name (cellsByNameOnly): a request naming a
// preset, the setup choice and the upgrade's labelling read the table as B6
// wrote it (asB6), so none of them turns it on.
var memberProfilesB6 = []profileTable{
	{profile: "private", member: []profileCell{
		{"create_public_channels", false},
		{"create_private_channels", false},
		{"make_member_links", false},
		{"see_member_directory", false},
		{"use_voice", true},
		{"share_screen", true},
		{"use_camera", true},
		{"create_temporary_rooms", false},
	}, limits: []profileLimit{{"channels_per_member", 0}}},
	{profile: "community", member: []profileCell{
		{"create_public_channels", true},
		{"create_private_channels", false},
		{"make_member_links", true},
		{"see_member_directory", true},
		{"use_voice", true},
		{"share_screen", true},
		{"use_camera", true},
		{"create_temporary_rooms", true},
	}, limits: []profileLimit{{"channels_per_member", 10}}},
	{profile: "workplace", member: []profileCell{
		{"create_public_channels", true},
		{"create_private_channels", true},
		{"make_member_links", false},
		{"see_member_directory", true},
		{"use_voice", true},
		{"share_screen", true},
		{"use_camera", true},
		{"create_temporary_rooms", true},
	}, limits: []profileLimit{{"channels_per_member", 25}}},
}

// cellsByNameOnly are the member cells a profile writes only when an owner
// chooses it by name (PUT /v1/permissions with profile): cells that joined
// the catalog after B6 (D-B3-7). A request naming the group or personal
// preset, PUT /v1/permissions/setup with open or restricted, and the
// upgrade's labelling never write or compare them, so each such cell stays
// as it stands: on a server that never changed it, its default, which is
// off (ADR-014 decision 2). A literal, like the table.
var cellsByNameOnly = map[string]bool{"create_temporary_rooms": true}

// asB6 is t as B6 wrote it: its member cells without cellsByNameOnly, and
// its limits. The slices are new.
func (t profileTable) asB6() profileTable {
	out := profileTable{profile: t.profile, limits: append([]profileLimit(nil), t.limits...)}
	for _, c := range t.member {
		if !cellsByNameOnly[c.permission] {
			out.member = append(out.member, c)
		}
	}
	return out
}

// profileTableOf is p's table; ok is false for custom and for an unknown
// value, which have none.
func profileTableOf(p schema.MemberProfile) (profileTable, bool) {
	for _, t := range memberProfilesB6 {
		if t.profile == string(p) {
			return t, true
		}
	}
	return profileTable{}, false
}

// wire is t as the answer sends it: the member cells it turns on and the
// limits it sets.
func (t profileTable) wire() schema.MemberProfileV1 {
	v := schema.MemberProfileV1{Profile: schema.MemberProfile(t.profile), Member: []schema.Permission{},
		Limits: []schema.PermissionLimitChangeV1{}}
	for _, c := range t.member {
		if c.granted {
			v.Member = append(v.Member, schema.Permission(c.permission))
		}
	}
	for _, l := range t.limits {
		n := l.value
		v.Limits = append(v.Limits, schema.PermissionLimitChangeV1{Limit: schema.PermissionLimit(l.limit), Value: &n})
	}
	return v
}

// MemberProfiles is every choosable profile as the server defines it, in
// schema.MemberProfiles order: the answer's profiles, and the expansion the
// admin door stores with a profile choice. The slices are the caller's.
func MemberProfiles() []schema.MemberProfileV1 {
	out := make([]schema.MemberProfileV1, 0, len(memberProfilesB6))
	for _, t := range memberProfilesB6 {
		out = append(out, t.wire())
	}
	return out
}

// MemberProfileValues is p's expansion as MemberProfiles gives it; ok is
// false for custom and an unknown value.
func MemberProfileValues(p schema.MemberProfile) (schema.MemberProfileV1, bool) {
	t, ok := profileTableOf(p)
	if !ok {
		return schema.MemberProfileV1{}, false
	}
	return t.wire(), true
}

// sameProfileValues reports whether a writer's profile_values equal the
// table: the same member cells on (in any order) and the same limits with
// the same values.
func sameProfileValues(t profileTable, v schema.MemberProfileV1) bool {
	want := t.wire()
	if want.Profile != v.Profile || len(want.Member) != len(v.Member) || len(want.Limits) != len(v.Limits) {
		return false
	}
	on := make(map[schema.Permission]bool, len(v.Member))
	for _, p := range v.Member {
		on[p] = true
	}
	for _, p := range want.Member {
		if !on[p] {
			return false
		}
	}
	got := make(map[schema.PermissionLimit]int64, len(v.Limits))
	for _, l := range v.Limits {
		if l.Value == nil || l.Clear {
			return false
		}
		got[l.Limit] = *l.Value
	}
	for _, l := range want.Limits {
		if n, ok := got[l.Limit]; !ok || n != *l.Value {
			return false
		}
	}
	return true
}

// namesLimit reports whether t sets limit l.
func (t profileTable) namesLimit(l schema.PermissionLimit) bool {
	for _, x := range t.limits {
		if x.limit == string(l) {
			return true
		}
	}
	return false
}

// namesMemberCell reports whether t names the member cell of p.
func (t profileTable) namesMemberCell(p schema.Permission) bool {
	for _, c := range t.member {
		if c.permission == string(p) {
			return true
		}
	}
	return false
}

// MemberProfileRecord is the stored label.
type MemberProfileRecord struct {
	// Profile is private, community, workplace or custom; "" when none is
	// stored (a new server whose owner has not made the setup choice).
	Profile schema.MemberProfile
	// SetBy is the principal whose write stored the label (a choice, the
	// setup choice, or the edit that made it custom); 0 for the upgrade's
	// labelling, which no person made.
	SetBy int64
	// SetAt is when the label was stored.
	SetAt time.Time
}

// memberProfileTx reads the stored label in tx: the zero record when there
// is no row. A value this build does not know is an error: the table's
// CHECK admits only the four values, so it means the database was changed
// by hand, and nothing is guessed.
func memberProfileTx(ctx context.Context, tx execer) (MemberProfileRecord, error) {
	var profile string
	var setBy sql.NullInt64
	var setAt int64
	err := tx.QueryRowContext(ctx,
		`SELECT profile, set_by, set_at FROM member_profile WHERE id = 1`).Scan(&profile, &setBy, &setAt)
	if errors.Is(err, sql.ErrNoRows) {
		return MemberProfileRecord{}, nil
	}
	if err != nil {
		return MemberProfileRecord{}, fmt.Errorf("store: read the member profile: %w", err)
	}
	r := MemberProfileRecord{Profile: schema.MemberProfile(profile), SetBy: setBy.Int64, SetAt: time.UnixMilli(setAt)}
	if !r.Profile.Valid() {
		return MemberProfileRecord{}, fmt.Errorf("store: the stored member profile %q is not one this build knows", profile)
	}
	return r, nil
}

// operatorJoinConfirmationTx decides, in the write transaction and before
// anything is written, whether a membership about to be written needs the
// operator-join confirmation (Permissions V2 B6e, issue #3160; design 03
// §3.7, §4.4; D-B6-5). via is the provenance membershipViaTx decided for the
// write, memberID the principal to be added, actorID who adds them and
// confirmed the request's confirm_operator_standing.
//
// It returns ErrOperatorJoinNeedsConfirmation exactly when the actor adds
// itself (memberID == actorID, a principal, or memberID is the issuer of the
// credential the actor acts with), the write is not ordinary (its
// via is operator_standing: an owner, an operator holding manage_channels
// or a granted agent who does not manage the channel by its rules), the
// channel is not public, the member is not in the channel already (the
// write would join no one), the stored member profile is Private, and the
// request did not confirm. Every other write passes unchanged: another
// profile, custom or no stored profile, an add of someone else, an ordinary
// add, a public channel, no principal (authentication off, the host).
//
// It keys on the stored label alone (D-B6-5), never on the setup choice or
// the cells: the confirmation is the Private profile's "confirm and notify".
// It removes no right: the confirmed write is the same write, and it is
// announced and audited as every membership on standing is
// (noticeMembershipByStandingTx). An unreadable profile is an error, so the
// add fails closed rather than going unconfirmed.
func operatorJoinConfirmationTx(ctx context.Context, tx execer, via schema.ChannelMembershipVia, channelID, memberID, actorID int64, confirmed bool) error {
	return joinConfirmationTx(ctx, tx, via, channelID, memberID, actorID, confirmed)
}

// selfJoinConfirmationTx is operatorJoinConfirmationTx for a self-join
// (issue #3220), whose joiner is both member and actor. The caller judges
// first that the joiner used standing (selfJoinUsedStandingTx).
func selfJoinConfirmationTx(ctx context.Context, tx execer, via schema.ChannelMembershipVia, channelID, joinerID int64, confirmed bool) error {
	return joinConfirmationTx(ctx, tx, via, channelID, joinerID, joinerID, confirmed)
}

// ownAddTx reports whether actorID's write of memberID's membership is the
// actor's own join: memberID is actorID (a principal), or memberID stands
// behind the credential the actor acts with, at any number of steps (act-as:
// their join through another's hands is still their join, issue #3415).
// Makers who cannot be told might be anyone, so such an add counts as the
// actor's own and asks for the confirmation.
func ownAddTx(ctx context.Context, tx execer, memberID, actorID int64) (bool, error) {
	if actorID == 0 {
		return false, nil
	}
	if memberID == actorID {
		return true, nil
	}
	makers, err := actingMakersTx(ctx, tx, actorID)
	if err != nil {
		return false, err
	}
	return makers.unknown || slices.Contains(makers.ids, memberID), nil
}

// joinConfirmationTx is the rule behind operatorJoinConfirmationTx and
// selfJoinConfirmationTx. "Not public" is "not public by its own rules"
// (issue #3220): a channel made public on standing (visibility_ordinary 0)
// is still private as far as its own rules go, so an own join of it on
// standing waits for the same confirmation, by the add routes and by
// self-join alike. That closes the flip-public, join, flip-back path around
// B6e. A channel public by its own rules passes unchanged.
func joinConfirmationTx(ctx context.Context, tx execer, via schema.ChannelMembershipVia, channelID, memberID, actorID int64, confirmed bool) error {
	if confirmed || actorID == 0 || via.Ordinary() {
		return nil
	}
	if own, err := ownAddTx(ctx, tx, memberID, actorID); err != nil || !own {
		return err
	}
	var visibility string
	var ordinaryVisibility bool
	switch err := tx.QueryRowContext(ctx, "SELECT visibility, visibility_ordinary FROM channels WHERE id = ?", channelID).Scan(&visibility, &ordinaryVisibility); {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("store: channel %d: %w", channelID, ErrNotFound)
	case err != nil:
		return fmt.Errorf("store: operator join confirmation: read channel %d: %w", channelID, err)
	}
	if visibility == string(schema.ChannelPublic) && ordinaryVisibility {
		return nil
	}
	// The raw table, not liveMembers: this is the INSERT's own ON CONFLICT
	// test, so "already a member" means exactly "the write would add no
	// row". A banned row is never reached here, as refuseBannedTx has
	// refused the add before.
	var member bool
	if err := tx.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM channel_members WHERE channel_id = ? AND principal_id = ?)",
		channelID, memberID).Scan(&member); err != nil {
		return fmt.Errorf("store: operator join confirmation: check member %d of channel %d: %w", memberID, channelID, err)
	}
	if member {
		return nil
	}
	rec, err := memberProfileTx(ctx, tx)
	if err != nil {
		return err
	}
	if rec.Profile != schema.ProfilePrivate {
		return nil
	}
	return ErrOperatorJoinNeedsConfirmation
}

// MemberProfile reads the stored label, in one read transaction.
func (s *Store) MemberProfile(ctx context.Context) (MemberProfileRecord, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return MemberProfileRecord{}, fmt.Errorf("store: member profile: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return memberProfileTx(ctx, tx)
}

// writeMemberProfileTx stores p as the label, set by setBy at now. Its
// callers are the profile choice, the setup choice and the custom rule,
// each inside the write whose values it labels.
func writeMemberProfileTx(ctx context.Context, tx execer, p schema.MemberProfile, setBy int64, now time.Time) error {
	if !p.Valid() {
		return fmt.Errorf("store: %q is not a member profile", p)
	}
	if setBy <= 0 {
		return errors.New("store: a member profile is stored by a principal")
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO member_profile (id, profile, set_by, set_at) VALUES (1, ?, ?, ?)
		 ON CONFLICT (id) DO UPDATE SET profile = excluded.profile, set_by = excluded.set_by, set_at = excluded.set_at`,
		string(p), setBy, now.UnixMilli()); err != nil {
		return fmt.Errorf("store: write the member profile: %w", err)
	}
	return nil
}

// markProfileCustomTx is the custom rule (ADR-014 amendment B6-A): a write
// that changed a member cell or a limit the stored profile names turns the
// label into custom, by actorID at now, in the write's own transaction. A
// change to the operator column, or to a limit the profile does not name,
// leaves it; so does a server with no label, or one already custom. It
// returns the audit detail of the change ("profile=<old>->custom"), or ""
// when the label stays.
func markProfileCustomTx(ctx context.Context, tx execer, actorID int64, cells []PermissionCellChange, limits []LimitChange, now time.Time) (string, error) {
	rec, err := memberProfileTx(ctx, tx)
	if err != nil {
		return "", err
	}
	t, ok := profileTableOf(rec.Profile)
	if !ok {
		return "", nil
	}
	departs := false
	for _, c := range cells {
		if c.Role == schema.PermissionRoleMember && t.namesMemberCell(c.Permission) {
			departs = true
		}
	}
	for _, l := range limits {
		if t.namesLimit(l.Limit) {
			departs = true
		}
	}
	if !departs {
		return "", nil
	}
	if err := writeMemberProfileTx(ctx, tx, schema.ProfileCustom, actorID, now); err != nil {
		return "", err
	}
	return "profile=" + string(rec.Profile) + "->" + string(schema.ProfileCustom), nil
}

// profileWrite is what a profile's table writes against the document d as
// it stands: every member cell it names (write, explicit rows) and those
// whose value that changes (changes), in catalog order, and the limit
// requests it makes.
type profileWrite struct {
	write   []PermissionCellChange
	changes []PermissionCellChange
	limits  []schema.PermissionLimitChangeV1
}

// expandProfile is t's expansion against d, in catalog order.
func expandProfile(d permissionDoc, t profileTable) profileWrite {
	want := make(map[schema.Permission]bool, len(t.member))
	for _, c := range t.member {
		want[schema.Permission(c.permission)] = c.granted
	}
	var out profileWrite
	for _, p := range schema.Permissions {
		v, ok := want[p]
		if !ok {
			continue
		}
		c := PermissionCellChange{Role: schema.PermissionRoleMember, Permission: p, Granted: v}
		out.write = append(out.write, c)
		if d.cell(schema.PermissionRoleMember, p) != v {
			out.changes = append(out.changes, c)
		}
	}
	for _, l := range t.limits {
		n := l.value
		out.limits = append(out.limits, schema.PermissionLimitChangeV1{Limit: schema.PermissionLimit(l.limit), Value: &n})
	}
	return out
}

// writeMemberCellsTx stores an explicit row for every cell in cells, at now.
func writeMemberCellsTx(ctx context.Context, tx execer, cells []PermissionCellChange, now time.Time) error {
	for _, c := range cells {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO role_permissions (role, permission, granted, updated_at) VALUES (?, ?, ?, ?)
			 ON CONFLICT (role, permission) DO UPDATE SET granted = excluded.granted, updated_at = excluded.updated_at`,
			string(c.Role), string(c.Permission), boolInt(c.Granted), now.UnixMilli()); err != nil {
			return fmt.Errorf("store: write permission %s.%s: %w", c.Role, c.Permission, err)
		}
	}
	return nil
}

// putProfileTx is the profile half of putPermissionsTx (ADR-014 amendment
// B6-A), after the writer and the revision are checked: it chooses profile
// for writer, which source asked for (request, or preset:<name> for a
// request that named a preset, D-B6-2). In this order, and nothing is kept
// on any refusal:
//
//  1. values, when the writer sent them, equal the table, else
//     ErrPermissionsStale (the table changed since the request was made);
//  2. the profile expands into an explicit value for every member cell it
//     names, checked exactly as those changes sent by hand: the document it
//     leaves keeps precedence and the dependencies (ErrPermissionsConflict;
//     no cell is clamped), and a writer who is not an owner holds every
//     permission it turns on (ErrPermissionDenied);
//  3. its limits pass limitChangesTx: one above its ceiling is
//     ErrLimitAboveCeiling, for an owner too.
//
// Then it writes every cell row and limit, stores the label (set by the
// writer, now), and, when a value or the label changed, moves the revision
// on by one; it appends permissions_changed when a value changed, and
// profile_chosen always.
func (s *Store) putProfileTx(ctx context.Context, tx execer, writer Principal, d permissionDoc, actor string, rev int64,
	profile schema.MemberProfile, source string, values *schema.MemberProfileV1, now time.Time) (PermissionsWrite, error) {
	t, ok := profileTableOf(profile)
	if !ok {
		return PermissionsWrite{}, &PermissionError{Err: ErrPermissionsInvalid, Reason: fmt.Sprintf("%q is not a profile that can be chosen", profile)}
	}
	if values != nil && !sameProfileValues(t, *values) {
		return PermissionsWrite{}, &PermissionError{Err: ErrPermissionsStale,
			Reason: fmt.Sprintf("the %s profile's values changed since the request was made", profile)}
	}
	if strings.HasPrefix(source, "preset:") {
		// A preset is not a profile chosen by name (D-B3-7): it writes the
		// cells B6 wrote, and leaves the later ones as they stand.
		t = t.asB6()
	}
	pw := expandProfile(d, t)
	after := d.with(pw.write)
	if err := checkPermissionDoc(after); err != nil {
		return PermissionsWrite{}, err
	}
	if !writer.IsOwner() {
		for _, c := range pw.changes {
			if c.Granted && !principalHolds(writer, d, c.Permission) {
				return PermissionsWrite{}, &PermissionError{Err: ErrPermissionDenied, Permission: c.Permission, Role: c.Role,
					Reason: fmt.Sprintf("you can't give members %s, which you don't hold yourself", c.Permission)}
			}
		}
	}
	limits, err := s.limitChangesTx(ctx, tx, pw.limits)
	if err != nil {
		return PermissionsWrite{}, err
	}
	before, err := memberProfileTx(ctx, tx)
	if err != nil {
		return PermissionsWrite{}, err
	}
	if err := writeMemberCellsTx(ctx, tx, pw.write, now); err != nil {
		return PermissionsWrite{}, err
	}
	if err := writeLimitChangesTx(ctx, tx, actor, limits, now); err != nil {
		return PermissionsWrite{}, err
	}
	if err := writeMemberProfileTx(ctx, tx, profile, writer.ID, now); err != nil {
		return PermissionsWrite{}, err
	}
	changed := len(pw.changes) > 0 || len(limits) > 0
	next := rev
	if changed || before.Profile != profile {
		next = rev + 1
		if err := writePermissionsRevisionTx(ctx, tx, next, now); err != nil {
			return PermissionsWrite{}, err
		}
	}
	if changed {
		detail := []string{"revision=" + strconv.FormatInt(next, 10), "profile=" + string(profile)}
		if p, ok := strings.CutPrefix(source, "preset:"); ok {
			detail = append(detail, "preset="+p)
		}
		for _, c := range pw.changes {
			detail = append(detail, fmt.Sprintf("%s.%s=%t->%t", c.Role, c.Permission, !c.Granted, c.Granted))
		}
		for _, c := range limits {
			detail = append(detail, limitAuditDetail(c))
		}
		if err := appendAuditEventTx(ctx, tx, actor, AuditPermissionsChanged, "server", strings.Join(detail, ";"), now); err != nil {
			return PermissionsWrite{}, err
		}
	}
	if err := appendAuditEventTx(ctx, tx, actor, schema.AuditActionProfileChosen, "server",
		profileChosenDetail(profile, source, actor, now), now); err != nil {
		return PermissionsWrite{}, err
	}
	if err := auditLinkSuspensionsTx(ctx, tx, d, after, now); err != nil {
		return PermissionsWrite{}, err
	}
	doc, err := permissionsDocumentTx(ctx, tx)
	if err != nil {
		return PermissionsWrite{}, err
	}
	if limits == nil {
		limits = []LimitChange{}
	}
	cells := pw.changes
	if cells == nil {
		cells = []PermissionCellChange{}
	}
	return PermissionsWrite{Document: doc, Changes: cells, Limits: limits}, nil
}

// profileChosenDetail is the profile_chosen audit detail:
// profile=<p>;source=<source>;set_by=<actor>;set_at=<unix ms>.
func profileChosenDetail(p schema.MemberProfile, source, actor string, at time.Time) string {
	return strings.Join([]string{
		"profile=" + string(p),
		"source=" + source,
		"set_by=" + actor,
		"set_at=" + strconv.FormatInt(at.UnixMilli(), 10),
	}, ";")
}

// setupProfile is the profile each setup choice stores (ADR-014 amendment
// D-B6-2): open is Community, restricted is Private.
func setupProfile(choice schema.SetupChoice) (schema.MemberProfile, bool) {
	switch choice {
	case schema.SetupChoiceOpen:
		return schema.ProfileCommunity, true
	case schema.SetupChoiceRestricted:
		return schema.ProfilePrivate, true
	default:
		return "", false
	}
}

// memberProfileStatements create the one-row member_profile table: the
// stored label and who stored it when. set_by is NULL only for the
// upgrade's labelling (profile_migration.go), which no person made.
var memberProfileStatements = []string{
	`CREATE TABLE member_profile (
	id      INTEGER PRIMARY KEY CHECK (id = 1),
	profile TEXT    NOT NULL CHECK (profile IN ('private', 'community', 'workplace', 'custom')),
	set_by  INTEGER REFERENCES principals (id),
	set_at  INTEGER NOT NULL
)`,
}
