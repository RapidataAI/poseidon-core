package ghclient

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// CommitPullRequest is one PR a commit belongs to, as the commit-pulls
// endpoint lists it.
type CommitPullRequest struct {
	Number  int
	State   string // open | closed (raw GitHub state)
	Author  string // PR author login
	Title   string
	URL     string
	HeadRef string
	HeadSHA string
}

// OpenPullRequest is one open PR as the pulls list shows it.
type OpenPullRequest struct {
	Number  int
	Title   string
	URL     string
	HeadSHA string
	HeadRef string
	BaseRef string
	Draft   bool
}

// OpenPullRequests lists repo's open PRs, newest first, up to 300. repo is "owner/name".
func (c *Client) OpenPullRequests(ctx context.Context, repo string) ([]OpenPullRequest, error) {
	if repo == "" {
		return nil, fmt.Errorf("ghclient: repo is required")
	}
	var out []OpenPullRequest
	for page := 1; page <= 3; page++ {
		var batch []struct {
			Number  int    `json:"number"`
			Title   string `json:"title"`
			HTMLURL string `json:"html_url"`
			Draft   bool   `json:"draft"`
			Head    struct {
				SHA string `json:"sha"`
				Ref string `json:"ref"`
			} `json:"head"`
			Base struct {
				Ref string `json:"ref"`
			} `json:"base"`
		}
		u := fmt.Sprintf("%s/repos/%s/pulls?state=open&per_page=100&page=%d", c.baseURL, repo, page)
		if err := c.condGetJSON(ctx, u, &batch); err != nil {
			return nil, err
		}
		for _, p := range batch {
			out = append(out, OpenPullRequest{
				Number: p.Number, Title: p.Title, URL: p.HTMLURL, HeadSHA: p.Head.SHA, HeadRef: p.Head.Ref,
				BaseRef: p.Base.Ref, Draft: p.Draft,
			})
		}
		if len(batch) < 100 {
			break
		}
	}
	return out, nil
}

