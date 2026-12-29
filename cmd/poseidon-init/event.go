package main

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // matches the md5sum path the operator's delivery scripts compute
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/harness"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

const maxEventInput = 8 << 20

// reaction is a core vessel script an event runs in the pod. Sync ones run before poseidon-event returns
// (fast, or detaching themselves); the rest run in the detached child. A canonical one reads the event as the
// modules' hooks do (canonicalPayload), the others the hook-shaped payload (hookPayload).
type reaction struct {
	script    string
	args      []string
	sync      bool
	canonical bool
}

// eventReactions is the one event → script table; the gateway projects the rest from POST /agent/events.
var eventReactions = map[harness.Event][]reaction{
	harness.ToolFinished: {{script: "poseidon-pr-hook.sh"}},
	harness.TurnWaiting:  {{script: "poseidon-terminal-notify-hook.sh", sync: true, canonical: true}},
	harness.TurnEnded: {
		{script: "poseidon-terminal-notify-hook.sh", sync: true, canonical: true},
		{script: "poseidon-first-response-hook.sh", sync: true},
		{script: "poseidon-transcripts.sh", args: []string{"snapshot"}, sync: true},
		{script: "poseidon-env-hook.sh", sync: true},
	},
	harness.TurnFailed: {
		{script: "poseidon-terminal-notify-hook.sh", sync: true, canonical: true},
		{script: "poseidon-transcripts.sh", args: []string{"snapshot"}, sync: true},
	},
}

// pendingEvent is one poseidon-event call: the event as the shim sent it, and where it ran.
type pendingEvent struct {
	name       harness.Event
	raw        map[string]any
	data       harness.EventData
	workdir    string
	sessionKey string
	manifest   harness.Manifest
	harnessDir string
}

// runEventCmd is poseidon-event <event>: the pod's reactions, a tool.started decision or the turn.started context
// the modules' hooks printed on out, and the POST to /agent/events, a turn boundary's before it returns. It never
// fails its caller.
func runEventCmd(args []string, in io.Reader, out io.Writer) {
	ev, ok := readEvent(args, in)
	if !ok {
		return
	}
	var added chan []byte
	switch ev.name {
	case harness.TurnStarted:
		writeSubmitMark(ev.workdir, ev.data.Prompt)
		// The modules' turn.started hooks run beside the post: what they print joins the prompt where the harness can.
		added = make(chan []byte, 1)
		go func() { added <- ev.runModuleHooks() }()
	case harness.ToolStarted:
		stampToolStart(ev.sessionKey, ev.data.ID)
		if d, ok := ev.toolDecision(); ok {
			_ = json.NewEncoder(out).Encode(d)
		}
	case harness.ToolFinished:
		if ms, ok := measureTool(ev.sessionKey, ev.data.ID); ok && ev.data.DurationMs == nil {
			ev.raw["durationMs"] = ms
		}
		// A shim adds context to a result; a call that failed has none, and would use the note up unseen.
		if ev.manifest.RepoDocsOn == harness.ToolFinished && ev.data.Error == "" {
			if c := ev.commandContext(); c != "" {
				_ = json.NewEncoder(out).Encode(harness.Decision{Context: c})
			}
		}
	}
	for _, r := range eventReactions[ev.name] {
		if r.sync {
			ev.runReaction(r)
		}
	}
	// A turn's boundaries post in order, before the harness goes on; a tool frame never holds the call up.
	if !ev.isToolEvent() && ev.name != harness.SessionStarted {
		ev.post()
	}
	if added != nil {
		_, _ = out.Write(<-added)
	}
	if ev.hasDetachedWork() {
		ev.detach()
	}
}

// hasDetachedWork reports a tool event's post, lessons to fetch, a slow reaction or a module hook to run after
// poseidon-event returns.
func (ev *pendingEvent) hasDetachedWork() bool {
	if ev.isToolEvent() && gatewayConfigured() || ev.name == harness.TurnStarted && lessonsDue() {
		return true
	}
	for _, r := range eventReactions[ev.name] {
		if !r.sync && ev.reactionApplies(r) {
			return true
		}
	}
	return ev.name != harness.TurnStarted && modulesHook(ev.name)
}

// modulesHook reports whether a mounted module hooks event; an unreadable scan counts as one, so its error is logged.
func modulesHook(event harness.Event) bool {
	if moduleExtrasOff() {
		return false
	}
	mods, err := loadModules()
	return err != nil || slices.ContainsFunc(mods, func(m ModuleDir) bool { return len(m.Hooks[event]) > 0 })
}

