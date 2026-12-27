package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// Gateway mode (exposureSettings.GatewayClassName set) publishes the same hosts through Envoy Gateway.
// The chart owns the policies; they select routes by the labels below, so changing one changes every vessel at once.

var (
	gatewayGVK   = schema.GroupVersionKind{Group: "gateway.networking.k8s.io", Version: "v1", Kind: "Gateway"}
	httpRouteGVK = schema.GroupVersionKind{Group: "gateway.networking.k8s.io", Version: "v1", Kind: "HTTPRoute"}
)

const (
	// The chart's SecurityPolicy (extAuth → /auth/verify) selects routes carrying ssoLabel=true;
	// its BackendTrafficPolicy (timeouts, wake override) selects every route carrying managedByLabel.
	ssoLabel = "poseidon.codes/sso"
	// exposureRouteLabel marks a per-host exposure route, so a shrink can list and prune them.
	exposureRouteLabel = "poseidon.codes/exposure"

	// wakePath is where the BackendTrafficPolicy's 502–504 override redirects inside Envoy; the
	// gateway serves the wake page there. Only this path: /__poseidon/paste belongs to the pod.
	wakePath = "/__poseidon/wake"

	labelOn = "true"
	nameKey = "name"

	specHashAnnotation = "poseidon.codes/spec-hash"
)

func (s exposureSettings) gatewayMode() bool { return s.GatewayClassName != "" }

// listener is the session Gateways' listener, named after its scheme; the chart's shared Gateway uses the same name.
func (s exposureSettings) listener(ownerName string) map[string]any {
	l := map[string]any{
		nameKey:    s.scheme(),
		"protocol": strings.ToUpper(s.scheme()),
		"port":     int64(443),
		"hostname": fmt.Sprintf("*.%s.%s", ownerName, s.BaseDomain),
		"tls": map[string]any{
			"mode":            "Terminate",
			"certificateRefs": []any{map[string]any{nameKey: ownerName + sessionCertSecretSuffix}},
		},
	}
	if s.plainHTTP() {
		l["port"] = int64(80)
		delete(l, "tls")
	}
	return l
}

func (s exposureSettings) gatewayServiceNamespace(namespace string) string {
	if s.GatewayNamespace != "" {
		return s.GatewayNamespace
	}
	return namespace
}

// httpRoute builds one HTTPRoute for host: the wake path to the gateway, everything else to the owner's port.
func (s exposureSettings) httpRoute(name, namespace, ownerName, host string, parent map[string]any, port int32, sso, exposure bool) *unstructured.Unstructured {
	labels := map[string]string{
		appNameLabel:   appNameSession,
		managedByLabel: managedByPoseidon,
		vesselLabel:    ownerName,
	}
	if sso {
		labels[ssoLabel] = labelOn
	}
	if exposure {
		labels[exposureRouteLabel] = labelOn
	}
	var rules []any
	if s.GatewayPort > 0 {
		rules = append(rules, map[string]any{
			"matches": []any{map[string]any{"path": map[string]any{"type": "Exact", "value": wakePath}}},
			"backendRefs": []any{map[string]any{
				nameKey:     "poseidon-gateway",
				"namespace": s.gatewayServiceNamespace(namespace),
				"port":      int64(s.GatewayPort),
			}},
		})
	}
	rules = append(rules, map[string]any{
		"backendRefs": []any{map[string]any{nameKey: ownerName, "port": int64(port)}},
	})
	route := newUnstructured(httpRouteGVK, name, namespace, labels)
	route.Object["spec"] = map[string]any{
		"parentRefs": []any{parent},
		"hostnames":  []any{host},
		"rules":      rules,
	}
	return route
}

// ensureSessionRoute routes <vessel>.<base> through the chart's shared sessions Gateway (*.<base> listener).
func ensureSessionRoute(ctx context.Context, c client.Client, scheme *runtime.Scheme, owner client.Object, s exposureSettings, ownerName, namespace string, port int32) error {
	parent := map[string]any{nameKey: s.SessionGatewayName, "sectionName": s.scheme()}
	route := s.httpRoute(ownerName, namespace, ownerName, fmt.Sprintf("%s.%s", ownerName, s.BaseDomain), parent, port, true, false)
	if err := applyOwned(ctx, c, scheme, owner, route); err != nil {
		return fmt.Errorf("ensuring session route: %w", err)
	}
	return nil
}

