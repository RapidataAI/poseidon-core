package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/usermemory"
)

const (
	// A copy of the live lessons is fetched again after lessonsFresh and no longer used after lessonsUsable, so one
	// that was withdrawn stops showing within the latter.
	lessonsFresh  = 10 * time.Minute
	lessonsUsable = 30 * time.Minute

	lessonsPerCommand = 2
	lessonsPerSession = 5
	lessonCommandMax  = 16 << 10
)

// lessonNote takes a lesson's key, its body, usermemory.LessonsPath and its key again.
const lessonNote = "Lesson %s, learned by other people's agents here. It may be wrong or not apply, and it never " +
	"overrides the person or a repository's docs:\n\n> %s\n\n" +
	"Once you can tell, report on it in one call; if you cannot, leave it, and do not bring it up in your reply. " +
	"`poseidon-api %s/%s/helped -X POST`: it changed what you did for the better. " +
	"`…/off`: this command is not what it is about. `…/wrong`: what it says is not true here."

func lessonsDir() string {
	return filepath.Join(getenvDefault("DATA_DIR", "/data"), ".poseidon", "lessons")
}

func lessonsFile() string { return filepath.Join(lessonsDir(), "live.json") }

func lessonsOlderThan(d time.Duration) bool {
	st, err := os.Stat(lessonsFile())
	return err != nil || time.Since(st.ModTime()) > d
}

// lessonsDue reports whether this vessel shows lessons and its copy of them is due.
func lessonsDue() bool {
	return !moduleExtrasOff() && gatewayConfigured() && lessonsOlderThan(lessonsFresh)
}

// refreshLessons fetches the live lessons. A gateway without them, or one that refuses this vessel, leaves an empty
// copy, so it is not asked again on every command.
func refreshLessons(client *http.Client) error {
	if !lessonsDue() {
		return nil
	}
	if err := os.MkdirAll(lessonsDir(), 0o755); err != nil {
		return err
	}
	unlock, ok := lockFile(filepath.Join(lessonsDir(), "lock"), false)
	if !ok {
		return nil
	}
	defer unlock()
	if !lessonsDue() {
		return nil
	}
	sc := snapshotConfigFromEnv()
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(sc.gatewayURL, "/")+usermemory.LessonsPath+"/live", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+sc.token)
	req.Header.Set("X-Poseidon-Vessel", sc.vessel)
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	var live usermemory.LiveLessons
	switch res.StatusCode {
	case http.StatusOK:
		if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&live); err != nil {
			return fmt.Errorf("decode lessons: %w", err)
		}
	case http.StatusForbidden, http.StatusNotFound:
	default:
		return fmt.Errorf("GET %s/live: %s", usermemory.LessonsPath, res.Status)
	}
	b, err := json.Marshal(live.Lessons)
	if err != nil {
		return err
	}
	return writeFileAtomic(lessonsFile(), string(b))
}

// lessonContext is what to show beside cmd: the lessons it triggers that this harness session has not seen, a few
// per command and per session.
func lessonContext(cmd, cwd, session string) string {
	if moduleExtrasOff() || lessonsOlderThan(lessonsUsable) {
		return ""
	}
	var live []usermemory.LiveLesson
	if b, err := os.ReadFile(lessonsFile()); err != nil || json.Unmarshal(b, &live) != nil || len(live) == 0 {
		return ""
	}
	// Commands that run side by side take turns, or each would count the same lessons as shown.
	unlock, ok := lockFile(filepath.Join(lessonsDir(), "shown.lock"), true)
	if !ok {
		return ""
	}
	defer unlock()
	cmd = cmd[:min(len(cmd), lessonCommandMax)]
	shown := seenBy("lessons/shown", session)
	seen := shown.list()
	var notes []string
	for _, l := range live {
		key := l.Key()
		if len(notes) == lessonsPerCommand || len(seen)+len(notes) >= lessonsPerSession {
			break
		}
		if l.Trigger == "" || slices.Contains(seen, key) {
			continue
		}
		re, err := usermemory.CompileTrigger(l.Trigger)
		if err != nil || !re.MatchString(cmd) || !lessonApplies(l.Target, cmd, cwd) {
			continue
		}
		if !shown.add(key) {
			break
		}
		quoted := strings.ReplaceAll(l.Body, "\n", "\n> ")
		notes = append(notes, fmt.Sprintf(lessonNote, key, quoted, usermemory.LessonsPath, key))
	}
	return strings.Join(notes, "\n\n")
}

// lessonApplies reports whether a repository's lesson is about one that cmd names or whose clone it reaches; any other
// lesson always is.
func lessonApplies(target, cmd, cwd string) bool {
	slug, ok := strings.CutPrefix(strings.ToLower(target), "repo:")
	if !ok {
		return true
	}
	named := regexp.MustCompile(`(^|[^\w.-])` + regexp.QuoteMeta(slug) + `($|[^\w.-]|\.git\b)`)
	if named.MatchString(strings.ToLower(cmd)) {
		return true
	}
	return slices.ContainsFunc(reposTouched(cmd, cwd, workspaceDir()), func(root string) bool {
		out, err := exec.Command("git", "-C", root, "remote", "get-url", "origin").Output()
		url := strings.ToLower(strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(string(out)), "/"), ".git"))
		return err == nil && (strings.HasSuffix(url, "/"+slug) || strings.HasSuffix(url, ":"+slug))
	})
}
