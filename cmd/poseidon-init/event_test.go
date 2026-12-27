package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/harness"
)

// poseidon-event runs each event's reactions in the pod, answers a dashboard question on stdout, runs the modules'
// hooks for every harness (a turn.started one's output on stdout), and posts the event, bounded, to /agent/events.
func TestPoseidonEvent(t *testing.T) {
	root := t.TempDir()
	data, bin, rec := filepath.Join(root, "data"), filepath.Join(root, "bin"), filepath.Join(root, "ran")
	workdir := filepath.Join(data, "sessions", "k1")
	recorder := "#!/bin/sh\nprintf '%s %s\\t%s\\n' \"$(basename \"$0\")\" \"$*\" \"$(tr -d '\\n')\" >>" + rec + "\n"
	for _, s := range []string{"poseidon-pr-hook.sh", "poseidon-terminal-notify-hook.sh", "poseidon-first-response-hook.sh",
		"poseidon-transcripts.sh", "poseidon-env-hook.sh"} {
		put(t, filepath.Join(bin, s), recorder)
	}
	put(t, filepath.Join(bin, "poseidon-question-hook.sh"), recorder+
		`echo '{"hookSpecificOutput":{"permissionDecision":"deny","permissionDecisionReason":"posted"}}'`+"\n")
	put(t, filepath.Join(root, "harnesses/plain/harness.json"), `{"events":["turn.started","turn.ended"]}`)
	put(t, filepath.Join(root, "harnesses/plain/classify-turn"), "#!/bin/sh\ncat >/dev/null\necho '{\"reason\":\"interrupted\"}'\n")
	put(t, filepath.Join(root, "harnesses/streamer/harness.json"), `{"streamsChat":true}`)
	put(t, filepath.Join(root, "modules/m/module.json"), `{"apiVersion":2,"id":"m","hooks":"hooks.json"}`)
	put(t, filepath.Join(root, "modules/m/hooks.json"), `{"hooks":{"turn.ended":[{"hooks":[{"type":"command","command":"`+
		filepath.Join(bin, "poseidon-transcripts.sh")+` module-stop"}]}],"turn.started":[{"hooks":[{"type":"command",`+
		`"command":"cat >/dev/null; echo \"note for $POSEIDON_SESSION_KEY\""}]}]}}`)
	if err := os.MkdirAll(workdir, 0o755); err != nil {
		t.Fatal(err)
	}
	posts := make(chan harness.EventPost, 16)
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p harness.EventPost
		if r.URL.Path == "/agent/events" && r.Header.Get("Authorization") == "Bearer tok" && json.NewDecoder(r.Body).Decode(&p) == nil {
			posts <- p
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer gw.Close()
	for k, v := range map[string]string{
		"POSEIDON_INIT_TEST_MAIN": "1", "DATA_DIR": data, "POSEIDON_BIN": bin, "POSEIDON_HARNESSES_DIR": filepath.Join(root, "harnesses"),
		"POSEIDON_MODULES_ROOT": filepath.Join(root, "modules"), "POSEIDON_MODULES": "m", "POSEIDON_WORKDIR": workdir,
		"POSEIDON_SESSION_KEY": "", "POSEIDON_GATEWAY_URL": gw.URL, "POSEIDON_AUTH_TOKEN": "tok", "POSEIDON_VESSEL_NAME": "ves-1",
		"POSEIDON_DASHBOARD_QUESTIONS": "1", "POSEIDON_RATE_LIMITS_FILE": filepath.Join(root, "none"),
	} {
		t.Setenv(k, v)
	}
	long := strings.Repeat("x", 4010) + "END"
	for _, tc := range []struct {
		name, harness, event, in string
		stdout                   string
		post                     string // the posted data, "" for no post
		ran                      []string
	}{
		{name: "a harness posting its own chat sends no prompt", harness: "streamer", event: "turn.started",
			in: `{"prompt":"hi"}`, post: `{}`, stdout: "note for k1"},
		{name: "a turn starts: the submit mark, the prompt for the chat, the modules' context", harness: "plain",
			event: "turn.started", in: `{"prompt":"hi there","session_id":"s"}`, post: `{"prompt":"hi there"}`, stdout: "note for k1"},
		{name: "a dashboard question is posted and the tool refused", harness: "plain", event: "tool.started",
			in:     `{"name":"AskUserQuestion","input":{"questions":[{"question":"Q?"}]}}`,
			stdout: `{"decision":"deny","reason":"posted"}`, post: `{"name":"AskUserQuestion","input":{"questions":[{"question":"Q?"}]}}`,
			ran: []string{`poseidon-question-hook.sh 	{"cwd":"WD","input":{"questions":[{"question":"Q?"}]},"name":"AskUserQuestion","tool_input":{"questions":[{"question":"Q?"}]},"tool_name":"AskUserQuestion"}`}},
		{name: "a shell call is digested for the tool log and checked for a PR", harness: "plain", event: "tool.finished",
			in:   `{"name":"Bash","input":{"command":"gh pr create"},"output":{"stdout":"` + long + `","exit_code":0},"durationMs":7}`,
			post: `{"name":"Bash","input":{"command":"gh pr create"},"output":{"stdout":"` + long[13:] + `"},"durationMs":7}`,
			ran:  []string{`poseidon-pr-hook.sh 	{"cwd":"WD","durationMs":7,"duration_ms":7,"input":{"command":"gh pr create"},"name":"Bash","output":{"exit_code":0,"stdout":"` + long + `"},"tool_input":{"command":"gh pr create"},"tool_name":"Bash","tool_response":{"exit_code":0,"stdout":"` + long + `"}}`}},
		{name: "a turn ends: classified, snapshot, the modules' turn.ended hooks", harness: "plain", event: "turn.ended",
			in: `{"text":"done","backgroundTasks":1,"transcript_path":"/t"}`, post: `{"text":"done","reason":"interrupted","backgroundTasks":1}`,
			ran: []string{
				`poseidon-terminal-notify-hook.sh 	{"backgroundTasks":1,"cwd":"WD","event":"turn.ended","sessionKey":"k1","text":"done","transcript_path":"/t"}`,
				`poseidon-first-response-hook.sh 	{"backgroundTasks":1,"background_tasks":[null],"cwd":"WD","last_assistant_message":"done","text":"done","transcript_path":"/t"}`,
				`poseidon-transcripts.sh snapshot	{"backgroundTasks":1,"background_tasks":[null],"cwd":"WD","last_assistant_message":"done","text":"done","transcript_path":"/t"}`,
				`poseidon-env-hook.sh 	{"backgroundTasks":1,"background_tasks":[null],"cwd":"WD","last_assistant_message":"done","text":"done","transcript_path":"/t"}`,
				`poseidon-transcripts.sh module-stop	{"backgroundTasks":1,"cwd":"WD","event":"turn.ended","sessionKey":"k1","text":"done","transcript_path":"/t"}`,
			}},
		{name: "a harness posting its own chat still sends what it waits on", harness: "streamer", event: "turn.waiting",
			in: `{"kind":"plan","text":"P"}`, post: `{"kind":"plan","text":"P"}`,
			ran: []string{`poseidon-terminal-notify-hook.sh 	{"cwd":"WD","event":"turn.waiting","kind":"plan","sessionKey":"k1","text":"P"}`}},
		{name: "an unknown event does nothing", harness: "plain", event: "turn.paused", in: `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(rec)
			t.Setenv("POSEIDON_HARNESS", tc.harness)
			var out bytes.Buffer
			runEventCmd([]string{tc.event}, strings.NewReader(tc.in), &out)
			if got := strings.TrimSpace(out.String()); got != tc.stdout {
				t.Errorf("stdout %q, want %q", got, tc.stdout)
			}
			if tc.post != "" {
				select {
				case p := <-posts:
					want := harness.EventPost{Event: harness.Event(tc.event), SessionKey: "k1"}
					_ = json.Unmarshal([]byte(tc.post), &want.Data)
					if g, w := mustJSON(t, p), mustJSON(t, want); g != w {
						t.Errorf("posted\n%s\nwant\n%s", g, w)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("nothing posted")
				}
			}
			// The detached half runs on after the POST: wait for the reactions this row expects, then a little more.
			b, _ := os.ReadFile(rec)
			for deadline := time.Now().Add(10 * time.Second); strings.Count(string(b), "\n") < len(tc.ran) && time.Now().Before(deadline); {
				time.Sleep(20 * time.Millisecond)
				b, _ = os.ReadFile(rec)
			}
			time.Sleep(200 * time.Millisecond)
			b, _ = os.ReadFile(rec)
			var ran []string
			for l := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
				if l != "" {
					ran = append(ran, strings.ReplaceAll(l, workdir, "WD"))
				}
			}
			if strings.Join(ran, "\n") != strings.Join(tc.ran, "\n") {
				t.Errorf("ran\n%s\nwant\n%s", strings.Join(ran, "\n"), strings.Join(tc.ran, "\n"))
			}
		})
	}
	sum := sha256.Sum256([]byte("hithere"))
	mark := filepath.Join(harness.SubmitsDir, workdirHash(workdir))
	if b, _ := os.ReadFile(mark + ".prompt"); string(b) != hex.EncodeToString(sum[:]) {
		t.Errorf("submit mark %q", b)
	}
	_ = os.Remove(mark)
	_ = os.Remove(mark + ".prompt")
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var norm any
	_ = json.NewDecoder(io.Reader(bytes.NewReader(b))).Decode(&norm)
	b, _ = json.Marshal(norm)
	return string(b)
}

// Two chats whose harnesses reuse a tool id time their own calls.
func TestToolTimingIsPerChat(t *testing.T) {
	stampToolStart("chat-a", "toolu_1")
	stampToolStart("chat-b", "toolu_1")
	if _, ok := measureTool("chat-a", "toolu_1"); !ok {
		t.Fatal("chat-a lost its start")
	}
	if _, ok := measureTool("chat-b", "toolu_1"); !ok {
		t.Error("chat-a's finish consumed chat-b's start")
	}
}
