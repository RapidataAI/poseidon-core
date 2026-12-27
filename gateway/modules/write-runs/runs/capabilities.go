package runs

import "github.com/RapidataAI/poseidon-core/pkg/writerunsapi"

const CapNoop = writerunsapi.CapNoop

type (
	ScopeMode       = writerunsapi.ScopeMode
	Definition      = writerunsapi.Definition
	Ref             = writerunsapi.Ref
	Registry        = writerunsapi.Registry
	CatalogEntry    = writerunsapi.CatalogEntry
	AccessError     = writerunsapi.AccessError
	AccessGrantView = writerunsapi.AccessGrantView
	Resolved        = writerunsapi.Resolved
	Provider        = writerunsapi.Provider
	BaseProvider    = writerunsapi.BaseProvider
)

const (
	ScopeNone     = writerunsapi.ScopeNone
	ScopeRequired = writerunsapi.ScopeRequired
)

var (
	NewRegistry       = writerunsapi.NewRegistry
	NewStaticProvider = writerunsapi.NewStaticProvider
	Strings           = writerunsapi.Strings
	IsSubset          = writerunsapi.IsSubset
)
