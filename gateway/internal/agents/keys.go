package agents

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"runtime/debug"
	"slices"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/usercreds"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// KeyStore resolves a stored key of kind: the owner's own, else the deployment's shared one; ok
// is false when neither exists. *usercreds.Store implements it.
type KeyStore interface {
	AgentKeyRef(ctx context.Context, kind, userID string) (poseidonv1alpha1.CredentialRef, bool, error)
}

// LookupError is a key the store could not read, as opposed to one nobody has. Label names it.
type LookupError struct {
	Label string
	Err   error
}

func (e *LookupError) Error() string { return "check the " + e.Label + " key: " + e.Err.Error() }

func (e *LookupError) Unwrap() error { return e.Err }

// Mount merges each key the owner or the deployment has into refs, one entry per Secret. missing
// is the first key neither has, as its refusal; err is a key the store could not read.
func Mount(ctx context.Context, store KeyStore, keys []moduleapi.AgentKey, ownerID string,
	refs []poseidonv1alpha1.CredentialRef,
) (out []poseidonv1alpha1.CredentialRef, missing *moduleapi.SpawnError, err error) {
	out = slices.Clone(refs)
	for _, k := range keys {
		ref, ok, lerr := store.AgentKeyRef(ctx, k.Kind, ownerID)
		if lerr != nil {
			return refs, nil, &LookupError{Label: k.Label, Err: lerr}
		}
		if !ok {
			if missing == nil {
				missing = missingRefusal(k)
			}
			continue
		}
		out = usercreds.MergeCredentialRef(out, ref)
	}
	return out, missing, nil
}

func missingRefusal(k moduleapi.AgentKey) *moduleapi.SpawnError {
	if k.Missing != nil {
		return k.Missing
	}
	label := k.Label
	if label == "" {
		label = k.Kind
	}
	return &moduleapi.SpawnError{Status: http.StatusPreconditionRequired, Code: "needs_" + k.Kind + "_key",
		Message: "This vessel needs a " + label + " key. Add one in Settings, or ask an admin to install the shared one."}
}

// OwnerSecrets names a person's credential Secret (*usercreds.Store).
type OwnerSecrets interface {
	// OwnerSecret is userID's credential Secret; ok is false when they have none.
	OwnerSecret(ctx context.Context, userID string) (name string, ok bool, err error)
}

// Pick is the credential entry a person chose for one module, and what the vessel mounts now.
type Pick struct {
	// Module is the module TokenID belongs to; "" is the module serving the vessel's harness.
	Module, TokenID string
	// Mounted is the vessel's env var to data key mapping from the owner's Secret; nil on a spawn.
	Mounted map[string]string
}

// MountOwner merges into refs what each serving module's mounts hook takes from the owner's credential
// Secret for a vessel on sel; pick's entry goes only to its module's hook. refuse is the first refusal of
// a module sel names, or a pick no serving module can take; err is a read that failed.
func (r *Registry) MountOwner(ctx context.Context, store OwnerSecrets, sel moduleapi.AgentSelection,
	via moduleapi.SpawnVia, ownerID string, pick Pick, refs []poseidonv1alpha1.CredentialRef,
) (out []poseidonv1alpha1.CredentialRef, refuse *moduleapi.SpawnError, err error) {
	r = r.orNew()
	sel = normalizeSelection(sel)
	target := pick.Module
	type asked struct {
		owner string
		own   bool
		hook  mountHook
	}
	r.mu.RLock()
	var hooks []asked
	for _, o := range r.owners {
		if target == "" && pick.TokenID != "" && o.serving() && slices.Contains(o.ids.Harnesses, sel.Harness) {
			target = o.name
		}
	}
	for _, o := range r.owners {
		if o.serving() {
			for _, m := range o.mounts {
				hooks = append(hooks, asked{o.name, ownerMatches(o.ids, sel), m})
			}
		}
	}
	r.mu.RUnlock()
	if pick.TokenID != "" && !slices.ContainsFunc(hooks, func(h asked) bool { return h.owner == target }) {
		return refs, &moduleapi.SpawnError{Status: http.StatusBadRequest, Code: "unknown_login_module",
			Message: fmt.Sprintf("no module here switches logins for %q", cmp.Or(target, sel.Harness))}, nil
	}
	out = slices.Clone(refs)
	secret := ""
	for _, h := range hooks {
		keys := map[string][]byte{}
		if store != nil && ownerID != "" {
			if keys, err = h.hook.read(ctx, ownerID); err != nil {
				return refs, nil, &LookupError{Label: h.owner, Err: err}
			}
		}
		req := moduleapi.AgentMountRequest{Sel: sel, Via: via, OwnerID: ownerID, Own: h.own, Mounted: pick.Mounted}
		if h.owner == target {
			req.Choice = pick.TokenID
		}
		env, no := r.askMounts(ctx, h.owner, h.hook.fn, req, keys)
		if no != nil {
			if (h.own || req.Choice != "") && refuse == nil {
				refuse = no
			}
			continue
		}
		if len(env) == 0 {
			continue
		}
		if secret == "" {
			name, ok, err := store.OwnerSecret(ctx, ownerID)
			if err != nil {
				return refs, nil, &LookupError{Label: h.owner, Err: err}
			}
			if !ok {
				return refs, nil, &LookupError{Label: h.owner, Err: fmt.Errorf("no credential secret for user %s", ownerID)}
			}
			secret = name
		}
		out = usercreds.MergeCredentialRef(out, poseidonv1alpha1.CredentialRef{SecretRef: secret, EnvMapping: env})
	}
	if refuse != nil {
		return refs, refuse, nil
	}
	return out, nil, nil
}

