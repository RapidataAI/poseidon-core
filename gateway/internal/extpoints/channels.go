package extpoints

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

// namedChannel is a channel and the module (or core) that claimed its source.
type namedChannel struct {
	Module  string
	Title   string
	Channel moduleapi.Channel
}

// Channels dispatches each per-chat call to the one channel that claimed the chat's source.
type Channels struct {
	gate
	bySource    map[string]namedChannel
	claimed     map[string]string
	linkMu      sync.Mutex
	linkTripped map[string]time.Time
}

// NewChannels returns an open registry that refuses moduleapi.DashboardSource, core's own chats.
func NewChannels() *Channels {
	return &Channels{bySource: map[string]namedChannel{}, claimed: map[string]string{}}
}

// CheckClaim says whether module may claim source, without claiming it.
func (c *Channels) CheckClaim(module, source string) error {
	switch {
	case strings.TrimSpace(source) == "" || source != strings.TrimSpace(source):
		return errorf(module, "channel source %q: want a non-blank, trimmed chats.source", source)
	case source == moduleapi.DashboardSource:
		return errorf(module, "channel source %q is core's", source)
	case c.claimed[source] != "" && c.claimed[source] != module:
		return errorf(module, "channel source %q is claimed by %s", source, c.claimed[source])
	case c.bySource[source].Channel != nil:
		return errorf(module, "channel source %q is claimed by %s", source, c.bySource[source].Module)
	}
	for _, ch := range c.bySource {
		if ch.Module == module {
			return errorf(module, "a module claims one channel source")
		}
	}
	return nil
}

// Claim makes ch the channel of source for module. It panics once the registry is sealed.
func (c *Channels) Claim(module, source string, ch moduleapi.Channel) error {
	return c.ClaimWithTitle(module, "", source, ch)
}

// ClaimWithTitle uses the module title for the default dashboard conflict.
func (c *Channels) ClaimWithTitle(module, title, source string, ch moduleapi.Channel) error {
	c.mustOpen("channel of " + module)
	if ch == nil {
		return errorf(module, "a nil channel for %q", source)
	}
	if err := c.CheckClaim(module, source); err != nil {
		return err
	}
	if c.claimed == nil {
		c.claimed = map[string]string{}
	}
	c.claimed[source] = module
	c.bySource[source] = namedChannel{Module: module, Title: title, Channel: ch}
	return nil
}

// Withdraw disables dispatch for any channel claimed by module while preserving source ownership.
func (c *Channels) Withdraw(module string) {
	if c == nil {
		return
	}
	for src, ch := range c.bySource {
		if ch.Module == module {
			delete(c.bySource, src)
		}
	}
}

// Sources are every chat source a module claimed, failed or withdrawn ones included, sorted; nil-safe.
func (c *Channels) Sources() []string {
	if c == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(c.claimed))
}

// OwnerOf returns the running module that claimed source, "" for none.
func (c *Channels) OwnerOf(source string) string {
	ch, ok := c.live(source)
	if !ok {
		return ""
	}
	return ch.Module
}

// ClaimedOwner returns the module that claimed source even if it was later withdrawn or failed.
func (c *Channels) ClaimedOwner(source string) string {
	if c == nil {
		return ""
	}
	if owner := c.claimed[source]; owner != "" {
		return owner
	}
	if ch, ok := c.bySource[source]; ok {
		return ch.Module
	}
	return ""
}

// live is source's channel while its module runs; nil-safe.
func (c *Channels) live(source string) (namedChannel, bool) {
	if c == nil {
		return namedChannel{}, false
	}
	ch, ok := c.bySource[source]
	if !ok || c.Off(ch.Module) != "" {
		return namedChannel{}, false
	}
	return ch, true
}

const (
	channelPostTimeout    = 15 * time.Second
	channelAcceptsTimeout = 2 * time.Second
	channelLinkTimeout    = time.Second
	channelLinkCooldown   = 30 * time.Second
)

// Reply posts an agent's reply through chat's channel; moduleapi.ErrNoChannel without one.
func (c *Channels) Reply(ctx context.Context, chat moduleapi.ChannelChat, text string) error {
	ch, ok := c.live(chat.Source)
	if !ok {
		return moduleapi.ErrNoChannel
	}
	return c.call(ctx, ch, channelPostTimeout, func(cctx context.Context) error { return ch.Channel.Reply(cctx, chat, text) })
}

// Notify posts Poseidon's own ping through chat's channel; moduleapi.ErrNoChannel without one.
func (c *Channels) Notify(ctx context.Context, chat moduleapi.ChannelChat, text string) error {
	ch, ok := c.live(chat.Source)
	if !ok {
		return moduleapi.ErrNoChannel
	}
	return c.call(ctx, ch, channelPostTimeout, func(cctx context.Context) error { return ch.Channel.Notify(cctx, chat, text) })
}

