package modhost

import (
	"fmt"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// InboxRegistry is core's set of Inbox buckets; *inbox.Registry implements it.
type InboxRegistry interface {
	// Check reports why a bucket cannot join: a blank or taken Key, Kind or Order.
	Check(b moduleapi.InboxBucket) error
	Register(owner string, src moduleapi.InboxSource) error
	// Drop removes every bucket owner registered.
	Drop(owner string)
}

func (mh *moduleHost) Inbox() moduleapi.InboxPoint { return moduleInbox{mh} }

type moduleInbox struct{ mh *moduleHost }

type snapshotInboxSource struct {
	bucket moduleapi.InboxBucket
	moduleapi.InboxSource
}

func (s snapshotInboxSource) Bucket() moduleapi.InboxBucket { return s.bucket }

// Register keeps src until the module's Provision returns nil; a refused bucket panics,
// which fails the module.
func (p moduleInbox) Register(src moduleapi.InboxSource) {
	m := p.mh.m
	if m.sealed || src == nil {
		panic("modhost: module " + m.man.ID + " registered an inbox source outside Provision or a nil one")
	}
	b := src.Bucket()
	if reg := p.mh.h.svc.Inbox; reg != nil {
		if err := reg.Check(b); err != nil {
			panic(fmt.Sprintf("modhost: module %s: %v", m.man.ID, err))
		}
	}
	for _, other := range m.inbox {
		if o := other.Bucket(); o.Key == b.Key || o.Kind == b.Kind || o.Order == b.Order {
			panic(fmt.Sprintf("modhost: module %s registered inbox buckets %+v and %+v that collide", m.man.ID, o, b))
		}
	}
	m.inbox = append(m.inbox, snapshotInboxSource{bucket: b, InboxSource: src})
}

type sourceRegistry[T any] interface {
	Register(owner string, src T) error
	Drop(owner string)
}

func commitSources[T any](reg sourceRegistry[T], owner string, items []T) error {
	if reg == nil {
		return nil
	}
	for _, src := range items {
		if err := reg.Register(owner, src); err != nil {
			reg.Drop(owner)
			return err
		}
	}
	return nil
}

func withdrawSources[T any](reg sourceRegistry[T], owner string) {
	if reg != nil {
		reg.Drop(owner)
	}
}

func (h *Host) commitInbox(m *module) error { return commitSources(h.svc.Inbox, m.man.ID, m.inbox) }
func (h *Host) withdrawInbox(m *module)     { withdrawSources(h.svc.Inbox, m.man.ID) }
