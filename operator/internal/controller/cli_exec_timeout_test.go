package controller

import (
	"testing"
	"time"

	poseidonv1alpha1 "github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// A text-only delivery gets the plain paste-and-verify budget; each attached
// image adds the same allowance the fetch script's own `curl --max-time 600`
// grants, so the exec deadline can never truncate a download the script was
// still willing to wait for.
func TestDeliveryTimeoutForImages(t *testing.T) {
	for _, tt := range []struct {
		name   string
		images int
		want   time.Duration
	}{
		{name: "text only", images: 0, want: execDeliveryTimeout},
		{name: "one image", images: 1, want: execDeliveryTimeout + execDeliveryImageAllowance},
		{name: "three images", images: 3, want: execDeliveryTimeout + 3*execDeliveryImageAllowance},
	} {
		t.Run(tt.name, func(t *testing.T) {
			imgs := make([]poseidonv1alpha1.QueuedImage, tt.images)
			if got := deliveryTimeoutFor(imgs); got != tt.want {
				t.Errorf("deliveryTimeoutFor(%d images) = %s, want %s", tt.images, got, tt.want)
			}
		})
	}
	if got := deliveryTimeoutFor(nil); got != execDeliveryTimeout {
		t.Errorf("nil images should get the baseline budget, got %s", got)
	}
}

// Every budget must be finite and positive — an unbounded exec parks a reconcile
// worker forever, which is the whole point of this change.
func TestExecTimeoutsAreBounded(t *testing.T) {
	for name, d := range map[string]time.Duration{
		"execControlTimeout":         execControlTimeout,
		"execDeliveryTimeout":        execDeliveryTimeout,
		"execDeliveryImageAllowance": execDeliveryImageAllowance,
		"chatTitleTimeout":           chatTitleTimeout,
	} {
		if d <= 0 {
			t.Errorf("%s = %s, must be positive", name, d)
		}
	}
	// The delivery script's own internal budget is a ~20s readiness poll plus
	// bounded paste/submit loops; a baseline under that would make the deadline —
	// not the verification — decide every delivery.
	if execDeliveryTimeout <= execControlTimeout {
		t.Errorf("delivery budget (%s) should exceed a control exec's (%s)", execDeliveryTimeout, execControlTimeout)
	}
}
