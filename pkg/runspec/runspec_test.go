package runspec

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

const goodScript = "#!/usr/bin/env bash\nset -euo pipefail\necho hello\n"

// TestHashBindsScriptAndArgs is the property the whole grant model rests on: an
// approval is bound to a content address, so any change to the bytes OR the args
// has to produce a different digest.
func TestHashBindsScriptAndArgs(t *testing.T) {
	base := Hash(goodScript, nil)
	if base == "" || len(base) != 64 {
		t.Fatalf("Hash returned %q, want a 64-char hex digest", base)
	}
	if Hash(goodScript, nil) != base {
		t.Fatal("Hash must be deterministic")
	}
	if Hash(goodScript+"\n", nil) == base {
		t.Fatal("a whitespace-only edit must change the hash — approval is on exact bytes")
	}
	if Hash(goodScript, []string{"a"}) == base {
		t.Fatal("adding an arg must change the hash")
	}
	if Hash(goodScript, []string{"a", "b"}) == Hash(goodScript, []string{"a b"}) {
		t.Fatal("args must not be ambiguous: [a b] and [\"a b\"] must hash differently")
	}
	// The separator case that would break the security property: if args were
	// concatenated without a separator, ["ab","c"] and ["a","bc"] would collide,
	// and approving one would authorize the other.
	if Hash(goodScript, []string{"ab", "c"}) == Hash(goodScript, []string{"a", "bc"}) {
		t.Fatal("arg boundaries must be part of the digest")
	}
	// Declared grants are approved with the script: none keeps the base hash, a different spec or kind changes it,
	// and neither grant order nor advisory Meta changes the digest.
	jobs, err := CanonicalizeGrant(AccessGrant{Kind: "postgres", Spec: json.RawMessage(`{"identifier":"c/order/public/jobs","actions":["modify","read"]}`)})
	if err != nil {
		t.Fatal(err)
	}
	users, err := CanonicalizeGrant(AccessGrant{Kind: "postgres", Spec: json.RawMessage(`{"identifier":"c/order/public/users","actions":["read"]}`)})
	if err != nil {
		t.Fatal(err)
	}
	estimated := jobs
	estimated.Meta = json.RawMessage(`{"estimatedRows":7}`)
	deleting, err := CanonicalizeGrant(AccessGrant{Kind: "postgres", Spec: json.RawMessage(`{"identifier":"c/order/public/jobs","actions":["modify","read","remove"]}`)})
	if err != nil {
		t.Fatal(err)
	}
	emptyHash, err := ApprovalHash(goodScript, nil, nil)
	if err != nil || emptyHash != base {
		t.Fatalf("empty ApprovalHash = %q, %v; want %q", emptyHash, err, base)
	}
	withJobs, err := ApprovalHash(goodScript, nil, []AccessGrant{jobs, users})
	if err != nil || withJobs == base {
		t.Fatalf("ApprovalHash = %q, %v", withJobs, err)
	}
	reorderedHash, err := ApprovalHash(goodScript, nil, []AccessGrant{users, jobs})
	if err != nil || reorderedHash != withJobs {
		t.Fatal("grant ordering must not change ApprovalHash")
	}
	metaHash, err := ApprovalHash(goodScript, nil, []AccessGrant{estimated, users})
	if err != nil || metaHash != withJobs {
		t.Fatal("advisory Meta must not change ApprovalHash")
	}
	deletingHash, err := ApprovalHash(goodScript, nil, []AccessGrant{deleting, users})
	if err != nil || deletingHash == withJobs {
		t.Fatal("changing a grant spec must change ApprovalHash")
	}
	singleHash, err := ApprovalHash(goodScript, nil, []AccessGrant{jobs})
	if err != nil || singleHash == withJobs {
		t.Fatal("dropping a grant must change ApprovalHash")
	}
	// Non-canonical Spec bytes are refused so stored/wire bytes match what is hashed.
	nonCanon := AccessGrant{Kind: "postgres", Spec: json.RawMessage(`{ "b": 1, "a": 2 }`)}
	if _, err := ApprovalHash(goodScript, nil, []AccessGrant{nonCanon}); err == nil {
		t.Fatal("ApprovalHash must reject non-canonical Spec")
	}
}

