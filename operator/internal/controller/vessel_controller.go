/*
Copyright 2026 Rapidata AG.
SPDX-License-Identifier: MIT
*/

package controller

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/harness"
	"github.com/RapidataAI/poseidon-core/pkg/machineprofile"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

const (
	// Guards non-owned resources (PVC and cert-manager exposure TLS Secret) on every deletion path.
	vesselFinalizer = "poseidon.codes/cleanup"

	defaultRetentionDuration = 14 * 24 * time.Hour

	// Bounds how long a sleeping vessel can keep a leaked exposure Ingress before the level check prunes it.
	maxIdleRequeue = 3 * time.Hour

	// Service port -> ttyd audit-proxy port; changing webServicePort breaks live ingresses and proxy targets.
	webServicePort     = 3000
	webServicePortName = "http"
	ttydContainerPort  = 7681

	wakeSignalWindow = 30 * time.Second
	maxStorageSize   = "50Gi"

	// Auto-resume budget in annotations (kept out of CRD status) so a boot-looping pod falls back to Sleeping.
	maxEvictResumes             = 3
	evictResumeWindow           = time.Hour
	evictResumeCountAnnotation  = "poseidon.codes/evict-resume-count"
	evictResumeWindowAnnotation = "poseidon.codes/evict-resume-window-start"
)

func wakeSignaled(vessel *poseidonv1alpha1.Vessel) bool {
	last, failed := vessel.Status.LastActivityTime, vessel.Status.CompletionTime
	if last == nil || time.Since(last.Time) >= wakeSignalWindow {
		return false
	}
	// Pod boot stamps predate failure; ignore them so a boot-looping Failed vessel never respawns forever.
	return vessel.Status.Phase != poseidonv1alpha1.VesselPhaseFailed || failed == nil || last.After(failed.Time)
}

func pendingPromptsDeliverable(vessel *poseidonv1alpha1.Vessel) bool {
	if len(vessel.Status.PendingPrompts) == 0 {
		return false
	}
	_, err := harness.For(string(vessel.Spec.Harness))
	return err == nil
}

// pendingDeliveryWake wakes a Sleeping (never Failed) vessel with deliverable queued work even if wakeSignalWindow elapsed.
func pendingDeliveryWake(vessel *poseidonv1alpha1.Vessel) bool {
	return vessel.Status.Phase == poseidonv1alpha1.VesselPhaseSleeping &&
		(pendingPromptsDeliverable(vessel) || len(vessel.Status.PendingRuns) > 0)
}

// pendingDeliveryBlocksSleep prevents idle-sleep from ping-ponging against pendingDeliveryWake.
func pendingDeliveryBlocksSleep(vessel *poseidonv1alpha1.Vessel) bool {
	return pendingPromptsDeliverable(vessel) || len(vessel.Status.PendingRuns) > 0
}

// evictResumeState enforces maxEvictResumes per evictResumeWindow; malformed annotations reset the window.
func evictResumeState(vessel *poseidonv1alpha1.Vessel, now time.Time) (allowed bool, windowStart string, count int) {
	ws := now
	if raw := vessel.Annotations[evictResumeWindowAnnotation]; raw != "" {
		if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
			ws = parsed
		}
	}
	c := 0
	if raw := vessel.Annotations[evictResumeCountAnnotation]; raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil {
			c = parsed
		}
	}
	if now.Sub(ws) > evictResumeWindow {
		ws, c = now, 0
	}
	if c >= maxEvictResumes {
		return false, ws.Format(time.RFC3339), c
	}
	return true, ws.Format(time.RFC3339), c + 1
}

func idleExpired(vessel *poseidonv1alpha1.Vessel) bool {
	if vessel.Spec.WarmPinned(time.Now()) || vessel.Status.RunInFlight(time.Now()) ||
		vessel.Status.BackgroundHeld(metav1.Now()) {
		return false
	}
	idleTimeout := time.Duration(vessel.Spec.TimeoutMinutes) * time.Minute
	var last time.Time
	switch {
	case vessel.Status.LastActivityTime != nil:
		last = vessel.Status.LastActivityTime.Time
	case vessel.Status.StartTime != nil:
		last = vessel.Status.StartTime.Time
	default:
		return false
	}
	// Busy/run heartbeats keep long autonomous turns alive; they stop advancing if a Stop hook drops.
	if hb := vessel.Status.LastBusyHeartbeat(); hb != nil && hb.After(last) {
		last = hb.Time
	}
	if rh := vessel.Status.RunHeartbeat; rh != nil && rh.After(last) {
		last = rh.Time
	}
	return time.Since(last) > idleTimeout
}

