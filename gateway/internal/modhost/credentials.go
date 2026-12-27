package modhost

import (
	"context"
	"errors"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agentapi"
	"github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/pkg/ctxutil"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
)

func (mh *moduleHost) Vault() moduleapi.SecretVault {
	if f := mh.h.svc.Vault; f != nil {
		if v := f(mh.m.man.ID); v != nil {
			return opaqueVault{inner: v}
		}
	}
	return noVault{}
}

type opaqueVault struct{ inner moduleapi.SecretVault }

func (v opaqueVault) Get(ctx context.Context, kind, email string) (moduleapi.VaultEntry, bool, error) {
	return v.inner.Get(ctxutil.WithoutValues(ctx), kind, email)
}
func (v opaqueVault) Put(ctx context.Context, e moduleapi.VaultEntry) error {
	return v.inner.Put(ctxutil.WithoutValues(ctx), e)
}
func (v opaqueVault) Delete(ctx context.Context, kind, email string) error {
	return v.inner.Delete(ctxutil.WithoutValues(ctx), kind, email)
}

// errNoVault is every vault call on a host main gave no Vault (tests only).
var errNoVault = errors.New("modhost: no secret vault configured")

type noVault struct{}

func (noVault) Get(context.Context, string, string) (moduleapi.VaultEntry, bool, error) {
	return moduleapi.VaultEntry{}, false, errNoVault
}
func (noVault) Put(context.Context, moduleapi.VaultEntry) error { return errNoVault }
func (noVault) Delete(context.Context, string, string) error    { return errNoVault }

func (mh *moduleHost) ChatAuthors() moduleapi.ChatAuthors {
	if c := mh.h.svc.ChatAuthors; c != nil {
		return opaqueChatAuthors{inner: c}
	}
	return opaqueChatAuthors{inner: agentapi.ChatAuthors{}}
}

type opaqueChatAuthors struct{ inner moduleapi.ChatAuthors }

func (c opaqueChatAuthors) Author(ctx context.Context, vessel, sessionKey string) (string, bool, error) {
	return c.inner.Author(ctxutil.WithoutValues(ctx), vessel, sessionKey)
}
func (c opaqueChatAuthors) Recent(ctx context.Context, vessel, sessionKey string, limit int) ([]moduleapi.ChatTurn, error) {
	return c.inner.Recent(ctxutil.WithoutValues(ctx), vessel, sessionKey, limit)
}
func (c opaqueChatAuthors) Messages(ctx context.Context, chatID string, afterSeq int64, limit int) ([]moduleapi.ChatTurn, error) {
	return c.inner.Messages(ctxutil.WithoutValues(ctx), chatID, afterSeq, limit)
}
func (c opaqueChatAuthors) ChatID(ctx context.Context, vessel, sessionKey string) (string, error) {
	return c.inner.ChatID(ctxutil.WithoutValues(ctx), vessel, sessionKey)
}
func (c opaqueChatAuthors) CanOpen(ctx context.Context, userID, chatID string) (bool, error) {
	return c.inner.CanOpen(ctxutil.WithoutValues(ctx), userID, chatID)
}
func (c opaqueChatAuthors) CanSend(ctx context.Context, userID, chatID string) (bool, error) {
	return c.inner.CanSend(ctxutil.WithoutValues(ctx), userID, chatID)
}
func (c opaqueChatAuthors) Chat(ctx context.Context, id string) (moduleapi.ChatInfo, error) {
	return c.inner.Chat(ctxutil.WithoutValues(ctx), id)
}
func (c opaqueChatAuthors) SharedBeyondOwner(ctx context.Context, vessel, owner string) (bool, error) {
	return c.inner.SharedBeyondOwner(ctxutil.WithoutValues(ctx), vessel, owner)
}
func (c opaqueChatAuthors) ReachesOnly(ctx context.Context, chatID, vessel, owner string) (bool, error) {
	return c.inner.ReachesOnly(ctxutil.WithoutValues(ctx), chatID, vessel, owner)
}
func (c opaqueChatAuthors) NameSharers(ctx context.Context, vessel, owner string) ([]string, error) {
	return c.inner.NameSharers(ctxutil.WithoutValues(ctx), vessel, owner)
}
func (c opaqueChatAuthors) VesselChats(ctx context.Context, vessel string) ([]string, error) {
	return c.inner.VesselChats(ctxutil.WithoutValues(ctx), vessel)
}

func (mh *moduleHost) PackMCP() moduleapi.PackMCPIndex {
	mh.useSeam(moduleapi.SeamPackMCP)
	if p := mh.h.svc.PackMCP; p != nil {
		return opaquePackMCP{inner: p}
	}
	return opaquePackMCP{inner: &packs.MCPIndex{}}
}

