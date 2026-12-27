package vessel

import (
	"context"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
)

// A chat's vessel carries its source and key, and the key as the chat-space/chat-thread pair the
// operator and older gateways read; a vessel with no chat streams to its dashboard chat.
func TestEnsureForChat_CreatesCliVessel(t *testing.T) {
	cases := []struct {
		name   string
		origin chatsession.Origin
		want   map[string]string
	}{
		{"external chat thread", chatsession.Origin{Source: "example_chat", Key: "rooms/AAA|rooms/AAA/threads/X"},
			map[string]string{chatsession.ChatSpaceAnnotation: "rooms/AAA", chatsession.ChatThreadAnnotation: "rooms/AAA/threads/X",
				chatsession.SourceAnnotation: "example_chat", chatsession.KeyAnnotation: "rooms/AAA|rooms/AAA/threads/X"}},
		{"key without a thread", chatsession.Origin{Source: "slack", Key: "C123"},
			map[string]string{chatsession.ChatSpaceAnnotation: "C123", chatsession.ChatThreadAnnotation: "",
				chatsession.SourceAnnotation: "slack", chatsession.KeyAnnotation: "C123"}},
		{"key naming no space is refused", chatsession.Origin{Source: "slack", Key: "|x"}, nil},
		{"chat with no source is refused", chatsession.Origin{Key: "C123|t"}, nil},
		{"no chat", chatsession.Origin{}, map[string]string{chatsession.ChatSpaceAnnotation: chatsession.DashboardChatSpace}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newTestRouter(t)
			riley := person("riley@example.com")
			give(t, r, riley.ID)
			v, isNew, err := r.EnsureForChat(context.Background(), "session-thread", tc.origin, "fix the build", nil,
				poseidonv1alpha1.VesselAgentModeBuild, riley)
			if tc.want == nil {
				if err == nil {
					t.Fatalf("EnsureForChat created %s, want a refusal", v.Name)
				}
				return
			}
			if err != nil || !isNew {
				t.Fatalf("EnsureForChat = new %v, err %v; want a new vessel", isNew, err)
			}
			if v.Spec.OwnerID != riley.ID {
				t.Fatalf("owner %q", v.Spec.OwnerID)
			}
			var stored poseidonv1alpha1.Vessel
			if err := r.K8s.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: v.Name}, &stored); err != nil {
				t.Fatalf("created vessel not found: %v", err)
			}
			for k, want := range tc.want {
				if got, ok := stored.Annotations[k]; !ok || got != want {
					t.Errorf("annotation %s = %q (set %v), want %q", k, got, ok, want)
				}
			}
			if _, ok := stored.Annotations[chatsession.SourceAnnotation]; ok != (tc.origin.Source != "") {
				t.Errorf("source annotation set = %v for origin %+v", ok, tc.origin)
			}
		})
	}
}

// Only the users.id makes two vessels one owner's; an empty id matches nobody.
func TestSameOwner(t *testing.T) {
	for _, tc := range []struct {
		caller, target string
		want           bool
	}{
		{"u-1", "u-1", true},
		{"u-1", "u-2", false},
		{"", "", false},
	} {
		if got := SameOwner(tc.caller, tc.target); got != tc.want {
			t.Errorf("SameOwner(%q, %q) = %v, want %v", tc.caller, tc.target, got, tc.want)
		}
	}
}

// TestChatThreadIsNotMirroredIntegration pins the chat/feature split at the
// create-path: an external chat thread's vessel gets no product item (a conversation
// is not board work — it earns a card later, via /agent/pr, a decomposition, or a
// human), while a non-chat spawn (the GitHub webhook) is mirrored immediately.
// Skipped without POSEIDON_TEST_DATABASE_URL.
func TestChatThreadIsNotMirroredIntegration(t *testing.T) {
	r := newTreeRouter(t)
	r.Items = openTreeStore(t)
	ctx := context.Background()
	riley := ownerRow(t, "riley@example.com")
	give(t, r, riley.ID)

	chatVessel, _, err := r.EnsureForChat(ctx, "session-mirror", chatsession.Origin{Source: "example_chat", Key: "rooms/AAA|threads/mirror-test"},
		"quick question", nil, poseidonv1alpha1.VesselAgentModeBuild, riley)
	if err != nil {
		t.Fatalf("EnsureForChat: %v", err)
	}
	if work, err := r.Items.ChatWorkByVessels(ctx, []string{chatVessel.Name}); err != nil || work[chatVessel.Name].Status != "" {
		t.Fatalf("chat thread vessel: ChatWorkByVessels = %+v (err %v), want untracked", work, err)
	}

	hookVessel, err := r.CreateForVCS(ctx, "", "review PR 42", riley)
	if err != nil {
		t.Fatalf("CreateForVCS: %v", err)
	}
	if work, err := r.Items.ChatWorkByVessels(ctx, []string{hookVessel.Name}); err != nil || work[hookVessel.Name].Status == "" {
		t.Fatalf("webhook vessel: ChatWorkByVessels = %+v (err %v), want tracked", work, err)
	}
	if got := hookVessel.Annotations[chatsession.ChatSpaceAnnotation]; got != chatsession.DashboardChatSpace {
		t.Fatalf("webhook vessel streams to chat space %q, want its dashboard chat", got)
	}
}

// A thread moves off its vessel only once the vessel was deleted, never while its first
// message is still creating it.
func TestVesselGoneIntegration(t *testing.T) {
	r := newTestRouter(t)
	r.Items = openTreeStore(t)
	ctx := context.Background()
	pending, deleted := NewName(), NewName()
	database := dbtest.OpenDB(t)
	if _, err := database.Pool.Exec(ctx, `WITH u AS (INSERT INTO users (email, display_name) VALUES ('gone@example.com', 'Gone')
		ON CONFLICT (email) DO UPDATE SET display_name = EXCLUDED.display_name RETURNING id)
		INSERT INTO vessels (name, owner_id, gone_at) SELECT $1, id, now() FROM u`, deleted); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{pending: false, deleted: true} {
		if got := r.VesselGone(ctx, name); got != want {
			t.Errorf("VesselGone(%s) = %v, want %v", name, got, want)
		}
	}
}