// reconcileSafeToEvict keeps the pod's cluster-autoscaler annotation in sync with activity without restarting it.
func (r *VesselReconciler) reconcileSafeToEvict(ctx context.Context, vessel *poseidonv1alpha1.Vessel, pod *corev1.Pod) error {
	desired := safeToEvictFor(vessel)
	if pod.Annotations[safeToEvictAnnotation] == desired {
		return nil
	}
	patch := client.MergeFrom(pod.DeepCopy())
	if pod.Annotations == nil {
		pod.Annotations = map[string]string{}
	}
	pod.Annotations[safeToEvictAnnotation] = desired
	return r.Patch(ctx, pod, patch)
}

// VesselPlatformConfig holds vessel image, platform mount, wake repinning, and dind sidecar settings.
type VesselPlatformConfig struct {
	VesselImage   string
	PlatformImage string
	// ModuleImage is Helm's images.modules reference; "{id}" in it names the module (vesselspec.ModuleImageRef).
	ModuleImage string
	// Modules ship vessel images (Helm modules.<id>.vesselImage): the enabled ones are stamped with the platform.
	Modules             []VesselModule
	PlatformMount       PlatformMount
	RepinPlatformOnWake bool
	Dind                Dind
}

// VesselPodConfig holds node scheduling, machine profiles, storage class, and injected pod env/secret config.
type VesselPodConfig struct {
	Scheduling          PodScheduling
	Machines            machineprofile.Set
	SessionStorageClass string
	ExtraEnv            []corev1.EnvVar
	OrgEnvSecret        string
	// PullSecret is the kubernetes.io/dockerconfigjson Secret vessel pods pull with and a dind
	// vessel's docker CLI logs in with; "" for none.
	PullSecret          string
	OrgCACertKeys       []string
	VCSHost             string
	VCSDefaultNamespace string
	AgentOTLPEndpoint   string
	Connectors          []runspec.Connector
}

// VesselCallbackConfig holds gateway callback URLs and write-run execution mode.
type VesselCallbackConfig struct {
	GatewayServiceURL string
	// DashboardURL is the gateway's public origin, where /chat/<vessel> opens; "" for none.
	DashboardURL     string
	RunnerGatewayURL string
	RunnerPods       bool
}

// VesselReconciler reconciles a Vessel object.
type VesselReconciler struct {
	client.Client
	APIReader client.Reader
	Scheme    *runtime.Scheme
	Clientset kubernetes.Interface
	Config    *rest.Config
	// BaseCtx binds detached title passes to the manager's shutdown signal.
	BaseCtx context.Context

	Platform  VesselPlatformConfig
	Exposure  ExposureSettings
	Pod       VesselPodConfig
	Callbacks VesselCallbackConfig

	Concurrency   int
	RetentionDays int
	Metrics       *obs.OperatorMetrics
	Tracer        *obs.OperatorTracer
	// CredentialRepairers run before each pod build, in order.
	CredentialRepairers []CredentialRepairer

	titleMu      sync.Mutex
	vesselTitles map[types.NamespacedName]vesselTitleState
	titleExec    func(ctx context.Context, namespace, podName, script string, stdin *strings.Reader, timeout time.Duration) error
	titleNow     func() time.Time
}

// +kubebuilder:rbac:groups=poseidon.codes,resources=vessels,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=poseidon.codes,resources=vessels/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=poseidon.codes,resources=vessels/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups="",resources=pods/log,verbs=get
// +kubebuilder:rbac:groups="",resources=pods/exec,verbs=create;get
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;update;delete
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;create;update;delete
// +kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies,verbs=get;list;watch;create;update;delete
// +kubebuilder:rbac:groups=gateway.networking.k8s.io,resources=gateways;httproutes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=cert-manager.io,resources=certificates,verbs=get;list;watch;create;update;delete

func (r *VesselReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	ctx = obs.WithReconcileStart(ctx, time.Now())
	result, err := r.reconcile(ctx, req)
	if err != nil {
		// Optimistic-concurrency conflicts requeue silently; any retry-terminating state must land in pre-exec writes.
		if errors.IsConflict(err) {
			logf.FromContext(ctx).V(1).Info("reconcile lost a write race, retrying",
				"vessel", req.Name, "conflict", err.Error())
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
		var v poseidonv1alpha1.Vessel
		_ = r.Get(ctx, req.NamespacedName, &v)
		r.Tracer.ReconcileFailed(ctx, obs.VesselRef{
			Name: req.Name,
			Kind: obs.VesselKind(v.Labels),
		}, err)
	}
	return result, err
}

func (r *VesselReconciler) reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var vessel poseidonv1alpha1.Vessel
	if err := r.Get(ctx, req.NamespacedName, &vessel); err != nil {
		if errors.IsNotFound(err) {
			r.forgetVesselTitle(req.NamespacedName)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	if !vessel.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, &vessel)
	}
	if controllerutil.AddFinalizer(&vessel, vesselFinalizer) {
		if err := r.Update(ctx, &vessel); err != nil {
			return ctrl.Result{}, err
		}
	}

	if startingUp(&vessel) {
		if err := r.ensureStartupTrace(ctx, &vessel); err != nil {
			return ctrl.Result{}, err
		}
		ctx = obs.ContextWithSpanLogger(ctx,
			obs.DecodeSpanContext(vessel.Annotations[vesselspec.StartupTraceAnnotation]))
	}

	return r.reconcileCli(ctx, &vessel)
}

