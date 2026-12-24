package server

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// ensureTestSponsor gives an agent an eligible sponsor when it has none, so
// a test about something else is not refused at use (issue #3148: an agent
// acts only while an enabled operator or owner sponsors it). The sponsor is
// the lowest-id enabled owner, or, on a fixture with no operator at all, an
// owner made for it ("test-sponsor"), keeping every credential.
func ensureTestSponsor(t *testing.T, srv *Server, agentID int64) {
	t.Helper()
	ctx := context.Background()
	if p, err := srv.store.PrincipalByID(ctx, agentID); err != nil || p.Kind != store.PrincipalAgent {
		return
	}
	if _, found, err := srv.store.AgentSponsor(ctx, agentID); err != nil {
		t.Fatalf("AgentSponsor: %v", err)
	} else if found {
		return
	}
	var owner int64
	page, err := srv.store.ListPrincipals(ctx, store.PrincipalFilter{Kind: store.PrincipalHuman, Role: store.RoleOperator, State: schema.PrincipalStateActive, Limit: 200}, time.Now())
	if err != nil {
		t.Fatalf("ListPrincipals: %v", err)
	}
	for i := len(page) - 1; i >= 0; i-- {
		if page[i].Owner && page[i].DisabledAt == nil {
			owner = page[i].ID
			break
		}
	}
	if owner == 0 {
		res, err := srv.store.BootstrapOperatorWith(ctx, "test-sponsor", store.BootstrapOptions{KeepExistingCredentials: true})
		if err != nil && !errors.Is(err, store.ErrOperatorExists) {
			t.Fatalf("BootstrapOperatorWith: %v", err)
		}
		owner = res.Principal.ID
	}
	if owner == 0 {
		return
	}
	if _, err := srv.store.SetAgentSponsor(ctx, "system", 0, agentID, owner); err != nil {
		t.Fatalf("SetAgentSponsor: %v", err)
	}
}

// setAgentManifest writes an agent manifest granting caps (every capability
// when caps is nil) with read and post in each of channelIDs. It does not
// touch channel membership.
func setAgentManifest(t *testing.T, srv *Server, agentID int64, caps []schema.Capability, channelIDs ...int64) {
	t.Helper()
	if caps == nil {
		// Every capability but the member-like ones (issue #3152): the
		// fixtures' agents prove those routes refuse an agent without
		// them, and agent_member_grants_test.go is the agent that holds
		// them.
		caps = withoutMemberLike(schema.Capabilities())
	}
	req := schema.PutAgentManifestRequestV1{DisplayName: "test agent", Tier: schema.AgentTierC, Capabilities: caps}
	for _, id := range channelIDs {
		req.Channels = append(req.Channels, schema.ChannelGrant{
			ChannelID:   id,
			Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead, schema.ChannelPermissionPost},
		})
	}
	if _, _, err := srv.store.PutAgentManifest(context.Background(), "system", agentID, req); err != nil {
		t.Fatalf("PutAgentManifest: %v", err)
	}
	ensureTestSponsor(t, srv, agentID)
}

// withoutMemberLike is caps without channels.create_owned,
// channels.join_public and directory.read.
func withoutMemberLike(caps []schema.Capability) []schema.Capability {
	return slices.DeleteFunc(slices.Clone(caps), func(c schema.Capability) bool {
		return c == schema.CapabilityChannelsCreateOwned || c == schema.CapabilityChannelsJoinPublic || c == schema.CapabilityDirectoryRead
	})
}

// grantAgent gives an agent everything it needs to use one channel through
// both gates: membership, and a manifest with every capability plus read and
// post there.
func grantAgent(t *testing.T, srv *Server, agentID, channelID int64) {
	t.Helper()
	if _, err := srv.store.AddChannelMember(context.Background(), "system", channelID, agentID, 0); err != nil {
		t.Fatalf("AddChannelMember: %v", err)
	}
	setAgentManifest(t, srv, agentID, nil, channelID)
}
