package ghclient

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
)

var gitRepositoryName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func gitRemote(repo, branch string) (string, error) {
	return gitRemoteForHost(defaultHost, repo, branch)
}

func gitRemoteForHost(host, repo, branch string) (string, error) {
	if !gitRepositoryName.MatchString(repo) || plumbing.NewBranchReferenceName(branch).Validate() != nil || branch == "" {
		return "", fmt.Errorf("invalid GitHub repository or branch")
	}
	return "https://" + host + "/" + repo + ".git", nil
}

func (c *Client) gitRemote(repo, branch string) (string, error) {
	return gitRemoteForHost(c.gitHost(), repo, branch)
}

func (c *Client) gitAuth(ctx context.Context, repo string) (*githttp.BasicAuth, error) {
	if !c.authed() {
		return nil, fmt.Errorf("GitHub is not connected")
	}
	owner, _, _ := strings.Cut(repo, "/")
	tok, err := c.tokenFor(ctx, owner)
	if err != nil {
		return nil, err
	}
	return &githttp.BasicAuth{Username: "x-access-token", Password: tok}, nil
}

// FetchRepository keeps credentials inside the client and fetches only branch's history, into the
// local ref into.
func (c *Client) FetchRepository(ctx context.Context, r *git.Repository, repo, branch, into string) error {
	if err := checkLocalRef(into); err != nil {
		return err
	}
	remote, err := c.gitRemote(repo, branch)
	if err != nil {
		return err
	}
	auth, err := c.gitAuth(ctx, repo)
	if err != nil {
		return err
	}
	err = r.FetchContext(ctx, &git.FetchOptions{
		RemoteURL: remote,
		RefSpecs:  []config.RefSpec{config.RefSpec("+refs/heads/" + branch + ":" + into)},
		Auth:      auth,
		Tags:      git.NoTags,
	})
	if errors.Is(err, git.NoErrAlreadyUpToDate) {
		return nil
	}
	return err
}

// checkLocalRef refuses anything but a full ref name, so a caller can't turn a refspec into a
// force (leading +), a delete (empty) or a pattern (*).
func checkLocalRef(ref string) error {
	if !strings.HasPrefix(ref, "refs/") || strings.ContainsAny(ref, ":*") || plumbing.ReferenceName(ref).Validate() != nil {
		return fmt.Errorf("ghclient: %q is not a full local ref", ref)
	}
	return nil
}

// PushRepository pushes the local ref from to branch, refusing non-fast-forward updates.
func (c *Client) PushRepository(ctx context.Context, r *git.Repository, repo, from, branch string) error {
	if err := checkLocalRef(from); err != nil {
		return err
	}
	remote, err := c.gitRemote(repo, branch)
	if err != nil {
		return err
	}
	auth, err := c.gitAuth(ctx, repo)
	if err != nil {
		return err
	}
	err = r.PushContext(ctx, &git.PushOptions{
		RemoteURL: remote,
		RefSpecs:  []config.RefSpec{config.RefSpec(from + ":refs/heads/" + branch)},
		Auth:      auth,
	})
	if errors.Is(err, git.NoErrAlreadyUpToDate) {
		return nil
	}
	return err
}

func (c *Client) FindOpenPullRequest(ctx context.Context, repo, branch string) (CreatedPullRequest, error) {
	owner, _, _ := strings.Cut(repo, "/")
	query := url.Values{"state": {"open"}, "head": {owner + ":" + branch}, "per_page": {"1"}}
	var prs []CreatedPullRequest
	err := c.getJSON(ctx, fmt.Sprintf("%s/repos/%s/pulls?%s", c.baseURL, repo, query.Encode()), &prs)
	if err != nil || len(prs) == 0 {
		return CreatedPullRequest{}, err
	}
	return prs[0], nil
}
