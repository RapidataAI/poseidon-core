package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/plumbing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/prlink"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// PROpener and PRCredential alias moduleapi's version-control opener contract.
type (
	PROpener     = moduleapi.PROpener
	PRCredential = moduleapi.PRCredential
)

// ErrPRCredentialExpired is a connection the person must renew before a PR opens as them.
var ErrPRCredentialExpired = moduleapi.ErrPRCredentialExpired

// ErrInvalidPRRepo is a repository path the configured PROpener does not accept (mapped to 400).
var ErrInvalidPRRepo = moduleapi.ErrInvalidPRRepo

// VCSNotConnectedCode is the default 428 JSON error code when no provider-specific code is set.
const VCSNotConnectedCode = "vcs_not_connected"

// VCSNotConfiguredCode is the 501 JSON error code when no VCS provider is configured at all.
const VCSNotConfiguredCode = "vcs_not_configured"

// chatAuthorResolver resolves who opened a calling chat on a vessel.
type chatAuthorResolver interface {
	ChatAuthorBySourceKey(ctx context.Context, source, externalKey string) (string, bool, error)
}

// prChatResolver resolves the calling chat's author and whether its PRs open ready.
type prChatResolver interface {
	ChatPROpenerBySourceKey(ctx context.Context, source, externalKey string) (userID string, openReady, ok bool, err error)
}

// PROpenHandler serves POST /agent/pr/open as the calling chat's author using Opener.
// Without a usable owner credential it returns 428; there is no bot fallback.
type PROpenHandler struct {
	Router *vessel.Router
	// Opener resolves the owner's credential and opens the PR; nil refuses every request with 428.
	Opener PROpener
	// Chats resolves the calling session's own author; nil attributes to the vessel owner.
	Chats prChatResolver
	// AllowedNamespaces lists org/group namespaces PRs may target besides the owner's own account.
	AllowedNamespaces []string
	// Linked hears the PR this links; nil skips.
	Linked prlink.LinkedPublisher
	// SessionBase is the dashboard's origin a PR body's Session line links under; "" adds no line.
	SessionBase string
}

// PROpenRequest is the JSON body for opening a pull/merge request on a pushed branch.
type PROpenRequest struct {
	Repo       string `json:"repo"` // "owner/name" or "group/subgroup/name"
	Title      string `json:"title"`
	Body       string `json:"body"`
	Head       string `json:"head"` // branch holding the change, already pushed
	Base       string `json:"base"` // branch to merge into
	Draft      *bool  `json:"draft,omitempty"`
	SessionKey string `json:"sessionKey"` // per-chat session that owns this PR, optional
	// WaitsFor is required, [] when the PR waits for nothing: an order kept only in prose merges out of turn.
	WaitsFor []moduleapi.PRWait `json:"waitsFor"`
}

// PROpenResponse tells the vessel what was created and as whom.
type PROpenResponse struct {
	URL         string `json:"url"`
	Number      int    `json:"number"`
	Draft       bool   `json:"draft"`
	Author      string `json:"author,omitempty"`
	Attributed  bool   `json:"attributed"`
	ReadyReason string `json:"readyReason,omitempty"`
	// WaitsForError says the PR opened but no module recorded its waitsFor, so nothing holds its merge.
	WaitsForError string `json:"waitsForError,omitempty"`
	// BodyAppended is the line the gateway added to the body; a public repo's PR gets none.
	BodyAppended string `json:"bodyAppended,omitempty"`
}

// ReadyByDesign is the ReadyReason of a chat that opens its PRs ready for review.
const ReadyByDesign = "this chat opens its PRs ready for review by design (an unattended chat: nobody watches it to " +
	"mark them ready), so draft was overridden; do not convert the PR back to draft"

const maxPROpenBody = 256 << 10

// waitsForHint is the 400 an open without waitsFor gets, so the agent can retry at once.
const waitsForHint = `waitsFor is required: the pull requests this one must not merge before, as ` +
	`[{"repo":"owner/name","number":12,"needs":"merged"}] (a branch instead of a number while that PR is ` +
	`not open yet; needs "deployed" when it needs the change running), or [] when it waits for none`

// headBranch is a PR head's branch; ok is false for a fork's "owner:branch".
func headBranch(head string) (branch string, ok bool) {
	if _, branch, fork := strings.Cut(head, ":"); fork {
		return branch, false
	}
	return head, true
}

