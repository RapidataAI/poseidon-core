package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/RapidataAI/poseidon-core/gateway/modules/all"
	"github.com/RapidataAI/poseidon-core/internal/podauth"
)

// ingress.enabled renders the Envoy Gateway resources for the dashboard and session hosts.
func TestTheChartRendersEnvoyGateway(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not on PATH")
	}
	chart := chartWithoutDependencies(t)
	valuesFor := func(envoy, oidc bool) map[string]any {
		return map[string]any{
			"sessions": map[string]any{"namespace": "poseidon-sessions"},
			"gateway":  map[string]any{"oidc": map[string]any{"enabled": oidc, "issuerURL": "https://auth.example.com"}},
			"vessel":   map[string]any{"baseDomain": "poseidon.example.internal"},
			"ingress": map[string]any{
				"enabled": envoy,
				"host":    "poseidon.example.internal",
				"envoy": map[string]any{
					"service": map[string]any{
						"loadBalancerIP": "192.0.2.37",
						"annotations":    map[string]any{"cloud.google.com/load-balancer-type": "Internal"},
					},
				},
			},
		}
	}
	for _, tc := range []struct {
		name         string
		values       map[string]any
		want         []string
		absent       []string
		gatewayClass string
		wantSSO      bool
	}{
		{
			name:   "envoy disabled omits Gateway API objects",
			values: valuesFor(false, true),
			absent: []string{"GatewayClass//poseidon-envoy", "Gateway/poseidon/poseidon", "Ingress/poseidon/poseidon-gateway"},
		},
		{
			name:   "envoy enabled with OIDC",
			values: valuesFor(true, true),
			want: []string{
				"GatewayClass//poseidon-envoy", "EnvoyProxy/poseidon/poseidon-envoy",
				"Gateway/poseidon/poseidon", "HTTPRoute/poseidon/poseidon-gateway",
				"Gateway/poseidon-sessions/poseidon-sessions", "SecurityPolicy/poseidon-sessions/poseidon-sessions-sso",
				"BackendTrafficPolicy/poseidon-sessions/poseidon-sessions", "ReferenceGrant/poseidon/poseidon-gateway-from-poseidon-sessions",
				"SecurityPolicy/poseidon/poseidon-sessions-sso",
			},
			absent:       []string{"Ingress/poseidon/poseidon-gateway", "Gateway/poseidon/poseidon-sessions"},
			gatewayClass: "poseidon-envoy",
			wantSSO:      true,
		},
		{
			name: "envoy enabled with localAuth",
			values: map[string]any{
				"sessions": map[string]any{"namespace": "poseidon-sessions"},
				"gateway":  map[string]any{"replicas": 1, "localAuth": map[string]any{"enabled": true}},
				"vessel":   map[string]any{"baseDomain": "poseidon.example.internal"},
				"ingress": map[string]any{
					"enabled": true,
					"host":    "poseidon.example.internal",
					"envoy": map[string]any{
						"service": map[string]any{
							"loadBalancerIP": "192.0.2.37",
							"annotations":    map[string]any{"cloud.google.com/load-balancer-type": "Internal"},
						},
					},
				},
			},
			want: []string{
				"Gateway/poseidon-sessions/poseidon-sessions",
				"SecurityPolicy/poseidon-sessions/poseidon-sessions-sso",
			},
			absent:       []string{"Ingress/poseidon/poseidon-gateway"},
			gatewayClass: "poseidon-envoy",
			wantSSO:      true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			docs := renderChart(t, helm, chart, valuesFile(t, tc.values))
			for _, k := range tc.want {
				if _, ok := docs[k]; !ok {
					t.Errorf("the chart renders no %s", k)
				}
			}
			for _, k := range tc.absent {
				if _, ok := docs[k]; ok {
					t.Errorf("the chart renders %s", k)
				}
			}
			env := renderOperatorEnv(t, docs)
			if got := env["SESSION_GATEWAY_CLASS"]; got != tc.gatewayClass {
				t.Errorf("SESSION_GATEWAY_CLASS = %q, want %q", got, tc.gatewayClass)
			}
			if tc.gatewayClass == "" {
				return
			}
			if env["GATEWAY_PORT"] == "" {
				t.Errorf("GATEWAY_PORT unset under Envoy; wake HTTPRoute needs it")
			}
			proxy := docs["EnvoyProxy/poseidon/poseidon-envoy"]["spec"].(map[string]any)
			svc := dig(proxy, "provider", "kubernetes", "envoyService")
			if proxy["mergeGateways"] != true || svc["loadBalancerIP"] != "192.0.2.37" {
				t.Errorf("EnvoyProxy spec = %v, want mergeGateways and the VIP", proxy)
			}
			if tc.wantSSO {
				extAuth := dig(docs["SecurityPolicy/poseidon-sessions/poseidon-sessions-sso"], "spec", "extAuth")
				for _, hdr := range []string{"cookie", "X-Poseidon-Wake-Auth"} {
					if !slices.Contains(extAuth["headersToExtAuth"].([]any), any(hdr)) {
						t.Errorf("extAuth headersToExtAuth = %v, want %s among them", extAuth["headersToExtAuth"], hdr)
					}
				}
				sso := dig(extAuth, "http")
				for _, hdr := range []string{"cookie", podauth.Header, "X-Poseidon-Wake-Auth"} {
					if !slices.Contains(sso["headersToBackend"].([]any), any(hdr)) {
						t.Errorf("extAuth headersToBackend = %v, want %s among them", sso["headersToBackend"], hdr)
					}
				}
			}
			// nginx gzipped every JSON response; without a compressor Envoy sends /api/chats as ~700 KB raw.
			for _, btp := range []string{"BackendTrafficPolicy/poseidon/poseidon-gateway", "BackendTrafficPolicy/poseidon-sessions/poseidon-sessions"} {
				c, _ := docs[btp]["spec"].(map[string]any)["compressor"].([]any)
				if len(c) != 2 {
					t.Fatalf("%s compressor = %v, want Brotli and Gzip", btp, c)
				}
				// Envoy Gateway skips a compressor without its settings block (buildCompression).
				for _, e := range c {
					e := e.(map[string]any)
					if _, ok := e[strings.ToLower(e["type"].(string))]; !ok {
						t.Errorf("%s compressor %v has no %s settings block", btp, e, e["type"])
					}
				}
			}
		})
	}
}

