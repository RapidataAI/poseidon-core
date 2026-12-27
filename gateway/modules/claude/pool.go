package claude

import (
	"context"
	cryptorand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/modules/claude/claudecred"
	"github.com/RapidataAI/poseidon-core/gateway/modules/claude/sqlc"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/tokendrawapi"
)

const (
	maxTokens = 16
	// maxLabelLen keeps the manifest small: Secrets cap at 1 MiB and the manifest rides in one key.
	maxLabelLen = 64
	minTokenLen = 20
	maxTokenLen = 2048
	// maxBody caps a pasted token's request; a credential is well under 2 KiB.
	maxBody = 32 * 1024
)

var (
	errTokenNotFound = errors.New("claude token not found")
	errTooManyTokens = fmt.Errorf("at most %d claude tokens per user", maxTokens)
	errUnsetDefault  = errors.New("make another claude token the default instead")
	errInvalidToken  = errors.New("invalid token")
)

// editFn rewrites the person's Claude credentials; keys holds their bytes.
type editFn func(tokens []claudecred.Token, keys map[string][]byte) ([]claudecred.Token, error)

// pool is the person's own Claude credentials (OAuth tokens and API keys), kept in their credential
// Secret under "claude-".
type pool struct {
	services moduleapi.ServicePoint
	keys     moduleapi.PersonCredentials
	usage    *sqlc.Queries
	log      *slog.Logger
}

// statusKeys are the keys the person's Claude credentials add to GET /api/user/credentials.
var statusKeys = []string{"hasClaude", "claudeMode", "claudeTokens", "claudeUsage", "claudeSelection"}

// modeMixed is status-only: the person's Claude credentials hold both OAuth and API key entries.
const modeMixed claudecred.Mode = "mixed"

// status is the caller's token list for GET /api/user/credentials, with each entry's last reported usage.
func (p *pool) status(ctx context.Context, v moduleapi.Viewer) (map[string]any, error) {
	keys, err := p.keys.ByUser(ctx, v.UserID)
	if err != nil {
		return nil, err
	}
	tokens := claudecred.TokensFromData(keys)
	out := map[string]any{"hasClaude": len(tokens) > 0, "claudeSelection": "default"}
	if _, drawn := tokendrawapi.Use(p.services); drawn {
		out["claudeSelection"] = "draw"
	}
	if len(tokens) == 0 {
		return out, nil
	}
	out["claudeMode"], out["claudeTokens"] = poolMode(tokens), tokens
	usage, err := readUsage(ctx, p.usage, tokens)
	if err != nil {
		p.log.WarnContext(ctx, "claude: read token usage failed", "err", err)
	} else if len(usage) > 0 {
		out["claudeUsage"] = usage
	}
	return out, nil
}

func poolMode(tokens []claudecred.Token) claudecred.Mode {
	mode := claudecred.ModeNone
	for _, t := range tokens {
		switch {
		case mode == claudecred.ModeNone:
			mode = t.Mode
		case mode != t.Mode:
			return modeMixed
		}
	}
	return mode
}

func (p *pool) register(r moduleapi.Router) {
	r.HandleFunc("GET "+credentialsPath+"/tokens", p.handleList)
	r.HandleFunc("POST "+credentialsPath+"/tokens", p.handleAdd)
	r.HandleFunc("DELETE "+credentialsPath+"/tokens", p.handleClear)
	r.HandleFunc("PATCH "+credentialsPath+"/tokens/{id}", p.handleUpdate)
	r.HandleFunc("DELETE "+credentialsPath+"/tokens/{id}", p.handleDelete)
}

// tokenRequest creates (token required) or updates an entry; a PATCH changes only the fields it sends.
type tokenRequest struct {
	Token   string  `json:"token,omitempty"`
	Label   *string `json:"label,omitempty"`
	Default *bool   `json:"default,omitempty"`
}

