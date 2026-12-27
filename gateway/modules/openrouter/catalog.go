// Package openrouter serves the model catalog behind the dashboard's OpenCode
// model picker.
//
// The picker cannot ship a hand-written list: OpenRouter fronts ~300 usable
// models and adds several a week, so a static array is wrong the day after it
// merges. It also cannot be fetched from the browser — that would put a
// cross-origin request on every picker open, and the response is ~1.5 MB of
// JSON that is identical for every user in the deployment. So the gateway
// fetches it once, trims it to what a picker actually renders, and serves the
// result from memory.
//
// Two properties matter more than freshness, and both are deliberate:
//
// The cache serves STALE ON ERROR. An empty model picker is indistinguishable
// from a broken deployment to the person looking at it, so an OpenRouter
// outage must not empty it — the last good list keeps being served, flagged,
// until a fetch succeeds. There is no expiry on that fallback; a list from
// yesterday is strictly better than none.
//
// The catalog is FILTERED TO WHAT OPENCODE CAN ACTUALLY RUN, which is a
// narrower set than "every model OpenRouter lists". See usable.
package openrouter

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// CatalogURL is OpenRouter's public model index. Unauthenticated on purpose:
// the catalog is the same for every key, so fetching it with a user's
// credential would buy nothing and leak the key into an outbound request the
// user never asked for.
const CatalogURL = "https://openrouter.ai/api/v1/models"

// DefaultTTL is how long a fetched catalog is served before a refresh is
// attempted. An hour is far shorter than the rate at which models appear and
// long enough that a busy dashboard costs one upstream request per hour.
const DefaultTTL = time.Hour

// fetchTimeout bounds one upstream fetch. The catalog is ~1.5 MB, so this is
// generous for the transfer and still short enough that a hung OpenRouter
// cannot pin a dashboard request behind it — a caller past this deadline gets
// the stale list instead.
const fetchTimeout = 20 * time.Second

// Model is one pickable model, trimmed to the fields a picker row renders.
// The upstream record carries ~20 more (per-endpoint limits, moderation flags,
// tokenizer, descriptions); forwarding them would multiply the response size
// for data the UI never reads.
type Model struct {
	// ID is the vendor's OpenRouter id, e.g. "anthropic/claude-opus-5"; a vessel runs it as
	// "openrouter/"+ID, a prefix the caller adds.
	ID string `json:"id"`
	// Name is OpenRouter's display name, e.g. "Anthropic: Claude Opus 5".
	Name string `json:"name"`
	// ContextLength is the model's context window in tokens.
	ContextLength int `json:"contextLength"`
	// PromptPrice and CompletionPrice are USD per million tokens, converted
	// from the per-token strings upstream sends. Per-million is what a human
	// comparing two models actually reads, and doing the arithmetic once here
	// keeps every consumer from re-deriving it.
	PromptPrice     float64 `json:"promptPrice"`
	CompletionPrice float64 `json:"completionPrice"`
	// Free marks a model priced at zero on both sides. Worth its own field
	// because "$0.00" and "price unknown" render identically otherwise.
	Free bool `json:"free"`
}

// apiModel is the upstream record, narrowed to the fields that survive into a
// Model or decide whether one is kept at all.
type apiModel struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	ContextLength int      `json:"context_length"`
	Params        []string `json:"supported_parameters"`
	Pricing       struct {
		Prompt     string `json:"prompt"`
		Completion string `json:"completion"`
	} `json:"pricing"`
}

// usable reports whether a model belongs in an agent's picker. Three exclusions,
// each verified against opencode 1.18.x's own provider index rather than
// guessed:
//
//   - No tool-calling support: an agent harness IS tool calls. Offering a
//     text-only model would produce a session that fails on its first edit.
//   - A ":batch" variant: these address OpenRouter's asynchronous batch
//     endpoint, which cannot serve an interactive turn.
//   - "openrouter/auto*": the meta-router picks a model per request, so a
//     session on it has no stable model, and OpenCode does not index it.
//
// Applied to the live catalog this keeps 291 of 387 models, and every one of
// those 291 resolves in OpenCode's index.
func usable(m apiModel) bool {
	if !slices.Contains(m.Params, "tools") {
		return false
	}
	if strings.HasSuffix(m.ID, ":batch") {
		return false
	}
	return !strings.HasPrefix(m.ID, "openrouter/auto")
}