// The TCP pool is the contract between the Gateway's listeners, the gateway's port range and its TCPRoute rights.
func TestTheChartRendersTheTCPPool(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not on PATH")
	}
	chart := chartWithoutDependencies(t)
	valuesFor := func(host, baseDomain string, firstPort int) string {
		return valuesFile(t, map[string]any{
			"sessions": map[string]any{"namespace": "poseidon-sessions"},
			"gateway":  map[string]any{"replicas": 1, "localAuth": map[string]any{"enabled": true}},
			"vessel":   map[string]any{"baseDomain": baseDomain, "sessionCertIssuer": "ca"},
			"ingress": map[string]any{"enabled": true, "host": "poseidon.example.internal", "envoy": map[string]any{
				"tcp": map[string]any{"enabled": true, "host": host, "firstPort": firstPort, "ports": 3},
			}},
		})
	}
	docs := renderChart(t, helm, chart, valuesFor("tcp.example.internal", "sessions.example.internal", 21000))
	var listeners []string
	for _, l := range dig(docs["Gateway/poseidon-sessions/poseidon-tcp"], "spec")["listeners"].([]any) {
		l := l.(map[string]any)
		listeners = append(listeners, fmt.Sprintf("%v %v", l["name"], l["port"]))
	}
	if want := []string{"tcp-21000 21000", "tcp-21001 21001", "tcp-21002 21002"}; !slices.Equal(listeners, want) {
		t.Errorf("listeners = %v, want %v", listeners, want)
	}
	class := dig(docs["Gateway/poseidon-sessions/poseidon-tcp"], "spec")["gatewayClassName"]
	proxy := dig(docs["GatewayClass//poseidon-envoy-tcp"], "spec", "parametersRef")["name"]
	if class != "poseidon-envoy-tcp" || proxy != "poseidon-envoy-tcp" {
		t.Errorf("TCP Gateway uses class %v and EnvoyProxy %v, want its own", class, proxy)
	}
	fleet := dig(docs["EnvoyProxy/poseidon/poseidon-envoy-tcp"], "spec")
	if fleet == nil {
		t.Fatal("the chart renders no EnvoyProxy for the TCP class")
	}
	if fleet["mergeGateways"] != nil {
		t.Error("the TCP fleet merges Gateways, so it would share the dashboard's address")
	}
	if got := renderOperatorEnv(t, docs)["SESSION_TCP_HOST"]; got != "tcp.example.internal" {
		t.Errorf("operator SESSION_TCP_HOST = %q", got)
	}
	gateway, _ := yaml.Marshal(docs["Deployment/poseidon/poseidon-gateway"])
	for _, want := range []string{"value: tcp.example.internal", "value: 21000-21002"} {
		if !strings.Contains(string(gateway), want) {
			t.Errorf("the gateway Deployment has no %q", want)
		}
	}
	if role, _ := yaml.Marshal(docs["Role/poseidon-sessions/poseidon-gateway-sessions"]); !strings.Contains(string(role), "tcproutes") {
		t.Error("the gateway may not write TCPRoutes")
	}
	for _, bad := range []struct {
		host, baseDomain string
		firstPort        int
		want             string
	}{
		{"", "sessions.example.internal", 21000, "ingress.envoy.tcp.host is required"},
		{"poseidon.example.internal", "sessions.example.internal", 21000, "must not be"},
		{"tcp.sessions.example.internal", "sessions.example.internal", 21000, "must not be"},
		{"example.internal", "sessions.example.internal", 21000, "must not be"},
		{"tcp.example.internal", "", 21000, "needs session hosts"},
		{"tcp.example.internal", "sessions.example.internal", 65534, "runs past 65535"},
	} {
		file := valuesFor(bad.host, bad.baseDomain, bad.firstPort)
		args := append([]string{"template", "poseidon", chart, "-f", file}, requiredChartValues...)
		if out, err := exec.Command(helm, args...).CombinedOutput(); err == nil || !strings.Contains(string(out), bad.want) {
			t.Errorf("%+v rendered (err %v), want a failure saying %q", bad, err, bad.want)
		}
	}
}

