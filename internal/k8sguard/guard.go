// Package k8sguard narrows a controller-runtime client to what a feature module may touch.
package k8sguard

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	kjson "sigs.k8s.io/json"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/ctxutil"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/podlayout"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// errVault is why a module's client refuses Secrets: the gateway's namespace holds every
// person's credentials, and the sessions namespace each vessel's agent token.
var errVault = errors.New("a module reaches Secrets only through Host.Vault()")

var errVesselDelete = errors.New("a module ends a session only through Host.Sessions().Delete")

const (
	kindVessel         = "Vessel"
	jsonKeyMetadata    = "metadata"
	jsonKeySpec        = "spec"
	jsonKeyTemplate    = "template"
	jsonKeyJobTemplate = "jobTemplate"
	jsonKeyLabels      = "labels"
	jsonKeyAnnotations = "annotations"
)

// RunPodConfigProvider exposes the deployment's canonical pod-mode run-pod configuration to Cluster.
type RunPodConfigProvider interface {
	RunPodConfig() (podlayout.RunPodConfig, bool)
}

// NoSecrets is c refusing every read and write of a core Secret outside own namespaces with a Forbidden error.
func NoSecrets(c client.Client, own ...string) client.Client {
	return NoSecretsWithRunPodConfig(c, nil, own...)
}

// NoSecretsWithRunPodConfig is NoSecrets admitting canonical pod-mode write-run pods matching cfg.
func NoSecretsWithRunPodConfig(c client.Client, cfg *podlayout.RunPodConfig, own ...string) client.Client {
	if c == nil {
		return nil
	}
	var cp *podlayout.RunPodConfig
	if cfg != nil {
		v := *cfg
		cp = &v
	}
	return noSecrets{
		inner:     c,
		own:       own,
		runPodCfg: cp,
	}
}

type noSecrets struct {
	inner     client.Client
	own       []string
	runPodCfg *podlayout.RunPodConfig
}

func (g noSecrets) Scheme() *runtime.Scheme { return g.inner.Scheme() }
func (g noSecrets) RESTMapper() meta.RESTMapper {
	return g.inner.RESTMapper()
}
func (g noSecrets) GroupVersionKindFor(obj runtime.Object) (schema.GroupVersionKind, error) {
	return g.inner.GroupVersionKindFor(obj)
}
func (g noSecrets) IsObjectNamespaced(obj runtime.Object) (bool, error) {
	return g.inner.IsObjectNamespaced(obj)
}

func (g noSecrets) allowedNamespace(ns string) bool {
	return ns != "" && slices.Contains(g.own, ns)
}

func (g noSecrets) refuse(obj runtime.Object, name, ns string) error {
	if g.allowedNamespace(ns) {
		return nil
	}
	if obj == nil {
		return forbidden(name)
	}
	switch obj.(type) {
	case *corev1.Secret, *corev1.SecretList:
		return forbidden(name)
	}
	gvk, err := g.GroupVersionKindFor(obj)
	if err != nil {
		gvk = obj.GetObjectKind().GroupVersionKind()
	}
	if gvk.Group == "" && (gvk.Kind == "Secret" || gvk.Kind == "SecretList") {
		return forbidden(name)
	}
	return nil
}

func (g noSecrets) refuseWrite(ctx context.Context, obj client.Object, allowLiveVesselSubset bool) error {
	if obj == nil {
		return forbidden("")
	}
	return g.refuseWriteAt(ctx, obj, g.kindOf(obj), obj.GetNamespace(), obj.GetName(), allowLiveVesselSubset)
}

func (g noSecrets) refuseWriteAt(
	ctx context.Context, obj client.Object, targetKind, ns, name string, allowLiveVesselSubset bool,
) error {
	if obj == nil {
		return forbidden(name)
	}
	if err := g.refuse(obj, name, ns); err != nil {
		return err
	}
	if g.allowedNamespace(ns) {
		return nil
	}
	ownKind := g.kindOf(obj)
	if v, ok := obj.(*poseidonv1alpha1.Vessel); ok {
		live, err := g.refuseVesselWrite(ctx, ns, name, vesselCheck{
			refs:          v.Spec.CredentialRefs,
			image:         &v.Spec.Image,
			platformImage: &v.Spec.PlatformImage,
			harness:       string(v.Spec.Harness),
			hasHarness:    true,
			provider:      string(v.Spec.Provider),
			hasProvider:   true,
			profile:       &v.Spec.Profile,
			ownerID:       &v.Spec.OwnerID,
			ownerEmail:    &v.Spec.OwnerEmail,
			snapshot:      v.Spec.Snapshot,
			hasSnapshot:   true,
			moduleImages:  v.Spec.ModuleImages,
			hasModules:    true,
			managedFields: v.ManagedFields,
		}, allowLiveVesselSubset)
		if err != nil {
			return err
		}
		if allowLiveVesselSubset {
			return checkVesselObjectPreconditions(obj, live, name)
		}
		return nil
	}
	if u, ok := obj.(*unstructured.Unstructured); ok {
		raw, err := json.Marshal(u.Object)
		if err != nil {
			return forbidden(name)
		}
		live, err := g.refuseJSONKinds(
			ctx, targetKind, ownKind, ns, name, raw, allowLiveVesselSubset, true, false, "", u.GetManagedFields(),
		)
		if err != nil {
			return err
		}
		if allowLiveVesselSubset && live != nil {
			return checkVesselObjectPreconditions(obj, live, name)
		}
		return nil
	}
	if targetKind == kindVessel || ownKind == kindVessel {
		raw, err := json.Marshal(obj)
		if err != nil {
			return forbidden(name)
		}
		live, err := g.refuseJSONSpec(
			ctx, kindVessel, ns, name, raw, allowLiveVesselSubset, true, false, "", obj.GetManagedFields(),
		)
		if err != nil {
			return err
		}
		if allowLiveVesselSubset && live != nil {
			return checkVesselObjectPreconditions(obj, live, name)
		}
		return nil
	}
	if ps := extractPodSpec(obj); ps != nil {
		if g.hasForbiddenWorkloadLabels(obj) || hasForbiddenWorkloadAnnotations(obj) {
			return forbidden(name)
		}
		if g.podSpecForbidden(ctx, cmp.Or(targetKind, ownKind), ns, name, obj.GetLabels(), ps) {
			return forbidden(name)
		}
	} else if isWorkloadKind(targetKind) || isWorkloadKind(ownKind) {
		raw, err := json.Marshal(obj)
		if err != nil {
			return forbidden(name)
		}
		_, err = g.refuseJSONKinds(ctx, targetKind, ownKind, ns, name, raw, allowLiveVesselSubset, true, false, "", nil)
		return err
	}
	return nil
}

type vesselCheck struct {
	refs               []poseidonv1alpha1.CredentialRef
	image              *string
	platformImage      *string
	harness            string
	hasHarness         bool
	provider           string
	hasProvider        bool
	profile            *string
	ownerID            *string
	ownerEmail         *string
	snapshot           *poseidonv1alpha1.Snapshot
	hasSnapshot        bool
	moduleImages       []poseidonv1alpha1.ModuleImage
	hasModules         bool
	managedFields      []metav1.ManagedFieldsEntry
	forbidManagedField bool
	isApply            bool
	fieldManager       string
	hasAnyLockedField  bool
}

var coreFieldManagers = []string{
	"poseidon-gateway", "poseidon-operator", "gateway", "manager",
	"Go-http-client", "controller-runtime",
}

var lockedVesselSpecFieldsV1 = []string{
	"f:credentialRefs", "f:image", "f:platformImage", "f:moduleImages",
	"f:harness", "f:provider", "f:profile",
	"f:ownerID", "f:ownerEmail", "f:snapshot",
}

var lockedVesselStatusFieldsV1 = []string{
	"f:authTokenSecret", "f:pvcName",
}

func isCoreFieldManager(manager string) bool {
	m := strings.TrimSpace(manager)
	if m == "" {
		return true
	}
	for _, core := range coreFieldManagers {
		if m == core || strings.HasPrefix(m, core+"/") {
			return true
		}
	}
	return false
}

func managedFieldsOwnsLocked(mfs []metav1.ManagedFieldsEntry, manager, subresource string, lockedKeys []string) bool {
	// Fail closed if ManagedFields were stripped (e.g. cache.TransformStripManagedFields),
	// since field ownership cannot be verified.
	if len(mfs) == 0 {
		return true
	}
	rootKey := "f:spec"
	if subresource == "status" {
		rootKey = "f:status"
	}
	for _, mf := range mfs {
		if mf.Manager != manager || mf.Subresource != subresource {
			continue
		}
		rawFields := mf.FieldsV1.GetRawBytes()
		if mf.FieldsV1 == nil || len(rawFields) == 0 {
			return true
		}
		var top map[string]json.RawMessage
		if err := kjson.UnmarshalCaseSensitivePreserveInts(rawFields, &top); err != nil {
			return true
		}
		rootRaw, ok := top[rootKey]
		if !ok {
			continue
		}
		var sub map[string]json.RawMessage
		if err := kjson.UnmarshalCaseSensitivePreserveInts(rootRaw, &sub); err != nil {
			return true
		}
		if len(sub) == 0 {
			return true
		}
		for _, k := range lockedKeys {
			if _, owns := sub[k]; owns {
				return true
			}
		}
	}
	return false
}

func jsonHasManagedFields(top map[string]json.RawMessage) bool {
	metaRaw, ok := top["metadata"]
	if !ok {
		return false
	}
	if bytes.Equal(bytes.TrimSpace(metaRaw), []byte("null")) {
		return true
	}
	var metaFields map[string]json.RawMessage
	if err := kjson.UnmarshalCaseSensitivePreserveInts(metaRaw, &metaFields); err != nil {
		return true
	}
	_, has := metaFields["managedFields"]
	return has
}

func (g noSecrets) refuseVesselWrite(
	ctx context.Context, ns, name string, vc vesselCheck, allowLiveSubset bool,
) (*poseidonv1alpha1.Vessel, error) {
	// Modules spawn Vessels through Host.Spawner(), never by creating a Vessel CR directly.
	if !allowLiveSubset {
		return nil, forbidden(name)
	}
	if vc.forbidManagedField {
		return nil, forbidden(name)
	}
	if ns == "" || name == "" {
		return nil, forbidden(name)
	}
	var live poseidonv1alpha1.Vessel
	if err := g.inner.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &live); err != nil {
		return nil, forbidden(name)
	}
	if len(vc.managedFields) > 0 && !reflect.DeepEqual(vc.managedFields, live.ManagedFields) {
		return nil, forbidden(name)
	}
	if vc.isApply {
		if vc.hasAnyLockedField || isCoreFieldManager(vc.fieldManager) ||
			managedFieldsOwnsLocked(live.ManagedFields, vc.fieldManager, "", lockedVesselSpecFieldsV1) {
			return nil, forbidden(name)
		}
		return &live, nil
	}
	for _, want := range vc.refs {
		if !slices.ContainsFunc(live.Spec.CredentialRefs, func(cur poseidonv1alpha1.CredentialRef) bool {
			return cur.SecretRef == want.SecretRef && maps.Equal(cur.EnvMapping, want.EnvMapping)
		}) {
			return nil, forbidden(name)
		}
	}
	// Every unprofiled Vessel mounts org env + auth token + SA token, so lock execution/identity fields on all Vessels.
	if lockedStringChanged(vc, &live) {
		return nil, forbidden(name)
	}
	if vc.hasHarness && vc.harness != string(live.Spec.Harness) {
		return nil, forbidden(name)
	}
	if vc.hasProvider && !sameProvider(vc.provider, string(live.Spec.Provider)) {
		return nil, forbidden(name)
	}
	if vc.hasSnapshot && !reflect.DeepEqual(vc.snapshot, live.Spec.Snapshot) {
		return nil, forbidden(name)
	}
	if vc.hasModules && !slices.Equal(vc.moduleImages, live.Spec.ModuleImages) {
		return nil, forbidden(name)
	}
	return &live, nil
}

func sameProvider(a, b string) bool {
	return a == b || moduleapi.IsNativeProvider(a) && moduleapi.IsNativeProvider(b)
}

