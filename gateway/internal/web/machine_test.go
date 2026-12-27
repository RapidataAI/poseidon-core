package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/machineprofile"
)

const testMachines = `[{"name":"highmem","label":"High memory (104 GB)","switchable":true},
  {"name":"gpu-l4","label":"GPU (NVIDIA L4)","storageClass":"standard-rwo"}]`

func machineHandler(t *testing.T, vessels ...*poseidonv1alpha1.Vessel) *Handler {
	t.Helper()
	m, err := machineprofile.Parse(testMachines)
	if err != nil {
		t.Fatal(err)
	}
	h, _ := newWebTest(t, withVesselStatus(), withVessels(vessels...), withRouter(), withConfig(func(c *Config) {
		c.Machines = m
	}))
	return h
}

func vesselMachine(t *testing.T, h *Handler, name string) string {
	t.Helper()
	var v poseidonv1alpha1.Vessel
	if err := h.k8s.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: name}, &v); err != nil {
		t.Fatal(err)
	}
	return v.Spec.Machine
}

func TestSetMachineSwitchesStandardAndHighmem(t *testing.T) {
	h := machineHandler(t, cliVessel("session-1", poseidonv1alpha1.VesselPhaseRunning))

	if rr := post(t, h, "/api/sessions/session-1/machine", `{"machine":"highmem"}`); rr.Code != http.StatusAccepted {
		t.Fatalf("to highmem: %d %s", rr.Code, rr.Body.String())
	}
	v := readVessel(t, h, "session-1")
	if v.Spec.Machine != "highmem" || v.Status.Phase != poseidonv1alpha1.VesselPhaseSleeping || v.Status.LastActivityTime == nil {
		t.Fatalf("after highmem: machine=%q status=%+v", v.Spec.Machine, v.Status)
	}
	v.Status.Phase = poseidonv1alpha1.VesselPhaseRunning
	if err := h.k8s.Status().Update(context.Background(), v); err != nil {
		t.Fatal(err)
	}
	if rr := post(t, h, "/api/sessions/session-1/machine", `{"machine":"standard"}`); rr.Code != http.StatusAccepted {
		t.Fatalf("back to standard: %d %s", rr.Code, rr.Body.String())
	}
	v = readVessel(t, h, "session-1")
	if v.Spec.Machine != "standard" || v.Status.Phase != poseidonv1alpha1.VesselPhaseSleeping || v.Status.LastActivityTime == nil {
		t.Fatalf("after standard: machine=%q status=%+v", v.Spec.Machine, v.Status)
	}
}

func TestSetMachineRefusesGPUAndUnknown(t *testing.T) {
	gpu := cliVessel("session-gpu", poseidonv1alpha1.VesselPhaseRunning)
	gpu.Spec.Machine = "gpu-l4"
	h := machineHandler(t, cliVessel("session-1", poseidonv1alpha1.VesselPhaseRunning), gpu)

	for _, c := range []struct{ name, body string }{
		{"session-1", `{"machine":"gpu-l4"}`},
		{"session-gpu", `{"machine":"standard"}`},
		{"session-gpu", `{"machine":"highmem"}`},
		{"session-1", `{"machine":"standard"}`},
		{"session-1", `{"machine":"huge"}`},
	} {
		if rr := post(t, h, "/api/sessions/"+c.name+"/machine", c.body); rr.Code != http.StatusBadRequest {
			t.Errorf("%s %s: status %d, want 400", c.name, c.body, rr.Code)
		}
	}
	if v := readVessel(t, h, "session-1"); v.Status.Phase != poseidonv1alpha1.VesselPhaseRunning || v.Status.LastActivityTime != nil {
		t.Fatalf("a refused switch restarted session-1: %+v", v.Status)
	}
	if v := readVessel(t, h, "session-gpu"); v.Spec.Machine != "gpu-l4" || v.Status.Phase != poseidonv1alpha1.VesselPhaseRunning {
		t.Fatalf("gpu vessel changed: machine=%q status=%+v", v.Spec.Machine, v.Status)
	}
}

func TestHandleMachinesListsStandardFirst(t *testing.T) {
	h := machineHandler(t)
	rr := httptest.NewRecorder()
	h.HandleMachines(rr, httptest.NewRequest(http.MethodGet, "/api/machines", nil))
	var got []machineprofile.Option
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Name != "standard" || got[2].Switchable {
		t.Fatalf("options = %+v", got)
	}
}

func TestCreateSessionMachine(t *testing.T) {
	h := newTestHandler(t)
	m, _ := machineprofile.Parse(testMachines)
	h.machines = m

	resp, code, _ := doCreateRequest(t, h, `{"prompt":"train it","machine":"gpu-l4"}`)
	if code != http.StatusCreated || resp.Machine != "gpu-l4" {
		t.Fatalf("status = %d, resp = %+v", code, resp)
	}
	if got := vesselMachine(t, h, resp.Name); got != "gpu-l4" {
		t.Fatalf("spec.machine = %q", got)
	}
	if _, code, _ := doCreateRequest(t, h, `{"prompt":"x","machine":"tpu"}`); code != http.StatusBadRequest {
		t.Fatalf("unknown machine: status = %d, want 400", code)
	}
	resp, code, _ = doCreateRequest(t, h, `{"prompt":"x"}`)
	if code != http.StatusCreated || resp.Machine != "standard" {
		t.Fatalf("default: status = %d, resp = %+v", code, resp)
	}
}
