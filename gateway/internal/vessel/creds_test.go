package vessel

import (
	"context"
	"errors"
	"slices"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents/agentstest"
	"github.com/RapidataAI/poseidon-core/pkg/k8stest"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// declareOffPane is a registry whose pane module is switched off, beside a serving relay.
func declareOffPane(t *testing.T) *agents.Registry {
	t.Helper()
	reg := agents.New()
	ids := moduleapi.AgentIDs{Harnesses: []string{agentstest.Harness}, ModelPrefixes: []string{agentstest.ModelPrefix}}
	if err := reg.Declare(agentstest.Module, ids, func() agents.State { return agents.Disabled }); err != nil {
		t.Fatal(err)
	}
	agentstest.DeclareRelay(t, reg)
	return reg
}

// The shared refs come first and the owner's own ref last; no path hands back the shared refs
// alone, and a lookup failure is not reported as a missing credential. Only a vessel on the
// module's own harness refuses an owner without its token, and with the module off none mounts it.
func TestCredRefsFor(t *testing.T) {
	boom := errors.New("apiserver unavailable")
	pane := moduleapi.AgentSelection{Harness: agentstest.Harness}
	relay := moduleapi.AgentSelection{Provider: agentstest.RelayProvider, Harness: agentstest.RelayHarness, Model: agentstest.RelayModel}
	const owner = "riley@example.com"
	for _, tc := range []struct {
		name    string
		sel     moduleapi.AgentSelection
		email   string
		token   bool
		off     bool
		noStore bool
		broken  bool
		want    []string // "owner" is the owner's credential Secret
		wantErr error
	}{
		{name: "appends the owner's ref last", sel: pane, email: owner, token: true,
			want: []string{"poseidon-credentials", "owner"}},
		{name: "nil resolver", sel: pane, email: owner, noStore: true, wantErr: ErrNoUserCredentials},
		{name: "no registration", sel: pane, email: owner, wantErr: ErrNoUserCredentials},
		// A blank email would match the first managed secret by empty-string.
		{name: "blank email", sel: pane, token: true, wantErr: ErrNoUserCredentials},
		{name: "lookup failure", sel: pane, email: owner, broken: true, wantErr: boom},
		{name: "relay without a resolver", sel: relay, email: owner, noStore: true, want: []string{"poseidon-credentials"}},
		{name: "relay without a token", sel: relay, email: owner, want: []string{"poseidon-credentials"}},
		{name: "relay rides along on the owner's token", sel: relay, email: owner, token: true,
			want: []string{"poseidon-credentials", "owner"}},
		{name: "pane off: relay mounts no token", sel: relay, email: owner, token: true, off: true,
			want: []string{"poseidon-credentials"}},
		{name: "pane off: refused", sel: pane, email: owner, token: true, off: true,
			wantErr: &moduleapi.SpawnError{Code: "module_disabled"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := k8stest.NewBuilder()
			if tc.broken {
				b = b.WithInterceptorFuncs(interceptor.Funcs{
					Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
						return boom
					},
					List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error { return boom },
				})
			}
			r := routerOn(t, b.Build())
			r.CredentialRefs = []poseidonv1alpha1.CredentialRef{{SecretRef: "poseidon-credentials"}}
			secret := ""
			if tc.token {
				secret = give(t, r, owner)
			}
			if tc.off {
				r.Agents = declareOffPane(t)
			}
			if tc.noStore {
				r.Creds = nil
			}
			got, err := r.credRefsFor(context.Background(), tc.email, tc.sel, moduleapi.ViaSpawner)
			if se, ok := tc.wantErr.(*moduleapi.SpawnError); ok {
				if gotSE, _ := err.(*moduleapi.SpawnError); gotSE == nil || gotSE.Code != se.Code {
					t.Fatalf("err = %v, want %s", err, se.Code)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) || tc.wantErr == boom && errors.Is(err, ErrNoUserCredentials) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			var names []string
			for _, ref := range got {
				if ref.SecretRef == secret {
					names = append(names, "owner")
					if ref.EnvMapping[agentstest.TokenKey] != agentstest.TokenEnv {
						t.Errorf("owner ref mounts %v, want only %s", ref.EnvMapping, agentstest.TokenEnv)
					}
					continue
				}
				names = append(names, ref.SecretRef)
			}
			if tc.wantErr == nil && !slices.Equal(names, tc.want) {
				t.Fatalf("refs = %v, want %v", names, tc.want)
			}
		})
	}
}
