// Package vesselhooks runs the OnCreate hooks modules register, as each vessel is built on
// any create path, and their OnStop hooks as vessels stop.
package vesselhooks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/usercreds"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

const (
	createHookTimeout = 2 * time.Second
	stopHookTimeout   = 3 * time.Second
)

// Hooks are registered at boot and sealed before the gateway serves; a nil *Hooks runs none.
type Hooks struct {
	Log *slog.Logger
	// Creds resolves the keys hooks ask for; nil mounts none.
	Creds agents.KeyStore
	// Metrics records OnCreate and OnStop hook outcomes when set; nil-safe.
	Metrics *obs.GatewayMetrics

	mu     sync.RWMutex
	sealed bool
	list   []hook
	stops  []stopHook
}

type stopHook struct {
	owner string
	fn    func(ctx context.Context, vessel string)
}

type hook struct {
	owner string
	fn    func(*moduleapi.VesselCreate)
}

// ErrSealed is a registration after boot.
var ErrSealed = errors.New("vesselhooks: registered after the gateway sealed its vessel hooks")

// OnCreate registers fn for owner, a module id.
func (h *Hooks) OnCreate(owner string, fn func(*moduleapi.VesselCreate)) error {
	if fn == nil {
		return fmt.Errorf("vesselhooks: %s registered a nil hook", owner)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sealed {
		return ErrSealed
	}
	h.list = append(h.list, hook{owner: owner, fn: fn})
	return nil
}

// OnStop registers fn for owner, to run as a vessel is seen asleep, failed or deleted.
func (h *Hooks) OnStop(owner string, fn func(ctx context.Context, vessel string)) error {
	if fn == nil {
		return fmt.Errorf("vesselhooks: %s registered a nil stop hook", owner)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sealed {
		return ErrSealed
	}
	h.stops = append(h.stops, stopHook{owner: owner, fn: fn})
	return nil
}

// Withdraw drops owner's hooks: a module that failed after registering them.
func (h *Hooks) Withdraw(owner string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.list = slices.DeleteFunc(h.list, func(k hook) bool { return k.owner == owner })
	h.stops = slices.DeleteFunc(h.stops, func(k stopHook) bool { return k.owner == owner })
}

// Stopped runs every stop hook for vessel with its own per-hook deadline; a panic or hung hook
// costs only that hook and cannot starve later hooks or stall the informer. Nil-safe.
func (h *Hooks) Stopped(ctx context.Context, vessel string) {
	if h == nil {
		return
	}
	h.mu.RLock()
	stops := slices.Clone(h.stops)
	h.mu.RUnlock()
	for _, k := range stops {
		h.stop(ctx, k, vessel)
	}
}

func (h *Hooks) stop(ctx context.Context, k stopHook, vessel string) {
	start := time.Now()
	hookCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopHookTimeout)
	defer cancel()
	done := make(chan string, 1)
	go func() {
		outcome := obs.HookOK
		defer func() {
			if r := recover(); r != nil {
				h.logger().Error("vessel stop hook panicked", "owner", k.owner, "vessel", vessel,
					"panic", r, "stack", string(debug.Stack()))
				outcome = obs.HookError
			}
			done <- outcome
		}()
		k.fn(hookCtx, vessel)
	}()
	select {
	case outcome := <-done:
		if outcome == obs.HookOK && hookCtx.Err() == context.DeadlineExceeded {
			h.logger().Warn("vessel stop hook timed out", "owner", k.owner, "vessel", vessel)
			outcome = obs.HookTimeout
		}
		h.Metrics.RecordModuleHook(ctx, k.owner, "vessel-stop", outcome, time.Since(start))
	case <-hookCtx.Done():
		h.logger().Warn("vessel stop hook timed out; abandoning", "owner", k.owner, "vessel", vessel)
		h.Metrics.RecordModuleHook(ctx, k.owner, "vessel-stop", obs.HookTimeout, time.Since(start))
	}
}

func (h *Hooks) logger() *slog.Logger {
	if h.Log == nil {
		return slog.Default()
	}
	return h.Log
}

// Seal refuses every later registration.
func (h *Hooks) Seal() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sealed = true
}

// New builds the Vessel CR as vesselspec.New does, once every hook had its say.
func (h *Hooks) New(ctx context.Context, d vesselspec.Defaults, o vesselspec.Options) *poseidonv1alpha1.Vessel {
	if o.Profile != "" {
		return vesselspec.New(d, o)
	}
	c := h.created(o, d.RunnerEnabled)
	d.RunnerEnabled = c.Runner
	o.CredentialRefs = h.mountKeys(ctx, c.Keys, d, o)
	return vesselspec.New(d, o)
}

