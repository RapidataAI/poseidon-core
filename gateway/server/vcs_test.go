package server

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/inbox"
	"github.com/RapidataAI/poseidon-core/gateway/internal/modhost"
	"github.com/RapidataAI/poseidon-core/gateway/internal/prlink"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/gateway/modules/all"
	"github.com/RapidataAI/poseidon-core/gateway/server/servertest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi/moduletest"
	"github.com/RapidataAI/poseidon-core/pkg/vcsbus"
)

// Whatever module adapts a provider, what it publishes on the bus wakes the opening chat, and
// a merge folds the vessel's work-state to done.
func TestProviderEventsWakeTheOwningVesselThroughTheBus(t *testing.T) {
	ctx := context.Background()
	core := servertest.OpenCore(t)
	const id, name, repo = "fake-vcs", "session-vcs-bus", "example-org/vcs-bus"
	bus, wakes := core.TrackVCS(t, id, name, "vcs@example.com", repo, 7, "feat/cap", "chat-7")
	provider := bus.Scope(id, nil)

	for _, tc := range []struct {
		publish func() error
		want    string
	}{
		{func() error {
			return provider.PublishReview(ctx, moduleapi.ReviewEvent{Provider: id, Repo: repo, Number: 7, Branch: "feat/cap",
				State: "changes_requested", Body: "fix the cap", Reviewer: "bob", PRTitle: "Bump cap"})
		}, name + "/chat-7: A new review was just posted on one of your PRs."},
		{func() error {
			return provider.PublishPR(ctx, moduleapi.PREvent{Provider: id, Repo: repo, Number: 7, Action: "closed", Merged: true, Branch: "feat/cap"})
		}, name + "/chat-7: One of your PRs was just merged."},
	} {
		if err := tc.publish(); err != nil {
			t.Fatal(err)
		}
		if got := wakes.Next(t); got != tc.want {
			t.Fatalf("woke %q, want %q", got, tc.want)
		}
	}
	if ws := core.WorkState(t, name); ws != string(moduleapi.WorkDone) {
		t.Fatalf("work-state = %q, want done after the merge", ws)
	}
}

// With no provider module on, a PR a vessel reports still moves its work-state and reaches
// the draft bucket.
func TestCorePRTrackingWithoutAProviderModule(t *testing.T) {
	ctx := context.Background()
	database := &db.DB{Pool: moduletest.Database(t, all.Compiled()...)}
	items := productitems.New(database)
	const owner, repo, name = "vcs-core@example.com", "example-org/vcs-core-it", "session-vcs-off"
	v := &poseidonv1alpha1.Vessel{}
	v.Name, v.Namespace = name, "poseidon"
	ownerID, err := chatstore.New(database).EnsureUser(ctx, owner, owner)
	if err != nil {
		t.Fatal(err)
	}
	v.Spec.OwnerID, v.Spec.OwnerEmail = ownerID, owner
	k8s := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&poseidonv1alpha1.Vessel{}).WithObjects(v).Build()
	router := &vessel.Router{K8s: k8s, Namespace: "poseidon", Items: items}
	bus := vcsbus.New()
	d := vcsDeps{vcs: bus, router: router}
	subscribeCoreVCS(d)
	host, err := modhost.New(modhost.Config{Modules: all.Compiled(), Getenv: servertest.Env(nil, all.Compiled()...),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), DB: database})
	if err != nil {
		t.Fatal(err)
	}
	host.Provision(ctx, modhost.Services{VCS: bus, VCSProvider: vcsProvider{d: d}})

	if err := prlink.LinkVessel(ctx, router, bus, v, prlink.Request{Repo: repo, Number: 1, Draft: true}); err != nil {
		t.Fatalf("link: %v", err)
	}
	if ws, err := items.WorkStateByVessel(ctx, name); err != nil || ws != string(moduleapi.WorkReview) {
		t.Fatalf("work-state %q (%v), want review", ws, err)
	}
	svc := inbox.New(inbox.Config{K8s: k8s, Namespace: "poseidon", Items: items, DraftPRs: host.ResolvePRs})
	if n := len(svc.For(ctx, ownerID, moduleapi.Viewer{}).Buckets.DraftPRs); n != 1 {
		t.Fatalf("%d draft cards, want the linked draft", n)
	}
}

