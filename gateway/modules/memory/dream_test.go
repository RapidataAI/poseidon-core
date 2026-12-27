package memory

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/RapidataAI/poseidon-core/gateway/modules/memory/sqlc"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

func TestDueAfterADayAndFiveRevisions(t *testing.T) {
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	at := func(ago time.Duration) pgtype.Timestamptz {
		return pgtype.Timestamptz{Time: now.Add(-ago), Valid: true}
	}
	for name, c := range map[string]struct {
		rev  int64
		prev sqlc.Dream
		want bool
	}{
		"never dreamed, grown":       {rev: 5, want: true},
		"never dreamed, barely used": {rev: 4},
		"dreamed yesterday, grown":   {rev: 12, prev: sqlc.Dream{Rev: 7, StartedAt: at(25 * time.Hour)}, want: true},
		"dreamed yesterday, quiet":   {rev: 11, prev: sqlc.Dream{Rev: 7, StartedAt: at(25 * time.Hour)}},
		"dreamed an hour ago, grown": {rev: 30, prev: sqlc.Dream{Rev: 7, StartedAt: at(time.Hour)}},
	} {
		if got := due(moduleapi.MemoryOwner{Rev: c.rev}, c.prev, now); got != c.want {
			t.Errorf("%s: due = %v, want %v", name, got, c.want)
		}
	}
}

func TestDreamRewritesFromTheRevisionItRead(t *testing.T) {
	mem := &moduletest.Memories{}
	h := moduletest.New(t, New(), moduletest.WithMemory(mem))
	owner := "riley@example.com"
	mem.Sync(owner, map[string]string{"MEMORY.md": "- [a](a.md)\n- [b](b.md)", "a.md": "a", "b.md": "b"})
	v := &moduleapi.Viewer{Surface: moduleapi.SurfaceAgent, Vessel: "session-d", VesselOwnerID: "riley@example.com", Profile: profile.Name}

	if rec := h.Do(v, http.MethodGet, route, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"rev":1`) {
		t.Fatalf("GET = %d %s", rec.Code, rec.Body)
	}
	mem.Sync(owner, map[string]string{"MEMORY.md": "- [a](a.md)\n- [b](b.md)", "a.md": "a2", "b.md": "b"})
	if rec := h.Do(v, http.MethodPost, route, `{"base":1,"delete":["a.md"]}`); rec.Code != http.StatusConflict {
		t.Fatalf("delete of a file synced after base = %d %s, want 409", rec.Code, rec.Body)
	}
	rec := h.Do(v, http.MethodPost, route, `{"base":1,"put":[{"path":"MEMORY.md","body":"- [a](a.md)"}],"delete":["b.md"]}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"rev":3`) {
		t.Fatalf("POST = %d %s", rec.Code, rec.Body)
	}
	revs := mem.Revisions(owner)
	if got := revs[2]; got.Label != "dream" || got.Vessel != "session-d" || got.Files["a.md"] != "a2" || len(got.Files) != 2 {
		t.Fatalf("dream revision = %+v", got)
	}
	if rec := h.Do(v, http.MethodPost, route, `{"base":3,"put":[{"path":"notes.txt","body":"x"}]}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("a non-memory path = %d, want 400", rec.Code)
	}
	if n := h.Notes(); len(n) != 1 || n[0].Text != "Tidied memory: 1 files written, 1 deleted" {
		t.Fatalf("notes = %+v", n)
	}
}

// Skipped unless POSEIDON_TEST_DATABASE_URL is set.
func TestPassStartsOneDreamPerDueOwner(t *testing.T) {
	ctx := context.Background()
	pool := moduletest.Database(t, New())
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM memory.dreams`) })
	mem := &moduletest.Memories{}
	sp := &moduletest.Spawner{DB: pool}
	h := moduletest.New(t, New(), moduletest.WithDB(pool), moduletest.WithMemory(mem), moduletest.WithSpawner(sp))
	if ws := h.Workers(); len(ws) != 1 || ws[0] != "dream" {
		t.Fatalf("workers = %v", ws)
	}
	for range 5 {
		mem.Sync("busy@example.com", map[string]string{"MEMORY.md": time.Now().String()})
	}
	mem.Sync("quiet@example.com", map[string]string{"MEMORY.md": "x"})
	d := &dreamer{memory: mem, store: &store{pool: pool}, spawner: sp, model: defaultModel, log: h.Logger(), now: time.Now}

	for range 2 {
		if err := d.pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	reqs := sp.Requests()
	if len(reqs) != 1 {
		t.Fatalf("%d spawns, want one for busy@ only", len(reqs))
	}
	if r := reqs[0]; r.OwnerID != "busy@example.com" || r.Profile != profile.Name || r.Model != defaultModel || r.Chat == nil || !r.Chat.Archived {
		t.Fatalf("request = %+v", r)
	}
	if n := moduletest.Count(t, pool, `SELECT count(*) FROM memory.dreams WHERE owner_id = 'busy@example.com' AND rev = 5`); n != 1 {
		t.Fatalf("%d recorded dreams at rev 5, want 1", n)
	}
}
