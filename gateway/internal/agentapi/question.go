package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
)

// Caps so a runaway agent can't bloat the Vessel status (and etcd) with a wall of
// question text — same spirit as notify.go's maxNotifyReason.
const (
	maxQuestionsPerAsk = 8
	maxOptionsPerQ     = 16
	maxQuestionText    = 2 * 1024
	maxOptionText      = 512
	maxPreviewText     = 4 * 1024
	maxPreviewsPerAsk  = 16 * 1024
)

// QuestionHandler records an AskUserQuestion the agent posed so the dashboard can
// render it as answerable buttons. It is driven by the PreToolUse intercept hook
// (vessel/poseidon-question-hook.sh) on dashboardQuestions vessels: the hook reads
// the tool input, POSTs it here, and denies the tool so the agent ends its turn —
// the answer comes back later as a follow-up prompt that wakes the pod (see the
// /api/sessions/{id}/answer web handler). This handler owns those vessels' waiting transition.
//
// Deterministic like the other agent hooks: the harness fires PreToolUse, so the
// signal never depends on the model announcing it. Best-effort — the pod-side hook
// denies the tool regardless of whether this write succeeds.
type QuestionHandler struct {
	Router *vessel.Router
	// Activity tells the turn-end hooks a new question waits on the chat's person; nil tells nobody.
	Activity *ActivityStore
}

// QuestionRequest is the JSON body the intercept hook POSTs. Questions mirrors the
// AskUserQuestion tool input verbatim (question/header/multiSelect/options), so a
// captured question loses nothing. SessionKey scopes it to one chat in a multi-session vessel,
// exactly as in ActivityRequest/NotifyRequest; empty for a single-session vessel.
type QuestionRequest struct {
	Questions  []poseidonv1alpha1.VesselQuestion `json:"questions"`
	SessionKey string                            `json:"sessionKey,omitempty"`
	// Dialog marks a question the relay hook read off a modal TUI dialog the pane
	// is blocked on, rather than one the agent asked through a tool.
	Dialog bool `json:"dialog,omitempty"`
}

type questionResponse struct {
	ID string `json:"id"`
}

// HandleQuestion implements POST /agent/question.
func (h *QuestionHandler) HandleQuestion(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	v := VesselFromContext(r.Context())
	if v == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}

	var req QuestionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json body: "+err.Error(), http.StatusBadRequest)
		return
	}
	questions := sanitizeQuestions(req.Questions)
	if len(questions) == 0 {
		http.Error(w, "at least one non-empty question is required", http.StatusBadRequest)
		return
	}
	sessionKey := strings.TrimSpace(req.SessionKey)
	if sessionKey != "" {
		if _, ok := dashboardSessionKey(r.Context(), v, sessionKey); !ok {
			http.Error(w, "unknown sessionKey for this vessel", http.StatusBadRequest)
			return
		}
	}

	id, asked, err := h.record(r.Context(), v.Name, sessionKey, questions, req.Dialog)
	if errors.Is(err, errNoChatInPane) {
		http.Error(w, "no chat runs in this pane", http.StatusConflict)
		return
	}
	if err != nil {
		slog.WarnContext(r.Context(), "question: record failed", "vessel", v.Name, "err", err)
		http.Error(w, "failed to record question", http.StatusInternalServerError)
		return
	}
	if asked && h.Activity != nil {
		h.Activity.markChatUnread(r.Context(), v, sessionKey)
		h.Activity.endTurn(r.Context(), v, sessionKey, true)
	}
	slog.InfoContext(r.Context(), "question: recorded", "vessel", v.Name, "session", sessionKey, "id", id, "questions", len(questions), "dialog", req.Dialog)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(questionResponse{ID: id})
}

