package web

import (
	"encoding/json"
	"net/http"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

func TestResizeDisk(t *testing.T) {
	failed := cliVessel("session-failed", poseidonv1alpha1.VesselPhaseFailed)
	h, _ := newWebTest(t, withVesselStatus(), withVessels(
		cliVessel("session-1", poseidonv1alpha1.VesselPhaseRunning),
		failed,
	), withRouter())

	cases := []struct {
		name     string
		vessel   string
		body     string
		wantCode int
		wantSize string
	}{
		{"grows running vessel", "session-1", `{"sizeGi":20}`, http.StatusOK, "20Gi"},
		{"grows failed vessel", "session-failed", `{"sizeGi":20}`, http.StatusOK, "20Gi"},
		{"rejects same or smaller size", "session-1", `{"sizeGi":20}`, http.StatusBadRequest, "20Gi"},
		{"rejects shrink", "session-1", `{"sizeGi":10}`, http.StatusBadRequest, "20Gi"},
		{"rejects above cap", "session-1", `{"sizeGi":51}`, http.StatusBadRequest, "20Gi"},
		{"rejects non-positive", "session-1", `{"sizeGi":0}`, http.StatusBadRequest, "20Gi"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := post(t, h, "/api/sessions/"+tc.vessel+"/resize", tc.body)
			if rr.Code != tc.wantCode {
				t.Fatalf("status = %d (%s), want %d", rr.Code, rr.Body.String(), tc.wantCode)
			}
			v := readVessel(t, h, tc.vessel)
			if v.Spec.Storage == nil || v.Spec.Storage.Size != tc.wantSize {
				t.Fatalf("storage = %+v, want %s", v.Spec.Storage, tc.wantSize)
			}
			if tc.wantCode == http.StatusOK {
				var resp sessionResponse
				if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
					t.Fatalf("decode response: %v", err)
				}
				if resp.StorageSizeGi != 20 {
					t.Fatalf("storageSizeGi = %d, want 20", resp.StorageSizeGi)
				}
			}
		})
	}
}
