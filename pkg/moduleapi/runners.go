package moduleapi

import (
	"context"
	"net/http"
	"time"
)

// Runners is core's half of the write-run runner sidecar: the ServiceAccount token projected into
// each vessel's runner alone, and the run fields of the vessel's status the operator acts on.
type Runners interface {
	// Authenticate is the runner surface's SidecarAuth: the vessel X-Poseidon-Vessel names when the
	// bearer is that vessel's runner token, or without that header the run pod a run token is bound to.
	// The agent's own token never passes.
	Authenticate(r *http.Request) (SidecarCaller, error)
	// Enabled reports whether vessel was created with a runner sidecar; false for no such vessel.
	Enabled(ctx context.Context, vessel string) (bool, error)
	// Dispatch queues a started run for the operator to hand to the vessel's runner, waking its pod.
	Dispatch(ctx context.Context, vessel string, runID int64) error
	// Heartbeat stamps that the vessel's runner is executing, which keeps its pod up; nil clears it.
	Heartbeat(ctx context.Context, vessel string, at *time.Time) error
}
