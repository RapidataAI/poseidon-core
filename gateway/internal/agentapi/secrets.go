package agentapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/secrets"
	"github.com/RapidataAI/poseidon-core/pkg/accessaudit"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// SecretsHandler serves the vessel's env (GET /agent/secrets) and lets the agent write a secret
// for the vessel owner (PUT|DELETE /agent/secrets/{org|user}/{name}).
type SecretsHandler struct {
	Store *secrets.Store
	Chats chatAuthorResolver
	// VCS returns active host-keyed workload token sources registered by VCS modules; nil mints none.
	VCS func() []moduleapi.WorkloadTokenSource
}

type secretWrite struct {
	Value      string `json:"value"`
	SessionKey string `json:"sessionKey"`
}

func (h *SecretsHandler) vcsSources() []moduleapi.WorkloadTokenSource {
	if h.VCS == nil {
		return nil
	}
	return h.VCS()
}

// Handle resolves GET and PUT/DELETE for the vessel owner; a chat someone else opened on the vessel may not write.
func (h *SecretsHandler) Handle(w http.ResponseWriter, r *http.Request) {
	v := VesselFromContext(r.Context())
	if v == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	ctx := r.Context()
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/agent/secrets"), "/")
	if rest == "" && r.Method == http.MethodGet && len(h.vcsSources()) > 0 {
		h.serveEnv(w, r, v)
		return
	}
	if !h.Store.Enabled() {
		http.Error(w, "secrets are not configured", http.StatusServiceUnavailable)
		return
	}
	if rest == "" {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h.serveEnv(w, r, v)
		return
	}
	if r.Method != http.MethodPut && r.Method != http.MethodDelete {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req secretWrite
	if r.Body != nil {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, secrets.MaxValueBytes+4<<10)).Decode(&req); err != nil &&
			r.Method == http.MethodPut {
			http.Error(w, "want JSON {value, sessionKey}", http.StatusBadRequest)
			return
		}
	}
	if req.SessionKey == "" {
		req.SessionKey = r.URL.Query().Get("sessionKey")
	}
	key, ok := callerSessionKey(r, req.SessionKey)
	if !ok {
		http.Error(w, "sessionKey and "+SessionHeader+" name different sessions", http.StatusBadRequest)
		return
	}
	who := v.Spec.OwnerID
	layer, name, err := secrets.SplitPath(rest, who)
	if err == nil && layer.Run {
		http.Error(w, "run-secret overrides must be changed in Dashboard Settings", http.StatusForbidden)
		return
	}
	if err == nil {
		var status int
		var why string
		if who, status, why = sessionOwner(ctx, h.Chats, v, key); status != 0 {
			http.Error(w, why, status)
			return
		}
		err = h.Store.Authorize(ctx, who, layer)
	}
	var hint string
	if err == nil {
		if r.Method == http.MethodPut {
			hint, err = h.Store.Set(ctx, layer, name, req.Value, who)
		} else {
			err = h.Store.Delete(ctx, layer, name)
		}
	}
	if err != nil {
		status, public := secrets.HTTPStatus(err)
		if !public {
			slog.ErrorContext(ctx, "agent secrets: write failed", "vessel", v.Name, "err", err)
			http.Error(w, "failed to write the secret", status)
			return
		}
		http.Error(w, err.Error(), status)
		return
	}
	inEnv := false
	if !layer.Run {
		env, _ := h.Store.Resolve(ctx, v.Spec.OwnerID)
		got, present := env[name]
		inEnv = (r.Method == http.MethodPut && present && got == req.Value) || (r.Method == http.MethodDelete && !present)
	}
	slog.InfoContext(ctx, "agent secrets: updated", "vessel", v.Name, "actingAs", who, "method", r.Method,
		"layer", layer.String(), "target", layer.Target(), "name", name)
	writeJSON(w, http.StatusOK, map[string]any{"hint": hint, "layer": layer.String(), "target": layer.Target(),
		"actingAs": who, "inEnv": inEnv})
}