// Link opens chat where its channel keeps it; "" without a channel or on panic/timeout.
func (c *Channels) Link(chat moduleapi.ChannelChat) string {
	ch, ok := c.live(chat.Source)
	if !ok {
		return ""
	}
	now := time.Now()
	c.linkMu.Lock()
	until := c.linkTripped[chat.Source]
	c.linkMu.Unlock()
	if now.Before(until) {
		return ""
	}
	done := make(chan string, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("channels: a link panicked", "module", ch.Module, "source", chat.Source, "panic", r)
				done <- ""
			}
		}()
		done <- ch.Channel.Link(chat)
	}()
	timer := time.NewTimer(channelLinkTimeout)
	defer timer.Stop()
	select {
	case link := <-done:
		return link
	case <-timer.C:
		c.linkMu.Lock()
		if c.linkTripped == nil {
			c.linkTripped = map[string]time.Time{}
		}
		c.linkTripped[chat.Source] = time.Now().Add(channelLinkCooldown)
		c.linkMu.Unlock()
		slog.Warn("channels: link timed out; cooling down source", "module", ch.Module, "source", chat.Source)
		return ""
	}
}

// AcceptsDashboard answers, index-aligned, whether each chat of a channel takes dashboard turns:
// one call per channel. A chat no running channel carries (a dashboard chat too), or whose channel
// failed, answers false; the failures come back joined.
func (c *Channels) AcceptsDashboard(ctx context.Context, chats []moduleapi.ChannelChat) ([]bool, error) {
	out := make([]bool, len(chats))
	var errs []error
	bySource := map[string][]int{}
	for i, chat := range chats {
		if _, ok := c.live(chat.Source); ok {
			bySource[chat.Source] = append(bySource[chat.Source], i)
		}
	}
	for source, idx := range bySource {
		ch, ok := c.live(source)
		if !ok {
			continue
		}
		batch := make([]moduleapi.ChannelChat, len(idx))
		for j, i := range idx {
			batch[j] = chats[i]
		}
		var got []bool
		err := c.call(ctx, ch, channelAcceptsTimeout, func(cctx context.Context) (err error) {
			got, err = ch.Channel.AcceptsDashboard(cctx, batch)
			if err == nil && len(got) != len(batch) {
				err = fmt.Errorf("channel %s answered %d of %d chats", source, len(got), len(batch))
			}
			return err
		})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for j, i := range idx {
			out[i] = got[j]
		}
	}
	return out, errors.Join(errs...)
}

// Detached reports whether chat keeps its replies and notices in the dashboard. A failed lookup
// answers false, so they go to the channel.
func (c *Channels) Detached(ctx context.Context, chat moduleapi.ChannelChat) bool {
	ok, err := c.AcceptsDashboard(ctx, []moduleapi.ChannelChat{chat})
	if err != nil {
		slog.WarnContext(ctx, "channels: detached lookup failed; posting to the channel", "chat", chat.ID, "error", err)
	}
	return ok[0]
}

// call runs one channel call under a bounded timeout, turning panics and timeouts into errors
// without blocking the caller indefinitely.
func (c *Channels) call(ctx context.Context, ch namedChannel, timeout time.Duration, fn func(context.Context) error) error {
	start := time.Now()
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.ErrorContext(ctx, "channels: a channel panicked", "module", ch.Module, "panic", r)
				done <- fmt.Errorf("channel of %s panicked: %v", ch.Module, r)
			}
		}()
		done <- fn(cctx)
	}()
	var err error
	outcome := obs.HookOK
	select {
	case err = <-done:
		if err != nil && !errors.Is(err, moduleapi.ErrNoChannel) {
			if cctx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
				outcome = obs.HookTimeout
			} else {
				outcome = obs.HookError
			}
		}
	case <-cctx.Done():
		err = cctx.Err()
		if cctx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
			outcome = obs.HookTimeout
		} else {
			outcome = obs.HookError
		}
	}
	c.metrics.RecordModuleHook(ctx, ch.Module, "channel", outcome, time.Since(start))
	return err
}

// DashboardConflict lets the channel explain how to resume sending dashboard turns.
func (c *Channels) DashboardConflict(source string) (string, string) {
	if ch, ok := c.live(source); ok {
		if provider, ok := ch.Channel.(interface{ DashboardConflict() (string, string) }); ok {
			return provider.DashboardConflict()
		}
		if ch.Title != "" {
			return source + "_attached", "this chat replies in " + ch.Title + "; detach it to send from the dashboard"
		}
	}
	return source + "_attached", "this chat replies in another channel; detach it to send from the dashboard"
}
