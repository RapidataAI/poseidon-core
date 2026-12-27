/*
Copyright 2026 Rapidata AG.
SPDX-License-Identifier: MIT
*/

package v1alpha1

import (
	"sort"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// VesselChat is one chat's live state on its vessel.
type VesselChat struct {
	// session names this chat's pane: minted once, never parsed. "" is the base pane, the owning chat's.
	// +optional
	Session string `json:"session"`

	// +kubebuilder:validation:Enum=busy;idle;waiting
	// +optional
	Activity VesselActivity `json:"activity,omitempty"`
	// activitySince is when the current activity began; lastActive is the liveness heartbeat.
	// +optional
	ActivitySince *metav1.Time `json:"activitySince,omitempty"`
	// +optional
	LastActive *metav1.Time `json:"lastActive,omitempty"`
	// subagents is in-flight subagent count; nonzero counts as live even when activity is idle.
	// +optional
	Subagents int32 `json:"subagents,omitempty"`
	// backgroundTasks is in-flight background work left by the last Stop.
	// +optional
	BackgroundTasks int32 `json:"backgroundTasks,omitempty"`
	// waitingReason is the question shown while waiting; cleared on busy or idle.
	// +optional
	WaitingReason string `json:"waitingReason,omitempty"`
	// waitingKind classifies WaitingReason (WaitKindPlan, WaitKindDeliveryFailed, WaitKindDialog, or "").
	// +optional
	WaitingKind string `json:"waitingKind,omitempty"`
	// undelivered is the prompt the operator gave up delivering, whole, for the chat to resend;
	// cleared by a resend or the chat's next turn.
	// +optional
	Undelivered *QueuedPrompt `json:"undelivered,omitempty"`
	// limit is the usage-limit error kind (rate_limit, billing_error) of the last turn; cleared next turn.
	// +optional
	Limit string `json:"limit,omitempty"`
	// limitResumeAt is when Poseidon continues the chat after its usage limit; limitResumedAt is when it last did.
	// +optional
	LimitResumeAt *metav1.Time `json:"limitResumeAt,omitempty"`
	// +optional
	LimitResumedAt *metav1.Time `json:"limitResumedAt,omitempty"`
	// +kubebuilder:validation:Enum=completed;error;interrupted
	// +optional
	LastTurnReason VesselTurnReason `json:"lastTurnReason,omitempty"`
	// +optional
	LastTurnDetail string `json:"lastTurnDetail,omitempty"`
	// +optional
	LastTurnEndedAt *metav1.Time `json:"lastTurnEndedAt,omitempty"`

	// model and effort: nil follows the spec; "" is an explicit reset to it.
	// +optional
	Model *string `json:"model,omitempty"`
	// +optional
	Effort *VesselEffort `json:"effort,omitempty"`

	// fork is Cut(source pane, anchor): the operator seeds this chat's transcript from it.
	// +optional
	Fork string `json:"fork,omitempty"`
	// rewind is Cut(nonce, anchor): the next delivery restarts the agent from anchor.
	// +optional
	Rewind string `json:"rewind,omitempty"`
	// end asks the operator to kill this chat's pane and then delete the entry.
	// +optional
	End bool `json:"end,omitempty"`
}

// Cut joins a fork's source pane, or a rewind's nonce, with the transcript record it starts from
// ("" = the whole conversation). Panes never contain '@'.
func Cut(head, anchor string) string { return head + "@" + anchor }

// ForkSource is the pane this chat was forked from and the record it was cut at.
func (c VesselChat) ForkSource() (pane, anchor string, ok bool) {
	return strings.Cut(c.Fork, "@")
}

// RewindTo is the pending rewind's nonce and the record to resume from.
func (c VesselChat) RewindTo() (nonce, anchor string, ok bool) {
	return strings.Cut(c.Rewind, "@")
}

func (c VesselChat) live() bool {
	return !c.End && (c.Activity == VesselActivityBusy || c.Subagents > 0 || c.BackgroundTasks > 0)
}

func (c VesselChat) waiting() bool {
	return !c.End && c.Activity == VesselActivityWaiting
}

// Chat is the live state of chat id. The vessel's own chat always answers, on the base pane,
// before anything has been recorded for it; a chat being ended no longer does.
func (v *Vessel) Chat(id string) (VesselChat, bool) {
	if c, ok := v.Status.Chats[id]; ok {
		return c, !c.End
	}
	if id != "" && id == v.Spec.Chat {
		return VesselChat{}, true
	}
	return VesselChat{}, false
}

// ChatOfSession is the chat that runs in pane.
func (v *Vessel) ChatOfSession(pane string) (string, bool) {
	if pane == "" {
		return v.Spec.Chat, v.Spec.Chat != ""
	}
	for _, id := range v.chatIDs() {
		if c := v.Status.Chats[id]; c.Session == pane && !c.End {
			return id, true
		}
	}
	return "", false
}

// OpenChat records chat id as running in pane; an existing entry is kept as it is.
func (v *Vessel) OpenChat(id, pane string) {
	if _, ok := v.Status.Chats[id]; ok {
		return
	}
	if v.Status.Chats == nil {
		v.Status.Chats = map[string]VesselChat{}
	}
	v.Status.Chats[id] = VesselChat{Session: pane}
}

// UpdateChat runs fn on chat id's state and stores it when fn reports a change. Only the vessel's
// own chat comes into being here; any other chat must have been opened.
func (v *Vessel) UpdateChat(id string, fn func(*VesselChat) bool) bool {
	c, ok := v.Chat(id)
	if !ok || !fn(&c) {
		return false
	}
	if v.Status.Chats == nil {
		v.Status.Chats = map[string]VesselChat{}
	}
	v.Status.Chats[id] = c
	return true
}

// chatIDs are the recorded chats, sorted.
func (v *Vessel) chatIDs() []string {
	ids := make([]string, 0, len(v.Status.Chats))
	for id := range v.Status.Chats {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// SetActivity records one chat's turn state.
func (v *Vessel) SetActivity(id string, state VesselActivity, now metav1.Time) {
	v.UpdateChat(id, func(c *VesselChat) bool {
		c.LastActive = &now
		if c.Activity != state {
			c.Activity = state
			c.ActivitySince = &now
			if state != VesselActivityWaiting {
				c.WaitingReason = ""
				c.WaitingKind = ""
			}
			if state == VesselActivityBusy {
				c.Undelivered = nil
			}
		}
		return true
	})
}

// TouchBusy refreshes a live chat's heartbeat without moving ActivitySince.
func (v *Vessel) TouchBusy(id string, now metav1.Time) bool {
	return v.UpdateChat(id, func(c *VesselChat) bool {
		if !c.live() {
			return false
		}
		c.LastActive = &now
		return true
	})
}

// AdjustSubagents applies a signed delta to one chat's subagent count (clamped at 0) and refreshes LastActive.
func (v *Vessel) AdjustSubagents(id string, delta int32, now metav1.Time) {
	v.UpdateChat(id, func(c *VesselChat) bool {
		c.Subagents = clampCount(c.Subagents + delta)
		c.LastActive = &now
		return true
	})
}

// SetBackgroundTasks records one chat's background work count, refreshing LastActive when nonzero.
func (v *Vessel) SetBackgroundTasks(id string, n int32, now metav1.Time) {
	n = clampCount(n)
	v.UpdateChat(id, func(c *VesselChat) bool {
		c.BackgroundTasks = n
		if n > 0 {
			c.LastActive = &now
		}
		return true
	})
}

func clampCount(n int32) int32 {
	if n < 0 {
		return 0
	}
	return n
}

// SetWaitingReason records the question a chat is blocked on (blank reason is ignored).
func (v *Vessel) SetWaitingReason(id, reason, kind string) {
	if reason == "" {
		return
	}
	v.UpdateChat(id, func(c *VesselChat) bool {
		c.WaitingReason = reason
		c.WaitingKind = kind
		return true
	})
}

// SetDeliveryFailed puts a chat into "needs you" because prompt could not be delivered.
func (v *Vessel) SetDeliveryFailed(id, reason string, prompt QueuedPrompt, now metav1.Time) {
	prompt.Attempts, prompt.State = 0, ""
	v.UpdateChat(id, func(c *VesselChat) bool {
		c.Undelivered = &prompt
		c.LastActive = &now
		if c.Activity != VesselActivityWaiting {
			c.Activity = VesselActivityWaiting
			c.ActivitySince = &now
		}
		c.WaitingReason = reason
		c.WaitingKind = WaitKindDeliveryFailed
		return true
	})
	v.Status.LastActivityTime = &now
}

// SetTurnEnd records how a chat's turn ended; detail is kept only for an error turn.
func (v *Vessel) SetTurnEnd(id string, reason VesselTurnReason, detail string, now metav1.Time) {
	v.UpdateChat(id, func(c *VesselChat) bool {
		c.LastTurnReason = reason
		c.LastTurnEndedAt = &now
		c.LastTurnDetail = ""
		if reason == VesselTurnError {
			c.LastTurnDetail = detail
		}
		return true
	})
}

// SetLimit records the usage limit a chat's turn ended on ("" clears it); a changed or cleared limit drops a
// scheduled resume.
func (v *Vessel) SetLimit(id, limit string) {
	v.UpdateChat(id, func(c *VesselChat) bool {
		if c.Limit == limit && (limit != "" || c.LimitResumeAt == nil) {
			return false
		}
		c.Limit = limit
		c.LimitResumeAt = nil
		return true
	})
}

// ClearLimitResumes drops every chat's scheduled limit resume, reporting whether one was set.
func (s *VesselStatus) ClearLimitResumes() bool {
	changed := false
	for id, c := range s.Chats {
		if c.LimitResumeAt != nil {
			c.LimitResumeAt = nil
			s.Chats[id] = c
			changed = true
		}
	}
	return changed
}

// SetModel records a chat's model override; "" is an explicit return to the spec's.
func (v *Vessel) SetModel(id, model string) {
	v.UpdateChat(id, func(c *VesselChat) bool {
		c.Model = &model
		return true
	})
}

// SetEffort records a chat's reasoning-effort override.
func (v *Vessel) SetEffort(id string, effort VesselEffort) {
	v.UpdateChat(id, func(c *VesselChat) bool {
		c.Effort = &effort
		return true
	})
}

// ChatModel is the chat's override when set (even ""), else Spec.Model.
func (v *Vessel) ChatModel(id string) string {
	if c, _ := v.Chat(id); c.Model != nil {
		return *c.Model
	}
	return v.Spec.Model
}

// ChatEffort is the chat's override when set, else Spec.Effort.
func (v *Vessel) ChatEffort(id string) VesselEffort {
	if c, _ := v.Chat(id); c.Effort != nil {
		return *c.Effort
	}
	return v.Spec.Effort
}

// SeedTurnPending reports whether the vessel has an opening prompt and its chat has not ended a turn yet.
func (v *Vessel) SeedTurnPending() bool {
	c, _ := v.Chat(v.Spec.Chat)
	return v.Spec.Prompt != "" && c.LastTurnEndedAt == nil
}

// InterruptedChats are the chats whose work a lost pod cut off, counting an opening prompt
// that never finished a turn as the vessel's own chat's.
func (v *Vessel) InterruptedChats() []string {
	var out []string
	own := false
	for _, id := range v.chatIDs() {
		if v.Status.Chats[id].live() || (id == v.Spec.Chat && v.SeedTurnPending()) {
			out = append(out, id)
			own = own || id == v.Spec.Chat
		}
	}
	if !own && v.Spec.Chat != "" && v.SeedTurnPending() {
		if _, recorded := v.Status.Chats[v.Spec.Chat]; !recorded {
			out = append(out, v.Spec.Chat)
		}
	}
	return out
}

// ChatTurnInFlight reports whether one chat still has work: a queued prompt, a live turn, or a wait.
func (v *Vessel) ChatTurnInFlight(id string) bool {
	c, ok := v.Chat(id)
	if !ok {
		return false
	}
	for _, p := range v.Status.PendingPrompts {
		if p.SessionKey == c.Session {
			return true
		}
	}
	return c.live() || c.waiting()
}

// ChatLive reports whether one chat has work in flight.
func (v *Vessel) ChatLive(id string) bool {
	c, _ := v.Chat(id)
	return c.live()
}

// AnyBusy reports whether any chat has live work (busy turn, subagents, or background tasks).
func (s *VesselStatus) AnyBusy() bool {
	for _, c := range s.Chats {
		if c.live() {
			return true
		}
	}
	return false
}

// AnyWaiting reports whether any chat waits on the user: the first by id, and its reason.
func (v *Vessel) AnyWaiting() (id, reason string, ok bool) {
	for _, k := range v.chatIDs() {
		if c := v.Status.Chats[k]; c.waiting() {
			return k, c.WaitingReason, true
		}
	}
	return "", "", false
}

// LastBusyHeartbeat returns the freshest heartbeat among live chats, or nil when none is live.
func (s *VesselStatus) LastBusyHeartbeat() *metav1.Time {
	var latest *metav1.Time
	for _, c := range s.Chats {
		if c.live() && c.LastActive != nil && (latest == nil || c.LastActive.After(latest.Time)) {
			latest = c.LastActive
		}
	}
	return latest
}

// SweepStaleBusy resets busy chats whose LastActive heartbeat (not ActivitySince) exceeds timeout;
// waiting chats are never swept because a human can take hours to reply.
func (s *VesselStatus) SweepStaleBusy(timeout time.Duration, now metav1.Time) bool {
	changed := false
	for id, c := range s.Chats {
		if c.live() && c.sweep(timeout, now) {
			s.Chats[id] = c
			changed = true
		}
	}
	return changed
}

// BackgroundTaskHold is how long background work a turn handed off to holds the
// vessel without a heartbeat: a background shell makes no tool calls to send one.
const BackgroundTaskHold = 4 * time.Hour

// BackgroundHeld reports whether any chat still has background work inside BackgroundTaskHold.
func (s *VesselStatus) BackgroundHeld(now metav1.Time) bool {
	for _, c := range s.Chats {
		if !c.End && c.BackgroundTasks > 0 && !staleSince(c.LastActive, c.ActivitySince, BackgroundTaskHold, now) {
			return true
		}
	}
	return false
}

// sweep ages a busy turn and its subagents out after timeout and background work after BackgroundTaskHold.
func (c *VesselChat) sweep(timeout time.Duration, now metav1.Time) bool {
	changed := false
	if (c.Activity == VesselActivityBusy || c.Subagents > 0) && staleSince(c.LastActive, c.ActivitySince, timeout, now) {
		if c.Activity == VesselActivityBusy {
			c.Activity = VesselActivityIdle
			c.ActivitySince = &now
		}
		c.Subagents = 0
		changed = true
	}
	if c.BackgroundTasks > 0 && staleSince(c.LastActive, c.ActivitySince, BackgroundTaskHold, now) {
		c.BackgroundTasks = 0
		changed = true
	}
	if changed && c.BackgroundTasks == 0 {
		c.LastActive = &now
	}
	return changed
}

// staleSince reports whether the freshest of a chat's two stamps is older than timeout.
func staleSince(lastActive, activitySince *metav1.Time, timeout time.Duration, now metav1.Time) bool {
	var since time.Time
	if lastActive != nil {
		since = lastActive.Time
	} else if activitySince != nil {
		since = activitySince.Time
	}
	return now.Sub(since) > timeout
}

// ClearBusyActivity flips every chat's in-flight turn state to idle, stamping now.
func (s *VesselStatus) ClearBusyActivity(now metav1.Time) {
	for id, c := range s.Chats {
		if c.Activity == VesselActivityBusy || c.Activity == VesselActivityWaiting {
			c.Activity = VesselActivityIdle
			c.ActivitySince = &now
			c.WaitingReason = ""
			c.WaitingKind = ""
		}
		c.Subagents = 0
		c.BackgroundTasks = 0
		s.Chats[id] = c
	}
}