// expandExistingPVC grows an existing session PVC when spec.storage.size exceeds its current request.
func (r *VesselReconciler) expandExistingPVC(ctx context.Context, vessel *poseidonv1alpha1.Vessel) {
	pvcName := vessel.Name + "-data"
	var existing corev1.PersistentVolumeClaim
	if err := r.Get(ctx, client.ObjectKey{Namespace: vessel.Namespace, Name: pvcName}, &existing); err != nil {
		return
	}
	r.growPVCIfNeeded(ctx, &existing, r.desiredStorageQuantity(vessel))
}

func (r *VesselReconciler) growPVCIfNeeded(ctx context.Context, existing *corev1.PersistentVolumeClaim, desired resource.Quantity) {
	// Swallow rejected expansions so an unsupported storage class cannot crash-loop reconcile.
	current := existing.Spec.Resources.Requests[corev1.ResourceStorage]
	if desired.Cmp(current) <= 0 {
		return
	}
	log := logf.FromContext(ctx)
	patched := existing.DeepCopy()
	patched.Spec.Resources.Requests[corev1.ResourceStorage] = desired
	if err := r.Patch(ctx, patched, client.MergeFrom(existing)); err != nil {
		log.Error(err, "expanding PVC failed; leaving it at current size",
			"pvc", existing.Name, "current", current.String(), "desired", desired.String())
		return
	}
	log.Info("expanded PVC", "pvc", existing.Name,
		"from", current.String(), "to", desired.String())
}

// ensurePVC creates the non-owned session PVC (grown online up to maxStorageSize) and returns its storage class.
func (r *VesselReconciler) ensurePVC(ctx context.Context, vessel *poseidonv1alpha1.Vessel) (string, error) {
	pvcName := vessel.Name + "-data"
	desired := r.desiredStorageQuantity(vessel)

	var existing corev1.PersistentVolumeClaim
	if err := r.Get(ctx, client.ObjectKey{Namespace: vessel.Namespace, Name: pvcName}, &existing); err == nil {
		if vessel.Status.PVCName != pvcName {
			if err := r.patchStatus(ctx, vessel, func() { vessel.Status.PVCName = pvcName }); err != nil {
				return "", fmt.Errorf("recording PVC name: %w", err)
			}
		}
		r.growPVCIfNeeded(ctx, &existing, desired)
		return storageClassOf(&existing), nil
	} else if !errors.IsNotFound(err) {
		return "", err
	}

	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      pvcName,
			Namespace: vessel.Namespace,
			Labels: map[string]string{
				appNameLabel:   appNameSession,
				managedByLabel: managedByPoseidon,
				vesselLabel:    vessel.Name,
			},
			Annotations: map[string]string{
				"poseidon.codes/last-active": time.Now().Format(time.RFC3339),
			},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: desired,
				},
			},
		},
	}
	if vessel.Spec.Storage != nil && vessel.Spec.Storage.StorageClass != "" {
		pvc.Spec.StorageClassName = &vessel.Spec.Storage.StorageClass
	} else if class := r.machineFor(vessel).sessionClass; class != "" {
		pvc.Spec.StorageClassName = &class
	}

	// No ownerReference: PVC must survive sleep/wake and is cleaned up by vesselFinalizer.
	if err := r.Create(ctx, pvc); err != nil {
		return "", fmt.Errorf("creating PVC: %w", err)
	}
	if vessel.Status.PVCName != pvcName {
		if err := r.patchStatus(ctx, vessel, func() { vessel.Status.PVCName = pvcName }); err != nil {
			return "", fmt.Errorf("recording PVC name: %w", err)
		}
	}
	return storageClassOf(pvc), nil
}

func storageClassOf(pvc *corev1.PersistentVolumeClaim) string {
	if pvc.Spec.StorageClassName == nil {
		return ""
	}
	return *pvc.Spec.StorageClassName
}

func (r *VesselReconciler) desiredStorageQuantity(vessel *poseidonv1alpha1.Vessel) resource.Quantity {
	size := vesselspec.DefaultStorageSize
	if vessel.Spec.Storage != nil && vessel.Spec.Storage.Size != "" {
		size = vessel.Spec.Storage.Size
	}
	q, err := resource.ParseQuantity(size)
	if err != nil {
		q = resource.MustParse(vesselspec.DefaultStorageSize)
	}
	if ceiling := resource.MustParse(maxStorageSize); q.Cmp(ceiling) > 0 {
		return ceiling
	}
	return q
}

