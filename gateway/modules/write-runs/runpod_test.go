package writeruns

import (
	"context"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/modules/write-runs/runs"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/podlayout"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

// The run pod mounts the vessel's disk as SA poseidon-run on the deployment's current images with zero
// vendor defaults in core. Beside a live vessel pod it takes that pod's node, tolerations, runtime and
// sandbox state; otherwise the configured pool.
func TestRunPodLauncherBuildsThePod(t *testing.T) {
	vesselTol := []corev1.Toleration{{Key: "example.com/workload-type", Value: "poseidon-vessel"}}
	poolTol := []corev1.Toleration{{Key: "sandbox.gke.io/runtime", Value: "gvisor"}}
	pinnedTol := append(slices.Clone(vesselTol),
		corev1.Toleration{Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule})
	vesselPod := func(node, runtimeClass string, phase corev1.PodPhase, seccompNil bool) *corev1.Pod {
		sc := podlayout.DefaultPodSecurityContext()
		if seccompNil {
			sc.SeccompProfile = nil
		}
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "ves-a", Namespace: "sessions"},
			Spec:   corev1.PodSpec{NodeName: node, Tolerations: vesselTol, SecurityContext: sc},
			Status: corev1.PodStatus{Phase: phase}}
		if runtimeClass != "" {
			p.Spec.RuntimeClassName = &runtimeClass
		}
		return p
	}
	baseCfg := func(mount podlayout.PlatformMount) podlayout.RunPodConfig {
		return podlayout.RunPodConfig{
			OrgImage:              "europe/acme/org:2",
			PlatformImage:         "platform:2",
			PlatformMount:         mount,
			GatewayURL:            "http://gw",
			StorageClass:          "session",
			NodeSelector:          map[string]string{"sandbox": "gvisor"},
			RuntimeClass:          "gvisor",
			SandboxRuntimeClasses: []string{"gvisor"},
			Tolerations:           poolTol,
			ImagePullSecrets:      []string{"sessions-pull-secret"},
			RunLabelKey:           "poseidon.codes/run",
			ExtraLabels:           map[string]string{"team": "ops"},
			OrgEnvSecret:          "org-env",
			OrgCAKeys:             []string{"POSEIDON_CA_CERT_INTERNAL"},
		}
	}
	zeroCfg := podlayout.RunPodConfig{
		OrgImage:      "europe/acme/org:2",
		PlatformImage: "platform:2",
		PlatformMount: podlayout.PlatformMountCopy,
		GatewayURL:    "http://gw",
		StorageClass:  "session",
		NodeSelector:  map[string]string{"pool": "standard"},
		RuntimeClass:  "custom-rt",
	}

	for _, tc := range []struct {
		name            string
		cfg             podlayout.RunPodConfig
		image           string
		profile         string
		diskClass       string
		vessel          *corev1.Pod
		wantErr         bool
		wantNode        string
		wantRuntime     string
		wantStripped    bool
		wantTol         []corev1.Toleration
		wantPool        bool
		wantPullSecrets []string
		wantRunLabel    string
		wantExtraLabel  [2]string
		wantOrgCA       bool
	}{
		{"beside a privileged vessel", baseCfg(podlayout.PlatformMountImage), "org:1", "", "session",
			vesselPod("node-1", "", corev1.PodRunning, false),
			false, "node-1", "", false, pinnedTol, false, []string{"sessions-pull-secret"}, "poseidon.codes/run", [2]string{"team", "ops"}, true},
		{"beside a sandboxed vessel", baseCfg(podlayout.PlatformMountImage), "org:1", "", "session",
			vesselPod("node-1", "gvisor", corev1.PodRunning, true),
			false, "node-1", "gvisor", true, pinnedTol, false, []string{"sessions-pull-secret"}, "poseidon.codes/run", [2]string{"team", "ops"}, true},
		{"beside a sandboxed vessel, copied platform", baseCfg(podlayout.PlatformMountCopy), "org:1", "", "session",
			vesselPod("node-1", "gvisor", corev1.PodRunning, true),
			false, "node-1", "gvisor", true, pinnedTol, false, []string{"sessions-pull-secret"}, "poseidon.codes/run", [2]string{"team", "ops"}, true},
		{"beside a profiled vessel omits org CA", baseCfg(podlayout.PlatformMountImage), "org:1", "triage", "session",
			vesselPod("node-1", "", corev1.PodRunning, false),
			false, "node-1", "", false, pinnedTol, false, []string{"sessions-pull-secret"}, "poseidon.codes/run", [2]string{"team", "ops"}, false},
		{"beside a vessel on another disk class", baseCfg(podlayout.PlatformMountImage), "org:1", "", "standard-rwo",
			vesselPod("node-1", "", corev1.PodRunning, false),
			false, "node-1", "", false, pinnedTol, false, []string{"sessions-pull-secret"}, "poseidon.codes/run", [2]string{"team", "ops"}, true},
		{"vessel asleep on sandboxed pool", baseCfg(podlayout.PlatformMountImage), "org:1", "", "session", nil,
			false, "", "gvisor", true, poolTol, true, []string{"sessions-pull-secret"}, "poseidon.codes/run", [2]string{"team", "ops"}, true},
		{"vessel asleep with zero vendor defaults", zeroCfg, "org:1", "", "session", nil,
			false, "", "custom-rt", false, nil, true, nil, podlayout.DefaultRunLabelKey, [2]string{}, false},
		{"vessel asleep on another disk class", baseCfg(podlayout.PlatformMountImage), "org:1", "", "standard-rwo", nil,
			true, "", "", false, nil, false, nil, "", [2]string{}, false},
		{"vessel pod finished", baseCfg(podlayout.PlatformMountImage), "org:1", "", "session",
			vesselPod("node-1", "", corev1.PodFailed, false),
			false, "", "gvisor", true, poolTol, true, []string{"sessions-pull-secret"}, "poseidon.codes/run", [2]string{"team", "ops"}, true},
		{"vessel pod not scheduled", baseCfg(podlayout.PlatformMountImage), "org:1", "", "session",
			vesselPod("", "", corev1.PodPending, false),
			true, "", "", false, nil, false, nil, "", [2]string{}, false},
		{"another org's image", baseCfg(podlayout.PlatformMountImage), "other-org:1", "", "session", nil,
			true, "", "", false, nil, false, nil, "", [2]string{}, false},
		{"registry path moved", baseCfg(podlayout.PlatformMountImage), "../moved/org:1", "", "session", nil,
			false, "", "gvisor", true, poolTol, true, []string{"sessions-pull-secret"}, "poseidon.codes/run", [2]string{"team", "ops"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objs := []client.Object{&poseidonv1alpha1.Vessel{
				ObjectMeta: metav1.ObjectMeta{Name: "ves-a", Namespace: "sessions"},
				Spec:       poseidonv1alpha1.VesselSpec{Image: "europe/acme/" + tc.image, PlatformImage: "platform:1", Profile: tc.profile},
				Status:     poseidonv1alpha1.VesselStatus{PVCName: "ves-a-data"},
			}, &corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{Name: "ves-a-data", Namespace: "sessions"},
				Spec:       corev1.PersistentVolumeClaimSpec{StorageClassName: &tc.diskClass},
			}}
			if tc.vessel != nil {
				objs = append(objs, tc.vessel)
			}
			c := k8stest.NewClient(objs...)
			l := &k8sRunPodLauncher{K8s: c, Namespace: "sessions", Config: tc.cfg}
			name := runspec.RunPodName(7, 2)
			launch, err := l.Prepare(context.Background(), "ves-a")
			if err == nil {
				err = launch(context.Background(), runs.Run{ID: 7, VesselName: "ves-a", PodName: &name})
			}
			if (err != nil) != tc.wantErr {
				t.Fatalf("Launch = %v, wantErr %v", err, tc.wantErr)
			}
			if err != nil {
				return
			}
			var p corev1.Pod
			if err := c.Get(context.Background(), client.ObjectKey{Namespace: "sessions", Name: name}, &p); err != nil {
				t.Fatalf("get pod: %v", err)
			}
			s := p.Spec
			ctr := s.Containers[0]
			var pvc, platform string
			var hasOrgCAVol bool
			for _, v := range s.Volumes {
				if v.PersistentVolumeClaim != nil {
					pvc = v.PersistentVolumeClaim.ClaimName
				}
				if v.Image != nil {
					platform = v.Image.Reference
				}
				if v.Name == podlayout.RunnerOrgCAVolumeName {
					hasOrgCAVol = true
				}
			}
			if tc.cfg.PlatformMount != podlayout.PlatformMountImage {
				if len(s.InitContainers) != 1 {
					t.Fatalf("initContainers = %d, want 1", len(s.InitContainers))
				}
				platform = s.InitContainers[0].Image
				wantRes := podlayout.RunnerResources()
				gotRes := s.InitContainers[0].Resources
				if !gotRes.Requests.Cpu().Equal(*wantRes.Requests.Cpu()) ||
					!gotRes.Requests.Memory().Equal(*wantRes.Requests.Memory()) ||
					!gotRes.Limits.Cpu().Equal(*wantRes.Limits.Cpu()) ||
					!gotRes.Limits.Memory().Equal(*wantRes.Limits.Memory()) {
					t.Errorf("copy-mode run-pod init container resources = %+v, want %+v", gotRes, wantRes)
				}
			}
			if hasOrgCAVol != tc.wantOrgCA {
				t.Errorf("org CA volume present = %v, want %v", hasOrgCAVol, tc.wantOrgCA)
			}
			if s.ServiceAccountName != runspec.RunServiceAccount || *s.AutomountServiceAccountToken ||
				s.RestartPolicy != corev1.RestartPolicyNever || pvc != "ves-a-data" || ctr.Image != "europe/acme/org:2" ||
				platform != "platform:2" || !slices.Equal(ctr.Command, []string{"/opt/poseidon/bin/poseidon-runner", "--run", "7"}) {
				t.Errorf("pod spec = %+v", s)
			}
			// Mount paths and env var names must be unique per container (catches duplicate WithPlatform wiring).
			for _, c := range slices.Concat(s.InitContainers, s.Containers) {
				seenMounts := map[string]bool{}
				for _, m := range c.VolumeMounts {
					if seenMounts[m.MountPath] {
						t.Errorf("container %s duplicate mountPath %q", c.Name, m.MountPath)
					}
					seenMounts[m.MountPath] = true
				}
				seenEnv := map[string]bool{}
				for _, e := range c.Env {
					if seenEnv[e.Name] {
						t.Errorf("container %s duplicate env %q", c.Name, e.Name)
					}
					seenEnv[e.Name] = true
				}
			}
			// Verify set-wise required env and mounts on runner container.
			runnerEnv := map[string]string{}
			for _, e := range ctr.Env {
				runnerEnv[e.Name] = e.Value
			}
			if runnerEnv["POSEIDON_GATEWAY_URL"] != "http://gw" || runnerEnv["POSEIDON_BIN"] != podlayout.PlatformBinDir {
				t.Errorf("runner env = %v", runnerEnv)
			}
			runnerMounts := map[string]bool{}
			for _, m := range ctr.VolumeMounts {
				runnerMounts[m.MountPath] = true
			}
			if !runnerMounts[runspec.DataDir] || !runnerMounts[podlayout.PlatformMountPath] {
				t.Errorf("runner mounts = %v", runnerMounts)
			}
			// Verify labels (zero vendor defaults when ExtraLabels empty and RunLabelKey default).
			if p.Labels[podlayout.AppNameLabel] != runspec.RunPodApp || p.Labels[runspec.RunVesselLabel] != "ves-a" ||
				p.Labels[tc.wantRunLabel] != "7" {
				t.Errorf("labels = %v, want run label %q=7", p.Labels, tc.wantRunLabel)
			}
			if tc.wantRunLabel == podlayout.DefaultRunLabelKey {
				if _, leaked := p.Labels["poseidon.codes/run"]; leaked {
					t.Errorf("zero-default pod unexpectedly stamped poseidon.codes/run: %v", p.Labels)
				}
			}
			if tc.wantExtraLabel[0] != "" {
				if p.Labels[tc.wantExtraLabel[0]] != tc.wantExtraLabel[1] {
					t.Errorf("labels[%q] = %q, want %q", tc.wantExtraLabel[0], p.Labels[tc.wantExtraLabel[0]], tc.wantExtraLabel[1])
				}
			} else if _, leaked := p.Labels["example.com/log-export"]; leaked {
				t.Errorf("zero-default pod unexpectedly stamped example.com/log-export: %v", p.Labels)
			}
			// Verify pull secrets.
			var gotPullSecrets []string
			for _, ref := range s.ImagePullSecrets {
				gotPullSecrets = append(gotPullSecrets, ref.Name)
			}
			if !slices.Equal(gotPullSecrets, tc.wantPullSecrets) {
				t.Errorf("imagePullSecrets = %v, want %v", gotPullSecrets, tc.wantPullSecrets)
			}
			node, runtimeClass := "", ""
			if a := s.Affinity; a != nil {
				node = a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0].MatchFields[0].Values[0]
			}
			if s.RuntimeClassName != nil {
				runtimeClass = *s.RuntimeClassName
			}
			hardened := !tc.wantStripped
			for _, c := range slices.Concat(s.InitContainers, s.Containers) {
				if (c.SecurityContext.AllowPrivilegeEscalation != nil) != hardened {
					t.Errorf("%s allowPrivilegeEscalation set = %v, want %v", c.Name, !hardened, hardened)
				}
			}
			if (s.SecurityContext.SeccompProfile != nil) != hardened {
				t.Errorf("pod seccomp set = %v, want %v", !hardened, hardened)
			}
			if node != tc.wantNode || runtimeClass != tc.wantRuntime || !slices.Equal(s.Tolerations, tc.wantTol) ||
				(s.NodeSelector != nil) != tc.wantPool {
				t.Errorf("node %q runtime %q tolerations %v selector %v", node, runtimeClass, s.Tolerations, s.NodeSelector)
			}
		})
	}
}

