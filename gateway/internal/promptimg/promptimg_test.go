package promptimg

import "testing"

func TestExt(t *testing.T) {
	cases := []struct {
		mime, filename, want string
	}{
		{"image/png", "shot.png", "png"},
		{"image/png", "", "png"},
		{"image/jpeg", "", "jpg"},
		{"", "photo.JPEG", "jpeg"}, // filename extension wins, lowercased
		{"image/webp", "", "webp"},
		{"application/octet-stream", "", "bin"},  // unknown → fallback
		{"image/x-icon", "", "x-icon"},           // derive from subtype
		{"application/pdf", "report.pdf", "pdf"}, // non-image filename extension wins
		{"text/csv", "data.csv", "csv"},
		{"application/zip", "archive.tar.gz", "gz"}, // path.Ext takes the last segment
		{"", "bad.a;id", "bin"},
		{"image/png;x=1", "", "bin"},
	}
	for _, c := range cases {
		if got := Ext(c.mime, c.filename); got != c.want {
			t.Errorf("Ext(%q, %q) = %q, want %q", c.mime, c.filename, got, c.want)
		}
	}
}

func TestDelivery(t *testing.T) {
	t.Run("no images returns text unchanged", func(t *testing.T) {
		got, queued := Delivery("hello", nil)
		if got != "hello" || queued != nil {
			t.Fatalf("Delivery(text, nil) = (%q, %v), want (hello, nil)", got, queued)
		}
	})

	t.Run("text plus files appends a read note naming each path", func(t *testing.T) {
		delivered, queued := Delivery("look at these", []Ref{
			{ID: "a", Mime: "image/png"},
			{ID: "b", Filename: "notes.pdf"},
		})
		if len(queued) != 2 {
			t.Fatalf("queued = %d, want 2", len(queued))
		}
		if queued[0].Path != PodPasteDir+"/a.png" || queued[1].Path != PodPasteDir+"/b.pdf" {
			t.Fatalf("paths = %q, %q", queued[0].Path, queued[1].Path)
		}
		for _, want := range []string{"look at these", "2 files", PodPasteDir + "/a.png", PodPasteDir + "/b.pdf"} {
			if !contains(delivered, want) {
				t.Fatalf("delivered %q missing %q", delivered, want)
			}
		}
	})

	t.Run("file-only message still produces a note", func(t *testing.T) {
		delivered, queued := Delivery("   ", []Ref{{ID: "a", Filename: "data.csv"}})
		if len(queued) != 1 {
			t.Fatalf("queued = %d, want 1", len(queued))
		}
		if !contains(delivered, "1 file") || !contains(delivered, PodPasteDir+"/a.csv") {
			t.Fatalf("delivered = %q", delivered)
		}
	})
	t.Run("invalid ids are dropped", func(t *testing.T) {
		got, queued := Delivery("hello", []Ref{{ID: "../etc/passwd"}, {ID: "$(id)"}, {ID: ""}})
		if got != "hello" || queued != nil {
			t.Fatalf("Delivery(invalid) = (%q, %v), want (hello, nil)", got, queued)
		}
		got, queued = Delivery("hi", []Ref{{ID: "../bad"}, {ID: "good-1", Filename: "a.png"}})
		if len(queued) != 1 || queued[0].ID != "good-1" || !contains(got, "1 file") {
			t.Fatalf("Delivery(mixed) = (%q, %v)", got, queued)
		}
	})
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
