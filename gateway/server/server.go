// Package server is the gateway: everything a deployment runs, fed the feature modules it
// compiles in. A deployment's main hands it Options; nothing here imports a module.
package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/certwatcher"
	"sigs.k8s.io/controller-runtime/pkg/client"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agent"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agentapi"
	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/gateway/internal/auth"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
	"github.com/RapidataAI/poseidon-core/gateway/internal/authz/admit"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chathub"
	"github.com/RapidataAI/poseidon-core/gateway/internal/chatstore"
	"github.com/RapidataAI/poseidon-core/gateway/internal/db"
	"github.com/RapidataAI/poseidon-core/gateway/internal/fanout"
	"github.com/RapidataAI/poseidon-core/gateway/internal/hostroute"
	"github.com/RapidataAI/poseidon-core/gateway/internal/identity"
	"github.com/RapidataAI/poseidon-core/gateway/internal/inbound"
	"github.com/RapidataAI/poseidon-core/gateway/internal/inbox"
	"github.com/RapidataAI/poseidon-core/gateway/internal/leader"
	"github.com/RapidataAI/poseidon-core/gateway/internal/maintenance"
	"github.com/RapidataAI/poseidon-core/gateway/internal/modhost"
	"github.com/RapidataAI/poseidon-core/gateway/internal/modsettings"
	"github.com/RapidataAI/poseidon-core/gateway/internal/navigation"
	"github.com/RapidataAI/poseidon-core/gateway/internal/packs"
	"github.com/RapidataAI/poseidon-core/gateway/internal/productitems"
	"github.com/RapidataAI/poseidon-core/gateway/internal/promptimg"
	"github.com/RapidataAI/poseidon-core/gateway/internal/runnerapi"
	"github.com/RapidataAI/poseidon-core/gateway/internal/secrets"
	"github.com/RapidataAI/poseidon-core/gateway/internal/secretvault"
	"github.com/RapidataAI/poseidon-core/gateway/internal/spawn"
	"github.com/RapidataAI/poseidon-core/gateway/internal/usercreds"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vessel"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vesselcache"
	"github.com/RapidataAI/poseidon-core/gateway/internal/vesselhooks"
	"github.com/RapidataAI/poseidon-core/gateway/internal/web"
	"github.com/RapidataAI/poseidon-core/pkg/blobstore"
	"github.com/RapidataAI/poseidon-core/pkg/chatapi"
	"github.com/RapidataAI/poseidon-core/pkg/envutil"
	"github.com/RapidataAI/poseidon-core/pkg/hostutil"
	"github.com/RapidataAI/poseidon-core/pkg/machineprofile"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
	pkgpacks "github.com/RapidataAI/poseidon-core/pkg/packs"
	"github.com/RapidataAI/poseidon-core/pkg/podlayout"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
	"github.com/RapidataAI/poseidon-core/pkg/sharedpolicy"
	"github.com/RapidataAI/poseidon-core/pkg/sidebarrules"
	"github.com/RapidataAI/poseidon-core/pkg/vcsbus"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

var scheme = runtime.NewScheme()

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(poseidonv1alpha1.AddToScheme(scheme))
}

// settingsModules are the enabled modules as Settings › Modules lists them.
func (inf *infra) settingsModules() []modsettings.Module {
	enabled, failed := inf.modules.EnabledManifests(), inf.modules.FailedIDs()
	out := make([]modsettings.Module, 0, len(enabled))
	for _, m := range enabled {
		out = append(out, modsettings.Module{ID: m.ID, Title: m.Title, Settings: m.Settings,
			Failed: slices.Contains(failed, m.ID)})
	}
	return out
}

// preflightModules runs each enabled module's moduleapi.Preflighter before /health binds.
func preflightModules(mods []moduleapi.Module, enabled []string, getenv func(string) string, log *slog.Logger) error {
	for _, m := range mods {
		p, ok := m.(moduleapi.Preflighter)
		if !ok || !slices.Contains(enabled, m.Manifest().ID) {
			continue
		}
		if err := p.Preflight(modhost.PreflightGetenv(m.Manifest(), getenv, log), log); err != nil {
			return fmt.Errorf("module %s: %w", m.Manifest().ID, err)
		}
	}
	return nil
}

// Options is what a deployment's main hands the gateway.
type Options struct {
	// Modules are the feature modules compiled in, in registry order; Helm switches each on.
	Modules []moduleapi.Module
	// Web is the dashboard build to serve; nil serves the one embedded in gateway/internal/web.
	Web fs.FS
	// KubeTypes add the deployment's own custom resources to the gateway's Kubernetes client.
	KubeTypes []func(*runtime.Scheme) error
}

// Main runs the gateway until SIGINT or SIGTERM and returns the process exit code.
func Main(o Options) int {
	if len(os.Args) > 1 && os.Args[1] == "authz" {
		return authzCommand(os.Args[2:], o.Modules, os.Stdout, os.Stderr)
	}
	slog.SetDefault(obs.Logger("poseidon-gateway"))
	ctrl.SetLogger(logr.FromSlogHandler(slog.Default().Handler()))
	klog.SetSlogLogger(slog.Default())
	logsHandle, err := obs.SetupLogs(context.Background(), "poseidon-gateway")
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to set up log export: %v\n", err)
		return 1
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := logsHandle.Shutdown(shutdownCtx); err != nil {
			fmt.Fprintf(os.Stderr, "log export shutdown flush failed: %v\n", err)
		}
	}()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := Run(ctx, o); err != nil {
		slog.Error("gateway failed", "error", err)
		return 1
	}
	return 0
}

type infra struct {
	// attachments keeps chat attachments' bytes; nil refuses uploads.
	attachments       blobstore.Store
	port              string
	namespace         string
	gatewayNamespace  string
	vesselImage       string
	platformImage     string
	moduleImage       string
	sessionBaseDomain string
	tcpPool           agentapi.TCPPool
	sessionScheme     string
	publicURL         string

	gwMetrics      *obs.GatewayMetrics
	kubeConfig     *rest.Config
	k8sClient      client.Client
	vesselReader   client.Reader
	laggingVessels client.Reader
	podLogs        kubernetes.Interface
	credentialRefs []poseidonv1alpha1.CredentialRef
	database       *db.DB
	modules        *modhost.Host
	moduleSettings *modsettings.Store
	liveBus        *fanout.Bus
	sharedPolicy   sharedpolicy.OrgConfig
	// sidebarOrgRules is the org's layer of sidebar rules, "" for none.
	sidebarOrgRules string
}

type coreServices struct {
	chatStore         *chatstore.Store
	itemStore         *productitems.Store
	packsStore        *packs.Store
	packsCache        packs.ArchiveCache
	packCatalog       *packs.Catalog
	userCredStore     *usercreds.Store
	agentRegistry     *agents.Registry
	vesselHooks       *vesselhooks.Hooks
	allowedNamespaces []string
	authHandler       *auth.Handler
	accounts          web.Accounts
	router            *vessel.Router
	chatHub           *chathub.Hub
	chatPoint         *agentapi.ChatPoint
	agentAuth         *agentapi.Authenticator
	actionNotes       *agentapi.ActionNotes
	hostRoutes        *hostroute.Routes
	secretsStore      *secrets.Store
	vcs               *vcsbus.Bus
	navSources        *navigation.Registry
	webHandler        *web.Handler
	spaConfig         web.RuntimeConfig
	permissions       *authz.Catalog
	bindings          *authz.PolicyHolder
	// admins are gateway.authz.admins and the local sign-in's email, admins in every policy compiled.
	admins []string
	policy *authz.Service
}

