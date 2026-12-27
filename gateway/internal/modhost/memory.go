package modhost

import (
	"context"

	"github.com/RapidataAI/poseidon-core/pkg/ctxutil"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/usermemory"
)

func (mh *moduleHost) Memory() moduleapi.MemoryPoint {
	mh.useSeam(moduleapi.SeamMemory)
	if m := mh.h.svc.Memory; m != nil {
		return opaqueMemory{inner: m}
	}
	return noMemory{}
}

type opaqueMemory struct{ inner moduleapi.MemoryPoint }

func (m opaqueMemory) Pack(owner string) string { return m.inner.Pack(owner) }
func (m opaqueMemory) Owners(ctx context.Context) ([]moduleapi.MemoryOwner, error) {
	return m.inner.Owners(ctxutil.WithoutValues(ctx))
}
func (m opaqueMemory) Read(ctx context.Context, owner string) (int64, []usermemory.File, error) {
	return m.inner.Read(ctxutil.WithoutValues(ctx), owner)
}
func (m opaqueMemory) ReadAt(ctx context.Context, owner string, rev int64) ([]usermemory.File, error) {
	return m.inner.ReadAt(ctxutil.WithoutValues(ctx), owner, rev)
}
func (m opaqueMemory) Rewrite(ctx context.Context, owner string, w moduleapi.MemoryWrite) (int64, []usermemory.File, error) {
	return m.inner.Rewrite(ctxutil.WithoutValues(ctx), owner, w)
}

type noMemory struct{}

func (noMemory) Pack(string) string                                      { return "" }
func (noMemory) Owners(context.Context) ([]moduleapi.MemoryOwner, error) { return nil, nil }
func (noMemory) Read(context.Context, string) (int64, []usermemory.File, error) {
	return 0, []usermemory.File{}, nil
}
func (noMemory) ReadAt(context.Context, string, int64) ([]usermemory.File, error) {
	return nil, moduleapi.ErrMemoryNoRevision
}
func (noMemory) Rewrite(context.Context, string, moduleapi.MemoryWrite) (int64, []usermemory.File, error) {
	return 0, nil, moduleapi.ErrMemoryRefused
}