func signedIn(w http.ResponseWriter, r *http.Request) (moduleapi.Viewer, bool) {
	v, _ := moduleapi.ViewerFromContext(r.Context())
	if v.UserID == "" {
		http.Error(w, "not authenticated", http.StatusUnauthorized)
		return v, false
	}
	return v, true
}

func (p *pool) handleList(w http.ResponseWriter, r *http.Request) {
	v, ok := signedIn(w, r)
	if !ok {
		return
	}
	keys, err := p.keys.ByUser(r.Context(), v.UserID)
	if err != nil {
		p.log.ErrorContext(r.Context(), "claude: list tokens failed", "err", err)
		http.Error(w, "failed to list tokens", http.StatusInternalServerError)
		return
	}
	tokens := claudecred.TokensFromData(keys)
	if tokens == nil {
		tokens = []claudecred.Token{}
	}
	moduleapi.WriteJSON(w, struct {
		Tokens []claudecred.Token `json:"tokens"`
	}{tokens})
}

func (p *pool) handleAdd(w http.ResponseWriter, r *http.Request) {
	v, ok := signedIn(w, r)
	if !ok {
		return
	}
	req, ok := decodeTokenRequest(w, r)
	if !ok {
		return
	}
	label := ""
	if req.Label != nil {
		label = *req.Label
	}
	entry, err := p.add(r.Context(), v, req.Token, label)
	if err != nil {
		p.writeError(r.Context(), w, err, "failed to store token")
		return
	}
	p.log.InfoContext(r.Context(), "claude token added", "email", v.Email, "token_id", entry.ID, "mode", entry.Mode)
	moduleapi.WriteJSONStatus(w, http.StatusCreated, entry)
}

