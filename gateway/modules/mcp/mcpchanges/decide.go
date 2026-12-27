package mcpchanges

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Relay names the prompts that wake a change set's chat; it is also their source label.
const Relay = "mcp-change"

// Notifier wakes the chat a change set came from: the module's moduleapi.ChatPoint.
type Notifier interface {
	Inject(ctx context.Context, to moduleapi.ChatRef, relay, prompt string, shown moduleapi.Shown) error
}

// Recorder shows a decided set in the chat it came from, in place of the raw wake prompt.
type Recorder interface {
	RecordDecision(ctx context.Context, set *Set)
}

// Executor opens the upstream as the set's owner to send its calls.
type Executor interface {
	Open(ctx context.Context, set *Set) (Sender, error)
}

// Sender sends one call. It returns the upstream's result object, verbatim; a JSON-RPC error or a
// transport failure is err.
type Sender interface {
	Call(ctx context.Context, tool string, arguments json.RawMessage) (json.RawMessage, error)
	Close(ctx context.Context)
}

const (
	// ExecuteTimeout bounds one approved set's whole run, detached from the approver's request.
	ExecuteTimeout = 3 * time.Minute
	// interruptedAfter is how long a set may sit approved before the sweeper calls it interrupted.
	interruptedAfter = 15 * time.Minute
	// resultLimit caps one call's result text in the outcome prompt; GET /agent/mcp/changes/{id}
	// serves the stored result in full.
	resultLimit = 4096
	// storedResultLimit caps one call's stored result.
	storedResultLimit = 64 << 10
)

// Decider owns every transition after a call is held. Only the account owner decides.
type Decider struct {
	Store  *Store
	Exec   Executor
	Notify Notifier
	Record Recorder
	// Discard drops what a set staged for sending once it will never be sent; nil keeps it.
	Discard func(ctx context.Context, set *Set)
	// People names a set's owner and proposer in messages.
	People moduleapi.Users
}

// Approve executes a pending set for its owner, provided sha is the set's current hash. The claim is
// one guarded UPDATE, so two approvals of one set send it once.
func (d *Decider) Approve(ctx context.Context, id int64, caller, sha string) (*Set, *moduleapi.HTTPError) {
	set, derr := d.decidable(ctx, id, caller)
	if derr != nil {
		return nil, derr
	}
	if set.ProposedBy != "" {
		ok, err := d.Store.Delegated(ctx, set.OwnerID, set.ProposedBy, set.ServerID)
		if err != nil {
			return nil, &moduleapi.HTTPError{
				Status: http.StatusInternalServerError, Code: "internal", Message: "failed to read the delegation",
			}
		}
		if !ok {
			return nil, &moduleapi.HTTPError{Status: http.StatusConflict, Code: "not_delegated",
				Message: EmailsOf(ctx, d.People, set.ProposedBy)[set.ProposedBy] +
					" may no longer propose changes to " + set.Title() +
					"; reject this set"}
		}
	}
	if strings.TrimSpace(sha) == "" || sha != set.SHA256 {
		return nil, &moduleapi.HTTPError{Status: http.StatusConflict, Code: "hash_mismatch",
			Message: "the change set changed since you opened it; review it again before approving"}
	}
	claimed, err := d.Store.Claim(ctx, id, caller, sha)
	if errors.Is(err, ErrNotFound) {
		return nil, &moduleapi.HTTPError{
			Status: http.StatusConflict, Code: "not_pending",
			Message: "this change set was just decided, changed or expired",
		}
	}
	if err != nil {
		return nil, &moduleapi.HTTPError{
			Status: http.StatusInternalServerError, Code: "internal", Message: "failed to record the approval",
		}
	}
	slog.InfoContext(ctx, "mcp change set approved", "id", id, "server", claimed.ServerID, "vessel", claimed.VesselName,
		"calls", len(claimed.Calls))
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ExecuteTimeout)
	defer cancel()
	return d.execute(ctx, claimed), nil
}

// Reject declines a pending set for its owner and tells the chat.
func (d *Decider) Reject(ctx context.Context, id int64, caller, reason string) (*Set, *moduleapi.HTTPError) {
	if _, derr := d.decidable(ctx, id, caller); derr != nil {
		return nil, derr
	}
	set, err := d.Store.Reject(ctx, id, caller, strings.TrimSpace(reason))
	if errors.Is(err, ErrNotFound) {
		return nil, &moduleapi.HTTPError{
			Status: http.StatusConflict, Code: "not_pending", Message: "this change set was just decided or expired",
		}
	}
	if err != nil {
		return nil, &moduleapi.HTTPError{
			Status: http.StatusInternalServerError, Code: "internal", Message: "failed to record the rejection",
		}
	}
	d.discard(ctx, set)
	d.wake(ctx, set, rejectedPrompt(set))
	return set, nil
}