// checkPRWaits refuses a request without waitsFor or with an entry normalizePRWaits refuses.
func checkPRWaits(req PROpenRequest) error {
	if req.WaitsFor == nil {
		return errors.New(waitsForHint)
	}
	return normalizePRWaits(req.WaitsFor, req.Repo, req.Head)
}

// normalizePRWaits trims waits and refuses one without a repo, without exactly one of a number or a
// valid branch, with an unknown need, or naming the PR's own branch.
func normalizePRWaits(waits []moduleapi.PRWait, repo, head string) error {
	own, sameRepo := headBranch(head)
	for i := range waits {
		w := &waits[i]
		w.Repo, w.Branch, w.Needs = strings.TrimSpace(w.Repo), strings.TrimSpace(w.Branch), strings.TrimSpace(w.Needs)
		if _, ok := parsePRRepo(w.Repo); !ok {
			return fmt.Errorf("waitsFor[%d]: repo must be owner/name", i)
		}
		switch {
		case w.Number < 0 || w.Number > math.MaxInt32 || (w.Number > 0) == (w.Branch != ""):
			return fmt.Errorf("waitsFor[%d]: name the pull request by number or, while it is not open yet, by branch", i)
		case w.Branch != "" && plumbing.NewBranchReferenceName(w.Branch).Validate() != nil:
			return fmt.Errorf("waitsFor[%d]: %q is not a branch name", i, w.Branch)
		case w.Needs != moduleapi.PRNeedsMerged && w.Needs != moduleapi.PRNeedsDeployed:
			return fmt.Errorf(`waitsFor[%d]: needs is "merged" or "deployed"`, i)
		case sameRepo && w.Branch == own && strings.EqualFold(w.Repo, repo):
			return fmt.Errorf("waitsFor[%d]: a pull request cannot wait for its own branch", i)
		}
	}
	return nil
}

var prRepoSegmentPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// sessionLine is the line linking a PR to the vessel's chat, "" when the body has it, there is no dashboard
// to link, or the repo is not known to be private: the link names an internal host and the chat.
func (h *PROpenHandler) sessionLine(ctx context.Context, cred PRCredential, repo, body, vesselName string) string {
	url := h.SessionBase + "/chat/" + vesselName
	if h.SessionBase == "" || strings.Contains(body, url) {
		return ""
	}
	vis, ok := h.Opener.(moduleapi.PRRepoVisibility)
	if !ok {
		return ""
	}
	public, err := vis.RepoPublic(ctx, cred, repo)
	if err != nil {
		slog.WarnContext(ctx, "pr-open: repo visibility unknown, so no Session line", "repo", repo, "err", err)
		return ""
	}
	if public {
		return ""
	}
	return "🔗 Session: " + url
}

// withSessionLine returns body with sessionLine appended, and that line ("" when none was).
func (h *PROpenHandler) withSessionLine(ctx context.Context, cred PRCredential, repo, body, vesselName string) (string, string) {
	line := h.sessionLine(ctx, cred, repo, body, vesselName)
	if line == "" {
		return body, ""
	}
	return strings.TrimRight(body, "\n") + "\n\n" + line + "\n", line
}

// parsePRRepo validates a 2+ segment repo path ("owner/name" or "group/subgroup/name"), rejecting
// dot segments, and returns the namespace before the final slash.
func parsePRRepo(repo string) (namespace string, ok bool) {
	parts := strings.Split(repo, "/")
	if len(parts) < 2 {
		return "", false
	}
	for _, p := range parts {
		if p == "." || p == ".." || !prRepoSegmentPattern.MatchString(p) {
			return "", false
		}
	}
	return repo[:strings.LastIndexByte(repo, '/')], true
}

func inAllowedOrg(namespace, org string) bool {
	org = strings.Trim(org, "/")
	if org == "" {
		return false
	}
	return strings.EqualFold(namespace, org) ||
		strings.HasPrefix(strings.ToLower(namespace), strings.ToLower(org)+"/")
}

func (h *PROpenHandler) allowedNamespaces() []string {
	var out []string
	for _, ns := range h.AllowedNamespaces {
		if ns = strings.Trim(strings.TrimSpace(ns), "/"); ns != "" {
			out = append(out, ns)
		}
	}
	return out
}

func (h *PROpenHandler) inAllowedNamespaces(namespace string) bool {
	for _, ns := range h.allowedNamespaces() {
		if inAllowedOrg(namespace, ns) {
			return true
		}
	}
	return false
}

