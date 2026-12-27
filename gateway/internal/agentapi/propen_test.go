package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
	"github.com/RapidataAI/poseidon-core/pkg/vcsbus"
)

type fakePROpener struct {
	info        moduleapi.VCSProviderInfo
	email       string
	cred        PRCredential
	credErr     error
	failFor     map[string]error
	twoPartRepo bool
	calls       []string
	spec        moduleapi.NewPullRequest
	public      bool
	publicErr   error
}

func (f *fakePROpener) RepoPublic(context.Context, PRCredential, string) (bool, error) {
	return f.public, f.publicErr
}

func (f *fakePROpener) Provider() moduleapi.VCSProviderInfo { return f.info }

func (f *fakePROpener) Credential(_ context.Context, email string) (PRCredential, bool, error) {
	if f.credErr != nil {
		return PRCredential{}, false, f.credErr
	}
	if f.email != "" && strings.EqualFold(email, f.email) {
		return f.cred, true, nil
	}
	return PRCredential{}, false, nil
}

func (f *fakePROpener) OpenPullRequest(_ context.Context, cred PRCredential, repo string, pr moduleapi.NewPullRequest) (moduleapi.CreatedPullRequest, error) {
	if f.twoPartRepo && strings.Count(repo, "/") != 1 {
		return moduleapi.CreatedPullRequest{}, fmt.Errorf("%w: repos must be owner/name", ErrInvalidPRRepo)
	}
	f.calls = append(f.calls, cred.Token)
	f.spec = pr
	if err := f.failFor[cred.Token]; err != nil {
		return moduleapi.CreatedPullRequest{}, err
	}
	host := f.info.Host
	if host == "" {
		host = "github.com"
	}
	return moduleapi.CreatedPullRequest{
		Number: 7,
		URL:    "https://" + host + "/" + repo + "/pull/7",
		Draft:  pr.Draft,
	}, nil
}

var githubProviderInfo = moduleapi.VCSProviderInfo{
	ID:               "github",
	DisplayName:      "GitHub",
	Host:             "github.com",
	NotConnectedCode: "github_not_connected",
	SettingsHint:     "Settings → GitHub → Connect GitHub",
}

type fakeChatAuthors struct {
	authors map[string]string
	ready   map[string]bool
	err     error
}

func (f *fakeChatAuthors) ChatAuthorBySourceKey(_ context.Context, source, externalKey string) (string, bool, error) {
	if f.err != nil {
		return "", false, f.err
	}
	email, ok := f.authors[source+"|"+externalKey]
	return email, ok, nil
}

func (f *fakeChatAuthors) ChatPROpenerBySourceKey(ctx context.Context, source, externalKey string) (string, bool, bool, error) {
	email, ok, err := f.ChatAuthorBySourceKey(ctx, source, externalKey)
	return email, f.ready[source+"|"+externalKey], ok, err
}

func vesForked(name, secretName, sessionKey string) *poseidonv1alpha1.Vessel {
	v := vesWork(name, secretName)
	v.Spec.Harness = agentstest.Harness
	v.Annotations = map[string]string{
		vessel.ChatSessionAnnotationPrefix + sessionKey: chatsession.DashboardChatSpace + "|" + sessionKey,
	}
	v.OpenChat(sessionKey, sessionKey)
	return v
}

