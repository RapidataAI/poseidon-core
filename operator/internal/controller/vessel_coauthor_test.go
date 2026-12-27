package controller

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

func vesselWithOwner(email string) *poseidonv1alpha1.Vessel {
	return &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "v", Namespace: "poseidon"},
		Spec:       poseidonv1alpha1.VesselSpec{OwnerEmail: email},
	}
}

func TestBuildCliPodInjectsVCSConfig(t *testing.T) {
	r := &VesselReconciler{Pod: VesselPodConfig{
		VCSHost:             "gitlab.example.com",
		VCSDefaultNamespace: "acme/platform",
	}}
	pod := r.buildCliPodFor(vesselWithOwner("riley@example.com"), "")
	env := map[string]string{}
	for _, e := range pod.Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	for k, want := range map[string]string{
		"POSEIDON_VCS_HOST":              "gitlab.example.com",
		"POSEIDON_VCS_DEFAULT_NAMESPACE": "acme/platform",
	} {
		if env[k] != want {
			t.Errorf("pod env %s = %q, want %q", k, env[k], want)
		}
	}
}