// readSidebarOrgRules reads the org's sidebar rules from path; "" reads none. A layer that does
// not parse still boots: its warnings reach whoever looks at their sidebar's rules.
func readSidebarOrgRules(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("POSEIDON_SIDEBAR_ORG_RULES: %w", err)
	}
	if len(b) > sidebarrules.MaxLayerBytes {
		return "", fmt.Errorf("POSEIDON_SIDEBAR_ORG_RULES: %s is larger than %d bytes", path, sidebarrules.MaxLayerBytes)
	}
	return string(b), nil
}

// Run serves the gateway until ctx ends, then drains in-flight requests.
func Run(ctx context.Context, o Options) error {
	catalog := modhost.SharedCatalog(o.Modules)
	sharedPolicyCfg, err := sharedpolicy.ParseOrgConfig(os.Getenv("POSEIDON_SHARED_POLICY"), catalog)
	if err != nil {
		return err
	}
	sidebarOrgRules, err := readSidebarOrgRules(os.Getenv("POSEIDON_SIDEBAR_ORG_RULES"))
	if err != nil {
		return err
	}
	inf, cleanupInfra, err := openInfra(o)
	if err != nil {
		return err
	}
	defer cleanupInfra()
	inf.sharedPolicy = sharedPolicyCfg
	inf.sidebarOrgRules = sidebarOrgRules
	attachments, closeAttachments, err := openAttachmentStore()
	if err != nil {
		return err
	}
	defer closeAttachments()
	inf.attachments = attachments

	core, cleanupCore, err := buildCore(inf)
	if err != nil {
		return err
	}
	defer cleanupCore()
	if err := watchAccess(ctx, inf, core); err != nil {
		return err
	}

	handler := mountRoutes(inf, core, o)
	return runHTTP(ctx, inf, core, handler)
}

func openInfra(o Options) (*infra, func(), error) {
	var cleanups []func()
	addCleanup := func(fn func()) { cleanups = append(cleanups, fn) }
	cleanup := func() {
		for _, fn := range slices.Backward(cleanups) {
			fn()
		}
	}
	ok := false
	defer func() {
		if !ok {
			cleanup()
		}
	}()

	metricsHandle, err := obs.SetupMetrics(context.Background(), "poseidon-gateway")
	if err != nil {
		return nil, nil, fmt.Errorf("failed to set up metrics: %w", err)
	}
	addCleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := metricsHandle.Shutdown(shutdownCtx); err != nil {
			slog.Warn("metrics shutdown flush failed", "error", err)
		}
	})
	gwMetrics, err := obs.NewGatewayMetrics(metricsHandle.Provider)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to build metric instruments: %w", err)
	}

	tracesHandle, err := obs.SetupTraces(context.Background(), "poseidon-gateway")
	if err != nil {
		return nil, nil, fmt.Errorf("failed to set up traces: %w", err)
	}
	addCleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := tracesHandle.Shutdown(shutdownCtx); err != nil {
			slog.Warn("traces shutdown flush failed", "error", err)
		}
	})

	port := envutil.String("PORT", "8080")
	namespace := envutil.String("VESSEL_NAMESPACE", "poseidon")
	gatewayNamespace := envutil.String("POSEIDON_GATEWAY_NAMESPACE", namespace)
	vesselImage := envutil.String("VESSEL_IMAGE", "poseidon-os:latest")
	platformImage := envutil.String("POSEIDON_PLATFORM_IMAGE", "poseidon-platform:latest")
	moduleImage := envutil.String("POSEIDON_MODULE_IMAGE", "poseidon-module-{id}:latest")
	sessionBaseDomain := os.Getenv("SESSION_BASE_DOMAIN")
	if sessionBaseDomain == "" {
		slog.Warn("SESSION_BASE_DOMAIN is unset: vessels get no terminal or port subdomains, " +
			"and /sessions/<id>/ only shows their status page; set vessel.baseDomain")
	}
	sessionScheme, err := hostutil.SessionScheme(os.Getenv("SESSION_SCHEME"), sessionBaseDomain)
	if err != nil {
		return nil, nil, err
	}
	tcpPool, err := agentapi.ParseTCPPool(os.Getenv("SESSION_TCP_HOST"), os.Getenv("SESSION_TCP_PORTS"))
	if err != nil {
		return nil, nil, err
	}
	publicURL := strings.TrimRight(os.Getenv("GATEWAY_PUBLIC_URL"), "/")
	if publicURL == "" {
		slog.Warn("GATEWAY_PUBLIC_URL is not set; chat replies will not link to the session")
	}

	config, err := ctrl.GetConfig()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load the Kubernetes config: %w", err)
	}
	for _, add := range o.KubeTypes {
		if err := add(scheme); err != nil {
			return nil, nil, fmt.Errorf("registering a deployment's Kubernetes types: %w", err)
		}
	}
	directClient, err := client.New(config, client.Options{Scheme: scheme})
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create k8s client: %w", err)
	}
	k8sClient := directClient
	var vesselReader, laggingVessels client.Reader
	if cached, err := vesselcache.New(context.Background(), config, scheme, directClient, namespace); err != nil {
		slog.Error("vessel cache unavailable; listing vessels from the API server", "error", err)
	} else {
		addCleanup(cached.Stop)
		k8sClient = cached
		vesselReader = cached.CachedReader()
		laggingVessels = cached.Reader()
	}

	credentialRefs := []poseidonv1alpha1.CredentialRef{
		{SecretRef: envutil.String("CREDENTIAL_SECRET", "poseidon-credentials")},
	}

	dbConfig := db.ConfigFromEnv(os.Getenv)
	dbConfig.Metrics = gwMetrics
	database, err := db.Open(context.Background(), dbConfig, slog.Default())
	if err != nil {
		return nil, nil, fmt.Errorf("failed to open gateway database: %w", err)
	}
	addCleanup(database.Close)

	// Before any module provisions, so its first read already sees what people saved.
	moduleSettings := modsettings.NewStore(database)
	if err := moduleSettings.Refresh(context.Background()); err != nil {
		slog.Error("module settings: first read failed; running on Helm and defaults until one succeeds", "error", err)
	}
	settingsCtx, stopSettings := context.WithCancel(context.Background())
	addCleanup(stopSettings)
	go moduleSettings.KeepFresh(settingsCtx)

	modules, err := modhost.New(modhost.Config{
		Modules: o.Modules, Getenv: os.Getenv, Log: slog.Default(), DB: database, Metrics: gwMetrics,
		Saved: moduleSettings.Module,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("invalid feature module set: %w", err)
	}
	if err := preflightModules(o.Modules, modules.EnabledIDs(), os.Getenv, slog.Default()); err != nil {
		return nil, nil, fmt.Errorf("invalid module configuration: %w", err)
	}
	if dbConfig.AutoMigrate {
		modules.Migrate(context.Background())
	}

	var podLogs kubernetes.Interface
	if logClientset, err := kubernetes.NewForConfig(config); err != nil {
		slog.Warn("failed to build clientset for env pod logs; composer logs disabled", "error", err)
	} else {
		podLogs = logClientset
	}

	podName, _ := os.Hostname()
	liveBus := fanout.New(database.Pool, podName, slog.Default())
	liveBusCtx, stopLiveBus := context.WithCancel(context.Background())
	liveBusDone := make(chan struct{})
	go func() {
		defer close(liveBusDone)
		liveBus.Run(liveBusCtx)
	}()
	// Stop liveBus before database.Close (LIFO) so Postgres LISTEN exits cleanly.
	addCleanup(func() {
		stopLiveBus()
		waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		select {
		case <-liveBusDone:
		case <-waitCtx.Done():
		}
	})

	ok = true
	return &infra{
		port:              port,
		namespace:         namespace,
		gatewayNamespace:  gatewayNamespace,
		vesselImage:       vesselImage,
		platformImage:     platformImage,
		moduleImage:       moduleImage,
		sessionBaseDomain: sessionBaseDomain,
		tcpPool:           tcpPool,
		sessionScheme:     sessionScheme,
		publicURL:         publicURL,
		gwMetrics:         gwMetrics,
		kubeConfig:        config,
		k8sClient:         k8sClient,
		vesselReader:      vesselReader,
		laggingVessels:    laggingVessels,
		podLogs:           podLogs,
		credentialRefs:    credentialRefs,
		database:          database,
		modules:           modules,
		moduleSettings:    moduleSettings,
		liveBus:           liveBus,
	}, cleanup, nil
}

