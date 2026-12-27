package auth

import (
	"context"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
)

func TestPostgresSessionsIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	if _, err := database.Pool.Exec(ctx, "DELETE FROM auth_sessions"); err != nil {
		t.Fatal(err)
	}
	store := NewPostgresSessions(database)
	ana := User{Sub: "s1", Email: "ana@example.com", Name: "Ana"}
	if err := database.Pool.QueryRow(ctx, `INSERT INTO users (email, display_name) VALUES ($1, $2)
		ON CONFLICT (email) DO UPDATE SET email = EXCLUDED.email RETURNING id::text`, ana.Email, ana.Name).Scan(&ana.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	get := func(hash string) (Session, bool) {
		t.Helper()
		s, found, err := store.Get(ctx, []byte(hash), time.Now().Add(-rotationGrace))
		if err != nil {
			t.Fatal(err)
		}
		return s, found
	}

	for _, s := range []struct {
		hash, rt string
		expires  time.Time
	}{
		{"live", "sealed-live", now.Add(time.Hour)},
		{"stale", "sealed-stale", now.Add(time.Hour)},
		{"refreshless", "", now.Add(time.Hour)},
		{"idle", "sealed-idle", now.Add(time.Hour)},
		{"expired", "sealed-expired", now.Add(-time.Minute)},
		{"unvalidated", "sealed-unvalidated", now.Add(time.Hour)},
	} {
		if err := store.Create(ctx, []byte(s.hash), ana, s.rt, s.expires); err != nil {
			t.Fatalf("Create %s: %v", s.hash, err)
		}
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE auth_sessions SET validated_at = now() - interval '10 minutes' WHERE token_hash = ANY($1)",
		[][]byte{[]byte("stale"), []byte("refreshless"), []byte("idle"), []byte("expired")})
	exec("UPDATE auth_sessions SET validated_at = now() - interval '2 hours' WHERE token_hash = $1", []byte("unvalidated"))
	exec("UPDATE auth_sessions SET rotated_at = now() - interval '4 days' WHERE token_hash = $1", []byte("idle"))

	live, found := get("live")
	if !found || !live.Current || live.User != ana || !live.ExpiresAt.After(now) {
		t.Fatalf("Get live = %+v, %v", live, found)
	}
	if _, found := get("nope"); found {
		t.Fatal("an unknown token was found")
	}

	due, err := store.ListDue(ctx, time.Now().Add(-5*time.Minute), time.Now().Add(-3*24*time.Hour), nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 2 || due[0].Email != ana.Email {
		t.Fatalf("ListDue = %+v, want unvalidated and stale active sessions", due)
	}
	skipped, err := store.ListDue(ctx, time.Now().Add(-5*time.Minute), time.Now().Add(-3*24*time.Hour), []int64{due[0].ID}, 10)
	if err != nil || len(skipped) != 1 || skipped[0].ID != due[1].ID {
		t.Fatalf("ListDue(skip=%d) = %+v, %v; want only %d", due[0].ID, skipped, err, due[1].ID)
	}
	stale := due[1]
	dueBefore := time.Now().Add(-5 * time.Minute)
	claimed, err := store.Refresh(ctx, stale.ID, dueBefore, func(sealed string) (string, error) {
		if sealed != "sealed-stale" {
			t.Errorf("redeem got %q, want the stored sealed-stale", sealed)
		}
		other, err := store.Refresh(ctx, stale.ID, dueBefore, func(string) (string, error) {
			t.Error("a second replica redeemed a session the first one holds")
			return "", nil
		})
		if err != nil || other {
			t.Errorf("concurrent Refresh = %v, %v; want skipped", other, err)
		}
		return "sealed-next", nil
	})
	if err != nil || !claimed {
		t.Fatalf("Refresh = %v, %v", claimed, err)
	}
	if again, err := store.Refresh(ctx, stale.ID, dueBefore, func(string) (string, error) {
		t.Error("a just-validated session was redeemed again")
		return "", nil
	}); err != nil || again {
		t.Fatalf("Refresh after validation = %v, %v; want skipped", again, err)
	}
	if again, _ := store.ListDue(ctx, time.Now().Add(-5*time.Minute), time.Now().Add(-3*24*time.Hour), []int64{due[0].ID}, 10); len(again) != 0 {
		t.Fatalf("a just-validated session is still due: %+v", again)
	}

	if ok, err := store.Rotate(ctx, live.ID, []byte("live"), []byte("live-2"), time.Now().Add(time.Second)); err != nil || !ok {
		t.Fatalf("Rotate = %v, %v", ok, err)
	}
	if ok, _ := store.Rotate(ctx, live.ID, []byte("live"), []byte("live-3"), time.Now().Add(time.Second)); ok {
		t.Fatal("a second rotation from the old token won")
	}
	if s, found := get("live"); !found || s.Current || s.ID != live.ID {
		t.Fatalf("the previous token within the grace = %+v, %v; want found, not current", s, found)
	}
	if s, found := get("live-2"); !found || !s.Current {
		t.Fatalf("the rotated token = %+v, %v", s, found)
	}
	exec("UPDATE auth_sessions SET rotated_at = now() - interval '2 minutes' WHERE id = $1", live.ID)
	if _, found := get("live"); found {
		t.Fatal("the previous token outlived the grace")
	}

	if n, err := store.DeleteEnded(ctx, time.Now().Add(-3*24*time.Hour), time.Time{}); err != nil || n != 2 {
		t.Fatalf("DeleteEnded(no grace) = %d, %v; want only expired and idle sessions", n, err)
	}
	if n, err := store.DeleteEnded(ctx, time.Now().Add(-3*24*time.Hour), time.Now().Add(-time.Hour)); err != nil || n != 1 {
		t.Fatalf("DeleteEnded(with grace) = %d, %v; want the past-grace session", n, err)
	}
	if s, found, err := store.GetByID(ctx, live.ID); err != nil || !found || s.User != ana {
		t.Fatalf("GetByID = %+v, %v, %v", s, found, err)
	}
	if err := store.Delete(ctx, live.ID); err != nil {
		t.Fatal(err)
	}
	if _, found := get("live-2"); found {
		t.Fatal("Delete left the session behind")
	}
	if _, found, err := store.GetByID(ctx, live.ID); err != nil || found {
		t.Fatalf("GetByID after Delete = %v, %v", found, err)
	}

	exec("DELETE FROM auth_host_tickets")
	for _, tc := range []struct {
		nonce   string
		expires time.Time
		want    bool
	}{
		{"old", now.Add(-time.Second), true},
		{"n1", now.Add(time.Minute), true},
		{"n1", now.Add(time.Minute), false},
	} {
		if got, err := store.SpendTicket(ctx, tc.nonce, tc.expires); err != nil || got != tc.want {
			t.Fatalf("SpendTicket(%s) = %v, %v; want %v", tc.nonce, got, err, tc.want)
		}
	}
	var left int
	if err := database.Pool.QueryRow(ctx, "SELECT count(*) FROM auth_host_tickets WHERE nonce = 'old'").Scan(&left); err != nil || left != 0 {
		t.Fatalf("expired spends left = %d, %v; want swept", left, err)
	}
}
