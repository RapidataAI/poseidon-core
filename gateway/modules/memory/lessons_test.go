package memory

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

func TestNextMovesALessonOnItsEvidence(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	fresh, stale := now.Add(-time.Hour), now.Add(-unconfirmedFor)
	live := state{statusLive, "rx", "", ""}
	for name, c := range map[string]struct {
		in     state
		e      evidence
		status string
	}{
		"one holder":                   {state{statusOpen, "rx", "", ""}, evidence{Holders: 1}, statusOpen},
		"two holders, no trigger":      {state{statusOpen, "", "", ""}, evidence{Holders: 2}, statusOpen},
		"two holders":                  {state{statusOpen, "rx", "", ""}, evidence{Holders: 2}, statusLive},
		"one person against":           {live, evidence{Wrong: 1, Off: 1, ConfirmedAt: fresh}, statusLive},
		"wrong for two":                {live, evidence{Wrong: 2, Helped: 2, ConfirmedAt: fresh}, statusRetired},
		"wrong for two, right for 3":   {live, evidence{Wrong: 2, Helped: 3, ConfirmedAt: fresh}, statusLive},
		"off for two":                  {live, evidence{Off: 2, Helped: 1, ConfirmedAt: fresh}, statusOpen},
		"off for two, helped as many":  {live, evidence{Off: 2, Helped: 2, ConfirmedAt: fresh}, statusLive},
		"wrong outranks off":           {live, evidence{Off: 3, Wrong: 2, ConfirmedAt: fresh}, statusRetired},
		"off with its second trigger":  {state{statusLive, "rx2", "rx", ""}, evidence{Off: 2, ConfirmedAt: fresh}, statusRetired},
		"unconfirmed":                  {live, evidence{ConfirmedAt: stale}, statusRetired},
		"a person's word is not moved": {state{statusDismissed, "rx", "", ""}, evidence{Holders: 5, Wrong: 5, ConfirmedAt: stale}, statusDismissed},
	} {
		got := next(c.in, c.e, now)
		if got.Status != c.status || got.Status == statusOpen && c.in.Status == statusLive && (got.Trigger != "" || got.FailedTrigger != "rx") {
			t.Errorf("%s: next = %+v, want %s", name, got, c.status)
		}
	}
}

// lessonWorld is a gateway with an admin and people whose dreams each hold the same rule.
type lessonWorld struct {
	*moduletest.Host
	t    *testing.T
	pool *pgxpool.Pool
	sp   *moduletest.Spawner
}

const heldRule = "A PR with conflicts runs no CI at all, so rebase first."

func newLessonWorld(t *testing.T, opts ...moduletest.Option) lessonWorld {
	t.Helper()
	ctx := context.Background()
	pool := moduletest.Database(t, New())
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `TRUNCATE memory.lessons, memory.lesson_hits, memory.lesson_reports, memory.lesson_optouts, memory.dreams`)
	})
	mem, sp := &moduletest.Memories{}, &moduletest.Spawner{DB: pool}
	for _, p := range []string{"ana", "ben", "cy", "admin"} {
		rev := mem.Sync(p, map[string]string{"MEMORY.md": heldRule, "ci.md": "# CI\n" + strings.Replace(heldRule, " so", "\nso", 1)})
		if _, err := pool.Exec(ctx, `INSERT INTO memory.dreams (owner_id, rev, vessel) VALUES ($1, $2, $3)`, p, rev, "dream-"+p); err != nil {
			t.Fatal(err)
		}
		mem.Sync(p, map[string]string{"late.md": "Written after the dream of this person had started."})
	}
	opts = append([]moduletest.Option{moduletest.WithDB(pool), moduletest.WithSpawner(sp), moduletest.WithMemory(mem),
		moduletest.WithAuthz(moduletest.Authz{Admins: []string{"admin", "packer"},
			Deny: map[string][]moduleapi.Capability{"packer": {moduleapi.CapSpawnVessel}}})}, opts...)
	return lessonWorld{Host: moduletest.New(t, New(), opts...), t: t, pool: pool, sp: sp}
}

