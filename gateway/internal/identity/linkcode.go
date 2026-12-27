package identity

import (
	"crypto/rand"
	"crypto/sha256"
	"math/big"
	"strings"
	"time"
)

// LinkCodeTTL is how long a drawn link code can be redeemed.
const LinkCodeTTL = 10 * time.Minute

const (
	linkCodeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
	linkCodeLen      = 8
	linkCodesKept    = 3
)

func randomLinkCode() (string, error) {
	var b strings.Builder
	max := big.NewInt(int64(len(linkCodeAlphabet)))
	for range linkCodeLen {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		b.WriteByte(linkCodeAlphabet[n.Int64()])
	}
	return b.String(), nil
}

// NormalizeLinkCode is code as drawn: upper-cased, without the spaces or dashes a person may type.
func NormalizeLinkCode(code string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' {
			return -1
		}
		return r
	}, strings.ToUpper(strings.TrimSpace(code)))
}

func hashLinkCode(code string) []byte {
	sum := sha256.Sum256([]byte(NormalizeLinkCode(code)))
	return sum[:]
}
