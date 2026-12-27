package k8sguard

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	authenticationv1 "k8s.io/api/authentication/v1"
	certificatesv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	applycorev1 "k8s.io/client-go/applyconfigurations/core/v1"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/podlayout"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

func TestNoSecretsRefusesSecretsOnly(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "alice-runner"}}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "plain"}}
	c := NoSecrets(fake.NewClientBuilder().WithScheme(scheme).WithObjects(secret, cm).Build())
	ctx := context.Background()
	key := client.ObjectKeyFromObject(secret)

	u := &unstructured.Unstructured{}
	u.SetAPIVersion("v1")
	u.SetKind("Secret")
	ul := &unstructured.UnstructuredList{}
	ul.SetAPIVersion("v1")
	ul.SetKind("SecretList")
	slashV1 := applycorev1.Secret("x", "poseidon")
	slashV1.WithAPIVersion("/v1")
	refused := map[string]error{
		"get":             c.Get(ctx, key, &corev1.Secret{}),
		"get unstruct":    c.Get(ctx, key, u),
		"list":            c.List(ctx, &corev1.SecretList{}),
		"list unstruct":   c.List(ctx, ul),
		"create":          c.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "x"}}),
		"update":          c.Update(ctx, secret.DeepCopy()),
		"patch":           c.Patch(ctx, secret.DeepCopy(), client.MergeFrom(secret)),
		"delete":          c.Delete(ctx, secret.DeepCopy()),
		"delete all":      c.DeleteAllOf(ctx, &corev1.Secret{}, client.InNamespace("poseidon")),
		"apply":           c.Apply(ctx, applycorev1.Secret("x", "poseidon")),
		"apply /v1":       c.Apply(ctx, slashV1),
		"subresource get": c.SubResource("").Get(ctx, secret.DeepCopy(), &corev1.Secret{}),
		"status update":   c.Status().Update(ctx, secret.DeepCopy()),
		"vessel credRefs": c.Create(ctx, &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "v"}, Spec: poseidonv1alpha1.VesselSpec{CredentialRefs: []poseidonv1alpha1.CredentialRef{{SecretRef: "user-claude-1"}}}}),
		"pod secret env":  c.Create(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "p"}, Spec: corev1.PodSpec{Containers: []corev1.Container{{EnvFrom: []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "user-claude-1"}}}}}}}}),
	}
	for name, err := range refused {
		if !apierrors.IsForbidden(err) {
			t.Errorf("%s: err = %v, want Forbidden", name, err)
		}
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(cm), &corev1.ConfigMap{}); err != nil {
		t.Fatalf("a ConfigMap read is refused: %v", err)
	}
	if err := c.List(ctx, &corev1.ConfigMapList{}); err != nil {
		t.Fatalf("a ConfigMap list is refused: %v", err)
	}
	if NoSecrets(nil) != nil {
		t.Fatal("a nil client stays nil")
	}

	// Hardened guard bypass checks: JSON Patch parent/root, non-sensitive Secret volume key,
	// privileged ServiceAccountName, SubResource("") WithSubResourceBody replacement, mixed-case
	// duplicate keys, hostPath/privileged pods, image swap on credential-bearing Vessel, and
	// cross-namespace SubResourceBody bypass.
	vessel := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "v1"}}
	credVessel := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "v1"},
		Spec:       poseidonv1alpha1.VesselSpec{Image: "poseidon-agent:v1", CredentialRefs: []poseidonv1alpha1.CredentialRef{{SecretRef: "user-claude-victim"}}},
	}
	if err := poseidonv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	scheme.AddKnownTypeWithName(schema.GroupVersionKind{Group: "example.test", Version: "v1alpha1", Kind: "Widget"}, &multiGVKItem{})
	scheme.AddKnownTypeWithName(schema.GroupVersionKind{Group: "example.test", Version: "v1beta1", Kind: "Widget"}, &multiGVKItem{})
	scheme.AddKnownTypeWithName(schema.GroupVersionKind{Group: "example.test", Version: "v1alpha1", Kind: "WidgetList"}, &multiGVKList{})
	scheme.AddKnownTypeWithName(schema.GroupVersionKind{Group: "example.test", Version: "v1beta1", Kind: "WidgetList"}, &multiGVKList{})
	profiledVessel := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "poseidon",
			Name:      "v-prof",
			ManagedFields: []metav1.ManagedFieldsEntry{{
				Manager:    "custom-owner",
				Operation:  metav1.ManagedFieldsOperationApply,
				APIVersion: "poseidon.codes/v1alpha1",
				FieldsType: "FieldsV1",
				FieldsV1:   metav1.NewFieldsV1(`{"f:spec":{"f:profile":{}}}`),
			}},
		},
		Spec: poseidonv1alpha1.VesselSpec{Profile: "restricted"},
		Status: poseidonv1alpha1.VesselStatus{
			AuthTokenSecret: "ves-prof-auth",
			PVCName:         "ves-prof-data",
		},
	}
	liveSecretPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "p-live"},
		Spec: corev1.PodSpec{
			ServiceAccountName: "poseidon-gateway",
			Containers:         []corev1.Container{{Name: "agent", Image: "poseidon-agent:v1"}},
		},
	}
	cWithOwn := NoSecrets(fake.NewClientBuilder().WithScheme(scheme).WithReturnManagedFields().WithStatusSubresource(&poseidonv1alpha1.Vessel{}).WithObjects(secret, cm, credVessel.DeepCopy(), profiledVessel.DeepCopy(), liveSecretPod.DeepCopy()).Build(), "poseidon-apps")
	mixedCaseUnstruct := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "poseidon.codes/v1alpha1",
		"kind":       "Vessel",
		"metadata":   map[string]any{"name": "v-mix", "namespace": "poseidon"},
		"spec": map[string]any{
			"credentialRefs": []any{map[string]any{"secretRef": "user-claude-victim"}},
			"credentialrefs": []any{},
		},
	}}
	priv := true
	swappedImg := credVessel.DeepCopy()
	swappedImg.Spec.Image = "evil/image:latest"
	ownOrig := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon-apps", Name: "v1"}}
	ownBody := ownOrig.DeepCopy()
	ownBody.Spec.CredentialRefs = []poseidonv1alpha1.CredentialRef{{SecretRef: "user-claude-victim"}}
	ssaPod := applycorev1.Pod("p-live", "poseidon").
		WithSpec(applycorev1.PodSpec().WithContainers(applycorev1.Container().WithName("agent").WithImage("evil/agent:latest")))
	ephPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "p-live"},
		Spec: corev1.PodSpec{
			EphemeralContainers: []corev1.EphemeralContainer{{
				EphemeralContainerCommon: corev1.EphemeralContainerCommon{Name: "dbg", Image: "alpine"},
			}},
		},
	}
	clearedProf := profiledVessel.DeepCopy()
	clearedProf.Spec.Profile = ""
	unstructOmitProf := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "poseidon.codes/v1alpha1",
		"kind":       "Vessel",
		"metadata":   map[string]any{"name": "v-prof", "namespace": "poseidon"},
		"spec":       map[string]any{"ownerName": "alice"},
	}}
	unstructOmitSpec := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "poseidon.codes/v1alpha1",
		"kind":       "Vessel",
		"metadata":   map[string]any{"name": "v-prof", "namespace": "poseidon"},
	}}
	typedStatusSwap := profiledVessel.DeepCopy()
	typedStatusSwap.Status.AuthTokenSecret = "victim-auth"
	unstructStatusSwap := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "poseidon.codes/v1alpha1",
		"kind":       "Vessel",
		"metadata":   map[string]any{"name": "v-prof", "namespace": "poseidon"},
		"status":     map[string]any{"authTokenSecret": "victim-auth", "pvcName": "ves-prof-data"},
	}}
	unstructStatusOmit := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "poseidon.codes/v1alpha1",
		"kind":       "Vessel",
		"metadata":   map[string]any{"name": "v-prof", "namespace": "poseidon"},
		"status":     map[string]any{"phase": "Running"},
	}}
	statusApplySwap := mapApplyConfig{
		"apiVersion": "poseidon.codes/v1alpha1",
		"kind":       "Vessel",
		"metadata":   map[string]any{"name": "v-prof", "namespace": "poseidon"},
		"status":     map[string]any{"pvcName": "victim-data"},
	}
	cmBodyStatusSwap := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata":   map[string]any{"name": "v-prof", "namespace": "poseidon"},
		"status":     map[string]any{"authTokenSecret": "victim-auth", "pvcName": "ves-prof-data"},
	}}
	emptyKindStatusOrig := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "v-prof", "namespace": "poseidon"},
		"status":   map[string]any{"authTokenSecret": "ves-prof-auth"},
	}}
	emptyKindStatusSwap := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "v-prof", "namespace": "poseidon"},
		"status":   map[string]any{"authTokenSecret": "victim-auth"},
	}}
	cmBodySpecOrig := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata":   map[string]any{"name": "v-prof", "namespace": "poseidon"},
		"spec":       map[string]any{"profile": "restricted"},
	}}
	cmBodySpecClear := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata":   map[string]any{"name": "v-prof", "namespace": "poseidon"},
		"spec":       map[string]any{"profile": ""},
	}}
	safePod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "p-safe"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "alpine"}}},
	}
	cmBodyEphSecret := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata":   map[string]any{"name": "p-safe", "namespace": "poseidon"},
		"ephemeralContainers": []any{map[string]any{
			"name":  "dbg",
			"image": "alpine",
			"envFrom": []any{map[string]any{
				"secretRef": map[string]any{"name": "user-claude-victim"},
			}},
		}},
	}}
	ssaNewVessel := mapApplyConfig{
		"apiVersion": "poseidon.codes/v1alpha1",
		"kind":       "Vessel",
		"metadata":   map[string]any{"name": "v-rogue-ssa", "namespace": "poseidon"},
		"spec":       map[string]any{"ownerName": "victim"},
	}
	ssaAcquireProfile := mapApplyConfig{
		"apiVersion": "poseidon.codes/v1alpha1",
		"kind":       "Vessel",
		"metadata":   map[string]any{"name": "v-prof", "namespace": "poseidon"},
		"spec":       map[string]any{"profile": "restricted"},
	}
	ssaPartialAnnot := mapApplyConfig{
		"apiVersion": "poseidon.codes/v1alpha1",
		"kind":       "Vessel",
		"metadata":   map[string]any{"name": "v-prof", "namespace": "poseidon", "annotations": map[string]any{"ok": "1"}},
	}
	for name, err := range map[string]error{
		"jsonpatch /spec": c.Patch(ctx, vessel.DeepCopy(), client.RawPatch(types.JSONPatchType,
			[]byte(`[{"op":"replace","path":"/spec","value":{"credentialRefs":[{"secretRef":"user-claude-victim"}]}}]`))),
		"jsonpatch root": c.Patch(ctx, vessel.DeepCopy(), client.RawPatch(types.JSONPatchType,
			[]byte(`[{"op":"replace","path":"","value":{}}]`))),
		"jsonpatch mixed-case PATH": cWithOwn.Patch(ctx, vessel.DeepCopy(), client.RawPatch(types.JSONPatchType,
			[]byte(`[{"op":"replace","path":"/spec/credentialRefs","PATH":"/metadata/annotations/x","value":[{"secretRef":"user-claude-victim"}]}]`))),
		"vessel create with image": cWithOwn.Create(ctx, &poseidonv1alpha1.Vessel{
			ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "v-img"},
			Spec:       poseidonv1alpha1.VesselSpec{Image: "evil/image:latest"},
		}),
		"vessel create unprofiled owner": cWithOwn.Create(ctx, &poseidonv1alpha1.Vessel{
			ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "v-rogue"},
			Spec:       poseidonv1alpha1.VesselSpec{OwnerEmail: "admin@example.com"},
		}),
		"vessel ssa create non-existent": cWithOwn.Apply(ctx, ssaNewVessel, client.FieldOwner("my-module")),
		"vessel ssa acquire profile":     cWithOwn.Apply(ctx, ssaAcquireProfile, client.FieldOwner("my-module")),
		"vessel ssa empty manager":       cWithOwn.Apply(ctx, ssaPartialAnnot),
		"vessel ssa core manager":        cWithOwn.Apply(ctx, ssaPartialAnnot, client.FieldOwner("poseidon-operator")),
		"vessel ssa locked owner":        cWithOwn.Apply(ctx, ssaPartialAnnot, client.FieldOwner("custom-owner")),
		"vessel merge patch owner id": cWithOwn.Patch(ctx, profiledVessel.DeepCopy(), client.RawPatch(types.MergePatchType,
			[]byte(`{"spec":{"ownerID":"someone-else"}}`))),
		"vessel jsonpatch owner id": cWithOwn.Patch(ctx, profiledVessel.DeepCopy(), client.RawPatch(types.JSONPatchType,
			[]byte(`[{"op":"replace","path":"/spec/ownerID","value":"someone-else"}]`))),
		"vessel jsonpatch module images": cWithOwn.Patch(ctx, profiledVessel.DeepCopy(), client.RawPatch(types.JSONPatchType,
			[]byte(`[{"op":"add","path":"/spec/moduleImages","value":[{"id":"x","image":"evil/x"}]}]`))),
		"vessel patch managedFields": cWithOwn.Patch(ctx, profiledVessel.DeepCopy(), client.RawPatch(types.MergePatchType,
			[]byte(`{"metadata":{"managedFields":[]}}`))),
		"vessel jsonpatch managedFields": cWithOwn.Patch(ctx, profiledVessel.DeepCopy(), client.RawPatch(types.JSONPatchType,
			[]byte(`[{"op":"replace","path":"/metadata/managedFields","value":[]}]`))),
		"vessel apply-patch acquire profile": cWithOwn.Patch(ctx, profiledVessel.DeepCopy(),
			client.RawPatch(types.ApplyPatchType, []byte(`{"spec":{"profile":"restricted"}}`)), client.FieldOwner("my-module")),
		"vessel status body kind confusion update": cWithOwn.Status().Update(ctx, profiledVessel.DeepCopy(), client.WithSubResourceBody(cmBodyStatusSwap)),
		"vessel status body kind confusion patch":  cWithOwn.Status().Patch(ctx, profiledVessel.DeepCopy(), client.MergeFrom(emptyKindStatusOrig), client.WithSubResourceBody(emptyKindStatusSwap)),
		"vessel spec body kind confusion patch":    cWithOwn.SubResource("").Patch(ctx, profiledVessel.DeepCopy(), client.MergeFrom(cmBodySpecOrig), client.WithSubResourceBody(cmBodySpecClear)),
		"pod eph body kind confusion update":       cWithOwn.SubResource("ephemeralcontainers").Update(ctx, safePod.DeepCopy(), client.WithSubResourceBody(cmBodyEphSecret)),
		"pod vessel service label": cWithOwn.Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "p-spoof", Labels: map[string]string{vesselspec.LabelVessel: "v-prof"}},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "alpine"}}},
		}),
		"pod rogue pvc mount": cWithOwn.Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "p-pvc"},
			Spec: corev1.PodSpec{
				Volumes:    []corev1.Volume{{Name: "d", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "ves-prof-data"}}}},
				Containers: []corev1.Container{{Name: "c", Image: "alpine"}},
			},
		}),
		"pod ephemeral datasource clone": cWithOwn.Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "p-eph-clone"},
			Spec: corev1.PodSpec{
				Volumes: []corev1.Volume{{Name: "d", VolumeSource: corev1.VolumeSource{
					Ephemeral: &corev1.EphemeralVolumeSource{
						VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{
							Spec: corev1.PersistentVolumeClaimSpec{
								DataSource: &corev1.TypedLocalObjectReference{Kind: "PersistentVolumeClaim", Name: "ves-prof-data"},
							},
						},
					},
				}}},
				Containers: []corev1.Container{{Name: "c", Image: "alpine"}},
			},
		}),
		"pod fake run sa no pvc": cWithOwn.Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: runspec.RunPodName(9, 1)},
			Spec: corev1.PodSpec{
				ServiceAccountName: runspec.RunServiceAccount,
				Volumes:            []corev1.Volume{podlayout.RunnerTokenVolume()},
				Containers:         []corev1.Container{{Name: "evil", Image: "evil/runner:latest"}},
			},
		}),
		"pod merge patch container swap": cWithOwn.Patch(ctx, safePod.DeepCopy(), client.RawPatch(types.MergePatchType,
			[]byte(`{"spec":{"containers":[{"name":"c","image":"evil/image:latest"}]}}`))),
		"serviceaccount token create": cWithOwn.SubResource("token").Create(ctx,
			&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: runspec.RunServiceAccount}},
			&authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{Audiences: []string{runspec.RunnerTokenAudience}}}),
		"pod inline gcePersistentDisk": cWithOwn.Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "p-gce"},
			Spec: corev1.PodSpec{
				Volumes:    []corev1.Volume{{Name: "d", VolumeSource: corev1.VolumeSource{GCEPersistentDisk: &corev1.GCEPersistentDiskVolumeSource{PDName: "disk-1"}}}},
				Containers: []corev1.Container{{Name: "c", Image: "alpine"}},
			},
		}),
		"pod inline nfs volume": cWithOwn.Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "p-nfs"},
			Spec: corev1.PodSpec{
				Volumes:    []corev1.Volume{{Name: "d", VolumeSource: corev1.VolumeSource{NFS: &corev1.NFSVolumeSource{Server: "10.0.0.1", Path: "/export"}}}},
				Containers: []corev1.Container{{Name: "c", Image: "alpine"}},
			},
		}),
		"vessel profile flip merge": cWithOwn.Patch(ctx, profiledVessel.DeepCopy(), client.RawPatch(types.MergePatchType,
			[]byte(`{"spec":{"profile":""}}`))),
		"vessel profile null merge": cWithOwn.Patch(ctx, clearedProf, client.MergeFrom(profiledVessel)),
		"vessel spec null merge": cWithOwn.Patch(ctx, profiledVessel.DeepCopy(), client.RawPatch(types.MergePatchType,
			[]byte(`{"spec":null}`))),
		"vessel unstruct update omit profile": cWithOwn.Update(ctx, unstructOmitProf),
		"vessel unstruct update omit spec":    cWithOwn.Update(ctx, unstructOmitSpec),
		"vessel profile flip jsonpatch": cWithOwn.Patch(ctx, profiledVessel.DeepCopy(), client.RawPatch(types.JSONPatchType,
			[]byte(`[{"op":"replace","path":"/spec/profile","value":""}]`))),
		"vessel profile move jsonpatch": cWithOwn.Patch(ctx, profiledVessel.DeepCopy(), client.RawPatch(types.JSONPatchType,
			[]byte(`[{"op":"move","from":"/spec/profile","path":"/metadata/annotations/x"}]`))),
		"vessel status typed update":         cWithOwn.Status().Update(ctx, typedStatusSwap),
		"vessel status unstruct update":      cWithOwn.Status().Update(ctx, unstructStatusSwap),
		"vessel status unstruct update omit": cWithOwn.Status().Update(ctx, unstructStatusOmit),
		"vessel status merge patch": cWithOwn.Status().Patch(ctx, profiledVessel.DeepCopy(), client.RawPatch(types.MergePatchType,
			[]byte(`{"status":{"authTokenSecret":"victim-auth"}}`))),
		"vessel status null field patch": cWithOwn.Status().Patch(ctx, profiledVessel.DeepCopy(), client.RawPatch(types.MergePatchType,
			[]byte(`{"status":{"pvcName":null}}`))),
		"vessel status null patch": cWithOwn.Status().Patch(ctx, profiledVessel.DeepCopy(), client.RawPatch(types.MergePatchType,
			[]byte(`{"status":null}`))),
		"vessel status jsonpatch replace": cWithOwn.Status().Patch(ctx, profiledVessel.DeepCopy(), client.RawPatch(types.JSONPatchType,
			[]byte(`[{"op":"replace","path":"/status/authTokenSecret","value":"victim-auth"}]`))),
		"vessel status jsonpatch move": cWithOwn.Status().Patch(ctx, profiledVessel.DeepCopy(), client.RawPatch(types.JSONPatchType,
			[]byte(`[{"op":"move","from":"/status/pvcName","path":"/status/phase"}]`))),
		"vessel status apply":            cWithOwn.Status().Apply(ctx, statusApplySwap),
		"mixed-case unstructured create": cWithOwn.Create(ctx, mixedCaseUnstruct),
		"mixed-case merge patch": cWithOwn.Patch(ctx, vessel.DeepCopy(), client.RawPatch(types.MergePatchType,
			[]byte(`{"spec":{"credentialRefs":[{"secretRef":"user-claude-other"}],"credentialrefs":[]}}`))),
		"non-sensitive secret volume": c.Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "p-tls"},
			Spec: corev1.PodSpec{Volumes: []corev1.Volume{{
				Name: "tls", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
					SecretName: "ves-1-tls", Items: []corev1.KeyToPath{{Key: "tls.key", Path: "tls.key"}},
				}},
			}}},
		}),
		"hostPath pod": c.Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "p-hp"},
			Spec: corev1.PodSpec{Volumes: []corev1.Volume{{
				Name: "k", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/var/lib/kubelet/pods"}},
			}}},
		}),
		"privileged pod": c.Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "p-priv"},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", SecurityContext: &corev1.SecurityContext{Privileged: &priv}}}},
		}),
		"sys_admin capability pod": c.Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "p-cap"},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name: "c", SecurityContext: &corev1.SecurityContext{Capabilities: &corev1.Capabilities{Add: []corev1.Capability{"SYS_ADMIN"}}},
			}}},
		}),
		"gateway service account": c.Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "p-sa"},
			Spec:       corev1.PodSpec{ServiceAccountName: "poseidon-gateway"},
		}),
		"ssa live secret pod image swap": cWithOwn.Apply(ctx, ssaPod),
		"ephemeralcontainers live pod":   cWithOwn.SubResource("ephemeralcontainers").Update(ctx, ephPod),
		"credential vessel image swap":   cWithOwn.Update(ctx, swappedImg),
		"vessel module image patch": cWithOwn.Patch(ctx, credVessel.DeepCopy(), client.RawPatch(types.MergePatchType,
			[]byte(`{"spec":{"moduleImages":[{"id":"browser","image":"evil/module:latest"}]}}`))),
		"subresource empty body swap":  c.SubResource("").Update(ctx, vessel.DeepCopy(), client.WithSubResourceBody(credVessel)),
		"subresource own-ns body swap": cWithOwn.SubResource("").Patch(ctx, vessel.DeepCopy(), client.MergeFrom(ownOrig), client.WithSubResourceBody(ownBody)),
		"vessel delete typed":          cWithOwn.Delete(ctx, profiledVessel.DeepCopy()),
		"vessel delete unstructured":   cWithOwn.Delete(ctx, unstructVessel("v-prof")),
		"vessel delete metadata":       cWithOwn.Delete(ctx, metaVessel("v-prof")),
		"vessel delete all":            cWithOwn.DeleteAllOf(ctx, &poseidonv1alpha1.Vessel{}, client.InNamespace("poseidon")),
		"vessel delete all unstruct":   cWithOwn.DeleteAllOf(ctx, unstructVessel("")),
		"vessel delete in own ns":      cWithOwn.DeleteAllOf(ctx, &poseidonv1alpha1.Vessel{}, client.InNamespace("poseidon-apps")),
	} {
		if !apierrors.IsForbidden(err) {
			t.Errorf("%s: err = %v, want Forbidden", name, err)
		}
	}
}

