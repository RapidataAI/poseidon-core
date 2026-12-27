// Package github is the GitHub VCS provider module: OAuth credentials, App installation tokens,
// vcsapi.Provider, /webhook/github, Renovate triage, and the external-PR sweeper.
package github

import (
	"cmp"
	"context"
	"embed"
	"errors"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/gateway/modules/github/internal/ghapp"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github/internal/ghclient"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github/internal/ghinstall"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github/internal/githubapp"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github/prsync"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github/renovate"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github/webhook"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vcsapi"
)

//go:embed migrations/*.sql
var migrations embed.FS

// ID names the module's schema, Helm key, provider id, and dashboard module.
const ID = "github"

const defaultHost = "github.com"

// pollOnlyInterval is the sweep period without a webhook, when polling is how a merge is heard.
const pollOnlyInterval = 5 * time.Minute

type module struct {
	// testGateway injects a *ghclient.Client in unit tests; nil builds one from env/App.
	testGateway *ghclient.Client
}

// New returns the GitHub VCS provider module.
func New() moduleapi.Module { return module{} }

func (module) Manifest() moduleapi.Manifest {
	files, err := fs.Sub(migrations, "migrations")
	if err != nil {
		panic(err)
	}
	return moduleapi.Manifest{
		ID:                   ID,
		Title:                "GitHub",
		Owners:               []string{"@LucStr"},
		Seams:                []moduleapi.Seam{moduleapi.SeamCredentials, moduleapi.SeamVCSProvider},
		VCSProvider:          true,
		LegacyCredentialKeys: []string{"GITHUB_TOKEN"},
		Migrations:           files,
		Paths: moduleapi.Paths{
			Dashboard: []string{"/api/user/credentials/github"},
			Page:      []string{"/auth/github/callback"},
			Webhook:   []string{"/webhook/github"},
		},
		Settings: []moduleapi.Setting{
			{Env: "GITHUB_BOT_LOGIN", Kind: moduleapi.SettingString},
			{Env: "GITHUB_HOST", Kind: moduleapi.SettingString},
			{Env: "GITHUB_TOKEN", Kind: moduleapi.SettingString, Secret: true},
			{Env: "GITHUB_WEBHOOK_SECRET", Kind: moduleapi.SettingString, Secret: true},
			{Env: "POSEIDON_EXTERNAL_PR_SYNC_INTERVAL", Kind: moduleapi.SettingDuration},
			{Env: "POSEIDON_GITHUB_API_BASE_URL", Kind: moduleapi.SettingURL},
			{Env: "POSEIDON_GITHUB_APP_ALLOW_ORG_FALLBACK", Kind: moduleapi.SettingBool},
			{Env: "POSEIDON_GITHUB_APP_CLIENT_ID", Kind: moduleapi.SettingString},
			{Env: "POSEIDON_GITHUB_APP_CLIENT_SECRET", Kind: moduleapi.SettingString, Secret: true},
			{Env: "POSEIDON_GITHUB_APP_ID", Kind: moduleapi.SettingString},
			{Env: "POSEIDON_GITHUB_APP_PERMISSIONS", Kind: moduleapi.SettingJSON},
			{Env: "POSEIDON_GITHUB_APP_PRIVATE_KEY", Kind: moduleapi.SettingString, Secret: true},
			{Env: "POSEIDON_GITHUB_APP_REDIRECT_URL", Kind: moduleapi.SettingURL},
			{Env: "POSEIDON_GITHUB_APP_REPO_SCOPE", Kind: moduleapi.SettingString},
			{Env: "POSEIDON_GITHUB_APP_SLUG", Kind: moduleapi.SettingString},
			{Env: "POSEIDON_GIT_AUTHOR_EMAIL", Kind: moduleapi.SettingString},
			{Env: "POSEIDON_GIT_AUTHOR_NAME", Kind: moduleapi.SettingString},
			{Env: "POSEIDON_RENOVATE_BOT_LOGIN", Kind: moduleapi.SettingList, Default: "renovate[bot]"},
			{Env: "POSEIDON_RENOVATE_TRIAGE_DEFAULT_OWNER", Kind: moduleapi.SettingString},
			{Env: "POSEIDON_RENOVATE_TRIAGE_ENABLED", Kind: moduleapi.SettingBool},
			{Env: "POSEIDON_REPOS_APP_ID", Kind: moduleapi.SettingString},
			{Env: "POSEIDON_REPOS_APP_PRIVATE_KEY", Kind: moduleapi.SettingString, Secret: true},
		},
	}
}

