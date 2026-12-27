package ghclient

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// maxEventPages bounds a review/comment listing. Nothing Poseidon opens carries
// 500 of either, and the cap keeps one runaway thread off the rate limit.
const maxEventPages = 5

// Review is one submitted pull-request review — the poll-side equivalent of a
// `pull_request_review` webhook payload.
type Review struct {
	ID          int64
	State       string // APPROVED | CHANGES_REQUESTED | COMMENTED | DISMISSED
	Body        string
	User        string
	UserType    string
	Association string // GitHub's author_association
	URL         string
	CommitID    string
}

// Comment is one comment on a pull request, either a conversation comment or an
// inline diff comment. Inline and Path are set only for the latter.
type Comment struct {
	ID     int64
	Body   string
	User   string
	URL    string
	Path   string
	Inline bool
	// InReplyToID is the inline comment this one answers, 0 for a thread root.
	// A reply routes into the owning vessel without needing an @mention.
	InReplyToID int64
	ReviewID    int64  // the review an inline comment was posted in; 0 on a conversation comment
	Line        int    // the diff line an inline comment sits on; 0 when outdated or unknown
	UserType    string // GitHub's account type: User, Bot or Organization
	Association string // GitHub's author_association
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// ListPullRequestReviews returns every submitted review on a PR, oldest first.
// Pending (unsubmitted) reviews are excluded — GitHub omits them for other users.
func (c *Client) ListPullRequestReviews(ctx context.Context, repo string, number int) ([]Review, error) {
	if err := c.checkPRArgs(repo, number); err != nil {
		return nil, err
	}
	var out []Review
	for page := 1; page <= maxEventPages; page++ {
		var batch []struct {
			ID       int64  `json:"id"`
			State    string `json:"state"`
			Body     string `json:"body"`
			HTMLURL  string `json:"html_url"`
			CommitID string `json:"commit_id"`
			Assoc    string `json:"author_association"`
			User     struct {
				Login string `json:"login"`
				Type  string `json:"type"`
			} `json:"user"`
		}
		u := fmt.Sprintf("%s/repos/%s/pulls/%d/reviews?per_page=100&page=%d", c.baseURL, repo, number, page)
		if err := c.condGetJSON(ctx, u, &batch); err != nil {
			return nil, err
		}
		for _, r := range batch {
			out = append(out, Review{
				ID: r.ID, State: r.State, Body: r.Body, User: r.User.Login, UserType: r.User.Type,
				Association: r.Assoc, URL: r.HTMLURL, CommitID: r.CommitID,
			})
		}
		if len(batch) < 100 {
			break
		}
	}
	return out, nil
}

// ListIssueComments returns a PR's conversation comments, oldest first.
func (c *Client) ListIssueComments(ctx context.Context, repo string, number int) ([]Comment, error) {
	return c.listComments(ctx, repo, number, "issues", false)
}

// ListReviewComments returns a PR's inline diff comments, oldest first.
func (c *Client) ListReviewComments(ctx context.Context, repo string, number int) ([]Comment, error) {
	return c.listComments(ctx, repo, number, "pulls", true)
}

// listComments walks one of the two comment endpoints, which differ only in the
// path segment and whether the result carries a diff path.
func (c *Client) listComments(ctx context.Context, repo string, number int,
	segment string, inline bool,
) ([]Comment, error) {
	if err := c.checkPRArgs(repo, number); err != nil {
		return nil, err
	}
	var out []Comment
	for page := 1; page <= maxEventPages; page++ {
		var batch []struct {
			ID      int64  `json:"id"`
			Body    string `json:"body"`
			HTMLURL string `json:"html_url"`
			Path    string `json:"path"`
			ReplyTo int64  `json:"in_reply_to_id"`
			Review  int64  `json:"pull_request_review_id"`
			Line    int    `json:"line"`
			Assoc   string `json:"author_association"`
			User    struct {
				Login string `json:"login"`
				Type  string `json:"type"`
			} `json:"user"`
			CreatedAt time.Time `json:"created_at"`
			UpdatedAt time.Time `json:"updated_at"`
		}
		u := fmt.Sprintf("%s/repos/%s/%s/%d/comments?per_page=100&page=%d", c.baseURL, repo, segment, number, page)
		if err := c.condGetJSON(ctx, u, &batch); err != nil {
			return nil, err
		}
		for _, cm := range batch {
			out = append(out, Comment{
				ID: cm.ID, Body: cm.Body, User: cm.User.Login,
				URL: cm.HTMLURL, Path: cm.Path, Inline: inline, InReplyToID: cm.ReplyTo, ReviewID: cm.Review, Line: cm.Line,
				UserType: cm.User.Type, Association: cm.Assoc, CreatedAt: cm.CreatedAt, UpdatedAt: cm.UpdatedAt,
			})
		}
		if len(batch) < 100 {
			break
		}
	}
	return out, nil
}

func (c *Client) checkPRArgs(repo string, number int) error {
	if strings.TrimSpace(repo) == "" || number <= 0 {
		return fmt.Errorf("ghclient: repo and a positive number are required")
	}
	return nil
}
