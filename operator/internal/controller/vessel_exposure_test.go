/*
Copyright 2026 Rapidata AG.
SPDX-License-Identifier: MIT
*/

package controller

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// podEnvValue returns the value of env var name on the pod's first container,
// and whether it was present.
func podEnvValue(pod *corev1.Pod, name string) (string, bool) {
	for _, e := range pod.Spec.Containers[0].Env {
		if e.Name == name {
			if ref := e.ValueFrom; ref != nil && ref.SecretKeyRef != nil {
				return "secret:" + ref.SecretKeyRef.Name + "/" + ref.SecretKeyRef.Key, true
			}
			return e.Value, true
		}
	}
	return "", false
}

func TestCliPodEnv(t *testing.T) {
	const otlp = "http://otel-collector.observability:4317"
	none := &VesselReconciler{}
	traced := &VesselReconciler{Pod: VesselPodConfig{AgentOTLPEndpoint: otlp}}
	plain := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "session-abc"},
		Spec:       poseidonv1alpha1.VesselSpec{Harness: "claude", Prompt: "do the thing"},
	}
	child := plain.DeepCopy()
	child.Spec.OwnerEmail, child.Spec.ParentRef = "Ada@Example.com", "ves-parent"
	custom := plain.DeepCopy()
	custom.Spec.Harness = "acme-cli"
	effort := plain.DeepCopy()
	effort.Spec.Effort = poseidonv1alpha1.VesselEffortXHigh
	images := plain.DeepCopy()
	images.Spec.PromptImages = []poseidonv1alpha1.QueuedImage{{ID: "img", Path: "a.png"}}
	chat := plain.DeepCopy()
	chat.Annotations = map[string]string{chatSpaceAnnotation: "spaces/ROOM"}

	tests := []struct {
		name       string
		reconciler *VesselReconciler
		vessel     *poseidonv1alpha1.Vessel
		env, want  string
		present    bool
	}{
		{"effort reaches the launcher", none, effort, vesselspec.EffortEnvVar, "xhigh", true},
		// Unset, not empty: the launcher passes no --effort only when the var is absent.
		{"no effort leaves the var unset", none, plain, vesselspec.EffortEnvVar, "", false},
		{"agent traces endpoint", traced, plain, "POSEIDON_AGENT_OTLP_ENDPOINT", otlp, true},
		// The collector routes on these keys; a root's parent is present and empty.
		{"agent traces root", traced, plain, "POSEIDON_AGENT_OTEL_RESOURCE_ATTRIBUTES",
			"poseidon.harness=claude,poseidon.vessel=session-abc,poseidon.owner=,poseidon.parent=", true},
		{"agent traces child", traced, child, "POSEIDON_AGENT_OTEL_RESOURCE_ATTRIBUTES",
			"poseidon.harness=claude,poseidon.vessel=session-abc,poseidon.owner=ada@example.com,poseidon.parent=ves-parent", true},
		{"agent traces custom", traced, custom, "POSEIDON_AGENT_OTEL_RESOURCE_ATTRIBUTES",
			"poseidon.harness=acme-cli,poseidon.vessel=session-abc,poseidon.owner=,poseidon.parent=", true},
		{"no collector, no agent traces", none, plain, "POSEIDON_AGENT_OTLP_ENDPOINT", "", false},
		{"content capture defaults off", traced, plain, "POSEIDON_AGENT_OTEL_CAPTURE_CONTENT", "", false},
		{"org env masks an installed harness's user-only secret", &VesselReconciler{Pod: VesselPodConfig{OrgEnvSecret: "poseidon-org-env"}}, plain, "FAKE_AUTH_JSON", "", true},
		{"no org env, no mask", none, plain, "FAKE_AUTH_JSON", "", false},
		{"dashboard questions", none, plain, "POSEIDON_DASHBOARD_QUESTIONS", "1", true},
		// A literal value would show every user's prompt to `kubectl get pods` under vesselRBAC.kubectlReadOnly.
		{"initial prompt comes from the prompt secret", none, plain, "POSEIDON_INITIAL_PROMPT", "secret:session-abc-prompt/prompt", true},
		{"initial images come from the prompt secret", none, images, "POSEIDON_INITIAL_IMAGES", "secret:session-abc-prompt/images", true},
		{"no images, no images var", none, plain, "POSEIDON_INITIAL_IMAGES", "", false},
		{"session url is the dashboard's chat deep-link", &VesselReconciler{Callbacks: VesselCallbackConfig{DashboardURL: "https://poseidon.example.com"}}, plain,
			"POSEIDON_SESSION_URL", "https://poseidon.example.com/chat/session-abc", true},
		{"no dashboard url, no session url", &VesselReconciler{Exposure: ExposureSettings{BaseDomain: "sessions.example.com"}}, plain, "POSEIDON_SESSION_URL", "", false},
		{"chat-spawned vessel streams to chat", none, chat, "POSEIDON_CHAT_STREAM", "1", true},
		{"cli or github vessel has nowhere to stream", none, plain, "POSEIDON_CHAT_STREAM", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := podEnvValue(tt.reconciler.buildCliPodFor(tt.vessel, ""), tt.env)
			if ok != tt.present || got != tt.want {
				t.Errorf("%s = (%q, %v), want (%q, %v)", tt.env, got, ok, tt.want, tt.present)
			}
		})
	}
	t.Run("content capture opted in", func(t *testing.T) {
		t.Setenv("POSEIDON_AGENT_OTEL_CAPTURE_CONTENT", "true")
		if got, ok := podEnvValue(traced.buildCliPodFor(plain, ""), "POSEIDON_AGENT_OTEL_CAPTURE_CONTENT"); !ok || got != "1" {
			t.Errorf("POSEIDON_AGENT_OTEL_CAPTURE_CONTENT = (%q, %v), want (\"1\", true)", got, ok)
		}
	})
}

