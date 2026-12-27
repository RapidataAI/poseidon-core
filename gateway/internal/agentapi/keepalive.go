package agentapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// KeepAliveHandler refreshes a vessel's idle timer on demand via POST /agent/keepalive.
type KeepAliveHandler struct {
	Router *vessel.Router
}

// KeepAliveRequest is the optional JSON body; extra targets are strictly scoped to the caller's owner.
type KeepAliveRequest struct {
	Vessels              []string `json:"vessels,omitempty"`
	IncludeOwnerSiblings bool     `json:"include_owner_siblings,omitempty"`
}

type KeepAliveResponse struct {
	Refreshed []string `json:"refreshed"`
}

// HandleKeepAlive refreshes the authenticated vessel and any same-owner targets requested in the body.
func (h *KeepAliveHandler) HandleKeepAlive(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	v := VesselFromContext(r.Context())
	if v == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}

	var req KeepAliveRequest
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req)

	ctx := r.Context()
	ownerID := v.Spec.OwnerID

	seen := map[string]bool{v.Name: true}
	named := map[string]bool{}
	var siblings []string
	if (req.IncludeOwnerSiblings || len(req.Vessels) > 0) && h.mayRefreshSiblings(ctx, v) {
		siblings = make([]string, 0, len(req.Vessels))
		addSibling := func(name string, explicit bool) {
			if name != "" && !seen[name] {
				seen[name] = true
				siblings = append(siblings, name)
				if explicit {
					named[name] = true
				}
			}
		}
		for _, name := range req.Vessels {
			addSibling(name, true)
		}

		if req.IncludeOwnerSiblings {
			var list poseidonv1alpha1.VesselList
			if err := h.Router.K8s.List(ctx, &list, client.InNamespace(h.Router.Namespace)); err != nil {
				slog.WarnContext(ctx, "keepalive: sibling list failed", "caller", v.Name, "err", err)
			} else {
				for i := range list.Items {
					sib := &list.Items[i]
					if sib.Status.Phase == poseidonv1alpha1.VesselPhaseRunning &&
						!vesselspec.ReassignBlocked(sib) &&
						vessel.SameOwner(ownerID, sib.Spec.OwnerID) {
						addSibling(sib.Name, false)
					}
				}
			}
		}
	}

	refreshed := []string{}
	if ownerID != "" {
		if h.Router.TouchActivityForOwner(ctx, v.Name, ownerID) {
			refreshed = append(refreshed, v.Name)
		}
	} else if h.Router.TouchActivityChecked(ctx, v.Name) {
		refreshed = append(refreshed, v.Name)
	}
	for _, name := range siblings {
		if h.Router.TouchActivityForOwner(ctx, name, ownerID) {
			refreshed = append(refreshed, name)
		} else if named[name] {
			slog.WarnContext(ctx, "keepalive: named target refused or unavailable", "caller", v.Name, "target", name)
		}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(KeepAliveResponse{Refreshed: refreshed})
}

// mayRefreshSiblings reports whether v may enumerate or refresh other vessels of its owner:
// profiled vessels and shared vessels without other-sessions may only refresh themselves.
func (h *KeepAliveHandler) mayRefreshSiblings(ctx context.Context, v *poseidonv1alpha1.Vessel) bool {
	return v.Spec.Profile == "" && v.Spec.OwnerID != "" &&
		SharedPolicyFromContext(ctx).Allowed(sharedpolicy.CapOtherSessions)
}
