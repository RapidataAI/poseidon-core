// Package agentconfig is the harness-neutral agent config poseidon-init writes at boot and hands to a
// harness directory's render-settings on stdin (docs/design/harness-contract.md).
package agentconfig

import "path/filepath"

// File is where poseidon-init leaves the config, relative to DATA_DIR.
const File = ".poseidon/agent-config.json"

// Path is the config file under dataDir.
func Path(dataDir string) string { return filepath.Join(dataDir, filepath.FromSlash(File)) }

// Config is everything a harness needs to render its own settings and context.
type Config struct {
	Harness            string `json:"harness"`
	AgentMode          string `json:"agentMode"` // build | plan
	DashboardQuestions bool   `json:"dashboardQuestions"`
	AutoApproveMCP     bool   `json:"autoApproveMCP"`
	// MemoryDir is the one directory every project shares; "" means no shared memory.
	MemoryDir string   `json:"memoryDir,omitempty"`
	OTel      *OTel    `json:"otel,omitempty"`
	User      User     `json:"user"`
	Profile   *Profile `json:"profile,omitempty"`
	Workspace string   `json:"workspace"`
	Skills    []Skill  `json:"skills"`
	Rules     []Rule   `json:"rules"`
}

// OTel is set only when the operator stamped an agent trace endpoint on the pod.
type OTel struct {
	Endpoint           string `json:"endpoint"`
	ResourceAttributes string `json:"resourceAttributes"`
	CaptureContent     bool   `json:"captureContent"`
}

// User are the owner's settings from the snapshot.
type User struct {
	OutputStyle        string `json:"outputStyle"`
	NotifyTerminal     bool   `json:"notifyTerminal"`
	DisableAutoCompact bool   `json:"disableAutoCompact"`
	AutoCompactWindow  int    `json:"autoCompactWindow"` // 0 leaves the harness its default
	ProgressUpdates    bool   `json:"progressUpdates"`
}

// Profile narrows a module-spawned vessel; nil is a full one.
type Profile struct {
	DenyTools []string `json:"denyTools"` // as the pack wrote them
	Web       bool     `json:"web"`
}

// Skill is one installed skill; Listed is false for a skill kept out of the skill list.
type Skill struct {
	Name   string `json:"name"`
	Dir    string `json:"dir"`
	Listed bool   `json:"listed"`
}

// Rule is one pack rule under the file name it installs as; User marks a user-scope pack's.
type Rule struct {
	File string `json:"file"`
	Body string `json:"body"`
	User bool   `json:"user"`
}