func TestChartSelfHostDefaults(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not on PATH")
	}
	chart := chartWithoutDependencies(t)
	docs := renderChart(t, helm, chart, valuesFile(t, map[string]any{
		"global":   map[string]any{"namespace": "custom-ns"},
		"sessions": map[string]any{"namespace": "custom-sessions"},
		"gateway": map[string]any{"oidc": map[string]any{"enabled": true, "issuerURL": "https://auth.example.com"},
			"annotations": map[string]any{"configmap.reloader.stakater.com/reload": "mine,cm-env"}},
		"ingress": map[string]any{"enabled": true, "host": "poseidon.example.com", "clusterIssuer": ""},
		"vessel":  map[string]any{"baseDomain": "poseidon.example.com"},
		"modules": map[string]any{"write-runs": map[string]any{"enabled": true, "env": []any{map[string]any{"name": "A",
			"valueFrom": map[string]any{"configMapKeyRef": map[string]any{"name": "cm-env", "key": "a"}}}},
			"volumes": []any{map[string]any{"name": "v", "configMap": map[string]any{"name": "cm-vol"}}}}},
		"operator": map[string]any{"annotations": map[string]any{"reloader.stakater.com/auto": "false"}},
	}))
	if got := dig(docs["Deployment/custom-ns/poseidon-gateway"], "metadata", "annotations")["configmap.reloader.stakater.com/reload"]; got != "cm-env,cm-vol,mine" {
		t.Errorf("gateway reload annotation = %v, want the configured names merged with the module's once", got)
	}
	for k, want := range map[string]any{"Deployment/custom-ns/poseidon-operator": "false", "Deployment/custom-ns/poseidon-gateway": nil} {
		if docs[k] == nil {
			t.Fatalf("%s did not render", k)
		}
		if got := dig(docs[k], "metadata", "annotations")["reloader.stakater.com/auto"]; got != want {
			t.Errorf("%s reloader annotation = %v, want %v: each Deployment carries only its own annotations", k, got, want)
		}
	}
	for _, k := range []string{"Certificate/custom-ns/poseidon-gateway-https", "Certificate/custom-sessions/poseidon-sessions-tls"} {
		if _, ok := docs[k]; ok {
			t.Errorf("empty clusterIssuer rendered %s", k)
		}
	}
	agentRoles := map[string]bool{}
	for _, doc := range docs {
		if doc["kind"] != "RoleBinding" {
			continue
		}
		for _, s := range doc["subjects"].([]any) {
			if s.(map[string]any)["name"] == "poseidon-agent" {
				agentRoles[doc["roleRef"].(map[string]any)["name"].(string)] = true
			}
		}
	}
	for k, doc := range docs {
		meta := doc["metadata"].(map[string]any)
		if doc["kind"] != "Role" || meta["namespace"] != "custom-sessions" || !agentRoles[meta["name"].(string)] {
			continue
		}
		for _, rule := range doc["rules"].([]any) {
			if slices.Contains(rule.(map[string]any)["resources"].([]any), any("vessels")) {
				t.Errorf("%s lets a vessel read every user's Vessel CR", k)
			}
		}
	}
	pod := dig(docs["Deployment/custom-ns/poseidon-operator"], "spec", "template", "spec")
	env := map[string]string{}
	for _, c := range pod["containers"].([]any) {
		for _, e := range c.(map[string]any)["env"].([]any) {
			e := e.(map[string]any)
			if v, ok := e["value"].(string); ok {
				env[e["name"].(string)] = v
			}
		}
	}
	if !strings.Contains(env["GATEWAY_SERVICE_URL"], "poseidon-gateway.custom-ns.svc.") {
		t.Errorf("GATEWAY_SERVICE_URL = %q, want custom-ns", env["GATEWAY_SERVICE_URL"])
	}
	if env["VESSEL_NAMESPACE"] != "custom-sessions" {
		t.Errorf("VESSEL_NAMESPACE = %q, want custom-sessions", env["VESSEL_NAMESPACE"])
	}
	for _, rule := range docs["ClusterRole//poseidon-operator"]["rules"].([]any) {
		if res := rule.(map[string]any)["resources"].([]any); slices.Contains(res, any("secrets")) || slices.Contains(res, any("pods")) {
			t.Errorf("operator ClusterRole grants %v cluster-wide", res)
		}
	}
	for _, k := range []string{"Role/custom-ns/poseidon-operator", "Role/custom-sessions/poseidon-operator",
		"RoleBinding/custom-ns/poseidon-operator", "RoleBinding/custom-sessions/poseidon-operator"} {
		if docs[k] == nil {
			t.Errorf("the chart renders no %s", k)
		}
	}
	// The release namespace holds the gateway's Secrets; the operator needs only its leader lease there.
	releaseRules, _ := docs["Role/custom-ns/poseidon-operator"]["rules"].([]any)
	for _, rule := range releaseRules {
		if res := rule.(map[string]any)["resources"].([]any); !slices.Contains(res, any("leases")) && !slices.Contains(res, any("events")) {
			t.Errorf("operator Role in the release namespace grants %v", res)
		}
	}
	if env["POSEIDON_DIND_MODE"] != "gvisor" {
		t.Errorf("POSEIDON_DIND_MODE = %q, want gvisor: privileged dind is root on the node", env["POSEIDON_DIND_MODE"])
	}
	for _, rule := range docs["ClusterRole//poseidon-gateway"]["rules"].([]any) {
		for _, bad := range []string{"vessels", "devices", "pods", "pods/log", "persistentvolumeclaims", "configmaps"} {
			if slices.Contains(rule.(map[string]any)["resources"].([]any), any(bad)) {
				t.Errorf("gateway ClusterRole grants %s cluster-wide", bad)
			}
		}
	}
	for _, k := range []string{
		"Role/custom-sessions/poseidon-gateway-sessions",
		"RoleBinding/custom-sessions/poseidon-gateway-sessions",
		"Role/custom-ns/poseidon-gateway-configmaps",
		"RoleBinding/custom-ns/poseidon-gateway-configmaps",
	} {
		if docs[k] == nil {
			t.Errorf("the chart renders no %s", k)
		}
	}
	if sa := docs["ServiceAccount/custom-sessions/poseidon-agent"]; sa["automountServiceAccountToken"] != false {
		t.Errorf("poseidon-agent automountServiceAccountToken = %v, want false by default", sa["automountServiceAccountToken"])
	}
}

