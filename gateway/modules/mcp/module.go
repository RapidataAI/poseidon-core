// Package mcp is the MCP module: the gateway's OAuth broker for the `auth: oauth` MCP servers in
// people's packs, and the change sets that hold their write calls until the account owner approves.
package mcp

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpchanges"
	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp/mcpgrant"
	"github.com/RapidataAI/poseidon-core/pkg/chatapi"
	"github.com/RapidataAI/poseidon-core/pkg/dumpapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/oauthgrant"
	"github.com/RapidataAI/poseidon-core/pkg/safehttp"
)

//go:embed migrations/*.sql
var migrations embed.FS

// ID names the module's schema, Helm key and dashboard module.
const ID = "mcp"

type module struct{}

// New returns the MCP module.
func New() moduleapi.Module { return module{} }

func (module) Manifest() moduleapi.Manifest {
	files, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return moduleapi.Manifest{
		ID:         ID,
		Title:      "MCP servers",
		Owners:     []string{"@LucStr"},
		Seams:      []moduleapi.Seam{moduleapi.SeamPackMCP, moduleapi.SeamSecrets},
		Uses:       []string{dumpapi.ModuleID},
		Migrations: files,
		Paths: moduleapi.Paths{
			Dashboard: []string{"/api/connections", "/api/mcp-changes", "/api/mcp-delegations"},
			Agent:     []string{"/agent/mcp"},
			Page:      []string{"/auth/mcp/callback"},
		},
		Settings: []moduleapi.Setting{
			{Env: "POSEIDON_MCP_OAUTH_CLIENTS", Kind: moduleapi.SettingJSON},
			{Env: "POSEIDON_MCP_OAUTH_CLIENT_SECRET_*", Kind: moduleapi.SettingString, Secret: true},
			{Env: "POSEIDON_MCP_OAUTH_PUBLIC_REDIRECT_URL", Kind: moduleapi.SettingURL, Helm: "oauthPublicRedirectURL"},
		},
		// Each handler checks the session's mcp:<server> setting, and refuses a shared proposal, itself.
		Shared: moduleapi.SharedRoutes{Checked: []string{"/agent/mcp/", "/agent/mcp/changes/", "/agent/mcp/changes/propose"}},
	}
}

func (module) Provision(_ context.Context, h moduleapi.Host) error {
	changes := &mcpchanges.Decider{Store: mcpchanges.New(h.DB()), Notify: h.Chats(), People: h.Users()}
	pub, _ := dumpapi.Use(h.Services())
	if pub != nil {
		changes.Discard = discardSet(pub)
	}
	h.Chats().Kinds("mcp")
	h.Chats().Relay(mcpchanges.Relay, mcpchanges.IsWakePrompt)
	h.Inbox().Register(mcpchanges.InboxSource{Store: changes.Store, People: h.Users()})
	sets := changeSets{d: changes, pub: pub}
	h.Sessions().Overlay(sets.overlay())
	h.Dashboard().HandleFunc("/api/mcp-changes/", sets.handle)
	// Held writes: expire sets nobody decided in time, fail any whose sending a restart cut off.
	h.Worker("change-set-sweeper", changes.RunSweeper)
	return registerOAuth(h, changes, pub)
}

