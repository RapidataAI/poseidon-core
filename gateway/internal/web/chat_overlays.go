package web

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/RapidataAI/poseidon-core/gateway/internal/access"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

// ChatPoints is the chat list's registry: the overlays, retention keepers and chat actions
// modules register; main hands it to the module host.
func (h *Handler) ChatPoints() *extpoints.Chats { return h.chatExt }

// Channels is the registry of chat sources that live outside the dashboard.
func (h *Handler) Channels() *extpoints.Channels { return h.channels }

// coreChatKeys are the wire keys chatResponse's own fields own; no chat overlay may use one.
func coreChatKeys() []string { return jsonKeys(reflect.TypeFor[chatResponse]()) }

// jsonKeys are the wire keys of struct t's own fields.
func jsonKeys(t reflect.Type) []string {
	var keys []string
	for f := range t.Fields() {
		if tag, ok := f.Tag.Lookup("json"); ok {
			if name, _, _ := strings.Cut(tag, ","); name != "" && name != "-" {
				keys = append(keys, name)
			}
		}
	}
	return keys
}

var chatVerbPattern = regexp.MustCompile(`^(\S+) /api/chats/\{id\}/([a-z-]+)`)

// chatRoute registers pattern on m and records a /api/chats/{id}/<verb> route as a core verb.
func (h *sessionsHandler) chatRoute(m *http.ServeMux, pattern string, f http.HandlerFunc) {
	m.HandleFunc(pattern, f)
	if g := chatVerbPattern.FindStringSubmatch(pattern); g != nil {
		if allow := h.chatCoreVerbs[g[2]]; allow != "" && !strings.Contains(allow, g[1]) {
			h.chatCoreVerbs[g[2]] = allow + ", " + g[1]
		} else if allow == "" {
			h.chatCoreVerbs[g[2]] = g[1]
		}
	}
}

// chatOverlayRead is one running module's chat overlay as read for a list: Rows index-aligned
// with the list, or Failed with no rows when the read failed or timed out.
type chatOverlayRead struct {
	Module  string
	Overlay moduleapi.ChatOverlay
	Rows    []map[string]any
	Failed  bool
}

// readChatOverlays reads each running module's chat overlay for rows, as v sees them, side by side
// on a bounded errgroup; the reads come back in registration order.
func (h *sessionsHandler) readChatOverlays(ctx context.Context, v moduleapi.Viewer, rows []moduleapi.ChatOverlayRow) []chatOverlayRead {
	overlays := h.chatExt.Overlays()
	out := make([]chatOverlayRead, len(overlays))
	g := errgroup.Group{}
	g.SetLimit(summaryWorkers)
	for i, ov := range overlays {
		out[i] = chatOverlayRead{Module: ov.Module, Overlay: ov.Overlay}
		if !h.opensModule(ctx, v.UserID, ov.Module) {
			out[i].Failed = true
			continue
		}
		if len(rows) == 0 {
			continue
		}
		g.Go(func() error {
			start := time.Now()
			res, timedOut, err := runHookWithTimeout(ctx, sessionContributionTimeout, func(octx context.Context) ([]map[string]any, error) {
				res, err := ov.Overlay.Read(moduleapi.WithViewer(octx, v), v, slices.Clone(rows))
				if err == nil && len(res) != len(rows) {
					err = fmt.Errorf("returned %d rows for %d", len(res), len(rows))
				}
				return res, err
			})
			if err != nil || timedOut {
				outcome := obs.HookError
				if timedOut {
					outcome = obs.HookTimeout
				}
				slog.WarnContext(ctx, "chats: overlay failed; its keys and facts stay out", "module", ov.Module, "err", err, "timedOut", timedOut)
				h.chatExt.Metrics().RecordModuleHook(ctx, ov.Module, "chat_overlay", outcome, time.Since(start))
				out[i].Failed = true
				return nil
			}
			h.chatExt.Metrics().RecordModuleHook(ctx, ov.Module, "chat_overlay", obs.HookOK, time.Since(start))
			out[i].Rows = res
			return nil
		})
	}
	_ = g.Wait()
	return out
}

// applyChatOverlays adds each read's declared keys to items; at[j] is the read row of items[j],
// nil when items are the rows read, in order.
func applyChatOverlays(ctx context.Context, reads []chatOverlayRead, items []chatResponse, at []int) {
	for _, rd := range reads {
		if rd.Failed {
			continue
		}
		for j := range items {
			i := j
			if at != nil {
				i = at[j]
			}
			for k, val := range rd.Rows[i] {
				if val == nil || !slices.Contains(rd.Overlay.Keys, k) {
					continue
				}
				b, err := json.Marshal(val)
				if err != nil {
					slog.WarnContext(ctx, "chats: dropping an unencodable overlay value", "module", rd.Module, "key", k, "err", err)
					continue
				}
				if items[j].extra == nil {
					items[j].extra = map[string]json.RawMessage{}
				}
				items[j].extra[k] = b
			}
		}
	}
}

// moduleChatVerb reports whether verb is a module's chat action, which anyone who may read the
// chat may call.
func (h *sessionsHandler) moduleChatVerb(verb string) bool {
	_, ok := h.chatExt.Action(verb)
	return ok && h.chatCoreVerbs[verb] == ""
}

// dispatchChatAction serves /api/chats/{id}/<verb> for a module's chat action, and answers
// every other method or verb the way the mux did before chat actions existed.
func (h *sessionsHandler) dispatchChatAction(w http.ResponseWriter, r *http.Request, id, verb string) {
	if allow, ok := h.chatCoreVerbs[verb]; ok {
		w.Header().Set("Allow", allow)
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	route, ok := h.chatExt.Action(verb)
	switch {
	case !ok:
		http.NotFound(w, r)
		return
	case route.Off != "":
		status := http.StatusNotFound
		if route.Off == extpoints.CodeUnavailable {
			status = http.StatusServiceUnavailable
		}
		moduleapi.WriteJSONStatus(w, status, map[string]string{"error": route.Off, "module": route.Module})
		return
	case route.Handle == nil:
		http.NotFound(w, r)
		return
	case !h.opensModule(r.Context(), callerID(r), route.Module):
		moduleapi.WritePermissionDenied(w, moduleapi.ViewPermissionOf(route.Module))
		return
	case r.Method != http.MethodPost && r.Method != http.MethodDelete:
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	rec, found, err := h.chatRecord(r.Context(), id)
	if err != nil {
		slog.ErrorContext(r.Context(), "chats: resolve chat for an action failed", "chat", id, "verb", verb, "error", err)
		http.Error(w, "failed to resolve chat", http.StatusInternalServerError)
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	canSend := false
	if g, ok := r.Context().Value(grantKey{}).(access.Grant); ok {
		canSend = g.Writes()
	}
	route.Handle(w, r.WithContext(moduleapi.WithViewer(r.Context(), viewerFrom(r.Context()))),
		moduleapi.ChatTarget{ID: rec.ID, AuthorID: rec.AuthorID, CanSend: canSend})
}
