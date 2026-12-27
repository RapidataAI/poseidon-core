// Package ghclient is a tiny GitHub REST client for the few outbound calls the
// gateway makes — reading org team membership, reading a pull request's state and
// combined CI status, reading files out of a repository, and its two writes:
// opening a pull request and flipping a draft PR to ready-for-review.
//
// It deliberately does not depend on a full GitHub SDK: those few calls are all
// the gateway needs, authenticated with one static token (a person's, or a PAT) or a
// TokenSource that resolves one per repository owner (the gateway's App installation
// tokens). The github module handles the inbound
// webhook; this is the outbound counterpart.
package ghclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultBaseURL is GitHub's public REST API root.
const DefaultBaseURL = "https://api.github.com"

const defaultHost = "github.com"

// TokenSource is the token for the account owning the resource a request names.
type TokenSource func(ctx context.Context, owner string) (string, error)

// ErrNoCredential is an owner the client holds no token for.
var ErrNoCredential = errors.New("ghclient: no credential for this owner")

// Client posts to the GitHub REST API with a bearer token.
type Client struct {
	token        string
	source       TokenSource
	defaultOwner string
	host         string
	baseURL      string
	http         *http.Client

	// cond memoizes ETag + body per URL for the reads whose response depends on the
	// URL alone (Tree, FileContent, a PR, its comments and reviews, a commit's CI), so a repeat read can be asked
	// conditionally. GitHub does not bill a 304 against the primary rate limit, which
	// makes re-reading an unchanged resource free — and that is nearly all this
	// client does.
	condMu sync.Mutex
	cond   map[string]condEntry

	// missingPR remembers, briefly, which PRs GitHub answered 404 for. The chat
	// renderer's badge endpoint backfills every ref it cannot find in the status
	// cache, and a ref pointing at a PR that does not exist is never cacheable by
	// the store — so without this, one such ref in a message on screen re-asks
	// GitHub on every render, indefinitely.
	missingMu sync.Mutex
	missingPR map[string]missingPREntry

	// limitedUntil is when GitHub said a spent budget refills. Until then every
	// call fails fast: a request past the cliff only earns another 403.
	limitMu      sync.Mutex
	limitedUntil time.Time

	// nodeIDs remembers PRs' GraphQL ids, the same for every token, which the Viewed writes take.
	nodeIDs nodeIDMemo
}

// missingPREntry is one ref's last 404 plus how many consecutive re-probes have
// answered 404, which is what widens the next re-probe window.
type missingPREntry struct {
	at       time.Time
	failures int
}

// condEntry is one URL's last known ETag and the body that came with it.
type condEntry struct {
	etag string
	body []byte
}

const (
	// maxCondEntries bounds the ETag memo. The real working set is the ab-tests
	// repo's file count (a few hundred); the cap is a runaway guard, and being
	// over it drops the whole memo rather than evicting cleverly — a cold memo
	// costs one round of full bodies, which is exactly what it cost before.
	maxCondEntries = 2048
	// maxCondBodyBytes keeps a large file out of the memo. Conditional requests
	// are worth their memory for small records, not for a committed blob.
	maxCondBodyBytes = 256 << 10
	// lowRateLimitRemaining is when to start saying so. GitHub gives a user token
	// 5000 requests/hour shared across everything using it — including every
	// vessel's `gh` — so the gateway running the budget down is a fleet-wide
	// outage waiting to happen, and it used to surface only as an opaque 403.
	lowRateLimitRemaining = 500
	// missingPRTTL is how long a first 404 on a PR is trusted. It has to expire:
	// PR numbers are handed out in order, so today's missing #999 is a real PR
	// once the repo gets there.
	missingPRTTL = 5 * time.Minute
	// maxMissingPRTTL caps the geometric widening applied to a ref that keeps
	// answering 404, so a permanently mislinked ref costs a handful of requests
	// a day instead of one every missingPRTTL forever.
	maxMissingPRTTL = 6 * time.Hour
	// maxMissingPREntries bounds the memo; over the cap it is dropped wholesale
	// rather than evicted cleverly, which costs one more round of 404s.
	maxMissingPREntries = 1024
	// maxRateLimitPause bounds a pause read from response headers, so a garbled
	// reset time cannot silence the client for longer than one budget window.
	maxRateLimitPause = time.Hour
)

// New returns a Client. baseURL empty defaults to the public API; httpClient
// nil defaults to a client with a sane timeout. token must be a PAT or
// installation token with read access to the target repos and org teams.
func New(token, baseURL string, httpClient *http.Client) *Client {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	return &Client{token: token, baseURL: strings.TrimRight(baseURL, "/"), http: httpClient}
}

// NewWithSource returns a Client that asks src for each request's token, by the owner its
// path names; a request naming none (search, GraphQL by node id) goes as defaultOwner.
func NewWithSource(src TokenSource, defaultOwner, baseURL string, httpClient *http.Client) *Client {
	c := New("", baseURL, httpClient)
	c.source, c.defaultOwner = src, defaultOwner
	return c
}

// SetHost overrides the GitHub hostname used for git clone/push remotes (default "github.com").
func (c *Client) SetHost(host string) {
	c.host = strings.TrimSpace(host)
}

func (c *Client) gitHost() string {
	if c.host != "" {
		return c.host
	}
	return defaultHost
}

// authed reports whether the client has any way to authenticate.
func (c *Client) authed() bool { return c.token != "" || c.source != nil }

