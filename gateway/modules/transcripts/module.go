// Package transcripts archives each vessel's agent transcripts to a GCS, S3 or local-disk bucket at every
// turn end (PUT /agent/transcripts), so a chat whose vessel retention deleted can be restored into a new one.
package transcripts

import (
	"context"
	"fmt"
	"net/http"

	"github.com/RapidataAI/poseidon-core/pkg/blobstore"
	"github.com/RapidataAI/poseidon-core/pkg/genstore"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// ID names the module's Helm key and dashboard module.
const ID = "transcripts"

// Persisted in chat history: renaming one orphans every note already posted.
const (
	kindPrefix     = "transcripts"
	actionRestored = kindPrefix + ".restored"
)

type module struct {
	open func(ctx context.Context, bucket, prefix string) (Store, error)
	// blob opens an S3 or fs bucket, which genstore keeps generations over.
	blob func(context.Context, blobstore.Config) (blobstore.Store, error)
}

// New returns the transcripts module, backed by GCS or, with POSEIDON_TRANSCRIPTS_BACKEND or POSEIDON_BLOB_BACKEND,
// an S3 bucket or a local directory.
func New() moduleapi.Module { return module{open: openGCS, blob: blobstore.Open} }

func (module) Manifest() moduleapi.Manifest {
	return moduleapi.Manifest{
		ID:     ID,
		Title:  "Transcripts",
		Owners: []string{"@LucStr"},
		Paths:  moduleapi.Paths{Dashboard: []string{"/api/transcripts"}, Agent: []string{"/agent/transcripts"}},
		Settings: []moduleapi.Setting{
			{Env: "POSEIDON_TRANSCRIPTS_BACKEND", Kind: moduleapi.SettingString, Helm: "backend"},
			{Env: "POSEIDON_TRANSCRIPTS_BUCKET", Kind: moduleapi.SettingString, Helm: "bucket"},
			{Env: "POSEIDON_TRANSCRIPTS_PREFIX", Kind: moduleapi.SettingString},
		},
		Shared: moduleapi.SharedRoutes{Allowed: []string{"PUT /agent/transcripts", "GET /agent/transcripts/restore"}},
	}
}

// store opens the bucket POSEIDON_TRANSCRIPTS_BUCKET (else POSEIDON_BLOB_BUCKET) names; nil without one.
func (m module) store(ctx context.Context, h moduleapi.Host) (Store, string, error) {
	s := h.Settings()
	cfg := blobstore.ConfigFromEnv(h.Getenv, blobstore.StoreOverrides{
		Backend:       s.String("POSEIDON_TRANSCRIPTS_BACKEND"),
		Bucket:        s.String("POSEIDON_TRANSCRIPTS_BUCKET"),
		Prefix:        s.String("POSEIDON_TRANSCRIPTS_PREFIX"),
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
			return nil, "", fmt.Errorf("transcripts: init the GCS client for bucket %s: %w", cfg.Bucket, err)
		}
		return store, where, nil
	}
	b, err := m.blob(ctx, cfg)
	if err != nil {
		return nil, "", fmt.Errorf("transcripts: open the %s bucket %s: %w", cfg.Backend, cfg.Bucket, err)
	}
	return genStore{s: genstore.New(b, "")}, where, nil
}

// Provision serves nothing without a bucket. Only the gateway reaches the bucket: a snapshot
// holds whatever secrets the agent's tools printed.
func (m module) Provision(ctx context.Context, h moduleapi.Host) error {
	h.Chats().Kinds(kindPrefix)
	h.Chats().Relay(salvageRelay, isSalvageEcho)
	store, where, err := m.store(ctx, h)
	if err != nil || store == nil {
		return err
	}
	agent := &agentAPI{store: store, cluster: h.Cluster(), chats: h.ChatAuthors(), agents: h.Agents(), notes: h.Chats()}
	h.Agent().Handle("PUT /agent/transcripts", http.HandlerFunc(agent.put),
		moduleapi.Quiet("a turn-end snapshot is housekeeping, not something the person did"))
	h.Agent().Handle("GET /agent/transcripts/restore", http.HandlerFunc(agent.restore), moduleapi.Quiet("read"))
	dash := &dashboardAPI{store: store, chats: h.ChatAuthors(), cluster: h.Cluster(), spawner: h.Spawner(),
		agents: h.Agents(), authz: h.Authz()}
	h.Dashboard().HandleFunc("GET /api/transcripts/chats/{chat}", dash.status)
	h.Dashboard().HandleFunc("POST /api/transcripts/chats/{chat}/restore", dash.restore)
	h.Logger().Info("transcripts archive enabled", "store", where)
	return nil
}
