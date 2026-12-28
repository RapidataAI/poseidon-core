package modhost

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agentapi"
	"github.com/RapidataAI/poseidon-core/pkg/ctxutil"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

const chatKeeperTimeout = 5 * time.Second

type pendingRelay struct {
	name   string
	isEcho func(string) bool
}

func (mh *moduleHost) Chats() moduleapi.ChatPoint { return moduleChats{mh} }

type moduleChats struct{ mh *moduleHost }

var _ moduleapi.ChatUploads = moduleChats{}

func (c moduleChats) point() *agentapi.ChatPoint { return c.mh.h.svc.Chats }

// Kinds keeps the prefixes until Provision returns nil; a taken one fails the module.
func (c moduleChats) Kinds(prefixes ...string) {
	m := c.mh.m
	if m.sealed {
		panic("modhost: module " + m.man.ID + " claimed chat kinds outside Provision")
	}
	if err := c.point().CheckKinds(m.man.ID, prefixes...); err != nil {
		panic(fmt.Sprintf("modhost: module %s: %v", m.man.ID, err))
	}
	m.kinds = append(m.kinds, prefixes...)
}

func (c moduleChats) Relay(name string, isEcho func(string) bool) {
	m := c.mh.m
	if m.sealed {
		panic("modhost: module " + m.man.ID + " declared relay " + name + " outside Provision")
	}
	if err := c.point().CheckRelay(name, isEcho); err != nil {
		panic(fmt.Sprintf("modhost: module %s: %v", m.man.ID, err))
	}
	for _, r := range m.relays {
		if r.name == name {
			panic(fmt.Sprintf("modhost: module %s declared relay %q twice", m.man.ID, name))
		}
	}
	m.relays = append(m.relays, pendingRelay{name, isEcho})
}

func (c moduleChats) Note(ctx context.Context, to moduleapi.ChatRef, text string, a moduleapi.ChatAction) {
	if c.mh.claims(a.Kind) {
		c.point().Note(ctxutil.WithoutValues(ctx), to, text, a)
	}
}

func (c moduleChats) Inject(ctx context.Context, to moduleapi.ChatRef, relay, prompt string, shown moduleapi.Shown) error {
	if note, a := shown.Note(); note != "" && !c.mh.claims(a.Kind) {
		return fmt.Errorf("modhost: module %s injected with a note of kind %q it never claimed", c.mh.m.man.ID, a.Kind)
	}
	return c.point().Inject(ctxutil.WithoutValues(ctx), c.mh.m.man.ID, to, relay, prompt, shown)
}

func (c moduleChats) Upload(ctx context.Context, userID, id string) (moduleapi.Image, error) {
	return c.point().Upload(ctxutil.WithoutValues(ctx), userID, id)
}

func (c moduleChats) Share(ctx context.Context, to moduleapi.ChatRef, userID string) error {
	return c.point().Share(ctxutil.WithoutValues(ctx), to, userID)
}

// ArchiveQuiet leaves out every chat a running module's keeper keeps; a failing keeper archives nothing.
func (c moduleChats) ArchiveQuiet(ctx context.Context, quiet map[string]time.Duration) (int64, error) {
	ctx = ctxutil.WithoutValues(ctx)
	ids := slices.Sorted(maps.Keys(quiet))
	for _, k := range c.mh.h.svc.ChatPoints.Keepers() {
		if len(ids) == 0 {
			break
		}
		start := time.Now()
		kctx, cancel := context.WithTimeout(ctx, chatKeeperTimeout)
		kept, err := keep(kctx, k.Keep, slices.Clone(ids))
		timedOut := kctx.Err() == context.DeadlineExceeded && ctx.Err() == nil
		cancel()
		outcome := obs.HookOK
		if timedOut {
			outcome = obs.HookTimeout
			if err == nil {
				err = context.DeadlineExceeded
			}
		} else if err != nil {
			outcome = obs.HookError
		}
		c.mh.h.svc.ChatPoints.Metrics().RecordModuleHook(ctx, k.Module, "chat_keeper", outcome, time.Since(start))
		if err != nil {
			return 0, fmt.Errorf("modhost: chat keeper of module %s: %w", k.Module, err)
		}
		if len(kept) > 0 {
			quiet = maps.Clone(quiet)
			for _, id := range kept {
				delete(quiet, id)
			}
			ids = slices.Sorted(maps.Keys(quiet))
		}
	}
	return c.point().ArchiveQuiet(ctx, quiet)
}

func keep(ctx context.Context, k moduleapi.ChatKeeper, ids []string) ([]string, error) {
	type res struct {
		kept []string
		err  error
	}
	done := make(chan res, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- res{err: fmt.Errorf("panic: %v", r)}
			}
		}()
		kept, err := k(ctx, ids)
		done <- res{kept: kept, err: err}
	}()
	select {
	case r := <-done:
		return r.kept, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c moduleChats) Surface(ctx context.Context, id string) error {
	return c.point().Surface(ctxutil.WithoutValues(ctx), id)
}

