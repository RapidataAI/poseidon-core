package moduleapi

import (
	"context"
	"errors"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TrackedPR is one pull request core's PR tracking holds for a vessel (vessels.prs).
type TrackedPR struct {
	Provider   string // provider id
	Vessel     string
	SessionKey string // the chat in the vessel that opened it; "" is its own
	Repo       string
	Number     int // 0 while it is linked by branch alone
	Branch     string
	HeadSHA    string
	State      string // PRStateOpen, PRStateClosed or PRStateMerged; "" until an event confirmed it
	Draft      bool
	URL        string
	// Verified is true when the PR was opened by the gateway (/agent/pr/open) or verified
	// server-side; self-reported /agent/pr hook links are unverified for mutation authority.
	Verified bool
}

// TrackedPRQuery picks the vessels TrackedPRs lists: with Repo, those tracking a PR in it;
// with OutsideOrg, those holding an unmerged PR under any other owner (Unmerged: under any owner, OutsideOrg ignored); with Vessel, that one.
type TrackedPRQuery struct {
	Provider   string
	Repo       string
	OutsideOrg string
	Unmerged   bool
	Vessel     string
}

// What a PRAlert reports.
const (
	PRAlertCIFailed  = "ci-failed"
	PRAlertConflicts = "conflicts"
	// PRAlertCIPassed is news, not a problem: core notes it in the chat and wakes nobody.
	PRAlertCIPassed = "ci-passed"
)

// PRAlert is a pull request a vessel opened going red, or its CI passing, after its session ended.
type PRAlert struct {
	Provider string // required: Alert refuses an alert without one
	Repo     string
	Number   int
	URL      string
	Title    string // "" when unknown
	Kind     string // PRAlertCIFailed, PRAlertConflicts or PRAlertCIPassed
	// ClaimFix claims one automatic fix of at most max in a row and returns its number;
	// with nil core only tells the owner, and claimed false hands the PR to them.
	ClaimFix func(ctx context.Context, max int) (attempt int, claimed bool, err error)
	// Hold parks the alert while the owning chat still has a turn in flight; the provider raises
	// it again once the chat is idle and the problem still stands. With nil core delivers at once.
	Hold func(ctx context.Context) error
}

// PRStatus is a provider's word on where a pull request's lifecycle stands.
type PRStatus struct {
	State string // PRStateOpen, PRStateClosed or PRStateMerged
	Draft bool
}

// PRRef names one pull request, optionally qualified by Provider.
type PRRef struct {
	Provider string
	Repo     string
	Number   int
}

// PRResolver places refs in one pass; a ref the provider cannot place is absent.
type PRResolver func(ctx context.Context, refs []PRRef) map[PRRef]PRStatus

// NewPullRequest is the provider-neutral request to open a pull/merge request.
type NewPullRequest struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	Head  string `json:"head"`
	Base  string `json:"base"`
	Draft bool   `json:"draft"`
}

// CreatedPullRequest is the provider-neutral response when a pull/merge request is opened.
type CreatedPullRequest struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	Draft  bool   `json:"draft"`
}

// VCSProviderInfo describes the active VCS provider for error messages and agent hints.
type VCSProviderInfo struct {
	ID               string // e.g. "github", "gitlab", "forgejo"
	DisplayName      string // e.g. "GitHub", "GitLab"
	Host             string // e.g. "github.com", "gitlab.example.com"
	NotConnectedCode string // 428 JSON error code; empty defaults to "vcs_not_connected"
	SettingsHint     string // e.g. "Settings → GitHub → Connect GitHub"
}

// PRHints holds provider-specific CLI/API snippets injected into core PR-event prompts so core
// never hardcodes `gh` CLI commands or extras routes.
type PRHints struct {
	ProviderName  string
	ReadThreads   string
	Reply         string
	RequestReview string
	Checks        string
}

// PRHintsFunc supplies PRHints for a pull request ref; zero fields fall back to neutral guidance.
type PRHintsFunc func(ref PRRef) PRHints

// VCSCommitAuthor is the git commit identity returned in a workload's VCS secrets block.
type VCSCommitAuthor struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
}

