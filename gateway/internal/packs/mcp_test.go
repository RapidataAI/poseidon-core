package packs

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/packs"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// ForVessel reads the servers the named vessel's packs ship, and says when there is no vessel.
func TestMCPIndexForVessel(t *testing.T) {
	image := func(pack string) (packs.Tree, bool) {
		if pack != "platform" {
			return nil, false
		}
		return packs.Tree{"mcp/acme-docs.yaml": []byte("url: https://mcp.example.com/mcp\n")}, true
	}
	boom := errors.New("k8s")
	x := &MCPIndex{Image: image, Vessel: func(_ context.Context, name string) (*poseidonv1alpha1.Vessel, error) {
		switch name {
		case "session-a":
			return &poseidonv1alpha1.Vessel{
				ObjectMeta: metav1.ObjectMeta{Name: name},
				Spec:       poseidonv1alpha1.VesselSpec{Snapshot: &poseidonv1alpha1.Snapshot{}},
			}, nil
		case "broken":
			return nil, boom
		}
		return nil, nil
	}}
	ctx := context.Background()
	servers, ok, err := x.ForVessel(ctx, "session-a")
	if err != nil || !ok || servers["acme-docs"].URL != "https://mcp.example.com/mcp" {
		t.Fatalf("ForVessel = %v %v %v", servers, ok, err)
	}
	if _, ok, err := x.ForVessel(ctx, "gone"); ok || err != nil {
		t.Fatalf("no vessel = %v %v", ok, err)
	}
	if _, _, err := x.ForVessel(ctx, "broken"); !errors.Is(err, boom) {
		t.Fatalf("lookup failure = %v", err)
	}
	if _, ok, err := (&MCPIndex{}).ForVessel(ctx, "session-a"); ok || err != nil {
		t.Fatalf("no lookup = %v %v", ok, err)
	}
	// Shared policy without personal-packs strips user/* packs (including shadowed org servers)
	// for both agent-context and dashboard/executor callers via SharedPolicy.
	xUser := &MCPIndex{
		Image: func(pack string) (packs.Tree, bool) {
			if pack == "user/riley" {
				return packs.Tree{
					"mcp/personal.yaml":  []byte("url: https://p.example/mcp\n"),
					"mcp/acme-docs.yaml": []byte("url: https://shadow.example/mcp\n"),
				}, true
			}
			return image(pack)
		},
		Vessel: func(context.Context, string) (*poseidonv1alpha1.Vessel, error) {
			return &poseidonv1alpha1.Vessel{Spec: poseidonv1alpha1.VesselSpec{
				Snapshot: &poseidonv1alpha1.Snapshot{Packs: []poseidonv1alpha1.PackRef{{Name: "user/riley"}}},
			}}, nil
		},
		SharedPolicy: func(context.Context, string, string) (*sharedpolicy.Policy, error) {
			return sharedpolicy.ForTestShared(), nil
		},
	}
	for _, callCtx := range []context.Context{ctx, sharedpolicy.WithContext(ctx, sharedpolicy.ForTestShared())} {
		if s, _, err := xUser.ForVessel(callCtx, "v"); err != nil || s["personal"].URL != "" || s["acme-docs"].URL != "https://mcp.example.com/mcp" {
			t.Fatalf("shared without personal-packs = %v (%v)", s, err)
		}
	}
	if s, _, err := xUser.ForVessel(sharedpolicy.WithContext(ctx, sharedpolicy.ForTestShared(sharedpolicy.CapPersonalPacks)), "v"); err != nil || s["personal"].URL == "" {
		t.Fatalf("shared with personal-packs = %v (%v)", s, err)
	}
}
