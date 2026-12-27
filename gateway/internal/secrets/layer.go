// Package secrets keeps env vars on two layers — org and user — for two targets — sessions and
// approved write runs — and resolves them for a vessel owner with the precedence packs use: user > org.
package secrets

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/internal/agents"
	"github.com/RapidataAI/poseidon-core/pkg/runspec"
)

// Kind is a layer's scope.
type Kind string

const (
	KindOrg  Kind = "org"
	KindUser Kind = "user"
)

var (
	ErrInvalidLayer = errors.New("secrets: layer must be org or user")
	ErrInvalidName  = errors.New("secrets: name must be an env var name ([A-Za-z_][A-Za-z0-9_]*, at most 128 chars)")
	ErrInvalidValue = errors.New("secrets: value must be non-empty, at most 64KiB, with no NUL byte")
	ErrReserved     = errors.New("secrets: name is reserved for the platform")
	ErrManaged      = errors.New("secrets: name is managed by infrastructure on the org layer")
	ErrForbidden    = errors.New("secrets: no right to write this layer")
)

// MaxValueBytes caps one value; a layer's Secret holds every value, under k8s's 1MiB.
const MaxValueBytes = 64 << 10

var nameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// Targets a value is delivered to: every session, or only the write runs that name it.
const (
	TargetSession = "session"
	TargetRun     = "run"
)

// Layer names one subject's Secret: the org or one person, for sessions or for runs.
type Layer struct {
	Kind   Kind
	UserID string // KindUser only
	Run    bool   // write runs only; no session ever gets it
}

// Org and User build a Layer.
func Org() Layer               { return Layer{Kind: KindOrg} }
func User(userID string) Layer { return Layer{Kind: KindUser, UserID: strings.TrimSpace(userID)} }

// ForRun is l's twin that only approved write runs read.
func (l Layer) ForRun() Layer { l.Run = true; return l }

// String is the layer as the API spells it: "org" or "user".
func (l Layer) String() string { return string(l.Kind) }

// Target is TargetRun or TargetSession.
func (l Layer) Target() string {
	if l.Run {
		return TargetRun
	}
	return TargetSession
}

// SplitPath parses "[run/]{org|user}/{name}" for caller, whose own layer "user" means.
func SplitPath(path, caller string) (Layer, string, error) {
	path = strings.Trim(path, "/")
	run := false
	if after, ok := strings.CutPrefix(path, TargetRun+"/"); ok {
		path, run = after, true
	}
	head, rest, _ := strings.Cut(path, "/")
	var l Layer
	switch head {
	case "org":
		l = Org()
	case "user":
		if strings.TrimSpace(caller) == "" {
			return Layer{}, "", ErrInvalidLayer
		}
		l = User(caller)
	default:
		return Layer{}, "", ErrInvalidLayer
	}
	if strings.Contains(rest, "/") {
		return Layer{}, "", ErrInvalidName
	}
	l.Run = run
	return l, rest, nil
}

// secretName is the k8s Secret holding the layer; a person's is keyed on a hash of their users.id.
func (l Layer) secretName() string {
	prefix := "poseidon-env-"
	if l.Run {
		prefix = "poseidon-run-env-"
	}
	switch l.Kind {
	case KindUser:
		sum := sha256.Sum256([]byte(l.UserID))
		return prefix + "user-" + hex.EncodeToString(sum[:])[:16]
	default:
		return prefix + "org"
	}
}

var reservedExact = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true, "PWD": true, "OLDPWD": true,
	"TERM": true, "LANG": true, "TZ": true, "HOSTNAME": true, "TMPDIR": true, "IFS": true, "PS1": true,
	"PS4": true, "ENV": true, "BASH_ENV": true, "PROMPT_COMMAND": true, "SHLVL": true, "MAIL": true,
	"DISPLAY": true, "EDITOR": true, "VISUAL": true, "DATA_DIR": true, "DOCKER_HOST": true,
	"GITHUB_TOKEN": true, "GH_TOKEN": true,
	"GITLAB_TOKEN": true, "GL_TOKEN": true, "GITEA_TOKEN": true, "FORGEJO_TOKEN": true, "VCS_TOKEN": true,
	"GIT_ASKPASS": true, "SSH_AUTH_SOCK": true,
	"NODE_OPTIONS": true, "PYTHONPATH": true,
}

var reservedPrefixes = []string{
	"POSEIDON_", "LD_", "LC_", "BASH_FUNC_",
	"TMUX", "SSH_", "GIT_", "KUBERNETES_",
}

// UserOnly reports whether name is a personal credential forbidden on the org layer: a harness's own login.
func UserOnly(name string) bool { return agents.UserOnlySecret(name) }

// Reserved reports whether name belongs to the platform: the pod's own wiring, the shell's, a
// harness's, or a credential Poseidon already manages per person.
func Reserved(name string) bool {
	up := strings.ToUpper(name)
	if reservedExact[up] || agents.ReservedEnv(up) {
		return true
	}
	for _, p := range reservedPrefixes {
		if strings.HasPrefix(up, p) {
			return true
		}
	}
	return false
}

// ValidName checks name is a settable env var name.
func ValidName(name string) error {
	if !nameRe.MatchString(name) {
		return ErrInvalidName
	}
	if Reserved(name) {
		return fmt.Errorf("%w: %s", ErrReserved, name)
	}
	return nil
}

// ValidRunName checks name may reach an approved run: a run secret that redirects traffic, loads code
// or swaps the runner's kubeconfig would act on bytes the reviewer read with another meaning.
func ValidRunName(name string) error {
	if err := ValidName(name); err != nil {
		return err
	}
	if runspec.IsForbiddenRunEnvKey(name) || strings.EqualFold(name, "KUBECONFIG") {
		return fmt.Errorf("%w: %s cannot reach a run", ErrReserved, name)
	}
	return nil
}

func validNameFor(l Layer, name string) error {
	if l.Kind != KindUser && UserOnly(name) {
		return fmt.Errorf("%w: %s is personal and cannot be shared on the org layer", ErrReserved, name)
	}
	if l.Run {
		return ValidRunName(name)
	}
	return ValidName(name)
}

func validValue(v string) error {
	if v == "" || len(v) > MaxValueBytes || strings.ContainsRune(v, 0) {
		return ErrInvalidValue
	}
	return nil
}

// Hint is the last four characters of a value long enough that they reveal nothing useful.
func Hint(v string) string {
	if len(v) < 12 {
		return "••••"
	}
	return "••••" + v[len(v)-4:]
}

// HTTPStatus maps a store error to its HTTP status; public says its message may be returned.
func HTTPStatus(err error) (status int, public bool) {
	switch {
	case errors.Is(err, ErrForbidden):
		return http.StatusForbidden, true
	case errors.Is(err, ErrManaged):
		return http.StatusConflict, true
	case errors.Is(err, ErrReserved), errors.Is(err, ErrInvalidName),
		errors.Is(err, ErrInvalidValue), errors.Is(err, ErrInvalidLayer):
		return http.StatusBadRequest, true
	default:
		return http.StatusInternalServerError, false
	}
}
