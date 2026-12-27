package mcp

import (
	"context"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpgrant"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/oauthgrant"
)

type pinnedServers map[string]mcpspec.Server

func (p pinnedServers) ForVessel(context.Context, string) (map[string]mcpspec.Server, bool, error) {
	return p, true, nil
}

func (p pinnedServers) ForUser(context.Context, string) (map[string]mcpspec.Server, error) {
	return p, nil
}

func TestRestartNamesServersConnectedSinceThePodStarted(t *testing.T) {
	ctx := context.Background()
	const owner = "riley@example.com"
	started := time.Date(2026, 10, 23, 8, 0, 0, 0, time.UTC)
	vault := &moduletest.Vault{}
	connect := func(id string, at time.Time) {
		st := mcpgrant.NewStore(id, vault, nil)
		st.Now = func() time.Time { return at }
		if err := st.Save(ctx, owner, oauthgrant.Token{ClientID: "c", AccessToken: "a"}); err != nil {
			t.Fatal(err)
		}
	}
	connect("example", started.Add(time.Minute))
	connect("gdrive", started.Add(-time.Hour))
	servers := pinnedServers{
		"example":   {ID: "example", Title: "Example", Auth: mcpspec.AuthOAuth},
		"gdrive":    {ID: "gdrive", Auth: mcpspec.AuthOAuth},
		"gmail":     {ID: "gmail", Auth: mcpspec.AuthOAuth},
		"acme-docs": {ID: "acme-docs", Requires: []string{"ACME_DOCS_KEY"}},
	}
	got, err := connectedSince(servers, vault)(ctx, moduleapi.LiveVessel{Name: "session-a", OwnerID: owner}, started)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != (moduleapi.RestartReason{Change: "mcp-connected", Server: "Example"}) {
		t.Errorf("reasons = %+v; want only Example, connected after the pod started", got)
	}
}
