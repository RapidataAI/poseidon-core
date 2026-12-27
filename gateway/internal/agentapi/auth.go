// Package agentapi exposes per-Vessel bearer-authenticated HTTP endpoints for agent pods.
// Tokens live in Vessel.Status.AuthTokenSecret; a pod can only act for its own Vessel.
package agentapi

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// VesselHeader names the calling Vessel; the bearer token must match that Vessel's Secret.
const VesselHeader = "X-Poseidon-Vessel"

type (
	vesselContextKey      struct{}
	freshVesselContextKey struct{}
)

type sessionVesselRefresher func(ctx context.Context, v *poseidonv1alpha1.Vessel, sessionKey string) (*poseidonv1alpha1.Vessel, error)

// VesselFromContext returns the authenticated Vessel, or nil if unauthenticated.
func VesselFromContext(ctx context.Context) *poseidonv1alpha1.Vessel {
	v, _ := ctx.Value(vesselContextKey{}).(*poseidonv1alpha1.Vessel)
	return v
}

// WithVessel attaches v as the authenticated caller for handler tests.
func WithVessel(ctx context.Context, v *poseidonv1alpha1.Vessel) context.Context {
	return context.WithValue(ctx, vesselContextKey{}, v)
}

// resolveVesselForSession re-fetches v live when HotMiddleware served an informer copy
// missing sessionKey; returns an auth error on identity change/revocation or a lookup error.
func resolveVesselForSession(ctx context.Context, v *poseidonv1alpha1.Vessel, sessionKey string) (*poseidonv1alpha1.Vessel, error) {
	fn, _ := ctx.Value(freshVesselContextKey{}).(sessionVesselRefresher)
	if fn == nil {
		return v, nil
	}
	return fn(ctx, v, sessionKey)
}