func buildPacks(inf *infra) (*packs.Store, *packs.Resolver, *packs.Catalog, packs.ArchiveCache, func(), error) {
	packsStore := packs.NewStore(inf.database)
	if v, ok := os.LookupEnv("POSEIDON_PACKS_APPROVAL_PATHS"); ok {
		packsStore.ApprovalPaths = envutil.StringSliceValue(v)
	}
	packsResolver := &packs.Resolver{
		Store:   packsStore,
		Org:     strings.TrimSpace(os.Getenv("POSEIDON_PACKS_ORG")),
		Enabled: envutil.Bool("POSEIDON_PACKS_RESOLVE"),
		Pinned:  envutil.Bool("POSEIDON_PACKS_STORE"),
	}
	if (packsResolver.Enabled || packsResolver.Pinned) && packsResolver.Org == "" {
		return nil, nil, nil, nil, nil, fmt.Errorf(
			"POSEIDON_PACKS_ORG (Helm gateway.packs.org) is required while packs resolve or store is on "+
				"(POSEIDON_PACKS_RESOLVE=%t, POSEIDON_PACKS_STORE=%t)",
			packsResolver.Enabled, packsResolver.Pinned)
	}
	packCatalog := packs.LoadCatalog(envutil.String("POSEIDON_PACKS_DIR", "/packs"))
	packCatalog.SetFeatures(inf.packFeatures(inf.modules.EnabledIDs()))
	if packsResolver.Pinned {
		if imported, _ := packsStore.ImportImage(context.Background(), packCatalog); len(imported) > 0 {
			slog.Info("packs: imported image packs as rev 1", "packs", imported)
		}
		if seeded, err := packsStore.EnsureOrg(context.Background(), packsResolver.Org, packCatalog); err != nil {
			if errors.Is(err, packs.ErrInvalidPack) {
				return nil, nil, nil, nil, nil, fmt.Errorf("invalid POSEIDON_PACKS_ORG %q: %w", packsResolver.Org, err)
			}
			slog.Warn("packs: failed to initialize empty org pack; vessels wait until retried at the next start",
				"org", packsResolver.Org, "error", err)
		} else if seeded {
			slog.Info("packs: initialized empty org pack as rev 1", "pack", "org/"+packsResolver.Org)
		}
	}
	var packsCache packs.ArchiveCache
	closeCache := func() {}
	packsCfg := blobstore.ConfigFromEnv(os.Getenv, blobstore.StoreOverrides{
		Backend:       os.Getenv("POSEIDON_PACKS_BACKEND"),
		Bucket:        os.Getenv("POSEIDON_PACKS_BUCKET"),
		Prefix:        os.Getenv("POSEIDON_PACKS_PREFIX"),
		DefaultPrefix: "packs/",
	})
	if packsCfg.Bucket != "" {
		store, err := blobstore.Open(context.Background(), packsCfg)
		if err != nil {
			slog.Warn("packs: tarball cache unavailable; building from Postgres",
				"bucket", packsCfg.Bucket, "backend", packsCfg.Backend, "error", err)
		} else {
			packsCache = packs.NewBlobCache(store)
			closeCache = func() { _ = blobstore.Close(store) }
		}
	}
	return packsStore, packsResolver, packCatalog, packsCache, closeCache, nil
}

// openAttachmentStore opens the chat attachments' blob store; nil without a bucket, which refuses uploads.
func openAttachmentStore() (blobstore.Store, func(), error) {
	cfg := blobstore.ConfigFromEnv(os.Getenv, blobstore.StoreOverrides{
		Backend:       os.Getenv("POSEIDON_ATTACHMENTS_BACKEND"),
		Bucket:        os.Getenv("POSEIDON_ATTACHMENTS_BUCKET"),
		Prefix:        os.Getenv("POSEIDON_ATTACHMENTS_PREFIX"),
		DefaultPrefix: "attachments/",
	})
	if cfg.Bucket == "" {
		slog.Warn("attachments: no bucket configured (storage.bucket or storage.attachments.bucket); " +
			"chat uploads are refused")
		return nil, func() {}, nil
	}
	store, err := blobstore.Open(context.Background(), cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("attachments store (bucket %q, backend %s): %w", cfg.Bucket, cfg.Backend, err)
	}
	return store, func() { _ = blobstore.Close(store) }, nil
}

// signInWith resolves a verified login to its person in identities, refusing a recycled or taken email.
func signInWith(identities *identity.Store) auth.UserResolver {
	return func(ctx context.Context, issuer string, u *auth.User) error {
		person, err := identities.SignIn(ctx, issuer, u.Sub, u.Email, u.Name, u.EmailVerified)
		switch {
		case errors.Is(err, identity.ErrEmailBound):
			return &auth.LoginRefusal{Message: "This email address belongs to another Poseidon account. " +
				"Ask an admin for help."}
		case errors.Is(err, identity.ErrEmailUnverified):
			return &auth.LoginRefusal{Message: "Your identity provider did not verify this email address, so it cannot " +
				"sign in to an existing Poseidon account. Ask an admin for help."}
		case errors.Is(err, identity.ErrEmailTaken):
			return &auth.LoginRefusal{Message: "Your new email address is already used by another Poseidon account. " +
				"Ask an admin for help."}
		case err != nil:
			return err
		}
		u.ID, u.Email, u.Name = person.ID, person.Email, person.Name
		return nil
	}
}

// requireAuthOptOut refuses a gateway with neither OIDC nor local auth unless raw is "true".
func requireAuthOptOut(raw string) error {
	switch strings.TrimSpace(raw) {
	case "true":
		return nil
	case "", "false":
		return errors.New("no authentication configured: set OIDC_ISSUER_URL or POSEIDON_LOCAL_AUTH_ENABLED=true " +
			"(Helm: gateway.oidc or gateway.localAuth), " +
			"or POSEIDON_AUTH_DISABLED=true to run without auth for local development")
	}
	return fmt.Errorf("POSEIDON_AUTH_DISABLED must be true or false, got %q", raw)
}

