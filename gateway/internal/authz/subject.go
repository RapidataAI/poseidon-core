package authz

import (
	"context"
	"slices"
	"time"
)

// Subject is what a permission check reads about a person in one users read: their email and the identity
// provider's groups as of GroupsAt (zero when never synced).
type Subject struct {
	Email    string
	Groups   []string
	GroupsAt time.Time
}

// SubjectSource reads a Subject by users.id; a person with no row is the zero Subject.
type SubjectSource interface {
	SubjectByID(ctx context.Context, userID string) (Subject, error)
}

func (s Subject) clone() Subject {
	s.Groups = slices.Clone(s.Groups)
	return s
}
