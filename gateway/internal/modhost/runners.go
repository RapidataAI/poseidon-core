package modhost

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/ctxutil"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func (mh *moduleHost) Runners() moduleapi.Runners {
	mh.useSeam(moduleapi.SeamRunners)
	if r := mh.h.svc.Runners; r != nil {
		return opaqueRunners{inner: r}
	}
	return noRunners{}
}

type opaqueRunners struct{ inner moduleapi.Runners }

func (r opaqueRunners) Authenticate(req *http.Request) (moduleapi.SidecarCaller, error) {
	return r.inner.Authenticate(req)
}
func (r opaqueRunners) Enabled(ctx context.Context, vessel string) (bool, error) {
	return r.inner.Enabled(ctxutil.WithoutValues(ctx), vessel)
}
func (r opaqueRunners) Dispatch(ctx context.Context, vessel string, runID int64) error {
	return r.inner.Dispatch(ctxutil.WithoutValues(ctx), vessel, runID)
}
func (r opaqueRunners) Heartbeat(ctx context.Context, vessel string, at *time.Time) error {
	return r.inner.Heartbeat(ctxutil.WithoutValues(ctx), vessel, at)
}

// errNoRunners is every runner call on a host main gave no Runners (tests only).
var errNoRunners = errors.New("modhost: no write-run runners configured")

type noRunners struct{}

func (noRunners) Authenticate(*http.Request) (moduleapi.SidecarCaller, error) {
	return moduleapi.SidecarCaller{}, errNoRunners
}
func (noRunners) Enabled(context.Context, string) (bool, error)       { return false, errNoRunners }
func (noRunners) Dispatch(context.Context, string, int64) error       { return errNoRunners }
func (noRunners) Heartbeat(context.Context, string, *time.Time) error { return errNoRunners }
