package usercreds

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

const testUser = "0b9e6a51-4c1d-4f6e-9d61-2c7f3a9b1e10"

func TestModuleKeys(t *testing.T) {
	ctx := context.Background()
	set := func(k, v string) func(map[string][]byte) error {
		return func(m map[string][]byte) error { m[k] = []byte(v); return nil }
	}
	drop := func(k string) func(map[string][]byte) error {
		return func(m map[string][]byte) error { delete(m, k); return nil }
	}
	for _, tc := range []struct {
		name    string
		prefix  string
		core    bool // the person holds a core key beside the module's
		run     func(m ModuleKeys) error
		wantErr error
		check   func(t *testing.T, secret *corev1.Secret, module map[string][]byte)
	}{
		{name: "a first write creates the Secret labelled with the user id, beside core's keys", prefix: "example-", core: true,
			run: func(m ModuleKeys) error { return m.Mutate(ctx, testUser, set("example-a", "1")) },
			check: func(t *testing.T, secret *corev1.Secret, module map[string][]byte) {
				if string(secret.Data["example-a"]) != "1" || len(secret.Data[OpenRouterAPIKeyEnvKey]) == 0 ||
					secret.Labels[LabelUserID] != testUser {
					t.Fatalf("secret %v labels %v", secret.Data, secret.Labels)
				}
				if len(module) != 1 || string(module["example-a"]) != "1" {
					t.Fatalf("ByUser = %v, want only the module's key", module)
				}
			}},
		{name: "a key outside the prefix is refused", prefix: "example-",
			run:     func(m ModuleKeys) error { return m.Mutate(ctx, testUser, set("notes-a", "1")) },
			wantErr: moduleapi.ErrCredentialKey},
		{name: "a core key is refused under a prefix that covers it", prefix: "OPENROUTER_", core: true,
			run:     func(m ModuleKeys) error { return m.Mutate(ctx, testUser, set(OpenRouterAPIKeyEnvKey, "x")) },
			wantErr: moduleapi.ErrCredentialKey},
		{name: "by Secret names the person a managed Secret is labelled for, only the module's keys", prefix: "example-", core: true,
			run: func(m ModuleKeys) error {
				if err := m.Mutate(ctx, testUser, set("example-a", "1")); err != nil {
					return err
				}
				if id, keys, ok, err := m.BySecret(ctx, SecretName(testUser)); err != nil || !ok ||
					id != testUser || len(keys) != 1 || string(keys["example-a"]) != "1" {
					return fmt.Errorf("BySecret = %q %v %v %v", id, keys, ok, err)
				}
				unmanaged := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: SecretName("user-2"), Namespace: m.s.namespace},
					Data: map[string][]byte{"example-a": []byte("x")}}
				relabelled := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: SecretName("user-4"), Namespace: m.s.namespace,
					Labels: map[string]string{LabelManagedBy: ManagedByGateway, LabelUserID: "user-5"}},
					Data: map[string][]byte{"example-a": []byte("x")}}
				for _, sec := range []*corev1.Secret{unmanaged, relabelled} {
					if err := m.s.k8s.Create(ctx, sec); err != nil {
						return err
					}
				}
				for _, name := range []string{SharedSecretName, unmanaged.Name, relabelled.Name, SecretName("user-3")} {
					if _, keys, ok, err := m.BySecret(ctx, name); err != nil || ok || keys != nil {
						return fmt.Errorf("BySecret(%s) = %v %v %v, want refused", name, keys, ok, err)
					}
				}
				if keys, err := m.ByUser(ctx, "user-5"); err != nil || len(keys) != 0 {
					return fmt.Errorf("ByUser read a Secret named for someone else: %v %v", keys, err)
				}
				return nil
			}},
		{name: "removing from no Secret creates none", prefix: "example-",
			run: func(m ModuleKeys) error { return m.Mutate(ctx, testUser, drop("example-a")) },
			check: func(t *testing.T, secret *corev1.Secret, _ map[string][]byte) {
				if secret.Data != nil {
					t.Fatalf("created %v", secret.Data)
				}
			}},
		{name: "removing the last key deletes a Secret left empty", prefix: "example-",
			run: func(m ModuleKeys) error {
				if err := m.Mutate(ctx, testUser, set("example-a", "1")); err != nil {
					return err
				}
				return m.Mutate(ctx, testUser, drop("example-a"))
			},
			check: func(t *testing.T, secret *corev1.Secret, _ map[string][]byte) {
				if secret.Data != nil {
					t.Fatalf("left %v", secret.Data)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t)
			if tc.core {
				if err := s.Set(ctx, testUser, KindOpenRouter, testORKey); err != nil {
					t.Fatal(err)
				}
			}
			m := s.ModuleKeys(tc.prefix)
			if err := tc.run(m); !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if tc.check == nil {
				return
			}
			var secret corev1.Secret
			err := s.k8s.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: SecretName(testUser)}, &secret)
			if err != nil && !kerrors.IsNotFound(err) {
				t.Fatal(err)
			}
			module, err := m.ByUser(ctx, testUser)
			if err != nil {
				t.Fatal(err)
			}
			tc.check(t, &secret, module)
		})
	}
}

