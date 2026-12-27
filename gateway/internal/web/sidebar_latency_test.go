package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
)

// The sidebar's server path stays under 300 ms p95 for a large user (~3k own chats, ~700 nested,
// ~2.9k done, ~3.3k PRs, ~90 shared), against a 1,500-vessel namespace.
// Off unless POSEIDON_TEST_SIDEBAR_LATENCY=1: it seeds that dataset and polls 60 times.
// latencyGate switches the test on; a test-only switch, so no binary reads it.
const latencyGate = "POSEIDON_TEST_SIDEBAR_LATENCY"

func TestSidebarLatencyLargestUser(t *testing.T) {
	if os.Getenv(latencyGate) != "1" {
		t.Skip(latencyGate + "=1 runs the sidebar latency gate")
	}
	ctx := t.Context()
	database := dbtest.OpenDB(t)
	store := chatstore.New(database)
	run := fmt.Sprint(time.Now().UnixNano())
	me := "latency-" + run + "@example.com"
	meID, err := store.EnsureUser(ctx, me, "Me")
	if err != nil {
		t.Fatal(err)
	}
	otherID, err := store.EnsureUser(ctx, "latency-other-"+run+"@example.com", "Other")
	if err != nil {
		t.Fatal(err)
	}
	seed := []string{
		// 3,108 own chats on their own vessels, newest first; every fourth of the last 2,896 nested.
		`INSERT INTO chats (id, author_id, source, external_key, title, vessel, created_at, last_message_at, completed_at, preview)
		 SELECT 'lat' || $3 || '-' || g, $1, 'dashboard', 'ves-lat' || $3 || '-' || g, 'chat ' || g, 'ves-lat' || $3 || '-' || g,
		   now() - g * interval '2 hours', now() - g * interval '2 hours',
		   CASE WHEN g > 219 THEN now() - g * interval '2 hours' END, 'first message ' || g
		 FROM generate_series(1, 3108) g`,
		`UPDATE chats SET parent_chat_id = 'lat' || $3 || '-' || (split_part(id, '-', 2)::int - 1)
		 WHERE id LIKE 'lat' || $3 || '-%' AND split_part(id, '-', 2)::int % 4 = 0 AND split_part(id, '-', 2)::int > 212`,
		`INSERT INTO vessels (name, owner_id, work_state)
		 SELECT 'ves-lat' || $3 || '-' || g, $1, CASE WHEN g % 2 = 0 THEN 'building' END FROM generate_series(1, 3108) g`,
		`INSERT INTO prs (vessel, repo, number, state, draft)
		 SELECT 'ves-lat' || $3 || '-' || (g % 3108 + 1), 'acme/repo' || (g % 7), g,
		   CASE WHEN g % 10 = 0 THEN 'open' WHEN g % 10 = 1 THEN 'closed' ELSE 'merged' END, g % 23 = 0
		 FROM generate_series(1, 3262) g`,
		// 89 chats someone else shared with them, view-only.
		`INSERT INTO chats (id, author_id, source, external_key, title, vessel, created_at, last_message_at)
		 SELECT 'lat' || $3 || '-s' || g, $2, 'dashboard', 'ves-lat' || $3 || '-s' || g, 'shared ' || g,
		   'ves-lat' || $3 || '-s' || g, now() - g * interval '5 hours', now() - g * interval '5 hours'
		 FROM generate_series(1, 89) g`,
		`INSERT INTO chat_members (chat_id, user_id, share_role, shared_by, shared_at)
		 SELECT 'lat' || $3 || '-s' || g, $1, 'viewer', $2, now() FROM generate_series(1, 89) g`,
	}
	fill := strings.NewReplacer("$1", "'"+meID+"'::uuid", "$2", "'"+otherID+"'::uuid", "$3", "'"+run+"'")
	for _, q := range seed {
		if _, err := database.Pool.Exec(ctx, fill.Replace(q)); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	// A namespace of 1,500 Vessel CRs, 300 of them the newest chats' hosts, a tenth of those running.
	var objs []client.Object
	for i := 1; i <= 1500; i++ {
		name, owner := fmt.Sprintf("ves-other-%s-%d", run, i), otherID
		if i <= 300 {
			name, owner = fmt.Sprintf("ves-lat%s-%d", run, i), meID
		}
		phase := poseidonv1alpha1.VesselPhase("Sleeping")
		if i%10 == 0 {
			phase = "Running"
		}
		objs = append(objs, &poseidonv1alpha1.Vessel{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "poseidon"},
			Spec:       poseidonv1alpha1.VesselSpec{OwnerID: owner, OwnerEmail: me},
			Status:     poseidonv1alpha1.VesselStatus{Phase: phase},
		})
	}
	// A typical org layer pages Open, Earlier and Done by 200.
	const orgRules = "section open \"Open\"\n  when not done and touched within 7d\n  page 200\n" +
		"section earlier \"Earlier\"\n  else\n  fold\n  page 200\n" +
		"section done \"Done\"\n  when done\n  group week(touched)\n  fold\n  page 200\n"
	h, _ := newWebTest(t, withoutCoreSeams(), withObjects(objs...), withConfig(func(c *Config) { c.SidebarOrgRules = orgRules }))
	withChatStore(h, store)

	for _, tc := range []struct{ name, query string }{
		{"first page, folded sections closed", "tab=all&tz=Europe/Zurich"},
		{"Done, Snoozed and old asks open", "tab=all&tz=Europe/Zurich&open=done,snoozed,stale-asks"},
		{"show more raised to the cap, folded sections open", "tab=all&tz=Europe/Zurich&rows=done:2000,earlier:2000,open:2000&open=done,earlier,stale-asks&locate=lat" + run + "-3000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var took []time.Duration
			var size int
			for range 60 {
				rr := httptest.NewRecorder()
				start := time.Now()
				h.HandleSidebar(rr, authed(httptest.NewRequest(http.MethodGet, "/api/sidebar?"+tc.query, nil), "latency", me))
				took = append(took, time.Since(start))
				if rr.Code != http.StatusOK {
					t.Fatalf("status %d: %s", rr.Code, rr.Body)
				}
				size = rr.Body.Len()
			}
			slices.Sort(took)
			p50, p95 := took[len(took)/2], took[len(took)*95/100]
			t.Logf("p50 %v p95 %v max %v, %d KiB", p50, p95, took[len(took)-1], size>>10)
			if p95 > 300*time.Millisecond {
				t.Errorf("p95 %v is over 300 ms", p95)
			}
		})
	}
}
