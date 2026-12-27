// Package gcs provides the optional gcs:write write-run capability, minting per-claim downscoped
// Google Cloud Storage tokens via Workload Identity impersonation and STS Credential Access Boundaries.
package gcs

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2/google/downscope"
	"google.golang.org/api/impersonate"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
	"github.com/RapidataAI/poseidon-core/pkg/writerunsapi"
)

const (
	// CapWrite reaches one approved bucket, optionally under one object prefix ("gcs:write->bucket/prefix/").
	CapWrite = "gcs:write"
	// BucketsEnv maps each grantable bucket to the service account the gateway impersonates
	// ("bucket=gsa@project.iam.gserviceaccount.com,…"). Unset leaves gcs:write unavailable.
	BucketsEnv = "POSEIDON_RUN_GCS_WRITE_BUCKETS"

	gcsTokenEnv    = "GCS_ACCESS_TOKEN"
	gcloudTokenEnv = "CLOUDSDK_AUTH_ACCESS_TOKEN"
)

// gcsScope is a bucket name, then optionally "/" and an object prefix with no quote a CEL string could break on.
var gcsScope = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{1,61}[a-z0-9](/[A-Za-z0-9_.=@+/-]{1,512})?$`)

// Definition describes the gcs:write capability.
var Definition = writerunsapi.Definition{
	Name:    CapWrite,
	Scope:   writerunsapi.ScopeRequired,
	Phase:   1,
	Summary: "list, read, write and delete objects in the named bucket, under the named prefix if one is given",
	NeverDoes: "reach another bucket or prefix, create or delete buckets, " +
		"change IAM, ACLs or lifecycle, or outlive one hour",
	EnvKeys:      []string{gcsTokenEnv, gcloudTokenEnv},
	ScopePattern: gcsScope,
}

// Access is one approved bucket and optional object prefix ("" is the whole bucket).
type Access struct {
	Bucket, Prefix string
}

// Minter mints one downscoped token as account reaching only access.
type Minter interface {
	Mint(ctx context.Context, account string, access []Access) (string, error)
}

// Provider implements writerunsapi.Provider for gcs:write.
type Provider struct {
	writerunsapi.BaseProvider
	buckets map[string]string
	minter  Minter
}

// Settings are what the provider reads, for write-runs' manifest (writeruns.WithProvider).
var Settings = []moduleapi.Setting{{Env: BucketsEnv, Kind: moduleapi.SettingList}}

// New builds the gcs:write provider from BucketsEnv using Workload Identity impersonation.
func New(getenv func(string) string) writerunsapi.Provider {
	return NewWithMinter(getenv, impersonatingMinter{})
}

// NewWithMinter builds the gcs:write provider with a custom Minter (for tests).
func NewWithMinter(getenv func(string) string, minter Minter) *Provider {
	if getenv == nil {
		getenv = os.Getenv
	}
	if minter == nil {
		minter = impersonatingMinter{}
	}
	return &Provider{
		buckets: parseBuckets(getenv(BucketsEnv)),
		minter:  minter,
	}
}

func parseBuckets(raw string) map[string]string {
	out := map[string]string{}
	for pair := range strings.SplitSeq(raw, ",") {
		bucket, account, ok := strings.Cut(strings.TrimSpace(pair), "=")
		bucket, account = strings.TrimSpace(bucket), strings.TrimSpace(account)
		if ok && bucket != "" && strings.Contains(account, "@") {
			out[bucket] = account
		}
	}
	return out
}

func accessOf(scope string) Access {
	bucket, prefix, _ := strings.Cut(scope, "/")
	return Access{Bucket: bucket, Prefix: prefix}
}

func (p *Provider) bucketNames() []string {
	names := make([]string, 0, len(p.buckets))
	for b := range p.buckets {
		names = append(names, b)
	}
	slices.Sort(names)
	return names
}

func (p *Provider) askOf(refs []writerunsapi.Ref) (account string, access []Access, ok bool, err error) {
	for _, ref := range refs {
		if ref.Name != CapWrite {
			continue
		}
		a := accessOf(ref.Scope)
		gsa, listed := p.buckets[a.Bucket]
		if !listed {
			return "", nil, false, fmt.Errorf("capability %q may not name bucket %q; %s allows: %s",
				CapWrite, a.Bucket, BucketsEnv, strings.Join(p.bucketNames(), ", "))
		}
		if account != "" && account != gsa {
			return "", nil, false, fmt.Errorf("buckets %s and %s are reached by different service accounts (%s, %s); "+
				"propose one run per service account", access[0].Bucket, a.Bucket, account, gsa)
		}
		account = gsa
		if !slices.Contains(access, a) {
			access = append(access, a)
		}
	}
	return account, access, account != "", nil
}

// Catalog reports gcs:write availability and configured bucket allowlist.
func (p *Provider) Catalog() []writerunsapi.ProviderCapability {
	c := writerunsapi.ProviderCapability{
		Definition: Definition,
		Scopes:     p.bucketNames(),
	}
	if len(p.buckets) == 0 {
		c.Unavailable = fmt.Sprintf("capability %q cannot be granted in this deployment: no bucket is configured "+
			"(%s, bucket=service-account pairs), so there is no service account to impersonate.",
			CapWrite, BucketsEnv)
	} else {
		c.Available = true
	}
	return []writerunsapi.ProviderCapability{c}
}

// ValidateFor enforces the bucket allowlist and single-service-account-per-run invariant.
func (p *Provider) ValidateFor(_ context.Context, _ moduleapi.Person, refs []writerunsapi.Ref) error {
	_, _, _, err := p.askOf(refs)
	return err
}

// Resolve mints one downscoped token reaching the approved buckets and prefixes.
func (p *Provider) Resolve(ctx context.Context, _ moduleapi.Person, refs []writerunsapi.Ref, _ []runspec.AccessGrant) (writerunsapi.Resolved, error) {
	account, access, ok, err := p.askOf(refs)
	if err != nil || !ok {
		return writerunsapi.Resolved{}, err
	}
	tok, err := p.minter.Mint(ctx, account, access)
	if err != nil {
		return writerunsapi.Resolved{}, fmt.Errorf("capability %q: minting a token as %s failed: %w", CapWrite, account, err)
	}
	scopes := make([]string, 0, len(access))
	for _, a := range access {
		scope := a.Bucket
		if a.Prefix != "" {
			scope += "/" + a.Prefix
		}
		scopes = append(scopes, scope)
	}
	return writerunsapi.Resolved{
		Env: map[string]string{
			gcsTokenEnv:                        tok,
			gcloudTokenEnv:                     tok,
			writerunsapi.ScopeEnvKey(CapWrite): strings.Join(scopes, " "),
		},
	}, nil
}

type impersonatingMinter struct{}

func (impersonatingMinter) Mint(ctx context.Context, account string, access []Access) (string, error) {
	root, err := impersonate.CredentialsTokenSource(ctx, impersonate.CredentialsConfig{
		TargetPrincipal: account,
		Scopes:          []string{"https://www.googleapis.com/auth/cloud-platform"},
		Lifetime:        time.Hour,
	})
	if err != nil {
		return "", fmt.Errorf("impersonating %s: %w", account, err)
	}
	ts, err := downscope.NewTokenSource(ctx, downscope.DownscopingConfig{RootSource: root, Rules: Boundary(access)})
	if err != nil {
		return "", err
	}
	tok, err := ts.Token()
	if err != nil {
		return "", fmt.Errorf("downscoping %s's token: %w", account, err)
	}
	return tok.AccessToken, nil
}

// Boundary renders one Credential Access Boundary rule per approved bucket/prefix.
func Boundary(access []Access) []downscope.AccessBoundaryRule {
	rules := make([]downscope.AccessBoundaryRule, 0, len(access))
	for _, a := range access {
		rule := downscope.AccessBoundaryRule{
			AvailableResource:    "//storage.googleapis.com/projects/_/buckets/" + a.Bucket,
			AvailablePermissions: []string{"inRole:roles/storage.objectUser"},
		}
		if a.Prefix != "" {
			// A prefix is a folder: without the slash, data would also cover data-private/.
			prefix := strings.TrimSuffix(a.Prefix, "/") + "/"
			rule.Condition = &downscope.AvailabilityCondition{Expression: fmt.Sprintf(
				"resource.name.startsWith('projects/_/buckets/%s/objects/%s') || "+
					"api.getAttribute('storage.googleapis.com/objectListPrefix', '').startsWith('%s')",
				a.Bucket, prefix, prefix)}
		}
		rules = append(rules, rule)
	}
	return rules
}
