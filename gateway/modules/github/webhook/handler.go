// Package webhook handles GitHub App webhooks: an @poseidon mention spawns a Vessel on the
// comment, and PR, push, review, comment and CI events go out to the module's callbacks.
package webhook

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/bg"
	"github.com/RapidataAI/poseidon-core/pkg/dedup"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
	"github.com/RapidataAI/poseidon-core/pkg/webhooksig"
)

const providerID = "github"

// ForgettableSeer is a dedup.Seer that can release a key when background enqueue fails.
type ForgettableSeer interface {
	dedup.Seer
	Forget(key string)
}

// MemoryDedup is an in-process ForgettableSeer with a sliding TTL and size cap.
type MemoryDedup struct {
	mu   sync.Mutex
	ttl  time.Duration
	max  int
	seen map[string]time.Time
	now  func() time.Time
}

// NewMemoryDedup returns a MemoryDedup retaining keys for ttl, capped at max entries.
func NewMemoryDedup(ttl time.Duration, max int) *MemoryDedup {
	if max < 1 {
		max = 1
	}
	return &MemoryDedup{ttl: ttl, max: max, seen: map[string]time.Time{}, now: time.Now}
}

// Seen records key and reports whether it was already recorded within ttl.
func (m *MemoryDedup) Seen(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if t, ok := m.seen[key]; ok && now.Sub(t) < m.ttl {
		m.seen[key] = now
		return true
	}
	for k, t := range m.seen {
		if now.Sub(t) >= m.ttl {
			delete(m.seen, k)
		}
	}
	if len(m.seen) >= m.max {
		clear(m.seen)
	}
	m.seen[key] = now
	return false
}

// Forget removes key so a redelivery is accepted.
func (m *MemoryDedup) Forget(key string) {
	m.mu.Lock()
	delete(m.seen, key)
	m.mu.Unlock()
}

// SessionSpawner creates an interactive Vessel and returns its name. It mirrors
// web.Handler.CreateInteractiveSession so we don't import the web package (and
// its k8s-client weight) into tests.
type SessionSpawner func(ctx context.Context, prompt, ownerID string) (string, error)

// GitHubIdentity resolves a GitHub account to the person who linked it in Poseidon, by its numeric
// id (id when the payload has it, else looked up from login); ok is false when nobody linked it.
type GitHubIdentity interface {
	Person(ctx context.Context, login string, id int64) (userID string, ok bool)
	// MayAct reports whether userID's role lets them start work, which a linked account alone does not prove.
	MayAct(ctx context.Context, userID string) bool
}

// OrgMember reports whether a GitHub login belongs to the org Poseidon works for.
type OrgMember func(ctx context.Context, login string) bool

// PRLinkEvent is a pull_request lifecycle event handed to the PRLinker.
type PRLinkEvent struct {
	Provider      string
	Repo          string
	Number        int
	Action        string
	Merged        bool
	Draft         bool
	Branch        string
	HeadSHA       string
	Title         string
	BaseRef       string
	URL           string
	Body          string
	Author        string
	AuthorID      string
	AuthorTrusted bool
	ClosedByID    string
}

// PRLinker advances the work-state of the vessel linked to a PR. nil disables
// pull_request lifecycle tracking (only the review_requested spawn path runs).
type PRLinker func(ctx context.Context, ev PRLinkEvent) error

// PushLinkEvent is a branch tip moving to a new commit, handed to the
// PushLinker so it can track the head commit of a child's open PR when that child
// pushes to its open PR's branch (a transition pull_request events don't carry).
type PushLinkEvent struct {
	Repo          string // "owner/name"
	Branch        string // head ref, refs/heads/ stripped
	SHA           string // new tip commit (the "after" SHA)
	DefaultBranch string // the repo's default branch, so a push to it (a base move) can be told from a PR-branch push
}

// PushLinker records a moved branch tip on the vessel that owns the open PR for
// it. nil disables push tracking. Set as a field rather than a constructor arg
// so existing NewHandler call sites are undisturbed.
type PushLinker func(ctx context.Context, ev PushLinkEvent) error

// TagLinkEvent is a tag pushed or moved to a commit.
type TagLinkEvent struct {
	Repo string // "owner/name"
	Tag  string // refs/tags/ stripped
	SHA  string
}

// TagLinker hears every pushed tag. nil drops tag pushes.
type TagLinker func(ctx context.Context, ev TagLinkEvent) error

// ReviewLinkEvent is a pull_request_review (submitted) event handed to the
// ReviewLinker so it can wake the vessel that owns the PR and feed it the
// review to react to. Plain struct (no k8s types), mirroring PRLinkEvent.
type ReviewLinkEvent struct {
	ID       int64  // the review's id
	Repo     string // "owner/name"
	Number   int    // PR number
	Branch   string // PR head ref
	State    string // approved | changes_requested | commented | dismissed
	Body     string // review summary text (may be empty)
	Reviewer string // login of the reviewer
	URL      string // review html_url
	PRTitle  string // PR title
	PRURL    string // PR html_url
}

// ReviewLinker wakes the vessel linked to a PR and injects a posted review for
// it to react to. nil disables review-wake handling. Set as a field rather than
// a constructor arg so existing NewHandler call sites are undisturbed.
type ReviewLinker func(ctx context.Context, ev ReviewLinkEvent) error

// ReadyForReviewLinkEvent is a pull_request `ready_for_review` event handed to
// the ReadyForReviewLinker: a PR left draft state (the initiator's sign-off).
// Plain struct (no k8s types), mirroring ReviewLinkEvent.
type ReadyForReviewLinkEvent struct {
	Repo    string // "owner/name"
	Number  int    // PR number
	Branch  string // PR head ref
	PRTitle string // PR title
	PRURL   string // PR html_url
}

// ReadyForReviewLinker wakes the vessel linked to a PR when it flips from draft
// to ready-for-review, so an approval that landed while the PR was still a draft
// — held back by the draft merge-gate — is re-evaluated now that the gate is
// cleared and can finally land. nil disables ready-for-review wake handling. Set
// as a field rather than a constructor arg so existing NewHandler call sites are
// undisturbed.
type ReadyForReviewLinker func(ctx context.Context, ev ReadyForReviewLinkEvent) error

// AutoMergeLinkEvent is a pull_request `auto_merge_enabled` (Enabled) or `auto_merge_disabled` event.
type AutoMergeLinkEvent struct {
	Repo    string
	Number  int
	Enabled bool
}

// AutoMergeLinker hands an auto-merge change to whoever parks the PR's chat. nil disables it.
type AutoMergeLinker func(ctx context.Context, ev AutoMergeLinkEvent) error

// CommentLinkEvent is a single comment posted on a PR — a top-level conversation
// comment (issue_comment) or an inline diff comment (pull_request_review_comment),
// as opposed to a formal review with an approve/request-changes verdict. Handed
// to the CommentLinker so it can wake the vessel that owns the PR and feed the
// comment in. Plain struct (no k8s types), mirroring ReviewLinkEvent.
type CommentLinkEvent struct {
	ID        int64  // the comment's id
	InReplyTo int64  // the inline comment this one answers; 0 for a thread's first
	Repo      string // "owner/name"
	Number    int    // PR number
	PRTitle   string // PR title
	PRURL     string // PR html_url
	Commenter string // login of the comment author
	Body      string // comment text
	URL       string // comment html_url
	Inline    bool   // true for a diff-line comment, false for a conversation comment
	Path      string // file path for an inline comment (empty otherwise)
}

