package mcpgrant

import (
	"context"

	"github.com/RapidataAI/poseidon-core/pkg/mcpspec"
	"github.com/RapidataAI/poseidon-core/pkg/mcpspec/mcpspectest"
)

// Example Mail and Slack are the providers their user-pack files describe.
func exampleMail() Provider { return fileProvider("example-mail") }
func Slack() Provider       { return fileProvider("slack") }

func fileProvider(id string) Provider {
	s, err := mcpspec.Parse(id, mcpspectest.User(id))
	if err != nil {
		panic(err)
	}
	p, _ := (&Registry{}).Provider(context.Background(), s)
	return p
}
