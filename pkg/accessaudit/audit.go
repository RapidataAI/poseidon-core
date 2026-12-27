// Package accessaudit defines the audit log contract: which human opened which vessel over which
// channel, each write run's lifecycle, and which secret names reached which vessel. The gateway and
// the vessel's audit proxy emit it; Grafana and SIEM exports read it from otel_logs.LogAttributes by
// key, so the Key* names are a cross-repo contract (the deployment's Grafana dashboards).
package accessaudit

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"strings"
)

// LoggerName is the value of the `logger` key on every audit line.
const LoggerName = "poseidon.audit"

const (
	KeyLogger   = "logger"
	KeyEvent    = "event"
	KeyAccessID = "access_id"
	KeyUser     = "user"
	KeyVessel   = "vessel"
	KeySrcIP    = "src_ip"
	KeyChannel  = "channel"
	KeyDuration = "duration_ms"
	KeyBytesIn  = "bytes_in"
	KeyBytesOut = "bytes_out"

	KeyRunID        = "run_id"
	KeyStatus       = "status"
	KeyApprovalHash = "approval_hash"
	KeyCapabilities = "capabilities"
	KeyAuthor       = "author"
	KeyApprover     = "approver"
	KeyActor        = "actor"
	KeyExitCode     = "exit_code"
	KeyOwner        = "owner"
	KeySecretNames  = "secret_names"
	KeyModule       = "module"
	KeySettings     = "settings"
)

const (
	EventStart = "access.start"
	EventEnd   = "access.end"

	EventRunProposed  = "run.proposed"
	EventRunApproved  = "run.approved"
	EventRunRejected  = "run.rejected"
	EventRunStarted   = "run.started"
	EventRunFinished  = "run.finished"
	EventRunExpired   = "run.expired"
	EventRunWithdrawn = "run.withdrawn"

	EventSecretsDelivered = "secrets.delivered"
	EventSettingsChanged  = "settings.changed"
)

// Emit writes one audit line for event on the default logger. Pass identifiers only: never a
// script, a secret value or anything a credential could be read from.
func Emit(ctx context.Context, msg, event string, attrs ...slog.Attr) {
	line := make([]slog.Attr, 0, len(attrs)+2)
	line = append(line, slog.String(KeyLogger, LoggerName), slog.String(KeyEvent, event))
	slog.Default().LogAttrs(ctx, slog.LevelInfo, msg, append(line, attrs...)...)
}

const (
	ChannelTTYD   = "ttyd"
	ChannelVSCode = "vscode"
)

// User is the lower-cased SSO email, so the same human has one value whichever channel they came in on.
func User(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

// SrcIP is the right-most X-Forwarded-For hop, the one the nearest proxy appended; every other hop and
// X-Envoy-External-Address are client-settable behind an ingress that does not strip them.
func SrcIP(r *http.Request) string {
	if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
		hops := strings.Split(xff[len(xff)-1], ",")
		if last := strings.TrimSpace(hops[len(hops)-1]); last != "" {
			return last
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}
