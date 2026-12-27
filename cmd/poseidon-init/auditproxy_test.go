package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RapidataAI/poseidon-core/internal/podauth"
	"github.com/RapidataAI/poseidon-core/pkg/accessaudit"
)

// lockedBuf is a log sink safe to read while a hijacked handler, which the test server's Close
// doesn't wait for, may still be writing to it.
type lockedBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *lockedBuf) waitLine() string {
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if s := b.String(); strings.HasSuffix(s, "\n") {
			return s
		}
	}
	return b.String()
}

// echoUpgrade answers a websocket upgrade with 101 and then echoes raw bytes.
func echoUpgrade(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") == "" {
			_, _ = io.WriteString(w, "page")
			return
		}
		c, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		_, _ = io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		_, _ = io.Copy(c, buf)
	}))
}

func TestAuditProxyLogsEndOnWebsocketClose(t *testing.T) {
	backend := echoUpgrade(t)
	defer backend.Close()
	u, _ := url.Parse(backend.URL)
	var logs lockedBuf
	key := []byte("vessel-token")
	front := httptest.NewServer(newAuditProxy(u, accessaudit.ChannelTTYD, "session-abc", key,
		slog.New(slog.NewJSONHandler(&logs, nil))))
	defer front.Close()

	soon := time.Now().Add(podauth.TTL)
	req, _ := http.NewRequest(http.MethodGet, front.URL+"/", nil)
	req.Header.Set(podauth.Header, podauth.Sign(key, "session-abc", "", soon))
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("signed page load: %v %v", resp, err)
	}
	_ = resp.Body.Close()

	conn, err := net.Dial("tcp", front.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(conn, "GET /ws HTTP/1.1\r\nHost: x\r\nOrigin: https://x\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"X-Poseidon-Access-Id: 0b6e3c4a-6f1d-4d6b-9a57-2a3e8f1c9d10\r\nX-Auth-User-Email: Riley@example.com\r\n"+
		"X-Forwarded-For: 203.0.113.66, 198.51.100.4\r\n"+
		podauth.Header+": "+podauth.Sign(key, "session-abc", "0b6e3c4a-6f1d-4d6b-9a57-2a3e8f1c9d10", soon)+"\r\n\r\n")
	br := bufio.NewReader(conn)
	resp, err = http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %v %v", resp, err)
	}
	_, _ = io.WriteString(conn, "hello")
	got := make([]byte, 5)
	if _, err := io.ReadFull(br, got); err != nil || string(got) != "hello" {
		t.Fatalf("echo = %q, %v", got, err)
	}
	_ = conn.(*net.TCPConn).CloseWrite()
	_, _ = io.ReadAll(br)
	_ = conn.Close()

	front.Close()
	logged := logs.waitLine()
	var line map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(logged)), &line); err != nil {
		t.Fatalf("want exactly one audit line, got %q: %v", logged, err)
	}
	for k, v := range map[string]any{
		"logger": accessaudit.LoggerName, "event": accessaudit.EventEnd, "user": "riley@example.com",
		"access_id": "0b6e3c4a-6f1d-4d6b-9a57-2a3e8f1c9d10", "vessel": "session-abc",
		"src_ip": "198.51.100.4", "channel": "ttyd", "bytes_in": float64(5),
	} {
		if line[k] != v {
			t.Errorf("%s = %v, want %v", k, line[k], v)
		}
	}
	if out, _ := line["bytes_out"].(float64); out < 5 {
		t.Errorf("bytes_out = %v, want >= 5", line["bytes_out"])
	}
}

func TestAuditProxySkipsUnauditedWebsocket(t *testing.T) {
	backend := echoUpgrade(t)
	defer backend.Close()
	u, _ := url.Parse(backend.URL)
	var logs lockedBuf
	p := newAuditProxy(u, accessaudit.ChannelVSCode, "v", nil, slog.New(slog.NewJSONHandler(&logs, nil)))
	p.open = true
	front := httptest.NewServer(p)
	conn, err := net.Dial("tcp", front.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(conn, "GET /?reconnectionToken=t&reconnection=true HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade without access id must still pass through: %v %v", resp, err)
	}
	_ = conn.Close()
	front.Close()
	if logs.String() != "" {
		t.Errorf("no access id ⇒ no access.end, got %s", logs.String())
	}
}