func (h *Hooks) created(o vesselspec.Options, runner bool) moduleapi.VesselCreate {
	out := moduleapi.VesselCreate{Name: o.Name, OwnerID: o.OwnerID, Runner: runner}
	if h == nil {
		return out
	}
	h.mu.RLock()
	list := slices.Clone(h.list)
	h.mu.RUnlock()
	for _, k := range list {
		c := moduleapi.VesselCreate{Name: o.Name, OwnerID: o.OwnerID, Runner: out.Runner}
		h.run(k, &c)
		out.Runner = out.Runner || c.Runner
		out.Keys = append(out.Keys, c.Keys...)
	}
	return out
}

// mountKeys merges each key kind the owner or the deployment has into the vessel's refs, unless
// its env var is already mounted. A key the store cannot read is logged and skipped.
func (h *Hooks) mountKeys(ctx context.Context, kinds []string, d vesselspec.Defaults, o vesselspec.Options,
) []poseidonv1alpha1.CredentialRef {
	if h == nil || h.Creds == nil || len(kinds) == 0 {
		return o.CredentialRefs
	}
	refs := o.CredentialRefs
	if refs == nil {
		refs = d.CredentialRefs
	}
	refs = slices.Clone(refs)
	for _, kind := range kinds {
		ref, ok, err := h.Creds.AgentKeyRef(ctx, kind, o.OwnerID)
		if err != nil {
			h.logger().WarnContext(ctx, "vessel built without a key a hook asked for", "vessel", o.Name,
				"kind", kind, "error", err)
			continue
		}
		if ok && !mountsEnv(refs, ref) {
			refs = usercreds.MergeCredentialRef(refs, ref)
		}
	}
	return refs
}

// Remount resolves every key the hooks ask for again, billed to payer, in place of whatever mounted
// it: a credential switch strips the per-user Secret such a key may share with a module's mounts.
// payer is a users.id.
func (h *Hooks) Remount(ctx context.Context, v *poseidonv1alpha1.Vessel, payer string,
	refs []poseidonv1alpha1.CredentialRef,
) []poseidonv1alpha1.CredentialRef {
	if h == nil || h.Creds == nil || v.Spec.Profile != "" {
		return refs
	}
	c := h.created(vesselspec.Options{Name: v.Name, OwnerID: v.Spec.OwnerID, OwnerEmail: v.Spec.OwnerEmail}, v.Spec.RunnerEnabled)
	for _, kind := range c.Keys {
		ref, ok, err := h.Creds.AgentKeyRef(ctx, kind, payer)
		if err != nil {
			h.logger().WarnContext(ctx, "credential switch kept a key it could not resolve", "vessel", v.Name,
				"kind", kind, "error", err)
			continue
		}
		if ok {
			refs = usercreds.MergeCredentialRef(withoutEnvs(refs, ref), ref)
		}
	}
	return refs
}

// withoutEnvs drops ref's env vars from a copy of refs, and any entry left mounting nothing.
func withoutEnvs(refs []poseidonv1alpha1.CredentialRef, ref poseidonv1alpha1.CredentialRef,
) []poseidonv1alpha1.CredentialRef {
	envs := slices.Collect(maps.Values(ref.EnvMapping))
	out := make([]poseidonv1alpha1.CredentialRef, 0, len(refs))
	for _, r := range refs {
		if !mountsEnv([]poseidonv1alpha1.CredentialRef{r}, ref) {
			out = append(out, r)
			continue
		}
		r.EnvMapping = maps.Clone(r.EnvMapping)
		maps.DeleteFunc(r.EnvMapping, func(_, env string) bool { return slices.Contains(envs, env) })
		if len(r.EnvMapping) > 0 {
			out = append(out, r)
		}
	}
	return out
}

func mountsEnv(refs []poseidonv1alpha1.CredentialRef, ref poseidonv1alpha1.CredentialRef) bool {
	for _, env := range ref.EnvMapping {
		for _, r := range refs {
			for _, have := range r.EnvMapping {
				if have == env {
					return true
				}
			}
		}
	}
	return false
}

func (h *Hooks) run(k hook, c *moduleapi.VesselCreate) {
	start := time.Now()
	copyC := *c
	done := make(chan string, 1)
	go func() {
		outcome := obs.HookOK
		defer func() {
			if r := recover(); r != nil {
				h.logger().Error("vessel hook panicked; the vessel is built without it", "owner", k.owner,
					"vessel", copyC.Name, "panic", r, "stack", string(debug.Stack()))
				copyC.Runner, copyC.Keys = false, nil
				outcome = obs.HookError
			}
			done <- outcome
		}()
		k.fn(&copyC)
	}()
	select {
	case outcome := <-done:
		*c = copyC
		h.Metrics.RecordModuleHook(context.Background(), k.owner, "vessel-create", outcome, time.Since(start))
	case <-time.After(createHookTimeout):
		h.logger().Warn("vessel create hook timed out; the vessel is built without it", "owner", k.owner, "vessel", c.Name)
		c.Runner, c.Keys = false, nil
		h.Metrics.RecordModuleHook(context.Background(), k.owner, "vessel-create", obs.HookTimeout, time.Since(start))
	}
}
