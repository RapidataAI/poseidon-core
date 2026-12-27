package productitems

// PR is a pull request a vessel opened (a prs row).
type PR struct {
	Provider   string `json:"provider,omitempty"`
	Repo       string `json:"repo"`
	Branch     string `json:"branch,omitempty"`
	Number     int    `json:"number"`
	SessionKey string `json:"sessionKey,omitempty"`
	HeadSHA    string `json:"headSHA,omitempty"`
	State      string `json:"state,omitempty"`
	Draft      bool   `json:"draft,omitempty"`
	URL        string `json:"url,omitempty"`
	Verified   bool   `json:"verified,omitempty"`
}
