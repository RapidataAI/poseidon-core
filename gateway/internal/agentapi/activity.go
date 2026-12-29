package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// ActivityStore records a chat's turn state (busy, waiting on its person, idle) and its subagent count on the
// Vessel, from the harness's events; the operator clears a stale busy when the pod stops running.
type ActivityStore struct {
	Router *vessel.Router
	// Chats marks the chat unread at a turn's end; nil skips it.
	Chats chatTurnRecorder
	// TurnEnds hands the same turn end to the modules that listen for one; nil tells none.
	TurnEnds turnEndHooks
	// Agents hands each idle report to the module running the vessel's harness; nil tells none.
	Agents *agents.Registry
	// Notes posts the "continues at" note of a scheduled limit resume; nil posts none.
	Notes interface {
		Note(ctx context.Context, to moduleapi.ChatRef, text string, action moduleapi.ChatAction)
	}
}

// chatTurnRecorder is the slice of *chatstore.Store the turn-end stamp needs. An
// interface so the package stays testable; *chatstore.Store satisfies it.
type chatTurnRecorder interface {
	MarkAgentTurn(ctx context.Context, source, externalKey string) error
	ChatBySourceKey(ctx context.Context, source, externalKey string) (chatstore.ChatRecord, bool, error)
}

// ActivityRequest is one turn-state report.
type ActivityRequest struct {
	// State is busy, idle or waiting, or subagent-start or subagent-stop, which move a counter instead.
	State      string `json:"state"`
	SessionKey string `json:"sessionKey,omitempty"`
	// Reason (completed, error, interrupted), Detail and ErrorKind describe how an idle report's turn ended;
	// ErrorKind on a subagent-stop is the error that subagent died on.
	Reason    string `json:"reason,omitempty"`
	Detail    string `json:"detail,omitempty"`
	ErrorKind string `json:"errorKind,omitempty"`
	// BackgroundTasks is the work an ending turn left running; nil leaves the count as it was.
	BackgroundTasks *int32          `json:"backgroundTasks,omitempty"`
	RateLimits      json.RawMessage `json:"rateLimits,omitempty"`
}

// maxTurnDetail bounds the evidence string persisted on the Vessel. The hook
// already trims, so this is the server-side backstop that keeps a runaway
// report out of etcd.
const maxTurnDetail = 500