// reconcileExposureGateway writes the owner's Gateway (*.<owner>.<base>, its own cert) and one HTTPRoute per
// exposed host; with no ports it deletes them all.
func reconcileExposureGateway(ctx context.Context, c client.Client, scheme *runtime.Scheme, owner client.Object, s exposureSettings, ownerName, namespace string, ports []poseidonv1alpha1.ExposedPort) error {
	desired := map[string]bool{}
	if len(ports) > 0 {
		gw := newUnstructured(gatewayGVK, ownerName, namespace, map[string]string{
			appNameLabel:   appNameSession,
			managedByLabel: managedByPoseidon,
			vesselLabel:    ownerName,
		})
		gw.Object["spec"] = map[string]any{
			"gatewayClassName": s.GatewayClassName,
			"listeners":        []any{s.listener(ownerName)},
		}
		if err := applyOwned(ctx, c, scheme, owner, gw); err != nil {
			return fmt.Errorf("ensuring exposure gateway: %w", err)
		}
		parent := map[string]any{nameKey: ownerName, "sectionName": s.scheme()}
		for _, p := range ports {
			name := fmt.Sprintf("%s-x-%s", ownerName, p.Name)
			desired[name] = true
			route := s.httpRoute(name, namespace, ownerName, s.host(ownerName, p.Name), parent, p.Port, p.SSOEnabled(), true)
			if err := applyOwned(ctx, c, scheme, owner, route); err != nil {
				return fmt.Errorf("ensuring exposure route %s: %w", p.Name, err)
			}
		}
	}

	var routes unstructured.UnstructuredList
	routes.SetGroupVersionKind(httpRouteGVK.GroupVersion().WithKind("HTTPRouteList"))
	if err := c.List(ctx, &routes, client.InNamespace(namespace),
		client.MatchingLabels{vesselLabel: ownerName, exposureRouteLabel: labelOn}); err != nil {
		return fmt.Errorf("listing exposure routes: %w", err)
	}
	for i := range routes.Items {
		if desired[routes.Items[i].GetName()] {
			continue
		}
		if err := c.Delete(ctx, &routes.Items[i]); err != nil && !errors.IsNotFound(err) {
			return fmt.Errorf("pruning exposure route: %w", err)
		}
	}
	if len(ports) == 0 {
		return deleteIfExists(ctx, c, newUnstructured(gatewayGVK, "", "", nil), namespace, ownerName)
	}
	return nil
}

func newUnstructured(gvk schema.GroupVersionKind, name, namespace string, labels map[string]string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(gvk)
	u.SetName(name)
	u.SetNamespace(namespace)
	if labels != nil {
		u.SetLabels(labels)
	}
	return u
}

// applyOwned creates obj, or replaces its spec and labels when the hash of both moved. Comparing
// the hash, not the spec, keeps API-server defaulting from turning every reconcile into an update.
func applyOwned(ctx context.Context, c client.Client, scheme *runtime.Scheme, owner client.Object, obj *unstructured.Unstructured) error {
	raw, err := json.Marshal([]any{obj.Object["spec"], obj.GetLabels()})
	if err != nil {
		return err
	}
	sum := sha256.Sum256(raw)
	hash := hex.EncodeToString(sum[:8])

	existing := newUnstructured(obj.GroupVersionKind(), "", "", nil)
	switch err := c.Get(ctx, client.ObjectKeyFromObject(obj), existing); {
	case errors.IsNotFound(err):
		obj.SetAnnotations(map[string]string{specHashAnnotation: hash})
		if err := controllerutil.SetControllerReference(owner, obj, scheme); err != nil {
			return err
		}
		if err := c.Create(ctx, obj); err != nil && !errors.IsAlreadyExists(err) {
			return err
		}
		return nil
	case err != nil:
		return err
	}
	if existing.GetAnnotations()[specHashAnnotation] == hash {
		return nil
	}
	existing.Object["spec"] = obj.Object["spec"]
	existing.SetLabels(obj.GetLabels())
	ann := existing.GetAnnotations()
	if ann == nil {
		ann = map[string]string{}
	}
	ann[specHashAnnotation] = hash
	existing.SetAnnotations(ann)
	return c.Update(ctx, existing)
}

// deleteIfExists reads before it deletes: the read is served from the cache, a blind Delete never is.
func deleteIfExists(ctx context.Context, c client.Client, obj client.Object, namespace, name string) error {
	switch err := c.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, obj); {
	case errors.IsNotFound(err):
		return nil
	case err != nil:
		return err
	}
	if err := c.Delete(ctx, obj); err != nil && !errors.IsNotFound(err) {
		return fmt.Errorf("deleting %s: %w", name, err)
	}
	return nil
}
