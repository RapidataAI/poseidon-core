package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/modules/github/internal/ghapp"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github/internal/ghclient"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github/internal/ghinstall"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vcsapi"
)

const (
	appTokenRenewBefore = 5 * time.Minute
	maxJobLogRead       = 64 << 20

	rawImageBase    = "https://raw.githubusercontent.com/"
	attachmentsBase = "https://github.com/user-attachments/assets/"
)

var (
	imageUUIDRE      = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	imageExactUUIDRE = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	imageRepoNameRE  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// provider implements vcsapi.Provider, moduleapi.PROpener, and moduleapi.WorkloadTokenSource.
type provider struct {
	host             string
	apiBaseURL       string
	defaultNamespace string
	gateway          *ghclient.Client
	people           *personCreds
	installs         *ghinstall.Service
	appOps           *appOps
	httpClient       *http.Client
	actors           *accounts
}

// LinkedPerson is the person who linked login's GitHub account in Poseidon; ok is false when nobody did.
func (p *provider) LinkedPerson(ctx context.Context, login string) (moduleapi.User, bool) {
	return p.actors.User(ctx, login, 0)
}

var (
	_ vcsapi.Provider               = (*provider)(nil)
	_ moduleapi.PROpener            = (*provider)(nil)
	_ moduleapi.WorkloadTokenSource = workloadTokenAdapter{}
)

type workloadTokenAdapter struct{ p *provider }

func (a workloadTokenAdapter) Info() moduleapi.VCSProviderInfo {
	return a.p.Provider()
}

func (a workloadTokenAdapter) WorkloadEnv(
	ctx context.Context, vessel, ownerID string, fresh bool,
) (moduleapi.VCSWorkloadEnv, error) {
	return a.p.WorkloadEnv(ctx, vessel, ownerID, fresh)
}

func (p *provider) Info() vcsapi.ProviderInfo {
	imageHosts := []string{defaultHost, "githubusercontent.com"}
	if p.host != "" && p.host != defaultHost {
		imageHosts = []string{p.host}
	}
	return vcsapi.ProviderInfo{
		ID:               ID,
		DisplayName:      "GitHub",
		Host:             p.host,
		DefaultNamespace: p.defaultNamespace,
		NotConnectedCode: "github_not_connected",
		SettingsHint:     "Settings → GitHub → Connect GitHub",
		PRPathSegment:    "pull",
		BlobPathSegment:  "blob",
		ImageHosts:       imageHosts,
	}
}

func (p *provider) Capabilities() vcsapi.Capabilities {
	return vcsapi.Capabilities{
		CanAutoMerge:        true,
		HasViewedState:      true,
		HasCommitStatus:     true,
		HasCheckRuns:        true,
		HasDeployments:      true,
		HasRepoProvisioning: true,
	}
}

func (p *provider) Reader() vcsapi.Reader {
	if p.gateway == nil {
		return nil
	}
	return &readerAdapter{cl: p.gateway, host: p.host}
}

func (p *provider) Person() vcsapi.PersonVCS {
	return p.people
}

func (p *provider) Tokens() vcsapi.WorkloadTokens {
	return p.installs
}

func (p *provider) RepoWriter() vcsapi.RepoWriter {
	if p.appOps == nil || (p.appOps.app == nil && p.appOps.reposApp == nil) {
		return nil
	}
	return p.appOps
}

func (p *provider) CI() vcsapi.CI {
	if p.appOps == nil && p.gateway == nil {
		return nil
	}
	return &ciAdapter{ops: p.appOps, gw: p.gateway}
}

func (p *provider) Deployments() vcsapi.Deployments {
	if p.appOps == nil || p.appOps.app == nil {
		return nil
	}
	return p.appOps
}

func (p *provider) Hints(ref moduleapi.PRRef) moduleapi.PRHints {
	if ref.Repo == "" || ref.Number <= 0 {
		return moduleapi.PRHints{
			ProviderName:  "GitHub",
			ReadThreads:   "gh pr view <number> -R <owner/repo> --comments",
			Reply:         "gh api repos/<owner/repo>/pulls/<number>/comments -f body=...",
			RequestReview: "gh pr edit <number> -R <owner/repo> --add-reviewer <login>",
			Checks:        "gh pr checks <number> -R <owner/repo> (and gh run view <run-id> --log-failed)",
		}
	}
	return moduleapi.PRHints{
		ProviderName:  "GitHub",
		ReadThreads:   fmt.Sprintf("gh pr view %d -R %s --comments", ref.Number, ref.Repo),
		Reply:         fmt.Sprintf("gh api repos/%s/pulls/%d/comments -f body=...", ref.Repo, ref.Number),
		RequestReview: fmt.Sprintf("gh pr edit %d -R %s --add-reviewer <login>", ref.Number, ref.Repo),
		Checks:        fmt.Sprintf("gh pr checks %d -R %s (and gh run view <run-id> --log-failed)", ref.Number, ref.Repo),
	}
}

// Provider implements moduleapi.PROpener.
func (p *provider) Provider() moduleapi.VCSProviderInfo {
	info := p.Info()
	return moduleapi.VCSProviderInfo{
		ID:               info.ID,
		DisplayName:      info.DisplayName,
		Host:             info.Host,
		NotConnectedCode: info.NotConnectedCode,
		SettingsHint:     info.SettingsHint,
	}
}

// Credential implements moduleapi.PROpener.
func (p *provider) Credential(ctx context.Context, userID string) (moduleapi.PRCredential, bool, error) {
	cred, ok, err := p.people.CredentialForUser(ctx, userID)
	if errors.Is(err, vcsapi.ErrReconnect) {
		return moduleapi.PRCredential{}, false, fmt.Errorf("%w: %v", moduleapi.ErrPRCredentialExpired, err)
	}
	return cred, ok, err
}

// OpenPullRequest implements moduleapi.PROpener.
func (p *provider) OpenPullRequest(
	ctx context.Context, cred moduleapi.PRCredential, repo string, pr moduleapi.NewPullRequest,
) (moduleapi.CreatedPullRequest, error) {
	if _, _, ok := validGitHubRepo(repo); !ok {
		return moduleapi.CreatedPullRequest{}, fmt.Errorf(
			"%w: github repo %q must be owner/name", moduleapi.ErrInvalidPRRepo, repo,
		)
	}
	cl := ghclient.New(cred.Token, p.apiBaseURL, p.httpClient)
	cl.SetHost(p.host)
	created, err := cl.CreatePullRequest(ctx, repo, ghclient.NewPullRequest{
		Title: pr.Title, Body: pr.Body, Head: pr.Head, Base: pr.Base, Draft: pr.Draft,
	})
	if err != nil {
		switch {
		case errors.Is(err, ghclient.ErrUnauthorized):
			return moduleapi.CreatedPullRequest{}, fmt.Errorf("%w: %v", moduleapi.ErrVCSUnauthorized, err)
		case errors.Is(err, ghclient.ErrForbidden):
			return moduleapi.CreatedPullRequest{}, fmt.Errorf("%w: %v", moduleapi.ErrVCSForbidden, err)
		case errors.Is(err, ghclient.ErrServerError):
			return moduleapi.CreatedPullRequest{}, fmt.Errorf("%w: %v", moduleapi.ErrVCSUnavailable, err)
		default:
			return moduleapi.CreatedPullRequest{}, err
		}
	}
	return moduleapi.CreatedPullRequest{Number: created.Number, URL: created.URL, Draft: created.Draft}, nil
}

// RepoPublic implements moduleapi.PRRepoVisibility.
func (p *provider) RepoPublic(ctx context.Context, cred moduleapi.PRCredential, repo string) (bool, error) {
	if _, _, ok := validGitHubRepo(repo); !ok {
		return false, fmt.Errorf("%w: github repo %q must be owner/name", moduleapi.ErrInvalidPRRepo, repo)
	}
	cl := ghclient.New(cred.Token, p.apiBaseURL, p.httpClient)
	cl.SetHost(p.host)
	return cl.RepoPublic(ctx, repo)
}

// WorkloadEnv implements moduleapi.WorkloadTokenSource for GET /agent/secrets.
func (p *provider) WorkloadEnv(
	ctx context.Context, vessel, ownerID string, fresh bool,
) (moduleapi.VCSWorkloadEnv, error) {
	if p.installs == nil {
		return moduleapi.VCSWorkloadEnv{Provider: ID, Host: p.host}, vcsapi.ErrAppOff
	}
	set, err := p.installs.For(ctx, vessel, ownerID, vcsapi.TokenOptions{Fresh: fresh})
	if err != nil {
		return moduleapi.VCSWorkloadEnv{
			Provider: ID,
			Host:     p.host,
			Error:    p.installs.Explain(ctx, ownerID, err),
		}, err
	}
	author := p.installs.Author(ctx, set.Primary)
	env := maps.Clone(set.Env)
	if env == nil {
		env = map[string]string{}
	}
	env["GH_HOST"] = p.host
	if login, email, ok := p.people.CoAuthor(ctx, ownerID); ok {
		env["POSEIDON_VCS_LOGIN"], env["POSEIDON_VCS_COAUTHOR_EMAIL"] = login, email
	}
	if set.Primary != "" {
		env["GITHUB_TOKEN"] = set.Primary
		env["GH_TOKEN"] = set.Primary
	}
	var authorOut *moduleapi.VCSCommitAuthor
	if author.Name != "" || author.Email != "" {
		authorOut = &moduleapi.VCSCommitAuthor{Name: author.Name, Email: author.Email}
	}
	return moduleapi.VCSWorkloadEnv{
		Provider:  ID,
		Host:      p.host,
		Username:  "x-access-token",
		Primary:   set.Primary,
		Tokens:    set.ByNamespace,
		ExpiresAt: set.ExpiresAt.UTC().Format(time.RFC3339),
		Author:    authorOut,
		Env:       env,
	}, nil
}

// translateGHClientError maps ghclient sentinel errors into provider-neutral vcsapi errors.
func translateGHClientError(err error) error {
	if err == nil {
		return nil
	}
	if ref, ok := errors.AsType[*ghclient.RefusedError](err); ok {
		return &vcsapi.RefusedError{Reason: ref.Reason}
	}
	switch {
	case errors.Is(err, ghclient.ErrUnauthorized):
		return fmt.Errorf("%w: %s", vcsapi.ErrUnauthorized, err.Error())
	case errors.Is(err, ghclient.ErrForbidden):
		return fmt.Errorf("%w: %s", vcsapi.ErrForbidden, err.Error())
	case errors.Is(err, ghclient.ErrNotFound):
		return fmt.Errorf("%w: %s", vcsapi.ErrNotFound, err.Error())
	case errors.Is(err, ghclient.ErrConflict):
		return fmt.Errorf("%w: %s", vcsapi.ErrConflict, err.Error())
	case errors.Is(err, ghclient.ErrRateLimited):
		return fmt.Errorf("%w: %s", vcsapi.ErrRateLimited, err.Error())
	default:
		return err
	}
}

func translateGHAppError(err error) error {
	if err == nil {
		return nil
	}
	var api *ghapp.APIError
	if !errors.As(err, &api) {
		return err
	}
	switch api.Status {
	case http.StatusUnauthorized:
		return fmt.Errorf("%w: %s", vcsapi.ErrUnauthorized, api.Error())
	case http.StatusForbidden:
		return fmt.Errorf("%w: %s", vcsapi.ErrForbidden, api.Error())
	case http.StatusNotFound:
		return fmt.Errorf("%w: %s", vcsapi.ErrNotFound, api.Error())
	case http.StatusConflict, http.StatusUnprocessableEntity:
		return fmt.Errorf("%w: %s", vcsapi.ErrConflict, api.Error())
	case http.StatusTooManyRequests:
		return fmt.Errorf("%w: %s", vcsapi.ErrRateLimited, api.Error())
	default:
		return err
	}
}

// readerAdapter adapts *ghclient.Client to vcsapi.Reader.
type readerAdapter struct {
	vcsapi.UnimplementedReader
	cl   *ghclient.Client
	host string
}

var _ vcsapi.Reader = (*readerAdapter)(nil)

func (r *readerAdapter) GetPullRequest(ctx context.Context, repo string, number int) (vcsapi.PullRequest, error) {
	pr, err := r.cl.GetPullRequest(ctx, repo, number)
	if err != nil {
		return vcsapi.PullRequest{}, translateGHClientError(err)
	}
	return vcsapi.PullRequest{
		Provider: ID, State: pr.State, Draft: pr.Draft, Title: pr.Title, URL: pr.URL,
		HeadSHA: pr.HeadSHA, HeadRef: pr.HeadRef, BaseRef: pr.BaseRef,
		Additions: pr.Additions, Deletions: pr.Deletions, ChangedFiles: pr.ChangedFiles,
		Mergeable: pr.Mergeable, Body: pr.Body, Author: pr.Author, CreatedAt: pr.CreatedAt, MergeSHA: pr.MergeSHA,
	}, nil
}

func (r *readerAdapter) ListPullRequestFiles(
	ctx context.Context, repo string, number int,
) ([]vcsapi.PullRequestFile, error) {
	files, err := r.cl.ListPullRequestFiles(ctx, repo, number)
	if err != nil {
		return nil, translateGHClientError(err)
	}
	out := make([]vcsapi.PullRequestFile, len(files))
	for i, f := range files {
		out[i] = vcsapi.PullRequestFile{
			Path: f.Path, PreviousPath: f.PreviousPath, Status: f.Status,
			Additions: f.Additions, Deletions: f.Deletions, Patch: f.Patch,
		}
	}
	return out, nil
}

func (r *readerAdapter) ListPullRequestReviews(ctx context.Context, repo string, number int) ([]vcsapi.Review, error) {
	reviews, err := r.cl.ListPullRequestReviews(ctx, repo, number)
	if err != nil {
		return nil, translateGHClientError(err)
	}
	out := make([]vcsapi.Review, len(reviews))
	for i, rv := range reviews {
		out[i] = vcsapi.Review{
			ID: rv.ID, ReviewID: strconv.FormatInt(rv.ID, 10), State: rv.State, Body: rv.Body,
			User: rv.User, UserType: rv.UserType, Association: rv.Association, URL: rv.URL, CommitID: rv.CommitID,
		}
	}
	return out, nil
}

func (r *readerAdapter) ListIssueComments(ctx context.Context, repo string, number int) ([]vcsapi.Comment, error) {
	comments, err := r.cl.ListIssueComments(ctx, repo, number)
	if err != nil {
		return nil, translateGHClientError(err)
	}
	return convertComments(comments), nil
}

func (r *readerAdapter) ListReviewComments(ctx context.Context, repo string, number int) ([]vcsapi.Comment, error) {
	comments, err := r.cl.ListReviewComments(ctx, repo, number)
	if err != nil {
		return nil, translateGHClientError(err)
	}
	return convertComments(comments), nil
}

func convertComments(in []ghclient.Comment) []vcsapi.Comment {
	out := make([]vcsapi.Comment, len(in))
	for i, c := range in {
		idStr := strconv.FormatInt(c.ID, 10)
		inReplyStr := ""
		threadID := ""
		reviewRef := ""
		if c.InReplyToID != 0 {
			inReplyStr = strconv.FormatInt(c.InReplyToID, 10)
		}
		if c.ReviewID != 0 {
			reviewRef = strconv.FormatInt(c.ReviewID, 10)
		}
		if c.Inline {
			if inReplyStr != "" {
				threadID = inReplyStr
			} else {
				threadID = idStr
			}
		}
		out[i] = vcsapi.Comment{
			ID: c.ID, CommentID: idStr, ThreadID: threadID, Body: c.Body, User: c.User, URL: c.URL,
			Path: c.Path, Inline: c.Inline, InReplyToID: c.InReplyToID, InReplyTo: inReplyStr,
			ReviewID: c.ReviewID, ReviewRef: reviewRef, Line: c.Line, UserType: c.UserType, Association: c.Association,
			CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
		}
	}
	return out
}

func (r *readerAdapter) OpenPullRequests(ctx context.Context, repo string) ([]vcsapi.OpenPullRequest, error) {
	prs, err := r.cl.OpenPullRequests(ctx, repo)
	if err != nil {
		return nil, translateGHClientError(err)
	}
	out := make([]vcsapi.OpenPullRequest, len(prs))
	for i, p := range prs {
		out[i] = vcsapi.OpenPullRequest{
			Number: p.Number, Title: p.Title, URL: p.URL,
			HeadSHA: p.HeadSHA, HeadRef: p.HeadRef, BaseRef: p.BaseRef, Draft: p.Draft,
		}
	}
	return out, nil
}

func (r *readerAdapter) ReviewRequestsFor(ctx context.Context, login string) ([]vcsapi.RequestedReview, error) {
	prs, err := r.cl.ReviewRequestsFor(ctx, login)
	if err != nil {
		return nil, translateGHClientError(err)
	}
	out := make([]vcsapi.RequestedReview, len(prs))
	for i, p := range prs {
		out[i] = vcsapi.RequestedReview{Repo: p.Repo, Number: p.Number, Title: p.Title, URL: p.URL, Author: p.Author}
	}
	return out, nil
}

func (r *readerAdapter) PullRequestsForCommit(
	ctx context.Context, repo, sha string,
) ([]vcsapi.CommitPullRequest, error) {
	prs, err := r.cl.PullRequestsForCommit(ctx, repo, sha)
	if err != nil {
		return nil, translateGHClientError(err)
	}
	out := make([]vcsapi.CommitPullRequest, len(prs))
	for i, p := range prs {
		out[i] = vcsapi.CommitPullRequest{
			Number: p.Number, State: p.State, Author: p.Author, Title: p.Title,
			URL: p.URL, HeadRef: p.HeadRef, HeadSHA: p.HeadSHA,
		}
	}
	return out, nil
}

func (r *readerAdapter) CommitAuthorLogin(ctx context.Context, repo, sha string) (string, error) {
	login, err := r.cl.CommitAuthorLogin(ctx, repo, sha)
	return login, translateGHClientError(err)
}

func (r *readerAdapter) CIRollup(ctx context.Context, repo, sha string) (string, []vcsapi.CICheck, error) {
	state, checks, err := r.cl.CIRollup(ctx, repo, sha)
	if err != nil {
		return "", nil, translateGHClientError(err)
	}
	out := make([]vcsapi.CICheck, len(checks))
	for i, c := range checks {
		out[i] = vcsapi.CICheck{
			Name: c.Name, Status: c.Status, Conclusion: c.Conclusion,
			StartedAt: c.StartedAt, FinishedAt: c.FinishedAt, URL: c.URL,
			NeedsLabel: c.NeedsLabel, Stuck: c.Stuck,
		}
	}
	return state, out, nil
}

func (r *readerAdapter) CombinedCIState(ctx context.Context, repo, sha string) (string, error) {
	state, err := r.cl.CombinedCIState(ctx, repo, sha)
	return state, translateGHClientError(err)
}

func (r *readerAdapter) Tree(ctx context.Context, repo, ref string) ([]vcsapi.TreeEntry, error) {
	entries, err := r.cl.Tree(ctx, repo, ref)
	out := make([]vcsapi.TreeEntry, len(entries))
	for i, e := range entries {
		out[i] = vcsapi.TreeEntry{Path: e.Path, Type: e.Type, SHA: e.SHA, Mode: e.Mode}
	}
	return out, translateGHClientError(err)
}

func (r *readerAdapter) FileContent(ctx context.Context, repo, ref, path string) ([]byte, error) {
	data, err := r.cl.FileContent(ctx, repo, ref, path)
	return data, translateGHClientError(err)
}

func (r *readerAdapter) Tarball(ctx context.Context, repo, ref string) (io.ReadCloser, error) {
	rc, err := r.cl.Tarball(ctx, repo, ref)
	return rc, translateGHClientError(err)
}

func (r *readerAdapter) FetchImage(ctx context.Context, rawURL, ifNoneMatch string, limit int64) (vcsapi.Image, error) {
	img, err := r.cl.FetchImage(ctx, rawURL, ifNoneMatch, limit)
	if err != nil {
		return vcsapi.Image{}, translateGHClientError(err)
	}
	return vcsapi.Image{
		Data: img.Data, ContentType: img.ContentType, ETag: img.ETag, NotModified: img.NotModified,
	}, nil
}

// ResolveImageURL validates and rewrites a GitHub or GHES PR image URL for authenticated fetch.
func (r *readerAdapter) ResolveImageURL(rawURL, repo string) (string, bool) {
	owner, _, ok := validGitHubRepo(repo)
	if !ok {
		return "", false
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return "", false
	}
	seg, ok := imagePathSegments(u)
	if !ok {
		return "", false
	}
	configuredHost := strings.ToLower(strings.TrimSpace(r.host))
	if configuredHost == "" {
		configuredHost = defaultHost
	}
	urlHost := strings.ToLower(u.Hostname())
	if configuredHost == defaultHost {
		switch urlHost {
		case defaultHost:
			return resolveGitHubHostImage(seg, owner, attachmentsBase, rawImageBase, true)
		case "raw.githubusercontent.com":
			if len(seg) >= 4 && imageOwnRepo(seg, owner) {
				return rawImageBase + strings.Join(seg, "/"), true
			}
		case "private-user-images.githubusercontent.com":
			if id := imageUUIDRE.FindString(u.Path); id != "" {
				return attachmentsBase + strings.ToLower(id), true
			}
		}
		return "", false
	}
	ghesAttachments := "https://" + configuredHost + "/user-attachments/assets/"
	ghesBase := "https://" + configuredHost + "/"
	switch urlHost {
	case configuredHost:
		return resolveGitHubHostImage(seg, owner, ghesAttachments, ghesBase, false)
	case "raw." + configuredHost:
		if len(seg) >= 4 && imageOwnRepo(seg, owner) {
			return "https://raw." + configuredHost + "/" + strings.Join(seg, "/"), true
		}
	}
	return "", false
}

func resolveGitHubHostImage(seg []string, owner, attachBase, rawBase string, stripRawVerb bool) (string, bool) {
	switch {
	case len(seg) == 3 && seg[0] == "user-attachments" && seg[1] == "assets" && imageExactUUIDRE.MatchString(seg[2]):
		return attachBase + strings.ToLower(seg[2]), true
	case len(seg) == 5 && seg[2] == "assets" && imageOwnRepo(seg, owner) && imageExactUUIDRE.MatchString(seg[4]):
		return attachBase + strings.ToLower(seg[4]), true
	case len(seg) >= 5 && (seg[2] == "blob" || seg[2] == "raw") && imageOwnRepo(seg, owner):
		if stripRawVerb {
			rest := append([]string{seg[0], seg[1]}, seg[3:]...)
			return rawBase + strings.Join(rest, "/"), true
		}
		rest := append([]string{seg[0], seg[1], "raw"}, seg[3:]...)
		return rawBase + strings.Join(rest, "/"), true
	}
	return "", false
}

// imagePathSegments splits u's escaped path and refuses empty, dot, or slash-hiding segments.
func imagePathSegments(u *url.URL) ([]string, bool) {
	seg := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
	for _, s := range seg {
		d, err := url.PathUnescape(s)
		if err != nil || d == "" || d == "." || d == ".." || strings.ContainsAny(d, `/\`) {
			return nil, false
		}
	}
	return seg, true
}

func imageOwnRepo(seg []string, owner string) bool {
	return strings.EqualFold(seg[0], owner) && imageRepoNameRE.MatchString(seg[1])
}

func (r *readerAdapter) Contains(ctx context.Context, repo, base, head string) (bool, error) {
	ok, err := r.cl.Contains(ctx, repo, base, head)
	return ok, translateGHClientError(err)
}

func (r *readerAdapter) Compare(ctx context.Context, repo, base, head string) (vcsapi.Comparison, error) {
	c, err := r.cl.Compare(ctx, repo, base, head)
	if err != nil {
		return vcsapi.Comparison{}, translateGHClientError(err)
	}
	return vcsapi.Comparison{Status: c.Status, AheadBy: c.AheadBy, BehindBy: c.BehindBy}, nil
}

func (r *readerAdapter) CommitSHA(ctx context.Context, repo, ref string) (string, error) {
	sha, err := r.cl.CommitSHA(ctx, repo, ref)
	return sha, translateGHClientError(err)
}

func (r *readerAdapter) Tags(ctx context.Context, repo string, n int) ([]vcsapi.Tag, error) {
	tags, err := r.cl.Tags(ctx, repo, n)
	if err != nil {
		return nil, translateGHClientError(err)
	}
	out := make([]vcsapi.Tag, len(tags))
	for i, t := range tags {
		out[i] = vcsapi.Tag{Name: t.Name, SHA: t.SHA}
	}
	return out, nil
}

func (r *readerAdapter) CompareCommits(
	ctx context.Context, repo, base, head string, pages int,
) (vcsapi.CommitRange, error) {
	cr, err := r.cl.CompareCommits(ctx, repo, base, head, pages)
	if err != nil {
		return vcsapi.CommitRange{}, translateGHClientError(err)
	}
	commits := make([]vcsapi.RangeCommit, len(cr.Commits))
	for i, c := range cr.Commits {
		commits[i] = vcsapi.RangeCommit{SHA: c.SHA, Message: c.Message, Author: c.Author}
	}
	return vcsapi.CommitRange{Status: cr.Status, Total: cr.Total, Commits: commits}, nil
}

func (r *readerAdapter) OrgMember(ctx context.Context, org, login string) (bool, error) {
	ok, err := r.cl.OrgMember(ctx, org, login)
	return ok, translateGHClientError(err)
}

func (r *readerAdapter) ListTeamMembers(ctx context.Context, org, slug string) ([]string, error) {
	members, err := r.cl.ListTeamMembers(ctx, org, slug)
	return members, translateGHClientError(err)
}

func (r *readerAdapter) CheckRuns(ctx context.Context, repo, sha string) ([]vcsapi.CheckRun, error) {
	runs, err := r.cl.CheckRuns(ctx, repo, sha)
	if err != nil {
		return nil, translateGHClientError(err)
	}
	return convertCheckRuns(runs), nil
}

func (r *readerAdapter) SuiteCheckRuns(ctx context.Context, repo string, suite int64) ([]vcsapi.CheckRun, error) {
	runs, err := r.cl.SuiteCheckRuns(ctx, repo, suite)
	if err != nil {
		return nil, translateGHClientError(err)
	}
	return convertCheckRuns(runs), nil
}

func convertCheckRuns(in []ghclient.CheckRun) []vcsapi.CheckRun {
	out := make([]vcsapi.CheckRun, len(in))
	for i, cr := range in {
		var prs []int
		for _, p := range cr.PullRequests {
			prs = append(prs, p.Number)
		}
		out[i] = vcsapi.CheckRun{
			ID: cr.ID, Name: cr.Name, HeadSHA: cr.HeadSHA, Status: cr.Status, Conclusion: cr.Conclusion,
			StartedAt: cr.StartedAt, CompletedAt: cr.CompletedAt, DetailsURL: cr.DetailsURL,
			AppSlug: cr.App.Slug, SuiteID: cr.CheckSuite.ID, PRNumbers: prs,
		}
	}
	return out
}

func (r *readerAdapter) Job(ctx context.Context, repo string, id int64) (vcsapi.PipelineJob, error) {
	j, err := r.cl.Job(ctx, repo, id)
	if err != nil {
		return vcsapi.PipelineJob{}, translateGHClientError(err)
	}
	return vcsapi.PipelineJob{
		ID: strconv.FormatInt(j.ID, 10), NumericID: j.ID,
		RunID: strconv.FormatInt(j.RunID, 10), RunNumeric: j.RunID, RunAttempt: j.RunAttempt,
		HeadSHA: j.HeadSHA, Name: j.Name, Status: j.Status, Conclusion: j.Conclusion,
	}, nil
}

func (r *readerAdapter) RunArtifacts(
	ctx context.Context, repo string, run int64, name string,
) ([]vcsapi.Artifact, error) {
	arts, err := r.cl.RunArtifacts(ctx, repo, run, name)
	if err != nil {
		return nil, translateGHClientError(err)
	}
	out := make([]vcsapi.Artifact, len(arts))
	for i, a := range arts {
		out[i] = vcsapi.Artifact{
			ID: strconv.FormatInt(a.ID, 10), NumericID: a.ID, Name: a.Name, SizeInBytes: a.SizeInBytes,
			Expired: a.Expired, CreatedAt: a.CreatedAt, ExpiresAt: a.ExpiresAt,
			RunID: strconv.FormatInt(a.WorkflowRun.ID, 10), RunNumeric: a.WorkflowRun.ID, HeadSHA: a.WorkflowRun.HeadSHA,
		}
	}
	return out, nil
}

func (r *readerAdapter) ArtifactZip(ctx context.Context, repo string, id int64) (io.ReadCloser, error) {
	rc, err := r.cl.ArtifactZip(ctx, repo, id)
	return rc, translateGHClientError(err)
}

func validGitHubSegment(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > 100 || strings.Contains(s, "..") {
		return false
	}
	for i := range len(s) {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.'
		if !ok {
			return false
		}
	}
	return true
}

func validGitHubRepo(repo string) (owner, name string, ok bool) {
	owner, name, found := strings.Cut(repo, "/")
	if !found || strings.Contains(name, "/") {
		return "", "", false
	}
	if !validGitHubSegment(owner) || !validGitHubSegment(name) {
		return "", "", false
	}
	return owner, name, true
}

type appTokenScope struct {
	key   string
	perms map[string]string
}

const permWrite = "write"

var (
	scopeContentsWrite    = appTokenScope{key: "contents:write", perms: map[string]string{"contents": permWrite}}
	scopeActionsWrite     = appTokenScope{key: "actions:write", perms: map[string]string{"actions": permWrite}}
	scopeActionsRead      = appTokenScope{key: "actions:read", perms: map[string]string{"actions": "read"}}
	scopeDeploymentsWrite = appTokenScope{key: "deployments:write", perms: map[string]string{"deployments": permWrite}}
	scopeStatusesWrite    = appTokenScope{key: "statuses:write", perms: map[string]string{"statuses": permWrite}}
)

type appTokenKey struct {
	repo  string
	scope string
}

// appOps owns GitHub App mutations (RepoWriter, CI, Deployments) so the private key stays inside modules/github.
type appOps struct {
	vcsapi.UnimplementedRepoWriter
	vcsapi.UnimplementedDeployments
	app      *ghapp.App
	reposApp *ghapp.App
	apiBase  string

	mu       sync.Mutex
	installs map[string]int64
	tokens   map[appTokenKey]cachedAppToken
}

type cachedAppToken struct {
	value   string
	expires time.Time
}

func newAppOps(app, reposApp *ghapp.App, apiBase string) *appOps {
	if app == nil && reposApp == nil {
		return nil
	}
	if apiBase == "" {
		apiBase = ghclient.DefaultBaseURL
	}
	return &appOps{
		app:      app,
		reposApp: reposApp,
		apiBase:  strings.TrimRight(apiBase, "/"),
		installs: map[string]int64{},
		tokens:   map[appTokenKey]cachedAppToken{},
	}
}

func (a *appOps) token(ctx context.Context, repo string, scope appTokenScope) (string, error) {
	_, name, valid := validGitHubRepo(repo)
	if !valid {
		return "", fmt.Errorf("%w: github repo %q must be owner/name", moduleapi.ErrInvalidPRRepo, repo)
	}
	if a.app == nil {
		return "", vcsapi.ErrAppOff
	}
	repoKey := strings.ToLower(repo)
	tokKey := appTokenKey{repo: repoKey, scope: scope.key}
	a.mu.Lock()
	id, ok := a.installs[repoKey]
	tok, hasTok := a.tokens[tokKey]
	a.mu.Unlock()
	if hasTok && a.app.Now().Add(appTokenRenewBefore).Before(tok.expires) {
		return tok.value, nil
	}
	if !ok {
		inst, err := a.app.InstallationForRepo(ctx, repo)
		if err != nil {
			return "", translateGHAppError(fmt.Errorf("github: app not installed on %s: %w", repo, err))
		}
		id = inst.ID
	}
	minted, err := a.app.MintForRepos(ctx, id, []string{name}, scope.perms)
	if err != nil {
		return "", translateGHAppError(fmt.Errorf("github: mint app token for %s: %w", repo, err))
	}
	a.mu.Lock()
	a.installs[repoKey] = id
	a.tokens[tokKey] = cachedAppToken{value: minted.Token, expires: minted.ExpiresAt}
	a.mu.Unlock()
	return minted.Token, nil
}

func (a *appOps) call(ctx context.Context, repo string, scope appTokenScope, method, path string, body, out any) error {
	tok, err := a.token(ctx, repo, scope)
	if err != nil {
		return err
	}
	return translateGHAppError(a.app.Do(ctx, "token "+tok, method, "/repos/"+repo+path, body, out))
}

func (a *appOps) repoProvisionApp() *ghapp.App {
	if a.reposApp != nil {
		return a.reposApp
	}
	return a.app
}

// Commit writes file additions/updates/deletions onto parent as one commit authored by the App.
func (a *appOps) Commit(ctx context.Context, repo, parent, message string, files []vcsapi.FileChange) (string, error) {
	var commit struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	commitPath := "/git/commits/" + url.PathEscape(parent)
	if err := a.call(ctx, repo, scopeContentsWrite, http.MethodGet, commitPath, nil, &commit); err != nil {
		return "", err
	}
	type entry struct {
		Path    string  `json:"path"`
		Mode    string  `json:"mode"`
		Type    string  `json:"type"`
		Content *string `json:"content,omitempty"`
		SHA     *string `json:"sha,omitempty"`
	}
	type deleteEntry struct {
		Path string  `json:"path"`
		Mode string  `json:"mode"`
		Type string  `json:"type"`
		SHA  *string `json:"sha"`
	}
	entries := make([]any, 0, len(files))
	for _, f := range files {
		if f.Delete {
			entries = append(entries, deleteEntry{Path: f.Path, Mode: "100644", Type: "blob", SHA: nil})
			continue
		}
		content := string(f.Content)
		entries = append(entries, entry{Path: f.Path, Mode: "100644", Type: "blob", Content: &content})
	}
	var tree, created struct {
		SHA string `json:"sha"`
	}
	if err := a.call(ctx, repo, scopeContentsWrite, http.MethodPost, "/git/trees",
		map[string]any{"base_tree": commit.Tree.SHA, "tree": entries}, &tree); err != nil {
		return "", err
	}
	if err := a.call(ctx, repo, scopeContentsWrite, http.MethodPost, "/git/commits",
		map[string]any{"message": message, "tree": tree.SHA, "parents": []string{parent}}, &created); err != nil {
		return "", err
	}
	return created.SHA, nil
}

// UpdateRef moves branch to sha without force; non-fast-forward returns vcsapi.ErrConflict.
func (a *appOps) UpdateRef(ctx context.Context, repo, branch, sha string) error {
	body := map[string]any{"sha": sha, "force": false}
	return a.call(ctx, repo, scopeContentsWrite, http.MethodPatch, "/git/refs/heads/"+branch, body, nil)
}

// CreateOrgRepo creates a repository in org via the repos App (or primary App).
func (a *appOps) CreateOrgRepo(
	ctx context.Context, org, name, description string, private bool,
) (vcsapi.CreatedRepo, error) {
	if !validGitHubSegment(org) || !validGitHubSegment(name) {
		return vcsapi.CreatedRepo{}, fmt.Errorf("%w: github repo %q/%q is invalid", moduleapi.ErrInvalidPRRepo, org, name)
	}
	app := a.repoProvisionApp()
	if app == nil {
		return vcsapi.CreatedRepo{}, vcsapi.ErrAppOff
	}
	inst, err := app.InstallationForAccount(ctx, org)
	if err != nil {
		return vcsapi.CreatedRepo{}, translateGHAppError(err)
	}
	tok, err := app.Mint(ctx, inst.ID, nil, map[string]string{"administration": permWrite, "metadata": "read"})
	if err != nil {
		return vcsapi.CreatedRepo{}, translateGHAppError(err)
	}
	defer func() { _ = app.Revoke(context.WithoutCancel(ctx), tok.Token) }()
	var out struct {
		FullName string `json:"full_name"`
		HTMLURL  string `json:"html_url"`
		CloneURL string `json:"clone_url"`
		Private  bool   `json:"private"`
	}
	body := map[string]any{"name": name, "description": description, "private": private, "has_wiki": false}
	reposPath := "/orgs/" + url.PathEscape(org) + "/repos"
	if err := app.Do(ctx, "token "+tok.Token, http.MethodPost, reposPath, body, &out); err != nil {
		return vcsapi.CreatedRepo{}, translateGHAppError(err)
	}
	return vcsapi.CreatedRepo{
		FullName: out.FullName, HTMLURL: out.HTMLURL, CloneURL: out.CloneURL, Private: out.Private,
	}, nil
}

// AddCollaborator grants login permission on repo via the repos App (or primary App).
func (a *appOps) AddCollaborator(ctx context.Context, repo, login, permission string) (bool, error) {
	org, name, ok := validGitHubRepo(repo)
	if !ok {
		return false, fmt.Errorf("%w: github repo %q must be owner/name", moduleapi.ErrInvalidPRRepo, repo)
	}
	app := a.repoProvisionApp()
	if app == nil {
		return false, vcsapi.ErrAppOff
	}
	inst, err := app.InstallationForAccount(ctx, org)
	if err != nil {
		return false, translateGHAppError(err)
	}
	perms := map[string]string{"administration": permWrite, "metadata": "read"}
	tok, err := app.MintForRepos(ctx, inst.ID, []string{name}, perms)
	if err != nil {
		return false, translateGHAppError(err)
	}
	defer func() { _ = app.Revoke(context.WithoutCancel(ctx), tok.Token) }()
	var invite struct {
		ID int64 `json:"id"`
	}
	path := "/repos/" + repo + "/collaborators/" + url.PathEscape(login)
	body := map[string]string{"permission": permission}
	if err := app.Do(ctx, "token "+tok.Token, http.MethodPut, path, body, &invite); err != nil {
		return false, translateGHAppError(err)
	}
	return invite.ID != 0, nil
}

func (a *appOps) DispatchPipeline(ctx context.Context, repo, pipelinePath, ref string, inputs map[string]string) error {
	path := "/actions/workflows/" + url.PathEscape(pipelinePath) + "/dispatches"
	return a.call(ctx, repo, scopeActionsWrite, http.MethodPost, path, map[string]any{"ref": ref, "inputs": inputs}, nil)
}

func (a *appOps) PipelineRuns(
	ctx context.Context, repo, pipelinePath string, since time.Time,
) ([]vcsapi.PipelineRun, error) {
	q := url.Values{
		"event":    {"workflow_dispatch"},
		"per_page": {"30"},
		"created":  {">=" + since.UTC().Format(time.RFC3339)},
	}
	path := "/actions/workflows/" + url.PathEscape(pipelinePath) + "/runs?" + q.Encode()
	var out struct {
		Runs []struct {
			ID           int64     `json:"id"`
			HTMLURL      string    `json:"html_url"`
			DisplayTitle string    `json:"display_title"`
			Status       string    `json:"status"`
			Conclusion   string    `json:"conclusion"`
			HeadSHA      string    `json:"head_sha"`
			CreatedAt    time.Time `json:"created_at"`
		} `json:"workflow_runs"`
	}
	if err := a.call(ctx, repo, scopeActionsRead, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	runs := make([]vcsapi.PipelineRun, len(out.Runs))
	for i, r := range out.Runs {
		runs[i] = vcsapi.PipelineRun{
			ID: strconv.FormatInt(r.ID, 10), NumericID: r.ID, DisplayTitle: r.DisplayTitle,
			Status: r.Status, Conclusion: r.Conclusion, URL: r.HTMLURL, HeadSHA: r.HeadSHA, CreatedAt: r.CreatedAt,
		}
	}
	return runs, nil
}

func (a *appOps) RunArtifacts(ctx context.Context, repo string, runID int64, name string) ([]vcsapi.Artifact, error) {
	path := fmt.Sprintf("/actions/runs/%d/artifacts?per_page=100&name=%s", runID, url.QueryEscape(name))
	var out struct {
		Artifacts []struct {
			ID          int64     `json:"id"`
			Name        string    `json:"name"`
			SizeInBytes int64     `json:"size_in_bytes"`
			Expired     bool      `json:"expired"`
			CreatedAt   time.Time `json:"created_at"`
			ExpiresAt   time.Time `json:"expires_at"`
		} `json:"artifacts"`
	}
	if err := a.call(ctx, repo, scopeActionsRead, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	arts := make([]vcsapi.Artifact, len(out.Artifacts))
	for i, art := range out.Artifacts {
		arts[i] = vcsapi.Artifact{
			ID: strconv.FormatInt(art.ID, 10), NumericID: art.ID, Name: art.Name,
			SizeInBytes: art.SizeInBytes, Expired: art.Expired, CreatedAt: art.CreatedAt, ExpiresAt: art.ExpiresAt,
			RunID: strconv.FormatInt(runID, 10), RunNumeric: runID,
		}
	}
	return arts, nil
}

func (a *appOps) ArtifactZip(ctx context.Context, repo string, artifactID int64) (io.ReadCloser, error) {
	return a.download(ctx, repo, scopeActionsRead, "/actions/artifacts/"+strconv.FormatInt(artifactID, 10)+"/zip", nil)
}

func (a *appOps) RunJobs(ctx context.Context, repo string, runID int64) ([]vcsapi.PipelineJob, error) {
	var out struct {
		Jobs []struct {
			ID         int64  `json:"id"`
			HeadSHA    string `json:"head_sha"`
			Name       string `json:"name"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			HTMLURL    string `json:"html_url"`
			Steps      []struct {
				Name       string `json:"name"`
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
			} `json:"steps"`
		} `json:"jobs"`
	}
	jobsPath := fmt.Sprintf("/actions/runs/%d/jobs?per_page=100", runID)
	if err := a.call(ctx, repo, scopeActionsRead, http.MethodGet, jobsPath, nil, &out); err != nil {
		return nil, err
	}
	jobs := make([]vcsapi.PipelineJob, len(out.Jobs))
	for i, j := range out.Jobs {
		jobs[i] = vcsapi.PipelineJob{
			ID: strconv.FormatInt(j.ID, 10), NumericID: j.ID,
			RunID: strconv.FormatInt(runID, 10), RunNumeric: runID,
			HeadSHA: j.HeadSHA, Name: j.Name, Status: j.Status, Conclusion: j.Conclusion, URL: j.HTMLURL,
		}
		for _, st := range j.Steps {
			ended := st.Conclusion != "" && st.Conclusion != "success" && st.Conclusion != "skipped"
			if st.Status == "in_progress" || ended {
				jobs[i].CurrentStep = st.Name
				break
			}
		}
	}
	return jobs, nil
}

func (a *appOps) JobLogTail(ctx context.Context, repo string, jobID int64, maxBytes int64) (string, error) {
	rc, err := a.download(ctx, repo, scopeActionsRead, "/actions/jobs/"+strconv.FormatInt(jobID, 10)+"/logs",
		http.Header{"Range": {fmt.Sprintf("bytes=-%d", maxBytes)}})
	if err != nil {
		return "", err
	}
	defer func() { _ = rc.Close() }()
	return readLogTail(rc, maxBytes)
}

func (a *appOps) download(
	ctx context.Context, repo string, scope appTokenScope, path string, header http.Header,
) (io.ReadCloser, error) {
	tok, err := a.token(ctx, repo, scope)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.apiBase+"/repos/"+repo+path, nil)
	if err != nil {
		return nil, err
	}
	maps.Copy(req.Header, header)
	req.Header.Set("Authorization", "token "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	hc := &http.Client{
		Timeout: 2 * time.Minute,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			r.Header.Del("Authorization")
			return nil
		},
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		_ = resp.Body.Close()
		return nil, translateGHAppError(&ghapp.APIError{Status: resp.StatusCode, Path: "GET " + path})
	}
	return resp.Body, nil
}

