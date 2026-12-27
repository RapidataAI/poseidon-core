package server

import (
	"io"
	"log/slog"
	"slices"
	"testing"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agentapi"
	"github.com/RapidataAI/poseidon-core/gateway/internal/modhost"
	pkgpacks "github.com/RapidataAI/poseidon-core/pkg/packs"
)

func TestPackFeaturesOfferExposuresOnlyWhenVesselsGetThem(t *testing.T) {
	host, err := modhost.New(modhost.Config{Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, baseDomain, devStack, tcpHost string
		want                                bool
	}{
		{"no session subdomains", "", `[{"name":"web","port":4000}]`, "", false},
		{"subdomains but nothing exposed", "sessions.example", "", "", false},
		{"a dev-stack port", "sessions.example", `[{"name":"web","port":4000}]`, "", true},
		{"only TCP ports to take", "sessions.example", "", "tcp.example", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("POSEIDON_VESSEL_EXPOSED_PORTS", tc.devStack)
			inf := &infra{modules: host, sessionBaseDomain: tc.baseDomain, tcpPool: agentapi.TCPPool{Host: tc.tcpHost}}
			if got := slices.Contains(inf.packFeatures(nil), pkgpacks.FeatureExposures); got != tc.want {
				t.Fatalf("exposures offered = %v, want %v", got, tc.want)
			}
		})
	}
}
