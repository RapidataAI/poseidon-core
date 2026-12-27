package modhost

import (
	"context"
	"errors"
	"io"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/RapidataAI/poseidon-core/internal/k8sguard"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func (mh *moduleHost) VCS() moduleapi.VCS {
	var bus moduleapi.VCS = noVCS{}
	if b := mh.h.svc.VCS; b != nil {
		m := mh.m
		bus = b.Scope(m.man.ID, func() bool { return !m.vcsDown.Load() })
	}
	return moduleVCS{VCS: bus, mh: mh}
}

func (mh *moduleHost) Cluster() moduleapi.Cluster {
	if c := mh.h.svc.Cluster; c != nil {
		return k8sguard.Cluster(c, mh.m.man.Namespaces(mh.Getenv)...)
	}
	return noCluster{}
}

// moduleVCS refuses a subscription outside Provision, like Worker.
type moduleVCS struct {
	moduleapi.VCS
	mh *moduleHost
}

func (v moduleVCS) open(what string) {
	if v.mh.m.sealed {
		panic("modhost: module " + v.mh.m.man.ID + " called VCS()." + what + " outside Provision")
	}
}

func (v moduleVCS) OnPR(fn func(context.Context, moduleapi.PREvent) error) {
	v.open("OnPR")
	v.VCS.OnPR(fn)
}

func (v moduleVCS) OnPush(fn func(context.Context, moduleapi.PushEvent) error) {
	v.open("OnPush")
	v.VCS.OnPush(fn)
}

func (v moduleVCS) OnTag(fn func(context.Context, moduleapi.TagEvent) error) {
	v.open("OnTag")
	v.VCS.OnTag(fn)
}

func (v moduleVCS) OnReview(fn func(context.Context, moduleapi.ReviewEvent) error) {
	v.open("OnReview")
	v.VCS.OnReview(fn)
}

func (v moduleVCS) OnReviewRequest(fn func(context.Context, moduleapi.ReviewRequestEvent) error) {
	v.open("OnReviewRequest")
	v.VCS.OnReviewRequest(fn)
}

func (v moduleVCS) OnReadyForReview(fn func(context.Context, moduleapi.ReadyForReviewEvent) error) {
	v.open("OnReadyForReview")
	v.VCS.OnReadyForReview(fn)
}

func (v moduleVCS) OnAutoMerge(fn func(context.Context, moduleapi.AutoMergeEvent) error) {
	v.open("OnAutoMerge")
	v.VCS.OnAutoMerge(fn)
}

func (v moduleVCS) OnComment(fn func(context.Context, moduleapi.CommentEvent) (bool, error)) {
	v.open("OnComment")
	v.VCS.OnComment(fn)
}

func (v moduleVCS) OnCheckSuiteCompleted(fn func(context.Context, moduleapi.CheckSuiteEvent) error) {
	v.open("OnCheckSuiteCompleted")
	v.VCS.OnCheckSuiteCompleted(fn)
}

func (v moduleVCS) OnCommitCI(fn func(context.Context, moduleapi.CommitCIEvent) error) {
	v.open("OnCommitCI")
	v.VCS.OnCommitCI(fn)
}

func (v moduleVCS) OnPipelineRun(fn func(context.Context, moduleapi.PipelineRunEvent) error) {
	v.open("OnPipelineRun")
	v.VCS.OnPipelineRun(fn)
}

func (v moduleVCS) OnPipelineJob(fn func(context.Context, moduleapi.PipelineJobEvent) error) {
	v.open("OnPipelineJob")
	v.VCS.OnPipelineJob(fn)
}

func (v moduleVCS) ClaimReviews(fn func(context.Context, moduleapi.ReviewEvent) (bool, error)) {
	v.open("ClaimReviews")
	v.VCS.ClaimReviews(fn)
}

func (v moduleVCS) ClaimComments(fn func(context.Context, moduleapi.CommentEvent) (bool, error)) {
	v.open("ClaimComments")
	v.VCS.ClaimComments(fn)
}

func (v moduleVCS) ClaimPRWaits(fn func(context.Context, moduleapi.PRLinked) (bool, error)) {
	v.open("ClaimPRWaits")
	v.VCS.ClaimPRWaits(fn)
}

func (v moduleVCS) OnPRLinked(fn func(context.Context, moduleapi.PRLinked) error) {
	v.open("OnPRLinked")
	v.VCS.OnPRLinked(fn)
}

