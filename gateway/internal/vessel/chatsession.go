package vessel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"time"

	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/harness"
	"github.com/RapidataAI/poseidon-core/pkg/ids"
)

// A vessel can host several chats at once, each in its own pane (tmux session + working dir) so
// their contexts don't bleed. The vessel's own chat runs in the base pane; every other chat opened
// on it gets a pane named by its chat id. This file opens, forks, rewinds and ends those chats.

// NewChat opens a fresh chat on an existing vessel and returns its id, which also names its pane.
// The chat row created for it must take this id. It does not wake the vessel: the first prompt does.
func (r *Router) NewChat(ctx context.Context, vesselName string) (string, error) {
	id := ids.NewChat(time.Now())
	return id, r.OpenChat(ctx, vesselName, id, id, "")
}

// OpenChat records chat id as running in pane on vesselName, with fork ("" for none) seeding its
// transcript. The chat-session annotation is written first: hooks and modules route replies by it.
func (r *Router) OpenChat(ctx context.Context, vesselName, id, pane, fork string) error {
	if id == "" || pane == "" {
		return fmt.Errorf("open chat %q on %s: a chat opened on a vessel needs an id and a pane of its own", id, vesselName)
	}
	if err := harness.ValidateSessionKey(pane); err != nil {
		return err
	}
	want := chatsession.DashboardChatSpace + "|" + pane
	if err := r.updateAnnotations(ctx, vesselName, func(ann map[string]string) bool {
		if ann[ChatSessionAnnotationPrefix+pane] == want {
			return false
		}
		ann[ChatSessionAnnotationPrefix+pane] = want
		return true
	}); err != nil {
		return err
	}
	return r.updateStatus(ctx, vesselName, func(v *poseidonv1alpha1.Vessel) (bool, error) {
		if c, ok := v.Status.Chats[id]; ok {
			if c.Session != pane || c.End {
				return false, fmt.Errorf("open chat %s on %s: it runs in pane %q or is ending", id, vesselName, c.Session)
			}
			// Already open (a repeated call): only a missing fork is filled in.
			if fork == "" || c.Fork != "" {
				return false, nil
			}
			c.Fork = fork
			v.Status.Chats[id] = c
			return true, nil
		}
		if held, ok := v.ChatOfSession(pane); ok {
			return false, fmt.Errorf("open chat %s on %s: pane %s already runs chat %s", id, vesselName, pane, held)
		}
		v.OpenChat(id, pane)
		if fork != "" {
			v.UpdateChat(id, func(c *poseidonv1alpha1.VesselChat) bool { c.Fork = fork; return true })
		}
		return true, nil
	})
}

func (r *Router) updateAnnotations(ctx context.Context, name string, mutate func(map[string]string) bool) error {
	key := client.ObjectKey{Namespace: r.Namespace, Name: name}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var v poseidonv1alpha1.Vessel
		if err := r.K8s.Get(ctx, key, &v); err != nil {
			return fmt.Errorf("get vessel %s: %w", name, err)
		}
		if v.Annotations == nil {
			v.Annotations = map[string]string{}
		}
		if !mutate(v.Annotations) {
			return nil
		}
		return r.K8s.Update(ctx, &v)
	})
}

// NewForkChat opens a chat on vesselName that starts from the conversation in sourcePane, cut at
// anchor ("" for all of it), before any prompt is enqueued.
func (r *Router) NewForkChat(ctx context.Context, vesselName, sourcePane, anchor string) (string, error) {
	if err := harness.ValidateSessionKey(sourcePane); err != nil {
		return "", err
	}
	id := ids.NewChat(time.Now())
	return id, r.OpenChat(ctx, vesselName, id, id, poseidonv1alpha1.Cut(sourcePane, anchor))
}

// RewindChat records that chat id's agent must restart from anchor ("" = fresh) on its next
// delivery; a new nonce per call ensures each rewind applies once.
func (r *Router) RewindChat(ctx context.Context, vesselName, id, anchor string) error {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return err
	}
	nonce := hex.EncodeToString(b[:])
	return r.updateStatus(ctx, vesselName, func(v *poseidonv1alpha1.Vessel) (bool, error) {
		if _, ok := v.Chat(id); !ok {
			return false, ErrNoChat
		}
		return v.UpdateChat(id, func(c *poseidonv1alpha1.VesselChat) bool {
			c.Rewind = poseidonv1alpha1.Cut(nonce, anchor)
			return true
		}), nil
	})
}

// ChatSessionAnnotationPrefix keys the per-chat reply-routing map a Vessel carries,
// suffixed with the pane and valued "space|thread".
const ChatSessionAnnotationPrefix = chatsession.SessionAnnotationPrefix

// ChatSessionThread resolves a pane back to its originating (space, thread).
func ChatSessionThread(v *poseidonv1alpha1.Vessel, pane string) (space, thread string, ok bool) {
	if v == nil {
		return "", "", false
	}
	return chatsession.SessionPair(v.Annotations, pane)
}

// EndChat tears chat id down without touching the vessel or its other chats: the routing
// annotation goes first, then a running pod's operator kills the pane; a slept pod has none to kill.
// The vessel's own chat ends only with the vessel.
func (r *Router) EndChat(ctx context.Context, vesselName, id string) error {
	var v poseidonv1alpha1.Vessel
	if err := r.K8s.Get(ctx, client.ObjectKey{Namespace: r.Namespace, Name: vesselName}, &v); err != nil {
		return err
	}
	c, ok := v.Status.Chats[id]
	if !ok || id == v.Spec.Chat || c.Session == "" {
		return nil
	}
	annKey := ChatSessionAnnotationPrefix + c.Session
	if err := r.updateAnnotations(ctx, vesselName, func(ann map[string]string) bool {
		if _, ok := ann[annKey]; !ok {
			return false
		}
		delete(ann, annKey)
		return true
	}); err != nil {
		return err
	}
	return r.updateStatus(ctx, vesselName, func(v *poseidonv1alpha1.Vessel) (bool, error) {
		c, ok := v.Status.Chats[id]
		if !ok || c.End {
			return false, nil
		}
		dropPaneWork(&v.Status, c.Session)
		if v.Status.Phase != poseidonv1alpha1.VesselPhaseRunning {
			delete(v.Status.Chats, id)
			return true, nil
		}
		c.End = true
		v.Status.Chats[id] = c
		return true, nil
	})
}

// dropPaneWork removes what is still queued for pane: an ended chat must not wake a pod to recreate it.
func dropPaneWork(s *poseidonv1alpha1.VesselStatus, pane string) {
	s.PendingPrompts = slices.DeleteFunc(s.PendingPrompts, func(p poseidonv1alpha1.QueuedPrompt) bool { return p.SessionKey == pane })
	s.PendingQuestions = slices.DeleteFunc(s.PendingQuestions, func(q poseidonv1alpha1.VesselPendingQuestion) bool { return q.SessionKey == pane })
	s.PendingRetitles = slices.DeleteFunc(s.PendingRetitles, func(q poseidonv1alpha1.QueuedRetitle) bool { return q.SessionKey == pane })
}