func servicePortsEqual(a, b []corev1.ServicePort) bool {
	if len(a) != len(b) {
		return false
	}
	type portSpec struct {
		port      int32
		targetInt int32
		targetStr string
		protocol  corev1.Protocol
	}
	norm := func(p corev1.ServicePort) portSpec {
		proto := p.Protocol
		if proto == "" {
			proto = corev1.ProtocolTCP
		}
		ti, ts := p.TargetPort.IntVal, p.TargetPort.StrVal
		if ts == "" && ti == 0 {
			ti = p.Port
		}
		return portSpec{port: p.Port, targetInt: ti, targetStr: ts, protocol: proto}
	}
	set := make(map[string]portSpec, len(a))
	for _, p := range a {
		set[p.Name] = norm(p)
	}
	for _, p := range b {
		if want, ok := set[p.Name]; !ok || want != norm(p) {
			return false
		}
	}
	return true
}

func (r *VesselReconciler) checkRetention(ctx context.Context, vessel *poseidonv1alpha1.Vessel) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	var lastActive time.Time
	switch {
	case vessel.Status.LastActivityTime != nil:
		lastActive = vessel.Status.LastActivityTime.Time
	case vessel.Status.CompletionTime != nil:
		lastActive = vessel.Status.CompletionTime.Time
	case vessel.Status.StartTime != nil:
		lastActive = vessel.Status.StartTime.Time
	default:
		lastActive = vessel.CreationTimestamp.Time
	}

	r.Metrics.RecordRetentionAge(ctx, time.Since(lastActive), string(vessel.Status.Phase))

	remaining := r.retentionFor(vessel, lastActive) - time.Since(lastActive)
	if remaining > 0 {
		// Cap at maxIdleRequeue so sleeping vessels periodically re-run pruneExposuresAndCheckRetention.
		if remaining > maxIdleRequeue {
			remaining = maxIdleRequeue
		}
		return ctrl.Result{RequeueAfter: remaining}, nil
	}

	log.Info("retention expired, cleaning up interactive session", "vessel", vessel.Name)
	// ResourceVersion precondition aborts the delete if a keep landed after the cached read.
	rv := vessel.ResourceVersion
	if err := r.Delete(ctx, vessel, client.Preconditions{ResourceVersion: &rv}); err != nil && !errors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

func (r *VesselReconciler) pruneExposuresAndCheckRetention(ctx context.Context, vessel *poseidonv1alpha1.Vessel) (ctrl.Result, error) {
	if err := r.pruneExposureRoutes(ctx, vessel); err != nil {
		return ctrl.Result{}, fmt.Errorf("pruning exposure routes: %w", err)
	}
	// Ensure sleeping vessels still have a session route when gateway mode turns on so links wake them.
	if r.Exposure.gatewayMode() && r.Exposure.BaseDomain != "" {
		if err := r.ensureSessionRoute(ctx, vessel); err != nil {
			logf.FromContext(ctx).Error(err, "ensuring session route for a sleeping vessel", "vessel", vessel.Name)
		}
	}
	return r.checkRetention(ctx, vessel)
}

func (r *VesselReconciler) reconcileDelete(ctx context.Context, vessel *poseidonv1alpha1.Vessel) (ctrl.Result, error) {
	log := logf.FromContext(ctx)
	if !controllerutil.ContainsFinalizer(vessel, vesselFinalizer) {
		return ctrl.Result{}, nil
	}
	if err := r.cleanupExternalResources(ctx, vessel); err != nil {
		return ctrl.Result{}, err
	}
	controllerutil.RemoveFinalizer(vessel, vesselFinalizer)
	if err := r.Update(ctx, vessel); err != nil {
		return ctrl.Result{}, err
	}
	r.forgetVesselTitle(client.ObjectKeyFromObject(vessel))
	log.Info("vessel cleaned up and finalizer removed", "vessel", vessel.Name)
	return ctrl.Result{}, nil
}

// cleanupExternalResources idempotently deletes the non-owned PVC and cert-manager exposure TLS Secret.
func (r *VesselReconciler) cleanupExternalResources(ctx context.Context, vessel *poseidonv1alpha1.Vessel) error {
	log := logf.FromContext(ctx)
	pvcName := vessel.Status.PVCName
	if pvcName == "" {
		pvcName = vessel.Name + "-data"
	}
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: pvcName, Namespace: vessel.Namespace},
	}
	if err := r.Delete(ctx, pvc); err != nil && !errors.IsNotFound(err) {
		log.Error(err, "failed to delete PVC", "pvc", pvcName)
		return err
	}
	tlsSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: vessel.Name + sessionCertSecretSuffix, Namespace: vessel.Namespace},
	}
	if err := r.Delete(ctx, tlsSecret); err != nil && !errors.IsNotFound(err) {
		log.Error(err, "failed to delete exposure TLS secret", "secret", tlsSecret.Name)
		return err
	}
	return nil
}

