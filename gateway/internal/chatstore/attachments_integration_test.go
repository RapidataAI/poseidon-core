package chatstore

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/gateway/internal/db/dbtest"
	"github.com/RapidataAI/poseidon-core/pkg/blobstore"
)

// Needs POSEIDON_TEST_DATABASE_URL.
func TestAttachmentsIntegration(t *testing.T) {
	ctx := context.Background()
	database := dbtest.OpenDB(t)
	blobs := blobstore.NewMemory()
	s := New(database)
	s.Attachments = blobs
	owner, err := s.EnsureUser(ctx, "sweep-uploads@example.com", "Sweep")
	if err != nil {
		t.Fatal(err)
	}
	chat, err := s.EnsureChatBySourceKey(ctx, owner, SourceDashboard, "chat-sweep-uploads", "")
	if err != nil {
		t.Fatal(err)
	}
	readAll := func(t *testing.T, id string) ([]byte, int64, bool) {
		t.Helper()
		att, ok, err := s.GetAttachment(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			return nil, 0, false
		}
		body, ok, err := s.OpenAttachment(ctx, att)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			return nil, 0, false
		}
		defer body.Close()
		b, err := io.ReadAll(body)
		if err != nil {
			t.Fatal(err)
		}
		return b, att.Size, true
	}

	// The sweep deletes only the uploads that waited past the grace without a message or a chat.
	for name, tc := range map[string]struct {
		age       time.Duration
		bind      bool
		send      bool
		wantSwept bool
	}{
		"unsent past the grace": {age: unsentGrace + time.Hour, wantSwept: true},
		"unsent within it":      {age: unsentGrace - time.Hour},
		"claimed by a chat":     {age: unsentGrace + time.Hour, bind: true},
		"sent":                  {age: unsentGrace + time.Hour, send: true},
	} {
		t.Run("sweep/"+name, func(t *testing.T) {
			att, err := s.SaveAttachment(ctx, owner, "image/png", "image.png", []byte("png"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `UPDATE message_attachments SET created_at = now() - make_interval(secs => $2) WHERE id = $1`,
				att, tc.age.Seconds()); err != nil {
				t.Fatal(err)
			}
			if tc.bind {
				if err := s.BindAttachments(ctx, chat, "", owner, []string{att}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.send {
				img := []MsgImage{{ID: att, Filename: "image.png", Mime: "image/png"}}
				if _, err := s.Append(ctx, chat, AppendInput{Role: RoleUser, AuthorID: owner, Text: "look", Images: img}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.DeleteUnsentAttachments(ctx, time.Now().Add(-unsentGrace)); err != nil {
				t.Fatal(err)
			}
			if _, _, found := readAll(t, att); found == tc.wantSwept {
				t.Fatalf("found = %v, want swept = %v", found, tc.wantSwept)
			}
		})
	}

	// Bytes still in a row are served and moved; bytes in neither place are not found.
	insertBytea := func(t *testing.T, data []byte) string {
		t.Helper()
		var id string
		if err := database.Pool.QueryRow(ctx, `INSERT INTO message_attachments (author_id, mime, data) VALUES ($1, 'image/png', $2) RETURNING id::text`,
			owner, data).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	for name, tc := range map[string]struct {
		prepare   func(t *testing.T) string
		want      string
		wantFound bool
	}{
		"uploaded to the blob store": {prepare: func(t *testing.T) string {
			id, err := s.SaveAttachment(ctx, owner, "image/png", "a.png", []byte("blob"))
			if err != nil {
				t.Fatal(err)
			}
			return id
		}, want: "blob", wantFound: true},
		"still in its row": {prepare: func(t *testing.T) string { return insertBytea(t, []byte("row")) }, want: "row", wantFound: true},
		"moved out of its row": {prepare: func(t *testing.T) string {
			id := insertBytea(t, []byte("moved"))
			if err := s.MoveAttachmentBytes(ctx, slog.Default(), false); err != nil {
				t.Fatal(err)
			}
			var left bool
			if err := database.Pool.QueryRow(ctx, `SELECT data IS NOT NULL FROM message_attachments WHERE id = $1`, id).Scan(&left); err != nil || left {
				t.Fatalf("row still holds bytes = %v (err %v)", left, err)
			}
			return id
		}, want: "moved", wantFound: true},
		"in neither": {prepare: func(t *testing.T) string {
			id, err := s.SaveAttachment(ctx, owner, "image/png", "gone.png", []byte("gone"))
			if err != nil {
				t.Fatal(err)
			}
			if err := blobs.Delete(ctx, id); err != nil {
				t.Fatal(err)
			}
			return id
		}},
	} {
		t.Run("open/"+name, func(t *testing.T) {
			got, size, found := readAll(t, tc.prepare(t))
			if found != tc.wantFound || string(got) != tc.want || (found && size != int64(len(tc.want))) {
				t.Fatalf("got %q size %d found %v, want %q found %v", got, size, found, tc.want, tc.wantFound)
			}
		})
	}

	// The blob sweep drops bytes no row names once they are older than its cutoff, and nothing else.
	kept, err := s.SaveAttachment(ctx, owner, "image/png", "kept.png", []byte("kept"))
	if err != nil {
		t.Fatal(err)
	}
	later, earlier := time.Now().Add(time.Minute), time.Now().Add(-time.Hour)
	for name, tc := range map[string]struct {
		key      string
		put      bool
		before   time.Time
		wantKept bool
	}{
		"a row names it":         {key: kept, before: later, wantKept: true},
		"orphaned before cutoff": {key: "00000000-0000-4000-8000-000000000001", put: true, before: later},
		"orphaned after cutoff":  {key: "00000000-0000-4000-8000-000000000002", put: true, before: earlier, wantKept: true},
		"not an attachment":      {key: "ves-14xqrphcexampl/transcript", put: true, before: later, wantKept: true},
	} {
		t.Run("blob sweep/"+name, func(t *testing.T) {
			if tc.put {
				if _, err := blobs.Put(ctx, tc.key, bytes.NewReader([]byte("x")), blobstore.PutOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.SweepAttachmentBlobs(ctx, tc.before); err != nil {
				t.Fatal(err)
			}
			_, err := blobs.Attrs(ctx, tc.key)
			if kept := err == nil; kept != tc.wantKept {
				t.Fatalf("kept = %v (err %v), want %v", kept, err, tc.wantKept)
			}
		})
	}
}
