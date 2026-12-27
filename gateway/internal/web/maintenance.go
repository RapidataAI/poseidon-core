package web

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"

	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
	"github.com/RapidataAI/poseidon-core/gateway/internal/maintenance"
)

type maintenanceView struct {
	maintenance.State
	Notice string `json:"notice"`
	// Admin is whether the caller keeps using Poseidon while it is on.
	Admin bool `json:"admin"`
}

func viewOf(st maintenance.State, admin bool) maintenanceView {
	return maintenanceView{State: st, Notice: st.Notice(), Admin: admin}
}

type maintenancePut struct {
	On      bool       `json:"on"`
	Message string     `json:"message"`
	EndsAt  *time.Time `json:"endsAt"`
}

// HandleMaintenance routes /api/maintenance: GET is the switch for anyone signed in, PUT flips
// it (core.manage-maintenance). Turning it on interrupts every turn a non-admin's running vessel has going.
func (h *Handler) HandleMaintenance(w http.ResponseWriter, r *http.Request) {
	ctx, userID := r.Context(), callerID(r)
	admin := false
	if userID != "" {
		admin = h.policy().Can(ctx, userID, moduleapi.PermManageMaintenance)
	}
	by := ""
	if u := auth.UserFromContext(ctx); u != nil {
		by = u.Email
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, viewOf(h.maintenance.State(ctx), admin))
	case http.MethodPut:
		if !admin {
			writeJSONError(w, http.StatusForbidden, "forbidden", "only people who manage maintenance can switch it")
			return
		}
		var req maintenancePut
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
			return
		}
		prev, next, err := h.maintenance.Set(ctx, req.On, req.Message, req.EndsAt, by)
		if err != nil {
			slog.ErrorContext(ctx, "maintenance: switching failed", "err", err)
			writeJSONError(w, http.StatusInternalServerError, "internal", "failed to switch maintenance")
			return
		}
		slog.InfoContext(ctx, "maintenance: switched", "by", userID, "on", next.On, "message", next.Message, "endsAt", next.EndsAt)
		if next.On && !prev.On && h.stop != nil {
			go func(ctx context.Context) {
				ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
				defer cancel()
				h.maintenance.StopOthers(ctx, h.k8s, h.namespace, h.stop)
			}(context.WithoutCancel(ctx))
		}
		writeJSON(w, viewOf(next, true))
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// MaintenanceGate answers 503 with the maintenance notice to everyone but admins while it is
// on; /api/maintenance itself stays open so the dashboard can say why.
func (h *Handler) MaintenanceGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(authz.WithRoleMemo(r.Context()))
		if r.URL.Path == "/api/maintenance" {
			next.ServeHTTP(w, r)
			return
		}
		err := h.maintenance.Check(r.Context(), callerID(r))
		if refused, ok := errors.AsType[*maintenance.Refused](err); ok {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				writeJSONError(w, http.StatusServiceUnavailable, "maintenance", refused.Notice)
			} else {
				http.Error(w, refused.Notice, http.StatusServiceUnavailable)
			}
			return
		}
		next.ServeHTTP(w, r)
	})
}
