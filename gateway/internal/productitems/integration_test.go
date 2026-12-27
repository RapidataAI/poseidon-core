package productitems

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// A root and its child are tracked, then moved through work-state and reassignment.
func TestTrackRoundTripIntegration(t *testing.T) {
	database := openHooksDB(t)
	ctx := context.Background()
	s := New(database)
	run := uuid.NewString()[:8]
	rootVessel, childVessel := "session-track-root-"+run, "node-track-child-"+run
	const author, newOwner = "track-alice@example.com", "track-bob@example.com"

	var events []moduleapi.WorkEvent
	s.WorkHooks().Add("board", func(_ context.Context, _ pgx.Tx, ev moduleapi.WorkEvent) error {
		events = append(events, ev)
		return nil
	})
	root, err := s.Track(ctx, TrackInput{VesselName: rootVessel, Owner: person(t, s, author, "Alice"),
		Title: "Build the thing", Brief: "the brief", WorkState: "building"})
	if err != nil || root == "" {
		t.Fatalf("Track root: card=%q err=%v", root, err)
	}
	if again, err := s.Track(ctx, TrackInput{VesselName: rootVessel, Owner: person(t, s, author, "")}); err != nil || again != root {
		t.Fatalf("Track idempotency: again=%q want=%q err=%v", again, root, err)
	}
	if len(events) != 1 || events[0].CardID != root || events[0].Origin != moduleapi.OriginMirror ||
		events[0].Title != "Build the thing" || events[0].Owner.Email != author {
		t.Fatalf("work events = %+v, want one mirror of the root", events)
	}
	if id, err := s.Track(ctx, TrackInput{VesselName: "session-track-noowner-" + run}); err != nil || id != "" {
		t.Fatalf("Track authorless: card=%q err=%v", id, err)
	}
	if _, err := s.Track(ctx, TrackInput{VesselName: childVessel, Owner: person(t, s, author, ""), Title: "subtask"}); err != nil {
		t.Fatalf("Track child: %v", err)
	}

	if err := s.SetWorkState(ctx, rootVessel, "review"); err != nil {
		t.Fatalf("SetWorkState: %v", err)
	}
	if ws, err := s.WorkStateByVessel(ctx, rootVessel); err != nil || ws != "review" {
		t.Fatalf("WorkStateByVessel(root) = %q, %v", ws, err)
	}

	// Seed a vessel override; same-owner Reassign keeps it, cross-owner clears it and marks shared_ever.
	if _, err := database.Pool.Exec(ctx, `UPDATE vessels SET shared_policy = '{"message":true}' WHERE name = $1`, rootVessel); err != nil {
		t.Fatal(err)
	}
	if err := s.Reassign(ctx, rootVessel, person(t, s, author, "Alice").ID); err != nil {
		t.Fatalf("same-owner Reassign: %v", err)
	}
	var sharedEver bool
	var pol []byte
	if err := database.Pool.QueryRow(ctx, `SELECT shared_ever, shared_policy FROM vessels WHERE name = $1`, rootVessel).
		Scan(&sharedEver, &pol); err != nil || sharedEver || len(pol) == 0 {
		t.Fatalf("same-owner Reassign altered policy: sharedEver=%v pol=%q err=%v", sharedEver, pol, err)
	}
	if err := s.Reassign(ctx, rootVessel, person(t, s, newOwner, "Bob").ID); err != nil {
		t.Fatalf("Reassign: %v", err)
	}
	var owner string
	if err := database.Pool.QueryRow(ctx, `SELECT u.email, v.shared_ever, v.shared_policy FROM vessels v JOIN users u ON u.id = v.owner_id
		WHERE v.name = $1`, rootVessel).Scan(&owner, &sharedEver, &pol); err != nil || owner != newOwner || !sharedEver || len(pol) != 0 {
		t.Fatalf("post-reassign = (%q, shared=%v, pol=%q, %v), want (%s, true, empty)", owner, sharedEver, pol, err, newOwner)
	}
}

