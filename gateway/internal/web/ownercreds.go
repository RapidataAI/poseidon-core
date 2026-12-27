package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
)

// writeOwnerCredentialError answers a failed owner-credential lookup: 428 for an
// owner with none registered, matching the dashboard's create path, else 500.
func writeOwnerCredentialError(ctx context.Context, w http.ResponseWriter, err error) {
	if errors.Is(err, vessel.ErrNoUserCredentials) {
		writeJSONError(w, http.StatusPreconditionRequired, "missing_credentials", vessel.NoUserCredsMessage)
		return
	}
	slog.ErrorContext(ctx, "resolve owner credentials failed", "error", err)
	writeJSONError(w, http.StatusInternalServerError, "internal", "failed to check credentials; try again")
}
