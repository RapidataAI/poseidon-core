package runs

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// queriesFile holds every statement the store runs against agent_runs and agent_run_events.
var queriesFile = filepath.Join("..", "queries", "agent_runs.sql")

// statements splits a sqlc query file into its named statements, comments dropped.
func statements(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(queriesFile)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	name := ""
	for line := range strings.SplitSeq(string(raw), "\n") {
		if m := regexp.MustCompile(`^-- name: (\w+)`).FindStringSubmatch(line); m != nil {
			name = m[1]
			continue
		}
		if name == "" || strings.HasPrefix(strings.TrimSpace(line), "--") {
			continue
		}
		out[name] += strings.ToLower(line) + "\n"
	}
	if len(out) < 10 {
		t.Fatalf("found %d statements in %s; the split no longer matches the file", len(out), queriesFile)
	}
	return out
}

// The audit trail is append-only: no statement updates or deletes an event row.
func TestRunEventsAreAppendOnly(t *testing.T) {
	writes := regexp.MustCompile(`\b(update|delete\s+from)\s+(\w+\.)?agent_run_events\b`)
	for name, sql := range statements(t) {
		if writes.MatchString(sql) {
			t.Errorf("%s rewrites agent_run_events, which only ever gains rows", name)
		}
	}
}

// The approved bytes are immutable: no statement rewrites a script, its args or its hash,
// and only the approval rewrites the capability set (to a narrower one).
func TestNoQueryRewritesApprovedBytes(t *testing.T) {
	set := func(col string) *regexp.Regexp { return regexp.MustCompile(`(set|,)\s*` + col + `\s*=`) }
	for name, sql := range statements(t) {
		if !strings.Contains(sql, "update") {
			continue
		}
		for _, col := range []string{"script", "args", "script_sha256", "access_grants"} {
			if set(col).MatchString(sql) {
				t.Errorf("%s sets %s; an edited script or access grant is a new proposal", name, col)
			}
		}
		if set("capabilities").MatchString(sql) && name != "ApproveAgentRun" {
			t.Errorf("%s sets capabilities; only the approval may, and only to a subset", name)
		}
	}
}
