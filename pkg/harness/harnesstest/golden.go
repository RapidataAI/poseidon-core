package harnesstest

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/harness"
)

// listDeliveries cover each branch a DeliverScript takes: base and per-chat sessions, model set and
// reset, effort, fork and rewind, setup, the last attempt and an id the receipt path must clean.
func listDeliveries(h harness.Harness) map[string]harness.Delivery {
	base, chat := h.Session(""), h.Session("chat-xyz")
	return map[string]harness.Delivery{
		"base":        {Session: base, ID: "3fd0b3ac-9a1e-4c11-8b1a-000000000000"},
		"named":       {Session: chat, ID: "id-1"},
		"model":       {Session: chat, ID: "id-2", Model: "some-model", HasModel: true},
		"model-reset": {Session: chat, ID: "id-3", HasModel: true},
		"effort":      {Session: chat, ID: "id-4", Effort: "max", HasEffort: true},
		"fork-rewind": {
			Session: chat, ID: "id-5", ForkFrom: "/data/workspace", ForkAt: "u-1", RewindNonce: "nonce-zz9", RewindAt: "u-2",
		},
		"setup":        {Session: chat, ID: "id-6", Setup: "echo setup >&2\n"},
		"base-final":   {Session: base, ID: "id-7", LastAttempt: true, Model: "m'q", HasModel: true},
		"named-final":  {Session: chat, ID: "id-8", LastAttempt: true, Effort: "low", HasEffort: true},
		"unclean-id":   {Session: h.Session("chat.1:2"), ID: "id/with space"},
		"no-id":        {Session: chat},
		"base-effort":  {Session: base, ID: "id-9", Effort: "high", HasEffort: true},
		"base-setup":   {Session: base, ID: "id-10", Setup: "echo setup >&2\n"},
		"named-models": {Session: chat, ID: "id-11", Model: "other", HasModel: true, Effort: "low", HasEffort: true},
	}
}

// Describe is everything h's operator adapter emits for a fixed set of sessions and deliveries, keyed by surface.
func Describe(h harness.Harness) ([]byte, error) {
	sessions := map[string]harness.Session{}
	for _, key := range []string{"", "chat-xyz", "chat.1:2", "agent"} {
		sessions[key] = h.Session(key)
	}
	deliver := map[string]string{}
	for name, d := range listDeliveries(h) {
		deliver[name] = h.DeliverScript(d)
	}
	perSession := map[string]map[string]string{}
	for _, key := range []string{"", "chat-xyz"} {
		s := h.Session(key)
		perSession[key] = map[string]string{
			"interrupt": h.InterruptScript(s), "approve": h.ApproveScript(s), "select0": h.SelectOptionScript(s, 0),
			"select2": h.SelectOptionScript(s, 2), "compact": h.CompactScript(s), "kill": h.KillScript(s),
		}
	}
	var podEnv []harness.EnvVar
	if pe, ok := h.(harness.PodEnver); ok {
		podEnv = pe.PodEnv("some-model")
	}
	return json.MarshalIndent(map[string]any{
		"name": h.Name(), "capabilities": h.Capabilities(), "deliveryMode": h.DeliveryMode(),
		"sessions": sessions, "ready": h.ReadyScript(), "deliver": deliver, "perSession": perSession,
		"confirm": h.ConfirmScript("id-1"), "guard": h.Guard("true", "id-1"), "podEnv": podEnv,
	}, "", "  ")
}

var update = flag.Bool("harnesstest.update", false, "rewrite harness golden files instead of comparing")

// AssertGolden fails t unless h describes itself exactly as the golden file at path;
// go test -args -harnesstest.update rewrites the file instead.
func AssertGolden(t testing.TB, h harness.Harness, path string) {
	t.Helper()
	got, err := Describe(h)
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(got) {
		t.Errorf("harness %s drifted from %s:\n%s", h.Name(), path, got)
	}
}