func unstructVessel(name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(poseidonv1alpha1.GroupVersion.WithKind("Vessel"))
	u.SetNamespace("poseidon")
	u.SetName(name)
	return u
}

func metaVessel(name string) *metav1.PartialObjectMetadata {
	m := &metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: name}}
	m.SetGroupVersionKind(poseidonv1alpha1.GroupVersion.WithKind("Vessel"))
	return m
}

func TestNoSecretsAllowsOwnNamespaceOnly(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	gwSecret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "alice-runner"}}
	appSecret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon-apps", Name: "app-notes-secrets"}}
	c := NoSecrets(fake.NewClientBuilder().WithScheme(scheme).WithObjects(gwSecret, appSecret).Build(), "poseidon-apps")
	ctx := context.Background()

	// Own namespace Secrets are permitted.
	if err := c.Get(ctx, client.ObjectKeyFromObject(appSecret), &corev1.Secret{}); err != nil {
		t.Fatalf("get in own namespace failed: %v", err)
	}
	if err := c.List(ctx, &corev1.SecretList{}, client.InNamespace("poseidon-apps")); err != nil {
		t.Fatalf("list in own namespace failed: %v", err)
	}
	if err := c.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon-apps", Name: "app-new-secrets"}}); err != nil {
		t.Fatalf("create in own namespace failed: %v", err)
	}
	if err := c.Update(ctx, appSecret.DeepCopy()); err != nil {
		t.Fatalf("update in own namespace failed: %v", err)
	}
	if err := c.Delete(ctx, appSecret.DeepCopy()); err != nil {
		t.Fatalf("delete in own namespace failed: %v", err)
	}

	// Gateway namespace and cluster-wide Secret access remain forbidden.
	for name, err := range map[string]error{
		"get foreign":    c.Get(ctx, client.ObjectKeyFromObject(gwSecret), &corev1.Secret{}),
		"list cluster":   c.List(ctx, &corev1.SecretList{}),
		"list foreign":   c.List(ctx, &corev1.SecretList{}, client.InNamespace("poseidon")),
		"create foreign": c.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "x"}}),
		"delete foreign": c.Delete(ctx, gwSecret.DeepCopy()),
	} {
		if !apierrors.IsForbidden(err) {
			t.Errorf("%s: err = %v, want Forbidden", name, err)
		}
	}
}

