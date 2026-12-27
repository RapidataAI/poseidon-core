package controller

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
	"github.com/RapidataAI/poseidon-core/pkg/vesselspec"
)

func TestRetentionFor(t *testing.T) {
	const day = 24 * time.Hour
	for _, tt := range []struct {
		name   string
		days   int
		openPR bool
		retain time.Duration
		want   time.Duration
	}{
		{"short window", 7, false, 0, 7 * day},
		{"open PR keeps the default", 7, true, 0, defaultRetentionDuration},
		{"open PR never shortens a longer window", 20, true, 0, 20 * day},
		{"unset window", 0, false, 0, defaultRetentionDuration},
		{"kept past the window", 7, false, 30 * day, 30 * day},
		{"a lapsed keep never shortens the window", 7, false, 2 * day, 7 * day},
	} {
		t.Run(tt.name, func(t *testing.T) {
			lastActive := time.Now()
			v := &poseidonv1alpha1.Vessel{}
			if tt.openPR {
				v.ObjectMeta = metav1.ObjectMeta{Labels: map[string]string{vesselspec.OpenPRLabel: "true"}}
			}
			if tt.retain > 0 {
				v.Spec.RetainUntil = &metav1.Time{Time: lastActive.Add(tt.retain)}
			}
			r := &VesselReconciler{RetentionDays: tt.days}
			if got := r.retentionFor(v, lastActive); got != tt.want {
				t.Errorf("retentionFor() = %s, want %s", got, tt.want)
			}
		})
	}
}
