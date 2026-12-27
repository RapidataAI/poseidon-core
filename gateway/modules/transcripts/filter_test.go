package transcripts

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"strings"
	"testing"
)

// eachEntry caps uncompressed archive bytes so a gzip bomb cannot exhaust memory or CPU.
func TestEachEntry_UncompressedCap(t *testing.T) {
	orig := maxUncompressedSnapshotBytes
	t.Cleanup(func() { maxUncompressedSnapshotBytes = orig })
	maxUncompressedSnapshotBytes = 4096

	makeArchive := func(name, content string) []byte {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}

	// A 64 KiB run of zeroes compresses to <200 bytes yet exceeds the 1024-byte cap.
	bomb := makeArchive(".claude/projects/bomb.jsonl", strings.Repeat("\x00", 64<<10))
	small := makeArchive(".claude/projects/ok.jsonl", "ok")

	for _, tc := range []struct {
		name    string
		archive []byte
		wantErr error
	}{
		{"small archive passes", small, nil},
		{"gzip bomb rejected", bomb, errSnapshotTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			open := func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(tc.archive)), nil
			}
			var out bytes.Buffer
			err := filterFork(open, []string{".claude/"}, &out)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("filterFork error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}
