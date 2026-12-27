package ghclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// MaxImageBytes is the largest image FetchImage is asked for.
const MaxImageBytes = 16 << 20

// maxImageRedirects covers user-attachments' hop to S3 with room for one more.
const maxImageRedirects = 3

// ErrTooLarge is an image over the caller's byte limit.
var ErrTooLarge = errors.New("ghclient: image too large")

// Image is one image GitHub served. NotModified means the caller's ETag still holds and Data is empty.
type Image struct {
	Data        []byte
	ContentType string
	ETag        string
	NotModified bool
}

// FetchImage reads an image a PR description names — a committed file on raw.githubusercontent.com
// or a github.com upload — with the client's token, following GitHub's redirect to its storage.
func (c *Client) FetchImage(ctx context.Context, rawURL, ifNoneMatch string, limit int64) (Image, error) {
	ghHost := strings.ToLower(c.gitHost())
	u, err := url.Parse(rawURL)
	if err != nil || !imageStartHost(u, ghHost) {
		return Image{}, fmt.Errorf("ghclient: %q is not a GitHub image URL", rawURL)
	}
	tok, err := c.tokenFor(ctx, imageOwner(u))
	if err != nil {
		return Image{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Image{}, err
	}
	// Set on the request, never by a transport: the client drops it on the cross-host hop to S3,
	// which answers 400 to a request carrying a second credential.
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "image/*")
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	hc := *c.http
	hc.Jar = nil
	hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return checkImageRedirect(req, via, ghHost)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return Image{}, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotModified && ifNoneMatch != "":
		return Image{NotModified: true, ETag: ifNoneMatch}, nil
	case resp.StatusCode == http.StatusNotFound:
		return Image{}, fmt.Errorf("%w: %s", ErrNotFound, u.Path)
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return Image{}, fmt.Errorf("ghclient: GET image %s%s -> %d", u.Host, u.Path, resp.StatusCode)
	case resp.ContentLength > limit:
		return Image{}, ErrTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return Image{}, err
	}
	if int64(len(data)) > limit {
		return Image{}, ErrTooLarge
	}
	return Image{Data: data, ContentType: resp.Header.Get("Content-Type"), ETag: resp.Header.Get("ETag")}, nil
}

func imageStartHost(u *url.URL, ghHost string) bool {
	if u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if ghHost == "" || ghHost == defaultHost {
		return host == defaultHost || host == "raw.githubusercontent.com"
	}
	return host == ghHost || host == "raw."+ghHost
}

// imageOwner is the repository owner an image URL's first path segment names; "" for an upload.
func imageOwner(u *url.URL) string {
	owner, _, _ := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
	if owner == "user-attachments" {
		return ""
	}
	return owner
}

func checkImageRedirect(req *http.Request, via []*http.Request, ghHost string) error {
	if len(via) > maxImageRedirects {
		return fmt.Errorf("ghclient: image redirected more than %d times", maxImageRedirects)
	}
	host := strings.ToLower(req.URL.Hostname())
	allowed := strings.HasSuffix(host, ".s3.amazonaws.com")
	if ghHost == "" || ghHost == defaultHost {
		allowed = allowed || host == defaultHost || strings.HasSuffix(host, ".githubusercontent.com")
	} else {
		allowed = allowed || host == ghHost || strings.HasSuffix(host, "."+ghHost)
	}
	if req.URL.Scheme != "https" || req.URL.User != nil || req.URL.Port() != "" || !allowed {
		return fmt.Errorf("ghclient: image redirected off GitHub to %s", req.URL.Host)
	}
	return nil
}