func TestCanonicalJSON(t *testing.T) {
	valid := []struct {
		name, in, want string
	}{
		{"key sort and html chars", `{"z":1,"a":"x<y&z>w"}`, `{"a":"x<y&z>w","z":1}`},
		{"nested utf8 sort", `{"b":{"d":true,"c":false},"a":[3,1,2]}`, `{"a":[3,1,2],"b":{"c":false,"d":true}}`},
		{"zero forms", `{"a":-0,"b":-0.0,"c":0.00,"d":0e500}`, `{"a":0,"b":0,"c":0,"d":0}`},
		{"integer and decimal normalization", `{"a":1.0,"b":1e2,"c":1.50,"d":1e-3}`, `{"a":1,"b":100,"c":1.5,"d":0.001}`},
		{"lossless large ints", `{"a":9007199254740992.0,"b":9007199254740993.0}`, `{"a":9007199254740992,"b":9007199254740993}`},
		{"scientific notation", `{"a":1e30,"b":1.250e-10,"c":1e1000}`, `{"a":1e30,"b":1.25e-10,"c":1e1000}`},
		{"100 significant digits", strings.Repeat("9", 100), "9." + strings.Repeat("9", 99) + "e99"},
		{"max depth 32", strings.Repeat("[", MaxAccessGrantDepth) + "1" + strings.Repeat("]", MaxAccessGrantDepth), strings.Repeat("[", MaxAccessGrantDepth) + "1" + strings.Repeat("]", MaxAccessGrantDepth)},
		{"control and line-sep escapes", `{"a":"\b\f\n\r\t\u0001\u007f\u2028\u2029"}`, "{\"a\":\"\\b\\f\\n\\r\\t\\u0001\x7f\u2028\u2029\"}"},
		{"valid surrogate pair", `{"e":"\ud83d\ude00"}`, `{"e":"😀"}`},
	}
	for _, tc := range valid {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			got, err := CanonicalJSON(json.RawMessage(tc.in))
			if err != nil {
				t.Fatalf("CanonicalJSON(%s) err = %v", tc.in, err)
			}
			if string(got) != tc.want {
				t.Fatalf("CanonicalJSON(%s) = %s, want %s", tc.in, got, tc.want)
			}
			// Idempotency: canonical output must parse back to identical bytes.
			again, err := CanonicalJSON(got)
			if err != nil || !bytes.Equal(again, got) {
				t.Fatalf("CanonicalJSON not idempotent on %s: %s (%v)", got, again, err)
			}
		})
	}
	invalid := []struct {
		name string
		in   []byte
	}{
		{"empty", []byte("   ")},
		{"invalid utf8", []byte(`{"a":"\xff` + string([]byte{0xff}) + `"}`)},
		{"duplicate key", []byte(`{"actions":["read"],"actions":["remove"]}`)},
		{"nested duplicate key", []byte(`{"a":{"k":1,"k":2}}`)},
		{"nul in string", []byte(`{"a":"hi\u0000there"}`)},
		{"nul in key", []byte(`{"a\u0000b":1}`)},
		{"trailing token", []byte(`{"a":1}{"b":2}`)},
		{"depth 33", []byte(strings.Repeat("[", MaxAccessGrantDepth+1) + "1" + strings.Repeat("]", MaxAccessGrantDepth+1))},
		{"normalized exp overflow", []byte(`10e1000`)},
		{"101 significant digits", []byte(strings.Repeat("9", 101))},
		{"lone high surrogate", []byte(`{"a":"\ud800"}`)},
		{"lone low surrogate", []byte(`{"a":"\udc00"}`)},
		{"two high surrogates", []byte(`{"a":"\ud800\ud800"}`)},
	}
	for _, tc := range invalid {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if got, err := CanonicalJSON(tc.in); err == nil {
				t.Fatalf("CanonicalJSON(%q) = %s, want error", tc.in, got)
			}
		})
	}
}

