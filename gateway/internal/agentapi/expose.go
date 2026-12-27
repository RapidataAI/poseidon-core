package agentapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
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
// https://{name}.{vessel}.{baseDomain}, or as raw TCP on a port of the TCP pool, or withdraw one, by patching
// its own spec.exposedPorts; the operator reconciles the Service port and the HTTP route.
type ExposeHandler struct {
	Router     *vessel.Router
	BaseDomain string
	// Scheme is the vessel hosts' scheme (hostutil.SessionScheme); empty is https.
	Scheme string
	// TCP is where raw TCP exposures are served; the zero value refuses them.
	TCP TCPPool
	// Lock runs fn while no other replica holds key: a vessel's exposures change one call at a time.
	Lock func(ctx context.Context, key string, fn func(context.Context) error) error
}

// Exposure protocols; an empty one is HTTP.
const (
	protocolHTTP = "http"
	protocolTCP  = "tcp"
)

// ExposeRequest names the subdomain label and the pod port behind it. SSO
// defaults to on; APIs called cross-origin need it off, and raw TCP cannot have it.
type ExposeRequest struct {
	Name     string `json:"name"`
	Port     int32  `json:"port"`
	SSO      *bool  `json:"sso,omitempty"`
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
	errTCPOff        = errors.New("that name is a TCP exposure and TCP is off here (ingress.envoy.tcp): use another name")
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
		resp ExposeResponse
		want *poseidonv1alpha1.ExposedPort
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
		want = &poseidonv1alpha1.ExposedPort{Name: req.Name, Port: req.Port, SSO: req.SSO}
		if req.Protocol == protocolTCP {
			want.SSO = new(bool)
		}
		resp = ExposeResponse{Name: req.Name, Port: req.Port, SSO: want.SSOEnabled()}
		if !h.apply(w, r, v, req.Name, want, req.Protocol == protocolTCP) {
			return
		}
		resp.URL = h.url(v.Name, *want)
	case http.MethodDelete:
		name := strings.TrimSpace(r.URL.Query().Get("name"))
		if name == "" || slices.Contains(poseidonv1alpha1.ReservedExposureNames(), name) {
			http.Error(w, fmt.Sprintf("name %q cannot be withdrawn", name), http.StatusBadRequest)
			return
		}
		resp = ExposeResponse{Name: name, Removed: true}
		if !h.apply(w, r, v, name, nil, false) {
			return
		}
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// apply makes want v's exposure called name, nil withdrawing it, and answers the request itself when it fails.
func (h *ExposeHandler) apply(w http.ResponseWriter, r *http.Request, v *poseidonv1alpha1.Vessel, name string,
	want *poseidonv1alpha1.ExposedPort, tcp bool) bool {
	// Detached: a caller that hangs up must not leave a port reserved for an exposure that never landed.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
	defer cancel()
	change := func(ctx context.Context) error { return h.patch(ctx, v, name, want) }
	if h.TCP.Host != "" {
		change = func(ctx context.Context) error {
			return h.Lock(ctx, "expose:"+v.Namespace+"/"+v.Name, func(ctx context.Context) error {
				return h.changeWithTCP(ctx, v, name, want, tcp)
			})
		}
	}
	err := change(ctx)
	switch {
	case err == nil:
		return true
	case errors.Is(err, errExposeFull), errors.Is(err, errTCPFull):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, errExposeMissing):
		http.Error(w, fmt.Sprintf("%s: %q", err, name), http.StatusNotFound)
	case apierrors.IsInvalid(err):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, errTCPOff):
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
	case meta.IsNoMatchError(err):
		http.Error(w, "TCP exposures need the Gateway API TCPRoute kind, which this cluster does not serve", http.StatusServiceUnavailable)
	default:
		slog.WarnContext(ctx, "expose: apply failed", "vessel", v.Name, "exposure", name, "err", err)
		http.Error(w, "failed to apply exposure; send the call again", http.StatusInternalServerError)
	}
	return false
}

// changeWithTCP reports a settle failure over any other: a route still open must not hide behind a 404 or 409.
func (h *ExposeHandler) changeWithTCP(ctx context.Context, v *poseidonv1alpha1.Vessel, name string,
	want *poseidonv1alpha1.ExposedPort, tcp bool) error {
	ports := tcpPorts{k8s: h.Router.K8s, pool: h.TCP}
	var err error
	if tcp {
		want.TCPPort, err = ports.reserve(ctx, v, name, want.Port)
		if errors.Is(err, errTCPFull) {
			// The port a failed withdrawal left behind may be the one that is missing.
			if err := ports.settle(ctx, v); err != nil {
				return err
			}
			want.TCPPort, err = ports.reserve(ctx, v, name, want.Port)
		}
	}
	if err == nil {
		err = h.patch(ctx, v, name, want)
	}
	return cmp.Or(ports.settle(ctx, v), err)
}

func (h *ExposeHandler) patch(ctx context.Context, v *poseidonv1alpha1.Vessel, name string, want *poseidonv1alpha1.ExposedPort) error {
	// A JSON merge patch replaces the whole list, and the operator moves module exposures in it on wake.
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur poseidonv1alpha1.Vessel
		if err := h.Router.K8s.Get(ctx, client.ObjectKeyFromObject(v), &cur); err != nil {
			return err
		}
		patched := cur.DeepCopy()
		ports := patched.Spec.ExposedPorts
		i := slices.IndexFunc(ports, func(p poseidonv1alpha1.ExposedPort) bool { return p.Name == name })
		switch {
		case i >= 0 && ports[i].TCP() && h.TCP.Host == "":
			// This replica cannot close the route, and the port may lead to something that is about to be behind SSO.
			return errTCPOff
		case want == nil && i < 0:
			return errExposeMissing
		case want == nil:
			ports = slices.Delete(ports, i, i+1)
		case i >= 0:
			ports[i] = *want
		case len(ports) >= vesselspec.MaxExposedPorts:
			return errExposeFull
		default:
			ports = append(ports, *want)
		}
		patched.Spec.ExposedPorts = ports
		// Strict: an older CRD would drop tcpPort in silence and publish the port over HTTP without SSO.
		return h.Router.K8s.Patch(ctx, patched, client.MergeFromWithOptions(&cur, client.MergeFromWithOptimisticLock{}),
			client.FieldValidation(metav1.FieldValidationStrict))
	})
}

func (h *ExposeHandler) validate(req ExposeRequest) string {
	if !exposeNamePattern.MatchString(req.Name) {
		return "name must be a DNS label of 1-16 lowercase letters, digits or hyphens, starting with a letter"
	}
	if err := poseidonv1alpha1.ValidateUserExposure(req.Name, req.Port); err != nil {
		return err.Error()
	}
	switch req.Protocol {
	case "", protocolHTTP:
	case protocolTCP:
		if h.TCP.Host == "" {
			return "this deployment has no TCP exposures (ingress.envoy.tcp)"
		}
		if req.SSO != nil && *req.SSO {
			return "a TCP exposure cannot have sso: anyone who reaches the address can connect"
		}
	default:
		return fmt.Sprintf("protocol %q is neither http nor tcp", req.Protocol)
	}
	return ""
}

func (h *ExposeHandler) url(vesselName string, p poseidonv1alpha1.ExposedPort) string {
	if p.TCP() {
		return hostutil.TCPURL(h.TCP.Host, p.TCPPort)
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
