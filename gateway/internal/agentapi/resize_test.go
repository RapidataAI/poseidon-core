package agentapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// vesSized builds a vessel with a spec.storage.size and an auth secret, for
// resize tests.
func vesSized(name, secretName, size string) *poseidonv1alpha1.Vessel {
	v := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "poseidon"},
		Status:     poseidonv1alpha1.VesselStatus{AuthTokenSecret: secretName},
	}
	if size != "" {
		v.Spec.Storage = &poseidonv1alpha1.VesselStorage{Size: size}
	}
	return v
}

// storageSize reads back a vessel's spec.storage.size from the fake client.
func storageSize(t *testing.T, c client.Client, name string) string {
	t.Helper()
	var v poseidonv1alpha1.Vessel
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: name}, &v); err != nil {
		t.Fatalf("get %s: %v", name, err)
	}
	if v.Spec.Storage == nil {
		return ""
	}
	return v.Spec.Storage.Size
}

func serveResize(t *testing.T, h *testHarness, vesselName, body string) *httptest.ResponseRecorder {
	t.Helper()
	handler := &ResizeHandler{Router: h.router}
	mux := h.auth.Middleware(http.HandlerFunc(handler.HandleResize))

	r := httptest.NewRequest(http.MethodPost, "/agent/resize", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer good-token")
	r.Header.Set(VesselHeader, vesselName)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

// A resize patches the caller's own vessel to a bigger size under the cap; an over-cap, equal,
// smaller or non-positive size is a 400 that leaves it alone, an unset size counting as the default.
func TestResize_Grow(t *testing.T) {
	for _, tc := range []struct {
		from, body string
		want       int
		size       string
		old        int
	}{
		{"5Gi", `{"size_gi":12}`, http.StatusOK, "12Gi", 5},
		{"5Gi", `{"size_gi":100}`, http.StatusBadRequest, "5Gi", 0},
		{"10Gi", `{"size_gi":10}`, http.StatusBadRequest, "10Gi", 0},
		{"10Gi", `{"size_gi":5}`, http.StatusBadRequest, "10Gi", 0},
		{"10Gi", `{"size_gi":0}`, http.StatusBadRequest, "10Gi", 0},
		{"10Gi", `{"size_gi":-3}`, http.StatusBadRequest, "10Gi", 0},
		{"", `{"size_gi":4}`, http.StatusBadRequest, "", 0},
		{"", `{"size_gi":40}`, http.StatusOK, "40Gi", 4},
	} {
		h := newHarness(t, vesSized("cli-riley-self", "cli-riley-self-auth", tc.from), sec("cli-riley-self-auth", "good-token"))
		w := serveResize(t, h, "cli-riley-self", tc.body)
		if w.Code != tc.want || storageSize(t, h.client, "cli-riley-self") != tc.size {
			t.Fatalf("%s from %q: status %d, size %q; want %d, %q", tc.body, tc.from, w.Code, storageSize(t, h.client, "cli-riley-self"), tc.want, tc.size)
		}
		if tc.want != http.StatusOK {
			continue
		}
		var resp ResizeResponse
		want := ResizeResponse{OldSizeGi: tc.old, NewSizeGi: tc.old, MaxSizeGi: maxResizeGi}
		_, _ = fmt.Sscanf(tc.size, "%dGi", &want.NewSizeGi)
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp != want {
			t.Fatalf("response = %+v (%v)", resp, err)
		}
	}
}

func TestResize_Status(t *testing.T) {
	mutation := "googleapi: Error 400: Disk cannot be resized while there is an ongoing mutation."
	since := metav1.NewTime(time.Date(2026, 11, 17, 7, 4, 48, 0, time.UTC))
	pvc := func(request, capacity string, conds ...corev1.PersistentVolumeClaimCondition) *corev1.PersistentVolumeClaim {
		return &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: "cli-riley-self-data", Namespace: "poseidon"},
			Spec: corev1.PersistentVolumeClaimSpec{Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(request)},
			}},
			Status: corev1.PersistentVolumeClaimStatus{
				Capacity:   corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(capacity)},
				Conditions: conds,
			},
		}
	}
	cond := func(typ corev1.PersistentVolumeClaimConditionType, msg string) corev1.PersistentVolumeClaimCondition {
		return corev1.PersistentVolumeClaimCondition{Type: typ, Status: corev1.ConditionTrue, Message: msg, LastTransitionTime: since}
	}
	for _, tc := range []struct {
		name, size string
		pvc        *corev1.PersistentVolumeClaim
		want       ResizeStatus
	}{
		{"grown", "8Gi", pvc("8Gi", "8Gi"), ResizeStatus{RequestedGi: 8, CapacityGi: 8, State: ResizeDone}},
		{"default size", "", pvc("4Gi", "4Gi"), ResizeStatus{RequestedGi: 4, CapacityGi: 4, State: ResizeDone}},
		{"operator not yet", "8Gi", pvc("4Gi", "4Gi"), ResizeStatus{RequestedGi: 8, CapacityGi: 4, State: ResizePending,
			Detail: "the operator has not passed the new size to the volume yet"}},
		{"resizer working", "8Gi", pvc("8Gi", "4Gi", cond(corev1.PersistentVolumeClaimResizing, "")),
			ResizeStatus{RequestedGi: 8, CapacityGi: 4, State: ResizeResizing, Detail: "Resizing", Since: &since.Time}},
		{"cloud refused", "8Gi", pvc("8Gi", "4Gi", cond(corev1.PersistentVolumeClaimResizing, ""), cond(corev1.PersistentVolumeClaimControllerResizeError, mutation)),
			ResizeStatus{RequestedGi: 8, CapacityGi: 4, State: ResizeRetrying, Detail: mutation, Since: &since.Time}},
		{"filesystem left", "8Gi", pvc("8Gi", "8Gi", cond(corev1.PersistentVolumeClaimFileSystemResizePending, "")),
			ResizeStatus{RequestedGi: 8, CapacityGi: 8, State: ResizeResizing, Detail: "FileSystemResizePending", Since: &since.Time}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, vesSized("cli-riley-self", "cli-riley-self-auth", tc.size), sec("cli-riley-self-auth", "good-token"), tc.pvc)
			handler := &ResizeHandler{Router: h.router}
			r := httptest.NewRequest(http.MethodGet, "/agent/resize", nil)
			r.Header.Set("Authorization", "Bearer good-token")
			r.Header.Set(VesselHeader, "cli-riley-self")
			w := httptest.NewRecorder()
			h.auth.Middleware(http.HandlerFunc(handler.HandleResize)).ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("GET returned %d: %s", w.Code, w.Body)
			}
			var got ResizeStatus
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			tc.want.MaxSizeGi = maxResizeGi
			if gotJSON, wantJSON := mustJSON(t, got), mustJSON(t, tc.want); gotJSON != wantJSON {
				t.Fatalf("got %s, want %s", gotJSON, wantJSON)
			}
		})
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
