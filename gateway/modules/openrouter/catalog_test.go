package openrouter

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// catalogBody is a minimal upstream payload covering every filter decision:
// one ordinary tool-capable model, one free one, one without tool support, one
// :batch variant, and the auto-router.
const catalogBody = `{"data":[
 {"id":"anthropic/claude-opus-5","name":"Anthropic: Claude Opus 5","context_length":200000,
  "supported_parameters":["tools","temperature"],
  "pricing":{"prompt":"0.000005","completion":"0.000025"}},
 {"id":"vendor/free-model","name":"Vendor: Free","context_length":32000,
  "supported_parameters":["tools"],"pricing":{"prompt":"0","completion":"0"}},
 {"id":"vendor/no-tools","name":"Vendor: No Tools","context_length":8000,
  "supported_parameters":["temperature"],"pricing":{"prompt":"0.000001","completion":"0.000001"}},
 {"id":"anthropic/claude-opus-5:batch","name":"Batch","context_length":200000,
  "supported_parameters":["tools"],"pricing":{"prompt":"0.000002","completion":"0.000010"}},
 {"id":"openrouter/auto-beta","name":"Auto","context_length":100000,
  "supported_parameters":["tools"],"pricing":{"prompt":"0.000001","completion":"0.000001"}}
]}`

// serve returns a catalog pointed at a test server that counts its calls.
func serve(t *testing.T, ttl time.Duration) (*Catalog, *int) {
	t.Helper()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(catalogBody))
	}))
	t.Cleanup(srv.Close)

	c := NewCatalog(srv.Client(), ttl)
	c.url = srv.URL
	return c, &calls
}

func TestCacheServesWithinTTL(t *testing.T) {
	c, calls := serve(t, time.Hour)
	ctx := context.Background()
	for range 3 {
		if _, err := c.Models(ctx); err != nil {
			t.Fatalf("Models: %v", err)
		}
	}
	if *calls != 1 {
		t.Fatalf("upstream called %d times, want 1 within the TTL", *calls)
	}
}

func TestEmptyCatalogDoesNotReplaceGoodList(t *testing.T) {
	// A payload that parses to nothing means the upstream shape changed. Taking
	// it would swap a working picker for an empty one, so it must fail instead.
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			_, _ = w.Write([]byte(catalogBody))
			return
		}
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer srv.Close()

	c := NewCatalog(srv.Client(), time.Hour)
	c.url = srv.URL
	ctx := context.Background()
	if _, err := c.Models(ctx); err != nil {
		t.Fatalf("first fetch: %v", err)
	}
	c.now = func() time.Time { return time.Now().Add(2 * time.Hour) }

	res, err := c.Models(ctx)
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if len(res.Models) != 2 || !res.Stale {
		t.Fatalf("got %d models (stale=%v), want the previous list flagged stale", len(res.Models), res.Stale)
	}
}
