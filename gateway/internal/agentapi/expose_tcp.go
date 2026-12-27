package agentapi

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

// The chart's TCP Gateway (templates/envoy/tcp.yaml) has one listener per pool port, named by tcpListener.
const (
	tcpGatewayName   = "poseidon-tcp"
	tcpExposureLabel = "poseidon.codes/tcp-exposure"
)

var tcpRouteGVK = schema.GroupVersionKind{Group: "gateway.networking.k8s.io", Version: "v1", Kind: "TCPRoute"}

var errTCPFull = errors.New("every public TCP port is taken: withdraw a TCP exposure, or ask the operator for a larger pool")

// TCPPool is the shared host and port range raw TCP exposures are served on; the zero value turns them off.
type TCPPool struct {
	Host        string
	First, Last int32
}

// ParseTCPPool reads SESSION_TCP_HOST and SESSION_TCP_PORTS ("20000-20049").
func ParseTCPPool(host, ports string) (TCPPool, error) {
	if host == "" {
		return TCPPool{}, nil
	}
	lo, hi, ok := strings.Cut(ports, "-")
	first, err1 := strconv.ParseInt(lo, 10, 32)
	last, err2 := strconv.ParseInt(hi, 10, 32)
	if !ok || err1 != nil || err2 != nil || first < 1024 || last < first || last > 65535 {
		return TCPPool{}, fmt.Errorf("SESSION_TCP_PORTS %q is not a port range such as 20000-20049", ports)
	}
	return TCPPool{Host: host, First: int32(first), Last: int32(last)}, nil
}

func (p TCPPool) holds(port int32) bool { return port >= p.First && port <= p.Last }

// tcpPorts reserves public ports. A TCPRoute named after the port is the reservation: creating it is atomic across
// gateway replicas, it outlives the vessel's sleep, and its owner reference frees the port with the vessel.
type tcpPorts struct {
	k8s  client.Client
	pool TCPPool
}

func tcpRouteName(port int32) string { return fmt.Sprintf("%s-%d", tcpGatewayName, port) }

func tcpListener(port int32) string { return fmt.Sprintf("tcp-%d", port) }

// held lists every reserved port's route.
func (t tcpPorts) held(ctx context.Context, namespace string) ([]unstructured.Unstructured, error) {
	var routes unstructured.UnstructuredList
	routes.SetGroupVersionKind(tcpRouteGVK.GroupVersion().WithKind("TCPRouteList"))
	if err := t.k8s.List(ctx, &routes, client.InNamespace(namespace), client.HasLabels{tcpExposureLabel}); err != nil {
		return nil, fmt.Errorf("listing TCP routes: %w", err)
	}
	return routes.Items, nil
}

// reserve returns v's public port for name: the one it holds already, else a free one. A new route has no
// Gateway yet, so nothing answers on the port until settle has seen the exposure in the spec.
func (t tcpPorts) reserve(ctx context.Context, v *poseidonv1alpha1.Vessel, name string, port int32) (int32, error) {
	routes, err := t.held(ctx, v.Namespace)
	if err != nil {
		return 0, err
	}
	taken := map[int32]bool{}
	for i := range routes {
		public := tcpRoutePort(&routes[i])
		taken[public] = true
		if t.pool.holds(public) && ownedBy(&routes[i], v) && routes[i].GetLabels()[tcpExposureLabel] == name {
			return public, nil
		}
	}
	// Random, so a port someone just gave up is rarely the next one handed out.
	for _, i := range rand.Perm(int(t.pool.Last - t.pool.First + 1)) {
		public := t.pool.First + int32(i)
		if taken[public] {
			continue
		}
		spec := tcpRouteSpec(v.Name, public, port)
		delete(spec, "parentRefs")
		r := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
		r.SetGroupVersionKind(tcpRouteGVK)
		r.SetName(tcpRouteName(public))
		r.SetNamespace(v.Namespace)
		r.SetLabels(map[string]string{
			"app.kubernetes.io/managed-by": "poseidon", vesselspec.LabelVessel: v.Name, tcpExposureLabel: name,
		})
		if err := controllerutil.SetOwnerReference(v, r, t.k8s.Scheme()); err != nil {
			return 0, err
		}
		switch err := t.k8s.Create(ctx, r); {
		case err == nil:
			return public, nil
		case !apierrors.IsAlreadyExists(err):
			return 0, fmt.Errorf("creating TCP route: %w", err)
		}
	}
	return 0, errTCPFull
}

// settle makes every route v holds match its live spec, whatever a refused or half-finished call left: a published
// port leads to the published pod port, and any other one is given back.
func (t tcpPorts) settle(ctx context.Context, v *poseidonv1alpha1.Vessel) error {
	routes, err := t.held(ctx, v.Namespace)
	if meta.IsNoMatchError(err) {
		return nil
	} else if err != nil {
		return err
	}
	var live poseidonv1alpha1.Vessel
	if err := t.k8s.Get(ctx, client.ObjectKeyFromObject(v), &live); err != nil {
		return err
	}
	for i := range routes {
		r := &routes[i]
		if !ownedBy(r, v) {
			continue
		}
		public := tcpRoutePort(r)
		at := slices.IndexFunc(live.Spec.ExposedPorts, func(p poseidonv1alpha1.ExposedPort) bool {
			return p.TCP() && p.TCPPort == public && p.Name == r.GetLabels()[tcpExposureLabel]
		})
		if at >= 0 {
			before := r.DeepCopy()
			r.Object["spec"] = tcpRouteSpec(v.Name, public, live.Spec.ExposedPorts[at].Port)
			// A patch, not an update: Envoy Gateway writes the status of the same object meanwhile.
			if err := t.k8s.Patch(ctx, r, client.MergeFrom(before)); err != nil {
				return fmt.Errorf("patching TCP route: %w", err)
			}
			continue
		}
		uid := r.GetUID()
		if err := t.k8s.Delete(ctx, r, client.Preconditions{UID: &uid}); client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("deleting TCP route: %w", err)
		}
	}
	return nil
}

// tcpRoutePort is the port a route reserves, 0 for a name tcpRouteName never made.
func tcpRoutePort(r *unstructured.Unstructured) int32 {
	n, err := strconv.ParseInt(strings.TrimPrefix(r.GetName(), tcpGatewayName+"-"), 10, 32)
	if err != nil {
		return 0
	}
	return int32(n)
}

func ownedBy(r *unstructured.Unstructured, v *poseidonv1alpha1.Vessel) bool {
	return slices.ContainsFunc(r.GetOwnerReferences(), func(o metav1.OwnerReference) bool { return o.UID == v.UID })
}

func tcpRouteSpec(vessel string, public, port int32) map[string]any {
	return map[string]any{
		"parentRefs": []any{map[string]any{"name": tcpGatewayName, "sectionName": tcpListener(public)}},
		"rules": []any{map[string]any{
			"backendRefs": []any{map[string]any{"name": vessel, "port": int64(port)}},
		}},
	}
}