// askMounts runs one mounts hook; a panic, or a key it names that the owner lacks, mounts nothing.
func (r *Registry) askMounts(ctx context.Context, owner string, fn moduleapi.AgentMounts, req moduleapi.AgentMountRequest,
	keys map[string][]byte,
) (env map[string]string, refuse *moduleapi.SpawnError) {
	defer func() {
		if p := recover(); p != nil {
			r.logger().Error("agents: mounts hook panicked; the vessel mounts nothing for it", "owner", owner,
				"panic", p, "stack", string(debug.Stack()))
			env, refuse = nil, nil
		}
	}()
	env, refuse = fn(ctx, req, keys)
	for k := range env {
		if len(keys[k]) == 0 {
			r.logger().Error("agents: mounts hook named a key the owner lacks; the vessel mounts nothing for it",
				"owner", owner, "key", k)
			return nil, refuse
		}
	}
	return env, refuse
}

// Report hands rep to the serving modules that run harness and returns the first usage limit one named;
// a hook that panics is logged.
func (r *Registry) Report(ctx context.Context, harness string, rep moduleapi.AgentReport) *moduleapi.UsageLimit {
	r = r.orNew()
	r.mu.RLock()
	var hooks []ownedReport
	for _, o := range r.owners {
		if o.serving() && slices.Contains(o.ids.Harnesses, harness) {
			for _, fn := range o.reports {
				hooks = append(hooks, ownedReport{o.name, fn})
			}
		}
	}
	r.mu.RUnlock()
	var out *moduleapi.UsageLimit
	for _, h := range hooks {
		if l := r.tell(ctx, h, rep); out == nil {
			out = l
		}
	}
	return out
}

type ownedReport struct {
	owner string
	fn    moduleapi.AgentReports
}

func (r *Registry) tell(ctx context.Context, h ownedReport, rep moduleapi.AgentReport) (out *moduleapi.UsageLimit) {
	defer func() {
		if p := recover(); p != nil {
			r.logger().Error("agents: reports hook panicked", "owner", h.owner, "panic", p, "stack", string(debug.Stack()))
			out = nil
		}
	}()
	return h.fn(ctx, rep)
}

// Store is core's per-user credential store as mounting reads it (*usercreds.Store).
type Store interface {
	KeyStore
	OwnerSecrets
}

// MountAll is MountOwner, then Mount of the keys sel bills against; a nil store mounts no key.
func (r *Registry) MountAll(ctx context.Context, store Store, sel moduleapi.AgentSelection, via moduleapi.SpawnVia,
	ownerID string, pick Pick, refs []poseidonv1alpha1.CredentialRef,
) ([]poseidonv1alpha1.CredentialRef, *moduleapi.SpawnError, error) {
	var owners OwnerSecrets
	if store != nil {
		owners = store
	}
	out, refuse, err := r.MountOwner(ctx, owners, sel, via, ownerID, pick, refs)
	if err != nil || refuse != nil || store == nil {
		return out, refuse, err
	}
	return Mount(ctx, store, r.Keys(sel, via), ownerID, out)
}
