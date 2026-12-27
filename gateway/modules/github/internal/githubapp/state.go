package githubapp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// stateTTL bounds how long an authorize redirect stays completable. GitHub
// codes live ten minutes; the state need not outlive them.
const stateTTL = 10 * time.Minute

// errBadState covers every way a callback's `state` fails to prove it belongs
// to this flow and this signed-in user.
var errBadState = errors.New("githubapp: state did not verify")

// mintState binds a flow to one OIDC subject without server-side storage: the
// gateway runs several replicas and a rollout must not strand a live flow.
func mintState(secret, sub string, now time.Time) (string, error) {
	nonceRaw := make([]byte, 16)
	if _, err := rand.Read(nonceRaw); err != nil {
		return "", fmt.Errorf("githubapp: generate state nonce: %w", err)
	}
	nonce := hex.EncodeToString(nonceRaw)
	exp := strconv.FormatInt(now.Add(stateTTL).Unix(), 10)
	return exp + "." + nonce + "." + stateMAC(secret, sub, exp, nonce), nil
}

// verifyState reports whether state was minted by this gateway for this
// subject and has not expired.
func verifyState(secret, sub, state string, now time.Time) error {
	parts := strings.Split(state, ".")
	if len(parts) != 3 {
		return errBadState
	}
	exp, nonce, mac := parts[0], parts[1], parts[2]
	expUnix, err := strconv.ParseInt(exp, 10, 64)
	if err != nil {
		return errBadState
	}
	want := stateMAC(secret, sub, exp, nonce)
	// Compared before the expiry check so a forged state and a stale one take
	// the same path; the MAC is what a caller must not be able to probe.
	if !hmac.Equal([]byte(mac), []byte(want)) {
		return errBadState
	}
	if now.After(time.Unix(expUnix, 0)) {
		return fmt.Errorf("%w: expired", errBadState)
	}
	return nil
}

// stateMAC keys on the App's client secret, which this package already needs
// and no browser ever sees.
func stateMAC(secret, sub, exp, nonce string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(sub))
	m.Write([]byte{0})
	m.Write([]byte(exp))
	m.Write([]byte{0})
	m.Write([]byte(nonce))
	return hex.EncodeToString(m.Sum(nil))
}
