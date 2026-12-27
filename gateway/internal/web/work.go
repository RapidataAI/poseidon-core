package web

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/promptimg"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// work is core's tracked work as a module reaches it through Host.Work().
type work struct{ s *sessionsHandler }

var _ moduleapi.WorkPoint = work{}

// Work is core's tracked work. Its OnTracked and MarkConversations register under core's
// own name; modhost registers a module's under the module's id.
func (h *Handler) Work() moduleapi.WorkPoint { return work{h.sessions} }

func (w work) OnTracked(h moduleapi.WorkHook) { w.s.items.WorkHooks().Add(coreModule, h) }

func (w work) MarkConversations(c moduleapi.ConversationCheck) {
	w.s.items.WorkHooks().AddConversationCheck(coreModule, c)
}

func (w work) ShowCardText(t moduleapi.CardTexts) {
	w.s.items.WorkHooks().AddCardTexts(coreModule, t)
}

func (w work) OnStateChanged(h moduleapi.WorkChangeHook) {
	w.s.items.WorkHooks().AddChangeHook(coreModule, h)
}

func (w work) ShowLineage(l moduleapi.Lineages) { w.s.items.WorkHooks().AddLineages(coreModule, l) }

// SetState refuses a state the board has no column for; a vessel that is not tracked work is a no-op.
func (w work) SetState(ctx context.Context, vessel, state string, derived bool) error {
	if _, ok := manuallyAssignableWorkState(state); !ok {
		return fmt.Errorf("web: %q is not a work-state", state)
	}
	_, err := w.s.items.MoveWorkState(ctx, vessel, state, derived)
	return err
}

// track makes a live vessel tracked work (board work does), as every board verb does
// before writing to it; "" for an authorless or conversation-only vessel.
func (d *deps) track(ctx context.Context, v *poseidonv1alpha1.Vessel) (string, error) {
	return d.items.Track(ctx, productitems.TrackInput{
		VesselName: v.Name,
		Owner:      moduleapi.Person{ID: v.Spec.OwnerID, Email: v.Spec.OwnerEmail, Name: v.Spec.OwnerName},
		Title:      v.Status.Summary, Brief: v.Spec.Prompt,
	})
}

func (w work) Track(ctx context.Context, vessel string) (string, error) {
	var v poseidonv1alpha1.Vessel
	if err := w.s.k8s.Get(ctx, client.ObjectKey{Namespace: w.s.namespace, Name: vessel}, &v); err != nil {
		if kerrors.IsNotFound(err) {
			return "", moduleapi.ErrVesselNotFound
		}
		return "", err
	}
	return w.s.track(ctx, &v)
}

