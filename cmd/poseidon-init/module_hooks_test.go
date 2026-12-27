package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/harness"
)

// The modules' hooks run for an event whose matcher takes the tool, by canonical event and name (mcp/<server>/<tool>
// as harness.json spells MCP tools). What the successful ones print is returned; a failing hook is reported, and an
// apiVersion 1 module's hooks never run.
func TestRunModuleHooks(t *testing.T) {
	root, out := t.TempDir(), filepath.Join(t.TempDir(), "ran")
	mark := func(tag string) string {
		return `{"type":"command","command":"${MODULE}/hooks/mark ` + tag + `"}`
	}
	script := "#!/bin/sh\nread -r ev\necho \"$1 $ev\" >> \"" + out + "\"\necho \"said $1\"\n"
	put(t, filepath.Join(root, "alpha/module.json"), `{"apiVersion":2,"id":"alpha","mcp":["mcp/web.yaml"],"hooks":"hooks/settings.json"}`)
	put(t, filepath.Join(root, "alpha/mcp/web.yaml"), "command: web-mcp\n")
	put(t, filepath.Join(root, "alpha/hooks/mark"), script)
	put(t, filepath.Join(root, "alpha/hooks/settings.json"), `{"hooks":{
		"tool.finished":[{"matcher":"mcp/web/browser_.*","hooks":[`+mark("web")+`]},
		                 {"matcher":"Bash","hooks":[{"type":"command","command":"echo half; exit 3"},`+mark("bash")+`]}],
		"turn.ended":[{"hooks":[`+mark("stop")+`]}],
		"message.delta":[{"hooks":[`+mark("delta")+`]}]}}`)
	put(t, filepath.Join(root, "old/module.json"), `{"apiVersion":1,"id":"old","hooks":"hooks.json"}`)
	put(t, filepath.Join(root, "old/mark"), script)
	put(t, filepath.Join(root, "old/hooks.json"), `{"hooks":{"PostToolUse":[{"matcher":".*","hooks":[`+
		`{"type":"command","command":"${MODULE}/mark v1"}]}]}}`)
	mods, err := scanModules(root, nil, t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got := mods[0].UnknownHookEvents; len(got) != 1 || got[0] != "message.delta" {
		t.Errorf("unknown hook events %q", got)
	}
	if !mods[1].HooksSkipped || mods[1].Hooks != nil {
		t.Errorf("an apiVersion 1 module's hooks load: skipped %v, %v", mods[1].HooksSkipped, mods[1].Hooks)
	}
	for _, tc := range []struct {
		name, mcpToolName string
		event             harness.Event
		tool              string
		want              []string
		wantLog           bool
	}{
		{"an MCP tool, Claude's spelling", "mcp__{server}__{tool}", harness.ToolFinished, "mcp__web__browser_click",
			[]string{"web C"}, false},
		{"an MCP tool, OpenCode's spelling", "{server}_{tool}", harness.ToolFinished, "web_browser_click",
			[]string{"web C"}, false},
		{"an MCP tool, tool before server", "{tool}@{server}", harness.ToolFinished, "browser_click@web",
			[]string{"web C"}, false},
		{"a harness that spells no MCP tools", "", harness.ToolFinished, "web_browser_click", nil, false},
		{"another tool", "", harness.ToolFinished, "Read", nil, false},
		{"a failing hook is skipped", "", harness.ToolFinished, "Bash", []string{"bash C"}, true},
		{"a group without matcher takes every tool", "", harness.TurnEnded, "", []string{"stop C"}, false},
		{"an event no module hooks", "", harness.ToolStarted, "Bash", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(out)
			var log bytes.Buffer
			r := hookRun{event: tc.event, tool: tc.tool, in: []byte("C"), env: os.Environ()}
			said := runModuleHooks(r, mods, tc.mcpToolName, &log)
			got, _ := os.ReadFile(out)
			var want, wantSaid string
			for _, w := range tc.want {
				want += w + "\n"
				wantSaid += "said " + strings.Fields(w)[0] + "\n"
			}
			if string(got) != want || string(said) != wantSaid || (log.Len() > 0) != tc.wantLog {
				t.Errorf("ran %q, said %q, log %q; want %q", got, said, log.String(), want)
			}
			if tc.wantLog && !strings.Contains(log.String(), "exit 3") {
				t.Errorf("log %q does not name the failing hook", log.String())
			}
		})
	}
}