func servePROpen(t *testing.T, h *testHarness, handler *PROpenHandler, vesselName, body string) *httptest.ResponseRecorder {
	t.Helper()
	mux := h.auth.Middleware(http.HandlerFunc(handler.HandlePROpen))
	r := httptest.NewRequest(http.MethodPost, "/agent/pr/open", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer good-token")
	r.Header.Set(VesselHeader, vesselName)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func decodePROpen(t *testing.T, w *httptest.ResponseRecorder) PROpenResponse {
	t.Helper()
	var resp PROpenResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response %q: %v", w.Body.String(), err)
	}
	return resp
}

const testPROrg = "example-org"
const prOpenBody = `{"repo":"example-org/some-repo","title":"feat(x): do it","body":"b","head":"feat(x)/do-it","base":"main","waitsFor":[]}`

func TestPROpenLinksForkSession(t *testing.T) {
	name := uniqueVesselName(t)
	v := vesForked(name, name+"-auth", "chat-fork")
	v.Spec.OwnerID = userRow(t, v.Spec.OwnerEmail)
	h := newHarnessWithDB(t, v, sec(name+"-auth", "good-token"))
	op := &fakePROpener{info: githubProviderInfo, email: v.Spec.OwnerID, cred: PRCredential{Token: "user-pat"}}
	handler := &PROpenHandler{
		AllowedNamespaces: []string{testPROrg},
		Router:            h.router,
		Opener:            op,
		Chats:             &fakeChatAuthors{authors: map[string]string{chatstore.SourceDashboard + "|chat-fork": v.Spec.OwnerID}},
	}
	body := `{"repo":"example-org/some-repo","title":"fix(x): route reviews","body":"b","head":"fix(x)/route-reviews","base":"main","waitsFor":[],"sessionKey":"chat-fork"}`
	w := servePROpen(t, h, handler, name, body)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body %q; want 200", w.Code, w.Body.String())
	}
	prs := readPRs(t, h, name)
	if len(prs) != 1 || prs[0].SessionKey != "chat-fork" || prs[0].Provider != "github" || !prs[0].Verified {
		t.Fatalf("tracked PRs = %+v; want one verified github PR owned by chat-fork", prs)
	}
}

// Skipped unless POSEIDON_TEST_DATABASE_URL is set.
func TestPROpenHandsWaitsForToTheMergeOrderKeeper(t *testing.T) {
	want := []moduleapi.PRWait{{Repo: "example-org/api", Branch: "feat(x)/api", Needs: moduleapi.PRNeedsDeployed}}
	cases := []struct {
		name string
		// keeper is the ClaimPRWaits subscriber, nil for none; running false switches it off.
		keeper  func(context.Context, moduleapi.PRLinked) (bool, error)
		running bool
		wantErr string
	}{
		{name: "recorded", running: true, keeper: func(_ context.Context, ev moduleapi.PRLinked) (bool, error) {
			if ev.SessionKey != "chat-fork" || ev.Branch != "fix(x)/route-reviews" || !slices.Equal(ev.WaitsFor, want) {
				return false, fmt.Errorf("heard %+v", ev)
			}
			return true, nil
		}},
		{name: "the keeper fails", running: true, wantErr: "rollouts: cycle",
			keeper: func(context.Context, moduleapi.PRLinked) (bool, error) { return false, errors.New("rollouts: cycle") }},
		{name: "the keeper is down", wantErr: "no running module",
			keeper: func(context.Context, moduleapi.PRLinked) (bool, error) { return true, nil }},
		{name: "no keeper", wantErr: "no running module"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			name := uniqueVesselName(t)
			v := vesForked(name, name+"-auth", "chat-fork")
			v.Spec.OwnerID = userRow(t, v.Spec.OwnerEmail)
			h := newHarnessWithDB(t, v, sec(name+"-auth", "good-token"))
			bus := vcsbus.New()
			if c.keeper != nil {
				bus.Scope("rollouts", func() bool { return c.running }).ClaimPRWaits(c.keeper)
			}
			handler := &PROpenHandler{
				AllowedNamespaces: []string{testPROrg},
				Router:            h.router,
				Opener:            &fakePROpener{info: githubProviderInfo, email: v.Spec.OwnerID, cred: PRCredential{Token: "user-pat"}},
				Chats:             &fakeChatAuthors{authors: map[string]string{chatstore.SourceDashboard + "|chat-fork": v.Spec.OwnerID}},
				Linked:            bus,
			}
			body := `{"repo":"example-org/some-repo","title":"t","head":"fix(x)/route-reviews","base":"main","sessionKey":"chat-fork",` +
				`"waitsFor":[{"repo":"example-org/api","branch":"feat(x)/api","needs":"deployed"}]}`
			w := servePROpen(t, h, handler, name, body)
			resp := decodePROpen(t, w)
			if w.Code != http.StatusOK || !strings.Contains(resp.WaitsForError, c.wantErr) || (c.wantErr == "") != (resp.WaitsForError == "") {
				t.Fatalf("status = %d, waitsForError = %q; want 200 and an error naming %q", w.Code, resp.WaitsForError, c.wantErr)
			}
		})
	}
}

