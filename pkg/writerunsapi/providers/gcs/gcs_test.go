package gcs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/writerunsapi"
)

type fakeMinter struct {
	account string
	access  []Access
}

func (f *fakeMinter) Mint(_ context.Context, account string, access []Access) (string, error) {
	f.account, f.access = account, access
	return "ya29.downscoped", nil
}

func TestGCSWrite(t *testing.T) {
	const buckets = "media=prod-gsa@p.iam.gserviceaccount.com, exports=prod-gsa@p.iam.gserviceaccount.com," +
		"test-media=test-gsa@t.iam.gserviceaccount.com, typo-no-account"
	cases := []struct {
		name, env string
		caps      []string
		wantErr   string
		wantScope string
		wantRules []Access
	}{
		{name: "no buckets configured", caps: []string{"gcs:write->media"}, wantErr: "POSEIDON_RUN_GCS_WRITE_BUCKETS"},
		{name: "unlisted bucket", env: buckets, caps: []string{"gcs:write->other"}, wantErr: "may not name bucket"},
		{name: "malformed pair is not grantable", env: buckets, caps: []string{"gcs:write->typo-no-account"}, wantErr: "may not name bucket"},
		{name: "two environments", env: buckets, caps: []string{"gcs:write->media", "gcs:write->test-media"},
			wantErr: "one run per service account"},
		{name: "bucket and prefix in one token", env: buckets,
			caps:      []string{"gcs:write->media/acme/", "gcs:write->exports"},
			wantScope: "media/acme/ exports",
			wantRules: []Access{{"media", "acme/"}, {"exports", ""}}},
		{name: "prefix without a slash is still a folder", env: buckets,
			caps:      []string{"gcs:write->media/acme", "gcs:write->exports"},
			wantScope: "media/acme exports",
			wantRules: []Access{{"media", "acme"}, {"exports", ""}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			getenv := func(k string) string {
				switch k {
				case "POSEIDON_RUN_CREDENTIALS_DIR":
					return t.TempDir()
				case BucketsEnv:
					return tc.env
				}
				return ""
			}
			reg := writerunsapi.NewRegistry(getenv)
			minter := &fakeMinter{}
			if err := reg.Register("gcs", NewWithMinter(getenv, minter)); err != nil {
				t.Fatal(err)
			}
			refs, err := reg.ParseCapabilities(tc.caps)
			if err != nil {
				t.Fatal(err)
			}
			err = reg.ValidateFor(context.Background(), moduleapi.Person{ID: "u-test", Email: "a@example.com"}, refs)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("ValidateFor = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			res, err := reg.Resolve(context.Background(), moduleapi.Person{ID: "a@example.com", Email: "a@example.com"}, refs, nil)
			if err != nil {
				t.Fatal(err)
			}
			if res.Env["GCS_ACCESS_TOKEN"] != "ya29.downscoped" || res.Env["CLOUDSDK_AUTH_ACCESS_TOKEN"] != "ya29.downscoped" || res.Env["POSEIDON_RUN_SCOPE_GCS_WRITE"] != tc.wantScope {
				t.Fatalf("env = %v", res.Env)
			}
			if minter.account != "prod-gsa@p.iam.gserviceaccount.com" || !slices.Equal(minter.access, tc.wantRules) {
				t.Fatalf("minted as %s for %v", minter.account, minter.access)
			}
			rules := Boundary(minter.access)
			if rules[0].Condition == nil || !strings.Contains(rules[0].Condition.Expression, "buckets/media/objects/acme/')") ||
				!strings.Contains(rules[0].Condition.Expression, ".startsWith('acme/')") ||
				rules[1].Condition != nil || rules[1].AvailableResource != "//storage.googleapis.com/projects/_/buckets/exports" {
				t.Fatalf("boundary = %+v", rules)
			}
		})
	}
	t.Run("scope pattern rejects uppercase and quotes", func(t *testing.T) {
		reg := writerunsapi.NewRegistry(func(string) string { return "" })
		if err := reg.Register("gcs", New(func(string) string { return "" })); err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"gcs:write", "gcs:write->Media", "gcs:write->media/it's"} {
			if _, err := reg.ParseCapability(bad); err == nil {
				t.Errorf("ParseCapability(%q) succeeded, want error", bad)
			}
		}
		for _, good := range []string{"gcs:write->prod-media", "gcs:write->prod-media/acme/2026-01/"} {
			if _, err := reg.ParseCapability(good); err != nil {
				t.Errorf("ParseCapability(%q) = %v", good, err)
			}
		}
	})
}