// lockedStringChanged reports whether vc sets a locked string field of the spec to a new value.
func lockedStringChanged(vc vesselCheck, live *poseidonv1alpha1.Vessel) bool {
	for _, f := range []struct {
		want *string
		have string
	}{
		{vc.image, live.Spec.Image}, {vc.platformImage, live.Spec.PlatformImage}, {vc.profile, live.Spec.Profile},
		{vc.ownerID, live.Spec.OwnerID}, {vc.ownerEmail, live.Spec.OwnerEmail},
	} {
		if f.want != nil && *f.want != f.have {
			return true
		}
	}
	return false
}

func hasVesselLabel(labels map[string]string) bool {
	if len(labels) == 0 {
		return false
	}
	_, ok := labels[vesselspec.LabelVessel]
	return ok
}

func hasReservedCoreLabel(labels map[string]string, cfg *podlayout.RunPodConfig) bool {
	if len(labels) == 0 {
		return false
	}
	runKey := podlayout.DefaultRunLabelKey
	if cfg != nil {
		runKey = cfg.EffectiveRunLabelKey()
	}
	for k := range labels {
		if k == runKey || strings.HasPrefix(k, "app.kubernetes.io/") || strings.HasPrefix(k, "poseidon.codes/") {
			return true
		}
	}
	return false
}

func (g noSecrets) hasForbiddenWorkloadLabels(obj runtime.Object) bool {
	if metaObj, ok := obj.(metav1.Object); ok {
		if _, isPod := obj.(*corev1.Pod); isPod {
			if hasVesselLabel(metaObj.GetLabels()) {
				return true
			}
		} else if hasReservedCoreLabel(metaObj.GetLabels(), g.runPodCfg) {
			return true
		}
	}
	// Non-Pod workloads outside own namespaces may never carry core/run selector labels.
	forbiddenTemplate := func(labels map[string]string) bool {
		return hasReservedCoreLabel(labels, g.runPodCfg)
	}
	switch o := obj.(type) {
	case *corev1.PodTemplate:
		return forbiddenTemplate(o.Template.Labels)
	case *corev1.ReplicationController:
		return o.Spec.Template != nil && forbiddenTemplate(o.Spec.Template.Labels)
	case *appsv1.Deployment:
		return forbiddenTemplate(o.Spec.Template.Labels)
	case *appsv1.DaemonSet:
		return forbiddenTemplate(o.Spec.Template.Labels)
	case *appsv1.StatefulSet:
		return forbiddenTemplate(o.Spec.Template.Labels)
	case *appsv1.ReplicaSet:
		return forbiddenTemplate(o.Spec.Template.Labels)
	case *batchv1.Job:
		return forbiddenTemplate(o.Spec.Template.Labels)
	case *batchv1.CronJob:
		return forbiddenTemplate(o.Spec.JobTemplate.Labels) || forbiddenTemplate(o.Spec.JobTemplate.Spec.Template.Labels)
	}
	return false
}

const (
	legacyAppArmorAnnotationPrefix      = "container.apparmor.security.beta.kubernetes.io/"
	legacySeccompPodAnnotation          = "seccomp.security.alpha.kubernetes.io/pod"
	legacySeccompContainerAnnotatPrefix = "container.seccomp.security.alpha.kubernetes.io/"
)

func hasForbiddenSecurityAnnotation(annotations map[string]string) bool {
	for k, v := range annotations {
		if strings.HasPrefix(k, legacyAppArmorAnnotationPrefix) && v != "runtime/default" {
			return true
		}
		if (k == legacySeccompPodAnnotation || strings.HasPrefix(k, legacySeccompContainerAnnotatPrefix)) &&
			v != "runtime/default" && v != "docker/default" {
			return true
		}
	}
	return false
}

func hasForbiddenWorkloadAnnotations(obj runtime.Object) bool {
	if metaObj, ok := obj.(metav1.Object); ok && hasForbiddenSecurityAnnotation(metaObj.GetAnnotations()) {
		return true
	}
	switch o := obj.(type) {
	case *corev1.PodTemplate:
		return hasForbiddenSecurityAnnotation(o.Template.Annotations)
	case *corev1.ReplicationController:
		return o.Spec.Template != nil && hasForbiddenSecurityAnnotation(o.Spec.Template.Annotations)
	case *appsv1.Deployment:
		return hasForbiddenSecurityAnnotation(o.Spec.Template.Annotations)
	case *appsv1.DaemonSet:
		return hasForbiddenSecurityAnnotation(o.Spec.Template.Annotations)
	case *appsv1.StatefulSet:
		return hasForbiddenSecurityAnnotation(o.Spec.Template.Annotations)
	case *appsv1.ReplicaSet:
		return hasForbiddenSecurityAnnotation(o.Spec.Template.Annotations)
	case *batchv1.Job:
		return hasForbiddenSecurityAnnotation(o.Spec.Template.Annotations)
	case *batchv1.CronJob:
		return hasForbiddenSecurityAnnotation(o.Spec.JobTemplate.Annotations) ||
			hasForbiddenSecurityAnnotation(o.Spec.JobTemplate.Spec.Template.Annotations)
	}
	return false
}

func extractPodSpec(obj runtime.Object) *corev1.PodSpec {
	switch o := obj.(type) {
	case *corev1.Pod:
		return &o.Spec
	case *corev1.PodTemplate:
		return &o.Template.Spec
	case *corev1.ReplicationController:
		if o.Spec.Template != nil {
			return &o.Spec.Template.Spec
		}
	case *appsv1.Deployment:
		return &o.Spec.Template.Spec
	case *appsv1.DaemonSet:
		return &o.Spec.Template.Spec
	case *appsv1.StatefulSet:
		return &o.Spec.Template.Spec
	case *appsv1.ReplicaSet:
		return &o.Spec.Template.Spec
	case *batchv1.Job:
		return &o.Spec.Template.Spec
	case *batchv1.CronJob:
		return &o.Spec.JobTemplate.Spec.Template.Spec
	}
	return nil
}

// Outside a module's own namespaces, only explicit CA-certificate projections are admitted.
func isAllowedSecretVolume(_ string, items []corev1.KeyToPath) bool {
	if len(items) == 0 {
		return false
	}
	for _, it := range items {
		if it.Key != "ca.crt" && !strings.HasPrefix(it.Key, "POSEIDON_CA_CERT_") {
			return false
		}
	}
	return true
}

func checkVesselObjectPreconditions(obj client.Object, live *poseidonv1alpha1.Vessel, name string) error {
	if live == nil || obj == nil {
		return nil
	}
	if live.ResourceVersion != "" && obj.GetResourceVersion() != live.ResourceVersion {
		return forbidden(name)
	}
	if obj.GetUID() != "" && live.UID != "" && obj.GetUID() != live.UID {
		return forbidden(name)
	}
	return nil
}

func isAllowedServiceAccount(sa string, allowRunSA bool) bool {
	if sa == "" || sa == "default" {
		return true
	}
	return allowRunSA && sa == runspec.RunServiceAccount
}

func isWorkloadKind(kind string) bool {
	switch kind {
	case "", "Pod", "PodTemplate", "ReplicationController",
		"ReplicaSet", "Deployment", "DaemonSet", "StatefulSet",
		"Job", "CronJob":
		return true
	}
	return false
}

func selinuxForbidden(o *corev1.SELinuxOptions) bool {
	return o != nil && (o.Type != "" || o.User != "" || o.Role != "")
}

func windowsHostProcessForbidden(w *corev1.WindowsSecurityContextOptions) bool {
	return w != nil && w.HostProcess != nil && *w.HostProcess
}

func containerForbidden(
	envFrom []corev1.EnvFromSource, env []corev1.EnvVar, ports []corev1.ContainerPort, sc *corev1.SecurityContext,
) bool {
	for _, p := range ports {
		if p.HostPort != 0 {
			return true
		}
	}
	if sc != nil {
		if sc.Privileged != nil && *sc.Privileged {
			return true
		}
		if sc.AllowPrivilegeEscalation != nil && *sc.AllowPrivilegeEscalation {
			return true
		}
		if sc.ProcMount != nil && *sc.ProcMount == corev1.UnmaskedProcMount {
			return true
		}
		if sc.Capabilities != nil && len(sc.Capabilities.Add) > 0 {
			return true
		}
		if sc.SeccompProfile != nil && sc.SeccompProfile.Type == corev1.SeccompProfileTypeUnconfined {
			return true
		}
		if sc.AppArmorProfile != nil && sc.AppArmorProfile.Type == corev1.AppArmorProfileTypeUnconfined {
			return true
		}
		if selinuxForbidden(sc.SELinuxOptions) || windowsHostProcessForbidden(sc.WindowsOptions) {
			return true
		}
	}
	for _, ef := range envFrom {
		if ef.SecretRef != nil {
			return true
		}
	}
	for _, e := range env {
		if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil {
			return true
		}
	}
	return false
}

func volumeHasRunnerToken(v corev1.Volume) bool {
	if v.Projected == nil {
		return false
	}
	for _, src := range v.Projected.Sources {
		if src.ServiceAccountToken != nil && src.ServiceAccountToken.Audience == runspec.RunnerTokenAudience {
			return true
		}
	}
	return false
}

func volumeForbidden(v corev1.Volume, allowRunToken bool) bool {
	// Allowlist outside own namespaces: Pod Security "restricted" non-host/non-block volumes plus OCI image volumes.
	rem := v.VolumeSource
	if rem.EmptyDir != nil {
		rem.EmptyDir = nil
	}
	if rem.ConfigMap != nil {
		rem.ConfigMap = nil
	}
	if rem.DownwardAPI != nil {
		rem.DownwardAPI = nil
	}
	if rem.Image != nil {
		rem.Image = nil
	}
	if rem.Secret != nil {
		if !isAllowedSecretVolume(rem.Secret.SecretName, rem.Secret.Items) {
			return true
		}
		rem.Secret = nil
	}
	if rem.Projected != nil {
		for _, src := range rem.Projected.Sources {
			s := src
			if s.ConfigMap != nil {
				s.ConfigMap = nil
			}
			if s.DownwardAPI != nil {
				s.DownwardAPI = nil
			}
			if s.ClusterTrustBundle != nil {
				s.ClusterTrustBundle = nil
			}
			if s.Secret != nil {
				if !isAllowedSecretVolume(s.Secret.Name, s.Secret.Items) {
					return true
				}
				s.Secret = nil
			}
			if s.ServiceAccountToken != nil {
				if s.ServiceAccountToken.Audience == runspec.RunnerTokenAudience && !allowRunToken {
					return true
				}
				s.ServiceAccountToken = nil
			}
			if !reflect.ValueOf(s).IsZero() {
				return true
			}
		}
		rem.Projected = nil
	}
	if rem.Ephemeral != nil {
		if rem.Ephemeral.VolumeClaimTemplate == nil ||
			rem.Ephemeral.VolumeClaimTemplate.Spec.DataSource != nil ||
			rem.Ephemeral.VolumeClaimTemplate.Spec.DataSourceRef != nil {
			return true
		}
		rem.Ephemeral = nil
	}
	if allowRunToken && rem.PersistentVolumeClaim != nil {
		rem.PersistentVolumeClaim = nil
	}
	return !reflect.ValueOf(rem).IsZero()
}

func podSpecMountsForbiddenSecret(ps *corev1.PodSpec, allowRunPod bool) bool {
	if ps.HostPID || ps.HostIPC || ps.HostNetwork {
		return true
	}
	if ps.SecurityContext != nil {
		if ps.SecurityContext.SeccompProfile != nil &&
			ps.SecurityContext.SeccompProfile.Type == corev1.SeccompProfileTypeUnconfined {
			return true
		}
		if ps.SecurityContext.AppArmorProfile != nil &&
			ps.SecurityContext.AppArmorProfile.Type == corev1.AppArmorProfileTypeUnconfined {
			return true
		}
		if selinuxForbidden(ps.SecurityContext.SELinuxOptions) ||
			windowsHostProcessForbidden(ps.SecurityContext.WindowsOptions) ||
			len(ps.SecurityContext.Sysctls) > 0 {
			return true
		}
	}
	if !isAllowedServiceAccount(ps.ServiceAccountName, allowRunPod) ||
		!isAllowedServiceAccount(ps.DeprecatedServiceAccount, allowRunPod) {
		return true
	}
	for _, c := range ps.InitContainers {
		if containerForbidden(c.EnvFrom, c.Env, c.Ports, c.SecurityContext) {
			return true
		}
	}
	for _, c := range ps.Containers {
		if containerForbidden(c.EnvFrom, c.Env, c.Ports, c.SecurityContext) {
			return true
		}
	}
	for _, c := range ps.EphemeralContainers {
		if c.TargetContainerName != "" || containerForbidden(c.EnvFrom, c.Env, c.Ports, c.SecurityContext) {
			return true
		}
	}
	for _, v := range ps.Volumes {
		if volumeForbidden(v, allowRunPod) {
			return true
		}
	}
	return false
}

