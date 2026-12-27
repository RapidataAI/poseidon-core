package modhost

import (
	"context"

	"github.com/RapidataAI/poseidon-core/gateway/internal/vesselhooks"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func (mh *moduleHost) Vessels() moduleapi.VesselPoint { return moduleVessels{mh} }

type moduleVessels struct{ mh *moduleHost }

func (v moduleVessels) OnCreate(fn func(*moduleapi.VesselCreate)) {
	hooks := v.hooks()
	if err := hooks.OnCreate(v.mh.m.man.ID, fn); err != nil {
		panic("modhost: module " + v.mh.m.man.ID + ": " + err.Error())
	}
}

func (v moduleVessels) OnStop(fn func(ctx context.Context, vessel string)) {
	hooks := v.hooks()
	if err := hooks.OnStop(v.mh.m.man.ID, fn); err != nil {
		panic("modhost: module " + v.mh.m.man.ID + ": " + err.Error())
	}
}

func (v moduleVessels) hooks() *vesselhooks.Hooks {
	m := v.mh.m
	if m.sealed {
		panic("modhost: module " + m.man.ID + " registered a vessel hook outside Provision")
	}
	h := v.mh.h
	if h.svc.Vessels == nil {
		h.svc.Vessels = &vesselhooks.Hooks{Log: h.cfg.Log, Metrics: h.cfg.Metrics}
	}
	return h.svc.Vessels
}