func providerInfo(op PROpener) moduleapi.VCSProviderInfo {
	var info moduleapi.VCSProviderInfo
	if op != nil {
		info = op.Provider()
	}
	if strings.TrimSpace(info.DisplayName) == "" {
		info.DisplayName = "VCS"
	}
	if strings.TrimSpace(info.NotConnectedCode) == "" {
		info.NotConnectedCode = VCSNotConnectedCode
	}
	if strings.TrimSpace(info.SettingsHint) == "" {
		info.SettingsHint = "Settings → VCS"
	}
	return info
}

// HandlePROpen implements POST /agent/pr/open.
func (h *PROpenHandler) HandlePROpen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	v := VesselFromContext(r.Context())
	if v == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}

	var req PROpenRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPROpenBody)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	req.Repo = strings.TrimSpace(req.Repo)
	req.Title = strings.TrimSpace(req.Title)
	req.Head = strings.TrimSpace(req.Head)
	req.Base = strings.TrimSpace(req.Base)
	if req.Repo == "" || req.Title == "" || req.Head == "" || req.Base == "" {
		http.Error(w, "repo, title, head and base are required", http.StatusBadRequest)
		return
	}
	repoNamespace, ok := parsePRRepo(req.Repo)
	if !ok {
		http.Error(w, "repo must be owner/name or group/subgroup/name", http.StatusBadRequest)
		return
	}
	if err := checkPRWaits(req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	inOrg := h.inAllowedNamespaces(repoNamespace)
	// The action note reads the header first, so the PR's author and link must come from the same chat.
	key, ok := callerSessionKey(r, req.SessionKey)
	if !ok {
		http.Error(w, "sessionKey and "+SessionHeader+" name different sessions", http.StatusBadRequest)
		return
	}
	req.SessionKey = key

	ctx := r.Context()
	pol := SharedPolicyFromContext(ctx)
	authorID, openReady, errStatus, errMsg := h.session(ctx, v, req.SessionKey, inOrg, pol)
	if errStatus != 0 {
		http.Error(w, errMsg, errStatus)
		return
	}
	// Shared sessions always open PRs as drafts; private unattended chats may override draft:true.
	draft := pol.Shared() || ((req.Draft == nil || *req.Draft) && !openReady)
	if pol.Shared() {
		openReady = false
	}
	info := providerInfo(h.Opener)
	if h.Opener == nil {
		writeVCSNotConfigured(w)
		return
	}
	if authorID == "" {
		writeVCSNotConnected(w, info, "no "+info.DisplayName+" account is connected for this session's owner")
		return
	}
	cred, ok, err := h.Opener.Credential(ctx, authorID)
	switch {
	case errors.Is(err, moduleapi.ErrNoPROpener):
		writeVCSNotConfigured(w)
		return
	case errors.Is(err, ErrPRCredentialExpired):
		writeVCSNotConnected(w, info, "the session's owner's "+info.DisplayName+" connection expired")
		return
	case err != nil:
		slog.WarnContext(ctx, "pr-open: owner credential lookup failed",
			"vessel", v.Name, "owner", authorID, "provider", info.ID, "err", err)
		http.Error(w, "could not read the session owner's "+info.DisplayName+" credential; retry shortly", http.StatusServiceUnavailable)
		return
	case !ok || cred.Token == "":
		writeVCSNotConnected(w, info, "the session's owner has not connected "+info.DisplayName)
		return
	}

	// The login comes from the VCS provider at connect time, never from the request.
	if !inOrg && (cred.Login == "" || !strings.EqualFold(repoNamespace, cred.Login)) {
		allowed := "the session owner's own " + info.DisplayName + " account"
		if ns := h.allowedNamespaces(); len(ns) == 1 {
			allowed = "the " + ns[0] + " organization or " + allowed
		} else if len(ns) > 1 {
			allowed = "an allowed organization (" + strings.Join(ns, ", ") + ") or " + allowed
		}
		http.Error(w, "repo must be under "+allowed, http.StatusForbidden)
		return
	}

	var line string
	req.Body, line = h.withSessionLine(ctx, cred, req.Repo, req.Body, v.Name)
	spec := moduleapi.NewPullRequest{Title: req.Title, Body: req.Body, Head: req.Head, Base: req.Base, Draft: draft}

	// Once the PR may exist, a client that hangs up must not cancel linking it and recording its order.
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	created, err := h.Opener.OpenPullRequest(writeCtx, cred, req.Repo, spec)
	if err != nil {
		writePROpenFailure(ctx, w, info, req.Repo, err, "vessel", v.Name, "owner", authorID, "provider", info.ID)
		return
	}
	resp := PROpenResponse{Attributed: true, Author: cred.Login, BodyAppended: line}
	if openReady {
		resp.ReadyReason = ReadyByDesign
	}
	resp.URL = created.URL
	resp.Number = created.Number
	resp.Draft = created.Draft

	resp.WaitsForError = h.linkAndReport(writeCtx, v, info.ID, req, created)

	slog.InfoContext(ctx, "pr-open: opened PR", "event", "pr.opened",
		"vessel", v.Name, "session", req.SessionKey, "harness", string(v.Spec.Harness),
		"provider", info.ID, "repo", req.Repo, "number", created.Number, "url", created.URL,
		"title", req.Title, "head", req.Head, "base", req.Base, "draft", created.Draft, "ready_reason", resp.ReadyReason,
		"body_bytes", len(req.Body), "attributed", resp.Attributed, "author", resp.Author)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// writePROpenFailure answers a provider's refusal to open the PR; attrs name the call in the log.
func writePROpenFailure(
	ctx context.Context, w http.ResponseWriter, info moduleapi.VCSProviderInfo, repo string, err error, attrs ...any,
) {
	attrs = append(attrs, "repo", repo, "err", err)
	switch {
	case errors.Is(err, ErrInvalidPRRepo):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, moduleapi.ErrVCSUnauthorized) || errors.Is(err, moduleapi.ErrVCSForbidden) || errors.Is(err, ErrPRCredentialExpired):
		slog.WarnContext(ctx, "pr-open: provider refused the owner's credential", attrs...)
		writeVCSNotConnected(w, info, info.DisplayName+" refused the session's owner's credential for "+repo)
	case errors.Is(err, moduleapi.ErrVCSUnavailable):
		slog.WarnContext(ctx, "pr-open: provider failed on its side", attrs...)
		w.Header().Set("Retry-After", "60")
		http.Error(w, info.DisplayName+" had an internal error; nothing was opened, retry in a minute ("+err.Error()+")",
			http.StatusServiceUnavailable)
	default:
		slog.WarnContext(ctx, "pr-open: create failed", attrs...)
		http.Error(w, info.DisplayName+" rejected the pull request: "+err.Error(), http.StatusBadGateway)
	}
}

