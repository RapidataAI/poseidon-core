package livehub

import "time"

// GapWait is how long a seq may be missing before a doc stream counts it lost rather than reordered
// across replicas.
const GapWait = time.Second

// SeqTracker follows which of a doc's seqs a stream relayed, so a lost update shows as a gap.
type SeqTracker struct {
	next     int64
	max      int64
	ahead    map[int64]bool
	gapSince time.Time
}

// NewSeqTracker starts tracking after seq, the last one the stream's client already has.
func NewSeqTracker(seq int64) *SeqTracker {
	return &SeqTracker{next: seq + 1, max: seq, ahead: map[int64]bool{}}
}

// Max is the highest seq seen.
func (t *SeqTracker) Max() int64 { return t.max }

// Saw records that the stream relayed seq.
func (t *SeqTracker) Saw(seq int64, now time.Time) {
	t.max = max(t.max, seq)
	switch {
	case seq < t.next:
	case seq == t.next:
		t.next++
		for t.ahead[t.next] {
			delete(t.ahead, t.next)
			t.next++
		}
		if len(t.ahead) == 0 {
			t.gapSince = time.Time{}
		}
	default:
		t.ahead[seq] = true
		if t.gapSince.IsZero() {
			t.gapSince = now
		}
	}
}

// Reset forgets every gap: the client fetched the doc's state up to seq.
func (t *SeqTracker) Reset(seq int64) {
	t.max = max(t.max, seq)
	t.next = t.max + 1
	clear(t.ahead)
	t.gapSince = time.Time{}
}

// GapOlderThan reports a seq missing for GapWait, beyond what reordering across replicas explains.
func (t *SeqTracker) GapOlderThan(now time.Time) bool {
	return !t.gapSince.IsZero() && now.Sub(t.gapSince) >= GapWait
}

// Behind reports that the stream has not relayed every seq up to seq.
func (t *SeqTracker) Behind(seq int64) bool { return seq >= t.next }