func (g noSecrets) expectedRunPodPlacements(ctx context.Context, ns, vesselName string) []podlayout.RunPodPlacement {
	if g.runPodCfg == nil {
		return nil
	}
	isSbx := func(rt string) bool {
		return rt != "" && slices.Contains(g.runPodCfg.SandboxRuntimeClasses, rt)
	}
	sleeping := podlayout.RunPodPlacement{
		RuntimeClass: g.runPodCfg.RuntimeClass,
		Sandboxed:    isSbx(g.runPodCfg.RuntimeClass),
	}
	var vesselPod corev1.Pod
	err := g.inner.Get(ctx, client.ObjectKey{Namespace: ns, Name: vesselName}, &vesselPod)
	if apierrors.IsNotFound(err) {
		return []podlayout.RunPodPlacement{sleeping}
	}
	if err != nil {
		return nil
	}
	if vesselPod.Labels[vesselspec.LabelVessel] != vesselName {
		return nil
	}
	if vesselPod.Spec.NodeName == "" {
		if vesselPod.Status.Phase == corev1.PodSucceeded || vesselPod.Status.Phase == corev1.PodFailed {
			return []podlayout.RunPodPlacement{sleeping}
		}
		return nil
	}
	rt := ""
	if vesselPod.Spec.RuntimeClassName != nil {
		rt = *vesselPod.Spec.RuntimeClassName
	}
	sbx := rt != "" && (isSbx(rt) ||
		(vesselPod.Spec.SecurityContext != nil && vesselPod.Spec.SecurityContext.SeccompProfile == nil))
	awake := podlayout.RunPodPlacement{Node: vesselPod.Spec.NodeName, RuntimeClass: rt, Sandboxed: sbx}
	if vesselPod.Status.Phase == corev1.PodSucceeded || vesselPod.Status.Phase == corev1.PodFailed {
		return []podlayout.RunPodPlacement{sleeping, awake}
	}
	return []podlayout.RunPodPlacement{awake}
}

func (g noSecrets) isValidRunPod(
	ctx context.Context, kind, ns, name string, labels map[string]string, ps *corev1.PodSpec,
) bool {
	if g.runPodCfg == nil || kind != "Pod" || ns == "" || ps == nil {
		return false
	}
	runID, ok := runspec.RunOfPod(name)
	if !ok {
		return false
	}
	vName := labels[runspec.RunVesselLabel]
	if vName == "" || hasVesselLabel(labels) {
		return false
	}
	var live poseidonv1alpha1.Vessel
	if err := g.inner.Get(ctx, client.ObjectKey{Namespace: ns, Name: vName}, &live); err != nil ||
		live.Status.PVCName == "" {
		return false
	}
	for _, want := range g.expectedRunPodPlacements(ctx, ns, vName) {
		if podlayout.MatchesRunPodSpec(
			*g.runPodCfg, runID, ns, name, vName, live.Status.PVCName, live.Spec.Profile, labels, ps, want,
		) {
			return true
		}
	}
	return false
}

func (g noSecrets) podSpecForbidden(
	ctx context.Context, kind, ns, name string, labels map[string]string, ps *corev1.PodSpec,
) bool {
	requestsRunPriv := ps.ServiceAccountName == runspec.RunServiceAccount ||
		ps.DeprecatedServiceAccount == runspec.RunServiceAccount ||
		hasReservedCoreLabel(labels, g.runPodCfg)
	if !requestsRunPriv {
		for _, v := range ps.Volumes {
			if v.PersistentVolumeClaim != nil || volumeHasRunnerToken(v) {
				requestsRunPriv = true
				break
			}
		}
	}
	if requestsRunPriv {
		if !g.isValidRunPod(ctx, kind, ns, name, labels, ps) {
			return true
		}
		return podSpecMountsForbiddenSecret(ps, true)
	}
	return podSpecMountsForbiddenSecret(ps, false)
}

func (g noSecrets) refuseJSONKinds(
	ctx context.Context, targetKind, ownKind, ns, name string, raw []byte,
	allowLiveVesselSubset, isFullReplace, isApply bool, fieldManager string, managedFields []metav1.ManagedFieldsEntry,
) (*poseidonv1alpha1.Vessel, error) {
	var live *poseidonv1alpha1.Vessel
	if targetKind != "" {
		v, err := g.refuseJSONSpec(
			ctx, targetKind, ns, name, raw,
			allowLiveVesselSubset, isFullReplace, isApply, fieldManager, managedFields,
		)
		if err != nil {
			return nil, err
		}
		if v != nil {
			live = v
		}
	}
	if ownKind != "" && ownKind != targetKind {
		v, err := g.refuseJSONSpec(
			ctx, ownKind, ns, name, raw,
			allowLiveVesselSubset, isFullReplace, isApply, fieldManager, managedFields,
		)
		if err != nil {
			return nil, err
		}
		if v != nil {
			live = v
		}
	}
	if targetKind == "" && ownKind == "" {
		return g.refuseJSONSpec(
			ctx, "", ns, name, raw,
			allowLiveVesselSubset, isFullReplace, isApply, fieldManager, managedFields,
		)
	}
	return live, nil
}

func (g noSecrets) refuseJSONSpec(
	ctx context.Context, kind, ns, name string, raw []byte,
	allowLiveVesselSubset, isFullReplace, isApply bool, fieldManager string, managedFields []metav1.ManagedFieldsEntry,
) (*poseidonv1alpha1.Vessel, error) {
	var top map[string]json.RawMessage
	if err := kjson.UnmarshalCaseSensitivePreserveInts(raw, &top); err != nil {
		return nil, forbidden(name)
	}
	if kind == kindVessel {
		return g.refuseVesselJSONSpec(
			ctx, ns, name, top, allowLiveVesselSubset, isFullReplace, isApply, fieldManager, managedFields,
		)
	}
	if !isWorkloadKind(kind) {
		return nil, nil
	}
	return nil, g.refuseWorkloadJSONSpec(ctx, kind, ns, name, top, isFullReplace)
}

func (g noSecrets) refuseVesselJSONSpec(
	ctx context.Context, ns, name string, top map[string]json.RawMessage,
	allowLiveVesselSubset, isFullReplace, isApply bool, fieldManager string, managedFields []metav1.ManagedFieldsEntry,
) (*poseidonv1alpha1.Vessel, error) {
	forbidMF := !isFullReplace && jsonHasManagedFields(top)
	empty := ""
	specRaw, ok := top[jsonKeySpec]
	if !ok {
		if !isFullReplace {
			return g.refuseVesselWrite(ctx, ns, name, vesselCheck{
				forbidManagedField: forbidMF,
				isApply:            isApply,
				fieldManager:       fieldManager,
			}, allowLiveVesselSubset)
		}
		return g.refuseVesselWrite(ctx, ns, name, vesselCheck{
			image:         &empty,
			platformImage: &empty,
			hasHarness:    true,
			hasProvider:   true,
			profile:       &empty,
			ownerID:       &empty,
			ownerEmail:    &empty,
			hasSnapshot:   true,
			hasModules:    true,
			managedFields: managedFields,
		}, allowLiveVesselSubset)
	}
	if bytes.Equal(bytes.TrimSpace(specRaw), []byte("null")) {
		return nil, forbidden(name)
	}
	var spec struct {
		CredentialRefs []poseidonv1alpha1.CredentialRef `json:"credentialRefs"`
		Image          *string                          `json:"image"`
		PlatformImage  *string                          `json:"platformImage"`
		Harness        *string                          `json:"harness"`
		Provider       *string                          `json:"provider"`
		Profile        *string                          `json:"profile"`
		OwnerID        *string                          `json:"ownerID"`
		OwnerEmail     *string                          `json:"ownerEmail"`
		Snapshot       *poseidonv1alpha1.Snapshot       `json:"snapshot"`
		ModuleImages   []poseidonv1alpha1.ModuleImage   `json:"moduleImages"`
	}
	var rawFields map[string]json.RawMessage
	if err := kjson.UnmarshalCaseSensitivePreserveInts(specRaw, &rawFields); err != nil {
		return nil, forbidden(name)
	}
	if err := kjson.UnmarshalCaseSensitivePreserveInts(specRaw, &spec); err != nil {
		return nil, forbidden(name)
	}
	strField := func(key string, val *string) *string {
		if val != nil {
			return val
		}
		if _, present := rawFields[key]; present || isFullReplace {
			return &empty
		}
		return nil
	}
	hasAnyLocked := false
	lockedKeys := []string{
		"credentialRefs", "image", "platformImage", "moduleImages", "harness", "provider", "profile", "ownerID", "ownerEmail",
		"snapshot",
	}
	for _, k := range lockedKeys {
		if _, present := rawFields[k]; present {
			hasAnyLocked = true
			break
		}
	}
	vc := vesselCheck{
		refs:               spec.CredentialRefs,
		image:              strField("image", spec.Image),
		platformImage:      strField("platformImage", spec.PlatformImage),
		profile:            strField("profile", spec.Profile),
		ownerID:            strField("ownerID", spec.OwnerID),
		ownerEmail:         strField("ownerEmail", spec.OwnerEmail),
		snapshot:           spec.Snapshot,
		managedFields:      managedFields,
		forbidManagedField: forbidMF,
		isApply:            isApply,
		fieldManager:       fieldManager,
		hasAnyLockedField:  hasAnyLocked,
	}
	_, hasSnap := rawFields["snapshot"]
	vc.hasSnapshot = hasSnap || isFullReplace
	_, hasModules := rawFields["moduleImages"]
	vc.moduleImages, vc.hasModules = spec.ModuleImages, hasModules || isFullReplace
	if spec.Harness != nil {
		vc.harness, vc.hasHarness = *spec.Harness, true
	} else if _, present := rawFields["harness"]; present || isFullReplace {
		vc.harness, vc.hasHarness = "", true
	}
	if spec.Provider != nil {
		vc.provider, vc.hasProvider = *spec.Provider, true
	} else if _, present := rawFields["provider"]; present || isFullReplace {
		vc.provider, vc.hasProvider = "", true
	}
	return g.refuseVesselWrite(ctx, ns, name, vc, allowLiveVesselSubset)
}

func (g noSecrets) refuseWorkloadJSONSpec(
	ctx context.Context, kind, ns, name string, top map[string]json.RawMessage, isFullReplace bool,
) error {
	topLabels, err := g.refuseWorkloadJSONMetadata(kind, name, top, isFullReplace)
	if err != nil {
		return err
	}
	for _, path := range [][]string{
		{jsonKeySpec},
		{jsonKeyTemplate, jsonKeySpec},
		{jsonKeySpec, jsonKeyTemplate, jsonKeySpec},
		{jsonKeySpec, jsonKeyJobTemplate, jsonKeySpec, jsonKeyTemplate, jsonKeySpec},
	} {
		if sub := nestedJSON(top, path...); len(sub) > 0 {
			if err := g.refuseWorkloadJSONPodSpec(ctx, kind, ns, name, topLabels, sub, isFullReplace); err != nil {
				return err
			}
		}
	}
	if eph, ok := top["ephemeralContainers"]; ok {
		if !isFullReplace {
			return forbidden(name)
		}
		var ecs []corev1.EphemeralContainer
		if err := kjson.UnmarshalCaseSensitivePreserveInts(eph, &ecs); err != nil {
			return forbidden(name)
		}
		if podSpecMountsForbiddenSecret(&corev1.PodSpec{EphemeralContainers: ecs}, false) {
			return forbidden(name)
		}
	}
	return nil
}

