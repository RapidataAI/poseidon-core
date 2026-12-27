// Package memory is the Memory module: each person's agent auto-memory, which their vessels sync
// over /agent/memory and Settings › You edits. Once it has grown by a few revisions and a day has
// passed, it dreams: a session on their own credential tidies it in one revision and nominates the rules
// others need. A lesson two people learned on their own is shown to every session beside the commands it is
// about, and leaves again on what those agents say of it (lifecycle.go).
package memory

import (
	"context"
	"embed"
	"io/fs"
	"net/http"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

//go:embed migrations/*.sql
var migrations embed.FS

//go:embed brief.md
var brief string

// ID names the module's schema, Helm key and chat-note prefix.
const ID = "memory"

const (
	route = "/agent/memory/dream"
	// syncReason is why a vessel's sync posts no chat note.
	syncReason = "auto-memory sync, every turn"
	// source is the vessel's poseidon.codes/source label.
	source = "memory-dream"
	// memoryHarness keeps the memory this module syncs and runs the dream: the dream edits its format.
	memoryHarness = "claude"
	defaultModel  = "claude-sonnet-5-5"
	effort        = "medium"
	// lessonsShown is the off switch for showing lessons.
	lessonsShown = "POSEIDON_MEMORY_LESSONS_SHOWN"
)

// profile reads and rewrites the owner's memory and nothing else: no web, repos, secrets or memory sync.
var profile = moduleapi.Profile{Name: ID + "-dream", Routes: []string{route, lessonsRoute}}

type module struct{}

// New returns the Memory module.
func New() moduleapi.Module { return module{} }

func (module) Manifest() moduleapi.Manifest {
	files, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return moduleapi.Manifest{ID: ID, Title: "Memory", Owners: []string{"@LucStr"}, Migrations: files,
		Requires: []string{memoryHarness},
		Seams:    []moduleapi.Seam{moduleapi.SeamMemory},
		Paths:    moduleapi.Paths{Dashboard: []string{"/api/memory"}, Agent: []string{"/agent/memory"}},
		Profiles: []moduleapi.Profile{profile},
		Settings: []moduleapi.Setting{
			{Env: "POSEIDON_MEMORY_LESSONS_SHOWN", Kind: moduleapi.SettingBool, Default: "true",
				Editable: true, Label: "Show lessons to agents",
				Help: "Rules two people's agents learned on their own reach other sessions beside the command they are about. " +
					"Off, active sessions stop showing them within half an hour."},
			{Env: "POSEIDON_MEMORY_DREAM_MODEL", Kind: moduleapi.SettingString, Default: defaultModel},
		},
		Shared: moduleapi.SharedRoutes{
			Capabilities: []moduleapi.SharedCapability{{Name: sharedMemory, Bare: true, Title: "Personal memory",
				Description: "Read your personal memory files (writes stay blocked)."}},
			Checked: []string{"/agent/memory", route, lessonsRoute, lessonsRoute + "/live",
				lessonsRoute + "/{key}/{verdict}"},
		}}
}

func (module) Provision(_ context.Context, h moduleapi.Host) error {
	h.Chats().Kinds(ID)
	(&settings{memory: h.Memory(), log: h.Logger()}).register(h.Dashboard())
	h.Agent().Handle("/agent/memory", sharedOwnerOnly(&syncer{memory: h.Memory(), log: h.Logger()}),
		moduleapi.Quiet(syncReason))
	h.Agent().Handle(route, sharedOwnerOnly(&agent{memory: h.Memory()}), moduleapi.Noted(describe))
	lessons := &lessonStore{pool: h.DB()}
	h.Agent().Handle(lessonsRoute, &lessonsAgent{store: lessons, memory: h.Memory(), log: h.Logger()},
		moduleapi.Noted(describeNomination))
	(&lessonsSettings{store: lessons, authz: h.Authz(), spawner: h.Spawner(), log: h.Logger()}).register(h.Dashboard())
	isShown := func() bool { return h.Settings().Bool(lessonsShown) }
	shown := &shownLessons{store: lessons, shown: isShown, log: h.Logger()}
	h.Agent().Handle("GET "+lessonsRoute+"/live", http.HandlerFunc(shown.live),
		moduleapi.Quiet("fetched by every session"))
	h.Agent().Handle("POST "+lessonsRoute+"/{key}/{verdict}", http.HandlerFunc(shown.report),
		moduleapi.Quiet("an agent's word on a note, not work of the chat's"))
	d := &dreamer{lessons: lessons, shown: isShown, memory: h.Memory(), store: &store{pool: h.DB()}, spawner: h.Spawner(),
		model: h.Settings().String("POSEIDON_MEMORY_DREAM_MODEL"), log: h.Logger(), now: time.Now}
	h.Worker("dream", d.run)
	return nil
}
