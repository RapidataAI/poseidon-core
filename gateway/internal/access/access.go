// Package access decides who may open a chat or a vessel: its owner, the people it is
// shared with or who posted in it, viewers, and admins. Everyone else gets nothing, not even a read.
package access

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
)

// Grant is what a person may do with a chat or vessel.
type Grant int

const (
	Denied Grant = iota
	// Viewer reads and forks into a vessel of their own; it never prompts or attaches.
	Viewer
	// Collaborator reads, prompts and opens the terminal.
	Collaborator
	// Owner also deletes, reassigns and shares.
	Owner
	// Admin is let in on the admin role alone; every such open is logged.
	Admin
)

// Allowed reports whether the grant lets the person in at all.
func (g Grant) Allowed() bool { return g != Denied }

// Writes reports whether the grant may prompt, attach or change the chat or vessel.
func (g Grant) Writes() bool { return g >= Collaborator }

// Opens reports whether the grant may open a vessel's host: the terminal ("") and the editor
// ("code") need Writes, any other exposed port is a page a viewer may see.
func (g Grant) Opens(exposure string) bool {
	if exposure == "" || exposure == "code" {
		return g.Writes()
	}
	return g.Allowed()
}

// Manages reports whether the grant may delete, reassign or share.
func (g Grant) Manages() bool { return g == Owner || g == Admin }

// Permits answers permission checks (authz.Service); a Checker asks it for moduleapi.PermOpenAnyChat.
type Permits interface {
	Can(ctx context.Context, userID string, p moduleapi.Permission) bool
}

// Checker answers Grant questions.
type Checker struct {
	Chats     *chatstore.Store
	K8s       client.Reader
	Namespace string
	Policy    Permits

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	grant Grant
	at    time.Time
}

// cacheTTL bounds how long a revoked share keeps working against a polling dashboard.
const cacheTTL = 20 * time.Second

// People is the users.id of everyone who may attach to the vessel over SSH: its owner and
// collaborators, no viewer. An admin reaches someone else's vessel through the dashboard instead.
func (c *Checker) People(ctx context.Context, vessel, ownerID string) ([]string, error) {
	ids, err := c.Chats.VesselGranteeIDs(ctx, vessel)
	if err != nil {
		return nil, err
	}
	if ownerID != "" && !slices.Contains(ids, ownerID) {
		ids = append(ids, ownerID)
	}
	return ids, nil
}

// Vessel is userID's grant on the named vessel, from its CR or, once that is gone, its row's owner.
// found is false when neither exists, so the caller can answer its own 404; that is never cached.
func (c *Checker) Vessel(ctx context.Context, userID, name string) (g Grant, found bool, err error) {
	userID = strings.TrimSpace(userID)
	key := "v|" + userID + "|" + name
	if e, ok := c.lookup(key); ok {
		return e.grant, true, nil
	}
	var v poseidonv1alpha1.Vessel
	if err := c.K8s.Get(ctx, client.ObjectKey{Namespace: c.Namespace, Name: name}, &v); err != nil {
		if !kerrors.IsNotFound(err) {
			return Denied, false, err
		}
		owner, ok, err := c.Chats.VesselOwnerID(ctx, name)
		if err != nil || !ok {
			return Denied, false, err
		}
		v.Name, v.Spec.OwnerID = name, owner
	}
	g, err = c.vessel(ctx, userID, &v)
	if err != nil {
		return Denied, true, err
	}
	c.store(key, g)
	return g, true, nil
}

// VesselCR is Vessel for a caller that already holds the CR.
func (c *Checker) VesselCR(ctx context.Context, userID string, v *poseidonv1alpha1.Vessel) (Grant, error) {
	return c.vessel(ctx, strings.TrimSpace(userID), v)
}

func (c *Checker) vessel(ctx context.Context, userID string, v *poseidonv1alpha1.Vessel) (Grant, error) {
	if userID == "" {
		return Denied, nil
	}
	if v.Spec.OwnerID == userID {
		return Owner, nil
	}
	role, err := c.Chats.UserVesselRole(ctx, v.Name, userID)
	if err != nil {
		return Denied, err
	}
	return c.role(ctx, role, userID, "vessel", v.Name), nil
}

// Chat is userID's grant on the chat: its author owns it, a share or a post makes a
// collaborator or viewer, and the owner of the vessel hosting it owns it too.
func (c *Checker) Chat(ctx context.Context, userID string, rec chatstore.ChatRecord) (Grant, error) {
	return c.chatGrant(ctx, userID, rec, false)
}

// ChatFresh is Chat without the cache, for a verb whose effect outlives the grant (a self-share).
func (c *Checker) ChatFresh(ctx context.Context, userID string, rec chatstore.ChatRecord) (Grant, error) {
	return c.chatGrant(ctx, userID, rec, true)
}

