package integrationtest

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/modules/all"
	"github.com/RapidataAI/poseidon-core/gateway/server/servertest"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

func compiled() []moduleapi.Module { return all.Core() }

// runnerGateway mounts the compiled-in modules with core's real runner seam over k8s.
func runnerGateway(t *testing.T, k8s client.Client) (*servertest.Gateway, *servertest.VesselHooks) {
	t.Helper()
	reject := func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "core auth", http.StatusTeapot) })
	}
	hooks, runners := servertest.RunnerServices(k8s, "poseidon")
	cfg := servertest.Config{Modules: compiled(), Core: servertest.OpenCore(t)}
	cfg.Services.Vessels, cfg.Services.Runners = hooks, runners
	cfg.Surfaces.Dashboard, cfg.Surfaces.Agent = reject, reject
	mux := servertest.Mount(t, cfg)
	hooks.Seal()
	return mux, hooks
}

// The runner routes refuse a valid agent token and accept only the runner token, and every
// vessel gets a runner sidecar.
func TestRunnerSurfaceRefusesTheAgentToken(t *testing.T) {
	v := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "session-x", Namespace: "poseidon"},
		Spec:       poseidonv1alpha1.VesselSpec{RunnerEnabled: true},
		Status:     poseidonv1alpha1.VesselStatus{AuthTokenSecret: "session-x-auth"},
	}
	agentSecret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "session-x-auth", Namespace: "poseidon"},
		Data: map[string][]byte{"token": []byte("agent-token")}}
	// The API server knows only the runner's projected token; the agent's is a gateway-minted Secret.
	review := interceptor.Funcs{Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
		tr, ok := obj.(*authenticationv1.TokenReview)
		if !ok {
			return c.Create(ctx, obj, opts...)
		}
		if tr.Spec.Token == "runner-token" && slices.Contains(tr.Spec.Audiences, runspec.RunnerTokenAudience) {
			tr.Status = authenticationv1.TokenReviewStatus{Authenticated: true, Audiences: tr.Spec.Audiences,
				User: authenticationv1.UserInfo{Username: "system:serviceaccount:poseidon:" + runspec.VesselServiceAccount,
					Extra: map[string]authenticationv1.ExtraValue{"authentication.kubernetes.io/pod-name": {"session-x"}}}}
		}
		return nil
	}}
	k8s := k8stest.NewBuilder(v, agentSecret).WithInterceptorFuncs(review).Build()

	call := func(mux http.Handler, path, tok string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		r.Header.Set("Authorization", "Bearer "+tok)
		r.Header.Set(servertest.RunnerVesselHeader, "session-x")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	agentReq := httptest.NewRequest(http.MethodPost, "/agent/x", nil)
	agentReq.Header.Set("Authorization", "Bearer agent-token")
	agentReq.Header.Set(servertest.AgentVesselHeader, "session-x")
	if err := servertest.AuthenticateAgent(k8s, "poseidon", agentReq); err != nil {
		t.Fatalf("the agent token must be valid on the agent surface for this test to mean anything: %v", err)
	}

	mux, hooks := runnerGateway(t, k8s)
	for _, path := range []string{"/runner/claim", "/runner/report"} {
		if w := call(mux, path, "agent-token"); w.Code != http.StatusUnauthorized {
			t.Errorf("%s with the agent token = %d %q, want 401", path, w.Code, w.Body)
		}
		// Past the runner token, the handler answers.
		if w := call(mux, path, "runner-token"); w.Code == http.StatusUnauthorized {
			t.Errorf("%s with the runner token = %d %q, want the handler's answer", path, w.Code, w.Body)
		}
	}
	if !hooks.New(t.Context(), vesselspec.Defaults{}, vesselspec.Options{}).Spec.RunnerEnabled {
		t.Error("with the module on, a vessel gets no runner sidecar")
	}
}

// runsCode lists the only files allowed to name the write-run credentials directory; settings.go lists it as core's.
func runsCode() []string {
	return []string{"pkg/writerunsapi/writerunsapi.go", "pkg/writerunsapi/static.go", "pkg/moduleapi/settings.go"}
}

