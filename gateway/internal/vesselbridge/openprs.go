package vesselbridge

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// openPRSyncInterval is how stale a vessel's open-PR label may get; retention runs in days.
const openPRSyncInterval = 10 * time.Minute

// OpenPRLabeler keeps vesselspec.OpenPRLabel on exactly the vessels the prs table holds an open PR for.
type OpenPRLabeler struct {
	K8s       client.Client
	Namespace string
	// Open names the vessels holding an open PR; *productitems.Store.VesselsWithOpenPRs is one.
	Open func(ctx context.Context) ([]string, error)
	Log  *slog.Logger
}

// Run syncs the labels now and then every openPRSyncInterval until ctx ends.
func (l *OpenPRLabeler) Run(ctx context.Context) {
	ticker := time.NewTicker(openPRSyncInterval)
	defer ticker.Stop()
	for {
		if added, removed, err := l.Sync(ctx); err != nil {
			l.Log.WarnContext(ctx, "open-pr labels: sync failed", "error", err)
		} else if added+removed > 0 {
			l.Log.InfoContext(ctx, "open-pr labels: synced", "added", added, "removed", removed)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Sync labels every vessel with an open PR and unlabels every other one; a failed patch
// is retried by the next pass.
func (l *OpenPRLabeler) Sync(ctx context.Context) (added, removed int, err error) {
	names, err := l.Open(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("listing vessels with open PRs: %w", err)
	}
	open := make(map[string]bool, len(names))
	for _, n := range names {
		open[n] = true
	}
	var list metav1.PartialObjectMetadataList
	list.SetGroupVersionKind(poseidonv1alpha1.GroupVersion.WithKind("VesselList"))
	if err := l.K8s.List(ctx, &list, client.InNamespace(l.Namespace)); err != nil {
		return 0, 0, fmt.Errorf("listing vessels: %w", err)
	}
	var errs int
	for i := range list.Items {
		v := &list.Items[i]
		has := v.Labels[vesselspec.OpenPRLabel] == "true"
		var value any
		switch {
		case open[v.Name] && !has:
			value = "true"
		case !open[v.Name] && has:
			value = nil
		default:
			continue
		}
		if err := l.patch(ctx, v, value); err != nil {
			errs++
			l.Log.WarnContext(ctx, "open-pr labels: patch failed", "vessel", v.Name, "error", err)
			continue
		}
		if value == nil {
			removed++
		} else {
			added++
		}
	}
	if errs > 0 {
		return added, removed, fmt.Errorf("%d vessel label patches failed", errs)
	}
	return added, removed, nil
}

func (l *OpenPRLabeler) patch(ctx context.Context, v *metav1.PartialObjectMetadata, value any) error {
	body := map[string]any{"metadata": map[string]any{"labels": map[string]any{vesselspec.OpenPRLabel: value}}}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return l.K8s.Patch(ctx, v, client.RawPatch(types.MergePatchType, raw))
}