// Withdraw retires a pending set at the request of the session holding it. The chat gets a note, not
// a wake: the agent asked for this itself.
func (d *Decider) Withdraw(ctx context.Context, id int64, vessel, sessionKey, reason string) (*Set, error) {
	set, err := d.Store.Withdraw(ctx, id, vessel, sessionKey, strings.TrimSpace(reason))
	if err != nil {
		return nil, err
	}
	slog.InfoContext(ctx, "mcp change set withdrawn", "id", id, "server", set.ServerID, "vessel", vessel)
	d.discard(ctx, set)
	if d.Record != nil {
		d.Record.RecordDecision(ctx, set)
	}
	return set, nil
}

func (d *Decider) decidable(ctx context.Context, id int64, caller string) (*Set, *moduleapi.HTTPError) {
	set, err := d.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return nil, &moduleapi.HTTPError{Status: http.StatusNotFound, Code: "not_found", Message: "change set not found"}
	}
	if err != nil {
		return nil, &moduleapi.HTTPError{
			Status: http.StatusInternalServerError, Code: "internal", Message: "failed to read the change set",
		}
	}
	if strings.TrimSpace(caller) == "" || strings.TrimSpace(caller) != set.OwnerID {
		return nil, &moduleapi.HTTPError{Status: http.StatusForbidden, Code: "forbidden",
			Message: "only the owner of the connected account can decide this change set"}
	}
	if set.State != StatePending {
		return nil, &moduleapi.HTTPError{
			Status: http.StatusConflict, Code: "not_pending", Message: fmt.Sprintf("this change set is %s", set.State),
		}
	}
	if !set.ExpiresAt.After(time.Now()) {
		return nil, &moduleapi.HTTPError{Status: http.StatusConflict, Code: "expired", Message: "this change set expired"}
	}
	return set, nil
}

// execute sends the calls in order and stops at the first failure; the rest are never sent.
func (d *Decider) execute(ctx context.Context, set *Set) *Set {
	state := StateExecuted
	var sender Sender
	if d.Exec != nil {
		s, err := d.Exec.Open(ctx, set)
		if err != nil {
			d.record(ctx, set, 0, "not sent: could not reach "+set.Title()+": "+err.Error(), true)
			state = StateFailed
		}
		sender = s
	} else {
		d.record(ctx, set, 0, "not sent: no executor is configured", true)
		state = StateFailed
	}
	if sender != nil {
		defer sender.Close(ctx)
		for i, c := range set.Calls {
			res, err := sender.Call(ctx, c.Tool, json.RawMessage(c.Arguments))
			failed := err != nil || ResultIsError(res)
			text := string(res)
			if err != nil {
				text = err.Error()
			}
			d.record(ctx, set, i, text, failed)
			if failed {
				state = StateFailed
				break
			}
		}
	}
	done, err := d.Store.Finish(ctx, set.ID, state)
	if err != nil {
		slog.ErrorContext(ctx, "mcp change set: finish failed", "id", set.ID, "state", state, "error", err)
		done = set
		done.State = state
	}
	slog.InfoContext(ctx, "mcp change set finished", "id", set.ID, "state", state)
	d.wake(ctx, done, outcomePrompt(done))
	return done
}

func (d *Decider) record(ctx context.Context, set *Set, i int, result string, isError bool) {
	if i >= len(set.Calls) {
		return
	}
	if len(result) > storedResultLimit {
		result = result[:storedResultLimit]
	}
	set.Calls[i].Result, set.Calls[i].IsError = &result, isError
	if err := d.Store.RecordResult(ctx, set.ID, set.Calls[i].Seq, result, isError); err != nil {
		slog.ErrorContext(ctx, "mcp change set: record result failed", "id", set.ID, "seq", set.Calls[i].Seq, "error", err)
	}
}

// Sweep expires undecided sets with a note in their chat, and fails approved ones whose execution was cut off,
// telling the session. An expiry wakes nobody: the agent would only make the same calls again.
func (d *Decider) Sweep(ctx context.Context) {
	expired, err := d.Store.ExpireStale(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "mcp change sweeper: expire failed", "error", err)
	}
	for _, s := range expired {
		if full, gerr := d.Store.Get(ctx, s.ID); gerr == nil {
			s = full
		}
		d.discard(ctx, s)
		if d.Record != nil {
			d.Record.RecordDecision(ctx, s)
		}
	}
	cut, err := d.Store.FailInterrupted(ctx, time.Now().Add(-interruptedAfter))
	if err != nil {
		slog.ErrorContext(ctx, "mcp change sweeper: fail interrupted failed", "error", err)
	}
	for _, s := range cut {
		full, gerr := d.Store.Get(ctx, s.ID)
		if gerr == nil {
			s = full
		}
		d.discard(ctx, s)
		d.wake(ctx, s, outcomePrompt(s)+"\nThe gateway stopped while sending this change set, and it is never re-sent: "+
			"calls without a result may or may not have reached the account. Check the account before trying again.\n")
	}
}