func buildOIDC(
	inf *infra, identities *identity.Store, packsStore *packs.Store,
	policy *authz.Service, admins *[]string,
) (*auth.Handler, error) {
	localCfg, err := auth.LocalConfigFromEnv()
	if err != nil {
		return nil, fmt.Errorf("failed to load local auth config: %w", err)
	}
	*admins = adminsOf(envutil.StringSlice("POSEIDON_ADMINS"), localCfg)
	if localCfg != nil {
		generated := localCfg.Password == ""
		if generated {
			localCfg.Password, err = auth.LoadOrCreateLocalPassword(context.Background(), inf.k8sClient, inf.gatewayNamespace)
			if err != nil {
				return nil, err
			}
		}
		authHandler, err := auth.NewLocalHandler(*localCfg)
		if err != nil {
			return nil, fmt.Errorf("failed to initialize local auth handler: %w", err)
		}
		authHandler.SetSessionStore(auth.NewPostgresSessions(inf.database))
		authHandler.SetUserResolver(signInWith(identities))
		if generated {
			slog.Warn("local authentication enabled with the generated password in Secret "+auth.LocalPasswordSecret+
				" (quickstart/evaluation only — not recommended for production)",
				"email", localCfg.Email, "namespace", inf.gatewayNamespace)
		} else {
			slog.Warn("local authentication enabled "+
				"(quickstart/evaluation only — not recommended for production)",
				"email", localCfg.Email)
		}
		return authHandler, nil
	}

	authCfg, err := auth.ConfigFromEnv()
	if err != nil {
		return nil, fmt.Errorf("failed to load OIDC config: %w", err)
	}
	if authCfg == nil {
		if err := requireAuthOptOut(os.Getenv("POSEIDON_AUTH_DISABLED")); err != nil {
			return nil, err
		}
		policy.AuthDisabled = true
		slog.Warn("authentication DISABLED (POSEIDON_AUTH_DISABLED=true): anyone who reaches the gateway " +
			"acts as an admin. Local development only; never expose this gateway")
		return nil, nil
	}
	authHandler, err := auth.NewHandler(context.Background(), *authCfg)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize OIDC handler: %w", err)
	}
	authHandler.SetSessionStore(auth.NewPostgresSessions(inf.database))
	authHandler.SetUserResolver(signInWith(identities))
	policy.GroupsMaxAge = authCfg.Session.MaxLifetime
	if authCfg.GroupsClaim != "" {
		authHandler.SetRoleSync(func(ctx context.Context, u *auth.User, groups []string) error {
			return packsStore.SyncIdPGroups(ctx, u.ID, groups)
		})
	}
	slog.Info("OIDC authentication enabled", "issuer", authCfg.IssuerURL, "clientID", authCfg.ClientID,
		"groupsClaim", authCfg.GroupsClaim, "trustUnverifiedEmail", authCfg.TrustUnverifiedEmail)
	return authHandler, nil
}

