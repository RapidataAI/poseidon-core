package controller

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func TestAgentResourceRequests(t *testing.T) {
	tests := []struct {
		name, env, value string
		res              corev1.ResourceName
		want             string
	}{
		{"cpu unset", "POSEIDON_AGENT_CPU_REQUEST", "", corev1.ResourceCPU, defaultAgentCPURequest},
		{"cpu garbage", "POSEIDON_AGENT_CPU_REQUEST", "not-a-quantity", corev1.ResourceCPU, defaultAgentCPURequest},
		{"cpu override", "POSEIDON_AGENT_CPU_REQUEST", "750m", corev1.ResourceCPU, "750m"},
		{"memory unset", "POSEIDON_AGENT_MEMORY_REQUEST", "", corev1.ResourceMemory, defaultAgentMemoryRequest},
		{"memory garbage", "POSEIDON_AGENT_MEMORY_REQUEST", "lots", corev1.ResourceMemory, defaultAgentMemoryRequest},
		{"memory override", "POSEIDON_AGENT_MEMORY_REQUEST", "3Gi", corev1.ResourceMemory, "3Gi"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("POSEIDON_AGENT_CPU_REQUEST", "")
			t.Setenv("POSEIDON_AGENT_MEMORY_REQUEST", "")
			t.Setenv(tt.env, tt.value)
			got := agentResources().Requests[tt.res]
			if want := resource.MustParse(tt.want); got.Cmp(want) != 0 {
				t.Fatalf("request %s = %s, want %s", tt.res, got.String(), want.String())
			}
		})
	}
}