// Only the runs code names the credential directory: its env var or its default path.
func TestOnlyTheRunsCodeReadsRunCredentials(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	runs := runsCode()
	needles := []string{"POSEIDON_RUN_CREDENTIALS_DIR", "/etc/poseidon/run-credentials"}
	seen := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "bin", "dist", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		allowed := slices.Contains(runs, filepath.ToSlash(rel))
		ast.Inspect(parsed, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BasicLit:
				for _, needle := range needles {
					if n.Kind == token.STRING && strings.Contains(n.Value, needle) {
						seen++
						if !allowed {
							t.Errorf("%s names %s; only %v may read the run credentials", rel, needle, runs)
						}
					}
				}
			case *ast.SelectorExpr:
				if n.Sel.Name == "DefaultCredentialsDir" && !allowed {
					t.Errorf("%s reads DefaultCredentialsDir; only %v may read the run credentials", rel, runs)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen == 0 {
		t.Fatal("found no reader of the run credentials; the scan no longer matches the code")
	}
	for _, f := range runs {
		if _, err := os.Stat(filepath.Join(root, f)); err != nil {
			t.Fatalf("the runs code moved from %s", f)
		}
	}
}

type queuedPrompt struct{ vessel, prompt, source string }

// recordedPrompts is the router's prompt queue behind core's chat point.
type recordedPrompts struct {
	mu   sync.Mutex
	sent []queuedPrompt
}

func (p *recordedPrompts) EnqueuePanePrompt(_ context.Context, name, _, prompt, source string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sent = append(p.sent, queuedPrompt{name, prompt, source})
	return nil
}

// Approving on the real host asks core's role policy: a bare viewer person is refused, an
// elevated one approves, and the session hears it through core's chat point's run-approval relay.
func TestWriteRunApprovalFollowsCoreRolesIntegration(t *testing.T) {
	core := servertest.OpenCore(t)
	ctx, chats := context.Background(), core
	if err := chats.SetRoles(ctx, "viewer@example.com", []string{servertest.RoleViewer}); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetRoles(ctx, "lifted@example.com", []string{servertest.RoleViewer, servertest.RoleMember}); err != nil {
		t.Fatal(err)
	}
	prompts := &recordedPrompts{}
	cfg := servertest.Config{Modules: compiled(), Core: core}
	cfg.Services.Authz, cfg.Services.Users = core.Services.Authz, core.Services.Users
	cfg.Services.Chats = servertest.NewPromptChatPoint(prompts)
	mux := servertest.Mount(t, cfg)

	script := "#!/usr/bin/env bash\nset -euo pipefail\n"
	var id int64
	if err := core.Pool.QueryRow(ctx, `INSERT INTO write_runs.agent_runs
		(vessel_name, slug, intent, blast_radius, script, script_sha256, capabilities, author_email, author_id)
		VALUES ('session-rbac', 'rbac', 'check roles', 'none', $1, $2, '{noop}', 'lifted@example.com',
		(SELECT id::text FROM users WHERE email = 'lifted@example.com')) RETURNING id`,
		script, runspec.Hash(script, nil)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	approve := fmt.Sprintf("/api/runs/%d/approve", id)

	refused := servertest.Do(mux, http.MethodPost, approve, "Viewer@example.com", []byte(`{}`))
	if refused.Code != http.StatusForbidden || strings.TrimSpace(refused.Body.String()) !=
		`{"error":"forbidden","message":"your account is not permitted to approve a run"}` {
		t.Fatalf("a viewer approver = %d %s", refused.Code, refused.Body)
	}
	var status string
	if err := core.Pool.QueryRow(ctx, `SELECT status FROM write_runs.agent_runs WHERE id = $1`, id).Scan(&status); err != nil ||
		status != runspec.StatusProposed || len(prompts.sent) != 0 {
		t.Fatalf("a refused approval left the run %q (%v) and sent %+v", status, err, prompts.sent)
	}

	approved := servertest.Do(mux, http.MethodPost, approve, "lifted@example.com", []byte(`{}`))
	var run map[string]any
	if approved.Code != http.StatusOK || json.Unmarshal(approved.Body.Bytes(), &run) != nil ||
		run["status"] != runspec.StatusApproved || run["approverEmail"] != "lifted@example.com" {
		t.Fatalf("an elevated approver = %d %s", approved.Code, approved.Body)
	}
	if len(prompts.sent) != 1 || prompts.sent[0].vessel != "session-rbac" || prompts.sent[0].source != "run-approval" ||
		!strings.HasPrefix(prompts.sent[0].prompt, fmt.Sprintf("Run #%d (rbac) was approved by lifted@example.com.", id)) {
		t.Fatalf("prompts = %+v, want the approval as a run-approval prompt", prompts.sent)
	}
}
