package authz

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// ConditionReady is the condition saying whether a role or binding grants anything.
const ConditionReady = "Ready"

const statusPoll = 10 * time.Second

// WriteStatusWhileLeading keeps every role's and binding's Ready condition at what holder's policy decided,
// until ctx ends. Only the leader runs it.
func WriteStatusWhileLeading(ctx context.Context, c client.Client, namespace string, holder *PolicyHolder) {
	var written *Policy
	t := time.NewTicker(statusPoll)
	defer t.Stop()
	for {
		if p := holder.Load(); p != nil && p != written {
			if err := WriteStatus(ctx, c, namespace, p); err != nil {
				slog.WarnContext(ctx, "authz: writing role status failed; retrying", "err", err)
			} else {
				written = p
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// WriteStatus sets the Ready condition of each role and binding p compiled, updating only those that changed.
func WriteStatus(ctx context.Context, c client.Client, namespace string, p *Policy) error {
	var errs []error
	for _, v := range p.views {
		if v.Builtin {
			continue
		}
		obj := &v1alpha1.PoseidonRole{}
		errs = append(errs, setReady(ctx, c, namespace, v.Name, obj, &obj.Status, v.generation, v.problem))
	}
	for _, v := range p.bindings {
		obj := &v1alpha1.PoseidonRoleBinding{}
		errs = append(errs, setReady(ctx, c, namespace, v.Name, obj, &obj.Status, v.generation, v.problem))
	}
	return errors.Join(errs...)
}

func setReady(ctx context.Context, c client.Client, namespace, name string, obj client.Object, status *v1alpha1.AccessStatus,
	generation int64, problem *Problem,
) error {
	if err := c.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, obj); err != nil {
		return client.IgnoreNotFound(err)
	}
	if obj.GetGeneration() != generation {
		return nil
	}
	cond := metav1.Condition{Type: ConditionReady, Status: metav1.ConditionTrue, Reason: "Valid",
		Message: "grants what it names", ObservedGeneration: generation}
	if problem != nil {
		cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, problem.Code, problem.Field+": "+problem.Message
	}
	if !meta.SetStatusCondition(&status.Conditions, cond) {
		return nil
	}
	return client.IgnoreNotFound(c.Status().Update(ctx, obj))
}
