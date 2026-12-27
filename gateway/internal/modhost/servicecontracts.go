package modhost

import (
	"fmt"
	"reflect"

	"github.com/RapidataAI/poseidon-core/pkg/chatapi"
	"github.com/RapidataAI/poseidon-core/pkg/dumpapi"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/splitsapi"
	"github.com/RapidataAI/poseidon-core/pkg/threadsapi"
	"github.com/RapidataAI/poseidon-core/pkg/tokendrawapi"
	"github.com/RapidataAI/poseidon-core/pkg/vcsapi"
	"github.com/RapidataAI/poseidon-core/pkg/writerunsapi"
)

// serviceContract is the type an offer under a known service name must be.
type serviceContract struct {
	typ     reflect.Type
	accepts func(v any) bool
}

// serviceContracts are the services core's pkg/... declares; an offer under one of their names must be its type.
var serviceContracts = map[string]serviceContract{
	vcsapi.ServiceName:           contractOf[vcsapi.Provider](),
	chatapi.MessengerService:     contractOf[chatapi.Messenger](),
	dumpapi.ServiceName:          contractOf[dumpapi.Publisher](),
	threadsapi.ServiceName:       contractOf[threadsapi.Store](),
	splitsapi.ServiceName:        contractOf[splitsapi.Tree](),
	moduleapi.TokenDrawService:   contractOf[tokendrawapi.Drawer](),
	writerunsapi.ServiceName:     contractOf[*writerunsapi.Registry](),
	writerunsapi.RunsServiceName: contractOf[writerunsapi.Runs](),
}

func contractOf[T any]() serviceContract {
	return serviceContract{typ: reflect.TypeFor[T](), accepts: func(v any) bool {
		_, ok := v.(T)
		return ok && !isNilValue(v)
	}}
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

// checkOffers fails a module whose offer under a known service name is not a non-nil value of its type,
// which every user's Use would otherwise read as the service being off.
func checkOffers(m *module) error {
	for name, v := range m.offers {
		if c, known := serviceContracts[name]; known && !c.accepts(v) {
			return fmt.Errorf("module %s offered %s as %T, not a %s", m.man.ID, name, v, c.typ)
		}
	}
	return nil
}