func TestPROpenResponseBytes(t *testing.T) {
	connected := PRCredential{Token: "user-pat", Login: "octocat"}
	cases := []struct {
		name   string
		opener func(ownerEmail string) *fakePROpener
		ready  bool
		repo   string
		calls  int
		golden string
	}{
		{"attributed to the owner", func(e string) *fakePROpener {
			return &fakePROpener{info: githubProviderInfo, email: e, cred: connected}
		}, false, "", 1, "opened.golden"},
		{"ready by design", func(e string) *fakePROpener {
			return &fakePROpener{info: githubProviderInfo, email: e, cred: connected}
		}, true, "", 1, "opened-ready.golden"},
		{"repo outside the org", func(e string) *fakePROpener {
			return &fakePROpener{info: githubProviderInfo, email: e, cred: connected}
		}, false, "evil-org/repo", 0, "outside-org.golden"},
		{"no opener", nil, false, "", 0, "no-opener.golden"},
		{"no configured VCS provider", func(string) *fakePROpener {
			return &fakePROpener{credErr: moduleapi.ErrNoPROpener}
		}, false, "", 0, "no-opener.golden"},
		{"not connected", func(string) *fakePROpener {
			return &fakePROpener{info: githubProviderInfo}
		}, false, "", 0, "not-connected.golden"},
		{"grant expired", func(string) *fakePROpener {
			return &fakePROpener{info: githubProviderInfo, credErr: ErrPRCredentialExpired}
		}, false, "", 0, "expired.golden"},
		{"credential lookup fails", func(string) *fakePROpener {
			return &fakePROpener{info: githubProviderInfo, credErr: errors.New("apiserver down")}
		}, false, "", 0, "lookup-failed.golden"},
		{"provider refuses the token", func(e string) *fakePROpener {
			return &fakePROpener{info: githubProviderInfo, email: e, cred: connected,
				failFor: map[string]error{"user-pat": fmt.Errorf("403: %w", moduleapi.ErrVCSForbidden)}}
		}, false, "", 1, "refused.golden"},
		{"provider rejects the request", func(e string) *fakePROpener {
			return &fakePROpener{info: githubProviderInfo, email: e, cred: connected,
				failFor: map[string]error{"user-pat": errors.New("422 A pull request already exists")}}
		}, false, "", 1, "rejected.golden"},
		{"provider fails on its side", func(e string) *fakePROpener {
			return &fakePROpener{info: githubProviderInfo, email: e, cred: connected,
				failFor: map[string]error{"user-pat": fmt.Errorf("%w: POST /repos/o/r/pulls -> 500 (request id C0DE:42): ",
					moduleapi.ErrVCSUnavailable)}}
		}, false, "", 1, "unavailable.golden"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			name := "cli-propen"
			v := vesWork(name, name+"-auth")
			v.Annotations = map[string]string{chatRouterAnnotationSpace: chatsession.DashboardChatSpace}
			h := newHarness(t, v, sec(name+"-auth", "good-token"))
			handler := &PROpenHandler{Router: h.router, AllowedNamespaces: []string{testPROrg}, Chats: &fakeChatAuthors{
				ready: map[string]bool{chatstore.SourceDashboard + "|" + name: c.ready}}}
			var op *fakePROpener
			if c.opener != nil {
				op = c.opener(v.Spec.OwnerEmail)
				handler.Opener = op
			}
			body := prOpenBody
			if c.repo != "" {
				body = `{"repo":"` + c.repo + `","title":"t","head":"h","base":"main","waitsFor":[]}`
			}
			w := servePROpen(t, h, handler, name, body)
			assertGolden(t, w, filepath.Join("propen", c.golden))
			var calls []string
			if op != nil {
				calls = op.calls
			}
			if want := slices.Repeat([]string{"user-pat"}, c.calls); !slices.Equal(calls, want) {
				t.Errorf("provider saw tokens %v; want %v", calls, want)
			}
			if c.calls == 1 && op != nil && op.spec.Draft == c.ready {
				t.Errorf("draft = %v with ready = %v", op.spec.Draft, c.ready)
			}
		})
	}
}