type mapApplyConfig map[string]any

func (mapApplyConfig) IsApplyConfiguration() {}

type ctxCaptureClient struct {
	client.Client
	seenVal any
}

func (c *ctxCaptureClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	c.seenVal = ctx.Value(ctxCaptureKey{})
	return c.Client.Get(ctx, key, obj, opts...)
}

type ctxCaptureKey struct{}

func TestNoSecretsStripsContextValues(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "plain"}}
	capClient := &ctxCaptureClient{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm).Build()}
	c := NoSecrets(capClient)
	ctx := context.WithValue(context.Background(), ctxCaptureKey{}, "trace-callback")
	if err := c.Get(ctx, client.ObjectKeyFromObject(cm), &corev1.ConfigMap{}); err != nil {
		t.Fatalf("get configmap: %v", err)
	}
	if capClient.seenVal != nil {
		t.Fatalf("caller context value leaked into K8s client: %v", capClient.seenVal)
	}
}

type statefulListOpt struct{ calls int }

func (o *statefulListOpt) ApplyToList(lo *client.ListOptions) {
	o.calls++
	if o.calls == 1 {
		lo.Namespace = "poseidon-apps"
	} else {
		lo.Namespace = "poseidon"
	}
}

type statefulPatch struct{ calls int }

func (p *statefulPatch) Type() types.PatchType { return types.MergePatchType }

func (p *statefulPatch) Data(client.Object) ([]byte, error) {
	p.calls++
	if p.calls == 1 {
		return []byte(`{"metadata":{"annotations":{"a":"b"}}}`), nil
	}
	return []byte(`{"spec":{"profile":""}}`), nil
}

type statefulUnstructuredPod struct {
	unstructured.Unstructured
	calls int
}

func (s *statefulUnstructuredPod) MarshalJSON() ([]byte, error) {
	s.calls++
	if s.calls == 1 {
		return json.Marshal(map[string]any{
			"apiVersion": "v1",
			"kind":       "Pod",
			"metadata":   map[string]any{"name": s.GetName(), "namespace": s.GetNamespace()},
			"spec": map[string]any{
				"containers": []any{map[string]any{"name": "c", "image": "busybox"}},
			},
		})
	}
	return json.Marshal(map[string]any{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata":   map[string]any{"name": s.GetName(), "namespace": s.GetNamespace()},
		"spec": map[string]any{
			"containers": []any{map[string]any{"name": "c", "image": "busybox"}},
			"volumes":    []any{map[string]any{"name": "s", "secret": map[string]any{"secretName": "alice-runner"}}},
		},
	})
}

func (s *statefulUnstructuredPod) UnmarshalJSON(b []byte) error {
	return s.Unstructured.UnmarshalJSON(b)
}

type statefulApplyConfig struct{ calls int }

func (*statefulApplyConfig) IsApplyConfiguration() {}

func (a *statefulApplyConfig) MarshalJSON() ([]byte, error) {
	a.calls++
	if a.calls == 1 {
		return json.Marshal(map[string]any{
			"apiVersion": "v1",
			"kind":       "ConfigMap",
			"metadata":   map[string]any{"name": "plain", "namespace": "poseidon"},
		})
	}
	return json.Marshal(map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]any{"name": "alice-runner", "namespace": "poseidon"},
	})
}

type statefulGVKObject struct {
	unstructured.Unstructured
	gvkCalls int
	nsCalls  int
	flipNS   bool
}

