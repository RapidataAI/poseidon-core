package controller

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// Lifecycle coverage for the reconciler's core phase transitions:
// create→Running, idle→Sleeping, Sleeping+activity→wake, retention expiry
// →cleanup. These run against envtest (real
// API server, no kubelet), so pod *status* is set by the tests and pod
// deletion is observed via DeletionTimestamp — nothing reaps Terminating
// pods here.
var _ = Describe("Vessel lifecycle", func() {
	ctx := context.Background()

	newReconciler := func() *VesselReconciler {
		// BaseDomain / GatewayServiceURL left empty: ingress and auth-token
		// reconciliation are exercised separately.
		return &VesselReconciler{
			Client:    k8sClient,
			Scheme:    k8sClient.Scheme(),
			Clientset: k8sClientset,
			Platform: VesselPlatformConfig{
				VesselImage:   "ghcr.io/example-org/poseidon-os:test",
				PlatformImage: "ghcr.io/example-org/poseidon-platform:test",
			},
		}
	}

	doReconcile := func(r *VesselReconciler, name string) ctrl.Result {
		GinkgoHelper()
		res, err := r.Reconcile(ctx, reconcile.Request{
			NamespacedName: types.NamespacedName{Namespace: "default", Name: name},
		})
		Expect(err).NotTo(HaveOccurred())
		return res
	}

	get := func(name string) *poseidonv1alpha1.Vessel {
		GinkgoHelper()
		var v poseidonv1alpha1.Vessel
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: "default", Name: name}, &v)).To(Succeed())
		return &v
	}

	newVessel := func(name string) *poseidonv1alpha1.Vessel {
		GinkgoHelper()
		v := &poseidonv1alpha1.Vessel{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
			Spec: poseidonv1alpha1.VesselSpec{
				Harness: "claude",
				OwnerID: "u-lifecycle",
				Chat:    "own",
				Prompt:  "fix the flux capacitor",
			},
		}
		Expect(k8sClient.Create(ctx, v)).To(Succeed())
		return v
	}

	setPodPhase := func(podName string, phase corev1.PodPhase) {
		GinkgoHelper()
		var pod corev1.Pod
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: "default", Name: podName}, &pod)).To(Succeed())
		pod.Status.Phase = phase
		Expect(k8sClient.Status().Update(ctx, &pod)).To(Succeed())
	}

	setStatus := func(name string, mutate func(*poseidonv1alpha1.VesselStatus)) {
		GinkgoHelper()
		v := get(name)
		mutate(&v.Status)
		Expect(k8sClient.Status().Update(ctx, v)).To(Succeed())
	}

	Context("create", func() {
		const name = "lc-create"

		It("starts a sandboxed vessel stamped with another platform on the operator's, unless pinned", func() {
			Expect(k8sClient.Create(ctx, &nodev1.RuntimeClass{
				ObjectMeta: metav1.ObjectMeta{Name: gvisorRuntimeClass}, Handler: "gvisor"})).To(Succeed())
			for n, pinned := range map[string]bool{"lc-create-repin": false, "lc-create-pinned": true} {
				v := &poseidonv1alpha1.Vessel{
					ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: "default", Annotations: map[string]string{}},
					Spec: poseidonv1alpha1.VesselSpec{OwnerID: "u-lifecycle", Chat: "own", Prompt: "p",
						Image: "ghcr.io/example-org/poseidon-os:old", PlatformImage: "ghcr.io/example-org/poseidon-platform:old"},
				}
				if pinned {
					v.Annotations[PinPlatformAnnotation] = "true"
				}
				Expect(k8sClient.Create(ctx, v)).To(Succeed())
				r := newReconciler()
				r.Platform.RepinPlatformOnWake = true
				r.Platform.Dind.Mode = DindGVisor
				doReconcile(r, n)

				got := get(n)
				if pinned {
					Expect(got.Status.Phase).To(Equal(poseidonv1alpha1.VesselPhaseFailed))
					continue
				}
				Expect(got.Status.Phase).To(Equal(poseidonv1alpha1.VesselPhaseRunning))
				Expect(got.Spec.PlatformImage).To(Equal(r.Platform.PlatformImage))
				Expect(got.Annotations).NotTo(HaveKey(PlatformRepinnedAnnotation))
			}
		})

		It("provisions pod, PVC and Service and goes Running", func() {
			newVessel(name)
			doReconcile(newReconciler(), name)

			v := get(name)
			Expect(v.Status.Phase).To(Equal(poseidonv1alpha1.VesselPhaseRunning))
			Expect(v.Status.PodName).To(Equal(name))
			Expect(v.Status.PVCName).To(Equal(name + "-data"))
			Expect(v.Status.URL).To(Equal("/sessions/" + name + "/"))
			Expect(v.Status.StartTime).NotTo(BeNil())
			Expect(v.Status.LastActivityTime).NotTo(BeNil())

			var pod corev1.Pod
			Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: "default", Name: name}, &pod)).To(Succeed())
			Expect(metav1.IsControlledBy(&pod, v)).To(BeTrue())

			var pvc corev1.PersistentVolumeClaim
			Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: "default", Name: name + "-data"}, &pvc)).To(Succeed())
			Expect(pvc.Spec.Resources.Requests[corev1.ResourceStorage]).To(Equal(resource.MustParse(vesselspec.DefaultStorageSize)))
			// PVC deliberately NOT owned by the Vessel — it must survive
			// deletion until retention cleanup.
			Expect(pvc.OwnerReferences).To(BeEmpty())

			var svc corev1.Service
			Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: "default", Name: name}, &svc)).To(Succeed())
			Expect(metav1.IsControlledBy(&svc, v)).To(BeTrue())
		})

		It("is idempotent on re-reconcile", func() {
			doReconcile(newReconciler(), name)
			v := get(name)
			Expect(v.Status.Phase).To(Equal(poseidonv1alpha1.VesselPhaseRunning))

			var pods corev1.PodList
			Expect(k8sClient.List(ctx, &pods, client.InNamespace("default"),
				client.MatchingLabels{vesselLabel: name})).To(Succeed())
			Expect(pods.Items).To(HaveLen(1))
		})

		It("keeps status.chats across a reconcile", func() {
			reset := ""
			chats := map[string]poseidonv1alpha1.VesselChat{
				"2f1c": {Session: "", Model: &reset, Fork: poseidonv1alpha1.Cut("", "a1")},
				"9ab0": {Session: "chat-9ab0", Activity: poseidonv1alpha1.VesselActivityBusy, End: true},
			}
			setStatus(name, func(s *poseidonv1alpha1.VesselStatus) { s.Chats = chats })
			setStatus(name, func(s *poseidonv1alpha1.VesselStatus) { s.Summary = "touched" })
			doReconcile(newReconciler(), name)
			Expect(get(name).Status.Chats).To(Equal(chats))
		})
	})

	Context("idle timeout", func() {
		const name = "lc-idle"

		// Ordered: the live-pod spec must run before the sleep spec — envtest
		// deletes unscheduled pods immediately, so once the session sleeps the
		// pod is gone for good.
		It("does NOT sleep a recently-active session", func() {
			newVessel(name)
			r := newReconciler()
			doReconcile(r, name)
			setPodPhase(name, corev1.PodRunning)

			res := doReconcile(r, name)
			Expect(get(name).Status.Phase).To(Equal(poseidonv1alpha1.VesselPhaseRunning))
			Expect(res.RequeueAfter).To(BeNumerically(">", 0))

			var pod corev1.Pod
			Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: "default", Name: name}, &pod)).To(Succeed())
			Expect(pod.DeletionTimestamp).To(BeNil())
		})

		It("puts an idle Running session to sleep and deletes the pod", func() {
			// Back-date activity past the default idle timeout.
			stale := metav1.NewTime(time.Now().Add(-3 * time.Hour))
			setStatus(name, func(st *poseidonv1alpha1.VesselStatus) {
				st.LastActivityTime = &stale
			})

			doReconcile(newReconciler(), name)

			Expect(get(name).Status.Phase).To(Equal(poseidonv1alpha1.VesselPhaseSleeping))

			// Unscheduled pods are deleted immediately by the API server (no
			// kubelet ack needed in envtest).
			var pod corev1.Pod
			err := k8sClient.Get(ctx, types.NamespacedName{Namespace: "default", Name: name}, &pod)
			Expect(kerrors.IsNotFound(err)).To(BeTrue(), "pod should be deleted, got: %v", err)
		})
	})

	Context("wake", func() {
		const name = "lc-wake"

		It("recreates the pod when a Sleeping vessel sees fresh activity", func() {
			newVessel(name)
			r := newReconciler()
			doReconcile(r, name)

			// Simulate a slept session: phase Sleeping, pod long gone.
			Expect(k8sClient.Delete(ctx, &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
			}, client.GracePeriodSeconds(0))).To(Succeed())
			fresh := metav1.Now()
			setStatus(name, func(st *poseidonv1alpha1.VesselStatus) {
				st.Phase = poseidonv1alpha1.VesselPhaseSleeping
				st.LastActivityTime = &fresh // gateway's wake signal
			})

			doReconcile(r, name)

			v := get(name)
			Expect(v.Status.Phase).To(Equal(poseidonv1alpha1.VesselPhaseRunning))
			var pod corev1.Pod
			Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: "default", Name: name}, &pod)).To(Succeed())
			Expect(pod.DeletionTimestamp).To(BeNil())
		})

		It("tears down a still-live pod before recreating (dashboard Restart)", func() {
			// Restart forces Sleeping + fresh activity while the pod is still up
			// (RequestRestart), unlike a normal wake where the pod is already gone.
			newVessel("lc-restart")
			r := newReconciler()
			doReconcile(r, "lc-restart")
			Expect(get("lc-restart").Status.Phase).To(Equal(poseidonv1alpha1.VesselPhaseRunning))

			fresh := metav1.Now()
			setStatus("lc-restart", func(st *poseidonv1alpha1.VesselStatus) {
				st.Phase = poseidonv1alpha1.VesselPhaseSleeping
				st.LastActivityTime = &fresh
			})

			// First pass: the live pod is torn down and the reconcile requeues
			// rather than recreating into the still-occupied name — so the vessel
			// stays Sleeping this pass instead of colliding on a same-pass Create.
			// (envtest force-deletes the unscheduled pod immediately; a scheduled
			// prod pod would linger Terminating and keep requeuing until gone.)
			res := doReconcile(r, "lc-restart")
			Expect(res.RequeueAfter).To(BeNumerically(">", 0))
			Expect(get("lc-restart").Status.Phase).To(Equal(poseidonv1alpha1.VesselPhaseSleeping))

			// Next pass: the old pod is gone, so it recreates cleanly and goes Running.
			doReconcile(r, "lc-restart")
			v := get("lc-restart")
			Expect(v.Status.Phase).To(Equal(poseidonv1alpha1.VesselPhaseRunning))
			var pod corev1.Pod
			Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: "default", Name: "lc-restart"}, &pod)).To(Succeed())
			Expect(pod.DeletionTimestamp).To(BeNil())
		})

		It("leaves a Sleeping vessel asleep when activity is stale", func() {
			stale := metav1.NewTime(time.Now().Add(-time.Hour))
			setStatus(name, func(st *poseidonv1alpha1.VesselStatus) {
				st.Phase = poseidonv1alpha1.VesselPhaseSleeping
				st.LastActivityTime = &stale
			})

			res := doReconcile(newReconciler(), name)

			Expect(get(name).Status.Phase).To(Equal(poseidonv1alpha1.VesselPhaseSleeping))
			// Requeued, but capped at maxIdleRequeue rather than sleeping out the
			// remaining retention window: this pass is also the vessel's exposure
			// prune, so the wait bounds how long an ingress fronting a pod that no
			// longer exists stays loaded in the nginx controller.
			Expect(res.RequeueAfter).To(BeNumerically(">", time.Duration(0)))
			Expect(res.RequeueAfter).To(BeNumerically("<=", maxIdleRequeue))
		})

		It("wakes a Sleeping vessel with queued prompts even when the wake signal is stale", func() {
			// The gateway's enqueue stamps LastActivityTime, but that edge is
			// only honored for wakeSignalWindow — an operator restart in that
			// window used to strand the prompt in the queue until the next SSH
			// attach. Undelivered prompts must be a standing wake signal.
			const stranded = "lc-wake-stranded"
			newVessel(stranded)
			r := newReconciler()
			doReconcile(r, stranded)
			Expect(k8sClient.Delete(ctx, &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: stranded, Namespace: "default"},
			}, client.GracePeriodSeconds(0))).To(Succeed())

			stale := metav1.NewTime(time.Now().Add(-time.Hour))
			setStatus(stranded, func(st *poseidonv1alpha1.VesselStatus) {
				st.Phase = poseidonv1alpha1.VesselPhaseSleeping
				st.LastActivityTime = &stale
				st.PendingPrompts = []poseidonv1alpha1.QueuedPrompt{
					{ID: "p1", Prompt: "still waiting on you", Source: "notes", QueuedAt: stale},
				}
			})

			doReconcile(r, stranded)

			v := get(stranded)
			Expect(v.Status.Phase).To(Equal(poseidonv1alpha1.VesselPhaseRunning))
			// The queue survives the wake — it is drained only once the pod's
			// tmux session is live, not consumed by the recreate.
			Expect(v.Status.PendingPrompts).To(HaveLen(1))
			var pod corev1.Pod
			Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: "default", Name: stranded}, &pod)).To(Succeed())
			Expect(pod.DeletionTimestamp).To(BeNil())
		})

		It("does NOT respawn a Failed vessel off queued prompts alone", func() {
			// Scoped to Sleeping: a pod that dies on boot must not crash-loop
			// forever off a stuck queue. Failed still takes an explicit signal.
			const failed = "lc-wake-failed"
			newVessel(failed)
			r := newReconciler()
			doReconcile(r, failed)
			Expect(k8sClient.Delete(ctx, &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: failed, Namespace: "default"},
			}, client.GracePeriodSeconds(0))).To(Succeed())

			stale := metav1.NewTime(time.Now().Add(-time.Hour))
			setStatus(failed, func(st *poseidonv1alpha1.VesselStatus) {
				st.Phase = poseidonv1alpha1.VesselPhaseFailed
				st.LastActivityTime = &stale
				st.PendingPrompts = []poseidonv1alpha1.QueuedPrompt{
					{ID: "p1", Prompt: "stranded", Source: "notes", QueuedAt: stale},
				}
			})

			doReconcile(r, failed)

			Expect(get(failed).Status.Phase).To(Equal(poseidonv1alpha1.VesselPhaseFailed))
		})
	})

	// Kubelet sets memory.oom.group, so an OOM anywhere in the agent container
	// fails the whole pod; that status is what drives the chat's OOM banner.
	// These vessels are mid-turn, so a memory loss resumes them.
	Context("pod failed", func() {
		DescribeTable("parks the vessel Failed with the pod's reason, or Sleeping when it lost its node or its memory",
			func(name string, fail func(*corev1.Pod), wantPhase poseidonv1alpha1.VesselPhase, wantReason string, wantOOM bool) {
				newVessel(name)
				r := newReconciler()
				doReconcile(r, name)

				var pod corev1.Pod
				Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: "default", Name: name}, &pod)).To(Succeed())
				pod.Status.Phase = corev1.PodFailed
				fail(&pod)
				Expect(k8sClient.Status().Update(ctx, &pod)).To(Succeed())

				doReconcile(r, name)

				v := get(name)
				Expect(v.Status.Phase).To(Equal(wantPhase))
				Expect(v.Status.FailureReason).To(Equal(wantReason))
				Expect(v.Status.LastOOMKillTime != nil).To(Equal(wantOOM))
			},
			Entry("agent container OOM-killed", "lc-oom", func(pod *corev1.Pod) {
				pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
					Name: pod.Spec.Containers[0].Name,
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
						Reason: "OOMKilled", ExitCode: 137, FinishedAt: metav1.Now(),
					}},
				}}
			}, poseidonv1alpha1.VesselPhaseSleeping, "", true),
			Entry("evicted under node memory pressure", "lc-evicted", func(pod *corev1.Pod) {
				pod.Status.Reason = "Evicted"
				pod.Status.Message = "The node was low on resource: memory. Threshold quantity: 100Mi, available: 61092Ki. " +
					"Container agent was using 17556292Ki, request is 3Gi, has larger consumption of memory."
			}, poseidonv1alpha1.VesselPhaseSleeping, "", false),
			Entry("agent exited on its own", "lc-exit", func(pod *corev1.Pod) {
				pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
					Name:  pod.Spec.Containers[0].Name,
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1}},
				}}
			}, poseidonv1alpha1.VesselPhaseFailed, "Error (exit 1)", false),
			Entry("graceful node shutdown", "lc-node-shutdown", func(pod *corev1.Pod) {
				pod.Status.Reason = "Terminated"
				pod.Status.Message = "Pod was terminated in response to imminent node shutdown."
			}, poseidonv1alpha1.VesselPhaseSleeping, "", false),
			Entry("node rebooted under the pod", "lc-node-reboot", func(pod *corev1.Pod) {
				pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
					Name: pod.Spec.Containers[0].Name,
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
						Reason: "ContainerStatusUnknown", ExitCode: 137, FinishedAt: metav1.Now(),
					}},
				}}
			}, poseidonv1alpha1.VesselPhaseSleeping, "", false),
			Entry("containerd lost the container in a node reboot", "lc-node-reboot-containerd", func(pod *corev1.Pod) {
				pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
					Name: pod.Spec.Containers[0].Name,
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
						Reason: "Unknown", ExitCode: 255, FinishedAt: metav1.Now(),
					}},
				}}
			}, poseidonv1alpha1.VesselPhaseSleeping, "", false),
		)
	})

	// The pod name is deterministic, so right after a wake the informer cache
	// can miss the new pod or still hold the old one's terminal copy. Acting on
	// either killed the new pod and looped wake→create→delete for minutes.
	Context("stale informer cache", func() {
		staleCacheReconciler := func(mutate func(client.Object) error) *VesselReconciler {
			r := newReconciler()
			r.APIReader = k8sClient
			r.Client = staleCacheClient{Client: k8sClient, mutate: mutate}
			return r
		}
		stalePod := func(mutate func(*corev1.Pod) error) func(client.Object) error {
			return func(obj client.Object) error {
				if pod, ok := obj.(*corev1.Pod); ok {
					return mutate(pod)
				}
				return nil
			}
		}

		expectLivePod := func(name string) {
			GinkgoHelper()
			Expect(get(name).Status.Phase).To(Equal(poseidonv1alpha1.VesselPhaseRunning))
			var pod corev1.Pod
			Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: "default", Name: name}, &pod)).To(Succeed())
			Expect(pod.DeletionTimestamp).To(BeNil())
		}

		DescribeTable("keeps a just-created pod despite stale informer reads",
			func(name string, mutate func(client.Object) error, wantRequeue bool) {
				newVessel(name)
				doReconcile(newReconciler(), name)

				res := doReconcile(staleCacheReconciler(mutate), name)
				if wantRequeue {
					Expect(res.RequeueAfter).To(BeNumerically(">", 0))
				}
				expectLivePod(name)
			},
			Entry("pod missing from cache", "lc-stale-miss", stalePod(func(pod *corev1.Pod) error {
				return kerrors.NewNotFound(corev1.Resource("pods"), pod.Name)
			}), false),
			Entry("cache holds previous pod's Failed copy", "lc-stale-failed", stalePod(func(pod *corev1.Pod) error {
				pod.UID = "previous-pod"
				pod.Status.Phase = corev1.PodFailed
				return nil
			}), false),
			Entry("cache still reads vessel as Sleeping with queued prompt", "lc-stale-vessel", func(obj client.Object) error {
				if v, ok := obj.(*poseidonv1alpha1.Vessel); ok {
					v.Status.Phase = poseidonv1alpha1.VesselPhaseSleeping
					v.Status.PendingPrompts = []poseidonv1alpha1.QueuedPrompt{
						{ID: "p1", Prompt: "hi", Source: "chat", QueuedAt: metav1.Now()},
					}
				}
				return nil
			}, true),
		)

		It("refuses to delete a pod whose name now belongs to a newer UID", func() {
			const name = "lc-stale-delete"
			newVessel(name)
			doReconcile(newReconciler(), name)

			var pod corev1.Pod
			Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: "default", Name: name}, &pod)).To(Succeed())
			pod.UID = "previous-pod"
			stale, err := newReconciler().deletePodExact(ctx, &pod)
			Expect(err).NotTo(HaveOccurred())
			Expect(stale).To(BeTrue())

			expectLivePod(name)
		})
	})

	Context("deletion and retention cleanup", func() {
		DescribeTable("deletes vessel and PVC via finalizer",
			func(name string, trigger func(r *VesselReconciler)) {
				newVessel(name)
				r := newReconciler()
				doReconcile(r, name)

				trigger(r)
				var terminating poseidonv1alpha1.Vessel
				Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: "default", Name: name}, &terminating)).To(Succeed())
				Expect(terminating.DeletionTimestamp).NotTo(BeNil())

				doReconcile(r, name)
				var v poseidonv1alpha1.Vessel
				Expect(kerrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Namespace: "default", Name: name}, &v))).To(BeTrue())

				var pvc corev1.PersistentVolumeClaim
				err := k8sClient.Get(ctx, types.NamespacedName{Namespace: "default", Name: name + "-data"}, &pvc)
				if err == nil {
					Expect(pvc.DeletionTimestamp).NotTo(BeNil())
				} else {
					Expect(kerrors.IsNotFound(err)).To(BeTrue())
				}
			},
			Entry("retention expiry", "lc-retention", func(r *VesselReconciler) {
				expired := metav1.NewTime(time.Now().Add(-defaultRetentionDuration - time.Hour))
				setStatus("lc-retention", func(st *poseidonv1alpha1.VesselStatus) {
					st.Phase = poseidonv1alpha1.VesselPhaseSleeping
					st.LastActivityTime = &expired
				})
				doReconcile(r, "lc-retention")
			}),
			Entry("direct delete", "lc-direct-delete", func(_ *VesselReconciler) {
				Expect(k8sClient.Delete(ctx, get("lc-direct-delete"))).To(Succeed())
			}),
		)
	})

	Context("finalizer scoping", func() {
		It("adds the cleanup finalizer, including to a vessel created without a mode", func() {
			newVessel("lc-fin-cli")
			doReconcile(newReconciler(), "lc-fin-cli")
			Expect(get("lc-fin-cli").Finalizers).To(ContainElement(vesselFinalizer))

			// A bare spec is a full session.
			bare := &poseidonv1alpha1.Vessel{
				ObjectMeta: metav1.ObjectMeta{Name: "lc-fin-bare", Namespace: "default"},
				Spec:       poseidonv1alpha1.VesselSpec{OwnerID: "u-lifecycle", Prompt: "say hi"},
			}
			Expect(k8sClient.Create(ctx, bare)).To(Succeed())
			doReconcile(newReconciler(), "lc-fin-bare")
			Expect(get("lc-fin-bare").Finalizers).To(ContainElement(vesselFinalizer))
		})
	})
})

// staleCacheClient stands in for an informer cache that lags the API server:
// every object it returns passes through mutate first.
type staleCacheClient struct {
	client.Client
	mutate func(client.Object) error
}

func (c staleCacheClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := c.Client.Get(ctx, key, obj, opts...); err != nil {
		return err
	}
	return c.mutate(obj)
}
