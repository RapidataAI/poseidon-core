package packs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/usermemory"
)

// TestMemoryIntegration runs memory revisions against a real Postgres.
// Skipped unless POSEIDON_TEST_DATABASE_URL is set.
func TestMemoryIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	owner, other := testUser(t, database, "memory-it-owner@example.com"), testUser(t, database, "memory-it-other@example.com")
	pack := MemoryPack(owner)
	t.Cleanup(func() {
		for _, p := range []string{pack, MemoryPack(other)} {
			_, _ = database.Pool.Exec(ctx, "DELETE FROM pack_files WHERE pack = $1", p)
			_, _ = database.Pool.Exec(ctx, "DELETE FROM pack_revisions WHERE pack = $1", p)
		}
	})
	s := NewStore(database)
	mp := MemoryPoint{Store: s}

	if rev, files, err := s.Memory(ctx, owner); err != nil || rev != 0 || len(files) != 0 {
		t.Fatalf("Memory before any write = %d %v %v; want empty", rev, files, err)
	}
	rev, files, err := mp.Rewrite(ctx, owner, moduleapi.MemoryWrite{Unguarded: true, Vessel: "ves-a", Change: usermemory.Change{Put: []usermemory.File{
		{Path: "MEMORY.md", Body: "- [Role](role.md)"}, {Path: "role.md", Body: "PM"},
	}}})
	if err != nil || rev != 1 || len(files) != 2 {
		t.Fatalf("first apply = %d %v %v", rev, files, err)
	}
	if rev, _, err = mp.Rewrite(ctx, owner, moduleapi.MemoryWrite{Unguarded: true, Vessel: "ves-a", Change: usermemory.Change{Put: []usermemory.File{{Path: "role.md", Body: "PM"}}}}); err != nil || rev != 1 {
		t.Fatalf("no-op apply = rev %d, %v; want no new revision", rev, err)
	}
	if rev, files, err = mp.Rewrite(ctx, owner, moduleapi.MemoryWrite{Unguarded: true, Vessel: "ves-b", Change: usermemory.Change{
		Put: []usermemory.File{{Path: "MEMORY.md", Body: "-"}}, Delete: []string{"role.md"},
	}}); err != nil || rev != 2 || len(files) != 1 || files[0].Body != "-" {
		t.Fatalf("update+delete = %d %v %v", rev, files, err)
	}

	revs, err := s.Revisions(ctx, pack)
	if err != nil || len(revs) != 2 || revs[0].Vessel != "ves-b" || revs[0].AuthorKind != KindAgent ||
		revs[0].Message != "memory sync: ~MEMORY.md -role.md" {
		t.Fatalf("history = %+v, %v", revs, err)
	}
	if _, changes, err := s.Changes(ctx, pack, 2); err != nil || len(changes) != 2 || changes[1].Status != "removed" {
		t.Fatalf("changes of rev 2 = %+v, %v", changes, err)
	}
	if old, err := mp.ReadAt(ctx, owner, 1); err != nil || len(old) != 2 || old[1].Body != "PM" {
		t.Fatalf("rev 1 is not restorable: %v %v", old, err)
	}
	if _, err := mp.ReadAt(ctx, owner, 99); !errors.Is(err, moduleapi.ErrMemoryNoRevision) {
		t.Fatalf("missing revision = %v", err)
	}

	all, _ := s.q.AllLatestLiveRevisions(ctx)
	for _, r := range all {
		if strings.HasPrefix(r.Pack, "memory/") {
			t.Fatalf("memory pack listed as a pack: %s", r.Pack)
		}
	}
	if !CanRead(owner, pack) || CanRead(other, pack) {
		t.Fatalf("CanRead: owner %v, other %v", CanRead(owner, pack), CanRead(other, pack))
	}
	if _, f, _ := s.Memory(ctx, other); len(f) != 0 {
		t.Fatalf("other owner sees %v", f)
	}

	if _, _, err := mp.Rewrite(ctx, owner, moduleapi.MemoryWrite{Unguarded: true, Vessel: "v", Change: usermemory.Change{Put: []usermemory.File{{Path: "../x.md", Body: "x"}}}}); !errors.Is(err, ErrInvalidMemoryPath) {
		t.Fatalf("escaping path = %v", err)
	}
	var many []usermemory.File
	for i := range 20 {
		many = append(many, usermemory.File{Path: string(rune('a'+i)) + ".md", Body: strings.Repeat("x", usermemory.MaxFileBytes)})
	}
	if _, _, err := mp.Rewrite(ctx, owner, moduleapi.MemoryWrite{Unguarded: true, Vessel: "v", Change: usermemory.Change{Put: many}}); !errors.Is(err, ErrMemoryTooLarge) {
		t.Fatalf("over total = %v", err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Go(func() {
			_, _, err := mp.Rewrite(ctx, owner, moduleapi.MemoryWrite{Unguarded: true, Vessel: "ves-c", Change: usermemory.Change{Put: []usermemory.File{
				{Path: string(rune('a'+i)) + "-concurrent.md", Body: "x"},
			}}})
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	failed := 0
	for err := range errs {
		if err != nil {
			failed++
		}
	}
	_, files, _ = s.Memory(ctx, owner)
	if failed > 0 || len(files) != 1+8 {
		t.Fatalf("concurrent applies: %d failed, %d files; want 0 and 9", failed, len(files))
	}

	if _, _, err := mp.Rewrite(ctx, owner, moduleapi.MemoryWrite{Base: 2, Label: "dream",
		Change: usermemory.Change{Delete: []string{"a-concurrent.md"}}}); !errors.Is(err, moduleapi.ErrMemoryMoved) {
		t.Fatalf("rewrite of a file added after base = %v, want ErrMemoryMoved", err)
	}
	rev, _, err = mp.Rewrite(ctx, owner, moduleapi.MemoryWrite{Base: 2, Vessel: "ves-d", Label: "dream",
		Change: usermemory.Change{Put: []usermemory.File{{Path: "MEMORY.md", Body: "tidy"}}}})
	if revs, _ := s.Revisions(ctx, pack); err != nil || rev != 11 || revs[0].Message != "dream: ~MEMORY.md" {
		t.Fatalf("rewrite from base 2 = %d %v, history %+v", rev, err, revs[0])
	}
	owners, err := mp.Owners(ctx)
	i := slices.IndexFunc(owners, func(o moduleapi.MemoryOwner) bool { return o.UserID == owner })
	if err != nil || i < 0 || owners[i].Rev != 11 {
		t.Fatalf("owners = %+v, %v", owners, err)
	}
}