// Every vessel's agent pod runs the image pinned on spec.Image at creation.
func TestAgentImage(t *testing.T) {
	r := &VesselReconciler{}
	build := &poseidonv1alpha1.Vessel{}
	build.Name = "session-build"
	build.Spec.Image = "registry.example.com/poseidon-org-acme:v1"
	build.Spec.PlatformImage = "registry.example.com/poseidon-platform:v1"
	if got := r.buildCliPodFor(build, "").Spec.Containers[0].Image; got != "registry.example.com/poseidon-org-acme:v1" {
		t.Errorf("vessel image = %q, want pinned v1", got)
	}
}

func TestExposureEnv(t *testing.T) {
	enabled := &VesselReconciler{
		Exposure: ExposureSettings{
			BaseDomain:        "poseidon.example.com",
			SessionCertIssuer: "ca-cluster-issuer",
			GatewayClassName:  "poseidon-envoy",
			TCPHost:           "tcp.example.com",
		},
	}
	vessel := &poseidonv1alpha1.Vessel{}
	vessel.Name = "session-abc"
	vessel.Spec.ExposedPorts = []poseidonv1alpha1.ExposedPort{
		{Name: "api", Port: 5000},
		{Name: "app", Port: 3001},
		{Name: "mc", Port: 25565, TCPPort: 20007},
	}

	env := enabled.exposureEnv(vessel)
	if want := (corev1.EnvVar{Name: "POSEIDON_EXPOSED_URL_MC", Value: "tcp://tcp.example.com:20007"}); !slices.Contains(env, want) {
		t.Errorf("env = %v, want %v among them", env, want)
	}

	var (
		baseURL, apiURL, appURL, viteHosts string
		hasBase, hasAPI, hasApp            bool
	)
	for _, e := range env {
		switch e.Name {
		case "__VITE_ADDITIONAL_SERVER_ALLOWED_HOSTS":
			viteHosts = e.Value
		case "POSEIDON_EXPOSED_BASE_URL":
			baseURL, hasBase = e.Value, true
		case "POSEIDON_EXPOSED_URL_API":
			apiURL, hasAPI = e.Value, true
		case "POSEIDON_EXPOSED_URL_APP":
			appURL, hasApp = e.Value, true
		}
	}

	if !hasBase {
		t.Fatalf("expected POSEIDON_EXPOSED_BASE_URL to be set when exposures are enabled")
	}
	if want := "https://poseidon.example.com"; baseURL != want {
		t.Errorf("POSEIDON_EXPOSED_BASE_URL = %q, want %q", baseURL, want)
	}
	if !hasAPI || apiURL != "https://api.session-abc.poseidon.example.com" {
		t.Errorf("POSEIDON_EXPOSED_URL_API = %q (present=%v), want per-exposure host", apiURL, hasAPI)
	}
	if !hasApp || appURL != "https://app.session-abc.poseidon.example.com" {
		t.Errorf("POSEIDON_EXPOSED_URL_APP = %q (present=%v), want per-exposure host", appURL, hasApp)
	}
	// The leading dot is the whole point: Vite matches it against the domain AND
	// every subdomain, which is what makes one value cover every exposure of
	// every session. Without it a dev server answers the session URL with
	// "Blocked request. This host is not allowed" instead of the page.
	if want := ".poseidon.example.com"; viteHosts != want {
		t.Errorf("__VITE_ADDITIONAL_SERVER_ALLOWED_HOSTS = %q, want %q", viteHosts, want)
	}
}

