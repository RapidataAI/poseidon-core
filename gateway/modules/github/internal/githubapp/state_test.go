package githubapp

import (
	"testing"
	"time"
)

const testSecret = "shhh-client-secret"

func TestStateRejectsTamperedAndExpired(t *testing.T) {
	now := time.Now()
	state, err := mintState(testSecret, "auth0|ada", now)
	if err != nil {
		t.Fatalf("mintState: %v", err)
	}
	cases := map[string]struct {
		secret, sub, state string
		at                 time.Time
	}{
		"tampered mac":   {testSecret, "auth0|ada", flipLast(state), now},
		"wrong secret":   {"other-secret", "auth0|ada", state, now},
		"malformed":      {testSecret, "auth0|ada", "not.a", now},
		"non-numeric":    {testSecret, "auth0|ada", "abc.def.012", now},
		"past its usage": {testSecret, "auth0|ada", state, now.Add(stateTTL + time.Second)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if err := verifyState(tc.secret, tc.sub, tc.state, tc.at); err == nil {
				t.Fatal("verifyState accepted it")
			}
		})
	}
}

// flipLast changes a state's final MAC nibble to a digit it cannot already
// hold. Replacing it with a fixed character is a no-op one mint in sixteen.
func flipLast(state string) string {
	if state[len(state)-1] == '0' {
		return state[:len(state)-1] + "1"
	}
	return state[:len(state)-1] + "0"
}
