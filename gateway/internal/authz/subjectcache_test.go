package authz

import (
	"context"
	"errors"
	"testing"
	"time"
)

type countingSubjects struct {
	err    error
	reads  int
	during func()
}

func (s *countingSubjects) SubjectByID(context.Context, string) (Subject, error) {
	s.reads++
	if s.during != nil {
		s.during()
	}
	return Subject{Email: "a@example.com"}, s.err
}

// The cache serves a person's Subject for its TTL and never keeps a failure, so a lookup error
// still refuses on the next request rather than being answered from memory.
func TestSubjectCache(t *testing.T) {
	for _, tc := range []struct {
		name  string
		run   func(t *testing.T, c *SubjectCache, src *countingSubjects, advance func(time.Duration))
		reads int
	}{
		{name: "a read within the TTL is served from memory", reads: 1,
			run: func(t *testing.T, c *SubjectCache, _ *countingSubjects, _ func(time.Duration)) {
				read(t, c, nil)
				read(t, c, nil)
			}},
		{name: "a read past the TTL goes to the source", reads: 2,
			run: func(t *testing.T, c *SubjectCache, _ *countingSubjects, advance func(time.Duration)) {
				read(t, c, nil)
				advance(subjectCacheTTL)
				read(t, c, nil)
			}},
		{name: "a failed read is not kept", reads: 2,
			run: func(t *testing.T, c *SubjectCache, src *countingSubjects, _ func(time.Duration)) {
				src.err = errors.New("down")
				read(t, c, src.err)
				src.err = nil
				read(t, c, nil)
			}},
		{name: "Forget drops what was kept", reads: 2,
			run: func(t *testing.T, c *SubjectCache, _ *countingSubjects, _ func(time.Duration)) {
				read(t, c, nil)
				c.Forget()
				read(t, c, nil)
			}},
		{name: "a read overlapping Forget is not kept", reads: 2,
			run: func(t *testing.T, c *SubjectCache, src *countingSubjects, _ func(time.Duration)) {
				src.during = c.Forget
				read(t, c, nil)
				src.during = nil
				read(t, c, nil)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := &countingSubjects{}
			c := NewSubjectCache(src)
			now := time.Unix(1_700_000_000, 0)
			c.now = func() time.Time { return now }
			tc.run(t, c, src, func(d time.Duration) { now = now.Add(d) })
			if src.reads != tc.reads {
				t.Errorf("source read %d times, want %d", src.reads, tc.reads)
			}
		})
	}
}

func read(t *testing.T, c *SubjectCache, wantErr error) {
	t.Helper()
	sub, err := c.SubjectByID(context.Background(), "u-1")
	if !errors.Is(err, wantErr) {
		t.Fatalf("SubjectByID error = %v, want %v", err, wantErr)
	}
	if wantErr == nil && sub.Email != "a@example.com" {
		t.Fatalf("SubjectByID = %+v, want a@example.com", sub)
	}
}
