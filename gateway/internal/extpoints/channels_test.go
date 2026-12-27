package extpoints

import (
	"context"
	"errors"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// fakeChannel answers every chat with accepts, counting its AcceptsDashboard calls.
type fakeChannel struct {
	accepts bool
	err     error
	calls   *int
	panics  bool
}

func (f fakeChannel) Reply(context.Context, moduleapi.ChannelChat, string) error {
	if f.panics {
		panic("boom")
	}
	return f.err
}

func (f fakeChannel) Notify(context.Context, moduleapi.ChannelChat, string) error { return f.err }

func (f fakeChannel) Link(c moduleapi.ChannelChat) string { return "https://x/" + c.ExternalKey }

func (f fakeChannel) AcceptsDashboard(_ context.Context, chats []moduleapi.ChannelChat) ([]bool, error) {
	*f.calls++
	out := make([]bool, len(chats))
	for i := range out {
		out[i] = f.accepts
	}
	return out, f.err
}

// One channel per source and per module, none on core's own; each call reaches the running
// channel of the chat's source, a batch costs one call per channel, and a failure stays its own.
func TestChannels(t *testing.T) {
	var slackCalls, mailCalls int
	c := NewChannels()
	if err := c.Claim("slack", "slack", fakeChannel{accepts: true, calls: &slackCalls}); err != nil {
		t.Fatal(err)
	}
	if err := c.Claim("mail", "email", fakeChannel{err: errors.New("down"), calls: &mailCalls, panics: true}); err != nil {
		t.Fatal(err)
	}
	for name, claim := range map[string]func() error{
		"core's source":       func() error { return c.Claim("x", "dashboard", fakeChannel{}) },
		"a claimed source":    func() error { return c.Claim("x", "slack", fakeChannel{}) },
		"a blank source":      func() error { return c.Claim("x", " ", fakeChannel{}) },
		"a second per module": func() error { return c.Claim("slack", "teams", fakeChannel{}) },
		"a nil channel":       func() error { return c.Claim("x", "teams", nil) },
	} {
		if claim() == nil {
			t.Errorf("%s: claimed", name)
		}
	}
	c.SetState(states(map[string]string{"off": CodeDisabled}))
	if err := c.Claim("off", "teams", fakeChannel{calls: new(int)}); err != nil {
		t.Fatal(err)
	}
	c.Seal()

	chat := func(source string) moduleapi.ChannelChat {
		return moduleapi.ChannelChat{Source: source, ExternalKey: "k"}
	}
	ctx := context.Background()
	for _, tc := range []struct {
		source   string
		reply    error
		link     string
		accepted bool
	}{
		{"slack", nil, "https://x/k", true},
		{"email", errors.New("panicked"), "https://x/k", false},
		{"teams", moduleapi.ErrNoChannel, "", false},
		{"dashboard", moduleapi.ErrNoChannel, "", false},
	} {
		err := c.Reply(ctx, chat(tc.source), "hi")
		if (err == nil) != (tc.reply == nil) || errors.Is(tc.reply, moduleapi.ErrNoChannel) != errors.Is(err, moduleapi.ErrNoChannel) {
			t.Errorf("%s: Reply = %v, want %v", tc.source, err, tc.reply)
		}
		if got := c.Link(chat(tc.source)); got != tc.link {
			t.Errorf("%s: Link = %q, want %q", tc.source, got, tc.link)
		}
	}
	got, err := c.AcceptsDashboard(ctx, []moduleapi.ChannelChat{chat("slack"), chat("dashboard"), chat("slack"), chat("email"), chat("teams")})
	if err == nil || len(got) != 5 || !got[0] || got[1] || !got[2] || got[3] || got[4] {
		t.Errorf("AcceptsDashboard = %v, %v; want [true false true false false] and email's error", got, err)
	}
	if slackCalls != 1 || mailCalls != 1 {
		t.Errorf("calls: slack %d, email %d; want one each", slackCalls, mailCalls)
	}
	var none *Channels
	if err := none.Notify(ctx, chat("slack"), "x"); !errors.Is(err, moduleapi.ErrNoChannel) {
		t.Errorf("nil registry Notify = %v", err)
	}

	c2 := NewChannels()
	if err := c2.Claim("slack", "slack", fakeChannel{}); err != nil {
		t.Fatal(err)
	}
	c2.Withdraw("slack")
	if got := c2.ClaimedOwner("slack"); got != "slack" {
		t.Fatalf("ClaimedOwner after Withdraw = %q, want slack", got)
	}
	if err := c2.CheckClaim("other", "slack"); err == nil {
		t.Fatal("CheckClaim after Withdraw allowed a second module to claim slack")
	}
}

type customConflictChannel struct{ fakeChannel }

func (customConflictChannel) DashboardConflict() (string, string) {
	return "thread_locked", "Detach this thread"
}
func TestDashboardConflict(t *testing.T) {
	c := NewChannels()
	if err := c.Claim("messenger", "thread", customConflictChannel{}); err != nil {
		t.Fatal(err)
	}
	if code, msg := c.DashboardConflict("thread"); code != "thread_locked" || msg != "Detach this thread" {
		t.Fatal(code, msg)
	}
	c.Withdraw("messenger")
	if code, _ := c.DashboardConflict("thread"); code != "thread_attached" {
		t.Fatal(code)
	}
}
