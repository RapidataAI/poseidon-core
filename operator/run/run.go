/*
Copyright 2026 Rapidata AG.
SPDX-License-Identifier: MIT
*/

package run

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"flag"
	"net/url"
	"os"
	"strings"
	"time"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/yaml"

	"github.com/go-logr/logr"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/operator/internal/controller"
	"github.com/RapidataAI/poseidon-core/pkg/envutil"
	"github.com/RapidataAI/poseidon-core/pkg/harness"
	"github.com/RapidataAI/poseidon-core/pkg/hostutil"
	"github.com/RapidataAI/poseidon-core/pkg/machineprofile"
	"github.com/RapidataAI/poseidon-core/pkg/obs"
	"github.com/RapidataAI/poseidon-core/pkg/podlayout"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
	// +kubebuilder:scaffold:imports
)

// Options are what a deployment compiles into its operator.
type Options struct {
	// KubeTypes runs before the manager constructs clients and caches.
	KubeTypes []func(*runtime.Scheme) error
	// Controllers register deployment controllers before the manager starts.
	Controllers []func(ctrl.Manager) error
	// Harnesses are the agents the operator drives; a vessel naming any other, or none, gets no prompts.
	Harnesses []harness.Harness
	// CredentialRepairers re-point a Vessel's credential refs whose keys are gone, before each pod build.
	CredentialRepairers []CredentialRepairer
}

// CredentialRepairer re-points a Vessel's credential refs whose keys are gone, reporting whether it updated the spec.
type CredentialRepairer = controller.CredentialRepairer

var setupLog = ctrl.Log.WithName("setup")

func buildScheme(o Options) (*runtime.Scheme, error) {
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(poseidonv1alpha1.AddToScheme(scheme))
	// +kubebuilder:scaffold:scheme
	for _, add := range o.KubeTypes {
		if err := add(scheme); err != nil {
			return nil, err
		}
	}
	return scheme, nil
}