func (m module) Provision(_ context.Context, h moduleapi.Host) error {
	log, vp := h.Logger(), h.VCSProvider()
	host, apiBase := githubHostConfig(h.Getenv)
	settings := h.Settings()

	oauthCfg, err := githubapp.ConfigFromEnvFunc(h.Getenv)
	if err != nil {
		return err
	}
	var oauthClient *githubapp.Client
	if oauthCfg != nil {
		oauthClient = githubapp.NewClient(*oauthCfg, nil)
	}

	people := newPersonCreds(h.PersonCredentials(), h.Fanout(), oauthClient, host, apiBase, log)
	people.users = h.Users()
	registerCredentialRoutes(h, people, oauthClient, apiBase)

	instCfg, err := ghinstall.ConfigFromEnv(h.Getenv)
	if err != nil {
		return err
	}
	var installs *ghinstall.Service
	if instCfg != nil {
		if instCfg.Org == "" {
			instCfg.Org = vp.PrimaryNamespace()
		}
		installs, err = ghinstall.NewWithVault(*instCfg, h.Vault(), people.UserToken, pgAdvisoryLocker(h.DB()), h.Metrics(),
			ghinstall.WithSecretPublisher(vp))
		if err != nil {
			return err
		}
		people.onAccountChange = func(ctx context.Context, email string) {
			if rerr := installs.RevokeOwner(ctx, email); rerr != nil {
				log.WarnContext(ctx, "github: failed to revoke workload tokens on account change", "email", email, "error", rerr)
			}
		}
		people.onEvict = installs.EvictOwnerCache
		people.onRefresh = installs.ClearRepoCache
		h.Worker("token-renewer", func(ctx context.Context) {
			renewRunningVesselTokens(ctx, installs, h.Cluster(), log)
		})
		h.Vessels().OnStop(func(ctx context.Context, vessel string) {
			if rerr := installs.Revoke(ctx, vessel); rerr != nil {
				log.WarnContext(ctx, "github: failed to revoke workload tokens on vessel stop", "vessel", vessel, "error", rerr)
			}
		})
	}

	var reposApp *ghapp.App
	reposID, reposKey := settings.String("POSEIDON_REPOS_APP_ID"), settings.String("POSEIDON_REPOS_APP_PRIVATE_KEY")
	if reposID != "" && strings.TrimSpace(reposKey) != "" {
		reposApp, err = ghapp.New(reposID, []byte(reposKey), apiBase)
		if err != nil {
			return err
		}
	}

	gw := m.testGateway
	if gw == nil {
		token := strings.TrimSpace(settings.String("GITHUB_TOKEN"))
		gw = buildGatewayClient(installs, token, vp.PrimaryNamespace(), host, apiBase)
	}

	prov := &provider{
		host:             host,
		apiBaseURL:       apiBase,
		defaultNamespace: vp.PrimaryNamespace(),
		gateway:          gw,
		people:           people,
		installs:         installs,
		appOps:           newAppOps(installs.App(), reposApp, apiBase),
	}

	vcsapi.Offer(h.Services(), prov)
	vp.OpenPRs(prov)
	vp.RegisterHints(prov.Hints)
	if installs != nil {
		vp.RegisterWorkloadTokens(workloadTokenAdapter{p: prov})
	}

	noWebhook := !settings.Has("GITHUB_WEBHOOK_SECRET")
	org := vp.PrimaryNamespace()
	marks := prsync.NewWatermarkStore(h.DB())

	botLogin := settings.String("GITHUB_BOT_LOGIN")
	member := newOrgMember(gw, org, log)
	actors := newAccounts(h, host, gw)
	prov.actors = actors

	if secret := settings.String("GITHUB_WEBHOOK_SECRET"); secret != "" {
		triage := newRenovateTriage(h, gw, renovate.New(h.DB()), actors)
		wh := newWebhook(secret, botLogin, h, gw, triage, member, actors)
		h.Webhook().Handle("/webhook/github", wh)
		log.Info("GitHub webhook enabled at /webhook/github", "botLogin", botLogin)
	} else {
		log.Info("GitHub webhook disabled (GITHUB_WEBHOOK_SECRET not set)")
	}
	registerSweeper(h, gw, marks, botLogin, member, actors, noWebhook)
	return nil
}

