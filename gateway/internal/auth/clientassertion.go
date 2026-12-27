package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"golang.org/x/oauth2"
)

const assertionTypeJWTBearer = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer"

// assertionTransport adds client_assertion to every form POST to the token endpoint; the oauth2
// package only knows client secrets.
type assertionTransport struct {
	base     http.RoundTripper
	tokenURL string
	file     string
}

func (t assertionTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodPost || r.URL.String() != t.tokenURL || r.Body == nil {
		return t.base.RoundTrip(r)
	}
	raw, err := io.ReadAll(r.Body)
	_ = r.Body.Close()
	if err != nil {
		return nil, err
	}
	form, err := url.ParseQuery(string(raw))
	if err != nil {
		return nil, fmt.Errorf("token request body: %w", err)
	}
	assertion, err := readAssertion(t.file)
	if err != nil {
		return nil, err
	}
	form.Set("client_assertion_type", assertionTypeJWTBearer)
	form.Set("client_assertion", assertion)
	body := form.Encode()
	out := r.Clone(r.Context())
	out.Body = io.NopCloser(strings.NewReader(body))
	out.ContentLength = int64(len(body))
	out.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader([]byte(body))), nil }
	return t.base.RoundTrip(out)
}

// readAssertion reads the file each call: the kubelet rewrites a projected token before it expires.
func readAssertion(file string) (string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("reading client assertion: %w", err)
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return "", errors.New("client assertion file " + file + " is empty")
	}
	return tok, nil
}

// tokenCtx carries the HTTP client the oauth2 package uses for the token endpoint.
func (h *Handler) tokenCtx(ctx context.Context) context.Context {
	if h.tokenClient == nil {
		return ctx
	}
	return context.WithValue(ctx, oauth2.HTTPClient, h.tokenClient)
}
