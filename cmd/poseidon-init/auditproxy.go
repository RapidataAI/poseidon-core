package main

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RapidataAI/poseidon-core/internal/podauth"
	"github.com/RapidataAI/poseidon-core/pkg/accessaudit"
)

// HeaderAccessID carries the gateway's access_id to the pod; the ingress copies it
// from the /auth/verify response, so a client can't set it.
const HeaderAccessID = "X-Poseidon-Access-Id"

// healthPath answers whether the upstream listens without a pod-auth header and proxies
// nothing, for a probe that skips the ingress.
const healthPath = "/healthz"

// openEnv=off admits every request; only local docker compose sets it.
const openEnv = "POSEIDON_POD_AUTH"

// auditProxy fronts ttyd or code-server. It refuses every request /auth/verify did not
// sign (internal/podauth), and logs access.end when an audited websocket closes.
type auditProxy struct {
	upstream *url.URL
	channel  string
	vessel   string
	site     string
	key      []byte
	open     bool
	log      *slog.Logger
	rp       *httputil.ReverseProxy
	pasteDir string
}

func newAuditProxy(upstream *url.URL, channel, vessel string, key []byte, log *slog.Logger) *auditProxy {
	site := vessel
	if channel == accessaudit.ChannelVSCode {
		// The editor's exposure name, reserved in api/v1alpha1.ReservedExposureNames.
		site = "code." + vessel
	}
	return &auditProxy{upstream: upstream, channel: channel, vessel: vessel, site: site, key: key, log: log,
		rp: httputil.NewSingleHostReverseProxy(upstream)}
}

func (p *auditProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id := r.Header.Get(HeaderAccessID)
	if !p.open && !podauth.Valid(p.key, r.Header.Get(podauth.Header), p.site, id, time.Now()) {
		if r.URL.Path == healthPath {
			p.health(w)
			return
		}
		http.Error(w, "open this vessel through the Poseidon dashboard", http.StatusForbidden)
		return
	}
	r.Header.Del(podauth.Header)
	if isWebSocketUpgrade(r) && !sameOriginWebSocket(r, p.open) {
		http.Error(w, "cross-origin websocket refused", http.StatusForbidden)
		return
	}
	if p.pasteDir != "" && r.URL.Path == pastePath {
		p.servePaste(w, r)
		return
	}
	if id == "" || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		p.rp.ServeHTTP(w, r)
		return
	}
	backend, err := net.DialTimeout("tcp", p.upstream.Host, 5*time.Second)
	if err != nil {
		http.Error(w, "upstream unavailable", http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = backend.Close()
		p.rp.ServeHTTP(w, r)
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		_ = backend.Close()
		return
	}
	started := time.Now()
	if err := r.Write(backend); err != nil {
		_ = client.Close()
		_ = backend.Close()
		return
	}
	in, out := pipe(client, buf.Reader, backend)
	p.log.LogAttrs(context.Background(), slog.LevelInfo, "vessel access ended",
		slog.String(accessaudit.KeyLogger, accessaudit.LoggerName),
		slog.String(accessaudit.KeyEvent, accessaudit.EventEnd),
		slog.String(accessaudit.KeyAccessID, id),
		slog.String(accessaudit.KeyUser, accessaudit.User(r.Header.Get("X-Auth-User-Email"))),
		slog.String(accessaudit.KeyVessel, p.vessel),
		slog.String(accessaudit.KeySrcIP, accessaudit.SrcIP(r)),
		slog.String(accessaudit.KeyChannel, p.channel),
		slog.Int64(accessaudit.KeyDuration, time.Since(started).Milliseconds()),
		slog.Int64(accessaudit.KeyBytesIn, in),
		slog.Int64(accessaudit.KeyBytesOut, out),
	)
}

func isWebSocketUpgrade(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

// sameOriginWebSocket blocks cross-site/cross-subdomain WebSocket hijacking from exposed vessel ports.
func sameOriginWebSocket(r *http.Request, open bool) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return open
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	return normalizeHost(u.Host, u.Scheme) == normalizeHost(r.Host, u.Scheme)
}

func normalizeHost(hostport, scheme string) string {
	h, p, err := net.SplitHostPort(hostport)
	if err != nil {
		return strings.ToLower(hostport)
	}
	h = strings.ToLower(h)
	if (scheme == "https" && p == "443") || (scheme == "http" && p == "80") {
		return h
	}
	return net.JoinHostPort(h, p)
}

func (p *auditProxy) health(w http.ResponseWriter) {
	c, err := net.DialTimeout("tcp", p.upstream.Host, time.Second)
	if err != nil {
		http.Error(w, "upstream not listening", http.StatusServiceUnavailable)
		return
	}
	_ = c.Close()
	_, _ = io.WriteString(w, "ok\n")
}

// pipe copies both directions until either side closes; in is client→backend.
func pipe(client net.Conn, clientBuf *bufio.Reader, backend net.Conn) (in, out int64) {
	var bin, bout atomic.Int64
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		n, _ := io.Copy(backend, clientBuf)
		bin.Store(n)
		_ = backend.Close()
		_ = client.Close()
	}()
	go func() {
		defer wg.Done()
		n, _ := io.Copy(client, backend)
		bout.Store(n)
		_ = backend.Close()
		_ = client.Close()
	}()
	wg.Wait()
	return bin.Load(), bout.Load()
}

// runAuditProxy serves `audit-proxy <listen> <upstream> <channel>` until killed.
func runAuditProxy(args []string) int {
	if len(args) != 3 {
		slog.Error("usage: poseidon-init audit-proxy <listen-addr> <upstream-addr> <ttyd|vscode>")
		return 2
	}
	upstream := &url.URL{Scheme: "http", Host: args[1]}
	key := []byte(os.Getenv("POSEIDON_AUTH_TOKEN"))
	vessel := os.Getenv("POSEIDON_VESSEL_NAME")
	auditLog, flush := newAuditLogger(context.Background(), vessel)
	defer flush()
	h := newAuditProxy(upstream, args[2], vessel, key, auditLog)
	h.open = os.Getenv(openEnv) == "off"
	if len(key) == 0 && !h.open {
		slog.Warn("audit-proxy: no POSEIDON_AUTH_TOKEN, so every request is refused", "listen", args[0])
	}
	if args[2] == accessaudit.ChannelTTYD {
		h.pasteDir = filepath.Join(os.TempDir(), "poseidon-paste")
	}
	srv := &http.Server{Addr: args[0], Handler: h, ReadHeaderTimeout: 30 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		slog.Error("audit-proxy stopped", "error", err)
		return 1
	}
	return 0
}

// obsKeys renders slog's level and msg under pkg/obs's severity/message names.
func obsKeys(groups []string, a slog.Attr) slog.Attr {
	if len(groups) > 0 {
		return a
	}
	switch a.Key {
	case slog.LevelKey:
		return slog.String("severity", a.Value.String())
	case slog.MessageKey:
		a.Key = "message"
	}
	return a
}