func buildCore(inf *infra) (*coreServices, func(), error) {
	chatStore := chatstore.New(inf.database)
	chatStore.Attachments = inf.attachments
	itemStore := productitems.New(inf.database)
	packsStore, packsResolver, packCatalog, packsCache, closePacksCache, err := buildPacks(inf)
	if err != nil {
		return nil, nil, err
	}
	ok := false
	defer func() {
		if !ok {
			closePacksCache()
		}
	}()

	subjects := authz.NewSubjectCache(chatStore)
	packsStore.GroupsChanged = subjects.Forget
	bindings := &authz.PolicyHolder{}
	policy := authz.Service{Subjects: subjects, Capabilities: &authz.Capabilities{}, Bindings: bindings}
	maint := maintenance.New(inf.database, &policy)
	policy.Maintenance = maint.Check
	packsStore.Permits = func(ctx context.Context, userID string, p moduleapi.Permission) bool {
		return policy.Can(ctx, userID, p) // read at call time: buildOIDC still sets fields on policy
	}

	userCredStore := usercreds.NewStore(inf.k8sClient, inf.namespace).WithLock(inf.database.WithLock).
		WithKinds(inf.modules.CredentialKinds()...)

	agentRegistry := agents.New()
	defaultHarness, err := vesselspec.ParseHarness(os.Getenv("POSEIDON_DEFAULT_HARNESS"))
	if err != nil {
		return nil, nil, fmt.Errorf("invalid POSEIDON_DEFAULT_HARNESS: %w", err)
	}

	spawner := spawn.New(inf.database, userCredStore, chatStore, itemStore)
	spawner.Agents = agentRegistry
	spawner.DefaultHarness = defaultHarness
	spawner.Profile = inf.modules.Profile
	spawner.Paused = maint.Check

	identities := identity.NewStore(inf.database.Pool)

	vesselHooks := &vesselhooks.Hooks{Log: slog.Default(), Creds: userCredStore, Metrics: inf.gwMetrics}
	allowedNamespaces := parseAllowedNamespaces(os.Getenv("POSEIDON_VCS_ALLOWED_NAMESPACES"))

	vesselExposures, err := checkedVesselExposures(inf)
	if err != nil {
		return nil, nil, err
	}
	machines, err := machineprofile.Parse(os.Getenv("POSEIDON_VESSEL_MACHINE_PROFILES"))
	if err != nil {
		return nil, nil, fmt.Errorf("failed to parse machine profiles: %w", err)
	}
	spawner.Machines = machines

	var admins []string
	authHandler, err := buildOIDC(inf, identities, packsStore, &policy, &admins)
	if err != nil {
		return nil, nil, err
	}
	users := chatstore.Users{Store: chatStore, Identities: identities}
	accounts := web.Accounts{Store: identities}
	if authHandler != nil {
		authHandler.SetRoleResolver(func(ctx context.Context, userID string) string {
			r, err := policy.HighestRole(ctx, userID)
			if err != nil {
				return string(authz.NoRole)
			}
			return string(r)
		})
		authHandler.SetHiddenModules(hiddenModules(inf.modules, &policy))
	}

	router := &vessel.Router{
		K8s:            inf.k8sClient,
		Namespace:      inf.namespace,
		VesselImage:    inf.vesselImage,
		PlatformImage:  inf.platformImage,
		ExposedPorts:   vesselExposures,
		CredentialRefs: inf.credentialRefs,
		Creds:          userCredStore,
		StorageSize:    vesselspec.DefaultStorageSize,
		Items:          itemStore,
		Metrics:        inf.gwMetrics,
		Packs:          packsResolver,
		CreateHooks:    vesselHooks,
		Agents:         agentRegistry,
		DefaultHarness: defaultHarness,
		Profile:        inf.modules.Profile,
		Paused:         maint.Check,
		OwnChats:       chatStore.OwnChatID,
	}
	chatStore.SpecChat = vessel.SpecChat(inf.k8sClient, inf.namespace)
	router.Modules = func() ([]poseidonv1alpha1.ModuleImage, []poseidonv1alpha1.ExposedPort) {
		return vessel.ModuleVessels(inf.modules.VesselParts(), inf.moduleImage, inf.sessionBaseDomain != "")
	}
	spawner.Vessel = router.VesselByName

	imageService := promptimg.NewService(chatStore, router)
	inboundSeam := &inbound.Seam{Users: users, Chats: chatStore, Vessels: router, Files: imageService}
	streamSvc := &agent.Service{Router: router}

	podKeys := &agentapi.PodKeys{K8s: inf.k8sClient, Vessels: inf.vesselReader, Namespace: inf.namespace}
	agentAuth := &agentapi.Authenticator{K8s: inf.k8sClient, Namespace: inf.namespace, Keys: podKeys,
		Profile: inf.modules.Profile, Paused: maint.Check,
		SharedPolicy: agentapi.ResolveSharedPolicy(inf.sharedPolicy, chatStore)}
	const podKeyRotatedTopic = "podkey-rotated"
	inf.liveBus.Subscribe(podKeyRotatedTopic, func(vessel string, _ []byte) {
		podKeys.Invalidate(vessel)
	})
	actionNotes := &agentapi.ActionNotes{Chats: chatStore}
	callerIdentity := modhost.Identity{
		Sessions:  authHandler,
		Agents:    agentAuth,
		Paused:    maint.Check,
		HasAccess: policy.HasAccess,
	}
	hostRoutes := &hostroute.Routes{Own: []string{hostutil.Hostname(inf.publicURL)}}
	vaultFor := func(module string) moduleapi.SecretVault {
		return (secretvault.Vault{K8s: inf.k8sClient, Namespace: inf.gatewayNamespace, Scope: module}).Scoped()
	}
	secretsStore := secrets.NewStore(inf.k8sClient, inf.gatewayNamespace, &policy)
	secretsStore.ManagedSecret = os.Getenv("POSEIDON_ORG_ENV_SECRET")
	vcs := vcsbus.New()

	chatHub := chathub.New()
	chatHub.Relay(inf.liveBus)
	chatPoint := newChatPoint(router, chatStore, nil)
	mcpIndex := &packs.MCPIndex{Store: packsStore, Image: packCatalog.ImageTree, Resolver: packsResolver,
		Vessel: agentapi.VesselOf(router.VesselByName), SharedPolicy: agentAuth.SharedPolicy}

	inboxSources := newInboxRegistry()
	navSources := navigation.NewRegistry()
	if err := inboxSources.Register(inbox.OwnerCore, web.AccessRequestInbox(chatStore)); err != nil {
		slog.Error("inbox: access requests not registered", "err", err)
	}
	if err := inboxSources.Register(inbox.OwnerCore, web.PackProposalInbox(packsStore)); err != nil {
		slog.Error("inbox: pack proposals not registered", "err", err)
	}
	inboxService := inbox.New(inbox.Config{K8s: inf.k8sClient, Namespace: inf.namespace, Items: itemStore,
		DraftPRs: inf.modules.ResolvePRs, Sources: inboxSources, Metrics: inf.gwMetrics,
		Opens: func(ctx context.Context, userID, module string) bool {
			return policy.Can(ctx, userID, moduleapi.ViewPermissionOf(module))
		}})

	var webHandler *web.Handler
	webCfg := web.Config{
		K8s:            inf.k8sClient,
		Vessels:        inf.laggingVessels,
		Namespace:      inf.namespace,
		CredentialRefs: inf.credentialRefs,
		BaseDomain:     inf.sessionBaseDomain,
		Machines:       machines,
		DefaultHarness: defaultHarness,
		Router:         router,
		UserCreds:      userCredStore,
		ChatStore:      chatStore,
		ChatHub:        chatHub,
		Items:          itemStore,
		Images:         imageService,
		Inbox:          inboxService,
		PRViewerRoles:  inf.modules.PRViewerRoles,
		Packs:          packsResolver,
		Members:        packsStore,
		PackCatalog:    packCatalog,
		PackDecisions:  &agentapi.PackDecisions{Store: packsStore, Chats: chatPoint, Image: packCatalog.ImageTree},
		MCPIndex:       mcpIndex,
		Secrets:        secretsStore,
		Agents:         agentRegistry,
		Policy:         &policy,
		CreateHooks:    vesselHooks,
		Maintenance:    maint,
		Stop:           router,
		PodKeyInvalidator: func(vessel string) {
			podKeys.Invalidate(vessel)
			inf.liveBus.Publish(podKeyRotatedTopic, vessel, nil)
		},
		PublicURL:          inf.publicURL,
		Metrics:            inf.gwMetrics,
		SharedPolicy:       &inf.sharedPolicy,
		SharedCapabilities: inf.modules.SharedCapabilities,
		SidebarOrgRules:    inf.sidebarOrgRules,
		AccessNotify: func(ctx context.Context, email, text string) error {
			if m, ok := inf.modules.Offered(chatapi.MessengerService); ok {
				if msg, ok := m.(chatapi.Messenger); ok {
					return msg.DirectMessage(ctx, email, text)
				}
			}
			return nil
		},
		AgentProfiles: func() []web.AgentProfileSource {
			owners := inf.modules.ProfileOwners()
			out := make([]web.AgentProfileSource, 0, len(owners))
			for _, owner := range owners {
				out = append(out, web.AgentProfileSource{Module: owner.Module, Title: owner.Title, Profile: owner.Profile})
			}
			return out
		},
	}
	var vesselGate auth.VesselGate
	if authHandler != nil {
		vesselGate = func(ctx context.Context, userID, vesselName, exposure string) (bool, error) {
			if !policy.HasAccess(ctx, userID) {
				return false, nil
			}
			if maint.Check(ctx, userID) != nil {
				return false, nil
			}
			g, found, err := webHandler.Access().Vessel(ctx, userID, vesselName)
			return !found || g.Opens(exposure), err
		}
		webCfg.SessionUser = authHandler.AuthenticatedUser
		webCfg.StreamAuth = authHandler
		webCfg.WakeUser = authHandler.WakeAuthenticatedUser
		webCfg.WakeGate = vesselGate
	}

	webHandler = web.NewHandler(webCfg)
	chatPoint.Images = webHandler.ChatPoints()
	if authHandler != nil {
		authHandler.SetActivityNotifier(webHandler.TouchActivity)
		authHandler.SetVesselGate(vesselGate)
		authHandler.SetPodKey(podKeys.Key)
	}
	if err := chatPoint.AddRelay(
		agentapi.OwnerCore, agentapi.PackDecisionRelay, agentapi.IsPackDecisionPrompt,
	); err != nil {
		slog.Error("chat relay: pack decisions not declared", "err", err)
	}
	itemStore.WorkHooks().SetMetrics(inf.gwMetrics)

	// Subscribe core VCS handlers before modules.Provision so core sees events first.
	vcsCore := vcsDeps{
		chatStore:         chatStore,
		channels:          webHandler.Channels(),
		router:            router,
		sessionBaseDomain: inf.sessionBaseDomain,
		streamSvc:         streamSvc,
		vcs:               vcs,
		settled:           webHandler.ChatPoints(),
		hints:             inf.modules.Hints,
	}
	subscribeCoreVCS(vcsCore)

	chatAuthors := agentapi.ChatAuthors{Chats: chatStore, Vessel: router.VesselByName,
		Grant: func(ctx context.Context, email string, rec chatstore.ChatRecord) (bool, error) {
			g, err := webHandler.Access().Chat(ctx, email, rec)
			return g.Allowed(), err
		},
		Sends: func(ctx context.Context, email string, rec chatstore.ChatRecord) (bool, error) {
			g, err := webHandler.Access().Chat(ctx, email, rec)
			return g.Writes(), err
		}}
	router.SharedVessel = chatAuthors.SharedBeyondOwner
	maint.SharedVessel = chatAuthors.SharedBeyondOwner
	cluster := vessel.Cluster{Router: router, ControlPlane: inf.gatewayNamespace, Logs: inf.podLogs}
	if os.Getenv("POSEIDON_RUNNER_MODE") == runspec.RunnerModePod {
		cfg, err := podlayout.ParseRunPodConfig(podlayout.EnvFunc(os.Getenv), slog.Default())
		if err != nil {
			slog.Warn("k8sguard: run pod config invalid; pod-mode run pods will be refused", "err", err)
		} else {
			cluster.RunPodCfg = &cfg
		}
	}
	if kubelet, err := rest.TransportFor(inf.kubeConfig); err != nil {
		slog.Warn("no kubelet transport; modules read no node stats", "error", err)
	} else {
		cluster.Kubelet = kubelet
	}

	inf.modules.Provision(context.Background(), modhost.Services{
		Fanout:        inf.liveBus,
		Spawner:       spawner,
		Authz:         policy,
		Users:         users,
		Work:          webHandler.Work(),
		WorkHooks:     itemStore.WorkHooks(),
		Sessions:      webHandler.CoreSessions(),
		Person:        webHandler.CorePerson(),
		SessionPoints: webHandler.SessionPoints(),
		ChatPoints:    webHandler.ChatPoints(),
		Channels:      webHandler.Channels(),
		Inbound:       inboundSeam,
		Inbox:         inboxSources,
		Navigation:    navSources,
		Chats:         chatPoint,
		VCS:           vcs,
		Cluster:       cluster,
		Vessels:       vesselHooks,
		Vault:         vaultFor,
		PersonCredentials: func(prefix string, legacyKeys ...string) moduleapi.PersonCredentials {
			return userCredStore.ModuleKeys(prefix).WithLegacyKeys(legacyKeys...)
		},
		CredentialPoints: webHandler.CredentialPoints(),
		ChatAuthors:      chatAuthors,
		PackMCP:          mcpIndex,
		Secrets:          secretsStore,
		Hosts:            hostRoutes,
		Identity:         callerIdentity,
		Runners: runnerapi.Runners{
			Auth: &runnerapi.Authenticator{K8s: inf.k8sClient, Namespace: inf.namespace}, Vessels: router,
		},
		VCSProvider: vcsProvider{
			d: vcsCore, users: users,
			allowedNamespaces: allowedNamespaces, k8s: inf.k8sClient, namespace: inf.namespace,
		},
		Conversations: spawn.Conversations{Sessions: router, Chats: chatStore, Items: itemStore},
		Agents:        agentRegistry,
		Keys:          userCredStore,
		Memory:        packs.MemoryPoint{Store: packsStore},
	})
	inboxSources.Seal()
	navSources.Seal()
	vesselHooks.Seal()
	agentRegistry.Seal()

	if len(agentRegistry.ServingHarnesses()) == 0 {
		slog.Warn("agents: no agent harness module is enabled; vessel spawns will fail until one is enabled " +
			"(set modules.<id>.enabled=true in Helm or list it in POSEIDON_MODULES_ENABLED, and set POSEIDON_DEFAULT_HARNESS)")
	}
	if defaultHarness == "" {
		slog.Warn("agents: POSEIDON_DEFAULT_HARNESS is unset; a spawn that names no harness is refused")
	}

	if defaultHarness != "" {
		se := agentRegistry.Check(moduleapi.AgentSelection{Harness: string(defaultHarness)})
		if se != nil && se.Code == "invalid_harness" {
			return nil, nil, fmt.Errorf("POSEIDON_DEFAULT_HARNESS %q: no compiled-in module declares it", defaultHarness)
		}
	}

	spaConfig := web.RuntimeConfig{
		OTLPEndpoint:       strings.TrimSpace(envutil.String("POSEIDON_BROWSER_OTLP_ENDPOINT", "")),
		ResourceAttributes: os.Getenv(obs.ResourceAttributesEnv),
		Modules:            inf.modules.EnabledIDs(),
		DefaultHarness:     string(defaultHarness),
	}
	for _, id := range agentRegistry.ServingHarnesses() {
		spaConfig.Harnesses = append(spaConfig.Harnesses, web.RuntimeHarness{ID: id, DefaultModel: agents.DefaultModel(id)})
	}

	ok = true
	return &coreServices{
		accounts:          accounts,
		chatStore:         chatStore,
		itemStore:         itemStore,
		packsStore:        packsStore,
		packsCache:        packsCache,
		packCatalog:       packCatalog,
		userCredStore:     userCredStore,
		agentRegistry:     agentRegistry,
		vesselHooks:       vesselHooks,
		allowedNamespaces: allowedNamespaces,
		authHandler:       authHandler,
		router:            router,
		chatHub:           chatHub,
		chatPoint:         chatPoint,
		agentAuth:         agentAuth,
		actionNotes:       actionNotes,
		hostRoutes:        hostRoutes,
		secretsStore:      secretsStore,
		vcs:               vcs,
		navSources:        navSources,
		webHandler:        webHandler,
		spaConfig:         spaConfig,
		bindings:          bindings,
		admins:            admins,
		policy:            &policy,
	}, closePacksCache, nil
}

