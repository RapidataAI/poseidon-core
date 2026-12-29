package harness

import (
	"encoding/json"
	"slices"
)

// Event is one canonical event a harness's shim hands `poseidon-event` (docs/design/harness-contract.md).
type Event string

const (
	SessionStarted Event = "session.started"
	TurnStarted    Event = "turn.started"
	// ToolStarted may answer on stdout with a Decision, and ToolFinished with one's Context for a harness whose
	// RepoDocsOn names it. TurnStarted prints what the modules' hooks add to the prompt; no other event prints.
	ToolStarted  Event = "tool.started"
	ToolFinished Event = "tool.finished"
	TurnWaiting  Event = "turn.waiting"
	// TurnResumed ends a TurnWaiting: the person answered and the turn goes on.
	TurnResumed     Event = "turn.resumed"
	TurnEnded       Event = "turn.ended"
	TurnFailed      Event = "turn.failed"
	SubagentStarted Event = "subagent.started"
	SubagentEnded   Event = "subagent.ended"
)

// Events returns every canonical event in lifecycle order.
func Events() []Event {
	return []Event{SessionStarted, TurnStarted, ToolStarted, ToolFinished, TurnWaiting, TurnResumed,
		TurnEnded, TurnFailed, SubagentStarted, SubagentEnded}
}

// Known reports whether e is a canonical event.
func (e Event) Known() bool { return slices.Contains(Events(), e) }

// QuestionTool is the canonical name a tool.started carries for a question to the person, whatever the CLI
// calls its tool; its input is {questions: [{question, header, multiSelect, options}]}.
const QuestionTool = "AskUserQuestion"

// Waiting kinds a turn.waiting carries.
const (
	WaitQuestion = "question"
	WaitPlan     = "plan"
)

// EventData is a canonical event's payload; each event reads only its own fields, and a field the
// shim adds beyond these reaches the harness directory's own scripts untouched.
type EventData struct {
	// Cwd is the session's workdir when POSEIDON_WORKDIR is unset.
	Cwd string `json:"cwd,omitempty"`
	// Model: session.started.
	Model string `json:"model,omitempty"`
	// Prompt: turn.started.
	Prompt string `json:"prompt,omitempty"`
	// Name, Input, ID: tool.started and tool.finished; ID pairs the two to time the call.
	Name  string `json:"name,omitempty"`
	Input any    `json:"input,omitempty"`
	ID    string `json:"id,omitempty"`
	// Output, Error, DurationMs: tool.finished. On the wire Output is the digest the tool log reads.
	Output     any    `json:"output,omitempty"`
	Error      string `json:"error,omitempty"`
	DurationMs *int64 `json:"durationMs,omitempty"`
	// Kind (WaitQuestion|WaitPlan) and Text, the question or plan: turn.waiting.
	Kind string `json:"kind,omitempty"`
	// Text is the reply: turn.ended.
	Text string `json:"text,omitempty"`
	// Usage is {input, output, cacheRead, cacheCreation}: turn.ended.
	Usage json.RawMessage `json:"usage,omitempty"`
	// Anchor is the reply's fork point, opaque to core, at most 256 bytes: turn.ended.
	Anchor string `json:"anchor,omitempty"`
	// Reason (completed|error|interrupted) and Detail: turn.ended; Detail also on turn.failed and a failed subagent.ended.
	Reason string `json:"reason,omitempty"`
	Detail string `json:"detail,omitempty"`
	// BackgroundTasks is the work the turn left running: turn.ended.
	BackgroundTasks *int `json:"backgroundTasks,omitempty"`
}

// Decision is what poseidon-event prints for a tool.started it acts on. Decision "deny": the shim refuses
// the call and hands the model Reason. Context, with no Decision, lets the call run and hands the model
// Context beside it.
type Decision struct {
	Decision string `json:"decision,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Context  string `json:"context,omitempty"`
}

// EventPost is the body of POST /agent/events. RateLimits rides a turn.ended, a turn.failed or a failed subagent.ended.
type EventPost struct {
	Event      Event           `json:"event"`
	SessionKey string          `json:"sessionKey,omitempty"`
	Data       EventData       `json:"data"`
	RateLimits json.RawMessage `json:"rateLimits,omitempty"`
}