func (ev *pendingEvent) isToolEvent() bool {
	return ev.name == harness.ToolStarted || ev.name == harness.ToolFinished
}

func (ev *pendingEvent) post() {
	if err := postEvent(ev.wirePost()); err != nil {
		fmt.Fprintln(os.Stderr, "poseidon-event: "+err.Error())
	}
}

// runEventAsyncCmd is the detached half: a tool event's POST, the slow reactions and the modules' hooks.
func runEventAsyncCmd(args []string, in io.Reader) {
	ev, ok := readEvent(args, in)
	if !ok {
		return
	}
	if ev.isToolEvent() {
		ev.post()
	}
	for _, r := range eventReactions[ev.name] {
		if !r.sync && ev.reactionApplies(r) {
			ev.runReaction(r)
		}
	}
	if ev.name != harness.TurnStarted {
		_, _ = os.Stderr.Write(ev.runModuleHooks())
	}
	if (ev.isToolEvent() || ev.name == harness.TurnStarted) && lessonsDue() {
		if err := refreshLessons(&http.Client{Timeout: 10 * time.Second}); err != nil {
			fmt.Fprintln(os.Stderr, "poseidon-event: lessons not refreshed: "+err.Error())
		}
	}
}

// runModuleHooks runs the mounted modules' hooks for the event, the one place any harness's reach them, and
// returns what they printed; a profiled vessel runs none.
func (ev *pendingEvent) runModuleHooks() []byte {
	if moduleExtrasOff() {
		return nil
	}
	mods, err := loadModules()
	if err != nil {
		fmt.Fprintln(os.Stderr, "poseidon-event: modules unreadable; their hooks skipped: "+err.Error())
		return nil
	}
	r := hookRun{event: ev.name, tool: ev.data.Name, cwd: ev.workdir, in: ev.canonicalPayload(), env: ev.env()}
	return runModuleHooks(r, mods, ev.manifest.MCPToolName, os.Stderr)
}

func readEvent(args []string, in io.Reader) (*pendingEvent, bool) {
	if len(args) != 1 || !harness.Event(args[0]).Known() {
		fmt.Fprintln(os.Stderr, "usage: poseidon-event <event> < event.json; events:", harness.Events())
		return nil, false
	}
	b, _ := io.ReadAll(io.LimitReader(in, maxEventInput))
	ev := &pendingEvent{name: harness.Event(args[0]), raw: map[string]any{}}
	if len(bytes.TrimSpace(b)) > 0 {
		if json.Unmarshal(b, &ev.raw) != nil || ev.raw == nil {
			fmt.Fprintln(os.Stderr, "poseidon-event: the event on stdin is not a JSON object")
			return nil, false
		}
		// A shim's own field under a canonical name but of another type is skipped, not fatal.
		_ = json.Unmarshal(b, &ev.data)
	}
	ev.workdir = firstNonEmpty(os.Getenv("POSEIDON_WORKDIR"), ev.data.Cwd)
	if ev.workdir == "" {
		ev.workdir, _ = os.Getwd()
	}
	ev.sessionKey = os.Getenv("POSEIDON_SESSION_KEY")
	if ev.sessionKey == "" {
		ev.sessionKey = sessionKeyOf(ev.workdir, getenvDefault("DATA_DIR", runspec.DataDir))
	}
	if ev.harnessDir = findHarnessDir(os.Getenv("POSEIDON_HARNESS")); ev.harnessDir != "" {
		ev.manifest, _ = harness.ReadManifest(ev.harnessDir)
	}
	return ev, true
}

