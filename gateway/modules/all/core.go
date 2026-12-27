package all

import (
	"slices"

	"github.com/RapidataAI/poseidon-core/gateway/modules/browser"
	"github.com/RapidataAI/poseidon-core/gateway/modules/claude"
	"github.com/RapidataAI/poseidon-core/gateway/modules/dump"
	"github.com/RapidataAI/poseidon-core/gateway/modules/github"
	"github.com/RapidataAI/poseidon-core/gateway/modules/mcp"
	"github.com/RapidataAI/poseidon-core/gateway/modules/memory"
	"github.com/RapidataAI/poseidon-core/gateway/modules/openrouter"
	"github.com/RapidataAI/poseidon-core/gateway/modules/splits"
	"github.com/RapidataAI/poseidon-core/gateway/modules/threads"
	"github.com/RapidataAI/poseidon-core/gateway/modules/transcripts"
	writeruns "github.com/RapidataAI/poseidon-core/gateway/modules/write-runs"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
	"github.com/RapidataAI/poseidon-core/pkg/writerunsapi/providers/gcs"
	"github.com/RapidataAI/poseidon-core/pkg/writerunsapi/providers/rabbitmq"
)

// Core returns the modules that ship with Poseidon core.
func Core() []moduleapi.Module {
	return []moduleapi.Module{
		claude.New(),
		openrouter.New(),
		dump.New(),
		splits.New(),
		transcripts.New(),
		threads.New(),
		memory.New(),
		mcp.New(),
		github.New(),
		writeruns.New(
			writeruns.WithDefaultProvider(gcs.New, gcs.Settings...),
			writeruns.WithDefaultProvider(rabbitmq.New),
		),
		browser.New(),
	}
}

// Swap returns mods with the module of m's id replaced by m, so a deployment configures one core module
// (writeruns.New with its options) without copying the list; m is appended when no module has its id.
func Swap(mods []moduleapi.Module, m moduleapi.Module) []moduleapi.Module {
	id := m.Manifest().ID
	out := slices.Clone(mods)
	for i, x := range out {
		if x.Manifest().ID == id {
			out[i] = m
			return out
		}
	}
	return append(out, m)
}
