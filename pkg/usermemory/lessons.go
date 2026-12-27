package usermemory

import (
	"fmt"
	"regexp"
)

// LessonsPath serves lessons to vessels: GET …/live, and POST …/{key}/{helped|off|wrong} from the agent shown one.
const LessonsPath = "/agent/memory/lessons"

// LiveLesson is a rule other people's agents learned, shown beside a shell command its trigger matches.
type LiveLesson struct {
	ID      int64  `json:"id"`
	Round   int32  `json:"round"`  // the times it went live
	Target  string `json:"target"` // "org" or "repo:<owner>/<name>"
	Body    string `json:"body"`
	Trigger string `json:"trigger"`
}

// Key names the lesson as it is live now, in what a session is shown and reports on.
func (l LiveLesson) Key() string { return fmt.Sprintf("%d-%d", l.ID, l.Round) }

// LiveLessons is GET LessonsPath/live, the freshest first.
type LiveLessons struct {
	Lessons []LiveLesson `json:"lessons"`
}

// CompileTrigger reads a lesson's trigger, the RE2 its shell commands match; "." crosses lines, as a command does. The
// gateway checks a nomination with it and poseidon-init matches with it.
func CompileTrigger(trigger string) (*regexp.Regexp, error) { return regexp.Compile("(?s)" + trigger) }