// ListedViewers answers, index-aligned, whether each of recs still reads as Viewer for userID, as
// Chat would, in one permission check. recs are listed (never unlisted) chats that userID holds a viewer
// share on and does not own: the host vessel's owner (owners, by vessel name) and whoever opens any chat write.
func (c *Checker) ListedViewers(ctx context.Context, userID string, recs []chatstore.ChatRecord, owners map[string]string) []bool {
	out := make([]bool, len(recs))
	if len(recs) == 0 || c.opensAny(ctx, userID) {
		return out
	}
	for i, rec := range recs {
		g := Viewer
		if host := rec.VesselName(); host != "" && owners[host] == userID {
			g = Owner
		}
		out[i] = g == Viewer
		c.store("c|"+userID+"|"+rec.ID, g)
	}
	return out
}

func (c *Checker) chatGrant(ctx context.Context, userID string, rec chatstore.ChatRecord, fresh bool) (Grant, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return Denied, nil
	}
	if rec.AuthorID == userID {
		return Owner, nil
	}
	key := "c|" + userID + "|" + rec.ID
	if e, ok := c.lookup(key); ok && !fresh {
		return e.grant, nil
	}
	g, err := c.chat(ctx, userID, rec)
	if err != nil {
		return Denied, err
	}
	c.store(key, g)
	return g, nil
}

// StreamGrant is ChatFresh from facts a stream's re-check already read: rec as it is now, userID's
// role on it (UserChatRole) and whether userID is an admin. ok is false when the answer needs the
// parent chain of an unlisted chat, which ChatFresh walks.
func (c *Checker) StreamGrant(ctx context.Context, userID string, rec chatstore.ChatRecord, role string, admin bool) (Grant, bool, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return Denied, true, nil
	}
	if rec.AuthorID == userID {
		return Owner, true, nil
	}
	if owner, err := c.ownsHost(ctx, userID, rec); err != nil || owner {
		return grantIf(owner, Owner), true, err
	}
	if role != chatstore.ShareCollaborator && rec.Unlisted && rec.ParentChatID != "" {
		return Denied, false, nil
	}
	g := c.grantFor(ctx, role, admin && c.Policy != nil, userID, "chat", rec.ID)
	c.store("c|"+userID+"|"+rec.ID, g)
	return g, true, nil
}

func grantIf(ok bool, g Grant) Grant {
	if ok {
		return g
	}
	return Denied
}

// ownsHost reports whether userID owns the vessel hosting rec.
func (c *Checker) ownsHost(ctx context.Context, userID string, rec chatstore.ChatRecord) (bool, error) {
	host := rec.VesselName()
	if host == "" {
		return false, nil
	}
	var v poseidonv1alpha1.Vessel
	err := c.K8s.Get(ctx, client.ObjectKey{Namespace: c.Namespace, Name: host}, &v)
	switch {
	case err == nil:
		return v.Spec.OwnerID == userID, nil
	case kerrors.IsNotFound(err):
		return false, nil
	}
	return false, err
}

func (c *Checker) chat(ctx context.Context, userID string, rec chatstore.ChatRecord) (Grant, error) {
	if owner, err := c.ownsHost(ctx, userID, rec); err != nil || owner {
		return grantIf(owner, Owner), err
	}
	role, err := c.Chats.UserChatRole(ctx, rec.ID, userID)
	if err != nil {
		return Denied, err
	}
	if role != chatstore.ShareCollaborator {
		for parent, err := range c.Chats.AccessAncestors(ctx, rec) {
			if err != nil {
				return Denied, err
			}
			parentRole, err := c.Chats.UserChatRole(ctx, parent.ID, userID)
			if err != nil {
				return Denied, err
			}
			if parentRole == chatstore.ShareCollaborator {
				role = parentRole
				break
			}
			if role == "" && parentRole == chatstore.ShareViewer {
				role = parentRole
			}
		}
	}
	return c.role(ctx, role, userID, "chat", rec.ID), nil
}

// role turns a chatstore role into a grant; holding core.open-any-chat outranks a share. A failed role lookup
// counts as not holding it, so the share's grant is cached like any other.
func (c *Checker) role(ctx context.Context, role, userID, kind, id string) Grant {
	return c.grantFor(ctx, role, c.opensAny(ctx, userID), userID, kind, id)
}

func (c *Checker) opensAny(ctx context.Context, userID string) bool {
	return c.Policy != nil && c.Policy.Can(ctx, userID, moduleapi.PermOpenAnyChat)
}

// grantFor turns a chatstore role into a grant; admin (opening any chat) outranks a share.
func (c *Checker) grantFor(ctx context.Context, role string, admin bool, userID, kind, id string) Grant {
	switch {
	case admin:
		slog.InfoContext(ctx, "access: admin opened another person's "+kind, "user", userID, kind, id)
		return Admin
	case role == chatstore.ShareCollaborator:
		return Collaborator
	case role == chatstore.ShareViewer:
		return Viewer
	}
	return Denied
}

func (c *Checker) lookup(key string) (cached, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.cache[key]
	if !ok || time.Since(e.at) > cacheTTL {
		return cached{}, false
	}
	return e, true
}

func (c *Checker) store(key string, g Grant) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cache == nil || len(c.cache) > 10_000 {
		c.cache = map[string]cached{}
	}
	c.cache[key] = cached{grant: g, at: time.Now()}
}