func TestPROpenValidation(t *testing.T) {
	name := uniqueVesselName(t)
	h := newHarness(t, vesWork(name, name+"-auth"), sec(name+"-auth", "good-token"))
	op := &fakePROpener{
		info: githubProviderInfo, email: name + "@example.com",
		cred: PRCredential{Token: "user-pat"}, twoPartRepo: true,
	}
	handler := &PROpenHandler{AllowedNamespaces: []string{testPROrg}, Router: h.router, Opener: op, Chats: &fakeChatAuthors{}}
	cases := []struct {
		name string
		body string
		want int
	}{
		{"single segment", `{"repo":"onlyone","title":"t","head":"h","base":"main","waitsFor":[]}`, http.StatusBadRequest},
		{"dot segment", `{"repo":"example-org/..","title":"t","head":"h","base":"main","waitsFor":[]}`, http.StatusBadRequest},
		{"leading dotdot", `{"repo":"../example-org/repo","title":"t","head":"h","base":"main","waitsFor":[]}`, http.StatusBadRequest},
		{"empty segment", `{"repo":"example-org//repo","title":"t","head":"h","base":"main","waitsFor":[]}`, http.StatusBadRequest},
		{"provider rejects 3-segment repo", `{"repo":"example-org/a/b","title":"t","head":"h","base":"main","waitsFor":[]}`, http.StatusBadRequest},
		{"missing base", `{"repo":"example-org/repo","title":"t","head":"h","waitsFor":[]}`, http.StatusBadRequest},
		{"missing title", `{"repo":"example-org/repo","head":"h","base":"main","waitsFor":[]}`, http.StatusBadRequest},
		{"not json", `nope`, http.StatusBadRequest},
		{"missing waitsFor", `{"repo":"example-org/repo","title":"t","head":"h","base":"main"}`, http.StatusBadRequest},
		{"wait without number or branch", `{"repo":"example-org/repo","title":"t","head":"h","base":"main","waitsFor":[{"repo":"example-org/api","needs":"merged"}]}`, http.StatusBadRequest},
		{"wait with number and branch", `{"repo":"example-org/repo","title":"t","head":"h","base":"main","waitsFor":[{"repo":"example-org/api","number":3,"branch":"b","needs":"merged"}]}`, http.StatusBadRequest},
		{"wait with unknown need", `{"repo":"example-org/repo","title":"t","head":"h","base":"main","waitsFor":[{"repo":"example-org/api","number":3,"needs":"released"}]}`, http.StatusBadRequest},
		{"wait on its own branch", `{"repo":"example-org/repo","title":"t","head":"h","base":"main","waitsFor":[{"repo":"example-org/repo","branch":"h","needs":"merged"}]}`, http.StatusBadRequest},
		{"wait on no branch name", `{"repo":"example-org/repo","title":"t","head":"h","base":"main","waitsFor":[{"repo":"example-org/api","branch":"a..b","needs":"merged"}]}`, http.StatusBadRequest},
	}
	for _, c := range cases {
		op.calls = nil
		w := servePROpen(t, h, handler, name, c.body)
		if w.Code != c.want {
			t.Errorf("%s: status = %d; want %d", c.name, w.Code, c.want)
		}
		if len(op.calls) != 0 {
			t.Errorf("%s: provider saw tokens %v; want no calls", c.name, op.calls)
		}
	}
}

