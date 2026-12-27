package auth

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"

	"github.com/RapidataAI/poseidon-core/pkg/accessaudit"
	"github.com/RapidataAI/poseidon-core/pkg/hostutil"
)

// browserAccess classifies an auth subrequest's URL as opening a ttyd or VS Code session.
func browserAccess(u *url.URL, baseDomain string) (vessel, channel string, ok bool) {
	if u == nil {
		return "", "", false
	}
	site, found := hostutil.SessionSite(u.Hostname(), baseDomain)
	if !found {
		return "", "", false
	}
	labels := strings.Split(site, ".")
	switch {
	case len(labels) == 1 && strings.HasSuffix(u.Path, "/ws"):
		return labels[0], accessaudit.ChannelTTYD, true
	case len(labels) == 2 && labels[0] == "code":
		// A VS Code window's first connect; reconnects reuse the same token.
		q := u.Query()
		if q.Get("reconnectionToken") != "" && q.Get("reconnection") != "true" {
			return labels[1], accessaudit.ChannelVSCode, true
		}
	}
	return "", "", false
}

// HeaderAccessID hands access_id to the vessel's audit proxy, which logs the
// matching access.end; Envoy Gateway forwards it via SecurityPolicy extAuth.
const HeaderAccessID = "X-Poseidon-Access-Id"

// auditBrowserAccess signs a request bound for a vessel and, for a ttyd / VS Code session open
// the pod will admit, emits access.start and sets HeaderAccessID on w before w.WriteHeader.
func (h *Handler) auditBrowserAccess(w http.ResponseWriter, r *http.Request, user *User, orig *url.URL) error {
	vessel, channel, ok := browserAccess(orig, h.sessionBase())
	var id string
	if ok {
		id = uuid.NewString()
	}
	signed, err := h.signPodAuth(w, r, orig, id)
	if err != nil {
		return err
	}
	if !signed || !ok {
		return nil
	}
	w.Header().Set(HeaderAccessID, id)
	logger := h.auditLog
	if logger == nil {
		logger = slog.Default()
	}
	logger.LogAttrs(context.Background(), slog.LevelInfo, "vessel access started",
		slog.String(accessaudit.KeyLogger, accessaudit.LoggerName),
		slog.String(accessaudit.KeyEvent, accessaudit.EventStart),
		slog.String(accessaudit.KeyAccessID, id),
		slog.String(accessaudit.KeyUser, accessaudit.User(user.Email)),
		slog.String(accessaudit.KeyVessel, vessel),
		slog.String(accessaudit.KeySrcIP, accessaudit.SrcIP(r)),
		slog.String(accessaudit.KeyChannel, channel),
	)
	return nil
}