// linkAndReport links the PR and returns the response's waitsForError, "" when its order was recorded.
func (h *PROpenHandler) linkAndReport(ctx context.Context, v *poseidonv1alpha1.Vessel, provider string, req PROpenRequest,
	created moduleapi.CreatedPullRequest) string {
	err := h.link(ctx, v, provider, req, created)
	if err == nil || len(req.WaitsFor) == 0 {
		return ""
	}
	return "the pull request opened, but what it waits for was not recorded (" + err.Error() +
		"), so nothing holds its merge: record the order another way if your workspace has one, or tell the person"
}

// link ties the opened PR to the vessel and marks it server-verified; only its WaitsFor makes an error matter.
func (h *PROpenHandler) link(ctx context.Context, v *poseidonv1alpha1.Vessel, provider string, req PROpenRequest, created moduleapi.CreatedPullRequest) error {
	if h.Router == nil || h.Router.Items == nil {
		return nil
	}
	branch, _ := headBranch(req.Head)
	return prlink.LinkVessel(ctx, h.Router, h.Linked, v, prlink.Request{
		Provider:   provider,
		Repo:       req.Repo,
		Branch:     branch,
		Number:     created.Number,
		URL:        created.URL,
		Draft:      created.Draft,
		SessionKey: req.SessionKey,
		Verified:   true,
		WaitsFor:   req.WaitsFor,
	})
}

func writeVCSNotConfigured(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotImplemented)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error": VCSNotConfiguredCode,
		"message": "no VCS provider is configured for this Poseidon deployment, so /agent/pr/open cannot create pull requests. " +
			"Do not ask the user to connect an account in Settings; report that no VCS provider is enabled.",
	})
}

func writeVCSNotConnected(w http.ResponseWriter, info moduleapi.VCSProviderInfo, why string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusPreconditionRequired)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error": info.NotConnectedCode,
		"message": why + ". Connect it in the Poseidon dashboard under " + info.SettingsHint + ", " +
			"then retry. Do not open the PR another way.",
	})
}

