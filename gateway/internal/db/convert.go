package db

import (
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// ParseUUID parses an id into a non-NULL pgtype.UUID. Surrounding whitespace is
// ignored; every form uuid.Parse accepts (hyphenated, bare hex, braced, urn) is.
func ParseUUID(s string) (pgtype.UUID, error) {
	u, err := uuid.Parse(strings.TrimSpace(s))
	if err != nil {
		return pgtype.UUID{}, err
	}
	return pgtype.UUID{Bytes: u, Valid: true}, nil
}

// FormatUUID renders a UUID in canonical lower-case hyphenated form, "" for NULL.
func FormatUUID(u pgtype.UUID) string {
	if !u.Valid {
		return ""
	}
	return uuid.UUID(u.Bytes).String()
}
