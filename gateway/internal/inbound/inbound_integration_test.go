package inbound

import (
	"context"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/pkg/blobstore"
	"github.com/RapidataAI/poseidon-core/pkg/chatsession"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// fakeVessels starts a vessel on its first EnsureForChat and queues every later prompt.
type fakeVessels struct {
	up, gone map[string]bool
	started  map[string]chatsession.Origin
	owners   map[string]string
	queued   []string
}

func (f *fakeVessels) VesselGone(_ context.Context, name string) bool { return f.gone[name] }
func (f *fakeVessels) VesselActive(_ context.Context, name string) bool {
	return f.up[name] && !f.gone[name]
}

func (f *fakeVessels) EnsureForChat(_ context.Context, name string, origin chatsession.Origin, _ string,
	_ []poseidonv1alpha1.QueuedImage, _ poseidonv1alpha1.VesselAgentMode, owner moduleapi.Person,
) (*poseidonv1alpha1.Vessel, bool, error) {
	v := &poseidonv1alpha1.Vessel{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if f.up[name] {
		return v, false, nil
	}
	f.up[name], f.started[name], f.owners[name] = true, origin, owner.ID
	return v, true, nil
}

func (f *fakeVessels) EnqueuePromptWithImages(_ context.Context, name, prompt, _ string, _ []poseidonv1alpha1.QueuedImage) error {
	f.queued = append(f.queued, name+": "+prompt)
	return nil
}

// A channel's turns open one chat, run on one vessel until it is gone, and land in its
// transcript under their author.
func TestSeamIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	store := chatstore.New(database)
	store.Attachments = blobstore.NewMemory()
	vessels := &fakeVessels{up: map[string]bool{}, gone: map[string]bool{}, started: map[string]chatsession.Origin{}, owners: map[string]string{}}
	users := chatstore.Users{Store: store}
	seam := &Seam{Users: users, Chats: store, Vessels: vessels}
	origin := chatsession.Origin{Source: "slack", Key: "C-INBOUND|1700.0001"}
	person := func(email, name string) moduleapi.Person {
		u, err := users.Ensure(ctx, email, name)
		if err != nil {
			t.Fatal(err)
		}
		return moduleapi.Person{ID: u.ID, Email: u.Email, Name: u.Name}
	}
	ada, bo := person("ada@example.com", "Ada"), person("bo@example.com", "Bo")
	if _, err := seam.Open(ctx, origin, moduleapi.Person{Email: ada.Email, Name: ada.Name}); err != ErrNoAuthor {
		t.Fatalf("Open by email alone = %v, want ErrNoAuthor", err)
	}

	var first moduleapi.InboundChat
	for _, tc := range []struct {
		name      string
		author    moduleapi.Person
		before    func()
		wantSame  bool // as the first turn's vessel
		wantLive  bool
		wantStart bool
	}{
		{"first turn claims a vessel and starts it", ada, nil, false, false, true},
		{"a follow-up from someone else queues on that vessel", bo, nil, true, true, false},
		{"a gone vessel hands the chat a fresh one", ada, func() { vessels.gone[first.Vessel] = true }, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.before != nil {
				tc.before()
			}
			chat, err := seam.Host(ctx, origin, tc.author)
			if err != nil || chat.ID == "" || chat.Vessel == "" {
				t.Fatalf("Host = %+v, %v", chat, err)
			}
			if first.ID == "" {
				first = chat
			} else if chat.ID != first.ID || (chat.Vessel == first.Vessel) != tc.wantSame {
				t.Fatalf("Host = %+v, want chat %s, same vessel %v as %s", chat, first.ID, tc.wantSame, first.Vessel)
			}
			if chat.Live != tc.wantLive {
				t.Fatalf("Host = %+v, want live %v", chat, tc.wantLive)
			}
			if err := seam.Record(ctx, chat, "turn from "+tc.author.Name, []moduleapi.PromptFile{}); err != nil {
				t.Fatal(err)
			}
			queued := len(vessels.queued)
			if got, err := seam.Deliver(ctx, chat, "prompt", nil); err != nil || got != chat.Vessel {
				t.Fatalf("Deliver = %q, %v; want vessel %s", got, err, chat.Vessel)
			}
			if started := len(vessels.queued) == queued; started != tc.wantStart {
				t.Fatalf("started = %v, want %v (queued %v)", started, tc.wantStart, vessels.queued)
			}
			if tc.wantStart && (vessels.started[chat.Vessel] != origin || vessels.owners[chat.Vessel] != tc.author.ID) {
				t.Fatalf("started %s for %+v owned by %q", chat.Vessel, vessels.started[chat.Vessel], vessels.owners[chat.Vessel])
			}
			if !tc.wantStart && !slices.Contains(vessels.queued, chat.Vessel+": prompt") {
				t.Fatalf("queued = %v, want the prompt on %s", vessels.queued, chat.Vessel)
			}
			msgs, err := store.Messages(ctx, chat.ID)
			if err != nil || len(msgs) == 0 || msgs[len(msgs)-1].AuthorEmail != tc.author.Email {
				t.Fatalf("last message = %+v (%v), want one by %s", msgs, err, tc.author.Email)
			}
			if running, err := seam.Running(ctx, origin); err != nil || !running {
				t.Fatalf("Running = %v, %v; want true", running, err)
			}
		})
	}
	if running, err := seam.Running(ctx, chatsession.Origin{Source: "slack", Key: "C-INBOUND|never"}); err != nil || running {
		t.Fatalf("Running(unknown) = %v, %v; want false", running, err)
	}

	t.Run("gone vessel between Host and Deliver rebinds and binds attachments", func(t *testing.T) {
		fileOrigin := chatsession.Origin{Source: "slack", Key: "C-INBOUND|files-gone"}
		chatA, err := seam.Host(ctx, fileOrigin, ada)
		if err != nil {
			t.Fatal(err)
		}
		// Start chatA's vessel first so it exists before going gone.
		if _, err := seam.Deliver(ctx, chatA, "init", nil); err != nil {
			t.Fatal(err)
		}
		// Record-before-Deliver and Deliver-before-Record files uploaded by Ada.
		aidRecorded, err := store.SaveAttachment(ctx, chatA.AuthorID, "image/png", "a.png", []byte("png-a"))
		if err != nil {
			t.Fatal(err)
		}
		aidUnbound, err := store.SaveAttachment(ctx, chatA.AuthorID, "image/png", "b.png", []byte("png-b"))
		if err != nil {
			t.Fatal(err)
		}
		fileA := moduleapi.PromptFile{ID: aidRecorded, Filename: "a.png", Mime: "image/png"}
		fileB := moduleapi.PromptFile{ID: aidUnbound, Filename: "b.png", Mime: "image/png"}
		if err := seam.Record(ctx, chatA, "turn with file A", []moduleapi.PromptFile{fileA}); err != nil {
			t.Fatal(err)
		}
		// Vessel goes gone between Host/Record and Deliver.
		vessels.gone[chatA.Vessel] = true
		gotVessel, err := seam.Deliver(ctx, chatA, "deliver both", []moduleapi.PromptFile{fileA, fileB})
		if err != nil || gotVessel == "" || gotVessel == chatA.Vessel {
			t.Fatalf("Deliver = %q, %v; want fresh vessel != %s", gotVessel, err, chatA.Vessel)
		}
		for _, id := range []string{aidRecorded, aidUnbound} {
			att, ok, err := store.GetAttachment(ctx, id)
			if err != nil || !ok || att.Vessel != gotVessel {
				t.Fatalf("attachment %s = %+v (ok=%v err=%v), want vessel %s", id, att, ok, err, gotVessel)
			}
		}
		// A second concurrent turn holding the old vessel handle follows the already-claimed replacement.
		aidConcurrent, err := store.SaveAttachment(ctx, chatA.AuthorID, "image/png", "c.png", []byte("png-c"))
		if err != nil {
			t.Fatal(err)
		}
		fileC := moduleapi.PromptFile{ID: aidConcurrent, Filename: "c.png", Mime: "image/png"}
		got2, err := seam.Deliver(ctx, chatA, "concurrent turn", []moduleapi.PromptFile{fileC})
		if err != nil || got2 != gotVessel {
			t.Fatalf("concurrent Deliver = %q, %v; want %s", got2, err, gotVessel)
		}
		attC, ok, err := store.GetAttachment(ctx, aidConcurrent)
		if err != nil || !ok || attC.Vessel != gotVessel {
			t.Fatalf("concurrent attachment = %+v (ok=%v err=%v), want vessel %s", attC, ok, err, gotVessel)
		}
		// Late Record carrying the stale gone vessel follows the replacement and binds files to it.
		aidLate, err := store.SaveAttachment(ctx, chatA.AuthorID, "image/png", "d.png", []byte("png-d"))
		if err != nil {
			t.Fatal(err)
		}
		fileD := moduleapi.PromptFile{ID: aidLate, Filename: "d.png", Mime: "image/png"}
		if err := seam.Record(ctx, chatA, "late record", []moduleapi.PromptFile{fileD}); err != nil {
			t.Fatalf("late Record with stale gone vessel = %v", err)
		}
		attD, ok, err := store.GetAttachment(ctx, aidLate)
		if err != nil || !ok || attD.Vessel != gotVessel {
			t.Fatalf("late attachment = %+v (ok=%v err=%v), want vessel %s", attD, ok, err, gotVessel)
		}
	})
}
