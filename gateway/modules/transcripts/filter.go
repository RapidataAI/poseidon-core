package transcripts

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"crypto/md5" //nolint:gosec // the pane registry's file name, not a security boundary
	"encoding/hex"
	"errors"
	"io"
	"path"
	"slices"
	"strings"
)

const (
	// paneDir is the vessel's pane registry inside a snapshot, which the harness's chat-stream shim writes.
	paneDir = ".poseidon-chat-stream.d/panes/"
	// defaultMaxUncompressedSnapshotBytes caps how many bytes eachEntry decompresses from one archive.
	defaultMaxUncompressedSnapshotBytes int64 = 1 << 30
)

var (
	maxUncompressedSnapshotBytes = defaultMaxUncompressedSnapshotBytes
	errSnapshotTooLarge          = errors.New("transcripts: uncompressed snapshot exceeds size limit")
)

// paneEntry is the registry file naming sessionKey's transcript.
func paneEntry(sessionKey string) string {
	sum := md5.Sum([]byte(sessionKey)) //nolint:gosec // see the import
	return paneDir + hex.EncodeToString(sum[:])
}

// paneTranscript reads the transcript path off a chat's pane entry: "<path>\t<baseline>\t<key>".
func paneTranscript(entry io.Reader) string {
	line, _ := bufio.NewReader(io.LimitReader(entry, 4096)).ReadString('\n')
	p, _, _ := strings.Cut(line, "\t")
	return strings.TrimSpace(p)
}

// filterSnapshot writes to w a tar.gz of only sessionKey's files in the snapshot open reads: its pane
// entry and what chatFiles, its harness's, keeps; so a fork never carries the other chats its vessel hosted.
func filterSnapshot(open func() (io.ReadCloser, error), sessionKey string,
	chatFiles func(sessionKey, transcript string) func(string) bool, w io.Writer,
) error {
	pane, transcript := paneEntry(sessionKey), ""
	if err := eachEntry(open, func(h *tar.Header, r io.Reader) error {
		if strings.TrimPrefix(h.Name, "./") == pane {
			transcript = paneTranscript(r)
		}
		return nil
	}); err != nil {
		return err
	}
	keep := func(string) bool { return false }
	if chatFiles != nil {
		keep = chatFiles(sessionKey, transcript)
	}
	return copyEntries(open, func(h *tar.Header) bool {
		name := strings.TrimPrefix(h.Name, "./")
		return plainEntry(h) && (name == pane || keep(name))
	}, w)
}

// plainEntry is a regular file or directory by a path that cannot leave DATA_DIR: all another vessel's fork unpacks.
func plainEntry(h *tar.Header) bool {
	name := strings.TrimPrefix(h.Name, "./")
	clean := path.Clean(name)
	return (h.Typeflag == tar.TypeReg || h.Typeflag == tar.TypeDir) && !path.IsAbs(name) &&
		clean == strings.TrimSuffix(name, "/") && clean != ".." && !strings.HasPrefix(clean, "../")
}

// filterFork writes to w a tar.gz of the harnesses' conversation stores in the snapshot open reads, for a
// whole fork: never a config, hook or workspace file another person's vessel could have planted.
func filterFork(open func() (io.ReadCloser, error), stores []string, w io.Writer) error {
	return copyEntries(open, func(h *tar.Header) bool {
		name := strings.TrimPrefix(h.Name, "./")
		return plainEntry(h) && slices.ContainsFunc(stores, func(p string) bool { return strings.HasPrefix(name, p) })
	}, w)
}

func copyEntries(open func() (io.ReadCloser, error), keep func(*tar.Header) bool, w io.Writer) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	if err := eachEntry(open, func(h *tar.Header, r io.Reader) error {
		if !keep(h) {
			return nil
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		_, err := io.Copy(tw, r)
		return err
	}); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

type cappedReader struct {
	lr *io.LimitedReader
}

func (c cappedReader) Read(p []byte) (int, error) {
	n, err := c.lr.Read(p)
	if c.lr.N <= 0 {
		return n, errSnapshotTooLarge
	}
	return n, err
}

func eachEntry(open func() (io.ReadCloser, error), fn func(*tar.Header, io.Reader) error) error {
	rc, err := open()
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	gz, err := gzip.NewReader(rc)
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(cappedReader{lr: &io.LimitedReader{R: gz, N: maxUncompressedSnapshotBytes + 1}})
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := fn(h, tr); err != nil {
			return err
		}
	}
}
