package authz

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

const watchSyncTimeout = 2 * time.Minute

// Watch keeps holder's policy compiled from admins and the roles and bindings in namespace, recompiling on every
// change, until ctx ends. It returns once the first policy is stored, or an error when the informer cannot sync.
func Watch(ctx context.Context, cfg *rest.Config, scheme *runtime.Scheme, namespace string, c *Catalog, admins []string, holder *PolicyHolder) error {
	ca, err := cache.New(cfg, cache.Options{
		Scheme:                      scheme,
		DefaultNamespaces:           map[string]cache.Config{namespace: {}},
		DefaultTransform:            cache.TransformStripManagedFields(),
		ReaderFailOnMissingInformer: true,
	})
	if err != nil {
		return fmt.Errorf("authz: build role cache: %w", err)
	}
	var mu sync.Mutex
	synced := false
	recompile := func() {
		mu.Lock()
		defer mu.Unlock()
		if !synced {
			return
		}
		if err := compileInto(ctx, ca, namespace, c, admins, holder); err != nil {
			slog.ErrorContext(ctx, "authz: recompiling roles failed; keeping the last policy", "err", err)
		}
	}
	handler := toolscache.ResourceEventHandlerFuncs{
		AddFunc:    func(any) { recompile() },
		UpdateFunc: func(any, any) { recompile() },
		DeleteFunc: func(any) { recompile() },
	}
	for _, obj := range []client.Object{&v1alpha1.PoseidonRole{}, &v1alpha1.PoseidonRoleBinding{}} {
		inf, err := ca.GetInformer(ctx, obj)
		if err != nil {
			return fmt.Errorf("authz: start %T informer: %w", obj, err)
		}
		if _, err := inf.AddEventHandler(handler); err != nil {
			return fmt.Errorf("authz: watch %T: %w", obj, err)
		}
	}
	started := make(chan error, 1)
	go func() { started <- ca.Start(ctx) }()
	syncCtx, cancel := context.WithTimeout(ctx, watchSyncTimeout)
	defer cancel()
	if !ca.WaitForCacheSync(syncCtx) {
		select {
		case err := <-started:
			return fmt.Errorf("authz: role cache stopped before sync: %w", err)
		default:
			return errors.New("authz: role cache did not sync; are the PoseidonRole CRDs installed?")
		}
	}
	mu.Lock()
	synced = true
	mu.Unlock()
	recompile()
	if holder.Load() == nil {
		return errors.New("authz: first policy did not compile")
	}
	return nil
}

func compileInto(ctx context.Context, r client.Reader, namespace string, c *Catalog, admins []string, holder *PolicyHolder) error {
	var roles v1alpha1.PoseidonRoleList
	if err := r.List(ctx, &roles, client.InNamespace(namespace)); err != nil {
		return err
	}
	var bindings v1alpha1.PoseidonRoleBindingList
	if err := r.List(ctx, &bindings, client.InNamespace(namespace)); err != nil {
		return err
	}
	p := Compile(c, admins, roles.Items, bindings.Items)
	for _, v := range p.Roles() {
		if !v.Ready {
			slog.WarnContext(ctx, "authz: role grants nothing", "role", v.Name, "reason", v.Reason)
		}
	}
	for _, v := range p.Bindings() {
		if !v.Ready {
			slog.WarnContext(ctx, "authz: binding grants nothing", "binding", v.Name, "reason", v.Reason)
		}
	}
	holder.Store(p)
	return nil
}