func TestAuditProxyAdmitsOnlyGatewaySignedRequests(t *testing.T) {
	key := []byte("vessel-token")
	const vessel, id = "session-abc", "0b6e3c4a-6f1d-4d6b-9a57-2a3e8f1c9d10"
	soon := time.Now().Add(podauth.TTL)
	valid := podauth.Sign(key, vessel, id, soon)
	_, sig, _ := strings.Cut(valid, ".")
	var hits atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get(podauth.Header) != "" {
			t.Error("the pod-auth header reached the upstream")
		}
	}))
	defer backend.Close()
	u, _ := url.Parse(backend.URL)

	tests := []struct {
		name, path, auth, accessID string
		key                        []byte
		open, upgrade, editor      bool
		want                       int
	}{
		{name: "signed", auth: valid, accessID: id, key: key, want: http.StatusOK},
		{name: "signed for the editor", auth: podauth.Sign(key, "code."+vessel, id, soon), accessID: id, key: key,
			editor: true, want: http.StatusOK},
		{name: "terminal value at the editor", auth: valid, accessID: id, key: key, editor: true,
			want: http.StatusForbidden},
		{name: "missing", accessID: id, key: key, want: http.StatusForbidden},
		{name: "expired", auth: podauth.Sign(key, vessel, id, time.Now().Add(-time.Minute)), accessID: id, key: key,
			want: http.StatusForbidden},
		{name: "other vessel", auth: podauth.Sign(key, "session-xyz", id, soon), accessID: id, key: key,
			want: http.StatusForbidden},
		{name: "other site of this vessel", auth: podauth.Sign(key, "app."+vessel, id, soon), accessID: id, key: key,
			want: http.StatusForbidden},
		{name: "other access id", auth: valid, accessID: "forged", key: key, want: http.StatusForbidden},
		{name: "tampered expiry", auth: strconv.FormatInt(soon.Unix()+3600, 10) + "." + sig, accessID: id, key: key,
			want: http.StatusForbidden},
		{name: "other key", auth: podauth.Sign([]byte("other"), vessel, id, soon), accessID: id, key: key,
			want: http.StatusForbidden},
		{name: "unsigned websocket", accessID: id, key: key, upgrade: true, want: http.StatusForbidden},
		{name: "pod without a key", auth: podauth.Sign(nil, vessel, id, soon), accessID: id, want: http.StatusForbidden},
		{name: "unsigned health proxies nothing", path: healthPath, key: key, want: http.StatusOK},
		{name: "open", open: true, want: http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			channel := accessaudit.ChannelTTYD
			if tt.editor {
				channel = accessaudit.ChannelVSCode
			}
			p := newAuditProxy(u, channel, vessel, tt.key, slog.New(slog.DiscardHandler))
			p.open = tt.open
			req := httptest.NewRequest(http.MethodGet, "http://pod"+tt.path, nil)
			req.Header.Set(podauth.Header, tt.auth)
			req.Header.Set(HeaderAccessID, tt.accessID)
			if tt.upgrade {
				req.Header.Set("Connection", "Upgrade")
				req.Header.Set("Upgrade", "websocket")
				req.Header.Set("Origin", "http://pod")
			}
			before := hits.Load()
			w := httptest.NewRecorder()
			p.ServeHTTP(w, req)
			proxied := hits.Load() != before
			if w.Code != tt.want || proxied != (tt.want == http.StatusOK && tt.path == "") {
				t.Errorf("status %d proxied %v; want %d", w.Code, proxied, tt.want)
			}
		})
	}
}

func TestAuditProxyWebSocketOrigin(t *testing.T) {
	backend := echoUpgrade(t)
	defer backend.Close()
	u, _ := url.Parse(backend.URL)
	key := []byte("vessel-token")
	soon := time.Now().Add(podauth.TTL)
	sig := podauth.Sign(key, "session-abc", "", soon)

	for _, tc := range []struct {
		name     string
		open     bool
		host     string
		origin   string
		accessID string
		want     int
	}{
		{"same origin", false, "ves-a.example.com", "https://ves-a.example.com", "acc-1", http.StatusSwitchingProtocols},
		{"default port match", false, "ves-a.example.com", "https://ves-a.example.com:443", "acc-1", http.StatusSwitchingProtocols},
		{"case insensitive host", false, "VES-A.example.com", "https://ves-a.example.com", "acc-1", http.StatusSwitchingProtocols},
		{"cross subdomain refused", false, "ves-victim.example.com", "https://app.ves-evil.example.com", "acc-1", http.StatusForbidden},
		{"cross subdomain refused without access id", false, "ves-victim.example.com", "https://app.ves-evil.example.com", "", http.StatusForbidden},
		{"null origin refused", false, "ves-victim.example.com", "null", "acc-1", http.StatusForbidden},
		{"missing origin refused when authenticated", false, "ves-victim.example.com", "", "acc-1", http.StatusForbidden},
		{"missing origin allowed when open", true, "localhost:3000", "", "", http.StatusSwitchingProtocols},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newAuditProxy(u, accessaudit.ChannelTTYD, "session-abc", key, slog.New(slog.DiscardHandler))
			p.open = tc.open
			front := httptest.NewServer(p)
			defer front.Close()

			conn, err := net.Dial("tcp", front.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()

			var req strings.Builder
			req.WriteString("GET /ws HTTP/1.1\r\nHost: " + tc.host + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n")
			if tc.origin != "" {
				req.WriteString("Origin: " + tc.origin + "\r\n")
			}
			if tc.accessID != "" {
				req.WriteString("X-Poseidon-Access-Id: " + tc.accessID + "\r\n")
				req.WriteString(podauth.Header + ": " + podauth.Sign(key, "session-abc", tc.accessID, soon) + "\r\n")
			} else {
				req.WriteString(podauth.Header + ": " + sig + "\r\n")
			}
			req.WriteString("\r\n")
			_, _ = io.WriteString(conn, req.String())

			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatalf("read response: %v", err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}
}
