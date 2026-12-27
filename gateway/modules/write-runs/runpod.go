package writeruns

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/modules/write-runs/runs"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/podlayout"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

// k8sRunPodLauncher creates run-<id>-<attempt> beside the vessel's session disk: on the vessel pod's node
// while it runs (the disk is ReadWriteOnce), wherever the scheduler puts it while the vessel sleeps.
type k8sRunPodLauncher struct {
	K8s       client.Client
	Namespace string
	Config    podlayout.RunPodConfig
	// nodeWait bounds the wait for a just-created vessel pod's node.
	nodeWait time.Duration
}

var _ runs.RunPodLauncher = (*k8sRunPodLauncher)(nil)

// placement is where a run pod goes: beside the vessel's live pod, or by the configured pool.
type placement struct {
	node         string
	tolerations  []corev1.Toleration
	runtimeClass string
	sandboxed    bool
}

func (l *k8sRunPodLauncher) isSandboxRuntime(rt string) bool {
	return rt != "" && slices.Contains(l.Config.SandboxRuntimeClasses, rt)
}

// vessel is the vessel a run pod can be built for: one with its session disk, on the deployment's org.
func (l *k8sRunPodLauncher) vessel(ctx context.Context, name string) (*poseidonv1alpha1.Vessel, error) {
	var v poseidonv1alpha1.Vessel
	if err := l.K8s.Get(ctx, client.ObjectKey{Namespace: l.Namespace, Name: name}, &v); err != nil {
		return nil, fmt.Errorf("read vessel %s: %w", name, err)
	}
	switch {
	case v.Status.PVCName == "":
		return nil, fmt.Errorf("vessel %s has no session disk yet", name)
	case podlayout.ImageName(v.Spec.Image) != podlayout.ImageName(l.Config.OrgImage):
		return nil, fmt.Errorf("vessel %s runs %s, and this deployment's runner is built for %s only",
			name, v.Spec.Image, podlayout.ImageName(l.Config.OrgImage))
	}
	return &v, nil
}

// Prepare implements runs.RunPodLauncher: one Vessel read and the placement, before the start.
func (l *k8sRunPodLauncher) Prepare(ctx context.Context, vessel string) (runs.RunPodLaunch, error) {
	v, err := l.vessel(ctx, vessel)
	if err != nil {
		return nil, err
	}
	at, err := l.place(ctx, v.Name)
	if err != nil {
		return nil, err
	}
	if at.node == "" {
		if err := l.poolAttaches(ctx, v); err != nil {
			return nil, err
		}
	}
	return func(ctx context.Context, run runs.Run) error {
		if run.PodName == nil {
			return errors.New("the run recorded no pod")
		}
		pod := l.podFor(run.ID, *run.PodName, v, at)
		if err := l.K8s.Create(ctx, pod); err != nil {
			return fmt.Errorf("create pod %s: %w", pod.Name, err)
		}
		return nil
	}, nil
}

// poolAttaches refuses a sleeping vessel whose disk is on another class than the pool's nodes attach:
// its run pod would get a node and never mount /data. Awake, the run pod takes the vessel pod's node.
func (l *k8sRunPodLauncher) poolAttaches(ctx context.Context, v *poseidonv1alpha1.Vessel) error {
	if l.Config.StorageClass == "" {
		return nil
	}
	var pvc corev1.PersistentVolumeClaim
	if err := l.K8s.Get(ctx, client.ObjectKey{Namespace: l.Namespace, Name: v.Status.PVCName}, &pvc); err != nil {
		return fmt.Errorf("read session disk %s: %w", v.Status.PVCName, err)
	}
	if class := ptrValue(pvc.Spec.StorageClassName); class != l.Config.StorageClass {
		return fmt.Errorf("vessel %s is asleep and its disk (class %q) does not attach on the run pool; "+
			"wake the vessel, then start the run", v.Name, class)
	}
	return nil
}