// tokenFor is the token to send for a resource owned by owner.
func (c *Client) tokenFor(ctx context.Context, owner string) (string, error) {
	if !c.authed() {
		return "", fmt.Errorf("ghclient: no token configured")
	}
	if c.source == nil {
		return c.token, nil
	}
	if owner == "" {
		owner = c.defaultOwner
	}
	tok, err := c.source(ctx, owner)
	if err == nil && tok == "" {
		err = fmt.Errorf("%w: %s", ErrNoCredential, owner)
	}
	return tok, err
}

func (c *Client) getJSON(ctx context.Context, endpoint string, out any) error {
	req, err := c.newGetRequest(ctx, endpoint)
	if err != nil {
		return err
	}
	return c.do(req, out)
}

func (c *Client) condGetJSON(ctx context.Context, endpoint string, out any) error {
	req, err := c.newGetRequest(ctx, endpoint)
	if err != nil {
		return err
	}
	return c.condDo(req, out)
}

func (c *Client) getStreamedJSON(ctx context.Context, endpoint string, out any) error {
	req, err := c.newGetRequest(ctx, endpoint)
	if err != nil {
		return err
	}
	return c.doStreamed(req, out)
}

func (c *Client) sendJSON(ctx context.Context, method, endpoint string, body, out any) error {
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(raw)
	}
	req, err := c.newRequest(ctx, method, endpoint, r)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.do(req, out)
}

// ownerOf is the account an API URL's /repos/{owner}/… or /orgs/{owner}/… path names; "" (the default
// owner) for anything else, /users/{login} included: a person's public profile is no installation's.
func (c *Client) ownerOf(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil {
		return ""
	}
	path := u.Path
	if base, err := url.Parse(c.baseURL); err == nil {
		path = strings.TrimPrefix(path, strings.TrimRight(base.Path, "/"))
	}
	segs := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(segs) < 2 {
		return ""
	}
	switch segs[0] {
	case "repos", "orgs":
		return segs[1]
	}
	return ""
}

// ListTeamMembers returns the GitHub logins of the members of an org team, used to fan a team
// review-request out into per-member Inbox rows. Requires the token to carry org read access.
func (c *Client) ListTeamMembers(ctx context.Context, org, slug string) ([]string, error) {
	if org == "" || slug == "" {
		return nil, fmt.Errorf("ghclient: org and team slug are required")
	}
	var logins []string
	for page := 1; page <= maxTeamMemberPages; page++ {
		var batch []struct {
			Login string `json:"login"`
		}
		u := fmt.Sprintf("%s/orgs/%s/teams/%s/members?per_page=100&page=%d", c.baseURL, org, slug, page)
		if err := c.getJSON(ctx, u, &batch); err != nil {
			return nil, err
		}
		for _, m := range batch {
			if m.Login != "" {
				logins = append(logins, m.Login)
			}
		}
		if len(batch) < 100 {
			break
		}
	}
	return logins, nil
}

// maxTeamMemberPages bounds one team's fan-out at 1,000 members.
const maxTeamMemberPages = 10

// UserID is login's immutable numeric account id; ErrNotFound when no account has that login.
func (c *Client) UserID(ctx context.Context, login string) (int64, error) {
	if login == "" {
		return 0, fmt.Errorf("ghclient: login is required")
	}
	var u struct {
		ID int64 `json:"id"`
	}
	if err := c.getJSON(ctx, fmt.Sprintf("%s/users/%s", c.baseURL, url.PathEscape(login)), &u); err != nil {
		return 0, err
	}
	if u.ID <= 0 {
		return 0, fmt.Errorf("ghclient: %s has no account id", login)
	}
	return u.ID, nil
}

// OrgMember reports whether login belongs to org. The token's owner must be a member too: GitHub
// answers anyone else from the public list, which leaves out a private membership.
func (c *Client) OrgMember(ctx context.Context, org, login string) (bool, error) {
	if org == "" || login == "" {
		return false, fmt.Errorf("ghclient: org and login are required")
	}
	endpoint := fmt.Sprintf("%s/orgs/%s/members/%s", c.baseURL, url.PathEscape(org), url.PathEscape(login))
	switch err := c.getJSON(ctx, endpoint, nil); {
	case err == nil:
		return true, nil
	case errors.Is(err, ErrNotFound):
		return false, nil
	default:
		return false, err
	}
}

// PullRequest is the subset of a GitHub PR the badge needs, normalized: State
// is the lifecycle word the store uses (open | closed | merged), not GitHub's
// raw open/closed + a separate merged flag.
type PullRequest struct {
	State   string // open | closed | merged
	Draft   bool
	Title   string
	URL     string // html_url
	HeadSHA string
	HeadRef string // the head branch
	BaseRef string // the branch it merges into
	// The diff size: lines added and removed, files touched.
	Additions, Deletions, ChangedFiles int
	// Mergeable is the conflict verdict distilled from GitHub's mergeable /
	// mergeable_state pair: "" (unknown — not yet computed), "mergeable", or
	// "conflicting". See mergeableWord.
	Mergeable string
	// Body is the description as its author wrote it, Markdown.
	Body string
	// Author is the login that opened the PR, at CreatedAt.
	Author    string
	CreatedAt time.Time
	// MergeSHA is the commit the merge put on the base branch; "" unless State is merged.
	MergeSHA string
}