func (g noSecrets) refuseWorkloadJSONMetadata(
	kind, name string, top map[string]json.RawMessage, isFullReplace bool,
) (map[string]string, error) {
	var topLabels map[string]string
	for _, labelPath := range [][]string{
		{jsonKeyMetadata, jsonKeyLabels},
		{jsonKeyTemplate, jsonKeyMetadata, jsonKeyLabels},
		{jsonKeySpec, jsonKeyTemplate, jsonKeyMetadata, jsonKeyLabels},
		{jsonKeySpec, jsonKeyJobTemplate, jsonKeyMetadata, jsonKeyLabels},
		{jsonKeySpec, jsonKeyJobTemplate, jsonKeySpec, jsonKeyTemplate, jsonKeyMetadata, jsonKeyLabels},
	} {
		if sub := nestedJSON(top, labelPath...); len(sub) > 0 && !bytes.Equal(bytes.TrimSpace(sub), []byte("null")) {
			var labels map[string]string
			if err := kjson.UnmarshalCaseSensitivePreserveInts(sub, &labels); err != nil {
				return nil, forbidden(name)
			}
			if hasVesselLabel(labels) {
				return nil, forbidden(name)
			}
			// Reject reserved core/run selector labels on non-Pod workloads, templates, and partial Pod patches.
			if hasReservedCoreLabel(labels, g.runPodCfg) && (len(labelPath) > 2 || kind != "Pod" || !isFullReplace) {
				return nil, forbidden(name)
			}
			if len(labelPath) == 2 {
				topLabels = labels
			}
		}
	}
	for _, annPath := range [][]string{
		{jsonKeyMetadata, jsonKeyAnnotations},
		{jsonKeyTemplate, jsonKeyMetadata, jsonKeyAnnotations},
		{jsonKeySpec, jsonKeyTemplate, jsonKeyMetadata, jsonKeyAnnotations},
		{jsonKeySpec, jsonKeyJobTemplate, jsonKeyMetadata, jsonKeyAnnotations},
		{jsonKeySpec, jsonKeyJobTemplate, jsonKeySpec, jsonKeyTemplate, jsonKeyMetadata, jsonKeyAnnotations},
	} {
		if sub := nestedJSON(top, annPath...); len(sub) > 0 && !bytes.Equal(bytes.TrimSpace(sub), []byte("null")) {
			var annotations map[string]string
			if err := kjson.UnmarshalCaseSensitivePreserveInts(sub, &annotations); err != nil {
				return nil, forbidden(name)
			}
			if hasForbiddenSecurityAnnotation(annotations) {
				return nil, forbidden(name)
			}
		}
	}
	return topLabels, nil
}

func (g noSecrets) refuseWorkloadJSONPodSpec(
	ctx context.Context, kind, ns, name string, topLabels map[string]string, sub json.RawMessage, isFullReplace bool,
) error {
	if !isFullReplace {
		var specFields map[string]json.RawMessage
		if err := kjson.UnmarshalCaseSensitivePreserveInts(sub, &specFields); err != nil {
			return forbidden(name)
		}
		locked := []string{
			"containers", "initContainers", "ephemeralContainers", "volumes", "serviceAccountName", "serviceAccount",
		}
		for _, k := range locked {
			if _, present := specFields[k]; present {
				return forbidden(name)
			}
		}
	}
	var ps corev1.PodSpec
	if err := kjson.UnmarshalCaseSensitivePreserveInts(sub, &ps); err != nil {
		return forbidden(name)
	}
	if g.podSpecForbidden(ctx, kind, ns, name, topLabels, &ps) {
		return forbidden(name)
	}
	return nil
}

func nestedJSON(top map[string]json.RawMessage, keys ...string) json.RawMessage {
	cur := top
	for i, k := range keys {
		raw, ok := cur[k]
		if !ok {
			return nil
		}
		if i == len(keys)-1 {
			return raw
		}
		var next map[string]json.RawMessage
		if err := kjson.UnmarshalCaseSensitivePreserveInts(raw, &next); err != nil {
			return nil
		}
		cur = next
	}
	return nil
}

func (g noSecrets) kindOf(obj client.Object) string {
	if obj == nil {
		return ""
	}
	if _, ok := obj.(*poseidonv1alpha1.Vessel); ok {
		return kindVessel
	}
	if gvk, err := g.GroupVersionKindFor(obj); err == nil && gvk.Kind != "" {
		return gvk.Kind
	}
	return obj.GetObjectKind().GroupVersionKind().Kind
}

// refuseLiveJSONWorkload evaluates an existing workload outside own namespaces without the
// run-pod creation exception so live run pods and core-labelled pods cannot be mutated.
func (g noSecrets) refuseLiveJSONWorkload(name string, raw []byte) error {
	var top map[string]json.RawMessage
	if err := kjson.UnmarshalCaseSensitivePreserveInts(raw, &top); err != nil {
		return forbidden(name)
	}
	for _, labelPath := range [][]string{
		{jsonKeyMetadata, jsonKeyLabels},
		{jsonKeyTemplate, jsonKeyMetadata, jsonKeyLabels},
		{jsonKeySpec, jsonKeyTemplate, jsonKeyMetadata, jsonKeyLabels},
		{jsonKeySpec, jsonKeyJobTemplate, jsonKeyMetadata, jsonKeyLabels},
		{jsonKeySpec, jsonKeyJobTemplate, jsonKeySpec, jsonKeyTemplate, jsonKeyMetadata, jsonKeyLabels},
	} {
		if sub := nestedJSON(top, labelPath...); len(sub) > 0 && !bytes.Equal(bytes.TrimSpace(sub), []byte("null")) {
			var labels map[string]string
			if err := kjson.UnmarshalCaseSensitivePreserveInts(sub, &labels); err != nil {
				return forbidden(name)
			}
			if hasReservedCoreLabel(labels, g.runPodCfg) {
				return forbidden(name)
			}
		}
	}
	for _, annPath := range [][]string{
		{jsonKeyMetadata, jsonKeyAnnotations},
		{jsonKeyTemplate, jsonKeyMetadata, jsonKeyAnnotations},
		{jsonKeySpec, jsonKeyTemplate, jsonKeyMetadata, jsonKeyAnnotations},
		{jsonKeySpec, jsonKeyJobTemplate, jsonKeyMetadata, jsonKeyAnnotations},
		{jsonKeySpec, jsonKeyJobTemplate, jsonKeySpec, jsonKeyTemplate, jsonKeyMetadata, jsonKeyAnnotations},
	} {
		if sub := nestedJSON(top, annPath...); len(sub) > 0 && !bytes.Equal(bytes.TrimSpace(sub), []byte("null")) {
			var annotations map[string]string
			if err := kjson.UnmarshalCaseSensitivePreserveInts(sub, &annotations); err != nil {
				return forbidden(name)
			}
			if hasForbiddenSecurityAnnotation(annotations) {
				return forbidden(name)
			}
		}
	}
	for _, path := range [][]string{
		{jsonKeySpec},
		{jsonKeyTemplate, jsonKeySpec},
		{jsonKeySpec, jsonKeyTemplate, jsonKeySpec},
		{jsonKeySpec, jsonKeyJobTemplate, jsonKeySpec, jsonKeyTemplate, jsonKeySpec},
	} {
		if sub := nestedJSON(top, path...); len(sub) > 0 && !bytes.Equal(bytes.TrimSpace(sub), []byte("null")) {
			var ps corev1.PodSpec
			if err := kjson.UnmarshalCaseSensitivePreserveInts(sub, &ps); err != nil {
				return forbidden(name)
			}
			if podSpecMountsForbiddenSecret(&ps, false) {
				return forbidden(name)
			}
		}
	}
	return nil
}

func (g noSecrets) refuseLiveWorkload(ctx context.Context, obj client.Object, kind, ns, name string) error {
	if g.allowedNamespace(ns) || !isWorkloadKind(kind) || kind == "" || ns == "" || name == "" || obj == nil {
		return nil
	}
	gvk, err := g.GroupVersionKindFor(obj)
	if err != nil || gvk.Empty() {
		gvk = obj.GetObjectKind().GroupVersionKind()
	}
	if gvk.Kind == "" {
		gvk.Kind = kind
	}
	if gvk.Empty() {
		return forbidden(name)
	}
	return g.refuseLiveWorkloadByGVK(ctx, gvk, ns, name)
}

func (g noSecrets) refuseLiveWorkloadByGVK(ctx context.Context, gvk schema.GroupVersionKind, ns, name string) error {
	if g.allowedNamespace(ns) || !isWorkloadKind(gvk.Kind) || gvk.Kind == "" || ns == "" || name == "" {
		return nil
	}
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(gvk)
	if err := g.inner.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, u); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return forbidden(name)
	}
	raw, err := json.Marshal(u.Object)
	if err != nil {
		return forbidden(name)
	}
	return g.refuseLiveJSONWorkload(name, raw)
}

func jsonPatchPathBlocked(raw string, blocked, blockedPrefixes []string) bool {
	p := strings.ToLower(strings.TrimSpace(raw))
	if p == "" || p == "/" {
		return true
	}
	for _, b := range blocked {
		if p == b || strings.HasPrefix(p, b+"/") || strings.HasPrefix(b+"/", p+"/") {
			return true
		}
	}
	for _, pref := range blockedPrefixes {
		if strings.HasPrefix(p, pref) || strings.HasPrefix(pref, p+"/") {
			return true
		}
	}
	return false
}

func refuseJSONPatch(data []byte, name string, blocked, blockedPrefixes []string) error {
	var ops []struct {
		Op   string `json:"op"`
		Path string `json:"path"`
		From string `json:"from"`
	}
	if err := kjson.UnmarshalCaseSensitivePreserveInts(data, &ops); err != nil {
		return forbidden(name)
	}
	for _, op := range ops {
		if jsonPatchPathBlocked(op.Path, blocked, blockedPrefixes) {
			return forbidden(name)
		}
		if op.From != "" && jsonPatchPathBlocked(op.From, blocked, blockedPrefixes) {
			return forbidden(name)
		}
		if strings.EqualFold(strings.TrimSpace(op.Op), "move") && strings.TrimSpace(op.From) == "" {
			return forbidden(name)
		}
	}
	return nil
}

func patchFieldManager(po *client.PatchOptions) string {
	if po == nil {
		return ""
	}
	if po.FieldManager != "" {
		return po.FieldManager
	}
	if po.Raw != nil {
		return po.Raw.FieldManager
	}
	return ""
}

func isApplyPatchType(pt types.PatchType) bool {
	return pt == types.ApplyPatchType || pt == types.ApplyCBORPatchType
}

func bindLiveVesselJSON(raw []byte, live *poseidonv1alpha1.Vessel, name string) ([]byte, error) {
	if live == nil || (live.UID == "" && live.ResourceVersion == "") {
		return raw, nil
	}
	var top map[string]any
	if err := kjson.UnmarshalCaseSensitivePreserveInts(raw, &top); err != nil {
		return nil, forbidden(name)
	}
	if top == nil {
		top = map[string]any{}
	}
	metaMap, ok := top["metadata"].(map[string]any)
	if !ok {
		if top["metadata"] != nil {
			return nil, forbidden(name)
		}
		metaMap = map[string]any{}
		top["metadata"] = metaMap
	}
	if live.UID != "" {
		if got, exists := metaMap["uid"]; exists && got != string(live.UID) {
			return nil, forbidden(name)
		}
		metaMap["uid"] = string(live.UID)
	}
	if live.ResourceVersion != "" {
		if got, exists := metaMap["resourceVersion"]; exists && got != live.ResourceVersion {
			return nil, forbidden(name)
		}
		metaMap["resourceVersion"] = live.ResourceVersion
	}
	out, err := json.Marshal(top)
	if err != nil {
		return nil, forbidden(name)
	}
	return out, nil
}

