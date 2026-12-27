package web

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/identity"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Accounts serves the signed-in person's linked accounts: /api/user/accounts and its /codes.
type Accounts struct {
	Store *identity.Store
}

type accountJSON struct {
	Kind       string    `json:"kind"`
	Issuer     string    `json:"issuer"`
	ExternalID string    `json:"externalId"`
	Label      string    `json:"label"`
	LinkedAt   time.Time `json:"linkedAt,omitzero"`
	// SignIn is the account the person signs in with, which they cannot unlink.
	SignIn bool `json:"signIn,omitempty"`
}

// HandleAccounts serves GET (list) and DELETE (unlink {kind, issuer, externalId}) on /api/user/accounts.
func (a Accounts) HandleAccounts(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil || user.ID == "" {
		auth.WriteUnauthorized(w)
		return
	}
	switch r.Method {
	case http.MethodGet:
		list, err := a.Store.List(r.Context(), user.ID)
		if err != nil {
			slog.ErrorContext(r.Context(), "list linked accounts", "user_id", user.ID, "error", err)
			writeJSONError(w, http.StatusInternalServerError, "internal", "could not list your accounts")
			return
		}
		out := make([]accountJSON, 0, len(list))
		for _, acct := range list {
			out = append(out, accountJSON{Kind: acct.Kind, Issuer: acct.Issuer, ExternalID: acct.ExternalID, Label: acct.Label,
				LinkedAt: acct.LinkedAt, SignIn: acct.Kind == identity.KindOIDC})
		}
		writeJSON(w, map[string]any{"accounts": out})
	case http.MethodDelete:
		var body accountJSON
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, "bad_request", "send kind, issuer and externalId")
			return
		}
		ok, err := a.Store.Unlink(r.Context(), user.ID, moduleapi.Account{Kind: body.Kind, Issuer: body.Issuer, ExternalID: body.ExternalID})
		switch {
		case err != nil:
			slog.ErrorContext(r.Context(), "unlink account", "user_id", user.ID, "error", err)
			writeJSONError(w, http.StatusInternalServerError, "internal", "could not unlink the account")
		case !ok:
			writeJSONError(w, http.StatusNotFound, "not_found", "no such linked account, or it is your sign-in")
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	default:
		w.Header().Set("Allow", "GET, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// HandleCodes serves POST: a fresh single-use code the caller sends from a channel account to link it.
func (a Accounts) HandleCodes(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil || user.ID == "" {
		auth.WriteUnauthorized(w)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	code, expires, err := a.Store.NewLinkCode(r.Context(), user.ID)
	if err != nil {
		slog.ErrorContext(r.Context(), "draw link code", "user_id", user.ID, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal", "could not make a link code")
		return
	}
	writeJSON(w, map[string]any{"code": code, "expiresAt": expires})
}
