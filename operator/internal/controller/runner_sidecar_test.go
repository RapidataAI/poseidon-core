package controller

import (
	"context"
	"path"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

const testGatewayURL = "http://poseidon-gateway.poseidon.svc:8080"

func runnerVessel(enabled bool) *poseidonv1alpha1.Vessel {
	return &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "session-runner", Namespace: "poseidon"},
		Spec: poseidonv1alpha1.VesselSpec{
			Image:         "ghcr.io/example-org/poseidon-vessel:test",
			RunnerEnabled: enabled,
		},
	}
}

func findContainer(spec *corev1.PodSpec, name string) *corev1.Container {
	for i := range spec.Containers {
		if spec.Containers[i].Name == name {
			return &spec.Containers[i]
		}
	}
	return nil
}

// The runner holds no credentials at rest: an envFrom here would hand every
// approved script the shared credential bundle.
func TestRunnerSidecar(t *testing.T) {
	if runnerSidecar(runnerVessel(false), testGatewayURL, nil) != nil || runnerSidecar(runnerVessel(true), "", nil) != nil {
		t.Fatal("a sidecar needs both runnerEnabled and a gateway URL")
	}
	c := runnerSidecar(runnerVessel(true), testGatewayURL, nil)
	if len(c.Command) != 1 || !strings.HasSuffix(c.Command[0], "poseidon-runner") {
		t.Fatalf("runner command = %v, want the poseidon-runner binary", c.Command)
	}
	if c.Image != "ghcr.io/example-org/poseidon-vessel:test" {
		t.Fatalf("runner image = %q, want the vessel's agent image (shared toolchain)", c.Image)
	}
	if c.SecurityContext == nil || c.SecurityContext.AllowPrivilegeEscalation == nil || *c.SecurityContext.AllowPrivilegeEscalation {
		t.Fatal("the runner must not allow privilege escalation")
	}
	if len(c.EnvFrom) != 0 {
		t.Fatalf("the runner must have NO envFrom (found %d) — credentials arrive per-run in the claim response", len(c.EnvFrom))
	}
	allowed := map[string]bool{"POSEIDON_VESSEL_NAME": true, "POSEIDON_GATEWAY_URL": true, obs.LevelEnv: true}
	for _, e := range c.Env {
		if !allowed[e.Name] {
			t.Fatalf("unexpected env %q in the runner container; its environment must stay minimal", e.Name)
		}
	}

	// No chart template exists for the sidecar: the log level comes only from the operator's env.
	if e := findEnv(c.Env, obs.LevelEnv); e != nil {
		t.Fatalf("%s must be absent when the operator has none", obs.LevelEnv)
	}
	t.Setenv(obs.LevelEnv, "debug")
	if e := findEnv(runnerSidecar(runnerVessel(true), testGatewayURL, nil).Env, obs.LevelEnv); e == nil || e.Value != "debug" {
		t.Fatalf("%s = %v, want the operator's own level", obs.LevelEnv, e)
	}
}

func findEnv(env []corev1.EnvVar, name string) *corev1.EnvVar {
	for i := range env {
		if env[i].Name == name {
			return &env[i]
		}
	}
	return nil
}

// TestWithRunnerPodSpecSharesTheSessionVolume covers the "same pod, same PVC"
// goal: an approved script has to see the repo the agent cloned at the same path.
func TestWithRunnerPodSpecSharesTheSessionVolume(t *testing.T) {
	spec := &corev1.PodSpec{
		Containers: []corev1.Container{{Name: "agent"}},
		Volumes: []corev1.Volume{{
			Name:         sessionDataVolumeName,
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		}},
	}
	withRunnerPodSpec(spec, runnerVessel(true), runnerGateway{service: testGatewayURL}, runnerOrgCA{}, nil)

	c := findContainer(spec, runnerContainerName)
	if c == nil {
		t.Fatal("no runner container was appended")
	}
	if spec.Containers[0].Name != "agent" {
		t.Fatal("the agent must remain Containers[0] — callers index it")
	}
	var sawData, sawExec bool
	for _, m := range c.VolumeMounts {
		switch m.Name {
		case sessionDataVolumeName:
			sawData = true
			if m.MountPath != sessionDataMountPath {
				t.Fatalf("session volume mounted at %q, want %q so paths match the agent's",
					m.MountPath, sessionDataMountPath)
			}
		case runnerExecDirName:
			sawExec = true
		}
	}
	if !sawData {
		t.Fatal("the runner must share the session volume at the same path as the agent")
	}
	if !sawExec {
		t.Fatal("the runner needs its own exec tmpfs, which the agent cannot write")
	}

	// The staging volume must be memory-backed and bounded: the script is copied
	// somewhere the agent cannot reach between the hash check and exec.
	var exec *corev1.Volume
	for i := range spec.Volumes {
		if spec.Volumes[i].Name == runnerExecDirName {
			exec = &spec.Volumes[i]
		}
	}
	if exec == nil || exec.EmptyDir == nil {
		t.Fatal("the exec staging volume must be an emptyDir")
	}
	if exec.EmptyDir.Medium != corev1.StorageMediumMemory {
		t.Fatal("the exec staging volume must be memory-backed so no approved script persists")
	}
	if exec.EmptyDir.SizeLimit == nil {
		t.Fatal("the exec staging volume must be size-limited")
	}
}

