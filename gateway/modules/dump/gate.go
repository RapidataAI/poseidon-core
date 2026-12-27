package dump

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// HandleFunc is userID's handle, the immutable segment their dump keys and URLs start with.
type HandleFunc func(ctx context.Context, userID string) (string, error)

var errNoHandle = errors.New("dump: the person has no handle")

// handles resolves a person's handle through core's users.
func handles(users moduleapi.Users) HandleFunc {
	return func(ctx context.Context, userID string) (string, error) {
		if strings.TrimSpace(userID) == "" {
			return "", errNoHandle
		}
		found, err := users.ByID(ctx, []string{userID})
		if err != nil {
			return "", err
		}
		if h := OwnerPrefix(found[userID].Handle); h != "" {
			return h, nil
		}
		return "", errNoHandle
	}
}

// dumpGate is the dump's read gate: a signed-in person, or a vessel by its own agent token standing
// in for its owner, so it can read back what it uploaded. It answers their handle, "" when unresolved.
func dumpGate(id moduleapi.Identity, handle HandleFunc) func(*http.Request) (string, bool) {
	return func(r *http.Request) (string, bool) {
		var userID string
		if v, ok := id.SessionUser(r); ok {
			userID = v.UserID
		} else if v, ok := id.BearerVessel(r); ok {
			userID = v.VesselOwnerID
		} else {
			return "", false
		}
		h, _ := handle(r.Context(), userID)
		return h, true
	}
}