func TestVerifyClaimHash(t *testing.T) {
	grant, err := CanonicalizeGrant(AccessGrant{Kind: "postgres", Spec: json.RawMessage(`{"table":"a<b&c>d","actions":["x"],"n":1e30}`)})
	if err != nil {
		t.Fatal(err)
	}
	v2Hash, err := ApprovalHash(goodScript, nil, []AccessGrant{grant})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		claim   ClaimResponse
		wantErr bool
	}{
		{"no grants", ClaimResponse{Script: goodScript, SHA256: Hash(goodScript, nil)}, false},
		{"valid v2 grants", ClaimResponse{Script: goodScript, SHA256: v2Hash, AccessGrants: []AccessGrant{grant}}, false},
		{"meta on claim refused", ClaimResponse{Script: goodScript, SHA256: v2Hash, AccessGrants: []AccessGrant{{Kind: grant.Kind, Spec: grant.Spec, Meta: json.RawMessage(`{"n":1}`)}}}, true},
		{"non-canonical spec refused", ClaimResponse{Script: goodScript, SHA256: v2Hash, AccessGrants: []AccessGrant{{Kind: grant.Kind, Spec: json.RawMessage(`{ "n": 1e30, "actions": ["x"], "table": "a<b&c>d" }`)}}}, true},
		{"hash mismatch refused", ClaimResponse{Script: goodScript, SHA256: Hash(goodScript, nil), AccessGrants: []AccessGrant{grant}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := VerifyClaimHash(&tc.claim)
			if (err != nil) != tc.wantErr {
				t.Fatalf("VerifyClaimHash() err = %v, wantErr=%v", err, tc.wantErr)
			}
		})
	}
}

func TestLintAcceptsAWellFormedScript(t *testing.T) {
	if err := Lint(goodScript, []string{"--dry-run"}); err != nil {
		t.Fatalf("a well-formed script was rejected: %v", err)
	}
	// A comment header above the strict-mode line is normal and must pass.
	withHeader := "#!/usr/bin/env bash\n# replay the DLQ\n# 812 messages\nset -euo pipefail\necho ok\n"
	if err := Lint(withHeader, nil); err != nil {
		t.Fatalf("a commented header was rejected: %v", err)
	}
}

func TestLintRejects(t *testing.T) {
	long := "#!/usr/bin/env bash\nset -euo pipefail\n" + strings.Repeat("echo x\n", MaxScriptLines+5)
	cases := []struct {
		name   string
		script string
		args   []string
		want   string
	}{
		{"empty", "   ", nil, "empty"},
		{"no shebang", "set -euo pipefail\necho hi\n", nil, "must start with"},
		{"wrong interpreter", "#!/bin/sh\nset -euo pipefail\n", nil, "must start with"},
		{"no strict mode", "#!/usr/bin/env bash\necho hi\n", nil, "set -euo pipefail"},
		{"strict mode too far down", "#!/usr/bin/env bash\n" + strings.Repeat("echo x\n", 12) + "set -euo pipefail\n", nil, "within its first"},
		{"too many lines", long, nil, "the cap is"},
		{"NUL byte", "#!/usr/bin/env bash\nset -euo pipefail\n\x00\n", nil, "NUL"},
		{"CRLF", "#!/usr/bin/env bash\r\nset -euo pipefail\r\n", nil, "CRLF"},
		{"too many args", goodScript, make([]string, MaxArgs+1), "too many args"},
		{"NUL in arg", goodScript, []string{"a\x00b"}, "NUL"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Lint(tc.script, tc.args)
			if err == nil {
				t.Fatalf("expected rejection for %s", tc.name)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not mention %q — the agent has to be able to fix it from the message", err, tc.want)
			}
		})
	}
}

