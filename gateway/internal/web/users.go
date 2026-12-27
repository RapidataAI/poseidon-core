package web

import (
	"log/slog"
	"net/http"
)

// userSummary is one entry in the user directory the reassign picker reads:
// an email (the board's identity key) and a display label.
type userSummary struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name"`
}

// listUsers serves GET /api/users — every known Poseidon user, so the reassign
// picker can offer any teammate as a new owner rather than only those who
// already hold a card.
func (h *sessionsHandler) listUsers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	users, err := h.chatStore.ListUsers(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "users: list failed", "error", err)
		http.Error(w, "failed to load users", http.StatusInternalServerError)
		return
	}
	items := make([]userSummary, 0, len(users))
	for _, u := range users {
		items = append(items, userSummary{ID: u.ID, Email: u.Email, Name: u.Name})
	}
	writeJSON(w, struct {
		Items []userSummary `json:"items"`
	}{Items: items})
}
