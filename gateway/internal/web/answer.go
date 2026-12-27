package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// answerRequest is the body for POST /api/sessions/{id}/answer: the user's reply
// to a pending AskUserQuestion the agent posed (recorded by /agent/question).
type answerRequest struct {
	// QuestionID is the status.pendingQuestions entry being answered.
	QuestionID string `json:"questionId"`
	// Responses[i] answers questions[i]: the chosen option labels (one for a
	// single-select) plus optional free text for an "other" answer.
	Responses []answerResponse `json:"responses"`
}

type answerResponse struct {
	Selected []string `json:"selected,omitempty"`
	Other    string   `json:"other,omitempty"`
}

// handleAnswer delivers the user's answer to a pending AskUserQuestion back into
// the (possibly sleeping) cli vessel. It removes the pending question from status
// and enqueues the formatted answer as a follow-up prompt via the same
// EnqueuePrompt path chat follow-ups use — which wakes a slept pod and lets the
// resumed agent session pick the answer up as its next user turn.
// No process was ever blocked waiting, so this is just a prompt with a template.
func (h *sessionsHandler) handleAnswer(w http.ResponseWriter, r *http.Request, name string) {
	ctx := r.Context()
	if h.router == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "chat_unavailable", "chat is not available in this deployment")
		return
	}

	var req answerRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if strings.TrimSpace(req.QuestionID) == "" {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "questionId is required")
		return
	}

	v, ok := h.loadChatVessel(ctx, w, name)
	if !ok {
		return
	}
	v, ok = h.ensureOwnerCredentials(ctx, w, r, v, false)
	if !ok {
		return
	}

	// Resolve the pending question. A missing id means it was already answered (or
	// the turn moved on) — surface that rather than enqueuing an orphan answer.
	var pq *poseidonv1alpha1.VesselPendingQuestion
	for i := range v.Status.PendingQuestions {
		if v.Status.PendingQuestions[i].ID == req.QuestionID {
			pq = &v.Status.PendingQuestions[i]
			break
		}
	}
	if pq == nil {
		writeJSONError(w, http.StatusConflict, "already_answered", "this question is no longer pending")
		return
	}

	delivered := formatAnswer(pq, req.Responses)

	// The pane the agent asked from decides which chat gets the answer, whatever the client sent.
	pane := strings.TrimSpace(pq.SessionKey)
	chat, ok := v.ChatOfSession(pane)
	if !ok {
		writeNoChat(w)
		return
	}

	// A relayed TUI dialog is answered in the pane, not by prompt: the process is
	// blocked on the dialog and will not read a queued message until it clears.
	// Resolve the click back to the option's index in the captured order.
	dialogIndex := int32(-1)
	if pq.Dialog {
		dialogIndex = selectedDialogIndex(pq, req.Responses)
		if dialogIndex < 0 {
			writeJSONError(w, http.StatusBadRequest, "bad_request", "answer does not match any option of this dialog")
			return
		}
	}

	var err error
	if dialogIndex >= 0 {
		// A dialog's pick is a keystroke, not a queued prompt, so it can't share the question's write.
		if err = h.removeDialogQuestion(ctx, name, req.QuestionID, chat); err == nil {
			err = h.router.SelectChatOption(ctx, name, chat, dialogIndex)
		}
	} else {
		err = h.router.EnqueueAnswer(ctx, name, chat, req.QuestionID, delivered)
	}
	if err != nil {
		switch {
		case errors.Is(err, vessel.ErrQuestionGone):
			writeJSONError(w, http.StatusConflict, "already_answered", "this question is no longer pending")
		case errors.Is(err, vessel.ErrNoChat):
			writeNoChat(w)
		case errors.Is(err, vessel.ErrCredentialsRequired):
			writeJSONError(w, http.StatusConflict, "owner_credentials_required", err.Error())
		default:
			slog.ErrorContext(ctx, "answer: deliver failed", "name", name, "chat", chat, "error", err)
			http.Error(w, "failed to deliver answer", http.StatusInternalServerError)
		}
		return
	}

	// Show the user's answer in the transcript as their turn (the delivered text is
	// the human-readable summary, not a path-laden prompt).
	if source, chatKey, _, _, err := h.resolveTurnChat(ctx, v, pane); err != nil {
		slog.WarnContext(ctx, "answer: chat lookup failed", "name", name, "error", err)
	} else {
		h.recordChatPrompt(ctx, r, source, chatKey, name, delivered, nil)
	}

	slog.InfoContext(ctx, "answer: delivered", "name", name, "chat", chat, "id", req.QuestionID)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(map[string]bool{"queued": true})
}

