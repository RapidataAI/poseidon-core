package modhost

import (
	"slices"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func (mh *moduleHost) Services() moduleapi.ServicePoint { return moduleServices{mh} }

type moduleServices struct{ mh *moduleHost }

func (s moduleServices) Offer(name string, v any) {
	m := s.mh.m
	if m.sealed || v == nil {
		panic("modhost: module " + m.man.ID + " offered " + name + " outside Provision or without a value")
	}
	if err := moduleapi.CheckOffer(m.man, name); err != nil {
		panic("modhost: " + err.Error())
	}
	if _, dup := m.offers[name]; dup {
		panic("modhost: module " + m.man.ID + " offered " + name + " twice")
	}
	if m.offers == nil {
		m.offers = map[string]any{}
	}
	m.offers[name] = v
}

func (s moduleServices) Use(name string) (any, bool) {
	if err := moduleapi.CheckUse(s.mh.m.man, name); err != nil {
		panic("modhost: " + err.Error())
	}
	v, ok := s.mh.h.services[name]
	if ok && !s.mh.m.sealed && !slices.Contains(s.mh.m.usedServices, name) {
		s.mh.m.usedServices = append(s.mh.m.usedServices, name)
	}
	return v, ok
}

// commitServices publishes a module's offers once its Provision succeeded.
func (h *Host) commitServices(m *module) {
	if h.services == nil {
		h.services = map[string]any{}
	}
	if h.serviceOwners == nil {
		h.serviceOwners = map[string]*module{}
	}
	for name, v := range m.offers {
		if moduleapi.IsSharedService(name) {
			if h.sharedOffers == nil {
				h.sharedOffers = map[string][]sharedOffer{}
			}
			h.sharedOffers[name] = append(h.sharedOffers[name], sharedOffer{m: m, v: v})
			delete(m.offers, name)
		}
	}
	for name, v := range m.offers {
		h.services[name] = v
		h.serviceOwners[name] = m
	}
	m.offers = nil
}

// withdrawServices removes both primary and elected shared offers owned by a failed module.
func (h *Host) withdrawServices(m *module) {
	for name, owner := range h.serviceOwners {
		if owner == m {
			delete(h.services, name)
			delete(h.serviceOwners, name)
		}
	}
	for name, owner := range h.sharedOwners {
		if owner == m {
			delete(h.services, name)
			delete(h.sharedOwners, name)
		}
	}
}

// usedServiceFailed reports whether m obtained a service during Provision whose owner later failed.
func (h *Host) usedServiceFailed(m *module) bool {
	for _, name := range m.usedServices {
		if _, ok := h.services[name]; !ok {
			return true
		}
	}
	return false
}

type sharedOffer struct {
	m *module
	v any
}

// electShared serves each shared name from the surviving offer listed first in the registry,
// which boot order (moved by Requires and Uses) never changes, and logs the offers it ignores.
func (h *Host) electShared() {
	for name, offers := range h.sharedOffers {
		if cur, ok := h.sharedOwners[name]; ok && !cur.isFailed() {
			continue
		}
		var live []sharedOffer
		for _, o := range offers {
			if !o.m.isFailed() {
				live = append(live, o)
			}
		}
		if len(live) == 0 {
			continue
		}
		holder := slices.MinFunc(live, func(a, b sharedOffer) int { return a.m.index - b.m.index })
		if h.services == nil {
			h.services = map[string]any{}
		}
		if h.sharedOwners == nil {
			h.sharedOwners = map[string]*module{}
		}
		h.services[name] = holder.v
		h.sharedOwners[name] = holder.m
		h.cfg.Log.Info("modules: shared service", "service", name, "holder", holder.m.man.ID)
		for _, o := range live {
			if o.m != holder.m {
				h.cfg.Log.Warn("modules: ignoring a shared service offer; a module listed earlier holds it",
					"service", name, "module", o.m.man.ID, "holder", holder.m.man.ID)
			}
		}
	}
}

// Offered is what a provisioned module offered under name, for core to read after Provision.
func (h *Host) Offered(name string) (any, bool) {
	v, ok := h.services[name]
	return v, ok
}
