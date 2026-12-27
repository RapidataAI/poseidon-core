// Package admit is the admission webhook that refuses a PoseidonRole or PoseidonRoleBinding the
// gateway's catalog would not honour, before the API server stores it.
package admit

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
)

// Path is where the API server sends AdmissionReviews.
const Path = "/authz/admit"

const maxReviewBytes = 1 << 20

// Handler validates roles and bindings against Catalog. RoleValid answers whether a binding's role exists
// in namespace and is itself valid, read from the API server so a role applied a moment earlier counts.
type Handler struct {
	Catalog   *authz.Catalog
	RoleValid func(ctx context.Context, namespace, name string) (bool, error)
}

// ServeHTTP answers one AdmissionReview v1.
func (h Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var review admissionv1.AdmissionReview
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxReviewBytes)).Decode(&review); err != nil || review.Request == nil {
		http.Error(w, "want an AdmissionReview with a request", http.StatusBadRequest)
		return
	}
	resp := h.Review(r.Context(), review.Request)
	resp.UID = review.Request.UID
	review.Response, review.Request = resp, nil
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(review)
}

// Review decides one admission request: allowed, or denied with the first problem's code and field.
func (h Handler) Review(ctx context.Context, req *admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse {
	if req.Operation == admissionv1.Delete {
		return &admissionv1.AdmissionResponse{Allowed: true}
	}
	problems, err := h.problems(ctx, req)
	if err != nil {
		slog.WarnContext(ctx, "authz admission failed; refusing", "kind", req.Kind.Kind, "name", req.Name, "err", err)
		return deny(http.StatusInternalServerError, metav1.StatusReasonInternalError, err.Error())
	}
	if len(problems) == 0 {
		return &admissionv1.AdmissionResponse{Allowed: true}
	}
	msgs := make([]string, 0, len(problems))
	for _, p := range problems {
		msgs = append(msgs, p.String())
	}
	return deny(http.StatusUnprocessableEntity, metav1.StatusReasonInvalid, strings.Join(msgs, "; "))
}

func (h Handler) problems(ctx context.Context, req *admissionv1.AdmissionRequest) ([]authz.Problem, error) {
	switch req.Kind.Kind {
	case "PoseidonRole":
		var role v1alpha1.PoseidonRole
		if err := json.Unmarshal(req.Object.Raw, &role); err != nil {
			return nil, fmt.Errorf("decode role: %w", err)
		}
		return h.Catalog.ValidateRole(&role), nil
	case "PoseidonRoleBinding":
		var b v1alpha1.PoseidonRoleBinding
		if err := json.Unmarshal(req.Object.Raw, &b); err != nil {
			return nil, fmt.Errorf("decode binding: %w", err)
		}
		var lookupErr error
		problems := h.Catalog.ValidateBinding(&b, func(name string) bool {
			if h.RoleValid == nil {
				return false
			}
			ok, err := h.RoleValid(ctx, req.Namespace, name)
			lookupErr = err
			return ok
		})
		return problems, lookupErr
	}
	return nil, fmt.Errorf("kind %s is not one this webhook validates", req.Kind.Kind)
}

func deny(code int32, reason metav1.StatusReason, msg string) *admissionv1.AdmissionResponse {
	return &admissionv1.AdmissionResponse{Allowed: false,
		Result: &metav1.Status{Status: metav1.StatusFailure, Code: code, Reason: reason, Message: msg}}
}
