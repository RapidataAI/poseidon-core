package modhost

import (
	"runtime/debug"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

const fanoutQueueCap = 64

type fanoutMessage struct {
	key     string
	payload []byte
}

func (mh *moduleHost) Fanout() moduleapi.Fanout {
	return moduleFanout{bus: mh.h.svc.Fanout, m: mh.m, prefix: mh.m.man.ID + "/"}
}

// moduleFanout keeps one module's topics apart from every other module's and blocks delivery
// until Host.Seal activates surviving modules, preventing callbacks against unfinished or failed state.
type moduleFanout struct {
	bus    moduleapi.Fanout
	m      *module
	prefix string
}

func (f moduleFanout) Publish(topic, key string, payload []byte) {
	if f.bus != nil && f.m.live.Load() && !f.m.vcsDown.Load() {
		f.bus.Publish(f.prefix+topic, key, payload)
	}
}

func (f moduleFanout) Subscribe(topic string, fn func(key string, payload []byte)) {
	if f.m.sealed || fn == nil {
		panic("modhost: module " + f.m.man.ID + " subscribed to fanout outside Provision or with a nil handler")
	}
	f.m.fanoutSubs = append(f.m.fanoutSubs, fanoutSub{topic: f.prefix + topic, fn: fn})
}

// activateFanout binds buffered subscriptions for surviving StatusOK modules after Seal,
// dispatching each subscriber over its own bounded queue so a slow or panicking module cannot
// stall the shared LISTEN loop.
func (h *Host) activateFanout() {
	for _, m := range h.order {
		if m.status() != StatusOK {
			m.fanoutSubs = nil
			continue
		}
		m.live.Store(true)
		if h.svc.Fanout == nil {
			m.fanoutSubs = nil
			continue
		}
		for _, sub := range m.fanoutSubs {
			mod, fn, topic := m, sub.fn, sub.topic
			queue := make(chan fanoutMessage, fanoutQueueCap)
			go func() {
				for msg := range queue {
					if !mod.live.Load() || mod.vcsDown.Load() {
						continue
					}
					func() {
						defer func() {
							if r := recover(); r != nil {
								h.cfg.Log.Error("modules: fanout subscriber panicked",
									"module", mod.man.ID, "topic", topic, "panic", r, "stack", string(debug.Stack()))
							}
						}()
						fn(msg.key, msg.payload)
					}()
				}
			}()
			h.svc.Fanout.Subscribe(topic, func(key string, payload []byte) {
				if !mod.live.Load() || mod.vcsDown.Load() {
					return
				}
				cp := append([]byte(nil), payload...)
				select {
				case queue <- fanoutMessage{key: key, payload: cp}:
				default:
					h.cfg.Log.Warn("modules: fanout subscriber queue full; dropping event",
						"module", mod.man.ID, "topic", topic, "key", key)
				}
			})
		}
		m.fanoutSubs = nil
	}
}
