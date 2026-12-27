package agentapi

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chathub"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
)

// A dashboard status publishes under the key its SSE subscription reads (vessel name, or session key so
// siblings stay apart); a non-dashboard vessel or nil hub publishes nothing.
func TestStatus_PublishesUnderTheChatsKey(t *testing.T) {
	const key = "chat-deadbeef00"
	keyed := vesNoChat("v1", "v1-auth")
	keyed.Spec.OwnerID, keyed.Spec.OwnerEmail = "riley@example.com", "riley@example.com"
	keyed.Annotations = map[string]string{vessel.ChatSessionAnnotationPrefix + key: chatsession.DashboardChatSpace + "|" + key}
	dedicated := func() *poseidonv1alpha1.Vessel { return vesDashboardDedicated("v1", "v1-auth", "riley@example.com") }
	for _, tc := range []struct {
		name       string
		v          *poseidonv1alpha1.Vessel
		noHub      bool
		sessionKey string
		listen     string
		heard      bool
	}{
		{"dedicated chat by vessel name", dedicated(), false, "", "v1", true},
		{"vessel chat by session key", keyed, false, key, key, true},
		{"unregistered foreign dashboard session key", dedicated(), false, "other-vessel", "other-vessel", false},
		{"non-dashboard vessel", ves("v1", "v1-auth"), false, "", "v1", false},
		{"nil hub", dedicated(), true, "", "v1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := chathub.New()
			events, cancel := hub.Subscribe(tc.listen)
			defer cancel()
			status := &StatusLine{Hub: hub}
			if tc.noHub {
				status.Hub = nil
			}
			status.publish(context.Background(), tc.v, tc.sessionKey, chathub.PhaseTool, "Querying ClickHouse")
			select {
			case ev := <-events:
				if !tc.heard || ev.Kind != chathub.KindStatus || ev.Phase != chathub.PhaseTool || ev.Label != "Querying ClickHouse" {
					t.Fatalf("hub event = %+v, want heard=%v", ev, tc.heard)
				}
			default:
				if tc.heard {
					t.Fatal("hub received no status event")
				}
			}
		})
	}
}

// A live frame refreshes the heartbeat of the reporting chat when it has work in flight, on every
// chat origin; an idle chat is never resurrected.
func TestStatus_RefreshesHeartbeatOfLiveWork(t *testing.T) {
	stale := metav1.NewTime(time.Now().Add(-10 * time.Minute))
	idle, busy := poseidonv1alpha1.VesselActivityIdle, poseidonv1alpha1.VesselActivityBusy
	for _, tc := range []struct {
		name  string
		v     *poseidonv1alpha1.Vessel
		chat  poseidonv1alpha1.VesselChat
		fresh bool
	}{
		{"dashboard workflow", vesDashboardDedicated("v1", "v1-auth", "riley@example.com"), poseidonv1alpha1.VesselChat{Activity: idle, BackgroundTasks: 1}, true},
		{"external chat workflow", ves("v1", "v1-auth"), poseidonv1alpha1.VesselChat{Activity: idle, BackgroundTasks: 1}, true},
		{"external chat busy turn", ves("v1", "v1-auth"), poseidonv1alpha1.VesselChat{Activity: busy}, true},
		{"idle", ves("v1", "v1-auth"), poseidonv1alpha1.VesselChat{Activity: idle}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.chat.LastActive = &stale
			tc.v.Status.Chats = map[string]poseidonv1alpha1.VesselChat{ownChat: tc.chat}
			h := newHarness(t, tc.v, sec("v1-auth", "good-token"))
			status := &StatusLine{Hub: chathub.New(), Router: h.router}
			status.publish(context.Background(), ptr(readActivity(t, h.client, "v1")), "", chathub.PhaseTool, "")
			got := chatOf(readActivity(t, h.client, "v1"), ownChat).LastActive
			if fresh := got.After(stale.Time); fresh != tc.fresh {
				t.Errorf("heartbeat refreshed = %v, want %v", fresh, tc.fresh)
			}
		})
	}
}

func TestShellLabel(t *testing.T) {
	for cmd, want := range map[string]string{
		"git clone https://github.com/octocat/hello-world.git": "Cloning hello-world",
		"psql -c 'select 1'":                    "Querying Postgres",
		"go test ./...":                         "Running Go",
		"dotnet build":                          "Running a command",
		"curl -s https://example.com:8443/ping": "Fetching data",
	} {
		if got := shellLabel(cmd); got != want {
			t.Errorf("shellLabel(%q) = %q, want %q", cmd, got, want)
		}
	}
}
