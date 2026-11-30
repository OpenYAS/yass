package mango

import (
	"testing"

	"github.com/OpenYAS/yass/internal/platform"
	"github.com/OpenYAS/yass/pkg/capability"
	"github.com/OpenYAS/yass/pkg/hal"
)

func TestStreetPlaybackAndCaptureBoundary(t *testing.T) {
	st, err := New(platform.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := audioConfig()
	if cfg.PlaybackDevice != "speakers" || cfg.DirectPlaybackPath != "" || cfg.CaptureDevice != "" ||
		!cfg.KernelMuteInverted || len(cfg.KernelVolumeControls) != 1 || cfg.KernelVolumeControls[0] != "Master Playback Volume" {
		t.Fatalf("unexpected audio config: %+v", cfg)
	}
	caps := st.Capabilities()
	if !caps.Has(capability.FeatureAudioPlay) || !caps.Has(capability.FeatureAudioVolume) || !caps.Has(capability.FeatureAudioMute) {
		t.Fatalf("missing playback, volume, or amp mute: %v", caps.Features)
	}
	if fc, ok := st.Audio().(hal.AudioFormatsController); !ok {
		t.Fatal("Station Street Audio must implement AudioFormatsController")
	} else if fmts := fc.AudioFormats(); !fmts.PlaybackAvailable || fmts.CaptureAvailable || fmts.PlaybackRate != 48000 || fmts.PlaybackChannels != 2 || !fmts.HardwareMuteAvailable {
		t.Fatalf("unexpected Station Street AudioFormats: %+v", fmts)
	}
	if caps.Has(capability.FeatureAudioCap) || caps.Has(capability.FeatureInputMicSw) ||
		st.LED().RGBAvailable() || st.Display().IsAvailable() {
		t.Fatalf("unverified I/O advertised: %v", caps.Features)
	}
}
