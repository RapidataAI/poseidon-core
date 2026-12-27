package operator

import (
	"context"
	"encoding/json"
	"maps"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/modules/claude/claudecred"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
)

// userSecret builds a per-user credential Secret holding a pool of the given
// entries, with the bytes each entry claims.
func userSecret(t *testing.T, name string, tokens ...claudecred.Token) *corev1.Secret {
	t.Helper()
	data := map[string][]byte{}
	if len(tokens) > 0 {
		raw, err := json.Marshal(tokens)
		if err != nil {
			t.Fatal(err)
		}
		data[claudecred.PoolKey] = raw
		for _, tok := range tokens {
			data[tok.DataKey()] = []byte("sk-ant-oat-" + tok.ID)
		}
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "poseidon"},
		Data:       data,
	}
}

func vesselPinning(name, secretName, dataKey string) *poseidonv1alpha1.Vessel {
	return &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "poseidon"},
		Spec: poseidonv1alpha1.VesselSpec{
			CredentialRefs: []poseidonv1alpha1.CredentialRef{
				{SecretRef: "poseidon-credentials"},
				{SecretRef: secretName, EnvMapping: map[string]string{dataKey: claudecred.OAuthEnvKey}},
			},
		},
	}
}

// Only a dangling pin (its token deleted while asleep) moves, onto the default: moving a live
// pin would switch a session's Claude account mid-conversation.
func TestRepairClaudeCredentialRef(t *testing.T) {
	const secretName = "user-claude-abc123"
	pinned := claudecred.Token{ID: "pinned", Mode: claudecred.ModeOAuth}
	other := claudecred.Token{ID: "other", Mode: claudecred.ModeOAuth}
	def := claudecred.Token{ID: "def", Default: true, Mode: claudecred.ModeOAuth}
	sharedOnly := &poseidonv1alpha1.Vessel{
		ObjectMeta: metav1.ObjectMeta{Name: "session-1", Namespace: "poseidon"},
		Spec: poseidonv1alpha1.VesselSpec{
			CredentialRefs: []poseidonv1alpha1.CredentialRef{{SecretRef: "poseidon-credentials"}},
		},
	}
	for _, tc := range []struct {
		name         string
		secret       *corev1.Secret
		vessel       *poseidonv1alpha1.Vessel
		wantRepaired bool
		wantMapping  map[string]string
	}{
		{"dangling pin falls back to the default", userSecret(t, secretName, other, def),
			vesselPinning("session-1", secretName, claudecred.TokenKeyPrefix+"gone"),
			true, map[string]string{def.DataKey(): claudecred.OAuthEnvKey}},
		{"live pin is left alone", userSecret(t, secretName, pinned, def),
			vesselPinning("session-1", secretName, pinned.DataKey()), false, map[string]string{pinned.DataKey(): claudecred.OAuthEnvKey}},
		{"no token keeps the failing ref visible", userSecret(t, secretName), vesselPinning("session-1", secretName, claudecred.OAuthEnvKey),
			false, map[string]string{claudecred.OAuthEnvKey: claudecred.OAuthEnvKey}},
		{"shared bundle only has nothing to repair", nil, sharedOnly, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := k8stest.NewBuilder(tc.vessel)
			if tc.secret != nil {
				b = b.WithObjects(tc.secret)
			}
			fc := b.Build()
			repaired, err := RepairCredentialRef(context.Background(), fc, tc.vessel)
			if err != nil || repaired != tc.wantRepaired {
				t.Fatalf("repair = (%v, %v), want (%v, nil)", repaired, err, tc.wantRepaired)
			}
			if tc.wantMapping == nil {
				return
			}
			// The repair must be persisted: the next reconcile re-reads the spec from the server.
			var stored poseidonv1alpha1.Vessel
			if err := fc.Get(context.Background(), client.ObjectKey{Namespace: "poseidon", Name: "session-1"}, &stored); err != nil {
				t.Fatal(err)
			}
			for _, v := range []*poseidonv1alpha1.Vessel{tc.vessel, &stored} {
				if len(v.Spec.CredentialRefs) != 2 || !maps.Equal(v.Spec.CredentialRefs[1].EnvMapping, tc.wantMapping) {
					t.Fatalf("credential refs = %+v, want mapping %v", v.Spec.CredentialRefs, tc.wantMapping)
				}
			}
		})
	}
}