func mountRoutes(inf *infra, core *coreServices, o Options) http.Handler {
	mux := &routeMux{ServeMux: http.NewServeMux()}

	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		type healthDB struct {
			Reachable bool `json:"reachable"`
		}
		type healthMigrations struct {
			Version uint `json:"version"`
			Dirty   bool `json:"dirty"`
		}
		type healthResponse struct {
			Status           string                            `json:"status"`
			DB               healthDB                          `json:"db"`
			Migrations       *healthMigrations                 `json:"migrations,omitempty"`
			Modules          map[string]modhost.MigrationState `json:"modules,omitempty"`
			ModuleSearchPath string                            `json:"moduleSearchPath,omitempty"`
			UnknownModules   []string                          `json:"unknownModules,omitempty"`
		}
		const healthStatusDegraded = "degraded"
		hctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		resp := healthResponse{Status: "ok", UnknownModules: inf.modules.UnknownEnabled()}
		if len(resp.UnknownModules) > 0 {
			resp.Status = healthStatusDegraded
		}
		if state, err := inf.database.Health(hctx); err != nil {
			resp.Status = healthStatusDegraded
			slog.Warn("health: database check failed", "err", err)
		} else {
			resp.DB.Reachable = true
			resp.Migrations = &healthMigrations{Version: state.Version, Dirty: state.Dirty}
			if state.Dirty {
				resp.Status = healthStatusDegraded
			}
			resp.Modules = inf.modules.MigrationStates(hctx)
			for _, m := range resp.Modules {
				if m.Dirty || m.Error != "" {
					resp.Status = healthStatusDegraded
				}
			}
			resp.ModuleSearchPath = inf.modules.SearchPathState()
			if resp.ModuleSearchPath != "" && resp.ModuleSearchPath != "ok" {
				resp.Status = healthStatusDegraded
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(resp)
	})

	// Unauthenticated 404 fallback so unhandled webhook paths don't hit OIDC login redirects.
	mux.HandleFunc("/webhook/", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})

	prOpener := inf.modules.PROpener()
	snapshotHandler := registerAgentRoutes(mux, agentDeps{
		sidebarRules:      core.webHandler.ServeSidebarRulesFor,
		prOpener:          prOpener,
		allowedNamespaces: core.allowedNamespaces,
		chatHub:           core.chatHub,
		packsStore:        core.packsStore,
		packsCache:        core.packsCache,
		packCatalog:       core.packCatalog,
		agentAuth:         core.agentAuth,
		chatStore:         core.chatStore,
		vcsTokens:         inf.modules.WorkloadTokens,
		itemStore:         core.itemStore,
		k8sClient:         inf.k8sClient,
		namespace:         inf.namespace,
		sessionBaseDomain: inf.sessionBaseDomain,
		tcpPool:           inf.tcpPool,
		database:          inf.database,
		sessionScheme:     inf.sessionScheme,
		router:            core.router,
		vcs:               core.vcs,
		secretsStore:      core.secretsStore,
		userCredStore:     core.userCredStore,
		agents:            core.agentRegistry,
		notes:             core.actionNotes,
		chatPoint:         core.chatPoint,
		chatExt:           core.webHandler.ChatPoints(),
		channels:          core.webHandler.Channels(),
		features:          inf.modules.EnabledIDs(),
	})

	csrf := http.NewCrossOriginProtection()

	if core.authHandler != nil {
		mux.Handle("/auth/login", csrf.Handler(http.HandlerFunc(core.authHandler.HandleLogin)))
		mux.HandleFunc("/auth/callback", core.authHandler.HandleCallback)
		mux.HandleFunc(auth.VerifyPathPrefix, core.authHandler.HandleVerify)
		mux.Handle("/auth/logout", csrf.Handler(http.HandlerFunc(core.authHandler.HandleLogout)))
		mux.HandleFunc("/api/auth/user", core.authHandler.HandleUserInfo)
	}

	passthrough := func(next http.Handler) http.Handler { return next }
	apiAuth, pageAuth := passthrough, passthrough
	if core.authHandler != nil {
		apiAuth = core.authHandler.RequireAuthAPI
		pageAuth = core.authHandler.RequireAuth
	}
	// The SPA stays reachable so it can show non-admins the maintenance page and ungranted users the no-access screen.
	spaAuth := pageAuth
	apiAuth = chain(csrf.Handler, chain(apiAuth, chain(core.webHandler.MaintenanceGate,
		chain(core.webHandler.AccessGate, limitAPIBody))))
	pageAuth = chain(csrf.Handler, chain(pageAuth, chain(core.webHandler.MaintenanceGate, core.webHandler.AccessGate)))

	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, apiAuth(h)) }

	api("/api/sessions", core.webHandler.HandleSessions)
	api("/api/sessions/", core.webHandler.HandleSessions)
	api("/api/sidebar", core.webHandler.HandleSidebar)
	api("/api/sidebar/rules", core.webHandler.HandleSidebarRules)
	api("/api/chats", core.webHandler.HandleChats)
	api("/api/chats/", core.webHandler.HandleChats)
	api("/api/user/credentials", core.webHandler.HandleUserCredentials)
	api("/api/shared/credentials", core.webHandler.HandleSharedCredentials)
	api("/api/shared/credentials/", core.webHandler.HandleSharedCredentials)
	api("/api/user/avatar", core.webHandler.HandleUserAvatar)
	api("/api/user/accounts", core.accounts.HandleAccounts)
	api("/api/user/accounts/codes", core.accounts.HandleCodes)
	api("/api/users", core.webHandler.HandleUsers)
	api("/api/machines", core.webHandler.HandleMachines)
	api("/api/users/avatar", core.webHandler.HandleUserAvatars)
	api("/api/users/avatars", core.webHandler.HandleUserAvatars)
	api("/api/inbox", core.webHandler.HandleInbox)
	api("GET /api/navigation", (&navigation.Service{
		Registry: core.navSources,
		Metrics:  inf.gwMetrics,
		Viewer:   web.DashboardViewer,
		Permits: func(ctx context.Context, v moduleapi.Viewer, module string) bool {
			return core.policy.Can(ctx, v.UserID, moduleapi.ViewPermissionOf(module))
		},
	}).ServeHTTP)
	access := web.Access{Catalog: core.permissions, Bindings: core.bindings, Policy: core.policy,
		Subjects: core.chatStore.Subjects}
	api("GET /api/access/catalog", access.HandleCatalog)
	api("GET /api/access/roles", access.HandleRoles)
	api("GET /api/access/bindings", access.HandleBindings)
	api("GET /api/access/people", access.HandlePeople)
	settings := modsettings.Handler{Store: inf.moduleSettings, Modules: inf.settingsModules, Getenv: os.Getenv,
		Policy: core.policy}
	api("GET /api/settings/modules", settings.List)
	api("PUT /api/settings/modules/{id}", settings.Save)
	api("/api/secrets", core.webHandler.HandleSecrets)
	api("/api/secrets/", core.webHandler.HandleSecrets)
	api("/api/packs", core.webHandler.HandlePacks)
	api("/api/packs/", core.webHandler.HandlePackFile)
	api("/api/agent-profiles", core.webHandler.HandleAgentProfiles)
	api("/api/agent-profiles/", core.webHandler.HandleAgentProfiles)
	api("/api/user/profile", core.webHandler.HandleUserProfile)
	api("/api/user/shared-policy", core.webHandler.HandleUserSharedPolicy)
	api("/api/maintenance", core.webHandler.HandleMaintenance)

	mux.Handle("/sessions/", pageAuth(http.HandlerFunc(core.webHandler.HandleProxy)))
	dist := o.Web
	if dist == nil {
		dist = web.Dist()
	}
	pwa := web.PWAAssetHandler(dist)
	for _, p := range web.PWAFiles {
		mux.Handle(p, pwa)
	}
	mux.Handle("/build-id", web.BuildIDHandler(dist))

	// Modules mount against every core pattern so collisions fail cleanly instead of panicking.
	inf.modules.Mount(mux.ServeMux, modhost.Surfaces{
		Dashboard: apiAuth,
		Agent:     core.agentAuth.Middleware,
		Page:      pageAuth,
		Notes:     core.actionNotes,
		Core:      mux.patterns,
		Reserved:  hostroute.ReservedGatewayPaths(),
		Open:      web.OpenSubtrees(),
	})
	inf.modules.AllowCrossOriginPosts(csrf)
	runningIDs := inf.modules.RunningIDs()
	core.packCatalog.SetFeatures(inf.packFeatures(slices.Clone(runningIDs)))
	snapshotHandler.Features = slices.Clone(runningIDs)
	core.spaConfig.Modules = slices.Clone(runningIDs)
	core.spaConfig.FailedModules = inf.modules.FailedIDs()
	mux.Handle("/", spaAuth(web.SPAHandler(dist, core.spaConfig)))
	err := core.packsStore.SeedProfiles(context.Background(), inf.modules.Profiles(), core.packCatalog.ImageTree)
	if err != nil {
		slog.Error("packs: seeding module profiles failed; their spawns fail until a pack holds them", "err", err)
	}

	rootHandler := ingressErrorMiddleware(core.webHandler, obs.RouteTagged(mux.ServeMux, inf.gwMetrics))
	rootHandler = core.hostRoutes.Wrap(rootHandler)
	if core.authHandler != nil {
		core.authHandler.SetModuleHosts(core.hostRoutes.ServesHost)
		rootHandler = core.authHandler.ServeHandoff(rootHandler)
	}
	return obs.SuppressWhen(
		obs.TracedHandler(obs.ClientGone(rootHandler), "poseidon-gateway", "/health"),
		func(r *http.Request) bool {
			return isIngressErrorReplay(r) || strings.HasPrefix(r.URL.Path, auth.VerifyPathPrefix)
		},
	)
}

