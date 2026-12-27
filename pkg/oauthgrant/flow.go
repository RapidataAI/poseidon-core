package oauthgrant

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"
)

const flowTTLSeconds = 600

var (
	fallbackKeyOnce sync.Once
	fallbackKey     [32]byte
)

// Flow carries one connect flow between its two legs in a cookie. The cookie holds the PKCE
// verifier sealed with AES-256-GCM, HttpOnly and scoped to Path; SameSite=Lax rides the redirect back.
type Flow struct {
	Cookie string
	// Path covers the callback, e.g. "/auth/mcp".
	Path string
	// Key is a 32-byte AES-256-GCM key sealing the cookie across replicas.
	Key []byte
	now func() time.Time
}

// Pending is a flow between its legs. Key names what is being connected (a server id).
type Pending struct {
	Key      string `json:"i"`
	State    string `json:"s"`
	Verifier string `json:"v"`
	ClientID string `json:"c"`
	Sub      string `json:"u"`
	// Return is the dashboard path the person connected from, checked same-origin by the caller.
	Return string `json:"r,omitempty"`
	Exp    int64  `json:"e"`
}

// ErrFlow is a callback that does not continue a flow the same person started.
var ErrFlow = errors.New("oauthgrant: no matching connect flow")

func (f Flow) clock() time.Time {
	if f.now != nil {
		return f.now()
	}
	return time.Now()
}

func (f Flow) aead() (cipher.AEAD, error) {
	var key []byte
	switch {
	case len(f.Key) == 32:
		key = f.Key
	case len(f.Key) > 0:
		sum := sha256.Sum256(f.Key)
		key = sum[:]
	default:
		fallbackKeyOnce.Do(func() {
			if _, err := rand.Read(fallbackKey[:]); err != nil {
				panic("oauthgrant: random key: " + err.Error())
			}
		})
		key = fallbackKey[:]
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

// Begin parks a new flow for key, client and the signed-in sub, and returns it to build the authorize URL.
func (f Flow) Begin(w http.ResponseWriter, key, clientID, sub, ret string) (Pending, error) {
	verifier, err := NewVerifier()
	if err != nil {
		return Pending{}, err
	}
	state := make([]byte, 16)
	if _, err := rand.Read(state); err != nil {
		return Pending{}, err
	}
	gcm, err := f.aead()
	if err != nil {
		return Pending{}, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return Pending{}, err
	}
	p := Pending{
		Key:      key,
		State:    hex.EncodeToString(state),
		Verifier: verifier,
		ClientID: clientID,
		Sub:      sub,
		Return:   ret,
		Exp:      f.clock().Add(flowTTLSeconds * time.Second).Unix(),
	}
	raw, _ := json.Marshal(p)
	sealed := gcm.Seal(nonce, nonce, raw, []byte(f.Cookie))
	http.SetCookie(w, &http.Cookie{
		Name: f.Cookie, Value: base64.RawURLEncoding.EncodeToString(sealed), Path: f.Path,
		MaxAge: flowTTLSeconds, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	})
	return p, nil
}

// Finish clears the cookie and returns the flow r's state continues for sub. The flow comes back
// with ErrFlow too, so a caller can name its Key in what it logs.
func (f Flow) Finish(w http.ResponseWriter, r *http.Request, sub string) (Pending, error) {
	http.SetCookie(w, &http.Cookie{Name: f.Cookie, Path: f.Path, MaxAge: -1, HttpOnly: true, Secure: true})
	var matches []*http.Cookie
	for _, ck := range r.Cookies() {
		if ck.Name == f.Cookie {
			matches = append(matches, ck)
		}
	}
	if len(matches) != 1 {
		return Pending{}, ErrFlow
	}
	gcm, err := f.aead()
	if err != nil {
		return Pending{}, ErrFlow
	}
	ct, err := base64.RawURLEncoding.DecodeString(matches[0].Value)
	if err != nil || len(ct) < gcm.NonceSize() {
		return Pending{}, ErrFlow
	}
	ns := gcm.NonceSize()
	plain, err := gcm.Open(nil, ct[:ns], ct[ns:], []byte(f.Cookie))
	if err != nil {
		return Pending{}, ErrFlow
	}
	var p Pending
	if err := json.Unmarshal(plain, &p); err != nil {
		return Pending{}, ErrFlow
	}
	if p.Exp == 0 || f.clock().Unix() > p.Exp || p.State == "" || sub == "" || p.Sub != sub ||
		subtle.ConstantTimeCompare([]byte(p.State), []byte(r.URL.Query().Get("state"))) != 1 {
		return p, ErrFlow
	}
	return p, nil
}
