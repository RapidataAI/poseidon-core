package mcp

import (
	"context"
	"fmt"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// dmByID sends dm to the person behind userID, by the email Chat knows them by; a nil dm sends none.
func dmByID(users moduleapi.Users, dm func(ctx context.Context, email, text string) error,
) func(ctx context.Context, userID, text string) error {
	if dm == nil {
		return nil
	}
	return func(ctx context.Context, userID, text string) error {
		found, err := users.ByID(ctx, []string{userID})
		if err != nil {
			return err
		}
		if found[userID].Email == "" {
			return fmt.Errorf("mcp: no email for user %s", userID)
		}
		return dm(ctx, found[userID].Email, text)
	}
}