func (r *VesselReconciler) updatePhase(ctx context.Context, vessel *poseidonv1alpha1.Vessel, phase poseidonv1alpha1.VesselPhase, reason string, extra ...func()) (ctrl.Result, error) {
	from := vessel.Status.Phase
	if from != phase &&
		(phase == poseidonv1alpha1.VesselPhaseSleeping || phase == poseidonv1alpha1.VesselPhaseFailed) {
		if err := r.pruneExposureRoutes(ctx, vessel); err != nil {
			return ctrl.Result{}, fmt.Errorf("pruning exposure routes: %w", err)
		}
	}
	if err := r.patchStatus(ctx, vessel, func() {
		for _, fn := range extra {
			fn()
		}
		vessel.Status.Phase = phase
		if phase == poseidonv1alpha1.VesselPhaseRunning {
			vessel.Status.FailureReason = ""
		}
		if phase != poseidonv1alpha1.VesselPhaseRunning {
			vessel.Status.ClearBusyActivity(metav1.Now())
			vessel.Status.SchedulingIssue = nil
		}
	}); err != nil {
		return ctrl.Result{}, err
	}
	if from != phase {
		r.Metrics.RecordVesselTransition(ctx, string(from), string(phase), reason)
		r.traceTransition(ctx, vessel, from, phase, reason)
	}
	return ctrl.Result{}, nil
}

// patchStatus merge-patches status; never mutate list-valued fields here (use Status().Update instead).
func (r *VesselReconciler) patchStatus(ctx context.Context, vessel *poseidonv1alpha1.Vessel, mutate func()) error {
	before := vessel.DeepCopy()
	mutate()
	if err := r.Status().Patch(ctx, vessel, client.MergeFrom(before)); err != nil {
		vessel.Status = *before.Status.DeepCopy()
		return err
	}
	return nil
}

func (r *VesselReconciler) reconcileCli(ctx context.Context, vessel *poseidonv1alpha1.Vessel) (ctrl.Result, error) {
	initialPhase := vessel.Status.Phase

	if vessel.Status.Phase == poseidonv1alpha1.VesselPhaseSleeping ||
		vessel.Status.Phase == poseidonv1alpha1.VesselPhaseFailed {
		if res, err := r.reconcileSleeping(ctx, vessel); err != nil {
			return ctrl.Result{}, err
		} else if res != nil {
			return *res, nil
		}
	} else if vessel.Status.PodName == "" && r.sandboxPlatformStale(vessel) {
		// Stamped by a gateway on another release during rollout: repin onto ours before boot.
		if err := r.repinOnWake(ctx, vessel, false); err != nil {
			return ctrl.Result{}, err
		}
	}

	pvcStorageClass, err := r.ensurePVC(ctx, vessel)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("ensuring PVC: %w", err)
	}
	if err := r.ensureCliService(ctx, vessel); err != nil {
		return ctrl.Result{}, fmt.Errorf("ensuring cli service: %w", err)
	}
	r.reconcileExposureSurface(ctx, vessel)

	if r.Callbacks.GatewayServiceURL != "" {
		if err := r.tracePhase(ctx, vessel, obs.SpanVesselCredentials, time.Now(),
			func(ctx context.Context) error {
				if err := r.ensureAuthTokenSecret(ctx, vessel); err != nil {
					return fmt.Errorf("ensuring auth token: %w", err)
				}
				return nil
			}); err != nil {
			return ctrl.Result{}, err
		}
	}

	if vessel.Status.PodName != "" && vessel.Status.Phase == poseidonv1alpha1.VesselPhaseRunning {
		return r.reconcileRunning(ctx, vessel)
	}
	return r.reconcileCreatePod(ctx, vessel, pvcStorageClass, initialPhase)
}

// reconcileSleeping handles Sleeping/Failed vessels. Returns (nil, nil) only when the vessel should fall
// through to wake and recreate its pod; every other exit returns a non-nil *ctrl.Result (even zero).
func (r *VesselReconciler) reconcileSleeping(ctx context.Context, vessel *poseidonv1alpha1.Vessel) (*ctrl.Result, error) {
	if !wakeSignaled(vessel) && !pendingDeliveryWake(vessel) {
		r.expandExistingPVC(ctx, vessel)
		res, err := r.pruneExposuresAndCheckRetention(ctx, vessel)
		return &res, err
	}
	if current, err := r.phaseIsCurrent(ctx, vessel); err != nil {
		return &ctrl.Result{}, err
	} else if !current {
		return &ctrl.Result{RequeueAfter: time.Second}, nil
	}
	logf.FromContext(ctx).Info("waking cli session", "vessel", vessel.Name, "previousPhase", vessel.Status.Phase,
		"pendingPrompts", len(vessel.Status.PendingPrompts))
	if vessel.Status.PodName != "" {
		// Delete any pod still holding vessel.Name and wait before recreating so Create won't collide.
		var oldPod corev1.Pod
		podKey := client.ObjectKey{Namespace: vessel.Namespace, Name: vessel.Status.PodName}
		switch err := r.livePod(ctx, podKey, &oldPod); {
		case err == nil:
			if oldPod.DeletionTimestamp == nil {
				if _, err := r.deletePodExact(ctx, &oldPod); err != nil {
					return &ctrl.Result{}, err
				}
			}
			return &ctrl.Result{RequeueAfter: 2 * time.Second}, nil
		case errors.IsNotFound(err):
		default:
			return &ctrl.Result{}, err
		}
	}
	if err := r.repinOnWake(ctx, vessel, true); err != nil {
		return &ctrl.Result{}, err
	}
	return nil, nil
}

