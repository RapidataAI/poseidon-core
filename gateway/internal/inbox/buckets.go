package inbox

import (
	"bytes"
	"encoding/json"
	"sort"

	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// Buckets encodes as {"<key>": items | null, …} in bucket Order: core's three are fields,
// registered sources' ride along (absent when switched off). Decoding fills core's alone.
type Buckets struct {
	Questions []Item `json:"questions"`
	Blocked   []Item `json:"blocked"`
	DraftPRs  []Item `json:"draftPrs"`

	registered []filled
}

// filled is one bucket as built for a request; nil items serialize as null.
type filled struct {
	bucket moduleapi.InboxBucket
	items  []Item
	raw    json.RawMessage
}

// coreBuckets are core's own sections, in the field order of Buckets.
var coreBuckets = moduleapi.CoreInboxBuckets()

func (b Buckets) all() []filled {
	core := [][]Item{b.Questions, b.Blocked, b.DraftPRs}
	out := make([]filled, 0, len(core)+len(b.registered))
	for i, items := range core {
		out = append(out, filled{bucket: coreBuckets[i], items: items})
	}
	out = append(out, b.registered...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].bucket.Order < out[j].bucket.Order })
	return out
}

// Items is every bucket's items, buckets in Order.
func (b Buckets) Items() []Item {
	var out []Item
	for _, f := range b.all() {
		out = append(out, f.items...)
	}
	return out
}

// Get returns the bucket serialized as key and whether this Inbox has it.
func (b Buckets) Get(key string) ([]Item, bool) {
	for _, f := range b.all() {
		if f.bucket.Key == key {
			return f.items, true
		}
	}
	return nil, false
}

// MarshalJSON writes every bucket in Order, the bytes a struct with one field per bucket
// in that order would encode to.
func (b Buckets) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, f := range b.all() {
		if i > 0 {
			buf.WriteByte(',')
		}
		key, err := json.Marshal(f.bucket.Key)
		if err != nil {
			return nil, err
		}
		items := f.raw
		if len(items) == 0 {
			var err error
			if items, err = json.Marshal(f.items); err != nil {
				return nil, err
			}
		}
		buf.Write(key)
		buf.WriteByte(':')
		buf.Write(items)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// counts derives the per-bucket totals the nav badge / CLI summary use, keyed by kind.
func counts(b Buckets) map[string]int {
	out := map[string]int{}
	for _, f := range b.all() {
		out[f.bucket.Kind] = len(f.items)
	}
	return out
}
