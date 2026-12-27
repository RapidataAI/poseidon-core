package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agentapi"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/extpoints"
	"github.com/RapidataAI/poseidon-core/gateway/internal/prlink"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/vcsbus"
)

const (
	workloadSecretManagedByLabel = "poseidon.codes/managed-by"
	workloadSecretManagedByValue = "vcs-workload-tokens"
)

func isManagedWorkloadSecret(labels map[string]string) bool {
	return labels[workloadSecretManagedByLabel] == workloadSecretManagedByValue
}

// vcsDeps is what core's reactions to version-control events are built from.
type vcsDeps struct {
	chatStore         *chatstore.Store
	channels          *extpoints.Channels
	router            *vessel.Router
	sessionBaseDomain string
	streamSvc         prlink.Deliverer
	vcs               *vcsbus.Bus
	settled           prlink.SettledLines
	hints             moduleapi.PRHintsFunc
}

func subscribeCoreVCS(d vcsDeps) {
	prlink.SubscribeCore(prlink.Core{
		Bus: d.vcs, Router: d.router, SessionBaseDomain: d.sessionBaseDomain,
		Stream: d.streamSvc, Channels: d.channels, ChatStore: d.chatStore, ChatKey: agentapi.ChatSourceKey,
		Settled: d.settled, Hints: d.hints,
	})
}

// vcsProvider is core's side of moduleapi.VCSProvider: PR tracking, summon and workload secrets.
type vcsProvider struct {
	d                 vcsDeps
	users             moduleapi.Users
	allowedNamespaces []string
	k8s               client.Client
	namespace         string
}

func (p vcsProvider) Summon(ctx context.Context, provider, prompt, ownerID string) (string, error) {
	found, err := p.users.ByID(ctx, []string{ownerID})
	if err != nil {
		return "", err
	}
	u, ok := found[ownerID]
	if !ok {
		return "", fmt.Errorf("vcs: summon for unknown person %q", ownerID)
	}
	owner := moduleapi.Person{ID: u.ID, Email: u.Email, Name: u.Name}
	v, err := p.d.router.CreateForVCS(ctx, provider, prompt, owner)
	if err != nil {
		return "", err
	}
	if err := p.d.chatStore.OpenVesselChat(ctx, v.Name, owner, prompt); err != nil {
		slog.WarnContext(ctx, "summon: open the vessel's chat failed", "vessel", v.Name, "err", err)
	}
	return v.Name, nil
}

func (p vcsProvider) LinkSpawned(ctx context.Context, provider, vesselName, repo string, number int, url string) error {
	return prlink.LinkSpawned(ctx, p.d.router, provider, vesselName, repo, number, url)
}

func (p vcsProvider) TrackedPRs(ctx context.Context, q moduleapi.TrackedPRQuery) ([]moduleapi.TrackedPR, error) {
	return prlink.Tracked(ctx, p.d.router, q)
}

func (p vcsProvider) Alert(ctx context.Context, a moduleapi.PRAlert) error {
	return agentapi.AlertPRProblem(p.d.router, p.d.channels, p.d.chatStore, p.d.hints)(ctx, a)
}

func (p vcsProvider) HearsCheckSuites() bool      { return p.d.vcs.HearsCheckSuites() }
func (p vcsProvider) HearsPipelines() bool        { return p.d.vcs.HearsPipelines() }
func (p vcsProvider) AllowedNamespaces() []string { return slices.Clone(p.allowedNamespaces) }
func (p vcsProvider) PrimaryNamespace() string {
	if len(p.allowedNamespaces) == 0 {
		return ""
	}
	return p.allowedNamespaces[0]
}

func (p vcsProvider) secretClient() (client.Client, string) {
	k8s, ns := p.k8s, strings.TrimSpace(p.namespace)
	if k8s == nil && p.d.router != nil {
		k8s = p.d.router.K8s
	}
	if ns == "" && p.d.router != nil {
		ns = strings.TrimSpace(p.d.router.Namespace)
	}
	return k8s, ns
}

func (p vcsProvider) PublishWorkloadSecret(
	ctx context.Context, name string, owner *metav1.OwnerReference, data map[string][]byte,
) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("vcs: workload secret name is required")
	}
	k8s, ns := p.secretClient()
	if k8s == nil || ns == "" {
		return errors.New("vcs: sessions kubernetes client is not configured")
	}
	cloned := make(map[string][]byte, len(data))
	for k, v := range data {
		cloned[k] = slices.Clone(v)
	}
	return retry.OnError(retry.DefaultRetry, func(err error) bool {
		return kerrors.IsConflict(err) || kerrors.IsAlreadyExists(err)
	}, func() error {
		var existing corev1.Secret
		err := k8s.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &existing)
		if kerrors.IsNotFound(err) {
			sec := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      name,
					Namespace: ns,
					Labels:    map[string]string{workloadSecretManagedByLabel: workloadSecretManagedByValue},
				},
				Type: corev1.SecretTypeOpaque,
				Data: cloned,
			}
			if owner != nil {
				sec.OwnerReferences = []metav1.OwnerReference{*owner}
			}
			return k8s.Create(ctx, sec)
		}
		if err != nil {
			return err
		}
		if !isManagedWorkloadSecret(existing.Labels) {
			return fmt.Errorf("vcs: refusing to overwrite unmanaged secret %s/%s", ns, name)
		}
		existing.Data = cloned
		if owner != nil {
			existing.OwnerReferences = []metav1.OwnerReference{*owner}
		}
		return k8s.Update(ctx, &existing)
	})
}

func (p vcsProvider) DeleteWorkloadSecret(ctx context.Context, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("vcs: workload secret name is required")
	}
	k8s, ns := p.secretClient()
	if k8s == nil || ns == "" {
		return errors.New("vcs: sessions kubernetes client is not configured")
	}
	var existing corev1.Secret
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &existing); err != nil {
		if kerrors.IsNotFound(err) {
			return nil
		}
		return err
	}
	if !isManagedWorkloadSecret(existing.Labels) {
		return fmt.Errorf("vcs: refusing to delete unmanaged secret %s/%s", ns, name)
	}
	var opts []client.DeleteOption
	if existing.ResourceVersion != "" {
		opts = append(opts, client.Preconditions{ResourceVersion: &existing.ResourceVersion})
	}
	if err := k8s.Delete(ctx, &existing, opts...); err != nil && !kerrors.IsNotFound(err) {
		return err
	}
	return nil
}