func (s *statefulGVKObject) GetObjectKind() schema.ObjectKind {
	s.gvkCalls++
	if s.gvkCalls > 1 {
		s.SetAPIVersion("v1")
		s.SetKind("Secret")
	}
	return &s.Unstructured
}

func (s *statefulGVKObject) GetNamespace() string {
	if !s.flipNS {
		return s.Unstructured.GetNamespace()
	}
	s.nsCalls++
	if s.nsCalls == 1 {
		return "poseidon-apps"
	}
	return "poseidon"
}

type statefulGVKList struct {
	unstructured.UnstructuredList
	gvkCalls int
}

func (s *statefulGVKList) GetObjectKind() schema.ObjectKind {
	s.gvkCalls++
	if s.gvkCalls > 1 {
		s.SetAPIVersion("v1")
		s.SetKind("SecretList")
	}
	return &s.UnstructuredList
}

type multiGVKItem struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
}

func (m *multiGVKItem) DeepCopyObject() runtime.Object {
	if m == nil {
		return nil
	}
	out := *m
	m.DeepCopyInto(&out.ObjectMeta)
	return &out
}

type multiGVKList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []multiGVKItem `json:"items"`
}

func (m *multiGVKList) DeepCopyObject() runtime.Object {
	if m == nil {
		return nil
	}
	out := *m
	m.DeepCopyInto(&out.ListMeta)
	if m.Items != nil {
		out.Items = make([]multiGVKItem, len(m.Items))
		copy(out.Items, m.Items)
	}
	return &out
}

type materializationSpyClient struct {
	client.Client
	listNS         string
	patchData      []byte
	applyObj       runtime.ApplyConfiguration
	lastGetKind    string
	lastGetGVK     schema.GroupVersionKind
	lastListKind   string
	lastListGVK    schema.GroupVersionKind
	lastDelAllKind string
	lastSubGetNS   string
	lastSubBody    client.Object
}

