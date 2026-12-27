package webhooksig

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"
)

// sign produces the header a well-behaved sender would send.
func sign(secret, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestValid(t *testing.T) {
	secret := []byte("s3cr3t")
	body := []byte(`{"action":"created"}`)
	good := sign(secret, body)

	cases := []struct {
		name   string
		secret []byte
		header string
		body   []byte
		want   bool
	}{
		{"correct signature", secret, good, body, true},
		{"empty body signs too", secret, sign(secret, nil), nil, true},
		// Every arm below fails OPEN if it is written wrong, which is why they
		// are asserted rather than assumed.
		{"no secret configured", nil, good, body, false},
		{"empty secret configured", []byte{}, good, body, false},
		{"absent header", secret, "", body, false},
		{"bare hex, no algorithm prefix", secret, good[len("sha256="):], body, false},
		{"wrong algorithm prefix", secret, "sha1=" + good[len("sha256="):], body, false},
		{"digest is not hex", secret, "sha256=zzzz", body, false},
		{"body tampered after signing", secret, good, append(body, ' '), false},
		{"signed under a different secret", []byte("other"), good, body, false},
		{"truncated digest", secret, good[:len(good)-2], body, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Valid(tc.secret, tc.header, tc.body); got != tc.want {
				t.Fatalf("Valid(%q, %q, %q) = %v, want %v", tc.secret, tc.header, tc.body, got, tc.want)
			}
		})
	}
}

func TestValidSlack(t *testing.T) {
	secret := []byte("8f742231b10e8888abcd99yyyzzz85a5")
	body := []byte("token=xyzz0WbapA4vBCDEFasx0q6G&team_id=T1DC2JH3J")
	now := time.Unix(1531420618, 0)
	ts := "1531420618"
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("v0:" + ts + ":" + string(body)))
	good := "v0=" + hex.EncodeToString(mac.Sum(nil))

	cases := []struct {
		name          string
		secret        []byte
		ts, signature string
		body          []byte
		now           time.Time
		want          bool
	}{
		{"correct signature", secret, ts, good, body, now, true},
		{"at the edge of the window", secret, ts, good, body, now.Add(SlackWindow), true},
		{"older than the window", secret, ts, good, body, now.Add(SlackWindow + time.Second), false},
		{"from the future", secret, ts, good, body, now.Add(-SlackWindow - time.Second), false},
		{"timestamp not a number", secret, "abc", good, body, now, false},
		{"timestamp changed after signing", secret, "1531420619", good, body, now, false},
		{"no secret configured", nil, ts, good, body, now, false},
		{"absent signature", secret, ts, "", body, now, false},
		{"GitHub prefix", secret, ts, "sha256=" + good[len("v0="):], body, now, false},
		{"body tampered after signing", secret, ts, good, append(body, ' '), now, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ValidSlack(tc.secret, tc.ts, tc.signature, tc.body, tc.now); got != tc.want {
				t.Fatalf("ValidSlack = %v, want %v", got, tc.want)
			}
		})
	}
}