// record appends the pending question to the vessel status and flips the (per-
// session) activity to waiting with the first question as the reason — the same
// fields the notify+activity hooks set for a TUI question, so the existing waiting
// UI keeps working as a fallback. Conflict-retried because the activity hook
// patches the same status subresource. Idempotent on re-ask: an identical pending
// question for the same session returns the existing id instead of stacking a
// duplicate, which keeps a model that re-calls a denied AskUserQuestion harmless.
// asked is false for a re-ask, which turn-end hooks already heard.
func (h *QuestionHandler) record(ctx context.Context, vesselName, sessionKey string, questions []poseidonv1alpha1.VesselQuestion, dialog bool) (id string, asked bool, err error) {
	key := client.ObjectKey{Namespace: h.Router.Namespace, Name: vesselName}
	sig := questionSignature(sessionKey, questions)
	id = string(uuid.NewUUID())
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cur poseidonv1alpha1.Vessel
		if err := h.Router.K8s.Get(ctx, key, &cur); err != nil {
			return err
		}
		chat, ok := cur.ChatOfSession(sessionKey)
		if !ok {
			return errNoChatInPane
		}
		patched := cur.DeepCopy()
		// Dedup: a re-asked (denied) question shouldn't pile up a second card; a re-ask with new previews refreshes it.
		for i, pq := range patched.Status.PendingQuestions {
			if pq.SessionKey == sessionKey && questionSignature(pq.SessionKey, pq.Questions) == sig {
				id, asked = pq.ID, false
				if equality.Semantic.DeepEqual(pq.Questions, questions) {
					return nil
				}
				patched.Status.PendingQuestions[i].Questions = questions
				return h.Router.K8s.Status().Patch(ctx, patched, client.MergeFromWithOptions(&cur, client.MergeFromWithOptimisticLock{}))
			}
		}
		asked = true
		now := metav1.Now()
		patched.Status.PendingQuestions = append(patched.Status.PendingQuestions, poseidonv1alpha1.VesselPendingQuestion{
			ID:         id,
			SessionKey: sessionKey,
			Questions:  questions,
			AskedAt:    now,
			Dialog:     dialog,
		})
		// No LastActivityTime stamp: the agent ends its turn after the deny, so the pod should
		// idle-sleep until the answer wakes it.
		//
		// A relayed dialog is the exception: the pane is blocked at the dialog, and
		// a slept pod loses it along with the turn, so its idle clock runs from the
		// ask rather than from whenever the agent last worked.
		if dialog {
			patched.Status.LastActivityTime = &now
		}
		patched.SetActivity(chat, poseidonv1alpha1.VesselActivityWaiting, now)
		// A dashboard AskUserQuestion is answered with buttons (VesselPendingQuestion),
		// not the plan Approve affordance, so the wait carries no kind. A relayed
		// dialog carries one, because the answer path differs.
		kind := ""
		if dialog {
			kind = poseidonv1alpha1.WaitKindDialog
		}
		patched.SetWaitingReason(chat, questions[0].Question, kind)
		return h.Router.K8s.Status().Patch(ctx, patched, client.MergeFromWithOptions(&cur, client.MergeFromWithOptimisticLock{}))
	})
	return id, asked, err
}

// sanitizeQuestions trims, drops empty questions, and clamps counts/lengths so the
// status write stays small regardless of what the agent passed.
func sanitizeQuestions(in []poseidonv1alpha1.VesselQuestion) []poseidonv1alpha1.VesselQuestion {
	out := make([]poseidonv1alpha1.VesselQuestion, 0, len(in))
	previewBudget := maxPreviewsPerAsk
	for _, q := range in {
		q.Question = clamp(strings.TrimSpace(q.Question), maxQuestionText)
		if q.Question == "" {
			continue
		}
		q.Header = clamp(strings.TrimSpace(q.Header), maxOptionText)
		opts := make([]poseidonv1alpha1.VesselQuestionOption, 0, len(q.Options))
		for _, o := range q.Options {
			o.Label = clamp(strings.TrimSpace(o.Label), maxOptionText)
			if o.Label == "" {
				continue
			}
			o.Description = clamp(strings.TrimSpace(o.Description), maxOptionText)
			o.Preview = clamp(strings.TrimRight(o.Preview, " \n"), min(maxPreviewText, previewBudget))
			previewBudget -= len(o.Preview)
			opts = append(opts, o)
			if len(opts) >= maxOptionsPerQ {
				break
			}
		}
		q.Options = opts
		out = append(out, q)
		if len(out) >= maxQuestionsPerAsk {
			break
		}
	}
	return out
}

// questionSignature is a cheap content key for dedup: the session plus each
// question's text and option labels joined. Two asks with the same signature are
// treated as the same pending question.
func questionSignature(sessionKey string, questions []poseidonv1alpha1.VesselQuestion) string {
	var b strings.Builder
	b.WriteString(sessionKey)
	for _, q := range questions {
		b.WriteByte('\x00')
		b.WriteString(q.Question)
		for _, o := range q.Options {
			b.WriteByte('\x01')
			b.WriteString(o.Label)
		}
	}
	return b.String()
}

func clamp(s string, max int) string {
	if len(s) > max {
		return strings.ToValidUTF8(s[:max], "")
	}
	return s
}