// buildGatewayClient builds the gateway's read client; a static PAT is used only when the App is
// unconfigured or not installed on the target owner, never to mask an arbitrary mint error.
func buildGatewayClient(installs *ghinstall.Service, pat, defaultOwner, host, apiBase string) *ghclient.Client {
	if installs != nil {
		src := func(ctx context.Context, owner string) (string, error) {
			tok, err := installs.GatewayToken(ctx, owner)
			if err == nil {
				return tok, nil
			}
			if errors.Is(err, ghinstall.ErrNoInstallation) && pat != "" {
				return pat, nil
			}
			return "", err
		}
		cl := ghclient.NewWithSource(src, defaultOwner, apiBase, nil)
		cl.SetHost(host)
		return cl
	}
	if pat == "" {
		return nil
	}
	cl := ghclient.New(pat, apiBase, nil)
	cl.SetHost(host)
	return cl
}

func registerCredentialRoutes(h moduleapi.Host, people *personCreds, oauthClient *githubapp.Client, apiBase string) {
	h.Credentials().Overlay(moduleapi.CredentialsOverlay{
		Keys: []string{"hasGitHub", "githubLogin", "githubSource", "githubAppAvailable"},
		Read: func(ctx context.Context, v moduleapi.Viewer) (map[string]any, error) {
			st, err := people.Status(ctx, v.UserID)
			if err != nil {
				return nil, err
			}
			out := map[string]any{
				"hasGitHub":          st.HasGitHub,
				"githubAppAvailable": oauthClient != nil,
			}
			if st.Login != "" {
				out["githubLogin"] = st.Login
			}
			if st.Source != "" {
				out["githubSource"] = st.Source
			}
			return out, nil
		},
	})

	h.Dashboard().HandleFunc("DELETE /api/user/credentials/github", func(w http.ResponseWriter, r *http.Request) {
		v, ok := moduleapi.ViewerFromContext(r.Context())
		if !ok || v.UserID == "" {
			http.Error(w, "not authenticated", http.StatusUnauthorized)
			return
		}
		if err := people.Disconnect(r.Context(), v.UserID); err != nil {
			h.Logger().ErrorContext(r.Context(), "github: disconnect failed", "email", v.Email, "error", err)
			http.Error(w, "failed to disconnect GitHub", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	if oauthClient != nil {
		loginFn := func(ctx context.Context, tok string) (githubapp.Account, error) {
			return resolveGitHubAccount(ctx, apiBase, nil, tok)
		}
		oauthHandler := githubapp.NewHandler(oauthClient, people.SaveOAuth, loginFn)
		h.Page().HandleFunc("GET /api/user/credentials/github/authorize", oauthHandler.HandleAuthorize)
		h.Page().HandleFunc("GET /auth/github/callback", oauthHandler.HandleCallback)
	} else {
		unconfigured := func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "GitHub App OAuth is not configured on this gateway", http.StatusNotImplemented)
		}
		h.Page().HandleFunc("GET /api/user/credentials/github/authorize", unconfigured)
		h.Page().HandleFunc("GET /auth/github/callback", unconfigured)
	}
}

func githubHostConfig(getenv func(string) string) (host, apiBase string) {
	rawHost := cmp.Or(
		strings.TrimSpace(getenv("POSEIDON_VCS_HOST")),
		strings.TrimSpace(getenv("GITHUB_HOST")),
		defaultHost,
	)
	host = strings.TrimRight(strings.TrimPrefix(strings.TrimPrefix(rawHost, "https://"), "http://"), "/")
	if host == "" {
		host = defaultHost
	}
	apiBase = strings.TrimRight(strings.TrimSpace(getenv("POSEIDON_GITHUB_API_BASE_URL")), "/")
	if apiBase == "" {
		if host == defaultHost {
			apiBase = ghclient.DefaultBaseURL
		} else {
			apiBase = "https://" + host + "/api/v3"
		}
	}
	return host, apiBase
}

// lockCleanupTimeout bounds releasing an advisory lock after the caller's context has ended.
const lockCleanupTimeout = 5 * time.Second

// pgAdvisoryLocker serializes a key across replicas with a session-level advisory lock, outside any
// transaction: a mint's HTTP round trip never holds a transaction open.
func pgAdvisoryLocker(pool *pgxpool.Pool) ghinstall.Locker {
	if pool == nil {
		return nil
	}
	return func(ctx context.Context, key string, fn func(context.Context) error) error {
		conn, err := pool.Acquire(ctx)
		if err != nil {
			return err
		}
		defer conn.Release()
		if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, key); err != nil {
			// A wait cancelled as the lock was granted leaves it held: end the session with it.
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockCleanupTimeout)
			defer cancel()
			_ = conn.Conn().Close(cctx)
			return err
		}
		defer func() {
			var released bool
			uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockCleanupTimeout)
			defer cancel()
			err := conn.QueryRow(uctx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, key).Scan(&released)
			if err != nil || !released {
				// A lock still held would outlive this call on a pooled connection; closing it ends the session.
				_ = conn.Conn().Close(uctx)
			}
		}()
		return fn(ctx)
	}
}