func bindLiveVesselJSONPatch(raw []byte, live *poseidonv1alpha1.Vessel, name string) ([]byte, error) {
	if live == nil || (live.UID == "" && live.ResourceVersion == "") {
		return raw, nil
	}
	var ops []json.RawMessage
	if err := kjson.UnmarshalCaseSensitivePreserveInts(raw, &ops); err != nil {
		return nil, forbidden(name)
	}
	var prefix []json.RawMessage
	if live.UID != "" {
		b, err := json.Marshal(map[string]any{"op": "test", "path": "/metadata/uid", "value": string(live.UID)})
		if err != nil {
			return nil, forbidden(name)
		}
		prefix = append(prefix, b)
	}
	if live.ResourceVersion != "" {
		b, err := json.Marshal(
			map[string]any{"op": "test", "path": "/metadata/resourceVersion", "value": live.ResourceVersion},
		)
		if err != nil {
			return nil, forbidden(name)
		}
		prefix = append(prefix, b)
	}
	out, err := json.Marshal(append(prefix, ops...))
	if err != nil {
		return nil, forbidden(name)
	}
	return out, nil
}

func (g noSecrets) refusePatchDataAt(
	ctx context.Context, obj client.Object, targetKind, ns, name string,
	pt types.PatchType, data []byte, fieldManager string,
) ([]byte, error) {
	if obj == nil {
		return nil, forbidden(name)
	}
	if err := g.refuse(obj, name, ns); err != nil {
		return nil, err
	}
	if g.allowedNamespace(ns) {
		return data, nil
	}
	ownKind := g.kindOf(obj)
	if ownKind != "" && isWorkloadKind(ownKind) {
		if err := g.refuseLiveWorkload(ctx, obj, ownKind, ns, name); err != nil {
			return nil, err
		}
	}
	if pt == types.JSONPatchType {
		checkKind := func(kind string) error {
			if kind != kindVessel && !isWorkloadKind(kind) {
				return nil
			}
			runKey := podlayout.DefaultRunLabelKey
			if g.runPodCfg != nil {
				runKey = g.runPodCfg.EffectiveRunLabelKey()
			}
			runKeyEscaped := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(runKey, "~", "~0"), "/", "~1"))
			blocked := []string{
				"/metadata/labels/poseidon.codes~1vessel",
				"/metadata/labels/poseidon.codes~1run-vessel",
				"/metadata/labels/" + runKeyEscaped,
				"/spec/volumes", "/spec/containers",
				"/spec/initcontainers", "/spec/ephemeralcontainers",
				"/spec/imagepullsecrets", "/spec/serviceaccountname", "/spec/serviceaccount",
				"/spec/securitycontext", "/spec/hostpid", "/spec/hostipc", "/spec/hostnetwork",
				"/spec/template", "/spec/jobtemplate", "/template", "/ephemeralcontainers",
			}
			// Core Services, NetworkPolicies, and pods/log select on app.kubernetes.io/* and poseidon.codes/*;
			// legacy AppArmor and seccomp annotations can override PodSecurityContext profiles.
			blockedPrefixes := []string{
				"/metadata/labels/app.kubernetes.io~1",
				"/metadata/labels/poseidon.codes~1",
				"/metadata/annotations/container.apparmor.security.beta.kubernetes.io~1",
				"/metadata/annotations/seccomp.security.alpha.kubernetes.io~1pod",
				"/metadata/annotations/container.seccomp.security.alpha.kubernetes.io~1",
			}
			if kind == kindVessel {
				blockedPrefixes = nil
				blocked = []string{
					"/metadata/managedfields", "/metadata/uid", "/metadata/resourceversion",
					"/spec/credentialrefs", "/spec/image", "/spec/platformimage", "/spec/moduleimages",
					"/spec/harness", "/spec/provider", "/spec/profile",
					"/spec/ownerid", "/spec/owneremail", "/spec/snapshot",
				}
			}
			return refuseJSONPatch(data, name, blocked, blockedPrefixes)
		}
		if targetKind != "" {
			if err := checkKind(targetKind); err != nil {
				return nil, err
			}
		}
		if ownKind != "" && ownKind != targetKind {
			if err := checkKind(ownKind); err != nil {
				return nil, err
			}
		}
		if targetKind == "" && ownKind == "" {
			if err := checkKind(""); err != nil {
				return nil, err
			}
		}
		if targetKind == kindVessel || ownKind == kindVessel {
			if ns == "" || name == "" {
				return nil, forbidden(name)
			}
			var live poseidonv1alpha1.Vessel
			if err := g.inner.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &live); err != nil {
				return nil, forbidden(name)
			}
			return bindLiveVesselJSONPatch(data, &live, name)
		}
		return data, nil
	}
	live, err := g.refuseJSONKinds(
		ctx, targetKind, ownKind, ns, name, data, true, false, isApplyPatchType(pt), fieldManager, nil,
	)
	if err != nil {
		return nil, err
	}
	return bindLiveVesselJSON(data, live, name)
}

// refuseVesselDelete keeps a module from deleting a Vessel CR directly, which would skip the work
// record, chat archive and pod-key cleanup core runs when a session ends.
func (g noSecrets) refuseVesselDelete(obj client.Object, name string) error {
	if g.kindOf(obj) != kindVessel {
		return nil
	}
	vessels := poseidonv1alpha1.GroupVersion.WithResource("vessels").GroupResource()
	return apierrors.NewForbidden(vessels, name, errVesselDelete)
}

func forbidden(name string) error {
	return apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, name, errVault)
}

func copyBackStruct(dst, src any) {
	dv, sv := reflect.ValueOf(dst), reflect.ValueOf(src)
	if dv.Kind() == reflect.Pointer && sv.Kind() == reflect.Pointer &&
		!dv.IsNil() && !sv.IsNil() && dv.Type() == sv.Type() {
		dv.Elem().Set(sv.Elem())
	}
}

func unmarshalZeroing(raw []byte, dst any) error {
	if _, custom := dst.(json.Unmarshaler); !custom {
		if rv := reflect.ValueOf(dst); rv.Kind() == reflect.Pointer && !rv.IsNil() {
			elem := rv.Elem()
			if elem.Kind() == reflect.Struct {
				rt := elem.Type()
				for i := range rt.NumField() {
					if rt.Field(i).IsExported() {
						elem.Field(i).Set(reflect.Zero(rt.Field(i).Type))
					}
				}
			} else {
				elem.Set(reflect.Zero(elem.Type()))
			}
		}
	}
	return json.Unmarshal(raw, dst)
}

func isConcreteTypedObject(obj client.Object) bool {
	switch obj.(type) {
	case *corev1.Pod, *corev1.PodTemplate, *corev1.ReplicationController,
		*corev1.ConfigMap, *corev1.Secret, *corev1.Service, *corev1.ServiceAccount,
		*corev1.Namespace, *corev1.Node, *corev1.PersistentVolumeClaim, *corev1.Event,
		*corev1.Binding,
		*appsv1.Deployment, *appsv1.DaemonSet, *appsv1.StatefulSet, *appsv1.ReplicaSet,
		*batchv1.Job, *batchv1.CronJob,
		*poseidonv1alpha1.Vessel, *metav1.PartialObjectMetadata:
		return true
	}
	return false
}

func isConcreteTypedObjectList(list client.ObjectList) bool {
	switch list.(type) {
	case *corev1.PodList, *corev1.PodTemplateList, *corev1.ReplicationControllerList,
		*corev1.ConfigMapList, *corev1.SecretList, *corev1.ServiceList, *corev1.ServiceAccountList,
		*corev1.NamespaceList, *corev1.NodeList, *corev1.PersistentVolumeClaimList, *corev1.EventList,
		*appsv1.DeploymentList, *appsv1.DaemonSetList, *appsv1.StatefulSetList, *appsv1.ReplicaSetList,
		*batchv1.JobList, *batchv1.CronJobList,
		*poseidonv1alpha1.VesselList, *metav1.PartialObjectMetadataList:
		return true
	}
	return false
}

func (g noSecrets) resolveGVKOnce(obj runtime.Object) schema.GroupVersionKind {
	if gvk, err := g.GroupVersionKindFor(obj); err == nil && gvk.Kind != "" && gvk.Version != "" {
		return gvk
	}
	return obj.GetObjectKind().GroupVersionKind()
}

// freezeObject materializes client.Objects once into an isolated copy (preserving scheme-registered
// Go types for protobuf encoding and using plain *unstructured.Unstructured otherwise) so stateful
// MarshalJSON, metadata getters, or concurrent writers cannot mutate the object after validation.
func (g noSecrets) freezeObject(obj client.Object) (client.Object, func() error, error) {
	if obj == nil {
		return nil, nil, nil
	}
	if isConcreteTypedObject(obj) {
		cp, ok := obj.DeepCopyObject().(client.Object)
		if !ok {
			return nil, nil, forbidden("")
		}
		return cp, func() error { copyBackStruct(obj, cp); return nil }, nil
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		return nil, nil, forbidden("")
	}
	var m map[string]any
	if err := kjson.UnmarshalCaseSensitivePreserveInts(raw, &m); err != nil {
		return nil, nil, forbidden("")
	}
	u := &unstructured.Unstructured{Object: m}
	gvk := u.GroupVersionKind()
	if gvk.Kind == "" || gvk.Version == "" {
		gvk = g.resolveGVKOnce(obj)
		if !gvk.Empty() {
			u.SetGroupVersionKind(gvk)
		}
	}
	if _, isUnstr := obj.(runtime.Unstructured); !isUnstr && !gvk.Empty() && g.Scheme() != nil {
		if freshObj, nerr := g.Scheme().New(gvk); nerr == nil {
			if fresh, ok := freshObj.(client.Object); ok && reflect.TypeOf(fresh) == reflect.TypeOf(obj) {
				if err := kjson.UnmarshalCaseSensitivePreserveInts(raw, fresh); err == nil {
					return fresh, func() error { copyBackStruct(obj, fresh); return nil }, nil
				}
			}
		}
	}
	propagate := func() error {
		if origU, ok := obj.(*unstructured.Unstructured); ok {
			origU.Object = u.Object
			return nil
		}
		if origU, ok := obj.(runtime.Unstructured); ok {
			origU.SetUnstructuredContent(u.Object)
			return nil
		}
		respRaw, merr := u.MarshalJSON()
		if merr != nil {
			return merr
		}
		return unmarshalZeroing(respRaw, obj)
	}
	return u, propagate, nil
}

// freezeReadObject materializes routing GVK and namespace/name once for Get/DeleteAllOf/SubResource.Get.
func (g noSecrets) freezeReadObject(obj client.Object, requireGVK bool) (client.Object, func() error, error) {
	if obj == nil {
		return nil, nil, nil
	}
	if isConcreteTypedObject(obj) {
		cp, ok := obj.DeepCopyObject().(client.Object)
		if !ok {
			return nil, nil, forbidden("")
		}
		return cp, func() error { copyBackStruct(obj, cp); return nil }, nil
	}
	gvk := g.resolveGVKOnce(obj)
	hasGVK := gvk.Kind != "" && gvk.Version != ""
	if requireGVK && !hasGVK {
		return nil, nil, forbidden("")
	}
	ns, name := obj.GetNamespace(), obj.GetName()
	if hasGVK {
		if _, isUnstr := obj.(runtime.Unstructured); !isUnstr && g.Scheme() != nil {
			if freshObj, err := g.Scheme().New(gvk); err == nil {
				if fresh, ok := freshObj.(client.Object); ok && reflect.TypeOf(fresh) == reflect.TypeOf(obj) {
					fresh.GetObjectKind().SetGroupVersionKind(gvk)
					fresh.SetNamespace(ns)
					fresh.SetName(name)
					return fresh, func() error { copyBackStruct(obj, fresh); return nil }, nil
				}
			}
		}
	}
	u := &unstructured.Unstructured{}
	if hasGVK {
		u.SetGroupVersionKind(gvk)
	}
	if ns != "" {
		u.SetNamespace(ns)
	}
	if name != "" {
		u.SetName(name)
	}
	propagate := func() error {
		if origU, ok := obj.(*unstructured.Unstructured); ok {
			origU.Object = u.Object
			return nil
		}
		if origU, ok := obj.(runtime.Unstructured); ok {
			origU.SetUnstructuredContent(u.Object)
			return nil
		}
		respRaw, merr := u.MarshalJSON()
		if merr != nil {
			return merr
		}
		return unmarshalZeroing(respRaw, obj)
	}
	return u, propagate, nil
}

