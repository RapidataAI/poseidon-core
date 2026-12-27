package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/harness"
)

// pathWith returns a PATH holding only stub executables with the given names.
func pathWith(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("#!/bin/sh\necho \"$STUB_OUT\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestDoctor(t *testing.T) {
	t.Setenv("PATH", pathWith(t, "bash", "git"))
	got := doctor([]Requirement{{Name: "bash"}, {Name: "tmux"}, {Name: "git"}})
	want := []Missing{{Name: "tmux", Reason: "not on PATH"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("doctor = %v, want %v", got, want)
	}

	t.Setenv("PATH", pathWith(t, "node")+":/usr/bin:/bin")
	req := []Requirement{{Name: "node", Check: "node --version", Min: "22"}}

	t.Setenv("STUB_OUT", "v20.11.1")
	if got := doctor(req); len(got) != 1 || got[0].Reason != "20.11.1 < 22" {
		t.Fatalf("node 20: doctor = %v", got)
	}
	t.Setenv("STUB_OUT", "v24.21.0")
	if got := doctor(req); len(got) != 0 {
		t.Fatalf("node 24: doctor = %v", got)
	}

	got = doctor([]Requirement{{Name: "ok", Check: "true"}, {Name: "bad", Check: "false"}})
	if len(got) != 1 || got[0].Name != "bad" {
		t.Fatalf("doctor = %v", got)
	}

	// A module hook on an event the running harness never sends poseidon-event, or on one this platform does not
	// know, is reported.
	root := t.TempDir()
	put(t, filepath.Join(root, "plain/harness.json"), `{"events":["turn.started","turn.ended"]}`)
	t.Setenv("POSEIDON_HARNESSES_DIR", root)
	mods := []ModuleDir{{Spec: ModuleJSON{ID: "rec"}, UnknownHookEvents: []string{"message.delta"},
		Hooks: map[harness.Event][]hookGroup{harness.TurnEnded: nil, harness.ToolFinished: nil}}}
	for id, want := range map[string][]string{
		"plain": {"module rec hooks message.delta, which this platform does not know; that hook never runs",
			"module rec hooks tool.finished, which harness plain does not emit; that hook never runs here"},
		"none": {"module rec hooks message.delta, which this platform does not know; that hook never runs"},
	} {
		if got := unheardModuleHooks(mods, id); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: unheardModuleHooks = %q, want %q", id, got, want)
		}
	}
}

func TestCompareVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"2.36", "2.36", 0},
		{"2.41", "2.36", 1},
		{"3.11.2", "3.12", -1},
		{"3.14.8", "3.12", 1},
		{"22", "22.0.0", 0},
	} {
		if got := compareVersions(c.a, c.b); got != c.want {
			t.Errorf("compareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}