// removeDialogQuestion drops an answered relayed dialog from status.pendingQuestions and flips
// the chat back to busy: a dialog has no hook to do it (the turn never ended, so no
// UserPromptSubmit fires). Conflict-retried: the activity hook patches the same status.
func (h *sessionsHandler) removeDialogQuestion(ctx context.Context, name, id, chat string) error {
	key := client.ObjectKey{Namespace: h.namespace, Name: name}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur poseidonv1alpha1.Vessel
		if err := h.k8s.Get(ctx, key, &cur); err != nil {
			return err
		}
		if vesselspec.ReassignBlocked(&cur) {
			return vessel.ErrCredentialsRequired
		}
		patched := cur.DeepCopy()
		kept := patched.Status.PendingQuestions[:0]
		for _, pq := range patched.Status.PendingQuestions {
			if pq.ID != id {
				kept = append(kept, pq)
			}
		}
		patched.Status.PendingQuestions = kept
		now := metav1.Now()
		patched.SetActivity(chat, poseidonv1alpha1.VesselActivityBusy, now)
		patched.Status.LastActivityTime = &now
		return h.k8s.Status().Patch(ctx, patched, client.MergeFromWithOptions(&cur, client.MergeFromWithOptimisticLock{}))
	})
}

// selectedDialogIndex resolves the user's click on a relayed dialog back to the
// 0-based option index the operator will arrow to. The relay captures options in
// pane order and the chat echoes the labels back verbatim, so a label match is
// the whole mapping; -1 means nothing matched and the answer is rejected rather
// than guessed at, because a wrong index picks a different dialog option.
func selectedDialogIndex(pq *poseidonv1alpha1.VesselPendingQuestion, responses []answerResponse) int32 {
	if len(pq.Questions) == 0 || len(responses) == 0 {
		return -1
	}
	for _, sel := range responses[0].Selected {
		sel = strings.TrimSpace(sel)
		if sel == "" {
			continue
		}
		for i, opt := range pq.Questions[0].Options {
			if strings.TrimSpace(opt.Label) == sel {
				return int32(i)
			}
		}
	}
	return -1
}

// formatAnswer renders the user's selections into a follow-up prompt the agent
// reads as the answer to the question it posed. Mirrors what the native
// AskUserQuestion tool result would have conveyed (the chosen labels), with the
// question text echoed so the resumed session has the context inline.
func formatAnswer(pq *poseidonv1alpha1.VesselPendingQuestion, responses []answerResponse) string {
	var b strings.Builder
	b.WriteString("[Dashboard answer to your question")
	if len(pq.Questions) > 1 {
		b.WriteString("s")
	}
	b.WriteString("]\n")
	for i, q := range pq.Questions {
		var resp answerResponse
		if i < len(responses) {
			resp = responses[i]
		}
		label := strings.TrimSpace(q.Header)
		if label == "" {
			label = strings.TrimSpace(q.Question)
		}
		parts := make([]string, 0, len(resp.Selected)+1)
		for _, s := range resp.Selected {
			if s = strings.TrimSpace(s); s != "" {
				parts = append(parts, s)
			}
		}
		answer := strings.Join(parts, ", ")
		if other := strings.TrimSpace(resp.Other); other != "" && answer != "" {
			answer += " — note: " + other
		} else if other != "" {
			answer = other
		}
		if answer == "" {
			answer = "(no selection)"
		}
		fmt.Fprintf(&b, "- %s → %s\n", label, answer)
	}
	return strings.TrimRight(b.String(), "\n")
}