// TestOnlyTheRunnerMountsTheRunnerToken: on the real pod builder, the poseidon-runner token is projected
// into the runner and no other container, a profile vessel included, and no container gets it as env.
func TestOnlyTheRunnerMountsTheRunnerToken(t *testing.T) {
	profiled := runnerVessel(true)
	profiled.Spec.Profile = "triage"
	cases := []struct {
		name   string
		vessel *poseidonv1alpha1.Vessel
		runner bool
	}{
		{name: "runner on", vessel: runnerVessel(true), runner: true},
		{name: "profile vessel", vessel: profiled, runner: true},
		{name: "runner off", vessel: runnerVessel(false)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.vessel.Status.AuthTokenSecret = "session-runner-auth"
			tc.vessel.Status.PVCName = "session-runner-data"
			pod := (&VesselReconciler{Callbacks: VesselCallbackConfig{GatewayServiceURL: testGatewayURL}}).buildCliPodFor(tc.vessel, "")

			vol := podVolume(&pod.Spec, runnerTokenVolumeName)
			if !tc.runner {
				if vol != nil || findContainer(&pod.Spec, runnerContainerName) != nil || podVolume(&pod.Spec, runnerExecDirName) != nil {
					t.Fatal("a vessel without the runner must get neither the sidecar nor its token")
				}
				return
			}
			if vol == nil || vol.Projected == nil || len(vol.Projected.Sources) != 1 {
				t.Fatalf("runner token volume = %+v, want one projected source", vol)
			}
			sa := vol.Projected.Sources[0].ServiceAccountToken
			if sa == nil || sa.Audience != runspec.RunnerTokenAudience || sa.ExpirationSeconds == nil ||
				*sa.ExpirationSeconds != 600 || path.Join(path.Dir(runspec.RunnerTokenFile), sa.Path) != runspec.RunnerTokenFile {
				t.Fatalf("runner token projection = %+v, want %s for 600s at %s", sa, runspec.RunnerTokenAudience, runspec.RunnerTokenFile)
			}
			if pod.Spec.ServiceAccountName != runspec.VesselServiceAccount {
				t.Fatalf("pod runs as %q, but the gateway accepts tokens of %q", pod.Spec.ServiceAccountName, runspec.VesselServiceAccount)
			}
			containers := append(append([]corev1.Container{}, pod.Spec.InitContainers...), pod.Spec.Containers...)
			for _, c := range containers {
				mounted := false
				for _, m := range c.VolumeMounts {
					mounted = mounted || m.Name == runnerTokenVolumeName
				}
				if mounted != (c.Name == runnerContainerName) {
					t.Errorf("container %q mounts the runner token: %v", c.Name, mounted)
				}
				for _, e := range c.Env {
					if e.Name == "POSEIDON_RUNNER_TOKEN" || (c.Name == runnerContainerName && e.Name == "POSEIDON_AUTH_TOKEN") {
						t.Errorf("container %q carries %s", c.Name, e.Name)
					}
				}
			}
		})
	}
}

