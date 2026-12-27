package vessel

import (
	"context"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// ChildPins are the agent fields a subtask may pin; an empty one inherits its parent's.
type ChildPins struct {
	Model    string
	Provider poseidonv1alpha1.VesselProvider
	Harness  poseidonv1alpha1.VesselHarness
	Effort   poseidonv1alpha1.VesselEffort
}

// childModel is the model a child spawned under parent should run on: the
// subtask's own pin when the proposal (or the approving human) chose one, else
// the parent's effective model. Inheritance is the default because a conductor
// that was deliberately put on a cheaper or a stronger model means that choice
// for the work it delegates too — without it every child fell back to the agent
// image's built-in default, so a parent on a small model silently spawned a tree of big ones.
//
// The parent's *effective* model, not Spec.Model: the dashboard picker records a
// mid-chat switch on the chat's status entry only, so the spec goes stale as soon
// as someone changes models mid-chat. Resolved against the vessel's own chat: a
// conductor owns its pod.
func childModel(parent *poseidonv1alpha1.Vessel, sub ChildPins) string {
	if sub.Model != "" {
		return sub.Model
	}
	return parent.ChatModel(parent.Spec.Chat)
}

// ChildEffort is how hard a child thinks per turn: the subtask's own pin, else
// the parent's effective effort (Spec.Effort goes stale on a mid-chat switch).
func ChildEffort(parent *poseidonv1alpha1.Vessel, sub ChildPins) poseidonv1alpha1.VesselEffort {
	if sub.Effort != "" {
		return sub.Effort
	}
	return parent.ChatEffort(parent.Spec.Chat)
}

// ChildProvider is the model backend a child runs on: the subtask's own pin when
// the approving human moved this child to another backend; failing that the
// backend the pinned model's family belongs to (agents.ModelProvider); failing
// that the parent's. Deriving from the model matters because the two are one
// choice and only one of them has to be sent: a model from a provider's
// family means that provider, and inheriting the parent's backend there is a
// session that cannot start.
func ChildProvider(parent *poseidonv1alpha1.Vessel, sub ChildPins) poseidonv1alpha1.VesselProvider {
	if sub.Provider != "" {
		return sub.Provider
	}
	if sub.Model != "" {
		return poseidonv1alpha1.VesselProvider(agents.ModelProvider(sub.Model))
	}
	return parent.Spec.Provider
}

// ChildHarness is the agent binary a child runs in its pane: the subtask's own
// pin when the approving human chose one, else the parent's — except that a
// backend the parent's harness cannot pair with runs the harness that does.
func ChildHarness(parent *poseidonv1alpha1.Vessel, sub ChildPins) poseidonv1alpha1.VesselHarness {
	if sub.Harness != "" {
		return sub.Harness
	}
	if p := ChildProvider(parent, sub); p != "" && !moduleapi.IsNativeProvider(string(p)) &&
		!pairs(parent.Spec.Harness, p) {
		if h := agents.ProviderHarness(string(p)); h != "" {
			return poseidonv1alpha1.VesselHarness(h)
		}
	}
	return parent.Spec.Harness
}

// ChildAgent is the settled triple one child boots on. The three fields are one
// choice, so they are resolved together and never separately.
type ChildAgent struct {
	Harness  poseidonv1alpha1.VesselHarness
	Provider poseidonv1alpha1.VesselProvider
	Model    string
}

// ResolveChildAgent settles the harness, backend and model one approved subtask
// spawns on, and refuses a triple no pod could boot. Every field inherits the
// parent's independently, which is what makes an untouched approval spawn the
// tree the conductor is already running.
//
// Two rules make a partial pin complete. A named harness pulls its own backend
// along (a harness that reaches one backend only implies it), so picking an
// agent alone is a valid instruction. And a child that lands on a different
// agent or backend than its parent does NOT inherit the parent's model — an id
// belongs to exactly one backend, so carrying one backend's model onto another
// is the one inheritance that produces a session that cannot start. It takes the
// target's default instead.
func ResolveChildAgent(parent *poseidonv1alpha1.Vessel, sub ChildPins) (ChildAgent, error) {
	harness := ChildHarness(parent, sub)
	// providerNamed is false when nothing about this child named a backend — only
	// then may agents.ResolveProvider replace the inherited one with the harness's
	// own, which is what turns a bare "run it on harness X" into a complete
	// instruction instead of a refused pair.
	providerNamed := sub.Provider != "" || sub.Model != ""
	resolved, err := agents.ResolveProvider(string(harness), string(ChildProvider(parent, sub)), providerNamed)
	if err != nil {
		return ChildAgent{}, err
	}
	provider := poseidonv1alpha1.VesselProvider(resolved)

	model := sub.Model
	if model == "" {
		if sameAgent(parent, harness, provider) {
			model = childModel(parent, sub)
		} else {
			model = agents.DefaultModel(string(harness))
		}
	}

	// Unlike a spawn, an empty model is checked: an inherited "" fails a harness that needs a model id.
	if err := agents.ValidateModel(string(harness), string(provider), model); err != nil {
		return ChildAgent{}, err
	}
	return ChildAgent{Harness: harness, Provider: provider, Model: model}, nil
}

// sameAgent reports whether a child on this harness/backend runs its parent's agent, so it inherits
// the model id. An empty provider means the native one, so the two compare as one.
func sameAgent(parent *poseidonv1alpha1.Vessel, harness poseidonv1alpha1.VesselHarness, provider poseidonv1alpha1.VesselProvider) bool {
	if harness != parent.Spec.Harness {
		return false
	}
	return defaultedProvider(provider) == defaultedProvider(parent.Spec.Provider)
}

// defaultedProvider spells out the empty and the "native" alias backend, which mean the native one
// everywhere downstream but do not compare equal to it.
func defaultedProvider(p poseidonv1alpha1.VesselProvider) poseidonv1alpha1.VesselProvider {
	if p == "" || moduleapi.IsNativeProvider(string(p)) {
		return poseidonv1alpha1.VesselProvider(moduleapi.NativeProvider)
	}
	return p
}

// pairs reports whether harness runs on provider.
func pairs(harness poseidonv1alpha1.VesselHarness, provider poseidonv1alpha1.VesselProvider) bool {
	_, err := agents.ResolveProvider(string(harness), string(provider), true)
	return err == nil
}

// VesselByName returns the named vessel, or nil (no error) if it no longer
// exists. Exported for handlers that need to resolve a vessel by name — e.g.
// the message endpoint confirming a child's parent is still around before
// forwarding an update up to it.
func (r *Router) VesselByName(ctx context.Context, name string) (*poseidonv1alpha1.Vessel, error) {
	return r.vesselByName(ctx, name)
}

// vesselByName is a small helper used by callers that already hold a Router.
func (r *Router) vesselByName(ctx context.Context, name string) (*poseidonv1alpha1.Vessel, error) {
	var v poseidonv1alpha1.Vessel
	if err := r.K8s.Get(ctx, client.ObjectKey{Namespace: r.Namespace, Name: name}, &v); err != nil {
		if kerrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return &v, nil
}
