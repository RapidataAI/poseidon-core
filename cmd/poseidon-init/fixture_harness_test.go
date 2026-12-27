package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/harness"
	"github.com/RapidataAI/poseidon-core/pkg/harness/harnesstest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// fixtureHarness is the reference harness hack/module-fixture ships: fixture-cli behind a protocol adapter, its
// turns told to poseidon-event. A module's descriptor and operator adapter for a new CLI start from these lines.
var fixtureHarness = moduleapi.Harness{ID: "fixture-shell", Adapter: harness.Protocol(harness.ProtocolSpec{
	Name: "fixture-shell",
	Caps: map[harness.Capability]harness.Support{
		harness.Readiness: harness.Native, harness.Deliver: harness.Native, harness.Confirm: harness.Native,
		harness.Observe: harness.Native, harness.Transcript: harness.Fallback, harness.Resume: harness.Native,
		harness.Ask: harness.Fallback, harness.Configure: harness.Fallback,
	},
	Wrapper: "poseidon-cli-fixture-shell.sh",
	Deliver: "fixture-cli",
	Ready:   "tmux has-session -t " + harness.SessionTarget(harness.BaseSession),
})}

// The reference harness exists, takes a message once however often it is delivered, confirms it from the PVC,
// tells poseidon-event the turn started and ended (the chat's busy and idle), and resumes its conversation.
func TestFixtureHarness(t *testing.T) {
	module, _ := filepath.Abs("../../hack/module-fixture")
	harnesstest.Check(t, fixtureHarness, filepath.Join(module, "harnesses/fixture-shell"))
	root := t.TempDir()
	data, bin, workdir := filepath.Join(root, "data"), filepath.Join(root, "bin"), filepath.Join(root, "workspace")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(bin, "poseidon-event"), "#!/bin/sh\nexec "+exe+" event \"$@\"\n")
	posts := make(chan harness.EventPost, 8)
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p harness.EventPost
		if json.NewDecoder(r.Body).Decode(&p) == nil {
			posts <- p
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer gw.Close()
	for k, v := range map[string]string{
		"POSEIDON_INIT_TEST_MAIN": "1", "DATA_DIR": data, "POSEIDON_BIN": bin, "PATH": filepath.Join(module, "bin") + ":" + os.Getenv("PATH"),
		"POSEIDON_HARNESS": "fixture-shell", "POSEIDON_HARNESSES_DIR": filepath.Join(module, "harnesses"), "POSEIDON_MODULES": "",
		"POSEIDON_SESSION_KEY": "", "POSEIDON_WORKDIR": "", "POSEIDON_GATEWAY_URL": gw.URL, "POSEIDON_AUTH_TOKEN": "tok",
		"POSEIDON_VESSEL_NAME": "ves-1",
	} {
		t.Setenv(k, v)
	}
	a := fixtureHarness.Adapter
	s := a.Session("")
	sh := func(script, stdin string) error {
		script = strings.ReplaceAll(script, harness.ShQuote(s.Workdir), harness.ShQuote(workdir))
		cmd := exec.Command("bash", "-c", script)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Logf("%s", out)
		}
		return err
	}
	for range 2 {
		if err := sh(a.DeliverScript(harness.Delivery{Session: s, ID: "e1"}), "hello"); err != nil {
			t.Fatalf("deliver: %v", err)
		}
	}
	if err := sh(a.ConfirmScript("e1"), ""); err != nil {
		t.Errorf("e1 is not confirmed: %v", err)
	}
	var got []string
	for range 2 {
		select {
		case p := <-posts:
			b, _ := json.Marshal(p.Data)
			got = append(got, string(p.Event)+" "+string(b))
		case <-time.After(10 * time.Second):
			t.Fatalf("posted only %q", got)
		}
	}
	if want := []string{`turn.started {"prompt":"hello"}`, `turn.ended {"text":"fixture heard: hello","reason":"completed"}`}; !slices.Equal(got, want) {
		t.Errorf("posted %q, want %q", got, want)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	pane := exec.CommandContext(ctx, "poseidon-cli-fixture-shell.sh", workdir)
	pane.WaitDelay = time.Second
	out, _ := pane.Output()
	if want := "> hello\nfixture heard: hello\n"; string(out) != want {
		t.Errorf("the pane resumed with %q, want %q", out, want)
	}
}
