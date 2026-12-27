package moduletest

import (
	"context"
	"crypto/sha256"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Sidecar implements moduleapi.Host: each route is served through moduleapi.SidecarHandler,
// so a test reaches it only with a credential the module's auth accepts.
func (h *Host) Sidecar(auth moduleapi.SidecarAuth) moduleapi.Router {
	if auth == nil {
		panic("moduletest: sidecar routes registered without an authenticator")
	}
	return sidecarRouter{h: h, auth: auth}
}

type sidecarRouter struct {
	h    *Host
	auth moduleapi.SidecarAuth
}

func (r sidecarRouter) Handle(pattern string, handler http.Handler) {
	r.h.add(moduleapi.SurfaceSidecar, pattern, moduleapi.SidecarHandler(r.auth, handler), moduleapi.Note{})
}

func (r sidecarRouter) HandleFunc(pattern string, f func(http.ResponseWriter, *http.Request)) {
	r.Handle(pattern, http.HandlerFunc(f))
}

// Vessels implements moduleapi.Host; CreateVessel runs what the module registered.
func (h *Host) Vessels() moduleapi.VesselPoint { return vesselPoint{h} }

type vesselPoint struct{ h *Host }

func (v vesselPoint) OnCreate(fn func(*moduleapi.VesselCreate)) {
	if fn == nil {
		panic("moduletest: a nil vessel hook")
	}
	v.h.mu.Lock()
	defer v.h.mu.Unlock()
	v.h.platform.vesselHooks = append(v.h.platform.vesselHooks, fn)
}

func (v vesselPoint) OnStop(fn func(ctx context.Context, vessel string)) {
	if fn == nil {
		panic("moduletest: a nil vessel stop hook")
	}
	v.h.mu.Lock()
	defer v.h.mu.Unlock()
	v.h.platform.stopHooks = append(v.h.platform.stopHooks, fn)
}

// StopVessel runs the module's OnStop hooks for name, as core does when it sees the vessel
// asleep, failed or deleted.
func (h *Host) StopVessel(ctx context.Context, name string) {
	h.mu.Lock()
	hooks := slices.Clone(h.platform.stopHooks)
	h.mu.Unlock()
	for _, fn := range hooks {
		fn(ctx, name)
	}
}

// CreateVessel runs the module's OnCreate hooks on a vessel named name for owner (a users.id),
// the way core does on every create path, and returns what they made of it.
func (h *Host) CreateVessel(name, owner string) moduleapi.VesselCreate {
	h.mu.Lock()
	hooks := append([]func(*moduleapi.VesselCreate){}, h.platform.vesselHooks...)
	h.mu.Unlock()
	out := moduleapi.VesselCreate{Name: name, OwnerID: owner}
	for _, fn := range hooks {
		c := out
		c.Keys = nil
		fn(&c)
		out.Runner = out.Runner || c.Runner
		out.Keys = append(out.Keys, c.Keys...)
	}
	return out
}

// platformFakes holds what the credentials, sidecar and host-routing seams recorded.
type platformFakes struct {
	vesselHooks []func(*moduleapi.VesselCreate)
	stopHooks   []func(ctx context.Context, vessel string)
	vault       moduleapi.SecretVault
	authors     moduleapi.ChatAuthors
	packMCP     moduleapi.PackMCPIndex
	secrets     moduleapi.SecretsResolver
	identity    moduleapi.Identity
	hosts       map[string]http.Handler // host, or host+path
	runners     moduleapi.Runners
	memory      moduleapi.MemoryPoint
}

// Vault implements moduleapi.Host.
func (h *Host) Vault() moduleapi.SecretVault {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.platform.vault == nil {
		h.platform.vault = &Vault{}
	}
	return h.platform.vault
}

// Vault is an in-memory moduleapi.SecretVault with the gateway's rules: entries keyed by lower-cased
// kind and users.id, Put checks Version, and Foreign plants a Secret the module did not write.
type Vault struct {
	mu      sync.Mutex
	entries map[string]vaultEntry
	seq     int
}

type vaultEntry struct {
	kind    string
	foreign bool
	data    map[string][]byte
	version string
}

func vaultKey(kind, userID string) string {
	return strings.ToLower(kind) + "/" + userID
}

// Foreign plants a Secret under kind's name for userID that the vault did not write.
func (v *Vault) Foreign(kind, userID string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.put(vaultKey(kind, userID), vaultEntry{kind: kind, foreign: true})
}

func (v *Vault) put(key string, e vaultEntry) {
	if v.entries == nil {
		v.entries = map[string]vaultEntry{}
	}
	v.seq++
	e.version = strconv.Itoa(v.seq)
	v.entries[key] = e
}

func (v *Vault) lookup(kind, userID string) (vaultEntry, bool, error) {
	e, ok := v.entries[vaultKey(kind, userID)]
	if ok && (e.foreign || e.kind != kind) {
		return vaultEntry{}, false, moduleapi.ErrVaultForeign
	}
	return e, ok, nil
}

// Get implements moduleapi.SecretVault.
func (v *Vault) Get(_ context.Context, kind, userID string) (moduleapi.VaultEntry, bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	e, ok, err := v.lookup(kind, userID)
	if !ok || err != nil {
		return moduleapi.VaultEntry{}, false, err
	}
	return moduleapi.VaultEntry{Kind: kind, UserID: userID, Data: maps.Clone(e.data), Version: e.version}, true, nil
}

// Put implements moduleapi.SecretVault.
func (v *Vault) Put(_ context.Context, e moduleapi.VaultEntry) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	cur, ok, err := v.lookup(e.Kind, e.UserID)
	switch {
	case err != nil:
		return err
	case ok != (e.Version != "") || (ok && cur.version != e.Version):
		return moduleapi.ErrVaultConflict
	}
	v.put(vaultKey(e.Kind, e.UserID), vaultEntry{kind: e.Kind, data: maps.Clone(e.Data)})
	return nil
}