// RunSweeper sweeps once at boot, then every minute until ctx ends.
func (d *Decider) RunSweeper(ctx context.Context) {
	d.Sweep(ctx)
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.Sweep(ctx)
		}
	}
}

// promptOpening starts every wake prompt; the chat tailer drops their echo because Record already
// posted the decision.
var promptOpening = regexp.MustCompile(`^Change set \d+ on `)

// IsWakePrompt reports whether a user turn is the echo of a wake prompt this package sent.
func IsWakePrompt(text string) bool { return promptOpening.MatchString(strings.TrimSpace(text)) }

func (d *Decider) wake(ctx context.Context, set *Set, prompt string) {
	if d.Record != nil {
		if len(set.Calls) == 0 {
			if full, err := d.Store.Get(ctx, set.ID); err == nil {
				set = full
			}
		}
		d.Record.RecordDecision(ctx, set)
	}
	if d.Notify == nil {
		return
	}
	to := moduleapi.ChatRef{Vessel: set.VesselName, SessionKey: set.SessionKey}
	shown := moduleapi.Unshown("RecordDecision already showed the decision")
	if err := d.Notify.Inject(ctx, to, Relay, prompt, shown); err != nil {
		slog.WarnContext(ctx, "mcp change set: waking the chat failed", "id", set.ID, "vessel", set.VesselName, "error", err)
	}
}

func (d *Decider) discard(ctx context.Context, set *Set) {
	if d.Discard != nil && len(set.Calls) > 0 {
		d.Discard(ctx, set)
	}
}

// ResultIsError reports a tool-level failure in a call's result.
func ResultIsError(res json.RawMessage) bool {
	var r struct {
		IsError bool `json:"isError"`
	}
	return json.Unmarshal(res, &r) == nil && r.IsError
}

// ResultText is a call result's text content, for a prompt or a card.
func ResultText(res string) string {
	var r struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal([]byte(res), &r) != nil || len(r.Content) == 0 {
		return strings.TrimSpace(res)
	}
	parts := make([]string, 0, len(r.Content))
	for _, c := range r.Content {
		if c.Type == "text" {
			parts = append(parts, c.Text)
		} else {
			parts = append(parts, "["+c.Type+"]")
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// outcomePrompt carries each call's result only back to the owner's own chat: a proposer's chat
// learns what was sent, never what the owner's account answered.
func outcomePrompt(s *Set) string {
	var b strings.Builder
	n := len(s.Calls)
	if s.State == StateExecuted {
		fmt.Fprintf(&b, "Change set %d on %s was approved by %s and applied: all %d call(s) succeeded.\n\n",
			s.ID, s.Title(), s.DecidedBy, n)
	} else {
		fmt.Fprintf(&b, "Change set %d on %s was approved by %s but FAILED; the gateway stopped at the first failure, "+
			"and later calls were not sent.\n\n", s.ID, s.Title(), s.DecidedBy)
	}
	clipped := false
	clip := func(text string) string {
		if len(text) <= resultLimit {
			return text
		}
		clipped = true
		return strings.ToValidUTF8(text[:resultLimit], "") + "… (truncated)"
	}
	for i, c := range s.Calls {
		switch {
		case c.Result == nil:
			fmt.Fprintf(&b, "Call %d of %d `%s`: not sent.\n", i+1, n, c.Tool)
		case s.ProposedBy != "" && c.IsError:
			fmt.Fprintf(&b, "Call %d of %d `%s` FAILED.\n", i+1, n, c.Tool)
		case s.ProposedBy != "":
			fmt.Fprintf(&b, "Call %d of %d `%s` succeeded.\n", i+1, n, c.Tool)
		case c.IsError:
			fmt.Fprintf(&b, "Call %d of %d `%s` FAILED:\n%s\n\n", i+1, n, c.Tool, clip(ResultText(*c.Result)))
		default:
			fmt.Fprintf(&b, "Call %d of %d `%s` succeeded:\n%s\n\n", i+1, n, c.Tool, clip(ResultText(*c.Result)))
		}
	}
	if clipped {
		fmt.Fprintf(&b, "Read every result in full: poseidon-api /agent/mcp/changes/%d\n", s.ID)
	}
	if s.ProposedBy != "" {
		b.WriteString("\nThe results are the account owner's data, so they stay on their change-set page.\n")
	}
	if s.State != StateExecuted {
		b.WriteString("Tell the person what did and did not change. A retry is a new change set they approve again.\n")
	} else {
		b.WriteString("Report what changed to the person.\n")
	}
	return b.String()
}

func rejectedPrompt(s *Set) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Change set %d on %s was rejected by %s. Nothing was changed.\n", s.ID, s.Title(), s.DecidedBy)
	if r := strings.TrimSpace(s.RejectReason); r != "" {
		fmt.Fprintf(&b, "Their reason: %s\n", r)
	}
	b.WriteString("Do not resend the same calls. Address the reason, or ask the person what they want instead.\n")
	return b.String()
}
