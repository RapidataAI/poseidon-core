package ghclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ErrUnauthorized is a 401: GitHub refused the token itself (revoked, expired or rotated away).
var ErrUnauthorized = errors.New("ghclient: token rejected")

// ErrForbidden is a 403 with budget left, or a GraphQL FORBIDDEN: the token may not do this.
var ErrForbidden = errors.New("ghclient: forbidden")

// ErrConflict is a 409 or 422 conflict from the GitHub API.
var ErrConflict = errors.New("ghclient: conflict")

// ErrServerError is a 5xx: GitHub failed on its side, and the same call usually succeeds on a retry.
var ErrServerError = errors.New("ghclient: GitHub server error")

// rateLimitedPause is how long a GraphQL RATE_LIMITED without a readable reset pauses the client.
const rateLimitedPause = time.Minute

// statusError is a non-2xx answer; Unwrap is ErrUnauthorized, ErrForbidden, ErrConflict, ErrServerError or nil.
type statusError struct {
	msg  string
	kind error
}

func (e *statusError) Error() string { return e.msg }
func (e *statusError) Unwrap() error { return e.kind }

// newStatusError carries a truncated body. A 403 that spent the budget or names a rate limit is
// not ErrForbidden, so a caller never tells someone they lack access over a busy minute.
func newStatusError(req *http.Request, resp *http.Response, body []byte) error {
	snippet := string(body)
	if len(snippet) > 300 {
		snippet = snippet[:300]
	}
	status := strconv.Itoa(resp.StatusCode)
	if id := resp.Header.Get("X-GitHub-Request-Id"); id != "" {
		status += " (request id " + id + ")"
	}
	e := &statusError{msg: fmt.Sprintf("ghclient: %s %s -> %s: %s", req.Method, req.URL.Path, status, snippet)}
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		e.kind = ErrUnauthorized
	case http.StatusForbidden:
		limited := resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != "" ||
			strings.Contains(strings.ToLower(snippet), "rate limit")
		if !limited {
			e.kind = ErrForbidden
		}
	case http.StatusConflict, http.StatusUnprocessableEntity:
		e.kind = ErrConflict
	default:
		if resp.StatusCode >= 500 {
			e.kind = ErrServerError
		}
	}
	return e
}

// graphQLError is one entry of a GraphQL response's errors; Path[0] is the field or alias it hit.
type graphQLError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Path    []any  `json:"path"`
}

func (e graphQLError) field() string {
	if len(e.Path) == 0 {
		return ""
	}
	s, _ := e.Path[0].(string)
	return s
}

// sentinel is the ghclient error a GraphQL error type means, nil for one without a meaning here.
func (e graphQLError) sentinel() error {
	switch e.Type {
	case "NOT_FOUND":
		return ErrNotFound
	case "FORBIDDEN":
		return ErrForbidden
	case "RATE_LIMITED":
		return ErrRateLimited
	}
	return nil
}

// graphQLErrors is a response's errors as one error, typed by the first entry's sentinel.
type graphQLErrors struct{ list []graphQLError }

func (es *graphQLErrors) Error() string {
	e := es.list[0]
	msg := "ghclient: graphql: " + e.Message
	if f := e.field(); f != "" {
		msg = "ghclient: graphql " + f + ": " + e.Message
	}
	if len(es.list) > 1 {
		msg += fmt.Sprintf(" (and %d more)", len(es.list)-1)
	}
	return msg
}

func (es *graphQLErrors) Unwrap() error { return es.list[0].sentinel() }

// graphQL posts one operation about repo's owner and decodes its data into out. A GraphQL errors
// entry is an error even under HTTP 200 (graphQLErrors); RATE_LIMITED pauses the client like a spent REST budget.
func (c *Client) graphQL(ctx context.Context, repo, query string, vars map[string]any, out any) error {
	raw, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return err
	}
	owner, _, _ := strings.Cut(repo, "/")
	req, err := c.newRequestAs(ctx, owner, http.MethodPost, c.graphQLURL(), bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.send(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return newStatusError(req, resp, body)
	}
	var envelope struct {
		Data   json.RawMessage `json:"data"`
		Errors []graphQLError  `json:"errors"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return fmt.Errorf("ghclient: decode graphql response: %w", err)
	}
	if len(envelope.Errors) > 0 {
		failed := &graphQLErrors{list: envelope.Errors}
		if errors.Is(failed, ErrRateLimited) {
			c.pauseUntil(graphQLReset(resp.Header))
		}
		return failed
	}
	if out != nil && len(envelope.Data) > 0 {
		if err := json.Unmarshal(envelope.Data, out); err != nil {
			return fmt.Errorf("ghclient: decode graphql data: %w", err)
		}
	}
	return nil
}

// graphQLReset is when a GraphQL budget refills, by X-RateLimit-Reset or a minute from now.
func graphQLReset(h http.Header) time.Time {
	if reset, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		if at := time.Unix(reset, 0); at.After(time.Now()) {
			return at
		}
	}
	return time.Now().Add(rateLimitedPause)
}
