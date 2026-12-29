package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/tooluse"
	"github.com/RapidataAI/poseidon-core/pkg/harness"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/secretscrub"
)

const maxEventBody = 4 << 20

// errReplyRefused marks a reply its channel refused after the turn's state was recorded: resending repeats only
// writes that are safe to repeat.
var errReplyRefused = errors.New("the channel refused the reply")

// replyBudget leaves the rest of poseidon-event's 12 s for the turn state recorded after the reply.
const replyBudget = 6 * time.Second

// EventsHandler serves POST /agent/events: a harness's canonical event (pkg/harness.EventPost), recorded in the
// chat's turn state, its live status line, its transcript, its tool log and its waiting notice. An event name it
// does not know is answered 202 and dropped.
type EventsHandler struct {
	Activity *ActivityStore
	Status   *StatusLine
	Stream   *ChatStreamHandler
	Tool     *ToolLog
	Notify   *WaitNotice
}

// HandleEvent implements POST /agent/events. Every write the event makes runs; the first failure is the answer.
func (h *EventsHandler) HandleEvent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	v := VesselFromContext(r.Context())
	if v == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	// data stays raw until the event is known: a newer platform's event may carry a payload this gateway can't decode.
	var env struct {
		harness.EventPost
		Data json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxEventBody)).Decode(&env); err != nil {
		http.Error(w, "bad json body: "+err.Error(), http.StatusBadRequest)
		return
	}
	p := env.EventPost
	switch {
	case p.Event == "":
		http.Error(w, "no event", http.StatusBadRequest)
		return
	case !p.Event.Known():
		// A pod on a newer platform may send an event this gateway predates: accepted and dropped, never retried.
		noteUnknownEvent(r.Context(), p.Event, v.Name)
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if len(env.Data) > 0 {
		if err := json.Unmarshal(env.Data, &p.Data); err != nil {
			http.Error(w, "bad event data: "+err.Error(), http.StatusBadRequest)
			return
		}
	}
	p.SessionKey = strings.TrimSpace(p.SessionKey)
	// A chat the informer has not seen yet is read live, so its first event is not dropped.
	v, err := resolveVesselForSession(r.Context(), v, p.SessionKey)
	if err != nil {
		writeSessionResolveError(w, err)
		return
	}
	// The turn state lands even when the pod gives up waiting: it is what lets the vessel sleep.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	if err := h.record(ctx, v, p); err != nil {
		slog.WarnContext(r.Context(), "agent event not recorded", "event", p.Event, "vessel", v.Name, "error", err)
		// A 503 tells poseidon-event it may send the event again.
		code := http.StatusInternalServerError
		if errors.Is(err, errReplyRefused) {
			code = http.StatusServiceUnavailable
		}
		http.Error(w, err.Error(), code)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *EventsHandler) record(ctx context.Context, v *poseidonv1alpha1.Vessel, p harness.EventPost) error {
	d, key := p.Data, p.SessionKey
	activity := func(req ActivityRequest) error {
		req.SessionKey = key
		return h.Activity.record(ctx, v, req)
	}
	status := func(phase, label string) { h.Status.publish(ctx, v, key, phase, label) }
	switch p.Event {
	case harness.TurnStarted:
		err := activity(ActivityRequest{State: "busy"})
		status("thinking", "Thinking…")
		if typedByAPerson(string(v.Spec.Harness), d.Prompt) {
			h.Stream.recordUserTurn(ctx, v, key, cutText(d.Prompt), "")
		}
		return err
	case harness.ToolStarted:
		if d.Name == harness.QuestionTool || agents.ToolKind(string(v.Spec.Harness), d.Name) == moduleapi.ToolSkip {
			status("waiting", "Waiting for you")
		} else {
			status("tool", toolLabel(string(v.Spec.Harness), d.Name, d.Input))
		}
	case harness.ToolFinished:
		call := tooluse.Call{Tool: d.Name, Input: asObject(d.Input), Response: asObject(d.Output)}
		if d.DurationMs != nil {
			call.DurationMs = *d.DurationMs
		}
		return h.Tool.record(ctx, v, key, call)
	case harness.TurnWaiting:
		n := NotifyRequest{Reason: d.Text, SessionKey: key}
		if d.Kind == harness.WaitPlan {
			n.Kind = poseidonv1alpha1.WaitKindPlan
			if strings.TrimSpace(n.Reason) == "" {
				n.Reason = "I've finished planning and need your go-ahead before I start building."
			}
		}
		// The wait's kind is written before the turn-end hooks hear of it, so a listener that reads
		// the chat at once sees a plan approval as one; the channel ping waits until after. The
		// activity patch starts from the vessel that write returned, so its optimistic lock holds.
		var recorded bool
		v, recorded = h.Notify.record(ctx, v, n)
		err := activity(ActivityRequest{State: "waiting"})
		status("waiting", "Waiting for you")
		if !recorded {
			return err
		}
		return errors.Join(err, h.Notify.ping(ctx, v, n))
	case harness.TurnResumed:
		err := activity(ActivityRequest{State: "busy"})
		status("thinking", "Thinking…")
		return err
	case harness.TurnEnded:
		var refused error
		timedOut := false
		if strings.TrimSpace(d.Text) != "" {
			s := StreamRequest{Text: cutText(d.Text), SessionKey: key}
			if len(d.Anchor) <= maxAnchor {
				s.UUID = d.Anchor
			}
			if len(d.Usage) > 0 && json.Unmarshal(d.Usage, &s.Usage) != nil {
				s.Usage = nil
			}
			replyCtx, cancel := context.WithTimeout(ctx, replyBudget)
			refused = h.Stream.relayReply(replyCtx, v, s)
			timedOut = replyCtx.Err() != nil
			cancel()
		}
		var bg *int32
		if d.BackgroundTasks != nil {
			n := int32(*d.BackgroundTasks) //nolint:gosec // a count of a turn's background tasks
			bg = &n
		}
		err := activity(ActivityRequest{State: "idle", Reason: d.Reason, Detail: secretscrub.Text(d.Detail),
			BackgroundTasks: bg, RateLimits: p.RateLimits})
		status("idle", "")
		// A channel that refused the reply never posted it, so the pod may resend the event; a timeout may have posted.
		if refused != nil && err == nil && !timedOut {
			return fmt.Errorf("%w: %w", errReplyRefused, refused)
		}
		return errors.Join(refused, err)
	case harness.TurnFailed:
		err := activity(ActivityRequest{State: "idle", Reason: "error", ErrorKind: d.Error,
			Detail: secretscrub.Text(firstNonBlank(d.Detail, d.Error)), RateLimits: p.RateLimits})
		status("idle", "")
		return err
	case harness.SubagentStarted:
		return activity(ActivityRequest{State: "subagent-start"})
	case harness.SubagentEnded:
		return activity(ActivityRequest{State: "subagent-stop", ErrorKind: d.Error, RateLimits: p.RateLimits})
	}
	return nil
}

