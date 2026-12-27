package ghclient

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// MergeState is what the token's owner may do to merge a pull request, as GitHub reports it to them.
type MergeState struct {
	HeadSHA string
	State   string // OPEN | CLOSED | MERGED
	Draft   bool
	// Status is GitHub's mergeStateStatus: CLEAN, HAS_HOOKS and UNSTABLE merge; BLOCKED, BEHIND,
	// DIRTY, DRAFT and UNKNOWN don't, unless CanBypass.
	Status         string
	ReviewDecision string // APPROVED | CHANGES_REQUESTED | REVIEW_REQUIRED | "" when no review is required
	Permission     string // the owner's on the repo: ADMIN | MAINTAIN | WRITE | TRIAGE | READ
	CanBypass      bool   // viewerCanMergeAsAdmin: may merge past branch protection right now
	CanAutoMerge   bool
	CanCancelAuto  bool
	AutoMerge      *AutoMerge     // nil when auto-merge is off
	DefaultMethod  string         // MERGE | SQUASH | REBASE, what GitHub preselects for the owner
	Author         string         // the PR author's login; GitHub refuses an approval from them
	Approved       bool           // the owner's latest review approves
	LatestReviews  []LatestReview // each writer's latest APPROVED or CHANGES_REQUESTED review
}

// LatestReview is one reviewer's latest opinionated review and the head commit it was left on.
type LatestReview struct {
	Author string
	State  string // APPROVED | CHANGES_REQUESTED
	Commit string
}

// AutoMerge is an enabled auto-merge: the PR merges by Method once its requirements pass.
type AutoMerge struct {
	EnabledBy string
	Method    string
}

// RefusedError is GitHub declining a merge mutation with a reason a person can act on
// ("At least 1 approving review is required…"), not a transport or permission failure.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return "ghclient: GitHub refused: " + e.Reason }

const mergeStateQuery = `query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) {
    viewerPermission
    viewerDefaultMergeMethod
    pullRequest(number: $number) {
      id
      headRefOid
      state
      isDraft
      mergeStateStatus
      reviewDecision
      viewerCanMergeAsAdmin
      viewerCanEnableAutoMerge
      viewerCanDisableAutoMerge
      autoMergeRequest { mergeMethod enabledBy { login } }
      author { login }
      viewerLatestReview { state }
      latestOpinionatedReviews(first: 100, writersOnly: true) {
        nodes { state author { login } commit { oid } }
      }
    }
  }
}`

const (
	mergeMutationQuery = `mutation($id: ID!, $method: PullRequestMergeMethod!, $head: GitObjectID!) {
  mergePullRequest(input: {pullRequestId: $id, mergeMethod: $method, expectedHeadOid: $head}) {
    clientMutationId
  }
}`
	enableAutoMergeQuery = `mutation($id: ID!, $method: PullRequestMergeMethod!, $head: GitObjectID!) {
  enablePullRequestAutoMerge(input: {pullRequestId: $id, mergeMethod: $method, expectedHeadOid: $head}) {
    clientMutationId
  }
}`
	disableAutoMergeQuery = `mutation($id: ID!) {
  disablePullRequestAutoMerge(input: {pullRequestId: $id}) { clientMutationId }
}`
	approveQuery = `mutation($id: ID!, $head: GitObjectID!) {
  addPullRequestReview(input: {pullRequestId: $id, event: APPROVE, commitOID: $head}) { clientMutationId }
}`
)

