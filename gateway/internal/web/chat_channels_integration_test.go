package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// A channel's chat lists and opens with its channel's link and detached state, and takes a
// dashboard turn only once its channel accepts it; with no channel it is attached and unlinked.
func TestChatChannelsIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	store := chatstore.New(database)
	const owner, space = "channels@example.com", "rooms/CHAN"
	author, err := store.EnsureUser(ctx, owner, "Channels")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, vessel       string
		claimed, detached  bool
		link, listedVessel string
		prompt             int
	}{
		{"attached", "session-chan-a", true, false, "link:rooms/CHAN|rooms/CHAN/threads/A", "", http.StatusConflict},
		{"detached", "session-chan-d", true, true, "link:rooms/CHAN|rooms/CHAN/threads/D", "session-chan-d", http.StatusAccepted},
		{"no channel", "session-chan-n", false, true, "", "", http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			thread := space + "/threads/" + map[string]string{"attached": "A", "detached": "D", "no channel": "N"}[tc.name]
			chatID, err := store.EnsureChatOnVessel(ctx, author, "example_chat", space+"|"+thread, tc.vessel, tc.name)
			if err != nil {
				t.Fatal(err)
			}
			v := cliVessel(tc.vessel, poseidonv1alpha1.VesselPhaseRunning)
			v.Spec.OwnerID, v.Spec.OwnerEmail = testUserID(owner), owner
			if v.Annotations, err = (chatsession.Origin{Source: "example_chat", Key: space + "|" + thread}).Annotations(); err != nil {
				t.Fatal(err)
			}
			h := newChatHandler(t, true, v)
			withChatStore(h, store)
			if tc.claimed {
				ch := keyChannel{}
				if tc.detached {
					ch = keyChannel{chatID: true}
				}
				if err := h.Channels().Claim("example-chat", "example_chat", ch); err != nil {
					t.Fatal(err)
				}
			}

			get := func(path string) map[string]any {
				rr := httptest.NewRecorder()
				h.HandleChats(rr, authed(httptest.NewRequest(http.MethodGet, path, nil), "chan-sub", owner))
				var body map[string]any
				if rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &body) != nil {
					t.Fatalf("GET %s: %d %s", path, rr.Code, rr.Body)
				}
				return body
			}
			var listed map[string]any
			for _, r := range listedRows[map[string]any](t, h, authed(httptest.NewRequest(http.MethodGet, "/api/sidebar", nil), "chan-sub", owner)) {
				if r["id"] == chatID {
					listed = r
				}
			}
			for where, row := range map[string]map[string]any{"list": listed, "chat": get("/api/chats/" + chatID)} {
				wantDetached := tc.claimed && tc.detached
				if row == nil || (row["detached"] == true) != wantDetached || str(row["threadUrl"]) != tc.link || str(row["vessel"]) != tc.listedVessel {
					t.Errorf("%s row = %v; want detached %v, link %q, vessel %q", where, row, wantDetached, tc.link, tc.listedVessel)
				}
			}
			rr := httptest.NewRecorder()
			h.HandleSessions(rr, authed(httptest.NewRequest(http.MethodPost, "/api/sessions/"+tc.vessel+"/prompt", strings.NewReader(`{"prompt":"hi"}`)), "chan-sub", owner))
			if rr.Code != tc.prompt {
				t.Errorf("prompt = %d %s, want %d", rr.Code, rr.Body, tc.prompt)
			}
		})
	}
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// keyChannel links a chat by its key and lets the dashboard send into the chats it names.
type keyChannel map[string]bool

func (keyChannel) Reply(context.Context, moduleapi.ChannelChat, string) error  { return nil }
func (keyChannel) Notify(context.Context, moduleapi.ChannelChat, string) error { return nil }
func (keyChannel) Link(chat moduleapi.ChannelChat) string                      { return "link:" + chat.ExternalKey }

func (k keyChannel) AcceptsDashboard(_ context.Context, chats []moduleapi.ChannelChat) ([]bool, error) {
	out := make([]bool, len(chats))
	for i, chat := range chats {
		out[i] = k[chat.ID]
	}
	return out, nil
}