// CommentLinker wakes the vessel linked to a PR and injects a posted comment for
// it to react to, returning whether a matching vessel was found and notified.
// When it reports false (no vessel owns the PR), the handler falls back to the
// @poseidon-mention spawn path. nil disables comment-forwarding entirely. Set as
// a field rather than a constructor arg so existing NewHandler call sites are
// undisturbed.
type CommentLinker func(ctx context.Context, ev CommentLinkEvent) (bool, error)

// CheckSuitePublisher takes completed check suites on the background pool; *vcsbus.Bus is one.
type CheckSuitePublisher interface {
	HearsCheckSuites() bool
	PublishCheckSuiteCompleted(ctx context.Context, ev moduleapi.CheckSuiteEvent) error
}

// PipelinePublisher publishes CI pipeline run and job events while any subscriber listens.
type PipelinePublisher interface {
	HearsPipelines() bool
	PublishPipelineRun(ctx context.Context, ev moduleapi.PipelineRunEvent) error
	PublishPipelineJob(ctx context.Context, ev moduleapi.PipelineJobEvent) error
}

// SpawnPRLinker records the PR a freshly-spawned vessel was summoned to, so
// subsequent PR webhooks (reviews, comments, lifecycle) route back into that
// vessel instead of spawning a new one each time. Without it, an @poseidon
// comment on a PR no vessel owns spawns a vessel that is never linked to the PR
// — the in-pod `gh pr create` hook only fires when the agent *opens* a PR, never
// when it's summoned onto an existing one — so the next comment finds no owner
// and spawns yet another vessel. nil disables linking (the spawn still happens).
// Set as a field rather than a constructor arg so existing NewHandler call sites
// are undisturbed.
type SpawnPRLinker func(ctx context.Context, vesselName string, ev CommentLinkEvent) error

// Handler verifies GitHub webhook signatures and dispatches supported events.
type Handler struct {
	secret   []byte
	botLogin string
	spawn    SessionSpawner
	linkPR   PRLinker
	// Identity resolves an actor to the person who linked their GitHub account; a vessel only
	// spawns for a linked actor. nil links nobody.
	Identity GitHubIdentity
	// OrgMember lets Trusted admit an org member who linked no account; nil admits none.
	OrgMember OrgMember
	// Paused refuses an actor's mention or review request while maintenance is on, answering
	// GitHub 503 with its text (moduleapi.Authz.Paused). nil never refuses.
	Paused func(ctx context.Context, userID string) error
	// LinkPush, when set, receives push events so the gateway can refresh a
	// recorded head SHA of a child's open PR. Optional.
	LinkPush PushLinker
	// LinkTag, when set, receives tag pushes. Optional.
	LinkTag TagLinker
	// LinkReview, when set, receives submitted pull_request_review events so
	// the gateway can wake the vessel that owns the PR and feed it the review.
	// Optional.
	LinkReview ReviewLinker
	// LinkReadyForReview, when set, wakes the vessel that owns a PR when it flips
	// from draft to ready-for-review, prompting it to merge if the PR is already
	// approved with green gates — the transition that lets an approval received
	// while the PR was still a draft finally land. Optional.
	LinkReadyForReview ReadyForReviewLinker
	// LinkAutoMerge, when set, hears auto-merge armed or cancelled on a PR. Optional.
	LinkAutoMerge AutoMergeLinker
	// LinkComment, when set, receives plain comments posted on a PR (conversation
	// or inline) that @mention poseidon, so the gateway can wake the vessel that
	// owns the PR and feed the comment in. A mentioning comment on a PR no vessel
	// owns falls through to the mention-spawn path. Optional.
	LinkComment CommentLinker
	// LinkSpawnedPR links a freshly-spawned vessel to the PR it was summoned to
	// (see SpawnPRLinker) so later events on that PR reach it. Optional.
	LinkSpawnedPR SpawnPRLinker
	// AckComment marks a comment a vessel picked up, so its author sees it arrived wherever it routed. Optional.
	AckComment func(ctx context.Context, repo string, commentID int64, inline bool) error
	// CheckSuites, when set, hears every completed check suite while it HearsCheckSuites
	// (Renovate triage subscribes there). Optional.
	CheckSuites CheckSuitePublisher
	// LinkCommitCI publishes CommitCIEvent on check_run, commit status, and check_suite webhooks.
	LinkCommitCI func(ctx context.Context, ev moduleapi.CommitCIEvent) error
	// LinkReviewRequest publishes ReviewRequestEvent on review_requested and review_request_removed.
	LinkReviewRequest func(ctx context.Context, ev moduleapi.ReviewRequestEvent) error
	// Pipelines hears every workflow_run and workflow_job. Optional.
	Pipelines PipelinePublisher
	// TeamMembers expands an org team slug into member logins for LinkReviewRequest fan-out.
	TeamMembers func(ctx context.Context, org, slug string) ([]string, error)
	// Seen deduplicates redelivered webhooks by X-GitHub-Delivery; set a dedup.Shared
	// when several replicas serve the webhook. Defaults to this process alone.
	Seen dedup.Seer
	// pool bounds the per-event spawn/link goroutines (each does k8s work) and
	// recovers panics so a malformed payload can't crash the gateway.
	pool *bg.Pool
}

// NewHandler returns an http.Handler that validates GitHub webhook signatures
// using secret and spawns Vessels for @poseidon mentions via spawn. botLogin is
// the GitHub App's bot user login (e.g. "poseidon-bot[bot]"); when set, the
// handler also fires on review_requested pull_request events where the
// requested reviewer matches. Empty disables reviewer-add handling.
//
// linkPR, when non-nil, receives pull_request opened/closed/reopened events so
// the gateway can advance the work-state of the vessel that owns the PR. nil
// skips lifecycle tracking.
func NewHandler(secret, botLogin string, spawn SessionSpawner, linkPR PRLinker) *Handler {
	return &Handler{
		secret:   []byte(secret),
		botLogin: strings.ToLower(botLogin),
		spawn:    spawn,
		linkPR:   linkPR,
		Seen:     NewMemoryDedup(time.Hour, 10000),
		pool:     bg.New("github", githubMaxConcurrent, githubMaxInFlight),
	}
}

// SetPool replaces the background worker pool (for testing overload handling).
func (h *Handler) SetPool(p *bg.Pool) {
	if p != nil {
		h.pool = p
	}
}

func (h *Handler) alreadySeen(delivery string) bool {
	return delivery != "" && h.Seen != nil && h.Seen.Seen(delivery)
}

func (h *Handler) forgetDelivery(delivery string) {
	if delivery == "" || h.Seen == nil {
		return
	}
	if f, ok := h.Seen.(ForgettableSeer); ok {
		f.Forget(delivery)
	}
}

// person is the users.id of the person who linked login's GitHub account; ok is false when nobody did.
func (h *Handler) person(ctx context.Context, login string, id int64) (string, bool) {
	if h.Identity == nil || login == "" {
		return "", false
	}
	return h.Identity.Person(ctx, login, id)
}

