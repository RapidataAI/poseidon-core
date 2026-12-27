// Package writeruns is the approval-gated write loop (docs/design/write-access.md): agents propose
// on /agent/run/*, people approve the exact bytes on /api/runs, runners claim them on /runner/*.
package writeruns

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"

	"github.com/RapidataAI/poseidon-core/gateway/modules/write-runs/runner"
	"github.com/RapidataAI/poseidon-core/gateway/modules/write-runs/runs"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/podlayout"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
	"github.com/RapidataAI/poseidon-core/pkg/writerunsapi"
	"github.com/RapidataAI/poseidon-core/pkg/writerunsapi/providers/k8s"
)

//go:embed migrations/*.sql
var migrations embed.FS

// ID names the module's schema, Helm key and dashboard module.
const ID = writerunsapi.ModuleID

// ProviderFactory builds a write-run capability Provider from the gateway's environment.
type ProviderFactory func(getenv func(string) string) writerunsapi.Provider

// Option configures the write-runs module.
type Option func(*module)

// WithProvider registers an additional write-run capability provider under the write-runs module; settings are
// the variables its factory reads.
func WithProvider(factory ProviderFactory, settings ...moduleapi.Setting) Option {
	return withProvider((*writerunsapi.Registry).Register, factory, settings)
}

// WithDefaultProvider is WithProvider for one that gives way to another module's provider of the same capability.
func WithDefaultProvider(factory ProviderFactory, settings ...moduleapi.Setting) Option {
	return withProvider((*writerunsapi.Registry).RegisterDefault, factory, settings)
}

func withProvider(register func(*writerunsapi.Registry, string, writerunsapi.Provider) error, factory ProviderFactory,
	settings []moduleapi.Setting,
) Option {
	return func(m *module) {
		if factory != nil {
			m.providers = append(m.providers, func(reg *writerunsapi.Registry, getenv func(string) string) error {
				return register(reg, ID, factory(getenv))
			})
			m.settings = append(m.settings, settings...)
		}
	}
}

type module struct {
	providers []func(reg *writerunsapi.Registry, getenv func(string) string) error
	settings  []moduleapi.Setting
}

// New returns the write-runs module with k8s:rollout registered by default alongside core noop.
func New(opts ...Option) moduleapi.Module {
	m := module{}
	for _, opt := range opts {
		if opt != nil {
			opt(&m)
		}
	}
	return m
}

func (m module) Manifest() moduleapi.Manifest {
	files, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return moduleapi.Manifest{
		ID:         ID,
		Title:      "Write runs",
		Owners:     []string{"@LucStr"},
		Seams:      []moduleapi.Seam{moduleapi.SeamRunners, moduleapi.SeamSecrets},
		Migrations: files,
		Settings:   m.settings,
		Paths: moduleapi.Paths{
			Dashboard: []string{"/api/runs"},
			Agent:     []string{"/agent/run"},
			Sidecar:   []string{"/runner"},
		},
		Permissions: []moduleapi.PermissionRule{
			{Permission: runs.PermUse, Title: "Run scripts with a write-run capability", DefaultRole: moduleapi.RoleMember,
				Scoped: true},
			{Permission: runs.PermDecideAny, Title: "Decide and start anyone's runs", DefaultRole: moduleapi.RoleAdmin},
		},
		Shared: moduleapi.SharedRoutes{
			Capabilities: []moduleapi.SharedCapability{{Name: ID, Bare: true, Title: "Write-run proposals",
				Description: "Propose write runs (owner approval is always required).", Ceiling: true, Default: true}},
			Gated:   map[string]string{"/agent/run/propose": ID, "/agent/run/start": ID},
			Allowed: []string{"/agent/run/withdraw", "/agent/run/status", "/agent/run/capabilities"},
		},
	}
}

// Preflight validates pod-mode run-pod settings before the gateway serves /health.
func (module) Preflight(getenv func(string) string, log *slog.Logger) error {
	if getenv("POSEIDON_RUNNER_MODE") != runspec.RunnerModePod {
		return nil
	}
	if _, err := podlayout.ParseRunPodConfig(podlayout.EnvFunc(getenv), log); err != nil {
		return fmt.Errorf("invalid run-pod configuration: %w", err)
	}
	return nil
}