// Main runs the operator with the harnesses a deployment compiles in; it returns the process exit code.
//
// nolint:gocyclo
func Main(o Options) int {
	var metricsAddr string
	var metricsCertPath, metricsCertName, metricsCertKey string
	var enableLeaderElection bool
	var probeAddr string
	var secureMetrics bool
	var enableHTTP2 bool
	var tlsOpts []func(*tls.Config)
	flag.StringVar(&metricsAddr, "metrics-bind-address", "0", "The address the metrics endpoint binds to. "+
		"Use :8443 for HTTPS or :8080 for HTTP, or leave as 0 to disable the metrics service.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.BoolVar(&secureMetrics, "metrics-secure", true,
		"If set, the metrics endpoint is served securely via HTTPS. Use --metrics-secure=false to use HTTP instead.")
	flag.StringVar(&metricsCertPath, "metrics-cert-path", "",
		"The directory that contains the metrics server certificate.")
	flag.StringVar(&metricsCertName, "metrics-cert-name", "tls.crt", "The name of the metrics server certificate file.")
	flag.StringVar(&metricsCertKey, "metrics-cert-key", "tls.key", "The name of the metrics server key file.")
	flag.BoolVar(&enableHTTP2, "enable-http2", false,
		"If set, HTTP/2 will be enabled for the metrics server")
	flag.Parse()

	// The logr bridge carries controller-runtime's WithName/WithValues straight
	// into slog attributes, and V(1) lands below info — so the reconciler's debug
	// chatter stops shipping unless POSEIDON_LOG_LEVEL says otherwise.
	ctrl.SetLogger(logr.FromSlogHandler(obs.Logger("poseidon-operator").Handler()))

	// OTLP metrics push (fire-and-forget; a collector outage drops batches and
	// never blocks a reconcile). The Prometheus bridge feeds controller-runtime's
	// existing registry — reconcile counts, latency, workqueue depth — over the
	// same connection, so no scrape infrastructure exists anywhere. The /metrics
	// endpoint (when --metrics-bind-address is set) stays available for local
	// debugging; OTLP is the production transport.
	metricsCtx := context.Background()
	logsHandle, err := obs.SetupLogs(metricsCtx, "poseidon-operator")
	if err != nil {
		setupLog.Error(err, "Failed to set up log export")
		return 1
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(metricsCtx, 10*time.Second)
		defer cancel()
		if err := logsHandle.Shutdown(shutdownCtx); err != nil {
			setupLog.Error(err, "log export shutdown flush failed")
		}
	}()
	metricsHandle, err := obs.SetupMetrics(metricsCtx, "poseidon-operator",
		obs.WithPrometheusBridge(ctrlmetrics.Registry))
	if err != nil {
		setupLog.Error(err, "Failed to set up metrics")
		return 1
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(metricsCtx, 10*time.Second)
		defer cancel()
		if err := metricsHandle.Shutdown(shutdownCtx); err != nil {
			setupLog.Error(err, "metrics shutdown flush failed")
		}
	}()
	operatorMetrics, err := obs.NewOperatorMetrics(metricsHandle.Provider)
	if err != nil {
		setupLog.Error(err, "Failed to build metric instruments")
		return 1
	}

	// OTLP trace push, over the same connection metrics use. A Vessel lives for
	// hours, so nothing here traces a session: what the operator emits are bounded
	// spans for the events that have a duration worth measuring, and only for a
	// reconcile that acted or failed. Metrics count every reconcile; spans explain
	// the ones that did something.
	tracesHandle, err := obs.SetupTraces(metricsCtx, "poseidon-operator")
	if err != nil {
		setupLog.Error(err, "Failed to set up traces")
		return 1
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(metricsCtx, 10*time.Second)
		defer cancel()
		if err := tracesHandle.Shutdown(shutdownCtx); err != nil {
			setupLog.Error(err, "traces shutdown flush failed")
		}
	}()
	operatorTracer, err := obs.NewOperatorTracer(tracesHandle.Provider)
	if err != nil {
		setupLog.Error(err, "Failed to build the tracer")
		return 1
	}

	// if the enable-http2 flag is false (the default), http/2 should be disabled
	// due to its vulnerabilities. More specifically, disabling http/2 will
	// prevent from being vulnerable to the HTTP/2 Stream Cancellation and
	// Rapid Reset CVEs. For more information see:
	// - https://github.com/advisories/GHSA-qppj-fm5r-hxr3
	// - https://github.com/advisories/GHSA-4374-p667-p6c8
	disableHTTP2 := func(c *tls.Config) {
		setupLog.Info("Disabling HTTP/2")
		c.NextProtos = []string{"http/1.1"}
	}

	if !enableHTTP2 {
		tlsOpts = append(tlsOpts, disableHTTP2)
	}

	metricsServerOptions := metricsserver.Options{
		BindAddress:   metricsAddr,
		SecureServing: secureMetrics,
		TLSOpts:       tlsOpts,
	}

	if secureMetrics {
		// FilterProvider protects the metrics endpoint with authn/authz so
		// only authorized service accounts can scrape it.
		metricsServerOptions.FilterProvider = filters.WithAuthenticationAndAuthorization
	}

	// If --metrics-cert-path is not set, controller-runtime generates a
	// self-signed cert for the metrics server. Fine for the in-cluster
	// Prometheus scrape via RBAC; supply explicit certs in production.
	if len(metricsCertPath) > 0 {
		setupLog.Info("Initializing metrics certificate watcher using provided certificates",
			"metrics-cert-path", metricsCertPath, "metrics-cert-name", metricsCertName, "metrics-cert-key", metricsCertKey)

		metricsServerOptions.CertDir = metricsCertPath
		metricsServerOptions.CertName = metricsCertName
		metricsServerOptions.KeyName = metricsCertKey
	}

	// Strict: a misspelled selector would decode as an empty one, which admits every pod.
	var tcpFrom []networkingv1.NetworkPolicyPeer
	if err := yaml.UnmarshalStrict([]byte(os.Getenv("SESSION_TCP_FROM")), &tcpFrom); err != nil {
		setupLog.Error(err, "SESSION_TCP_FROM is not a list of NetworkPolicy peers")
		return 1
	}
	// An empty "from" in a NetworkPolicy admits everyone.
	if os.Getenv("SESSION_TCP_DOMAIN") != "" && len(tcpFrom) == 0 {
		setupLog.Error(nil, "SESSION_TCP_DOMAIN needs SESSION_TCP_FROM: who may connect to vessels' TCP ports")
		return 1
	}

	// Gateway mode reads Gateways and HTTPRoutes on every reconcile, so it serves unstructured reads from the cache.
	sessionGatewayClass := os.Getenv("SESSION_GATEWAY_CLASS")
	// The chart grants the operator only the sessions namespace (templates/operator/rbac.yaml);
	// the release one holds just its lease.
	sessionNamespace := envutil.String("VESSEL_NAMESPACE", "poseidon")
	watched := map[string]cache.Config{sessionNamespace: {}}
	scheme, err := buildScheme(o)
	if err != nil {
		setupLog.Error(err, "Failed to register deployment Kubernetes types")
		return 1
	}
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Cache:                  cache.Options{DefaultNamespaces: watched},
		Client:                 client.Options{Cache: &client.CacheOptions{Unstructured: sessionGatewayClass != ""}},
		Metrics:                metricsServerOptions,
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       envutil.String("POSEIDON_LEADER_ELECTION_ID", "poseidon-operator-leader"),
	})
	if err != nil {
		setupLog.Error(err, "Failed to start manager")
		return 1
	}

	clientset, err := kubernetes.NewForConfig(mgr.GetConfig())
	if err != nil {
		setupLog.Error(err, "unable to create clientset")
		return 1
	}

	orgCACertKeys, err := podlayout.ParseOrgCACertKeys(os.Getenv("POSEIDON_ORG_CA_CERT_KEYS"))
	if err != nil {
		setupLog.Error(err, "Ignoring the rejected keys; the write-run sidecar will not trust them")
	}

	// Node pool pinning for every agent-shaped pod (vessels and dev
	// environments). Unset leaves the scheduler free, as before. A malformed
	// value is logged and ignored rather than half-applied: a vessel on the wrong
	// pool is recoverable, an operator that won't start is an outage.
	scheduling, err := controller.ParsePodScheduling(
		os.Getenv("POSEIDON_VESSEL_NODE_SELECTOR"), os.Getenv("POSEIDON_VESSEL_TOLERATIONS"))
	if err != nil {
		setupLog.Error(err, "Failed to parse POSEIDON_VESSEL_NODE_SELECTOR / POSEIDON_VESSEL_TOLERATIONS; "+
			"agent pods will not be pinned to a node pool")
		scheduling = controller.PodScheduling{}
	}

	// Unlike the selector above, a bad profile table stops the operator: it would
	// otherwise build a GPU or highmem session as standard without anyone noticing.
	machines, err := machineprofile.Parse(os.Getenv("POSEIDON_VESSEL_MACHINE_PROFILES"))
	if err != nil {
		setupLog.Error(err, "Failed to parse machine profiles")
		return 1
	}

	// Frozen before the manager starts: a vessel must never be driven by a half-registered harness.
	if err := harness.Install(o.Harnesses...); err != nil {
		setupLog.Error(err, "Invalid harnesses")
		return 1
	}

	dindMode, err := controller.ParseDindMode(os.Getenv("POSEIDON_DIND_MODE"))
	if err != nil {
		setupLog.Error(err, "Failed to parse POSEIDON_DIND_MODE")
		return 1
	}
	dind := controller.Dind{
		Mode:  dindMode,
		Image: os.Getenv("POSEIDON_DIND_IMAGE"),
		MTU:   int(envutil.Int32("POSEIDON_DIND_MTU", 0)),
	}

	platformMount := controller.PlatformMount(
		envutil.String("POSEIDON_PLATFORM_MOUNT", string(controller.PlatformMountCopy)))

	runnerGatewayURL := os.Getenv("POSEIDON_RUNNER_GATEWAY_URL")
	if runnerGatewayURL != "" && !strings.HasPrefix(runnerGatewayURL, "https://") {
		setupLog.Error(nil, "Ignoring POSEIDON_RUNNER_GATEWAY_URL, which is not https; runners keep GATEWAY_SERVICE_URL")
		runnerGatewayURL = ""
	}
	vesselImage := envutil.String("VESSEL_IMAGE", "poseidon-os:latest")
	platformImage := envutil.String("POSEIDON_PLATFORM_IMAGE", "poseidon-platform:latest")
	var vesselModules []controller.VesselModule
	if raw := strings.TrimSpace(os.Getenv("POSEIDON_VESSEL_MODULES")); raw != "" {
		if err := json.Unmarshal([]byte(raw), &vesselModules); err != nil {
			setupLog.Error(err, "Invalid POSEIDON_VESSEL_MODULES")
			return 1
		}
	}

	// A module's vessel env may read a Secret in the sessions namespace (valueFrom.secretKeyRef).
	var extraEnv []corev1.EnvVar
	if raw := strings.TrimSpace(os.Getenv("POSEIDON_VESSEL_EXTRA_ENV")); raw != "" {
		if err := json.Unmarshal([]byte(raw), &extraEnv); err != nil {
			setupLog.Error(err, "Invalid POSEIDON_VESSEL_EXTRA_ENV")
			return 1
		}
	}
	var connectors []runspec.Connector
	if raw := strings.TrimSpace(os.Getenv(runspec.RunnerConnectorsEnv)); raw != "" {
		if err := json.Unmarshal([]byte(raw), &connectors); err != nil {
			setupLog.Error(err, "Invalid "+runspec.RunnerConnectorsEnv)
			return 1
		}
	}

	gatewayPort := envutil.Int32("GATEWAY_PORT", 0)
	baseDomain := os.Getenv("SESSION_BASE_DOMAIN")
	if err := checkVesselModules(vesselModules, baseDomain != ""); err != nil {
		setupLog.Error(err, "Invalid POSEIDON_VESSEL_MODULES")
		return 1
	}
	sessionScheme, err := hostutil.SessionScheme(os.Getenv("SESSION_SCHEME"), baseDomain)
	if err != nil {
		setupLog.Error(err, "Invalid SESSION_SCHEME")
		return 1
	}
	if gatewayPort <= 0 && baseDomain != "" && sessionGatewayClass != "" {
		setupLog.Info("WARNING: GATEWAY_PORT unset; session HTTPRoutes omit /__poseidon/wake")
	}

	mgrCtx := ctrl.SetupSignalHandler()

	if err := (&controller.VesselReconciler{
		Client:    mgr.GetClient(),
		APIReader: mgr.GetAPIReader(),
		Scheme:    mgr.GetScheme(),
		Clientset: clientset,
		Config:    mgr.GetConfig(),
		BaseCtx:   mgrCtx,
		Platform: controller.VesselPlatformConfig{
			VesselImage:         vesselImage,
			PlatformImage:       platformImage,
			ModuleImage:         envutil.String("POSEIDON_MODULE_IMAGE", "poseidon-module-{id}:latest"),
			Modules:             vesselModules,
			PlatformMount:       platformMount,
			RepinPlatformOnWake: envutil.BoolValue(envutil.String("POSEIDON_REPIN_PLATFORM_ON_WAKE", "true")),
			Dind:                dind,
		},
		Exposure: controller.ExposureSettings{
			BaseDomain:         baseDomain,
			ClusterDomain:      envutil.String("CLUSTER_DOMAIN", "cluster.local"),
			GatewayPort:        gatewayPort,
			SessionCertIssuer:  os.Getenv("SESSION_CERT_ISSUER"),
			GatewayNamespace:   os.Getenv("POSEIDON_GATEWAY_NAMESPACE"),
			GatewayClassName:   sessionGatewayClass,
			SessionGatewayName: os.Getenv("SESSION_GATEWAY_NAME"),
			Scheme:             sessionScheme,
			TCPDomain:          os.Getenv("SESSION_TCP_DOMAIN"),
			TCPFrom:            tcpFrom,
		},
		Pod: controller.VesselPodConfig{
			Scheduling:          scheduling,
			Machines:            machines,
			SessionStorageClass: os.Getenv("POSEIDON_SESSION_STORAGE_CLASS"),
			ExtraEnv:            extraEnv,
			OrgEnvSecret:        os.Getenv("POSEIDON_ORG_ENV_SECRET"),
			PullSecret:          strings.TrimSpace(os.Getenv("POSEIDON_VESSEL_PULL_SECRET")),
			OrgCACertKeys:       orgCACertKeys,
			VCSHost:             strings.TrimSpace(os.Getenv("POSEIDON_VCS_HOST")),
			VCSDefaultNamespace: strings.TrimSpace(os.Getenv("POSEIDON_VCS_DEFAULT_NAMESPACE")),
			AgentOTLPEndpoint:   os.Getenv(obs.OTLPEndpointEnv),
			Connectors:          connectors,
		},
		Callbacks: controller.VesselCallbackConfig{
			GatewayServiceURL: os.Getenv("GATEWAY_SERVICE_URL"),
			DashboardURL:      readDashboardURL(),
			RunnerGatewayURL:  runnerGatewayURL,
			RunnerPods:        os.Getenv("POSEIDON_RUNNER_MODE") == runspec.RunnerModePod,
		},
		Concurrency:   int(envutil.Int32("POSEIDON_VESSEL_CONCURRENCY", 0)),
		RetentionDays: int(envutil.Int32("POSEIDON_RETENTION_DAYS", 0)),
		Metrics:       operatorMetrics,
		Tracer:        operatorTracer,

		CredentialRepairers: o.CredentialRepairers,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "Vessel")
		return 1
	}

	// Pull-style instruments observe the fleet through the uncached APIReader —
	// one LIST per resource per export interval, and never a wait on informer
	// sync during startup.
	fleet := &controller.FleetObserver{
		Reader:     mgr.GetAPIReader(),
		Namespaces: []string{sessionNamespace},
	}
	if err := operatorMetrics.RegisterObservables(
		fleet.VesselCounts, fleet.ExposureObjects); err != nil {
		setupLog.Error(err, "Failed to register observable metrics")
		return 1
	}

	// +kubebuilder:scaffold:builder

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "Failed to set up health check")
		return 1
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "Failed to set up ready check")
		return 1
	}

	for _, register := range o.Controllers {
		if err := register(mgr); err != nil {
			setupLog.Error(err, "Failed to register deployment controller")
			return 1
		}
	}
	setupLog.Info("Starting manager")
	if err := mgr.Start(mgrCtx); err != nil {
		setupLog.Error(err, "Failed to run manager")
		return 1
	}
	return 0
}

// checkVesselModules refuses enabled modules whose vessel images or exposures no Vessel spec could hold.
func checkVesselModules(mods []controller.VesselModule, exposed bool) error {
	images := 0
	var ports []poseidonv1alpha1.ExposedPort
	for _, m := range mods {
		if !m.Enabled {
			continue
		}
		images++
		if exposed {
			ports = append(ports, m.Exposures...)
		}
	}
	return vesselspec.CheckVesselLimits(images, nil, ports)
}

// readDashboardURL is GATEWAY_PUBLIC_URL without its trailing slash, or "" when it names no host.
func readDashboardURL() string {
	raw := strings.TrimRight(os.Getenv("GATEWAY_PUBLIC_URL"), "/")
	if u, err := url.Parse(raw); err != nil || u.Host == "" {
		if raw != "" {
			setupLog.Info("GATEWAY_PUBLIC_URL names no host; vessels get no POSEIDON_SESSION_URL", "value", raw)
		}
		return ""
	}
	return raw
}