func dig(m map[string]any, keys ...string) map[string]any {
	for _, k := range keys {
		m, _ = m[k].(map[string]any)
	}
	return m
}

// renderChart renders every template, keyed Kind/namespace/name.
// requiredChartValues are what every install must set; the chart fails to render without them.
var requiredChartValues = []string{"--set", "gateway.packs.org=test", "--set", "gateway.publicURL=https://poseidon.test",
	"--set-json", "modules.compiled=" + compiledForTests()}

// fixtureModules are the out-of-tree ids the chart tests switch on; a deployment's generated values list its own.
var fixtureModules = []string{"acme", "notes", "notes-calendar", "notes-mail", "sample", "sketches", "codex", "weather", "apps", "off", "mcp-server"}

// chartValuesFor is the values a render of file sets on top of it: a deployment's own values name its modules but
// not modules.compiled, which its generated file carries, so the compiled list here includes every id file names.
func chartValuesFor(t *testing.T, file string) []string {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Modules map[string]any `yaml:"modules"`
	}
	if err := yaml.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if _, ok := v.Modules["compiled"]; ok {
		return requiredChartValues[:len(requiredChartValues)-2]
	}
	var ids []string
	_ = json.Unmarshal([]byte(compiledForTests()), &ids)
	for id := range v.Modules {
		if id != "preset" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	compiled, _ := json.Marshal(ids)
	return append(slices.Clone(requiredChartValues[:len(requiredChartValues)-2]), "--set-json", "modules.compiled="+string(compiled))
}