// GetPullRequest fetches one PR's lifecycle from the REST API — the lazy
// backfill for a PR referenced in chat that no webhook has announced yet. repo
// is "owner/name".
func (c *Client) GetPullRequest(ctx context.Context, repo string, number int) (PullRequest, error) {
	if repo == "" || number <= 0 {
		return PullRequest{}, fmt.Errorf("ghclient: repo and a positive number are required")
	}
	if c.prRecentlyMissing(repo, number) {
		return PullRequest{}, fmt.Errorf("%w: /repos/%s/pulls/%d", ErrNotFound, repo, number)
	}
	endpoint := fmt.Sprintf("%s/repos/%s/pulls/%d", c.baseURL, repo, number)
	var pr struct {
		State   string `json:"state"` // open | closed
		Draft   bool   `json:"draft"`
		Merged  bool   `json:"merged"`
		Title   string `json:"title"`
		Body    string `json:"body"`
		HTMLURL string `json:"html_url"`
		// Mergeable is null until GitHub finishes the background merge check
		// (a few seconds after a base move); MergeableState carries the same
		// verdict as a word ("dirty" == conflicts). Only the single-PR GET
		// returns these — the list endpoint omits them.
		Mergeable      *bool  `json:"mergeable"`
		MergeableState string `json:"mergeable_state"`
		Head           struct {
			SHA string `json:"sha"`
			Ref string `json:"ref"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
		Additions    int `json:"additions"`
		Deletions    int `json:"deletions"`
		ChangedFiles int `json:"changed_files"`
		User         struct {
			Login string `json:"login"`
		} `json:"user"`
		CreatedAt      time.Time `json:"created_at"`
		MergeCommitSHA string    `json:"merge_commit_sha"`
	}
	if err := c.condGetJSON(ctx, endpoint, &pr); err != nil {
		// Only a definitive 404 is remembered; a transient failure must stay
		// retryable or a blip would blank the badge for the whole TTL.
		if errors.Is(err, ErrNotFound) {
			c.notePRMissing(repo, number)
		}
		return PullRequest{}, err
	}
	c.forgetPRMissing(repo, number)
	mergeSHA := ""
	if pr.Merged {
		mergeSHA = pr.MergeCommitSHA
	}
	return PullRequest{
		State:        normalizePRState(pr.State, pr.Merged),
		Draft:        pr.Draft,
		Title:        pr.Title,
		URL:          pr.HTMLURL,
		HeadSHA:      pr.Head.SHA,
		HeadRef:      pr.Head.Ref,
		BaseRef:      pr.Base.Ref,
		Additions:    pr.Additions,
		Deletions:    pr.Deletions,
		ChangedFiles: pr.ChangedFiles,
		Mergeable:    mergeableWord(pr.MergeableState, pr.Mergeable),
		Body:         pr.Body,
		Author:       pr.User.Login,
		CreatedAt:    pr.CreatedAt,
		MergeSHA:     mergeSHA,
	}, nil
}

// mergeableWord distills GitHub's (mergeable, mergeable_state) pair into the
// three-value verdict the conflict alerter stores. mergeable_state is the
// primary signal — "dirty" is the only value that means a real merge conflict
// (blocked/behind/unstable are policy/CI gates, not conflicts) — with the
// nullable mergeable bool as the fallback when the state word is absent. A null
// mergeable with no usable state is left unknown (""), which the re-check retries
// rather than mistaking for clean.
func mergeableWord(state string, mergeable *bool) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "dirty":
		return mergeableConflicting
	case "clean", "has_hooks", "unstable", "behind", "blocked":
		return mergeableClean
	case "unknown", "":
		// Fall through to the bool below.
	default:
		return mergeableClean
	}
	if mergeable != nil {
		if *mergeable {
			return mergeableClean
		}
		return mergeableConflicting
	}
	return "" // not computed yet
}

// Mergeability verdict words returned by mergeableWord. They match prstatus's
// stored vocabulary (the caller writes them straight through) but are kept local
// so the GitHub client doesn't depend on the database layer.
const (
	mergeableClean       = "mergeable"
	mergeableConflicting = "conflicting"
)

// normalizePRState folds GitHub's (state, merged) into the store's single
// lifecycle word: a closed-and-merged PR is "merged", a closed-unmerged one is
// "closed", anything else "open".
func normalizePRState(state string, merged bool) string {
	switch {
	case merged:
		return "merged"
	case strings.EqualFold(state, "closed"):
		return "closed"
	default:
		return "open"
	}
}

// CICheck is one CI job on a commit: a check run, or a legacy commit-status context.
type CICheck struct {
	Name       string     `json:"name"`
	Status     string     `json:"status"`               // queued | in_progress | completed
	Conclusion string     `json:"conclusion,omitempty"` // success | failure | neutral | skipped | ...
	StartedAt  *time.Time `json:"startedAt,omitempty"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	URL        string     `json:"url,omitempty"`
	// NeedsLabel is the PR label a failed check waits on; only a reviewer can add it.
	NeedsLabel string `json:"needsLabel,omitempty"`
	// Stuck is a cancelled Actions job no newer run replaces (a timeout-minutes kill): red, not neutral.
	Stuck bool `json:"stuck,omitempty"`
}

// CombinedCIState aggregates every CI signal on a commit into one badge word; see CIRollup.
func (c *Client) CombinedCIState(ctx context.Context, repo, sha string) (string, error) {
	state, _, err := c.CIRollup(ctx, repo, sha)
	return state, err
}

// CIRollup reads every CI signal on a commit — the checks API's check-runs plus the legacy
// commit-status API's contexts — as one badge word ("" no signal, pending, needs-label, success,
// failure) and the jobs behind it. Failure dominates pending dominates needs-label dominates
// success, matching GitHub's own statusCheckRollup except that a failure waiting only on a
// reviewer's label is not a red X the PR's author can fix.
func (c *Client) CIRollup(ctx context.Context, repo, sha string) (string, []CICheck, error) {
	if repo == "" || sha == "" {
		return "", nil, fmt.Errorf("ghclient: repo and sha are required")
	}

	var checkRuns struct {
		CheckRuns []checkRun `json:"check_runs"`
	}
	u := fmt.Sprintf("%s/repos/%s/commits/%s/check-runs?per_page=100", c.baseURL, repo, sha)
	if err := c.condGetJSON(ctx, u, &checkRuns); err != nil {
		return "", nil, err
	}

	var status struct {
		Statuses []commitStatus `json:"statuses"`
	}
	if err := c.condGetJSON(ctx, fmt.Sprintf("%s/repos/%s/commits/%s/status", c.baseURL, repo, sha), &status); err != nil {
		return "", nil, err
	}
	checks := ciChecks(checkRuns.CheckRuns, status.Statuses)
	if aggregateCIState(checks) != ciStateFailure {
		c.markStuckCancels(ctx, repo, checks)
	}
	return aggregateCIState(checks), checks, nil
}

var actionsJobURLRe = regexp.MustCompile(`/actions/runs/(\d+)/job/\d+`)

// markStuckCancels flags each cancelled Actions job whose run no newer run of the same workflow,
// branch and event replaces. A lookup that fails leaves the job neutral.
func (c *Client) markStuckCancels(ctx context.Context, repo string, checks []CICheck) {
	verdicts := map[int64]bool{}
	for i := range checks {
		ch := &checks[i]
		if !strings.EqualFold(ch.Status, "completed") || !strings.EqualFold(ch.Conclusion, "cancelled") {
			continue
		}
		m := actionsJobURLRe.FindStringSubmatch(ch.URL)
		if m == nil {
			continue
		}
		runID, _ := strconv.ParseInt(m[1], 10, 64)
		stuck, seen := verdicts[runID]
		if !seen {
			replaced, err := c.runReplaced(ctx, repo, runID)
			if err != nil {
				slog.WarnContext(ctx, "github: cancelled run lookup failed", "repo", repo, "run", runID, "err", err)
			}
			stuck = err == nil && !replaced
			verdicts[runID] = stuck
		}
		ch.Stuck = stuck
	}
}

type workflowRun struct {
	ID         int64  `json:"id"`
	WorkflowID int64  `json:"workflow_id"`
	HeadBranch string `json:"head_branch"`
	Event      string `json:"event"`
	Status     string `json:"status"`
}

// runReplaced reports whether run is being re-run or a newer run of its workflow exists on its
// branch for the same event — what a cancel-in-progress supersede leaves behind.
func (c *Client) runReplaced(ctx context.Context, repo string, runID int64) (bool, error) {
	var run workflowRun
	if err := c.condGetJSON(ctx, fmt.Sprintf("%s/repos/%s/actions/runs/%d", c.baseURL, repo, runID), &run); err != nil {
		return false, err
	}
	if !strings.EqualFold(run.Status, "completed") {
		return true, nil
	}
	q := url.Values{"branch": {run.HeadBranch}, "event": {run.Event}, "per_page": {"1"}}
	var newest struct {
		WorkflowRuns []workflowRun `json:"workflow_runs"`
	}
	if err := c.condGetJSON(ctx, fmt.Sprintf("%s/repos/%s/actions/workflows/%d/runs?%s",
		c.baseURL, repo, run.WorkflowID, q.Encode()), &newest); err != nil {
		return false, err
	}
	return len(newest.WorkflowRuns) > 0 && newest.WorkflowRuns[0].ID > runID, nil
}

// checkRun is one check-run as the checks API lists it.
type checkRun struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"` // queued | in_progress | completed
	// success | failure | neutral | cancelled | timed_out | action_required | skipped | stale | ...
	Conclusion  string     `json:"conclusion"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
	HTMLURL     string     `json:"html_url"`
}

// commitStatus is one context of a commit's combined status: the newest post per context.
type commitStatus struct {
	Context     string     `json:"context"`
	State       string     `json:"state"` // success | failure | pending | error
	Description string     `json:"description"`
	TargetURL   string     `json:"target_url"`
	CreatedAt   *time.Time `json:"created_at"`
	UpdatedAt   *time.Time `json:"updated_at"`
}

// ciChecks folds a commit's newest check-runs and its status contexts into one job list, marking
// each failure that waits on a reviewer's label.
func ciChecks(runs []checkRun, statuses []commitStatus) []CICheck {
	// A job re-run (or cancelled and re-run by another event) keeps its old run on the commit; only the newest counts.
	newest := make(map[string]int64, len(runs))
	for _, r := range runs {
		newest[r.Name] = max(newest[r.Name], r.ID)
	}
	labels := make(map[string]string, len(statuses))
	checks := make([]CICheck, 0, len(newest)+len(statuses))
	for _, st := range statuses {
		ch := statusCheck(st.Context, st.State, st.TargetURL, st.CreatedAt, st.UpdatedAt)
		if ch.Conclusion == ciStateFailure {
			ch.NeedsLabel = labelAsked(st.Description)
		}
		if ch.NeedsLabel != "" {
			labels[strings.ToLower(st.Context)] = ch.NeedsLabel
		}
		checks = append(checks, ch)
	}
	jobs := make([]CICheck, 0, len(newest))
	for _, r := range runs {
		if r.ID != newest[r.Name] {
			continue
		}
		ch := CICheck{
			Name: r.Name, Status: r.Status, Conclusion: r.Conclusion,
			StartedAt: r.StartedAt, FinishedAt: r.CompletedAt, URL: r.HTMLURL,
		}
		// The job that posts a label-gated status often fails alongside it under the same name.
		if failedConclusion(r.Conclusion) {
			ch.NeedsLabel = labels[strings.ToLower(r.Name)]
		}
		jobs = append(jobs, ch)
	}
	return append(jobs, checks...)
}

// labelAskRe matches a status description asking for a PR label, e.g. "Apply the
// schema-approved label to acknowledge changes." or "… — trim, or add the docs-approved label".
var labelAskRe = regexp.MustCompile(
	`(?i)\b(?:apply|add)\s+(?:the\s+)?` + "[`'\"]?" + `([\w./:-]+)` + "[`'\"]?" + `\s+label\b`)

// labelAsked is the label a status description asks for, or "".
func labelAsked(description string) string {
	if m := labelAskRe.FindStringSubmatch(description); m != nil {
		return m[1]
	}
	return ""
}

// statusCheck folds a commit-status context into a check run's shape: pending is still running,
// anything else finished with that verdict (error reads as failure).
func statusCheck(name, state, link string, created, updated *time.Time) CICheck {
	ch := CICheck{Name: name, URL: link, StartedAt: created}
	switch strings.ToLower(state) {
	case ciStatePending:
		ch.Status = "in_progress"
	case "error":
		ch.Status, ch.Conclusion, ch.FinishedAt = "completed", ciStateFailure, updated
	default:
		ch.Status, ch.Conclusion, ch.FinishedAt = "completed", strings.ToLower(state), updated
	}
	return ch
}

// CI-status badge words returned by aggregateCIState (precedence failure >
// pending > needs-label > success > "").
const (
	ciStateSuccess = "success"
	ciStateFailure = "failure"
	ciStatePending = "pending"
	// CIStateNeedsLabel is a commit whose only failures wait on a reviewer's PR label.
	CIStateNeedsLabel = "needs-label"
)

func failedConclusion(conclusion string) bool {
	switch strings.ToLower(conclusion) {
	case ciStateFailure, "timed_out", "action_required", "startup_failure":
		return true
	}
	return false
}

// aggregateCIState reduces a commit's jobs into a single badge word. A job not yet completed
// counts as pending; neutral / skipped / stale and a superseded cancel don't move the needle.
func aggregateCIState(checks []CICheck) string {
	anyPending, anyLabel, anySuccess := false, false, false
	for _, c := range checks {
		switch {
		case !strings.EqualFold(c.Status, "completed"):
			anyPending = true
		case (failedConclusion(c.Conclusion) || c.Stuck) && c.NeedsLabel == "":
			return ciStateFailure
		case failedConclusion(c.Conclusion):
			anyLabel = true
		case strings.EqualFold(c.Conclusion, ciStateSuccess):
			anySuccess = true
		}
	}
	switch {
	case anyPending:
		return ciStatePending
	case anyLabel:
		return CIStateNeedsLabel
	case anySuccess:
		return ciStateSuccess
	default:
		return ""
	}
}

// TreeEntry is one path in a repository's recursive git tree: the path relative
// to the repo root, whether it is a file ("blob") or a directory ("tree"), and its
// git object SHA — a directory's changes whenever anything beneath it does. Mode is git's
// ("100644"), which a commit rewriting the file must keep.
type TreeEntry struct {
	Path string `json:"path"`
	Type string `json:"type"`
	SHA  string `json:"sha"`
	Mode string `json:"mode"`
}

// ErrNotFound is what a 404 from any read becomes, so a caller can tell "this
// file doesn't exist yet" (a normal state for an optional record, e.g. an
// analysis that hasn't been archived) from a real API failure.
var ErrNotFound = fmt.Errorf("ghclient: not found")

// ErrRateLimited is returned without calling GitHub while the token's budget is
// spent, so a caller can skip its work until the window refills.
var ErrRateLimited = errors.New("ghclient: rate limited")

// ErrTreeTruncated reports that GitHub truncated the recursive tree listing
// because the repository is too large to return in one response. Callers must
// treat a truncated listing as incomplete rather than as "these are all the
// files" — silently reconciling from a partial tree would delete or miss records.
var ErrTreeTruncated = fmt.Errorf("ghclient: git tree listing was truncated")

// Tree lists a ref's whole file tree in ONE request (git/trees?recursive=1),
// which is what makes scanning a directory of records cheap: the alternative —
// walking the contents API per directory — is a request per level per record.
// repo is "owner/name"; ref is a branch, tag, or SHA.
func (c *Client) Tree(ctx context.Context, repo, ref string) ([]TreeEntry, error) {
	if repo == "" || ref == "" {
		return nil, fmt.Errorf("ghclient: repo and ref are required")
	}
	u := fmt.Sprintf("%s/repos/%s/git/trees/%s?recursive=1", c.baseURL, repo, url.PathEscape(ref))
	var body struct {
		Truncated bool        `json:"truncated"`
		Tree      []TreeEntry `json:"tree"`
	}
	if err := c.condGetJSON(ctx, u, &body); err != nil {
		return nil, err
	}
	if body.Tree == nil {
		body.Tree = []TreeEntry{}
	}
	if body.Truncated {
		return body.Tree, ErrTreeTruncated
	}
	return body.Tree, nil
}

// FileContent reads one file's raw bytes at a ref. Uses the contents API with the
// raw media type so the caller gets the file itself rather than a base64 envelope
// (and so a file above the base64 endpoint's size limit still comes back).
func (c *Client) FileContent(ctx context.Context, repo, ref, path string) ([]byte, error) {
	if repo == "" || path == "" {
		return nil, fmt.Errorf("ghclient: repo and path are required")
	}
	u := fmt.Sprintf("%s/repos/%s/contents/%s", c.baseURL, repo, escapePath(path))
	if ref != "" {
		u += "?ref=" + url.QueryEscape(ref)
	}
	req, err := c.newGetRequest(ctx, u)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github.raw+json")
	return c.condRaw(req)
}

// escapePath percent-escapes each segment of a repo-relative path, leaving the
// separators intact — url.PathEscape on the whole path would escape the slashes
// and address a file whose name contains them.
func escapePath(p string) string {
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

// NewPullRequest are the fields for opening a pull request via the REST API.
// Head is the branch holding the change (bare name for a same-repo branch);
// Base is the branch to merge into.
type NewPullRequest struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	Head  string `json:"head"`
	Base  string `json:"base"`
	Draft bool   `json:"draft"`
}

// CreatedPullRequest is the subset of GitHub's create-PR response callers need
// to link and announce the new PR.
type CreatedPullRequest struct {
	Number int    `json:"number"`
	URL    string `json:"html_url"`
	Draft  bool   `json:"draft"`
}

// CreatePullRequest opens a pull request. The PR's author is whoever the
// client's token belongs to — that is the whole point of the gateway-side
// PR-open path: created with a user's PAT, the PR shows up in the repo's list
// under the human's name instead of the shared bot's.
func (c *Client) CreatePullRequest(ctx context.Context, repo string, pr NewPullRequest) (CreatedPullRequest, error) {
	if repo == "" || pr.Title == "" || pr.Head == "" || pr.Base == "" {
		return CreatedPullRequest{}, fmt.Errorf("ghclient: repo, title, head and base are required")
	}
	var out CreatedPullRequest
	if err := c.sendJSON(ctx, http.MethodPost, fmt.Sprintf("%s/repos/%s/pulls", c.baseURL, repo), pr, &out); err != nil {
		return CreatedPullRequest{}, err
	}
	if out.Number <= 0 || out.URL == "" {
		return CreatedPullRequest{}, fmt.Errorf("ghclient: create PR on %s answered without a number/url", repo)
	}
	return out, nil
}

// RepoPublic reports whether anyone may read repo; internal repos count as private.
func (c *Client) RepoPublic(ctx context.Context, repo string) (bool, error) {
	if repo == "" {
		return false, fmt.Errorf("ghclient: repo is required")
	}
	var out struct {
		Private *bool `json:"private"`
	}
	if err := c.getJSON(ctx, fmt.Sprintf("%s/repos/%s", c.baseURL, repo), &out); err != nil {
		return false, err
	}
	if out.Private == nil {
		return false, fmt.Errorf("ghclient: %s answered without its visibility", repo)
	}
	return !*out.Private, nil
}

// PullRequestEdit is the part of a PR UpdatePullRequest rewrites; a nil field is left as it is.
type PullRequestEdit struct {
	Title *string `json:"title,omitempty"`
	Body  *string `json:"body,omitempty"`
	State *string `json:"state,omitempty"`
}

// UpdatePullRequest rewrites repo#number's title, body and/or state as the token's owner.
func (c *Client) UpdatePullRequest(ctx context.Context, repo string, number int, edit PullRequestEdit) error {
	if repo == "" || number <= 0 || (edit.Title == nil && edit.Body == nil && edit.State == nil) {
		return fmt.Errorf("ghclient: repo, a positive number and a title, body or state are required")
	}
	return c.sendJSON(ctx, http.MethodPatch, fmt.Sprintf("%s/repos/%s/pulls/%d", c.baseURL, repo, number), edit, nil)
}

// AddLabels adds labels to repo#number as the token's owner, keeping the ones it has.
func (c *Client) AddLabels(ctx context.Context, repo string, number int, labels []string) error {
	if err := c.checkPRArgs(repo, number); err != nil {
		return err
	}
	if len(labels) == 0 {
		return fmt.Errorf("ghclient: a label is required")
	}
	return c.sendJSON(ctx, http.MethodPost, fmt.Sprintf("%s/repos/%s/issues/%d/labels", c.baseURL, repo, number),
		map[string][]string{"labels": labels}, nil)
}

// RemoveReviewRequest withdraws repo#number's review request to login, as the token's owner.
func (c *Client) RemoveReviewRequest(ctx context.Context, repo string, number int, login string) error {
	if err := c.checkPRArgs(repo, number); err != nil {
		return err
	}
	if login == "" {
		return fmt.Errorf("ghclient: a reviewer login is required")
	}
	return c.sendJSON(ctx, http.MethodDelete,
		fmt.Sprintf("%s/repos/%s/pulls/%d/requested_reviewers", c.baseURL, repo, number),
		map[string][]string{"reviewers": {login}}, nil)
}

// ReactToComment adds content (e.g. "eyes") to a PR review comment when inline, else to an issue comment.
func (c *Client) ReactToComment(ctx context.Context, repo string, commentID int64, inline bool, content string) error {
	if repo == "" || commentID == 0 {
		return fmt.Errorf("ghclient: repo and a comment id are required")
	}
	kind := "issues"
	if inline {
		kind = "pulls"
	}
	endpoint := fmt.Sprintf("%s/repos/%s/%s/comments/%d/reactions", c.baseURL, repo, kind, commentID)
	return c.sendJSON(ctx, http.MethodPost, endpoint, map[string]string{"content": content}, nil)
}

// SetCommitStatus posts state (success, failure, pending or error) under statusContext on sha, as the token's owner.
func (c *Client) SetCommitStatus(ctx context.Context, repo, sha, state, statusContext, description string) error {
	if repo == "" || sha == "" || statusContext == "" {
		return fmt.Errorf("ghclient: repo, sha and a context are required")
	}
	return c.sendJSON(ctx, http.MethodPost, fmt.Sprintf("%s/repos/%s/statuses/%s", c.baseURL, repo, sha),
		map[string]string{"state": state, "context": statusContext, "description": description}, nil)
}

// MarkPullRequestReadyForReview flips a draft PR to ready-for-review — the
// human's sign-off, which is what asks the code owners for review.
//
// It goes through GraphQL because the REST API has no un-draft operation: draft
// is settable only at creation there, and markPullRequestReadyForReview is the
// documented path. That needs the PR's node id, hence the REST lookup first.
func (c *Client) MarkPullRequestReadyForReview(ctx context.Context, repo string, number int) error {
	if repo == "" || number <= 0 {
		return fmt.Errorf("ghclient: repo and a positive number are required")
	}
	nodeID, err := c.pullRequestNodeID(ctx, repo, number)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"query": `mutation($id: ID!) {
  markPullRequestReadyForReview(input: {pullRequestId: $id}) {
    pullRequest { isDraft }
  }
}`,
		"variables": map[string]any{"id": nodeID},
	}
	// GraphQL answers 200 with an `errors` array on a rejected mutation, so a
	// transport-level success is not proof the PR flipped.
	var out struct {
		Data struct {
			MarkPullRequestReadyForReview struct {
				PullRequest struct {
					IsDraft bool `json:"isDraft"`
				} `json:"pullRequest"`
			} `json:"markPullRequestReadyForReview"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := c.sendJSON(ctx, http.MethodPost, c.graphQLURL(), payload, &out); err != nil {
		return err
	}
	if len(out.Errors) > 0 {
		return fmt.Errorf("ghclient: mark %s#%d ready for review: %s", repo, number, out.Errors[0].Message)
	}
	if out.Data.MarkPullRequestReadyForReview.PullRequest.IsDraft {
		return fmt.Errorf("ghclient: %s#%d is still a draft after the mutation", repo, number)
	}
	return nil
}

// pullRequestNodeID resolves a PR's GraphQL node id, which the ready-for-review
// mutation takes instead of (repo, number).
func (c *Client) pullRequestNodeID(ctx context.Context, repo string, number int) (string, error) {
	var pr struct {
		NodeID string `json:"node_id"`
	}
	if err := c.getJSON(ctx, fmt.Sprintf("%s/repos/%s/pulls/%d", c.baseURL, repo, number), &pr); err != nil {
		return "", err
	}
	if pr.NodeID == "" {
		return "", fmt.Errorf("ghclient: %s#%d has no node id", repo, number)
	}
	return pr.NodeID, nil
}

// graphQLURL derives the GraphQL endpoint from the REST base. GitHub Enterprise
// serves it as a sibling of /api/v3, hence the trim rather than a hard-coded host.
func (c *Client) graphQLURL() string {
	if c.baseURL == DefaultBaseURL {
		return "https://api.github.com/graphql"
	}
	return strings.TrimSuffix(c.baseURL, "/api/v3") + "/api/graphql"
}

// newGetRequest builds an authenticated GitHub API GET.
func (c *Client) newGetRequest(ctx context.Context, endpoint string) (*http.Request, error) {
	return c.newRequest(ctx, http.MethodGet, endpoint, nil)
}

// newRequest builds an authenticated GitHub API request with the standard
// headers.
func (c *Client) newRequest(ctx context.Context, method, endpoint string, body io.Reader) (*http.Request, error) {
	return c.newRequestAs(ctx, c.ownerOf(endpoint), method, endpoint, body)
}

// newRequestAs is newRequest for an endpoint whose URL does not name the owner.
func (c *Client) newRequestAs(
	ctx context.Context, owner, method, endpoint string, body io.Reader,
) (*http.Request, error) {
	tok, err := c.tokenFor(ctx, owner)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	return req, nil
}

// maxRawFileBytes caps a single file read. The records the gateway reads out of a
// repo are small JSON/YAML/CSV documents; the cap keeps a surprise (a committed
// binary) from ballooning a request.
const maxRawFileBytes = 4 << 20

// condRaw executes req and returns the response body verbatim, for the endpoints
// that answer with content rather than a JSON envelope — sending an
// If-None-Match when a prior response for the same URL carried an ETag. A 304
// costs nothing against the rate limit and is served from the memo, so polling an
// unchanged repository is effectively free.
//
// Safe only for pure content GETs: the memo is keyed by URL alone, so an endpoint
// whose response varies by anything else (a header, the caller's identity) needs
// an unconditional path instead of this one.
func (c *Client) condRaw(req *http.Request) ([]byte, error) {
	key := req.URL.String()
	prior, hasPrior := c.cachedCond(key)
	if hasPrior {
		req.Header.Set("If-None-Match", prior.etag)
	}

	resp, err := c.send(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified && hasPrior {
		return prior.body, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRawFileBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		c.forgetCond(key)
		return nil, fmt.Errorf("%w: %s", ErrNotFound, req.URL.Path)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// A 304 we can't satisfy from the memo lands here: serving its empty body as
		// the file would silently blank a record.
		return nil, newStatusError(req, resp, body)
	}
	if etag := resp.Header.Get("ETag"); etag != "" && len(body) <= maxCondBodyBytes {
		c.storeCond(key, condEntry{etag: etag, body: body})
	}
	return body, nil
}

func (c *Client) cachedCond(key string) (condEntry, bool) {
	c.condMu.Lock()
	defer c.condMu.Unlock()
	e, ok := c.cond[key]
	return e, ok
}

func (c *Client) storeCond(key string, e condEntry) {
	c.condMu.Lock()
	defer c.condMu.Unlock()
	if c.cond == nil || len(c.cond) >= maxCondEntries {
		c.cond = make(map[string]condEntry, maxCondEntries/2)
	}
	c.cond[key] = e
}

func (c *Client) forgetCond(key string) {
	c.condMu.Lock()
	defer c.condMu.Unlock()
	delete(c.cond, key)
}

// prRecentlyMissing reports whether GitHub answered 404 for this PR inside the
// window earned by its consecutive-miss count.
func (c *Client) prRecentlyMissing(repo string, number int) bool {
	c.missingMu.Lock()
	defer c.missingMu.Unlock()
	e, ok := c.missingPR[prKey(repo, number)]
	if !ok {
		return false
	}
	if time.Since(e.at) >= missingPRTTLFor(e.failures) {
		return false
	}
	return true
}

// missingPRTTLFor doubles the re-probe window per consecutive 404, up to
// maxMissingPRTTL. A ref that resolves on its first re-probe still costs only
// missingPRTTL of staleness.
func missingPRTTLFor(failures int) time.Duration {
	ttl := missingPRTTL
	for range max(failures-1, 0) {
		ttl *= 2
		if ttl >= maxMissingPRTTL {
			return maxMissingPRTTL
		}
	}
	return ttl
}

func (c *Client) notePRMissing(repo string, number int) {
	c.missingMu.Lock()
	defer c.missingMu.Unlock()
	if c.missingPR == nil || len(c.missingPR) >= maxMissingPREntries {
		c.missingPR = make(map[string]missingPREntry, maxMissingPREntries/2)
	}
	key := prKey(repo, number)
	c.missingPR[key] = missingPREntry{at: time.Now(), failures: c.missingPR[key].failures + 1}
}

// forgetPRMissing drops a ref's miss memo once GitHub answers for it, so the
// consecutive-miss count stays consecutive.
func (c *Client) forgetPRMissing(repo string, number int) {
	c.missingMu.Lock()
	defer c.missingMu.Unlock()
	delete(c.missingPR, prKey(repo, number))
}

func prKey(repo string, number int) string {
	return repo + "#" + strconv.Itoa(number)
}

// noteRateLimit warns once the token's hourly budget runs low, and says so
// outright when GitHub has started refusing, pausing the client until the budget
// refills. The budget is shared with every other consumer of the same PAT, so
// this is the only place the gateway can see itself approaching the cliff.
func (c *Client) noteRateLimit(req *http.Request, resp *http.Response) {
	refused := resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests
	if refused {
		if secs, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && secs > 0 {
			c.pauseUntil(time.Now().Add(time.Duration(secs) * time.Second))
		}
	}
	remaining, err := strconv.Atoi(resp.Header.Get("X-RateLimit-Remaining"))
	if err != nil {
		return
	}
	if refused && remaining == 0 {
		if reset, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			c.pauseUntil(time.Unix(reset, 0))
		}
		slog.ErrorContext(req.Context(), "github: rate limit exhausted",
			"path", req.URL.Path,
			"limit", resp.Header.Get("X-RateLimit-Limit"),
			"resetUnix", resp.Header.Get("X-RateLimit-Reset"))
		return
	}
	if remaining <= lowRateLimitRemaining {
		slog.WarnContext(req.Context(), "github: rate limit running low",
			"remaining", remaining,
			"limit", resp.Header.Get("X-RateLimit-Limit"),
			"resetUnix", resp.Header.Get("X-RateLimit-Reset"))
	}
}

// send executes req unless GitHub has asked the client to back off, and records
// what the response says about the remaining budget.
func (c *Client) send(req *http.Request) (*http.Response, error) {
	if until := c.rateLimitedUntil(); time.Now().Before(until) {
		return nil, fmt.Errorf("%w until %s: %s %s",
			ErrRateLimited, until.UTC().Format(time.RFC3339), req.Method, req.URL.Path)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	c.noteRateLimit(req, resp)
	return resp, nil
}

func (c *Client) rateLimitedUntil() time.Time {
	c.limitMu.Lock()
	defer c.limitMu.Unlock()
	return c.limitedUntil
}

// pauseUntil extends the back-off window; it never shortens one already set.
func (c *Client) pauseUntil(until time.Time) {
	if latest := time.Now().Add(maxRateLimitPause); until.After(latest) {
		until = latest
	}
	c.limitMu.Lock()
	defer c.limitMu.Unlock()
	if until.After(c.limitedUntil) {
		c.limitedUntil = until
	}
}

// condDo is do for a GET that condRaw may ask conditionally.
func (c *Client) condDo(req *http.Request, out any) error {
	raw, err := c.condRaw(req)
	if err != nil {
		return err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("ghclient: decode %s response: %w", req.URL.Path, err)
		}
	}
	return nil
}

// do executes req, decoding a 2xx JSON body into out (nil to discard), and
// turning a non-2xx into an error carrying a truncated response body.
func (c *Client) do(req *http.Request, out any) error {
	return c.decode(req, out, false)
}

// doStreamed is do for a body with no size bound, such as a compare listing every file's patch.
func (c *Client) doStreamed(req *http.Request, out any) error {
	return c.decode(req, out, true)
}

func (c *Client) decode(req *http.Request, out any, streamed bool) error {
	resp, err := c.send(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	ok := resp.StatusCode >= 200 && resp.StatusCode < 300
	if ok && streamed && out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("ghclient: decode %s response: %w", req.URL.Path, err)
		}
		return nil
	}
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%w: %s", ErrNotFound, req.URL.Path)
	}
	if !ok {
		return newStatusError(req, resp, respBody)
	}
	if out != nil && len(respBody) > 0 {
		if err := json.Unmarshal(respBody, out); err != nil {
			return fmt.Errorf("ghclient: decode %s response: %w", req.URL.Path, err)
		}
	}
	return nil
}
