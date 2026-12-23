package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Bot profiles (issue #2925, slice SB2 of epic #2915; ADR-023,
// docs/design/server-chatbots.md §2.1 and §2.5). A bot profile is one agent
// principal's non-secret disclosure: what members are told about where their
// messages go. A principal with a profile is a profiled bot, and stays one:
// there is no delete, only enabled = false (design §2.1, "No deletion"), and
// the table refuses a DELETE by trigger.
//
// Every profile write and every manifest write of a profiled bot is checked
// against the other by CheckBotManifestPolicy, in the transaction that writes,
// so neither write can loosen what the other holds.

// botProfilesMigration is migration 78.
var botProfilesMigration = []string{
	`CREATE TABLE bot_profiles (
	principal_id            INTEGER PRIMARY KEY REFERENCES principals (id),
	enabled                 INTEGER NOT NULL CHECK (enabled IN (0, 1)),
	persona                 TEXT    NOT NULL DEFAULT '',
	provider_adapter        TEXT    NOT NULL,
	provider_endpoint       TEXT    NOT NULL,
	provider_locality       TEXT    NOT NULL,
	provider_retention      TEXT    NOT NULL DEFAULT '',
	model                   TEXT    NOT NULL,
	provider_id             TEXT    NOT NULL,
	disclosure_version      INTEGER NOT NULL CHECK (disclosure_version >= 1),
	revision                INTEGER NOT NULL CHECK (revision >= disclosure_version),
	trigger_mode            TEXT    NOT NULL,
	reply_to_agents         INTEGER NOT NULL CHECK (reply_to_agents IN (0, 1)),
	context_messages        INTEGER NOT NULL,
	context_max_age_seconds INTEGER NOT NULL,
	memory                  TEXT    NOT NULL,
	created_at              INTEGER NOT NULL,
	updated_at              INTEGER NOT NULL
)`,
	// A profiled bot stays profiled (design §2.1): it cannot escape a
	// channel's bots: off by dropping its profile. No code deletes a row,
	// and the schema holds the line for any that would.
	`CREATE TRIGGER bot_profiles_no_delete BEFORE DELETE ON bot_profiles
BEGIN
	SELECT RAISE(ABORT, 'a bot profile is disabled, never deleted');
END`,
}

// Errors of the bot profile store.
var (
	// ErrBotDisabled is a write by, or a session for, a profiled bot whose
	// profile is disabled (HTTP 403 bot_disabled).
	ErrBotDisabled = errors.New("store: the bot is disabled")
	// ErrHookBotProfiled is a webhook post as a profiled bot, refused inside
	// the insert transaction (design §2.2(1)): the route answers it exactly
	// as an unknown hook token.
	ErrHookBotProfiled = errors.New("store: a hook cannot post as a profiled bot")
)

// BotManifestPolicyError is a profile or manifest write that would break the
// store rules of design §2.1 (HTTP 400 bot_manifest_policy). Reason names the
// rule, never a value a caller chose beyond a capability, permission or
// number.
type BotManifestPolicyError struct {
	Reason string
}

func (e *BotManifestPolicyError) Error() string {
	return "store: bot manifest policy: " + e.Reason
}

// MaxBotChannelGrants is the most channel grants a profiled bot's manifest
// may hold (design §2.1, "Channel cap").
const MaxBotChannelGrants = 16

// BotRateLimitWindowSeconds is the one rate-limit window a profiled bot's
// manifest may use (design §2.1): a sliding minute.
const BotRateLimitWindowSeconds = 60

// botAllowedCapabilities is the capability allow-list of a profiled bot in
// phase 1 (design §2.1). approvals.request and approvals.check join it in
// phase 3 only; admin.act, files.upload and approvals.await never.
var botAllowedCapabilities = []schema.Capability{
	schema.CapabilityMessagesRead,
	schema.CapabilityMessagesPost,
	schema.CapabilitySessionsManage,
	schema.CapabilityRunsManage,
}

// botAllowedChannelPermissions are the channel grants a profiled bot may
// hold (design §2.1): no post_net, whisper_agent or attach.
var botAllowedChannelPermissions = []schema.ChannelPermission{
	schema.ChannelPermissionRead,
	schema.ChannelPermissionPost,
	schema.ChannelPermissionWhisper,
}

// BotWriteRateCaps is the most uses per BotRateLimitWindowSeconds each write
// capability of a profiled bot may be limited to (design §2.1). Every one of
// them the manifest holds must carry a limit within its cap.
var BotWriteRateCaps = map[schema.Capability]int{
	schema.CapabilityMessagesPost:     20,
	schema.CapabilityRunsManage:       120,
	schema.CapabilitySessionsManage:   30,
	schema.CapabilityApprovalsRequest: 5,
}

// CheckBotManifestPolicy reports whether a manifest's fields satisfy the store
// rules for a profiled bot (design §2.1), as a *BotManifestPolicyError naming
// the first rule broken, or nil. It is the one check both write orders run:
// a profile write against the stored manifest, and a manifest write of a
// profiled bot against itself. An absent manifest is the zero value, which
// passes: it grants nothing.
func CheckBotManifestPolicy(caps []schema.Capability, channels []schema.ChannelGrant, limits []schema.RateLimit, perms []schema.Permission, admin *schema.AgentAdminV1) error {
	refuse := func(format string, args ...any) error {
		return &BotManifestPolicyError{Reason: fmt.Sprintf(format, args...)}
	}
	for _, c := range caps {
		if !slices.Contains(botAllowedCapabilities, c) {
			return refuse("a server bot may not hold the capability %s", c)
		}
	}
	if len(perms) > 0 || admin != nil {
		return refuse("a server bot holds no operator permissions")
	}
	if len(channels) > MaxBotChannelGrants {
		return refuse("a server bot may hold at most %d channel grants, not %d", MaxBotChannelGrants, len(channels))
	}
	for _, g := range channels {
		for _, p := range g.Permissions {
			if !slices.Contains(botAllowedChannelPermissions, p) {
				return refuse("a server bot may not hold the channel permission %s", p)
			}
		}
	}
	for _, c := range caps {
		limitMax, write := BotWriteRateCaps[c]
		if !write {
			continue
		}
		i := slices.IndexFunc(limits, func(l schema.RateLimit) bool { return l.Capability == c })
		if i < 0 {
			return refuse("a server bot's %s needs a rate limit", c)
		}
		l := limits[i]
		if l.WindowSeconds != BotRateLimitWindowSeconds {
			return refuse("a server bot's %s rate limit window must be %d seconds, not %d", c, BotRateLimitWindowSeconds, l.WindowSeconds)
		}
		if l.Max > limitMax {
			return refuse("a server bot's %s rate limit may allow at most %d per minute, not %d", c, limitMax, l.Max)
		}
	}
	return nil
}

// BotStatus is whether a principal is a profiled bot and, if so, whether its
// profile is enabled.
type BotStatus struct {
	Profiled bool
	Enabled  bool
}

// BotStatus reads principalID's bot status. A principal with no profile,
// unknown ids included, is not profiled.
func (s *Store) BotStatus(ctx context.Context, principalID int64) (BotStatus, error) {
	return botStatusTx(ctx, s.db, principalID)
}

func botStatusTx(ctx context.Context, tx execer, principalID int64) (BotStatus, error) {
	var enabled int
	switch err := tx.QueryRowContext(ctx, "SELECT enabled FROM bot_profiles WHERE principal_id = ?", principalID).Scan(&enabled); {
	case errors.Is(err, sql.ErrNoRows):
		return BotStatus{}, nil
	case err != nil:
		return BotStatus{}, fmt.Errorf("store: read bot status of principal %d: %w", principalID, err)
	}
	return BotStatus{Profiled: true, Enabled: enabled == 1}, nil
}

// BotProfile reads principalID's profile, or ErrNotFound.
func (s *Store) BotProfile(ctx context.Context, principalID int64) (schema.BotProfileV1, error) {
	return botProfileTx(ctx, s.db, principalID)
}

func botProfileTx(ctx context.Context, tx execer, principalID int64) (schema.BotProfileV1, error) {
	var (
		p                     schema.BotProfileV1
		enabled, replyAgents  int
		createdAt, updatedAt  int64
		adapter, locality     string
		triggerMode, memoryNm string
	)
	err := tx.QueryRowContext(ctx,
		`SELECT enabled, persona, provider_adapter, provider_endpoint, provider_locality, provider_retention,
		        model, provider_id, disclosure_version, revision, trigger_mode, reply_to_agents,
		        context_messages, context_max_age_seconds, memory, created_at, updated_at
		 FROM bot_profiles WHERE principal_id = ?`, principalID,
	).Scan(&enabled, &p.Persona, &adapter, &p.ProviderEndpoint, &locality, &p.ProviderRetention,
		&p.Model, &p.ProviderID, &p.DisclosureVersion, &p.Revision, &triggerMode, &replyAgents,
		&p.ContextMessages, &p.ContextMaxAgeSeconds, &memoryNm, &createdAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return schema.BotProfileV1{}, fmt.Errorf("store: find bot profile of principal %d: %w", principalID, ErrNotFound)
	}
	if err != nil {
		return schema.BotProfileV1{}, fmt.Errorf("store: find bot profile of principal %d: %w", principalID, err)
	}
	p.Schema = schema.BotProfileSchemaV1
	p.PrincipalID = principalID
	p.Enabled = enabled == 1
	p.ProviderAdapter = schema.BotProviderAdapter(adapter)
	p.ProviderLocality = schema.BotProviderLocality(locality)
	p.Trigger = schema.BotTrigger(triggerMode)
	p.ReplyToAgents = replyAgents == 1
	p.Memory = schema.BotMemory(memoryNm)
	p.CreatedAt = schema.NewTimestamp(time.UnixMilli(createdAt))
	p.UpdatedAt = schema.NewTimestamp(time.UnixMilli(updatedAt))
	// A stored row is served only if it is valid (fail closed).
	if err := p.Validate(); err != nil {
		return schema.BotProfileV1{}, fmt.Errorf("store: bot profile of principal %d is invalid: %w", principalID, err)
	}
	return p, nil
}

// BotProfileWrite is what PutBotProfile did.
type BotProfileWrite struct {
	Profile schema.BotProfileV1
	// Created is true when the write attached a profile to an agent that had
	// none.
	Created bool
	// Disabled is true when the write set enabled false on a profile that
	// was enabled.
	Disabled bool
	// Changed names the fields the write changed, in a fixed order; every
	// field on creation.
	Changed []string
	// VoidedOptIns are the channels whose hosted opt-in of the bot the write
	// voided, because it changed the bot's provider_id (design §2.5).
	VoidedOptIns []int64
	// NoticeChannels are the channels the write posted a notice in (issue
	// #3189), each once, ascending: every channel of VoidedOptIns, and each
	// channel the bot is in when the write attached the profile
	// (bot_joined) or moved its disclosure_version
	// (bot_disclosure_changed).
	NoticeChannels []int64
}

// Session end causes written by a profile write (design §2.2(5)).
const (
	// SessionEndedBotDisabled: the bot's profile was disabled; its sessions
	// end in the disabling transaction, their runs with the fixed outcome.
	SessionEndedBotDisabled = "bot_disabled"
	// SessionEndedBotProfiled: a profile was attached; a session made before
	// it carries client text the caller chose, which a profiled bot's
	// session never does, so it ends.
	SessionEndedBotProfiled = "bot_profiled"
)

// PutBotProfile creates or fully replaces the bot profile of agent
// principalID, as actor, in one transaction (design §2.1):
//
//   - the principal must exist and be an agent (ErrPrincipalNotFound,
//     ErrPrincipalNotAgent);
//   - the actor must be the host or an enabled person holding
//     manage_members now (ErrManifestActorNotHuman, a *PermissionError);
//   - the stored manifest must satisfy CheckBotManifestPolicy
//     (*BotManifestPolicyError);
//   - provider_id is derived, disclosure_version moves when a disclosed field
//     changes, and revision on every write;
//   - a write that leaves the profile disabled, or attaches one, ends the
//     principal's sessions with their runs, here;
//   - the write is audited bot_profile_created or bot_profile_replaced with
//     the changed field names (never the persona text), and
//     bot_profile_disabled when it disabled the bot.
func (s *Store) PutBotProfile(ctx context.Context, actor string, principalID int64, req schema.PutBotProfileRequestV1, now time.Time) (BotProfileWrite, error) {
	if principalID <= 0 {
		return BotProfileWrite{}, fmt.Errorf("store: put bot profile: principal id must be positive, got %d", principalID)
	}
	norm, err := req.Normalized()
	if err != nil {
		return BotProfileWrite{}, err
	}
	now = now.Truncate(time.Millisecond)
	var out BotProfileWrite
	var runs []EndedRun
	err = s.withImmediateTx(ctx, func(tx execer) error {
		out, runs = BotProfileWrite{}, nil
		var kind string
		switch err := tx.QueryRowContext(ctx, "SELECT kind FROM principals WHERE id = ?", principalID).Scan(&kind); {
		case errors.Is(err, sql.ErrNoRows):
			return ErrPrincipalNotFound
		case err != nil:
			return fmt.Errorf("store: put bot profile: find principal: %w", err)
		}
		if PrincipalKind(kind) != PrincipalAgent {
			return ErrPrincipalNotAgent
		}
		// As for a manifest: a person or the host writes it, never an
		// agent, and the person holds manage_members under the write lock.
		if actor != systemActor {
			ok, err := actorIsHumanTx(ctx, tx, actor)
			if err != nil {
				return err
			}
			if !ok {
				return ErrManifestActorNotHuman
			}
		}
		if err := requireActorPermissionTx(ctx, tx, actor, schema.PermManageMembers); err != nil {
			return err
		}
		// Joint validation, this order: the profile against the manifest it
		// would govern.
		switch m, err := agentManifestTx(ctx, tx, principalID); {
		case errors.Is(err, ErrNotFound):
		case err != nil:
			return err
		default:
			if err := CheckBotManifestPolicy(m.Capabilities, m.Channels, m.RateLimits, m.Permissions, m.Admin); err != nil {
				return err
			}
		}

		next := schema.BotProfileV1{
			Schema:               schema.BotProfileSchemaV1,
			PrincipalID:          principalID,
			Enabled:              norm.Enabled,
			Persona:              norm.Persona,
			ProviderAdapter:      norm.ProviderAdapter,
			ProviderEndpoint:     norm.ProviderEndpoint,
			ProviderLocality:     norm.ProviderLocality,
			ProviderRetention:    norm.ProviderRetention,
			Model:                norm.Model,
			ProviderID:           schema.BotProviderID(norm.ProviderAdapter, norm.ProviderLocality, norm.ProviderEndpoint),
			Trigger:              norm.Trigger,
			ReplyToAgents:        norm.ReplyToAgents,
			ContextMessages:      *norm.ContextMessages,
			ContextMaxAgeSeconds: *norm.ContextMaxAgeSeconds,
			Memory:               norm.Memory,
		}
		prev, err := botProfileTx(ctx, tx, principalID)
		switch {
		case errors.Is(err, ErrNotFound):
			out.Created = true
			next.DisclosureVersion, next.Revision = 1, 1
			next.CreatedAt, next.UpdatedAt = schema.NewTimestamp(now), schema.NewTimestamp(now)
			out.Changed = botProfileFieldNames()
		case err != nil:
			return err
		default:
			out.Changed = changedBotProfileFields(prev, next)
			next.DisclosureVersion = prev.DisclosureVersion
			if disclosureChanged(out.Changed) {
				next.DisclosureVersion++
			}
			next.Revision = prev.Revision + 1
			next.CreatedAt = prev.CreatedAt
			updated := now
			if !updated.After(prev.UpdatedAt.Time()) {
				updated = prev.UpdatedAt.Time().Add(time.Millisecond)
			}
			next.UpdatedAt = schema.NewTimestamp(updated)
			out.Disabled = prev.Enabled && !next.Enabled
			// Consent is bound to the destination (design §2.5): a new
			// provider_id voids every channel's opt-in of the bot.
			if prev.ProviderID != next.ProviderID {
				if out.VoidedOptIns, err = voidBotOptInsTx(ctx, tx, actor, principalID, now); err != nil {
					return err
				}
			}
		}
		if err := next.Validate(); err != nil {
			return fmt.Errorf("store: put bot profile: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO bot_profiles
			 (principal_id, enabled, persona, provider_adapter, provider_endpoint, provider_locality, provider_retention,
			  model, provider_id, disclosure_version, revision, trigger_mode, reply_to_agents,
			  context_messages, context_max_age_seconds, memory, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT (principal_id) DO UPDATE SET
			   enabled = excluded.enabled, persona = excluded.persona,
			   provider_adapter = excluded.provider_adapter, provider_endpoint = excluded.provider_endpoint,
			   provider_locality = excluded.provider_locality, provider_retention = excluded.provider_retention,
			   model = excluded.model, provider_id = excluded.provider_id,
			   disclosure_version = excluded.disclosure_version, revision = excluded.revision,
			   trigger_mode = excluded.trigger_mode, reply_to_agents = excluded.reply_to_agents,
			   context_messages = excluded.context_messages, context_max_age_seconds = excluded.context_max_age_seconds,
			   memory = excluded.memory, updated_at = excluded.updated_at`,
			principalID, boolInt(next.Enabled), next.Persona, string(next.ProviderAdapter), next.ProviderEndpoint,
			string(next.ProviderLocality), next.ProviderRetention, next.Model, next.ProviderID,
			next.DisclosureVersion, next.Revision, string(next.Trigger), boolInt(next.ReplyToAgents),
			next.ContextMessages, next.ContextMaxAgeSeconds, string(next.Memory),
			next.CreatedAt.Time().UnixMilli(), next.UpdatedAt.Time().UnixMilli()); err != nil {
			return fmt.Errorf("store: put bot profile: %w", err)
		}

		// Disabling ends the bot's sessions here, in the disabling
		// transaction, closing their runs with the fixed outcome (design
		// §2.2(5)); a disabled bot may not call end_session itself. Attaching
		// a profile ends the sessions the agent made before it, whose fields
		// it chose.
		switch {
		case !next.Enabled:
			if err := endPrincipalSessionsTx(ctx, tx, actor, principalID, SessionEndedBotDisabled, now, &runs); err != nil {
				return err
			}
		case out.Created:
			if err := endPrincipalSessionsTx(ctx, tx, actor, principalID, SessionEndedBotProfiled, now, &runs); err != nil {
				return err
			}
		}

		// The channels' notices (issue #3189), in the transaction of the
		// write's audit rows: the bot joined each channel it is already in,
		// or what it discloses there changed.
		noticeKind := schema.ChannelNoticeKind("")
		switch {
		case out.Created:
			noticeKind = schema.ChannelNoticeBotJoined
		case next.DisclosureVersion != prev.DisclosureVersion:
			noticeKind = schema.ChannelNoticeBotDisclosureChanged
		}
		var joined []int64
		if noticeKind != "" {
			if joined, err = principalChannelsTx(ctx, tx, principalID); err != nil {
				return err
			}
			for _, ch := range joined {
				if err := insertBotNoticeTx(ctx, tx, ch, noticeKind, principalID, next.DisclosureVersion, now); err != nil {
					return err
				}
			}
		}
		out.NoticeChannels = slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(out.VoidedOptIns), joined...))))

		action := schema.AuditActionBotProfileReplaced
		if out.Created {
			action = schema.AuditActionBotProfileCreated
		}
		// Field names only: the persona and the other disclosed texts are
		// read from the profile, never copied into the log.
		detail := fmt.Sprintf("fields=%s revision=%d disclosure_version=%d enabled=%t",
			strings.Join(out.Changed, ","), next.Revision, next.DisclosureVersion, next.Enabled)
		if len(out.Changed) == 0 {
			detail = fmt.Sprintf("fields=none revision=%d disclosure_version=%d enabled=%t", next.Revision, next.DisclosureVersion, next.Enabled)
		}
		if err := appendAuditEventTx(ctx, tx, actor, action, principalActor(principalID), detail, now); err != nil {
			return err
		}
		if out.Disabled {
			if err := appendAuditEventTx(ctx, tx, actor, schema.AuditActionBotProfileDisabled, principalActor(principalID),
				fmt.Sprintf("revision=%d", next.Revision), now); err != nil {
				return err
			}
		}
		out.Profile = next
		return nil
	})
	if err != nil {
		return BotProfileWrite{}, err
	}
	s.announceRunsEnded(runs)
	return out, nil
}

// botProfileFields are the profile's writable fields, in the order a write's
// audit detail names them. disclosed marks those whose change re-announces
// the bot (design §2.1, disclosure_version).
var botProfileFields = []struct {
	name      string
	disclosed bool
	differs   func(a, b schema.BotProfileV1) bool
}{
	{"enabled", false, func(a, b schema.BotProfileV1) bool { return a.Enabled != b.Enabled }},
	{"persona", true, func(a, b schema.BotProfileV1) bool { return a.Persona != b.Persona }},
	{"provider_adapter", true, func(a, b schema.BotProfileV1) bool { return a.ProviderAdapter != b.ProviderAdapter }},
	{"provider_endpoint", true, func(a, b schema.BotProfileV1) bool { return a.ProviderEndpoint != b.ProviderEndpoint }},
	{"provider_locality", true, func(a, b schema.BotProfileV1) bool { return a.ProviderLocality != b.ProviderLocality }},
	{"provider_retention", true, func(a, b schema.BotProfileV1) bool { return a.ProviderRetention != b.ProviderRetention }},
	{"model", true, func(a, b schema.BotProfileV1) bool { return a.Model != b.Model }},
	{"trigger", false, func(a, b schema.BotProfileV1) bool { return a.Trigger != b.Trigger }},
	{"reply_to_agents", false, func(a, b schema.BotProfileV1) bool { return a.ReplyToAgents != b.ReplyToAgents }},
	{"context_messages", false, func(a, b schema.BotProfileV1) bool { return a.ContextMessages != b.ContextMessages }},
	{"context_max_age_seconds", false, func(a, b schema.BotProfileV1) bool { return a.ContextMaxAgeSeconds != b.ContextMaxAgeSeconds }},
	{"memory", false, func(a, b schema.BotProfileV1) bool { return a.Memory != b.Memory }},
}

func botProfileFieldNames() []string {
	out := make([]string, len(botProfileFields))
	for i, f := range botProfileFields {
		out[i] = f.name
	}
	return out
}

func changedBotProfileFields(prev, next schema.BotProfileV1) []string {
	var out []string
	for _, f := range botProfileFields {
		if f.differs(prev, next) {
			out = append(out, f.name)
		}
	}
	return out
}

func disclosureChanged(changed []string) bool {
	for _, f := range botProfileFields {
		if f.disclosed && slices.Contains(changed, f.name) {
			return true
		}
	}
	return false
}

// BotSharesChannel reports whether viewerID is a live member of a channel
// botID is also a live member of: who may read the bot's public disclosure
// (GET /v1/bots/{id}).
func (s *Store) BotSharesChannel(ctx context.Context, botID, viewerID int64) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx,
		`SELECT 1 FROM `+liveMembers+` a JOIN `+liveMembers+` b ON b.channel_id = a.channel_id
		 WHERE a.principal_id = ? AND b.principal_id = ? LIMIT 1`, botID, viewerID).Scan(&one)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: bot shares channel: %w", err)
	}
	return true, nil
}

// BotChannels lists the channels of GET /v1/bots/me for botID: those where it
// is a live member and its manifest grants read, in id order, with the
// channel's bot policy (its defaults when none is stored, design §2.5),
// always_on, and whether the channel's hosted opt-ins hold the bot with its
// current provider_id. A bot whose sponsor may not sponsor it now lists none
// (AgentManifestForAct, issue #3148): its manifest grants nothing.
func (s *Store) BotChannels(ctx context.Context, botID int64) ([]schema.BotChannelV1, error) {
	m, sponsorOK, err := s.AgentManifestForAct(ctx, botID)
	if errors.Is(err, ErrNotFound) {
		return []schema.BotChannelV1{}, nil
	}
	if err != nil {
		return nil, err
	}
	if !sponsorOK {
		return []schema.BotChannelV1{}, nil
	}
	// An agent with no profile holds no opt-in: its provider is "".
	profile, err := s.BotProfile(ctx, botID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	chans, err := s.ListChannelsForPrincipal(ctx, botID)
	if err != nil {
		return nil, err
	}
	out := []schema.BotChannelV1{}
	for _, c := range chans {
		if !m.AllowsChannel(c.ID, schema.ChannelPermissionRead) {
			continue
		}
		policy, err := s.ChannelBotPolicy(ctx, c.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, schema.BotChannelV1{
			ID:       c.ID,
			Name:     c.Name,
			Policy:   policy.Bots,
			AlwaysOn: policy.AlwaysOn,
			OptIn:    HostedOptInHolds(policy, botID, profile.ProviderID),
		})
	}
	return out, nil
}
