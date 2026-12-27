package splits

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// maxForwardedMessage caps a single forwarded message. Generous for a revised
// requirement or a design clarification, tight enough that a runaway prompt
// can't be pasted into another vessel's session.
const maxForwardedMessage = 8000

// parentTarget is the sentinel a child passes as "target" to message its
// immediate parent without having to discover the parent's generated vessel
// name. A child always has exactly one parent, so it's unambiguous.
const parentTarget = "parent"

// relayToChildOpening / relayToParentOpening open the framed prompts injected into a
// target session; the parent and child relays recognise their echo by them, because the
// attributed copy is what Inject records in the recipient's chat (relayed).
const (
	relayToChildOpening  = "An updated requirement just arrived from the parent task that delegated this work to you. "
	relayToParentOpening = "An update just arrived from "
	relayToPeerOpening   = "A message just arrived from another chat of your owner, "
)

// relayParent and relayChild name the prompts sent down to a child and up to a parent: their
// relays, delivery sources and chat origins.
const (
	relayParent = "parent"
	relayChild  = "child"
	relayPeer   = "peer"
)

// sessionHeader names the calling chat on an agent request; "" is the vessel's own chat.
const sessionHeader = "X-Poseidon-Session"

func isParentEcho(text string) bool { return strings.HasPrefix(text, relayToChildOpening) }
func isChildEcho(text string) bool  { return strings.HasPrefix(text, relayToParentOpening) }
func isPeerEcho(text string) bool   { return strings.HasPrefix(text, relayToPeerOpening) }

// MessageHandler moves a short message one level along a vessel's own lineage —
// **down** to a direct child or **up** to its immediate parent — or across to a chat
// of the same owner outside the caller's feature tree, injecting it
// into that vessel's running (or sleeping) agent session instead of spawning a
// fresh node. It closes both gaps in the feature tree's coordination:
//
//   - down: a conductor pushes a changed requirement or design clarification to
//     a child already in flight, so a scope change doesn't force a redundant new
//     child.
//   - up: a child reports a blocker, a question, or a discovery that affects
//     siblings or the overall design back to the parent that delegated the work,
//     so changing requirements can be negotiated rather than guessed at.
//
// Authorization is the same per-Vessel bearer the other callbacks use plus a
// lineage check on the *authenticated* caller in the split tables (which the
// agent can't forge): the target must be a direct child of the caller or the
// caller's own parent. A vessel can only reach one level in either direction — relaying
// deeper is each intermediate node's own job, which keeps ownership of a node's
// context with its immediate neighbours. A chat in another tree is reachable only when
// both it and its vessel belong to the caller's owner.
type MessageHandler struct {
	store   *Store
	work    moduleapi.WorkPoint
	chats   moduleapi.ChatPoint
	authors moduleapi.ChatAuthors
	vessel  func(ctx context.Context, name string) (*poseidonv1alpha1.Vessel, error)
}

// MessageRequest is the JSON body: which vessel to message and what to send.
// Target is a direct-child vessel name, the parent's vessel name, the literal
// "parent" sentinel, or a chat id / vessel name of the owner's outside this tree.
type MessageRequest struct {
	Target  string `json:"target"`  // direct child, parent, "parent", or an owner's chat
	Message string `json:"message"` // the requirement change / question / update
}