// record applies one turn-state report to the chat running in pane req.SessionKey. A busy or waiting report
// keeps the vessel warm past its idle timeout; a pane no chat runs in changes nothing.
func (h *ActivityStore) record(ctx context.Context, v *poseidonv1alpha1.Vessel, req ActivityRequest) error {
	// A subagent report adjusts a counter, not the turn state, record or unread flag.
	if delta, ok := subagentDelta(req.State); ok {
		return h.adjustSubagents(ctx, v, strings.TrimSpace(req.SessionKey), delta, req)
	}
	var state poseidonv1alpha1.VesselActivity
	switch req.State {
	case "busy":
		state = poseidonv1alpha1.VesselActivityBusy
	case "idle":
		state = poseidonv1alpha1.VesselActivityIdle
	case "waiting":
		state = poseidonv1alpha1.VesselActivityWaiting
	default:
		return fmt.Errorf("unknown activity state %q", req.State)
	}

	key := strings.TrimSpace(req.SessionKey)
	// The state the chat was in before the report, read for the turn-end stamp below: it must
	// fire on the transition, not on every idle report, or a repeated Stop would re-flag a chat
	// the reader has already caught up on.
	var prev poseidonv1alpha1.VesselActivity
	// asking is an open dashboard question in the pane: the idle right after its wait was told already.
	var asking bool
	recorded, err := h.patchChat(ctx, v, key, func(cur *poseidonv1alpha1.Vessel, chat string) {
		c, _ := cur.Chat(chat)
		prev = c.Activity
		asking = slices.ContainsFunc(cur.Status.PendingQuestions, func(q poseidonv1alpha1.VesselPendingQuestion) bool {
			return q.SessionKey == key && !q.Dialog
		})
		now := metav1.Now()
		cur.SetActivity(chat, state, now)
		if state != poseidonv1alpha1.VesselActivityWaiting {
			dropDialogQuestions(&cur.Status, key)
			cur.SetLimit(chat, turnLimit(state, req))
		}
		// A turn in flight, working or blocked on the user, keeps the vessel warm past the idle
		// timeout: reaping it while it waits would throw away the question it is asking.
		if state == poseidonv1alpha1.VesselActivityBusy || state == poseidonv1alpha1.VesselActivityWaiting {
			cur.Status.LastActivityTime = &now
		}
		// Only an idle report ends a turn: a waiting agent is mid-turn, blocked.
		if state == poseidonv1alpha1.VesselActivityIdle {
			recordTurnEnd(cur, chat, req, now, prev != state)
			if prev != state {
				cur.UpdateChat(chat, func(c *poseidonv1alpha1.VesselChat) bool {
					c.LimitResumeAt = nil
					return true
				})
			}
		}
		// A turn that ends by handing off to background work is not idle: without
		// this the pod reads evictable and its idle timer starts against a live run.
		if state == poseidonv1alpha1.VesselActivityIdle && req.BackgroundTasks != nil {
			cur.SetBackgroundTasks(chat, *req.BackgroundTasks, now)
			if *req.BackgroundTasks > 0 {
				cur.Status.LastActivityTime = &now
			}
		}
	})
	if errors.Is(err, errNoChatInPane) {
		slog.WarnContext(ctx, "activity: no chat runs in this pane", "vessel", v.Name, "pane", key)
		return nil
	}
	if err != nil {
		return fmt.Errorf("record activity %s: %w", req.State, err)
	}

	// A Stop that hands off to a Workflow or background shell has not finished the
	// work; the task-notification turn that follows ends it with a count of zero.
	handedOff := state == poseidonv1alpha1.VesselActivityIdle && req.BackgroundTasks != nil && *req.BackgroundTasks > 0
	ended := state != prev && !handedOff
	if ended && (state == poseidonv1alpha1.VesselActivityIdle || state == poseidonv1alpha1.VesselActivityWaiting) {
		h.markChatUnread(ctx, v, key)
		if !asking || prev != poseidonv1alpha1.VesselActivityWaiting {
			h.endTurn(ctx, v, key, state == poseidonv1alpha1.VesselActivityWaiting)
		}
	}
	if state == poseidonv1alpha1.VesselActivityIdle {
		limit := h.Agents.Report(ctx, string(v.Spec.Harness), moduleapi.AgentReport{
			Chat: moduleapi.ChatRef{Vessel: v.Name, SessionKey: key}, Ended: ended,
			Reason: strings.TrimSpace(req.Reason), ErrorKind: strings.TrimSpace(req.ErrorKind), RateLimits: req.RateLimits,
		})
		if ended && limit != nil && turnLimit(state, req) != "" {
			h.scheduleLimitResume(ctx, recorded, key, *limit, time.Now())
		}
	}

	slog.DebugContext(ctx, "activity: recorded", "vessel", v.Name, "state", state)
	return nil
}

// dropDialogQuestions removes the session's relayed-dialog cards: a session reporting busy or
// idle has left the dialog, so a late click would send keys into a pane that is no longer there.
func dropDialogQuestions(status *poseidonv1alpha1.VesselStatus, key string) {
	kept := status.PendingQuestions[:0]
	for _, pq := range status.PendingQuestions {
		if !pq.Dialog || strings.TrimSpace(pq.SessionKey) != key {
			kept = append(kept, pq)
		}
	}
	if len(kept) == 0 {
		kept = nil
	}
	status.PendingQuestions = kept
}

// subagentDelta maps a subagent wire state to the counter delta it applies,
// reporting whether the state was one of them at all.
func subagentDelta(state string) (int32, bool) {
	switch strings.TrimSpace(state) {
	case "subagent-start":
		return 1, true
	case "subagent-stop":
		return -1, true
	default:
		return 0, false
	}
}

