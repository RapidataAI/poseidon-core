package dump

import (
	"context"
	"fmt"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Persisted in chat history: renaming one orphans every note already posted.
const (
	kindPrefix   = "dump"
	actionUpload = kindPrefix + ".upload"
	actionDelete = kindPrefix + ".delete"
)

const sessionHeader = "X-Poseidon-Session"

const (
	burstQuiet    = 5 * time.Second
	burstMost     = 2 * time.Minute
	repeatSilence = 10 * time.Minute
)

// uploadNotes posts one note per burst of uploads into a chat, so a folder of files is one note.
// A burst ends after burstQuiet without an upload, or burstMost after it began.
type uploadNotes struct {
	agent moduleapi.AgentRouter
	chats moduleapi.ChatPoint
	quiet time.Duration

	mu     sync.Mutex
	bursts map[moduleapi.ChatRef]*uploadBurst
	posted map[string]time.Time
}

type uploadBurst struct {
	began time.Time
	timer *time.Timer
	count int
	size  int64
	names []string
	urls  []string
}

func newUploadNotes(agent moduleapi.AgentRouter, chats moduleapi.ChatPoint, quiet time.Duration) *uploadNotes {
	return &uploadNotes{agent: agent, chats: chats, quiet: quiet,
		bursts: map[moduleapi.ChatRef]*uploadBurst{}, posted: map[string]time.Time{}}
}

// noteUpload adds a stored upload to its chat's burst.
func (n *uploadNotes) noteUpload(r *http.Request, vessel string, resp DumpResponse) {
	if n == nil {
		return
	}
	to := moduleapi.ChatRef{Vessel: vessel, SessionKey: callSessionKey(r)}
	n.mu.Lock()
	defer n.mu.Unlock()
	b := n.bursts[to]
	if b == nil {
		b = &uploadBurst{began: time.Now()}
		b.timer = time.AfterFunc(n.quiet, func() { n.flushBurst(to, b) })
		n.bursts[to] = b
	} else if time.Since(b.began) < burstMost {
		b.timer.Reset(n.quiet)
	}
	b.count++
	b.size += resp.Size
	b.names = append(b.names, displayName(resp.ObjectPath))
	b.urls = append(b.urls, resp.URL)
}

// noteDelete posts a delete's note at once: deletes come one at a time.
func (n *uploadNotes) noteDelete(r *http.Request, p string) {
	if n != nil && p != "" {
		n.agent.PostNote(r, "", fmt.Sprintf("Deleted `%s` from the file dump.", p),
			moduleapi.ChatAction{Kind: actionDelete, Label: p})
	}
}

func (n *uploadNotes) flushBurst(to moduleapi.ChatRef, b *uploadBurst) {
	n.mu.Lock()
	if n.bursts[to] != b {
		n.mu.Unlock()
		return
	}
	delete(n.bursts, to)
	text, action := describeBurst(b)
	silent := b.count == 1 && n.wasPostedRecently(to, action.URL)
	n.mu.Unlock()
	if !silent {
		n.chats.Note(context.Background(), to, text, action)
	}
}

// wasPostedRecently keeps a page re-uploaded while an agent iterates on it to one note per window.
func (n *uploadNotes) wasPostedRecently(to moduleapi.ChatRef, url string) bool {
	now := time.Now()
	for k, at := range n.posted {
		if now.Sub(at) >= repeatSilence {
			delete(n.posted, k)
		}
	}
	key := to.Vessel + "|" + to.SessionKey + "|" + url
	if _, seen := n.posted[key]; seen {
		return true
	}
	n.posted[key] = now
	return false
}

func describeBurst(b *uploadBurst) (string, moduleapi.ChatAction) {
	if b.count == 1 {
		return fmt.Sprintf("Uploaded `%s` (%s) to the file dump.", b.names[0], humanBytes(b.size)),
			moduleapi.ChatAction{Kind: actionUpload, URL: b.urls[0], Label: "Open file"}
	}
	where := "the file dump"
	if dir := commonDir(b.names); dir != "" {
		where = fmt.Sprintf("`%s/` in the file dump", dir)
	}
	action := moduleapi.ChatAction{Kind: actionUpload, URL: b.urls[0], Label: "Open first file"}
	if i := shallowestIndex(b.names); i >= 0 {
		action.URL, action.Label = b.urls[i], "Open "+b.names[i]
	}
	return fmt.Sprintf("Uploaded %d files (%s) to %s.", b.count, humanBytes(b.size), where), action
}

// displayName is an object path without its owner segment or staged prefix.
func displayName(objectPath string) string {
	name := strings.TrimPrefix(objectPath, stagedPrefix)
	if _, rest, found := strings.Cut(name, "/"); found {
		name = rest
	}
	return name
}

func commonDir(names []string) string {
	dir := strings.Split(path.Dir(names[0]), "/")
	for _, n := range names[1:] {
		parts := strings.Split(path.Dir(n), "/")
		i := 0
		for i < len(dir) && i < len(parts) && dir[i] == parts[i] {
			i++
		}
		dir = dir[:i]
	}
	if d := strings.Join(dir, "/"); d != "." {
		return d
	}
	return ""
}

// shallowestIndex is the position of the index.html nearest the root, -1 without one.
func shallowestIndex(names []string) int {
	best := -1
	for i, n := range names {
		if path.Base(n) == "index.html" && (best < 0 || strings.Count(n, "/") < strings.Count(names[best], "/")) {
			best = i
		}
	}
	return best
}

// callSessionKey is the chat an upload came from: the header poseidon-api sends, else ?sessionKey.
func callSessionKey(r *http.Request) string {
	if k := strings.TrimSpace(r.Header.Get(sessionHeader)); k != "" {
		return k
	}
	return strings.TrimSpace(r.URL.Query().Get("sessionKey"))
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