func (h *MessageHandler) HandleMessage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	viewer, _ := moduleapi.ViewerFromContext(r.Context())
	caller := viewer.Vessel
	if caller == "" {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}

	var req MessageRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSplitBodyBytes)).Decode(&req); err != nil {
		if _, tooBig := errors.AsType[*http.MaxBytesError](err); tooBig {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	target := strings.TrimSpace(req.Target)
	msg := strings.TrimSpace(req.Message)
	if target == "" || msg == "" {
		http.Error(w, "target and a non-empty message are required", http.StatusBadRequest)
		return
	}
	if len(msg) > maxForwardedMessage {
		http.Error(w, fmt.Sprintf("message too long (%d chars); max %d. "+
			"Shorten it, or share long content as a file and send its link", len(msg), maxForwardedMessage),
			http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	parents, err := h.store.Parents(ctx, []string{caller})
	if err != nil {
		slog.WarnContext(ctx, "message: read the caller's parent failed", "vessel", caller, "err", err)
		http.Error(w, "failed to verify lineage", http.StatusInternalServerError)
		return
	}
	parent := parents[caller]

	// Resolve the "parent" sentinel to the caller's actual parent vessel before
	// any lineage comparison. A root vessel has no parent to message.
	if target == parentTarget {
		if parent == "" {
			http.Error(w, `target "parent" but the calling vessel has no parent (it is a feature root)`, http.StatusBadRequest)
			return
		}
		target = parent
	}
	if target == caller {
		http.Error(w, "a vessel cannot message itself", http.StatusBadRequest)
		return
	}

	// Direction is decided by the caller's own (trusted) lineage. Upward first:
	// a node's parentRef is set server-side at spawn, so this needs no extra
	// authz beyond the equality check.
	if target == parent {
		h.forwardToParent(ctx, w, viewer, target, msg)
		return
	}
	isChild, err := h.store.IsChild(ctx, caller, target)
	if err != nil {
		slog.WarnContext(ctx, "message: list children failed", "vessel", caller, "err", err)
		http.Error(w, "failed to verify lineage", http.StatusInternalServerError)
		return
	}
	if isChild {
		h.forwardToChild(ctx, w, viewer, target, msg)
		return
	}
	h.forwardToPeer(ctx, w, viewer, r.Header.Get(sessionHeader), target, msg)
}

// forwardToChild pushes a parent's update down into one of its direct children
// and re-activates that child so the rolled-up state stays honest.
func (h *MessageHandler) forwardToChild(
	ctx context.Context, w http.ResponseWriter, viewer moduleapi.Viewer, target, msg string,
) {
	caller := viewer.Vessel
	child, err := h.vessel(ctx, target)
	if err != nil {
		slog.WarnContext(ctx, "message: get child failed", "vessel", caller, "child", target, "err", err)
		http.Error(w, "failed to verify lineage", http.StatusInternalServerError)
		return
	}
	if child == nil {
		http.Error(w, fmt.Sprintf("child %q no longer exists", target), http.StatusGone)
		return
	}

	// Deliver: the prompt wakes the child (if asleep) and queues the forwarded
	// requirement for the operator to inject into its agent session, tagged
	// "parent" in the delivery logs alongside "chat"/"review".
	if err := h.chats.Inject(ctx, moduleapi.ChatRef{Vessel: target}, relayParent, buildForwardedRequirementPrompt(msg),
		relayed(relayParent, caller, msg, viewer.SharedPolicy.Shared())); err != nil {
		slog.WarnContext(ctx, "message: enqueue failed", "from", caller, "to", target, "err", err)
		http.Error(w, "failed to deliver message", http.StatusInternalServerError)
		return
	}

	// Re-activating a child that had already reached review/done leaves its rolled-up
	// state stale, so flip it back to building — it has fresh work to reconcile; the
	// change rolls its parent up too.
	if _, err := h.work.Track(ctx, target); err != nil {
		slog.WarnContext(ctx, "message: tracking the child failed", "vessel", target, "err", err)
	}
	if err := h.work.SetState(ctx, target, string(moduleapi.WorkBuilding), false); err != nil {
		slog.WarnContext(ctx, "message: re-activating the child failed", "vessel", target, "err", err)
	}

	slog.InfoContext(ctx, "message: forwarded requirement to child", "from", caller, "to", target)
	w.WriteHeader(http.StatusNoContent)
}

// forwardToParent pushes a child's update up to the parent that delegated its
// work. Unlike the downward path it doesn't touch work-state: a conductor's
// state is a roll-up of its children and is recomputed from their transitions,
// so forcing it here would be both wrong and immediately overwritten. Waking the
// parent (EnqueuePrompt stamps LastActivityTime) is enough to get the update in
// front of it.
func (h *MessageHandler) forwardToParent(
	ctx context.Context, w http.ResponseWriter, viewer moduleapi.Viewer, parentName, msg string,
) {
	caller := viewer.Vessel
	parent, err := h.vessel(ctx, parentName)
	if err != nil {
		slog.WarnContext(ctx, "message: get parent failed", "vessel", caller, "parent", parentName, "err", err)
		http.Error(w, "failed to resolve parent", http.StatusInternalServerError)
		return
	}
	if parent == nil {
		http.Error(w, fmt.Sprintf("parent %q no longer exists", parentName), http.StatusGone)
		return
	}

	to, prompt := moduleapi.ChatRef{Vessel: parentName}, buildChildUpdatePrompt(caller, msg)
	shown := relayed(relayChild, caller, msg, viewer.SharedPolicy.Shared())
	if err := h.chats.Inject(ctx, to, relayChild, prompt, shown); err != nil {
		slog.WarnContext(ctx, "message: enqueue to parent failed", "from", caller, "to", parentName, "err", err)
		http.Error(w, "failed to deliver message", http.StatusInternalServerError)
		return
	}

	slog.InfoContext(ctx, "message: forwarded update to parent", "from", caller, "to", parentName)
	w.WriteHeader(http.StatusNoContent)
}

// forwardToPeer delivers to a chat of the caller's owner in another feature tree, tagged with
// the sending chat so the receiver can read its transcript and answer it.
func (h *MessageHandler) forwardToPeer(ctx context.Context, w http.ResponseWriter, viewer moduleapi.Viewer, sessionKey,
	target, msg string) {
	caller := viewer.Vessel
	refuse := func(why string) {
		http.Error(w, fmt.Sprintf("%q is neither a direct child nor the parent of the calling vessel, nor %s", target, why),
			http.StatusForbidden)
	}
	owner := viewer.VesselOwnerID
	info, err := h.authors.Chat(ctx, target)
	switch {
	case errors.Is(err, moduleapi.ErrNoChat):
		refuse("a chat of the calling vessel's owner")
		return
	case err != nil:
		slog.WarnContext(ctx, "message: resolve target chat failed", "vessel", caller, "target", target, "err", err)
		http.Error(w, "failed to resolve target chat", http.StatusInternalServerError)
		return
	}
	if owner == "" || info.Vessel == "" || info.AuthorID != owner {
		refuse("a chat of the calling vessel's owner")
		return
	}
	if info.Vessel == caller {
		http.Error(w, "a vessel cannot message its own chats", http.StatusBadRequest)
		return
	}
	host, err := h.vessel(ctx, info.Vessel)
	if err != nil {
		slog.WarnContext(ctx, "message: get target vessel failed", "vessel", caller, "target", info.Vessel, "err", err)
		http.Error(w, "failed to resolve target chat", http.StatusInternalServerError)
		return
	}
	if host == nil {
		http.Error(w, fmt.Sprintf("the vessel of chat %q no longer exists", target), http.StatusGone)
		return
	}
	if host.Spec.OwnerID != owner {
		refuse("a chat of the calling vessel's owner")
		return
	}
	lineages, err := h.store.Lineages(ctx, []string{caller, info.Vessel})
	if err != nil {
		slog.WarnContext(ctx, "message: read lineages failed", "vessel", caller, "target", info.Vessel, "err", err)
		http.Error(w, "failed to verify lineage", http.StatusInternalServerError)
		return
	}
	if cmp.Or(lineages[caller].Feature, caller) == cmp.Or(lineages[info.Vessel].Feature, info.Vessel) {
		refuse("outside the calling vessel's feature tree (relay through your parent or child)")
		return
	}

	from := h.senderChat(ctx, caller, sessionKey)
	to := moduleapi.ChatRef{Vessel: info.Vessel, SessionKey: info.SessionKey}
	shown := relayed(relayPeer, from, msg, viewer.SharedPolicy.Shared())
	if err := h.chats.Inject(ctx, to, relayPeer, buildPeerPrompt(from, msg), shown); err != nil {
		slog.WarnContext(ctx, "message: enqueue to peer failed", "from", from, "to", target, "err", err)
		http.Error(w, "failed to deliver message", http.StatusInternalServerError)
		return
	}
	slog.InfoContext(ctx, "message: forwarded to a chat of the same owner", "from", from, "to", target)
	w.WriteHeader(http.StatusNoContent)
}

// senderChat is the id that addresses the calling chat: the vessel name for its own chat, else
// its chat id; both resolve on /agent/session/{id}/transcript and as a /agent/message target.
func (h *MessageHandler) senderChat(ctx context.Context, caller, sessionKey string) string {
	if sessionKey = strings.TrimSpace(sessionKey); sessionKey == "" {
		return caller
	}
	id, err := h.authors.ChatID(ctx, caller, sessionKey)
	if err != nil || id == "" {
		return caller
	}
	return id
}

// relayed shows msg in the recipient's chat as said by the sending vessel or chat, in its role origin.
func relayed(origin, sender, msg string, shared bool) moduleapi.Shown {
	return moduleapi.Said(moduleapi.Turn{
		Origin: origin, From: moduleapi.Person{Name: sender}, Text: msg, SharedRelay: shared,
	})
}

// buildForwardedRequirementPrompt frames the forwarded text so the child knows
// it is an authoritative update from the parent that delegated the work — a
// changed or clarified requirement to fold into its in-flight work, not a fresh
// task. It must reconcile this against what it has already built rather than
// starting over.
func buildForwardedRequirementPrompt(msg string) string {
	var b strings.Builder
	b.WriteString(relayToChildOpening)
	b.WriteString("Treat it as authoritative and fold it into what you are building: reconcile it with the work ")
	b.WriteString("you have already done — amend your open PR, push a follow-up commit, or adjust course as needed — ")
	b.WriteString("rather than starting from scratch. If it conflicts with something you have already shipped, say so ")
	b.WriteString("on the PR.\n\n")
	b.WriteString("Update from the parent:\n")
	b.WriteString(msg)
	b.WriteString("\n")
	return b.String()
}

// buildPeerPrompt frames a message from another chat of the same owner: context to weigh, not
// an order, with where to read the sender's conversation and how to answer it.
func buildPeerPrompt(from, msg string) string {
	var b strings.Builder
	b.WriteString(relayToPeerOpening)
	b.WriteString(from)
	b.WriteString(". It works on its own task in another feature tree; take this as information or a request ")
	b.WriteString("to weigh against your own task, not as a change of scope your owner made. For its context, read ")
	b.WriteString("its conversation with GET /agent/session/")
	b.WriteString(from)
	b.WriteString("/transcript; to answer, POST /agent/message with \"target\": \"")
	b.WriteString(from)
	b.WriteString("\".\n\nMessage from ")
	b.WriteString(from)
	b.WriteString(":\n")
	b.WriteString(msg)
	b.WriteString("\n")
	return b.String()
}

// buildChildUpdatePrompt frames an update coming *up* from a child so the parent
// (the conductor that delegated the work) knows it's a coordination signal from
// one of its subtasks — a question, a blocker, or a discovery that may affect
// sibling tasks or the overall design — and that it owns the decision of how to
// act: answer or unblock the child by messaging it back, forward the implication
// to affected siblings, escalate to a human (if the org pack offers a way), or fold it into
// its own plan.
func buildChildUpdatePrompt(childName, msg string) string {
	var b strings.Builder
	b.WriteString(relayToParentOpening)
	b.WriteString(childName)
	b.WriteString(", a child task you delegated work to as part of this feature. ")
	b.WriteString("It may be a question it needs you to answer, a blocker, or something it discovered that affects ")
	b.WriteString("sibling tasks or the overall design. Decide how to act on it: answer or unblock the child by ")
	b.WriteString("messaging it back (POST /agent/message with that child as the target), forward the implication to ")
	b.WriteString("affected siblings, escalate to a human if it's a decision you can't make and your org pack provides ")
	b.WriteString("a way to ask the person who knows, or ")
	b.WriteString("fold it into your own coordination.\n\n")
	b.WriteString("Update from ")
	b.WriteString(childName)
	b.WriteString(":\n")
	b.WriteString(msg)
	b.WriteString("\n")
	return b.String()
}
