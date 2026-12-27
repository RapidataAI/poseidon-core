package vessel

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"strings"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/usercreds"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/ids"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// IntentSpec is a vessel's spawn request (vessels.spawn_spec) that the vesselbridge
// reconciler applies. A plain DTO, no k8s types, so a stored request outlives CRD changes.
type IntentSpec struct {
	// Model and Provider pair up: Provider picks the backend ("" → the harness's own, or one a
	// module declares) and Model is an id from that backend's vocabulary.
	Model    string `json:"model,omitempty"`
	Provider string `json:"provider,omitempty"`
	// Harness is the agent binary in the pane, paired with Provider by the surface that writes the intent
	// (agents.ResolveProvider).
	Harness   string `json:"harness,omitempty"`
	AgentMode string `json:"agentMode,omitempty"` // "" → build
	// Effort is the harness's reasoning dial ("" → the model's own default).
	// Validated by the surface that writes the intent, like Harness.
	Effort string `json:"effort,omitempty"`
	// Machine is the machine profile ("" → standard), validated by the surface that writes the intent.
	Machine    string `json:"machine,omitempty"`
	Prompt     string `json:"prompt,omitempty"`
	OwnerID    string `json:"ownerID,omitempty"`
	OwnerName  string `json:"ownerName,omitempty"`
	OwnerEmail string `json:"ownerEmail,omitempty"`
	// Repos to pre-clone ("owner/name" or full URL in URL).
	Repos []IntentRepo `json:"repos,omitempty"`
	// CredentialRefs are the mounts the spawning surface resolved: the owner's credentials their agent's
	// module picked and the keys it bills against, merged over the gateway's shared default refs.
	CredentialRefs []IntentCredentialRef `json:"credentialRefs,omitempty"`
	// Profile is the narrowed vessel a module asked for (moduleapi.Profile); it mounts no shared refs.
	Profile string `json:"profile,omitempty"`
	// Snapshot carries a parent vessel's pinned pack snapshot for child spawns.
	Snapshot *poseidonv1alpha1.Snapshot `json:"snapshot,omitempty"`
	// KeepWarm is the created vessel's spec.keepWarm.
	KeepWarm bool              `json:"keepWarm,omitempty"`
	Labels   map[string]string `json:"labels,omitempty"`
	// Annotations are added over the dashboard chat-space default (a resumed vessel's chat sessions).
	Annotations map[string]string `json:"annotations,omitempty"`
}

// IntentRepo is one repo to pre-clone.
type IntentRepo struct {
	URL    string `json:"url"`
	Branch string `json:"branch,omitempty"`
}

// IntentCredentialRef is one fully-resolved credential mount. It mirrors
// poseidonv1alpha1.CredentialRef's JSON shape rather than embedding the type,
// the same way IntentRepo mirrors RepoRef — the outbox row stays a plain DTO.
type IntentCredentialRef struct {
	SecretRef  string            `json:"secretRef"`
	EnvMapping map[string]string `json:"envMapping,omitempty"`
}

// ApplySpawn creates vesselName's CR from its spawn request; an existing CR is a no-op.
func (r *Router) ApplySpawn(ctx context.Context, vesselName string, spec IntentSpec) error {
	return r.applyCreateIntent(ctx, vesselName, spec)
}

