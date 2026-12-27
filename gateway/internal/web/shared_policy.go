package web

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

const (
	maxSharedPolicyBody = 32 << 10
	notOwnerMsg         = "only the session's owner can view or change its shared-access policy"
)

type sharedPolicyStore interface {
	UserSharedPolicy(ctx context.Context, userID string) (map[string]bool, error)
	SetUserSharedPolicy(ctx context.Context, userID string, overrides map[string]bool) error
	SetVesselSharedPolicy(ctx context.Context, vessel, ownerID string, overrides map[string]bool) (bool, error)
	VesselSharedPolicyState(ctx context.Context, vessel, ownerID string) (chatstore.SharedPolicyState, error)
	VesselOwnerID(ctx context.Context, vessel string) (string, bool, error)
}

type sharedPolicyMCPServer struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type sharedPolicyResponse struct {
	// Capabilities are core's own settings in display order; modules' are ModuleCapabilities.
	Capabilities       []sharedpolicy.Capability `json:"capabilities"`
	Ceiling            map[string]bool           `json:"ceiling"`
	Defaults           map[string]bool           `json:"defaults"`
	UserOverrides      map[string]bool           `json:"userOverrides,omitempty"`
	Overrides          map[string]bool           `json:"overrides"`
	Effective          map[string]bool           `json:"effective"`
	MCPServers         []sharedPolicyMCPServer   `json:"mcpServers"`
	ModuleCapabilities []sharedpolicy.Capability `json:"moduleCapabilities"`
	Shared             *bool                     `json:"shared,omitempty"`
}

