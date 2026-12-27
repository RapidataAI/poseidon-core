package dump

import (
	"path"
	"strings"
)

// OwnerPrefix is the bucket prefix for a person's dump: their users.handle, trimmed and lower-cased.
// A handle never changes, so a share link outlives vessels, renames and a recycled email.
func OwnerPrefix(handle string) string {
	return strings.ToLower(strings.TrimSpace(handle))
}

// ObjectKey composes the bucket object key for owner's file at userPath. It
// cleans the path (collapsing "." / ".." and duplicate slashes) so a caller
// can't escape their own prefix with "../someone-else/…". Returns "" when the
// owner is empty or the path resolves to nothing usable.
func ObjectKey(handle, userPath string) string {
	owner := OwnerPrefix(handle)
	if owner == "" || reservedOwner(owner) || strings.ContainsAny(owner, "/\\") {
		return ""
	}
	rel := cleanRelPath(userPath)
	if rel == "" {
		return ""
	}
	return owner + "/" + rel
}

// reservedOwner is a top-level segment the dump keeps for itself (_share, _staged, _grant): a handle
// is an email (which has an "@") or a "usr-" id, so only a non-email "_" segment is one.
func reservedOwner(owner string) bool {
	return strings.HasPrefix(owner, "_") && !strings.Contains(owner, "@")
}

// cleanRelPath normalizes a user-supplied path into a safe relative object
// path: no leading slash, no "." / ".." segments, no empty segments. A path
// that ends in "/" (a directory request) keeps a trailing "index.html" so the
// static-page case ("dump/{handle}/site/") serves the index.
func cleanRelPath(p string) string {
	p = strings.TrimSpace(p)
	dir := strings.HasSuffix(p, "/")
	// path.Clean resolves ".." and "." and strips duplicate slashes; anchoring
	// with a leading "/" first means a leading ".." can't climb above root.
	cleaned := path.Clean("/" + p)
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "" || cleaned == "." {
		if dir {
			return "index.html"
		}
		return ""
	}
	if dir {
		cleaned += "/index.html"
	}
	return cleaned
}
