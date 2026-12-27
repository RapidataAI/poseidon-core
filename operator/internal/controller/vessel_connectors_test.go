package controller

import (
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/podlayout"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

// The agent and the runner mount each configured connector ConfigMap read-only and optional,
// so a deployment without one still starts vessels.
func TestCliPodMountsTheConnectorConfigs(t *testing.T) {
	r := &VesselReconciler{
		Callbacks: VesselCallbackConfig{GatewayServiceURL: testGatewayURL},
		Pod: VesselPodConfig{
			Connectors: []runspec.Connector{
				{Name: "db", Binary: "/usr/local/bin/db-conn", ConfigMap: "db-connect", MountPath: "/etc/db-connect"},
				{Name: "analytics", Binary: "/usr/local/bin/analytics-conn", ConfigMap: "analytics-connect", MountPath: "/etc/analytics-connect"},
			},
		},
	}
	pod := r.buildCliPodFor(runnerVessel(true), "")
	for i, tc := range []struct{ cm, path string }{
		{"db-connect", "/etc/db-connect"},
		{"analytics-connect", "/etc/analytics-connect"},
	} {
		volName := podlayout.ConnectorVolumeName(i)
		vol := podVolume(&pod.Spec, volName)
		if vol == nil || vol.ConfigMap == nil || vol.ConfigMap.Name != tc.cm ||
			vol.ConfigMap.Optional == nil || !*vol.ConfigMap.Optional {
			t.Fatalf("%s volume = %+v, want optional ConfigMap %s", volName, vol, tc.cm)
		}
		checked := 0
		for _, c := range pod.Spec.Containers {
			if c.Name != pod.Spec.Containers[0].Name && c.Name != runnerContainerName {
				continue
			}
			checked++
			var found bool
			for _, m := range c.VolumeMounts {
				if m.Name == volName {
					found = m.MountPath == tc.path && m.ReadOnly
				}
			}
			if !found {
				t.Errorf("%s mounts = %+v, want %s read-only at %s", c.Name, c.VolumeMounts, volName, tc.path)
			}
		}
		if checked != 2 {
			t.Fatalf("checked %d containers, want the agent and the runner", checked)
		}
	}
}
