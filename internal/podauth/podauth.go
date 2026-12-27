// Package podauth signs, in /auth/verify, what a vessel's audit proxy admits: an HMAC over the
// site ("<vessel>", "code.<vessel>"), access id and expiry, keyed on the vessel's agent token.
package podauth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"strconv"
	"strings"
	"time"
)

// Header carries the signed value from /auth/verify to the pod; nginx copies it upstream
// via auth-response-headers, so a client's own copy never reaches the pod.
const Header = "X-Poseidon-Pod-Auth"

// TTL is how long a signed value admits requests. nginx asks /auth/verify on every request.
const TTL = 2 * time.Minute

// Sign returns the Header value admitting a request to site, under accessID, until expires.
func Sign(key []byte, site, accessID string, expires time.Time) string {
	exp := strconv.FormatInt(expires.Unix(), 10)
	return exp + "." + base64.RawURLEncoding.EncodeToString(mac(key, site, accessID, exp))
}

// Valid reports whether value is Sign's output for key, site and accessID, unexpired at now.
// An empty key admits nothing.
func Valid(key []byte, value, site, accessID string, now time.Time) bool {
	exp, sig, ok := strings.Cut(value, ".")
	if len(key) == 0 || !ok {
		return false
	}
	unix, err := strconv.ParseInt(exp, 10, 64)
	if err != nil || now.Unix() > unix {
		return false
	}
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return false
	}
	return hmac.Equal(got, mac(key, site, accessID, exp))
}

func mac(key []byte, site, accessID, exp string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("poseidon-pod-auth\n" + site + "\n" + accessID + "\n" + exp))
	return m.Sum(nil)
}
