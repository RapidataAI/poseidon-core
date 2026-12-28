package agentapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
)

// actionCaptureBytes bounds how much of a request and response body a describer sees.
const actionCaptureBytes = 64 << 10

// actionRepeatWindow is how long a repeat of the same change to the same target stays silent.
const actionRepeatWindow = 10 * time.Minute

// ActionCall is one successful agent write, as a describer sees it.
type ActionCall struct {
	Method string
	Path   string
	Query  url.Values
	Body   []byte
	Resp   []byte
}

// Describer turns a successful write into a chat note; ok=false posts nothing.
type Describer func(c ActionCall) (note string, action chatstore.MsgAction, ok bool)

// NotedRoutes are the /agent routes whose successful writes post a note into the calling chat.
var NotedRoutes = map[string]Describer{
	"/agent/resize":        describeResize,
	"/agent/expose":        describeExpose,
	"/agent/secrets/":      describeSecret,
	"/agent/pr/open":       describePROpen,
	"/agent/pr/watch":      describePRWatch,
	"/agent/sidebar/rules": describeSidebarRules,
}

// InHandlerNotedRoutes post their own notes, with the parsed request in hand.
var InHandlerNotedRoutes = []string{"/agent/packs/"}

// QuietRoutes change nothing a person needs to see, or already render in the chat. Every
// /agent route is in exactly one of NotedRoutes, InHandlerNotedRoutes and QuietRoutes.
var QuietRoutes = map[string]string{
	"/agent/events":       "projected into the turn state, status line, transcript and tool log",
	"/agent/chat/stream":  "the transcript itself",
	"/agent/chat/command": "slash-command output, already a system note",
	"/agent/chat/title":   "the chat's title",
	"/agent/keepalive":    "an idle-timer refresh that repeats",
	"/agent/question":     "renders as a question card",
	"/agent/pr":           "PR link bookkeeping, link and unlink; the chat's PR badge shows it",
	"/agent/image/":       quietRead,
	"/agent/secrets":      quietRead,
	"/agent/snapshot":     quietRead,
	"/agent/packs":        quietRead,
	"/agent/session/":     quietRead,
	"/agent/vessels":      quietRead,
}

const quietRead = "read"

// ActionNotes posts a note into the calling chat after an agent's successful write.
type ActionNotes struct {
	Chats actionRecorder

	mu     sync.Mutex
	recent map[string]time.Time
	now    func() time.Time
}

// Wrap returns h with route's describer applied; it must sit inside the agent auth middleware.
// It panics on a route NotedRoutes does not describe, so a typo fails at startup.
func (n *ActionNotes) Wrap(route string, h http.Handler) http.Handler {
	describe, ok := NotedRoutes[route]
	if !ok {
		panic("agentapi: no describer for " + route)
	}
	return n.WrapDescriber(describe, h)
}

// WrapDescriber is Wrap for a describer that is not in NotedRoutes: a feature module's.
func (n *ActionNotes) WrapDescriber(describe Describer, h http.Handler) http.Handler {
	if n == nil {
		return h
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			h.ServeHTTP(w, r)
			return
		}
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(io.LimitReader(r.Body, actionCaptureBytes))
			r.Body = struct {
				io.Reader
				io.Closer
			}{io.MultiReader(bytes.NewReader(body), r.Body), r.Body}
		}
		rec := &captureWriter{ResponseWriter: w, status: http.StatusOK}
		h.ServeHTTP(rec, r)
		if rec.status < 200 || rec.status >= 300 {
			return
		}
		note, action, ok := describe(ActionCall{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: body, Resp: rec.body.Bytes()})
		v := VesselFromContext(r.Context())
		if !ok || v == nil {
			return
		}
		key := callSessionKey(r, body)
		if n.repeat(v.Name + "|" + key + "|" + action.Kind + "|" + action.Target()) {
			return
		}
		recordAction(r.Context(), n.Chats, v, key, note, action)
	})
}

