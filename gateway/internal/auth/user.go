package auth

// User represents an authenticated user extracted from the OIDC ID token.
type User struct {
	// ID is the person's users.id, set once sign-in resolved them; every ownership check keys on it.
	ID string `json:"id"`

	// Sub is the subject identifier (unique user ID from the identity service).
	Sub string `json:"sub"`

	// Email is the user's email address.
	Email string `json:"email"`

	// Name is the user's display name.
	Name string `json:"name"`

	// EmailVerified is the IdP vouching for Email at this sign-in; only then may it claim an existing person.
	EmailVerified bool `json:"-"`
}
