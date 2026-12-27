package oauthgrant

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// PublicRoute 302s publicRedirectURL, the callback's path on a host a server accepts, to callbackURL
// (query untouched); serve h for exactly host and path. It holds no token or cookie.
func PublicRoute(publicRedirectURL, callbackURL string) (host, path string, h http.Handler, err error) {
	pub, err := url.Parse(publicRedirectURL)
	if err != nil || pub.Scheme != "https" || pub.Host == "" || pub.Path == "" || pub.RawQuery != "" {
		return "", "", nil, fmt.Errorf("oauthgrant: public redirect %q is not an https url with a path and no query",
			publicRedirectURL)
	}
	cb, err := url.Parse(callbackURL)
	if err != nil || cb.Host == "" {
		return "", "", nil, fmt.Errorf("oauthgrant: callback %q is not an absolute url", callbackURL)
	}
	if strings.EqualFold(pub.Hostname(), cb.Hostname()) {
		return "", "", nil, fmt.Errorf("oauthgrant: public redirect %q is on the gateway's own host; leave it unset",
			publicRedirectURL)
	}
	if pub.Path != cb.Path {
		return "", "", nil, fmt.Errorf("oauthgrant: public redirect %q must use the callback's path %s, which answers "+
			"for the module while it is off", publicRedirectURL, cb.Path)
	}
	return strings.ToLower(pub.Hostname()), pub.Path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		loc := callbackURL
		if r.URL.RawQuery != "" {
			loc += "?" + r.URL.RawQuery
		}
		w.Header().Set("Location", loc)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.WriteHeader(http.StatusFound)
	}), nil
}
