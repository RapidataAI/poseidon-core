package server

import (
	"bytes"
	"fmt"
	"os/exec"
	"reflect"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/yaml"

	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// Network policies are additive. Restricted profiles must match neither session policy.
func TestSessionNetworkPolicies(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not on PATH")
	}
	var stderr bytes.Buffer
	cmd := exec.Command(helm, append([]string{"template", "poseidon", chartWithoutDependencies(t),
		"--show-only", "templates/sessions/profile-egress-networkpolicy.yaml",
		"--show-only", "templates/sessions/session-egress-networkpolicy.yaml",
		"--show-only", "templates/sessions/web-access-networkpolicy.yaml",
		"--set", "sessions.namespace=poseidon-sessions",
		"--set-json", `sessions.networkPolicy.extraEgress=[{"to":[{"podSelector":{"matchLabels":{"app":"existing"}}}]}]`,
		"--set-json", `modules.sample={"enabled":true,"sessionExtraEgress":[{"to":[{"podSelector":{"matchLabels":{"app":"sample"}}}]}]}`,
		"--set-json", `modules.off={"enabled":false,"sessionExtraEgress":[{"to":[{"podSelector":{"matchLabels":{"app":"off"}}}]}]}`,
		"--set", "sessions.networkPolicy.blockMetadataServer=true",
		"--set", "sessions.networkPolicy.egressExceptCIDRs={10.96.0.0/14,fd00:10::/48}",
		"--set", "sessions.profileEgress.dnsCIDRs={169.254.20.10/32}",
		"--set", "observability.otlp.endpoint=http://collector:4317",
		"--set-json", `sessions.profileEgress.otlpCollector={"namespace":"observability","podLabels":{"app.kubernetes.io/name":"otel-collector"},"port":4317}`}, requiredChartValues...)...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, stderr.String())
	}
	policies := map[string]networkingv1.NetworkPolicy{}
	for doc := range bytes.SplitSeq(out, []byte("\n---\n")) {
		var np networkingv1.NetworkPolicy
		if err := yaml.UnmarshalStrict(doc, &np); err != nil {
			t.Fatal(err)
		}
		if np.Name != "" {
			policies[np.Name] = np
		}
	}

	egressPolicies := []string{"poseidon-profile-egress", "poseidon-session-egress", "poseidon-session-egress-web"}
	session := func(l labels.Set) labels.Set { l["app.kubernetes.io/name"] = "poseidon-session"; return l }
	for _, tc := range []struct {
		pod  labels.Set
		want string
	}{
		{session(labels.Set{vesselspec.LabelProfile: "triage-readonly", vesselspec.LabelWeb: "false"}), "poseidon-profile-egress"},
		{session(labels.Set{vesselspec.LabelProfile: "triage-readonly"}), "poseidon-profile-egress"},
		{session(labels.Set{vesselspec.LabelProfile: "research-readonly", vesselspec.LabelWeb: "true"}), "poseidon-session-egress-web"},
		{session(labels.Set{}), "poseidon-session-egress"},
		{labels.Set{"app.kubernetes.io/name": "poseidon-run"}, ""},
	} {
		var got []string
		for _, name := range egressPolicies {
			np := policies[name]
			sel, err := metav1.LabelSelectorAsSelector(&np.Spec.PodSelector)
			if err != nil {
				t.Fatal(err)
			}
			if sel.Matches(tc.pod) {
				got = append(got, name)
			}
		}
		if want := slices.DeleteFunc([]string{tc.want}, func(s string) bool { return s == "" }); !slices.Equal(got, want) {
			t.Errorf("egress policies selecting %v = %v, want %v", tc.pod, got, want)
		}
	}

	if !reflect.DeepEqual(policies["poseidon-session-egress"].Spec.Egress, policies["poseidon-session-egress-web"].Spec.Egress) {
		t.Fatal("web-enabled sessions must have the same egress as unprofiled sessions")
	}

	for _, tc := range []struct {
		policy string
		cidrs  []string
		pods   []string
	}{
		{
			policy: "poseidon-profile-egress",
			cidrs:  []string{"169.254.20.10/32:53", "160.79.104.0/23:443"},
			pods: []string{
				"poseidon/app.kubernetes.io/name=poseidon-gateway:8080",
				"kube-system/k8s-app=kube-dns:53",
				"observability/app.kubernetes.io/name=otel-collector:4317",
			},
		},
		{
			policy: "poseidon-session-egress",
			// GKE Cloud DNS answers on the blocked metadata address.
			cidrs: []string{"0.0.0.0/0 except [10.96.0.0/14 169.254.169.254/32 169.254.169.252/32]",
				"::/0 except [fd00:10::/48 fd00:ec2::254/128 fd20:ce::254/128]", "169.254.169.254/32:53",
				"169.254.20.10/32:53"},
			pods: []string{
				"NotIn[poseidon poseidon-sessions]/:all",
				"poseidon/app.kubernetes.io/name=poseidon-gateway:8080",
				"observability/app.kubernetes.io/name=otel-collector:4317",
				"/app=existing:all",
				"/app=sample:all",
			},
		},
	} {
		t.Run(tc.policy, func(t *testing.T) {
			np := policies[tc.policy]
			if !slices.Equal(np.Spec.PolicyTypes, []networkingv1.PolicyType{networkingv1.PolicyTypeEgress}) {
				t.Errorf("policyTypes = %v, want Egress only", np.Spec.PolicyTypes)
			}
			var cidrs, pods []string
			for _, rule := range np.Spec.Egress {
				if len(rule.To) == 0 {
					t.Fatalf("egress rule %+v opens every peer", rule)
				}
				port := "all"
				if len(rule.Ports) > 0 {
					port = rule.Ports[0].Port.String()
				}
				for _, peer := range rule.To {
					switch {
					case peer.IPBlock != nil && len(peer.IPBlock.Except) > 0:
						cidrs = append(cidrs, fmt.Sprintf("%s except %v", peer.IPBlock.CIDR, peer.IPBlock.Except))
					case peer.IPBlock != nil:
						cidrs = append(cidrs, peer.IPBlock.CIDR+":"+port)
					case peer.NamespaceSelector != nil && len(peer.NamespaceSelector.MatchExpressions) > 0:
						e := peer.NamespaceSelector.MatchExpressions[0]
						pods = append(pods, fmt.Sprintf("%s%v/:%s", e.Operator, e.Values, port))
					case peer.PodSelector != nil:
						ns := ""
						if peer.NamespaceSelector != nil {
							ns = peer.NamespaceSelector.MatchLabels[corev1.LabelMetadataName]
						}
						pods = append(pods, fmt.Sprintf("%s/%s:%s", ns, labels.Set(peer.PodSelector.MatchLabels), port))
					default:
						t.Fatalf("egress peer %+v opens every namespace", peer)
					}
				}
			}
			if !slices.Equal(cidrs, tc.cidrs) {
				t.Errorf("egress CIDRs = %v, want %v", cidrs, tc.cidrs)
			}
			if !slices.Equal(pods, tc.pods) {
				t.Errorf("egress pods = %v, want %v", pods, tc.pods)
			}
		})
	}

	t.Run("web access admits only the gateway and Envoy", func(t *testing.T) {
		np := policies["poseidon-session-web-access"]
		var from []string
		for _, rule := range np.Spec.Ingress {
			if len(rule.From) == 0 {
				t.Fatalf("ingress rule %+v admits every peer", rule)
			}
			for _, peer := range rule.From {
				from = append(from, fmt.Sprintf("%s/%s", peer.NamespaceSelector.MatchLabels[corev1.LabelMetadataName],
					labels.Set(peer.PodSelector.MatchLabels)))
			}
		}
		if want := []string{"envoy-gateway-system/app.kubernetes.io/name=envoy", "poseidon/app.kubernetes.io/name=poseidon-gateway"}; !slices.Equal(from, want) {
			t.Errorf("ingress from = %v, want %v", from, want)
		}
	})
}

