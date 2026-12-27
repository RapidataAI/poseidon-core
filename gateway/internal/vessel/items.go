package vessel

import (
	"context"
	"log/slog"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// This file is the Router's product-item write seam. Product items in Postgres
// are the source of truth for vessel business state (work-state, ownership,
// lineage, proposals); the Vessel CR carries only execution spec + runtime
// status. Each method is best-effort and logged — a Postgres hiccup is surfaced
// but never panics the caller — but it is a real write, not a shadow of a CR
// field, so there is no second source to drift from.

// hasItems is false only on a test Router built without a work record.
func (r *Router) hasItems() bool { return r.Items != nil }

// mirrorVessel makes a Vessel CR tracked work, keyed on the vessel name. The work-state is
// seeded only when it starts being tracked (seedWorkState); it then flows through
// SetWorkState and the fold rather than being re-derived from the CR on every mirror.
func (r *Router) mirrorVessel(ctx context.Context, v *poseidonv1alpha1.Vessel) {
	if !r.hasItems() {
		return
	}
	title := v.Status.Summary
	if title == "" {
		title = v.Spec.Prompt
	}
	if _, err := r.Items.Track(ctx, productitems.TrackInput{
		VesselName: v.Name,
		Owner:      moduleapi.Person{ID: v.Spec.OwnerID, Email: v.Spec.OwnerEmail, Name: v.Spec.OwnerName},
		Title:      title,
		Brief:      v.Spec.Prompt,
		WorkState:  string(seedWorkState(v)),
	}); err != nil {
		slog.WarnContext(ctx, "tracking a vessel's work failed", "vessel", v.Name, "err", err)
	}
}

// MirrorVesselCR is the exported entry point for callers outside this package
// (the web reassign path) to ensure a vessel is mirrored before mutating it.
func (r *Router) MirrorVesselCR(ctx context.Context, v *poseidonv1alpha1.Vessel) {
	r.mirrorVessel(ctx, v)
}

// SetWorkState writes a vessel's own work-state, keyed by vessel name; a no-op for an
// un-mirrored vessel. Its change hooks see the vessel's own transition (the splits module
// wakes it to report a `done` up), not a roll-up.
func (r *Router) SetWorkState(ctx context.Context, name string, ws moduleapi.WorkState) {
	if !r.hasItems() {
		return
	}
	if _, err := r.Items.MoveWorkState(ctx, name, string(ws), false); err != nil {
		slog.WarnContext(ctx, "set work-state failed", "vessel", name, "err", err)
	}
}

// UpdatePRs rewrites a vessel's PR set and work-state atomically (fn returns the
// next work-state, "" to keep it), then runs the change hooks after commit.
func (r *Router) UpdatePRs(ctx context.Context, name string, fn func([]productitems.PR, moduleapi.WorkState) ([]productitems.PR, moduleapi.WorkState, error)) error {
	if !r.hasItems() {
		return nil
	}
	var next moduleapi.WorkState
	prev, err := r.Items.UpdatePRsByVessel(ctx, name, func(prs []productitems.PR, cur string) ([]productitems.PR, string, error) {
		out, ws, err := fn(prs, moduleapi.WorkState(cur))
		next = ws
		return out, string(ws), err
	})
	if err != nil {
		return err
	}
	if prev != "" {
		r.Items.NotifyWorkChange(ctx, moduleapi.WorkChange{Vessel: name, From: prev, To: string(next)})
	}
	return nil
}

// userPromptSources are the delivery-queue sources that carry a human's own
// follow-up into a session — the dashboard, a chat channel, the person's MCP client, and
// answering a question the agent asked. A prompt from one of these on a finished chat means
// the human has more for it to do, so ReactivateOnUserPrompt pulls it back out
// of `done`. System-originated deliveries (report-up nudges, review re-fires,
// relayed replies, parent forwards, child updates) are deliberately absent:
// a completed feature must not bounce back to building every time an internal
// wake fires — least of all the nudge the done edge itself fires.
var userPromptSources = map[string]bool{"web": true, "chat": true, "answer": true, "mcp": true}

// ReactivateOnUserPrompt flips a vessel that had already reached `done` back to
// `building` when a human sends it a fresh prompt, so a chat driving several
// features in sequence doesn't stay parked on the first feature's completion.
// It fires only for genuine user sources (see userPromptSources) and only from
// `done` — a `review` vessel keeps its open-PR column, and the sticky-done fold
// in workStateFromPRs already re-opens review once the next PR lands, so this
// covers the window before that PR exists (the human asks, the agent starts).
func (r *Router) ReactivateOnUserPrompt(ctx context.Context, name, source string) {
	if !userPromptSources[source] || !r.hasItems() {
		return
	}
	cur, err := r.Items.WorkStateByVessel(ctx, name)
	if err != nil || moduleapi.WorkState(cur) != moduleapi.WorkDone {
		return
	}
	r.SetWorkState(ctx, name, moduleapi.WorkBuilding)
}