// reconcileExposureSurface is best-effort: an exposure/ingress webhook failure costs a URL, never a pod.
func (r *VesselReconciler) reconcileExposureSurface(ctx context.Context, vessel *poseidonv1alpha1.Vessel) {
	if err := r.reconcileTCP(ctx, vessel); err != nil {
		logf.FromContext(ctx).Error(err, "TCP exposures not reconciled; continuing without them", "vessel", vessel.Name)
	}
	if err := r.tracePhase(ctx, vessel, obs.SpanVesselExposure, time.Now(),
		func(ctx context.Context) error {
			if err := r.reconcileExposures(ctx, vessel); err != nil {
				return err
			}
			url, exposed := vessel.Status.URL, r.desiredExposedURLs(vessel)
			if r.Exposure.gatewayMode() && r.Exposure.BaseDomain != "" {
				if err := r.ensureSessionRoute(ctx, vessel); err != nil {
					return fmt.Errorf("ensuring cli session route: %w", err)
				}
				url = fmt.Sprintf("%s://%s.%s/", r.Exposure.scheme(), vessel.Name, r.Exposure.BaseDomain)
			} else if url == "" {
				url = fmt.Sprintf("/sessions/%s/", vessel.Name)
			}
			if vessel.Status.URL == url && maps.Equal(vessel.Status.ExposedURLs, exposed) {
				return nil
			}
			return r.patchStatus(ctx, vessel, func() {
				vessel.Status.URL, vessel.Status.ExposedURLs = url, exposed
			})
		}); err != nil {
		logf.FromContext(ctx).Error(err, "exposure surface not reconciled; continuing to the pod without it",
			"vessel", vessel.Name)
	}
}

func (r *VesselReconciler) reconcileRunning(ctx context.Context, vessel *poseidonv1alpha1.Vessel) (ctrl.Result, error) {
	var pod corev1.Pod
	podKey := client.ObjectKey{Namespace: vessel.Namespace, Name: vessel.Status.PodName}
	err := r.Get(ctx, podKey, &pod)
	if errors.IsNotFound(err) || (err == nil && podTerminal(&pod)) {
		err = r.livePod(ctx, podKey, &pod)
	}
	if err != nil {
		if errors.IsNotFound(err) {
			return r.sleepLostPod(ctx, vessel, obs.ReasonPodVanished, nil)
		}
		return ctrl.Result{}, err
	}

	switch pod.Status.Phase {
	case corev1.PodRunning:
		return r.reconcileRunningPod(ctx, vessel, &pod)
	case corev1.PodFailed:
		return r.failCliPod(ctx, vessel, &pod, "")
	case corev1.PodSucceeded:
		// All containers exiting 0 on an external SIGTERM is a node drain.
		return r.sleepLostPod(ctx, vessel, obs.ReasonPodSucceeded, agentOOMKilledAt(&pod))
	default:
		if recycled, err := r.recycleIfCredentialWedged(ctx, vessel, &pod); err != nil {
			return ctrl.Result{}, err
		} else if recycled {
			return ctrl.Result{RequeueAfter: 2 * time.Second}, nil
		}
		if err := r.reconcileSchedulingIssue(ctx, vessel, &pod); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	}
}

