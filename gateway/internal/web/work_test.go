package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz/authztest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

func TestWorkTrackUnknownVessel(t *testing.T) {
	h := newTestHandler(t)
	if _, err := h.Work().Track(context.Background(), "session-nope"); !errors.Is(err, moduleapi.ErrVesselNotFound) {
		t.Fatalf("Track = %v, want ErrVesselNotFound", err)
	}
}

func refusal(t *testing.T, err error) *moduleapi.HTTPError {
	t.Helper()
	var he *moduleapi.HTTPError
	if !errors.As(err, &he) {
		t.Fatalf("err = %v, want an *HTTPError", err)
	}
	return he
}

// Start checks RBAC and the credential gate, each refusal carrying core's exact answer, and
// a started card answers as core does and tracks its vessel as that card's work.
func TestWorkStartRefusalsIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	h := newTestHandler(t)
	items := productitems.New(database)
	h.items = items
	chats := chatstore.New(database)
	withChatStore(h, chats)
	if _, err := chats.EnsureUser(ctx, "restricted@example.com", "R"); err != nil {
		t.Fatal(err)
	}
	people := authztest.New(chats)
	people.SetRoles("restricted@example.com", authz.RoleViewer)
	policy := people.Service()
	h.authzPolicy = &policy
	svc := h.Work()
	card := moduleapi.StartInput{ID: uuid.NewString(), Title: "Card title", Brief: "card brief", Prompt: "go"}
	restricted := moduleapi.Viewer{UserID: testUserID("restricted@example.com"), Email: "restricted@example.com"}
	if he := refusal(t, func() error { _, err := svc.Start(ctx, restricted, card); return err }()); he.Status != http.StatusForbidden || he.Code != "forbidden" {
		t.Fatalf("a viewer: %+v", he)
	}
	noCreds := moduleapi.Viewer{UserID: testUserID("nocreds@example.com"), Email: "nocreds@example.com"}
	if he := refusal(t, func() error { _, err := svc.Start(ctx, noCreds, card); return err }()); he.Status != http.StatusPreconditionRequired || he.Code != "missing_credentials" {
		t.Fatalf("no credential: %+v", he)
	}
	bob := moduleapi.Viewer{UserID: testUserID("bob@example.com"), Email: "bob@example.com", Name: "Bob"}
	raw, err := svc.Start(ctx, bob, card)
	if err != nil {
		t.Fatal(err)
	}
	var started map[string]any
	if err := json.Unmarshal(raw, &started); err != nil || started["phase"] != "Running" || started["mode"] != "cli" || started["agentMode"] != "build" {
		t.Fatalf("started = %s (%v)", raw, err)
	}
	vessel, _ := started["name"].(string)
	rec, err := items.WorkRecordByVessel(ctx, vessel)
	if err != nil || rec.CardID != card.ID || rec.WorkState != "building" {
		t.Fatalf("started card's work = %+v, %v", rec, err)
	}
}
