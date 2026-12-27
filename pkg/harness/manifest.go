package harness

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ManifestFile is the file every harness directory carries (docs/design/harness-contract.md).
const ManifestFile = "harness.json"

// ManifestAPIVersion is the harness.json shape this platform reads; a file without apiVersion is this one.
const ManifestAPIVersion = 1

// Manifest is a harness directory's harness.json, every field any reader in the pod takes from it.
type Manifest struct {
	APIVersion int `json:"apiVersion"`
	// ProcessName is the agent's process, signalled to flush before the pod stops.
	ProcessName string `json:"processName,omitempty"`
	// TranscriptStores are paths under DATA_DIR archived in each turn-end snapshot.
	TranscriptStores []string `json:"transcriptStores,omitempty"`
	// AuthFiles are deleted when the vessel changes owner: relative to DATA_DIR, or to HOME under "~/".
	AuthFiles []string `json:"authFiles,omitempty"`
	// RendersContext: the directory's render-settings lays out rules and skills, so core writes no AGENTS.md.
	RendersContext bool `json:"rendersContext,omitempty"`
	// Events are the canonical events its shim hands poseidon-event.
	Events []Event `json:"events"`
	// StreamsChat: the harness posts its own chat turns, so poseidon-event sends no prompt or reply text.
	StreamsChat bool `json:"streamsChat,omitempty"`
	// NoticeFiles are vendor consent caches under DATA_DIR, deleted unless a person accepted them.
	NoticeFiles []string `json:"noticeFiles,omitempty"`
	// MCPToolName spells an MCP tool as the CLI names it, with {server} and {tool}; "" leaves MCP tools unrecognised.
	MCPToolName string `json:"mcpToolName,omitempty"`
	// InferenceEnv are the variables that point the CLI's own inference at another endpoint or key; a
	// command that sets one and runs ProcessName is refused.
	InferenceEnv []string `json:"inferenceEnv,omitempty"`
	// ContextFiles are the repo docs the CLI reads besides AGENTS.md; the repo-doc loader names them too.
	ContextFiles []string `json:"contextFiles,omitempty"`
	// RepoDocsOn is the event whose printed context (a repo's agent doc, lessons) the shim hands the model:
	// tool.started (default) or tool.finished, for a CLI that adds context only after a tool ran.
	RepoDocsOn Event `json:"repoDocsOn,omitempty"`
}

// ParseManifest reads harness.json. A vessel reads it leniently: no apiVersion is 1 and unknown keys are
// ignored, so a directory written for a newer platform still boots. strict (release lint) refuses both.
func ParseManifest(b []byte, strict bool) (Manifest, error) {
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(b))
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(&m); err != nil {
		return m, fmt.Errorf("%s: %w", ManifestFile, err)
	}
	if m.APIVersion == 0 && !strict {
		m.APIVersion = ManifestAPIVersion
	}
	if m.APIVersion != ManifestAPIVersion {
		return m, fmt.Errorf("%s: apiVersion %d, this platform reads %d", ManifestFile, m.APIVersion, ManifestAPIVersion)
	}
	return m, nil
}

// ReadManifest reads dir's harness.json leniently, as a vessel does.
func ReadManifest(dir string) (Manifest, error) {
	b, err := os.ReadFile(filepath.Join(dir, ManifestFile))
	if err != nil {
		return Manifest{}, err
	}
	return ParseManifest(b, false)
}

// dirExecutables are the files of a harness directory core runs, by name.
var dirExecutables = []string{"boot", "render-mcp", "render-settings", "title", "suggest", "classify-turn",
	"prepare-workdir", "restore"}

// LintDir checks a harness directory as a release would ship it: harness.json strict, its events known and
// once each, and every executable core runs present where a field relies on it and executable where present.
func LintDir(dir string) error {
	b, err := os.ReadFile(filepath.Join(dir, ManifestFile))
	if err != nil {
		return err
	}
	m, err := ParseManifest(b, true)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range m.Events {
		if !e.Known() {
			errs = append(errs, fmt.Errorf("%s: unknown event %q", ManifestFile, e))
		}
	}
	if len(slices.Compact(slices.Sorted(slices.Values(m.Events)))) != len(m.Events) {
		errs = append(errs, fmt.Errorf("%s: an event is listed twice", ManifestFile))
	}
	for _, e := range []Event{TurnStarted, TurnEnded} {
		if !slices.Contains(m.Events, e) {
			errs = append(errs, fmt.Errorf("%s: events lacks %s", ManifestFile, e))
		}
	}
	spelled := strings.Count(m.MCPToolName, "{server}") == 1 && strings.Count(m.MCPToolName, "{tool}") == 1
	if m.MCPToolName != "" && !spelled {
		errs = append(errs, fmt.Errorf("%s: mcpToolName must name {server} and {tool} once each", ManifestFile))
	}
	if m.RepoDocsOn != "" && m.RepoDocsOn != ToolStarted && m.RepoDocsOn != ToolFinished {
		errs = append(errs, fmt.Errorf("%s: repoDocsOn must be %s or %s", ManifestFile, ToolStarted, ToolFinished))
	}
	required := map[string]string{"boot": "every harness names its wrapper from boot"}
	if m.RendersContext {
		required["render-settings"] = "rendersContext is set"
	}
	for _, name := range dirExecutables {
		st, err := os.Stat(filepath.Join(dir, name))
		switch {
		case errors.Is(err, os.ErrNotExist) && required[name] != "":
			errs = append(errs, fmt.Errorf("%s is missing: %s", name, required[name]))
		case err == nil && (!st.Mode().IsRegular() || st.Mode()&0o111 == 0):
			errs = append(errs, fmt.Errorf("%s is not an executable file, so core would skip it", name))
		}
	}
	return errors.Join(errs...)
}