func (r *VesselReconciler) reconcileRunningPod(ctx context.Context, vessel *poseidonv1alpha1.Vessel, pod *corev1.Pod) (ctrl.Result, error) {
	log := logf.FromContext(ctx)
	// restartPolicy Never: sidecars keep a pod Running after the agent container exits.
	if agentExited(pod) {
		return r.failCliPod(ctx, vessel, pod, "")
	}
	if vessel.Status.SchedulingIssue != nil {
		if err := r.reconcileSchedulingIssue(ctx, vessel, pod); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	if err := r.recordStartupOnce(ctx, vessel, pod); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.reconcileSafeToEvict(ctx, vessel, pod); err != nil {
		return ctrl.Result{}, err
	}
	r.kickVesselTitle(pod, vessel)

	if killed, err := r.drainEndedChats(ctx, vessel, pod); err != nil {
		return ctrl.Result{}, err
	} else if killed {
		return ctrl.Result{RequeueAfter: 2 * time.Second}, nil
	}
	if err := r.drainRetitles(ctx, vessel, pod); err != nil {
		return ctrl.Result{}, err
	}
	// Dispatch write-runs before prompt drain so an approved run never stalls behind a wedged prompt retry.
	if dispatched, err := r.drainRunQueue(ctx, vessel, pod); err != nil {
		return ctrl.Result{}, err
	} else if dispatched {
		return ctrl.Result{RequeueAfter: 2 * time.Second}, nil
	}
	if drained, err := r.drainPromptQueue(ctx, vessel, pod); isErrHarnessUnknown(err) {
		// Hold queue but fall through so stale-busy sweep and idle-sleep still run.
		log.Error(err, "prompt queue: held until the operator knows the harness", "vessel", vessel.Name)
	} else if err != nil {
		if isErrTmuxNotReady(err) {
			return ctrl.Result{RequeueAfter: 3 * time.Second}, nil
		}
		if isErrBootFailed(err) {
			return r.failCliPod(ctx, vessel, pod, "agent session never opened")
		}
		return ctrl.Result{}, err
	} else if drained {
		return ctrl.Result{RequeueAfter: 2 * time.Second}, nil
	}
	if _, err := r.sweepStaleBusyActivity(ctx, vessel, metav1.Now()); err != nil {
		return ctrl.Result{}, err
	}
	if idleExpired(vessel) && !pendingDeliveryBlocksSleep(vessel) {
		log.Info("cli session idle, putting to sleep", "vessel", vessel.Name)
		if stale, err := r.deletePodExact(ctx, pod); err != nil {
			return ctrl.Result{}, err
		} else if stale {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
		return r.updatePhase(ctx, vessel, poseidonv1alpha1.VesselPhaseSleeping, obs.ReasonIdle)
	}
	return ctrl.Result{RequeueAfter: 60 * time.Second}, nil
}

func (r *VesselReconciler) reconcileCreatePod(
	ctx context.Context, vessel *poseidonv1alpha1.Vessel, pvcStorageClass string, initialPhase poseidonv1alpha1.VesselPhase,
) (ctrl.Result, error) {
	log := logf.FromContext(ctx)
	if _, err := r.repairCredentials(ctx, vessel); err != nil {
		return ctrl.Result{}, err
	}
	if r.sandboxPlatformStale(vessel) {
		log.Info("refusing a gvisor pod on a platform without its dind entrypoint",
			"platform", vessel.Spec.PlatformImage, "operatorPlatform", r.Platform.PlatformImage)
		return r.updatePhase(ctx, vessel, poseidonv1alpha1.VesselPhaseFailed, obs.ReasonPodInvalid, func() {
			now := metav1.Now()
			vessel.Status.CompletionTime = &now
			vessel.Status.FailureReason = "platform image lacks the gVisor dind entrypoint"
		})
	}
	// Checked in every runner mode: a live run pod can outlive a mode switch and holds the RWO disk.
	if held, err := r.runPodHoldsDisk(ctx, vessel); err != nil {
		return ctrl.Result{}, err
	} else if held {
		log.Info("waiting for a run pod to release the session disk")
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}

	if err := r.ensurePromptSecret(ctx, vessel); err != nil {
		return ctrl.Result{}, err
	}
	pod := r.buildCliPodFor(vessel, pvcStorageClass)
	if err := controllerutil.SetControllerReference(vessel, pod, r.Scheme); err != nil {
		return ctrl.Result{}, err
	}

	log.Info("creating cli pod", "pod", pod.Name, "image", pod.Spec.Containers[0].Image)
	if err := r.tracePhase(ctx, vessel, obs.SpanVesselPodCreate, time.Now(),
		func(ctx context.Context) error {
			if err := r.Create(ctx, pod); err != nil {
				if errors.IsAlreadyExists(err) {
					log.Info("pod already exists, updating status", "pod", pod.Name)
					return nil
				}
				return fmt.Errorf("creating cli pod: %w", err)
			}
			return nil
		}); err != nil {
		if errors.IsInvalid(err) {
			return r.updatePhase(ctx, vessel, poseidonv1alpha1.VesselPhaseFailed, obs.ReasonPodInvalid, func() {
				now := metav1.Now()
				vessel.Status.CompletionTime = &now
				vessel.Status.FailureReason = err.Error()
			})
		}
		return ctrl.Result{}, err
	}

	reason := obs.ReasonCreated
	if initialPhase == poseidonv1alpha1.VesselPhaseSleeping ||
		initialPhase == poseidonv1alpha1.VesselPhaseFailed {
		reason = obs.ReasonWake
	}
	return r.updatePhase(ctx, vessel, poseidonv1alpha1.VesselPhaseRunning, reason, func() {
		now := metav1.Now()
		vessel.Status.PodName = pod.Name
		vessel.Status.StartTime = &now
		vessel.Status.LastActivityTime = &now
		if r.Exposure.gatewayMode() && r.Exposure.BaseDomain != "" {
			vessel.Status.URL = fmt.Sprintf("%s://%s.%s/", r.Exposure.scheme(), vessel.Name, r.Exposure.BaseDomain)
		}
		vessel.Status.ExposedURLs = r.desiredExposedURLs(vessel)
	})
}

// failCliPod fails the vessel with the pod's own reason, else fallback; a pod its node took
// down sleeps instead, and one lost to memory mid-turn is resumed while the evict-resume budget lasts.
func (r *VesselReconciler) failCliPod(ctx context.Context, vessel *poseidonv1alpha1.Vessel, pod *corev1.Pod, fallback string) (ctrl.Result, error) {
	if stale, err := r.deletePodExact(ctx, pod); err != nil {
		return ctrl.Result{}, err
	} else if stale {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	if podLostToNode(pod) {
		return r.sleepLostPod(ctx, vessel, obs.ReasonNodeLost, agentOOMKilledAt(pod))
	}
	if podLostToMemory(pod) {
		resumed, err := r.resumeInterrupted(ctx, vessel, podFailureReason(pod), chatsession.ResumePromptMemory, agentOOMKilledAt(pod))
		if err != nil || resumed {
			return ctrl.Result{}, err
		}
	}
	logf.FromContext(ctx).Info("cli pod failed, cleaning up", "pod", pod.Name, "podPhase", pod.Status.Phase,
		"agentExited", agentExited(pod), "pendingPrompts", len(vessel.Status.PendingPrompts))
	return r.updatePhase(ctx, vessel, poseidonv1alpha1.VesselPhaseFailed, obs.ReasonPodFailed, func() {
		if at := agentOOMKilledAt(pod); at != nil {
			vessel.Status.LastOOMKillTime = at
		}
		vessel.Status.FailureReason = cmp.Or(podFailureReason(pod), fallback)
		now := metav1.Now()
		vessel.Status.CompletionTime = &now
	})
}

func (r *VesselReconciler) ensureCliService(ctx context.Context, vessel *poseidonv1alpha1.Vessel) error {
	svcName := vessel.Name
	desiredPorts := append([]corev1.ServicePort{
		{
			Name:       webServicePortName,
			Port:       webServicePort,
			TargetPort: intstr.FromInt32(ttydContainerPort),
			Protocol:   corev1.ProtocolTCP,
		},
	}, r.exposureServicePorts(vessel)...)

	var existing corev1.Service
	if err := r.Get(ctx, client.ObjectKey{Namespace: vessel.Namespace, Name: svcName}, &existing); err == nil {
		if !servicePortsEqual(existing.Spec.Ports, desiredPorts) {
			existing.Spec.Ports = desiredPorts
			if err := r.Update(ctx, &existing); err != nil {
				return fmt.Errorf("updating cli service ports: %w", err)
			}
		}
		return nil
	} else if !errors.IsNotFound(err) {
		return err
	}

	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      svcName,
			Namespace: vessel.Namespace,
			Labels: map[string]string{
				appNameLabel:   appNameSession,
				managedByLabel: managedByPoseidon,
				vesselLabel:    vessel.Name,
			},
		},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{vesselLabel: vessel.Name},
			Ports:    desiredPorts,
			Type:     corev1.ServiceTypeClusterIP,
		},
	}
	if err := controllerutil.SetControllerReference(vessel, svc, r.Scheme); err != nil {
		return err
	}
	if err := r.Create(ctx, svc); err != nil {
		return fmt.Errorf("creating cli service: %w", err)
	}
	return nil
}

