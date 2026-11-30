package alsa

import "testing"

func TestPercentScalingRoundTrip(t *testing.T) {
	if got := rawToPercent(-5, 0, 255); got != 0 {
		t.Fatalf("below min: got %d, want 0", got)
	}
	if got := rawToPercent(300, 0, 255); got != 100 {
		t.Fatalf("above max: got %d, want 100", got)
	}
	if got := rawToPercent(128, 0, 255); got != 50 {
		t.Fatalf("midpoint: got %d, want 50", got)
	}
	if got := percentToRaw(150, 10, 110); got != 110 {
		t.Fatalf("clamp high: got %d, want 110", got)
	}
	if got := percentToRaw(-10, 10, 110); got != 10 {
		t.Fatalf("clamp low: got %d, want 10", got)
	}
	if got := percentToRaw(50, 10, 110); got != 60 {
		t.Fatalf("50%% of 10..110: got %d, want 60", got)
	}
}
