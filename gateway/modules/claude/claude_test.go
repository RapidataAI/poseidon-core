package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/modules/claude/claudecred"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
)

type drawFunc func(ctx context.Context, ownerID string, ids []string, defaultID string) (string, bool)

func (f drawFunc) DrawToken(ctx context.Context, ownerID string, ids []string, defaultID string) (string, bool) {
	return f(ctx, ownerID, ids, defaultID)
}

// A mount honours a person's pick, then the vessel's own pin, then the offered drawer, then the default, and refuses
// only a vessel spending a Claude token.
func TestMount(t *testing.T) {
	pool := func(tokens ...claudecred.Token) map[string][]byte {
		keys := map[string][]byte{}
		for _, t := range tokens {
			keys[t.DataKey()] = []byte("sk-ant-oat-" + t.ID)
		}
		raw, _ := json.Marshal(tokens)
		keys[claudecred.PoolKey] = raw
		return keys
	}
	def := claudecred.Token{ID: "aaa", Default: true, Mode: claudecred.ModeOAuth}
	key := claudecred.Token{ID: "bbb", Mode: claudecred.ModeAPIKey}
	onClaude := moduleapi.AgentSelection{Harness: ID}
	drawOther := drawFunc(func(_ context.Context, owner string, ids []string, defaultID string) (string, bool) {
		i := slices.IndexFunc(ids, func(id string) bool { return id != defaultID })
		if owner != "ann" || defaultID != def.ID || i < 0 {
			return "", false
		}
		return ids[i], true
	})
	drawGone := drawFunc(func(context.Context, string, []string, string) (string, bool) { return "zzz", true })
	drawNone := drawFunc(func(context.Context, string, []string, string) (string, bool) { return "", false })
	drawSlow := drawFunc(func(ctx context.Context, _ string, _ []string, _ string) (string, bool) {
		<-ctx.Done()
		return key.ID, true
	})
	for name, tc := range map[string]struct {
		draw     drawFunc
		req      moduleapi.AgentMountRequest
		keys     map[string][]byte
		env      map[string]string
		refusal  string
		wordedAs string
	}{
		"mounts the default": {req: moduleapi.AgentMountRequest{Sel: onClaude}, keys: pool(key, def),
			env: map[string]string{"claude-token-aaa": claudecred.OAuthEnvKey}},
		"a pick wins": {draw: drawGone, req: moduleapi.AgentMountRequest{Sel: onClaude, Choice: "bbb"},
			keys: pool(def, key), env: map[string]string{"claude-token-bbb": claudecred.APIKeyEnvKey}},
		"a pick the list lacks": {req: moduleapi.AgentMountRequest{Sel: onClaude, Choice: "zzz"}, keys: pool(def),
			refusal: "token_not_found"},
		"a re-mount keeps its pin over a drawer": {draw: drawGone, req: moduleapi.AgentMountRequest{Sel: onClaude,
			Mounted: map[string]string{claudecred.APIKeyEnvKey: "claude-token-bbb", "OTHER": "other-key"}},
			keys: pool(def, key), env: map[string]string{"claude-token-bbb": claudecred.APIKeyEnvKey}},
		"a removed pin falls to the default": {req: moduleapi.AgentMountRequest{Sel: onClaude,
			Mounted: map[string]string{claudecred.OAuthEnvKey: "claude-token-gone"}}, keys: pool(def, key),
			env: map[string]string{"claude-token-aaa": claudecred.OAuthEnvKey}},
		"a drawer picks a fresh mount": {draw: drawOther, req: moduleapi.AgentMountRequest{OwnerID: "ann", Sel: onClaude}, keys: pool(def, key),
			env: map[string]string{"claude-token-bbb": claudecred.APIKeyEnvKey}},
		"a drawer outside the list mounts the default": {draw: drawGone, req: moduleapi.AgentMountRequest{Sel: onClaude},
			keys: pool(def, key), env: map[string]string{"claude-token-aaa": claudecred.OAuthEnvKey}},
		"a drawer that declines mounts the default": {draw: drawNone, req: moduleapi.AgentMountRequest{Sel: onClaude},
			keys: pool(def, key), env: map[string]string{"claude-token-aaa": claudecred.OAuthEnvKey}},
		"a slow drawer mounts the default": {draw: drawSlow, req: moduleapi.AgentMountRequest{Sel: onClaude},
			keys: pool(def, key), env: map[string]string{"claude-token-aaa": claudecred.OAuthEnvKey}},
		"no token on the dashboard": {req: moduleapi.AgentMountRequest{Sel: onClaude, Via: moduleapi.ViaDashboard},
			refusal: "missing_credentials", wordedAs: "before starting a session"},
		"no token through a spawner": {req: moduleapi.AgentMountRequest{Sel: onClaude, Via: moduleapi.ViaSpawner},
			refusal: "missing_credentials", wordedAs: "Settings → Credentials"},
		"a claude model on another harness": {req: moduleapi.AgentMountRequest{Sel: moduleapi.AgentSelection{
			Harness: "other-cli", Model: "claude-opus-5-5"}}, refusal: "missing_credentials"},
		"an OpenRouter model needs no token": {req: moduleapi.AgentMountRequest{Sel: moduleapi.AgentSelection{
			Harness: ID, Model: "openrouter/x/y"}}},
		"another harness needs no token": {req: moduleapi.AgentMountRequest{Sel: moduleapi.AgentSelection{Harness: "other-cli",
			Provider: "other"}}},
	} {
		t.Run(name, func(t *testing.T) {
			var opts []moduletest.Option
			if tc.draw != nil {
				opts = append(opts, moduletest.WithService(moduleapi.TokenDrawService, tc.draw))
			}
			env, refuse := moduletest.New(t, New(), opts...).AgentMount(t.Context(), tc.req, tc.keys)
			switch {
			case tc.refusal != "":
				if refuse == nil || refuse.Code != tc.refusal || !strings.Contains(refuse.Message, tc.wordedAs) {
					t.Fatalf("refusal = %+v, want %s worded %q", refuse, tc.refusal, tc.wordedAs)
				}
			case refuse != nil:
				t.Fatalf("refused: %+v", refuse)
			case !maps.Equal(env, tc.env) && len(env)+len(tc.env) > 0:
				t.Fatalf("env = %v, want %v", env, tc.env)
			}
		})
	}
}

