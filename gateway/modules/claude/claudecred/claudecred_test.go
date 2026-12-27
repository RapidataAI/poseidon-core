package claudecred

import (
	"encoding/json"
	"strings"
	"testing"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// poolData builds a Secret's data map: a manifest plus the bytes each entry
// claims, which is the only combination TokensFromData reports as live.
func poolData(t *testing.T, tokens ...Token) map[string][]byte {
	t.Helper()
	raw, err := json.Marshal(tokens)
	if err != nil {
		t.Fatalf("marshal pool: %v", err)
	}
	data := map[string][]byte{PoolKey: raw}
	for _, tok := range tokens {
		data[tok.DataKey()] = []byte("sk-ant-oat-" + tok.ID)
	}
	return data
}

// A list reads with exactly one default: the flagged entry, else the first. A manifest with weights
// reads its first entry as the default; other claude-pool- keys never parse as entries.
func TestTokensFromDataDefault(t *testing.T) {
	legacy := map[string][]byte{
		PoolKey:                []byte(`[{"id":"aaa","weight":0,"mode":"oauth"},{"id":"bbb","weight":5,"mode":"api-key"}]`),
		TokenKeyPrefix + "aaa": []byte("sk-ant-oat-aaa"), TokenKeyPrefix + "bbb": []byte("sk-ant-api-bbb"),
		PoolKey + "-other": []byte(`[{"id":"ccc","mode":"oauth"}]`), TokenKeyPrefix + "ccc": []byte("sk-ant-oat-ccc"),
	}
	gone := poolData(t, Token{ID: "aaa"})
	delete(gone, TokenKeyPrefix+"aaa")
	cases := []struct {
		name string
		data map[string][]byte
		want []string // ids, the default first marked with *
	}{
		{"flagged entry is the default", poolData(t, Token{ID: "aaa"}, Token{ID: "bbb", Default: true}), []string{"aaa", "*bbb"}},
		{"no flag reads the first", poolData(t, Token{ID: "aaa"}, Token{ID: "bbb"}), []string{"*aaa", "bbb"}},
		{"two flags keep the first", poolData(t, Token{ID: "aaa", Default: true}, Token{ID: "bbb", Default: true}), []string{"*aaa", "bbb"}},
		{"legacy weights ignored, foreign pool keys skipped", legacy, []string{"*aaa", "bbb"}},
		// An unmountable entry must not be choosable either, or repair swaps one missing key for another.
		{"entry without bytes dropped", gone, nil},
	}
	for _, tc := range cases {
		var got []string
		for _, tok := range TokensFromData(tc.data) {
			id := tok.ID
			if tok.Default {
				id = "*" + id
			}
			got = append(got, id)
		}
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A live pin survives (moving would switch a running session's account); a pin whose bytes are
// gone, or a bare pre-pool key, falls back to the default entry.
func TestResolve(t *testing.T) {
	pool := func(tokens ...Token) map[string][]byte { return poolData(t, tokens...) }
	cases := []struct {
		name        string
		data        map[string][]byte
		pin         string
		wantKey     string
		wantRedrawn bool
		wantEnv     string
	}{
		{"live pin kept over the default", pool(Token{ID: "aaa", Mode: ModeOAuth}, Token{ID: "bbb", Default: true, Mode: ModeOAuth}),
			TokenKeyPrefix + "aaa", TokenKeyPrefix + "aaa", false, OAuthEnvKey},
		{"deleted pin falls back to the default, env follows the mode",
			pool(Token{ID: "aaa", Mode: ModeOAuth}, Token{ID: "bbb", Default: true, Mode: ModeAPIKey}),
			TokenKeyPrefix + "deleted", TokenKeyPrefix + "bbb", true, APIKeyEnvKey},
		{"bare pre-pool pin falls back", pool(Token{ID: "ccc", Mode: ModeOAuth}),
			OAuthEnvKey, TokenKeyPrefix + "ccc", true, OAuthEnvKey},
		{"bare pre-pool key without a manifest is no credential", map[string][]byte{OAuthEnvKey: []byte("sk-ant-oat-legacy")},
			OAuthEnvKey, "", false, ""},
		{"empty secret", nil, OAuthEnvKey, "", false, ""},
		{"no claude credential", map[string][]byte{"unrelated": []byte("x")}, "", "", false, ""},
	}
	for _, tc := range cases {
		got, redrawn, ok := Resolve(tc.data, tc.pin)
		if ok != (tc.wantKey != "") {
			t.Fatalf("%s: ok = %v", tc.name, ok)
		}
		if ok && (got.DataKey() != tc.wantKey || redrawn != tc.wantRedrawn || got.EnvKey() != tc.wantEnv) {
			t.Fatalf("%s: Resolve = %s (env %s) redrawn %v; want %s (env %s) redrawn %v",
				tc.name, got.DataKey(), got.EnvKey(), redrawn, tc.wantKey, tc.wantEnv, tc.wantRedrawn)
		}
	}
}

func TestPinnedKeyAndUserRefIndex(t *testing.T) {
	refs := []poseidonv1alpha1.CredentialRef{
		{SecretRef: "poseidon-credentials"},
		{SecretRef: "user-claude-abc", EnvMapping: map[string]string{TokenKeyPrefix + "xyz": OAuthEnvKey}},
	}
	if got := PinnedKey(refs); got != TokenKeyPrefix+"xyz" {
		t.Fatalf("PinnedKey = %q", got)
	}
	if got := UserRefIndex(refs); got != 1 {
		t.Fatalf("UserRefIndex = %d, want 1", got)
	}

	// A shared-bundle-only vessel pins nothing, and must not be reported as
	// carrying a per-user ref at index 0.
	shared := []poseidonv1alpha1.CredentialRef{{SecretRef: "poseidon-credentials"}}
	if got := PinnedKey(shared); got != "" {
		t.Fatalf("PinnedKey(shared) = %q, want empty", got)
	}
	if got := UserRefIndex(shared); got != -1 {
		t.Fatalf("UserRefIndex(shared) = %d, want -1", got)
	}
}
