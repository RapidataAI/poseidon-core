package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
	"github.com/RapidataAI/poseidon-core/pkg/podlayout"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

// The write-run sidecar (docs/design/write-access.md). It shares the session PVC
// with the agent at the same /data path — exactly the pattern the dind sidecar
// already uses — and does one thing: fetch an approved script from the gateway,
// execute it, stream the result back.
//
// Two properties of this container are the feature, not incidental detail, and
// both are enforced right here:
//
//  1. It alone mounts the poseidon-runner ServiceAccount token, the only bearer /runner/* accepts;
//     the agent's POSEIDON_AUTH_TOKEN and its default ServiceAccount token both fail there.
//
//  2. It gets a MINIMAL environment. It deliberately does NOT receive
//     buildEnvFrom's credential bundle — the read-only prod creds and shared
//     tokens every agent container carries. Its environment is a gateway URL and
//     its vessel name; everything a script needs arrives per-run in the
//     claim response and is gone when that process exits. Adding an envFrom here
//     would silently give every approved script standing access to whatever is in
//     that bundle, which is the mistake this comment exists to prevent.
const (
	runnerContainerName   = podlayout.RunnerContainerName
	runnerExecDirName     = podlayout.RunnerExecVolumeName
	runnerCAVolumeName    = podlayout.RunnerCAVolumeName
	runnerOrgCAVolumeName = podlayout.RunnerOrgCAVolumeName
	runnerTokenVolumeName = podlayout.RunnerTokenVolumeName
	gatewayURLEnvVar      = podlayout.GatewayURLEnvVar
)

// runnerSidecar builds the write-run sidecar for a vessel that opted in, or nil.
// It reuses the AGENT image on purpose: an approved repair script needs the same
// toolchain the agent used to write and dry-run it (mongosh, psql, kubectl,
// rabbitmqadmin), and pinning a second image would guarantee the two drift.
func runnerSidecar(vessel *poseidonv1alpha1.Vessel, gatewayURL string, connectors []runspec.Connector) *corev1.Container {
	if !vessel.Spec.RunnerEnabled || gatewayURL == "" {
		return nil
	}
	env := []corev1.EnvVar{
		{Name: "POSEIDON_VESSEL_NAME", Value: vessel.Name},
		{Name: gatewayURLEnvVar, Value: gatewayURL},
	}
	if len(connectors) > 0 {
		if raw, err := json.Marshal(connectors); err == nil {
			env = append(env, corev1.EnvVar{Name: runspec.RunnerConnectorsEnv, Value: string(raw)})
		}
	}
	// The sidecar has no chart template of its own, so its verbosity rides in from
	// the operator's environment rather than from a value.
	if lvl := os.Getenv(obs.LevelEnv); lvl != "" {
		env = append(env, corev1.EnvVar{Name: obs.LevelEnv, Value: lvl})
	}

	return &corev1.Container{
		Name:    runnerContainerName,
		Image:   vessel.Spec.Image,
		Command: []string{platformBinDir + "/poseidon-runner"},
		Env:     env,
		VolumeMounts: append([]corev1.VolumeMount{
			{Name: runnerExecDirName, MountPath: runspec.ExecDir},
			{Name: runnerTokenVolumeName, MountPath: path.Dir(runspec.RunnerTokenFile), ReadOnly: true},
		}, podlayout.ConnectorMounts(connectors)...),
		SecurityContext: podlayout.RestrictedSecurityContext(),
		Resources:       podlayout.RunnerResources(),
	}
}

// runnerGateway is where the runner dials the gateway: tls (the https ingress) in a pod that mounts the
// session CA, which poseidon-runner trusts alone for it; service otherwise.
type runnerGateway struct{ service, tls string }

// runnerOrgCA names the org-env Secret and the CA keys of it the runner trusts.
type runnerOrgCA struct {
	secret string
	keys   []string
}

// withRunnerPodSpec appends the write-run sidecar and its staging volume when the vessel opted in.
// Shares the session PVC at the agent's path so scripts see the agent's workspace.
func withRunnerPodSpec(
	spec *corev1.PodSpec, vessel *poseidonv1alpha1.Vessel, gw runnerGateway, orgCA runnerOrgCA, connectors []runspec.Connector,
) {
	c := runnerSidecar(vessel, gw.service, connectors)
	if c == nil {
		return
	}
	if podHasVolume(spec, sessionDataVolumeName) {
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{
			Name:      sessionDataVolumeName,
			MountPath: sessionDataMountPath,
		})
	}
	spec.Volumes = append(spec.Volumes, podlayout.RunnerExecVolume(), podlayout.RunnerTokenVolume())
	if tls := podVolume(spec, sessionTLSVolumeName); tls != nil && tls.Secret != nil {
		spec.Volumes = append(spec.Volumes, podlayout.RunnerCAVolume(tls.Secret.SecretName))
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{
			Name:      runnerCAVolumeName,
			MountPath: path.Dir(runspec.SessionCAFile),
			ReadOnly:  true,
		})
		if gw.tls != "" {
			for i := range c.Env {
				if c.Env[i].Name == gatewayURLEnvVar {
					c.Env[i].Value = gw.tls
				}
			}
		}
	}
	// A profile vessel's agent gets no org env, so its runner trusts no org CA either.
	if orgCA.secret != "" && len(orgCA.keys) > 0 && vessel.Spec.Profile == "" {
		spec.Volumes = append(spec.Volumes, podlayout.RunnerOrgCAVolume(orgCA.secret, orgCA.keys))
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{
			Name:      runnerOrgCAVolumeName,
			MountPath: runspec.OrgCADir,
			ReadOnly:  true,
		})
	}
	spec.Containers = append(spec.Containers, *c)
}

func podVolume(spec *corev1.PodSpec, name string) *corev1.Volume {
	for i := range spec.Volumes {
		if spec.Volumes[i].Name == name {
			return &spec.Volumes[i]
		}
	}
	return nil
}

// runPodHoldsDisk reports whether a run pod of vessel is not finished: it holds the ReadWriteOnce session
// disk, so a vessel pod created now could land on another node and never attach it.
func (r *VesselReconciler) runPodHoldsDisk(ctx context.Context, vessel *poseidonv1alpha1.Vessel) (bool, error) {
	var pods corev1.PodList
	if err := r.List(ctx, &pods, client.InNamespace(vessel.Namespace), client.MatchingLabels{
		appNameLabel: runspec.RunPodApp, runspec.RunVesselLabel: vessel.Name,
	}); err != nil {
		return false, fmt.Errorf("listing the vessel's run pods: %w", err)
	}
	for _, p := range pods.Items {
		if p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed {
			return true, nil
		}
	}
	return false, nil
}