// TestWithRunnerPodSpecTrustsTheInternalCA: a script must verify
// *.example.internal like the agent shell does, from ca.crt alone — the
// session's leaf key stays out of the runner.
func TestWithRunnerPodSpecTrustsTheInternalCA(t *testing.T) {
	optional := true
	spec := &corev1.PodSpec{
		Containers: []corev1.Container{{Name: "agent"}},
		Volumes: []corev1.Volume{{
			Name: sessionTLSVolumeName,
			VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
				SecretName: "session-runner-tls",
				Optional:   &optional,
			}},
		}},
	}
	withRunnerPodSpec(spec, runnerVessel(true), runnerGateway{service: testGatewayURL}, runnerOrgCA{}, nil)

	c := findContainer(spec, runnerContainerName)
	var mount *corev1.VolumeMount
	for i := range c.VolumeMounts {
		if c.VolumeMounts[i].Name == sessionTLSVolumeName {
			t.Fatal("the runner must not mount the whole session-tls Secret — it carries the leaf key")
		}
		if c.VolumeMounts[i].Name == runnerCAVolumeName {
			mount = &c.VolumeMounts[i]
		}
	}
	if mount == nil {
		t.Fatal("the runner must mount the internal CA when the pod has a session-tls Secret")
	}
	if mount.MountPath+"/ca.crt" != runspec.SessionCAFile || !mount.ReadOnly {
		t.Fatalf("CA mount = %+v, want read-only at the directory of %s", mount, runspec.SessionCAFile)
	}

	vol := podVolume(spec, runnerCAVolumeName)
	if vol == nil || vol.Secret == nil {
		t.Fatal("the runner CA volume must be a Secret volume")
	}
	if vol.Secret.SecretName != "session-runner-tls" {
		t.Fatalf("runner CA secret = %q, want the pod's session-tls Secret", vol.Secret.SecretName)
	}
	if vol.Secret.Optional == nil || !*vol.Secret.Optional {
		t.Fatal("the runner CA volume must be optional — cert-manager writes the Secret asynchronously")
	}
	if len(vol.Secret.Items) != 1 || vol.Secret.Items[0].Key != "ca.crt" || vol.Secret.Items[0].Path != "ca.crt" {
		t.Fatalf("runner CA items = %+v, want only ca.crt", vol.Secret.Items)
	}

	bare := &corev1.PodSpec{Containers: []corev1.Container{{Name: "agent"}}}
	withRunnerPodSpec(bare, runnerVessel(true), runnerGateway{service: testGatewayURL}, runnerOrgCA{}, nil)
	if podVolume(bare, runnerCAVolumeName) != nil {
		t.Fatal("no session-tls Secret in the pod means no runner CA volume")
	}
}

// TestWithRunnerPodSpecOrgCAs: the runner gets the org-env Secret's CA keys as a read-only
// volume and nothing else of that Secret.
func TestWithRunnerPodSpecOrgCAs(t *testing.T) {
	keys := []string{"POSEIDON_CA_CERT_PROD", "POSEIDON_CA_CERT_TEST"}
	profiled := runnerVessel(true)
	profiled.Spec.Profile = "triage"
	cases := []struct {
		name   string
		vessel *poseidonv1alpha1.Vessel
		orgCA  runnerOrgCA
		want   []string
	}{
		{name: "no org-env Secret", vessel: runnerVessel(true), orgCA: runnerOrgCA{keys: keys}},
		{name: "no CA keys", vessel: runnerVessel(true), orgCA: runnerOrgCA{secret: "poseidon-org-env"}},
		{name: "profile vessel", vessel: profiled, orgCA: runnerOrgCA{secret: "poseidon-org-env", keys: keys}},
		{name: "CA keys projected", vessel: runnerVessel(true), orgCA: runnerOrgCA{secret: "poseidon-org-env", keys: keys}, want: keys},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := &corev1.PodSpec{Containers: []corev1.Container{{Name: "agent"}}}
			withRunnerPodSpec(spec, tc.vessel, runnerGateway{service: testGatewayURL}, tc.orgCA, nil)
			c := findContainer(spec, runnerContainerName)
			if len(c.EnvFrom) != 0 {
				t.Fatalf("the runner must never envFrom a Secret: %+v", c.EnvFrom)
			}
			if len(spec.Containers[0].VolumeMounts) != 0 {
				t.Fatalf("the agent container must not gain a mount: %+v", spec.Containers[0].VolumeMounts)
			}
			vol := podVolume(spec, runnerOrgCAVolumeName)
			var mount *corev1.VolumeMount
			for i := range c.VolumeMounts {
				if c.VolumeMounts[i].Name == runnerOrgCAVolumeName {
					mount = &c.VolumeMounts[i]
				}
			}
			if tc.want == nil {
				if vol != nil || mount != nil {
					t.Fatalf("want no org CA volume, got %+v / %+v", vol, mount)
				}
				return
			}
			if mount == nil || mount.MountPath != runspec.OrgCADir || !mount.ReadOnly {
				t.Fatalf("org CA mount = %+v, want read-only at %s", mount, runspec.OrgCADir)
			}
			if vol == nil || vol.Secret == nil || vol.Secret.SecretName != tc.orgCA.secret {
				t.Fatalf("org CA volume = %+v, want a Secret volume of %s", vol, tc.orgCA.secret)
			}
			if vol.Secret.Optional == nil || !*vol.Secret.Optional {
				t.Fatal("the org CA volume must be optional: a missing key must not stop the pod")
			}
			var got []string
			for _, it := range vol.Secret.Items {
				if it.Path != it.Key {
					t.Errorf("item %+v must land at its key's name", it)
				}
				got = append(got, it.Key)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("projected keys = %v, want exactly %v", got, tc.want)
			}
		})
	}
}