// freezeObjectList materializes list routing GVK once for List.
func (g noSecrets) freezeObjectList(list client.ObjectList) (client.ObjectList, func() error, error) {
	if list == nil {
		return nil, nil, nil
	}
	if isConcreteTypedObjectList(list) {
		cp, ok := list.DeepCopyObject().(client.ObjectList)
		if !ok {
			return nil, nil, forbidden("")
		}
		return cp, func() error { copyBackStruct(list, cp); return nil }, nil
	}
	gvk := g.resolveGVKOnce(list)
	if gvk.Kind == "" || gvk.Version == "" {
		return nil, nil, forbidden("")
	}
	if _, isUnstr := list.(runtime.Unstructured); !isUnstr && g.Scheme() != nil {
		if freshObj, err := g.Scheme().New(gvk); err == nil {
			if fresh, ok := freshObj.(client.ObjectList); ok && reflect.TypeOf(fresh) == reflect.TypeOf(list) {
				fresh.GetObjectKind().SetGroupVersionKind(gvk)
				return fresh, func() error { copyBackStruct(list, fresh); return nil }, nil
			}
		}
	}
	ul := &unstructured.UnstructuredList{}
	ul.SetGroupVersionKind(gvk)
	propagate := func() error {
		if origUL, ok := list.(*unstructured.UnstructuredList); ok {
			origUL.Object = ul.Object
			origUL.Items = ul.Items
			return nil
		}
		if origU, ok := list.(runtime.Unstructured); ok {
			origU.SetUnstructuredContent(ul.UnstructuredContent())
			return nil
		}
		respRaw, merr := ul.MarshalJSON()
		if merr != nil {
			return merr
		}
		return unmarshalZeroing(respRaw, list)
	}
	return ul, propagate, nil
}

func (g noSecrets) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	ctx = ctxutil.WithoutValues(ctx)
	goOpts := (&client.GetOptions{}).ApplyOptions(opts)
	frozen, propagate, err := g.freezeReadObject(obj, true)
	if err != nil {
		return err
	}
	if err := g.refuse(frozen, key.Name, key.Namespace); err != nil {
		return err
	}
	if err := g.inner.Get(ctx, key, frozen, goOpts); err != nil {
		return err
	}
	if propagate != nil {
		return propagate()
	}
	return nil
}

func (g noSecrets) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	ctx = ctxutil.WithoutValues(ctx)
	var lo client.ListOptions
	for _, o := range opts {
		o.ApplyToList(&lo)
	}
	frozen, propagate, err := g.freezeObjectList(list)
	if err != nil {
		return err
	}
	if err := g.refuse(frozen, "", lo.Namespace); err != nil {
		return err
	}
	if err := g.inner.List(ctx, frozen, &lo); err != nil {
		return err
	}
	if propagate != nil {
		return propagate()
	}
	return nil
}

func (g noSecrets) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	ctx = ctxutil.WithoutValues(ctx)
	co := (&client.CreateOptions{}).ApplyOptions(opts)
	frozen, propagate, err := g.freezeObject(obj)
	if err != nil {
		return err
	}
	if err := g.refuseWrite(ctx, frozen, false); err != nil {
		return err
	}
	if err := g.inner.Create(ctx, frozen, co); err != nil {
		return err
	}
	if propagate != nil {
		return propagate()
	}
	return nil
}

func (g noSecrets) Delete(ctx context.Context, obj client.Object, opts ...client.DeleteOption) error {
	ctx = ctxutil.WithoutValues(ctx)
	do := (&client.DeleteOptions{}).ApplyOptions(opts)
	if obj == nil {
		return forbidden("")
	}
	frozen, _, err := g.freezeObject(obj)
	if err != nil {
		return err
	}
	if err := g.refuse(frozen, frozen.GetName(), frozen.GetNamespace()); err != nil {
		return err
	}
	if err := g.refuseVesselDelete(frozen, frozen.GetName()); err != nil {
		return err
	}
	return g.inner.Delete(ctx, frozen, do)
}

func (g noSecrets) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	ctx = ctxutil.WithoutValues(ctx)
	uo := (&client.UpdateOptions{}).ApplyOptions(opts)
	frozen, propagate, err := g.freezeObject(obj)
	if err != nil {
		return err
	}
	if frozen != nil {
		if err := g.refuseLiveWorkload(ctx, frozen, g.kindOf(frozen), frozen.GetNamespace(), frozen.GetName()); err != nil {
			return err
		}
	}
	if err := g.refuseWrite(ctx, frozen, true); err != nil {
		return err
	}
	if err := g.inner.Update(ctx, frozen, uo); err != nil {
		return err
	}
	if propagate != nil {
		return propagate()
	}
	return nil
}

func (g noSecrets) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	ctx = ctxutil.WithoutValues(ctx)
	po := (&client.PatchOptions{}).ApplyOptions(opts)
	if obj == nil || patch == nil {
		return forbidden("")
	}
	pt := patch.Type()
	data, err := patch.Data(obj)
	if err != nil {
		return forbidden(obj.GetName())
	}
	frozen, propagate, err := g.freezeObject(obj)
	if err != nil {
		return err
	}
	bound, err := g.refusePatchDataAt(
		ctx, frozen, g.kindOf(frozen), frozen.GetNamespace(), frozen.GetName(),
		pt, bytes.Clone(data), patchFieldManager(po),
	)
	if err != nil {
		return err
	}
	if err := g.inner.Patch(ctx, frozen, client.RawPatch(pt, bound), po); err != nil {
		return err
	}
	if propagate != nil {
		return propagate()
	}
	return nil
}

func (g noSecrets) DeleteAllOf(ctx context.Context, obj client.Object, opts ...client.DeleteAllOfOption) error {
	ctx = ctxutil.WithoutValues(ctx)
	var do client.DeleteAllOfOptions
	for _, o := range opts {
		o.ApplyToDeleteAllOf(&do)
	}
	frozen, _, err := g.freezeReadObject(obj, true)
	if err != nil {
		return err
	}
	if err := g.refuse(frozen, "", do.Namespace); err != nil {
		return err
	}
	if err := g.refuseVesselDelete(frozen, ""); err != nil {
		return err
	}
	return g.inner.DeleteAllOf(ctx, frozen, &do)
}

func (g noSecrets) Status() client.SubResourceWriter {
	return noSecretsSubResource{g: g, inner: g.inner.SubResource("status"), subResource: "status", statusOnly: true}
}

func (g noSecrets) SubResource(subResource string) client.SubResourceClient {
	return noSecretsSubResource{
		g:           g,
		inner:       g.inner.SubResource(subResource),
		subResource: subResource,
		statusOnly:  subResource == "status",
		empty:       subResource == "",
	}
}

type noSecretsSubResource struct {
	g           noSecrets
	inner       client.SubResourceClient
	subResource string
	statusOnly  bool
	empty       bool
}

func subResourceTarget(obj, body client.Object) (ns, name string, err error) {
	objNS, bodyNS := obj.GetNamespace(), body.GetNamespace()
	name = cmp.Or(obj.GetName(), body.GetName())
	if bodyNS != "" && objNS != bodyNS {
		return "", "", forbidden(name)
	}
	return objNS, name, nil
}

var validSubResourceRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

func isValidSubResource(sub string) bool {
	return sub == "" || validSubResourceRe.MatchString(sub)
}

var clusterScopedKinds = map[string]bool{
	"APIService": true, "CertificateSigningRequest": true, "ClusterRole": true,
	"ClusterRoleBinding": true, "ClusterTrustBundle": true, "ComponentStatus": true,
	"CSIDriver": true, "CSINode": true, "CustomResourceDefinition": true, "DeviceClass": true,
	"FlowSchema": true, "IngressClass": true, "IPAddress": true,
	"MutatingWebhookConfiguration": true, "Namespace": true, "Node": true,
	"PersistentVolume": true, "PriorityClass": true, "PriorityLevelConfiguration": true,
	"ResourceSlice": true, "RuntimeClass": true, "SelfSubjectAccessReview": true,
	"SelfSubjectRulesReview": true, "ServiceCIDR": true, "StorageClass": true,
	"SubjectAccessReview": true, "TokenReview": true,
	"ValidatingAdmissionPolicy": true, "ValidatingAdmissionPolicyBinding": true,
	"ValidatingWebhookConfiguration": true, "VolumeAttachment": true,
}

func (g noSecrets) hasEmptyRESTMapper() bool {
	rm := g.RESTMapper()
	if rm == nil {
		return true
	}
	_, err := rm.RESTMapping(schema.GroupKind{Kind: "Pod"}, "v1")
	return meta.IsNoMatchError(err)
}

// scopedNS rejects non-empty namespaces on cluster-scoped targets and fails closed on scope errors
// before any own-namespace exemption can be granted.
func (g noSecrets) scopedNS(obj runtime.Object, ns string) (string, error) {
	if ns == "" {
		return "", nil
	}
	namespaced, err := g.IsObjectNamespaced(obj)
	if err == nil {
		if !namespaced {
			return "", forbidden("")
		}
		return ns, nil
	}
	// Unit tests using controller-runtime's fake.Client without WithRESTMapper leave RESTMapper empty.
	if g.hasEmptyRESTMapper() {
		kind := ""
		if co, ok := obj.(client.Object); ok {
			kind = g.kindOf(co)
		} else if gvk, gerr := g.GroupVersionKindFor(obj); gerr == nil {
			kind = gvk.Kind
		}
		if kind == "" || clusterScopedKinds[kind] {
			return "", forbidden("")
		}
		return ns, nil
	}
	return "", forbidden("")
}

func (g noSecrets) scopedNSByGVK(gv schema.GroupVersion, kind, ns string) (string, error) {
	if ns == "" {
		return "", nil
	}
	if kind == "" {
		return "", forbidden("")
	}
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(gv.WithKind(kind))
	return g.scopedNS(u, ns)
}

func (s noSecretsSubResource) Get(
	ctx context.Context, obj client.Object, subResource client.Object, opts ...client.SubResourceGetOption,
) error {
	ctx = ctxutil.WithoutValues(ctx)
	goOpts := (&client.SubResourceGetOptions{}).ApplyOptions(opts)
	if !isValidSubResource(s.subResource) {
		return forbidden("")
	}
	if obj == nil {
		return forbidden("")
	}
	frozenObj, _, err := s.g.freezeReadObject(obj, true)
	if err != nil {
		return err
	}
	frozenSub, propSub, err := s.g.freezeReadObject(subResource, false)
	if err != nil {
		return err
	}
	effNS, effName := frozenObj.GetNamespace(), frozenObj.GetName()
	if frozenSub != nil {
		effNS, effName, err = subResourceTarget(frozenObj, frozenSub)
		if err != nil {
			return err
		}
	}
	if effNS, err = s.g.scopedNS(frozenObj, effNS); err != nil {
		return err
	}
	if s.isForbiddenSubResource(effNS) {
		return forbidden(effName)
	}
	if err := s.g.refuse(frozenObj, frozenObj.GetName(), frozenObj.GetNamespace()); err != nil {
		return err
	}
	if frozenSub != nil {
		if err := s.g.refuse(frozenSub, effName, effNS); err != nil {
			return err
		}
	}
	if err := s.inner.Get(ctx, frozenObj, frozenSub, goOpts); err != nil {
		return err
	}
	if propSub != nil {
		return propSub()
	}
	return nil
}

func (s noSecretsSubResource) isForbiddenSubResource(ns string) bool {
	if s.g.allowedNamespace(ns) {
		return false
	}
	switch s.subResource {
	case "token", "ephemeralcontainers", "binding", "log", "proxy", "exec", "attach", "portforward":
		return true
	}
	return false
}

