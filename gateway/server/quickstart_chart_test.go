package server

import (
	"bytes"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestQuickstartChartValues(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not on PATH")
	}
	chart := chartWithoutDependencies(t)
	quickstart := filepath.Join(chart, "values-quickstart.yaml")

	t.Run("values-quickstart renders and lints cleanly", func(t *testing.T) {
		t.Parallel()
		var stderr bytes.Buffer
		cmd := exec.Command(helm, "template", "poseidon", chart, "-f", quickstart)
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("helm template: %v\n%s", err, stderr.String())
		}
		docs := parseChartDocs(t, out)
		if docs["Namespace//poseidon"] != nil {
			t.Errorf("values-quickstart should omit Namespace/poseidon so --create-namespace works")
		}
		if docs["StatefulSet/poseidon/poseidon-postgresql"] == nil {
			t.Errorf("StatefulSet/poseidon/poseidon-postgresql missing")
		} else if pgSpec := dig(docs["StatefulSet/poseidon/poseidon-postgresql"], "spec", "template", "spec"); pgSpec["automountServiceAccountToken"] != false {
			t.Errorf("poseidon-postgresql automountServiceAccountToken = %v, want false", pgSpec["automountServiceAccountToken"])
		}
		if docs["NetworkPolicy/poseidon/poseidon-postgresql"] == nil {
			t.Errorf("NetworkPolicy/poseidon/poseidon-postgresql missing")
		}
		if docs["Service/poseidon/poseidon-postgresql"] == nil {
			t.Errorf("Service/poseidon/poseidon-postgresql missing")
		}
		dbSecret := docs["Secret/poseidon/poseidon-gateway-db-url"]
		if dbSecret == nil {
			t.Errorf("Secret/poseidon/poseidon-gateway-db-url missing")
		} else {
			rawURL, _ := dig(dbSecret, "stringData")["DATABASE_URL"].(string)
			u, err := url.Parse(rawURL)
			if err != nil {
				t.Errorf("DATABASE_URL %q: %v", rawURL, err)
			} else if want := "poseidon-postgresql.poseidon.svc.cluster.local."; u.Hostname() != want {
				t.Errorf("DATABASE_URL host = %q, want %q", u.Hostname(), want)
			}
		}
		gwPod := dig(docs["Deployment/poseidon/poseidon-gateway"], "spec", "template", "spec")
		env := gwPod["containers"].([]any)[0].(map[string]any)["env"].([]any)
		var hasLocalAuth, hasLocalEmail, readsDBSecret bool
		for _, e := range env {
			m := e.(map[string]any)
			switch m["name"] {
			case "DATABASE_URL":
				ref := dig(m, "valueFrom", "secretKeyRef")
				readsDBSecret = ref["name"] == "poseidon-gateway-db-url" && ref["key"] == "DATABASE_URL"
			case "POSEIDON_LOCAL_AUTH_ENABLED":
				hasLocalAuth = m["value"] == "true"
			case "POSEIDON_LOCAL_AUTH_EMAIL":
				hasLocalEmail = m["value"] == "admin@poseidon.local"
			}
		}
		if !hasLocalAuth || !hasLocalEmail {
			t.Errorf("expected POSEIDON_LOCAL_AUTH_ENABLED=true and POSEIDON_LOCAL_AUTH_EMAIL=admin@poseidon.local")
		}
		if !readsDBSecret {
			t.Errorf("gateway DATABASE_URL should read poseidon-gateway-db-url/DATABASE_URL")
		}
		lint := exec.Command(helm, "lint", chart, "-f", quickstart)
		if lintOut, err := lint.CombinedOutput(); err != nil {
			t.Errorf("helm lint: %v\n%s", err, lintOut)
		}
	})

	t.Run("values-quickstart-exposures serves sessions over plain http", func(t *testing.T) {
		t.Parallel()
		var stderr bytes.Buffer
		cmd := exec.Command(helm, "template", "poseidon", chart, "-f", quickstart, "-f", filepath.Join(chart, "values-quickstart-exposures.yaml"))
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("helm template: %v\n%s", err, stderr.String())
		}
		docs := parseChartDocs(t, out)
		if env := renderOperatorEnv(t, docs); env["SESSION_SCHEME"] != "http" || env["SESSION_BASE_DOMAIN"] != "poseidon.localhost" {
			t.Errorf("operator SESSION_SCHEME = %q, SESSION_BASE_DOMAIN = %q", env["SESSION_SCHEME"], env["SESSION_BASE_DOMAIN"])
		}
		for _, gw := range []string{"Gateway/poseidon/poseidon", "Gateway/poseidon/poseidon-sessions"} {
			l, _ := dig(docs[gw], "spec")["listeners"].([]any)
			if len(l) != 1 || l[0].(map[string]any)["protocol"] != "HTTP" || l[0].(map[string]any)["tls"] != nil {
				t.Errorf("%s listeners = %v, want one plain HTTP listener", gw, l)
			}
		}
		// Local auth gates the session hosts through the same extAuth OIDC uses; no Certificate needs cert-manager.
		if docs["SecurityPolicy/poseidon/poseidon-sessions-sso"] == nil {
			t.Errorf("SecurityPolicy/poseidon/poseidon-sessions-sso missing")
		}
		for k := range docs {
			if strings.HasPrefix(k, "Certificate/") {
				t.Errorf("the chart renders %s", k)
			}
		}
	})

	for _, tc := range []struct {
		name  string
		set   []string
		fails string
	}{
		{
			name:  "localAuth and oidc mutually exclusive",
			set:   []string{"gateway.oidc.enabled=true", "gateway.oidc.issuerURL=https://auth.example.com"},
			fails: "mutually exclusive",
		},
		{
			name:  "oidc without an issuer",
			set:   []string{"gateway.localAuth.enabled=false", "gateway.oidc.enabled=true"},
			fails: "needs gateway.oidc.issuerURL and gateway.oidc.clientID",
		},
		{
			name:  "oidc without a client id",
			set:   []string{"gateway.localAuth.enabled=false", "gateway.oidc.enabled=true", "gateway.oidc.issuerURL=https://auth.example.com", "gateway.oidc.clientID="},
			fails: "needs gateway.oidc.issuerURL and gateway.oidc.clientID",
		},
		{
			name:  "postgresql and database.externalSecret mutually exclusive",
			set:   []string{"database.externalSecret.enabled=true"},
			fails: "mutually exclusive",
		},
		{
			name:  "ingress without OIDC or local auth",
			set:   []string{"gateway.localAuth.enabled=false", "gateway.publicURL=https://poseidon.example.com", "ingress.enabled=true", "ingress.host=poseidon.example.com"},
			fails: "enable gateway.oidc.enabled or gateway.localAuth.enabled",
		},
		{
			name:  "session subdomains with neither oidc nor local auth",
			set:   []string{"gateway.localAuth.enabled=false", "gateway.publicURL=https://poseidon.example.com", "ingress.enabled=true", "ingress.host=poseidon.example.com", "vessel.baseDomain=poseidon.example.com"},
			fails: "enable gateway.oidc.enabled or gateway.localAuth.enabled",
		},
		{
			name:  "multi-replica localAuth without shared cookie secret",
			set:   []string{"gateway.replicas=2"},
			fails: "gateway.localAuth.cookieSecretName",
		},
		{
			name:  "write-runs with ingress and empty sessions.namespace",
			set:   []string{"gateway.publicURL=https://poseidon.example.com", "ingress.enabled=true", "ingress.host=poseidon.example.com", "modules.write-runs.enabled=true"},
			fails: "sessions.namespace must be set",
		},
		{
			name:  "write-runs with ingress and sessions.namespace equal to global.namespace",
			set:   []string{"gateway.publicURL=https://poseidon.example.com", "ingress.enabled=true", "ingress.host=poseidon.example.com", "modules.write-runs.enabled=true", "sessions.namespace=poseidon"},
			fails: "sessions.namespace must be set",
		},
		{
			name:  "removed per-shape gvisor pool",
			set:   []string{"vessel.dind.gvisor.nodeSelector.pool=sandbox"},
			fails: "additional properties 'gvisor' not allowed",
		},
		{
			name:  "plain http sessions on a real domain",
			set:   []string{"ingress.enabled=true", "ingress.host=poseidon.example.com", "gateway.publicURL=http://poseidon.example.com", "vessel.baseDomain=poseidon.localhost"},
			fails: "must be localhost or end in .localhost",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			args := []string{"template", "poseidon", chart, "-f", quickstart}
			for _, s := range tc.set {
				args = append(args, "--set", s)
			}
			var stderr bytes.Buffer
			cmd := exec.Command(helm, args...)
			cmd.Stderr = &stderr
			if err := cmd.Run(); err == nil || !strings.Contains(stderr.String(), tc.fails) {
				t.Fatalf("render = %v %s, want failure containing %q", err, stderr.String(), tc.fails)
			}
		})
	}

	t.Run("hardened posture manifests render cleanly", func(t *testing.T) {
		t.Parallel()
		var stderr bytes.Buffer
		cmd := exec.Command(helm, "template", "poseidon", chart, "-f", quickstart,
			"--set", "sessions.namespace=poseidon-sessions",
			"--set", "gateway.replicas=2",
			"--set", "gateway.localAuth.cookieSecretName=local-cookie",
			"--set", "gateway.localAuth.password=s3cr3t",
			"--set", "modules.write-runs.enabled=true",
			"--set", "vesselRBAC.kubectlReadOnly=true",
			"--set", "overprovision.enabled=true",
			"--set", "vessel.dind.mode=gvisor",
			"--set", "vessel.machineProfiles.highmem.enabled=true",
		)
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("helm template: %v\n%s", err, stderr.String())
		}
		docs := parseChartDocs(t, out)
		for _, k := range []string{
			"Secret/poseidon/poseidon-local-auth-password",
			"ValidatingAdmissionPolicy//poseidon-poseidon-gateway-run-pods",
			"ValidatingAdmissionPolicyBinding//poseidon-poseidon-gateway-run-pods",
			"ClusterRole//poseidon-poseidon-agent-view",
			"ClusterRoleBinding//poseidon-poseidon-agent-readonly",
			"Deployment/poseidon/poseidon-balloon",
			"Role/poseidon-sessions/poseidon-gateway-run-pods",
		} {
			if docs[k] == nil {
				t.Errorf("missing %s", k)
			}
		}
		gwEnv := dig(docs["Deployment/poseidon/poseidon-gateway"], "spec", "template", "spec")["containers"].([]any)[0].(map[string]any)["env"].([]any)
		var cookieFromSecret, passFromSecret bool
		for _, e := range gwEnv {
			m := e.(map[string]any)
			ref := dig(m, "valueFrom", "secretKeyRef")
			if m["name"] == "OIDC_COOKIE_SECRET" && ref["name"] == "local-cookie" {
				cookieFromSecret = true
			}
			if m["name"] == "POSEIDON_LOCAL_AUTH_PASSWORD" && ref["name"] == "poseidon-local-auth-password" {
				passFromSecret = true
			}
		}
		if !cookieFromSecret || !passFromSecret {
			t.Errorf("expected OIDC_COOKIE_SECRET and POSEIDON_LOCAL_AUTH_PASSWORD from secretKeyRef, got cookie=%v pass=%v", cookieFromSecret, passFromSecret)
		}
		for _, rule := range docs["ClusterRole//poseidon-poseidon-agent-view"]["rules"].([]any) {
			for _, r := range rule.(map[string]any)["resources"].([]any) {
				if r == "pods/log" {
					t.Errorf("poseidon-agent-view must not grant pods/log")
				}
			}
		}
		balloonSpec := dig(docs["Deployment/poseidon/poseidon-balloon"], "spec", "template", "spec")
		if balloonSpec["automountServiceAccountToken"] != false || dig(balloonSpec, "securityContext")["runAsNonRoot"] != true {
			t.Errorf("poseidon-balloon pod security = %v", balloonSpec["securityContext"])
		}
		for _, c := range balloonSpec["containers"].([]any) {
			if dig(c.(map[string]any), "securityContext")["readOnlyRootFilesystem"] != true {
				t.Errorf("poseidon-balloon container missing readOnlyRootFilesystem: %v", c)
			}
		}
	})
}
