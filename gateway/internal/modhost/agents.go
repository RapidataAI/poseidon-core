package modhost

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func (mh *moduleHost) Agents() moduleapi.AgentPoint { return moduleAgents{mh} }

type moduleAgents struct{ mh *moduleHost }

func (a moduleAgents) Keys(fn moduleapi.AgentKeys) {
	m := a.mh.m
	if m.sealed {
		panic("modhost: module " + m.man.ID + " registered agent keys outside Provision")
	}
	if err := a.mh.h.svc.Agents.AddKeys(m.man.ID, fn); err != nil {
		panic("modhost: module " + m.man.ID + ": " + err.Error())
	}
}

func (a moduleAgents) Mounts(fn moduleapi.AgentMounts) {
	m := a.mh.m
	if m.sealed {
		panic("modhost: module " + m.man.ID + " registered agent mounts outside Provision")
	}
	if err := a.mh.h.svc.Agents.AddMounts(m.man.ID, a.readKeys(), fn); err != nil {
		panic("modhost: module " + m.man.ID + ": " + err.Error())
	}
}

// readKeys reads the module's own keys of a person, none on a gateway without per-user credentials.
func (a moduleAgents) readKeys() agents.KeyReader {
	pc := a.mh.PersonCredentials()
	if _, off := pc.(noPersonCredentials); off {
		return func(context.Context, string) (map[string][]byte, error) { return map[string][]byte{}, nil }
	}
	return pc.ByUser
}

func (a moduleAgents) Reports(fn moduleapi.AgentReports) {
	m := a.mh.m
	if m.sealed {
		panic("modhost: module " + m.man.ID + " registered agent reports outside Provision")
	}
	if err := a.mh.h.svc.Agents.AddReports(m.man.ID, fn); err != nil {
		panic("modhost: module " + m.man.ID + ": " + err.Error())
	}
}

func (a moduleAgents) Check(sel moduleapi.AgentSelection) *moduleapi.SpawnError {
	return a.mh.h.svc.Agents.Check(sel)
}

func (moduleAgents) Harness(id string) (moduleapi.Harness, bool) { return agents.Harness(id) }

func (moduleAgents) TranscriptStores() []string { return agents.TranscriptStores() }

// KeySender is core's moduleapi.AgentPoint.Send (*usercreds.Store).
type KeySender interface {
	Send(ctx context.Context, kind, userID string, req *http.Request) (*http.Response, error)
}

func (a moduleAgents) Send(ctx context.Context, kind, ownerID string, req *http.Request) (*http.Response, error) {
	if a.mh.h.svc.Keys == nil {
		return nil, moduleapi.ErrNoCredentials
	}
	return a.mh.h.svc.Keys.Send(ctx, kind, ownerID, req)
}

// checkAgentOverlaps refuses two compiled-in modules claiming one agent id or model prefix.
func checkAgentOverlaps(all []*module) error {
	for i, m := range all {
		for _, o := range all[:i] {
			if what := o.man.Agents.Overlaps(m.man.Agents); what != "" {
				return fmt.Errorf("modules %s and %s both claim %s", o.man.ID, m.man.ID, what)
			}
		}
	}
	return nil
}

// declareAgents records every compiled-in module's agent ids, harness descriptors and credential env keys, on or
// off, so a spawn naming a switched-off one is refused by its id. One that collides with core's fails an enabled module.
func (h *Host) declareAgents() {
	for _, m := range h.order {
		keys := make([]string, 0, len(m.man.CredentialKinds))
		for _, k := range m.man.CredentialKinds {
			keys = append(keys, k.EnvKey)
		}
		agents.ReserveKeyEnv(m.man.ID, keys)
		if m.man.Agents.IsZero() {
			continue
		}
		err := h.svc.Agents.Declare(m.man.ID, m.man.Agents, func() agents.State {
			switch m.status() {
			case StatusDisabled:
				return agents.Disabled
			case StatusFailed:
				return agents.Failed
			}
			return agents.Serving
		})
		switch {
		case err == nil:
			agents.Describe(m.man.ID, m.man.Agents, m.man.Harnesses)
		case m.enabled && !m.isFailed():
			h.fail(m, "provision", err)
		default:
			h.cfg.Log.Warn("modules: a switched-off module's agent ids collide with core's", "module", m.man.ID, "error", err)
		}
	}
}

// checkLegacyKeys fails an enabled module whose legacy credential keys another module's harness reserves.
func (h *Host) checkLegacyKeys() {
	for _, m := range h.order {
		if !m.enabled || m.isFailed() {
			continue
		}
		for _, key := range m.man.LegacyCredentialKeys {
			if owner := reservingHarness(h.order, m, key); owner != "" {
				h.fail(m, "provision", fmt.Errorf("legacy credential key %q is reserved by harness %s", key, owner))
				break
			}
		}
	}
}

func reservingHarness(all []*module, self *module, key string) string {
	for _, o := range all {
		if o == self {
			continue
		}
		for _, hd := range o.man.Harnesses {
			if slices.Contains(hd.ReservedEnv, key) ||
				slices.ContainsFunc(hd.ReservedEnvPrefixes, func(p string) bool { return strings.HasPrefix(key, p) }) {
				return hd.ID
			}
		}
	}
	return ""
}