// registerSweeper polls the PRs no webhook reports: those outside the org, or every PR when
// the gateway has no webhook (a LAN-only install), then on the shorter pollOnlyInterval.
func registerSweeper(
	h moduleapi.Host, gw *ghclient.Client, marks prsync.Marks, botLogin string, member webhook.OrgMember,
	actors *accounts, noWebhook bool,
) {
	log := h.Logger()
	every := prsync.DefaultInterval
	if noWebhook {
		every = pollOnlyInterval
	}
	if s := h.Settings(); s.Has("POSEIDON_EXTERNAL_PR_SYNC_INTERVAL") {
		every = s.Duration("POSEIDON_EXTERNAL_PR_SYNC_INTERVAL")
	}
	org := h.VCSProvider().PrimaryNamespace()
	switch {
	case every <= 0:
		log.Info("external PR sweeper disabled (POSEIDON_EXTERNAL_PR_SYNC_INTERVAL=0)")
		return
	case gw == nil:
		log.Info("external PR sweeper disabled (no GitHub App and no GITHUB_TOKEN)")
		return
	case org == "" && !noWebhook:
		log.Info("external PR sweeper disabled (no primary VCS namespace configured)")
		return
	}
	sweeper := prsync.New(gw, h.VCSProvider(), marks, h.VCS(), prsync.Config{
		Org: org, Everywhere: noWebhook, BotLogin: botLogin, Identity: actors,
		OrgMember: member, Interval: every, Log: log,
	})
	if sweeper == nil {
		return
	}
	h.Worker("external-pr-sweeper", sweeper.Run)
	h.VCS().OnPRLinked(func(ctx context.Context, ev moduleapi.PRLinked) error {
		if !ev.Verified || (ev.Provider != "" && ev.Provider != ID) {
			return nil
		}
		// A PR the webhook covers, or one a vessel only reported, gets no watermark: a sweep seeds it past its history.
		if owner, _, _ := strings.Cut(ev.Repo, "/"); !noWebhook && strings.EqualFold(owner, org) {
			return nil
		}
		return marks.SeedWatermark(ctx, ev.Repo, ev.Number, ev.URL)
	})
}