// HandleUserSharedPolicy serves GET and PATCH /api/user/shared-policy for the signed-in owner.
func (h *Handler) HandleUserSharedPolicy(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.profileCaller(w, r)
	if !ok || !h.requireSharedStore(w) {
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodPatch {
		w.Header().Set("Allow", "GET, PATCH")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var patch map[string]*bool
	if r.Method == http.MethodPatch {
		if patch, ok = decodeSharedPolicyPatch(w, r); !ok {
			return
		}
	}
	ctx := r.Context()
	cur, err := h.sharedStore.UserSharedPolicy(ctx, userID)
	if err != nil {
		h.failSharedPolicy(w, ctx, "read user overrides", "", err)
		return
	}
	if r.Method == http.MethodPatch {
		next, ok := h.applySharedPatch(w, cur, patch)
		if !ok {
			return
		}
		if err := h.sharedStore.SetUserSharedPolicy(ctx, userID, next); err != nil {
			h.failSharedPolicy(w, ctx, "save user overrides", "", err)
			return
		}
		cur = next
	}
	h.writeSharedPolicyResponse(w, ctx, userID, "", cur, nil, nil)
}

// handleSessionSharedPolicy serves GET and PATCH /api/sessions/{id}/shared-policy.
// Enforces a fresh live owner check (never cached access.Checker, never admin bypass).
func (h *sessionsHandler) handleSessionSharedPolicy(w http.ResponseWriter, r *http.Request, vessel string) {
	userID := callerID(r)
	if userID == "" {
		writeJSONError(w, http.StatusUnauthorized, "unauthenticated", "sign in to view shared-access settings")
		return
	}
	if !h.requireSharedStore(w) {
		return
	}
	ctx := r.Context()
	if !h.verifyLiveVesselOwner(w, ctx, vessel, userID) {
		return
	}
	var patch map[string]*bool
	if r.Method == http.MethodPatch {
		var ok bool
		if patch, ok = decodeSharedPolicyPatch(w, r); !ok {
			return
		}
	}
	st, err := h.sharedStore.VesselSharedPolicyState(ctx, vessel, userID)
	if err != nil {
		h.failSharedPolicy(w, ctx, "read session state", vessel, err)
		return
	}
	if st.VesselOwnerMismatch {
		writeJSONError(w, http.StatusForbidden, "not_owner", notOwnerMsg)
		return
	}
	userOv, err := sharedpolicy.DecodeStoredOverrides(st.UserPolicy)
	if err != nil {
		h.failSharedPolicy(w, ctx, "decode user overrides", vessel, err)
		return
	}
	vesselOv, err := sharedpolicy.DecodeStoredOverrides(st.VesselPolicy)
	if err != nil {
		h.failSharedPolicy(w, ctx, "decode vessel overrides", vessel, err)
		return
	}
	if r.Method == http.MethodPatch {
		next, ok := h.applySharedPatch(w, vesselOv, patch)
		if !ok {
			return
		}
		updated, err := h.sharedStore.SetVesselSharedPolicy(ctx, vessel, userID, next)
		if err != nil {
			h.failSharedPolicy(w, ctx, "save vessel overrides", vessel, err)
			return
		}
		if !updated {
			writeJSONError(w, http.StatusForbidden, "not_owner", notOwnerMsg)
			return
		}
		vesselOv = next
	}
	shared := st.Shared
	h.writeSharedPolicyResponse(w, ctx, userID, vessel, userOv, vesselOv, &shared)
}

// verifyLiveVesselOwner writes 403, 404 or 503 and returns false unless userID owns the live vessel.
func (d *deps) verifyLiveVesselOwner(w http.ResponseWriter, ctx context.Context, vessel, userID string) bool {
	owner, found, err := d.liveVesselOwner(ctx, vessel)
	switch {
	case err != nil:
		slog.ErrorContext(ctx, "shared policy: live vessel owner lookup failed", "vessel", vessel, "err", err)
		writeJSONError(w, http.StatusServiceUnavailable, "unavailable", "failed to verify session owner")
		return false
	case !found:
		writeJSONError(w, http.StatusNotFound, "not_found", "session not found")
		return false
	case owner == "" || owner != userID:
		writeJSONError(w, http.StatusForbidden, "not_owner", notOwnerMsg)
		return false
	}
	return true
}

// liveVesselOwner is the CR's owner, else vessels.owner_id only once the CR is NotFound. It relies
// on vesselcache keeping Get direct (never the informer list cache).
func (d *deps) liveVesselOwner(ctx context.Context, vessel string) (ownerID string, found bool, err error) {
	ownerID, _, found, err = d.resolveVesselOwner(ctx, vessel)
	return ownerID, found, err
}

// resolveVesselOwner is liveVesselOwner that also says whether the owner came from the CR.
func (d *deps) resolveVesselOwner(ctx context.Context, vessel string) (ownerID string, fromCR, found bool, err error) {
	if d.k8s != nil {
		var v poseidonv1alpha1.Vessel
		err := d.k8s.Get(ctx, client.ObjectKey{Namespace: d.namespace, Name: vessel}, &v)
		if err == nil {
			return v.Spec.OwnerID, true, true, nil
		}
		if !kerrors.IsNotFound(err) {
			return "", false, false, err
		}
	}
	ownerID, found, err = d.sharedStore.VesselOwnerID(ctx, vessel)
	return ownerID, false, found, err
}

func (d *deps) writeSharedPolicyResponse(
	w http.ResponseWriter, ctx context.Context, ownerID, vessel string,
	userOv, vesselOv map[string]bool, shared *bool,
) {
	servers := d.oauthMCPServers(ctx, ownerID, vessel)
	mcpIDs := make([]string, len(servers))
	for i, s := range servers {
		mcpIDs[i] = s.ID
	}
	caps := []sharedpolicy.Capability{}
	if d.sharedModuleCaps != nil {
		caps = d.sharedModuleCaps()
	}
	capKeys := make([]string, len(caps))
	for i, c := range caps {
		capKeys[i] = c.Key
	}
	resp := sharedPolicyResponse{
		Capabilities:       coreCapabilities(d.sharedPolicy.Catalog()),
		Ceiling:            d.sharedPolicy.CeilingMap(mcpIDs, capKeys),
		Defaults:           d.sharedPolicy.DefaultsMap(mcpIDs, capKeys),
		Effective:          d.sharedPolicy.EffectiveMap(userOv, vesselOv, mcpIDs, capKeys),
		MCPServers:         servers,
		ModuleCapabilities: caps,
		Shared:             shared,
		Overrides:          nonNilBoolMap(userOv),
	}
	if vessel != "" {
		resp.UserOverrides = nonNilBoolMap(userOv)
		resp.Overrides = nonNilBoolMap(vesselOv)
	}
	writeJSON(w, resp)
}

// coreCapabilities are the catalog's settings no module declares.
func coreCapabilities(catalog []sharedpolicy.Capability) []sharedpolicy.Capability {
	return slices.DeleteFunc(catalog, func(c sharedpolicy.Capability) bool { return c.Module != "" })
}

func (d *deps) oauthMCPServers(ctx context.Context, ownerID, vessel string) []sharedPolicyMCPServer {
	if d.mcp == nil {
		return []sharedPolicyMCPServer{}
	}
	var raw map[string]mcpspec.Server
	var err error
	if vessel != "" {
		var ok bool
		raw, ok, err = d.mcp.ForVessel(ctx, vessel)
		if err == nil && !ok {
			raw, err = d.mcp.ForUser(ctx, ownerID)
		}
	} else {
		raw, err = d.mcp.ForUser(ctx, ownerID)
	}
	if err != nil {
		slog.WarnContext(ctx, "shared policy: list MCP servers failed", "vessel", vessel, "err", err)
		return []sharedPolicyMCPServer{}
	}
	out := make([]sharedPolicyMCPServer, 0, len(raw))
	for _, s := range raw {
		if s.Auth == mcpspec.AuthOAuth && sharedpolicy.ValidKey(sharedpolicy.MCPPrefix+s.ID, false) {
			out = append(out, sharedPolicyMCPServer{ID: s.ID, Title: cmp.Or(s.Title, s.ID)})
		}
	}
	slices.SortFunc(out, func(a, b sharedPolicyMCPServer) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

func (d *deps) requireSharedStore(w http.ResponseWriter) bool {
	if d.sharedStore == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "unavailable", "shared-policy storage is unavailable")
		return false
	}
	return true
}

func (d *deps) failSharedPolicy(w http.ResponseWriter, ctx context.Context, op, vessel string, err error) {
	slog.ErrorContext(ctx, "shared policy: "+op+" failed", "vessel", vessel, "err", err)
	writeJSONError(w, http.StatusInternalServerError, "internal", "failed to process shared-access policy")
}

func (d *deps) applySharedPatch(
	w http.ResponseWriter, cur map[string]bool, patch map[string]*bool,
) (map[string]bool, bool) {
	next, err := d.sharedPolicy.ApplyPatch(cur, patch)
	if err == nil {
		return next, true
	}
	code := "bad_request"
	switch {
	case errors.Is(err, sharedpolicy.ErrInvalidKey):
		code = "invalid_key"
	case errors.Is(err, sharedpolicy.ErrAboveCeiling):
		code = "above_ceiling"
	}
	writeJSONError(w, http.StatusBadRequest, code, err.Error())
	return nil, false
}

func decodeSharedPolicyPatch(w http.ResponseWriter, r *http.Request) (map[string]*bool, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxSharedPolicyBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var req struct {
		Overrides map[string]*bool `json:"overrides"`
	}
	if err := dec.Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return nil, false
	}
	if dec.More() || len(req.Overrides) == 0 {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "overrides must be a non-empty JSON object")
		return nil, false
	}
	return req.Overrides, true
}

func nonNilBoolMap(m map[string]bool) map[string]bool {
	if m == nil {
		return map[string]bool{}
	}
	return m
}