func TestVCSProviderWorkloadSecretsScopedByLabel(t *testing.T) {
	ctx := context.Background()
	unrelated := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "poseidon-org-env", Namespace: "poseidon"},
		Data:       map[string][]byte{"SECRET": []byte("keep")},
	}
	otherManaged := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "user-creds",
			Namespace: "poseidon",
			Labels:    map[string]string{workloadSecretManagedByLabel: "usercreds"},
		},
		Data: map[string][]byte{"TOKEN": []byte("keep")},
	}
	k8s := fake.NewClientBuilder().WithScheme(scheme).WithObjects(unrelated, otherManaged).Build()
	p := vcsProvider{k8s: k8s, namespace: "poseidon"}

	owner := &metav1.OwnerReference{APIVersion: "v1", Kind: "Pod", Name: "ves-1", UID: "uid-1"}
	if err := p.PublishWorkloadSecret(ctx, "ves-1-vcs", owner, map[string][]byte{"TOKEN": []byte("v1")}); err != nil {
		t.Fatalf("create managed secret: %v", err)
	}
	var got corev1.Secret
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "ves-1-vcs"}, &got); err != nil {
		t.Fatalf("get created secret: %v", err)
	}
	if got.Labels[workloadSecretManagedByLabel] != workloadSecretManagedByValue ||
		string(got.Data["TOKEN"]) != "v1" || len(got.OwnerReferences) != 1 || got.OwnerReferences[0].Name != "ves-1" {
		t.Fatalf("created secret = %+v", got)
	}

	if err := p.PublishWorkloadSecret(ctx, "ves-1-vcs", nil, map[string][]byte{"TOKEN": []byte("v2")}); err != nil {
		t.Fatalf("update managed secret: %v", err)
	}
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "ves-1-vcs"}, &got); err != nil || string(got.Data["TOKEN"]) != "v2" {
		t.Fatalf("updated secret = %+v (%v)", got, err)
	}

	for _, name := range []string{"poseidon-org-env", "user-creds"} {
		if err := p.PublishWorkloadSecret(ctx, name, nil, map[string][]byte{"X": []byte("pwn")}); err == nil || !strings.Contains(err.Error(), "unmanaged") {
			t.Fatalf("overwrite %s = %v, want unmanaged refusal", name, err)
		}
		if err := p.DeleteWorkloadSecret(ctx, name); err == nil || !strings.Contains(err.Error(), "unmanaged") {
			t.Fatalf("delete %s = %v, want unmanaged refusal", name, err)
		}
	}

	if err := p.DeleteWorkloadSecret(ctx, "ves-1-vcs"); err != nil {
		t.Fatalf("delete managed secret: %v", err)
	}
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: "poseidon", Name: "ves-1-vcs"}, &got); !kerrors.IsNotFound(err) {
		t.Fatalf("deleted secret still present: %v", err)
	}
	if err := p.DeleteWorkloadSecret(ctx, "ves-1-vcs"); err != nil {
		t.Fatalf("idempotent delete missing secret: %v", err)
	}
}

func TestParseAllowedNamespaces(t *testing.T) {
	cases := []struct {
		name        string
		raw         string
		wantAllowed []string
		wantPrimary string
	}{
		{
			name:        "trims spaces and slashes across multiple namespaces",
			raw:         " /acme/a/ , acme/b , ",
			wantAllowed: []string{"acme/a", "acme/b"},
			wantPrimary: "acme/a",
		},
		{
			name:        "single namespace",
			raw:         "acme/platform",
			wantAllowed: []string{"acme/platform"},
			wantPrimary: "acme/platform",
		},
		{
			name: "unset yields empty",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseAllowedNamespaces(tc.raw)
			p := vcsProvider{allowedNamespaces: got}
			if !slices.Equal(p.AllowedNamespaces(), tc.wantAllowed) {
				t.Fatalf("AllowedNamespaces() = %v, want %v", p.AllowedNamespaces(), tc.wantAllowed)
			}
			if p.PrimaryNamespace() != tc.wantPrimary {
				t.Fatalf("PrimaryNamespace() = %q, want %q", p.PrimaryNamespace(), tc.wantPrimary)
			}
		})
	}
}
