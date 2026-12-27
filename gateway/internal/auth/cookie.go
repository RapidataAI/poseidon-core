package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	// stateCookiePrefix namespaces the short-lived OIDC flow-state cookies.
	// Each login attempt gets its OWN cookie (prefix + a random flow id, with
	// the same id carried in the `state` parameter), so two tabs — or a reload
	// racing an earlier attempt — cannot overwrite each other's flow and strand
	// both at the callback with a state mismatch.
	stateCookiePrefix = scriptProofPrefix + "poseidon_state_"

	// stateCookieMaxAge is the lifetime of the state cookie (5 minutes).
	stateCookieMaxAge = 5 * time.Minute
)

// flowState holds the OIDC authorization flow parameters stored in the state cookie.
type flowState struct {
	State        string `json:"state"`
	Nonce        string `json:"nonce"`
	CodeVerifier string `json:"code_verifier"`
	RedirectTo   string `json:"redirect_to,omitempty"`
}

// encrypt serializes data to JSON and encrypts it with AES-256-GCM.
func encrypt(key []byte, data any) (string, error) {
	plaintext, err := json.Marshal(data)
	if err != nil {
		return "", fmt.Errorf("marshaling data: %w", err)
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("creating cipher: %w", err)
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("creating GCM: %w", err)
	}

	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("generating nonce: %w", err)
	}

	ciphertext := gcm.Seal(nonce, nonce, plaintext, nil)
	return base64.URLEncoding.EncodeToString(ciphertext), nil
}

// decrypt decodes and decrypts AES-256-GCM data, then deserializes from JSON.
func decrypt(key []byte, encoded string, dest any) error {
	ciphertext, err := base64.URLEncoding.DecodeString(encoded)
	if err != nil {
		return fmt.Errorf("decoding base64: %w", err)
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return fmt.Errorf("creating cipher: %w", err)
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return fmt.Errorf("creating GCM: %w", err)
	}

	nonceSize := gcm.NonceSize()
	if len(ciphertext) < nonceSize {
		return fmt.Errorf("ciphertext too short")
	}

	nonce, ciphertext := ciphertext[:nonceSize], ciphertext[nonceSize:]
	plaintext, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return fmt.Errorf("decrypting: %w", err)
	}

	return json.Unmarshal(plaintext, dest)
}

// stateCookieName is the cookie holding the flow with this id.
func stateCookieName(flowID string) string {
	return stateCookiePrefix + flowID
}

// setStateCookie sets the encrypted OIDC flow state cookie for one flow id.
func setStateCookie(w http.ResponseWriter, key []byte, flowID string, state *flowState) error {
	value, err := encrypt(key, state)
	if err != nil {
		return fmt.Errorf("encrypting state: %w", err)
	}

	http.SetCookie(w, &http.Cookie{
		Name:     stateCookieName(flowID),
		Value:    value,
		Path:     "/",
		MaxAge:   int(stateCookieMaxAge.Seconds()),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
	return nil
}

// readStateCookie reads and decrypts the flow state cookie for one flow id.
func readStateCookie(r *http.Request, key []byte, flowID string) (*flowState, error) {
	cookie, err := r.Cookie(stateCookieName(flowID))
	if err != nil {
		return nil, fmt.Errorf("reading state cookie: %w", err)
	}

	var state flowState
	if err := decrypt(key, cookie.Value, &state); err != nil {
		return nil, fmt.Errorf("decrypting state cookie: %w", err)
	}

	return &state, nil
}

// clearStateCookies removes every flow-state cookie the request carries — the
// one that just completed plus any abandoned siblings. Sweeping them all is
// what keeps per-flow cookies from accumulating on a user who opened the login
// page a dozen times; the 5-minute MaxAge is only the backstop.
func clearStateCookies(w http.ResponseWriter, r *http.Request) {
	for _, c := range r.Cookies() {
		if strings.HasPrefix(c.Name, stateCookiePrefix) {
			clearStateCookie(w, c.Name)
		}
	}
}

func clearStateCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}
