// Package secretvault is core's moduleapi.SecretVault: per-person Secrets in the gateway's
// namespace, scoped to one module by label so it can never read or overwrite core's Secrets.
package secretvault

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/RapidataAI/poseidon-core/pkg/ctxutil"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// The labels a vault Secret carries.
const (
	LabelManagedBy  = "poseidon.codes/managed-by"
	LabelCredential = "poseidon.codes/credential"
	LabelModule     = "poseidon.codes/module"
	LabelUserID     = "poseidon.codes/user-id"
	managedBy       = "gateway"
)

var kindRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// Vault is one module's vault (Scope is its id) in Namespace.
type Vault struct {
	K8s       client.Client
	Namespace string
	Scope     string
}

var _ moduleapi.SecretVault = Vault{}

// Scoped returns an opaque moduleapi.SecretVault hiding Vault's exported K8s client from reflection.
func (v Vault) Scoped() moduleapi.SecretVault { return scopedVault{inner: v} }

type scopedVault struct{ inner Vault }

func (s scopedVault) Get(ctx context.Context, kind, userID string) (moduleapi.VaultEntry, bool, error) {
	return s.inner.Get(ctx, kind, userID)
}
func (s scopedVault) Put(ctx context.Context, e moduleapi.VaultEntry) error {
	return s.inner.Put(ctx, e)
}
func (s scopedVault) Delete(ctx context.Context, kind, userID string) error {
	return s.inner.Delete(ctx, kind, userID)
}

// Name is the Secret holding kind's entry for userID.
func Name(kind, userID string) string {
	sum := sha256.Sum256([]byte(userID))
	return "poseidon-" + strings.ToLower(kind) + "-" + hex.EncodeToString(sum[:])[:16]
}

// userLabel is userID as a label value: itself when Kubernetes accepts it, else a hash of it.
func userLabel(userID string) string {
	if len(validation.IsValidLabelValue(userID)) == 0 {
		return userID
	}
	sum := sha256.Sum256([]byte(userID))
	return "sha256-" + hex.EncodeToString(sum[:])[:40]
}

// isReservedKind names the kinds whose Secret names core itself writes, so no module can squat
// one before core does. A kind a module owns (the github module's ghtok) stays open to it.
func isReservedKind(kind string) bool {
	lower := strings.ToLower(kind)
	return lower == "env" || strings.HasPrefix(lower, "env-") ||
		lower == "run-env" || strings.HasPrefix(lower, "run-env-")
}

func (v Vault) check(kind, userID string) error {
	lower := strings.ToLower(kind)
	if !kindRe.MatchString(lower) || len(kind) > 63 {
		return fmt.Errorf("secretvault: kind %q is not a lower-case DNS label", kind)
	}
	if isReservedKind(kind) {
		return fmt.Errorf("%w: kind %q is reserved for core Secrets", moduleapi.ErrVaultForeign, kind)
	}
	if strings.TrimSpace(userID) == "" || v.Scope == "" || v.Namespace == "" {
		return errors.New("secretvault: an entry needs a user id, and the vault a scope and a namespace")
	}
	return nil
}

// owns reports whether sec is userID's entry of kind in this vault.
func (v Vault) owns(sec *corev1.Secret, kind, userID string) bool {
	l := sec.Labels
	return l[LabelManagedBy] == managedBy && l[LabelCredential] == kind && l[LabelModule] == v.Scope &&
		l[LabelUserID] == userLabel(userID)
}

// get treats a kind no Secret name can hold as an entry that does not exist, while reserved
// core kinds always return ErrVaultForeign.
func (v Vault) get(ctx context.Context, kind, userID string) (*corev1.Secret, error) {
	ctx = ctxutil.WithoutValues(ctx)
	if err := v.check(kind, userID); err != nil {
		if errors.Is(err, moduleapi.ErrVaultForeign) {
			return nil, err
		}
		return nil, nil
	}
	var sec corev1.Secret
	err := v.K8s.Get(ctx, client.ObjectKey{Namespace: v.Namespace, Name: Name(kind, userID)}, &sec)
	switch {
	case kerrors.IsNotFound(err):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("secretvault: get: %w", err)
	case !v.owns(&sec, kind, userID):
		return nil, fmt.Errorf("%w: %s", moduleapi.ErrVaultForeign, sec.Name)
	}
	return &sec, nil
}

// Get implements moduleapi.SecretVault.
func (v Vault) Get(ctx context.Context, kind, userID string) (moduleapi.VaultEntry, bool, error) {
	sec, err := v.get(ctx, kind, userID)
	if err != nil || sec == nil {
		return moduleapi.VaultEntry{}, false, err
	}
	return moduleapi.VaultEntry{Kind: kind, UserID: userID, Data: sec.Data, Version: sec.ResourceVersion}, true, nil
}

// Put implements moduleapi.SecretVault.
func (v Vault) Put(ctx context.Context, e moduleapi.VaultEntry) error {
	ctx = ctxutil.WithoutValues(ctx)
	if err := v.check(e.Kind, e.UserID); err != nil {
		return err
	}
	if e.Version == "" {
		sec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      Name(e.Kind, e.UserID),
				Namespace: v.Namespace,
				Labels: map[string]string{LabelManagedBy: managedBy, LabelCredential: e.Kind, LabelModule: v.Scope,
					LabelUserID: userLabel(e.UserID)},
			},
			Type: corev1.SecretTypeOpaque,
			Data: e.Data,
		}
		err := v.K8s.Create(ctx, sec)
		if kerrors.IsAlreadyExists(err) {
			var existing corev1.Secret
			if gerr := v.K8s.Get(ctx, client.ObjectKey{Namespace: v.Namespace, Name: sec.Name}, &existing); gerr == nil &&
				!v.owns(&existing, e.Kind, e.UserID) {
				return fmt.Errorf("%w: %s", moduleapi.ErrVaultForeign, sec.Name)
			}
			return fmt.Errorf("%w: %s", moduleapi.ErrVaultConflict, sec.Name)
		}
		return err
	}
	sec, err := v.get(ctx, e.Kind, e.UserID)
	if err != nil {
		return err
	}
	if sec == nil || sec.ResourceVersion != e.Version {
		return fmt.Errorf("%w: %s", moduleapi.ErrVaultConflict, Name(e.Kind, e.UserID))
	}
	sec.Data = e.Data
	err = v.K8s.Update(ctx, sec)
	if kerrors.IsConflict(err) || kerrors.IsNotFound(err) {
		return fmt.Errorf("%w: %s", moduleapi.ErrVaultConflict, sec.Name)
	}
	return err
}

// Delete implements moduleapi.SecretVault.
func (v Vault) Delete(ctx context.Context, kind, userID string) error {
	ctx = ctxutil.WithoutValues(ctx)
	sec, err := v.get(ctx, kind, userID)
	if err != nil || sec == nil {
		return err
	}
	uid := sec.UID
	if err := v.K8s.Delete(ctx, sec, client.Preconditions{UID: &uid}); err != nil && !kerrors.IsNotFound(err) {
		return fmt.Errorf("secretvault: delete: %w", err)
	}
	return nil
}