// Post records a note a handler composed itself into the chat sessionKey names, or with
// "" the one r's X-Poseidon-Session header names, as core's in-handler routes do.
func (n *ActionNotes) Post(r *http.Request, sessionKey, note string, action chatstore.MsgAction) {
	v := VesselFromContext(r.Context())
	if n == nil || v == nil {
		return
	}
	recordAction(r.Context(), n.Chats, v, noteSessionKey(r, sessionKey), note, action)
}

func (n *ActionNotes) repeat(key string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := time.Now()
	if n.now != nil {
		now = n.now()
	}
	if n.recent == nil {
		n.recent = map[string]time.Time{}
	}
	for k, at := range n.recent {
		if now.Sub(at) >= actionRepeatWindow {
			delete(n.recent, k)
		}
	}
	if _, seen := n.recent[key]; seen {
		return true
	}
	n.recent[key] = now
	return false
}

// callSessionKey is the chat a call came from: the header poseidon-api sends, else the
// sessionKey a body or query names, else "" (the vessel's default chat).
func callSessionKey(r *http.Request, body []byte) string {
	if k := strings.TrimSpace(r.Header.Get(SessionHeader)); k != "" {
		return k
	}
	var peek struct {
		SessionKey string `json:"sessionKey"`
	}
	if json.Unmarshal(body, &peek) == nil && strings.TrimSpace(peek.SessionKey) != "" {
		return strings.TrimSpace(peek.SessionKey)
	}
	return strings.TrimSpace(r.URL.Query().Get("sessionKey"))
}

type captureWriter struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (c *captureWriter) WriteHeader(code int) {
	c.status = code
	c.ResponseWriter.WriteHeader(code)
}

func (c *captureWriter) Write(b []byte) (int, error) {
	if room := actionCaptureBytes - c.body.Len(); room > 0 {
		c.body.Write(b[:min(len(b), room)])
	}
	return c.ResponseWriter.Write(b)
}