// adjustSubagents records that a subagent (Agent tool or Workflow) started or finished. The count is
// what keeps a vessel evictable-and-sleepable only once its delegated work is
// actually done: a parent that fires off subagents and ends its own turn reads
// idle, and without this the pod looks abandoned while the fleet is still running.
//
// It also refreshes LastActivityTime, exactly as a busy report does — the
// subagents are the turn now, so the idle timer must not run against them.
//
// The first one to die on a usage limit while its chat is idle puts the chat on that limit, as the chat's own
// turn would: nothing else is left to hit it. A busy chat hits the limit itself.
func (h *ActivityStore) adjustSubagents(ctx context.Context, v *poseidonv1alpha1.Vessel, key string, delta int32,
	req ActivityRequest) error {
	var limited bool
	recorded, err := h.patchChat(ctx, v, key, func(cur *poseidonv1alpha1.Vessel, chat string) {
		now := metav1.Now()
		cur.AdjustSubagents(chat, delta, now)
		cur.Status.LastActivityTime = &now
		c, _ := cur.Chat(chat)
		limited = delta < 0 && limitErrorKinds[req.ErrorKind] && c.Activity == poseidonv1alpha1.VesselActivityIdle && c.Limit == ""
		if limited {
			cur.SetLimit(chat, req.ErrorKind)
		}
	})
	if errors.Is(err, errNoChatInPane) {
		slog.WarnContext(ctx, "activity: no chat runs in this pane", "vessel", v.Name, "pane", key)
		return nil
	}
	if err != nil {
		return fmt.Errorf("adjust subagents: %w", err)
	}
	if limited {
		if limit := h.Agents.Report(ctx, string(v.Spec.Harness), moduleapi.AgentReport{
			Chat: moduleapi.ChatRef{Vessel: v.Name, SessionKey: key}, Ended: true,
			Reason: string(poseidonv1alpha1.VesselTurnError), ErrorKind: req.ErrorKind, RateLimits: req.RateLimits,
		}); limit != nil {
			h.scheduleLimitResume(ctx, recorded, key, *limit, time.Now())
		}
	}
	slog.DebugContext(ctx, "activity: subagents adjusted", "vessel", v.Name, "delta", delta, "session", key)
	return nil
}

// patchChat applies fn to the chat running in pane, under an optimistic lock: a report racing the
// chat's end re-reads the vessel and finds the chat gone rather than writing a stray entry back.
func (h *ActivityStore) patchChat(ctx context.Context, v *poseidonv1alpha1.Vessel, pane string,
	fn func(cur *poseidonv1alpha1.Vessel, chat string)) (*poseidonv1alpha1.Vessel, error) {
	first := true
	var out *poseidonv1alpha1.Vessel
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cur := v.DeepCopy()
		if !first {
			if err := h.Router.K8s.Get(ctx, client.ObjectKeyFromObject(v), cur); err != nil {
				return err
			}
		}
		first = false
		chat, ok := cur.ChatOfSession(pane)
		if !ok {
			return errNoChatInPane
		}
		base := cur.DeepCopy()
		fn(cur, chat)
		if err := h.Router.K8s.Status().Patch(ctx, cur, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
			return err
		}
		out = cur
		return nil
	})
	return out, err
}

// recordTurnEnd stamps the turn's end; a turn ending without a known reason (a harness that sends
// none) records it as unknown, and a repeated idle without one keeps the record, since SeedTurnPending reads it.
func recordTurnEnd(v *poseidonv1alpha1.Vessel, chat string, req ActivityRequest, now metav1.Time, ended bool) {
	reason, ok := turnReason(req.Reason)
	if !ok {
		if strings.TrimSpace(req.Reason) != "" {
			slog.Info("activity: ignoring unknown turn reason", "vessel", v.Name, "reason", req.Reason)
		}
		if !ended {
			return
		}
	}
	detail, _ := clampText(strings.TrimSpace(req.Detail), maxTurnDetail)
	v.SetTurnEnd(chat, reason, detail, now)
}

// turnReason maps the wire value to its enum, reporting whether it is one we know.
func turnReason(raw string) (poseidonv1alpha1.VesselTurnReason, bool) {
	switch strings.TrimSpace(raw) {
	case "completed":
		return poseidonv1alpha1.VesselTurnCompleted, true
	case "error":
		return poseidonv1alpha1.VesselTurnError, true
	case "interrupted":
		return poseidonv1alpha1.VesselTurnInterrupted, true
	default:
		return "", false
	}
}

// markChatUnread stamps the reporting session's chat as "the agent just finished
// responding", which is what makes it stand out in the reader's sidebar until
// they open it. Called on the turn-end transition only — idle (Stop) or waiting
// (blocked on the human, which a denied AskUserQuestion also lands on via its
// own Stop). The destination is resolved from the *authenticated* vessel exactly
// the way ChatStreamHandler routes a reply, so a vessel can only ever flag a chat
// it already owns. Best-effort: a vessel with no chat row (CLI / GitHub spawned)
// or a store error just leaves the chat as it was.
func (h *ActivityStore) markChatUnread(ctx context.Context, v *poseidonv1alpha1.Vessel, sessionKey string) {
	if h.Chats == nil {
		return
	}
	source, externalKey, ok := chatSourceKey(v, sessionKey)
	if !ok {
		return
	}
	if err := h.Chats.MarkAgentTurn(ctx, source, externalKey); err != nil {
		slog.WarnContext(ctx, "activity: mark chat unread failed", "vessel", v.Name, "source", source, "error", err)
	}
}
