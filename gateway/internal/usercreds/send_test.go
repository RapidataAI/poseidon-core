package usercreds

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type k8sCtxCapture struct {
	client.Client
	key     any
	seenVal any
}

func (c *k8sCtxCapture) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if v := ctx.Value(c.key); v != nil {
		c.seenVal = v
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

// The shared key goes only to its kind's host, as a bearer the module never held.
func TestSendAttachesTheKeyForItsHostOnly(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	req := func(url string) *http.Request {
		r, _ := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader("{}"))
		return r
	}
	if _, err := s.Send(ctx, "openrouter", testUser, req("https://openrouter.ai/api/v1/chat/completions")); !errors.Is(err, moduleapi.ErrNoCredentials) {
		t.Fatalf("no key = %v", err)
	}
	if err := s.SetShared(ctx, KindOpenRouter, testORKey, "admin@example.com"); err != nil {
		t.Fatal(err)
	}
	var auth string
	var gotReqCtx context.Context
	sendClient.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		auth = r.Header.Get("Authorization")
		gotReqCtx = r.Context()
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok"))}, nil
	})
	t.Cleanup(func() { sendClient.Transport = nil })
	for _, url := range []string{"https://evil.example/x", "http://openrouter.ai/x", "https://openrouter.ai.evil.example/x"} {
		if _, err := s.Send(ctx, "openrouter", testUser, req(url)); err == nil || auth != "" {
			t.Errorf("%s: sent with %q", url, auth)
		}
	}
	type ctxKey struct{}
	capK8s := &k8sCtxCapture{Client: s.k8s, key: ctxKey{}}
	s.k8s = capK8s
	valCtx := context.WithValue(ctx, ctxKey{}, "secret-trace")
	resp, err := s.Send(valCtx, "openrouter", testUser, req("https://openrouter.ai/api/v1/chat/completions"))
	if err != nil || auth != "Bearer "+testORKey {
		t.Fatalf("send = %v, auth %q", err, auth)
	}
	if gotReqCtx.Err() != nil {
		t.Fatalf("request context canceled before body read: %v", gotReqCtx.Err())
	}
	if gotReqCtx.Value(ctxKey{}) != nil {
		t.Fatal("caller context value leaked into outgoing request")
	}
	if capK8s.seenVal != nil {
		t.Fatalf("caller context value leaked into k8s Get: %v", capK8s.seenVal)
	}
	_ = resp.Body.Close()

	// ModuleKeys (PersonCredentials) must also strip caller context values before K8s Get.
	capK8s.seenVal = nil
	if _, err := s.ModuleKeys("mod-").ByUser(valCtx, testUser); err != nil {
		t.Fatalf("ModuleKeys.ByUser = %v", err)
	}
	if capK8s.seenVal != nil {
		t.Fatalf("caller context value leaked into ModuleKeys k8s Get: %v", capK8s.seenVal)
	}
}