// ParseRunPodConfig enforces the chart version contract, label/secret syntax, and prefix deny-lists.
func TestParseRunPodConfig(t *testing.T) {
	validEnv := func(overrides map[string]string) podlayout.EnvFunc {
		m := map[string]string{
			"POSEIDON_RUNNER_MODE":            runspec.RunnerModePod,
			"POSEIDON_RUN_POD_CONFIG_VERSION": podlayout.RunPodConfigVersion,
			"VESSEL_IMAGE":                    "example/org:1",
			"POSEIDON_PLATFORM_IMAGE":         "example/platform:1",
			"POSEIDON_RUN_GATEWAY_URL":        "http://poseidon-gateway:8080",
		}
		maps.Copy(m, overrides)
		return func(k string) string { return m[k] }
	}
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, tc := range []struct {
		name      string
		overrides map[string]string
		wantErr   string
		check     func(*testing.T, podlayout.RunPodConfig)
	}{
		{"minimal valid neutral config", nil, "", func(t *testing.T, c podlayout.RunPodConfig) {
			if c.EffectiveRunLabelKey() != podlayout.DefaultRunLabelKey || len(c.ExtraLabels) != 0 ||
				len(c.ImagePullSecrets) != 0 || len(c.SandboxRuntimeClasses) != 0 {
				t.Errorf("unexpected defaults: %+v", c)
			}
		}},
		{"full configured env with dedup", map[string]string{
			"POSEIDON_RUN_POD_LABELS":                  `{"team":"platform","example.com/log-export":"filelog"}`,
			"POSEIDON_RUN_POD_RUN_LABEL":               "poseidon.codes/run",
			"POSEIDON_RUN_POD_IMAGE_PULL_SECRETS":      " reg-a , reg-b , reg-a ",
			"POSEIDON_RUN_POD_SANDBOX_RUNTIME_CLASSES": " gvisor , kata , gvisor ",
			"POSEIDON_ORG_CA_CERT_KEYS":                "POSEIDON_CA_CERT_A,NOT_A_CA",
		}, "", func(t *testing.T, c podlayout.RunPodConfig) {
			if c.EffectiveRunLabelKey() != "poseidon.codes/run" ||
				!slices.Equal(c.ImagePullSecrets, []string{"reg-a", "reg-b"}) ||
				!slices.Equal(c.SandboxRuntimeClasses, []string{"gvisor", "kata"}) ||
				!slices.Equal(c.OrgCAKeys, []string{"POSEIDON_CA_CERT_A"}) ||
				c.ExtraLabels["team"] != "platform" {
				t.Errorf("parsed = %+v", c)
			}
		}},
		{"gateway log export reaches the runner", map[string]string{
			"OTEL_EXPORTER_OTLP_ENDPOINT": "http://collector:4317",
			"POSEIDON_LOG_CONSOLE":        "false",
		}, "", func(t *testing.T, c podlayout.RunPodConfig) {
			want := []corev1.EnvVar{
				{Name: "OTEL_EXPORTER_OTLP_ENDPOINT", Value: "http://collector:4317"},
				{Name: "POSEIDON_LOG_CONSOLE", Value: "false"},
			}
			if !slices.Equal(c.LogEnv, want) {
				t.Errorf("LogEnv = %+v, want %+v", c.LogEnv, want)
			}
		}},
		{"no log env without an endpoint", map[string]string{"POSEIDON_LOG_CONSOLE": "false"}, "", func(t *testing.T, c podlayout.RunPodConfig) {
			if len(c.LogEnv) != 0 {
				t.Errorf("LogEnv = %+v, want none", c.LogEnv)
			}
		}},
		{"missing version marker", map[string]string{"POSEIDON_RUN_POD_CONFIG_VERSION": ""}, "POSEIDON_RUN_POD_CONFIG_VERSION", nil},
		{"wrong version marker", map[string]string{"POSEIDON_RUN_POD_CONFIG_VERSION": "1"}, "POSEIDON_RUN_POD_CONFIG_VERSION", nil},
		{"missing required gateway URL", map[string]string{"POSEIDON_RUN_GATEWAY_URL": ""}, "POSEIDON_RUN_GATEWAY_URL", nil},
		{"extra label in poseidon.codes prefix", map[string]string{"POSEIDON_RUN_POD_LABELS": `{"poseidon.codes/vessel":"ves-a"}`}, "reserved", nil},
		{"extra label profile hijack", map[string]string{"POSEIDON_RUN_POD_LABELS": `{"poseidon.codes/profile":"triage"}`}, "reserved", nil},
		{"extra label in app.kubernetes.io prefix", map[string]string{"POSEIDON_RUN_POD_LABELS": `{"app.kubernetes.io/part-of":"poseidon"}`}, "reserved", nil},
		{"extra label collides with custom runLabelKey", map[string]string{"POSEIDON_RUN_POD_RUN_LABEL": "acme.io/run", "POSEIDON_RUN_POD_LABELS": `{"acme.io/run":"1"}`}, "reserved", nil},
		{"invalid extra label value", map[string]string{"POSEIDON_RUN_POD_LABELS": `{"team":"bad/value"}`}, "invalid label value", nil},
		{"malformed labels JSON", map[string]string{"POSEIDON_RUN_POD_LABELS": `{bad`}, "POSEIDON_RUN_POD_LABELS", nil},
		{"runLabelKey collides with vessel selector", map[string]string{"POSEIDON_RUN_POD_RUN_LABEL": "poseidon.codes/vessel"}, "collides", nil},
		{"runLabelKey collides with run-vessel", map[string]string{"POSEIDON_RUN_POD_RUN_LABEL": runspec.RunVesselLabel}, "collides", nil},
		{"runLabelKey in app.kubernetes.io prefix", map[string]string{"POSEIDON_RUN_POD_RUN_LABEL": "app.kubernetes.io/instance"}, "reserved prefix", nil},
		{"invalid pull secret DNS name", map[string]string{"POSEIDON_RUN_POD_IMAGE_PULL_SECRETS": "INVALID_SECRET"}, "invalid secret name", nil},
		{"valid platform mount image", map[string]string{"POSEIDON_PLATFORM_MOUNT": "image"}, "", nil},
		{"valid platform mount copy", map[string]string{"POSEIDON_PLATFORM_MOUNT": "copy"}, "", nil},
		{"invalid platform mount", map[string]string{"POSEIDON_PLATFORM_MOUNT": "img"}, "POSEIDON_PLATFORM_MOUNT", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := podlayout.ParseRunPodConfig(validEnv(tc.overrides), discard)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if tc.check != nil {
				tc.check(t, cfg)
			}
		})
	}
}

