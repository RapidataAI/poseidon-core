package claude

import (
	"path"
	"regexp"
	"strings"
)

var nonAlnum = regexp.MustCompile(`[^A-Za-z0-9]`)

// projectDir is Claude Code's project-dir name for a cwd.
func projectDir(cwd string) string { return nonAlnum.ReplaceAllString(cwd, "-") }

// keepChatFiles keeps one chat's Claude project dir: the one its transcript sits in, else the one
// named after the chat's cwd as poseidon-transcripts.sh restore finds it.
func keepChatFiles(sessionKey, transcript string) func(string) bool {
	cwd := "/workspace"
	if sessionKey != "" {
		cwd = "/sessions/" + strings.NewReplacer(".", "-", ":", "-").Replace(sessionKey)
	}
	suffix, named := projectDir(cwd), ""
	if strings.HasSuffix(transcript, ".jsonl") {
		named = path.Base(path.Dir(transcript))
	}
	return func(name string) bool {
		segs := strings.Split(strings.TrimPrefix(name, "./"), "/")
		for i := 0; i+2 < len(segs); i++ {
			if segs[i] == "projects" {
				d := segs[i+1]
				return d == named || strings.HasSuffix(d, suffix)
			}
		}
		return false
	}
}