func readLogTail(r io.Reader, maxBytes int64) (string, error) {
	if maxBytes <= 0 {
		return "", nil
	}
	buf := make([]byte, 0, 2*maxBytes)
	chunk := make([]byte, 32<<10)
	var read int64
	for read < maxJobLogRead {
		n, err := r.Read(chunk)
		read += int64(n)
		if buf = append(buf, chunk[:n]...); int64(len(buf)) > 2*maxBytes {
			buf = append(buf[:0], buf[int64(len(buf))-maxBytes:]...)
		}
		if errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return "", err
		}
	}
	if int64(len(buf)) > maxBytes {
		buf = buf[int64(len(buf))-maxBytes:]
	}
	return string(buf), nil
}

func (a *appOps) CreateDeployment(ctx context.Context, repo string, d vcsapi.Deployment) (int64, error) {
	var out struct {
		ID int64 `json:"id"`
	}
	reqCtxs := d.RequiredContexts
	if reqCtxs == nil {
		reqCtxs = []string{}
	}
	err := a.call(ctx, repo, scopeDeploymentsWrite, http.MethodPost, "/deployments", map[string]any{
		"ref":                    d.Ref,
		"environment":            d.Environment,
		"description":            githubDescription(d.Description),
		"auto_merge":             d.AutoMerge,
		"required_contexts":      reqCtxs,
		"production_environment": d.ProductionEnvironment,
		"transient_environment":  d.TransientEnvironment,
		"payload":                d.Payload,
	}, &out)
	if err == nil && out.ID == 0 {
		err = fmt.Errorf("github created no deployment for %s@%s", repo, d.Ref)
	}
	return out.ID, err
}

