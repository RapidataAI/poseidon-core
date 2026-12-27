package ghclient

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
)

// FileViewedState is the token owner's Viewed mark on one file of a pull request.
type FileViewedState string

// The marks GitHub reports.
const (
	FileViewed    FileViewedState = "VIEWED"
	FileUnviewed  FileViewedState = "UNVIEWED"
	FileDismissed FileViewedState = "DISMISSED" // viewed, then changed by a later push
)

// ViewedFile is one changed file and its Viewed mark; Path equals ListPullRequestFiles' Path.
type ViewedFile struct {
	Path  string
	State FileViewedState
}

// PullRequestViewed is a PR's files with the token owner's marks, in GitHub's order. HeadSHA is
// the head they were read at; Truncated says files beyond maxFilePages pages were left out.
type PullRequestViewed struct {
	HeadSHA   string
	Files     []ViewedFile
	Truncated bool
}

// ViewedChange marks one path viewed, or unmarks it.
type ViewedChange struct {
	Path   string
	Viewed bool
}

// MaxViewedBatch is the most changes SetFilesViewed sends in one request.
const MaxViewedBatch = 100

// maxNodeIDs bounds the PR id memo; over it the memo is dropped wholesale, costing a REST call each.
const maxNodeIDs = 1024

const viewedFilesQuery = `query($owner: String!, $name: String!, $number: Int!, $after: String) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      id
      headRefOid
      files(first: 100, after: $after) {
        pageInfo { hasNextPage endCursor }
        nodes { path viewerViewedState }
      }
    }
  }
}`

// ViewedFiles lists a PR's changed files with the token owner's Viewed mark, one GraphQL page of
// 100 at a time up to maxFilePages. It remembers the PR's node id for SetFilesViewed.
func (c *Client) ViewedFiles(ctx context.Context, repo string, number int) (PullRequestViewed, error) {
	if err := c.checkPRArgs(repo, number); err != nil {
		return PullRequestViewed{}, err
	}
	owner, name, _ := strings.Cut(repo, "/")
	out := PullRequestViewed{Files: make([]ViewedFile, 0, 100)}
	var after any
	for page := 1; ; page++ {
		var data struct {
			Repository *struct {
				PullRequest *struct {
					ID         string `json:"id"`
					HeadRefOid string `json:"headRefOid"`
					Files      struct {
						PageInfo struct {
							HasNextPage bool   `json:"hasNextPage"`
							EndCursor   string `json:"endCursor"`
						} `json:"pageInfo"`
						Nodes []struct {
							Path              string          `json:"path"`
							ViewerViewedState FileViewedState `json:"viewerViewedState"`
						} `json:"nodes"`
					} `json:"files"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		vars := map[string]any{"owner": owner, "name": name, "number": number, "after": after}
		if err := c.graphQL(ctx, repo, viewedFilesQuery, vars, &data); err != nil {
			return PullRequestViewed{}, fmt.Errorf("ghclient: viewed files of %s#%d: %w", repo, number, err)
		}
		if data.Repository == nil || data.Repository.PullRequest == nil {
			return PullRequestViewed{}, fmt.Errorf("%w: pull request %s#%d", ErrNotFound, repo, number)
		}
		pr := data.Repository.PullRequest
		if page == 1 {
			out.HeadSHA = pr.HeadRefOid
			c.nodeIDs.put(prKey(repo, number), pr.ID)
		}
		for _, n := range pr.Files.Nodes {
			out.Files = append(out.Files, ViewedFile{Path: n.Path, State: n.ViewerViewedState})
		}
		if !pr.Files.PageInfo.HasNextPage {
			return out, nil
		}
		if page == maxFilePages {
			out.Truncated = true
			return out, nil
		}
		after = pr.Files.PageInfo.EndCursor
	}
}

// SetFilesViewed applies changes as the token's owner in one request: an aliased mutation per
// path, marks and unmarks mixed. A path that failed fails the call; the others may have landed.
func (c *Client) SetFilesViewed(ctx context.Context, repo string, number int, changes []ViewedChange) error {
	if err := c.checkPRArgs(repo, number); err != nil {
		return err
	}
	if len(changes) == 0 || len(changes) > MaxViewedBatch {
		return fmt.Errorf("ghclient: between 1 and %d viewed changes are required, got %d", MaxViewedBatch, len(changes))
	}
	for _, ch := range changes {
		if ch.Path == "" {
			return errors.New("ghclient: a viewed change needs a path")
		}
	}
	id, err := c.memoNodeID(ctx, repo, number)
	if err != nil {
		return err
	}
	query, vars := viewedMutation(id, changes)
	if err := c.graphQL(ctx, repo, query, vars, nil); err != nil {
		return fmt.Errorf("ghclient: set viewed on %s#%d%s: %w", repo, number, failedPath(err, changes), err)
	}
	return nil
}

// failedPath names the path behind the first GraphQL error's alias, as " at <path>".
func failedPath(err error, changes []ViewedChange) string {
	ge, ok := errors.AsType[*graphQLErrors](err)
	if !ok {
		return ""
	}
	i, convErr := strconv.Atoi(strings.TrimPrefix(ge.list[0].field(), "f"))
	if convErr != nil || i < 0 || i >= len(changes) {
		return ""
	}
	return " at " + changes[i].Path
}

// viewedMutation aliases change i as f<i>; paths travel only as variables, never in the query.
func viewedMutation(id string, changes []ViewedChange) (string, map[string]any) {
	var params, fields strings.Builder
	vars := make(map[string]any, len(changes)+1)
	vars["id"] = id
	for i, ch := range changes {
		n := strconv.Itoa(i)
		op := "unmarkFileAsViewed"
		if ch.Viewed {
			op = "markFileAsViewed"
		}
		params.WriteString(", $p" + n + ": String!")
		fields.WriteString("\n  f" + n + ": " + op + "(input: {pullRequestId: $id, path: $p" + n + "}) { clientMutationId }")
		vars["p"+n] = ch.Path
	}
	return "mutation($id: ID!" + params.String() + ") {" + fields.String() + "\n}", vars
}

// nodeIDMemo maps prKey to a PR's GraphQL node id; the zero value is ready.
type nodeIDMemo struct {
	mu  sync.Mutex
	ids map[string]string
}

func (m *nodeIDMemo) get(key string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.ids[key]
	return id, ok
}

func (m *nodeIDMemo) put(key, id string) {
	if id == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ids == nil || len(m.ids) >= maxNodeIDs {
		m.ids = make(map[string]string, maxNodeIDs/2)
	}
	m.ids[key] = id
}