func (s noSecretsSubResource) Create(
	ctx context.Context, obj client.Object, subResource client.Object, opts ...client.SubResourceCreateOption,
) error {
	ctx = ctxutil.WithoutValues(ctx)
	co := (&client.SubResourceCreateOptions{}).ApplyOptions(opts)
	if !isValidSubResource(s.subResource) {
		return forbidden("")
	}
	if obj == nil {
		return forbidden("")
	}
	frozenObj, propObj, err := s.g.freezeObject(obj)
	if err != nil {
		return err
	}
	frozenSub, propSub, err := s.g.freezeObject(subResource)
	if err != nil {
		return err
	}
	effNS, effName := frozenObj.GetNamespace(), frozenObj.GetName()
	if frozenSub != nil {
		effNS, effName, err = subResourceTarget(frozenObj, frozenSub)
		if err != nil {
			return err
		}
	}
	if effNS, err = s.g.scopedNS(frozenObj, effNS); err != nil {
		return err
	}
	if s.isForbiddenSubResource(effNS) {
		return forbidden(effName)
	}
	targetKind := s.g.kindOf(frozenObj)
	if err := s.g.refuse(frozenObj, frozenObj.GetName(), frozenObj.GetNamespace()); err != nil {
		return err
	}
	if s.statusOnly {
		if frozenSub != nil {
			if err := s.g.refuse(frozenSub, effName, effNS); err != nil {
				return err
			}
			if err := s.g.refuseVesselStatusMutation(ctx, frozenSub, targetKind, effNS, effName); err != nil {
				return err
			}
		} else if err := s.g.refuseVesselStatusMutation(ctx, frozenObj, targetKind, effNS, effName); err != nil {
			return err
		}
	} else {
		if err := s.g.refuseLiveWorkload(ctx, frozenObj, targetKind, effNS, effName); err != nil {
			return err
		}
		if frozenSub != nil {
			if bodyKind := s.g.kindOf(frozenSub); bodyKind != "" && isWorkloadKind(bodyKind) {
				if err := s.g.refuseLiveWorkload(ctx, frozenSub, bodyKind, effNS, effName); err != nil {
					return err
				}
			}
			if err := s.g.refuseWriteAt(ctx, frozenSub, targetKind, effNS, effName, false); err != nil {
				return err
			}
		} else if err := s.g.refuseWrite(ctx, frozenObj, !s.empty); err != nil {
			return err
		}
	}
	if err := s.inner.Create(ctx, frozenObj, frozenSub, co); err != nil {
		return err
	}
	if propSub != nil {
		return propSub()
	}
	if frozenSub == nil && propObj != nil {
		return propObj()
	}
	return nil
}

func (s noSecretsSubResource) Update(
	ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption,
) error {
	ctx = ctxutil.WithoutValues(ctx)
	uo := (&client.SubResourceUpdateOptions{}).ApplyOptions(opts)
	if !isValidSubResource(s.subResource) {
		return forbidden("")
	}
	if obj == nil {
		return forbidden("")
	}
	frozenObj, propObj, err := s.g.freezeObject(obj)
	if err != nil {
		return err
	}
	frozenBody, propBody, err := s.g.freezeObject(uo.SubResourceBody)
	if err != nil {
		return err
	}
	uo.SubResourceBody = frozenBody
	effNS, effName := frozenObj.GetNamespace(), frozenObj.GetName()
	if frozenBody != nil {
		effNS, effName, err = subResourceTarget(frozenObj, frozenBody)
		if err != nil {
			return err
		}
	}
	if effNS, err = s.g.scopedNS(frozenObj, effNS); err != nil {
		return err
	}
	if s.isForbiddenSubResource(effNS) {
		return forbidden(effName)
	}
	targetKind := s.g.kindOf(frozenObj)
	if err := s.g.refuse(frozenObj, frozenObj.GetName(), frozenObj.GetNamespace()); err != nil {
		return err
	}
	if s.statusOnly {
		if frozenBody != nil {
			if err := s.g.refuse(frozenBody, effName, effNS); err != nil {
				return err
			}
			if err := s.g.refuseVesselStatusMutation(ctx, frozenBody, targetKind, effNS, effName); err != nil {
				return err
			}
		} else if err := s.g.refuseVesselStatusMutation(ctx, frozenObj, targetKind, effNS, effName); err != nil {
			return err
		}
	} else {
		if err := s.g.refuseLiveWorkload(ctx, frozenObj, targetKind, effNS, effName); err != nil {
			return err
		}
		if frozenBody != nil {
			if bodyKind := s.g.kindOf(frozenBody); bodyKind != "" && isWorkloadKind(bodyKind) {
				if err := s.g.refuseLiveWorkload(ctx, frozenBody, bodyKind, effNS, effName); err != nil {
					return err
				}
			}
			if err := s.g.refuseWriteAt(ctx, frozenBody, targetKind, effNS, effName, true); err != nil {
				return err
			}
		} else if err := s.g.refuseWrite(ctx, frozenObj, true); err != nil {
			return err
		}
	}
	if err := s.inner.Update(ctx, frozenObj, uo); err != nil {
		return err
	}
	if propBody != nil {
		return propBody()
	}
	if frozenBody == nil && propObj != nil {
		return propObj()
	}
	return nil
}

func (g noSecrets) refuseVesselStatusMutation(
	ctx context.Context, obj client.Object, targetKind, ns, name string,
) error {
	if g.allowedNamespace(ns) || obj == nil {
		return nil
	}
	if isWorkloadKind(targetKind) || isWorkloadKind(g.kindOf(obj)) {
		return forbidden(name)
	}
	if v, ok := obj.(*poseidonv1alpha1.Vessel); ok {
		live, err := g.checkVesselStatusFields(ctx, ns, name, &v.Status.AuthTokenSecret, &v.Status.PVCName, false, "", false)
		if err != nil {
			return err
		}
		return checkVesselObjectPreconditions(obj, live, name)
	}
	if targetKind != kindVessel && g.kindOf(obj) != kindVessel {
		return nil
	}
	var raw []byte
	var err error
	if u, ok := obj.(*unstructured.Unstructured); ok {
		raw, err = json.Marshal(u.Object)
	} else {
		raw, err = json.Marshal(obj)
	}
	if err != nil {
		return forbidden(name)
	}
	live, err := g.refuseVesselStatusJSON(ctx, ns, name, raw, true, false, "")
	if err != nil {
		return err
	}
	return checkVesselObjectPreconditions(obj, live, name)
}

func (g noSecrets) checkVesselStatusFields(
	ctx context.Context, ns, name string, authTokenSecret, pvcName *string,
	isApply bool, fieldManager string, hasAnyLocked bool,
) (*poseidonv1alpha1.Vessel, error) {
	if ns == "" || name == "" {
		return nil, forbidden(name)
	}
	var live poseidonv1alpha1.Vessel
	if err := g.inner.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &live); err != nil {
		return nil, forbidden(name)
	}
	if isApply {
		if hasAnyLocked || isCoreFieldManager(fieldManager) ||
			managedFieldsOwnsLocked(live.ManagedFields, fieldManager, "status", lockedVesselStatusFieldsV1) {
			return nil, forbidden(name)
		}
		return &live, nil
	}
	if authTokenSecret != nil && *authTokenSecret != live.Status.AuthTokenSecret {
		return nil, forbidden(name)
	}
	if pvcName != nil && *pvcName != live.Status.PVCName {
		return nil, forbidden(name)
	}
	return &live, nil
}

func (g noSecrets) refuseVesselStatusJSON(
	ctx context.Context, ns, name string, raw []byte, isFullReplace, isApply bool, fieldManager string,
) (*poseidonv1alpha1.Vessel, error) {
	if g.allowedNamespace(ns) {
		return nil, nil
	}
	var top map[string]json.RawMessage
	if err := kjson.UnmarshalCaseSensitivePreserveInts(raw, &top); err != nil {
		return nil, forbidden(name)
	}
	if !isFullReplace && jsonHasManagedFields(top) {
		return nil, forbidden(name)
	}
	empty := ""
	statusRaw, ok := top["status"]
	if !ok {
		if isApply {
			return g.checkVesselStatusFields(ctx, ns, name, nil, nil, true, fieldManager, false)
		}
		if !isFullReplace {
			return g.checkVesselStatusFields(ctx, ns, name, nil, nil, false, "", false)
		}
		return g.checkVesselStatusFields(ctx, ns, name, &empty, &empty, false, "", false)
	}
	if bytes.Equal(bytes.TrimSpace(statusRaw), []byte("null")) {
		return nil, forbidden(name)
	}
	var rawFields map[string]json.RawMessage
	if err := kjson.UnmarshalCaseSensitivePreserveInts(statusRaw, &rawFields); err != nil {
		return nil, forbidden(name)
	}
	var st struct {
		AuthTokenSecret *string `json:"authTokenSecret"`
		PVCName         *string `json:"pvcName"`
	}
	if err := kjson.UnmarshalCaseSensitivePreserveInts(statusRaw, &st); err != nil {
		return nil, forbidden(name)
	}
	strField := func(key string, val *string) *string {
		if val != nil {
			return val
		}
		if _, present := rawFields[key]; present || isFullReplace {
			return &empty
		}
		return nil
	}
	_, hasAuth := rawFields["authTokenSecret"]
	_, hasPVC := rawFields["pvcName"]
	return g.checkVesselStatusFields(ctx, ns, name,
		strField("authTokenSecret", st.AuthTokenSecret),
		strField("pvcName", st.PVCName),
		isApply, fieldManager, hasAuth || hasPVC,
	)
}

func (g noSecrets) refuseVesselStatusPatchData(
	ctx context.Context, targetKind, bodyKind, ns, name string, pt types.PatchType, data []byte, fieldManager string,
) ([]byte, error) {
	if g.allowedNamespace(ns) {
		return data, nil
	}
	if isWorkloadKind(targetKind) || isWorkloadKind(bodyKind) {
		return nil, forbidden(name)
	}
	if targetKind != kindVessel && bodyKind != kindVessel {
		return data, nil
	}
	if pt == types.JSONPatchType {
		if err := refuseJSONPatch(data, name, []string{
			"/metadata/managedfields", "/metadata/uid", "/metadata/resourceversion",
			"/status/authtokensecret", "/status/pvcname",
		}, nil); err != nil {
			return nil, err
		}
		if ns == "" || name == "" {
			return nil, forbidden(name)
		}
		var live poseidonv1alpha1.Vessel
		if err := g.inner.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &live); err != nil {
			return nil, forbidden(name)
		}
		return bindLiveVesselJSONPatch(data, &live, name)
	}
	live, err := g.refuseVesselStatusJSON(ctx, ns, name, data, false, isApplyPatchType(pt), fieldManager)
	if err != nil {
		return nil, err
	}
	return bindLiveVesselJSON(data, live, name)
}

func (s noSecretsSubResource) Patch(
	ctx context.Context, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption,
) error {
	ctx = ctxutil.WithoutValues(ctx)
	po := (&client.SubResourcePatchOptions{}).ApplyOptions(opts)
	if !isValidSubResource(s.subResource) {
		return forbidden("")
	}
	if obj == nil || patch == nil {
		return forbidden("")
	}
	// Evaluate caller-controlled patch callbacks before inspecting routing object/body GVK and metadata.
	target := obj
	if po.SubResourceBody != nil {
		target = po.SubResourceBody
	}
	pt := patch.Type()
	data, err := patch.Data(target)
	if err != nil {
		return forbidden(obj.GetName())
	}
	cloned := bytes.Clone(data)
	frozenObj, propObj, err := s.g.freezeObject(obj)
	if err != nil {
		return err
	}
	frozenBody, propBody, err := s.g.freezeObject(po.SubResourceBody)
	if err != nil {
		return err
	}
	po.SubResourceBody = frozenBody
	frozenTarget := frozenObj
	if frozenBody != nil {
		frozenTarget = frozenBody
	}
	if err := s.g.refuse(frozenObj, frozenObj.GetName(), frozenObj.GetNamespace()); err != nil {
		return err
	}
	targetKind := s.g.kindOf(frozenObj)
	ns, name := frozenObj.GetNamespace(), frozenObj.GetName()
	bodyKind := targetKind
	if frozenBody != nil {
		ns, name, err = subResourceTarget(frozenObj, frozenBody)
		if err != nil {
			return err
		}
		if err := s.g.refuse(frozenBody, name, ns); err != nil {
			return err
		}
		bodyKind = s.g.kindOf(frozenBody)
	}
	if ns, err = s.g.scopedNS(frozenObj, ns); err != nil {
		return err
	}
	if s.isForbiddenSubResource(ns) {
		return forbidden(name)
	}
	fm := patchFieldManager(&po.PatchOptions)
	var bound []byte
	if s.statusOnly {
		bound, err = s.g.refuseVesselStatusPatchData(ctx, targetKind, bodyKind, ns, name, pt, cloned, fm)
		if err != nil {
			return err
		}
	} else {
		if err := s.g.refuseLiveWorkload(ctx, frozenObj, targetKind, ns, name); err != nil {
			return err
		}
		bound, err = s.g.refusePatchDataAt(ctx, frozenTarget, targetKind, ns, name, pt, cloned, fm)
		if err != nil {
			return err
		}
	}
	if err := s.inner.Patch(ctx, frozenObj, client.RawPatch(pt, bound), po); err != nil {
		return err
	}
	if propBody != nil {
		return propBody()
	}
	if frozenBody == nil && propObj != nil {
		return propObj()
	}
	return nil
}

