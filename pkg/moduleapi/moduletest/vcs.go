package moduletest

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/RapidataAI/poseidon-core/internal/k8sguard"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vcsapi"
	"github.com/RapidataAI/poseidon-core/pkg/vcsbus"
)

// vcsArea is the Host's VCS bus, cluster client, and what the module published.
type vcsArea struct {
	mu        sync.Mutex
	bus       *vcsbus.Bus
	cluster   moduleapi.Cluster
	published []any
}

// WithVCS hands bus as the one behind Host.VCS, e.g. to subscribe a test's own recorder
// before the module provisions.
func WithVCS(bus *vcsbus.Bus) Option { return func(h *Host) { h.vcs.bus = bus } }

// WithVCSService seeds the shared VCS service (moduleapi.VCSService) for consumer module tests.
func WithVCSService(p vcsapi.Provider) Option {
	return WithService(vcsapi.ServiceName, p)
}

// WithCluster replaces the default *Cluster fake: an empty fake client, namespace "poseidon".
func WithCluster(c moduleapi.Cluster) Option { return func(h *Host) { h.vcs.cluster = c } }

// VCS implements moduleapi.Host: the module's subscriptions and publications on VCSBus.
func (h *Host) VCS() moduleapi.VCS {
	return recordingVCS{VCS: h.VCSBus().Scope(h.manifest.ID, nil), h: h}
}

// VCSBus is the bus behind VCS. Publish on it to drive the module's subscribers as the
// webhook would, and PublishPRLinked or PublishPRRecorded as core's PR tracking would.
func (h *Host) VCSBus() *vcsbus.Bus {
	h.vcs.mu.Lock()
	defer h.vcs.mu.Unlock()
	if h.vcs.bus == nil {
		h.vcs.bus = vcsbus.New()
	}
	return h.vcs.bus
}

// Published returns the events the module published through VCS, in order.
func (h *Host) Published() []any {
	h.vcs.mu.Lock()
	defer h.vcs.mu.Unlock()
	return append([]any(nil), h.vcs.published...)
}

// Cluster implements moduleapi.Host; its client refuses Secrets, as the gateway's does.
func (h *Host) Cluster() moduleapi.Cluster {
	h.vcs.mu.Lock()
	defer h.vcs.mu.Unlock()
	if h.vcs.cluster == nil {
		h.vcs.cluster = &Cluster{}
	}
	return k8sguard.Cluster(h.vcs.cluster, h.manifest.Namespaces(h.Getenv)...)
}

// recordingVCS records each event the module publishes before the bus delivers it.
type recordingVCS struct {
	moduleapi.VCS
	h *Host
}

func (r recordingVCS) record(ev any) {
	r.h.vcs.mu.Lock()
	defer r.h.vcs.mu.Unlock()
	r.h.vcs.published = append(r.h.vcs.published, ev)
}

func (r recordingVCS) PublishPR(ctx context.Context, ev moduleapi.PREvent) error {
	r.record(ev)
	return r.VCS.PublishPR(ctx, ev)
}

func (r recordingVCS) PublishPush(ctx context.Context, ev moduleapi.PushEvent) error {
	r.record(ev)
	return r.VCS.PublishPush(ctx, ev)
}

func (r recordingVCS) PublishTag(ctx context.Context, ev moduleapi.TagEvent) error {
	r.record(ev)
	return r.VCS.PublishTag(ctx, ev)
}

func (r recordingVCS) PublishReview(ctx context.Context, ev moduleapi.ReviewEvent) error {
	r.record(ev)
	return r.VCS.PublishReview(ctx, ev)
}

func (r recordingVCS) PublishReviewRequest(ctx context.Context, ev moduleapi.ReviewRequestEvent) error {
	r.record(ev)
	return r.VCS.PublishReviewRequest(ctx, ev)
}

func (r recordingVCS) PublishReadyForReview(ctx context.Context, ev moduleapi.ReadyForReviewEvent) error {
	r.record(ev)
	return r.VCS.PublishReadyForReview(ctx, ev)
}

func (r recordingVCS) PublishAutoMerge(ctx context.Context, ev moduleapi.AutoMergeEvent) error {
	r.record(ev)
	return r.VCS.PublishAutoMerge(ctx, ev)
}