// In sidecar mode a start needs the vessel's live pod to have a runner; a sleeping vessel gets one on wake,
// and a vessel without a runner is told so.
func TestSidecarReady(t *testing.T) {
	vesselPod := func(containers ...string) *corev1.Pod {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "ves-a", Namespace: "sessions"},
			Status: corev1.PodStatus{Phase: corev1.PodRunning}}
		for _, c := range containers {
			p.Spec.Containers = append(p.Spec.Containers, corev1.Container{Name: c})
		}
		return p
	}
	leaving := vesselPod("agent")
	leaving.DeletionTimestamp, leaving.Finalizers = &metav1.Time{Time: time.Now()}, []string{"test"}
	for _, tc := range []struct {
		name    string
		pod     *corev1.Pod
		runner  bool
		refusal string
	}{
		{"asleep", nil, true, ""},
		{"awake with its runner", vesselPod("agent", "dind", "runner"), true, ""},
		{"awake without a runner", vesselPod("agent", "dind"), true, "this vessel's pod was started without a runner; sleep and wake it"},
		{"its pod going away", leaving, true, ""},
		{"a vessel without a runner", vesselPod("agent"), false, "this vessel has no runner"},
	} {
		objs := []client.Object{&poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "ves-a", Namespace: "sessions"},
			Spec: poseidonv1alpha1.VesselSpec{RunnerEnabled: tc.runner}}}
		if tc.pod != nil {
			objs = append(objs, tc.pod)
		}
		err := sidecarReady(k8stest.NewClient(objs...), "sessions")(
			context.Background(), "ves-a")
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != tc.refusal {
			t.Errorf("%s: refusal %q, want %q", tc.name, got, tc.refusal)
		}
	}
}
