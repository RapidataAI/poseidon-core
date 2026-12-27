// Package dump is the File dump module: a per-person prefix in a GCS, S3 or local-disk bucket that
// vessels upload to over /agent/dump, served at /dump/ on the gateway and, optionally, on its own host.
package dump

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/blobstore"
	"github.com/RapidataAI/poseidon-core/pkg/dumpapi"
	"github.com/RapidataAI/poseidon-core/pkg/genstore"
	"github.com/RapidataAI/poseidon-core/pkg/hostutil"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// ID names the module's Helm key and dashboard module.
const ID = dumpapi.ModuleID

type module struct {
	open func(ctx context.Context, bucket, prefix string) (Store, error)
	// blob opens an S3 or fs bucket, which genstore keeps generations over.
	blob func(context.Context, blobstore.Config) (blobstore.Store, error)
	// quiet ends a burst of uploads into one note; zero is burstQuiet.
	quiet time.Duration
}

// New returns the File dump module, on the GCS, S3 or local-disk bucket POSEIDON_DUMP_BACKEND
// (else POSEIDON_BLOB_BACKEND) names.
func New() moduleapi.Module { return module{open: openGCS, blob: blobstore.Open} }

// openGCS keeps the client for the gateway's lifetime.
func openGCS(ctx context.Context, bucket, prefix string) (Store, error) {
	store, _, err := NewGCSStore(ctx, bucket, prefix)
	return store, err
}

func (module) Manifest() moduleapi.Manifest {
	return moduleapi.Manifest{
		ID:      ID,
		Title:   "File dump",
		Owners:  []string{"@LucStr"},
		Paths:   moduleapi.Paths{Agent: []string{"/agent/dump"}, Public: []string{"/dump"}},
		HostEnv: []string{"POSEIDON_DUMP_PUBLIC_URL"},
		Settings: []moduleapi.Setting{
			{Env: "POSEIDON_DUMP_BACKEND", Kind: moduleapi.SettingString, Helm: "backend"},
			{Env: "POSEIDON_DUMP_BUCKET", Kind: moduleapi.SettingString, Helm: "bucket"},
			{Env: "POSEIDON_DUMP_PREFIX", Kind: moduleapi.SettingString},
			// Not a url: a bare host works too.
			{Env: "POSEIDON_DUMP_PUBLIC_URL", Kind: moduleapi.SettingString, Helm: "publicURL"},
			{Env: "POSEIDON_DUMP_PUBLIC_LINK_URL", Kind: moduleapi.SettingURL, Helm: "publicLinkURL"},
		},
		Shared: moduleapi.SharedRoutes{
			Capabilities: []moduleapi.SharedCapability{{Name: sharedPublic, Bare: true, Title: "Public dump links",
				Description: "Upload public or staged links to the file dump."}},
			Checked: []string{"/agent/dump"},
		},
	}
}

// store opens the bucket POSEIDON_DUMP_BUCKET (else POSEIDON_BLOB_BUCKET) names; nil without one.
func (m module) store(ctx context.Context, h moduleapi.Host) (Store, string, error) {
	s := h.Settings()
	cfg := blobstore.ConfigFromEnv(h.Getenv, blobstore.StoreOverrides{
		Backend:       s.String("POSEIDON_DUMP_BACKEND"),
		Bucket:        s.String("POSEIDON_DUMP_BUCKET"),
		Prefix:        s.String("POSEIDON_DUMP_PREFIX"),
		DefaultPrefix: ID + "/",
	})
	if cfg.Bucket == "" {
		return nil, "", nil
	}
	where := cfg.Backend + " " + cfg.Bucket
	if cfg.Prefix != "" {
		where += "/" + cfg.Prefix
	}
	if cfg.Backend == blobstore.BackendGCS {
		store, err := m.open(ctx, cfg.Bucket, cfg.Prefix)
		if err != nil {
			return nil, "", fmt.Errorf("file dump: init the GCS client for bucket %s: %w", cfg.Bucket, err)
		}
		return store, where, nil
	}
	b, err := m.blob(ctx, cfg)
	if err != nil {
		return nil, "", fmt.Errorf("file dump: open the %s bucket %s: %w", cfg.Backend, cfg.Bucket, err)
	}
	return NewGenStore(genstore.New(b, "")), where, nil
}

// Provision serves nothing without a bucket. The upload route, the /dump/ path and the dump
// host share one store; a person or a vessel reads, only a vessel writes, into its owner's prefix.
func (m module) Provision(ctx context.Context, h moduleapi.Host) error {
	h.Chats().Kinds(kindPrefix)
	store, where, err := m.store(ctx, h)
	if err != nil || store == nil {
		return err
	}
	publicURL := strings.TrimRight(h.Settings().String("POSEIDON_DUMP_PUBLIC_URL"), "/")
	gatewayURL := strings.TrimRight(h.Settings().String("GATEWAY_PUBLIC_URL"), "/")
	id := h.Identity()
	handle := handles(h.Users())
	pub, err := publisher(h, store, publicURL, gatewayURL, handle)
	if err != nil {
		return fmt.Errorf("file dump: invalid POSEIDON_DUMP_PUBLIC_LINK_URL: %w", err)
	}
	h.Agent().Handle("/agent/dump", &DumpHandler{
		Store:         store,
		PublicBaseURL: publicURL,
		GatewayURL:    gatewayURL,
		Publisher:     pub,
		Notes:         newUploadNotes(h.Agent(), h.Chats(), cmp.Or(m.quiet, burstQuiet)),
		Handle:        handle,
	}, moduleapi.InHandler())
	srv := &Server{Store: store}
	if id.SignInRequired() {
		srv.AuthedHandle = dumpGate(id, handle)
		srv.GrantKey = id.SigningKey("dump read grant")
	}
	h.Public().Handle("/dump/", srv.StripPrefixHandler("/dump/"))
	if host := hostutil.Hostname(publicURL); host != "" {
		h.Hosts().Host(host, srv.HostHandler())
	}
	h.Logger().Info("file dump enabled", "store", where, "publicURL", publicURL, "publicLinks", pub != nil)
	return nil
}

// publisher serves expiring public image links when POSEIDON_DUMP_PUBLIC_LINK_URL names their path
// on the external host. The URL stays out of HostEnv: that would hand the module the whole host.
func publisher(h moduleapi.Host, store Store, publicURL, gatewayURL string, handle HandleFunc) (*Publisher, error) {
	raw := h.Settings().String("POSEIDON_DUMP_PUBLIC_LINK_URL")
	if raw == "" {
		return nil, nil
	}
	link, err := parseLinkURL(raw, gatewayURL)
	if err != nil {
		return nil, err
	}
	base, err := refBase(publicURL, gatewayURL)
	if err != nil {
		return nil, err
	}
	key := h.Identity().SigningKey("dump public link")
	if len(key) == 0 {
		return nil, errors.New("public links need sign-in, which seals them")
	}
	pub, err := NewPublisher(store, base, link, key)
	if err != nil {
		return nil, err
	}
	pub.Handle = handle
	h.Hosts().Path(link.Hostname(), SharePath, pub)
	dumpapi.Offer(h.Services(), pub)
	h.Chats().ImageLinks(pub.ChatLink)
	return pub, nil
}

// sharedPublic is the shared-vessel setting that lets a shared session upload public or staged objects.
const sharedPublic = "dump-public"