func (r recordingVCS) PublishComment(ctx context.Context, ev moduleapi.CommentEvent) (bool, error) {
	r.record(ev)
	return r.VCS.PublishComment(ctx, ev)
}

func (r recordingVCS) PublishCheckSuiteCompleted(ctx context.Context, ev moduleapi.CheckSuiteEvent) error {
	r.record(ev)
	return r.VCS.PublishCheckSuiteCompleted(ctx, ev)
}

func (r recordingVCS) PublishCommitCI(ctx context.Context, ev moduleapi.CommitCIEvent) error {
	r.record(ev)
	return r.VCS.PublishCommitCI(ctx, ev)
}

func (r recordingVCS) PublishPipelineRun(ctx context.Context, ev moduleapi.PipelineRunEvent) error {
	r.record(ev)
	return r.VCS.PublishPipelineRun(ctx, ev)
}

func (r recordingVCS) PublishPipelineJob(ctx context.Context, ev moduleapi.PipelineJobEvent) error {
	r.record(ev)
	return r.VCS.PublishPipelineJob(ctx, ev)
}

// Cluster is a fake moduleapi.Cluster over a controller-runtime client.
type Cluster struct {
	K8s          client.Client
	Sessions     string
	ControlPlane string
	Vessels      map[string]moduleapi.VesselInfo
	Gone         map[string]string
	Logs         map[string]string
	Stats        map[string]string

	once sync.Once
}

func (c *Cluster) Client() client.Client {
	c.once.Do(func() {
		if c.K8s == nil {
			c.K8s = fake.NewClientBuilder().Build()
		}
	})
	return c.K8s
}

func (c *Cluster) SessionsNamespace() string {
	if c.Sessions == "" {
		return "poseidon"
	}
	return c.Sessions
}

func (c *Cluster) ControlPlaneNamespace() string {
	if c.ControlPlane == "" {
		return c.SessionsNamespace()
	}
	return c.ControlPlane
}

func (c *Cluster) Vessel(_ context.Context, name string) (moduleapi.VesselInfo, bool, error) {
	v, ok := c.Vessels[name]
	if ok && v.Name == "" {
		v.Name = name
	}
	return v, ok, nil
}

func (c *Cluster) Parent(_ context.Context, name string) (string, error) {
	if v, ok := c.Vessels[name]; ok {
		return v.Parent, nil
	}
	return c.Gone[name], nil
}

func (c *Cluster) PodLogs(_ context.Context, namespace, pod string,
	o moduleapi.PodLogOptions) (io.ReadCloser, error) {
	if c.Logs == nil {
		return nil, moduleapi.ErrNoPodLogs
	}
	if namespace != c.SessionsNamespace() {
		return nil, apierrors.NewForbidden(schema.GroupResource{Resource: "pods/log"}, pod,
			errors.New("a module reads pod logs only in the sessions namespace"))
	}
	return c.ReadPodLogs(context.Background(), namespace, pod, o)
}

func (c *Cluster) NodeStats(_ context.Context, node string) (io.ReadCloser, error) {
	if c.Stats == nil {
		return nil, moduleapi.ErrNoNodeStats
	}
	text, ok := c.Stats[node]
	if !ok {
		return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "nodes"}, node)
	}
	return io.NopCloser(strings.NewReader(text)), nil
}

func (c *Cluster) ReadPodLogs(_ context.Context, namespace, pod string,
	o moduleapi.PodLogOptions) (io.ReadCloser, error) {
	if c.Logs == nil {
		return nil, moduleapi.ErrNoPodLogs
	}
	text, ok := c.Logs[namespace+"/"+pod+"/"+o.Container]
	if !ok {
		return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, pod)
	}
	body, newline := strings.CutSuffix(text, "\n")
	lines := strings.SplitAfter(body, "\n")
	if n := int64(len(lines)); o.TailLines > 0 && n > o.TailLines {
		text = strings.Join(lines[n-o.TailLines:], "")
		if newline {
			text += "\n"
		}
	}
	return io.NopCloser(strings.NewReader(text)), nil
}