func TestModuleSessionEgressAcrossPolicies(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not on PATH")
	}
	const app = "app.kubernetes.io/name"
	sessions := [3]labels.Set{
		{app: "poseidon-session"},
		{app: "poseidon-session", vesselspec.LabelProfile: "research", vesselspec.LabelWeb: "true"},
		{app: "poseidon-session", vesselspec.LabelProfile: "restricted"},
	}
	rule := func(name string) map[string]any {
		selector := metav1.LabelSelector{MatchLabels: map[string]string{app: name}}
		return map[string]any{"to": []networkingv1.NetworkPolicyPeer{{PodSelector: &selector}}}
	}
	device := []any{rule("poseidon-device")}
	for _, tc := range []struct {
		name    string
		enabled bool
		rules   []any
		want    [3]int
	}{
		{"enabled", true, device, [3]int{1, 1, 0}},
		{"disabled", false, device, [3]int{}},
		{"empty", true, []any{}, [3]int{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := valuesFile(t, map[string]any{
				"sessions": map[string]any{"namespace": "sessions", "networkPolicy": map[string]any{"extraEgress": []any{rule("existing")}}},
				"modules":  map[string]any{"sample": map[string]any{"enabled": tc.enabled, "sessionExtraEgress": tc.rules}},
			})
			docs := renderChart(t, helm, chartWithoutDependencies(t), file)
			for name, want := range map[string][3]int{"poseidon-device": tc.want, "existing": {1, 1, 0}} {
				if got := countSessionPeers(t, docs, sessions, labels.Set{app: name}); got != want {
					t.Errorf("%s ordinary/web/restricted counts = %v, want %v", name, got, want)
				}
			}
		})
	}
}

func countSessionPeers(t *testing.T, docs map[string]map[string]any, sessions [3]labels.Set, target labels.Set) [3]int {
	t.Helper()
	var counts [3]int
	for _, doc := range docs {
		if doc["kind"] != "NetworkPolicy" {
			continue
		}
		raw, err := yaml.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		var policy networkingv1.NetworkPolicy
		if err := yaml.UnmarshalStrict(raw, &policy); err != nil {
			t.Fatal(err)
		}
		if policy.Namespace != "sessions" {
			continue
		}
		source, err := metav1.LabelSelectorAsSelector(&policy.Spec.PodSelector)
		if err != nil {
			t.Fatal(err)
		}
		for _, rule := range policy.Spec.Egress {
			for _, peer := range rule.To {
				if peer.PodSelector == nil {
					continue
				}
				dest, err := metav1.LabelSelectorAsSelector(peer.PodSelector)
				if err != nil {
					t.Fatal(err)
				}
				if !dest.Matches(target) {
					continue
				}
				for i, pod := range sessions {
					if source.Matches(pod) {
						counts[i]++
					}
				}
			}
		}
	}
	return counts
}