// bareSlashCommand is a turn that only runs a CLI command (/compact); its output, not the command, reaches the chat.
var bareSlashCommand = regexp.MustCompile(`^/[a-z-]+$`)

// typedByAPerson drops a harness's own injected turns (its descriptor's InjectedPromptPrefixes), which never open
// a message a person typed, and a bare command.
func typedByAPerson(harnessID, text string) bool {
	t := strings.TrimSpace(text)
	if t == "" || bareSlashCommand.MatchString(t) {
		return false
	}
	h, _ := agents.Harness(harnessID)
	return !slices.ContainsFunc(h.InjectedPromptPrefixes, func(p string) bool { return strings.HasPrefix(text, p) })
}

// unknownEvents are the event names already logged as dropped, at most maxUnknownEvents of them.
var unknownEvents = struct {
	sync.Mutex
	seen map[harness.Event]bool
}{seen: map[harness.Event]bool{}}

const maxUnknownEvents = 64

// noteUnknownEvent logs a dropped event name once per process, up to a bound a misbehaving pod cannot grow.
func noteUnknownEvent(ctx context.Context, e harness.Event, vessel string) {
	if len(e) > 64 {
		return
	}
	unknownEvents.Lock()
	fresh := !unknownEvents.seen[e] && len(unknownEvents.seen) < maxUnknownEvents
	if fresh {
		unknownEvents.seen[e] = true
	}
	unknownEvents.Unlock()
	if fresh {
		slog.InfoContext(ctx, "agent event this gateway does not know; dropped", "event", string(e), "vessel", vessel)
	}
}

// cutText cuts s to maxStreamText bytes, dropping a rune the cut splits.
func cutText(s string) string {
	if len(s) <= maxStreamText {
		return s
	}
	return strings.ToValidUTF8(s[:maxStreamText], "")
}

func asObject(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func firstNonBlank(vs ...string) string {
	for _, v := range vs {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