// Settings says that a drawer, not the default, picks a fresh vessel's token while a module offers one.
func TestStatusNamesTheOfferedDrawer(t *testing.T) {
	drawer := drawFunc(func(context.Context, string, []string, string) (string, bool) { return "", false })
	h := moduletest.New(t, New(), moduletest.WithService(moduleapi.TokenDrawService, drawer))
	st := h.CredentialStatus(moduleapi.Viewer{UserID: "u", Surface: moduleapi.SurfaceDashboard})
	if st["claudeSelection"] != "draw" {
		t.Errorf("status = %v, want claudeSelection draw", st)
	}
}

// The token routes keep each person's entries in their own credential Secret, exactly one the default,
// never touching another claude-pool- key, and the credential status shows them.
func TestTokenPoolRoutes(t *testing.T) {
	h := moduletest.New(t, New(), moduletest.WithDB(moduletest.Database(t, New())))
	ann := &moduleapi.Viewer{Surface: moduleapi.SurfaceDashboard, Email: "ann@example.com", UserID: "4b0c7e1a-5d2f-4c3b-9e8a-1f2d3c4b5a69"}
	oauth, apiKey := "sk-ant-oat-"+strings.Repeat("a", 30), "sk-ant-api-"+strings.Repeat("b", 30)
	const foreign = claudecred.PoolKey + "-other"
	if err := h.PersonCredentials().Mutate(t.Context(), ann.UserID, func(k map[string][]byte) error {
		k[foreign] = []byte("kept")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var first, second claudecred.Token
	isDefault := func(want bool) func(*testing.T, []byte) {
		return func(t *testing.T, body []byte) {
			_ = json.Unmarshal(body, &second)
			if second.Default != want {
				t.Fatalf("entry = %+v, want default %v", second, want)
			}
		}
	}
	// defaults checks the list's default marks, "*" for the default.
	defaults := func(marks ...string) func(*testing.T, []byte) {
		return func(t *testing.T, body []byte) {
			var out struct{ Tokens []claudecred.Token }
			_ = json.Unmarshal(body, &out)
			got := make([]string, len(out.Tokens))
			for i, tok := range out.Tokens {
				if tok.Default {
					got[i] = "*"
				}
			}
			if !slices.Equal(got, marks) {
				t.Fatalf("tokens = %+v, want default marks %q", out.Tokens, marks)
			}
		}
	}
	steps := []struct {
		name, method, target, body string
		want                       int
		check                      func(t *testing.T, body []byte)
	}{
		{"not a Claude token", http.MethodPost, "/tokens", `{"token":"sk-or-` + strings.Repeat("x", 30) + `"}`, http.StatusBadRequest, nil},
		{"add an OAuth token", http.MethodPost, "/tokens", `{"token":"` + oauth + `","label":"max"}`, http.StatusCreated,
			func(t *testing.T, body []byte) {
				_ = json.Unmarshal(body, &first)
				if first.Mode != claudecred.ModeOAuth || first.Label != "max" || !first.Default {
					t.Fatalf("entry = %+v, want the default", first)
				}
			}},
		{"re-adding the bytes relabels them", http.MethodPost, "/tokens", `{"token":"` + oauth + `","label":"mine"}`, http.StatusCreated,
			func(t *testing.T, body []byte) {
				var e claudecred.Token
				_ = json.Unmarshal(body, &e)
				if e.ID != first.ID || e.Label != "mine" {
					t.Fatalf("re-add = %+v, want %s relabeled", e, first.ID)
				}
			}},
		{"add an API key", http.MethodPost, "/tokens", `{"token":"` + apiKey + `"}`, http.StatusCreated, isDefault(false)},
		{"unsetting the default", http.MethodPatch, "/tokens/{first}", `{"default":false}`, http.StatusBadRequest, nil},
		{"make the API key the default", http.MethodPatch, "/tokens/{second}", `{"default":true}`, http.StatusNoContent, nil},
		{"relabel", http.MethodPatch, "/tokens/{first}", `{"label":""}`, http.StatusNoContent, nil},
		{"list", http.MethodGet, "/tokens", "", http.StatusOK, defaults("", "*")},
		{"delete an unknown entry", http.MethodDelete, "/tokens/nope", "", http.StatusNotFound, nil},
		{"deleting the default promotes the next", http.MethodDelete, "/tokens/{second}", "", http.StatusNoContent, nil},
		{"list after", http.MethodGet, "/tokens", "", http.StatusOK, defaults("*")},
	}
	for _, s := range steps {
		target := strings.NewReplacer("{first}", first.ID, "{second}", second.ID).Replace(s.target)
		rec := h.Do(ann, s.method, credentialsPath+target, s.body)
		if rec.Code != s.want {
			t.Fatalf("%s = %d %s, want %d", s.name, rec.Code, rec.Body, s.want)
		}
		if s.check != nil {
			s.check(t, rec.Body.Bytes())
		}
	}
	if keys, _ := h.PersonCredentials().ByUser(t.Context(), ann.UserID); string(keys[foreign]) != "kept" {
		t.Fatalf("a token write dropped %s: %v", foreign, keys)
	}
	st := h.CredentialStatus(*ann)
	if st["hasClaude"] != true || st["claudeMode"] != claudecred.ModeOAuth || st["claudeSelection"] != "default" {
		t.Fatalf("status = %v", st)
	}
	if rec := h.Do(ann, http.MethodDelete, credentialsPath+"/tokens", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("clear = %d", rec.Code)
	}
	if st := h.CredentialStatus(*ann); st["hasClaude"] != false || st["claudeTokens"] != nil {
		t.Fatalf("status after clear = %v", st)
	}
	if rec := h.Do(&moduleapi.Viewer{Surface: moduleapi.SurfaceDashboard}, http.MethodGet, credentialsPath+"/tokens", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("signed out = %d", rec.Code)
	}
}

// An idle report names the token a usage limit hit and keeps an OAuth entry's latest, unreset usage; a
// session's logins name the token it runs on, main when its agent spends it.
func TestVesselsOnTheirToken(t *testing.T) {
	pool := moduletest.Database(t, New())
	ann := &moduleapi.Viewer{Surface: moduleapi.SurfaceDashboard, Email: "ann@example.com", UserID: "4b0c7e1a-5d2f-4c3b-9e8a-1f2d3c4b5a69"}
	if _, err := pool.Exec(t.Context(), `INSERT INTO users (id, email, display_name) VALUES ($1, $2, $2) ON CONFLICT DO NOTHING`,
		ann.UserID, ann.Email); err != nil {
		t.Fatal(err)
	}
	keys := moduletest.NewPersonKeys(ID + "-")
	vessel := func(name string, refs ...poseidonv1alpha1.CredentialRef) *poseidonv1alpha1.Vessel {
		return &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "poseidon"},
			Spec: poseidonv1alpha1.VesselSpec{Harness: ID, CredentialRefs: refs}}
	}
	secret := keys.SecretName(ann.UserID)
	cluster := &moduletest.Cluster{K8s: k8stest.NewBuilder().WithObjects(
		vessel("ves-pinned", poseidonv1alpha1.CredentialRef{SecretRef: "poseidon-credentials"},
			poseidonv1alpha1.CredentialRef{SecretRef: secret, EnvMapping: map[string]string{}}),
		vessel("ves-shared", poseidonv1alpha1.CredentialRef{SecretRef: "poseidon-credentials"}),
	).Build()}
	h := moduletest.New(t, New(), moduletest.WithDB(pool), moduletest.WithCluster(cluster))
	rec := h.Do(ann, http.MethodPost, credentialsPath+"/tokens", `{"token":"sk-ant-oat-`+strings.Repeat("a", 30)+`","label":"max"}`)
	var tok claudecred.Token
	if err := json.Unmarshal(rec.Body.Bytes(), &tok); err != nil || rec.Code != http.StatusCreated {
		t.Fatalf("add = %d %s", rec.Code, rec.Body)
	}
	var pinned poseidonv1alpha1.Vessel
	_ = cluster.K8s.Get(t.Context(), client.ObjectKey{Namespace: "poseidon", Name: "ves-pinned"}, &pinned)
	pinned.Spec.CredentialRefs[1].EnvMapping = map[string]string{tok.DataKey(): tok.EnvKey()}
	if err := cluster.K8s.Update(t.Context(), &pinned); err != nil {
		t.Fatal(err)
	}

	if _, err := pool.Exec(t.Context(), `INSERT INTO claude.claude_token_usage (secret_name, token_id, seven_day_percent, observed_at)
		VALUES ('user-claude-renamed', $1, 100, now() - interval '1 day')`, tok.ID); err != nil {
		t.Fatal(err)
	}
	limits := json.RawMessage(`{"five_hour":{"used_percentage":41,"resets_at":4102444800},"seven_day":{"used_percentage":100,"resets_at":1767225600}}`)
	for _, r := range []moduleapi.AgentReport{
		{Chat: moduleapi.ChatRef{Vessel: "ves-pinned", SessionKey: "k"}, Ended: true, Reason: "error", ErrorKind: "rate_limit", RateLimits: limits},
		{Chat: moduleapi.ChatRef{Vessel: "ves-pinned"}, Reason: "error", ErrorKind: "rate_limit"},
		{Chat: moduleapi.ChatRef{Vessel: "ves-shared"}, Ended: true, Reason: "error", ErrorKind: "overloaded"},
	} {
		if got := h.AgentReport(t.Context(), r); r.Ended && r.ErrorKind == "rate_limit" &&
			(got == nil || got.Window != 5*time.Hour || got.ResetsAt.Unix() != 4102444800) {
			t.Fatalf("limit = %+v, want the 5-hour window: the weekly one already reset", got)
		}
	}
	notes := h.ChatNotes()
	if len(notes) != 1 || notes[0].To.SessionKey != "k" || notes[0].Action.Kind != "claude.limit" ||
		!strings.Contains(notes[0].Text, "**max**") {
		t.Fatalf("notes = %+v, want one claude.limit note naming max", notes)
	}
	usage, _ := h.CredentialStatus(*ann)["claudeUsage"].(map[string]usage)
	if w := usage[tok.ID]; w.FiveHour == nil || w.FiveHour.UsedPercentage != 41 || w.FiveHour.ResetsAt.Unix() != 4102444800 || w.SevenDay != nil {
		t.Fatalf("usage = %+v", usage)
	}

	for _, tc := range []struct {
		vessel string
		sel    moduleapi.AgentSelection
		want   string
	}{
		{"ves-pinned", moduleapi.AgentSelection{Harness: ID}, "max main 0.41"},
		{"ves-pinned", moduleapi.AgentSelection{Harness: "other-cli", Provider: "other"}, "max  0.41"},
		{"ves-shared", moduleapi.AgentSelection{Harness: ID}, ""},
	} {
		rows, err := h.SessionLogins()[0](t.Context(), *ann, moduleapi.LoginVessel{Name: tc.vessel, Sel: tc.sel})
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, r := range rows {
			main := ""
			if r.Main {
				main = "main"
			}
			used := 0.0
			if len(r.Usage) > 0 {
				used = r.Usage[0].Used
			}
			got = fmt.Sprintf("%s %s %.2f", r.Account, main, used)
		}
		if got != tc.want {
			t.Errorf("%s on %v: logins = %q, want %q", tc.vessel, tc.sel, got, tc.want)
		}
	}
}