func TestPROpenOwnersPersonalRepo(t *testing.T) {
	cases := []struct {
		name, repo, login string
		namespaces        []string
		want              int
	}{
		{"own account", "octocat/hello-world", "octocat", []string{testPROrg}, http.StatusOK},
		{"own account, other case", "OctoCat/hello-world", "octocat", []string{testPROrg}, http.StatusOK},
		{"second allowed namespace", "second-org/repo", "octocat", []string{testPROrg, "second-org"}, http.StatusOK},
		{"another user's account", "hubot/repo", "octocat", []string{testPROrg}, http.StatusForbidden},
		{"login never resolved", "octocat/hello-world", "", []string{testPROrg}, http.StatusForbidden},
		{"no org set: own account", "octocat/hello-world", "octocat", nil, http.StatusOK},
		{"no org set: an org repo", "example-org/some-repo", "octocat", nil, http.StatusForbidden},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			name := uniqueVesselName(t)
			h := newHarness(t, vesWork(name, name+"-auth"), sec(name+"-auth", "good-token"))
			op := &fakePROpener{info: githubProviderInfo, email: name + "@example.com", cred: PRCredential{Token: "user-pat", Login: c.login}}
			handler := &PROpenHandler{AllowedNamespaces: c.namespaces, Router: h.router, Opener: op, Chats: &fakeChatAuthors{}}
			body := `{"repo":"` + c.repo + `","title":"t","head":"h","base":"main","waitsFor":[]}`
			w := servePROpen(t, h, handler, name, body)
			if w.Code != c.want {
				t.Fatalf("status = %d, body %q; want %d", w.Code, w.Body.String(), c.want)
			}
			if wantCalls := map[bool]int{true: 1, false: 0}[c.want == http.StatusOK]; len(op.calls) != wantCalls {
				t.Errorf("provider saw tokens %v; want %d call(s)", op.calls, wantCalls)
			}
		})
	}
}

func TestPROpenNonDraft(t *testing.T) {
	cases := []struct {
		name, session, draft string
		ready                bool
	}{
		{"explicit false", "", "false", false},
		{"ready chat asking for draft", "chat-fork", "true", true},
		{"ready vessel chat by default", "", "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			name := uniqueVesselName(t)
			key := map[bool]string{true: "chat-fork", false: name}[c.session != ""]
			v := vesForked(name, name+"-auth", "chat-fork")
			v.Annotations[chatRouterAnnotationSpace] = chatsession.DashboardChatSpace
			h := newHarness(t, v, sec(name+"-auth", "good-token"))
			op := &fakePROpener{info: githubProviderInfo, email: name + "@example.com", cred: PRCredential{Token: "user-pat"}}
			handler := &PROpenHandler{
				AllowedNamespaces: []string{testPROrg},
				Router:            h.router,
				Opener:            op,
				Chats: &fakeChatAuthors{
					authors: map[string]string{chatstore.SourceDashboard + "|" + key: name + "@example.com"},
					ready:   map[string]bool{chatstore.SourceDashboard + "|" + key: c.ready},
				},
			}
			draft := ""
			if c.draft != "" {
				draft = `,"draft":` + c.draft
			}
			body := `{"repo":"example-org/some-repo","title":"t","head":"h","base":"main","waitsFor":[],"sessionKey":"` + c.session + `"` + draft + `}`
			w := servePROpen(t, h, handler, name, body)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, body %q; want 200", w.Code, w.Body.String())
			}
			resp := decodePROpen(t, w)
			if op.spec.Draft || resp.Draft {
				t.Errorf("draft = %v (posted %v); want ready", resp.Draft, op.spec.Draft)
			}
			if want := map[bool]string{true: ReadyByDesign}[c.ready]; resp.ReadyReason != want {
				t.Errorf("readyReason = %q; want %q", resp.ReadyReason, want)
			}
		})
	}
}