// Delete implements moduleapi.SecretVault.
func (v *Vault) Delete(_ context.Context, kind, userID string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if _, _, err := v.lookup(kind, userID); err != nil {
		return err
	}
	delete(v.entries, vaultKey(kind, userID))
	return nil
}

// WithChatAuthors replaces the default *Authors.
func WithChatAuthors(a moduleapi.ChatAuthors) Option { return func(h *Host) { h.platform.authors = a } }

// WithPackMCP replaces the default *PackServers.
func WithPackMCP(p moduleapi.PackMCPIndex) Option { return func(h *Host) { h.platform.packMCP = p } }

// WithSecrets replaces the default SecretNames, which has none.
func WithSecrets(s moduleapi.SecretsResolver) Option { return func(h *Host) { h.platform.secrets = s } }

// ChatAuthors implements moduleapi.Host.
func (h *Host) ChatAuthors() moduleapi.ChatAuthors {
	if h.platform.authors == nil {
		return &Authors{}
	}
	return h.platform.authors
}

// PackMCP implements moduleapi.Host.
func (h *Host) PackMCP() moduleapi.PackMCPIndex {
	h.useSeam(moduleapi.SeamPackMCP)
	if h.platform.packMCP == nil {
		return &PackServers{}
	}
	return h.platform.packMCP
}

// Secrets implements moduleapi.Host.
func (h *Host) Secrets() moduleapi.SecretsResolver {
	h.useSeam(moduleapi.SeamSecrets)
	if h.platform.secrets == nil {
		return SecretNames{}
	}
	return h.platform.secrets
}

// ChatOf names one chat for the Authors fake: SessionKey "" is the vessel's own.
type ChatOf struct{ Vessel, SessionKey string }

// Authors is a moduleapi.ChatAuthors fake: who (a users.id) opened each chat, and its messages oldest
// first. A chat in neither map has no record (ErrNoChat); Readers and Senders are users.id too.
type Authors struct {
	Opened  map[ChatOf]string
	History map[ChatOf][]moduleapi.ChatTurn
	// IDs are each chat's chats.id; Readers are the people besides its author who may open one.
	IDs     map[ChatOf]string
	Readers map[string][]string
	// Senders are the Readers who may also act in a chat, as collaborators.
	Senders map[string][]string
	// Chats answers Chat by id, and VesselChats by each one's Vessel.
	Chats map[string]moduleapi.ChatInfo
	// Shared are the vessels someone besides their owner can drive.
	Shared []string
}

// SharedBeyondOwner implements moduleapi.ChatAuthors.
func (a *Authors) SharedBeyondOwner(_ context.Context, vessel, _ string) (bool, error) {
	return slices.Contains(a.Shared, vessel), nil
}