// refusePaused answers 503 with the maintenance notice when login's person is paused.
func (h *Handler) refusePaused(w http.ResponseWriter, r *http.Request, login string, accountID int64) bool {
	if h.Paused == nil {
		return false
	}
	userID, _ := h.person(r.Context(), login, accountID)
	err := h.Paused(r.Context(), userID)
	if err == nil {
		return false
	}
	slog.InfoContext(r.Context(), "github: refused during maintenance", "login", login)
	http.Error(w, err.Error(), http.StatusServiceUnavailable)
	return true
}

// Trusted reports whether a GitHub actor's text may reach a vessel: the repo's owner, a member or
// collaborator, a Poseidon member who linked the account, or a member of the org.
// accountID is the payload's immutable id for login; 0 looks the login up.
func Trusted(ctx context.Context, id GitHubIdentity, member OrgMember, login string, accountID int64,
	association string,
) bool {
	switch strings.ToUpper(association) {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return true
	}
	if id != nil {
		if userID, ok := id.Person(ctx, login, accountID); ok && id.MayAct(ctx, userID) {
			return true
		}
	}
	// author_association can miss a private org membership on a public repo, so ask GitHub.
	return member != nil && member(ctx, login)
}

// admits applies Trusted to one delivery, logging the one it drops.
func (h *Handler) admits(ctx context.Context, repo string, number int, login string, accountID int64,
	association string,
) bool {
	if Trusted(ctx, h.Identity, h.OrgMember, login, accountID, association) {
		return true
	}
	slog.InfoContext(ctx, "github: dropping text from an untrusted actor",
		"repo", repo, "number", number, "login", login, "association", association)
	return false
}

// Bounds on concurrent webhook-triggered spawn/link tasks, and the per-task
// timeout that replaces the old context.Background() (so a hung k8s call can't
// leak a goroutine forever or outlive a shutdown). maxInFlight is a backstop.
const (
	githubMaxConcurrent = 16
	githubMaxInFlight   = 256
	githubTaskTimeout   = 60 * time.Second
)

// GitHub webhook event types and PR action / comment-kind values we branch on.
const (
	eventPRReviewComment      = "pull_request_review_comment"
	prActionOpened            = "opened"
	prActionClosed            = "closed"
	prActionReadyForReview    = "ready_for_review"
	prActionAutoMergeEnabled  = "auto_merge_enabled"
	prActionAutoMergeDisabled = "auto_merge_disabled"
	prActionReviewRequested   = "review_requested"
	commentKindIssue          = "issue"
)

// mention matches a leading `@poseidon` token — at the start of the body or
// after whitespace — so `@poseidonsomething` doesn't trigger.
var mention = regexp.MustCompile(`(?i)(^|\s)@poseidon\b`)

// MentionsBot reports whether a comment body summons Poseidon. Exported so the
// external-PR poller gates a comment exactly as this webhook path does.
func MentionsBot(body string) bool { return mention.MatchString(body) }