func TestPROpenSessionLine(t *testing.T) {
	cases := []struct {
		name, body string
		public     bool
		publicErr  error
		appended   bool
	}{
		{"private repo", "b", false, nil, true},
		{"public repo", "b", true, nil, false},
		{"visibility unknown", "b", false, errors.New("boom"), false},
		{"body already links the chat", "b\n\n🔗 Session: https://poseidon.test/chat/VESSEL", false, nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			name := uniqueVesselName(t)
			h := newHarness(t, vesWork(name, name+"-auth"), sec(name+"-auth", "good-token"))
			op := &fakePROpener{info: githubProviderInfo, email: name + "@example.com", cred: PRCredential{Token: "user-pat"},
				public: c.public, publicErr: c.publicErr}
			handler := &PROpenHandler{AllowedNamespaces: []string{testPROrg}, Router: h.router, Opener: op,
				Chats: &fakeChatAuthors{}, SessionBase: "https://poseidon.test"}
			reqBody, _ := json.Marshal(map[string]any{"repo": "example-org/some-repo", "title": "t", "head": "h", "base": "main",
				"waitsFor": []any{}, "body": strings.ReplaceAll(c.body, "VESSEL", name)})
			w := servePROpen(t, h, handler, name, string(reqBody))
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, body %q; want 200", w.Code, w.Body.String())
			}
			line := "🔗 Session: https://poseidon.test/chat/" + name
			resp := decodePROpen(t, w)
			if c.appended {
				if !strings.HasSuffix(op.spec.Body, "b\n\n"+line+"\n") || resp.BodyAppended != line {
					t.Errorf("body = %q, bodyAppended = %q; want the Session line appended and named", op.spec.Body, resp.BodyAppended)
				}
				return
			}
			if op.spec.Body != strings.ReplaceAll(c.body, "VESSEL", name) || resp.BodyAppended != "" {
				t.Errorf("body = %q, bodyAppended = %q; want the body untouched", op.spec.Body, resp.BodyAppended)
			}
		})
	}
}

func TestPROpenRefusesForkAuthorSpoofing(t *testing.T) {
	name := uniqueVesselName(t)
	h := newHarness(t, vesForked(name, name+"-auth", "chat-fork"), sec(name+"-auth", "good-token"))
	op := &fakePROpener{info: githubProviderInfo, email: "forker@example.com", cred: PRCredential{Token: "forker-pat", Login: "LinoGiger"}}
	handler := &PROpenHandler{
		AllowedNamespaces: []string{testPROrg},
		Router:            h.router,
		Opener:            op,
		Chats:             &fakeChatAuthors{authors: map[string]string{chatstore.SourceDashboard + "|chat-fork": "forker@example.com"}},
	}
	body := `{"repo":"example-org/some-repo","title":"t","head":"h","base":"main","waitsFor":[],"sessionKey":"chat-fork"}`
	w := servePROpen(t, h, handler, name, body)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, body %q; want 403", w.Code, w.Body.String())
	}
	if len(op.calls) != 0 {
		t.Errorf("provider saw tokens %v; want no calls", op.calls)
	}
}

type subgroupPROpener struct{ opened []string }

func (s *subgroupPROpener) Provider() moduleapi.VCSProviderInfo {
	return moduleapi.VCSProviderInfo{ID: "gitlab", DisplayName: "GitLab", Host: "gitlab.example"}
}

func (s *subgroupPROpener) Credential(_ context.Context, _ string) (PRCredential, bool, error) {
	return PRCredential{Token: "gl-tok", Login: "alice"}, true, nil
}

func (s *subgroupPROpener) OpenPullRequest(_ context.Context, _ PRCredential, repo string, pr moduleapi.NewPullRequest) (moduleapi.CreatedPullRequest, error) {
	s.opened = append(s.opened, repo)
	return moduleapi.CreatedPullRequest{Number: 9, URL: "https://gitlab.example/" + repo + "/-/merge_requests/9", Draft: pr.Draft}, nil
}

func TestPROpenSubgroupAllowlist(t *testing.T) {
	for _, tc := range []struct {
		name, org, repo string
		want            int
	}{
		{"exact subgroup match", "group/sub", "group/sub/repo", http.StatusOK},
		{"nested under top group", "group", "group/sub/repo", http.StatusOK},
		{"nested under subgroup", "group/sub", "group/sub/deep/repo", http.StatusOK},
		{"sibling subgroup refused", "group/sub", "group/other/repo", http.StatusForbidden},
		{"prefix lookalike refused", "group", "group-evil/sub/repo", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := uniqueVesselName(t)
			h := newHarness(t, vesWork(name, name+"-auth"), sec(name+"-auth", "good-token"))
			op := &subgroupPROpener{}
			handler := &PROpenHandler{AllowedNamespaces: []string{tc.org}, Router: h.router, Opener: op, Chats: &fakeChatAuthors{}}
			body := `{"repo":"` + tc.repo + `","title":"t","head":"h","base":"main","waitsFor":[]}`
			w := servePROpen(t, h, handler, name, body)
			if w.Code != tc.want {
				t.Fatalf("status = %d, body %q; want %d", w.Code, w.Body.String(), tc.want)
			}
		})
	}
}

