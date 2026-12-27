package agentapi

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
)

// actionRecorder is the slice of *chatstore.Store that surfaces an agent's change in its chat.
type actionRecorder interface {
	AppendAction(ctx context.Context, source, externalKey, text string, action chatstore.MsgAction) error
}

// maxActionPaths caps how many changed paths a pack-publish note lists by name.
const maxActionPaths = 5

// recordAction posts what an agent just changed into the chat that asked for it. Best-effort:
// the change already landed, so a failure here only costs the note.
func recordAction(ctx context.Context, rec actionRecorder, v *poseidonv1alpha1.Vessel, sessionKey, text string, action chatstore.MsgAction) {
	if rec == nil {
		return
	}
	source, key, ok := chatSourceKey(v, strings.TrimSpace(sessionKey))
	if !ok {
		return
	}
	if err := rec.AppendAction(ctx, source, key, text, action); err != nil {
		slog.WarnContext(ctx, "agent action: record failed", "vessel", v.Name, "kind", action.Kind, "err", err)
	}
}

// SessionHeader names the calling per-chat session on requests that cannot
// carry it in a body — the MCP client sets it from $POSEIDON_SESSION_KEY.
const SessionHeader = "X-Poseidon-Session"

// noteSessionKey is the chat a call's note goes to: the one it names, else the session header.
func noteSessionKey(r *http.Request, named string) string {
	if k := strings.TrimSpace(named); k != "" {
		return k
	}
	return strings.TrimSpace(r.Header.Get(SessionHeader))
}

// callerSessionKey is the session a request acts from, named in its body or query or in SessionHeader;
// ok is false when both name one and they differ.
func callerSessionKey(r *http.Request, named string) (key string, ok bool) {
	named, header := strings.TrimSpace(named), strings.TrimSpace(r.Header.Get(SessionHeader))
	if named != "" && header != "" && named != header {
		return "", false
	}
	return noteSessionKey(r, named), true
}

// packNote is head (filled with pack and rev) and the paths files changes.
func packNote(head, pack string, rev int64, message string, files map[string]*string) string {
	paths := make([]string, 0, len(files))
	for p, c := range files {
		p = "`" + p + "`"
		if c == nil {
			p += " (deleted)"
		}
		paths = append(paths, p)
	}
	slices.Sort(paths)
	if len(paths) > maxActionPaths {
		paths = append(paths[:maxActionPaths], fmt.Sprintf("and %d more", len(files)-maxActionPaths))
	}
	var b strings.Builder
	fmt.Fprintf(&b, head, pack, rev)
	if m := strings.TrimSpace(message); m != "" {
		b.WriteString(": " + m)
	}
	b.WriteString("\n\n" + strings.Join(paths, " · "))
	return b.String()
}
