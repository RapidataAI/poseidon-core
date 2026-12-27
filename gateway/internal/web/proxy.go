package web

import (
	"context"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/hostutil"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// proxyHandler serves the loading / wake / gone pages when a vessel is starting,
// asleep, or finished, and redirects ready vessels to their subdomain URL.
type proxyHandler struct {
	*deps
}

// HandleProxy redirects ready vessels to their subdomain URL and serves the
// loading/wake-up page while the vessel starts.
func (h *proxyHandler) HandleProxy(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/sessions/")
	parts := strings.SplitN(path, "/", 2)
	if len(parts) == 0 || parts[0] == "" {
		http.Error(w, "missing session ID", http.StatusBadRequest)
		return
	}
	sessionID := parts[0]

	ctx := r.Context()

	var v poseidonv1alpha1.Vessel
	key := client.ObjectKey{Namespace: h.namespace, Name: sessionID}
	if err := h.k8s.Get(ctx, key, &v); err != nil {
		if errors.IsNotFound(err) {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		slog.ErrorContext(ctx, "failed to get vessel for proxy", "session", sessionID, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if g, err := h.access.VesselCR(ctx, callerID(r), &v); err != nil || !g.Writes() {
		http.Error(w, "you don't have access to this session's pages — ask its owner to share it with you", http.StatusForbidden)
		return
	}
	if vesselspec.NeedsOwnerCredential(&v) {
		h.serveNeedsCredentialPage(w, sessionID, v.DisplayTitle())
		return
	}
	if vesselspec.CredentialStale(&v) {
		h.serveCredentialRestartPage(w, sessionID, v.DisplayTitle())
		return
	}

	switch v.Status.Phase {
	case poseidonv1alpha1.VesselPhaseRunning:
		// Don't redirect or proxy until the pod's readiness probe passes —
		// otherwise the per-session subdomain Ingress returns 503 and the
		// user has to manually reload once the pod finishes starting.
		if !h.isPodReady(ctx, v.Status.PodName) {
			h.serveLoadingPage(w, r, sessionID, v.DisplayTitle())
			return
		}
		// Pod is ready. Redirect to the vessel's subdomain URL once populated.
		if strings.HasPrefix(v.Status.URL, "https://") || strings.HasPrefix(v.Status.URL, "http://") {
			// Carry the query through the redirect. The dashboard's per-chat
			// shell button opens /sessions/<vessel>/?arg=<chat-session-key>
			// (so the wake path keeps the arg); the redirect must preserve it
			// or ttyd's --url-arg routing would be lost and a keyed chat session would
			// land in the wrong tmux session.
			dest := v.Status.URL
			if r.URL.RawQuery != "" {
				sep := "?"
				if strings.Contains(dest, "?") {
					sep = "&"
				}
				dest += sep + r.URL.RawQuery
			}
			http.Redirect(w, r, dest, http.StatusTemporaryRedirect)
			return
		}
		h.serveNoAddressPage(w, sessionID, v.DisplayTitle())

	case poseidonv1alpha1.VesselPhaseSleeping, poseidonv1alpha1.VesselPhaseFailed:
		h.TouchActivity(sessionID)
		h.serveLoadingPage(w, r, sessionID, v.DisplayTitle())

	default:
		h.serveLoadingPage(w, r, sessionID, v.DisplayTitle())
	}
}

// touchActivityTimeout bounds the fire-and-forget activity stamp so a hung API
// server can't pin the calling goroutine indefinitely (this runs on a detached
// goroutine with no request lifecycle to cancel it).
const touchActivityTimeout = 10 * time.Second

// TouchActivity updates the Vessel's LastActivityTime to signal liveness.
func (h *proxyHandler) TouchActivity(sessionID string) {
	if h.router == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), touchActivityTimeout)
	defer cancel()
	h.router.TouchActivity(ctx, sessionID)
}

func (d *deps) dropPodKey(vesselName string) {
	if d.invalidatePodKey != nil && vesselName != "" {
		d.invalidatePodKey(vesselName)
	}
}

// serveLoadingPage returns an HTML page that polls until the session is running,
// then redirects to the session's subdomain URL.
//
//nolint:unparam // r kept for the (w, r, …) HTTP page-handler convention.
func (h *proxyHandler) serveLoadingPage(w http.ResponseWriter, r *http.Request, sessionID, summary string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Tab title carries the session's label so a hovered browser tab is
	// identifiable even before the live app loads.
	title := "Starting session..."
	if summary != "" {
		title = summary
	}
	fmt.Fprintf(w, `<!DOCTYPE html>
<html>
<head>
<title>%[1]s</title>
<style>
  body { font-family: system-ui; background: #0d1117; color: #c9d1d9; display: flex; justify-content: center; align-items: center; height: 100vh; margin: 0; }
  .container { text-align: center; }
  .spinner { width: 40px; height: 40px; border: 3px solid #30363d; border-top: 3px solid #58a6ff; border-radius: 50%%; animation: spin 1s linear infinite; margin: 0 auto 20px; }
  @keyframes spin { to { transform: rotate(360deg); } }
  h2 { font-weight: 400; }
</style>
<script>
  async function poll() {
    try {
      const resp = await fetch('/api/sessions/%[2]s');
      const data = await resp.json();
      if (data.phase === 'Running' && data.ready) {
        // Without a url the reload serves the no-address page instead of redirecting.
        window.location.reload();
        return;
      }
      if (data.phase === 'Running') {
        document.getElementById('status').textContent = 'Starting session...';
      }
    } catch (e) {}
    setTimeout(poll, 1500);
  }
  poll();
</script>
</head>
<body>
  <div class="container">
    <div class="spinner"></div>
    <h2 id="status">Starting session...</h2>
    <p>This may take a moment.</p>
  </div>
</body>
</html>`, html.EscapeString(title), sessionID)
}

// HandleIngressError handles Envoy Gateway's internal 502–504 redirect to WakePath
// on a session subdomain: it wakes a sleeping vessel and serves a self-polling wake page.
func (h *proxyHandler) HandleIngressError(w http.ResponseWriter, r *http.Request) {
	const status = http.StatusServiceUnavailable
	host := r.Host

	site, ok := hostutil.SessionSite(host, h.baseDomain)
	vesselName, _ := hostutil.SessionVessel(host, h.baseDomain)
	if !ok || vesselName == "" {
		slog.InfoContext(r.Context(), "ingress error on non-session host", "host", host)
		http.Error(w, http.StatusText(status), status)
		return
	}
	ctx := r.Context()

	authorized := h.wakeUser == nil
	authed := false
	if !authorized {
		if user, ok := h.wakeUser(r); ok {
			authed = true
			if h.wakeGate == nil {
				authorized = true
			} else {
				allowed, gerr := h.wakeGate(ctx, user.ID, vesselName, "")
				if gerr != nil {
					slog.ErrorContext(ctx, "ingress error: vessel access check failed", "session", vesselName, "error", gerr)
					http.Error(w, http.StatusText(status), status)
					return
				}
				authorized = allowed
			}
		}
	}

	if !authorized {
		// Unauthenticated/unauthorized callers may only see a title-less wake page on explicit
		// sso=false exposures (startup/restart fallback; sleep prunes exposure routes).
		if strings.Count(site, ".") == 1 {
			var v poseidonv1alpha1.Vessel
			if err := h.k8s.Get(ctx, client.ObjectKey{Namespace: h.namespace, Name: vesselName}, &v); err == nil &&
				isPublicExposureHost(site, &v) && !vesselspec.ReassignBlocked(&v) {
				h.serveWakePage(w, vesselName, &v, false)
				return
			}
		}
		if authed {
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}
		http.Error(w, http.StatusText(status), status)
		return
	}

	var v poseidonv1alpha1.Vessel
	key := client.ObjectKey{Namespace: h.namespace, Name: vesselName}
	err := h.k8s.Get(ctx, key, &v)
	if err != nil {
		if errors.IsNotFound(err) {
			slog.InfoContext(ctx, "ingress error for unknown vessel", "session", vesselName)
			h.serveSessionGonePage(w, vesselName, "This session no longer exists.")
			return
		}
		slog.ErrorContext(ctx, "failed to get vessel for ingress error", "session", vesselName, "error", err)
		http.Error(w, http.StatusText(status), status)
		return
	}

	if vesselspec.NeedsOwnerCredential(&v) {
		h.serveNeedsCredentialPage(w, vesselName, v.DisplayTitle())
		return
	}
	if vesselspec.CredentialStale(&v) {
		h.serveCredentialRestartPage(w, vesselName, v.DisplayTitle())
		return
	}

	h.TouchActivity(vesselName)

	slog.InfoContext(ctx, "serving wake page for ingress error",
		"session", vesselName,
		"phase", v.Status.Phase,
	)

	h.serveWakePage(w, vesselName, &v, true)
}

func isPublicExposureHost(site string, v *poseidonv1alpha1.Vessel) bool {
	name, rest, ok := strings.Cut(site, ".")
	if !ok || strings.Contains(rest, ".") {
		return false
	}
	for _, p := range v.Spec.ExposedPorts {
		if p.Name == name {
			return !p.SSOEnabled() && !p.TCP()
		}
	}
	return false
}

// WakePath is where Envoy Gateway's response override sends a session host's 502–504.
const WakePath = "/__poseidon/wake"

// serveWakePage renders an HTML page that wakes a sleeping session and
// self-probes until the underlying pod starts responding again, then reloads.
func (h *proxyHandler) serveWakePage(w http.ResponseWriter, sessionID string, v *poseidonv1alpha1.Vessel, showTitle bool) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	// Marker header used by the page's probe to detect "still the wake page
	// vs. the live app" without needing a separate endpoint or CORS.
	w.Header().Set("X-Poseidon-Wake", "1")
	w.WriteHeader(http.StatusServiceUnavailable)

	phase := string(v.Status.Phase)
	summary := ""
	if showTitle {
		summary = v.DisplayTitle()
	}

	statusLine := "Your vessel is starting..."
	switch v.Status.Phase {
	case poseidonv1alpha1.VesselPhaseSleeping:
		statusLine = "Your vessel was asleep. Waking it..."
	case poseidonv1alpha1.VesselPhaseFailed:
		statusLine = "Your session stopped. Restarting it..."
	case poseidonv1alpha1.VesselPhaseRunning:
		statusLine = "Your session is starting..."
	}

	fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Starting: %[2]s</title>
<style>
  * { box-sizing: border-box; margin: 0; padding: 0; }
  body { font-family: system-ui, -apple-system, sans-serif; background: #0d1117; color: #c9d1d9; display: flex; justify-content: center; align-items: center; min-height: 100vh; margin: 0; }
  .container { text-align: center; padding: 24px; max-width: 480px; }
  .spinner { width: 40px; height: 40px; border: 3px solid #30363d; border-top: 3px solid #58a6ff; border-radius: 50%%; animation: spin 1s linear infinite; margin: 0 auto 20px; }
  @keyframes spin { to { transform: rotate(360deg); } }
  h2 { font-weight: 500; font-size: 18px; margin-bottom: 8px; color: #f0f6fc; }
  p { color: #8b949e; font-size: 14px; line-height: 1.5; }
  .summary { color: #c9d1d9; font-weight: 500; margin-bottom: 4px; }
  .subtle { color: #6e7681; font-size: 12px; margin-top: 16px; font-family: ui-monospace, SFMono-Regular, Consolas, monospace; }
  .actions { margin-top: 20px; font-size: 13px; }
  .actions a { color: #58a6ff; text-decoration: none; }
  .actions a:hover { text-decoration: underline; }
</style>
</head>
<body>
  <div class="container">
    <div class="spinner"></div>
    <div class="summary">%[2]s</div>
    <h2 id="status">%[3]s</h2>
    <p>This page will reload automatically once your session is ready. The pod typically takes 5&ndash;15 seconds to start.</p>
    <div class="subtle">%[1]s &middot; %[4]s</div>
    <div class="actions"><a href="/" target="_blank" rel="noopener">Open the sessions overview</a></div>
  </div>
<script>
  // Probe the current URL with HEAD. When we get a response that does NOT
  // carry our X-Poseidon-Wake marker, the pod is back and we can reload into
  // the live app. The page we're viewing was served by the gateway (via the
  // ingress default-backend fallback) at the original subdomain path, so
  // window.location.reload() lands right back on the user's deep-link.
  let attempts = 0;
  let errorStreak = 0;
  async function probe() {
    attempts++;
    try {
      const resp = await fetch(window.location.href, {
        method: 'HEAD',
        cache: 'no-store',
        credentials: 'include',
      });
      if (resp.headers.get('X-Poseidon-Wake')) {
        errorStreak = 0;
      } else if (resp.status < 500 || ++errorStreak >= 5) {
        window.location.reload();
        return;
      }
    } catch (e) {
      // Network errors (offline, cross-origin auth redirects, etc.) — keep
      // polling, but if we see a sustained streak fall back to a full reload
      // so the browser can follow any redirect (e.g. re-auth) as a top-level
      // navigation.
      errorStreak++;
      if (errorStreak >= 5) {
        window.location.reload();
        return;
      }
    }
    // After ~60s still stuck, soften the message so it's obvious something's off.
    if (attempts === 30) {
      document.getElementById('status').textContent =
        'Still starting... if this persists, try the sessions overview.';
    }
    setTimeout(probe, 2000);
  }
  // Small initial delay so we don't stampede the ingress right as the pod
  // is being recreated.
  setTimeout(probe, 1500);
</script>
</body>
</html>`, sessionID, html.EscapeString(summary), html.EscapeString(statusLine), html.EscapeString(phase))
}

func (h *proxyHandler) serveNeedsCredentialPage(w http.ResponseWriter, sessionID, summary string) {
	h.serveBlockedPage(w, http.StatusConflict, "Owner credentials required",
		"This session was reassigned and needs its new owner to open or wake it from Poseidon so their own credentials mount.",
		sessionID, summary)
}

// serveNoAddressPage answers a ready vessel without a subdomain URL (no session base domain configured).
func (h *proxyHandler) serveNoAddressPage(w http.ResponseWriter, sessionID, summary string) {
	h.serveBlockedPage(w, http.StatusNotFound, "No web address",
		"This deployment gives sessions no subdomain of their own, so the terminal can't open here. Use the chat in Poseidon.",
		sessionID, summary)
}

func (h *proxyHandler) serveCredentialRestartPage(w http.ResponseWriter, sessionID, summary string) {
	h.serveBlockedPage(w, http.StatusServiceUnavailable, "Session restarting",
		"This session is restarting to apply updated credentials. Open it again from Poseidon in a moment.",
		sessionID, summary)
}

func (h *proxyHandler) serveBlockedPage(w http.ResponseWriter, status int, heading, reason, sessionID, summary string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	title := heading
	if summary != "" {
		title = summary + " — " + heading
	}
	fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>%s</title>
<style>
  body { font-family: system-ui, -apple-system, sans-serif; background: #0d1117; color: #c9d1d9; display: flex; justify-content: center; align-items: center; min-height: 100vh; margin: 0; }
  .container { text-align: center; padding: 24px; max-width: 440px; }
  h2 { font-weight: 500; font-size: 18px; margin-bottom: 8px; color: #f0f6fc; }
  p { color: #8b949e; font-size: 14px; line-height: 1.5; margin-bottom: 16px; }
  .subtle { color: #6e7681; font-size: 12px; margin-top: 12px; font-family: ui-monospace, SFMono-Regular, Consolas, monospace; }
  a { display: inline-block; padding: 8px 16px; border-radius: 6px; border: 1px solid #30363d; background: #21262d; color: #c9d1d9; text-decoration: none; font-size: 14px; }
  a:hover { background: #30363d; }
</style>
</head>
<body>
  <div class="container">
    <h2>%s</h2>
    <p>%s</p>
    <a href="/">Back to sessions</a>
    <div class="subtle">%s</div>
  </div>
</body>
</html>`, html.EscapeString(title), html.EscapeString(heading), html.EscapeString(reason), html.EscapeString(sessionID))
}

// serveSessionGonePage renders a terminal page for vessels that can't be woken
// (Completed, or missing entirely). It's a dead-end by design — the user
// shouldn't sit here polling a vessel that will never come back.
func (h *proxyHandler) serveSessionGonePage(w http.ResponseWriter, sessionID, reason string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	// We deliberately do NOT set X-Poseidon-Wake here: a probe on this page
	// would stop polling, but since we return 410 Gone the page itself is the
	// end state anyway.
	w.WriteHeader(http.StatusGone)
	fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>Session ended</title>
<style>
  body { font-family: system-ui, -apple-system, sans-serif; background: #0d1117; color: #c9d1d9; display: flex; justify-content: center; align-items: center; min-height: 100vh; margin: 0; }
  .container { text-align: center; padding: 24px; max-width: 420px; }
  h2 { font-weight: 500; font-size: 18px; margin-bottom: 8px; color: #f0f6fc; }
  p { color: #8b949e; font-size: 14px; line-height: 1.5; margin-bottom: 16px; }
  .subtle { color: #6e7681; font-size: 12px; margin-top: 12px; font-family: ui-monospace, SFMono-Regular, Consolas, monospace; }
  a { display: inline-block; padding: 8px 16px; border-radius: 6px; border: 1px solid #30363d; background: #21262d; color: #c9d1d9; text-decoration: none; font-size: 14px; }
  a:hover { background: #30363d; }
</style>
</head>
<body>
  <div class="container">
    <h2>Session ended</h2>
    <p>%s</p>
    <a href="/">Back to sessions</a>
    <div class="subtle">%s</div>
  </div>
</body>
</html>`, html.EscapeString(reason), html.EscapeString(sessionID))
}
