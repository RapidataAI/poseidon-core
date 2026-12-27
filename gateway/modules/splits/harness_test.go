package splits

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/machineprofile"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

const owner = "split-owner@example.com"

// splitsTest is the module provisioned on the test database, its vessels live in a fake cluster.
type splitsTest struct {
	t       *testing.T
	pool    *pgxpool.Pool
	host    *moduletest.Host
	work    *moduletest.Work
	spawner *childSpawner
	store   *Store
	authors *moduletest.Authors
	k8s     client.Client
	run     string
}

// newSplitsTest provisions the module with live vessels names, each owned by owner.
func newSplitsTest(t *testing.T, names ...string) *splitsTest {
	t.Helper()
	return newSplitsTestWith(t, nil, names...)
}

func newSplitsTestWith(t *testing.T, opts []moduletest.Option, names ...string) *splitsTest {
	t.Helper()
	pool := moduletest.Database(t, New())
	k8s := k8stest.NewBuilder()
	run := strings.ToLower(rand.Text()[:8])
	s := &splitsTest{t: t, pool: pool, work: &moduletest.Work{}, run: run,
		authors: &moduletest.Authors{Chats: map[string]moduleapi.ChatInfo{}}}
	for _, n := range names {
		s.authors.Chats[s.name(n)] = moduleapi.ChatInfo{ID: s.name(n), Vessel: s.name(n), AuthorID: owner}
		k8s = k8s.WithObjects(&poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: s.name(n), Namespace: "poseidon"},
			Spec: poseidonv1alpha1.VesselSpec{OwnerID: owner, OwnerEmail: owner, Model: "claude-sonnet-5-5", Chat: s.name(n)}})
	}
	s.spawner = &childSpawner{s: s}
	s.k8s = k8s.Build()
	baseOpts := []moduletest.Option{
		moduletest.WithDB(pool), moduletest.WithSpawner(s.spawner), moduletest.WithWork(s.work),
		moduletest.WithChatAuthors(s.authors),
		moduletest.WithEnv(machineprofile.EnvVar, `[{"name":"highmem"}]`),
		moduletest.WithCluster(&moduletest.Cluster{K8s: s.k8s}),
	}
	s.host = moduletest.New(t, New(), append(baseOpts, opts...)...)
	s.store = NewStore(pool, nil)
	return s
}

// own hands the vessel named short to the users.id ownerID.
func (s *splitsTest) own(short, ownerID string) {
	s.t.Helper()
	var v poseidonv1alpha1.Vessel
	if err := s.k8s.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: s.name(short)}, &v); err != nil {
		s.t.Fatal(err)
	}
	v.Spec.OwnerID = ownerID
	if err := s.k8s.Update(context.Background(), &v); err != nil {
		s.t.Fatal(err)
	}
}

// name is short within this test's own namespace of vessel names.
func (s *splitsTest) name(short string) string { return short + "-" + s.run }

// track makes the vessels building tracked work.
func (s *splitsTest) track(short ...string) {
	for _, n := range short {
		moduletest.TrackWork(s.t, s.pool, s.name(n), owner, n, func(context.Context, pgx.Tx, moduleapi.WorkEvent) error { return nil })
	}
}

// place puts child under parent as an approved split, tracking it.
func (s *splitsTest) place(parent, child string) {
	s.t.Helper()
	s.track(child)
	if _, err := s.pool.Exec(context.Background(), `WITH d AS (INSERT INTO splits.decompositions (vessel_name, status)
		VALUES ($1, 'approved') RETURNING id) INSERT INTO splits.proposed_subtasks (decomposition_id, goal, ordinal, vessel)
		SELECT id, $2, 0, $2 FROM d`, s.name(parent), s.name(child)); err != nil {
		s.t.Fatal(err)
	}
}

// propose parks goals as parent's pending split.
func (s *splitsTest) propose(parent string, subs ...Subtask) {
	s.t.Helper()
	if _, err := s.store.Record(context.Background(), s.name(parent), subs); err != nil {
		s.t.Fatal(err)
	}
}

// childSpawner names each child in order and tracks it, as core's spawner and outbox do; a
// goal starting "refuse" is refused like an agent no pod could boot.
type childSpawner struct {
	s    *splitsTest
	n    int
	reqs []moduleapi.SpawnRequest
}

func (c *childSpawner) Prepare(_ context.Context, req moduleapi.SpawnRequest) (moduleapi.SpawnPlan, error) {
	if strings.HasPrefix(req.Title, "refuse") {
		return nil, &moduleapi.SpawnError{Status: 400, Code: "bad_subtask", Message: "no pod boots that"}
	}
	return nil, nil
}

func (c *childSpawner) Spawn(ctx context.Context, req moduleapi.SpawnRequest,
	within func(ctx context.Context, tx pgx.Tx, s moduleapi.Spawned) error,
) (moduleapi.Spawned, error) {
	c.n++
	c.reqs = append(c.reqs, req)
	name := c.s.name(fmt.Sprintf("child%d", c.n))
	moduletest.TrackWork(c.s.t, c.s.pool, name, owner, req.Title, func(context.Context, pgx.Tx, moduleapi.WorkEvent) error { return nil })
	sp := moduleapi.Spawned{VesselName: name}
	return sp, pgx.BeginFunc(ctx, c.s.pool, func(tx pgx.Tx) error { return within(ctx, tx, sp) })
}

// parents reads where each child sits.
func (s *splitsTest) parents(short ...string) map[string]string {
	s.t.Helper()
	names := make([]string, len(short))
	for i, n := range short {
		names[i] = s.name(n)
	}
	p, err := s.store.Parents(context.Background(), names)
	if err != nil {
		s.t.Fatal(err)
	}
	return p
}
