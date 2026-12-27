package claude

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/modules/claude/claudecred"
	"github.com/RapidataAI/poseidon-core/gateway/modules/claude/sqlc"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/tokendrawapi"
)

// drawTimeout bounds a draw, so a slow store falls back to the default instead of stalling a spawn.
const drawTimeout = time.Second

// mounter picks the entry a vessel mounts from its owner's token list.
type mounter struct {
	services moduleapi.ServicePoint
	log      *slog.Logger
}

// mount picks, in order: the entry the person chose, the entry the vessel already pins, the drawn
// entry, the default. Every vessel mounts one while its owner has a token; only a vessel spending a
// Claude token is refused without.
func (m mounter) mount(ctx context.Context, req moduleapi.AgentMountRequest, keys map[string][]byte,
) (map[string]string, *moduleapi.SpawnError) {
	tokens := claudecred.TokensFromData(keys)
	env := func(t claudecred.Token) map[string]string { return map[string]string{t.DataKey(): t.EnvKey()} }
	if req.Choice != "" {
		if t, ok := tokenByID(tokens, req.Choice); ok {
			return env(t), nil
		}
		return nil, &moduleapi.SpawnError{Status: http.StatusNotFound, Code: "token_not_found",
			Message: "that Claude token is not in your list any more"}
	}
	for _, name := range []string{claudecred.OAuthEnvKey, claudecred.APIKeyEnvKey} {
		if t, ok := claudecred.Find(tokens, req.Mounted[name]); ok {
			return env(t), nil
		}
	}
	def, ok := claudecred.DefaultToken(tokens)
	if !ok {
		if !needsToken(req.Sel) {
			return nil, nil
		}
		msg := "Register your Claude credential (OAuth token or Anthropic API key) in Poseidon → Settings → Credentials, " +
			"then try again."
		if req.Via == moduleapi.ViaDashboard {
			msg = "Register your Claude credential (OAuth token or Anthropic API key) before starting a session."
		}
		return nil, &moduleapi.SpawnError{Status: http.StatusPreconditionRequired, Code: "missing_credentials",
			Message: msg, Err: moduleapi.ErrNoCredentials}
	}
	if t, ok := m.draw(ctx, req.OwnerID, tokens, def.ID); ok {
		return env(t), nil
	}
	return env(def), nil
}

// draw asks the module that offers a tokendrawapi.Drawer, if one does; false mounts the default.
func (m mounter) draw(ctx context.Context, ownerID string, tokens []claudecred.Token, defaultID string,
) (claudecred.Token, bool) {
	drawer, ok := tokendrawapi.Use(m.services)
	if !ok {
		return claudecred.Token{}, false
	}
	ids := make([]string, len(tokens))
	for i, t := range tokens {
		ids[i] = t.ID
	}
	dctx, cancel := context.WithTimeout(ctx, drawTimeout)
	defer cancel()
	id, ok := drawer.DrawToken(dctx, ownerID, ids, defaultID)
	if !ok || dctx.Err() != nil {
		return claudecred.Token{}, false
	}
	t, listed := tokenByID(tokens, id)
	if !listed {
		m.log.WarnContext(ctx, "claude: the draw chose a token not in the list; mounting the default", "token_id", id)
	}
	return t, listed
}

func tokenByID(tokens []claudecred.Token, id string) (claudecred.Token, bool) {
	i := slices.IndexFunc(tokens, func(t claudecred.Token) bool { return t.ID == id })
	if i < 0 {
		return claudecred.Token{}, false
	}
	return tokens[i], true
}

// vessels reads the token a vessel runs on, for its logins row, its limit note and its usage.
type vessels struct {
	cluster moduleapi.Cluster
	keys    moduleapi.PersonCredentials
	chats   moduleapi.ChatPoint
	usage   *sqlc.Queries
	log     *slog.Logger
}

// mounted is the per-user Secret v mounts its token from, whose it is, and the entry it pins.
type mounted struct {
	secret, owner string
	token         claudecred.Token
	pinned        bool
}

func (s *vessels) mounted(ctx context.Context, v *poseidonv1alpha1.Vessel) (mounted, error) {
	for _, ref := range v.Spec.CredentialRefs {
		for key, env := range ref.EnvMapping {
			if env != claudecred.OAuthEnvKey && env != claudecred.APIKeyEnvKey {
				continue
			}
			m := mounted{secret: ref.SecretRef}
			owner, keys, ok, err := s.keys.BySecret(ctx, m.secret)
			if err != nil || !ok {
				return m, err
			}
			m.owner = owner
			m.token, m.pinned = claudecred.Find(claudecred.TokensFromData(keys), key)
			return m, nil
		}
	}
	return mounted{}, nil
}

func (s *vessels) vessel(ctx context.Context, name string) (*poseidonv1alpha1.Vessel, error) {
	var v poseidonv1alpha1.Vessel
	err := s.cluster.Client().Get(ctx, client.ObjectKey{Namespace: s.cluster.SessionsNamespace(), Name: name}, &v)
	return &v, err
}

// limitErrorKinds are the StopFailure matcher values that mean the credential itself ran out.
var limitErrorKinds = map[string]bool{"rate_limit": true, "billing_error": true}

