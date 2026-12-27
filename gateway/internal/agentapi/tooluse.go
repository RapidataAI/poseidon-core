package agentapi

import (
	"context"
	"fmt"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chathub"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/tooluse"
	"github.com/RapidataAI/poseidon-core/pkg/secretscrub"
)

type toolRecorder interface {
	ChatIDBySourceKey(ctx context.Context, source, externalKey string) (string, error)
	RecordToolEvent(ctx context.Context, chatID, tool string, step tooluse.Step) (chatstore.ToolEvent, error)
}

// ToolLog records each tool call a vessel's agent makes into its chat's log, scrubbed, and tells the chat's
// open dashboards to reread it.
type ToolLog struct {
	ChatStore toolRecorder
	Hub       *chathub.Hub
}

// record logs call for the chat in pane sessionKey; v is already resolved for that pane. A call the log skips, or a
// vessel with no chat, records nothing.
func (h *ToolLog) record(ctx context.Context, v *poseidonv1alpha1.Vessel, sessionKey string, call tooluse.Call) error {
	call.Tool, call.Harness = strings.TrimSpace(call.Tool), string(v.Spec.Harness)
	step, logged := tooluse.Summarize(call)
	if !logged || h.ChatStore == nil {
		return nil
	}
	source, externalKey, ok := chatSourceKey(v, sessionKey)
	if !ok {
		return nil
	}
	chatID, err := h.ChatStore.ChatIDBySourceKey(ctx, source, externalKey)
	if err != nil {
		return fmt.Errorf("tool log: resolve chat: %w", err)
	}
	if chatID == "" {
		return nil
	}
	step.Target, step.Summary, step.Result = secretscrub.Text(step.Target), secretscrub.Text(step.Summary), secretscrub.Text(step.Result)
	for i := range step.Plan {
		step.Plan[i].Text = secretscrub.Text(step.Plan[i].Text)
	}
	if d := step.Detail; d != nil {
		d.Input, d.Output = secretscrub.Text(d.Input), secretscrub.Text(d.Output)
		for i := range d.Diff {
			d.Diff[i] = secretscrub.Text(d.Diff[i])
		}
	}
	if _, err := h.ChatStore.RecordToolEvent(ctx, chatID, call.Tool, step); err != nil {
		return fmt.Errorf("tool log: record: %w", err)
	}
	// Keyed like the reply and status streams; a channel chat has no SSE consumer to tell.
	if source == chatstore.SourceDashboard {
		key := sessionKey
		if key == "" {
			key = v.Name
		}
		h.Hub.Publish(key, chathub.ToolEvent())
	}
	return nil
}
