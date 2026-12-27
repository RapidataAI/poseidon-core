package secrets

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/RapidataAI/poseidon-core/pkg/ctxutil"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

const (
	labelManagedBy = "poseidon.codes/managed-by"
	labelLayer     = "poseidon.codes/env-layer"
	labelTarget    = "poseidon.codes/env-target"
	annotationMeta = "poseidon.codes/env-meta"
	labelUserID    = "poseidon.codes/user-id"
)

// Sources an Entry can come from.
const (
	SourceManaged = "managed"
	SourceStore   = "settings"
)

// Directory answers permission checks (authz.Service); Authorize asks it for moduleapi.PermManageSecrets. Without one only
// the user layer is writable.
type Directory interface {
	Can(ctx context.Context, userID string, p moduleapi.Permission) bool
}

// Entry is one row of Settings › What sessions get. It never carries the value.
type Entry struct {
	Name    string     `json:"name"`
	Layer   string     `json:"layer"`
	Target  string     `json:"target"`
	Hint    string     `json:"hint"`
	Source  string     `json:"source"`
	SetBy   string     `json:"setBy,omitempty"`
	SetAt   *time.Time `json:"setAt,omitempty"`
	Winning bool       `json:"winning"`
}

type meta struct {
	SetBy string    `json:"setBy"`
	SetAt time.Time `json:"setAt"`
}

// Store keeps one Secret per layer subject in the gateway's namespace; no pod mounts them.
type Store struct {
	// ManagedSecret is the org Secret infrastructure provisions (ESO); read-only here, "" for none.
	ManagedSecret string

	k8s       client.Client
	namespace string
	dir       Directory
	now       func() time.Time
}

// NewStore builds a Store over namespace.
func NewStore(k8s client.Client, namespace string, dir Directory) *Store {
	return &Store{k8s: k8s, namespace: namespace, dir: dir, now: time.Now}
}

// Enabled reports whether the store can reach Kubernetes.
func (s *Store) Enabled() bool { return s != nil && s.k8s != nil }

func (s *Store) get(ctx context.Context, name string) (*corev1.Secret, error) {
	ctx = ctxutil.WithoutValues(ctx)
	var sec corev1.Secret
	err := s.k8s.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: name}, &sec)
	if kerrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("secrets: get %s: %w", name, err)
	}
	// Ignore foreign Secrets lacking our env-layer label (except the ESO-managed org Secret).
	if name != s.ManagedSecret && sec.Labels[labelLayer] == "" {
		return nil, nil
	}
	return &sec, nil
}

// Authorize checks caller (a users.id) may write l: their own user layer, or the org as admin.
func (s *Store) Authorize(ctx context.Context, caller string, l Layer) error {
	caller = strings.TrimSpace(caller)
	if l.Kind == KindUser {
		if caller != "" && caller == l.UserID {
			return nil
		}
		return ErrForbidden
	}
	if s.dir == nil {
		return ErrForbidden
	}
	if l.Kind == KindOrg && s.dir.Can(ctx, caller, moduleapi.PermManageSecrets) {
		return nil
	}
	return ErrForbidden
}

// Set stores name=value on l as setBy and returns the value's hint. Rights are the caller's job (Authorize).
func (s *Store) Set(ctx context.Context, l Layer, name, value, setBy string) (string, error) {
	ctx = ctxutil.WithoutValues(ctx)
	if err := validNameFor(l, name); err != nil {
		return "", err
	}
	value = strings.TrimRight(value, " \t\r\n")
	if err := validValue(value); err != nil {
		return "", err
	}
	if managed, err := s.managed(ctx, l, name); err != nil || managed {
		if err == nil {
			err = fmt.Errorf("%w: %s", ErrManaged, name)
		}
		return "", err
	}
	m := meta{SetBy: strings.TrimSpace(setBy), SetAt: s.now().UTC().Truncate(time.Second)}
	err := retry.OnError(retry.DefaultRetry, func(err error) bool {
		return kerrors.IsConflict(err) || kerrors.IsAlreadyExists(err)
	}, func() error {
		sec, err := s.get(ctx, l.secretName())
		if err != nil {
			return err
		}
		if sec == nil {
			sec = s.newSecret(l)
			sec.Data[name] = []byte(value)
			setMeta(sec, name, &m)
			createErr := s.k8s.Create(ctx, sec)
			if kerrors.IsAlreadyExists(createErr) {
				var existing corev1.Secret
				if gerr := s.k8s.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: l.secretName()}, &existing); gerr == nil &&
					l.secretName() != s.ManagedSecret && existing.Labels[labelLayer] == "" {
					return fmt.Errorf("%w: secret %s is not owned by secrets store", ErrForbidden, l.secretName())
				}
			}
			return createErr
		}
		if sec.Data == nil {
			sec.Data = map[string][]byte{}
		}
		sec.Data[name] = []byte(value)
		setMeta(sec, name, &m)
		return s.k8s.Update(ctx, sec)
	})
	if err != nil {
		return "", fmt.Errorf("secrets: set %s on %s: %w", name, l, err)
	}
	return Hint(value), nil
}

