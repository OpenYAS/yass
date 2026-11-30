package capability

import "testing"

func TestNormalize(t *testing.T) {
	d := (Device{Features: []string{FeatureLEDRing, "", FeatureLEDRing, FeatureDisplayText}}).Normalize()
	if d.APIVersion != APIVersion || len(d.Features) != 2 || !d.Has(FeatureLEDRing) || d.Has("microphone.capture") {
		t.Fatalf("unexpected: %+v", d)
	}
}

func TestHas(t *testing.T) {
	d := Device{Features: []string{"a", "b"}}
	if !d.Has("a") || d.Has("c") {
		t.Fatal("Has is broken")
	}
}
