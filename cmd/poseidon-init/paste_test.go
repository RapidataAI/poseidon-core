package main

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/internal/podauth"
	"github.com/RapidataAI/poseidon-core/pkg/accessaudit"
)

var pasteKey = []byte("paste-test-key")

var pngHeader = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00")

func pasteProxy(t *testing.T, pasteDir string) (*httptest.Server, *bool) {
	t.Helper()
	upstreamHit := false
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHit = true
		_, _ = io.WriteString(w, "page")
	}))
	t.Cleanup(backend.Close)
	u, _ := url.Parse(backend.URL)
	p := newAuditProxy(u, accessaudit.ChannelTTYD, "session-abc", pasteKey, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	p.pasteDir = pasteDir
	front := httptest.NewServer(p)
	t.Cleanup(front.Close)
	return front, &upstreamHit
}

func postPaste(t *testing.T, base string, body []byte, header bool) *http.Response {
	t.Helper()
	return postPasteSigned(t, base, body, header, podauth.Sign(pasteKey, "session-abc", "", time.Now().Add(podauth.TTL)))
}

func postPasteSigned(t *testing.T, base string, body []byte, header bool, auth string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, base+pastePath, bytes.NewReader(body))
	if auth != "" {
		req.Header.Set(podauth.Header, auth)
	}
	if header {
		req.Header.Set(pasteHeader, "1")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func TestPasteStoresImageAndReturnsPath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "paste")
	front, upstreamHit := pasteProxy(t, dir)

	resp := postPaste(t, front.URL, pngHeader, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	b, _ := io.ReadAll(resp.Body)
	path := string(b)
	if filepath.Dir(path) != dir || !strings.HasSuffix(path, ".png") {
		t.Fatalf("path = %q", path)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, pngHeader) {
		t.Fatalf("stored bytes differ: %v", err)
	}
	if *upstreamHit {
		t.Fatal("paste was forwarded to ttyd")
	}
}

func TestPasteRejectsWithoutHeaderOrNonImage(t *testing.T) {
	front, _ := pasteProxy(t, t.TempDir())
	if s := postPaste(t, front.URL, pngHeader, false).StatusCode; s != http.StatusForbidden {
		t.Fatalf("no header: status = %d", s)
	}
	if s := postPaste(t, front.URL, []byte("#!/bin/sh\nrm -rf /\n"), true).StatusCode; s != http.StatusUnsupportedMediaType {
		t.Fatalf("non-image: status = %d", s)
	}
}

func TestPasteRequiresPodAuth(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "paste")
	front, _ := pasteProxy(t, dir)
	if s := postPasteSigned(t, front.URL, pngHeader, true, "").StatusCode; s != http.StatusForbidden {
		t.Fatalf("unsigned: status = %d", s)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("an unsigned paste wrote to the pod")
	}
}

func TestPasteRouteOffPassesThrough(t *testing.T) {
	front, upstreamHit := pasteProxy(t, "")
	postPaste(t, front.URL, pngHeader, true)
	if !*upstreamHit {
		t.Fatal("with no paste dir the request should reach the upstream")
	}
}