// sessionKeyOf is the chat a workdir under <dataDir>/sessions/<key> belongs to; "" for the vessel's own.
func sessionKeyOf(workdir, dataDir string) string {
	rest, ok := strings.CutPrefix(filepath.Clean(workdir), filepath.Join(dataDir, "sessions")+"/")
	if !ok {
		return ""
	}
	key, _, _ := strings.Cut(rest, "/")
	return key
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

func workdirHash(workdir string) string {
	sum := md5.Sum([]byte(workdir)) //nolint:gosec // a path key, not a secret
	return hex.EncodeToString(sum[:])
}

// writeSubmitMark is the operator's delivery verifier's proof a prompt was submitted (pkg/harness SubmitsDir):
// the time, and the hash of the prompt without whitespace.
func writeSubmitMark(workdir, prompt string) {
	dir := harness.SubmitsDir
	if os.MkdirAll(dir, 0o755) != nil {
		return
	}
	mark := filepath.Join(dir, workdirHash(workdir))
	if prompt != "" {
		squeezed := strings.Map(func(r rune) rune {
			if strings.ContainsRune(" \t\n\v\f\r", r) {
				return -1
			}
			return r
		}, prompt)
		sum := sha256.Sum256([]byte(squeezed))
		writeAtomic(mark+".prompt", hex.EncodeToString(sum[:]))
	}
	writeAtomic(mark, strconv.FormatInt(time.Now().Unix(), 10)+"\n")
}

func writeAtomic(path, body string) {
	tmp := path + "." + strconv.Itoa(os.Getpid())
	if os.WriteFile(tmp, []byte(body), 0o644) == nil {
		_ = os.Rename(tmp, path)
	}
}

const toolStartDir = "/tmp/poseidon-tool-start"

// toolStartFile is keyed by chat and tool id: a harness's tool ids are unique only within its session.
func toolStartFile(sessionKey, id string) (string, bool) {
	if id == "" {
		return "", false
	}
	sum := sha256.Sum256([]byte(sessionKey + "\x00" + id))
	return filepath.Join(toolStartDir, hex.EncodeToString(sum[:16])), true
}

func stampToolStart(sessionKey, id string) {
	p, ok := toolStartFile(sessionKey, id)
	if !ok || os.MkdirAll(toolStartDir, 0o755) != nil {
		return
	}
	_ = os.WriteFile(p, []byte(strconv.FormatInt(time.Now().UnixMicro(), 10)), 0o644)
}

func measureTool(sessionKey, id string) (int64, bool) {
	p, ok := toolStartFile(sessionKey, id)
	if !ok {
		return 0, false
	}
	b, err := os.ReadFile(p)
	_ = os.Remove(p)
	started, perr := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil || perr != nil {
		return 0, false
	}
	return (time.Now().UnixMicro() - started) / 1000, true
}

// toolDecision is what a tool.started prints: a dashboard question's refusal, a forbidden command's, or what the model
// reads beside the command.
func (ev *pendingEvent) toolDecision() (harness.Decision, bool) {
	if d, ok := ev.questionDecision(); ok {
		return d, true
	}
	cmd := ev.command()
	if cmd == "" {
		return harness.Decision{}, false
	}
	if d, ok := commandDecision(cmd, readHarnessManifests()); ok {
		return d, true
	}
	if ev.manifest.RepoDocsOn == "" || ev.manifest.RepoDocsOn == harness.ToolStarted {
		if c := ev.commandContext(); c != "" {
			return harness.Decision{Context: c}, true
		}
	}
	return harness.Decision{}, false
}

// commandContext is what the model reads beside this shell command: the agent doc of a repo it reaches first in its
// harness session, and the lessons it triggers.
func (ev *pendingEvent) commandContext() string {
	cmd := ev.command()
	if cmd == "" {
		return ""
	}
	session, _ := ev.raw["session_id"].(string)
	if session == "" {
		session = firstNonEmpty(ev.sessionKey, "vessel")
	}
	cwd := ev.commandDir(firstNonEmpty(ev.data.Cwd, ev.workdir))
	parts := []string{repoDocContext(cmd, cwd, session), lessonContext(cmd, cwd, session)}
	return strings.Join(slices.DeleteFunc(parts, func(p string) bool { return p == "" }), "\n\n")
}

// command is a shell tool's command line, its argv joined when the tool takes a list; "" for any other tool.
func (ev *pendingEvent) command() string {
	in, _ := ev.data.Input.(map[string]any)
	for _, k := range []string{"command", "cmd"} {
		switch v := in[k].(type) {
		case string:
			return v
		case []any:
			var words []string
			for _, w := range v {
				if s, ok := w.(string); ok {
					words = append(words, s)
				}
			}
			return strings.Join(words, " ")
		}
	}
	return ""
}

// commandDir is the directory a shell tool was told to run its command in, cwd when its input names none.
func (ev *pendingEvent) commandDir(cwd string) string {
	in, _ := ev.data.Input.(map[string]any)
	for _, k := range []string{"workdir", "cwd", "Cwd"} {
		if dir, _ := in[k].(string); filepath.IsAbs(dir) {
			return dir
		} else if dir != "" {
			return filepath.Join(cwd, dir)
		}
	}
	return cwd
}

// questionDecision posts a dashboard question through poseidon-question-hook.sh and, once it landed,
// refuses the tool so the turn ends; any failure leaves the question to the CLI.
func (ev *pendingEvent) questionDecision() (harness.Decision, bool) {
	if ev.data.Name != harness.QuestionTool || os.Getenv("POSEIDON_DASHBOARD_QUESTIONS") != "1" {
		return harness.Decision{}, false
	}
	out, err := ev.runScript("poseidon-question-hook.sh", nil, ev.hookPayload(), 8*time.Second)
	var hook struct {
		Out struct {
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err != nil || json.Unmarshal(out, &hook) != nil || hook.Out.Decision != "deny" {
		return harness.Decision{}, false
	}
	return harness.Decision{Decision: "deny", Reason: hook.Out.Reason}, true
}

func (ev *pendingEvent) reactionApplies(r reaction) bool {
	return r.script != "poseidon-pr-hook.sh" || ev.command() != ""
}

func (ev *pendingEvent) runReaction(r reaction) {
	in := ev.hookPayload()
	if r.canonical {
		in = ev.canonicalPayload()
	}
	if _, err := ev.runScript(r.script, r.args, in, 30*time.Second); err != nil {
		fmt.Fprintf(os.Stderr, "poseidon-event: %s: %v\n", r.script, err)
	}
}

// runScript runs a vessel script with in on stdin, in the session's workdir and env, returning its stdout.
func (ev *pendingEvent) runScript(script string, args []string, in []byte, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(getenvDefault("POSEIDON_BIN", "/opt/poseidon/bin"), script), args...)
	cmd.Env = ev.env()
	if st, err := os.Stat(ev.workdir); err == nil && st.IsDir() {
		cmd.Dir = ev.workdir
	}
	cmd.Stdin = bytes.NewReader(in)
	cmd.Stderr = os.Stderr
	cmd.WaitDelay = time.Second
	return cmd.Output()
}

func (ev *pendingEvent) env() []string {
	return append(os.Environ(), "POSEIDON_WORKDIR="+ev.workdir, "POSEIDON_SESSION_KEY="+ev.sessionKey)
}

// canonicalPayload is what a module's hook reads on stdin: the event as the shim sent it (canonical fields
// and its own), with its name as event, its workdir as cwd, its sessionKey and a measured durationMs.
func (ev *pendingEvent) canonicalPayload() []byte {
	p := make(map[string]any, len(ev.raw)+3)
	maps.Copy(p, ev.raw)
	p["event"], p["cwd"], p["sessionKey"] = ev.name, ev.workdir, ev.sessionKey
	b, _ := json.Marshal(p)
	return b
}

// hookPayload is the event in the hook shape core's vessel scripts read: the shim's own fields, with the canonical
// ones under the names those scripts know.
func (ev *pendingEvent) hookPayload() []byte {
	p := make(map[string]any, len(ev.raw)+8)
	maps.Copy(p, ev.raw)
	d := ev.data
	set := func(k string, v any, ok bool) {
		if ok {
			p[k] = v
		}
	}
	p["cwd"] = ev.workdir
	set("prompt", d.Prompt, d.Prompt != "")
	set("tool_name", d.Name, d.Name != "")
	set("tool_input", d.Input, d.Input != nil)
	set("tool_use_id", d.ID, d.ID != "")
	set("tool_response", d.Output, d.Output != nil)
	set("model", d.Model, d.Model != "")
	set("message", d.Text, ev.name == harness.TurnWaiting)
	set("last_assistant_message", d.Text, ev.name == harness.TurnEnded)
	set("usage", d.Usage, len(d.Usage) > 0)
	set("uuid", d.Anchor, d.Anchor != "")
	set("error", d.Error, ev.name == harness.TurnFailed)
	if ms, ok := ev.raw["durationMs"]; ok {
		p["duration_ms"] = ms
	}
	if d.BackgroundTasks != nil {
		p["background_tasks"] = make([]any, min(max(*d.BackgroundTasks, 0), 1000))
	}
	b, _ := json.Marshal(p)
	return b
}

// detach hands the event to `poseidon-init event-async` in its own session, its stdin a file, so the
// harness never waits for a tool event's POST, the slow reactions or the modules' hooks.
func (ev *pendingEvent) detach() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	f, err := os.CreateTemp("", "poseidon-event-")
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_ = os.Remove(f.Name())
	if json.NewEncoder(f).Encode(ev.raw) != nil {
		return
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return
	}
	logf, _ := os.OpenFile(filepath.Join(os.TempDir(), "poseidon-event.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	cmd := exec.Command(exe, "event-async", string(ev.name))
	cmd.Env = ev.env()
	cmd.Dir = filepath.Dir(exe)
	cmd.Stdin = f
	if logf != nil {
		cmd.Stdout, cmd.Stderr = logf, logf
		defer func() { _ = logf.Close() }()
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if cmd.Start() == nil {
		_ = cmd.Process.Release()
	}
}

// wirePost is what reaches the gateway: canonical fields only, each bounded, the turn's text left out
// when the harness posts its own chat.
func (ev *pendingEvent) wirePost() harness.EventPost {
	d := ev.data
	d.Cwd = ""
	if ms, ok := ev.raw["durationMs"].(float64); ok && d.DurationMs == nil {
		n := int64(ms)
		d.DurationMs = &n
	}
	if ev.manifest.StreamsChat && (ev.name == harness.TurnStarted || ev.name == harness.TurnEnded) {
		d.Prompt, d.Text = "", ""
	}
	// The gateway keeps 32 KiB of either; the rest would only risk the turn's state.
	d.Prompt, d.Text = cutHead(d.Prompt, 64<<10), cutHead(d.Text, 64<<10)
	post := harness.EventPost{Event: ev.name, SessionKey: ev.sessionKey}
	switch ev.name {
	case harness.ToolStarted:
		d.Input = boundJSON(d.Input, 400)
	case harness.ToolFinished:
		d.Input, d.Output = toolDigest(d.Input, d.Output, d.Error)
		d.Error = ""
	case harness.TurnWaiting:
		d.Text = cutHead(d.Text, 16000)
	case harness.TurnEnded:
		if d.Reason == "" {
			d.Reason, d.Detail = ev.classifyTurn()
		}
		post.RateLimits = freshRateLimits()
	case harness.TurnFailed:
		post.RateLimits = freshRateLimits()
	case harness.SubagentEnded:
		if d.Error != "" {
			post.RateLimits = freshRateLimits()
		}
	}
	d.Detail = cutHead(d.Detail, 400)
	post.Data = d
	return post
}

// classifyTurn asks the harness directory's classify-turn how the turn ended; "" when it has none.
func (ev *pendingEvent) classifyTurn() (reason, detail string) {
	exe := filepath.Join(ev.harnessDir, "classify-turn")
	if st, err := os.Stat(exe); ev.harnessDir == "" || err != nil || st.Mode()&0o111 == 0 {
		return "", ""
	}
	in, _ := json.Marshal(ev.raw)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe)
	cmd.Stdin = bytes.NewReader(in)
	out, err := cmd.Output()
	var v struct{ Reason, Detail string }
	if err != nil || json.Unmarshal(out, &v) != nil {
		return "", ""
	}
	return v.Reason, v.Detail
}

// freshRateLimits is the account usage a harness's shim wrote in the last ten minutes; older may predate a reset.
func freshRateLimits() json.RawMessage {
	p := getenvDefault("POSEIDON_RATE_LIMITS_FILE", "/run/poseidon/rate-limits.json")
	st, err := os.Stat(p)
	if err != nil || time.Since(st.ModTime()) > 10*time.Minute {
		return nil
	}
	b, err := os.ReadFile(p)
	if err != nil || !json.Valid(b) {
		return nil
	}
	return json.RawMessage(bytes.TrimSpace(b))
}

func gatewayConfigured() bool {
	return os.Getenv("POSEIDON_GATEWAY_URL") != "" && os.Getenv("POSEIDON_AUTH_TOKEN") != "" &&
		os.Getenv("POSEIDON_VESSEL_NAME") != ""
}

func postEvent(p harness.EventPost) error {
	if !gatewayConfigured() {
		return nil
	}
	gw, tok := os.Getenv("POSEIDON_GATEWAY_URL"), os.Getenv("POSEIDON_AUTH_TOKEN")
	vessel := os.Getenv("POSEIDON_VESSEL_NAME")
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	// A dropped turn boundary leaves a chat showing "working"; a dropped tool frame costs nothing. Only a request
	// the gateway never ran is retried (no connection, or no gateway behind the proxy): any other may have landed.
	attempts := 3
	if p.Event == harness.ToolStarted || p.Event == harness.ToolFinished {
		attempts = 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	for i := range attempts {
		if i > 0 {
			time.Sleep(time.Second)
		}
		var req *http.Request
		url := strings.TrimSuffix(gw, "/") + "/agent/events"
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("X-Poseidon-Vessel", vessel)
		req.Header.Set("Content-Type", "application/json")
		var res *http.Response
		if res, err = http.DefaultClient.Do(req); err != nil {
			if op := (*net.OpError)(nil); errors.As(err, &op) && op.Op == "dial" {
				continue
			}
			return err
		}
		_ = res.Body.Close()
		if err = statusErr(res); res.StatusCode != http.StatusServiceUnavailable {
			return err
		}
	}
	return err
}

func statusErr(res *http.Response) error {
	if res.StatusCode >= 300 {
		return fmt.Errorf("POST /agent/events: %s", res.Status)
	}
	return nil
}
