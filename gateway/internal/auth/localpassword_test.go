package auth

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
)

func TestLoadOrCreateLocalPassword(t *testing.T) {
	stored := func(password string) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: LocalPasswordSecret, Namespace: "gw"},
			Data:       map[string][]byte{LocalPasswordKey: []byte(password)},
		}
	}
	// Another replica creates its Secret between this one's Get and Create.
	raced := interceptor.Funcs{Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
		if err := c.Create(ctx, stored("winner")); err != nil {
			return err
		}
		return c.Create(ctx, obj, opts...)
	}}
	for _, tc := range []struct {
		name      string
		existing  []client.Object
		intercept *interceptor.Funcs
		want      string // "": a fresh password
		wantErr   string
	}{
		{name: "first boot generates and stores one"},
		{name: "later boots read the stored one", existing: []client.Object{stored("kept")}, want: "kept"},
		{name: "a replica losing the create race reads the winner's", intercept: &raced, want: "winner"},
		{name: "a Secret without the key fails", existing: []client.Object{stored("")}, wantErr: "has no " + LocalPasswordKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := k8stest.NewBuilder(tc.existing...)
			if tc.intercept != nil {
				b = b.WithInterceptorFuncs(*tc.intercept)
			}
			c := b.Build()
			got, err := LoadOrCreateLocalPassword(context.Background(), c, "gw")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.want != "" && got != tc.want {
				t.Fatalf("password = %q, want %q", got, tc.want)
			}
			again, err := LoadOrCreateLocalPassword(context.Background(), c, "gw")
			if err != nil || got == "" || again != got {
				t.Fatalf("password %q changed to %q on the next boot (err %v)", got, again, err)
			}
		})
	}
}
