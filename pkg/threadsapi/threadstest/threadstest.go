// Package threadstest is an in-memory threadsapi.Store for the tests of modules built on threads:
// moduletest.WithService(threadsapi.ServiceName, threadstest.New()).
package threadstest

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/RapidataAI/poseidon-core/pkg/threadsapi"
)

// Store keeps threads in memory, in the order they were created.
type Store struct {
	mu      sync.Mutex
	threads []threadsapi.Thread
	data    map[string][]byte
	n       int
}

var (
	_ threadsapi.Store    = (*Store)(nil)
	_ threadsapi.Pictures = (*Store)(nil)
)

// New returns an empty Store.
func New() *Store { return &Store{} }

func (s *Store) id() string {
	s.n++
	return "00000000-0000-4000-8000-" + strings.Repeat("0", 12-len(strconv.Itoa(s.n))) + strconv.Itoa(s.n)
}

// Create implements threadsapi.Store.
func (s *Store) Create(_ context.Context, t threadsapi.NewThread) (threadsapi.Thread, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	anchor := t.Anchor
	if len(anchor) == 0 {
		anchor = []byte("{}")
	}
	th := threadsapi.Thread{ID: s.id(), Subject: t.Subject, Anchor: anchor, Quote: t.Quote, Body: t.Body,
		AuthorEmail: strings.ToLower(strings.TrimSpace(t.AuthorEmail)), AuthorName: t.AuthorName,
		VesselName: t.VesselName, CreatedAt: time.Now(), Replies: []threadsapi.Reply{}}
	th.Images = s.keep("", t.Images)
	s.threads = append(s.threads, th)
	return th, nil
}

// List implements threadsapi.Store.
func (s *Store) List(_ context.Context, subject string, resolved bool) ([]threadsapi.Thread, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []threadsapi.Thread{}
	for _, t := range s.threads {
		if t.Subject == subject && (resolved || t.ResolvedAt == nil) {
			out = append(out, clone(t))
		}
	}
	return out, nil
}

// Get implements threadsapi.Store.
func (s *Store) Get(_ context.Context, id string) (threadsapi.Thread, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.find(id); i >= 0 {
		return clone(s.threads[i]), nil
	}
	return threadsapi.Thread{}, threadsapi.ErrNotFound
}

// Reply implements threadsapi.Store.
func (s *Store) Reply(ctx context.Context, id, kind, email, name, body string) (threadsapi.Reply, error) {
	r, _, err := s.ReplyWithImages(ctx, id, kind, email, name, body, nil)
	return r, err
}

// ReplyWithImages implements threadsapi.Pictures.
func (s *Store) ReplyWithImages(_ context.Context, id, kind, email, name, body string,
	images []threadsapi.NewImage,
) (threadsapi.Reply, []threadsapi.Image, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.find(id)
	if i < 0 {
		return threadsapi.Reply{}, nil, threadsapi.ErrNotFound
	}
	r := threadsapi.Reply{ID: s.id(), AuthorKind: kind, AuthorEmail: strings.ToLower(strings.TrimSpace(email)),
		AuthorName: name, Body: body, CreatedAt: time.Now()}
	added := s.keep(r.ID, images)
	s.threads[i].Replies = append(s.threads[i].Replies, r)
	s.threads[i].Images = append(s.threads[i].Images, added...)
	return r, added, nil
}

// Resolve implements threadsapi.Store.
func (s *Store) Resolve(_ context.Context, id, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.find(id)
	if i < 0 || s.threads[i].ResolvedAt != nil {
		return threadsapi.ErrNotFound
	}
	now := time.Now()
	s.threads[i].ResolvedAt, s.threads[i].ResolvedBy = &now, by
	return nil
}

// Image implements threadsapi.Pictures.
func (s *Store) Image(_ context.Context, id, imageID string) (threadsapi.Image, []byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.find(id)
	if i < 0 {
		return threadsapi.Image{}, nil, threadsapi.ErrNotFound
	}
	for _, img := range s.threads[i].Images {
		if img.ID == imageID {
			return img, s.data[imageID], nil
		}
	}
	return threadsapi.Image{}, nil, threadsapi.ErrNotFound
}

func (s *Store) keep(replyID string, images []threadsapi.NewImage) []threadsapi.Image {
	out := make([]threadsapi.Image, 0, len(images))
	for _, img := range images {
		if s.data == nil {
			s.data = map[string][]byte{}
		}
		id := s.id()
		s.data[id] = img.Data
		out = append(out, threadsapi.Image{ID: id, ReplyID: replyID, Filename: img.Filename, Mime: img.Mime})
	}
	return out
}

func (s *Store) find(id string) int {
	for i, t := range s.threads {
		if t.ID == id {
			return i
		}
	}
	return -1
}

func clone(t threadsapi.Thread) threadsapi.Thread {
	t.Replies = append([]threadsapi.Reply{}, t.Replies...)
	t.Images = slices.Clone(t.Images)
	return t
}
