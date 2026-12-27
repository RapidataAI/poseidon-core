package ghclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// GitHub refuses mergePullRequest with this for a PR in a stack; only merge-async merges one.
const stackedRefusal = "part of a stack"

var (
	asyncMergeWait = 20 * time.Second
	asyncMergePoll = time.Second
)

type asyncMergeResult struct {
	Status  string `json:"status"` // pending | merged | enqueued | failed
	Details struct {
		Message string `json:"message"`
		UUID    string `json:"uuid"`
	} `json:"details"`
}

// mergeStacked merges repo#number through merge-async and waits for its result. It refuses while a
// lower PR of the stack is open, since GitHub would merge that one too, past the caller's gates.
func (c *Client) mergeStacked(ctx context.Context, repo string, number int, method, headSHA string) error {
	if err := c.refuseOpenDownstack(ctx, repo, number); err != nil {
		return err
	}
	body := map[string]any{
		"sha": headSHA, "merge_method": strings.ToLower(method), "merge_action": "direct_merge", "bypass_rules": true,
	}
	endpoint := fmt.Sprintf("%s/repos/%s/pulls/%d/merge-async", c.baseURL, repo, number)
	res, err := c.requestAsyncMerge(ctx, http.MethodPut, endpoint, body)
	deadline := time.Now().Add(asyncMergeWait)
	for err == nil && res.Status == "pending" && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			deadline = time.Now()
			continue
		case <-time.After(asyncMergePoll):
		}
		res, err = c.requestAsyncMerge(ctx, http.MethodGet, endpoint+"/"+res.Details.UUID, nil)
	}
	switch {
	case err != nil:
		return fmt.Errorf("ghclient: merge-async %s#%d: %w", repo, number, err)
	case res.Status == "merged":
		return nil
	case res.Status == "pending":
		return &RefusedError{Reason: "GitHub is still merging this stacked pull request in the background; " +
			"ask again in a minute to read the result."}
	case res.Status == "enqueued":
		return &RefusedError{Reason: "GitHub added this stacked pull request to the merge queue; it merges with the queue."}
	}
	return &RefusedError{Reason: res.Details.Message}
}

// requestAsyncMerge reads merge-async's result; 400 is GitHub's refusal and 409 an earlier request still running.
func (c *Client) requestAsyncMerge(ctx context.Context, method, endpoint string, body any) (asyncMergeResult, error) {
	var res asyncMergeResult
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return res, err
		}
		r = bytes.NewReader(raw)
	}
	req, err := c.newRequest(ctx, method, endpoint, r)
	if err != nil {
		return res, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.send(req)
	if err != nil {
		return res, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch resp.StatusCode {
	case http.StatusOK, http.StatusAccepted, http.StatusConflict:
		if err := json.Unmarshal(raw, &res); err != nil {
			return res, fmt.Errorf("decode %s response: %w", req.URL.Path, err)
		}
		return res, nil
	case http.StatusBadRequest:
		var refusal struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &refusal)
		return res, &RefusedError{Reason: refusal.Message}
	}
	return res, newStatusError(req, resp, raw)
}

func (c *Client) refuseOpenDownstack(ctx context.Context, repo string, number int) error {
	var stacks []struct {
		PullRequests []struct {
			Number int    `json:"number"`
			State  string `json:"state"`
		} `json:"pull_requests"`
	}
	endpoint := fmt.Sprintf("%s/repos/%s/stacks?pull_request=%d", c.baseURL, repo, number)
	if err := c.getJSON(ctx, endpoint, &stacks); err != nil {
		return fmt.Errorf("ghclient: read the stack of %s#%d: %w", repo, number, err)
	}
	for _, s := range stacks {
		var open []string
		for _, pr := range s.PullRequests {
			if pr.Number == number {
				if len(open) > 0 {
					return &RefusedError{Reason: fmt.Sprintf("This pull request is stacked on open %s, which GitHub "+
						"would merge with it; merge those first.", strings.Join(open, ", "))}
				}
				break
			}
			if pr.State == "open" {
				open = append(open, fmt.Sprintf("#%d", pr.Number))
			}
		}
	}
	return nil
}

func isStackedRefusal(err error) bool {
	refused, ok := errors.AsType[*RefusedError](err)
	return ok && strings.Contains(refused.Reason, stackedRefusal)
}
