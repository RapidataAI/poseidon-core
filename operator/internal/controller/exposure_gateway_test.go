package controller

import (
	"context"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
)

// Gateway mode writes one Gateway per owner and one HTTPRoute per host, labelled for the chart's policies,
// and leaves nothing behind as ports shrink.
func TestGatewayModeExposures(t *testing.T) {
	scheme := k8stest.NewScheme()
	for _, gvk := range []schema.GroupVersionKind{gatewayGVK, httpRouteGVK, certificateGVK} {
		scheme.AddKnownTypeWithName(gvk, &unstructured.Unstructured{})
		scheme.AddKnownTypeWithName(gvk.GroupVersion().WithKind(gvk.Kind+"List"), &unstructured.UnstructuredList{})
	}
	owner := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "ves-a", Namespace: "s", UID: types.UID("u")}}
	oldCert := newUnstructured(certificateGVK, "ves-a"+sessionCertSuffix, "s", nil)
	oldCert.Object["spec"] = map[string]any{"dnsNames": []any{"ves-a.p.internal", "*.ves-a.p.internal"}}
	fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(owner, oldCert).Build()
	s := exposureSettings{
		BaseDomain: "p.internal", SessionCertIssuer: "ca", GatewayPort: 8080, GatewayNamespace: "poseidon",
		GatewayClassName: "poseidon-envoy", SessionGatewayName: "poseidon-sessions",
	}
	ctx := context.Background()
	if err := ensureSessionRoute(ctx, fc, scheme, owner, s, "ves-a", "s", webServicePort); err != nil {
		t.Fatal(err)
	}

	code := poseidonv1alpha1.ExposedPort{Name: "code", Port: 8931}
	public := false
	api := poseidonv1alpha1.ExposedPort{Name: "api", Port: 5000, SSO: &public}
	for _, tc := range []struct {
		name    string
		ports   []poseidonv1alpha1.ExposedPort
		gateway bool
		routes  map[string]string // route name → sso label
	}{
		{"both splits", []poseidonv1alpha1.ExposedPort{code, api}, true, map[string]string{"ves-a": "true", "ves-a-x-code": "true", "ves-a-x-api": ""}},
		{"SSO switched on", []poseidonv1alpha1.ExposedPort{code, {Name: "api", Port: 5000}}, true, map[string]string{"ves-a": "true", "ves-a-x-code": "true", "ves-a-x-api": "true"}},
		{"a port removed", []poseidonv1alpha1.ExposedPort{code}, true, map[string]string{"ves-a": "true", "ves-a-x-code": "true"}},
		{"the last one turned to TCP", []poseidonv1alpha1.ExposedPort{{Name: "api", Port: 5000, SSO: &public, Protocol: "tcp"}}, false, map[string]string{"ves-a": "true"}},
		{"asleep", nil, false, map[string]string{"ves-a": "true"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := reconcileExposures(ctx, fc, scheme, owner, s, "ves-a", "s", tc.ports); err != nil {
				t.Fatal(err)
			}
			gw := newUnstructured(gatewayGVK, "", "", nil)
			err := fc.Get(ctx, client.ObjectKey{Namespace: "s", Name: "ves-a"}, gw)
			if (err == nil) != tc.gateway {
				t.Fatalf("Gateway present = %v, want %v", err == nil, tc.gateway)
			}
			if tc.gateway {
				l := gw.Object["spec"].(map[string]any)["listeners"].([]any)[0].(map[string]any)
				ref := l["tls"].(map[string]any)["certificateRefs"].([]any)[0].(map[string]any)["name"]
				if l["hostname"] != "*.ves-a.p.internal" || ref != "ves-a-tls" {
					t.Errorf("listener = %v", l)
				}
				// The bare host is the shared *.p.internal cert's; listing it twice pins Envoy to HTTP/1.1.
				cert := newUnstructured(certificateGVK, "", "", nil)
				if err := fc.Get(ctx, client.ObjectKey{Namespace: "s", Name: "ves-a" + sessionCertSuffix}, cert); err != nil {
					t.Fatal(err)
				}
				if names, _, _ := unstructured.NestedSlice(cert.Object, "spec", "dnsNames"); !slices.Equal(names, []any{"*.ves-a.p.internal"}) {
					t.Errorf("cert dnsNames = %v, want only the wildcard", names)
				}
			}
			var routes unstructured.UnstructuredList
			routes.SetGroupVersionKind(httpRouteGVK.GroupVersion().WithKind("HTTPRouteList"))
			if err := fc.List(ctx, &routes, client.InNamespace("s")); err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for _, r := range routes.Items {
				got[r.GetName()] = r.GetLabels()[ssoLabel]
				rules := r.Object["spec"].(map[string]any)["rules"].([]any)
				wake := rules[0].(map[string]any)["backendRefs"].([]any)[0].(map[string]any)
				if wake["name"] != "poseidon-gateway" || wake["namespace"] != "poseidon" {
					t.Errorf("%s: first rule backend = %v, want the gateway", r.GetName(), wake)
				}
			}
			if len(got) != len(tc.routes) || !slices.Equal(sortedKeys(got), sortedKeys(tc.routes)) {
				t.Fatalf("routes = %v, want %v", got, tc.routes)
			}
			for name, sso := range tc.routes {
				if got[name] != sso {
					t.Errorf("%s sso label = %q, want %q", name, got[name], sso)
				}
			}
		})
	}
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func TestHTTPRouteOmitsWakeWhenGatewayPortZero(t *testing.T) {
	s := exposureSettings{BaseDomain: "poseidon.example", GatewayPort: 0}
	route := s.httpRoute("ves-1", "s", "ves-1", "ves-1.poseidon.example", map[string]any{"name": "gw"}, 7681, true, false)
	rules := route.Object["spec"].(map[string]any)["rules"].([]any)
	if len(rules) != 1 {
		t.Fatalf("rules = %d, want 1 (no wake rule when GatewayPort == 0)", len(rules))
	}
}