func writeSessionResolveError(w http.ResponseWriter, err error) {
	if errors.Is(err, errUnknownVessel) || errors.Is(err, errReassignBlocked) || errors.Is(err, errAuthInvalidated) {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	http.Error(w, "vessel lookup failed", http.StatusServiceUnavailable)
}

// Authenticator validates Authorization: Bearer + X-Poseidon-Vessel against Vessel.Status.AuthTokenSecret.
type Authenticator struct {
	K8s       client.Client
	Namespace string
	// Keys backs HotMiddleware's informer+token cache; nil falls back to live GETs.
	Keys *PodKeys
	// Profile resolves a module's vessel profile; nil admits profiled vessels to lifecycle routes only.
	Profile func(name string) (moduleapi.Profile, bool)
	// Paused refuses a vessel by its owner while maintenance is on.
	Paused func(ctx context.Context, ownerID string) error
	// SharedPolicy resolves the calling vessel's shared-vessel policy once per non-hot request; nil fails closed (503).
	SharedPolicy func(ctx context.Context, vessel, ownerID string) (*sharedpolicy.Policy, error)
}

// Middleware authenticates every request against live Vessel + Secret GETs.
func (a *Authenticator) Middleware(next http.Handler) http.Handler {
	return a.wrap(a.authenticate, nil, false, next)
}

// HotMiddleware authenticates high-QPS telemetry/stream routes via the informer + PodKeys cache.
// Manual Secret deletion without Invalidate can keep a cached token valid up to podKeyTTL (60s).
func (a *Authenticator) HotMiddleware(next http.Handler) http.Handler {
	var refresh sessionVesselRefresher
	if a.Keys != nil {
		refresh = a.Keys.freshSessionVessel
	}
	return a.wrap(a.authenticateHot, refresh, true, next)
}

func (a *Authenticator) wrap(
	authFn func(*http.Request) (*poseidonv1alpha1.Vessel, error),
	refresh sessionVesselRefresher,
	hot bool,
	next http.Handler,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		vessel, err := authFn(r)
		if errors.Is(err, ErrProfileRefused) {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		ctx := a.withProfile(context.WithValue(r.Context(), vesselContextKey{}, vessel), vessel)
		var pol *sharedpolicy.Policy
		resolvePolicy := func() (*sharedpolicy.Policy, bool) {
			if pol != nil {
				return pol, true
			}
			if a.SharedPolicy == nil {
				slog.WarnContext(ctx, "shared policy resolver unwired", "vessel", vessel.Name)
				http.Error(w, "could not resolve shared-vessel policy; retry shortly", http.StatusServiceUnavailable)
				return nil, false
			}
			p, err := a.SharedPolicy(ctx, vessel.Name, vessel.Spec.OwnerID)
			if err != nil || !p.Resolved() {
				slog.WarnContext(ctx, "shared policy resolve failed", "vessel", vessel.Name, "err", err)
				http.Error(w, "could not resolve shared-vessel policy; retry shortly", http.StatusServiceUnavailable)
				return nil, false
			}
			pol = p
			return pol, true
		}
		if a.Paused != nil {
			if err := a.Paused(ctx, vessel.Spec.OwnerID); err != nil {
				moduleapi.WriteError(w, http.StatusServiceUnavailable, "maintenance", err.Error())
				return
			}
			// Admin vessels lose maintenance exemption when shared, including on hot routes.
			if maintErr := a.Paused(ctx, ""); maintErr != nil {
				p, ok := resolvePolicy()
				if !ok {
					return
				}
				if p.Shared() {
					moduleapi.WriteError(w, http.StatusServiceUnavailable, "maintenance", maintErr.Error())
					return
				}
			}
		}
		if !hot {
			p, ok := resolvePolicy()
			if !ok {
				return
			}
			if p.Shared() {
				if allowed, reason := checkSharedRoute(p, r.Method, r.URL.Path); !allowed {
					http.Error(w, reason, http.StatusForbidden)
					return
				}
			}
			ctx = WithSharedPolicy(ctx, p)
		}
		if refresh != nil {
			ctx = context.WithValue(ctx, freshVesselContextKey{}, refresh)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Authenticate validates r's bearer + vessel headers against live Vessel + Secret GETs.
func (a *Authenticator) Authenticate(r *http.Request) (*poseidonv1alpha1.Vessel, error) {
	return a.authenticate(r)
}

func extractBearerAndVessel(r *http.Request) (presented, vesselName string, err error) {
	auth := r.Header.Get("Authorization")
	const bearerPrefix = "Bearer "
	if !strings.HasPrefix(auth, bearerPrefix) {
		return "", "", errors.New("missing or malformed Authorization header")
	}
	presented = strings.TrimSpace(auth[len(bearerPrefix):])
	if presented == "" {
		return "", "", errors.New("empty bearer token")
	}
	vesselName = r.Header.Get(VesselHeader)
	if vesselName == "" {
		return "", "", errors.New("missing " + VesselHeader + " header")
	}
	return presented, vesselName, nil
}

func (a *Authenticator) authenticate(r *http.Request) (*poseidonv1alpha1.Vessel, error) {
	presented, vesselName, err := extractBearerAndVessel(r)
	if err != nil {
		return nil, err
	}
	ctx := r.Context()

	var vessel poseidonv1alpha1.Vessel
	if err := a.K8s.Get(ctx, client.ObjectKey{Namespace: a.Namespace, Name: vesselName}, &vessel); err != nil {
		if kerrors.IsNotFound(err) {
			return nil, errUnknownVessel
		}
		return nil, errors.New("vessel lookup failed")
	}
	if vesselspec.ReassignBlocked(&vessel) {
		return nil, errReassignBlocked
	}

	expected, err := vesselToken(ctx, a.K8s, &vessel)
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare([]byte(presented), expected) != 1 {
		return nil, errors.New("invalid token")
	}
	if !a.admits(&vessel, r) {
		return nil, ErrProfileRefused
	}
	return &vessel, nil
}

func (a *Authenticator) authenticateHot(r *http.Request) (*poseidonv1alpha1.Vessel, error) {
	if a.Keys == nil {
		return a.authenticate(r)
	}
	presented, vesselName, err := extractBearerAndVessel(r)
	if err != nil {
		return nil, err
	}
	ctx := r.Context()

	vessel, expected, fromCache, startEpoch, startGen, err := a.Keys.resolveHot(ctx, vesselName)
	if errors.Is(err, errAuthInvalidated) {
		return a.authenticate(r)
	}
	if err != nil {
		return nil, err
	}
	matched := subtle.ConstantTimeCompare([]byte(presented), expected) == 1
	if !matched && fromCache {
		reloaded, ok, rerr := a.Keys.reloadToken(ctx, vessel, startEpoch, startGen)
		if errors.Is(rerr, errAuthInvalidated) {
			return a.authenticate(r)
		}
		matched = rerr == nil && ok && subtle.ConstantTimeCompare([]byte(presented), reloaded) == 1
	}
	if !matched {
		return nil, errors.New("invalid token")
	}
	if !a.admits(vessel, r) {
		return nil, ErrProfileRefused
	}
	return vessel, nil
}

// errNoToken: v has no usable token until the operator mints one, so PodKeys caches it as a miss.
var errNoToken = errors.New("vessel has no auth token issued yet")

// vesselToken reads the operator-minted agent token from Vessel.Status.AuthTokenSecret.
func vesselToken(ctx context.Context, c client.Reader, v *poseidonv1alpha1.Vessel) ([]byte, error) {
	if v.Status.AuthTokenSecret == "" {
		return nil, errNoToken
	}
	var secret corev1.Secret
	err := c.Get(ctx, client.ObjectKey{Namespace: v.Namespace, Name: v.Status.AuthTokenSecret}, &secret)
	if kerrors.IsNotFound(err) {
		return nil, fmt.Errorf("%w: auth secret not found", errNoToken)
	}
	if err != nil {
		return nil, errors.New("auth secret lookup failed")
	}
	token := secret.Data["token"]
	if len(token) == 0 {
		return nil, fmt.Errorf("%w: auth secret is missing the token key", errNoToken)
	}
	return token, nil
}