// Reconcile blocks on synchronous pod-execs; concurrent workers avoid one wedged vessel stalling the fleet.
const defaultVesselConcurrency = 8

func (r *VesselReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&poseidonv1alpha1.Vessel{}).
		Owns(&corev1.Pod{}).
		Named("vessel").
		WithOptions(controller.Options{MaxConcurrentReconciles: r.concurrency()}).
		Complete(r)
}

func (r *VesselReconciler) retentionDuration() time.Duration {
	if r.RetentionDays > 0 {
		return time.Duration(r.RetentionDays) * 24 * time.Hour
	}
	return defaultRetentionDuration
}

// retentionFor never drops below defaultRetentionDuration while an open PR exists, nor before spec.retainUntil.
func (r *VesselReconciler) retentionFor(vessel *poseidonv1alpha1.Vessel, lastActive time.Time) time.Duration {
	d := r.retentionDuration()
	if vessel.Labels[vesselspec.OpenPRLabel] == "true" {
		d = max(d, defaultRetentionDuration)
	}
	if u := vessel.Spec.RetainUntil; u != nil {
		d = max(d, u.Sub(lastActive))
	}
	return d
}

func (r *VesselReconciler) concurrency() int {
	if r.Concurrency > 0 {
		return r.Concurrency
	}
	return defaultVesselConcurrency
}
