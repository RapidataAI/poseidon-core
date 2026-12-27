// Package harnesstest is the contract suite for a harness: Check its descriptor, adapter and directory agree,
// Shims its hooks emit the canonical events, and AssertGolden its operator surface matches a golden file.
package harnesstest

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/harness"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Check fails t wherever descriptor d, its Adapter and the harness directory dir disagree, or the directory
// would fail a release lint (harness.LintDir).
func Check(t testing.TB, d moduleapi.Harness, dir string) {
	t.Helper()
	if err := harness.LintDir(dir); err != nil {
		t.Errorf("%s: %v", d.ID, err)
	}
	m, err := harness.ReadManifest(dir)
	if err != nil {
		t.Fatalf("%s: %v", d.ID, err)
	}
	a := d.Adapter
	for _, rule := range []struct {
		broken bool
		what   string
	}{
		{a == nil, "the descriptor has no Adapter"},
		{a != nil && a.Name() != d.ID, "the Adapter is named otherwise"},
		{a != nil && harness.Validate(a) != nil, "the Adapter fails harness.Validate"},
		{slices.ContainsFunc(d.TranscriptStores, func(s string) bool { return !stored(m.TranscriptStores, s) }),
			"a descriptor TranscriptStore is no transcriptStores entry of harness.json"},
	} {
		if rule.broken {
			t.Errorf("%s: %s", d.ID, rule.what)
		}
	}
}

func stored(globs []string, store string) bool {
	store = strings.TrimSuffix(store, "/")
	return slices.ContainsFunc(globs, func(g string) bool {
		ok, _ := path.Match(strings.TrimSuffix(g, "/"), store)
		return ok
	})
}

// Shim is one native hook payload and the canonical events a harness's hook command hands poseidon-event for it.
type Shim struct {
	Name string
	// Command runs under /bin/sh with Native on stdin, poseidon-event on PATH and at $POSEIDON_BIN.
	Command string
	Native  string
	// Reply is what poseidon-event prints for a tool event, such as a Decision.
	Reply string
	Want  []Emitted
	// Stdout, when set, is what Command must print (a CLI's own decision format).
	Stdout string
}

// Emitted is one poseidon-event call; Data is compared on the canonical fields alone.
type Emitted struct {
	Event harness.Event
	Data  harness.EventData
}

// Shims runs each shim against a recording poseidon-event and fails t on the first difference.
func Shims(t *testing.T, shims []Shim) {
	t.Helper()
	for _, s := range shims {
		t.Run(s.Name, func(t *testing.T) {
			bin := t.TempDir()
			rec := filepath.Join(bin, "events")
			fake := "#!/bin/sh\nprintf '%s\\t%s\\n' \"$1\" \"$(tr -d '\\n')\" >>\"$HARNESSTEST_EVENTS\"\n" +
				"case \"$1\" in tool.started | tool.finished) printf '%s' \"$HARNESSTEST_REPLY\" ;; esac\nexit 0\n"
			if err := os.WriteFile(filepath.Join(bin, "poseidon-event"), []byte(fake), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("/bin/sh", "-c", `PATH="$POSEIDON_BIN:$PATH"; `+s.Command)
			cmd.Stdin = strings.NewReader(s.Native)
			cmd.Env = append(os.Environ(), "POSEIDON_BIN="+bin,
				"HARNESSTEST_EVENTS="+rec, "HARNESSTEST_REPLY="+s.Reply)
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%s: %v", s.Command, err)
			}
			if s.Stdout != "" && strings.TrimSpace(string(out)) != s.Stdout {
				t.Errorf("stdout %s, want %s", out, s.Stdout)
			}
			if got, want := recorded(t, rec), normalized(t, s.Want); !reflect.DeepEqual(got, want) {
				t.Errorf("poseidon-event got\n%s\nwant\n%s", dump(got), dump(want))
			}
		})
	}
}

func recorded(t *testing.T, file string) []Emitted {
	t.Helper()
	f, err := os.Open(file)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []Emitted
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		ev, body, _ := strings.Cut(sc.Text(), "\t")
		e := Emitted{Event: harness.Event(ev)}
		// The shim's own fields beside the canonical ones are its business, so a mistyped one is too.
		_ = json.Unmarshal([]byte(body), &e.Data)
		out = append(out, canonical(t, e))
	}
	return out
}

func normalized(t *testing.T, es []Emitted) []Emitted {
	out := make([]Emitted, 0, len(es))
	for _, e := range es {
		out = append(out, canonical(t, e))
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// canonical round-trips e's data through JSON, so numbers and maps compare as decoded.
func canonical(t *testing.T, e Emitted) Emitted {
	b, err := json.Marshal(e.Data)
	if err != nil {
		t.Fatal(err)
	}
	var d harness.EventData
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	if len(d.Usage) > 0 {
		var u any
		_ = json.Unmarshal(d.Usage, &u)
		d.Usage, _ = json.Marshal(u)
	}
	return Emitted{Event: e.Event, Data: d}
}

func dump(es []Emitted) string {
	var b strings.Builder
	for _, e := range es {
		j, _ := json.Marshal(e.Data)
		b.WriteString(string(e.Event) + " " + string(j) + "\n")
	}
	return b.String()
}