func (h *SecretsHandler) serveEnv(w http.ResponseWriter, r *http.Request, v *poseidonv1alpha1.Vessel) {
	if vesselspec.ReassignBlocked(v) {
		http.Error(w, "session awaits new owner's credentials", http.StatusForbidden)
		return
	}
	ctx, name, owner := r.Context(), v.Name, v.Spec.OwnerID
	env := map[string]string{}
	if h.Store.Enabled() {
		resolveOwner := owner
		if !SharedPolicyFromContext(ctx).Allowed(sharedpolicy.CapPersonalSecrets) {
			resolveOwner = ""
		}
		var err error
		if env, err = h.Store.Resolve(ctx, resolveOwner); err != nil {
			slog.ErrorContext(ctx, "agent secrets: resolve failed", "vessel", name, "err", err)
			http.Error(w, "failed to resolve secrets", http.StatusInternalServerError)
			return
		}
	}
	names, profiled := ProfileSecrets(v)
	if profiled {
		maps.DeleteFunc(env, func(k, _ string) bool { return !slices.Contains(names, k) })
	}
	out := map[string]any{"env": env}
	delivered := slices.Sorted(maps.Keys(env))
	sources := h.vcsSources()
	if len(sources) > 0 && (!profiled || slices.Contains(names, "vcs") || slices.Contains(names, "GITHUB_TOKEN")) {
		vcs := h.mintVCS(ctx, sources, name, owner, r.URL.Query().Get("fresh") == "1")
		for _, e := range vcs {
			if e.Error == "" {
				delivered = append(delivered, "vcs:"+cmp.Or(normalizeVCSHost(e.Provider, e.Host), e.Provider))
			}
		}
		out["vcs"] = vcs
	}
	accessaudit.Emit(ctx, "secrets delivered", accessaudit.EventSecretsDelivered, slog.String(accessaudit.KeyVessel, name),
		slog.String(accessaudit.KeyOwner, owner), slog.String(accessaudit.KeySecretNames, strings.Join(delivered, ",")))
	writeJSON(w, http.StatusOK, out)
}

// vcsMintBudget stays under poseidon-init's 10s client timeout so a slow VCS host never costs other secrets.
const vcsMintBudget = 7 * time.Second

func (h *SecretsHandler) mintVCS(ctx context.Context, sources []moduleapi.WorkloadTokenSource, name, owner string, fresh bool) []moduleapi.VCSWorkloadEnv {
	out := make([]moduleapi.VCSWorkloadEnv, len(sources))
	budgetCtx, cancel := context.WithTimeout(ctx, vcsMintBudget)
	defer cancel()

	var wg sync.WaitGroup
	for i, src := range sources {
		wg.Add(1)
		go func(idx int, s moduleapi.WorkloadTokenSource) {
			defer wg.Done()
			out[idx] = mintOneVCS(ctx, budgetCtx, s, name, owner, fresh)
		}(i, src)
	}
	wg.Wait()
	seen := make(map[string]bool, len(out))
	dedup := out[:0]
	for _, entry := range out {
		if host := normalizeVCSHost(entry.Provider, entry.Host); host != "" {
			if seen[host] {
				slog.WarnContext(ctx, "agent secrets: dropping duplicate VCS host entry", "vessel", name, "host", host, "provider", entry.Provider)
				continue
			}
			seen[host] = true
		}
		dedup = append(dedup, entry)
	}
	return dedup
}

func normalizeVCSHost(provider, host string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	h = strings.TrimPrefix(h, "https://")
	h = strings.TrimPrefix(h, "http://")
	h = strings.TrimRight(h, "/")
	if h == "" && strings.EqualFold(strings.TrimSpace(provider), "github") {
		return "github.com"
	}
	return h
}

func mintOneVCS(reqCtx, budgetCtx context.Context, src moduleapi.WorkloadTokenSource, name, owner string, fresh bool) moduleapi.VCSWorkloadEnv {
	type minted struct {
		env moduleapi.VCSWorkloadEnv
		err error
	}
	info := src.Info()
	// Run past the caller's budget so a slow grant refresh still rotates and caches.
	done := make(chan minted, 1)
	go func() {
		bctx, cancel := context.WithTimeout(context.WithoutCancel(reqCtx), time.Minute)
		defer cancel()
		env, err := src.WorkloadEnv(bctx, name, owner, fresh)
		done <- minted{env, err}
	}()
	var env moduleapi.VCSWorkloadEnv
	var err error
	select {
	case m := <-done:
		env, err = m.env, m.err
	case <-budgetCtx.Done():
		err = context.DeadlineExceeded
	}
	if err != nil {
		if env.Provider == "" {
			env.Provider = info.ID
		}
		if env.Host == "" {
			env.Host = info.Host
		}
		slog.WarnContext(reqCtx, "agent secrets: VCS token mint failed", "vessel", name, "owner", owner, "provider", env.Provider, "err", err)
		if errors.Is(err, context.DeadlineExceeded) {
			if env.Error == "" {
				env.Error = "VCS provider answered too slowly to mint a token; git retries on its next command"
			}
			return env
		}
		if env.Error == "" {
			env.Error = err.Error()
		}
		return env
	}
	return env
}
