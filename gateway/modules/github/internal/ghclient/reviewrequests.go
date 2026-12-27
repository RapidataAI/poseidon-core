package ghclient

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// RequestedReview is one open PR that requests login's review by name.
type RequestedReview struct {
	Repo   string
	Number int
	Title  string
	URL    string
	Author string
}

// ReviewRequestsFor lists the open PRs the client can see that request login's review directly, up to 300.
func (c *Client) ReviewRequestsFor(ctx context.Context, login string) ([]RequestedReview, error) {
	login = strings.TrimSpace(login)
	if login == "" {
		return nil, fmt.Errorf("ghclient: login is required")
	}
	q := url.QueryEscape("is:pr is:open archived:false user-review-requested:" + login)
	var out []RequestedReview
	for page := 1; page <= 3; page++ {
		var res struct {
			Items []struct {
				Number        int    `json:"number"`
				Title         string `json:"title"`
				HTMLURL       string `json:"html_url"`
				RepositoryURL string `json:"repository_url"`
				User          struct {
					Login string `json:"login"`
				} `json:"user"`
			} `json:"items"`
		}
		u := fmt.Sprintf("%s/search/issues?q=%s&per_page=100&page=%d", c.baseURL, q, page)
		if err := c.getJSON(ctx, u, &res); err != nil {
			return nil, err
		}
		for _, it := range res.Items {
			_, repo, ok := strings.Cut(it.RepositoryURL, "/repos/")
			if !ok || repo == "" {
				continue
			}
			out = append(out, RequestedReview{Repo: repo, Number: it.Number, Title: it.Title, URL: it.HTMLURL, Author: it.User.Login})
		}
		if len(res.Items) < 100 {
			break
		}
	}
	return out, nil
}
