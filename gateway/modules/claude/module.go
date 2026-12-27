// Package claude is the Claude module: Claude Code on Anthropic, on each person's own Claude tokens, one of
// them the default new vessels mount. Off, the claude harness and claude-* models are refused.
package claude

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/modules/claude/operator"
	"github.com/RapidataAI/poseidon-core/gateway/modules/claude/sqlc"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

//go:embed migrations/*.sql
var migrations embed.FS

// ID is the module id, its Helm key, its schema, its chat-note prefix and the harness it serves.
const ID = "claude"

const credentialsPath = "/api/user/credentials/claude"

type module struct{}

// New returns the Claude module.
func New() moduleapi.Module { return module{} }

func (module) Manifest() moduleapi.Manifest {
	files, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return moduleapi.Manifest{
		ID:         ID,
		Title:      "Claude",
		Owners:     []string{"@LucStr"},
		Seams:      []moduleapi.Seam{moduleapi.SeamCredentials},
		Migrations: files,
		Paths:      moduleapi.Paths{Dashboard: []string{credentialsPath}},
		Agents:     moduleapi.AgentIDs{Harnesses: []string{ID}, ModelPrefixes: []string{"claude-"}},
		Harnesses:  []moduleapi.Harness{harness},
		Vessel:     &moduleapi.VesselPart{},
	}
}

var harness = moduleapi.Harness{
	ID: ID, Providers: []string{moduleapi.NativeProvider}, Adapter: operator.Harness(),
	ValidateModel: func(provider, _ string) error {
		if provider != "" && !moduleapi.IsNativeProvider(provider) {
			return fmt.Errorf("harness %s cannot pair with provider %q: Claude Code reaches Anthropic directly", ID, provider)
		}
		return nil
	},
	ToolKinds: map[string]string{
		"askuserquestion": moduleapi.ToolSkip, "exitplanmode": moduleapi.ToolSkip, "bash": moduleapi.ToolShell,
		"read": moduleapi.ToolRead, "notebookread": moduleapi.ToolRead, "grep": moduleapi.ToolSearch,
		"glob": moduleapi.ToolFind, "ls": moduleapi.ToolFind, "edit": moduleapi.ToolEdit,
		"multiedit": moduleapi.ToolEdit, "notebookedit": moduleapi.ToolEdit, "write": moduleapi.ToolWrite,
		"webfetch": moduleapi.ToolFetch, "websearch": moduleapi.ToolWebSearch, "task": moduleapi.ToolDelegate,
		"agent": moduleapi.ToolDelegate, "todowrite": moduleapi.ToolPlan,
	},
	InjectedPromptPrefixes: []string{"<command-", "<local-command", "<task-notification", "<system-reminder",
		"[Request interrupted"},
	ChatFiles:           keepChatFiles,
	ReservedEnvPrefixes: []string{"ANTHROPIC_", "CLAUDE_"},
}

// needsToken reports whether a vessel on sel spends a Claude token: Claude Code on Anthropic (not
// through another provider or OpenRouter), or any claude-* model.
func needsToken(sel moduleapi.AgentSelection) bool {
	model := strings.ToLower(sel.Model)
	if strings.HasPrefix(model, "claude-") {
		return true
	}
	native := sel.Provider == "" || moduleapi.IsNativeProvider(sel.Provider)
	return sel.Harness == ID && native && !strings.HasPrefix(model, "openrouter/")
}

func (module) Provision(_ context.Context, h moduleapi.Host) error {
	h.Chats().Kinds(ID)
	p := &pool{services: h.Services(), keys: h.PersonCredentials(), usage: sqlc.New(h.DB()), log: h.Logger()}
	p.register(h.Dashboard())
	h.Credentials().Overlay(moduleapi.CredentialsOverlay{Keys: statusKeys, Read: p.status})
	h.Agents().Mounts(mounter{services: h.Services(), log: h.Logger()}.mount)
	v := &vessels{cluster: h.Cluster(), keys: h.PersonCredentials(), chats: h.Chats(), usage: p.usage, log: h.Logger()}
	h.Agents().Reports(v.report)
	h.Sessions().Logins(v.logins)
	return nil
}