// ReachesOnly implements moduleapi.ChatAuthors: ownerID's chat on vessel (Chats), with no chat there another's or
// opened to Readers, and vessel not Shared.
func (a *Authors) ReachesOnly(_ context.Context, chatID, vessel, ownerID string) (bool, error) {
	only := a.Chats[chatID].Vessel == vessel && !slices.Contains(a.Shared, vessel)
	for id, c := range a.Chats {
		only = only && (c.Vessel != vessel || c.AuthorID == ownerID && len(a.Readers[id]) == 0)
	}
	return only && vessel != "" && ownerID != "", nil
}

// NameSharers implements moduleapi.ChatAuthors: a shared vessel names one placeholder person.
func (a *Authors) NameSharers(_ context.Context, vessel, _ string) ([]string, error) {
	if slices.Contains(a.Shared, vessel) {
		return []string{"Shared Person"}, nil
	}
	return nil, nil
}

// VesselChats implements moduleapi.ChatAuthors.
func (a *Authors) VesselChats(_ context.Context, vessel string) ([]string, error) {
	var ids []string
	for id, c := range a.Chats {
		if c.Vessel == vessel {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

// Author implements moduleapi.ChatAuthors.
func (a *Authors) Author(_ context.Context, vessel, sessionKey string) (string, bool, error) {
	userID, ok := a.Opened[ChatOf{vessel, sessionKey}]
	return userID, ok, nil
}

// Recent implements moduleapi.ChatAuthors.
func (a *Authors) Recent(_ context.Context, vessel, sessionKey string, limit int) ([]moduleapi.ChatTurn, error) {
	turns, ok := a.History[ChatOf{vessel, sessionKey}]
	if _, opened := a.Opened[ChatOf{vessel, sessionKey}]; !ok && !opened {
		return nil, moduleapi.ErrNoChat
	}
	return turns[max(0, len(turns)-min(max(limit, 1), 100)):], nil
}

// Messages implements moduleapi.ChatAuthors: the History of the chat whose IDs entry is chatID.
func (a *Authors) Messages(_ context.Context, chatID string, afterSeq int64, limit int) ([]moduleapi.ChatTurn, error) {
	var out []moduleapi.ChatTurn
	for of, id := range a.IDs {
		if id != chatID {
			continue
		}
		for _, t := range a.History[of] {
			if t.Seq > afterSeq && len(out) < min(max(limit, 1), 100) {
				out = append(out, t)
			}
		}
	}
	return out, nil
}

// ChatID implements moduleapi.ChatAuthors.
func (a *Authors) ChatID(_ context.Context, vessel, sessionKey string) (string, error) {
	if id, ok := a.IDs[ChatOf{vessel, sessionKey}]; ok {
		return id, nil
	}
	return "", moduleapi.ErrNoChat
}

// CanOpen implements moduleapi.ChatAuthors: the chat's author (Opened) and its Readers may.
func (a *Authors) CanOpen(_ context.Context, userID, chatID string) (bool, error) {
	for of, id := range a.IDs {
		if id == chatID && userID != "" && a.Opened[of] == userID {
			return true, nil
		}
	}
	return slices.Contains(a.Readers[chatID], userID), nil
}

// CanSend implements moduleapi.ChatAuthors: the chat's author and its Senders may.
func (a *Authors) CanSend(_ context.Context, userID, chatID string) (bool, error) {
	for of, id := range a.IDs {
		if id == chatID && userID != "" && a.Opened[of] == userID {
			return true, nil
		}
	}
	return slices.Contains(a.Senders[chatID], userID), nil
}

// Chat implements moduleapi.ChatAuthors.
func (a *Authors) Chat(_ context.Context, id string) (moduleapi.ChatInfo, error) {
	if c, ok := a.Chats[id]; ok {
		return c, nil
	}
	return moduleapi.ChatInfo{}, moduleapi.ErrNoChat
}

// PackServers is a moduleapi.PackMCPIndex fake: servers by vessel and by person.
type PackServers struct {
	Vessels map[string]map[string]mcpspec.Server
	Users   map[string]map[string]mcpspec.Server
}

// ForVessel implements moduleapi.PackMCPIndex.
func (p *PackServers) ForVessel(_ context.Context, vessel string) (map[string]mcpspec.Server, bool, error) {
	s, ok := p.Vessels[vessel]
	return s, ok, nil
}

// ForUser implements moduleapi.PackMCPIndex.
func (p *PackServers) ForUser(_ context.Context, userID string) (map[string]mcpspec.Server, error) {
	return p.Users[userID], nil
}

// SecretNames is a moduleapi.SecretsResolver fake: the names each person's sessions get, and no run secrets.
type SecretNames map[string][]string

// RunSecrets implements moduleapi.SecretsResolver.
func (SecretNames) RunSecrets(context.Context, string) ([]moduleapi.RunSecret, error) {
	return nil, nil
}

// RunEnv implements moduleapi.SecretsResolver.
func (SecretNames) RunEnv(context.Context, string) (map[string]string, error) {
	return map[string]string{}, nil
}

// Names implements moduleapi.SecretsResolver.
func (s SecretNames) Names(_ context.Context, userID string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, n := range s[userID] {
		out[n] = true
	}
	return out, nil
}

// WithIdentity replaces the default *Identity, which signs nobody in.
func WithIdentity(id moduleapi.Identity) Option { return func(h *Host) { h.platform.identity = id } }

// Identity implements moduleapi.Host.
func (h *Host) Identity() moduleapi.Identity {
	if h.platform.identity == nil {
		return &Identity{}
	}
	return h.platform.identity
}

// Identity is a moduleapi.Identity fake: a request signs in People[c] when it carries the
// cookie "session=c", and bears Vessels[t] when its Authorization is "Bearer t".
type Identity struct {
	// NoSignIn is a gateway that signs nobody in (SignInRequired false).
	NoSignIn bool
	People   map[string]moduleapi.Viewer
	Vessels  map[string]moduleapi.Viewer
}

// SignInRequired implements moduleapi.Identity.
func (i *Identity) SignInRequired() bool { return !i.NoSignIn }

// SessionUser implements moduleapi.Identity.
func (i *Identity) SessionUser(r *http.Request) (moduleapi.Viewer, bool) {
	c, err := r.Cookie("session")
	if err != nil {
		return moduleapi.Viewer{}, false
	}
	v, ok := i.People[c.Value]
	v.Surface = moduleapi.SurfaceDashboard
	return v, ok
}

// BearerVessel implements moduleapi.Identity.
func (i *Identity) BearerVessel(r *http.Request) (moduleapi.Viewer, bool) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return moduleapi.Viewer{}, false
	}
	v, ok := i.Vessels[token]
	v.Surface = moduleapi.SurfaceAgent
	return v, ok
}

// SigningKey implements moduleapi.Identity with a fixed key per purpose.
func (i *Identity) SigningKey(purpose string) []byte {
	if i.NoSignIn {
		return nil
	}
	sum := sha256.Sum256([]byte("moduletest: " + purpose))
	return sum[:]
}

// Hosts implements moduleapi.Host; Handler and Do serve what the module registered by the
// request's host, as the gateway does in front of its mux.
func (h *Host) Hosts() moduleapi.HostRoutes { return hostRoutes{h} }

type hostRoutes struct{ h *Host }

func (r hostRoutes) Host(host string, handler http.Handler) { r.add(host, "", handler) }

func (r hostRoutes) Path(host, path string, handler http.Handler) { r.add(host, path, handler) }

func (r hostRoutes) add(host, path string, handler http.Handler) {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" || !strings.Contains(host, ".") || handler == nil || (path != "" && !strings.HasPrefix(path, "/")) {
		panic("moduletest: a host route needs a fully qualified host, a /path and a handler")
	}
	r.h.mu.Lock()
	defer r.h.mu.Unlock()
	if r.h.platform.hosts == nil {
		r.h.platform.hosts = map[string]http.Handler{}
	}
	if _, dup := r.h.platform.hosts[host+path]; dup {
		panic("moduletest: host route " + host + path + " registered twice")
	}
	r.h.platform.hosts[host+path] = handler
}

// byHost serves a request a host route takes, as hostroute.Routes does; false leaves it to the mux.
func (h *Host) byHost(w http.ResponseWriter, r *http.Request) bool {
	host := r.Host
	if hh, _, err := net.SplitHostPort(host); err == nil {
		host = hh
	}
	host = strings.ToLower(host)
	h.mu.Lock()
	byPath, byHost := h.platform.hosts[host+r.URL.Path], h.platform.hosts[host]
	h.mu.Unlock()
	switch {
	case byPath != nil:
		byPath.ServeHTTP(w, r)
	case byHost != nil && !strings.HasPrefix(r.URL.Path, "/auth/"):
		byHost.ServeHTTP(w, r)
	default:
		return false
	}
	return true
}

// Public implements moduleapi.Host: Handler and Do serve these routes as any other, and a test
// passes a nil Viewer to call them as the gateway does, with nobody signed in.
func (h *Host) Public() moduleapi.Router { return router{h, moduleapi.SurfacePublic} }
