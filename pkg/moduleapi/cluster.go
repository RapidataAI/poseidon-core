package moduleapi

import (
	"context"
	"errors"
	"io"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Cluster is the Kubernetes cluster the gateway runs vessels in, as its service account
// sees it.
type Cluster interface {
	// Client reads and writes objects, never a Secret (Forbidden).
	Client() client.Client
	// SessionsNamespace holds vessels, their pods and module workloads.
	SessionsNamespace() string
	// ControlPlaneNamespace holds the gateway's own Secrets (MCP grants).
	ControlPlaneNamespace() string
	// Vessel looks a vessel up by name; ok is false when no Vessel has it.
	Vessel(ctx context.Context, name string) (v VesselInfo, ok bool, err error)
	// Parent names the vessel that spawned name, also after name's Vessel is gone; "" for a root.
	Parent(ctx context.Context, name string) (string, error)
	// PodLogs streams a container's log from a pod in a sessions namespace (the namespace of
	// an object read there); any other namespace is Forbidden, and ErrNoPodLogs means no reader.
	// The module's own namespaces (Manifest.NamespaceEnv) read too.
	PodLogs(ctx context.Context, namespace, pod string, o PodLogOptions) (io.ReadCloser, error)
	// NodeStats is the kubelet's read-only /stats/summary JSON for a node (RBAC nodes/stats);
	// ErrNoNodeStats means the gateway reaches no kubelet.
	NodeStats(ctx context.Context, node string) (io.ReadCloser, error)
}

// ErrNoNodeStats is NodeStats on a gateway that cannot reach the kubelets.
var ErrNoNodeStats = errors.New("moduleapi: node stats are not available")

// PodLogOptions picks the container and the trailing lines; TailLines 0 is the whole log.
type PodLogOptions struct {
	Container string
	TailLines int64
}

// ErrNoPodLogs is PodLogs on a gateway that has no client for the log subresource.
var ErrNoPodLogs = errors.New("moduleapi: pod logs are not available")

// VesselInfo is what a module reads of one vessel.
type VesselInfo struct {
	Name      string
	OwnerID   string
	OwnerName string
	Parent    string // the vessel that spawned it; "" for a root
	// Feature is the root of the feature tree it works in: its own name for a root.
	Feature string
	// Phase is "Running", "Sleeping", "Failed", or "" until the operator first reconciles it.
	Phase string
	// URL is the session's own page (its web terminal); "" until the operator exposed it.
	URL string
	// Busy is a turn, subagent or background task in flight in any of its sessions.
	Busy bool
	// PendingPrompts counts queued prompts not yet delivered into a session.
	PendingPrompts int
	Created        time.Time
	Labels         map[string]string
	Annotations    map[string]string
}