// Start spawns v a vessel on the card as createSession does and tracks it building; a
// tracking failure is only logged, so it never strands the fresh pod.
func (w work) Start(ctx context.Context, v moduleapi.Viewer, in moduleapi.StartInput) (json.RawMessage, error) {
	h, itemID, prompt := w.s, strings.TrimSpace(in.ID), in.Prompt
	if _, err := uuid.Parse(itemID); err != nil {
		return nil, &moduleapi.HTTPError{Status: http.StatusBadRequest, Code: "invalid_request",
			Message: "invalid card id"}
	}
	if h.maintenance != nil {
		if err := h.maintenance.Check(ctx, v.UserID); err != nil {
			return nil, &moduleapi.HTTPError{Status: http.StatusServiceUnavailable, Code: "maintenance",
				Message: err.Error()}
		}
	}
	if !h.policy().Can(ctx, v.UserID, moduleapi.CapSpawnVessel) {
		return nil, &moduleapi.HTTPError{Status: http.StatusForbidden, Code: "forbidden",
			Message: "your account is not permitted to start a session"}
	}
	harness, provider, model, err := agents.ApplyDefaultHarness(string(h.defaultHarness), "", "", "")
	if err != nil {
		return nil, &moduleapi.HTTPError{Status: http.StatusBadRequest, Code: "invalid_harness", Message: err.Error()}
	}
	sel := moduleapi.AgentSelection{Provider: provider, Harness: harness, Model: model}
	if se := h.agents.Check(sel); se != nil {
		return nil, se
	}
	credentialRefs, err := h.vesselCredentialRefs(ctx, sel, v.UserID)
	if err != nil {
		return nil, err
	}

	// The card's images ride the boot seed like createSession's: the prompt names each
	// image's in-pod path and Spec.PromptImages carries the refs fetched before launch.
	var imageRefs []promptimg.Ref
	if len(in.Images) > 0 && (h.images == nil || !h.images.StoresFiles()) {
		slog.WarnContext(ctx, "startCard: no attachment store; starting without the card's images", "item", itemID,
			"images", len(in.Images))
	}
	if h.images != nil && h.images.StoresFiles() {
		for _, img := range in.Images {
			ref, err := h.images.StoreImage(ctx, v.UserID, img.Filename, img.Mime, img.Data)
			if err != nil {
				slog.WarnContext(ctx, "startCard: store card image failed", "item", itemID, "err", err)
				continue
			}
			imageRefs = append(imageRefs, ref)
		}
	}
	useImages := len(imageRefs) > 0
	specPrompt := prompt
	var promptImages []poseidonv1alpha1.QueuedImage
	if useImages {
		specPrompt, promptImages = promptimg.Delivery(prompt, imageRefs)
	}

	vessel, err := h.spawnDedicatedVessel(ctx, spawnParams{
		agentMode:      poseidonv1alpha1.VesselAgentModeBuild,
		model:          model,
		provider:       poseidonv1alpha1.VesselProvider(provider),
		harness:        poseidonv1alpha1.VesselHarness(harness),
		prompt:         specPrompt,
		promptImages:   promptImages,
		owner:          moduleapi.Person{ID: v.UserID, Email: v.Email, Name: v.Name},
		credentialRefs: credentialRefs,
	})
	if err != nil {
		return nil, err
	}
	name := vessel.Name

	if useImages {
		if err := h.images.Record(ctx, name, v.UserID, prompt, imageRefs); err != nil {
			slog.ErrorContext(ctx, "startCard: record card image prompt failed", "item", itemID, "vessel", name, "err", err)
		}
	} else {
		var author *auth.User
		if v.UserID != "" {
			author = &auth.User{ID: v.UserID, Email: v.Email, Name: v.Name}
		}
		h.recordChatPromptAs(ctx, chatTurnBy{user: author}, chatstore.SourceDashboard, name, name, prompt, nil)
	}

	start := productitems.StartInput{CardID: itemID, Title: in.Title, Brief: in.Brief, VesselName: name,
		Status: string(moduleapi.WorkBuilding), Owner: moduleapi.Person{ID: v.UserID, Email: v.Email, Name: v.Name}}
	if err := h.items.StartCard(ctx, start); err != nil {
		slog.WarnContext(ctx, "startCard: tracking the card's vessel failed", "item", itemID, "vessel", name, "err", err)
	}
	slog.InfoContext(ctx, "started card", "item", itemID, "vessel", name, "user", v.UserID)

	return json.Marshal(sessionResponse{
		Name:      name,
		Phase:     "Running", // optimistic: the operator sets Running once the pod is created
		URL:       "/sessions/" + name + "/",
		Mode:      sessionModeCli,
		Model:     vessel.Spec.Model,
		AgentMode: string(poseidonv1alpha1.VesselAgentModeBuild),
		CreatedAt: vessel.ReadCreationTime().Format(time.RFC3339),
	})
}

func (d *deps) trackLogged(ctx context.Context, v *poseidonv1alpha1.Vessel, scope string) {
	if _, err := d.track(ctx, v); err != nil {
		slog.WarnContext(ctx, scope+": tracking the vessel failed", "vessel", v.Name, "error", err)
	}
}