// session resolves the users.id the PR acts for and whether the calling chat opens PRs ready.
func (h *PROpenHandler) session(
	ctx context.Context, v *poseidonv1alpha1.Vessel, sessionKey string, inOrg bool, pol *sharedpolicy.Policy,
) (string, bool, int, string) {
	owner := v.Spec.OwnerID
	sessionKey = strings.TrimSpace(sessionKey)
	if inOrg && !pol.Allowed(sharedpolicy.CapOrgRepoPR) {
		return "", false, http.StatusForbidden,
			"this vessel is shared with another person, and opening organization pull requests is disabled " +
				"by its shared-vessel policy"
	}
	if !inOrg && !pol.Allowed(sharedpolicy.CapPersonalRepoPR) {
		return "", false, http.StatusForbidden,
			"this vessel is shared with another person, and opening personal-repository pull requests is disabled " +
				"by its shared-vessel policy"
	}
	if h.Chats == nil {
		return "", false, http.StatusServiceUnavailable, "cannot resolve who may act for this vessel: no chat store"
	}
	if sessionKey != "" {
		space, _, tagged := sessionChatPair(v, sessionKey)
		if !tagged && (space != chatsession.DashboardChatSpace || sessionKey != v.Name) {
			return "", false, http.StatusBadRequest, "unknown sessionKey for this vessel"
		}
		source, externalKey, ok := chatSourceKey(v, sessionKey)
		if !ok {
			return "", false, http.StatusBadRequest, "unknown sessionKey for this vessel"
		}
		author, openReady, found, err := h.Chats.ChatPROpenerBySourceKey(ctx, source, externalKey)
		if err != nil {
			slog.WarnContext(ctx, "pr-open: session lookup failed", "vessel", v.Name, "session", sessionKey, "err", err)
			return "", false, http.StatusServiceUnavailable, "could not resolve the calling session's author; retry shortly"
		}
		if !found || author == "" {
			return "", false, http.StatusBadRequest, "unresolved sessionKey: no chat author recorded; retry once the chat is recorded"
		}
		// On a shared vessel the policy above is the gate (forced draft); on a private vessel refuse non-owner chats.
		if !pol.Shared() && (author != owner || owner == "") {
			return "", false, http.StatusForbidden,
				"this chat was opened by someone other than the vessel's owner, so it may not open pull requests as them; " +
					"open the PR from a vessel its author owns"
		}
		return owner, openReady, 0, ""
	}
	source, externalKey, ok := chatSourceKey(v, "")
	if !ok {
		return owner, false, 0, ""
	}
	_, openReady, _, err := h.Chats.ChatPROpenerBySourceKey(ctx, source, externalKey)
	if err != nil {
		slog.WarnContext(ctx, "pr-open: session lookup failed", "vessel", v.Name, "session", "", "err", err)
		return "", false, http.StatusServiceUnavailable, "could not resolve the calling session; retry shortly"
	}
	return owner, openReady, 0, ""
}

// sessionOwner returns the vessel owner's users.id when the calling session may act for them, else an HTTP
// status and reason: a chat someone else opened on this vessel gains neither the owner's rights nor its author's.
func sessionOwner(
	ctx context.Context, chats chatAuthorResolver, v *poseidonv1alpha1.Vessel, sessionKey string,
) (string, int, string) {
	owner := v.Spec.OwnerID
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return owner, 0, ""
	}
	if chats == nil {
		return "", http.StatusServiceUnavailable, "cannot resolve who may act for this vessel: no chat store"
	}
	source, externalKey, ok := chatSourceKey(v, sessionKey)
	if !ok {
		return "", http.StatusBadRequest, "unknown sessionKey for this vessel"
	}
	author, found, err := chats.ChatAuthorBySourceKey(ctx, source, externalKey)
	if err != nil {
		slog.WarnContext(ctx, "session author lookup failed", "vessel", v.Name, "session", sessionKey, "err", err)
		return "", http.StatusServiceUnavailable, "could not resolve the calling session's author; retry shortly"
	}
	switch {
	case !found || author == "":
		return "", http.StatusBadRequest, "unresolved sessionKey: no chat recorded for it on this vessel"
	case author != owner || owner == "":
		return "", http.StatusForbidden, "this chat was opened by someone other than the vessel's owner, so it may " +
			"not change their secrets or packs; its author can do it from a chat on their own vessel"
	}
	return owner, 0, ""
}