// A fork of one chat carries its own project dir, found by its transcript or else by its cwd.
func TestKeepChatFiles(t *testing.T) {
	for _, tc := range []struct {
		key, transcript, name string
		keep                  bool
	}{
		{"chat-1", "/data/.claude/projects/-data-sessions-chat-1/a.jsonl", ".claude/projects/-data-sessions-chat-1/a/subagents/x.jsonl", true},
		{"chat-1", "/data/.claude/projects/-moved/a.jsonl", ".claude/projects/-moved/a.jsonl", true},
		{"cht_2.x", "", ".claude/projects/-data-sessions-cht-2-x/b.jsonl", true},
		{"", "", ".claude/projects/-data-workspace/b.jsonl", true},
		{"chat-1", "/data/.claude/projects/-data-sessions-chat-1/a.jsonl", ".claude/projects/-data-workspace/b.jsonl", false},
		{"chat-1", "", ".claude/settings.json", false},
	} {
		if got := keepChatFiles(tc.key, tc.transcript)(tc.name); got != tc.keep {
			t.Errorf("chat %q keeps %s = %v, want %v", tc.key, tc.name, got, tc.keep)
		}
	}
}

// A rate_limit names the weekly window once it is spent and still to reset, else the 5-hour one.
func TestLimitWindow(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	soon, past := now.Add(time.Hour), now.Add(-time.Hour)
	for _, tc := range []struct {
		name   string
		l      limits
		want   time.Duration
		weekly bool
	}{
		{"weekly spent", limits{FiveHour: &window{UsedPercentage: 100, ResetsAt: soon}, SevenDay: &window{UsedPercentage: 99.5, ResetsAt: soon}}, 7 * 24 * time.Hour, true},
		{"weekly spent but reset", limits{FiveHour: &window{UsedPercentage: 96, ResetsAt: soon}, SevenDay: &window{UsedPercentage: 100, ResetsAt: past}}, 5 * time.Hour, false},
		{"5-hour under the status line's last reading", limits{FiveHour: &window{UsedPercentage: 96, ResetsAt: soon}}, 5 * time.Hour, false},
		{"5-hour already reset", limits{FiveHour: &window{UsedPercentage: 100, ResetsAt: past}}, 0, false},
		{"no usage", limits{}, 0, false},
	} {
		got, weekly := limitWindow(tc.l, now)
		var w time.Duration
		if got != nil {
			w = got.Window
		}
		if w != tc.want || weekly != tc.weekly {
			t.Errorf("%s: window %v weekly %v, want %v %v", tc.name, w, weekly, tc.want, tc.weekly)
		}
	}
}