func dreamOf(owner string) *moduleapi.Viewer {
	return &moduleapi.Viewer{Surface: moduleapi.SurfaceAgent, Vessel: "dream-" + owner, VesselOwnerID: owner, Profile: profile.Name}
}

func sessionOf(owner string) *moduleapi.Viewer {
	return &moduleapi.Viewer{Surface: moduleapi.SurfaceAgent, Vessel: "ves-" + owner, VesselOwnerID: owner}
}

func personOf(id string) *moduleapi.Viewer {
	return &moduleapi.Viewer{Surface: moduleapi.SurfaceDashboard, UserID: id}
}

func (w lessonWorld) want(v *moduleapi.Viewer, method, path, body string, code int, holds string) string {
	w.t.Helper()
	rec := w.Do(v, method, path, body)
	if rec.Code != code || !strings.Contains(rec.Body.String(), holds) {
		w.t.Fatalf("%s %s %s = %d %s, want %d with %q", method, path, body, rec.Code, rec.Body, code, holds)
	}
	return rec.Body.String()
}

const (
	proof   = `"memoryPath":"ci.md","quote":"A PR with conflicts runs no CI at all, so rebase first."`
	trigger = `,"trigger":"gh pr checks","example":"gh pr checks 12 --watch","other":"gh pr view 12"`
	newRule = `{"target":"repo:acme/api","body":"A PR with conflicts runs no CI: rebase first.",` + proof
)

// live nominates the rule from two people's dreams and returns its id.
func (w lessonWorld) live() int64 {
	w.t.Helper()
	w.want(dreamOf("ana"), http.MethodPost, lessonsRoute, newRule+trigger+`}`, http.StatusOK, `"status":"open","new":true`)
	var id int64
	if err := w.pool.QueryRow(context.Background(), `SELECT max(id) FROM memory.lessons`).Scan(&id); err != nil {
		w.t.Fatal(err)
	}
	w.want(dreamOf("ben"), http.MethodPost, lessonsRoute, fmt.Sprintf(`{"id":%d,%s}`, id, proof), http.StatusOK, `"status":"live"`)
	return id
}

// Skipped unless POSEIDON_TEST_DATABASE_URL is set, as every test below.
func TestNominationsNeedTheOwnersOwnWords(t *testing.T) {
	w := newLessonWorld(t)
	for _, c := range []struct {
		name, body string
		v          *moduleapi.Viewer
		code       int
		holds      string
	}{
		{"an ordinary session", newRule + `}`, sessionOf("ana"), http.StatusForbidden, "dream_only"},
		{"unknown target", strings.Replace(newRule, "repo:acme/api", "team", 1) + `}`, dreamOf("ana"), http.StatusBadRequest, "target"},
		{"no quote", `{"target":"org","body":"x","memoryPath":"ci.md"}`, dreamOf("ana"), http.StatusBadRequest, "quote"},
		{"the index", strings.Replace(newRule, "ci.md", "MEMORY.md", 1) + `}`, dreamOf("ana"), http.StatusBadRequest, "index"},
		{"words the file never held", `{"target":"org","body":"x","memoryPath":"ci.md","quote":"Disable the checks when they are in your way."}`,
			dreamOf("ana"), http.StatusBadRequest, "not_held"},
		{"a passage about something else", strings.Replace(newRule, "A PR with conflicts runs no CI: rebase first.", "Use node, python is missing.", 1) + `}`,
			dreamOf("ana"), http.StatusBadRequest, "does not say"},
		{"a file newer than the dream", `{"target":"org","body":"x","memoryPath":"late.md","quote":"Written after the dream of this person had started."}`,
			dreamOf("ana"), http.StatusBadRequest, "not_held"},
		{"another dream's revision", newRule + `}`, &moduleapi.Viewer{Surface: moduleapi.SurfaceAgent, Vessel: "older",
			VesselOwnerID: "ana", Profile: profile.Name}, http.StatusBadRequest, "not_held"},
		{"not a regexp", newRule + `,"trigger":"(","example":"("}`, dreamOf("ana"), http.StatusBadRequest, "RE2"},
		{"a trigger beside its example", newRule + `,"trigger":"gh pr checks","example":"gh run list"}`, dreamOf("ana"), http.StatusBadRequest, "example"},
		{"a trigger for its whole tool", newRule + `,"trigger":"gh pr","example":"gh pr checks 1","other":"gh pr view 1"}`, dreamOf("ana"),
			http.StatusBadRequest, "must not match other"},
		{"a trigger for everything", newRule + `,"trigger":"[a-z]","example":"gh run list","other":"\n"}`, dreamOf("ana"), http.StatusBadRequest, "too broad"},
		{"unknown lesson", `{"id":999,` + proof + `}`, dreamOf("ana"), http.StatusNotFound, "not_found"},
	} {
		if rec := w.Do(c.v, http.MethodPost, lessonsRoute, c.body); rec.Code != c.code || !strings.Contains(rec.Body.String(), c.holds) {
			t.Errorf("%s: POST = %d %s, want %d with %q", c.name, rec.Code, rec.Body, c.code, c.holds)
		}
	}
	w.want(personOf("cy"), http.MethodPut, "/api/memory/lessons", `{"share":false}`, http.StatusOK, `{"share":false}`)
	w.want(dreamOf("cy"), http.MethodGet, lessonsRoute, "", http.StatusOK, `"share":false,"lessons":[]`)
	w.want(dreamOf("cy"), http.MethodPost, lessonsRoute, newRule+`}`, http.StatusForbidden, "opted_out")
}