func runHTTP(ctx context.Context, inf *infra, core *coreServices, handler http.Handler) error {
	workersCtx, stopWorkers := context.WithCancel(context.Background())
	workersDone := make(chan struct{})
	go func() {
		defer close(workersDone)
		leases, err := kubernetes.NewForConfig(inf.kubeConfig)
		if err != nil {
			slog.Error("leader election unavailable; background workers not started", "error", err)
			return
		}
		podName, _ := os.Hostname()
		leader.Run(workersCtx, leases, inf.gatewayNamespace, workersLease, podName, slog.Default(),
			func(ctx context.Context) {
				startBackgroundWorkers(ctx, workerDeps{
					config:      inf.kubeConfig,
					database:    inf.database,
					itemStore:   core.itemStore,
					vesselHooks: core.vesselHooks,
					router:      core.router,
					chatStore:   core.chatStore,
					chatPoint:   core.chatPoint,
					k8sClient:   inf.k8sClient,
					namespace:   inf.namespace,
				})
				go authz.WriteStatusWhileLeading(ctx, inf.k8sClient, inf.gatewayNamespace, core.bindings)
				waitWorkers := inf.modules.StartWorkers(ctx)
				if core.authHandler != nil {
					go core.authHandler.RunRevalidation(ctx)
				}
				<-ctx.Done()
				waitWorkers()
			})
	}()

	slog.Info("poseidon gateway starting",
		"port", inf.port,
		"namespace", inf.namespace,
		"gatewayNamespace", inf.gatewayNamespace,
		"vesselImage", inf.vesselImage,
	)
	stopWebhook, err := serveAdmission(ctx, inf, core)
	if err != nil {
		stopWorkers()
		return err
	}
	defer stopWebhook()
	srv := &http.Server{
		Addr:              ":" + inf.port,
		ReadHeaderTimeout: 30 * time.Second,
	}
	srv.Handler = endStreamsOnShutdown(srv, handler)
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		slog.Info("shutdown signal received, draining")
		stopWorkers()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			slog.Error("graceful shutdown incomplete", "error", err)
			_ = srv.Close()
		}
	}()
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		stopWorkers()
		return fmt.Errorf("server failed: %w", err)
	}
	<-shutdownDone
	waitCtx, cancelWait := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelWait()
	select {
	case <-workersDone:
	case <-waitCtx.Done():
	}
	slog.Info("poseidon gateway stopped")
	return nil
}