func TestPROpenSessionResolution(t *testing.T) {
	ownerEmail := func(name string) string { return name + "@example.com" }
	for _, c := range []struct {
		name      string
		external  bool
		session   string
		repo      string
		pol       *sharedpolicy.Policy
		chats     func(vesselName string) prChatResolver
		want      int
		wantDraft bool
	}{
		{"no session key falls back to owner", false, "", "example-org/some-repo", nil,
			func(string) prChatResolver {
				return &fakeChatAuthors{authors: map[string]string{chatstore.SourceDashboard + "|chat-fork": "forker@example.com"}}
			}, http.StatusOK, true},
		{"no session key DB error fails closed", false, "", "example-org/some-repo", nil,
			func(string) prChatResolver { return &fakeChatAuthors{err: errors.New("db down")} }, http.StatusServiceUnavailable, false},
		{"no session key with disabled chat store refused", false, "", "example-org/some-repo", nil,
			func(string) prChatResolver { return nil }, http.StatusServiceUnavailable, false},
		{"shared vessel allows org PR as forced draft", false, "", "example-org/some-repo",
			sharedpolicy.ForTestShared(sharedpolicy.CapOrgRepoPR),
			func(v string) prChatResolver {
				return &fakeChatAuthors{ready: map[string]bool{chatstore.SourceDashboard + "|" + v: true}}
			},
			http.StatusOK, true},
		{"shared vessel blocks org PR when org-repo-pr off", false, "", "example-org/some-repo",
			sharedpolicy.ForTestShared(),
			func(string) prChatResolver { return &fakeChatAuthors{} },
			http.StatusForbidden, false},
		{"shared vessel blocks personal PR when personal-repo-pr off", false, "", "octocat/hello-world",
			sharedpolicy.ForTestShared(sharedpolicy.CapOrgRepoPR),
			func(string) prChatResolver { return &fakeChatAuthors{} },
			http.StatusForbidden, false},
		{"shared vessel allows personal PR when personal-repo-pr on", false, "", "octocat/hello-world",
			sharedpolicy.ForTestShared(sharedpolicy.CapPersonalRepoPR),
			func(string) prChatResolver { return &fakeChatAuthors{} },
			http.StatusOK, true},
		{"explicit session by another chat author refused", false, "chat-fork", "example-org/some-repo", nil,
			func(string) prChatResolver {
				return &fakeChatAuthors{authors: map[string]string{chatstore.SourceDashboard + "|chat-fork": "forker@example.com"}}
			}, http.StatusForbidden, false},
		{"explicit session with no chat row refused", false, "chat-fork", "example-org/some-repo", nil,
			func(string) prChatResolver { return &fakeChatAuthors{} }, http.StatusBadRequest, false},
		{"explicit session DB error fails closed", false, "chat-fork", "example-org/some-repo", nil,
			func(string) prChatResolver { return &fakeChatAuthors{err: errors.New("db down")} }, http.StatusServiceUnavailable, false},
		{"explicit session with disabled chat store refused", false, "chat-fork", "example-org/some-repo", nil,
			func(string) prChatResolver { return nil }, http.StatusServiceUnavailable, false},
		{"unregistered explicit session on dashboard vessel refused", false, "bogus", "example-org/some-repo", nil,
			func(string) prChatResolver { return &fakeChatAuthors{} }, http.StatusBadRequest, false},
		{"unregistered explicit session on external-channel vessel refused", true, "bogus", "example-org/some-repo", nil,
			func(string) prChatResolver {
				return &fakeChatAuthors{authors: map[string]string{"chat-channel|space/thread": "owner@example.com"}}
			}, http.StatusBadRequest, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			name := uniqueVesselName(t)
			v := vesForked(name, name+"-auth", "chat-fork")
			if c.external {
				v.Annotations[chatRouterAnnotationSpace] = "spaces/AAA"
				v.Annotations[chatRouterAnnotationThread] = "spaces/AAA/threads/1"
				v.Annotations[chatsession.SourceAnnotation] = "chat-channel"
				v.Annotations[chatsession.KeyAnnotation] = "space/thread"
			} else {
				v.Annotations[chatRouterAnnotationSpace] = chatsession.DashboardChatSpace
			}
			h := newHarness(t, v, sec(name+"-auth", "good-token"))
			if c.pol != nil {
				pol := c.pol
				h.auth.SharedPolicy = func(context.Context, string, string) (*sharedpolicy.Policy, error) { return pol, nil }
			}
			op := &fakePROpener{info: githubProviderInfo, email: ownerEmail(name), cred: PRCredential{Token: "owner-pat", Login: "octocat"}}
			handler := &PROpenHandler{AllowedNamespaces: []string{testPROrg}, Router: h.router, Opener: op, Chats: c.chats(name)}
			draftField := ""
			if c.pol != nil {
				draftField = `,"draft":false`
			}
			body := `{"repo":"` + c.repo + `","title":"t","head":"h","base":"main","waitsFor":[],"sessionKey":"` + c.session + `"` + draftField + `}`
			w := servePROpen(t, h, handler, name, body)
			if w.Code != c.want {
				t.Fatalf("status = %d, body %q; want %d", w.Code, w.Body.String(), c.want)
			}
			if c.want == http.StatusOK {
				if c.wantDraft && !op.spec.Draft {
					t.Fatalf("expected forced draft PR, got draft=%v", op.spec.Draft)
				}
				if resp := decodePROpen(t, w); !resp.Attributed || resp.Author != "octocat" {
					t.Errorf("resp = %+v; want attributed to the vessel owner", resp)
				}
				if len(op.calls) != 1 || op.calls[0] != "owner-pat" {
					t.Errorf("provider saw tokens %v; want owner-pat", op.calls)
				}
			} else if len(op.calls) != 0 {
				t.Errorf("provider saw tokens %v; want no calls on refused request", op.calls)
			}
		})
	}
}