// StartCard tracks a module card's vessel under the card's id, showing the card's text, and
// fires the start hook with it.
func TestStartCardIntegration(t *testing.T) {
	ctx := context.Background()
	s := New(openHooksDB(t))
	card, vessel := uuid.NewString(), "session-start-"+uuid.NewString()[:8]
	var got moduleapi.WorkEvent
	s.WorkHooks().Add("board", func(_ context.Context, _ pgx.Tx, ev moduleapi.WorkEvent) error {
		got = ev
		return nil
	})
	if err := s.StartCard(ctx, StartInput{CardID: card, Title: "first line", Brief: "first line\nsecond line",
		VesselName: vessel, Owner: person(t, s, "start-carol@example.com", "Carol")}); err != nil {
		t.Fatalf("StartCard: %v", err)
	}
	if got.CardID != card || got.Vessel != vessel || got.Origin != moduleapi.OriginStart || got.Owner.Name != "Carol" {
		t.Fatalf("start event = %+v", got)
	}
	work, err := s.WorkRecordByVessel(ctx, vessel)
	if err != nil || work.CardID != card || work.WorkState != "building" {
		t.Fatalf("started card's work record = %+v, %v", work, err)
	}
}

// A chat's durable work record (work-state and PRs) resolves by its dedicated vessel's
// name, so the chat keeps that data after the pod is gone.
func TestChatWorkByVesselsIntegration(t *testing.T) {
	database := openHooksDB(t)
	ctx := context.Background()
	s := New(database)
	vessel := "session-chatwork-" + uuid.NewString()[:8]
	if _, err := s.Track(ctx, TrackInput{VesselName: vessel, Owner: person(t, s, "chatwork-alice@example.com", ""), Title: "work"}); err != nil {
		t.Fatalf("Track: %v", err)
	}
	if err := s.SetWorkState(ctx, vessel, "review"); err != nil {
		t.Fatalf("SetWorkState: %v", err)
	}
	if err := s.SetPRsByVessel(ctx, vessel, []PR{{Repo: "example-org/poseidon", Number: 7, State: "open"}}); err != nil {
		t.Fatalf("seed prs: %v", err)
	}
	work, err := s.ChatWorkByVessels(ctx, []string{vessel, "session-never-tracked"})
	if err != nil {
		t.Fatalf("ChatWorkByVessels: %v", err)
	}
	if got := work[vessel]; got.Status != "review" || len(got.PRs) != 1 || got.PRs[0].Number != 7 {
		t.Fatalf("work record = %+v, want review with PR #7", got)
	}
	if _, ok := work["session-never-tracked"]; ok {
		t.Fatal("a vessel with no row should be absent from the result map")
	}
}

// DeleteWork untracks a vessel and archives the dashboard chats it hosts, tracked or not; UntrackVessels
// and Untrack stop tracking without touching chats, and a work-state write never re-tracks a vessel.
func TestUntrackIntegration(t *testing.T) {
	database := openHooksDB(t)
	ctx := context.Background()
	s := New(database)
	run := uuid.NewString()[:8]
	deleted, swept, detached, plain := "session-del-"+run, "session-sweep-"+run, "session-detach-"+run, "session-plain-"+run
	const owner = "untrack-dan@example.com"
	for _, v := range []string{deleted, swept, detached} {
		if _, err := s.Track(ctx, TrackInput{VesselName: v, Owner: person(t, s, owner, ""), Title: v}); err != nil {
			t.Fatalf("Track %s: %v", v, err)
		}
	}
	ownerID, err := s.ensureUser(ctx, owner, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]string{{deleted, ""}, {plain, ""}, {"cht_sibling" + run, plain}} {
		if _, err := database.Pool.Exec(ctx, `INSERT INTO chats (author_id, source, external_key, vessel, status)
			VALUES ($1, 'dashboard', $2, NULLIF($3, ''), 'active')`, ownerID, c[0], c[1]); err != nil {
			t.Fatalf("insert chat %s: %v", c[0], err)
		}
	}

	gone, err := s.DeleteWork(ctx, deleted)
	if err != nil || !gone.Tracked || gone.CardID == "" || gone.ArchivedChats != 1 {
		t.Fatalf("DeleteWork = %+v, %v", gone, err)
	}
	if talk, err := s.DeleteWork(ctx, plain); err != nil || talk.Tracked || talk.ArchivedChats != 2 {
		t.Fatalf("DeleteWork(untracked) = %+v, %v; want both chats it hosts archived", talk, err)
	}
	if again, err := s.DeleteWork(ctx, deleted); err != nil || again.Tracked {
		t.Fatalf("a second DeleteWork = %+v, %v", again, err)
	}
	if cards, err := s.UntrackVessels(ctx, []string{swept, deleted, "session-never-tracked"}); err != nil || len(cards) != 1 {
		t.Fatalf("UntrackVessels = %v, %v; want only the swept vessel's card", cards, err)
	}
	if dropped, err := s.Untrack(ctx, detached); err != nil || !dropped {
		t.Fatalf("Untrack = %v, %v", dropped, err)
	}
	if err := s.SetWorkState(ctx, detached, "done"); err != nil {
		t.Fatalf("SetWorkState after untrack: %v", err)
	}
	if work, err := s.ChatWorkByVessels(ctx, []string{deleted, swept, detached}); err != nil {
		t.Fatalf("ChatWorkByVessels: %v", err)
	} else {
		for _, v := range []string{deleted, swept, detached} {
			if work[v].Status != "" {
				t.Fatalf("ChatWorkByVessels(%s).Status = %q, want empty", v, work[v].Status)
			}
		}
	}
	if again, err := s.Untrack(ctx, detached); err != nil || again {
		t.Fatalf("a second Untrack = %v, %v", again, err)
	}
}

