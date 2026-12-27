// Package webhooksig verifies the HMAC-SHA256 of GitHub-style and Slack webhooks. Call it
// rather than copy it: every arm of the check fails open, silently, when written wrong.
package webhooksig

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

// prefix is the digest-algorithm tag GitHub puts on X-Hub-Signature-256, which
// a module's own intake copies.
const prefix = "sha256="

// Valid reports whether header is the HMAC-SHA256 of body under secret. It
// fails closed on an unconfigured secret, an absent or unprefixed header, and a
// digest that isn't hex, and compares in constant time.
func Valid(secret []byte, header string, body []byte) bool {
	return valid(secret, prefix, header, body)
}

// SlackWindow is how far X-Slack-Request-Timestamp may be from now, either way.
const SlackWindow = 5 * time.Minute

// ValidSlack reports whether signature (X-Slack-Signature) is Slack's v0 HMAC of
// "v0:<timestamp>:<body>" under secret, with timestamp (X-Slack-Request-Timestamp)
// inside SlackWindow of now so a captured request can't be replayed later.
func ValidSlack(secret []byte, timestamp, signature string, body []byte, now time.Time) bool {
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return false
	}
	if d := now.Sub(time.Unix(ts, 0)); d > SlackWindow || d < -SlackWindow {
		return false
	}
	return valid(secret, "v0=", signature, []byte("v0:"+timestamp+":"+string(body)))
}

func valid(secret []byte, prefix, header string, msg []byte) bool {
	if len(secret) == 0 || header == "" {
		return false
	}
	if !strings.HasPrefix(header, prefix) {
		return false
	}
	want, err := hex.DecodeString(header[len(prefix):])
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(msg)
	return subtle.ConstantTimeCompare(want, mac.Sum(nil)) == 1
}