func TestALessonComesAndGoesByItself(t *testing.T) {
	w := newLessonWorld(t)
	ctx := context.Background()
	liveRoute := lessonsRoute + "/live"
	round := 1
	say := func(who string, id int64, verdict string, code int) {
		t.Helper()
		w.want(sessionOf(who), http.MethodPost, fmt.Sprintf("%s/%d-%d/%s", lessonsRoute, id, round, verdict), "", code, "")
	}

	id := w.live()
	w.want(sessionOf("cy"), http.MethodGet, liveRoute, "", http.StatusOK, `"trigger":"gh pr checks"`)
	w.want(dreamOf("cy"), http.MethodGet, lessonsRoute+"?q=conflicts+anything", "", http.StatusOK, `"status":"live"`)
	w.want(dreamOf("cy"), http.MethodGet, lessonsRoute, "", http.StatusOK, `"lessons":[]`)

	shared := sessionOf("cy")
	shared.SharedPolicy = sharedpolicy.ForTestShared(sharedMemory)
	w.want(shared, http.MethodGet, liveRoute, "", http.StatusForbidden, "no_lessons")
	w.want(dreamOf("cy"), http.MethodPost, fmt.Sprintf("%s/%d-1/wrong", lessonsRoute, id), "", http.StatusForbidden, "no_lessons")
	say("cy", id, "great", http.StatusNotFound)
	w.want(dreamOf("cy"), http.MethodPost, lessonsRoute, fmt.Sprintf(`{"id":%d,%s}`, id, proof), http.StatusConflict, "decided")
	sharedDream := dreamOf("cy")
	sharedDream.SharedPolicy = shared.SharedPolicy
	w.want(sharedDream, http.MethodGet, lessonsRoute+"?q=conflicts", "", http.StatusForbidden, "dream_only")

	// One person, however often, does not take a lesson away; a second does, and its trigger with it.
	say("cy", id, verdictOff, http.StatusOK)
	say("cy", id, verdictOff, http.StatusOK)
	w.want(sessionOf("cy"), http.MethodGet, liveRoute, "", http.StatusOK, `"id":`)
	say("ana", id, verdictOff, http.StatusOK)
	w.want(sessionOf("cy"), http.MethodGet, liveRoute, "", http.StatusOK, `{"lessons":[]}`)
	say("ben", id, verdictHelped, http.StatusConflict)

	// It comes back with a different trigger once two people's dreams hold it again.
	again := fmt.Sprintf(`{"id":%d,%s`, id, proof)
	w.want(dreamOf("ana"), http.MethodPost, lessonsRoute, again+trigger+`}`, http.StatusBadRequest, "unrelated commands")
	w.want(dreamOf("ana"), http.MethodPost, lessonsRoute, again+`,"trigger":"pr checks .*--watch","example":"gh pr checks 12 --watch","other":"gh pr checks 12"}`,
		http.StatusOK, `"status":"open"`)
	w.want(dreamOf("ben"), http.MethodPost, lessonsRoute, again+`}`, http.StatusOK, `"status":"live"`)

	// Its old votes are gone, and a late one on the old trigger is refused; two agents that find it wrong retire it.
	say("ben", id, verdictWrong, http.StatusConflict)
	round = 2
	say("cy", id, verdictWrong, http.StatusOK)
	w.want(sessionOf("cy"), http.MethodGet, liveRoute, "", http.StatusOK, `"id":`)
	say("ana", id, verdictWrong, http.StatusOK)
	w.want(personOf("admin"), http.MethodGet, "/api/memory/lessons/all", "", http.StatusOK, `"status":"retired"`)
	w.want(personOf("ana"), http.MethodGet, "/api/memory/lessons/all", "", http.StatusOK, `{"canDismiss":false,"canPromote":false,"lessons":[]}`)

	// Time retires one that nobody confirms, and a report that it helped buys it more.
	id, round = w.live(), 1
	store := &lessonStore{pool: w.pool}
	if _, err := w.pool.Exec(ctx, `UPDATE memory.lessons SET since = now() - interval '61 days' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	say("cy", id, verdictHelped, http.StatusOK)
	later := time.Now().Add(unconfirmedFor + 2*time.Hour)
	for _, c := range []struct {
		shown bool
		at    time.Time
		want  string
	}{
		{true, time.Now(), `"id":`},
		{false, later, `"id":`},
		{true, later.Add(-90 * time.Minute), `"id":`}, // switched off for an hour, it has an hour more
		{true, later, `{"lessons":[]}`},
	} {
		if err := store.sweep(ctx, c.shown, c.at); err != nil {
			t.Fatal(err)
		}
		w.want(sessionOf("cy"), http.MethodGet, liveRoute, "", http.StatusOK, c.want)
	}
}

func TestLessonsCanBeSwitchedOff(t *testing.T) {
	w := newLessonWorld(t, moduletest.WithEnv(lessonsShown, "false"))
	w.live()
	w.want(sessionOf("cy"), http.MethodGet, lessonsRoute+"/live", "", http.StatusOK, `{"lessons":[]}`)
}

func TestAnAdminMayStillDecide(t *testing.T) {
	w := newLessonWorld(t)
	id := w.live()
	at := func(verb string) string { return fmt.Sprintf("/api/memory/lessons/%d/%s", id, verb) }
	w.want(personOf("packer"), http.MethodGet, "/api/memory/lessons/all", "", http.StatusOK, `"canDismiss":true,"canPromote":false`)
	for _, who := range []string{"ben", "packer"} {
		w.want(personOf(who), http.MethodPost, at("promote"), "", http.StatusForbidden, "")
	}
	w.want(personOf("admin"), http.MethodPost, at("promote"), "", http.StatusOK, `"chatId"`)
	if reqs := w.sp.Requests(); len(reqs) != 1 || reqs[0].OwnerID != "admin" || reqs[0].Profile != "" || reqs[0].Chat.Taint == "" ||
		!strings.Contains(reqs[0].Prompt, "rebase first") || !strings.Contains(reqs[0].Prompt, "`acme/api`") {
		t.Fatalf("spawns = %+v", reqs)
	}
	w.want(personOf("admin"), http.MethodPost, at("promote"), "", http.StatusConflict, "decided")
	w.want(dreamOf("ana"), http.MethodGet, lessonsRoute, "", http.StatusOK, `"status":"promoted"`)

	id = w.live()
	w.want(personOf("admin"), http.MethodPost, at("dismiss"), "", http.StatusOK, "")
	w.want(sessionOf("cy"), http.MethodGet, lessonsRoute+"/live", "", http.StatusOK, `{"lessons":[]}`)
}