func (c *captureWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

func decode[T any](b []byte) (T, bool) {
	var v T
	return v, json.Unmarshal(b, &v) == nil
}

func describeResize(c ActionCall) (string, chatstore.MsgAction, bool) {
	resp, ok := decode[ResizeResponse](c.Resp)
	if !ok || resp.NewSizeGi == resp.OldSizeGi {
		return "", chatstore.MsgAction{}, false
	}
	return fmt.Sprintf("Grew this session's disk from %d Gi to %d Gi (cap %d Gi).", resp.OldSizeGi, resp.NewSizeGi, resp.MaxSizeGi),
		chatstore.MsgAction{Kind: chatstore.ActionDiskResize}, true
}

func describeExpose(c ActionCall) (string, chatstore.MsgAction, bool) {
	resp, ok := decode[ExposeResponse](c.Resp)
	if !ok || resp.Name == "" {
		return "", chatstore.MsgAction{}, false
	}
	if resp.Removed {
		return fmt.Sprintf("Stopped serving **%s** from this session.", resp.Name),
			chatstore.MsgAction{Kind: chatstore.ActionPortUnexpose, Ref: resp.Name}, true
	}
	if strings.HasPrefix(resp.URL, "tcp://") {
		// No address: its DNS name takes a minute, and the agent hands it over once it resolves.
		return fmt.Sprintf("Opening port %d as **%s** over TCP, without sign-in.", resp.Port, resp.Name),
			chatstore.MsgAction{Kind: chatstore.ActionPortExpose, Ref: fmt.Sprintf("%s:%d", resp.Name, resp.Port)}, true
	}
	gate := "behind SSO"
	if !resp.SSO {
		gate = "without SSO"
	}
	return fmt.Sprintf("Serving port %d as **%s**, %s.", resp.Port, resp.Name, gate),
		chatstore.MsgAction{Kind: chatstore.ActionPortExpose, Ref: fmt.Sprintf("%s:%d", resp.Name, resp.Port), URL: resp.URL, Label: "Open"}, true
}

// describeSidebarRules notes a saved layer; a dry run saves nothing and posts nothing.
func describeSidebarRules(c ActionCall) (string, chatstore.MsgAction, bool) {
	if c.Method != http.MethodPut || c.Query.Get("dry") != "" {
		return "", chatstore.MsgAction{}, false
	}
	resp, _ := decode[struct {
		Warnings []string `json:"warnings"`
	}](c.Resp)
	note := "Saved your sidebar rules."
	if n := len(resp.Warnings); n > 0 {
		note = fmt.Sprintf("Saved your sidebar rules, with %d warning(s): lines with a warning do not apply.", n)
	}
	return note, chatstore.MsgAction{Kind: chatstore.ActionSidebarRules, URL: "/settings/sidebar", Label: "Sidebar rules"}, true
}

// describeSecret names the secret from the path only: the body carries its value.
func describeSecret(c ActionCall) (string, chatstore.MsgAction, bool) {
	name := strings.Trim(strings.TrimPrefix(c.Path, "/agent/secrets/"), "/")
	resp, _ := decode[struct {
		Layer    string `json:"layer"`
		ActingAs string `json:"actingAs"`
	}](c.Resp)
	verb := "Set"
	kind := chatstore.ActionSecretSet
	if c.Method == http.MethodDelete {
		verb, kind = "Deleted", chatstore.ActionSecretDelete
	}
	note := fmt.Sprintf("%s secret `%s`", verb, name)
	if resp.Layer != "" {
		note += " on the " + resp.Layer + " layer"
	}
	if resp.ActingAs != "" {
		note += " for " + resp.ActingAs
	}
	link := "/settings/you"
	if resp.Layer == "org" {
		link = "/settings/sessions"
	}
	return note + ".", chatstore.MsgAction{Kind: kind, URL: link, Label: "Secrets"}, name != ""
}

func describePROpen(c ActionCall) (string, chatstore.MsgAction, bool) {
	req, _ := decode[struct {
		Repo  string `json:"repo"`
		Title string `json:"title"`
	}](c.Body)
	resp, ok := decode[PROpenResponse](c.Resp)
	if !ok || resp.URL == "" {
		return "", chatstore.MsgAction{}, false
	}
	kind := "PR"
	if resp.Draft {
		kind = "draft PR"
	}
	return fmt.Sprintf("Opened %s [%s#%d](%s): %s", kind, req.Repo, resp.Number, resp.URL, req.Title),
		chatstore.MsgAction{Kind: chatstore.ActionPROpen, URL: resp.URL, Label: "Open pull request"}, true
}

func describePRWatch(c ActionCall) (string, chatstore.MsgAction, bool) {
	if c.Method == http.MethodDelete {
		req, ok := decode[PRWatchRequest](c.Body)
		if !ok || strings.TrimSpace(req.Repo) == "" || req.Number <= 0 {
			return "", chatstore.MsgAction{}, false
		}
		ref := fmt.Sprintf("%s#%d", strings.TrimSpace(req.Repo), req.Number)
		return fmt.Sprintf("Stopped watching %s.", ref),
			chatstore.MsgAction{Kind: chatstore.ActionPRUnwatch, Ref: ref}, true
	}
	resp, ok := decode[PRWatchResponse](c.Resp)
	if !ok || !resp.Watching || resp.Repo == "" || resp.Number <= 0 {
		return "", chatstore.MsgAction{}, false
	}
	ref := fmt.Sprintf("%s#%d", resp.Repo, resp.Number)
	label := ref
	if resp.URL != "" {
		label = fmt.Sprintf("[%s](%s)", ref, resp.URL)
	}
	return fmt.Sprintf("Watching %s for updates.", label),
		chatstore.MsgAction{Kind: chatstore.ActionPRWatch, Ref: ref, URL: resp.URL, Label: "Open pull request"}, true
}