// applyCreateIntent creates the Vessel CR for a create intent, idempotent on
// name: if the vessel already exists it is treated as applied (a no-op). The
// vessel runs under the credential Secrets named in the intent — the key to
// identity-scoped reassignment: a child created under the new
// assignee's creds physically cannot push where they can't.
func (r *Router) applyCreateIntent(ctx context.Context, name string, spec IntentSpec) error {
	var existing poseidonv1alpha1.Vessel
	if err := r.K8s.Get(ctx, client.ObjectKey{Namespace: r.Namespace, Name: name}, &existing); err == nil {
		return r.openRegisteredChats(ctx, name, spec.Annotations) // already created — idempotent
	} else if !kerrors.IsNotFound(err) {
		return fmt.Errorf("apply create %s: get: %w", name, err)
	}

	agentMode := poseidonv1alpha1.VesselAgentMode(spec.AgentMode)
	if agentMode == "" {
		agentMode = poseidonv1alpha1.VesselAgentModeBuild
	}

	labels := map[string]string{"poseidon.codes/source": "intent"}
	maps.Copy(labels, spec.Labels)

	repos := make([]poseidonv1alpha1.RepoRef, 0, len(spec.Repos))
	for _, rr := range spec.Repos {
		repos = append(repos, poseidonv1alpha1.RepoRef{URL: rr.URL, Branch: rr.Branch})
	}

	// Resolved refs are merged over the shared bundle, never in place of it: the bundle carries
	// GITHUB_TOKEN and the DB creds a vessel needs, and one Secret may carry several mounts.
	credRefs, snapshot, model, effort, err := r.resolveCreateProfileAndSnapshot(ctx, name, spec)
	if err != nil {
		return err
	}
	for _, cr := range spec.CredentialRefs {
		if cr.SecretRef == "" {
			continue
		}
		credRefs = usercreds.MergeCredentialRef(credRefs, poseidonv1alpha1.CredentialRef{
			SecretRef:  cr.SecretRef,
			EnvMapping: cr.EnvMapping,
		})
	}
	sel := moduleapi.AgentSelection{Provider: spec.Provider, Harness: spec.Harness, Model: model}
	// A profile's model, or a module switched off since the intent was queued, is only known here.
	if se := r.Agents.Check(sel); se != nil {
		return fmt.Errorf("apply create %s: %w", name, se)
	}

	if _, err := r.CreateVessel(ctx, vesselspec.Options{
		Name:           name,
		AgentMode:      agentMode,
		Model:          model,
		Provider:       poseidonv1alpha1.VesselProvider(spec.Provider),
		Harness:        poseidonv1alpha1.VesselHarness(spec.Harness),
		Effort:         effort,
		Machine:        spec.Machine,
		Prompt:         spec.Prompt,
		OwnerID:        spec.OwnerID,
		OwnerName:      spec.OwnerName,
		OwnerEmail:     spec.OwnerEmail,
		Labels:         labels,
		Annotations:    spec.Annotations,
		Repos:          repos,
		CredentialRefs: credRefs,
		Snapshot:       snapshot,
		Profile:        spec.Profile,
	}, spec.KeepWarm); err != nil && !kerrors.IsAlreadyExists(err) {
		return fmt.Errorf("apply create %s: %w", name, err)
	}
	return r.openRegisteredChats(ctx, name, spec.Annotations)
}

// openRegisteredChats records the chats a resumed vessel's chat-session annotations name, which its
// new CR has no status for; a retry of the intent opens whatever an earlier try did not.
func (r *Router) openRegisteredChats(ctx context.Context, name string, ann map[string]string) error {
	for k := range ann {
		pane, ok := strings.CutPrefix(k, ChatSessionAnnotationPrefix)
		if !ok {
			continue
		}
		id, ok := chatsession.ChatIDOfKey(pane)
		if !ok && ids.IsChat(pane) {
			id, ok = pane, true
		}
		if !ok {
			slog.WarnContext(ctx, "apply create: a resumed chat's pane names no chat id", "vessel", name, "pane", pane)
			continue
		}
		if err := r.OpenChat(ctx, name, id, pane, ""); err != nil {
			return fmt.Errorf("apply create %s: open chat %s: %w", name, id, err)
		}
	}
	return nil
}

func (r *Router) resolveCreateProfileAndSnapshot(
	ctx context.Context, name string, spec IntentSpec,
) ([]poseidonv1alpha1.CredentialRef, *poseidonv1alpha1.Snapshot, string, poseidonv1alpha1.VesselEffort, error) {
	credRefs := append([]poseidonv1alpha1.CredentialRef{}, r.CredentialRefs...)
	model, effort := spec.Model, poseidonv1alpha1.VesselEffort(spec.Effort)
	if spec.Profile == "" {
		if spec.Snapshot != nil {
			return credRefs, spec.Snapshot.DeepCopy(), model, effort, nil
		}
		return credRefs, r.Packs.ResolveOrUnpinned(ctx, spec.OwnerID), model, effort, nil
	}
	credRefs = []poseidonv1alpha1.CredentialRef{}
	if r.Profile == nil {
		return nil, nil, "", "", fmt.Errorf("apply create %s: profile %q is unavailable", name, spec.Profile)
	}
	prof, ok := r.Profile(spec.Profile)
	if !ok {
		return nil, nil, "", "", fmt.Errorf("apply create %s: profile %q is not registered by any running module", name, spec.Profile)
	}
	var snapshot *poseidonv1alpha1.Snapshot
	if spec.Snapshot != nil && spec.Snapshot.Profile != nil && spec.Snapshot.Profile.Name == spec.Profile {
		snapshot = spec.Snapshot.DeepCopy()
	} else {
		var err error
		if snapshot, err = r.Packs.Profile(ctx, spec.OwnerID, prof); err != nil {
			return nil, nil, "", "", fmt.Errorf("apply create %s: %w", name, err)
		}
	}
	if p := snapshot.Profile; p.Model != "" {
		model = p.Model
	}
	if p := snapshot.Profile; p.Effort != "" {
		effort = poseidonv1alpha1.VesselEffort(p.Effort)
	}
	return credRefs, snapshot, model, effort, nil
}
