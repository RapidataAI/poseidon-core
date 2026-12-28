package agentapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/hostutil"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

var exposeNamePattern = regexp.MustCompile(`^[a-z]([-a-z0-9]{0,14}[a-z0-9])?$`)

// ExposeHandler lets an agent publish a port of its own pod on
// https://{name}.{vessel}.{baseDomain}, or as raw TCP on {vessel}.{tcpDomain}:{port}, or withdraw one, by patching its own
// spec.exposedPorts; the operator reconciles the Service port and the HTTP route.
type ExposeHandler struct {
	Router     *vessel.Router
	BaseDomain string
	// Scheme is the vessel hosts' scheme (hostutil.SessionScheme); empty is https.
	Scheme string
	// TCPDomain is the operator's SESSION_TCP_DOMAIN; empty refuses protocol tcp.
	TCPDomain string
}

// ExposeRequest names the subdomain label and the pod port behind it. SSO
// defaults to on; APIs called cross-origin need it off, and raw TCP cannot have it.
type ExposeRequest struct {
	Name string `json:"name"`
	Port int32  `json:"port"`
	SSO  *bool  `json:"sso,omitempty"`
	// Protocol is http (default) or tcp.
	Protocol string `json:"protocol,omitempty"`
}

// ExposeResponse echoes the exposure and the URL it serves on. Removed is set on DELETE.
type ExposeResponse struct {
	Name    string `json:"name"`
	Port    int32  `json:"port,omitempty"`
	SSO     bool   `json:"sso"`
	URL     string `json:"url,omitempty"`
	Removed bool   `json:"removed,omitempty"`
}

var (
	errExposeFull    = fmt.Errorf("at most %d exposures per vessel", vesselspec.MaxExposedPorts)
	errExposeMissing = errors.New("no such exposure")
)

// HandleExpose implements POST /agent/expose (add or re-point) and
// DELETE /agent/expose?name=… (withdraw) for the calling vessel only.
func (h *ExposeHandler) HandleExpose(w http.ResponseWriter, r *http.Request) {
	v := VesselFromContext(r.Context())
	if v == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}

	var (
		resp   ExposeResponse
		mutate func(ports []poseidonv1alpha1.ExposedPort) ([]poseidonv1alpha1.ExposedPort, error)
	)
	switch r.Method {
	case http.MethodPost:
		var req ExposeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON body", http.StatusBadRequest)
			return
		}
		if msg := h.validate(req); msg != "" {
			http.Error(w, msg, http.StatusBadRequest)
			return
		}
		want := poseidonv1alpha1.ExposedPort{Name: req.Name, Port: req.Port, SSO: req.SSO, Protocol: req.Protocol}
		if want.TCP() {
			want.SSO = new(bool)
		}
		resp = ExposeResponse{Name: req.Name, Port: req.Port, SSO: want.SSOEnabled(), URL: h.url(v.Name, want)}
		mutate = func(ports []poseidonv1alpha1.ExposedPort) ([]poseidonv1alpha1.ExposedPort, error) {
			if i := slices.IndexFunc(ports, func(p poseidonv1alpha1.ExposedPort) bool { return p.Name == req.Name }); i >= 0 {
				ports[i] = want
				return ports, nil
			}
			if len(ports) >= vesselspec.MaxExposedPorts {
				return nil, errExposeFull
			}
			return append(ports, want), nil
		}
	case http.MethodDelete:
		name := strings.TrimSpace(r.URL.Query().Get("name"))
		if name == "" || slices.Contains(poseidonv1alpha1.ReservedExposureNames(), name) {
			http.Error(w, fmt.Sprintf("name %q cannot be withdrawn", name), http.StatusBadRequest)
			return
		}
		resp = ExposeResponse{Name: name, Removed: true}
		mutate = func(ports []poseidonv1alpha1.ExposedPort) ([]poseidonv1alpha1.ExposedPort, error) {
			i := slices.IndexFunc(ports, func(p poseidonv1alpha1.ExposedPort) bool { return p.Name == name })
			if i < 0 {
				return nil, errExposeMissing
			}
			return slices.Delete(ports, i, i+1), nil
		}
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// A JSON merge patch replaces the whole list, so two concurrent calls must not both win.
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur poseidonv1alpha1.Vessel
		if err := h.Router.K8s.Get(r.Context(), client.ObjectKeyFromObject(v), &cur); err != nil {
			return err
		}
		patched := cur.DeepCopy()
		ports, err := mutate(slices.Clone(cur.Spec.ExposedPorts))
		if err != nil {
			return err
		}
		patched.Spec.ExposedPorts = ports
		return h.Router.K8s.Patch(r.Context(), patched, client.MergeFromWithOptions(&cur, client.MergeFromWithOptimisticLock{}),
			// Strict: an older CRD would drop protocol in silence and publish the port over HTTP without SSO.
			client.FieldValidation(metav1.FieldValidationStrict))
	})
	switch {
	case errors.Is(err, errExposeFull):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case errors.Is(err, errExposeMissing):
		http.Error(w, fmt.Sprintf("%s: %q", err, resp.Name), http.StatusNotFound)
		return
	case apierrors.IsInvalid(err):
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case err != nil:
		slog.WarnContext(r.Context(), "expose: patch vessel failed", "vessel", v.Name, "err", err)
		http.Error(w, "failed to apply exposure", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (h *ExposeHandler) validate(req ExposeRequest) string {
	if !exposeNamePattern.MatchString(req.Name) {
		return "name must be a DNS label of 1-16 lowercase letters, digits or hyphens, starting with a letter"
	}
	if err := poseidonv1alpha1.ValidateUserExposure(req.Name, req.Port); err != nil {
		return err.Error()
	}
	switch req.Protocol {
	case "", poseidonv1alpha1.ProtocolHTTP:
	case poseidonv1alpha1.ProtocolTCP:
		if h.TCPDomain == "" {
			return "this deployment has no TCP exposures (vessel.tcp)"
		}
		if req.SSO != nil && *req.SSO {
			return "a TCP exposure cannot have sso: nothing checks who connects"
		}
	default:
		return fmt.Sprintf("protocol %q is neither http nor tcp", req.Protocol)
	}
	return ""
}

func (h *ExposeHandler) url(vesselName string, p poseidonv1alpha1.ExposedPort) string {
	if p.TCP() {
		return hostutil.TCPURL(vesselName, h.TCPDomain, p.Port)
	}
	if h.BaseDomain == "" {
		return ""
	}
	scheme := h.Scheme
	if scheme == "" {
		scheme = hostutil.SchemeHTTPS
	}
	return fmt.Sprintf("%s://%s.%s.%s", scheme, p.Name, vesselName, h.BaseDomain)
}
