package moduleapi

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"
)

// InboxItem is one row of a person's Inbox (GET /api/inbox). Its JSON is a wire format
// open dashboard tabs keep reading across a deploy: never rename a field.
type InboxItem struct {
	// Kind is the bucket's InboxBucket.Kind.
	Kind   string `json:"kind"`
	Title  string `json:"title,omitempty"`
	Vessel string `json:"vessel,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Number int    `json:"number,omitempty"`
	URL    string `json:"url,omitempty"`
	// RunID and SessionKey identify a write_run: a vessel can hold several
	// proposals, and its approval card shows only in the chat that proposed it.
	RunID      int64  `json:"runId,omitempty"`
	SessionKey string `json:"sessionKey,omitempty"`
	// ChangeID identifies an mcp_change: write calls to an MCP server held for the owner.
	ChangeID int64 `json:"changeId,omitempty"`
	// ChatID is the chats.id an access_request asks to be shared on.
	ChatID string `json:"chatId,omitempty"`
	// Pack and Rev identify a pack_proposal: an agent's pack change waiting for its person.
	Pack string `json:"pack,omitempty"`
	Rev  int64  `json:"rev,omitempty"`
	// Reason is human-readable context: the waiting question or the blocked reason.
	Reason string `json:"reason,omitempty"`
	// Author shows who an item came from; AuthorID is their users.id when a verb acts on them.
	Author   string `json:"author,omitempty"`
	AuthorID string `json:"authorId,omitempty"`
	// UpdatedAt orders a bucket newest first (InboxTime, SortInboxItems).
	UpdatedAt string `json:"updatedAt,omitempty"`
	// Extra carries module-specific top-level wire keys, merged on JSON marshal without clobbering standard fields.
	Extra map[string]any `json:"-"`
}

var inboxStandardKeys = standardJSONKeys[InboxItem]()

func standardJSONKeys[T any]() map[string]bool {
	t := reflect.TypeFor[T]()
	keys := make(map[string]bool, t.NumField())
	for f := range t.Fields() {
		tag := f.Tag.Get("json")
		if tag == "" || tag == "-" {
			continue
		}
		if name, _, _ := strings.Cut(tag, ","); name != "" {
			keys[name] = true
		}
	}
	return keys
}

// MarshalJSON flattens Extra into the top-level JSON object without overwriting declared fields.
func (it InboxItem) MarshalJSON() ([]byte, error) {
	type plain InboxItem
	if len(it.Extra) == 0 {
		return json.Marshal(plain(it))
	}
	baseBytes, err := json.Marshal(plain(it))
	if err != nil {
		return nil, err
	}
	var merged map[string]json.RawMessage
	if err := json.Unmarshal(baseBytes, &merged); err != nil {
		return nil, err
	}
	for k, v := range it.Extra {
		if inboxStandardKeys[k] {
			continue
		}
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		merged[k] = raw
	}
	return json.Marshal(merged)
}

// InboxBucket names one Inbox section. Key and Kind are wire names clients match on:
// never rename one.
type InboxBucket struct {
	Key   string // buckets.<Key> in the response ("writeRuns")
	Kind  string // InboxItem.Kind and counts.<Kind> ("write_run")
	Order int    // the section's place, lowest first (CoreInboxBuckets)
}

var coreInboxBuckets = []InboxBucket{
	{Key: "questions", Kind: "question", Order: 50},
	{Key: "blocked", Kind: "blocked", Order: 60},
	{Key: "draftPrs", Kind: "draft_pr", Order: 80},
}

// CoreInboxBuckets are core's own Inbox sections; a registered bucket needs another Key,
// Kind and Order.
func CoreInboxBuckets() []InboxBucket { return slices.Clone(coreInboxBuckets) }

var accessRequestInboxBucket = InboxBucket{Key: "accessRequests", Kind: "access_request", Order: 15}

// AccessRequestInboxBucket is core's registered section listing who asked to open your chats.
func AccessRequestInboxBucket() InboxBucket { return accessRequestInboxBucket }

var packProposalInboxBucket = InboxBucket{Key: "packProposals", Kind: "pack_proposal", Order: 25}

// PackProposalInboxBucket is core's registered section listing pack changes agents proposed for you.
func PackProposalInboxBucket() InboxBucket { return packProposalInboxBucket }

// InboxVessel is one vessel in the namespace, as the Inbox lists it once per request.
type InboxVessel struct {
	Name    string
	OwnerID string
	Title   string // its display title
	Created time.Time
}

// InboxRequest is one person's Inbox being built.
type InboxRequest struct {
	// Owner is the users.id whose Inbox it is; ?owner= lets it differ from Viewer.
	Owner   string
	Viewer  Viewer
	Vessels []InboxVessel
}

// InboxSource fills one Inbox bucket.
// Frozen: new behaviour comes as optional interfaces detected by type assertion.
type InboxSource interface {
	Bucket() InboxBucket
	// Items returns the bucket as it serializes: nil as null, an empty slice as []. It runs
	// beside the other sources under a 2 s deadline; an error or a timeout leaves it null.
	Items(ctx context.Context, req InboxRequest) ([]InboxItem, error)
}

// InboxPoint is where a module adds a bucket to every person's Inbox.
type InboxPoint interface {
	// Register adds src during Provision. A Key, Kind or Order another bucket already
	// has fails the module, as does registering outside Provision.
	Register(src InboxSource)
}

// InboxTime formats t for InboxItem.UpdatedAt; the zero time is "".
func InboxTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// SortInboxItems orders items newest first by UpdatedAt, keeping ties in place.
func SortInboxItems(items []InboxItem) {
	sort.SliceStable(items, func(i, j int) bool { return items[i].UpdatedAt > items[j].UpdatedAt })
}