func freezeApplyConfig(raw []byte) (runtime.ApplyConfiguration, error) {
	var obj map[string]any
	if err := kjson.UnmarshalCaseSensitivePreserveInts(raw, &obj); err != nil {
		return nil, err
	}
	return client.ApplyConfigurationFromUnstructured(&unstructured.Unstructured{Object: obj}), nil
}

func propagateApplyResult(frozen, orig runtime.ApplyConfiguration) error {
	if frozen == nil || orig == nil || reflect.ValueOf(orig).Kind() != reflect.Pointer {
		return nil
	}
	if ou, ok := orig.(runtime.Unstructured); ok {
		if fu, ok := frozen.(runtime.Unstructured); ok {
			ou.SetUnstructuredContent(runtime.DeepCopyJSON(fu.UnstructuredContent()))
			return nil
		}
	}
	raw, err := json.Marshal(frozen)
	if err != nil {
		return err
	}
	return unmarshalZeroing(raw, orig)
}

func (s noSecretsSubResource) Apply(
	ctx context.Context, obj runtime.ApplyConfiguration, opts ...client.SubResourceApplyOption,
) error {
	ctx = ctxutil.WithoutValues(ctx)
	ao := (&client.SubResourceApplyOptions{}).ApplyOpts(opts)
	if !isValidSubResource(s.subResource) {
		return forbidden("")
	}
	origBody := ao.SubResourceBody
	if origBody != nil {
		ns, name, kind, gv, frozenObj, err := s.g.refuseApplyTarget(obj)
		if err != nil {
			return err
		}
		if s.isForbiddenSubResource(ns) {
			return forbidden(name)
		}
		bodyNS, bodyName, frozenBody, err := s.g.refuseApplyAt(
			ctx, origBody, ns, name, kind, gv, s.statusOnly, ao.FieldManager,
		)
		if err != nil {
			return err
		}
		if s.isForbiddenSubResource(bodyNS) {
			return forbidden(bodyName)
		}
		ao.SubResourceBody = frozenBody
		if err := s.inner.Apply(ctx, frozenObj, ao); err != nil {
			return err
		}
		return propagateApplyResult(frozenObj, obj)
	}
	ns, name, frozenObj, err := s.g.refuseApplyAt(
		ctx, obj, "", "", "", schema.GroupVersion{}, s.statusOnly, ao.FieldManager,
	)
	if err != nil {
		return err
	}
	if s.isForbiddenSubResource(ns) {
		return forbidden(name)
	}
	if err := s.inner.Apply(ctx, frozenObj, ao); err != nil {
		return err
	}
	return propagateApplyResult(frozenObj, obj)
}

// refuseApplyTarget validates and freezes a SubResource().Apply target when SubResourceBody carries the payload.
func (g noSecrets) refuseApplyTarget(
	obj runtime.ApplyConfiguration,
) (ns, name, kind string, gv schema.GroupVersion, frozen runtime.ApplyConfiguration, err error) {
	if obj == nil {
		return "", "", "", schema.GroupVersion{}, nil, forbidden("")
	}
	var targetMeta struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Metadata   struct {
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"metadata"`
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		return "", "", "", schema.GroupVersion{}, nil, err
	}
	if err := kjson.UnmarshalCaseSensitivePreserveInts(raw, &targetMeta); err != nil {
		return "", "", "", schema.GroupVersion{}, nil, err
	}
	frozen, err = freezeApplyConfig(raw)
	if err != nil {
		return "", "", "", schema.GroupVersion{}, nil, forbidden(targetMeta.Metadata.Name)
	}
	ns, name, kind = targetMeta.Metadata.Namespace, targetMeta.Metadata.Name, strings.TrimSpace(targetMeta.Kind)
	gv, gvErr := schema.ParseGroupVersion(strings.TrimSpace(targetMeta.APIVersion))
	if kind == "" || gvErr != nil {
		return ns, name, kind, schema.GroupVersion{}, nil, forbidden(name)
	}
	if ns, err = g.scopedNSByGVK(gv, kind, ns); err != nil {
		return "", name, kind, schema.GroupVersion{}, nil, err
	}
	if g.allowedNamespace(ns) {
		return ns, name, kind, gv, frozen, nil
	}
	if gv.Group == "" && (kind == "Secret" || kind == "SecretList") {
		return ns, name, kind, schema.GroupVersion{}, nil, forbidden(name)
	}
	return ns, name, kind, gv, frozen, nil
}

func (g noSecrets) refuseApplyAt(
	ctx context.Context, obj runtime.ApplyConfiguration,
	fallbackNS, fallbackName, fallbackKind string, fallbackGV schema.GroupVersion,
	statusOnly bool, fieldManager string,
) (string, string, runtime.ApplyConfiguration, error) {
	if obj == nil {
		return "", "", nil, forbidden(fallbackName)
	}
	var applyMeta struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Metadata   struct {
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"metadata"`
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		return "", "", nil, err
	}
	if err := kjson.UnmarshalCaseSensitivePreserveInts(raw, &applyMeta); err != nil {
		return "", "", nil, err
	}
	name := cmp.Or(fallbackName, applyMeta.Metadata.Name)
	ns := applyMeta.Metadata.Namespace
	if fallbackKind != "" || fallbackNS != "" {
		if applyMeta.Metadata.Namespace != "" && applyMeta.Metadata.Namespace != fallbackNS {
			return fallbackNS, name, nil, forbidden(name)
		}
		ns = fallbackNS
	}
	kind := strings.TrimSpace(applyMeta.Kind)
	effKind := cmp.Or(fallbackKind, kind)
	if effKind == "" {
		return ns, name, nil, forbidden(name)
	}
	gv, err := schema.ParseGroupVersion(strings.TrimSpace(applyMeta.APIVersion))
	if err != nil {
		return ns, name, nil, forbidden(name)
	}
	scopeGV := gv
	if fallbackKind != "" {
		scopeGV = fallbackGV
	}
	if ns, err = g.scopedNSByGVK(scopeGV, effKind, ns); err != nil {
		return "", name, nil, err
	}
	if g.allowedNamespace(ns) {
		frozen, ferr := freezeApplyConfig(raw)
		if ferr != nil {
			return ns, name, nil, forbidden(name)
		}
		return ns, name, frozen, nil
	}
	if gv.Group == "" && (kind == "Secret" || kind == "SecretList" || effKind == "Secret" || effKind == "SecretList") {
		return ns, name, nil, forbidden(name)
	}
	var live *poseidonv1alpha1.Vessel
	if statusOnly {
		if isWorkloadKind(effKind) || isWorkloadKind(kind) {
			return ns, name, nil, forbidden(name)
		}
		if effKind == kindVessel || kind == kindVessel {
			live, err = g.refuseVesselStatusJSON(ctx, ns, name, raw, false, true, fieldManager)
			if err != nil {
				return ns, name, nil, err
			}
		}
	} else {
		liveGV := gv
		if fallbackKind != "" {
			liveGV = fallbackGV
		}
		if err := g.refuseLiveWorkloadByGVK(ctx, liveGV.WithKind(effKind), ns, name); err != nil {
			return ns, name, nil, err
		}
		live, err = g.refuseJSONKinds(ctx, fallbackKind, kind, ns, name, raw, true, false, true, fieldManager, nil)
		if err != nil {
			return ns, name, nil, err
		}
	}
	bound, err := bindLiveVesselJSON(raw, live, name)
	if err != nil {
		return ns, name, nil, err
	}
	frozen, err := freezeApplyConfig(bound)
	if err != nil {
		return ns, name, nil, forbidden(name)
	}
	return ns, name, frozen, nil
}

// Apply reads the configuration's kind from its JSON: apply configurations carry no Go type
// the scheme knows.
func (g noSecrets) Apply(ctx context.Context, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
	ctx = ctxutil.WithoutValues(ctx)
	ao := (&client.ApplyOptions{}).ApplyOptions(opts)
	_, _, frozen, err := g.refuseApplyAt(ctx, obj, "", "", "", schema.GroupVersion{}, false, ao.FieldManager)
	if err != nil {
		return err
	}
	if err := g.inner.Apply(ctx, frozen, ao); err != nil {
		return err
	}
	return propagateApplyResult(frozen, obj)
}

type cluster struct {
	inner moduleapi.Cluster
	own   []string
}

func (c cluster) SessionsNamespace() string     { return c.inner.SessionsNamespace() }
func (c cluster) ControlPlaneNamespace() string { return c.inner.ControlPlaneNamespace() }

func (c cluster) Client() client.Client {
	var cfg *podlayout.RunPodConfig
	if p, ok := c.inner.(RunPodConfigProvider); ok {
		if v, ok := p.RunPodConfig(); ok {
			cfg = &v
		}
	}
	return NoSecretsWithRunPodConfig(c.inner.Client(), cfg, c.own...)
}

func (c cluster) Vessel(ctx context.Context, name string) (moduleapi.VesselInfo, bool, error) {
	return c.inner.Vessel(ctxutil.WithoutValues(ctx), name)
}

func (c cluster) Parent(ctx context.Context, name string) (string, error) {
	return c.inner.Parent(ctxutil.WithoutValues(ctx), name)
}

func (c cluster) PodLogs(ctx context.Context, namespace, pod string, o moduleapi.PodLogOptions) (io.ReadCloser, error) {
	return c.inner.PodLogs(ctxutil.WithoutValues(ctx), namespace, pod, o)
}

func (c cluster) NodeStats(ctx context.Context, node string) (io.ReadCloser, error) {
	return c.inner.NodeStats(ctxutil.WithoutValues(ctx), node)
}

// NamespaceLogs reads a pod's log in any namespace; Cluster admits a module only to its own.
type NamespaceLogs interface {
	ReadPodLogs(ctx context.Context, namespace, pod string, o moduleapi.PodLogOptions) (io.ReadCloser, error)
}

// Cluster is c as a feature module reaches it: a client that refuses Secrets outside own namespaces,
// and PodLogs that also reads the namespaces the module runs pods in (own, from Manifest.NamespaceEnv).
func Cluster(c moduleapi.Cluster, own ...string) moduleapi.Cluster {
	if c == nil {
		return nil
	}
	cp, sess := c.ControlPlaneNamespace(), c.SessionsNamespace()
	var filtered []string
	for _, ns := range own {
		ns = strings.TrimSpace(ns)
		if ns == "" || ns == cp || ns == sess {
			if ns != "" {
				slog.Warn("k8sguard: dropping core namespace from module own namespaces", "namespace", ns)
			}
			continue
		}
		if !slices.Contains(filtered, ns) {
			filtered = append(filtered, ns)
		}
	}
	cl := cluster{inner: c, own: filtered}
	if r, ok := c.(NamespaceLogs); ok && len(filtered) > 0 {
		return ownLogs{cl, r, filtered}
	}
	return cl
}

type ownLogs struct {
	cluster
	logs NamespaceLogs
	own  []string
}

func (c ownLogs) PodLogs(ctx context.Context, namespace, pod string, o moduleapi.PodLogOptions) (io.ReadCloser, error) {
	ctx = ctxutil.WithoutValues(ctx)
	if namespace != "" && slices.Contains(c.own, namespace) {
		return c.logs.ReadPodLogs(ctx, namespace, pod, o)
	}
	return c.cluster.PodLogs(ctx, namespace, pod, o)
}