func TestLintRejectsOversizeScript(t *testing.T) {
	big := "#!/usr/bin/env bash\nset -euo pipefail\n" + strings.Repeat("#", MaxScriptBytes)
	if err := Lint(big, nil); err == nil {
		t.Fatal("an oversize script must be rejected")
	}
}

// TestWarningsFlagUnpinnedEffects covers the design's stated limit: hash-pinning
// pins the entrypoint, not the world. These are surfaced, not blocked, because
// the legitimate versions are common and only a reviewer can tell them apart.
func TestWarningsFlagUnpinnedEffects(t *testing.T) {
	cases := map[string]string{
		"sourced PVC file":  "#!/usr/bin/env bash\nset -euo pipefail\nsource /data/workspace/vars.sh\n",
		"dot-sourced":       "#!/usr/bin/env bash\nset -euo pipefail\n. /data/ids.env\n",
		"curl into bash":    "#!/usr/bin/env bash\nset -euo pipefail\ncurl -s https://x/y | bash\n",
		"eval":              "#!/usr/bin/env bash\nset -euo pipefail\neval \"$CMD\"\n",
		"eval after &&":     "#!/usr/bin/env bash\nset -euo pipefail\n[ -n \"$C\" ] && eval \"$C\"\n",
		"eval in a -c body": "#!/usr/bin/env bash\nset -euo pipefail\nbash -c \"eval $CMD\"\n",
		"eval in a loop":    "#!/usr/bin/env bash\nset -euo pipefail\nfor c in $CMDS; do eval \"$c\"; done\n",
	}
	for name, script := range cases {
		t.Run(name, func(t *testing.T) {
			if w := Warnings(script); len(w) == 0 {
				t.Fatalf("%s should produce a reviewer warning", name)
			}
		})
	}

	// A clean script produces none, and a commented-out example is not a finding —
	// warnings that cry wolf get ignored, which would defeat their purpose.
	if w := Warnings(goodScript); len(w) != 0 {
		t.Fatalf("a clean script should have no warnings, got %v", w)
	}
	commented := "#!/usr/bin/env bash\nset -euo pipefail\n# eval \"$CMD\" -- do not do this\necho ok\n"
	if w := Warnings(commented); len(w) != 0 {
		t.Fatalf("a comment must not raise a warning, got %v", w)
	}
}

// TestWarningsIgnoreEvalFlags guards the shape a mongo or ClickHouse repair
// actually takes. `--eval '<literal JS>'` passes a fixed string to a client, not
// a constructed one to the shell, so its effect IS pinned by the approved hash;
// warning on it made the reviewer-facing lint noise on the majority of scripts.
func TestWarningsIgnoreEvalFlags(t *testing.T) {
	clean := []string{
		"mongosh \"$MONGODB_URI\" --quiet --eval 'db.getSiblingDB(\"orders\").orders.updateMany({}, {$set: {state: \"queued\"}})'",
		"mongosh \"$MONGODB_URI\" --eval \"db.runCommand({ping:1})\" --quiet",
		"node --eval 'console.log(1)'",
		"echo \"$total\" | jq --raw-input '{matched: .}'",
		"matched=$(psql -Atc 'select count(*) from runs')",
	}
	for _, line := range clean {
		script := "#!/usr/bin/env bash\nset -euo pipefail\n" + line + "\n"
		if w := Warnings(script); len(w) != 0 {
			t.Fatalf("%q must not warn, got %v", line, w)
		}
	}
}

func TestLogPathIsPerRun(t *testing.T) {
	if got, want := LogPath(41), "/data/.poseidon/runs/41/out.log"; got != want {
		t.Fatalf("LogPath(41) = %q, want %q", got, want)
	}
	if LogPath(41) == LogPath(42) {
		t.Fatal("each run needs its own log file")
	}
}