func (c moduleChats) MarkUnreadSince(ctx context.Context, id, userID string, since time.Time) error {
	return c.point().MarkUnreadSince(ctxutil.WithoutValues(ctx), id, userID, since)
}

func (c moduleChats) MarkDone(ctx context.Context, id string, done bool) error {
	return c.point().MarkDone(ctxutil.WithoutValues(ctx), id, done)
}

func (c moduleChats) OnSettled(fn moduleapi.SettledLine) {
	c.mh.mustProvision("a settled line")
	if fn == nil {
		panic("modhost: module " + c.mh.m.man.ID + " registered a nil settled line")
	}
	c.mh.m.work.chats.Settled = append(c.mh.m.work.chats.Settled, fn)
}

func (c moduleChats) SettledLines(ctx context.Context, to moduleapi.ChatRef) []string {
	return c.mh.h.svc.ChatPoints.SettledLines(ctxutil.WithoutValues(ctx), to)
}

func (c moduleChats) ImageLinks(fn moduleapi.ChatImageLink) {
	c.mh.mustProvision("a chat image linker")
	if fn == nil {
		panic("modhost: module " + c.mh.m.man.ID + " registered a nil chat image linker")
	}
	c.mh.m.work.chats.Images = append(c.mh.m.work.chats.Images, fn)
}

func (c moduleChats) Overlay(o moduleapi.ChatOverlay) {
	c.mh.mustProvision("a chat overlay")
	c.mh.m.work.chats.Overlays = append(c.mh.m.work.chats.Overlays, o)
}

func (c moduleChats) Keep(k moduleapi.ChatKeeper) {
	c.mh.mustProvision("a chat keeper")
	if k == nil {
		panic("modhost: module " + c.mh.m.man.ID + " registered a nil chat keeper")
	}
	c.mh.m.work.chats.Keepers = append(c.mh.m.work.chats.Keepers, k)
}

func (c moduleChats) OnTurnEnd(hook moduleapi.TurnEndHook) {
	c.mh.mustProvision("a turn-end hook")
	if hook == nil {
		panic("modhost: module " + c.mh.m.man.ID + " registered a nil turn-end hook")
	}
	c.mh.m.work.chats.TurnEnds = append(c.mh.m.work.chats.TurnEnds, hook)
}

func (c moduleChats) Action(verb string, h moduleapi.ChatHandler) {
	c.mh.mustProvision("chat action " + verb)
	m := c.mh.m
	switch {
	case h == nil:
		panic("modhost: module " + m.man.ID + " registered chat action " + verb + " without a handler")
	case !slices.Contains(m.man.Paths.ChatActions, verb):
		panic(fmt.Sprintf("modhost: module %s: chat action %q is not in its Paths.ChatActions %v", m.man.ID, verb, m.man.Paths.ChatActions))
	case m.work.chats.Actions[verb] != nil:
		panic("modhost: module " + m.man.ID + " registered chat action " + verb + " twice")
	}
	if m.work.chats.Actions == nil {
		m.work.chats.Actions = map[string]moduleapi.ChatHandler{}
	}
	m.work.chats.Actions[verb] = h
}

// claims reports whether the module claimed kind's prefix, logging a refused note.
func (mh *moduleHost) claims(kind string) bool {
	if p := mh.h.svc.Chats; p != nil && p.Claims(mh.m.man.ID, kind) {
		return true
	}
	slog.Error("modules: dropped a chat note of a kind the module never claimed (Chats().Kinds)",
		"module", mh.m.man.ID, "kind", kind)
	return false
}

// checkNote makes a Noted route's describer drop a note of an unclaimed kind.
func (mh *moduleHost) checkNote(n moduleapi.Note) moduleapi.Note {
	d := n.Describer()
	if d == nil {
		return n
	}
	return moduleapi.Noted(func(call moduleapi.AgentCall) (string, moduleapi.ChatAction, bool) {
		text, a, ok := d(call)
		return text, a, ok && mh.claims(a.Kind)
	})
}

// commitChats claims a provisioned module's kinds and declares its relays.
func (h *Host) commitChats(m *module) error {
	p := h.svc.Chats
	if err := p.ClaimKinds(m.man.ID, m.kinds...); err != nil {
		return err
	}
	for _, r := range m.relays {
		if err := p.AddRelay(m.man.ID, r.name, r.isEcho); err != nil {
			return err
		}
	}
	return nil
}

func (c moduleChats) Fork(ctx context.Context, from moduleapi.ChatRef, opts moduleapi.ForkOptions) (moduleapi.Forked, error) {
	return c.point().Fork(ctxutil.WithoutValues(ctx), from, opts)
}