// Delete removes name from l; removing a name that is not there is not an error.
func (s *Store) Delete(ctx context.Context, l Layer, name string) error {
	ctx = ctxutil.WithoutValues(ctx)
	if managed, err := s.managed(ctx, l, name); err != nil || managed {
		if err == nil {
			err = fmt.Errorf("%w: %s", ErrManaged, name)
		}
		return err
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		sec, err := s.get(ctx, l.secretName())
		if err != nil || sec == nil || sec.Data[name] == nil {
			return err
		}
		delete(sec.Data, name)
		setMeta(sec, name, nil)
		return s.k8s.Update(ctx, sec)
	})
}

// managed reports whether name is the infrastructure-provisioned org Secret's to set.
func (s *Store) managed(ctx context.Context, l Layer, name string) (bool, error) {
	if l.Kind != KindOrg || l.Run || s.ManagedSecret == "" {
		return false, nil
	}
	sec, err := s.get(ctx, s.ManagedSecret)
	return sec != nil && sec.Data[name] != nil, err
}

func (s *Store) newSecret(l Layer) *corev1.Secret {
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:        l.secretName(),
			Namespace:   s.namespace,
			Labels:      map[string]string{labelManagedBy: "gateway", labelLayer: string(l.Kind), labelTarget: l.Target()},
			Annotations: map[string]string{},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{},
	}
	if l.Kind == KindUser {
		sec.Labels[labelUserID] = l.UserID
	}
	return sec
}

func readMeta(sec *corev1.Secret) map[string]meta {
	out := map[string]meta{}
	if sec != nil {
		_ = json.Unmarshal([]byte(sec.Annotations[annotationMeta]), &out)
	}
	return out
}

func setMeta(sec *corev1.Secret, name string, m *meta) {
	all := readMeta(sec)
	if m == nil {
		delete(all, name)
	} else {
		all[name] = *m
	}
	b, _ := json.Marshal(all)
	if sec.Annotations == nil {
		sec.Annotations = map[string]string{}
	}
	sec.Annotations[annotationMeta] = string(b)
}

// layerData is one layer's values, lowest precedence first when listed.
type layerData struct {
	layer  string
	target string
	source string
	sec    *corev1.Secret
}

// delivers reports whether k from this layer reaches its target; a name stored before it was refused stays dropped.
func (l layerData) delivers(k string) bool {
	switch {
	case !nameRe.MatchString(k):
		return false
	case l.layer != "user" && UserOnly(k):
		return false
	case l.source == SourceManaged:
		return true
	case l.target == TargetRun:
		return ValidRunName(k) == nil
	default:
		return !Reserved(k)
	}
}