// PullRequestsForCommit lists the PRs whose branch contains sha. repo is
// "owner/name".
func (c *Client) PullRequestsForCommit(ctx context.Context, repo, sha string) ([]CommitPullRequest, error) {
	if repo == "" || sha == "" {
		return nil, fmt.Errorf("ghclient: repo and sha are required")
	}
	var prs []struct {
		Number  int    `json:"number"`
		State   string `json:"state"`
		Title   string `json:"title"`
		HTMLURL string `json:"html_url"`
		User    struct {
			Login string `json:"login"`
		} `json:"user"`
		Head struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"head"`
	}
	u := fmt.Sprintf("%s/repos/%s/commits/%s/pulls?per_page=100", c.baseURL, repo, url.PathEscape(sha))
	if err := c.getJSON(ctx, u, &prs); err != nil {
		return nil, err
	}
	out := make([]CommitPullRequest, 0, len(prs))
	for _, p := range prs {
		out = append(out, CommitPullRequest{
			Number: p.Number, State: p.State, Author: p.User.Login, Title: p.Title,
			URL: p.HTMLURL, HeadRef: p.Head.Ref, HeadSHA: p.Head.SHA,
		})
	}
	return out, nil
}

// CommitAuthorLogin returns the GitHub login GitHub attributes a commit's
// author to, "" when the author email maps to no account.
func (c *Client) CommitAuthorLogin(ctx context.Context, repo, sha string) (string, error) {
	if repo == "" || sha == "" {
		return "", fmt.Errorf("ghclient: repo and sha are required")
	}
	var commit struct {
		Author *struct {
			Login string `json:"login"`
		} `json:"author"`
	}
	u := fmt.Sprintf("%s/repos/%s/commits/%s", c.baseURL, repo, url.PathEscape(sha))
	if err := c.getJSON(ctx, u, &commit); err != nil {
		return "", err
	}
	if commit.Author == nil {
		return "", nil
	}
	return commit.Author.Login, nil
}

// Contains reports whether head's history includes base, as the compare of base...head says
// (identical or ahead). repo is "owner/name"; base and head are commit SHAs.
func (c *Client) Contains(ctx context.Context, repo, base, head string) (bool, error) {
	if repo == "" || base == "" || head == "" {
		return false, fmt.Errorf("ghclient: repo, base and head are required")
	}
	var cmp struct {
		Status string `json:"status"` // ahead | behind | identical | diverged
	}
	if err := c.getJSON(ctx, fmt.Sprintf("%s/repos/%s/compare/%s...%s?per_page=1",
		c.baseURL, repo, url.PathEscape(base), url.PathEscape(head)), &cmp); err != nil {
		return false, err
	}
	return cmp.Status == "ahead" || cmp.Status == "identical", nil
}

// Comparison is how head relates to base: AheadBy commits head has that base lacks.
type Comparison struct {
	Status   string // ahead | behind | identical | diverged
	AheadBy  int
	BehindBy int
}

// Compare is GitHub's compare of base...head. repo is "owner/name"; base and head are refs.
func (c *Client) Compare(ctx context.Context, repo, base, head string) (Comparison, error) {
	if repo == "" || base == "" || head == "" {
		return Comparison{}, fmt.Errorf("ghclient: repo, base and head are required")
	}
	var cmp struct {
		Status   string `json:"status"`
		AheadBy  int    `json:"ahead_by"`
		BehindBy int    `json:"behind_by"`
	}
	if err := c.getStreamedJSON(ctx, fmt.Sprintf("%s/repos/%s/compare/%s...%s?per_page=1",
		c.baseURL, repo, url.PathEscape(base), url.PathEscape(head)), &cmp); err != nil {
		return Comparison{}, err
	}
	return Comparison{Status: cmp.Status, AheadBy: cmp.AheadBy, BehindBy: cmp.BehindBy}, nil
}

// CommitSHA resolves a branch, tag or short SHA to its full commit SHA.
func (c *Client) CommitSHA(ctx context.Context, repo, ref string) (string, error) {
	if repo == "" || ref == "" {
		return "", fmt.Errorf("ghclient: repo and ref are required")
	}
	req, err := c.newGetRequest(ctx, fmt.Sprintf("%s/repos/%s/commits/%s", c.baseURL, repo, url.PathEscape(ref)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github.sha")
	raw, err := c.condRaw(req)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

// Tag is a git tag and the commit it names, an annotated tag peeled to its commit.
type Tag struct {
	Name string
	SHA  string
}

// Tags lists a repo's newest n tags (at most 100) by their commit's date, newest first.
func (c *Client) Tags(ctx context.Context, repo string, n int) ([]Tag, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" {
		return nil, fmt.Errorf("ghclient: repo %q is not owner/name", repo)
	}
	n = min(max(n, 1), 100)
	const query = `query($owner: String!, $name: String!, $n: Int!) {
  repository(owner: $owner, name: $name) {
    refs(refPrefix: "refs/tags/", first: $n, orderBy: {field: TAG_COMMIT_DATE, direction: DESC}) {
      nodes { name target { oid ... on Tag { target { oid } } } }
    }
  }
}`
	var out struct {
		Repository *struct {
			Refs struct {
				Nodes []struct {
					Name   string `json:"name"`
					Target struct {
						OID    string `json:"oid"`
						Target *struct {
							OID string `json:"oid"`
						} `json:"target"`
					} `json:"target"`
				} `json:"nodes"`
			} `json:"refs"`
		} `json:"repository"`
	}
	if err := c.graphQL(ctx, owner, query, map[string]any{"owner": owner, "name": name, "n": n}, &out); err != nil {
		return nil, err
	}
	if out.Repository == nil {
		return nil, ErrNotFound
	}
	tags := make([]Tag, 0, len(out.Repository.Refs.Nodes))
	for _, node := range out.Repository.Refs.Nodes {
		sha := node.Target.OID
		if node.Target.Target != nil {
			sha = node.Target.Target.OID
		}
		tags = append(tags, Tag{Name: node.Name, SHA: sha})
	}
	return tags, nil
}

// RangeCommit is one commit of a compare range.
type RangeCommit struct {
	SHA     string
	Message string
	Author  string // the GitHub login GitHub attributes it to, "" when none
}

// CommitRange is the commits head has that base lacks, oldest first; Total counts them all,
// beyond the pages read.
type CommitRange struct {
	Status  string // ahead | behind | identical | diverged
	Total   int
	Commits []RangeCommit
}

// CompareCommits lists base...head's commits, reading at most pages pages of 100.
func (c *Client) CompareCommits(ctx context.Context, repo, base, head string, pages int) (CommitRange, error) {
	if repo == "" || base == "" || head == "" {
		return CommitRange{}, fmt.Errorf("ghclient: repo, base and head are required")
	}
	var out CommitRange
	for page := 1; page <= max(pages, 1); page++ {
		var cmp struct {
			Status       string `json:"status"`
			TotalCommits int    `json:"total_commits"`
			Commits      []struct {
				SHA    string `json:"sha"`
				Commit struct {
					Message string `json:"message"`
				} `json:"commit"`
				Author *struct {
					Login string `json:"login"`
				} `json:"author"`
			} `json:"commits"`
		}
		if err := c.getStreamedJSON(ctx, fmt.Sprintf("%s/repos/%s/compare/%s...%s?per_page=100&page=%d",
			c.baseURL, repo, url.PathEscape(base), url.PathEscape(head), page), &cmp); err != nil {
			return CommitRange{}, err
		}
		out.Status, out.Total = cmp.Status, cmp.TotalCommits
		for _, rc := range cmp.Commits {
			login := ""
			if rc.Author != nil {
				login = rc.Author.Login
			}
			out.Commits = append(out.Commits, RangeCommit{SHA: rc.SHA, Message: rc.Commit.Message, Author: login})
		}
		if len(cmp.Commits) < 100 || len(out.Commits) >= out.Total {
			break
		}
	}
	return out, nil
}
