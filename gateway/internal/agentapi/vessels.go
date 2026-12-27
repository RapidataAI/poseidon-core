package agentapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// VesselsHandler lists the calling vessel's owner's vessels via GET /agent/vessels; vessels have no
// Kubernetes read of their own, so this is the only way an agent sees its owner's sessions.
type VesselsHandler struct {
	Router *vessel.Router
	Chats  vesselChats
}

// vesselChats answers chats=1 from the chats table, so chats on deleted vessels list too.
type vesselChats interface {
	OwnChatsBetween(ctx context.Context, userID string, since, until time.Time, byActivity bool,
		limit, offset int32) ([]chatstore.ChatSummary, error)
}

// ChatRow is one of the owner's own chats in the /agent/vessels?chats=1 answer; an untitled chat takes its
// first message's first line, current marks the chat making the call, and status "archived" one the owner deleted.
type ChatRow struct {
	ID           string    `json:"id"`
	Vessel       string    `json:"vessel"`
	Title        string    `json:"title"`
	Created      time.Time `json:"created"`
	LastActivity time.Time `json:"lastActivity"`
	Status       string    `json:"status"`
	Current      bool      `json:"current"`
	// PRs are every pull request the chat's vessel opened, so chats sharing a vessel repeat them.
	PRs []chatstore.VesselPR `json:"prs"`
}

const maxChatsPage = 1000

// VesselRow is one vessel in the /agent/vessels answer; prompt is the first line, at most 200 runes.
type VesselRow struct {
	Name    string    `json:"name"`
	Created time.Time `json:"created"`
	Phase   string    `json:"phase"`
	Summary string    `json:"summary"`
	Prompt  string    `json:"prompt"`
	URL     string    `json:"url"`
	Parent  string    `json:"parent"`
}

// HandleList answers the owner's live vessels, oldest first, narrowed by since/until (RFC 3339, creation,
// until exclusive), parent=self and self=1. chats=1 answers every chat instead, active=1 windowing on activity.
func (h *VesselsHandler) HandleList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	caller := VesselFromContext(r.Context())
	if caller == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	q := r.URL.Query()
	since, until, err := parseWindow(q)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	parent := q.Get("parent")
	if parent != "" && parent != "self" {
		http.Error(w, "parent must be self", http.StatusBadRequest)
		return
	}
	onlySelf := q.Get("self") == "1" || q.Get("self") == "true"
	chats := q.Get("chats") == "1" || q.Get("chats") == "true"
	active := q.Get("active") == "1" || q.Get("active") == "true"
	if chats && (onlySelf || parent != "") || active && !chats {
		http.Error(w, "chats=1 takes since, until, active, limit and offset only; active=1 needs chats=1",
			http.StatusBadRequest)
		return
	}

	ownerID := caller.Spec.OwnerID
	if ownerID == "" {
		http.Error(w, "this vessel has no owner", http.StatusForbidden)
		return
	}
	// A collaborator drives this vessel's agent too, and must not see its owner's other sessions
	// unless allowed by shared-vessel policy; itself and its own fleet are what they already work on.
	if !onlySelf && parent == "" {
		if !SharedPolicyFromContext(r.Context()).Allowed(sharedpolicy.CapOtherSessions) {
			http.Error(w, "this vessel is shared with another person, and listing its owner's other sessions "+
				"is disabled by its shared-vessel policy",
				http.StatusForbidden)
			return
		}
	}
	if chats {
		if h.Chats == nil {
			http.Error(w, "cannot list chats: no chat store", http.StatusServiceUnavailable)
			return
		}
		h.listChats(w, r, caller, since, until, active)
		return
	}
	var list poseidonv1alpha1.VesselList
	if err := h.Router.K8s.List(r.Context(), &list, client.InNamespace(h.Router.Namespace)); err != nil {
		slog.ErrorContext(r.Context(), "agent vessels: list failed", "caller", caller.Name, "err", err)
		http.Error(w, "list vessels failed", http.StatusInternalServerError)
		return
	}
	var owned []*poseidonv1alpha1.Vessel
	var names []string
	for i := range list.Items {
		v := &list.Items[i]
		created := v.ReadCreationTime()
		switch {
		case ownerID != v.Spec.OwnerID,
			onlySelf && v.Name != caller.Name,
			!since.IsZero() && created.Before(since),
			!until.IsZero() && !created.Before(until):
			continue
		}
		owned, names = append(owned, v), append(names, v.Name)
	}
	lineage, _ := h.Router.Items.Lineages(r.Context(), names)
	rows := []VesselRow{}
	for _, v := range owned {
		parentOf := lineage[v.Name].Parent
		if parent == "self" && parentOf != caller.Name {
			continue
		}
		prompt, _, _ := strings.Cut(v.Spec.Prompt, "\n")
		if rs := []rune(prompt); len(rs) > 200 {
			prompt = string(rs[:200])
		}
		rows = append(rows, VesselRow{
			Name: v.Name, Created: v.ReadCreationTime(), Phase: string(v.Status.Phase), Summary: v.Status.Summary,
			Prompt: prompt, URL: v.Status.URL, Parent: parentOf,
		})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Created.Before(rows[j].Created) })
	writeJSON(w, http.StatusOK, rows)
}

func parseWindow(q url.Values) (since, until time.Time, err error) {
	for _, p := range []struct {
		key string
		at  *time.Time
	}{{"since", &since}, {"until", &until}} {
		if s := q.Get(p.key); s != "" {
			if *p.at, err = time.Parse(time.RFC3339, s); err != nil {
				return time.Time{}, time.Time{}, errors.New(p.key + " must be RFC 3339")
			}
		}
	}
	return since, until, nil
}

func (h *VesselsHandler) listChats(w http.ResponseWriter, r *http.Request, caller *poseidonv1alpha1.Vessel,
	since, until time.Time, byActivity bool) {
	ownerID := caller.Spec.OwnerID
	q := r.URL.Query()
	page := map[string]int64{"limit": 200, "offset": 0}
	for key := range page {
		if s := q.Get(key); s != "" {
			n, err := strconv.ParseInt(s, 10, 32)
			if err != nil || n < 0 || (key == "limit" && (n == 0 || n > maxChatsPage)) {
				http.Error(w, key+" must be a whole number (limit 1-"+strconv.Itoa(maxChatsPage)+")", http.StatusBadRequest)
				return
			}
			page[key] = n
		}
	}
	list, err := h.Chats.OwnChatsBetween(r.Context(), ownerID, since, until, byActivity,
		int32(page["limit"]), int32(page["offset"]))
	if err != nil {
		slog.ErrorContext(r.Context(), "agent vessels: list chats failed", "owner", ownerID, "err", err)
		http.Error(w, "list chats failed", http.StatusInternalServerError)
		return
	}
	current, _ := caller.ChatOfSession(strings.TrimSpace(r.Header.Get(SessionHeader)))
	rows := make([]ChatRow, len(list))
	for i, c := range list {
		title := c.Title
		if title == "" {
			title = chatstore.Label(c.Preview)
		}
		rows[i] = ChatRow{ID: c.ID, Vessel: c.Vessel, Title: title, Created: c.CreatedAt, LastActivity: c.LastMessageAt,
			Status: c.Status, Current: c.ID == current, PRs: c.PRs}
		if rows[i].PRs == nil {
			rows[i].PRs = []chatstore.VesselPR{}
		}
	}
	writeJSON(w, http.StatusOK, rows)
}
