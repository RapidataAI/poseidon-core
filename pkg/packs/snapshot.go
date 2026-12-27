package packs

// Ref is one pinned pack a bundle is built from. Rev 0 is the image's copy.
type Ref struct {
	Name     string `json:"name"`
	Scope    string `json:"scope"`
	Rev      int64  `json:"rev"`
	SHA256   string `json:"sha256,omitempty"`
	Required bool   `json:"required"`
}

// Snapshot is the GET /agent/snapshot body. Platform is never listed: the image always carries it.
type Snapshot struct {
	Image string `json:"image"`
	// Bundle is the tree hash of what GET /agent/packs serves this vessel; "" while a required pack has none.
	Bundle   string    `json:"bundle,omitempty"`
	Settings *Settings `json:"settings,omitempty"`
	// Profile narrows the workspace of a module-spawned vessel (moduleapi.Profile); nil is a full one.
	Profile *Profile `json:"profile,omitempty"`
	// Features are the modules and core integrations a requires: gates on.
	Features []string `json:"features"`
}

// Settings are the owner's personal settings pinned in the snapshot.
type Settings struct {
	OutputStyle        string `json:"outputStyle"`
	NotifyTerminal     bool   `json:"notifyTerminal"`
	DisableAutoCompact bool   `json:"disableAutoCompact"`
	AutoCompactWindow  int32  `json:"autoCompactWindow"`
	ProgressUpdates    bool   `json:"progressUpdates"`
}