func (p *pool) handleUpdate(w http.ResponseWriter, r *http.Request) {
	v, ok := signedIn(w, r)
	if !ok {
		return
	}
	req, ok := decodeTokenRequest(w, r)
	if !ok {
		return
	}
	if req.Default != nil && !*req.Default {
		p.writeError(r.Context(), w, errUnsetDefault, "")
		return
	}
	id := r.PathValue("id")
	var update editFn = func(tokens []claudecred.Token, _ map[string][]byte) ([]claudecred.Token, error) {
		i := slices.IndexFunc(tokens, func(t claudecred.Token) bool { return t.ID == id })
		if i < 0 {
			return nil, errTokenNotFound
		}
		if req.Default != nil {
			for j := range tokens {
				tokens[j].Default = j == i
			}
		}
		if req.Label != nil {
			tokens[i].Label = normalizeLabel(*req.Label)
		}
		return tokens, nil
	}
	if err := p.edit(r.Context(), v.UserID, update); err != nil {
		p.writeError(r.Context(), w, err, "failed to update token")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleDelete removes one entry and its bytes; deleting the default makes the next entry the default.
// Vessels pinned to it keep its key until their pod's next build re-points them at the default.
func (p *pool) handleDelete(w http.ResponseWriter, r *http.Request) {
	v, ok := signedIn(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	var remove editFn = func(tokens []claudecred.Token, keys map[string][]byte) ([]claudecred.Token, error) {
		i := slices.IndexFunc(tokens, func(t claudecred.Token) bool { return t.ID == id })
		if i < 0 {
			return nil, errTokenNotFound
		}
		delete(keys, tokens[i].DataKey())
		wasDefault := tokens[i].Default
		tokens = slices.Delete(tokens, i, i+1)
		if wasDefault && len(tokens) > 0 {
			tokens[min(i, len(tokens)-1)].Default = true
		}
		return tokens, nil
	}
	if err := p.edit(r.Context(), v.UserID, remove); err != nil {
		p.writeError(r.Context(), w, err, "failed to delete token")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleClear removes every key the module keeps for the caller, the token list and all.
func (p *pool) handleClear(w http.ResponseWriter, r *http.Request) {
	v, ok := signedIn(w, r)
	if !ok {
		return
	}
	err := p.keys.Mutate(r.Context(), v.UserID, func(keys map[string][]byte) error {
		maps.DeleteFunc(keys, func(string, []byte) bool { return true })
		return nil
	})
	if err != nil {
		p.writeError(r.Context(), w, err, "failed to delete credentials")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// add appends token to v's list, the default when it is the first; bytes already listed re-label that
// entry instead of adding a twin.
func (p *pool) add(ctx context.Context, v moduleapi.Viewer, token, label string) (claudecred.Token, error) {
	token = strings.TrimSpace(token)
	if err := validateToken(token); err != nil {
		return claudecred.Token{}, err
	}
	label = normalizeLabel(label)
	var created claudecred.Token
	var insert editFn = func(tokens []claudecred.Token, keys map[string][]byte) ([]claudecred.Token, error) {
		for i, t := range tokens {
			if string(keys[t.DataKey()]) == token {
				if label != "" {
					tokens[i].Label = label
				}
				created = tokens[i]
				return tokens, nil
			}
		}
		if len(tokens) >= maxTokens {
			return nil, errTooManyTokens
		}
		id, err := newTokenID()
		if err != nil {
			return nil, err
		}
		created = claudecred.Token{ID: id, Label: label, Default: len(tokens) == 0, Mode: modeOf(token)}
		keys[created.DataKey()] = []byte(token)
		return append(tokens, created), nil
	}
	err := p.edit(ctx, v.UserID, insert)
	return created, err
}

// edit rewrites userID's token list with what fn returns, dropping it when the list empties. It touches
// only the list and its entries' keys: any other "claude-pool-" key stays as it is.
func (p *pool) edit(ctx context.Context, userID string, fn editFn) error {
	return p.keys.Mutate(ctx, userID, func(keys map[string][]byte) error {
		tokens, err := fn(claudecred.TokensFromData(keys), keys)
		if err != nil {
			return err
		}
		if len(tokens) == 0 {
			delete(keys, claudecred.PoolKey)
			return nil
		}
		for i := range tokens {
			tokens[i].Mode = claudecred.NormalizeMode(tokens[i].Mode)
		}
		raw, err := json.Marshal(claudecred.NormalizeDefault(tokens))
		if err != nil {
			return err
		}
		keys[claudecred.PoolKey] = raw
		return nil
	})
}
func decodeTokenRequest(w http.ResponseWriter, r *http.Request) (tokenRequest, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	var req tokenRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return req, false
	}
	return req, true
}

// writeError answers what a person got wrong with a 4xx and its reason, which the dashboard shows verbatim.
func (p *pool) writeError(ctx context.Context, w http.ResponseWriter, err error, fallback string) {
	switch {
	case errors.Is(err, errTokenNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, errInvalidToken), errors.Is(err, errUnsetDefault), errors.Is(err, errTooManyTokens):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		p.log.ErrorContext(ctx, "claude: "+fallback, "err", err)
		http.Error(w, fallback, http.StatusInternalServerError)
	}
}

func validateToken(token string) error {
	switch {
	case len(token) < minTokenLen:
		return fmt.Errorf("%w: token too short", errInvalidToken)
	case len(token) > maxTokenLen:
		return fmt.Errorf("%w: token too long", errInvalidToken)
	case strings.ContainsAny(token, " \t\n\r"):
		return fmt.Errorf("%w: token must not contain whitespace", errInvalidToken)
	case !strings.HasPrefix(token, "sk-ant-"):
		return fmt.Errorf("%w: expected sk-ant- prefix", errInvalidToken)
	}
	return nil
}

// modeOf is a raw token's billing flavor, read from its prefix.
func modeOf(token string) claudecred.Mode {
	if strings.HasPrefix(token, "sk-ant-api") {
		return claudecred.ModeAPIKey
	}
	return claudecred.ModeOAuth
}

func newTokenID() (string, error) {
	var b [8]byte
	if _, err := cryptorand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generating token id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

func normalizeLabel(label string) string {
	label = strings.TrimSpace(label)
	if len(label) > maxLabelLen {
		label = label[:maxLabelLen]
	}
	return label
}
