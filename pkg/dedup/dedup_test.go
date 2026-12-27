package dedup

import (
	"testing"
	"time"
)

func TestSet_Seen(t *testing.T) {
	now := time.Unix(0, 0)
	s := New(time.Minute, 100)
	s.now = func() time.Time { return now }

	if s.Seen("a") {
		t.Fatal("first sighting of a should not be a duplicate")
	}
	if !s.Seen("a") {
		t.Fatal("second sighting of a should be a duplicate")
	}
	if s.Seen("b") {
		t.Fatal("first sighting of b should not be a duplicate")
	}
	now = now.Add(2 * time.Minute) // past the TTL
	if s.Seen("a") {
		t.Fatal("a should have expired and not be a duplicate")
	}
}

func TestSet_CapBackstop(t *testing.T) {
	now := time.Unix(0, 0)
	s := New(time.Hour, 10) // long TTL so nothing expires; only the cap evicts
	s.now = func() time.Time { return now }

	for i := range 50 {
		s.Seen(string(rune('A' + i)))
	}
	if got := s.Len(); got > 10 {
		t.Fatalf("Len = %d, want <= cap 10", got)
	}
}

func TestSet_Has(t *testing.T) {
	now := time.Unix(0, 0)
	s := New(time.Minute, 100)
	s.now = func() time.Time { return now }

	if s.Has("a") {
		t.Fatal("Has should be false before the key is recorded")
	}
	s.Seen("a")
	if !s.Has("a") {
		t.Fatal("Has should be true after Seen")
	}
	if s.Len() != 1 {
		t.Fatalf("Has must not record: Len = %d, want 1", s.Len())
	}
	if s.Has("b") {
		t.Fatal("Has of an unrecorded key should be false and must not record it")
	}
	if s.Len() != 1 {
		t.Fatalf("Has of a missing key must not record: Len = %d, want 1", s.Len())
	}
	now = now.Add(2 * time.Minute) // past the TTL
	if s.Has("a") {
		t.Fatal("Has should be false once the key has expired")
	}
}