func TestPROpenResolvesTheSessionOnce(t *testing.T) {
	for _, c := range []struct {
		name, header, bodyKey string
		want                  int
	}{
		// chat-fork's author is not the owner, so a 403 shows the header was the session used.
		{"header names the session", "chat-fork", "", http.StatusForbidden},
		{"header and body agree", "chat-fork", "chat-fork", http.StatusForbidden},
		{"header and body differ", "chat-fork", "other", http.StatusBadRequest},
	} {
		t.Run(c.name, func(t *testing.T) {
			name := uniqueVesselName(t)
			v := vesForked(name, name+"-auth", "chat-fork")
			v.Annotations[chatRouterAnnotationSpace] = chatsession.DashboardChatSpace
			h := newHarness(t, v, sec(name+"-auth", "good-token"))
			handler := &PROpenHandler{AllowedNamespaces: []string{testPROrg},
				Opener: &fakePROpener{info: githubProviderInfo, email: v.Spec.OwnerID, cred: PRCredential{Token: "user-pat"}},
				Chats:  &fakeChatAuthors{authors: map[string]string{chatstore.SourceDashboard + "|chat-fork": "forker@example.com"}}}
			body := strings.TrimSuffix(prOpenBody, "}") + `,"sessionKey":"` + c.bodyKey + `"}`
			r := httptest.NewRequest(http.MethodPost, "/agent/pr/open", strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer good-token")
			r.Header.Set(VesselHeader, name)
			r.Header.Set(SessionHeader, c.header)
			w := httptest.NewRecorder()
			h.auth.Middleware(http.HandlerFunc(handler.HandlePROpen)).ServeHTTP(w, r)
			if w.Code != c.want {
				t.Fatalf("status = %d, body %q; want %d", w.Code, w.Body.String(), c.want)
			}
		})
	}
}
