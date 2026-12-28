// Package ids mints the readable ids people see for chats and vessels: a type prefix, the
// milliseconds since 2024-01-01 UTC and a random tail, like a NanoId generator.
package ids

import (
	"crypto/rand"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	// ChatPrefix starts a chat's public id, as `job_` might start a job id.
	ChatPrefix = "cht_"
	// VesselPrefix starts a vessel name; a CR, pod or host name allows no `_`.
	VesselPrefix = "ves-"

	base62 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	base36 = "0123456789abcdefghijklmnopqrstuvwxyz"

	chatTimeLen, chatRandLen     = 7, 7
	vesselTimeLen, vesselRandLen = 8, 6
)

var epoch = time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

// NewChat is a chat's public id minted at t, such as "cht_1ZGhMK8Ky9Pf34".
func NewChat(t time.Time) string {
	return ChatPrefix + encode(base62, t.Sub(epoch).Milliseconds(), chatTimeLen) + random(base62, chatRandLen)
}

// NewVessel is a vessel name minted at t, such as "ves-14xqrphcexampl".
func NewVessel(t time.Time) string {
	return VesselPrefix + encode(base36, t.Sub(epoch).Milliseconds(), vesselTimeLen) + random(base36, vesselRandLen)
}

// IsChat reports whether s has the shape of a chat's public id.
func IsChat(s string) bool {
	body, ok := strings.CutPrefix(s, ChatPrefix)
	return ok && len(body) == chatTimeLen+chatRandLen && only(base62, body)
}

// ParseChat is s as a chat id: a public id as is, or a chat's older uuid id in its canonical
// form; false for anything else.
func ParseChat(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if IsChat(s) {
		return s, true
	}
	u, err := uuid.Parse(s)
	if err != nil {
		return "", false
	}
	return u.String(), true
}

// IsVessel reports whether s has the shape NewVessel mints.
func IsVessel(s string) bool {
	body, ok := strings.CutPrefix(s, VesselPrefix)
	return ok && len(body) == vesselTimeLen+vesselRandLen && only(base36, body)
}

// Time is the instant an id was minted at; it also reads any `<prefix>_` id minted the same way.
func Time(id string) (time.Time, bool) {
	var alphabet string
	var body string
	switch {
	case IsVessel(id):
		alphabet, body = base36, id[len(VesselPrefix):len(VesselPrefix)+vesselTimeLen]
	default:
		i := strings.LastIndexByte(id, '_')
		if i < 0 || len(id) < i+1+chatTimeLen || !only(base62, id[i+1:i+1+chatTimeLen]) {
			return time.Time{}, false
		}
		alphabet, body = base62, id[i+1:i+1+chatTimeLen]
	}
	var ms int64
	base := int64(len(alphabet))
	for _, c := range []byte(body) {
		ms = ms*base + int64(strings.IndexByte(alphabet, c))
	}
	return epoch.Add(time.Duration(ms) * time.Millisecond), true
}

func encode(alphabet string, v int64, n int) string {
	b := make([]byte, n)
	base := int64(len(alphabet))
	for i := n - 1; i >= 0; i-- {
		b[i] = alphabet[v%base]
		v /= base
	}
	return string(b)
}

// random draws n characters uniformly: bytes past the last whole multiple of the alphabet are redrawn.
func random(alphabet string, n int) string {
	limit := byte(256 - 256%len(alphabet))
	out := make([]byte, 0, n)
	buf := make([]byte, 2*n)
	for len(out) < n {
		_, _ = rand.Read(buf)
		for _, c := range buf {
			if c < limit && len(out) < n {
				out = append(out, alphabet[int(c)%len(alphabet)])
			}
		}
	}
	return string(out)
}

func only(alphabet, s string) bool {
	for _, c := range []byte(s) {
		if strings.IndexByte(alphabet, c) < 0 {
			return false
		}
	}
	return true
}