type opaquePackMCP struct{ inner moduleapi.PackMCPIndex }

func (p opaquePackMCP) ForVessel(ctx context.Context, vessel string) (map[string]mcpspec.Server, bool, error) {
	innerCtx := ctxutil.WithoutValues(ctx)
	if v, ok := moduleapi.ViewerFromContext(ctx); ok && v.Surface == moduleapi.SurfaceAgent {
		pol := v.SharedPolicy
		if pol == nil {
			pol = sharedpolicy.DenyAll()
		}
		innerCtx = sharedpolicy.WithContext(innerCtx, pol)
	}
	return p.inner.ForVessel(innerCtx, vessel)
}
func (p opaquePackMCP) ForUser(ctx context.Context, email string) (map[string]mcpspec.Server, error) {
	return p.inner.ForUser(ctxutil.WithoutValues(ctx), email)
}

func (mh *moduleHost) Secrets() moduleapi.SecretsResolver {
	mh.useSeam(moduleapi.SeamSecrets)
	if s := mh.h.svc.Secrets; s != nil {
		return opaqueSecrets{inner: s}
	}
	return noSecrets{}
}

type opaqueSecrets struct{ inner moduleapi.SecretsResolver }

func (s opaqueSecrets) Names(ctx context.Context, owner string) (map[string]bool, error) {
	return s.inner.Names(ctxutil.WithoutValues(ctx), owner)
}
func (s opaqueSecrets) RunSecrets(ctx context.Context, owner string) ([]moduleapi.RunSecret, error) {
	return s.inner.RunSecrets(ctxutil.WithoutValues(ctx), owner)
}
func (s opaqueSecrets) RunEnv(ctx context.Context, owner string) (map[string]string, error) {
	return s.inner.RunEnv(ctxutil.WithoutValues(ctx), owner)
}

type noSecrets struct{}

func (noSecrets) Names(context.Context, string) (map[string]bool, error) {
	return map[string]bool{}, nil
}

func (noSecrets) RunSecrets(context.Context, string) ([]moduleapi.RunSecret, error) { return nil, nil }

func (noSecrets) RunEnv(context.Context, string) (map[string]string, error) {
	return map[string]string{}, nil
}

// PersonCredentials scopes the module to keys under "<id>-", refusing (a panic, failing the module) an
// id whose prefix starts another compiled-in module's id, whose keys it could then read and write.
func (mh *moduleHost) PersonCredentials() moduleapi.PersonCredentials {
	prefix := mh.m.man.ID + "-"
	for id := range mh.h.byID {
		if strings.HasPrefix(id, prefix) {
			panic("modhost: module " + mh.m.man.ID + "'s credential keys would cover module " + id + "'s")
		}
	}
	if f := mh.h.svc.PersonCredentials; f != nil {
		if p := f(prefix, mh.m.man.LegacyCredentialKeys...); p != nil {
			return opaquePersonCredentials{inner: p}
		}
	}
	return noPersonCredentials{}
}

type opaquePersonCredentials struct{ inner moduleapi.PersonCredentials }

func (p opaquePersonCredentials) ByUser(ctx context.Context, userID string) (map[string][]byte, error) {
	return p.inner.ByUser(ctxutil.WithoutValues(ctx), userID)
}
func (p opaquePersonCredentials) BySecret(ctx context.Context, name string) (string, map[string][]byte, bool, error) {
	return p.inner.BySecret(ctxutil.WithoutValues(ctx), name)
}
func (p opaquePersonCredentials) Mutate(ctx context.Context, userID string, fn func(map[string][]byte) error) error {
	return p.inner.Mutate(ctxutil.WithoutValues(ctx), userID, fn)
}

// errNoPersonCredentials is every call on a host main gave no credential store (per-user credentials off).
var errNoPersonCredentials = errors.New("modhost: per-user credentials are disabled")

type noPersonCredentials struct{}

func (noPersonCredentials) ByUser(context.Context, string) (map[string][]byte, error) {
	return nil, errNoPersonCredentials
}
func (noPersonCredentials) BySecret(context.Context, string) (string, map[string][]byte, bool, error) {
	return "", nil, false, errNoPersonCredentials
}
func (noPersonCredentials) Mutate(context.Context, string, func(map[string][]byte) error) error {
	return errNoPersonCredentials
}

func (mh *moduleHost) Credentials() moduleapi.CredentialsPoint {
	mh.useSeam(moduleapi.SeamCredentials)
	return moduleCredentials{mh}
}

type moduleCredentials struct{ mh *moduleHost }

func (c moduleCredentials) Overlay(o moduleapi.CredentialsOverlay) {
	c.mh.mustProvision("a credentials overlay")
	c.mh.m.work.creds = append(c.mh.m.work.creds, o)
}
