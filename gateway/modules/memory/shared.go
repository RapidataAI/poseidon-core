package memory

import (
	"net/http"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// sharedMemory is the shared-vessel setting that lets a shared session read its owner's memory.
const sharedMemory = "personal-memory"

// sharedOwnerOnly refuses a shared vessel every write to its owner's memory, and a read unless personal-memory is
// on; the code is shared_vessel, which poseidon-init (old platforms too) reads as "wipe the cached memory".
func sharedOwnerOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v, _ := moduleapi.ViewerFromContext(r.Context())
		pol := v.SharedPolicy
		switch {
		case !pol.Shared():
		case r.Method != http.MethodGet:
			moduleapi.WriteError(w, http.StatusForbidden, "shared_vessel", "personal memory is read-only in shared sessions")
			return
		case !pol.Allowed(sharedMemory):
			moduleapi.WriteError(w, http.StatusForbidden, "shared_vessel",
				"personal memory is disabled by this session's shared-vessel policy")
			return
		}
		next.ServeHTTP(w, r)
	})
}