// layers reads every layer of target that applies to userID, lowest precedence first: org (managed,
// then settings), then the person. Infrastructure manages session values only.
func (s *Store) layers(ctx context.Context, userID, target string) ([]layerData, error) {
	userID = strings.TrimSpace(userID)
	out := make([]layerData, 0, 3)
	add := func(name, layer, source string) error {
		sec, err := s.get(ctx, name)
		if err != nil {
			return err
		}
		out = append(out, layerData{layer: layer, target: target, source: source, sec: sec})
		return nil
	}
	run := target == TargetRun
	if s.ManagedSecret != "" && !run {
		if err := add(s.ManagedSecret, "org", SourceManaged); err != nil {
			return nil, err
		}
	}
	org := Org()
	org.Run = run
	if err := add(org.secretName(), "org", SourceStore); err != nil {
		return nil, err
	}
	if userID != "" {
		user := User(userID)
		user.Run = run
		if err := add(user.secretName(), "user", SourceStore); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Resolve returns owner's session env: every layer that applies to them, user > org. A reserved
// name is dropped unless infrastructure set it (reviewed IaC, e.g. a POSEIDON_* key in org-env).
func (s *Store) Resolve(ctx context.Context, owner string) (map[string]string, error) {
	return s.resolve(ctx, owner, TargetSession)
}

// ResolveRun is owner's run secrets, user > org; only the runner's claim may hand them out.
func (s *Store) ResolveRun(ctx context.Context, owner string) (map[string]string, error) {
	return s.resolve(ctx, owner, TargetRun)
}

func (s *Store) resolve(ctx context.Context, owner, target string) (map[string]string, error) {
	ls, err := s.layers(ctx, owner, target)
	if err != nil {
		return nil, err
	}
	env := map[string]string{}
	for _, l := range ls {
		if l.sec == nil {
			continue
		}
		for k, v := range l.sec.Data {
			if l.delivers(k) {
				env[k] = string(v)
			}
		}
	}
	return env, nil
}

// Names is every env var name owner's sessions get a non-empty value for: Resolve without the values.
func (s *Store) Names(ctx context.Context, owner string) (map[string]bool, error) {
	env, err := s.Resolve(ctx, owner)
	if err != nil {
		return nil, err
	}
	names := make(map[string]bool, len(env))
	for k, v := range env {
		if v != "" {
			names[k] = true
		}
	}
	return names, nil
}

// List returns every entry viewer can see — the org's and their own, for sessions and for runs — each
// marked whether it is the value its target gets.
func (s *Store) List(ctx context.Context, viewer string) ([]Entry, error) {
	return s.list(ctx, viewer, TargetSession, TargetRun)
}

// ListSessions is List for sessions alone, without reading the run layers.
func (s *Store) ListSessions(ctx context.Context, viewer string) ([]Entry, error) {
	return s.list(ctx, viewer, TargetSession)
}

func (s *Store) list(ctx context.Context, viewer string, targets ...string) ([]Entry, error) {
	var all []layerData
	for _, target := range targets {
		ls, err := s.layers(ctx, viewer, target)
		if err != nil {
			return nil, err
		}
		all = append(all, ls...)
	}
	var out []Entry
	winner := map[string]int{}
	for _, l := range all {
		if l.sec == nil {
			continue
		}
		ms := readMeta(l.sec)
		names := make([]string, 0, len(l.sec.Data))
		for k := range l.sec.Data {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			e := Entry{Name: k, Layer: l.layer, Target: l.target, Hint: Hint(string(l.sec.Data[k])), Source: l.source}
			if m, ok := ms[k]; ok {
				e.SetBy = m.SetBy
				at := m.SetAt
				e.SetAt = &at
			}
			if l.delivers(k) {
				winner[l.target+"/"+k] = len(out)
			}
			out = append(out, e)
		}
	}
	for _, i := range winner {
		out[i].Winning = true
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Target != out[j].Target {
			return out[i].Target == TargetSession
		}
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return rank(out[i].Layer) < rank(out[j].Layer)
	})
	return out, nil
}

func rank(layer string) int {
	if layer == "user" {
		return 0
	}
	return 1
}

// RunSecrets lists the names owner's runs get a run value for, never a value; ReplacesSession says
// owner's sessions hold the same name with a value the run gets replaced.
func (s *Store) RunSecrets(ctx context.Context, owner string) ([]moduleapi.RunSecret, error) {
	ls, err := s.layers(ctx, owner, TargetRun)
	if err != nil {
		return nil, err
	}
	layerOf := map[string]string{}
	for _, l := range ls {
		if l.sec == nil {
			continue
		}
		for k, v := range l.sec.Data {
			if l.delivers(k) && len(v) > 0 {
				layerOf[k] = l.layer
			}
		}
	}
	session, err := s.Names(ctx, owner)
	if err != nil {
		return nil, err
	}
	out := make([]moduleapi.RunSecret, 0, len(layerOf))
	for name, layer := range layerOf {
		out = append(out, moduleapi.RunSecret{Name: name, Layer: layer, ReplacesSession: session[name]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// RunEnv is owner's session env carried into a run, each name replaced by its run value where one is
// set; a session name that may not reach a run (ValidRunName) is left behind.
func (s *Store) RunEnv(ctx context.Context, owner string) (map[string]string, error) {
	session, err := s.Resolve(ctx, owner)
	if err != nil {
		return nil, err
	}
	run, err := s.ResolveRun(ctx, owner)
	if err != nil {
		return nil, err
	}
	env := make(map[string]string, len(session)+len(run))
	for k, v := range session {
		if ValidRunName(k) == nil && v != "" {
			env[k] = v
		}
	}
	for k, v := range run {
		if v != "" {
			env[k] = v
		}
	}
	return env, nil
}