// place pins the run pod to the node, tolerations and runtime of the vessel's live pod, waiting up to
// nodeWait for a just-created one to be scheduled; a vessel with no live pod gets the configured pool.
func (l *k8sRunPodLauncher) place(ctx context.Context, vessel string) (placement, error) {
	deadline := time.Now().Add(l.nodeWait)
	for {
		var p corev1.Pod
		err := l.K8s.Get(ctx, client.ObjectKey{Namespace: l.Namespace, Name: vessel}, &p)
		switch {
		case apierrors.IsNotFound(err), err == nil && podOver(&p):
			return placement{
				tolerations:  l.Config.Tolerations,
				runtimeClass: l.Config.RuntimeClass,
				sandboxed:    l.isSandboxRuntime(l.Config.RuntimeClass),
			}, nil
		case err != nil:
			return placement{}, fmt.Errorf("read vessel pod %s: %w", vessel, err)
		case p.Spec.NodeName != "":
			// Pinned to that node, it tolerates whatever NoSchedule taint the node gained since (a retiring pool).
			tolerations := append(slices.Clone(p.Spec.Tolerations),
				corev1.Toleration{Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule})
			rt := ptrValue(p.Spec.RuntimeClassName)
			// Vessel pods always set pod seccomp unless stripped for a sandbox runtime.
			sandboxed := rt != "" && (l.isSandboxRuntime(rt) ||
				(p.Spec.SecurityContext != nil && p.Spec.SecurityContext.SeccompProfile == nil))
			return placement{
				node: p.Spec.NodeName, tolerations: tolerations,
				runtimeClass: rt, sandboxed: sandboxed,
			}, nil
		case !time.Now().Before(deadline):
			return placement{}, fmt.Errorf("vessel pod %s has no node yet; start the run once it runs", vessel)
		}
		select {
		case <-ctx.Done():
			return placement{}, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// podFor is the run pod: the deployment's org image and platform, the vessel's disk at /data, and the runner
// token for SA poseidon-run alone. Nothing of the agent's environment.
func (l *k8sRunPodLauncher) podFor(runID int64, name string, v *poseidonv1alpha1.Vessel, at placement) *corev1.Pod {
	return podlayout.BuildRunPod(l.Config, runID, l.Namespace, name, v.Name, v.Status.PVCName, v.Spec.Profile,
		podlayout.RunPodPlacement{
			Node:         at.node,
			Tolerations:  at.tolerations,
			RuntimeClass: at.runtimeClass,
			Sandboxed:    at.sandboxed,
		})
}

func podOver(p *corev1.Pod) bool {
	return p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed
}

// neverStarted reports whether p is pending with its runner never started; init containers do not count,
// since the platform copy finishes before a runner that may never start.
func neverStarted(p *corev1.Pod) bool {
	if p.Status.Phase != corev1.PodPending {
		return false
	}
	for _, c := range p.Status.ContainerStatuses {
		if c.Name == podlayout.RunnerContainerName {
			return c.State.Running == nil && c.State.Terminated == nil
		}
	}
	return true
}

// sidecarReady refuses a start in sidecar mode when the vessel's live pod has no runner container (it was
// created in pod mode, or the vessel has no runner), which no claim would ever come from.
func sidecarReady(k8s client.Client, namespace string) func(ctx context.Context, vessel string) error {
	return func(ctx context.Context, vessel string) error {
		var p corev1.Pod
		err := k8s.Get(ctx, client.ObjectKey{Namespace: namespace, Name: vessel}, &p)
		if apierrors.IsNotFound(err) || err == nil && (podOver(&p) || p.DeletionTimestamp != nil) {
			return nil
		}
		if err != nil {
			slog.WarnContext(ctx, "run: reading the vessel's pod failed", "vessel", vessel, "err", err)
			return errors.New("could not read the vessel's pod")
		}
		hasRunner := func(c corev1.Container) bool { return c.Name == podlayout.RunnerContainerName }
		if slices.ContainsFunc(p.Spec.Containers, hasRunner) {
			return nil
		}
		var v poseidonv1alpha1.Vessel
		if err := k8s.Get(ctx, client.ObjectKey{Namespace: namespace, Name: vessel}, &v); err != nil {
			slog.WarnContext(ctx, "run: reading the vessel failed", "vessel", vessel, "err", err)
			return errors.New("could not read the vessel")
		}
		if !v.Spec.RunnerEnabled {
			return errors.New("this vessel has no runner")
		}
		return errors.New("this vessel's pod was started without a runner; sleep and wake it")
	}
}

func ptrValue[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// reapInterval spaces the run pods worker's passes; unscheduledGrace is how long a run pod may wait
// for a node before its run is given back.
const (
	reapInterval     = time.Minute
	unscheduledGrace = 3 * time.Minute
	// stuckStartGrace is how long a scheduled run pod may go without starting any container.
	stuckStartGrace = 5 * time.Minute
)

// reapRunPods fails every execution whose pod ended or vanished without its report, then deletes the
// run pods that are over: pods have no TTL of their own, and the run record outlives them.
func (l *k8sRunPodLauncher) reapRunPods(ctx context.Context, d *runs.Decider, log *slog.Logger) {
	ticker := time.NewTicker(reapInterval)
	defer ticker.Stop()
	for {
		l.reap(ctx, d, log)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (l *k8sRunPodLauncher) reap(ctx context.Context, d *runs.Decider, log *slog.Logger) {
	var pods corev1.PodList
	if err := l.K8s.List(ctx, &pods, client.InNamespace(l.Namespace),
		client.MatchingLabels{podlayout.AppNameLabel: runspec.RunPodApp}); err != nil {
		log.Warn("run pods: list failed", "err", err)
		return
	}
	live := map[string]*corev1.Pod{}
	for i := range pods.Items {
		live[pods.Items[i].Name] = &pods.Items[i]
	}
	inPods, err := d.Store().RunningInPods(ctx, reapInterval)
	if err != nil {
		log.Warn("run pods: listing their runs failed", "err", err)
	}
	for _, run := range inPods {
		p := live[*run.PodName]
		switch {
		case p == nil || podOver(p):
			// A pod that vanished or never had a node ran nothing: its unit goes back. One that ran and ended
			// unclaimed keeps it spent, so a pod failing at start cannot be restarted forever.
			log.Warn("run failed: its pod ended without a report", "run", run.ID, "pod", *run.PodName)
			if run.ClaimedAt == nil && (p == nil || p.Spec.NodeName == "") {
				ok, err := d.Refund(ctx, run.ID, run.PodName, "its pod "+*run.PodName+" vanished before it claimed the run", true)
				if err != nil {
					log.Warn("run pods: giving back a run failed", "run", run.ID, "err", err)
				}
				if ok || err != nil {
					continue
				}
			}
			d.Fail(ctx, run.ID, run.PodName, "the run's pod "+*run.PodName+" ended or vanished before it reported; "+
				"whether the script ran is in the log above")
		case p.Spec.NodeName != "" && run.ClaimedAt == nil && run.StartedAt != nil &&
			time.Since(*run.StartedAt) > stuckStartGrace && neverStarted(p):
			// Scheduled, but no container ever started (a disk still attached elsewhere, an image or config
			// error): nothing ran, so the unit goes back and the pod stops holding the vessel's wake.
			log.Warn("run failed: its pod never started", "run", run.ID, "pod", *run.PodName)
			if _, err := d.Refund(ctx, run.ID, run.PodName,
				"its pod "+*run.PodName+" did not start a container within "+stuckStartGrace.String()+
					"; a disk still attached to another node recurs until the vessel is slept or woken", true); err != nil {
				log.Warn("run pods: giving back a run failed", "run", run.ID, "err", err)
			}
		case p.Spec.NodeName == "" && run.ClaimedAt == nil && run.StartedAt != nil &&
			time.Since(*run.StartedAt) > unscheduledGrace:
			// Its pending pod holds the vessel's wake; nothing ran, so the unit goes back.
			log.Warn("run failed: its pod was never scheduled", "run", run.ID, "pod", *run.PodName)
			if _, err := d.Refund(ctx, run.ID, run.PodName,
				"its pod "+*run.PodName+" found no node within "+unscheduledGrace.String(), true); err != nil {
				log.Warn("run pods: giving back a run failed", "run", run.ID, "err", err)
			}
		}
	}
	for _, p := range live {
		if p.DeletionTimestamp != nil || !l.finished(ctx, d.Store(), p) {
			continue
		}
		if err := l.K8s.Delete(ctx, p); err != nil && !apierrors.IsNotFound(err) {
			log.Warn("run pods: delete failed", "pod", p.Name, "err", err)
		}
	}
}

// finished reports whether p's execution is settled, so its pod may go: an ended pod stays until its run
// is failed, or a later pass would read the pod as vanished and give the unit back. A read error keeps it.
func (l *k8sRunPodLauncher) finished(ctx context.Context, store *runs.Store, p *corev1.Pod) bool {
	id, ok := runspec.RunOfPod(p.Name)
	if !ok {
		return podOver(p)
	}
	run, err := store.Get(ctx, id)
	if errors.Is(err, runs.ErrNotFound) {
		return true
	}
	return err == nil && (run.Status != runspec.StatusRunning || run.PodName == nil || *run.PodName != p.Name)
}

// runPodLauncher is the launcher Helm vessel.runner.mode "pod" configures, nil in sidecar mode.
func runPodLauncher(h moduleapi.Host) (*k8sRunPodLauncher, error) {
	if h.Getenv("POSEIDON_RUNNER_MODE") != runspec.RunnerModePod {
		return nil, nil
	}
	c := h.Cluster()
	if c.Client() == nil {
		return nil, errors.New("runner mode pod needs a Kubernetes cluster client")
	}
	log := h.Logger()
	cfg, err := podlayout.ParseRunPodConfig(h, log)
	if err != nil {
		return nil, err
	}
	log.Info("run pods configured",
		"runLabel", cfg.EffectiveRunLabelKey(),
		"extraLabels", cfg.ExtraLabels,
		"imagePullSecrets", cfg.ImagePullSecrets,
		"runtimeClass", cfg.RuntimeClass,
		"sandboxRuntimeClasses", cfg.SandboxRuntimeClasses,
	)
	return &k8sRunPodLauncher{
		K8s:       c.Client(),
		Namespace: c.SessionsNamespace(),
		Config:    cfg,
		nodeWait:  5 * time.Second,
	}, nil
}
