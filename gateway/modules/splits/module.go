// Package splits is the Splits module: a vessel's proposed decomposition into child vessels,
// its approval and the feature tree the approved children form.
package splits

import (
	"context"
	"embed"
	"io/fs"
	"net/http"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/machineprofile"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/splitsapi"
)

//go:embed migrations/*.sql
var migrations embed.FS

// ID names the module's schema, Helm key and dashboard module.
const ID = splitsapi.ModuleID

type module struct{}

// New returns the Splits module.
func New() moduleapi.Module { return module{} }

func (module) Manifest() moduleapi.Manifest {
	files, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return moduleapi.Manifest{
		ID: ID, Title: "Splits", Owners: []string{"@LucStr"}, Migrations: files,
		Seams: []moduleapi.Seam{moduleapi.SeamWork},
		Paths: moduleapi.Paths{
			Agent:          []string{"/agent/spawn", "/agent/message"},
			SessionActions: []string{"decomposition"},
		},
		Shared: moduleapi.SharedRoutes{
			Capabilities: []moduleapi.SharedCapability{
				{Name: "splits", Bare: true, Title: "Fleet splits", Ceiling: true, Default: true,
					Description: "Propose child vessels (owner approval is always required)."},
				{Name: "message", Bare: true, Title: "Cross-session messages", Ceiling: true,
					Description: "Send messages to parent, child, or peer sessions."},
			},
			Gated: map[string]string{"/agent/spawn": "splits", "/agent/message": "message"},
		},
	}
}

func (module) Provision(_ context.Context, h moduleapi.Host) error {
	st := NewStore(h.DB(), h.Users())
	read := vesselReader(h.Cluster())
	work, sessions, chats := h.Work(), h.Sessions(), h.Chats()

	chats.Kinds("spawn", "message")
	chats.Relay(decisionSource, isDecisionEcho)
	chats.Relay(reportUpSource, isReportUpEcho)
	chats.Relay(relayParent, isParentEcho)
	chats.Relay(relayChild, isChildEcho)
	chats.Relay(relayPeer, isPeerEcho)
	chats.Relay(relayStalled, isStalledEcho)

	decider := &Decider{store: st, spawner: h.Spawner(), agents: h.Agents(), work: work, authz: h.Authz(), chats: chats,
		vessel: read}
	machines, err := machineprofile.Parse(h.Getenv(machineprofile.EnvVar))
	if err != nil {
		return err
	}
	spawn := &SpawnHandler{
		store: st, work: work, live: sessions.Live, vessel: read, decider: decider, machines: machines,
	}
	message := &MessageHandler{store: st, work: work, chats: chats, authors: h.ChatAuthors(), vessel: read}
	h.Agent().Handle("/agent/spawn", http.HandlerFunc(spawn.HandleSpawn), moduleapi.Noted(describeSpawn))
	h.Agent().Handle("/agent/message", http.HandlerFunc(message.HandleMessage), moduleapi.Noted(describeMessage))
	sessions.Action("decomposition", decider.handleDecomposition)
	sessions.Overlay(proposalOverlay(st))
	sessions.Overlay(splitOverlay(st))
	h.Inbox().Register(approvals{store: st})

	h.Vessels().OnStop(stallNotice{store: st, chats: chats, vessel: read}.stopped)
	work.OnStateChanged(rollUp{store: st, work: work, sessions: sessions, chats: chats}.changed)
	work.ShowLineage(st.Lineages)
	splitsapi.Offer(h.Services(), st)
	return nil
}

// vesselReader reads a live Vessel; a missing one is nil, no error.
func vesselReader(c moduleapi.Cluster) func(ctx context.Context, name string) (*poseidonv1alpha1.Vessel, error) {
	return func(ctx context.Context, name string) (*poseidonv1alpha1.Vessel, error) {
		if c == nil || name == "" {
			return nil, nil
		}
		var v poseidonv1alpha1.Vessel
		err := c.Client().Get(ctx, client.ObjectKey{Namespace: c.SessionsNamespace(), Name: name}, &v)
		if kerrors.IsNotFound(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return &v, nil
	}
}