type commentEvent struct {
	Action  string `json:"action"`
	Comment struct {
		ID                int64  `json:"id"`
		Body              string `json:"body"`
		AuthorAssociation string `json:"author_association"`
		User              struct {
			Login string `json:"login"`
			ID    int64  `json:"id"`
		} `json:"user"`
		HTMLURL string `json:"html_url"`
		Path    string `json:"path"` // file path on an inline review comment
		// InReplyToID is set (non-zero) when this is a reply within an existing
		// inline review-comment thread, rather than the thread's root comment.
		// Present only on pull_request_review_comment events.
		InReplyToID int64 `json:"in_reply_to_id"`
	} `json:"comment"`
	Issue struct {
		Number  int    `json:"number"`
		Title   string `json:"title"`
		HTMLURL string `json:"html_url"`
		User    struct {
			Login string `json:"login"` // PR/issue author
		} `json:"user"`
		PullRequest *struct {
			URL string `json:"url"`
		} `json:"pull_request,omitempty"`
	} `json:"issue"`
	PullRequest struct {
		Number  int    `json:"number"`
		Title   string `json:"title"`
		HTMLURL string `json:"html_url"`
		User    struct {
			Login string `json:"login"` // PR author
		} `json:"user"`
	} `json:"pull_request"`
	Repository struct {
		FullName string `json:"full_name"`
		HTMLURL  string `json:"html_url"`
	} `json:"repository"`
	Sender struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"sender"`
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 5<<20)) // 5 MiB cap
	if err != nil {
		slog.ErrorContext(r.Context(), "github: failed to read body", "error", err)
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	if !webhooksig.Valid(h.secret, r.Header.Get("X-Hub-Signature-256"), body) {
		slog.WarnContext(r.Context(), "github: signature verification failed", "delivery", r.Header.Get("X-GitHub-Delivery"))
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}

	event := r.Header.Get("X-GitHub-Event")
	delivery := r.Header.Get("X-GitHub-Delivery")

	switch event {
	case "workflow_run":
		h.handleWorkflowRun(w, r, body)
		return
	case "workflow_job":
		h.handleWorkflowJob(w, r, body)
		return
	case "ping":
		w.WriteHeader(http.StatusOK)
		fmt.Fprintln(w, "pong")
		return
	case "issue_comment", eventPRReviewComment:
		h.handleComment(w, r, body, event, delivery)
		return
	case "pull_request":
		h.handlePullRequest(w, r, body, delivery)
		return
	}

	if h.alreadySeen(delivery) {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	switch event {
	case "pull_request_review":
		h.handlePullRequestReview(w, r, body, delivery)
		return
	case "push":
		h.handlePush(w, r, body, delivery)
		return
	case "check_suite", "check_run", "status":
		h.handleCIStatus(w, r, body, event, delivery)
		return
	default:
		slog.DebugContext(r.Context(), "github: ignoring event", "event", event, "delivery", delivery)
		w.WriteHeader(http.StatusNoContent)
		return
	}
}

func (h *Handler) handleComment(w http.ResponseWriter, r *http.Request, body []byte, eventType, delivery string) {
	var ev commentEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		slog.ErrorContext(r.Context(), "github: failed to decode event", "error", err, "event", eventType)
		http.Error(w, "bad payload", http.StatusBadRequest)
		return
	}

	// Only act on newly created comments. Edits and deletes are ignored.
	if ev.Action != "created" {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// Skip the agent's own comments to prevent loops. The bot posts as a
	// PAT-backed user (e.g. via `gh pr comment`), not a GitHub App, so its
	// comments carry sender type "User" and won't trip the Bot check — match the
	// author login against botLogin too, mirroring the pull_request_review path.
	if strings.EqualFold(ev.Sender.Type, "Bot") ||
		(h.botLogin != "" && strings.EqualFold(ev.Comment.User.Login, h.botLogin)) {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// Figure out whether this is a PR or an issue comment. For issue_comment,
	// issue.pull_request is non-nil on PR comments; null on plain issues.
	number := ev.Issue.Number
	title := ev.Issue.Title
	htmlURL := ev.Issue.HTMLURL
	inline := false
	kind := commentKindIssue
	if eventType == eventPRReviewComment {
		number = ev.PullRequest.Number
		title = ev.PullRequest.Title
		htmlURL = ev.PullRequest.HTMLURL
		inline = true
		kind = "pr"
	} else if ev.Issue.PullRequest != nil {
		kind = "pr"
	}

	if ev.Repository.FullName == "" || number == 0 {
		slog.WarnContext(r.Context(), "github: missing repo or number", "delivery", r.Header.Get("X-GitHub-Delivery"))
		http.Error(w, "bad payload", http.StatusBadRequest)
		return
	}

	repo := ev.Repository.FullName
	commenter := ev.Comment.User.Login
	mentioned := mention.MatchString(ev.Comment.Body)
	// A reply within an existing inline review-comment thread continues a
	// conversation the owning vessel is already part of, so it routes back
	// without a re-mention — mirroring how a reply on a bot-opened chat thread
	// returns without re-@mentioning. Only replies (in_reply_to_id set) qualify;
	// a thread's root comment and flat PR-conversation comments still need a
	// mention, so an ordinary discussion doesn't wake the vessel on every comment.
	threadReply := eventType == eventPRReviewComment && ev.Comment.InReplyToID != 0

	// A comment reaches Poseidon only when it @mentions the bot or continues an
	// inline thread. Either way we first route into the vessel that already owns
	// the PR; only an explicit mention with no owning vessel spawns a fresh one
	// (the legacy summon path) — a bare thread reply has nothing to continue.
	if !mentioned && !threadReply {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !h.admits(r.Context(), repo, number, commenter, ev.Comment.User.ID, ev.Comment.AuthorAssociation) {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if h.refusePaused(w, r, commenter, ev.Comment.User.ID) {
		return
	}
	if h.alreadySeen(delivery) {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	forwardEligible := kind == "pr" && h.LinkComment != nil && commenter != ""

	commentLink := CommentLinkEvent{
		ID:        ev.Comment.ID,
		InReplyTo: ev.Comment.InReplyToID,
		Repo:      repo,
		Number:    number,
		PRTitle:   title,
		PRURL:     htmlURL,
		Commenter: commenter,
		Body:      ev.Comment.Body,
		URL:       ev.Comment.HTMLURL,
		Inline:    inline,
		Path:      ev.Comment.Path,
	}
	spawnPrompt := buildPrompt(repo, kind, number, title, htmlURL, commenter, stripMention(ev.Comment.Body))

	traceCtx := obs.DetachedTraceContext(r.Context())
	if !h.pool.Go("comment:"+repo, func() {
		ctx, cancel := context.WithTimeout(traceCtx, githubTaskTimeout)
		defer cancel()

		if forwardEligible {
			delivered, err := h.LinkComment(ctx, commentLink)
			if err != nil {
				slog.ErrorContext(ctx, "github: comment link failed", "error", err, "repo", repo, "number", number)
			} else if delivered {
				slog.InfoContext(ctx, "github: forwarded comment to owning vessel",
					"repo", repo, "number", number, "commenter", commenter,
					"threadReply", threadReply, "delivery", delivery)
				h.ackComment(ctx, repo, ev.Comment.ID, inline)
				return
			}
		}

		// No vessel owns the PR. A bare inline-thread reply has nothing to
		// continue, so it stops here; only an explicit @mention summons a fresh
		// vessel onto an unowned PR.
		if !mentioned {
			slog.DebugContext(ctx, "github: thread reply with no owning vessel; ignoring",
				"repo", repo, "number", number, "commenter", commenter, "delivery", delivery)
			return
		}

		ownerID, ok := h.person(ctx, commenter, ev.Comment.User.ID)
		if !ok {
			slog.WarnContext(ctx, "github: not spawning for an actor who linked no GitHub account in Poseidon",
				"login", commenter, "repo", repo, "number", number)
			return
		}
		slog.InfoContext(ctx, "github: spawning vessel for mention",
			"repo", repo, "kind", kind, "number", number, "author", commenter, "delivery", delivery)
		name, err := h.spawn(ctx, spawnPrompt, ownerID)
		if err != nil {
			slog.ErrorContext(ctx, "github: failed to spawn vessel", "error", err, "repo", repo, "number", number)
			return
		}
		slog.InfoContext(ctx, "github: vessel spawned", "name", name, "repo", repo, "number", number)
		h.ackComment(ctx, repo, ev.Comment.ID, inline)

		if kind == "pr" && h.LinkSpawnedPR != nil {
			if err := h.LinkSpawnedPR(ctx, name, commentLink); err != nil {
				slog.ErrorContext(ctx, "github: failed to link spawned vessel to PR",
					"error", err, "vessel", name, "repo", repo, "number", number)
			}
		}
	}) {
		h.forgetDelivery(delivery)
		http.Error(w, "overloaded; retry", http.StatusServiceUnavailable)
		return
	}

	w.WriteHeader(http.StatusAccepted)
}

func (h *Handler) ackComment(ctx context.Context, repo string, commentID int64, inline bool) {
	if h.AckComment == nil || commentID == 0 {
		return
	}
	if err := h.AckComment(ctx, repo, commentID, inline); err != nil {
		slog.WarnContext(ctx, "github: comment ack failed", "error", err, "repo", repo, "comment", commentID)
	}
}

type pullRequestEvent struct {
	Action            string `json:"action"`
	Number            int    `json:"number"`
	RequestedReviewer *struct {
		Login string `json:"login"`
	} `json:"requested_reviewer,omitempty"`
	RequestedTeam *struct {
		Slug string `json:"slug"`
		Name string `json:"name"`
	} `json:"requested_team,omitempty"`
	PullRequest struct {
		Number  int    `json:"number"`
		Title   string `json:"title"`
		HTMLURL string `json:"html_url"`
		Body    string `json:"body"`
		Merged  bool   `json:"merged"`
		Draft   bool   `json:"draft"`
		Head    struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
		User struct {
			Login string `json:"login"`
			ID    int64  `json:"id"`
		} `json:"user"`
		AuthorAssociation string `json:"author_association"`
	} `json:"pull_request"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Sender struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
		Type  string `json:"type"`
	} `json:"sender"`
}

// actor is who acts on a pull request event, the sender else the PR's author, with their account id.
func (ev *pullRequestEvent) actor() (string, int64) {
	if ev.Sender.Login != "" {
		return ev.Sender.Login, ev.Sender.ID
	}
	return ev.PullRequest.User.Login, ev.PullRequest.User.ID
}

