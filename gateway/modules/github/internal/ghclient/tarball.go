package ghclient

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// tarballTimeout bounds a whole archive download; the client's own timeout is sized for JSON reads.
const tarballTimeout = 3 * time.Minute

// Tarball streams a repository's gzipped tar at ref; the caller closes it. GitHub redirects to
// codeload with a short-lived token in the URL, so the dropped Authorization header is not needed.
func (c *Client) Tarball(ctx context.Context, repo, ref string) (io.ReadCloser, error) {
	if repo == "" || ref == "" {
		return nil, fmt.Errorf("ghclient: repo and ref are required")
	}
	req, err := c.newGetRequest(ctx, fmt.Sprintf("%s/repos/%s/tarball/%s", c.baseURL, repo, url.PathEscape(ref)))
	if err != nil {
		return nil, err
	}
	return c.stream(req, tarballTimeout)
}

// stream sends req with a timeout sized for a whole download and returns its open body: a 404
// (or 410, an expired artifact) as ErrNotFound, any other non-2xx as a status error.
func (c *Client) stream(req *http.Request, timeout time.Duration) (io.ReadCloser, error) {
	if until := c.rateLimitedUntil(); time.Now().Before(until) {
		return nil, fmt.Errorf("%w until %s: %s", ErrRateLimited, until.UTC().Format(time.RFC3339), req.URL.Path)
	}
	long := *c.http
	long.Timeout = timeout
	resp, err := long.Do(req)
	if err != nil {
		return nil, err
	}
	c.noteRateLimit(req, resp)
	switch {
	case resp.StatusCode == http.StatusNotFound, resp.StatusCode == http.StatusGone:
		resp.Body.Close()
		return nil, fmt.Errorf("%w: %s", ErrNotFound, req.URL.Path)
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
		resp.Body.Close()
		return nil, newStatusError(req, resp, body)
	}
	return resp.Body, nil
}
