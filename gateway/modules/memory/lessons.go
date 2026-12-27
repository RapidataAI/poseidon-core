package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/RapidataAI/poseidon-core/gateway/modules/memory/sqlc"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/secretscrub"
	"github.com/RapidataAI/poseidon-core/pkg/usermemory"
)

const (
	lessonsRoute  = usermemory.LessonsPath
	maxLessonBody = 600
	maxTrigger    = 200
	minQuote      = 30
	// minSharedWords is how many words a quote and the lesson it proves have in common at the least.
	minSharedWords = 3
	lessonSource   = "memory-lesson"
)

var (
	targetPattern = regexp.MustCompile(`^(org|repo:[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)$`)
	errDecided    = errors.New("lesson already decided")
	// errOtherRule is a quote that is about something else than the lesson.
	errOtherRule = errors.New("quote does not say what the lesson says: quote the passage that holds this very rule")
	// errSameTrigger is a nomination bringing back the trigger that failed.
	errSameTrigger = errors.New("that trigger was shown for unrelated commands: narrow it, or leave it out")
)

type lessonStore struct{ pool *pgxpool.Pool }

// lesson is one row of GET /agent/memory/lessons; who holds it never leaves the gateway.
type lesson struct {
	ID            int64  `json:"id"`
	Target        string `json:"target"`
	Body          string `json:"body"`
	Status        string `json:"status"`
	Trigger       string `json:"trigger,omitempty"`
	FailedTrigger string `json:"failedTrigger,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

type lessonList struct {
	Share   bool     `json:"share"`
	Lessons []lesson `json:"lessons"`
}

// nomination is POST /agent/memory/lessons: a hit on lesson ID, or a new lesson when ID is 0. Quote is the passage of
// the owner's own memory that holds it; Trigger, for a lesson without one, matches Example and not Other.
type nomination struct {
	ID         int64  `json:"id,omitempty"`
	Target     string `json:"target,omitempty"`
	Body       string `json:"body,omitempty"`
	MemoryPath string `json:"memoryPath"`
	Quote      string `json:"quote"`
	Trigger    string `json:"trigger,omitempty"`
	Example    string `json:"example,omitempty"`
	Other      string `json:"other,omitempty"`
}

type nominated struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
	New    bool   `json:"new"`
}

// list is owner's own lessons, or with q the ones closest to it whoever holds them.
func (s *lessonStore) list(ctx context.Context, owner, q string) ([]lesson, error) {
	out := []lesson{}
	if q != "" {
		rows, err := sqlc.New(s.pool).SearchLessons(ctx, q)
		for _, r := range rows {
			out = append(out, lesson(r))
		}
		return out, err
	}
	rows, err := sqlc.New(s.pool).OwnLessons(ctx, owner)
	for _, r := range rows {
		out = append(out, lesson(r))
	}
	return out, err
}

func (s *lessonStore) optedOut(ctx context.Context, owner string) (bool, error) {
	return sqlc.New(s.pool).OptedOut(ctx, owner)
}

func (s *lessonStore) setShare(ctx context.Context, owner string, share bool) error {
	if share {
		return sqlc.New(s.pool).OptIn(ctx, owner)
	}
	return sqlc.New(s.pool).OptOut(ctx, owner)
}

// nominate records owner holding n, creating the lesson when n names none and giving it a trigger when it has none.
func (s *lessonStore) nominate(ctx context.Context, owner string, n nomination) (nominated, error) {
	var out nominated
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := sqlc.New(tx)
		out = nominated{ID: n.ID}
		if n.ID == 0 {
			id, err := q.CreateLesson(ctx, sqlc.CreateLessonParams{Target: n.Target, Body: n.Body})
			if err != nil {
				return err
			}
			out = nominated{ID: id, New: true}
		}
		l, err := q.LockLesson(ctx, out.ID)
		if err != nil {
			return err
		}
		if l.Status != statusOpen {
			return errDecided
		}
		words, err := q.SharedWords(ctx, sqlc.SharedWordsParams{ID: l.ID, Quote: n.Quote})
		if err != nil {
			return err
		}
		if words < minSharedWords {
			return errOtherRule
		}
		if l.Trigger == "" && n.Trigger != "" {
			if l.FailedTrigger == n.Trigger {
				return errSameTrigger
			}
			err := q.SetLessonTrigger(ctx, sqlc.SetLessonTriggerParams{ID: l.ID, Trigger: n.Trigger})
			if err != nil {
				return err
			}
			l.Trigger, l.Reason = n.Trigger, ""
		}
		err = q.AddLessonHit(ctx, sqlc.AddLessonHitParams{LessonID: l.ID, OwnerID: owner, MemoryPath: n.MemoryPath})
		if err != nil {
			return err
		}
		out.Status, err = settle(ctx, q, l, time.Now())
		return err
	})
	return out, err
}

// report records what owner's agent said of the lesson live under key; pgx.ErrNoRows when none is.
func (s *lessonStore) report(ctx context.Context, owner, key, verdict string) error {
	idText, _, _ := strings.Cut(key, "-")
	id, err := strconv.ParseInt(idText, 10, 64)
	if err != nil {
		return pgx.ErrNoRows
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := sqlc.New(tx)
		l, err := q.LockLesson(ctx, id)
		if err != nil {
			return err
		}
		if l.Status != statusLive || (usermemory.LiveLesson{ID: l.ID, Round: l.Round}).Key() != key {
			return pgx.ErrNoRows
		}
		err = q.PutLessonReport(ctx, sqlc.PutLessonReportParams{LessonID: id, OwnerID: owner, Verdict: verdict})
		if err != nil {
			return err
		}
		if verdict == verdictHelped {
			if err := q.ConfirmLesson(ctx, id); err != nil {
				return err
			}
		}
		_, err = settle(ctx, q, l, time.Now())
		return err
	})
}

// sweep settles every live lesson, for the ones only time moves; while none is shown, their clock stands still.
func (s *lessonStore) sweep(ctx context.Context, shown bool, now time.Time) error {
	if !shown {
		return sqlc.New(s.pool).PauseLiveLessons(ctx, every.Seconds())
	}
	ids, err := sqlc.New(s.pool).LiveLessonIDs(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			q := sqlc.New(tx)
			l, err := q.LockLesson(ctx, id)
			if err != nil {
				return err
			}
			_, err = settle(ctx, q, l, now)
			return err
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	return nil
}

// settle moves l, locked by the caller, where its evidence says and returns its status.
func settle(ctx context.Context, q *sqlc.Queries, l sqlc.LockLessonRow, now time.Time) (string, error) {
	e, err := q.LessonEvidence(ctx, l.ID)
	if err != nil {
		return "", err
	}
	was := state{l.Status, l.Trigger, l.FailedTrigger, l.Reason}
	is := next(was, evidence{Holders: e.Holders, Helped: e.Helped, Off: e.Off, Wrong: e.Wrong,
		ConfirmedAt: e.ConfirmedAt.Time}, now)
	if is == was {
		return is.Status, nil
	}
	return is.Status, q.MoveLesson(ctx,
		sqlc.MoveLessonParams{ID: l.ID, Status: is.Status, Trigger: is.Trigger, FailedTrigger: is.FailedTrigger,
			Reason: is.Reason})
}

// lessonsAgent serves /agent/memory/lessons to a dream and to nobody else, so that what one person's agents learned
// reaches another's only once it is live: GET lists its owner's lessons, or with ?q= the closest of everyone's; POST
// nominates one.
type lessonsAgent struct {
	store  *lessonStore
	memory moduleapi.MemoryPoint
	log    *slog.Logger
}

func (a *lessonsAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v, _ := moduleapi.ViewerFromContext(r.Context())
	owner := v.VesselOwnerID
	switch {
	case owner == "":
		moduleapi.WriteError(w, http.StatusConflict, "no_owner", "this vessel works for nobody")
		return
	case v.Profile != profile.Name || v.SharedPolicy.Shared():
		moduleapi.WriteError(w, http.StatusForbidden, "dream_only", "only a memory dream reads and nominates lessons")
		return
	}
	ctx := r.Context()
	out, err := a.store.optedOut(ctx, owner)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	switch r.Method {
	case http.MethodGet:
		if out {
			moduleapi.WriteJSON(w, lessonList{Lessons: []lesson{}})
			return
		}
		ls, err := a.store.list(ctx, owner, r.URL.Query().Get("q"))
		if err != nil {
			a.fail(w, r, err)
			return
		}
		moduleapi.WriteJSON(w, lessonList{Share: true, Lessons: ls})
	case http.MethodPost:
		if out {
			moduleapi.WriteError(w, http.StatusForbidden, "opted_out", "your owner shares no lessons: nominate nothing")
			return
		}
		var n nomination
		if err := moduleapi.DecodeJSON(r, &n); err != nil {
			moduleapi.WriteError(w, http.StatusBadRequest, "invalid",
				"want JSON {memoryPath, quote} with {id} or {target, body}, and for a trigger {trigger, example, other}")
			return
		}
		if msg := n.check(); msg != "" {
			moduleapi.WriteError(w, http.StatusBadRequest, "invalid", msg)
			return
		}
		held, err := a.holds(ctx, v, n)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		if !held {
			moduleapi.WriteError(w, http.StatusBadRequest, "not_held",
				"quote is not in "+n.MemoryPath+" as this dream first read it: copy a passage of that file word for word")
			return
		}
		res, err := a.store.nominate(ctx, owner, n)
		if errors.Is(err, pgx.ErrNoRows) {
			moduleapi.WriteError(w, http.StatusNotFound, "not_found", "no such lesson: GET "+lessonsRoute+" again")
			return
		}
		if errors.Is(err, errDecided) {
			moduleapi.WriteError(w, http.StatusConflict, "decided", "only an open lesson takes nominations: leave this one")
			return
		}
		if errors.Is(err, errSameTrigger) || errors.Is(err, errOtherRule) {
			moduleapi.WriteError(w, http.StatusBadRequest, "invalid", err.Error())
			return
		}
		if err != nil {
			a.fail(w, r, err)
			return
		}
		moduleapi.WriteJSON(w, res)
	default:
		moduleapi.WriteError(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET or POST")
	}
}

// holds reports whether the memory of dream v's owner held n's quote when that dream started, before it read anyone
// else's lessons.
func (a *lessonsAgent) holds(ctx context.Context, v moduleapi.Viewer, n nomination) (bool, error) {
	rev, err := sqlc.New(a.store.pool).DreamRev(ctx, sqlc.DreamRevParams{OwnerID: v.VesselOwnerID, Vessel: v.Vessel})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	files, err := a.memory.ReadAt(ctx, v.VesselOwnerID, rev)
	if errors.Is(err, moduleapi.ErrMemoryNoRevision) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, f := range files {
		if f.Path == n.MemoryPath {
			return strings.Contains(oneSpaced(f.Body), oneSpaced(n.Quote)), nil
		}
	}
	return false, nil
}

func oneSpaced(s string) string { return strings.Join(strings.Fields(s), " ") }

// everydayCommands are in every session: a lesson may be about one of them, never about several.
var everydayCommands = []string{"ls -la", "cd repo && ls", "pwd", "cat README.md", "git status", "git diff",
	"git log --oneline",
	"grep -rn foo src", "rg foo", "find . -name x", "sed -n 1,20p a.txt", "head -5 a.txt", "echo done", "mkdir -p out",
	"python3 a.py", "node a.js", "npm test", "go test ./...", "make build", "curl -s https://example.com", "jq . a.json"}

// check cleans n in place and says what is wrong with it, "" when nothing is.
func (n *nomination) check() string {
	n.MemoryPath, n.Trigger = strings.TrimSpace(n.MemoryPath), strings.TrimSpace(n.Trigger)
	switch {
	case !usermemory.ValidPath(n.MemoryPath) || n.MemoryPath == "MEMORY.md":
		return "memoryPath must name the memory file that holds the lesson, not the index"
	case len(oneSpaced(n.Quote)) < minQuote:
		return fmt.Sprintf("quote must be a passage of that file, at least %d bytes, word for word", minQuote)
	}
	if n.Trigger != "" {
		if msg := checkTrigger(n.Trigger, n.Example, n.Other); msg != "" {
			return msg
		}
	}
	if n.ID != 0 {
		return ""
	}
	n.Body = strings.TrimSpace(secretscrub.Text(n.Body))
	switch {
	case !targetPattern.MatchString(n.Target):
		return `target must be "org" or "repo:<owner>/<name>"`
	case n.Body == "":
		return "body must state the lesson"
	case len(n.Body) > maxLessonBody:
		return fmt.Sprintf("body must be at most %d bytes", maxLessonBody)
	}
	return ""
}

func checkTrigger(trigger, example, other string) string {
	if len(trigger) > maxTrigger {
		return fmt.Sprintf("trigger must be at most %d bytes", maxTrigger)
	}
	if secretscrub.Text(trigger) != trigger {
		return "trigger holds something that reads like a secret"
	}
	re, err := usermemory.CompileTrigger(trigger)
	if err != nil {
		return "trigger must be an RE2 regular expression: " + err.Error()
	}
	if example == "" || !re.MatchString(example) {
		return "trigger must match example, a shell command the lesson is about"
	}
	if other == "" || re.MatchString(other) {
		return "trigger must not match other, a command of the same tool that the lesson is not about"
	}
	everyday := slices.DeleteFunc(slices.Clone(everydayCommands), func(c string) bool { return !re.MatchString(c) })
	if len(everyday) > 1 {
		return "trigger is too broad: it matches `" + strings.Join(everyday, "`, `") + "`"
	}
	return ""
}

func (a *lessonsAgent) fail(w http.ResponseWriter, r *http.Request, err error) {
	a.log.ErrorContext(r.Context(), "memory: lessons request failed", "method", r.Method, "err", err)
	moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "could not read or write lessons")
}

// shownLessons is what a session is shown and says back: GET /agent/memory/lessons/live, which poseidon-init matches
// shell commands against, and POST /agent/memory/lessons/{key}/{helped|off|wrong}, the agent's report.
type shownLessons struct {
	store *lessonStore
	// shown is the off switch, read per request.
	shown func() bool
	log   *slog.Logger
}

// refused answers a session that takes no part: a shared vessel speaks for more people than its owner, a profiled one
// does one job.
func (s *shownLessons) refused(w http.ResponseWriter, v moduleapi.Viewer) bool {
	if v.VesselOwnerID != "" && v.Profile == "" && !v.SharedPolicy.Shared() {
		return false
	}
	moduleapi.WriteError(w, http.StatusForbidden, "no_lessons", "this session is shown no lessons and reports on none")
	return true
}

func (s *shownLessons) live(w http.ResponseWriter, r *http.Request) {
	v, _ := moduleapi.ViewerFromContext(r.Context())
	if s.refused(w, v) {
		return
	}
	out := usermemory.LiveLessons{Lessons: []usermemory.LiveLesson{}}
	if s.shown() {
		rows, err := sqlc.New(s.store.pool).ListLiveLessons(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		for _, l := range rows {
			out.Lessons = append(out.Lessons, usermemory.LiveLesson(l))
		}
	}
	moduleapi.WriteJSON(w, out)
}

func (s *shownLessons) report(w http.ResponseWriter, r *http.Request) {
	v, _ := moduleapi.ViewerFromContext(r.Context())
	if s.refused(w, v) {
		return
	}
	verdict := r.PathValue("verdict")
	if verdict != verdictHelped && verdict != verdictOff && verdict != verdictWrong {
		moduleapi.WriteError(w, http.StatusNotFound, "not_found", "want POST "+lessonsRoute+"/{key}/helped, /off or /wrong")
		return
	}
	switch err := s.store.report(r.Context(), v.VesselOwnerID, r.PathValue("key"), verdict); {
	case errors.Is(err, pgx.ErrNoRows):
		moduleapi.WriteError(w, http.StatusConflict, "not_live", "that lesson is no longer shown; nothing to report")
	case err != nil:
		s.fail(w, r, err)
	default:
		moduleapi.WriteJSON(w, map[string]bool{"ok": true})
	}
}

func (s *shownLessons) fail(w http.ResponseWriter, r *http.Request, err error) {
	s.log.ErrorContext(r.Context(), "memory: lessons request failed", "method", r.Method, "path", r.URL.Path, "err", err)
	moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "could not read or write lessons")
}

// describeNomination notes a nomination in the dream's own chat.
func describeNomination(c moduleapi.AgentCall) (string, moduleapi.ChatAction, bool) {
	var res nominated
	if c.Method != http.MethodPost || json.Unmarshal(c.Resp, &res) != nil || res.ID == 0 {
		return "", moduleapi.ChatAction{}, false
	}
	verb := "Held lesson"
	if res.New {
		verb = "Nominated lesson"
	}
	return fmt.Sprintf("%s %d for the org", verb, res.ID), moduleapi.ChatAction{Kind: ID + ".lesson"}, true
}

// lessonsSettings serves /api/memory/lessons: GET and PUT {share} are the caller's own choice; GET …/all is how the
// org's lessons are doing; POST …/{id}/promote or /dismiss is an admin deciding one, which none has to.
type lessonsSettings struct {
	store   *lessonStore
	authz   moduleapi.Authz
	spawner moduleapi.Spawner
	log     *slog.Logger
}

type sharing struct {
	Share bool `json:"share"`
}

type promoted struct {
	ID     int64  `json:"id"`
	Vessel string `json:"vessel,omitempty"`
	ChatID string `json:"chatId,omitempty"`
}

func (s *lessonsSettings) register(r moduleapi.Router) {
	r.HandleFunc("/api/memory/lessons", s.serveSharing)
	r.HandleFunc("/api/memory/lessons/all", s.serveAll)
	r.HandleFunc("/api/memory/lessons/", s.serveDecision)
}

// standing is a lesson as Settings lists it: its status and the people behind it, as counts.
type standing struct {
	lesson
	Since   time.Time `json:"since"`
	Holders int64     `json:"holders"`
	Helped  int64     `json:"helped"`
	Off     int64     `json:"off"`
	Wrong   int64     `json:"wrong"`
}

type standings struct {
	CanDismiss bool       `json:"canDismiss"`
	CanPromote bool       `json:"canPromote"`
	Lessons    []standing `json:"lessons"`
}

// serveAll lists the live lessons to everyone, and every other one to who manages the org pack.
func (s *lessonsSettings) serveAll(w http.ResponseWriter, r *http.Request) {
	v, _ := moduleapi.ViewerFromContext(r.Context())
	if v.UserID == "" {
		moduleapi.WriteError(w, http.StatusUnauthorized, "unauthenticated", "sign in to see lessons")
		return
	}
	if r.Method != http.MethodGet {
		moduleapi.WriteError(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET")
		return
	}
	ctx := r.Context()
	manages := s.authz.Can(ctx, v.UserID, moduleapi.PermManageOrgPack)
	out := standings{CanDismiss: manages, CanPromote: manages && s.authz.Can(ctx, v.UserID, moduleapi.CapSpawnVessel),
		Lessons: []standing{}}
	rows, err := sqlc.New(s.store.pool).LessonStandings(ctx, manages)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	for _, l := range rows {
		out.Lessons = append(out.Lessons, standing{Since: l.Since.Time, Holders: l.Holders, Helped: l.Helped, Off: l.Off,
			Wrong: l.Wrong, lesson: lesson{ID: l.ID, Target: l.Target, Body: l.Body, Status: l.Status,
				Trigger: l.Trigger, Reason: l.Reason}})
	}
	moduleapi.WriteJSON(w, out)
}

func (s *lessonsSettings) serveSharing(w http.ResponseWriter, r *http.Request) {
	v, _ := moduleapi.ViewerFromContext(r.Context())
	if v.UserID == "" {
		moduleapi.WriteError(w, http.StatusUnauthorized, "unauthenticated", "sign in to change your settings")
		return
	}
	ctx := r.Context()
	switch r.Method {
	case http.MethodGet:
	case http.MethodPut:
		var in sharing
		if err := moduleapi.DecodeJSON(r, &in); err != nil {
			moduleapi.WriteError(w, http.StatusBadRequest, "bad_request", "want JSON {share}")
			return
		}
		if err := s.store.setShare(ctx, v.UserID, in.Share); err != nil {
			s.fail(w, r, err)
			return
		}
	default:
		moduleapi.WriteError(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET or PUT")
		return
	}
	out, err := s.store.optedOut(ctx, v.UserID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	moduleapi.WriteJSON(w, sharing{Share: !out})
}

func (s *lessonsSettings) serveDecision(w http.ResponseWriter, r *http.Request) {
	v, _ := moduleapi.ViewerFromContext(r.Context())
	if v.UserID == "" {
		moduleapi.WriteError(w, http.StatusUnauthorized, "unauthenticated", "sign in to decide a lesson")
		return
	}
	idText, verb, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/memory/lessons/"), "/")
	id, err := strconv.ParseInt(idText, 10, 64)
	if err != nil || r.Method != http.MethodPost || (verb != "promote" && verb != "dismiss") {
		moduleapi.WriteError(w, http.StatusNotFound, "not_found", "want POST /api/memory/lessons/{id}/promote or /dismiss")
		return
	}
	ctx := r.Context()
	if !s.authz.Can(ctx, v.UserID, moduleapi.PermManageOrgPack) {
		moduleapi.WriteError(w, http.StatusForbidden, "forbidden", "only people who manage the org pack decide what goes in")
		return
	}
	if verb == "promote" && !s.authz.Can(ctx, v.UserID, moduleapi.CapSpawnVessel) {
		moduleapi.WritePermissionDenied(w, moduleapi.CapSpawnVessel) // promoting starts a vessel
		return
	}
	var res promoted
	if verb == "dismiss" {
		_, err = sqlc.New(s.store.pool).DecideLesson(ctx,
			sqlc.DecideLessonParams{ID: id, Status: statusDismissed, DecidedBy: &v.UserID,
				FromStatus: []string{statusOpen, statusLive, statusRetired}})
		res = promoted{ID: id}
	} else {
		res, err = s.promote(ctx, v.UserID, id)
	}
	switch {
	case errors.Is(err, pgx.ErrNoRows), errors.Is(err, errDecided):
		moduleapi.WriteError(w, http.StatusConflict, "decided", "that lesson is gone or already decided")
	case errors.Is(err, moduleapi.ErrMaintenance):
		moduleapi.WriteError(w, http.StatusServiceUnavailable, "maintenance", err.Error())
	case err != nil:
		var se *moduleapi.SpawnError
		if errors.As(err, &se) || errors.Is(err, moduleapi.ErrNoCredentials) {
			moduleapi.WriteError(w, http.StatusConflict, "no_session", "could not start your session: "+err.Error())
			return
		}
		s.fail(w, r, err)
	default:
		moduleapi.WriteJSON(w, res)
	}
}

// promote opens a chat for admin that folds lesson id into its target; the lesson is promoted only if the chat opens.
// Promoting is the decision, so nobody watches the chat: it asks nothing, and its PR opens ready for review.
func (s *lessonsSettings) promote(ctx context.Context, admin string, id int64) (promoted, error) {
	if err := s.authz.Paused(ctx, admin); err != nil {
		return promoted{}, err
	}
	l, err := sqlc.New(s.store.pool).GetLesson(ctx, id)
	if err != nil {
		return promoted{}, err
	}
	if l.Status != statusOpen && l.Status != statusLive {
		return promoted{}, errDecided
	}
	sp, err := s.spawner.Spawn(ctx, moduleapi.SpawnRequest{
		OwnerID: admin, Prompt: promoteBrief(l.Target, l.Body), Title: "Lesson: " + firstLine(l.Body, 60),
		Source: lessonSource,
		Chat:   &moduleapi.SpawnChat{Required: true, Completed: true, Taint: lessonSource, PRsOpenReady: true},
	}, func(ctx context.Context, tx pgx.Tx, sp moduleapi.Spawned) error {
		_, err := sqlc.New(tx).DecideLesson(ctx,
			sqlc.DecideLessonParams{ID: id, Status: statusPromoted, DecidedBy: &admin, Vessel: &sp.VesselName,
				FromStatus: []string{statusOpen, statusLive}})
		if errors.Is(err, pgx.ErrNoRows) {
			return errDecided
		}
		return err
	})
	if err != nil {
		return promoted{}, err
	}
	return promoted{ID: id, Vessel: sp.VesselName, ChatID: sp.ChatID}, nil
}

func (s *lessonsSettings) fail(w http.ResponseWriter, r *http.Request, err error) {
	s.log.ErrorContext(r.Context(), "memory: lessons request failed", "method", r.Method, "path", r.URL.Path, "err", err)
	moduleapi.WriteError(w, http.StatusInternalServerError, "internal", "could not read or write lessons")
}

func promoteBrief(target, body string) string {
	where := "the org pack: the org skill or rule it belongs in, through `skills/manage-packs/`"
	if repo, ok := strings.CutPrefix(target, "repo:"); ok {
		where = "the agent instructions or repo skill of `" + repo + "` that covers its topic, as a PR"
	}
	return "Agents here learned this lesson, and you chose to make it the org's:\n\n> " +
		strings.ReplaceAll(body, "\n", "\n> ") + "\n\n" +
		"Fold it into " + where + ". Check it against the code first. " +
		"Edit the file that already covers its topic rather than adding a skill, and keep its wording to a line or two. " +
		"Promoting it was my decision and nobody reads this chat, so ask nothing and do not wait for me: publish it, " +
		"or open the PR. If the rule is wrong or already there, change nothing. End with one line on what you did and why."
}

func firstLine(s string, n int) string {
	s, _, _ = strings.Cut(s, "\n")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
