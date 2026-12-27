package controller

import "testing"

// The whole point is that we never fall back to controller-runtime's serial
// default: a single worker put every vessel behind whichever one was blocked in
// a synchronous pod-exec.
func TestVesselConcurrency(t *testing.T) {
	for _, tt := range []struct {
		name string
		set  int
		want int
	}{
		{name: "unset uses the default", set: 0, want: defaultVesselConcurrency},
		{name: "negative uses the default", set: -4, want: defaultVesselConcurrency},
		{name: "explicit override is honoured", set: 24, want: 24},
		{name: "one is honoured for debugging", set: 1, want: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := &VesselReconciler{Concurrency: tt.set}
			if got := r.concurrency(); got != tt.want {
				t.Errorf("concurrency() = %d, want %d", got, tt.want)
			}
		})
	}
	if defaultVesselConcurrency <= 1 {
		t.Fatalf("defaultVesselConcurrency = %d; a serial default is the bug this fixes", defaultVesselConcurrency)
	}
}