func TestExposureEnvDisabled(t *testing.T) {
	// No SessionCertIssuer / no BaseDomain / no GatewayClassName → exposures disabled → no env vars,
	// including POSEIDON_EXPOSED_BASE_URL.
	cases := map[string]*VesselReconciler{
		"no base domain":   {Exposure: ExposureSettings{SessionCertIssuer: "ca-cluster-issuer", GatewayClassName: "poseidon-envoy"}},
		"no cert issuer":   {Exposure: ExposureSettings{BaseDomain: "poseidon.example.com", GatewayClassName: "poseidon-envoy"}},
		"no gateway class": {Exposure: ExposureSettings{BaseDomain: "poseidon.example.com", SessionCertIssuer: "ca-cluster-issuer"}},
		"none configured":  {},
		"http on a real domain": {Exposure: ExposureSettings{
			BaseDomain: "poseidon.example.com", SessionCertIssuer: "ca-cluster-issuer", GatewayClassName: "poseidon-envoy", Scheme: "http",
		}},
	}
	for name, r := range cases {
		t.Run(name, func(t *testing.T) {
			vessel := &poseidonv1alpha1.Vessel{}
			vessel.Name = "session-abc"
			vessel.Spec.ExposedPorts = []poseidonv1alpha1.ExposedPort{{Name: "api", Port: 5000}}

			if env := r.exposureEnv(vessel); env != nil {
				t.Errorf("expected nil env when exposures disabled, got %v", env)
			}
		})
	}
}

func TestExposureServicePorts(t *testing.T) {
	exposure := ExposureSettings{BaseDomain: "poseidon.example.com", SessionCertIssuer: "ca-cluster-issuer", GatewayClassName: "poseidon-envoy"}
	tests := []struct {
		name  string
		tcp   string
		ports []poseidonv1alpha1.ExposedPort
		want  []int32
	}{
		{"distinct ports", "", []poseidonv1alpha1.ExposedPort{{Name: "api", Port: 5000}, {Name: "recording", Port: 8930}},
			[]int32{5000, 8930}},
		{"second name on a port is dropped", "", []poseidonv1alpha1.ExposedPort{{Name: "dash", Port: 5000}, {Name: "api", Port: 5000}},
			[]int32{5000}},
		{"an exposure named like the Service's own port", "", []poseidonv1alpha1.ExposedPort{{Name: "http", Port: 8080}}, []int32{8080}},
		{"a TCP port opens its pod port", "tcp.example.com", []poseidonv1alpha1.ExposedPort{{Name: "mc", Port: 25565, TCPPort: 20007}},
			[]int32{25565}},
		{"a TCP port needs a TCP host", "", []poseidonv1alpha1.ExposedPort{{Name: "api", Port: 5000}, {Name: "mc", Port: 25565, TCPPort: 20007}},
			[]int32{5000}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vessel := &poseidonv1alpha1.Vessel{Spec: poseidonv1alpha1.VesselSpec{ExposedPorts: tt.ports}}
			exposure.TCPHost = tt.tcp
			r := &VesselReconciler{Exposure: exposure}
			var got []int32
			for _, p := range r.exposureServicePorts(vessel) {
				if p.Name == webServicePortName {
					t.Errorf("port %d takes the vessel Service's own port name", p.Port)
				}
				got = append(got, p.Port)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("ports = %v, want %v", got, tt.want)
			}
		})
	}
}