// registerOAuth serves connect, the callback, the proxy and change summaries, and lets approved
// sets be sent, only with a public URL: an authorization server redirects the browser back to it.
func registerOAuth(h moduleapi.Host, changes *mcpchanges.Decider, pub dumpapi.Publisher) error {
	publicURL := strings.TrimRight(h.Settings().String("GATEWAY_PUBLIC_URL"), "/")
	if publicURL == "" {
		return nil
	}
	orgClients, err := mcpgrant.OrgClientsFromEnv(h.Settings().String("POSEIDON_MCP_OAUTH_CLIENTS"), h.Getenv)
	if err != nil {
		return fmt.Errorf("invalid MCP OAuth client configuration: %w", err)
	}
	callback := publicURL + "/auth/mcp/callback"
	publicRedirect := h.Settings().String("POSEIDON_MCP_OAUTH_PUBLIC_REDIRECT_URL")
	redirect, clientMetadataURL := callback, ""
	var publicHost, publicPath string
	var forward http.Handler
	if publicRedirect != "" {
		redirect = publicRedirect
		if publicHost, publicPath, forward, err = oauthgrant.PublicRoute(publicRedirect, callback); err != nil {
			return fmt.Errorf("invalid POSEIDON_MCP_OAUTH_PUBLIC_REDIRECT_URL: %w", err)
		}
		clientMetadataURL = "https://" + publicHost + mcpgrant.ClientMetadataPath
	}
	safe := safehttp.Client(15 * time.Second)
	grants := &mcpgrant.Registry{Vault: h.Vault(), RedirectURL: redirect, HTTP: safe,
		Discover: &mcpgrant.Discoverer{HTTP: safe}, OrgClients: orgClients, Clients: mcpgrant.DBClients{DB: h.DB()},
		ClientMetadataURL: clientMetadataURL}
	conns := &mcpgrant.Connections{
		Registry: grants,
		Servers:  h.PackMCP(),
		Secrets:  h.Secrets(),
		FlowKey:  h.Identity().SigningKey("mcp oauth flow"),
	}
	h.Sessions().RestartReasons(connectedSince(h.PackMCP(), h.Vault()))
	h.Dashboard().HandleFunc("/api/connections", conns.HandleList)
	h.Dashboard().HandleFunc("/api/connections/", conns.HandleList)
	h.Page().HandleFunc("/api/connections/{id}/connect", conns.HandleConnect)
	h.Page().HandleFunc("/api/connections/{id}/connect/{$}", conns.HandleConnect)
	h.Page().HandleFunc("/auth/mcp/callback", conns.HandleCallback)

	upstream := safehttp.Client(5 * time.Minute)
	h.Agent().Handle("/agent/mcp/", &MCPProxy{
		Servers:     h.PackMCP(),
		Grants:      grants,
		Authors:     h.ChatAuthors(),
		HTTP:        upstream,
		Notify:      dmByID(h.Users(), chatapi.Of(h.Services()).DirectMessage),
		SessionURL:  sessionURL(h.Cluster()),
		Changes:     changes.Store,
		Stage:       pub,
		SettingsURL: publicURL + mcpgrant.SettingsPath,
	}, moduleapi.Quiet("MCP proxy; a held write renders as a change-set card"))
	h.Agent().Handle("/agent/mcp/changes/", &MCPAgentChanges{
		Store: changes.Store, Decider: changes, Authors: h.ChatAuthors(),
	}, moduleapi.Quiet("a change set's summary, or its withdrawal by the holding session"))
	h.Agent().Handle("/agent/mcp/changes/propose", &MCPProposals{Servers: h.PackMCP(), Grants: grants,
		Authors: h.ChatAuthors(), HTTP: upstream, Changes: changes.Store, DashboardURL: publicURL, Stage: pub,
		People: h.Users(), Notify: dmByID(h.Users(), chatapi.Of(h.Services()).DirectMessage)},
		moduleapi.Quiet("a proposal renders as a change-set card"))
	h.Dashboard().Handle("/api/mcp-delegations", &MCPDelegations{Store: changes.Store, Servers: h.PackMCP(),
		Decider: changes, People: h.Users()})
	changes.Exec = &MCPChangeExecutor{Servers: h.PackMCP(), Grants: grants, HTTP: upstream, Publish: pub}
	changes.Record = &MCPChangeNotes{Chats: h.Chats()}

	// Only the external ingress routes the public host here, and only for these two paths.
	if publicRedirect != "" {
		h.Hosts().Path(publicHost, publicPath, forward)
		h.Hosts().Path(publicHost, mcpgrant.ClientMetadataPath, mcpgrant.ClientMetadata(clientMetadataURL, redirect))
	}
	h.Logger().Info("OAuth MCP servers enabled", "orgClients", len(orgClients), "redirectURL", redirect)
	return nil
}

func sessionURL(c moduleapi.Cluster) func(ctx context.Context, vessel string) string {
	return func(ctx context.Context, vessel string) string {
		info, ok, err := c.Vessel(ctx, vessel)
		if err != nil || !ok {
			return ""
		}
		return info.URL
	}
}