func (h *Handler) handlePullRequest(w http.ResponseWriter, r *http.Request, body []byte, delivery string) {
	var ev pullRequestEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		slog.ErrorContext(r.Context(), "github: failed to decode pull_request event", "error", err)
		http.Error(w, "bad payload", http.StatusBadRequest)
		return
	}

	botReviewSpawn := h.botLogin != "" && ev.Action == prActionReviewRequested &&
		ev.RequestedReviewer != nil && strings.EqualFold(ev.RequestedReviewer.Login, h.botLogin)
	if botReviewSpawn {
		number := ev.PullRequest.Number
		if number == 0 {
			number = ev.Number
		}
		if ev.Repository.FullName == "" || number == 0 {
			slog.WarnContext(r.Context(), "github: missing repo or number on review_requested", "delivery", delivery)
			http.Error(w, "bad payload", http.StatusBadRequest)
			return
		}
		owner, ownerAcct := ev.actor()
		if h.admits(r.Context(), ev.Repository.FullName, number, owner, ownerAcct, "") &&
			h.refusePaused(w, r, owner, ownerAcct) {
			return
		}
	}

	if h.alreadySeen(delivery) {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if h.linkPR != nil {
		switch ev.Action {
		case prActionOpened, "reopened", prActionClosed, prActionReadyForReview,
			"synchronize", "edited", "converted_to_draft":
			if !h.dispatchPRLink(r, ev) {
				h.forgetDelivery(delivery)
				http.Error(w, "overloaded; retry", http.StatusServiceUnavailable)
				return
			}
		}
	}

	if h.LinkReadyForReview != nil && ev.Action == prActionReadyForReview {
		if !h.dispatchReadyForReview(r, ev) {
			h.forgetDelivery(delivery)
			http.Error(w, "overloaded; retry", http.StatusServiceUnavailable)
			return
		}
	}

	if h.LinkAutoMerge != nil && (ev.Action == prActionAutoMergeEnabled || ev.Action == prActionAutoMergeDisabled) {
		if !h.dispatchAutoMerge(r, ev) {
			h.forgetDelivery(delivery)
			http.Error(w, "overloaded; retry", http.StatusServiceUnavailable)
			return
		}
	}

	if !h.dispatchReviewRequestEvent(r, ev) {
		h.forgetDelivery(delivery)
		http.Error(w, "overloaded; retry", http.StatusServiceUnavailable)
		return
	}

	if !botReviewSpawn {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	number := ev.PullRequest.Number
	if number == 0 {
		number = ev.Number
	}
	requester := ev.Sender.Login
	owner, ownerAcct := ev.actor()
	if !h.admits(r.Context(), ev.Repository.FullName, number, owner, ownerAcct, "") {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	prompt := buildReviewPrompt(ev.Repository.FullName, number, ev.PullRequest.Title, ev.PullRequest.HTMLURL,
		requester, ev.PullRequest.User.Login, ev.PullRequest.Body)

	slog.InfoContext(r.Context(), "github: spawning vessel for review request",
		"repo", ev.Repository.FullName, "number", number, "requester", requester, "delivery", delivery)

	traceCtx := obs.DetachedTraceContext(r.Context())
	if !h.pool.Go("review-spawn:"+ev.Repository.FullName, func() {
		ctx, cancel := context.WithTimeout(traceCtx, githubTaskTimeout)
		defer cancel()
		ownerID, ok := h.person(ctx, owner, ownerAcct)
		if !ok {
			slog.WarnContext(ctx, "github: not spawning a review for an actor who linked no GitHub account in Poseidon",
				"login", owner, "repo", ev.Repository.FullName, "number", number)
			return
		}
		name, err := h.spawn(ctx, prompt, ownerID)
		if err != nil {
			slog.ErrorContext(ctx, "github: failed to spawn vessel for review",
				"error", err, "repo", ev.Repository.FullName, "number", number)
			return
		}
		slog.InfoContext(ctx, "github: vessel spawned for review",
			"name", name, "repo", ev.Repository.FullName, "number", number)
	}) {
		h.forgetDelivery(delivery)
		http.Error(w, "overloaded; retry", http.StatusServiceUnavailable)
		return
	}

	w.WriteHeader(http.StatusAccepted)
}

func (h *Handler) dispatchReviewRequestEvent(r *http.Request, ev pullRequestEvent) bool {
	if h.LinkReviewRequest == nil {
		return true
	}
	if ev.Action != prActionReviewRequested && ev.Action != "review_request_removed" {
		return true
	}
	repo := ev.Repository.FullName
	number := ev.PullRequest.Number
	if number == 0 {
		number = ev.Number
	}
	if repo == "" || number == 0 {
		return true
	}
	title := ev.PullRequest.Title
	prURL := ev.PullRequest.HTMLURL
	traceCtx := obs.DetachedTraceContext(r.Context())

	if ev.Action == "review_request_removed" {
		out := moduleapi.ReviewRequestEvent{
			Provider: providerID, Repo: repo, Number: number, PRTitle: title, PRURL: prURL, Removed: true,
		}
		switch {
		case ev.RequestedTeam != nil:
			out.TeamSlug = ev.RequestedTeam.Slug
		case ev.RequestedReviewer != nil:
			out.Reviewer = ev.RequestedReviewer.Login
		default:
			return true
		}
		return h.pool.Go("review-req-event:"+repo, func() {
			ctx, cancel := context.WithTimeout(traceCtx, githubTaskTimeout)
			defer cancel()
			if err := h.LinkReviewRequest(ctx, out); err != nil {
				slog.ErrorContext(ctx, "github: publish review request removal failed",
					"error", err, "repo", repo, "number", number)
			}
		})
	}

	switch {
	case ev.RequestedReviewer != nil:
		login := ev.RequestedReviewer.Login
		if h.botLogin != "" && strings.EqualFold(login, h.botLogin) {
			return true
		}
		out := moduleapi.ReviewRequestEvent{
			Provider: providerID, Repo: repo, Number: number, PRTitle: title, PRURL: prURL, Reviewer: login,
		}
		return h.pool.Go("review-req-event:"+repo, func() {
			ctx, cancel := context.WithTimeout(traceCtx, githubTaskTimeout)
			defer cancel()
			if err := h.LinkReviewRequest(ctx, out); err != nil {
				slog.ErrorContext(ctx, "github: publish review request failed", "error", err, "repo", repo, "number", number)
			}
		})
	case ev.RequestedTeam != nil:
		if h.TeamMembers == nil {
			return true
		}
		slug := ev.RequestedTeam.Slug
		org, _, _ := strings.Cut(repo, "/")
		return h.pool.Go("review-req-event-team:"+repo, func() {
			ctx, cancel := context.WithTimeout(traceCtx, githubTaskTimeout)
			defer cancel()
			logins, err := h.TeamMembers(ctx, org, slug)
			if err != nil {
				slog.ErrorContext(ctx, "github: team member expansion failed",
					"error", err, "team", slug, "repo", repo, "number", number)
				return
			}
			for _, login := range logins {
				if h.botLogin != "" && strings.EqualFold(login, h.botLogin) {
					continue
				}
				out := moduleapi.ReviewRequestEvent{
					Provider: providerID, Repo: repo, Number: number, PRTitle: title, PRURL: prURL,
					Reviewer: login, TeamSlug: slug,
				}
				if err := h.LinkReviewRequest(ctx, out); err != nil {
					slog.ErrorContext(ctx, "github: publish team review request failed",
						"error", err, "repo", repo, "number", number, "reviewer", login)
				}
			}
		})
	}
	return true
}

type pullRequestReviewEvent struct {
	Action string `json:"action"` // submitted | edited | dismissed
	Review struct {
		ID                int64  `json:"id"`
		Body              string `json:"body"`
		State             string `json:"state"` // approved | changes_requested | commented | dismissed
		HTMLURL           string `json:"html_url"`
		AuthorAssociation string `json:"author_association"`
		User              struct {
			Login string `json:"login"`
			ID    int64  `json:"id"`
		} `json:"user"`
	} `json:"review"`
	PullRequest struct {
		Number  int    `json:"number"`
		Title   string `json:"title"`
		HTMLURL string `json:"html_url"`
		Head    struct {
			Ref string `json:"ref"`
		} `json:"head"`
	} `json:"pull_request"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Sender struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"sender"`
}

// handlePullRequestReview wakes the vessel that owns a PR when a human posts a
// review on it, feeding the review in so the agent reacts inline. Only newly
// submitted reviews fire (edits/dismissals are ignored) and the agent's own
// reviews are skipped to avoid loops. A "commented" review with an empty summary
// body still forwards: its substance is in inline comments that no longer arrive
// on their own (they're gated behind an @mention), so the envelope is what wakes
// the vessel. The linker lists + patches Vessels and may wake a sleeping pod, so
// it runs in the background off GitHub's 10s delivery budget.
func (h *Handler) handlePullRequestReview(w http.ResponseWriter, r *http.Request, body []byte, delivery string) {
	var ev pullRequestReviewEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		slog.ErrorContext(r.Context(), "github: failed to decode pull_request_review event", "error", err)
		http.Error(w, "bad payload", http.StatusBadRequest)
		return
	}
	if ev.Action != "submitted" {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	traceCtx := obs.DetachedTraceContext(r.Context())

	if h.LinkReview == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// Skip the agent's own reviews. The bot posts as a PAT-backed user, not a
	// GitHub App, so its login never trips the Bot sender-type check — match it
	// explicitly too, or a reply the agent posts with `gh pr review` would wake
	// its own vessel in a loop. A bodiless "commented" review is NOT dropped:
	// GitHub only emits one with pending inline comments, and since those inline
	// pull_request_review_comment events are gated behind an @mention, the
	// envelope is the only signal that carries an inline-only review to the vessel.
	if strings.EqualFold(ev.Sender.Type, "Bot") ||
		(h.botLogin != "" && strings.EqualFold(ev.Review.User.Login, h.botLogin)) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if ev.Repository.FullName == "" || ev.PullRequest.Number == 0 {
		slog.WarnContext(r.Context(), "github: missing repo or number on pull_request_review",
			"delivery", r.Header.Get("X-GitHub-Delivery"))
		http.Error(w, "bad payload", http.StatusBadRequest)
		return
	}
	if !h.admits(r.Context(), ev.Repository.FullName, ev.PullRequest.Number, ev.Review.User.Login, ev.Review.User.ID,
		ev.Review.AuthorAssociation) {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	le := ReviewLinkEvent{
		ID:       ev.Review.ID,
		Repo:     ev.Repository.FullName,
		Number:   ev.PullRequest.Number,
		Branch:   ev.PullRequest.Head.Ref,
		State:    ev.Review.State,
		Body:     ev.Review.Body,
		Reviewer: ev.Review.User.Login,
		URL:      ev.Review.HTMLURL,
		PRTitle:  ev.PullRequest.Title,
		PRURL:    ev.PullRequest.HTMLURL,
	}
	slog.InfoContext(r.Context(), "github: forwarding posted review to owning vessel",
		"repo", le.Repo, "number", le.Number, "state", le.State,
		"reviewer", le.Reviewer, "delivery", r.Header.Get("X-GitHub-Delivery"))
	if !h.pool.Go("review-link:"+le.Repo, func() {
		ctx, cancel := context.WithTimeout(traceCtx, githubTaskTimeout)
		defer cancel()
		if err := h.LinkReview(ctx, le); err != nil {
			slog.ErrorContext(ctx, "github: review link failed", "error", err, "repo", le.Repo, "number", le.Number)
		}
	}) {
		h.forgetDelivery(delivery)
		http.Error(w, "overloaded; retry", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// pushEvent is the subset of GitHub's push webhook we use: the moved ref, its
// new tip, and whether it was a branch deletion.
type pushEvent struct {
	Ref        string `json:"ref"`     // "refs/heads/<branch>" (or tags/...)
	After      string `json:"after"`   // new tip SHA; all-zero on delete
	Deleted    bool   `json:"deleted"` // branch/tag was deleted
	Repository struct {
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"` // lets a base-branch push be told apart from a PR-branch push
	} `json:"repository"`
}

// handlePush forwards, in the background, a branch push with a real tip, which keeps an open PR's CI
// badge on its head commit, and a pushed tag. Deletions are dropped.
//
//nolint:unparam // r kept for the (w, r, body) webhook event-handler signature family.
func (h *Handler) handlePush(w http.ResponseWriter, r *http.Request, body []byte, delivery string) {
	if h.LinkPush == nil && h.LinkTag == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var ev pushEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		slog.ErrorContext(r.Context(), "github: failed to decode push event", "error", err)
		http.Error(w, "bad payload", http.StatusBadRequest)
		return
	}
	const branchPrefix, tagPrefix = "refs/heads/", "refs/tags/"
	if ev.Deleted || ev.Repository.FullName == "" || ev.After == "" || strings.Trim(ev.After, "0") == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if strings.HasPrefix(ev.Ref, tagPrefix) && h.LinkTag != nil {
		if !h.forwardTag(r.Context(), TagLinkEvent{Repo: ev.Repository.FullName,
			Tag: strings.TrimPrefix(ev.Ref, tagPrefix), SHA: ev.After}) {
			h.forgetDelivery(delivery)
			http.Error(w, "overloaded; retry", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if !strings.HasPrefix(ev.Ref, branchPrefix) || h.LinkPush == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	le := PushLinkEvent{
		Repo:          ev.Repository.FullName,
		Branch:        strings.TrimPrefix(ev.Ref, branchPrefix),
		SHA:           ev.After,
		DefaultBranch: ev.Repository.DefaultBranch,
	}
	traceCtx := obs.DetachedTraceContext(r.Context())
	if !h.pool.Go("push-link:"+le.Repo, func() {
		ctx, cancel := context.WithTimeout(traceCtx, githubTaskTimeout)
		defer cancel()
		if err := h.LinkPush(ctx, le); err != nil {
			slog.ErrorContext(ctx, "github: push link failed", "error", err, "repo", le.Repo, "branch", le.Branch)
		}
	}) {
		h.forgetDelivery(delivery)
		http.Error(w, "overloaded; retry", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (h *Handler) forwardTag(ctx context.Context, ev TagLinkEvent) bool {
	traceCtx := obs.DetachedTraceContext(ctx)
	return h.pool.Go("tag-link:"+ev.Repo, func() {
		ctx, cancel := context.WithTimeout(traceCtx, githubTaskTimeout)
		defer cancel()
		if err := h.LinkTag(ctx, ev); err != nil {
			slog.ErrorContext(ctx, "github: tag link failed", "error", err, "repo", ev.Repo, "tag", ev.Tag)
		}
	})
}

func (h *Handler) dispatchPRLink(r *http.Request, ev pullRequestEvent) bool {
	number := ev.PullRequest.Number
	if number == 0 {
		number = ev.Number
	}
	if ev.Repository.FullName == "" || number == 0 {
		slog.WarnContext(r.Context(), "github: missing repo or number on pull_request",
			"delivery", r.Header.Get("X-GitHub-Delivery"))
		return true
	}
	author, authorAcct := ev.PullRequest.User.Login, ev.PullRequest.User.ID
	if author == "" {
		author, authorAcct = ev.Sender.Login, ev.Sender.ID
	}
	le := PRLinkEvent{
		Provider: providerID,
		Repo:     ev.Repository.FullName,
		Number:   number,
		Action:   ev.Action,
		Merged:   ev.PullRequest.Merged,
		Draft:    ev.PullRequest.Draft,
		Branch:   ev.PullRequest.Head.Ref,
		HeadSHA:  ev.PullRequest.Head.SHA,
		Title:    ev.PullRequest.Title,
		BaseRef:  ev.PullRequest.Base.Ref,
		URL:      ev.PullRequest.HTMLURL,
		Body:     ev.PullRequest.Body,
		Author:   author,
	}
	assoc := ev.PullRequest.AuthorAssociation
	traceCtx := obs.DetachedTraceContext(r.Context())
	return h.pool.Go("pr-link:"+le.Repo, func() {
		ctx, cancel := context.WithTimeout(traceCtx, githubTaskTimeout)
		defer cancel()
		if le.Author != "" {
			le.AuthorID, _ = h.person(ctx, le.Author, authorAcct)
			le.AuthorTrusted = Trusted(ctx, h.Identity, h.OrgMember, le.Author, authorAcct, assoc)
		}
		if le.Action == prActionClosed && !le.Merged {
			le.ClosedByID, _ = h.person(ctx, ev.Sender.Login, ev.Sender.ID)
		}
		if err := h.linkPR(ctx, le); err != nil {
			slog.ErrorContext(ctx, "github: PR link failed",
				"error", err, "repo", le.Repo, "number", le.Number, "action", le.Action)
		}
	})
}

// dispatchReadyForReview wakes the vessel that owns a PR when it flips from draft to ready-for-review.
func (h *Handler) dispatchReadyForReview(r *http.Request, ev pullRequestEvent) bool {
	number := ev.PullRequest.Number
	if number == 0 {
		number = ev.Number
	}
	if ev.Repository.FullName == "" || number == 0 {
		slog.WarnContext(r.Context(), "github: missing repo or number on ready_for_review",
			"delivery", r.Header.Get("X-GitHub-Delivery"))
		return true
	}
	le := ReadyForReviewLinkEvent{
		Repo:    ev.Repository.FullName,
		Number:  number,
		Branch:  ev.PullRequest.Head.Ref,
		PRTitle: ev.PullRequest.Title,
		PRURL:   ev.PullRequest.HTMLURL,
	}
	traceCtx := obs.DetachedTraceContext(r.Context())
	return h.pool.Go("ready-for-review:"+le.Repo, func() {
		ctx, cancel := context.WithTimeout(traceCtx, githubTaskTimeout)
		defer cancel()
		if err := h.LinkReadyForReview(ctx, le); err != nil {
			slog.ErrorContext(ctx, "github: ready-for-review link failed", "error", err, "repo", le.Repo, "number", le.Number)
		}
	})
}

// dispatchAutoMerge hands an auto-merge change on, off GitHub's 10s delivery budget.
func (h *Handler) dispatchAutoMerge(r *http.Request, ev pullRequestEvent) bool {
	number := ev.PullRequest.Number
	if number == 0 {
		number = ev.Number
	}
	if ev.Repository.FullName == "" || number == 0 {
		slog.WarnContext(r.Context(), "github: missing repo or number on "+ev.Action,
			"delivery", r.Header.Get("X-GitHub-Delivery"))
		return true
	}
	le := AutoMergeLinkEvent{Repo: ev.Repository.FullName, Number: number, Enabled: ev.Action == prActionAutoMergeEnabled}
	traceCtx := obs.DetachedTraceContext(r.Context())
	return h.pool.Go("auto-merge:"+le.Repo, func() {
		ctx, cancel := context.WithTimeout(traceCtx, githubTaskTimeout)
		defer cancel()
		if err := h.LinkAutoMerge(ctx, le); err != nil {
			slog.ErrorContext(ctx, "github: auto-merge link failed", "error", err, "repo", le.Repo, "number", le.Number)
		}
	})
}

// ciStatusEvent is the union of check_suite, check_run, and status webhooks.
type ciStatusEvent struct {
	Action     string `json:"action"`
	SHA        string `json:"sha"`
	State      string `json:"state"`
	Context    string `json:"context"`
	CheckSuite struct {
		ID           int64         `json:"id"`
		HeadSHA      string        `json:"head_sha"`
		Status       string        `json:"status"`
		Conclusion   string        `json:"conclusion"`
		PullRequests []prNumberRef `json:"pull_requests"`
		App          ciApp         `json:"app"`
	} `json:"check_suite"`
	CheckRun struct {
		ID         int64  `json:"id"`
		Name       string `json:"name"`
		HeadSHA    string `json:"head_sha"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		CheckSuite struct {
			ID      int64  `json:"id"`
			HeadSHA string `json:"head_sha"`
		} `json:"check_suite"`
		PullRequests []prNumberRef `json:"pull_requests"`
	} `json:"check_run"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
}

type prNumberRef struct {
	Number int `json:"number"`
}

type ciApp struct {
	Name string `json:"name"`
	Slug string `json:"slug"`
}

func (e ciStatusEvent) headSHA() string {
	for _, s := range []string{e.SHA, e.CheckSuite.HeadSHA, e.CheckRun.HeadSHA, e.CheckRun.CheckSuite.HeadSHA} {
		if s != "" {
			return s
		}
	}
	return ""
}

func extractPRNumbers(refs []prNumberRef) []int {
	if len(refs) == 0 {
		return nil
	}
	out := make([]int, len(refs))
	for i, pr := range refs {
		out[i] = pr.Number
	}
	return out
}

func (e ciStatusEvent) commitCI(event, repo, sha string) moduleapi.CommitCIEvent {
	switch event {
	case "check_run":
		return moduleapi.CommitCIEvent{
			Provider:   providerID,
			Repo:       repo,
			SHA:        sha,
			Kind:       "check_run",
			Name:       e.CheckRun.Name,
			Status:     cmp.Or(e.CheckRun.Status, e.Action),
			Conclusion: e.CheckRun.Conclusion,
			SuiteID:    e.CheckRun.CheckSuite.ID,
			PRNumbers:  extractPRNumbers(e.CheckRun.PullRequests),
		}
	case "status":
		st, concl := strings.ToLower(e.State), ""
		if st != "" && st != "pending" {
			concl = st
			st = "completed"
		}
		return moduleapi.CommitCIEvent{
			Provider:   providerID,
			Repo:       repo,
			SHA:        sha,
			Kind:       "commit_status",
			Name:       e.Context,
			Status:     st,
			Conclusion: concl,
		}
	default:
		return moduleapi.CommitCIEvent{
			Provider:   providerID,
			Repo:       repo,
			SHA:        sha,
			Kind:       "check_suite",
			Name:       cmp.Or(e.CheckSuite.App.Name, e.CheckSuite.App.Slug),
			Status:     cmp.Or(e.CheckSuite.Status, e.Action),
			Conclusion: e.CheckSuite.Conclusion,
			SuiteID:    e.CheckSuite.ID,
			PRNumbers:  extractPRNumbers(e.CheckSuite.PullRequests),
		}
	}
}

func (h *Handler) handleCIStatus(w http.ResponseWriter, r *http.Request, body []byte, event, delivery string) {
	if h.LinkCommitCI == nil && !h.hearsCheckSuites() {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var ev ciStatusEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		slog.ErrorContext(r.Context(), "github: failed to decode CI status event", "error", err)
		http.Error(w, "bad payload", http.StatusBadRequest)
		return
	}
	repo, sha := ev.Repository.FullName, ev.headSHA()
	suite := event == "check_suite" && ev.Action == "completed" && h.hearsCheckSuites()
	if repo == "" || sha == "" || (h.LinkCommitCI == nil && !suite) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	traceCtx := obs.DetachedTraceContext(r.Context())
	enqueued := true
	if h.LinkCommitCI != nil {
		ci := ev.commitCI(event, repo, sha)
		enqueued = h.detached(traceCtx, "commit-ci:"+repo, "commit CI publish", repo, sha, func(ctx context.Context) error {
			return h.LinkCommitCI(ctx, ci)
		}) && enqueued
	}
	if suite {
		cs := moduleapi.CheckSuiteEvent{Provider: providerID, Repo: repo, SHA: sha, Conclusion: ev.CheckSuite.Conclusion,
			App: ev.CheckSuite.App.Name}
		for _, pr := range ev.CheckSuite.PullRequests {
			cs.PRNumbers = append(cs.PRNumbers, pr.Number)
		}
		enqueued = h.detached(traceCtx, "check-suite:"+repo, "check suite publish", repo, sha,
			func(ctx context.Context) error {
				return h.CheckSuites.PublishCheckSuiteCompleted(ctx, cs)
			}) && enqueued
	}
	if !enqueued {
		h.forgetDelivery(delivery)
		http.Error(w, "overloaded; retry", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// detached runs fn on the pool under its own timeout, logging what failed.
func (h *Handler) detached(
	traceCtx context.Context, name, what, repo, sha string, fn func(context.Context) error,
) bool {
	return h.pool.Go(name, func() {
		ctx, cancel := context.WithTimeout(traceCtx, githubTaskTimeout)
		defer cancel()
		if err := fn(ctx); err != nil {
			slog.ErrorContext(ctx, "github: "+what+" failed", "error", err, "repo", repo, "sha", sha)
		}
	})
}

func (h *Handler) hearsCheckSuites() bool {
	return h.CheckSuites != nil && h.CheckSuites.HearsCheckSuites()
}

func stripMention(body string) string {
	return strings.TrimSpace(mention.ReplaceAllString(body, " "))
}

func buildPrompt(repo, kind string, number int, title, htmlURL, author, instruction string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You were summoned by @%s on %s %s#%d (%q): %s\n\n",
		author, repo, kindPrefix(kind), number, title, htmlURL)
	fmt.Fprintf(&b, "Their instruction:\n%s\n\n", instruction)
	fmt.Fprintf(&b, "Clone `%s`, do the work, and reply with a comment on the %s using `gh %s comment %d --body ...`.",
		repo, kind, ghSubcommand(kind), number)
	return b.String()
}

func buildReviewPrompt(repo string, number int, title, htmlURL, requester, prAuthor, prBody string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You were requested as a reviewer by @%s on %s PR#%d (%q): %s\n\n",
		requester, repo, number, title, htmlURL)
	fmt.Fprintf(&b, "PR author: @%s\n\n", prAuthor)
	if strings.TrimSpace(prBody) != "" {
		fmt.Fprintf(&b, "PR description:\n%s\n\n", strings.TrimSpace(prBody))
	}
	fmt.Fprintf(&b, "Clone `%s`, check out the PR branch with `gh pr checkout %d`, review the diff, "+
		"and post your findings using `gh pr review %d --comment --body ...` "+
		"(or `--approve` / `--request-changes` if warranted).", repo, number, number)
	return b.String()
}

func kindPrefix(kind string) string {
	if kind == "pr" {
		return "PR"
	}
	return commentKindIssue
}

func ghSubcommand(kind string) string {
	if kind == "pr" {
		return "pr"
	}
	return "issue"
}

type workflowRunPayload struct {
	Action      string `json:"action"`
	WorkflowRun struct {
		ID           int64  `json:"id"`
		Path         string `json:"path"`
		DisplayTitle string `json:"display_title"`
		Status       string `json:"status"`
		Conclusion   string `json:"conclusion"`
		HTMLURL      string `json:"html_url"`
	} `json:"workflow_run"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
}

type workflowJobPayload struct {
	WorkflowJob struct {
		ID         int64  `json:"id"`
		RunID      int64  `json:"run_id"`
		Name       string `json:"name"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		HTMLURL    string `json:"html_url"`
		Steps      []struct {
			Name       string `json:"name"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
		} `json:"steps"`
	} `json:"workflow_job"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
}

// currentStep is the step a job runs, or for a failed job the step that failed; "" before its first.
func (p workflowJobPayload) currentStep() string {
	steps := p.WorkflowJob.Steps
	for _, st := range steps {
		if st.Conclusion == "failure" || st.Conclusion == "timed_out" || st.Conclusion == "cancelled" {
			return st.Name
		}
	}
	for _, st := range steps {
		if st.Status == "in_progress" {
			return st.Name
		}
	}
	for _, st := range slices.Backward(steps) {
		if st.Status == "completed" {
			return st.Name
		}
	}
	return ""
}

func (h *Handler) handleWorkflowRun(w http.ResponseWriter, r *http.Request, body []byte) {
	if h.Pipelines == nil || !h.Pipelines.HearsPipelines() {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var p workflowRunPayload
	if err := json.Unmarshal(body, &p); err != nil {
		http.Error(w, "bad payload", http.StatusBadRequest)
		return
	}
	run := p.WorkflowRun
	ev := moduleapi.PipelineRunEvent{
		Provider:     providerID,
		Repo:         p.Repository.FullName,
		PipelinePath: run.Path,
		DisplayTitle: run.DisplayTitle,
		Status:       run.Status,
		Conclusion:   run.Conclusion,
		URL:          run.HTMLURL,
		RunID:        strconv.FormatInt(run.ID, 10),
		RunNumericID: run.ID,
	}
	if err := h.Pipelines.PublishPipelineRun(r.Context(), ev); err != nil {
		slog.WarnContext(r.Context(), "github: workflow_run subscriber failed", "repo", ev.Repo, "run", ev.RunID,
			"error", err)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleWorkflowJob(w http.ResponseWriter, r *http.Request, body []byte) {
	if h.Pipelines == nil || !h.Pipelines.HearsPipelines() {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var p workflowJobPayload
	if err := json.Unmarshal(body, &p); err != nil {
		http.Error(w, "bad payload", http.StatusBadRequest)
		return
	}
	job := p.WorkflowJob
	ev := moduleapi.PipelineJobEvent{
		Provider:     providerID,
		Repo:         p.Repository.FullName,
		JobName:      job.Name,
		Status:       job.Status,
		Conclusion:   job.Conclusion,
		URL:          job.HTMLURL,
		CurrentStep:  p.currentStep(),
		RunID:        strconv.FormatInt(job.RunID, 10),
		RunNumericID: job.RunID,
		JobID:        strconv.FormatInt(job.ID, 10),
		JobNumericID: job.ID,
	}
	if err := h.Pipelines.PublishPipelineJob(r.Context(), ev); err != nil {
		slog.WarnContext(r.Context(), "github: workflow_job subscriber failed", "repo", ev.Repo, "job", ev.JobID,
			"error", err)
	}
	w.WriteHeader(http.StatusNoContent)
}
