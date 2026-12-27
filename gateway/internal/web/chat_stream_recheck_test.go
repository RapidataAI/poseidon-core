package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/testdb"
)

// streamCookie stands in for *auth.Handler: every request carries the cookie whose token hashes to hash.
type streamCookie struct{ hash []byte }

func (c streamCookie) StreamToken(*http.Request) (auth.StreamToken, bool) {
	return auth.StreamToken{Hash: c.hash, PrevValidSince: time.Now().Add(-time.Minute)}, true
}

func (streamCookie) Live(s auth.Session) bool { return time.Now().Before(s.ExpiresAt) }

// An open chat stream's minute re-check closes it once the session, the person's role, their share
// or the chat is gone, all read in one query. Needs POSEIDON_TEST_DATABASE_URL.
func TestChatStreamRecheck(t *testing.T) {
	ctx := context.Background()
	token := []byte("stream-recheck-token")
	h, _ := newWebTest(t, withConfig(func(cfg *Config) {
		cfg.StreamAuth = streamCookie{hash: token}
		members := &authz.PolicyHolder{}
		members.Store(authz.Compile(nil, nil, nil, []poseidonv1alpha1.PoseidonRoleBinding{{ObjectMeta: metav1.ObjectMeta{Name: "m"},
			Spec: poseidonv1alpha1.PoseidonRoleBindingSpec{RoleRef: authz.RoleMember,
				Subjects: []poseidonv1alpha1.Subject{{Kind: poseidonv1alpha1.SubjectGroup, Name: "stream-members"}}}}}))
		cfg.Policy = &authz.Service{Subjects: cfg.ChatStore, Bindings: members}
	}))
	pool, err := testdb.SharedPool(os.Getenv("POSEIDON_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	owner, viewer := testUserID("stream-owner@example.com"), testUserID("stream-viewer@example.com")
	if _, err := pool.Exec(ctx, `UPDATE users SET idp_groups = '{stream-members}', idp_groups_at = now() WHERE id = ANY($1::uuid[])`, []string{owner, viewer}); err != nil {
		t.Fatal(err)
	}
	chatID, err := h.chatStore.EnsureChatBySourceKey(ctx, owner, chatstore.SourceDashboard, "chat-stream-recheck", "")
	if err != nil {
		t.Fatal(err)
	}
	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	signIn := func(t *testing.T, userID string, expires time.Duration) {
		t.Helper()
		exec(t, `DELETE FROM auth_sessions WHERE token_hash = $1`, token)
		exec(t, `INSERT INTO auth_sessions (token_hash, sub, email, user_id, expires_at) VALUES ($1, 's', 'e', $2, now() + make_interval(secs => $3))`,
			token, userID, expires.Seconds())
	}
	share := func(t *testing.T) {
		t.Helper()
		if ok, err := h.chatStore.ShareChatWith(ctx, chatID, owner, viewer, chatstore.ShareViewer); err != nil || !ok {
			t.Fatalf("share = %v, %v", ok, err)
		}
	}
	for _, tc := range []struct {
		name    string
		viewer  string
		prepare func(t *testing.T)
		want    bool
	}{
		{"the author with a live session", owner, func(t *testing.T) { signIn(t, owner, time.Hour) }, true},
		{"an expired session", owner, func(t *testing.T) { signIn(t, owner, -time.Minute) }, false},
		{"no session holds the cookie", owner, func(t *testing.T) { exec(t, `DELETE FROM auth_sessions WHERE token_hash = $1`, token) }, false},
		{"another person's session", viewer, func(t *testing.T) { signIn(t, owner, time.Hour) }, false},
		{"a viewer the chat is shared with", viewer, func(t *testing.T) { signIn(t, viewer, time.Hour); share(t) }, true},
		{"a viewer whose share was taken back", viewer, func(t *testing.T) {
			exec(t, `DELETE FROM chat_members WHERE chat_id = $1 AND user_id = $2`, chatID, viewer)
		}, false},
		{"a dashboard poster whose share was taken back", viewer, func(t *testing.T) {
			if _, err := h.chatStore.AppendText(ctx, chatID, chatstore.RoleUser, viewer, "posted"); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"a poster in a channel thread", viewer, func(t *testing.T) {
			exec(t, `UPDATE chats SET source = 'channel' WHERE id = $1`, chatID)
		}, true},
		{"a person whose role was taken away", owner, func(t *testing.T) {
			signIn(t, owner, time.Hour)
			exec(t, `UPDATE users SET idp_groups = '{}' WHERE id = $1`, owner)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.prepare(t)
			rec := chatstore.ChatRecord{ID: chatID, AuthorID: owner}
			if got := h.sessions.verifyStreamAccess(ctx, httptest.NewRequest(http.MethodGet, "/", nil), tc.viewer, rec); got != tc.want {
				t.Fatalf("verifyStreamAccess = %v, want %v", got, tc.want)
			}
		})
	}
}
