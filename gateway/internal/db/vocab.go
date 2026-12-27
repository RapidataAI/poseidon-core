package db

// Schema vocabulary: enum values a CHECK constraint in migrations/ pins and a second store,
// which cannot import the owning one, has to write. A wrong literal fails silently.
const (
	// ChatStatusArchived is chats.status for a chat removed from the dashboard
	// list with its transcript and lineage preserved; re-exported as chatstore.StatusArchived.
	ChatStatusArchived = "archived"
	// ChatSourceDashboard is chats.source for a chat opened from the web
	// dashboard; re-exported as chatstore.SourceDashboard.
	ChatSourceDashboard = "dashboard"
)
