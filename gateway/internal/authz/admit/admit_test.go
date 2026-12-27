package admit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// The API server's review comes back allowed, or denied naming the code and field of the first problem.
func TestAdmit(t *testing.T) {
	runs := moduleapi.Manifest{ID: "write-runs", Title: "Write runs", Permissions: []moduleapi.PermissionRule{
		{Permission: "write-runs.use", Title: "Use", DefaultRole: moduleapi.RoleMember, Scoped: true}}}
	c, err := authz.BuildCatalog(authz.CorePermissions, []moduleapi.Manifest{runs})
	if err != nil {
		t.Fatal(err)
	}
	h := Handler{Catalog: c, RoleValid: func(_ context.Context, ns, name string) (bool, error) {
		return ns == "poseidon" && name == "data-ops", nil
	}}
	role := `{"metadata":{"name":"%s"},"spec":{"rules":[{"permissions":["%s"]}]}}`
	binding := `{"metadata":{"name":"b"},"spec":{"roleRef":"%s","subjects":[{"kind":"Group","name":"g"}]}}`
	for name, tc := range map[string]struct {
		kind, object string
		op           admissionv1.Operation
		deny         string
	}{
		"valid role":            {"PoseidonRole", fmt.Sprintf(role, "data-ops", "write-runs.use"), admissionv1.Create, ""},
		"unknown permission":    {"PoseidonRole", fmt.Sprintf(role, "data-ops", "write-run.use"), admissionv1.Update, "unknown_permission: spec.rules[0].permissions[0]"},
		"built-in name":         {"PoseidonRole", fmt.Sprintf(role, "admin", "write-runs.use"), admissionv1.Create, "reserved_name: metadata.name"},
		"binding to valid role": {"PoseidonRoleBinding", fmt.Sprintf(binding, "data-ops"), admissionv1.Create, ""},
		"binding to missing":    {"PoseidonRoleBinding", fmt.Sprintf(binding, "ghost"), admissionv1.Create, "role_not_found: spec.roleRef"},
		"delete is never held":  {"PoseidonRole", "{}", admissionv1.Delete, ""},
	} {
		t.Run(name, func(t *testing.T) {
			review := admissionv1.AdmissionReview{TypeMeta: metav1.TypeMeta{APIVersion: "admission.k8s.io/v1", Kind: "AdmissionReview"},
				Request: &admissionv1.AdmissionRequest{UID: "u1", Namespace: "poseidon", Operation: tc.op,
					Kind:   metav1.GroupVersionKind{Group: "poseidon.codes", Version: "v1alpha1", Kind: tc.kind},
					Object: runtime.RawExtension{Raw: []byte(tc.object)}}}
			body, _ := json.Marshal(review)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, Path, bytes.NewReader(body)))
			var got admissionv1.AdmissionReview
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Response == nil || got.Response.UID != "u1" {
				t.Fatalf("response %d %s: %v", rec.Code, rec.Body, err)
			}
			if tc.deny == "" {
				if !got.Response.Allowed {
					t.Fatalf("denied: %s", got.Response.Result.Message)
				}
				return
			}
			if got.Response.Allowed || !strings.HasPrefix(got.Response.Result.Message, tc.deny) {
				t.Fatalf("allowed=%v message=%v, want denied %q", got.Response.Allowed, got.Response.Result, tc.deny)
			}
		})
	}
}