// VCSWorkloadEnv is one host's credential payload in GET /agent/secrets (`vcs` array).
type VCSWorkloadEnv struct {
	Provider  string            `json:"provider,omitempty"`
	Host      string            `json:"host"`
	Username  string            `json:"username,omitempty"`
	Primary   string            `json:"primary,omitempty"`
	Tokens    map[string]string `json:"tokens,omitempty"`
	ExpiresAt string            `json:"expiresAt,omitempty"` // RFC3339
	Author    *VCSCommitAuthor  `json:"author,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Error     string            `json:"error,omitempty"`
	// Repos is every "namespace/name" the tokens reach, "namespace/*" for a whole namespace; nil is unknown.
	Repos []string `json:"repos,omitempty"`
}

// WorkloadTokenSource mints host-keyed workload VCS credentials for GET /agent/secrets.
// Frozen: new behaviour comes as optional interfaces detected by type assertion.
type WorkloadTokenSource interface {
	Info() VCSProviderInfo
	WorkloadEnv(ctx context.Context, vessel, ownerID string, fresh bool) (VCSWorkloadEnv, error)
}

// PROpener is the provider /agent/pr/open opens a pull request on, called only after the handler
// checked who acts and where; ErrPRCredentialExpired, ErrVCSUnauthorized or ErrVCSForbidden answer 428,
// ErrVCSUnavailable 503. Frozen: new behaviour comes as optional interfaces detected by type assertion.
type PROpener interface {
	// Provider describes this opener for 428 error messaging and link attribution.
	Provider() VCSProviderInfo
	// Credential is userID's connected account; ok false means none is connected.
	Credential(ctx context.Context, userID string) (cred PRCredential, ok bool, err error)
	// OpenPullRequest opens pr on repo ("owner/name" or subgroup path) as cred.
	OpenPullRequest(ctx context.Context, cred PRCredential, repo string, pr NewPullRequest) (CreatedPullRequest, error)
}

// PRRepoVisibility is an optional PROpener: /agent/pr/open adds its Session link, which names an internal
// host and chat, only to a repo RepoPublic reports private. An opener without it gets no Session line.
type PRRepoVisibility interface {
	RepoPublic(ctx context.Context, cred PRCredential, repo string) (bool, error)
}

// PRCredential is a person's account on the provider; Login is resolved at connect, never from a request.
type PRCredential struct {
	Token string
	Login string
}

var (
	// ErrPRCredentialExpired is a connection the person must renew before a PR opens as them.
	ErrPRCredentialExpired = errors.New("moduleapi: pull-request credential expired")
	// ErrVCSUnauthorized is a 401 from the VCS host refusing the person's credential.
	ErrVCSUnauthorized = errors.New("moduleapi: VCS credential unauthorized")
	// ErrVCSForbidden is a 403 from the VCS host refusing the person's credential.
	ErrVCSForbidden = errors.New("moduleapi: VCS credential forbidden")
	// ErrVCSUnavailable is a 5xx from the VCS host: its own failure, which a later retry usually clears.
	ErrVCSUnavailable = errors.New("moduleapi: VCS host error")
	// ErrInvalidPRRepo is a repository path the configured PROpener does not accept.
	ErrInvalidPRRepo = errors.New("moduleapi: invalid repository path for provider")
	// ErrNoPROpener reports that no VCS provider module or fallback opener is configured.
	ErrNoPROpener = errors.New("moduleapi: no VCS provider configured for pull requests")
)

// PRViewerRole describes how a viewer relates to an open pull request for chat-state derivation.
type PRViewerRole struct {
	// ReviewRequested is true when the viewer is explicitly requested to review the PR.
	ReviewRequested bool
	// CanActSelf is true when the viewer can review or merge the PR themselves (e.g. merge
	// permission on the repo), so the chat stays Open instead of Waiting.
	CanActSelf bool
	// ChangesRequested is true when the PR is the viewer's own, a review requests changes and no
	// reviewer is asked to look again, so the next move is the viewer's.
	ChangesRequested bool
}

// PRViewerRoles places each open PR in refs for userID; a PR with no special role is omitted.
type PRViewerRoles func(ctx context.Context, userID string, refs []PRRef) (map[PRRef]PRViewerRole, error)

// VCSProvider is what core lends the module that adapts a version-control provider,
// beyond the VCS bus that module publishes on.
type VCSProvider interface {
	// Summon starts a vessel on prompt for ownerID, labelled with source=vcs and provider.
	Summon(ctx context.Context, provider, prompt, ownerID string) (vessel string, err error)
	// LinkSpawned records that vessel works on provider/repo#number, so later events reach it.
	LinkSpawned(ctx context.Context, provider, vessel, repo string, number int, url string) error
	// TrackedPRs lists every PR of the vessels q picks, vessel by vessel.
	TrackedPRs(ctx context.Context, q TrackedPRQuery) ([]TrackedPR, error)
	// Alert tells the vessel tracking a's PR, and the chat that opened it, that the PR went
	// red or its CI passed; a PR no vessel tracks is a no-op.
	Alert(ctx context.Context, a PRAlert) error
	// HearsCheckSuites reports whether a subscriber on the VCS bus wants completed check suites.
	HearsCheckSuites() bool
	// HearsPipelines reports whether a subscriber on the VCS bus wants pipeline runs and jobs.
	HearsPipelines() bool
	// AllowedNamespaces returns the configured VCS org/group namespaces PRs may target.
	AllowedNamespaces() []string
	// PrimaryNamespace returns the first configured VCS org/group namespace, or "".
	PrimaryNamespace() string
	// Hints returns the active PR CLI/API hints for ref.
	Hints(ref PRRef) PRHints
	// ResolvePRs registers, during Provision, what core's draft-PR Inbox bucket asks about a
	// draft PR: one placed merged, closed or out of draft leaves the bucket. One module may.
	ResolvePRs(fn PRResolver)
	// OpenPRs registers, during Provision, the PROpener /agent/pr/open calls to open pull requests.
	// Requires Manifest.VCSProvider; nil or a second panics/fails.
	OpenPRs(opener PROpener)
	// RegisterHints registers, during Provision, provider or PR-UX prompt hints merged in registration order.
	RegisterHints(fn PRHintsFunc)
	// RegisterWorkloadTokens registers, during Provision, a host-keyed workload token source for /agent/secrets.
	// Requires Manifest.VCSProvider; duplicate normalized hosts fail the module.
	RegisterWorkloadTokens(src WorkloadTokenSource)
	// PublishWorkloadSecret writes a managed workload-token Secret in the sessions namespace.
	PublishWorkloadSecret(ctx context.Context, name string, owner *metav1.OwnerReference, data map[string][]byte) error
	// DeleteWorkloadSecret removes a managed workload-token Secret in the sessions namespace.
	DeleteWorkloadSecret(ctx context.Context, name string) error
	// PRViewerRoles registers, during Provision, what core asks about open PRs for a reader
	// so chats awaiting their own review or merge do not read as Waiting. One module may.
	PRViewerRoles(fn PRViewerRoles)
}