func (a *appOps) SetDeploymentStatus(
	ctx context.Context, repo string, deploymentID int64, status vcsapi.DeploymentStatus,
) error {
	body := map[string]any{
		"state": status.State, "description": githubDescription(status.Description), "auto_inactive": status.AutoInactive,
	}
	if status.EnvironmentURL != "" {
		body["environment_url"] = status.EnvironmentURL
	}
	if status.LogURL != "" {
		body["log_url"] = status.LogURL
	}
	statusPath := fmt.Sprintf("/deployments/%d/statuses", deploymentID)
	return a.call(ctx, repo, scopeDeploymentsWrite, http.MethodPost, statusPath, body, nil)
}

// githubDescription fits GitHub's deployment description: at most 140 characters, none outside the BMP.
// GitHub answers 422 to a 4-byte rune (an emoji in a CI job name), and the caller retries that forever.
func githubDescription(s string) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if len(out) == 140 {
			break
		}
		if r > 0xFFFF {
			continue
		}
		out = append(out, r)
	}
	return string(out)
}

// ciAdapter implements vcsapi.CI using appOps when available and falling back to gateway client for status/artifacts.
type ciAdapter struct {
	vcsapi.UnimplementedCI
	ops *appOps
	gw  *ghclient.Client
}

var _ vcsapi.CI = (*ciAdapter)(nil)

