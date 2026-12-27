package ghclient

import (
	"context"
	"fmt"
)

// maxFilePages bounds a PR's file listing; GitHub itself stops at 3000 files.
const maxFilePages = 10

// PullRequestFile is one file a pull request changes. Patch is the unified diff hunk text,
// empty for a binary file or one too large for GitHub to inline.
type PullRequestFile struct {
	Path         string `json:"path"`
	PreviousPath string `json:"previousPath,omitempty"`
	Status       string `json:"status"` // added | removed | modified | renamed | copied | changed | unchanged
	Additions    int    `json:"additions"`
	Deletions    int    `json:"deletions"`
	Patch        string `json:"patch,omitempty"`
}

// ListPullRequestFiles returns the files a PR changes, in GitHub's order.
func (c *Client) ListPullRequestFiles(ctx context.Context, repo string, number int) ([]PullRequestFile, error) {
	if err := c.checkPRArgs(repo, number); err != nil {
		return nil, err
	}
	var out []PullRequestFile
	for page := 1; page <= maxFilePages; page++ {
		var batch []struct {
			Filename         string `json:"filename"`
			PreviousFilename string `json:"previous_filename"`
			Status           string `json:"status"`
			Additions        int    `json:"additions"`
			Deletions        int    `json:"deletions"`
			Patch            string `json:"patch"`
		}
		u := fmt.Sprintf("%s/repos/%s/pulls/%d/files?per_page=100&page=%d", c.baseURL, repo, number, page)
		if err := c.getJSON(ctx, u, &batch); err != nil {
			return nil, err
		}
		for _, f := range batch {
			out = append(out, PullRequestFile{
				Path: f.Filename, PreviousPath: f.PreviousFilename, Status: f.Status,
				Additions: f.Additions, Deletions: f.Deletions, Patch: f.Patch,
			})
		}
		if len(batch) < 100 {
			break
		}
	}
	return out, nil
}
