package modhost

import (
	"fmt"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// NavigationRegistry is core's set of top-bar badges; *navigation.Registry implements it.
type NavigationRegistry interface {
	Check(src moduleapi.NavigationSource) error
	Register(owner string, src moduleapi.NavigationSource) error
	// Drop removes every badge owner registered.
	Drop(owner string)
}

func (mh *moduleHost) Navigation() moduleapi.NavigationPoint { return moduleNavigation{mh} }

type moduleNavigation struct{ mh *moduleHost }

// Register keeps src until the module's Provision returns nil; a refused one panics, which
// fails the module.
func (p moduleNavigation) Register(src moduleapi.NavigationSource) {
	m := p.mh.m
	if m.sealed {
		panic("modhost: module " + m.man.ID + " registered a navigation badge outside Provision")
	}
	if reg := p.mh.h.svc.Navigation; reg != nil {
		if err := reg.Check(src); err != nil {
			panic(fmt.Sprintf("modhost: module %s: %v", m.man.ID, err))
		}
	}
	for _, other := range m.nav {
		if other.TabID == src.TabID {
			panic(fmt.Sprintf("modhost: module %s registered navigation tab %q twice", m.man.ID, src.TabID))
		}
	}
	m.nav = append(m.nav, src)
}

func (h *Host) commitNavigation(m *module) error {
	return commitSources(h.svc.Navigation, m.man.ID, m.nav)
}
func (h *Host) withdrawNavigation(m *module) { withdrawSources(h.svc.Navigation, m.man.ID) }
