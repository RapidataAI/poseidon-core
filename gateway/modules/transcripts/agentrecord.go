package transcripts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"

	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// agentKey is the agent a vessel last ran, written beside its snapshot at each upload.
func agentKey(vessel string) string { return "agents/" + vessel + ".json" }

// agentRecord outlives the Vessel CR it is read from, so a salvage starts the same agent.
type agentRecord struct {
	Harness        string            `json:"harness"`
	Provider       string            `json:"provider,omitempty"`
	Model          string            `json:"model,omitempty"`
	Effort         string            `json:"effort,omitempty"`
	AgentMode      string            `json:"agentMode,omitempty"`
	SessionModels  map[string]string `json:"sessionModels,omitempty"`
	SessionEfforts map[string]string `json:"sessionEfforts,omitempty"`
}

// ChatAgent is the agent one chat ran on, as GET /api/transcripts/chats/{chat} reports it.
type ChatAgent struct {
	Harness string `json:"harness"`
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
}

// snapshotHarness is the harness a snapshot's metadata names.
func snapshotHarness(obj Object) string {
	return obj.Metadata[metaHarness]
}

func recordOf(v *poseidonv1alpha1.Vessel) agentRecord {
	r := agentRecord{Harness: string(v.Spec.Harness),
		Provider: string(v.Spec.Provider), Model: v.Spec.Model, Effort: string(v.Spec.Effort),
		AgentMode: string(v.Spec.AgentMode)}
	// The record keys overrides by pane: a salvaged vessel's chats get new ids but keep their panes.
	for _, c := range v.Status.Chats {
		if c.Model != nil {
			if r.SessionModels == nil {
				r.SessionModels = map[string]string{}
			}
			r.SessionModels[c.Session] = *c.Model
		}
		if c.Effort != nil {
			if r.SessionEfforts == nil {
				r.SessionEfforts = map[string]string{}
			}
			r.SessionEfforts[c.Session] = string(*c.Effort)
		}
	}
	return r
}

// provider is the backend its harness pairs with.
func (r agentRecord) provider(agents moduleapi.AgentPoint) string {
	h, _ := agents.Harness(r.Harness)
	p, err := h.ResolveProvider(r.Provider, r.Provider != "")
	if err != nil {
		return r.Provider
	}
	return p
}

// forChat is the agent sessionKey's chat ran: its own model and effort once it switched them.
func (r agentRecord) forChat(sessionKey string) ChatAgent {
	a := ChatAgent{Harness: r.Harness, Model: r.Model, Effort: r.Effort}
	if m, ok := r.SessionModels[sessionKey]; ok {
		a.Model = m
	}
	if e, ok := r.SessionEfforts[sessionKey]; ok {
		a.Effort = e
	}
	return a
}

// saveAgent records the calling vessel's agent; a vessel the cluster no longer finds keeps its last record.
func saveAgent(ctx context.Context, store Store, cluster moduleapi.Cluster, vessel string) error {
	var v poseidonv1alpha1.Vessel
	key := client.ObjectKey{Namespace: cluster.SessionsNamespace(), Name: vessel}
	if err := cluster.Client().Get(ctx, key, &v); err != nil {
		return client.IgnoreNotFound(err)
	}
	b, err := json.Marshal(recordOf(&v))
	if err != nil {
		return err
	}
	_, err = store.Put(ctx, agentKey(vessel), bytes.NewReader(b), nil)
	return err
}

// readAgent is vessel's record; found is false when none has been saved yet or it is unreadable.
func readAgent(ctx context.Context, store Store, vessel string) (agentRecord, bool, error) {
	rc, err := openIfExists(ctx, store, agentKey(vessel))
	if errors.Is(err, ErrNotFound) {
		return agentRecord{}, false, nil
	}
	if err != nil {
		return agentRecord{}, false, err
	}
	defer func() { _ = rc.Close() }()
	var r agentRecord
	if err := json.NewDecoder(io.LimitReader(rc, 1<<20)).Decode(&r); err != nil || r.Harness == "" {
		slog.WarnContext(ctx, "transcripts: unreadable agent record", "vessel", vessel, "err", err)
		return agentRecord{}, false, nil
	}
	return r, true, nil
}

// seedOverrides gives a vessel recreated under its name the per-chat models and efforts its record holds,
// which its new CR starts without; each applies at that chat's next delivery, as a switch would.
func seedOverrides(ctx context.Context, store Store, cluster moduleapi.Cluster, vessel string) error {
	rec, found, err := readAgent(ctx, store, vessel)
	if err != nil || !found || len(rec.SessionModels)+len(rec.SessionEfforts) == 0 {
		return err
	}
	key := client.ObjectKey{Namespace: cluster.SessionsNamespace(), Name: vessel}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var v poseidonv1alpha1.Vessel
		if err := cluster.Client().Get(ctx, key, &v); err != nil {
			return client.IgnoreNotFound(err)
		}
		changed := false
		for pane, m := range rec.SessionModels {
			if id, ok := v.ChatOfSession(pane); ok {
				changed = v.UpdateChat(id, func(c *poseidonv1alpha1.VesselChat) bool {
					if c.Model != nil {
						return false
					}
					c.Model = &m
					return true
				}) || changed
			}
		}
		for pane, e := range rec.SessionEfforts {
			effort := poseidonv1alpha1.VesselEffort(e)
			if id, ok := v.ChatOfSession(pane); ok {
				changed = v.UpdateChat(id, func(c *poseidonv1alpha1.VesselChat) bool {
					if c.Effort != nil {
						return false
					}
					c.Effort = &effort
					return true
				}) || changed
			}
		}
		if !changed {
			return nil
		}
		return cluster.Client().Status().Update(ctx, &v)
	})
}
