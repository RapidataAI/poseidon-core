package vessel

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/ctxutil"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/podlayout"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// Cluster is core's moduleapi.Cluster: the router's client and sessions namespace, and the
// gateway's own namespace.
type Cluster struct {
	Router       *Router
	ControlPlane string
	// Logs reads the log subresource the controller-runtime client cannot; nil has no reader.
	Logs kubernetes.Interface
	// Kubelet carries the gateway's own token and the cluster CA to a node's kubelet; nil reaches none.
	Kubelet http.RoundTripper
	// RunPodCfg pins the canonical pod-mode write-run spec admitted by k8sguard.Cluster; nil refuses all run pods.
	RunPodCfg *podlayout.RunPodConfig
}

// RunPodConfig exposes the deployment's canonical run-pod config to k8sguard.Cluster.
func (c Cluster) RunPodConfig() (podlayout.RunPodConfig, bool) {
	if c.RunPodCfg == nil {
		return podlayout.RunPodConfig{}, false
	}
	return *c.RunPodCfg, true
}

var errLogsOutsideSessions = errors.New("a module reads pod logs only in the sessions namespace")

var _ moduleapi.Cluster = Cluster{}

// Client implements moduleapi.Cluster.
func (c Cluster) Client() client.Client { return c.Router.K8s }

// SessionsNamespace implements moduleapi.Cluster.
func (c Cluster) SessionsNamespace() string { return c.Router.Namespace }

// ControlPlaneNamespace implements moduleapi.Cluster.
func (c Cluster) ControlPlaneNamespace() string { return c.ControlPlane }

// Vessel implements moduleapi.Cluster.
func (c Cluster) Vessel(ctx context.Context, name string) (moduleapi.VesselInfo, bool, error) {
	ctx = ctxutil.WithoutValues(ctx)
	v, err := c.Router.VesselByName(ctx, name)
	if err != nil || v == nil {
		return moduleapi.VesselInfo{}, false, err
	}
	info := InfoOf(v)
	if lin, ok := c.Router.Items.Lineages(ctx, []string{name}); ok {
		info.Parent, info.Feature = lin[name].Parent, cmp.Or(lin[name].Feature, name)
	}
	return info, true, nil
}

// Parent implements moduleapi.Cluster from the lineage core keeps, which outlives the Vessel.
func (c Cluster) Parent(ctx context.Context, name string) (string, error) {
	ctx = ctxutil.WithoutValues(ctx)
	if lin, ok := c.Router.Items.Lineages(ctx, []string{name}); ok {
		return lin[name].Parent, nil
	}
	v, err := c.Router.VesselByName(ctx, name)
	if err != nil || v == nil {
		return "", err
	}
	return v.Spec.ParentRef, nil
}

// PodLogs implements moduleapi.Cluster.
func (c Cluster) PodLogs(ctx context.Context, namespace, pod string,
	o moduleapi.PodLogOptions) (io.ReadCloser, error) {
	ctx = ctxutil.WithoutValues(ctx)
	if c.Logs == nil {
		return nil, moduleapi.ErrNoPodLogs
	}
	if namespace != c.Router.Namespace {
		return nil, apierrors.NewForbidden(schema.GroupResource{Resource: "pods/log"}, pod, errLogsOutsideSessions)
	}
	// When sessions and control plane share one namespace, allow only session/run pods.
	if c.ControlPlane != "" && namespace == c.ControlPlane && !isAllowedSessionPod(ctx, c.Router, namespace, pod) {
		return nil, apierrors.NewForbidden(schema.GroupResource{Resource: "pods/log"}, pod, errLogsOutsideSessions)
	}
	return c.ReadPodLogs(ctx, namespace, pod, o)
}

func isAllowedSessionPod(ctx context.Context, r *Router, namespace, pod string) bool {
	if r != nil && r.K8s != nil {
		var p corev1.Pod
		err := r.K8s.Get(ctx, client.ObjectKey{Namespace: namespace, Name: pod}, &p)
		if err != nil {
			if apierrors.IsNotFound(err) {
				return pod != "poseidon-gateway" && pod != "poseidon-operator" &&
					!strings.HasPrefix(pod, "poseidon-gateway-") && !strings.HasPrefix(pod, "poseidon-operator-")
			}
			return false
		}
		comp := p.Labels["app.kubernetes.io/component"]
		appName := p.Labels["app.kubernetes.io/name"]
		if p.Labels[vesselspec.LabelVessel] != "" ||
			p.Labels[runspec.RunVesselLabel] != "" ||
			appName == runspec.RunPodApp ||
			appName == "poseidon-session" ||
			comp == "agent" || comp == "run" {
			return true
		}
		return false
	}
	return pod != "poseidon-gateway" && pod != "poseidon-operator" &&
		!strings.HasPrefix(pod, "poseidon-gateway-") && !strings.HasPrefix(pod, "poseidon-operator-")
}

// ReadPodLogs is PodLogs in any namespace, for k8sguard.Cluster to admit a module to its own.
func (c Cluster) ReadPodLogs(ctx context.Context, namespace, pod string,
	o moduleapi.PodLogOptions) (io.ReadCloser, error) {
	ctx = ctxutil.WithoutValues(ctx)
	if c.Logs == nil {
		return nil, moduleapi.ErrNoPodLogs
	}
	opts := &corev1.PodLogOptions{Container: o.Container}
	if o.TailLines > 0 {
		opts.TailLines = &o.TailLines
	}
	return c.Logs.CoreV1().Pods(namespace).GetLogs(pod, opts).Stream(ctx)
}

// NodeStats implements moduleapi.Cluster: the kubelet on the node's InternalIP, which its serving cert names.
func (c Cluster) NodeStats(ctx context.Context, node string) (io.ReadCloser, error) {
	ctx = ctxutil.WithoutValues(ctx)
	if c.Kubelet == nil {
		return nil, moduleapi.ErrNoNodeStats
	}
	var n corev1.Node
	if err := c.Router.K8s.Get(ctx, client.ObjectKey{Name: node}, &n); err != nil {
		return nil, err
	}
	ip := ""
	for _, a := range n.Status.Addresses {
		if a.Type == corev1.NodeInternalIP {
			ip = a.Address
		}
	}
	if ip == "" {
		return nil, fmt.Errorf("node %s has no InternalIP", node)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+net.JoinHostPort(ip, "10250")+"/stats/summary", nil)
	if err != nil {
		return nil, err
	}
	httpClient := &http.Client{
		Transport: c.Kubelet,
		Timeout:   20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("kubelet on %s answered %s", node, resp.Status)
	}
	return resp.Body, nil
}

// InfoOf is what moduleapi.VesselInfo shows of v.
func InfoOf(v *poseidonv1alpha1.Vessel) moduleapi.VesselInfo {
	return moduleapi.VesselInfo{
		Name:           v.Name,
		OwnerID:        v.Spec.OwnerID,
		OwnerName:      v.Spec.OwnerName,
		Parent:         v.Spec.ParentRef,
		Feature:        cmp.Or(v.Spec.FeatureRef, v.Name),
		Phase:          string(v.Status.Phase),
		URL:            v.Status.URL,
		Busy:           v.Status.AnyBusy(),
		PendingPrompts: len(v.Status.PendingPrompts),
		Created:        v.ReadCreationTime(),
		Labels:         v.Labels,
		Annotations:    v.Annotations,
	}
}
