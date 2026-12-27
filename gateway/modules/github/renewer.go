package github

import (
	"context"
	"log/slog"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// renewTick is how often the renewer looks for running vessels whose tokens are due.
const renewTick = time.Minute

// renewRetry is when the renewer looks again at a vessel whose renewal failed or left its tokens
// due, so a GitHub outage does not spend the App's rate limit every tick.
const renewRetry = 5 * time.Minute

// tokenRenewer is the part of ghinstall.Service the renewer drives.
type tokenRenewer interface {
	Renew(ctx context.Context, key, owner string) (time.Time, error)
}

// renewRunningVesselTokens keeps every running vessel's workload tokens renewed ahead of its own
// refresh, so GET /agent/secrets answers from the cache instead of minting on the request.
func renewRunningVesselTokens(ctx context.Context, tokens tokenRenewer, cluster moduleapi.Cluster, log *slog.Logger) {
	due := map[string]time.Time{}
	tick := time.NewTicker(renewTick)
	defer tick.Stop()
	for {
		renewDueVessels(ctx, tokens, cluster, due, time.Now(), log)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// renewDueVessels renews each running vessel whose next look (due) has come, and forgets vessels
// no longer running.
func renewDueVessels(
	ctx context.Context, tokens tokenRenewer, cluster moduleapi.Cluster,
	due map[string]time.Time, now time.Time, log *slog.Logger,
) {
	var list poseidonv1alpha1.VesselList
	if err := cluster.Client().List(ctx, &list, client.InNamespace(cluster.SessionsNamespace())); err != nil {
		log.WarnContext(ctx, "github: token renewer could not list vessels", "error", err)
		return
	}
	running := make(map[string]bool, len(list.Items))
	for i := range list.Items {
		if ctx.Err() != nil {
			return
		}
		v := &list.Items[i]
		if v.Status.Phase != poseidonv1alpha1.VesselPhaseRunning || v.Spec.OwnerID == "" || vesselspec.ReassignBlocked(v) {
			continue
		}
		running[v.Name] = true
		if at, ok := due[v.Name]; ok && now.Before(at) {
			continue
		}
		next, err := tokens.Renew(ctx, v.Name, v.Spec.OwnerID)
		if err != nil {
			log.WarnContext(ctx, "github: token renewal failed; the vessel's own ask mints instead",
				"vessel", v.Name, "error", err)
		}
		if err != nil || !next.After(now) {
			next = now.Add(renewRetry)
		}
		due[v.Name] = next
	}
	for name := range due {
		if !running[name] {
			delete(due, name)
		}
	}
}
