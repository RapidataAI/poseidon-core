package mcpchanges

import (
	"context"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// EmailsOf names each of ids by their email, else by the id itself, in one read.
func EmailsOf(ctx context.Context, users moduleapi.Users, ids ...string) map[string]string {
	out := make(map[string]string, len(ids))
	for _, id := range ids {
		out[id] = id
	}
	if users == nil || len(ids) == 0 {
		return out
	}
	found, err := users.ByID(ctx, ids)
	if err != nil {
		return out
	}
	for id, u := range found {
		if u.Email != "" {
			out[id] = u.Email
		}
	}
	return out
}
