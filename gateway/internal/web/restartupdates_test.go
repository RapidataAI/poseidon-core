package web

import (
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
)

func TestRestartUpdatesNameMCPServers(t *testing.T) {
	example := mcpspec.Server{ID: "example", Title: "Example", Pack: "org/example"}
	acmeDocs := mcpspec.Server{ID: "acme-docs", Pack: "org/example", Requires: []string{"ACME_DOCS_KEY", "ACME_DOCS_HOST"}}
	gone := mcpspec.Server{ID: "old", Pack: "user/x"}
	got := serverDiff(map[string]mcpspec.Server{"old": gone, "acme-docs": acmeDocs}, map[string]mcpspec.Server{"example": example, "acme-docs": acmeDocs})
	want := []packs.Update{{Pack: "org/example", Change: "mcp-added", Server: "Example"}, {Pack: "user/x", Change: "mcp-removed", Server: "old"}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("serverDiff = %+v, want %+v", got, want)
	}

	started := time.Now()
	before, after := started.Add(-time.Hour), started.Add(time.Minute)
	servers := map[string]mcpspec.Server{"acme-docs": acmeDocs, "example": example}
	for _, c := range []struct {
		name  string
		setAt map[string]*time.Time
		want  int
	}{
		{"both keys before the pod started", map[string]*time.Time{"ACME_DOCS_KEY": &before, "ACME_DOCS_HOST": &before}, 0},
		{"the last key set after it", map[string]*time.Time{"ACME_DOCS_KEY": &before, "ACME_DOCS_HOST": &after}, 1},
		{"one key still missing", map[string]*time.Time{"ACME_DOCS_KEY": &after}, 0},
	} {
		if got := keyUpdates(servers, c.setAt, started); len(got) != c.want || c.want == 1 && got[0].Server != "acme-docs" {
			t.Errorf("%s: keyUpdates = %+v", c.name, got)
		}
	}
}
