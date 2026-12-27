package web

import (
	"context"
	"encoding/json"
	"net/http"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// withCoreSeams registers a stand-in for the board module's session contribution.
func withCoreSeams(h *Handler) *Handler {
	if err := h.SessionPoints().Register("board", testBoard(h)); err != nil {
		panic(err)
	}
	return h
}

// tagsAnnotation is the board module's tags annotation, which testBoard owns.
const tagsAnnotation = "poseidon.codes/tags"

// testBoard is the shape of the board module's contribution: its overlay keys, its tags
// annotation shown on live rows, and a tags verb that writes it.
func testBoard(h *Handler) extpoints.Contribution {
	return extpoints.Contribution{
		Overlays: []moduleapi.SessionOverlay{{
			Keys: []string{"priority", "sprintId", "epicId", "tags"},
			Read: func(_ context.Context, _ moduleapi.Viewer, rows []moduleapi.OverlayRow) ([]map[string]any, error) {
				out := make([]map[string]any, len(rows))
				for i, r := range rows {
					out[i] = map[string]any{}
					var tags []string
					if r.Live && json.Unmarshal([]byte(r.Annotations[tagsAnnotation]), &tags) == nil && len(tags) > 0 {
						out[i]["tags"] = tags
					}
				}
				return out, nil
			},
		}},
		Actions: map[string]moduleapi.SessionAction{"tags": func(w http.ResponseWriter, r *http.Request, vessel string) {
			v, _ := moduleapi.ViewerFromContext(r.Context())
			raw, err := h.CoreSessions().SetAnnotation(r.Context(), v, vessel, tagsAnnotation, nil)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			_, _ = w.Write(raw)
		}},
		Annotations: []string{tagsAnnotation},
		Declared:    []string{"tags", "sprint", "epic"},
	}
}

// taggedVessel is a running vessel carrying tags on the board's annotation.
func taggedVessel(name string, tags ...string) poseidonv1alpha1.Vessel {
	v := poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "poseidon"},
		Spec:       poseidonv1alpha1.VesselSpec{},
		Status:     poseidonv1alpha1.VesselStatus{Phase: poseidonv1alpha1.VesselPhaseRunning},
	}
	if len(tags) > 0 {
		b, _ := json.Marshal(tags)
		v.Annotations = map[string]string{tagsAnnotation: string(b)}
	}
	return v
}
