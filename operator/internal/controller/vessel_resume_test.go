/*
Copyright 2026 Rapidata AG.
SPDX-License-Identifier: MIT
*/

package controller

import (
	"strconv"
	"testing"
	"time"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

func vesselWithResumeAnnotations(count int, windowStart time.Time) *poseidonv1alpha1.Vessel {
	v := &poseidonv1alpha1.Vessel{}
	v.Annotations = map[string]string{
		evictResumeCountAnnotation:  strconv.Itoa(count),
		evictResumeWindowAnnotation: windowStart.Format(time.RFC3339),
	}
	return v
}

func TestEvictResumeState(t *testing.T) {
	now := time.Date(2026, 7, 9, 12, 0, 0, 0, time.UTC)

	t.Run("first eviction is allowed and starts the window", func(t *testing.T) {
		allowed, ws, count := evictResumeState(&poseidonv1alpha1.Vessel{}, now)
		if !allowed || count != 1 {
			t.Fatalf("allowed=%v count=%d, want allowed=true count=1", allowed, count)
		}
		if ws != now.Format(time.RFC3339) {
			t.Fatalf("windowStart=%q, want %q", ws, now.Format(time.RFC3339))
		}
	})

	t.Run("increments within the window", func(t *testing.T) {
		v := vesselWithResumeAnnotations(1, now.Add(-10*time.Minute))
		allowed, _, count := evictResumeState(v, now)
		if !allowed || count != 2 {
			t.Fatalf("allowed=%v count=%d, want allowed=true count=2", allowed, count)
		}
	})

	t.Run("denies once the budget is exhausted", func(t *testing.T) {
		v := vesselWithResumeAnnotations(maxEvictResumes, now.Add(-10*time.Minute))
		allowed, _, count := evictResumeState(v, now)
		if allowed {
			t.Fatalf("expected budget exhausted at count=%d to deny", count)
		}
	})

	t.Run("rolls the window over once it ages out", func(t *testing.T) {
		v := vesselWithResumeAnnotations(maxEvictResumes, now.Add(-evictResumeWindow-time.Minute))
		allowed, ws, count := evictResumeState(v, now)
		if !allowed || count != 1 {
			t.Fatalf("allowed=%v count=%d, want a reset to allowed=true count=1", allowed, count)
		}
		if ws != now.Format(time.RFC3339) {
			t.Fatalf("windowStart=%q, want reset to %q", ws, now.Format(time.RFC3339))
		}
	})

	t.Run("malformed annotations fall back to a fresh window", func(t *testing.T) {
		v := &poseidonv1alpha1.Vessel{}
		v.Annotations = map[string]string{
			evictResumeCountAnnotation:  "not-a-number",
			evictResumeWindowAnnotation: "not-a-timestamp",
		}
		allowed, _, count := evictResumeState(v, now)
		if !allowed || count != 1 {
			t.Fatalf("allowed=%v count=%d, want allowed=true count=1", allowed, count)
		}
	})
}
