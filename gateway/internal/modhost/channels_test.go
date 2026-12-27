package modhost

import (
	"context"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agentapi"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

type nopChannel struct{}

func (nopChannel) Reply(context.Context, moduleapi.ChannelChat, string) error  { return nil }
func (nopChannel) Notify(context.Context, moduleapi.ChannelChat, string) error { return nil }
func (nopChannel) Link(moduleapi.ChannelChat) string                           { return "" }
func (nopChannel) AcceptsDashboard(_ context.Context, c []moduleapi.ChannelChat) ([]bool, error) {
	return make([]bool, len(c)), nil
}

type ownerLinker struct{}

func (ownerLinker) ImageLink(_ context.Context, owner, ref string) (string, bool) {
	return "https://img/" + owner + "/" + ref, true
}

// A module claims one source nobody else holds and never core's; a failed module's channel is
// off; ImageLink publishes for the vessel's owner, whatever the module would name.
func TestModuleChannels(t *testing.T) {
	claim := func(id string, sources ...string) moduleapi.Module {
		return fakeModule{man: manifest(id, moduleapi.Paths{}), provision: func(h moduleapi.Host) error {
			for _, s := range sources {
				h.Channels().Claim(s, nopChannel{})
			}
			return nil
		}}
	}
	h, err := newListed(Config{Log: quiet, Modules: []moduleapi.Module{
		claim("slack", "slack"), claim("copycat", "slack"), claim("thief", "dashboard"), claim("greedy", "a", "b"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	channels := extpoints.NewChannels()
	ves := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "session-a"}, Spec: poseidonv1alpha1.VesselSpec{OwnerID: "u-mona", OwnerEmail: "mona@example.com"}}
	cp := &agentapi.ChatPoint{Images: ownerLinker{},
		Vessel: func(context.Context, string) (*poseidonv1alpha1.Vessel, error) { return ves, nil }}
	h.Provision(context.Background(), Services{Authz: moduletest.AllowAll{}, Channels: channels, Chats: cp})
	for id, want := range map[string]Status{"slack": StatusOK, "copycat": StatusFailed, "thief": StatusFailed, "greedy": StatusFailed} {
		if got := h.byID[id].status(); got != want {
			t.Errorf("%s: %s, want %s", id, got, want)
		}
	}
	ctx := context.Background()
	if err := channels.Reply(ctx, moduleapi.ChannelChat{Source: "slack"}, "hi"); err != nil {
		t.Errorf("slack Reply = %v", err)
	}
	if err := channels.Reply(ctx, moduleapi.ChannelChat{Source: "a"}, "hi"); err == nil {
		t.Error("a failed module's channel answered")
	}
	h.fail(h.byID["slack"], "mount", nil)
	if err := channels.Reply(ctx, moduleapi.ChannelChat{Source: "slack"}, "hi"); err == nil {
		t.Error("slack answered after it failed")
	}
	mh := &moduleHost{h: h, m: h.byID["slack"]}
	other := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: "session-b"}}
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want string
	}{
		{"outside a request", ctx, "https://img/u-mona/a.png"},
		{"the calling vessel", agentapi.WithVessel(ctx, ves), "https://img/u-mona/a.png"},
		{"another vessel than the caller", agentapi.WithVessel(ctx, other), ""},
	} {
		if link, _ := mh.Chats().ImageLink(tc.ctx, moduleapi.ChatRef{Vessel: "session-a"}, "a.png"); link != tc.want {
			t.Errorf("%s: ImageLink = %q, want %q", tc.name, link, tc.want)
		}
	}
	ves.Spec.OwnerID = ""
	if link, ok := mh.Chats().ImageLink(ctx, moduleapi.ChatRef{Vessel: "session-a"}, "a.png"); ok {
		t.Errorf("ImageLink for a vessel with no owner = %q", link)
	}
}
