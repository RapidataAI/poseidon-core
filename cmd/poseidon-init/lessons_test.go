package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/usermemory"
)

func TestLessonsShowBesideTheCommandsTheyAreAbout(t *testing.T) {
	data := t.TempDir()
	t.Setenv("DATA_DIR", data)
	t.Setenv("POSEIDON_VESSEL_PROFILE", "")
	ws := filepath.Join(data, "workspace")
	for repo, origin := range map[string]string{"api": "https://git.example/Acme/api.git", "fork": "git@git.example:other/api"} {
		dir := filepath.Join(ws, repo)
		if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
			t.Fatalf("git init: %v %s", err, out)
		}
		if out, err := exec.Command("git", "-C", dir, "remote", "add", "origin", origin).CombinedOutput(); err != nil {
			t.Fatalf("git remote: %v %s", err, out)
		}
	}
	put(t, lessonsFile(), `[{"id":1,"round":2,"target":"org","body":"Array trap","trigger":"ch\\b.*\\bhas\\("},
		{"id":2,"target":"repo:acme/api","body":"Sign off","trigger":"git commit"},
		{"id":3,"target":"org","body":"never","trigger":""},{"id":4,"target":"org","body":"broken","trigger":"("},
		{"id":5,"target":"org","body":"a","trigger":"many"},{"id":6,"target":"org","body":"b","trigger":"many"},
		{"id":7,"target":"org","body":"c","trigger":"many"},{"id":8,"target":"org","body":"d","trigger":"many"},
		{"id":9,"target":"org","body":"e","trigger":"many"},{"id":10,"target":"org","body":"f","trigger":"many"}]`)
	for _, tc := range []struct {
		name, cmd, session, want string // want: the ids shown
	}{
		{"a match", `ch "select has(kinds, 'Click')"`, "s1", "1"},
		{"once a session", `ch "select has(kinds, 'View')"`, "s1", ""},
		{"a new session hears it again, on several lines", "ch \"select\n has(kinds, 'View')\"", "s2", "1"},
		{"no match, no trigger, a broken one", "ls", "s1", ""},
		{"a repo's own lesson", "cd api && git commit -m x", "s1", "2"},
		{"a repo's lesson, by its name", "git commit; gh api repos/acme/api/pulls", "s3", "2"},
		{"a repo whose name only starts like it", "git commit; gh pr view -R acme/api-docs", "s4", ""},
		{"a namesake of the repo", "cd fork && git commit -m x", "s2", ""},
		{"two a command", "many", "s5", "5 6"},
		{"two more", "many", "s5", "7 8"},
		{"five a session", "many", "s5", "9"},
		{"and no more", "many", "s5", ""},
	} {
		got := lessonContext(tc.cmd, ws, tc.session)
		var ids []string
		for line := range strings.SplitSeq(got, "\n") {
			if rest, ok := strings.CutPrefix(line, "Lesson "); ok {
				id, _, _ := strings.Cut(rest, "-")
				ids = append(ids, id)
			}
		}
		if strings.Join(ids, " ") != tc.want {
			t.Errorf("%s: showed %q, want %q\n%s", tc.name, ids, tc.want, got)
		}
	}
	old := time.Now().Add(-lessonsUsable - time.Minute)
	if err := os.Chtimes(lessonsFile(), old, old); err != nil {
		t.Fatal(err)
	}
	if got := lessonContext("many", ws, "s4"); got != "" {
		t.Errorf("a stale copy still shows: %s", got)
	}
}

func TestLessonsAreFetchedOnceAWhile(t *testing.T) {
	code, asked := http.StatusOK, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		if r.URL.Path != usermemory.LessonsPath+"/live" || r.Header.Get("X-Poseidon-Vessel") != "ves-1" {
			t.Errorf("asked %s as %q", r.URL.Path, r.Header.Get("X-Poseidon-Vessel"))
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"lessons":[{"id":1,"target":"org","body":"b","trigger":"x"}]}`))
	}))
	defer srv.Close()
	t.Setenv("DATA_DIR", t.TempDir())
	t.Setenv("POSEIDON_GATEWAY_URL", srv.URL)
	t.Setenv("POSEIDON_AUTH_TOKEN", "tok")
	t.Setenv("POSEIDON_VESSEL_NAME", "ves-1")
	t.Setenv("POSEIDON_VESSEL_PROFILE", "")
	for _, tc := range []struct {
		name  string
		code  int
		age   time.Duration
		asks  int
		shows bool
	}{
		{"none yet", http.StatusOK, 0, 1, true},
		{"fresh", http.StatusOK, time.Minute, 0, true},
		{"due, but the gateway is down", http.StatusBadGateway, lessonsFresh + time.Minute, 1, true},
		{"due, and this vessel is now shared", http.StatusForbidden, lessonsFresh + time.Minute, 1, false},
		{"not asked again at once", http.StatusForbidden, 0, 0, false},
	} {
		code, asked = tc.code, 0
		if tc.age > 0 {
			at := time.Now().Add(-tc.age)
			if err := os.Chtimes(lessonsFile(), at, at); err != nil {
				t.Fatal(err)
			}
		}
		_ = refreshLessons(srv.Client())
		if got := lessonContext("x", "", "s-"+strings.ReplaceAll(tc.name, " ", "-")[:4]+tc.name[len(tc.name)-3:]) != ""; asked != tc.asks || got != tc.shows {
			t.Errorf("%s: asked %d times and shows %v, want %d and %v", tc.name, asked, got, tc.asks, tc.shows)
		}
	}
}