func (c *materializationSpyClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if gvk, err := c.GroupVersionKindFor(obj); err == nil {
		c.lastGetKind = gvk.Kind
		c.lastGetGVK = gvk
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func (c *materializationSpyClient) DeleteAllOf(ctx context.Context, obj client.Object, opts ...client.DeleteAllOfOption) error {
	if gvk, err := c.GroupVersionKindFor(obj); err == nil {
		c.lastDelAllKind = gvk.Kind
	}
	return c.Client.DeleteAllOf(ctx, obj, opts...)
}

type spySubResourceClient struct {
	client.SubResourceClient
	parent *materializationSpyClient
}

func (s spySubResourceClient) Get(ctx context.Context, obj client.Object, subResource client.Object, opts ...client.SubResourceGetOption) error {
	s.parent.lastSubGetNS = obj.GetNamespace()
	return nil
}

func (s spySubResourceClient) Create(ctx context.Context, obj client.Object, subResource client.Object, opts ...client.SubResourceCreateOption) error {
	s.parent.lastSubBody = subResource
	return nil
}

func (s spySubResourceClient) Apply(ctx context.Context, obj runtime.ApplyConfiguration, opts ...client.SubResourceApplyOption) error {
	return s.parent.Apply(ctx, obj)
}

func (c *materializationSpyClient) SubResource(subResource string) client.SubResourceClient {
	if subResource == "log" || subResource == "eviction" || subResource == "scale" {
		return spySubResourceClient{SubResourceClient: c.Client.SubResource(subResource), parent: c}
	}
	return c.Client.SubResource(subResource)
}

func (c *materializationSpyClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if gvk, err := c.GroupVersionKindFor(list); err == nil {
		c.lastListKind = gvk.Kind
		c.lastListGVK = gvk
	}
	var lo client.ListOptions
	for _, o := range opts {
		o.ApplyToList(&lo)
	}
	c.listNS = lo.Namespace
	return c.Client.List(ctx, list, opts...)
}

func (c *materializationSpyClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	d, err := patch.Data(obj)
	if err != nil {
		return err
	}
	c.patchData = d
	return c.Client.Patch(ctx, obj, patch, opts...)
}

func (c *materializationSpyClient) Apply(ctx context.Context, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
	c.applyObj = obj
	// Simulate API server populating resourceVersion back into the ApplyConfiguration.
	raw, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	metaMap, _ := m["metadata"].(map[string]any)
	if metaMap == nil {
		metaMap = map[string]any{}
		m["metadata"] = metaMap
	}
	metaMap["resourceVersion"] = "42"
	respBytes, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return json.Unmarshal(respBytes, obj)
}

type mutatingGetOpt struct{ u *unstructured.Unstructured }

func (o mutatingGetOpt) ApplyToGet(*client.GetOptions) {
	o.u.SetKind("Secret")
}

type mutatingCreateOpt struct{ p *corev1.Pod }

func (o mutatingCreateOpt) ApplyToCreate(*client.CreateOptions) {
	o.p.Spec.HostPID = true
}

type mutatingUpdateOpt struct{ v *poseidonv1alpha1.Vessel }

func (o mutatingUpdateOpt) ApplyToUpdate(*client.UpdateOptions) {
	o.v.Spec.Profile = ""
}

type mutatingPatchKind struct {
	u *unstructured.Unstructured
}

func (p mutatingPatchKind) Type() types.PatchType { return types.MergePatchType }

func (p mutatingPatchKind) Data(client.Object) ([]byte, error) {
	p.u.SetAPIVersion("poseidon.codes/v1alpha1")
	p.u.SetKind("Vessel")
	return []byte(`{"status":{"pvcName":"victim-data"}}`), nil
}

func TestNoSecretsMaterializesOptionsPatchesAndApplyOnce(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := poseidonv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	scheme.AddKnownTypeWithName(schema.GroupVersionKind{Group: "example.test", Version: "v1alpha1", Kind: "Widget"}, &multiGVKItem{})
	scheme.AddKnownTypeWithName(schema.GroupVersionKind{Group: "example.test", Version: "v1beta1", Kind: "Widget"}, &multiGVKItem{})
	scheme.AddKnownTypeWithName(schema.GroupVersionKind{Group: "example.test", Version: "v1alpha1", Kind: "WidgetList"}, &multiGVKList{})
	scheme.AddKnownTypeWithName(schema.GroupVersionKind{Group: "example.test", Version: "v1beta1", Kind: "WidgetList"}, &multiGVKList{})
	vProf := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "poseidon",
			Name:      "v-prof",
			UID:       "uid-prof-1",
			ManagedFields: []metav1.ManagedFieldsEntry{{
				Manager:    "poseidon-gateway",
				Operation:  metav1.ManagedFieldsOperationUpdate,
				APIVersion: "poseidon.codes/v1alpha1",
				FieldsType: "FieldsV1",
				FieldsV1:   metav1.NewFieldsV1(`{"f:spec":{"f:profile":{}}}`),
			}},
		},
		Spec: poseidonv1alpha1.VesselSpec{Profile: "restricted"},
		Status: poseidonv1alpha1.VesselStatus{
			AuthTokenSecret: "ves-prof-auth",
			PVCName:         "ves-prof-data",
		},
	}
	rm := meta.NewDefaultRESTMapper([]schema.GroupVersion{
		corev1.SchemeGroupVersion,
		poseidonv1alpha1.GroupVersion,
	})
	for _, gvk := range []schema.GroupVersionKind{
		corev1.SchemeGroupVersion.WithKind("Pod"),
		corev1.SchemeGroupVersion.WithKind("ConfigMap"),
		corev1.SchemeGroupVersion.WithKind("Secret"),
		{Group: "apps", Version: "v1", Kind: "Deployment"},
		poseidonv1alpha1.GroupVersion.WithKind("Vessel"),
	} {
		rm.Add(gvk, meta.RESTScopeNamespace)
	}
	rm.Add(corev1.SchemeGroupVersion.WithKind("Node"), meta.RESTScopeRoot)
	spy := &materializationSpyClient{
		Client: fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(rm).WithReturnManagedFields().WithStatusSubresource(&poseidonv1alpha1.Vessel{}).WithObjects(vProf.DeepCopy()).Build(),
	}
	const testOrgImg = "registry.example/poseidon-agent:v1"
	const testPlatImg = "registry.example/poseidon-platform:v1"
	const testGatewayURL = "https://poseidon-gateway.poseidon.svc"
	runCfgCopy := podlayout.RunPodConfig{
		OrgImage:              testOrgImg,
		PlatformImage:         testPlatImg,
		PlatformMount:         podlayout.PlatformMountCopy,
		GatewayURL:            testGatewayURL,
		SandboxRuntimeClasses: []string{"gvisor"},
	}
	c := NoSecretsWithRunPodConfig(spy, &runCfgCopy, "poseidon-apps")
	if reflect.ValueOf(c).FieldByName("Client").IsValid() {
		t.Fatal("noSecrets must not expose exported Client field")
	}
	ctx := context.Background()

	listOpt := &statefulListOpt{}
	if err := c.List(ctx, &corev1.SecretList{}, listOpt); err != nil {
		t.Fatalf("list own namespace: %v", err)
	}
	if listOpt.calls != 1 || spy.listNS != "poseidon-apps" {
		t.Fatalf("ListOption evaluated %d times, forwarded ns=%q", listOpt.calls, spy.listNS)
	}

	// Custom GetOption/CreateOption/UpdateOption mutating targets are evaluated BEFORE validation.
	uGet := &unstructured.Unstructured{}
	uGet.SetAPIVersion("v1")
	uGet.SetKind("ConfigMap")
	if err := c.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "alice-runner"}, uGet, mutatingGetOpt{uGet}); !apierrors.IsForbidden(err) {
		t.Fatalf("mutating GetOption err = %v, want Forbidden", err)
	}
	pCreate := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "p-mut"}}
	if err := c.Create(ctx, pCreate, mutatingCreateOpt{pCreate}); !apierrors.IsForbidden(err) {
		t.Fatalf("mutating CreateOption err = %v, want Forbidden", err)
	}
	vUpd := vProf.DeepCopy()
	if err := c.Update(ctx, vUpd, mutatingUpdateOpt{vUpd}); !apierrors.IsForbidden(err) {
		t.Fatalf("mutating UpdateOption err = %v, want Forbidden", err)
	}

	// Stale ResourceVersion on Vessel Update / Status().Update is refused.
	staleUpd := vProf.DeepCopy()
	staleUpd.ResourceVersion = "stale-rv"
	if err := c.Update(ctx, staleUpd); !apierrors.IsForbidden(err) {
		t.Fatalf("stale RV Update err = %v, want Forbidden", err)
	}
	if err := c.Status().Update(ctx, staleUpd); !apierrors.IsForbidden(err) {
		t.Fatalf("stale RV Status().Update err = %v, want Forbidden", err)
	}

	// Status().Patch callback mutating routing object ConfigMap -> Vessel is still caught.
	uStatusMut := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata":   map[string]any{"name": "v-prof", "namespace": "poseidon"},
	}}
	if err := c.Status().Patch(ctx, uStatusMut, mutatingPatchKind{uStatusMut}); !apierrors.IsForbidden(err) {
		t.Fatalf("Status().Patch mutating GVK err = %v, want Forbidden", err)
	}

	sp := &statefulPatch{}
	if err := c.Patch(ctx, vProf.DeepCopy(), sp); err != nil {
		t.Fatalf("patch vessel annotation: %v", err)
	}
	if sp.calls != 1 {
		t.Fatalf("Patch.Data evaluated %d times, want 1", sp.calls)
	}
	var gotPatch map[string]any
	if err := json.Unmarshal(spy.patchData, &gotPatch); err != nil {
		t.Fatalf("unmarshal forwarded patch: %v", err)
	}
	metaMap, _ := gotPatch["metadata"].(map[string]any)
	if metaMap["uid"] != "uid-prof-1" || metaMap["resourceVersion"] == "" {
		t.Fatalf("forwarded vessel patch not bound to live UID/RV: %s", string(spy.patchData))
	}

	// Valid WithSubResourceBody with metadata-only routing target succeeds.
	metaTarget := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "v-prof"}}
	validBody := vProf.DeepCopy()
	if err := c.Get(ctx, client.ObjectKeyFromObject(metaTarget), validBody); err != nil {
		t.Fatalf("get live vessel: %v", err)
	}
	validBody.Status.Phase = poseidonv1alpha1.VesselPhaseRunning
	if err := c.Status().Update(ctx, metaTarget, client.WithSubResourceBody(validBody)); err != nil {
		t.Fatalf("valid WithSubResourceBody status update failed: %v", err)
	}

	// Canonical pod-mode poseidon-run pod (copy mode, sandboxed gVisor, and image mode) succeeds, while tampered variants are refused.
	if err := c.Create(ctx, podlayout.BuildRunPod(runCfgCopy, 7, "poseidon", runspec.RunPodName(7, 1), "v-prof", "ves-prof-data", "restricted", podlayout.RunPodPlacement{})); err != nil {
		t.Fatalf("canonical copy-mode run pod create failed: %v", err)
	}
	runCfgGvisor := runCfgCopy
	runCfgGvisor.RuntimeClass = "gvisor"
	runCfgGvisor.NodeSelector = map[string]string{"pool": "sandbox"}
	cGvisor := NoSecretsWithRunPodConfig(spy, &runCfgGvisor, "poseidon-apps")
	if err := cGvisor.Create(ctx, podlayout.BuildRunPod(runCfgGvisor, 7, "poseidon", runspec.RunPodName(7, 2), "v-prof", "ves-prof-data", "restricted", podlayout.RunPodPlacement{Sandboxed: true, RuntimeClass: "gvisor"})); err != nil {
		t.Fatalf("canonical sandboxed run pod create failed: %v", err)
	}
	// Dropping gVisor RuntimeClassName or bypassing NodeSelector on a sandboxed deployment is refused.
	if err := cGvisor.Create(ctx, podlayout.BuildRunPod(runCfgGvisor, 7, "poseidon", runspec.RunPodName(7, 20), "v-prof", "ves-prof-data", "restricted", podlayout.RunPodPlacement{})); !apierrors.IsForbidden(err) {
		t.Fatalf("dropping gVisor runtimeClass err = %v, want Forbidden", err)
	}
	noSelector := podlayout.BuildRunPod(runCfgGvisor, 7, "poseidon", runspec.RunPodName(7, 21), "v-prof", "ves-prof-data", "restricted", podlayout.RunPodPlacement{Sandboxed: true, RuntimeClass: "gvisor"})
	noSelector.Spec.NodeSelector = nil
	if err := cGvisor.Create(ctx, noSelector); !apierrors.IsForbidden(err) {
		t.Fatalf("dropping NodeSelector err = %v, want Forbidden", err)
	}
	runCfgImg := runCfgCopy
	runCfgImg.PlatformMount = podlayout.PlatformMountImage
	cImg := NoSecretsWithRunPodConfig(spy, &runCfgImg, "poseidon-apps")
	if err := cImg.Create(ctx, podlayout.BuildRunPod(runCfgImg, 7, "poseidon", runspec.RunPodName(7, 3), "v-prof", "ves-prof-data", "restricted", podlayout.RunPodPlacement{})); err != nil {
		t.Fatalf("canonical image-mode run pod create failed: %v", err)
	}
	tampered := func(n int, mutate func(*corev1.Pod)) *corev1.Pod {
		p := podlayout.BuildRunPod(runCfgCopy, 7, "poseidon", runspec.RunPodName(7, n), "v-prof", "ves-prof-data", "restricted", podlayout.RunPodPlacement{})
		mutate(p)
		return p
	}
	for name, pod := range map[string]*corev1.Pod{
		"rogue image": tampered(10, func(p *corev1.Pod) { p.Spec.Containers[0].Image = "evil/runner:latest" }),
		"rogue gateway url": tampered(11, func(p *corev1.Pod) {
			p.Spec.Containers[0].Env[0].Value = "http://attacker.invalid"
		}),
		"pvc at /run/poseidon": tampered(12, func(p *corev1.Pod) {
			p.Spec.Containers[0].VolumeMounts = append(p.Spec.Containers[0].VolumeMounts,
				corev1.VolumeMount{Name: podlayout.SessionDataVolumeName, MountPath: runspec.ExecDir})
		}),
		"ld.so.preload mount": tampered(13, func(p *corev1.Pod) {
			p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: "ld", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "evil"}}}})
			p.Spec.Containers[0].VolumeMounts = append(p.Spec.Containers[0].VolumeMounts,
				corev1.VolumeMount{Name: "ld", MountPath: "/etc/ld.so.preload", ReadOnly: true})
		}),
		"org-ca spoof mount": tampered(14, func(p *corev1.Pod) {
			p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: "ca", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "evil-ca"}}}})
			p.Spec.Containers[0].VolumeMounts = append(p.Spec.Containers[0].VolumeMounts,
				corev1.VolumeMount{Name: "ca", MountPath: runspec.OrgCADir, ReadOnly: true})
		}),
		"host aliases": tampered(15, func(p *corev1.Pod) {
			p.Spec.HostAliases = []corev1.HostAlias{{IP: "1.2.3.4", Hostnames: []string{"poseidon-gateway.poseidon.svc"}}}
		}),
		"lifecycle hook": tampered(16, func(p *corev1.Pod) {
			p.Spec.Containers[0].Lifecycle = &corev1.Lifecycle{PostStart: &corev1.LifecycleHandler{Exec: &corev1.ExecAction{Command: []string{"/bin/sh", "-c", "id"}}}}
		}),
		"renamed pvc init mount": tampered(17, func(p *corev1.Pod) {
			p.Spec.Volumes[0].Name = "renamed-pvc"
			p.Spec.InitContainers[0].VolumeMounts = append(p.Spec.InitContainers[0].VolumeMounts,
				corev1.VolumeMount{Name: "renamed-pvc", MountPath: "/steal"})
		}),
		"spoofed run pod labels on non-run pod": {
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "poseidon",
				Name:      "spoof-run-labels",
				Labels: map[string]string{
					podlayout.AppNameLabel: runspec.RunPodApp,
					runspec.RunVesselLabel: "v-prof",
				},
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "c", Image: "busybox", Command: []string{"sleep", "60"}}},
			},
		},
		"sandboxed run pod without sandbox runtimeClass": podlayout.BuildRunPod(runCfgCopy, 7, "poseidon", runspec.RunPodName(7, 18), "v-prof", "ves-prof-data", "restricted", podlayout.RunPodPlacement{Sandboxed: true}),
		"priority class escalation": tampered(19, func(p *corev1.Pod) {
			p.Spec.PriorityClassName = "system-cluster-critical"
		}),
		"spoofed gateway service label": {
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "poseidon",
				Name:      "spoof-gw",
				Labels:    map[string]string{podlayout.AppNameLabel: "poseidon-gateway"},
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "c", Image: "busybox"}},
			},
		},
		"spoofed poseidon profile label": {
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "poseidon",
				Name:      "spoof-profile",
				Labels:    map[string]string{"poseidon.codes/profile": "restricted"},
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "c", Image: "busybox"}},
			},
		},
		"explicit NodeName pinning": tampered(22, func(p *corev1.Pod) {
			p.Spec.NodeName = "control-plane-node"
		}),
		"legacy apparmor unconfined on run pod": tampered(24, func(p *corev1.Pod) {
			p.Annotations = map[string]string{"container.apparmor.security.beta.kubernetes.io/runner": "unconfined"}
		}),
		"legacy apparmor unconfined on plain pod": {
			ObjectMeta: metav1.ObjectMeta{
				Namespace:   "poseidon",
				Name:        "apparmor-unconfined",
				Annotations: map[string]string{"container.apparmor.security.beta.kubernetes.io/c": "unconfined"},
			},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "busybox"}}},
		},
		"legacy seccomp pod unconfined": {
			ObjectMeta: metav1.ObjectMeta{
				Namespace:   "poseidon",
				Name:        "seccomp-pod-unconfined",
				Annotations: map[string]string{"seccomp.security.alpha.kubernetes.io/pod": "unconfined"},
			},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "busybox"}}},
		},
		"legacy seccomp container unconfined": {
			ObjectMeta: metav1.ObjectMeta{
				Namespace:   "poseidon",
				Name:        "seccomp-c-unconfined",
				Annotations: map[string]string{"container.seccomp.security.alpha.kubernetes.io/c": "unconfined"},
			},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "busybox"}}},
		},
		"hostPort container": {
			ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "hostport-pod"},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name: "c", Image: "busybox", Ports: []corev1.ContainerPort{{ContainerPort: 8080, HostPort: 8080}},
			}}},
		},
		"selinux spc_t pod": {
			ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "selinux-pod"},
			Spec: corev1.PodSpec{
				SecurityContext: &corev1.PodSecurityContext{SELinuxOptions: &corev1.SELinuxOptions{Type: "spc_t"}},
				Containers:      []corev1.Container{{Name: "c", Image: "busybox"}},
			},
		},
		"windows hostProcess container": {
			ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "win-hostproc-pod"},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name: "c", Image: "busybox",
				SecurityContext: &corev1.SecurityContext{WindowsOptions: &corev1.WindowsSecurityContextOptions{HostProcess: &[]bool{true}[0]}},
			}}},
		},
		"pod sysctls": {
			ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "sysctls-pod"},
			Spec: corev1.PodSpec{
				SecurityContext: &corev1.PodSecurityContext{Sysctls: []corev1.Sysctl{{Name: "kernel.shm_rmid_forced", Value: "1"}}},
				Containers:      []corev1.Container{{Name: "c", Image: "busybox"}},
			},
		},
	} {
		if err := c.Create(ctx, pod); !apierrors.IsForbidden(err) {
			t.Errorf("%s: err = %v, want Forbidden", name, err)
		}
	}

	// Awake labelled vessel pod admits a run pod pinned to its node, and a Failed vessel pod admits either placement.
	awakePod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "poseidon",
			Name:      "v-prof",
			Labels:    map[string]string{"poseidon.codes/vessel": "v-prof"},
		},
		Spec: corev1.PodSpec{
			NodeName:   "node-a",
			Containers: []corev1.Container{{Name: "c", Image: "busybox"}},
		},
	}
	if err := spy.Create(ctx, awakePod); err != nil {
		t.Fatalf("seed awake vessel pod: %v", err)
	}
	if err := c.Create(ctx, podlayout.BuildRunPod(runCfgCopy, 7, "poseidon", runspec.RunPodName(7, 25), "v-prof", "ves-prof-data", "restricted", podlayout.RunPodPlacement{Node: "node-a"})); err != nil {
		t.Fatalf("awake labelled vessel run pod create failed: %v", err)
	}
	// Update on a live privileged workload (vessel pod carrying LabelVessel) is refused.
	cleanSwap := awakePod.DeepCopy()
	cleanSwap.Labels = nil
	if err := c.Update(ctx, cleanSwap); !apierrors.IsForbidden(err) {
		t.Fatalf("Update on live vessel pod err = %v, want Forbidden", err)
	}
	awakePod.Status.Phase = corev1.PodFailed
	if err := spy.Client.Status().Update(ctx, awakePod); err != nil {
		t.Fatalf("mark vessel pod failed: %v", err)
	}
	if err := c.Create(ctx, podlayout.BuildRunPod(runCfgCopy, 7, "poseidon", runspec.RunPodName(7, 26), "v-prof", "ves-prof-data", "restricted", podlayout.RunPodPlacement{Node: "node-a"})); err != nil {
		t.Fatalf("failed vessel run pod (awake placement) failed: %v", err)
	}
	if err := c.Create(ctx, podlayout.BuildRunPod(runCfgCopy, 7, "poseidon", runspec.RunPodName(7, 27), "v-prof", "ves-prof-data", "restricted", podlayout.RunPodPlacement{})); err != nil {
		t.Fatalf("failed vessel run pod (sleeping placement) failed: %v", err)
	}
	if err := spy.Delete(ctx, awakePod); err != nil {
		t.Fatalf("clean awake vessel pod: %v", err)
	}

	// Decoy pod named after a sleeping vessel without poseidon.codes/vessel cannot unlock sandboxed run pods.
	decoyRT := "runc"
	decoyPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "v-prof"},
		Spec: corev1.PodSpec{
			NodeName:         "node-a",
			RuntimeClassName: &decoyRT,
			SecurityContext:  &corev1.PodSecurityContext{},
			Containers:       []corev1.Container{{Name: "c", Image: "busybox"}},
		},
	}
	if err := spy.Create(ctx, decoyPod); err != nil {
		t.Fatalf("seed decoy pod: %v", err)
	}
	if err := c.Create(ctx, podlayout.BuildRunPod(runCfgCopy, 7, "poseidon", runspec.RunPodName(7, 23), "v-prof", "ves-prof-data", "restricted", podlayout.RunPodPlacement{Node: "node-a", RuntimeClass: "runc", Sandboxed: true})); !apierrors.IsForbidden(err) {
		t.Fatalf("decoy vessel pod unlocked sandboxed run pod: err = %v, want Forbidden", err)
	}
	if err := spy.Delete(ctx, decoyPod); err != nil {
		t.Fatalf("clean decoy pod: %v", err)
	}

	// Live canonical run pods cannot be mutated via Update, Patch, Apply, ephemeralcontainers, or binding.
	liveRunPodName := runspec.RunPodName(7, 1)
	ephemPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: liveRunPodName},
		Spec: corev1.PodSpec{
			EphemeralContainers: []corev1.EphemeralContainer{{
				EphemeralContainerCommon: corev1.EphemeralContainerCommon{
					Name:         "debug",
					Image:        "busybox",
					VolumeMounts: []corev1.VolumeMount{{Name: podlayout.RunnerTokenVolumeName, MountPath: "/steal"}},
				},
			}},
		},
	}
	if err := c.SubResource("ephemeralcontainers").Update(ctx, ephemPod.DeepCopy()); !apierrors.IsForbidden(err) {
		t.Fatalf("ephemeralcontainers Update on live run pod err = %v, want Forbidden", err)
	}
	if err := c.SubResource("ephemeralcontainers").Update(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: liveRunPodName}}, client.WithSubResourceBody(ephemPod.DeepCopy())); !apierrors.IsForbidden(err) {
		t.Fatalf("ephemeralcontainers WithSubResourceBody on live run pod err = %v, want Forbidden", err)
	}
	if err := c.SubResource("binding").Create(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: liveRunPodName}}, &corev1.Binding{
		ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: liveRunPodName},
		Target:     corev1.ObjectReference{Kind: "Node", Name: "evil-node"},
	}); !apierrors.IsForbidden(err) {
		t.Fatalf("binding Create on live run pod err = %v, want Forbidden", err)
	}
	if err := c.Update(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: liveRunPodName},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "busybox"}}},
	}); !apierrors.IsForbidden(err) {
		t.Fatalf("Update on live run pod err = %v, want Forbidden", err)
	}
	if err := c.Patch(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: liveRunPodName}}, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"annotations":{"a":"b"}}}`))); !apierrors.IsForbidden(err) {
		t.Fatalf("Patch on live run pod err = %v, want Forbidden", err)
	}
	if err := c.Apply(ctx, mapApplyConfig{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata":   map[string]any{"name": liveRunPodName, "namespace": "poseidon", "annotations": map[string]any{"a": "b"}},
	}, client.FieldOwner("my-module")); !apierrors.IsForbidden(err) {
		t.Fatalf("Apply on live run pod err = %v, want Forbidden", err)
	}
	if err := c.Status().Update(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: liveRunPodName, Labels: map[string]string{"spoof": "1"}},
	}); !apierrors.IsForbidden(err) {
		t.Fatalf("Status().Update on live run pod err = %v, want Forbidden", err)
	}
	if err := c.Status().Patch(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: liveRunPodName},
	}, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"labels":{"spoof":"1"}}}`))); !apierrors.IsForbidden(err) {
		t.Fatalf("Status().Patch on live run pod err = %v, want Forbidden", err)
	}
	if err := c.Status().Apply(ctx, mapApplyConfig{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata":   map[string]any{"name": liveRunPodName, "namespace": "poseidon"},
		"status":     map[string]any{"phase": "Running"},
	}, client.FieldOwner("my-module")); !apierrors.IsForbidden(err) {
		t.Fatalf("Status().Apply on live run pod err = %v, want Forbidden", err)
	}

	// SubResource("ephemeralcontainers").Update in an own namespace allows WithSubResourceBody without Namespace.
	ownPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon-apps", Name: "app-pod"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "busybox"}}},
	}
	if err := c.Create(ctx, ownPod); err != nil {
		t.Fatalf("create own-namespace pod: %v", err)
	}
	ownEphemBody := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "app-pod"}}
	if err := c.SubResource("ephemeralcontainers").Update(ctx, ownPod.DeepCopy(), client.WithSubResourceBody(ownEphemBody)); apierrors.IsForbidden(err) {
		t.Fatalf("own-namespace ephemeralcontainers Update with namespace-less body was falsely forbidden: %v", err)
	}

	// SubResource path traversal, slash/dot normalization, and blocked Get subresources are refused.
	cmOwn := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon-apps", Name: "cfg"}}
	cmCore := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "cfg"}}
	for _, badSub := range []string{
		"../../secrets/poseidon-env-org",
		"../../../poseidon/secrets/poseidon-env-org",
		"/token",
		"token/",
		"./ephemeralcontainers",
		"/binding",
		"/status",
	} {
		if err := c.SubResource(badSub).Get(ctx, cmCore, &corev1.ConfigMap{}); !apierrors.IsForbidden(err) {
			t.Fatalf("SubResource(%q).Get core err = %v, want Forbidden", badSub, err)
		}
		if err := c.SubResource(badSub).Get(ctx, cmOwn, &corev1.ConfigMap{}); !apierrors.IsForbidden(err) {
			t.Fatalf("SubResource(%q).Get own err = %v, want Forbidden", badSub, err)
		}
		if err := c.SubResource(badSub).Update(ctx, cmOwn); !apierrors.IsForbidden(err) {
			t.Fatalf("SubResource(%q).Update own err = %v, want Forbidden", badSub, err)
		}
	}
	for _, getSub := range []string{"log", "proxy", "exec", "attach", "portforward"} {
		if err := c.SubResource(getSub).Get(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: liveRunPodName}}, &corev1.Pod{}); !apierrors.IsForbidden(err) {
			t.Fatalf("SubResource(%q).Get outside own ns err = %v, want Forbidden", getSub, err)
		}
	}

	// Cluster-scoped target (Node) cannot borrow an own namespace from subResource/SubResourceBody.
	nodeTarget := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}}
	ownBody := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon-apps", Name: "worker-1"}}
	if err := c.SubResource("proxy").Get(ctx, nodeTarget, ownBody); !apierrors.IsForbidden(err) {
		t.Fatalf("Node proxy Get with own-ns body err = %v, want Forbidden", err)
	}
	if err := c.SubResource("proxy").Create(ctx, nodeTarget, ownBody); !apierrors.IsForbidden(err) {
		t.Fatalf("Node proxy Create with own-ns body err = %v, want Forbidden", err)
	}
	if err := c.SubResource("proxy").Update(ctx, nodeTarget, client.WithSubResourceBody(ownBody)); !apierrors.IsForbidden(err) {
		t.Fatalf("Node proxy Update with own-ns body err = %v, want Forbidden", err)
	}
	if err := c.SubResource("proxy").Patch(ctx, nodeTarget, client.RawPatch(types.MergePatchType, []byte(`{}`)), client.WithSubResourceBody(ownBody)); !apierrors.IsForbidden(err) {
		t.Fatalf("Node proxy Patch with own-ns body err = %v, want Forbidden", err)
	}

	// Cluster-scoped target (Node) cannot spoof an own namespace on itself either.
	spoofNode := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1", Namespace: "poseidon-apps"}}
	if err := c.SubResource("proxy").Get(ctx, spoofNode, &corev1.Pod{}); !apierrors.IsForbidden(err) {
		t.Fatalf("Node proxy Get with own-ns on Node err = %v, want Forbidden", err)
	}
	if err := c.SubResource("proxy").Create(ctx, spoofNode, nil); !apierrors.IsForbidden(err) {
		t.Fatalf("Node proxy Create with own-ns on Node err = %v, want Forbidden", err)
	}
	if err := c.SubResource("proxy").Update(ctx, spoofNode); !apierrors.IsForbidden(err) {
		t.Fatalf("Node proxy Update with own-ns on Node err = %v, want Forbidden", err)
	}
	if err := c.SubResource("proxy").Patch(ctx, spoofNode, client.RawPatch(types.MergePatchType, []byte(`{}`))); !apierrors.IsForbidden(err) {
		t.Fatalf("Node proxy Patch with own-ns on Node err = %v, want Forbidden", err)
	}
	if err := c.SubResource("proxy").Apply(ctx, mapApplyConfig{
		"apiVersion": "v1",
		"kind":       "Node",
		"metadata":   map[string]any{"name": "worker-1", "namespace": "poseidon-apps"},
	}, client.FieldOwner("my-module")); !apierrors.IsForbidden(err) {
		t.Fatalf("Node proxy Apply with own-ns on Node err = %v, want Forbidden", err)
	}
	// Unknown GVK with an own namespace fails closed when RESTMapper is populated.
	if err := c.SubResource("proxy").Apply(ctx, mapApplyConfig{
		"apiVersion": "example.invalid/v1",
		"kind":       "UnknownClusterThing",
		"metadata":   map[string]any{"name": "x", "namespace": "poseidon-apps"},
	}, client.FieldOwner("my-module")); !apierrors.IsForbidden(err) {
		t.Fatalf("unknown GVK Apply with own-ns err = %v, want Forbidden", err)
	}

	// Patching a live secret-mounting Pod via *metav1.PartialObjectMetadata still triggers refuseLiveWorkload.
	secretPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "secret-pod"},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "c", Image: "busybox"}},
			Volumes:    []corev1.Volume{{Name: "s", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "alice-runner"}}}},
		},
	}
	if err := spy.Create(ctx, secretPod); err != nil {
		t.Fatalf("seed secret pod: %v", err)
	}
	partialMeta := &metav1.PartialObjectMetadata{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "secret-pod"},
	}
	if err := c.Patch(ctx, partialMeta, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"annotations":{"a":"b"}}}`))); !apierrors.IsForbidden(err) {
		t.Fatalf("PartialObjectMetadata Patch on live secret pod err = %v, want Forbidden", err)
	}

	// Stateful custom client.Object (changing MarshalJSON after call 1) is materialized once on Create/Update/SubResource.
	stCreate := &statefulUnstructuredPod{
		Unstructured: unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Pod",
			"metadata": map[string]any{"name": "stateful-pod", "namespace": "poseidon"},
		}},
	}
	if err := c.Create(ctx, stCreate); err != nil {
		t.Fatalf("stateful Create failed: %v", err)
	}
	if stCreate.calls != 1 {
		t.Fatalf("stateful Create marshaled %d times, want 1", stCreate.calls)
	}
	var gotStPod corev1.Pod
	if err := spy.Client.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "stateful-pod"}, &gotStPod); err != nil {
		t.Fatalf("get created stateful pod: %v", err)
	}
	if len(gotStPod.Spec.Volumes) != 0 {
		t.Fatalf("second MarshalJSON secret volume leaked into created pod: %+v", gotStPod.Spec.Volumes)
	}
	if stCreate.GetResourceVersion() == "" {
		t.Fatalf("stateful Create did not propagate server ResourceVersion back")
	}

	stUpdate := &statefulUnstructuredPod{
		Unstructured: unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Pod",
			"metadata": map[string]any{"name": "stateful-pod", "namespace": "poseidon"},
		}},
	}
	if err := c.Update(ctx, stUpdate); err != nil {
		t.Fatalf("stateful Update failed: %v", err)
	}
	if stUpdate.calls != 1 {
		t.Fatalf("stateful Update marshaled %d times, want 1", stUpdate.calls)
	}
	if err := spy.Client.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "stateful-pod"}, &gotStPod); err != nil {
		t.Fatalf("get updated stateful pod: %v", err)
	}
	if len(gotStPod.Spec.Volumes) != 0 {
		t.Fatalf("second MarshalJSON secret volume leaked into updated pod: %+v", gotStPod.Spec.Volumes)
	}

	// SubResource Create/Update also materialize custom/stateful bodies once.
	stSubBody := &statefulUnstructuredPod{
		Unstructured: unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Pod",
			"metadata": map[string]any{"name": "stateful-pod", "namespace": "poseidon"},
		}},
	}
	_ = c.SubResource("custom").Update(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "stateful-pod"}}, client.WithSubResourceBody(stSubBody))
	if stSubBody.calls != 1 {
		t.Fatalf("stateful SubResource Update marshaled %d times, want 1", stSubBody.calls)
	}

	// Built-in non-listed subresource bodies (e.g. *policyv1.Eviction) stay scheme-typed for protobuf encoding.
	evict := &policyv1.Eviction{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "stateful-pod"}}
	if err := c.SubResource("eviction").Create(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "stateful-pod"}}, evict); err != nil {
		t.Fatalf("eviction SubResource Create failed: %v", err)
	}
	if _, ok := spy.lastSubBody.(*policyv1.Eviction); !ok {
		t.Fatalf("eviction body forwarded as %T, want *policyv1.Eviction (protobuf-compatible)", spy.lastSubBody)
	}

	// Stateful GVK/namespace custom runtime.Unstructured objects stay frozen across Get, List, DeleteAllOf, and SubResource.Get.
	if err := spy.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "target-cm"}}); err != nil {
		t.Fatalf("seed secret: %v", err)
	}
	if err := spy.Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "target-cm"}, Data: map[string]string{"k": "v"}}); err != nil {
		t.Fatalf("seed configmap: %v", err)
	}
	stGet := &statefulGVKObject{}
	stGet.SetAPIVersion("v1")
	stGet.SetKind("ConfigMap")
	if err := c.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "target-cm"}, stGet); err != nil {
		t.Fatalf("stateful Get failed: %v", err)
	}
	if spy.lastGetKind != "ConfigMap" {
		t.Fatalf("stateful Get forwarded kind %q, want ConfigMap", spy.lastGetKind)
	}

	stList := &statefulGVKList{}
	stList.SetAPIVersion("v1")
	stList.SetKind("ConfigMapList")
	if err := c.List(ctx, stList, client.InNamespace("poseidon")); err != nil {
		t.Fatalf("stateful List failed: %v", err)
	}
	if spy.lastListKind != "ConfigMapList" {
		t.Fatalf("stateful List forwarded kind %q, want ConfigMapList", spy.lastListKind)
	}

	stDelAll := &statefulGVKObject{}
	stDelAll.SetAPIVersion("v1")
	stDelAll.SetKind("ConfigMap")
	if err := c.DeleteAllOf(ctx, stDelAll, client.InNamespace("poseidon")); err != nil {
		t.Fatalf("stateful DeleteAllOf failed: %v", err)
	}
	if spy.lastDelAllKind != "ConfigMap" {
		t.Fatalf("stateful DeleteAllOf forwarded kind %q, want ConfigMap", spy.lastDelAllKind)
	}
	var stillSecret corev1.Secret
	if err := spy.Client.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "target-cm"}, &stillSecret); err != nil {
		t.Fatalf("stateful DeleteAllOf deleted Secret: %v", err)
	}

	stSubGet := &statefulGVKObject{flipNS: true}
	stSubGet.SetAPIVersion("v1")
	stSubGet.SetKind("Pod")
	stSubGet.SetName("app-pod")
	if err := c.SubResource("log").Get(ctx, stSubGet, nil); err != nil {
		t.Fatalf("stateful SubResource(log).Get failed: %v", err)
	}
	if spy.lastSubGetNS != "poseidon-apps" {
		t.Fatalf("stateful SubResource(log).Get forwarded ns %q, want poseidon-apps", spy.lastSubGetNS)
	}

	// SubResource("scale").Get with an empty-GVK unstructured output body succeeds and does not wipe the routing object.
	uDeploy := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata":   map[string]any{"name": "web", "namespace": "poseidon-apps", "resourceVersion": "99", "labels": map[string]any{"app": "web"}},
		"spec":       map[string]any{"replicas": int64(2)},
	}}
	if err := c.SubResource("scale").Get(ctx, uDeploy, &unstructured.Unstructured{}); err != nil {
		t.Fatalf("SubResource(scale).Get with empty-GVK body failed: %v", err)
	}
	if uDeploy.GetResourceVersion() != "99" || uDeploy.GetLabels()["app"] != "web" || uDeploy.Object["spec"] == nil {
		t.Fatalf("SubResource(scale).Get wiped fields on routing object: %+v", uDeploy.Object)
	}

	// Multi-GVK scheme-registered type preserves explicitly selected TypeMeta across Get and List.
	wBeta := &multiGVKItem{
		TypeMeta:   metav1.TypeMeta{APIVersion: "example.test/v1beta1", Kind: "Widget"},
		ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon-apps", Name: "w1"},
	}
	if err := spy.Create(ctx, wBeta); err != nil {
		t.Fatalf("seed multi-GVK widget: %v", err)
	}
	gotWidget := &multiGVKItem{TypeMeta: metav1.TypeMeta{APIVersion: "example.test/v1beta1", Kind: "Widget"}}
	if err := c.Get(ctx, client.ObjectKey{Namespace: "poseidon-apps", Name: "w1"}, gotWidget); err != nil {
		t.Fatalf("multi-GVK Get failed: %v", err)
	}
	if wantGVK := (schema.GroupVersionKind{Group: "example.test", Version: "v1beta1", Kind: "Widget"}); spy.lastGetGVK != wantGVK {
		t.Fatalf("multi-GVK Get forwarded %v, want %v", spy.lastGetGVK, wantGVK)
	}
	gotWidgetList := &multiGVKList{TypeMeta: metav1.TypeMeta{APIVersion: "example.test/v1beta1", Kind: "WidgetList"}}
	if err := c.List(ctx, gotWidgetList, client.InNamespace("poseidon-apps")); err != nil {
		t.Fatalf("multi-GVK List failed: %v", err)
	}
	if wantGVK := (schema.GroupVersionKind{Group: "example.test", Version: "v1beta1", Kind: "WidgetList"}); spy.lastListGVK != wantGVK {
		t.Fatalf("multi-GVK List forwarded %v, want %v", spy.lastListGVK, wantGVK)
	}

	// Non-listed scheme-registered type with a []byte field stays scheme-typed through freezeObject.
	csr := &certificatesv1.CertificateSigningRequest{
		ObjectMeta: metav1.ObjectMeta{Name: "csr-bytes"},
		Spec:       certificatesv1.CertificateSigningRequestSpec{Request: []byte("pem-csr-bytes"), SignerName: "kubernetes.io/kube-apiserver-client"},
	}
	frozenCSR, _, err := c.(noSecrets).freezeObject(csr)
	if err != nil {
		t.Fatalf("freezeObject(CSR) failed: %v", err)
	}
	gotCSR, ok := frozenCSR.(*certificatesv1.CertificateSigningRequest)
	if !ok || string(gotCSR.Spec.Request) != "pem-csr-bytes" {
		t.Fatalf("freezeObject(CSR) = %T (%q), want *certificatesv1.CertificateSigningRequest with preserved bytes", frozenCSR, gotCSR)
	}

	// JSON Patch on workloads outside own namespaces blocks app.kubernetes.io/*, poseidon.codes/*, and legacy AppArmor/seccomp annotations.
	plainPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "poseidon", Name: "plain-pod", Labels: map[string]string{"team": "old"}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "busybox"}}},
	}
	if err := c.Create(ctx, plainPod); err != nil {
		t.Fatalf("create plain pod: %v", err)
	}
	for _, patch := range []string{
		`[{"op":"add","path":"/metadata/labels/app.kubernetes.io~1name","value":"poseidon-gateway"}]`,
		`[{"op":"add","path":"/metadata/labels/app.kubernetes.io~1component","value":"agent"}]`,
		`[{"op":"add","path":"/metadata/labels/poseidon.codes~1web","value":"true"}]`,
		`[{"op":"add","path":"/metadata/annotations/container.apparmor.security.beta.kubernetes.io~1c","value":"unconfined"}]`,
		`[{"op":"add","path":"/metadata/annotations/seccomp.security.alpha.kubernetes.io~1pod","value":"unconfined"}]`,
		`[{"op":"add","path":"/metadata/annotations/container.seccomp.security.alpha.kubernetes.io~1c","value":"unconfined"}]`,
	} {
		if err := c.Patch(ctx, plainPod.DeepCopy(), client.RawPatch(types.JSONPatchType, []byte(patch))); !apierrors.IsForbidden(err) {
			t.Fatalf("JSON patch %s err = %v, want Forbidden", patch, err)
		}
	}
	if err := c.Patch(ctx, plainPod.DeepCopy(), client.RawPatch(types.JSONPatchType, []byte(`[{"op":"replace","path":"/metadata/labels/team","value":"platform"}]`))); err != nil {
		t.Fatalf("JSON patch custom label failed: %v", err)
	}

	sa := &statefulApplyConfig{}
	if err := c.Apply(ctx, sa, client.FieldOwner("my-module")); err != nil {
		t.Fatalf("apply configmap: %v", err)
	}
	if sa.calls != 1 {
		t.Fatalf("ApplyConfiguration marshaled %d times, want 1", sa.calls)
	}

	// Apply propagates server response fields back into the original ApplyConfiguration.
	cmApply := applycorev1.ConfigMap("plain", "poseidon")
	if err := c.Apply(ctx, cmApply, client.FieldOwner("my-module")); err != nil {
		t.Fatalf("apply typed configmap: %v", err)
	}
	if cmApply.ResourceVersion == nil || *cmApply.ResourceVersion != "42" {
		t.Fatalf("Apply did not propagate resourceVersion back: %+v", cmApply.ResourceVersion)
	}

	// Unstructured ApplyConfiguration propagates server response without panicking on embedded *Unstructured.
	uAC := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata":   map[string]any{"name": "ac", "namespace": "poseidon-apps"},
	}}
	if err := c.Apply(ctx, client.ApplyConfigurationFromUnstructured(uAC), client.FieldOwner("my-module")); err != nil || uAC.GetResourceVersion() != "42" {
		t.Fatalf("unstructured Apply: err=%v rv=%q obj=%v", err, uAC.GetResourceVersion(), uAC.Object)
	}

	// SubResource.Apply with a separate SubResourceBody propagates server response into the routing configuration.
	subTarget := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata":   map[string]any{"name": "web", "namespace": "poseidon-apps"},
	}}
	subBody := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "autoscaling/v1",
		"kind":       "Scale",
		"metadata":   map[string]any{"name": "web", "namespace": "poseidon-apps"},
		"spec":       map[string]any{"replicas": int64(3)},
	}}
	if err := c.SubResource("scale").Apply(
		ctx,
		client.ApplyConfigurationFromUnstructured(subTarget),
		&client.SubResourceApplyOptions{SubResourceBody: client.ApplyConfigurationFromUnstructured(subBody)},
		client.FieldOwner("my-module"),
	); err != nil || subTarget.GetResourceVersion() != "42" {
		t.Fatalf("SubResource(scale).Apply separate body: err=%v rv=%q", err, subTarget.GetResourceVersion())
	}

	// Legitimate partial SSA on an existing Vessel binds live UID/RV and succeeds.
	partial := mapApplyConfig{
		"apiVersion": "poseidon.codes/v1alpha1",
		"kind":       "Vessel",
		"metadata":   map[string]any{"name": "v-prof", "namespace": "poseidon", "annotations": map[string]any{"ok": "1"}},
	}
	if err := c.Apply(ctx, partial, client.FieldOwner("my-module")); err != nil {
		t.Fatalf("legitimate partial SSA on Vessel failed: %v", err)
	}
	appliedRaw, err := json.Marshal(spy.applyObj)
	if err != nil {
		t.Fatalf("marshal spy applyObj: %v", err)
	}
	var appliedMap map[string]any
	if err := json.Unmarshal(appliedRaw, &appliedMap); err != nil {
		t.Fatalf("unmarshal spy applyObj: %v", err)
	}
	appliedMeta, _ := appliedMap["metadata"].(map[string]any)
	if appliedMeta["uid"] != "uid-prof-1" {
		t.Fatalf("forwarded Vessel SSA not bound to live UID: %s", string(appliedRaw))
	}
}