func (m module) Provision(_ context.Context, h moduleapi.Host) error {
	log := h.Logger()
	store := runs.New(h.DB())
	registry := writerunsapi.NewRegistry(h.Getenv).WithSecrets(h.Secrets())
	if err := registry.Register(ID, k8s.New(h.Getenv)); err != nil {
		return err
	}
	for _, register := range m.providers {
		if err := register(registry, h.Getenv); err != nil {
			return err
		}
	}
	writerunsapi.Offer(h.Services(), registry)
	chats, runners := h.Chats(), h.Runners()
	chats.Kinds("run")
	chats.Relay(runs.DecisionSource, runs.IsWakePrompt)
	decider := runs.NewDecider(store, registry, notifier{chats, runners}, h.Authz())
	decider.Record = runNotes{chats}
	decider.Authors = h.ChatAuthors()
	writerunsapi.OfferRuns(h.Services(), runs.NewService(decider))
	pods, err := runPodLauncher(h)
	if err != nil {
		return err
	}
	if pods != nil {
		decider.Pods = pods
	} else if c := h.Cluster(); c.Client() != nil {
		decider.SidecarReady = sidecarReady(c.Client(), c.SessionsNamespace())
	}

	agent := &RunHandler{Decider: decider, Runners: runners}
	h.Agent().Handle("/agent/run/propose", http.HandlerFunc(agent.HandlePropose),
		moduleapi.Quiet("renders as a run approval card"))
	h.Agent().Handle("/agent/run/start", http.HandlerFunc(agent.HandleStart), moduleapi.Noted(describeRunStart))
	h.Agent().Handle("/agent/run/withdraw", http.HandlerFunc(agent.HandleWithdraw),
		moduleapi.Quiet("the decider posts the withdrawal note"))
	h.Agent().Handle("/agent/run/status", http.HandlerFunc(agent.HandleStatus), moduleapi.Quiet("read"))
	h.Agent().Handle("/agent/run/capabilities", http.HandlerFunc(agent.HandleCatalog), moduleapi.Quiet("read"))
	registerRunner(h, &runner.Handler{Decider: decider, Liveness: runners, PodsOnly: pods != nil, Vessels: h.Cluster()})

	dash := &dashboard{decider: decider, users: h.Users()}
	dash.register(h.Dashboard())
	h.Sessions().Overlay(dash.pendingRuns())
	h.Inbox().Register(runs.InboxSource{Store: store})
	h.Navigation().Register(moduleapi.NavigationSource{TabID: "runs",
		Read: func(ctx context.Context, v moduleapi.Viewer) (moduleapi.NavigationBadge, error) {
			proposed, mine, err := store.CountProposed(ctx, v.UserID)
			b := moduleapi.CountBadge(proposed)
			b.Highlight = mine > 0
			return b, err
		}})

	h.Vessels().OnCreate(func(c *moduleapi.VesselCreate) { c.Runner = true })
	h.Worker("sweeper", func(ctx context.Context) { decider.RunSweeper(ctx, log) })
	if pods != nil {
		h.Worker("run-pods", func(ctx context.Context) { pods.reapRunPods(ctx, decider, log) })
	}
	return nil
}

// registerRunner mounts /runner/* behind core's runner token and nothing else: it hands out
// credentials, so neither an agent nor a person may reach it (runner_routes_test.go).
func registerRunner(h moduleapi.Host, rh *runner.Handler) {
	sidecar := h.Sidecar(h.Runners().Authenticate)
	sidecar.Handle("/runner/claim", http.HandlerFunc(rh.HandleClaim))
	sidecar.Handle("/runner/report", http.HandlerFunc(rh.HandleReport))
}

// notifier tells a session about its run through the module's relay and hands a started run to
// the vessel's runner; both wake a slept pod.
type notifier struct {
	chats   moduleapi.ChatPoint
	runners moduleapi.Runners
}

func (n notifier) EnqueuePrompt(ctx context.Context, vessel, sessionKey, prompt, source string) error {
	to := moduleapi.ChatRef{Vessel: vessel, SessionKey: sessionKey}
	return n.chats.Inject(ctx, to, source, prompt,
		moduleapi.Unshown("RecordRunNote already showed the run's decision or result"))
}

func (n notifier) EnqueueRunDispatch(ctx context.Context, vessel string, runID int64) error {
	return n.runners.Dispatch(ctx, vessel, runID)
}
