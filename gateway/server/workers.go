package server

import (
	"context"
	"log/slog"
	"time"

	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agentapi"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vesselbridge"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vesselhooks"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// workersLease names the Lease whose holder is the one replica running the background loops.
const workersLease = "poseidon-gateway-workers"

// workerDeps is what the gateway's background loops are built from.
type workerDeps struct {
	config      *rest.Config
	database    *db.DB
	itemStore   *productitems.Store
	router      *vessel.Router
	vesselHooks *vesselhooks.Hooks
	chatStore   *chatstore.Store
	chatPoint   *agentapi.ChatPoint
	k8sClient   client.Client
	namespace   string
}

// attachmentMoveDelay is how long a new leader waits before moving attachment bytes out of
// Postgres, and between attempts after a failed one.
const attachmentMoveDelay = 10 * time.Minute

// moveAttachmentBytes waits out a rolling update (older gateways read only Postgres bytes), moves
// attachment bytes to the blob store, then hourly catches any those gateways still wrote.
func moveAttachmentBytes(ctx context.Context, chats *chatstore.Store) {
	wait, report := attachmentMoveDelay, true
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = time.Hour
		err := chats.MoveAttachmentBytes(ctx, slog.Default(), report)
		report = false
		if err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "chat: moving attachment bytes failed; trying again",
				"err", err, "retryIn", attachmentMoveDelay)
			wait = attachmentMoveDelay
		}
	}
}

// startBackgroundWorkers runs core's loops on the leader until ctx ends.
func startBackgroundWorkers(ctx context.Context, d workerDeps) {
	go d.chatStore.SweepUnsentAttachments(ctx, slog.Default())
	go moveAttachmentBytes(ctx, d.chatStore)

	go vesselbridge.NewReconciler(d.database, d.router, slog.Default()).Run(ctx)
	go d.router.RunLimitResumes(ctx)

	watcher := vesselbridge.NewWatcher(slog.Default())
	watcher.Stopped = d.vesselHooks.Stopped
	repin := &vesselbridge.RepinNote{K8s: d.k8sClient, Note: func(ctx context.Context, vessel, text string) {
		action := moduleapi.ChatAction{Kind: chatstore.ActionPlatformRepin}
		d.chatPoint.Note(ctx, moduleapi.ChatRef{Vessel: vessel}, text, action)
	}}
	watcher.Changed = repin.Seen
	watcher.Hosted = func(ctx context.Context, v *poseidonv1alpha1.Vessel) {
		if err := d.itemStore.HostVessel(ctx, v.Name, v.Spec.OwnerID); err != nil {
			slog.WarnContext(ctx, "vessel watcher: recording a hosted vessel failed", "vessel", v.Name, "error", err)
		}
	}
	watcher.Gone = func(ctx context.Context, vessel string) {
		if err := d.itemStore.MarkVesselGone(ctx, vessel); err != nil {
			slog.WarnContext(ctx, "vessel watcher: recording a gone vessel failed", "vessel", vessel, "error", err)
		}
	}
	watcher.Synced = func(ctx context.Context, present []string) {
		n, err := d.itemStore.SweepGoneVessels(ctx, present)
		if err != nil {
			slog.WarnContext(ctx, "vessel watcher: gone sweep failed", "error", err)
			return
		}
		slog.InfoContext(ctx, "vessel watcher: gone sweep", "marked", n, "present", len(present))
	}
	labeler := &vesselbridge.OpenPRLabeler{
		K8s: d.k8sClient, Namespace: d.namespace, Open: d.itemStore.VesselsWithOpenPRs, Log: slog.Default(),
	}
	go labeler.Run(ctx)
	go func() {
		if err := watcher.Start(ctx, d.config, scheme, []string{d.namespace}); err != nil {
			slog.Error("vessel stop watcher exited", "error", err)
		}
	}()
}
