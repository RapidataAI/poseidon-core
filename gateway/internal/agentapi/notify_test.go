package agentapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
)

// The ping is best effort: it posts to the originating thread even without a reason (the harness
// could not extract the question), and a vessel with no external chat thread is no error.
func TestNotify_Acks(t *testing.T) {
	for _, tc := range []struct {
		name string
		v    *poseidonv1alpha1.Vessel
		body string
	}{
		{"chat thread", ves("t-abc", "t-abc-auth"), `{"reason":"Which database should I target?"}`},
		{"no reason", ves("t-abc", "t-abc-auth"), `{}`},
		{"no chat thread", vesNoChat("t-abc", "t-abc-auth"), `{"reason":"anybody there?"}`},
	} {
		var req NotifyRequest
		_ = json.Unmarshal([]byte(tc.body), &req)
		notice := &WaitNotice{Channels: externalChannels(t, true)}
		if err := notice.ping(context.Background(), tc.v, req); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
}

type oneChatID string

func (id oneChatID) ChatIDBySourceKey(context.Context, string, string) (string, error) {
	return string(id), nil
}

// The channel refuses every post, so a ping that reaches it fails.
func TestNotify_SkipsDetachedChat(t *testing.T) {
	channels := extpoints.NewChannels()
	if err := channels.Claim("example-chat", chatsession.UnlabeledSource,
		testChannel{delivers: true, refuses: true, detached: []string{"cht_detached"}}); err != nil {
		t.Fatal(err)
	}
	for id, wantPost := range map[oneChatID]bool{"cht_attached": true, "cht_detached": false} {
		notice := &WaitNotice{Channels: channels, Chats: id}
		err := notice.ping(context.Background(), ves("t-abc", "t-abc-auth"), NotifyRequest{Reason: "Which one?"})
		if (err != nil) != wantPost {
			t.Errorf("%s: ping = %v, want posted %v", id, err, wantPost)
		}
	}
}

func TestNotifyText(t *testing.T) {
	const header = "🙋 *Poseidon needs your input to continue.*"

	full := notifyText("Which DB?", "", "https://s.example/x")
	if !strings.HasPrefix(full, header) {
		t.Errorf("missing header line: %q", full)
	}
	if !strings.Contains(full, "Which DB?") {
		t.Errorf("missing reason: %q", full)
	}
	if !strings.Contains(full, "Open the session to answer: https://s.example/x") {
		t.Errorf("missing session link: %q", full)
	}

	// A plan review prepends the review header ahead of the raw plan markdown so
	// the external chat ping (which has no Approve button) still tells the reader
	// how to approve.
	plan := notifyText("## Step 1\nDo the thing", poseidonv1alpha1.WaitKindPlan, "")
	if !strings.Contains(plan, "Plan ready for review") {
		t.Errorf("missing plan review header: %q", plan)
	}
	if !strings.Contains(plan, "## Step 1") {
		t.Errorf("missing plan body: %q", plan)
	}

	// No reason and no URL: just the generic header, no dangling blank lines.
	bare := notifyText("   ", "", "")
	if bare != header {
		t.Errorf("bare ping = %q, want just the header", bare)
	}
}

func TestClampReason(t *testing.T) {
	if got := clampReason("short"); got != "short" {
		t.Errorf("short reason mutated: %q", got)
	}

	// Over-length input is truncated to the byte ceiling...
	long := strings.Repeat("a", maxNotifyReason+100)
	if got := clampReason(long); len(got) != maxNotifyReason {
		t.Errorf("len = %d, want %d", len(got), maxNotifyReason)
	}

	// ...but never left holding an invalid UTF-8 fragment from a split rune.
	// "世" is 3 bytes; a slice landing mid-rune must drop the partial rune.
	multibyte := strings.Repeat("世", maxNotifyReason) // 3*maxNotifyReason bytes
	if got := clampReason(multibyte); !utf8.ValidString(got) {
		t.Errorf("clamped multibyte reason is not valid UTF-8: %q", got)
	}
}
