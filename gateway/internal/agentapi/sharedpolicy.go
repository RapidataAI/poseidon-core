package agentapi

import (
	"context"

	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

// SharedPolicyFromContext returns the resolved shared-vessel policy attached by Authenticator;
// nil (unresolved) fails closed via Policy.Shared() == true and Policy.Allowed() == false.
func SharedPolicyFromContext(ctx context.Context) *sharedpolicy.Policy {
	return sharedpolicy.FromContext(ctx)
}

// WithSharedPolicy attaches p to ctx (used by Authenticator and handler tests).
func WithSharedPolicy(ctx context.Context, p *sharedpolicy.Policy) context.Context {
	return sharedpolicy.WithContext(ctx, p)
}

// SharedPolicyStore is the chatstore slice needed to resolve a vessel's effective shared policy.
type SharedPolicyStore interface {
	VesselSharedPolicyState(ctx context.Context, vessel, ownerID string) (chatstore.SharedPolicyState, error)
}

// ResolveSharedPolicy returns an Authenticator.SharedPolicy function backed by store and org.
func ResolveSharedPolicy(org sharedpolicy.OrgConfig, store SharedPolicyStore) func(ctx context.Context, vessel, ownerID string) (*sharedpolicy.Policy, error) {
	return func(ctx context.Context, vessel, ownerID string) (*sharedpolicy.Policy, error) {
		if ownerID == "" {
			return sharedpolicy.DenyAll(), nil
		}
		if store == nil {
			return nil, errUnwired
		}
		st, err := store.VesselSharedPolicyState(ctx, vessel, ownerID)
		if err != nil {
			return nil, err
		}
		if !st.Shared {
			return sharedpolicy.Private(), nil
		}
		userOverrides, err := sharedpolicy.DecodeStoredOverrides(st.UserPolicy)
		if err != nil {
			return nil, err
		}
		var vesselOverrides map[string]bool
		if !st.VesselOwnerMismatch {
			vesselOverrides, err = sharedpolicy.DecodeStoredOverrides(st.VesselPolicy)
			if err != nil {
				return nil, err
			}
		}
		return org.Resolve(userOverrides, vesselOverrides), nil
	}
}