// conversations is a module's conversation check over fixed vessels: vessel → its chat
// ("" for none).
type conversations map[string]string

func (c conversations) check(_ context.Context, vessel string) (string, bool, error) {
	chat, ok := c[vessel]
	return chat, ok, nil
}

// A conversation is never tracked, chat or not: it gets an untracked row whose PRs land, and
// once the module stops marking it, the next board work tracks it with its PRs kept.
func TestTrackSkipsAConversationIntegration(t *testing.T) {
	database := openHooksDB(t)
	ctx := context.Background()
	s := New(database)
	run := uuid.NewString()[:8]
	bare, withChat := "session-conv-bare-"+run, "session-conv-chat-"+run
	const author, repo = "conv-author@example.com", "example-org/example-api"
	authorID, err := s.ensureUser(ctx, author, "Conversation Author")
	if err != nil {
		t.Fatal(err)
	}
	var chatID string
	if err := database.Pool.QueryRow(ctx, `INSERT INTO chats (author_id, source, external_key, status)
		VALUES ($1, 'dashboard', $2, 'active') RETURNING id`, authorID, withChat).Scan(&chatID); err != nil {
		t.Fatalf("insert chat: %v", err)
	}
	convs := conversations{bare: "", withChat: chatID}
	s.WorkHooks().AddConversationCheck("talk", convs.check)

	for _, v := range []string{bare, withChat} {
		if card, err := s.Track(ctx, TrackInput{VesselName: v, Owner: person(t, s, author, ""), Title: "Design doc"}); err != nil || card != "" {
			t.Fatalf("Track(%s) = %q, %v; want no card", v, card, err)
		}
	}
	prs := []PR{{Repo: repo, Number: 5330, State: "open"}}
	for _, v := range []string{bare, withChat} {
		if link, err := s.q.GetVesselLink(ctx, v); err != nil || link.WorkState != nil {
			t.Fatalf("conversation row of %s = %+v, %v; want untracked", v, link, err)
		}
		if err := s.SetPRsByVessel(ctx, v, prs); err != nil {
			t.Fatalf("SetPRsByVessel(%s): %v", v, err)
		}
		if work, err := s.ChatWorkByVessels(ctx, []string{v}); err != nil || len(work[v].PRs) != 1 {
			t.Fatalf("ChatWorkByVessels(%s) = %+v, %v; want PR 5330", v, work, err)
		}
	}

	delete(convs, withChat)
	if card, err := s.Track(ctx, TrackInput{VesselName: withChat, Owner: person(t, s, author, ""), WorkState: "review"}); err != nil || card == "" {
		t.Fatalf("Track once no conversation = %q, %v; want a card", card, err)
	}
	if got, err := s.PRsByVessel(ctx, withChat); err != nil || len(got) != 1 {
		t.Fatalf("PRsByVessel after tracking = %+v (err=%v), want the PR kept", got, err)
	}
}

// SetPRsByVessel on a vessel with no row is an error, never a silent no-op.
func TestSetPRsByVesselUntrackedIntegration(t *testing.T) {
	ctx := context.Background()
	s := New(openHooksDB(t))
	err := s.SetPRsByVessel(ctx, "session-never-tracked", []PR{
		{Repo: "example-org/example-api", Number: 1, State: "open"},
	})
	if !errors.Is(err, ErrVesselNotMirrored) {
		t.Fatalf("SetPRsByVessel on a vessel with no row = %v, want ErrVesselNotMirrored", err)
	}
}