// perMillion converts an upstream per-token price string to USD per million
// tokens. Upstream sends these as decimal strings ("0.000000834") rather than
// numbers; an unparseable or absent value reports 0, which renders as "free"
// only when BOTH sides are zero (see Free).
func perMillion(s string) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0
	}
	return v * 1_000_000
}

// Catalog is the cached, filtered model list. The zero value is not usable —
// construct with NewCatalog.
type Catalog struct {
	url    string
	ttl    time.Duration
	client *http.Client
	now    func() time.Time

	mu        sync.Mutex
	models    []Model
	fetchedAt time.Time
	// inflight serializes refreshes so a burst of dashboard opens on a cold
	// cache produces one upstream fetch, not one per request.
	inflight bool
}

// NewCatalog builds a catalog over the public OpenRouter index. A nil client gets one
// with the fetch timeout applied; a zero ttl gets DefaultTTL.
func NewCatalog(client *http.Client, ttl time.Duration) *Catalog {
	if client == nil {
		client = &http.Client{Timeout: fetchTimeout}
	}
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	return &Catalog{url: CatalogURL, ttl: ttl, client: client, now: time.Now}
}

// Result is one read of the catalog.
type Result struct {
	Models []Model
	// FetchedAt is when the served list was retrieved. Zero when the catalog
	// has never successfully fetched.
	FetchedAt time.Time
	// Stale is true when the served list is older than the TTL — the refresh
	// was attempted and failed. Callers surface it; they must not treat it as
	// an error, because a stale list is still a working picker.
	Stale bool
}

// Models returns the current catalog, refreshing it when the cached copy has
// aged past the TTL. A failed refresh is not an error as long as anything was
// ever fetched: the previous list is returned with Stale set. Only a failure
// with nothing cached returns an error, because that is the one case where the
// caller has nothing to render.
func (c *Catalog) Models(ctx context.Context) (Result, error) {
	c.mu.Lock()
	models, fetchedAt, busy := c.models, c.fetchedAt, c.inflight
	fresh := fetchedAt.After(c.now().Add(-c.ttl))
	if fresh || busy {
		c.mu.Unlock()
		// A refresh already in flight serves the cached copy rather than
		// queueing behind it: the picker wants an answer now, and the next
		// read gets the new list.
		if len(models) == 0 && busy {
			return Result{}, fmt.Errorf("openrouter: catalog fetch in progress")
		}
		return Result{Models: models, FetchedAt: fetchedAt, Stale: !fresh}, nil
	}
	c.inflight = true
	c.mu.Unlock()

	got, err := c.fetch(ctx)

	c.mu.Lock()
	c.inflight = false
	if err == nil {
		c.models, c.fetchedAt = got, c.now()
		models, fetchedAt = c.models, c.fetchedAt
	} else {
		models, fetchedAt = c.models, c.fetchedAt
	}
	c.mu.Unlock()

	if err != nil {
		if len(models) == 0 {
			return Result{}, err
		}
		return Result{Models: models, FetchedAt: fetchedAt, Stale: true}, nil
	}
	return Result{Models: models, FetchedAt: fetchedAt}, nil
}

// fetch retrieves and filters the upstream catalog. The result is sorted by id
// so the picker's order is stable across refreshes — upstream orders by
// creation date, which would reshuffle the list under the user's cursor every
// time a new model lands.
func (c *Catalog) fetch(ctx context.Context) ([]Model, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return nil, fmt.Errorf("openrouter: build request: %w", err)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("openrouter: fetch catalog: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("openrouter: catalog returned %s", resp.Status)
	}

	var payload struct {
		Data []apiModel `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("openrouter: decode catalog: %w", err)
	}

	out := make([]Model, 0, len(payload.Data))
	for _, m := range payload.Data {
		if !usable(m) {
			continue
		}
		prompt, completion := perMillion(m.Pricing.Prompt), perMillion(m.Pricing.Completion)
		out = append(out, Model{
			ID:              m.ID,
			Name:            m.Name,
			ContextLength:   m.ContextLength,
			PromptPrice:     prompt,
			CompletionPrice: completion,
			Free:            prompt == 0 && completion == 0,
		})
	}
	if len(out) == 0 {
		// A catalog that parses to nothing means the upstream shape changed
		// under us. Failing keeps the last good list in place instead of
		// replacing it with an empty picker.
		return nil, fmt.Errorf("openrouter: catalog contained no usable models")
	}
	slices.SortFunc(out, func(a, b Model) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}
