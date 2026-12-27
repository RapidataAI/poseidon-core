// Package envutil holds tiny env-var helpers used by every Poseidon binary.
//
// We deliberately don't reach for github.com/kelseyhightower/envconfig or
// viper — the four binaries each read fewer than a dozen vars, and the
// caller-side `flag.StringVar(&x, "name", envutil.String(...), ...)` pattern
// reads more clearly than struct tags with magic defaults.
package envutil

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// String returns os.Getenv(key) if non-empty, else fallback.
func String(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// Bool reports whether the env var is set to a truthy value ("1", "true",
// "yes", "on"; case-insensitive). Anything else — including unset, "", "0",
// "false" — is false. Used for opt-in feature gates that must default OFF.
func Bool(key string) bool { return BoolValue(os.Getenv(key)) }

// BoolValue reads v the way Bool reads its variable, for a caller handed the
// value (a feature module's Host.Getenv).
func BoolValue(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// StringSlice splits the env var on commas, trimming each element and dropping
// blanks. Unset/empty yields nil.
func StringSlice(key string) []string { return StringSliceValue(os.Getenv(key)) }

// StringSliceValue splits v the way StringSlice splits its variable.
func StringSliceValue(v string) []string {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil
	}
	var out []string
	for p := range strings.SplitSeq(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Int32 returns the env var parsed as a positive int32, else fallback.
// Invalid or non-positive values fall through to the fallback — the
// helper is used for ports and similar where 0/negative is meaningless.
func Int32(key string, fallback int32) int32 {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return fallback
	}
	return int32(n)
}

// Duration returns the env var parsed as a Go duration ("30m", "4h"), else
// fallback. An unparseable value falls through to the fallback. A parsed value
// of "0" is honored (returns 0) — callers that treat 0 as "disabled" get that
// meaning; only a malformed string falls back.
func Duration(key string, fallback time.Duration) time.Duration {
	return DurationValue(os.Getenv(key), fallback)
}

// DurationValue parses v the way Duration parses its variable.
func DurationValue(v string, fallback time.Duration) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return fallback
	}
	return d
}