func (v moduleVCS) OnPRRecorded(fn func(context.Context, moduleapi.PRRecorded) error) {
	v.open("OnPRRecorded")
	v.VCS.OnPRRecorded(fn)
}

// noVCS is the bus of a host main gave none (tests only): it keeps no subscriber.
type noVCS struct{}

func (noVCS) OnPR(func(context.Context, moduleapi.PREvent) error)                          {}
func (noVCS) OnPush(func(context.Context, moduleapi.PushEvent) error)                      {}
func (noVCS) OnTag(func(context.Context, moduleapi.TagEvent) error)                        {}
func (noVCS) OnReview(func(context.Context, moduleapi.ReviewEvent) error)                  {}
func (noVCS) OnReviewRequest(func(context.Context, moduleapi.ReviewRequestEvent) error)    {}
func (noVCS) OnReadyForReview(func(context.Context, moduleapi.ReadyForReviewEvent) error)  {}
func (noVCS) OnAutoMerge(func(context.Context, moduleapi.AutoMergeEvent) error)            {}
func (noVCS) OnComment(func(context.Context, moduleapi.CommentEvent) (bool, error))        {}
func (noVCS) OnCheckSuiteCompleted(func(context.Context, moduleapi.CheckSuiteEvent) error) {}
func (noVCS) OnCommitCI(func(context.Context, moduleapi.CommitCIEvent) error)              {}
func (noVCS) OnPipelineRun(func(context.Context, moduleapi.PipelineRunEvent) error)        {}
func (noVCS) OnPipelineJob(func(context.Context, moduleapi.PipelineJobEvent) error)        {}
func (noVCS) OnPRLinked(func(context.Context, moduleapi.PRLinked) error)                   {}
func (noVCS) OnPRRecorded(func(context.Context, moduleapi.PRRecorded) error)               {}
func (noVCS) ClaimReviews(func(context.Context, moduleapi.ReviewEvent) (bool, error))      {}
func (noVCS) ClaimComments(func(context.Context, moduleapi.CommentEvent) (bool, error))    {}
func (noVCS) ClaimPRWaits(func(context.Context, moduleapi.PRLinked) (bool, error))         {}
func (noVCS) PublishPR(context.Context, moduleapi.PREvent) error                           { return nil }
func (noVCS) PublishPush(context.Context, moduleapi.PushEvent) error                       { return nil }
func (noVCS) PublishTag(context.Context, moduleapi.TagEvent) error                         { return nil }
func (noVCS) PublishReview(context.Context, moduleapi.ReviewEvent) error                   { return nil }
func (noVCS) PublishReviewRequest(context.Context, moduleapi.ReviewRequestEvent) error     { return nil }
func (noVCS) PublishReadyForReview(context.Context, moduleapi.ReadyForReviewEvent) error   { return nil }
func (noVCS) PublishAutoMerge(context.Context, moduleapi.AutoMergeEvent) error             { return nil }
func (noVCS) PublishComment(context.Context, moduleapi.CommentEvent) (bool, error)         { return false, nil }
func (noVCS) PublishCheckSuiteCompleted(context.Context, moduleapi.CheckSuiteEvent) error  { return nil }
func (noVCS) PublishCommitCI(context.Context, moduleapi.CommitCIEvent) error               { return nil }
func (noVCS) PublishPipelineRun(context.Context, moduleapi.PipelineRunEvent) error         { return nil }
func (noVCS) PublishPipelineJob(context.Context, moduleapi.PipelineJobEvent) error         { return nil }

var errNoCluster = errors.New("modhost: no cluster configured")

type noCluster struct{}

func (noCluster) Client() client.Client         { return nil }
func (noCluster) SessionsNamespace() string     { return "" }
func (noCluster) ControlPlaneNamespace() string { return "" }
func (noCluster) Vessel(context.Context, string) (moduleapi.VesselInfo, bool, error) {
	return moduleapi.VesselInfo{}, false, errNoCluster
}
func (noCluster) Parent(context.Context, string) (string, error) { return "", errNoCluster }
func (noCluster) PodLogs(context.Context, string, string, moduleapi.PodLogOptions) (io.ReadCloser, error) {
	return nil, errNoCluster
}
func (noCluster) NodeStats(context.Context, string) (io.ReadCloser, error) { return nil, errNoCluster }
