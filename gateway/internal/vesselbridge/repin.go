package vesselbridge

import (
	"context"
	"log/slog"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// PlatformRepinnedAnnotation is set by the operator when a wake moves a vessel to a new platform
// (operator/internal/controller/vessel_platform.go) and cleared here once its chat has the note.
const PlatformRepinnedAnnotation = "poseidon.codes/platform-repinned"

// RepinNote tells a vessel's chat once that it moved to another platform, so a tool version that
// changed mid-chat is visible.
type RepinNote struct {
	K8s client.Client
	// Note posts text into the vessel's main chat.
	Note func(ctx context.Context, vessel, text string)
}

// Seen clears a repinned vessel's annotation and then posts the note: a clear that loses a race
// to another write posts nothing, and the next event tries again.
func (n *RepinNote) Seen(ctx context.Context, v *poseidonv1alpha1.Vessel) {
	platform := v.Annotations[PlatformRepinnedAnnotation]
	if n == nil || n.K8s == nil || n.Note == nil || platform == "" {
		return
	}
	cleared := v.DeepCopy()
	delete(cleared.Annotations, PlatformRepinnedAnnotation)
	if err := n.K8s.Patch(ctx, cleared, client.MergeFromWithOptions(v.DeepCopy(), client.MergeFromWithOptimisticLock{})); err != nil {
		slog.WarnContext(ctx, "repin note: clearing the annotation failed; retrying on the next event", "vessel", v.Name, "error", err)
		return
	}
	n.Note(ctx, v.Name, "This chat moved to platform "+platformTag(platform)+".")
}

// platformTag is the readable part of an image ref: its tag, else the whole ref.
func platformTag(ref string) string {
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref[i+1:]
	}
	return ref
}
