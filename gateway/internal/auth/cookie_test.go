package auth

import (
	"strings"
	"testing"
)

// key32 is a fixed 32-byte AES-256 key for tests.
var key32 = []byte("0123456789abcdef0123456789abcdef")

func TestCookieCrypto(t *testing.T) {
	want := &User{Sub: "abc-123", Email: "riley@example.com", Name: "Riley"}
	enc, err := encrypt(key32, want)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if strings.Contains(enc, want.Email) {
		t.Fatalf("ciphertext leaks plaintext email: %q", enc)
	}
	var got User
	if err := decrypt(key32, enc, &got); err != nil || got != *want {
		t.Fatalf("round-trip = %+v, %v; want %+v", got, err, *want)
	}
	// A fixed nonce would leak equality of plaintexts.
	if again, _ := encrypt(key32, want); again == enc {
		t.Fatal("two encryptions produced identical ciphertext — nonce not random")
	}

	tampered := []byte(enc)
	if mid := len(tampered) / 2; tampered[mid] == 'A' {
		tampered[mid] = 'B'
	} else {
		tampered[mid] = 'A'
	}
	for name, tc := range map[string]struct {
		key []byte
		enc string
	}{
		"tampered ciphertext":    {key32, string(tampered)},
		"wrong key":              {[]byte("FEDCBA9876543210FEDCBA9876543210"), enc},
		"shorter than the nonce": {key32, "AAAA"},
	} {
		if err := decrypt(tc.key, tc.enc, &got); err == nil {
			t.Errorf("%s: decrypt accepted it", name)
		}
	}
}
