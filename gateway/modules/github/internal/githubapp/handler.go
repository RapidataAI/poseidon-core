package githubapp

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// SaveFunc links the GitHub account to the signed-in user and persists the authorization;
// moduleapi.ErrAccountTaken when another person linked that account.
type SaveFunc func(ctx context.Context, userID string, acct Account, tok Token) error

// Account is the GitHub account an access token belongs to: its immutable numeric id and current login.
type Account struct {
	ID    int64
	Login string
}

// LoginFunc resolves an access token to its GitHub account.
type LoginFunc func(ctx context.Context, token string) (Account, error)

// settledPath is where both legs of the flow return the browser. The outcome
// rides a closed-set query value; the cause is logged, never reflected.
const settledPath = "/settings"

// callbackTimeout bounds the callback's GitHub calls and save once it no longer follows the browser.
const callbackTimeout = 30 * time.Second

// Outcome values the dashboard renders as a banner on settledPath.
const (
	outcomeConnected      = "connected"
	outcomeFailed         = "failed"
	outcomeTaken          = "taken"
	outcomeOtherLinked    = "other-linked"
	outcomeNoInstallation = "no-installation"
)

// Handler serves the two browser legs of the user-to-server OAuth flow. Mount
// both behind the page-auth middleware: each resolves its own signed-in user.
type Handler struct {
	client *Client
	save   SaveFunc
	login  LoginFunc
	now    func() time.Time
}

// NewHandler wires the OAuth flow; both save and login are required.
func NewHandler(client *Client, save SaveFunc, login LoginFunc) *Handler {
	return &Handler{client: client, save: save, login: login, now: time.Now}
}

// HandleAuthorize mints a subject-bound state and redirects to GitHub's consent screen.
func (h *Handler) HandleAuthorize(w http.ResponseWriter, r *http.Request) {
	viewer, ok := moduleapi.ViewerFromContext(r.Context())
	if !ok || viewer.UserID == "" {
		http.Error(w, "not authenticated", http.StatusUnauthorized)
		return
	}
	state, err := mintState(h.client.cfg.ClientSecret, viewer.UserID, h.now())
	if err != nil {
		slog.ErrorContext(r.Context(), "github app: failed to mint state", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, h.client.AuthorizeURL(state), http.StatusFound)
}

// HandleCallback verifies state, exchanges the code, resolves the login, and stores the token pair.
func (h *Handler) HandleCallback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	viewer, ok := moduleapi.ViewerFromContext(ctx)
	if !ok || viewer.UserID == "" {
		http.Error(w, "not authenticated", http.StatusUnauthorized)
		return
	}

	if errCode := r.URL.Query().Get("error"); errCode != "" {
		slog.WarnContext(ctx, "github app: authorization declined",
			"error", errCode, "description", r.URL.Query().Get("error_description"))
		h.settle(w, r, outcomeFailed)
		return
	}
	code := r.URL.Query().Get("code")
	state := r.URL.Query().Get("state")
	if code == "" || state == "" {
		h.settle(w, r, outcomeFailed)
		return
	}
	if err := verifyState(h.client.cfg.ClientSecret, viewer.UserID, state, h.now()); err != nil {
		slog.WarnContext(ctx, "github app: state rejected", "error", err)
		h.settle(w, r, outcomeFailed)
		return
	}

	// A browser can abandon this navigation mid-flight; the single-use code is spent either way.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callbackTimeout)
	defer cancel()

	tok, err := h.client.Exchange(ctx, code)
	if err != nil {
		slog.ErrorContext(ctx, "github app: code exchange failed", "error", err, "email", viewer.Email)
		h.settle(w, r, outcomeFailed)
		return
	}

	if h.login == nil {
		slog.ErrorContext(ctx, "github app: login resolver not configured; refusing to save", "email", viewer.Email)
		h.settle(w, r, outcomeFailed)
		return
	}
	acct, lerr := h.login(ctx, tok.AccessToken)
	acct.Login = strings.TrimSpace(acct.Login)
	if lerr != nil || acct.Login == "" || acct.ID <= 0 {
		slog.ErrorContext(ctx, "github app: account lookup failed; refusing to save",
			"error", lerr, "email", viewer.Email)
		h.settle(w, r, outcomeFailed)
		return
	}

	if err := h.save(ctx, viewer.UserID, acct, tok); err != nil {
		if errors.Is(err, moduleapi.ErrAccountTaken) {
			slog.WarnContext(ctx, "github app: account linked to another person",
				"email", viewer.Email, "github_login", acct.Login)
			h.settle(w, r, outcomeTaken)
			return
		}
		if errors.Is(err, moduleapi.ErrAccountKindLinked) {
			h.settle(w, r, outcomeOtherLinked)
			return
		}
		slog.ErrorContext(ctx, "github app: failed to store authorization", "error", err, "email", viewer.Email)
		h.settle(w, r, outcomeFailed)
		return
	}
	slog.InfoContext(ctx, "github app: account connected",
		"email", viewer.Email, "github_login", acct.Login, "expires_at", tok.ExpiresAt)

	installed, ierr := h.client.HasInstallation(ctx, tok.AccessToken)
	if ierr != nil {
		slog.WarnContext(ctx, "github app: installation check failed", "error", ierr, "email", viewer.Email)
	} else if !installed {
		h.settle(w, r, outcomeNoInstallation)
		return
	}
	h.settle(w, r, outcomeConnected)
}

// settle returns the browser to the dashboard carrying the flow's outcome.
func (h *Handler) settle(w http.ResponseWriter, r *http.Request, outcome string) {
	q := url.Values{"github": {outcome}}
	if outcome == outcomeNoInstallation {
		if install := h.client.cfg.InstallURL(); install != "" {
			q.Set("install", install)
		}
	}
	http.Redirect(w, r, settledPath+"?"+q.Encode(), http.StatusFound)
}
