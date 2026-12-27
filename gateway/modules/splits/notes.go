package splits

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// The chat-note kinds this module posts; persisted in chat history, so never renamed.
const (
	kindMessage   = "message"
	kindSpawnAuto = "spawn.auto"
)

func describeMessage(c moduleapi.AgentCall) (string, moduleapi.ChatAction, bool) {
	var req MessageRequest
	if json.Unmarshal(c.Body, &req) != nil || req.Target == "" {
		return "", moduleapi.ChatAction{}, false
	}
	return fmt.Sprintf("Sent to %s: %s", req.Target, excerpt(req.Message)),
		moduleapi.ChatAction{Kind: kindMessage, Ref: req.Target}, true
}

// describeSpawn notes only an auto-approved split; a parked one renders as a proposal card.
func describeSpawn(c moduleapi.AgentCall) (string, moduleapi.ChatAction, bool) {
	var resp SpawnResponse
	if json.Unmarshal(c.Resp, &resp) != nil || resp.Status != "auto-approved" || len(resp.Spawned) == 0 {
		return "", moduleapi.ChatAction{}, false
	}
	goals := make([]string, 0, len(resp.Spawned))
	for _, n := range resp.Spawned {
		goals = append(goals, excerpt(n.Goal))
	}
	return fmt.Sprintf("Spawned %s without approval (within the feature's %d auto-approved vessels, depth %d): %s",
			pluralSessions(len(resp.Spawned)), AutoApproveMaxNodes, AutoApproveMaxDepth, strings.Join(goals, "; ")),
		moduleapi.ChatAction{Kind: kindSpawnAuto, Ref: resp.Spawned[0].Name}, true
}

func pluralSessions(n int) string {
	if n == 1 {
		return "1 child session"
	}
	return fmt.Sprintf("%d child sessions", n)
}

// excerpt is s on one line, cut to 200 runes.
func excerpt(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return s
}
