// Package hostutil parses vessel names out of session subdomain hostnames.
package hostutil

import (
	"fmt"
	"net/url"
	"strings"
)

// Hostname returns the hostname of a URL string (scheme optional), or "" if invalid.
func Hostname(raw string) string {
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// VesselNameFromHost extracts the vessel name from a session subdomain host.
// Plain session hosts are "{vessel}.{baseDomain}"; port-exposure hosts nest
// one level deeper: "{exposure}.{vessel}.{baseDomain}" (e.g.
// "api.session-abc1def2.poseidon.example.com" → "session-abc1def2").
// The vessel name is the last label before the base domain.
//
// When the host doesn't end in baseDomain (or baseDomain is empty) it falls
// back to the first label — the historical behavior, kept so deployments
// that don't configure the gateway's base domain keep working for
// non-nested hosts.
func VesselNameFromHost(host, baseDomain string) string {
	if v, ok := SessionVessel(host, baseDomain); ok {
		return v
	}
	if h, _, found := strings.Cut(host, ":"); found {
		host = h
	}
	return strings.SplitN(strings.TrimSuffix(strings.ToLower(host), "."), ".", 2)[0]
}

// SessionVessel is the vessel a host under baseDomain names; false for any other host,
// such as the dashboard's own.
func SessionVessel(host, baseDomain string) (string, bool) {
	site, ok := SessionSite(host, baseDomain)
	if !ok {
		return "", false
	}
	labels := strings.Split(site, ".")
	return labels[len(labels)-1], true
}

// SessionExposure is the exposure a host under baseDomain names: "" for the vessel's own host and
// for any host outside baseDomain.
func SessionExposure(host, baseDomain string) string {
	site, ok := SessionSite(host, baseDomain)
	if !ok {
		return ""
	}
	exposure, _, _ := strings.Cut(site, ".")
	if exposure == site {
		return ""
	}
	return exposure
}

// SessionSite is a host under baseDomain without it: "<vessel>" for the terminal,
// "<exposure>.<vessel>" for a port exposure; false for any other host.
func SessionSite(host, baseDomain string) (string, bool) {
	if h, _, found := strings.Cut(host, ":"); found {
		host = h
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if baseDomain == "" {
		return "", false
	}
	suffix := "." + strings.TrimPrefix(strings.ToLower(baseDomain), ".")
	rest, ok := strings.CutSuffix(host, suffix)
	if !ok || rest == "" {
		return "", false
	}
	return rest, true
}

// The schemes SessionScheme returns.
const (
	SchemeHTTP  = "http"
	SchemeHTTPS = "https"
)

// SessionScheme is the scheme vessel hosts under baseDomain are served on: https unless raw is
// http, which only a localhost base may take, since browsers resolve it to loopback alone.
func SessionScheme(raw, baseDomain string) (string, error) {
	switch raw {
	case "", SchemeHTTPS:
		return SchemeHTTPS, nil
	case SchemeHTTP:
		base := strings.TrimSuffix(strings.ToLower(baseDomain), ".")
		if base != "localhost" && !strings.HasSuffix(base, ".localhost") {
			return "", fmt.Errorf("SESSION_SCHEME=http serves sessions unencrypted: base domain %q is not localhost", baseDomain)
		}
		return SchemeHTTP, nil
	}
	return "", fmt.Errorf("SESSION_SCHEME must be http or https, not %q", raw)
}

// TCPURL is where a vessel's raw TCP port answers: the vessel's own address under the deployment's TCP domain.
func TCPURL(vessel, domain string, port int32) string {
	return fmt.Sprintf("tcp://%s.%s:%d", vessel, domain, port)
}