// MergeState reads a pull request's merge verdict as the token's owner sees it, and remembers the
// PR's node id for the merge mutations.
func (c *Client) MergeState(ctx context.Context, repo string, number int) (MergeState, error) {
	if err := c.checkPRArgs(repo, number); err != nil {
		return MergeState{}, err
	}
	owner, name, _ := strings.Cut(repo, "/")
	var data struct {
		Repository *struct {
			ViewerPermission         string `json:"viewerPermission"`
			ViewerDefaultMergeMethod string `json:"viewerDefaultMergeMethod"`
			PullRequest              *struct {
				ID                        string `json:"id"`
				HeadRefOid                string `json:"headRefOid"`
				State                     string `json:"state"`
				IsDraft                   bool   `json:"isDraft"`
				MergeStateStatus          string `json:"mergeStateStatus"`
				ReviewDecision            string `json:"reviewDecision"`
				ViewerCanMergeAsAdmin     bool   `json:"viewerCanMergeAsAdmin"`
				ViewerCanEnableAutoMerge  bool   `json:"viewerCanEnableAutoMerge"`
				ViewerCanDisableAutoMerge bool   `json:"viewerCanDisableAutoMerge"`
				AutoMergeRequest          *struct {
					MergeMethod string `json:"mergeMethod"`
					EnabledBy   *struct {
						Login string `json:"login"`
					} `json:"enabledBy"`
				} `json:"autoMergeRequest"`
				Author *struct {
					Login string `json:"login"`
				} `json:"author"`
				ViewerLatestReview *struct {
					State string `json:"state"`
				} `json:"viewerLatestReview"`
				LatestOpinionatedReviews struct {
					Nodes []struct {
						State  string `json:"state"`
						Author *struct {
							Login string `json:"login"`
						} `json:"author"`
						Commit *struct {
							Oid string `json:"oid"`
						} `json:"commit"`
					} `json:"nodes"`
				} `json:"latestOpinionatedReviews"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	vars := map[string]any{"owner": owner, "name": name, "number": number}
	if err := c.graphQL(ctx, repo, mergeStateQuery, vars, &data); err != nil {
		return MergeState{}, fmt.Errorf("ghclient: merge state of %s#%d: %w", repo, number, err)
	}
	if data.Repository == nil || data.Repository.PullRequest == nil {
		return MergeState{}, fmt.Errorf("%w: pull request %s#%d", ErrNotFound, repo, number)
	}
	pr := data.Repository.PullRequest
	c.nodeIDs.put(prKey(repo, number), pr.ID)
	out := MergeState{
		HeadSHA:        pr.HeadRefOid,
		State:          pr.State,
		Draft:          pr.IsDraft,
		Status:         pr.MergeStateStatus,
		ReviewDecision: pr.ReviewDecision,
		Permission:     data.Repository.ViewerPermission,
		CanBypass:      pr.ViewerCanMergeAsAdmin,
		CanAutoMerge:   pr.ViewerCanEnableAutoMerge,
		CanCancelAuto:  pr.ViewerCanDisableAutoMerge,
		DefaultMethod:  data.Repository.ViewerDefaultMergeMethod,
		Approved:       pr.ViewerLatestReview != nil && pr.ViewerLatestReview.State == "APPROVED",
	}
	if pr.Author != nil {
		out.Author = pr.Author.Login
	}
	for _, n := range pr.LatestOpinionatedReviews.Nodes {
		rv := LatestReview{State: n.State}
		if n.Author != nil {
			rv.Author = n.Author.Login
		}
		if n.Commit != nil {
			rv.Commit = n.Commit.Oid
		}
		out.LatestReviews = append(out.LatestReviews, rv)
	}
	if a := pr.AutoMergeRequest; a != nil {
		out.AutoMerge = &AutoMerge{Method: a.MergeMethod}
		if a.EnabledBy != nil {
			out.AutoMerge.EnabledBy = a.EnabledBy.Login
		}
	}
	return out, nil
}

// MergePullRequest merges a pull request by method as the token's owner, only while its head is
// still headSHA. Whether branch protection binds is GitHub's call: an owner who may bypass it does.
func (c *Client) MergePullRequest(ctx context.Context, repo string, number int, method, headSHA string) error {
	vars := map[string]any{"method": method, "head": headSHA}
	err := c.mergeMutation(ctx, repo, number, "merge", mergeMutationQuery, vars)
	if isStackedRefusal(err) {
		return c.mergeStacked(ctx, repo, number, method, headSHA)
	}
	return err
}

// EnableAutoMerge has GitHub merge the pull request by method once its requirements pass.
func (c *Client) EnableAutoMerge(ctx context.Context, repo string, number int, method, headSHA string) error {
	vars := map[string]any{"method": method, "head": headSHA}
	return c.mergeMutation(ctx, repo, number, "enable auto-merge", enableAutoMergeQuery, vars)
}

// DisableAutoMerge cancels an enabled auto-merge.
func (c *Client) DisableAutoMerge(ctx context.Context, repo string, number int) error {
	return c.mergeMutation(ctx, repo, number, "disable auto-merge", disableAutoMergeQuery, map[string]any{})
}

// ApprovePullRequest submits an approving review as the token's owner, on headSHA.
func (c *Client) ApprovePullRequest(ctx context.Context, repo string, number int, headSHA string) error {
	return c.mergeMutation(ctx, repo, number, "approve", approveQuery, map[string]any{"head": headSHA})
}

// mergeMutation runs one PR mutation; a GraphQL error without a ghclient sentinel is a RefusedError.
func (c *Client) mergeMutation(ctx context.Context, repo string, number int, op, query string,
	vars map[string]any) error {
	if err := c.checkPRArgs(repo, number); err != nil {
		return err
	}
	id, err := c.memoNodeID(ctx, repo, number)
	if err != nil {
		return err
	}
	vars["id"] = id
	err = c.graphQL(ctx, repo, query, vars, nil)
	if ge, ok := errors.AsType[*graphQLErrors](err); ok && errors.Unwrap(ge) == nil {
		return &RefusedError{Reason: ge.list[0].Message}
	}
	if err != nil {
		return fmt.Errorf("ghclient: %s %s#%d: %w", op, repo, number, err)
	}
	return nil
}

// memoNodeID is a PR's GraphQL node id, from the memo or else one REST read.
func (c *Client) memoNodeID(ctx context.Context, repo string, number int) (string, error) {
	if id, ok := c.nodeIDs.get(prKey(repo, number)); ok {
		return id, nil
	}
	id, err := c.pullRequestNodeID(ctx, repo, number)
	if err != nil {
		return "", err
	}
	c.nodeIDs.put(prKey(repo, number), id)
	return id, nil
}