// report tells a chat whose turn died on a usage limit which token hit it and names the window that ran
// out, and keeps the subscription usage an OAuth entry's status line reported.
func (s *vessels) report(ctx context.Context, r moduleapi.AgentReport) *moduleapi.UsageLimit {
	limit := r.Ended && r.Reason == string(poseidonv1alpha1.VesselTurnError) && limitErrorKinds[r.ErrorKind]
	var l limits
	if len(r.RateLimits) > 0 {
		if err := json.Unmarshal(r.RateLimits, &l); err != nil {
			s.log.WarnContext(ctx, "claude: unreadable rate limits", "vessel", r.Chat.Vessel, "err", err)
		}
	}
	if !limit && l.empty() {
		return nil
	}
	var m mounted
	v, err := s.vessel(ctx, r.Chat.Vessel)
	if err == nil {
		m, err = s.mounted(ctx, v)
	}
	if err != nil {
		s.log.WarnContext(ctx, "claude: resolve the vessel's token failed", "vessel", r.Chat.Vessel, "err", err)
	}
	if err != nil || v.Spec.Profile != "" {
		l = limits{}
	}
	var out *moduleapi.UsageLimit
	if limit {
		credential := "this chat's Claude credential"
		if m.pinned {
			credential = "the Claude credential **" + tokenName(m.token) + "**"
		}
		text := "Usage limit reached on " + credential + "."
		if r.ErrorKind == "rate_limit" {
			var weekly bool
			out, weekly = limitWindow(s.readLimits(ctx, m, l), time.Now())
			if weekly {
				text += " This is the weekly limit, which resets " + out.ResetsAt.UTC().Format("Mon 2 Jan 15:04 UTC") +
					"; Poseidon does not continue a chat after a weekly limit."
			}
		}
		if out == nil || out.Window <= 24*time.Hour {
			text += " Wait for the reset, or add an API key under Settings › API keys and switch to it in Context › Logins."
		}
		s.chats.Note(ctx, r.Chat, text,
			moduleapi.ChatAction{Kind: ID + ".limit", URL: "/settings/api-keys", Label: "Claude tokens"})
	}
	if m.pinned && m.token.Mode == claudecred.ModeOAuth {
		if err := recordUsage(ctx, s.usage, m.secret, m.token.ID, l); err != nil {
			s.log.WarnContext(ctx, "claude: record usage failed", "vessel", r.Chat.Vessel, "err", err)
		}
	}
	return out
}

// limitWindow is the window a rate_limit ran out: the weekly one once it is spent, else the 5-hour one, since
// the status line often still shows the last good call's usage. A window that already reset says nothing.
func limitWindow(l limits, now time.Time) (out *moduleapi.UsageLimit, weekly bool) {
	switch {
	case l.SevenDay != nil && l.SevenDay.UsedPercentage >= 99 && l.SevenDay.ResetsAt.After(now):
		return &moduleapi.UsageLimit{ResetsAt: l.SevenDay.ResetsAt, Window: 7 * 24 * time.Hour}, true
	case l.FiveHour != nil && l.FiveHour.ResetsAt.After(now):
		return &moduleapi.UsageLimit{ResetsAt: l.FiveHour.ResetsAt, Window: 5 * time.Hour}, false
	}
	return nil, false
}

// readLimits is the usage the report carried, else the last its token reported; only an OAuth entry has any.
func (s *vessels) readLimits(ctx context.Context, m mounted, l limits) limits {
	if !m.pinned || m.token.Mode != claudecred.ModeOAuth {
		return limits{}
	}
	if !l.empty() {
		return l
	}
	usage, err := readUsage(ctx, s.usage, []claudecred.Token{m.token})
	if err != nil {
		s.log.WarnContext(ctx, "claude: read token usage failed", "token", m.token.ID, "err", err)
	}
	return usage[m.token.ID].limits
}

// tokenName is how the dashboard names an entry.
func tokenName(t claudecred.Token) string {
	if t.Label != "" {
		return t.Label
	}
	mode := string(t.Mode)
	if mode == "" {
		mode = "token"
	}
	id := t.ID
	if len(id) > 6 {
		id = id[:6]
	}
	return mode + " " + id
}

// logins is the Claude token v mounts, as a row of its card's logins: main when the vessel spends it.
func (s *vessels) logins(ctx context.Context, _ moduleapi.Viewer, lv moduleapi.LoginVessel) ([]moduleapi.Login, error) {
	v, err := s.vessel(ctx, lv.Name)
	if err != nil {
		return nil, err
	}
	m, err := s.mounted(ctx, v)
	if err != nil || m.secret == "" {
		return nil, err
	}
	row := moduleapi.Login{Provider: "Claude", Account: "Removed token", Main: needsToken(lv.Sel)}
	if !m.pinned {
		return []moduleapi.Login{row}, nil
	}
	row.Account, row.TokenID, row.Mode = tokenName(m.token), m.token.ID, string(m.token.Mode)
	if m.token.Mode == claudecred.ModeOAuth {
		usage, err := readUsage(ctx, s.usage, []claudecred.Token{m.token})
		if err != nil {
			s.log.WarnContext(ctx, "claude: read token usage failed", "vessel", lv.Name, "err", err)
		}
		row.Usage = usage[m.token.ID].windows()
	}
	return []moduleapi.Login{row}, nil
}
