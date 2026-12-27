package moduleapi

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// ServicePoint hands one module's own API to the modules that Require it, so a family of
// integrations can each be a module while modules still never import each other. The API's
// type lives in pkg/... (pkg/vcsapi); the offering module implements it.
type ServicePoint interface {
	// Offer publishes v under name, which starts with "<own id>."; in Provision, at most once per
	// name. It counts only if Provision returns nil.
	Offer(name string, v any)
	// Use returns what a module in Manifest.Requires or Uses offered under name ("<its id>."); ok
	// is false when it offered nothing. Both provision that module first, so Use works in Provision.
	Use(name string) (v any, ok bool)
}

// ChatMessengerService is chatapi.MessengerService.
const ChatMessengerService = "chat.messenger"

// VCSService is vcsapi.ServiceName: the active VCS provider module offers its vcsapi.Provider here.
const VCSService = "vcs.provider"

// TokenDrawService is the role pkg/tokendrawapi describes: which of a person's tokens a fresh vessel mounts.
const TokenDrawService = "token.draw"

// IsSharedService reports whether name is a role any module may offer and use; the one listed first
// in the registry holds it, and Use finds it only once every module's Mount is over.
func IsSharedService(name string) bool {
	return name == ChatMessengerService || name == VCSService || name == TokenDrawService
}

// CheckOffer refuses a name outside the offering module's own "<id>." namespace, save a shared one.
func CheckOffer(m Manifest, name string) error {
	if IsSharedService(name) {
		return nil
	}
	if !strings.HasPrefix(name, m.ID+".") || len(name) == len(m.ID)+1 {
		return fmt.Errorf("module %s may offer only %s.<name>, not %q", m.ID, m.ID, name)
	}
	return nil
}

// CheckUse refuses a name no module in m.Requires or m.Uses could have offered, save a shared one.
func CheckUse(m Manifest, name string) error {
	if IsSharedService(name) {
		return nil
	}
	owner, _, ok := strings.Cut(name, ".")
	if ok && (slices.Contains(m.Requires, owner) || slices.Contains(m.Uses, owner)) {
		return nil
	}
	return fmt.Errorf("module %s uses %q, but neither requires nor uses module %s", m.ID, name, owner)
}

// ServiceKey names a service and carries its type T, so offering and using it are typed.
type ServiceKey[T any] struct{ Name string }

// Offer publishes v under k's name; a nil v panics, failing the offering module like any misuse of Offer.
func (k ServiceKey[T]) Offer(s ServicePoint, v T) {
	if isNilValue(v) {
		panic(fmt.Sprintf("moduleapi: offered a nil %s as %s", reflect.TypeFor[T](), k.Name))
	}
	s.Offer(k.Name, v)
}

// Use returns what was offered under k's name; ok is false when nothing, nil or another type was.
func (k ServiceKey[T]) Use(s ServicePoint) (T, bool) {
	var zero T
	if s == nil {
		return zero, false
	}
	v, found := s.Use(k.Name)
	t, ok := v.(T)
	if !found || !ok || isNilValue(v) {
		return zero, false
	}
	return t, true
}

func isNilValue(v any) bool {
	if v == nil {
		return true
	}
	switch rv := reflect.ValueOf(v); rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan, reflect.Interface:
		return rv.IsNil()
	}
	return false
}