// TestWithRunnerPodSpecGatewayURL: the runner dials the https ingress only where it can verify it.
func TestWithRunnerPodSpecGatewayURL(t *testing.T) {
	const ingress = "https://poseidon.example.internal"
	optional := true
	sessionTLS := corev1.Volume{Name: sessionTLSVolumeName, VolumeSource: corev1.VolumeSource{
		Secret: &corev1.SecretVolumeSource{SecretName: "session-runner-tls", Optional: &optional},
	}}
	cases := []struct {
		name       string
		tls        string
		sessionTLS bool
		want       string
	}{
		{name: "no ingress set", sessionTLS: true, want: testGatewayURL},
		{name: "ingress with the session CA", tls: ingress, sessionTLS: true, want: ingress},
		{name: "ingress without the session CA", tls: ingress, want: testGatewayURL},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := &corev1.PodSpec{Containers: []corev1.Container{{Name: "agent"}}}
			if tc.sessionTLS {
				spec.Volumes = append(spec.Volumes, sessionTLS)
			}
			withRunnerPodSpec(spec, runnerVessel(true), runnerGateway{service: testGatewayURL, tls: tc.tls}, runnerOrgCA{}, nil)
			if e := findEnv(findContainer(spec, runnerContainerName).Env, gatewayURLEnvVar); e == nil || e.Value != tc.want {
				t.Fatalf("%s = %+v, want %q", gatewayURLEnvVar, e, tc.want)
			}
			if spec.Containers[0].Env != nil {
				t.Fatalf("the agent's environment must not change: %+v", spec.Containers[0].Env)
			}
		})
	}
}

// A vessel pod waits while a run pod of that vessel is not finished; another vessel's or a finished one
// holds nothing.
func TestRunPodHoldsDisk(t *testing.T) {
	runPod := func(name, vessel string, phase corev1.PodPhase) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "poseidon", Labels: map[string]string{
			appNameLabel: runspec.RunPodApp, runspec.RunVesselLabel: vessel}}, Status: corev1.PodStatus{Phase: phase}}
	}
	for _, tc := range []struct {
		name string
		pods []client.Object
		want bool
	}{
		{"no run pod", nil, false},
		{"its run pod pending", []client.Object{runPod("run-1-1", "session-runner", corev1.PodPending)}, true},
		{"its run pod running", []client.Object{runPod("run-1-1", "session-runner", corev1.PodRunning)}, true},
		{"its run pod finished", []client.Object{runPod("run-1-1", "session-runner", corev1.PodSucceeded)}, false},
		{"another vessel's run pod", []client.Object{runPod("run-2-1", "session-other", corev1.PodRunning)}, false},
	} {
		r := &VesselReconciler{Client: k8stest.NewClient(tc.pods...)}
		if got, err := r.runPodHoldsDisk(context.Background(), runnerVessel(true)); err != nil || got != tc.want {
			t.Errorf("%s: held = %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
}
