package github

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/gateway/modules/github/internal/ghclient"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github/renovate"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github/webhook"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
)

const (
	dedupQueryTimeout = 2 * time.Second
	dedupPruneEvery   = time.Minute
)

// sharedDeliveryDedup deduplicates deliveries in Postgres with Forget and one shared memory fallback.
type sharedDeliveryDedup struct {
	pool     *pgxpool.Pool
	table    pgx.Identifier
	ttl      time.Duration
	fallback *webhook.MemoryDedup
	pruned   atomic.Int64
	now      func() time.Time
}

func newSharedDeliveryDedup(pool *pgxpool.Pool, ttl time.Duration, max int) webhook.ForgettableSeer {
	mem := webhook.NewMemoryDedup(ttl, max)
	if pool == nil {
		return mem
	}
	return &sharedDeliveryDedup{
		pool:     pool,
		table:    pgx.Identifier{"github", "webhook_deliveries"},
		ttl:      ttl,
		fallback: mem,
		now:      time.Now,
	}
}

func (s *sharedDeliveryDedup) Seen(key string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), dedupQueryTimeout)
	defer cancel()
	now := s.now()
	s.prune(ctx, now)
	t := s.table.Sanitize()
	err := s.pool.QueryRow(ctx,
		`INSERT INTO `+t+` (key, seen_at) VALUES ($1, $2)
		 ON CONFLICT (key) DO UPDATE SET seen_at = EXCLUDED.seen_at WHERE `+t+`.seen_at < $3
		 RETURNING 1`,
		key, now, now.Add(-s.ttl)).Scan(new(int))
	switch {
	case err == nil:
		return false
	case errors.Is(err, pgx.ErrNoRows):
		return true
	default:
		slog.Warn("github: shared webhook dedup unavailable; using replica memory fallback",
			"table", t, "error", err)
		return s.fallback.Seen(key)
	}
}