func (c *ciAdapter) DispatchPipeline(
	ctx context.Context, repo, pipelinePath, ref string, inputs map[string]string,
) error {
	if c.ops == nil || c.ops.app == nil {
		return vcsapi.ErrAppOff
	}
	return c.ops.DispatchPipeline(ctx, repo, pipelinePath, ref, inputs)
}

func (c *ciAdapter) PipelineRuns(
	ctx context.Context, repo, pipelinePath string, since time.Time,
) ([]vcsapi.PipelineRun, error) {
	if c.ops == nil || c.ops.app == nil {
		return nil, vcsapi.ErrAppOff
	}
	return c.ops.PipelineRuns(ctx, repo, pipelinePath, since)
}

func (c *ciAdapter) RunArtifacts(
	ctx context.Context, repo string, runID int64, name string,
) ([]vcsapi.Artifact, error) {
	if c.ops != nil && c.ops.app != nil {
		return c.ops.RunArtifacts(ctx, repo, runID, name)
	}
	if c.gw != nil {
		return (&readerAdapter{cl: c.gw}).RunArtifacts(ctx, repo, runID, name)
	}
	return nil, vcsapi.ErrAppOff
}

func (c *ciAdapter) ArtifactZip(ctx context.Context, repo string, artifactID int64) (io.ReadCloser, error) {
	if c.ops != nil && c.ops.app != nil {
		return c.ops.ArtifactZip(ctx, repo, artifactID)
	}
	if c.gw != nil {
		return (&readerAdapter{cl: c.gw}).ArtifactZip(ctx, repo, artifactID)
	}
	return nil, vcsapi.ErrAppOff
}

func (c *ciAdapter) RunJobs(ctx context.Context, repo string, runID int64) ([]vcsapi.PipelineJob, error) {
	if c.ops == nil || c.ops.app == nil {
		return nil, vcsapi.ErrAppOff
	}
	return c.ops.RunJobs(ctx, repo, runID)
}

func (c *ciAdapter) JobLogTail(ctx context.Context, repo string, jobID int64, maxBytes int64) (string, error) {
	if c.ops == nil || c.ops.app == nil {
		return "", vcsapi.ErrAppOff
	}
	return c.ops.JobLogTail(ctx, repo, jobID, maxBytes)
}

func (c *ciAdapter) SetCommitStatus(ctx context.Context, repo, sha, state, statusContext, description string) error {
	if c.gw != nil {
		return translateGHClientError(c.gw.SetCommitStatus(ctx, repo, sha, state, statusContext, description))
	}
	if c.ops != nil && c.ops.app != nil {
		return c.ops.call(ctx, repo, scopeStatusesWrite, http.MethodPost, "/statuses/"+url.PathEscape(sha),
			map[string]string{"state": state, "context": statusContext, "description": description}, nil)
	}
	return vcsapi.ErrAppOff
}