func compiledForTests() string {
	ids := slices.Clone(fixtureModules)
	for _, m := range all.Core() {
		ids = append(ids, m.Manifest().ID)
	}
	raw, _ := json.Marshal(ids)
	return string(raw)
}

func renderChart(t *testing.T, helm, chart, file string) map[string]map[string]any {
	t.Helper()
	var stderr bytes.Buffer
	cmd := exec.Command(helm, append([]string{"template", "poseidon", chart, "-f", file}, requiredChartValues...)...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, stderr.String())
	}
	return parseChartDocs(t, out)
}

func parseChartDocs(t *testing.T, out []byte) map[string]map[string]any {
	t.Helper()
	docs := map[string]map[string]any{}
	dec := yaml.NewDecoder(bytes.NewReader(out))
	for {
		var doc map[string]any
		if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if doc == nil {
			continue
		}
		meta, _ := doc["metadata"].(map[string]any)
		ns, _ := meta["namespace"].(string)
		docs[doc["kind"].(string)+"/"+ns+"/"+meta["name"].(string)] = doc
	}
	return docs
}

func renderOperatorEnv(t *testing.T, docs map[string]map[string]any) map[string]string {
	t.Helper()
	pod := dig(docs["Deployment/poseidon/poseidon-operator"], "spec", "template", "spec")
	env := map[string]string{}
	for _, c := range pod["containers"].([]any) {
		for _, e := range c.(map[string]any)["env"].([]any) {
			e := e.(map[string]any)
			if v, ok := e["value"].(string); ok {
				env[e["name"].(string)] = v
			}
		}
	}
	return env
}

// ingress.envoy.accessLog.otlpService moves Envoy access logs from stdout to the collector over OTLP.
func TestTheChartSendsEnvoyAccessLogsOverOTLP(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not on PATH")
	}
	chart := chartWithoutDependencies(t)
	valuesFor := func(otlp map[string]any, console bool) map[string]any {
		return map[string]any{
			"sessions":      map[string]any{"namespace": "poseidon-sessions"},
			"gateway":       map[string]any{"replicas": 1, "localAuth": map[string]any{"enabled": true}},
			"vessel":        map[string]any{"baseDomain": "poseidon.example.internal"},
			"observability": map[string]any{"logs": map[string]any{"console": console}},
			"ingress": map[string]any{
				"enabled": true,
				"host":    "poseidon.example.internal",
				"envoy":   map[string]any{"accessLog": map[string]any{"otlpService": otlp}},
			},
		}
	}
	for _, tc := range []struct {
		name      string
		values    map[string]any
		wantSinks []string
		wantNS    string
		wantGrant bool
	}{
		{name: "no collector keeps the default stdout log", values: valuesFor(map[string]any{}, true)},
		{
			name:      "same-namespace collector, console off",
			values:    valuesFor(map[string]any{"name": "otel"}, false),
			wantSinks: []string{"OpenTelemetry"},
			wantNS:    "poseidon",
		},
		{
			name:      "other-namespace collector, console on",
			values:    valuesFor(map[string]any{"name": "otel", "namespace": "observability", "port": 4317}, true),
			wantSinks: []string{"OpenTelemetry", "File"},
			wantNS:    "observability",
			wantGrant: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			docs := renderChart(t, helm, chart, valuesFile(t, tc.values))
			spec := docs["EnvoyProxy/poseidon/poseidon-envoy"]["spec"].(map[string]any)
			_, grant := docs["ReferenceGrant/observability/poseidon-envoy-access-log"]
			if grant != tc.wantGrant {
				t.Errorf("access-log ReferenceGrant rendered = %v, want %v", grant, tc.wantGrant)
			}
			if tc.wantSinks == nil {
				if _, ok := spec["telemetry"]; ok {
					t.Errorf("EnvoyProxy telemetry = %v, want none", spec["telemetry"])
				}
				return
			}
			settings := dig(spec, "telemetry", "accessLog")["settings"].([]any)
			setting := settings[0].(map[string]any)
			var sinks []string
			for _, s := range setting["sinks"].([]any) {
				sinks = append(sinks, s.(map[string]any)["type"].(string))
			}
			if !slices.Equal(sinks, tc.wantSinks) {
				t.Errorf("access-log sinks = %v, want %v", sinks, tc.wantSinks)
			}
			ref := dig(setting["sinks"].([]any)[0].(map[string]any), "openTelemetry")["backendRefs"].([]any)[0].(map[string]any)
			if ref["name"] != "otel" || ref["namespace"] != tc.wantNS || ref["port"] != 4317 {
				t.Errorf("OTLP backendRef = %v, want otel.%s:4317", ref, tc.wantNS)
			}
		})
	}
}