func (s *sharedDeliveryDedup) prune(ctx context.Context, now time.Time) {
	last := s.pruned.Load()
	if now.UnixNano()-last < int64(dedupPruneEvery) || !s.pruned.CompareAndSwap(last, now.UnixNano()) {
		return
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM `+s.table.Sanitize()+` WHERE seen_at < $1`,
		now.Add(-s.ttl)); err != nil {
		slog.Warn("github: webhook dedup prune failed", "table", s.table.Sanitize(), "error", err)
	}
}

func (s *sharedDeliveryDedup) Forget(key string) {
	s.fallback.Forget(key)
	ctx, cancel := context.WithTimeout(context.Background(), dedupQueryTimeout)
	defer cancel()
	_, _ = s.pool.Exec(ctx, `DELETE FROM `+s.table.Sanitize()+` WHERE key = $1`, key)
}

// newWebhook builds /webhook/github publishing provider-neutral events onto core's VCS bus.
func newWebhook(
	secret, botLogin string, h moduleapi.Host, gw *ghclient.Client,
	triage *webhook.RenovateTriage, member webhook.OrgMember, people *accounts,
) *webhook.Handler {
	vcs, vp := h.VCS(), h.VCSProvider()
	summon := func(ctx context.Context, prompt, ownerID string) (string, error) {
		return vp.Summon(ctx, ID, prompt, ownerID)
	}
	gh := webhook.NewHandler(secret, botLogin, summon, func(ctx context.Context, ev webhook.PRLinkEvent) error {
		return vcs.PublishPR(ctx, moduleapi.PREvent{
			Provider:      cmp.Or(ev.Provider, ID),
			Repo:          ev.Repo,
			Number:        ev.Number,
			Action:        ev.Action,
			Merged:        ev.Merged,
			Draft:         ev.Draft,
			Branch:        ev.Branch,
			HeadSHA:       ev.HeadSHA,
			Title:         ev.Title,
			BaseRef:       ev.BaseRef,
			URL:           ev.URL,
			Body:          ev.Body,
			Author:        ev.Author,
			AuthorID:      ev.AuthorID,
			AuthorTrusted: ev.AuthorTrusted,
			ClosedByID:    ev.ClosedByID,
		})
	})
	gh.Seen = newSharedDeliveryDedup(h.DB(), time.Hour, 10000)
	gh.Identity = people
	gh.OrgMember = member
	gh.Paused = h.Authz().Paused
	gh.LinkReviewRequest = vcs.PublishReviewRequest
	if gw != nil {
		gh.TeamMembers = gw.ListTeamMembers
		gh.AckComment = func(ctx context.Context, repo string, commentID int64, inline bool) error {
			return gw.ReactToComment(ctx, repo, commentID, inline, "eyes")
		}
	}
	gh.LinkCommitCI = vcs.PublishCommitCI
	gh.LinkPush = func(ctx context.Context, ev webhook.PushLinkEvent) error {
		return vcs.PublishPush(ctx, moduleapi.PushEvent{
			Provider: ID, Repo: ev.Repo, Branch: ev.Branch, SHA: ev.SHA, DefaultBranch: ev.DefaultBranch,
		})
	}
	gh.LinkTag = func(ctx context.Context, ev webhook.TagLinkEvent) error {
		return vcs.PublishTag(ctx, moduleapi.TagEvent{Provider: ID, Repo: ev.Repo, Tag: ev.Tag, SHA: ev.SHA})
	}
	gh.LinkReview = func(ctx context.Context, ev webhook.ReviewLinkEvent) error {
		return vcs.PublishReview(ctx, moduleapi.ReviewEvent{
			Provider: ID, ID: ev.ID, ReviewID: idString(ev.ID), Repo: ev.Repo, Number: ev.Number,
			Branch: ev.Branch, State: ev.State, Body: ev.Body, Reviewer: ev.Reviewer, URL: ev.URL,
			PRTitle: ev.PRTitle, PRURL: ev.PRURL,
		})
	}
	gh.LinkReadyForReview = func(ctx context.Context, ev webhook.ReadyForReviewLinkEvent) error {
		return vcs.PublishReadyForReview(ctx, moduleapi.ReadyForReviewEvent{
			Provider: ID, Repo: ev.Repo, Number: ev.Number, Branch: ev.Branch, PRTitle: ev.PRTitle, PRURL: ev.PRURL,
		})
	}
	gh.LinkAutoMerge = func(ctx context.Context, ev webhook.AutoMergeLinkEvent) error {
		return vcs.PublishAutoMerge(ctx, moduleapi.AutoMergeEvent{
			Provider: ID, Repo: ev.Repo, Number: ev.Number, Enabled: ev.Enabled,
		})
	}
	gh.LinkComment = func(ctx context.Context, ev webhook.CommentLinkEvent) (bool, error) {
		commentID := idString(ev.ID)
		inReplyID := idString(ev.InReplyTo)
		threadID := ""
		if ev.Inline {
			threadID = cmp.Or(inReplyID, commentID)
		}
		return vcs.PublishComment(ctx, moduleapi.CommentEvent{
			Provider: ID, ID: ev.ID, CommentID: commentID, ThreadID: threadID,
			Repo: ev.Repo, Number: ev.Number, PRTitle: ev.PRTitle, PRURL: ev.PRURL,
			Commenter: ev.Commenter, Body: ev.Body, URL: ev.URL,
			Inline: ev.Inline, Path: ev.Path, InReplyTo: ev.InReplyTo, InReplyToID: inReplyID,
		})
	}
	gh.LinkSpawnedPR = func(ctx context.Context, vessel string, ev webhook.CommentLinkEvent) error {
		return vp.LinkSpawned(ctx, ID, vessel, ev.Repo, ev.Number, ev.PRURL)
	}
	if triage != nil {
		vcs.OnCheckSuiteCompleted(triage.CheckSuiteCompleted)
	}
	gh.CheckSuites = checkSuites{VCS: vcs, vp: vp}
	gh.Pipelines = pipelines{VCS: vcs, vp: vp}
	return gh
}

func idString(id int64) string {
	if id == 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}

type checkSuites struct {
	moduleapi.VCS
	vp moduleapi.VCSProvider
}

func (c checkSuites) HearsCheckSuites() bool { return c.vp.HearsCheckSuites() }

type pipelines struct {
	moduleapi.VCS
	vp moduleapi.VCSProvider
}

func (p pipelines) HearsPipelines() bool { return p.vp.HearsPipelines() }

// accounts resolves GitHub actors to the people who linked them, by numeric id; a login is looked
// up once per accountTTL, so a renamed or re-registered login follows its current account.
type accounts struct {
	users  moduleapi.Users
	host   string
	lookup func(ctx context.Context, login string) (int64, error)
	authz  moduleapi.Authz
	log    *slog.Logger

	mu    sync.Mutex
	cache map[string]accountEntry
}

type accountEntry struct {
	id int64
	at time.Time
}

const accountTTL = 15 * time.Minute

func newAccounts(h moduleapi.Host, host string, gw *ghclient.Client) *accounts {
	a := &accounts{users: h.Users(), host: host, authz: h.Authz(), log: h.Logger(), cache: map[string]accountEntry{}}
	if gw != nil {
		a.lookup = gw.UserID
	}
	return a
}

// Person implements webhook.GitHubIdentity.
func (a *accounts) Person(ctx context.Context, login string, id int64) (string, bool) {
	u, ok := a.User(ctx, login, id)
	return u.ID, ok
}

// MayAct implements webhook.GitHubIdentity.
func (a *accounts) MayAct(ctx context.Context, userID string) bool {
	return a != nil && a.authz != nil && userID != "" && a.authz.Can(ctx, userID, moduleapi.CapSpawnVessel)
}

// User is the person who linked login's account (id, when non-zero, is its numeric id).
func (a *accounts) User(ctx context.Context, login string, id int64) (moduleapi.User, bool) {
	if a == nil || a.users == nil {
		return moduleapi.User{}, false
	}
	if id <= 0 {
		id = a.accountID(ctx, login)
	}
	if id <= 0 {
		return moduleapi.User{}, false
	}
	u, ok, err := a.users.ByIdentity(ctx, IdentityKind, a.host, strconv.FormatInt(id, 10))
	if err != nil {
		a.log.WarnContext(ctx, "github: resolving a linked account failed", "login", login, "error", err)
		return moduleapi.User{}, false
	}
	return u, ok
}

func (a *accounts) accountID(ctx context.Context, login string) int64 {
	key := strings.ToLower(strings.TrimSpace(login))
	if key == "" || a.lookup == nil {
		return 0
	}
	a.mu.Lock()
	e, ok := a.cache[key]
	a.mu.Unlock()
	if ok && time.Since(e.at) < accountTTL {
		return e.id
	}
	lctx, cancel := context.WithTimeout(ctx, orgMemberTimeout)
	defer cancel()
	id, err := a.lookup(lctx, login)
	if err != nil && !errors.Is(err, ghclient.ErrNotFound) {
		a.log.WarnContext(ctx, "github: looking up an account id failed", "login", login, "error", err)
		return 0
	}
	a.mu.Lock()
	a.cache[key] = accountEntry{id: id, at: time.Now()}
	a.mu.Unlock()
	return id
}

const (
	orgMemberTTL     = 15 * time.Minute
	orgMemberTimeout = 5 * time.Second
)

type ttlEntry[T any] struct {
	val T
	at  time.Time
}

type ttlCache[T any] struct {
	mu    sync.Mutex
	ttl   time.Duration
	items map[string]ttlEntry[T]
}

func (c *ttlCache[T]) get(key string) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.items[key]
	if !ok || time.Since(e.at) >= c.ttl {
		var zero T
		return zero, false
	}
	return e.val, true
}

func (c *ttlCache[T]) putSince(key string, val T, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.items = map[string]ttlEntry[T]{}
	}
	c.items[key] = ttlEntry[T]{val: val, at: at}
}

// newOrgMember checks org membership via gh, caching answers for orgMemberTTL.
func newOrgMember(gh *ghclient.Client, org string, log *slog.Logger) webhook.OrgMember {
	if gh == nil || org == "" {
		return nil
	}
	cache := &ttlCache[bool]{ttl: orgMemberTTL}
	return func(ctx context.Context, login string) bool {
		key := strings.ToLower(login)
		if member, ok := cache.get(key); ok {
			return member
		}
		began := time.Now()
		ctx, cancel := context.WithTimeout(obs.WithCaller(ctx, obs.CallerOrgMember), orgMemberTimeout)
		defer cancel()
		member, err := gh.OrgMember(ctx, org, login)
		if err != nil {
			log.WarnContext(ctx, "github: org membership check failed", "org", org, "login", login, "err", err)
			return false
		}
		cache.putSince(key, member, began)
		return member
	}
}

// newRenovateTriage wires the failing-bot-PR trigger, or nil unless enabled and a token is set.
func newRenovateTriage(
	h moduleapi.Host, gh *ghclient.Client, ledger *renovate.Store, people *accounts,
) *webhook.RenovateTriage {
	log := h.Logger()
	if !h.Settings().Bool("POSEIDON_RENOVATE_TRIAGE_ENABLED") || gh == nil {
		log.Info("Renovate triage off")
		return nil
	}
	vp, cluster := h.VCSProvider(), h.Cluster()
	return &webhook.RenovateTriage{
		GitHub: renovateGitHub{gh},
		Ledger: ledger,
		Spawn: func(ctx context.Context, prompt, ownerID string) (string, error) {
			return vp.Summon(ctx, ID, prompt, ownerID)
		},
		Identity: people,
		SessionReachable: func(ctx context.Context, name string) bool {
			v, ok, err := cluster.Vessel(ctx, name)
			if err != nil {
				log.WarnContext(ctx, "renovate-triage: reading the earlier session failed; leaving the PR to it",
					"vessel", name, "error", err)
				return true
			}
			return ok && v.Phase != "Failed"
		},
		LinkSpawned: func(ctx context.Context, vessel, repo string, number int, prURL string) error {
			return vp.LinkSpawned(ctx, ID, vessel, repo, number, prURL)
		},
		DefaultOwner: defaultTriageOwner(h.Users(), h.Settings().String("POSEIDON_RENOVATE_TRIAGE_DEFAULT_OWNER")),
		BotLogins:    h.Settings().List("POSEIDON_RENOVATE_BOT_LOGIN"),
	}
}

// defaultTriageOwner resolves the configured default owner's contact email to their person; an
// operator names them by email, and nil means no default.
func defaultTriageOwner(users moduleapi.Users, email string) func(context.Context) (string, bool) {
	if strings.TrimSpace(email) == "" {
		return nil
	}
	return func(ctx context.Context) (string, bool) {
		u, ok, err := users.Lookup(ctx, email)
		return u.ID, ok && err == nil
	}
}

type renovateGitHub struct{ cl *ghclient.Client }

func (g renovateGitHub) PullRequestsForCommit(ctx context.Context, repo, sha string) ([]webhook.RenovatePR, error) {
	prs, err := g.cl.PullRequestsForCommit(obs.WithCaller(ctx, obs.CallerRenovate), repo, sha)
	if err != nil {
		return nil, err
	}
	out := make([]webhook.RenovatePR, 0, len(prs))
	for _, p := range prs {
		out = append(out, webhook.RenovatePR{
			Number: p.Number, State: p.State, Author: p.Author, Title: p.Title,
			URL: p.URL, HeadRef: p.HeadRef, HeadSHA: p.HeadSHA,
		})
	}
	return out, nil
}

func (g renovateGitHub) CommitAuthorLogin(ctx context.Context, repo, sha string) (string, error) {
	return g.cl.CommitAuthorLogin(obs.WithCaller(ctx, obs.CallerRenovate), repo, sha)
}

func (g renovateGitHub) RenovateOwners(ctx context.Context, repo string) (webhook.RenovateOwners, error) {
	read := func(ctx context.Context, repo, path string) ([]byte, error) {
		return g.cl.FileContent(ctx, repo, "", path)
	}
	return webhook.LoadRenovateOwners(obs.WithCaller(ctx, obs.CallerRenovate), read, repo)
}
