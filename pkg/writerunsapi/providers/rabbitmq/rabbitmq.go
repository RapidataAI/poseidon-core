// Package rabbitmq provides the optional rabbitmq:write write-run capability backed by a mounted RABBITMQ_URL secret.
package rabbitmq

import "github.com/RapidataAI/poseidon-core/pkg/writerunsapi"

// CapWrite grants RabbitMQ queue publish/purge access using a mounted RABBITMQ_URL secret.
const CapWrite = "rabbitmq:write"

// Definition describes the rabbitmq:write capability.
var Definition = writerunsapi.Definition{
	Name:      CapWrite,
	Scope:     writerunsapi.ScopeNone,
	Phase:     1,
	Summary:   "republish DLQ messages, purge a named queue",
	NeverDoes: "delete exchanges/bindings, change policies",
	EnvKeys:   []string{"RABBITMQ_URL"},
}

// New returns the optional rabbitmq:write capability provider.
func New(getenv func(string) string) writerunsapi.Provider {
	return writerunsapi.NewStaticProvider(getenv, Definition)
}