func TestModuleKeysLegacyAndSerialization(t *testing.T) {
	ctx := context.Background()
	var lockCalls atomic.Int32
	s := newStore(t).WithLock(func(ctx context.Context, _ string, fn func(context.Context) error) error {
		lockCalls.Add(1)
		return fn(ctx)
	})
	if err := s.Set(ctx, testUser, KindOpenRouter, testORKey); err != nil {
		t.Fatal(err)
	}
	var sec corev1.Secret
	if err := s.k8s.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: SecretName(testUser)}, &sec); err != nil {
		t.Fatal(err)
	}
	sec.Data["GITHUB_TOKEN"] = []byte("ghu_legacy")
	if err := s.k8s.Update(ctx, &sec); err != nil {
		t.Fatal(err)
	}

	// Only the module granted the legacy key sees it; another module does not.
	other := s.ModuleKeys("gitlab-")
	if got, err := other.ByUser(ctx, testUser); err != nil || len(got) != 0 {
		t.Fatalf("other module saw legacy key: %v (%v)", got, err)
	}
	gh := s.ModuleKeys("github-").WithLegacyKeys("GITHUB_TOKEN", OpenRouterAPIKeyEnvKey)
	got, err := gh.ByUser(ctx, testUser)
	if err != nil || string(got["GITHUB_TOKEN"]) != "ghu_legacy" {
		t.Fatalf("ByUser = %v (%v); want legacy GITHUB_TOKEN", got, err)
	}
	// Core keys passed to WithLegacyKeys are ignored.
	if err := gh.Mutate(ctx, testUser, func(m map[string][]byte) error {
		m[OpenRouterAPIKeyEnvKey] = []byte("nope")
		return nil
	}); !errors.Is(err, moduleapi.ErrCredentialKey) {
		t.Fatalf("core key via WithLegacyKeys err = %v; want ErrCredentialKey", err)
	}

	// Concurrent mutations serialize through the per-key mutex and WithLock.
	var inFlight, maxConcurrent atomic.Int32
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			_ = gh.Mutate(ctx, testUser, func(m map[string][]byte) error {
				cur := inFlight.Add(1)
				for {
					prev := maxConcurrent.Load()
					if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(5 * time.Millisecond)
				delete(m, "GITHUB_TOKEN")
				m["github-token"] = []byte("ghu_migrated")
				inFlight.Add(-1)
				return nil
			})
		})
	}
	wg.Wait()
	if maxConcurrent.Load() != 1 {
		t.Fatalf("max concurrent mutations = %d; want 1", maxConcurrent.Load())
	}
	if lockCalls.Load() < 6 {
		t.Fatalf("lockCalls = %d; want >= 6", lockCalls.Load())
	}
	migrated, err := gh.ByUser(ctx, testUser)
	if err != nil || string(migrated["github-token"]) != "ghu_migrated" || migrated["GITHUB_TOKEN"] != nil {
		t.Fatalf("after migration: %v (%v)", migrated, err)
	}
}