// chain puts gate inside outer, the auth that sets the user gate reads.
func chain(outer, gate func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler { return outer(gate(next)) }
}

const defaultMaxAPIBodyBytes = 4 << 20

// limitAPIBody caps request bodies on /api/* unless the route enforces its own larger limit.
func limitAPIBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil && r.Body != http.NoBody && !hasOwnLargerBodyCap(r.URL.Path) {
			r.Body = http.MaxBytesReader(w, r.Body, defaultMaxAPIBodyBytes)
		}
		next.ServeHTTP(w, r)
	})
}

func hasOwnLargerBodyCap(path string) bool {
	return path == "/api/chats/images" ||
		strings.HasPrefix(path, "/api/packs/") ||
		strings.HasPrefix(path, "/api/agent-profiles/")
}

// ingressErrorMiddleware routes Envoy Gateway wake replays to HandleIngressError.
func ingressErrorMiddleware(webHandler *web.Handler, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isIngressErrorReplay(r) {
			webHandler.HandleIngressError(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// isIngressErrorReplay reports whether Envoy Gateway replayed a 5xx to the wake path.
func isIngressErrorReplay(r *http.Request) bool {
	return r.URL.Path == web.WakePath
}

// parseAllowedNamespaces parses POSEIDON_VCS_ALLOWED_NAMESPACES (comma-separated namespaces).
func parseAllowedNamespaces(raw string) []string {
	var out []string
	for part := range strings.SplitSeq(raw, ",") {
		if ns := strings.Trim(strings.TrimSpace(part), "/"); ns != "" {
			out = append(out, ns)
		}
	}
	return out
}

// hiddenModules lists the running modules a person lacks "<id>.view" on, for the dashboard to leave out.
func hiddenModules(modules *modhost.Host, policy *authz.Service) func(ctx context.Context, userID string) []string {
	return func(ctx context.Context, userID string) []string {
		var hidden []string
		for _, id := range modules.RunningIDs() {
			if !policy.Can(ctx, userID, moduleapi.ViewPermissionOf(id)) {
				hidden = append(hidden, id)
			}
		}
		return hidden
	}
}

// watchAccess builds the permission catalog from the enabled modules and keeps the roles and bindings in the
// gateway's namespace compiled against it; it returns once the first policy is in place.
func watchAccess(ctx context.Context, inf *infra, core *coreServices) error {
	catalog, err := authz.BuildCatalog(authz.CorePermissions, inf.modules.EnabledManifests())
	if err != nil {
		return err
	}
	restricted, err := authz.ParseRestricted(os.Getenv("POSEIDON_AUTHZ_RESTRICTED"))
	if err != nil {
		return fmt.Errorf("POSEIDON_AUTHZ_RESTRICTED: %w", err)
	}
	for _, p := range catalog.Restrict(restricted) {
		slog.Warn("authz: ignoring a restricted entry", "problem", p.String())
	}
	core.permissions = catalog
	return authz.Watch(ctx, inf.kubeConfig, scheme, inf.gatewayNamespace, catalog, core.admins, core.bindings)
}

// serveAdmission serves the roles and bindings admission webhook over TLS when POSEIDON_AUTHZ_WEBHOOK_CERT_DIR
// holds its certificate, reloading it as it rotates; the returned func stops it.
func serveAdmission(ctx context.Context, inf *infra, core *coreServices) (func(), error) {
	dir := strings.TrimSpace(os.Getenv("POSEIDON_AUTHZ_WEBHOOK_CERT_DIR"))
	if dir == "" {
		return func() {}, nil
	}
	watcher, err := certwatcher.New(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key"))
	if err != nil {
		return nil, fmt.Errorf("authz webhook certificate: %w", err)
	}
	watchCtx, stopWatch := context.WithCancel(ctx)
	go func() {
		if err := watcher.Start(watchCtx); err != nil {
			slog.Error("authz webhook certificate watch stopped", "error", err)
		}
	}()
	mux := http.NewServeMux()
	mux.Handle("POST "+admit.Path,
		admit.Handler{Catalog: core.permissions, RoleValid: roleValid(inf.k8sClient, core.permissions)})
	srv := &http.Server{
		Addr:              ":" + envutil.String("POSEIDON_AUTHZ_WEBHOOK_PORT", "9443"),
		ReadHeaderTimeout: 10 * time.Second,
		Handler:           mux,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: watcher.GetCertificate},
	}
	go func() {
		if err := srv.ListenAndServeTLS("", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("authz webhook server failed; role changes wait until it answers", "error", err)
		}
	}()
	return func() {
		stopWatch()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}, nil
}

// roleValid reads a role from the API server, so a binding applied right after its role is not refused.
func roleValid(k8s client.Client, c *authz.Catalog) func(ctx context.Context, namespace, name string) (bool, error) {
	return func(ctx context.Context, namespace, name string) (bool, error) {
		var role poseidonv1alpha1.PoseidonRole
		if err := k8s.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, &role); err != nil {
			return false, client.IgnoreNotFound(err)
		}
		return len(c.ValidateRole(&role)) == 0, nil
	}
}

// packFeatures are the features the pack catalog gates on: the module ids, plus exposures while vessels get
// any, from session subdomains and the dev stack's or a running module's ports, or can take a TCP port.
func (inf *infra) packFeatures(ids []string) []string {
	if inf.sessionBaseDomain == "" {
		return ids
	}
	devStack, _ := vesselspec.Exposures(inf.sessionBaseDomain, os.Getenv("POSEIDON_VESSEL_EXPOSED_PORTS"))
	_, modulePorts := vessel.ModuleVessels(inf.modules.VesselParts(), inf.moduleImage, true)
	if len(devStack)+len(modulePorts) == 0 && inf.tcpPool.Host == "" {
		return ids
	}
	return append(ids, pkgpacks.FeatureExposures)
}

// checkedVesselExposures reads the dev stack's exposures and refuses a module set whose vessel images or
// exposures a Vessel CR cannot hold.
func checkedVesselExposures(inf *infra) ([]poseidonv1alpha1.ExposedPort, error) {
	exposures, err := vesselspec.Exposures(inf.sessionBaseDomain, os.Getenv("POSEIDON_VESSEL_EXPOSED_PORTS"))
	if err != nil {
		return nil, fmt.Errorf("vessel exposures: %w", err)
	}
	images, ports := vessel.ModuleVessels(inf.modules.VesselParts(), inf.moduleImage, inf.sessionBaseDomain != "")
	if err := vesselspec.CheckVesselLimits(len(images), exposures, ports); err != nil {
		return nil, fmt.Errorf("vessel modules: %w", err)
	}
	return exposures, nil
}
